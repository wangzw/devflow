package train

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

type resourcesL2HTTPResult struct {
	status int
	body   []byte
	err    error
}

type resourcesL2Usage struct {
	heapAlloc uint64
	fds       int
}

func resourcesL2IntPtr(value int) *int {
	return &value
}

func resourcesL2CreateTargetBranches(t *testing.T, h *testkit.Harness, targets ...string) {
	t.Helper()
	repo := h.Repo(l2TrainProject)
	head := repo.RemoteHeads()["main"]
	if head == "" {
		t.Fatal("main remote head is empty before target setup")
	}
	for _, target := range targets {
		if target == "main" {
			continue
		}
		if _, err := repo.Git(repo.Path(), "branch", target, head); err != nil {
			t.Fatalf("creating target branch %s: %v", target, err)
		}
		repo.Push(repo.Path(), target)
	}
}

func resourcesL2Status(t *testing.T, h *testkit.Harness, target string) trainapi.StatusResponse {
	t.Helper()
	res := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath(target, "/status"), "")
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status(%s) status = %d, body=%s", target, res.status, res.body)
	}
	var status trainapi.StatusResponse
	if err := json.Unmarshal(res.body, &status); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	if status.Target != target {
		t.Fatalf("train.status target = %q, want %q", status.Target, target)
	}
	return status
}

func resourcesL2PrepareTargets(t *testing.T, h *testkit.Harness, targets ...string) string {
	t.Helper()
	base := ""
	for _, target := range targets {
		view := resourcesL2Status(t, h, target)
		if base == "" {
			base = view.TargetHead
		}
		if view.TargetHead != base {
			t.Fatalf("target %s head = %q, want shared base %q", target, view.TargetHead, base)
		}
		h.GitHub().SetProtection(l2TrainProject, target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		h.GitHub().SetChecks(l2TrainProject, base, fakegithub.CheckRun{
			ID: 900001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 900002,
		})
		l2TrainSync(t, h, target)
		if got := resourcesL2Status(t, h, target).TargetHead; got != base {
			t.Fatalf("target %s head after sync = %q, want %q", target, got, base)
		}
	}
	if base == "" {
		t.Fatal("resourcesL2PrepareTargets requires at least one target")
	}
	return base
}

func resourcesL2SubmitBody(target, branch, head, base, mode, reason string) map[string]any {
	body := map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          "resources",
		"requested_by": "session-resources",
	}
	if mode != "" {
		body["mode"] = mode
	}
	if reason != "" {
		body["reason"] = reason
	}
	return body
}

func resourcesL2Submit(t *testing.T, h *testkit.Harness, target, branch, head, base, mode, reason string) trainapi.SubmitResponse {
	t.Helper()
	status, _, body := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit",
		resourcesL2SubmitBody(target, branch, head, base, mode, reason))
	if status != http.StatusOK {
		t.Fatalf("POST train.submit(%s/%s) status = %d, body=%s", target, branch, status, body)
	}
	var resp trainapi.SubmitResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decoding train.submit response %s: %v", body, err)
	}
	if resp.State != "accepted" {
		t.Fatalf("submit %s/%s state = %q, want accepted; body=%s", target, branch, resp.State, body)
	}
	return resp
}

func resourcesL2Concurrent(t *testing.T, count int, fn func(index int) resourcesL2HTTPResult) []resourcesL2HTTPResult {
	t.Helper()
	results := make([]resourcesL2HTTPResult, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = fn(index)
		}(i)
	}
	close(start)
	wg.Wait()
	return results
}

func resourcesL2Send(h *testkit.Harness, method, path, body string) l2TrainHTTPResult {
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	return l2TrainSend(ctx, method, h.URL()+l2TrainPathWithProject(path), body)
}

func resourcesL2Segment(t *testing.T, status trainapi.StatusResponse, id int64) trainapi.SegmentStatus {
	t.Helper()
	for _, seg := range status.Segments {
		if seg.SegmentID == id {
			return seg
		}
	}
	t.Fatalf("segment %d not found in status %+v", id, status)
	return trainapi.SegmentStatus{}
}

func resourcesL2RequireIntPtr(t *testing.T, what string, got *int, want int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", what, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", what, *got, want)
	}
}

func resourcesL2RequireHosted(t *testing.T, status trainapi.StatusResponse, max, inProgress, pending, available int) {
	t.Helper()
	res, ok := status.Resources["hosted"]
	if !ok {
		t.Fatalf("status %s resources missing hosted pool: %+v", status.Target, status.Resources)
	}
	resourcesL2RequireIntPtr(t, "hosted.max_concurrent_jobs", res.MaxConcurrentJobs, max)
	resourcesL2RequireIntPtr(t, "hosted.in_progress", res.InProgress, inProgress)
	if res.Pending != pending {
		t.Fatalf("hosted.pending = %d, want %d", res.Pending, pending)
	}
	resourcesL2RequireIntPtr(t, "hosted.available", res.Available, available)
}

