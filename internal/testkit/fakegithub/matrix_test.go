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
	"sync/atomic"
	"testing"
	"time"
)

// compatibilityServerSurface freezes the exported Server methods documented in
// interfaces.md sections 1 and 2.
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
	SetRequiredCheckFailure(string, string, string)
	SetChecks(string, string, ...CheckRun)
	CompleteCheck(string, string, int64, string)
	SetCommitStatuses(string, string, ...Status)
	SetWorkflowRuns(string, ...WorkflowRun)
	SetJobs(string, int64, ...Job)
	SetJobLog(string, int64, string)
	SetInProgressJobs(string, int)
	SetRunners(string, ...Runner)
	SetAbnormalPaginationAfter(int)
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
	_ RemoteBridge                               = (*refTestBridge)(nil)
	_ RemoteComparer                             = (*refTestBridge)(nil)
	_ RefUpdateFailure                           = testRefUpdateFailure{}
)

const (
	matrixWritableProject = "acme/writable"
	matrixReadOnlyProject = "acme/readonly"
	matrixMainSHA         = "1111111111111111111111111111111111111111"
	matrixFeatureSHA      = "2222222222222222222222222222222222222222"
	matrixTopicSHA        = "3333333333333333333333333333333333333333"
	matrixNextSHA         = "4444444444444444444444444444444444444444"
)

type matrixEndpoint struct {
	Name       string
	Method     string
	Pattern    string
	Route      string
	Path       string
	Query      string
	Body       string
	Want       int
	NoRedirect bool
}

func (r matrixEndpoint) isWrite() bool {
	return r.Method != http.MethodGet
}

