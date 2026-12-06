package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"agentflow/internal/repo"
	"agentflow/migrations"

	"github.com/go-sql-driver/mysql"
)

// TestMySQLMigrations checks the manifest against a real schema and runs the
// ledger commands. It needs an empty, disposable database:
//
//	AGENTFLOW_MIGRATE_TEST_DSN='root:root@tcp(127.0.0.1:33306)/lf_migrate' go test ./internal/migrate -run MySQL
func TestMySQLMigrations(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_MIGRATE_TEST_DSN")
	if dsn == "" {
		t.Skip("AGENTFLOW_MIGRATE_TEST_DSN is not set (needs an empty, disposable MySQL database)")
	}
	ctx := t.Context()
	db, err := OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var tables int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("AGENTFLOW_MIGRATE_TEST_DSN must point at an empty, disposable database")
	}

	// A fresh install: platform startup creates the schema, then the
	// installer loads the starter catalog.
	store, err := repo.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	seeds, err := filepath.Glob("../../migrations/seed/*.sql")
	if err != nil || len(seeds) == 0 {
		t.Fatalf("seed scripts: %v %v", seeds, err)
	}
	for _, f := range seeds {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("load %s: %v", f, err)
		}
	}
	set, err := Load(migrations.Files)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("startup migrations add nothing to the startup schema", func(t *testing.T) {
		for _, m := range set.Migrations {
			if m.Mode != ModeStartup {
				continue
			}
			before := schemaSnapshot(ctx, t, conn)
			for _, stmt := range splitStatements(m.SQL) {
				if _, err := conn.ExecContext(ctx, stmt); err != nil && !alreadyExists(err) {
					t.Errorf("%s: %v\n%s", m.ID, err, stmt)
				}
			}
			if after := schemaSnapshot(ctx, t, conn); after != before {
				t.Errorf("%s changed the schema platform startup creates; its mode must not be startup:\n%s", m.ID, firstDifference(before, after))
			}
		}
	})

	t.Run("auto migrations run unattended and repeat as no-ops", func(t *testing.T) {
		for _, m := range set.Migrations {
			if m.Mode != ModeAuto {
				continue
			}
			if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
				t.Errorf("%s first run: %v", m.ID, err)
				continue
			}
			once := tableChecksums(ctx, t, conn)
			if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
				t.Errorf("%s second run: %v", m.ID, err)
				continue
			}
			if twice := tableChecksums(ctx, t, conn); twice != once {
				t.Errorf("%s changed data again on its second run:\n%s", m.ID, firstDifference(once, twice))
			}
		}
	})

	t.Run("ledger commands", func(t *testing.T) {
		if _, err := Up(ctx, conn, set, UpOptions{}); !errors.Is(err, ErrNoLedger) {
			t.Fatalf("up before baseline = %v, want ErrNoLedger", err)
		}
		if err := Mark(ctx, conn, set, "001_run_obs_generated_columns"); !errors.Is(err, ErrNoLedger) {
			t.Fatalf("mark before baseline = %v, want ErrNoLedger", err)
		}
		unlock, err := Lock(ctx, conn, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		other, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Lock(ctx, other, 0); err == nil {
			t.Fatal("a second runner took the lock while the first held it")
		}
		unlock()
		if release, err := Lock(ctx, other, 0); err != nil {
			t.Fatalf("lock after release: %v", err)
		} else {
			release()
		}
		_ = other.Close()

		n, err := Baseline(ctx, conn, set)
		if err != nil {
			t.Fatal(err)
		}
		retired := 0
		for _, m := range set.Migrations {
			if m.Mode == ModeRetired {
				retired++
			}
		}
		if n != len(set.Migrations)-retired {
			t.Fatalf("baseline recorded %d, want %d", n, len(set.Migrations)-retired)
		}
		if _, err := Baseline(ctx, conn, set); !errors.Is(err, ErrLedgerNotEmpty) {
			t.Fatalf("second baseline = %v, want ErrLedgerNotEmpty", err)
		}
		if n, err := Up(ctx, conn, set, UpOptions{}); err != nil || n != 0 {
			t.Fatalf("up right after baseline = %d, %v", n, err)
		}

		// A later release ships new migrations.
		next := fstest.MapFS{
			ManifestFile: {Data: []byte(`{"version":1,"frozenThrough":53,"migrations":[
				{"id":"054_widget_column","mode":"startup"},
				{"id":"055_widget_table","mode":"auto"},
				{"id":"056_widget_window","mode":"manual","note":"Stop the platform first."},
				{"id":"057_widget_rows","mode":"auto"},
				{"id":"058_widget_old","mode":"retired","note":"Superseded by 057."}]}`)},
			"054_widget_column.sql": {Data: []byte("ALTER TABLE never_created ADD COLUMN x INT;\n")},
			"055_widget_table.sql":  {Data: []byte("-- create; then report\nCREATE TABLE IF NOT EXISTS mt_widgets (id INT PRIMARY KEY, label VARCHAR(32));\nSELECT COUNT(*) FROM mt_widgets;\n")},
			"056_widget_window.sql": {Data: []byte("-- operator only\nDROP TABLE mt_widgets;\n")},
			"057_widget_rows.sql":   {Data: []byte("INSERT IGNORE INTO mt_widgets VALUES (1, 'a; b'), (2, 'c');\n")},
			"058_widget_old.sql":    {Data: []byte("DROP TABLE mt_widgets;\n")},
		}
		nextSet, err := Load(next)
		if err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		if n, err := Up(ctx, conn, nextSet, UpOptions{DryRun: true, Log: &log}); n != 2 || !isManual(err, "056_widget_window") {
			t.Fatalf("dry run = %d, %v", n, err)
		}
		if exists := tableExists(ctx, t, conn, "mt_widgets"); exists {
			t.Fatal("dry run executed a migration")
		}
		n, err = Up(ctx, conn, nextSet, UpOptions{Log: &log})
		if n != 2 || !isManual(err, "056_widget_window") {
			t.Fatalf("up = %d, %v; want 2 taken and a stop at 056\n%s", n, err, log.String())
		}
		records, _, err := Records(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if records["054_widget_column"].State != StateStartup || records["055_widget_table"].State != StateApplied {
			t.Fatalf("records after up: %+v %+v", records["054_widget_column"], records["055_widget_table"])
		}
		if _, ok := records["057_widget_rows"]; ok {
			t.Fatal("up ran past a pending manual migration")
		}
		if err := Mark(ctx, conn, nextSet, "058_widget_old"); err == nil {
			t.Fatal("mark accepted a retired migration")
		}
		if err := Mark(ctx, conn, nextSet, "056_widget_window"); err != nil {
			t.Fatal(err)
		}
		if err := Mark(ctx, conn, nextSet, "056_widget_window"); err == nil {
			t.Fatal("mark recorded the same migration twice")
		}
		if n, err := Up(ctx, conn, nextSet, UpOptions{Log: &log}); n != 1 || err != nil {
			t.Fatalf("up after mark = %d, %v", n, err)
		}
		var rows int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM mt_widgets WHERE label = 'a; b'").Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("057 did not insert its rows: %d %v", rows, err)
		}
		if n, err := Up(ctx, conn, nextSet, UpOptions{}); n != 0 || err != nil {
			t.Fatalf("up when current = %d, %v", n, err)
		}

		// The plan sees an edited script and the shipped ledger rows this
		// manifest does not list.
		next["057_widget_rows.sql"] = &fstest.MapFile{Data: []byte("INSERT IGNORE INTO mt_widgets VALUES (3, 'd');\n")}
		edited, err := Load(next)
		if err != nil {
			t.Fatal(err)
		}
		records, _, err = Records(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		plan := BuildPlan(edited, records)
		if !plan.Items[3].Changed || len(plan.Unknown) != n0(set) {
			t.Fatalf("changed=%v unknown=%d", plan.Items[3].Changed, len(plan.Unknown))
		}

		// A failing statement after a good one stops up without recording.
		broken := fstest.MapFS{
			ManifestFile:     {Data: []byte(`{"version":1,"frozenThrough":53,"migrations":[{"id":"059_broken","mode":"auto"}]}`)},
			"059_broken.sql": {Data: []byte("SELECT 1;\nSELECT * FROM mt_missing_table;\n")},
		}
		brokenSet, err := Load(broken)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Up(ctx, conn, brokenSet, UpOptions{}); err == nil || !strings.Contains(err.Error(), "mt_missing_table") {
			t.Fatalf("up with a failing second statement = %v", err)
		}
		records, _, _ = Records(ctx, conn)
		if _, ok := records["059_broken"]; ok {
			t.Fatal("a failed migration was recorded")
		}
	})
}

// n0 counts the shipped, non-retired migrations baseline recorded.
func n0(set *Set) int {
	n := 0
	for _, m := range set.Migrations {
		if m.Mode != ModeRetired {
			n++
		}
	}
	return n
}

func isManual(err error, id string) bool {
	var manual *ManualPendingError
	return errors.As(err, &manual) && manual.Migration.ID == id
}

func tableExists(ctx context.Context, t *testing.T, conn *sql.Conn, table string) bool {
	t.Helper()
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?", table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// alreadyExists reports MySQL errors for objects that are already there.
func alreadyExists(err error) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) {
		return false
	}
	switch me.Number {
	case 1050, // table exists
		1060, // duplicate column
		1061, // duplicate key name
		1068, // multiple primary key
		1826: // duplicate foreign key
		return true
	}
	return false
}

