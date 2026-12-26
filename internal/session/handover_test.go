package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var (
	handoverStart    = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	handoverSeedAt   = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	handoverLastCall = time.Date(2026, 12, 17, 9, 10, 0, 0, time.UTC)
	handoverEarlyAt  = time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	handoverOffline  = time.Date(2026, 12, 17, 9, 40, 0, 0, time.UTC)
	handoverKeys     = []string{"key-a", "key-1", "key-2", "key-3"}
)

func localRFC3339(at time.Time) string {
	return clock.Local(at).Format(time.RFC3339)
}

type stepLog struct {
	mu     sync.Mutex
	events []string
}

func (l *stepLog) add(event string) {
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}

func (l *stepLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type stepCall struct {
	from, to, by Session
	at           time.Time
	retiredInTx  bool
}

// fakeHandoverStep records its calls; with probe it writes a row in the caller's transaction.
type fakeHandoverStep struct {
	name   string
	log    *stepLog
	db     *gorm.DB
	result HandoverResult
	err    error
	probe  bool

	mu             sync.Mutex
	calls          []stepCall
	afters         int
	afterCommitted bool
}

func (f *fakeHandoverStep) HandOver(tx *gorm.DB, from, to, by Session, at time.Time) (HandoverResult, error) {
	var retired int64
	if err := tx.Raw(`SELECT COUNT(*) FROM sessions WHERE id = ? AND retired_at IS NOT NULL`, int64(from.ID)).Scan(&retired).Error; err != nil {
		return HandoverResult{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, stepCall{from: from, to: to, by: by, at: at, retiredInTx: retired == 1})
	f.mu.Unlock()
	f.log.add(f.name + ".HandOver")
	if f.probe {
		if err := tx.Exec(`INSERT INTO handover_probe (step, session_id) VALUES (?, ?)`, f.name, int64(from.ID)).Error; err != nil {
			return HandoverResult{}, err
		}
	}
	if f.err != nil {
		return HandoverResult{}, f.err
	}
	result := f.result
	result.AfterCommit = func() {
		var committed int64
		_ = f.db.Raw(`SELECT COUNT(*) FROM sessions WHERE id = ? AND retired_at IS NOT NULL`, int64(from.ID)).Scan(&committed).Error
		f.mu.Lock()
		f.afters++
		f.afterCommitted = committed == 1
		f.mu.Unlock()
		f.log.add(f.name + ".AfterCommit")
	}
	return result, nil
}

func (f *fakeHandoverStep) snapshot() ([]stepCall, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls), f.afters, f.afterCommitted
}

type handoverFixture struct {
	*serviceFixture
	project external.Project
	caller  SessionID
	from    SessionID
	to      SessionID
	third   SessionID
	log     *stepLog
	first   *fakeHandoverStep
	second  *fakeHandoverStep
}

// newHandoverFixture seeds architect (the caller), engineer-1 (offline since 09:40, last call 09:10 saved and
// 09:30 in memory), engineer-2 (the receiver) and engineer-3, all in acme/app, with two probing steps assembled.
func newHandoverFixture(t *testing.T) *handoverFixture {
	t.Helper()
	probe := dbtest.Migrations(t, map[string]string{
		"0001_handover_probe.sql": "CREATE TABLE handover_probe (step TEXT NOT NULL, session_id INTEGER NOT NULL);",
	})
	f := newClaimFixture(t, handoverStart, probe)
	project := f.ext.addProject("acme/app")
	h := &handoverFixture{serviceFixture: f, project: project, log: &stepLog{}}
	h.caller = insertSession(t, f.db, sessionSeed{name: "architect", key: "key-a", project: project.ID, registeredAt: handoverSeedAt})
	h.from = insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", project: project.ID, directory: "/work/one", registeredAt: handoverSeedAt})
	h.to = insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", project: project.ID, registeredAt: handoverSeedAt})
	h.third = insertSession(t, f.db, sessionSeed{name: "engineer-3", key: "key-3", project: project.ID, registeredAt: handoverSeedAt})
	h.exec(t, `UPDATE sessions SET peers_address = ?, last_call_at = ?, offline_since = ? WHERE id = ?`, "peer-1", handoverLastCall, handoverOffline, int64(h.from))
	f.clock.Reset(handoverEarlyAt)
	f.svc.noteCall("key-1")
	f.clock.Reset(handoverStart)
	f.svc.noteCall("key-a")
	h.first = &fakeHandoverStep{name: "first", log: h.log, db: f.db, probe: true}
	h.second = &fakeHandoverStep{name: "second", log: h.log, db: f.db, probe: true}
	f.svc.SetHandoverSteps(h.first, h.second)
	return h
}

func (h *handoverFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if err := h.db.Exec(query, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func (h *handoverFixture) handOver(key, from, to string) (sessionHandoverResponse, error) {
	ctx, _ := withCall(context.Background(), key)
	return h.svc.handleHandover(ctx, sessionHandoverRequest{From: from, To: to})
}

func (h *handoverFixture) retire(key, name string) (sessionRetireResponse, error) {
	ctx, _ := withCall(context.Background(), key)
	return h.svc.handleRetire(ctx, sessionRetireRequest{Name: name})
}

func (h *handoverFixture) session(t *testing.T, id SessionID) (Session, string) {
	t.Helper()
	rows := make([]sessionRow, 0, 1)
	if err := h.db.Table("sessions").Where("id = ?", int64(id)).Find(&rows).Error; err != nil || len(rows) != 1 {
		t.Fatalf("read session %d = %v, %v", id, rows, err)
	}
	return rows[0].session(), rows[0].Key
}

func (h *handoverFixture) probes(t *testing.T) []string {
	t.Helper()
	var steps []string
	if err := h.db.Raw(`SELECT step FROM handover_probe ORDER BY rowid`).Scan(&steps).Error; err != nil {
		t.Fatalf("read handover_probe: %v", err)
	}
	return steps
}

// assertRetired checks the retired record against its state before, the caller, the receiver and the time.
func (h *handoverFixture) assertRetired(t *testing.T, before Session, by, to SessionID, at time.Time) {
	t.Helper()
	got, key := h.session(t, before.ID)
	if key == "" || key == "key-1" {
		t.Fatalf("key of the retired record = %q, want a placeholder", key)
	}
	if !got.RetiredAt.Equal(at) || got.RetiredBy != by || got.HandedOverTo != to || got.PeersAddress != "" {
		t.Fatalf("retired record = %+v, want retired_at %v, retired_by %d, handed_over_to %d, no peers address", got, at, by, to)
	}
	if got.Name != before.Name || got.Project != before.Project || got.Directory != before.Directory ||
		!got.RegisteredAt.Equal(before.RegisteredAt) || !got.LastCallAt.Equal(before.LastCallAt) || !got.OfflineSince.Equal(before.OfflineSince) {
		t.Fatalf("retired record = %+v, want the other fields of %+v unchanged", got, before)
	}
	assertDisplacedRows(t, h.db, displacedDBRow{Key: "key-1", SessionID: before.ID, At: at})
	if at, _ := h.svc.lastCall("key-1"); !at.IsZero() {
		t.Fatalf("in-memory call of the retired key = %v, want none", at)
	}
}

func (h *handoverFixture) assertStepCalls(t *testing.T, step *fakeHandoverStep, from Session, to SessionID, by SessionID) {
	t.Helper()
	calls, afters, committed := step.snapshot()
	if len(calls) != 1 {
		t.Fatalf("%s calls = %+v, want 1", step.name, calls)
	}
	call := calls[0]
	if call.from.ID != from.ID || call.from.Name != from.Name || !call.from.RetiredAt.IsZero() || !call.from.OfflineSince.Equal(from.OfflineSince) {
		t.Fatalf("%s from = %+v, want the record %+v as it was before retirement", step.name, call.from, from)
	}
	if to == 0 && call.to != (Session{}) {
		t.Fatalf("%s to = %+v, want the zero Session", step.name, call.to)
	}
	if call.to.ID != to || call.by.ID != by || !call.at.Equal(handoverStart) || !call.retiredInTx {
		t.Fatalf("%s call = %+v, want to %d, by %d, at %v, inside the retiring transaction", step.name, call, to, by, handoverStart)
	}
	if afters != 1 || !committed {
		t.Fatalf("%s AfterCommit calls = %d (committed %v), want 1 after the commit", step.name, afters, committed)
	}
}

// TestHandoverSucceeds checks that a hand-over retires the record, runs the steps in order inside the transaction,
// sums their counts, calls AfterCommit after the commit and closes the takeover channel of the retired key.
func TestHandoverSucceeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		callerKey string
		by        func(h *handoverFixture) SessionID
	}{
		{"caller is not the receiver", "key-a", func(h *handoverFixture) SessionID { return h.caller }},
		{"caller is the receiver", "key-2", func(h *handoverFixture) SessionID { return h.to }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			h.first.result = HandoverResult{Owned: 2, Assigned: 1, Waits: 1, WaitsEnded: 1, Pending: 1}
			h.second.result = HandoverResult{Waits: 2, Notifications: 3}
			before, _ := h.session(t, h.from)
			displaced, release := h.svc.Displaced(displacedCallCtx("key-1"))
			defer release()
			by := tc.by(h)

			out, err := h.handOver(tc.callerKey, "engineer-1", "engineer-2")
			if err != nil {
				t.Fatalf("handover: %v", err)
			}
			byName, _ := h.session(t, by)
			want := sessionHandoverResponse{
				From: "engineer-1", To: "engineer-2", By: byName.Name, RetiredAt: out.RetiredAt,
				Owned: 2, Assigned: 1, Waits: 3, WaitsEnded: 1, Pending: 1, Notifications: 3,
			}
			if out != want || !out.RetiredAt.Equal(handoverStart) || out.RetiredAt.Location() != time.Local {
				t.Fatalf("response = %+v, want %+v retired at %v in the local zone", out, want, handoverStart)
			}
			h.assertRetired(t, before, by, h.to, handoverStart)
			h.assertStepCalls(t, h.first, before, h.to, by)
			h.assertStepCalls(t, h.second, before, h.to, by)
			if got, want := h.log.list(), []string{"first.HandOver", "second.HandOver", "first.AfterCommit", "second.AfterCommit"}; !slices.Equal(got, want) {
				t.Fatalf("step events = %v, want %v", got, want)
			}
			if got := h.probes(t); !slices.Equal(got, []string{"first", "second"}) {
				t.Fatalf("probe rows = %v, want both steps", got)
			}
			assertChannelClosed(t, displaced)
		})
	}

	t.Run("receiver marked offline but called since", func(t *testing.T) {
		t.Parallel()
		h := newHandoverFixture(t)
		h.exec(t, `UPDATE sessions SET offline_since = ? WHERE id = ?`, handoverOffline, int64(h.to))
		h.svc.noteCall("key-2")
		if _, err := h.handOver("key-a", "engineer-1", "engineer-2"); err != nil {
			t.Fatalf("handover to a receiver that called after it was marked offline: %v", err)
		}
	})

	t.Run("receiver is the caller marked offline, first call since", func(t *testing.T) {
		t.Parallel()
		h := newHandoverFixture(t)
		h.exec(t, `UPDATE sessions SET offline_since = ? WHERE id = ?`, handoverOffline, int64(h.to))
		before, _ := h.session(t, h.from)
		if _, err := h.handOver("key-2", "engineer-1", "engineer-2"); err != nil {
			t.Fatalf("handover to the calling session marked offline: %v", err)
		}
		h.assertRetired(t, before, h.to, h.to, handoverStart)
	})
}

