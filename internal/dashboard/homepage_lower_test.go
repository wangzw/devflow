package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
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
		"last_queried_at":       nil,
		"wake":                  "none",
		"unread":                0,
		"oldest_unread_at":      nil,
		"oldest_unoffered_at":   nil,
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

	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{"engineer-1", "engineer-off"}) {
		t.Errorf("flagged session card order = %v, want [engineer-1 engineer-off]", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "name"); !slices.Equal(got, []string{"architect"}) {
		t.Errorf("healthy session card order = %v, want [architect]", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "sessionHealth"); !slices.Equal(got, []string{"flagged", "flagged"}) {
		t.Errorf("flagged session health attrs = %v", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "sessionHealth"); !slices.Equal(got, []string{"healthy"}) {
		t.Errorf("healthy session health attrs = %v", got)
	}
	if got := evalValue[string](t, ctx, `getComputedStyle(document.querySelector("#sessions .sessions-flagged")).display`); got != "grid" {
		t.Errorf("flagged sessions container display = %q, want grid", got)
	}
	healthy := evalValue[struct {
		Open     bool   `json:"open"`
		Summary  string `json:"summary"`
		FocusKey string `json:"focusKey"`
		Display  string `json:"display"`
		Visible  bool   `json:"visible"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(":scope > summary") : null;
		const grid = details ? details.querySelector(".sessions-healthy-grid") : null;
		const card = document.querySelector('#sessions article[data-name="architect"]');
		const state = {
			open: Boolean(details && details.open),
			summary: summary ? (summary.textContent || "") : "",
			focusKey: summary ? (summary.dataset.focusKey || "") : "",
			display: grid ? getComputedStyle(grid).display : "",
			visible: Boolean(card && card.checkVisibility()),
		};
		if (details) details.open = true;
		return state;
	})()`)
	if healthy.Open || healthy.Summary != "Healthy sessions (1)" || healthy.FocusKey != "sessions-healthy" || healthy.Display != "grid" {
		t.Errorf("healthy sessions details = %+v", healthy)
	}
	if healthy.Visible {
		t.Error("healthy session card should be hidden while its details is closed")
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const card = document.querySelector('#sessions article[data-name="architect"]');
		return Boolean(details && details.open && card && card.checkVisibility());
	})()`); !got {
		t.Error("healthy session card should be visible after opening healthy details")
	}
	if got := countNodes(t, ctx, "#sessions .sessions-healthy-note"); got != 0 {
		t.Errorf("healthy note with flagged sessions = %d, want 0", got)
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
	wantLabels := []string{"Last recorded", "Name registered", "Last queried", "Wake"}
	if got := attrTexts(t, ctx, architect+" dt"); !slices.Equal(got, wantLabels) {
		t.Errorf("session time labels = %v, want %v", got, wantLabels)
	}
	checkTime(architect+" .last-queried", "Never")
	checkTime(architect+" .wake", "none")

	sessionsText := queryText(t, ctx, "#sessions")
	assertNotContains(t, sessionsText, "Secret owner title", "sessions compact cards")
	for _, unwanted := range []string{"Unit 21 title", "Unit 22 title", "Unit 23 title", "Unit 24 title", "Unit 25 title"} {
		assertNotContains(t, sessionsText, unwanted, "sessions compact cards omit unit titles")
	}
	if got := countNodes(t, ctx, "#sessions article.session-card details, #sessions .unit-ref, #sessions .units"); got != 0 {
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

// TestHomepageSessionsQueriedTimeAndWakeStates checks session cards show the
// last queried time and wake state in both health groups and project views,
// fall back safely for missing or invalid values, do not affect grouping, and
// refresh when either value changes.
func TestHomepageSessionsQueriedTimeAndWakeStates(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "Pacific/Kiritimati")
	const at = "2026-12-17T09:30:00+08:00"
	wait := homepageLowerWait(31, "example/app", "2026-12-17T09:45:00+08:00")
	flagged := homepageLowerSession("flagged-wait", []any{}, []any{}, []any{wait}, at, at, false)
	flagged["last_queried_at"] = "2026-12-17T09:30:00+08:00"
	flagged["wake"] = "peers"
	ineffective := homepageLowerSession(
		"healthy-ineffective", []any{homepageLowerProjectUnit("example/web", 1, "In progress")}, []any{},
		[]any{}, at, at, false,
	)
	ineffective["wake"] = "ineffective"
	none := homepageLowerSession(
		"healthy-none", []any{}, []any{homepageLowerProjectUnit("example/app", 2, "Submitted")},
		[]any{}, at, at, false,
	)
	none["last_queried_at"] = "2026-12-16T20:00:00Z"
	none["wake"] = "none"
	missing := homepageLowerSession("healthy-missing", []any{}, []any{}, []any{}, nil, at, false)
	delete(missing, "last_queried_at")
	delete(missing, "wake")
	unknown := homepageLowerSession("healthy-unknown", []any{}, []any{}, []any{}, nil, at, false)
	unknown["wake"] = "weird"
	unknown["last_queried_at"] = "not-a-time"
	untrusted := homepageLowerSession("healthy-untrusted", []any{}, []any{}, []any{}, nil, at, false)
	untrusted["wake"] = `<b>bold</b>`
	untrusted["last_queried_at"] = `<img src=x onerror="alert(1)">`

	data := homepageLowerData()
	data["projects"] = []any{"example/app", "example/web"}
	data["sessions"] = []any{
		flagged, ineffective, none, missing, unknown, untrusted,
	}
	renderValue(t, ctx, data, "example/app")

	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{"flagged-wait"}) {
		t.Errorf("flagged sessions = %v, want [flagged-wait]", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "name"); !slices.Equal(got, []string{
		"healthy-ineffective", "healthy-none", "healthy-missing", "healthy-unknown", "healthy-untrusted",
	}) {
		t.Errorf("healthy sessions = %v", got)
	}
	if got := queryText(t, ctx, `#overview [data-overview-key="sessions-flagged"] .overview-count`); got != "1" {
		t.Errorf("overview Sessions flagged = %q, want 1", got)
	}
	wantLabels := []string{"Last recorded", "Name registered", "Last queried", "Wake"}
	for _, name := range []string{
		"flagged-wait", "healthy-ineffective", "healthy-none", "healthy-missing",
		"healthy-unknown", "healthy-untrusted",
	} {
		card := fmt.Sprintf(`#sessions article[data-name="%s"]`, name)
		if got := attrTexts(t, ctx, card+" dt"); !slices.Equal(got, wantLabels) {
			t.Errorf("%s labels = %v, want %v", name, got, wantLabels)
		}
	}
	checkField := func(name, selector, want string) {
		t.Helper()
		got := queryText(t, ctx, fmt.Sprintf(`#sessions article[data-name="%s"] %s`, name, selector))
		if got != want {
			t.Errorf("%s %s = %q, want %q", name, selector, got, want)
		}
	}
	checkField("flagged-wait", ".last-queried", "2026-12-17 15:30:00 UTC+14:00")
	checkField("flagged-wait", ".wake", "peers")
	checkField("healthy-ineffective", ".last-queried", "Never")
	checkField("healthy-ineffective", ".wake", "ineffective")
	checkField("healthy-none", ".last-queried", "2026-12-17 10:00:00 UTC+14:00")
	checkField("healthy-none", ".wake", "none")
	checkField("healthy-missing", ".last-queried", "Never")
	checkField("healthy-missing", ".wake", "none")
	checkField("healthy-unknown", ".last-queried", "Never")
	checkField("healthy-unknown", ".wake", "none")
	checkField("healthy-untrusted", ".last-queried", "Never")
	checkField("healthy-untrusted", ".wake", "none")
	if got := countNodes(t, ctx, "#sessions b, #sessions img, #sessions script"); got != 0 {
		t.Errorf("sessions injected elements = %d, want 0", got)
	}
	assertNoNullish(t, ctx)

	// Project filtering does not change the two fields.
	renderValue(t, ctx, data, "example/web")
	checkField("healthy-ineffective", ".last-queried", "Never")
	checkField("healthy-ineffective", ".wake", "ineffective")
	renderValue(t, ctx, data, "")
	checkField("healthy-ineffective", ".last-queried", "Never")
	checkField("healthy-ineffective", ".wake", "ineffective")
	checkField("flagged-wait", ".last-queried", "2026-12-17 15:30:00 UTC+14:00")
	checkField("flagged-wait", ".wake", "peers")

	// Refresh updates changed values while leaving other sections in place.
	renderValue(t, ctx, data, "example/app")
	kept := evalValue[bool](t, ctx, `(() => {
		window.__needsEmpty = document.querySelector("#needs-body .empty");
		return Boolean(window.__needsEmpty);
	})()`)
	if !kept {
		t.Fatal("failed to capture unchanged section node")
	}
	flagged["last_queried_at"] = "2026-12-17T09:40:00+08:00"
	renderValue(t, ctx, data, "example/app")
	checkField("flagged-wait", ".last-queried", "2026-12-17 15:40:00 UTC+14:00")
	none["wake"] = "peers"
	renderValue(t, ctx, data, "example/app")
	checkField("healthy-none", ".wake", "peers")
	if got := evalValue[bool](t, ctx, `window.__needsEmpty === document.querySelector("#needs-body .empty")`); !got {
		t.Error("needs section was rebuilt when only session fields changed")
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{"flagged-wait"}) {
		t.Errorf("flagged sessions after refresh = %v", got)
	}
	if got := queryText(t, ctx, `#overview [data-overview-key="sessions-flagged"] .overview-count`); got != "1" {
		t.Errorf("overview Sessions flagged after refresh = %q, want 1", got)
	}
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (8 · 5 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (8 · 5 user)", got)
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

	keys := attrValues(t, ctx, "#decisions details.decision-row[data-key]", "key")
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
		`Array.from(document.querySelectorAll("#decisions details.decision-row[data-key] > summary")).map((el) => el.dataset.focusKey || "")`)
	if !slices.Equal(focusKeys, wantKeys) {
		t.Errorf("decision summary focus keys = %v, want %v", focusKeys, wantKeys)
	}

	summary2 := "#decisions details[data-key=\"decision:example/app:2\"] > summary"
	for _, want := range []string{
		"Question 2?", "Deploy", "source user",
		"decided by User", "recorded by architect-a", "2026-12-17 00:00:00 UTC+00:00",
	} {
		assertContains(t, queryText(t, ctx, summary2), want, "decision 2 summary")
	}
	if got := countNodes(t, ctx, summary2+" > .project"); got != 0 {
		t.Errorf("single-project decision project badges = %d, want 0", got)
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
	assertContains(t, queryText(t, ctx, summary5+" .corrected-indicator"), "Corrected", "decision 5 corrected indicator")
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
	checkLabels(1, []string{"Item"})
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

	checkLabels(2, []string{"Options", "Item"})
	if got := attrTexts(t, ctx, `#decisions details[data-id="2"] .options li`); !slices.Equal(got, []string{"Deploy", "Wait"}) {
		t.Errorf("decision 2 options = %v", got)
	}
	article2 := queryText(t, ctx, `#decisions details[data-id="2"]`)
	assertNotContains(t, article2, "Reason", "decision 2 omits empty reason")
	assertNotContains(t, article2, "How to undo", "decision 2 omits empty undo")

	checkLabels(3, []string{"Reason", "Item"})
	checkText(3, ".reason", "Only a reason")
	assertNotContains(t, queryText(t, ctx, `#decisions details[data-id="3"]`), "How to undo", "decision 3 omits empty undo")

	checkLabels(4, []string{"How to undo", "Item"})
	checkText(4, ".undo", "Revert it")
	assertNotContains(t, queryText(t, ctx, `#decisions details[data-id="4"]`), "Options", "decision 4 omits empty options")

	checkLabels(5, []string{"Item"})
	checkText(6, ".options-wrap", "No options")
	checkText(6, ".choice", "No choice")
	checkText(6, ".reason", "None")
	checkText(6, ".undo", "None")
	checkText(6, ".decided-by", "Agent")
	checkLabels(6, []string{"Options", "Reason", "How to undo", "Item"})
	itemText := queryText(t, ctx, `#decisions details[data-id="6"] .item-field`)
	for _, want := range []string{"Unit 17", "Statistics trend chart", "#17"} {
		assertContains(t, itemText, want, "decision 6 item")
	}
	assertNotContains(t, itemText, "example/app#17", "decision 6 single-project dedupe")
	if got := evalValue[string](t, ctx, `document.querySelector('#decisions details[data-id="6"] .item-field .item-issue').getAttribute("title") || ""`); got != "example/app#17" {
		t.Errorf("decision 6 item issue title = %q, want example/app#17", got)
	}

	checkLabels(7, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(7, ".by", "service")
	checkText(8, ".decided-by", "Agent")
	checkText(8, ".by", "No session")
	checkLabels(8, []string{"Options", "Reason", "How to undo", "Item"})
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
		return attrValues(t, ctx, "#decisions details.decision-row[data-key]", "key")
	}
	if got := keysFor("example/app", "(2 · 2 user)"); !slices.Equal(got, []string{"decision:example/app:1", "decision:example/app:2"}) {
		t.Errorf("example/app decisions = %v", got)
	}
	if got := keysFor("EXAMPLE/WEB", "(1 · 0 user)"); !slices.Equal(got, []string{"decision:example/web:3"}) {
		t.Errorf("example/web decisions = %v", got)
	}
	if got := keysFor("", "(3 · 2 user)"); !slices.Equal(got, []string{"decision:example/app:1", "decision:example/app:2", "decision:example/web:3"}) {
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
		Reused      bool   `json:"reused"`
		ActiveFocus string `json:"activeFocus"`
		Question    string `json:"question"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#decisions details[data-key="decision:example/app:1"]');
		const question = details ? details.querySelector(".decision-question") : null;
		return {
			open: Boolean(details && details.open),
			reused: details === window.__decisionDetails,
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			question: question ? (question.textContent || "") : "",
		};
	})()`)
	if after.Question != "Changed decision question?" {
		t.Errorf("decision question after refresh = %q", after.Question)
	}
	if !after.Reused {
		t.Error("decision details was replaced instead of patched in place after content changed")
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 1 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (1 · 1 user)", got)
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 0 user)" {
		t.Errorf("malformed Decisions heading = %q, want Decisions (1 · 0 user)", got)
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 0 user)" {
		t.Errorf("escaped Decisions heading = %q, want Decisions (1 · 0 user)", got)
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 1 user)" {
		t.Errorf("filtered Decisions heading = %q, want Decisions (1 · 1 user)", got)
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
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 0 user)" {
		t.Errorf("web Decisions heading = %q, want Decisions (1 · 0 user)", got)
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

