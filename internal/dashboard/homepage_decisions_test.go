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

func homepageDecisionTestEntry(id int, category, at string) map[string]any {
	source := "session"
	by := "architect"
	if category == "user" {
		source = "user"
		by = "architect-a"
	}
	return map[string]any{
		"project":             "example/app",
		"id":                  id,
		"category":            category,
		"source":              source,
		"question":            fmt.Sprintf("Decision %d?", id),
		"options":             []any{},
		"choice":              fmt.Sprintf("Choice %d", id),
		"reason":              "",
		"undo":                "",
		"by":                  by,
		"at":                  at,
		"corrected_at":        nil,
		"item":                nil,
		"dismiss_anomaly_ids": []any{},
	}
}

func clickDecisionFilter(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	if !evalValue[bool](t, ctx, selectorExpr(`(() => {
		const button = document.querySelector(%s);
		if (!button) return false;
		button.click();
		return true;
	})()`, selector)) {
		t.Fatalf("cannot click decision filter %s", selector)
	}
}

func selectorExpr(template, selector string) string {
	return fmt.Sprintf(template, jsLiteral(selector))
}

func clickDecisionSummary(t *testing.T, ctx context.Context, contextLabel, selector string) {
	t.Helper()
	if !evalValue[bool](t, ctx, selectorExpr(`(() => {
		const details = document.querySelector(%s);
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (!summary) return false;
		summary.click();
		return true;
	})()`, selector)) {
		t.Fatalf("cannot expand %s", contextLabel)
	}
}

type decisionFilterView struct {
	Pressed        []string `json:"pressed"`
	Hidden         []string `json:"hidden"`
	VisibleRows    []string `json:"visibleRows"`
	VisibleBatches int      `json:"visibleBatches"`
	FoldOpen       bool     `json:"foldOpen"`
	FoldHidden     bool     `json:"foldHidden"`
	Expanded       string   `json:"expanded"`
	BodyHidden     bool     `json:"bodyHidden"`
}

func readDecisionFilterView(t *testing.T, ctx context.Context) decisionFilterView {
	t.Helper()
	return evalValue[decisionFilterView](t, ctx, `(() => {
		const section = document.getElementById("decisions");
		if (!section) return {};
		const fold = section.querySelector("#decisions details.decision-dismissals-fold");
		const toggle = section.querySelector(".section-toggle");
		const body = document.getElementById("decisions-body");
		const summaryVisible = (summary) => {
			if (!summary || summary.getClientRects().length === 0) return false;
			let node = summary.parentElement ? summary.parentElement.parentElement : null;
			for (; node; node = node.parentElement) {
				if (node.hidden) return false;
				if (node.tagName === "DETAILS" && !node.open) return false;
			}
			return true;
		};
		return {
			pressed: Array.from(section.querySelectorAll(".decision-filter-button"))
				.map((button) => button.getAttribute("aria-pressed") || ""),
			hidden: Array.from(section.querySelectorAll("[data-decision-category]"))
				.filter((group) => group.hidden)
				.map((group) => group.dataset.decisionCategory || ""),
			visibleRows: Array.from(section.querySelectorAll("details.decision-row"))
				.filter((row) => summaryVisible(row.querySelector(":scope > summary")))
				.map((row) => row.dataset.id || ""),
			visibleBatches: Array.from(section.querySelectorAll("details.decision-batch"))
				.filter((batch) => summaryVisible(batch.querySelector(":scope > summary")))
				.length,
			foldOpen: Boolean(fold && fold.open),
			foldHidden: Boolean(fold && fold.hidden),
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: Boolean(body && body.hidden),
		};
	})()`)
}

