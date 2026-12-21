package dashboard

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

// TestRenderDecisionSamples checks that the walkthrough decisions are grouped
// with user decisions first and show who decided, which session recorded them,
// whether they were corrected and only supplementary detail fields.
func TestRenderDecisionSamples(t *testing.T) {
	t.Parallel()

	rawData := sample(t, "walkthrough")
	var parsed response
	if err := json.Unmarshal(rawData, &parsed); err != nil {
		t.Fatalf("walkthrough sample does not match dashboard response: %v", err)
	}
	var raw struct {
		Decisions []map[string]json.RawMessage `json:"decisions"`
	}
	if err := json.Unmarshal(rawData, &raw); err != nil {
		t.Fatalf("failed to parse walkthrough decisions: %v", err)
	}
	wantKeys := []string{
		"project", "id", "source", "question", "options", "choice",
		"reason", "undo", "by", "at", "corrected_at", "item",
		"category", "dismiss_anomaly_ids",
	}
	if len(raw.Decisions) != 4 {
		t.Fatalf("walkthrough has %d decisions, want 4", len(raw.Decisions))
	}
	for i, decision := range raw.Decisions {
		if len(decision) != len(wantKeys) {
			t.Errorf("decision %d has %d fields, want %d", i, len(decision), len(wantKeys))
		}
		for _, key := range wantKeys {
			if _, ok := decision[key]; !ok {
				t.Errorf("decision %d is missing field %q", i, key)
			}
		}
	}
	wantOrder := []string{"10", "8", "9", "11"}
	if len(parsed.Decisions) != len(wantOrder) {
		t.Fatalf("walkthrough has %d decisions, want %d", len(parsed.Decisions), len(wantOrder))
	}
	gotOrder := make([]string, len(parsed.Decisions))
	for i, decision := range parsed.Decisions {
		gotOrder[i] = fmt.Sprint(decision.ID)
		if i > 0 && decision.At.After(parsed.Decisions[i-1].At) {
			t.Errorf("decision %v at %s is newer than preceding decision %v at %s",
				decision.ID, decision.At, parsed.Decisions[i-1].ID, parsed.Decisions[i-1].At)
		}
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("walkthrough decision order = %v, want %v", gotOrder, wantOrder)
	}

	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (4 · 2 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (4 · 2 user)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" &&
			toggle.getAttribute("aria-controls") === "decisions-body" && body && body.hidden &&
			getComputedStyle(body).display === "none");
	})()`); !got {
		t.Error("Decisions should start collapsed with its body hidden")
	}
	expandSection(t, ctx, "decisions")
	if got := evalValue[bool](t, ctx, `Array.from(document.querySelectorAll("#decisions details.decision-row > summary")).every((el) => el.getClientRects().length > 0)`); !got {
		t.Error("expanded Decision rows should be visible")
	}
	wantRenderedOrder := []string{"10", "11", "8", "9"}
	if got := attrValues(t, ctx, "#decisions details[data-id]", "id"); !slices.Equal(got, wantRenderedOrder) {
		t.Errorf("rendered decision order = %v, want %v", got, wantRenderedOrder)
	}

	assertLabels := func(id int, want []string) {
		t.Helper()
		got := attrTexts(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] dt`, id))
		if !slices.Equal(got, want) {
			t.Errorf("decision %d labels = %v, want %v", id, got, want)
		}
	}
	assertText := func(id int, selector, want string) {
		t.Helper()
		got := queryText(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] %s`, id, selector))
		if got != want {
			t.Errorf("decision %d %s = %q, want %q", id, selector, got, want)
		}
	}
	assertHiddenUserFields := func(id int) {
		t.Helper()
		article := queryText(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"]`, id))
		for _, unwanted := range []string{"Options", "Reason", "How to undo", "No options", "None"} {
			assertNotContains(t, article, unwanted, fmt.Sprintf("decision %d", id))
		}
	}
	assertNotCorrected := func(id int) {
		t.Helper()
		if n := countNodes(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] .corrected-at`, id)); n != 0 {
			t.Errorf("decision %d has %d corrected-at elements, want 0", id, n)
		}
		article := queryText(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"]`, id))
		assertNotContains(t, article, "Corrected", fmt.Sprintf("decision %d", id))
	}

	agentLabels := []string{"Options", "Reason", "How to undo", "Item"}

	assertLabels(9, agentLabels)
	assertText(9, ".decided-by", "Agent")
	assertText(9, ".by", "architect")
	assertNotCorrected(9)

	assertLabels(8, agentLabels)
	assertText(8, ".decided-by", "Agent")
	assertText(8, ".by", "service")
	assertNotCorrected(8)

	assertLabels(10, []string{"Item"})
	assertText(10, ".decided-by", "User")
	assertText(10, ".by", "architect-a")
	assertText(10, ".choice", "Yes, include withdrawn items")
	assertText(10, ".at", "2026-12-17 01:20:00 UTC+00:00")
	assertHiddenUserFields(10)
	assertNotCorrected(10)
	assertContains(t, queryText(t, ctx, `#decisions details[data-id="10"] .item-field`), "No item", "decision 10 item")

	assertLabels(11, []string{"Item"})
	assertText(11, ".decided-by", "User")
	assertText(11, ".by", "architect-a")
	assertText(11, ".choice", "CSV export of the rows matching the current filter")
	assertText(11, ".at", "2026-12-16 22:30:00 UTC+00:00")
	assertText(11, ".corrected-at", "2026-12-17 01:40:00 UTC+00:00")
	assertHiddenUserFields(11)
	assertContains(t, queryText(t, ctx, `#decisions details[data-id="11"] .item-field`), "No item", "decision 11 item")

	assertNoNullish(t, ctx)
}

