package observe

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// TestObserveIsolationTwoProjectIsolation runs independent train flows in two
// projects and checks that views, events, reports and effective configuration
// never cross project boundaries.
func TestObserveIsolationTwoProjectIsolation(t *testing.T) {
	f := startObserveL2TwoProjectFixture(t, observabilityTrainConfig(nil))
	t0 := f.H.Clock().Now().UTC()
	observabilityPrepareTarget(t, f, f.A.Name, observeL2TargetMain)
	observabilityPrepareTarget(t, f, f.B.Name, observeL2TargetMain)
	ids := newObservabilityIDs()

	// Project A: land, void, leave one open accepted segment and pause.
	f.Advance(time.Second)
	aLandID, aLandHead, _, aLandPR := observabilityStartChecking(
		t, f, f.A.Name, observeL2TargetMain, "train/main/iso-a-land", "iso-a-land",
		map[string]string{"iso/a-land.txt": "a-land\n"},
	)
	observabilityScriptOutcome(t, f, f.A.Name, aLandHead, aLandPR, "success",
		f.H.Clock().Now().UTC(), f.H.Clock().Now().UTC(), "", ids)
	f.Advance(20 * time.Second)
	observabilitySync(t, f, f.A.Name, observeL2TargetMain)
	observabilityWaitState(t, f, aLandID, "landed")

	aVoidBranch := "train/main/iso-a-void"
	aVoidHead, aVoidBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, aVoidBranch,
		map[string]string{"iso/a-void.txt": "a-void\n"})
	aVoidID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, aVoidBranch, aVoidHead, aVoidBase, "iso-a-void")
	f.H.WaitTrainIdle()
	f.Advance(5 * time.Second)
	observabilityCancelSegment(t, f, f.A.Name, aVoidID, "iso-a cancel", "operator-a")

	f.Advance(time.Second)
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/{owner}/{repo}/pulls",
		Status:   http.StatusUnauthorized,
		Body:     `{"message":"Bad credentials"}`,
		Times:    1,
	})
	aOpenBranch := "train/main/iso-a-open"
	aOpenHead, aOpenBase := f.CreateSegmentBranch(f.A.Name, observeL2TargetMain, aOpenBranch,
		map[string]string{"iso/a-open.txt": "a-open\n"})
	aOpenID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, aOpenBranch, aOpenHead, aOpenBase, "iso-a-open")
	f.H.WaitTrainIdle()
	f.Advance(time.Second)
	observabilityPause(t, f, f.A.Name, observeL2TargetMain, "iso-a pause")

	// Project B: independent flow with distinct times, tags and actors.
	f.Advance(time.Second)
	bLandID, bLandHead, _, bLandPR := observabilityStartChecking(
		t, f, f.B.Name, observeL2TargetMain, "train/main/iso-b-land", "iso-b-land",
		map[string]string{"iso/b-land.txt": "b-land\n"},
	)
	observabilityScriptOutcome(t, f, f.B.Name, bLandHead, bLandPR, "success",
		f.H.Clock().Now().UTC(), f.H.Clock().Now().UTC(), "", ids)
	f.Advance(30 * time.Second)
	observabilitySync(t, f, f.B.Name, observeL2TargetMain)
	observabilityWaitState(t, f, bLandID, "landed")

	bVoidBranch := "train/main/iso-b-void"
	bVoidHead, bVoidBase := f.CreateSegmentBranch(f.B.Name, observeL2TargetMain, bVoidBranch,
		map[string]string{"iso/b-void.txt": "b-void\n"})
	bVoidID := observabilitySubmit(t, f, f.B.Name, observeL2TargetMain, bVoidBranch, bVoidHead, bVoidBase, "iso-b-void")
	f.H.WaitTrainIdle()
	f.Advance(5 * time.Second)
	observabilityCancelSegment(t, f, f.B.Name, bVoidID, "iso-b cancel", "operator-b")

	f.Advance(time.Second)
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/{owner}/{repo}/pulls",
		Status:   http.StatusUnauthorized,
		Body:     `{"message":"Bad credentials"}`,
		Times:    1,
	})
	bOpenBranch := "train/main/iso-b-open"
	bOpenHead, bOpenBase := f.CreateSegmentBranch(f.B.Name, observeL2TargetMain, bOpenBranch,
		map[string]string{"iso/b-open.txt": "b-open\n"})
	bOpenID := observabilitySubmit(t, f, f.B.Name, observeL2TargetMain, bOpenBranch, bOpenHead, bOpenBase, "iso-b-open")
	f.H.WaitTrainIdle()
	f.Advance(time.Second)
	observabilityPause(t, f, f.B.Name, observeL2TargetMain, "iso-b pause")

	// Fleet and train views expose only each project's own state.
	fleetA, fleetAResp := observabilityFleetView(t, f, f.A.Name)
	requireObserveBodyExcludes(t, fleetAResp, "iso-b")
	entryA := observabilityFleetEntry(t, fleetA, observeL2TargetMain)
	if !observeViewsBool(t, entryA, "paused") ||
		observeViewsInt(t, entryA, "open_segments") != 1 ||
		observeViewsInt(t, entryA, "failed_segments") != 0 ||
		observeViewsString(t, entryA, "next_base") != aOpenHead {
		t.Errorf("observe l2: fleet entry A = %v, want paused with one open segment next_base %s", entryA, aOpenHead)
	}
	fleetB, fleetBResp := observabilityFleetView(t, f, f.B.Name)
	requireObserveBodyExcludes(t, fleetBResp, "iso-a")
	entryB := observabilityFleetEntry(t, fleetB, observeL2TargetMain)
	if !observeViewsBool(t, entryB, "paused") ||
		observeViewsInt(t, entryB, "open_segments") != 1 ||
		observeViewsInt(t, entryB, "failed_segments") != 0 ||
		observeViewsString(t, entryB, "next_base") != bOpenHead {
		t.Errorf("observe l2: fleet entry B = %v, want paused with one open segment next_base %s", entryB, bOpenHead)
	}

	trainA, trainAResp := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	requireObserveBodyExcludes(t, trainAResp, "iso-b", bOpenBranch, bLandHead)
	if observeViewsString(t, trainA, "head") != aLandHead ||
		observeViewsString(t, trainA, "next_base") != aOpenHead {
		t.Errorf("observe l2: train view A head/next_base = %v/%v, want %s/%s",
			trainA["head"], trainA["next_base"], aLandHead, aOpenHead)
	}
	observabilityRequirePausedReason(t, trainA, "iso-a pause")
	segmentsA := observeViewsArray(t, trainA, "segments")
	if len(segmentsA) != 1 {
		t.Fatalf("observe l2: train view A segments = %d, want 1", len(segmentsA))
	}
	segmentA := observabilitySegment(t, trainA, aOpenID)
	if observeViewsString(t, segmentA, "tag") != "iso-a-open" {
		t.Errorf("observe l2: train view A segment tag = %v, want iso-a-open", segmentA["tag"])
	}
	if observeViewsInt(t, segmentA, "position") != 1 {
		t.Errorf("observe l2: train view A segment position = %v, want 1", segmentA["position"])
	}

	trainB, trainBResp := observabilityTrainView(t, f, f.B.Name, observeL2TargetMain)
	requireObserveBodyExcludes(t, trainBResp, "iso-a", aOpenBranch, aLandHead)
	if observeViewsString(t, trainB, "head") != bLandHead ||
		observeViewsString(t, trainB, "next_base") != bOpenHead {
		t.Errorf("observe l2: train view B head/next_base = %v/%v, want %s/%s",
			trainB["head"], trainB["next_base"], bLandHead, bOpenHead)
	}
	observabilityRequirePausedReason(t, trainB, "iso-b pause")
	segmentsB := observeViewsArray(t, trainB, "segments")
	if len(segmentsB) != 1 {
		t.Fatalf("observe l2: train view B segments = %d, want 1", len(segmentsB))
	}
	segmentB := observabilitySegment(t, trainB, bOpenID)
	if observeViewsString(t, segmentB, "tag") != "iso-b-open" {
		t.Errorf("observe l2: train view B segment tag = %v, want iso-b-open", segmentB["tag"])
	}

	// Report history is scoped per project.
	reportA, reportAResp := observabilityReportGet(t, f, f.A.Name,
		observabilityReportQuery(observeL2TargetMain, &t0)...)
	requireObserveBodyExcludes(t, reportAResp, "iso-b")
	if len(reportA.Targets) != 1 || reportA.Targets[0].Target != observeL2TargetMain {
		t.Fatalf("observe l2: report A targets = %+v, want main", reportA.Targets)
	}
	targetA := reportA.Targets[0]
	if len(targetA.Landed) != 1 || targetA.Landed[0].SegmentID != aLandID ||
		targetA.Landed[0].Tag != "iso-a-land" || targetA.Landed[0].Head != aLandHead {
		t.Errorf("observe l2: report A landed = %+v, want segment %d tag iso-a-land", targetA.Landed, aLandID)
	}
	if len(targetA.Voided) != 1 || targetA.Voided[0].SegmentID != aVoidID ||
		targetA.Voided[0].Tag != "iso-a-void" || targetA.Voided[0].ReasonDetail != "iso-a cancel" {
		t.Errorf("observe l2: report A voided = %+v, want segment %d tag iso-a-void", targetA.Voided, aVoidID)
	}
	if reportA.Total.Landed != 1 || reportA.Total.VoidedByReason["cancelled"] != 1 {
		t.Errorf("observe l2: report A totals = %+v, want landed 1 and cancelled 1", reportA.Total)
	}

	reportB, reportBResp := observabilityReportGet(t, f, f.B.Name,
		observabilityReportQuery(observeL2TargetMain, &t0)...)
	requireObserveBodyExcludes(t, reportBResp, "iso-a")
	if len(reportB.Targets) != 1 || reportB.Targets[0].Target != observeL2TargetMain {
		t.Fatalf("observe l2: report B targets = %+v, want main", reportB.Targets)
	}
	targetB := reportB.Targets[0]
	if len(targetB.Landed) != 1 || targetB.Landed[0].SegmentID != bLandID ||
		targetB.Landed[0].Tag != "iso-b-land" || targetB.Landed[0].Head != bLandHead {
		t.Errorf("observe l2: report B landed = %+v, want segment %d tag iso-b-land", targetB.Landed, bLandID)
	}
	if len(targetB.Voided) != 1 || targetB.Voided[0].SegmentID != bVoidID ||
		targetB.Voided[0].Tag != "iso-b-void" || targetB.Voided[0].ReasonDetail != "iso-b cancel" {
		t.Errorf("observe l2: report B voided = %+v, want segment %d tag iso-b-void", targetB.Voided, bVoidID)
	}
	if reportB.Total.Landed != 1 || reportB.Total.VoidedByReason["cancelled"] != 1 {
		t.Errorf("observe l2: report B totals = %+v, want landed 1 and cancelled 1", reportB.Total)
	}

	// Changes streams follow each project's own repo and target.
	changesA, changesAResp := collectIsolationChanges(t, f, f.A.Name, observeL2TargetMain)
	requireObserveBodyExcludes(t, changesAResp, "iso-b")
	dbEventsA := observabilityDBEvents(t, f, f.A.Name, observeL2TargetMain)
	assertIsolationChangesMatchDB(t, "A", changesA, dbEventsA)
	assertIsolationSegmentMarkers(t, "A", changesA, "iso-a-")
	changesB, changesBResp := collectIsolationChanges(t, f, f.B.Name, observeL2TargetMain)
	requireObserveBodyExcludes(t, changesBResp, "iso-a")
	dbEventsB := observabilityDBEvents(t, f, f.B.Name, observeL2TargetMain)
	assertIsolationChangesMatchDB(t, "B", changesB, dbEventsB)
	assertIsolationSegmentMarkers(t, "B", changesB, "iso-b-")

	latestA := observeViewsInt(t, trainA, "cursor")
	latestB := observeViewsInt(t, trainB, "cursor")
	if latestA <= 0 || latestB <= 0 || latestA == latestB {
		t.Fatalf("observe l2: isolated cursors A=%d B=%d, want distinct positive values", latestA, latestB)
	}
	f.Advance(time.Second)
	observabilityResume(t, f, f.A.Name, observeL2TargetMain, "iso-a resumed")
	incrementalA, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(latestA, "0")...)
	if incrementalA.Cursor != latestA || incrementalA.NextCursor <= latestA ||
		incrementalA.HasMore || len(incrementalA.Events) != 1 ||
		incrementalA.Events[0].Type != "target_resumed" ||
		incrementalA.Events[0].Payload["reason"] != "iso-a resumed" {
		t.Errorf("observe l2: A incremental page = %+v, want one target_resumed after %d", incrementalA, latestA)
	}
	incrementalB, _ := observabilityChangesGet(t, f, f.B.Name, observeL2TargetMain,
		observabilityChangesQuery(latestB, "0")...)
	if incrementalB.Cursor != latestB || incrementalB.NextCursor != latestB ||
		incrementalB.HasMore || len(incrementalB.Events) != 0 {
		t.Errorf("observe l2: B incremental page after A event = %+v, want empty at %d", incrementalB, latestB)
	}
	viewBAfter, _ := observabilityTrainView(t, f, f.B.Name, observeL2TargetMain)
	if got := observeViewsInt(t, viewBAfter, "cursor"); got != latestB {
		t.Errorf("observe l2: B cursor after A event = %d, want %d", got, latestB)
	}

	// Implicit targets are discovered independently per project.
	aOnlyHead, _ := f.CreateBranch(f.A.Name, observeL2TargetMain, "integ/a-only",
		map[string]string{"integ/a-only.txt": "a-only\n"})
	bOnlyHead, _ := f.CreateBranch(f.B.Name, observeL2TargetMain, "integ/b-only",
		map[string]string{"integ/b-only.txt": "b-only\n"})
	aOnlyView, _ := observabilityTrainView(t, f, f.A.Name, "integ/a-only")
	if observeViewsString(t, aOnlyView, "target") != "integ/a-only" ||
		observeViewsString(t, aOnlyView, "head") != aOnlyHead {
		t.Errorf("observe l2: A implicit target view = %v, want integ/a-only at %s", aOnlyView, aOnlyHead)
	}
	bOnlyView, _ := observabilityTrainView(t, f, f.B.Name, "integ/b-only")
	if observeViewsString(t, bOnlyView, "target") != "integ/b-only" ||
		observeViewsString(t, bOnlyView, "head") != bOnlyHead {
		t.Errorf("observe l2: B implicit target view = %v, want integ/b-only at %s", bOnlyView, bOnlyHead)
	}
	aConfig, aConfigResp := observabilityTrainConfigGet(t, f, f.A.Name)
	observabilityRequireNoTokenResponse(t, "isolation config A", aConfigResp)
	requireObserveBodyExcludes(t, aConfigResp, "integ/b-only")
	assertIsolationConfigTargets(t, "A", aConfig.Targets, []observabilityTrainConfigTarget{
		{Name: observeL2TargetMain, Source: "configured"},
		{Name: observeL2TargetRelease, Source: "configured"},
		{Name: "integ/a-only", Source: "implicit"},
	})
	bConfig, bConfigResp := observabilityTrainConfigGet(t, f, f.B.Name)
	observabilityRequireNoTokenResponse(t, "isolation config B", bConfigResp)
	requireObserveBodyExcludes(t, bConfigResp, "integ/a-only")
	assertIsolationConfigTargets(t, "B", bConfig.Targets, []observabilityTrainConfigTarget{
		{Name: observeL2TargetMain, Source: "configured"},
		{Name: observeL2TargetRelease, Source: "configured"},
		{Name: "integ/b-only", Source: "implicit"},
	})
	crossA := f.Get(f.A.Name, observeL2TrainTargetPath("integ/b-only"))
	requireObserveProblem(t, crossA, http.StatusNotFound, apperr.NotFound)
	crossB := f.Get(f.B.Name, observeL2TrainTargetPath("integ/a-only"))
	requireObserveProblem(t, crossB, http.StatusNotFound, apperr.NotFound)
}