// TestHomepageDecisionsCategoriesFiltersAndHeading checks the semantic heading
// count, category ordering, filter buttons and visibility, empty category None
// text and independent section state.
func TestHomepageDecisionsCategoriesFiltersAndHeading(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	at := "2026-12-17T06:00:00+08:00"
	agent2 := homepageDecisionTestEntry(2, "agent", "2026-12-17T09:00:00+08:00")
	user1 := homepageDecisionTestEntry(1, "user", "2026-12-17T08:00:00+08:00")
	agent3 := homepageDecisionTestEntry(3, "agent", "2026-12-17T07:00:00+08:00")
	dismissal4 := homepageDecisionTestEntry(4, "anomaly_dismissal", at)
	dismissal4["reason"] = "known upstream"
	dismissal4["dismiss_anomaly_ids"] = []any{41}
	dismissal5 := homepageDecisionTestEntry(5, "anomaly_dismissal", at)
	dismissal5["reason"] = "known upstream"
	dismissal5["dismiss_anomaly_ids"] = []any{42, 41}
	dismissal5["by"] = "service"
	data := homepageLowerData()
	data["decisions"] = []any{agent2, user1, agent3, dismissal4, dismissal5}
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (5 · 1 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (5 · 1 user)", got)
	}
	expandSection(t, ctx, "decisions")

	controls := evalValue[struct {
		Role    string `json:"role"`
		Label   string `json:"label"`
		Buttons []struct {
			Text      string  `json:"text"`
			Type      string  `json:"type"`
			Filter    string  `json:"filter"`
			Pressed   string  `json:"pressed"`
			FocusKey  string  `json:"focusKey"`
			Height    float64 `json:"height"`
			MinHeight string  `json:"minHeight"`
		} `json:"buttons"`
	}](t, ctx, `(() => {
		const group = document.querySelector("#decisions .decision-controls");
		if (!group) return {};
		return {
			role: group.getAttribute("role") || "",
			label: group.getAttribute("aria-label") || "",
			buttons: Array.from(group.querySelectorAll("button.decision-filter-button")).map((button) => {
				const rect = button.getBoundingClientRect();
				return {
					text: button.textContent || "",
					type: button.getAttribute("type") || "",
					filter: button.dataset.decisionFilter || "",
					pressed: button.getAttribute("aria-pressed") || "",
					focusKey: button.dataset.focusKey || "",
					height: rect.height,
					minHeight: getComputedStyle(button).minHeight,
				};
			}),
		};
	})()`)
	if controls.Role != "group" || controls.Label != "Decision categories" {
		t.Errorf("decision controls = role %q label %q", controls.Role, controls.Label)
	}
	wantFilters := []string{"all", "user", "agent", "anomaly_dismissal"}
	wantLabels := []string{"All", "User", "Agent", "Anomaly dismissals"}
	if len(controls.Buttons) != 4 {
		t.Fatalf("decision filter buttons = %d, want 4", len(controls.Buttons))
	}
	for i, button := range controls.Buttons {
		if button.Text != wantLabels[i] || button.Type != "button" || button.Filter != wantFilters[i] ||
			button.FocusKey != "decision-filter:"+wantFilters[i] ||
			(button.Pressed == "true") != (i == 0) || button.Height < 44 {
			t.Errorf("filter button %d = %+v", i, button)
		}
	}

	layout := evalValue[struct {
		Categories     []string `json:"categories"`
		UserHeading    string   `json:"userHeading"`
		AgentHeading   string   `json:"agentHeading"`
		FoldSummary    string   `json:"foldSummary"`
		FoldOpen       bool     `json:"foldOpen"`
		FoldKey        string   `json:"foldKey"`
		WallIDs        []string `json:"wallIDs"`
		DismissalIDs   []string `json:"dismissalIDs"`
		RowIDs         []string `json:"rowIDs"`
		CategoryLabels []string `json:"categoryLabels"`
		CategoryAttrs  []string `json:"categoryAttrs"`
	}](t, ctx, `(() => {
		const section = document.getElementById("decisions");
		const fold = section.querySelector('details.decision-dismissals-fold');
		return {
			categories: Array.from(section.querySelectorAll("[data-decision-category]"))
				.map((group) => group.dataset.decisionCategory || ""),
			userHeading: (section.querySelector('.decision-group[data-decision-category="user"] h3')?.textContent) || "",
			agentHeading: (section.querySelector('.decision-group[data-decision-category="agent"] h3')?.textContent) || "",
			foldSummary: (fold?.querySelector(":scope > summary")?.textContent) || "",
			foldOpen: Boolean(fold && fold.open),
			foldKey: fold ? (fold.dataset.key || "") : "",
			wallIDs: Array.from(section.querySelectorAll(".decision-group details.decision-row"))
				.map((row) => row.dataset.id || ""),
			dismissalIDs: Array.from(section.querySelectorAll("details.decision-dismissals-fold details.decision-row"))
				.map((row) => row.dataset.id || ""),
			rowIDs: Array.from(section.querySelectorAll("details.decision-row"))
				.map((row) => row.dataset.id || ""),
			categoryLabels: Array.from(section.querySelectorAll("details.decision-row .decision-category"))
				.map((node) => node.textContent || ""),
			categoryAttrs: Array.from(section.querySelectorAll("details.decision-row .decision-category"))
				.map((node) => node.dataset.category || ""),
		};
	})()`)
	if !slices.Equal(layout.Categories, []string{"user", "agent", "anomaly_dismissal"}) {
		t.Errorf("decision category containers = %v", layout.Categories)
	}
	if layout.UserHeading != "User decisions (1)" || layout.AgentHeading != "Agent decisions (2)" {
		t.Errorf("decision group headings = %q / %q", layout.UserHeading, layout.AgentHeading)
	}
	if layout.FoldSummary != "Anomaly dismissals: 2 decisions · 2 anomalies" || layout.FoldOpen ||
		layout.FoldKey != "decision-dismissals-fold" {
		t.Errorf("dismissals fold = summary %q open %v key %q", layout.FoldSummary, layout.FoldOpen, layout.FoldKey)
	}
	if !slices.Equal(layout.WallIDs, []string{"1", "2", "3"}) {
		t.Errorf("main decision wall ids = %v, want [1 2 3]", layout.WallIDs)
	}
	if !slices.Equal(layout.DismissalIDs, []string{"4", "5"}) {
		t.Errorf("dismissal decision ids = %v, want [4 5]", layout.DismissalIDs)
	}
	if !slices.Equal(layout.RowIDs, []string{"1", "2", "3", "4", "5"}) {
		t.Errorf("decision DOM order = %v, want [1 2 3 4 5]", layout.RowIDs)
	}
	if !slices.Equal(layout.CategoryLabels, []string{
		"User decision", "Agent decision", "Agent decision", "Anomaly dismissal", "Anomaly dismissal",
	}) || !slices.Equal(layout.CategoryAttrs, []string{
		"user", "agent", "agent", "anomaly_dismissal", "anomaly_dismissal",
	}) {
		t.Errorf("decision categories = %v / %v", layout.CategoryLabels, layout.CategoryAttrs)
	}

	sectionStateBefore := evalValue[string](t, ctx, `(() => {
		return Array.from(document.querySelectorAll("main > section")).map((section) => {
			const toggle = section.querySelector(":scope > h2 > .section-toggle");
			const body = section.querySelector(":scope > [data-section-body]");
			return section.id + ":" + (toggle ? (toggle.getAttribute("aria-expanded") || "") : "") +
				":" + (body ? String(body.hidden) : "");
		}).join("|");
	})()`)

	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"user\"]")
	view := readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"false", "true", "false", "false"}) ||
		!slices.Equal(view.Hidden, []string{"agent", "anomaly_dismissal"}) ||
		!slices.Equal(view.VisibleRows, []string{"1"}) || view.Expanded != "true" || view.BodyHidden {
		t.Errorf("user filter view = %+v", view)
	}

	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"agent\"]")
	view = readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"false", "false", "true", "false"}) ||
		!slices.Equal(view.Hidden, []string{"user", "anomaly_dismissal"}) ||
		!slices.Equal(view.VisibleRows, []string{"2", "3"}) {
		t.Errorf("agent filter view = %+v", view)
	}

	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"anomaly_dismissal\"]")
	view = readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"false", "false", "false", "true"}) ||
		!slices.Equal(view.Hidden, []string{"user", "agent"}) ||
		len(view.VisibleRows) != 0 || view.VisibleBatches != 1 || !view.FoldOpen || view.FoldHidden {
		t.Errorf("anomaly dismissal filter view = %+v", view)
	}

	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"all\"]")
	view = readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"true", "false", "false", "false"}) ||
		len(view.Hidden) != 0 || !slices.Equal(view.VisibleRows, []string{"1", "2", "3"}) || view.FoldHidden {
		t.Errorf("all filter view = %+v", view)
	}
	sectionStateAfter := evalValue[string](t, ctx, `(() => {
		return Array.from(document.querySelectorAll("main > section")).map((section) => {
			const toggle = section.querySelector(":scope > h2 > .section-toggle");
			const body = section.querySelector(":scope > [data-section-body]");
			return section.id + ":" + (toggle ? (toggle.getAttribute("aria-expanded") || "") : "") +
				":" + (body ? String(body.hidden) : "");
		}).join("|");
	})()`)
	if sectionStateAfter != sectionStateBefore {
		t.Errorf("decision filter changed other section state: %q, want %q", sectionStateAfter, sectionStateBefore)
	}

	emptyUserData := homepageLowerData()
	emptyUserData["decisions"] = []any{homepageDecisionTestEntry(8, "agent", "2026-12-17T09:00:00+08:00")}
	renderValue(t, ctx, emptyUserData, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (1 · 0 user)" {
		t.Errorf("agent-only Decisions heading = %q, want Decisions (1 · 0 user)", got)
	}
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"user\"]")
	view = readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Hidden, []string{"agent", "anomaly_dismissal"}) || len(view.VisibleRows) != 0 {
		t.Errorf("empty user filter view = %+v", view)
	}
	if got := queryText(t, ctx, "#decisions .decision-group[data-decision-category=\"user\"] .decision-none"); got != "None" {
		t.Errorf("empty user group = %q, want None", got)
	}
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"anomaly_dismissal\"]")
	view = readDecisionFilterView(t, ctx)
	if !view.FoldOpen || view.FoldHidden || len(view.VisibleRows) != 0 {
		t.Errorf("empty anomaly dismissal filter view = %+v", view)
	}
	if got := queryText(t, ctx, "#decisions details.decision-dismissals-fold .decision-none"); got != "None" {
		t.Errorf("empty anomaly dismissals group = %q, want None", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsLegacyFallbackAndZero checks old payloads without
// category fall back to source and zero decisions keep the plain None state.
func TestHomepageDecisionsLegacyFallbackAndZero(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	legacyAgent := homepageDecisionTestEntry(20, "agent", "2026-12-17T09:00:00+08:00")
	delete(legacyAgent, "category")
	legacyAgent["source"] = "session"
	legacyUser := homepageDecisionTestEntry(21, "user", "2026-12-17T08:00:00+08:00")
	delete(legacyUser, "category")
	legacyUser["source"] = "user"
	legacyMissing := homepageDecisionTestEntry(22, "agent", "2026-12-17T07:00:00+08:00")
	delete(legacyMissing, "category")
	legacyMissing["source"] = nil
	explicitAgent := homepageDecisionTestEntry(23, "agent", "2026-12-17T06:00:00+08:00")
	explicitAgent["source"] = "user"
	data := homepageLowerData()
	data["decisions"] = []any{legacyAgent, legacyUser, legacyMissing, explicitAgent}
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (4 · 1 user)" {
		t.Errorf("legacy Decisions heading = %q, want Decisions (4 · 1 user)", got)
	}
	expandSection(t, ctx, "decisions")
	if got := attrValues(t, ctx, "#decisions details.decision-row", "id"); !slices.Equal(got, []string{"21", "20", "22", "23"}) {
		t.Errorf("legacy decision order = %v, want [21 20 22 23]", got)
	}
	if got := queryText(t, ctx, "#decisions .decision-group[data-decision-category=\"user\"] h3"); got != "User decisions (1)" {
		t.Errorf("legacy user group heading = %q", got)
	}
	if got := queryText(t, ctx, "#decisions .decision-group[data-decision-category=\"agent\"] h3"); got != "Agent decisions (3)" {
		t.Errorf("legacy agent group heading = %q", got)
	}
	if got := attrValues(t, ctx, "#decisions details.decision-row .decision-category", "category"); !slices.Equal(got, []string{
		"user", "agent", "agent", "agent",
	}) {
		t.Errorf("legacy decision categories = %v", got)
	}
	if got := queryText(t, ctx, `#decisions details[data-id="23"] .decision-category`); got != "Agent decision" {
		t.Errorf("explicit agent category = %q, want Agent decision", got)
	}

	empty := homepageLowerData()
	renderValue(t, ctx, empty, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (0)" {
		t.Errorf("empty Decisions heading = %q, want Decisions (0)", got)
	}
	if got := countNodes(t, ctx, "#decisions .decision-controls"); got != 0 {
		t.Errorf("empty Decisions filter controls = %d, want 0", got)
	}
	if got := queryText(t, ctx, "#decisions [data-empty]"); got != "None" {
		t.Errorf("empty Decisions placeholder = %q, want None", got)
	}
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsBatchesAndDetails checks dismissal batching, ordering,
// stable keys, single rows and supplementary detail fields.
func TestHomepageDecisionsBatchesAndDetails(t *testing.T) {
	t.Parallel()
	ctx := openHomepageLowerPage(t, "UTC")
	atKnown := "2026-12-17T08:00:00+08:00"
	atOlder := "2026-12-17T07:00:00+08:00"
	user := homepageDecisionTestEntry(1, "user", "2026-12-17T10:00:00+08:00")
	agent := homepageDecisionTestEntry(2, "agent", "2026-12-17T09:10:00+08:00")
	singleTime := homepageDecisionTestEntry(12, "anomaly_dismissal", "2026-12-17T09:00:00+08:00")
	singleTime["reason"] = "known upstream"
	singleTime["dismiss_anomaly_ids"] = []any{44}
	row11 := homepageDecisionTestEntry(11, "anomaly_dismissal", atKnown)
	row11["reason"] = "known upstream"
	row11["options"] = []any{"Only option"}
	row11["dismiss_anomaly_ids"] = []any{42, 43}
	row11["by"] = "service"
	row11["item"] = homepageLowerItem(17, "unit", "Statistics trend chart", "example/app#17", "In progress")
	row10 := homepageDecisionTestEntry(10, "anomaly_dismissal", atKnown)
	row10["reason"] = "known upstream"
	row10["question"] = "Why dismiss anomaly 41?"
	row10["choice"] = "Dismiss anomaly 41"
	row10["options"] = []any{"Ignore", "Keep"}
	row10["undo"] = "Reopen anomaly 41"
	row10["dismiss_anomaly_ids"] = []any{41, 42}
	row10["by"] = "architect"
	singleReason := homepageDecisionTestEntry(13, "anomaly_dismissal", atKnown)
	singleReason["reason"] = "other reason"
	singleReason["dismiss_anomaly_ids"] = []any{45}
	olderFirst := homepageDecisionTestEntry(15, "anomaly_dismissal", atOlder)
	olderFirst["reason"] = "older"
	olderFirst["dismiss_anomaly_ids"] = []any{47, 48}
	olderSecond := homepageDecisionTestEntry(14, "anomaly_dismissal", atOlder)
	olderSecond["reason"] = "older"
	olderSecond["dismiss_anomaly_ids"] = []any{46, 47}
	data := homepageLowerData()
	data["decisions"] = []any{user, agent, singleTime, row11, row10, singleReason, olderFirst, olderSecond}
	renderValue(t, ctx, data, "example/app")
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (8 · 1 user)" {
		t.Errorf("Decisions heading = %q, want Decisions (8 · 1 user)", got)
	}
	expandSection(t, ctx, "decisions")

	fold := `#decisions details[data-key="decision-dismissals-fold"]`
	if got := queryText(t, ctx, fold+" > summary"); got != "Anomaly dismissals: 6 decisions · 8 anomalies" {
		t.Errorf("dismissals fold summary = %q", got)
	}
	if got := evalValue[bool](t, ctx, `document.querySelector('`+fold+`').open`); got {
		t.Fatal("dismissals fold should start collapsed")
	}
	clickDecisionSummary(t, ctx, "dismissals fold", fold)
	if got := evalValue[bool](t, ctx, `document.querySelector('`+fold+`').open`); !got {
		t.Fatal("dismissals fold did not open on summary click")
	}
	if got := attrValues(t, ctx, "#decisions details.decision-batch", "key"); !slices.Equal(got, []string{
		"decision-batch:10,11", "decision-batch:14,15",
	}) {
		t.Errorf("decision batches = %v, want [decision-batch:10,11 decision-batch:14,15]", got)
	}
	if got := attrValues(t, ctx, "#decisions details.decision-dismissals-fold details.decision-row", "id"); !slices.Equal(got, []string{
		"12", "11", "10", "13", "15", "14",
	}) {
		t.Errorf("dismissal row order = %v, want [12 11 10 13 15 14]", got)
	}
	singles := evalValue[[]string](t, ctx, `Array.from(
		document.querySelectorAll("#decisions .decision-dismissals-body > details.decision-row")
	).map((row) => (row.dataset.id || "") + ":" + String(row.closest("details.decision-batch") === null))`)
	if !slices.Equal(singles, []string{"12:true", "13:true"}) {
		t.Errorf("single dismissal rows = %v, want [12:true 13:true]", singles)
	}

	knownBatch := `#decisions details[data-key="decision-batch:10,11"]`
	olderBatch := `#decisions details[data-key="decision-batch:14,15"]`
	if got := queryText(t, ctx, knownBatch+" > summary"); got != "2 decisions · 3 anomalies · known upstream · 2026-12-17 00:00:00 UTC+00:00" {
		t.Errorf("known upstream batch summary = %q", got)
	}
	if got := queryText(t, ctx, olderBatch+" > summary"); got != "2 decisions · 3 anomalies · older · 2026-12-16 23:00:00 UTC+00:00" {
		t.Errorf("older batch summary = %q", got)
	}
	for _, selector := range []string{knownBatch, olderBatch} {
		if got := evalValue[bool](t, ctx, `document.querySelector(`+jsLiteral(selector)+`).open`); got {
			t.Errorf("batch %s should start collapsed", selector)
		}
	}
	clickDecisionSummary(t, ctx, "known upstream batch", knownBatch)
	if got := attrValues(t, ctx, knownBatch+" details.decision-row", "id"); !slices.Equal(got, []string{"11", "10"}) {
		t.Errorf("batch row order = %v, want interface order [11 10]", got)
	}
	if got := attrValues(t, ctx, knownBatch+" details.decision-row", "key"); !slices.Equal(got, []string{
		"decision:example/app:11", "decision:example/app:10",
	}) {
		t.Errorf("batch row keys = %v", got)
	}
	if got := attrValues(t, ctx, knownBatch+" details.decision-row", "project"); !slices.Equal(got, []string{
		"example/app", "example/app",
	}) {
		t.Errorf("batch row projects = %v", got)
	}

	row11Summary := knownBatch + ` details[data-key="decision:example/app:11"] > summary`
	for _, want := range []string{
		"Decision 11?", "Choice 11", "source session", "decided by Agent",
		"recorded by service", "2026-12-17 00:00:00 UTC+00:00", "Anomaly dismissal",
	} {
		assertContains(t, queryText(t, ctx, row11Summary), want, "dismissal row 11 summary")
	}
	row11Item := queryText(t, ctx, knownBatch+` details[data-key="decision:example/app:11"] .item-field`)
	for _, want := range []string{"Unit 17", "Statistics trend chart", "#17"} {
		assertContains(t, row11Item, want, "dismissal row 11 item")
	}
	assertNotContains(t, row11Item, "example/app#17", "dismissal row 11 single-project dedupe")
	if got := evalValue[string](t, ctx, `document.querySelector(`+jsLiteral(knownBatch+` details[data-key="decision:example/app:11"] .item-field .item-issue`)+`).getAttribute("title") || ""`); got != "example/app#17" {
		t.Errorf("dismissal row 11 item issue title = %q, want example/app#17", got)
	}

	clickDecisionSummary(t, ctx, "row 11", knownBatch+` details[data-key="decision:example/app:11"]`)
	clickDecisionSummary(t, ctx, "row 10", knownBatch+` details[data-key="decision:example/app:10"]`)
	checkLabels := func(selector string, want []string) {
		t.Helper()
		if got := attrTexts(t, ctx, selector+" dt"); !slices.Equal(got, want) {
			t.Errorf("%s labels = %v, want %v", selector, got, want)
		}
	}
	checkText := func(selector, want string) {
		t.Helper()
		if got := queryText(t, ctx, selector); got != want {
			t.Errorf("%s = %q, want %q", selector, got, want)
		}
	}
	row11Selector := knownBatch + ` details[data-key="decision:example/app:11"]`
	row10Selector := knownBatch + ` details[data-key="decision:example/app:10"]`
	checkLabels(row11Selector, []string{"Options", "Reason", "How to undo", "Item"})
	if got := attrTexts(t, ctx, row11Selector+" .options li"); !slices.Equal(got, []string{"Only option"}) {
		t.Errorf("row 11 options = %v", got)
	}
	checkText(row11Selector+" .reason", "known upstream")
	checkText(row11Selector+" .undo", "None")
	checkLabels(row10Selector, []string{"Options", "Reason", "How to undo", "Item"})
	if got := attrTexts(t, ctx, row10Selector+" .options li"); !slices.Equal(got, []string{"Ignore", "Keep"}) {
		t.Errorf("row 10 options = %v", got)
	}
	checkText(row10Selector+" .reason", "known upstream")
	checkText(row10Selector+" .undo", "Reopen anomaly 41")
	for _, selector := range []string{row11Selector + " dl", row10Selector + " dl"} {
		dl := queryText(t, ctx, selector)
		for _, unwanted := range []string{"Question", "Choice", "Decided by", "Recorded by"} {
			assertNotContains(t, dl, unwanted, selector)
		}
	}

	userRow := `#decisions details[data-key="decision:example/app:1"]`
	clickDecisionSummary(t, ctx, "user decision 1", userRow)
	checkLabels(userRow, []string{"Item"})
	userText := queryText(t, ctx, userRow+" dl")
	for _, unwanted := range []string{"Options", "Reason", "How to undo"} {
		assertNotContains(t, userText, unwanted, "user decision 1 details")
	}
	agentRow := `#decisions details[data-key="decision:example/app:2"]`
	clickDecisionSummary(t, ctx, "agent decision 2", agentRow)
	checkLabels(agentRow, []string{"Options", "Reason", "How to undo", "Item"})
	checkText(agentRow+" .options-wrap", "No options")
	checkText(agentRow+" .reason", "None")
	checkText(agentRow+" .undo", "None")
	assertNoNullish(t, ctx)
}

// TestHomepageDecisionsRefreshKeepsFilterAndDetails checks filter selection,
// open batches and rows and keyboard focus survive a timed refresh while
// clicking controls sends no new request.
func TestHomepageDecisionsRefreshKeepsFilterAndDetails(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	decisionDoc := func(question string) map[string]any {
		user := homepageDecisionTestEntry(1, "user", "2026-12-17T08:00:00+08:00")
		agent := homepageDecisionTestEntry(2, "agent", "2026-12-17T07:00:00+08:00")
		row10 := homepageDecisionTestEntry(10, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
		row10["reason"] = "known upstream"
		row10["question"] = question
		row10["dismiss_anomaly_ids"] = []any{41, 42}
		row11 := homepageDecisionTestEntry(11, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
		row11["reason"] = "known upstream"
		row11["dismiss_anomaly_ids"] = []any{42, 43}
		doc := homepageLowerData()
		doc["decisions"] = []any{user, agent, row10, row11}
		return doc
	}
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, decisionDoc("Initial dismissal question?")))
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	beforeRequests := appFetch(t, ctx)
	expandSection(t, ctx, "decisions")
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"anomaly_dismissal\"]")
	batch := `#decisions details[data-key="decision-batch:10,11"]`
	clickDecisionSummary(t, ctx, "dismissal batch", batch)
	clickDecisionSummary(t, ctx, "dismissal row 11", batch+` details[data-key="decision:example/app:11"]`)
	evalValue[bool](t, ctx, `(() => {
		const summary = document.querySelector('#decisions details[data-key="decision:example/app:11"] > summary');
		if (!summary) return false;
		summary.focus();
		return true;
	})()`)
	settleAppFrames(t, ctx)
	if after := appFetch(t, ctx); after.Count != beforeRequests.Count {
		t.Fatalf("clicking decision controls made a new fetch: count %d -> %d", beforeRequests.Count, after.Count)
	}

	beforeSettled := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, decisionDoc("Refreshed dismissal question?")))
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)

	view := readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"false", "false", "false", "true"}) ||
		!slices.Equal(view.Hidden, []string{"user", "agent"}) ||
		!view.FoldOpen || view.FoldHidden {
		t.Errorf("refreshed filter view = %+v", view)
	}
	refreshed := evalValue[struct {
		BatchOpen   bool   `json:"batchOpen"`
		RowOpen     bool   `json:"rowOpen"`
		ActiveFocus string `json:"activeFocus"`
		Question    string `json:"question"`
		Expanded    string `json:"expanded"`
		BodyHidden  bool   `json:"bodyHidden"`
	}](t, ctx, `(() => {
		const batch = document.querySelector('#decisions details[data-key="decision-batch:10,11"]');
		const row = document.querySelector('#decisions details[data-key="decision:example/app:11"]');
		const row10 = document.querySelector('#decisions details[data-key="decision:example/app:10"]');
		const question = row10 ? row10.querySelector(".decision-question") : null;
		const toggle = document.querySelector("#decisions .section-toggle");
		const body = document.getElementById("decisions-body");
		return {
			batchOpen: Boolean(batch && batch.open),
			rowOpen: Boolean(row && row.open),
			activeFocus: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			question: question ? (question.textContent || "") : "",
			expanded: toggle ? (toggle.getAttribute("aria-expanded") || "") : "",
			bodyHidden: Boolean(body && body.hidden),
		};
	})()`)
	if !refreshed.BatchOpen || !refreshed.RowOpen {
		t.Errorf("refresh lost open details: %+v", refreshed)
	}
	if refreshed.ActiveFocus != "decision:example/app:11" {
		t.Errorf("focus after refresh = %q, want decision:example/app:11", refreshed.ActiveFocus)
	}
	if refreshed.Question != "Refreshed dismissal question?" {
		t.Errorf("refreshed decision question = %q", refreshed.Question)
	}
	if refreshed.Expanded != "true" || refreshed.BodyHidden {
		t.Errorf("Decisions section state after refresh = expanded %q hidden %v", refreshed.Expanded, refreshed.BodyHidden)
	}
	if after := appFetch(t, ctx); after.Count != beforeRequests.Count+1 {
		t.Errorf("refresh fetch count = %d, want %d", after.Count, beforeRequests.Count+1)
	}
	if got := queryText(t, ctx, "#decisions > h2"); got != "Decisions (4 · 1 user)" {
		t.Errorf("refreshed Decisions heading = %q, want Decisions (4 · 1 user)", got)
	}
}