func resourcesL2RequireSelfHosted(t *testing.T, status trainapi.StatusResponse, pool string, online, busy, pending, available int) {
	t.Helper()
	res, ok := status.Resources[pool]
	if !ok {
		t.Fatalf("status %s resources missing pool %q: %+v", status.Target, pool, status.Resources)
	}
	resourcesL2RequireIntPtr(t, pool+".online", res.Online, online)
	resourcesL2RequireIntPtr(t, pool+".busy", res.Busy, busy)
	if res.Pending != pending {
		t.Fatalf("%s.pending = %d, want %d", pool, res.Pending, pending)
	}
	resourcesL2RequireIntPtr(t, pool+".available", res.Available, available)
}

func resourcesL2RequireBlocked(t *testing.T, seg trainapi.SegmentStatus, blockedBy, detail string) {
	t.Helper()
	if seg.BlockedBy != blockedBy {
		t.Fatalf("segment %d blocked_by = %q, want %q", seg.SegmentID, seg.BlockedBy, blockedBy)
	}
	if detail == "" {
		return
	}
	if seg.BlockedDetail == nil {
		t.Fatalf("segment %d blocked_detail = nil, want %q", seg.SegmentID, detail)
	}
	if *seg.BlockedDetail != detail {
		t.Fatalf("segment %d blocked_detail = %q, want %q", seg.SegmentID, *seg.BlockedDetail, detail)
	}
}

func resourcesL2Cancel(t *testing.T, h *testkit.Harness, id int64) trainapi.CancelResponse {
	t.Helper()
	path := fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id)
	status, _, body := l2TrainDoJSON(t, h, http.MethodPost, path,
		map[string]any{"reason": "release capacity", "requested_by": "session-resources"})
	if status != http.StatusOK {
		t.Fatalf("POST train.cancel(%d) status = %d, body=%s", id, status, body)
	}
	var resp trainapi.CancelResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decoding train.cancel response %s: %v", body, err)
	}
	h.WaitTrainIdle()
	l2TrainWaitSegmentState(t, h, id, "voided")
	return resp
}

func resourcesL2Pause(t *testing.T, h *testkit.Harness, target, reason string) trainapi.PauseResponse {
	t.Helper()
	status, _, body := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath(target, "/pause"),
		map[string]any{"reason": reason, "requested_by": "ops"})
	if status != http.StatusOK {
		t.Fatalf("POST train.pause(%s) status = %d, body=%s", target, status, body)
	}
	var resp trainapi.PauseResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decoding train.pause response %s: %v", body, err)
	}
	h.WaitTrainIdle()
	return resp
}

func resourcesL2Resume(t *testing.T, h *testkit.Harness, target string) trainapi.ResumeResponse {
	t.Helper()
	status, _, body := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath(target, "/resume"),
		map[string]any{"requested_by": "ops"})
	if status != http.StatusOK {
		t.Fatalf("POST train.resume(%s) status = %d, body=%s", target, status, body)
	}
	var resp trainapi.ResumeResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decoding train.resume response %s: %v", body, err)
	}
	h.WaitTrainIdle()
	return resp
}

