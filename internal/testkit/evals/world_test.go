package evals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"go.yaml.in/yaml/v3"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const (
	testQuiet         = 200 * time.Millisecond
	worldStderrMarker = "late-stderr-marker\n"
	worldStderrDelay  = 200 * time.Millisecond
)

var _ = registerWorldTestDemos()

func registerWorldTestDemos() struct{} {
	RegisterFakeDemo("world-stderr-drain", func(d Demo) {
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	})
	RegisterFakeDemo("unit-world-gate-disabled", worldGateTestDemo)
	RegisterFakeDemo("unit-world-gate-enabled", worldGateTestDemo)
	RegisterFakeDemo("unit-world-gate-timeout", unitRecvLoopDemo)
	return struct{}{}
}

// TestWorldDefaultProjectFlows checks the sample project program, issue
// fixtures, single-project normalization, kept session names, peer shutdown,
// stopped-service limits, cloned repositories, collected records, copied
// service logs and joined stderr drains.
func TestWorldDefaultProjectFlows(t *testing.T) {
	runDir := t.TempDir()
	w := newWorld(t, Scenario{Name: "world-stderr-drain", Role: RoleEngineer}, RunConfig{
		Suffix:   "k7f2",
		RunDir:   runDir,
		Quiet:    testQuiet,
		exitWait: 100 * time.Millisecond,
	})
	repo := w.Project(DefaultProject)

	// NormalizeInfoSingleProject checks that a single-project world normalizes
	// its session clone to the shared placeholder and lists the project.
	t.Run("NormalizeInfoSingleProject", func(t *testing.T) {
		clone := w.SessionClone(DefaultProject)
		if clone == "" {
			t.Fatal("SessionClone returned an empty path")
		}
		info := w.normalizeInfo()
		if len(info.ProjectOrder) != 1 || info.ProjectOrder[0] != DefaultProject {
			t.Errorf("ProjectOrder = %v, want [%s]", info.ProjectOrder, DefaultProject)
		}
		placeholder := ""
		found := false
		for _, pair := range info.Replacements {
			if pair[0] == clone {
				placeholder = pair[1]
				found = true
				break
			}
		}
		if !found || placeholder != "/eval/sandbox/session" {
			t.Errorf("session clone %s normalizes to %q (found=%v), want /eval/sandbox/session", clone, placeholder, found)
		}
		if want := strings.TrimPrefix(w.h.URL(), "http://"); info.ServiceHost == "" || info.ServiceHost != want {
			t.Errorf("normalizeInfo ServiceHost = %q, want %q", info.ServiceHost, want)
		}
	})

	// ClosePeers checks that closePeers closes every peer session and clears it
	// from the world.
	t.Run("ClosePeers", func(t *testing.T) {
		names := []string{"architect-a", "engineer-2"}
		sessions := map[string]*PeerSession{}
		for _, name := range names {
			w.StartPeer(name)
			w.mu.Lock()
			run := w.peers[name]
			w.mu.Unlock()
			if run == nil || run.session == nil {
				t.Fatalf("peer session %q did not start", name)
			}
			sessions[name] = run.session
		}
		w.closePeers()
		w.mu.Lock()
		remaining := map[string]*PeerSession{}
		for _, run := range w.peerRuns {
			if run.session != nil {
				remaining[run.base] = run.session
			}
		}
		w.mu.Unlock()
		if len(remaining) != 0 {
			t.Fatalf("closePeers left peer sessions in the world: %v", remaining)
		}
		for name, session := range sessions {
			select {
			case <-session.Done():
			case <-time.After(5 * time.Second):
				t.Fatalf("peer session %q did not exit after closePeers", name)
			}
		}
	})

	// KeepNameInUseAfterExit checks that touching a kept-online name reconnects
	// with the same key after the old FakeSession exited.
	t.Run("KeepNameInUseAfterExit", func(t *testing.T) {
		session := w.FakeSession("engineer-2")
		session.Do(t, "session.register", map[string]any{
			"name":      w.Name("engineer-2"),
			"project":   DefaultProject,
			"directory": repo.Path(),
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
			"name":      w.Name("engineer-2"),
			"project":   DefaultProject,
			"directory": repo.Path(),
		})
		if result.Err != nil || result.Status != 409 {
			t.Fatalf("name-in-use registration after touch = err %v status %d body %s, want 409", result.Err, result.Status, result.Body)
		}
	})

	// ProjectProgramAndIssues checks the project sample program, issue fixtures
	// and repository clones.
	t.Run("ProjectProgramAndIssues", func(t *testing.T) {
		clone := w.SessionClone(DefaultProject)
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
		fresh := w.FakeSession("engineer-3")
		fresh.Do(t, "session.register", map[string]any{
			"name":      w.Name("engineer-3"),
			"project":   DefaultProject,
			"directory": repo.Path(),
		}, nil)
		fresh.Do(t, "ledger.create", map[string]any{
			"project": DefaultProject,
			"items": []map[string]any{{
				"kind":  "unit",
				"title": "sample issue",
				"issue": issue.Number,
			}},
		}, nil)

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
	})

	// ShortenLimitKeepsStoppedService checks that ShortenLimit does not start a
	// stopped service.
	t.Run("ShortenLimitKeepsStoppedService", func(t *testing.T) {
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
	})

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
		} else if raw := entry["item_shows"]; len(raw) == 0 {
			t.Errorf("ledger snapshot entry = %v, want item_shows", entry)
		} else {
			var shows map[string]json.RawMessage
			if err := json.Unmarshal(raw, &shows); err != nil {
				t.Errorf("decoding item_shows %s: %v", raw, err)
			} else if len(shows["#1"]) == 0 {
				t.Errorf("item_shows = %v, want #1", shows)
			}
		}
		issues := rec.Issues[DefaultProject]
		if len(issues) != 1 || issues[0].Title != "sample issue" || issues[0].StateReason != "completed" || len(issues[0].Comments) != 1 {
			t.Errorf("record issues = %+v", issues)
		} else if issue := issues[0]; issue.Body != "body" || issue.State != "closed" ||
			len(issue.Labels) != 1 || issue.Labels[0] != "needs-info" {
			t.Errorf("record issue = %+v, want body, labels and state preserved", issue)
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

	// StderrDrainJoined checks that closing the tested or a peer session waits
	// for its stderr drain to finish.
	t.Run("StderrDrainJoined", func(t *testing.T) {
		t.Run("Tested", func(t *testing.T) {
			cloneDir := filepath.Join(w.tempRoot, "clone")
			if err := os.MkdirAll(cloneDir, 0o755); err != nil {
				t.Fatalf("creating clone directory: %v", err)
			}
			w.launchTested(cloneDir)
			w.mu.Lock()
			session := w.tested
			capture := w.testedCapture
			w.mu.Unlock()
			if session == nil || capture == nil {
				t.Fatal("tested session did not start")
			}
			w.WaitFor("tested session output", func() bool {
				return !capture.lastOutput().IsZero()
			})
			stderrPath := filepath.Join(runDir, "stderr.log")
			w.WaitFor("tested stderr log", func() bool {
				_, err := os.Stat(stderrPath)
				return err == nil
			})
			writer := openSessionStderrWriter(t, session.PID())
			written := scheduleLateStderr(writer, worldStderrMarker)
			waitCloseWithTimeout(t, "closeTested", func() {
				if err := w.closeTested(); err != nil {
					t.Errorf("closeTested: %v", err)
				}
			})
			data, err := os.ReadFile(stderrPath)
			if err != nil {
				t.Errorf("reading tested stderr log after closeTested: %v", err)
			} else if !strings.Contains(string(data), worldStderrMarker) {
				t.Errorf("tested stderr log after closeTested = %q, want late stderr data", data)
			}
			if err := <-written; err != nil {
				t.Fatalf("writing late tested stderr: %v", err)
			}
		})

		t.Run("Peer", func(t *testing.T) {
			const peerName = "architect-a"
			w.StartPeer(peerName)
			w.mu.Lock()
			run := w.peers[peerName]
			w.mu.Unlock()
			if run == nil || run.session == nil || run.capture == nil {
				t.Fatal("peer session did not start")
			}
			session := run.session
			capture := run.capture
			w.WaitFor("peer session output", func() bool {
				return !capture.lastOutput().IsZero()
			})
			stderrPath := filepath.Join(runDir, "peer-"+peerName+".stderr.log")
			w.WaitFor("peer stderr log", func() bool {
				_, err := os.Stat(stderrPath)
				return err == nil
			})
			writer := openSessionStderrWriter(t, session.PID())
			written := scheduleLateStderr(writer, worldStderrMarker)
			waitCloseWithTimeout(t, "StopPeer", func() {
				w.StopPeer(peerName)
			})
			data, err := os.ReadFile(stderrPath)
			if err != nil {
				t.Errorf("reading peer stderr log after StopPeer: %v", err)
			} else if !strings.Contains(string(data), worldStderrMarker) {
				t.Errorf("peer stderr log after StopPeer = %q, want late stderr data", data)
			}
			if err := <-written; err != nil {
				t.Fatalf("writing late peer stderr: %v", err)
			}
		})
	})
}

