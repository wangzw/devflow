package train

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

type eventMetadataSessions struct {
	session.Service
	mu     sync.Mutex
	caller session.Caller
	err    error
	calls  int
	txNil  bool
}

func (s *eventMetadataSessions) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	s.mu.Lock()
	s.calls++
	if tx == nil {
		s.txNil = true
	}
	caller := s.caller
	err := s.err
	s.mu.Unlock()
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return session.Caller{}, ctxErr
		}
	}
	if err != nil {
		return session.Caller{}, err
	}
	return caller, nil
}

func (s *eventMetadataSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (s *eventMetadataSessions) setCaller(id session.SessionID) {
	s.mu.Lock()
	if id == 0 {
		s.caller = session.Caller{}
	} else {
		s.caller = session.Caller{Session: session.Session{ID: id, Name: "session"}}
	}
	s.mu.Unlock()
}

func (s *eventMetadataSessions) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *eventMetadataSessions) snapshot() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.txNil
}

func eventMetadataRows(t *testing.T, db *gorm.DB, repo, target string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading event rows for %s/%s: %v", repo, target, err)
	}
	return rows
}

func eventMetadataAssertActor(t *testing.T, row eventRow, want session.SessionID) {
	t.Helper()
	if want == 0 {
		if row.ActorSessionID != nil {
			t.Errorf("event %d actor_session_id = %d, want NULL", row.ID, *row.ActorSessionID)
		}
		return
	}
	if row.ActorSessionID == nil || *row.ActorSessionID != int64(want) {
		t.Errorf("event %d actor_session_id = %v, want %d", row.ID, row.ActorSessionID, want)
	}
}

func eventMetadataAssertSegmentColumns(t *testing.T, row eventRow, branch, head string, sessionID session.SessionID) {
	t.Helper()
	if row.SegmentBranch != branch || row.SegmentHead != head {
		t.Errorf("event %d segment columns = (%q, %q), want (%q, %q)", row.ID, row.SegmentBranch, row.SegmentHead, branch, head)
	}
	if sessionID == 0 {
		if row.SegmentSessionID != nil {
			t.Errorf("event %d segment_session_id = %d, want NULL", row.ID, *row.SegmentSessionID)
		}
		return
	}
	if row.SegmentSessionID == nil || *row.SegmentSessionID != int64(sessionID) {
		t.Errorf("event %d segment_session_id = %v, want %d", row.ID, row.SegmentSessionID, sessionID)
	}
}

func eventMetadataAssertNoInternalFields(t *testing.T, event Event) {
	t.Helper()
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling event %d: %v", event.ID, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decoding event %d JSON: %v", event.ID, err)
	}
	for _, key := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id"} {
		if _, ok := fields[key]; ok {
			t.Errorf("event %d JSON includes internal field %q: %s", event.ID, key, encoded)
		}
	}
	typ := reflect.TypeOf(Event{})
	for _, name := range []string{"SegmentBranch", "SegmentHead", "SegmentSessionID", "ActorSessionID"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("Event exposes internal field %s", name)
		}
	}
}

// TestEventMetadataSubmitSessionAndReplay checks submit records the caller session on segment and event columns and preserves it on replay.
func TestEventMetadataSubmitSessionAndReplay(t *testing.T) {
	base := submitTestSHA('1')
	segHead := submitTestSHA('2')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/meta", segHead)
	submitRegisterTarget(t, env, "main", base)

	sess := &eventMetadataSessions{}
	sess.setCaller(41)
	env.svc.sessions = sess
	req := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/meta",
		Head:        segHead,
		Base:        base,
		RequestedBy: "dev-meta",
	}
	resp, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	segment, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading submitted segment: found=%v err=%v", found, err)
	}
	if segment.SessionID == nil || *segment.SessionID != 41 {
		t.Fatalf("segment session_id = %v, want 41", segment.SessionID)
	}

	rows := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(rows) != 1 || rows[0].Type != eventTypeSegmentAccepted {
		t.Fatalf("stored events = %+v, want one segment_accepted", rows)
	}
	eventMetadataAssertActor(t, rows[0], 41)
	eventMetadataAssertSegmentColumns(t, rows[0], req.Branch, req.Head, 41)
	calls, txNil := sess.snapshot()
	if calls != 2 || txNil {
		t.Errorf("Require calls = %d txNil=%v, want 2 calls inside transactions", calls, txNil)
	}

	sess.setCaller(99)
	replay, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("idempotent Submit: %v", err)
	}
	if replay.SegmentID != resp.SegmentID {
		t.Fatalf("replay segment id = %d, want %d", replay.SegmentID, resp.SegmentID)
	}
	segment, found, err = env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("reloading segment after replay: found=%v err=%v", found, err)
	}
	if segment.SessionID == nil || *segment.SessionID != 41 {
		t.Errorf("segment session_id after replay = %v, want original 41", segment.SessionID)
	}
	rows = eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(rows) != 1 {
		t.Errorf("events after replay = %d, want 1", len(rows))
	}
	eventMetadataAssertActor(t, rows[0], 41)
	eventMetadataAssertSegmentColumns(t, rows[0], req.Branch, req.Head, 41)
}

