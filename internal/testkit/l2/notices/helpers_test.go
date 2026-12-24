package notices

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const project = "example/app"

type itemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type blockedWire struct {
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
}

type createResponse struct {
	Items []createItemWire `json:"items"`
}

type createItemWire struct {
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	Title     string       `json:"title"`
	Issue     *string      `json:"issue"`
	Status    string       `json:"status"`
	Parent    *int64       `json:"parent"`
	Owner     *string      `json:"owner"`
	Assignee  *string      `json:"assignee"`
	Branch    *string      `json:"branch"`
	StatusAt  time.Time    `json:"status_at"`
	Blocked   *blockedWire `json:"blocked"`
	Duplicate bool         `json:"duplicate"`
}

type recordResponse struct {
	Records []recordResultWire `json:"records"`
}

type recordResultWire struct {
	Item      itemWire  `json:"item"`
	Event     string    `json:"event"`
	EventID   int64     `json:"event_id"`
	At        time.Time `json:"at"`
	Duplicate bool      `json:"duplicate"`
}

type noticeItemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type noticeTrainWire struct {
	Target    string `json:"target"`
	EventID   int64  `json:"event_id"`
	SegmentID *int64 `json:"segment_id"`
}

type noticeWire struct {
	Number          int64            `json:"number"`
	At              time.Time        `json:"at"`
	Project         *string          `json:"project"`
	Event           string           `json:"event"`
	Item            *noticeItemWire  `json:"item"`
	Text            string           `json:"text"`
	Recipients      []string         `json:"recipients"`
	Anomalies       []int64          `json:"anomalies"`
	ClosedAnomalies []int64          `json:"closed_anomalies"`
	Train           *noticeTrainWire `json:"train"`
	Delayed         bool             `json:"delayed"`
}

type noticeListWire struct {
	Notifications      []noticeWire `json:"notifications"`
	Last               *int64       `json:"last"`
	More               *bool        `json:"more"`
	Reset              *bool        `json:"reset"`
	Wake               bool         `json:"wake"`
	ReportPeersAddress *bool        `json:"report_peers_address"`
}

func decodeStrict(t *testing.T, raw []byte, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("decoding %s: unexpected trailing data (%v)", raw, err)
	}
}

// TestNoticeListWireDecodesReset checks that the L2 strict response decoder
// accepts reset with notifications and on an empty list.
func TestNoticeListWireDecodesReset(t *testing.T) {
	const withNotifications = `{"notifications":[{"number":9,"at":"2026-12-16T15:02:10+08:00","project":"example/app","event":"unit-landed","item":null,"text":"reset","recipients":["engineer-1"]}],"last":9,"reset":true,"wake":false}`
	var out noticeListWire
	decodeStrict(t, []byte(withNotifications), &out)
	if out.Reset == nil || !*out.Reset || len(out.Notifications) != 1 || out.Last == nil || *out.Last != 9 {
		t.Fatalf("decoded reset response = %+v, want reset true, one notification and last 9", out)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(withNotifications), &body); err != nil {
		t.Fatalf("decoding reset response body: %v", err)
	}
	requireNoticeListShape(t, body, len(out.Notifications), []byte(withNotifications))

	const empty = `{"notifications":[],"reset":true,"wake":false}`
	var emptyBody map[string]json.RawMessage
	if err := json.Unmarshal([]byte(empty), &emptyBody); err != nil {
		t.Fatalf("decoding empty reset response body: %v", err)
	}
	requireEmptyNoticeBody(t, emptyBody)
}

func setupNotificationHarness(t *testing.T, opts ...testkit.Option) (*testkit.Harness, *testkit.FakeSession, string) {
	t.Helper()
	// Empty reconcile rules keep the synthetic ledger sequences from raising anomaly notices.
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(rules, []byte("status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"), 0o600); err != nil {
		t.Fatalf("writing empty rules: %v", err)
	}
	all := []testkit.Option{testkit.WithRules(rules)}
	all = append(all, opts...)
	h := testkit.NewHarness(t, all...)
	h.Start()
	h.Register(project)
	h.Settle()
	heads := h.Repo(project).RemoteHeads()
	commit := heads["main"]
	if commit == "" {
		t.Fatalf("project %q has no main commit: %+v", project, heads)
	}
	architect := h.Session(project, "architect-a")
	return h, architect, commit
}

func callOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func createItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) createResponse {
	t.Helper()
	r := callOK(t, s, "ledger.create", map[string]any{"items": items})
	var out createResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create item %d has zero ID", i)
		}
		if item.Duplicate {
			t.Fatalf("ledger.create item %d unexpectedly duplicate", i)
		}
	}
	return out
}

