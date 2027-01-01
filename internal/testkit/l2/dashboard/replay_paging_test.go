package dashboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	replayPagingReplayPath    = "/api/v1/replay"
	replayPagingTelemetryPath = "/api/v1/replay/telemetry"
	replayPagingPageBytes     = 1 << 20
	replayPagingEventCap      = 2000
	replayPagingSessionCap    = 20
	replayPagingDetailsCap    = 500
)

var (
	replayPagingFirstPageKeys = []string{
		"now", "from", "to", "projects", "bucket_seconds", "raw_since", "items", "initial",
		"events", "next", "waits", "pendings", "decisions", "anomalies", "gaps",
		"sessions", "sessions_next", "drops",
	}
	replayPagingEventPageKeys   = []string{"now", "from", "to", "events", "next"}
	replayPagingSessionPageKeys = []string{"now", "from", "to", "sessions", "sessions_next"}
	replayPagingDetailsKeys     = []string{"records", "next"}
)

type replayPagingItemView struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type replayPagingCause struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Text    string `json:"text"`
	Deleted bool   `json:"deleted"`
}

type replayPagingEvent struct {
	ID          int64                `json:"id"`
	At          time.Time            `json:"at"`
	OccurredAt  *time.Time           `json:"occurred_at"`
	DisplayAt   time.Time            `json:"display_at"`
	By          string               `json:"by"`
	Item        replayPagingItemView `json:"item"`
	Event       string               `json:"event"`
	Commit      string               `json:"commit"`
	Note        string               `json:"note"`
	Reason      string               `json:"reason"`
	Causes      []replayPagingCause  `json:"causes"`
	CorrectedAt *time.Time           `json:"corrected_at"`
	Backfilled  bool                 `json:"backfilled"`
}

type replayPagingEventCursor struct {
	DisplayAt time.Time `json:"display_at"`
	ID        int64     `json:"id"`
}

type replayPagingSession struct {
	Session string            `json:"session"`
	Buckets []json.RawMessage `json:"buckets"`
	Days    []json.RawMessage `json:"days"`
}

type replayPagingFirstPage struct {
	Now           time.Time                `json:"now"`
	From          time.Time                `json:"from"`
	To            time.Time                `json:"to"`
	Projects      []string                 `json:"projects"`
	BucketSeconds int                      `json:"bucket_seconds"`
	RawSince      time.Time                `json:"raw_since"`
	Items         json.RawMessage          `json:"items"`
	Initial       json.RawMessage          `json:"initial"`
	Events        []replayPagingEvent      `json:"events"`
	Next          *replayPagingEventCursor `json:"next"`
	Waits         json.RawMessage          `json:"waits"`
	Pendings      json.RawMessage          `json:"pendings"`
	Decisions     json.RawMessage          `json:"decisions"`
	Anomalies     json.RawMessage          `json:"anomalies"`
	Gaps          json.RawMessage          `json:"gaps"`
	Sessions      []replayPagingSession    `json:"sessions"`
	SessionsNext  *string                  `json:"sessions_next"`
	Drops         json.RawMessage          `json:"drops"`
}

type replayPagingEventPage struct {
	Now    time.Time                `json:"now"`
	From   time.Time                `json:"from"`
	To     time.Time                `json:"to"`
	Events []replayPagingEvent      `json:"events"`
	Next   *replayPagingEventCursor `json:"next"`
}

type replayPagingSessionPage struct {
	Now          time.Time             `json:"now"`
	From         time.Time             `json:"from"`
	To           time.Time             `json:"to"`
	Sessions     []replayPagingSession `json:"sessions"`
	SessionsNext *string               `json:"sessions_next"`
}

type replayPagingDetailCursor struct {
	At time.Time `json:"at"`
	ID int64     `json:"id"`
}

type replayPagingDetailRecord struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	At    time.Time      `json:"at"`
	Attrs map[string]any `json:"attrs"`
}

type replayPagingDetailPage struct {
	Records []replayPagingDetailRecord `json:"records"`
	Next    *replayPagingDetailCursor  `json:"next"`
}

type replayPagingProblem struct {
	Type     string          `json:"type"`
	Title    string          `json:"title"`
	Status   int             `json:"status"`
	Detail   string          `json:"detail"`
	Projects json.RawMessage `json:"projects"`
}

type replayPagingEventInsert struct {
	ItemID     int64      `gorm:"column:item_id"`
	Position   int        `gorm:"column:position"`
	At         time.Time  `gorm:"column:at"`
	OccurredAt *time.Time `gorm:"column:occurred_at"`
	By         int64      `gorm:"column:by"`
	Event      string     `gorm:"column:event"`
	Note       string     `gorm:"column:note"`
	Reason     string     `gorm:"column:reason"`
}

type replayPagingTelemetryRun struct {
	ID              int64     `gorm:"column:id;primaryKey;autoIncrement"`
	SessionID       int64     `gorm:"column:session_id"`
	FirstReceivedAt time.Time `gorm:"column:first_received_at"`
	LastReceivedAt  time.Time `gorm:"column:last_received_at"`
}

func (replayPagingTelemetryRun) TableName() string { return "telemetry_runs" }

type replayPagingTelemetryEventInsert struct {
	RunID      int64     `gorm:"column:run_id"`
	SessionID  int64     `gorm:"column:session_id"`
	Name       string    `gorm:"column:name"`
	Sequence   int64     `gorm:"column:sequence"`
	At         time.Time `gorm:"column:at"`
	ReceivedAt time.Time `gorm:"column:received_at"`
	Attrs      string    `gorm:"column:attrs"`
}

func (replayPagingTelemetryEventInsert) TableName() string { return "telemetry_events" }

type replayPagingTelemetryPointInsert struct {
	RunID     int64     `gorm:"column:run_id"`
	SessionID int64     `gorm:"column:session_id"`
	Metric    string    `gorm:"column:metric"`
	StartAt   time.Time `gorm:"column:start_at"`
	At        time.Time `gorm:"column:at"`
	Value     float64   `gorm:"column:value"`
	Attrs     string    `gorm:"column:attrs"`
	AttrsHash string    `gorm:"column:attrs_hash"`
}

func (replayPagingTelemetryPointInsert) TableName() string { return "telemetry_points" }

func replayPagingHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func replayPagingGet(t *testing.T, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", rawURL, err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", rawURL, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing GET %s: %v", rawURL, closeErr)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET %s Cache-Control = %q, want no-store", rawURL, got)
	}
	return response.StatusCode, response.Header.Clone(), body
}

func replayPagingURL(baseURL, path string, params url.Values) string {
	if len(params) == 0 {
		return baseURL + path
	}
	return baseURL + path + "?" + params.Encode()
}

func replayPagingGetJSON(t *testing.T, rawURL string, out any) map[string]json.RawMessage {
	t.Helper()
	status, header, body := replayPagingGet(t, rawURL)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200: %s", rawURL, status, body)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET %s Content-Type = %q, want application/json", rawURL, got)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decoding GET %s response %s: %v", rawURL, body, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("GET %s response has trailing content: %s", rawURL, body)
	}
	return replayPagingDecodeObject(t, body)
}

func replayPagingDecodeObject(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decoding JSON object %s: %v", body, err)
	}
	return raw
}

func replayPagingRequireKeys(t *testing.T, raw map[string]json.RawMessage, keys ...string) {
	t.Helper()
	if len(raw) != len(keys) {
		got := make([]string, 0, len(raw))
		for key := range raw {
			got = append(got, key)
		}
		t.Fatalf("response keys = %v, want %v", got, keys)
	}
	for _, key := range keys {
		if _, ok := raw[key]; !ok {
			t.Errorf("response is missing key %q", key)
		}
	}
}

func replayPagingRawArray(t *testing.T, raw map[string]json.RawMessage, key string) []json.RawMessage {
	t.Helper()
	value, ok := raw[key]
	if !ok {
		t.Fatalf("response has no %q field", key)
	}
	if string(value) == "null" {
		t.Fatalf("response field %q is null, want array", key)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(value, &items); err != nil {
		t.Fatalf("decoding %q array %s: %v", key, value, err)
	}
	return items
}

func replayPagingRawBytes(t *testing.T, raw map[string]json.RawMessage, key string) int {
	t.Helper()
	value, ok := raw[key]
	if !ok {
		t.Fatalf("response has no %q field", key)
	}
	if string(value) == "null" {
		t.Fatalf("response field %q is null, want array", key)
	}
	return len(value)
}

func replayPagingQueryValue(t *testing.T, raw map[string]json.RawMessage, key string) string {
	t.Helper()
	value, ok := raw[key]
	if !ok {
		t.Fatalf("response has no %q field", key)
	}
	if string(value) == "null" {
		t.Fatalf("response field %q is null, want cursor", key)
	}
	return string(value)
}

func replayPagingCreateUnit(t *testing.T, s *testkit.FakeSession, title string) int64 {
	t.Helper()
	var out dataCreateOutput
	dataDoJSON(t, s, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "unit", "title": title}},
	}, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create returned %+v, want one unit with an ID", out)
	}
	return out.Items[0].ID
}

func replayPagingSessionID(t *testing.T, h *testkit.Harness, name string) int64 {
	t.Helper()
	var id int64
	if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil {
		t.Fatalf("looking up session %q: %v", name, err)
	}
	if id == 0 {
		t.Fatalf("session %q has no ID", name)
	}
	return id
}

func replayPagingSeedEvents(t *testing.T, h *testkit.Harness, itemID, sessionID int64, firstAt time.Time, step time.Duration, reasons []string) {
	t.Helper()
	var maxPosition int
	if err := h.DB().Raw(`SELECT COALESCE(MAX(position), 0) FROM events WHERE item_id = ?`, itemID).Scan(&maxPosition).Error; err != nil {
		t.Fatalf("reading max event position for item %d: %v", itemID, err)
	}
	rows := make([]replayPagingEventInsert, len(reasons))
	for i, reason := range reasons {
		at := firstAt.Add(time.Duration(i) * step)
		occurred := at.Add(-500 * time.Millisecond)
		rows[i] = replayPagingEventInsert{
			ItemID:     itemID,
			Position:   maxPosition + 1 + i,
			At:         at,
			OccurredAt: &occurred,
			By:         sessionID,
			Event:      "started",
			Note:       "",
			Reason:     reason,
		}
	}
	if err := h.DB().Table("events").CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("seeding %d events: %v", len(rows), err)
	}
}

func replayPagingReplayParams(project string, from, to time.Time, extra url.Values) url.Values {
	params := url.Values{}
	if project != "" {
		params.Set("project", project)
	}
	if !from.IsZero() {
		params.Set("from", from.Format(time.RFC3339))
	}
	if !to.IsZero() {
		params.Set("to", to.Format(time.RFC3339))
	}
	for key, values := range extra {
		for _, value := range values {
			params.Set(key, value)
		}
	}
	return params
}

func replayPagingCollectEventIDs(t *testing.T, events []replayPagingEvent, seen map[int64]bool, ordered *[]int64, what string) {
	t.Helper()
	for _, event := range events {
		if seen[event.ID] {
			t.Errorf("%s: event %d returned twice", what, event.ID)
		}
		seen[event.ID] = true
		*ordered = append(*ordered, event.ID)
	}
}

