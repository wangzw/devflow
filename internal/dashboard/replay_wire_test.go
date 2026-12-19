package dashboard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/telemetry"
)

// TestReplayWireEventCursor checks cursor JSON parsing and validation.
func TestReplayWireEventCursor(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 30, 15, 123456789, time.Local)
	cursor := replayEventCursor{DisplayAt: at, ID: 42}
	raw, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	if !strings.Contains(string(raw), `"display_at"`) || !strings.Contains(string(raw), `"id":42`) {
		t.Errorf("cursor JSON = %s", raw)
	}
	parsed, err := parseReplayEventCursor(string(raw))
	if err != nil {
		t.Fatalf("parse cursor: %v", err)
	}
	if !parsed.At.Equal(at) || parsed.ID != 42 {
		t.Errorf("parsed cursor = %+v, want at %v id 42", parsed, at)
	}
	if parsed.At.Location() != time.UTC {
		t.Errorf("parsed cursor location = %v, want UTC", parsed.At.Location())
	}

	bad := map[string]string{
		"empty":        "",
		"malformed":    "{",
		"null":         `null`,
		"no fields":    `{}`,
		"missing time": `{"id":1}`,
		"missing id":   `{"display_at":"2026-12-17T09:30:15Z"}`,
		"bad time":     `{"display_at":"noon","id":1}`,
		"zero time":    `{"display_at":"0001-01-01T00:00:00Z","id":1}`,
		"zero id":      `{"display_at":"2026-12-17T09:30:15Z","id":0}`,
		"negative id":  `{"display_at":"2026-12-17T09:30:15Z","id":-2}`,
		"string id":    `{"display_at":"2026-12-17T09:30:15Z","id":"1"}`,
		"trailing":     `{"display_at":"2026-12-17T09:30:15Z","id":1} extra`,
	}
	for name, input := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := parseReplayEventCursor(input); err == nil {
				t.Fatal("parse cursor succeeded, want error")
			}
			_, err := parseReplayEventCursor(input)
			code, ok := apperr.CodeOf(err)
			if !ok || code != apperr.InvalidArgument {
				t.Errorf("error = %v, want invalid-argument", err)
			}
		})
	}
}

// TestReplayWireProblem checks client problem construction and project list defaults.
func TestReplayWireProblem(t *testing.T) {
	invalid := apperr.New(apperr.InvalidArgument, "bad input")
	problem, ok := replayClientProblem(invalid, []string{"alpha/repo", "beta/repo"})
	if !ok {
		t.Fatal("invalid-argument was not a client problem")
	}
	if problem.Type != "urn:devflow:invalid-argument" || problem.Status != 400 || problem.Title != "Bad Request" || problem.Detail != "bad input" {
		t.Errorf("problem = %+v", problem)
	}
	if len(problem.Projects) != 2 || problem.Projects[0] != "alpha/repo" || problem.Projects[1] != "beta/repo" {
		t.Errorf("projects = %v", problem.Projects)
	}

	unknown := apperr.New(apperr.UnknownProject, "project x is not registered")
	problem, ok = replayClientProblem(unknown, nil)
	if !ok {
		t.Fatal("unknown-project was not a client problem")
	}
	if problem.Status != 404 || problem.Title != "Not Found" || problem.Detail != "project x is not registered" {
		t.Errorf("problem = %+v", problem)
	}
	raw, err := json.Marshal(problem)
	if err != nil {
		t.Fatalf("marshal problem: %v", err)
	}
	if !strings.Contains(string(raw), `"projects":[]`) {
		t.Errorf("problem JSON = %s, want empty projects array", raw)
	}
	if _, ok := replayClientProblem(errors.New("internal"), []string{"x"}); ok {
		t.Error("plain error was treated as a client problem")
	}
	if _, ok := replayClientProblem(apperr.New(apperr.Internal, "boom"), []string{"x"}); ok {
		t.Error("internal error was treated as a client problem")
	}
}