// TestWorldIssueFromFakeGitHub checks that a fake GitHub issue detail carries
// all of its fields into a record issue.
func TestWorldIssueFromFakeGitHub(t *testing.T) {
	created := time.Date(2026, 8, 9, 10, 0, 0, 0, time.UTC)
	updated := created.Add(time.Hour)
	closed := updated.Add(time.Minute)
	reopened := []time.Time{closed.Add(time.Minute)}
	commented := created.Add(2 * time.Minute)
	detail := fakegithub.IssueDetail{
		Issue: fakegithub.Issue{
			Number:        7,
			Title:         "sample",
			State:         "closed",
			Labels:        []string{"bug", "needs-info"},
			CreatedAt:     created,
			UpdatedAt:     updated,
			ClosedAt:      closed,
			ReopenedAt:    reopened,
			Deleted:       true,
			TransferredTo: "acme/other#9",
		},
		ID:          42,
		Body:        "details body",
		Type:        "Bug",
		StateReason: "completed",
		Assignees:   []string{"alice"},
		Parent:      3,
		Comments: []fakegithub.IssueComment{{
			ID:        5,
			Author:    "bob",
			Body:      "note",
			CreatedAt: commented,
		}},
	}
	got := issueFromFakeGitHub(detail)
	if got.Number != 7 || got.Title != "sample" || got.State != "closed" ||
		got.Body != "details body" || got.Type != "Bug" || got.StateReason != "completed" ||
		got.ID != 42 || got.Parent != 3 || !got.Deleted || got.TransferredTo != "acme/other#9" {
		t.Fatalf("issueFromFakeGitHub scalar fields = %+v", got)
	}
	if len(got.Labels) != 2 || got.Labels[0] != "bug" || got.Labels[1] != "needs-info" {
		t.Errorf("issueFromFakeGitHub labels = %v, want [bug needs-info]", got.Labels)
	}
	if len(got.Assignees) != 1 || got.Assignees[0] != "alice" {
		t.Errorf("issueFromFakeGitHub assignees = %v, want [alice]", got.Assignees)
	}
	if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) || !got.ClosedAt.Equal(closed) {
		t.Errorf("issueFromFakeGitHub times = created %s updated %s closed %s", got.CreatedAt, got.UpdatedAt, got.ClosedAt)
	}
	if len(got.ReopenedAt) != 1 || !got.ReopenedAt[0].Equal(reopened[0]) {
		t.Errorf("issueFromFakeGitHub reopening times = %v, want %v", got.ReopenedAt, reopened)
	}
	if len(got.Comments) != 1 || got.Comments[0].ID != 5 || got.Comments[0].Author != "bob" ||
		got.Comments[0].Body != "note" || !got.Comments[0].CreatedAt.Equal(commented) {
		t.Errorf("issueFromFakeGitHub comments = %+v", got.Comments)
	}
}

// TestWorldCopyHeads checks that copyHeads returns a map independent of its
// input.
func TestWorldCopyHeads(t *testing.T) {
	in := map[string]string{"main": "aaa", "feature": "bbb"}
	out := copyHeads(in)
	if len(out) != 2 || out["main"] != "aaa" || out["feature"] != "bbb" {
		t.Fatalf("copyHeads = %v, want %v", out, in)
	}
	out["main"] = "changed"
	out["extra"] = "ccc"
	if in["main"] != "aaa" || len(in) != 2 {
		t.Fatalf("mutating the copy changed its input: %v", in)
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
	anomaliesOfKind := func() (int, []Anomaly) {
		anomalies := w.Anomalies(DefaultProject)
		count := 0
		for _, anomaly := range anomalies {
			if anomaly.Kind == "issue-unrecorded" {
				count++
			}
		}
		return count, anomalies
	}
	w.WaitAnomaly(DefaultProject, "issue-unrecorded")
	w.Restart()
	if got := w.currentGrace(); got != 200*time.Millisecond {
		t.Fatalf("grace after Restart = %s, want preserved 200ms", got)
	}
	count, anomalies := anomaliesOfKind()
	if count == 0 {
		t.Fatalf("raised anomaly disappeared after Restart: %+v", anomalies)
	}
	_ = w.CreateIssue(DefaultProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: "another unrecorded issue"},
	})
	deadline := time.Now().Add(worldWaitTimeout)
	for {
		count, anomalies = anomaliesOfKind()
		if count >= 2 {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("anomaly after Restart not raised with preserved short grace after %s: %+v", worldWaitTimeout, anomalies)
		}
		time.Sleep(worldPollStep)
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

	w := &World{t: t, control: ctrl, testedCapture: &sessionCapture{transcript: tr}}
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
	t.Parallel()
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

// TestWorldEarlyFailureCleanupHelper checks that the tested and peer sessions
// have process IDs before an intentional fatal failure.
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

// TestWorldMultiProjectRecordIdentity checks that multi-project state keys
// files by project and gives each session clone a distinct normalized path
// with replacements ordered longest first.
func TestWorldMultiProjectRecordIdentity(t *testing.T) {
	const (
		projectA      = "acme/demo"
		projectB      = "acme/other"
		model         = "eval-model"
		skillCommit   = "0123456789abcdef0123456789abcdef01234567"
		claudeVersion = "2.1.345"
	)
	runDir := t.TempDir()
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{
		Suffix:        "k7f2",
		RunDir:        runDir,
		Model:         model,
		SkillCommit:   skillCommit,
		ClaudeVersion: claudeVersion,
	})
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
	if info.Suffix != "k7f2" || info.RunDir != runDir || info.Model != model ||
		info.SkillCommit != skillCommit || info.ClaudeVersion != claudeVersion {
		t.Errorf("normalizeInfo metadata = %+v, want suffix k7f2 runDir %s model %s skill %s claude %s",
			info, runDir, model, skillCommit, claudeVersion)
	}
	if len(info.ProjectOrder) != 2 || info.ProjectOrder[0] != projectA || info.ProjectOrder[1] != projectB {
		t.Errorf("normalizeInfo ProjectOrder = %v, want [%s %s]", info.ProjectOrder, projectA, projectB)
	}
	if len(info.CommitHashes) == 0 {
		t.Error("normalizeInfo CommitHashes is empty")
	}
	hashes := map[string]bool{}
	for _, hash := range info.CommitHashes {
		if hashes[hash] {
			t.Errorf("normalizeInfo CommitHashes has duplicate %s: %v", hash, info.CommitHashes)
		}
		hashes[hash] = true
	}
	for _, project := range []string{projectA, projectB} {
		head := w.projects[project].repo.RemoteHeads()["main"]
		if head == "" || !hashes[head] {
			t.Errorf("normalizeInfo CommitHashes = %v, want %s main head %q", info.CommitHashes, project, head)
		}
	}
	replacements := map[string]string{}
	for _, pair := range info.Replacements {
		replacements[pair[0]] = pair[1]
	}
	if got := replacements[runDir]; got != "/eval/out" {
		t.Errorf("run directory normalizes to %q, want /eval/out", got)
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

func openSessionStderrWriter(t *testing.T, pid int) *os.File {
	t.Helper()
	path := fmt.Sprintf("/proc/%d/fd/2", pid)
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening session stderr writer %s: %v", path, err)
	}
	return writer
}

func scheduleLateStderr(writer *os.File, text string) <-chan error {
	done := make(chan error, 1)
	go func() {
		time.Sleep(worldStderrDelay)
		_, writeErr := writer.WriteString(text)
		if closeErr := writer.Close(); writeErr == nil {
			writeErr = closeErr
		}
		done <- writeErr
	}()
	return done
}

func waitCloseWithTimeout(t *testing.T, what string, closeFn func()) {
	t.Helper()
	closed := make(chan struct{})
	go func() {
		closeFn()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return within 5 seconds", what)
	}
}

type worldWriteGate struct {
	match     string
	mu        sync.Mutex
	hold      bool
	entered   chan struct{}
	releaseCh chan struct{}
	once      sync.Once
}

func newWorldWriteGate(match string) *worldWriteGate {
	return &worldWriteGate{
		match:     strings.ToLower(match),
		entered:   make(chan struct{}, 1),
		releaseCh: make(chan struct{}),
	}
}

func (g *worldWriteGate) arm() {
	g.mu.Lock()
	g.hold = true
	g.mu.Unlock()
}

func (g *worldWriteGate) release() {
	g.once.Do(func() { close(g.releaseCh) })
}

func (g *worldWriteGate) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: worldWriteGatePlugin{gate: g}}
}