func (r matrixEndpoint) routeSuffix() string {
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
	{Name: "ref-update", Method: http.MethodPatch, Pattern: "/git/refs/heads/{branch...}", Path: "/git/refs/heads/feature", Body: fmt.Sprintf(`{"sha":%q,"force":false}`, matrixNextSHA), Want: http.StatusOK},
	{Name: "ref-delete", Method: http.MethodDelete, Pattern: "/git/refs/heads/{branch...}", Path: "/git/refs/heads/topic", Want: http.StatusNoContent},
	{Name: "run-rerun", Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/rerun-failed-jobs", Path: "/actions/runs/9001/rerun-failed-jobs", Want: http.StatusCreated},
	{Name: "run-cancel", Method: http.MethodPost, Pattern: "/actions/runs/{run_id}/cancel", Path: "/actions/runs/9002/cancel", Want: http.StatusAccepted},
}

func newMatrixBridge() *refTestBridge {
	bridge := newRefTestBridge(map[string]string{
		"main":    matrixMainSHA,
		"feature": matrixFeatureSHA,
		"topic":   matrixTopicSHA,
	})
	bridge.setField(func(b *refTestBridge) {
		b.compare["main...feature"] = "ahead"
	})
	return bridge
}

func seedMatrixProject(s *Server, project string) {
	s.SetIssue(project, Issue{Number: 1, Title: "matrix issue"})
	s.SetPullRequest(project, PullRequest{
		Number: 2, Title: "existing pull", Head: "topic", HeadSHA: matrixTopicSHA,
		Base: "main", State: "open",
	})
	s.SetChecks(project, matrixMainSHA, CheckRun{
		ID: 700, Name: "ci", Status: "completed", Conclusion: "success",
		AppID: 5, CheckSuiteID: 900,
	})
	s.SetCommitStatuses(project, matrixMainSHA, Status{
		ID: 800, Context: "ci/status", State: "success", Description: "passed",
	})
	s.SetWorkflowRuns(project,
		WorkflowRun{
			ID: 9001, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure",
			HeadBranch: "train/main/seg-1", HeadSHA: matrixMainSHA, CheckSuiteID: 900, RunAttempt: 1,
		},
		WorkflowRun{
			ID: 9002, Name: "ci", Event: "push", Status: "in_progress",
			HeadBranch: "feature", HeadSHA: matrixFeatureSHA, CheckSuiteID: 901, RunAttempt: 1,
		},
	)
	s.SetJobs(project, 9001, Job{
		ID: 9101, Name: "test", Status: "completed", Conclusion: "failure",
		Labels: []string{"self-hosted"}, Steps: []Step{{Name: "run", Status: "completed", Conclusion: "failure"}},
	})
	s.SetJobs(project, 9002, Job{
		ID: 9102, Name: "build", Status: "in_progress", Labels: []string{"self-hosted"},
	})
	s.SetJobLog(project, 9101, "matrix log line\n")
	s.SetRunners(project, Runner{
		ID: 9201, Name: "runner-1", Status: "online", Labels: []string{"self-hosted"},
	})
	s.SetProtection(project, "main", RequiredCheck{Context: "ci", AppID: 5})
	s.SetRuleset(project, "main", RequiredCheck{Context: "ci", AppID: 5})
}

func matrixNewServer(tb testing.TB, project string, writeEnabled bool) (*Server, *refTestBridge) {
	bridge := newMatrixBridge()
	s := New(tb, nil)
	s.SetRepo(project, Repo{
		ID: 11, DefaultBranch: "main", WriteEnabled: writeEnabled, Remote: bridge,
	})
	seedMatrixProject(s, project)
	return s, bridge
}

func matrixNewGateServer(tb testing.TB) (*Server, *refTestBridge) {
	bridge := newMatrixBridge()
	s := New(tb, nil)
	s.SetRepo(matrixWritableProject, Repo{
		ID: 11, DefaultBranch: "main", WriteEnabled: true, Remote: bridge,
	})
	s.SetRepo(matrixReadOnlyProject, Repo{
		ID: 12, DefaultBranch: "main", Remote: bridge,
	})
	seedMatrixProject(s, matrixWritableProject)
	seedMatrixProject(s, matrixReadOnlyProject)
	return s, bridge
}

func matrixEndpointURL(s *Server, project string, row matrixEndpoint) string {
	raw := s.URL() + "/repos/" + project + row.Path
	if row.Query != "" {
		raw += "?" + row.Query
	}
	return raw
}

func matrixEndpointRequest(t *testing.T, s *Server, project string, row matrixEndpoint) (*http.Response, []byte) {
	t.Helper()
	client := testClient
	if row.NoRedirect {
		client = noRedirectClient()
	}
	var body []byte
	var headers map[string]string
	if row.Body != "" {
		body = []byte(row.Body)
		headers = map[string]string{"Content-Type": "application/json"}
	}
	return doBodyRequest(t, client, row.Method, matrixEndpointURL(s, project, row), body, headers)
}

func TestCompatibilityReadOnlyEndpointMatrix(t *testing.T) {
	tb := newRecordingTB(t)
	defer tb.runCleanups()
	s, _ := matrixNewServer(tb, matrixReadOnlyProject, false)

	if s.WritesEnabled(matrixReadOnlyProject) {
		t.Error("WritesEnabled = true for a default read-only project")
	}
	meta, ok := s.RepoDetails(matrixReadOnlyProject)
	if !ok || meta.WriteEnabled || meta.Remote == nil {
		t.Fatalf("RepoDetails = %+v ok=%v, want read-only repo with remote", meta, ok)
	}

	for _, row := range matrixEndpoints {
		resp, body := matrixEndpointRequest(t, s, matrixReadOnlyProject, row)
		want := row.Want
		if row.isWrite() {
			want = http.StatusNotImplemented
		}
		if resp.StatusCode != want {
			t.Errorf("%s (%s %s): status = %d, want %d (body %s)", row.Name, row.Method, row.Path, resp.StatusCode, want, body)
		}
		if row.isWrite() && string(body) != `{"message":"Not Implemented"}` {
			t.Errorf("%s: body = %q, want Not Implemented message", row.Name, body)
		}
	}

	reqs := s.Requests()
	if len(reqs) != len(matrixEndpoints) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(matrixEndpoints))
	}
	for i, row := range matrixEndpoints {
		req := reqs[i]
		wantModelled := !row.isWrite()
		wantRoute := ""
		wantStatus := row.Want
		if wantModelled {
			wantRoute = "/repos/" + matrixReadOnlyProject + row.routeSuffix()
		} else {
			wantStatus = http.StatusNotImplemented
		}
		var wantBody []byte
		if row.Body != "" {
			wantBody = []byte(row.Body)
		}
		if req.Method != row.Method || req.Path != "/repos/"+matrixReadOnlyProject+row.Path || req.Query != row.Query {
			t.Errorf("request %d (%s) identity = %s %s?%s, want %s %s?%s", i, row.Name, req.Method, req.Path, req.Query, row.Method, "/repos/"+matrixReadOnlyProject+row.Path, row.Query)
		}
		if req.Modelled != wantModelled || req.Route != wantRoute || req.Status != wantStatus {
			t.Errorf("request %d (%s) modelled/route/status = %t/%q/%d, want %t/%q/%d", i, row.Name, req.Modelled, req.Route, req.Status, wantModelled, wantRoute, wantStatus)
		}
		if string(req.Body) != string(wantBody) || (len(wantBody) == 0 && req.Body != nil) {
			t.Errorf("request %d (%s) body = %q, want %q (nil=%t)", i, row.Name, req.Body, wantBody, req.Body == nil)
		}
		if req.Seq != i+1 {
			t.Errorf("request %d (%s) seq = %d, want %d", i, row.Name, req.Seq, i+1)
		}
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report unmodelled writes")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "received unmodelled requests") {
		t.Errorf("cleanup message %q lacks unmodelled requests heading", joined)
	}
	for _, row := range matrixEndpoints {
		if !row.isWrite() {
			continue
		}
		line := row.Method + " /repos/" + matrixReadOnlyProject + row.Path
		if row.Query != "" {
			line += "?" + row.Query
		}
		if !strings.Contains(joined, line) {
			t.Errorf("cleanup message %q lacks write %q", joined, line)
		}
	}
	if strings.Contains(joined, "GET ") {
		t.Errorf("cleanup message %q reports modelled reads", joined)
	}
}

