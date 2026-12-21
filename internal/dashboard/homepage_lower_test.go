package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func openHomepageLowerPage(t *testing.T, timezone string) context.Context {
	t.Helper()
	ctx := openHomepageShellPageInTimezone(t, timezone)
	homepageEval[bool](t, ctx, `(async () => {
		window.__render = (await import("/render.js")).render;
		return true;
	})()`)
	return ctx
}

func homepageLowerItem(id int, kind, title, issue, status string) map[string]any {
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

func homepageLowerProjectUnit(project string, id int, status string) map[string]any {
	return map[string]any{
		"project": project,
		"item": homepageLowerItem(
			id,
			"unit",
			fmt.Sprintf("Unit %d title", id),
			fmt.Sprintf("%s#%d", project, id),
			status,
		),
	}
}

func homepageLowerWait(id int, project string, startedAt string) map[string]any {
	return map[string]any{
		"project":        project,
		"id":             id,
		"kind":           "answer",
		"waited_session": "architect",
		"waited_item":    nil,
		"reason":         "Which deployment window?",
		"started_at":     startedAt,
		"work_item":      nil,
	}
}

func homepageLowerData() map[string]any {
	return map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"projects":  []any{"example/app"},
		"waiting":   []any{},
		"active":    map[string]any{"tasks": []any{}, "units": []any{}},
		"anomalies": []any{},
		"stats":     []any{},
		"finished":  []any{},
		"decisions": []any{},
		"sessions":  []any{},
	}
}

func homepageLowerSession(
	name string,
	ownerUnits, assigneeUnits, waits []any,
	lastRecorded, registeredAt any,
	noTelemetry bool,
) map[string]any {
	return map[string]any{
		"name":                  name,
		"owner_units":           ownerUnits,
		"assignee_units":        assigneeUnits,
		"waits":                 waits,
		"last_recorded":         lastRecorded,
		"registered_at":         registeredAt,
		"last_received":         nil,
		"no_telemetry_received": noTelemetry,
	}
}