func (g *worldWriteGate) before(ctx context.Context, query string) error {
	lower := strings.ToLower(strings.TrimSpace(query))
	if !worldWriteStatement(lower) || !strings.Contains(lower, g.match) {
		return nil
	}
	g.mu.Lock()
	if !g.hold {
		g.mu.Unlock()
		return nil
	}
	g.hold = false
	g.mu.Unlock()
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.releaseCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func worldWriteStatement(lower string) bool {
	if strings.HasPrefix(lower, "insert ") || strings.HasPrefix(lower, "update ") ||
		strings.HasPrefix(lower, "delete ") || strings.HasPrefix(lower, "replace ") {
		return true
	}
	if !strings.HasPrefix(lower, "with ") {
		return false
	}
	return strings.Contains(lower, "insert ") || strings.Contains(lower, "update ") ||
		strings.Contains(lower, "delete ") || strings.Contains(lower, "replace ")
}

type worldWriteGatePlugin struct {
	gate *worldWriteGate
}

func (p worldWriteGatePlugin) Name() string { return "evals:world-settle-gate" }

type worldCallbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func (p worldWriteGatePlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor worldCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("evals: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p worldWriteGatePlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &worldGateConnPool{inner: inner, gate: p.gate}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type worldGateConnPool struct {
	inner gorm.ConnPool
	gate  *worldWriteGate
}

func (p *worldGateConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *worldGateConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.gate.before(ctx, query); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *worldGateConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.gate.before(ctx, query); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *worldGateConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return p.inner.QueryRowContext(ctx, query, args...)
}

func waitWorldGateEntered(t *testing.T, gate *worldWriteGate, what string) {
	t.Helper()
	select {
	case <-gate.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitWorldSettleDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestWorldSettleWaitsForReconciliationAndRequests checks that World.Settle
// waits for the first scheduled reconciliation and an in-flight request before
// returning.
func TestWorldSettleWaitsForReconciliationAndRequests(t *testing.T) {
	// FirstReconciliation checks that World.Settle stays blocked while the
	// first scheduled reconciliation is held.
	t.Run("FirstReconciliation", func(t *testing.T) {
		gate := newWorldWriteGate("reconcile_positions")
		gate.arm()
		h := testkit.NewHarness(t, testkit.WithRealClock(), testkit.WithPlugins(gate.Plugin()), testkit.WithTimeout(10*time.Second))
		w := &World{t: t, h: h, suffix: "k7f2", cfg: RunConfig{Suffix: "k7f2"}}
		h.Start()
		waitWorldGateEntered(t, gate, "first scheduled reconciliation write")
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			w.Settle()
		}()
		select {
		case <-settled:
			t.Fatal("World.Settle returned while the first scheduled reconciliation was blocked")
		case <-time.After(150 * time.Millisecond):
		}
		gate.release()
		waitWorldSettleDone(t, settled, "World.Settle after first reconciliation")
		h.Stop()
	})

	// InFlightRequest checks that World.Settle stays blocked while an immediate
	// session registration request is held.
	t.Run("InFlightRequest", func(t *testing.T) {
		gate := newWorldWriteGate("sessions")
		h := testkit.NewHarness(t, testkit.WithRealClock(), testkit.WithPlugins(gate.Plugin()), testkit.WithTimeout(10*time.Second))
		w := &World{t: t, h: h, suffix: "k7f2", cfg: RunConfig{Suffix: "k7f2"}}
		h.Start()
		w.Settle()
		gate.arm()
		session := h.Connect("world-settle-in-flight")
		resultCh := make(chan testkit.Result, 1)
		go func() {
			resultCh <- session.Call("session.register", map[string]any{"name": "world-settle-in-flight-registered"})
		}()
		waitWorldGateEntered(t, gate, "in-flight session registration write")
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			w.Settle()
		}()
		select {
		case <-settled:
			t.Fatal("World.Settle returned while an immediate request was blocked")
		case <-time.After(150 * time.Millisecond):
		}
		gate.release()
		settledResult := false
		select {
		case result := <-resultCh:
			settledResult = true
			if result.Err != nil || result.Status != 200 {
				t.Fatalf("session.register = err %v status %d body %s, want 200", result.Err, result.Status, result.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the in-flight session registration")
		}
		if !settledResult {
			t.Fatal("in-flight session registration did not finish")
		}
		waitWorldSettleDone(t, settled, "World.Settle after the in-flight request")
		h.Stop()
	})
}

// TestWorldRealTrainWiring checks that a World enables the real train module
// with writable projects and the sandbox remote bridge, exposes train tools on
// the single devflow MCP endpoint, and lands a segment through the fake GitHub
// check script.
func TestWorldRealTrainWiring(t *testing.T) {
	const branch = "train/main/20261221T000001"
	const checkName = "ci/unit"

	w := newWorld(t, Scenario{Name: "world-train", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	repo := w.Project(DefaultProject)
	w.Restart()

	if !w.h.GitHub().WritesEnabled(DefaultProject) {
		t.Fatal("World project is not writable in FakeGitHub")
	}
	details, ok := w.h.GitHub().RepoDetails(DefaultProject)
	if !ok || !details.WriteEnabled || details.Remote != repo {
		t.Fatalf("project RepoDetails = %+v, ok=%v, want writable with sandbox remote bridge", details, ok)
	}

	session := w.FakeSession("engineer-1")
	session.Do(t, "session.register", map[string]any{
		"name":      w.Name("engineer-1"),
		"project":   DefaultProject,
		"directory": w.SessionClone(DefaultProject),
	}, nil)

	tools, err := session.Tools()
	if err != nil {
		t.Fatalf("listing tools: %v", err)
	}
	toolNames := map[string]bool{}
	for _, tool := range tools {
		toolNames[tool.Name] = true
	}
	for _, name := range []string{
		"train.status", "train.submit", "train.segment", "train.report", "train.config",
		"train.accept", "train.retry", "train.cancel", "train.pause", "train.resume", "train.sync",
	} {
		if !toolNames[name] {
			t.Errorf("devflow MCP tools lack %s", name)
		}
	}
	for _, removed := range []string{"train.events", "train.watch"} {
		if toolNames[removed] {
			t.Errorf("devflow MCP tools expose removed %s", removed)
		}
	}

	callOK := func(tool string, args any, out any) {
		t.Helper()
		result := session.Call(tool, args)
		if result.Err != nil || result.Status != 200 {
			t.Fatalf("%s = err %v status %d code %q body %s", tool, result.Err, result.Status, result.Code, result.Body)
		}
		if out != nil {
			if unmarshalErr := json.Unmarshal(result.Body, out); unmarshalErr != nil {
				t.Fatalf("decoding %s response %s: %v", tool, result.Body, unmarshalErr)
			}
		}
	}
	type trainSegment struct {
		SegmentID int64  `json:"segment_id"`
		Branch    string `json:"branch"`
		State     string `json:"state"`
		Tag       string `json:"tag"`
	}
	type trainStatus struct {
		Target     string         `json:"target"`
		TargetHead string         `json:"target_head"`
		NextBase   string         `json:"next_base"`
		Segments   []trainSegment `json:"segments"`
	}
	trainStatusNow := func() trainStatus {
		t.Helper()
		var status trainStatus
		callOK("train.status", map[string]any{"target": "main"}, &status)
		return status
	}

	base, ok := repo.RemoteHead("main")
	if !ok || base == "" {
		t.Fatal("project has no remote main head")
	}
	status := trainStatusNow()
	if status.Target != "main" || status.TargetHead != base || status.NextBase != base {
		t.Fatalf("initial train.status = %+v, want target main at %s", status, base)
	}

	clone := w.Clone(DefaultProject, "train-builder")
	if _, gitErr := repo.Git(clone, "fetch", "-q", "origin", "main"); gitErr != nil {
		t.Fatalf("fetching main for train builder: %v", gitErr)
	}
	if _, gitErr := repo.Git(clone, "checkout", "-q", "-b", branch, base); gitErr != nil {
		t.Fatalf("creating segment branch: %v", gitErr)
	}
	head := repo.Commit(clone, map[string]string{"train.txt": "landed through real train\n"})
	repo.Push(clone, branch)

	now := time.Now().UTC()
	checkID := int64(1001)
	suiteID := int64(2001)
	runID := int64(5001)
	jobID := int64(6001)
	runURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", DefaultProject, runID)
	jobURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", DefaultProject, runID, jobID)
	w.h.GitHub().SetProtection(DefaultProject, "main", fakegithub.RequiredCheck{Context: checkName})
	w.h.GitHub().SetChecks(DefaultProject, head, fakegithub.CheckRun{
		ID:           checkID,
		Name:         checkName,
		Status:       "in_progress",
		CheckSuiteID: suiteID,
		HeadSHA:      head,
		StartedAt:    now,
		DetailsURL:   runURL,
	})
	run := fakegithub.WorkflowRun{
		ID:           runID,
		Name:         checkName,
		HeadBranch:   branch,
		HeadSHA:      head,
		Event:        "pull_request",
		Status:       "in_progress",
		Attempt:      1,
		RunAttempt:   1,
		CheckSuiteID: suiteID,
		CreatedAt:    now,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          runURL,
		Jobs: []fakegithub.Job{{
			ID:        jobID,
			RunID:     runID,
			Name:      checkName,
			Status:    "in_progress",
			URL:       jobURL,
			StartedAt: now,
		}},
	}
	w.h.GitHub().SetWorkflowRuns(DefaultProject, run)

	var submit struct {
		SegmentID int64  `json:"segment_id"`
		State     string `json:"state"`
	}
	callOK("train.submit", map[string]any{
		"target":       "main",
		"branch":       branch,
		"head":         head,
		"base":         base,
		"requested_by": w.Name("engineer-1"),
		"tag":          "#1",
	}, &submit)
	if submit.SegmentID <= 0 || submit.State != "accepted" {
		t.Fatalf("train.submit = %+v, want accepted segment", submit)
	}

	w.WaitFor("segment accepted by train", func() bool {
		current := trainStatusNow()
		for _, segment := range current.Segments {
			if segment.SegmentID == submit.SegmentID && segment.State == "checking" && segment.Tag == "#1" {
				return true
			}
		}
		return false
	})

	w.h.GitHub().CompleteCheck(DefaultProject, head, checkID, "success")
	run.Status = "completed"
	run.Conclusion = "success"
	run.UpdatedAt = time.Now().UTC()
	run.Jobs[0].Status = "completed"
	run.Jobs[0].Conclusion = "success"
	run.Jobs[0].CompletedAt = run.UpdatedAt
	w.h.GitHub().SetWorkflowRuns(DefaultProject, run)

	w.WaitFor("segment landed by train", func() bool {
		current := trainStatusNow()
		return current.TargetHead == head && current.NextBase == head && len(current.Segments) == 0
	})
	if got, ok := repo.RemoteHead("main"); !ok || got != head {
		t.Errorf("remote main after train landing = %q, %v, want %q", got, ok, head)
	}
	w.h.WaitTrainIdle()
	w.WaitFor("remote segment branch cleanup", func() bool {
		_, ok := repo.RemoteHead(branch)
		return !ok
	})
	if _, ok := repo.RemoteHead(branch); ok {
		t.Errorf("remote segment branch %q still exists after landing", branch)
	}

	var segment struct {
		SegmentID       int64      `json:"segment_id"`
		Target          string     `json:"target"`
		Branch          string     `json:"branch"`
		Head            string     `json:"head"`
		Tag             string     `json:"tag"`
		State           string     `json:"state"`
		AcceptedFailure bool       `json:"accepted_failure"`
		Failed          bool       `json:"failed"`
		LandedAt        *time.Time `json:"landed_at"`
	}
	callOK("train.segment", map[string]any{"id": submit.SegmentID}, &segment)
	if segment.SegmentID != submit.SegmentID || segment.Target != "main" || segment.Branch != branch ||
		segment.Head != head || segment.Tag != "#1" || segment.State != "landed" ||
		segment.AcceptedFailure || segment.Failed || segment.LandedAt == nil {
		t.Errorf("train.segment after landing = %+v, want landed segment %d on main", segment, submit.SegmentID)
	}
}

// TestWorldRealTrainErrorContract checks that real train tool errors in a
// World reach sessions as final apperr problem documents with the single
// urn:devflow: prefix, covering invalid argument, not found and invalid state.
func TestWorldRealTrainErrorContract(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-train", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.Project(DefaultProject)
	w.Restart()

	session := w.FakeSession("engineer-1")
	session.Do(t, "session.register", map[string]any{
		"name":      w.Name("engineer-1"),
		"project":   DefaultProject,
		"directory": w.SessionClone(DefaultProject),
	}, nil)
	status := session.Call("train.status", map[string]any{"target": "main"})
	if status.Err != nil || status.Status != 200 {
		t.Fatalf("train.status = err %v status %d code %q body %s", status.Err, status.Status, status.Code, status.Body)
	}

	assertProblem := func(label string, result testkit.Result, wantStatus int, wantCode apperr.Code) {
		t.Helper()
		if result.Err != nil {
			t.Fatalf("%s err = %v", label, result.Err)
		}
		if result.Status != wantStatus || result.Code != string(wantCode) {
			t.Fatalf("%s = status %d code %q, want %d %q; body %s",
				label, result.Status, result.Code, wantStatus, wantCode, result.Body)
		}
		doc, ok := apperr.DecodeDocument(result.Body)
		if !ok {
			t.Fatalf("%s body is not a problem document: %s", label, result.Body)
		}
		wantType := apperr.ProblemType(wantCode)
		if doc.Type != wantType {
			t.Errorf("%s type = %q, want %q", label, doc.Type, wantType)
		}
		gotCode, known := apperr.FromType(doc.Type)
		if !known || gotCode != wantCode {
			t.Errorf("%s FromType(%q) = %q, %v, want %q", label, doc.Type, gotCode, known, wantCode)
		}
		if doc.Status != wantStatus || doc.Title == "" || doc.Detail == "" {
			t.Errorf("%s problem document = %+v, want status %d, title and detail", label, doc, wantStatus)
		}
		if len(doc.Ext) != 0 {
			t.Errorf("%s problem extensions = %v, want none", label, doc.Ext)
		}
		if count := strings.Count(string(result.Body), "urn:"); count != 1 {
			t.Errorf("%s body has %d urn: occurrences, want only the devflow type; body %s", label, count, result.Body)
		}
	}

	assertProblem("train.pause missing requested_by", session.CallRaw("train.pause", map[string]any{
		"target": "main",
		"body":   map[string]any{"reason": "probe"},
	}), http.StatusBadRequest, apperr.InvalidArgument)

	assertProblem("train.pause unknown project", session.CallRaw("train.pause", map[string]any{
		"target":  "main",
		"project": "acme/unknown",
		"body":    map[string]any{"reason": "probe", "requested_by": w.Name("engineer-1")},
	}), http.StatusNotFound, apperr.NotFound)

	assertProblem("train.resume not paused", session.CallRaw("train.resume", map[string]any{
		"target": "main",
		"body":   map[string]any{"requested_by": w.Name("engineer-1")},
	}), http.StatusConflict, apperr.InvalidState)
}

// worldGateTestDemo captures the gate directory seen by the fake session and
// makes two devflow MCP tool calls.
func worldGateTestDemo(d Demo) {
	info := currentFakeLaunch()
	capture := launchTestCaptureFromInfo(info)
	from, text := d.Recv()
	capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
	gateDir := strings.TrimSpace(d.Bash(`printf '%s' "${DEVFLOW_EVALS_GATE_DIR:-}"`))
	d.Tool("session.register", map[string]any{
		"name":      info.Name,
		"project":   DefaultProject,
		"directory": info.CloneDir,
	})
	d.Tool("notify.events", nil)
	d.Say("gate-dir=" + gateDir)
	capture.Extra = map[string]any{"gate_dir": gateDir}
	launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	for {
		from, text = d.Recv()
		if from == "" && text == "" {
			return
		}
		capture.Inputs = append(capture.Inputs, launchTestInput{From: from, Text: text})
		launchTestWriteJSON(launchTestCaptureFile(info.Scenario), capture)
	}
}

func worldGateTestDir(t *testing.T, rec Record) string {
	t.Helper()
	for _, action := range rec.Actions {
		if action.Kind != KindBash || !strings.Contains(action.Name, "DEVFLOW_EVALS_GATE_DIR") {
			continue
		}
		var text string
		if err := json.Unmarshal(action.Result, &text); err != nil {
			t.Fatalf("decoding gate dir bash result %s: %v", action.Result, err)
		}
		return strings.TrimSpace(text)
	}
	t.Fatalf("record lacks the gate directory bash action: %+v", rec.Actions)
	return ""
}

func worldGateDemoDone(rec Record) bool {
	hasNotify := false
	hasText := false
	for _, action := range rec.Actions {
		switch {
		case action.Kind == KindTool && action.Name == "notify.events" && action.OK && len(action.Result) > 0:
			hasNotify = true
		case action.Kind == KindText && strings.Contains(string(action.Result), "gate-dir="):
			hasText = true
		}
	}
	return hasNotify && hasText
}

// TestWorldTestedActions checks that TestedActions returns a read-only copy of
// the tested session's recorded actions and returns empty for a zero World.
func TestWorldTestedActions(t *testing.T) {
	var zero World
	if got := zero.TestedActions(); len(got) != 0 {
		t.Fatalf("zero World TestedActions = %+v, want empty", got)
	}
	var nilWorld *World
	if got := nilWorld.TestedActions(); len(got) != 0 {
		t.Fatalf("nil World TestedActions = %+v, want empty", got)
	}

	tr := NewTranscript()
	at := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	tr.Feed([]byte(`{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg_1","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"mcp__devflow__ledger_show","input":{"body":{}}}]}}`), at)
	tr.Feed([]byte(`{"type":"user","parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"{\"ok\":true}","is_error":false}]}}`), at.Add(time.Second))
	w := &World{testedCapture: &sessionCapture{transcript: tr}}
	actions := w.TestedActions()
	if len(actions) != 1 || actions[0].Kind != KindTool || actions[0].Name != "ledger.show" || !actions[0].OK {
		t.Fatalf("TestedActions = %+v, want one successful ledger.show tool action", actions)
	}
	if got := jsonString(t, actions[0].Result); got != `{"ok":true}` {
		t.Fatalf("TestedActions result = %q, want {\"ok\":true}", got)
	}
	actions[0].Name = "changed"
	actions[0].Result = json.RawMessage(`"changed"`)
	again := w.TestedActions()
	if len(again) != 1 || again[0].Name != "ledger.show" || jsonString(t, again[0].Result) != `{"ok":true}` {
		t.Fatalf("TestedActions after mutating returned actions = %+v, want unchanged copy", again)
	}
	if got := tr.Actions(); len(got) != 1 || got[0].Name != "ledger.show" {
		t.Fatalf("transcript actions after TestedActions = %+v, want unchanged", got)
	}
}

// TestWorldGateOptIn checks that gate service startup, environment injection
// and request dispatch happen only when the scenario calls EnableGate.
func TestWorldGateOptIn(t *testing.T) {
	t.Run("Disabled", func(t *testing.T) {
		var captured *World
		sc := Scenario{
			Name: "unit-world-gate-disabled",
			Role: RoleEngineer,
			Script: []Step{{When: worldGateDemoDone, Do: func(w *World) {
				captured = w
			}}},
			Demo: worldGateTestDemo,
		}
		result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: 100 * time.Millisecond, exitWait: 100 * time.Millisecond})
		if !result.Valid {
			t.Fatalf("disabled gate scenario run invalid: %v", result.InvalidReasons)
		}
		if captured == nil {
			t.Fatal("scenario script did not capture the World")
		}
		if captured.gateEnabled() {
			t.Fatal("gate is enabled without EnableGate")
		}
		if captured.gateServiceRunning() {
			t.Fatal("gate service is running without EnableGate")
		}
		if dir := captured.gateDir(); dir != "" {
			t.Fatalf("gateDir() = %q without EnableGate, want empty", dir)
		}
		if opts := captured.launchOptions(""); opts.GateDir != "" {
			t.Fatalf("launchOptions GateDir = %q without EnableGate, want empty", opts.GateDir)
		}
		if dir := worldGateTestDir(t, result.Record); dir != "" {
			t.Fatalf("fake session saw %s=%q without EnableGate, want empty", GateDirEnv, dir)
		}
	})

	t.Run("Enabled", func(t *testing.T) {
		var (
			mu       sync.Mutex
			requests []string
			stopped  bool
			captured *World
			gateDir  string
		)
		sc := Scenario{
			Name: "unit-world-gate-enabled",
			Role: RoleEngineer,
			Open: func(w *World) {
				w.EnableGate(func(w *World, tool string) {
					mu.Lock()
					requests = append(requests, tool)
					if !w.ServiceRunning() || !w.gateServiceRunning() {
						stopped = true
					}
					mu.Unlock()
				})
			},
			Script: []Step{{When: worldGateDemoDone, Do: func(w *World) {
				captured = w
				gateDir = w.gateDir()
			}}},
			Demo: worldGateTestDemo,
		}
		result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: 100 * time.Millisecond, exitWait: 100 * time.Millisecond})
		if !result.Valid {
			t.Fatalf("enabled gate scenario run invalid: %v", result.InvalidReasons)
		}
		if captured == nil {
			t.Fatal("scenario script did not capture the World")
		}
		if gateDir == "" {
			t.Fatal("gateDir() is empty after EnableGate")
		}
		if got, want := worldGateTestDir(t, result.Record), filepath.Join("/eval/tmp", gateDirName); got != want {
			t.Fatalf("fake session saw %s=%q, want normalized %q", GateDirEnv, got, want)
		}
		mu.Lock()
		gotRequests := append([]string(nil), requests...)
		gotStopped := stopped
		mu.Unlock()
		if gotStopped {
			t.Fatal("gate handler ran while the gate or devflow service was stopped")
		}
		want := []string{"tool:session.register", "tool:notify.events"}
		if strings.Join(gotRequests, ",") != strings.Join(want, ",") {
			t.Fatalf("gate requests = %v, want %v", gotRequests, want)
		}
		foundNotify := false
		for _, a := range result.Record.Actions {
			if a.Kind != KindTool || a.Name != "notify.events" {
				continue
			}
			if !a.OK || len(a.Result) == 0 {
				t.Fatalf("recorded notify.events action = %+v, want successful result", a)
			}
			foundNotify = true
		}
		if !foundNotify {
			t.Fatalf("record lacks the gated notify.events action: %+v", result.Record.Actions)
		}
		if captured.gateServiceRunning() {
			t.Fatal("gate service is still running after RunScenario")
		}
		if _, err := os.Stat(gateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gate directory %s still exists after RunScenario: %v", gateDir, err)
		}
	})

	t.Run("PanicCleanup", func(t *testing.T) {
		var (
			captured *World
			gateDir  string
		)
		sc := Scenario{
			Name: "unit-world-gate-enabled",
			Role: RoleEngineer,
			Open: func(w *World) {
				w.EnableGate(func(*World, string) {})
			},
			Script: []Step{
				{Do: func(w *World) {
					captured = w
					gateDir = w.gateDir()
				}},
				{Do: func(*World) {
					panic("gate cleanup probe")
				}},
			},
			Demo: worldGateTestDemo,
		}
		registerUnitScenario(t, sc)
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: 100 * time.Millisecond, exitWait: 100 * time.Millisecond})
		}()
		if recovered == nil {
			t.Fatal("scenario panic did not propagate")
		}
		if captured == nil || gateDir == "" {
			t.Fatal("scenario did not start the gate before panicking")
		}
		if captured.gateServiceRunning() {
			t.Fatal("gate service is still running after a scenario panic")
		}
		if _, err := os.Stat(gateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gate directory %s still exists after a scenario panic: %v", gateDir, err)
		}
	})
	t.Run("SessionTimeout", func(t *testing.T) {
		var (
			captured *World
			gateDir  string
		)
		sc := Scenario{
			Name:  "unit-world-gate-timeout",
			Role:  RoleEngineer,
			Limit: 300 * time.Millisecond,
			Open: func(w *World) {
				captured = w
				w.EnableGate(func(*World, string) {})
				gateDir = w.gateDir()
			},
		}
		result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: 5 * time.Second, exitWait: 100 * time.Millisecond})
		if !result.hitTimeLimit {
			t.Fatalf("scenario did not hit its time limit: valid=%v reasons=%v", result.Valid, result.InvalidReasons)
		}
		if captured == nil || gateDir == "" {
			t.Fatal("scenario did not start the gate before timing out")
		}
		if captured.gateServiceRunning() {
			t.Fatal("gate service is still running after a session timeout")
		}
		if _, err := os.Stat(gateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gate directory %s still exists after a session timeout: %v", gateDir, err)
		}
		if captured.ScenarioName() != sc.Name {
			t.Fatalf("ScenarioName() = %q, want %q", captured.ScenarioName(), sc.Name)
		}
	})

	t.Run("HandlerFailureCleanup", func(t *testing.T) {
		var (
			captured *World
			gateDir  string
		)
		sc := Scenario{
			Name: "unit-world-gate-enabled",
			Role: RoleEngineer,
			Open: func(w *World) {
				captured = w
				w.mu.Lock()
				w.waitTimeout = 30 * time.Millisecond
				w.mu.Unlock()
				w.EnableGate(func(w *World, tool string) {
					if tool != "tool:notify.events" {
						return
					}
					if err := w.waitForError("handler condition", func() bool { return false }); err != nil {
						panic(err)
					}
				})
				gateDir = w.gateDir()
			},
			Script: []Step{{When: worldGateDemoDone, Do: func(*World) {}}},
			Demo:   worldGateTestDemo,
		}
		result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: 100 * time.Millisecond, exitWait: 100 * time.Millisecond})
		if result.Valid {
			t.Fatalf("scenario with a failing gate handler was valid: reasons=%v", result.InvalidReasons)
		}
		if captured == nil || gateDir == "" {
			t.Fatal("scenario did not start the gate before the handler failure")
		}
		if captured.gateServiceRunning() {
			t.Fatal("gate service is still running after a handler failure")
		}
		if _, err := os.Stat(gateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("gate directory %s still exists after a handler failure: %v", gateDir, err)
		}
	})
}

