package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func homepageAnomalyTestWindow(raised, cleared, dismissed, recurring int, byKind, reasons []any) map[string]any {
	if byKind == nil {
		byKind = []any{}
	}
	if reasons == nil {
		reasons = []any{}
	}
	return map[string]any{
		"raised": raised, "cleared": cleared, "dismissed": dismissed, "recurring": recurring,
		"by_kind": byKind, "top_dismiss_reasons": reasons,
	}
}

func homepageAnomalyTestSummary(active int, days7, days30 map[string]any, signals, details []any) map[string]any {
	if signals == nil {
		signals = []any{}
	}
	if details == nil {
		details = []any{}
	}
	return map[string]any{
		"active": active,
		"windows": map[string]any{
			"7d": days7, "30d": days30,
		},
		"improvement_signals": signals,
		"active_details":      details,
	}
}

func homepageAnomalyTestEntry(project string, id int, kind, text, since string, recipients []any, item any) map[string]any {
	entry := map[string]any{
		"project": project, "id": id, "kind": kind, "item": item,
		"text": text, "recipients": recipients,
	}
	if since != "" {
		entry["since"] = since
	} else {
		entry["since"] = nil
	}
	return entry
}

func homepageAnomalyTestSession(name string, lastRecorded any) map[string]any {
	return map[string]any{
		"name":                  name,
		"owner_units":           []any{},
		"assignee_units":        []any{},
		"waits":                 []any{},
		"last_recorded":         lastRecorded,
		"registered_at":         "2026-12-16T09:00:00+08:00",
		"last_received":         nil,
		"no_telemetry_received": false,
		"unread":                0,
		"oldest_unread_at":      nil,
		"oldest_unoffered_at":   nil,
	}
}

func homepageAnomalyTestData(summary map[string]any, anomalies, sessions []any) map[string]any {
	doc := homepageLowerData()
	doc["anomalies"] = anomalies
	if summary != nil {
		doc["anomaly_summary"] = summary
	}
	if sessions != nil {
		doc["sessions"] = sessions
	}
	return doc
}

func clickAnomalyGroupSummary(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const summary = document.querySelector(%s);
		if (!summary) return false;
		summary.click();
		return true;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("cannot click anomaly group summary %s", selector)
	}
}

func openAnomalySummaryGroup(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = document.querySelector(%s);
		const summary = details ? details.querySelector(":scope > summary.anomaly-group-summary") : null;
		if (!details || !summary) return false;
		if (!details.open) summary.click();
		return details.open;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("anomaly group %s did not open", selector)
	}
}