func observabilityRequirePausedReason(t testing.TB, train map[string]any, wantReason string) {
	t.Helper()
	paused := observeViewsObject(t, train["paused"], "paused state")
	if observeViewsString(t, paused, "reason") != wantReason {
		t.Errorf("observe l2: paused reason = %q, want %q", paused["reason"], wantReason)
	}
}

func collectIsolationChanges(
	t *testing.T,
	f *observeL2Fixture,
	project, target string,
) ([]observeL2Change, *observeL2Response) {
	t.Helper()
	var events []observeL2Change
	var lastResp *observeL2Response
	since := int64(0)
	for {
		page, resp := observabilityChangesGet(t, f, project, target,
			observabilityChangesQuery(since, "0")...)
		events = append(events, page.Events...)
		lastResp = resp
		since = page.NextCursor
		if !page.HasMore {
			return events, lastResp
		}
		if len(events) > 1000 {
			t.Fatal("observe l2: isolation change collection did not terminate")
		}
	}
}

func assertIsolationChangesMatchDB(t testing.TB, project string, changes []observeL2Change, db []observabilityDBEvent) {
	t.Helper()
	if len(changes) == 0 || len(changes) != len(db) {
		t.Fatalf("observe l2: project %s changes = %d, stored = %d; want equal non-zero counts",
			project, len(changes), len(db))
	}
	for index, event := range changes {
		if event.Cursor != db[index].ID || event.Type != db[index].Type {
			t.Errorf("observe l2: project %s change %d = (%d,%q), want (%d,%q)",
				project, index, event.Cursor, event.Type, db[index].ID, db[index].Type)
		}
	}
}

