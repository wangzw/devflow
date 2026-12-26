package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	redesignAuditStressLong        = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site that still reads the old list endpoint, without changing behavior for projects that have not enabled the train module"
	redesignAuditStressLongProject = "acme/data-pipeline-with-a-very-long-repository-name"
)

func redesignAuditStressUnit(id int, project, status, at string) map[string]any {
	return map[string]any{
		"project": project,
		"item": map[string]any{
			"id":     id,
			"kind":   "unit",
			"title":  fmt.Sprintf("Stress unit %d %s", id, redesignAuditStressLong),
			"issue":  fmt.Sprintf("%s#%d", project, id),
			"status": status,
		},
		"session":       "engineer-01",
		"session_role":  "assignee",
		"status_at":     at,
		"usual_seconds": 1800,
		"usual_count":   12,
		"blocked":       []any{},
		"waits":         []any{},
	}
}

func redesignAuditStressFixture(t *testing.T) map[string]any {
	t.Helper()
	now := redesignAuditClock(t)
	at := func(minutesAgo float64) string {
		return now.Add(-time.Duration(minutesAgo * float64(time.Minute))).Format(time.RFC3339)
	}
	projects := []string{
		"acme/platform", "acme/web-console", "acme/mobile", redesignAuditStressLongProject,
		"acme/docs", "acme/infra", "acme/sdk", "acme/tools",
	}
	kinds := []string{
		"overdue", "shared-idle-prerequisite", "target-commit-unrecorded", "ref-unrecorded",
		"over-limit", "content-incorrect", "wait-overdue", "issue-state-mismatch",
		"origin-unknown", "branch-missing", "commits-after-submit", "issue-unrecorded",
	}
	architects := []string{"architect-a", "architect-b", "architect-c", "architect-d"}
	engineers := make([]string, 41)
	for i := range engineers {
		engineers[i] = fmt.Sprintf("engineer-%02d", i+1)
	}
	longReason := func(i int) string {
		return fmt.Sprintf("Deferred batch %d: %s", i+1, strings.Repeat("these units stay behind the current fixes by the user's priority decision, with unmet recorded dependencies; the owner dispatches them when priority and dependencies allow. ", 2))
	}

	decisions := make([]any, 0, 6000)
	longChoice := "Implement everything else to the integer contract and treat zero as omission until the upstream change lands."
	for i := 0; i < 6000; i++ {
		category := "anomaly_dismissal"
		if i%20 == 0 {
			category = "user"
		} else if i%20 < 3 {
			category = "agent"
		}
		project := projects[i%len(projects)]
		if i == 0 || i == 20 {
			project = redesignAuditStressLongProject
		}
		batch := i / 14
		question := fmt.Sprintf("Decision %d: which contract version applies to the wake confirmation?", i+1)
		choice := longChoice
		reason := "It keeps the existing call sites working while the new contract lands."
		atText := at(5 + float64(i)*1.6)
		dismissID := []any{}
		if category == "anomaly_dismissal" {
			question = fmt.Sprintf("Dismiss anomaly %d?", i)
			choice = "Dismiss"
			reason = longReason(batch % 40)
			atText = at(10 + float64(batch)*9)
			dismissID = []any{i}
		} else if i%7 == 0 {
			question = fmt.Sprintf("Decision %d: %s?", i+1, redesignAuditStressLong)
		}
		entry := redesignAuditDecisionEntry(
			i+1, project, category, func() string {
				if category == "user" {
					return "user"
				}
				return "session"
			}(),
			question, []any{"Option A", "Option B"}, choice, reason,
			func() string {
				if category == "agent" {
					return "Revert the unit."
				}
				return ""
			}(),
			architects[i%len(architects)], atText, nil, nil,
		)
		entry["dismiss_anomaly_ids"] = dismissID
		if i%240 == 0 {
			entry["corrected_at"] = at(3)
		}
		decisions = append(decisions, entry)
	}

	anomalies := make([]any, 0, 400)
	details := make([]any, 0, 400)
	for i := 0; i < 400; i++ {
		project := projects[i%len(projects)]
		if i == 0 {
			project = redesignAuditStressLongProject
		}
		kind := kinds[i%len(kinds)]
		if i == 0 {
			kind = "overdue"
		}
		recipients := []any{architects[i%len(architects)]}
		if i%13 == 0 {
			recipients = []any{}
		}
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			i+1, project, kind,
			fmt.Sprintf("Unit %d matches %s: the expected event was not recorded within the time limit set by the project rules.", 200+i, kind),
			at(float64((i*97)%6000)), recipients, nil,
		))
		relatedReason := ""
		relatedCount := 0
		if i%4 == 0 {
			relatedReason = longReason((i % 40) + 100)
			relatedCount = 3
		}
		details = append(details, redesignAuditAnomalyDetail(i+1, i%6, relatedReason, relatedCount, "", 0))
	}

	byKind := make([]any, 0, len(kinds))
	for i, kind := range kinds {
		byKind = append(byKind, map[string]any{
			"kind": kind, "raised": 4000 - i*310, "cleared": 600 - i*40,
			"dismissed": 3200 - i*260, "recurring": 2500 - i*200,
		})
	}
	window := func(scale int) map[string]any {
		scaled := make([]any, 0, len(byKind))
		for i, kind := range kinds {
			scaled = append(scaled, map[string]any{
				"kind": kind, "raised": (4000 - i*310) * scale, "cleared": (600 - i*40) * scale,
				"dismissed": (3200 - i*260) * scale, "recurring": (2500 - i*200) * scale,
			})
		}
		reasons := make([]any, 0, 5)
		for i := 0; i < 5; i++ {
			reasons = append(reasons, map[string]any{
				"reason": longReason(i), "dismissed": 900 - i*120, "kinds": []any{kinds[i]},
			})
		}
		return map[string]any{
			"raised": 21000 * scale, "cleared": 3400 * scale, "dismissed": 16800 * scale,
			"recurring": 12000 * scale, "by_kind": scaled, "top_dismiss_reasons": reasons,
		}
	}
	signals := make([]any, 0, 300)
	for i := 0; i < 300; i++ {
		signals = append(signals, map[string]any{
			"reason": longReason(i), "dismissed": 600 - i,
			"kinds": []any{kinds[i%len(kinds)], kinds[(i+3)%len(kinds)]}, "last_at": at(float64(i * 40)),
		})
	}

	sessions := make([]any, 0, len(architects)+len(engineers))
	names := append(append([]string{}, architects...), engineers...)
	for i, name := range names {
		if i == 7 {
			name = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal"
		}
		sessions = append(sessions, map[string]any{
			"name": name, "owner_units": []any{}, "assignee_units": []any{}, "waits": []any{},
			"last_recorded": at(float64(i % 40)), "registered_at": at(float64(600 + i*30)),
			"last_queried_at": at(float64(i % 10)), "wake": "peers",
		})
	}
	shelved := make([]any, 0, 6)
	for i := 0; i < 6; i++ {
		shelved = append(shelved, map[string]any{
			"source": "github", "sequence": 88100 + i, "failures": 3 + i,
			"last_error":      "project not found for repository id 99817",
			"first_failed_at": at(float64(900 - i*10)), "last_failed_at": at(float64(40 + i)),
		})
	}

	statuses := []string{"Created", "Dispatched", "In progress", "Returned", "Submitted", "Approved", "Boarded"}
	tasks := make([]any, 0, 60)
	nextID := 1000
	for tIdx := 0; tIdx < 60; tIdx++ {
		project := projects[tIdx%len(projects)]
		taskID := 2000 + tIdx
		openUnits := make([]any, 0, 27)
		allUnits := make([]any, 0, 32)
		for u := 0; u < 27; u++ {
			nextID++
			unit := redesignAuditStressUnit(nextID, project, statuses[(tIdx+u)%len(statuses)], at(float64(1+(u*13)%4000)))
			openUnits = append(openUnits, unit)
			allUnits = append(allUnits, unit)
		}
		for u := 0; u < 5; u++ {
			nextID++
			unit := redesignAuditStressUnit(nextID, project, "Landed", at(float64(1+(u*17)%9000)))
			unit["item"].(map[string]any)["status"] = "Landed"
			allUnits = append(allUnits, unit)
		}
		tasks = append(tasks, map[string]any{
			"project": project,
			"item": map[string]any{
				"id": taskID, "kind": "task",
				"title": fmt.Sprintf("Stress task %d %s", tIdx, redesignAuditStressLong),
				"issue": fmt.Sprintf("%s#%d", project, taskID), "status": "In progress",
			},
			"owner": architects[tIdx%len(architects)], "summary": "32 units", "waits": []any{},
			"units": openUnits, "all_units": allUnits, "total_units": len(allUnits), "landed_units": 5,
		})
	}
	rootUnits := make([]any, 0, 300)
	for i := 0; i < 300; i++ {
		nextID++
		rootUnits = append(rootUnits, redesignAuditStressUnit(
			nextID, projects[i%len(projects)], statuses[i%len(statuses)], at(float64(1+(i*11)%4000)),
		))
	}
	finished := make([]any, 0, 5000)
	for i := 0; i < 5000; i++ {
		project := projects[i%len(projects)]
		finished = append(finished, map[string]any{
			"project": project,
			"item": map[string]any{
				"id": 30000 + i, "kind": "unit",
				"title": fmt.Sprintf("Finished stress unit %d", i),
				"issue": fmt.Sprintf("%s#%d", project, 30000+i), "status": "Landed",
			},
			"ended_at": at(3 + float64(i)*2), "task": nil,
		})
	}
	waiting := make([]any, 0, 12)
	for i := 0; i < 12; i++ {
		waiting = append(waiting, map[string]any{
			"project": projects[i%len(projects)], "id": i + 1, "kind": "decision",
			"question": fmt.Sprintf("Stress question %d: %s?", i+1, redesignAuditStressLong),
			"options":  []any{"Now", "Later"}, "raised_by": architects[i%len(architects)],
			"raised_at": at(float64(20 + i*95)),
		})
	}
	stats := make([]any, 0, len(projects))
	for _, project := range projects {
		stats = append(stats, map[string]any{"project": project, "phases": []any{}})
	}

	raw := redesignAuditRaw(decisions, anomalies)
	raw["now"] = redesignAuditNow
	projectValues := make([]any, len(projects))
	for i, project := range projects {
		projectValues[i] = project
	}
	raw["projects"] = projectValues
	raw["waiting"] = waiting
	raw["active"] = map[string]any{"tasks": tasks, "units": rootUnits}
	raw["anomaly_summary"] = map[string]any{
		"active":              len(anomalies),
		"windows":             map[string]any{"7d": window(1), "30d": window(3)},
		"improvement_signals": signals,
		"active_details":      details,
	}
	raw["sessions"] = sessions
	raw["finished"] = finished
	raw["stats"] = stats
	raw["shelved_changes"] = shelved
	return raw
}

