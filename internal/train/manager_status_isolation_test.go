package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/problem"
)

func isolationFuncPointer(fn any) uintptr {
	value := reflect.ValueOf(fn)
	if !value.IsValid() || value.Kind() != reflect.Func || value.IsNil() {
		return 0
	}
	return value.Pointer()
}

func isolationSetTargetHead(t *testing.T, db *gorm.DB, repo, target, head string) targetRow {
	t.Helper()
	st := newStore(db)
	row, found, err := st.targetByKey(db, repo, target)
	if err != nil {
		t.Fatalf("loading target %s/%s: %v", repo, target, err)
	}
	if !found {
		row = targetRow{Repo: repo, Target: target, Updated: managerTestNow}
	}
	row.TargetHead = head
	row.NextBase = head
	row.LastLandedHead = head
	if found {
		if err := st.updateTarget(db, row); err != nil {
			t.Fatalf("updating target %s/%s: %v", repo, target, err)
		}
		return row
	}
	row.Updated = managerTestNow
	if err := st.createTarget(db, row); err != nil {
		t.Fatalf("creating target %s/%s: %v", repo, target, err)
	}
	return row
}

func isolationInsertSegment(t *testing.T, db *gorm.DB, repo, target, branch, head, state string) segmentRow {
	t.Helper()
	row := segmentRow{
		Repo:        repo,
		Target:      target,
		Branch:      branch,
		Kind:        "segment",
		Base:        head,
		Head:        head,
		Tag:         "tag-" + branch,
		RequestedBy: "tester",
		State:       state,
		AcceptedAt:  managerTestNow,
	}
	if err := newStore(db).insertSegment(db, &row); err != nil {
		t.Fatalf("inserting segment %s/%s: %v", repo, branch, err)
	}
	return row
}

func isolationSeedLandAction(t *testing.T, db *gorm.DB, repo, target string, seg segmentRow, result actionResult) int64 {
	t.Helper()
	intent := actionIntent{Kind: actionKindLand, Target: target, SegmentID: seg.ID, Head: seg.Head}
	rawIntent, err := json.Marshal(intent)
	if err != nil {
		t.Fatalf("encoding land intent: %v", err)
	}
	rawResult, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encoding land result: %v", err)
	}
	id, err := newStore(db).insertAction(db, actionRow{
		Repo:    repo,
		Target:  target,
		Kind:    actionKindLand,
		Intent:  string(rawIntent),
		Result:  string(rawResult),
		Status:  string(actionFailed),
		Created: managerTestNow,
	})
	if err != nil {
		t.Fatalf("inserting land action: %v", err)
	}
	return id
}

func isolationNewService(t *testing.T, db *gorm.DB, project external.Project, cfg Config, clk *statusTestClock) *Service {
	t.Helper()
	managerTestUseBaselineSeams(t)
	if clk == nil {
		clk = &statusTestClock{now: statusTestNow}
	}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: &statusTestExternal{},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   newStatusTestGitHub(),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), statusTestHang)
		defer cancel()
		_ = svc.Stop(ctx)
	})
	return svc
}