func assertIsolationSegmentMarkers(t testing.TB, project string, changes []observeL2Change, prefix string) {
	t.Helper()
	markers := make(map[string]bool)
	for _, event := range changes {
		for _, key := range []string{"tag", "branch", "requested_by"} {
			if value, ok := event.Payload[key].(string); ok {
				markers[key+"="+value] = true
			}
		}
	}
	for _, suffix := range []string{"land", "void", "open"} {
		needle := prefix + suffix
		found := false
		for marker := range markers {
			if strings.HasSuffix(marker, "="+needle) || strings.HasSuffix(marker, "/"+needle) ||
				strings.Contains(marker, needle) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("observe l2: project %s changes lack own marker %q: %v", project, needle, markers)
		}
	}
	for marker := range markers {
		if strings.Contains(marker, "iso-a-") && project == "B" {
			t.Errorf("observe l2: project B changes contain project A marker %q", marker)
		}
		if strings.Contains(marker, "iso-b-") && project == "A" {
			t.Errorf("observe l2: project A changes contain project B marker %q", marker)
		}
	}
}

func assertIsolationConfigTargets(
	t testing.TB,
	project string,
	got, want []observabilityTrainConfigTarget,
) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("observe l2: project %s config targets = %+v, want %+v", project, got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("observe l2: project %s config target %d = %+v, want %+v",
				project, index, got[index], want[index])
		}
	}
}

