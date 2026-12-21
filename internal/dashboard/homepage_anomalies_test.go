package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const homepageAnomalyNote = "These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up."

func openAnomalyGroup(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const group = document.querySelector(%s);
		const summary = group ? group.querySelector(":scope > summary.anomaly-group-summary") : null;
		if (!group || !summary) return false;
		if (!group.open) summary.click();
		return group.open;
	})()`, jsLiteral(selector))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("anomaly group %s did not open", selector)
	}
}

// TestHomepageAnomaliesSectionStructureAndLabels checks the Agent anomalies
// section position, heading, note, card structure and field wording.
func TestHomepageAnomaliesSectionStructureAndLabels(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	order := evalValue[bool](t, ctx, `(() => {
		const sections = Array.from(document.querySelectorAll("main > section")).map((el) => el.id);
		const needs = sections.indexOf("needs");
		const anomalies = sections.indexOf("anomalies");
		const tasks = sections.indexOf("tasks");
		return needs >= 0 && anomalies === needs + 1 && tasks === anomalies + 1;
	})()`)
	if !order {
		t.Error("#anomalies should be directly between #needs and #tasks")
	}
	if got := queryText(t, ctx, "#anomalies > h2#anomalies-heading .section-toggle-label"); got != "Agent anomalies" {
		t.Errorf("#anomalies toggle label = %q, want Agent anomalies", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2#anomalies-heading"); got != "Agent anomalies (active 1 · main issue not recorded)" {
		t.Errorf("#anomalies heading = %q, want Agent anomalies (active 1 · main issue not recorded)", got)
	}
	labelledBy := evalValue[string](t, ctx, `document.getElementById("anomalies").getAttribute("aria-labelledby") || ""`)
	if labelledBy != "anomalies-heading" {
		t.Errorf("#anomalies aria-labelledby = %q, want anomalies-heading", labelledBy)
	}
	if got := countNodes(t, ctx, "#anomalies > .section-body[data-section-body]"); got != 1 {
		t.Errorf("#anomalies body count = %d, want 1", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#anomalies .section-toggle");
		const body = document.getElementById("anomalies-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" &&
			toggle.getAttribute("aria-controls") === "anomalies-body" && body && body.hidden &&
			getComputedStyle(body).display === "none");
	})()`); !got {
		t.Error("#anomalies should start collapsed with its body hidden")
	}
	expandSection(t, ctx, "anomalies")

	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != homepageAnomalyNote {
		t.Errorf("anomalies note = %q", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const note = document.querySelector("#anomalies .anomalies-note");
		return Boolean(note && !note.hasAttribute("data-empty"));
	})()`); !got {
		t.Error("anomalies note should not be a data-empty marker")
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const body = document.querySelector("#anomalies > [data-section-body]");
		const note = body ? body.querySelector(":scope > .anomalies-note") : null;
		const first = body ? body.firstElementChild : null;
		return Boolean(note && first === note);
	})()`); !got {
		t.Error("anomalies note should come before cards in the section body")
	}

	groupSel := `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:issue-unrecorded:architect"]`
	if got := countNodes(t, ctx, groupSel); got != 1 {
		t.Fatalf("walkthrough anomaly group count = %d, want 1", got)
	}
	if got := queryText(t, ctx, groupSel+" > summary.anomaly-group-summary"); !strings.Contains(got, "example/app") ||
		!strings.Contains(got, "Anomaly: issue not recorded") || !strings.Contains(got, "1 active") ||
		!strings.Contains(got, "Handled by architect") || !strings.Contains(got, "oldest aging") {
		t.Errorf("walkthrough anomaly group summary = %q", got)
	}
	cardSel := `#anomalies article.item.anomaly[data-id="3"][data-project="example/app"]`
	if got := countNodes(t, ctx, cardSel); got != 1 {
		t.Fatalf("walkthrough anomaly card count = %d, want 1", got)
	}
	if got := countNodes(t, ctx, cardSel+" > .meta > .project"); got != 0 {
		t.Errorf("single-project anomaly project badges = %d, want 0", got)
	}
	if got := queryText(t, ctx, cardSel+" > .meta > span.kind-tag.anomaly-tag"); got != "Anomaly: issue not recorded" {
		t.Errorf("anomaly kind tag = %q, want Anomaly: issue not recorded", got)
	}
	if got := queryText(t, ctx, cardSel+" > .meta > span.agent-status"); got != "Active, handled by session" {
		t.Errorf("anomaly status = %q, want Active, handled by session", got)
	}
	if got := queryText(t, ctx, cardSel+" > p.text.multiline"); got != "issue example/app#57 (Add CSV export) is open and has no recorded item" {
		t.Errorf("anomaly text = %q", got)
	}
	wantLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	if got := attrTexts(t, ctx, cardSel+" dl.fields dt"); !slices.Equal(got, wantLabels) {
		t.Errorf("anomaly field labels = %v, want %v", got, wantLabels)
	}
	if got := queryText(t, ctx, cardSel+" dd.item-field"); !strings.Contains(got, "No item") {
		t.Errorf("anomaly item = %q, want No item", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.recipients"); got != "architect" {
		t.Errorf("anomaly handled by = %q, want architect", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.last-recorded"); got != "architect: 2026-12-17 01:30:00 UTC+00:00" {
		t.Errorf("anomaly last recorded = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.since"); got != "discovered 1 hour ago" {
		t.Errorf("anomaly discovered = %q, want discovered 1 hour ago", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.age-grade"); got != "aging" {
		t.Errorf("anomaly age grade = %q, want aging", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.age-grade"); evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.age || ""`, jsLiteral(cardSel+" dd.age-grade"),
	)) != "aging" {
		t.Errorf("anomaly age grade data-age = %q, want aging", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.next-step"); got != "Record the issue as a task, or have the architect confirm it is not work." {
		t.Errorf("anomaly next step = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.close-when"); got != "The issue is recorded or has a recorded item." {
		t.Errorf("anomaly close when = %q", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.recurrence"); got != "First occurrence" {
		t.Errorf("anomaly recurrence = %q, want First occurrence", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.related-dismiss-reason"); got != "None" {
		t.Errorf("anomaly related dismiss reason = %q, want None", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.improvement-tracker"); got != "No repeated dismissal signal." {
		t.Errorf("anomaly improvement tracker = %q", got)
	}
	if got := countNodes(t, ctx, "#anomalies [data-empty]"); got != 0 {
		t.Errorf("anomalies empty markers with cards = %d, want 0", got)
	}
	openAnomalyGroup(t, ctx, groupSel)
	visibleExpr := fmt.Sprintf(`(() => {
		const note = document.querySelector("#anomalies .anomalies-note");
		const card = document.querySelector(%s);
		return Boolean(note && note.getClientRects().length > 0 && card && card.getClientRects().length > 0);
	})()`, jsLiteral(cardSel))
	if got := evalValue[bool](t, ctx, visibleExpr); !got {
		t.Error("expanded Agent anomalies content should be visible")
	}
	if got := countNodes(t, ctx, "#anomalies .anomaly-summary"); got != 1 {
		t.Errorf("walkthrough anomaly summary count = %d, want 1", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-summary .anomaly-summary-title`); got != "Convergence" {
		t.Errorf("anomaly summary title = %q, want Convergence", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-window[data-window="7d"] .window-raised`); got != "1" {
		t.Errorf("7d raised = %q, want 1", got)
	}
	if got := queryText(t, ctx, `#anomalies .anomaly-window[data-window="30d"] .window-raised`); got != "0" {
		t.Errorf("30d raised = %q, want 0", got)
	}
	if got := queryText(t, ctx, `#anomalies .improvement-signals`); got != "No repeated dismissal signal." {
		t.Errorf("improvement signals = %q", got)
	}

	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{
		map[string]any{
			"project": "example/app", "id": 7, "kind": "content-incorrect", "item": nil,
			"text": "submission 20 is missing reason", "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{"architect", "engineer-1"},
		},
		map[string]any{
			"project": "example/app", "id": 8, "kind": "mystery-kind", "item": nil,
			"text": "unknown kind", "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{},
		},
	}), "example/app")

	if got := queryText(t, ctx, "#anomalies [data-section-count]"); got != "(2)" {
		t.Errorf("Agent anomalies count = %q, want (2)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (2)" {
		t.Errorf("Agent anomalies heading = %q, want Agent anomalies (2)", got)
	}
	wantKindLabels := []string{
		"Anomaly: reported content incorrect",
		"Anomaly: mystery-kind",
	}
	if got := attrTexts(t, ctx, `#anomalies article.anomaly span.kind-tag.anomaly-tag`); !slices.Equal(got, wantKindLabels) {
		t.Errorf("anomaly kind labels = %v, want %v", got, wantKindLabels)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] dd.recipients`); got != "architect, engineer-1" {
		t.Errorf("multi-recipient handled by = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] span.agent-status`); got != "Active, handled by session" {
		t.Errorf("multi-recipient status = %q, want Active, handled by session", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] dd.last-recorded`); got != "architect: Activity unknown; engineer-1: Activity unknown" {
		t.Errorf("multi-recipient last recorded = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] dd.next-step`); got != "Correct or complete the reported content." {
		t.Errorf("reported content next step = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] span.agent-status`); got != "Active, no session assigned yet" {
		t.Errorf("no-recipient status = %q, want Active, no session assigned yet", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] .unassigned-marker`); got != "Unassigned" {
		t.Errorf("no-recipient unassigned marker = %q, want Unassigned", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] dd.next-step`); got != "Assign an owner or assignee session to handle it." {
		t.Errorf("unassigned next step = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] dd.close-when`); got != "The anomaly clears or is dismissed with a reason." {
		t.Errorf("unknown kind close when = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] dd.last-recorded`); got != "None" {
		t.Errorf("unassigned last recorded = %q, want None", got)
	}
}

// TestHomepageAnomaliesOrderingProjectFilterAndEmptyState checks API order,
// project filtering and independent empty states for both sections.
func TestHomepageAnomaliesOrderingProjectFilterAndEmptyState(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	waiting := func(project string, id int) map[string]any {
		return map[string]any{
			"project": project, "id": id, "kind": "decision",
			"question": fmt.Sprintf("Question %d", id), "context": "Context",
			"options": []any{}, "recommendation": "", "raised_by": "architect",
			"raised_at": "2026-12-17T09:00:00+08:00", "item": nil,
		}
	}
	anomaly := func(project string, id int) map[string]any {
		return map[string]any{
			"project": project, "id": id, "kind": "overdue", "item": nil,
			"text": fmt.Sprintf("Anomaly %d", id), "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{"architect"},
		}
	}

	waitingEntries := []any{waiting("a/proj", 2), waiting("b/proj", 1)}
	anomalyEntries := []any{anomaly("b/proj", 9), anomaly("a/proj", 4), anomaly("b/proj", 6)}
	data := homepageNTData(waitingEntries, nil, nil, anomalyEntries)

	checkCounts := func(needs, anomalies string) {
		t.Helper()
		if got := queryText(t, ctx, "#needs [data-section-count]"); got != needs {
			t.Errorf("Needs you count = %q, want %q", got, needs)
		}
		if got := queryText(t, ctx, "#anomalies [data-section-count]"); got != anomalies {
			t.Errorf("Agent anomalies count = %q, want %q", got, anomalies)
		}
	}

	renderValue(t, ctx, data, "")
	checkCounts("(2)", "(3)")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"2", "1"}) {
		t.Errorf("all-project waiting ids = %v, want API order [2 1]", got)
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"4", "6", "9"}) {
		t.Errorf("all-project anomaly ids = %v, want grouped order [4 6 9]", got)
	}

	renderValue(t, ctx, data, "b/proj")
	checkCounts("(1)", "(2)")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("selected project waiting ids = %v, want [1]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"6", "9"}) {
		t.Errorf("selected project anomaly ids = %v, want grouped order [6 9]", got)
	}

	renderValue(t, ctx, data, "B/PROJ")
	checkCounts("(1)", "(2)")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("case-insensitive waiting ids = %v, want [1]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"6", "9"}) {
		t.Errorf("case-insensitive anomaly ids = %v, want [6 9]", got)
	}

	renderValue(t, ctx, data, "a/proj")
	checkCounts("(1)", "(1)")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("a/proj waiting ids = %v, want [2]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"4"}) {
		t.Errorf("a/proj anomaly ids = %v, want [4]", got)
	}

	// Waiting entries alone leave Agent anomalies with its own empty line.
	renderValue(t, ctx, homepageNTData([]any{waiting("a/proj", 2)}, nil, nil, nil), "a/proj")
	checkCounts("(1)", "(0)")
	if got := countNodes(t, ctx, "#needs article.waiting-item"); got != 1 {
		t.Errorf("waiting-only waiting cards = %d, want 1", got)
	}
	if got := countNodes(t, ctx, "#needs [data-empty]"); got != 0 {
		t.Errorf("waiting-only Needs you empty markers = %d, want 0", got)
	}
	if got := countNodes(t, ctx, "#anomalies article.anomaly"); got != 0 {
		t.Errorf("waiting-only anomaly cards = %d, want 0", got)
	}
	if got := queryText(t, ctx, "#anomalies [data-empty]"); got != "No anomalies." {
		t.Errorf("waiting-only Agent anomalies empty = %q, want No anomalies.", got)
	}
	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != homepageAnomalyNote {
		t.Errorf("waiting-only anomalies note = %q", got)
	}
	if got := countNodes(t, ctx, "#anomalies > [data-section-body] > *"); got != 2 {
		t.Errorf("waiting-only anomalies body children = %d, want note and empty line", got)
	}
	expandSection(t, ctx, "anomalies")
	if got := evalValue[bool](t, ctx, `(() => {
		const note = document.querySelector("#anomalies .anomalies-note");
		const empty = document.querySelector("#anomalies [data-empty]");
		return Boolean(note && note.getClientRects().length > 0 && empty && empty.getClientRects().length > 0 && empty.textContent === "No anomalies.");
	})()`); !got {
		t.Error("zero-count expanded Agent anomalies should show its note and empty line")
	}

	// Anomalies alone leave Needs you with its own empty line.
	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{anomaly("a/proj", 4)}), "a/proj")
	checkCounts("(0)", "(1)")
	if got := queryText(t, ctx, "#needs [data-empty]"); got != "Nothing is waiting for you." {
		t.Errorf("anomaly-only Needs you empty = %q, want Nothing is waiting for you.", got)
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("anomaly-only #needs anomaly cards = %d, want 0", got)
	}
	if got := countNodes(t, ctx, "#anomalies article.anomaly"); got != 1 {
		t.Errorf("anomaly-only anomaly cards = %d, want 1", got)
	}
	if got := countNodes(t, ctx, "#anomalies [data-empty]"); got != 0 {
		t.Errorf("anomaly-only Agent anomalies empty markers = %d, want 0", got)
	}
	expandSection(t, ctx, "needs")
	if got := evalValue[int](t, ctx, `document.querySelector("#needs [data-empty]").getClientRects().length`); got == 0 {
		t.Error("expanded zero-count Needs you empty state should be visible")
	}

	// A project with anomalies but no waiting entries shows the Needs you
	// empty line without hiding its anomalies.
	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{anomaly("b/proj", 9)}), "b/proj")
	checkCounts("(0)", "(1)")
	if got := queryText(t, ctx, "#needs [data-empty]"); got != "Nothing is waiting for you." {
		t.Errorf("project anomaly-only Needs you empty = %q", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"9"}) {
		t.Errorf("project anomaly-only anomaly ids = %v, want [9]", got)
	}

	// Both empty show one short line in each section.
	renderValue(t, ctx, homepageNTData([]any{}, nil, nil, []any{}), "a/proj")
	checkCounts("(0)", "(0)")
	if got := queryText(t, ctx, "#needs [data-empty]"); got != "Nothing is waiting for you." {
		t.Errorf("both-empty Needs you empty = %q", got)
	}
	if got := queryText(t, ctx, "#anomalies [data-empty]"); got != "No anomalies." {
		t.Errorf("both-empty Agent anomalies empty = %q", got)
	}
}

// TestHomepageAnomaliesNoSessionAndEscaping checks anomalies without a
// session, visibility of external-unreadable, and literal untrusted text.
func TestHomepageAnomaliesNoSessionAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{
		map[string]any{
			"project": "example/app", "id": 1, "kind": "external-unreadable", "item": nil,
			"text": evilScript, "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{},
		},
		map[string]any{
			"project": "example/app", "id": 2, "kind": "rules-invalid", "item": nil,
			"text": "Rules are invalid", "since": nil,
			"recipients": []any{nil, "", "architect", "engineer-1"},
		},
		map[string]any{
			"project": "example/app", "id": 3, "kind": "unknown-kind",
			"item": homepageNTItem(19, "unit", evilImg, "example/app#19", "In progress"),
			"text": quoted, "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{evilImg},
		},
	}), "example/app")

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Agent anomalies data was executed")
	}
	if n := countNodes(t, ctx, "#anomalies script, #anomalies img, #anomalies b"); n != 0 {
		t.Errorf("HTML in Agent anomalies data was inserted as %d elements", n)
	}
	if n := countNodes(t, ctx, "#anomalies [data-section-body] a, #anomalies [data-section-body] button, #anomalies [data-section-body] form, #anomalies [data-section-body] input"); n != 0 {
		t.Errorf("Agent anomalies rendered %d interactive elements, want 0", n)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (3)" {
		t.Errorf("Agent anomalies heading = %q, want Agent anomalies (3)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#anomalies .section-toggle");
		const body = document.getElementById("anomalies-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
	})()`); !got {
		t.Error("Agent anomalies should start collapsed")
	}
	expandSection(t, ctx, "anomalies")

	noSession := `#anomalies article.anomaly[data-id="1"]`
	if got := queryText(t, ctx, noSession+" span.kind-tag.anomaly-tag"); got != "Anomaly: cannot read external system" {
		t.Errorf("external-unreadable label = %q, want Anomaly: cannot read external system", got)
	}
	if got := queryText(t, ctx, noSession+" .agent-status"); got != "Active, no session assigned yet" {
		t.Errorf("no-session status = %q, want Active, no session assigned yet", got)
	}
	if got := queryText(t, ctx, noSession+" dd.recipients"); got != "None" {
		t.Errorf("no-session handled by = %q, want None", got)
	}
	if got := queryText(t, ctx, noSession+" p.text"); got != evilScript {
		t.Errorf("escaped anomaly text = %q, want literal %q", got, evilScript)
	}

	invalidRules := `#anomalies article.anomaly[data-id="2"]`
	if got := queryText(t, ctx, invalidRules+" span.kind-tag.anomaly-tag"); got != "Anomaly: invalid rules file" {
		t.Errorf("rules-invalid label = %q, want Anomaly: invalid rules file", got)
	}
	if got := queryText(t, ctx, invalidRules+" .agent-status"); got != "Active, handled by session" {
		t.Errorf("rules-invalid status = %q, want Active, handled by session", got)
	}
	if got := queryText(t, ctx, invalidRules+" dd.recipients"); got != "architect, engineer-1" {
		t.Errorf("rules-invalid handled by = %q, want architect, engineer-1", got)
	}
	if got := queryText(t, ctx, invalidRules+" dd.since"); got != "Discovery time unknown" {
		t.Errorf("rules-invalid discovered = %q, want Discovery time unknown", got)
	}

	escaped := `#anomalies article.anomaly[data-id="3"]`
	if got := queryText(t, ctx, escaped+" span.kind-tag.anomaly-tag"); got != "Anomaly: unknown-kind" {
		t.Errorf("unknown kind label = %q, want Anomaly: unknown-kind", got)
	}
	if got := queryText(t, ctx, escaped+" p.text"); got != quoted {
		t.Errorf("escaped anomaly text = %q, want literal %q", got, quoted)
	}
	if got := queryText(t, ctx, escaped+" dd.recipients"); got != evilImg {
		t.Errorf("escaped recipients = %q, want literal %q", got, evilImg)
	}
	if got := queryText(t, ctx, escaped+" dd.item-field"); !strings.Contains(got, evilImg) {
		t.Errorf("escaped item = %q, want literal title %q", got, evilImg)
	}
	if got := queryText(t, ctx, escaped+" .agent-status"); got != "Active, handled by session" {
		t.Errorf("escaped anomaly status = %q, want Active, handled by session", got)
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageAnomaliesSectionCollapsedCountToggleAndZero checks the Agent
// anomalies section starts collapsed, shows its filtered count, toggles
// independently and shows its note and empty line when expanded at zero.
func TestHomepageAnomaliesSectionCollapsedCountToggleAndZero(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	anomaly := func(id int) map[string]any {
		return map[string]any{
			"project": "example/app", "id": id, "kind": "overdue", "item": nil,
			"text": fmt.Sprintf("Anomaly %d", id), "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{"architect"},
		}
	}
	state := func() string {
		t.Helper()
		return evalValue[string](t, ctx, `(() => {
			const toggle = document.querySelector("#anomalies .section-toggle");
			const body = document.getElementById("anomalies-body");
			const expanded = toggle ? (toggle.getAttribute("aria-expanded") || "") : "";
			const hidden = body ? String(body.hidden) : "";
			const display = body ? getComputedStyle(body).display : "";
			return expanded + ":" + hidden + ":" + display;
		})()`)
	}

	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{anomaly(1), anomaly(2)}), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (2)" {
		t.Errorf("Agent anomalies heading = %q, want Agent anomalies (2)", got)
	}
	if got := state(); got != "false:true:none" {
		t.Errorf("initial Agent anomalies state = %q, want false:true:none", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#anomalies .section-toggle-label").click(); return true; })()`)
	if got := state(); got != "true:false:block" {
		t.Errorf("expanded Agent anomalies state = %q, want true:false:block", got)
	}
	openAnomalyGroup(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:overdue:architect"]`)
	if got := evalValue[bool](t, ctx, `(() => {
		const card = document.querySelector("#anomalies article.anomaly[data-id=\"1\"]");
		const note = document.querySelector("#anomalies .anomalies-note");
		return Boolean(card && card.getClientRects().length > 0 && note && note.getClientRects().length > 0);
	})()`); !got {
		t.Error("expanded Agent anomalies card and note should be visible")
	}
	if got := evalValue[string](t, ctx, `document.querySelector("#needs .section-toggle").getAttribute("aria-expanded")`); got != "false" {
		t.Errorf("Needs you changed when Agent anomalies expanded: aria-expanded = %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#anomalies .section-toggle").click(); return true; })()`)
	if got := state(); got != "false:true:none" {
		t.Errorf("collapsed Agent anomalies state = %q, want false:true:none", got)
	}

	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{}), "example/app")
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (0)" {
		t.Errorf("zero Agent anomalies heading = %q, want Agent anomalies (0)", got)
	}
	if got := state(); got != "false:true:none" {
		t.Errorf("zero Agent anomalies should stay collapsed: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#anomalies .section-toggle").click(); return true; })()`)
	if got := evalValue[bool](t, ctx, `(() => {
		const note = document.querySelector("#anomalies .anomalies-note");
		const empty = document.querySelector("#anomalies [data-empty]");
		return Boolean(note && note.getClientRects().length > 0 && empty && empty.getClientRects().length > 0 &&
			empty.textContent === "No anomalies." && note.textContent === "These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.");
	})()`); !got {
		t.Error("expanded zero Agent anomalies should show note before the empty line")
	}
}

// TestHomepageAnomaliesSingleProjectDedupe checks single-project anomaly
// badges and structured item issues while free text and cross-project issues
// stay unchanged.
func TestHomepageAnomaliesSingleProjectDedupe(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	data := homepageNTData(nil, nil, nil, []any{
		map[string]any{
			"project": "example/app", "id": 1, "kind": "overdue",
			"item": homepageNTItem(5, "unit", "Matching item", "example/app#5", "In progress"),
			"text": "free text example/app#5 stays literal", "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{},
		},
		map[string]any{
			"project": "example/app", "id": 2, "kind": "overdue",
			"item": homepageNTItem(6, "unit", "Other item", "example/web#6", "In progress"),
			"text": "other free text", "since": "2026-12-17T09:00:00+08:00",
			"recipients": []any{},
		},
	})

	renderValue(t, ctx, data, "example/app")
	expandSection(t, ctx, "anomalies")

	matching := `#anomalies article.anomaly[data-id="1"]`
	if got := countNodes(t, ctx, matching+" > .meta > .project"); got != 0 {
		t.Errorf("matching anomaly project badges = %d, want 0", got)
	}
	if got := queryText(t, ctx, matching+" .item-field .item-issue"); got != "#5" {
		t.Errorf("matching anomaly item issue = %q, want #5", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(matching+" .item-field .item-issue"),
	)); got != "example/app#5" {
		t.Errorf("matching anomaly item title = %q, want example/app#5", got)
	}
	if got := queryText(t, ctx, matching+" > p.text"); got != "free text example/app#5 stays literal" {
		t.Errorf("anomaly free text = %q, want unchanged prose", got)
	}
	other := `#anomalies article.anomaly[data-id="2"]`
	if got := countNodes(t, ctx, other+" > .meta > .project"); got != 0 {
		t.Errorf("cross-project item anomaly project badges = %d, want 0", got)
	}
	if got := queryText(t, ctx, other+" .item-field .item-issue"); got != "example/web#6" {
		t.Errorf("cross-project anomaly item issue = %q, want full issue", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(other+" .item-field .item-issue"),
	)); got != "" {
		t.Errorf("cross-project anomaly item title = %q, want none", got)
	}

	renderValue(t, ctx, data, "")
	expandSection(t, ctx, "anomalies")
	if got := queryText(t, ctx, matching+" > .meta > .project"); got != "example/app" {
		t.Errorf("all-project anomaly project = %q, want example/app", got)
	}
	if got := queryText(t, ctx, matching+" .item-field .item-issue"); got != "example/app#5" {
		t.Errorf("all-project anomaly item issue = %q, want full issue", got)
	}
}