// TestManagerStatusSeamRegistration verifies the registration helper assigns
// only the status source hook, is idempotent, and the adapter is nil-safe.
func TestManagerStatusSeamRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newStatusSource == nil {
		t.Fatal("init did not register runtimeSeams.newStatusSource")
	}

	stageSentinel := seamTestStages{}
	arbiterSentinel := func(*Service) failureArbiterRuntime { return nil }
	actionSentinel := func(*Service) actionRuntime { return nil }
	registerSentinel := func(*Service, failureArbiterRuntime, actionRuntime) {}
	extensionSentinel := func(*Service, failureArbiterRuntime, actionRuntime) tickExtension {
		return noopTickExtension{}
	}
	cleanupSentinel := func(*Service) backgroundService { return nil }
	pollerSentinel := func(*Service, failureArbiterRuntime) backgroundService { return nil }
	followerSentinel := func(*Service) backgroundService { return nil }
	hooksSentinel := func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
		return runtimePostCommitHooks{}
	}
	runTickSentinel := func(*targetActor, context.Context) error { return nil }
	tryTickSentinel := func(*targetActor, context.Context) (bool, error) { return false, nil }
	bootstrapSentinel := func(*Service, context.Context) {}

	runtimeSeams = runtimeHooks{
		newArbiter:           arbiterSentinel,
		newActionExecutor:    actionSentinel,
		registerCheckActions: registerSentinel,
		newTickExtension:     extensionSentinel,
		newCleanupLoop:       cleanupSentinel,
		newCapacityPoller:    pollerSentinel,
		newRunFollower:       followerSentinel,
		newPostCommitHooks:   hooksSentinel,
		stages:               stageSentinel,
		runTick:              runTickSentinel,
		tryTick:              tryTickSentinel,
		bootstrapRuntime:     bootstrapSentinel,
	}

	registerManagerStatusSeams()
	if runtimeSeams.newStatusSource == nil {
		t.Fatal("registerManagerStatusSeams left newStatusSource nil")
	}
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"newArbiter", runtimeSeams.newArbiter, arbiterSentinel},
		{"newActionExecutor", runtimeSeams.newActionExecutor, actionSentinel},
		{"registerCheckActions", runtimeSeams.registerCheckActions, registerSentinel},
		{"newTickExtension", runtimeSeams.newTickExtension, extensionSentinel},
		{"newCleanupLoop", runtimeSeams.newCleanupLoop, cleanupSentinel},
		{"newCapacityPoller", runtimeSeams.newCapacityPoller, pollerSentinel},
		{"newRunFollower", runtimeSeams.newRunFollower, followerSentinel},
		{"newPostCommitHooks", runtimeSeams.newPostCommitHooks, hooksSentinel},
		{"runTick", runtimeSeams.runTick, runTickSentinel},
		{"tryTick", runtimeSeams.tryTick, tryTickSentinel},
		{"bootstrapRuntime", runtimeSeams.bootstrapRuntime, bootstrapSentinel},
	}
	for _, check := range checks {
		if got, want := isolationFuncPointer(check.got), isolationFuncPointer(check.want); got != want {
			t.Errorf("%s pointer = %x, want sentinel %x", check.name, got, want)
		}
	}
	if runtimeSeams.stages != stageSentinel {
		t.Errorf("stages = %T, want sentinel seamTestStages", runtimeSeams.stages)
	}

	firstPointer := isolationFuncPointer(runtimeSeams.newStatusSource)
	registerManagerStatusSeams()
	if secondPointer := isolationFuncPointer(runtimeSeams.newStatusSource); secondPointer != firstPointer {
		t.Errorf("second registration pointer = %x, want idempotent %x", secondPointer, firstPointer)
	}
	if runtimeSeams.stages != stageSentinel || isolationFuncPointer(runtimeSeams.newArbiter) != isolationFuncPointer(arbiterSentinel) {
		t.Error("second registration overwrote sentinel hooks")
	}

	nilSource := runtimeSeams.newStatusSource(nil)
	if nilSource == nil {
		t.Fatal("newStatusSource(nil) = nil, want nil-safe statusSource")
	}
	_ = nilSource.Resources("main")
	if info, err := nilSource.SegmentRuntime(nil, segmentRow{}); err != nil || info != (segmentRuntimeInfo{}) {
		t.Errorf("nil source SegmentRuntime = (%+v, %v), want zero and nil", info, err)
	}
	if info, err := nilSource.TargetRuntime(nil, targetRow{}); err != nil || !reflect.DeepEqual(info, targetRuntimeInfo{}) {
		t.Errorf("nil source TargetRuntime = (%+v, %v), want zero and nil", info, err)
	}

	svc := &Service{}
	typed := runtimeSeams.newStatusSource(svc)
	source, ok := typed.(*serviceStatusSource)
	if !ok || source.svc != svc {
		t.Fatalf("newStatusSource(service) = %T %+v, want *serviceStatusSource for service", typed, typed)
	}
	_ = source.Resources("main")
	if info, err := source.SegmentRuntime(nil, segmentRow{State: "accepted"}); err != nil || info != (segmentRuntimeInfo{}) {
		t.Errorf("service source SegmentRuntime = (%+v, %v), want zero and nil", info, err)
	}
	if _, err := source.TargetRuntime(nil, targetRow{}); err != nil {
		t.Errorf("service source TargetRuntime error = %v", err)
	}
	if blocked, detail := source.resourceBlocked(segmentRow{State: "accepted"}); blocked || detail != "" {
		t.Errorf("service source resourceBlocked = (%v, %q), want false empty", blocked, detail)
	}
}

