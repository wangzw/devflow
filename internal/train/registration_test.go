package train

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestRegisterAutoRegisterAllowedAndMissingTarget checks that status auto-registers an allowed target and reports a missing target as not-found.
func TestRegisterAutoRegisterAllowedAndMissingTarget(t *testing.T) {
	gh := newSubmitTestGitHub(map[string]string{
		"main":            "head-0",
		"integ/release-1": "head-rel-1",
	})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()

	actor, perr := svc.actorFor(ctx, "integ/release-1", targetAutoRegister)
	if perr != nil {
		t.Fatalf("auto-registering temporary target: %v", perr)
	}
	if actor == nil || actor.target != "integ/release-1" {
		t.Fatalf("actor = %+v, want target integ/release-1", actor)
	}
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/release-1")
	if err != nil || !found {
		t.Fatalf("loading auto-registered target: found=%v err=%v", found, err)
	}
	if row.TargetHead != "head-rel-1" || row.NextBase != "head-rel-1" || row.LastLandedHead != "head-rel-1" {
		t.Errorf("baseline = target_head=%q next_base=%q last_landed_head=%q, want head-rel-1", row.TargetHead, row.NextBase, row.LastLandedHead)
	}
	if row.ObservedAt == nil || !row.ObservedAt.Equal(engineTestBaseTime) || !row.Updated.Equal(engineTestBaseTime) {
		t.Errorf("timestamps observed_at=%v updated=%v, want %v", row.ObservedAt, row.Updated, engineTestBaseTime)
	}
	if row.InvalidAt != nil {
		t.Errorf("invalid_at = %v, want nil", row.InvalidAt)
	}
	if calls := gh.callCount("integ/release-1"); calls != 1 {
		t.Errorf("BranchHead calls = %d, want 1", calls)
	}

	again, perr := svc.actorFor(ctx, "integ/release-1", targetAutoRegister)
	if perr != nil {
		t.Fatalf("second actorFor: %v", perr)
	}
	if again != actor {
		t.Error("second actorFor returned a different actor")
	}
	if calls := gh.callCount("integ/release-1"); calls != 1 {
		t.Errorf("BranchHead calls after valid lookup = %d, want 1", calls)
	}

	_, perr = svc.actorFor(ctx, "integ/missing", targetAutoRegister)
	engineTestRequireProblem(t, perr, 404, "not-found")
	if calls := gh.callCount("integ/missing"); calls != 1 {
		t.Errorf("BranchHead calls for missing branch = %d, want 1", calls)
	}
	if _, missingFound, missingErr := svc.store.targetByKey(db, svc.repoKey(), "integ/missing"); missingErr != nil || missingFound {
		t.Errorf("missing target record created: found=%v err=%v", missingFound, missingErr)
	}

	mainActor, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	if perr != nil {
		t.Fatalf("initializing default target: %v", perr)
	}
	if mainActor == nil {
		t.Fatal("default target actor is nil")
	}
	mainRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading default target: found=%v err=%v", found, err)
	}
	if mainRow.TargetHead != "head-0" || mainRow.NextBase != "head-0" || mainRow.LastLandedHead != "head-0" {
		t.Errorf("default baseline = %q/%q/%q, want head-0", mainRow.TargetHead, mainRow.NextBase, mainRow.LastLandedHead)
	}
	if calls := gh.callCount("main"); calls != 1 {
		t.Errorf("default BranchHead calls = %d, want 1", calls)
	}
}

// TestRegisterRejectDisallowedTarget checks that targets outside allowed-targets are rejected without GitHub calls.
func TestRegisterRejectDisallowedTarget(t *testing.T) {
	gh := newSubmitTestGitHub(nil)
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()

	for _, target := range []string{"feature/x", "integ/a/b"} {
		_, perr := svc.actorFor(ctx, target, targetAutoRegister)
		engineTestRequireProblem(t, perr, 400, string(errorCodeInvalidRequest))
		if perr.Extensions["target"] != target {
			t.Errorf("actorFor(%q) target extension = %v", target, perr.Extensions["target"])
		}
		allowed, ok := perr.Extensions["allowed_targets"].([]string)
		if !ok || !reflect.DeepEqual(allowed, []string{"main", "integ/*"}) {
			t.Errorf("actorFor(%q) allowed_targets extension = %#v, want configured patterns", target, perr.Extensions["allowed_targets"])
		}
		if _, found, err := svc.store.targetByKey(db, svc.repoKey(), target); err != nil || found {
			t.Errorf("rejected target %q record created: found=%v err=%v", target, found, err)
		}
	}
	if calls := gh.totalCalls(); calls != 0 {
		t.Errorf("BranchHead calls for rejected targets = %d, want 0", calls)
	}

	_, perr := svc.actorFor(ctx, "feature/x", targetExistingOnly)
	engineTestRequireProblem(t, perr, 400, string(errorCodeInvalidRequest))
	if perr.Extensions["target"] != "feature/x" {
		t.Errorf("existingOnly target extension = %v", perr.Extensions["target"])
	}
	if calls := gh.totalCalls(); calls != 0 {
		t.Errorf("BranchHead calls after existingOnly rejection = %d, want 0", calls)
	}
}