// TestHomepageSessionsFieldsCountsWaitsNoTelemetryCompactness checks compact
// session cards show owner/assignee and status counts, waits with count,
// local last-recorded/registered times, the no-telemetry badge, and no unit
// titles.
func TestHomepageSessionsFieldsCountsWaitsNoTelemetryCompactness(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	data := homepageLowerData()
	ownerUnit := homepageLowerProjectUnit("example/app", 21, "In progress")
	ownerUnit["item"].(map[string]any)["title"] = "Secret owner title should not appear"
	submitUnit := homepageLowerProjectUnit("example/app", 22, "Submitted")
	dispatchedUnit := homepageLowerProjectUnit("example/app", 23, "Dispatched")
	wait := homepageLowerWait(31, "example/app", "2026-12-17T09:45:00+08:00")
	data["sessions"] = []any{
		homepageLowerSession(
			"architect",
			[]any{ownerUnit, submitUnit},
			[]any{dispatchedUnit},
			[]any{},
			"2026-12-17T09:30:00+08:00",
			"2026-12-16T08:30:00+08:00",
			false,
		),
		homepageLowerSession(
			"engineer-1",
			[]any{},
			[]any{
				homepageLowerProjectUnit("example/app", 21, "In progress"),
				homepageLowerProjectUnit("example/app", 24, "In progress"),
				homepageLowerProjectUnit("example/app", 25, "Dispatched"),
			},
			[]any{wait},
			"2026-12-17T09:55:00+08:00",
			"2026-12-16T09:00:00+08:00",
			false,
		),
		homepageLowerSession(
			"engineer-off",
			[]any{},
			[]any{},
			[]any{},
			nil,
			"2026-12-16T09:00:00+08:00",
			true,
		),
	}
	renderValue(t, ctx, data, "example/app")

	if got := attrValues(t, ctx, "#sessions article.session-card", "name"); !slices.Equal(got, []string{"architect", "engineer-1", "engineer-off"}) {
		t.Errorf("session card order = %v", got)
	}
	if got := evalValue[string](t, ctx, `getComputedStyle(document.querySelector("#sessions .sessions-grid")).display`); got != "grid" {
		t.Errorf("sessions container display = %q, want grid", got)
	}
	architect := `#sessions article[data-name="architect"]`
	if got := queryText(t, ctx, architect+" .owner-count"); got != "owner of 2" {
		t.Errorf("owner count = %q, want owner of 2", got)
	}
	if got := queryText(t, ctx, architect+" .assignee-count"); got != "assignee of 1" {
		t.Errorf("assignee count = %q, want assignee of 1", got)
	}
	if got := attrTexts(t, ctx, architect+" .session-statuses .status-pill"); !slices.Equal(got, []string{
		"1 Submitted", "1 In progress", "1 Dispatched",
	}) {
		t.Errorf("architect status counts = %v", got)
	}
	if got := attrTexts(t, ctx, `#sessions article[data-name="engineer-1"] .session-statuses .status-pill`); !slices.Equal(got, []string{
		"2 In progress", "1 Dispatched",
	}) {
		t.Errorf("engineer-1 status counts = %v", got)
	}
	if got := countNodes(t, ctx, `#sessions article[data-name="engineer-off"] .session-statuses .status-pill`); got != 0 {
		t.Errorf("engineer-off status pills = %d, want 0", got)
	}

	engineer := `#sessions article[data-name="engineer-1"]`
	if got := queryText(t, ctx, engineer+" .wait-badge"); got != "waiting 1" {
		t.Errorf("wait count badge = %q, want waiting 1", got)
	}
	if got := queryText(t, ctx, engineer+" .session-waits h4"); got != "Waiting" {
		t.Errorf("session waits heading = %q, want Waiting", got)
	}
	if got := queryText(t, ctx, engineer+" .session-waits .wait"); got != "Waiting for an answer from architect: Which deployment window?, 15 minutes" {
		t.Errorf("session wait line = %q", got)
	}
	if got := queryText(t, ctx, `#sessions article[data-name="engineer-off"] .session-waits .waits-none`); got != "None" {
		t.Errorf("idle session waits = %q, want None", got)
	}
	if got := queryText(t, ctx, `#sessions article[data-name="engineer-off"] .no-telemetry`); got != "No telemetry received" {
		t.Errorf("no telemetry badge = %q", got)
	}
	if got := countNodes(t, ctx, `#sessions article[data-name="engineer-1"] .no-telemetry`); got != 0 {
		t.Errorf("engineer-1 no-telemetry badges = %d, want 0", got)
	}

	checkTime := func(selector, want string) {
		t.Helper()
		if got := queryText(t, ctx, selector); got != want {
			t.Errorf("%s = %q, want %q", selector, got, want)
		}
	}
	checkTime(architect+" .last-recorded", "2026-12-17 01:30:00 UTC+00:00")
	checkTime(architect+" .registered", "2026-12-16 00:30:00 UTC+00:00")
	checkTime(`#sessions article[data-name="engineer-off"] .last-recorded`, "Never")
	checkTime(`#sessions article[data-name="engineer-off"] .registered`, "2026-12-16 01:00:00 UTC+00:00")
	if got := attrTexts(t, ctx, architect+" dt"); !slices.Equal(got, []string{"Last recorded", "Name registered"}) {
		t.Errorf("session time labels = %v", got)
	}

	sessionsText := queryText(t, ctx, "#sessions")
	assertNotContains(t, sessionsText, "Secret owner title", "sessions compact cards")
	for _, unwanted := range []string{"Unit 21 title", "Unit 22 title", "Unit 23 title", "Unit 24 title", "Unit 25 title"} {
		assertNotContains(t, sessionsText, unwanted, "sessions compact cards omit unit titles")
	}
	if got := countNodes(t, ctx, "#sessions details, #sessions .unit-ref, #sessions .units"); got != 0 {
		t.Errorf("sessions unit listing nodes = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageSessionsProjectFilteringAndLocalTime checks unit counts follow
// the selected project and timestamps use formatLocalTime under a non-UTC zone.
func TestHomepageSessionsProjectFilteringAndLocalTime(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "Pacific/Kiritimati")
	data := homepageLowerData()
	data["sessions"] = []any{
		homepageLowerSession(
			"engineer-mixed",
			[]any{
				homepageLowerProjectUnit("example/app", 1, "In progress"),
				homepageLowerProjectUnit("example/web", 2, "Submitted"),
			},
			[]any{
				homepageLowerProjectUnit("example/app", 3, "Submitted"),
				homepageLowerProjectUnit("example/web", 4, "Dispatched"),
			},
			[]any{},
			"2026-12-17T09:30:00+08:00",
			"2026-12-16T08:30:00+08:00",
			false,
		),
	}
	renderValue(t, ctx, data, "EXAMPLE/APP")
	card := `#sessions article[data-name="engineer-mixed"]`
	if got := queryText(t, ctx, card+" .owner-count"); got != "owner of 1" {
		t.Errorf("filtered owner count = %q, want owner of 1", got)
	}
	if got := queryText(t, ctx, card+" .assignee-count"); got != "assignee of 1" {
		t.Errorf("filtered assignee count = %q, want assignee of 1", got)
	}
	if got := attrTexts(t, ctx, card+" .session-statuses .status-pill"); !slices.Equal(got, []string{"1 Submitted", "1 In progress"}) {
		t.Errorf("filtered status counts = %v", got)
	}
	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, card+" .owner-count"); got != "owner of 2" {
		t.Errorf("all-project owner count = %q, want owner of 2", got)
	}
	if got := attrTexts(t, ctx, card+" .session-statuses .status-pill"); !slices.Equal(got, []string{
		"2 Submitted", "1 In progress", "1 Dispatched",
	}) {
		t.Errorf("all-project status counts = %v", got)
	}
	if got := queryText(t, ctx, card+" .last-recorded"); got != "2026-12-17 15:30:00 UTC+14:00" {
		t.Errorf("local last recorded = %q", got)
	}
	if got := queryText(t, ctx, card+" .registered"); got != "2026-12-16 14:30:00 UTC+14:00" {
		t.Errorf("local registered = %q", got)
	}
	text := queryText(t, ctx, "#sessions")
	assertNotContains(t, text, "2026-12-17 09:30:00", "sessions local time")
	assertNotContains(t, text, "2026-12-16 08:30:00", "sessions local time")
	assertNoNullish(t, ctx)
}

// TestHomepageSessionsNullAndEscaping checks empty, malformed and untrusted
// session data renders safe fallbacks and literal text.
func TestHomepageSessionsNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	empty := homepageLowerData()
	renderValue(t, ctx, empty, "")
	if got := queryText(t, ctx, "#sessions .empty"); got != "None" {
		t.Errorf("empty sessions = %q, want None", got)
	}

	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	evilSession := homepageLowerSession(
		evilScript,
		[]any{homepageLowerProjectUnit("example/app", 9, "In progress")},
		[]any{},
		[]any{map[string]any{
			"project": "example/app", "id": 5, "kind": "answer",
			"waited_session": "architect", "waited_item": nil,
			"reason":     evilImg,
			"started_at": "2026-12-17T09:45:00+08:00",
			"work_item": map[string]any{
				"id": 40, "kind": "work-item", "title": quoted,
				"issue": nil, "status": "In progress",
			},
		}},
		"bad-time",
		evilImg,
		true,
	)
	data := homepageLowerData()
	data["sessions"] = []any{
		nil,
		map[string]any{
			"name": nil, "owner_units": "bad", "assignee_units": nil,
			"waits": nil, "last_recorded": nil, "registered_at": nil,
		},
		evilSession,
	}
	renderValue(t, ctx, data, "")
	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Sessions data was executed")
	}
	if n := countNodes(t, ctx, "#sessions script, #sessions img, #sessions b"); n != 0 {
		t.Errorf("HTML in Sessions data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#sessions")
	for _, want := range []string{evilScript, evilImg, quoted, "Unnamed session", "Never", "Time unknown", "No telemetry received"} {
		assertContains(t, text, want, "Sessions escaped text")
	}
	assertNoNullish(t, ctx)
}

func homepageLowerDecision(
	project string,
	id int,
	source any,
	options []any,
	choice, reason, undo string,
	by any,
	at string,
	correctedAt any,
	item any,
) map[string]any {
	return map[string]any{
		"project": project, "id": id, "source": source,
		"question": fmt.Sprintf("Question %d?", id), "options": options,
		"choice": choice, "reason": reason, "undo": undo, "by": by,
		"at": at, "corrected_at": correctedAt, "item": item,
	}
}