// TestReplayPagingEventLimits checks the 2000-event cap, the 1 MiB serialized
// page cap with continuation, the single oversized event exception and the
// response fields of the first and continuation pages.
func TestReplayPagingEventLimits(t *testing.T) {
	t.Run("two thousand events and continuation", func(t *testing.T) {
		h := replayPagingHarness(t, dataApp)
		base := h.Clock().Now()
		session := h.Session(dataApp, "engineer-1")
		h.Settle()
		item := replayPagingCreateUnit(t, session, "event cap unit")
		sessionID := replayPagingSessionID(t, h, "engineer-1")
		from := base.Add(time.Second)
		to := base.Add(2 * time.Hour)
		reasons := make([]string, replayPagingEventCap+1)
		for i := range reasons {
			reasons[i] = "n"
		}
		replayPagingSeedEvents(t, h, item, sessionID, base.Add(2*time.Second), time.Second, reasons)

		params := replayPagingReplayParams(dataApp, from, to, nil)
		var first replayPagingFirstPage
		rawFirst := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, params), &first)
		replayPagingRequireKeys(t, rawFirst, replayPagingFirstPageKeys...)
		if len(first.Events) != replayPagingEventCap {
			t.Fatalf("first page events = %d, want %d", len(first.Events), replayPagingEventCap)
		}
		if first.Next == nil {
			t.Fatal("first page next = nil, want cursor")
		}
		last := first.Events[len(first.Events)-1]
		if first.Next.ID != last.ID {
			t.Errorf("next id = %d, want last event id %d", first.Next.ID, last.ID)
		}
		if !first.Next.DisplayAt.Equal(last.DisplayAt) {
			t.Errorf("next display_at = %s, want %s", first.Next.DisplayAt, last.DisplayAt)
		}
		if last.OccurredAt == nil || !last.DisplayAt.Equal(*last.OccurredAt) || last.DisplayAt.Equal(last.At) {
			t.Errorf("last event occurred_at=%v display_at=%s at=%s, want display_at from occurred_at", last.OccurredAt, last.DisplayAt, last.At)
		}
		if !first.Next.DisplayAt.Equal(*last.OccurredAt) {
			t.Errorf("next display_at = %s, want occurred_at %s", first.Next.DisplayAt, *last.OccurredAt)
		}
		eventRaw := replayPagingRawArray(t, rawFirst, "events")
		if bytes := replayPagingRawBytes(t, rawFirst, "events"); bytes > replayPagingPageBytes {
			t.Errorf("first events array = %d bytes, want at most %d", bytes, replayPagingPageBytes)
		}
		if len(eventRaw) != replayPagingEventCap {
			t.Errorf("first raw events = %d, want %d", len(eventRaw), replayPagingEventCap)
		}

		continuation := replayPagingReplayParams(dataApp, from, to, url.Values{"after": {replayPagingQueryValue(t, rawFirst, "next")}})
		var second replayPagingEventPage
		rawSecond := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, continuation), &second)
		replayPagingRequireKeys(t, rawSecond, replayPagingEventPageKeys...)
		if len(second.Events) != 1 {
			t.Fatalf("second page events = %d, want 1", len(second.Events))
		}
		if second.Next != nil {
			t.Errorf("second page next = %+v, want nil", second.Next)
		}

		seen := make(map[int64]bool, replayPagingEventCap+1)
		ordered := make([]int64, 0, replayPagingEventCap+1)
		replayPagingCollectEventIDs(t, first.Events, seen, &ordered, "first page")
		replayPagingCollectEventIDs(t, second.Events, seen, &ordered, "second page")
		if len(seen) != replayPagingEventCap+1 {
			t.Errorf("unique events = %d, want %d", len(seen), replayPagingEventCap+1)
		}
		for i := 1; i < len(ordered); i++ {
			if ordered[i] <= ordered[i-1] {
				t.Fatalf("event IDs are not strictly increasing at %d: %d after %d", i, ordered[i], ordered[i-1])
			}
		}
	})

	t.Run("one MiB page cap and continuation", func(t *testing.T) {
		h := replayPagingHarness(t, dataApp)
		base := h.Clock().Now()
		session := h.Session(dataApp, "engineer-1")
		h.Settle()
		item := replayPagingCreateUnit(t, session, "event bytes unit")
		sessionID := replayPagingSessionID(t, h, "engineer-1")
		from := base.Add(time.Second)
		to := base.Add(2 * time.Hour)
		const count = 2000
		reasons := make([]string, count)
		longReason := strings.Repeat("x", 2000)
		for i := range reasons {
			reasons[i] = longReason
		}
		replayPagingSeedEvents(t, h, item, sessionID, base.Add(2*time.Second), time.Second, reasons)

		params := replayPagingReplayParams(dataApp, from, to, nil)
		var first replayPagingFirstPage
		rawFirst := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, params), &first)
		replayPagingRequireKeys(t, rawFirst, replayPagingFirstPageKeys...)
		if len(first.Events) == 0 || len(first.Events) >= count {
			t.Fatalf("first page events = %d, want between 1 and %d", len(first.Events), count-1)
		}
		if first.Next == nil {
			t.Fatal("first page next = nil, want cursor")
		}
		firstBytes := replayPagingRawBytes(t, rawFirst, "events")
		if firstBytes > replayPagingPageBytes {
			t.Fatalf("first events array = %d bytes, want at most %d", firstBytes, replayPagingPageBytes)
		}
		if firstBytes <= replayPagingPageBytes-4096 {
			t.Fatalf("first events array = %d bytes, want a full page close to %d", firstBytes, replayPagingPageBytes)
		}

		seen := make(map[int64]bool, count)
		ordered := make([]int64, 0, count)
		replayPagingCollectEventIDs(t, first.Events, seen, &ordered, "first page")
		totalPages := 1
		next := first.Next
		after := replayPagingQueryValue(t, rawFirst, "next")
		for next != nil {
			continuation := replayPagingReplayParams(dataApp, from, to, url.Values{"after": {after}})
			var page replayPagingEventPage
			rawPage := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, continuation), &page)
			replayPagingRequireKeys(t, rawPage, replayPagingEventPageKeys...)
			pageRaw := replayPagingRawArray(t, rawPage, "events")
			if pageBytes := replayPagingRawBytes(t, rawPage, "events"); pageBytes > replayPagingPageBytes {
				t.Fatalf("continuation page %d events array = %d bytes, want at most %d", totalPages+1, pageBytes, replayPagingPageBytes)
			}
			if len(page.Events) == 0 {
				t.Fatalf("continuation page %d has no events", totalPages+1)
			}
			if totalPages == 1 {
				if firstBytes+1+len(pageRaw[0]) <= replayPagingPageBytes {
					t.Fatalf("first page %d bytes plus next event %d bytes fits in %d, want overflow",
						firstBytes, len(pageRaw[0]), replayPagingPageBytes)
				}
			}
			replayPagingCollectEventIDs(t, page.Events, seen, &ordered, fmt.Sprintf("page %d", totalPages+1))
			totalPages++
			next = page.Next
			if next != nil {
				after = replayPagingQueryValue(t, rawPage, "next")
			}
		}
		if len(seen) != count {
			t.Fatalf("unique events = %d, want %d", len(seen), count)
		}
		for i := 1; i < len(ordered); i++ {
			if ordered[i] <= ordered[i-1] {
				t.Fatalf("event IDs are not strictly increasing at %d: %d after %d", i, ordered[i], ordered[i-1])
			}
		}
	})

	t.Run("oversized event is the whole page", func(t *testing.T) {
		h := replayPagingHarness(t, dataApp)
		base := h.Clock().Now()
		session := h.Session(dataApp, "engineer-1")
		h.Settle()
		item := replayPagingCreateUnit(t, session, "oversized unit")
		sessionID := replayPagingSessionID(t, h, "engineer-1")
		from := base.Add(time.Second)
		to := base.Add(2 * time.Hour)
		huge := strings.Repeat("x", replayPagingPageBytes+4096)
		replayPagingSeedEvents(t, h, item, sessionID, base.Add(2*time.Second), time.Second, []string{huge, "small"})

		params := replayPagingReplayParams(dataApp, from, to, nil)
		var first replayPagingFirstPage
		rawFirst := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, params), &first)
		replayPagingRequireKeys(t, rawFirst, replayPagingFirstPageKeys...)
		if len(first.Events) != 1 {
			t.Fatalf("first page events = %d, want only the oversized event", len(first.Events))
		}
		big := first.Events[0]
		if big.Reason != huge {
			t.Fatalf("first page event reason length = %d, want %d", len(big.Reason), len(huge))
		}
		if first.Next == nil || first.Next.ID != big.ID {
			t.Fatalf("first page next = %+v, want cursor for event %d", first.Next, big.ID)
		}
		if eventBytes := replayPagingRawBytes(t, rawFirst, "events"); eventBytes <= replayPagingPageBytes {
			t.Errorf("oversized events array = %d bytes, want more than %d", eventBytes, replayPagingPageBytes)
		}

		continuation := replayPagingReplayParams(dataApp, from, to, url.Values{"after": {replayPagingQueryValue(t, rawFirst, "next")}})
		var second replayPagingEventPage
		rawSecond := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, continuation), &second)
		replayPagingRequireKeys(t, rawSecond, replayPagingEventPageKeys...)
		if len(second.Events) != 1 || second.Events[0].Reason != "small" || second.Next != nil {
			t.Fatalf("second page = %+v, want only the small event and no next", second)
		}
	})
}

