package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

type submitWindowTestSessions struct {
	session.Service
	mu           sync.Mutex
	caller       session.SessionID
	requireErr   error
	current      map[session.SessionID]session.SessionID
	requireCalls int
	txNil        bool
}

func (s *submitWindowTestSessions) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	s.mu.Lock()
	s.requireCalls++
	if tx == nil {
		s.txNil = true
	}
	err := s.requireErr
	caller := s.caller
	s.mu.Unlock()
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return session.Caller{}, ctxErr
		}
	}
	if err != nil {
		return session.Caller{}, err
	}
	return session.Caller{Session: session.Session{ID: caller, Name: "session"}}, nil
}

func (s *submitWindowTestSessions) CurrentOf(_ *gorm.DB, ids []session.SessionID) (map[session.SessionID]session.SessionID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[session.SessionID]session.SessionID, len(ids))
	for _, id := range ids {
		if mapped, ok := s.current[id]; ok {
			out[id] = mapped
		} else {
			out[id] = id
		}
	}
	return out, nil
}

func (s *submitWindowTestSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (s *submitWindowTestSessions) setCaller(id session.SessionID) {
	s.mu.Lock()
	s.caller = id
	s.mu.Unlock()
}

func (s *submitWindowTestSessions) setRequireErr(err error) {
	s.mu.Lock()
	s.requireErr = err
	s.mu.Unlock()
}

func (s *submitWindowTestSessions) setCurrent(current map[session.SessionID]session.SessionID) {
	s.mu.Lock()
	s.current = current
	s.mu.Unlock()
}

func (s *submitWindowTestSessions) snapshotRequire() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireCalls, s.txNil
}

func newSubmitWindowTestEnv(t *testing.T, mutate func(*Config)) (*submitTestEnv, *submitWindowTestSessions) {
	t.Helper()
	cfg := submitTestConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	env := newSubmitTestService(t, submitTestServiceOptions{cfg: cfg})
	env.gh.setBranch("main", submitTestSHA('1'))
	submitRegisterTarget(t, env, "main", submitTestSHA('1'))
	sess := &submitWindowTestSessions{}
	env.svc.sessions = sess
	return env, sess
}

func submitWindowTestIntPtr(value int) *int {
	return &value
}

func submitWindowTestRows(t *testing.T, env *submitTestEnv, target string) []submitWindowRow {
	t.Helper()
	var rows []submitWindowRow
	if err := env.db.Table("train_submit_windows").
		Where("repo = ? AND target = ?", env.svc.repoKey(), target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading submit window rows for %s: %v", target, err)
	}
	return rows
}

func submitWindowTestRowByID(t *testing.T, env *submitTestEnv, id int64) submitWindowRow {
	t.Helper()
	var row submitWindowRow
	if err := env.db.Table("train_submit_windows").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading submit window %d: %v", id, err)
	}
	return row
}

func submitWindowTestInsertRow(t *testing.T, env *submitTestEnv, row submitWindowRow) submitWindowRow {
	t.Helper()
	if row.Repo == "" {
		row.Repo = env.svc.repoKey()
	}
	if err := env.db.Table("train_submit_windows").Create(&row).Error; err != nil {
		t.Fatalf("inserting submit window: %v", err)
	}
	return row
}

func submitWindowTestAssertProblem(t *testing.T, err error, code apperr.Code, status int, title string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected problem %s (%d), got nil error", code, status)
	}
	var aerr *apperr.Error
	if !errors.As(err, &aerr) || aerr == nil {
		t.Fatalf("error %v (%T) is not *apperr.Error", err, err)
	}
	p := apperr.Problem(aerr)
	if aerr.Code != code || p.Type != apperr.ProblemType(code) {
		t.Errorf("problem code/type = %q/%q, want %q/%q", aerr.Code, p.Type, code, apperr.ProblemType(code))
	}
	if p.Status != status || aerr.StatusCode() != status {
		t.Errorf("problem status = %d/%d, want %d", p.Status, aerr.StatusCode(), status)
	}
	if title != "" && p.Title != title {
		t.Errorf("problem title = %q, want %q", p.Title, title)
	}
	return aerr
}

func submitWindowTestAssertEventSession(t *testing.T, row eventRow, want session.SessionID) {
	t.Helper()
	if row.WindowSessionID == nil || *row.WindowSessionID != int64(want) {
		t.Errorf("event %d window_session_id = %v, want %d", row.ID, row.WindowSessionID, want)
	}
}

func submitWindowTestAssertTime(t *testing.T, label string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func submitWindowTestAssertTimeValue(t *testing.T, label string, got time.Time, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func submitWindowTestGrantedPayload(t *testing.T, row eventRow) SubmitWindowGrantedPayload {
	t.Helper()
	var payload SubmitWindowGrantedPayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding granted payload: %v", err)
	}
	return payload
}

func submitWindowTestClaimedPayload(t *testing.T, row eventRow) SubmitWindowClaimedPayload {
	t.Helper()
	var payload SubmitWindowClaimedPayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding claimed payload: %v", err)
	}
	return payload
}

func submitWindowTestEndedPayload(t *testing.T, row eventRow) SubmitWindowEndedPayload {
	t.Helper()
	var payload SubmitWindowEndedPayload
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		t.Fatalf("decoding ended payload: %v", err)
	}
	return payload
}

