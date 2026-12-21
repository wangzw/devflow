package fakegithub

import (
	"fmt"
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

const (
	matrixWritable = "acme/writable"
	matrixReadOnly = "acme/readonly"
	matrixMain     = "1111111111111111111111111111111111111111"
	matrixFeature  = "2222222222222222222222222222222222222222"
	matrixTopic    = "3333333333333333333333333333333333333333"
	matrixNext     = "4444444444444444444444444444444444444444"
)

type matrixEndpoint struct {
	Name, Method, Pattern, Route, Path, Query, Body string
	Want                                            int
	NoRedirect                                      bool
}

func (r matrixEndpoint) isWrite() bool { return r.Method != http.MethodGet }
func (r matrixEndpoint) suffix() string {
	if r.Route != "" {
		return normalizeRouteSuffix(r.Route)
	}
	return normalizeRouteSuffix(r.Pattern)
}

var matrixEndpoints = []matrixEndpoint{
	{Name: "repo", Method: http.MethodGet, Pattern: "", Path: "", Want: http.StatusOK},
	{Name: "branch-head", Method: http.MethodGet, Pattern: "/git/ref/heads/{ref...}", Path: "/git/ref/heads/feature", Want: http.StatusOK},
	{Name: "compare", Method: http.MethodGet, Pattern: "/compare/{range}", Route: "/compare/{base}...{head}", Path: "/compare/main...feature", Want: http.StatusOK},
	{Name: "pull-list", Method: http.MethodGet, Pattern: "/pulls", Path: "/pulls", Query: "state=all", Want: http.StatusOK},
	{Name: "check-runs", Method: http.MethodGet, Pattern: "/commits/{ref}/check-runs", Path: "/commits/main/check-runs", Want: http.StatusOK},
	{Name: "combined-status", Method: http.MethodGet, Pattern: "/commits/{ref}/status", Path: "/commits/main/status", Want: http.StatusOK},
	{Name: "commit-statuses", Method: http.MethodGet, Pattern: "/commits/{ref}/statuses", Path: "/commits/main/statuses", Want: http.StatusOK},
	{Name: "workflow-runs", Method: http.MethodGet, Pattern: "/actions/runs", Path: "/actions/runs", Query: "per_page=100", Want: http.StatusOK},
	{Name: "workflow-run", Method: http.MethodGet, Pattern: "/actions/runs/{run_id}", Path: "/actions/runs/9001", Want: http.StatusOK},
	{Name: "workflow-run-attempt", Method: http.MethodGet, Pattern: "/actions/runs/{run_id}/attempts/{attempt_number}", Path: "/actions/runs/9001/attempts/1", Want: http.StatusOK},
	{Name: "workflow-run-jobs", Method: http.MethodGet, Pattern: "/actions/runs/{run_id}/jobs", Path: "/actions/runs/9001/jobs", Want: http.StatusOK},
	{Name: "job-logs-redirect", Method: http.MethodGet, Pattern: "/actions/jobs/{job_id}/logs", Path: "/actions/jobs/9101/logs", Want: http.StatusFound, NoRedirect: true},
	{Name: "job-logs-content", Method: http.MethodGet, Pattern: "/actions/jobs/{job_id}/logs/content", Path: "/actions/jobs/9101/logs/content", Query: "max_bytes=8", Want: http.StatusOK},
	{Name: "runners", Method: http.MethodGet, Pattern: "/actions/runners", Path: "/actions/runners", Want: http.StatusOK},
	{Name: "branch-protection", Method: http.MethodGet, Pattern: "/branches/{branch}/protection", Path: "/branches/main/protection", Want: http.StatusOK},
	{Name: "branch-rules", Method: http.MethodGet, Pattern: "/rules/branches/{branch}", Path: "/rules/branches/main", Want: http.StatusOK},
	{Name: "issue-list", Method: http.MethodGet, Pattern: "/issues", Path: "/issues", Want: http.StatusOK},
	{Name: "issue-comments", Method: http.MethodGet, Pattern: "/issues/comments", Path: "/issues/comments", Want: http.StatusOK},
	{Name: "issue", Method: http.MethodGet, Pattern: "/issues/{number}", Path: "/issues/1", Want: http.StatusOK},
	{Name: "issue-events", Method: http.MethodGet, Pattern: "/issues/{number}/events", Path: "/issues/1/events", Want: http.StatusOK},
	{Name: "pull-create", Method: http.MethodPost, Pattern: "/pulls", Path: "/pulls", Body: `{"title":"matrix pull","head":"feature","base":"main"}`, Want: http.StatusCreated},
	{Name: "pull-close", Method: http.MethodPatch, Pattern: "/pulls/{number}", Path: "/pulls/3", Body: `{"state":"closed"}`, Want: http.StatusOK},
	{Name: "ref-update", Method: http.MethodPatch, Pattern: "/git/refs/heads/{branch...}", Path: "/git/refs/heads/feature", Body: fmt.Sprintf(`{"sha":%q,"force":false}`, matrixNext), Want: http.StatusOK},
	{Name: "ref-delete", Method: http.MethodDelete, Pattern: "/git/refs/heads/{branch...}", Path: "/git/refs/heads/topic", Want: http.StatusNoContent},
	{Name: "run-rerun", Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/rerun-failed-jobs", Path: "/actions/runs/9001/rerun-failed-jobs", Want: http.StatusCreated},
	{Name: "run-cancel", Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/cancel", Path: "/actions/runs/9002/cancel", Want: http.StatusAccepted},
}

func matrixNewServer(tb testing.TB, project string, writes bool) *Server {
	bridge := newTestBridge(map[string]string{"main": matrixMain, "feature": matrixFeature, "topic": matrixTopic})
	bridge.compare["main...feature"] = "ahead"
	s := New(tb, nil)
	s.SetRepo(project, Repo{ID: 11, DefaultBranch: "main", WriteEnabled: writes, Remote: bridge})
	s.SetIssue(project, Issue{Number: 1, Title: "matrix issue"})
	s.SetPullRequest(project, PullRequest{Number: 2, Title: "existing pull", Head: "topic", HeadSHA: matrixTopic, Base: "main", State: "open"})
	s.SetChecks(project, matrixMain, CheckRun{ID: 700, Name: "ci", Status: "completed", Conclusion: "success", AppID: 5, CheckSuiteID: 900})
	s.SetCommitStatuses(project, matrixMain, Status{ID: 800, Context: "ci/status", State: "success", Description: "passed"})
	s.SetWorkflowRuns(project,
		WorkflowRun{ID: 9001, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure", HeadBranch: "train/main/seg-1", HeadSHA: matrixMain, CheckSuiteID: 900, RunAttempt: 1},
		WorkflowRun{ID: 9002, Name: "ci", Event: "push", Status: "in_progress", HeadBranch: "feature", HeadSHA: matrixFeature, CheckSuiteID: 901, RunAttempt: 1})
	s.SetJobs(project, 9001, Job{ID: 9101, Name: "test", Status: "completed", Conclusion: "failure", Labels: []string{"self-hosted"}, Steps: []Step{{Name: "run", Status: "completed", Conclusion: "failure"}}})
	s.SetJobs(project, 9002, Job{ID: 9102, Name: "build", Status: "in_progress", Labels: []string{"self-hosted"}})
	s.SetJobLog(project, 9101, "matrix log line\n")
	s.SetRunners(project, Runner{ID: 9201, Name: "runner-1", Status: "online", Labels: []string{"self-hosted"}})
	s.SetProtection(project, "main", RequiredCheck{Context: "ci", AppID: 5})
	s.SetRuleset(project, "main", RequiredCheck{Context: "ci", AppID: 5})
	return s
}

func matrixRequest(t *testing.T, s *Server, project string, row matrixEndpoint) (*http.Response, []byte) {
	t.Helper()
	client := testClient
	if row.NoRedirect {
		client = noRedirectClient()
	}
	raw := s.URL() + "/repos/" + project + row.Path
	if row.Query != "" {
		raw += "?" + row.Query
	}
	if row.Body != "" {
		return doBodyRequest(t, client, row.Method, raw, []byte(row.Body), map[string]string{"Content-Type": "application/json"})
	}
	return doBodyRequest(t, client, row.Method, raw, nil, nil)
}

func TestCompatibilityEndpointMatrix(t *testing.T) {
	tb := newRecordingTB(t)
	s := matrixNewServer(tb, matrixReadOnly, false)
	if s.WritesEnabled(matrixReadOnly) {
		t.Error("default project has writes enabled")
	}
	for _, row := range matrixEndpoints {
		resp, body := matrixRequest(t, s, matrixReadOnly, row)
		want := row.Want
		if row.isWrite() {
			want = http.StatusNotImplemented
		}
		if resp.StatusCode != want {
			t.Errorf("read-only %s status=%d want %d body=%s", row.Name, resp.StatusCode, want, body)
		}
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Error("read-only cleanup did not report unmodelled writes")
	}

	w := matrixNewServer(t, matrixWritable, true)
	for _, row := range matrixEndpoints {
		resp, body := matrixRequest(t, w, matrixWritable, row)
		if resp.StatusCode != row.Want {
			t.Errorf("writable %s status=%d want %d body=%s", row.Name, resp.StatusCode, row.Want, body)
		}
	}
	for _, rec := range w.Requests() {
		if rec.Method != http.MethodGet && (!rec.Modelled || rec.Route == "") {
			t.Errorf("write record not modelled/route: %+v", rec)
		}
	}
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