func replayPagingTelemetryHash(attrs string) string {
	sum := sha256.Sum256([]byte(attrs))
	return hex.EncodeToString(sum[:])
}

func replayPagingSeedHugeTelemetry(t *testing.T, h *testkit.Harness, sessionID int64, from time.Time, buckets int, receivedAt time.Time) {
	t.Helper()
	run := replayPagingTelemetryRun{SessionID: sessionID, FirstReceivedAt: receivedAt, LastReceivedAt: receivedAt}
	if err := h.DB().Create(&run).Error; err != nil {
		t.Fatalf("creating telemetry run for session %d: %v", sessionID, err)
	}
	const (
		requestAttrs = `{"input_tokens":9000000000000000000,"output_tokens":9000000000000000000,"cache_read_tokens":9000000000000000000,"cache_creation_tokens":1000000000000000000}`
		emptyAttrs   = `{}`
		toolAttrs    = `{"success":false}`
		activeMetric = "claude_code.active_time.total"
	)
	events := make([]replayPagingTelemetryEventInsert, 0, buckets*5)
	points := make([]replayPagingTelemetryPointInsert, 0, buckets)
	sequence := int64(0)
	for i := 0; i < buckets; i++ {
		at := from.Add(time.Duration(i)*time.Minute + 30*time.Second)
		for _, item := range []struct {
			name  string
			attrs string
		}{
			{"api_request", requestAttrs},
			{"api_error", emptyAttrs},
			{"tool_result", toolAttrs},
			{"compaction", emptyAttrs},
			{"subagent_completed", emptyAttrs},
		} {
			sequence++
			events = append(events, replayPagingTelemetryEventInsert{
				RunID: run.ID, SessionID: sessionID, Name: item.name, Sequence: sequence,
				At: at, ReceivedAt: receivedAt, Attrs: item.attrs,
			})
		}
		points = append(points, replayPagingTelemetryPointInsert{
			RunID: run.ID, SessionID: sessionID, Metric: activeMetric,
			StartAt: at, At: at, Value: 1.7976931348623157e308,
			Attrs: emptyAttrs, AttrsHash: replayPagingTelemetryHash(emptyAttrs),
		})
	}
	if err := h.DB().Transaction(func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(&events, 500).Error; err != nil {
			return err
		}
		if err := tx.CreateInBatches(&points, 500).Error; err != nil {
			return err
		}
		return telemetry.RebuildReplayMinutes(tx)
	}); err != nil {
		t.Fatalf("seeding huge telemetry for session %d: %v", sessionID, err)
	}
}

