package train

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/session"
)

type sourceIntegrationExternal struct {
	managerTestExternal
}

func (*sourceIntegrationExternal) ValidateSegmentLinear(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
	return external.LinearOK, nil
}

type sourceIntegrationGitHubFactory struct {
	client github.Client
}

func (f *sourceIntegrationGitHubFactory) View(string) github.Client { return f.client }

func newSourceIntegrationManager(t *testing.T, db *gorm.DB, branches map[string]string, projects ...external.Project) (*Manager, *sourceIntegrationExternal, *submitTestGitHub) {
	t.Helper()
	managerTestInstallBackground(t, newManagerTestEventLog(), 0)
	gh := newSubmitTestGitHub(branches)
	hook := &managerTestFactoryHook{factory: &sourceIntegrationGitHubFactory{client: gh}}
	hook.install(t)
	ext := &sourceIntegrationExternal{}
	ext.setProjects(projects...)
	m, err := NewManager(ManagerOptions{
		DB:       db,
		External: ext,
		Sessions: &managerTestSessions{},
		Clock:    newManagerTestClock(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ConfigFor: func(project external.Project) (Config, error) {
			return managerTestConfig(project), nil
		},
		ProjectSyncInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return m, ext, gh
}

func sourceIntegrationAssertNoInternalJSONKeys(t *testing.T, label string, raw []byte) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("%s: decoding JSON %s: %v", label, raw, err)
	}
	for _, key := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id"} {
		if _, ok := fields[key]; ok {
			t.Errorf("%s: JSON includes internal field %q: %s", label, key, raw)
		}
	}
}