func TestCompatibilityWritableEndpointMatrix(t *testing.T) {
	s, _ := matrixNewServer(t, matrixWritableProject, true)

	for _, row := range matrixEndpoints {
		resp, body := matrixEndpointRequest(t, s, matrixWritableProject, row)
		if resp.StatusCode != row.Want {
			t.Errorf("%s (%s %s): status = %d, want %d (body %s)", row.Name, row.Method, row.Path, resp.StatusCode, row.Want, body)
		}
	}

	reqs := s.Requests()
	if len(reqs) != len(matrixEndpoints) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(matrixEndpoints))
	}
	for i, row := range matrixEndpoints {
		req := reqs[i]
		wantRoute := "/repos/" + matrixWritableProject + row.routeSuffix()
		var wantBody []byte
		if row.Body != "" {
			wantBody = []byte(row.Body)
		}
		if req.Method != row.Method || req.Path != "/repos/"+matrixWritableProject+row.Path || req.Query != row.Query {
			t.Errorf("request %d (%s) identity = %s %s?%s, want %s %s?%s", i, row.Name, req.Method, req.Path, req.Query, row.Method, "/repos/"+matrixWritableProject+row.Path, row.Query)
		}
		if !req.Modelled || req.Route != wantRoute || req.Status != row.Want {
			t.Errorf("request %d (%s) modelled/route/status = %t/%q/%d, want true/%q/%d", i, row.Name, req.Modelled, req.Route, req.Status, wantRoute, row.Want)
		}
		if string(req.Body) != string(wantBody) || (len(wantBody) == 0 && req.Body != nil) {
			t.Errorf("request %d (%s) body = %q, want %q (nil=%t)", i, row.Name, req.Body, wantBody, req.Body == nil)
		}
		if req.Seq != i+1 {
			t.Errorf("request %d (%s) seq = %d, want %d", i, row.Name, req.Seq, i+1)
		}
	}
}

func TestCompatibilityPerProjectWriteGateMatrix(t *testing.T) {
	tb := newRecordingTB(t)
	defer tb.runCleanups()
	s, _ := matrixNewGateServer(tb)

	if !s.WritesEnabled(matrixWritableProject) {
		t.Error("WritesEnabled = false for enabled project")
	}
	if s.WritesEnabled(matrixReadOnlyProject) {
		t.Error("WritesEnabled = true for read-only sibling project")
	}

	var writeRows []matrixEndpoint
	for _, row := range matrixEndpoints {
		if row.isWrite() {
			writeRows = append(writeRows, row)
		}
	}

	for _, row := range writeRows {
		resp, body := matrixEndpointRequest(t, s, matrixReadOnlyProject, row)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s on read-only project: status = %d, want 501 (body %s)", row.Name, resp.StatusCode, body)
		}
		resp, body = matrixEndpointRequest(t, s, matrixWritableProject, row)
		if resp.StatusCode != row.Want {
			t.Errorf("%s on writable project: status = %d, want %d (body %s)", row.Name, resp.StatusCode, row.Want, body)
		}
	}

	reqs := s.Requests()
	if len(reqs) != len(writeRows)*2 {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(writeRows)*2)
	}
	for i, row := range writeRows {
		readOnlyReq := reqs[i*2]
		writableReq := reqs[i*2+1]
		if readOnlyReq.Modelled || readOnlyReq.Route != "" || readOnlyReq.Status != http.StatusNotImplemented {
			t.Errorf("%s read-only request = %+v, want unmodelled 501", row.Name, readOnlyReq)
		}
		wantRoute := "/repos/" + matrixWritableProject + row.routeSuffix()
		if !writableReq.Modelled || writableReq.Route != wantRoute || writableReq.Status != row.Want {
			t.Errorf("%s writable request = %+v, want modelled %d route %q", row.Name, writableReq, row.Want, wantRoute)
		}
	}

	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report read-only sibling writes")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	for _, row := range writeRows {
		line := row.Method + " /repos/" + matrixReadOnlyProject + row.Path
		if !strings.Contains(joined, line) {
			t.Errorf("cleanup message %q lacks read-only write %q", joined, line)
		}
	}
	if strings.Contains(joined, "/repos/"+matrixWritableProject) {
		t.Errorf("cleanup message %q reports writable project requests", joined)
	}
}