// TestRetireSucceeds checks that retiring without a hand-over leaves handed_over_to empty, passes the zero Session
// as the receiver and reports the summed ended and unread counts.
func TestRetireSucceeds(t *testing.T) {
	t.Parallel()
	h := newHandoverFixture(t)
	h.first.result = HandoverResult{Ended: 2}
	h.second.result = HandoverResult{Unread: 4}
	before, _ := h.session(t, h.from)
	displaced, release := h.svc.Displaced(displacedCallCtx("key-1"))
	defer release()

	out, err := h.retire("key-a", "engineer-1")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	want := sessionRetireResponse{Name: "engineer-1", By: "architect", RetiredAt: out.RetiredAt, Ended: 2, Unread: 4}
	if out != want || !out.RetiredAt.Equal(handoverStart) || out.RetiredAt.Location() != time.Local {
		t.Fatalf("response = %+v, want %+v retired at %v in the local zone", out, want, handoverStart)
	}
	h.assertRetired(t, before, h.caller, 0, handoverStart)
	h.assertStepCalls(t, h.first, before, 0, h.caller)
	h.assertStepCalls(t, h.second, before, 0, h.caller)
	assertChannelClosed(t, displaced)
}

// assertSelfRetired checks a record retired by its own session against its state before and the key it had.
func (h *handoverFixture) assertSelfRetired(t *testing.T, before Session, key string) {
	t.Helper()
	got, gotKey := h.session(t, before.ID)
	if gotKey != retiredPlaceholderKey(before.ID) {
		t.Fatalf("key of the retired record = %q, want %q", gotKey, retiredPlaceholderKey(before.ID))
	}
	if !got.RetiredAt.Equal(handoverStart) || got.RetiredBy != before.ID || got.HandedOverTo != 0 || got.PeersAddress != "" {
		t.Fatalf("retired record = %+v, want retired at %v by %d without a hand-over and no peers address", got, handoverStart, before.ID)
	}
	if got.Name != before.Name || got.Project != before.Project || got.Directory != before.Directory ||
		!got.RegisteredAt.Equal(before.RegisteredAt) || !got.LastCallAt.Equal(before.LastCallAt) || !got.OfflineSince.Equal(before.OfflineSince) {
		t.Fatalf("retired record = %+v, want the other fields of %+v unchanged", got, before)
	}
	assertDisplacedRows(t, h.db, displacedDBRow{Key: key, SessionID: before.ID, At: handoverStart})
	if at, _ := h.svc.lastCall(key); !at.IsZero() {
		t.Fatalf("in-memory call of the retired key = %v, want none", at)
	}
}

