package train

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

const subscribeTestTimeout = 5 * time.Second

func subscribeTestManager(t *testing.T, db *gorm.DB, cfgFor func(external.Project) (Config, error), projects ...external.Project) (*Manager, *managerTestExternal) {
	t.Helper()
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	if cfgFor == nil {
		cfgFor = func(project external.Project) (Config, error) {
			return managerTestConfig(project), nil
		}
	}
	ext := &managerTestExternal{}
	ext.setProjects(projects...)
	m, err := NewManager(ManagerOptions{
		DB:       db,
		External: ext,
		Sessions: &managerTestSessions{},
		Clock:    newManagerTestClock(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ConfigFor: func(project external.Project) (Config, error) {
			return cfgFor(project)
		},
		ProjectSyncInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return m, ext
}

func subscribeTestRuntime(t *testing.T, m *Manager, id external.ProjectID) *managerRuntime {
	t.Helper()
	rt := managerTestRuntimeSnapshot(m)[id]
	if rt == nil {
		t.Fatalf("project %d runtime missing", id)
	}
	return rt
}

func subscribeTestActor(t *testing.T, svc *Service, target string) *targetActor {
	t.Helper()
	actor, ok := svc.actorByTarget(target)
	if !ok || actor == nil {
		t.Fatalf("target %s actor missing", target)
	}
	return actor
}

func subscribeTestInvalidEventDraft(at time.Time) EventDraft {
	return EventDraft{
		Type: "",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at,
			RequestedBy:   "tester",
		},
	}
}

func subscribeTestRequireAppendFailure(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("commit error = nil, want append failure")
	}
	if !strings.Contains(err.Error(), "event type is required") {
		t.Fatalf("commit error = %v, want event type is required", err)
	}
}

func subscribeTestCommitDraft(t *testing.T, actor *targetActor, at time.Time) commitResult {
	t.Helper()
	result, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(at, "subscribe-test"))
		return nil
	})
	if err != nil {
		t.Fatalf("commit draft: %v", err)
	}
	if len(result.Events) != 1 {
		t.Fatalf("commit result events = %d, want 1", len(result.Events))
	}
	return result
}

func subscribeTestExpectSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatalf("%s: channel closed unexpectedly", what)
		}
	case <-time.After(subscribeTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func subscribeTestExpectNoSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("%s: unexpected signal", what)
		}
		t.Fatalf("%s: channel closed unexpectedly", what)
	default:
	}
}

func subscribeTestExpectClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("%s: received signal, want closed channel", what)
		}
	case <-time.After(subscribeTestTimeout):
		t.Fatalf("timed out waiting for %s to close", what)
	}
}

