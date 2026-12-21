package l1train

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const resourcesTestProject = "example/project"

type resourcesRunnerSpec struct {
	pool string
	busy bool
}

func resourcesRunners(specs ...resourcesRunnerSpec) []fakegithub.Runner {
	out := make([]fakegithub.Runner, 0, len(specs))
	for i, spec := range specs {
		out = append(out, fakegithub.Runner{
			ID:     int64(i + 1),
			Name:   fmt.Sprintf("runner-%d", i+1),
			Status: "online",
			Busy:   spec.busy,
			Labels: []string{"self-hosted", spec.pool},
		})
	}
	return out
}

func resourcesNewFixture(t *testing.T, prepare func(*Fixture), opts ...FixtureOption) *Fixture {
	t.Helper()
	fixtureOpts := append([]FixtureOption{WithProject(resourcesTestProject)}, opts...)
	f := NewFixture(t, fixtureOpts...)
	// The project repository must exist in FakeGitHub before prepare scripts
	// runners or in-progress jobs for the service's startup capacity snapshot.
	f.Harness.Repo(f.cfg.project)
	if prepare != nil {
		prepare(f)
	}
	return f.Start()
}

func resourcesSyncTarget(t *testing.T, f *Fixture, ctx context.Context, target string) {
	t.Helper()
	svc := f.Service()
	if _, err := svc.Status(ctx, train.StatusRequest{Target: target}); err != nil {
		t.Fatalf("Status(%s): %v", target, err)
	}
	if _, err := svc.Sync(ctx, train.SyncRequest{Target: target}); err != nil {
		t.Fatalf("Sync(%s): %v", target, err)
	}
	if err := svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle after Sync(%s): %v", target, err)
	}
}

func resourcesBaseline(t *testing.T, f *Fixture, ctx context.Context, target string) string {
	t.Helper()
	resourcesSyncTarget(t, f, ctx, target)
	head, ok := f.Repo.RemoteHead(target)
	if !ok || head == "" {
		t.Fatalf("target %q has no remote head", target)
	}
	return head
}

func resourcesCreateTargetBranch(t *testing.T, f *Fixture, target, base string) string {
	t.Helper()
	f.WaitIdle()
	clone := f.Repo.Path()
	if _, err := f.Repo.Git(clone, "checkout", "-q", "-B", target, base); err != nil {
		t.Fatalf("creating target branch %q at %s: %v", target, base, err)
	}
	f.Repo.Push(clone, target)
	head, ok := f.Repo.RemoteHead(target)
	if !ok || head != base {
		t.Fatalf("remote target %q = %q, %v, want %s", target, head, ok, base)
	}
	return head
}

func resourcesBranchCommit(t *testing.T, f *Fixture, branch, base, marker string) string {
	t.Helper()
	f.WaitIdle()
	clone := f.Repo.Path()
	if _, err := f.Repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("creating branch %q from %q: %v", branch, base, err)
	}
	head := f.Repo.Commit(clone, map[string]string{"resources.txt": marker + "\n"})
	f.Repo.Push(clone, branch)
	if got, ok := f.Repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("remote branch %q = %q, %v, want %s", branch, got, ok, head)
	}
	return head
}

func resourcesSubmitWithMode(t *testing.T, f *Fixture, ctx context.Context, target, branch, head, base, mode, reason string) int64 {
	t.Helper()
	resp, err := f.Service().Submit(ctx, train.SubmitRequest{
		Target:      target,
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         "resources",
		RequestedBy: "session-resources",
		Mode:        mode,
		Reason:      reason,
	})
	if err != nil {
		t.Fatalf("Submit(%s): %v", branch, err)
	}
	if resp.State != "accepted" {
		t.Fatalf("Submit(%s) state = %q, want accepted", branch, resp.State)
	}
	return resp.SegmentID
}

func resourcesSubmit(t *testing.T, f *Fixture, ctx context.Context, target, branch, head, base string) int64 {
	t.Helper()
	return resourcesSubmitWithMode(t, f, ctx, target, branch, head, base, "", "")
}

func resourcesTick(t *testing.T, f *Fixture, ctx context.Context, target string) {
	t.Helper()
	svc := f.Service()
	if _, err := svc.Status(ctx, train.StatusRequest{Target: target}); err != nil {
		t.Fatalf("Status(%s): %v", target, err)
	}
	if err := svc.TickNow(ctx, target); err != nil {
		t.Fatalf("TickNow(%s): %v", target, err)
	}
	if err := svc.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle after TickNow(%s): %v", target, err)
	}
}

func resourcesStatus(t *testing.T, f *Fixture, ctx context.Context, target string) train.StatusResponse {
	t.Helper()
	status, err := f.Service().Status(ctx, train.StatusRequest{Target: target})
	if err != nil {
		t.Fatalf("Status(%s): %v", target, err)
	}
	return status
}

func resourcesSegment(t *testing.T, status train.StatusResponse, id int64) train.SegmentStatus {
	t.Helper()
	seg, ok := openSegment(status, id)
	if !ok {
		t.Fatalf("segment %d not found in status %+v", id, status)
	}
	return seg
}

