package observe

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

// TestObservabilityStatusSnapshotFields drives real accept, check-start and
// observation flows and checks the train and fleet snapshot fields exposed by
// the observe views, including configured resource capacity and segment age.
func TestObservabilityStatusSnapshotFields(t *testing.T) {
	f := observabilityStartFixtureWithSetup(
		t,
		[]string{observeL2ProjectA},
		nil,
		func(h *testkit.Harness, project string) {
			h.GitHub().SetRunners(project, fakegithub.Runner{
				ID:     1,
				Name:   "linux-1",
				Status: "online",
				Busy:   false,
				Labels: []string{"self-hosted", "linux"},
			})
			h.GitHub().SetInProgressJobs(project, 2)
		},
		observabilityTrainConfig(func(c *trainsvc.Config) {
			c.MaxConcurrentJobs = observabilityIntPtr(4)
			c.SelfHostedLabels = []string{"linux"}
		}),
	)

	start := f.H.Clock().Now().UTC()
	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	idle, idleResp := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if observeViewsString(t, idle, "target") != observeL2TargetMain ||
		observeViewsString(t, idle, "head") != base ||
		observeViewsString(t, idle, "next_base") != base ||
		observeViewsString(t, idle, "phase") != "idle" ||
		observeViewsInt(t, idle, "cursor") != 0 {
		t.Errorf("observe l2: initial train view = %v, want idle target at %s with cursor 0", idle, base)
	}
	if observed := observeViewsTime(t, idle, "observed_at"); !observed.Equal(start) {
		t.Errorf("observe l2: initial observed_at = %v, want %v", observed, start)
	}
	requireObserveCursorHeader(t, idleResp, 0)
	observeViewsNull(t, idle, "breakage")
	observeViewsNull(t, idle, "paused")
	observabilityRequireEmptyArray(t, idle["segments"], "initial segments")

	resources := observabilityResources(t, idle)
	hosted := resources["hosted"]
	if hosted == nil {
		t.Fatalf("observe l2: resources lack hosted pool: %#v", resources)
	}
	if observeViewsString(t, hosted, "kind") != "hosted" ||
		observeViewsInt(t, hosted, "max_concurrent_jobs") != 4 ||
		observeViewsInt(t, hosted, "in_progress") != 2 ||
		observeViewsInt(t, hosted, "pending") != 0 ||
		observeViewsInt(t, hosted, "available") != 2 {
		t.Errorf("observe l2: hosted resource = %v, want max 4 in_progress 2 pending 0 available 2", hosted)
	}
	linux := resources["linux"]
	if linux == nil {
		t.Fatalf("observe l2: resources lack linux pool: %#v", resources)
	}
	if observeViewsString(t, linux, "kind") != "self-hosted" ||
		observeViewsInt(t, linux, "online") != 1 ||
		observeViewsInt(t, linux, "busy") != 0 ||
		observeViewsInt(t, linux, "pending") != 0 ||
		observeViewsInt(t, linux, "available") != 1 {
		t.Errorf("observe l2: linux resource = %v, want online 1 busy 0 pending 0 available 1", linux)
	}
	observeViewsNull(t, linux, "max_concurrent_jobs")

	fleet, fleetResp := observabilityFleetView(t, f, f.A.Name)
	requireObserveNoProjectField(t, fleetResp)
	entry := observabilityFleetEntry(t, fleet, observeL2TargetMain)
	if observeViewsString(t, entry, "source") != "configured" ||
		observeViewsString(t, entry, "phase") != "idle" ||
		observeViewsInt(t, entry, "open_segments") != 0 ||
		observeViewsInt(t, entry, "failed_segments") != 0 ||
		observeViewsInt(t, entry, "cursor") != 0 ||
		observeViewsString(t, entry, "head") != base ||
		observeViewsString(t, entry, "next_base") != base ||
		observeViewsBool(t, entry, "broken") ||
		observeViewsBool(t, entry, "paused") {
		t.Errorf("observe l2: initial fleet entry = %v, want idle configured target", entry)
	}

	f.Advance(15 * time.Second)
	acceptedAt := f.H.Clock().Now().UTC()
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/{owner}/{repo}/pulls",
		Status:   http.StatusUnauthorized,
		Body:     `{"message":"Bad credentials"}`,
		Times:    1,
	})
	branch := "train/main/snapshot-fields"
	head, submitBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch,
		map[string]string{"snapshot/fields.txt": "fields\n"})
	if submitBase != base {
		t.Fatalf("observe l2: segment base = %q, want %q", submitBase, base)
	}
	segmentID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "snapshot-a")
	f.H.WaitTrainIdle()

	acceptedView, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if observeViewsString(t, acceptedView, "phase") != "running" ||
		observeViewsString(t, acceptedView, "head") != base ||
		observeViewsString(t, acceptedView, "next_base") != head {
		t.Errorf("observe l2: accepted train view = %v, want running head %s next_base %s",
			acceptedView, base, head)
	}
	accepted := observabilitySegment(t, acceptedView, segmentID)
	requireObserveViewsKeys(t, accepted, "accepted segment", observeViewsSegmentKeys...)
	observeViewsNull(t, accepted, "check_pr")
	if observeViewsInt(t, accepted, "position") != 1 ||
		observeViewsString(t, accepted, "kind") != "segment" ||
		observeViewsString(t, accepted, "branch") != branch ||
		observeViewsString(t, accepted, "base") != base ||
		observeViewsString(t, accepted, "head") != head ||
		observeViewsString(t, accepted, "state") != "accepted" ||
		observeViewsString(t, accepted, "phase") != "queued" ||
		observeViewsString(t, accepted, "tag") != "snapshot-a" ||
		observeViewsString(t, accepted, "requested_by") != observabilityRequestsBy ||
		observeViewsInt(t, accepted, "age_seconds") != 0 ||
		!observeViewsTime(t, accepted, "accepted_at").Equal(acceptedAt) {
		t.Errorf("observe l2: accepted segment = %v, want queued segment accepted at %v", accepted, acceptedAt)
	}
	observabilityRequireBlocker(t, accepted, "accepted segment", "none", "")
	if accepted["failure"] != nil {
		t.Errorf("observe l2: accepted segment failure = %#v, want null", accepted["failure"])
	}
	if observed := observeViewsTime(t, acceptedView, "observed_at"); !observed.Equal(start) {
		t.Errorf("observe l2: observed_at after submit = %v, want unchanged snapshot %v", observed, start)
	}
	acceptedCursor := observeViewsInt(t, acceptedView, "cursor")
	if acceptedCursor <= 0 {
		t.Errorf("observe l2: accepted cursor = %d, want event cursor", acceptedCursor)
	}
	acceptedFleet, _ := observabilityFleetView(t, f, f.A.Name)
	acceptedEntry := observabilityFleetEntry(t, acceptedFleet, observeL2TargetMain)
	if observeViewsString(t, acceptedEntry, "phase") != "running" ||
		observeViewsInt(t, acceptedEntry, "open_segments") != 1 ||
		observeViewsInt(t, acceptedEntry, "failed_segments") != 0 ||
		observeViewsInt(t, acceptedEntry, "cursor") != acceptedCursor ||
		observeViewsString(t, acceptedEntry, "next_base") != head {
		t.Errorf("observe l2: accepted fleet entry = %v, want one open running segment", acceptedEntry)
	}

	f.Advance(20 * time.Second)
	agedView, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	aged := observabilitySegment(t, agedView, segmentID)
	if got := observeViewsInt(t, aged, "age_seconds"); got != 20 {
		t.Errorf("observe l2: age_seconds after 20s = %d, want 20", got)
	}
	if got := observeViewsString(t, aged, "state"); got != "accepted" {
		t.Errorf("observe l2: aged segment state = %q, want accepted", got)
	}
	agedCursor := observeViewsInt(t, agedView, "cursor")

	syncAt := f.H.Clock().Now().UTC()
	observedAt := observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	if !observedAt.Equal(syncAt) {
		t.Errorf("observe l2: sync observed_at = %v, want %v", observedAt, syncAt)
	}
	checkingView, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if observeViewsInt(t, checkingView, "cursor") != agedCursor {
		t.Errorf("observe l2: checking cursor = %d, want persistent cursor %d",
			observeViewsInt(t, checkingView, "cursor"), agedCursor)
	}
	if observed := observeViewsTime(t, checkingView, "observed_at"); !observed.Equal(syncAt) {
		t.Errorf("observe l2: observed_at after sync = %v, want %v", observed, syncAt)
	}
	checking := observabilitySegment(t, checkingView, segmentID)
	if observeViewsString(t, checking, "state") != "checking" ||
		observeViewsString(t, checking, "phase") != "checking" {
		t.Errorf("observe l2: checking segment = %v, want checking/checking", checking)
	}
	observabilityRequireBlocker(t, checking, "checking segment", "waiting_for_check", "required checks pending")
	if checking["failure"] != nil {
		t.Errorf("observe l2: checking segment failure = %#v, want null", checking["failure"])
	}
}

