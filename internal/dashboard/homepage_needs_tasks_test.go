package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

type homepageNTCard struct {
	ID    string `json:"id"`
	Class string `json:"class"`
}

type homepageNTLink struct {
	Href      string `json:"href"`
	Text      string `json:"text"`
	Target    string `json:"target"`
	Rel       string `json:"rel"`
	AriaLabel string `json:"ariaLabel"`
}

func homepageNTItem(id int, kind, title, issue, status string) map[string]any {
	item := map[string]any{
		"id":     id,
		"kind":   kind,
		"title":  title,
		"status": status,
	}
	if issue != "" {
		item["issue"] = issue
	} else {
		item["issue"] = nil
	}
	return item
}

func homepageNTUnit(id int, project, status string) map[string]any {
	return map[string]any{
		"project": project,
		"item": homepageNTItem(
			id,
			"unit",
			fmt.Sprintf("Unit %d title", id),
			fmt.Sprintf("%s#%d", project, id),
			status,
		),
		"session":       fmt.Sprintf("engineer-%d", id%2+1),
		"session_role":  "assignee",
		"status_at":     "2026-12-17T09:00:00+08:00",
		"usual_seconds": 3600,
		"usual_count":   5,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func homepageNTData(waiting, tasks, rootUnits, anomalies []any) map[string]any {
	return map[string]any{
		"now":      "2026-12-17T10:00:00+08:00",
		"projects": []any{"example/app"},
		"waiting":  waiting,
		"active": map[string]any{
			"tasks": tasks,
			"units": rootUnits,
		},
		"anomalies": anomalies,
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
}

// TestHomepageNeedsPendingAndAnomalyFieldsSeparated checks waiting entries are
// shown only under Needs you and anomalies only under Agent anomalies with
// every required waiting and anomaly field.
func TestHomepageNeedsPendingAndAnomalyFieldsSeparated(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")

	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (1)" {
		t.Errorf("Needs you heading = %q, want Needs you (1)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (active 1 · main issue not recorded)" {
		t.Errorf("Agent anomalies heading = %q, want Agent anomalies (active 1 · main issue not recorded)", got)
	}
	for _, id := range []string{"needs", "anomalies"} {
		if got := evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
			const toggle = document.querySelector("#%s .section-toggle");
			const body = document.getElementById("%s-body");
			return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden &&
				getComputedStyle(body).display === "none");
		})()`, id, id)); !got {
			t.Errorf("%s should start collapsed with its body hidden", id)
		}
	}
	expandSection(t, ctx, "needs")
	expandSection(t, ctx, "anomalies")

	order := evalValue[bool](t, ctx, `(() => {
		const needs = document.getElementById("needs");
		const anomalies = document.getElementById("anomalies");
		return Boolean(needs && anomalies && (needs.compareDocumentPosition(anomalies) & Node.DOCUMENT_POSITION_FOLLOWING));
	})()`)
	if !order {
		t.Error("#anomalies should come after #needs")
	}

	cards := evalValue[[]homepageNTCard](t, ctx,
		`Array.from(document.querySelectorAll("#needs article")).map((el) => ({id: el.dataset.id || "", class: el.className}))`)
	if len(cards) != 1 {
		t.Fatalf("#needs article count = %d, want 1", len(cards))
	}
	if cards[0].ID != "1" || !strings.Contains(cards[0].Class, "waiting-item") {
		t.Errorf("first Needs you card = %+v, want waiting item 1", cards[0])
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomaly count = %d, want 0", got)
	}
	anomalyCards := evalValue[[]homepageNTCard](t, ctx,
		`Array.from(document.querySelectorAll("#anomalies article")).map((el) => ({id: el.dataset.id || "", class: el.className}))`)
	if len(anomalyCards) != 1 {
		t.Fatalf("#anomalies article count = %d, want 1", len(anomalyCards))
	}
	if anomalyCards[0].ID != "3" || !strings.Contains(anomalyCards[0].Class, "anomaly") {
		t.Errorf("#anomalies card = %+v, want anomaly 3", anomalyCards[0])
	}

	waitingSel := `#needs article.waiting-item[data-id="1"]`
	waiting := queryText(t, ctx, waitingSel)
	for _, want := range []string{
		"Decision needed", "Deploy to the test environment?",
		"Unit 19 has passed local checks", "Deploy to the test environment", "Check locally only",
		"Recommendation", "Raised by", "architect", "Unit 19", "#19", "3 hours",
	} {
		assertContains(t, waiting, want, "waiting card")
	}
	assertNotContains(t, waiting, "example/app", "waiting card single-project dedupe")
	if got := countNodes(t, ctx, waitingSel+" > .meta > .project"); got != 0 {
		t.Errorf("single-project waiting project badge count = %d, want 0", got)
	}
	if got := queryText(t, ctx, waitingSel+" .item-field .item-issue"); got != "#19" {
		t.Errorf("waiting item issue = %q, want shortened #19", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(waitingSel+" .item-field .item-issue"),
	)); got != "example/app#19" {
		t.Errorf("waiting item issue title = %q, want full example/app#19", got)
	}
	if got := queryText(t, ctx, waitingSel+" .context"); got != "Unit 19 has passed local checks; only the test environment is left.\nDeploying occupies the test environment for about 10 minutes, after which the engineer verifies the API once more." {
		t.Errorf("waiting context = %q", got)
	}
	if whiteSpace := evalValue[string](t, ctx,
		`getComputedStyle(document.querySelector('#needs article.waiting-item[data-id="1"] .context')).whiteSpace`); whiteSpace != "pre-wrap" {
		t.Errorf("multi-line context white-space = %q, want pre-wrap", whiteSpace)
	}
	if got := attrTexts(t, ctx, waitingSel+" dt"); !slices.Equal(got, []string{
		"Context", "Options", "Recommendation", "Raised by", "Item", "Waiting",
	}) {
		t.Errorf("waiting labels = %v", got)
	}
	if got := attrTexts(t, ctx, waitingSel+" .options li"); !slices.Equal(got, []string{
		"Deploy to the test environment", "Check locally only",
	}) {
		t.Errorf("waiting options = %v", got)
	}
	if got := queryText(t, ctx, waitingSel+" .recommendation"); got != "Deploy to the test environment" {
		t.Errorf("waiting recommendation = %q", got)
	}
	if got := queryText(t, ctx, waitingSel+" .raised-by"); got != "architect" {
		t.Errorf("waiting raised by = %q", got)
	}
	if got := queryText(t, ctx, waitingSel+" .waited"); got != "3 hours" {
		t.Errorf("waiting duration = %q, want 3 hours", got)
	}
	if got := queryText(t, ctx, waitingSel+" .item-field"); !strings.Contains(got, "Unit 19") {
		t.Errorf("waiting held-up item = %q, want Unit 19", got)
	}

	anomalySel := `#anomalies article.anomaly[data-id="3"]`
	anomaly := queryText(t, ctx, anomalySel)
	for _, want := range []string{
		"example/app", "Anomaly: issue not recorded",
		"issue example/app#57 (Add CSV export) is open and has no recorded item",
		"discovered 1 hour ago", "Handled by", "architect", "No item",
		"Active, handled by session",
	} {
		assertContains(t, anomaly, want, "anomaly card")
	}
	wantAnomalyLabels := []string{
		"Item", "Handled by", "Last recorded", "Discovered", "Age grade",
		"Next step", "Close when", "Recurrence", "Related dismiss reason", "Improvement tracker",
	}
	if got := attrTexts(t, ctx, anomalySel+" dt"); !slices.Equal(got, wantAnomalyLabels) {
		t.Errorf("anomaly labels = %v, want %v", got, wantAnomalyLabels)
	}
	if got := queryText(t, ctx, anomalySel+" .recipients"); got != "architect" {
		t.Errorf("anomaly recipients = %q, want architect", got)
	}
	if got := queryText(t, ctx, anomalySel+" .since"); got != "discovered 1 hour ago" {
		t.Errorf("anomaly age = %q, want discovered 1 hour ago", got)
	}
	if got := queryText(t, ctx, anomalySel+" .item-field"); !strings.Contains(got, "No item") {
		t.Errorf("anomaly item = %q, want No item", got)
	}
	if got := queryText(t, ctx, anomalySel+" .agent-status"); got != "Active, handled by session" {
		t.Errorf("anomaly status = %q, want Active, handled by session", got)
	}
	anomaliesBodyText := queryText(t, ctx, "#anomalies > [data-section-body]")
	if !strings.HasPrefix(anomaliesBodyText, homepageAnomalyNote) {
		t.Errorf("#anomalies body = %q, want the section note first", anomaliesBodyText)
	}
	openAnomalyGroup(t, ctx, `#anomalies details.anomaly-group[data-key="anomaly-group:example/app:issue-unrecorded:architect"]`)
	if got := evalValue[bool](t, ctx, `(() => {
		const waiting = document.querySelector("#needs article.waiting-item[data-id=\"1\"]");
		const anomaly = document.querySelector("#anomalies article.anomaly[data-id=\"3\"]");
		return Boolean(waiting && waiting.getClientRects().length > 0 && anomaly && anomaly.getClientRects().length > 0);
	})()`); !got {
		t.Error("expanded Needs you and Agent anomalies cards should be visible")
	}
}

// TestHomepageNeedsEmptyAndSingleCategory checks each section's single-line
// empty state and that either content alone renders without affecting the
// other section's empty or populated state.
func TestHomepageNeedsEmptyAndSingleCategory(t *testing.T) {
	t.Parallel()
	waiting := map[string]any{
		"project": "example/app", "id": 1, "kind": "blocker",
		"question": "Need a decision", "context": "Details", "options": []any{"Yes"},
		"recommendation": "Yes", "raised_by": "architect",
		"raised_at": "2026-12-17T09:00:00+08:00", "item": nil,
	}
	anomaly := map[string]any{
		"project": "example/app", "id": 3, "kind": "overdue", "item": nil,
		"text": "Overdue anomaly", "since": "2026-12-17T09:00:00+08:00",
		"recipients": []any{"architect"},
	}
	cases := []struct {
		name               string
		waiting            any
		anomalies          any
		wantWaiting        int
		wantAnomaly        int
		wantNeedsEmpty     bool
		wantAnomaliesEmpty bool
	}{
		{
			name: "both empty", waiting: []any{}, anomalies: []any{},
			wantNeedsEmpty: true, wantAnomaliesEmpty: true,
		},
		{
			name: "waiting only", waiting: []any{waiting}, anomalies: []any{},
			wantWaiting: 1, wantAnomaliesEmpty: true,
		},
		{
			name: "anomaly only", waiting: []any{}, anomalies: []any{anomaly},
			wantAnomaly: 1, wantNeedsEmpty: true,
		},
		{
			name: "malformed", waiting: nil, anomalies: "bad",
			wantNeedsEmpty: true, wantAnomaliesEmpty: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openRenderPage(t)
			renderValue(t, ctx, homepageNTData(asSlice(tc.waiting), nil, nil, asSlice(tc.anomalies)), "example/app")
			if got := queryText(t, ctx, "#needs > h2"); got != fmt.Sprintf("Needs you (%d)", tc.wantWaiting) {
				t.Errorf("Needs you heading = %q, want Needs you (%d)", got, tc.wantWaiting)
			}
			if got := queryText(t, ctx, "#anomalies > h2"); got != fmt.Sprintf("Agent anomalies (%d)", tc.wantAnomaly) {
				t.Errorf("Agent anomalies heading = %q, want Agent anomalies (%d)", got, tc.wantAnomaly)
			}
			for _, id := range []string{"needs", "anomalies"} {
				if got := evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
					const toggle = document.querySelector("#%s .section-toggle");
					const body = document.getElementById("%s-body");
					return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
				})()`, id, id)); !got {
					t.Errorf("%s should start collapsed", id)
				}
			}
			expandSection(t, ctx, "needs")
			expandSection(t, ctx, "anomalies")
			if got := countNodes(t, ctx, "#needs article.waiting-item"); got != tc.wantWaiting {
				t.Errorf("waiting cards = %d, want %d", got, tc.wantWaiting)
			}
			if got := countNodes(t, ctx, "#needs article.anomaly"); got != 0 {
				t.Errorf("#needs anomaly cards = %d, want 0", got)
			}
			if got := countNodes(t, ctx, "#anomalies article.anomaly"); got != tc.wantAnomaly {
				t.Errorf("anomaly cards = %d, want %d", got, tc.wantAnomaly)
			}
			if got := countNodes(t, ctx, "#needs [data-empty]"); tc.wantNeedsEmpty {
				if got != 1 {
					t.Errorf("Needs you empty markers = %d, want 1", got)
				} else {
					text := queryText(t, ctx, "#needs [data-empty]")
					if text != "Nothing is waiting for you." {
						t.Errorf("Needs you empty state = %q, want Nothing is waiting for you.", text)
					}
				}
				if childCount := countNodes(t, ctx, "#needs > [data-section-body] > *"); childCount != 1 {
					t.Errorf("empty Needs you body children = %d, want 1", childCount)
				}
			} else if got != 0 {
				t.Errorf("Needs you empty markers = %d, want 0", got)
			}
			if got := countNodes(t, ctx, "#anomalies [data-empty]"); tc.wantAnomaliesEmpty {
				if got != 1 {
					t.Errorf("Agent anomalies empty markers = %d, want 1", got)
				} else {
					text := queryText(t, ctx, "#anomalies [data-empty]")
					if text != "No anomalies." {
						t.Errorf("Agent anomalies empty state = %q, want No anomalies.", text)
					}
				}
				if childCount := countNodes(t, ctx, "#anomalies > [data-section-body] > *"); childCount != 2 {
					t.Errorf("empty Agent anomalies body children = %d, want note and empty line", childCount)
				}
			} else if got != 0 {
				t.Errorf("Agent anomalies empty markers = %d, want 0", got)
			}
			if got := countNodes(t, ctx, "#anomalies .anomalies-note"); got != 1 {
				t.Errorf("Agent anomalies note count = %d, want 1", got)
			}
			if got := queryText(t, ctx, "#anomalies .anomalies-note"); got != homepageAnomalyNote {
				t.Errorf("Agent anomalies note = %q", got)
			}
			if got := evalValue[bool](t, ctx, `(() => {
				const empty = document.querySelector("#needs [data-empty]");
				const anomalyEmpty = document.querySelector("#anomalies [data-empty]");
				return Boolean(!empty || empty.getClientRects().length > 0) &&
					Boolean(!anomalyEmpty || anomalyEmpty.getClientRects().length > 0);
			})()`); !got {
				t.Error("expanded empty states should be visible")
			}
		})
	}
}

func asSlice(value any) []any {
	if value == nil {
		return nil
	}
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

// TestHomepageNeedsProjectFiltering checks the project argument filters both
// waiting entries and anomalies, case-insensitively, while empty shows all.
func TestHomepageNeedsProjectFiltering(t *testing.T) {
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
			"recipients": []any{},
		}
	}
	data := homepageNTData(
		[]any{waiting("a/proj", 1), nil, waiting("b/proj", 2), []any{}},
		nil,
		nil,
		[]any{anomaly("a/proj", 3), anomaly("b/proj", 4)},
	)

	renderValue(t, ctx, data, "b/proj")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (1)" {
		t.Errorf("b/proj Needs you heading = %q, want Needs you (1)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (1)" {
		t.Errorf("b/proj Agent anomalies heading = %q, want Agent anomalies (1)", got)
	}
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("selected project waiting ids = %v, want [2]", got)
	}
	if got := countNodes(t, ctx, "#needs article.anomaly"); got != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"4"}) {
		t.Errorf("selected project anomaly ids = %v, want [4]", got)
	}
	if got := attrValues(t, ctx, "#needs article", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("selected project Needs you ids = %v, want [2]", got)
	}

	renderValue(t, ctx, data, "B/PROJ")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (1)" {
		t.Errorf("case-insensitive Needs you heading = %q, want Needs you (1)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (1)" {
		t.Errorf("case-insensitive Agent anomalies heading = %q, want Agent anomalies (1)", got)
	}
	if got := attrValues(t, ctx, "#needs article", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("case-insensitive project Needs you ids = %v, want [2]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article", "id"); !slices.Equal(got, []string{"4"}) {
		t.Errorf("case-insensitive project anomaly ids = %v, want [4]", got)
	}

	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (2)" {
		t.Errorf("all-project Needs you heading = %q, want Needs you (2)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (2)" {
		t.Errorf("all-project Agent anomalies heading = %q, want Agent anomalies (2)", got)
	}
	if got := attrValues(t, ctx, "#needs article.waiting-item", "id"); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("all-project waiting ids = %v, want [1 2]", got)
	}
	if got := attrValues(t, ctx, "#anomalies article.anomaly", "id"); !slices.Equal(got, []string{"3", "4"}) {
		t.Errorf("all-project anomaly ids = %v, want [3 4]", got)
	}
}

// TestHomepageNeedsEscapingAndNullFields checks untrusted text stays literal
// and null or missing fields use safe wording without nullish values.
func TestHomepageNeedsEscapingAndNullFields(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	data := homepageNTData(
		[]any{
			map[string]any{
				"project": "example/app", "id": 1, "kind": "decision",
				"question": evilScript, "context": evilImg + "\nsecond line",
				"options":        []any{evilScript, quoted},
				"recommendation": evilImg, "raised_by": evilScript,
				"raised_at": "2026-12-17T09:00:00+08:00",
				"item":      homepageNTItem(19, "unit", evilScript, "example/app#19", "In progress"),
			},
			map[string]any{
				"project": "example/app", "id": 2, "kind": "blocker",
				"question": "Missing fields", "context": nil, "options": []any{},
				"recommendation": nil, "raised_by": nil, "raised_at": nil, "item": nil,
			},
		},
		nil,
		nil,
		[]any{
			map[string]any{
				"project": "example/app", "id": 3, "kind": "overdue", "item": nil,
				"text": evilScript, "since": "2026-12-17T09:00:00+08:00",
				"recipients": []any{evilImg},
			},
			map[string]any{
				"project": "example/app", "id": 4, "kind": "unknown-kind", "item": nil,
				"text": "", "since": nil, "recipients": []any{},
			},
		},
	)
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (2)" {
		t.Errorf("Needs you heading = %q, want Needs you (2)", got)
	}
	if got := queryText(t, ctx, "#anomalies > h2"); got != "Agent anomalies (2)" {
		t.Errorf("Agent anomalies heading = %q, want Agent anomalies (2)", got)
	}
	expandSection(t, ctx, "needs")
	expandSection(t, ctx, "anomalies")

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Needs you data was executed")
	}
	if n := countNodes(t, ctx, "#needs script, #needs img, #needs b"); n != 0 {
		t.Errorf("HTML in Needs you data was inserted as %d elements", n)
	}
	if n := countNodes(t, ctx, "#anomalies script, #anomalies img, #anomalies b"); n != 0 {
		t.Errorf("HTML in Agent anomalies data was inserted as %d elements", n)
	}
	if got := queryText(t, ctx, `#needs [data-id="1"] .question`); got != evilScript {
		t.Errorf("question = %q, want literal %q", got, evilScript)
	}
	if got := queryText(t, ctx, `#needs [data-id="1"] .context`); got != evilImg+"\nsecond line" {
		t.Errorf("context = %q, want literal", got)
	}
	if got := attrTexts(t, ctx, `#needs [data-id="1"] .options li`); !slices.Equal(got, []string{evilScript, quoted}) {
		t.Errorf("options = %v", got)
	}
	if got := queryText(t, ctx, `#needs [data-id="1"] .recommendation`); got != evilImg {
		t.Errorf("recommendation = %q", got)
	}
	if got := queryText(t, ctx, `#needs [data-id="1"] .raised-by`); got != evilScript {
		t.Errorf("raised by = %q", got)
	}
	if got := queryText(t, ctx, `#needs [data-id="1"] .item-field`); !strings.Contains(got, evilScript) {
		t.Errorf("held-up item = %q, want literal title", got)
	}
	anomaly := queryText(t, ctx, `#anomalies [data-id="3"]`)
	for _, want := range []string{evilScript, evilImg} {
		assertContains(t, anomaly, want, "escaped anomaly")
	}
	if got := queryText(t, ctx, `#anomalies [data-id="3"] .text`); got != evilScript {
		t.Errorf("anomaly text = %q, want literal %q", got, evilScript)
	}
	if got := queryText(t, ctx, `#anomalies [data-id="3"] .recipients`); got != evilImg {
		t.Errorf("anomaly recipients = %q, want literal %q", got, evilImg)
	}

	missing := queryText(t, ctx, `#needs [data-id="2"]`)
	for _, want := range []string{"None", "No options", "No session", "No item"} {
		assertContains(t, missing, want, "waiting missing fields")
	}
	unknownAnomaly := queryText(t, ctx, `#anomalies [data-id="4"]`)
	for _, want := range []string{"Anomaly: unknown-kind", "No description", "Discovery time unknown", "Handled by", "None", "Active, no session assigned yet"} {
		assertContains(t, unknownAnomaly, want, "anomaly missing fields")
	}
	if got := countNodes(t, ctx, "#needs .anomaly"); got != 0 {
		t.Errorf("#needs anomaly cards = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageTasksProgressSegmentsAndCounts checks counts and segments use
// only total_units/landed_units/all_units and ignore contradictory summary.
func TestHomepageTasksProgressSegmentsAndCounts(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	statuses := []string{
		"Dispatched", "Created", "Returned", "In progress", "Submitted",
		"Boarded", "Approved", "Landed", "Completed", "Withdrawn", "Mystery",
	}
	wantColumns := []string{
		"queued", "queued", "in-progress", "in-progress", "in-review",
		"ready-to-land", "ready-to-land", "done", "done", "done", "other",
	}
	units := make([]any, 0, len(statuses))
	for i, status := range statuses {
		units = append(units, homepageNTUnit(i+1, "example/app", status))
	}
	task := map[string]any{
		"project": "example/app",
		"item":    homepageNTItem(9, "task", "Task title", "example/app#9", "In progress"),
		"owner":   "architect",
		"summary": "999 units, 999 landed",
		"waits": []any{map[string]any{
			"project": "example/app", "id": 30, "kind": "answer",
			"waited_session": "architect", "waited_item": nil,
			"reason":     "Which deployment environment?",
			"started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
		}},
		"units":        []any{units[0], units[2]},
		"total_units":  12,
		"landed_units": 4,
		"all_units":    units,
	}
	renderValue(t, ctx, homepageNTData(nil, []any{task}, nil, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("Tasks heading = %q, want Tasks (1)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks .section-toggle");
		const body = document.getElementById("tasks-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
	})()`); !got {
		t.Error("Tasks should start collapsed")
	}
	expandSection(t, ctx, "tasks")

	rowSel := `#tasks details[data-key="task:example/app:9"]`
	if got := countNodes(t, ctx, rowSel); got != 1 {
		t.Fatalf("task row count = %d, want 1", got)
	}
	summary := queryText(t, ctx, rowSel+" > summary")
	for _, want := range []string{
		"#9", "Task title",
		"owner: architect", "4 / 12 landed", "waiting 1",
	} {
		assertContains(t, summary, want, "task summary")
	}
	assertNotContains(t, summary, "example/app", "single-project task summary")
	assertNotContains(t, summary, "example/app", "task summary single-project dedupe")
	if got := countNodes(t, ctx, rowSel+" > summary > .project"); got != 0 {
		t.Errorf("single-project task summary .project count = %d, want 0", got)
	}
	if got := countNodes(t, ctx, rowSel+" > summary .blocked-count"); got != 0 {
		t.Errorf("unblocked task summary .blocked-count count = %d, want 0", got)
	}
	assertNotContains(t, summary, "999 units", "task summary must ignore summary prose")
	assertNotContains(t, summary, "999 landed", "task summary must ignore summary prose")
	if got := queryText(t, ctx, rowSel+` > summary .task-title-wrap .title`); got != "Task title" {
		t.Errorf("task title = %q, want Task title", got)
	}
	if got := queryText(t, ctx, rowSel+` > summary .owner`); got != "owner: architect" {
		t.Errorf("task owner = %q, want owner: architect", got)
	}
	if got := queryText(t, ctx, rowSel+` > summary .task-landed`); got != "4 / 12 landed" {
		t.Errorf("task landed text = %q, want 4 / 12 landed", got)
	}

	link := evalValue[homepageNTLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(rowSel+` > summary a.issue-link`)))
	if link.Href != "https://github.com/example/app/issues/9" {
		t.Errorf("task issue href = %q", link.Href)
	}
	if link.Text != "#9" {
		t.Errorf("task issue text = %q, want #9", link.Text)
	}
	if link.AriaLabel != "example/app#9" {
		t.Errorf("task issue aria-label = %q, want example/app#9", link.AriaLabel)
	}
	if link.Target != "_blank" || !strings.Contains(link.Rel, "noopener") {
		t.Errorf("task issue link target=%q rel=%q", link.Target, link.Rel)
	}

	segments := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((el) => el.dataset.column || "")`,
		jsLiteral(rowSel+" > summary .progress-bar .progress-segment"),
	))
	if !slices.Equal(segments, wantColumns) {
		t.Errorf("progress segment columns = %v, want %v", segments, wantColumns)
	}
	colors := evalValue[map[string]string](t, ctx, fmt.Sprintf(`(() => {
		const out = {};
		for (const el of document.querySelectorAll(%s)) {
			const column = el.dataset.column || "";
			if (!(column in out)) {
				out[column] = getComputedStyle(el).backgroundColor;
			}
		}
		return out;
	})()`, jsLiteral(rowSel+" > summary .progress-bar .progress-segment")))
	if len(colors) != 6 {
		t.Errorf("progress segment colors = %v, want all 6 columns", colors)
	}
	distinct := map[string]bool{}
	for column, color := range colors {
		if color == "" || color == "rgba(0, 0, 0, 0)" || color == "transparent" {
			t.Errorf("column %q has no background color: %q", column, color)
		}
		distinct[color] = true
	}
	if len(distinct) != 6 {
		t.Errorf("progress segment colors are not distinct by column: %v", colors)
	}
	const wantBreakdown = "3 Done, 2 Ready to land, 1 In review, 2 In progress, 2 Queued, 1 Other"
	const wantAria = "Unit progress: " + wantBreakdown
	progress := evalValue[struct {
		Role          string   `json:"role"`
		Aria          string   `json:"aria"`
		Title         string   `json:"title"`
		Breakdown     string   `json:"breakdown"`
		Visible       bool     `json:"visible"`
		InSummary     bool     `json:"inSummary"`
		AfterBar      bool     `json:"afterBar"`
		SegmentTitles []string `json:"segmentTitles"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const summary = document.querySelector(%s);
		const bar = document.querySelector(%s);
		const breakdown = document.querySelector(%s);
		if (!summary || !bar || !breakdown) return {};
		return {
			role: bar.getAttribute("role") || "",
			aria: bar.getAttribute("aria-label") || "",
			title: bar.getAttribute("title") || "",
			breakdown: breakdown.textContent || "",
			visible: breakdown.getClientRects().length > 0,
			inSummary: summary.contains(breakdown),
			afterBar: Boolean(bar.compareDocumentPosition(breakdown) & Node.DOCUMENT_POSITION_FOLLOWING),
			segmentTitles: Array.from(bar.querySelectorAll(".progress-segment"))
				.map((segment) => segment.getAttribute("title") || ""),
		};
	})()`, jsLiteral(rowSel+" > summary"), jsLiteral(rowSel+" > summary .progress-bar"),
		jsLiteral(rowSel+" > summary .progress-breakdown")))
	if progress.Role != "img" || progress.Aria != wantAria || progress.Title != wantAria {
		t.Errorf("progress bar role=%q aria=%q title=%q, want img and %q", progress.Role, progress.Aria, progress.Title, wantAria)
	}
	if progress.Breakdown != wantBreakdown || !progress.Visible || !progress.InSummary || !progress.AfterBar {
		t.Errorf("progress breakdown = %+v, want visible %q next to progress bar in summary", progress, wantBreakdown)
	}
	if len(progress.SegmentTitles) != len(statuses) {
		t.Errorf("progress segment titles = %d, want %d", len(progress.SegmentTitles), len(statuses))
	}
	for i, title := range progress.SegmentTitles {
		if strings.TrimSpace(title) == "" {
			t.Errorf("progress segment %d has empty title", i)
		}
	}

	// Task-level open waits are rendered with the task and expandable body.
	waits := queryText(t, ctx, rowSel+" .task-waits")
	assertContains(t, waits, "Waiting for an answer from architect: Which deployment environment?, 20 minutes", "task waits")
}

// TestHomepageTasksProgressBreakdownUpdatesOnRefresh checks the visible
// progress breakdown and aria-label follow unit status changes while the
// original segments, tooltips and landed counts remain intact.
func TestHomepageTasksProgressBreakdownUpdatesOnRefresh(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	task := func(units []any, total, landed int) map[string]any {
		return map[string]any{
			"project":      "example/app",
			"item":         homepageNTItem(9, "task", "Progress task", "example/app#9", "In progress"),
			"owner":        "architect",
			"summary":      "",
			"waits":        []any{},
			"units":        units,
			"total_units":  total,
			"landed_units": landed,
			"all_units":    units,
		}
	}
	type progressState struct {
		Role      string   `json:"role"`
		Aria      string   `json:"aria"`
		Title     string   `json:"title"`
		Breakdown string   `json:"breakdown"`
		Visible   bool     `json:"visible"`
		Segments  []string `json:"segments"`
		Titles    []string `json:"titles"`
	}
	read := func(rowSel string) progressState {
		t.Helper()
		return evalValue[progressState](t, ctx, fmt.Sprintf(`(() => {
			const summary = document.querySelector(%s);
			if (!summary) return {};
			const bar = summary.querySelector(".progress-bar");
			const breakdown = summary.querySelector(".progress-breakdown");
			if (!bar || !breakdown) return {};
			const segments = Array.from(bar.querySelectorAll(".progress-segment"));
			return {
				role: bar.getAttribute("role") || "",
				aria: bar.getAttribute("aria-label") || "",
				title: bar.getAttribute("title") || "",
				breakdown: breakdown.textContent || "",
				visible: breakdown.getClientRects().length > 0,
				segments: segments.map((segment) => segment.dataset.column || ""),
				titles: segments.map((segment) => segment.getAttribute("title") || ""),
			};
		})()`, jsLiteral(rowSel+" > summary")))
	}
	check := func(label string, got progressState, breakdown string, segments []string) {
		t.Helper()
		wantAria := "Unit progress: " + breakdown
		if breakdown == "No units" {
			wantAria = "No units"
		}
		if got.Role != "img" || got.Aria != wantAria || got.Title != wantAria {
			t.Errorf("%s progress bar = %+v, want role img aria/title %q", label, got, wantAria)
		}
		if got.Breakdown != breakdown || !got.Visible {
			t.Errorf("%s progress breakdown = %q visible=%v, want %q", label, got.Breakdown, got.Visible, breakdown)
		}
		if !slices.Equal(got.Segments, segments) {
			t.Errorf("%s progress segments = %v, want %v", label, got.Segments, segments)
		}
		if len(got.Titles) != len(segments) {
			t.Errorf("%s progress segment titles = %v, want %d titles", label, got.Titles, len(segments))
		}
		for i, title := range got.Titles {
			if strings.TrimSpace(title) == "" {
				t.Errorf("%s progress segment %d has empty title", label, i)
			}
		}
	}

	rowSel := `#tasks details[data-key="task:example/app:9"]`
	rootSel := `#tasks details[data-key="units-without-task"]`
	initialUnits := []any{
		homepageNTUnit(1, "example/app", "Landed"),
		homepageNTUnit(2, "example/app", "Dispatched"),
	}
	renderValue(t, ctx, homepageNTData(
		nil,
		[]any{task(initialUnits, 2, 1)},
		[]any{homepageNTUnit(21, "example/app", "In progress")},
		nil,
	), "example/app")
	expandSection(t, ctx, "tasks")
	check("initial task", read(rowSel), "1 Done, 1 Queued", []string{"done", "queued"})
	if got := queryText(t, ctx, rowSel+" > summary .task-landed"); got != "1 / 2 landed" {
		t.Errorf("initial task landed = %q, want 1 / 2 landed", got)
	}
	check("initial root", read(rootSel), "1 In progress", []string{"in-progress"})
	if got := queryText(t, ctx, rootSel+" > summary .task-landed"); got != "1 open" {
		t.Errorf("initial root count = %q, want 1 open", got)
	}

	updatedUnits := []any{
		homepageNTUnit(3, "example/app", "Boarded"),
		homepageNTUnit(4, "example/app", "Submitted"),
		homepageNTUnit(5, "example/app", "Mystery"),
	}
	renderValue(t, ctx, homepageNTData(
		nil,
		[]any{task(updatedUnits, 3, 0)},
		[]any{homepageNTUnit(21, "example/app", "Landed")},
		nil,
	), "example/app")
	check("updated task", read(rowSel), "1 Ready to land, 1 In review, 1 Other",
		[]string{"ready-to-land", "in-review", "other"})
	if got := queryText(t, ctx, rowSel+" > summary .task-landed"); got != "0 / 3 landed" {
		t.Errorf("updated task landed = %q, want 0 / 3 landed", got)
	}
	check("updated root", read(rootSel), "1 Done", []string{"done"})

	renderValue(t, ctx, homepageNTData(
		nil,
		[]any{task([]any{}, 0, 0)},
		nil,
		nil,
	), "example/app")
	check("empty task", read(rowSel), "No units", nil)
	if got := queryText(t, ctx, rowSel+" > summary .task-landed"); got != "0 / 0 landed" {
		t.Errorf("empty task landed = %q, want 0 / 0 landed", got)
	}
	if got := countNodes(t, ctx, rootSel); got != 0 {
		t.Errorf("root row count without root units = %d, want 0", got)
	}
}

// TestHomepageTasksProgressBarFitsManyUnits checks a task progress bar with
// more than thirty units stays inside the row without horizontal overflow or
// overlapping segments at desktop and 360px viewport widths.
func TestHomepageTasksProgressBarFitsManyUnits(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	statuses := []string{"Landed", "Boarded", "Submitted", "In progress", "Dispatched", "Created"}
	const unitCount = 36
	units := make([]any, 0, unitCount)
	for i := 0; i < unitCount; i++ {
		units = append(units, homepageNTUnit(i+1, "example/app", statuses[i%len(statuses)]))
	}
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Wide progress task", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "36 units",
		"waits":        []any{},
		"units":        units[:6],
		"total_units":  unitCount,
		"landed_units": 6,
		"all_units":    units,
	}
	renderValue(t, ctx, homepageNTData(nil, []any{task}, nil, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("Tasks heading = %q, want Tasks (1)", got)
	}
	expandSection(t, ctx, "tasks")

	rowSel := `#tasks details[data-key="task:example/app:9"]`
	if got := countNodes(t, ctx, rowSel+" > summary .progress-bar .progress-segment"); got != unitCount {
		t.Fatalf("progress segment count = %d, want %d", got, unitCount)
	}

	type progressRect struct {
		Left   float64 `json:"left"`
		Right  float64 `json:"right"`
		Top    float64 `json:"top"`
		Bottom float64 `json:"bottom"`
		Width  float64 `json:"width"`
	}
	type progressMetrics struct {
		ScrollWidth     int                     `json:"scrollWidth"`
		BodyScrollWidth int                     `json:"bodyScrollWidth"`
		InnerWidth      int                     `json:"innerWidth"`
		Bar             progressRect            `json:"bar"`
		Breakdown       progressRect            `json:"breakdown"`
		BreakdownText   string                  `json:"breakdownText"`
		Summary         progressRect            `json:"summary"`
		Row             progressRect            `json:"row"`
		Controls        map[string]progressRect `json:"controls"`
		Segments        []progressRect          `json:"segments"`
	}
	for _, tc := range []struct {
		name  string
		width int
	}{
		{name: "desktop", width: 1280},
		{name: "narrow", width: 360},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(tc.width), 800)); err != nil {
				t.Fatalf("failed to set viewport: %v", err)
			}
			evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)
			metrics := evalValue[progressMetrics](t, ctx, fmt.Sprintf(`(() => {
				const bar = document.querySelector(%s);
				const summary = bar.closest("summary");
				const row = bar.closest("details");
				const breakdown = summary ? summary.querySelector(".progress-breakdown") : null;
				const rect = (el) => {
					const r = el.getBoundingClientRect();
					return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width };
				};
				const controls = {};
				for (const [name, selector] of [
					["title", ".task-title-wrap"],
					["owner", ".owner"],
					["landed", ".task-landed"],
				]) {
					const el = summary ? summary.querySelector(selector) : null;
					if (el) {
						controls[name] = rect(el);
					}
				}
				return {
					scrollWidth: document.documentElement.scrollWidth,
					bodyScrollWidth: document.body.scrollWidth,
					innerWidth: window.innerWidth,
					bar: rect(bar),
					breakdown: rect(breakdown),
					breakdownText: breakdown ? (breakdown.textContent || "") : "",
					summary: rect(summary),
					row: rect(row),
					controls: controls,
					segments: Array.from(bar.querySelectorAll(".progress-segment")).map(rect),
				};
			})()`, jsLiteral(rowSel+" > summary .progress-bar")))
			if metrics.InnerWidth != tc.width {
				t.Errorf("viewport width = %d, want %d", metrics.InnerWidth, tc.width)
			}
			if metrics.ScrollWidth > metrics.InnerWidth || metrics.BodyScrollWidth > metrics.InnerWidth {
				t.Errorf("page scrollWidth = %d / %d, greater than viewport %d", metrics.ScrollWidth, metrics.BodyScrollWidth, metrics.InnerWidth)
			}
			if metrics.Bar.Width <= 0 || metrics.Bar.Left < -0.5 || metrics.Bar.Right > float64(metrics.InnerWidth)+0.5 {
				t.Errorf("progress bar rect = %+v, want within viewport %d", metrics.Bar, metrics.InnerWidth)
			}
			within := func(inner, outer progressRect) bool {
				return inner.Left >= outer.Left-0.5 && inner.Right <= outer.Right+0.5 &&
					inner.Top >= outer.Top-0.5 && inner.Bottom <= outer.Bottom+0.5
			}
			if !within(metrics.Bar, metrics.Summary) {
				t.Errorf("progress bar rect = %+v, not contained within summary %+v", metrics.Bar, metrics.Summary)
			}
			if !within(metrics.Bar, metrics.Row) {
				t.Errorf("progress bar rect = %+v, not contained within row %+v", metrics.Bar, metrics.Row)
			}
			if got := metrics.BreakdownText; got != "6 Done, 6 Ready to land, 6 In review, 6 In progress, 12 Queued" {
				t.Errorf("progress breakdown = %q", got)
			}
			if metrics.Breakdown.Width <= 0 || metrics.Breakdown.Left < -0.5 ||
				metrics.Breakdown.Right > float64(metrics.InnerWidth)+0.5 {
				t.Errorf("progress breakdown rect = %+v, want within viewport %d", metrics.Breakdown, metrics.InnerWidth)
			}
			if !within(metrics.Breakdown, metrics.Summary) || !within(metrics.Breakdown, metrics.Row) {
				t.Errorf("progress breakdown rect = %+v, not contained within summary %+v / row %+v",
					metrics.Breakdown, metrics.Summary, metrics.Row)
			}
			if len(metrics.Controls) == 0 {
				t.Error("task summary has no adjacent controls to check")
			}
			overlaps := func(a, b progressRect) bool {
				return a.Left < b.Right-0.5 && b.Left < a.Right-0.5 &&
					a.Top < b.Bottom-0.5 && b.Top < a.Bottom-0.5
			}
			for name, control := range metrics.Controls {
				if !within(control, metrics.Summary) {
					t.Errorf("control %s rect = %+v, not contained within summary %+v", name, control, metrics.Summary)
				}
				if overlaps(metrics.Bar, control) {
					t.Errorf("progress bar rect = %+v overlaps %s control %+v", metrics.Bar, name, control)
				}
			}
			if len(metrics.Segments) != unitCount {
				t.Fatalf("measured segment count = %d, want %d", len(metrics.Segments), unitCount)
			}
			for i, segment := range metrics.Segments {
				if segment.Width <= 0 {
					t.Errorf("segment %d width = %f, want positive", i, segment.Width)
				}
				if segment.Left < metrics.Bar.Left-0.5 || segment.Right > metrics.Bar.Right+0.5 {
					t.Errorf("segment %d rect = %+v, outside bar %+v", i, segment, metrics.Bar)
				}
				if i > 0 && segment.Left < metrics.Segments[i-1].Right-0.5 {
					t.Errorf("segment %d rect = %+v overlaps previous %+v", i, segment, metrics.Segments[i-1])
				}
			}
		})
	}
}

