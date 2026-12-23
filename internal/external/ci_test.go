package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var ciTestStart = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

func ciAt(seconds int) time.Time {
	return ciTestStart.Add(time.Duration(seconds) * time.Second)
}

func ciRunURL(project string, id int64) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", project, id)
}

func ciFakeJob(name, status, conclusion string, completed time.Time) fakegithub.Job {
	return fakegithub.Job{Name: name, Status: status, Conclusion: conclusion, CompletedAt: completed}
}

func ciFakeRun(id int64, name, branch, commit, status, conclusion string, attempt int, created, started, updated time.Time, url string, jobs ...fakegithub.Job) fakegithub.WorkflowRun {
	return fakegithub.WorkflowRun{
		ID:         id,
		Name:       name,
		Branch:     branch,
		HeadSHA:    commit,
		Event:      "push",
		Status:     status,
		Conclusion: conclusion,
		Attempt:    attempt,
		CreatedAt:  created,
		StartedAt:  started,
		UpdatedAt:  updated,
		URL:        url,
		Jobs:       jobs,
	}
}

func ciFoldRun(id int64, commit, name string, attempt int, status, conclusion string, created, started, updated time.Time, jobs ...ciJob) ciRun {
	return ciRun{
		ID: id, Name: name, Path: fmt.Sprintf(".github/workflows/%s.yml", name),
		Commit: commit, URL: ciRunURL("example/app", id),
		Status: status, Conclusion: conclusion, Attempt: attempt,
		CreatedAt: created, StartedAt: started, UpdatedAt: updated, Jobs: jobs,
	}
}

func ciFoldJob(name, status, conclusion string, completed time.Time) ciJob {
	return ciJob{Name: name, Status: status, Conclusion: conclusion, CompletedAt: completed}
}

type ciHarness struct {
	t       *testing.T
	m       *module
	id      ProjectID
	gh      *fakegithub.Server
	clock   *testclock.Clock
	opts    Options
	project string
}

func newCIHarness(t *testing.T, extra ...core.Module) *ciHarness {
	t.Helper()
	return newCIHarnessFor(t, "example/app", "main", extra...)
}

func newCIHarnessFor(t *testing.T, project, target string, extra ...core.Module) *ciHarness {
	t.Helper()
	ghPath, err := filepath.Abs(filepath.Join("testdata", "gh"))
	if err != nil {
		t.Fatalf("resolve testdata/gh: %v", err)
	}
	clk := testclock.New(ciTestStart)
	gh := fakegithub.New(t, clk.Now)
	gh.SetRepo(project, fakegithub.Repo{ID: 1})
	o := Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: gh.URL(), GH: ghPath}
	m := openModule(t, o, extra...)
	m.registerParts()
	id := addProject(t, m, Project{
		Name: project, Target: target, Baseline: "base", RegisteredAt: ciTestStart,
	}, "/clone")
	return &ciHarness{t: t, m: m, id: id, gh: gh, clock: clk, opts: o, project: project}
}

func ciPartOf(t *testing.T, m *module) part {
	t.Helper()
	for _, p := range m.parts {
		if p.name == "ci" {
			if p.source != SourceGitHub {
				t.Fatalf("ci part source = %q, want %q", p.source, SourceGitHub)
			}
			return p
		}
	}
	t.Fatal("ci part is not registered")
	return part{}
}

func (h *ciHarness) runWith(m *module) error {
	return runPart(h.t, m, h.id, ciPartOf(h.t, m))
}

func (h *ciHarness) run() error {
	return h.runWith(h.m)
}

func (h *ciHarness) mustRunWith(m *module) {
	h.t.Helper()
	if err := h.runWith(m); err != nil {
		h.t.Fatalf("run CI part: %v", err)
	}
}

func (h *ciHarness) mustRun() {
	h.t.Helper()
	h.mustRunWith(h.m)
}

func (h *ciHarness) restart() *module {
	h.t.Helper()
	m := newModule(h.opts, h.m.db)
	m.registerParts()
	h.m = m
	return m
}

func (h *ciHarness) setRun(run fakegithub.WorkflowRun) {
	h.gh.SetRun(h.project, run)
}

func (h *ciHarness) facts() Facts {
	h.t.Helper()
	facts, err := h.m.Facts(h.m.db, h.id)
	if err != nil {
		h.t.Fatalf("Facts: %v", err)
	}
	return facts
}

func (h *ciHarness) changeTarget(target string) {
	h.t.Helper()
	snapshotWrite(h.t, h.m, h.id, func(w *snapshotWriter) error {
		if err := w.tx.Exec(`UPDATE projects SET target = ? WHERE id = ?`, target, h.id).Error; err != nil {
			return err
		}
		return h.m.clearTarget(w.tx, h.id)
	})
}

func (h *ciHarness) advanceTo(at time.Time) {
	h.t.Helper()
	if at.After(h.clock.Now()) {
		h.clock.Advance(at.Sub(h.clock.Now()))
	}
}

func (h *ciHarness) seedHistoryPosition(keys map[string]string) {
	h.t.Helper()
	if err := h.m.gh.Authenticate(h.t.Context()); err != nil {
		h.t.Fatalf("authenticate fake GitHub: %v", err)
	}
	seedCIHistoryPosition(h.t, h.m.db, h.id, keys, ciPositionSeed{})
}

func newCIHistoryFlowHarness(t *testing.T, baseline time.Time, extra map[string]string) *ciHarness {
	t.Helper()
	h := newCIHarness(t)
	keys := map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(baseline.Add(-ciBaselineSpan)),
	}
	for key, value := range extra {
		keys[key] = value
	}
	h.seedHistoryPosition(keys)
	return h
}

func ciStoredRounds(t *testing.T, m *module, id ProjectID) []ciRound {
	t.Helper()
	var rounds []ciRound
	err := dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
		rows, loadErr := loadCIRows(tx, id)
		if loadErr != nil {
			return loadErr
		}
		var readErr error
		rounds, readErr = ciRoundsFromRows(rows)
		return readErr
	})
	if err != nil {
		t.Fatalf("read stored CI rounds: %v", err)
	}
	return rounds
}

type ciWantChange struct {
	kind string
	at   time.Time
	data any
}

func ciWant(kind string, at time.Time, data any) ciWantChange {
	return ciWantChange{kind: kind, at: at, data: data}
}

func ciDecodeChange(t *testing.T, change Change) any {
	t.Helper()
	switch change.Kind {
	case ChangeTargetCIFinished:
		var data TargetCIFinishedData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decode finished change: %v", err)
		}
		data.StartedAt = data.StartedAt.UTC()
		data.FinishedAt = data.FinishedAt.UTC()
		return data
	case ChangeTargetCIFailed:
		var data TargetCIFailedData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decode failed change: %v", err)
		}
		return data
	case ChangeTargetCIRecovered:
		var data TargetCIRecoveredData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			t.Fatalf("decode recovered change: %v", err)
		}
		return data
	default:
		t.Fatalf("unexpected change kind %q", change.Kind)
		return nil
	}
}

func (h *ciHarness) changes() []Change {
	h.t.Helper()
	changes, err := h.m.Changes(h.m.db, 0, 10000)
	if err != nil {
		h.t.Fatalf("Changes: %v", err)
	}
	return changes
}

func ciAssertChanges(t *testing.T, m *module, want []ciWantChange) {
	t.Helper()
	changes, err := m.Changes(m.db, 0, 10000)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(changes) != len(want) {
		t.Fatalf("changes = %d, want %d: %+v", len(changes), len(want), ciChangeKinds(changes))
	}
	for i, change := range changes {
		w := want[i]
		if change.Kind != w.kind {
			t.Errorf("change %d kind = %q, want %q", i, change.Kind, w.kind)
			continue
		}
		if !change.At.Equal(w.at) {
			t.Errorf("change %d (%s) At = %v, want %v", i, change.Kind, change.At, w.at)
		}
		got := ciDecodeChange(t, change)
		if !reflect.DeepEqual(got, w.data) {
			t.Errorf("change %d (%s) data = %#v, want %#v", i, change.Kind, got, w.data)
		}
	}
}

func ciChangeKinds(changes []Change) []string {
	out := make([]string, len(changes))
	for i, change := range changes {
		out[i] = fmt.Sprintf("%s@%s", change.Kind, change.At.Format(time.RFC3339))
	}
	return out
}