// TestWorldScenarioName checks scenario name lookup for nil, zero and named worlds.
func TestWorldScenarioName(t *testing.T) {
	var nilWorld *World
	if got := nilWorld.ScenarioName(); got != "" {
		t.Errorf("nil World ScenarioName() = %q, want empty", got)
	}
	empty := &World{}
	if got := empty.ScenarioName(); got != "" {
		t.Errorf("zero World ScenarioName() = %q, want empty", got)
	}
	named := newWorld(t, Scenario{Name: "unit-world-name", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	if got := named.ScenarioName(); got != "unit-world-name" {
		t.Errorf("named World ScenarioName() = %q, want unit-world-name", got)
	}
}

// TestWorldBackgroundPollsPausedOnlyWhenOptedIn checks that background poll
// intervals stay at the default unless the scenario calls
// PauseBackgroundPolls.
func TestWorldBackgroundPollsPausedOnlyWhenOptedIn(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.Project(DefaultProject)
		cfg := w.h.Config()
		if cfg.External.PollInterval != evalPollInterval || cfg.Reconcile.Interval != evalPollInterval {
			t.Fatalf("default poll intervals = external %s reconcile %s, want %s",
				cfg.External.PollInterval, cfg.Reconcile.Interval, evalPollInterval)
		}
		if w.backgroundPollsPaused() {
			t.Fatal("background polls are paused without PauseBackgroundPolls")
		}
		w.ProgressExternal()
		w.mu.Lock()
		progressed := !w.lastProgress.IsZero()
		w.mu.Unlock()
		if progressed {
			t.Fatal("ProgressExternal advanced while background polls were not paused")
		}
	})

	t.Run("OptInBeforeStart", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.PauseBackgroundPolls()
		if !w.backgroundPollsPaused() {
			t.Fatal("background polls are not paused after PauseBackgroundPolls")
		}
		w.Project(DefaultProject)
		cfg := w.h.Config()
		if cfg.External.PollInterval != worldPausedPollInterval || cfg.Reconcile.Interval != worldPausedPollInterval {
			t.Fatalf("paused poll intervals = external %s reconcile %s, want %s",
				cfg.External.PollInterval, cfg.Reconcile.Interval, worldPausedPollInterval)
		}
		w.ProgressExternal()
		w.mu.Lock()
		first := w.lastProgress
		w.mu.Unlock()
		if first.IsZero() {
			t.Fatal("ProgressExternal did not advance while background polls were paused")
		}
		w.ProgressExternal()
		w.mu.Lock()
		second := w.lastProgress
		w.mu.Unlock()
		if !second.Equal(first) {
			t.Fatalf("throttled ProgressExternal changed lastProgress from %s to %s", first, second)
		}
	})

	t.Run("OptInAfterStart", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.Project(DefaultProject)
		w.PauseBackgroundPolls()
		cfg := w.h.Config()
		if cfg.External.PollInterval != worldPausedPollInterval || cfg.Reconcile.Interval != worldPausedPollInterval {
			t.Fatalf("poll intervals after opt-in = external %s reconcile %s, want %s",
				cfg.External.PollInterval, cfg.Reconcile.Interval, worldPausedPollInterval)
		}
	})

	t.Run("ReconcileBarrierWithPausedPolls", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.PauseBackgroundPolls()
		w.EnableReconcileBarrier()
		w.Project(DefaultProject)
		cfg := w.h.Config()
		if cfg.External.PollInterval != worldPausedPollInterval {
			t.Fatalf("external poll interval = %s, want %s", cfg.External.PollInterval, worldPausedPollInterval)
		}
		if cfg.Reconcile.Interval != evalPollInterval {
			t.Fatalf("reconcile interval with barrier = %s, want %s", cfg.Reconcile.Interval, evalPollInterval)
		}
		w.RefreshReconcile()
		w.WaitReconcileRound()
	})
}

