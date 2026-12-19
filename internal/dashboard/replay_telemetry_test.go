package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const replayTelemetryTestPath = "/api/v1/replay/telemetry"

var replayTelemetryTestNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

type replayTelemetryCall struct {
	method    string
	tx        *gorm.DB
	name      string
	sessionID session.SessionID
	from      time.Time
	to        time.Time
	after     *telemetry.Cursor
	limit     int
}

type replayTelemetryLog struct {
	calls []replayTelemetryCall
}

func (l *replayTelemetryLog) reset() {
	l.calls = nil
}

func (l *replayTelemetryLog) add(call replayTelemetryCall) {
	l.calls = append(l.calls, call)
}

func (l *replayTelemetryLog) snapshot() []replayTelemetryCall {
	return append([]replayTelemetryCall(nil), l.calls...)
}

func (l *replayTelemetryLog) methods() []string {
	out := make([]string, 0, len(l.calls))
	for _, call := range l.calls {
		out = append(out, call.method)
	}
	return out
}

func (l *replayTelemetryLog) detailsCalls() []replayTelemetryCall {
	var out []replayTelemetryCall
	for _, call := range l.calls {
		if call.method == "telemetry.Details" {
			out = append(out, call)
		}
	}
	return out
}

type replayTelemetryFakeSession struct {
	session.Service
	log       *replayTelemetryLog
	sessions  map[string]session.Session
	errByName error
	lookup    func(tx *gorm.DB, name string) (session.Session, error)
}

func (f *replayTelemetryFakeSession) ByName(tx *gorm.DB, name string) (session.Session, error) {
	f.log.add(replayTelemetryCall{method: "session.ByName", tx: tx, name: name})
	if f.lookup != nil {
		return f.lookup(tx, name)
	}
	if f.errByName != nil {
		return session.Session{}, f.errByName
	}
	if found, ok := f.sessions[name]; ok {
		return found, nil
	}
	return session.Session{}, apperr.New(apperr.UnknownSession, "no such session: %s", name)
}

type replayTelemetryFake struct {
	telemetry.Service
	log         *replayTelemetryLog
	rawSince    time.Time
	errRawSince error
	errDetails  error
	records     map[session.SessionID][]telemetry.Record
	details     func(tx *gorm.DB, sid session.SessionID, from, to time.Time, after *telemetry.Cursor, limit int) ([]telemetry.Record, *telemetry.Cursor, error)
}

func (f *replayTelemetryFake) RawSince() time.Time {
	f.log.add(replayTelemetryCall{method: "telemetry.RawSince"})
	return f.rawSince
}

func (f *replayTelemetryFake) RawSinceTx(tx *gorm.DB) (time.Time, error) {
	f.log.add(replayTelemetryCall{method: "telemetry.RawSinceTx", tx: tx})
	if f.errRawSince != nil {
		return time.Time{}, f.errRawSince
	}
	return f.rawSince, nil
}

func (f *replayTelemetryFake) Details(tx *gorm.DB, sid session.SessionID, from, to time.Time, after *telemetry.Cursor, limit int) ([]telemetry.Record, *telemetry.Cursor, error) {
	var afterCopy *telemetry.Cursor
	if after != nil {
		copied := *after
		afterCopy = &copied
	}
	f.log.add(replayTelemetryCall{
		method:    "telemetry.Details",
		tx:        tx,
		sessionID: sid,
		from:      from,
		to:        to,
		after:     afterCopy,
		limit:     limit,
	})
	if f.details != nil {
		return f.details(tx, sid, from, to, after, limit)
	}
	if f.errDetails != nil {
		return nil, nil, f.errDetails
	}
	all := append([]telemetry.Record(nil), f.records[sid]...)
	slices.SortFunc(all, func(a, b telemetry.Record) int {
		if a.At.Before(b.At) {
			return -1
		}
		if a.At.After(b.At) {
			return 1
		}
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	eligible := make([]telemetry.Record, 0, len(all))
	for _, record := range all {
		if record.At.Before(from) || !record.At.Before(to) {
			continue
		}
		if after != nil && (record.At.Before(after.At) || (record.At.Equal(after.At) && record.ID <= after.ID)) {
			continue
		}
		eligible = append(eligible, record)
	}
	if len(eligible) <= limit {
		return eligible, nil, nil
	}
	page := append([]telemetry.Record(nil), eligible[:limit]...)
	last := page[len(page)-1]
	return page, &telemetry.Cursor{At: last.At, ID: last.ID}, nil
}

type replayTelemetryFixture struct {
	t         *testing.T
	db        *gorm.DB
	engine    *gin.Engine
	log       *replayTelemetryLog
	session   *replayTelemetryFakeSession
	telemetry *replayTelemetryFake
}

func newReplayTelemetryFixture(t *testing.T) *replayTelemetryFixture {
	t.Helper()
	db := dbtest.Open(t)
	log := &replayTelemetryLog{}
	sess := &replayTelemetryFakeSession{log: log, sessions: make(map[string]session.Session)}
	tel := &replayTelemetryFake{log: log, records: make(map[session.SessionID][]telemetry.Record)}
	mod := &module{
		db: db,
		reader: &reader{
			session:   sess,
			telemetry: tel,
			loc:       time.Local,
		},
		clock: testclock.New(replayTelemetryTestNow),
	}
	engine := gin.New()
	engine.GET(replayTelemetryTestPath, mod.handleReplayTelemetry)
	return &replayTelemetryFixture{
		t:         t,
		db:        db,
		engine:    engine,
		log:       log,
		session:   sess,
		telemetry: tel,
	}
}

func (f *replayTelemetryFixture) addSession(name string, id session.SessionID) session.Session {
	registered := session.Session{ID: id, Name: name}
	f.session.sessions[name] = registered
	return registered
}

func (f *replayTelemetryFixture) get(values url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	target := replayTelemetryTestPath
	if encoded := values.Encode(); encoded != "" {
		target += "?" + encoded
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	f.engine.ServeHTTP(rec, req)
	return rec
}

func replayTelemetryTestRangeValues(sessionName string, from, to time.Time) url.Values {
	values := url.Values{}
	if sessionName != "" {
		values.Set("session", sessionName)
	}
	if !from.IsZero() {
		values.Set("from", from.Format(time.RFC3339Nano))
	}
	if !to.IsZero() {
		values.Set("to", to.Format(time.RFC3339Nano))
	}
	return values
}

func replayTelemetryTestWithAfter(values url.Values, after string) url.Values {
	out := url.Values{}
	for key, parts := range values {
		out[key] = append([]string(nil), parts...)
	}
	out.Set("after", after)
	return out
}

type replayTelemetryBody struct {
	Records []replayTelemetryBodyRecord `json:"records"`
	Next    *replayTelemetryBodyCursor  `json:"next"`
}

type replayTelemetryBodyRecord struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	At    string         `json:"at"`
	Attrs map[string]any `json:"attrs"`
}

type replayTelemetryBodyCursor struct {
	At string `json:"at"`
	ID int64  `json:"id"`
}

type replayTelemetryProblemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

func replayTelemetryRawMap(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode JSON %q: %v", string(data), err)
	}
	return raw
}

func replayTelemetryAssertNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
}

