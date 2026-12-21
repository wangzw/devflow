package l1train

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

// TestHelperFixtureSetup checks the shared fixture defaults: manual clock
// start, train configuration override, write-enabled primary project, target
// registration and initial sync.
func TestHelperFixtureSetup(t *testing.T) {
	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	f := NewFixture(t,
		WithProject("example/setup"),
		WithClockStart(start),
		WithPollInterval(2*time.Hour),
		WithTrainConfig(func(c *train.Config) {
			c.TrainCapacity = 4
			c.AllowedTargets = []string{"main", "release/*"}
		}),
	).Start()

	if got := f.Clock().Now(); !got.Equal(start) {
		t.Fatalf("clock start = %s, want %s", got, start)
	}
	if !f.Harness.Config().TrainEnabled {
		t.Fatal("fixture Harness did not enable train")
	}
	if !f.GitHub().WritesEnabled(f.Name) {
		t.Fatalf("primary project %q is not writable", f.Name)
	}
	if f.Repo == nil || f.Session == nil || f.SessionName != DefaultSessionName {
		t.Fatalf("fixture primary = repo %v session %v name %q, want repo, session and default name", f.Repo != nil, f.Session != nil, f.SessionName)
	}
	if f.Target != DefaultTarget {
		t.Errorf("target = %q, want %q", f.Target, DefaultTarget)
	}

	f.MustSync()
	status := f.MustStatus()
	head := f.TargetHead()
	if status.Target != f.Target || status.TargetHead != head || status.NextBase != head || len(status.Segments) != 0 {
		t.Fatalf("initial status = %+v, want target %q target_head/next_base %q and no segments", status, f.Target, head)
	}
	if _, ok := f.Repo.RemoteHead(f.Target); !ok {
		t.Fatalf("remote target %q has no head", f.Target)
	}

	cfg := f.MustConfig()
	if cfg.DefaultTarget != f.Target || !slices.Equal(cfg.AllowedTargets, []string{"main", "release/*"}) || cfg.TrainCapacity != 4 || cfg.PollInterval != "2h0m0s" {
		t.Errorf("train config = %+v, want default target %q, allowed targets [main release/*], capacity 4, poll interval 2h", cfg, f.Target)
	}

	var projectTarget string
	if err := f.SQLDB().QueryRow("SELECT target FROM projects WHERE name = ?", f.Name).Scan(&projectTarget); err != nil {
		t.Fatalf("reading registered project target: %v", err)
	}
	if projectTarget != f.Target {
		t.Errorf("registered project target = %q, want %q", projectTarget, f.Target)
	}

	body := f.Session.Call("train.status", map[string]any{"target": f.Target})
	if body.Err != nil || body.Status != http.StatusOK {
		t.Fatalf("train.status through fixture session = status %d err %v body %s", body.Status, body.Err, body.Body)
	}
	var decoded train.StatusResponse
	if err := json.Unmarshal(body.Body, &decoded); err != nil {
		t.Fatalf("decoding train.status body %s: %v", body.Body, err)
	}
	if decoded.TargetHead != head {
		t.Errorf("session train.status target_head = %q, want %q", decoded.TargetHead, head)
	}
}

// TestHelperTwoProjectSetup checks the two-project helper: each project gets
// its own writable/read-only setting, repository, session and target snapshot.
func TestHelperTwoProjectSetup(t *testing.T) {
	const (
		alpha = "example/alpha"
		beta  = "example/beta"
	)
	f := NewFixture(t,
		WithProject(alpha),
		WithExtraProject(beta, ProjectReadOnly()),
	).Start()

	if len(f.Projects()) != 2 {
		t.Fatalf("projects = %d, want 2", len(f.Projects()))
	}
	alphaProject := f.Project(alpha)
	betaProject := f.Project(beta)
	if alphaProject != f.ProjectFixture {
		t.Fatal("fixture primary is not the first registered project")
	}
	if alphaProject.SessionName == betaProject.SessionName {
		t.Errorf("two projects share session name %q", alphaProject.SessionName)
	}
	if !f.GitHub().WritesEnabled(alpha) {
		t.Errorf("alpha %q is not writable", alpha)
	}
	if f.GitHub().WritesEnabled(beta) {
		t.Errorf("beta %q is writable, want read-only", beta)
	}
	if alphaProject.Repo.Path() == betaProject.Repo.Path() {
		t.Errorf("alpha and beta share sandbox clone path %q", alphaProject.Repo.Path())
	}
	if alphaProject.Session == nil || betaProject.Session == nil {
		t.Fatal("two-project fixture keeps a nil session")
	}

	f.SyncAll()
	alphaStatus := alphaProject.MustStatus()
	betaStatus := betaProject.MustStatus()
	alphaHead := alphaProject.TargetHead()
	betaHead := betaProject.TargetHead()
	if alphaStatus.Target != DefaultTarget || alphaStatus.TargetHead != alphaHead || len(alphaStatus.Segments) != 0 {
		t.Errorf("alpha status = %+v, want target %q head %q", alphaStatus, DefaultTarget, alphaHead)
	}
	if betaStatus.Target != DefaultTarget || betaStatus.TargetHead != betaHead || len(betaStatus.Segments) != 0 {
		t.Errorf("beta status = %+v, want target %q head %q", betaStatus, DefaultTarget, betaHead)
	}
	// A branch pushed by the test in alpha must not appear in beta.
	head, _ := alphaProject.CreateSegmentBranch("train/main/alpha-only", map[string]string{"alpha.txt": "alpha\n"})
	if got, ok := alphaProject.Repo.RemoteHead("train/main/alpha-only"); !ok || got != head {
		t.Errorf("alpha remote branch = %q, %v, want %q", got, ok, head)
	}
	if _, ok := betaProject.Repo.RemoteHead("train/main/alpha-only"); ok {
		t.Error("beta repo unexpectedly contains alpha's segment branch")
	}
}