// TestObservabilityBlockedByPriority builds each blocker condition through
// real train flows and checks the observe view reason and precedence.
func TestObservabilityBlockedByPriority(t *testing.T) {
	t.Run("none_and_waiting_for_check", func(t *testing.T) {
		f := startObserveL2Fixture(t)
		f.H.GitHub().Inject(fakegithub.Fault{
			Endpoint: "POST /repos/{owner}/{repo}/pulls",
			Status:   http.StatusUnauthorized,
			Body:     `{"message":"Bad credentials"}`,
			Times:    1,
		})
		branch := "train/main/block-none"
		head, base := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch,
			map[string]string{"block/none.txt": "none\n"})
		id := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "block-none")
		f.H.WaitTrainIdle()

		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment := observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "accepted" ||
			observeViewsString(t, segment, "phase") != "queued" {
			t.Fatalf("observe l2: none segment = %v, want accepted/queued", segment)
		}
		observabilityRequireBlocker(t, segment, "none segment", "none", "")

		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		observabilityWaitCheckingWithPR(t, f, id)
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment = observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "checking" ||
			observeViewsString(t, segment, "phase") != "checking" {
			t.Errorf("observe l2: waiting segment = %v, want checking/checking", segment)
		}
		observabilityRequireBlocker(t, segment, "waiting segment", "waiting_for_check", "required checks pending")
	})

	t.Run("paused_over_resources", func(t *testing.T) {
		f := observabilityStartFixtureWithSetup(
			t,
			[]string{observeL2ProjectA},
			nil,
			func(h *testkit.Harness, project string) {
				h.GitHub().SetInProgressJobs(project, 1)
			},
			observabilityTrainConfig(func(c *trainsvc.Config) {
				c.MaxConcurrentJobs = observabilityIntPtr(1)
			}),
		)
		branch := "train/main/block-resources"
		head, base := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch,
			map[string]string{"block/resources.txt": "resources\n"})
		id := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "block-resources")
		f.H.WaitTrainIdle()

		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment := observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "accepted" ||
			observeViewsString(t, segment, "phase") != "queued" {
			t.Fatalf("observe l2: resource-blocked segment = %v, want accepted/queued", segment)
		}
		observabilityRequireBlocker(t, segment, "resource-blocked segment", "resources",
			"pool=hosted demand=1 available=0")

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "maintenance")
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, view, "phase") != "paused" {
			t.Errorf("observe l2: paused target phase = %v, want paused", view["phase"])
		}
		paused := observeViewsObject(t, view["paused"], "paused")
		requireObserveViewsKeys(t, paused, "paused", observeViewsPausedKeys...)
		if observeViewsString(t, paused, "reason") != "maintenance" {
			t.Errorf("observe l2: paused reason = %v, want maintenance", paused["reason"])
		}
		segment = observabilitySegment(t, view, id)
		observabilityRequireBlocker(t, segment, "paused resource segment", "paused", "maintenance")
	})

	t.Run("paused_over_checking_and_failure_pending", func(t *testing.T) {
		f := startObserveL2Fixture(t)
		base := observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
		_ = base
		ids := newObservabilityIDs()
		id, head, _, pr := observabilityStartChecking(t, f, f.A.Name, observeL2TargetMain,
			"train/main/block-paused", "block-paused", nil)

		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment := observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "checking" {
			t.Fatalf("observe l2: checking segment = %v, want checking", segment)
		}
		observabilityRequireBlocker(t, segment, "checking segment", "waiting_for_check", "required checks pending")

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "GitHub incident")
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment = observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "checking" {
			t.Errorf("observe l2: paused checking state = %v, want checking", segment["state"])
		}
		observabilityRequireBlocker(t, segment, "paused checking segment", "paused", "GitHub incident")

		observabilityResume(t, f, f.A.Name, observeL2TargetMain, "recovered")
		now := f.H.Clock().Now().UTC()
		observabilityFailSegment(t, f, f.A.Name, observeL2TargetMain, id, head, pr,
			now.Add(-time.Minute), now.Add(-10*time.Second), "", ids)
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment = observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "failed" ||
			observeViewsString(t, segment, "phase") != "failed" {
			t.Fatalf("observe l2: failed segment = %v, want failed/failed", segment)
		}
		observabilityRequireBlocker(t, segment, "failed segment", "failure_pending", "")
		if segment["failure"] == nil {
			t.Errorf("observe l2: failed segment failure = null, want failure evidence")
		}

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "after failure")
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment = observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "failed" {
			t.Errorf("observe l2: paused failed segment state = %v, want failed", segment["state"])
		}
		observabilityRequireBlocker(t, segment, "paused failed segment", "failure_pending", "")
	})

	t.Run("breakage_over_resources_and_paused", func(t *testing.T) {
		f := observabilityStartFixtureWithSetup(
			t,
			[]string{observeL2ProjectA},
			nil,
			func(h *testkit.Harness, project string) {
				h.GitHub().SetInProgressJobs(project, 1)
			},
			observabilityTrainConfig(func(c *trainsvc.Config) {
				c.MaxConcurrentJobs = observabilityIntPtr(1)
			}),
		)
		base := f.TargetHead(f.A.Name, observeL2TargetMain)
		branch := "train/main/block-breakage"
		head := observabilityCreateBranchAt(t, f, f.A.Name, branch, base,
			map[string]string{"block/breakage.txt": "breakage\n"})
		id := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "block-breakage")
		f.H.WaitTrainIdle()

		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		segment := observabilitySegment(t, view, id)
		observabilityRequireBlocker(t, segment, "resource-blocked segment", "resources",
			"pool=hosted demand=1 available=0")

		now := f.H.Clock().Now().UTC()
		f.H.GitHub().SetProtection(f.A.Name, observeL2TargetMain,
			fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		f.H.GitHub().SetChecks(f.A.Name, base, fakegithub.CheckRun{
			ID:           600001,
			Name:         "unit",
			AppID:        1,
			Status:       "completed",
			Conclusion:   "failure",
			CheckSuiteID: 600002,
			HeadSHA:      base,
			StartedAt:    now.Add(-2 * time.Minute),
			CompletedAt:  now.Add(-time.Minute),
		})
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, view, "phase") != "broken" {
			t.Fatalf("observe l2: broken target phase = %v, want broken; body %v", view["phase"], view)
		}
		breakage := observeViewsObject(t, view["breakage"], "breakage")
		requireObserveViewsKeys(t, breakage, "breakage", observeViewsBreakageKeys...)
		segment = observabilitySegment(t, view, id)
		if observeViewsString(t, segment, "state") != "accepted" {
			t.Errorf("observe l2: breakage segment state = %v, want accepted", segment["state"])
		}
		observabilityRequireBlocker(t, segment, "breakage segment", "breakage", "broken since")

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "maintenance")
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, view, "phase") != "paused" || view["breakage"] == nil || view["paused"] == nil {
			t.Errorf("observe l2: paused broken view phase=%v breakage=%v paused=%v, want paused with both",
				view["phase"], view["breakage"], view["paused"])
		}
		segment = observabilitySegment(t, view, id)
		observabilityRequireBlocker(t, segment, "paused breakage segment", "breakage", "broken since")
	})

	t.Run("branch_protected_over_predecessor_and_paused", func(t *testing.T) {
		f := startObserveL2Fixture(t)
		base := observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
		ids := newObservabilityIDs()

		firstID, firstHead, _, firstPR := observabilityStartChecking(t, f, f.A.Name, observeL2TargetMain,
			"train/main/block-prot-1", "block-prot-1", nil)
		secondBranch := "train/main/block-prot-2"
		secondHead := observabilityCreateBranchAt(t, f, f.A.Name, secondBranch, firstHead,
			map[string]string{"block/prot2.txt": "second\n"})
		secondID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, secondBranch, secondHead, firstHead, "block-prot-2")
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)
		secondPR := observabilityWaitCheckingWithPR(t, f, secondID)

		now := f.H.Clock().Now().UTC()
		observabilityScriptOutcome(t, f, f.A.Name, secondHead, secondPR, "success",
			now.Add(-time.Minute), now, "", ids)
		observabilitySync(t, f, f.A.Name, observeL2TargetMain)

		view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		first := observabilitySegment(t, view, firstID)
		if observeViewsString(t, first, "state") != "checking" {
			t.Fatalf("observe l2: first predecessor = %v, want checking", first)
		}
		second := observabilitySegment(t, view, secondID)
		if observeViewsString(t, second, "state") != "passed" ||
			observeViewsString(t, second, "phase") != "waiting" {
			t.Fatalf("observe l2: second segment = %v, want passed/waiting", second)
		}
		observabilityRequireBlocker(t, second, "predecessor segment", "predecessor_not_landed",
			strconv.FormatInt(firstID, 10))

		now = f.H.Clock().Now().UTC()
		observabilityScriptOutcome(t, f, f.A.Name, firstHead, firstPR, "success",
			now.Add(-time.Minute), now, "", ids)
		f.H.GitHub().SetPushRestriction(f.A.Name, observeL2TargetMain, "policy")
		syncResp := observabilityPostSync(t, f, f.A.Name, observeL2TargetMain)
		requireObserveProblem(t, syncResp, http.StatusConflict, apperr.BranchProtected)
		f.H.WaitTrainIdle()

		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		if observeViewsString(t, view, "head") != base ||
			observeViewsString(t, view, "next_base") != secondHead {
			t.Errorf("observe l2: protected view head/next_base = %v/%v, want %s/%s",
				view["head"], view["next_base"], base, secondHead)
		}
		first = observabilitySegment(t, view, firstID)
		if observeViewsString(t, first, "state") != "passed" ||
			observeViewsString(t, first, "phase") != "blocked" {
			t.Errorf("observe l2: protected first segment = %v, want passed/blocked", first)
		}
		const protectedDetail = "Cannot update protected ref"
		observabilityRequireBlocker(t, first, "protected segment", "branch_protected", protectedDetail)
		_, detail := observabilityBlocker(t, first)
		if detail == nil || *detail != protectedDetail {
			t.Errorf("observe l2: protected blocker detail = %v, want %q", detail, protectedDetail)
		}
		second = observabilitySegment(t, view, secondID)
		observabilityRequireBlocker(t, second, "second predecessor segment", "predecessor_not_landed",
			strconv.FormatInt(firstID, 10))

		observabilityPause(t, f, f.A.Name, observeL2TargetMain, "maintenance")
		view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
		first = observabilitySegment(t, view, firstID)
		observabilityRequireBlocker(t, first, "paused protected segment", "branch_protected", protectedDetail)
		if _, detail := observabilityBlocker(t, first); detail == nil || *detail != protectedDetail {
			t.Errorf("observe l2: paused protected blocker detail = %v, want %q", detail, protectedDetail)
		}
		second = observabilitySegment(t, view, secondID)
		if observeViewsString(t, second, "state") != "passed" {
			t.Errorf("observe l2: paused second segment state = %v, want passed", second["state"])
		}
		observabilityRequireBlocker(t, second, "paused predecessor segment", "paused", "maintenance")
	})
}

