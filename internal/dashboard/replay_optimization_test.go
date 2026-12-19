package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

// TestReplaySessionsShareResponseRawSinceCutoff checks that every session in
// one replay response uses the response raw_since cutoff even when RawSince
// advances between sessions.
func TestReplaySessionsShareResponseRawSinceCutoff(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
	for i, name := range []string{"alice", "bob"} {
		id := session.SessionID(i + 1)
		f.addSession(id, name)
		f.addEvent(1, ledger.EventRecord{
			ID: ledger.EventID(i + 1), Item: 1,
			At: replayTestNow.Add(-time.Duration(100-i) * time.Second),
			By: id, Event: ledger.EventStarted,
		})
	}
	rawSince := replayTestNow.Add(-12 * time.Hour)
	eventAt := rawSince.Add(time.Millisecond)
	f.tel.rawSince = rawSince
	f.tel.rawSinceAfterBuckets = rawSince.Add(2 * time.Millisecond)
	f.tel.bucketsFor = func(_ session.SessionID, cutoff time.Time) []telemetry.Bucket {
		if eventAt.Before(cutoff) || !eventAt.Before(replayTestNow) {
			return nil
		}
		return []telemetry.Bucket{{Start: rawSince, Requests: 1}}
	}

	resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(resp.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want alice and bob", resp.Sessions)
	}
	for _, view := range resp.Sessions {
		if len(view.Buckets) != 1 || view.Buckets[0].Requests != 1 {
			t.Errorf("session %s buckets = %+v, want event at raw_since+1ms", view.Session, view.Buckets)
		}
	}
	for i, call := range f.tel.bucketsCalls {
		if call.rawSince.After(resp.RawSince) {
			t.Errorf("Buckets call %d cutoff = %v, after response raw_since %v", i, call.rawSince, resp.RawSince)
		}
	}
}

// TestReplaySessionsLazyTelemetryAndRefresh checks that bob is read as the
// boundary probe, carol and dave after the boundary are not read, and new
// telemetry is visible on the next request.
func TestReplaySessionsLazyTelemetryAndRefresh(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
	names := []string{"alice", "bob", "carol", "dave"}
	for i, name := range names {
		id := session.SessionID(i + 1)
		f.addSession(id, name)
		f.addEvent(1, ledger.EventRecord{
			ID: ledger.EventID(i + 1), Item: 1,
			At: replayTestNow.Add(-time.Duration(100-i) * time.Second),
			By: id, Event: ledger.EventStarted,
		})
	}
	f.tel.rawSince = replayTestNow.Add(-24 * time.Hour)
	makeBuckets := func(n int) []telemetry.Bucket {
		out := make([]telemetry.Bucket, n)
		for i := range out {
			out[i] = telemetry.Bucket{
				Start:         replayTestNow.Add(-time.Duration(n-i) * time.Minute),
				ActiveSeconds: 1.25, Requests: 1, Errors: 1, ToolCalls: 2, ToolFailures: 1,
				Compactions: 1, Subagents: 1,
				Tokens: telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
			}
		}
		return out
	}
	large := makeBuckets(4000)
	f.tel.buckets = map[session.SessionID][]telemetry.Bucket{
		1: append([]telemetry.Bucket(nil), large...),
		2: append([]telemetry.Bucket(nil), large...),
	}

	resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(resp.Sessions) != 1 || resp.Sessions[0].Session != "alice" {
		t.Fatalf("first page sessions = %+v, want only alice", resp.Sessions)
	}
	if resp.SessionsNext == nil || *resp.SessionsNext != "bob" {
		got := "<nil>"
		if resp.SessionsNext != nil {
			got = *resp.SessionsNext
		}
		t.Fatalf("sessions_next = %q, want bob", got)
	}
	if len(f.tel.bucketsCalls) != 2 {
		t.Fatalf("Buckets calls = %d, want alice and the boundary probe bob only: %+v", len(f.tel.bucketsCalls), f.tel.bucketsCalls)
	}
	for i, want := range []session.SessionID{1, 2} {
		call := f.tel.bucketsCalls[i]
		if len(call.sessions) != 1 || call.sessions[0] != want {
			t.Errorf("Buckets call %d sessions = %v, want [%d]", i, call.sessions, want)
		}
		if !call.from.Equal(f.tel.rawSince) || !call.to.Equal(replayTestNow) || call.width != time.Minute {
			t.Errorf("Buckets call %d args = %+v, want raw_since..now minute", i, call)
		}
	}
	for _, id := range []session.SessionID{3, 4} {
		for _, call := range f.tel.bucketsCalls {
			for _, got := range call.sessions {
				if got == id {
					t.Errorf("Buckets called for session %d beyond the page boundary", id)
				}
			}
		}
	}

	f.tel.buckets[3] = []telemetry.Bucket{{
		Start:         replayTestNow.Add(-10 * time.Minute),
		ActiveSeconds: 2.5, Requests: 7, ToolCalls: 3, Tokens: telemetry.Tokens{Input: 5},
	}}
	rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "carol"))
	if rec.Code != http.StatusOK {
		t.Fatalf("continuation status = %d: %s", rec.Code, rec.Body.String())
	}
	var second replaySessionsPage
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode continuation: %v", err)
	}
	if len(second.Sessions) != 2 || second.Sessions[0].Session != "carol" || second.Sessions[1].Session != "dave" {
		t.Fatalf("continuation sessions = %+v, want carol and dave", second.Sessions)
	}
	if len(second.Sessions[0].Buckets) != 1 || second.Sessions[0].Buckets[0].Requests != 7 {
		t.Fatalf("carol buckets = %+v, want new request count 7 visible", second.Sessions[0].Buckets)
	}
	if second.SessionsNext != nil {
		t.Errorf("continuation sessions_next = %v, want nil", second.SessionsNext)
	}
}

type replayCombinedFakeLedger struct {
	*replayFakeLedger
	combinedCalls int
}

func (f *replayCombinedFakeLedger) StatusAndEventsBetween(
	tx *gorm.DB,
	project external.ProjectID,
	from, to time.Time,
	limit int,
) ([]ledger.ItemState, []ledger.EventRecord, *ledger.Cursor, error) {
	f.combinedCalls++
	records, next, err := f.EventsBetween(tx, project, from, to, nil, limit)
	if err != nil {
		return nil, nil, nil, err
	}
	states, err := f.StatusAt(tx, project, from)
	if err != nil {
		return nil, nil, nil, err
	}
	return states, records, next, nil
}

// TestReplayUsesCombinedLedgerRead checks that replay uses the combined
// status-and-events read when the ledger service supports it.
func TestReplayUsesCombinedLedgerRead(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	f.addSession(1, "alice")
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
	f.addEvent(1, ledger.EventRecord{
		ID: 1, Item: 1, At: replayTestNow.Add(-time.Hour), By: 1, Event: ledger.EventStarted,
	})
	f.led.states = []ledger.ItemState{{
		Item: 1, Status: ledger.EventStarted, Since: replayTestNow.Add(-time.Hour),
	}}
	combined := &replayCombinedFakeLedger{replayFakeLedger: f.led}
	f.reader.ledger = combined

	resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if combined.combinedCalls != 1 {
		t.Fatalf("combined ledger calls = %d, want 1", combined.combinedCalls)
	}
	if len(resp.Events) != 1 || resp.Events[0].ID != 1 || len(resp.Initial) != 1 || resp.Initial[0].Item.ID != 1 {
		t.Fatalf("response events=%+v initial=%+v", resp.Events, resp.Initial)
	}
}