// TestHomepageTasksExpansionListsAllUnits checks expansion shows every
// all_units entry including ended ones with status/session/timing or blocked
// text and open waits.
func TestHomepageTasksExpansionListsAllUnits(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("Tasks heading = %q, want Tasks (2)", got)
	}
	expandSection(t, ctx, "tasks")

	rowSel := `#tasks details[data-key="task:example/app:9"]`
	if got := countNodes(t, ctx, rowSel); got != 1 {
		t.Fatalf("task row count = %d, want 1", got)
	}
	if got := countNodes(t, ctx, rowSel+`[data-id="9"][data-project="example/app"]`); got != 1 {
		t.Errorf("task row data-id/project count = %d, want 1", got)
	}
	summary := queryText(t, ctx, rowSel+" > summary")
	for _, want := range []string{
		"#9", "Deliver the Dashboard web page",
		"owner: architect", "2 / 6 landed", "2 blocked",
	} {
		assertContains(t, summary, want, "walkthrough task summary")
	}
	assertNotContains(t, summary, "example/app", "single-project walkthrough task summary")
	assertNotContains(t, summary, "example/app", "walkthrough task summary single-project dedupe")
	assertNotContains(t, summary, "6 units, 2 landed", "walkthrough task summary must ignore summary prose")
	if got := queryText(t, ctx, rowSel+" > summary .badge.blocked-count"); got != "2 blocked" {
		t.Errorf("walkthrough task blocked count = %q, want 2 blocked", got)
	}

	segments := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((el) => el.dataset.column || "")`,
		jsLiteral(rowSel+" > summary .progress-bar .progress-segment"),
	))
	wantSegments := []string{"done", "ready-to-land", "done", "in-progress", "queued", "queued"}
	if !slices.Equal(segments, wantSegments) {
		t.Errorf("walkthrough task segment columns = %v, want %v", segments, wantSegments)
	}

	ids := attrValues(t, ctx, rowSel+" .task-units .task-unit", "id")
	if !slices.Equal(ids, []string{"11", "12", "13", "17", "18", "19"}) {
		t.Errorf("expanded unit ids = %v, want all_units ids", ids)
	}
	wantLines := map[string]string{
		"11": "Landed, engineer-1, 22 hours 30 minutes, usual 45 minutes",
		"12": "Boarded, engineer-1, 40 minutes, usual 45 minutes",
		"13": "Landed, engineer-2, 18 hours 15 minutes, usual 1 hour",
		"17": "In progress, engineer-2, 1 hour 20 minutes, no usual duration",
		"18": "Dispatched, engineer-2, waiting for Unit 17 to land",
		"19": "Dispatched, engineer-1, Waiting for a decision: Deploy to the test environment?",
	}
	for id, want := range wantLines {
		selector := fmt.Sprintf(`%s .task-unit[data-id="%s"] .line`, rowSel, id)
		if got := queryText(t, ctx, selector); got != want {
			t.Errorf("expanded unit %s line = %q, want %q", id, got, want)
		}
	}
	for _, id := range []string{"11", "13"} {
		pill := queryText(t, ctx, fmt.Sprintf(`%s .task-unit[data-id="%s"] .status-pill`, rowSel, id))
		if pill != "Landed" {
			t.Errorf("ended unit %s status pill = %q, want Landed", id, pill)
		}
	}
	unitLinks := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((a) => a.getAttribute("href") || "")`,
		jsLiteral(rowSel+" .task-units .task-unit a.issue-link"),
	))
	if !slices.Equal(unitLinks, []string{
		"https://github.com/example/app/issues/11",
		"https://github.com/example/app/issues/12",
		"https://github.com/example/app/issues/13",
		"https://github.com/example/app/issues/17",
		"https://github.com/example/app/issues/18",
		"https://github.com/example/app/issues/19",
	}) {
		t.Errorf("expanded unit issue links = %v", unitLinks)
	}
	unitLinkTexts := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((a) => a.textContent || "")`,
		jsLiteral(rowSel+" .task-units .task-unit a.issue-link"),
	))
	if !slices.Equal(unitLinkTexts, []string{"#11", "#12", "#13", "#17", "#18", "#19"}) {
		t.Errorf("expanded unit issue link texts = %v", unitLinkTexts)
	}
	if got := countNodes(t, ctx, rowSel+" .task-unit > .meta > .project"); got != 0 {
		t.Errorf("single-project expanded unit .project count = %d, want 0", got)
	}
	assertContains(t, queryText(t, ctx, rowSel+" .task-waits"),
		"Waiting for an answer from architect: Which deployment environment?, 20 minutes", "task waits")
	assertContains(t, queryText(t, ctx, rowSel+` .task-unit[data-id="19"] .waits`),
		"Verify deployment checklist: Waiting for an answer from architect: Which environment to verify?, 15 minutes",
		"unit wait in task expansion")
}

// TestHomepageTasksRootUnitsRow checks the "Units without a task" row is last
// when root open units exist and omitted otherwise.
func TestHomepageTasksRootUnitsRow(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("walkthrough Tasks heading = %q, want Tasks (2)", got)
	}
	expandSection(t, ctx, "tasks")

	keys := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#tasks details[data-key]")).map((el) => el.dataset.key || "")`)
	if !slices.Equal(keys, []string{"task:example/app:9", "units-without-task"}) {
		t.Fatalf("Tasks details keys = %v, want task then units-without-task", keys)
	}
	rootSel := `#tasks details[data-key="units-without-task"]`
	summary := queryText(t, ctx, rootSel+" > summary")
	for _, want := range []string{"Units without a task", "1 open"} {
		assertContains(t, summary, want, "root units summary")
	}
	if got := countNodes(t, ctx, rootSel+" > summary .blocked-count"); got != 0 {
		t.Errorf("unblocked root units summary .blocked-count count = %d, want 0", got)
	}
	if got := countNodes(t, ctx, rootSel+" .task-unit > .meta > .project"); got != 0 {
		t.Errorf("single-project root unit .project count = %d, want 0", got)
	}
	if got := queryText(t, ctx, rootSel+" .task-unit a.issue-link"); got != "#21" {
		t.Errorf("single-project root unit issue text = %q, want #21", got)
	}
	rootSegments := evalValue[[]string](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).map((el) => el.dataset.column || "")`,
		jsLiteral(rootSel+" > summary .progress-segment"),
	))
	if !slices.Equal(rootSegments, []string{"in-progress"}) {
		t.Errorf("root unit segment columns = %v, want [in-progress]", rootSegments)
	}
	if got := queryText(t, ctx, rootSel+" > summary .progress-breakdown"); got != "1 In progress" {
		t.Errorf("root unit progress breakdown = %q, want 1 In progress", got)
	}
	rootBar := evalValue[struct {
		Role  string `json:"role"`
		Aria  string `json:"aria"`
		Title string `json:"title"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const bar = document.querySelector(%s);
		if (!bar) return {};
		return {
			role: bar.getAttribute("role") || "",
			aria: bar.getAttribute("aria-label") || "",
			title: bar.getAttribute("title") || "",
		};
	})()`, jsLiteral(rootSel+" > summary .progress-bar")))
	if rootBar.Role != "img" || rootBar.Aria != "Unit progress: 1 In progress" ||
		rootBar.Title != "Unit progress: 1 In progress" {
		t.Errorf("root unit progress bar = %+v", rootBar)
	}
	if got := attrValues(t, ctx, rootSel+" .task-units .task-unit", "id"); !slices.Equal(got, []string{"21"}) {
		t.Errorf("root unit ids = %v, want [21]", got)
	}
	if got := queryText(t, ctx, rootSel+` .task-unit[data-id="21"] .line`); got != "In progress, engineer-1, 2 hours, usual 1 hour" {
		t.Errorf("root unit line = %q", got)
	}
	assertContains(t, queryText(t, ctx, rootSel+` .task-unit[data-id="21"] .waits`),
		"Waiting for machine load: two end-to-end test runs use all cores, 25 minutes", "root unit wait")

	doc := sampleDocument(t, "walkthrough")
	active := doc["active"].(map[string]any)
	active["units"] = []any{}
	renderValue(t, ctx, doc, "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("Tasks without root units heading = %q, want Tasks (1)", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="units-without-task"]`); got != 0 {
		t.Errorf("root units row count without root units = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="task:example/app:9"]`); got != 1 {
		t.Errorf("task row count without root units = %d, want 1", got)
	}

	rootUnit := homepageNTUnit(21, "example/app", "In progress")
	renderValue(t, ctx, homepageNTData(nil, nil, []any{rootUnit}, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("root-units-only Tasks heading = %q, want Tasks (1)", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="task:example/app:9"]`); got != 0 {
		t.Errorf("task row count with only root units = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="units-without-task"]`); got != 1 {
		t.Errorf("root units row count with only root units = %d, want 1", got)
	}
	if got := countNodes(t, ctx, "#tasks [data-empty]"); got != 0 {
		t.Errorf("empty markers with root units = %d, want 0", got)
	}

	renderValue(t, ctx, homepageNTData(nil, nil, nil, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (0)" {
		t.Errorf("empty Tasks heading = %q, want Tasks (0)", got)
	}
	if got := countNodes(t, ctx, "#tasks details"); got != 0 {
		t.Errorf("Tasks details count when empty = %d, want 0", got)
	}
	if got := countNodes(t, ctx, "#tasks [data-empty]"); got != 1 {
		t.Fatalf("Tasks empty markers = %d, want 1", got)
	}
	emptyText := queryText(t, ctx, "#tasks [data-empty]")
	if strings.TrimSpace(emptyText) == "" || strings.Contains(emptyText, "\n") {
		t.Errorf("Tasks empty state = %q, want one short line", emptyText)
	}
	if got := evalValue[int](t, ctx, `document.querySelector("#tasks [data-empty]").getClientRects().length`); got == 0 {
		t.Error("expanded empty Tasks state should be visible")
	}
}

// TestHomepageTasksBlockedCounts checks task and root-units summaries show the
// number of distinct blocked units, hide the badge at zero, keep the expanded
// blocked lines and waits, and dedupe single-project labels and issue text
// while keeping cross-project issue text intact.
func TestHomepageTasksBlockedCounts(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	unit := func(id int, project string, blocked []any) map[string]any {
		entry := homepageNTUnit(id, project, "In progress")
		entry["blocked"] = blocked
		return entry
	}
	blockedText := func(text string) map[string]any {
		return map[string]any{"kind": "dependency", "text": text, "item": nil}
	}
	u31 := unit(31, "example/app", []any{blockedText("Waiting for API"), blockedText("Waiting for API")})
	u32 := unit(32, "example/app", []any{blockedText("Blocked on decision"), blockedText("")})
	u33 := unit(33, "example/app", []any{})
	task := map[string]any{
		"project": "example/app",
		"item":    homepageNTItem(9, "task", "Blocked task", "example/app#9", "In progress"),
		"owner":   "architect",
		"waits": []any{map[string]any{
			"project": "example/app", "id": 1, "kind": "answer",
			"waited_session": "architect", "waited_item": nil,
			"reason":     "Which environment?",
			"started_at": "2026-12-17T09:40:00+08:00", "work_item": nil,
		}},
		"units":        []any{u31, u32, u33},
		"total_units":  3,
		"landed_units": 0,
		"all_units":    []any{u31, u32, u33},
	}
	u41 := unit(41, "example/app", []any{blockedText("Waiting for deploy")})
	u42 := unit(42, "example/app", []any{})
	renderValue(t, ctx, homepageNTData(nil, []any{task}, []any{u41, u42}, nil), "example/app")
	expandSection(t, ctx, "tasks")

	taskSel := `#tasks details[data-key="task:example/app:9"]`
	if got := queryText(t, ctx, taskSel+" > summary .badge.blocked-count"); got != "2 blocked" {
		t.Errorf("task blocked count = %q, want 2 blocked", got)
	}
	blockedLines := evalValue[int](t, ctx, fmt.Sprintf(
		`Array.from(document.querySelectorAll(%s)).filter((el) => !/usual/.test(el.textContent || "")).length`,
		jsLiteral(taskSel+" .task-unit .line"),
	))
	if got := countNodes(t, ctx, taskSel+" .task-unit"); got != 3 {
		t.Errorf("expanded task units = %d, want 3", got)
	}
	if blockedLines != 2 {
		t.Errorf("expanded blocked unit lines = %d, want 2 matching the summary count", blockedLines)
	}
	assertContains(t, queryText(t, ctx, taskSel+` .task-unit[data-id="31"] .line`), "Waiting for API", "blocked text")
	assertContains(t, queryText(t, ctx, taskSel+` .task-unit[data-id="32"] .line`), "Blocked on decision", "blocked text")
	assertContains(t, queryText(t, ctx, taskSel+" .task-waits"),
		"Waiting for an answer from architect: Which environment?, 20 minutes", "task waits")
	if got := queryText(t, ctx, taskSel+` .task-unit[data-id="31"] a.issue-link`); got != "#31" {
		t.Errorf("single-project expanded unit issue text = %q, want #31", got)
	}
	if got := countNodes(t, ctx, taskSel+" .task-unit > .meta > .project"); got != 0 {
		t.Errorf("single-project expanded unit .project count = %d, want 0", got)
	}

	rootSel := `#tasks details[data-key="units-without-task"]`
	if got := queryText(t, ctx, rootSel+" > summary .badge.blocked-count"); got != "1 blocked" {
		t.Errorf("root units blocked count = %q, want 1 blocked", got)
	}
	assertContains(t, queryText(t, ctx, rootSel+` .task-unit[data-id="41"] .line`), "Waiting for deploy", "root unit blocked text")
	if got := countNodes(t, ctx, rootSel+" .badge.blocked-count"); got != 1 {
		t.Errorf("root units .badge.blocked-count count = %d, want 1", got)
	}
	assertNotContains(t, queryText(t, ctx, rootSel+` .task-unit[data-id="42"] .line`), "blocked", "unblocked root unit line")

	crossUnit := unit(51, "example/app", []any{})
	crossUnit["item"] = homepageNTItem(51, "unit", "Cross repo unit", "other/repo#51", "In progress")
	crossRoot := unit(52, "example/app", []any{})
	crossRoot["item"] = homepageNTItem(52, "unit", "Cross repo root", "other/repo#52", "In progress")
	crossTask := map[string]any{
		"project":   "example/app",
		"item":      homepageNTItem(10, "task", "Cross repo task", "other/repo#10", "In progress"),
		"owner":     "architect",
		"waits":     []any{},
		"units":     []any{crossUnit},
		"all_units": []any{crossUnit},
	}
	renderValue(t, ctx, homepageNTData(nil, []any{crossTask}, []any{crossRoot}, nil), " EXAMPLE/APP ")
	expandSection(t, ctx, "tasks")
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:10"] > summary a.issue-link`); got != "other/repo#10" {
		t.Errorf("cross-project task issue text = %q, want other/repo#10", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="task:example/app:10"] .task-unit a.issue-link`); got != "other/repo#51" {
		t.Errorf("cross-project unit issue text = %q, want other/repo#51", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit a.issue-link`); got != "other/repo#52" {
		t.Errorf("cross-project root unit issue text = %q, want other/repo#52", got)
	}
	if got := countNodes(t, ctx, `#tasks .project`); got != 0 {
		t.Errorf("single-project trimmed case-insensitive .project count = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageTasksStableKeysOpenAndFocus checks task and root row keys keep
// open state and focus across a re-render that replaces content.
func TestHomepageTasksStableKeysOpenAndFocus(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	unit := homepageNTUnit(12, "example/app", "In progress")
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Original title", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "1 unit, 0 landed",
		"waits":        []any{},
		"units":        []any{unit},
		"total_units":  1,
		"landed_units": 0,
		"all_units":    []any{unit},
	}
	rootUnit := homepageNTUnit(21, "example/app", "In progress")
	data := homepageNTData(nil, []any{task}, []any{rootUnit}, nil)
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("Tasks heading = %q, want Tasks (2)", got)
	}
	expandSection(t, ctx, "tasks")

	initial := evalValue[map[string]string](t, ctx, `(() => {
		const task = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const root = document.querySelector('#tasks details[data-key="units-without-task"]');
		const taskSummary = task ? task.querySelector(":scope > summary") : null;
		const rootSummary = root ? root.querySelector(":scope > summary") : null;
		if (task) task.open = true;
		if (root) root.open = true;
		if (taskSummary) taskSummary.focus();
		return {
			taskKey: task ? (task.dataset.key || "") : "",
			taskFocus: taskSummary ? (taskSummary.dataset.focusKey || "") : "",
			rootKey: root ? (root.dataset.key || "") : "",
			rootFocus: rootSummary ? (rootSummary.dataset.focusKey || "") : "",
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
		};
	})()`)
	if initial["taskKey"] != "task:example/app:9" || initial["taskFocus"] != "task:example/app:9" {
		t.Errorf("task key/focus = %+v", initial)
	}
	if initial["rootKey"] != "units-without-task" || initial["rootFocus"] != "units-without-task" {
		t.Errorf("root key/focus = %+v", initial)
	}
	if initial["activeFocus"] != "task:example/app:9" {
		t.Errorf("focused summary key = %q, want task key", initial["activeFocus"])
	}

	// Change rendered content so updateSection replaces the section DOM and the
	// shared open/focus restoration path has to restore both.
	task["item"] = homepageNTItem(9, "task", "Changed title", "example/app#9", "In progress")
	data["now"] = "2026-12-17T11:00:00+08:00"
	renderValue(t, ctx, data, "example/app")

	after := evalValue[map[string]any](t, ctx, `(() => {
		const task = document.querySelector('#tasks details[data-key="task:example/app:9"]');
		const root = document.querySelector('#tasks details[data-key="units-without-task"]');
		const taskSummary = task ? task.querySelector(":scope > summary") : null;
		return {
			taskOpen: Boolean(task && task.open),
			rootOpen: Boolean(root && root.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			title: task ? (task.querySelector(".task-title-wrap .title")?.textContent || "") : "",
		};
	})()`)
	if after["title"] != "Changed title" {
		t.Errorf("task title after re-render = %v, want Changed title", after["title"])
	}
	if after["taskOpen"] != true || after["rootOpen"] != true {
		t.Errorf("open state after re-render = %+v, want both open", after)
	}
	if after["activeFocus"] != "task:example/app:9" {
		t.Errorf("focus key after re-render = %v, want task key", after["activeFocus"])
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#tasks .section-toggle");
		const body = document.getElementById("tasks-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden);
	})()`); !got {
		t.Error("expanded Tasks section should stay expanded after re-render")
	}
}

// TestHomepageTasksProjectFiltering checks tasks and root units are filtered by
// the project argument while an empty project shows all.
func TestHomepageTasksProjectFiltering(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	task := func(project string, id int) map[string]any {
		unit := homepageNTUnit(id*10+1, project, "In progress")
		return map[string]any{
			"project": project,
			"item": homepageNTItem(
				id, "task", fmt.Sprintf("Task %d", id), fmt.Sprintf("%s#%d", project, id), "In progress",
			),
			"owner":        "architect",
			"summary":      "",
			"waits":        []any{},
			"units":        []any{unit},
			"total_units":  1,
			"landed_units": 0,
			"all_units":    []any{unit},
		}
	}
	rootUnit := func(project string, id int) map[string]any {
		return homepageNTUnit(id, project, "In progress")
	}
	data := homepageNTData(
		nil,
		[]any{task("a/proj", 1), task("b/proj", 2)},
		[]any{rootUnit("a/proj", 11), rootUnit("b/proj", 21)},
		nil,
	)

	renderValue(t, ctx, data, "b/proj")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("b/proj Tasks heading = %q, want Tasks (2)", got)
	}
	expandSection(t, ctx, "tasks")
	keys := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#tasks details[data-key]")).map((el) => el.dataset.key || "")`)
	if !slices.Equal(keys, []string{"task:b/proj:2", "units-without-task"}) {
		t.Errorf("selected project task keys = %v", keys)
	}
	rootIds := attrValues(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit`, "id")
	if !slices.Equal(rootIds, []string{"21"}) {
		t.Errorf("selected project root unit ids = %v, want [21]", rootIds)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="task:a/proj:1"]`); got != 0 {
		t.Errorf("unselected project task row count = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="task:b/proj:2"] > summary > .project`); got != 0 {
		t.Errorf("selected-project task summary .project count = %d, want 0", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="task:b/proj:2"] > summary a.issue-link`); got != "#2" {
		t.Errorf("selected-project task issue text = %q, want #2", got)
	}
	if got := countNodes(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit > .meta > .project`); got != 0 {
		t.Errorf("selected-project root unit .project count = %d, want 0", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit[data-id="21"] a.issue-link`); got != "#21" {
		t.Errorf("selected-project root unit issue text = %q, want #21", got)
	}

	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (3)" {
		t.Errorf("all-project Tasks heading = %q, want Tasks (3)", got)
	}
	keys = evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#tasks details[data-key]")).map((el) => el.dataset.key || "")`)
	if !slices.Equal(keys, []string{"task:a/proj:1", "task:b/proj:2", "units-without-task"}) {
		t.Errorf("all-project task keys = %v", keys)
	}
	rootIds = attrValues(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit`, "id")
	if !slices.Equal(rootIds, []string{"11", "21"}) {
		t.Errorf("all-project root unit ids = %v, want [11 21]", rootIds)
	}
	if got := attrTexts(t, ctx, `#tasks details.task-row:not(.root-units-row) > summary > .project`); !slices.Equal(got, []string{"a/proj", "b/proj"}) {
		t.Errorf("all-project task project labels = %v, want [a/proj b/proj]", got)
	}
	if got := attrTexts(t, ctx, `#tasks details.task-row:not(.root-units-row) > summary a.issue-link`); !slices.Equal(got, []string{"a/proj#1", "b/proj#2"}) {
		t.Errorf("all-project task issue texts = %v, want [a/proj#1 b/proj#2]", got)
	}
	if got := attrTexts(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit > .meta > .project`); !slices.Equal(got, []string{"a/proj", "b/proj"}) {
		t.Errorf("all-project root unit project labels = %v, want [a/proj b/proj]", got)
	}
	if got := attrTexts(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit a.issue-link`); !slices.Equal(got, []string{"a/proj#11", "b/proj#21"}) {
		t.Errorf("all-project root unit issue texts = %v, want [a/proj#11 b/proj#21]", got)
	}
}

// TestHomepageTasksNullAndEscaping checks malformed or null task data renders
// safe fallbacks and untrusted text stays literal.
func TestHomepageTasksNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	nullTask := map[string]any{
		"project": "example/app",
		"item": map[string]any{
			"id": 5, "kind": "task", "title": "Task with no owner",
			"issue": nil, "status": "In progress",
		},
		"owner":        nil,
		"summary":      nil,
		"units":        nil,
		"waits":        nil,
		"total_units":  nil,
		"landed_units": nil,
		"all_units":    nil,
	}
	rootUnit := map[string]any{
		"project": "example/app",
		"item": map[string]any{
			"id": 6, "kind": "unit", "title": "Unit with no session",
			"issue": nil, "status": nil,
		},
		"session":       nil,
		"session_role":  nil,
		"status_at":     nil,
		"usual_seconds": nil,
		"usual_count":   0,
		"blocked":       nil,
		"waits":         nil,
	}
	renderValue(t, ctx, homepageNTData(nil, []any{nullTask}, []any{rootUnit}, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("null tasks heading = %q, want Tasks (2)", got)
	}
	expandSection(t, ctx, "tasks")

	rowSel := `#tasks details[data-key="task:example/app:5"]`
	summary := queryText(t, ctx, rowSel+" > summary")
	for _, want := range []string{"Task 5", "Task with no owner", "owner: Unspecified", "0 / 0 landed"} {
		assertContains(t, summary, want, "null task summary")
	}
	assertNotContains(t, summary, "example/app", "single-project null task summary")
	assertNotContains(t, summary, "example/app", "null task summary single-project dedupe")
	if got := countNodes(t, ctx, rowSel+" > summary .blocked-count"); got != 0 {
		t.Errorf("null task summary .blocked-count count = %d, want 0", got)
	}
	if got := countNodes(t, ctx, rowSel+" .task-units a.issue-link"); got != 0 {
		t.Errorf("task with null issue rendered %d issue links, want 0", got)
	}
	assertContains(t, queryText(t, ctx, rowSel+" .task-body"), "No units.", "empty all_units")
	if got := queryText(t, ctx, `#tasks details[data-key="units-without-task"] .task-unit[data-id="6"] .line`); got != "Status unknown, No session, None, no usual duration" {
		t.Errorf("null root unit line = %q", got)
	}
	assertNoNullish(t, ctx)

	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	evilUnit := map[string]any{
		"project": "example/app",
		"item": map[string]any{
			"id": 7, "kind": "unit", "title": evilScript,
			"issue": evilImg, "status": "In progress",
		},
		"session":       evilScript,
		"status_at":     "2026-12-17T09:00:00+08:00",
		"usual_seconds": 60,
		"blocked": []any{map[string]any{
			"kind": "dependency", "text": evilImg, "item": nil,
		}},
		"waits": []any{map[string]any{
			"project": "example/app", "id": 2, "kind": "answer",
			"waited_session": evilScript, "waited_item": nil,
			"reason": evilImg, "started_at": "2026-12-17T09:00:00+08:00",
			"work_item": map[string]any{
				"id": 40, "kind": "work-item", "title": quoted,
				"issue": nil, "status": "In progress",
			},
		}},
	}
	evilTask := map[string]any{
		"project": "example/app",
		"item": map[string]any{
			"id": 9, "kind": "task", "title": evilImg,
			"issue": "example/app#9", "status": "In progress",
		},
		"owner": evilScript,
		"waits": []any{map[string]any{
			"project": "example/app", "id": 3, "kind": "answer",
			"waited_session": evilScript, "waited_item": nil,
			"reason": evilImg, "started_at": "2026-12-17T09:00:00+08:00",
			"work_item": map[string]any{
				"id": 41, "kind": "work-item", "title": quoted,
				"issue": nil, "status": "In progress",
			},
		}},
		"units":        []any{evilUnit},
		"total_units":  1,
		"landed_units": 0,
		"all_units":    []any{evilUnit},
	}
	renderValue(t, ctx, homepageNTData(nil, []any{evilTask}, nil, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("evil task heading = %q, want Tasks (1)", got)
	}

	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Tasks data was executed")
	}
	if n := countNodes(t, ctx, "#tasks script, #tasks img, #tasks b"); n != 0 {
		t.Errorf("HTML in Tasks data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#tasks")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, text, want, "Tasks escaped text")
	}
	if got := countNodes(t, ctx, `#tasks .task-unit a[href]`); got != 0 {
		t.Errorf("malformed unit issue rendered %d anchors, want 0", got)
	}
}

// TestHomepageNeedsSectionCollapsedCountToggleAndZero checks the Needs you
// section starts collapsed, shows its filtered count, toggles independently
// from Tasks and shows its empty line after expanding at zero.
func TestHomepageNeedsSectionCollapsedCountToggleAndZero(t *testing.T) {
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
	state := func(id string) string {
		t.Helper()
		return evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const toggle = document.querySelector("#%s .section-toggle");
			const body = document.getElementById("%s-body");
			const expanded = toggle ? (toggle.getAttribute("aria-expanded") || "") : "";
			const hidden = body ? String(body.hidden) : "";
			const display = body ? getComputedStyle(body).display : "";
			return expanded + ":" + hidden + ":" + display;
		})()`, id, id))
	}

	renderValue(t, ctx, homepageNTData([]any{waiting("a/proj", 1), waiting("a/proj", 2)}, nil, nil, nil), "a/proj")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (2)" {
		t.Errorf("Needs you heading = %q, want Needs you (2)", got)
	}
	if got := state("needs"); got != "false:true:none" {
		t.Errorf("initial Needs you state = %q, want false:true:none", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle-label").click(); return true; })()`)
	if got := state("needs"); got != "true:false:block" {
		t.Errorf("expanded Needs you state = %q, want true:false:block", got)
	}
	if got := evalValue[int](t, ctx, `document.querySelector("#needs article.waiting-item").getClientRects().length`); got == 0 {
		t.Error("expanded Needs you card should be visible")
	}
	if got := state("tasks"); got != "false:true:none" {
		t.Errorf("Tasks changed when Needs you expanded: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle").click(); return true; })()`)
	if got := state("needs"); got != "false:true:none" {
		t.Errorf("collapsed Needs you state = %q, want false:true:none", got)
	}

	renderValue(t, ctx, homepageNTData([]any{waiting("b/proj", 3)}, nil, nil, nil), "a/proj")
	if got := queryText(t, ctx, "#needs > h2"); got != "Needs you (0)" {
		t.Errorf("filtered zero Needs you heading = %q, want Needs you (0)", got)
	}
	if got := state("needs"); got != "false:true:none" {
		t.Errorf("zero Needs you should stay collapsed: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#needs .section-toggle").click(); return true; })()`)
	if got := evalValue[bool](t, ctx, `(() => {
		const empty = document.querySelector("#needs [data-empty]");
		return Boolean(empty && empty.getClientRects().length > 0 && empty.textContent === "Nothing is waiting for you.");
	})()`); !got {
		t.Error("expanded zero Needs you should show its empty line")
	}
}