func queryLines(ctx context.Context, t *testing.T, conn *sql.Conn, query string, args ...any) []string {
	t.Helper()
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = v.String
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func schemaSnapshot(ctx context.Context, t *testing.T, conn *sql.Conn) string {
	t.Helper()
	var lines []string
	lines = append(lines, queryLines(ctx, t, conn, "SELECT table_name, table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name <> ? ORDER BY 1", LedgerTable)...)
	lines = append(lines, queryLines(ctx, t, conn, "SELECT table_name, column_name, column_type, is_nullable, IFNULL(generation_expression, '') FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name <> ? ORDER BY 1, 2", LedgerTable)...)
	lines = append(lines, queryLines(ctx, t, conn, "SELECT table_name, index_name, non_unique, GROUP_CONCAT(column_name ORDER BY seq_in_index) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name <> ? GROUP BY 1, 2, 3 ORDER BY 1, 2", LedgerTable)...)
	return strings.Join(lines, "\n")
}

func tableChecksums(ctx context.Context, t *testing.T, conn *sql.Conn) string {
	t.Helper()
	names := queryLines(ctx, t, conn, "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND table_name <> ? ORDER BY 1", LedgerTable)
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	return strings.Join(queryLines(ctx, t, conn, "CHECKSUM TABLE "+strings.Join(quoted, ", ")), "\n")
}

func firstDifference(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return fmt.Sprintf("  before: %s\n  after:  %s", x, y)
		}
	}
	return ""
}

func TestSplitStatements(t *testing.T) {
	got := splitStatements("-- head; comment\nCREATE TABLE a (x VARCHAR(4) DEFAULT 'a;b');\n# hash; comment\nINSERT INTO a VALUES (\"c;\\\"d\"), (`e;f`); /* g; */ SELECT 1;")
	want := []string{"CREATE TABLE a (x VARCHAR(4) DEFAULT 'a;b')", "INSERT INTO a VALUES (\"c;\\\"d\"), (`e;f`)", "/* g; */ SELECT 1"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("split = %q\nwant  %q", got, want)
	}
}