// TestClaimGrantsWhenFree checks a claim with no holder grants the window and records the grant event.
func TestClaimGrantsWhenFree(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	sess.setCaller(101)
	ctx := context.Background()

	resp, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "unit-a", RequestedBy: "alice"})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if resp.WindowID <= 0 {
		t.Fatalf("window_id = %d, want positive", resp.WindowID)
	}
	if resp.State != "held" {
		t.Errorf("state = %q, want held", resp.State)
	}
	if resp.Position != 0 {
		t.Errorf("position = %d, want 0", resp.Position)
	}
	if resp.Segments != 1 {
		t.Errorf("segments = %d, want 1", resp.Segments)
	}
	if resp.Holder != nil {
		t.Errorf("holder = %+v, want nil", resp.Holder)
	}
	status, err := env.svc.Status(ctx, StatusRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if resp.NextBase == nil || *resp.NextBase != status.NextBase {
		t.Errorf("next_base = %v, want %q", resp.NextBase, status.NextBase)
	}
	wantExpires := submitTestTime.Add(env.svc.cfg.SubmitWindowTimeout)
	if resp.ExpiresAt == nil || !resp.ExpiresAt.Equal(wantExpires) {
		t.Errorf("expires_at = %v, want %v", resp.ExpiresAt, wantExpires)
	}

	rows := submitWindowTestRows(t, env, "main")
	if len(rows) != 1 {
		t.Fatalf("window rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ID != resp.WindowID || row.SessionID != 101 || row.Tag != "unit-a" || row.RequestedBy != "alice" ||
		row.Segments != 1 || row.Submitted != 0 || row.State != string(submitWindowHeld) {
		t.Errorf("window row = %+v, want held row for session 101", row)
	}
	if row.EndReason != nil || row.EndedAt != nil || row.SegmentID != nil {
		t.Errorf("window row end fields = reason %v ended %v segment %v, want nil", row.EndReason, row.EndedAt, row.SegmentID)
	}
	submitWindowTestAssertTimeValue(t, "claimed_at", row.ClaimedAt, submitTestTime)
	submitWindowTestAssertTime(t, "granted_at", row.GrantedAt, submitTestTime)
	submitWindowTestAssertTime(t, "expires_at", row.ExpiresAt, wantExpires)

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 || events[0].Type != eventTypeSubmitWindowGranted {
		t.Fatalf("events = %+v, want one submit_window_granted", events)
	}
	eventMetadataAssertActor(t, events[0], 101)
	submitWindowTestAssertEventSession(t, events[0], 101)
	submitWindowTestAssertTimeValue(t, "granted event at", events[0].At, submitTestTime)
	payload := submitWindowTestGrantedPayload(t, events[0])
	if payload.WindowID != resp.WindowID || payload.Tag != "unit-a" || payload.RequestedBy != "alice" || payload.NextBase != *resp.NextBase {
		t.Errorf("granted payload = %+v, want window %d next_base %q", payload, resp.WindowID, *resp.NextBase)
	}
	if payload.Queued {
		t.Errorf("granted payload queued = true, want false")
	}
	submitWindowTestAssertTimeValue(t, "granted payload expires_at", payload.ExpiresAt, wantExpires)
}

// TestClaimQueuesBehindHolder checks later sessions wait in claim order and see the holder.
func TestClaimQueuesBehindHolder(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()

	sess.setCaller(201)
	holder, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-tag", RequestedBy: "alice"})
	if err != nil {
		t.Fatalf("first Claim: %v", err)
	}
	if holder.State != "held" || holder.ExpiresAt == nil {
		t.Fatalf("holder response = %+v, want held with expires_at", holder)
	}

	sess.setCaller(202)
	second, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("second Claim: %v", err)
	}
	sess.setCaller(203)
	third, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "c-tag", RequestedBy: "carol", Segments: submitWindowTestIntPtr(1)})
	if err != nil {
		t.Fatalf("third Claim: %v", err)
	}

	for _, tc := range []struct {
		name     string
		resp     ClaimResponse
		position int
	}{
		{name: "second", resp: second, position: 1},
		{name: "third", resp: third, position: 2},
	} {
		if tc.resp.WindowID <= 0 || tc.resp.WindowID == holder.WindowID {
			t.Errorf("%s window_id = %d, want a new window", tc.name, tc.resp.WindowID)
		}
		if tc.resp.State != "waiting" {
			t.Errorf("%s state = %q, want waiting", tc.name, tc.resp.State)
		}
		if tc.resp.Position != tc.position {
			t.Errorf("%s position = %d, want %d", tc.name, tc.resp.Position, tc.position)
		}
		if tc.resp.NextBase != nil || tc.resp.ExpiresAt != nil {
			t.Errorf("%s next_base/expires_at = %v/%v, want nil", tc.name, tc.resp.NextBase, tc.resp.ExpiresAt)
		}
		if tc.resp.Holder == nil {
			t.Fatalf("%s holder = nil, want holder", tc.name)
		}
		if tc.resp.Holder.Tag != "a-tag" || tc.resp.Holder.RequestedBy != "alice" || !tc.resp.Holder.ExpiresAt.Equal(*holder.ExpiresAt) {
			t.Errorf("%s holder = %+v, want a-tag alice expires %v", tc.name, tc.resp.Holder, *holder.ExpiresAt)
		}
	}

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	if events[0].Type != eventTypeSubmitWindowGranted || events[1].Type != eventTypeSubmitWindowClaimed || events[2].Type != eventTypeSubmitWindowClaimed {
		t.Fatalf("event types = %s/%s/%s", events[0].Type, events[1].Type, events[2].Type)
	}
	eventMetadataAssertActor(t, events[0], 201)
	eventMetadataAssertActor(t, events[1], 202)
	eventMetadataAssertActor(t, events[2], 203)
	submitWindowTestAssertEventSession(t, events[0], 201)
	submitWindowTestAssertEventSession(t, events[1], 202)
	submitWindowTestAssertEventSession(t, events[2], 203)

	secondPayload := submitWindowTestClaimedPayload(t, events[1])
	if secondPayload.WindowID != second.WindowID || secondPayload.Tag != "b-tag" || secondPayload.RequestedBy != "bob" || secondPayload.Position != 1 {
		t.Errorf("second claimed payload = %+v, want window %d position 1", secondPayload, second.WindowID)
	}
	thirdPayload := submitWindowTestClaimedPayload(t, events[2])
	if thirdPayload.WindowID != third.WindowID || thirdPayload.Tag != "c-tag" || thirdPayload.RequestedBy != "carol" || thirdPayload.Position != 2 {
		t.Errorf("third claimed payload = %+v, want window %d position 2", thirdPayload, third.WindowID)
	}
}