// TestObservabilitySyncReturnsObservedAt checks sync waits for the tick and
// returns the observation time while observe.train and observe.changes keep
// their own event cursors, without appending a duplicate event.
func TestObservabilitySyncReturnsObservedAt(t *testing.T) {
	f := startObserveL2Fixture(t)
	initial, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, initial, "cursor"); got != 0 {
		t.Fatalf("observe l2: initial cursor = %d, want 0", got)
	}

	f.Advance(5 * time.Second)
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "maintenance")
	view, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, view, "cursor"); got != 1 {
		t.Fatalf("observe l2: cursor after pause = %d, want 1", got)
	}

	f.Advance(10 * time.Second)
	firstSyncAt := f.H.Clock().Now().UTC()
	observedAt := observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	if !observedAt.Equal(firstSyncAt) {
		t.Fatalf("observe l2: first sync observed_at = %v, want %v", observedAt, firstSyncAt)
	}
	view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if observeViewsInt(t, view, "cursor") != 1 || !observeViewsTime(t, view, "observed_at").Equal(firstSyncAt) {
		t.Errorf("observe l2: view after sync cursor=%d observed_at=%v, want 1/%v",
			observeViewsInt(t, view, "cursor"), observeViewsTime(t, view, "observed_at"), firstSyncAt)
	}
	paused := observeViewsObject(t, view["paused"], "paused")
	if observeViewsString(t, paused, "reason") != "maintenance" {
		t.Errorf("observe l2: paused reason after sync = %v, want maintenance", paused["reason"])
	}
	page, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(0, "0")...)
	if page.NextCursor != 1 || len(page.Events) != 1 || page.Events[0].Type != "target_paused" {
		t.Errorf("observe l2: events after first sync = %+v, want single target_paused at 1", page)
	}

	f.Advance(5 * time.Second)
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "done")
	view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, view, "cursor"); got != 2 {
		t.Fatalf("observe l2: cursor after resume = %d, want 2", got)
	}
	f.Advance(10 * time.Second)
	secondSyncAt := f.H.Clock().Now().UTC()
	observedAt = observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	if !observedAt.Equal(secondSyncAt) {
		t.Fatalf("observe l2: second sync observed_at = %v, want %v", observedAt, secondSyncAt)
	}
	view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, view, "cursor"); got != 2 {
		t.Errorf("observe l2: cursor after second sync = %d, want 2", got)
	}

	f.Advance(3 * time.Second)
	repeatSyncAt := f.H.Clock().Now().UTC()
	observedAt = observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	if !observedAt.Equal(repeatSyncAt) {
		t.Fatalf("observe l2: repeated sync observed_at = %v, want %v", observedAt, repeatSyncAt)
	}
	view, _ = observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if got := observeViewsInt(t, view, "cursor"); got != 2 {
		t.Errorf("observe l2: cursor after repeated sync = %d, want 2", got)
	}
	page, _ = observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(0, "0")...)
	if len(page.Events) != 2 || page.NextCursor != 2 ||
		page.Events[0].Type != "target_paused" || page.Events[1].Type != "target_resumed" {
		t.Errorf("observe l2: events after syncs = %+v, want target_paused and target_resumed at 2", page)
	}
	if dbEvents := observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain); len(dbEvents) != 2 {
		t.Errorf("observe l2: stored events after syncs = %d, want 2 (sync writes no event)", len(dbEvents))
	}
}

