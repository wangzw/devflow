package query

import (
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

type itemRefForm struct {
	name  string
	value string
}

func itemRefForms(targetID int64, issue int) []itemRefForm {
	return []itemRefForm{
		{name: "number", value: strconv.FormatInt(targetID, 10)},
		{name: "local-issue", value: "#" + strconv.Itoa(issue)},
		{name: "project-issue", value: appProject + "#" + strconv.Itoa(issue)},
	}
}

type referenceFixture struct {
	ids    []int64
	titles []string
}

func (f referenceFixture) issueFor(index int) int {
	return 5100 + index*10
}

func (f referenceFixture) formsFor(index int) []itemRefForm {
	return itemRefForms(f.ids[index], f.issueFor(index))
}

type referenceRow struct {
	site string
	run  func(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, f referenceFixture)
}

func createReferenceFixture(t *testing.T, s *testkit.FakeSession) referenceFixture {
	t.Helper()
	var items []map[string]any
	var titles []string
	targetSites := []struct {
		title string
		kind  string
	}{
		{"Show target 038", "unit"},
		{"Create parent target 038", "unit"},
		{"Create dependency target 038", "unit"},
		{"Update item target 038", "unit"},
		{"Update parent target 038", "task"},
		{"Add dependency target 038", "unit"},
		{"Remove dependency target 038", "unit"},
		{"Record target 038", "unit"},
		{"Decide target 038", "unit"},
		{"Raise target 038", "unit"},
		{"Reconcile target 038", "unit"},
	}
	for i, target := range targetSites {
		issue := 5100 + i*10
		items = append(items, map[string]any{"kind": target.kind, "title": target.title, "issue": issue})
		titles = append(titles, target.title)
	}
	formNames := []string{"number", "local-issue", "project-issue"}
	helperTitles := []string{
		"Update parent unit via ",
		"Add dependency waiter via ",
		"Remove dependency waiter via ",
	}
	for group, prefix := range helperTitles {
		for _, formName := range formNames {
			title := prefix + formName + " 038"
			item := map[string]any{"kind": "unit", "title": title}
			if group == 2 {
				item["depends_on"] = []map[string]any{
					{"on": "#5160", "until": "started", "blocks": "start", "reason": "Initial dependency"},
					{"on": "#5100", "until": "started", "blocks": "start", "reason": "Other dependency"},
				}
			}
			items = append(items, item)
			titles = append(titles, title)
		}
	}
	created := createItems(t, s, items)
	ids := make([]int64, len(created.Items))
	for i, item := range created.Items {
		ids[i] = item.ID
	}
	return referenceFixture{ids: ids, titles: titles}
}

func runItemReferences(t *testing.T, h *testkit.Harness) {
	architect := h.Session(appProject, "architect-038")
	fixture := createReferenceFixture(t, architect)
	rows := []referenceRow{
		{
			site: "ledger.show/item",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 0
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.show", map[string]any{"item": form.value}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out showItemResponse
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.show target", out)
					if out.Item.ID != f.ids[index] || out.Item.Title != f.titles[index] {
						t.Fatalf("ledger.show via %s item = %+v, want item %d", forms[i].name, out.Item, f.ids[index])
					}
				}
			},
		},
		{
			site: "ledger.create/parent",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 1
				forms := f.formsFor(index)
				items := make([]map[string]any, len(forms))
				for i, form := range forms {
					items[i] = map[string]any{
						"kind": "work-item", "title": "Create parent child via " + form.name + " 038", "parent": form.value,
					}
				}
				r := callOK(t, s, "ledger.create", map[string]any{"items": items})
				var out createResponse
				decodeResult(t, r, &out)
				requireLocalTimestamps(t, "ledger.create parent", out)
				if len(out.Items) != len(forms) {
					t.Fatalf("ledger.create parent returned %d items, want %d", len(out.Items), len(forms))
				}
				for i, item := range out.Items {
					if item.Kind != "work-item" {
						t.Fatalf("ledger.create parent %s kind = %q, want work-item", forms[i].name, item.Kind)
					}
					requireInt64Ptr(t, "ledger.create parent "+forms[i].name, item.Parent, f.ids[index])
				}
			},
		},
		{
			site: "ledger.create/depends_on[].on",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 2
				forms := f.formsFor(index)
				items := make([]map[string]any, len(forms))
				for i, form := range forms {
					items[i] = map[string]any{
						"kind": "unit", "title": "Create dependency waiter via " + form.name + " 038",
						"depends_on": []map[string]any{{
							"on": form.value, "until": "started", "blocks": "start",
							"reason": "Create dependency reason via " + form.name,
						}},
					}
				}
				created := createItems(t, s, items)
				show, _ := showItem(t, s, strconv.FormatInt(f.ids[index], 10))
				if len(show.Dependents) != len(forms) {
					t.Fatalf("dependency target dependents = %+v, want %d", show.Dependents, len(forms))
				}
				want := make(map[int64]string, len(forms))
				for _, item := range created.Items {
					want[item.ID] = item.Title
				}
				for _, dep := range show.Dependents {
					title, ok := want[dep.Item.ID]
					if !ok || dep.Until != "started" || dep.Blocks != "start" || dep.Met || dep.Item.Title != title {
						t.Fatalf("created dependency dependent = %+v, want created waiter", dep)
					}
					delete(want, dep.Item.ID)
				}
				if len(want) != 0 {
					t.Fatalf("dependency target missing dependents %v", want)
				}
			},
		},
		{
			site: "ledger.update/item",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 3
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.update", map[string]any{
						"item": form.value, "title": "Update item renamed via " + form.name + " 038",
					}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out listItemWire
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.update item", out)
					wantTitle := "Update item renamed via " + forms[i].name + " 038"
					if out.ID != f.ids[index] || out.Title != wantTitle {
						t.Fatalf("ledger.update item via %s = %+v, want item %d title %q", forms[i].name, out, f.ids[index], wantTitle)
					}
				}
			},
		},
		{
			site: "ledger.update/parent",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 4
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.update", map[string]any{
						"item": strconv.FormatInt(f.ids[11+i], 10), "parent": form.value,
					}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out listItemWire
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.update parent", out)
					if out.ID != f.ids[11+i] {
						t.Fatalf("ledger.update parent via %s item ID = %d, want %d", forms[i].name, out.ID, f.ids[11+i])
					}
					requireInt64Ptr(t, "ledger.update parent "+forms[i].name, out.Parent, f.ids[index])
				}
			},
		},
		{
			site: "ledger.update/add_dependencies[].on",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 5
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.update", map[string]any{
						"item": strconv.FormatInt(f.ids[14+i], 10),
						"add_dependencies": []map[string]any{{
							"on": form.value, "until": "started", "blocks": "start",
							"reason": "Add dependency reason via " + form.name,
						}},
					}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out listItemWire
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.update add_dependencies", out)
					if out.ID != f.ids[14+i] {
						t.Fatalf("ledger.update add_dependencies via %s item ID = %d, want %d", forms[i].name, out.ID, f.ids[14+i])
					}
				}
				show, _ := showItem(t, s, strconv.FormatInt(f.ids[index], 10))
				if len(show.Dependents) != len(forms) {
					t.Fatalf("add dependency target dependents = %+v, want %d", show.Dependents, len(forms))
				}
				want := make(map[int64]bool, len(forms))
				for i := range forms {
					want[f.ids[14+i]] = true
				}
				for _, dep := range show.Dependents {
					if !want[dep.Item.ID] || dep.Until != "started" || dep.Blocks != "start" || dep.Met {
						t.Fatalf("added dependency dependent = %+v, want added waiter", dep)
					}
					delete(want, dep.Item.ID)
				}
				if len(want) != 0 {
					t.Fatalf("add dependency target missing dependents %v", want)
				}
			},
		},
		{
			site: "ledger.update/remove_dependencies[].on",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 6
				targetID := f.ids[index]
				otherID := f.ids[0]
				waiters := []int64{f.ids[17], f.ids[18], f.ids[19]}
				before, _ := showItem(t, s, strconv.FormatInt(targetID, 10))
				if len(before.Dependents) != len(waiters) {
					t.Fatalf("dependency target dependents before removal = %+v, want %v", before.Dependents, waiters)
				}
				wantWaiters := make(map[int64]bool, len(waiters))
				for _, id := range waiters {
					wantWaiters[id] = true
				}
				for _, dep := range before.Dependents {
					if !wantWaiters[dep.Item.ID] || dep.Until != "started" || dep.Blocks != "start" || dep.Met {
						t.Fatalf("dependency target dependent before removal = %+v, want waiter in %v", dep, waiters)
					}
					delete(wantWaiters, dep.Item.ID)
				}
				if len(wantWaiters) != 0 {
					t.Fatalf("dependency target missing waiters before removal: %v", wantWaiters)
				}
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.update", map[string]any{
						"item":                strconv.FormatInt(f.ids[17+i], 10),
						"remove_dependencies": []map[string]any{{"on": form.value}},
					}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out listItemWire
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.update remove_dependencies", out)
					if out.ID != f.ids[17+i] {
						t.Fatalf("ledger.update remove_dependencies via %s item ID = %d, want %d", forms[i].name, out.ID, f.ids[17+i])
					}
				}
				show, _ := showItem(t, s, strconv.FormatInt(targetID, 10))
				if len(show.Dependents) != 0 {
					t.Fatalf("dependencies after removal = %+v, want none", show.Dependents)
				}
				for i := range forms {
					waiter, _ := showItem(t, s, strconv.FormatInt(f.ids[17+i], 10))
					if len(waiter.Dependencies) != 1 || waiter.Dependencies[0].On.ID != otherID ||
						waiter.Dependencies[0].Until != "started" || waiter.Dependencies[0].Blocks != "start" || waiter.Dependencies[0].Met {
						t.Fatalf("waiter %d dependencies after removal = %+v, want only dependency on %d",
							f.ids[17+i], waiter.Dependencies, otherID)
					}
				}
			},
		},
		{
			site: "ledger.record/items[]",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 7
				forms := f.formsFor(index)
				createItems(t, s, []map[string]any{
					{"kind": "work-item", "title": "Record target work item", "parent": strconv.FormatInt(f.ids[index], 10)},
				})
				calls := make([]toolCall, len(forms))
				for i, form := range forms {
					calls[i] = toolCall{s, "ledger.record", map[string]any{
						"items": []string{form.value}, "event": "replanned", "note": "Record note via " + form.name,
						"reason": "plan updated", "metrics": queryPlanMetrics(),
					}}
				}
				results := callOKConcurrent(t, calls...)
				for i, r := range results {
					var out recordResponse
					decodeResult(t, r, &out)
					requireLocalTimestamps(t, "ledger.record", out)
					if len(out.Records) != 1 {
						t.Fatalf("ledger.record via %s returned %d records, want 1", forms[i].name, len(out.Records))
					}
					rec := out.Records[0]
					if rec.Item.ID != f.ids[index] || rec.Event != "replanned" || rec.EventID == 0 || rec.Duplicate {
						t.Fatalf("ledger.record via %s = %+v, want replanned on item %d", forms[i].name, rec, f.ids[index])
					}
				}
			},
		},
		{
			site: "ledger.decide/item",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 8
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				questions := make([]string, len(forms))
				for i, form := range forms {
					questions[i] = "Decision question via " + form.name + " 038"
					calls[i] = toolCall{s, "ledger.decide", map[string]any{
						"item": form.value, "question": questions[i], "options": []string{"a", "b"},
						"choice": "a", "reason": "Chosen reason", "undo": "Undo action",
					}}
				}
				results := callOKConcurrent(t, calls...)
				ids := make(map[int64]string, len(forms))
				for i, r := range results {
					var out idResponse
					decodeResult(t, r, &out)
					if out.ID == 0 {
						t.Fatalf("ledger.decide via %s returned zero ID", forms[i].name)
					}
					ids[out.ID] = questions[i]
				}
				show, _ := showItem(t, s, strconv.FormatInt(f.ids[index], 10))
				if len(show.Decisions) != len(forms) {
					t.Fatalf("decisions for target = %+v, want %d", show.Decisions, len(forms))
				}
				for _, decision := range show.Decisions {
					question, ok := ids[decision.ID]
					if !ok || decision.Question != question {
						t.Fatalf("decision = %+v, want one of registered decisions %v", decision, ids)
					}
					delete(ids, decision.ID)
				}
				if len(ids) != 0 {
					t.Fatalf("missing decisions %v", ids)
				}
			},
		},
		{
			site: "ledger.raise/item",
			run: func(t *testing.T, _ *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 9
				forms := f.formsFor(index)
				calls := make([]toolCall, len(forms))
				questions := make([]string, len(forms))
				for i, form := range forms {
					questions[i] = "Pending question via " + form.name + " 038"
					calls[i] = toolCall{s, "ledger.raise", map[string]any{
						"item": form.value, "kind": "decision", "question": questions[i], "context": "Pending context",
						"options": []string{"yes", "no"}, "recommendation": "yes",
					}}
				}
				results := callOKConcurrent(t, calls...)
				ids := make(map[int64]string, len(forms))
				for i, r := range results {
					var out idResponse
					decodeResult(t, r, &out)
					if out.ID == 0 {
						t.Fatalf("ledger.raise via %s returned zero ID", forms[i].name)
					}
					ids[out.ID] = questions[i]
				}
				show, _ := showItem(t, s, strconv.FormatInt(f.ids[index], 10))
				if len(show.Pendings) != len(forms) {
					t.Fatalf("pendings for target = %+v, want %d", show.Pendings, len(forms))
				}
				for _, pending := range show.Pendings {
					question, ok := ids[pending.ID]
					if !ok || pending.Question != question || pending.Item == nil || pending.Item.ID != f.ids[index] {
						t.Fatalf("pending = %+v, want one of registered pendings %v", pending, ids)
					}
					delete(ids, pending.ID)
				}
				if len(ids) != 0 {
					t.Fatalf("missing pendings %v", ids)
				}
			},
		},
		{
			site: "reconcile.list/item",
			run: func(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, f referenceFixture) {
				const index = 10
				targetID := f.ids[index]
				otherID := f.ids[0]
				targetIssue := f.issueFor(index)
				otherIssue := f.issueFor(0)
				forms := f.formsFor(index)
				webSession := h.Session(webProject, "architect-038-web")
				webCreated := createItems(t, webSession, []map[string]any{
					{"kind": "unit", "title": "Web reconcile target 038", "issue": targetIssue},
				})
				webID := webCreated.Items[0].ID
				recordEvents(t, s, "approved", []int64{targetID}, nil)
				recordEvents(t, s, "approved", []int64{otherID}, nil)
				recordEvents(t, webSession, "approved", []int64{webID}, nil)
				h.Elapse(time.Minute)

				calls := make([]toolCall, 0, len(forms)+4)
				for _, form := range forms {
					calls = append(calls, toolCall{s, "reconcile.list", map[string]any{"item": form.value}})
				}
				calls = append(calls,
					toolCall{webSession, "reconcile.list", map[string]any{"item": appProject + "#" + strconv.Itoa(targetIssue)}},
					toolCall{s, "reconcile.list", nil},
					toolCall{s, "reconcile.list", map[string]any{"item": "#" + strconv.Itoa(otherIssue)}},
					toolCall{webSession, "reconcile.list", nil},
				)
				results := callOKConcurrent(t, calls...)
				var targetAnomalyID int64
				for i, form := range forms {
					var out reconcileListResponse
					decodeResult(t, results[i], &out)
					requireLocalTimestamps(t, "reconcile.list", out)
					if len(out.Anomalies) != 1 || out.Anomalies[0].Item == nil || out.Anomalies[0].Item.ID != targetID ||
						out.Anomalies[0].Kind != "previous-mismatch" {
						t.Fatalf("reconcile.list via %s anomalies = %+v, want only target item %d", form.name, out.Anomalies, targetID)
					}
					if targetAnomalyID == 0 {
						targetAnomalyID = out.Anomalies[0].ID
					} else if out.Anomalies[0].ID != targetAnomalyID {
						t.Fatalf("reconcile.list via %s anomaly ID = %d, want %d", form.name, out.Anomalies[0].ID, targetAnomalyID)
					}
				}

				var mismatch, allApp, otherItem, allWeb reconcileListResponse
				extra := []struct {
					label string
					out   *reconcileListResponse
				}{
					{"reconcile.list default mismatch", &mismatch},
					{"reconcile.list no item", &allApp},
					{"reconcile.list other item", &otherItem},
					{"reconcile.list other project", &allWeb},
				}
				for i, item := range extra {
					decodeResult(t, results[len(forms)+i], item.out)
					requireLocalTimestamps(t, item.label, *item.out)
				}
				if len(mismatch.Anomalies) != 1 || mismatch.Anomalies[0].Item == nil ||
					mismatch.Anomalies[0].Item.ID != targetID || mismatch.Anomalies[0].ID != targetAnomalyID {
					t.Fatalf("reconcile.list project-issue from other default anomalies = %+v, want target item %d anomaly %d",
						mismatch.Anomalies, targetID, targetAnomalyID)
				}
				if len(allApp.Anomalies) != 2 {
					t.Fatalf("reconcile.list project anomalies = %+v, want target and other item anomalies", allApp.Anomalies)
				}
				var otherAnomalyID int64
				for _, anomaly := range allApp.Anomalies {
					if anomaly.Item == nil {
						t.Fatalf("reconcile.list project anomaly item = nil in %+v, want target or other item", allApp.Anomalies)
					}
					switch anomaly.Item.ID {
					case targetID:
						if anomaly.ID != targetAnomalyID || anomaly.Kind != "previous-mismatch" {
							t.Fatalf("project target anomaly = %+v, want anomaly %d", anomaly, targetAnomalyID)
						}
					case otherID:
						otherAnomalyID = anomaly.ID
					default:
						t.Fatalf("reconcile.list project anomaly item = %d, want %d or %d", anomaly.Item.ID, targetID, otherID)
					}
				}
				if otherAnomalyID == 0 || otherAnomalyID == targetAnomalyID {
					t.Fatalf("other item anomaly ID = %d, want distinct from target anomaly %d", otherAnomalyID, targetAnomalyID)
				}
				if len(otherItem.Anomalies) != 1 || otherItem.Anomalies[0].Item == nil ||
					otherItem.Anomalies[0].Item.ID != otherID || otherItem.Anomalies[0].ID != otherAnomalyID {
					t.Fatalf("reconcile.list other item anomalies = %+v, want other item %d anomaly %d",
						otherItem.Anomalies, otherID, otherAnomalyID)
				}
				if len(allWeb.Anomalies) != 1 || allWeb.Anomalies[0].Item == nil || allWeb.Anomalies[0].Item.ID != webID {
					t.Fatalf("reconcile.list web anomalies = %+v, want web item %d", allWeb.Anomalies, webID)
				}
				if allWeb.Anomalies[0].ID == targetAnomalyID || allWeb.Anomalies[0].ID == otherAnomalyID {
					t.Fatalf("web anomaly ID = %d, want distinct from project anomalies", allWeb.Anomalies[0].ID)
				}
			},
		},
	}

	for _, row := range rows {
		row := row
		t.Run("REQ-ledger-038/"+row.site, func(t *testing.T) {
			row.run(t, h, architect, fixture)
		})
	}

	t.Run("REQ-ledger-038/project-qualified-default", func(t *testing.T) {
		appSession := h.Session(appProject, "architect-038-default-app")
		webSession := h.Session(webProject, "architect-038-default-web")
		const issue = 5299
		appCreated := createItems(t, appSession, []map[string]any{
			{"kind": "unit", "title": "App default target 038", "issue": issue},
		})
		webCreated := createItems(t, webSession, []map[string]any{
			{"kind": "unit", "title": "Web default decoy 038", "issue": issue},
		})
		appID := appCreated.Items[0].ID
		webID := webCreated.Items[0].ID
		ref := appProject + "#" + strconv.Itoa(issue)

		showResult := callOK(t, webSession, "ledger.show", map[string]any{"item": ref})
		var shown showItemResponse
		decodeResult(t, showResult, &shown)
		requireLocalTimestamps(t, "ledger.show project-qualified default mismatch", shown)
		if shown.Item.ID != appID || shown.Item.Title != "App default target 038" {
			t.Fatalf("ledger.show via %s item = %+v, want item %d", ref, shown.Item, appID)
		}

		updateResult := callOK(t, webSession, "ledger.update", map[string]any{"item": ref, "title": "App default renamed 038"})
		var updated listItemWire
		decodeResult(t, updateResult, &updated)
		requireLocalTimestamps(t, "ledger.update project-qualified default mismatch", updated)
		if updated.ID != appID || updated.Title != "App default renamed 038" {
			t.Fatalf("ledger.update via %s = %+v, want item %d", ref, updated, appID)
		}

		createItems(t, appSession, []map[string]any{
			{"kind": "work-item", "title": "App default work item", "parent": strconv.FormatInt(appID, 10)},
		})
		recordResult := callOK(t, webSession, "ledger.record", map[string]any{
			"items": []string{ref}, "event": "replanned", "note": "Default mismatch record",
			"reason": "plan updated", "metrics": queryPlanMetrics(),
		})
		var recorded recordResponse
		decodeResult(t, recordResult, &recorded)
		requireLocalTimestamps(t, "ledger.record project-qualified default mismatch", recorded)
		if len(recorded.Records) != 1 || recorded.Records[0].Item.ID != appID || recorded.Records[0].Duplicate {
			t.Fatalf("ledger.record via %s = %+v, want item %d", ref, recorded.Records, appID)
		}

		decoy, _ := showItem(t, webSession, strconv.FormatInt(webID, 10))
		if decoy.Item.ID != webID || decoy.Item.Title != "Web default decoy 038" {
			t.Fatalf("web decoy item = %+v, want untouched item %d", decoy.Item, webID)
		}
	})

	t.Run("REQ-ledger-040", func(t *testing.T) {
		problem := callProblem(t, architect, "ledger.show", map[string]any{"item": "#51"}, 404, "not-recorded")
		requireDetailContains(t, problem, "issue example/app#51 is not recorded")
		notFound := callProblem(t, architect, "ledger.show", map[string]any{"item": "999999"}, 404, "not-found")
		requireDetailContains(t, notFound, "999999")
		unknown := callProblem(t, architect, "ledger.show", map[string]any{"item": "example/unknown#51"}, 404, "unknown-project")
		requireDetailContains(t, unknown, "registered projects", "example/app")
		recordProblem := callProblem(t, architect, "ledger.record", map[string]any{
			"items": []string{"#51"}, "event": "started",
		}, 404, "not-recorded")
		requireDetailContains(t, recordProblem, "issue example/app#51 is not recorded")
	})
}