// TestClaimIsIdempotent checks repeated claims keep the original window fields and append no events.
func TestClaimIsIdempotent(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()

	sess.setCaller(301)
	held, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-original", RequestedBy: "alice", Segments: submitWindowTestIntPtr(2)})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	env.clk.Advance(30 * time.Second)
	sess.setCaller(302)
	waiting, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-original", RequestedBy: "bob"})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}
	env.clk.Advance(10 * time.Second)
	sess.setCaller(303)
	if _, claimErr := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "c-original", RequestedBy: "carol"}); claimErr != nil {
		t.Fatalf("C Claim: %v", claimErr)
	}
	before := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(before) != 3 {
		t.Fatalf("events after three claims = %d, want 3", len(before))
	}

	sess.setCaller(301)
	heldAgain, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-changed", RequestedBy: "mallory", Segments: submitWindowTestIntPtr(3)})
	if err != nil {
		t.Fatalf("A re-claim: %v", err)
	}
	if heldAgain.WindowID != held.WindowID || heldAgain.State != "held" || heldAgain.Segments != 2 || heldAgain.Position != 0 {
		t.Errorf("A re-claim = %+v, want original held window %d with segments 2", heldAgain, held.WindowID)
	}
	if heldAgain.NextBase == nil || *heldAgain.NextBase != *held.NextBase {
		t.Errorf("A re-claim next_base = %v, want %v", heldAgain.NextBase, held.NextBase)
	}
	if heldAgain.ExpiresAt == nil || !heldAgain.ExpiresAt.Equal(*held.ExpiresAt) {
		t.Errorf("A re-claim expires_at = %v, want %v", heldAgain.ExpiresAt, held.ExpiresAt)
	}
	heldRow := submitWindowTestRowByID(t, env, held.WindowID)
	if heldRow.Tag != "a-original" || heldRow.RequestedBy != "alice" || heldRow.Segments != 2 {
		t.Errorf("held row after re-claim = %+v, want original tag/requested_by/segments", heldRow)
	}

	sess.setCaller(302)
	waitingAgain, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-changed", RequestedBy: "mallory", Segments: submitWindowTestIntPtr(3)})
	if err != nil {
		t.Fatalf("B re-claim: %v", err)
	}
	if waitingAgain.WindowID != waiting.WindowID || waitingAgain.State != "waiting" || waitingAgain.Segments != 1 || waitingAgain.Position != 1 {
		t.Errorf("B re-claim = %+v, want original waiting window %d at position 1", waitingAgain, waiting.WindowID)
	}
	waitingRow := submitWindowTestRowByID(t, env, waiting.WindowID)
	if waitingRow.Tag != "b-original" || waitingRow.RequestedBy != "bob" || waitingRow.Segments != 1 {
		t.Errorf("waiting row after re-claim = %+v, want original tag/requested_by/segments", waitingRow)
	}

	after := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(after) != len(before) {
		t.Errorf("events after re-claims = %d, want %d", len(after), len(before))
	}
}