func TestManagerSubscribeChannelsSignalsAndCoalescing(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(7, "acme/app"))

	first := m.Subscribe()
	second := m.Subscribe()
	if first == second {
		t.Fatal("Subscribe returned the same channel twice")
	}
	for i, ch := range []<-chan struct{}{first, second} {
		if ch == nil {
			t.Fatalf("subscriber %d channel is nil", i)
		}
		if cap(ch) != 1 {
			t.Fatalf("subscriber %d capacity = %d, want 1", i, cap(ch))
		}
		subscribeTestExpectNoSignal(t, ch, "initial subscriber signal")
	}

	managerTestStart(t, m, nil)
	actor := subscribeTestActor(t, subscribeTestRuntime(t, m, 7).svc, "main")

	subscribeTestCommitDraft(t, actor, storeTestBaseTime.Add(time.Second))
	for _, ch := range []<-chan struct{}{first, second} {
		subscribeTestExpectSignal(t, ch, "committed event signal")
		subscribeTestExpectNoSignal(t, ch, "duplicate signal for one commit")
	}

	late := m.Subscribe()
	if late == first || late == second {
		t.Fatal("late Subscribe returned an existing channel")
	}
	if cap(late) != 1 {
		t.Fatalf("late channel capacity = %d, want 1", cap(late))
	}
	subscribeTestExpectNoSignal(t, late, "late subscriber historical signal")

	subscribeTestCommitDraft(t, actor, storeTestBaseTime.Add(2*time.Second))
	// Leave the first signal unread, then commit again: the send coalesces.
	subscribeTestCommitDraft(t, actor, storeTestBaseTime.Add(3*time.Second))
	for name, ch := range map[string]<-chan struct{}{"first": first, "second": second, "late": late} {
		subscribeTestExpectSignal(t, ch, name+" coalesced signal")
		subscribeTestExpectNoSignal(t, ch, name+" second pending signal after coalescing")
	}

	originalCallback := actor.s.onEventsCommitted
	var callbackCalls atomic.Int32
	actor.s.onEventsCommitted = func() {
		callbackCalls.Add(1)
		originalCallback()
	}

	emptySignal := actor.eventSignal()
	emptyResult, err := actor.commit(context.Background(), func(_ *gorm.DB, _ *eventBatch) error {
		return nil
	})
	if err != nil {
		t.Fatalf("empty commit: %v", err)
	}
	if len(emptyResult.Events) != 0 {
		t.Fatalf("empty commit events = %d, want 0", len(emptyResult.Events))
	}
	actorTestWaitSignal(t, emptySignal, "event waiter wake on empty commit")
	subscribeTestExpectNoSignal(t, first, "empty commit signal")
	subscribeTestExpectNoSignal(t, late, "empty commit late signal")

	boom := errors.New("boom")
	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(4*time.Second), "rollback"))
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("rolled back commit error = %v, want %v", err, boom)
	}
	subscribeTestExpectNoSignal(t, first, "rollback signal")
	subscribeTestExpectNoSignal(t, late, "rollback late signal")

	oldestBefore, latestBefore, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds before append failure: %v", err)
	}
	rowBefore, found, err := actor.s.store.targetByKey(db, actor.repo, actor.target)
	if err != nil || !found {
		t.Fatalf("loading target before append failure: found=%v err=%v", found, err)
	}
	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(4*time.Second), "append-failure"))
		b.Add(subscribeTestInvalidEventDraft(storeTestBaseTime.Add(5 * time.Second)))
		return nil
	}, nil)
	subscribeTestRequireAppendFailure(t, err)
	subscribeTestExpectNoSignal(t, first, "append failure signal")
	subscribeTestExpectNoSignal(t, late, "append failure late signal")
	if got := callbackCalls.Load(); got != 0 {
		t.Errorf("post-commit callback calls after rollbacks = %d, want 0", got)
	}
	oldestAfter, latestAfter, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds after append failure: %v", err)
	}
	if oldestAfter != oldestBefore || latestAfter != latestBefore {
		t.Errorf("SourceBounds after append failure = %d/%d, want %d/%d", oldestAfter, latestAfter, oldestBefore, latestBefore)
	}
	rowAfter, found, err := actor.s.store.targetByKey(db, actor.repo, actor.target)
	if err != nil || !found {
		t.Fatalf("loading target after append failure: found=%v err=%v", found, err)
	}
	if rowAfter.LastCursor != rowBefore.LastCursor {
		t.Errorf("target last_cursor after append failure = %d, want %d", rowAfter.LastCursor, rowBefore.LastCursor)
	}

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("SourceEvents returned %d events, want 3", len(events))
	}
	for i, event := range events {
		if event.Project != external.ProjectID(7) || event.Target != "main" || event.Type != eventTypeTargetPaused {
			t.Errorf("SourceEvents[%d] = %+v, want paused event for project 7 main", i, event)
		}
	}
	managerTestStop(t, m)
}