// TestReplayPagingSessionLimits checks the 20-session cap, the 1 MiB serialized
// sessions page cap, sessions_after continuation and the continuation fields.
func TestReplayPagingSessionLimits(t *testing.T) {
	h := replayPagingHarness(t, dataApp)
	base := h.Clock().Now()
	const sessionCount = 25
	sessions := make([]*testkit.FakeSession, sessionCount)
	names := make([]string, sessionCount)
	for i := range sessions {
		names[i] = fmt.Sprintf("session-%02d", i+1)
		sessions[i] = h.Session(dataApp, names[i])
	}
	h.Settle()
	for i, session := range sessions {
		replayPagingCreateUnit(t, session, fmt.Sprintf("paging unit %02d", i+1))
	}
	h.Settle()

	from := base.Add(-23 * time.Hour)
	to := base.Add(time.Hour)
	for i := 0; i < 3; i++ {
		sessionID := replayPagingSessionID(t, h, names[i])
		buckets := 1440
		if i == 2 {
			buckets = 350
		}
		replayPagingSeedHugeTelemetry(t, h, sessionID, from, buckets, base)
	}

	params := replayPagingReplayParams(dataApp, from, to, nil)
	var first replayPagingFirstPage
	rawFirst := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, params), &first)
	replayPagingRequireKeys(t, rawFirst, replayPagingFirstPageKeys...)
	if first.BucketSeconds != 60 {
		t.Errorf("bucket_seconds = %d, want 60", first.BucketSeconds)
	}
	if len(first.Sessions) != 2 {
		t.Fatalf("first page sessions = %d, want 2 (1 MiB cap before the third session)", len(first.Sessions))
	}
	if first.Sessions[0].Session != names[0] || first.Sessions[1].Session != names[1] {
		t.Errorf("first page sessions = %s, %s, want %s, %s",
			first.Sessions[0].Session, first.Sessions[1].Session, names[0], names[1])
	}
	if first.SessionsNext == nil || *first.SessionsNext != names[2] {
		t.Fatalf("first page sessions_next = %v, want %s", first.SessionsNext, names[2])
	}
	firstBytes := replayPagingRawBytes(t, rawFirst, "sessions")
	if firstBytes > replayPagingPageBytes {
		t.Fatalf("first sessions array = %d bytes, want at most %d", firstBytes, replayPagingPageBytes)
	}
	if len(first.Sessions[0].Buckets) != 1440 {
		t.Errorf("first session buckets = %d, want 1440", len(first.Sessions[0].Buckets))
	}

	secondParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {*first.SessionsNext}})
	var second replayPagingSessionPage
	rawSecond := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, secondParams), &second)
	replayPagingRequireKeys(t, rawSecond, replayPagingSessionPageKeys...)
	if len(second.Sessions) != replayPagingSessionCap {
		t.Fatalf("second page sessions = %d, want %d", len(second.Sessions), replayPagingSessionCap)
	}
	if second.Sessions[0].Session != names[2] || second.Sessions[len(second.Sessions)-1].Session != names[21] {
		t.Errorf("second page sessions span %s..%s, want %s..%s",
			second.Sessions[0].Session, second.Sessions[len(second.Sessions)-1].Session, names[2], names[21])
	}
	if second.SessionsNext == nil || *second.SessionsNext != names[22] {
		t.Fatalf("second page sessions_next = %v, want %s", second.SessionsNext, names[22])
	}
	secondRaw := replayPagingRawArray(t, rawSecond, "sessions")
	if secondBytes := replayPagingRawBytes(t, rawSecond, "sessions"); secondBytes > replayPagingPageBytes {
		t.Fatalf("second sessions array = %d bytes, want at most %d", secondBytes, replayPagingPageBytes)
	}
	if firstBytes+1+len(secondRaw[0]) <= replayPagingPageBytes {
		t.Fatalf("first page %d bytes plus next session %d bytes fits in %d, want overflow",
			firstBytes, len(secondRaw[0]), replayPagingPageBytes)
	}

	thirdParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {*second.SessionsNext}})
	var third replayPagingSessionPage
	rawThird := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, thirdParams), &third)
	replayPagingRequireKeys(t, rawThird, replayPagingSessionPageKeys...)
	if len(third.Sessions) != 3 || third.SessionsNext != nil {
		t.Fatalf("third page sessions = %d next = %v, want 3 and nil", len(third.Sessions), third.SessionsNext)
	}
	seen := make(map[string]bool, sessionCount)
	ordered := make([]string, 0, sessionCount)
	for pageIndex, page := range [][]replayPagingSession{first.Sessions, second.Sessions, third.Sessions} {
		for _, view := range page {
			if seen[view.Session] {
				t.Errorf("page %d: session %q returned twice", pageIndex+1, view.Session)
			}
			seen[view.Session] = true
			ordered = append(ordered, view.Session)
		}
	}
	if len(ordered) != sessionCount {
		t.Fatalf("unique sessions = %d, want %d", len(ordered), sessionCount)
	}
	for i, name := range ordered {
		if name != names[i] {
			t.Fatalf("session %d = %q, want %q (collection %v)", i, name, names[i], ordered)
		}
	}

	exactTwentyParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {names[5]}})
	var exactTwenty replayPagingSessionPage
	replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, exactTwentyParams), &exactTwenty)
	if len(exactTwenty.Sessions) != replayPagingSessionCap {
		t.Fatalf("sessions_after %s returned %d sessions, want %d", names[5], len(exactTwenty.Sessions), replayPagingSessionCap)
	}
	if exactTwenty.Sessions[0].Session != names[5] || exactTwenty.Sessions[len(exactTwenty.Sessions)-1].Session != names[len(names)-1] {
		t.Errorf("exact-20 sessions span %s..%s, want %s..%s",
			exactTwenty.Sessions[0].Session, exactTwenty.Sessions[len(exactTwenty.Sessions)-1].Session,
			names[5], names[len(names)-1])
	}
	if exactTwenty.SessionsNext != nil {
		t.Errorf("exact-20 sessions_next = %v, want nil", *exactTwenty.SessionsNext)
	}

	middleParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {"session-13x"}})
	var middle replayPagingSessionPage
	replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, middleParams), &middle)
	wantMiddle := names[13:]
	if len(middle.Sessions) != len(wantMiddle) {
		t.Fatalf("sessions_after session-13x returned %d sessions, want %d", len(middle.Sessions), len(wantMiddle))
	}
	for i, name := range wantMiddle {
		if middle.Sessions[i].Session != name {
			t.Errorf("middle sessions[%d] = %q, want %q", i, middle.Sessions[i].Session, name)
		}
	}
	if middle.SessionsNext != nil {
		t.Errorf("middle sessions_next = %v, want nil", *middle.SessionsNext)
	}

	beyondParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {"zzz"}})
	var beyond replayPagingSessionPage
	rawBeyond := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingReplayPath, beyondParams), &beyond)
	if len(beyond.Sessions) != 0 || beyond.SessionsNext != nil {
		t.Errorf("sessions_after zzz = %+v, want empty sessions and nil next", beyond)
	}
	if sessions := replayPagingRawArray(t, rawBeyond, "sessions"); len(sessions) != 0 {
		t.Errorf("sessions_after zzz raw sessions = %d entries, want 0", len(sessions))
	}
}