func createUnits(t *testing.T, s *testkit.FakeSession, titles []string) []int64 {
	t.Helper()
	items := make([]map[string]any, len(titles))
	for i, title := range titles {
		items[i] = map[string]any{"kind": "unit", "title": title}
	}
	out := createItems(t, s, items)
	ids := make([]int64, len(out.Items))
	for i, item := range out.Items {
		ids[i] = item.ID
	}
	return ids
}

func recordEvents(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) recordResponse {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	r := callOK(t, s, "ledger.record", args)
	var out recordResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("ledger.record returned %d records, want %d", len(out.Records), len(ids))
	}
	return out
}

func dispatchUnits(t *testing.T, s *testkit.FakeSession, ids []int64, assignee string) {
	t.Helper()
	recordEvents(t, s, "dispatched", ids, map[string]any{"assignee": assignee})
}

func landUnits(t *testing.T, s *testkit.FakeSession, ids []int64, commit string) {
	t.Helper()
	recordEvents(t, s, "landed", ids, map[string]any{"commit": commit})
}

func createAndLand(t *testing.T, architect *testkit.FakeSession, recipient string, titles []string, commit string) []int64 {
	t.Helper()
	ids := createUnits(t, architect, titles)
	dispatchUnits(t, architect, ids, recipient)
	landUnits(t, architect, ids, commit)
	return ids
}

// createOwnedAndLand makes recipient own the units so each landed event
// notifies it as assignee and as owner.
func createOwnedAndLand(t *testing.T, creator, architect *testkit.FakeSession, recipient string, titles []string, commit string) []int64 {
	t.Helper()
	ids := createUnits(t, creator, titles)
	dispatchUnits(t, architect, ids, recipient)
	landUnits(t, architect, ids, commit)
	return ids
}

func unitTitles(prefix string, count int) []string {
	titles := make([]string, count)
	for i := range titles {
		titles[i] = fmt.Sprintf("%s-%03d", prefix, i)
	}
	return titles
}

func notifyRaw(t *testing.T, s *testkit.FakeSession, after *int64) (testkit.Result, map[string]json.RawMessage, noticeListWire) {
	t.Helper()
	var args any
	if after != nil {
		args = map[string]any{"after": *after}
	}
	r := callOK(t, s, "notify.events", args)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("decoding notify.events body %s: %v", r.Body, err)
	}
	var out noticeListWire
	decodeStrict(t, r.Body, &out)
	requireNoticeListShape(t, body, len(out.Notifications), r.Body)
	return r, body, out
}

func requireNoticeListShape(t *testing.T, body map[string]json.RawMessage, notificationCount int, rawBody []byte) {
	t.Helper()
	for _, key := range []string{"notifications", "wake"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("notify.events body keys = %v, missing %q; body %s", rawKeys(body), key, rawBody)
		}
	}
	for key := range body {
		switch key {
		case "notifications", "last", "more", "reset", "wake", "report_peers_address":
		default:
			t.Fatalf("notify.events body keys = %v, unexpected %q; body %s", rawKeys(body), key, rawBody)
		}
	}
	if trimmed := strings.TrimSpace(string(body["wake"])); trimmed != "true" && trimmed != "false" {
		t.Fatalf("notify.events wake = %s, want boolean; body %s", body["wake"], rawBody)
	}
	rawLast, hasLast := body["last"]
	if hasLast != (notificationCount > 0) {
		t.Fatalf("notify.events body has %d notifications and last present=%v; body %s", notificationCount, hasLast, rawBody)
	}
	if hasLast {
		var last int64
		if err := json.Unmarshal(rawLast, &last); err != nil {
			t.Fatalf("notify.events last = %s, want integer; body %s", rawLast, rawBody)
		}
	}
	if rawMore, ok := body["more"]; ok {
		var more bool
		if err := json.Unmarshal(rawMore, &more); err != nil || !more {
			t.Fatalf("notify.events more = %s, want only true when present; body %s", rawMore, rawBody)
		}
	}
	if rawReset, ok := body["reset"]; ok {
		var reset bool
		if err := json.Unmarshal(rawReset, &reset); err != nil || !reset {
			t.Fatalf("notify.events reset = %s, want only true when present; body %s", rawReset, rawBody)
		}
	}
	if rawReport, ok := body["report_peers_address"]; ok {
		var report bool
		if err := json.Unmarshal(rawReport, &report); err != nil || !report {
			t.Fatalf("notify.events report_peers_address = %s, want only true when present; body %s", rawReport, rawBody)
		}
	}
}

func listNotifications(t *testing.T, s *testkit.FakeSession, after *int64) noticeListWire {
	t.Helper()
	_, _, out := notifyRaw(t, s, after)
	return out
}