func TestManagerSubscribeRollbackAndCleanupNoSignal(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(8, "acme/app"))
	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	rt := subscribeTestRuntime(t, m, 8)
	actor := subscribeTestActor(t, rt.svc, "main")

	committed := subscribeTestCommitDraft(t, actor, storeTestBaseTime.Add(time.Second))
	subscribeTestExpectSignal(t, ch, "committed event signal")

	originalCallback := actor.s.onEventsCommitted
	var callbackCalls atomic.Int32
	actor.s.onEventsCommitted = func() {
		callbackCalls.Add(1)
		originalCallback()
	}
	oldestBefore, latestBefore, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds before rollbacks: %v", err)
	}
	rowBefore, found, err := actor.s.store.targetByKey(db, actor.repo, actor.target)
	if err != nil || !found {
		t.Fatalf("loading target before rollbacks: found=%v err=%v", found, err)
	}

	boom := errors.New("transaction callback failed")
	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(2*time.Second), "rollback"))
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("rolled back commit error = %v, want %v", err, boom)
	}
	subscribeTestExpectNoSignal(t, ch, "rolled back event signal")

	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(2*time.Second), "append-failure"))
		b.Add(subscribeTestInvalidEventDraft(storeTestBaseTime.Add(3 * time.Second)))
		return nil
	}, nil)
	subscribeTestRequireAppendFailure(t, err)
	subscribeTestExpectNoSignal(t, ch, "append failure event signal")
	if got := callbackCalls.Load(); got != 0 {
		t.Errorf("post-commit callback calls after rollbacks = %d, want 0", got)
	}
	oldestAfter, latestAfter, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds after rollbacks: %v", err)
	}
	if oldestAfter != oldestBefore || latestAfter != latestBefore {
		t.Errorf("SourceBounds after rollbacks = %d/%d, want %d/%d", oldestAfter, latestAfter, oldestBefore, latestBefore)
	}
	rowAfter, found, err := actor.s.store.targetByKey(db, actor.repo, actor.target)
	if err != nil || !found {
		t.Fatalf("loading target after rollbacks: found=%v err=%v", found, err)
	}
	if rowAfter.LastCursor != rowBefore.LastCursor {
		t.Errorf("target last_cursor after rollbacks = %d, want %d", rowAfter.LastCursor, rowBefore.LastCursor)
	}
	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents: %v", err)
	}
	if len(events) != 1 || events[0].ID != committed.Events[0].ID {
		t.Fatalf("SourceEvents after rollback = %+v, want only event %d", events, committed.Events[0].ID)
	}

	loop := newCleanupLoop(rt.svc)
	if _, _, _, err := loop.deleteEventsInBatches(context.Background(), "repo = ? AND id = ?", rt.svc.repoKey(), committed.Events[0].ID); err != nil {
		t.Fatalf("deleting cleanup events: %v", err)
	}
	subscribeTestExpectNoSignal(t, ch, "cleanup deletion signal")
	events, err = m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after cleanup: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("SourceEvents after cleanup = %+v, want empty", events)
	}
	managerTestStop(t, m)
}

func TestManagerSubscribeProjectOperations(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(9, "acme/app"))
	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	svc := subscribeTestRuntime(t, m, 9).svc
	ctx := context.Background()

	if _, err := svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "tester", Reason: "maintenance"}); err != nil {
		t.Fatalf("Pause() error = %v", err)
	}
	subscribeTestExpectSignal(t, ch, "pause event signal")
	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after pause: %v", err)
	}
	if len(events) != 1 || events[0].Type != eventTypeTargetPaused || events[0].Project != external.ProjectID(9) {
		t.Fatalf("SourceEvents after pause = %+v, want target_paused for project 9", events)
	}

	if _, err := svc.Resume(ctx, ResumeRequest{Target: "main", RequestedBy: "tester", Reason: "ready"}); err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	subscribeTestExpectSignal(t, ch, "resume event signal")
	events, err = m.SourceEvents(db, events[0].ID, 10)
	if err != nil {
		t.Fatalf("SourceEvents after resume: %v", err)
	}
	if len(events) != 1 || events[0].Type != eventTypeTargetResumed {
		t.Fatalf("SourceEvents after resume = %+v, want target_resumed", events)
	}
	managerTestStop(t, m)
}

