package fakegithub

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type compatibilityServerSurface interface {
	URL() string
	SetRepo(string, Repo)
	Rename(string, string)
	SetQuota(int, int, time.Time)
	SetIssue(string, Issue)
	Issues(string) []Issue
	SetPullRequest(string, PullRequest)
	PullRequests(string) []PullRequest
	SetRun(string, WorkflowRun)
	Fail(Fault)
	Inject(Fault)
	ClearFaults()
	UnconsumedFaults() []Fault
	Requests() []Request
	RequestNotification() <-chan struct{}
	EnableWrites(string)
	DisableWrites(string)
	WritesEnabled(string) bool
	SetProtection(string, string, ...RequiredCheck)
	SetRuleset(string, string, ...RequiredCheck)
	SetPushRestriction(string, string, string)
	SetChecks(string, string, ...CheckRun)
	CompleteCheck(string, string, int64, string)
	SetCommitStatuses(string, string, ...Status)
	SetWorkflowRuns(string, ...WorkflowRun)
	SetRunAttempt(string, int64, int, WorkflowRun, ...Job)
	SetAttemptJobs(string, int64, int, ...Job)
	SetJobs(string, int64, ...Job)
	SetJobLog(string, int64, string)
	SetInProgressJobs(string, int)
	SetRunners(string, ...Runner)
	CreateIssue(string, IssueDetail) IssueDetail
	ChangeIssue(string, int, func(*IssueDetail)) error
	Comment(string, int, string, string) error
	AddComment(string, int, string)
	PullRequestComments(string, int) []IssueComment
	IssueDetails(string) []IssueDetail
	EditComment(string, int, int, string)
	RepoDetails(string) (Repo, bool)
	AbortAt(string, HookPoint, func() bool)
	KillAt(string, HookPoint, func())
	KillOn(string, func())
}

var (
	_ func(testing.TB, func() time.Time) *Server = New
	_ compatibilityServerSurface                 = (*Server)(nil)
	_ RemoteBridge                               = (*testBridge)(nil)
	_ RemoteComparer                             = (*testBridge)(nil)
	_ RefUpdateFailure                           = testRefUpdateFailure{}
)

type matrixEndpoint struct {
	Method, Pattern, Route string
}

func (r matrixEndpoint) suffix() string {
	if r.Route != "" {
		return normalizeRouteSuffix(r.Route)
	}
	return normalizeRouteSuffix(r.Pattern)
}

var matrixEndpoints = []matrixEndpoint{
	{Method: http.MethodGet, Pattern: ""},
	{Method: http.MethodGet, Pattern: "/git/ref/heads/{ref...}"},
	{Method: http.MethodGet, Pattern: "/compare/{range}", Route: "/compare/{base}...{head}"},
	{Method: http.MethodGet, Pattern: "/pulls"},
	{Method: http.MethodGet, Pattern: "/commits/{ref}/check-runs"},
	{Method: http.MethodGet, Pattern: "/commits/{ref}/status"},
	{Method: http.MethodGet, Pattern: "/commits/{ref}/statuses"},
	{Method: http.MethodGet, Pattern: "/actions/runs"},
	{Method: http.MethodGet, Pattern: "/actions/runs/{run_id}"},
	{Method: http.MethodGet, Pattern: "/actions/runs/{run_id}/attempts/{attempt_number}"},
	{Method: http.MethodGet, Pattern: "/actions/runs/{run_id}/attempts/{attempt_number}/jobs"},
	{Method: http.MethodGet, Pattern: "/actions/runs/{run_id}/jobs"},
	{Method: http.MethodGet, Pattern: "/actions/jobs/{job_id}/logs"},
	{Method: http.MethodGet, Pattern: "/actions/jobs/{job_id}/logs/content"},
	{Method: http.MethodGet, Pattern: "/actions/runners"},
	{Method: http.MethodGet, Pattern: "/branches/{branch}/protection"},
	{Method: http.MethodGet, Pattern: "/rules/branches/{branch}"},
	{Method: http.MethodGet, Pattern: "/issues"},
	{Method: http.MethodGet, Pattern: "/issues/comments"},
	{Method: http.MethodGet, Pattern: "/issues/{number}"},
	{Method: http.MethodGet, Pattern: "/issues/{number}/events"},
	{Method: http.MethodPost, Pattern: "/pulls"},
	{Method: http.MethodPatch, Pattern: "/pulls/{number}"},
	{Method: http.MethodPatch, Pattern: "/git/refs/heads/{branch...}"},
	{Method: http.MethodDelete, Pattern: "/git/refs/heads/{branch...}"},
	{Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/rerun-failed-jobs"},
	{Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/cancel"},
}

func TestCompatibilityEndpointMatrixMatchesDocsAndRegistrations(t *testing.T) {
	dir := matrixPackageDir(t)
	registrations := matrixSourceRoutes(t, dir)
	want := map[string]bool{}
	for _, row := range matrixEndpoints {
		want[row.Method+" "+row.Pattern] = true
	}
	seen := map[string]bool{}
	for _, reg := range registrations {
		key := reg.Method + " " + reg.Path
		if seen[key] {
			t.Errorf("duplicate route registration %s", key)
		}
		seen[key] = true
		if !want[key] {
			t.Errorf("unexpected route registration %s in %s", key, reg.File)
		}
	}
	for _, row := range matrixEndpoints {
		key := row.Method + " " + row.Pattern
		if !seen[key] {
			t.Errorf("endpoint %s is not registered", key)
		}
	}
	docBytes, err := os.ReadFile(filepath.Join(dir, "doc.go"))
	if err != nil {
		t.Fatalf("read doc.go: %v", err)
	}
	docRows := map[string]bool{}
	for _, line := range strings.Split(string(docBytes), "\n") {
		trimmed := strings.TrimLeft(strings.TrimPrefix(line, "//"), " \t")
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		parts := strings.Split(trimmed, "|")
		if len(parts) < 3 {
			continue
		}
		if cell := strings.TrimSpace(parts[1]); strings.Contains(cell, "/repos/{owner}/{repo}") {
			docRows[cell] = true
		}
	}
	for _, row := range matrixEndpoints {
		key := row.Method + " /repos/{owner}/{repo}" + row.suffix()
		if !docRows[key] {
			t.Errorf("doc.go lacks endpoint row %q", key)
		}
		delete(docRows, key)
	}
	for extra := range docRows {
		t.Errorf("doc.go has unexpected endpoint row %q", extra)
	}
}

type matrixSourceRoute struct{ Method, Path, File string }

func matrixPackageDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(file)
}

func matrixPackageFiles(t *testing.T, dir string, tests bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || (!tests && strings.HasSuffix(name, "_test.go")) {
			continue
		}
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

func matrixSourceRoutes(t *testing.T, dir string) []matrixSourceRoute {
	t.Helper()
	fset := token.NewFileSet()
	var out []matrixSourceRoute
	for _, path := range matrixPackageFiles(t, dir, false) {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		base := filepath.Base(path)
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || ident.Name != "s" {
				return true
			}
			switch sel.Sel.Name {
			case "route":
				if len(call.Args) >= 1 {
					if p, ok := matrixStringLiteral(call.Args[0]); ok {
						out = append(out, matrixSourceRoute{Method: http.MethodGet, Path: p, File: base})
					}
				}
			case "writeRoute":
				if len(call.Args) >= 2 {
					m, mok := matrixHTTPMethod(call.Args[0])
					p, pok := matrixStringLiteral(call.Args[1])
					if mok && pok {
						out = append(out, matrixSourceRoute{Method: m, Path: p, File: base})
					}
				}
			case "routeWithCanonical":
				if len(call.Args) >= 4 {
					m, mok := matrixHTTPMethod(call.Args[0])
					p, pok := matrixStringLiteral(call.Args[1])
					if mok && pok {
						out = append(out, matrixSourceRoute{Method: m, Path: p, File: base})
					}
				}
			}
			return true
		})
	}
	return out
}

