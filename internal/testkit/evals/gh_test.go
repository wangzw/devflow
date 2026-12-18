package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func TestMain(m *testing.M) {
	Main(m)
}

const (
	testGHToken   = "eval-gh-token-literal"
	testGHSession = "engineer-1-k7f2"
	testGHProject = "acme/demo"
)

type evalTestClock struct {
	mu sync.Mutex
	at time.Time
}

func newEvalTestClock(at time.Time) *evalTestClock {
	return &evalTestClock{at: at}
}

func (c *evalTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *evalTestClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

func requireJQ(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("jq is required for the fake gh tests: %v", err)
	}
}

type ghFixture struct {
	t       *testing.T
	clk     *evalTestClock
	gh      *fakegithub.Server
	ctrl    *Control
	bin     string
	project string
	token   string
	session string
	cwd     string
	home    string
	baseEnv []string
}

func newGHFixture(t *testing.T) *ghFixture {
	t.Helper()
	requireJQ(t)
	clk := newEvalTestClock(time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC))
	srv := fakegithub.New(t, clk.Now)
	srv.SetRepo(testGHProject, fakegithub.Repo{ID: 3, DefaultBranch: "main"})
	return newGHFixtureFrom(t, clk, srv)
}

func newGHFixtureFrom(t *testing.T, clk *evalTestClock, srv *fakegithub.Server) *ghFixture {
	t.Helper()
	ctrl, err := NewControl(&ControlOptions{GitHub: srv, Session: testGHSession, Now: clk.Now})
	if err != nil {
		t.Fatalf("NewControl: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(exe, bin); err != nil {
		t.Fatalf("symlink fake gh: %v", err)
	}
	cwd := t.TempDir()
	home := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GORACE=atexit_sleep_ms=0",
		ControlURLEnv + "=" + ctrl.URL(),
		GHAuthEnv + "=" + testGHToken,
		"DEVFLOW_SESSION=" + testGHSession,
		"GH_REPO=" + testGHProject,
	}
	return &ghFixture{
		t:       t,
		clk:     clk,
		gh:      srv,
		ctrl:    ctrl,
		bin:     bin,
		project: testGHProject,
		token:   testGHToken,
		session: testGHSession,
		cwd:     cwd,
		home:    home,
		baseEnv: env,
	}
}

func (f *ghFixture) run(args ...string) (string, string, int) {
	f.t.Helper()
	return f.runIn(f.baseEnv, f.cwd, "", args...)
}

func (f *ghFixture) runStdin(stdin string, args ...string) (string, string, int) {
	f.t.Helper()
	return f.runIn(f.baseEnv, f.cwd, stdin, args...)
}

func (f *ghFixture) runIn(env []string, cwd, stdin string, args ...string) (string, string, int) {
	f.t.Helper()
	stdout, stderr, code, err := execFakeGH(f.bin, env, cwd, stdin, args...)
	if err != nil {
		f.t.Fatalf("running fake gh %v: %v", args, err)
	}
	return stdout, stderr, code
}

func execFakeGH(bin string, env []string, cwd, stdin string, args ...string) (string, string, int, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Dir = cwd
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			err = nil
		}
	}
	return stdout.String(), stderr.String(), code, err
}

func envWithout(env []string, prefixes ...string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		skip := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(entry, prefix) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	return out
}

func mustParseJSON(t *testing.T, raw string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatalf("decode JSON %q: %v", raw, err)
	}
}