// TestSelfRetireSucceeds checks that a session may retire itself without a hand-over, whether or not it is marked
// offline, that the record is retired by itself, and that its later calls get the retired error.
func TestSelfRetireSucceeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		id    func(h *handoverFixture) SessionID
		extra func(h *handoverFixture)
	}{
		{
			name: "online session",
			key:  "key-a",
			id:   func(h *handoverFixture) SessionID { return h.caller },
		},
		{
			name:  "marked offline that called since",
			key:   "key-1",
			id:    func(h *handoverFixture) SessionID { return h.from },
			extra: func(h *handoverFixture) { h.svc.noteCall("key-1") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			if tc.extra != nil {
				tc.extra(h)
			}
			h.first.result = HandoverResult{Ended: 2}
			h.second.result = HandoverResult{Unread: 4}
			before, _ := h.session(t, tc.id(h))
			displaced, release := h.svc.Displaced(displacedCallCtx(tc.key))
			defer release()

			out, err := h.retire(tc.key, before.Name)
			if err != nil {
				t.Fatalf("self retire: %v", err)
			}
			want := sessionRetireResponse{Name: before.Name, By: before.Name, RetiredAt: out.RetiredAt, Ended: 2, Unread: 4}
			if out != want || !out.RetiredAt.Equal(handoverStart) || out.RetiredAt.Location() != time.Local {
				t.Fatalf("response = %+v, want %+v retired at %v in the local zone", out, want, handoverStart)
			}
			h.assertSelfRetired(t, before, tc.key)
			h.assertStepCalls(t, h.first, before, 0, before.ID)
			h.assertStepCalls(t, h.second, before, 0, before.ID)
			assertChannelClosed(t, displaced)

			_, err = h.retire(tc.key, before.Name)
			requireAppError(t, err, apperr.TakenOver, `"`+before.Name+`"`, "retired at "+localRFC3339(handoverStart), "without a hand-over", "Stop and tell the user")
		})
	}
}