// TestReplayPagingSessionContinuationSkipsExcludedWaitSession checks that a
// session continuation page does not resolve waits.WaitedSession, which is
// neither output nor a candidate source.
func TestReplayPagingSessionContinuationSkipsExcludedWaitSession(t *testing.T) {
	h := replayPagingHarness(t, dataApp)
	base := h.Clock().Now()
	alice := h.Session(dataApp, "alice")
	bob := h.Session(dataApp, "bob")
	h.Settle()
	replayPagingCreateUnit(t, alice, "alice session continuation unit")
	replayPagingCreateUnit(t, bob, "bob session continuation unit")
	h.Settle()
	var projectID int64
	if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, dataApp).Scan(&projectID).Error; err != nil || projectID == 0 {
		t.Fatalf("reading project id = %d, err %v", projectID, err)
	}
	aliceID := replayPagingSessionID(t, h, "alice")
	if err := h.DB().Exec(
		`INSERT INTO waits (project_id, item_id, kind, waited_session_id, reason, started_at, started_by)
		 VALUES (?, NULL, 'answer', 999999, 'missing waited session', ?, ?)`,
		projectID, base.UTC(), aliceID,
	).Error; err != nil {
		t.Fatalf("inserting wait with missing waited session: %v", err)
	}
	from := base.Add(-time.Hour)
	to := base.Add(time.Hour)
	firstParams := replayPagingReplayParams(dataApp, from, to, nil)
	firstStatus, _, firstBody := replayPagingGet(t, replayPagingURL(h.URL(), replayPagingReplayPath, firstParams))
	if firstStatus != http.StatusInternalServerError {
		t.Fatalf("first page status = %d, want 500 for missing waited session in waits[]: %s", firstStatus, firstBody)
	}
	continuationParams := replayPagingReplayParams(dataApp, from, to, url.Values{"sessions_after": {"alice"}})
	status, _, body := replayPagingGet(t, replayPagingURL(h.URL(), replayPagingReplayPath, continuationParams))
	if status != http.StatusOK {
		t.Fatalf("session continuation status = %d, want 200: %s", status, body)
	}
	var page replayPagingSessionPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decoding session continuation %s: %v", body, err)
	}
	if len(page.Sessions) != 2 || page.Sessions[0].Session != "alice" || page.Sessions[1].Session != "bob" || page.SessionsNext != nil {
		t.Errorf("session continuation = %+v, want alice and bob with no next", page)
	}
}

func replayPagingAnyString(value string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: value}}
}

func replayPagingAnyInt(value int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: value}}
}

func replayPagingAnyBool(value bool) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_BoolValue{BoolValue: value}}
}

func replayPagingLogRecord(name string, sequence int64, at time.Time, attrs map[string]*commonv1.AnyValue) *logsv1.LogRecord {
	all := make([]*commonv1.KeyValue, 0, len(attrs)+3)
	all = append(all,
		&commonv1.KeyValue{Key: "event.name", Value: replayPagingAnyString(name)},
		&commonv1.KeyValue{Key: "event.sequence", Value: replayPagingAnyInt(sequence)},
		&commonv1.KeyValue{Key: "event.timestamp", Value: replayPagingAnyString(at.UTC().Format(time.RFC3339Nano))},
	)
	for key, value := range attrs {
		all = append(all, &commonv1.KeyValue{Key: key, Value: value})
	}
	return &logsv1.LogRecord{
		TimeUnixNano: uint64(at.UTC().UnixNano()),
		Attributes:   all,
	}
}

func replayPagingExport(t *testing.T, s *testkit.FakeSession, signal string, body []byte) {
	t.Helper()
	result := s.Export(signal, body, false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("telemetry %s export = %+v, want 200 without partial success", signal, result)
	}
}

func replayPagingDrainTelemetry(t *testing.T, h *testkit.Harness, sessionID int64, wantEvents, wantPoints int64) {
	t.Helper()
	h.Settle()
	h.Clock().Advance(5 * time.Second)
	h.Settle()
	for attempt := 0; attempt < 40; attempt++ {
		var events, points int64
		if err := h.DB().Table("telemetry_events").Where("session_id = ?", sessionID).Count(&events).Error; err != nil {
			t.Fatalf("counting telemetry events: %v", err)
		}
		if err := h.DB().Table("telemetry_points").Where("session_id = ?", sessionID).Count(&points).Error; err != nil {
			t.Fatalf("counting telemetry points: %v", err)
		}
		if events >= wantEvents && points >= wantPoints {
			return
		}
		h.Clock().Advance(100 * time.Millisecond)
		h.Settle()
	}
	t.Fatalf("telemetry did not drain to %d events and %d points", wantEvents, wantPoints)
}

func replayPagingDetailsParams(session string, from, to time.Time, after string) url.Values {
	params := url.Values{}
	params.Set("session", session)
	params.Set("from", from.Format(time.RFC3339))
	params.Set("to", to.Format(time.RFC3339))
	if after != "" {
		params.Set("after", after)
	}
	return params
}