// TestHomepageDecisionsDisplayFailureRollsBack checks a failed display restores
// the filter selection and expanded dismissal batch and rows.
func TestHomepageDecisionsDisplayFailureRollsBack(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPage(t, api, "/")
	first := waitAppRequest(t, api)
	doc := homepageLowerData()
	row10 := homepageDecisionTestEntry(10, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
	row10["reason"] = "known upstream"
	row10["question"] = "Original dismissal question?"
	row10["dismiss_anomaly_ids"] = []any{41, 42}
	row11 := homepageDecisionTestEntry(11, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
	row11["reason"] = "known upstream"
	row11["dismiss_anomaly_ids"] = []any{42, 43}
	doc["decisions"] = []any{
		homepageDecisionTestEntry(1, "user", "2026-12-17T08:00:00+08:00"),
		homepageDecisionTestEntry(2, "agent", "2026-12-17T07:00:00+08:00"),
		row10,
		row11,
	}
	replyApp(t, first, http.StatusOK, "application/json", marshalDocument(t, doc))
	waitAppState(t, ctx, "ok")
	settleAppFrames(t, ctx)
	expandSection(t, ctx, "decisions")
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"anomaly_dismissal\"]")
	batch := `#decisions details[data-key="decision-batch:10,11"]`
	clickDecisionSummary(t, ctx, "dismissal batch", batch)
	clickDecisionSummary(t, ctx, "dismissal row 11", batch+` details[data-key="decision:example/app:11"]`)
	before := appSectionContents(t, ctx)
	beforeStates := appSectionStates(t, ctx)
	beforeSettled := appFetch(t, ctx).Settled

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	installConsoleErrorCapture(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		window.__decisionsAppOrigGetElementById = document.getElementById.bind(document);
		document.getElementById = function (id) {
			if (id === "stats") {
				throw new Error("display failed after decisions");
			}
			return window.__decisionsAppOrigGetElementById(id);
		};
		return true;
	})()`)
	changed := homepageLowerData()
	changedRow10 := homepageDecisionTestEntry(10, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
	changedRow10["reason"] = "known upstream"
	changedRow10["question"] = "Changed question during failure?"
	changedRow10["dismiss_anomaly_ids"] = []any{41, 42}
	changedRow11 := homepageDecisionTestEntry(11, "anomaly_dismissal", "2026-12-17T06:00:00+08:00")
	changedRow11["reason"] = "known upstream"
	changedRow11["dismiss_anomaly_ids"] = []any{42, 43}
	changed["decisions"] = []any{changedRow10, changedRow11}
	replyApp(t, second, http.StatusOK, "application/json", marshalDocument(t, changed))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, beforeSettled)
	settleAppFrames(t, ctx)
	evalValue[bool](t, ctx, `(() => {
		document.getElementById = window.__decisionsAppOrigGetElementById;
		delete window.__decisionsAppOrigGetElementById;
		return true;
	})()`)
	restoreConsoleErrorCapture(t, ctx)

	after := appSectionContents(t, ctx)
	if len(after) != len(before) {
		t.Fatalf("section count after rollback = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if after[i].ID != before[i].ID || after[i].HTML != before[i].HTML || after[i].Hidden != before[i].Hidden {
			t.Errorf("section %s differs after display failure rollback", before[i].ID)
		}
	}
	if got := appSectionStates(t, ctx); !slices.Equal(got, beforeStates) {
		t.Errorf("section states after rollback = %+v, want %+v", got, beforeStates)
	}
	view := readDecisionFilterView(t, ctx)
	if !slices.Equal(view.Pressed, []string{"false", "false", "false", "true"}) ||
		!slices.Equal(view.Hidden, []string{"user", "agent"}) ||
		!view.FoldOpen || view.FoldHidden {
		t.Errorf("rollback filter view = %+v", view)
	}
	openState := evalValue[struct {
		BatchOpen bool `json:"batchOpen"`
		RowOpen   bool `json:"rowOpen"`
	}](t, ctx, `(() => {
		const batch = document.querySelector('#decisions details[data-key="decision-batch:10,11"]');
		const row = document.querySelector('#decisions details[data-key="decision:example/app:11"]');
		return { batchOpen: Boolean(batch && batch.open), rowOpen: Boolean(row && row.open) };
	})()`)
	if !openState.BatchOpen || !openState.RowOpen {
		t.Errorf("rollback open details = %+v", openState)
	}
	if got := queryText(t, ctx, `#decisions details[data-key="decision:example/app:10"] .decision-question`); got != "Original dismissal question?" {
		t.Errorf("rollback decision question = %q, want original", got)
	}
	errors := appConsoleErrors(t, ctx)
	if len(errors) == 0 || !strings.Contains(strings.Join(errors, "\n"), "display failed after decisions") {
		t.Errorf("console errors on display failure = %v", errors)
	}
}