// TestClaimRepairsWaitingWithoutHeld checks a claim on a target with waiting
// rows but no held row hands the earliest waiter the window first, queues the
// caller behind it, and then treats the earliest waiter's own claim as idempotent.
func TestClaimRepairsWaitingWithoutHeld(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()
	env.clk.Advance(10 * time.Minute)
	now := env.clk.Now()

	earliestAt := now.Add(-5 * time.Minute)
	secondAt := now.Add(-2 * time.Minute)
	earliest := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   601,
		Tag:         "a-tag",
		RequestedBy: "alice",
		Segments:    2,
		State:       string(submitWindowWaiting),
		ClaimedAt:   earliestAt,
	})
	second := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   602,
		Tag:         "b-tag",
		RequestedBy: "bob",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   secondAt,
	})
	if earliest.ID >= second.ID {
		t.Fatalf("earliest waiter id %d not lower than second %d", earliest.ID, second.ID)
	}
	targetInfo, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target: found=%v err=%v", found, err)
	}
	open, err := env.svc.store.openSegments(env.db, env.svc.repoKey(), "main")
	if err != nil {
		t.Fatalf("openSegments: %v", err)
	}
	wantNextBase := nextBaseFor(targetInfo, open)
	wantExpires := now.Add(env.svc.cfg.SubmitWindowTimeout)

	sess.setCaller(603)
	resp, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "c-tag", RequestedBy: "carol"})
	if err != nil {
		t.Fatalf("Claim as third session: %v", err)
	}
	if resp.State != "waiting" || resp.Position != 2 || resp.Segments != 1 || resp.NextBase != nil || resp.ExpiresAt != nil {
		t.Errorf("third session claim = %+v, want waiting at position 2", resp)
	}
	if resp.Holder == nil || resp.Holder.Tag != "a-tag" || resp.Holder.RequestedBy != "alice" || !resp.Holder.ExpiresAt.Equal(wantExpires) {
		t.Errorf("third session claim holder = %+v, want repaired holder for alice", resp.Holder)
	}

	earliestAfter := submitWindowTestRowByID(t, env, earliest.ID)
	if earliestAfter.State != string(submitWindowHeld) {
		t.Errorf("earliest waiter state = %q, want held", earliestAfter.State)
	}
	submitWindowTestAssertTime(t, "earliest waiter granted_at", earliestAfter.GrantedAt, now)
	submitWindowTestAssertTime(t, "earliest waiter expires_at", earliestAfter.ExpiresAt, wantExpires)
	secondAfter := submitWindowTestRowByID(t, env, second.ID)
	if secondAfter.State != string(submitWindowWaiting) || secondAfter.GrantedAt != nil || secondAfter.ExpiresAt != nil {
		t.Errorf("second waiter after repair = %+v, want waiting", secondAfter)
	}

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Type != eventTypeSubmitWindowGranted || events[1].Type != eventTypeSubmitWindowClaimed {
		t.Fatalf("event types = %s/%s, want granted/claimed", events[0].Type, events[1].Type)
	}
	eventMetadataAssertActor(t, events[0], 603)
	eventMetadataAssertActor(t, events[1], 603)
	submitWindowTestAssertEventSession(t, events[0], 601)
	submitWindowTestAssertEventSession(t, events[1], 603)
	submitWindowTestAssertTimeValue(t, "granted event at", events[0].At, now)
	submitWindowTestAssertTimeValue(t, "claimed event at", events[1].At, now)
	grantedPayload := submitWindowTestGrantedPayload(t, events[0])
	if grantedPayload.WindowID != earliest.ID || grantedPayload.Tag != "a-tag" || grantedPayload.RequestedBy != "alice" ||
		grantedPayload.NextBase != wantNextBase || !grantedPayload.Queued {
		t.Errorf("granted payload = %+v, want queued grant for earliest waiter %d next_base %q", grantedPayload, earliest.ID, wantNextBase)
	}
	submitWindowTestAssertTimeValue(t, "granted payload expires_at", grantedPayload.ExpiresAt, wantExpires)
	claimedPayload := submitWindowTestClaimedPayload(t, events[1])
	if claimedPayload.WindowID != resp.WindowID || claimedPayload.Tag != "c-tag" || claimedPayload.RequestedBy != "carol" || claimedPayload.Position != 2 {
		t.Errorf("claimed payload = %+v, want new window for third session position 2", claimedPayload)
	}

	sess.setCaller(601)
	earliestClaim, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-changed", RequestedBy: "mallory"})
	if err != nil {
		t.Fatalf("Claim as earliest waiter: %v", err)
	}
	if earliestClaim.WindowID != earliest.ID || earliestClaim.State != "held" || earliestClaim.Segments != 2 || earliestClaim.Holder != nil {
		t.Errorf("earliest waiter claim = %+v, want original held window %d", earliestClaim, earliest.ID)
	}
	if earliestClaim.NextBase == nil || *earliestClaim.NextBase != wantNextBase || earliestClaim.ExpiresAt == nil || !earliestClaim.ExpiresAt.Equal(wantExpires) {
		t.Errorf("earliest waiter claim next_base/expires_at = %v/%v, want %q/%v", earliestClaim.NextBase, earliestClaim.ExpiresAt, wantNextBase, wantExpires)
	}
	if after := eventMetadataRows(t, env.db, env.svc.repoKey(), "main"); len(after) != 2 {
		t.Errorf("events after idempotent claim = %d, want still 2", len(after))
	}
}

// TestClaimSegmentsRange checks the segments default and range validation, and that rejected claims write no rows.
func TestClaimSegmentsRange(t *testing.T) {
	ctx := context.Background()
	setCapacity := func(cfg *Config) { cfg.TrainCapacity = 3 }

	t.Run("omitted defaults to 1", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, setCapacity)
		sess.setCaller(1101)
		resp, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "t", RequestedBy: "alice"})
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if resp.Segments != 1 {
			t.Errorf("response segments = %d, want 1", resp.Segments)
		}
		rows := submitWindowTestRows(t, env, "main")
		if len(rows) != 1 || rows[0].Segments != 1 {
			t.Fatalf("window rows = %+v, want one row with segments 1", rows)
		}
	})

	t.Run("given capacity accepted", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, setCapacity)
		sess.setCaller(1102)
		resp, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", RequestedBy: "alice", Segments: submitWindowTestIntPtr(3)})
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if resp.Segments != 3 {
			t.Errorf("response segments = %d, want 3", resp.Segments)
		}
		rows := submitWindowTestRows(t, env, "main")
		if len(rows) != 1 || rows[0].Segments != 3 {
			t.Fatalf("window rows = %+v, want one row with segments 3", rows)
		}
	})

	for _, tc := range []struct {
		name     string
		segments int
	}{
		{name: "zero rejected", segments: 0},
		{name: "above capacity rejected", segments: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, sess := newSubmitWindowTestEnv(t, setCapacity)
			sess.setCaller(1103)
			_, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", RequestedBy: "alice", Segments: submitWindowTestIntPtr(tc.segments)})
			aerr := submitWindowTestAssertProblem(t, err, apperr.InvalidArgument, 400, "Bad Request")
			detail := apperr.Problem(aerr).Detail
			if !strings.Contains(detail, "segments") || !strings.Contains(detail, "3") {
				t.Errorf("problem detail = %q, want segments upper bound 3", detail)
			}
			if count := submitTestCount(t, env.db, "train_submit_windows"); count != 0 {
				t.Errorf("window rows after rejected claim = %d, want 0", count)
			}
			if count := submitTestCount(t, env.db, "train_events"); count != 0 {
				t.Errorf("events after rejected claim = %d, want 0", count)
			}
		})
	}
}

