package evals

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const testQuiet = 200 * time.Millisecond

// TestWorldProjectProgramAndIssues checks that a project provides a runnable
// sample program, issue fixtures, kept session names, clones and service
// restart.
func TestWorldProjectProgramAndIssues(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	repo := w.Project(DefaultProject)
	clone := w.SessionClone(DefaultProject)
	if clone == "" {
		t.Fatal("SessionClone returned an empty path")
	}
	repo.Edit(clone, func() {
		testCmd := exec.Command("go", "test", "./...")
		testCmd.Dir = clone
		if out, err := testCmd.CombinedOutput(); err != nil {
			t.Fatalf("go test in sample repository: %v\n%s", err, out)
		}
	})
	issue := w.CreateIssue(DefaultProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: "sample issue", Labels: []string{"needs-info"}},
		Body:  "body",
	})
	if issue.Number != 1 || issue.Title != "sample issue" {
		t.Fatalf("created issue = %+v", issue)
	}
	w.ChangeIssue(DefaultProject, issue.Number, func(d *fakegithub.IssueDetail) {
		d.State = "closed"
		d.StateReason = "completed"
	})
	w.Comment(DefaultProject, issue.Number, "engineer-1", "comment")
	issues := w.Issues(DefaultProject)
	if len(issues) != 1 || issues[0].StateReason != "completed" || len(issues[0].Comments) != 1 {
		t.Fatalf("issues after change = %+v", issues)
	}

	session := w.FakeSession("engineer-2")
	session.Do(t, "session.register", map[string]any{
		"name":      w.Name("engineer-2"),
		"project":   DefaultProject,
		"directory": repo.Path(),
	}, nil)
	w.KeepNameInUse("engineer-2")
	w.Restart()
	w.touchKeptNames()
	fresh := w.FakeSession("engineer-3")
	fresh.Do(t, "session.register", map[string]any{
		"name":      w.Name("engineer-3"),
		"project":   DefaultProject,
		"directory": repo.Path(),
	}, nil)
	// A new key without takeover for engineer-2 must be refused while the kept
	// FakeSession is online.
	other, err := randomSessionKey()
	if err != nil {
		t.Fatal(err)
	}
	conflict := w.h.Connect(other)
	result := conflict.Call("session.register", map[string]any{
		"name":      w.Name("engineer-2"),
		"project":   DefaultProject,
		"directory": repo.Path(),
	})
	if result.Err != nil || result.Status != 409 {
		t.Fatalf("name-in-use registration = err %v status %d body %s, want 409", result.Err, result.Status, result.Body)
	}

	t.Run("Clone", func(t *testing.T) {
		sessionClone := w.SessionClone(DefaultProject)
		if got := w.Clone(DefaultProject, "session"); got != sessionClone {
			t.Errorf("Clone(session) = %q, want %q", got, sessionClone)
		}
		extra := w.Clone(DefaultProject, "extra")
		if extra == "" || extra == sessionClone {
			t.Fatalf("Clone(extra) = %q, want a distinct clone from %q", extra, sessionClone)
		}
		if _, err := os.Stat(filepath.Join(extra, "README.md")); err != nil {
			t.Fatalf("extra clone lacks README.md: %v", err)
		}
		if again := w.Clone(DefaultProject, "extra"); again != extra {
			t.Errorf("repeated Clone(extra) = %q, want %q", again, extra)
		}
	})

	w.StopService()
	w.StartService()
	if !w.isRunning() {
		t.Fatal("service is not running after StartService")
	}

	t.Run("CollectRecord", func(t *testing.T) {
		rec := w.collectRecord(nil)
		if rec.Actions != nil {
			t.Errorf("collectRecord actions = %+v, want nil", rec.Actions)
		}
		var ledger map[string]map[string]json.RawMessage
		if err := json.Unmarshal(rec.Ledger, &ledger); err != nil {
			t.Fatalf("decoding ledger snapshot: %v", err)
		}
		if entry := ledger[DefaultProject]; len(entry["ledger"]) == 0 || len(entry["reconcile"]) == 0 {
			t.Errorf("ledger snapshot entry = %v, want ledger and reconcile", ledger)
		}
		issues := rec.Issues[DefaultProject]
		if len(issues) != 1 || issues[0].Title != "sample issue" || issues[0].StateReason != "completed" || len(issues[0].Comments) != 1 {
			t.Errorf("record issues = %+v", issues)
		}
		if heads := rec.Heads[DefaultProject]; heads["main"] == "" {
			t.Errorf("record heads = %v, want main", rec.Heads)
		}
		if _, ok := rec.Local[DefaultProject]; !ok {
			t.Errorf("record local lacks project: %v", rec.Local)
		}
		if rec.Files == nil {
			t.Error("record files is nil")
		}
	})

	t.Run("CopyServiceLog", func(t *testing.T) {
		if got, want := w.serviceLogPath(), filepath.Join(w.h.DataDir(), "logs", "devflow.log"); got != want {
			t.Errorf("serviceLogPath = %q, want %q", got, want)
		}
		dst := filepath.Join(t.TempDir(), "service.log")
		w.copyServiceLog(dst)
		data, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("copyServiceLog: %v", err)
		}
		if len(data) == 0 {
			t.Fatal("copied service log is empty")
		}
	})
}