// TestHomepageAnomalyConvergenceHeadingSummaryAndEmptyState checks semantic
// heading counts, summary windows, kinds, dismiss reasons, improvement signals,
// history-only display and legacy/malformed fallbacks.
func TestHomepageAnomalyConvergenceHeadingSummaryAndEmptyState(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	anomaly := homepageAnomalyTestEntry(
		"example/app", 1, "overdue", "Item is overdue",
		"2026-12-17T09:00:00+08:00", []any{"architect"}, nil,
	)

	summary := homepageAnomalyTestSummary(
		1,
		homepageAnomalyTestWindow(
			4, 1, 2, 1,
			[]any{
				map[string]any{"kind": "overdue", "raised": 2, "cleared": 1, "dismissed": 1, "recurring": 1},
				map[string]any{"kind": "issue-unrecorded", "raised": 2, "cleared": 0, "dismissed": 1, "recurring": 0},
			},
			[]any{map[string]any{"reason": "known upstream", "dismissed": 2, "kinds": []any{"overdue"}}},
		),
		homepageAnomalyTestWindow(
			5, 2, 3, 2,
			[]any{map[string]any{"kind": "overdue", "raised": 3, "cleared": 1, "dismissed": 2, "recurring": 2}},
			[]any{map[string]any{
				"reason": "known upstream", "dismissed": 3, "kinds": []any{"overdue", "issue-unrecorded"},
			}},
		),
		[]any{map[string]any{
			"reason": "known upstream", "dismissed": 3,
			"kinds": []any{"overdue", "issue-unrecorded"}, "last_at": "2026-12-17T09:00:00+08:00",
		}},
		[]any{map[string]any{
			"id": 1, "recurrence": 1, "related_dismiss_reason": "known upstream",
			"related_dismiss_count": 2, "improvement_reason": "known upstream", "improvement_dismissed": 3,
		}},
	)
	renderValue(t, ctx, homepageAnomalyTestData(summary, []any{anomaly}, nil), "example/app")

	wantHeading := "Agent anomalies (active 1 · 7d cleared 1, dismissed 2 · main issue not recorded)"
	if got := queryText(t, ctx, "#anomalies > h2"); got != wantHeading {
		t.Errorf("Agent anomalies heading = %q, want %q", got, wantHeading)
	}
	expandSection(t, ctx, "anomalies")

	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 1 {
		t.Fatalf("anomaly summary count = %d, want 1", got)
	}
	if got := queryText(t, ctx, "#anomalies .anomaly-summary-title"); got != "Convergence" {
		t.Errorf("summary title = %q, want Convergence", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .anomaly-window-title`); got != "Last 7 days" {
		t.Errorf("7d title = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-window[data-window="30d"] .anomaly-window-title`); got != "Last 30 days" {
		t.Errorf("30d title = %q", got)
	}
	for selector, want := range map[string]string{
		`#anomalies .anomaly-window[data-window="7d"] .window-raised`:     "4",
		`#anomalies .anomaly-window[data-window="7d"] .window-cleared`:    "1",
		`#anomalies .anomaly-window[data-window="7d"] .window-dismissed`:  "2",
		`#anomalies .anomaly-window[data-window="7d"] .window-recurring`:  "1",
		`#anomalies .anomaly-window[data-window="30d"] .window-raised`:    "5",
		`#anomalies .anomaly-window[data-window="30d"] .window-cleared`:   "2",
		`#anomalies .anomaly-window[data-window="30d"] .window-dismissed`: "3",
		`#anomalies .anomaly-window[data-window="30d"] .window-recurring`: "2",
	} {
		if got := queryText(t, ctx, selector); got != want {
			t.Errorf("%s = %q, want %q", selector, got, want)
		}
	}
	rows := evalValue[[]struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}](t, ctx, `Array.from(document.querySelectorAll('#anomalies .anomaly-window[data-window="7d"] .kind-row')).map((row) => ({
		kind: row.dataset.kind || "",
		text: row.textContent || "",
	}))`)
	if len(rows) != 2 || rows[0].Kind != "overdue" || rows[1].Kind != "issue-unrecorded" {
		t.Fatalf("7d kind rows = %+v", rows)
	}
	assertContains(t, rows[0].Text, "overdue", "7d overdue kind row")
	for _, want := range []string{"Raised 2", "Cleared 1", "Dismissed 1", "Recurring 1"} {
		assertContains(t, rows[0].Text, want, "7d overdue kind row")
	}
	assertContains(t, rows[1].Text, "issue not recorded", "7d issue-unrecorded kind row")
	if got := attrTexts(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .top-reason`); !slices.Equal(got, []string{"known upstream (2)"}) {
		t.Errorf("7d top reasons = %v", got)
	}
	if got := attrTexts(t, ctx, `#anomalies .anomaly-window[data-window="30d"] .top-reason`); !slices.Equal(got, []string{"known upstream (3)"}) {
		t.Errorf("30d top reasons = %v", got)
	}
	if got := attrTexts(t, ctx, `#anomalies .improvement-signal`); !slices.Equal(got, []string{
		`Reason "known upstream": 3 dismissals (overdue, issue not recorded)`,
	}) {
		t.Errorf("improvement signals = %v", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .anomaly-kind-list`); strings.Contains(got, "None") {
		t.Errorf("7d kind list = %q, should not show None", got)
	}
	if got := queryText(t, ctx, `#anomalies .top-reasons`); strings.Contains(got, "None") {
		t.Errorf("7d top reasons = %q, should not show None", got)
	}

	// Empty windows, kinds, reasons and signals use the fixed empty wording.
	emptyDetails := homepageAnomalyTestSummary(
		1,
		homepageAnomalyTestWindow(0, 0, 0, 0, nil, nil),
		homepageAnomalyTestWindow(0, 0, 0, 0, nil, nil),
		nil,
		nil,
	)
	renderValue(t, ctx, homepageAnomalyTestData(emptyDetails, []any{anomaly}, nil), "example/app")
	if got := attrTexts(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .kind-none`); !slices.Equal(got, []string{"None"}) {
		t.Errorf("empty kind list = %v, want None", got)
	}
	if got := attrTexts(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .top-reason-none`); !slices.Equal(got, []string{"None"}) {
		t.Errorf("empty top reasons = %v, want None", got)
	}
	if got := queryText(t, ctx, `#anomalies .improvement-signals`); got != "No repeated dismissal signal." {
		t.Errorf("empty improvement signals = %q", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (active 1)" {
		t.Errorf("no history heading = %q, want Agent anomalies (active 1)", got)
	}

	// Missing or malformed summary falls back to the active anomaly count.
	renderValue(t, ctx, homepageAnomalyTestData(nil, []any{anomaly}, nil), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (1)" {
		t.Errorf("legacy heading = %q, want Agent anomalies (1)", got)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 0 {
		t.Errorf("legacy summary count = %d, want 0", got)
	}
	renderValue(t, ctx, homepageAnomalyTestData(map[string]any{"active": 1}, []any{anomaly}, nil), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (1)" {
		t.Errorf("malformed summary heading = %q, want Agent anomalies (1)", got)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 0 {
		t.Errorf("malformed summary count = %d, want 0", got)
	}

	// All-zero summary and no active anomalies keep the simple empty state.
	zeroSummary := homepageAnomalyTestSummary(
		0,
		homepageAnomalyTestWindow(0, 0, 0, 0, nil, nil),
		homepageAnomalyTestWindow(0, 0, 0, 0, nil, nil),
		nil,
		nil,
	)
	renderValue(t, ctx, homepageAnomalyTestData(zeroSummary, []any{}, nil), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (0)" {
		t.Errorf("zero summary heading = %q, want Agent anomalies (0)", got)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 0 {
		t.Errorf("zero summary count = %d, want 0", got)
	}
	if got := countNodes(t, ctx, "#anomalies > [data-section-body] > *"); got != 2 {
		t.Errorf("zero summary body children = %d, want note and empty line", got)
	}
	if got := queryText(t, ctx, "#anomalies [data-empty]"); got != "No anomalies." {
		t.Errorf("zero summary empty state = %q", got)
	}

	// History-only summary with no active anomalies shows before No anomalies.
	historySummary := homepageAnomalyTestSummary(
		0,
		homepageAnomalyTestWindow(
			2, 1, 1, 0,
			[]any{map[string]any{"kind": "overdue", "raised": 2, "cleared": 1, "dismissed": 1, "recurring": 0}},
			nil,
		),
		homepageAnomalyTestWindow(2, 1, 1, 0, nil, nil),
		nil,
		nil,
	)
	renderValue(t, ctx, homepageAnomalyTestData(historySummary, []any{}, nil), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (active 0 · 7d cleared 1, dismissed 1 · main overdue)" {
		t.Errorf("history-only heading = %q", got)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 1 {
		t.Errorf("history-only summary count = %d, want 1", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const body = document.querySelector("#anomalies > [data-section-body]");
		const note = body ? body.querySelector(":scope > .anomalies-note") : null;
		const summaryNode = body ? body.querySelector(":scope > .anomaly-summary") : null;
		const empty = body ? body.querySelector(":scope > [data-empty]") : null;
		return Boolean(note && summaryNode && empty &&
			(note.compareDocumentPosition(summaryNode) & Node.DOCUMENT_POSITION_FOLLOWING) &&
			(summaryNode.compareDocumentPosition(empty) & Node.DOCUMENT_POSITION_FOLLOWING) &&
			empty.textContent === "No anomalies.");
	})()`); !got {
		t.Error("history-only summary should come after the note and before No anomalies.")
	}
}

type anomalyCardState struct {
	ID           string   `json:"id"`
	AnomalyIDs   string   `json:"anomalyIds"`
	Labels       []string `json:"labels"`
	Recipients   string   `json:"recipients"`
	LastRecorded string   `json:"lastRecorded"`
	Discovered   string   `json:"discovered"`
	Age          string   `json:"age"`
	AgeData      string   `json:"ageData"`
	NextStep     string   `json:"nextStep"`
	CloseWhen    string   `json:"closeWhen"`
	Recurrence   string   `json:"recurrence"`
	Related      string   `json:"related"`
	Improvement  string   `json:"improvement"`
	Status       string   `json:"status"`
	Unassigned   string   `json:"unassigned"`
	Item         string   `json:"item"`
}

func readAnomalyCard(t *testing.T, ctx context.Context, selector string) anomalyCardState {
	t.Helper()
	return evalValue[anomalyCardState](t, ctx, fmt.Sprintf(`(() => {
		const card = document.querySelector(%s);
		if (!card) return {};
		const text = (selector) => {
			const node = card.querySelector(selector);
			return node ? (node.textContent || "") : "";
		};
		const ageNode = card.querySelector("dd.age-grade");
		const marker = card.querySelector(".unassigned-marker");
		return {
			id: card.dataset.id || "",
			anomalyIds: card.dataset.anomalyIds || "",
			labels: Array.from(card.querySelectorAll("dl.fields dt")).map((dt) => dt.textContent || ""),
			recipients: text("dd.recipients"),
			lastRecorded: text("dd.last-recorded"),
			discovered: text("dd.since"),
			age: ageNode ? (ageNode.textContent || "") : "",
			ageData: ageNode ? (ageNode.dataset.age || "") : "",
			nextStep: text("dd.next-step"),
			closeWhen: text("dd.close-when"),
			recurrence: text("dd.recurrence"),
			related: text("dd.related-dismiss-reason"),
			improvement: text("dd.improvement-tracker"),
			status: text(".agent-status"),
			unassigned: marker ? (marker.textContent || "") : "",
			item: text("dd.item-field"),
		};
	})()`, jsLiteral(selector)))
}

// TestHomepageAnomalyConvergenceGroupsDuplicatesAndCards checks grouping,
// ordering, deduplication, card fields, age grades, session activity, actions
// and keyboard activation.
func TestHomepageAnomalyConvergenceGroupsDuplicatesAndCards(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	unitItem := homepageLowerItem(17, "unit", "Example unit", "example/app#17", "In progress")
	anomalies := []any{
		homepageAnomalyTestEntry("example/app", 13, "overdue", "same duplicate", "2026-12-17T09:50:00+08:00", []any{"engineer-1", "architect"}, nil),
		homepageAnomalyTestEntry("example/app", 10, "overdue", "same duplicate", "2026-12-17T09:30:00+08:00", []any{"architect", "engineer-1"}, unitItem),
		homepageAnomalyTestEntry("example/app", 7, "overdue", "same duplicate", "2026-12-17T09:00:00+08:00", []any{"engineer-1", "architect"}, unitItem),
		homepageAnomalyTestEntry("example/app", 11, "overdue", "different text", "2026-12-17T09:45:00+08:00", []any{"architect", "engineer-1"}, unitItem),
		homepageAnomalyTestEntry("example/app", 20, "rules-invalid", "Rules are invalid", "2026-12-16T09:00:00+08:00", []any{}, nil),
		homepageAnomalyTestEntry("example/app", 21, "content-incorrect", "Bad content", "", []any{}, nil),
		homepageAnomalyTestEntry("example/app", 22, "mystery-kind", "Mystery", "2026-12-17T08:00:00+08:00", []any{}, nil),
		homepageAnomalyTestEntry("example/app", 23, "mystery-kind", "Mystery assigned", "2026-12-17T08:15:00+08:00", []any{"architect"}, nil),
		homepageAnomalyTestEntry("example/app", 30, "external-unreadable", "Cannot read", "2026-12-17T08:30:00+08:00", []any{"ghost"}, nil),
	}
	details := []any{
		map[string]any{
			"id": 7, "recurrence": 1, "related_dismiss_reason": "known upstream",
			"related_dismiss_count": 2, "improvement_reason": "known upstream", "improvement_dismissed": 2,
		},
		map[string]any{
			"id": 10, "recurrence": 2, "related_dismiss_reason": "known upstream",
			"related_dismiss_count": 2, "improvement_reason": "known upstream", "improvement_dismissed": 2,
		},
		map[string]any{
			"id": 11, "recurrence": 0, "related_dismiss_reason": "transient",
			"related_dismiss_count": 1, "improvement_reason": "noise", "improvement_dismissed": 1,
		},
	}
	summary := homepageAnomalyTestSummary(
		len(anomalies),
		homepageAnomalyTestWindow(len(anomalies), 0, 0, 0, nil, nil),
		homepageAnomalyTestWindow(len(anomalies), 0, 0, 0, nil, nil),
		nil,
		details,
	)
	sessions := []any{
		homepageAnomalyTestSession("architect", "2026-12-17T09:30:00+08:00"),
		homepageAnomalyTestSession("engineer-1", nil),
	}
	renderValue(t, ctx, homepageAnomalyTestData(summary, anomalies, sessions), "example/app")
	expandSection(t, ctx, "anomalies")

	wantKeys := []string{
		"anomaly-group:example/app:rules-invalid:unassigned",
		"anomaly-group:example/app:mystery-kind:unassigned",
		"anomaly-group:example/app:mystery-kind:architect",
		"anomaly-group:example/app:external-unreadable:ghost",
		"anomaly-group:example/app:overdue:architect,engineer-1",
		"anomaly-group:example/app:content-incorrect:unassigned",
	}
	if got := attrValues(t, ctx, "#anomalies details.anomaly-group", "key"); !slices.Equal(got, wantKeys) {
		t.Errorf("anomaly group keys = %v, want %v", got, wantKeys)
	}
	if got := evalValue[int](t, ctx, `Array.from(document.querySelectorAll("#anomalies details.anomaly-group")).filter((d) => d.open).length`); got != 0 {
		t.Errorf("open anomaly groups by default = %d, want 0", got)
	}
	if got := queryText(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:rules-invalid:unassigned"] > summary .anomaly-group-recipients`); got != "Unassigned" {
		t.Errorf("unassigned group recipients = %q", got)
	}
	if got := attrValues(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:rules-invalid:unassigned"]`, "recipients"); !slices.Equal(got, []string{"unassigned"}) {
		t.Errorf("unassigned group data-recipients = %v", got)
	}
	if got := queryText(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:rules-invalid:unassigned"] > summary .anomaly-group-age`); got != "oldest stalled" {
		t.Errorf("unassigned group age = %q, want oldest stalled", got)
	}
	if got := queryText(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:content-incorrect:unassigned"] > summary .anomaly-group-age`); got != "oldest unknown" {
		t.Errorf("unknown age group = %q, want oldest unknown", got)
	}

	overdue := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:overdue:architect,engineer-1"]`
	clickAnomalyGroupSummary(t, ctx, overdue+" > summary.anomaly-group-summary")
	if got := evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s).open`, jsLiteral(overdue))); !got {
		t.Fatal("overdue group did not open on click")
	}
	groupSummary := queryText(t, ctx, overdue+" > summary.anomaly-group-summary")
	for _, want := range []string{"example/app", "Anomaly: overdue", "4 active", "Handled by architect, engineer-1", "oldest aging"} {
		assertContains(t, groupSummary, want, "overdue group summary")
	}
	if got := attrValues(t, ctx, overdue+" article.anomaly", "id"); !slices.Equal(got, []string{"7", "11", "13"}) {
		t.Errorf("overdue group card ids = %v, want [7 11 13]", got)
	}
	if got := attrValues(t, ctx, overdue+" article.anomaly", "anomalyIds"); !slices.Equal(got, []string{"7,10", "11", "13"}) {
		t.Errorf("overdue group data-anomaly-ids = %v, want [7,10 11 13]", got)
	}

	wantLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	card7 := readAnomalyCard(t, ctx, overdue+` article.anomaly[data-id="7"]`)
	if !slices.Equal(card7.Labels, wantLabels) {
		t.Errorf("card 7 labels = %v, want %v", card7.Labels, wantLabels)
	}
	if card7.AnomalyIDs != "7,10" {
		t.Errorf("card 7 data-anomaly-ids = %q, want 7,10", card7.AnomalyIDs)
	}
	assertContains(t, card7.Item, "Unit 17", "card 7 item")
	assertContains(t, card7.Item, "Example unit", "card 7 item")
	assertContains(t, card7.Item, "#17", "card 7 item")
	assertNotContains(t, card7.Item, "example/app#17", "card 7 single-project dedupe")
	if got := evalValue[string](t, ctx, `document.querySelector(`+jsLiteral(overdue+` article.anomaly[data-id="7"] .item-field .item-issue`)+`).getAttribute("title") || ""`); got != "example/app#17" {
		t.Errorf("card 7 item issue title = %q, want example/app#17", got)
	}
	if card7.Recipients != "architect, engineer-1" {
		t.Errorf("card 7 handled by = %q", card7.Recipients)
	}
	if card7.LastRecorded != "architect: 2026-12-17 01:30:00 UTC+00:00; engineer-1: Never" {
		t.Errorf("card 7 last recorded = %q", card7.LastRecorded)
	}
	if card7.Discovered != "discovered 1 hour ago" {
		t.Errorf("card 7 discovered = %q", card7.Discovered)
	}
	if card7.Age != "aging" || card7.AgeData != "aging" {
		t.Errorf("card 7 age = %q data-age = %q, want aging", card7.Age, card7.AgeData)
	}
	if card7.NextStep != "Complete the expected event or report the blocker." {
		t.Errorf("card 7 next step = %q", card7.NextStep)
	}
	if card7.CloseWhen != "The expected event is recorded or the item ends." {
		t.Errorf("card 7 close when = %q", card7.CloseWhen)
	}
	if card7.Recurrence != "Recurred 2 times" {
		t.Errorf("card 7 recurrence = %q", card7.Recurrence)
	}
	if card7.Related != "known upstream (2 dismissals)" {
		t.Errorf("card 7 related dismiss reason = %q", card7.Related)
	}
	if card7.Improvement != `Rule improvement candidate: reason "known upstream" dismissed 2 times` {
		t.Errorf("card 7 improvement tracker = %q", card7.Improvement)
	}
	if card7.Status != "Active, handled by session" || card7.Unassigned != "" {
		t.Errorf("card 7 status/unassigned = %q/%q", card7.Status, card7.Unassigned)
	}

	card11 := readAnomalyCard(t, ctx, overdue+` article.anomaly[data-id="11"]`)
	if card11.Age != "fresh" || card11.Discovered != "discovered 15 minutes ago" {
		t.Errorf("card 11 age/discovered = %q/%q", card11.Age, card11.Discovered)
	}
	if card11.Recurrence != "First occurrence" {
		t.Errorf("card 11 recurrence = %q", card11.Recurrence)
	}
	if card11.Related != "transient (1 dismissal)" {
		t.Errorf("card 11 related dismiss reason = %q", card11.Related)
	}
	if card11.Improvement != `Rule improvement candidate: reason "noise" dismissed 1 time` {
		t.Errorf("card 11 improvement tracker = %q", card11.Improvement)
	}

	card13 := readAnomalyCard(t, ctx, overdue+` article.anomaly[data-id="13"]`)
	if card13.Age != "fresh" || card13.Discovered != "discovered 10 minutes ago" {
		t.Errorf("card 13 age/discovered = %q/%q", card13.Age, card13.Discovered)
	}
	if card13.Related != "None" || card13.Improvement != "No repeated dismissal signal." {
		t.Errorf("card 13 related/improvement = %q/%q", card13.Related, card13.Improvement)
	}

	rulesGroup := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:rules-invalid:unassigned"]`
	openAnomalySummaryGroup(t, ctx, rulesGroup)
	card20 := readAnomalyCard(t, ctx, rulesGroup+` article.anomaly[data-id="20"]`)
	if card20.Recipients != "None" || card20.LastRecorded != "None" {
		t.Errorf("card 20 handled/last recorded = %q/%q", card20.Recipients, card20.LastRecorded)
	}
	if card20.Age != "stalled" || card20.AgeData != "stalled" {
		t.Errorf("card 20 age = %q data-age = %q", card20.Age, card20.AgeData)
	}
	if card20.Status != "Active, no session assigned yet" || card20.Unassigned != "Unassigned" {
		t.Errorf("card 20 status/unassigned = %q/%q", card20.Status, card20.Unassigned)
	}
	if card20.NextStep != "Assign an owner or assignee session to handle it." {
		t.Errorf("card 20 next step = %q", card20.NextStep)
	}
	if card20.CloseWhen != "The rules file parses and validates." {
		t.Errorf("card 20 close when = %q", card20.CloseWhen)
	}

	unknownGroup := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:content-incorrect:unassigned"]`
	openAnomalySummaryGroup(t, ctx, unknownGroup)
	card21 := readAnomalyCard(t, ctx, unknownGroup+` article.anomaly[data-id="21"]`)
	if card21.Age != "unknown" || card21.AgeData != "unknown" || card21.Discovered != "Discovery time unknown" {
		t.Errorf("card 21 age/discovered = %q/%q/%q", card21.Age, card21.AgeData, card21.Discovered)
	}
	if card21.CloseWhen != "The reported content matches the ledger." {
		t.Errorf("card 21 close when = %q", card21.CloseWhen)
	}

	assignedMystery := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:mystery-kind:architect"]`
	openAnomalySummaryGroup(t, ctx, assignedMystery)
	card23 := readAnomalyCard(t, ctx, assignedMystery+` article.anomaly[data-id="23"]`)
	if card23.NextStep != "Have the responsible session inspect the anomaly." {
		t.Errorf("card 23 next step = %q", card23.NextStep)
	}
	if card23.CloseWhen != "The anomaly clears or is dismissed with a reason." {
		t.Errorf("card 23 close when = %q", card23.CloseWhen)
	}

	ghostGroup := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:external-unreadable:ghost"]`
	openAnomalySummaryGroup(t, ctx, ghostGroup)
	card30 := readAnomalyCard(t, ctx, ghostGroup+` article.anomaly[data-id="30"]`)
	if card30.LastRecorded != "ghost: Activity unknown" {
		t.Errorf("card 30 last recorded = %q, want ghost: Activity unknown", card30.LastRecorded)
	}
	if card30.NextStep != "Restore external access or check credentials." {
		t.Errorf("card 30 next step = %q", card30.NextStep)
	}
	if card30.CloseWhen != "The external source becomes readable." {
		t.Errorf("card 30 close when = %q", card30.CloseWhen)
	}

	// Native summary keyboard activation toggles the unassigned group.
	if !evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector('#anomalies details[data-key="anomaly-group:example/app:mystery-kind:unassigned"] > summary');
		if (!summary) return false;
		summary.focus();
		return document.activeElement === summary;
	})()`) {
		t.Fatal("failed to focus anomaly group summary")
	}
	press := func(keys string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.KeyEvent(keys)); err != nil {
			t.Fatalf("key event %q failed: %v", keys, err)
		}
	}
	groupOpen := func(key string) bool {
		return evalValue[bool](t, ctx, fmt.Sprintf(
			`document.querySelector(%s).open`, jsLiteral("#anomalies details[data-key=\""+key+"\"]"),
		))
	}
	mysteryKey := "anomaly-group:example/app:mystery-kind:unassigned"
	press("\r")
	if !groupOpen(mysteryKey) {
		t.Error("Enter did not open anomaly group")
	}
	press(" ")
	if groupOpen(mysteryKey) {
		t.Error("Space did not close anomaly group")
	}
	press(" ")
	if !groupOpen(mysteryKey) {
		t.Error("second Space did not open anomaly group")
	}
	press("\r")
	if groupOpen(mysteryKey) {
		t.Error("second Enter did not close anomaly group")
	}
	if got := evalValue[string](t, ctx, `document.activeElement && document.activeElement.dataset ? (document.activeElement.dataset.focusKey || "") : ""`); got != mysteryKey {
		t.Errorf("focus key after keyboard toggles = %q, want %q", got, mysteryKey)
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 1 {
		t.Errorf("summary count with cards = %d, want 1", got)
	}
}

// TestHomepageAnomalyConvergenceProjectFilter checks anomalies and groups are
// filtered by project while all-project view keeps every project.
func TestHomepageAnomalyConvergenceProjectFilter(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	anomalies := []any{
		homepageAnomalyTestEntry("a/proj", 1, "external-unreadable", "A unreadable", "2026-12-17T09:00:00+08:00", []any{}, nil),
		homepageAnomalyTestEntry("b/proj", 2, "rules-invalid", "B invalid", "2026-12-17T08:00:00+08:00", []any{"architect"}, nil),
	}
	data := homepageAnomalyTestData(nil, anomalies, nil)
	data["projects"] = []any{"a/proj", "b/proj"}

	renderValue(t, ctx, data, "a/proj")
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("a/proj anomaly ids = %v, want [1]", got)
	}
	if got := attrValues(t, ctx, "#anomalies details.anomaly-group", "project"); !slices.Equal(got, []string{"a/proj"}) {
		t.Errorf("a/proj group projects = %v, want [a/proj]", got)
	}
	if got := queryText(t, ctx, "#anomalies article.anomaly span.kind-tag.anomaly-tag"); got != "Anomaly: cannot read external system" {
		t.Errorf("a/proj external-unreadable label = %q", got)
	}

	renderValue(t, ctx, data, "B/PROJ")
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("B/PROJ anomaly ids = %v, want [2]", got)
	}
	if got := attrTexts(t, ctx, "#anomalies details.anomaly-group > summary .anomaly-group-recipients"); !slices.Equal(got, []string{"Handled by architect"}) {
		t.Errorf("B/PROJ group recipients = %v", got)
	}

	renderValue(t, ctx, data, "")
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"2", "1"}) {
		t.Errorf("all-project anomaly ids = %v, want [2 1] by oldest since", got)
	}
}

type anomalyNarrowMetrics struct {
	ScrollWidth int     `json:"scrollWidth"`
	InnerWidth  int     `json:"innerWidth"`
	MaxRight    float64 `json:"maxRight"`
}

// TestHomepageAnomalyConvergenceNarrowLayoutAndEscaping checks narrow wrapping
// and literal untrusted text in summary, group summary and cards.
func TestHomepageAnomalyConvergenceNarrowLayoutAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	item := homepageLowerItem(17, "unit", quoted, evilImg, "In progress")
	anomaly := homepageAnomalyTestEntry(
		"example/app", 1, "overdue", evilScript,
		"2026-12-17T09:00:00+08:00", []any{evilImg, "architect"}, item,
	)
	summary := homepageAnomalyTestSummary(
		1,
		homepageAnomalyTestWindow(
			1, 0, 2, 0,
			[]any{map[string]any{"kind": "overdue", "raised": 1, "cleared": 0, "dismissed": 2, "recurring": 0}},
			[]any{map[string]any{"reason": evilImg, "dismissed": 2, "kinds": []any{"overdue"}}},
		),
		homepageAnomalyTestWindow(1, 0, 2, 0, nil, nil),
		[]any{map[string]any{
			"reason": evilScript, "dismissed": 2, "kinds": []any{evilScript},
			"last_at": "2026-12-17T09:00:00+08:00",
		}},
		[]any{map[string]any{
			"id": 1, "recurrence": 1, "related_dismiss_reason": evilImg,
			"related_dismiss_count": 2, "improvement_reason": evilScript, "improvement_dismissed": 2,
		}},
	)
	sessions := []any{homepageAnomalyTestSession(evilImg, "2026-12-17T09:30:00+08:00")}
	renderValue(t, ctx, homepageAnomalyTestData(summary, []any{anomaly}, sessions), "example/app")
	expandSection(t, ctx, "anomalies")
	evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector("#anomalies details.anomaly-group > summary.anomaly-group-summary");
		if (!summary) return false;
		if (!summary.parentElement.open) summary.click();
		return summary.parentElement.open;
	})()`)

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in anomaly data was executed")
	}
	if n := countNodes(t, ctx, "#anomalies script, #anomalies img, #anomalies b"); n != 0 {
		t.Errorf("HTML in anomaly data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#anomalies")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, text, want, "anomaly escaped text")
	}
	metrics := evalValue[anomalyNarrowMetrics](t, ctx, `(() => {
		const nodes = Array.from(document.querySelectorAll("#anomalies .anomaly-summary, #anomalies .anomaly-group-summary, #anomalies article.anomaly"));
		const maxRight = nodes.reduce((value, node) => Math.max(value, node.getBoundingClientRect().right), 0);
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			maxRight: maxRight,
		};
	})()`)
	if metrics.InnerWidth != 360 {
		t.Errorf("viewport width = %d, want 360", metrics.InnerWidth)
	}
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("scrollWidth = %d, greater than viewport %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if metrics.MaxRight > float64(metrics.InnerWidth)+0.5 {
		t.Errorf("anomaly content right = %.1f, wider than viewport %d", metrics.MaxRight, metrics.InnerWidth)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageAnomalyConvergenceRefreshFailureAndClicks checks default
// collapse, click activation without new requests, and open/focus preservation
// across refresh and display failure rollback.
func TestHomepageAnomalyConvergenceRefreshFailureAndClicks(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	groupKey := "anomaly-group:example/app:overdue:architect"
	summary := homepageAnomalyTestSummary(
		1,
		homepageAnomalyTestWindow(
			1, 0, 0, 0,
			[]any{map[string]any{"kind": "overdue", "raised": 1, "cleared": 0, "dismissed": 0, "recurring": 0}},
			nil,
		),
		homepageAnomalyTestWindow(1, 0, 0, 0, nil, nil),
		nil,
		[]any{map[string]any{"id": 1, "recurrence": 0, "related_dismiss_reason": "", "related_dismiss_count": 0, "improvement_reason": "", "improvement_dismissed": 0}},
	)
	anomalyDoc := func(text string) map[string]any {
		anomaly := homepageAnomalyTestEntry(
			"example/app", 1, "overdue", text,
			"2026-12-17T09:00:00+08:00", []any{"architect"}, nil,
		)
		return homepageAnomalyTestData(
			summary, []any{anomaly},
			[]any{homepageAnomalyTestSession("architect", "2026-12-17T09:30:00+08:00")},
		)
	}
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, anomalyDoc("Initial anomaly text")))
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	expandSection(t, ctx, "anomalies")
	groupSelector := fmt.Sprintf(`#anomalies details.anomaly-group[data-key=%s]`, jsLiteral(groupKey))
	if got := evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s).open`, jsLiteral(groupSelector))); got {
		t.Fatal("anomaly group should start collapsed")
	}
	beforeRequests := appFetch(t, ctx)
	clickAnomalyGroupSummary(t, ctx, groupSelector+` > summary.anomaly-group-summary`)
	evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector("#anomalies details.anomaly-group > summary.anomaly-group-summary");
		if (!summary) return false;
		summary.focus();
		return document.activeElement === summary;
	})()`)
	settleAppFrames(t, ctx)
	if got := evalValue[bool](t, ctx, fmt.Sprintf(`document.querySelector(%s).open`, jsLiteral(groupSelector))); !got {
		t.Fatal("anomaly group did not open on click")
	}
	if after := appFetch(t, ctx); after.Count != beforeRequests.Count {
		t.Fatalf("clicking anomaly group made a new fetch: count %d -> %d", beforeRequests.Count, after.Count)
	}

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, anomalyDoc("Refreshed anomaly text")))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)

	refreshed := evalValue[struct {
		Open        bool   `json:"open"`
		ActiveFocus string `json:"activeFocus"`
		Text        string `json:"text"`
		Expanded    string `json:"expanded"`
		BodyHidden  bool   `json:"bodyHidden"`
	}](t, ctx, `(() => {
		const group = document.querySelector("#anomalies details.anomaly-group");
		const card = document.querySelector("#anomalies article.anomaly[data-id=\"1\"]");
		const text = card ? card.querySelector("p.text") : null;
		const toggle = document.querySelector("#anomalies .section-toggle");
		const body = document.getElementById("anomalies-body");
		return {
			open: Boolean(group && group.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			text: text ? (text.textContent || "") : "",
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: Boolean(body && body.hidden),
		};
	})()`)
	if !refreshed.Open {
		t.Error("refresh lost anomaly group open state")
	}
	if refreshed.ActiveFocus != groupKey {
		t.Errorf("focus after refresh = %q, want %q", refreshed.ActiveFocus, groupKey)
	}
	if refreshed.Text != "Refreshed anomaly text" {
		t.Errorf("refreshed anomaly text = %q", refreshed.Text)
	}
	if refreshed.Expanded != "true" || refreshed.BodyHidden {
		t.Errorf("Agent anomalies section state after refresh = %q hidden=%v", refreshed.Expanded, refreshed.BodyHidden)
	}
	if after := appFetch(t, ctx); after.Count != beforeRequests.Count+1 {
		t.Errorf("refresh fetch count = %d, want %d", after.Count, beforeRequests.Count+1)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (active 1 · main overdue)" {
		t.Errorf("refreshed heading = %q", got)
	}

	beforeContents := appSectionContents(t, ctx)
	beforeStates := appSectionStates(t, ctx)
	beforeSettled = appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__anomalyAppOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "stats") {
				throw new Error("display failed after anomalies");
			}
			return window.__anomalyAppOrigGetElementById(id);
		};
		return true;
	})()`)
	replyApp(t, third, http.StatusOK, "application/json", marshalDocument(t, anomalyDoc("Changed during failure")))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__anomalyAppOrigGetElementById;
		delete window.__anomalyAppOrigGetElementById;
		return true;
	})()`)
	restoreConsoleErrorCapture(t, ctx)

	afterContents := appSectionContents(t, ctx)
	if len(afterContents) != len(beforeContents) {
		t.Fatalf("section count after rollback = %d, want %d", len(afterContents), len(beforeContents))
	}
	for i := range beforeContents {
		if afterContents[i].ID != beforeContents[i].ID || afterContents[i].HTML != beforeContents[i].HTML ||
			afterContents[i].Hidden != beforeContents[i].Hidden {
			t.Errorf("section %s differs after display failure rollback", beforeContents[i].ID)
		}
	}
	if got := appSectionStates(t, ctx); !slices.Equal(got, beforeStates) {
		t.Errorf("section states after rollback = %+v, want %+v", got, beforeStates)
	}
	if got := evalValue[bool](t, ctx, `Boolean(document.querySelector("#anomalies details.anomaly-group")?.open)`); !got {
		t.Error("rollback lost anomaly group open state")
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="1"] p.text`); got != "Refreshed anomaly text" {
		t.Errorf("rollback anomaly text = %q, want Refreshed anomaly text", got)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed after anomalies") {
		t.Errorf("console errors on display failure = %v", errors)
	}
}