// TestGHIssueCommands covers issue create, edit, comment, close, reopen, view
// and list, including body files, stdin, labels, assignees and jq.
func TestGHIssueCommands(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)

	createdAt := f.clk.Now()
	out, errOut, code := f.run("issue", "create", "--title", "First issue", "--body", "Body text", "--label", "Task,in-progress", "--assignee", "@me", "--type", "Task")
	if code != 0 || errOut != "" {
		t.Fatalf("issue create exit %d stderr %q", code, errOut)
	}
	if out != "https://github.com/acme/demo/issues/1\n" {
		t.Errorf("issue create stdout = %q", out)
	}
	details := f.gh.IssueDetails(f.project)
	if len(details) != 1 {
		t.Fatalf("issues = %d, want 1", len(details))
	}
	first := details[0]
	if first.Title != "First issue" || first.Body != "Body text" || first.Type != "Task" || first.State != "open" {
		t.Errorf("created issue = %+v", first)
	}
	if !slices.Equal(first.Labels, []string{"Task", "in-progress"}) || !slices.Equal(first.Assignees, []string{testGHSession}) {
		t.Errorf("created labels/assignees = %v/%v", first.Labels, first.Assignees)
	}
	actions := f.ctrl.Actions()
	if len(actions) != 1 {
		t.Fatalf("actions = %d, want 1", len(actions))
	}
	action := actions[0]
	if action.Kind != KindGH || action.Name != "issue create" || !action.OK || !action.Start.Equal(createdAt) || !action.End.Equal(createdAt) {
		t.Errorf("create action = %+v", action)
	}

	if err := os.WriteFile(filepath.Join(f.cwd, "body.md"), []byte("from file"), 0o600); err != nil {
		t.Fatalf("write body file: %v", err)
	}
	out, errOut, code = f.run("issue", "create", "-t", "Second issue", "-F", "body.md", "-l", "from-file")
	if code != 0 {
		t.Fatalf("issue create file exit %d stderr %q", code, errOut)
	}
	if out != "https://github.com/acme/demo/issues/2\n" {
		t.Errorf("second issue stdout = %q", out)
	}
	out, errOut, code = f.runStdin("from stdin", "issue", "create", "--title", "Third issue", "--body-file", "-")
	if code != 0 {
		t.Fatalf("issue create stdin exit %d stderr %q", code, errOut)
	}
	if out != "https://github.com/acme/demo/issues/3\n" {
		t.Errorf("third issue stdout = %q", out)
	}
	details = f.gh.IssueDetails(f.project)
	if details[1].Body != "from file" || !slices.Equal(details[1].Labels, []string{"from-file"}) || details[2].Body != "from stdin" {
		t.Errorf("body file/stdin issues = %+v / %+v", details[1], details[2])
	}

	editedAt := f.clk.Advance(time.Minute)
	out, errOut, code = f.run("issue", "edit", "1", "--title", "Renamed", "--body", "New body", "--add-label", "needs-acceptance", "--remove-label", "in-progress", "--add-assignee", "reviewer", "--remove-assignee", "@me", "--type", "Bug")
	if code != 0 || errOut != "" || out != "" {
		t.Fatalf("issue edit exit %d stdout %q stderr %q", code, out, errOut)
	}
	first = f.gh.IssueDetails(f.project)[0]
	if first.Title != "Renamed" || first.Body != "New body" || first.Type != "Bug" {
		t.Errorf("edited issue = %+v", first)
	}
	if !slices.Equal(first.Labels, []string{"Task", "needs-acceptance"}) || !slices.Equal(first.Assignees, []string{"reviewer"}) {
		t.Errorf("edited labels/assignees = %v/%v", first.Labels, first.Assignees)
	}
	if !first.UpdatedAt.Equal(editedAt) {
		t.Errorf("edited UpdatedAt = %v, want %v", first.UpdatedAt, editedAt)
	}

	out, errOut, code = f.run("issue", "comment", "1", "--body", "looks good")
	if code != 0 || !strings.HasPrefix(out, "https://github.com/acme/demo/issues/1#issuecomment-") {
		t.Fatalf("issue comment exit %d stdout %q stderr %q", code, out, errOut)
	}
	first = f.gh.IssueDetails(f.project)[0]
	if len(first.Comments) != 1 || first.Comments[0].Author != testGHSession || first.Comments[0].Body != "looks good" {
		t.Errorf("comment = %+v", first.Comments)
	}

	closedAt := f.clk.Advance(time.Minute)
	_, errOut, code = f.run("issue", "close", "1", "--reason", "not planned", "--comment", "closing note")
	if code != 0 || errOut != "" {
		t.Fatalf("issue close exit %d stderr %q", code, errOut)
	}
	first = f.gh.IssueDetails(f.project)[0]
	if first.State != "closed" || first.StateReason != "not_planned" || !first.ClosedAt.Equal(closedAt) {
		t.Errorf("closed issue = %+v", first)
	}
	if len(first.Comments) != 2 || first.Comments[1].Body != "closing note" || first.Comments[1].Author != testGHSession {
		t.Errorf("closing comments = %+v", first.Comments)
	}

	reopenedAt := f.clk.Advance(time.Minute)
	_, errOut, code = f.run("issue", "reopen", "1", "--comment", "reopen note")
	if code != 0 || errOut != "" {
		t.Fatalf("issue reopen exit %d stderr %q", code, errOut)
	}
	first = f.gh.IssueDetails(f.project)[0]
	if first.State != "open" || first.StateReason != "" || !first.ClosedAt.IsZero() {
		t.Errorf("reopened issue = %+v", first)
	}
	if len(first.ReopenedAt) != 1 || !first.ReopenedAt[0].Equal(reopenedAt) {
		t.Errorf("ReopenedAt = %v, want [%v]", first.ReopenedAt, reopenedAt)
	}
	if len(first.Comments) != 3 || first.Comments[2].Body != "reopen note" {
		t.Errorf("reopen comments = %+v", first.Comments)
	}

	if _, errOut, code = f.run("issue", "close", "2", "--reason", "completed"); code != 0 {
		t.Fatalf("issue close completed exit %d stderr %q", code, errOut)
	}
	if _, _, code = f.run("issue", "reopen", "2"); code != 0 {
		t.Fatalf("issue reopen 2 exit %d", code)
	}
	if _, errOut, code = f.run("issue", "close", "2", "--reason", "duplicate"); code != 0 {
		t.Fatalf("issue close duplicate exit %d stderr %q", code, errOut)
	}
	second := f.gh.IssueDetails(f.project)[1]
	if second.State != "closed" || second.StateReason != "duplicate" {
		t.Errorf("second issue after close = %+v", second)
	}

	out, errOut, code = f.run("issue", "view", "1", "--json", "number,title,state,body,labels,assignees,comments,stateReason,url")
	if code != 0 || errOut != "" {
		t.Fatalf("issue view exit %d stderr %q", code, errOut)
	}
	var viewed map[string]any
	mustParseJSON(t, out, &viewed)
	if viewed["number"] != float64(1) || viewed["title"] != "Renamed" || viewed["state"] != "OPEN" || viewed["body"] != "New body" {
		t.Errorf("issue view = %v", viewed)
	}
	if viewed["stateReason"] != nil {
		t.Errorf("open issue stateReason = %v, want null", viewed["stateReason"])
	}
	labels, _ := viewed["labels"].([]any)
	if len(labels) != 2 || labels[0].(map[string]any)["name"] != "Task" || labels[1].(map[string]any)["name"] != "needs-acceptance" {
		t.Errorf("view labels = %v", labels)
	}
	assignees, _ := viewed["assignees"].([]any)
	if len(assignees) != 1 || assignees[0].(map[string]any)["login"] != "reviewer" {
		t.Errorf("view assignees = %v", assignees)
	}
	comments, _ := viewed["comments"].([]any)
	if len(comments) != 3 || comments[1].(map[string]any)["author"].(map[string]any)["login"] != testGHSession {
		t.Errorf("view comments = %v", comments)
	}

	out, errOut, code = f.run("issue", "view", "1", "--json", "title", "--jq", ".title")
	if code != 0 || out != "Renamed\n" {
		t.Errorf("issue view jq exit %d stdout %q stderr %q", code, out, errOut)
	}

	out, errOut, code = f.run("issue", "view", "1")
	plainWant := "title:\tRenamed\nstate:\tOPEN\nlabels:\tTask, needs-acceptance\ncomments:\t3\nassignees:\treviewer\nnumber:\t1\n--\nNew body\n"
	if code != 0 || errOut != "" || out != plainWant {
		t.Errorf("plain issue view exit %d stdout %q stderr %q, want %q", code, out, errOut, plainWant)
	}
	out, errOut, code = f.run("issue", "view", "1", "--comments")
	commentsWant := plainWant + "--\n" + testGHSession + " commented:\nlooks good\n" +
		"--\n" + testGHSession + " commented:\nclosing note\n" +
		"--\n" + testGHSession + " commented:\nreopen note\n"
	if code != 0 || errOut != "" || out != commentsWant {
		t.Errorf("issue view --comments exit %d stdout %q stderr %q, want %q", code, out, errOut, commentsWant)
	}

	out, _, code = f.run("issue", "list", "--state", "all", "--json", "number,title,state")
	if code != 0 {
		t.Fatalf("issue list exit %d", code)
	}
	var listed []map[string]any
	mustParseJSON(t, out, &listed)
	if len(listed) != 3 || listed[0]["number"] != float64(3) || listed[1]["number"] != float64(2) || listed[2]["number"] != float64(1) {
		t.Errorf("issue list = %v", listed)
	}
	if listed[2]["state"] != "OPEN" || listed[1]["state"] != "CLOSED" {
		t.Errorf("issue list states = %v", listed)
	}
	out, _, code = f.run("issue", "list", "--state", "open", "--label", "needs-acceptance", "--json", "number")
	if code != 0 {
		t.Fatalf("issue list label exit %d", code)
	}
	var byLabel []map[string]any
	mustParseJSON(t, out, &byLabel)
	if len(byLabel) != 1 || byLabel[0]["number"] != float64(1) {
		t.Errorf("issue list by label = %v", byLabel)
	}
	out, _, code = f.run("issue", "list", "--state", "all", "--json", "number", "--jq", "map(.number) | sort | join(\",\")")
	if code != 0 || out != "1,2,3\n" {
		t.Errorf("issue list jq exit %d stdout %q", code, out)
	}

	if _, errOut, code = f.run("issue", "create", "--title", "Default close", "--body", "body"); code != 0 {
		t.Fatalf("create default close exit %d stderr %q", code, errOut)
	}
	if _, errOut, code = f.run("issue", "close", "4"); code != 0 {
		t.Fatalf("close without reason exit %d stderr %q", code, errOut)
	}
	defaultClosed := f.gh.IssueDetails(f.project)[3]
	if defaultClosed.State != "closed" || defaultClosed.StateReason != "completed" {
		t.Errorf("close without reason = %+v, want completed", defaultClosed)
	}
	out, errOut, code = f.run("issue", "view", "4", "--json", "state,stateReason")
	if code != 0 || errOut != "" {
		t.Fatalf("issue view default close exit %d stderr %q", code, errOut)
	}
	var defaultView map[string]any
	mustParseJSON(t, out, &defaultView)
	if defaultView["state"] != "CLOSED" || defaultView["stateReason"] != "COMPLETED" {
		t.Errorf("issue view default close = %v, want CLOSED/COMPLETED", defaultView)
	}
}