// TestStatusSourceRegistration verifies Service.New wires the registered
// default status source and that a hook override is consumed by Status.
func TestStatusSourceRegistration(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	if saved.newStatusSource == nil {
		t.Fatal("init did not register runtimeSeams.newStatusSource")
	}

	t.Run("init registration is wired through Service.New", func(t *testing.T) {
		runtimeSeams = saved
		db := newStoreTestDB(t)
		cfg := statusTestConfig()
		cfg.SelfHostedLabels = []string{"linux-reg"}
		svc := isolationNewService(t, db, statusTestProject(), cfg, &statusTestClock{now: statusTestNow})
		source, ok := svc.statusSource.(*serviceStatusSource)
		if !ok || source.svc != svc {
			t.Fatalf("service statusSource = %T %+v, want *serviceStatusSource for service", svc.statusSource, svc.statusSource)
		}
		if svc.resolveStatusSource() != svc.statusSource {
			t.Errorf("resolveStatusSource = %T, want wired source", svc.resolveStatusSource())
		}
		head := "abcdef0123456789abcdef0123456789abcdef01"
		isolationSetTargetHead(t, db, svc.repoKey(), "main", head)
		resp, err := svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if _, ok := resp.Resources[arbiterHostedPool]; !ok {
			t.Errorf("resources = %+v, want hosted pool", resp.Resources)
		}
		if _, ok := resp.Resources["linux-reg"]; !ok {
			t.Errorf("resources = %+v, want configured self-hosted label", resp.Resources)
		}
	})

	t.Run("custom hook is consumed by Service and Status", func(t *testing.T) {
		seams := saved
		var hooked *Service
		fake := &statusTestSource{
			resources: map[string]ResourceStatus{"hook-pool": {Pending: 3, Available: statusTestIntPtr(1)}},
		}
		seams.newStatusSource = func(s *Service) statusSource {
			hooked = s
			return fake
		}
		runtimeSeams = seams
		db := newStoreTestDB(t)
		svc := isolationNewService(t, db, statusTestProject(), statusTestConfig(), &statusTestClock{now: statusTestNow})
		if hooked != svc {
			t.Errorf("hook service = %v, want %v", hooked, svc)
		}
		if svc.statusSource != statusSource(fake) || svc.resolveStatusSource() != statusSource(fake) {
			t.Fatalf("statusSource = %T, want injected fake", svc.statusSource)
		}
		head := "abcdef0123456789abcdef0123456789abcdef01"
		isolationSetTargetHead(t, db, svc.repoKey(), "main", head)
		resp, err := svc.Status(context.Background(), StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if _, ok := resp.Resources["hook-pool"]; !ok {
			t.Errorf("resources = %+v, want hook-pool from injected source", resp.Resources)
		}
	})
}

// TestStatusIsolationReadOnlyAndScoped checks two Services with the same target
// name read only their own project rows and leave persisted state unchanged.
func TestStatusIsolationReadOnlyAndScoped(t *testing.T) {
	db := newStoreTestDB(t)
	cfgA := statusTestConfig()
	cfgA.SelfHostedLabels = []string{"linux-alpha"}
	cfgB := statusTestConfig()
	cfgB.SelfHostedLabels = []string{"linux-beta"}
	svcA := isolationNewService(t, db, external.Project{ID: 1201, Name: "acme/alpha", Target: "main"}, cfgA, &statusTestClock{now: statusTestNow})
	svcB := isolationNewService(t, db, external.Project{ID: 1202, Name: "acme/beta", Target: "main"}, cfgB, &statusTestClock{now: statusTestNow})

	headA := "aaaa000000000000000000000000000000000001"
	headB := "bbbb000000000000000000000000000000000002"
	targetBeforeA := isolationSetTargetHead(t, db, svcA.repoKey(), "main", headA)
	targetBeforeB := isolationSetTargetHead(t, db, svcB.repoKey(), "main", headB)
	segA := isolationInsertSegment(t, db, svcA.repoKey(), "main", "train/main/shared", "seg-head-a", "passed")
	segB := isolationInsertSegment(t, db, svcB.repoKey(), "main", "train/main/shared", "seg-head-b", "accepted")
	isolationSeedLandAction(t, db, svcA.repoKey(), "main", segA, actionResult{
		Error:     "protected rule for alpha",
		ErrorKind: "branch-protected",
	})

	respA, err := svcA.Status(context.Background(), StatusRequest{Target: "main", Project: "acme/beta"})
	if err != nil {
		t.Fatalf("Status alpha: %v", err)
	}
	if respA.Target != "main" || respA.TargetHead != headA || len(respA.Segments) != 1 {
		t.Fatalf("alpha snapshot = %+v, want target head %s with one segment", respA, headA)
	}
	if got := respA.Segments[0]; got.SegmentID != segA.ID || got.Head != "seg-head-a" || got.State != "passed" {
		t.Errorf("alpha segment = %+v, want alpha segment", got)
	}
	if got := respA.Segments[0]; got.BlockedBy != statusBlockedBranchProtected || got.BlockedDetail == nil || *got.BlockedDetail != "protected rule for alpha" {
		t.Errorf("alpha segment block = %s/%v, want branch_protected detail", got.BlockedBy, got.BlockedDetail)
	}
	if _, ok := respA.Resources["linux-alpha"]; !ok {
		t.Errorf("alpha resources = %+v, want linux-alpha", respA.Resources)
	}
	if _, ok := respA.Resources["linux-beta"]; ok {
		t.Errorf("alpha resources leaked beta pool: %+v", respA.Resources)
	}

	respB, err := svcB.Status(context.Background(), StatusRequest{Target: "main", Project: "acme/alpha"})
	if err != nil {
		t.Fatalf("Status beta: %v", err)
	}
	if respB.Target != "main" || respB.TargetHead != headB || len(respB.Segments) != 1 {
		t.Fatalf("beta snapshot = %+v, want target head %s with one segment", respB, headB)
	}
	if got := respB.Segments[0]; got.SegmentID != segB.ID || got.Head != "seg-head-b" || got.State != "accepted" {
		t.Errorf("beta segment = %+v, want beta segment", got)
	}
	if got := respB.Segments[0]; got.BlockedBy != statusBlockedNone || got.BlockedDetail != nil {
		t.Errorf("beta segment block = %s/%v, want none", got.BlockedBy, got.BlockedDetail)
	}
	if _, ok := respB.Resources["linux-beta"]; !ok {
		t.Errorf("beta resources = %+v, want linux-beta", respB.Resources)
	}
	if _, ok := respB.Resources["linux-alpha"]; ok {
		t.Errorf("beta resources leaked alpha pool: %+v", respB.Resources)
	}

	// Status must be read-only: persisted target and segment state is unchanged.
	afterA, foundA, err := newStore(db).targetByKey(db, svcA.repoKey(), "main")
	if err != nil || !foundA {
		t.Fatalf("reloading alpha target: found=%v err=%v", foundA, err)
	}
	if afterA.TargetHead != targetBeforeA.TargetHead || afterA.NextBase != targetBeforeA.NextBase || afterA.LastLandedHead != targetBeforeA.LastLandedHead {
		t.Errorf("alpha target mutated by Status: before=%+v after=%+v", targetBeforeA, afterA)
	}
	afterB, foundB, err := newStore(db).targetByKey(db, svcB.repoKey(), "main")
	if err != nil || !foundB {
		t.Fatalf("reloading beta target: found=%v err=%v", foundB, err)
	}
	if afterB.TargetHead != targetBeforeB.TargetHead || afterB.NextBase != targetBeforeB.NextBase || afterB.LastLandedHead != targetBeforeB.LastLandedHead {
		t.Errorf("beta target mutated by Status: before=%+v after=%+v", targetBeforeB, afterB)
	}
}

// TestManagerIsolation checks two Manager runtimes with the same target name
// and distinct project IDs keep state, status and resources isolated.
func TestManagerIsolation(t *testing.T) {
	managerTestUseBaselineSeams(t)
	db := newStoreTestDB(t)
	ext := &managerTestExternal{}
	projectOne := external.Project{ID: 201, Name: "acme/one", Target: "main", Clone: "/tmp/one"}
	projectTwo := external.Project{ID: 202, Name: "acme/two", Target: "main", Clone: "/tmp/two"}
	ext.setProjects(projectOne, projectTwo)
	sess := &managerResolveSessions{}
	sess.setProjectFactory(func(explicit string) external.Project {
		switch explicit {
		case projectOne.Name:
			return projectOne
		case projectTwo.Name:
			return projectTwo
		default:
			return external.Project{}
		}
	})
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.DB = db
	opts.Sessions = sess
	opts.ConfigFor = func(project external.Project) (Config, error) {
		cfg := managerTestConfig(project)
		switch project.ID {
		case projectOne.ID:
			cfg.SelfHostedLabels = []string{"linux-one"}
		case projectTwo.ID:
			cfg.SelfHostedLabels = []string{"linux-two"}
		}
		return cfg, nil
	}
	manager, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, manager, nil)

	runtimes := managerTestRuntimeSnapshot(manager)
	rtOne, rtTwo := runtimes[projectOne.ID], runtimes[projectTwo.ID]
	if rtOne == nil || rtTwo == nil {
		t.Fatalf("runtimes = %+v, want both projects", runtimes)
	}
	if rtOne.svc == rtTwo.svc {
		t.Fatal("two projects share one Service")
	}
	if rtOne.svc.repoKey() != "project:201" || rtTwo.svc.repoKey() != "project:202" {
		t.Errorf("repo keys = %q/%q, want project:201/project:202", rtOne.svc.repoKey(), rtTwo.svc.repoKey())
	}
	for _, rt := range []*managerRuntime{rtOne, rtTwo} {
		source, ok := rt.svc.statusSource.(*serviceStatusSource)
		if !ok || source.svc != rt.svc {
			t.Errorf("project %d statusSource = %T %+v, want *serviceStatusSource for its service", rt.project.ID, rt.svc.statusSource, rt.svc.statusSource)
		}
	}

	headOne := "1111000000000000000000000000000000000001"
	headTwo := "2222000000000000000000000000000000000002"
	isolationSetTargetHead(t, db, rtOne.svc.repoKey(), "main", headOne)
	isolationSetTargetHead(t, db, rtTwo.svc.repoKey(), "main", headTwo)
	segOne := isolationInsertSegment(t, db, rtOne.svc.repoKey(), "main", "train/main/shared", "seg-head-one", "passed")
	segTwo := isolationInsertSegment(t, db, rtTwo.svc.repoKey(), "main", "train/main/shared", "seg-head-two", "accepted")
	isolationSeedLandAction(t, db, rtOne.svc.repoKey(), "main", segOne, actionResult{
		Error:     "protected rule for one",
		ErrorKind: "branch-protected",
	})

	respOne, err := rtOne.svc.Status(context.Background(), StatusRequest{Target: "main", Project: projectTwo.Name})
	if err != nil {
		t.Fatalf("Status project one: %v", err)
	}
	if respOne.TargetHead != headOne || len(respOne.Segments) != 1 || respOne.Segments[0].Head != "seg-head-one" {
		t.Fatalf("project one snapshot = %+v, want head-one state", respOne)
	}
	if got := respOne.Segments[0]; got.BlockedBy != statusBlockedBranchProtected || got.BlockedDetail == nil || *got.BlockedDetail != "protected rule for one" {
		t.Errorf("project one block = %s/%v, want branch_protected detail", got.BlockedBy, got.BlockedDetail)
	}
	if _, ok := respOne.Resources["linux-one"]; !ok {
		t.Errorf("project one resources = %+v, want linux-one", respOne.Resources)
	}
	if _, ok := respOne.Resources["linux-two"]; ok {
		t.Errorf("project one resources leaked project two pool: %+v", respOne.Resources)
	}

	respTwo, err := rtTwo.svc.Status(context.Background(), StatusRequest{Target: "main", Project: projectOne.Name})
	if err != nil {
		t.Fatalf("Status project two: %v", err)
	}
	if respTwo.TargetHead != headTwo || len(respTwo.Segments) != 1 || respTwo.Segments[0].Head != "seg-head-two" {
		t.Fatalf("project two snapshot = %+v, want head-two state", respTwo)
	}
	if got := respTwo.Segments[0]; got.SegmentID != segTwo.ID || got.State != "accepted" || got.BlockedBy != statusBlockedNone || got.BlockedDetail != nil {
		t.Errorf("project two segment = %+v, want unblocked accepted segment", got)
	}
	if _, ok := respTwo.Resources["linux-two"]; !ok {
		t.Errorf("project two resources = %+v, want linux-two", respTwo.Resources)
	}
	if _, ok := respTwo.Resources["linux-one"]; ok {
		t.Errorf("project two resources leaked project one pool: %+v", respTwo.Resources)
	}

	if _, found, lookupErr := rtOne.svc.store.segmentByID(db, rtOne.svc.repoKey(), segTwo.ID); lookupErr != nil || found {
		t.Errorf("project one store sees project two segment: found=%v err=%v", found, lookupErr)
	}
	if _, found, lookupErr := rtTwo.svc.store.segmentByID(db, rtTwo.svc.repoKey(), segOne.ID); lookupErr != nil || found {
		t.Errorf("project two store sees project one segment: found=%v err=%v", found, lookupErr)
	}
	segmentsOne, err := rtOne.svc.store.openSegments(db, rtOne.svc.repoKey(), "main")
	if err != nil || len(segmentsOne) != 1 || segmentsOne[0].ID != segOne.ID {
		t.Errorf("project one open segments = %+v err=%v, want only seg-one", segmentsOne, err)
	}
	managerTestStop(t, manager)
}