func replayTelemetryAssertSuccess(t *testing.T, rec *httptest.ResponseRecorder) (replayTelemetryBody, map[string]json.RawMessage) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	replayTelemetryAssertNoStore(t, rec)
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	decoder := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var body replayTelemetryBody
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("response has trailing content: %s", rec.Body.String())
	}
	raw := replayTelemetryRawMap(t, rec.Body.Bytes())
	if len(raw) != 2 {
		t.Errorf("top-level keys = %d, want 2: %s", len(raw), rec.Body.String())
	}
	for _, key := range []string{"records", "next"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("top-level key %q is missing", key)
		}
	}
	if string(raw["records"]) == "null" {
		t.Errorf("records is null, want an array: %s", rec.Body.String())
	}
	var rawRecords []json.RawMessage
	if err := json.Unmarshal(raw["records"], &rawRecords); err != nil {
		t.Fatalf("decode records %q: %v", string(raw["records"]), err)
	}
	for i, rawRecord := range rawRecords {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rawRecord, &fields); err != nil {
			t.Fatalf("decode record %d %q: %v", i, string(rawRecord), err)
		}
		if len(fields) != 4 {
			t.Errorf("record %d keys = %d, want 4: %s", i, len(fields), string(rawRecord))
		}
		for _, key := range []string{"id", "name", "at", "attrs"} {
			if _, ok := fields[key]; !ok {
				t.Errorf("record %d key %q is missing: %s", i, key, string(rawRecord))
			}
		}
	}
	if string(raw["next"]) != "null" {
		var nextFields map[string]json.RawMessage
		if err := json.Unmarshal(raw["next"], &nextFields); err != nil {
			t.Fatalf("decode next %q: %v", string(raw["next"]), err)
		}
		if len(nextFields) != 2 {
			t.Errorf("next keys = %d, want 2: %s", len(nextFields), string(raw["next"]))
		}
		for _, key := range []string{"at", "id"} {
			if _, ok := nextFields[key]; !ok {
				t.Errorf("next key %q is missing: %s", key, string(raw["next"]))
			}
		}
	}
	return body, raw
}

func replayTelemetryDecodeNext(t *testing.T, raw map[string]json.RawMessage) (string, int64, bool) {
	t.Helper()
	nextRaw := raw["next"]
	if len(nextRaw) == 0 {
		t.Fatal("response has no next field")
	}
	if string(nextRaw) == "null" {
		return "", 0, false
	}
	decoder := json.NewDecoder(bytes.NewReader(nextRaw))
	decoder.DisallowUnknownFields()
	var next struct {
		At string `json:"at"`
		ID int64  `json:"id"`
	}
	if err := decoder.Decode(&next); err != nil {
		t.Fatalf("decode next %q: %v", string(nextRaw), err)
	}
	return next.At, next.ID, true
}

func replayTelemetryAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantType, wantDetail string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
	}
	replayTelemetryAssertNoStore(t, rec)
	if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	raw := replayTelemetryRawMap(t, rec.Body.Bytes())
	if _, ok := raw["projects"]; ok {
		t.Errorf("problem body contains projects: %s", rec.Body.String())
	}
	var body replayTelemetryProblemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	if body.Type != wantType {
		t.Errorf("problem type = %q, want %q", body.Type, wantType)
	}
	if body.Title != http.StatusText(wantStatus) {
		t.Errorf("problem title = %q, want %q", body.Title, http.StatusText(wantStatus))
	}
	if body.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", body.Status, wantStatus)
	}
	if body.Detail != wantDetail {
		t.Errorf("problem detail = %q, want %q", body.Detail, wantDetail)
	}
}

func replayTelemetryLocalText(at time.Time) string {
	return clock.Local(at).Format(time.RFC3339Nano)
}

func replayTelemetryTestIDs(records []replayTelemetryBodyRecord) []int64 {
	ids := make([]int64, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

func TestReplayTelemetryValidation(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	emptySession := replayTelemetryTestRangeValues("", from, to)
	emptySession.Set("session", "")
	badAfterBase := replayTelemetryTestRangeValues("engineer-1", from, to)
	cases := []struct {
		name   string
		values url.Values
		detail string
	}{
		{
			name:   "missing session",
			values: replayTelemetryTestRangeValues("", from, to),
			detail: "session is required",
		},
		{
			name:   "empty session",
			values: emptySession,
			detail: "session is required",
		},
		{
			name:   "missing from",
			values: replayTelemetryTestRangeValues("engineer-1", time.Time{}, to),
			detail: "from is required",
		},
		{
			name:   "missing to",
			values: replayTelemetryTestRangeValues("engineer-1", from, time.Time{}),
			detail: "to is required",
		},
	}
	malformedFrom := replayTelemetryTestRangeValues("engineer-1", from, to)
	malformedFrom.Set("from", "2026-12-19")
	cases = append(cases, struct {
		name   string
		values url.Values
		detail string
	}{"malformed from format", malformedFrom, "from must be an RFC 3339 time"})
	malformedTo := replayTelemetryTestRangeValues("engineer-1", from, to)
	malformedTo.Set("to", "yesterday")
	cases = append(cases, struct {
		name   string
		values url.Values
		detail string
	}{"malformed to format", malformedTo, "to must be an RFC 3339 time"})
	cases = append(cases,
		struct {
			name   string
			values url.Values
			detail string
		}{"to equals from", replayTelemetryTestRangeValues("engineer-1", from, from), "to must be later than from"},
		struct {
			name   string
			values url.Values
			detail string
		}{"to before from", replayTelemetryTestRangeValues("engineer-1", from, from.Add(-time.Second)), "to must be later than from"},
		struct {
			name   string
			values url.Values
			detail string
		}{"span over 24 hours", replayTelemetryTestRangeValues("engineer-1", from, from.Add(24*time.Hour+time.Second)), "from and to must be at most 24 hours apart"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after not JSON", replayTelemetryTestWithAfter(badAfterBase, "not-json"), "after is not a valid cursor"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after missing id", replayTelemetryTestWithAfter(badAfterBase, `{"at":"2026-12-19T10:00:00Z"}`), "after cursor must contain at and id"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after missing at", replayTelemetryTestWithAfter(badAfterBase, `{"id":1}`), "after cursor must contain at and id"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after malformed at", replayTelemetryTestWithAfter(badAfterBase, `{"at":"yesterday","id":1}`), "after.at must be an RFC 3339 time"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after wrong id type", replayTelemetryTestWithAfter(badAfterBase, `{"at":"2026-12-19T10:00:00Z","id":"1"}`), "after is not a valid cursor"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after unknown field", replayTelemetryTestWithAfter(badAfterBase, `{"at":"2026-12-19T10:00:00Z","id":1,"extra":true}`), "after is not a valid cursor"},
		struct {
			name   string
			values url.Values
			detail string
		}{"after trailing content", replayTelemetryTestWithAfter(badAfterBase, `{"at":"2026-12-19T10:00:00Z","id":1} {}`), "after is not a valid cursor"},
	)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-1", 1)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.log.reset()
			rec := f.get(tc.values)
			replayTelemetryAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", tc.detail)
			if calls := f.log.snapshot(); len(calls) != 0 {
				t.Errorf("lower calls = %v, want none", calls)
			}
		})
	}
}