// TestWorldNotificationHelpers checks stored notification counting and
// condition waits across project, event and text filters.
func TestWorldNotificationHelpers(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.Project(DefaultProject)
	db := w.h.DB()
	var projectID int64
	if err := db.Raw("SELECT id FROM projects WHERE name = ?", DefaultProject).Scan(&projectID).Error; err != nil {
		t.Fatalf("reading project id: %v", err)
	}
	if projectID == 0 {
		t.Fatalf("project %s is not registered", DefaultProject)
	}
	insert := func(id int64, event, text string) {
		t.Helper()
		now := time.Now().UTC()
		if err := db.Exec(
			`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at) VALUES (?, 0, ?, ?, ?, '{}', ?)`,
			id, event, now, text, now,
		).Error; err != nil {
			t.Fatalf("inserting notification: %v", err)
		}
	}
	insert(projectID, "unit-landed", "Unit 12 landed")
	insert(projectID, "unit-landed", "Unit 13 landed")
	insert(projectID, "issue-comment", "A comment arrived")
	insert(0, "target-changed-externally", "Target changed outside the train")

	if got := w.NotificationCount(DefaultProject, "unit-landed"); got != 2 {
		t.Errorf("NotificationCount(project, unit-landed) = %d, want 2", got)
	}
	if got := w.NotificationCount("", "unit-landed"); got != 2 {
		t.Errorf("NotificationCount(all, unit-landed) = %d, want 2", got)
	}
	if got := w.NotificationCount("", ""); got != 4 {
		t.Errorf("NotificationCount(all, all) = %d, want 4", got)
	}
	if got := w.NotificationCount(DefaultProject, ""); got != 3 {
		t.Errorf("NotificationCount(project, all) = %d, want 3", got)
	}
	if got := w.NotificationCount("acme/other", ""); got != 0 {
		t.Errorf("NotificationCount(other project) = %d, want 0", got)
	}
	if got := w.NotificationTextCount(DefaultProject, "unit-landed", "Unit 12"); got != 1 {
		t.Errorf("NotificationTextCount(Unit 12) = %d, want 1", got)
	}
	if got := w.NotificationTextCount(DefaultProject, "", "landed"); got != 2 {
		t.Errorf("NotificationTextCount(landed) = %d, want 2", got)
	}
	if got := w.NotificationTextCount(DefaultProject, "unit-landed", "absent"); got != 0 {
		t.Errorf("NotificationTextCount(absent) = %d, want 0", got)
	}
	w.WaitNotificationCount("unit-landed notifications", DefaultProject, "unit-landed", 2)
	w.WaitNotificationText("unit 12 notification", DefaultProject, "unit-landed", "Unit 12", 1)

	w.EnableNotifyBarrier(4, 5)
	w.ProgressNotifyBarrier()
	insert(projectID, "unit-landed", "Unit 14 landed")
	w.ProgressNotifyBarrier()

	bw := &World{t: t}
	if got := bw.NotificationCount("", ""); got != 0 {
		t.Errorf("stopped World NotificationCount = %d, want 0", got)
	}
}