// TestHomepageTasksSectionCollapsedCountToggleAndZero checks the Tasks section
// starts collapsed, counts task rows plus the root-units row, toggles
// independently and shows its empty line after expanding at zero.
func TestHomepageTasksSectionCollapsedCountToggleAndZero(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	unit := homepageNTUnit(12, "example/app", "In progress")
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Task title", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        []any{unit},
		"total_units":  1,
		"landed_units": 0,
		"all_units":    []any{unit},
	}
	rootUnit := homepageNTUnit(21, "example/app", "In progress")
	state := func(id string) string {
		t.Helper()
		return evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const toggle = document.querySelector("#%s .section-toggle");
			const body = document.getElementById("%s-body");
			const expanded = toggle ? (toggle.getAttribute("aria-expanded") || "") : "";
			const hidden = body ? String(body.hidden) : "";
			const display = body ? getComputedStyle(body).display : "";
			return expanded + ":" + hidden + ":" + display;
		})()`, id, id))
	}

	renderValue(t, ctx, homepageNTData(nil, []any{task}, []any{rootUnit}, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (2)" {
		t.Errorf("Tasks heading = %q, want Tasks (2)", got)
	}
	if got := state("tasks"); got != "false:true:none" {
		t.Errorf("initial Tasks state = %q, want false:true:none", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#tasks .section-toggle-label").click(); return true; })()`)
	if got := state("tasks"); got != "true:false:block" {
		t.Errorf("expanded Tasks state = %q, want true:false:block", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const taskRow = document.querySelector("#tasks details[data-key=\"task:example/app:9\"] > summary");
		const rootRow = document.querySelector("#tasks details[data-key=\"units-without-task\"] > summary");
		return Boolean(taskRow && taskRow.getClientRects().length > 0 && rootRow && rootRow.getClientRects().length > 0);
	})()`); !got {
		t.Error("expanded Tasks rows should be visible")
	}
	if got := state("needs"); got != "false:true:none" {
		t.Errorf("Needs you changed when Tasks expanded: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#tasks .section-toggle").click(); return true; })()`)
	if got := state("tasks"); got != "false:true:none" {
		t.Errorf("collapsed Tasks state = %q, want false:true:none", got)
	}

	renderValue(t, ctx, homepageNTData(nil, nil, []any{rootUnit}, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (1)" {
		t.Errorf("root-units-only Tasks heading = %q, want Tasks (1)", got)
	}
	expandSection(t, ctx, "tasks")
	if got := evalValue[int](t, ctx, `document.querySelector("#tasks details[data-key=\"units-without-task\"] > summary").getClientRects().length`); got == 0 {
		t.Error("expanded root-units-only Tasks row should be visible")
	}

	renderValue(t, ctx, homepageNTData(nil, nil, nil, nil), "example/app")
	if got := queryText(t, ctx, "#tasks > h2"); got != "Tasks (0)" {
		t.Errorf("empty Tasks heading = %q, want Tasks (0)", got)
	}
	if got := state("tasks"); got != "true:false:block" {
		t.Errorf("expanded Tasks should stay expanded at zero: %q", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const empty = document.querySelector("#tasks [data-empty]");
		return Boolean(empty && empty.getClientRects().length > 0 && empty.textContent === "No open task.");
	})()`); !got {
		t.Error("expanded zero Tasks should show No open task.")
	}
}

// TestHomepageTasksStatusBreakdownAndLinks checks task status breakdowns,
// View units links on task and root rows, and omission for empty all_units.
func TestHomepageTasksStatusBreakdownAndLinks(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	expandSection(t, ctx, "tasks")

	taskSel := `#tasks details[data-key="task:example/app:9"]`
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.taskKey || ""`, jsLiteral(taskSel),
	)); got != "task:example/app:9" {
		t.Errorf("task row data-task-key = %q, want task:example/app:9", got)
	}
	const wantBreakdown = "Unit status: 2 Done, 1 Ready to land, 1 In progress, 2 Queued"
	if got := queryText(t, ctx, taskSel+" > summary > .task-status-breakdown"); got != wantBreakdown {
		t.Errorf("task 9 breakdown = %q, want %q", got, wantBreakdown)
	}
	if got := evalValue[bool](t, ctx, fmt.Sprintf(`(() => {
		const breakdown = document.querySelector(%s);
		const prev = breakdown ? breakdown.previousElementSibling : null;
		return Boolean(prev && prev.classList.contains("task-landed"));
	})()`, jsLiteral(taskSel+" > summary > .task-status-breakdown"))); !got {
		t.Error("task 9 breakdown should follow task-landed")
	}

	wantTaskLink := taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		TaskKey: "task:example/app:9", AriaLabel: "View units for example/app#9",
	}
	if got := readTaskLink(t, ctx, taskSel+" > summary > .task-units-link"); got != wantTaskLink {
		t.Errorf("task 9 units link = %+v, want %+v", got, wantTaskLink)
	}

	rootSel := `#tasks details[data-key="units-without-task"]`
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).dataset.unitsRoot || ""`, jsLiteral(rootSel),
	)); got != "true" {
		t.Errorf("root row data-units-root = %q, want true", got)
	}
	if got := queryText(t, ctx, rootSel+" > summary > .task-status-breakdown"); got != "Unit status: 1 In progress" {
		t.Errorf("root row breakdown = %q, want Unit status: 1 In progress", got)
	}
	wantRootLink := taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		UnitsRoot: "true", AriaLabel: "View units without a task",
	}
	if got := readTaskLink(t, ctx, rootSel+" > summary > .task-units-link"); got != wantRootLink {
		t.Errorf("root row units link = %+v, want %+v", got, wantRootLink)
	}

	emptyTask := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(5, "task", "Task without units", "", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        []any{},
		"total_units":  0,
		"landed_units": 0,
		"all_units":    []any{},
	}
	renderValue(t, ctx, homepageNTData(nil, []any{emptyTask}, nil, nil), "example/app")
	expandSection(t, ctx, "tasks")
	emptySel := `#tasks details[data-task-key="task:example/app:5"]`
	if got := countNodes(t, ctx, emptySel+" > summary > .task-status-breakdown"); got != 0 {
		t.Errorf("empty all_units breakdown count = %d, want 0", got)
	}
	wantEmptyLink := taskLinkState{
		Href: "#units", Text: "View units", NavTarget: "units",
		TaskKey: "task:example/app:5", AriaLabel: "View units for Task 5",
	}
	if got := readTaskLink(t, ctx, emptySel+" > summary > .task-units-link"); got != wantEmptyLink {
		t.Errorf("empty task units link = %+v, want %+v", got, wantEmptyLink)
	}
}

