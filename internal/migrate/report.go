package migrate

import (
	"database/sql"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/go-sql-driver/mysql"
)

// OpenDB opens dsn for running migration scripts: several statements per
// call, parsed times, and the platform's connection collation unless the DSN
// names one.
func OpenDB(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(strings.TrimSpace(dsn))
	if err != nil {
		return nil, fmt.Errorf("parse MySQL DSN: %w", err)
	}
	if cfg.DBName == "" {
		return nil, fmt.Errorf("the MySQL DSN must name the LoopForge database")
	}
	cfg.MultiStatements = true
	cfg.ParseTime = true
	if !strings.Contains(dsn, "collation=") {
		cfg.Collation = "utf8mb4_unicode_ci"
	}
	return sql.Open("mysql", cfg.FormatDSN())
}

// WriteStatus prints the plan as a table followed by the next step.
func WriteStatus(w io.Writer, plan Plan, ledger bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MIGRATION\tMODE\tSTATUS\tRECORDED")
	for _, it := range plan.Items {
		status, when := string(it.Status), ""
		if it.Record != nil {
			status = string(it.Record.State)
			when = it.Record.RecordedAt.UTC().Format(time.RFC3339)
			if it.Changed {
				status += " (script changed since recorded)"
			}
		} else if !ledger && it.Status != StatusRetired {
			status = "unknown"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.Migration.ID, it.Migration.Mode, status, when)
	}
	_ = tw.Flush()

	if len(plan.Unknown) > 0 {
		ids := make([]string, 0, len(plan.Unknown))
		for _, r := range plan.Unknown {
			ids = append(ids, r.ID)
		}
		sort.Strings(ids)
		fmt.Fprintf(w, "\nRecorded but not shipped with this release (a newer release took them): %s\n", strings.Join(ids, ", "))
	}
	fmt.Fprintln(w)
	switch {
	case !ledger:
		fmt.Fprintln(w, "No ledger yet. Once the platform runs this release and the manual steps in its upgrade notes are done, run `loopforge-migrate baseline`.")
	case plan.Pending() == 0:
		fmt.Fprintln(w, "Up to date.")
	default:
		fmt.Fprintf(w, "%d pending. Run `loopforge-migrate up`.\n", plan.Pending())
		for _, it := range plan.Items {
			if it.Status == StatusPendingManual {
				fmt.Fprintf(w, "  %s needs an operator: %s\n", it.Migration.ID, it.Migration.Note)
			}
		}
	}
}