func TestSourceIntegrationUnstartedManagerSnapshot(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	m, ext, hook := sourceTestManager(t, db)

	storeTestSeedTarget(t, db, st, "project:7", "main")
	storeTestSeedTarget(t, db, st, "project:8", "main")
	segA := storeTestSegmentRow("project:7", "main", "train/main/101")
	segA.Head = "head-101"
	segmentSession := int64(77)
	segA.SessionID = &segmentSession
	if err := st.insertSegment(db, &segA); err != nil {
		t.Fatalf("inserting segment: %v", err)
	}
	first, _, err := st.appendEventsWithSession(db, "project:7", "main", []EventDraft{{
		Type: eventTypeSegmentAccepted,
		At:   storeTestBaseTime,
		Payload: SegmentAcceptedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: segA.ID, Kind: "segment",
			Branch: "train/main/101", Base: "base-a", Head: "head-101", RequestedBy: "tester",
		},
	}}, session.SessionID(42))
	if err != nil {
		t.Fatalf("appending project 7 event: %v", err)
	}
	second, _, err := st.appendEvents(db, "project:8", "main", []EventDraft{{
		Type:    eventTypeTargetPaused,
		At:      storeTestBaseTime.Add(time.Second),
		Payload: map[string]any{"reason": "maintenance", "requested_by": "ops"},
	}})
	if err != nil {
		t.Fatalf("appending project 8 event: %v", err)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("seeded events = %d/%d, want 1/1", len(first), len(second))
	}
	if first[0].ID != 1 || second[0].ID != 2 {
		t.Fatalf("seeded event IDs = %d/%d, want 1/2", first[0].ID, second[0].ID)
	}

	if m.state != managerStateNew {
		t.Fatalf("manager state = %v, want unstarted", m.state)
	}
	if len(m.runtimes) != 0 || len(m.ops) != 0 {
		t.Fatalf("unstarted manager runtimes/ops = %d/%d, want 0/0", len(m.runtimes), len(m.ops))
	}

	// Migrate phase: SourceBounds and SourceEvents are usable before Start with a nil transaction.
	oldest, latest, err := m.SourceBounds(nil)
	if err != nil {
		t.Fatalf("SourceBounds(nil): %v", err)
	}
	if oldest != 1 || latest != 2 {
		t.Errorf("SourceBounds(nil) = %d/%d, want 1/2", oldest, latest)
	}
	visible, err := m.SourceEvents(nil, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents(nil): %v", err)
	}
	if got := sourceEventIDs(visible); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("SourceEvents(nil) ids = %v, want [1 2]", got)
	}
	if visible[0].Project != external.ProjectID(7) || visible[0].Target != "main" || visible[0].Type != eventTypeSegmentAccepted ||
		visible[0].SegmentID != segA.ID || visible[0].SegmentBranch != "train/main/101" || visible[0].SegmentHead != "head-101" ||
		visible[0].SegmentSessionID != session.SessionID(77) || visible[0].ActorSessionID != session.SessionID(42) {
		t.Errorf("SourceEvents(nil)[0] = %+v", visible[0])
	}
	if visible[1].Project != external.ProjectID(8) || visible[1].Target != "main" || visible[1].Type != eventTypeTargetPaused ||
		visible[1].SegmentID != 0 || visible[1].SegmentBranch != "" || visible[1].SegmentHead != "" ||
		visible[1].SegmentSessionID != 0 || visible[1].ActorSessionID != 0 {
		t.Errorf("SourceEvents(nil)[1] = %+v", visible[1])
	}

	// Same caller transaction: SourceBounds and SourceEvents see one consistent snapshot.
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin caller transaction: %v", tx.Error)
	}
	txSegmentSession := int64(88)
	txActorSession := int64(99)
	txRow := eventRow{
		Repo:             "project:7",
		Target:           "main",
		At:               storeTestBaseTime.Add(2 * time.Second),
		Type:             eventTypeSegmentBlocked,
		Payload:          `{"target":"main","schema_version":1,"segment_id":101,"blocked_by":"","detail":""}`,
		SegmentBranch:    "tx-branch",
		SegmentHead:      "tx-head",
		SegmentSessionID: &txSegmentSession,
		ActorSessionID:   &txActorSession,
	}
	if createErr := tx.Table("train_events").Create(&txRow).Error; createErr != nil {
		_ = tx.Rollback().Error
		t.Fatalf("inserting uncommitted event: %v", createErr)
	}
	if updateErr := tx.Table("train_targets").
		Where("repo = ? AND target = ?", "project:7", "main").
		UpdateColumn("last_cursor", txRow.ID).Error; updateErr != nil {
		_ = tx.Rollback().Error
		t.Fatalf("updating uncommitted last_cursor: %v", updateErr)
	}
	txOldest, txLatest, err := m.SourceBounds(tx)
	if err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("SourceBounds(tx): %v", err)
	}
	if txOldest != 1 || txLatest != txRow.ID {
		_ = tx.Rollback().Error
		t.Fatalf("SourceBounds(tx) = %d/%d, want 1/%d", txOldest, txLatest, txRow.ID)
	}
	txEvents, err := m.SourceEvents(tx, txOldest-1, 10)
	if err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("SourceEvents(tx): %v", err)
	}
	if got := sourceEventIDs(txEvents); !slices.Equal(got, []int64{1, 2, txRow.ID}) {
		_ = tx.Rollback().Error
		t.Fatalf("SourceEvents(tx) ids = %v, want [1 2 %d]", got, txRow.ID)
	}
	if txEvents[2].Project != external.ProjectID(7) || txEvents[2].SegmentID != 101 ||
		txEvents[2].SegmentBranch != "tx-branch" || txEvents[2].SegmentHead != "tx-head" ||
		txEvents[2].SegmentSessionID != session.SessionID(88) || txEvents[2].ActorSessionID != session.SessionID(99) {
		_ = tx.Rollback().Error
		t.Fatalf("uncommitted SourceEvent = %+v", txEvents[2])
	}
	if rollbackErr := tx.Rollback().Error; rollbackErr != nil {
		t.Fatalf("rolling back caller transaction: %v", rollbackErr)
	}

	oldest, latest, err = m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds after rollback: %v", err)
	}
	if oldest != 1 || latest != 2 {
		t.Errorf("SourceBounds after rollback = %d/%d, want 1/2", oldest, latest)
	}
	visible, err = m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after rollback: %v", err)
	}
	if got := sourceEventIDs(visible); !slices.Equal(got, []int64{1, 2}) {
		t.Errorf("SourceEvents after rollback ids = %v, want [1 2]", got)
	}

	if m.state != managerStateNew || len(m.runtimes) != 0 || len(m.ops) != 0 {
		t.Errorf("manager state/runtimes/ops after reads = %v/%d/%d, want new/0/0", m.state, len(m.runtimes), len(m.ops))
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 0 || tokenCalls != 0 {
		t.Errorf("external calls = %d/%d, want 0/0", listCalls, tokenCalls)
	}
	if configs := hook.snapshot(); len(configs) != 0 {
		t.Errorf("GitHub factory calls = %d, want 0", len(configs))
	}
}