func resourcesCheckPR(t *testing.T, f *Fixture, id int64) int {
	t.Helper()
	var pr sql.NullInt64
	if err := f.SQLDB().QueryRow("SELECT check_pr FROM train_segments WHERE id = ?", id).Scan(&pr); err != nil {
		t.Fatalf("reading check_pr for segment %d: %v", id, err)
	}
	if !pr.Valid || pr.Int64 <= 0 {
		t.Fatalf("segment %d check_pr = %v, want a pull request number", id, pr)
	}
	return int(pr.Int64)
}

func resourcesInProgressRequestCount(t *testing.T, f *Fixture) int {
	t.Helper()
	count := 0
	for _, req := range f.GitHub().Requests() {
		if req.Method != http.MethodGet || req.Path != "/repos/"+resourcesTestProject+"/actions/runs" {
			continue
		}
		values, err := url.ParseQuery(req.Query)
		if err != nil {
			t.Fatalf("parsing query of %s %s: %v", req.Method, req.Path, err)
		}
		if values.Get("status") == "queued" {
			count++
		}
	}
	return count
}

func resourcesRequiredChecksRequestCount(t *testing.T, f *Fixture, target string) int {
	t.Helper()
	path := "/repos/" + resourcesTestProject + "/branches/" + target + "/protection"
	count := 0
	for _, req := range f.GitHub().Requests() {
		if req.Method == http.MethodGet && req.Path == path {
			count++
		}
	}
	return count
}

// resourcesWaitForTimers waits until the periodic loops have re-armed their
// manual-clock timers so a direct Clock.Advance fires each loop.
func resourcesWaitForTimers(t *testing.T, f *Fixture) {
	t.Helper()
	last := -1
	stable := 0
	f.Harness.WaitFor("periodic clock waiters to settle", func() bool {
		current := f.Clock().Waiters()
		if current == last {
			stable++
		} else {
			last = current
			stable = 0
		}
		return stable >= 20
	})
}

func resourcesAdvanceForRefresh(t *testing.T, f *Fixture, interval time.Duration) {
	t.Helper()
	resourcesWaitForTimers(t, f)
	before := resourcesInProgressRequestCount(t, f)
	f.Clock().Advance(interval)
	f.Harness.WaitFor("capacity refresh request", func() bool {
		return resourcesInProgressRequestCount(t, f) > before
	})
	f.WaitIdle()
}

func resourcesRequirePtr(t *testing.T, what string, got *int, want int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", what, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", what, *got, want)
	}
}

func resourcesRequireNil(t *testing.T, what string, got *int) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %d, want nil", what, *got)
	}
}

func resourcesRequireSelfHosted(t *testing.T, status train.StatusResponse, pool string, online, busy, pending, available int) {
	t.Helper()
	res, ok := status.Resources[pool]
	if !ok {
		t.Fatalf("resources missing pool %q: %+v", pool, status.Resources)
	}
	resourcesRequirePtr(t, pool+".online", res.Online, online)
	resourcesRequirePtr(t, pool+".busy", res.Busy, busy)
	if res.Pending != pending {
		t.Fatalf("%s.pending = %d, want %d", pool, res.Pending, pending)
	}
	resourcesRequirePtr(t, pool+".available", res.Available, available)
	resourcesRequireNil(t, pool+".max_concurrent_jobs", res.MaxConcurrentJobs)
	resourcesRequireNil(t, pool+".in_progress", res.InProgress)
}

func resourcesRequireHosted(t *testing.T, status train.StatusResponse, max *int, inProgress, pending int, available *int) {
	t.Helper()
	res, ok := status.Resources["hosted"]
	if !ok {
		t.Fatalf("resources missing hosted pool: %+v", status.Resources)
	}
	resourcesRequireNil(t, "hosted.online", res.Online)
	resourcesRequireNil(t, "hosted.busy", res.Busy)
	if max == nil {
		resourcesRequireNil(t, "hosted.max_concurrent_jobs", res.MaxConcurrentJobs)
	} else {
		resourcesRequirePtr(t, "hosted.max_concurrent_jobs", res.MaxConcurrentJobs, *max)
	}
	resourcesRequirePtr(t, "hosted.in_progress", res.InProgress, inProgress)
	if res.Pending != pending {
		t.Fatalf("hosted.pending = %d, want %d", res.Pending, pending)
	}
	if available == nil {
		resourcesRequireNil(t, "hosted.available", res.Available)
	} else {
		resourcesRequirePtr(t, "hosted.available", res.Available, *available)
	}
}

func resourcesRequireBlocked(t *testing.T, seg train.SegmentStatus, blockedBy, detail string) {
	t.Helper()
	if seg.BlockedBy != blockedBy {
		t.Fatalf("segment %d blocked_by = %q, want %q", seg.SegmentID, seg.BlockedBy, blockedBy)
	}
	if seg.BlockedDetail == nil {
		t.Fatalf("segment %d blocked_detail = nil, want %q", seg.SegmentID, detail)
	}
	if *seg.BlockedDetail != detail {
		t.Fatalf("segment %d blocked_detail = %q, want %q", seg.SegmentID, *seg.BlockedDetail, detail)
	}
}

func resourcesIntPtr(value int) *int {
	copied := value
	return &copied
}