// TestEventMetadataUrgentCascadeSharesActor checks urgent submission cascade events share the calling session as actor.
func TestEventMetadataUrgentCascadeSharesActor(t *testing.T) {
	base := submitTestSHA('1')
	seg1Head := submitTestSHA('2')
	seg2Head := submitTestSHA('3')
	seg3Head := submitTestSHA('4')
	urgentHead := submitTestSHA('5')
	env := newSubmitTestService(t, submitTestServiceOptions{})
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/one", seg1Head)
	env.gh.setBranch("train/main/two", seg2Head)
	env.gh.setBranch("train/main/three", seg3Head)
	env.gh.setBranch("train/main/urgent", urgentHead)
	submitRegisterTarget(t, env, "main", base)

	sess := &eventMetadataSessions{}
	env.svc.sessions = sess
	sess.setCaller(51)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{Target: "main", Branch: "train/main/one", Head: seg1Head, Base: base, RequestedBy: "dev"}); err != nil {
		t.Fatalf("submit one: %v", err)
	}
	sess.setCaller(0)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{Target: "main", Branch: "train/main/two", Head: seg2Head, Base: seg1Head, RequestedBy: "dev"}); err != nil {
		t.Fatalf("submit two: %v", err)
	}
	sess.setCaller(53)
	if _, err := env.svc.Submit(context.Background(), SubmitRequest{Target: "main", Branch: "train/main/three", Head: seg3Head, Base: seg2Head, RequestedBy: "dev"}); err != nil {
		t.Fatalf("submit three: %v", err)
	}

	sess.setCaller(88)
	req := SubmitRequest{
		Target:      "main",
		Branch:      "train/main/urgent",
		Head:        urgentHead,
		Base:        seg1Head,
		RequestedBy: "alice",
		Mode:        "urgent",
		Reason:      "security fix",
	}
	resp, err := env.svc.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("urgent Submit: %v", err)
	}
	if len(resp.VoidedSegments) != 2 {
		t.Fatalf("voided segments = %v, want 2", resp.VoidedSegments)
	}
	rows := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(rows) != 6 {
		t.Fatalf("event rows = %d, want 6", len(rows))
	}
	newRows := rows[3:]
	if newRows[0].Type != eventTypeSegmentVoided || newRows[1].Type != eventTypeSegmentVoided || newRows[2].Type != eventTypeSegmentAccepted {
		t.Fatalf("urgent event types = %s/%s/%s", newRows[0].Type, newRows[1].Type, newRows[2].Type)
	}
	for i := range newRows {
		eventMetadataAssertActor(t, newRows[i], 88)
	}
	// Two was submitted without a caller, so its segment session is NULL.
	eventMetadataAssertSegmentColumns(t, newRows[0], "train/main/two", seg2Head, 0)
	eventMetadataAssertSegmentColumns(t, newRows[1], "train/main/three", seg3Head, 53)
	eventMetadataAssertSegmentColumns(t, newRows[2], "train/main/urgent", urgentHead, 88)

	segment, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
	if err != nil || !found {
		t.Fatalf("loading urgent segment: found=%v err=%v", found, err)
	}
	if segment.SessionID == nil || *segment.SessionID != 88 {
		t.Errorf("urgent segment session_id = %v, want 88", segment.SessionID)
	}
}