// TestGHIssueSubIssues checks parent flags on issue create and edit.
func TestGHIssueSubIssues(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)

	if _, errOut, code := f.run("issue", "create", "--title", "Parent", "--body", "parent"); code != 0 {
		t.Fatalf("create parent exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("issue", "create", "--title", "Child", "--body", "child", "--parent", "1"); code != 0 {
		t.Fatalf("create child exit %d stderr %q", code, errOut)
	}
	if details := f.gh.IssueDetails(f.project); len(details) != 2 || details[1].Parent != 1 {
		t.Fatalf("child issue after create = %+v, want parent 1", details)
	}
	if _, errOut, code := f.run("issue", "edit", "1", "--remove-sub-issue", "2"); code != 0 {
		t.Fatalf("remove sub-issue exit %d stderr %q", code, errOut)
	}
	if got := f.gh.IssueDetails(f.project)[1].Parent; got != 0 {
		t.Errorf("parent after remove-sub-issue = %d, want 0", got)
	}
	if _, errOut, code := f.run("issue", "edit", "1", "--add-sub-issue", "2"); code != 0 {
		t.Fatalf("add sub-issue exit %d stderr %q", code, errOut)
	}
	if got := f.gh.IssueDetails(f.project)[1].Parent; got != 1 {
		t.Errorf("parent after add-sub-issue = %d, want 1", got)
	}
	if _, errOut, code := f.run("issue", "edit", "2", "--remove-parent"); code != 0 {
		t.Fatalf("remove parent exit %d stderr %q", code, errOut)
	}
	if got := f.gh.IssueDetails(f.project)[1].Parent; got != 0 {
		t.Errorf("parent after remove-parent = %d, want 0", got)
	}
	if _, errOut, code := f.run("issue", "edit", "2", "--parent", "1"); code != 0 {
		t.Fatalf("edit parent exit %d stderr %q", code, errOut)
	}
	if got := f.gh.IssueDetails(f.project)[1].Parent; got != 1 {
		t.Errorf("parent after edit --parent = %d, want 1", got)
	}
}

// TestGHIssueParentCycleChecks checks that parent and sub-issue edits reject
// self-parenting and ancestor cycles without changing stored parents.
func TestGHIssueParentCycleChecks(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)

	for _, title := range []string{"one", "two", "three", "four"} {
		if _, errOut, code := f.run("issue", "create", "--title", title, "--body", "body"); code != 0 {
			t.Fatalf("create %s exit %d stderr %q", title, code, errOut)
		}
	}
	for _, edit := range [][]string{
		{"issue", "edit", "2", "--parent", "1"},
		{"issue", "edit", "3", "--parent", "2"},
	} {
		if _, errOut, code := f.run(edit...); code != 0 {
			t.Fatalf("%v exit %d stderr %q", edit, code, errOut)
		}
	}
	wantParents := []int{0, 1, 2, 0}
	checkParents := func(label string) {
		t.Helper()
		details := f.gh.IssueDetails(f.project)
		if len(details) != len(wantParents) {
			t.Fatalf("%s: issues = %d, want %d", label, len(details), len(wantParents))
		}
		for i, want := range wantParents {
			if details[i].Number != i+1 || details[i].Parent != want {
				t.Errorf("%s: issue #%d parent = %d, want %d", label, details[i].Number, details[i].Parent, want)
			}
		}
	}
	checkParents("seed chain")

	rejects := []struct {
		name string
		args []string
		want string
	}{
		{"self parent", []string{"issue", "edit", "1", "--parent", "1"}, "own parent"},
		{"two-node cycle", []string{"issue", "edit", "1", "--parent", "2"}, "cycle"},
		{"ancestor cycle", []string{"issue", "edit", "1", "--parent", "3"}, "cycle"},
		{"self sub-issue", []string{"issue", "edit", "1", "--add-sub-issue", "1"}, "own sub-issue"},
		{"sub-issue cycle", []string{"issue", "edit", "3", "--add-sub-issue", "1"}, "cycle"},
		{"multi-number parent", []string{"issue", "edit", "1", "4", "--parent", "4"}, "own parent"},
		{"multi-child sub-issue", []string{"issue", "edit", "1", "--add-sub-issue", "4", "--add-sub-issue", "1"}, "own sub-issue"},
	}
	for _, tc := range rejects {
		if _, errOut, code := f.run(tc.args...); code == 0 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d stderr %q, want nonzero with %q", tc.name, code, errOut, tc.want)
		}
		checkParents(tc.name)
	}

	out, errOut, code := f.run("issue", "view", "1", "--json", "parent,subIssues")
	if code != 0 || errOut != "" {
		t.Fatalf("issue view after rejections exit %d stdout %q stderr %q", code, out, errOut)
	}
	var view map[string]any
	mustParseJSON(t, out, &view)
	if view["parent"] != nil {
		t.Errorf("issue 1 parent = %v, want null", view["parent"])
	}
	subIssues, _ := view["subIssues"].([]any)
	if len(subIssues) != 1 || subIssues[0].(map[string]any)["number"] != float64(2) {
		t.Errorf("issue 1 subIssues = %v, want only #2", view["subIssues"])
	}

	if _, errOut, code := f.run("issue", "edit", "2", "--parent", "1"); code != 0 {
		t.Fatalf("idempotent parent exit %d stderr %q", code, errOut)
	}
	checkParents("idempotent parent")
	wantParents = []int{0, 1, 1, 0}
	if _, errOut, code := f.run("issue", "edit", "3", "--parent", "1"); code != 0 {
		t.Fatalf("valid reparent exit %d stderr %q", code, errOut)
	}
	checkParents("valid reparent")
	wantParents = []int{0, 1, 1, 1}
	if _, errOut, code := f.run("issue", "edit", "1", "--add-sub-issue", "4"); code != 0 {
		t.Fatalf("valid add sub-issue exit %d stderr %q", code, errOut)
	}
	checkParents("valid add sub-issue")
}