// TestResourcesCapacityFormulas checks the self-hosted, hosted and unlimited
// hosted capacity formulas through status snapshots.
func TestResourcesCapacityFormulas(t *testing.T) {
	interval := time.Minute

	t.Run("self-hosted subtracts busy and pending", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
				resourcesRunnerSpec{pool: "linux", busy: true},
				resourcesRunnerSpec{pool: "linux", busy: false},
			)...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 0, 1)
		resourcesRequireHosted(t, status, nil, 0, 0, nil)

		head1 := resourcesBranchCommit(t, f, "train/main/res-formula-1", base, "formula-1")
		id1 := resourcesSubmit(t, f, ctx, "main", "train/main/res-formula-1", head1, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id1, "checking")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 1, 0)

		head2 := resourcesBranchCommit(t, f, "train/main/res-formula-2", head1, "formula-2")
		id2 := resourcesSubmit(t, f, ctx, "main", "train/main/res-formula-2", head2, head1)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id2, "accepted")
		status = resourcesStatus(t, f, ctx, "main")
		seg2 := resourcesSegment(t, status, id2)
		resourcesRequireBlocked(t, seg2, "resources", "pool=linux demand=1 available=0")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
	})

	t.Run("hosted subtracts in_progress and pending", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetInProgressJobs(resourcesTestProject, 2)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.MaxConcurrentJobs = resourcesIntPtr(3)
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(3), 2, 0, resourcesIntPtr(1))

		head1 := resourcesBranchCommit(t, f, "train/main/res-hosted-1", base, "hosted-1")
		id1 := resourcesSubmit(t, f, ctx, "main", "train/main/res-hosted-1", head1, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id1, "checking")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(3), 2, 1, resourcesIntPtr(0))

		head2 := resourcesBranchCommit(t, f, "train/main/res-hosted-2", head1, "hosted-2")
		id2 := resourcesSubmit(t, f, ctx, "main", "train/main/res-hosted-2", head2, head1)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id2, "accepted")
		status = resourcesStatus(t, f, ctx, "main")
		seg2 := resourcesSegment(t, status, id2)
		resourcesRequireBlocked(t, seg2, "resources", "pool=hosted demand=1 available=0")
		resourcesRequireHosted(t, status, resourcesIntPtr(3), 2, 1, resourcesIntPtr(0))
	})

	t.Run("unlimited hosted reports null availability", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetInProgressJobs(resourcesTestProject, 4)
		}, WithPollInterval(interval))
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, nil, 4, 0, nil)

		head := resourcesBranchCommit(t, f, "train/main/res-unlimited", base, "unlimited")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-unlimited", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, nil, 4, 0, nil)
	})
}

// TestResourcesPendingVisible checks pending reservations become visible only
// when GitHub occupancy includes their jobs.
func TestResourcesPendingVisible(t *testing.T) {
	interval := time.Minute

	t.Run("hosted queued job stays pending until snapshot counts it", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetInProgressJobs(resourcesTestProject, 0)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.MaxConcurrentJobs = resourcesIntPtr(4)
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-visible-hosted", base, "visible-hosted")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-visible-hosted", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(4), 0, 1, resourcesIntPtr(3))

		pr := resourcesCheckPR(t, f, id)
		const suiteID, runID, checkID, jobID = int64(6101), int64(6102), int64(6103), int64(6104)
		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head, HeadBranch: "train/main/res-visible-hosted", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/6102",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "queued", Labels: []string{"ubuntu-latest"},
		})
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(4), 0, 1, resourcesIntPtr(3))

		f.GitHub().SetInProgressJobs(resourcesTestProject, 1)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(4), 1, 0, resourcesIntPtr(3))
	})

	t.Run("self-hosted job becomes visible after busy runner includes it", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "linux", busy: false},
			)...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-visible-self", base, "visible-self")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-visible-self", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 0, 1, 1)

		pr := resourcesCheckPR(t, f, id)
		const suiteID, runID, checkID, jobID = int64(6201), int64(6202), int64(6203), int64(6204)
		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head, HeadBranch: "train/main/res-visible-self", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/6202",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "queued", Labels: []string{"self-hosted", "linux"},
		})
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 0, 1, 1)

		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "in_progress", Labels: []string{"self-hosted", "linux"},
		})
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 0, 1, 1)

		f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: false},
		)...)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 0, 1)
	})
}