type redesignAuditStressRequests struct {
	dashboard atomic.Int32
	fleet     atomic.Int32
	report    atomic.Int32
	detail    atomic.Int32
}

// serveRedesignAuditStress answers every dashboard read with a new "now", as a
// live service does, so each refresh commits a changed response instead of
// taking the unchanged-text shortcut.
func serveRedesignAuditStress(t *testing.T, raw map[string]any) (string, *redesignAuditStressRequests) {
	t.Helper()
	serverNow := redesignAuditClock(t)
	payloads := make([][]byte, 8)
	for i := range payloads {
		answer := make(map[string]any, len(raw))
		for key, value := range raw {
			answer[key] = value
		}
		answer["now"] = serverNow.Add(time.Duration(i) * 5 * time.Second).Format(time.RFC3339)
		payload, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("marshal stress audit fixture: %v", err)
		}
		payloads[i] = payload
	}
	fleet, err := json.Marshal(map[string]any{
		"schema": "devflow.observe.fleet/v1",
		"targets": []any{map[string]any{
			"target": "main", "source": "test", "phase": "running", "cursor": 1,
			"head": "head-main", "next_base": "base-main", "open_segments": 1,
			"failed_segments": 0, "broken": false, "paused": false,
			"observed_at": "2026-12-20T11:59:00Z",
		}},
	})
	if err != nil {
		t.Fatalf("marshal stress observe fleet: %v", err)
	}
	report, err := json.Marshal(map[string]any{
		"schema": "devflow.observe.report/v1",
		"from":   "2026-12-19T12:00:00Z",
		"to":     "2026-12-20T12:00:00Z",
		"targets": []any{map[string]any{
			"target": "main", "landed": []any{}, "voided": []any{}, "breakages": []any{},
			"retries": 0, "urgent_inserts": 0,
		}},
		"total": map[string]any{}, "errors": []any{},
	})
	if err != nil {
		t.Fatalf("marshal stress observe report: %v", err)
	}
	detail, err := json.Marshal(map[string]any{
		"schema": "devflow.observe.train/v1", "target": "main", "cursor": 2,
		"observed_at": "2026-12-20T11:59:30Z", "head": "head-main",
		"next_base": "base-main", "phase": "running",
		"segments": []any{map[string]any{"id": 1, "tag": "v1", "position": 1}},
		"breakage": nil, "paused": nil, "resources": []any{},
	})
	if err != nil {
		t.Fatalf("marshal stress observe detail: %v", err)
	}
	requests := &redesignAuditStressRequests{}
	base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
		switch {
		case r.URL.Path == "/api/v1/dashboard":
			served := requests.dashboard.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payloads[int(served-1)%len(payloads)])
			return true
		case r.URL.Path == "/api/v1/observe/trains":
			requests.fleet.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fleet)
			return true
		case r.URL.Path == "/api/v1/observe/report":
			requests.report.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(report)
			return true
		case strings.HasPrefix(r.URL.Path, "/api/v1/observe/trains/"):
			requests.detail.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(detail)
			return true
		}
		return false
	})
	return base, requests
}