func matrixHTTPMethod(expr ast.Expr) (string, bool) {
	if lit, ok := matrixStringLiteral(expr); ok {
		return strings.ToUpper(lit), true
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != "http" {
		return "", false
	}
	switch sel.Sel.Name {
	case "MethodGet":
		return http.MethodGet, true
	case "MethodPost":
		return http.MethodPost, true
	case "MethodPatch":
		return http.MethodPatch, true
	case "MethodDelete":
		return http.MethodDelete, true
	default:
		return "", false
	}
}

func matrixStringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

func TestCompatibilityExportsDocsAndImports(t *testing.T) {
	dir := matrixPackageDir(t)
	fset := token.NewFileSet()
	for _, path := range matrixPackageFiles(t, dir, true) {
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, spec := range file.Imports {
			imp, _ := strconv.Unquote(spec.Path.Value)
			if strings.HasPrefix(imp, "github.com/wangzw/devflow/") {
				t.Errorf("%s imports module package %s", filepath.Base(path), imp)
			}
		}
	}
	for _, path := range matrixPackageFiles(t, dir, false) {
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		base := filepath.Base(path)
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if matrixExportedFunc(d) && !matrixHasDoc(d.Doc) {
					t.Errorf("%s: exported func %s lacks doc comment", base, d.Name.Name)
				}
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || !ast.IsExported(ts.Name.Name) {
						continue
					}
					if !matrixHasDoc(ts.Doc) && !matrixHasDoc(d.Doc) {
						t.Errorf("%s: exported type %s lacks doc comment", base, ts.Name.Name)
					}
					switch typ := ts.Type.(type) {
					case *ast.StructType:
						matrixCheckExportedFields(t, base, ts.Name.Name, typ.Fields)
					case *ast.InterfaceType:
						matrixCheckExportedFields(t, base, ts.Name.Name, typ.Methods)
					}
				}
			}
		}
	}
}

func matrixExportedFunc(d *ast.FuncDecl) bool {
	if !ast.IsExported(d.Name.Name) {
		return false
	}
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return true
	}
	return matrixEmbeddedName(d.Recv.List[0].Type) != ""
}

func matrixCheckExportedFields(t *testing.T, file, owner string, fields *ast.FieldList) {
	t.Helper()
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			if name := matrixEmbeddedName(field.Type); name != "" && !matrixHasDoc(field.Doc) && !matrixHasDoc(field.Comment) {
				t.Errorf("%s: exported field %s.%s lacks doc comment", file, owner, name)
			}
			continue
		}
		for _, name := range field.Names {
			if ast.IsExported(name.Name) && !matrixHasDoc(field.Doc) && !matrixHasDoc(field.Comment) {
				t.Errorf("%s: exported field %s.%s lacks doc comment", file, owner, name.Name)
			}
		}
	}
}

func matrixEmbeddedName(expr ast.Expr) string {
	switch v := expr.(type) {
	case *ast.Ident:
		if ast.IsExported(v.Name) {
			return v.Name
		}
	case *ast.StarExpr:
		return matrixEmbeddedName(v.X)
	case *ast.IndexExpr:
		return matrixEmbeddedName(v.X)
	}
	return ""
}

func matrixHasDoc(cg *ast.CommentGroup) bool {
	return cg != nil && strings.TrimSpace(cg.Text()) != ""
}