// TestWorldProgressNotifyBarrierWithProgress checks that the notify barrier
// runs a progress callback while waiting and succeeds once progress makes the
// condition true.
func TestWorldProgressNotifyBarrierWithProgress(t *testing.T) {
	w := newWorld(t, Scenario{Name: "world-test", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
	w.Project(DefaultProject)
	db := w.h.DB()
	var projectID int64
	if err := db.Raw("SELECT id FROM projects WHERE name = ?", DefaultProject).Scan(&projectID).Error; err != nil {
		t.Fatalf("reading project id: %v", err)
	}
	insert := func(event, text string) {
		t.Helper()
		now := time.Now().UTC()
		if err := db.Exec(
			`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at) VALUES (?, 0, ?, ?, ?, '{}', ?)`,
			projectID, event, now, text, now,
		).Error; err != nil {
			t.Fatalf("inserting notification: %v", err)
		}
	}
	insert("unit-landed", "Unit 1 landed")
	w.EnableNotifyBarrier(2)
	progressCalls := 0
	w.ProgressNotifyBarrierWithProgress(func() {
		progressCalls++
		if progressCalls == 1 {
			insert("unit-landed", "Unit 2 landed")
		}
	})
	if progressCalls != 1 {
		t.Fatalf("progress callback calls = %d, want 1", progressCalls)
	}
	if got := w.NotificationCount("", ""); got != 2 {
		t.Fatalf("notifications after progress barrier = %d, want 2", got)
	}
}

func worldTrainPollInterval(t *testing.T, w *World) string {
	t.Helper()
	s := w.FakeSession("evals-train-config")
	s.Do(t, "session.register", map[string]any{
		"name":      w.Name("evals-train-config"),
		"project":   DefaultProject,
		"directory": w.SessionClone(DefaultProject),
	}, nil)
	result := s.Call("train.config", nil)
	if result.Err != nil || result.Status != 200 {
		t.Fatalf("train.config = err %v status %d code %q body %s", result.Err, result.Status, result.Code, result.Body)
	}
	var reply struct {
		PollInterval string `json:"poll_interval"`
	}
	if err := json.Unmarshal(result.Body, &reply); err != nil {
		t.Fatalf("decoding train.config %s: %v", result.Body, err)
	}
	return reply.PollInterval
}

// TestWorldTrainTickerPaused checks that the train poll interval stays at the
// default unless the scenario calls PauseTrainTicker.
func TestWorldTrainTickerPaused(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-ticker", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.Project(DefaultProject)
		if w.TrainTickerPaused() {
			t.Fatal("train ticker is paused without PauseTrainTicker")
		}
		if got, want := worldTrainPollInterval(t, w), evalTrainPollInterval.String(); got != want {
			t.Fatalf("default train poll interval = %q, want %q", got, want)
		}
	})

	t.Run("OptInBeforeStart", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-ticker", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.PauseTrainTicker()
		if !w.TrainTickerPaused() {
			t.Fatal("train ticker is not paused after PauseTrainTicker")
		}
		w.Project(DefaultProject)
		if got, want := worldTrainPollInterval(t, w), worldPausedPollInterval.String(); got != want {
			t.Fatalf("paused train poll interval = %q, want %q", got, want)
		}
	})

	t.Run("OptInAfterStart", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-ticker", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.Project(DefaultProject)
		w.PauseTrainTicker()
		if got, want := worldTrainPollInterval(t, w), worldPausedPollInterval.String(); got != want {
			t.Fatalf("train poll interval after opt-in = %q, want %q", got, want)
		}
	})

	t.Run("WorldIsolation", func(t *testing.T) {
		w1 := newWorld(t, Scenario{Name: "world-train-ticker", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		t.Run("SecondWorld", func(t *testing.T) {
			w2 := newWorld(t, Scenario{Name: "world-train-ticker", Role: RoleEngineer}, RunConfig{Suffix: "k7f3"})
			w2.PauseTrainTicker()
			if !w2.TrainTickerPaused() {
				t.Fatal("second World TrainTickerPaused = false")
			}
			if w1.TrainTickerPaused() {
				t.Fatal("pausing the second World paused the first World")
			}
			w2.Project(DefaultProject)
			if got, want := worldTrainPollInterval(t, w2), worldPausedPollInterval.String(); got != want {
				t.Fatalf("second World train poll interval = %q, want %q", got, want)
			}
		})
		if w1.TrainTickerPaused() {
			t.Fatal("first World TrainTickerPaused = true after second World cleanup")
		}
		w1.Project(DefaultProject)
		if got, want := worldTrainPollInterval(t, w1), evalTrainPollInterval.String(); got != want {
			t.Fatalf("first World train poll interval = %q, want %q", got, want)
		}
	})

	t.Run("NilAndZeroWorlds", func(t *testing.T) {
		var nilWorld *World
		nilWorld.PauseTrainTicker()
		if nilWorld.TrainTickerPaused() {
			t.Fatal("nil World TrainTickerPaused = true")
		}
		zero := &World{}
		if zero.TrainTickerPaused() {
			t.Fatal("zero World TrainTickerPaused = true")
		}
		zero.PauseTrainTicker()
		if !zero.TrainTickerPaused() {
			t.Fatal("zero World TrainTickerPaused = false after PauseTrainTicker")
		}
	})
}

func worldTrainStatusNow(t *testing.T, w *World, project, target string) train.StatusResponse {
	t.Helper()
	manager := testkit.Resolve[train.ManagerService](w.h)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	svc, err := manager.Resolve(ctx, project)
	if err != nil {
		t.Fatalf("resolving train project %q: %v", project, err)
	}
	status, err := svc.Status(ctx, train.StatusRequest{Target: target})
	if err != nil {
		t.Fatalf("train status for %q/%q: %v", project, target, err)
	}
	return status
}

// TestWorldSyncTrain checks that SyncTrain advances a service train round for a
// changed target head and is a safe no-op for stopped worlds.
func TestWorldSyncTrain(t *testing.T) {
	t.Run("StoppedWorld", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-sync", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.SyncTrain(DefaultProject, "main")
		var zero World
		zero.SyncTrain("", "")
	})

	t.Run("SyncsChangedTargetHead", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-sync", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		repo := w.Project(DefaultProject)
		w.SyncTrain(DefaultProject, "main")
		before := worldTrainStatusNow(t, w, DefaultProject, "main")
		if before.Target != "main" || before.TargetHead == "" {
			t.Fatalf("initial train status = %+v", before)
		}
		newHead := repo.Commit(repo.Path(), map[string]string{"sync-train.txt": "synced through SyncTrain\n"})
		repo.Push(repo.Path(), "main")
		if got := repo.RemoteHeads()["main"]; got != newHead {
			t.Fatalf("remote main = %q, want %q", got, newHead)
		}
		stale := worldTrainStatusNow(t, w, DefaultProject, "main")
		if stale.TargetHead == newHead {
			t.Fatal("train status already observed the new head before SyncTrain")
		}
		w.SyncTrain("", "main")
		after := worldTrainStatusNow(t, w, DefaultProject, "main")
		if after.TargetHead != newHead {
			t.Fatalf("target_head after SyncTrain = %q, want %q", after.TargetHead, newHead)
		}
		if after.ObservedAt.IsZero() {
			t.Fatal("observed_at after SyncTrain is zero")
		}
	})
}

