package train

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

func wi6TrainConfig(allowed []string, maxConcurrentJobs int) testkit.Option {
	return testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = trainL2PollInterval
		c.AllowedTargets = append([]string(nil), allowed...)
		if maxConcurrentJobs > 0 {
			limit := maxConcurrentJobs
			c.MaxConcurrentJobs = &limit
		}
	})
}

func wi6PushBranchFrom(t *testing.T, f *trainL2Fixture, project, branch, base string, files map[string]string) string {
	t.Helper()
	p := f.ProjectState(project)
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("train l2: creating branch %q from %s in project %q: %v", branch, base, project, err)
	}
	head := p.Repo.Commit(clone, files)
	p.Repo.Push(clone, branch)
	if got, ok := p.Repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("train l2: project %q remote branch %q = %q, %v, want pushed head %s", project, branch, got, ok, head)
	}
	return head
}

func wi6SubmitSegment(t *testing.T, f *trainL2Fixture, branch, head, base, tag string) int64 {
	t.Helper()
	response := f.Submit(f.Project, map[string]any{
		"target":       f.Target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": "tester",
	})
	response.RequireOK(t)
	submit := trainL2DecodeJSON[trainsvc.SubmitResponse](t, response.Body, "train.submit")
	if submit.SegmentID <= 0 {
		t.Fatalf("train l2: submit segment id = %d, want positive", submit.SegmentID)
	}
	return submit.SegmentID
}

func wi6FindSegment(t *testing.T, status trainsvc.StatusResponse, id int64) trainsvc.SegmentStatus {
	t.Helper()
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("train l2: segment %d not found in status %+v", id, status)
	return trainsvc.SegmentStatus{}
}

func wi6Config(t *testing.T, f *trainL2Fixture) trainsvc.ConfigResponse {
	t.Helper()
	response := f.HTTP.Get("/api/v1/trains/config")
	response.RequireOK(t)
	return trainL2DecodeJSON[trainsvc.ConfigResponse](t, response.Body, "train.config")
}

func wi6RequireStrings(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("train l2: strings = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("train l2: strings = %v, want %v", got, want)
		}
	}
}

func wi6RequireIntPtr(t *testing.T, value *int, want int, label string) {
	t.Helper()
	if value == nil || *value != want {
		got := "null"
		if value != nil {
			got = strconv.Itoa(*value)
		}
		t.Fatalf("train l2: %s = %s, want %d", label, got, want)
	}
}

func wi6RequireDisallowedStatus(t *testing.T, response *trainL2Response, target string, allowed []string) {
	t.Helper()
	document := response.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)
	if got := document.Ext["target"]; got != target {
		t.Fatalf("train l2: status(%s) problem target = %#v, want %q", target, got, target)
	}
	rawAllowed, ok := document.Ext["allowed_targets"].([]any)
	if !ok {
		t.Fatalf("train l2: status(%s) problem allowed_targets = %#v, want array", target, document.Ext["allowed_targets"])
	}
	gotAllowed := make([]string, 0, len(rawAllowed))
	for _, item := range rawAllowed {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("train l2: status(%s) problem allowed_targets item = %#v, want string", target, item)
		}
		gotAllowed = append(gotAllowed, text)
	}
	wi6RequireStrings(t, gotAllowed, allowed)
}

func wi6TargetCount(t *testing.T, f *trainL2Fixture, target string) int64 {
	t.Helper()
	var count int64
	if err := f.H.DB().Raw("SELECT COUNT(*) FROM train_targets WHERE target = ?", target).Scan(&count).Error; err != nil {
		t.Fatalf("train l2: counting target %q rows: %v", target, err)
	}
	return count
}