// TestHomepageDecisionsSummaryExpandedFieldsSourceCorrection checks decision
// rows are expandable details with stable keys, summary metadata and choice
// pill, and expanded fields with conditional user-decision omission.
func TestHomepageDecisionsSummaryExpandedFieldsSourceCorrection(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	const at = "2026-12-17T08:00:00+08:00"
	decisions := []any{
		homepageLowerDecision("example/app", 1, "user", []any{}, "Yes", "", "", "architect-a", at, nil, nil),
		homepageLowerDecision("example/app", 2, "user", []any{"Deploy", "Wait"}, "Deploy", "", "", "architect-a", at, nil, nil),
		homepageLowerDecision("example/app", 3, "user", []any{}, "Keep", "Only a reason", "", "architect-a", at, nil, nil),
		homepageLowerDecision("example/app", 4, "user", []any{}, "Keep", "", "Revert it", "architect-a", at, nil, nil),
		homepageLowerDecision("example/app", 5, "user", []any{}, "Ship", "", "", "architect-a", at, "2026-12-17T09:30:00+08:00", nil),
		homepageLowerDecision(
			"example/app", 6, "session", []any{}, "", "", "", "architect", at, nil,
			homepageLowerItem(17, "unit", "Statistics trend chart", "example/app#17", "In progress"),
		),
		homepageLowerDecision("example/app", 7, "session", []any{"A"}, "A", "Because", "Reverse it", "service", at, "2026-12-16T21:05:00-05:00", nil),
		homepageLowerDecision("example/app", 8, nil, []any{}, "", "", "", nil, at, nil, nil),
	}
	data := homepageLowerData()
	data["decisions"] = decisions
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (8)" {
		t.Errorf("Decisions heading = %q, want Decisions (8)", got)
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

	keys := attrValues(t, ctx, "#decisions details[data-key]", "key")
	wantKeys := make([]string, len(decisions))
	for i := range decisions {
		wantKeys[i] = fmt.Sprintf("decision:example/app:%d", i+1)
	}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("decision keys = %v, want %v", keys, wantKeys)
	}
	if got := attrValues(t, ctx, "#decisions details[data-id]", "id"); !slices.Equal(got, []string{"1", "2", "3", "4", "5", "6", "7", "8"}) {
		t.Errorf("decision ids = %v", got)
	}
	if got := countNodes(t, ctx, "#decisions details[open]"); got != 0 {
		t.Errorf("decision rows open by default = %d, want 0", got)
	}
	focusKeys := evalValue[[]string](t, ctx,
		`Array.from(document.querySelectorAll("#decisions details[data-key] > summary")).map((el) => el.dataset.focusKey || "")`)
	if !slices.Equal(focusKeys, wantKeys) {
		t.Errorf("decision summary focus keys = %v, want %v", focusKeys, wantKeys)
	}

	summary2 := "#decisions details[data-key=\"decision:example/app:2\"] > summary"
	for _, want := range []string{
		"example/app", "Question 2?", "Deploy", "source user",
		"decided by User", "recorded by architect-a", "2026-12-17 00:00:00 UTC+00:00",
	} {
		assertContains(t, queryText(t, ctx, summary2), want, "decision 2 summary")
	}
	if got := queryText(t, ctx, summary2+" .decision-choice"); got != "Deploy" {
		t.Errorf("decision 2 choice pill = %q", got)
	}
	if got := queryText(t, ctx, summary2+" .decision-source"); got != "user" {
		t.Errorf("decision 2 source = %q", got)
	}
	if got := queryText(t, ctx, summary2+" .decision-who"); got != "User" {
		t.Errorf("decision 2 decided-by = %q", got)
	}
	if got := countNodes(t, ctx, summary2+" .corrected-indicator"); got != 0 {
		t.Errorf("decision 2 corrected indicator = %d, want 0", got)
	}
	summary5 := `#decisions details[data-key="decision:example/app:5"] > summary`
	if got := queryText(t, ctx, summary5+" .corrected-at"); got != "2026-12-17 01:30:00 UTC+00:00" {
		t.Errorf("decision 5 corrected time = %q", got)
	}
	assertContains(t, queryText(t, ctx, summary5+" .corrected-indicator"), "corrected", "decision 5 corrected indicator")
	summary7 := `#decisions details[data-key="decision:example/app:7"] > summary`
	if got := queryText(t, ctx, summary7+" .corrected-at"); got != "2026-12-17 02:05:00 UTC+00:00" {
		t.Errorf("decision 7 corrected time = %q", got)
	}
	if got := queryText(t, ctx, "#decisions details[data-key=\"decision:example/app:8\"] .decision-source"); got != "unknown" {
		t.Errorf("decision 8 missing source = %q, want unknown", got)
	}

	checkLabels := func(id int, want []string) {
		t.Helper()
		got := attrTexts(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] dt`, id))
		if !slices.Equal(got, want) {
			t.Errorf("decision %d labels = %v, want %v", id, got, want)
		}
	}
	checkText := func(id int, selector, want string) {
		t.Helper()
		got := queryText(t, ctx, fmt.Sprintf(`#decisions details[data-id="%d"] %s`, id, selector))
		if got != want {
			t.Errorf("decision %d %s = %q, want %q", id, selector, got, want)
		}
	}
	checkLabels(1, []string{"Question", "Choice", "Decided by", "Recorded by", "Item"})
	article1 := queryText(t, ctx, `#decisions details[data-id="1"]`)
	for _, unwanted := range []string{"Options", "Reason", "How to undo", "No options", "None"} {
		assertNotContains(t, article1, unwanted, "decision 1 omits empty user fields")
	}
	checkText(1, ".decided-by", "User")
	checkText(1, ".by", "architect-a")
	checkText(1, ".question", "Question 1?")
	checkText(1, ".item-field", "No item")
	if got := countNodes(t, ctx, `#decisions details[data-id="1"] .corrected-indicator`); got != 0 {
		t.Errorf("decision 1 corrected indicator = %d, want 0", got)
	}

	checkLabels(2, []string{"Question", "Options", "Choice", "Decided by", "Recorded by", "Item"})
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] .options li`); !slices.Equal(got, []string{"Deploy", "Wait"}) {
		t.Errorf("decision 2 options = %v", got)
	}
	article2 := queryText(t, ctx, `#decisions details[data-id="2"]`)
	assertNotContains(t, article2, "Reason", "decision 2 omits empty reason")
	assertNotContains(t, article2, "How to undo", "decision 2 omits empty undo")

	checkLabels(3, []string{"Question", "Choice", "Reason", "Decided by", "Recorded by", "Item"})
	checkText(3, ".reason", "Only a reason")
	assertNotContains(t, queryText(t, ctx, `#decisions details[data-id="3"]`), "How to undo", "decision 3 omits empty undo")

	checkLabels(4, []string{"Question", "Choice", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(4, ".undo", "Revert it")
	assertNotContains(t, queryText(t, ctx, `#decisions details[data-id="4"]`), "Options", "decision 4 omits empty options")

	checkLabels(5, []string{"Question", "Choice", "Decided by", "Recorded by", "Item"})
	checkText(6, ".options-wrap", "No options")
	checkText(6, ".choice", "None")
	checkText(6, ".reason", "None")
	checkText(6, ".undo", "None")
	checkText(6, ".decided-by", "Agent")
	checkLabels(6, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	itemText := queryText(t, ctx, `#decisions details[data-id="6"] .item-field`)
	for _, want := range []string{"Unit 17", "Statistics trend chart", "example/app#17"} {
		assertContains(t, itemText, want, "decision 6 item")
	}

	checkLabels(7, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	checkText(7, ".by", "service")
	checkText(8, ".decided-by", "Agent")
	checkText(8, ".by", "No session")
	checkLabels(8, []string{"Question", "Options", "Choice", "Reason", "How to undo", "Decided by", "Recorded by", "Item"})
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsOpenPersistenceAndFiltering checks project filtering and
// that open state and focus survive refresh under the stable decision key.
func TestHomepageDecisionsOpenPersistenceAndFiltering(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	const at = "2026-12-17T08:00:00+08:00"
	decisionA := homepageLowerDecision("example/app", 1, "user", []any{}, "Yes", "", "", "architect-a", at, nil, nil)
	decisionB := homepageLowerDecision("example/app", 2, "user", []any{}, "No", "", "", "architect-a", at, nil, nil)
	decisionC := homepageLowerDecision("example/web", 3, "session", []any{"A"}, "A", "Because", "", "architect", at, nil, nil)
	data := homepageLowerData()
	data["projects"] = []any{"example/app", "example/web"}
	data["decisions"] = []any{decisionA, decisionB, decisionC}

	keysFor := func(project string, wantCount string) []string {
		t.Helper()
		renderValue(t, ctx, data, project)
		if got := queryText(t, ctx, "#decisions [data-section-count]"); got != wantCount {
			t.Errorf("project %q Decisions count = %q, want %q", project, got, wantCount)
		}
		return attrValues(t, ctx, "#decisions details[data-key]", "key")
	}
	if got := keysFor("example/app", "(2)"); !slices.Equal(got, []string{"decision:example/app:1", "decision:example/app:2"}) {
		t.Errorf("example/app decisions = %v", got)
	}
	if got := keysFor("EXAMPLE/WEB", "(1)"); !slices.Equal(got, []string{"decision:example/web:3"}) {
		t.Errorf("example/web decisions = %v", got)
	}
	if got := keysFor("", "(3)"); !slices.Equal(got, []string{"decision:example/app:1", "decision:example/app:2", "decision:example/web:3"}) {
		t.Errorf("all decisions = %v", got)
	}

	const key = "decision:example/app:1"
	renderValue(t, ctx, data, "example/app")
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
	})()`); !got {
		t.Error("Decisions should start collapsed before opening a row")
	}
	expandSection(t, ctx, "decisions")
	before := evalValue[struct {
		Key         string `json:"key"`
		FocusKey    string `json:"focusKey"`
		Open        bool   `json:"open"`
		ActiveFocus string `json:"activeFocus"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#decisions details[data-key="decision:example/app:1"]');
		window.__decisionDetails = details;
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (details) details.open = true;
		if (summary) summary.focus();
		return {
			key: details ? (details.dataset.key || "") : "",
			focusKey: summary ? (summary.dataset.focusKey || "") : "",
			open: Boolean(details && details.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
		};
	})()`)
	if before.Key != key || before.FocusKey != key || !before.Open || before.ActiveFocus != key {
		t.Fatalf("decision initial open/focus = %+v", before)
	}
	decisionA["question"] = "Changed decision question?"
	renderValue(t, ctx, data, "example/app")
	after := evalValue[struct {
		Open        bool   `json:"open"`
		Replaced    bool   `json:"replaced"`
		ActiveFocus string `json:"activeFocus"`
		Question    string `json:"question"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#decisions details[data-key="decision:example/app:1"]');
		const question = details ? details.querySelector(".decision-question") : null;
		return {
			open: Boolean(details && details.open),
			replaced: details !== window.__decisionDetails,
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			question: question ? (question.textContent || "") : "",
		};
	})()`)
	if after.Question != "Changed decision question?" {
		t.Errorf("decision question after refresh = %q", after.Question)
	}
	if !after.Replaced {
		t.Error("decision details was not rebuilt after content changed")
	}
	if !after.Open {
		t.Error("decision details closed after refresh")
	}
	if after.ActiveFocus != key {
		t.Errorf("decision focus after refresh = %q, want %q", after.ActiveFocus, key)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "true" && body && !body.hidden);
	})()`); !got {
		t.Error("expanded Decisions section should stay expanded after refresh")
	}
}