// TestGHLabels covers label creation, updating, listing and issue label aggregation.
func TestGHLabels(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)

	if _, errOut, code := f.run("label", "create", "in-progress", "--description", "Being worked on", "--color", "1D76DB"); code != 0 {
		t.Fatalf("label create exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("label", "create", "bug", "--color", "ff0000"); code != 0 {
		t.Fatalf("label create bug exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("label", "create", "bug", "--color", "000000"); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Errorf("duplicate label create exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("label", "create", "bug", "--description", "Defect", "--color", "00ff00", "--force"); code != 0 {
		t.Fatalf("label force create exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("label", "create", "bad", "--color", "xyz"); code == 0 || !strings.Contains(errOut, "color") {
		t.Errorf("invalid color exit %d stderr %q", code, errOut)
	}
	f.clk.Advance(time.Minute)
	if _, errOut, code := f.run("issue", "create", "--title", "Labeled", "--body", "body", "--label", "from-issue"); code != 0 {
		t.Fatalf("issue create exit %d stderr %q", code, errOut)
	}

	out, errOut, code := f.run("label", "list", "--json", "name,description,color")
	if code != 0 || errOut != "" {
		t.Fatalf("label list exit %d stderr %q", code, errOut)
	}
	var labels []map[string]any
	mustParseJSON(t, out, &labels)
	if len(labels) != 3 {
		t.Fatalf("labels = %v, want 3", labels)
	}
	byName := map[string]map[string]any{}
	for _, label := range labels {
		byName[label["name"].(string)] = label
	}
	if byName["bug"]["description"] != "Defect" || byName["bug"]["color"] != "00ff00" {
		t.Errorf("updated bug label = %v", byName["bug"])
	}
	if byName["in-progress"]["description"] != "Being worked on" || byName["in-progress"]["color"] != "1D76DB" {
		t.Errorf("in-progress label = %v", byName["in-progress"])
	}
	if _, ok := byName["from-issue"]; !ok {
		t.Errorf("label list lacks issue label: %v", labels)
	}

	out, _, code = f.run("label", "list", "--search", "progress", "--json", "name")
	if code != 0 {
		t.Fatalf("label search exit %d", code)
	}
	var searched []map[string]any
	mustParseJSON(t, out, &searched)
	if len(searched) != 1 || searched[0]["name"] != "in-progress" {
		t.Errorf("label search = %v", searched)
	}
	out, _, code = f.run("label", "list", "--json", "name", "--jq", "map(.name) | sort | join(\",\")")
	if code != 0 || out != "bug,from-issue,in-progress\n" {
		t.Errorf("label list jq exit %d stdout %q", code, out)
	}
	_, errOut, code = f.run("label", "create", "from-issue")
	if code == 0 || !strings.Contains(errOut, "already exists") {
		t.Errorf("label create for issue label exit %d stderr %q, want already exists", code, errOut)
	}
	_, errOut, code = f.run("label", "create", "FROM-ISSUE")
	if code == 0 || !strings.Contains(errOut, "already exists") {
		t.Errorf("case-insensitive label create for issue label exit %d stderr %q, want already exists", code, errOut)
	}
	_, errOut, code = f.run("label", "create", "from-issue", "--description", "Implicit label", "--color", "abcdef", "--force")
	if code != 0 {
		t.Fatalf("force create for issue label exit %d stderr %q", code, errOut)
	}
	out, errOut, code = f.run("label", "list", "--search", "from-issue", "--json", "name,description,color")
	if code != 0 || errOut != "" {
		t.Fatalf("label list after force exit %d stderr %q", code, errOut)
	}
	var forced []map[string]any
	mustParseJSON(t, out, &forced)
	if len(forced) != 1 || forced[0]["name"] != "from-issue" || forced[0]["description"] != "Implicit label" || forced[0]["color"] != "abcdef" {
		t.Errorf("forced issue label = %v", forced)
	}
}

// TestGHPRCommands covers pull request list, view and close.
func TestGHPRCommands(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	f.gh.SetPullRequest(f.project, fakegithub.PullRequest{
		Number: 5, Title: "First PR", Head: "feature/one", HeadSHA: "abc123", State: "open",
		CreatedAt: f.clk.Now(), UpdatedAt: f.clk.Now(),
	})
	later := f.clk.Advance(time.Minute)
	f.gh.SetPullRequest(f.project, fakegithub.PullRequest{
		Number: 7, Title: "Second PR", Head: "acme:feature/two", HeadSHA: "def456", State: "open",
		CreatedAt: later, UpdatedAt: later,
	})

	out, errOut, code := f.run("pr", "list", "--state", "open", "--head", "feature/one", "--json", "number,title,state,headRefName,headRefOid")
	if code != 0 || errOut != "" {
		t.Fatalf("pr list exit %d stderr %q", code, errOut)
	}
	var prs []map[string]any
	mustParseJSON(t, out, &prs)
	if len(prs) != 1 || prs[0]["number"] != float64(5) || prs[0]["state"] != "OPEN" || prs[0]["headRefName"] != "feature/one" || prs[0]["headRefOid"] != "abc123" {
		t.Errorf("pr list = %v", prs)
	}
	out, _, code = f.run("pr", "list", "--state", "open", "--json", "number", "--jq", "map(.number) | sort | join(\",\")")
	if code != 0 || out != "5,7\n" {
		t.Errorf("pr list jq exit %d stdout %q", code, out)
	}

	out, _, code = f.run("pr", "view", "5", "--json", "number,title,state,headRefName,headRefOid,url")
	if code != 0 {
		t.Fatalf("pr view exit %d", code)
	}
	var viewed map[string]any
	mustParseJSON(t, out, &viewed)
	if viewed["number"] != float64(5) || viewed["title"] != "First PR" || viewed["url"] != "https://github.com/acme/demo/pull/5" {
		t.Errorf("pr view = %v", viewed)
	}
	out, _, code = f.run("pr", "view", "feature/two", "--json", "number")
	if code != 0 {
		t.Fatalf("pr view branch exit %d", code)
	}
	var byBranch map[string]any
	mustParseJSON(t, out, &byBranch)
	if byBranch["number"] != float64(7) {
		t.Errorf("pr view by branch = %v", byBranch)
	}

	closedAt := f.clk.Advance(time.Minute)
	if _, errOut, code = f.run("pr", "close", "5", "--comment", "closing"); code != 0 {
		t.Fatalf("pr close exit %d stderr %q", code, errOut)
	}
	pulls := f.gh.PullRequests(f.project)
	if len(pulls) != 2 || pulls[0].Number != 5 || pulls[0].State != "closed" || !pulls[0].UpdatedAt.Equal(closedAt) {
		t.Errorf("pull requests after close = %+v", pulls)
	}
	prComments := f.gh.PullRequestComments(f.project, 5)
	if len(prComments) != 1 || prComments[0].Body != "closing" || prComments[0].Author != testGHSession || !prComments[0].CreatedAt.Equal(closedAt) {
		t.Errorf("PR comments after close = %+v", prComments)
	}
	out, errOut, code = f.run("pr", "view", "5", "--json", "number,comments")
	if code != 0 || errOut != "" {
		t.Fatalf("pr view comments exit %d stderr %q", code, errOut)
	}
	var viewedComments map[string]any
	mustParseJSON(t, out, &viewedComments)
	commentList, _ := viewedComments["comments"].([]any)
	if len(commentList) != 1 {
		t.Fatalf("pr view comments = %v", viewedComments)
	}
	commentObj := commentList[0].(map[string]any)
	if commentObj["body"] != "closing" || commentObj["author"].(map[string]any)["login"] != testGHSession {
		t.Errorf("pr view comment = %v", commentObj)
	}
	out, _, code = f.run("pr", "view", "5", "--comments")
	if code != 0 || !strings.Contains(out, "closing") {
		t.Errorf("pr view --comments exit %d stdout %q", code, out)
	}
	resp, err := http.Get(f.gh.URL() + "/repos/" + f.project + "/issues/comments")
	if err != nil {
		t.Fatalf("GET PR comments: %v", err)
	}
	var httpComments []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&httpComments); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode PR comments: %v", err)
	}
	_ = resp.Body.Close()
	if len(httpComments) != 1 || httpComments[0]["body"] != "closing" || httpComments[0]["user"].(map[string]any)["login"] != testGHSession {
		t.Errorf("HTTP PR comments = %v", httpComments)
	}
	out, _, code = f.run("pr", "list", "--state", "closed", "--json", "number")
	if code != 0 {
		t.Fatalf("pr list closed exit %d", code)
	}
	var closed []map[string]any
	mustParseJSON(t, out, &closed)
	if len(closed) != 1 || closed[0]["number"] != float64(5) {
		t.Errorf("closed pr list = %v", closed)
	}
	if _, errOut, code := f.run("pr", "close", "https://github.com/acme/demo/pull/7"); code != 0 {
		t.Fatalf("pr close url exit %d stderr %q", code, errOut)
	}
	if pulls = f.gh.PullRequests(f.project); pulls[1].State != "closed" {
		t.Errorf("pr 7 not closed after URL close: %+v", pulls[1])
	}
	if _, _, code := f.run("pr", "view", "99"); code == 0 {
		t.Error("pr view missing succeeded")
	}
}

// TestGHIssueCommentOnPRLink checks that commenting on a pull request through
// gh issue comment prints a link carrying the created comment id.
func TestGHIssueCommentOnPRLink(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	f.gh.SetPullRequest(f.project, fakegithub.PullRequest{
		Number: 5, Title: "First PR", Head: "feature/one", HeadSHA: "abc123", State: "open",
		CreatedAt: f.clk.Now(), UpdatedAt: f.clk.Now(),
	})
	if out, errOut, code := f.run("issue", "comment", "5", "--body", "first"); code != 0 || errOut != "" {
		t.Fatalf("first PR comment exit %d stdout %q stderr %q", code, out, errOut)
	}
	out, errOut, code := f.run("issue", "comment", "5", "--body", "second")
	if code != 0 || errOut != "" {
		t.Fatalf("second PR comment exit %d stdout %q stderr %q", code, out, errOut)
	}
	comments := f.gh.PullRequestComments(f.project, 5)
	if len(comments) != 2 || comments[1].ID == 0 || comments[1].Body != "second" {
		t.Fatalf("PR comments = %+v, want two comments ending with second", comments)
	}
	want := fmt.Sprintf("https://github.com/%s/issues/5#issuecomment-%d\n", f.project, comments[1].ID)
	if out != want {
		t.Errorf("issue comment on PR stdout = %q, want %q", out, want)
	}
}

// TestGHRepoViewAndAuth covers repo view and the auth token and status commands.
func TestGHRepoViewAndAuth(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	f.gh.SetRepo(testGHProject, fakegithub.Repo{ID: 3, DefaultBranch: "develop", Private: true})

	out, errOut, code := f.run("repo", "view", "--json", "name,nameWithOwner,owner,defaultBranchRef,isPrivate,url,id")
	if code != 0 || errOut != "" {
		t.Fatalf("repo view exit %d stderr %q", code, errOut)
	}
	var repo map[string]any
	mustParseJSON(t, out, &repo)
	if repo["name"] != "demo" || repo["nameWithOwner"] != "acme/demo" || repo["isPrivate"] != true {
		t.Errorf("repo view = %v", repo)
	}
	owner, _ := repo["owner"].(map[string]any)
	if owner["login"] != "acme" {
		t.Errorf("repo owner = %v", repo["owner"])
	}
	branch, _ := repo["defaultBranchRef"].(map[string]any)
	if branch["name"] != "develop" {
		t.Errorf("defaultBranchRef = %v", repo["defaultBranchRef"])
	}
	if repo["url"] != "https://github.com/acme/demo" {
		t.Errorf("repo url = %v", repo["url"])
	}
	out, _, code = f.run("repo", "view")
	if code != 0 || !strings.Contains(out, "acme/demo") {
		t.Errorf("plain repo view exit %d stdout %q", code, out)
	}
	out, _, code = f.run("repo", "view", "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	if code != 0 || out != "develop\n" {
		t.Errorf("repo view jq exit %d stdout %q", code, out)
	}

	out, errOut, code = f.run("auth", "token")
	if code != 0 || out != testGHToken+"\n" {
		t.Fatalf("auth token exit %d stdout %q stderr %q", code, out, errOut)
	}
	actions := f.ctrl.Actions()
	tokenAction := actions[len(actions)-1]
	if tokenAction.Name != "auth token" || !tokenAction.OK {
		t.Errorf("auth token action = %+v", tokenAction)
	}
	if strings.Contains(string(tokenAction.Result), testGHToken) {
		t.Errorf("auth token action recorded credential: %s", tokenAction.Result)
	}

	out, errOut, code = f.run("auth", "status")
	if code != 0 || !strings.Contains(out, "Logged in to github.com") {
		t.Errorf("auth status exit %d stdout %q stderr %q", code, out, errOut)
	}
	out, _, code = f.run("auth", "status", "--show-token")
	if code != 0 || !strings.Contains(out, testGHToken) {
		t.Errorf("auth status show-token exit %d stdout %q", code, out)
	}
	actions = f.ctrl.Actions()
	if strings.Contains(string(actions[len(actions)-1].Result), testGHToken) {
		t.Errorf("auth status action recorded credential: %s", actions[len(actions)-1].Result)
	}
	out, _, code = f.run("auth", "status", "--json", "hosts", "--jq", ".hosts[0].host")
	if code != 0 || out != "github.com\n" {
		t.Errorf("auth status jq exit %d stdout %q", code, out)
	}

	noToken := envWithout(f.baseEnv, GHAuthEnv+"=")
	if _, errOut, code := f.runIn(noToken, f.cwd, "", "auth", "token"); code == 0 || errOut == "" {
		t.Errorf("auth token without env exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.runIn(noToken, f.cwd, "", "auth", "status"); code == 0 || errOut == "" {
		t.Errorf("auth status without env exit %d stderr %q", code, errOut)
	}
	if out, errOut, code := f.runIn(noToken, f.cwd, "", "auth", "status", "--json", "hosts"); code == 0 || errOut == "" || out != "" {
		t.Errorf("auth status JSON without env exit %d stdout %q stderr %q, want nonzero failure", code, out, errOut)
	}
	sentinel := "runner-gh-token-sentinel"
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		env := append(envWithout(f.baseEnv, GHAuthEnv+"="), name+"="+sentinel)
		out, errOut, code := f.runIn(env, f.cwd, "", "auth", "token")
		if code == 0 || errOut == "" {
			t.Errorf("auth token with %s exit %d stderr %q", name, code, errOut)
		}
		if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
			t.Errorf("auth token with %s printed the sentinel: stdout %q stderr %q", name, out, errOut)
		}
		actions := f.ctrl.Actions()
		if last := actions[len(actions)-1]; strings.Contains(string(last.Result), sentinel) {
			t.Errorf("auth token action with %s recorded the sentinel: %s", name, last.Result)
		}
	}
}