func requireEmptyNoticeBody(t *testing.T, body map[string]json.RawMessage) {
	t.Helper()
	for key := range body {
		switch key {
		case "notifications", "wake":
		case "reset":
			if strings.TrimSpace(string(body["reset"])) != "true" {
				t.Fatalf("empty notify.events reset = %s, want omitted unless true", body["reset"])
			}
		default:
			t.Fatalf("empty notify.events body keys = %v, unexpected %q", rawKeys(body), key)
		}
	}
	raw, ok := body["notifications"]
	if !ok {
		t.Fatalf("empty notify.events body has keys %v, want notifications and wake", rawKeys(body))
	}
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty notify.events notifications = %s, want []", raw)
	}
	rawWake, ok := body["wake"]
	if !ok {
		t.Fatalf("empty notify.events body has keys %v, want wake", rawKeys(body))
	}
	if strings.TrimSpace(string(rawWake)) != "false" {
		t.Fatalf("empty notify.events wake = %s, want false", rawWake)
	}
}

func requireNoticeBody(t *testing.T, body map[string]json.RawMessage) {
	t.Helper()
	for _, key := range []string{"notifications", "last", "wake"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("notify.events body keys = %v, missing %q", rawKeys(body), key)
		}
	}
	for key := range body {
		switch key {
		case "notifications", "last", "wake", "more", "reset", "report_peers_address":
		default:
			t.Fatalf("notify.events body keys = %v, unexpected %q", rawKeys(body), key)
		}
	}
	if rawMore, ok := body["more"]; ok && strings.TrimSpace(string(rawMore)) != "true" {
		t.Fatalf("notify.events body has more = %s, want omitted unless true", rawMore)
	}
	if rawReset, ok := body["reset"]; ok && strings.TrimSpace(string(rawReset)) != "true" {
		t.Fatalf("notify.events body has reset = %s, want omitted unless true", rawReset)
	}
	if rawReport, ok := body["report_peers_address"]; ok && strings.TrimSpace(string(rawReport)) != "true" {
		t.Fatalf("notify.events body has report_peers_address = %s, want omitted unless true", rawReport)
	}
}

func rawKeys(body map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	return keys
}

func requireOneNotification(t *testing.T, page noticeListWire, wantNumber int64, wantEvent string, wantItem int64, recipient string) noticeWire {
	t.Helper()
	if len(page.Notifications) != 1 {
		t.Fatalf("notifications = %d, want 1: %+v", len(page.Notifications), page.Notifications)
	}
	notice := page.Notifications[0]
	if notice.Number <= 0 || (wantNumber > 0 && notice.Number != wantNumber) {
		t.Fatalf("notification number = %d, want %d", notice.Number, wantNumber)
	}
	if notice.Event != wantEvent {
		t.Fatalf("notification event = %q, want %q", notice.Event, wantEvent)
	}
	if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
		t.Fatalf("notification recipients = %v, want [%s]", notice.Recipients, recipient)
	}
	if notice.Project == nil || *notice.Project != project {
		t.Fatalf("notification project = %v, want %q", notice.Project, project)
	}
	if notice.Item == nil || notice.Item.ID != wantItem {
		t.Fatalf("notification item = %+v, want item %d", notice.Item, wantItem)
	}
	if page.Last == nil || *page.Last != notice.Number {
		t.Fatalf("notify.events last = %v, want %d", page.Last, notice.Number)
	}
	if page.More != nil {
		t.Fatalf("notify.events more = %v, want absent when no more remain", *page.More)
	}
	return notice
}

type pageResult struct {
	notifications []noticeWire
	firstLen      int
	firstMore     bool
	pages         [][]noticeWire
}