// TestResourcesDemandPerPool checks demand is recorded per pool from observed
// jobs and applied to later admissions.
func TestResourcesDemandPerPool(t *testing.T) {
	interval := time.Minute
	f := resourcesNewFixture(t, func(f *Fixture) {
		f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: false},
			resourcesRunnerSpec{pool: "gpu", busy: true},
			resourcesRunnerSpec{pool: "gpu", busy: false},
		)...)
		f.GitHub().SetInProgressJobs(resourcesTestProject, 2)
	},
		WithPollInterval(interval),
		WithTrainConfig(func(c *train.Config) {
			c.MaxConcurrentJobs = resourcesIntPtr(5)
			c.SelfHostedLabels = []string{"linux", "gpu"}
		}),
	)
	ctx := f.Context()
	base := resourcesBaseline(t, f, ctx, "main")
	status := resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(5), 2, 0, resourcesIntPtr(3))
	resourcesRequireSelfHosted(t, status, "linux", 3, 2, 0, 1)
	resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 0, 1)

	head1 := resourcesBranchCommit(t, f, "train/main/res-demand-1", base, "demand-1")
	id1 := resourcesSubmit(t, f, ctx, "main", "train/main/res-demand-1", head1, base)
	resourcesTick(t, f, ctx, "main")
	f.RequireState(id1, "checking")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(5), 2, 1, resourcesIntPtr(2))
	resourcesRequireSelfHosted(t, status, "linux", 3, 2, 1, 0)
	resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 1, 0)

	pr := resourcesCheckPR(t, f, id1)
	const suiteID, runID, checkID = int64(6301), int64(6302), int64(6303)
	f.GitHub().SetChecks(resourcesTestProject, head1, fakegithub.CheckRun{
		ID: checkID, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID,
	})
	f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
		HeadSHA: head1, HeadBranch: "train/main/res-demand-1", CheckSuiteID: suiteID, RunAttempt: 1,
		PullRequests: []int{pr}, URL: "https://example.test/runs/6302",
	})
	f.GitHub().SetJobs(resourcesTestProject, runID,
		fakegithub.Job{ID: 1, RunID: runID, Name: "hosted-1", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		fakegithub.Job{ID: 2, RunID: runID, Name: "hosted-2", Status: "in_progress", Labels: []string{"ubuntu-latest"}},
		fakegithub.Job{ID: 3, RunID: runID, Name: "linux", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
		fakegithub.Job{ID: 4, RunID: runID, Name: "gpu", Status: "in_progress", Labels: []string{"self-hosted", "gpu"}},
	)
	resourcesTick(t, f, ctx, "main")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(5), 2, 0, resourcesIntPtr(3))
	resourcesRequireSelfHosted(t, status, "linux", 3, 2, 0, 1)
	resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 0, 1)

	head2 := resourcesBranchCommit(t, f, "train/main/res-demand-2", head1, "demand-2")
	id2 := resourcesSubmit(t, f, ctx, "main", "train/main/res-demand-2", head2, head1)
	resourcesTick(t, f, ctx, "main")
	f.RequireState(id2, "checking")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(5), 2, 2, resourcesIntPtr(1))
	resourcesRequireSelfHosted(t, status, "linux", 3, 2, 1, 0)
	resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 1, 0)

	head3 := resourcesBranchCommit(t, f, "train/main/res-demand-3", head2, "demand-3")
	id3 := resourcesSubmit(t, f, ctx, "main", "train/main/res-demand-3", head3, head2)
	resourcesTick(t, f, ctx, "main")
	f.RequireState(id3, "accepted")
	status = resourcesStatus(t, f, ctx, "main")
	seg3 := resourcesSegment(t, status, id3)
	resourcesRequireBlocked(t, seg3, "resources", "pool=gpu demand=1 available=0")
	resourcesRequireHosted(t, status, resourcesIntPtr(5), 2, 2, resourcesIntPtr(1))
}

// TestResourcesPendingExpiry checks pending reservations stay counted past
// three polling cycles, refresh on reconciliation, and release when checks finish.
func TestResourcesPendingExpiry(t *testing.T) {
	interval := time.Minute
	f := resourcesNewFixture(t, func(f *Fixture) {
		f.GitHub().SetInProgressJobs(resourcesTestProject, 0)
	},
		WithPollInterval(interval),
		WithTrainConfig(func(c *train.Config) {
			c.MaxConcurrentJobs = resourcesIntPtr(1)
		}),
	)
	ctx := f.Context()
	base := resourcesBaseline(t, f, ctx, "main")
	head := resourcesBranchCommit(t, f, "train/main/res-expiry", base, "expiry")
	id := resourcesSubmit(t, f, ctx, "main", "train/main/res-expiry", head, base)
	resourcesTick(t, f, ctx, "main")
	f.RequireState(id, "checking")
	status := resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))

	resourcesWaitForTimers(t, f)
	before := resourcesInProgressRequestCount(t, f)
	f.Clock().Advance(3*interval + time.Second)
	f.Harness.WaitFor("capacity refresh after expiry window", func() bool {
		return resourcesInProgressRequestCount(t, f) > before
	})
	f.WaitIdle()
	f.RequireState(id, "checking")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))

	resourcesWaitForTimers(t, f)
	beforePoller := resourcesInProgressRequestCount(t, f)
	beforeTicker := resourcesRequiredChecksRequestCount(t, f, "main")
	f.Clock().Advance(2 * interval)
	f.Harness.WaitFor("refreshed poller and ticker requests", func() bool {
		return resourcesInProgressRequestCount(t, f) > beforePoller &&
			resourcesRequiredChecksRequestCount(t, f, "main") > beforeTicker
	})
	f.WaitIdle()
	f.RequireState(id, "checking")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))

	f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
		ID: 6701, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 6702,
	})
	resourcesTick(t, f, ctx, "main")
	f.RequireState(id, "landed")
	status = resourcesStatus(t, f, ctx, "main")
	resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 0, resourcesIntPtr(1))
}