func ciRequireReadError(t *testing.T, err error) *readError {
	t.Helper()
	var readErr *readError
	if !errors.As(err, &readErr) || readErr == nil {
		t.Fatalf("error = %v, want *readError", err)
	}
	if readErr.What != ciReadName {
		t.Fatalf("readError.What = %q, want %q", readErr.What, ciReadName)
	}
	if !strings.HasPrefix(err.Error(), "cannot read target branch CI: ") {
		t.Fatalf("error text = %q, want prefix \"cannot read target branch CI: \"", err.Error())
	}
	return readErr
}

func ciWaitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// TestCIWalkthrough checks the CI rounds, changes and snapshot while one commit's checks start, fail and rerun.
func TestCIWalkthrough(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	commit := "c12"
	h.setRun(ciFakeRun(1, "test", "main", commit, "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 1)))
	h.setRun(ciFakeRun(2, "e2e", "main", commit, "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 2)))
	h.advanceTo(ciAt(3))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	facts := h.facts()
	if facts.CI == nil || facts.CI.Commit != commit || facts.CI.Attempt != 1 ||
		!facts.CI.StartedAt.Equal(ciAt(1)) || !facts.CI.FinishedAt.IsZero() {
		t.Errorf("step 2 Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("step 2 failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Result != "" || !rounds[0].FinishedAt.IsZero() {
		t.Errorf("step 2 stored rounds = %+v", rounds)
	}

	h.setRun(ciFakeRun(1, "test", "main", commit, "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 1)))
	h.setRun(ciFakeRun(2, "e2e", "main", commit, "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 2),
		ciFakeJob("e2e", "completed", "failure", ciAt(5))))
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: commit, Failed: []string{"e2e"}, URL: ciRunURL(h.project, 2),
		}),
	})
	facts = h.facts()
	if facts.CI == nil || facts.CI.Commit != commit || facts.CI.Attempt != 1 ||
		!facts.CI.StartedAt.Equal(ciAt(1)) || !facts.CI.FinishedAt.IsZero() ||
		!reflect.DeepEqual(facts.CI.Failed, []string{"e2e"}) || facts.CI.URL != ciRunURL(h.project, 2) {
		t.Errorf("step 3a Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || facts.CIFailure.Commit != commit || facts.CIFailure.Attempt != 1 ||
		!facts.CIFailure.FinishedAt.IsZero() || !reflect.DeepEqual(facts.CIFailure.Failed, []string{"e2e"}) ||
		!facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("step 3a failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}

	h.setRun(ciFakeRun(1, "test", "main", commit, "completed", "success", 1, ciAt(0), ciAt(1), ciAt(7), ciRunURL(h.project, 1),
		ciFakeJob("test", "completed", "success", ciAt(7))))
	h.advanceTo(ciAt(8))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: commit, Failed: []string{"e2e"}, URL: ciRunURL(h.project, 2),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(7), TargetCIFinishedData{
			Commit: commit, Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(7),
		}),
	})
	facts = h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(7)) || !reflect.DeepEqual(facts.CI.Failed, []string{"e2e"}) {
		t.Errorf("step 3b Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || !facts.CIFailure.FinishedAt.Equal(ciAt(7)) || !facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("step 3b failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}

	h.setRun(ciFakeRun(2, "e2e", "main", commit, "in_progress", "", 2, ciAt(0), ciAt(8), ciAt(9), ciRunURL(h.project, 2),
		ciFakeJob("e2e", "in_progress", "", time.Time{})))
	h.advanceTo(ciAt(9))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: commit, Failed: []string{"e2e"}, URL: ciRunURL(h.project, 2),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(7), TargetCIFinishedData{
			Commit: commit, Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(7),
		}),
	})
	facts = h.facts()
	if facts.CI == nil || facts.CI.Attempt != 2 || !facts.CI.StartedAt.Equal(ciAt(8)) || !facts.CI.FinishedAt.IsZero() ||
		len(facts.CI.Failed) != 0 {
		t.Errorf("step 4 in progress Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || facts.CIFailure.Attempt != 1 || !facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("step 4 in progress failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}

	h.setRun(ciFakeRun(2, "e2e", "main", commit, "completed", "success", 2, ciAt(0), ciAt(8), ciAt(10), ciRunURL(h.project, 2),
		ciFakeJob("e2e", "completed", "success", ciAt(10))))
	h.advanceTo(ciAt(10))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: commit, Failed: []string{"e2e"}, URL: ciRunURL(h.project, 2),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(7), TargetCIFinishedData{
			Commit: commit, Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(7),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: commit, Attempt: 2, StartedAt: ciAt(8), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: commit}),
	})
	facts = h.facts()
	if facts.CI == nil || facts.CI.Attempt != 2 || !facts.CI.FinishedAt.Equal(ciAt(10)) || len(facts.CI.Failed) != 0 {
		t.Errorf("step 4 done Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("step 4 done failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestCIFinishedOnceRestartNoneRerun checks finished changes once per attempt, across restart, for no result and after rerun.
func TestCIFinishedOnceRestartNoneRerun(t *testing.T) {
	t.Parallel()

	t.Run("finished once and after restart", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(5))))
		h.advanceTo(ciAt(5))
		h.mustRun()
		want := []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
		}
		ciAssertChanges(t, h.m, want)
		h.mustRun()
		ciAssertChanges(t, h.m, want)
		h.restart()
		h.mustRun()
		ciAssertChanges(t, h.m, want)
	})

	t.Run("no conclusion is not emitted", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "cancelled", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(5))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Result != "none" || !rounds[0].FinishedAt.Equal(ciAt(5)) {
			t.Errorf("cancel finished stored rounds = %+v", rounds)
		}
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
	})

	t.Run("rerun emits finished again", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(5))))
		h.advanceTo(ciAt(5))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 2, ciAt(0), ciAt(7), ciAt(8), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(8))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
		})
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(7), ciAt(10), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(10))))
		h.advanceTo(ciAt(10))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(10),
			}),
		})
	})
}

