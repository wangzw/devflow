package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/telemetry"
)

// TestReplayJSONMatchesStdlib checks that replay JSON encoders match
// encoding/json for sessions, responses and pages and that writeReplayJSON
// sets the expected headers.
func TestReplayJSONMatchesStdlib(t *testing.T) {
	zone := time.FixedZone("plus8", 8*60*60)
	now := time.Date(2026, 12, 17, 9, 30, 15, 123456789, zone)
	from := now.Add(-24 * time.Hour)
	to := now.Add(time.Hour)
	session := replaySession{
		Session: "alice <admin> & \"ops\"",
		Buckets: wireSlice[replayBucket]{
			{
				Start:         from,
				ActiveSeconds: 0,
				Requests:      2,
				Errors:        1,
				ToolCalls:     3,
				ToolFailures:  4,
				Compactions:   5,
				Subagents:     6,
				Tokens:        replayTokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4, Sum: 10},
			},
			{
				Start:         from.Add(time.Minute),
				ActiveSeconds: 1e-7,
				Tokens:        replayTokens{Input: -1, Sum: -1},
			},
			{
				Start:         from.Add(2 * time.Minute),
				ActiveSeconds: 1e21,
				Tokens:        replayTokens{CacheRead: 9, Sum: 9},
			},
			{
				Start:         from.Add(3 * time.Minute),
				ActiveSeconds: -12.25,
				Tokens:        replayTokens{CacheCreation: 7, Sum: 7},
			},
		},
		Days: wireSlice[replayDay]{
			{
				Day:           telemetry.Day("2026-12-16"),
				ActiveSeconds: 2.5,
				Requests:      7,
				Errors:        1,
				ToolCalls:     2,
				ToolFailures:  3,
				Compactions:   4,
				Subagents:     5,
				Tokens:        replayTokens{Input: 11, Output: 12, CacheRead: 13, CacheCreation: 14, Sum: 50},
			},
		},
	}
	raw, err := encodeReplaySession(session)
	if err != nil {
		t.Fatalf("encode session: %v", err)
	}
	wantSession, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	if !bytes.Equal(raw, wantSession) {
		t.Errorf("session JSON mismatch:\n got %s\nwant %s", raw, wantSession)
	}
	session.raw = raw
	encodedSession := session
	uncached := replaySession{Session: "bob", Buckets: make(wireSlice[replayBucket], 0), Days: make(wireSlice[replayDay], 0)}

	sessionsNext := "bob"
	bucketSeconds := 60
	response := replayResponse{
		Now:           now,
		From:          from,
		To:            to,
		Projects:      wireSlice[string]{"example/app", "example/web"},
		BucketSeconds: bucketSeconds,
		RawSince:      from.Add(time.Hour),
		Items: wireSlice[replayItem]{{
			ID: 7, Kind: ledger.KindUnit, Title: "unit <a> & b", Issue: nil, Status: "started",
		}},
		Initial: wireSlice[replayState]{{
			Item:   itemView{ID: 7, Kind: ledger.KindUnit, Title: "unit", Status: "started"},
			Status: "started", Since: from, Rework: true,
		}},
		Events: wireSlice[replayEvent]{{
			ID: 9, At: from, OccurredAt: &from, DisplayAt: from, By: "alice",
			Item:  itemView{ID: 7, Kind: ledger.KindUnit, Title: "unit", Status: "started"},
			Event: ledger.EventStarted, Commit: "abc", Note: "note",
			Reason: "reason", Causes: wireSlice[replayCause]{{Kind: "event", ID: 3, Text: "cause", Deleted: true}},
		}},
		Next: &replayEventCursor{DisplayAt: to, ID: 10},
		Waits: wireSlice[replayWait]{{
			ID: 4, Kind: "dependency", Reason: "waiting",
			StartedAt: from, StartedBy: "alice",
		}},
		Pendings: wireSlice[replayPending]{{
			ID: 5, Kind: "decision", Question: "q", Context: "c",
			Options: wireSlice[string]{"a", "b"}, Recommendation: "a",
			By: "alice", At: from,
		}},
		Decisions: wireSlice[replayDecision]{{
			ID: 6, Source: "session", Question: "q", Options: wireSlice[string]{"a", "b"},
			Choice: "a", Reason: "r", Undo: "u", By: "alice", At: from,
			Corrections: wireSlice[replayCorrection]{{
				At: from, By: "bob", Why: "fix",
				Before: map[string]json.RawMessage{"choice": json.RawMessage(`"a"`)},
			}},
		}},
		Anomalies: wireSlice[replayAnomaly]{{
			ID: 8, Kind: "stale", Text: "anomaly", Recipients: wireSlice[string]{"alice"},
			RaisedAt: from,
		}},
		Gaps: wireSlice[replayGap]{{From: from, To: to}},
		Sessions: wireSlice[replaySession]{
			encodedSession,
			uncached,
		},
		SessionsNext: &sessionsNext,
		Drops: wireSlice[replayDrop]{{
			Day: telemetry.Day("2026-12-16"), Reason: "late", Count: 3,
		}},
	}
	wantResponse, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	gotResponse, err := appendReplayResponse(nil, response)
	if err != nil {
		t.Fatalf("append response: %v", err)
	}
	if !bytes.Equal(gotResponse, wantResponse) {
		t.Errorf("response JSON mismatch:\n got %s\nwant %s", gotResponse, wantResponse)
	}

	empty := replayResponse{Now: now, From: from, To: to, BucketSeconds: 60}
	wantEmpty, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty response: %v", err)
	}
	gotEmpty, err := appendReplayResponse(nil, empty)
	if err != nil {
		t.Fatalf("append empty response: %v", err)
	}
	if !bytes.Equal(gotEmpty, wantEmpty) {
		t.Errorf("empty response JSON mismatch:\n got %s\nwant %s", gotEmpty, wantEmpty)
	}

	sessionsPage := replaySessionsPage{
		Now: now, From: from, To: to,
		Sessions:     wireSlice[replaySession]{encodedSession, uncached},
		SessionsNext: &sessionsNext,
	}
	wantSessions, _ := json.Marshal(sessionsPage)
	gotSessions, err := appendReplaySessionsPage(nil, sessionsPage)
	if err != nil {
		t.Fatalf("append sessions page: %v", err)
	}
	if !bytes.Equal(gotSessions, wantSessions) {
		t.Errorf("sessions page JSON mismatch:\n got %s\nwant %s", gotSessions, wantSessions)
	}
	emptySessionsPage := replaySessionsPage{Now: now, From: from, To: to}
	wantEmptySessions, _ := json.Marshal(emptySessionsPage)
	gotEmptySessions, err := appendReplaySessionsPage(nil, emptySessionsPage)
	if err != nil {
		t.Fatalf("append empty sessions page: %v", err)
	}
	if !bytes.Equal(gotEmptySessions, wantEmptySessions) {
		t.Errorf("empty sessions page JSON mismatch:\n got %s\nwant %s", gotEmptySessions, wantEmptySessions)
	}

	eventsPage := replayEventsPage{
		Now: now, From: from, To: to,
		Events: response.Events,
		Next:   response.Next,
	}
	wantEvents, _ := json.Marshal(eventsPage)
	gotEvents, err := appendReplayEventsPage(nil, eventsPage)
	if err != nil {
		t.Fatalf("append events page: %v", err)
	}
	if !bytes.Equal(gotEvents, wantEvents) {
		t.Errorf("events page JSON mismatch:\n got %s\nwant %s", gotEvents, wantEvents)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/replay", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		writeReplayJSON(c, empty)
	})
	req := httptest.NewRequest(http.MethodGet, "/replay", nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("writeReplayJSON status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), wantEmpty) {
		t.Errorf("writer body mismatch:\n got %s\nwant %s", rec.Body.Bytes(), wantEmpty)
	}
}
