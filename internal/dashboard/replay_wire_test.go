package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	render := func(t *testing.T, clientErr *apperr.Error) (int, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		apperr.Responder{}.RespondError(
			recorder,
			httptest.NewRequest(http.MethodGet, "/api/v1/replay", nil),
			apperr.Problem(clientErr),
		)
		if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
			t.Errorf("Content-Type = %q, want application/problem+json", got)
		}
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode problem body %q: %v", recorder.Body.String(), err)
		}
		return recorder.Code, body
	}
	problemProjects := func(t *testing.T, clientErr *apperr.Error) wireSlice[string] {
		t.Helper()
		value, ok := clientErr.Extensions["projects"]
		if !ok {
			t.Fatal("extensions have no projects field")
		}
		projects, ok := value.(wireSlice[string])
		if !ok {
			t.Fatalf("projects = %T, want wireSlice[string]", value)
		}
		if projects == nil {
			t.Fatal("projects extension is nil, want non-nil slice")
		}
		return projects
	}

	invalid := apperr.New(apperr.InvalidArgument, "bad input")
	clientErr, ok := replayClientProblem(invalid, []string{"alpha/repo", "beta/repo"})
	if !ok {
		t.Fatal("invalid-argument was not a client problem")
	}
	if clientErr.Code != apperr.InvalidArgument || clientErr.Title != "Bad Request" || clientErr.Detail != "bad input" {
		t.Errorf("error = %+v", clientErr)
	}
	if clientErr.Cause != nil || len(clientErr.Headers) != 0 {
		t.Errorf("error cause/headers = %v/%v, want nil/empty", clientErr.Cause, clientErr.Headers)
	}
	projects := problemProjects(t, clientErr)
	if len(projects) != 2 || projects[0] != "alpha/repo" || projects[1] != "beta/repo" {
		t.Errorf("projects = %v", projects)
	}
	status, body := render(t, clientErr)
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", status, http.StatusBadRequest)
	}
	want := map[string]any{
		"type":     "urn:devflow:invalid-argument",
		"title":    "Bad Request",
		"status":   float64(http.StatusBadRequest),
		"detail":   "bad input",
		"projects": []any{"alpha/repo", "beta/repo"},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}

	unknown := apperr.New(apperr.UnknownProject, "project x is not registered")
	for _, tc := range []struct {
		name     string
		projects []string
	}{
		{name: "nil projects", projects: nil},
		{name: "empty projects", projects: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientErr, ok := replayClientProblem(unknown, tc.projects)
			if !ok {
				t.Fatal("unknown-project was not a client problem")
			}
			if clientErr.Code != apperr.UnknownProject || clientErr.Title != "Not Found" || clientErr.Detail != "project x is not registered" {
				t.Errorf("error = %+v", clientErr)
			}
			if projects := problemProjects(t, clientErr); len(projects) != 0 {
				t.Errorf("projects = %v, want empty", projects)
			}
			status, body := render(t, clientErr)
			if status != http.StatusNotFound {
				t.Errorf("status = %d, want %d", status, http.StatusNotFound)
			}
			want := map[string]any{
				"type":     "urn:devflow:unknown-project",
				"title":    "Not Found",
				"status":   float64(http.StatusNotFound),
				"detail":   "project x is not registered",
				"projects": []any{},
			}
			if !reflect.DeepEqual(body, want) {
				t.Errorf("body = %v, want %v", body, want)
			}
		})
	}

	if got, ok := replayClientProblem(errors.New("internal"), []string{"x"}); ok || got != nil {
		t.Errorf("plain error = (%v, %t), want (nil, false)", got, ok)
	}
	if got, ok := replayClientProblem(apperr.New(apperr.Internal, "boom"), []string{"x"}); ok || got != nil {
		t.Errorf("internal error = (%v, %t), want (nil, false)", got, ok)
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
	value, ok := decoded["corrected_at"]
	if !ok {
		t.Errorf("event JSON is missing corrected_at key")
	} else if value != nil {
		t.Errorf("corrected_at = %v, want null", value)
	}
	if _, causesOK := decoded["causes"].([]any); !causesOK {
		t.Errorf("causes = %v, want array", decoded["causes"])
	}
	item, ok := decoded["item"].(map[string]any)
	if !ok {
		t.Fatalf("item = %v, want object", decoded["item"])
	}
	value, ok = item["issue"]
	if !ok {
		t.Errorf("item JSON is missing issue key")
	} else if value != nil {
		t.Errorf("item issue = %v, want null", value)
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
	value, ok = decoded["occurred_at"]
	if !ok {
		t.Errorf("event JSON is missing occurred_at key")
	} else if value != nil {
		t.Errorf("occurred_at = %v, want null", value)
	}
	value, ok = decoded["corrected_at"]
	if !ok {
		t.Errorf("event JSON is missing corrected_at key")
	} else if value != nil {
		t.Errorf("corrected_at = %v, want null", value)
	}
	item, ok = decoded["item"].(map[string]any)
	if !ok {
		t.Fatalf("item = %v, want object", decoded["item"])
	}
	value, ok = item["issue"]
	if !ok {
		t.Errorf("item JSON is missing issue key")
	} else if value != nil {
		t.Errorf("item issue = %v, want null", value)
	}
	causes := decoded["causes"].([]any)
	if len(causes) != 1 {
		t.Fatalf("causes = %v, want one", causes)
	}
	cause := causes[0].(map[string]any)
	if cause["kind"] != "event" || cause["deleted"] != true || cause["text"] != "cause" {
		t.Errorf("cause = %v", cause)
	}
	for _, key := range []string{"item", "event", "question", "wait_kind", "reason"} {
		value, present := cause[key]
		if !present {
			t.Errorf("cause JSON is missing %s key", key)
		} else if value != nil {
			t.Errorf("cause %s = %v, want null", key, value)
		}
	}
}

// TestReplayWireDecisionCorrectionsJSON checks decision corrections serialize
// their at, by, why and before fields and empty corrections serialize as [].
func TestReplayWireDecisionCorrectionsJSON(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.Local)
	empty := replayDecision{
		ID: 5, Source: "user", Question: "Q", Options: make(wireSlice[string], 0),
		Choice: "A", By: "alice", At: at, Corrections: make(wireSlice[replayCorrection], 0),
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty decision: %v", err)
	}
	if !strings.Contains(string(raw), `"corrections":[]`) {
		t.Errorf("empty decision JSON = %s, want empty corrections array", raw)
	}

	populated := empty
	populated.Corrections = wireSlice[replayCorrection]{
		{
			At: at, By: "bob", Why: "original wording",
			Before: map[string]json.RawMessage{
				"question": json.RawMessage(`"Old?"`),
				"extra":    json.RawMessage(`{"a":1}`),
			},
		},
	}
	raw, err = json.Marshal(populated)
	if err != nil {
		t.Fatalf("marshal populated decision: %v", err)
	}
	decoded := replayDecodeRaw(t, raw)
	corrections := replayArray(t, decoded["corrections"])
	if len(corrections) != 1 {
		t.Fatalf("corrections = %v, want one", corrections)
	}
	correction := replayObject(t, corrections[0])
	replayAssertObjectKeys(t, correction, "at", "by", "why", "before")
	if replayString(t, correction["at"]) == "" ||
		replayString(t, correction["by"]) != "bob" ||
		replayString(t, correction["why"]) != "original wording" {
		t.Errorf("correction = %v", correction)
	}
	before := replayObject(t, correction["before"])
	if before["question"] != "Old?" {
		t.Errorf("before question = %v, want Old?", before["question"])
	}
	extra, ok := before["extra"].(map[string]any)
	if !ok || replayInt(t, extra["a"]) != 1 {
		t.Errorf("before extra = %v, want object with a 1", before["extra"])
	}
}