// TestObserveIsolationCancellationAndTimeouts cancels and times out pending
// long polls without advancing the manual clock, then proves the service still
// serves immediate reads, event wake-ups and clock-driven timeouts.
func TestObserveIsolationCancellationAndTimeouts(t *testing.T) {
	f := startObserveL2Fixture(t, observabilityTrainConfig(nil))
	base := f.TargetHead(f.A.Name, observeL2TargetMain)
	branch := "train/main/after-cancel"
	head := observabilityCreateBranchAt(t, f, f.A.Name, branch, base,
		map[string]string{"isolation/after-cancel.txt": "after cancel\n"})
	targetPath := observeL2ChangesTargetPath(observeL2TargetMain)
	before := f.H.Clock().Now().UTC()
	longPoll := func(ctx context.Context, cursor int64, wait string) []observeL2RequestOption {
		return []observeL2RequestOption{
			observeL2WithQuery("cursor", int64Text(cursor)),
			observeL2WithQuery("wait", wait),
			observeL2WithContext(ctx),
			observeL2WithAccept(observeL2AcceptMediaType),
		}
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	baseline := observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results := observeL2AsyncGet(f.HTTP, f.A.Name, targetPath, longPoll(cancelCtx, 0, "30")...)
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	cancel()
	result := observeL2AwaitResult(t, results, "canceled long poll")
	if result.Resp != nil || result.Err == nil || !errors.Is(result.Err, context.Canceled) {
		t.Fatalf("observe l2: canceled long poll = (%+v, %v), want nil response and context.Canceled",
			result.Resp, result.Err)
	}
	if got := f.H.Clock().Now().UTC(); !got.Equal(before) {
		t.Errorf("observe l2: cancellation advanced clock to %v, want %v", got, before)
	}
	immediate, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(0, "0")...)
	if immediate.Cursor != 0 || immediate.NextCursor != 0 || immediate.HasMore || len(immediate.Events) != 0 {
		t.Errorf("observe l2: immediate changes after cancellation = %+v, want empty at 0", immediate)
	}
	healthy, _ := observabilityTrainView(t, f, f.A.Name, observeL2TargetMain)
	if observeViewsString(t, healthy, "target") != observeL2TargetMain {
		t.Errorf("observe l2: train view after cancellation = %v, want main target", healthy)
	}

	timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancelTimeout()
	baseline = observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results = observeL2AsyncGet(f.HTTP, f.A.Name, targetPath, longPoll(timeoutCtx, 0, "30")...)
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	timeoutStarted := time.Now()
	result = observeL2AwaitResult(t, results, "timed out long poll")
	if result.Resp != nil || result.Err == nil || !errors.Is(result.Err, context.DeadlineExceeded) {
		t.Fatalf("observe l2: timed-out long poll = (%+v, %v), want nil response and context.DeadlineExceeded",
			result.Resp, result.Err)
	}
	if elapsed := time.Since(timeoutStarted); elapsed > 5*time.Second {
		t.Errorf("observe l2: caller timeout took %s, want local deadline rather than server wait", elapsed)
	}
	if got := f.H.Clock().Now().UTC(); !got.Equal(before) {
		t.Errorf("observe l2: timeout advanced clock to %v, want %v", got, before)
	}
	if page, _ := observabilityChangesGet(t, f, f.A.Name, observeL2TargetMain,
		observabilityChangesQuery(0, "0")...); len(page.Events) != 0 || page.NextCursor != 0 {
		t.Errorf("observe l2: immediate changes after timeout = %+v, want empty at 0", page)
	}

	// A fresh long poll still wakes on an event and returns its change page.
	f.H.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/{owner}/{repo}/pulls",
		Status:   http.StatusUnauthorized,
		Body:     `{"message":"Bad credentials"}`,
		Times:    1,
	})
	baseline = observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results = observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
		longPoll(context.Background(), 0, "30")...)
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	f.H.Clock().Advance(10 * time.Second)
	select {
	case early := <-results:
		t.Fatalf("observe l2: fresh long poll returned before event: %+v %v", early.Resp, early.Err)
	default:
	}
	segmentID := observabilitySubmit(t, f, f.A.Name, observeL2TargetMain, branch, head, base, "after-cancel")
	result = observeL2AwaitResult(t, results, "long poll wake-up after cancellation")
	if result.Err != nil {
		t.Fatalf("observe l2: long poll wake-up after cancellation: %v", result.Err)
	}
	requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
	requireObserveNoProjectField(t, result.Resp)
	page := observeL2DecodeChangePage(t, result.Resp)
	observeL2RequireChangeCursorHeader(t, result.Resp, page)
	if page.Cursor != 0 || page.HasMore || len(page.Events) != 1 ||
		page.Events[0].Type != "segment_accepted" ||
		page.Events[0].SegmentID == nil || *page.Events[0].SegmentID != segmentID ||
		page.Events[0].Payload["tag"] != "after-cancel" {
		t.Errorf("observe l2: long poll page after cancellation = %+v, want segment_accepted %d", page, segmentID)
	}
	f.H.WaitTrainIdle()
	newLatest := page.NextCursor

	baseline = observeL2ClockWaiters(f.H.Clock(), 30*time.Second)
	results = observeL2AsyncGet(f.HTTP, f.A.Name, targetPath,
		longPoll(context.Background(), newLatest, "30")...)
	observeL2WaitForClockWaiter(t, f.H.Clock(), baseline)
	f.H.Clock().Advance(29 * time.Second)
	select {
	case early := <-results:
		t.Fatalf("observe l2: fresh empty long poll returned before 30s: %+v %v", early.Resp, early.Err)
	default:
	}
	f.H.Clock().Advance(time.Second)
	result = observeL2AwaitResult(t, results, "long poll timeout after cancellation")
	if result.Err != nil {
		t.Fatalf("observe l2: long poll timeout after cancellation: %v", result.Err)
	}
	requireObserveSuccessHeaders(t, result.Resp, observeL2ChangesSchema)
	timeoutPage := observeL2DecodeChangePage(t, result.Resp)
	observeL2RequireChangeCursorHeader(t, result.Resp, timeoutPage)
	if timeoutPage.Cursor != newLatest || timeoutPage.NextCursor != newLatest ||
		timeoutPage.HasMore || len(timeoutPage.Events) != 0 {
		t.Errorf("observe l2: timeout page after cancellation = %+v, want empty at %d", timeoutPage, newLatest)
	}
}

