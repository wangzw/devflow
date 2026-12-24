package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func homepageShelvedChange(
	source string, sequence, failures any, lastError any, firstFailed, lastFailed any,
) map[string]any {
	return map[string]any{
		"source":          source,
		"sequence":        sequence,
		"failures":        failures,
		"last_error":      lastError,
		"first_failed_at": firstFailed,
		"last_failed_at":  lastFailed,
	}
}

func homepageShelvedData(changes any) map[string]any {
	data := homepageNTData(nil, nil, nil, nil)
	data["shelved_changes"] = changes
	return data
}

// TestHomepageShelvedChanges checks projectless shelved changes render in
// Agent anomalies after the note and before the summary, with mapped fields,
// stable order, local times, project independence, refresh updates, literal
// text and a 360px-safe layout.
func TestHomepageShelvedChanges(t *testing.T) {
	t.Parallel()
	ctx := openRenderPageInTimezone(t, "America/Phoenix")

	good1 := homepageShelvedChange(
		"ledger", 2, 1, "ledger early",
		"2026-12-17T08:00:00+08:00", "2026-12-17T09:00:00+08:00",
	)
	good2 := homepageShelvedChange(
		"ledger", 5, 2, "ledger later",
		"2026-12-16T20:00:00+08:00", "2026-12-17T01:00:00+08:00",
	)
	good3 := homepageShelvedChange(
		"train", 7, 4, "train failed",
		"2026-12-17T09:30:00+08:00", "2026-12-17T10:00:00+08:00",
	)
	changes := []any{
		map[string]any{"source": "broken"},
		nil,
		good1,
		map[string]any{"source": "ledger", "sequence": nil, "failures": 1},
		good2,
		map[string]any{"source": "", "sequence": 1, "failures": 1},
		good3,
		map[string]any{"source": "ledger", "sequence": 9, "failures": "x"},
	}
	data := homepageShelvedData(changes)
	renderValue(t, ctx, data, "example/app")
	expandSection(t, ctx, "anomalies")

	if got := countNodes(t, ctx, "#anomalies .shelved-changes"); got != 1 {
		t.Fatalf("shelved changes blocks = %d, want 1", got)
	}
	if got := queryText(t, ctx, "#anomalies .shelved-changes-title"); got != "Shelved notification changes without a project (3)" {
		t.Errorf("shelved changes title = %q", got)
	}
	wantKeys := []string{"shelved:ledger:2", "shelved:ledger:5", "shelved:train:7"}
	if got := attrValues(t, ctx, "#anomalies li.shelved-change[data-key]", "key"); !slices.Equal(got, wantKeys) {
		t.Errorf("shelved change keys = %v, want %v", got, wantKeys)
	}
	wantTexts := []string{
		"ledger Sequence: 2 Failures: 1 Last error: ledger early " +
			"First failed: 2026-12-16 17:00:00 UTC-07:00 Last failed: 2026-12-16 18:00:00 UTC-07:00",
		"ledger Sequence: 5 Failures: 2 Last error: ledger later " +
			"First failed: 2026-12-16 05:00:00 UTC-07:00 Last failed: 2026-12-16 10:00:00 UTC-07:00",
		"train Sequence: 7 Failures: 4 Last error: train failed " +
			"First failed: 2026-12-16 18:30:00 UTC-07:00 Last failed: 2026-12-16 19:00:00 UTC-07:00",
	}
	if got := attrTexts(t, ctx, "#anomalies li.shelved-change"); !slices.Equal(got, wantTexts) {
		t.Errorf("shelved change rows = %v, want %v", got, wantTexts)
	}
	text := queryText(t, ctx, "#anomalies .shelved-changes")
	assertNotContains(t, text, "08:00:00", "shelved changes local time")
	assertNotContains(t, text, "2026-12-17 08:00:00", "shelved changes local time")

	// Project selection does not hide or change projectless changes.
	for _, project := range []string{"", "example/app", "other/project"} {
		renderValue(t, ctx, data, project)
		if got := attrValues(t, ctx, "#anomalies li.shelved-change[data-key]", "key"); !slices.Equal(got, wantKeys) {
			t.Errorf("project %q shelved change keys = %v, want %v", project, got, wantKeys)
		}
		if got := queryText(t, ctx, "#anomalies .shelved-changes-title"); got != "Shelved notification changes without a project (3)" {
			t.Errorf("project %q title = %q", project, got)
		}
	}

	// Missing, non-array, empty and malformed lists render no block.
	for name, value := range map[string]any{
		"missing":    nil,
		"empty":      []any{},
		"non-array":  "bad",
		"null entry": []any{nil},
		"malformed":  []any{map[string]any{"source": "ledger", "sequence": 1}},
	} {
		d := homepageNTData(nil, nil, nil, nil)
		if value != nil {
			d["shelved_changes"] = value
		}
		renderValue(t, ctx, d, "example/app")
		if got := countNodes(t, ctx, "#anomalies .shelved-changes"); got != 0 {
			t.Errorf("%s shelved changes nodes = %d, want 0", name, got)
		}
		if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != homepageAnomalyNote {
			t.Errorf("%s anomalies note = %q", name, got)
		}
	}

	// Empty state order is note, shelved changes, then No anomalies; counts do
	// not include shelved changes.
	emptyData := homepageNTData(nil, nil, nil, []any{})
	emptyData["shelved_changes"] = []any{good1, good2, good3}
	renderValue(t, ctx, emptyData, "example/app")
	order := evalValue[[]string](t, ctx, `Array.from(
		document.querySelector("#anomalies > [data-section-body]").children
	).map((el) => el.className || el.tagName.toLowerCase())`)
	if !slices.Equal(order, []string{"anomalies-note", "shelved-changes", "empty"}) {
		t.Errorf("empty anomalies order = %v", order)
	}
	if got := queryText(t, ctx, "#anomalies [data-empty]"); got != "No anomalies." {
		t.Errorf("empty anomalies line = %q, want No anomalies.", got)
	}
	if got := queryText(t, ctx, "#anomalies [data-section-count]"); got != "(0)" {
		t.Errorf("empty anomalies count = %q, want (0)", got)
	}
	if got := queryText(t, ctx, `#overview [data-overview-key="anomalies"] .overview-count`); got != "0" {
		t.Errorf("empty overview Active anomalies = %q, want 0", got)
	}

	// With a summary and an active anomaly the shelved block stays between the
	// note and the summary and leaves the section and overview counts alone.
	anomaly := map[string]any{
		"project": "example/app", "id": 4, "kind": "overdue", "item": nil,
		"text": "Anomaly 4", "since": "2026-12-17T09:00:00+08:00",
		"recipients": []any{"architect"},
	}
	emptyWindow := func() map[string]any {
		return map[string]any{
			"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0,
			"by_kind": []any{}, "top_dismiss_reasons": []any{},
		}
	}
	summary := map[string]any{
		"active":              1,
		"windows":             map[string]any{"7d": emptyWindow(), "30d": emptyWindow()},
		"improvement_signals": []any{},
		"active_details":      []any{},
	}
	baseline := homepageNTData(nil, nil, nil, []any{anomaly})
	baseline["anomaly_summary"] = summary
	renderValue(t, ctx, baseline, "example/app")
	baseCount := queryText(t, ctx, "#anomalies [data-section-count]")
	baseOverview := queryText(t, ctx, `#overview [data-overview-key="anomalies"] .overview-count`)

	withShelved := homepageNTData(nil, nil, nil, []any{anomaly})
	withShelved["anomaly_summary"] = summary
	withShelved["shelved_changes"] = []any{good1, good2, good3}
	renderValue(t, ctx, withShelved, "example/app")
	order = evalValue[[]string](t, ctx, `Array.from(
		document.querySelector("#anomalies > [data-section-body]").children
	).map((el) => el === document.querySelector("#anomalies .anomaly-summary")
		? "anomaly-summary" : (el.className || el.tagName.toLowerCase()))`)
	if !slices.Equal(order, []string{"anomalies-note", "shelved-changes", "anomaly-summary", "anomaly-group"}) {
		t.Errorf("ordered anomalies body = %v", order)
	}
	if got := queryText(t, ctx, "#anomalies [data-section-count]"); got != baseCount {
		t.Errorf("anomalies count with shelved changes = %q, want %q", got, baseCount)
	}
	if got := queryText(t, ctx, `#overview [data-overview-key="anomalies"] .overview-count`); got != baseOverview {
		t.Errorf("overview Active anomalies with shelved changes = %q, want %q", got, baseOverview)
	}

	// Refresh adds, changes, updates times and removes the block; other sections
	// keep their nodes.
	refreshData := homepageShelvedData([]any{good1, good2, good3})
	renderValue(t, ctx, refreshData, "example/app")
	if got := evalValue[bool](t, ctx, `(() => {
		window.__shelvedNeedsNode = document.querySelector("#needs-body .empty");
		return Boolean(window.__shelvedNeedsNode);
	})()`); !got {
		t.Fatal("failed to capture unchanged section node")
	}
	good1["first_failed_at"] = "2026-12-17T07:00:00+08:00"
	renderValue(t, ctx, refreshData, "example/app")
	if got := queryText(t, ctx, `#anomalies li.shelved-change[data-key="shelved:ledger:2"] .shelved-first-failed`); got != "First failed: 2026-12-16 16:00:00 UTC-07:00" {
		t.Errorf("updated first failed time = %q", got)
	}
	good1["failures"] = 9
	good1["last_error"] = "ledger newer"
	refreshData["shelved_changes"] = []any{good1, good3}
	renderValue(t, ctx, refreshData, "example/app")
	if got := queryText(t, ctx, "#anomalies .shelved-changes-title"); got != "Shelved notification changes without a project (2)" {
		t.Errorf("refreshed title = %q", got)
	}
	if got := attrValues(t, ctx, "#anomalies li.shelved-change[data-key]", "key"); !slices.Equal(got, []string{"shelved:ledger:2", "shelved:train:7"}) {
		t.Errorf("refreshed keys = %v", got)
	}
	if got := queryText(t, ctx, `#anomalies li.shelved-change[data-key="shelved:ledger:2"]`); !strings.Contains(got, "Failures: 9") || !strings.Contains(got, "Last error: ledger newer") {
		t.Errorf("refreshed row = %q", got)
	}
	refreshData["shelved_changes"] = []any{}
	renderValue(t, ctx, refreshData, "example/app")
	if got := countNodes(t, ctx, "#anomalies .shelved-changes"); got != 0 {
		t.Errorf("shelved changes after clearing = %d, want 0", got)
	}
	if got := evalValue[bool](t, ctx, `window.__shelvedNeedsNode === document.querySelector("#needs-body .empty")`); !got {
		t.Error("needs section was rebuilt when only shelved changes changed")
	}

	// Untrusted error text is literal; empty error and unknown times fall back.
	const (
		evilScript = `<script>window.__xss = "shelved"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'shelved-img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	escapeData := homepageShelvedData([]any{
		homepageShelvedChange("ledger", 1, 2, evilScript+" "+quoted, evilImg, nil),
		homepageShelvedChange("external", 2, 0, "", nil, "not-a-time"),
	})
	renderValue(t, ctx, escapeData, "example/app")
	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in shelved changes data was executed")
	}
	if got := countNodes(t, ctx, "#anomalies script, #anomalies img, #anomalies b"); got != 0 {
		t.Errorf("HTML in shelved changes inserted %d elements, want 0", got)
	}
	escapedRows := attrTexts(t, ctx, "#anomalies li.shelved-change")
	if len(escapedRows) != 2 {
		t.Fatalf("escaped shelved rows = %d, want 2", len(escapedRows))
	}
	for _, want := range []string{evilScript, quoted, "Time unknown"} {
		assertContains(t, escapedRows[0], want, "shelved change escaped text")
	}
	for _, want := range []string{"Last error: None", "First failed: Time unknown", "Last failed: Time unknown"} {
		assertContains(t, escapedRows[1], want, "shelved change fallbacks")
	}
	assertNoNullish(t, ctx)

	// Long fields wrap without horizontal overflow at a 360px viewport.
	wideCtx := openRenderPageInTimezone(t, "UTC")
	if _, err := chromedp.Run(wideCtx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	long := strings.Repeat("a", 400)
	wideData := homepageShelvedData([]any{
		homepageShelvedChange("ledger", 1, 2, long+" "+fmt.Sprintf("https://example.com/%s", long), nil, nil),
	})
	renderValue(t, wideCtx, wideData, "example/app")
	expandSection(t, wideCtx, "anomalies")
	metrics := evalValue[viewportMetrics](t, wideCtx, `(() => ({
		scrollWidth: document.documentElement.scrollWidth,
		bodyScrollWidth: document.body.scrollWidth,
		innerWidth: window.innerWidth,
	}))()`)
	if metrics.InnerWidth != 360 {
		t.Errorf("viewport width = %d, want 360", metrics.InnerWidth)
	}
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("page scrollWidth = %d, greater than viewport width %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if metrics.BodyScrollWidth > metrics.InnerWidth {
		t.Errorf("body scrollWidth = %d, greater than viewport width %d", metrics.BodyScrollWidth, metrics.InnerWidth)
	}
	if got := queryText(t, wideCtx, "#anomalies li.shelved-change .shelved-last-error"); got != "Last error: "+long+" https://example.com/"+long {
		t.Errorf("long shelved error was not displayed literally")
	}
	assertNoNullish(t, wideCtx)
}