func TestCompatibilityExportedDocs(t *testing.T) {
	dir := matrixPackageDir(t)
	fset := token.NewFileSet()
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
				switch d.Tok {
				case token.TYPE:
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
				case token.CONST, token.VAR:
					for _, spec := range d.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for _, name := range vs.Names {
							if !ast.IsExported(name.Name) {
								continue
							}
							if !matrixHasDoc(vs.Doc) && !matrixHasDoc(vs.Comment) && !matrixHasDoc(d.Doc) {
								t.Errorf("%s: exported value %s lacks doc comment", base, name.Name)
							}
						}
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
	return ast.IsExported(matrixEmbeddedName(d.Recv.List[0].Type))
}

func matrixCheckExportedFields(t *testing.T, file, owner string, fields *ast.FieldList) {
	t.Helper()
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			name := matrixEmbeddedName(field.Type)
			if ast.IsExported(name) && !matrixHasDoc(field.Doc) && !matrixHasDoc(field.Comment) {
				t.Errorf("%s: exported embedded field %s.%s lacks doc comment", file, owner, name)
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
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	case *ast.StarExpr:
		return matrixEmbeddedName(v.X)
	default:
		return ""
	}
}

func matrixHasDoc(cg *ast.CommentGroup) bool {
	return cg != nil && strings.TrimSpace(cg.Text()) != ""
}

type matrixSourceRoute struct {
	Method    string
	Path      string
	Canonical string
	File      string
}

func TestCompatibilityEndpointMatrixMatchesRegistrationsAndDocs(t *testing.T) {
	dir := matrixPackageDir(t)
	registrations := matrixSourceRoutes(t, dir)

	expected := make(map[string]matrixEndpoint, len(matrixEndpoints))
	for _, row := range matrixEndpoints {
		key := row.Method + " " + row.Pattern
		if _, dup := expected[key]; dup {
			t.Fatalf("matrixTest: duplicate expected endpoint %s", key)
		}
		expected[key] = row
	}

	seen := map[string]matrixSourceRoute{}
	for _, reg := range registrations {
		key := reg.Method + " " + reg.Path
		if previous, dup := seen[key]; dup {
			t.Errorf("duplicate route registration %s in %s and %s", key, previous.File, reg.File)
			continue
		}
		seen[key] = reg
		row, ok := expected[key]
		if !ok {
			t.Errorf("unexpected route registration %s in %s", key, reg.File)
			continue
		}
		if got, want := normalizeRouteSuffix(reg.Canonical), row.routeSuffix(); got != want {
			t.Errorf("route %s canonical suffix = %q, want %q", key, got, want)
		}
	}
	for key := range expected {
		if _, ok := seen[key]; !ok {
			t.Errorf("matrix endpoint %s is not registered in package source", key)
		}
	}

	metadataKeys := map[string]bool{}
	for _, reg := range registrations {
		if reg.File != "metadata.go" {
			continue
		}
		metadataKeys[reg.Method+" "+reg.Path] = true
	}
	wantMetadata := map[string]bool{
		"GET /branches/{branch}/protection": true,
		"GET /rules/branches/{branch}":      true,
	}
	if len(metadataKeys) != len(wantMetadata) {
		t.Errorf("metadata.go registers %v, want only %v", metadataKeys, wantMetadata)
	}
	for key := range wantMetadata {
		if !metadataKeys[key] {
			t.Errorf("metadata.go does not register %s", key)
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
		cell := strings.TrimSpace(parts[1])
		if strings.Contains(cell, "/repos/{owner}/{repo}") {
			docRows[cell] = true
		}
	}
	for _, row := range matrixEndpoints {
		want := row.Method + " /repos/{owner}/{repo}" + row.routeSuffix()
		if !docRows[want] {
			t.Errorf("doc.go endpoint matrix lacks row %q", want)
		}
	}
	if len(docRows) != len(matrixEndpoints) {
		t.Errorf("doc.go endpoint matrix has %d rows, want %d: %v", len(docRows), len(matrixEndpoints), docRows)
	}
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
				if len(call.Args) < 1 {
					return true
				}
				path, ok := matrixStringLiteral(call.Args[0])
				if !ok {
					return true
				}
				out = append(out, matrixSourceRoute{
					Method: http.MethodGet, Path: path, Canonical: path, File: base,
				})
			case "writeRoute":
				if len(call.Args) < 2 {
					return true
				}
				method, ok := matrixHTTPMethod(call.Args[0])
				if !ok {
					return true
				}
				path, ok := matrixStringLiteral(call.Args[1])
				if !ok {
					return true
				}
				out = append(out, matrixSourceRoute{
					Method: method, Path: path, Canonical: path, File: base,
				})
			case "routeWithCanonical":
				if len(call.Args) < 4 {
					return true
				}
				method, ok := matrixHTTPMethod(call.Args[0])
				if !ok {
					return true
				}
				path, ok := matrixStringLiteral(call.Args[1])
				if !ok {
					return true
				}
				canonical := path
				if value, ok := matrixStringLiteral(call.Args[2]); ok {
					canonical = value
				}
				out = append(out, matrixSourceRoute{
					Method: method, Path: path, Canonical: canonical, File: base,
				})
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
	case "MethodPut":
		return http.MethodPut, true
	case "MethodHead":
		return http.MethodHead, true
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
	if err != nil {
		return "", false
	}
	return value, true
}

func TestCompatibilityNoProductionImports(t *testing.T) {
	dir := matrixPackageDir(t)
	fset := token.NewFileSet()
	for _, path := range matrixPackageFiles(t, dir, true) {
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", path, err)
			}
			if strings.HasPrefix(importPath, "github.com/wangzw/devflow/") {
				t.Errorf("%s imports module package %s", filepath.Base(path), importPath)
			}
		}
	}
}