// TestHomepageDecisionsLocalTimeTimezone checks decision recorded and corrected
// timestamps use the browser local format under an overridden timezone.
func TestHomepageDecisionsLocalTimeTimezone(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "America/Phoenix")
	data := homepageLowerData()
	data["decisions"] = []any{
		homepageLowerDecision(
			"example/app", 11, "user", []any{}, "Yes", "", "", "architect-a",
			"2026-12-17T08:00:00+08:00", "2026-12-17T09:30:00+08:00", nil,
		),
	}
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1)" {
		t.Errorf("Decisions heading = %q, want Decisions (1)", got)
	}
	expandSection(t, ctx, "decisions")
	row := `#decisions details[data-key="decision:example/app:11"]`
	if got := queryText(t, ctx, row+" .at"); got != "2026-12-16 17:00:00 UTC-07:00" {
		t.Errorf("decision local recorded time = %q", got)
	}
	if got := queryText(t, ctx, row+" .corrected-at"); got != "2026-12-16 18:30:00 UTC-07:00" {
		t.Errorf("decision local corrected time = %q", got)
	}
	text := queryText(t, ctx, "#decisions")
	assertNotContains(t, text, "2026-12-17 08:00:00", "decision local time")
	assertNotContains(t, text, "2026-12-17 09:30:00", "decision local time")
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsNullAndEscaping checks empty and malformed decisions and
// that untrusted decision text stays literal.
func TestHomepageDecisionsNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	empty := homepageLowerData()
	renderValue(t, ctx, empty, "")
	if got := queryText(t, ctx, "#decisions .empty"); got != "None" {
		t.Errorf("empty decisions = %q, want None", got)
	}
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (0)" {
		t.Errorf("empty Decisions heading = %q, want Decisions (0)", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		return Boolean(toggle && toggle.getAttribute("aria-expanded") === "false" && body && body.hidden);
	})()`); !got {
		t.Error("Decisions should start collapsed when empty")
	}
	expandSection(t, ctx, "decisions")
	if got := evalValue[int](t, ctx, `document.querySelector("#decisions .empty").getClientRects().length`); got == 0 {
		t.Error("expanded empty Decisions should show None")
	}

	renderValue(t, ctx, map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"decisions": []any{nil, map[string]any{}},
	}, "")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1)" {
		t.Errorf("malformed Decisions heading = %q, want Decisions (1)", got)
	}
	if got := queryText(t, ctx, `#decisions details[data-key="decision::?"] .question`); got != "Not specified" {
		t.Errorf("malformed decision question = %q", got)
	}
	assertContains(t, queryText(t, ctx, "#decisions"), "Time unknown", "malformed decision")
	assertNoNullish(t, ctx)

	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	evil := map[string]any{
		"project": "example/app", "id": 12, "source": "session",
		"question": evilScript,
		"options":  []any{evilImg, quoted},
		"choice":   evilImg, "reason": quoted, "undo": evilScript,
		"by": evilImg, "at": "2026-12-17T08:00:00+08:00", "corrected_at": nil,
		"item": map[string]any{
			"id": 1, "kind": "unit", "title": quoted, "issue": evilImg, "status": "In progress",
		},
	}
	renderValue(t, ctx, map[string]any{
		"now":       "2026-12-17T10:00:00+08:00",
		"decisions": []any{evil},
	}, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1)" {
		t.Errorf("escaped Decisions heading = %q, want Decisions (1)", got)
	}
	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Decisions data was executed")
	}
	if n := countNodes(t, ctx, "#decisions script, #decisions img, #decisions b"); n != 0 {
		t.Errorf("HTML in Decisions data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#decisions")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, text, want, "Decisions escaped text")
	}
	if n := countNodes(t, ctx, "#decisions a[href]"); n != 0 {
		t.Errorf("Decisions rendered %d anchors for malformed issue", n)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsSectionCollapsedCountToggleAndZero checks the Decisions
// section starts collapsed, shows its filtered count, toggles independently
// and shows None after expanding an empty response.
func TestHomepageDecisionsSectionCollapsedCountToggleAndZero(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	const at = "2026-12-17T08:00:00+08:00"
	data := homepageLowerData()
	data["projects"] = []any{"example/app", "example/web"}
	data["decisions"] = []any{
		homepageLowerDecision("example/app", 1, "user", []any{}, "Yes", "", "", "architect-a", at, nil, nil),
		homepageLowerDecision("example/web", 2, "session", []any{}, "No", "", "", "architect", at, nil, nil),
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

	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1)" {
		t.Errorf("filtered Decisions heading = %q, want Decisions (1)", got)
	}
	if got := state("decisions"); got != "false:true:none" {
		t.Errorf("initial Decisions state = %q, want false:true:none", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#decisions .section-toggle-label").click(); return true; })()`)
	if got := state("decisions"); got != "true:false:block" {
		t.Errorf("expanded Decisions state = %q, want true:false:block", got)
	}
	if got := evalValue[int](t, ctx, `document.querySelector("#decisions details.decision-row > summary").getClientRects().length`); got == 0 {
		t.Error("expanded Decision row should be visible")
	}
	if got := state("needs"); got != "false:true:none" {
		t.Errorf("Needs you changed when Decisions expanded: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#decisions .section-toggle").click(); return true; })()`)
	if got := state("decisions"); got != "false:true:none" {
		t.Errorf("collapsed Decisions state = %q, want false:true:none", got)
	}

	renderValue(t, ctx, data, "example/web")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1)" {
		t.Errorf("web Decisions heading = %q, want Decisions (1)", got)
	}
	if got := attrValues(t, ctx, "#decisions details[data-id]", "id"); !slices.Equal(got, []string{"2"}) {
		t.Errorf("web decision ids = %v, want [2]", got)
	}

	empty := homepageLowerData()
	renderValue(t, ctx, empty, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (0)" {
		t.Errorf("empty Decisions heading = %q, want Decisions (0)", got)
	}
	if got := state("decisions"); got != "false:true:none" {
		t.Errorf("zero Decisions should stay collapsed: %q", got)
	}
	evalValue[bool](t, ctx, `(() => { document.querySelector("#decisions .section-toggle").click(); return true; })()`)
	if got := evalValue[bool](t, ctx, `(() => {
		const empty = document.querySelector("#decisions [data-empty]");
		return Boolean(empty && empty.getClientRects().length > 0 && empty.textContent === "None");
	})()`); !got {
		t.Error("expanded zero Decisions should show None")
	}
}

// TestHomepageStatsTilesValues checks every statistics tile value, labels,
// token categories and reported-content fields against the sample.
func TestHomepageStatsTilesValues(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderSample(t, ctx, "walkthrough", "example/app")

	article := `#stats article.stats[data-project="example/app"]`
	if got := queryText(t, ctx, article+" .stats-project"); got != "example/app" {
		t.Errorf("stats project heading = %q", got)
	}
	phaseLabels := attrTexts(t, ctx, article+" .phases .phase .phase-label")
	wantPhaseLabels := []string{
		"Unit (In progress → Submitted)",
		"Unit (Submitted → Approved)",
		"Unit (Submitted → Returned)",
		"Work item (In progress → Completed)",
		"Task (In progress → Completed)",
	}
	if !slices.Equal(phaseLabels, wantPhaseLabels) {
		t.Errorf("phase labels = %v, want %v", phaseLabels, wantPhaseLabels)
	}
	phaseValues := attrTexts(t, ctx, article+" .phases .phase .phase-value")
	wantPhaseValues := []string{
		"median 1 hour, 12 times",
		"median 30 minutes, 8 times",
		"median 20 minutes, 4 times",
		"median 15 minutes, 6 times",
		"median 2 hours, 5 times",
	}
	if !slices.Equal(phaseValues, wantPhaseValues) {
		t.Errorf("phase values = %v, want %v", phaseValues, wantPhaseValues)
	}
	if got := countNodes(t, ctx, article+" .phases .phase.tile"); got != 5 {
		t.Errorf("phase tiles = %d, want 5", got)
	}

	groupValue := func(heading, selector string) string {
		t.Helper()
		return evalValue[string](t, ctx, fmt.Sprintf(`(() => {
			const groups = Array.from(document.querySelectorAll(%s));
			const group = groups.find((el) => el.querySelector("h4")?.textContent === %s);
			const node = group ? group.querySelector(%s) : null;
			return node ? node.textContent : "";
		})()`, jsLiteral(article+" .stat-group"), jsLiteral(heading), jsLiteral(selector)))
	}
	if got := groupValue("Returns", ".stat-value"); got != "3 times" {
		t.Errorf("returns tile value = %q, want 3 times", got)
	}
	if got := groupValue("CI duration", ".stat-value"); got != "median 10 minutes, 20 times" {
		t.Errorf("CI tile value = %q", got)
	}
	if got := groupValue("Token usage", ".stat-value"); got != "120000" {
		t.Errorf("token total tile = %q, want 120000", got)
	}
	if got := attrTexts(t, ctx, article+" .token-values dt"); !slices.Equal(got, []string{
		"Input", "Output", "Cache read", "Cache creation",
	}) {
		t.Errorf("token labels = %v", got)
	}
	tokenFields := []string{"input", "output", "cache_read", "cache_creation"}
	wantTokens := []string{"60000", "20000", "30000", "10000"}
	for i, field := range tokenFields {
		if got := queryText(t, ctx, fmt.Sprintf(`%s .token-values dd[data-field=%s]`, article, jsLiteral(field))); got != wantTokens[i] {
			t.Errorf("token %s = %q, want %q", field, got, wantTokens[i])
		}
	}
	if got := countNodes(t, ctx, article+" .token-values .field.tile"); got != 4 {
		t.Errorf("token category tiles = %d, want 4", got)
	}

	reported := article + " .reported-content"
	if got := queryText(t, ctx, reported+" h4"); got != "Reported content" {
		t.Errorf("reported content heading = %q", got)
	}
	if got := attrTexts(t, ctx, reported+" dt"); !slices.Equal(got, []string{"Required", "Missing", "Mismatched", "Corrected"}) {
		t.Errorf("reported content labels = %v", got)
	}
	reportedFields := []string{"required", "missing", "mismatched", "corrected"}
	wantReported := []string{"40", "3", "1", "5"}
	for i, field := range reportedFields {
		if got := queryText(t, ctx, fmt.Sprintf(`%s dd[data-field=%s]`, reported, jsLiteral(field))); got != wantReported[i] {
			t.Errorf("reported content %s = %q, want %q", field, got, wantReported[i])
		}
	}
	if got := countNodes(t, ctx, reported+" .field.tile"); got != 4 {
		t.Errorf("reported content tiles = %d, want 4", got)
	}
	if got := countNodes(t, ctx, reported+" .chart, "+reported+" svg"); got != 0 {
		t.Errorf("reported content charts/SVGs = %d, want 0", got)
	}
	if got := countNodes(t, ctx, article+" .tile"); got != 16 {
		t.Errorf("statistics tiles = %d, want 16", got)
	}
	allChartsInTrends := evalValue[bool](t, ctx, `Array.from(document.querySelectorAll("#stats .chart")).every((chart) =>
		Boolean(chart.closest('details[data-key^="stats-trends:"]')))`)
	if !allChartsInTrends {
		t.Error("statistics charts must live inside the Trends by day details")
	}
	assertNoNullish(t, ctx)
}

// TestHomepageStatsMissingCIProjectFilteringAndEmpty checks missing CI renders
// None safely, project filtering limits statistics entries, and empty/zero
// values render.
func TestHomepageStatsMissingCIProjectFilteringAndEmpty(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	entry := func(project string, required, missing, mismatched, corrected, tokens int) map[string]any {
		return map[string]any{
			"project":  project,
			"phases":   []any{},
			"returned": map[string]any{"count": 0, "trend": []any{}},
			"ci":       map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens": map[string]any{
				"sum": tokens, "input": 10, "output": 20, "cache_read": 30, "cache_creation": 40,
				"trend": []any{},
			},
			"reported_content": map[string]any{
				"required": required, "missing": missing, "mismatched": mismatched, "corrected": corrected,
			},
		}
	}
	data := homepageLowerData()
	data["projects"] = []any{"z/proj", "a/proj"}
	data["stats"] = []any{entry("z/proj", 0, 0, 0, 0, 0), entry("a/proj", 7, 2, 0, 1, 100)}
	renderValue(t, ctx, data, "")
	if got := attrValues(t, ctx, "#stats article.stats", "project"); !slices.Equal(got, []string{"z/proj", "a/proj"}) {
		t.Errorf("stats projects = %v", got)
	}
	zero := `#stats article.stats[data-project="z/proj"]`
	if got := queryText(t, ctx, zero+" .stats-phases .stat-none"); got != "None" {
		t.Errorf("empty phases = %q, want None", got)
	}
	if got := queryText(t, ctx, zero+" .stats-ci .stat-value"); got != "None" {
		t.Errorf("missing CI value = %q, want None", got)
	}
	if got := queryText(t, ctx, zero+" .stats-tokens .stat-value"); got != "0" {
		t.Errorf("zero token total = %q, want 0", got)
	}
	if got := queryText(t, ctx, zero+" .stats-returned .stat-value"); got != "0 times" {
		t.Errorf("zero returns = %q, want 0 times", got)
	}
	ciAria := evalValue[string](t, ctx, `(() => {
		const svgs = Array.from(document.querySelectorAll('#stats article[data-project="z/proj"] svg'));
		const svg = svgs.find((node) => (node.getAttribute("aria-label") || "").includes("CI duration"));
		return svg ? (svg.getAttribute("aria-label") || "") : "";
	})()`)
	if !strings.Contains(ciAria, "CI duration") || !strings.Contains(ciAria, "No data") {
		t.Errorf("missing CI chart aria = %q, want CI duration No data", ciAria)
	}

	renderValue(t, ctx, data, "A/PROJ")
	if got := attrValues(t, ctx, "#stats article.stats", "project"); !slices.Equal(got, []string{"a/proj"}) {
		t.Errorf("filtered stats projects = %v, want [a/proj]", got)
	}
	a := `#stats article.stats[data-project="a/proj"]`
	if got := queryText(t, ctx, a+" .stats-tokens .stat-value"); got != "100" {
		t.Errorf("filtered token total = %q", got)
	}
	if got := queryText(t, ctx, a+" .stats-returned .stat-value"); got != "0 times" {
		t.Errorf("filtered returns = %q", got)
	}

	data["stats"] = []any{}
	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, "#stats .empty"); got != "None" {
		t.Errorf("empty stats = %q, want None", got)
	}
	if got := countNodes(t, ctx, "#stats details[data-key^=\"stats-trends:\"]"); got != 0 {
		t.Errorf("empty stats trend details = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageStatsNullAndEscaping checks malformed statistics entries render
// safe fallbacks and untrusted text stays literal.
func TestHomepageStatsNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00",
		"stats": []any{
			nil,
			map[string]any{
				"project": nil, "phases": "bad", "returned": nil,
				"ci": nil, "tokens": nil, "reported_content": nil,
			},
		},
	}, "")
	article := `#stats article.stats`
	if got := queryText(t, ctx, article+" .stats-project"); got != "No project" {
		t.Errorf("malformed stats project = %q, want No project", got)
	}
	for _, selector := range []string{
		".stats-phases .stat-none",
		".stats-returned .stat-value",
		".stats-ci .stat-value",
		".stats-tokens .stat-value",
	} {
		if got := queryText(t, ctx, article+" "+selector); got != "None" {
			t.Errorf("malformed stats %s = %q, want None", selector, got)
		}
	}
	fields := []string{"input", "output", "cache_read", "cache_creation", "required", "missing", "mismatched", "corrected"}
	for _, field := range fields {
		if got := queryText(t, ctx, fmt.Sprintf(`%s dd[data-field=%s]`, article, jsLiteral(field))); got != "0" {
			t.Errorf("malformed stats field %s = %q, want 0", field, got)
		}
	}
	if got := countNodes(t, ctx, `#stats details[data-key="stats-trends:"]`); got != 1 {
		t.Errorf("malformed stats trends details = %d, want 1", got)
	}
	if got := countNodes(t, ctx, `#stats details[data-key="stats-trends:"] .chart svg`); got != 3 {
		t.Errorf("malformed stats trend charts = %d, want 3", got)
	}
	assertNoNullish(t, ctx)

	const (
		evilScript = `<script>window.__xss = "script"</script>`
		evilImg    = `<img src=x onerror="window.__xss = 'img'">`
		quoted     = `quotes "double" and 'single' <b>bold</b>`
	)
	evilStats := map[string]any{
		"project": evilScript,
		"phases": []any{map[string]any{
			"kind": evilImg, "from": "started", "from_label": quoted,
			"median_seconds": 60, "count": 1,
			"trend": []any{map[string]any{"date": "2026-12-16", "median_seconds": 60, "count": 1}},
		}},
		"returned":         map[string]any{"count": 0, "trend": []any{}},
		"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
		"tokens":           map[string]any{"sum": 1, "input": 1, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": []any{}},
		"reported_content": map[string]any{"required": 1, "missing": 0, "mismatched": 0, "corrected": 0},
	}
	renderValue(t, ctx, map[string]any{
		"now":   "2026-12-17T10:00:00+08:00",
		"stats": []any{evilStats},
	}, "")
	if executed := evalValue[bool](t, ctx, `typeof window.__xss !== "undefined"`); executed {
		t.Error("script in Statistics data was executed")
	}
	if n := countNodes(t, ctx, "#stats script, #stats img, #stats b"); n != 0 {
		t.Errorf("HTML in Statistics data was inserted as %d elements", n)
	}
	text := queryText(t, ctx, "#stats")
	for _, want := range []string{evilScript, evilImg, quoted} {
		assertContains(t, text, want, "Statistics escaped text")
	}
	assertNoNullish(t, ctx)
}