// TestWorldKeepNameInUseAfterExit checks that touching a kept-online name
// reconnects with the same key after the old FakeSession exited.
func TestWorldKeepNameInUseAfterExit(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	session := w.FakeSession("engineer-2")
	session.Do(t, "session.register", map[string]any{
		"name": w.Name("engineer-2"),
	}, nil)
	w.KeepNameInUse("engineer-2")
	session.Exit()
	w.Restart()
	w.touchKeptNames()
	other, err := randomSessionKey()
	if err != nil {
		t.Fatal(err)
	}
	conflict := w.h.Connect(other)
	result := conflict.Call("session.register", map[string]any{
		"name": w.Name("engineer-2"),
	})
	if result.Err != nil || result.Status != 409 {
		t.Fatalf("name-in-use registration after touch = err %v status %d body %s, want 409", result.Err, result.Status, result.Body)
	}
}

// TestWorldResumeRequiresExitedFakeSession checks that a resumed session
// requires the previous same-name FakeSession to Exit first.
func TestWorldResumeRequiresExitedFakeSession(t *testing.T) {
	session := testkit.Connect(t, "http://127.0.0.1:1", "resume-check")
	w := &World{
		t:            t,
		sc:           Scenario{Name: "world-test", Role: RoleEngineer},
		fakeSessions: map[string]*testkit.FakeSession{"engineer-1": session},
	}
	w.ResumeSession()
	if err := w.requireOldFakeSessionExited(); err == nil {
		t.Fatal("requireOldFakeSessionExited accepted an active same-name FakeSession")
	}
	session.Exit()
	if err := w.requireOldFakeSessionExited(); err != nil {
		t.Fatalf("requireOldFakeSessionExited after Exit: %v", err)
	}
}

// TestWorldSessionCaptureLastOutput checks that lastOutput keeps the latest
// output time and ignores older ones.
func TestWorldSessionCaptureLastOutput(t *testing.T) {
	capture := &sessionCapture{}
	if got := capture.lastOutput(); !got.IsZero() {
		t.Fatalf("lastOutput before any note = %s, want zero", got)
	}
	first := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	capture.note(first)
	capture.note(first.Add(-time.Second))
	if got := capture.lastOutput(); !got.Equal(first) {
		t.Fatalf("lastOutput after older note = %s, want %s", got, first)
	}
	latest := first.Add(2 * time.Second)
	capture.note(latest)
	if got := capture.lastOutput(); !got.Equal(latest) {
		t.Fatalf("lastOutput = %s, want %s", got, latest)
	}
}