// TestReplayWireEmptyJSONShapes checks that empty first and continuation pages
// serialize arrays as [] and absent cursors as null.
func TestReplayWireEmptyJSONShapes(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	_, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	for _, key := range []string{"items", "initial", "events", "waits", "pendings", "decisions", "anomalies", "gaps", "sessions", "drops"} {
		value, ok := raw[key]
		if !ok {
			t.Errorf("empty first page is missing key %q", key)
			continue
		}
		array, ok := value.([]any)
		if !ok {
			t.Errorf("%s = %T %v, want empty JSON array", key, value, value)
			continue
		}
		if len(array) != 0 {
			t.Errorf("%s = %v, want empty array", key, array)
		}
	}
	for _, key := range []string{"next", "sessions_next"} {
		value, ok := raw[key]
		if !ok {
			t.Errorf("empty first page is missing key %q", key)
		} else if value != nil {
			t.Errorf("%s = %v, want null", key, value)
		}
	}

	cursor := `{"display_at":"2026-12-17T09:00:00Z","id":1}`
	rec := f.get(t, replayProjectQuery("example/app", "after", cursor))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty events continuation status = %d: %s", rec.Code, rec.Body.String())
	}
	eventRaw := replayDecodeRaw(t, rec.Body.Bytes())
	replayAssertObjectKeys(t, eventRaw, "now", "from", "to", "events", "next")
	if events, ok := eventRaw["events"].([]any); !ok || len(events) != 0 {
		t.Errorf("empty events continuation events = %v, want []", eventRaw["events"])
	}
	if value, ok := eventRaw["next"]; !ok || value != nil {
		t.Errorf("empty events continuation next = %v (present %t), want null", eventRaw["next"], ok)
	}

	rec = f.get(t, replayProjectQuery("example/app", "sessions_after", "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty sessions continuation status = %d: %s", rec.Code, rec.Body.String())
	}
	sessionRaw := replayDecodeRaw(t, rec.Body.Bytes())
	replayAssertObjectKeys(t, sessionRaw, "now", "from", "to", "sessions", "sessions_next")
	if sessions, ok := sessionRaw["sessions"].([]any); !ok || len(sessions) != 0 {
		t.Errorf("empty sessions continuation sessions = %v, want []", sessionRaw["sessions"])
	}
	if value, ok := sessionRaw["sessions_next"]; !ok || value != nil {
		t.Errorf("empty sessions continuation sessions_next = %v (present %t), want null", sessionRaw["sessions_next"], ok)
	}

	withSession := replayValidFixture(t)
	_, sessionPage, _ := replayGetFirstPage(t, withSession, replayProjectQuery("example/app"))
	sessionsRaw := replayArray(t, sessionPage["sessions"])
	if len(sessionsRaw) != 1 {
		t.Fatalf("sessions = %v, want one session", sessionsRaw)
	}
	entry := replayObject(t, sessionsRaw[0])
	for _, key := range []string{"buckets", "days"} {
		if values, ok := entry[key].([]any); !ok || len(values) != 0 {
			t.Errorf("session %s = %v, want empty JSON array", key, entry[key])
		}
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