// TestHomepageStatsTilesValues checks the project window, counting method,
// key cards, grouped charts, phase ordering, token classes and reported-content
// cards against the walkthrough sample.
func TestHomepageStatsTilesValues(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderSample(t, ctx, "walkthrough", "example/app")

	article := `#stats article.stats[data-project="example/app"]`
	if got := queryText(t, ctx, article+" .stats-project"); got != "example/app" {
		t.Errorf("stats project heading = %q", got)
	}
	if got := queryText(t, ctx, article+" .stats-window"); got != "Window: 2026-11-18 to 2026-12-17 (last 30 local calendar days)" {
		t.Errorf("stats window = %q", got)
	}
	method := evalValue[struct {
		Present bool   `json:"present"`
		Open    bool   `json:"open"`
		Summary string `json:"summary"`
		Key     string `json:"key"`
		Text    string `json:"text"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const details = document.querySelector(%s);
		const summary = details ? details.querySelector(':scope > summary') : null;
		return {
			present: Boolean(details),
			open: Boolean(details && details.open),
			summary: summary ? summary.textContent : '',
			key: details ? (details.dataset.key || '') : '',
			text: details ? details.textContent : '',
		};
	})()`, jsLiteral(article+" details.stats-method")))
	if !method.Present || method.Open || method.Summary != "How these numbers are counted" ||
		method.Key != "stats-method:example/app" {
		t.Errorf("stats method details = %+v", method)
	}
	for _, want := range []string{"last 30 local calendar days", "Landed", "Completed", "Withdrawn", "token", "target-ci", "Reported content", "current snapshot", "no history"} {
		if !strings.Contains(method.Text, want) {
			t.Errorf("stats method text = %q, should contain %q", method.Text, want)
		}
	}

	phaseLabels := attrTexts(t, ctx, article+" .phase-compare-plot .bar-label")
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
	phaseValues := attrTexts(t, ctx, article+" .phase-compare-plot .bar-value")
	wantPhaseValues := []string{
		"median 1 hour · 12 times",
		"median 30 minutes · 8 times",
		"median 20 minutes · 4 times",
		"median 15 minutes · 6 times",
		"median 2 hours · 5 times",
	}
	if !slices.Equal(phaseValues, wantPhaseValues) {
		t.Errorf("phase values = %v, want %v", phaseValues, wantPhaseValues)
	}
	if got := attrTexts(t, ctx, article+" .phase-compare-plot .chart-group-title"); !slices.Equal(got, []string{"Unit", "Work item", "Task"}) {
		t.Errorf("phase group titles = %v, want Unit, Work item, Task", got)
	}
	if got := countNodes(t, ctx, article+" .phases .tile, "+article+" .phase.tile, "+article+" .phases .phase"); got != 0 {
		t.Errorf("old phase tile wall elements = %d, want 0", got)
	}

	cardText := func(name, selector string) string {
		t.Helper()
		return queryText(t, ctx, fmt.Sprintf(`%s .key-card[data-card=%s] %s`, article, jsLiteral(name), selector))
	}
	for _, want := range []struct {
		name  string
		label string
		value string
		meta  string
	}{
		{"returns", "Returns", "3 times", "Last 30 days"},
		{"ci-duration", "CI duration", "median 10 minutes", "20 runs"},
		{"tokens", "Token usage", "120K tokens", "Exact: 120,000 tokens"},
		{"units-finished", "Units finished", "4", "3 landed · 1 completed"},
	} {
		if got := cardText(want.name, ".stat-label"); got != want.label {
			t.Errorf("key card %s label = %q, want %q", want.name, got, want.label)
		}
		if got := cardText(want.name, ".stat-value"); got != want.value {
			t.Errorf("key card %s value = %q, want %q", want.name, got, want.value)
		}
		if got := cardText(want.name, ".stat-meta"); got != want.meta {
			t.Errorf("key card %s meta = %q, want %q", want.name, got, want.meta)
		}
	}

	groupTitles := evalValue[[]string](t, ctx, fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map((el) => el.querySelector(':scope > h4')?.textContent || '')`, jsLiteral(article+" > .stat-group")))
	if !slices.Equal(groupTitles, []string{"Key numbers", "Cycle time", "Flow and quality", "Token usage"}) {
		t.Errorf("statistics group headings = %v", groupTitles)
	}
	counts := evalValue[struct {
		Cycle  int `json:"cycle"`
		Flow   int `json:"flow"`
		Tokens int `json:"tokens"`
		Total  int `json:"total"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const article = document.querySelector(%s);
		return {
			cycle: article.querySelectorAll('.stats-cycle-time > .stat-chart').length,
			flow: article.querySelectorAll('.stats-flow-quality > .stat-chart').length,
			tokens: article.querySelectorAll('.stats-tokens > .stat-chart').length,
			total: article.querySelectorAll('.stat-chart').length,
		};
	})()`, jsLiteral(article)))
	if counts.Cycle != 7 || counts.Flow != 5 || counts.Tokens != 2 || counts.Total != 14 {
		t.Errorf("chart counts = %+v, want cycle 7, flow 5, tokens 2, total 14", counts)
	}
	if got := countNodes(t, ctx, article+" details[data-key^=\"stats-trends:\"], "+article+" details.trends"); got != 0 {
		t.Errorf("old Trends by day outer details = %d, want 0", got)
	}
	tables := evalValue[struct {
		Count     int      `json:"count"`
		AllOpen   bool     `json:"allOpen"`
		Summaries []string `json:"summaries"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const tables = Array.from(document.querySelectorAll(%s));
		return {
			count: tables.length,
			allOpen: tables.some((node) => node.open),
			summaries: tables.map((node) => node.querySelector(':scope > summary')?.textContent || ''),
		};
	})()`, jsLiteral(article+" .stat-chart > details.trend-details")))
	if tables.Count != 14 || tables.AllOpen {
		t.Errorf("data tables count/open = %d/%v, want 14/false", tables.Count, tables.AllOpen)
	}
	for i, summary := range tables.Summaries {
		if summary != "Data table" {
			t.Errorf("data table %d summary = %q, want Data table", i, summary)
		}
	}
	plots := evalValue[struct {
		Count int  `json:"count"`
		Ok    bool `json:"ok"`
		Keys  int  `json:"keys"`
	}](t, ctx, fmt.Sprintf(`(() => {
		const plots = Array.from(document.querySelectorAll(%s));
		return {
			count: plots.length,
			ok: plots.every((plot) => plot.getAttribute('tabindex') === '0' &&
				plot.getAttribute('role') === 'img' &&
				(plot.getAttribute('aria-label') || '').length > 0 &&
				(plot.dataset.focusKey || '').startsWith('chart-plot:chart:')),
			keys: new Set(plots.map((plot) => plot.dataset.focusKey || '')).size,
		};
	})()`, jsLiteral(article+" .stat-chart .chart-plot")))
	if plots.Count != 14 || !plots.Ok || plots.Keys != 14 {
		t.Errorf("chart plots = %+v, want 14 focusable labelled plots with unique keys", plots)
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
	if got := countNodes(t, ctx, reported+" .chart, "+reported+" .stat-chart, "+reported+" svg, "+reported+" canvas"); got != 0 {
		t.Errorf("reported content charts/SVGs/canvas = %d, want 0", got)
	}
	if got := countNodes(t, ctx, article+" .tile"); got != 8 {
		t.Errorf("statistics tiles = %d, want 8 (4 key cards and 4 reported-content cards)", got)
	}
	if got := countNodes(t, ctx, `#stats > .section-toggle, #stats [data-section-body][hidden]`); got != 0 {
		t.Errorf("#stats collapsed controls = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageStatsMissingCIProjectFilteringAndEmpty checks CI no-records and
// missing CI object states, project filtering, zero values and empty stats.
func TestHomepageStatsMissingCIProjectFilteringAndEmpty(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	dates := []string{"2026-12-15", "2026-12-16", "2026-12-17"}
	zeroOutcomes := []any{}
	zeroTokens := []any{}
	zeroReturns := []any{}
	for _, date := range dates {
		zeroOutcomes = append(zeroOutcomes, map[string]any{
			"date": date, "units_landed": 0, "units_completed": 0,
			"work_items_completed": 0, "tasks_completed": 0,
		})
		zeroTokens = append(zeroTokens, map[string]any{
			"date": date, "sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
		})
		zeroReturns = append(zeroReturns, map[string]any{"date": date, "count": 0})
	}
	entry := func(project string, fields map[string]any) map[string]any {
		base := map[string]any{
			"project":          project,
			"phases":           []any{},
			"returned":         map[string]any{"count": 0, "trend": zeroReturns},
			"ci":               map[string]any{"median_seconds": nil, "count": 0, "trend": []any{}},
			"tokens":           map[string]any{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "trend": zeroTokens},
			"outcomes":         map[string]any{"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": zeroOutcomes},
			"reported_content": map[string]any{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
		}
		for key, value := range fields {
			if value == nil {
				delete(base, key)
			} else {
				base[key] = value
			}
		}
		return base
	}
	data := homepageLowerData()
	data["projects"] = []any{"z/proj", "m/proj", "a/proj"}
	data["stats"] = []any{
		entry("z/proj", map[string]any{}),
		entry("m/proj", map[string]any{"ci": nil}),
		entry("a/proj", map[string]any{
			"returned":         map[string]any{"count": 1, "trend": []any{map[string]any{"date": "2026-12-17", "count": 1}}},
			"ci":               map[string]any{"median_seconds": 600, "count": 2, "trend": []any{map[string]any{"date": "2026-12-16", "median_seconds": 600, "count": 2}}},
			"tokens":           map[string]any{"sum": 100, "input": 10, "output": 20, "cache_read": 30, "cache_creation": 40, "trend": []any{map[string]any{"date": "2026-12-16", "sum": 100, "input": 10, "output": 20, "cache_read": 30, "cache_creation": 40}}},
			"outcomes":         map[string]any{"units_landed": 1, "units_completed": 1, "work_items_completed": 0, "tasks_completed": 0, "trend": []any{map[string]any{"date": "2026-12-16", "units_landed": 1, "units_completed": 1, "work_items_completed": 0, "tasks_completed": 0}}},
			"reported_content": map[string]any{"required": 7, "missing": 2, "mismatched": 0, "corrected": 1},
		}),
	}
	renderValue(t, ctx, data, "")
	if got := attrValues(t, ctx, "#stats article.stats", "project"); !slices.Equal(got, []string{"z/proj", "m/proj", "a/proj"}) {
		t.Errorf("stats projects = %v", got)
	}
	zero := `#stats article.stats[data-project="z/proj"]`
	if got := queryText(t, ctx, zero+" .key-card[data-card=returns] .stat-value"); got != "0 times" {
		t.Errorf("zero returns = %q, want 0 times", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=ci-duration] .stat-value"); got != "None" {
		t.Errorf("CI no-records value = %q, want None", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=ci-duration] .stat-meta"); got != "No CI records in the last 30 days" {
		t.Errorf("CI no-records meta = %q", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=tokens] .stat-value"); got != "0 tokens" {
		t.Errorf("zero token card = %q, want 0 tokens", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=tokens] .stat-meta"); got != "Exact: 0 tokens" {
		t.Errorf("zero token meta = %q", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=units-finished] .stat-value"); got != "0" {
		t.Errorf("zero units finished = %q, want 0", got)
	}
	if got := queryText(t, ctx, zero+" .key-card[data-card=units-finished] .stat-meta"); got != "0 landed · 0 completed" {
		t.Errorf("zero units meta = %q", got)
	}
	if got := queryText(t, ctx, zero+` [data-chart-key="chart:z/proj:ci"] .chart-empty`); got != "No CI records in the last 30 days" {
		t.Errorf("CI no-records plot text = %q", got)
	}
	if got := queryText(t, ctx, zero+` [data-chart-key="chart:z/proj:phase-compare"] .chart-empty`); got != "No completed items in the last 30 days" {
		t.Errorf("empty phase compare = %q", got)
	}
	if got := queryText(t, ctx, zero+" .stats-window"); got != "Window: 2026-12-15 to 2026-12-17 (last 30 local calendar days)" {
		t.Errorf("zero window = %q", got)
	}

	missing := `#stats article.stats[data-project="m/proj"]`
	if got := queryText(t, ctx, missing+" .key-card[data-card=ci-duration] .stat-value"); got != "Unavailable" {
		t.Errorf("missing CI object value = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, missing+" .key-card[data-card=ci-duration] .stat-meta"); got != "Unavailable" {
		t.Errorf("missing CI object meta = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, missing+` [data-chart-key="chart:m/proj:ci"] .chart-empty`); got != "Unavailable" {
		t.Errorf("missing CI object plot = %q, want Unavailable", got)
	}

	a := `#stats article.stats[data-project="a/proj"]`
	if got := queryText(t, ctx, a+" .key-card[data-card=returns] .stat-value"); got != "1 time" {
		t.Errorf("returns one time = %q, want 1 time", got)
	}
	if got := queryText(t, ctx, a+" .key-card[data-card=ci-duration] .stat-value"); got != "median 10 minutes" {
		t.Errorf("CI value = %q", got)
	}
	if got := queryText(t, ctx, a+" .key-card[data-card=ci-duration] .stat-meta"); got != "2 runs" {
		t.Errorf("CI meta = %q", got)
	}
	if got := queryText(t, ctx, a+" .key-card[data-card=tokens] .stat-value"); got != "100 tokens" {
		t.Errorf("token total = %q", got)
	}
	if got := queryText(t, ctx, a+" .key-card[data-card=units-finished] .stat-value"); got != "2" {
		t.Errorf("units finished = %q, want 2", got)
	}
	if got := queryText(t, ctx, a+" .key-card[data-card=units-finished] .stat-meta"); got != "1 landed · 1 completed" {
		t.Errorf("units finished meta = %q", got)
	}

	renderValue(t, ctx, data, "A/PROJ")
	if got := attrValues(t, ctx, "#stats article.stats", "project"); !slices.Equal(got, []string{"a/proj"}) {
		t.Errorf("filtered stats projects = %v, want [a/proj]", got)
	}
	if got := queryText(t, ctx, `#stats article.stats[data-project="a/proj"] .key-card[data-card=tokens] .stat-value`); got != "100 tokens" {
		t.Errorf("filtered token total = %q", got)
	}

	data["stats"] = []any{}
	renderValue(t, ctx, data, "")
	if got := queryText(t, ctx, "#stats .empty"); got != "None" {
		t.Errorf("empty stats = %q, want None", got)
	}
	if got := countNodes(t, ctx, "#stats .stat-chart, #stats details"); got != 0 {
		t.Errorf("empty stats charts/details = %d, want 0", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageStatsNullAndEscaping checks malformed statistics entries render
// Unavailable fallbacks rather than fake zeros and untrusted text stays literal.
func TestHomepageStatsNullAndEscaping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderValue(t, ctx, map[string]any{
		"now": "2026-12-17T10:00:00+08:00",
		"stats": []any{
			nil,
			map[string]any{
				"project": nil, "phases": "bad", "returned": nil,
				"ci": nil, "tokens": nil, "reported_content": nil, "outcomes": nil,
			},
		},
	}, "")
	article := `#stats article.stats`
	if got := queryText(t, ctx, article+" .stats-project"); got != "No project" {
		t.Errorf("malformed stats project = %q, want No project", got)
	}
	if got := queryText(t, ctx, article+" .stats-window"); got != "Window: None" {
		t.Errorf("malformed stats window = %q, want Window: None", got)
	}
	for _, name := range []string{"returns", "ci-duration", "tokens", "units-finished"} {
		selector := fmt.Sprintf(`%s .key-card[data-card=%s] .stat-value`, article, jsLiteral(name))
		if got := queryText(t, ctx, selector); got != "Unavailable" {
			t.Errorf("malformed key card %s = %q, want Unavailable", name, got)
		}
	}
	if got := queryText(t, ctx, article+` [data-chart-key="chart::phase-compare"] .chart-current`); got != "Unavailable" {
		t.Errorf("malformed phases current = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, article+` [data-chart-key="chart::phase-compare"] .chart-empty`); got != "Unavailable" {
		t.Errorf("malformed phases plot = %q, want Unavailable", got)
	}
	if got := queryText(t, ctx, article+" .phase-trends-empty"); got != "Unavailable" {
		t.Errorf("malformed phase trends note = %q, want Unavailable", got)
	}
	for _, key := range []string{
		"chart::ci", "chart::returned", "chart::tokens", "chart::token-classes",
		"chart::outcomes:units_landed", "chart::outcomes:units_completed",
		"chart::outcomes:work_items_completed", "chart::outcomes:tasks_completed",
	} {
		if got := queryText(t, ctx, fmt.Sprintf(`%s [data-chart-key=%s] .chart-current`, article, jsLiteral(key))); got != "Unavailable" {
			t.Errorf("malformed chart %s current = %q, want Unavailable", key, got)
		}
	}
	fields := []string{"required", "missing", "mismatched", "corrected"}
	for _, field := range fields {
		if got := queryText(t, ctx, fmt.Sprintf(`%s .reported-content dd[data-field=%s]`, article, jsLiteral(field))); got != "Unavailable" {
			t.Errorf("malformed reported content %s = %q, want Unavailable", field, got)
		}
	}
	if got := countNodes(t, ctx, `#stats article.stats .stat-chart`); got != 9 {
		t.Errorf("malformed stats charts = %d, want 9", got)
	}
	if got := countNodes(t, ctx, `#stats details[data-key^="stats-trends:"]`); got != 0 {
		t.Errorf("malformed stats old trends details = %d, want 0", got)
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
			"kind": evilImg, "name": evilScript, "from": "started", "from_label": quoted,
			"to": "submitted", "to_label": evilScript,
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

// TestHomepageTrendsCollapsedChartsAndDetails checks every grouped chart has a
// collapsed accessible Data table, the expected chart series and labels, and
// the page stays within 360px.
func TestHomepageTrendsCollapsedChartsAndDetails(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	renderSample(t, ctx, "walkthrough", "example/app")

	if got := countNodes(t, ctx, `#stats details[data-key^="stats-trends:"], #stats details.trends`); got != 0 {
		t.Fatalf("old Trends by day details = %d, want 0", got)
	}
	if got := countNodes(t, ctx, `#stats .stat-chart`); got != 14 {
		t.Fatalf("stat charts = %d, want 14", got)
	}
	tableState := evalValue[struct {
		Count      int      `json:"count"`
		Open       bool     `json:"open"`
		Summaries  []string `json:"summaries"`
		Captions   []string `json:"captions"`
		HeadersOk  bool     `json:"headersOk"`
		Scrollers  int      `json:"scrollers"`
		StyleAttrs int      `json:"styleAttrs"`
	}](t, ctx, `(() => {
		const tables = Array.from(document.querySelectorAll('#stats .stat-chart > details.trend-details'));
		let headersOk = true;
		for (const details of tables) {
			const ths = Array.from(details.querySelectorAll('thead th'));
			if (ths.length === 0 || ths.some((th) => th.getAttribute('scope') !== 'col')) headersOk = false;
		}
		return {
			count: tables.length,
			open: tables.some((node) => node.open),
			summaries: tables.map((node) => node.querySelector(':scope > summary')?.textContent || ''),
			captions: tables.map((node) => node.querySelector('caption')?.textContent || ''),
			headersOk: headersOk,
			scrollers: document.querySelectorAll('#stats .stat-chart .table-scroll').length,
			styleAttrs: document.querySelectorAll('#stats .stat-chart [style]').length,
		};
	})()`)
	if tableState.Count != 14 || tableState.Open || !tableState.HeadersOk || tableState.Scrollers != 14 || tableState.StyleAttrs != 0 {
		t.Errorf("chart data tables = %+v", tableState)
	}
	for i, summary := range tableState.Summaries {
		if summary != "Data table" {
			t.Errorf("data table %d summary = %q, want Data table", i, summary)
		}
	}
	titles := attrTexts(t, ctx, `#stats .stat-chart .chart-title`)
	if len(titles) != 14 || !slices.Equal(tableState.Captions, titles) {
		t.Errorf("data table captions = %v, want chart titles %v", tableState.Captions, titles)
	}

	plotState := evalValue[struct {
		Count int  `json:"count"`
		Ok    bool `json:"ok"`
		Keys  int  `json:"keys"`
	}](t, ctx, `(() => {
		const plots = Array.from(document.querySelectorAll('#stats .stat-chart .chart-plot'));
		const ok = plots.every((plot) => {
			const fig = plot.closest('.stat-chart');
			const title = fig.querySelector('.chart-title')?.textContent || '';
			const unit = fig.querySelector('.chart-unit')?.textContent || '';
			const current = fig.querySelector('.chart-current')?.textContent || '';
			const range = fig.querySelector('.chart-range')?.textContent || '';
			const aria = plot.getAttribute('aria-label') || '';
			return plot.getAttribute('tabindex') === '0' && plot.getAttribute('role') === 'img' &&
				plot.dataset.focusKey === 'chart-plot:' + fig.dataset.chartKey &&
				aria.includes(title) && aria.includes(unit) && aria.includes(current) && aria.includes(range);
		});
		return {
			count: plots.length,
			ok: ok,
			keys: new Set(plots.map((plot) => plot.dataset.focusKey || '')).size,
		};
	})()`)
	if plotState.Count != 14 || !plotState.Ok || plotState.Keys != 14 {
		t.Errorf("chart plots = %+v", plotState)
	}

	chartInfo := func(key string) struct {
		Title     string   `json:"title"`
		Current   string   `json:"current"`
		Max       string   `json:"max"`
		Dates     []string `json:"dates"`
		Values    []string `json:"values"`
		Labels    []string `json:"labels"`
		Tooltips  []string `json:"tooltips"`
		EmptyText string   `json:"emptyText"`
		DetailKey string   `json:"detailKey"`
	} {
		t.Helper()
		return evalValue[struct {
			Title     string   `json:"title"`
			Current   string   `json:"current"`
			Max       string   `json:"max"`
			Dates     []string `json:"dates"`
			Values    []string `json:"values"`
			Labels    []string `json:"labels"`
			Tooltips  []string `json:"tooltips"`
			EmptyText string   `json:"emptyText"`
			DetailKey string   `json:"detailKey"`
		}](t, ctx, fmt.Sprintf(`(() => {
			const fig = document.querySelector('#stats .stat-chart[data-chart-key=%s]');
			if (!fig) return {};
			const plot = fig.querySelector('.chart-plot');
			const svg = plot ? plot.querySelector('svg') : null;
			const max = svg ? svg.querySelector('.trend-max-label') : null;
			const points = plot ? Array.from(plot.querySelectorAll('[data-point]')) : [];
			const details = fig.querySelector('details.trend-details');
			return {
				title: fig.querySelector('.chart-title')?.textContent || '',
				current: fig.querySelector('.chart-current')?.textContent || '',
				max: max ? (max.textContent || '') : '',
				dates: points.map((p) => p.dataset.date || ''),
				values: points.map((p) => p.dataset.value || ''),
				labels: points.map((p) => p.dataset.label || ''),
				tooltips: points.map((p) => p.dataset.tooltip || ''),
				emptyText: plot ? Array.from(plot.querySelectorAll('.chart-empty')).map((n) => n.textContent).join(' | ') : '',
				detailKey: details ? (details.dataset.key || '') : '',
			};
		})()`, jsLiteral(key)))
	}
	phaseOne := chartInfo("chart:example/app:phase:unit:started..submitted")
	if phaseOne.Title != "Time for Unit (In progress → Submitted)" ||
		phaseOne.Current != "Latest: 1 hour (2026-12-16)" || phaseOne.Max != "1 hour" ||
		!slices.Equal(phaseOne.Dates, []string{"2026-12-15", "2026-12-16"}) ||
		!slices.Equal(phaseOne.Values, []string{"3300", "3600"}) ||
		!slices.Equal(phaseOne.Tooltips, []string{"2026-12-15: 55 minutes, 2 times", "2026-12-16: 1 hour, 2 times"}) ||
		phaseOne.DetailKey != "chart:example/app:phase:unit:started..submitted" {
		t.Errorf("first phase chart = %+v", phaseOne)
	}
	phaseTwo := chartInfo("chart:example/app:phase:unit:submitted..approved")
	if phaseTwo.Current != "Latest: 30 minutes (2026-12-16)" || phaseTwo.Max != "30 minutes" ||
		!slices.Equal(phaseTwo.Tooltips, []string{"2026-12-16: 30 minutes, 1 time"}) {
		t.Errorf("second phase chart = %+v", phaseTwo)
	}
	for _, key := range []string{
		"chart:example/app:phase:unit:submitted..returned",
		"chart:example/app:phase:work-item:started..completed",
	} {
		empty := chartInfo(key)
		if empty.Current != "Latest: None" || empty.EmptyText != "No daily data for this phase" || len(empty.Dates) != 0 {
			t.Errorf("empty phase chart %s = %+v", key, empty)
		}
	}
	task := chartInfo("chart:example/app:phase:task:started..completed")
	if task.Current != "Latest: 2 hours (2026-12-16)" ||
		!slices.Equal(task.Dates, []string{"2026-12-14", "2026-12-16"}) ||
		!slices.Equal(task.Values, []string{"7200", "7200"}) {
		t.Errorf("task phase chart = %+v", task)
	}
	returned := chartInfo("chart:example/app:returned")
	if returned.Title != "Returns" || len(returned.Dates) != 30 || returned.Max != "2" ||
		returned.Current != "Latest: 0 (2026-12-17)" {
		t.Errorf("returns chart = %+v", returned)
	}
	returnedByDate := map[string]string{}
	for i, date := range returned.Dates {
		returnedByDate[date] = returned.Values[i]
	}
	if returnedByDate["2026-12-10"] != "2" || returnedByDate["2026-12-16"] != "1" {
		t.Errorf("returns trend values = %v", returnedByDate)
	}
	ci := chartInfo("chart:example/app:ci")
	if ci.Title != "CI duration" || ci.Max != "10 minutes" ||
		!slices.Equal(ci.Dates, []string{"2026-12-15", "2026-12-16"}) ||
		!slices.Equal(ci.Values, []string{"600", "550"}) ||
		!slices.Equal(ci.Tooltips, []string{"2026-12-15: 10 minutes, 3 runs", "2026-12-16: 9 minutes, 4 runs"}) ||
		ci.Current != "Latest: 9 minutes (2026-12-16)" {
		t.Errorf("CI chart = %+v", ci)
	}
	tokens := chartInfo("chart:example/app:tokens")
	if tokens.Title != "Token usage by day" || len(tokens.Dates) != 30 ||
		tokens.Dates[29] != "2026-12-17" || tokens.Values[29] != "10000" ||
		tokens.Labels[29] != "10K" || tokens.Max != "60K" ||
		tokens.Current != "Latest: 10K tokens (exact 10,000)" ||
		tokens.Tooltips[29] != "2026-12-17: 10,000 tokens (Input 5,000, Output 2,000, Cache read 3,000, Cache creation 0)" {
		t.Errorf("token chart = %+v", tokens)
	}
	landed := chartInfo("chart:example/app:outcomes:units_landed")
	if len(landed.Dates) != 30 || landed.Max != "2" || landed.Current != "Latest: 0 (2026-12-17)" {
		t.Errorf("units landed chart = %+v", landed)
	}
	classes := chartInfo("chart:example/app:token-classes")
	if classes.Title != "Token usage by class" || classes.Current != "Total: 120K tokens (exact 120,000)" ||
		!slices.Equal(classes.Labels, []string{"Input", "Cache read", "Output", "Cache creation"}) ||
		!slices.Equal(classes.Values, []string{"60000", "30000", "20000", "10000"}) ||
		classes.Tooltips[0] != "Input: 60K (Exact: 60,000, 50.0%)" {
		t.Errorf("token classes chart = %+v", classes)
	}
	compare := chartInfo("chart:example/app:phase-compare")
	if compare.Title != "Phase duration" || compare.Current != "Slowest: 2 hours (Task (In progress → Completed))" ||
		!slices.Equal(compare.Labels, []string{
			"Unit (In progress → Submitted)", "Unit (Submitted → Approved)",
			"Unit (Submitted → Returned)", "Work item (In progress → Completed)",
			"Task (In progress → Completed)",
		}) {
		t.Errorf("phase compare chart = %+v", compare)
	}
	firstDetailAria := evalValue[string](t, ctx, `document.querySelector('#stats .stat-chart[data-chart-key="chart:example/app:phase:unit:started..submitted"] details.trend-details > summary')?.getAttribute('aria-label') || ''`)
	if firstDetailAria != "Data table: Time for Unit (In progress → Submitted) (chart:example/app:phase:unit:started..submitted)" {
		t.Errorf("first chart detail aria-label = %q", firstDetailAria)
	}
	tokenDetailAria := evalValue[string](t, ctx, `document.querySelector('#stats .stat-chart[data-chart-key="chart:example/app:tokens"] details.trend-details > summary')?.getAttribute('aria-label') || ''`)
	if tokenDetailAria != "Data table: Token usage by day (chart:example/app:tokens)" {
		t.Errorf("token chart detail aria-label = %q", tokenDetailAria)
	}

	chartDetailsKey := "chart:example/app:phase:unit:started..submitted"
	opened := evalValue[struct {
		Open bool       `json:"open"`
		Rows [][]string `json:"rows"`
		W    int        `json:"w"`
		H    int        `json:"h"`
		Key  string     `json:"key"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#stats details[data-key="chart:example/app:phase:unit:started..submitted"]');
		if (!details) return {};
		const summary = details.querySelector(':scope > summary');
		summary.click();
		summary.focus();
		const svg = details.closest('.stat-chart').querySelector('svg');
		const rect = svg ? svg.getBoundingClientRect() : { width: 0, height: 0 };
		return {
			open: details.open,
			rows: Array.from(details.querySelectorAll('tbody tr')).map((tr) =>
				Array.from(tr.children).map((td) => td.textContent || '')),
			w: Math.round(rect.width),
			h: Math.round(rect.height),
			key: details.dataset.key || '',
		};
	})()`)
	wantRows := [][]string{
		{"2026-12-15", "55 minutes", "3300", "2"},
		{"2026-12-16", "1 hour", "3600", "2"},
	}
	if !opened.Open || opened.Key != chartDetailsKey || opened.W <= 0 || opened.H <= 0 ||
		!slices.EqualFunc(opened.Rows, wantRows, slices.Equal) {
		t.Errorf("opened chart details = %+v", opened)
	}

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("failed to set narrow viewport: %v", err)
	}
	narrow := evalValue[struct {
		ScrollWidth int `json:"scrollWidth"`
		InnerWidth  int `json:"innerWidth"`
	}](t, ctx, `({
		scrollWidth: document.documentElement.scrollWidth,
		innerWidth: window.innerWidth,
	})`)
	if narrow.InnerWidth != 360 || narrow.ScrollWidth > narrow.InnerWidth {
		t.Errorf("narrow stats viewport = %+v, want scrollWidth <= 360", narrow)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageTrendsOpenRefreshPersistence checks that the counting method and
// chart Data tables stay open with focus and scroll across refresh, unchanged
// content does not rebuild, and refreshed chart values update.
func TestHomepageTrendsOpenRefreshPersistence(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(600, 250)); err != nil {
		t.Fatalf("failed to set viewport: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal(sample(t, "walkthrough"), &data); err != nil {
		t.Fatalf("parse walkthrough sample: %v", err)
	}
	renderValue(t, ctx, data, "example/app")

	methodKey := "stats-method:example/app"
	tokenChartKey := "chart:example/app:tokens"
	ciChartKey := "chart:example/app:ci"
	before := evalValue[struct {
		MethodOpen  bool    `json:"methodOpen"`
		MethodKey   string  `json:"methodKey"`
		MethodRef   bool    `json:"methodRef"`
		ChartOpen   bool    `json:"chartOpen"`
		CiOpen      bool    `json:"ciOpen"`
		ChartFocus  string  `json:"chartFocus"`
		ActiveFocus string  `json:"activeFocus"`
		ScrollY     float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const ci = document.querySelector('#stats details[data-key="chart:example/app:ci"]');
		if (!method || !token || !ci) return {};
		window.__methodDetails = method;
		window.__tokenDetails = token;
		window.__ciDetails = ci;
		const methodSummary = method.querySelector(':scope > summary');
		methodSummary.click();
		const tokenSummary = token.querySelector(':scope > summary');
		tokenSummary.click();
		tokenSummary.focus();
		ci.querySelector(':scope > summary').click();
		window.scrollTo(0, 160);
		return {
			methodOpen: method.open,
			methodKey: method.dataset.key || '',
			methodRef: Boolean(method),
			chartOpen: token.open,
			ciOpen: ci.open,
			chartFocus: token.dataset.key || '',
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '')
				: '',
			scrollY: window.scrollY,
		};
	})()`)
	if !before.MethodOpen || before.MethodKey != methodKey || !before.MethodRef ||
		!before.ChartOpen || !before.CiOpen || before.ChartFocus != tokenChartKey ||
		before.ActiveFocus != tokenChartKey || before.ScrollY <= 0 {
		t.Fatalf("initial stats open/focus/scroll = %+v", before)
	}

	renderValue(t, ctx, data, "example/app")
	unchanged := evalValue[struct {
		SameMethod bool    `json:"sameMethod"`
		SameToken  bool    `json:"sameToken"`
		SameCi     bool    `json:"sameCi"`
		Open       bool    `json:"open"`
		CiOpen     bool    `json:"ciOpen"`
		Focus      string  `json:"focus"`
		ScrollY    float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const ci = document.querySelector('#stats details[data-key="chart:example/app:ci"]');
		return {
			sameMethod: method === window.__methodDetails,
			sameToken: token === window.__tokenDetails,
			sameCi: ci === window.__ciDetails,
			open: Boolean(token && token.open),
			ciOpen: Boolean(ci && ci.open),
			focus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			scrollY: window.scrollY,
		};
	})()`)
	if !unchanged.SameMethod || !unchanged.SameToken || !unchanged.SameCi ||
		!unchanged.Open || !unchanged.CiOpen || unchanged.Focus != tokenChartKey ||
		unchanged.ScrollY != before.ScrollY {
		t.Errorf("unchanged refresh rebuilt or lost statistics state: %+v", unchanged)
	}

	stats := data["stats"].([]any)
	entry := stats[0].(map[string]any)
	entry["tokens"].(map[string]any)["sum"] = float64(150000)
	trendPoints := entry["tokens"].(map[string]any)["trend"].([]any)
	lastPoint := trendPoints[len(trendPoints)-1].(map[string]any)
	lastPoint["sum"] = float64(7000)
	renderValue(t, ctx, data, "example/app")

	after := evalValue[struct {
		MethodOpen     bool     `json:"methodOpen"`
		MethodReplaced bool     `json:"methodReplaced"`
		ChartOpen      bool     `json:"chartOpen"`
		ChartReplaced  bool     `json:"chartReplaced"`
		CiOpen         bool     `json:"ciOpen"`
		CiReplaced     bool     `json:"ciReplaced"`
		ActiveFocus    string   `json:"activeFocus"`
		TokenCard      string   `json:"tokenCard"`
		TokenCurrent   string   `json:"tokenCurrent"`
		LastTokenValue string   `json:"lastTokenValue"`
		LastTableRow   []string `json:"lastTableRow"`
		ScrollY        float64  `json:"scrollY"`
		Usable         bool     `json:"usable"`
	}](t, ctx, `(() => {
		const method = document.querySelector('#stats details[data-key="stats-method:example/app"]');
		const token = document.querySelector('#stats details[data-key="chart:example/app:tokens"]');
		const ci = document.querySelector('#stats details[data-key="chart:example/app:ci"]');
		const tokenChart = document.querySelector('#stats .stat-chart[data-chart-key="chart:example/app:tokens"]');
		const svg = tokenChart ? tokenChart.querySelector('svg') : null;
		const points = tokenChart ? Array.from(tokenChart.querySelectorAll('[data-point]')) : [];
		const last = points.length ? points[points.length - 1] : null;
		const card = document.querySelector('#stats [data-card="tokens"]');
		const rows = token ? Array.from(token.querySelectorAll('tbody tr')) : [];
		const lastRow = rows.length
			? Array.from(rows[rows.length - 1].children).map((td) => td.textContent || '')
			: [];
		const rect = svg ? svg.getBoundingClientRect() : { width: 0, height: 0 };
		return {
			methodOpen: Boolean(method && method.open),
			methodReplaced: method !== window.__methodDetails,
			chartOpen: Boolean(token && token.open),
			chartReplaced: token !== window.__tokenDetails,
			ciOpen: Boolean(ci && ci.open),
			ciReplaced: ci !== window.__ciDetails,
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || '') : '',
			tokenCard: card ? (card.querySelector('.stat-value')?.textContent || '') : '',
			tokenCurrent: tokenChart ? (tokenChart.querySelector('.chart-current')?.textContent || '') : '',
			lastTokenValue: last ? (last.dataset.value || '') : '',
			lastTableRow: lastRow,
			scrollY: window.scrollY,
			usable: rect.width > 0 && rect.height > 0,
		};
	})()`)
	if after.TokenCard != "150K tokens" || after.TokenCurrent != "Latest: 7K tokens (exact 7,000)" ||
		after.LastTokenValue != "7000" {
		t.Errorf("refreshed token card/current/chart = %q / %q / %q", after.TokenCard, after.TokenCurrent, after.LastTokenValue)
	}
	if !slices.Equal(after.LastTableRow, []string{"2026-12-17", "7,000", "5,000", "2,000", "3,000", "0"}) {
		t.Errorf("refreshed token table last row = %v", after.LastTableRow)
	}
	if after.MethodReplaced || after.ChartReplaced || after.CiReplaced {
		t.Errorf("statistics details were replaced instead of patched in place: method=%v token=%v ci=%v",
			after.MethodReplaced, after.ChartReplaced, after.CiReplaced)
	}
	if !after.MethodOpen || !after.ChartOpen || !after.CiOpen {
		t.Errorf("details closed after refresh: method=%v token=%v ci=%v", after.MethodOpen, after.ChartOpen, after.CiOpen)
	}
	if after.ActiveFocus != tokenChartKey {
		t.Errorf("focus after refresh = %q, want %q", after.ActiveFocus, tokenChartKey)
	}
	if after.ScrollY != before.ScrollY {
		t.Errorf("scrollY after refresh = %v, want %v", after.ScrollY, before.ScrollY)
	}
	if !after.Usable {
		t.Error("token chart is not usable after refresh")
	}
	if got := attrValues(t, ctx, `#stats details[data-key="`+ciChartKey+`"]`, "key"); !slices.Equal(got, []string{ciChartKey}) {
		t.Errorf("CI details key = %v", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageSessionsHealthGroupingAndPredicate checks the flagged predicate,
// healthy details grouping, note-only-healthy state and refresh persistence.
func TestHomepageSessionsHealthGroupingAndPredicate(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	const at = "2026-12-17T09:30:00+08:00"
	wait := homepageLowerWait(31, "example/app", "2026-12-17T09:45:00+08:00")
	flaggedWait := homepageLowerSession("flagged-wait", []any{}, []any{}, []any{wait}, at, at, false)
	flaggedReturned := homepageLowerSession(
		"flagged-returned", []any{}, []any{homepageLowerProjectUnit("example/app", 1, "Returned")},
		[]any{}, at, at, false,
	)
	flaggedOff := homepageLowerSession("flagged-off", []any{}, []any{}, []any{}, nil, at, true)
	flaggedUnboarded := homepageLowerSession(
		"flagged-unboarded", []any{homepageLowerProjectUnit("example/app", 2, "Unboarded")}, []any{},
		[]any{}, at, at, false,
	)
	healthyBusy := homepageLowerSession(
		"healthy-busy", []any{homepageLowerProjectUnit("example/app", 3, "In progress")}, []any{},
		[]any{}, at, at, false,
	)
	healthyOtherWarn := homepageLowerSession(
		"healthy-other-warn", []any{}, []any{homepageLowerProjectUnit("example/web", 4, "Returned")},
		[]any{}, at, at, false,
	)
	data := homepageLowerData()
	data["projects"] = []any{"example/app", "example/web"}
	data["sessions"] = []any{
		healthyBusy, flaggedWait, healthyOtherWarn, flaggedReturned, flaggedOff, flaggedUnboarded,
	}

	renderValue(t, ctx, data, "example/app")
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{
		"flagged-wait", "flagged-returned", "flagged-off", "flagged-unboarded",
	}) {
		t.Errorf("flagged sessions = %v", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "name"); !slices.Equal(got, []string{
		"healthy-busy", "healthy-other-warn",
	}) {
		t.Errorf("healthy sessions = %v", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "sessionHealth"); !slices.Equal(got, []string{"flagged", "flagged", "flagged", "flagged"}) {
		t.Errorf("flagged health attrs = %v", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-healthy-grid article.session-card", "sessionHealth"); !slices.Equal(got, []string{"healthy", "healthy"}) {
		t.Errorf("healthy health attrs = %v", got)
	}
	if got := queryText(t, ctx, `#sessions details[data-key="sessions-healthy"] > summary`); got != "Healthy sessions (2)" {
		t.Errorf("healthy summary = %q, want Healthy sessions (2)", got)
	}
	if got := evalValue[string](t, ctx, `document.querySelector('#sessions details[data-key="sessions-healthy"] > summary').dataset.focusKey || ""`); got != "sessions-healthy" {
		t.Errorf("healthy summary focus key = %q, want sessions-healthy", got)
	}
	if got := evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const card = document.querySelector('#sessions article[data-name="healthy-busy"]');
		return Boolean(details && !details.open && card && !card.checkVisibility());
	})()`); !got {
		t.Error("healthy sessions should start collapsed and hidden")
	}
	if got := countNodes(t, ctx, "#sessions .sessions-healthy-note"); got != 0 {
		t.Errorf("healthy note with flagged sessions = %d, want 0", got)
	}
	if got := queryText(t, ctx, `#overview [data-overview-key="sessions-flagged"] .overview-count`); got != "4" {
		t.Errorf("overview Sessions flagged = %q, want 4", got)
	}

	before := evalValue[bool](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		if (!details || !summary) return false;
		details.open = true;
		summary.focus();
		return details.open && document.activeElement === summary;
	})()`)
	if !before {
		t.Fatal("failed to open and focus healthy sessions summary")
	}
	healthyBusy["registered_at"] = "2026-12-15T09:00:00+08:00"
	extraHealthy := homepageLowerSession(
		"healthy-extra", []any{homepageLowerProjectUnit("example/app", 5, "Submitted")}, []any{},
		[]any{}, at, at, false,
	)
	data["sessions"] = append(data["sessions"].([]any), extraHealthy)
	renderValue(t, ctx, data, "example/app")
	after := evalValue[struct {
		Open        bool     `json:"open"`
		Summary     string   `json:"summary"`
		ActiveFocus string   `json:"activeFocus"`
		Names       []string `json:"names"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		return {
			open: Boolean(details && details.open),
			summary: summary ? (summary.textContent || "") : "",
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "")
				: "",
			names: Array.from(document.querySelectorAll('#sessions .sessions-healthy-grid article.session-card'))
				.map((el) => el.dataset.name || ""),
		};
	})()`)
	if !after.Open || after.Summary != "Healthy sessions (3)" || after.ActiveFocus != "sessions-healthy" {
		t.Errorf("healthy sessions after refresh = %+v", after)
	}
	if !slices.Equal(after.Names, []string{"healthy-busy", "healthy-other-warn", "healthy-extra"}) {
		t.Errorf("healthy sessions after refresh = %v", after.Names)
	}

	onlyHealthyCtx := openHomepageLowerPage(t, "UTC")
	onlyHealthy := homepageLowerData()
	onlyHealthy["sessions"] = []any{healthyBusy, healthyOtherWarn}
	renderValue(t, onlyHealthyCtx, onlyHealthy, "example/app")
	if got := countNodes(t, onlyHealthyCtx, "#sessions .sessions-flagged"); got != 0 {
		t.Errorf("only-healthy flagged grids = %d, want 0", got)
	}
	if got := queryText(t, onlyHealthyCtx, "#sessions .sessions-healthy-note"); got != "No sessions need attention." {
		t.Errorf("only-healthy note = %q", got)
	}
	onlyHealthyState := evalValue[struct {
		Note        bool `json:"note"`
		NoteVisible bool `json:"noteVisible"`
		Details     bool `json:"details"`
		Open        bool `json:"open"`
		Summary     bool `json:"summary"`
		Following   bool `json:"following"`
	}](t, onlyHealthyCtx, `(() => {
		const note = document.querySelector('#sessions .sessions-healthy-note');
		const details = document.querySelector('#sessions details[data-key="sessions-healthy"]');
		const summary = details ? details.querySelector(':scope > summary') : null;
		return {
			note: Boolean(note),
			noteVisible: Boolean(note && note.checkVisibility()),
			details: Boolean(details),
			open: Boolean(details && details.open),
			summary: Boolean(summary),
			following: Boolean(note && summary &&
				(note.compareDocumentPosition(summary) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0),
		};
	})()`)
	if !onlyHealthyState.Note || !onlyHealthyState.NoteVisible || !onlyHealthyState.Details ||
		onlyHealthyState.Open || !onlyHealthyState.Summary || !onlyHealthyState.Following {
		t.Errorf("only-healthy sessions state = %+v", onlyHealthyState)
	}
	if got := queryText(t, onlyHealthyCtx, `#overview [data-overview-key="sessions-flagged"] .overview-count`); got != "0" {
		t.Errorf("only-healthy overview Sessions flagged = %q, want 0", got)
	}

	onlyFlagged := homepageLowerData()
	onlyFlagged["sessions"] = []any{flaggedWait, flaggedReturned, flaggedOff}
	renderValue(t, ctx, onlyFlagged, "example/app")
	if got := countNodes(t, ctx, `#sessions details[data-key="sessions-healthy"]`); got != 0 {
		t.Errorf("only-flagged healthy details = %d, want 0", got)
	}
	if got := countNodes(t, ctx, "#sessions .sessions-healthy-note"); got != 0 {
		t.Errorf("only-flagged note = %d, want 0", got)
	}
	if got := attrValues(t, ctx, "#sessions .sessions-flagged article.session-card", "name"); !slices.Equal(got, []string{
		"flagged-wait", "flagged-returned", "flagged-off",
	}) {
		t.Errorf("only-flagged sessions = %v", got)
	}
	assertNoNullish(t, ctx)
}