// TestReplayWireEventJSON checks event null fields, empty causes and display-time serialization.
func TestReplayWireEventJSON(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	occurred := at.Add(-10 * time.Minute)
	event := replayEvent{
		ID:         7,
		At:         at,
		OccurredAt: &occurred,
		DisplayAt:  occurred,
		By:         "service",
		Item:       itemView{ID: 1, Kind: ledger.KindUnit, Title: "Unit", Status: "In progress"},
		Event:      ledger.EventStarted,
		Causes:     make(wireSlice[replayCause], 0),
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var decoded map[string]any
	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		t.Fatalf("decode event: %v", err)
	}
	if decoded["corrected_at"] != nil {
		t.Errorf("corrected_at = %v, want null", decoded["corrected_at"])
	}
	if _, ok := decoded["causes"].([]any); !ok {
		t.Errorf("causes = %v, want array", decoded["causes"])
	}
	if decoded["issue"] != nil {
		if item := decoded["item"].(map[string]any); item["issue"] != nil {
			t.Errorf("item issue = %v, want null", item["issue"])
		}
	}

	event.OccurredAt = nil
	event.DisplayAt = at
	event.Causes = wireSlice[replayCause]{{Kind: "event", ID: 3, Text: "cause", Deleted: true}}
	raw, err = json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event without occurrence: %v", err)
	}
	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		t.Fatalf("decode event without occurrence: %v", err)
	}
	if decoded["occurred_at"] != nil {
		t.Errorf("occurred_at = %v, want null", decoded["occurred_at"])
	}
	causes := decoded["causes"].([]any)
	if len(causes) != 1 {
		t.Fatalf("causes = %v, want one", causes)
	}
	cause := causes[0].(map[string]any)
	if cause["kind"] != "event" || cause["deleted"] != true || cause["text"] != "cause" {
		t.Errorf("cause = %v", cause)
	}
}

// TestReplayWireTokensAndSessions checks token sums, empty session arrays and local segment times.
func TestReplayWireTokensAndSessions(t *testing.T) {
	tokens := replayTokensView(telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4})
	if tokens.Input != 1 || tokens.Output != 2 || tokens.CacheRead != 3 || tokens.CacheCreation != 4 || tokens.Sum != 10 {
		t.Errorf("tokens = %+v, want sum 10", tokens)
	}
	start := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	session := replaySession{
		Session: "alice",
		Buckets: wireSlice[replayBucket]{{Start: start, ActiveSeconds: 1.5, Requests: 2, Tokens: tokens}},
		Days:    make(wireSlice[replayDay], 0),
	}
	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	var decoded map[string]any
	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if days, ok := decoded["days"].([]any); !ok || len(days) != 0 {
		t.Errorf("days = %v, want empty array", decoded["days"])
	}
	bucket := decoded["buckets"].([]any)[0].(map[string]any)
	if bucket["active_seconds"] != 1.5 || bucket["requests"] != float64(2) {
		t.Errorf("bucket = %v", bucket)
	}
	bucketTokens := bucket["tokens"].(map[string]any)
	if bucketTokens["sum"] != float64(10) || bucketTokens["cache_read"] != float64(3) {
		t.Errorf("bucket tokens = %v", bucketTokens)
	}
	empty := replaySession{Session: "bob", Buckets: make(wireSlice[replayBucket], 0), Days: make(wireSlice[replayDay], 0)}
	raw, err = json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty session: %v", err)
	}
	if !strings.Contains(string(raw), `"buckets":[]`) || !strings.Contains(string(raw), `"days":[]`) {
		t.Errorf("empty session JSON = %s, want empty arrays", raw)
	}
	day := replayDay{Day: telemetry.Day("2026-09-18"), ActiveSeconds: 2.5, Tokens: tokens}
	raw, err = json.Marshal(day)
	if err != nil {
		t.Fatalf("marshal day: %v", err)
	}
	err = json.Unmarshal(raw, &decoded)
	if err != nil {
		t.Fatalf("decode day: %v", err)
	}
	if decoded["day"] != "2026-09-18" || decoded["active_seconds"] != 2.5 {
		t.Errorf("day = %v", decoded)
	}
}