// TestManagerIsolationRenameRestartAndRemoval checks rename preserves the
// stable project key and state while restarting, clone/target changes stop the
// old Service before starting the new one, and removal stops and clears it.
func TestManagerIsolationRenameRestartAndRemoval(t *testing.T) {
	db := newStoreTestDB(t)
	ext := &managerTestExternal{}
	project := external.Project{ID: 301, Name: "acme/before", Target: "main", Clone: "/tmp/before"}
	ext.setProjects(project)
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.DB = db
	manager, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, manager, nil)

	first := managerTestRuntimeSnapshot(manager)[project.ID]
	if first == nil || !first.svc.started {
		t.Fatal("initial runtime missing or not started")
	}
	if first.svc.repoKey() != "project:301" {
		t.Fatalf("initial repoKey = %q, want project:301", first.svc.repoKey())
	}
	const targetHead = "3010000000000000000000000000000000000001"
	isolationSetTargetHead(t, db, first.svc.repoKey(), "main", targetHead)
	seg := isolationInsertSegment(t, db, first.svc.repoKey(), "main", "train/main/keep", "keep-head", "passed")

	eventsSince := func(mark int) []string {
		events := log.snapshot()
		if mark > len(events) {
			return nil
		}
		return events[mark:]
	}
	requireRestartOrder := func(previous *managerRuntime, events []string) {
		t.Helper()
		previous.svc.mu.Lock()
		started, actors := previous.svc.started, len(previous.svc.actors)
		previous.svc.mu.Unlock()
		if started || actors != 0 {
			t.Errorf("old service still running: started=%v actors=%d", started, actors)
		}
		if len(events) < 3 || events[0] != "stop:301" || events[1] != "new:301" || events[2] != "start:301" {
			t.Errorf("restart events = %v, want stop:301 before new:301/start:301", events)
		}
	}
	requirePersisted := func(rt *managerRuntime, wantHead string) {
		t.Helper()
		if rt == nil || rt.svc == nil {
			t.Fatal("runtime missing after transition")
		}
		if rt.svc.repoKey() != "project:301" {
			t.Errorf("repoKey = %q, want project:301", rt.svc.repoKey())
		}
		found, ok, err := rt.svc.store.segmentByID(db, "project:301", seg.ID)
		if err != nil || !ok || found.Head != seg.Head {
			t.Errorf("segment state not preserved: found=%v ok=%v err=%v", found, ok, err)
		}
		if wantHead != "" {
			resp, err := rt.svc.Status(context.Background(), StatusRequest{Target: "main"})
			if err != nil {
				t.Fatalf("Status after transition: %v", err)
			}
			if resp.TargetHead != wantHead || len(resp.Segments) != 1 || resp.Segments[0].SegmentID != seg.ID {
				t.Errorf("snapshot = %+v, want target head %s and persisted segment", resp, wantHead)
			}
		}
		source, ok := rt.svc.statusSource.(*serviceStatusSource)
		if !ok || source.svc != rt.svc {
			t.Errorf("statusSource = %T, want source bound to restarted service", rt.svc.statusSource)
		}
	}

	// Rename keeps the project ID key and persisted state, restarts Service.
	renamed := ext.projectSnapshot()[0]
	renamed.Name = "acme/after"
	ext.setProjects(renamed)
	mark := len(log.snapshot())
	manager.syncRegisteredProjects(context.Background())
	second := managerTestRuntimeSnapshot(manager)[project.ID]
	if second == nil || second.svc == first.svc {
		t.Fatal("rename did not replace the Service")
	}
	requireRestartOrder(first, eventsSince(mark))
	if second.svc.project.Name != "acme/after" {
		t.Errorf("renamed project name = %q, want acme/after", second.svc.project.Name)
	}
	requirePersisted(second, targetHead)
	// Also check that state is still not visible under a name-derived key.
	if _, found, err := second.svc.store.segmentByID(db, "acme/after", seg.ID); err != nil || found {
		t.Errorf("state found under name key: found=%v err=%v", found, err)
	}

	// Clone change stops old before starting new.
	cloneChanged := ext.projectSnapshot()[0]
	cloneChanged.Clone = "/tmp/moved"
	ext.setProjects(cloneChanged)
	mark = len(log.snapshot())
	manager.syncRegisteredProjects(context.Background())
	third := managerTestRuntimeSnapshot(manager)[project.ID]
	if third == nil || third.svc == second.svc {
		t.Fatal("clone change did not replace the Service")
	}
	requireRestartOrder(second, eventsSince(mark))
	if third.svc.project.Clone != "/tmp/moved" {
		t.Errorf("clone = %q, want /tmp/moved", third.svc.project.Clone)
	}
	requirePersisted(third, targetHead)

	// Target change stops old before starting new.
	targetChanged := ext.projectSnapshot()[0]
	targetChanged.Target = "release"
	ext.setProjects(targetChanged)
	mark = len(log.snapshot())
	manager.syncRegisteredProjects(context.Background())
	fourth := managerTestRuntimeSnapshot(manager)[project.ID]
	if fourth == nil || fourth.svc == third.svc {
		t.Fatal("target change did not replace the Service")
	}
	requireRestartOrder(third, eventsSince(mark))
	if fourth.svc.project.Target != "release" || fourth.svc.cfg.DefaultTarget != "release" {
		t.Errorf("target change not applied: project=%q cfg=%q", fourth.svc.project.Target, fourth.svc.cfg.DefaultTarget)
	}
	requirePersisted(fourth, targetHead)

	// Removal stops and clears the runtime.
	ext.setProjects()
	mark = len(log.snapshot())
	manager.syncRegisteredProjects(context.Background())
	if got := managerTestRuntimeSnapshot(manager)[project.ID]; got != nil {
		t.Errorf("removed runtime still present: %+v", got)
	}
	fourth.svc.mu.Lock()
	started, actors := fourth.svc.started, len(fourth.svc.actors)
	fourth.svc.mu.Unlock()
	if started || actors != 0 {
		t.Errorf("removed service running: started=%v actors=%d", started, actors)
	}
	removedEvents := eventsSince(mark)
	if len(removedEvents) == 0 || removedEvents[0] != "stop:301" {
		t.Errorf("removal events = %v, want stop:301", removedEvents)
	}
	for _, event := range removedEvents {
		if event == "new:301" || event == "start:301" {
			t.Errorf("removal restarted runtime: %v", removedEvents)
		}
	}
	managerTestStop(t, manager)
}

