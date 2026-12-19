package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

// TestReplaySessionsLazyTelemetryAndRefresh checks that sessions after the
// page boundary do not trigger telemetry reads and that new telemetry is
// visible on the next request.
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
