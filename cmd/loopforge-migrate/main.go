// loopforge-migrate records which migrations/ scripts a LoopForge database
// has taken and applies the ones that are safe to run unattended. It never
// runs on service startup.
//
//	loopforge-migrate status [-check]   show every migration against the ledger
//	loopforge-migrate baseline          start the ledger on an existing database
//	loopforge-migrate up [-dry-run]     take pending migrations, stop at a manual one
//	loopforge-migrate mark <id>         record a manual migration you ran
//
// The DSN comes from -mysql-dsn or AGENTFLOW_MYSQL_DSN, like the platform.
// Exit status: 0 done, 1 error, 2 usage, 3 a manual migration needs you
// (or, with status -check, something is pending).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/migrate"
	"agentflow/migrations"
)

const (
	exitError   = 1
	exitUsage   = 2
	exitBlocked = 3
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: loopforge-migrate [-mysql-dsn DSN] <command>

commands:
  status [-check]   show every migration against the ledger
  baseline          start the ledger on a database that runs this release
  up [-dry-run]     record startup migrations, apply auto ones, stop at a manual one
  mark <id>         record a manual migration you ran yourself

The DSN defaults to AGENTFLOW_MYSQL_DSN.
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("loopforge-migrate", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { usage(stderr) }
	dsn := global.String("mysql-dsn", "", "MySQL DSN; overrides AGENTFLOW_MYSQL_DSN")
	if err := global.Parse(args); err != nil {
		return exitUsage
	}
	rest := global.Args()
	if len(rest) == 0 {
		usage(stderr)
		return exitUsage
	}
	cmd, cmdArgs := rest[0], rest[1:]

	sub := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sub.SetOutput(stderr)
	check := false
	dryRun := false
	switch cmd {
	case "status":
		sub.BoolVar(&check, "check", false, "exit 3 when the ledger is missing or a migration is pending")
	case "up":
		sub.BoolVar(&dryRun, "dry-run", false, "print what up would do without changing the database")
	case "baseline", "mark":
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", cmd)
		usage(stderr)
		return exitUsage
	}
	if err := sub.Parse(cmdArgs); err != nil {
		return exitUsage
	}
	if cmd == "mark" && sub.NArg() != 1 || cmd != "mark" && sub.NArg() != 0 {
		usage(stderr)
		return exitUsage
	}

	set, err := migrate.Load(migrations.Files)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	if *dsn == "" {
		*dsn = os.Getenv("AGENTFLOW_MYSQL_DSN")
	}
	if strings.TrimSpace(*dsn) == "" {
		fmt.Fprintln(stderr, "set -mysql-dsn or AGENTFLOW_MYSQL_DSN")
		return exitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := migrate.OpenDB(*dsn)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "connect:", err)
		return exitError
	}
	defer conn.Close()

	if cmd == "status" {
		records, ledger, err := migrate.Records(ctx, conn)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitError
		}
		plan := migrate.BuildPlan(set, records)
		migrate.WriteStatus(stdout, plan, ledger)
		if check && (!ledger || plan.Pending() > 0) {
			return exitBlocked
		}
		return 0
	}

	unlock, err := migrate.Lock(ctx, conn, 30*time.Second)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	defer unlock()

	switch cmd {
	case "baseline":
		n, err := migrate.Baseline(ctx, conn, set)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitError
		}
		fmt.Fprintf(stdout, "Recorded %d migrations as already in effect. From now on run `loopforge-migrate up` after each upgrade.\n", n)
	case "mark":
		id := strings.TrimSuffix(sub.Arg(0), ".sql")
		if err := migrate.Mark(ctx, conn, set, id); err != nil {
			fmt.Fprintln(stderr, err)
			return exitError
		}
		fmt.Fprintf(stdout, "Recorded %s.\n", id)
	case "up":
		n, err := migrate.Up(ctx, conn, set, migrate.UpOptions{DryRun: dryRun, Log: stdout})
		var manual *migrate.ManualPendingError
		switch {
		case errors.As(err, &manual):
			fmt.Fprintln(stderr, err)
			return exitBlocked
		case err != nil:
			fmt.Fprintln(stderr, err)
			return exitError
		case n == 0:
			fmt.Fprintln(stdout, "Up to date.")
		case dryRun:
			fmt.Fprintf(stdout, "%d migrations pending.\n", n)
		default:
			fmt.Fprintf(stdout, "Took %d migrations.\n", n)
		}
	}
	return 0
}
