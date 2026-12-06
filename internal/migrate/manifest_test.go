package migrate

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"agentflow/migrations"
)

func TestShippedManifestCoversEveryScript(t *testing.T) {
	set, err := Load(migrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	scripts, err := fs.Glob(migrations.Files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Migrations) != len(scripts) {
		t.Fatalf("manifest lists %d migrations, migrations/ has %d scripts", len(set.Migrations), len(scripts))
	}
	for _, m := range set.Migrations {
		if m.Mode == ModeManual && !strings.Contains(m.SQL, "--") {
			t.Errorf("%s is manual but its script has no header for the operator", m.ID)
		}
	}
}

func manifestFS(manifest string, files ...string) fstest.MapFS {
	fsys := fstest.MapFS{ManifestFile: {Data: []byte(manifest)}}
	for _, f := range files {
		fsys[f+".sql"] = &fstest.MapFile{Data: []byte("SELECT 1;\n")}
	}
	return fsys
}

func TestLoadRejectsInconsistentManifests(t *testing.T) {
	cases := []struct {
		name, manifest string
		files          []string
		want           string
	}{
		{"unlisted script", `{"version":1,"frozenThrough":1,"migrations":[{"id":"001_a","mode":"auto"}]}`, []string{"001_a", "002_b"}, "002_b.sql is not listed"},
		{"missing script", `{"version":1,"frozenThrough":1,"migrations":[{"id":"001_a","mode":"auto"},{"id":"002_b","mode":"auto"}]}`, []string{"001_a"}, "002_b.sql does not exist"},
		{"out of order", `{"version":1,"frozenThrough":1,"migrations":[{"id":"002_b","mode":"auto"},{"id":"001_a","mode":"auto"}]}`, []string{"001_a", "002_b"}, "must come after 002_b"},
		{"listed twice", `{"version":1,"frozenThrough":1,"migrations":[{"id":"001_a","mode":"auto"},{"id":"001_a","mode":"auto"}]}`, []string{"001_a"}, "listed twice"},
		{"shared new number", `{"version":1,"frozenThrough":1,"migrations":[{"id":"002_a","mode":"auto"},{"id":"002_b","mode":"auto"}]}`, []string{"002_a", "002_b"}, "sequence number 002 is shared"},
		{"bad mode", `{"version":1,"frozenThrough":1,"migrations":[{"id":"001_a","mode":"sometimes"}]}`, []string{"001_a"}, "unknown mode"},
		{"manual without note", `{"version":1,"frozenThrough":1,"migrations":[{"id":"001_a","mode":"manual"}]}`, []string{"001_a"}, "needs a note"},
		{"bad id", `{"version":1,"frozenThrough":1,"migrations":[{"id":"1_A","mode":"auto"}]}`, nil, "NNN_lower_snake_case"},
		{"unknown field", `{"version":1,"frozenThrough":1,"migrations":[],"extra":true}`, nil, "unknown field"},
		{"unknown version", `{"version":2,"frozenThrough":1,"migrations":[]}`, nil, "unsupported version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(manifestFS(tc.manifest, tc.files...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadKeepsStartupMigrationsAdditive(t *testing.T) {
	const manifest = `{"version":1,"frozenThrough":0,"migrations":[{"id":"001_a","mode":"startup"}]}`
	for script, want := range map[string]string{
		"ALTER TABLE t ADD COLUMN x INT;\nUPDATE t SET x = 1;": "runs UPDATE",
		"ALTER TABLE t MODIFY COLUMN x BIGINT;":                "ALTER TABLE ... MODIFY",
		"ALTER TABLE t CONVERT TO CHARACTER SET utf8mb4;":      "ALTER TABLE ... CONVERT",
		"DROP TABLE t;": "runs DROP",
		"-- UPDATE in a comment is fine\nCREATE TABLE IF NOT EXISTS t (dropped_at INT);":                                                        "",
		"SET @ddl = IF((SELECT 0) = 0, 'ALTER TABLE t ADD COLUMN x INT', 'SELECT 1');\nPREPARE s FROM @ddl;\nEXECUTE s;\nDEALLOCATE PREPARE s;": "",
	} {
		fsys := fstest.MapFS{ManifestFile: {Data: []byte(manifest)}, "001_a.sql": {Data: []byte(script)}}
		_, err := Load(fsys)
		if want == "" {
			if err != nil {
				t.Errorf("%q rejected: %v", script, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want %q", script, err, want)
		}
	}
}

func TestLoadAllowsSharedNumbersUpToFrozenThrough(t *testing.T) {
	set, err := Load(manifestFS(`{"version":1,"frozenThrough":2,"migrations":[{"id":"002_a","mode":"auto"},{"id":"002_b","mode":"auto"},{"id":"003_c","mode":"retired","note":"gone"}]}`, "002_a", "002_b", "003_c"))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(set.Migrations); got != 3 || set.Migrations[1].Prefix() != 2 || set.Migrations[0].Checksum == "" {
		t.Fatalf("unexpected set %+v", set)
	}
}

func TestBuildPlanAndStatus(t *testing.T) {
	set, err := Load(manifestFS(`{"version":1,"frozenThrough":0,"migrations":[
		{"id":"001_done","mode":"auto"},
		{"id":"002_schema","mode":"startup"},
		{"id":"003_data","mode":"auto"},
		{"id":"004_window","mode":"manual","note":"Stop the platform first."},
		{"id":"005_gone","mode":"retired","note":"Superseded."}]}`, "001_done", "002_schema", "003_data", "004_window", "005_gone"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	records := map[string]Record{
		"001_done":   {ID: "001_done", State: StateApplied, Checksum: "stale", RecordedAt: at},
		"099_future": {ID: "099_future", State: StateApplied, RecordedAt: at},
	}
	plan := BuildPlan(set, records)
	want := []Status{StatusDone, StatusPendingStartup, StatusPendingAuto, StatusPendingManual, StatusRetired}
	for i, it := range plan.Items {
		if it.Status != want[i] {
			t.Errorf("%s status = %s, want %s", it.Migration.ID, it.Status, want[i])
		}
	}
	if !plan.Items[0].Changed {
		t.Error("a checksum mismatch must be reported as a changed script")
	}
	if plan.Pending() != 3 || len(plan.Unknown) != 1 || plan.Unknown[0].ID != "099_future" {
		t.Fatalf("pending=%d unknown=%+v", plan.Pending(), plan.Unknown)
	}

	var out bytes.Buffer
	WriteStatus(&out, plan, true)
	for _, s := range []string{"script changed since recorded", "099_future", "3 pending", "004_window needs an operator: Stop the platform first."} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("status output lacks %q:\n%s", s, out.String())
		}
	}
	out.Reset()
	WriteStatus(&out, BuildPlan(set, nil), false)
	if !strings.Contains(out.String(), "No ledger yet") || !strings.Contains(out.String(), "unknown") {
		t.Errorf("status without a ledger:\n%s", out.String())
	}
}

func TestOpenDBRequiresDatabase(t *testing.T) {
	if _, err := OpenDB("root:pw@tcp(127.0.0.1:3306)/"); err == nil {
		t.Fatal("a DSN without a database must be rejected")
	}
	db, err := OpenDB("root:pw@tcp(127.0.0.1:3306)/loopforge")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
}