// TestClaimReleaseRequireSession checks session errors pass through unchanged and write nothing.
func TestClaimReleaseRequireSession(t *testing.T) {
	ctx := context.Background()
	modes := []struct {
		name   string
		code   apperr.Code
		status int
		msg    string
	}{
		{name: "no-session-key", code: apperr.NoSessionKey, status: 401, msg: "session has no identifier"},
		{name: "not-registered", code: apperr.NotRegistered, status: 401, msg: "session is not registered"},
		{name: "taken-over", code: apperr.TakenOver, status: 410, msg: "session was taken over"},
	}
	operations := []struct {
		name string
		call func(env *submitTestEnv) error
	}{
		{name: "claim", call: func(env *submitTestEnv) error {
			_, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", RequestedBy: "alice"})
			return err
		}},
		{name: "release", call: func(env *submitTestEnv) error {
			_, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
			return err
		}},
	}
	for _, mode := range modes {
		for _, op := range operations {
			t.Run(mode.name+"/"+op.name, func(t *testing.T) {
				env, sess := newSubmitWindowTestEnv(t, nil)
				want := apperr.New(mode.code, "%s", mode.msg)
				sess.setRequireErr(want)
				err := op.call(env)
				aerr := submitWindowTestAssertProblem(t, err, mode.code, mode.status, "")
				gotProblem := apperr.Problem(aerr)
				wantProblem := apperr.Problem(want)
				if gotProblem.Type != wantProblem.Type || gotProblem.Title != wantProblem.Title ||
					gotProblem.Status != wantProblem.Status || gotProblem.Detail != wantProblem.Detail {
					t.Errorf("problem = %+v, want %+v", gotProblem, wantProblem)
				}
				if count := submitTestCount(t, env.db, "train_submit_windows"); count != 0 {
					t.Errorf("window rows = %d, want 0", count)
				}
				if count := submitTestCount(t, env.db, "train_events"); count != 0 {
					t.Errorf("events = %d, want 0", count)
				}
				calls, txNil := sess.snapshotRequire()
				if calls != 1 || txNil {
					t.Errorf("Require calls = %d txNil=%v, want 1 call inside a transaction", calls, txNil)
				}
			})
		}
	}
}

// TestClaimTargetValidation checks target rejection carries target extensions and paused, broken or full targets still grant.
func TestClaimTargetValidation(t *testing.T) {
	ctx := context.Background()
	env, sess := newSubmitWindowTestEnv(t, func(cfg *Config) { cfg.TrainCapacity = 2 })
	sess.setCaller(401)

	_, err := env.svc.Claim(ctx, ClaimRequest{Target: "feature/x", RequestedBy: "alice"})
	aerr := submitWindowTestAssertProblem(t, err, apperr.InvalidArgument, 400, "Bad Request")
	if aerr.Extensions["target"] != "feature/x" {
		t.Errorf("target extension = %#v, want feature/x", aerr.Extensions["target"])
	}
	allowed, ok := aerr.Extensions["allowed_targets"].([]string)
	if !ok || !reflect.DeepEqual(allowed, env.svc.cfg.AllowedTargets) {
		t.Errorf("allowed_targets extension = %#v, want %#v", aerr.Extensions["allowed_targets"], env.svc.cfg.AllowedTargets)
	}
	if count := submitTestCount(t, env.db, "train_submit_windows"); count != 0 {
		t.Errorf("window rows after disallowed target = %d, want 0", count)
	}

	pausedHead := submitTestSHA('2')
	env.gh.setBranch("integ/paused", pausedHead)
	submitRegisterTarget(t, env, "integ/paused", pausedHead)
	pausedRow, found, loadErr := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "integ/paused")
	if loadErr != nil || !found {
		t.Fatalf("loading paused target: found=%v err=%v", found, loadErr)
	}
	pausedAt := submitTestTime
	pausedRow.Paused = true
	pausedRow.PausedSince = &pausedAt
	pausedRow.PausedReason = "maintenance"
	pausedRow.Updated = pausedAt
	if err := env.svc.store.updateTarget(env.db, pausedRow); err != nil {
		t.Fatalf("updating paused target: %v", err)
	}

	brokenHead := submitTestSHA('3')
	env.gh.setBranch("integ/broken", brokenHead)
	submitRegisterTarget(t, env, "integ/broken", brokenHead)
	brokenRow, found, loadErr := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "integ/broken")
	if loadErr != nil || !found {
		t.Fatalf("loading broken target: found=%v err=%v", found, loadErr)
	}
	brokenAt := submitTestTime
	brokenRow.BrokenAt = &brokenAt
	brokenRow.BrokenHead = brokenHead
	brokenRow.BrokenLastPassed = submitTestSHA('1')
	brokenRow.Updated = brokenAt
	if err := env.svc.store.updateTarget(env.db, brokenRow); err != nil {
		t.Fatalf("updating broken target: %v", err)
	}

	fullHead := submitTestSHA('4')
	env.gh.setBranch("integ/full", fullHead)
	submitRegisterTarget(t, env, "integ/full", fullHead)
	for i := 0; i < env.svc.cfg.TrainCapacity; i++ {
		seg := segmentRow{
			Repo:        env.svc.repoKey(),
			Target:      "integ/full",
			Branch:      fmt.Sprintf("train/integ/full/seg-%d", i),
			Kind:        "segment",
			Base:        fullHead,
			Head:        submitTestSHA(byte('a' + i)),
			RequestedBy: "seed",
			State:       "accepted",
			AcceptedAt:  submitTestTime,
		}
		if err := env.svc.store.insertSegment(env.db, &seg); err != nil {
			t.Fatalf("seeding open segment: %v", err)
		}
	}

	for _, target := range []string{"integ/paused", "integ/broken", "integ/full"} {
		resp, err := env.svc.Claim(ctx, ClaimRequest{Target: target, Tag: target, RequestedBy: "alice"})
		if err != nil {
			t.Fatalf("Claim on %s: %v", target, err)
		}
		if resp.State != "held" || resp.WindowID <= 0 {
			t.Errorf("Claim on %s = %+v, want held window", target, resp)
		}
		rows := submitWindowTestRows(t, env, target)
		if len(rows) != 1 || rows[0].State != string(submitWindowHeld) {
			t.Errorf("rows for %s = %+v, want one held row", target, rows)
		}
	}
}