// TestResourcesMultiTargetContention checks concurrent cross-target requests
// never oversell and releasing capacity starts the waiting target.
func TestResourcesMultiTargetContention(t *testing.T) {
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.AllowedTargets = []string{"main", "integ", "hold"}
			c.MaxConcurrentJobs = resourcesL2IntPtr(1)
		}
		env.beforeStart = func(h *testkit.Harness) {
			resourcesL2CreateTargetBranches(t, h, "integ", "hold")
		}
	})
	base := resourcesL2PrepareTargets(t, h, "main", "integ", "hold")

	holdBranch := "train/hold/res-l2-hold"
	holdHead := l2TrainCreateBranch(t, h, holdBranch, base, map[string]string{"resources/hold.txt": "l2-hold\n"})
	hold := resourcesL2Submit(t, h, "hold", holdBranch, holdHead, base, "", "")
	l2TrainWaitCheckingWithPR(t, h, "hold", hold.SegmentID)
	holdSeg := resourcesL2Segment(t, resourcesL2Status(t, h, "hold"), hold.SegmentID)
	if holdSeg.State != "checking" || holdSeg.CheckPR == nil {
		t.Fatalf("hold segment = %+v, want checking with check_pr", holdSeg)
	}

	mainBranch := "train/main/res-l2-main"
	mainHead := l2TrainCreateBranch(t, h, mainBranch, base, map[string]string{"resources/main.txt": "l2-main\n"})
	integBranch := "train/integ/res-l2-integ"
	integHead := l2TrainCreateBranch(t, h, integBranch, base, map[string]string{"resources/integ.txt": "l2-integ\n"})

	submissions := []map[string]any{
		resourcesL2SubmitBody("main", mainBranch, mainHead, base, "", ""),
		resourcesL2SubmitBody("integ", integBranch, integHead, base, "", ""),
	}
	bodies := make([]string, len(submissions))
	for index, payload := range submissions {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encoding concurrent submit %d: %v", index, err)
		}
		bodies[index] = string(encoded)
	}
	results := resourcesL2Concurrent(t, len(submissions), func(index int) resourcesL2HTTPResult {
		res := resourcesL2Send(h, http.MethodPost, "/api/v1/trains/submit", bodies[index])
		return resourcesL2HTTPResult{status: res.status, body: res.body, err: res.err}
	})
	segmentIDs := make([]int64, len(results))
	for index, result := range results {
		if result.err != nil {
			t.Fatalf("concurrent submit %d: %v", index, result.err)
		}
		if result.status != http.StatusOK {
			t.Fatalf("concurrent submit %d status = %d, want 200, body=%s", index, result.status, result.body)
		}
		var resp trainapi.SubmitResponse
		if err := json.Unmarshal(result.body, &resp); err != nil {
			t.Fatalf("decoding submit %d response %s: %v", index, result.body, err)
		}
		if resp.State != "accepted" {
			t.Fatalf("submit %d state = %q, want accepted", index, resp.State)
		}
		segmentIDs[index] = resp.SegmentID
	}
	h.WaitTrainIdle()
	resourcesL2Cancel(t, h, hold.SegmentID)

	targets := []string{"main", "integ"}
	syncResults := resourcesL2Concurrent(t, len(targets), func(index int) resourcesL2HTTPResult {
		res := resourcesL2Send(h, http.MethodPost, l2TrainTargetPath(targets[index], "/sync"), "")
		return resourcesL2HTTPResult{status: res.status, body: res.body, err: res.err}
	})
	for index, result := range syncResults {
		if result.err != nil {
			t.Fatalf("concurrent sync %d: %v", index, result.err)
		}
		if result.status != http.StatusOK {
			t.Fatalf("concurrent sync %d status = %d, want 200, body=%s", index, result.status, result.body)
		}
	}
	h.WaitTrainIdle()

	statuses := map[string]trainapi.StatusResponse{}
	for _, target := range targets {
		status := resourcesL2Status(t, h, target)
		if len(status.Segments) != 1 {
			t.Fatalf("target %s open segments = %+v, want 1", target, status.Segments)
		}
		statuses[target] = status
		resourcesL2RequireHosted(t, status, 1, 0, 1, 0)
	}
	segmentByTarget := map[string]trainapi.SegmentStatus{
		"main":  resourcesL2Segment(t, statuses["main"], segmentIDs[0]),
		"integ": resourcesL2Segment(t, statuses["integ"], segmentIDs[1]),
	}
	var winnerTarget, loserTarget string
	for _, target := range targets {
		seg := segmentByTarget[target]
		switch seg.State {
		case "checking":
			if winnerTarget != "" {
				t.Fatalf("both targets started checking: %s and %s", winnerTarget, target)
			}
			if seg.CheckPR == nil {
				t.Fatalf("checking segment %d has nil check_pr", seg.SegmentID)
			}
			winnerTarget = target
		case "accepted":
			if loserTarget != "" {
				t.Fatalf("both targets stayed accepted: %s and %s", loserTarget, target)
			}
			resourcesL2RequireBlocked(t, seg, "resources", "pool=hosted demand=1 available=0")
			loserTarget = target
		default:
			t.Fatalf("segment %d state = %q, want checking or accepted", seg.SegmentID, seg.State)
		}
	}
	if winnerTarget == "" || loserTarget == "" {
		t.Fatalf("segment states winner=%q loser=%q, want one checking and one accepted", winnerTarget, loserTarget)
	}
	if !segmentByTarget["main"].AcceptedAt.Equal(segmentByTarget["integ"].AcceptedAt) {
		t.Fatalf("accepted_at differ: main=%s integ=%s, want equal virtual time",
			segmentByTarget["main"].AcceptedAt, segmentByTarget["integ"].AcceptedAt)
	}
	if winnerTarget != "integ" {
		t.Fatalf("winner target = %q, want integ by target tie-break at equal accepted_at", winnerTarget)
	}
	winnerID := segmentByTarget[winnerTarget].SegmentID
	loserID := segmentByTarget[loserTarget].SegmentID

	cancelled := resourcesL2Cancel(t, h, winnerID)
	if len(cancelled.VoidedSegments) != 1 || cancelled.VoidedSegments[0] != winnerID {
		t.Fatalf("cancel %d voided_segments = %v, want [%d]", winnerID, cancelled.VoidedSegments, winnerID)
	}
	releasedStatus := resourcesL2Status(t, h, loserTarget)
	resourcesL2RequireHosted(t, releasedStatus, 1, 0, 0, 1)
	releasedSeg := resourcesL2Segment(t, releasedStatus, loserID)
	if releasedSeg.State != "accepted" {
		t.Fatalf("loser segment state after release = %q, want accepted", releasedSeg.State)
	}

	l2TrainSync(t, h, loserTarget)
	finalStatus := resourcesL2Status(t, h, loserTarget)
	resourcesL2RequireHosted(t, finalStatus, 1, 0, 1, 0)
	finalSeg := resourcesL2Segment(t, finalStatus, loserID)
	if finalSeg.State != "checking" || finalSeg.CheckPR == nil {
		t.Fatalf("loser segment after capacity release = %+v, want checking with check_pr", finalSeg)
	}
}