// TestEventMetadataCancelSegmentColumnsAndActor checks cancel events record segment columns and the calling session as actor.
func TestEventMetadataCancelSegmentColumnsAndActor(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	sessionID := int64(201)
	seg1 := env.seedSegment("train/main/cancel-one", "head-cancel-one", "segment", "accepted", nil, func(row *segmentRow) {
		row.SessionID = &sessionID
	})
	env.seedSegment("train/main/cancel-two", "head-cancel-two", "segment", "accepted", nil, nil)

	sess := &eventMetadataSessions{}
	sess.setCaller(301)
	env.svc.sessions = sess
	resp, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg1.ID, RequestedBy: "op", Reason: "stop"})
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if len(resp.VoidedSegments) != 2 {
		t.Fatalf("voided segments = %v, want 2", resp.VoidedSegments)
	}
	rows := eventMetadataRows(t, env.db, env.repo, env.target)
	if len(rows) != 2 {
		t.Fatalf("event rows = %d, want 2", len(rows))
	}
	for i := range rows {
		if rows[i].Type != eventTypeSegmentVoided {
			t.Fatalf("event %d type = %q, want segment_voided", i, rows[i].Type)
		}
		eventMetadataAssertActor(t, rows[i], 301)
	}
	eventMetadataAssertSegmentColumns(t, rows[0], "train/main/cancel-one", "head-cancel-one", 201)
	eventMetadataAssertSegmentColumns(t, rows[1], "train/main/cancel-two", "head-cancel-two", 0)
	calls, txNil := sess.snapshot()
	if calls != 1 || txNil {
		t.Errorf("Require calls = %d txNil=%v, want 1 call inside a transaction", calls, txNil)
	}
}

// TestEventMetadataRetryAndAcceptSession checks retry and accept events carry the calling session as actor.
func TestEventMetadataRetryAndAcceptSession(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	retrySession := int64(302)
	acceptSession := int64(303)
	retrySeg := wi2FailedSegment(t, env, "train/main/retry-meta", "head-retry-meta", func(row *segmentRow) {
		row.SessionID = &retrySession
	})
	wi2SeedRunFailure(t, env, retrySeg.ID, 1201, 1, `{"hosted":1}`)
	acceptSeg := wi2FailedSegment(t, env, "train/main/accept-meta", "head-accept-meta", func(row *segmentRow) {
		row.SessionID = &acceptSession
	})
	wi2SeedRunFailure(t, env, acceptSeg.ID, 1202, 1, `{"hosted":1}`)

	sess := &eventMetadataSessions{}
	env.svc.sessions = sess
	sess.setCaller(305)
	if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: retrySeg.ID, RequestedBy: "op"}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	sess.setCaller(306)
	if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: acceptSeg.ID, Reason: "known flaky", RequestedBy: "op"}); err != nil {
		t.Fatalf("Accept: %v", err)
	}
	rows := eventMetadataRows(t, env.db, env.repo, env.target)
	if len(rows) != 2 {
		t.Fatalf("event rows = %d, want 2", len(rows))
	}
	if rows[0].Type != eventTypeSegmentRetryRequested || rows[1].Type != eventTypeSegmentPassed {
		t.Fatalf("event types = %s/%s, want retry/passed", rows[0].Type, rows[1].Type)
	}
	eventMetadataAssertActor(t, rows[0], 305)
	eventMetadataAssertActor(t, rows[1], 306)
	eventMetadataAssertSegmentColumns(t, rows[0], "train/main/retry-meta", "head-retry-meta", 302)
	eventMetadataAssertSegmentColumns(t, rows[1], "train/main/accept-meta", "head-accept-meta", 303)
}

