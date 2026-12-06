// Package migrate tracks which scripts in migrations/ a database has taken.
//
// Migrations stay manual SQL files. migrations/manifest.json orders them and
// says how each one may be taken:
//
//   - startup: additive DDL that platform startup (gorm incremental DDL)
//     already creates. It is recorded, never executed.
//   - auto: idempotent SQL that is safe to run unattended. up executes it.
//   - manual: needs a maintenance window or a person reading its output. up
//     stops there; the operator runs the script and records it with mark.
//   - retired: must not be applied to a current schema. Never recorded.
//
// The ledger table loopforge_schema_migrations records what was taken. A
// database that predates the ledger starts with baseline, which records every
// shipped migration as already in effect. Nothing here runs at platform
// startup; loopforge-migrate is an explicit operator command.
package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Mode says how a migration may be taken.
type Mode string

const (
	ModeStartup Mode = "startup"
	ModeAuto    Mode = "auto"
	ModeManual  Mode = "manual"
	ModeRetired Mode = "retired"
)

func (m Mode) valid() bool {
	switch m {
	case ModeStartup, ModeAuto, ModeManual, ModeRetired:
		return true
	}
	return false
}

// ManifestFile is the manifest's name inside the migrations directory.
const ManifestFile = "manifest.json"

// Migration is one script and how it may be taken.
type Migration struct {
	ID       string
	Mode     Mode
	Note     string
	SQL      string
	Checksum string // hex SHA-256 of the script
}

// Prefix is the migration's sequence number.
func (m Migration) Prefix() int {
	n, _ := strconv.Atoi(m.ID[:3])
	return n
}

// Set is the ordered list of migrations a release ships.
type Set struct {
	Migrations []Migration
	// FrozenThrough is the last sequence number whose prefix may be shared.
	// Prefixes after it must be unique.
	FrozenThrough int
}

// Find returns the migration with id.
func (s *Set) Find(id string) (Migration, bool) {
	for _, m := range s.Migrations {
		if m.ID == id {
			return m, true
		}
	}
	return Migration{}, false
}

type manifest struct {
	Version       int             `json:"version"`
	FrozenThrough int             `json:"frozenThrough"`
	Migrations    []manifestEntry `json:"migrations"`
}

type manifestEntry struct {
	ID   string `json:"id"`
	Mode Mode   `json:"mode"`
	Note string `json:"note,omitempty"`
}

var idPattern = regexp.MustCompile(`^[0-9]{3}_[a-z0-9]+(_[a-z0-9]+)*$`)

// Load reads the manifest and scripts from fsys and checks that they agree:
// every top-level .sql file is listed once, entries are in ascending order,
// and sequence numbers after FrozenThrough are not shared.
func Load(fsys fs.FS) (*Set, error) {
	raw, err := fs.ReadFile(fsys, ManifestFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ManifestFile, err)
	}
	var mf manifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&mf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", ManifestFile, err)
	}
	if mf.Version != 1 {
		return nil, fmt.Errorf("%s: unsupported version %d", ManifestFile, mf.Version)
	}

	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	files := map[string]bool{}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() && path.Ext(e.Name()) == ".sql" {
			files[strings.TrimSuffix(e.Name(), ".sql")] = true
		}
	}

	set := &Set{FrozenThrough: mf.FrozenThrough}
	seen := map[string]bool{}
	prefixes := map[int][]string{}
	prev := ""
	for _, e := range mf.Migrations {
		if !idPattern.MatchString(e.ID) {
			add("%s: id must look like NNN_lower_snake_case", e.ID)
			continue
		}
		if seen[e.ID] {
			add("%s: listed twice", e.ID)
			continue
		}
		seen[e.ID] = true
		if prev != "" && e.ID <= prev {
			add("%s: must come after %s; keep the manifest in ascending order", e.ID, prev)
		}
		prev = e.ID
		if !e.Mode.valid() {
			add("%s: unknown mode %q (startup, auto, manual or retired)", e.ID, e.Mode)
		}
		if (e.Mode == ModeManual || e.Mode == ModeRetired) && strings.TrimSpace(e.Note) == "" {
			add("%s: a %s migration needs a note telling the operator why", e.ID, e.Mode)
		}
		if !files[e.ID] {
			add("%s: %s.sql does not exist", e.ID, e.ID)
			continue
		}
		body, err := fs.ReadFile(fsys, e.ID+".sql")
		if err != nil {
			add("%s: %v", e.ID, err)
			continue
		}
		if e.Mode == ModeStartup {
			for _, stmt := range splitStatements(string(body)) {
				if why := nonAdditive(stmt); why != "" {
					add("%s: a startup migration may only add schema objects, but it runs %s; use auto or manual", e.ID, why)
					break
				}
			}
		}
		sum := sha256.Sum256(body)
		m := Migration{ID: e.ID, Mode: e.Mode, Note: e.Note, SQL: string(body), Checksum: hex.EncodeToString(sum[:])}
		prefixes[m.Prefix()] = append(prefixes[m.Prefix()], m.ID)
		set.Migrations = append(set.Migrations, m)
	}
	for id := range files {
		if !seen[id] {
			add("%s.sql is not listed in %s", id, ManifestFile)
		}
	}
	for prefix, ids := range prefixes {
		if prefix > mf.FrozenThrough && len(ids) > 1 {
			add("sequence number %03d is shared by %s; numbers after %03d must be unique", prefix, strings.Join(ids, ", "), mf.FrozenThrough)
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, errors.New("migrations manifest: " + strings.Join(problems, "; "))
	}
	return set, nil
}