// TestResourcesAdmissionOrdering checks urgent segments start first, then
// earlier accepted_at, with pause and resume gating.
func TestResourcesAdmissionOrdering(t *testing.T) {
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.AllowedTargets = []string{"main", "alpha", "beta", "hold"}
			c.MaxConcurrentJobs = resourcesL2IntPtr(1)
		}
		env.beforeStart = func(h *testkit.Harness) {
			resourcesL2CreateTargetBranches(t, h, "alpha", "beta", "hold")
		}
	})
	base := resourcesL2PrepareTargets(t, h, "main", "alpha", "beta", "hold")

	holdBranch := "train/hold/res-l2-order-hold"
	holdHead := l2TrainCreateBranch(t, h, holdBranch, base, map[string]string{"resources/order-hold.txt": "order-hold\n"})
	hold := resourcesL2Submit(t, h, "hold", holdBranch, holdHead, base, "", "")
	l2TrainWaitCheckingWithPR(t, h, "hold", hold.SegmentID)
	holdSeg := resourcesL2Segment(t, resourcesL2Status(t, h, "hold"), hold.SegmentID)
	if holdSeg.State != "checking" || holdSeg.CheckPR == nil {
		t.Fatalf("hold segment = %+v, want checking with check_pr", holdSeg)
	}

	branchA := "train/main/res-l2-order-a"
	headA := l2TrainCreateBranch(t, h, branchA, base, map[string]string{"resources/order-a.txt": "order-a\n"})
	branchU := "train/alpha/res-l2-order-u"
	headU := l2TrainCreateBranch(t, h, branchU, base, map[string]string{"resources/order-u.txt": "order-u\n"})
	branchC := "train/beta/res-l2-order-c"
	headC := l2TrainCreateBranch(t, h, branchC, base, map[string]string{"resources/order-c.txt": "order-c\n"})

	respA := resourcesL2Submit(t, h, "main", branchA, headA, base, "", "")
	h.Clock().Advance(time.Second)
	respU := resourcesL2Submit(t, h, "alpha", branchU, headU, base, "urgent", "urgent fix")
	h.Clock().Advance(time.Second)
	respC := resourcesL2Submit(t, h, "beta", branchC, headC, base, "", "")
	h.WaitTrainIdle()
	resourcesL2Cancel(t, h, hold.SegmentID)

	acceptedA := resourcesL2Segment(t, resourcesL2Status(t, h, "main"), respA.SegmentID).AcceptedAt
	acceptedU := resourcesL2Segment(t, resourcesL2Status(t, h, "alpha"), respU.SegmentID).AcceptedAt
	acceptedC := resourcesL2Segment(t, resourcesL2Status(t, h, "beta"), respC.SegmentID).AcceptedAt
	if !acceptedA.Before(acceptedU) || !acceptedU.Before(acceptedC) {
		t.Fatalf("accepted_at order = A:%s U:%s C:%s, want strictly increasing", acceptedA, acceptedU, acceptedC)
	}

	paused := resourcesL2Pause(t, h, "beta", "maintenance")
	if paused.State != "paused" {
		t.Fatalf("pause state = %q, want paused", paused.State)
	}

	l2TrainSync(t, h, "main")
	statusA := resourcesL2Status(t, h, "main")
	statusU := resourcesL2Status(t, h, "alpha")
	statusC := resourcesL2Status(t, h, "beta")
	segU := resourcesL2Segment(t, statusU, respU.SegmentID)
	if segU.State != "checking" || segU.CheckPR == nil {
		t.Fatalf("urgent segment = %+v, want checking with check_pr", segU)
	}
	segA := resourcesL2Segment(t, statusA, respA.SegmentID)
	resourcesL2RequireBlocked(t, segA, "resources", "pool=hosted demand=1 available=0")
	segC := resourcesL2Segment(t, statusC, respC.SegmentID)
	resourcesL2RequireBlocked(t, segC, "paused", "")
	resourcesL2RequireHosted(t, statusA, 1, 0, 1, 0)
	resourcesL2RequireHosted(t, statusU, 1, 0, 1, 0)

	resumed := resourcesL2Resume(t, h, "beta")
	if resumed.State != "running" {
		t.Fatalf("resume state = %q, want running", resumed.State)
	}
	l2TrainSync(t, h, "main")
	statusC = resourcesL2Status(t, h, "beta")
	if statusC.Paused.Paused {
		t.Fatal("beta target is still paused after resume")
	}
	segC = resourcesL2Segment(t, statusC, respC.SegmentID)
	resourcesL2RequireBlocked(t, segC, "resources", "pool=hosted demand=1 available=0")
	segA = resourcesL2Segment(t, resourcesL2Status(t, h, "main"), respA.SegmentID)
	if segA.State != "accepted" {
		t.Fatalf("main segment state = %q, want accepted while urgent occupies capacity", segA.State)
	}

	cancelledU := resourcesL2Cancel(t, h, respU.SegmentID)
	if len(cancelledU.VoidedSegments) != 1 || cancelledU.VoidedSegments[0] != respU.SegmentID {
		t.Fatalf("cancel urgent voided_segments = %v, want [%d]", cancelledU.VoidedSegments, respU.SegmentID)
	}
	l2TrainSync(t, h, "main")
	statusA = resourcesL2Status(t, h, "main")
	statusC = resourcesL2Status(t, h, "beta")
	segA = resourcesL2Segment(t, statusA, respA.SegmentID)
	if segA.State != "checking" || segA.CheckPR == nil {
		t.Fatalf("earlier normal segment = %+v, want checking after urgent release", segA)
	}
	segC = resourcesL2Segment(t, statusC, respC.SegmentID)
	resourcesL2RequireBlocked(t, segC, "resources", "pool=hosted demand=1 available=0")
	resourcesL2RequireHosted(t, statusA, 1, 0, 1, 0)

	resourcesL2Cancel(t, h, respA.SegmentID)
	l2TrainSync(t, h, "main")
	statusC = resourcesL2Status(t, h, "beta")
	segC = resourcesL2Segment(t, statusC, respC.SegmentID)
	if segC.State != "checking" || segC.CheckPR == nil {
		t.Fatalf("later normal segment = %+v, want checking after earlier release", segC)
	}
	resourcesL2RequireHosted(t, statusC, 1, 0, 1, 0)
}