// TestReplayDetailsPagingAndAttrs checks the telemetry details endpoint over a
// real export: 1200 detail events across 500-record pages, only the three detail
// event names returned, and whitelisted attributes without unsaved content.
func TestReplayDetailsPagingAndAttrs(t *testing.T) {
	h := replayPagingHarness(t, dataApp)
	base := h.Clock().Now()
	session := h.Session(dataApp, "engineer-details")
	h.Settle()
	sessionID := replayPagingSessionID(t, h, "engineer-details")

	local := base.In(time.Local)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	from := dayStart
	to := dayStart.Add(24 * time.Hour)
	firstAt := dayStart.Add(time.Hour)

	const detailCount = 1200
	const excludedCount = 20
	const pointCount = 60
	names := []string{"api_request", "api_error", "tool_result"}
	sentinels := []string{
		"SENTINEL_PROMPT_CONTENT",
		"SENTINEL_COMMAND_LINE",
		"SENTINEL_TOOL_OUTPUT",
		"SENTINEL_TOOL_INPUT",
		"SENTINEL_RESPONSE_BODY",
	}
	deniedAttrs := map[string]*commonv1.AnyValue{
		"prompt":      replayPagingAnyString(sentinels[0]),
		"command":     replayPagingAnyString(sentinels[1]),
		"tool_output": replayPagingAnyString(sentinels[2]),
		"tool_input":  replayPagingAnyString(sentinels[3]),
		"response":    replayPagingAnyString(sentinels[4]),
		"content":     replayPagingAnyString(sentinels[0]),
		"error_text":  replayPagingAnyString(sentinels[1]),
		"user.secret": replayPagingAnyString(sentinels[2]),
	}

	records := make([]*logsv1.LogRecord, 0, detailCount+excludedCount)
	sequence := int64(0)
	for i := 0; i < detailCount; i++ {
		name := names[i%len(names)]
		at := firstAt.Add(time.Duration(i) * time.Second)
		attrs := map[string]*commonv1.AnyValue{}
		for key, value := range deniedAttrs {
			attrs[key] = value
		}
		switch name {
		case "api_request":
			attrs["model"] = replayPagingAnyString("replay-model")
			attrs["input_tokens"] = replayPagingAnyInt(11)
			attrs["output_tokens"] = replayPagingAnyInt(22)
			attrs["cache_read_tokens"] = replayPagingAnyInt(3)
			attrs["cache_creation_tokens"] = replayPagingAnyInt(4)
			attrs["duration_ms"] = replayPagingAnyInt(150)
		case "api_error":
			attrs["model"] = replayPagingAnyString("replay-model")
			attrs["status_code"] = replayPagingAnyInt(529)
			attrs["duration_ms"] = replayPagingAnyInt(75)
		case "tool_result":
			attrs["tool_name"] = replayPagingAnyString("Bash")
			attrs["tool_use_id"] = replayPagingAnyString(fmt.Sprintf("toolu_%04d", i))
			attrs["success"] = replayPagingAnyBool(i%2 == 0)
			attrs["duration_ms"] = replayPagingAnyInt(25)
		}
		sequence++
		records = append(records, replayPagingLogRecord(name, sequence, at, attrs))
	}
	excludedNames := []string{"compaction", "tool_decision", "permission_mode_changed", "user_prompt", "assistant_response"}
	for i := 0; i < excludedCount; i++ {
		name := excludedNames[i%len(excludedNames)]
		at := firstAt.Add(time.Duration(300+i) * time.Second)
		attrs := map[string]*commonv1.AnyValue{"prompt": replayPagingAnyString(sentinels[0])}
		sequence++
		records = append(records, replayPagingLogRecord(name, sequence, at, attrs))
	}
	logsBody, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling telemetry logs request: %v", err)
	}
	replayPagingExport(t, session, "logs", logsBody)

	points := make([]*metricsv1.NumberDataPoint, 0, pointCount)
	for i := 0; i < pointCount; i++ {
		at := firstAt.Add(time.Duration(1000+i) * time.Second)
		points = append(points, &metricsv1.NumberDataPoint{
			StartTimeUnixNano: uint64(at.Add(-time.Minute).UTC().UnixNano()),
			TimeUnixNano:      uint64(at.UTC().UnixNano()),
			Value:             &metricsv1.NumberDataPoint_AsDouble{AsDouble: 12.5},
			Attributes: []*commonv1.KeyValue{
				{Key: "type", Value: replayPagingAnyString("input")},
				{Key: "model", Value: replayPagingAnyString("replay-model")},
			},
		})
	}
	metricsBody, err := proto.Marshal(&collectormetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: []*metricsv1.Metric{{
					Name: "claude_code.token.usage",
					Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{DataPoints: points}},
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling telemetry metrics request: %v", err)
	}
	replayPagingExport(t, session, "metrics", metricsBody)
	replayPagingDrainTelemetry(t, h, sessionID, detailCount+excludedCount, pointCount)

	pageCount := (detailCount + replayPagingDetailsCap - 1) / replayPagingDetailsCap
	seen := make(map[int64]bool, detailCount)
	nameCounts := map[string]int{}
	after := ""
	var previousAt time.Time
	var previousID int64
	for pageIndex := 0; pageIndex < pageCount; pageIndex++ {
		params := replayPagingDetailsParams("engineer-details", from, to, after)
		var page replayPagingDetailPage
		raw := replayPagingGetJSON(t, replayPagingURL(h.URL(), replayPagingTelemetryPath, params), &page)
		replayPagingRequireKeys(t, raw, replayPagingDetailsKeys...)
		wantLen := replayPagingDetailsCap
		if pageIndex == pageCount-1 {
			wantLen = detailCount - replayPagingDetailsCap*(pageCount-1)
		}
		if len(page.Records) != wantLen {
			t.Fatalf("page %d records = %d, want %d", pageIndex+1, len(page.Records), wantLen)
		}
		for _, record := range page.Records {
			if seen[record.ID] {
				t.Errorf("page %d: record %d returned twice", pageIndex+1, record.ID)
			}
			seen[record.ID] = true
			if record.Name != "api_request" && record.Name != "api_error" && record.Name != "tool_result" {
				t.Errorf("page %d: record %d name = %q, want only detail event names", pageIndex+1, record.ID, record.Name)
			}
			nameCounts[record.Name]++
			if record.At.Before(previousAt) || (record.At.Equal(previousAt) && record.ID <= previousID) {
				t.Errorf("page %d: record %d at %s id is out of order after %s id %d",
					pageIndex+1, record.ID, record.At, previousAt, previousID)
			}
			previousAt, previousID = record.At, record.ID
			if record.Attrs == nil {
				t.Fatalf("page %d: record %d attrs is nil", pageIndex+1, record.ID)
			}
			checkAllowed := func(want ...string) {
				if len(record.Attrs) != len(want) {
					t.Errorf("page %d: record %d (%s) attrs = %v, want keys %v",
						pageIndex+1, record.ID, record.Name, record.Attrs, want)
				}
				for _, key := range want {
					if _, ok := record.Attrs[key]; !ok {
						t.Errorf("page %d: record %d (%s) attrs missing %q: %v",
							pageIndex+1, record.ID, record.Name, key, record.Attrs)
					}
				}
				for _, denied := range []string{"prompt", "command", "tool_output", "tool_input", "response", "content", "error_text", "user.secret"} {
					if _, ok := record.Attrs[denied]; ok {
						t.Errorf("page %d: record %d attrs contain unsaved key %q: %v",
							pageIndex+1, record.ID, denied, record.Attrs)
					}
				}
			}
			switch record.Name {
			case "api_request":
				checkAllowed("model", "input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "duration_ms")
				if record.Attrs["model"] != "replay-model" {
					t.Errorf("record %d model = %v, want replay-model", record.ID, record.Attrs["model"])
				}
				if value, ok := record.Attrs["input_tokens"].(float64); !ok || value != 11 {
					t.Errorf("record %d input_tokens = %v, want 11", record.ID, record.Attrs["input_tokens"])
				}
			case "api_error":
				checkAllowed("model", "status_code", "duration_ms")
				if value, ok := record.Attrs["status_code"].(float64); !ok || value != 529 {
					t.Errorf("record %d status_code = %v, want 529", record.ID, record.Attrs["status_code"])
				}
			case "tool_result":
				checkAllowed("tool_name", "tool_use_id", "success", "duration_ms")
				if record.Attrs["tool_name"] != "Bash" {
					t.Errorf("record %d tool_name = %v, want Bash", record.ID, record.Attrs["tool_name"])
				}
			}
		}
		pageRaw, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("re-encoding page %d: %v", pageIndex+1, err)
		}
		for _, sentinel := range sentinels {
			if bytes.Contains(pageRaw, []byte(sentinel)) {
				t.Errorf("page %d response contains unsaved sentinel %q", pageIndex+1, sentinel)
			}
		}
		if pageIndex < pageCount-1 {
			if page.Next == nil {
				t.Fatalf("page %d next = nil, want cursor", pageIndex+1)
			}
			after = replayPagingQueryValue(t, raw, "next")
		} else if page.Next != nil {
			t.Errorf("last page next = %+v, want nil", page.Next)
		}
	}
	if len(seen) != detailCount {
		t.Errorf("unique records = %d, want %d", len(seen), detailCount)
	}
	for _, name := range names {
		if nameCounts[name] != detailCount/len(names) {
			t.Errorf("%s records = %d, want %d", name, nameCounts[name], detailCount/len(names))
		}
	}
	if len(nameCounts) != len(names) {
		t.Errorf("record names = %v, want only %v", nameCounts, names)
	}
}