func TestSourceIntegrationManagerSubmitSignalOrder(t *testing.T) {
	db := newStoreTestDB(t)
	base := submitTestSHA('1')
	head := submitTestSHA('2')
	project := managerTestProject(7, "acme/app")
	m, _, _ := newSourceIntegrationManager(t, db, map[string]string{
		"main":               base,
		"train/main/feature": head,
	}, project)

	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	svc := subscribeTestRuntime(t, m, project.ID).svc
	ctx := context.Background()

	submitReq := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/feature",
		Base:        base,
		Head:        head,
		RequestedBy: "tester",
		Tag:         "pr-7",
	}
	resp, err := svc.Submit(ctx, submitReq)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if resp.SegmentID <= 0 || resp.State != "accepted" {
		t.Fatalf("Submit() response = %+v, want accepted segment", resp)
	}
	subscribeTestExpectSignal(t, ch, "submit event signal")
	subscribeTestExpectNoSignal(t, ch, "submit duplicate signal")

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after submit: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("SourceEvents after submit returned %d events, want 1", len(events))
	}
	accepted := events[0]
	if accepted.Project != external.ProjectID(7) || accepted.Target != "main" || accepted.Type != eventTypeSegmentAccepted ||
		accepted.SegmentID != resp.SegmentID || accepted.SegmentBranch != "train/main/feature" || accepted.SegmentHead != head ||
		accepted.SegmentSessionID != 0 || accepted.ActorSessionID != 0 {
		t.Errorf("submitted SourceEvent = %+v, want segment_accepted for project 7 main", accepted)
	}
	var acceptedPayload SegmentAcceptedPayload
	if unmarshalErr := json.Unmarshal(accepted.Payload, &acceptedPayload); unmarshalErr != nil {
		t.Fatalf("decoding submitted payload %q: %v", accepted.Payload, unmarshalErr)
	}
	if acceptedPayload.SegmentID != resp.SegmentID || acceptedPayload.Branch != "train/main/feature" || acceptedPayload.RequestedBy != "tester" {
		t.Errorf("submitted payload = %+v", acceptedPayload)
	}

	replay, err := svc.Submit(ctx, submitReq)
	if err != nil {
		t.Fatalf("replaying Submit() error = %v", err)
	}
	if replay.SegmentID != resp.SegmentID || replay.State != "accepted" {
		t.Errorf("replayed Submit() response = %+v, want segment %d", replay, resp.SegmentID)
	}
	subscribeTestExpectNoSignal(t, ch, "replayed submit without new event signal")
	afterReplay, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after replay: %v", err)
	}
	if len(afterReplay) != 1 {
		t.Errorf("SourceEvents after replay returned %d events, want 1", len(afterReplay))
	}

	if _, pauseErr := svc.Pause(ctx, PauseRequest{Target: "main", RequestedBy: "tester", Reason: "maintenance"}); pauseErr != nil {
		t.Fatalf("Pause() error = %v", pauseErr)
	}
	subscribeTestExpectSignal(t, ch, "pause event signal")
	subscribeTestExpectNoSignal(t, ch, "pause duplicate signal")

	next, err := m.SourceEvents(db, accepted.ID, 10)
	if err != nil {
		t.Fatalf("SourceEvents after pause: %v", err)
	}
	if len(next) != 1 || next[0].ID <= accepted.ID {
		t.Fatalf("SourceEvents after pause = %+v, want one later event", next)
	}
	paused := next[0]
	if paused.Project != external.ProjectID(7) || paused.Target != "main" || paused.Type != eventTypeTargetPaused ||
		paused.SegmentID != 0 || paused.SegmentBranch != "" || paused.SegmentHead != "" ||
		paused.SegmentSessionID != 0 || paused.ActorSessionID != 0 {
		t.Errorf("paused SourceEvent = %+v, want target_paused for project 7 main", paused)
	}
	oldest, latest, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds after submit and pause: %v", err)
	}
	if oldest != accepted.ID || latest != paused.ID {
		t.Errorf("SourceBounds after submit and pause = %d/%d, want %d/%d", oldest, latest, accepted.ID, paused.ID)
	}
	managerTestStop(t, m)
}