// TestObservabilityConfigSourcesAndCredentials checks configured and implicit
// target provenance in train.config and observe fleet views plus the effective
// configuration fields, with no credential fields or values.
func TestObservabilityConfigSourcesAndCredentials(t *testing.T) {
	f := startObserveL2Fixture(t, observabilityTrainConfig(func(c *trainsvc.Config) {
		c.MaxTargets = 7
		c.TrainCapacity = 3
		c.FailureTimeout = 15 * time.Minute
		c.MaxConcurrentJobs = observabilityIntPtr(5)
		c.SelfHostedLabels = []string{"linux"}
		c.HistoryRetention = 720 * time.Hour
		c.EventRetention = 1080 * time.Hour
		c.CleanupInterval = 10 * time.Hour
	}))
	f.EnsureIntegTarget()

	config, configResp := observabilityTrainConfigGet(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "train.config response", configResp)
	if config.DefaultTarget != observeL2TargetMain ||
		len(config.AllowedTargets) != 3 ||
		config.AllowedTargets[0] != observeL2TargetMain ||
		config.AllowedTargets[1] != observeL2TargetRelease ||
		config.AllowedTargets[2] != observeL2AllowedPatterns {
		t.Errorf("observe l2: config default/allowed = %q/%v, want main/[main release integ/*]",
			config.DefaultTarget, config.AllowedTargets)
	}
	if config.MaxTargets != 7 || config.TrainCapacity != 3 ||
		config.PollInterval != "8760h0m0s" || config.FailureTimeout != "15m0s" ||
		config.MaxConcurrentJobs == nil || *config.MaxConcurrentJobs != 5 ||
		len(config.SelfHostedLabels) != 1 || config.SelfHostedLabels[0] != "linux" ||
		config.HistoryRetention != "720h0m0s" || config.EventRetention != "1080h0m0s" ||
		config.CleanupInterval != "10h0m0s" {
		t.Errorf("observe l2: effective config = %+v, want configured values", config)
	}
	if len(config.Targets) != 2 ||
		config.Targets[0] != (observabilityTrainConfigTarget{Name: observeL2TargetMain, Source: "configured"}) ||
		config.Targets[1] != (observabilityTrainConfigTarget{Name: observeL2TargetRelease, Source: "configured"}) {
		t.Fatalf("observe l2: initial config targets = %+v, want configured main and release", config.Targets)
	}

	fleet, fleetResp := observabilityFleetView(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "fleet view", fleetResp)
	if entry := observabilityFleetEntry(t, fleet, observeL2TargetMain); observeViewsString(t, entry, "source") != "configured" {
		t.Errorf("observe l2: main fleet source = %v, want configured", entry["source"])
	}

	view, resp := observabilityTrainView(t, f, f.A.Name, observeL2TargetInteg)
	observabilityRequireNoTokenResponse(t, "implicit train view", resp)
	if observeViewsString(t, view, "target") != observeL2TargetInteg ||
		observeViewsString(t, view, "head") != f.TargetHead(f.A.Name, observeL2TargetInteg) {
		t.Errorf("observe l2: implicit target view = %v, want integ/next head %s",
			view, f.TargetHead(f.A.Name, observeL2TargetInteg))
	}

	config, configResp = observabilityTrainConfigGet(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "train.config after implicit target", configResp)
	if len(config.Targets) != 3 ||
		config.Targets[0] != (observabilityTrainConfigTarget{Name: observeL2TargetMain, Source: "configured"}) ||
		config.Targets[1] != (observabilityTrainConfigTarget{Name: observeL2TargetRelease, Source: "configured"}) ||
		config.Targets[2] != (observabilityTrainConfigTarget{Name: observeL2TargetInteg, Source: "implicit"}) {
		t.Errorf("observe l2: config targets after implicit registration = %+v, want configured main/release then implicit integ/next",
			config.Targets)
	}
	fleet, fleetResp = observabilityFleetView(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "fleet view after implicit target", fleetResp)
	if entry := observabilityFleetEntry(t, fleet, observeL2TargetInteg); observeViewsString(t, entry, "source") != "implicit" {
		t.Errorf("observe l2: implicit fleet source = %v, want implicit", entry["source"])
	}

	// A private repository is readable only with Authorization, proving the
	// configured credential is used while responses still omit it.
	observabilityMakeRepoPrivate(t, f.H, f.A.Name)
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	privateConfig, privateResp := observabilityTrainConfigGet(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "private train.config response", privateResp)
	if len(privateConfig.Targets) == 0 {
		t.Fatal("observe l2: private train.config targets is empty")
	}
	observabilityRequireRequestsNoToken(t, f.H)
}