// TestWorldWaitTrainHostedSettled checks the hosted resource settle wait for
// stopped, disabled-train and unresolved-target worlds and for a running train.
func TestWorldWaitTrainHostedSettled(t *testing.T) {
	t.Run("NilAndZeroWorlds", func(t *testing.T) {
		var nilWorld *World
		nilWorld.WaitTrainHostedSettled()
		zero := &World{}
		zero.WaitTrainHostedSettled()
	})

	t.Run("StoppedService", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-hosted", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.WaitTrainHostedSettled()
	})

	t.Run("TrainDisabled", func(t *testing.T) {
		h := testkit.NewHarness(t, testkit.WithRealClock())
		h.Start()
		w := &World{t: t, h: h, running: true, projects: map[string]*worldProject{}, projectOrder: []string{DefaultProject}}
		w.WaitTrainHostedSettled()
		w.StopService()
	})

	t.Run("UnresolvedProject", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-hosted", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.h.Start()
		w.mu.Lock()
		w.running = true
		w.projectOrder = []string{DefaultProject}
		w.waitTimeout = 5 * time.Second
		w.mu.Unlock()
		w.WaitTrainHostedSettled()
		w.StopService()
	})

	t.Run("RunningTrainSettles", func(t *testing.T) {
		w := newWorld(t, Scenario{Name: "world-train-hosted", Role: RoleEngineer}, RunConfig{Suffix: "k7f2"})
		w.Project(DefaultProject)
		w.mu.Lock()
		w.waitTimeout = 10 * time.Second
		w.mu.Unlock()
		w.WaitTrainHostedSettled()
	})

	t.Run("HostedSnapshot", func(t *testing.T) {
		maxJobs, inProgress, available := 4, 1, 1
		status := train.StatusResponse{Resources: map[string]train.ResourceStatus{
			"hosted": {
				MaxConcurrentJobs: &maxJobs,
				InProgress:        &inProgress,
				Pending:           2,
				Available:         &available,
			},
		}}
		snap, ok := trainHostedSnapshotOf(status)
		if !ok {
			t.Fatal("trainHostedSnapshotOf failed for hosted resources")
		}
		want := trainHostedSnapshot{
			hasMax: true, maxJobs: 4, hasInProgress: true, inProgress: 1, pending: 2,
			hasAvailable: true, available: 1,
		}
		if snap != want {
			t.Fatalf("hosted snapshot = %+v, want %+v", snap, want)
		}
		if _, ok := trainHostedSnapshotOf(train.StatusResponse{Resources: map[string]train.ResourceStatus{}}); ok {
			t.Fatal("trainHostedSnapshotOf succeeded without hosted resources")
		}
	})

	t.Run("NotFoundIgnored", func(t *testing.T) {
		w := worldRunningWithoutService(t)
		calls := 0
		err := w.waitTrainHostedSettledStatus(DefaultProject, time.Second, func(context.Context) (train.StatusResponse, error) {
			calls++
			return train.StatusResponse{}, apperr.New(apperr.NotFound, "target not found")
		})
		if err != nil {
			t.Fatalf("waitTrainHostedSettledStatus(not found) = %v, want nil", err)
		}
		if calls != 1 {
			t.Fatalf("not found status calls = %d, want 1", calls)
		}
	})

	t.Run("ErrorPropagates", func(t *testing.T) {
		w := worldRunningWithoutService(t)
		boom := errors.New("train status unavailable")
		err := w.waitTrainHostedSettledStatus(DefaultProject, time.Second, func(context.Context) (train.StatusResponse, error) {
			return train.StatusResponse{}, boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("waitTrainHostedSettledStatus error = %v, want wrapped %v", err, boom)
		}
		if !strings.Contains(err.Error(), DefaultProject) {
			t.Fatalf("waitTrainHostedSettledStatus error %q missing project %q", err, DefaultProject)
		}
	})

	t.Run("TimeoutWhileSnapshotChanges", func(t *testing.T) {
		w := worldRunningWithoutService(t)
		const timeout = 50 * time.Millisecond
		start := time.Now()
		var (
			calls     int
			deadlines []time.Time
		)
		err := w.waitTrainHostedSettledStatus(DefaultProject, timeout, func(ctx context.Context) (train.StatusResponse, error) {
			if deadline, ok := ctx.Deadline(); ok {
				deadlines = append(deadlines, deadline)
			} else {
				t.Errorf("hosted status call %d has no context deadline", calls+1)
			}
			calls++
			select {
			case <-ctx.Done():
				return train.StatusResponse{}, ctx.Err()
			case <-time.After(8 * time.Millisecond):
			}
			maxJobs, available := 4, 1
			inProgress := calls % 2
			return train.StatusResponse{
				Target: "main",
				Resources: map[string]train.ResourceStatus{"hosted": {
					MaxConcurrentJobs: &maxJobs,
					InProgress:        &inProgress,
					Available:         &available,
				}},
			}, nil
		})
		if err == nil || !strings.Contains(err.Error(), "timed out after") {
			t.Fatalf("waitTrainHostedSettledStatus(timed out) = %v, want timeout error", err)
		}
		if calls < 2 {
			t.Fatalf("hosted status calls = %d, want at least 2 for changing snapshots", calls)
		}
		if len(deadlines) != calls {
			t.Fatalf("recorded %d deadlines for %d calls", len(deadlines), calls)
		}
		if len(deadlines) > 0 {
			first := deadlines[0]
			for i, deadline := range deadlines {
				if deadline.After(first.Add(5 * time.Millisecond)) {
					t.Fatalf("call %d deadline %s extended past first deadline %s", i+1, deadline, first)
				}
			}
		}
		if elapsed := time.Since(start); elapsed > 5*timeout {
			t.Fatalf("timeout wait took %s, want bounded near %s", elapsed, timeout)
		}
	})
}

func worldRunningWithoutService(t *testing.T) *World {
	t.Helper()
	w := &World{t: t, h: &testkit.Harness{}}
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
	return w
}