// TestCIFailureSequences checks new failures while failing, same-commit reruns and recovery then failure again.
func TestCIFailureSequences(t *testing.T) {
	t.Parallel()

	t.Run("new commit failure keeps start time", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(5))
		h.mustRun()
		h.setRun(ciFakeRun(20, "Lint", "main", "c2", "completed", "failure", 1, ciAt(6), ciAt(7), ciAt(8), ciRunURL(h.project, 20),
			ciFakeJob("lint", "completed", "failure", ciAt(8))))
		h.advanceTo(ciAt(8))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(8), TargetCIFinishedData{
				Commit: "c2", Attempt: 1, StartedAt: ciAt(7), FinishedAt: ciAt(8),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(8), TargetCIFailedData{
				Commit: "c2", Failed: []string{"lint"}, URL: ciRunURL(h.project, 20),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" ||
			!reflect.DeepEqual(facts.CIFailure.Failed, []string{"lint"}) ||
			!facts.CIFailingSince.Equal(ciAt(5)) {
			t.Errorf("failure after new commit = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("same commit rerun fails again", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(5))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 2, ciAt(0), ciAt(7), ciAt(8), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(8))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 2, ciAt(0), ciAt(7), ciAt(9), ciRunURL(h.project, 10),
			ciFakeJob("lint", "completed", "failure", ciAt(9))))
		h.advanceTo(ciAt(9))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(9), TargetCIFinishedData{
				Commit: "c1", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(9),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Attempt != 2 ||
			!reflect.DeepEqual(facts.CIFailure.Failed, []string{"lint"}) ||
			!facts.CIFailure.FinishedAt.Equal(ciAt(9)) || !facts.CIFailingSince.Equal(ciAt(5)) {
			t.Errorf("same commit rerun failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("recovery then same commit fails resets start", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(5))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(6), ciAt(7), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "success", ciAt(7))))
		h.advanceTo(ciAt(7))
		h.mustRun()
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 3, ciAt(0), ciAt(8), ciAt(9), ciRunURL(h.project, 10),
			ciFakeJob("e2e", "completed", "failure", ciAt(9))))
		h.advanceTo(ciAt(9))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(7), TargetCIFinishedData{
				Commit: "c1", Attempt: 2, StartedAt: ciAt(6), FinishedAt: ciAt(7),
			}),
			ciWant(ChangeTargetCIRecovered, ciAt(7), TargetCIRecoveredData{Commit: "c1"}),
			ciWant(ChangeTargetCIFinished, ciAt(9), TargetCIFinishedData{
				Commit: "c1", Attempt: 3, StartedAt: ciAt(8), FinishedAt: ciAt(9),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(9), TargetCIFailedData{
				Commit: "c1", Failed: []string{"e2e"}, URL: ciRunURL(h.project, 10),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Attempt != 3 ||
			!facts.CIFailure.FinishedAt.Equal(ciAt(9)) || !facts.CIFailingSince.Equal(ciAt(9)) {
			t.Errorf("recovered then failed = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("failure time and url are earliest ended failed run", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "Build", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 10),
			ciFakeJob("build", "completed", "failure", ciAt(6))))
		h.setRun(ciFakeRun(20, "Test", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(4), ciRunURL(h.project, 20),
			ciFakeJob("test", "completed", "failure", ciAt(4))))
		h.advanceTo(ciAt(7))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(4), TargetCIFailedData{
				Commit: "c1", Failed: []string{"test"}, URL: ciRunURL(h.project, 20),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(6), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(6),
			}),
		})
		facts := h.facts()
		if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(6)) || facts.CI.URL != ciRunURL(h.project, 20) {
			t.Errorf("Facts.CI = %+v", facts.CI)
		}
		if facts.CIFailure == nil || !facts.CIFailure.FinishedAt.Equal(ciAt(6)) ||
			facts.CIFailure.URL != ciRunURL(h.project, 20) || !facts.CIFailingSince.Equal(ciAt(4)) ||
			!reflect.DeepEqual(facts.CIFailure.Failed, []string{"build", "test"}) {
			t.Errorf("failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})
}

// TestCIOlderRoundIgnored checks that an older round concluding after a newer round was judged does not affect failure or recovery.
func TestCIOlderRoundIgnored(t *testing.T) {
	t.Parallel()

	baseline := ciAt(6)
	h := newCIHistoryFlowHarness(t, baseline, map[string]string{ciRecheckKey: ciRecheckPending})
	h.setRun(ciFakeRun(10, "Old", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "New", "main", "c2", "completed", "failure", 1, ciAt(2), ciAt(3), ciAt(5), ciRunURL(h.project, 20),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c2", Failed: []string{"New"}, URL: ciRunURL(h.project, 20),
		}),
	})

	h.setRun(ciFakeRun(20, "New", "main", "c2", "in_progress", "", 2, ciAt(2), ciAt(7), ciAt(8), ciRunURL(h.project, 20)))
	h.setRun(ciFakeRun(10, "Old", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(9), ciRunURL(h.project, 10),
		ciFakeJob("old", "completed", "failure", ciAt(9))))
	h.advanceTo(ciAt(9))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c2", Failed: []string{"New"}, URL: ciRunURL(h.project, 20),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(9), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(9),
		}),
	})
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" ||
		!facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("after older round concluded failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}

	h.setRun(ciFakeRun(20, "New", "main", "c2", "completed", "success", 2, ciAt(2), ciAt(7), ciAt(10), ciRunURL(h.project, 20),
		ciFakeJob("unit", "completed", "success", ciAt(10))))
	h.advanceTo(ciAt(10))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c2", Failed: []string{"New"}, URL: ciRunURL(h.project, 20),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(9), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(9),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c2", Attempt: 2, StartedAt: ciAt(7), FinishedAt: ciAt(10),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c2"}),
	})
	facts = h.facts()
	if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
		t.Errorf("after newer round recovered failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestCIFirstObservationAndTargetChange checks that first observations and target changes report current failure without finished changes.
func TestCIFirstObservationAndTargetChange(t *testing.T) {
	t.Parallel()

	t.Run("first observation skips finished and reports failure", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(3))))
		h.setRun(ciFakeRun(20, "CI", "main", "c2", "completed", "failure", 1, ciAt(2), ciAt(3), ciAt(5), ciRunURL(h.project, 20),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(10))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c2", Failed: []string{"CI"}, URL: ciRunURL(h.project, 20),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" ||
			!facts.CIFailingSince.Equal(ciAt(5)) {
			t.Errorf("first observation failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c2", Failed: []string{"CI"}, URL: ciRunURL(h.project, 20),
			}),
		})
	})

	t.Run("target change restarts first observation", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(2))))
		h.advanceTo(ciAt(10))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(2), TargetCIFailedData{
				Commit: "c1", Failed: []string{"CI"}, URL: ciRunURL(h.project, 10),
			}),
		})

		h.changeTarget("release")
		h.setRun(ciFakeRun(30, "CI", "release", "c3", "completed", "success", 1, ciAt(4), ciAt(5), ciAt(6), ciRunURL(h.project, 30),
			ciFakeJob("test", "completed", "success", ciAt(6))))
		h.setRun(ciFakeRun(40, "deploy", "release", "c4", "completed", "failure", 1, ciAt(6), ciAt(7), ciAt(8), ciRunURL(h.project, 40),
			ciFakeJob("deploy", "completed", "failure", ciAt(8))))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFailed, ciAt(2), TargetCIFailedData{
				Commit: "c1", Failed: []string{"CI"}, URL: ciRunURL(h.project, 10),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(8), TargetCIFailedData{
				Commit: "c4", Failed: []string{"deploy"}, URL: ciRunURL(h.project, 40),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c4" ||
			!facts.CIFailingSince.Equal(ciAt(8)) {
			t.Errorf("after target change failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 2 || rounds[0].Commit != "c3" || rounds[1].Commit != "c4" {
			t.Errorf("after target change stored rounds = %+v", rounds)
		}
	})
}