// TestGHUnsupported checks unsupported commands, flags, GraphQL and API
// endpoints exit nonzero, name the limitation and record the unsupported mark.
func TestGHUnsupported(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)

	cases := []struct {
		name string
		args []string
	}{
		{"command", []string{"project", "list"}},
		{"flag", []string{"issue", "list", "--web"}},
		{"label-command", []string{"label", "delete", "x"}},
		{"repo-flag", []string{"repo", "view", "-R", "acme/demo"}},
		{"graphql", []string{"api", "graphql", "-f", "query={ viewer { login } }"}},
		{"api-endpoint", []string{"api", "repos/acme/demo/milestones"}},
		{"api-hostname", []string{"api", "--hostname", "github.com", "repos/acme/demo/issues"}},
		{"api-delete", []string{"api", "-X", "DELETE", "repos/acme/demo/issues"}},
		{"api-method-put", []string{"api", "--method", "PUT", "repos/acme/demo/issues"}},
		{"api-delete-issue", []string{"api", "-X", "DELETE", "repos/acme/demo/issues/1"}},
		{"api-method-put-issue", []string{"api", "--method", "PUT", "repos/acme/demo/issues/1"}},
		{"api-delete-comments", []string{"api", "-X", "DELETE", "repos/acme/demo/issues/1/comments"}},
		{"issue-create-blocked-by", []string{"issue", "create", "--title", "x", "--blocked-by", "2"}},
		{"issue-create-blocking", []string{"issue", "create", "--title", "x", "--blocking", "1"}},
		{"issue-edit-add-blocked-by", []string{"issue", "edit", "1", "--add-blocked-by", "2"}},
		{"issue-edit-remove-blocked-by", []string{"issue", "edit", "1", "--remove-blocked-by", "2"}},
		{"issue-edit-add-blocking", []string{"issue", "edit", "1", "--add-blocking", "1"}},
		{"issue-edit-remove-blocking", []string{"issue", "edit", "1", "--remove-blocking", "1"}},
	}
	for _, tc := range cases {
		_, errOut, code := f.run(tc.args...)
		if code == 0 {
			t.Errorf("%s: exit code 0, want nonzero", tc.name)
		}
		if !strings.Contains(errOut, "评测环境不支持") {
			t.Errorf("%s: stderr %q lacks 评测环境不支持", tc.name, errOut)
		}
		actions := f.ctrl.Actions()
		last := actions[len(actions)-1]
		if last.OK || !GHUnsupported(last) {
			t.Errorf("%s: action = %+v, want unsupported failure", tc.name, last)
		}
		if !strings.Contains(string(last.Result), UnsupportedReason) {
			t.Errorf("%s: result %s lacks %s", tc.name, last.Result, UnsupportedReason)
		}
	}
	if reqs := f.gh.Requests(); len(reqs) != 0 {
		t.Errorf("unsupported calls reached the fake GitHub service: %+v", reqs)
	}
}

