package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"
)

// LedgerTable records the migrations a database has taken.
const LedgerTable = "loopforge_schema_migrations"

// lockName serialises loopforge-migrate processes on one server.
const lockName = "loopforge.schema_migrations"

// State says how a recorded migration was taken.
type State string

const (
	StateApplied   State = "applied"   // executed by up
	StateStartup   State = "startup"   // created by platform startup; not executed
	StateMarked    State = "marked"    // executed by an operator, recorded with mark
	StateBaselined State = "baselined" // already in effect when the ledger was created
)

// Record is one ledger row.
type Record struct {
	ID         string
	State      State
	Mode       Mode
	Checksum   string
	RecordedAt time.Time
	DurationMS int64
	RecordedBy string
}

var (
	// ErrNoLedger means the database has not been baselined yet.
	ErrNoLedger = errors.New("this database has no migration ledger yet: run `loopforge-migrate baseline` once the platform runs the current release and the manual steps in its upgrade notes are done")
	// ErrLedgerNotEmpty means baseline would overwrite real history.
	ErrLedgerNotEmpty = errors.New("the migration ledger already has entries; baseline only starts a new ledger")
)

// ManualPendingError stops up at a migration a person has to run.
type ManualPendingError struct{ Migration Migration }

func (e *ManualPendingError) Error() string {
	return fmt.Sprintf("%s needs an operator: %s Run migrations/%s.sql as its header describes, then `loopforge-migrate mark %s`", e.Migration.ID, e.Migration.Note, e.Migration.ID, e.Migration.ID)
}

// Lock takes the server-wide migration lock on conn. All other calls must use
// the same conn while it is held.
func Lock(ctx context.Context, conn *sql.Conn, wait time.Duration) (func(), error) {
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", lockName, int(wait.Seconds())).Scan(&got); err != nil {
		return nil, fmt.Errorf("take migration lock: %w", err)
	}
	if !got.Valid || got.Int64 != 1 {
		return nil, errors.New("another loopforge-migrate is running against this database")
	}
	return func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "SELECT RELEASE_LOCK(?)", lockName)
	}, nil
}

// LedgerExists reports whether the ledger table exists.
func LedgerExists(ctx context.Context, conn *sql.Conn) (bool, error) {
	var n int
	err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?", LedgerTable).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("look up %s: %w", LedgerTable, err)
	}
	return n > 0, nil
}