// TestCIOutageBetweenObservations checks failure and recovery changes across downtime.
func TestCIOutageBetweenObservations(t *testing.T) {
	t.Parallel()

	t.Run("failure and recovery during downtime", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)

		h.gh.SetRunAttempt(h.project, 10, 1,
			ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10)),
			ciFakeJob("unit", "completed", "failure", ciAt(5)))
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(8), ciAt(10), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(10))))
		h.restart()
		h.advanceTo(ciAt(10))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 2, StartedAt: ciAt(8), FinishedAt: ciAt(10),
			}),
			ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c1"}),
		})
		facts := h.facts()
		if facts.CI == nil || facts.CI.Attempt != 2 || !facts.CI.FinishedAt.Equal(ciAt(10)) {
			t.Errorf("Facts.CI after downtime = %+v", facts.CI)
		}
		if facts.CIFailure != nil || !facts.CIFailingSince.IsZero() {
			t.Errorf("after downtime failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})

	t.Run("failure on restart is reported once", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c0", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(2))))
		h.advanceTo(ciAt(3))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		h.setRun(ciFakeRun(20, "CI", "main", "c1", "completed", "failure", 1, ciAt(4), ciAt(5), ciAt(8), ciRunURL(h.project, 20),
			ciFakeJob("unit", "completed", "failure", ciAt(8))))
		h.restart()
		h.advanceTo(ciAt(9))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(8), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(5), FinishedAt: ciAt(8),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(8), TargetCIFailedData{
				Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 20),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" ||
			!facts.CIFailingSince.Equal(ciAt(8)) {
			t.Errorf("on restart failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
		}
	})
}

// TestCIWaitingDeploymentApproval checks a failed check beside a workflow waiting for deployment approval and its later outcome.
func TestCIWaitingDeploymentApproval(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "unit", "main", "c12", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "deploy", "main", "c12", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.advanceTo(ciAt(3))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.setRun(ciFakeRun(10, "unit", "main", "c12", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	h.advanceTo(ciAt(5))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c12", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c12", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})
	facts := h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(5)) || facts.CI.Attempt != 1 {
		t.Errorf("waiting approval Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || !facts.CIFailure.FinishedAt.Equal(ciAt(5)) ||
		!reflect.DeepEqual(facts.CIFailure.Failed, []string{"unit"}) ||
		!facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("waiting approval failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c12", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c12", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})
	waitingJobs := 0
	for _, request := range h.gh.Requests() {
		if request.Path == "/repos/example/app/actions/runs/20/attempts/1/jobs" {
			waitingJobs++
		}
	}
	if waitingJobs < 2 {
		t.Errorf("waiting run job reads = %d, want at least 2", waitingJobs)
	}

	h.setRun(ciFakeRun(20, "deploy", "main", "c12", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(8), ciRunURL(h.project, 20),
		ciFakeJob("approve", "completed", "failure", ciAt(8))))
	h.advanceTo(ciAt(8))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c12", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c12", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})
	facts = h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(5)) ||
		!reflect.DeepEqual(facts.CI.Failed, []string{"approve", "unit"}) {
		t.Errorf("after approval Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || !facts.CIFailure.FinishedAt.Equal(ciAt(8)) ||
		!reflect.DeepEqual(facts.CIFailure.Failed, []string{"approve", "unit"}) ||
		!facts.CIFailingSince.Equal(ciAt(5)) {
		t.Errorf("after approval failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestCIDeploymentFailsAfterPassedRound checks that a deployment failure after a passed round updates failure without a new finished change or end time.
func TestCIDeploymentFailsAfterPassedRound(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(20, "deploy", "main", "c12", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("build", "completed", "success", ciAt(4)),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.advanceTo(ciAt(4))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	h.advanceTo(ciAt(5))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
			Commit: "c12", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
		}),
	})
	facts := h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(4)) || facts.CIFailure != nil {
		t.Errorf("passed waiting round = %+v failure %+v", facts.CI, facts.CIFailure)
	}

	h.setRun(ciFakeRun(20, "deploy", "main", "c12", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 20),
		ciFakeJob("build", "completed", "success", ciAt(4)),
		ciFakeJob("approve", "completed", "failure", ciAt(6))))
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
			Commit: "c12", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(6), TargetCIFailedData{
			Commit: "c12", Failed: []string{"approve"}, URL: ciRunURL(h.project, 20),
		}),
	})
	facts = h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(4)) ||
		!reflect.DeepEqual(facts.CI.Failed, []string{"approve"}) {
		t.Errorf("deployment failure Facts.CI = %+v", facts.CI)
	}
	if facts.CIFailure == nil || !facts.CIFailingSince.Equal(ciAt(6)) ||
		!reflect.DeepEqual(facts.CIFailure.Failed, []string{"approve"}) {
		t.Errorf("deployment failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestCITargetChangedDuringRead checks that changing the target during a read leaves the database untouched and returns an error.
func TestCITargetChangedDuringRead(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	p := ciPartOf(t, h.m)
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	in, err := h.m.loadRound(t.Context(), h.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	applyFn, err := p.read(t.Context(), in)
	if err != nil {
		t.Fatalf("ci read: %v", err)
	}

	h.changeTarget("release")
	before := dbtest.Dump(t, h.m.db)
	err = h.m.commitPart(t.Context(), h.id, applyFn, nil)
	wantErr := "cannot read target branch CI: target branch changed from \"main\" to \"release\" while reading"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("commitPart after target change error = %v, want %q", err, wantErr)
	}
	if after := dbtest.Dump(t, h.m.db); after != before {
		t.Errorf("target change apply changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if changes := h.changes(); len(changes) != 0 {
		t.Errorf("changes after target change apply = %+v", ciChangeKinds(changes))
	}
	facts := h.facts()
	if facts.CI != nil || facts.CIFailure != nil {
		t.Errorf("facts after target change apply = CI %+v failure %+v", facts.CI, facts.CIFailure)
	}
}

// TestCIFaults checks that GitHub failures write nothing and that recovery completes the observation.
func TestCIFaults(t *testing.T) {
	t.Parallel()

	t.Run("auth", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		ciPrepareFaultScenario(t, h)
		h.gh.Fail(fakegithub.Fault{Kind: "auth"})
		ciAssertFaultNoWrite(t, h)
		h.gh.Fail(fakegithub.Fault{})
		h.clock.Advance(10 * time.Minute)
		h.mustRun()
		ciAssertFaultRecovered(t, h)
	})

	t.Run("rate limit", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		ciPrepareFaultScenario(t, h)
		h.gh.Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: time.Minute})
		ciAssertFaultNoWrite(t, h)
		h.gh.Fail(fakegithub.Fault{})
		h.clock.Advance(time.Minute + time.Second)
		h.mustRun()
		ciAssertFaultRecovered(t, h)
	})

	t.Run("server error", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		ciPrepareFaultScenario(t, h)
		h.gh.Fail(fakegithub.Fault{Kind: "server-error"})
		ciAssertFaultNoWrite(t, h)
		h.gh.Fail(fakegithub.Fault{})
		h.mustRun()
		ciAssertFaultRecovered(t, h)
	})

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		ciPrepareFaultScenario(t, h)
		h.gh.Fail(fakegithub.Fault{Kind: "timeout", Times: 1})
		before := dbtest.Dump(t, h.m.db)
		beforeRequests := len(h.gh.Requests())
		result := make(chan error, 1)
		go func() {
			result <- h.run()
		}()
		ciWaitFor(t, "CI GitHub request", func() bool {
			return len(h.gh.Requests()) > beforeRequests
		})
		h.clock.Advance(20 * time.Second)
		select {
		case err := <-result:
			ciRequireReadError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("CI part did not return after request timeout")
		}
		if after := dbtest.Dump(t, h.m.db); after != before {
			t.Errorf("timeout changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
		if changes := h.changes(); len(changes) != 0 {
			t.Errorf("timeout produced changes %+v", ciChangeKinds(changes))
		}
		h.gh.Fail(fakegithub.Fault{})
		h.mustRun()
		ciAssertFaultRecovered(t, h)
	})

	t.Run("job read failure", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		ciPrepareFaultScenario(t, h)
		h.gh.Fail(fakegithub.Fault{
			Kind: "server-error",
			Path: "/repos/example/app/actions/runs/10/attempts/1/jobs",
		})
		ciAssertFaultNoWrite(t, h)
		h.gh.Fail(fakegithub.Fault{})
		h.mustRun()
		ciAssertFaultRecovered(t, h)
	})
}

func ciPrepareFaultScenario(t *testing.T, h *ciHarness) {
	t.Helper()
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.mustRun()
	if changes := h.changes(); len(changes) != 0 {
		t.Fatalf("initial observation changes = %+v, want none", ciChangeKinds(changes))
	}
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "failure", ciAt(6))))
}

func ciAssertFaultNoWrite(t *testing.T, h *ciHarness) {
	t.Helper()
	before := dbtest.Dump(t, h.m.db)
	err := h.run()
	ciRequireReadError(t, err)
	if after := dbtest.Dump(t, h.m.db); after != before {
		t.Errorf("fault changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if changes := h.changes(); len(changes) != 0 {
		t.Errorf("fault produced changes %+v", ciChangeKinds(changes))
	}
}

func ciAssertFaultRecovered(t *testing.T, h *ciHarness) {
	t.Helper()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(6), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(6),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(6), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})
	facts := h.facts()
	if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" ||
		!reflect.DeepEqual(facts.CIFailure.Failed, []string{"unit"}) ||
		!facts.CIFailingSince.Equal(ciAt(6)) {
		t.Errorf("recovered failure = %+v since %v", facts.CIFailure, facts.CIFailingSince)
	}
}

// TestCINoChangeSecondRound checks that unchanged observations issue only conditional requests and reuse cached jobs.
func TestCINoChangeSecondRound(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, map[string]string{ciSinceKey: timeText(ciAt(0))})
	h.setRun(ciFakeRun(10, "unit", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.advanceTo(ciAt(5))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})

	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})

	beforeRequests := len(h.gh.Requests())
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"unit"}, URL: ciRunURL(h.project, 10),
		}),
	})
	requests := h.gh.Requests()[beforeRequests:]
	if len(requests) == 0 {
		t.Fatal("second round sent no requests")
	}
	waitingReads := 0
	for _, request := range requests {
		if request.Status != 304 {
			t.Errorf("second round request %s?%s status = %d, want 304", request.Path, request.Query, request.Status)
		}
		if request.Path == "/repos/example/app/actions/runs/10/attempts/1/jobs" {
			t.Errorf("completed failed run jobs were reread: %+v", request)
		}
		if request.Path == "/repos/example/app/actions/runs/20/attempts/1/jobs" {
			waitingReads++
		}
	}
	if waitingReads == 0 {
		t.Error("waiting run jobs were not reread")
	}
}