// TestRegisterInvalidRecoveryAndExistingValidNoGitHub checks that an invalid target recovers when its branch reappears and an existing valid target makes no GitHub call.
func TestRegisterInvalidRecoveryAndExistingValidNoGitHub(t *testing.T) {
	gh := newSubmitTestGitHub(map[string]string{
		"main":        "head-0",
		"integ/valid": "head-valid",
	})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()

	gh.removeBranch("main")
	_, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	engineTestRequireProblem(t, perr, 404, "not-found")
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading default target: found=%v err=%v", found, err)
	}
	if row.InvalidAt == nil || !row.InvalidAt.Equal(engineTestBaseTime) {
		t.Errorf("invalid_at = %v, want %v", row.InvalidAt, engineTestBaseTime)
	}
	if calls := gh.callCount("main"); calls != 1 {
		t.Errorf("BranchHead calls after first missing read = %d, want 1", calls)
	}

	_, perr = svc.actorFor(ctx, "main", targetExistingOnly)
	engineTestRequireProblem(t, perr, 404, "not-found")
	if calls := gh.callCount("main"); calls != 1 {
		t.Errorf("existingOnly accessed GitHub: calls = %d, want 1", calls)
	}

	gh.setBranch("main", "new-head")
	actor, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	if perr != nil {
		t.Fatalf("recovering invalid target: %v", perr)
	}
	if actor == nil {
		t.Fatal("recovered actor is nil")
	}
	row, found, err = svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading recovered target: found=%v err=%v", found, err)
	}
	if row.InvalidAt != nil {
		t.Errorf("invalid_at = %v, want nil after recovery", row.InvalidAt)
	}
	if row.TargetHead != "new-head" || row.LastLandedHead != "new-head" || row.NextBase != "new-head" {
		t.Errorf("recovered baseline = %q/%q/%q, want new-head", row.TargetHead, row.LastLandedHead, row.NextBase)
	}
	if row.ObservedAt == nil || !row.ObservedAt.Equal(engineTestBaseTime) {
		t.Errorf("recovered observed_at = %v, want %v", row.ObservedAt, engineTestBaseTime)
	}
	if calls := gh.callCount("main"); calls != 2 {
		t.Errorf("BranchHead calls after recovery = %d, want 2", calls)
	}

	recoveredAgain, perr := svc.actorFor(ctx, "main", targetAutoRegister)
	if perr != nil || recoveredAgain != actor {
		t.Fatalf("second lookup after recovery = actor %p err %v, want %p", recoveredAgain, perr, actor)
	}
	if calls := gh.callCount("main"); calls != 2 {
		t.Errorf("valid target lookup called GitHub: calls = %d, want 2", calls)
	}

	observed := engineTestBaseTime.Add(-time.Hour)
	validRow := targetRow{
		Repo:           svc.repoKey(),
		Target:         "integ/valid",
		TargetHead:     "seeded-head",
		NextBase:       "seeded-head",
		LastLandedHead: "seeded-head",
		ObservedAt:     &observed,
		Updated:        observed,
	}
	if seedErr := svc.store.createTarget(db, validRow); seedErr != nil {
		t.Fatalf("seeding valid target: %v", seedErr)
	}
	validActor, perr := svc.actorFor(ctx, "integ/valid", targetAutoRegister)
	if perr != nil || validActor == nil {
		t.Fatalf("existing valid actorFor = actor %v err %v", validActor, perr)
	}
	if calls := gh.callCount("integ/valid"); calls != 0 {
		t.Errorf("existing valid target accessed GitHub: calls = %d, want 0", calls)
	}
	unchanged, found, err := svc.store.targetByKey(db, svc.repoKey(), "integ/valid")
	if err != nil || !found {
		t.Fatalf("loading seeded target: found=%v err=%v", found, err)
	}
	if unchanged.TargetHead != "seeded-head" || unchanged.ObservedAt == nil || !unchanged.ObservedAt.Equal(observed) || !unchanged.Updated.Equal(observed) {
		t.Errorf("valid target changed without need: %+v", unchanged)
	}

	_, perr = svc.actorFor(ctx, "integ/unknown", targetExistingOnly)
	engineTestRequireProblem(t, perr, 404, "not-found")
	if calls := gh.callCount("integ/unknown"); calls != 0 {
		t.Errorf("existingOnly unknown target accessed GitHub: calls = %d", calls)
	}
}