// TestResourcesSelfHostedCapacity checks scripted self-hosted runners drive
// capacity accounting, contention detail and multi-label pool conflicts.
func TestResourcesSelfHostedCapacity(t *testing.T) {
	t.Run("capacity contention and release", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) {
				c.AllowedTargets = []string{"main", "integ"}
				c.SelfHostedLabels = []string{"linux", "gpu"}
			}
			env.beforeStart = func(h *testkit.Harness) {
				resourcesL2CreateTargetBranches(t, h, "integ")
				h.GitHub().SetRunners(l2TrainProject,
					fakegithub.Runner{ID: 1, Name: "linux-busy", Status: "online", Busy: true, Labels: []string{"self-hosted", "linux"}},
					fakegithub.Runner{ID: 2, Name: "linux-idle", Status: "online", Busy: false, Labels: []string{"self-hosted", "linux"}},
					fakegithub.Runner{ID: 3, Name: "gpu-idle", Status: "online", Busy: false, Labels: []string{"self-hosted", "gpu"}},
				)
			}
		})
		base := resourcesL2PrepareTargets(t, h, "main", "integ")
		status := resourcesL2Status(t, h, "main")
		resourcesL2RequireSelfHosted(t, status, "linux", 2, 1, 0, 1)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 0, 1)

		branchA := "train/main/res-l2-sh-a"
		headA := l2TrainCreateBranch(t, h, branchA, base, map[string]string{"resources/sh-a.txt": "sh-a\n"})
		respA := resourcesL2Submit(t, h, "main", branchA, headA, base, "", "")
		l2TrainWaitCheckingWithPR(t, h, "main", respA.SegmentID)
		status = resourcesL2Status(t, h, "main")
		resourcesL2RequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 1, 0)

		branchB := "train/integ/res-l2-sh-b"
		headB := l2TrainCreateBranch(t, h, branchB, base, map[string]string{"resources/sh-b.txt": "sh-b\n"})
		respB := resourcesL2Submit(t, h, "integ", branchB, headB, base, "", "")
		l2TrainSync(t, h, "integ")
		status = resourcesL2Status(t, h, "integ")
		segB := resourcesL2Segment(t, status, respB.SegmentID)
		resourcesL2RequireBlocked(t, segB, "resources", "pool=gpu demand=1 available=0")
		resourcesL2RequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 1, 0)

		resourcesL2Cancel(t, h, respA.SegmentID)
		l2TrainSync(t, h, "integ")
		l2TrainWaitCheckingWithPR(t, h, "integ", respB.SegmentID)
		status = resourcesL2Status(t, h, "integ")
		resourcesL2RequireSelfHosted(t, status, "linux", 2, 1, 1, 0)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 1, 0)
	})

	t.Run("runner multi-label conflict blocks admission", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) {
				c.AllowedTargets = []string{"main"}
				c.SelfHostedLabels = []string{"linux", "gpu"}
			}
			env.beforeStart = func(h *testkit.Harness) {
				h.Repo(l2TrainProject)
				h.GitHub().SetRunners(l2TrainProject, fakegithub.Runner{
					ID: 1, Name: "runner-shared", Status: "online", Busy: false,
					Labels: []string{"self-hosted", "linux", "gpu"},
				})
			}
		})
		base := l2TrainPrepareTarget(t, h, "main")
		status := resourcesL2Status(t, h, "main")
		resourcesL2RequireSelfHosted(t, status, "linux", 1, 0, 0, 1)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 0, 1)

		branch := "train/main/res-l2-sh-conflict"
		head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"resources/sh-conflict.txt": "conflict\n"})
		resp := resourcesL2Submit(t, h, "main", branch, head, base, "", "")
		l2TrainSync(t, h, "main")
		status = resourcesL2Status(t, h, "main")
		seg := resourcesL2Segment(t, status, resp.SegmentID)
		resourcesL2RequireBlocked(t, seg, "resources", "pool_conflict")
		if seg.CheckPR != nil {
			t.Fatalf("segment %d check_pr = %d, want nil while pool conflicted", seg.SegmentID, *seg.CheckPR)
		}
		resourcesL2RequireSelfHosted(t, status, "linux", 1, 0, 0, 1)
		resourcesL2RequireSelfHosted(t, status, "gpu", 1, 0, 0, 1)
	})
}