// TestEventMetadataPauseResumeTargetEvents checks pause and resume target events carry the calling session and no segment columns.
func TestEventMetadataPauseResumeTargetEvents(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	sess := &eventMetadataSessions{}
	env.svc.sessions = sess
	sess.setCaller(307)
	if _, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op"}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	sess.setCaller(308)
	if _, err := env.svc.Resume(context.Background(), ResumeRequest{Target: "main", Reason: "fixed", RequestedBy: "op"}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	rows := eventMetadataRows(t, env.db, env.repo, env.target)
	if len(rows) != 2 {
		t.Fatalf("event rows = %d, want 2", len(rows))
	}
	if rows[0].Type != eventTypeTargetPaused || rows[1].Type != eventTypeTargetResumed {
		t.Fatalf("event types = %s/%s, want paused/resumed", rows[0].Type, rows[1].Type)
	}
	eventMetadataAssertActor(t, rows[0], 307)
	eventMetadataAssertActor(t, rows[1], 308)
	for _, row := range rows {
		eventMetadataAssertSegmentColumns(t, row, "", "", 0)
	}
}

func eventMetadataCallerError(mode string) error {
	switch mode {
	case "no-session-key":
		return apperr.New(apperr.NoSessionKey, "session has no identifier")
	case "not-registered":
		return apperr.New(apperr.NotRegistered, "session is not registered")
	case "taken-over":
		return apperr.New(apperr.TakenOver, "session was taken over")
	default:
		return nil
	}
}

// TestEventMetadataCallerFallbacks checks missing or unavailable caller sessions leave event actor columns NULL without failing operations.
func TestEventMetadataCallerFallbacks(t *testing.T) {
	modes := []string{"nil-service", "no-session-key", "not-registered", "taken-over"}
	operations := []string{"submit", "cancel", "retry", "accept", "pause", "resume"}
	for _, mode := range modes {
		for _, op := range operations {
			t.Run(mode+"/"+op, func(t *testing.T) {
				sess := &eventMetadataSessions{}
				useSessions := mode != "nil-service"
				if useSessions {
					sess.setErr(eventMetadataCallerError(mode))
				}
				wantCalls := 1
				if op == "submit" {
					wantCalls = 2
				}
				switch op {
				case "submit":
					base := submitTestSHA('1')
					head := submitTestSHA('2')
					env := newSubmitTestService(t, submitTestServiceOptions{})
					env.gh.setBranch("main", base)
					env.gh.setBranch("train/main/fallback", head)
					submitRegisterTarget(t, env, "main", base)
					if useSessions {
						env.svc.sessions = sess
					}
					resp, err := env.svc.Submit(context.Background(), SubmitRequest{Target: "main", Branch: "train/main/fallback", Head: head, Base: base, RequestedBy: "dev"})
					if err != nil {
						t.Fatalf("Submit: %v", err)
					}
					segment, found, err := env.svc.store.segmentByID(env.db, env.svc.repoKey(), resp.SegmentID)
					if err != nil || !found {
						t.Fatalf("loading segment: found=%v err=%v", found, err)
					}
					if segment.SessionID != nil {
						t.Errorf("segment session_id = %d, want NULL", *segment.SessionID)
					}
					rows := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "train/main/fallback", head, 0)
				case "cancel":
					env := newLCEnv(t, nil)
					env.seedTarget(nil)
					seg := env.seedSegment("train/main/fallback-cancel", "head-fallback-cancel", "segment", "accepted", nil, nil)
					if useSessions {
						env.svc.sessions = sess
					}
					if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "op", Reason: "stop"}); err != nil {
						t.Fatalf("Cancel: %v", err)
					}
					rows := eventMetadataRows(t, env.db, env.repo, env.target)
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "train/main/fallback-cancel", "head-fallback-cancel", 0)
				case "retry":
					env := newLCEnv(t, nil)
					env.seedTarget(nil)
					seg := wi2FailedSegment(t, env, "train/main/fallback-retry", "head-fallback-retry", nil)
					wi2SeedRunFailure(t, env, seg.ID, 1211, 1, `{"hosted":1}`)
					if useSessions {
						env.svc.sessions = sess
					}
					if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "op"}); err != nil {
						t.Fatalf("Retry: %v", err)
					}
					rows := eventMetadataRows(t, env.db, env.repo, env.target)
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "train/main/fallback-retry", "head-fallback-retry", 0)
				case "accept":
					env := newLCEnv(t, nil)
					env.seedTarget(nil)
					seg := wi2FailedSegment(t, env, "train/main/fallback-accept", "head-fallback-accept", nil)
					wi2SeedRunFailure(t, env, seg.ID, 1212, 1, `{"hosted":1}`)
					if useSessions {
						env.svc.sessions = sess
					}
					if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "known flaky", RequestedBy: "op"}); err != nil {
						t.Fatalf("Accept: %v", err)
					}
					rows := eventMetadataRows(t, env.db, env.repo, env.target)
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "train/main/fallback-accept", "head-fallback-accept", 0)
				case "pause":
					env := newLCEnv(t, nil)
					env.seedTarget(nil)
					if useSessions {
						env.svc.sessions = sess
					}
					if _, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op"}); err != nil {
						t.Fatalf("Pause: %v", err)
					}
					rows := eventMetadataRows(t, env.db, env.repo, env.target)
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "", "", 0)
				case "resume":
					env := newLCEnv(t, nil)
					pausedAt := env.now
					env.seedTarget(func(row *targetRow) {
						row.Paused = true
						row.PausedSince = &pausedAt
						row.PausedReason = "maintenance"
					})
					if useSessions {
						env.svc.sessions = sess
					}
					if _, err := env.svc.Resume(context.Background(), ResumeRequest{Target: "main", Reason: "fixed", RequestedBy: "op"}); err != nil {
						t.Fatalf("Resume: %v", err)
					}
					rows := eventMetadataRows(t, env.db, env.repo, env.target)
					if len(rows) != 1 {
						t.Fatalf("event rows = %d, want 1", len(rows))
					}
					eventMetadataAssertActor(t, rows[0], 0)
					eventMetadataAssertSegmentColumns(t, rows[0], "", "", 0)
				}
				if useSessions {
					calls, txNil := sess.snapshot()
					if calls != wantCalls || txNil {
						t.Errorf("Require calls = %d txNil=%v, want %d calls inside transactions", calls, txNil, wantCalls)
					}
				}
			})
		}
	}
}