func TestReplayTelemetryRangeBoundaries(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-1", 11)
	f.telemetry.rawSince = from.Add(-time.Hour)

	t.Run("exactly 24 hours passes", func(t *testing.T) {
		f.log.reset()
		to := from.Add(24 * time.Hour)
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
		replayTelemetryAssertSuccess(t, rec)
		if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx", "telemetry.Details"}; !reflect.DeepEqual(got, want) {
			t.Errorf("methods = %v, want %v", got, want)
		}
		calls := f.log.detailsCalls()
		if len(calls) != 1 {
			t.Fatalf("Details calls = %d, want 1", len(calls))
		}
		call := calls[0]
		if call.sessionID != 11 || !call.from.Equal(from) || !call.to.Equal(to) || call.after != nil || call.limit != 500 {
			t.Errorf("Details call = %+v, want session 11, from %v, to %v, after nil, limit 500", call, from, to)
		}
	})

	t.Run("one nanosecond short passes", func(t *testing.T) {
		f.log.reset()
		to := from.Add(24*time.Hour - time.Nanosecond)
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
		replayTelemetryAssertSuccess(t, rec)
		if got := len(f.log.detailsCalls()); got != 1 {
			t.Errorf("Details calls = %d, want 1", got)
		}
	})

	t.Run("one second over 24 hours fails", func(t *testing.T) {
		f.log.reset()
		to := from.Add(24*time.Hour + time.Second)
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
		replayTelemetryAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "from and to must be at most 24 hours apart")
		if calls := f.log.snapshot(); len(calls) != 0 {
			t.Errorf("lower calls = %v, want none", calls)
		}
	})

	t.Run("short span passes", func(t *testing.T) {
		f.log.reset()
		to := from.Add(time.Hour)
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
		replayTelemetryAssertSuccess(t, rec)
		calls := f.log.detailsCalls()
		if len(calls) != 1 || !calls[0].from.Equal(from) || !calls[0].to.Equal(to) {
			t.Fatalf("Details calls = %+v, want one call for [%v, %v)", calls, from, to)
		}
	})

	t.Run("fractional seconds and offsets pass", func(t *testing.T) {
		f.log.reset()
		fracFrom := time.Date(2026, 12, 19, 10, 0, 0, 123456789, time.FixedZone("plus0530", 5*60*60+30*60))
		fracTo := fracFrom.Add(2 * time.Hour)
		f.telemetry.rawSince = fracFrom.Add(-time.Hour)
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", fracFrom, fracTo))
		replayTelemetryAssertSuccess(t, rec)
		calls := f.log.detailsCalls()
		if len(calls) != 1 || !calls[0].from.Equal(fracFrom) || !calls[0].to.Equal(fracTo) {
			t.Fatalf("Details calls = %+v, want one call for [%v, %v)", calls, fracFrom, fracTo)
		}
	})
}

func TestReplayTelemetryResponseAndAttrs(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	to := from.Add(4 * time.Hour)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-1", 7)
	f.telemetry.rawSince = from.Add(-30 * time.Minute)
	firstAttrs := map[string]any{
		"model":   "claude-sonnet-4-5",
		"success": true,
		"tokens":  float64(128),
		"nested":  map[string]any{"attempt": float64(1)},
		"list":    []any{"a", float64(2)},
	}
	firstAt := time.Date(2026, 12, 19, 2, 0, 0, 123456789, time.UTC)
	f.telemetry.records[7] = []telemetry.Record{
		{ID: 41, Name: "api_request", At: firstAt, Attrs: firstAttrs},
		{ID: 42, Name: "tool_result", At: firstAt.Add(time.Minute), Attrs: map[string]any{}},
	}

	rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
	body, raw := replayTelemetryAssertSuccess(t, rec)
	if len(body.Records) != 2 {
		t.Fatalf("records len = %d, want 2: %s", len(body.Records), rec.Body.String())
	}
	if body.Records[0].ID != 41 || body.Records[0].Name != "api_request" ||
		body.Records[1].ID != 42 || body.Records[1].Name != "tool_result" {
		t.Errorf("records = %+v", body.Records)
	}
	if got, want := body.Records[0].At, replayTelemetryLocalText(firstAt); got != want {
		t.Errorf("records[0].at = %q, want %q", got, want)
	}
	if got, want := body.Records[1].At, replayTelemetryLocalText(firstAt.Add(time.Minute)); got != want {
		t.Errorf("records[1].at = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(body.Records[0].Attrs, firstAttrs) {
		t.Errorf("records[0].attrs = %#v, want %#v", body.Records[0].Attrs, firstAttrs)
	}
	if body.Records[1].Attrs == nil || len(body.Records[1].Attrs) != 0 {
		t.Errorf("records[1].attrs = %#v, want empty object", body.Records[1].Attrs)
	}
	if body.Next != nil {
		t.Errorf("next = %+v, want nil", body.Next)
	}
	if string(raw["next"]) != "null" {
		t.Errorf("raw next = %s, want null", string(raw["next"]))
	}
	if calls := f.log.detailsCalls(); len(calls) != 1 || calls[0].sessionID != 7 ||
		!calls[0].from.Equal(from) || !calls[0].to.Equal(to) || calls[0].limit != 500 || calls[0].after != nil {
		t.Errorf("Details calls = %+v, want session 7, [%v, %v), nil after, limit 500", calls, from, to)
	}
	if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx", "telemetry.Details"}; !reflect.DeepEqual(got, want) {
		t.Errorf("methods = %v, want %v", got, want)
	}

	t.Run("empty after is treated as absent", func(t *testing.T) {
		f.log.reset()
		values := replayTelemetryTestWithAfter(replayTelemetryTestRangeValues("engineer-1", from, to), "")
		rec := f.get(values)
		body, _ := replayTelemetryAssertSuccess(t, rec)
		if len(body.Records) != 2 {
			t.Errorf("records len = %d, want 2", len(body.Records))
		}
		calls := f.log.detailsCalls()
		if len(calls) != 1 || calls[0].after != nil {
			t.Errorf("Details calls = %+v, want nil after", calls)
		}
	})

	t.Run("nil records emit empty array", func(t *testing.T) {
		f.log.reset()
		saved := f.telemetry.details
		f.telemetry.details = func(*gorm.DB, session.SessionID, time.Time, time.Time, *telemetry.Cursor, int) ([]telemetry.Record, *telemetry.Cursor, error) {
			return nil, nil, nil
		}
		t.Cleanup(func() { f.telemetry.details = saved })
		rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
		body, raw := replayTelemetryAssertSuccess(t, rec)
		if len(body.Records) != 0 {
			t.Errorf("records len = %d, want 0", len(body.Records))
		}
		if string(raw["records"]) != "[]" {
			t.Errorf("raw records = %s, want []", string(raw["records"]))
		}
		if string(raw["next"]) != "null" {
			t.Errorf("raw next = %s, want null", string(raw["next"]))
		}
		f.telemetry.details = saved
	})
}