// TestConfigReload checks config changes take effect only after Restart while
// existing targets and queued segments survive, and the old rules stay active
// until then.
func TestConfigReload(t *testing.T) {
	f := startTrainFixture(t, wi6TrainConfig([]string{trainL2Target}, 1))
	base := f.PrepareTarget(f.Project, f.Target)

	integHead, _ := f.CreateBranch(f.Project, f.Target, "integ/one", map[string]string{"integ/one.txt": "one\n"})
	disallowed := f.HTTP.Get(trainL2TargetPath("integ/one", "/status"))
	wi6RequireDisallowedStatus(t, disallowed, "integ/one", []string{trainL2Target})
	if count := wi6TargetCount(t, f, "integ/one"); count != 0 {
		t.Fatalf("train l2: rejected target rows = %d, want 0", count)
	}

	const (
		branch1 = "train/main/cfg-1"
		branch2 = "train/main/cfg-2"
	)
	head1, segmentBase := f.CreateSegmentBranch(f.Project, f.Target, branch1, map[string]string{"cfg/1.txt": "one\n"})
	if segmentBase != base {
		t.Fatalf("train l2: first segment base = %q, want %q", segmentBase, base)
	}
	head2 := wi6PushBranchFrom(t, f, f.Project, branch2, head1, map[string]string{"cfg/2.txt": "two\n"})
	id1 := wi6SubmitSegment(t, f, branch1, head1, base, "cfg-1")
	id2 := wi6SubmitSegment(t, f, branch2, head2, head1, "cfg-2")
	f.Sync()

	status := f.Status(f.Project, f.Target)
	segment1 := wi6FindSegment(t, status, id1)
	segment2 := wi6FindSegment(t, status, id2)
	if segment1.State != "checking" || segment1.CheckPR == nil {
		t.Fatalf("train l2: segment 1 = %+v, want checking with check request", segment1)
	}
	if segment2.State != "accepted" || segment2.BlockedBy != "resources" {
		t.Fatalf("train l2: segment 2 = %+v, want accepted blocked by resources", segment2)
	}
	hosted, ok := status.Resources["hosted"]
	if !ok {
		t.Fatalf("train l2: status resources = %+v, missing hosted pool", status.Resources)
	}
	if hosted.Pending != 1 || hosted.Available == nil || *hosted.Available != 0 {
		t.Fatalf("train l2: hosted resources = %+v, want pending 1 available 0", hosted)
	}

	initialConfig := wi6Config(t, f)
	wi6RequireStrings(t, initialConfig.AllowedTargets, []string{trainL2Target})
	wi6RequireIntPtr(t, initialConfig.MaxConcurrentJobs, 1, "initial max_concurrent_jobs")

	disallowed = f.HTTP.Get(trainL2TargetPath("integ/one", "/status"))
	wi6RequireDisallowedStatus(t, disallowed, "integ/one", []string{trainL2Target})
	beforeRestartConfig := wi6Config(t, f)
	wi6RequireStrings(t, beforeRestartConfig.AllowedTargets, []string{trainL2Target})
	wi6RequireIntPtr(t, beforeRestartConfig.MaxConcurrentJobs, 1, "max_concurrent_jobs before Restart")
	f.Sync()
	status = f.Status(f.Project, f.Target)
	if got := wi6FindSegment(t, status, id1); got.State != "checking" {
		t.Fatalf("train l2: segment 1 state before Restart = %q, want checking", got.State)
	}
	if got := wi6FindSegment(t, status, id2); got.State != "accepted" || got.BlockedBy != "resources" {
		t.Fatalf("train l2: segment 2 before Restart = %+v, want accepted blocked by resources", got)
	}

	f.H.Restart(wi6TrainConfig([]string{trainL2Target, "integ/*"}, 2))

	afterRestartConfig := wi6Config(t, f)
	wi6RequireStrings(t, afterRestartConfig.AllowedTargets, []string{trainL2Target, "integ/*"})
	wi6RequireIntPtr(t, afterRestartConfig.MaxConcurrentJobs, 2, "max_concurrent_jobs after Restart")

	integResponse := f.HTTP.Get(trainL2TargetPath("integ/one", "/status"))
	integResponse.RequireOK(t)
	integStatus := trainL2DecodeJSON[trainsvc.StatusResponse](t, integResponse.Body, "integ status after Restart")
	if integStatus.Target != "integ/one" || integStatus.TargetHead != integHead || integStatus.NextBase != integHead {
		t.Fatalf("train l2: integ status = target %q target_head %q next_base %q, want integ/one %q %q",
			integStatus.Target, integStatus.TargetHead, integStatus.NextBase, integHead, integHead)
	}
	if count := wi6TargetCount(t, f, "integ/one"); count != 1 {
		t.Fatalf("train l2: registered target rows after Restart = %d, want 1", count)
	}

	f.Sync()
	status = f.Status(f.Project, f.Target)
	if got := wi6FindSegment(t, status, id1); got.State != "checking" {
		t.Fatalf("train l2: segment 1 state after Restart = %q, want checking", got.State)
	}
	segment2 = wi6FindSegment(t, status, id2)
	if segment2.State != "checking" || segment2.CheckPR == nil {
		t.Fatalf("train l2: segment 2 after Restart = %+v, want checking with check request", segment2)
	}
	hosted, ok = status.Resources["hosted"]
	if !ok || hosted.Pending != 2 || hosted.Available == nil || *hosted.Available != 0 {
		t.Fatalf("train l2: hosted resources after Restart = %+v, want pending 2 available 0", status.Resources["hosted"])
	}
}