func TestCompatibilityExportedSurface(t *testing.T) {
	if HookBefore != 0 || HookAfter != 1 {
		t.Errorf("HookPoint values = %d/%d, want 0/1", HookBefore, HookAfter)
	}
	_ = Repo{
		ID: 1, DefaultBranch: "main", Private: true,
		Heads: func() map[string]string { return nil }, WriteEnabled: true,
		Remote: nil, AbnormalPaginationAfter: 1,
	}
	_ = Issue{Number: 1, Title: "issue", State: "open", Labels: []string{"bug"}, Type: "Bug"}
	_ = PullRequest{
		Number: 1, Title: "pull", Body: "body", Head: "feature", HeadSHA: "sha",
		Base: "main", State: "open", CreatedAt: time.Time{}, UpdatedAt: time.Time{},
	}
	_ = RequiredCheck{Context: "ci", AppID: 5}
	_ = CheckRunOutput{Title: "title", Summary: "summary"}
	_ = CheckRun{
		ID: 1, Name: "ci", Status: "completed", Conclusion: "success", AppID: 5,
		CheckSuiteID: 9, HeadSHA: "sha", StartedAt: time.Time{}, CompletedAt: time.Time{},
		DetailsURL: "https://example.test/check", Output: CheckRunOutput{},
	}
	_ = Status{
		ID: 1, Context: "ci", State: "success", Description: "ok",
		TargetURL: "https://example.test/status", CreatedAt: time.Time{},
	}
	_ = Step{Name: "run", Status: "completed", Conclusion: "success"}
	_ = Runner{ID: 1, Name: "runner", Status: "online", Busy: true, Labels: []string{"x"}}
	_ = WorkflowRun{
		ID: 1, Name: "ci", Branch: "main", HeadBranch: "main", HeadSHA: "sha",
		Event: "push", Status: "completed", Conclusion: "success", Attempt: 1,
		RunAttempt: 1, CheckSuiteID: 9, PullRequests: []int{1},
		CreatedAt: time.Time{}, StartedAt: time.Time{}, UpdatedAt: time.Time{},
		URL: "https://example.test/run", Jobs: []Job{},
	}
	_ = Job{
		ID: 1, RunID: 1, Name: "job", Status: "completed", Conclusion: "success",
		Labels: []string{"x"}, Steps: []Step{}, URL: "https://example.test/job",
		StartedAt: time.Time{}, CompletedAt: time.Time{},
	}
	_ = Request{
		Method: "GET", Path: "/repos/acme/repo", Query: "", Header: http.Header{},
		Status: 200, Modelled: true, At: time.Time{}, Seq: 1, Body: []byte{},
		Route: "/repos/acme/repo",
	}
	_ = Fault{
		Kind: "server-error", RetryAfter: time.Second, NoHint: true, Path: "/repos/acme/repo",
		Times: 1, Endpoint: "GET /repos/{owner}/{repo}", Status: 500, Body: "{}",
		Headers: map[string]string{"X-Test": "1"}, Delay: time.Millisecond, ApplyThenFail: true,
	}
}