func collectPages(t *testing.T, s *testkit.FakeSession, wantTotal int) pageResult {
	t.Helper()
	var result pageResult
	var after *int64
	for pageIndex := 0; ; pageIndex++ {
		if pageIndex > 20 {
			t.Fatalf("notify.events pagination did not finish after %d pages", pageIndex)
		}
		r, body, page := notifyRaw(t, s, after)
		if len(page.Notifications) == 0 {
			if page.More != nil && *page.More {
				t.Fatalf("page %d is empty but more is true; body %s", pageIndex, r.Body)
			}
			break
		}
		requireNoticeBody(t, body)
		if page.Last == nil {
			t.Fatalf("page %d has %d notifications but last missing; body %s", pageIndex, len(page.Notifications), r.Body)
		}
		if *page.Last != page.Notifications[len(page.Notifications)-1].Number {
			t.Fatalf("page %d last = %d, want %d", pageIndex, *page.Last, page.Notifications[len(page.Notifications)-1].Number)
		}
		more := page.More != nil && *page.More
		if pageIndex == 0 {
			result.firstLen = len(page.Notifications)
			result.firstMore = more
		}
		result.pages = append(result.pages, page.Notifications)
		for i, notice := range page.Notifications {
			if i > 0 && notice.Number <= page.Notifications[i-1].Number {
				t.Fatalf("page %d numbers not ascending: %+v", pageIndex, page.Notifications)
			}
			if after != nil && notice.Number <= *after {
				t.Fatalf("page %d number %d is not after %d", pageIndex, notice.Number, *after)
			}
			result.notifications = append(result.notifications, notice)
		}
		if !more {
			break
		}
		next := *page.Last
		after = &next
	}
	if len(result.notifications) != wantTotal {
		t.Fatalf("collected %d notifications, want %d", len(result.notifications), wantTotal)
	}
	first := result.notifications[0].Number
	if first <= 0 {
		t.Fatalf("first notification number = %d, want positive", first)
	}
	for i, notice := range result.notifications {
		if notice.Number != first+int64(i) {
			t.Fatalf("notification %d has number %d, want %d", i, notice.Number, first+int64(i))
		}
	}
	return result
}

func pageTextBytes(page []noticeWire) int {
	total := 0
	for _, notice := range page {
		total += len(notice.Text)
	}
	return total
}

func requireTextBytesWithinLimit(t *testing.T, pages [][]noticeWire) {
	t.Helper()
	for i, page := range pages {
		if got := pageTextBytes(page); got > 32*1024 {
			t.Fatalf("page %d notification text bytes = %d, want at most %d", i, got, 32*1024)
		}
	}
}

func requireSameNotification(t *testing.T, got, want noticeWire) {
	t.Helper()
	if got.Number != want.Number {
		t.Fatalf("notification number = %d, want %d", got.Number, want.Number)
	}
	if !got.At.Equal(want.At) {
		t.Fatalf("notification %d at = %v, want %v", got.Number, got.At, want.At)
	}
	if got.Event != want.Event || got.Text != want.Text {
		t.Fatalf("notification %d = %+v, want event %q and text %q", got.Number, got, want.Event, want.Text)
	}
	if !sameStringValue(got.Project, want.Project) {
		t.Fatalf("notification %d project = %v, want %v", got.Number, got.Project, want.Project)
	}
	if !sameItem(got.Item, want.Item) {
		t.Fatalf("notification %d item = %+v, want %+v", got.Number, got.Item, want.Item)
	}
	if !slices.Equal(got.Recipients, want.Recipients) {
		t.Fatalf("notification %d recipients = %v, want %v", got.Number, got.Recipients, want.Recipients)
	}
	if !slices.Equal(got.Anomalies, want.Anomalies) {
		t.Fatalf("notification %d anomalies = %v, want %v", got.Number, got.Anomalies, want.Anomalies)
	}
}

func sameStringValue(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameItem(a, b *noticeItemWire) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Kind == b.Kind && a.Title == b.Title &&
		a.Status == b.Status && sameStringValue(a.Issue, b.Issue)
}

// rawNotificationObjects returns each notification object from a notify.events
// response as raw fields, so tests can distinguish omitted optional keys from
// explicit false or null values.
func rawNotificationObjects(t *testing.T, body map[string]json.RawMessage) []map[string]json.RawMessage {
	t.Helper()
	raw, ok := body["notifications"]
	if !ok {
		t.Fatalf("notify.events body has no notifications key: %v", rawKeys(body))
	}
	var objects []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &objects); err != nil {
		t.Fatalf("decoding notifications array %s: %v", raw, err)
	}
	return objects
}

// presetIssueWithComments stores issue number and appends comments with
// explicit creation times.
func presetIssueWithComments(t *testing.T, h *testkit.Harness, number int, title string, createdAt time.Time, comments ...fakegithub.IssueComment) {
	t.Helper()
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    number,
		Title:     title,
		State:     "open",
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	})
	if len(comments) == 0 {
		return
	}
	if err := h.GitHub().ChangeIssue(project, number, func(detail *fakegithub.IssueDetail) {
		detail.Comments = append(detail.Comments, comments...)
	}); err != nil {
		t.Fatalf("presetting comments on issue %d: %v", number, err)
	}
}

func issueComment(author, body string, at time.Time) fakegithub.IssueComment {
	return fakegithub.IssueComment{Author: author, Body: body, CreatedAt: at}
}

func expectedIssueCommentsBeforeText(itemID int64, issue int, title string, count int, latest time.Time) string {
	return fmt.Sprintf("Unit %d (%s#%d %s) has earlier issue comments\n%d comments, latest at %s",
		itemID, project, issue, title, count, clock.Local(latest).Format(time.RFC3339))
}