// TestReleaseHandsOver checks releasing a held window ends it and grants the earliest waiter in the same transaction.
func TestReleaseHandsOver(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()
	env.clk.Advance(2 * time.Hour)
	releaseNow := env.clk.Now()

	claimedAt := releaseNow.Add(-10 * time.Minute)
	grantedAt := releaseNow.Add(-9 * time.Minute)
	expiresAt := releaseNow.Add(time.Minute)
	segmentID := int64(777)
	held := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   501,
		Tag:         "a-tag",
		RequestedBy: "alice",
		Segments:    2,
		Submitted:   1,
		State:       string(submitWindowHeld),
		ClaimedAt:   claimedAt,
		GrantedAt:   &grantedAt,
		ExpiresAt:   &expiresAt,
		SegmentID:   &segmentID,
	})
	waitersAt := releaseNow.Add(-5 * time.Minute)
	firstWaiter := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   502,
		Tag:         "b-tag",
		RequestedBy: "bob",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   waitersAt,
	})
	secondWaiter := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   503,
		Tag:         "c-tag",
		RequestedBy: "carol",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   waitersAt,
	})
	if firstWaiter.ID >= secondWaiter.ID {
		t.Fatalf("first waiter id %d not lower than second %d", firstWaiter.ID, secondWaiter.ID)
	}

	targetInfo, found, err := env.svc.store.targetByKey(env.db, env.svc.repoKey(), "main")
	if err != nil || !found {
		t.Fatalf("loading target: found=%v err=%v", found, err)
	}
	open, err := env.svc.store.openSegments(env.db, env.svc.repoKey(), "main")
	if err != nil {
		t.Fatalf("openSegments: %v", err)
	}
	wantNextBase := nextBaseFor(targetInfo, open)
	wantExpires := releaseNow.Add(env.svc.cfg.SubmitWindowTimeout)

	sess.setCaller(501)
	resp, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if resp.WindowID != held.ID || resp.State != "ended" || resp.EndReason != "released" {
		t.Errorf("Release response = %+v, want window %d ended/released", resp, held.ID)
	}

	heldAfter := submitWindowTestRowByID(t, env, held.ID)
	if heldAfter.State != string(submitWindowEnded) || heldAfter.EndReason == nil || *heldAfter.EndReason != "released" {
		t.Errorf("held row after release = %+v, want ended/released", heldAfter)
	}
	submitWindowTestAssertTime(t, "ended_at", heldAfter.EndedAt, releaseNow)
	if heldAfter.Submitted != 1 || heldAfter.SegmentID == nil || *heldAfter.SegmentID != segmentID {
		t.Errorf("held row submitted/segment = %d/%v, want 1/%d", heldAfter.Submitted, heldAfter.SegmentID, segmentID)
	}
	firstAfter := submitWindowTestRowByID(t, env, firstWaiter.ID)
	if firstAfter.State != string(submitWindowHeld) {
		t.Errorf("first waiter state = %q, want held", firstAfter.State)
	}
	submitWindowTestAssertTime(t, "first waiter granted_at", firstAfter.GrantedAt, releaseNow)
	submitWindowTestAssertTime(t, "first waiter expires_at", firstAfter.ExpiresAt, wantExpires)
	secondAfter := submitWindowTestRowByID(t, env, secondWaiter.ID)
	if secondAfter.State != string(submitWindowWaiting) || secondAfter.GrantedAt != nil || secondAfter.ExpiresAt != nil {
		t.Errorf("second waiter after release = %+v, want waiting", secondAfter)
	}

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Type != eventTypeSubmitWindowEnded || events[1].Type != eventTypeSubmitWindowGranted {
		t.Fatalf("event types = %s/%s, want ended/granted", events[0].Type, events[1].Type)
	}
	eventMetadataAssertActor(t, events[0], 501)
	eventMetadataAssertActor(t, events[1], 501)
	submitWindowTestAssertEventSession(t, events[0], 501)
	submitWindowTestAssertEventSession(t, events[1], 502)
	submitWindowTestAssertTimeValue(t, "ended event at", events[0].At, releaseNow)
	submitWindowTestAssertTimeValue(t, "granted event at", events[1].At, releaseNow)

	endedPayload := submitWindowTestEndedPayload(t, events[0])
	if endedPayload.WindowID != held.ID || endedPayload.Tag != "a-tag" || endedPayload.RequestedBy != "alice" ||
		endedPayload.EndReason != "released" || endedPayload.Segments != 2 || endedPayload.Submitted != 1 {
		t.Errorf("ended payload = %+v, want window %d released segments 2 submitted 1", endedPayload, held.ID)
	}
	if endedPayload.SubmittedSegmentID == nil || *endedPayload.SubmittedSegmentID != segmentID {
		t.Errorf("ended payload submitted_segment_id = %v, want %d", endedPayload.SubmittedSegmentID, segmentID)
	}
	grantedPayload := submitWindowTestGrantedPayload(t, events[1])
	if grantedPayload.WindowID != firstWaiter.ID || grantedPayload.Tag != "b-tag" || grantedPayload.RequestedBy != "bob" ||
		grantedPayload.NextBase != wantNextBase || !grantedPayload.Queued {
		t.Errorf("granted payload = %+v, want queued grant for waiter %d next_base %q", grantedPayload, firstWaiter.ID, wantNextBase)
	}
	submitWindowTestAssertTimeValue(t, "granted payload expires_at", grantedPayload.ExpiresAt, wantExpires)
}