// TestHomepageTasksToUnitsAnchorNavigation checks View units opens collapsed
// ancestor details, highlights matching cards, focuses the first card toggle
// and falls back to the section when no card matches.
func TestHomepageTasksToUnitsAnchorNavigation(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	units := make([]any, 0, 6)
	for id := 1; id <= 6; id++ {
		units = append(units, homepageNTUnit(id, "example/app", "Dispatched"))
	}
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Queued task", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        units,
		"total_units":  6,
		"landed_units": 0,
		"all_units":    units,
	}
	rootUnit := homepageNTUnit(21, "example/app", "Dispatched")
	renderValue(t, ctx, homepageNTData(nil, []any{task}, []any{rootUnit}, nil), "example/app")
	expandSection(t, ctx, "tasks")

	collapseSel := `#units details[data-key="units-collapse:queued"]`
	if got := evalValue[bool](t, ctx, fmt.Sprintf(
		`Boolean(document.querySelector(%s) && document.querySelector(%s).open)`, jsLiteral(collapseSel), jsLiteral(collapseSel),
	)); got {
		t.Fatal("queued collapse should start closed")
	}
	if !evalValue[bool](t, ctx, `(() => {
		window.__fetchCount = 0;
		const original = window.fetch;
		window.fetch = (...args) => {
			window.__fetchCount += 1;
			return original(...args);
		};
		const link = document.querySelector('#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click task View units link")
	}

	type unitsNavResult struct {
		TaskOpen       bool     `json:"taskOpen"`
		RootOpen       bool     `json:"rootOpen"`
		CollapseOpen   bool     `json:"collapseOpen"`
		Anchors        []string `json:"anchors"`
		ActiveClass    string   `json:"activeClass"`
		ActiveCard     string   `json:"activeCard"`
		ActiveFocusKey string   `json:"activeFocusKey"`
		ActiveVisible  bool     `json:"activeVisible"`
		Hash           string   `json:"hash"`
		FetchCount     int      `json:"fetchCount"`
	}
	readNav := func() unitsNavResult {
		t.Helper()
		return evalValue[unitsNavResult](t, ctx, `(() => {
			const task = document.querySelector('#tasks details[data-task-key="task:example/app:9"]');
			const root = document.querySelector('#tasks details[data-units-root="true"]');
			const collapse = document.querySelector('#units details[data-key="units-collapse:queued"]');
			const active = document.activeElement;
			const activeCard = active && active.closest ? active.closest(".unit-card") : null;
			return {
				taskOpen: Boolean(task && task.open),
				rootOpen: Boolean(root && root.open),
				collapseOpen: Boolean(collapse && collapse.open),
				anchors: Array.from(document.querySelectorAll("#units .unit-card.anchor-target"))
					.map((card) => card.dataset.id || ""),
				activeClass: active ? active.className : "",
				activeCard: activeCard ? (activeCard.dataset.id || "") : "",
				activeFocusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
				activeVisible: Boolean(active && active.getClientRects().length > 0),
				hash: window.location.hash,
				fetchCount: window.__fetchCount || 0,
			};
		})()`)
	}

	got := readNav()
	if got.TaskOpen || got.RootOpen {
		t.Errorf("View units toggled task rows: %+v", got)
	}
	if !got.CollapseOpen {
		t.Error("View units did not open the collapsed ancestor details")
	}
	if !slices.Equal(got.Anchors, []string{"1", "2", "3", "4", "5", "6"}) {
		t.Errorf("task View units anchors = %v, want cards 1-6", got.Anchors)
	}
	if got.ActiveClass != "unit-toggle" || got.ActiveCard != "1" ||
		got.ActiveFocusKey != "unit-toggle:unit:active:example/app:1" || !got.ActiveVisible {
		t.Errorf("task View units focus = %+v, want first matching card toggle", got)
	}
	if got.Hash != "" || got.FetchCount != 0 {
		t.Errorf("task View units changed hash=%q or fetched %d times", got.Hash, got.FetchCount)
	}

	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-units-root="true"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click root View units link")
	}
	rootGot := readNav()
	if rootGot.RootOpen || rootGot.TaskOpen {
		t.Errorf("root View units toggled task rows: %+v", rootGot)
	}
	if !rootGot.CollapseOpen {
		t.Error("root View units did not open the collapsed ancestor details")
	}
	if !slices.Equal(rootGot.Anchors, []string{"21"}) {
		t.Errorf("root View units anchors = %v, want only root card 21", rootGot.Anchors)
	}
	if rootGot.ActiveClass != "unit-toggle" || rootGot.ActiveCard != "21" ||
		rootGot.ActiveFocusKey != "unit-toggle:unit:active:example/app:21" {
		t.Errorf("root View units focus = %+v, want root card toggle", rootGot)
	}
	if rootGot.Hash != "" || rootGot.FetchCount != 0 {
		t.Errorf("root View units changed hash=%q or fetched %d times", rootGot.Hash, rootGot.FetchCount)
	}

	emptyTask := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(5, "task", "No unit task", "example/app#5", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        []any{},
		"total_units":  0,
		"landed_units": 0,
		"all_units":    []any{},
	}
	renderValue(t, ctx, homepageNTData(nil, []any{emptyTask}, nil, nil), "example/app")
	expandSection(t, ctx, "tasks")
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-task-key="task:example/app:5"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click no-match View units link")
	}
	fallback := evalValue[struct {
		TaskOpen bool   `json:"taskOpen"`
		ActiveID string `json:"activeId"`
		FocusKey string `json:"focusKey"`
		TabIndex string `json:"tabIndex"`
		Hash     string `json:"hash"`
	}](t, ctx, `(() => {
		const row = document.querySelector('#tasks details[data-task-key="task:example/app:5"]');
		const active = document.activeElement;
		return {
			taskOpen: Boolean(row && row.open),
			activeId: active ? (active.id || "") : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			tabIndex: active ? (active.getAttribute("tabindex") || "") : "",
			hash: window.location.hash,
		};
	})()`)
	if fallback.TaskOpen {
		t.Error("no-match View units toggled the task row")
	}
	if fallback.ActiveID != "units" || fallback.FocusKey != "section:units" || fallback.TabIndex != "-1" {
		t.Errorf("no-match View units focus = %+v, want #units section", fallback)
	}
	if fallback.Hash != "" {
		t.Errorf("no-match View units changed hash to %q", fallback.Hash)
	}
}

// TestHomepageTasksToUnitsAnchorNavigationExpandsCollapsedColumns checks View
// units expands every collapsed column containing matching cards before
// scrolling to and focusing the first matching card.
func TestHomepageTasksToUnitsAnchorNavigationExpandsCollapsedColumns(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 400)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}

	units := []any{
		homepageNTUnit(12, "example/app", "Submitted"),
		homepageNTUnit(13, "example/app", "Boarded"),
		homepageNTUnit(11, "example/app", "Landed"),
		homepageNTUnit(14, "example/app", "Mystery"),
	}
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Collapsed column task", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        units,
		"total_units":  len(units),
		"landed_units": 0,
		"all_units":    units,
	}
	renderValue(t, ctx, homepageNTData(nil, []any{task}, nil, nil), "example/app")
	expandSection(t, ctx, "tasks")

	collapsible := []string{"in-review", "ready-to-land", "done", "other"}
	for _, key := range collapsible {
		column := homepageUnitColumnStateFor(t, ctx, key)
		if column.Collapsible != "true" || column.Expanded != "false" ||
			column.ToggleExpanded != "false" || !column.BodyHidden || column.BodyVisible ||
			column.VisibleCards != 0 {
			t.Fatalf("%s column before View units = %+v, want collapsed with hidden cards", key, column)
		}
	}

	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click task View units link")
	}

	for _, key := range collapsible {
		column := homepageUnitColumnStateFor(t, ctx, key)
		if column.Expanded != "true" || column.ToggleExpanded != "true" ||
			column.BodyHidden || !column.BodyVisible || column.VisibleCards == 0 {
			t.Errorf("%s column after View units = %+v, want expanded with visible cards", key, column)
		}
	}
	for _, id := range []string{"12", "13", "11", "14"} {
		selector := fmt.Sprintf(`#units .unit-card[data-id="%s"]`, id)
		if rects := evalValue[int](t, ctx, fmt.Sprintf(
			`document.querySelector(%s).getClientRects().length`, jsLiteral(selector),
		)); rects == 0 {
			t.Errorf("%s is not visible after View units", selector)
		}
	}
	got := evalValue[struct {
		Anchors          []string `json:"anchors"`
		ActiveClass      string   `json:"activeClass"`
		ActiveCard       string   `json:"activeCard"`
		ActiveFocusKey   string   `json:"activeFocusKey"`
		ActiveVisible    bool     `json:"activeVisible"`
		ActiveInViewport bool     `json:"activeInViewport"`
		ActiveTop        float64  `json:"activeTop"`
		HeaderBottom     float64  `json:"headerBottom"`
		HeaderPosition   string   `json:"headerPosition"`
		ScrollY          float64  `json:"scrollY"`
	}](t, ctx, `(() => {
		const active = document.activeElement;
		const activeCard = active && active.closest ? active.closest(".unit-card") : null;
		const rect = active ? active.getBoundingClientRect() : null;
		const header = document.querySelector("header");
		const headerRect = header ? header.getBoundingClientRect() : null;
		return {
			anchors: Array.from(document.querySelectorAll("#units .unit-card.anchor-target"))
				.map((card) => card.dataset.id || ""),
			activeClass: active ? active.className : "",
			activeCard: activeCard ? (activeCard.dataset.id || "") : "",
			activeFocusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			activeVisible: Boolean(active && active.getClientRects().length > 0),
			activeInViewport: Boolean(rect && rect.top >= 0 && rect.bottom <= window.innerHeight),
			activeTop: rect ? rect.top : -1,
			headerBottom: headerRect ? headerRect.bottom : -1,
			headerPosition: header ? getComputedStyle(header).position : "",
			scrollY: window.scrollY,
		};
	})()`)
	if !slices.Equal(got.Anchors, []string{"12", "13", "11", "14"}) {
		t.Errorf("task View units anchors = %v, want cards 12, 13, 11, 14", got.Anchors)
	}
	if got.ActiveClass != "unit-toggle" || got.ActiveCard != "12" ||
		got.ActiveFocusKey != "unit-toggle:unit:active:example/app:12" ||
		!got.ActiveVisible || !got.ActiveInViewport || got.ScrollY <= 0 {
		t.Errorf("task View units focus = %+v, want visible in-viewport card 12 toggle after scroll", got)
	}
	if got.HeaderPosition != "sticky" || got.HeaderBottom <= 0 || got.ActiveTop <= got.HeaderBottom {
		t.Errorf("task View units focus top = %.1f, sticky header bottom = %.1f (position %q), want focus below header", got.ActiveTop, got.HeaderBottom, got.HeaderPosition)
	}

	renderValue(t, ctx, homepageNTData(nil, []any{task}, nil, nil), "example/app")
	for _, key := range collapsible {
		column := homepageUnitColumnStateFor(t, ctx, key)
		if column.Expanded != "true" || column.ToggleExpanded != "true" || column.BodyHidden || !column.BodyVisible {
			t.Errorf("%s column after re-render = %+v, want expanded state preserved", key, column)
		}
	}
}