func TestManagerSubscribeUnreadDoesNotBlockCommits(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(10, "acme/app"))
	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	actor := subscribeTestActor(t, subscribeTestRuntime(t, m, 10).svc, "main")

	for i := 0; i < 10; i++ {
		done := make(chan error, 1)
		at := storeTestBaseTime.Add(time.Duration(i) * time.Second)
		go func() {
			_, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
				b.Add(actorTestPausedDraft(at, "unread"))
				return nil
			})
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("commit %d error = %v", i, err)
			}
		case <-time.After(subscribeTestTimeout):
			t.Fatalf("commit %d blocked with an unread subscriber", i)
		}
	}
	subscribeTestExpectSignal(t, ch, "coalesced unread signal")
	subscribeTestExpectNoSignal(t, ch, "second pending unread signal")
	managerTestStop(t, m)
}

func TestManagerSubscribeRuntimeReplacement(t *testing.T) {
	db := newStoreTestDB(t)
	project := managerTestProject(11, "acme/app")
	m, ext := subscribeTestManager(t, db, nil, project)
	ch := m.Subscribe()
	managerTestStart(t, m, nil)

	first := subscribeTestRuntime(t, m, 11)
	subscribeTestCommitDraft(t, subscribeTestActor(t, first.svc, "main"), storeTestBaseTime.Add(time.Second))
	subscribeTestExpectSignal(t, ch, "first runtime event signal")

	moved := project
	moved.Clone = "/tmp/acme/app-moved"
	ext.setProjects(moved)
	m.syncRegisteredProjects(context.Background())

	second := subscribeTestRuntime(t, m, 11)
	if second.svc == first.svc {
		t.Fatal("runtime was not replaced after project metadata change")
	}
	if second.svc.onEventsCommitted == nil {
		t.Fatal("replacement runtime has no event commit callback")
	}
	subscribeTestCommitDraft(t, subscribeTestActor(t, second.svc, "main"), storeTestBaseTime.Add(2*time.Second))
	subscribeTestExpectSignal(t, ch, "replacement runtime event signal")

	late := m.Subscribe()
	subscribeTestExpectNoSignal(t, late, "late subscriber historical signal across replacement")
	subscribeTestCommitDraft(t, subscribeTestActor(t, second.svc, "main"), storeTestBaseTime.Add(3*time.Second))
	subscribeTestExpectSignal(t, ch, "post-replacement event signal")
	subscribeTestExpectSignal(t, late, "late subscriber post-replacement signal")

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("SourceEvents returned %d events, want 3", len(events))
	}
	managerTestStop(t, m)
}

func TestManagerSubscribeStopAndRestart(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(12, "acme/app"))
	ch1 := m.Subscribe()
	ch2 := m.Subscribe()
	managerTestStart(t, m, nil)
	oldActor := subscribeTestActor(t, subscribeTestRuntime(t, m, 12).svc, "main")

	managerTestStop(t, m)
	subscribeTestExpectClosed(t, ch1, "first subscriber after Stop")
	subscribeTestExpectClosed(t, ch2, "second subscriber after Stop")

	_, err := oldActor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "after-stop"))
		return nil
	})
	if err == nil {
		t.Fatal("commit on stopped runtime unexpectedly succeeded")
	}
	m.notifyEventCommitted()

	afterStop := m.Subscribe()
	if afterStop == nil || cap(afterStop) != 1 {
		t.Fatalf("Subscribe after Stop = %v cap %d, want capacity-1 channel", afterStop, cap(afterStop))
	}
	subscribeTestExpectNoSignal(t, afterStop, "Subscribe after Stop initial signal")

	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Manager.Start() after Stop error = %v", err)
	}
	restarted := subscribeTestRuntime(t, m, 12)
	if restarted.svc.onEventsCommitted == nil {
		t.Fatal("restarted runtime has no event commit callback")
	}
	subscribeTestCommitDraft(t, subscribeTestActor(t, restarted.svc, "main"), storeTestBaseTime.Add(2*time.Second))
	subscribeTestExpectSignal(t, afterStop, "post-restart event signal")

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after restart: %v", err)
	}
	if len(events) != 1 || events[0].Project != external.ProjectID(12) {
		t.Fatalf("SourceEvents after restart = %+v, want one project 12 event", events)
	}
	managerTestStop(t, m)
}