func resourcesL2ProjectDo(t *testing.T, h *testkit.Harness, project, method, path, body string) l2TrainHTTPResult {
	t.Helper()
	parsed, err := url.Parse(path)
	if err != nil {
		t.Fatalf("parsing train path %q: %v", path, err)
	}
	query := parsed.Query()
	query.Set("project", project)
	parsed.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	return l2TrainSend(ctx, method, h.URL()+parsed.String(), body)
}

func resourcesL2ProjectStatus(t *testing.T, h *testkit.Harness, project, target string) trainapi.StatusResponse {
	t.Helper()
	res := resourcesL2ProjectDo(t, h, project, http.MethodGet, l2TrainTargetPath(target, "/status"), "")
	if res.err != nil {
		t.Fatalf("GET train.status(%s,%s): %v", project, target, res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status(%s,%s) status = %d, body=%s", project, target, res.status, res.body)
	}
	var status trainapi.StatusResponse
	if err := json.Unmarshal(res.body, &status); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	if status.Target != target {
		t.Fatalf("train.status target = %q, want %q", status.Target, target)
	}
	return status
}

func resourcesL2ProjectSubmit(t *testing.T, h *testkit.Harness, project, target, branch, head, base string) trainapi.SubmitResponse {
	t.Helper()
	payload := resourcesL2SubmitBody(target, branch, head, base, "", "")
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encoding train.submit(%s): %v", project, err)
	}
	res := resourcesL2ProjectDo(t, h, project, http.MethodPost, "/api/v1/trains/submit", string(encoded))
	if res.err != nil {
		t.Fatalf("POST train.submit(%s): %v", project, res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("POST train.submit(%s) status = %d, body=%s", project, res.status, res.body)
	}
	var resp trainapi.SubmitResponse
	if err := json.Unmarshal(res.body, &resp); err != nil {
		t.Fatalf("decoding train.submit response %s: %v", res.body, err)
	}
	if resp.State != "accepted" {
		t.Fatalf("submit %s/%s state = %q, want accepted; body=%s", project, target, resp.State, res.body)
	}
	return resp
}

func resourcesL2PrepareProjectTarget(t *testing.T, h *testkit.Harness, project, target string) string {
	t.Helper()
	base := resourcesL2ProjectStatus(t, h, project, target).TargetHead
	if base == "" {
		t.Fatalf("project %s target %s has an empty head after registration", project, target)
	}
	h.GitHub().SetProtection(project, target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	h.GitHub().SetChecks(project, base, fakegithub.CheckRun{
		ID: 900001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 900002,
	})
	h.SyncTrain(project, target)
	return base
}

func resourcesL2CreateProjectBranch(t *testing.T, h *testkit.Harness, project, branch, base string, files map[string]string) string {
	t.Helper()
	h.WaitTrainIdle()
	repo := h.Repo(project)
	dir := repo.Path()
	if _, err := repo.Git(dir, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("project %s creating branch %s at %s: %v", project, branch, base, err)
	}
	head := repo.Commit(dir, files)
	repo.Push(dir, branch)
	if got := repo.RemoteHeads()[branch]; got != head {
		t.Fatalf("project %s remote branch %s head = %q, want pushed head %s", project, branch, got, head)
	}
	return head
}

// TestResourcesProjectIsolation checks capacity reservations stay scoped to
// one project and another project still starts its segment.
func TestResourcesProjectIsolation(t *testing.T) {
	const otherProject = "example/other"
	h := testkit.NewHarness(t,
		testkit.WithTimeout(l2TrainHangTimeout),
		testkit.WithTrain(),
		testkit.WithWritableProjects(l2TrainProject, otherProject),
		testkit.WithTrainConfig(func(c *trainapi.Config) {
			c.AllowedTargets = []string{"main"}
			c.MaxConcurrentJobs = resourcesL2IntPtr(1)
			c.PollInterval = l2TrainIdleInterval
			c.CleanupInterval = l2TrainIdleInterval
		}),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = l2TrainIdleInterval
			c.Reconcile.Interval = l2TrainIdleInterval
		}),
	)
	h.Start()
	h.Register(l2TrainProject, "main")
	h.Register(otherProject, "main")
	baseA := resourcesL2PrepareProjectTarget(t, h, l2TrainProject, "main")
	baseB := resourcesL2PrepareProjectTarget(t, h, otherProject, "main")

	branchA1 := "train/main/res-l2-isolation-a1"
	headA1 := resourcesL2CreateProjectBranch(t, h, l2TrainProject, branchA1, baseA, map[string]string{"resources/isolation-a1.txt": "a1\n"})
	respA1 := resourcesL2ProjectSubmit(t, h, l2TrainProject, "main", branchA1, headA1, baseA)
	l2TrainWaitCheckingWithPR(t, h, "main", respA1.SegmentID)

	branchA2 := "train/main/res-l2-isolation-a2"
	headA2 := resourcesL2CreateProjectBranch(t, h, l2TrainProject, branchA2, headA1, map[string]string{"resources/isolation-a2.txt": "a2\n"})
	respA2 := resourcesL2ProjectSubmit(t, h, l2TrainProject, "main", branchA2, headA2, headA1)
	h.SyncTrain(l2TrainProject, "main")
	statusA := resourcesL2ProjectStatus(t, h, l2TrainProject, "main")
	segA2 := resourcesL2Segment(t, statusA, respA2.SegmentID)
	resourcesL2RequireBlocked(t, segA2, "resources", "pool=hosted demand=1 available=0")
	resourcesL2RequireHosted(t, statusA, 1, 0, 1, 0)

	branchB := "train/main/res-l2-isolation-b"
	headB := resourcesL2CreateProjectBranch(t, h, otherProject, branchB, baseB, map[string]string{"resources/isolation-b.txt": "b\n"})
	respB := resourcesL2ProjectSubmit(t, h, otherProject, "main", branchB, headB, baseB)
	l2TrainWaitCheckingWithPRProject(t, h, otherProject, "main", respB.SegmentID)
	h.SyncTrain(otherProject, "main")
	statusB := resourcesL2ProjectStatus(t, h, otherProject, "main")
	segB := resourcesL2Segment(t, statusB, respB.SegmentID)
	if segB.State != "checking" || segB.CheckPR == nil {
		t.Fatalf("other project segment = %+v, want checking with check_pr", segB)
	}
	resourcesL2RequireHosted(t, statusB, 1, 0, 1, 0)

	statusA = resourcesL2ProjectStatus(t, h, l2TrainProject, "main")
	segA2 = resourcesL2Segment(t, statusA, respA2.SegmentID)
	resourcesL2RequireBlocked(t, segA2, "resources", "pool=hosted demand=1 available=0")
	resourcesL2RequireHosted(t, statusA, 1, 0, 1, 0)
}