// TestRenderDecisionSamplesCollapsedCountAndZero checks the Decisions section
// starts collapsed, updates its count and shows zero after expanding an empty
// response.
func TestRenderDecisionSamplesCollapsedCountAndZero(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (4 · 2 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (4 · 2 user)", got)
	}
	expandSection(t, ctx, "decisions")
	renderSample(t, ctx, "empty", "")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (0)" {
		t.Errorf("empty Decisions heading = %q, want Decisions (0)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		const empty = document.querySelector("#decisions [data-empty]");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden &&
			empty && empty.textContent === "None" && empty.getClientRects().length > 0);
	})()`); !got {
		t.Error("expanded zero Decisions should stay expanded and show None")
	}
}

// TestHomepageDecisionsSingleProjectDedupe checks decision project badges and
// structured item issue prefixes in single- and multi-project views.
func TestHomepageDecisionsSingleProjectDedupe(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const at = "2026-12-17T08:00:00+08:00"
	decision := func(id int, item map[string]any) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "source": "session",
			"question": fmt.Sprintf("Question %d?", id), "options": []any{},
			"choice": "Yes", "reason": "", "undo": "", "by": "architect",
			"at": at, "corrected_at": nil, "item": item,
		}
	}
	data := map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app", "example/web"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{
			decision(1, map[string]any{
				"id": 17, "kind": "unit", "title": "Same project item",
				"issue": "example/app#17", "status": "In progress",
			}),
			decision(2, map[string]any{
				"id": 18, "kind": "unit", "title": "Other project item",
				"issue": "example/web#18", "status": "In progress",
			}),
		},
		"sessions": []any{},
	}

	titleOf := func(selector string) string {
		t.Helper()
		return evalValue[string](t, ctx, fmt.Sprintf(
			`(() => { const el = document.querySelector(%s); return el ? (el.getAttribute("title") || "") : "missing"; })()`,
			jsLiteral(selector),
		))
	}

	renderValue(t, ctx, data, "example/app")
	expandSection(t, ctx, "decisions")
	first := `#decisions details[data-key="decision:example/app:1"]`
	second := `#decisions details[data-key="decision:example/app:2"]`
	if got := countNodes(t, ctx, first+" > summary > .project"); got != 0 {
		t.Errorf("matching decision project badges = %d, want 0", got)
	}
	if got := countNodes(t, ctx, second+" > summary > .project"); got != 0 {
		t.Errorf("other-item decision project badges = %d, want 0", got)
	}
	if got := queryText(t, ctx, first+" .item-field .item-issue"); got != "#17" {
		t.Errorf("matching decision item issue = %q, want #17", got)
	}
	if got := titleOf(first + " .item-field .item-issue"); got != "example/app#17" {
		t.Errorf("matching decision item title = %q, want example/app#17", got)
	}
	if got := queryText(t, ctx, second+" .item-field .item-issue"); got != "example/web#18" {
		t.Errorf("cross-project decision item issue = %q, want full issue", got)
	}
	if got := titleOf(second + " .item-field .item-issue"); got != "" {
		t.Errorf("cross-project decision item title = %q, want none", got)
	}

	renderValue(t, ctx, data, "EXAMPLE/APP")
	expandSection(t, ctx, "decisions")
	if got := queryText(t, ctx, `#decisions details[data-key="decision:example/app:1"] .item-field .item-issue`); got != "#17" {
		t.Errorf("case-insensitive decision item issue = %q, want #17", got)
	}

	renderValue(t, ctx, data, "")
	expandSection(t, ctx, "decisions")
	if got := queryText(t, ctx, `#decisions details[data-key="decision:example/app:1"] > summary > .project`); got != "example/app" {
		t.Errorf("all-project decision project = %q, want example/app", got)
	}
	if got := queryText(t, ctx, `#decisions details[data-key="decision:example/app:1"] .item-field .item-issue`); got != "example/app#17" {
		t.Errorf("all-project decision item issue = %q, want full issue", got)
	}
	if got := titleOf(`#decisions details[data-key="decision:example/app:1"] .item-field .item-issue`); got != "" {
		t.Errorf("all-project decision item title = %q, want none", got)
	}
}