// TestResourcesPoolConflict checks runner multi-pool labels block admission
// while job multi-label conflicts prevent visibility.
func TestResourcesPoolConflict(t *testing.T) {
	interval := time.Minute

	t.Run("runner carrying multiple configured pool labels", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, fakegithub.Runner{
				ID: 1, Name: "runner-shared", Status: "online", Busy: false,
				Labels: []string{"self-hosted", "linux", "gpu"},
			})
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux", "gpu"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-conflict-runner", base, "conflict-runner")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-conflict-runner", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "accepted")
		status := resourcesStatus(t, f, ctx, "main")
		seg := resourcesSegment(t, status, id)
		resourcesRequireBlocked(t, seg, "resources", "pool_conflict")
		if seg.CheckPR != nil {
			t.Fatalf("segment %d check_pr = %d, want nil while pool conflicted", id, *seg.CheckPR)
		}
		resourcesRequireSelfHosted(t, status, "linux", 1, 0, 0, 1)
		resourcesRequireSelfHosted(t, status, "gpu", 1, 0, 0, 1)
	})

	t.Run("job carrying multiple configured pool labels", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
				resourcesRunnerSpec{pool: "linux", busy: true},
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "gpu", busy: true},
				resourcesRunnerSpec{pool: "gpu", busy: false},
			)...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux", "gpu"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-conflict-job", base, "conflict-job")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-conflict-job", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
		resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 1, 0)

		pr := resourcesCheckPR(t, f, id)
		const suiteID, runID, checkID, jobID = int64(6401), int64(6402), int64(6403), int64(6404)
		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head, HeadBranch: "train/main/res-conflict-job", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/6402",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "in_progress",
			Labels: []string{"self-hosted", "linux", "gpu"},
		})
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
		resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 1, 0)

		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "in_progress",
			Labels: []string{"self-hosted", "linux"},
		})
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 0, 1)
		resourcesRequireSelfHosted(t, status, "gpu", 2, 1, 0, 1)
	})
}

// TestResourcesReservationRelease checks reservations release on start failure,
// voiding and failed check completion.
func TestResourcesReservationRelease(t *testing.T) {
	interval := time.Minute

	t.Run("start failure releases reservation", func(t *testing.T) {
		f := resourcesNewFixture(t, nil,
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.MaxConcurrentJobs = resourcesIntPtr(1)
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-start-fail", base, "start-fail")
		f.GitHub().Inject(fakegithub.Fault{
			Endpoint: "POST /repos/" + resourcesTestProject + "/pulls",
			Status:   http.StatusUnauthorized,
			Body:     `{"message":"Bad credentials"}`,
			Times:    1,
		})
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-start-fail", head, base)
		f.WaitIdle()
		f.RequireState(id, "accepted")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 0, resourcesIntPtr(1))
		seg := resourcesSegment(t, status, id)
		if seg.CheckPR != nil {
			t.Fatalf("segment %d check_pr = %d, want nil after start failure", id, *seg.CheckPR)
		}
		var actionStatus, actionResult string
		if err := f.SQLDB().QueryRow(
			"SELECT status, COALESCE(result, '') FROM train_actions WHERE kind = ? ORDER BY id DESC LIMIT 1", "create_check_request",
		).Scan(&actionStatus, &actionResult); err != nil {
			t.Fatalf("reading create_check_request action: %v", err)
		}
		if actionStatus != "failed" || !strings.Contains(actionResult, `"error_kind":"auth-error"`) {
			t.Fatalf("create_check_request action = status %q result %s, want failed auth-error", actionStatus, actionResult)
		}
	})

	t.Run("cancel releases reservation", func(t *testing.T) {
		f := resourcesNewFixture(t, nil,
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.MaxConcurrentJobs = resourcesIntPtr(1)
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-cancel", base, "cancel")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-cancel", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))

		cancelled, err := f.Service().Cancel(ctx, train.CancelRequest{
			ID: id, Reason: "cancelled by resources test", RequestedBy: "session-resources",
		})
		if err != nil {
			t.Fatalf("Cancel(%d): %v", id, err)
		}
		if len(cancelled.VoidedSegments) != 1 || cancelled.VoidedSegments[0] != id {
			t.Fatalf("Cancel(%d) voided_segments = %v, want [%d]", id, cancelled.VoidedSegments, id)
		}
		if cancelled.NextBase != base {
			t.Fatalf("Cancel(%d) next_base = %s, want %s", id, cancelled.NextBase, base)
		}
		f.WaitIdle()
		f.RequireState(id, "voided")
		status = resourcesStatus(t, f, ctx, "main")
		if len(status.Segments) != 0 {
			t.Fatalf("open segments after cancel = %+v, want none", status.Segments)
		}
		resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 0, resourcesIntPtr(1))
	})

	t.Run("failed check releases reservation", func(t *testing.T) {
		f := resourcesNewFixture(t, nil,
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.MaxConcurrentJobs = resourcesIntPtr(1)
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head := resourcesBranchCommit(t, f, "train/main/res-check-fail", base, "check-fail")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/res-check-fail", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))

		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: 6501, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 6502,
		})
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "failed")
		status = resourcesStatus(t, f, ctx, "main")
		seg := resourcesSegment(t, status, id)
		if seg.BlockedBy != "failure_pending" {
			t.Fatalf("failed segment blocked_by = %q, want failure_pending", seg.BlockedBy)
		}
		resourcesRequireHosted(t, status, resourcesIntPtr(1), 0, 0, resourcesIntPtr(1))
	})
}