func openRedesignAuditStressPage(t *testing.T, raw map[string]any, location, language string) (context.Context, *redesignAuditStressRequests) {
	t.Helper()
	base, requests := serveRedesignAuditStress(t, raw)
	now := redesignAuditClock(t)
	ctx := openRedesignTestPage(t, base, location, redesignAuditPageActions(now, language)...)
	projects := len(raw["projects"].([]any))
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		if (document.readyState !== 'complete') return false;
		const status = document.getElementById('status');
		if (!status || status.dataset.state !== 'ok') return false;
		const fetchState = globalThis.__devflowFetchCounter;
		const observeReady = fetchState && fetchState.observeCount >= %d &&
			fetchState.observeSettled === fetchState.observeCount &&
			fetchState.settled === fetchState.count;
		return Boolean(document.getElementById('decisions') && document.getElementById('anomalies') && observeReady);
	})()`, projects*2))
	for _, key := range []string{"decision-days:7", "anomaly-window:30"} {
		redesignAuditClickFocusKey(t, ctx, key)
		waitAppCondition(t, ctx, fmt.Sprintf(
			`document.querySelector('[data-focus-key=%s]')?.getAttribute('aria-pressed') === 'true'`, jsLiteral(key)))
	}
	settleAppFrames(t, ctx)
	return ctx, requests
}

type redesignAuditStressPosition struct {
	Decisions struct {
		Top  float64 `json:"top"`
		Left float64 `json:"left"`
	} `json:"decisions"`
	Anomalies struct {
		Top  float64 `json:"top"`
		Left float64 `json:"left"`
	} `json:"anomalies"`
	Main struct {
		Top  float64 `json:"top"`
		Left float64 `json:"left"`
	} `json:"main"`
	Side struct {
		Top  float64 `json:"top"`
		Left float64 `json:"left"`
	} `json:"side"`
}

type redesignAuditStressCounts struct {
	Calls     int  `json:"calls"`
	Builds    int  `json:"builds"`
	Toggles   int  `json:"toggles"`
	SameModel bool `json:"sameModel"`
}

func resetRedesignAuditStressProbe(t *testing.T, ctx context.Context) {
	t.Helper()
	if !homepageEval[bool](t, ctx, `window.__auditRenderProbe.reset()`) {
		t.Fatal("the Audit render probe has no model to compare with")
	}
}

func readRedesignAuditStressProbe(t *testing.T, ctx context.Context) redesignAuditStressCounts {
	t.Helper()
	settleAppFrames(t, ctx)
	settleAppFrames(t, ctx)
	return homepageEval[redesignAuditStressCounts](t, ctx, `window.__auditRenderProbe.read()`)
}

// assertRedesignAuditStressInteraction checks the bounds interactions keep: at
// most one signature pass and one build each, whatever the number of open
// folds, every pass from the model already built, and no toggle event beyond
// the ones the interactions raise.
func assertRedesignAuditStressInteraction(t *testing.T, label string, got redesignAuditStressCounts, interactions, toggles int) {
	t.Helper()
	if got.Calls > interactions || got.Builds > interactions {
		t.Errorf("%s = %+v, want at most %d signature passes and builds", label, got, interactions)
	}
	if !got.SameModel {
		t.Errorf("%s = %+v, want the render to reuse the model already built", label, got)
	}
	if got.Toggles != toggles {
		t.Errorf("%s toggle events = %d, want %d", label, got.Toggles, toggles)
	}
}

type redesignAuditStressClick struct {
	Found bool `json:"found"`
	Hit   bool `json:"hit"`
}

// clickRedesignAuditStress scrolls the first node matching selector into view,
// checks that a pointer at its centre lands on it, and clicks it.
func clickRedesignAuditStress(t *testing.T, ctx context.Context, selector string) redesignAuditStressClick {
	t.Helper()
	return homepageEval[redesignAuditStressClick](t, ctx, `(() => {
		const node = document.querySelector(`+jsLiteral(selector)+`);
		if (!node) return { found: false, hit: false };
		node.scrollIntoView({ block: 'center' });
		const box = node.getBoundingClientRect();
		const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
		node.click();
		return { found: true, hit: Boolean(hit && (hit === node || node.contains(hit))) };
	})()`)
}

type redesignAuditStressList struct {
	Rows int  `json:"rows"`
	More bool `json:"more"`
}

type redesignAuditStressGroupCards struct {
	Count int  `json:"count"`
	Rows  int  `json:"rows"`
	More  bool `json:"more"`
}

type redesignAuditStressLists struct {
	User       redesignAuditStressList         `json:"user"`
	Agent      redesignAuditStressList         `json:"agent"`
	Batches    redesignAuditStressList         `json:"batches"`
	Groups     redesignAuditStressList         `json:"groups"`
	Reasons    redesignAuditStressList         `json:"reasons"`
	Signals    redesignAuditStressList         `json:"signals"`
	Shelved    redesignAuditStressList         `json:"shelved"`
	Kinds      int                             `json:"kinds"`
	OpenGroups []redesignAuditStressGroupCards `json:"openGroups"`
}

// readRedesignAuditStressLists counts the rows each Audit list draws and
// whether it offers to show more; a list that is not drawn has -1 rows.
func readRedesignAuditStressLists(t *testing.T, ctx context.Context) redesignAuditStressLists {
	t.Helper()
	return homepageEval[redesignAuditStressLists](t, ctx, `(() => {
		const list = (selector, rows) => {
			const box = document.querySelector(selector);
			if (!box) return { rows: -1, more: false };
			return { rows: box.querySelectorAll(':scope > ' + rows).length, more: Boolean(box.querySelector(':scope > .pager-more')) };
		};
		const notice = document.querySelector('#anomalies > .notice');
		return {
			user: list('#decisions [data-decision-group="user"] .pager', 'details'),
			agent: list('#decisions [data-decision-group="agent"] .pager', 'details'),
			batches: list('#decisions details[data-state-key="decisions:dismissals"] > .disclosure-body .pager', 'details'),
			groups: list('#anomalies [data-section="active"] .pager', 'details.anomaly-group'),
			reasons: list('#anomalies [data-section="reasons"] .pager', 'li'),
			signals: list('#anomalies [data-section="signals"] .pager', 'li'),
			shelved: {
				rows: notice ? notice.querySelectorAll('li.shelved-change').length : -1,
				more: Boolean(notice && notice.querySelector('.shelved-more')),
			},
			kinds: document.querySelectorAll('#anomalies [data-section="convergence"] table.grid-table tbody tr').length,
			openGroups: Array.from(document.querySelectorAll('#anomalies details.anomaly-group[open]')).map((group) => {
				const count = group.querySelector(':scope > summary .anomaly-group-summary > .count');
				const pager = group.querySelector(':scope > .disclosure-body > .pager');
				return {
					count: count ? Number(count.textContent.replace(/[^0-9]/g, '')) : -1,
					rows: pager ? pager.querySelectorAll(':scope > article.anomaly').length : -1,
					more: Boolean(pager && pager.querySelector(':scope > .pager-more')),
				};
			}),
		};
	})()`)
}

type redesignAuditStressWindow struct {
	Dashboard int32
	Fleet     int32
	Report    int32
	Detail    int32
	Positions []redesignAuditStressPosition
}

// advanceRedesignAuditStress runs 16 seconds of manual time in 200ms steps,
// samples the panel positions every 400ms, and waits for the three refresh
// rounds it starts to settle.
func advanceRedesignAuditStress(t *testing.T, ctx context.Context, requests *redesignAuditStressRequests) redesignAuditStressWindow {
	t.Helper()
	homepageEval[bool](t, ctx, `(() => {
		window.__auditStressPositions = [];
		window.__auditStressRecord = () => {
			const rect = (selector) => {
				const node = document.querySelector(selector);
				if (!node) return { top: -1, left: -1 };
				const box = node.getBoundingClientRect();
				return { top: box.top + window.scrollY, left: box.left + window.scrollX };
			};
			window.__auditStressPositions.push({
				decisions: rect('#decisions'), anomalies: rect('#anomalies'),
				main: rect('.column-main'), side: rect('.column-side'),
			});
		};
		window.__auditStressRecord();
		return true;
	})()`)
	beforeFetch := appFetch(t, ctx)
	beforeDashboard := requests.dashboard.Load()
	beforeFleet := requests.fleet.Load()
	beforeReport := requests.report.Load()
	beforeDetail := requests.detail.Load()
	for step := 0; step < 80; step++ {
		if err := browser.Advance(ctx, 200*time.Millisecond); err != nil {
			t.Fatalf("advancing virtual time step %d: %v", step, err)
		}
		settleAppFrames(t, ctx)
		if step%2 == 0 {
			homepageEval[bool](t, ctx, `(() => { window.__auditStressRecord(); return true; })()`)
		}
	}
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const state = globalThis.__devflowFetchCounter;
		return Boolean(state && state.count === %d && state.settled === state.count &&
			state.observeCount === %d && state.observeSettled === state.observeCount);
	})()`, beforeFetch.Count+3, beforeFetch.ObserveCount+48))
	settleAppFrames(t, ctx)
	return redesignAuditStressWindow{
		Dashboard: requests.dashboard.Load() - beforeDashboard,
		Fleet:     requests.fleet.Load() - beforeFleet,
		Report:    requests.report.Load() - beforeReport,
		Detail:    requests.detail.Load() - beforeDetail,
		Positions: homepageEval[[]redesignAuditStressPosition](t, ctx, `(() => {
			window.__auditStressRecord();
			return window.__auditStressPositions.slice();
		})()`),
	}
}