// TestHomepageRootUnitsAnchorNavigationExpandsCollapsedColumn checks the
// root-level View units link expands a collapsed column around its card.
func TestHomepageRootUnitsAnchorNavigationExpandsCollapsedColumn(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 400)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	rootUnit := homepageNTUnit(21, "example/app", "Boarded")
	renderValue(t, ctx, homepageNTData(nil, nil, []any{rootUnit}, nil), "example/app")
	expandSection(t, ctx, "tasks")

	before := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
	if before.Collapsible != "true" || before.Expanded != "false" ||
		before.ToggleExpanded != "false" || !before.BodyHidden || before.BodyVisible {
		t.Fatalf("ready-to-land column before root View units = %+v, want collapsed", before)
	}
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-units-root="true"] > summary > .task-units-link');
		if (!link) return false;
		link.click();
		return true;
	})()`) {
		t.Fatal("failed to click root View units link")
	}

	after := homepageUnitColumnStateFor(t, ctx, "ready-to-land")
	if after.Expanded != "true" || after.ToggleExpanded != "true" ||
		after.BodyHidden || !after.BodyVisible || after.VisibleCards != 1 {
		t.Errorf("ready-to-land column after root View units = %+v, want expanded with visible card", after)
	}
	got := evalValue[struct {
		Anchor         bool    `json:"anchor"`
		ActiveCard     string  `json:"activeCard"`
		FocusKey       string  `json:"focusKey"`
		Visible        bool    `json:"visible"`
		ActiveTop      float64 `json:"activeTop"`
		HeaderBottom   float64 `json:"headerBottom"`
		HeaderPosition string  `json:"headerPosition"`
		ScrollY        float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const card = document.querySelector('#units .unit-card[data-id="21"]');
		const active = document.activeElement;
		const activeCard = active && active.closest ? active.closest(".unit-card") : null;
		const rect = active ? active.getBoundingClientRect() : null;
		const header = document.querySelector("header");
		const headerRect = header ? header.getBoundingClientRect() : null;
		return {
			anchor: Boolean(card && card.classList.contains("anchor-target")),
			activeCard: activeCard ? (activeCard.dataset.id || "") : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			visible: Boolean(active && active.getClientRects().length > 0),
			activeTop: rect ? rect.top : -1,
			headerBottom: headerRect ? headerRect.bottom : -1,
			headerPosition: header ? getComputedStyle(header).position : "",
			scrollY: window.scrollY,
		};
	})()`)
	if !got.Anchor || got.ActiveCard != "21" ||
		got.FocusKey != "unit-toggle:unit:active:example/app:21" || !got.Visible {
		t.Errorf("root View units state = %+v, want visible focused card 21 toggle", got)
	}
	if got.HeaderPosition != "sticky" || got.HeaderBottom <= 0 || got.ActiveTop <= got.HeaderBottom || got.ScrollY <= 0 {
		t.Errorf("root View units focus top = %.1f, sticky header bottom = %.1f (position %q, scrollY %.1f), want scrolled focus below header", got.ActiveTop, got.HeaderBottom, got.HeaderPosition, got.ScrollY)
	}
}