func TestCompatibilitySetterMatrix(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, s *Server, bridge *refTestBridge)
	}{
		{
			name: "New",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				if s.URL() == "" {
					t.Error("URL is empty")
				}
			},
		},
		{
			name: "SetRepo",
			run: func(t *testing.T, s *Server, bridge *refTestBridge) {
				s.SetRepo("acme/repo", Repo{
					ID: 7, DefaultBranch: "develop", WriteEnabled: true,
					Remote: bridge, AbnormalPaginationAfter: 2,
				})
				meta, ok := s.RepoDetails("acme/repo")
				if !ok || meta.ID != 7 || meta.DefaultBranch != "develop" || !meta.WriteEnabled ||
					meta.Remote != bridge || meta.AbnormalPaginationAfter != 2 {
					t.Errorf("RepoDetails = %+v ok=%v, want SetRepo fields", meta, ok)
				}
			},
		},
		{
			name: "Rename",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.Rename("acme/repo", "acme/renamed")
				if _, ok := s.RepoDetails("acme/renamed"); !ok {
					t.Error("RepoDetails after Rename = absent")
				}
			},
		},
		{
			name: "SetQuota",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetQuota(123, 45, time.Unix(1700000000, 0))
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.Header.Get("x-ratelimit-limit") != "123" ||
					resp.Header.Get("x-ratelimit-remaining") != "45" ||
					resp.Header.Get("x-ratelimit-reset") != "1700000000" {
					t.Errorf("quota headers = %q/%q/%q", resp.Header.Get("x-ratelimit-limit"), resp.Header.Get("x-ratelimit-remaining"), resp.Header.Get("x-ratelimit-reset"))
				}
			},
		},
		{
			name: "SetIssue",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "set"})
				if issues := s.Issues("acme/repo"); len(issues) != 1 || issues[0].Title != "set" {
					t.Errorf("Issues after SetIssue = %+v", issues)
				}
				if details := s.IssueDetails("acme/repo"); len(details) != 1 || details[0].Number != 1 {
					t.Errorf("IssueDetails after SetIssue = %+v", details)
				}
			},
		},
		{
			name: "Issues",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "listed"})
				issues := s.Issues("acme/repo")
				if len(issues) != 1 || issues[0].Title != "listed" {
					t.Errorf("Issues = %+v, want one listed issue", issues)
				}
			},
		},
		{
			name: "SetPullRequest",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetPullRequest("acme/repo", PullRequest{Number: 1, Title: "pull"})
				if pulls := s.PullRequests("acme/repo"); len(pulls) != 1 || pulls[0].Title != "pull" {
					t.Errorf("PullRequests after SetPullRequest = %+v", pulls)
				}
			},
		},
		{
			name: "PullRequests",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetPullRequest("acme/repo", PullRequest{Number: 1, Title: "pull"})
				pulls := s.PullRequests("acme/repo")
				if len(pulls) != 1 || pulls[0].Number != 1 {
					t.Errorf("PullRequests = %+v, want one pull", pulls)
				}
			},
		},
		{
			name: "SetRun",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetRun("acme/repo", WorkflowRun{ID: 404, Name: "legacy", Status: "completed", Conclusion: "success"})
				resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/actions/runs/404", nil)
				if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"legacy"`) {
					t.Errorf("SetRun read status=%d body=%s", resp.StatusCode, body)
				}
			},
		},
		{
			name: "SetChecks",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetChecks("acme/repo", "head", CheckRun{ID: 1, Name: "ci", Status: "in_progress"})
				status, body := matrixGet(t, s, "/repos/acme/repo/commits/head/check-runs")
				if status != http.StatusOK || !strings.Contains(string(body), `"name":"ci"`) {
					t.Errorf("SetChecks read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "CompleteCheck",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetChecks("acme/repo", "head", CheckRun{ID: 1, Name: "ci", Status: "in_progress"})
				s.CompleteCheck("acme/repo", "head", 1, "success")
				status, body := matrixGet(t, s, "/repos/acme/repo/commits/head/check-runs")
				if status != http.StatusOK || !strings.Contains(string(body), `"conclusion":"success"`) {
					t.Errorf("CompleteCheck read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetCommitStatuses",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetCommitStatuses("acme/repo", "head", Status{ID: 2, Context: "ci", State: "success"})
				status, body := matrixGet(t, s, "/repos/acme/repo/commits/head/status")
				if status != http.StatusOK || !strings.Contains(string(body), `"context":"ci"`) {
					t.Errorf("SetCommitStatuses read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetWorkflowRuns",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetWorkflowRuns("acme/repo", WorkflowRun{ID: 100, Name: "wf", Event: "push", Status: "completed", Conclusion: "success"})
				status, body := matrixGet(t, s, "/repos/acme/repo/actions/runs/100")
				if status != http.StatusOK || !strings.Contains(string(body), `"name":"wf"`) {
					t.Errorf("SetWorkflowRuns read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetJobs",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetWorkflowRuns("acme/repo", WorkflowRun{ID: 100, Name: "wf", Event: "push", Status: "completed", Conclusion: "success"})
				s.SetJobs("acme/repo", 100, Job{ID: 101, Name: "job", Status: "completed", Conclusion: "success"})
				status, body := matrixGet(t, s, "/repos/acme/repo/actions/runs/100/jobs")
				if status != http.StatusOK || !strings.Contains(string(body), `"name":"job"`) {
					t.Errorf("SetJobs read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetJobLog",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetJobLog("acme/repo", 101, "job log text")
				status, body := matrixGet(t, s, "/repos/acme/repo/actions/jobs/101/logs/content")
				if status != http.StatusOK || string(body) != "job log text" {
					t.Errorf("SetJobLog read status=%d body=%q", status, body)
				}
			},
		},
		{
			name: "SetInProgressJobs",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetInProgressJobs("acme/repo", 2)
				status, body := matrixGet(t, s, "/repos/acme/repo/actions/runs?status=in_progress")
				if status != http.StatusOK || !strings.Contains(string(body), `"name":"in-progress"`) {
					t.Errorf("SetInProgressJobs read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetRunners",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetRunners("acme/repo", Runner{ID: 201, Name: "runner", Status: "online", Busy: true, Labels: []string{"x"}})
				status, body := matrixGet(t, s, "/repos/acme/repo/actions/runners")
				if status != http.StatusOK || !strings.Contains(string(body), `"name":"runner"`) {
					t.Errorf("SetRunners read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetProtection",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetProtection("acme/repo", "main", RequiredCheck{Context: "ci", AppID: 5})
				status, body := matrixGet(t, s, "/repos/acme/repo/branches/main/protection")
				if status != http.StatusOK || !strings.Contains(string(body), `"context":"ci"`) {
					t.Errorf("SetProtection read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetRuleset",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetRuleset("acme/repo", "main", RequiredCheck{Context: "ci", AppID: 5})
				status, body := matrixGet(t, s, "/repos/acme/repo/rules/branches/main")
				if status != http.StatusOK || !strings.Contains(string(body), `"context":"ci"`) {
					t.Errorf("SetRuleset read status=%d body=%s", status, body)
				}
			},
		},
		{
			name: "SetPushRestriction",
			run: func(t *testing.T, s *Server, bridge *refTestBridge) {
				s.SetPushRestriction("acme/repo", "main", "rule")
				resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), nil)
				if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"ProtectedBranch"`) {
					t.Errorf("SetPushRestriction status=%d body=%s", resp.StatusCode, body)
				}
				if updates := bridge.updateSnapshot(); len(updates) != 0 {
					t.Errorf("SetPushRestriction reached remote: %+v", updates)
				}
			},
		},
		{
			name: "SetRequiredCheckFailure",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetRequiredCheckFailure("acme/repo", "main", `Required status check "ci" is failing.`)
				resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), nil)
				if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "Required status check") {
					t.Errorf("SetRequiredCheckFailure status=%d body=%s", resp.StatusCode, body)
				}
			},
		},
		{
			name: "EnableWrites",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.DisableWrites("acme/repo")
				s.EnableWrites("acme/repo")
				if !s.WritesEnabled("acme/repo") {
					t.Error("WritesEnabled = false after EnableWrites")
				}
			},
		},
		{
			name: "DisableWrites",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.DisableWrites("acme/repo")
				if s.WritesEnabled("acme/repo") {
					t.Error("WritesEnabled = true after DisableWrites")
				}
			},
		},
		{
			name: "WritesEnabled",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				if !s.WritesEnabled("acme/repo") {
					t.Error("WritesEnabled = false for enabled project")
				}
				s.DisableWrites("acme/repo")
				if s.WritesEnabled("acme/repo") {
					t.Error("WritesEnabled = true after disable")
				}
			},
		},
		{
			name: "SetAbnormalPaginationAfter",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "one"})
				s.SetAbnormalPaginationAfter(1)
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/issues?per_page=1&page=1", nil)
				if next := parseLinks(t, resp.Header.Get("Link"))["next"]; next == nil {
					t.Errorf("SetAbnormalPaginationAfter next link = nil, header %q", resp.Header.Get("Link"))
				}
			},
		},
		{
			name: "Fail",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.Fail(Fault{Kind: "server-error"})
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.StatusCode != http.StatusBadGateway {
					t.Errorf("Fail server-error status = %d, want 502", resp.StatusCode)
				}
				s.Fail(Fault{})
				resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.StatusCode != http.StatusOK {
					t.Errorf("Fail clear status = %d, want 200", resp.StatusCode)
				}
			},
		},
		{
			name: "Inject",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}", Status: http.StatusServiceUnavailable, Times: 2})
				left := s.UnconsumedFaults()
				if len(left) != 1 || left[0].Times != 2 || left[0].Status != http.StatusServiceUnavailable {
					t.Errorf("UnconsumedFaults after Inject = %+v", left)
				}
			},
		},
		{
			name: "ClearFaults",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}", Status: http.StatusServiceUnavailable})
				s.ClearFaults()
				if left := s.UnconsumedFaults(); len(left) != 0 {
					t.Errorf("UnconsumedFaults after ClearFaults = %+v", left)
				}
			},
		},
		{
			name: "UnconsumedFaults",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}", Status: http.StatusServiceUnavailable})
				left := s.UnconsumedFaults()
				if len(left) != 1 || left[0].Times != 1 {
					t.Fatalf("UnconsumedFaults = %+v, want one fault", left)
				}
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.StatusCode != http.StatusServiceUnavailable {
					t.Errorf("injected fault status = %d, want 503", resp.StatusCode)
				}
				if left = s.UnconsumedFaults(); len(left) != 0 {
					t.Errorf("UnconsumedFaults after consumption = %+v", left)
				}
			},
		},
		{
			name: "AbortAt",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				var calls atomic.Int32
				s.AbortAt("GET /repos/{owner}/{repo}", HookBefore, func() bool {
					calls.Add(1)
					return true
				})
				if resp, _, err := maybeRequest(t, http.MethodGet, s.URL()+"/repos/acme/repo", nil, nil); err == nil {
					t.Fatalf("aborted request returned usable response %d", resp.StatusCode)
				}
				deadline := time.Now().Add(time.Second)
				for calls.Load() != 1 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if calls.Load() != 1 {
					t.Errorf("AbortAt hook calls = %d, want 1", calls.Load())
				}
			},
		},
		{
			name: "KillAt",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				var calls atomic.Int32
				s.KillAt("GET /repos/{owner}/{repo}", HookAfter, func() { calls.Add(1) })
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.StatusCode != http.StatusOK || calls.Load() != 1 {
					t.Errorf("KillAt status=%d calls=%d, want 200/1", resp.StatusCode, calls.Load())
				}
			},
		},
		{
			name: "KillOn",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				var calls atomic.Int32
				s.KillOn("GET /repos/{owner}/{repo}", func() { calls.Add(1) })
				resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if resp.StatusCode != http.StatusOK || calls.Load() != 1 {
					t.Errorf("KillOn status=%d calls=%d, want 200/1", resp.StatusCode, calls.Load())
				}
			},
		},
		{
			name: "Requests",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				if reqs := s.Requests(); len(reqs) != 1 || reqs[0].Path != "/repos/acme/repo" {
					t.Errorf("Requests = %+v, want one recorded request", reqs)
				}
			},
		},
		{
			name: "RequestNotification",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				ch := s.RequestNotification()
				request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
				select {
				case <-ch:
				default:
					t.Error("RequestNotification channel was not closed after a request")
				}
			},
		},
		{
			name: "CreateIssue",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				detail := s.CreateIssue("acme/repo", IssueDetail{Issue: Issue{Title: "created"}})
				if detail.Number != 1 || detail.Title != "created" {
					t.Errorf("CreateIssue = %+v, want number 1 created", detail)
				}
				if details := s.IssueDetails("acme/repo"); len(details) != 1 || details[0].Title != "created" {
					t.Errorf("IssueDetails after CreateIssue = %+v", details)
				}
			},
		},
		{
			name: "ChangeIssue",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "before"})
				err := s.ChangeIssue("acme/repo", 1, func(d *IssueDetail) {
					d.Title = "after"
					d.State = "closed"
				})
				if err != nil {
					t.Fatalf("ChangeIssue: %v", err)
				}
				details := s.IssueDetails("acme/repo")
				if len(details) != 1 || details[0].Title != "after" || details[0].State != "closed" {
					t.Errorf("IssueDetails after ChangeIssue = %+v", details)
				}
			},
		},
		{
			name: "Comment",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue"})
				if err := s.Comment("acme/repo", 1, "alice", "hello"); err != nil {
					t.Fatalf("Comment: %v", err)
				}
				details := s.IssueDetails("acme/repo")
				if len(details) != 1 || len(details[0].Comments) != 1 || details[0].Comments[0].Body != "hello" {
					t.Errorf("IssueDetails after Comment = %+v", details)
				}
			},
		},
		{
			name: "AddComment",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue"})
				s.AddComment("acme/repo", 1, "added")
				details := s.IssueDetails("acme/repo")
				if len(details) != 1 || len(details[0].Comments) != 1 || details[0].Comments[0].Body != "added" {
					t.Errorf("IssueDetails after AddComment = %+v", details)
				}
			},
		},
		{
			name: "EditComment",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "issue"})
				s.AddComment("acme/repo", 1, "before")
				s.EditComment("acme/repo", 1, 1, "edited")
				details := s.IssueDetails("acme/repo")
				if len(details) != 1 || len(details[0].Comments) != 1 || details[0].Comments[0].Body != "edited" {
					t.Errorf("IssueDetails after EditComment = %+v", details)
				}
			},
		},
		{
			name: "PullRequestComments",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetPullRequest("acme/repo", PullRequest{Number: 1, Title: "pull"})
				s.AddComment("acme/repo", 1, "pr note")
				comments := s.PullRequestComments("acme/repo", 1)
				if len(comments) != 1 || comments[0].Body != "pr note" {
					t.Errorf("PullRequestComments = %+v, want one pr note", comments)
				}
			},
		},
		{
			name: "IssueDetails",
			run: func(t *testing.T, s *Server, _ *refTestBridge) {
				s.SetIssue("acme/repo", Issue{Number: 1, Title: "detail"})
				details := s.IssueDetails("acme/repo")
				if len(details) != 1 || details[0].Title != "detail" {
					t.Errorf("IssueDetails = %+v, want one detail", details)
				}
			},
		},
		{
			name: "RepoDetails",
			run: func(t *testing.T, s *Server, bridge *refTestBridge) {
				meta, ok := s.RepoDetails("acme/repo")
				if !ok || meta.ID != 7 || meta.Remote != bridge {
					t.Errorf("RepoDetails = %+v ok=%v, want repo 7 with remote", meta, ok)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := newRefTestBridge(map[string]string{
				"main": "main-sha", "feature": "feature-sha", "topic": "topic-sha",
			})
			bridge.setField(func(b *refTestBridge) {
				b.compare["main...feature"] = "ahead"
			})
			s := New(t, nil)
			s.SetRepo("acme/repo", Repo{ID: 7, DefaultBranch: "main", WriteEnabled: true, Remote: bridge})
			tc.run(t, s, bridge)
		})
	}
}

func matrixGet(t *testing.T, s *Server, path string) (int, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, s.URL()+path, nil)
	return resp.StatusCode, body
}

func matrixPackageDir(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate matrix_test.go")
	}
	return filepath.Dir(filename)
}

func matrixPackageFiles(t *testing.T, dir string, includeTests bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		if !includeTests && strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		out = append(out, filepath.Join(dir, entry.Name()))
	}
	return out
}