// TestObserveIsolationConcurrentReads runs concurrent reads against two
// private projects and checks identical snapshots, no writes, no data races and
// no credential in responses, requests, events or service state files.
func TestObserveIsolationConcurrentReads(t *testing.T) {
	f := observabilityStartFixtureWithSetup(
		t,
		[]string{observeL2ProjectA, observeL2ProjectB},
		nil,
		func(h *testkit.Harness, project string) {
			observabilityMakeRepoPrivate(t, h, project)
		},
		observabilityTrainConfig(nil),
	)
	ids := newObservabilityIDs()
	for index, project := range []*observeL2Project{f.A, f.B} {
		short := []string{"a", "b"}[index]
		observabilityPrepareTarget(t, f, project.Name, observeL2TargetMain)
		landID, landHead, _, landPR := observabilityStartChecking(
			t, f, project.Name, observeL2TargetMain,
			"train/main/race-"+short, "race-"+short,
			map[string]string{"race/" + short + "-land.txt": short + "-land\n"},
		)
		now := f.H.Clock().Now().UTC()
		observabilityScriptOutcome(t, f, project.Name, landHead, landPR, "success",
			now, now, "", ids)
		f.Advance(20 * time.Second)
		observabilitySync(t, f, project.Name, observeL2TargetMain)
		observabilityWaitState(t, f, landID, "landed")

		voidBranch := "train/main/race-void-" + short
		voidHead, voidBase := f.CreateSegmentBranch(project.Name, observeL2TargetMain, voidBranch,
			map[string]string{"race/" + short + "-void.txt": short + "-void\n"})
		voidID := observabilitySubmit(t, f, project.Name, observeL2TargetMain,
			voidBranch, voidHead, voidBase, "race-void-"+short)
		f.H.WaitTrainIdle()
		f.Advance(5 * time.Second)
		observabilityCancelSegment(t, f, project.Name, voidID, "race cleanup", observabilityRequestsBy)
	}

	type readTask struct {
		name    string
		project string
		path    string
		opts    func() []observeL2RequestOption
		status  int
		schema  string
	}
	acceptObserve := func(extra ...observeL2RequestOption) func() []observeL2RequestOption {
		return func() []observeL2RequestOption {
			opts := []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType)}
			return append(opts, extra...)
		}
	}
	var tasks []readTask
	addProjectTasks := func(project string) {
		tasks = append(tasks,
			readTask{
				name:    project + " fleet",
				project: project,
				path:    observeL2TrainsPath,
				opts:    acceptObserve(),
				status:  http.StatusOK,
				schema:  observeL2FleetSchema,
			},
			readTask{
				name:    project + " train",
				project: project,
				path:    observeL2TrainTargetPath(observeL2TargetMain),
				opts:    acceptObserve(),
				status:  http.StatusOK,
				schema:  observeL2TrainSchema,
			},
			readTask{
				name:    project + " changes",
				project: project,
				path:    observeL2ChangesTargetPath(observeL2TargetMain),
				opts:    acceptObserve(observabilityChangesQuery(0, "0")...),
				status:  http.StatusOK,
				schema:  observeL2ChangesSchema,
			},
			readTask{
				name:    project + " report",
				project: project,
				path:    observeL2ReportPath,
				opts:    acceptObserve(observabilityReportQuery(observeL2TargetMain, nil)...),
				status:  http.StatusOK,
				schema:  observeL2ReportSchema,
			},
			readTask{
				name:    project + " config",
				project: project,
				path:    "/api/v1/trains/config",
				opts:    func() []observeL2RequestOption { return nil },
				status:  http.StatusOK,
			},
			readTask{
				name:    project + " invalid changes",
				project: project,
				path:    observeL2ChangesTargetPath(observeL2TargetMain),
				opts: func() []observeL2RequestOption {
					return []observeL2RequestOption{observeL2WithQuery("cursor", "not-a-cursor")}
				},
				status: http.StatusBadRequest,
			},
		)
	}
	addProjectTasks(f.A.Name)
	addProjectTasks(f.B.Name)

	headerNames := []string{
		observeL2HeaderSchema, observeL2HeaderCursor, observeL2HeaderETag,
		"Cache-Control", "Content-Type",
	}
	type readSnapshot struct {
		status  int
		url     string
		body    []byte
		headers map[string]string
	}
	snapshots := make(map[string]readSnapshot, len(tasks))
	beforeCounts := make(map[string]int, 2)
	for _, task := range tasks {
		resp, err := f.HTTP.Do(http.MethodGet, task.project, task.path, nil, task.opts()...)
		if err != nil {
			t.Fatalf("observe l2: baseline %s: %v", task.name, err)
		}
		if resp.Status != task.status {
			t.Fatalf("observe l2: baseline %s status = %d, want %d; body %s",
				task.name, resp.Status, task.status, resp.Text())
		}
		if task.status == http.StatusOK && task.schema != "" {
			requireObserveSuccessHeaders(t, resp, task.schema)
			if task.schema == observeL2TrainSchema || task.schema == observeL2ChangesSchema {
				observeL2CursorHeader(t, resp)
			}
		} else if task.status == http.StatusBadRequest {
			requireObserveProblem(t, resp, http.StatusBadRequest, apperr.InvalidArgument)
		}
		observabilityRequireNoTokenResponse(t, "baseline "+task.name, resp)
		headers := make(map[string]string, len(headerNames))
		for _, name := range headerNames {
			headers[name] = resp.Header.Get(name)
		}
		snapshots[task.name] = readSnapshot{
			status:  resp.Status,
			url:     resp.URL,
			body:    append([]byte(nil), resp.Body...),
			headers: headers,
		}
	}
	for _, project := range f.order {
		beforeCounts[project.Name] = len(observabilityDBEvents(t, f, project.Name, observeL2TargetMain))
	}

	const workers = 8
	const rounds = 4
	type readResult struct {
		task   readTask
		worker int
		resp   *observeL2Response
		err    error
	}
	results := make(chan readResult, workers*rounds)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			<-start
			for round := 0; round < rounds; round++ {
				task := tasks[(worker*rounds+round)%len(tasks)]
				resp, err := f.HTTP.Do(http.MethodGet, task.project, task.path, nil, task.opts()...)
				results <- readResult{task: task, worker: worker, resp: resp, err: err}
			}
		}(worker)
	}
	close(start)
	wait.Wait()
	close(results)

	seen := make(map[string]int, len(tasks))
	for result := range results {
		if result.err != nil {
			t.Errorf("observe l2: concurrent %s (worker %d): %v", result.task.name, result.worker, result.err)
			continue
		}
		seen[result.task.name]++
		want := snapshots[result.task.name]
		resp := result.resp
		if resp.Status != want.status {
			t.Errorf("observe l2: concurrent %s status = %d, want %d", result.task.name, resp.Status, want.status)
		}
		if resp.URL != want.url {
			t.Errorf("observe l2: concurrent %s URL = %q, want %q", result.task.name, resp.URL, want.url)
		}
		if !bytes.Equal(resp.Body, want.body) {
			t.Errorf("observe l2: concurrent %s body = %s, want %s",
				result.task.name, strings.TrimSpace(resp.Text()), strings.TrimSpace(string(want.body)))
		}
		for _, name := range headerNames {
			if got := resp.Header.Get(name); got != want.headers[name] {
				t.Errorf("observe l2: concurrent %s header %s = %q, want %q",
					result.task.name, name, got, want.headers[name])
			}
		}
		if result.task.status == http.StatusOK &&
			(result.task.schema == observeL2TrainSchema || result.task.schema == observeL2ChangesSchema) {
			observeL2CursorHeader(t, resp)
		}
		observabilityRequireNoTokenResponse(t, "concurrent "+result.task.name, resp)
	}
	for _, task := range tasks {
		if seen[task.name] == 0 {
			t.Errorf("observe l2: concurrent reads never exercised %s", task.name)
		}
	}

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
	for _, project := range f.order {
		after := len(observabilityDBEvents(t, f, project.Name, observeL2TargetMain))
		if after != beforeCounts[project.Name] {
			t.Errorf("observe l2: concurrent reads changed project %s event count from %d to %d",
				project.Name, beforeCounts[project.Name], after)
		}
	}
	observabilityRequireRequestsNoToken(t, f.H)
	observabilityRequireEventsNoToken(t, f.H)
	observabilityRequireDataDirNoToken(t, f.H)
}