func TestReplayTelemetryPaging(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	from := base
	to := base.Add(time.Hour)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-2", 3)
	f.telemetry.rawSince = base.Add(-time.Hour)
	names := []string{"api_request", "api_error", "tool_result"}
	records := make([]telemetry.Record, 1200)
	for i := range records {
		records[i] = telemetry.Record{
			ID:    int64(i + 1),
			Name:  names[i%len(names)],
			At:    base.Add(time.Duration(i/100) * time.Minute),
			Attrs: map[string]any{"seq": float64(i + 1)},
		}
	}
	f.telemetry.records[3] = records
	values := replayTelemetryTestRangeValues("engineer-2", from, to)

	rec1 := f.get(values)
	body1, raw1 := replayTelemetryAssertSuccess(t, rec1)
	if ids := replayTelemetryTestIDs(body1.Records); !reflect.DeepEqual(ids, replayTelemetrySequenceIDs(1, 500)) {
		t.Fatalf("page 1 IDs = %v, want 1..500", ids)
	}
	nextAt1, nextID1, ok := replayTelemetryDecodeNext(t, raw1)
	if !ok {
		t.Fatalf("page 1 next = null, want cursor: %s", rec1.Body.String())
	}
	if want := replayTelemetryLocalText(base.Add(4 * time.Minute)); nextAt1 != want || nextID1 != 500 {
		t.Errorf("page 1 next = {at:%q, id:%d}, want {at:%q, id:500}", nextAt1, nextID1, want)
	}
	calls := f.log.detailsCalls()
	if len(calls) != 1 || calls[0].limit != 500 || calls[0].after != nil || !calls[0].from.Equal(from) || !calls[0].to.Equal(to) {
		t.Fatalf("page 1 Details calls = %+v, want limit 500, nil after, [from, to)", calls)
	}
	page1Next := string(raw1["next"])

	f.log.reset()
	rec2 := f.get(replayTelemetryTestWithAfter(values, page1Next))
	body2, raw2 := replayTelemetryAssertSuccess(t, rec2)
	if ids := replayTelemetryTestIDs(body2.Records); !reflect.DeepEqual(ids, replayTelemetrySequenceIDs(501, 1000)) {
		t.Fatalf("page 2 IDs = %v, want 501..1000", ids)
	}
	nextAt2, nextID2, ok := replayTelemetryDecodeNext(t, raw2)
	if !ok {
		t.Fatalf("page 2 next = null, want cursor: %s", rec2.Body.String())
	}
	if want := replayTelemetryLocalText(base.Add(9 * time.Minute)); nextAt2 != want || nextID2 != 1000 {
		t.Errorf("page 2 next = {at:%q, id:%d}, want {at:%q, id:1000}", nextAt2, nextID2, want)
	}
	calls = f.log.detailsCalls()
	if len(calls) != 1 || calls[0].limit != 500 || calls[0].after == nil ||
		!calls[0].after.At.Equal(base.Add(4*time.Minute)) || calls[0].after.ID != 500 {
		t.Fatalf("page 2 Details calls = %+v, want limit 500, after {%v, 500}", calls, base.Add(4*time.Minute))
	}
	page2Next := string(raw2["next"])

	f.log.reset()
	rec3 := f.get(replayTelemetryTestWithAfter(values, page2Next))
	body3, raw3 := replayTelemetryAssertSuccess(t, rec3)
	if ids := replayTelemetryTestIDs(body3.Records); !reflect.DeepEqual(ids, replayTelemetrySequenceIDs(1001, 1200)) {
		t.Fatalf("page 3 IDs = %v, want 1001..1200", ids)
	}
	if _, _, ok := replayTelemetryDecodeNext(t, raw3); ok {
		t.Errorf("page 3 next is present, want null: %s", string(raw3["next"]))
	}
	if string(raw3["next"]) != "null" {
		t.Errorf("page 3 raw next = %s, want null", string(raw3["next"]))
	}
	calls = f.log.detailsCalls()
	if len(calls) != 1 || calls[0].limit != 500 || calls[0].after == nil ||
		!calls[0].after.At.Equal(base.Add(9*time.Minute)) || calls[0].after.ID != 1000 {
		t.Fatalf("page 3 Details calls = %+v, want limit 500, after {%v, 1000}", calls, base.Add(9*time.Minute))
	}

	seen := make(map[int64]bool, 1200)
	for _, page := range [][]replayTelemetryBodyRecord{body1.Records, body2.Records, body3.Records} {
		for _, record := range page {
			if seen[record.ID] {
				t.Errorf("record ID %d returned twice", record.ID)
			}
			seen[record.ID] = true
		}
	}
	if len(seen) != 1200 {
		t.Errorf("unique records = %d, want 1200", len(seen))
	}
	for i := int64(1); i <= 1200; i++ {
		if !seen[i] {
			t.Errorf("record ID %d is missing", i)
		}
	}

	t.Run("exactly 500 records has no next", func(t *testing.T) {
		one := newReplayTelemetryFixture(t)
		one.addSession("engineer-2", 4)
		one.telemetry.rawSince = base.Add(-time.Hour)
		one.telemetry.records[4] = append([]telemetry.Record(nil), records[:500]...)
		rec := one.get(replayTelemetryTestRangeValues("engineer-2", from, to))
		body, raw := replayTelemetryAssertSuccess(t, rec)
		if len(body.Records) != 500 {
			t.Errorf("records len = %d, want 500", len(body.Records))
		}
		if _, _, ok := replayTelemetryDecodeNext(t, raw); ok {
			t.Errorf("next is present, want null: %s", string(raw["next"]))
		}
	})
}

