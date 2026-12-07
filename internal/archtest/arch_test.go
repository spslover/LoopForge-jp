package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

const (
	repoDir    = "../repo"
	httpapiDir = "../httpapi"
	agentsFile = "../../AGENTS.md"
)

// serverEndpoints are the service-level methods AGENTS.md lets Server keep.
// Domain endpoints belong on their own handler struct.
var serverEndpoints = []string{
	"bootstrap", "capabilities", "health", "observabilitySpec", "openAPI",
	"otel", "platformRelease", "ready",
}

// storeMethods are the connection-lifecycle methods Store may have.
var storeMethods = []string{"Close", "StorageInfo"}

func parseDir(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(name)] = f
	}
	if len(files) == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	return files
}

func typeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return typeName(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return typeName(e.X)
	case *ast.IndexListExpr:
		return typeName(e.X)
	}
	return ""
}

type method struct{ file, receiver, name string }

func methods(files map[string]*ast.File) []method {
	var out []method
	for file, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) == 0 {
				continue
			}
			out = append(out, method{file: file, receiver: typeName(fd.Recv.List[0].Type), name: fd.Name.Name})
		}
	}
	return out
}

func structs(files map[string]*ast.File) map[string]*ast.StructType {
	out := map[string]*ast.StructType{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if ts, ok := n.(*ast.TypeSpec); ok {
				if st, ok := ts.Type.(*ast.StructType); ok {
					out[ts.Name.Name] = st
				}
			}
			return true
		})
	}
	return out
}

// checkOneDomainPerFile reports files that define methods for more than one
// domain receiver.
func checkOneDomainPerFile(t *testing.T, files map[string]*ast.File, isDomain func(string) bool) {
	t.Helper()
	owners := map[string]map[string]bool{}
	for _, m := range methods(files) {
		if !isDomain(m.receiver) {
			continue
		}
		if owners[m.file] == nil {
			owners[m.file] = map[string]bool{}
		}
		owners[m.file][m.receiver] = true
	}
	for file, set := range owners {
		if len(set) > 1 {
			names := make([]string, 0, len(set))
			for name := range set {
				names = append(names, name)
			}
			sort.Strings(names)
			t.Errorf("%s defines methods for %s; keep one domain per file (AGENTS.md)", file, strings.Join(names, ", "))
		}
	}
}

func isRepoDomain(name string) bool { return name == "Store" || strings.HasSuffix(name, "Repo") }

func isHandlerDomain(name string) bool {
	return name == "Server" || strings.HasSuffix(name, "Handlers")
}

func TestRepoFilesOwnOneDomain(t *testing.T) {
	checkOneDomainPerFile(t, parseDir(t, repoDir), isRepoDomain)
}

func TestHandlerFilesOwnOneDomain(t *testing.T) {
	checkOneDomainPerFile(t, parseDir(t, httpapiDir), isHandlerDomain)
}

func TestStoreHasNoDomainMethods(t *testing.T) {
	for _, m := range methods(parseDir(t, repoDir)) {
		if m.receiver == "Store" && !slices.Contains(storeMethods, m.name) {
			t.Errorf("%s: Store.%s; put domain methods on the owning XxxRepo (AGENTS.md)", m.file, m.name)
		}
	}
}

func TestServerKeepsOnlyServiceEndpoints(t *testing.T) {
	for _, m := range methods(parseDir(t, httpapiDir)) {
		if m.receiver == "Server" && !slices.Contains(serverEndpoints, m.name) {
			t.Errorf("%s: Server.%s; a domain endpoint needs its own handler struct (AGENTS.md). A new service-level endpoint goes into serverEndpoints here", m.file, m.name)
		}
	}
}

func TestOnlyStoreEmbedsDomainRepos(t *testing.T) {
	for name, st := range structs(parseDir(t, repoDir)) {
		if name == "Store" || !strings.HasSuffix(name, "Repo") {
			continue
		}
		for _, field := range st.Fields.List {
			if len(field.Names) == 0 && strings.HasSuffix(typeName(field.Type), "Repo") {
				t.Errorf("%s embeds %s; use a named pointer field wired in newStore (AGENTS.md)", name, typeName(field.Type))
			}
		}
	}
}