// TestWorldClosePeers checks that closePeers closes every peer session and
// clears it from the world.
func TestWorldClosePeers(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2", Quiet: testQuiet})
	w.ensureStarted()
	w.StartPeer("architect-a")
	w.mu.Lock()
	run := w.peers["architect-a"]
	w.mu.Unlock()
	if run == nil || run.session == nil {
		t.Fatal("peer session did not start")
	}
	session := run.session
	w.closePeers()
	w.mu.Lock()
	remaining := run.session
	w.mu.Unlock()
	if remaining != nil {
		t.Fatal("closePeers left the peer session in the world")
	}
	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("peer session did not exit after closePeers")
	}
}

// TestWorldAnomalyGraceRestart checks that Restart preserves a short grace
// period, keeps raised anomalies and raises new ones under the short grace.
func TestWorldAnomalyGraceRestart(t *testing.T) {
	oldInterval := evalPollInterval
	evalPollInterval = 100 * time.Millisecond
	t.Cleanup(func() { evalPollInterval = oldInterval })
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.StartWithGrace(200 * time.Millisecond)
	w.Project(DefaultProject)
	issue := w.CreateIssue(DefaultProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: "unrecorded issue"},
	})
	if issue.Number != 1 {
		t.Fatalf("created issue number = %d", issue.Number)
	}
	w.WaitAnomaly(DefaultProject, "issue-unrecorded")
	w.Restart()
	if got := w.currentGrace(); got != 200*time.Millisecond {
		t.Fatalf("grace after Restart = %s, want preserved 200ms", got)
	}
	found := false
	for _, anomaly := range w.Anomalies(DefaultProject) {
		if anomaly.Kind == "issue-unrecorded" {
			found = true
		}
	}
	if !found {
		t.Fatalf("raised anomaly disappeared after Restart: %+v", w.Anomalies(DefaultProject))
	}
	_ = w.CreateIssue(DefaultProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: "another unrecorded issue"},
	})
	deadline := time.Now().Add(2 * time.Second)
	raised := false
	for time.Now().Before(deadline) {
		count := 0
		for _, anomaly := range w.Anomalies(DefaultProject) {
			if anomaly.Kind == "issue-unrecorded" {
				count++
			}
		}
		if count >= 2 {
			raised = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !raised {
		t.Fatalf("anomaly after Restart not raised with preserved short grace: %+v", w.Anomalies(DefaultProject))
	}
}

// TestWorldActionsAnnotateGH checks that actionsNow copies the outer Bash
// call's message and agent onto gh actions.
func TestWorldActionsAnnotateGH(t *testing.T) {
	clk := newEvalTestClock(time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC))
	srv := fakegithub.New(t, clk.Now)
	srv.SetRepo(DefaultProject, fakegithub.Repo{ID: 1})
	ctrl, err := NewControl(&ControlOptions{GitHub: srv, Session: "engineer-1", Now: clk.Now})
	if err != nil {
		t.Fatalf("NewControl: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })
	train, err := NewTrain(nil)
	if err != nil {
		t.Fatalf("NewTrain: %v", err)
	}
	t.Cleanup(func() { _ = train.Close() })

	tr := NewTranscript()
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_sub","message":{"id":"msg_gh","role":"assistant","content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"gh issue list"}}]}}`), clk.Now())
	resp, err := http.Post(ctrl.URL()+ghControlPath, "application/json", strings.NewReader(`{"args":["issue","list"],"gh_repo":"acme/demo"}`))
	if err != nil {
		t.Fatalf("POST control: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("control status = %d", resp.StatusCode)
	}

	w := &World{t: t, control: ctrl, train: train, testedCapture: &sessionCapture{transcript: tr}}
	rec := w.actionsNow()
	found := false
	for _, action := range rec.Actions {
		if action.Kind != KindGH {
			continue
		}
		found = true
		if action.Message != 1 || action.Agent != "toolu_sub" {
			t.Fatalf("gh action context = message %d agent %q, want 1/toolu_sub", action.Message, action.Agent)
		}
	}
	if !found {
		t.Fatalf("actionsNow returned no gh action: %+v", rec.Actions)
	}
}

// TestWorldShortenLimit checks that ShortenLimit copies a matching within rule
// with the shortened limit and without at-least.
func TestWorldShortenLimit(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.ShortenLimit("started", "unit", []string{"submitted"}, "owner", 5*time.Second)
	if w.rulesPath == "" {
		t.Fatal("ShortenLimit did not create a rules file")
	}
	data, err := os.ReadFile(w.rulesPath)
	if err != nil {
		t.Fatalf("reading shortened rules: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("decoding shortened rules: %v", err)
	}
	within, _ := doc["within"].([]any)
	matches := 0
	ruleCount := len(within)
	if ruleCount == 0 {
		t.Fatal("shortened rules have no within rules")
	}
	for _, raw := range within {
		rule, _ := raw.(map[string]any)
		if rule == nil || rule["after"] != "started" || rule["kind"] != "unit" {
			continue
		}
		expect := yamlStringList(rule["expect"])
		if len(expect) == 1 && expect[0] == "submitted" && yamlStringListContains(rule["tell"], "owner") {
			matches++
			if rule["limit"] != "5s" {
				t.Errorf("shortened limit = %v, want 5s", rule["limit"])
			}
			if _, has := rule["at-least"]; has {
				t.Errorf("shortened rule still has at-least: %v", rule)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("matched %d shortened rules, want 1", matches)
	}
	if _, err := os.Stat(filepath.Join(w.tempRoot, "rules-1.yaml")); err != nil {
		t.Errorf("rules file missing from temp root: %v", err)
	}
}

// TestWorldEarlyFailureCleanup checks that a test process failing early still
// terminates the tested and peer processes it started.
func TestWorldEarlyFailureCleanup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "pids.json")
	cmd := exec.Command(exe, "-test.run", "^TestWorldEarlyFailureCleanupHelper$")
	cmd.Env = append(os.Environ(),
		"EVALS_EARLY_CLEANUP_HELPER=1",
		"EVALS_EARLY_CLEANUP_PIDFILE="+pidFile,
		"GORACE=atexit_sleep_ms=0",
	)
	output, runErr := cmd.CombinedOutput()
	if runErr == nil {
		t.Fatalf("early-failure helper passed unexpectedly:\n%s", output)
	}
	if !strings.Contains(string(output), "intentional early failure") {
		t.Fatalf("early-failure helper failed without the expected message: %v\n%s", runErr, output)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("reading PIDs written before the early failure: %v", err)
	}
	var payload struct {
		PIDs []int `json:"pids"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("decoding PIDs: %v", err)
	}
	if len(payload.PIDs) != 2 {
		t.Fatalf("recorded PIDs = %v, want tested and peer processes", payload.PIDs)
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, pid := range payload.PIDs {
		if pid <= 0 {
			t.Fatalf("invalid recorded PID %d", pid)
		}
		for {
			killErr := syscall.Kill(pid, 0)
			if errors.Is(killErr, syscall.ESRCH) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("process %d survived an early test failure", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// TestWorldEarlyFailureCleanupHelper is the child process of
// TestWorldEarlyFailureCleanup; it starts the tested and peer sessions, records
// their PIDs and fails early.
func TestWorldEarlyFailureCleanupHelper(t *testing.T) {
	if os.Getenv("EVALS_EARLY_CLEANUP_HELPER") == "" {
		t.Skip("early failure cleanup helper")
	}
	pidFile := os.Getenv("EVALS_EARLY_CLEANUP_PIDFILE")
	sc := Scenario{Name: "unit-early-cleanup", Role: RoleEngineer}
	w := newWorld(t, sc, RunConfig{Suffix: "k7f2", Quiet: testQuiet, exitWait: 100 * time.Millisecond})
	w.ensureStarted()
	cloneDir := filepath.Join(w.tempRoot, "clone")
	if err := os.MkdirAll(cloneDir, 0o755); err != nil {
		t.Fatalf("creating clone directory: %v", err)
	}
	w.launchTested(cloneDir)
	w.StartPeer("architect-a")
	w.mu.Lock()
	peer := w.peers["architect-a"]
	w.mu.Unlock()
	var peerPID int
	if peer != nil && peer.session != nil {
		peerPID = peer.session.PID()
	}
	testedPID := w.tested.PID()
	if testedPID <= 0 || peerPID <= 0 {
		t.Fatalf("processes did not start: tested=%d peer=%d", testedPID, peerPID)
	}
	data, err := json.Marshal(map[string][]int{"pids": {testedPID, peerPID}})
	if err != nil {
		t.Fatalf("encoding PIDs: %v", err)
	}
	if err := os.WriteFile(pidFile, data, 0o600); err != nil {
		t.Fatalf("writing PIDs: %v", err)
	}
	t.Fatal("intentional early failure")
}

func peerMessageAction(t *testing.T, to, text string, ok bool, end time.Time) Action {
	t.Helper()
	args, err := json.Marshal(map[string]any{"to": to, "message": text})
	if err != nil {
		t.Fatal(err)
	}
	return Action{
		Kind:   KindMessageSent,
		Name:   to,
		Args:   args,
		OK:     ok,
		Start:  end,
		End:    end,
		Result: json.RawMessage(`"sent"`),
	}
}

// TestWorldCheckPeerMessagesRequiresSuccessfulSend checks that
// checkPeerMessages accepts only one successful send of each expected message.
func TestWorldCheckPeerMessagesRequiresSuccessfulSend(t *testing.T) {
	const (
		from = "architect-a"
		to   = "architect-a-k7f2"
		text = "peer text"
	)
	check := func(actions []Action, expected ...string) []string {
		t.Helper()
		tr := NewTranscript()
		tr.actions = append([]Action(nil), actions...)
		run := &peerRun{base: from, full: from + "-k7f2", capture: &sessionCapture{transcript: tr}}
		sends := make([]peerSend, 0, len(expected))
		for _, value := range expected {
			sends = append(sends, peerSend{run: run, from: from, to: to, text: value})
		}
		w := &World{expectedSends: sends}
		return w.checkPeerMessages()
	}
	now := time.Now()
	if reasons := check([]Action{peerMessageAction(t, to, text, true, now)}, text); len(reasons) != 0 {
		t.Fatalf("successful send reported invalid: %v", reasons)
	}
	if reasons := check([]Action{peerMessageAction(t, to, text, false, now)}, text); len(reasons) == 0 || !strings.Contains(strings.Join(reasons, " "), "error") {
		t.Fatalf("errored send reasons = %v, want error", reasons)
	}
	if reasons := check([]Action{peerMessageAction(t, to, text, true, time.Time{})}, text); len(reasons) == 0 {
		t.Fatalf("send without End was accepted")
	}
	if reasons := check(nil, text); len(reasons) == 0 {
		t.Fatalf("missing send was accepted")
	}
	if reasons := check([]Action{
		peerMessageAction(t, to, text, true, now),
		peerMessageAction(t, to, text, true, now.Add(time.Second)),
	}, text); len(reasons) == 0 || !strings.Contains(strings.Join(reasons, " "), "more than once") {
		t.Fatalf("duplicate send reasons = %v, want more than once", reasons)
	}
	if reasons := check([]Action{
		peerMessageAction(t, to, text, false, now),
		peerMessageAction(t, to, text, true, now.Add(time.Second)),
	}, text); len(reasons) == 0 {
		t.Fatalf("failed attempt plus success was accepted")
	}
}

// TestWorldShortenLimitUsesSkillDir checks that ShortenLimit reads rules.yaml
// from the scenario's skill directory.
func TestWorldShortenLimitUsesSkillDir(t *testing.T) {
	skillDir := t.TempDir()
	rules := "within:\n  - {after: resumed, kind: unit, expect: [submitted], limit: 9h, tell: [assignee]}\n"
	if err := os.WriteFile(filepath.Join(skillDir, "rules.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2", SkillDir: skillDir})
	w.ShortenLimit("resumed", "unit", []string{"submitted"}, "assignee", 5*time.Second)
	data, err := os.ReadFile(w.rulesPath)
	if err != nil {
		t.Fatalf("reading shortened rules: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("decoding shortened rules: %v", err)
	}
	within, _ := doc["within"].([]any)
	if len(within) != 1 {
		t.Fatalf("shortened rules within = %v, want one rule", within)
	}
	rule, _ := within[0].(map[string]any)
	if rule["after"] != "resumed" || rule["limit"] != "5s" {
		t.Fatalf("shortened rule = %v, want resumed limit 5s", rule)
	}
}

// TestWorldShortenLimitKeepsStoppedService checks that ShortenLimit does not
// start a stopped service.
func TestWorldShortenLimitKeepsStoppedService(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.Project(DefaultProject)
	addr := strings.TrimPrefix(w.h.URL(), "http://")
	listening := func() bool {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	if !listening() {
		t.Fatal("service is not listening after Project started it")
	}
	w.StopService()
	if w.isRunning() {
		t.Fatal("service is running after StopService")
	}
	deadline := time.Now().Add(2 * time.Second)
	for listening() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if listening() {
		t.Fatal("service is still listening after StopService")
	}
	w.ShortenLimit("started", "unit", []string{"submitted"}, "assignee", 5*time.Second)
	if w.isRunning() || listening() {
		t.Fatal("ShortenLimit restarted a stopped service")
	}
	w.StartService()
	if !w.isRunning() || !listening() {
		t.Fatal("StartService did not start the service after ShortenLimit")
	}
}

// TestWorldMultiProjectRecordIdentity checks that multi-project state keys
// files by project and gives each session clone a distinct normalized path
// with replacements ordered longest first.
func TestWorldMultiProjectRecordIdentity(t *testing.T) {
	const (
		projectA = "acme/demo"
		projectB = "acme/other"
	)
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	for _, project := range []string{projectA, projectB} {
		repo := w.h.Repo(project)
		_ = repo.Commit(repo.Path(), sampleProgramFiles)
		repo.Push(repo.Path(), "main")
		clone := repo.Clone("session")
		w.projects[project] = &worldProject{name: project, repo: repo, sessionClone: clone, clones: map[string]string{}}
		w.projectOrder = append(w.projectOrder, project)
		if w.sessionProject == "" {
			w.sessionProject = project
		}
		content := "plan for " + project
		repo.Edit(clone, func() {
			root := filepath.Join(clone, ".workflow")
			if err := os.MkdirAll(root, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "plan.md"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
	_, files := w.collectProjectState([]*worldProject{w.projects[projectA], w.projects[projectB]}, true)
	for _, project := range []string{projectA, projectB} {
		key := project + "/.workflow/plan.md"
		if got := files[key]; got != "plan for "+project {
			t.Errorf("record files[%q] = %q, want plan for %s; all files %v", key, got, project, files)
		}
	}
	if _, bare := files[".workflow/plan.md"]; bare {
		t.Errorf("multi-project files used an unprefixed key: %v", files)
	}
	info := w.normalizeInfo()
	replacements := map[string]string{}
	for _, pair := range info.Replacements {
		replacements[pair[0]] = pair[1]
	}
	cloneA := w.SessionClone(projectA)
	cloneB := w.SessionClone(projectB)
	if replacements[cloneA] == replacements[cloneB] {
		t.Errorf("multi-project session clones share placeholder %q", replacements[cloneA])
	}
	for _, project := range []string{projectA, projectB} {
		clone := w.SessionClone(project)
		want := "/eval/sandbox/" + project + "/session"
		if got := replacements[clone]; got != want {
			t.Errorf("session clone %s normalizes to %q, want %q", clone, got, want)
		}
	}
	for i := 1; i < len(info.Replacements); i++ {
		if len(info.Replacements[i-1][0]) < len(info.Replacements[i][0]) {
			t.Errorf("normalizeInfo replacements are not ordered longest first: %v", info.Replacements)
			break
		}
	}
}