func TestSourceIntegrationRollbackNoEventNoSignal(t *testing.T) {
	db := newStoreTestDB(t)
	project := managerTestProject(8, "acme/app")
	m, _, _ := newSourceIntegrationManager(t, db, map[string]string{
		"main":               submitTestSHA('1'),
		"train/main/feature": submitTestSHA('2'),
	}, project)

	ch := m.Subscribe()
	managerTestStart(t, m, nil)
	svc := subscribeTestRuntime(t, m, project.ID).svc
	actor := subscribeTestActor(t, svc, "main")

	oldestBefore, latestBefore, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds before rollback: %v", err)
	}
	rowBefore, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target before rollback: found=%v err=%v", found, err)
	}
	originalCallback := svc.onEventsCommitted
	var callbackCalls atomic.Int32
	svc.onEventsCommitted = func() {
		callbackCalls.Add(1)
		originalCallback()
	}
	boom := errors.New("source integration rollback")
	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "rolled-back"))
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("rolled back commit error = %v, want %v", err, boom)
	}
	subscribeTestExpectNoSignal(t, ch, "rolled back event signal")

	_, err = actor.commitWithHooks(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		b.Add(actorTestPausedDraft(storeTestBaseTime.Add(time.Second), "append-failure"))
		b.Add(subscribeTestInvalidEventDraft(storeTestBaseTime.Add(2 * time.Second)))
		return nil
	}, nil)
	subscribeTestRequireAppendFailure(t, err)
	subscribeTestExpectNoSignal(t, ch, "append failure event signal")
	if got := callbackCalls.Load(); got != 0 {
		t.Errorf("post-commit callback calls after rollbacks = %d, want 0", got)
	}
	rowAfter, found, err := svc.store.targetByKey(db, svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target after rollback: found=%v err=%v", found, err)
	}
	if rowAfter.LastCursor != rowBefore.LastCursor {
		t.Errorf("target last_cursor after rollback = %d, want %d", rowAfter.LastCursor, rowBefore.LastCursor)
	}

	events, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents after rollback: %v", err)
	}
	if events == nil || len(events) != 0 {
		t.Errorf("SourceEvents after rollback = %#v, want non-nil empty slice", events)
	}
	oldestAfter, latestAfter, err := m.SourceBounds(db)
	if err != nil {
		t.Fatalf("SourceBounds after rollback: %v", err)
	}
	if oldestAfter != oldestBefore || latestAfter != latestBefore {
		t.Errorf("SourceBounds after rollback = %d/%d, want unchanged %d/%d", oldestAfter, latestAfter, oldestBefore, latestBefore)
	}
	managerTestStop(t, m)
}