// TestResourcesRestartRebuild checks restart rebuilds pending and visible
// reservations and demand from checking segments.
func TestResourcesRestartRebuild(t *testing.T) {
	interval := time.Minute

	t.Run("pending reservation rebuilt from checking segment", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(resourcesRunnerSpec{pool: "linux", busy: false})...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head1 := resourcesBranchCommit(t, f, "train/main/res-rebuild-pending-1", base, "rebuild-pending-1")
		id1 := resourcesSubmit(t, f, ctx, "main", "train/main/res-rebuild-pending-1", head1, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id1, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 1, 0, 1, 0)

		f.Harness.Kill()
		f.Harness.Restart()
		f.WaitIdle()
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 1, 0, 1, 0)
		f.RequireState(id1, "checking")

		head2 := resourcesBranchCommit(t, f, "train/main/res-rebuild-pending-2", head1, "rebuild-pending-2")
		id2 := resourcesSubmit(t, f, ctx, "main", "train/main/res-rebuild-pending-2", head2, head1)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id2, "accepted")
		status = resourcesStatus(t, f, ctx, "main")
		seg2 := resourcesSegment(t, status, id2)
		resourcesRequireBlocked(t, seg2, "resources", "pool=linux demand=1 available=0")
		resourcesRequireSelfHosted(t, status, "linux", 1, 0, 1, 0)
	})

	t.Run("visible reservation and demand rebuilt from run jobs", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "linux", busy: false},
			)...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		head1 := resourcesBranchCommit(t, f, "train/main/res-rebuild-visible-1", base, "rebuild-visible-1")
		id1 := resourcesSubmit(t, f, ctx, "main", "train/main/res-rebuild-visible-1", head1, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id1, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 4, 0, 1, 3)

		pr := resourcesCheckPR(t, f, id1)
		const suiteID, runID, checkID = int64(6601), int64(6602), int64(6603)
		f.GitHub().SetChecks(resourcesTestProject, head1, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head1, HeadBranch: "train/main/res-rebuild-visible-1", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/6602",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID,
			fakegithub.Job{ID: 1, RunID: runID, Name: "unit-1", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
			fakegithub.Job{ID: 2, RunID: runID, Name: "unit-2", Status: "in_progress", Labels: []string{"self-hosted", "linux"}},
		)
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 4, 0, 2, 2)

		var demandRaw string
		if err := f.SQLDB().QueryRow(
			"SELECT demand_json FROM train_runs WHERE segment_id = ? ORDER BY id DESC LIMIT 1", id1,
		).Scan(&demandRaw); err != nil {
			t.Fatalf("reading demand_json for segment %d: %v", id1, err)
		}
		var demand map[string]int
		if err := json.Unmarshal([]byte(demandRaw), &demand); err != nil {
			t.Fatalf("decoding demand_json %q: %v", demandRaw, err)
		}
		if len(demand) != 1 || demand["linux"] != 2 {
			t.Fatalf("demand_json = %v, want map[linux:2]", demand)
		}

		f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: false},
			resourcesRunnerSpec{pool: "linux", busy: false},
		)...)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 4, 2, 0, 2)

		f.Harness.Kill()
		f.Harness.Restart()
		f.WaitIdle()
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 4, 2, 0, 2)
		f.RequireState(id1, "checking")

		head2 := resourcesBranchCommit(t, f, "train/main/res-rebuild-visible-2", head1, "rebuild-visible-2")
		id2 := resourcesSubmit(t, f, ctx, "main", "train/main/res-rebuild-visible-2", head2, head1)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id2, "checking")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 4, 2, 2, 0)
	})
}