// TestEventMetadataUnexpectedRequireErrorRollsBack checks an unexpected session lookup error rolls back the operation and writes no events.
func TestEventMetadataUnexpectedRequireErrorRollsBack(t *testing.T) {
	lookupErr := errors.New("session lookup failed")
	operations := []string{"submit", "cancel", "retry", "accept", "pause", "resume"}
	for _, op := range operations {
		t.Run(op, func(t *testing.T) {
			sess := &eventMetadataSessions{}
			sess.setErr(lookupErr)
			switch op {
			case "submit":
				base := submitTestSHA('1')
				head := submitTestSHA('2')
				env := newSubmitTestService(t, submitTestServiceOptions{})
				env.gh.setBranch("main", base)
				env.gh.setBranch("train/main/fail", head)
				submitRegisterTarget(t, env, "main", base)
				before, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
				if err != nil || !found {
					t.Fatalf("loading target before: found=%v err=%v", found, err)
				}
				env.svc.sessions = sess
				if _, submitErr := env.svc.Submit(context.Background(), SubmitRequest{Target: "main", Branch: "train/main/fail", Head: head, Base: base, RequestedBy: "dev"}); submitErr == nil {
					t.Fatal("Submit succeeded with unexpected Require error")
				}
				if count := submitTestCount(t, env.db, "train_segments"); count != 0 {
					t.Errorf("segments after failed submit = %d, want 0", count)
				}
				if rows := eventMetadataRows(t, env.db, env.svc.repoKey(), "main"); len(rows) != 0 {
					t.Errorf("events after failed submit = %d, want 0", len(rows))
				}
				after, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
				if err != nil || !found {
					t.Fatalf("loading target after: found=%v err=%v", found, err)
				}
				if after.LastCursor != before.LastCursor || after.NextBase != before.NextBase {
					t.Errorf("target changed after failed submit: before=%+v after=%+v", before, after)
				}
			case "cancel":
				env := newLCEnv(t, nil)
				env.seedTarget(nil)
				seg := env.seedSegment("train/main/fail-cancel", "head-fail-cancel", "segment", "accepted", nil, nil)
				env.svc.sessions = sess
				if _, err := env.svc.Cancel(context.Background(), CancelRequest{ID: seg.ID, RequestedBy: "op", Reason: "stop"}); err == nil {
					t.Fatal("Cancel succeeded with unexpected Require error")
				}
				got := env.segment(seg.ID)
				if got.State != "accepted" || got.Ended != nil {
					t.Errorf("segment after failed cancel = %+v, want accepted and open", got)
				}
				if rows := eventMetadataRows(t, env.db, env.repo, env.target); len(rows) != 0 {
					t.Errorf("events after failed cancel = %d, want 0", len(rows))
				}
			case "retry":
				env := newLCEnv(t, nil)
				env.seedTarget(nil)
				seg := wi2FailedSegment(t, env, "train/main/fail-retry", "head-fail-retry", nil)
				wi2SeedRunFailure(t, env, seg.ID, 1221, 1, `{"hosted":1}`)
				env.svc.sessions = sess
				if _, err := env.svc.Retry(context.Background(), RetryRequest{ID: seg.ID, RequestedBy: "op"}); err == nil {
					t.Fatal("Retry succeeded with unexpected Require error")
				}
				got := env.segment(seg.ID)
				if got.State != "failed" || got.FailedAt == nil {
					t.Errorf("segment after failed retry = %+v, want failed", got)
				}
				if rows := eventMetadataRows(t, env.db, env.repo, env.target); len(rows) != 0 {
					t.Errorf("events after failed retry = %d, want 0", len(rows))
				}
				if actions := env.actions(); len(actions) != 0 {
					t.Errorf("actions after failed retry = %d, want 0", len(actions))
				}
			case "accept":
				env := newLCEnv(t, nil)
				env.seedTarget(nil)
				seg := wi2FailedSegment(t, env, "train/main/fail-accept", "head-fail-accept", nil)
				wi2SeedRunFailure(t, env, seg.ID, 1222, 1, `{"hosted":1}`)
				env.svc.sessions = sess
				if _, err := env.svc.Accept(context.Background(), AcceptRequest{ID: seg.ID, Reason: "known flaky", RequestedBy: "op"}); err == nil {
					t.Fatal("Accept succeeded with unexpected Require error")
				}
				got := env.segment(seg.ID)
				if got.State != "failed" || got.AcceptedFailure {
					t.Errorf("segment after failed accept = %+v, want failed", got)
				}
				if rows := eventMetadataRows(t, env.db, env.repo, env.target); len(rows) != 0 {
					t.Errorf("events after failed accept = %d, want 0", len(rows))
				}
			case "pause":
				env := newLCEnv(t, nil)
				env.seedTarget(nil)
				env.svc.sessions = sess
				if _, err := env.svc.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op"}); err == nil {
					t.Fatal("Pause succeeded with unexpected Require error")
				}
				target := wi2TargetRow(t, env)
				if target.Paused || target.PausedSince != nil || target.PausedReason != "" {
					t.Errorf("target after failed pause = %+v, want unpaused", target)
				}
				if rows := eventMetadataRows(t, env.db, env.repo, env.target); len(rows) != 0 {
					t.Errorf("events after failed pause = %d, want 0", len(rows))
				}
			case "resume":
				env := newLCEnv(t, nil)
				pausedAt := env.now
				env.seedTarget(func(row *targetRow) {
					row.Paused = true
					row.PausedSince = &pausedAt
					row.PausedReason = "maintenance"
				})
				env.svc.sessions = sess
				if _, err := env.svc.Resume(context.Background(), ResumeRequest{Target: "main", Reason: "fixed", RequestedBy: "op"}); err == nil {
					t.Fatal("Resume succeeded with unexpected Require error")
				}
				target := wi2TargetRow(t, env)
				if !target.Paused || target.PausedSince == nil || !target.PausedSince.Equal(pausedAt) || target.PausedReason != "maintenance" {
					t.Errorf("target after failed resume = %+v, want still paused", target)
				}
				if rows := eventMetadataRows(t, env.db, env.repo, env.target); len(rows) != 0 {
					t.Errorf("events after failed resume = %d, want 0", len(rows))
				}
			}
			calls, txNil := sess.snapshot()
			if calls != 1 || txNil {
				t.Errorf("Require calls = %d txNil=%v, want 1 call inside a transaction", calls, txNil)
			}
		})
	}
}