func TestSourceIntegrationSegmentCleanupSourceVsReadEvents(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	m, _, _ := sourceTestManager(t, env.db)

	segmentSession := int64(77)
	seg := segmentRow{
		Repo:        env.repo,
		Target:      "main",
		Branch:      "train/main/meta",
		Kind:        "segment",
		Base:        "base",
		Head:        "seg-head",
		Tag:         "tag",
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  env.now,
		SessionID:   &segmentSession,
	}
	if err := env.svc.store.insertSegment(env.db, &seg); err != nil {
		t.Fatalf("inserting segment: %v", err)
	}
	appended, _, err := env.svc.store.appendEventsWithSession(env.db, env.repo, "main", []EventDraft{{
		Type: eventTypeSegmentAccepted,
		At:   env.now,
		Payload: SegmentAcceptedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Kind: "segment",
			Branch: seg.Branch, Base: seg.Base, Head: seg.Head, Tag: seg.Tag, RequestedBy: seg.RequestedBy,
		},
	}}, session.SessionID(42))
	if err != nil {
		t.Fatalf("appending segment event: %v", err)
	}
	eventID := appended[0].ID

	assertSource := func(phase string) {
		t.Helper()
		events, err := m.SourceEvents(env.db, 0, 10)
		if err != nil {
			t.Fatalf("%s: SourceEvents: %v", phase, err)
		}
		if len(events) != 1 {
			t.Fatalf("%s: SourceEvents returned %d events, want 1", phase, len(events))
		}
		event := events[0]
		if event.ID != eventID || event.Project != external.ProjectID(7) || event.Target != "main" || event.Type != eventTypeSegmentAccepted ||
			event.SegmentID != seg.ID || event.SegmentBranch != seg.Branch || event.SegmentHead != seg.Head ||
			event.SegmentSessionID != session.SessionID(77) || event.ActorSessionID != session.SessionID(42) {
			t.Errorf("%s: SourceEvent = %+v, want internal segment columns", phase, event)
		}
		sourceIntegrationAssertNoInternalJSONKeys(t, phase+" SourceEvent payload", event.Payload)
	}

	assertRead := func(phase string) []byte {
		t.Helper()
		page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Limit:  10,
		})
		if err != nil {
			t.Fatalf("%s: ReadEvents: %v", phase, err)
		}
		if len(page.Events) != 1 {
			t.Fatalf("%s: ReadEvents returned %d events, want 1", phase, len(page.Events))
		}
		event := page.Events[0]
		if event.ID != eventID || event.Type != eventTypeSegmentAccepted || event.SegmentID != seg.ID ||
			event.Branch != seg.Branch || event.Head != seg.Head || event.Kind != "segment" {
			t.Errorf("%s: ReadEvents event = %+v, want segment_accepted payload fields", phase, event)
		}
		eventMetadataAssertNoInternalFields(t, event)
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("%s: marshalling ReadEvents event: %v", phase, err)
		}
		sourceIntegrationAssertNoInternalJSONKeys(t, phase+" ReadEvents JSON", raw)
		return raw
	}

	assertSource("before cleanup")
	beforeRead := assertRead("before cleanup")

	if err := env.db.Table("train_segments").Where("id = ?", seg.ID).Delete(&segmentRow{}).Error; err != nil {
		t.Fatalf("deleting segment row: %v", err)
	}

	assertSource("after cleanup")
	afterRead := assertRead("after cleanup")
	if !bytes.Equal(beforeRead, afterRead) {
		t.Errorf("ReadEvents JSON changed after segment cleanup:\nbefore: %s\nafter:  %s", beforeRead, afterRead)
	}
}