// TestCIJobPagination checks that all job pages of a failed run are read using the next page link.
func TestCIJobPagination(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	jobs := make([]fakegithub.Job, 0, 101)
	for i := 1; i <= 100; i++ {
		jobs = append(jobs, ciFakeJob(fmt.Sprintf("job-%03d", i), "completed", "success", ciAt(5)))
	}
	jobs = append(jobs, ciFakeJob("job-101", "completed", "failure", ciAt(5)))
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10), jobs...))
	h.advanceTo(ciAt(5))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"job-101"}, URL: ciRunURL(h.project, 10),
		}),
	})
	jobRequests := 0
	for _, request := range h.gh.Requests() {
		if request.Path == "/repos/example/app/actions/runs/10/attempts/1/jobs" {
			jobRequests++
		}
	}
	if jobRequests != 2 {
		t.Errorf("jobs requests = %d, want 2", jobRequests)
	}
}

// TestCIFailEachWrite checks that every write of a CI change rolls back together and a retry records one copy.
func TestCIFailEachWrite(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	h := newCIHarness(t, snapshotFaultModule(fault))
	ciPrepareFaultScenario(t, h)
	p := ciPartOf(t, h.m)
	dbtest.FailEachWrite(t, h.m.db, fault, func() error {
		return runPart(t, h.m, h.id, p)
	})
	ciAssertFaultRecovered(t, h)
	in, err := h.m.loadRound(t.Context(), h.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	position := in.Positions.Get(ciJudgedPositionKey)
	order, err := decodeCIJudged(position)
	if err != nil {
		t.Fatalf("decode judged position %q: %v", position, err)
	}
	if order.Commit != "c1" || order.Run != 10 || !order.CreatedAt.Equal(ciAt(0)) {
		t.Errorf("judged position = %+v, want c1 run 10 created %v", order, ciAt(0))
	}
}

// TestCIModuleNewRegistersPart checks that Module.New registers the github ci part.
func TestCIModuleNewRegistersPart(t *testing.T) {
	t.Parallel()

	clk := testclock.New(ciTestStart)
	gh := fakegithub.New(t, clk.Now)
	o := Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: gh.URL()}
	handle := dbtest.Open(t, Module(o))
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-external-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-external-db")
	reg.Register(Module(o))

	var got Service
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{ModuleName},
		Action: func(_ context.Context, r *core.Registry) error {
			var resolveErr error
			got, resolveErr = core.Resolve[Service](r)
			return resolveErr
		},
	})
	if err != nil {
		t.Fatalf("drive registry: %v", err)
	}
	m, ok := got.(*module)
	if !ok {
		t.Fatalf("resolved service = %T, want *module", got)
	}
	found := false
	for _, p := range m.parts {
		if p.name == "ci" {
			found = true
			if p.source != SourceGitHub {
				t.Errorf("ci part source = %q, want %q", p.source, SourceGitHub)
			}
		}
	}
	if !found {
		t.Errorf("Module.New parts = %+v, want a github ci part", m.parts)
	}
}

// TestCIRunAndSameCreatedAtOrder checks stored rounds keep the smallest participating run ID and order equal creation times by it rather than commit ID.
func TestCIRunAndSameCreatedAtOrder(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	oldCommit := "commit-z"
	newCommit := "commit-a"
	h.setRun(ciFakeRun(100, "test", "main", oldCommit, "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 100),
		ciFakeJob("unit", "completed", "failure", ciAt(2))))
	h.setRun(ciFakeRun(300, "test", "main", newCommit, "completed", "success", 1, ciAt(0), ciAt(3), ciAt(4), ciRunURL(h.project, 300)))
	h.setRun(ciFakeRun(250, "lint", "main", newCommit, "completed", "success", 1, ciAt(0), ciAt(2), ciAt(5), ciRunURL(h.project, 250)))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 2 ||
		rounds[0].Commit != oldCommit || rounds[0].Run != 100 ||
		rounds[1].Commit != newCommit || rounds[1].Run != 250 {
		t.Fatalf("stored rounds = %+v, want commit-z run 100 then commit-a run 250", rounds)
	}
	facts := h.facts()
	if facts.CI == nil || facts.CI.Commit != newCommit {
		t.Errorf("Facts.CI = %+v, want commit %s", facts.CI, newCommit)
	}
	if facts.CIFailure != nil {
		t.Errorf("first observation failure = %+v, want none", facts.CIFailure)
	}
}

// TestCIRoundDisappearsDeletesUnfinished checks that unfinished stored rows disappear from later observations while finished rows stay.
func TestCIRoundDisappearsDeletesUnfinished(t *testing.T) {
	t.Parallel()

	t.Run("queued run becomes waiting only", func(t *testing.T) {
		t.Parallel()
		h := newCIHistoryFlowHarness(t, ciAt(0), nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "queued", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		if facts := h.facts(); facts.CI == nil || facts.CI.Commit != "c1" || !facts.CI.FinishedAt.IsZero() {
			t.Fatalf("queued Facts.CI = %+v, want unfinished c1", facts.CI)
		}
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10),
			ciFakeJob("approve", "waiting", "", time.Time{})))
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		if facts := h.facts(); facts.CI != nil {
			t.Errorf("waiting only Facts.CI = %+v, want nil", facts.CI)
		}
		if rounds := ciStoredRounds(t, h.m, h.id); len(rounds) != 0 {
			t.Errorf("stored rounds = %+v, want none", rounds)
		}
	})

	t.Run("previous finished commit remains", func(t *testing.T) {
		t.Parallel()
		h := newCIHistoryFlowHarness(t, ciAt(10), nil)
		h.setRun(ciFakeRun(10, "test", "main", "c0", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "queued", "", 1, ciAt(4), ciAt(5), ciAt(6), ciRunURL(h.project, 20)))
		h.advanceTo(ciAt(10))
		h.mustRun()
		if facts := h.facts(); facts.CI == nil || facts.CI.Commit != "c1" {
			t.Fatalf("queued Facts.CI = %+v, want c1", facts.CI)
		}
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(4), ciAt(5), ciAt(7), ciRunURL(h.project, 20),
			ciFakeJob("approve", "waiting", "", time.Time{})))
		h.advanceTo(ciAt(11))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		if facts := h.facts(); facts.CI == nil || facts.CI.Commit != "c0" || !facts.CI.FinishedAt.Equal(ciAt(3)) {
			t.Errorf("after disappearance Facts.CI = %+v, want finished c0", facts.CI)
		}
	})

	t.Run("unfinished run missing from complete list", func(t *testing.T) {
		t.Parallel()
		h := newCIHistoryFlowHarness(t, ciAt(0), nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "queued", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(3))
		h.mustRun()
		run := ciFakeRun(10, "CI", "main", "c1", "queued", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10))
		run.Event = "schedule"
		h.setRun(run)
		h.advanceTo(ciAt(4))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		if facts := h.facts(); facts.CI != nil {
			t.Errorf("tracked unfinished run out of page Facts.CI = %+v, want nil", facts.CI)
		}
		if rounds := ciStoredRounds(t, h.m, h.id); len(rounds) != 0 {
			t.Errorf("stored rounds = %+v, want none for unfinished run out of page", rounds)
		}
	})

	t.Run("finished row leaving window is kept", func(t *testing.T) {
		t.Parallel()
		h := newCIHistoryFlowHarness(t, ciAt(4), nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c0", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		h.advanceTo(ciAt(4))
		h.mustRun()
		for i := 2; i <= 101; i++ {
			h.setRun(ciFakeRun(int64(i), "CI", "main", fmt.Sprintf("c%03d", i-1), "queued", "", 1,
				ciAt(i+3), ciAt(i+4), ciAt(i+5), ciRunURL(h.project, int64(i))))
		}
		h.advanceTo(ciAt(105))
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		found := false
		for _, round := range ciStoredRounds(t, h.m, h.id) {
			if round.Commit == "c0" && round.Result == "passed" {
				found = true
			}
		}
		if !found {
			t.Errorf("stored rounds = %+v, want finished c0 kept outside window", ciStoredRounds(t, h.m, h.id))
		}
	})
}