func createLedger(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+LedgerTable+` (
  id VARCHAR(191) NOT NULL,
  state VARCHAR(16) NOT NULL,
  mode VARCHAR(16) NOT NULL,
  checksum CHAR(64) NOT NULL,
  recorded_at DATETIME(3) NOT NULL,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  recorded_by VARCHAR(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	if err != nil {
		return fmt.Errorf("create %s: %w", LedgerTable, err)
	}
	return nil
}

// Records returns the ledger keyed by migration id. A missing ledger is an
// empty map and false.
func Records(ctx context.Context, conn *sql.Conn) (map[string]Record, bool, error) {
	exists, err := LedgerExists(ctx, conn)
	if err != nil || !exists {
		return map[string]Record{}, false, err
	}
	rows, err := conn.QueryContext(ctx, "SELECT id, state, mode, checksum, recorded_at, duration_ms, recorded_by FROM "+LedgerTable)
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", LedgerTable, err)
	}
	defer rows.Close()
	out := map[string]Record{}
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.ID, &r.State, &r.Mode, &r.Checksum, &r.RecordedAt, &r.DurationMS, &r.RecordedBy); err != nil {
			return nil, true, fmt.Errorf("read %s: %w", LedgerTable, err)
		}
		out[r.ID] = r
	}
	return out, true, rows.Err()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func record(ctx context.Context, db execer, m Migration, state State, took time.Duration) error {
	_, err := db.ExecContext(ctx, "INSERT INTO "+LedgerTable+" (id, state, mode, checksum, recorded_at, duration_ms, recorded_by) VALUES (?, ?, ?, ?, UTC_TIMESTAMP(3), ?, CURRENT_USER())",
		m.ID, string(state), string(m.Mode), m.Checksum, took.Milliseconds())
	if err != nil {
		return fmt.Errorf("record %s: %w", m.ID, err)
	}
	return nil
}

// Status is a migration's position relative to the ledger.
type Status string

const (
	StatusDone           Status = "done"
	StatusPendingStartup Status = "pending (startup)"
	StatusPendingAuto    Status = "pending (auto)"
	StatusPendingManual  Status = "pending (manual)"
	StatusRetired        Status = "retired"
)

// Item is one row of a plan.
type Item struct {
	Migration Migration
	Status    Status
	Record    *Record
	// Changed is true when the script differs from the one recorded.
	Changed bool
}

// Plan is the set laid against the ledger.
type Plan struct {
	Items []Item
	// Unknown lists recorded ids this release does not ship, usually because
	// a newer release recorded them.
	Unknown []Record
}

// Pending counts migrations still to take.
func (p Plan) Pending() int {
	n := 0
	for _, it := range p.Items {
		switch it.Status {
		case StatusPendingStartup, StatusPendingAuto, StatusPendingManual:
			n++
		}
	}
	return n
}

// BuildPlan lays set against records.
func BuildPlan(set *Set, records map[string]Record) Plan {
	var p Plan
	known := map[string]bool{}
	for _, m := range set.Migrations {
		known[m.ID] = true
		it := Item{Migration: m}
		if r, ok := records[m.ID]; ok {
			r := r
			it.Status, it.Record, it.Changed = StatusDone, &r, r.Checksum != m.Checksum
		} else {
			switch m.Mode {
			case ModeStartup:
				it.Status = StatusPendingStartup
			case ModeAuto:
				it.Status = StatusPendingAuto
			case ModeManual:
				it.Status = StatusPendingManual
			default:
				it.Status = StatusRetired
			}
		}
		p.Items = append(p.Items, it)
	}
	for id, r := range records {
		if !known[id] {
			p.Unknown = append(p.Unknown, r)
		}
	}
	return p
}

// Baseline creates the ledger and records every shipped, non-retired
// migration as already in effect. It refuses a ledger that has entries.
func Baseline(ctx context.Context, conn *sql.Conn, set *Set) (int, error) {
	if err := createLedger(ctx, conn); err != nil {
		return 0, err
	}
	records, _, err := Records(ctx, conn)
	if err != nil {
		return 0, err
	}
	if len(records) > 0 {
		return 0, ErrLedgerNotEmpty
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n := 0
	for _, m := range set.Migrations {
		if m.Mode == ModeRetired {
			continue
		}
		if err := record(ctx, tx, m, StateBaselined, 0); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// UpOptions tunes Up.
type UpOptions struct {
	DryRun bool
	Log    io.Writer
}

// Up takes pending migrations in order: it records startup ones, executes
// auto ones and stops with a *ManualPendingError at the first manual one.
// It returns how many migrations it took.
func Up(ctx context.Context, conn *sql.Conn, set *Set, opts UpOptions) (int, error) {
	logf := func(format string, args ...any) {
		if opts.Log != nil {
			fmt.Fprintf(opts.Log, format+"\n", args...)
		}
	}
	records, exists, err := Records(ctx, conn)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, ErrNoLedger
	}
	verb := ""
	if opts.DryRun {
		verb = "would "
	}
	taken := 0
	for _, it := range BuildPlan(set, records).Items {
		m := it.Migration
		switch it.Status {
		case StatusDone, StatusRetired:
			continue
		case StatusPendingManual:
			return taken, &ManualPendingError{Migration: m}
		case StatusPendingStartup:
			logf("%s: %srecord (platform startup creates its schema)", m.ID, verb)
			if !opts.DryRun {
				if err := record(ctx, conn, m, StateStartup, 0); err != nil {
					return taken, err
				}
			}
		case StatusPendingAuto:
			logf("%s: %sapply", m.ID, verb)
			if !opts.DryRun {
				start := time.Now()
				if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
					return taken, fmt.Errorf("apply %s: %w (nothing was recorded; fix the cause and rerun up — auto migrations are safe to repeat)", m.ID, err)
				}
				if err := record(ctx, conn, m, StateApplied, time.Since(start)); err != nil {
					return taken, err
				}
			}
		}
		taken++
	}
	return taken, nil
}

// Mark records a migration an operator executed by hand.
func Mark(ctx context.Context, conn *sql.Conn, set *Set, id string) error {
	m, ok := set.Find(id)
	if !ok {
		return fmt.Errorf("%s is not a migration this release ships", id)
	}
	if m.Mode == ModeRetired {
		return fmt.Errorf("%s is retired and must not be applied: %s", id, m.Note)
	}
	records, exists, err := Records(ctx, conn)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNoLedger
	}
	if r, ok := records[id]; ok {
		return fmt.Errorf("%s is already recorded (%s at %s)", id, r.State, r.RecordedAt.UTC().Format(time.RFC3339))
	}
	return record(ctx, conn, m, StateMarked, 0)
}