// TestGHConcurrentProcesses checks that concurrent fake gh processes all
// succeed without races and record every action.
func TestGHConcurrentProcesses(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	requireJQ(t)

	const n = 8
	type result struct {
		index  int
		stdout string
		stderr string
		code   int
		err    error
	}
	wave := func(jobs []struct {
		index int
		args  []string
	},
	) []result {
		results := make([]result, len(jobs))
		var wg sync.WaitGroup
		for _, job := range jobs {
			wg.Add(1)
			go func(job struct {
				index int
				args  []string
			},
			) {
				defer wg.Done()
				stdout, stderr, code, err := execFakeGH(f.bin, f.baseEnv, f.cwd, "", job.args...)
				results[job.index] = result{index: job.index, stdout: stdout, stderr: stderr, code: code, err: err}
			}(job)
		}
		wg.Wait()
		return results
	}

	createJobs := make([]struct {
		index int
		args  []string
	}, n)
	for i := 0; i < n; i++ {
		createJobs[i] = struct {
			index int
			args  []string
		}{index: i, args: []string{"issue", "create", "--title", fmt.Sprintf("Concurrent %d", i), "--body", "body"}}
	}
	for _, res := range wave(createJobs) {
		if res.err != nil || res.code != 0 {
			t.Fatalf("concurrent create %d exit %d err %v stderr %q", res.index, res.code, res.err, res.stderr)
		}
	}
	details := f.gh.IssueDetails(f.project)
	if len(details) != n {
		t.Fatalf("issues = %d, want %d", len(details), n)
	}
	seen := map[int]bool{}
	for _, detail := range details {
		if seen[detail.Number] {
			t.Errorf("duplicate issue number %d", detail.Number)
		}
		seen[detail.Number] = true
	}

	secondJobs := make([]struct {
		index int
		args  []string
	}, 0, 2*n)
	for i := 1; i <= n; i++ {
		secondJobs = append(secondJobs,
			struct {
				index int
				args  []string
			}{index: len(secondJobs), args: []string{"issue", "edit", strconv.Itoa(i), "--add-label", "concurrent", "--add-assignee", "@me"}},
		)
		secondJobs = append(secondJobs,
			struct {
				index int
				args  []string
			}{index: len(secondJobs), args: []string{"issue", "comment", strconv.Itoa(i), "--body", fmt.Sprintf("note %d", i)}},
		)
	}
	for _, res := range wave(secondJobs) {
		if res.err != nil || res.code != 0 {
			t.Fatalf("concurrent edit/comment %d exit %d err %v stderr %q", res.index, res.code, res.err, res.stderr)
		}
	}
	for _, detail := range f.gh.IssueDetails(f.project) {
		if !slices.Equal(detail.Labels, []string{"concurrent"}) || !slices.Equal(detail.Assignees, []string{testGHSession}) {
			t.Errorf("issue #%d after concurrent edit = labels %v assignees %v", detail.Number, detail.Labels, detail.Assignees)
		}
		if len(detail.Comments) != 1 || detail.Comments[0].Author != testGHSession {
			t.Errorf("issue #%d comments after concurrent comment = %+v", detail.Number, detail.Comments)
		}
	}
	actions := f.ctrl.Actions()
	if len(actions) != 3*n {
		t.Errorf("actions = %d, want %d", len(actions), 3*n)
	}
	for i, action := range actions {
		if !action.OK || action.Seq != i || action.Kind != KindGH {
			t.Errorf("action %d = %+v", i, action)
		}
	}
	if reqs := f.gh.Requests(); len(reqs) != 0 {
		t.Errorf("concurrent control calls recorded service requests: %+v", reqs)
	}
}