func TestSourceIntegrationSixteenEventKindsReadPath(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seg := segmentRow{
		Repo:        env.repo,
		Target:      "main",
		Branch:      "train/main/meta",
		Kind:        "segment",
		Base:        "base",
		Head:        "seg-head",
		Tag:         "tag",
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  env.now,
	}
	if err := env.svc.store.insertSegment(env.db, &seg); err != nil {
		t.Fatalf("inserting segment: %v", err)
	}

	type eventCase struct {
		eventType   string
		payloadKeys []string
	}
	cases := []eventCase{
		{"segment_accepted", []string{"segment_id", "kind", "branch", "base", "head", "tag", "requested_by"}},
		{"segment_retry_requested", []string{"segment_id", "requested_by", "run_ids"}},
		{"run_started", []string{"segment_id", "run_id", "run_url", "trigger", "started_at"}},
		{"run_finished", []string{"segment_id", "run_id", "run_url", "verdict", "conclusion", "started_at", "ended_at", "failed_jobs", "failed_tests"}},
		{"segment_failed", []string{"segment_id", "run_ids", "failure"}},
		{"segment_passed", []string{"segment_id", "run_ids", "accepted_failure", "reason"}},
		{"segment_voided", []string{"segment_id", "branch", "head", "reason", "reason_detail", "by", "next_base"}},
		{"segment_blocked", []string{"segment_id", "blocked_by", "detail"}},
		{"segment_landed", []string{"segment_id", "base", "head", "landed_at", "duration_seconds"}},
		{"target_breakage_opened", []string{"since", "failing", "last_passed"}},
		{"target_breakage_closed", []string{"since", "closed_at", "fixed_by"}},
		{"target_paused", []string{"since", "reason", "requested_by"}},
		{"target_resumed", []string{"since", "reason", "requested_by"}},
		{"target_changed_externally", []string{"previous_head", "new_head", "voided_segments"}},
		{"target_missing", []string{"last_head", "voided_segments"}},
		{"target_capacity_available", []string{"open", "capacity"}},
	}
	at := env.now
	drafts := []EventDraft{
		{Type: eventTypeSegmentAccepted, At: at, Payload: SegmentAcceptedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Kind: "segment", Branch: seg.Branch,
			Base: seg.Base, Head: seg.Head, Tag: seg.Tag, RequestedBy: "tester",
		}},
		{Type: eventTypeSegmentRetryRequested, At: at.Add(time.Second), Payload: SegmentRetryRequestedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RequestedBy: "tester", RunIDs: []int64{1},
		}},
		{Type: eventTypeRunStarted, At: at.Add(2 * time.Second), Payload: RunStartedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunID: 10, RunURL: "https://example.test/run/10",
			Trigger: "initial", StartedAt: at,
		}},
		{Type: eventTypeRunFinished, At: at.Add(3 * time.Second), Payload: RunFinishedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunID: 10, RunURL: "https://example.test/run/10",
			Verdict: "passed", Conclusion: "success", StartedAt: at, EndedAt: at.Add(time.Minute),
			FailedJobs: []string{}, FailedTests: []string{},
		}},
		{Type: eventTypeSegmentFailed, At: at.Add(4 * time.Second), Payload: SegmentFailedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunIDs: []int64{10},
			Failure: FailureEvidence{Checks: []FailureCheck{}, DiffFiles: []string{}, DiffFileCount: 0, Attempts: 1},
		}},
		{Type: eventTypeSegmentPassed, At: at.Add(5 * time.Second), Payload: SegmentPassedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunIDs: []int64{10}, AcceptedFailure: true, Reason: "flaky",
		}},
		{Type: eventTypeSegmentVoided, At: at.Add(6 * time.Second), Payload: SegmentVoidedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Branch: seg.Branch, Head: seg.Head,
			Reason: "superseded", ReasonDetail: "", By: "tester", NextBase: "base",
		}},
		{Type: eventTypeSegmentBlocked, At: at.Add(7 * time.Second), Payload: SegmentBlockedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, BlockedBy: "", Detail: "",
		}},
		{Type: eventTypeSegmentLanded, At: at.Add(8 * time.Second), Payload: SegmentLandedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Base: "base", Head: seg.Head,
			LandedAt: at.Add(2 * time.Minute), DurationSeconds: 120,
		}},
		{Type: eventTypeTargetBreakageOpened, At: at.Add(9 * time.Second), Payload: TargetBreakageOpenedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Failing: []FailureCheck{}, LastPassed: "base",
		}},
		{Type: eventTypeTargetBreakageClosed, At: at.Add(10 * time.Second), Payload: TargetBreakageClosedPayload{
			Target: "main", SchemaVersion: 1, Since: at, ClosedAt: at.Add(time.Minute),
			FixedBy: FixedBy{SegmentID: seg.ID, Head: seg.Head},
		}},
		{Type: eventTypeTargetPaused, At: at.Add(11 * time.Second), Payload: TargetPausedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Reason: "pause", RequestedBy: "tester",
		}},
		{Type: eventTypeTargetResumed, At: at.Add(12 * time.Second), Payload: TargetResumedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Reason: "go", RequestedBy: "tester",
		}},
		{Type: eventTypeTargetChangedExternally, At: at.Add(13 * time.Second), Payload: TargetChangedExternallyPayload{
			Target: "main", SchemaVersion: 1, PreviousHead: "prev", NewHead: "next", VoidedSegments: []int64{},
		}},
		{Type: eventTypeTargetMissing, At: at.Add(14 * time.Second), Payload: TargetMissingPayload{
			Target: "main", SchemaVersion: 1, LastHead: "next", VoidedSegments: []int64{},
		}},
		{Type: eventTypeTargetCapacityAvailable, At: at.Add(15 * time.Second), Payload: TargetCapacityAvailablePayload{
			Target: "main", SchemaVersion: 1, Open: 0, Capacity: 0,
		}},
	}
	seeded, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", drafts...)
	if len(seeded) != len(cases) {
		t.Fatalf("seeded events = %d, want %d", len(seeded), len(cases))
	}

	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Limit:  100,
	})
	if err != nil {
		t.Fatalf("ReadEvents all kinds: %v", err)
	}
	if len(page.Events) != len(cases) {
		t.Fatalf("ReadEvents returned %d events, want %d", len(page.Events), len(cases))
	}
	envelopeKeys := []string{"id", "type", "at", "target", "schema_version"}
	for i, testCase := range cases {
		event := page.Events[i]
		if event.ID != seeded[i].ID || event.Type != testCase.eventType || event.Target != "main" || event.SchemaVersion != 1 || event.At.IsZero() {
			t.Errorf("ReadEvents[%d] = id %d type %q target %q schema %d at %v", i, event.ID, event.Type, event.Target, event.SchemaVersion, event.At)
		}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshalling event %d (%s): %v", i, testCase.eventType, err)
		}
		fields := wi1Decode(t, raw)
		wantKeys := append(append([]string(nil), envelopeKeys...), testCase.payloadKeys...)
		slices.Sort(wantKeys)
		if got := wi1MapKeys(fields); !slices.Equal(got, wantKeys) {
			t.Errorf("ReadEvents[%d] %s JSON keys = %v, want %v: %s", i, testCase.eventType, got, wantKeys, raw)
		}
		sourceIntegrationAssertNoInternalJSONKeys(t, "ReadEvents "+testCase.eventType, raw)
		eventMetadataAssertNoInternalFields(t, event)
		if segEvent := event.Type != eventTypeTargetBreakageOpened && event.Type != eventTypeTargetBreakageClosed &&
			event.Type != eventTypeTargetPaused && event.Type != eventTypeTargetResumed &&
			event.Type != eventTypeTargetChangedExternally && event.Type != eventTypeTargetMissing &&
			event.Type != eventTypeTargetCapacityAvailable; segEvent && event.SegmentID != seg.ID {
			t.Errorf("ReadEvents[%d] %s segment_id = %d, want %d", i, event.Type, event.SegmentID, seg.ID)
		}
	}

	blocked := page.Events[7]
	if blocked.Type != eventTypeSegmentBlocked || blocked.SegmentID != seg.ID || blocked.BlockedBy != "" || blocked.Detail != "" {
		t.Errorf("segment_blocked event = %+v, want segment %d with zero blocked_by/detail", blocked, seg.ID)
	}
	blockedJSON := wi1Decode(t, mustSourceIntegrationMarshal(t, blocked))
	if blockedJSON["blocked_by"] != "" || blockedJSON["detail"] != "" {
		t.Errorf("segment_blocked JSON zero fields = blocked_by %#v detail %#v", blockedJSON["blocked_by"], blockedJSON["detail"])
	}
	for _, absent := range []string{"open", "capacity"} {
		if _, ok := blockedJSON[absent]; ok {
			t.Errorf("segment_blocked JSON includes %q: %v", absent, blockedJSON)
		}
	}

	capacity := page.Events[15]
	if capacity.Type != eventTypeTargetCapacityAvailable || capacity.SegmentID != 0 || capacity.Open != 0 || capacity.Capacity != 0 || capacity.Target != "main" {
		t.Errorf("target_capacity_available event = %+v, want zero open/capacity and no segment", capacity)
	}
	capacityJSON := wi1Decode(t, mustSourceIntegrationMarshal(t, capacity))
	if capacityJSON["open"] != float64(0) || capacityJSON["capacity"] != float64(0) {
		t.Errorf("target_capacity_available JSON zero fields = open %#v capacity %#v", capacityJSON["open"], capacityJSON["capacity"])
	}
	for _, absent := range []string{"segment_id", "branch", "base", "head", "blocked_by", "detail"} {
		if _, ok := capacityJSON[absent]; ok {
			t.Errorf("target_capacity_available JSON includes %q: %v", absent, capacityJSON)
		}
	}
}

func mustSourceIntegrationMarshal(t *testing.T, event Event) []byte {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling event %d: %v", event.ID, err)
	}
	return raw
}