// TestResourcesMultiTargetAdmission checks one service shares capacity across
// targets and admits queued segments by urgent flag then accepted time.
func TestResourcesMultiTargetAdmission(t *testing.T) {
	interval := time.Minute

	setup := func(t *testing.T) (*Fixture, context.Context, string, string) {
		t.Helper()
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetInProgressJobs(resourcesTestProject, 1)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.AllowedTargets = []string{"main", "release"}
				c.MaxConcurrentJobs = resourcesIntPtr(1)
			}),
		)
		ctx := f.Context()
		mainBase := resourcesBaseline(t, f, ctx, "main")
		releaseBase := resourcesCreateTargetBranch(t, f, "release", mainBase)
		resourcesSyncTarget(t, f, ctx, "release")
		initial := resourcesStatus(t, f, ctx, "release")
		resourcesRequireHosted(t, initial, resourcesIntPtr(1), 1, 0, resourcesIntPtr(0))
		return f, ctx, mainBase, releaseBase
	}

	t.Run("oldest accepted wins across targets", func(t *testing.T) {
		f, ctx, mainBase, releaseBase := setup(t)
		releaseHead := resourcesBranchCommit(t, f, "train/release/multi-older", releaseBase, "multi-older")
		releaseID := resourcesSubmit(t, f, ctx, "release", "train/release/multi-older", releaseHead, releaseBase)
		f.WaitIdle()
		f.Clock().Advance(time.Second)
		mainHead := resourcesBranchCommit(t, f, "train/main/multi-newer", mainBase, "multi-newer")
		mainID := resourcesSubmit(t, f, ctx, "main", "train/main/multi-newer", mainHead, mainBase)
		f.WaitIdle()

		releaseStatus := resourcesStatus(t, f, ctx, "release")
		releaseSeg := resourcesSegment(t, releaseStatus, releaseID)
		if releaseSeg.State != "accepted" {
			t.Fatalf("release segment before capacity release = %+v, want accepted", releaseSeg)
		}
		resourcesRequireBlocked(t, releaseSeg, "resources", "pool=hosted demand=1 available=0")
		mainStatus := resourcesStatus(t, f, ctx, "main")
		mainSeg := resourcesSegment(t, mainStatus, mainID)
		if mainSeg.State != "accepted" {
			t.Fatalf("main segment before capacity release = %+v, want accepted", mainSeg)
		}
		resourcesRequireBlocked(t, mainSeg, "resources", "pool=hosted demand=1 available=0")

		f.GitHub().SetInProgressJobs(resourcesTestProject, 0)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "main")

		releaseStatus = resourcesStatus(t, f, ctx, "release")
		releaseSeg = resourcesCheckingSegment(t, f, releaseStatus, releaseID)
		if releaseSeg.CheckPR == nil || *releaseSeg.CheckPR <= 0 {
			t.Fatalf("release segment after admission = %+v, want check_pr", releaseSeg)
		}
		resourcesRequireHosted(t, releaseStatus, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))
		mainStatus = resourcesStatus(t, f, ctx, "main")
		mainSeg = resourcesSegment(t, mainStatus, mainID)
		if mainSeg.State != "accepted" {
			t.Fatalf("main segment while release holds capacity = %+v, want accepted", mainSeg)
		}
		resourcesRequireBlocked(t, mainSeg, "resources", "pool=hosted demand=1 available=0")

		if _, err := f.Service().Cancel(ctx, train.CancelRequest{
			ID: releaseID, Reason: "release capacity for cross-target admission", RequestedBy: "session-resources",
		}); err != nil {
			t.Fatalf("Cancel(%d): %v", releaseID, err)
		}
		f.WaitIdle()
		resourcesTick(t, f, ctx, "main")
		mainStatus = resourcesStatus(t, f, ctx, "main")
		mainSeg = resourcesCheckingSegment(t, f, mainStatus, mainID)
		if mainSeg.CheckPR == nil || *mainSeg.CheckPR <= 0 {
			t.Fatalf("main segment after promotion = %+v, want check_pr", mainSeg)
		}
		resourcesRequireHosted(t, mainStatus, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))
	})

	t.Run("urgent wins across targets", func(t *testing.T) {
		f, ctx, mainBase, releaseBase := setup(t)
		mainHead := resourcesBranchCommit(t, f, "train/main/multi-normal", mainBase, "multi-normal")
		mainID := resourcesSubmit(t, f, ctx, "main", "train/main/multi-normal", mainHead, mainBase)
		f.WaitIdle()
		f.Clock().Advance(time.Second)
		urgentHead := resourcesBranchCommit(t, f, "train/release/multi-urgent", releaseBase, "multi-urgent")
		urgentID := resourcesSubmitWithMode(t, f, ctx, "release", "train/release/multi-urgent", urgentHead, releaseBase, "urgent", "urgent resource admission")
		f.WaitIdle()

		mainStatus := resourcesStatus(t, f, ctx, "main")
		mainSeg := resourcesSegment(t, mainStatus, mainID)
		if mainSeg.State != "accepted" {
			t.Fatalf("main segment before capacity release = %+v, want accepted", mainSeg)
		}
		resourcesRequireBlocked(t, mainSeg, "resources", "pool=hosted demand=1 available=0")

		f.GitHub().SetInProgressJobs(resourcesTestProject, 0)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "release")

		releaseStatus := resourcesStatus(t, f, ctx, "release")
		urgentSeg := resourcesCheckingSegment(t, f, releaseStatus, urgentID)
		if urgentSeg.Kind != "urgent" {
			t.Fatalf("release segment kind = %q, want urgent", urgentSeg.Kind)
		}
		if urgentSeg.CheckPR == nil || *urgentSeg.CheckPR <= 0 {
			t.Fatalf("urgent release segment after admission = %+v, want check_pr", urgentSeg)
		}
		resourcesRequireHosted(t, releaseStatus, resourcesIntPtr(1), 0, 1, resourcesIntPtr(0))
		mainStatus = resourcesStatus(t, f, ctx, "main")
		mainSeg = resourcesSegment(t, mainStatus, mainID)
		if mainSeg.State != "accepted" {
			t.Fatalf("main segment while urgent holds capacity = %+v, want accepted", mainSeg)
		}
		resourcesRequireBlocked(t, mainSeg, "resources", "pool=hosted demand=1 available=0")

		if _, err := f.Service().Cancel(ctx, train.CancelRequest{
			ID: urgentID, Reason: "release urgent capacity for cross-target admission", RequestedBy: "session-resources",
		}); err != nil {
			t.Fatalf("Cancel(%d): %v", urgentID, err)
		}
		f.WaitIdle()
		resourcesTick(t, f, ctx, "main")
		mainStatus = resourcesStatus(t, f, ctx, "main")
		mainSeg = resourcesCheckingSegment(t, f, mainStatus, mainID)
		if mainSeg.CheckPR == nil || *mainSeg.CheckPR <= 0 {
			t.Fatalf("main segment after urgent release = %+v, want check_pr", mainSeg)
		}
	})
}