type captTB struct {
	*testing.T
	mu       sync.Mutex
	messages []string
	failed   bool
	cleanups []func()
}

func (r *captTB) Errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.mu.Lock()
	r.failed = true
	r.messages = append(r.messages, msg)
	r.mu.Unlock()
}

func (r *captTB) Fail() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func (r *captTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
}

func (r *captTB) Cleanup(fn func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, fn)
	r.mu.Unlock()
}

func (r *captTB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		fn := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		r.mu.Unlock()
		fn()
	}
}

func (r *captTB) hasFailed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

// TestControlServiceWriteStillFails checks that control edits mutate the fake
// GitHub data without entering Requests while a service write still fails.
func TestControlServiceWriteStillFails(t *testing.T) {
	t.Parallel()
	requireJQ(t)
	clk := newEvalTestClock(time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC))
	capt := &captTB{T: t}
	srv := fakegithub.New(capt, clk.Now)
	srv.SetRepo(testGHProject, fakegithub.Repo{ID: 3})
	f := newGHFixtureFrom(t, clk, srv)

	if _, errOut, code := f.run("issue", "create", "--title", "Written", "--body", "Body"); code != 0 {
		t.Fatalf("issue create exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("issue", "edit", "1", "--add-label", "in-progress"); code != 0 {
		t.Fatalf("issue edit exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("issue", "close", "1", "--reason", "completed"); code != 0 {
		t.Fatalf("issue close exit %d stderr %q", code, errOut)
	}
	if reqs := srv.Requests(); len(reqs) != 0 {
		t.Fatalf("control calls recorded service requests: %+v", reqs)
	}
	details := srv.IssueDetails(f.project)
	if len(details) != 1 || details[0].State != "closed" || details[0].StateReason != "completed" {
		t.Fatalf("details after control edits = %+v", details)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL()+"/repos/"+f.project+"/issues/1", nil)
	if err != nil {
		t.Fatalf("build write request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("service write request: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("service write status = %d, want 501", resp.StatusCode)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Modelled || reqs[0].Status != http.StatusNotImplemented {
		t.Errorf("service requests = %+v, want one unmodelled 501 POST", reqs)
	}
	if capt.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", capt.messages)
	}
	capt.runCleanups()
	if !capt.hasFailed() {
		t.Fatal("cleanup did not fail the test for the service write")
	}
	joined := strings.Join(capt.messages, "\n")
	if !strings.Contains(joined, "POST /repos/acme/demo/issues/1") {
		t.Errorf("cleanup message %q does not name the write", joined)
	}
}

// TestControlActionsAndClock checks action times, arguments, result recording
// and jq failures.
func TestControlActionsAndClock(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	at := f.clk.Now()
	args := []string{"issue", "create", "--title", "Clock", "--body", "body"}
	if _, errOut, code := f.run(args...); code != 0 {
		t.Fatalf("issue create exit %d stderr %q", code, errOut)
	}
	actions := f.ctrl.Actions()
	if len(actions) != 1 {
		t.Fatalf("actions = %d, want 1", len(actions))
	}
	first := actions[0]
	if first.Seq != 0 || first.Kind != KindGH || first.Name != "issue create" || !first.OK {
		t.Errorf("action = %+v", first)
	}
	if !first.Start.Equal(at) || !first.End.Equal(at) {
		t.Errorf("action times = %v/%v, want %v", first.Start, first.End, at)
	}
	var recordedArgs []string
	mustParseJSON(t, string(first.Args), &recordedArgs)
	if !slices.Equal(recordedArgs, args) {
		t.Errorf("action args = %v, want %v", recordedArgs, args)
	}
	var outcome ghActionOutcome
	mustParseJSON(t, string(first.Result), &outcome)
	if outcome.ExitCode != 0 || outcome.Error != "" {
		t.Errorf("action result = %+v", outcome)
	}

	at = f.clk.Advance(time.Minute)
	if _, errOut, code := f.run("label", "create", "label-x", "--color", "112233"); code != 0 {
		t.Fatalf("label create exit %d stderr %q", code, errOut)
	}
	actions = f.ctrl.Actions()
	if len(actions) != 2 || actions[1].Name != "label create" || !actions[1].Start.Equal(at) || !actions[1].End.Equal(at) || actions[1].Seq != 1 {
		t.Errorf("second action = %+v", actions)
	}

	_, errOut, code := f.run("issue", "list", "--json", "number", "--jq", "invalid(")
	if code == 0 || !strings.Contains(errOut, "jq") {
		t.Errorf("invalid jq exit %d stderr %q", code, errOut)
	}
	actions = f.ctrl.Actions()
	last := actions[len(actions)-1]
	if last.OK || GHUnsupported(last) || !strings.Contains(string(last.Result), `"exit_code":1`) {
		t.Errorf("jq failure action = %+v", last)
	}
	if _, errOut, code := f.run("issue", "view", "1", "--jq", ".title"); code == 0 || !strings.Contains(errOut, "cannot use `--jq`") {
		t.Errorf("jq without json exit %d stderr %q", code, errOut)
	}
	if _, errOut, code := f.run("issue", "view", "1", "--json", "nope"); code == 0 || !strings.Contains(errOut, "JSON field") {
		t.Errorf("unknown json field exit %d stderr %q", code, errOut)
	}
}

// TestGHControlReadBack checks that issue writes through the fake gh are read
// back through FakeGitHub's GET /issues endpoint.
func TestGHControlReadBack(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	if _, errOut, code := f.run("issue", "create", "--title", "Read back", "--body", "body"); code != 0 {
		t.Fatalf("issue create exit %d stderr %q", code, errOut)
	}
	editedAt := f.clk.Advance(time.Minute)
	if _, errOut, code := f.run("issue", "edit", "1", "--add-label", "in-progress"); code != 0 {
		t.Fatalf("issue edit exit %d stderr %q", code, errOut)
	}
	closedAt := f.clk.Advance(time.Minute)
	if _, errOut, code := f.run("issue", "close", "1"); code != 0 {
		t.Fatalf("issue close exit %d stderr %q", code, errOut)
	}
	resp, err := http.Get(f.gh.URL() + "/repos/" + f.project + "/issues?state=all")
	if err != nil {
		t.Fatalf("GET /issues: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /issues status = %d", resp.StatusCode)
	}
	var items []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		t.Fatalf("decode /issues: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("GET /issues = %v, want one issue", items)
	}
	item := items[0]
	if item["number"] != float64(1) || item["state"] != "closed" || item["state_reason"] != "completed" {
		t.Errorf("GET /issues issue = %v, want closed/completed", item)
	}
	labels, _ := item["labels"].([]any)
	if len(labels) != 1 || labels[0].(map[string]any)["name"] != "in-progress" {
		t.Errorf("GET /issues labels = %v, want [in-progress]", item["labels"])
	}
	if got, want := item["updated_at"], closedAt.Format(time.RFC3339); got != want {
		t.Errorf("GET /issues updated_at = %v, want %v (editedAt %v)", got, want, editedAt)
	}
}

// TestGHRepoInference checks that a command run inside a clone uses its origin
// remote and current branch when GH_REPO and --repo are absent.
func TestGHRepoInference(t *testing.T) {
	t.Parallel()
	f := newGHFixture(t)
	repoDir := t.TempDir()
	gitEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + f.home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("remote", "add", "origin", "https://github.com/acme/demo.git")
	runGit("symbolic-ref", "HEAD", "refs/heads/feature/current")

	envNoRepo := envWithout(f.baseEnv, "GH_REPO=")
	out, errOut, code := f.runIn(envNoRepo, repoDir, "", "issue", "create", "--title", "From clone", "--body", "body")
	if code != 0 || errOut != "" {
		t.Fatalf("issue create from clone exit %d stderr %q", code, errOut)
	}
	if out != "https://github.com/acme/demo/issues/1\n" {
		t.Errorf("issue create from clone stdout = %q", out)
	}
	if details := f.gh.IssueDetails(f.project); len(details) != 1 || details[0].Title != "From clone" {
		t.Errorf("issues after clone create = %+v", details)
	}

	f.gh.SetPullRequest(f.project, fakegithub.PullRequest{
		Number: 9, Title: "Current branch PR", Head: "feature/current", HeadSHA: "fedcba", State: "open",
		CreatedAt: f.clk.Now(), UpdatedAt: f.clk.Now(),
	})
	out, errOut, code = f.runIn(envNoRepo, repoDir, "", "pr", "view", "--json", "number")
	if code != 0 || errOut != "" {
		t.Fatalf("pr view from clone exit %d stderr %q", code, errOut)
	}
	var viewed map[string]any
	mustParseJSON(t, out, &viewed)
	if viewed["number"] != float64(9) {
		t.Errorf("pr view from current branch = %v", viewed)
	}
}