// TestCIHigherAttemptLeavesRoundNotAnnouncedAgain checks that a finished attempt is not announced twice when a higher attempt becomes waiting only or is removed.
func TestCIHigherAttemptLeavesRoundNotAnnouncedAgain(t *testing.T) {
	t.Parallel()

	t.Run("rerun waiting only keeps failure", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "test", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20)))
		h.mustRun()
		h.setRun(ciFakeRun(10, "test", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(4), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(4))))
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 20),
			ciFakeJob("deploy", "completed", "failure", ciAt(6))))
		h.mustRun()
		want := []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(6), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(6),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(6), TargetCIFailedData{
				Commit: "c1", Failed: []string{"deploy"}, URL: ciRunURL(h.project, 20),
			}),
		}
		ciAssertChanges(t, h.m, want)

		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "queued", "", 2, ciAt(0), ciAt(7), ciAt(8), ciRunURL(h.project, 20)))
		h.mustRun()
		ciAssertChanges(t, h.m, want)

		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 2, ciAt(0), ciAt(7), ciAt(9), ciRunURL(h.project, 20),
			ciFakeJob("approve", "waiting", "", time.Time{})))
		h.mustRun()
		ciAssertChanges(t, h.m, want)
		for _, change := range h.changes() {
			if change.Kind == ChangeTargetCIRecovered {
				t.Errorf("recovered while rerun waits for approval at %v", change.At)
			}
		}
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c1" || facts.CIFailure.Attempt != 1 {
			t.Errorf("CIFailure after waiting rerun = %+v, want failed c1 attempt 1", facts.CIFailure)
		}
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Attempt != 2 || rounds[0].Result != "none" || rounds[0].Announced != 1 {
			t.Errorf("stored rounds after waiting rerun = %+v, want attempt 2 none announced 1", rounds)
		}
	})

	t.Run("deleted higher attempt keeps finished once", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "test", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20)))
		h.mustRun()
		h.setRun(ciFakeRun(10, "test", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(4), ciRunURL(h.project, 10),
			ciFakeJob("test", "completed", "success", ciAt(4))))
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 20),
			ciFakeJob("deploy", "completed", "failure", ciAt(6))))
		h.mustRun()
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "queued", "", 2, ciAt(0), ciAt(7), ciAt(8), ciRunURL(h.project, 20)))
		h.mustRun()
		h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(7), ciAt(90), ciRunURL(h.project, 20),
			ciFakeJob("deploy", "completed", "success", ciAt(90))))
		h.mustRun()
		before := h.changes()
		if len(before) != 4 {
			t.Fatalf("changes before delete = %v, want 4", ciChangeKinds(before))
		}
		removed := ciFakeRun(20, "deploy", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(7), ciAt(90), ciRunURL(h.project, 20),
			ciFakeJob("deploy", "completed", "success", ciAt(90)))
		removed.Event = "schedule"
		h.setRun(removed)
		h.mustRun()
		after := h.changes()
		if !reflect.DeepEqual(ciChangeKinds(before), ciChangeKinds(after)) {
			t.Errorf("changes after delete = %v, want %v", ciChangeKinds(after), ciChangeKinds(before))
		}
		finishedAttempts := make(map[int]int)
		for _, change := range after {
			if change.Kind == ChangeTargetCIFinished {
				data := ciDecodeChange(t, change).(TargetCIFinishedData)
				finishedAttempts[data.Attempt]++
			}
		}
		if finishedAttempts[1] != 1 {
			t.Errorf("finished attempt 1 count = %d, want 1", finishedAttempts[1])
		}
		if finishedAttempts[2] != 1 {
			t.Errorf("finished attempt 2 count = %d, want 1", finishedAttempts[2])
		}
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Attempt != 1 || rounds[0].Announced != 2 {
			t.Errorf("stored rounds after delete = %+v, want attempt 1 announced 2", rounds)
		}
	})
}

// TestCINoneResultAndBackAnnouncesOnce checks that an attempt announced before its result became none is not announced again when it fails later.
func TestCINoneResultAndBackAnnouncesOnce(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(10, "test", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "deploy-a", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.setRun(ciFakeRun(30, "deploy-b", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 30),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.setRun(ciFakeRun(10, "test", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(60), ciRunURL(h.project, 10),
		ciFakeJob("test", "completed", "success", ciAt(60))))
	h.mustRun()
	want := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(60), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(60),
		}),
	}
	ciAssertChanges(t, h.m, want)

	h.setRun(ciFakeRun(20, "deploy-a", "main", "c1", "completed", "cancelled", 1, ciAt(0), ciAt(1), ciAt(70), ciRunURL(h.project, 20)))
	h.mustRun()
	ciAssertChanges(t, h.m, want)

	h.setRun(ciFakeRun(30, "deploy-b", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(900), ciRunURL(h.project, 30),
		ciFakeJob("approve", "completed", "failure", ciAt(900))))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(60), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(60),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(900), TargetCIFailedData{
			Commit: "c1", Failed: []string{"approve"}, URL: ciRunURL(h.project, 30),
		}),
	})
}

// TestCINoneRoundLaterConclusionUsesCurrentTimes checks that a round without conclusion takes its end time when a later observation gives it a conclusion.
func TestCINoneRoundLaterConclusionUsesCurrentTimes(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(10, "test", "main", "c1", "completed", "skipped", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("test", "waiting", "", time.Time{})))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Result != "none" || rounds[0].Announced != 0 {
		t.Fatalf("stored rounds after none = %+v, want none with announced 0", rounds)
	}

	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(700), ciRunURL(h.project, 20),
		ciFakeJob("test", "completed", "success", ciAt(700))))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(700), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(700),
		}),
	})
	facts := h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(700)) ||
		!facts.CI.StartedAt.Equal(ciAt(1)) || facts.CI.Attempt != 1 {
		t.Errorf("Facts.CI after conclusion = %+v, want attempt 1 1 to 700", facts.CI)
	}
}

// TestCIRunsQueryFiltersAndWindow checks the push event filter, the 100-run page size and the truncated-window rule in one request.
func TestCIRunsQueryFiltersAndWindow(t *testing.T) {
	t.Parallel()

	t.Run("non push runs are ignored", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		events := []string{"schedule", "workflow_dispatch", "pull_request", "merge_group"}
		for i, event := range events {
			run := ciFakeRun(int64(20+i), "Other", "main", fmt.Sprintf("c%d", i+2), "completed", "failure", 1,
				ciAt(4+i), ciAt(5+i), ciAt(6+i), ciRunURL(h.project, int64(20+i)),
				ciFakeJob("unit", "completed", "failure", ciAt(6+i)))
			run.Event = event
			h.setRun(run)
		}
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Commit != "c1" || rounds[0].Result != "passed" {
			t.Errorf("stored rounds = %+v, want only passed c1", rounds)
		}
		for _, request := range h.gh.Requests() {
			if strings.HasSuffix(request.Path, "/actions/runs") {
				if !strings.Contains(request.Query, "event=push") {
					t.Errorf("run list query = %q, want event=push", request.Query)
				}
			}
		}
	})

	t.Run("101 push runs drop oldest visible commit", func(t *testing.T) {
		t.Parallel()
		h := newCIHarness(t)
		h.setRun(ciFakeRun(1, "CI", "main", "c-old", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 1),
			ciFakeJob("unit", "completed", "failure", ciAt(2))))
		h.setRun(ciFakeRun(2, "CI", "main", "c-old", "completed", "success", 1, ciAt(1), ciAt(2), ciAt(3), ciRunURL(h.project, 2)))
		for i := 3; i <= 101; i++ {
			h.setRun(ciFakeRun(int64(i), "CI", "main", fmt.Sprintf("c%03d", i-1), "completed", "success", 1,
				ciAt(i), ciAt(i+1), ciAt(i+2), ciRunURL(h.project, int64(i))))
		}
		h.mustRun()
		ciAssertChanges(t, h.m, nil)
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 99 {
			t.Errorf("stored rounds = %d, want 99", len(rounds))
		}
		for _, round := range rounds {
			if round.Commit == "c-old" {
				t.Errorf("stored round = %+v, oldest visible commit should be dropped", round)
			}
		}
		if facts := h.facts(); facts.CI == nil || facts.CI.Commit != "c100" {
			t.Errorf("Facts.CI = %+v, want c100", facts.CI)
		}
		runRequests := 0
		for _, request := range h.gh.Requests() {
			if strings.HasSuffix(request.Path, "/actions/runs") {
				runRequests++
				query, err := url.ParseQuery(request.Query)
				if err != nil {
					t.Fatalf("parse request query: %v", err)
				}
				if query.Get("per_page") != "100" || query.Get("event") != "push" || query.Get("branch") != "main" {
					t.Errorf("run list query = %v, want branch main event push per_page 100", query)
				}
			}
		}
		if runRequests != 1 {
			t.Errorf("run list requests = %d, want 1", runRequests)
		}
	})
}