// TestRedesignAuditStress checks, on stress-sized data, the rows each Audit list
// draws and the renders each interaction and refresh round costs; the long-task
// budget is TestRedesignAuditStressPerf's, which make perf runs.
func TestRedesignAuditStress(t *testing.T) {
	raw := redesignAuditStressFixture(t)
	ctx, requests := openRedesignAuditStressPage(t, raw, "/?view=audit", "en-US")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("setting 1440px viewport: %v", err)
	}
	settleAppFrames(t, ctx)
	lists := readRedesignAuditStressLists(t, ctx)
	for name, entry := range map[string]struct{ got, want redesignAuditStressList }{
		"user decisions":  {lists.User, redesignAuditStressList{Rows: 15, More: true}},
		"agent decisions": {lists.Agent, redesignAuditStressList{Rows: 15, More: true}},
		"anomaly groups":  {lists.Groups, redesignAuditStressList{Rows: 12, More: true}},
		"dismiss reasons": {lists.Reasons, redesignAuditStressList{Rows: 3, More: true}},
		"signals":         {lists.Signals, redesignAuditStressList{Rows: 4, More: true}},
		"shelved changes": {lists.Shelved, redesignAuditStressList{Rows: 6, More: false}},
	} {
		if entry.got != entry.want {
			t.Errorf("stress %s list = %+v, want %+v", name, entry.got, entry.want)
		}
	}
	if lists.Kinds != 12 {
		t.Errorf("stress convergence rows = %d, want the 12 kinds", lists.Kinds)
	}

	installRedesignAuditRenderProbe(t, ctx)
	if click := clickRedesignAuditStress(t, ctx, `#anomalies [data-focus-key="pager:anomaly-groups"]`); !click.Found || !click.Hit {
		t.Fatalf("stress anomaly group pager not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `document.querySelectorAll('#anomalies details.anomaly-group').length === 36`)
	assertRedesignAuditStressInteraction(t, "paging anomaly groups", readRedesignAuditStressProbe(t, ctx), 1, 0)
	if got := readRedesignAuditStressLists(t, ctx).Groups; got != (redesignAuditStressList{Rows: 36, More: true}) {
		t.Errorf("stress anomaly groups after one page = %+v, want 12 plus 24 rows and more to show", got)
	}

	// The first groups are the small unassigned ones; the last ones shown
	// hold more cards than the card list's cap.
	resetRedesignAuditStressProbe(t, ctx)
	if opened := homepageEval[int](t, ctx, `(() => {
		const all = Array.from(document.querySelectorAll('#anomalies details.anomaly-group > summary'));
		const summaries = all.slice(0, 6).concat(all.slice(-6));
		for (const summary of summaries) summary.click();
		return summaries.length;
	})()`); opened != 12 {
		t.Fatalf("stress anomaly group summaries = %d, want 12", opened)
	}
	waitAppCondition(t, ctx, `document.querySelectorAll('#anomalies details.anomaly-group[open]').length === 12`)
	assertRedesignAuditStressInteraction(t, "opening 12 anomaly groups", readRedesignAuditStressProbe(t, ctx), 12, 12)
	lists = readRedesignAuditStressLists(t, ctx)
	if len(lists.OpenGroups) != 12 {
		t.Fatalf("stress open groups = %d, want 12", len(lists.OpenGroups))
	}
	capped := false
	for i, group := range lists.OpenGroups {
		want := redesignAuditStressGroupCards{Count: group.Count, Rows: min(group.Count, 10), More: group.Count > 10}
		if group.Count < 1 || group != want {
			t.Errorf("stress open group %d cards = %+v, want %+v", i, group, want)
		}
		if group.Count > 10 {
			capped = true
		}
	}
	if !capped {
		t.Errorf("stress open groups = %+v, want one that reaches the 10-card cap", lists.OpenGroups)
	}

	resetRedesignAuditStressProbe(t, ctx)
	refresh := advanceRedesignAuditStress(t, ctx, requests)
	if refresh.Dashboard != 3 {
		t.Errorf("stress dashboard refresh cycles = %d, want exactly 3", refresh.Dashboard)
	}
	if refresh.Fleet != 24 || refresh.Report != 24 {
		t.Errorf("stress observe fleet/report requests = %d/%d per 3 cycles, want 24 each (8 projects x 3)", refresh.Fleet, refresh.Report)
	}
	if refresh.Detail != 0 {
		t.Errorf("stress observe detail requests = %d per 3 cycles, want 0: TrainView is requested only in Work's Board layout", refresh.Detail)
	}
	if rounds := readRedesignAuditStressProbe(t, ctx); rounds.Builds > 3 || rounds.Calls > 3 {
		t.Errorf("3 refresh rounds with 12 open groups = %+v, want at most one signature pass and one build per round and none for the observe answers", rounds)
	}
	if open := homepageEval[int](t, ctx, `document.querySelectorAll('#anomalies details.anomaly-group[open]').length`); open != 12 {
		t.Errorf("stress open groups after 3 refresh rounds = %d, want 12", open)
	}

	const firstDecision = `#decisions [data-decision-group="user"] .pager > details`
	resetRedesignAuditStressProbe(t, ctx)
	if click := clickRedesignAuditStress(t, ctx, firstDecision+` > summary`); !click.Found || !click.Hit {
		t.Fatalf("stress decision disclosure not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `Boolean(document.querySelector(`+jsLiteral(firstDecision)+`)?.open)`)
	assertRedesignAuditStressInteraction(t, "opening a decision with 12 open groups", readRedesignAuditStressProbe(t, ctx), 1, 1)

	resetRedesignAuditStressProbe(t, ctx)
	if click := clickRedesignAuditStress(t, ctx, `#decisions [data-focus-key="pager:decisions:user"]`); !click.Found || !click.Hit {
		t.Fatalf("stress decisions pager not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `document.querySelectorAll(`+jsLiteral(firstDecision)+`).length === 45`)
	assertRedesignAuditStressInteraction(t, "paging user decisions", readRedesignAuditStressProbe(t, ctx), 1, 0)
	if got := readRedesignAuditStressLists(t, ctx).User; got != (redesignAuditStressList{Rows: 45, More: true}) {
		t.Errorf("stress user decisions after one page = %+v, want 15 plus 30 rows and more to show", got)
	}

	const dismissals = `#decisions details[data-state-key="decisions:dismissals"]`
	resetRedesignAuditStressProbe(t, ctx)
	if click := clickRedesignAuditStress(t, ctx, dismissals+` > summary`); !click.Found || !click.Hit {
		t.Fatalf("stress dismissals fold not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `Boolean(document.querySelector(`+jsLiteral(dismissals)+`)?.open)`)
	assertRedesignAuditStressInteraction(t, "opening the dismissals fold", readRedesignAuditStressProbe(t, ctx), 1, 1)
	if got := readRedesignAuditStressLists(t, ctx).Batches; got != (redesignAuditStressList{Rows: 15, More: true}) {
		t.Errorf("stress dismissal batches = %+v, want 15 rows and more to show", got)
	}

	for _, step := range []struct {
		name, key, wait string
	}{
		{"decision filter", "decision-filter:user", `document.querySelector('[data-focus-key="decision-filter:user"]')?.getAttribute('aria-pressed') === 'true'`},
		{"window", "anomaly-window:7", `document.querySelector('[data-focus-key="anomaly-window:7"]')?.getAttribute('aria-pressed') === 'true'`},
	} {
		resetRedesignAuditStressProbe(t, ctx)
		redesignAuditClickFocusKey(t, ctx, step.key)
		waitAppCondition(t, ctx, step.wait)
		if got := readRedesignAuditStressProbe(t, ctx); got.Calls > 1 || got.Builds > 1 || !got.SameModel {
			t.Errorf("%s change = %+v, want at most one render from the model already built", step.name, got)
		}
	}
	resetRedesignAuditStressProbe(t, ctx)
	redesignAuditClickFocusKey(t, ctx, "language:zh")
	waitAppCondition(t, ctx, `(document.documentElement.lang || '') === 'zh-CN'`)
	if got := readRedesignAuditStressProbe(t, ctx); got.Calls != 1 || got.Builds != 1 {
		t.Errorf("language change = %+v, want one render", got)
	}
	resetRedesignAuditStressProbe(t, ctx)
	redesignAuditClickFocusKey(t, ctx, "nav:stats")
	waitAppCondition(t, ctx, `document.querySelector('#views [data-focus-key="nav:stats"]')?.getAttribute('aria-current') === 'page'`)
	redesignAuditClickFocusKey(t, ctx, "nav:audit")
	waitAppCondition(t, ctx, `Boolean(document.getElementById('anomalies'))`)
	if got := readRedesignAuditStressProbe(t, ctx); got.Calls != 1 || !got.SameModel {
		t.Errorf("view switch round trip = %+v, want the Audit view rendered from the same model", got)
	}
	assertRedesignClean(t, ctx)
}
