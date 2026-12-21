package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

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
	if got := queryText(t, ctx, "#anomalies > h2#anomalies-heading"); got != "Agent anomalies" {
		t.Errorf("#anomalies heading = %q, want Agent anomalies", got)
	}
	labelledBy := evalValue[string](t, ctx, `document.getElementById("anomalies").getAttribute("aria-labelledby") || ""`)
	if labelledBy != "anomalies-heading" {
		t.Errorf("#anomalies aria-labelledby = %q, want anomalies-heading", labelledBy)
	}
	if got := countNodes(t, ctx, "#anomalies > .section-body[data-section-body]"); got != 1 {
		t.Errorf("#anomalies body count = %d, want 1", got)
	}

	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != "These anomalies are handled by agent sessions, not by you." {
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

	cardSel := `#anomalies article.item.anomaly[data-id="3"][data-project="example/app"]`
	if got := countNodes(t, ctx, cardSel); got != 1 {
		t.Fatalf("walkthrough anomaly card count = %d, want 1", got)
	}
	if got := queryText(t, ctx, cardSel+" > .meta > .project"); got != "example/app" {
		t.Errorf("anomaly project = %q, want example/app", got)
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
	if got := attrTexts(t, ctx, cardSel+" dl.fields dt"); !slices.Equal(got, []string{"Item", "Handled by", "Discovered"}) {
		t.Errorf("anomaly field labels = %v, want [Item Handled by Discovered]", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.item-field"); !strings.Contains(got, "No item") {
		t.Errorf("anomaly item = %q, want No item", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.recipients"); got != "architect" {
		t.Errorf("anomaly handled by = %q, want architect", got)
	}
	if got := queryText(t, ctx, cardSel+" dd.since"); got != "discovered 1 hour ago" {
		t.Errorf("anomaly discovered = %q, want discovered 1 hour ago", got)
	}
	if got := countNodes(t, ctx, "#anomalies [data-empty]"); got != 0 {
		t.Errorf("anomalies empty markers with cards = %d, want 0", got)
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

	wantLabels := []string{
		"Anomaly: reported content incorrect",
		"Anomaly: mystery-kind",
	}
	if got := attrTexts(t, ctx, `#anomalies article.anomaly span.kind-tag.anomaly-tag`); !slices.Equal(got, wantLabels) {
		t.Errorf("anomaly kind labels = %v, want %v", got, wantLabels)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] dd.recipients`); got != "architect, engineer-1" {
		t.Errorf("multi-recipient handled by = %q", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="7"] span.agent-status`); got != "Active, handled by session" {
		t.Errorf("multi-recipient status = %q, want Active, handled by session", got)
	}
	if got := queryText(t, ctx, `#anomalies article.anomaly[data-id="8"] span.agent-status`); got != "Active, no session assigned yet" {
		t.Errorf("no-recipient status = %q, want Active, no session assigned yet", got)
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

	renderValue(t, ctx, data, "")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"2", "1"}) {
		t.Errorf("all-project waiting ids = %v, want API order [2 1]", got)
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"9", "4", "6"}) {
		t.Errorf("all-project anomaly ids = %v, want API order [9 4 6]", got)
	}

	renderValue(t, ctx, data, "b/proj")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("selected project waiting ids = %v, want [1]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"9", "6"}) {
		t.Errorf("selected project anomaly ids = %v, want API order [9 6]", got)
	}

	renderValue(t, ctx, data, "B/PROJ")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("case-insensitive waiting ids = %v, want [1]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"9", "6"}) {
		t.Errorf("case-insensitive anomaly ids = %v, want [9 6]", got)
	}

	renderValue(t, ctx, data, "a/proj")
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("a/proj waiting ids = %v, want [2]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"4"}) {
		t.Errorf("a/proj anomaly ids = %v, want [4]", got)
	}

	// Waiting entries alone leave Agent anomalies with its own empty line.
	renderValue(t, ctx, homepageNTData([]any{waiting("a/proj", 2)}, nil, nil, nil), "a/proj")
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
	if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != "These anomalies are handled by agent sessions, not by you." {
		t.Errorf("waiting-only anomalies note = %q", got)
	}
	if got := countNodes(t, ctx, "#anomalies > [data-section-body] > *"); got != 2 {
		t.Errorf("waiting-only anomalies body children = %d, want note and empty line", got)
	}

	// Anomalies alone leave Needs you with its own empty line.
	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{anomaly("a/proj", 4)}), "a/proj")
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

	// A project with anomalies but no waiting entries shows the Needs you
	// empty line without hiding its anomalies.
	renderValue(t, ctx, homepageNTData(nil, nil, nil, []any{anomaly("b/proj", 9)}), "b/proj")
	if got := queryText(t, ctx, "#needs [data-empty]"); got != "Nothing is waiting for you." {
		t.Errorf("project anomaly-only Needs you empty = %q", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"9"}) {
		t.Errorf("project anomaly-only anomaly ids = %v, want [9]", got)
	}

	// Both empty show one short line in each section.
	renderValue(t, ctx, homepageNTData([]any{}, nil, nil, []any{}), "a/proj")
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
	if n := countNodes(t, ctx, "#anomalies a, #anomalies button, #anomalies form, #anomalies input"); n != 0 {
		t.Errorf("Agent anomalies rendered %d interactive elements, want 0", n)
	}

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