// TestRegisterSlowBranchHeadDoesNotBlockValidTarget checks that a slow branch read for one target does not block status or events for another target.
func TestRegisterSlowBranchHeadDoesNotBlockValidTarget(t *testing.T) {
	gh := newSubmitTestGitHub(map[string]string{
		"main":       "head-0",
		"integ/slow": "head-slow",
	})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()
	if _, perr := svc.actorFor(ctx, "main", targetAutoRegister); perr != nil {
		t.Fatalf("registering main target: %v", perr)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch == "integ/slow" {
			close(entered)
			<-release
			return "head-slow", nil, true
		}
		return "", nil, false
	})
	slowDone := make(chan error, 1)
	go func() {
		_, perr := svc.actorFor(ctx, "integ/slow", targetAutoRegister)
		if perr != nil {
			slowDone <- perr
			return
		}
		slowDone <- nil
	}()
	select {
	case <-entered:
	case <-time.After(engineTestHang):
		t.Fatal("slow registration did not call BranchHead")
	}

	statusCh := make(chan struct {
		resp StatusResponse
		err  error
	}, 1)
	eventsCh := make(chan struct {
		resp EventsResponse
		err  error
	}, 1)
	go func() {
		resp, err := svc.Status(ctx, StatusRequest{Target: "main"})
		statusCh <- struct {
			resp StatusResponse
			err  error
		}{resp: resp, err: err}
	}()
	go func() {
		resp, err := svc.Events(ctx, EventsRequest{Target: "main"})
		eventsCh <- struct {
			resp EventsResponse
			err  error
		}{resp: resp, err: err}
	}()
	timeout := time.After(500 * time.Millisecond)
	var (
		statusResp StatusResponse
		statusErr  error
		eventsResp EventsResponse
		eventsErr  error
	)
	for pending := 2; pending > 0; {
		select {
		case result := <-statusCh:
			statusResp, statusErr = result.resp, result.err
			statusCh = nil
			pending--
		case result := <-eventsCh:
			eventsResp, eventsErr = result.resp, result.err
			eventsCh = nil
			pending--
		case <-timeout:
			unblock()
			select {
			case <-slowDone:
			case <-time.After(engineTestHang):
			}
			t.Fatal("status or events blocked behind another target's BranchHead")
		}
	}
	select {
	case err := <-slowDone:
		t.Fatalf("slow registration finished before release: %v", err)
	default:
	}
	if statusErr != nil {
		t.Errorf("status of valid target: %v", statusErr)
	}
	if statusResp.TargetHead != "head-0" {
		t.Errorf("status target_head = %q, want head-0", statusResp.TargetHead)
	}
	if eventsErr != nil {
		t.Errorf("events of valid target: %v", eventsErr)
	}
	if len(eventsResp.Events) != 0 {
		t.Errorf("events of valid target = %+v, want empty", eventsResp.Events)
	}

	unblock()
	select {
	case err := <-slowDone:
		if err != nil {
			t.Errorf("slow registration: %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("slow registration did not finish after release")
	}
}

// TestRegisterInvalidWithConcurrentPauseKeepsPauseFields checks that invalid recovery and concurrent pause do not lose target fields.
func TestRegisterInvalidWithConcurrentPauseKeepsPauseFields(t *testing.T) {
	gh := newSubmitTestGitHub(map[string]string{
		"main": "head-0",
	})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, engineTestConfig(), db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()
	actor, ok := svc.actorByTarget("main")
	if !ok {
		t.Fatal("default actor is missing")
	}
	blockerStarted := make(chan struct{})
	blockerRelease := make(chan struct{})
	var blockerOnce sync.Once
	releaseBlocker := func() { blockerOnce.Do(func() { close(blockerRelease) }) }
	defer releaseBlocker()
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- actor.run(ctx, func() error {
			close(blockerStarted)
			<-blockerRelease
			return nil
		})
	}()
	select {
	case <-blockerStarted:
	case <-time.After(engineTestHang):
		t.Fatal("actor blocker did not start")
	}

	pauseDone := make(chan error, 1)
	go func() {
		_, err := svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "ops", Reason: "maintenance"})
		pauseDone <- err
	}()
	actorTestWaitPending(t, actor, 2)

	gh.removeBranch("main")
	headEntered := make(chan struct{})
	headRelease := make(chan struct{})
	var headOnce sync.Once
	releaseHead := func() { headOnce.Do(func() { close(headRelease) }) }
	defer releaseHead()
	gh.setBranchHook(func(ctx context.Context, branch string) (string, error, bool) {
		if branch == "main" {
			close(headEntered)
			<-headRelease
		}
		return "", nil, false
	})
	statusDone := make(chan error, 1)
	go func() {
		_, err := svc.Status(ctx, StatusRequest{Target: "main"})
		statusDone <- err
	}()
	select {
	case <-headEntered:
	case <-time.After(engineTestHang):
		t.Fatal("status registration did not call BranchHead")
	}

	releaseBlocker()
	select {
	case err := <-pauseDone:
		if err != nil {
			t.Fatalf("pause: %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("pause did not finish after actor unblocked")
	}
	select {
	case err := <-blockerDone:
		if err != nil {
			t.Fatalf("actor blocker: %v", err)
		}
	case <-time.After(engineTestHang):
		t.Fatal("actor blocker did not finish")
	}
	pausedRow, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading paused target: found=%v err=%v", found, err)
	}
	if !pausedRow.Paused || pausedRow.PausedReason != "maintenance" || pausedRow.PausedSince == nil || !pausedRow.PausedSince.Equal(engineTestBaseTime) {
		t.Fatalf("pause state before invalid write = %+v", pausedRow)
	}

	releaseHead()
	select {
	case statusErr := <-statusDone:
		if statusErr == nil {
			t.Fatal("status of missing branch succeeded")
		}
		tickTestRequireProblem(t, statusErr, 404, "not-found")
	case <-time.After(engineTestHang):
		t.Fatal("status did not finish after BranchHead released")
	}
	row, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target after invalid write: found=%v err=%v", found, err)
	}
	if !row.Paused || row.PausedReason != "maintenance" || row.PausedSince == nil || !row.PausedSince.Equal(engineTestBaseTime) {
		t.Errorf("pause state clobbered by registration: %+v", row)
	}
	if row.InvalidAt == nil || !row.InvalidAt.Equal(engineTestBaseTime) {
		t.Errorf("invalid_at = %v, want %v", row.InvalidAt, engineTestBaseTime)
	}
}