// TestObservabilityResponsesExcludeToken checks the sandbox GitHub credential
// used for private repository reads never appears in observe responses, error
// bodies, stored events, logs or state database files.
func TestObservabilityResponsesExcludeToken(t *testing.T) {
	f := observabilityStartFixtureWithSetup(
		t,
		[]string{observeL2ProjectA},
		nil,
		func(h *testkit.Harness, project string) {
			observabilityMakeRepoPrivate(t, h, project)
		},
	)
	f.Advance(time.Second)
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "check token")
	f.Advance(time.Second)
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "done")
	branch := "train/main/token-scan"
	head, base := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, branch,
		map[string]string{"token/scan.txt": "scan\n"})
	id := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "token-scan")
	f.H.WaitTrainIdle()
	observabilityCancelSegment(t, f, f.A.Name, id, "cleanup", observabilityRequestsBy)
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)

	authenticated := false
	for _, request := range f.H.GitHub().Requests() {
		if request.Method == http.MethodGet &&
			strings.HasSuffix(request.Path, "/git/ref/heads/main") &&
			request.Status == http.StatusOK {
			authenticated = true
			break
		}
	}
	if !authenticated {
		t.Fatal("observe l2: private repository branch read did not succeed; token use is not proven")
	}

	fleet, fleetResp := observabilityFleetView(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "fleet view", fleetResp)
	if entry := observabilityFleetEntry(t, fleet, observeL2TargetMain); observeViewsInt(t, entry, "cursor") <= 0 {
		t.Errorf("observe l2: fleet cursor = %v, want positive after flows", entry["cursor"])
	}

	train, trainResp := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	observabilityRequireNoTokenResponse(t, "train view", trainResp)
	if observeViewsInt(t, train, "cursor") <= 0 {
		t.Errorf("observe l2: train view cursor = %d, want positive", observeViewsInt(t, train, "cursor"))
	}

	changesPage, changesResp := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(0, "0")...)
	observabilityRequireNoTokenResponse(t, "changes response", changesResp)
	if len(changesPage.Events) == 0 {
		t.Fatal("observe l2: token scan requires non-empty changes events")
	}

	report, reportResp := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, nil)...)
	observabilityRequireNoTokenResponse(t, "report response", reportResp)
	if len(report.Targets) != 1 || len(report.Targets[0].Voided) == 0 {
		t.Fatalf("observe l2: report = %+v, want main target with voided history", report)
	}

	configDoc, configResp := observabilityTrainConfigGet(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "train config response", configResp)
	if len(configDoc.Targets) == 0 {
		t.Fatal("observe l2: train config targets is empty")
	}

	invalidResp := f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2WithQuery("cursor", "not-a-cursor"))
	requireObserveProblem(t, invalidResp, http.StatusBadRequest, apperr.InvalidArgument)
	observabilityRequireNoTokenResponse(t, "invalid changes problem", invalidResp)
	observabilityRequireRequestsNoToken(t, f.H)
	observabilityRequireEventsNoToken(t, f.H)
	observabilityRequireDataDirNoToken(t, f.H)
}