func resourcesL2MeasureUsage(t *testing.T) resourcesL2Usage {
	t.Helper()
	minHeap := ^uint64(0)
	for round := 0; round < 4; round++ {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		if stats.HeapAlloc < minHeap {
			minHeap = stats.HeapAlloc
		}
	}
	fdSamples := make([]int, 5)
	for i := range fdSamples {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatalf("resource measurement requires Linux /proc/self/fd: %v", err)
		}
		fdSamples[i] = len(entries)
	}
	sort.Ints(fdSamples)
	if minHeap == ^uint64(0) {
		t.Fatal("resource measurement did not read heap stats")
	}
	return resourcesL2Usage{heapAlloc: minHeap, fds: fdSamples[len(fdSamples)/2]}
}

func resourcesL2AssertLinearGrowth(t *testing.T, label string, baseline, previous, current resourcesL2Usage, units int, memoryPerUnit uint64, descriptorsPerUnit int, memorySlack uint64, descriptorSlack int) {
	t.Helper()
	var heapDelta uint64
	if current.heapAlloc > previous.heapAlloc {
		heapDelta = current.heapAlloc - previous.heapAlloc
	}
	heapLimit := uint64(units)*memoryPerUnit + memorySlack
	if heapDelta > heapLimit {
		t.Errorf("%s heap growth = %d bytes over %d unit(s), limit %d bytes (baseline=%d previous=%d current=%d)",
			label, heapDelta, units, heapLimit, baseline.heapAlloc, previous.heapAlloc, current.heapAlloc)
	}
	fdDelta := current.fds - previous.fds
	if fdDelta < 0 {
		fdDelta = 0
	}
	fdLimit := units*descriptorsPerUnit + descriptorSlack
	if fdDelta > fdLimit {
		t.Errorf("%s open FD growth = %d over %d unit(s), limit %d (baseline=%d previous=%d current=%d)",
			label, fdDelta, units, fdLimit, baseline.fds, previous.fds, current.fds)
	}
	t.Logf("%s: heap=%d bytes (%d over baseline), fds=%d (%d over baseline) for %d unit(s)",
		label, current.heapAlloc, int64(current.heapAlloc)-int64(baseline.heapAlloc), current.fds, current.fds-baseline.fds, units)
}

func resourcesL2RequireTargets(t *testing.T, h *testkit.Harness, want int) {
	t.Helper()
	count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_targets WHERE invalid_at IS NULL")
	if count != int64(want) {
		t.Fatalf("registered targets = %d, want %d", count, want)
	}
}