// TestManagerShutdownRefusesResolveAndNoLeak checks Stop during an in-flight
// Resolve refuses the result, later Resolves are refused, and goroutines exit.
func TestManagerShutdownRefusesResolveAndNoLeak(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	project := external.Project{ID: 501, Name: "acme/shutdown", Target: "main", Clone: "/tmp/shutdown"}
	ext.setProjects(project)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	sess := &managerResolveSessions{}
	sess.mu.Lock()
	sess.fn = func(context.Context, *gorm.DB, string) (external.Project, error) {
		enterOnce.Do(func() { close(entered) })
		<-release
		return project, nil
	}
	sess.mu.Unlock()
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	manager, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	baseline := coreTestSettledGoroutines(t)
	managerTestStart(t, manager, nil)
	rt := managerTestRuntimeSnapshot(manager)[project.ID]
	if rt == nil {
		t.Fatal("project runtime missing after Start")
	}

	type resolveOutcome struct {
		svc *Service
		err error
	}
	resolved := make(chan resolveOutcome, 1)
	go func() {
		svc, resolveErr := manager.Resolve(context.Background(), project.Name)
		resolved <- resolveOutcome{svc: svc, err: resolveErr}
	}()
	select {
	case <-entered:
	case <-time.After(managerTestHang):
		t.Fatal("Resolve did not reach ProjectOf")
	}

	stopDone := make(chan error, 1)
	go func() { stopDone <- manager.Stop(context.Background()) }()
	var stopErr error
	select {
	case stopErr = <-stopDone:
	case <-time.After(managerTestHang):
		t.Fatal("Stop did not finish while Resolve waited in ProjectOf")
	}
	if stopErr != nil {
		t.Errorf("Stop() error = %v", stopErr)
	}
	rt.svc.mu.Lock()
	started, actors := rt.svc.started, len(rt.svc.actors)
	rt.svc.mu.Unlock()
	if started || actors != 0 {
		t.Errorf("service after Stop: started=%v actors=%d", started, actors)
	}
	if len(managerTestRuntimeSnapshot(manager)) != 0 {
		t.Error("runtimes not cleared by Stop")
	}

	close(release)
	select {
	case outcome := <-resolved:
		if outcome.svc != nil {
			t.Errorf("Resolve during Stop returned service %v, want nil", outcome.svc)
		}
		managerResolveRequireBaseProblem(t, outcome.err, "train is stopping")
	case <-time.After(managerTestHang):
		t.Fatal("Resolve did not finish after Stop")
	}
	if calls := sess.callCount(); calls != 1 {
		t.Errorf("ProjectOf calls = %d, want 1", calls)
	}

	svc, err := manager.Resolve(context.Background(), project.Name)
	if svc != nil {
		t.Errorf("Resolve after Stop returned service %v, want nil", svc)
	}
	managerResolveRequireBaseProblem(t, err, "train is stopping")
	if calls := sess.callCount(); calls != 1 {
		t.Errorf("Resolve after Stop called ProjectOf: calls = %d, want 1", calls)
	}
	if len(managerTestRuntimeSnapshot(manager)) != 0 {
		t.Error("Resolve after Stop created a runtime")
	}
	if err := manager.Stop(context.Background()); err != nil {
		t.Errorf("second Stop() error = %v", err)
	}
	coreTestWaitGoroutinesAtMost(t, baseline+1, "manager shutdown")
}