// TestHomepageTrendsCollapsedChartsAndDetails checks the collapsed Trends by
// day details contains every existing chart, token trend and chart point details.
func TestHomepageTrendsCollapsedChartsAndDetails(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderSample(t, ctx, "walkthrough", "example/app")

	outer := `#stats details[data-key="stats-trends:example/app"]`
	if got := countNodes(t, ctx, outer); got != 1 {
		t.Fatalf("trends details count = %d, want 1", got)
	}
	state := evalValue[struct {
		Open     bool   `json:"open"`
		FocusKey string `json:"focusKey"`
		Summary  string `json:"summary"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="stats-trends:example/app"]');
		const summary = details ? details.querySelector(":scope > summary") : null;
		return {
			open: Boolean(details && details.open),
			focusKey: summary ? (summary.dataset.focusKey || "") : "",
			summary: summary ? (summary.textContent || "") : "",
		};
	})()`)
	if state.Open {
		t.Error("Trends by day details should be collapsed by default")
	}
	if state.Summary != "Trends by day" {
		t.Errorf("trends summary = %q, want Trends by day", state.Summary)
	}
	if state.FocusKey != "stats-trends:example/app" {
		t.Errorf("trends summary focus key = %q", state.FocusKey)
	}

	rowState := evalValue[struct {
		Open bool `json:"open"`
		W    int  `json:"w"`
		H    int  `json:"h"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="stats-trends:example/app"]');
		details.open = true;
		const svg = details.querySelector(".chart svg");
		const rect = svg ? svg.getBoundingClientRect() : { width: 0, height: 0 };
		return { open: details.open, w: Math.round(rect.width), h: Math.round(rect.height) };
	})()`)
	if !rowState.Open || rowState.W <= 0 || rowState.H <= 0 {
		t.Errorf("chart inside opened Trends by day is not usable: %+v", rowState)
	}

	type chartInfo struct {
		Aria   string   `json:"aria"`
		Max    string   `json:"max"`
		Dates  []string `json:"dates"`
		Values []string `json:"values"`
		Titles []string `json:"titles"`
		Detail bool     `json:"detail"`
	}
	charts := evalValue[[]chartInfo](t, ctx, `Array.from(document.querySelectorAll('#stats details[data-key="stats-trends:example/app"] .chart')).map((chart) => {
		const svg = chart.querySelector("svg");
		const max = svg ? svg.querySelector(".trend-max-label") : null;
		return {
			aria: svg ? (svg.getAttribute("aria-label") || "") : "",
			max: max ? (max.textContent || "") : "",
			dates: svg ? Array.from(svg.querySelectorAll("circle")).map((c) => c.getAttribute("data-date") || "") : [],
			values: svg ? Array.from(svg.querySelectorAll("circle")).map((c) => c.getAttribute("data-value") || "") : [],
			titles: svg ? Array.from(svg.querySelectorAll("circle title")).map((t) => t.textContent || "") : [],
			detail: Boolean(chart.querySelector("details.trend-details")),
		};
	})`)
	if len(charts) != 8 {
		t.Fatalf("trend charts = %d, want 8", len(charts))
	}
	wantLabels := []string{
		"Time for Unit (In progress → Submitted)",
		"Time for Unit (Submitted → Approved)",
		"Time for Unit (Submitted → Returned)",
		"Time for Work item (In progress → Completed)",
		"Time for Task (In progress → Completed)",
		"Returns",
		"CI duration",
		"Token usage",
	}
	for i, want := range wantLabels {
		if !strings.Contains(charts[i].Aria, want) {
			t.Errorf("chart %d aria = %q, want it to contain %q", i, charts[i].Aria, want)
		}
	}
	if !slices.Equal(charts[0].Dates, []string{"2026-12-15", "2026-12-16"}) ||
		!slices.Equal(charts[0].Values, []string{"3300", "3600"}) ||
		!slices.Equal(charts[0].Titles, []string{"2026-12-15: 55 minutes", "2026-12-16: 1 hour"}) ||
		charts[0].Max != "1 hour" {
		t.Errorf("first phase chart = %+v", charts[0])
	}
	if !strings.Contains(charts[1].Aria, "latest value 30 minutes") ||
		!slices.Equal(charts[1].Titles, []string{"2026-12-16: 30 minutes"}) {
		t.Errorf("second phase chart = %+v", charts[1])
	}
	if !strings.Contains(charts[2].Aria, "No data") || len(charts[2].Dates) != 0 || charts[2].Detail {
		t.Errorf("empty submitted-returned phase chart = %+v", charts[2])
	}
	if !strings.Contains(charts[3].Aria, "No data") || len(charts[3].Dates) != 0 || charts[3].Detail {
		t.Errorf("empty work-item phase chart = %+v", charts[3])
	}
	if !strings.Contains(charts[4].Aria, "latest value 2 hours") ||
		!slices.Equal(charts[4].Dates, []string{"2026-12-14", "2026-12-16"}) {
		t.Errorf("task phase chart = %+v", charts[4])
	}
	if len(charts[5].Dates) != 30 || charts[5].Max != "2" || !strings.Contains(charts[5].Aria, "latest value 0") {
		t.Errorf("returns chart = %+v", charts[5])
	}
	returnedByDate := map[string]string{}
	for i, date := range charts[5].Dates {
		returnedByDate[date] = charts[5].Values[i]
	}
	if returnedByDate["2026-12-10"] != "2" || returnedByDate["2026-12-16"] != "1" {
		t.Errorf("returns trend values = %v", returnedByDate)
	}
	if !slices.Equal(charts[6].Dates, []string{"2026-12-15", "2026-12-16"}) ||
		!slices.Equal(charts[6].Values, []string{"600", "550"}) ||
		!slices.Equal(charts[6].Titles, []string{"2026-12-15: 10 minutes", "2026-12-16: 9 minutes"}) ||
		charts[6].Max != "10 minutes" {
		t.Errorf("CI chart = %+v", charts[6])
	}
	if len(charts[7].Dates) != 30 || charts[7].Dates[29] != "2026-12-17" ||
		charts[7].Values[29] != "10000" || charts[7].Max != "60000" ||
		!strings.Contains(charts[7].Aria, "latest value 10000") {
		t.Errorf("token chart = %+v", charts[7])
	}
	detailCount := 0
	for _, chart := range charts {
		if chart.Detail {
			detailCount++
		}
	}
	if detailCount != 6 {
		t.Errorf("chart detail elements = %d, want 6 non-empty trends", detailCount)
	}

	chartDetailsKey := "chart:example/app:phase:unit:started..submitted"
	detailRows := evalValue[[][]string](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:phase:unit:started..submitted"]');
		if (!details) return [];
		const summary = details.querySelector(":scope > summary");
		details.open = true;
		if (summary) summary.focus();
		return Array.from(details.querySelectorAll("tbody tr")).map((tr) =>
			Array.from(tr.children).map((td) => td.textContent || ""));
	})()`)
	wantRows := [][]string{{"2026-12-15", "55 minutes"}, {"2026-12-16", "1 hour"}}
	if !slices.EqualFunc(detailRows, wantRows, slices.Equal) {
		t.Errorf("chart details rows = %v, want %v", detailRows, wantRows)
	}
	if got := attrValues(t, ctx, `#stats details[data-key="chart:example/app:phase:unit:started..submitted"]`, "key"); !slices.Equal(got, []string{chartDetailsKey}) {
		t.Errorf("chart details key = %v", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageTrendsOpenRefreshPersistence checks Trends by day and nested chart
// details stay open with focus and refreshed charts after a refresh.
func TestHomepageTrendsOpenRefreshPersistence(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("parse walkthrough sample: %v", err)
	}
	renderValue(t, ctx, data, "example/app")

	outerKey := "stats-trends:example/app"
	tokenChartKey := "chart:example/app:tokens"
	before := evalValue[struct {
		OuterOpen   bool   `json:"outerOpen"`
		ChartOpen   bool   `json:"chartOpen"`
		ChartFocus  string `json:"chartFocus"`
		ActiveFocus string `json:"activeFocus"`
	}](t, ctx, `(() => {
		const outer = document.querySelector('#stats details[data-key="stats-trends:example/app"]');
		if (!outer) return {};
		window.__trendsOuter = outer;
		outer.open = true;
		const charts = Array.from(outer.querySelectorAll(".chart"));
		const token = charts.find((chart) => (chart.querySelector("svg")?.getAttribute("aria-label") || "").includes("Token usage"));
		const details = token ? token.querySelector("details.trend-details") : null;
		window.__tokenChartDetails = details;
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (summary) summary.click();
		if (summary) summary.focus();
		return {
			outerOpen: Boolean(outer.open),
			chartOpen: Boolean(details && details.open),
			chartFocus: details ? (details.dataset.key || "") : "",
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
		};
	})()`)
	if !before.OuterOpen || !before.ChartOpen || before.ChartFocus != tokenChartKey || before.ActiveFocus != tokenChartKey {
		t.Fatalf("initial trends open/focus = %+v", before)
	}

	stats := data["stats"].([]any)
	entry := stats[0].(map[string]any)
	entry["tokens"].(map[string]any)["sum"] = float64(120001)
	trendPoints := entry["tokens"].(map[string]any)["trend"].([]any)
	lastPoint := trendPoints[len(trendPoints)-1].(map[string]any)
	lastPoint["sum"] = float64(7000)
	renderValue(t, ctx, data, "example/app")

	after := evalValue[struct {
		OuterOpen      bool   `json:"outerOpen"`
		OuterReplaced  bool   `json:"outerReplaced"`
		ChartOpen      bool   `json:"chartOpen"`
		ChartReplaced  bool   `json:"chartReplaced"`
		ActiveFocus    string `json:"activeFocus"`
		TokenSum       string `json:"tokenSum"`
		LastTokenValue string `json:"lastTokenValue"`
		Usable         bool   `json:"usable"`
	}](t, ctx, `(() => {
		const outer = document.querySelector('#stats details[data-key="stats-trends:example/app"]');
		const charts = outer ? Array.from(outer.querySelectorAll(".chart")) : [];
		const token = charts.find((chart) => (chart.querySelector("svg")?.getAttribute("aria-label") || "").includes("Token usage"));
		const details = token ? token.querySelector("details.trend-details") : null;
		const svg = token ? token.querySelector("svg") : null;
		const circles = svg ? Array.from(svg.querySelectorAll("circle")) : [];
		const last = circles.length ? circles[circles.length - 1] : null;
		const rect = svg ? svg.getBoundingClientRect() : { width: 0, height: 0 };
		const value = document.querySelector('#stats article[data-project="example/app"] .stats-tokens .stat-value');
		return {
			outerOpen: Boolean(outer && outer.open),
			outerReplaced: outer !== window.__trendsOuter,
			chartOpen: Boolean(details && details.open),
			chartReplaced: details !== window.__tokenChartDetails,
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			tokenSum: value ? (value.textContent || "") : "",
			lastTokenValue: last ? (last.getAttribute("data-value") || "") : "",
			usable: rect.width > 0 && rect.height > 0,
		};
	})()`)
	if after.TokenSum != "120001" || after.LastTokenValue != "7000" {
		t.Errorf("refreshed token tile/chart = %q / %q, want 120001 / 7000", after.TokenSum, after.LastTokenValue)
	}
	if !after.OuterReplaced || !after.ChartReplaced {
		t.Errorf("trends details not rebuilt after content changed: outer=%v chart=%v", after.OuterReplaced, after.ChartReplaced)
	}
	if !after.OuterOpen {
		t.Error("Trends by day details closed after refresh")
	}
	if !after.ChartOpen {
		t.Error("nested chart details closed after refresh")
	}
	if after.ActiveFocus != tokenChartKey {
		t.Errorf("chart focus after refresh = %q, want %q", after.ActiveFocus, tokenChartKey)
	}
	if !after.Usable {
		t.Error("token chart is not usable after refresh")
	}
	if got := attrValues(t, ctx, `#stats details[data-key="`+outerKey+`"]`, "key"); !slices.Equal(got, []string{outerKey}) {
		t.Errorf("trends outer key = %v", got)
	}
	assertNoNullish(t, ctx)
}