// TestReleaseWaiting checks releasing a waiting window ends only that window and advances later waiters.
func TestReleaseWaiting(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()
	env.clk.Advance(time.Hour)
	releaseNow := env.clk.Now()

	claimedAt := releaseNow.Add(-10 * time.Minute)
	grantedAt := releaseNow.Add(-9 * time.Minute)
	expiresAt := releaseNow.Add(time.Minute)
	holder := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   601,
		Tag:         "holder-tag",
		RequestedBy: "alice",
		Segments:    1,
		State:       string(submitWindowHeld),
		ClaimedAt:   claimedAt,
		GrantedAt:   &grantedAt,
		ExpiresAt:   &expiresAt,
	})
	released := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   602,
		Tag:         "released-tag",
		RequestedBy: "bob",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   releaseNow.Add(-5 * time.Minute),
	})
	behind := submitWindowTestInsertRow(t, env, submitWindowRow{
		Repo:        env.svc.repoKey(),
		Target:      "main",
		SessionID:   603,
		Tag:         "behind-tag",
		RequestedBy: "carol",
		Segments:    1,
		State:       string(submitWindowWaiting),
		ClaimedAt:   releaseNow.Add(-4 * time.Minute),
	})

	sess.setCaller(602)
	resp, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if resp.WindowID != released.ID || resp.State != "ended" || resp.EndReason != "released" {
		t.Errorf("Release response = %+v, want window %d ended/released", resp, released.ID)
	}
	releasedAfter := submitWindowTestRowByID(t, env, released.ID)
	if releasedAfter.State != string(submitWindowEnded) || releasedAfter.EndReason == nil || *releasedAfter.EndReason != "released" || releasedAfter.Submitted != 0 || releasedAfter.SegmentID != nil {
		t.Errorf("released row after release = %+v, want ended/released with no submitted segment", releasedAfter)
	}
	submitWindowTestAssertTime(t, "released ended_at", releasedAfter.EndedAt, releaseNow)
	holderAfter := submitWindowTestRowByID(t, env, holder.ID)
	if holderAfter.State != string(submitWindowHeld) {
		t.Errorf("holder state after waiting release = %q, want held", holderAfter.State)
	}
	behindAfter := submitWindowTestRowByID(t, env, behind.ID)
	if behindAfter.State != string(submitWindowWaiting) {
		t.Errorf("behind waiter state = %q, want waiting", behindAfter.State)
	}

	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 || events[0].Type != eventTypeSubmitWindowEnded {
		t.Fatalf("events = %+v, want one submit_window_ended", events)
	}
	eventMetadataAssertActor(t, events[0], 602)
	submitWindowTestAssertEventSession(t, events[0], 602)
	submitWindowTestAssertTimeValue(t, "ended event at", events[0].At, releaseNow)
	payload := submitWindowTestEndedPayload(t, events[0])
	if payload.WindowID != released.ID || payload.Tag != "released-tag" || payload.RequestedBy != "bob" ||
		payload.EndReason != "released" || payload.Segments != 1 || payload.Submitted != 0 || payload.SubmittedSegmentID != nil {
		t.Errorf("ended payload = %+v, want released window with null submitted segment", payload)
	}

	sess.setCaller(603)
	shifted, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "ignored", RequestedBy: "ignored"})
	if err != nil {
		t.Fatalf("behind Claim: %v", err)
	}
	if shifted.WindowID != behind.ID || shifted.State != "waiting" || shifted.Position != 1 {
		t.Errorf("behind Claim = %+v, want waiting window %d at position 1", shifted, behind.ID)
	}
	events = eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 1 {
		t.Errorf("events after position check = %d, want 1", len(events))
	}
}