// TestCIApprovedDeploymentStillRunning checks that approving a deployment keeps a finished round finished and unchanged until it ends again.
func TestCIApprovedDeploymentStillRunning(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(3))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("build", "completed", "success", ciAt(4)),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.advanceTo(ciAt(5))
	h.mustRun()
	want := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(4), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(4),
		}),
	}
	ciAssertChanges(t, h.m, want)

	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, want)
	facts := h.facts()
	if facts.CI == nil || facts.CI.Attempt != 1 || !facts.CI.StartedAt.Equal(ciAt(1)) ||
		!facts.CI.FinishedAt.Equal(ciAt(4)) || len(facts.CI.Failed) != 0 || facts.CI.URL != ciRunURL(h.project, 20) {
		t.Errorf("middle Facts.CI = %+v, want unchanged passed round", facts.CI)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Result != "passed" || !rounds[0].StartedAt.Equal(ciAt(1)) ||
		!rounds[0].FinishedAt.Equal(ciAt(4)) || rounds[0].Announced != 1 {
		t.Errorf("middle stored rounds = %+v, want unchanged passed round", rounds)
	}

	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(10), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(10))
	h.mustRun()
	ciAssertChanges(t, h.m, want)
	facts = h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(4)) {
		t.Errorf("final Facts.CI = %+v, want finished at 4", facts.CI)
	}
}

// TestCIApprovedWaitingFailureKeepsURL checks that an approved waiting run failing a job keeps the failed run URL while it runs.
func TestCIApprovedWaitingFailureKeepsURL(t *testing.T) {
	t.Parallel()

	baseline := ciAt(5)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "unit", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(4), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "success", ciAt(4))))
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(1), ciAt(2), ciAt(3), ciRunURL(h.project, 20),
		ciFakeJob("test", "completed", "failure", ciAt(5)),
		ciFakeJob("docs", "waiting", "", time.Time{})))
	h.advanceTo(ciAt(5))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.advanceTo(ciAt(6))
	h.mustRun()
	want := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
			Commit: "c1", Failed: []string{"test"}, URL: ciRunURL(h.project, 20),
		}),
	}
	ciAssertChanges(t, h.m, want)

	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "in_progress", "", 1, ciAt(1), ciAt(2), ciAt(6), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(7))
	h.mustRun()
	ciAssertChanges(t, h.m, want)
	facts := h.facts()
	if facts.CI == nil || facts.CI.URL != ciRunURL(h.project, 20) || !reflect.DeepEqual(facts.CI.Failed, []string{"test"}) {
		t.Errorf("Facts.CI after approval = %+v, want URL run 20 and failed test", facts.CI)
	}
	if facts.CIFailure == nil || facts.CIFailure.URL != ciRunURL(h.project, 20) ||
		!reflect.DeepEqual(facts.CIFailure.Failed, []string{"test"}) {
		t.Errorf("CIFailure after approval = %+v, want URL run 20 and failed test", facts.CIFailure)
	}
}

// TestCIFailedNameFallback checks that failed runs without workflow names still give readable failed names through the read path.
func TestCIFailedNameFallback(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(10, "", "main", "c1", "completed", "startup_failure", 1, ciAt(0), ciAt(1), ciAt(4), ciRunURL(h.project, 10)))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(4), TargetCIFailedData{
			Commit: "c1", Failed: []string{"run 10"}, URL: ciRunURL(h.project, 10),
		}),
	})
	if payload := ciRunOf(ciRunPayload{Path: ".github/workflows/deploy.yml"}); payload.Path != ".github/workflows/deploy.yml" {
		t.Errorf("ciRunOf path = %q, want workflow path", payload.Path)
	}
}

// TestCISameObservationFinishedOrder checks that several rounds finishing in one observation announce finished changes oldest first before failure or recovery.
func TestCISameObservationFinishedOrder(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "CI", "main", "c2", "in_progress", "", 1, ciAt(2), ciAt(3), ciAt(4), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(4))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
		ciFakeJob("test", "completed", "success", ciAt(5))))
	h.setRun(ciFakeRun(20, "CI", "main", "c2", "completed", "failure", 1, ciAt(2), ciAt(3), ciAt(8), ciRunURL(h.project, 20),
		ciFakeJob("unit", "completed", "failure", ciAt(8))))
	h.advanceTo(ciAt(9))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(8), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(8),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(8), TargetCIFailedData{
			Commit: "c2", Failed: []string{"unit"}, URL: ciRunURL(h.project, 20),
		}),
	})
}

// TestCITimedOutRunFails checks that a completed timed_out run makes the round fail and names the timed_out job.
func TestCITimedOutRunFails(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "timed_out", 1, ciAt(0), ciAt(1), ciAt(6), ciRunURL(h.project, 10),
		ciFakeJob("acceptance", "completed", "timed_out", ciAt(6))))
	h.advanceTo(ciAt(6))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(6), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(6),
		}),
		ciWant(ChangeTargetCIFailed, ciAt(6), TargetCIFailedData{
			Commit: "c1", Failed: []string{"acceptance"}, URL: ciRunURL(h.project, 10),
		}),
	})
}

// TestCIJudgedPositionReadInWriteTransaction checks that the judged round comes from the write transaction rather than the read.
func TestCIJudgedPositionReadInWriteTransaction(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(5), ciRunURL(h.project, 10),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	h.setRun(ciFakeRun(20, "CI", "main", "c2", "completed", "success", 1, ciAt(2), ciAt(3), ciAt(6), ciRunURL(h.project, 20),
		ciFakeJob("test", "completed", "success", ciAt(6))))
	h.advanceTo(ciAt(7))
	p := ciPartOf(t, h.m)
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	in, err := h.m.loadRound(t.Context(), h.id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	applyFn, err := p.read(t.Context(), in)
	if err != nil {
		t.Fatalf("ci read: %v", err)
	}
	judged, err := encodeCIJudged(ciRound{
		CIRound:   CIRound{Commit: "c2"},
		CreatedAt: ciAt(2),
		Run:       20,
	})
	if err != nil {
		t.Fatalf("encode judged: %v", err)
	}
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		return w.SetPosition(ciJudgedPositionKey, judged)
	})
	if commitErr := h.m.commitPart(t.Context(), h.id, applyFn, nil); commitErr != nil {
		t.Fatalf("commitPart: %v", commitErr)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(6), TargetCIFinishedData{
			Commit: "c2", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(6),
		}),
	})
	if facts := h.facts(); facts.CIFailure != nil {
		t.Errorf("CIFailure = %+v, want nil because older c1 failure was judged against c2", facts.CIFailure)
	}
	_, keys := loadCIHistoryRow(t, h.m.db, h.id)
	if keys[ciJudgedPositionKey] == "" {
		t.Errorf("judged position missing after commit")
	}
}