func replayTelemetrySequenceIDs(first, last int64) []int64 {
	ids := make([]int64, 0, last-first+1)
	for id := first; id <= last; id++ {
		ids = append(ids, id)
	}
	return ids
}

func TestReplayTelemetryRawSinceTruncation(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)

	t.Run("from before raw_since is truncated", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-3", 5)
		rawSince := base.Add(time.Hour)
		from := base
		to := base.Add(2 * time.Hour)
		f.telemetry.rawSince = rawSince
		f.telemetry.records[5] = []telemetry.Record{
			{ID: 1, Name: "api_request", At: base.Add(30 * time.Minute), Attrs: map[string]any{}},
			{ID: 2, Name: "tool_result", At: base.Add(90 * time.Minute), Attrs: map[string]any{}},
		}
		rec := f.get(replayTelemetryTestRangeValues("engineer-3", from, to))
		body, _ := replayTelemetryAssertSuccess(t, rec)
		if ids := replayTelemetryTestIDs(body.Records); !reflect.DeepEqual(ids, []int64{2}) {
			t.Errorf("record IDs = %v, want [2]", ids)
		}
		calls := f.log.detailsCalls()
		if len(calls) != 1 {
			t.Fatalf("Details calls = %d, want 1", len(calls))
		}
		call := calls[0]
		if !call.from.Equal(rawSince) {
			t.Errorf("Details from = %v, want raw_since %v", call.from, rawSince)
		}
		if !call.to.Equal(to) || call.sessionID != 5 || call.limit != 500 || call.after != nil {
			t.Errorf("Details call = %+v, want session 5, to %v, nil after, limit 500", call, to)
		}
	})

	t.Run("raw_since at or after end skips Details", func(t *testing.T) {
		from := base
		to := base.Add(time.Hour)
		for _, rawSince := range []time.Time{to, to.Add(time.Minute)} {
			f := newReplayTelemetryFixture(t)
			f.addSession("engineer-3", 5)
			f.telemetry.rawSince = rawSince
			f.telemetry.records[5] = []telemetry.Record{
				{ID: 1, Name: "api_request", At: base.Add(10 * time.Minute), Attrs: map[string]any{}},
			}
			rec := f.get(replayTelemetryTestRangeValues("engineer-3", from, to))
			body, raw := replayTelemetryAssertSuccess(t, rec)
			if len(body.Records) != 0 {
				t.Errorf("raw_since %v: records len = %d, want 0", rawSince, len(body.Records))
			}
			if string(raw["records"]) != "[]" || string(raw["next"]) != "null" {
				t.Errorf("raw_since %v: body = %s, want empty records and null next", rawSince, rec.Body.String())
			}
			if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx"}; !reflect.DeepEqual(got, want) {
				t.Errorf("raw_since %v: methods = %v, want %v", rawSince, got, want)
			}
		}
	})

	t.Run("raw_since before from keeps from", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-3", 5)
		from := base
		to := base.Add(time.Hour)
		f.telemetry.rawSince = base.Add(-time.Hour)
		f.telemetry.records[5] = []telemetry.Record{
			{ID: 3, Name: "api_request", At: base.Add(10 * time.Minute), Attrs: map[string]any{}},
		}
		rec := f.get(replayTelemetryTestRangeValues("engineer-3", from, to))
		body, _ := replayTelemetryAssertSuccess(t, rec)
		if ids := replayTelemetryTestIDs(body.Records); !reflect.DeepEqual(ids, []int64{3}) {
			t.Errorf("record IDs = %v, want [3]", ids)
		}
		calls := f.log.detailsCalls()
		if len(calls) != 1 || !calls[0].from.Equal(from) {
			t.Fatalf("Details calls = %+v, want from %v", calls, from)
		}
	})

	t.Run("raw_since inside range still calls Details", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-3", 5)
		from := base
		to := base.Add(time.Hour)
		rawSince := base.Add(30 * time.Minute)
		f.telemetry.rawSince = rawSince
		f.telemetry.records[5] = []telemetry.Record{
			{ID: 4, Name: "api_request", At: base.Add(10 * time.Minute), Attrs: map[string]any{}},
		}
		rec := f.get(replayTelemetryTestRangeValues("engineer-3", from, to))
		body, raw := replayTelemetryAssertSuccess(t, rec)
		if len(body.Records) != 0 || string(raw["records"]) != "[]" {
			t.Errorf("body = %s, want empty records", rec.Body.String())
		}
		calls := f.log.detailsCalls()
		if len(calls) != 1 || !calls[0].from.Equal(rawSince) {
			t.Fatalf("Details calls = %+v, want one call from raw_since %v", calls, rawSince)
		}
	})
}