// TestHomepageTasksToUnitsKeyboardEnter checks native keyboard activation of
// View units opens collapsed details and focuses the first card toggle without
// expanding the card itself.
func TestHomepageTasksToUnitsKeyboardEnter(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)

	units := make([]any, 0, 6)
	for id := 1; id <= 6; id++ {
		units = append(units, homepageNTUnit(id, "example/app", "Dispatched"))
	}
	task := map[string]any{
		"project":      "example/app",
		"item":         homepageNTItem(9, "task", "Queued task", "example/app#9", "In progress"),
		"owner":        "architect",
		"summary":      "",
		"waits":        []any{},
		"units":        units,
		"total_units":  6,
		"landed_units": 0,
		"all_units":    units,
	}
	renderValue(t, ctx, homepageNTData(nil, []any{task}, nil, nil), "example/app")
	expandSection(t, ctx, "tasks")
	if !evalValue[bool](t, ctx, `(() => {
		const link = document.querySelector('#tasks details[data-task-key="task:example/app:9"] > summary > .task-units-link');
		if (!link) return false;
		link.focus();
		return document.activeElement === link;
	})()`) {
		t.Fatal("failed to focus View units link")
	}
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("Enter key failed: %v", err)
	}
	state := evalValue[struct {
		CollapseOpen bool   `json:"collapseOpen"`
		AnchorIDs    int    `json:"anchorIds"`
		ActiveClass  string `json:"activeClass"`
		ActiveCard   string `json:"activeCard"`
		FocusKey     string `json:"focusKey"`
		CardHidden   bool   `json:"cardHidden"`
		CardExpanded string `json:"cardExpanded"`
		Hash         string `json:"hash"`
	}](t, ctx, `(() => {
		const collapse = document.querySelector('#units details[data-key="units-collapse:queued"]');
		const active = document.activeElement;
		const card = active && active.closest ? active.closest(".unit-card") : null;
		const toggle = card ? card.querySelector(".unit-toggle") : null;
		const details = toggle ? document.getElementById(toggle.getAttribute("aria-controls") || "") : null;
		return {
			collapseOpen: Boolean(collapse && collapse.open),
			anchorIds: document.querySelectorAll("#units .unit-card.anchor-target").length,
			activeClass: active ? active.className : "",
			activeCard: card ? (card.dataset.id || "") : "",
			focusKey: active && active.dataset ? (active.dataset.focusKey || "") : "",
			cardHidden: details ? details.hidden : false,
			cardExpanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			hash: window.location.hash,
		};
	})()`)
	if !state.CollapseOpen || state.AnchorIDs != 6 {
		t.Errorf("Enter on View units state = %+v, want collapse open with 6 anchors", state)
	}
	if state.ActiveClass != "unit-toggle" || state.ActiveCard != "1" ||
		state.FocusKey != "unit-toggle:unit:active:example/app:1" {
		t.Errorf("Enter on View units focus = %+v, want first card toggle", state)
	}
	if !state.CardHidden || state.CardExpanded != "false" {
		t.Errorf("Enter on View units opened the card: %+v", state)
	}
	if state.Hash != "" {
		t.Errorf("Enter on View units changed hash to %q", state.Hash)
	}
}