func TestManagerSubscribeConcurrentWithStop(t *testing.T) {
	db := newStoreTestDB(t)
	m, _ := subscribeTestManager(t, db, nil, managerTestProject(13, "acme/app"))
	managerTestStart(t, m, nil)
	svc := subscribeTestRuntime(t, m, 13).svc
	actor := subscribeTestActor(t, svc, "main")

	// Pause the first post-commit notification so the Subscribe loop can wait
	// for the commit transaction to finish before its second half.
	notifyReached := make(chan struct{})
	releaseNotify := make(chan struct{})
	var notifyOnce atomic.Bool
	originalCallback := svc.onEventsCommitted
	svc.onEventsCommitted = func() {
		if notifyOnce.CompareAndSwap(false, true) {
			close(notifyReached)
			<-releaseNotify
		}
		originalCallback()
	}

	commitEntered := make(chan struct{})
	releaseCommit := make(chan struct{})
	commitResultCh := make(chan error, 1)
	go func() {
		for i := 0; i < 20; i++ {
			at := storeTestBaseTime.Add(time.Duration(i) * time.Second)
			_, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
				if i == 0 {
					close(commitEntered)
					<-releaseCommit
				}
				b.Add(actorTestPausedDraft(at, "concurrent"))
				return nil
			})
			if err != nil {
				commitResultCh <- err
				return
			}
		}
		commitResultCh <- nil
	}()
	select {
	case <-commitEntered:
	case <-time.After(subscribeTestTimeout):
		t.Fatal("timed out waiting for commit to enter its transaction")
	}

	startSubscribing := make(chan struct{})
	subscribed := make(chan []<-chan struct{}, 1)
	go func() {
		<-startSubscribing
		channels := make([]<-chan struct{}, 0, 40)
		for i := 0; i < 40; i++ {
			if i == 20 {
				<-notifyReached
			}
			ch := m.Subscribe()
			channels = append(channels, ch)
			select {
			case _, ok := <-ch:
				if ok {
					// A signal was delivered before Stop closed the channel.
				}
			default:
			}
		}
		subscribed <- channels
	}()

	stopCtx, cancel := context.WithTimeout(context.Background(), managerTestHang)
	defer cancel()
	stopDone := make(chan error, 1)
	go func() { stopDone <- m.Stop(stopCtx) }()
	close(startSubscribing)
	close(releaseCommit)

	select {
	case <-notifyReached:
	case <-time.After(subscribeTestTimeout):
		t.Fatal("timed out waiting for commit notification")
	}
	// The Subscribe loop still has twenty calls left; release notification now
	// so Subscribe, notifyEventCommitted and Stop run concurrently.
	close(releaseNotify)

	var channels []<-chan struct{}
	select {
	case channels = <-subscribed:
	case <-time.After(subscribeTestTimeout):
		t.Fatal("timed out waiting for concurrent Subscribe")
	}
	select {
	case err := <-commitResultCh:
		if err != nil && !errors.Is(err, errActorStopped) && !errors.Is(err, errServiceStopping) &&
			!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("concurrent commit error = %v, want completion or a stopping error", err)
		}
	case <-time.After(subscribeTestTimeout):
		t.Fatal("timed out waiting for concurrent commit")
	}
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Manager.Stop() error = %v", err)
		}
	case <-time.After(subscribeTestTimeout):
		t.Fatal("timed out waiting for concurrent Stop")
	}
	for i, ch := range channels {
		if ch == nil || cap(ch) != 1 {
			t.Fatalf("subscriber %d during Stop = %v cap %d, want capacity-1 channel", i, ch, cap(ch))
		}
		select {
		case _, _ = <-ch:
			// Racing Stop may have closed the channel or a commit may have
			// signaled it; either receive is valid.
		default:
		}
	}
	late := m.Subscribe()
	if late == nil || cap(late) != 1 {
		t.Fatalf("Subscribe after Stop = %v cap %d, want capacity-1 channel", late, cap(late))
	}
	subscribeTestExpectNoSignal(t, late, "Subscribe after Stop")
}