// TestRegisterRejectEmptyTargetWithWildcard checks that an empty target name is rejected even when allowed-targets is "*".
func TestRegisterRejectEmptyTargetWithWildcard(t *testing.T) {
	cfg := engineTestConfig()
	cfg.AllowedTargets = []string{"*"}
	gh := newSubmitTestGitHub(map[string]string{"main": "head-0"})
	db := newStoreTestDB(t)
	svc := engineTestNewService(t, cfg, db, gh)
	engineTestStart(t, svc)
	ctx := context.Background()
	for _, mode := range []targetEntryMode{targetAutoRegister, targetExistingOnly} {
		_, perr := svc.actorFor(ctx, "", mode)
		engineTestRequireProblem(t, perr, 400, string(errorCodeInvalidRequest))
		if perr.Extensions["target"] != "" {
			t.Errorf("actorFor empty target mode %d target extension = %v, want empty", mode, perr.Extensions["target"])
		}
		allowed, ok := perr.Extensions["allowed_targets"].([]string)
		if !ok || !reflect.DeepEqual(allowed, []string{"*"}) {
			t.Errorf("actorFor empty target mode %d allowed_targets extension = %#v, want [*]", mode, perr.Extensions["allowed_targets"])
		}
	}
	if calls := gh.totalCalls(); calls != 0 {
		t.Errorf("BranchHead calls for empty target = %d, want 0", calls)
	}
	if _, found, err := svc.store.targetByKey(db, svc.repoKey(), ""); err != nil || found {
		t.Errorf("empty target record created: found=%v err=%v", found, err)
	}
}