// TestHomepageNeedsTasksSingleProjectDedupe checks project badges, issue
// prefixes and structured item references in Needs you, Tasks and wait lines.
func TestHomepageNeedsTasksSingleProjectDedupe(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	waiting := func(project string, id int, item map[string]any) map[string]any {
		return map[string]any{
			"project": project, "id": id, "kind": "decision",
			"question": fmt.Sprintf("Question %d", id), "context": "Context",
			"options": []any{}, "recommendation": "", "raised_by": "architect",
			"raised_at": "2026-12-17T09:00:00+08:00", "item": item,
		}
	}
	unit := homepageNTUnit(70, "example/app", "In progress")
	unit["waits"] = []any{
		map[string]any{
			"project": "example/app", "id": 1, "kind": "conflict",
			"waited_session": nil,
			"waited_item":    homepageNTItem(12, "unit", "Same project target", "example/app#12", "In progress"),
			"reason":         "Same project conflict",
			"started_at":     "2026-12-17T09:40:00+08:00", "work_item": nil,
		},
		map[string]any{
			"project": "example/app", "id": 2, "kind": "conflict",
			"waited_session": nil,
			"waited_item":    homepageNTItem(13, "unit", "Other project target", "example/web#13", "In progress"),
			"reason":         "Other project conflict",
			"started_at":     "2026-12-17T09:40:00+08:00", "work_item": nil,
		},
	}
	task := map[string]any{
		"project": "example/app",
		"item": homepageNTItem(
			9, "task", "Same project task", "example/app#9", "In progress",
		),
		"owner": "architect", "summary": "", "waits": []any{},
		"units": []any{unit}, "total_units": 1, "landed_units": 0, "all_units": []any{unit},
	}
	crossTask := map[string]any{
		"project": "example/app",
		"item": homepageNTItem(
			10, "task", "Cross-project issue task", "example/web#10", "In progress",
		),
		"owner": "architect", "summary": "", "waits": []any{},
		"units": []any{}, "total_units": 0, "landed_units": 0, "all_units": []any{},
	}
	data := homepageNTData(
		[]any{
			waiting("example/app", 1, homepageNTItem(19, "unit", "Same project item", "example/app#19", "In progress")),
			waiting("example/app", 2, homepageNTItem(20, "unit", "Other project item", "example/web#20", "In progress")),
		},
		[]any{task, crossTask},
		nil,
		nil,
	)

	renderValue(t, ctx, data, "example/app")
	expandSection(t, ctx, "needs")
	expandSection(t, ctx, "tasks")

	waitingSel := `#needs article.waiting-item[data-id="1"]`
	if got := countNodes(t, ctx, waitingSel+" > .meta > .project"); got != 0 {
		t.Errorf("matching waiting project badges = %d, want 0", got)
	}
	if got := queryText(t, ctx, waitingSel+" .item-field .item-issue"); got != "#19" {
		t.Errorf("matching waiting item issue = %q, want #19", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(waitingSel+" .item-field .item-issue"),
	)); got != "example/app#19" {
		t.Errorf("matching waiting item issue title = %q, want example/app#19", got)
	}
	otherWaiting := `#needs article.waiting-item[data-id="2"]`
	if got := queryText(t, ctx, otherWaiting+" .item-field .item-issue"); got != "example/web#20" {
		t.Errorf("cross-project waiting item issue = %q, want full issue", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(otherWaiting+" .item-field .item-issue"),
	)); got != "" {
		t.Errorf("cross-project waiting item title = %q, want none", got)
	}

	taskSel := `#tasks details[data-task-key="task:example/app:9"] > summary`
	if got := countNodes(t, ctx, taskSel+" > .project"); got != 0 {
		t.Errorf("matching task project badges = %d, want 0", got)
	}
	taskLink := evalValue[homepageNTLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(taskSel+" a.issue-link")))
	if taskLink.Href != "https://github.com/example/app/issues/9" || taskLink.Text != "#9" ||
		taskLink.AriaLabel != "example/app#9" || taskLink.Target != "_blank" ||
		!strings.Contains(taskLink.Rel, "noopener") {
		t.Errorf("matching task issue link = %+v", taskLink)
	}
	crossSel := `#tasks details[data-task-key="task:example/app:10"] > summary`
	crossLink := evalValue[homepageNTLink](t, ctx, fmt.Sprintf(`(() => {
		const a = document.querySelector(%s);
		if (!a) return { href: "", text: "", target: "", rel: "", ariaLabel: "" };
		return {
			href: a.getAttribute("href") || "",
			text: a.textContent || "",
			target: a.getAttribute("target") || "",
			rel: a.getAttribute("rel") || "",
			ariaLabel: a.getAttribute("aria-label") || "",
		};
	})()`, jsLiteral(crossSel+" a.issue-link")))
	if crossLink.Text != "example/web#10" || crossLink.AriaLabel != "" ||
		crossLink.Href != "https://github.com/example/web/issues/10" {
		t.Errorf("cross-project task issue link = %+v", crossLink)
	}
	if got := countNodes(t, ctx, crossSel+" > .project"); got != 0 {
		t.Errorf("cross-project issue task project badges = %d, want 0", got)
	}

	waitSel := `#units article.unit-card[data-id="70"] > .unit-card-details > .waits > .wait`
	waitLines := attrTexts(t, ctx, waitSel)
	wantWaitLines := []string{
		"Waiting because of a conflict with Unit 12 Same project target #12: Same project conflict, 20 minutes",
		"Waiting because of a conflict with Unit 13 Other project target example/web#13: Other project conflict, 20 minutes",
	}
	if !slices.Equal(waitLines, wantWaitLines) {
		t.Errorf("unit wait lines = %v, want %v", waitLines, wantWaitLines)
	}
	if got := queryText(t, ctx, waitSel+" .item-issue"); got != "#12" {
		t.Errorf("same-project conflict item issue = %q, want #12", got)
	}
	if got := evalValue[string](t, ctx, fmt.Sprintf(
		`document.querySelector(%s).getAttribute("title") || ""`, jsLiteral(waitSel+" .item-issue"),
	)); got != "example/app#12" {
		t.Errorf("same-project conflict item title = %q, want example/app#12", got)
	}

	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, `#needs article.waiting-item[data-id="1"] > .meta > .project`); got != "example/app" {
		t.Errorf("all-project waiting project = %q, want example/app", got)
	}
	if got := queryText(t, ctx, `#needs article.waiting-item[data-id="1"] .item-field .item-issue`); got != "example/app#19" {
		t.Errorf("all-project waiting item issue = %q, want full issue", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary > .project`); got != "example/app" {
		t.Errorf("all-project task project = %q, want example/app", got)
	}
	if got := queryText(t, ctx, `#tasks details[data-task-key="task:example/app:9"] > summary a.issue-link`); got != "example/app#9" {
		t.Errorf("all-project task issue = %q, want full issue", got)
	}
}