// TestObserveIsolationBehaviorMap keeps the behavior names, PRD links and old
// merge-train reference names available to unit 3.15 and checks every linked
// test function exists in this package.
func TestObserveIsolationBehaviorMap(t *testing.T) {
	entries := observeBehaviorHandoffEntries
	if len(entries) == 0 {
		t.Fatal("observe l2: behavior handoff map is empty")
	}
	fileSet := token.NewFileSet()
	declared := make(map[string]bool)
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("observe l2: listing package files: %v", err)
	}
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, file.Name(), nil, 0)
		if err != nil {
			t.Fatalf("observe l2: parsing %s: %v", file.Name(), err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				declared[fn.Name.Name] = true
			}
		}
	}
	expected := make(map[string]bool)
	for name := range declared {
		if strings.HasPrefix(name, "TestObservability") ||
			(strings.HasPrefix(name, "TestObserveIsolation") && name != "TestObserveIsolationBehaviorMap") {
			expected[name] = true
		}
	}
	requirementPattern := regexp.MustCompile(`^REQ-observability-0(0[1-9]|10)$`)
	ids := make(map[string]bool, len(entries))
	testOwners := make(map[string]string)
	covered := make(map[string]bool, len(expected))
	for _, entry := range entries {
		if strings.TrimSpace(entry.ID) == "" || ids[entry.ID] {
			t.Errorf("observe l2: behavior handoff id %q is empty or duplicated", entry.ID)
		}
		ids[entry.ID] = true
		if entry.WorkItem != 520 && entry.WorkItem != 521 {
			t.Errorf("observe l2: behavior %s work item = %d, want 520 or 521", entry.ID, entry.WorkItem)
		}
		if len(entry.Tests) == 0 {
			t.Errorf("observe l2: behavior %s lists no tests", entry.ID)
		}
		for _, testName := range entry.Tests {
			if owner, exists := testOwners[testName]; exists {
				t.Errorf("observe l2: test %s mapped by both %s and %s", testName, owner, entry.ID)
			}
			testOwners[testName] = entry.ID
			if !declared[testName] {
				t.Errorf("observe l2: behavior %s references missing test %s", entry.ID, testName)
			}
			if !expected[testName] {
				t.Errorf("observe l2: behavior %s maps non-behavior test %s", entry.ID, testName)
			}
			if covered[testName] {
				t.Errorf("observe l2: behavior test %s is covered more than once", testName)
			}
			covered[testName] = true
		}
		if len(entry.PRDRequirements) == 0 {
			t.Errorf("observe l2: behavior %s lists no PRD requirements", entry.ID)
		}
		for _, requirement := range entry.PRDRequirements {
			if !requirementPattern.MatchString(requirement) {
				t.Errorf("observe l2: behavior %s requirement %q does not match REQ-observability-00N", entry.ID, requirement)
			}
		}
		if entry.WorkItem == 520 && len(entry.ReferenceTests) == 0 {
			t.Errorf("observe l2: migrated behavior %s has no old reference test name", entry.ID)
		}
		if strings.TrimSpace(entry.Notes) == "" {
			t.Errorf("observe l2: behavior %s has no handoff notes", entry.ID)
		}
	}
	for name := range expected {
		if !covered[name] {
			t.Errorf("observe l2: behavior test %s is missing from the handoff map", name)
		}
	}
}