func TestReplayTelemetryErrors(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	values := replayTelemetryTestRangeValues("engineer-1", from, to)

	t.Run("unknown session", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		rec := f.get(values)
		replayTelemetryAssertProblem(t, rec, http.StatusNotFound, "urn:devflow:unknown-session", "no such session: engineer-1")
		calls := f.log.snapshot()
		if len(calls) != 1 || calls[0].method != "session.ByName" || calls[0].name != "engineer-1" {
			t.Errorf("calls = %+v, want one session.ByName for engineer-1", calls)
		}
	})

	t.Run("ByName internal error", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.session.errByName = apperr.Wrap(apperr.Internal, errors.New("disk io"), "session lookup failed")
		rec := f.get(values)
		replayTelemetryAssertProblem(t, rec, http.StatusInternalServerError, "urn:devflow:internal", "session lookup failed")
		if got, want := f.log.methods(), []string{"session.ByName"}; !reflect.DeepEqual(got, want) {
			t.Errorf("methods = %v, want %v", got, want)
		}
	})

	t.Run("RawSinceTx internal error", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-1", 7)
		f.telemetry.errRawSince = apperr.Wrap(apperr.Internal, errors.New("disk io"), "watermark read failed")
		rec := f.get(values)
		replayTelemetryAssertProblem(t, rec, http.StatusInternalServerError, "urn:devflow:internal", "watermark read failed")
		if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx"}; !reflect.DeepEqual(got, want) {
			t.Errorf("methods = %v, want %v", got, want)
		}
	})

	t.Run("Details internal error", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-1", 7)
		f.telemetry.rawSince = from.Add(-time.Hour)
		f.telemetry.errDetails = apperr.Wrap(apperr.Internal, errors.New("disk io"), "details read failed")
		rec := f.get(values)
		replayTelemetryAssertProblem(t, rec, http.StatusInternalServerError, "urn:devflow:internal", "details read failed")
		if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx", "telemetry.Details"}; !reflect.DeepEqual(got, want) {
			t.Errorf("methods = %v, want %v", got, want)
		}
	})

	t.Run("Details plain error becomes internal", func(t *testing.T) {
		f := newReplayTelemetryFixture(t)
		f.addSession("engineer-1", 7)
		f.telemetry.rawSince = from.Add(-time.Hour)
		f.telemetry.details = func(*gorm.DB, session.SessionID, time.Time, time.Time, *telemetry.Cursor, int) ([]telemetry.Record, *telemetry.Cursor, error) {
			return nil, nil, errors.New("boom")
		}
		rec := f.get(values)
		replayTelemetryAssertProblem(t, rec, http.StatusInternalServerError, "urn:devflow:internal", "Internal service error; the ledger was not changed")
	})
}

func TestReplayTelemetrySingleTransaction(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-1", 9)
	f.telemetry.rawSince = from.Add(-time.Hour)
	f.telemetry.records[9] = []telemetry.Record{
		{ID: 1, Name: "api_request", At: from.Add(10 * time.Minute), Attrs: map[string]any{}},
	}
	rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
	replayTelemetryAssertSuccess(t, rec)
	calls := f.log.snapshot()
	if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx", "telemetry.Details"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("methods = %v, want %v", got, want)
	}
	byName := calls[0]
	rawSince := calls[1]
	details := calls[2]
	if byName.tx == nil || byName.tx == f.db {
		t.Fatalf("ByName tx = %p, want a transaction handle distinct from db %p", byName.tx, f.db)
	}
	if rawSince.tx != byName.tx {
		t.Errorf("RawSinceTx tx = %p, want ByName tx %p", rawSince.tx, byName.tx)
	}
	if details.tx != byName.tx {
		t.Errorf("Details tx = %p, want ByName tx %p", details.tx, byName.tx)
	}
	if _, ok := byName.tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		t.Errorf("ByName tx pool = %T, want a transaction", byName.tx.Statement.ConnPool)
	}
	if writeTx, ok := byName.tx.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && writeTx.IsWriteTransaction() {
		t.Errorf("tx is a write transaction, want read-only")
	}
}