// TestEventMetadataStoreAppendColumns checks store event appends fill segment columns from the segment row and write NULL actor sessions when unset.
func TestEventMetadataStoreAppendColumns(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	sessionID := int64(55)
	segment := segmentRow{
		Repo:        storeTestRepoA,
		Target:      "main",
		Branch:      "train/main/store-meta",
		Kind:        "segment",
		Base:        "base-store",
		Head:        "head-store",
		RequestedBy: "dev",
		State:       "accepted",
		AcceptedAt:  storeTestBaseTime,
		SessionID:   &sessionID,
	}
	if err := st.insertSegment(db, &segment); err != nil {
		t.Fatalf("insertSegment: %v", err)
	}
	events, cursor, err := st.appendEventsWithSession(db, storeTestRepoA, "main", []EventDraft{
		{
			Type: eventTypeSegmentVoided,
			At:   storeTestBaseTime.Add(time.Second),
			Payload: SegmentVoidedPayload{
				SegmentID: segment.ID,
				Branch:    "payload-branch",
				Head:      "payload-head",
				Reason:    "cancelled",
				By:        "op",
			},
		},
		{
			Type:    eventTypeTargetPaused,
			At:      storeTestBaseTime.Add(2 * time.Second),
			Payload: TargetPausedPayload{Target: "main", Reason: "maintenance", RequestedBy: "op"},
		},
		{
			Type: eventTypeSegmentAccepted,
			At:   storeTestBaseTime.Add(3 * time.Second),
			Payload: SegmentAcceptedPayload{
				SegmentID: 9999,
				Kind:      "segment",
				Branch:    "missing-branch",
				Head:      "missing-head",
			},
		},
	}, session.SessionID(66))
	if err != nil {
		t.Fatalf("appendEventsWithSession: %v", err)
	}
	if len(events) != 3 || cursor != 3 {
		t.Fatalf("appendEventsWithSession = %d events cursor %d, want 3/3", len(events), cursor)
	}
	rows := eventMetadataRows(t, db, storeTestRepoA, "main")
	if len(rows) != 3 {
		t.Fatalf("stored rows = %d, want 3", len(rows))
	}
	eventMetadataAssertActor(t, rows[0], 66)
	eventMetadataAssertSegmentColumns(t, rows[0], segment.Branch, segment.Head, 55)
	eventMetadataAssertActor(t, rows[1], 66)
	eventMetadataAssertSegmentColumns(t, rows[1], "", "", 0)
	eventMetadataAssertActor(t, rows[2], 66)
	eventMetadataAssertSegmentColumns(t, rows[2], "", "", 0)

	// The four-argument store path writes NULL actor sessions while still filling segment columns.
	directEvents, directCursor, err := st.appendEvents(db, storeTestRepoA, "main", []EventDraft{
		{
			Type:    eventTypeSegmentVoided,
			At:      storeTestBaseTime.Add(4 * time.Second),
			Payload: SegmentVoidedPayload{SegmentID: segment.ID, Reason: "cancelled"},
		},
		{
			Type:    eventTypeTargetPaused,
			At:      storeTestBaseTime.Add(5 * time.Second),
			Payload: TargetPausedPayload{Target: "main", Reason: "maintenance"},
		},
	})
	if err != nil {
		t.Fatalf("appendEvents: %v", err)
	}
	if len(directEvents) != 2 || directCursor != 5 {
		t.Fatalf("direct append = %d events cursor %d, want 2/5", len(directEvents), directCursor)
	}
	rows = eventMetadataRows(t, db, storeTestRepoA, "main")
	if len(rows) != 5 {
		t.Fatalf("stored rows after direct append = %d, want 5", len(rows))
	}
	eventMetadataAssertActor(t, rows[3], 0)
	eventMetadataAssertSegmentColumns(t, rows[3], segment.Branch, segment.Head, 55)
	eventMetadataAssertActor(t, rows[4], 0)
	eventMetadataAssertSegmentColumns(t, rows[4], "", "", 0)

	decoded, err := st.eventsAfter(db, storeTestRepoA, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if len(decoded) != 5 {
		t.Fatalf("decoded events = %d, want 5", len(decoded))
	}
	for _, event := range decoded {
		eventMetadataAssertNoInternalFields(t, event)
	}
	for i, want := range []string{eventTypeSegmentVoided, eventTypeTargetPaused, eventTypeSegmentAccepted, eventTypeSegmentVoided, eventTypeTargetPaused} {
		if decoded[i].Type != want {
			t.Errorf("decoded event %d type = %q, want %q", i, decoded[i].Type, want)
		}
	}
	event, wire, err := eventFromRow(rows[0])
	if err != nil {
		t.Fatalf("eventFromRow: %v", err)
	}
	eventMetadataAssertNoInternalFields(t, event)
	var wireFields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &wireFields); err != nil {
		t.Fatalf("decoding eventFromRow wire: %v", err)
	}
	for _, key := range []string{"segment_branch", "segment_head", "segment_session_id", "actor_session_id"} {
		if _, ok := wireFields[key]; ok {
			t.Errorf("eventFromRow wire includes internal field %q: %s", key, wire)
		}
	}
}