func resourcesL2RequireOpenSegments(t *testing.T, h *testkit.Harness, want int) {
	t.Helper()
	count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE ended IS NULL")
	notAccepted := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE ended IS NULL AND state <> ?", "accepted")
	if count != int64(want) || notAccepted != 0 {
		t.Fatalf("open segments = %d (non-accepted %d), want %d accepted", count, notAccepted, want)
	}
}

// TestResourcesGrowth checks target and unlanded-segment state grows linearly
// in live heap and open descriptors across manual-clock batches.
func TestResourcesGrowth(t *testing.T) {
	t.Run("targets", func(t *testing.T) {
		const (
			warmTargets       = 2
			batchOne          = 6
			batchTwo          = 8
			memoryPerTarget   = 256 << 10
			descriptorsPerRef = 4
			memorySlack       = 2 << 20
			descriptorSlack   = 16
		)
		total := warmTargets + batchOne + batchTwo
		names := make([]string, 0, total-1)
		for i := 1; i < total; i++ {
			names = append(names, fmt.Sprintf("scale-%02d", i-1))
		}
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) {
				c.AllowedTargets = []string{"main", "scale-*"}
			}
			env.beforeStart = func(h *testkit.Harness) {
				resourcesL2CreateTargetBranches(t, h, names...)
			}
		})

		resourcesL2Status(t, h, "main")
		resourcesL2Status(t, h, names[0])
		h.WaitTrainIdle()
		resourcesL2RequireTargets(t, h, warmTargets)
		baseline := resourcesL2MeasureUsage(t)

		next := 1
		for _, name := range names[next : next+batchOne] {
			resourcesL2Status(t, h, name)
		}
		next += batchOne
		h.WaitTrainIdle()
		resourcesL2RequireTargets(t, h, warmTargets+batchOne)
		levelOne := resourcesL2MeasureUsage(t)

		for _, name := range names[next : next+batchTwo] {
			resourcesL2Status(t, h, name)
		}
		h.WaitTrainIdle()
		resourcesL2RequireTargets(t, h, total)
		levelTwo := resourcesL2MeasureUsage(t)

		resourcesL2AssertLinearGrowth(t, "targets batch one", baseline, baseline, levelOne,
			batchOne, memoryPerTarget, descriptorsPerRef, memorySlack, descriptorSlack)
		resourcesL2AssertLinearGrowth(t, "targets batch two", baseline, levelOne, levelTwo,
			batchTwo, memoryPerTarget, descriptorsPerRef, memorySlack, descriptorSlack)
		resourcesL2AssertLinearGrowth(t, "targets total", baseline, baseline, levelTwo,
			batchOne+batchTwo, memoryPerTarget, descriptorsPerRef, memorySlack, descriptorSlack)
	})

	t.Run("unlanded segments", func(t *testing.T) {
		const (
			warmSegments      = 4
			batchOne          = 8
			batchTwo          = 16
			memoryPerSegment  = 256 << 10
			descriptorsPerRef = 4
			memorySlack       = 2 << 20
			descriptorSlack   = 16
		)
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) {
				c.TrainCapacity = 64
				c.SelfHostedLabels = []string{"linux"}
			}
		})
		status := resourcesL2Status(t, h, "main")
		base := status.TargetHead
		if base == "" {
			t.Fatal("main target has an empty head after registration")
		}
		submitted := 0
		addSegments := func(count int) {
			t.Helper()
			for i := 0; i < count; i++ {
				index := submitted + i
				branch := fmt.Sprintf("train/main/res-growth-%03d", index)
				head := l2TrainCreateBranch(t, h, branch, base, map[string]string{
					fmt.Sprintf("resources/growth/%03d.txt", index): fmt.Sprintf("%d\n", index),
				})
				l2TrainSubmitSegment(t, h, "main", branch, head, base, "growth")
				base = head
			}
			submitted += count
		}

		addSegments(warmSegments)
		h.WaitTrainIdle()
		resourcesL2RequireOpenSegments(t, h, warmSegments)
		baseline := resourcesL2MeasureUsage(t)

		addSegments(batchOne)
		h.WaitTrainIdle()
		resourcesL2RequireOpenSegments(t, h, warmSegments+batchOne)
		levelOne := resourcesL2MeasureUsage(t)

		addSegments(batchTwo)
		h.WaitTrainIdle()
		resourcesL2RequireOpenSegments(t, h, warmSegments+batchOne+batchTwo)
		levelTwo := resourcesL2MeasureUsage(t)

		resourcesL2AssertLinearGrowth(t, "segments batch one", baseline, baseline, levelOne,
			batchOne, memoryPerSegment, descriptorsPerRef, memorySlack, descriptorSlack)
		resourcesL2AssertLinearGrowth(t, "segments batch two", baseline, levelOne, levelTwo,
			batchTwo, memoryPerSegment, descriptorsPerRef, memorySlack, descriptorSlack)
		resourcesL2AssertLinearGrowth(t, "segments total", baseline, baseline, levelTwo,
			batchOne+batchTwo, memoryPerSegment, descriptorsPerRef, memorySlack, descriptorSlack)
	})
}