func TestReplayTelemetryNoCache(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	values := replayTelemetryTestRangeValues("engineer-1", from, to)
	f := newReplayTelemetryFixture(t)
	f.addSession("engineer-1", 9)
	f.telemetry.rawSince = from.Add(-time.Hour)
	f.telemetry.records[9] = []telemetry.Record{
		{ID: 1, Name: "api_request", At: from.Add(10 * time.Minute), Attrs: map[string]any{"seq": float64(1)}},
	}
	first, _ := replayTelemetryAssertSuccess(t, f.get(values))
	if len(first.Records) != 1 || first.Records[0].ID != 1 {
		t.Fatalf("first response records = %+v, want ID 1", first.Records)
	}
	firstCalls := f.log.snapshot()
	firstTx := firstCalls[2].tx

	f.log.reset()
	f.telemetry.records[9] = []telemetry.Record{
		{ID: 2, Name: "tool_result", At: from.Add(20 * time.Minute), Attrs: map[string]any{"seq": float64(2)}},
	}
	second, _ := replayTelemetryAssertSuccess(t, f.get(values))
	if len(second.Records) != 1 || second.Records[0].ID != 2 || second.Records[0].Name != "tool_result" {
		t.Fatalf("second response records = %+v, want ID 2 tool_result", second.Records)
	}
	if got, want := f.log.methods(), []string{"session.ByName", "telemetry.RawSinceTx", "telemetry.Details"}; !reflect.DeepEqual(got, want) {
		t.Errorf("second request methods = %v, want %v", got, want)
	}
	secondCalls := f.log.snapshot()
	if secondCalls[2].tx == firstTx {
		t.Errorf("second request reused transaction %p, want a fresh one", firstTx)
	}
}

const replayTelemetrySnapshotTable = "replay_telemetry_snapshot_entries"

func replayTelemetrySnapshotNames(tx *gorm.DB) ([]string, error) {
	var rows []struct{ Name string }
	if err := tx.Raw("SELECT name FROM " + replayTelemetrySnapshotTable + " ORDER BY id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names, nil
}

func TestReplayTelemetryReadSnapshot(t *testing.T) {
	t.Parallel()

	from := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	f := newReplayTelemetryFixture(t)
	if err := f.db.Exec("CREATE TABLE " + replayTelemetrySnapshotTable + " (id INTEGER PRIMARY KEY, name TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create snapshot table: %v", err)
	}
	if err := f.db.Exec("INSERT INTO "+replayTelemetrySnapshotTable+" (id, name) VALUES (1, ?)", "before/repo").Error; err != nil {
		t.Fatalf("insert initial snapshot row: %v", err)
	}
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)

	var beforeNames, afterNames []string
	var writeErr error
	f.session.lookup = func(tx *gorm.DB, name string) (session.Session, error) {
		var readErr error
		beforeNames, readErr = replayTelemetrySnapshotNames(tx)
		if readErr != nil {
			return session.Session{}, readErr
		}
		writeErr = f.db.Exec("INSERT INTO "+replayTelemetrySnapshotTable+" (id, name) VALUES (2, ?)", "after/repo").Error
		return session.Session{ID: 9, Name: name}, nil
	}
	f.telemetry.rawSince = from.Add(-time.Hour)
	f.telemetry.details = func(tx *gorm.DB, _ session.SessionID, _ time.Time, _ time.Time, _ *telemetry.Cursor, _ int) ([]telemetry.Record, *telemetry.Cursor, error) {
		var readErr error
		afterNames, readErr = replayTelemetrySnapshotNames(tx)
		if readErr != nil {
			return nil, nil, readErr
		}
		return []telemetry.Record{{
			ID:    1,
			Name:  "api_request",
			At:    from.Add(10 * time.Minute),
			Attrs: map[string]any{"names": strings.Join(afterNames, ",")},
		}}, nil, nil
	}
	rec := f.get(replayTelemetryTestRangeValues("engineer-1", from, to))
	body, _ := replayTelemetryAssertSuccess(t, rec)
	if writeErr != nil {
		t.Fatalf("concurrent write during read transaction: %v", writeErr)
	}
	if want := []string{"before/repo"}; !reflect.DeepEqual(beforeNames, want) {
		t.Errorf("first read saw %v, want %v", beforeNames, want)
	}
	if want := []string{"before/repo"}; !reflect.DeepEqual(afterNames, want) {
		t.Errorf("later read in same transaction saw %v, want %v", afterNames, want)
	}
	if len(body.Records) != 1 || body.Records[0].Attrs["names"] != "before/repo" {
		t.Errorf("records = %+v, want snapshot names before/repo", body.Records)
	}
	calls := f.log.snapshot()
	if len(calls) != 3 || calls[0].tx == nil || calls[2].tx != calls[0].tx {
		t.Errorf("calls = %+v, want ByName and Details on the same transaction", calls)
	}
	stored, err := replayTelemetrySnapshotNames(f.db)
	if err != nil {
		t.Fatalf("read snapshot rows after request: %v", err)
	}
	if want := []string{"before/repo", "after/repo"}; !reflect.DeepEqual(stored, want) {
		t.Errorf("stored rows = %v, want %v", stored, want)
	}
}