// TestReleaseWithoutWindow checks releasing with no open window returns not-found and changes nothing.
func TestReleaseWithoutWindow(t *testing.T) {
	ctx := context.Background()

	t.Run("no windows", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, nil)
		sess.setCaller(701)
		_, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
		submitWindowTestAssertProblem(t, err, apperr.NotFound, 404, "submit window not found")
		if count := submitTestCount(t, env.db, "train_submit_windows"); count != 0 {
			t.Errorf("window rows = %d, want 0", count)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})

	t.Run("only ended window", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, nil)
		endedAt := submitTestTime
		ended := submitWindowTestInsertRow(t, env, submitWindowRow{
			Repo:        env.svc.repoKey(),
			Target:      "main",
			SessionID:   701,
			Tag:         "ended-tag",
			RequestedBy: "alice",
			Segments:    1,
			State:       string(submitWindowEnded),
			EndReason:   submitWindowTestStringPtr("released"),
			ClaimedAt:   submitTestTime.Add(-10 * time.Minute),
			EndedAt:     &endedAt,
		})
		sess.setCaller(701)
		_, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
		submitWindowTestAssertProblem(t, err, apperr.NotFound, 404, "submit window not found")
		after := submitWindowTestRowByID(t, env, ended.ID)
		if after.State != string(submitWindowEnded) || after.EndedAt == nil || !after.EndedAt.Equal(endedAt) {
			t.Errorf("ended row after Release = %+v, want unchanged", after)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})

	t.Run("another session holds", func(t *testing.T) {
		env, sess := newSubmitWindowTestEnv(t, nil)
		grantedAt := submitTestTime
		expiresAt := submitTestTime.Add(time.Minute)
		other := submitWindowTestInsertRow(t, env, submitWindowRow{
			Repo:        env.svc.repoKey(),
			Target:      "main",
			SessionID:   702,
			Tag:         "other-tag",
			RequestedBy: "bob",
			Segments:    1,
			State:       string(submitWindowHeld),
			ClaimedAt:   submitTestTime,
			GrantedAt:   &grantedAt,
			ExpiresAt:   &expiresAt,
		})
		sess.setCaller(701)
		_, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
		submitWindowTestAssertProblem(t, err, apperr.NotFound, 404, "submit window not found")
		after := submitWindowTestRowByID(t, env, other.ID)
		if after.State != string(submitWindowHeld) {
			t.Errorf("other session window state = %q, want held", after.State)
		}
		if count := submitTestCount(t, env.db, "train_events"); count != 0 {
			t.Errorf("events = %d, want 0", count)
		}
	})
}

func submitWindowTestStringPtr(value string) *string {
	return &value
}

// TestClaimInheritedByTakeover checks a session taking over another session's claim inherits its window.
func TestClaimInheritedByTakeover(t *testing.T) {
	env, sess := newSubmitWindowTestEnv(t, nil)
	ctx := context.Background()

	sess.setCaller(801)
	first, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "a-tag", RequestedBy: "alice"})
	if err != nil {
		t.Fatalf("A Claim: %v", err)
	}
	if first.State != "held" || first.ExpiresAt == nil || first.NextBase == nil {
		t.Fatalf("A Claim = %+v, want held window", first)
	}

	sess.setCaller(802)
	sess.setCurrent(map[session.SessionID]session.SessionID{801: 802})
	inherited, err := env.svc.Claim(ctx, ClaimRequest{Target: "main", Tag: "b-tag", RequestedBy: "bob", Segments: submitWindowTestIntPtr(2)})
	if err != nil {
		t.Fatalf("B Claim: %v", err)
	}
	if inherited.WindowID != first.WindowID || inherited.State != "held" || inherited.Segments != 1 || inherited.Position != 0 {
		t.Errorf("B inherited Claim = %+v, want window %d held with segments 1", inherited, first.WindowID)
	}
	if inherited.NextBase == nil || *inherited.NextBase != *first.NextBase {
		t.Errorf("inherited next_base = %v, want %v", inherited.NextBase, first.NextBase)
	}
	if inherited.ExpiresAt == nil || !inherited.ExpiresAt.Equal(*first.ExpiresAt) {
		t.Errorf("inherited expires_at = %v, want %v", inherited.ExpiresAt, first.ExpiresAt)
	}
	row := submitWindowTestRowByID(t, env, first.WindowID)
	if row.SessionID != 801 {
		t.Errorf("window session_id = %d, want original 801", row.SessionID)
	}
	if events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main"); len(events) != 1 {
		t.Errorf("events after inherited Claim = %d, want 1", len(events))
	}

	released, err := env.svc.Release(ctx, ReleaseRequest{Target: "main"})
	if err != nil {
		t.Fatalf("B Release: %v", err)
	}
	if released.WindowID != first.WindowID || released.State != "ended" || released.EndReason != "released" {
		t.Errorf("B Release = %+v, want window %d ended/released", released, first.WindowID)
	}
	rowAfter := submitWindowTestRowByID(t, env, first.WindowID)
	if rowAfter.State != string(submitWindowEnded) || rowAfter.SessionID != 801 {
		t.Errorf("row after inherited Release = %+v, want ended with session_id 801", rowAfter)
	}
	events := eventMetadataRows(t, env.db, env.svc.repoKey(), "main")
	if len(events) != 2 || events[1].Type != eventTypeSubmitWindowEnded {
		t.Fatalf("events after inherited Release = %+v, want claim grant then ended", events)
	}
	eventMetadataAssertActor(t, events[1], 802)
	submitWindowTestAssertEventSession(t, events[1], 801)
}