// TestSelfRetireRefusedWithUnfinishedWork checks that a session retiring itself is still refused with invalid-state
// naming the unfinished work a step reports, and that nothing changes.
func TestSelfRetireRefusedWithUnfinishedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		work  string
		parts []string
	}{
		{
			name:  "unfinished owned item",
			work:  "owner of 1 unfinished items, assignee of 0 unfinished dispatched units, 0 open waits it recorded or is asked in",
			parts: []string{"still has unfinished work", "owner of 1 unfinished items", "0 open waits", "hand it over"},
		},
		{
			name:  "open wait",
			work:  "owner of 0 unfinished items, assignee of 0 unfinished dispatched units, 1 open waits it recorded or is asked in",
			parts: []string{"still has unfinished work", "1 open waits", "hand it over"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			stepErr := apperr.New(apperr.InvalidState,
				"session architect still has unfinished work: %s; hand it over to another session instead of retiring it", tc.work)
			h.first.err = stepErr
			beforeDump := dbtest.Dump(t, h.db)
			beforeCalls := snapshotCalls(h.svc, handoverKeys...)
			displaced, release := h.svc.Displaced(displacedCallCtx("key-a"))
			defer release()

			_, err := h.retire("key-a", "architect")
			if err != stepErr { //nolint:errorlint // the step's error must come back as the same value.
				t.Fatalf("error = %v, want the step's error %v unchanged", err, stepErr)
			}
			requireAppError(t, err, apperr.InvalidState, append(slices.Clone(tc.parts), "architect")...)
			if after := dbtest.Dump(t, h.db); after != beforeDump {
				t.Fatalf("database changed after a step refused unfinished work\nbefore:\n%s\nafter:\n%s", beforeDump, after)
			}
			assertCallSnapshot(t, h.svc, beforeCalls)
			assertChannelOpen(t, displaced)
			if row, _ := h.session(t, h.caller); !row.RetiredAt.IsZero() {
				t.Fatalf("architect retired at %v after a refused self retirement", row.RetiredAt)
			}
			if got, want := h.log.list(), []string{"first.HandOver"}; !slices.Equal(got, want) {
				t.Fatalf("step events = %v, want %v", got, want)
			}
		})
	}
}

// TestHandoverStepErrorRollsBack checks that an error from a step undoes the retirement and the earlier steps'
// writes, leaves memory unchanged, skips every AfterCommit and is returned unchanged.
func TestHandoverStepErrorRollsBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		call func(h *handoverFixture) error
	}{
		{"hand-over, second step fails", errors.New("second step failed"), func(h *handoverFixture) error {
			_, err := h.handOver("key-a", "engineer-1", "engineer-2")
			return err
		}},
		{"retire only, step finds unfinished work", apperr.New(apperr.InvalidState, "engineer-1 still owns 1 unfinished unit"), func(h *handoverFixture) error {
			_, err := h.retire("key-a", "engineer-1")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			h.second.err = tc.err
			beforeDump := dbtest.Dump(t, h.db)
			beforeCalls := snapshotCalls(h.svc, handoverKeys...)
			displaced, release := h.svc.Displaced(displacedCallCtx("key-1"))
			defer release()

			err := tc.call(h)
			if err != tc.err { //nolint:errorlint // the step's error must come back as the same value.
				t.Fatalf("error = %v, want the step's error %v unchanged", err, tc.err)
			}
			if after := dbtest.Dump(t, h.db); after != beforeDump {
				t.Fatalf("database changed after a step failed\nbefore:\n%s\nafter:\n%s", beforeDump, after)
			}
			assertCallSnapshot(t, h.svc, beforeCalls)
			assertChannelOpen(t, displaced)
			if got, want := h.log.list(), []string{"first.HandOver", "second.HandOver"}; !slices.Equal(got, want) {
				t.Fatalf("step events = %v, want %v without AfterCommit", got, want)
			}
		})
	}
}