func resourcesCheckingSegment(t *testing.T, f *Fixture, status train.StatusResponse, id int64) train.SegmentStatus {
	t.Helper()
	f.RequireState(id, "checking")
	seg := resourcesSegment(t, status, id)
	if seg.State != "checking" {
		t.Fatalf("segment %d state = %q, want checking", id, seg.State)
	}
	return seg
}

// TestResourcesRunLevelChecks checks run-level required checks wait for every
// unfinished workflow run and self-hosted pool labels retain capacity until
// matching busy runners make the jobs visible.
func TestResourcesRunLevelChecks(t *testing.T) {
	interval := time.Minute

	t.Run("unfinished workflow run keeps run-level checks checking", func(t *testing.T) {
		f := resourcesNewFixture(t, nil, WithPollInterval(interval))
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		f.GitHub().SetProtection(resourcesTestProject, f.Target)
		head := resourcesBranchCommit(t, f, "train/main/run-level-all", base, "run-level-all")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/run-level-all", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		pr := resourcesCheckPR(t, f, id)

		const suiteID, runID, checkID, jobID = int64(7001), int64(7002), int64(7003), int64(7004)
		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: head, HeadBranch: "train/main/run-level-all", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/7002",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "in_progress", Labels: []string{"ubuntu-latest"},
		})
		resourcesTick(t, f, ctx, "main")
		status := resourcesStatus(t, f, ctx, "main")
		seg := resourcesCheckingSegment(t, f, status, id)
		if seg.BlockedBy != "waiting_for_check" || seg.BlockedDetail == nil || !strings.Contains(*seg.BlockedDetail, "ci") {
			t.Fatalf("run-level segment while run is unfinished = %+v, want waiting_for_check detail naming ci", seg)
		}

		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head, HeadBranch: "train/main/run-level-all", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/7002",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"ubuntu-latest"},
		})
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "landed")
		status = resourcesStatus(t, f, ctx, "main")
		if status.TargetHead != head || status.NextBase != head {
			t.Fatalf("status after run-level checks landed = target_head %q next_base %q, want %q", status.TargetHead, status.NextBase, head)
		}
	})

	t.Run("self-hosted labels keep run-level reservation until runner is busy", func(t *testing.T) {
		f := resourcesNewFixture(t, func(f *Fixture) {
			f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
				resourcesRunnerSpec{pool: "linux", busy: false},
				resourcesRunnerSpec{pool: "linux", busy: false},
			)...)
		},
			WithPollInterval(interval),
			WithTrainConfig(func(c *train.Config) {
				c.SelfHostedLabels = []string{"linux"}
			}),
		)
		ctx := f.Context()
		base := resourcesBaseline(t, f, ctx, "main")
		f.GitHub().SetProtection(resourcesTestProject, f.Target)
		head := resourcesBranchCommit(t, f, "train/main/run-level-self", base, "run-level-self")
		id := resourcesSubmit(t, f, ctx, "main", "train/main/run-level-self", head, base)
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "checking")
		status := resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 0, 1, 1)
		pr := resourcesCheckPR(t, f, id)

		const suiteID, runID, checkID, jobID = int64(7101), int64(7102), int64(7103), int64(7104)
		f.GitHub().SetChecks(resourcesTestProject, head, fakegithub.CheckRun{
			ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID,
		})
		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: head, HeadBranch: "train/main/run-level-self", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/7102",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "in_progress", Labels: []string{"self-hosted", "linux"},
		})
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesCheckingSegment(t, f, status, id)
		resourcesRequireSelfHosted(t, status, "linux", 2, 0, 1, 1)

		f.GitHub().SetRunners(resourcesTestProject, resourcesRunners(
			resourcesRunnerSpec{pool: "linux", busy: true},
			resourcesRunnerSpec{pool: "linux", busy: false},
		)...)
		resourcesAdvanceForRefresh(t, f, interval)
		resourcesTick(t, f, ctx, "main")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesCheckingSegment(t, f, status, id)
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 0, 1)

		f.GitHub().SetWorkflowRuns(resourcesTestProject, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
			HeadSHA: head, HeadBranch: "train/main/run-level-self", CheckSuiteID: suiteID, RunAttempt: 1,
			PullRequests: []int{pr}, URL: "https://example.test/runs/7102",
		})
		f.GitHub().SetJobs(resourcesTestProject, runID, fakegithub.Job{
			ID: jobID, RunID: runID, Name: "unit", Status: "completed", Conclusion: "success", Labels: []string{"self-hosted", "linux"},
		})
		resourcesTick(t, f, ctx, "main")
		f.RequireState(id, "landed")
		status = resourcesStatus(t, f, ctx, "main")
		resourcesRequireSelfHosted(t, status, "linux", 2, 1, 0, 1)
	})
}