func TestManagerSubscribeZeroValueAndDirectService(t *testing.T) {
	t.Run("zero value manager", func(t *testing.T) {
		var m Manager
		ch := m.Subscribe()
		if ch == nil || cap(ch) != 1 {
			t.Fatalf("zero Manager Subscribe = %v cap %d, want capacity-1 channel", ch, cap(ch))
		}
		subscribeTestExpectNoSignal(t, ch, "zero manager initial signal")
		m.notifyEventCommitted()
		subscribeTestExpectSignal(t, ch, "zero manager broadcast signal")
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("zero Manager Stop() error = %v", err)
		}
		subscribeTestExpectClosed(t, ch, "zero manager subscriber after Stop")
	})

	t.Run("nil manager", func(t *testing.T) {
		var m *Manager
		ch := m.Subscribe()
		if ch == nil || cap(ch) != 1 {
			t.Fatalf("nil Manager Subscribe = %v cap %d, want capacity-1 channel", ch, cap(ch))
		}
		subscribeTestExpectNoSignal(t, ch, "nil manager initial signal")
		m.notifyEventCommitted()
	})

	t.Run("direct service without callback", func(t *testing.T) {
		svc, _, actor := actorTestNewEnv(t)
		if svc.onEventsCommitted != nil {
			t.Fatal("directly constructed Service has a post-commit callback")
		}
		result := subscribeTestCommitDraft(t, actor, storeTestBaseTime.Add(time.Second))
		if len(result.Events) != 1 {
			t.Fatalf("commit events = %d, want 1", len(result.Events))
		}
	})
}

func TestManagerSubscribeStartupCapacity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	schema, err := fs.ReadFile(trainMigrations().FS, "sqlite/0001_train_schema.sql")
	if err != nil {
		t.Fatalf("reading 0001_train_schema.sql: %v", err)
	}
	raw, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{})
	if err != nil {
		t.Fatalf("opening 0001-only database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := raw.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("seeding %q: %v", statement, execErr)
		}
	}
	mustExec(string(schema))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
		trainMigrationModuleName, "0001_train_schema.sql", "2026-01-01T00:00:00Z")
	const seedAt = "2026-12-01T00:00:00Z"
	mustExec(`INSERT INTO train_targets (repo, target, updated) VALUES ('project:7', 'main', ?)`, seedAt)
	mustExec(`INSERT INTO train_segments (repo, target, branch, kind, base, head, requested_by, state, accepted_at)
		VALUES ('project:7', 'main', 'train/main/old', 'segment', 'base', 'head', 'tester', 'checking', ?)`, seedAt)
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatalf("raw db handle: %v", err)
	}
	if closeErr := sqlDB.Close(); closeErr != nil {
		t.Fatalf("closing 0001-only database: %v", closeErr)
	}

	db, closeUpgraded := openTrainMigrationsAt(t, path)
	t.Cleanup(closeUpgraded)

	m, _ := subscribeTestManager(t, db, func(project external.Project) (Config, error) {
		cfg := managerTestConfig(project)
		cfg.TrainCapacity = 5
		return cfg, nil
	}, managerTestProject(7, "acme/app"))
	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	subscribeTestExpectSignal(t, ch, "startup capacity event signal")
	subscribeTestExpectNoSignal(t, ch, "startup capacity duplicate signal")

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after startup capacity: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("SourceEvents after startup capacity returned %d events, want 1", len(events))
	}
	event := events[0]
	if event.Project != external.ProjectID(7) || event.Target != "main" || event.Type != eventTypeTargetCapacityAvailable {
		t.Fatalf("startup event = %+v, want target_capacity_available for project 7 main", event)
	}
	var payload TargetCapacityAvailablePayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("decoding startup capacity payload %q: %v", event.Payload, err)
	}
	if payload.Target != "main" || payload.Open != 1 || payload.Capacity != 5 {
		t.Errorf("startup capacity payload = %+v, want target main open 1 capacity 5", payload)
	}
	managerTestStop(t, m)
}