// TestEventMetadataServicePathLeavesActorNull checks service-originated events leave actor_session_id NULL without consulting sessions.
func TestEventMetadataServicePathLeavesActorNull(t *testing.T) {
	env := newLCEnv(t, nil)
	env.seedTarget(nil)
	sessionID := int64(55)
	failedAt := env.now.Add(-time.Hour)
	seg := wi2FailedSegment(t, env, "train/main/timeout-meta", "head-timeout-meta", func(row *segmentRow) {
		row.SessionID = &sessionID
		row.FailedAt = &failedAt
	})
	sess := &eventMetadataSessions{}
	sess.setCaller(999)
	env.svc.sessions = sess

	voided, err := stageFailureTimeout(context.Background(), env.svc, env.arb, env.act, env.actor, env.tickState(), env.now, 30*time.Minute)
	if err != nil {
		t.Fatalf("stageFailureTimeout: %v", err)
	}
	if !reflect.DeepEqual(voided, []int64{seg.ID}) {
		t.Fatalf("voided = %v, want [%d]", voided, seg.ID)
	}
	rows := eventMetadataRows(t, env.db, env.repo, env.target)
	if len(rows) != 1 || rows[0].Type != eventTypeSegmentVoided {
		t.Fatalf("event rows = %+v, want one segment_voided", rows)
	}
	eventMetadataAssertActor(t, rows[0], 0)
	eventMetadataAssertSegmentColumns(t, rows[0], "train/main/timeout-meta", "head-timeout-meta", 55)
	if calls, _ := sess.snapshot(); calls != 0 {
		t.Errorf("service path called Require %d times, want 0", calls)
	}
}