// TestHandoverRejections checks each refusal of session.handover and session.retire: its code and detail, and
// that the database, the in-memory calls, the takeover channel and the steps stay untouched.
func TestHandoverRejections(t *testing.T) {
	t.Parallel()
	handover := func(key, from, to string) func(h *handoverFixture) error {
		return func(h *handoverFixture) error {
			_, err := h.handOver(key, from, to)
			return err
		}
	}
	retire := func(key, name string) func(h *handoverFixture) error {
		return func(h *handoverFixture) error {
			_, err := h.retire(key, name)
			return err
		}
	}
	retiredAt := time.Date(2026, 12, 17, 9, 50, 0, 0, time.UTC)
	notOffline := func(t *testing.T, h *handoverFixture) {
		h.exec(t, `UPDATE sessions SET offline_since = NULL WHERE id = ?`, int64(h.from))
	}
	names := "architect, engineer-1, engineer-2, engineer-3"
	cases := []struct {
		name   string
		setup  func(t *testing.T, h *handoverFixture)
		call   func(h *handoverFixture) error
		code   apperr.Code
		parts  []string
		absent []string
	}{
		{name: "empty from", call: handover("key-a", "", "engineer-2"), code: apperr.InvalidArgument, parts: []string{"from cannot be empty"}},
		{name: "empty to", call: handover("key-a", "engineer-1", ""), code: apperr.InvalidArgument, parts: []string{"to cannot be empty"}},
		{name: "empty name", call: retire("key-a", ""), code: apperr.InvalidArgument, parts: []string{"name cannot be empty"}},
		{name: "from equals to", call: handover("key-a", "engineer-1", "engineer-1"), code: apperr.InvalidArgument, parts: []string{"from and to", `"engineer-1"`}},
		{name: "unknown from", call: handover("key-a", "engineer-9", "engineer-2"), code: apperr.UnknownSession, parts: []string{names}},
		{name: "unknown to", call: handover("key-a", "engineer-1", "engineer-9"), code: apperr.UnknownSession, parts: []string{names}},
		{name: "unknown name", call: retire("key-a", "Engineer-1"), code: apperr.UnknownSession, parts: []string{names}},
		{
			name: "already handed over",
			setup: func(t *testing.T, h *handoverFixture) {
				retireSessionRow(t, h.db, retireSeed{id: h.from, by: h.caller, to: h.third, at: retiredAt, placeholder: "retired:x"})
				h.exec(t, `UPDATE sessions SET name = ? WHERE id = ?`, "engineer-7", int64(h.third))
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{`"engineer-1"`, "already retired at " + localRFC3339(retiredAt), `handed over to the session now named "engineer-7"`},
		},
		{
			name: "already retired without a hand-over",
			setup: func(t *testing.T, h *handoverFixture) {
				retireSessionRow(t, h.db, retireSeed{id: h.from, by: h.caller, at: retiredAt, placeholder: "retired:x"})
			},
			call:   retire("key-a", "engineer-1"),
			code:   apperr.InvalidState,
			parts:  []string{"already retired at " + localRFC3339(retiredAt), "without a hand-over"},
			absent: []string{"handed over to"},
		},
		{
			name: "not offline, saved last call", setup: notOffline, call: handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{`"engineer-1" is not marked offline`, "last successful call was at " + localRFC3339(handoverEarlyAt), "cannot be skipped"},
		},
		{
			name: "not offline, recent in-memory call",
			setup: func(t *testing.T, h *handoverFixture) {
				notOffline(t, h)
				h.svc.noteCall("key-1")
			},
			call:  retire("key-a", "engineer-1"),
			code:  apperr.InvalidState,
			parts: []string{"not marked offline", "last successful call was at " + localRFC3339(handoverStart), "cannot be skipped"},
		},
		{
			name: "not offline, no call known",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET offline_since = NULL, last_call_at = NULL WHERE id = ?`, int64(h.from))
				h.svc.forgetCall("key-1")
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{"not marked offline", "no successful call of it is recorded", "cannot be skipped"},
		},
		{
			name:  "in-memory call after offline",
			setup: func(t *testing.T, h *handoverFixture) { h.svc.noteCall("key-1") },
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{"marked offline at " + localRFC3339(handoverOffline), "successful call at " + localRFC3339(handoverStart), "cannot be skipped"},
		},
		{
			name: "saved last call after offline",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET last_call_at = ? WHERE id = ?`, handoverOffline.Add(5*time.Minute), int64(h.from))
			},
			call:  retire("key-a", "engineer-1"),
			code:  apperr.InvalidState,
			parts: []string{"marked offline at " + localRFC3339(handoverOffline), "successful call at " + localRFC3339(handoverOffline.Add(5*time.Minute))},
		},
		{
			name: "hand-over from is the calling session",
			call: handover("key-1", "engineer-1", "engineer-2"), code: apperr.InvalidState,
			parts: []string{`"engineer-1" is the calling session itself and it is running`, "cannot be skipped"},
		},
		{
			name:  "retire another online session",
			call:  retire("key-a", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{`"engineer-2" is not marked offline`, "no successful call of it is recorded", "cannot be skipped"},
		},
		{
			name: "receiver retired",
			setup: func(t *testing.T, h *handoverFixture) {
				retireSessionRow(t, h.db, retireSeed{id: h.to, by: h.caller, at: retiredAt, placeholder: "retired:to"})
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{`receiving session "engineer-2" was retired at ` + localRFC3339(retiredAt), "running session"},
		},
		{
			name: "receiver offline",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET offline_since = ? WHERE id = ?`, handoverOffline, int64(h.to))
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.InvalidState,
			parts: []string{`receiving session "engineer-2" is marked offline since ` + localRFC3339(handoverOffline)},
		},
		{
			name: "receiver in another project",
			setup: func(t *testing.T, h *handoverFixture) {
				other := h.ext.addProject("acme/other")
				h.exec(t, `UPDATE sessions SET project_id = ? WHERE id = ?`, int64(other.ID), int64(h.to))
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.ProjectMismatch,
			parts: []string{`"engineer-1" has default project "acme/app"`, `"engineer-2" has default project "acme/other"`},
		},
		{
			name: "receiver without a project",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET project_id = NULL WHERE id = ?`, int64(h.to))
			},
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.ProjectMismatch,
			parts: []string{`"engineer-2" has default project none`},
		},
		{name: "caller without a key", call: handover("", "engineer-1", "engineer-2"), code: apperr.NoSessionKey},
		{name: "caller not registered", call: retire("key-new", "engineer-1"), code: apperr.NotRegistered},
		{
			name: "caller taken over",
			setup: func(t *testing.T, h *handoverFixture) {
				insertDisplacedKey(t, h.db, "key-old", h.caller, handoverSeedAt)
			},
			call: handover("key-old", "engineer-1", "engineer-2"),
			code: apperr.TakenOver,
		},
		{
			name:  "steps not assembled",
			setup: func(t *testing.T, h *handoverFixture) { h.svc.SetHandoverSteps() },
			call:  handover("key-a", "engineer-1", "engineer-2"),
			code:  apperr.Internal,
			parts: []string{"not assembled", "nothing was changed"},
		},
		{
			name:  "steps not assembled, retire only",
			setup: func(t *testing.T, h *handoverFixture) { h.svc.SetHandoverSteps() },
			call:  retire("key-a", "engineer-1"),
			code:  apperr.Internal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			if tc.setup != nil {
				tc.setup(t, h)
			}
			beforeDump := dbtest.Dump(t, h.db)
			beforeCalls := snapshotCalls(h.svc, append(slices.Clone(handoverKeys), "key-old", "key-new")...)
			displaced, release := h.svc.Displaced(displacedCallCtx("key-1"))
			defer release()

			err := tc.call(h)
			assertRejected(t, h.serviceFixture, beforeDump, beforeCalls, err, tc.code, tc.parts, tc.absent)
			assertChannelOpen(t, displaced)
			if events := h.log.list(); len(events) != 0 {
				t.Fatalf("step events = %v, want none", events)
			}
		})
	}
}