// TestSmokeTrainAcceptCheckAndLand runs the minimal real train flow through
// the fixture: submit a segment, observe a scripted required check, complete
// it, land through the sandbox remote bridge and read the events.
func TestSmokeTrainAcceptCheckAndLand(t *testing.T) {
	f := NewFixture(t, WithProject("example/smoke")).Start()
	f.MustSync()
	base := f.TargetHead()

	const branch = "train/main/smoke-segment"
	head, branchBase := f.CreateSegmentBranch(branch, map[string]string{"smoke.txt": "smoke\n"})
	if branchBase != base {
		t.Fatalf("segment base = %q, want initial target head %q", branchBase, base)
	}
	check := f.ScriptRequiredCheck("ci/unit", head, branch)
	submit := f.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   branchBase,
		Tag:    "smoke",
	})
	if submit.SegmentID <= 0 || submit.State != "accepted" || submit.Position != 1 {
		t.Fatalf("submit response = %+v, want accepted segment at position 1", submit)
	}

	f.MustSync()
	status := f.MustStatus()
	seg, ok := openSegment(status, submit.SegmentID)
	if !ok {
		t.Fatalf("segment %d missing from status %+v", submit.SegmentID, status)
	}
	if seg.State != "checking" || seg.Branch != branch || seg.Base != branchBase || seg.Head != head || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		t.Fatalf("segment after starting checks = %+v, want checking segment with check_pr", seg)
	}

	landed := f.LandSegment(Segment{
		ID:      submit.SegmentID,
		Branch:  branch,
		Head:    head,
		Base:    branchBase,
		CheckPR: *seg.CheckPR,
		State:   seg.State,
	}, check)
	if landed.TargetHead != head || landed.NextBase != head || len(landed.Segments) != 0 {
		t.Fatalf("status after landing = %+v, want target head and next_base %q with no open segments", landed, head)
	}
	if got, ok := f.Repo.RemoteHead(f.Target); !ok || got != head {
		t.Errorf("remote target head after landing = %q, %v, want %q", got, ok, head)
	}
	if _, ok := f.Repo.RemoteHead(branch); ok {
		t.Errorf("remote segment branch %q still exists after landing cleanup", branch)
	}
	f.RequireState(submit.SegmentID, "landed")

	events := f.MustEvents("0")
	gotTypes := make([]string, 0, len(events.Events))
	for _, event := range events.Events {
		gotTypes = append(gotTypes, event.Type)
		if event.Target != f.Target || event.SchemaVersion != 1 {
			t.Errorf("event %+v, want target %q schema_version 1", event, f.Target)
		}
	}
	wantTypes := []string{"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed"}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Errorf("event types = %v, want %v", gotTypes, wantTypes)
	}
	prs := f.GitHub().PullRequests(f.Name)
	if len(prs) != 1 || prs[0].State != "closed" || prs[0].Head != branch || prs[0].Base != f.Target {
		t.Errorf("pull requests after landing = %+v, want one closed check request", prs)
	}
	if got := countRequests(f.GitHub(), http.MethodPatch, "/repos/"+f.Name+"/git/refs/heads/"+f.Target); got != 1 {
		t.Errorf("target ref PATCH requests = %d, want 1", got)
	}
}

func countRequests(gh *testkit.FakeGitHub, method, path string) int {
	count := 0
	for _, request := range gh.Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}