// TestEventMetadataManagerSessionsWiring checks NewManager passes its sessions service to resolved train services.
func TestEventMetadataManagerSessionsWiring(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	project := managerResolveProject(701, "acme/wire", "main")
	sess := &managerResolveSessions{project: project}
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	db := opts.DB
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	resolved, err := m.Resolve(context.Background(), "acme/wire")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.sessions != sess {
		t.Fatalf("resolved service sessions = %#v, want manager sessions %#v", resolved.sessions, sess)
	}
	sess.setRequireCaller(session.Caller{Session: session.Session{ID: 701, Name: "architect"}})
	if _, err := resolved.Pause(context.Background(), PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "op"}); err != nil {
		t.Fatalf("Pause through manager service: %v", err)
	}
	rows := eventMetadataRows(t, db, "project:701", "main")
	if len(rows) != 1 || rows[0].Type != eventTypeTargetPaused {
		t.Fatalf("event rows = %+v, want one target_paused", rows)
	}
	eventMetadataAssertActor(t, rows[0], 701)
	eventMetadataAssertSegmentColumns(t, rows[0], "", "", 0)
	if calls := sess.requireCount(); calls != 1 {
		t.Errorf("Require calls = %d, want 1", calls)
	}
	managerTestStop(t, m)
}

// TestEventMetadataEventJSONExcludesInternals checks Event JSON omits the four internal event columns.
func TestEventMetadataEventJSONExcludesInternals(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	event := Event{
		ID:            1,
		Type:          eventTypeSegmentBlocked,
		At:            at,
		Target:        "main",
		SchemaVersion: 1,
		SegmentID:     17,
	}
	eventMetadataAssertNoInternalFields(t, event)
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling event: %v", err)
	}
	if strings.Contains(string(encoded), "segment_branch") ||
		strings.Contains(string(encoded), "segment_head") ||
		strings.Contains(string(encoded), "segment_session_id") ||
		strings.Contains(string(encoded), "actor_session_id") {
		t.Errorf("event JSON leaks internal columns: %s", encoded)
	}
}