// TestHomepageDecisionsNarrowLayoutAndEscaping checks decision controls and
// rows wrap at 360px and untrusted values stay literal text.
func TestHomepageDecisionsNarrowLayoutAndEscaping(t *testing.T) {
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
	user := homepageDecisionTestEntry(1, "user", "2026-12-17T09:00:00+08:00")
	user["question"] = evilScript
	user["choice"] = quoted
	user["options"] = []any{evilImg, quoted}
	user["reason"] = evilScript
	user["undo"] = evilImg
	user["by"] = quoted
	user["item"] = homepageLowerItem(17, "unit", quoted, evilImg, "In progress")
	first := homepageDecisionTestEntry(10, "anomaly_dismissal", "2026-12-17T08:00:00+08:00")
	first["question"] = quoted
	first["reason"] = evilImg
	first["dismiss_anomaly_ids"] = []any{41}
	second := homepageDecisionTestEntry(11, "anomaly_dismissal", "2026-12-17T08:00:00+08:00")
	second["question"] = evilScript
	second["reason"] = evilImg
	second["dismiss_anomaly_ids"] = []any{42}
	data := homepageLowerData()
	data["decisions"] = []any{user, first, second}
	renderValue(t, ctx, data, "example/app")
	expandSection(t, ctx, "decisions")
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"anomaly_dismissal\"]")
	clickDecisionSummary(t, ctx, "dismissal batch", `#decisions details.decision-batch`)
	clickDecisionFilter(t, ctx, "#decisions .decision-filter-button[data-decision-filter=\"all\"]")
	clickDecisionSummary(t, ctx, "user decision 1", `#decisions details[data-key="decision:example/app:1"]`)
	clickDecisionSummary(t, ctx, "dismissal row 10", `#decisions details[data-key="decision:example/app:10"]`)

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
	batchText := queryText(t, ctx, "#decisions details.decision-batch > summary")
	assertContains(t, batchText, evilImg, "dismissal batch summary")
	if n := countNodes(t, ctx, "#decisions a[href]"); n != 0 {
		t.Errorf("Decisions rendered %d anchors for malformed issue", n)
	}
	metrics := evalValue[struct {
		ScrollWidth int     `json:"scrollWidth"`
		InnerWidth  int     `json:"innerWidth"`
		ButtonRight float64 `json:"buttonRight"`
		ButtonMinH  float64 `json:"buttonMinH"`
	}](t, ctx, `(() => {
		const buttons = Array.from(document.querySelectorAll("#decisions .decision-filter-button"));
		const maxRight = buttons.reduce((value, button) => Math.max(value, button.getBoundingClientRect().right), 0);
		const minHeight = buttons.reduce((value, button) => Math.min(value, button.getBoundingClientRect().height), Infinity);
		return {
			scrollWidth: document.documentElement.scrollWidth,
			innerWidth: window.innerWidth,
			buttonRight: maxRight,
			buttonMinH: Number.isFinite(minHeight) ? minHeight : 0,
		};
	})()`)
	if metrics.InnerWidth != 360 {
		t.Errorf("viewport width = %d, want 360", metrics.InnerWidth)
	}
	if metrics.ScrollWidth > metrics.InnerWidth {
		t.Errorf("scrollWidth = %d, greater than viewport %d", metrics.ScrollWidth, metrics.InnerWidth)
	}
	if metrics.ButtonRight > float64(metrics.InnerWidth)+0.5 {
		t.Errorf("decision filter button right = %.1f, wider than viewport %d", metrics.ButtonRight, metrics.InnerWidth)
	}
	if metrics.ButtonMinH < 44 {
		t.Errorf("decision filter button height = %.1f, want at least 44", metrics.ButtonMinH)
	}
	assertNoNullish(t, ctx)
}