// TestManagerRaceConcurrentResolveSyncStop races Resolve, project sync and
// Stop to exercise state transitions under the race detector.
func TestManagerRaceConcurrentResolveSyncStop(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	projectOne := external.Project{ID: 601, Name: "acme/race-one", Target: "main", Clone: "/tmp/race-one"}
	projectTwo := external.Project{ID: 602, Name: "acme/race-two", Target: "main", Clone: "/tmp/race-two"}
	ext.setProjects(projectOne, projectTwo)
	sess := &managerResolveSessions{}
	sess.setProjectFactory(func(explicit string) external.Project {
		switch explicit {
		case projectOne.Name:
			return projectOne
		case projectTwo.Name:
			return projectTwo
		default:
			return external.Project{}
		}
	})
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	manager, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, manager, nil)

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	names := []string{projectOne.Name, projectTwo.Name}
	for i := 0; i < 8; i++ {
		name := names[i%len(names)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				svc, resolveErr := manager.Resolve(context.Background(), name)
				if resolveErr != nil {
					var perr *problem.Error
					if !errors.As(resolveErr, &perr) || perr == nil || perr.Detail != errManagerStopping.Error() {
						errs <- fmt.Errorf("Resolve(%s): %w", name, resolveErr)
						return
					}
					if svc != nil {
						errs <- fmt.Errorf("Resolve(%s) returned service with stopping error", name)
						return
					}
					continue
				}
				if svc == nil {
					errs <- fmt.Errorf("Resolve(%s) returned nil service and nil error", name)
					return
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				manager.syncRegisteredProjects(context.Background())
			}
		}()
	}
	stopDone := make(chan error, 1)
	go func() {
		<-start
		stopDone <- manager.Stop(context.Background())
	}()
	close(start)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(managerTestHang):
		t.Fatal("concurrent operations did not finish")
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Errorf("Stop() error = %v", err)
		}
	case <-time.After(managerTestHang):
		t.Fatal("Stop did not finish")
	}
	close(errs)
	for err := range errs {
		t.Errorf("concurrent operation error: %v", err)
	}
	if len(managerTestRuntimeSnapshot(manager)) != 0 {
		t.Error("runtimes not cleared after concurrent Stop")
	}
	if err := manager.Stop(context.Background()); err != nil {
		t.Errorf("idempotent Stop() error = %v", err)
	}
}