func replayPagingAssertProblem(t *testing.T, status int, header http.Header, body []byte, wantStatus int, wantType, wantTitle string, wantProjects []string, expectProjects bool) replayPagingProblem {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d: %s", status, wantStatus, body)
	}
	if got := header.Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	raw := replayPagingDecodeObject(t, body)
	var problem replayPagingProblem
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decoding problem body %s: %v", body, err)
	}
	if problem.Type != wantType {
		t.Errorf("problem type = %q, want %q", problem.Type, wantType)
	}
	if problem.Title != wantTitle {
		t.Errorf("problem title = %q, want %q", problem.Title, wantTitle)
	}
	if problem.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", problem.Status, wantStatus)
	}
	if problem.Detail == "" {
		t.Errorf("problem detail is empty")
	}
	_, hasProjects := raw["projects"]
	if expectProjects != hasProjects {
		t.Fatalf("problem has projects = %v, want %v: %s", hasProjects, expectProjects, body)
	}
	if expectProjects {
		if string(problem.Projects) == "null" {
			t.Errorf("problem projects = null, want array %v", wantProjects)
		}
		var got []string
		if err := json.Unmarshal(problem.Projects, &got); err != nil {
			t.Fatalf("decoding problem projects %s: %v", problem.Projects, err)
		}
		if !reflect.DeepEqual(got, wantProjects) {
			t.Errorf("problem projects = %v, want %v", got, wantProjects)
		}
	}
	return problem
}

// replayPagingAssertProjectsOnly checks the 200 answer to a read without a project: only projects[].
func replayPagingAssertProjectsOnly(t *testing.T, status int, header http.Header, body []byte, wantProjects string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", status, body)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if len(raw) != 1 || string(raw["projects"]) != wantProjects {
		t.Errorf("body = %s, want only projects %s", body, wantProjects)
	}
}

// TestReplayErrorsProblems checks the 200 response with only the list of projects
// for a missing project, the unknown-project problem document with that list, the
// unknown-session problem without projects, and Cache-Control: no-store on success
// and error responses.
func TestReplayErrorsProblems(t *testing.T) {
	h := replayPagingHarness(t, dataWeb, dataApp)
	base := h.Clock().Now()
	h.Session(dataApp, "engineer-1")
	h.Settle()
	from := base.Add(-time.Hour)
	to := base.Add(-30 * time.Minute)

	t.Run("missing project", func(t *testing.T) {
		status, header, body := replayPagingGet(t, replayPagingURL(h.URL(), replayPagingReplayPath, nil))
		replayPagingAssertProjectsOnly(t, status, header, body, `["`+dataApp+`","`+dataWeb+`"]`)
	})

	t.Run("unknown project", func(t *testing.T) {
		rawURL := replayPagingURL(h.URL(), replayPagingReplayPath, url.Values{"project": {"example/missing"}})
		status, header, body := replayPagingGet(t, rawURL)
		problem := replayPagingAssertProblem(t, status, header, body, http.StatusNotFound,
			"urn:devflow:unknown-project", "Not Found", []string{dataApp, dataWeb}, true)
		if !strings.Contains(problem.Detail, "registered projects") {
			t.Errorf("unknown project detail = %q, want registered projects", problem.Detail)
		}
	})

	t.Run("missing project with no registered projects", func(t *testing.T) {
		empty := replayPagingHarness(t)
		status, header, body := replayPagingGet(t, replayPagingURL(empty.URL(), replayPagingReplayPath, nil))
		replayPagingAssertProjectsOnly(t, status, header, body, "[]")
	})

	t.Run("unknown session", func(t *testing.T) {
		params := replayPagingDetailsParams("engineer-missing", from, to, "")
		status, header, body := replayPagingGet(t, replayPagingURL(h.URL(), replayPagingTelemetryPath, params))
		problem := replayPagingAssertProblem(t, status, header, body, http.StatusNotFound,
			"urn:devflow:unknown-session", "Not Found", nil, false)
		if !strings.Contains(problem.Detail, "engineer-missing") && !strings.Contains(problem.Detail, "no such session") {
			t.Errorf("unknown session detail = %q, want session name or no such session", problem.Detail)
		}
	})

	t.Run("success responses are not cached", func(t *testing.T) {
		rawURL := replayPagingURL(h.URL(), replayPagingReplayPath, replayPagingReplayParams(dataApp, from, to, nil))
		status, header, body := replayPagingGet(t, rawURL)
		if status != http.StatusOK {
			t.Fatalf("replay status = %d, want 200: %s", status, body)
		}
		if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("replay Content-Type = %q, want application/json", got)
		}

		params := replayPagingDetailsParams("engineer-details-ok", from, to, "")
		// A registered session with no detail records still returns a 200 page.
		h.Session(dataApp, "engineer-details-ok")
		h.Settle()
		status, header, body = replayPagingGet(t, replayPagingURL(h.URL(), replayPagingTelemetryPath, params))
		if status != http.StatusOK {
			t.Fatalf("telemetry details status = %d, want 200: %s", status, body)
		}
		if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("telemetry details Content-Type = %q, want application/json", got)
		}
		var page replayPagingDetailPage
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decoding empty details %s: %v", body, err)
		}
		if len(page.Records) != 0 || page.Next != nil {
			t.Errorf("empty details = %+v, want no records and nil next", page)
		}
	})
}