// TestHandoverCheckOrder checks that when several refusals apply, the earliest check in the documented order wins.
func TestHandoverCheckOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, h *handoverFixture)
		key   string
		from  string
		to    string
		code  apperr.Code
		parts []string
	}{
		{name: "caller before arguments", key: "key-new", from: "", to: "engineer-2", code: apperr.NotRegistered},
		{name: "arguments before names", key: "key-a", from: "engineer-9", to: "", code: apperr.InvalidArgument},
		{
			name: "names before retirement",
			setup: func(t *testing.T, h *handoverFixture) {
				retireSessionRow(t, h.db, retireSeed{id: h.from, by: h.caller, at: handoverOffline, placeholder: "retired:x"})
			},
			key: "key-a", from: "engineer-1", to: "engineer-9", code: apperr.UnknownSession,
		},
		{
			name: "retirement before offline",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET offline_since = NULL WHERE id = ?`, int64(h.from))
				retireSessionRow(t, h.db, retireSeed{id: h.from, by: h.caller, at: handoverOffline, placeholder: "retired:x"})
			},
			key: "key-a", from: "engineer-1", to: "engineer-2", code: apperr.InvalidState, parts: []string{"already retired"},
		},
		{
			name: "offline before receiver",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET offline_since = NULL WHERE id = ?`, int64(h.from))
				h.exec(t, `UPDATE sessions SET offline_since = ? WHERE id = ?`, handoverOffline, int64(h.to))
			},
			key: "key-a", from: "engineer-1", to: "engineer-2", code: apperr.InvalidState, parts: []string{"not marked offline"},
		},
		{
			name: "receiver before project",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET offline_since = ?, project_id = NULL WHERE id = ?`, handoverOffline, int64(h.to))
			},
			key: "key-a", from: "engineer-1", to: "engineer-2", code: apperr.InvalidState, parts: []string{"receiving session"},
		},
		{
			name: "project before steps",
			setup: func(t *testing.T, h *handoverFixture) {
				h.exec(t, `UPDATE sessions SET project_id = NULL WHERE id = ?`, int64(h.to))
				h.svc.SetHandoverSteps()
			},
			key: "key-a", from: "engineer-1", to: "engineer-2", code: apperr.ProjectMismatch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			if tc.setup != nil {
				tc.setup(t, h)
			}
			_, err := h.handOver(tc.key, tc.from, tc.to)
			requireAppError(t, err, tc.code, tc.parts...)
		})
	}
}

// TestHandoverAfterSuccess checks that after a hand-over the retired key gets taken-over, the record can be neither
// handed over nor retired again, and the caller goes on calling.
func TestHandoverAfterSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		do        func(h *handoverFixture) error
		successor string
	}{
		{"after a hand-over", func(h *handoverFixture) error {
			_, err := h.handOver("key-a", "engineer-1", "engineer-2")
			return err
		}, `handed over to the session now named "engineer-2"`},
		{"after a retirement", func(h *handoverFixture) error {
			_, err := h.retire("key-a", "engineer-1")
			return err
		}, "without a hand-over"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			if err := tc.do(h); err != nil {
				t.Fatalf("first call: %v", err)
			}
			_, retiredKey := h.session(t, h.from)
			for _, key := range []string{"key-1", retiredKey} {
				ctx, _ := withCall(context.Background(), key)
				_, err := h.svc.Require(ctx, h.db)
				requireAppError(t, err, apperr.TakenOver, `"engineer-1"`, tc.successor)
			}
			_, err := h.handOver("key-3", "engineer-1", "engineer-2")
			requireAppError(t, err, apperr.InvalidState, "already retired")
			_, err = h.retire("key-a", "engineer-1")
			requireAppError(t, err, apperr.InvalidState, "already retired")
			ctx, _ := withCall(context.Background(), "key-a")
			if caller, err := h.svc.Require(ctx, h.db); err != nil || caller.Session.ID != h.caller {
				t.Fatalf("caller Require = %+v, %v; want architect", caller, err)
			}
		})
	}
}

// TestHandoverConcurrent checks that two callers handing over or retiring the same record at once leave exactly one
// success, the other getting invalid-state, and that the steps run once.
func TestHandoverConcurrent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		calls [2]func(h *handoverFixture) error
	}{
		{"two hand-overs", [2]func(h *handoverFixture) error{
			func(h *handoverFixture) error { _, err := h.handOver("key-a", "engineer-1", "engineer-2"); return err },
			func(h *handoverFixture) error { _, err := h.handOver("key-3", "engineer-1", "engineer-2"); return err },
		}},
		{"hand-over and retirement", [2]func(h *handoverFixture) error{
			func(h *handoverFixture) error { _, err := h.handOver("key-a", "engineer-1", "engineer-2"); return err },
			func(h *handoverFixture) error { _, err := h.retire("key-3", "engineer-1"); return err },
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandoverFixture(t)
			start := make(chan struct{})
			errs := make([]error, 2)
			var wg sync.WaitGroup
			for i, call := range tc.calls {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					errs[i] = call(h)
				}()
			}
			close(start)
			wg.Wait()

			succeeded := 0
			for _, err := range errs {
				if err == nil {
					succeeded++
					continue
				}
				requireAppError(t, err, apperr.InvalidState, "already retired")
			}
			if succeeded != 1 {
				t.Fatalf("errors = %v, want exactly one success", errs)
			}
			if calls, afters, _ := h.first.snapshot(); len(calls) != 1 || afters != 1 {
				t.Fatalf("first step calls = %d, AfterCommit = %d; want 1 and 1", len(calls), afters)
			}
		})
	}
}

// TestHandoverToolsThroughMCP checks both tools end to end through MCP: their responses, the tool call log with each
// tool's name, the caller's successful call, and the HTTP routes.
func TestHandoverToolsThroughMCP(t *testing.T) {
	t.Parallel()
	runAssembly(t, func(env *assemblyEnv) {
		env.seedSession("architect", "key-a", "acme/app")
		one := env.seedSession("engineer-1", "key-1", "acme/app")
		env.seedSession("engineer-2", "key-2", "acme/app")
		three := env.seedSession("engineer-3", "key-3", "acme/app")
		env.noErr(env.db.Exec(`UPDATE sessions SET offline_since = ? WHERE id IN (?, ?)`, handoverEarlyAt, int64(one), int64(three)).Error, "mark offline")
		step := &fakeHandoverStep{
			name: "step", log: &stepLog{}, db: env.db,
			result: HandoverResult{Owned: 1, Assigned: 2, Waits: 3, WaitsEnded: 4, Pending: 5, Notifications: 6, Ended: 7, Unread: 8},
		}
		env.svc.SetHandoverSteps(step)
		retiredAt := localRFC3339(env.clock.Now())

		text, isError := env.callTool("session.handover", bodyArgs(map[string]any{"from": "engineer-1", "to": "engineer-2"}), "key-a")
		env.check(!isError, "session.handover isError: %s", text)
		var handed map[string]any
		env.noErr(json.Unmarshal([]byte(text), &handed), "decode session.handover output")
		wantHanded := map[string]any{
			"from": "engineer-1", "to": "engineer-2", "by": "architect", "retired_at": retiredAt,
			"owned": 1.0, "assigned": 2.0, "waits": 3.0, "waits_ended": 4.0, "pending": 5.0, "notifications": 6.0,
		}
		env.check(len(handed) == len(wantHanded), "session.handover output = %v, want %v", handed, wantHanded)
		for key, value := range wantHanded {
			env.check(handed[key] == value, "session.handover %s = %v, want %v", key, handed[key], value)
		}
		env.checkToolLog(env.lastToolCall(), "architect", "acme/app", "session.handover", "200", "", false)
		_, online := env.svc.lastCall("key-a")
		env.check(online, "the caller's successful call was not noted")

		text, isError = env.callTool("session.retire", bodyArgs(map[string]any{"name": "engineer-3"}), "key-2")
		env.check(!isError, "session.retire isError: %s", text)
		var retired map[string]any
		env.noErr(json.Unmarshal([]byte(text), &retired), "decode session.retire output")
		wantRetired := map[string]any{"name": "engineer-3", "by": "engineer-2", "retired_at": retiredAt, "ended": 7.0, "unread": 8.0}
		env.check(len(retired) == len(wantRetired), "session.retire output = %v, want %v", retired, wantRetired)
		for key, value := range wantRetired {
			env.check(retired[key] == value, "session.retire %s = %v, want %v", key, retired[key], value)
		}
		env.checkToolLog(env.lastToolCall(), "engineer-2", "acme/app", "session.retire", "200", "", false)

		text, isError = env.callTool("session.retire", bodyArgs(map[string]any{"name": "engineer-1"}), "key-a")
		env.requireProblem(text, isError, "urn:devflow:invalid-state", 409)
		env.checkToolLog(env.lastToolCall(), "architect", "acme/app", "session.retire", "409", "invalid-state", false)

		text, isError = env.callTool("session.retire", bodyArgs(map[string]any{"name": "engineer-2"}), "key-2")
		env.check(!isError, "self session.retire isError: %s", text)
		var selfRetired map[string]any
		env.noErr(json.Unmarshal([]byte(text), &selfRetired), "decode self session.retire output")
		wantSelf := map[string]any{"name": "engineer-2", "by": "engineer-2", "retired_at": retiredAt, "ended": 7.0, "unread": 8.0}
		env.check(len(selfRetired) == len(wantSelf), "self session.retire output = %v, want %v", selfRetired, wantSelf)
		for key, value := range wantSelf {
			env.check(selfRetired[key] == value, "self session.retire %s = %v, want %v", key, selfRetired[key], value)
		}
		env.checkToolLog(env.lastToolCall(), "engineer-2", "acme/app", "session.retire", "200", "", false)

		text, isError = env.callTool("session.retire", bodyArgs(map[string]any{"name": "engineer-2"}), "key-2")
		doc := env.requireProblem(text, isError, "urn:devflow:taken-over", 410)
		env.checkContains(doc.Detail, `"engineer-2"`, "retired at "+retiredAt, "without a hand-over")

		for _, route := range []struct{ path, body string }{
			{"/api/v1/session/handover", `{"from":"engineer-1","to":"engineer-2"}`},
			{"/api/v1/session/retire", `{"name":"engineer-1"}`},
		} {
			w, err := env.post(route.path, route.body, "key-a")
			env.noErr(err, "post "+route.path)
			env.check(w.Code == 409, "POST %s status = %d, want 409 (body %s)", route.path, w.Code, w.Body.String())
		}
	})
}