func TestDepsHoldsOnlyTheGormHandle(t *testing.T) {
	st, ok := structs(parseDir(t, repoDir))["deps"]
	if !ok {
		t.Fatal("repo deps struct not found")
	}
	var fields []string
	for _, field := range st.Fields.List {
		for _, n := range field.Names {
			fields = append(fields, n.Name)
		}
		if len(field.Names) == 0 {
			fields = append(fields, typeName(field.Type))
		}
	}
	if !slices.Equal(fields, []string{"DB"}) {
		t.Errorf("repo deps has fields %v; it may only hold the gorm handle DB (AGENTS.md)", fields)
	}
}

var agentsRepoRow = regexp.MustCompile("(?m)^\\| `([A-Za-z]+Repo)` \\|")

func TestAgentsListsEveryDomainRepo(t *testing.T) {
	st, ok := structs(parseDir(t, repoDir))["Store"]
	if !ok {
		t.Fatal("Store struct not found")
	}
	var embedded []string
	for _, field := range st.Fields.List {
		if name := typeName(field.Type); len(field.Names) == 0 && strings.HasSuffix(name, "Repo") {
			embedded = append(embedded, name)
		}
	}
	doc, err := os.ReadFile(agentsFile)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, m := range agentsRepoRow.FindAllStringSubmatch(string(doc), -1) {
		listed = append(listed, m[1])
	}
	sort.Strings(embedded)
	sort.Strings(listed)
	for _, name := range embedded {
		if !slices.Contains(listed, name) {
			t.Errorf("Store embeds %s but the AGENTS.md repo table does not list it", name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(embedded, name) {
			t.Errorf("AGENTS.md lists %s but Store does not embed it", name)
		}
	}
}

// startupFuncs are the functions that open the store and build the HTTP
// server at process start. AGENTS.md (migrations rule 3) keeps seed data and
// data migrations out of them: those are SQL scripts under migrations/.
var startupFuncs = map[string][]string{
	repoDir:    {"Open", "newStore"},
	httpapiDir: {"New", "newWithNotifications"},
}

var selfHealingCall = regexp.MustCompile(`^(ensure|seed|migrate|backfill)[A-Z]`)

func calleeName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// TestStartupRunsNoSeedOrDataMigration checks the direct calls made by the
// startup functions. It cannot follow calls further down, so review new
// startup work against the same rule.
func TestStartupRunsNoSeedOrDataMigration(t *testing.T) {
	for dir, names := range startupFuncs {
		found := map[string]bool{}
		for file, f := range parseDir(t, dir) {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || fd.Body == nil || !slices.Contains(names, fd.Name.Name) {
					continue
				}
				found[fd.Name.Name] = true
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if name := calleeName(call.Fun); selfHealingCall.MatchString(name) {
							t.Errorf("%s: startup function %s calls %s; write seed data and data migrations as SQL under migrations/ (AGENTS.md)", file, fd.Name.Name, name)
						}
					}
					return true
				})
			}
		}
		for _, name := range names {
			if !found[name] {
				t.Errorf("startup function %s not found in %s; update startupFuncs", name, dir)
			}
		}
	}
}

// TestRepoSeedsOnlyInOpenTest keeps default data for tests in opentest.go,
// the one file production code never calls into.
func TestRepoSeedsOnlyInOpenTest(t *testing.T) {
	for _, m := range append(methods(parseDir(t, repoDir)), funcs(parseDir(t, repoDir))...) {
		if strings.HasPrefix(m.name, "seed") && m.file != "opentest.go" {
			t.Errorf("%s: %s seeds data outside opentest.go; ship seed data as SQL under migrations/ (AGENTS.md)", m.file, m.name)
		}
	}
}

func funcs(files map[string]*ast.File) []method {
	var out []method
	for file, f := range files {
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil {
				out = append(out, method{file: file, name: fd.Name.Name})
			}
		}
	}
	return out
}