// TestCIJudgedPositionUnreadable checks that an unreadable judged round position returns the target CI read error without exposing its key.
func TestCIJudgedPositionUnreadable(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		return w.SetPosition(ciJudgedPositionKey, "not-json")
	})
	before := dbtest.Dump(t, h.m.db)
	err := h.run()
	wantErr := "cannot read target branch CI: the recorded previous round is unrecognized"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("run with unreadable judged position error = %v, want %q", err, wantErr)
	}
	ciRequireReadError(t, err)
	if after := dbtest.Dump(t, h.m.db); after != before {
		t.Errorf("unreadable judged position changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestCIJudgedRoundMissingFromList checks that ordering uses the stored judged round when its runs are gone from the current list.
func TestCIJudgedRoundMissingFromList(t *testing.T) {
	t.Parallel()

	t.Run("judged commit missing after runs removed", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 10)))
		h.setRun(ciFakeRun(20, "CI", "main", "c2", "completed", "failure", 1, ciAt(2), ciAt(3), ciAt(5), ciRunURL(h.project, 20),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(6))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c2", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c2", Failed: []string{"unit"}, URL: ciRunURL(h.project, 20),
			}),
		})
		hide := ciFakeRun(20, "CI", "main", "c2", "completed", "failure", 1, ciAt(2), ciAt(3), ciAt(5), ciRunURL(h.project, 20),
			ciFakeJob("unit", "completed", "failure", ciAt(5)))
		hide.Event = "schedule"
		h.setRun(hide)
		h.advanceTo(ciAt(7))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c2", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "c2", Failed: []string{"unit"}, URL: ciRunURL(h.project, 20),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "c2" {
			t.Errorf("CIFailure = %+v, want c2", facts.CIFailure)
		}
	})

	t.Run("equal creation time decided by run", func(t *testing.T) {
		t.Parallel()
		baseline := ciAt(0)
		h := newCIHistoryFlowHarness(t, baseline, nil)
		h.setRun(ciFakeRun(100, "CI", "main", "commit-z", "completed", "success", 1, ciAt(0), ciAt(1), ciAt(3), ciRunURL(h.project, 100)))
		h.setRun(ciFakeRun(200, "CI", "main", "commit-a", "completed", "failure", 1, ciAt(0), ciAt(3), ciAt(5), ciRunURL(h.project, 200),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		h.advanceTo(ciAt(6))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "commit-z", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "commit-a", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "commit-a", Failed: []string{"unit"}, URL: ciRunURL(h.project, 200),
			}),
		})
		hide := ciFakeRun(200, "CI", "main", "commit-a", "completed", "failure", 1, ciAt(0), ciAt(3), ciAt(5), ciRunURL(h.project, 200),
			ciFakeJob("unit", "completed", "failure", ciAt(5)))
		hide.Event = "schedule"
		h.setRun(hide)
		h.advanceTo(ciAt(7))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(3), TargetCIFinishedData{
				Commit: "commit-z", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(3),
			}),
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "commit-a", Attempt: 1, StartedAt: ciAt(3), FinishedAt: ciAt(5),
			}),
			ciWant(ChangeTargetCIFailed, ciAt(5), TargetCIFailedData{
				Commit: "commit-a", Failed: []string{"unit"}, URL: ciRunURL(h.project, 200),
			}),
		})
		facts := h.facts()
		if facts.CIFailure == nil || facts.CIFailure.Commit != "commit-a" {
			t.Errorf("CIFailure = %+v, want commit-a", facts.CIFailure)
		}
	})

	t.Run("deleted judged unfinished row keeps order", func(t *testing.T) {
		t.Parallel()
		judged, err := encodeCIJudged(ciRound{
			CIRound:   CIRound{Commit: "c2"},
			CreatedAt: ciAt(2),
			Run:       20,
		})
		if err != nil {
			t.Fatalf("encode judged: %v", err)
		}
		h := newCIHistoryFlowHarness(t, ciAt(3), map[string]string{ciJudgedPositionKey: judged})
		h.setRun(ciFakeRun(10, "CI", "main", "c1", "completed", "failure", 1, ciAt(1), ciAt(2), ciAt(5), ciRunURL(h.project, 10),
			ciFakeJob("unit", "completed", "failure", ciAt(5))))
		snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
			return w.PutCIRounds([]ciRound{{
				CIRound:   CIRound{Commit: "c2", Attempt: 1, StartedAt: ciAt(1), URL: ciRunURL(h.project, 20)},
				CreatedAt: ciAt(2),
				Run:       20,
			}})
		})
		h.advanceTo(ciAt(6))
		h.mustRun()
		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(2), FinishedAt: ciAt(5),
			}),
		})
		for _, round := range ciStoredRounds(t, h.m, h.id) {
			if round.Commit == "c2" {
				t.Errorf("stored rounds include deleted c2: %+v", round)
			}
		}
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		order, err := decodeCIJudged(keys[ciJudgedPositionKey])
		if err != nil {
			t.Fatalf("decode judged %q: %v", keys[ciJudgedPositionKey], err)
		}
		if order.Commit != "c2" || order.Run != 20 {
			t.Errorf("judged = %+v, want c2 run 20", order)
		}
	})
}

// TestCISecondRerunSameAttempt checks that a second rerun with the same attempt dates recovery with its actual end while Facts.CI stays finished.
func TestCISecondRerunSameAttempt(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	h := newCIHistoryFlowHarness(t, baseline, nil)
	h.setRun(ciFakeRun(10, "Build", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 10)))
	h.setRun(ciFakeRun(20, "Test", "main", "c1", "in_progress", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(3))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)

	h.gh.SetRunAttempt(h.project, 10, 1,
		ciFakeRun(10, "Build", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(60), ciRunURL(h.project, 10)),
		ciFakeJob("build", "completed", "failure", ciAt(60)))
	h.gh.SetRunAttempt(h.project, 20, 1,
		ciFakeRun(20, "Test", "main", "c1", "completed", "failure", 1, ciAt(0), ciAt(1), ciAt(70), ciRunURL(h.project, 20)),
		ciFakeJob("test", "completed", "failure", ciAt(70)))
	h.advanceTo(ciAt(71))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(60), TargetCIFailedData{
			Commit: "c1", Failed: []string{"build"}, URL: ciRunURL(h.project, 10),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(70), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(70),
		}),
	})

	h.gh.SetRunAttempt(h.project, 10, 2,
		ciFakeRun(10, "Build", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(100), ciAt(130), ciRunURL(h.project, 10)),
		ciFakeJob("build", "completed", "success", ciAt(130)))
	h.setRun(ciFakeRun(10, "Build", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(100), ciAt(130), ciRunURL(h.project, 10),
		ciFakeJob("build", "completed", "success", ciAt(130))))
	h.advanceTo(ciAt(131))
	h.mustRun()
	wantBeforeRerun := []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(60), TargetCIFailedData{
			Commit: "c1", Failed: []string{"build"}, URL: ciRunURL(h.project, 10),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(70), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(70),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(130), TargetCIFinishedData{
			Commit: "c1", Attempt: 2, StartedAt: ciAt(100), FinishedAt: ciAt(130),
		}),
	}
	ciAssertChanges(t, h.m, wantBeforeRerun)

	h.setRun(ciFakeRun(20, "Test", "main", "c1", "in_progress", "", 2, ciAt(0), ciAt(900), ciAt(920), ciRunURL(h.project, 20)))
	h.advanceTo(ciAt(921))
	h.mustRun()
	ciAssertChanges(t, h.m, wantBeforeRerun)
	facts := h.facts()
	if facts.CI == nil || facts.CI.Attempt != 2 || !facts.CI.FinishedAt.Equal(ciAt(130)) {
		t.Errorf("Facts.CI while second rerun runs = %+v, want attempt 2 still finished at 130", facts.CI)
	}

	h.setRun(ciFakeRun(20, "Test", "main", "c1", "completed", "success", 2, ciAt(0), ciAt(900), ciAt(990), ciRunURL(h.project, 20),
		ciFakeJob("test", "completed", "success", ciAt(990))))
	h.advanceTo(ciAt(991))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(60), TargetCIFailedData{
			Commit: "c1", Failed: []string{"build"}, URL: ciRunURL(h.project, 10),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(70), TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(70),
		}),
		ciWant(ChangeTargetCIFinished, ciAt(130), TargetCIFinishedData{
			Commit: "c1", Attempt: 2, StartedAt: ciAt(100), FinishedAt: ciAt(130),
		}),
		ciWant(ChangeTargetCIRecovered, ciAt(990), TargetCIRecoveredData{Commit: "c1"}),
	})
	facts = h.facts()
	if facts.CI == nil || !facts.CI.FinishedAt.Equal(ciAt(130)) {
		t.Errorf("Facts.CI after second rerun = %+v, want recorded end 130", facts.CI)
	}
}

// TestCIAllGatedWaitingCountsInDuration checks the accepted limitation that approval waiting time is included when every workflow of a commit waits for approval.
func TestCIAllGatedWaitingCountsInDuration(t *testing.T) {
	t.Parallel()

	h := newCIHarness(t)
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "waiting", "", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, 20),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	if facts := h.facts(); facts.CI != nil {
		t.Errorf("all waiting Facts.CI = %+v, want nil", facts.CI)
	}

	finishedAt := ciAt(3*24*60*60 + 60)
	h.setRun(ciFakeRun(20, "deploy", "main", "c1", "completed", "success", 1, ciAt(0), ciAt(1), finishedAt, ciRunURL(h.project, 20),
		ciFakeJob("approve", "completed", "success", finishedAt)))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, finishedAt, TargetCIFinishedData{
			Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: finishedAt,
		}),
	})
}