type observeBehaviorHandoff struct {
	ID              string
	WorkItem        int
	Tests           []string
	PRDRequirements []string
	ReferenceTests  []string
	Notes           string
}

var observeBehaviorHandoffEntries = []observeBehaviorHandoff{
	{
		ID:              "observe-status-snapshot",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityStatusSnapshotFields"},
		PRDRequirements: []string{"REQ-observability-001", "REQ-observability-002"},
		ReferenceTests:  []string{"TestObservabilityStatusSnapshotFields"},
		Notes:           "Real pause/accept/check-start flow checks idle and running train/fleet snapshots, resource pools, segment age, cursor and observed_at.",
	},
	{
		ID:              "observe-blocked-priority",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityBlockedByPriority"},
		PRDRequirements: []string{"REQ-observability-002"},
		ReferenceTests:  []string{"TestObservabilityBlockedByPriority"},
		Notes:           "Subtests cover none, waiting_for_check, resources, paused, failure_pending, breakage, branch_protected and predecessor_not_landed priority and details.",
	},
	{
		ID:              "observe-events-incremental-pagination",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityEventsIncrementalPagination"},
		PRDRequirements: []string{"REQ-observability-003", "REQ-observability-004"},
		ReferenceTests:  []string{"TestObservabilityEventsIncrementalPaginationAndBounds"},
		Notes:           "Cursor chaining across page-size two, typed payload projection, excluded envelope keys, incremental reads and view cursor agreement.",
	},
	{
		ID:              "observe-events-long-poll",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityEventsLongPoll", "TestObservabilityEventsLongPollWaitsForOwnTimer"},
		PRDRequirements: []string{"REQ-observability-003", "REQ-observability-004"},
		ReferenceTests:  []string{"TestObservabilityEventsLongPoll"},
		Notes:           "Manual-clock long poll wakes on a real submitted segment before 30s and returns an empty page only after the virtual 30s wait.",
	},
	{
		ID:              "observe-events-page-budget",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityEventsPageBudget"},
		PRDRequirements: []string{"REQ-observability-003", "REQ-observability-004"},
		ReferenceTests:  []string{"TestObservabilityEventsPageBudget"},
		Notes:           "Two failed segments with large evidence produce pages bounded by the 512 KiB budget, intact near-256 KiB events and next-event continuity despite page size 1000.",
	},
	{
		ID:              "observe-events-without-push",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityEventsWithoutPush"},
		PRDRequirements: []string{"REQ-observability-003", "REQ-observability-004", "REQ-observability-008"},
		ReferenceTests:  []string{"TestObservabilityEventsWithoutPush"},
		Notes:           "All retained events paginate through observe changes with page size two after the train.event subscription API was removed.",
	},
	{
		ID:              "observe-report-history",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityReportHistory"},
		PRDRequirements: []string{"REQ-observability-005"},
		ReferenceTests:  []string{"TestObservabilityReportHistory"},
		Notes:           "Landed, accepted failure, voided and open breakage flows verify durations, median run and time-to-land, first-pass rates, totals, configured default window and explicit since.",
	},
	{
		ID:              "observe-report-tag-pass-through",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityReportTagPassThrough"},
		PRDRequirements: []string{"REQ-observability-005"},
		ReferenceTests:  []string{"TestObservabilityReportTagPassThrough"},
		Notes:           "Landed and voided report entries preserve submitted tag whitespace, newlines and multibyte text byte for byte.",
	},
	{
		ID:              "observe-config-sources-credentials",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityConfigSourcesAndCredentials"},
		PRDRequirements: []string{"REQ-observability-006"},
		ReferenceTests:  []string{"TestObservabilityConfigSourcesAndCredentials"},
		Notes:           "Effective train config exposes configured targets, configured limits and durations, implicit targets after registration, and works against a private repo without returning credentials.",
	},
	{
		ID:              "observe-sync-cursor",
		WorkItem:        520,
		Tests:           []string{"TestObservabilitySyncReturnsObservedAt"},
		PRDRequirements: []string{"REQ-observability-007"},
		ReferenceTests:  []string{"TestObservabilitySyncReturnsObservedAt"},
		Notes:           "Pause and resume flows check sync observation time and the observe.train event cursor without appending a duplicate event.",
	},
	{
		ID:              "observe-response-token-exclusion",
		WorkItem:        520,
		Tests:           []string{"TestObservabilityResponsesExcludeToken"},
		PRDRequirements: []string{"REQ-observability-006"},
		ReferenceTests:  []string{"TestObservabilityResponsesExcludeToken"},
		Notes:           "Private repo flows prove authenticated reads succeed while observe responses, error problems, recorded requests, stored event payloads and data-dir files exclude the sandbox token.",
	},
	{
		ID:       "observe-isolation-two-project",
		WorkItem: 521,
		Tests:    []string{"TestObserveIsolationTwoProjectIsolation"},
		PRDRequirements: []string{
			"REQ-observability-001", "REQ-observability-003", "REQ-observability-005", "REQ-observability-006",
		},
		ReferenceTests: []string{},
		Notes:          "New cross-cutting test: independent flows in two projects isolate fleet/train views, report history, event cursors, report/changes bodies and implicit config targets.",
	},
	{
		ID:              "observe-cancellation-timeouts",
		WorkItem:        521,
		Tests:           []string{"TestObserveIsolationCancellationAndTimeouts"},
		PRDRequirements: []string{"REQ-observability-003"},
		ReferenceTests:  []string{"TestObservabilityEventsLongPoll"},
		Notes:           "New cross-cutting test: caller cancel and deadline errors on pending long polls do not advance the manual clock, and normal wake-up and clock timeout still work afterwards.",
	},
	{
		ID:       "observe-concurrent-reads",
		WorkItem: 521,
		Tests:    []string{"TestObserveIsolationConcurrentReads"},
		PRDRequirements: []string{
			"REQ-observability-001", "REQ-observability-003", "REQ-observability-005", "REQ-observability-006",
		},
		ReferenceTests: []string{"TestObservabilityResponsesExcludeToken"},
		Notes:          "New cross-cutting test: concurrent reads across two private projects stay byte-identical and race-free, add no train events, and leak no token in responses, requests, events or data-dir files.",
	},
	{
		ID:              "observe-changes-new-event-types",
		WorkItem:        521,
		Tests:           []string{"TestObservabilityChangesNewEventTypes"},
		PRDRequirements: []string{"REQ-observability-010"},
		ReferenceTests:  []string{},
		Notes:           "New cross-cutting test: real train flows read back segment_blocked and target_capacity_available through observe.changes with positional envelope, cursor and projected payload, and repeat cursor reads leave observe.train and stored event totals unchanged.",
	},
}
