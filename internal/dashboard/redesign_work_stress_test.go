package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const (
	redesignWorkStressNow  = "2026-12-20T12:00:00Z"
	redesignWorkStressLong = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site that still reads the old list endpoint, without changing behavior for projects that have not enabled the train module"
	redesignWorkStressCJK  = "统一通知事件契约并迁移全部旧调用点，覆盖重试、搁置与唤醒确认，不改变未启用合并列车的项目的行为"
)

var redesignWorkStressProjects = []string{
	"acme/platform", "acme/web-console", "acme/mobile", "acme/data-pipeline-with-a-very-long-repository-name",
	"acme/docs", "acme/infra", "acme/sdk", "acme/tools",
}

var redesignWorkStressKinds = []string{
	"overdue", "shared-idle-prerequisite", "target-commit-unrecorded", "ref-unrecorded", "over-limit",
	"content-incorrect", "wait-overdue", "issue-state-mismatch", "origin-unknown", "branch-missing",
	"commits-after-submit", "issue-unrecorded",
}

// redesignWorkStressRandom reproduces the mulberry32 generator of the demo's
// stress data, so the fixture is the data set the preview was measured on.
type redesignWorkStressRandom struct{ state uint32 }

func (r *redesignWorkStressRandom) next() float64 {
	r.state += 0x6d2b79f5
	t := r.state
	t = (t ^ (t >> 15)) * (t | 1)
	t ^= t + (t^(t>>7))*(t|61)
	return float64(t^(t>>14)) / 4294967296
}

func (r *redesignWorkStressRandom) index(n int) int {
	return int(math.Floor(r.next() * float64(n)))
}

type redesignWorkStressOwned struct {
	owner    []any
	assignee []any
}

// redesignWorkStressData ports web/stress.js of the demo: the dashboard
// response and the observe data per project, in the same random order.
func redesignWorkStressData(nowMs int64) (map[string]any, map[string]map[string]any) {
	rnd := &redesignWorkStressRandom{state: 716}
	pick := func(values []string) string { return values[rnd.index(len(values))] }
	at := func(minutesAgo float64) string {
		ms := math.Trunc(float64(nowMs) - minutesAgo*60000)
		return time.UnixMilli(int64(ms)).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	architects := []string{"architect-a", "architect-b", "architect-c", "architect-d"}
	engineers := make([]string, 41)
	for i := range engineers {
		engineers[i] = fmt.Sprintf("engineer-%02d", i+1)
	}
	id := 100
	title := func(n int) string {
		if n%29 == 0 {
			return redesignWorkStressLong
		}
		if n%31 == 0 {
			return redesignWorkStressCJK
		}
		verb := pick([]string{"Add", "Fix", "Refactor", "Remove", "Test", "Expose"})
		subject := pick([]string{"peers wake", "segment recipients", "CI history", "issue comments", "shelved changes", "train events", "session addresses", "golden records"})
		part := pick([]string{"storage", "queries", "handlers", "schema", "integration", "metrics"})
		return verb + " " + subject + " " + part
	}
	item := func(project, kind, status string, n int) map[string]any {
		id++
		current := id
		return map[string]any{"id": current, "kind": kind, "title": title(n), "issue": fmt.Sprintf("%s#%d", project, current), "status": status}
	}
	statuses := []string{
		"Created", "Created", "Created", "Created", "Created", "Dispatched", "Dispatched", "In progress", "In progress", "Returned",
		"Submitted", "Approved", "Boarded", "Unboarded", "Created", "Dispatched", "In progress", "Submitted", "Created", "Boarded",
	}
	owned := map[string]*redesignWorkStressOwned{}
	for _, name := range append(append([]string{}, architects...), engineers...) {
		owned[name] = &redesignWorkStressOwned{owner: []any{}, assignee: []any{}}
	}
	unitEntry := func(project string, n int, earlier []map[string]any) map[string]any {
		status := statuses[rnd.index(len(statuses))]
		queued := status == "Created" || status == "Dispatched"
		session := engineers[n%len(engineers)]
		if queued && status == "Created" {
			session = architects[n%len(architects)]
		}
		role := "assignee"
		if status == "Created" {
			role = "owner"
		}
		unitItem := item(project, "unit", status, n)
		first := rnd.next()
		statusAt := at(1 + first*rnd.next()*4000)
		var usual any
		if rnd.next() >= 0.1 {
			usual = math.Floor(120 + rnd.next()*3000 + 0.5)
		}
		usualCount := 5 + rnd.index(300)
		blocked := []any{}
		if queued && len(earlier) > 0 && rnd.next() < 0.75 {
			count := 1 + rnd.index(3)
			seen := map[any]bool{}
			for k := 0; k < count; k++ {
				dep := earlier[rnd.index(len(earlier))]
				depItem := dep["item"].(map[string]any)
				if seen[depItem["id"]] {
					continue
				}
				seen[depItem["id"]] = true
				blocked = append(blocked, map[string]any{
					"kind": "dependency", "text": fmt.Sprintf("waiting for Unit %v to land", depItem["id"]), "item": depItem,
				})
			}
		}
		waits := []any{}
		if rnd.next() < 0.04 {
			waitID := id * 3
			kind := pick([]string{"answer", "load", "conflict", "external"})
			waited := pick(architects)
			waits = append(waits, map[string]any{
				"project": project, "id": waitID, "kind": kind, "waited_session": waited, "waited_item": nil,
				"reason":     "The owner has to answer an open question about the contract before the next work item can start.",
				"started_at": at(5 + rnd.next()*300), "work_item": nil,
			})
		}
		ref := map[string]any{"project": project, "item": unitItem}
		if role == "owner" {
			owned[session].owner = append(owned[session].owner, ref)
		} else {
			owned[session].assignee = append(owned[session].assignee, ref)
		}
		owner := owned[architects[n%len(architects)]]
		owner.owner = append(owner.owner, ref)
		return map[string]any{
			"project": project, "item": unitItem, "session": session, "session_role": role, "status_at": statusAt,
			"usual_seconds": usual, "usual_count": usualCount, "blocked": blocked, "waits": waits,
		}
	}

	tasks := make([]map[string]any, 0, 60)
	n := 0
	for t := 0; t < 60; t++ {
		project := redesignWorkStressProjects[t%len(redesignWorkStressProjects)]
		task := item(project, "task", "Created", t*7+1)
		units := []map[string]any{}
		size := 8 + rnd.index(40)
		for u := 0; u < size; u++ {
			n++
			units = append(units, unitEntry(project, n, units))
		}
		landedCount := rnd.index(30)
		all := make([]any, 0, landedCount+size)
		for l := 0; l < landedCount; l++ {
			n++
			landedItem := item(project, "unit", "Landed", n)
			session := pick(engineers)
			all = append(all, map[string]any{
				"project": project, "item": landedItem, "session": session, "session_role": "assignee",
				"status_at": at(rnd.next() * 9000), "usual_seconds": nil, "usual_count": 0, "blocked": []any{}, "waits": []any{},
			})
		}
		open := make([]any, len(units))
		for i, unit := range units {
			open[i] = unit
			all = append(all, unit)
		}
		tasks = append(tasks, map[string]any{
			"project": project, "item": task, "owner": architects[t%len(architects)],
			"summary": fmt.Sprintf("%d units", size+landedCount), "waits": []any{}, "units": open,
			"total_units": size + landedCount, "landed_units": landedCount, "all_units": all,
		})
	}
	roots := []map[string]any{}
	for u := 0; u < 300; u++ {
		n++
		roots = append(roots, unitEntry(redesignWorkStressProjects[u%len(redesignWorkStressProjects)], n, roots))
	}
	rootUnits := make([]any, len(roots))
	for i, unit := range roots {
		rootUnits[i] = unit
	}

	waiting := make([]any, 0, 12)
	for i := 0; i < 12; i++ {
		kind := "decision"
		if i%3 == 0 {
			kind = "blocker"
		}
		question := fmt.Sprintf("Question %d: may the container service be redeployed from main now?", i+1)
		if i%4 == 0 {
			question = redesignWorkStressLong + "?"
		}
		repeat := 1
		if i%3 == 0 {
			repeat = 4
		}
		raisedBy := pick(architects)
		waiting = append(waiting, map[string]any{
			"project": redesignWorkStressProjects[i%len(redesignWorkStressProjects)], "id": i + 1, "kind": kind,
			"question":       question,
			"context":        strings.Repeat("The service on main carries three landed fixes. Two units are still on the merge train and one of them changes the schema, so a redeploy now needs a second one after it lands. ", repeat),
			"options":        []any{"Redeploy now", "Wait for the train to drain", "Redeploy tonight"},
			"recommendation": "Wait for the train to drain; it is about forty minutes.",
			"raised_by":      raisedBy, "raised_at": at(float64(20 + i*95)),
			"item": tasks[i]["units"].([]any)[0].(map[string]any)["item"],
		})
	}

	anomalies := make([]any, 0, 400)
	for i := 0; i < 400; i++ {
		k1 := rnd.next()
		kind := redesignWorkStressKinds[int(math.Floor(k1*rnd.next()*float64(len(redesignWorkStressKinds))))]
		p1 := rnd.next()
		project := redesignWorkStressProjects[int(math.Floor(p1*rnd.next()*float64(len(redesignWorkStressProjects))))]
		s1 := rnd.next()
		since := at(s1 * rnd.next() * 6000)
		recipients := []any{architects[i%len(architects)]}
		if i%13 == 0 {
			recipients = []any{}
		}
		anomalies = append(anomalies, map[string]any{
			"project": project, "id": i + 1, "kind": kind, "item": nil,
			"text":  fmt.Sprintf("Unit %d matches %s: the expected event was not recorded within the time limit set by the project rules.", 200+i, kind),
			"since": since, "recipients": recipients,
		})
	}
	reason := func(i int) string {
		return fmt.Sprintf("Deferred batch %d: these units stay behind the current fixes by the user's priority decision, with unmet recorded dependencies; the owner dispatches them when priority and dependencies allow. No user action is needed.", i+1)
	}
	window := func(scale int) map[string]any {
		byKind := make([]any, 0, len(redesignWorkStressKinds))
		for i, kind := range redesignWorkStressKinds {
			byKind = append(byKind, map[string]any{
				"kind": kind, "raised": (4000 - i*310) * scale, "cleared": (600 - i*40) * scale,
				"dismissed": (3200 - i*260) * scale, "recurring": (2500 - i*200) * scale,
			})
		}
		reasons := make([]any, 0, 5)
		for i := 0; i < 5; i++ {
			reasons = append(reasons, map[string]any{"reason": reason(i), "dismissed": 900 - i*120, "kinds": []any{redesignWorkStressKinds[i]}})
		}
		return map[string]any{
			"raised": 21000 * scale, "cleared": 3400 * scale, "dismissed": 16800 * scale, "recurring": 12000 * scale,
			"by_kind": byKind, "top_dismiss_reasons": reasons,
		}
	}

	decisions := make([]any, 0, 6000)
	for i := 0; i < 6000; i++ {
		category := "anomaly_dismissal"
		if i%20 == 0 {
			category = "user"
		} else if i%20 < 3 {
			category = "agent"
		}
		batch := i / 14
		source := "session"
		if category == "user" {
			source = "user"
		}
		question := fmt.Sprintf("Decision %d: which contract version applies to the wake confirmation?", i+1)
		if i%7 == 0 {
			question = fmt.Sprintf("Decision %d: %s?", i+1, redesignWorkStressLong)
		}
		choice := "Implement everything else to the integer contract and treat zero as omission until the upstream change lands."
		why := "It keeps the existing call sites working while the new contract lands."
		decidedAt := at(5 + float64(i)*1.6)
		dismiss := []any{}
		if category == "anomaly_dismissal" {
			question = fmt.Sprintf("Dismiss anomaly %d?", i)
			choice = "Dismiss"
			why = reason(batch % 40)
			decidedAt = at(float64(10 + batch*9))
			dismiss = []any{i}
		}
		undo := ""
		if category == "agent" {
			undo = "Revert the unit."
		}
		by := pick(architects)
		var corrected any
		if i%240 == 0 {
			corrected = at(3)
		}
		decisions = append(decisions, map[string]any{
			"project": redesignWorkStressProjects[i%len(redesignWorkStressProjects)], "id": i + 1, "source": source,
			"question": question, "options": []any{"Option A", "Option B"}, "choice": choice, "reason": why, "undo": undo,
			"by": by, "at": decidedAt, "corrected_at": corrected, "item": nil, "category": category, "dismiss_anomaly_ids": dismiss,
		})
	}

	finished := make([]any, 0, 5000)
	for i := 0; i < 5000; i++ {
		project := redesignWorkStressProjects[i%len(redesignWorkStressProjects)]
		kind := "unit"
		status := "Landed"
		if i%40 == 0 {
			kind = "task"
			status = "Completed"
		} else if i%55 == 0 {
			status = "Withdrawn"
		}
		finishedItem := item(project, kind, status, i)
		var task any
		if i%40 != 0 {
			task = tasks[i%len(tasks)]["item"]
		}
		finished = append(finished, map[string]any{"project": project, "item": finishedItem, "ended_at": at(float64(3 + i*2)), "task": task})
	}

	names := append(append([]string{}, architects...), engineers...)
	sessions := make([]any, 0, len(names))
	for i, name := range names {
		var waits []any
		if i%9 == 5 {
			waits = []any{map[string]any{
				"project": redesignWorkStressProjects[0], "id": 9000 + i, "kind": "answer", "waited_session": architects[0],
				"waited_item": nil, "reason": "Is the CSV export in scope for this task?", "started_at": at(float64(18 + i)), "work_item": nil,
			}}
		} else {
			waits = []any{}
		}
		lastRecorded := at(rnd.next() * 40)
		var lastReceived any
		if i%15 != 4 {
			lastReceived = at(rnd.next() * 3)
		}
		lastQueried := at(rnd.next() * 10)
		wake := "peers"
		if i%11 == 0 {
			wake = "ineffective"
		}
		display := name
		if i == 7 {
			display = "engineer-with-an-unusually-long-session-name-for-the-nightly-migration-rehearsal"
		}
		sessions = append(sessions, map[string]any{
			"name": display, "owner_units": owned[name].owner, "assignee_units": owned[name].assignee, "waits": waits,
			"last_recorded": lastRecorded, "registered_at": at(float64(600 + i*30)), "last_received": lastReceived,
			"no_telemetry_received": i%15 == 4, "last_queried_at": lastQueried, "wake": wake,
		})
	}

	stats := make([]any, 0, len(redesignWorkStressProjects))
	for _, project := range redesignWorkStressProjects {
		stats = append(stats, map[string]any{"project": project, "phases": []any{}})
	}

	signals := make([]any, 0, 300)
	for i := 0; i < 300; i++ {
		signals = append(signals, map[string]any{
			"reason": reason(i), "dismissed": 600 - i,
			"kinds":   []any{redesignWorkStressKinds[i%len(redesignWorkStressKinds)], redesignWorkStressKinds[(i+3)%len(redesignWorkStressKinds)]},
			"last_at": at(float64(i * 40)),
		})
	}
	details := make([]any, 0, len(anomalies))
	for i, raw := range anomalies {
		related := ""
		count := 0
		if i%4 == 0 {
			related = reason(i % 40)
			count = 3
		}
		details = append(details, map[string]any{
			"id": raw.(map[string]any)["id"], "recurrence": i % 6, "related_dismiss_reason": related,
			"related_dismiss_count": count, "improvement_reason": "", "improvement_dismissed": 0,
		})
	}
	shelved := make([]any, 0, 6)
	for i := 0; i < 6; i++ {
		shelved = append(shelved, map[string]any{
			"source": "github", "sequence": 88100 + i, "failures": 3 + i, "last_error": "project not found for repository id 99817",
			"first_failed_at": at(float64(900 - i*10)), "last_failed_at": at(float64(40 + i)),
		})
	}

	sha := func(seed int) string {
		var b strings.Builder
		for i := 0; i < 40; i++ {
			b.WriteByte("0123456789abcdef"[(seed*7+i*11)%16])
		}
		return b.String()
	}
	trains := map[string]map[string]any{}
	for p, project := range redesignWorkStressProjects {
		targets := make([]any, 0, 3)
		for t, target := range []string{"main", "release/2026.12", "hotfix/urgent-rollback-of-the-notification-contract"} {
			phase := "idle"
			if t == 0 {
				phase = "running"
			} else if p == 3 && t == 1 {
				phase = "failed"
			}
			open, failed := 0, 0
			if t == 0 {
				open, failed = 14, 2
			} else if p == 3 && t == 1 {
				failed = 1
			}
			targets = append(targets, map[string]any{
				"target": target, "source": "configured", "phase": phase, "cursor": 100 + p, "head": sha(p*10 + t),
				"next_base": sha(p*10 + t + 1), "open_segments": open, "failed_segments": failed,
				"broken": p == 5 && t == 2, "paused": p == 6 && t == 1, "observed_at": at(0.2),
			})
		}
		landed := make([]any, 0, 40)
		for i := 0; i < 40; i++ {
			landed = append(landed, map[string]any{
				"segment_id": 900 - i, "tag": fmt.Sprintf("#%d", 4000-i), "base": sha(i), "head": sha(i + 1),
				"landed_at": at(float64(8 + i*17)), "duration_seconds": 500 + (i%7)*90,
			})
		}
		segments := make([]any, 0, 14)
		for i := 0; i < 14; i++ {
			state := "queued"
			switch i {
			case 3, 9:
				state = "failed"
			case 0:
				state = "checking"
			}
			segmentPhase := "queued"
			if i == 0 {
				segmentPhase = "checking"
			}
			blocker := map[string]any{"reason": "waiting_for_predecessor", "detail": fmt.Sprintf("waits for segment %d", 949+i)}
			if i == 0 {
				blocker = map[string]any{"reason": "waiting_for_check", "detail": "5 required checks pending: go-test-l2, go-test-scenarios, go-test-ledger, go-test-services, check"}
			}
			var failure any
			if i == 3 || i == 9 {
				failure = "check go-test-scenarios failed: 3 scenarios, see the run for details"
			}
			segments = append(segments, map[string]any{
				"id": 950 + i, "position": i + 1, "kind": "segment", "state": state, "phase": segmentPhase,
				"tag": fmt.Sprintf("#%d", 4100+i), "requested_by": engineers[i], "age_seconds": 300 + i*420,
				"blocker": blocker, "failure": failure,
			})
		}
		trains[project] = map[string]any{
			"fleet":  map[string]any{"schema": "devflow.observe.fleet/v1", "targets": targets},
			"report": map[string]any{"schema": "devflow.observe.report/v1", "targets": []any{map[string]any{"target": "main", "landed": landed}}, "errors": []any{}},
			"detail": map[string]any{"schema": "devflow.observe.train/v1", "target": "main", "segments": segments},
		}
	}

	projects := make([]any, len(redesignWorkStressProjects))
	for i, project := range redesignWorkStressProjects {
		projects[i] = project
	}
	dashboard := map[string]any{
		"now": time.UnixMilli(nowMs).UTC().Format("2006-01-02T15:04:05.000Z"), "projects": projects, "waiting": waiting,
		"active": map[string]any{"tasks": tasks, "units": rootUnits}, "anomalies": anomalies,
		"anomaly_summary": map[string]any{
			"active": len(anomalies), "windows": map[string]any{"7d": window(1), "30d": window(3)},
			"improvement_signals": signals, "active_details": details,
		},
		"stats": stats, "finished": finished, "decisions": decisions, "sessions": sessions, "shelved_changes": shelved,
	}
	return dashboard, trains
}

type redesignWorkStressRequests struct {
	dashboard atomic.Int32
	observe   atomic.Int32
}

func serveRedesignWorkStress(t *testing.T, dashboard map[string]any, trains map[string]map[string]any) (string, *redesignWorkStressRequests) {
	t.Helper()
	payload, err := json.Marshal(dashboard)
	if err != nil {
		t.Fatalf("marshal Work stress dashboard: %v", err)
	}
	observe := map[string][]byte{}
	for project, entry := range trains {
		for name, body := range entry {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal Work stress %s for %s: %v", name, project, err)
			}
			observe[project+"\x00"+name] = encoded
		}
	}
	requests := &redesignWorkStressRequests{}
	base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
		path := r.URL.Path
		if path == "/api/v1/dashboard" {
			requests.dashboard.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
			return true
		}
		if !strings.HasPrefix(path, observePathPrefix) {
			return false
		}
		requests.observe.Add(1)
		project := r.URL.Query().Get("project")
		name := ""
		switch {
		case path == "/api/v1/observe/trains":
			name = "fleet"
		case path == "/api/v1/observe/report":
			name = "report"
		case strings.HasPrefix(path, "/api/v1/observe/trains/"):
			name = "detail"
		}
		body, ok := observe[project+"\x00"+name]
		if !ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:not-found","title":"Not found","status":404}`))
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
		return true
	})
	return base, requests
}

func openRedesignWorkStressPage(t *testing.T, location string, width int64) (context.Context, *redesignWorkStressRequests) {
	t.Helper()
	now, err := time.Parse(time.RFC3339, redesignWorkStressNow)
	if err != nil {
		t.Fatalf("parse Work stress clock: %v", err)
	}
	dashboard, trains := redesignWorkStressData(now.UnixMilli())
	base, requests := serveRedesignWorkStress(t, dashboard, trains)
	locale := `(() => {
  Object.defineProperty(navigator, "language", { configurable: true, get: () => "en-US" });
  try { window.localStorage.setItem("devflow.dashboard.locale", "en"); } catch (_) {}
})();`
	ctx := openRedesignTestPage(t, base, location,
		chromedp.EmulateViewport(width, 900),
		installAppClock(now),
		installFetchCounter(),
		installPersistentConsoleErrorCapture(),
		homepageTimezoneAction("UTC"),
		redesignAddInitScript(redesignCSPCaptureSource),
		redesignAddInitScript(locale),
	)
	waitRedesignWorkStress(t, ctx, fmt.Sprintf(`(() => {
		const status = document.getElementById("status");
		const fetches = globalThis.__devflowFetchCounter;
		return Boolean(status && status.dataset.state === "ok" && document.querySelector("#content #work") &&
			fetches && fetches.settled === fetches.count && fetches.observeCount >= %d &&
			fetches.observeSettled === fetches.observeCount);
	})()`, 2*len(redesignWorkStressProjects)))
	settleAppFrames(t, ctx)
	installRedesignWorkStressCounters(t, ctx)
	return ctx, requests
}

// installRedesignWorkStressCounters counts the builds of the Work block, by
// wrapping the registry entry the kernel renders, and the elements added to
// and removed from the page content.
func installRedesignWorkStressCounters(t *testing.T, ctx context.Context) {
	t.Helper()
	if !homepageEval[bool](t, ctx, `(async () => {
		const views = await import("/redesign/views.js");
		const entry = views.VIEWS.find((view) => view.key === "work");
		const content = document.getElementById("content");
		if (!entry || !content) return false;
		const counts = { builds: 0, added: 0, removed: 0 };
		const blocks = entry.blocks;
		entry.blocks = function (...args) {
			return blocks.apply(this, args).map((block) => ({
				...block,
				build() {
					counts.builds += 1;
					return block.build();
				},
			}));
		};
		const elements = (nodes) => Array.from(nodes)
			.reduce((sum, node) => sum + (node.nodeType === 1 ? 1 + node.querySelectorAll("*").length : 0), 0);
		const take = (records) => {
			for (const record of records) {
				counts.added += elements(record.addedNodes);
				counts.removed += elements(record.removedNodes);
			}
		};
		const observer = new MutationObserver(take);
		observer.observe(content, { childList: true, subtree: true });
		window.__workStressCounts = (reset) => {
			take(observer.takeRecords());
			const work = content.querySelector("#work");
			const result = { ...counts, elements: work ? work.querySelectorAll("*").length : 0 };
			if (reset) {
				counts.builds = 0;
				counts.added = 0;
				counts.removed = 0;
			}
			return result;
		};
		return true;
	})()`) {
		t.Fatal("the Work stress counters could not be installed")
	}
}

type redesignWorkStressCounts struct {
	Builds   int `json:"builds"`
	Added    int `json:"added"`
	Removed  int `json:"removed"`
	Elements int `json:"elements"`
}

// resetRedesignWorkStressCounts returns the counts so far and starts new ones.
func resetRedesignWorkStressCounts(t *testing.T, ctx context.Context) redesignWorkStressCounts {
	t.Helper()
	return homepageEval[redesignWorkStressCounts](t, ctx, `window.__workStressCounts(true)`)
}

func waitRedesignWorkStress(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	pollCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := browser.WaitFor(pollCtx, func(ctx context.Context) (bool, error) {
		return chromedp.Run(ctx, chromedp.Poll[bool](expr, chromedp.WithPollingTimeout(0)))
	}); err != nil {
		t.Fatalf("waiting for the Work stress page: %v", err)
	}
}

type redesignWorkStressLongTask struct {
	Start    float64 `json:"start"`
	Duration float64 `json:"duration"`
}

type redesignWorkStressObservation struct {
	LongTasks []redesignWorkStressLongTask `json:"longTasks"`
	Positions []string                     `json:"positions"`
	Start     redesignWorkStressCounts     `json:"-"`
	Counts    redesignWorkStressCounts     `json:"-"`
}

// observeRedesignWorkStress records long tasks, the positions of the layout
// anchors and the Work builds and content changes while 16 seconds of page
// timers run.
func observeRedesignWorkStress(t *testing.T, ctx context.Context, anchors string) redesignWorkStressObservation {
	t.Helper()
	start := resetRedesignWorkStressCounts(t, ctx)
	if !homepageEval[bool](t, ctx, fmt.Sprintf(`(() => {
		if (!globalThis.PerformanceObserver || !PerformanceObserver.supportedEntryTypes ||
			!PerformanceObserver.supportedEntryTypes.includes("longtask")) return false;
		window.__workStressTasks = [];
		window.__workStressObserver = new PerformanceObserver((list) => {
			for (const entry of list.getEntries()) window.__workStressTasks.push({ start: entry.startTime, duration: entry.duration });
		});
		window.__workStressObserver.observe({ entryTypes: ["longtask"] });
		window.__workStressPositions = [];
		window.__workStressRecord = () => {
			window.__workStressPositions.push(Array.from(document.querySelectorAll(%s)).map((node) => {
				const box = node.getBoundingClientRect();
				return Math.round(box.left) + "," + Math.round(box.top);
			}).join(" "));
		};
		window.__workStressRecord();
		return true;
	})()`, jsLiteral(anchors))) {
		t.Fatal("the longtask PerformanceObserver is unavailable")
	}
	for step := 0; step < 80; step++ {
		if err := browser.Advance(ctx, 200*time.Millisecond); err != nil {
			t.Fatalf("advancing page timers at step %d: %v", step, err)
		}
		settleAppFrames(t, ctx)
		if step%2 == 1 {
			homepageEval[bool](t, ctx, `(() => { window.__workStressRecord(); return true; })()`)
		}
	}
	waitRedesignWorkStress(t, ctx, `(() => {
		const fetches = globalThis.__devflowFetchCounter;
		return Boolean(fetches && fetches.settled === fetches.count && fetches.observeSettled === fetches.observeCount);
	})()`)
	settleAppFrames(t, ctx)
	got := homepageEval[redesignWorkStressObservation](t, ctx, `(() => {
		window.__workStressObserver.disconnect();
		return { longTasks: window.__workStressTasks.slice(), positions: window.__workStressPositions.slice() };
	})()`)
	got.Start = start
	got.Counts = resetRedesignWorkStressCounts(t, ctx)
	return got
}

// redesignWorkStressLongTaskTotals sums the long tasks of an observation.
func redesignWorkStressLongTaskTotals(got redesignWorkStressObservation) (total, longest float64) {
	for _, task := range got.LongTasks {
		total += task.Duration
		longest = math.Max(longest, task.Duration)
	}
	return total, longest
}

// assertRedesignWorkStressStable checks that refreshes of unchanged data
// neither rebuilt the Work block nor added, removed or moved anything in it.
func assertRedesignWorkStressStable(t *testing.T, label string, got redesignWorkStressObservation) {
	t.Helper()
	total, longest := redesignWorkStressLongTaskTotals(got)
	t.Logf("%s: %d long tasks, total %.1fms, longest %.1fms (budget checked by make perf)", label, len(got.LongTasks), total, longest)
	if got.Counts.Builds != 0 {
		t.Errorf("%s: Work block built %d times in 16s of refreshes with unchanged data, want 0", label, got.Counts.Builds)
	}
	if got.Counts.Added != 0 || got.Counts.Removed != 0 {
		t.Errorf("%s: %d elements added and %d removed in 16s, want none", label, got.Counts.Added, got.Counts.Removed)
	}
	if got.Counts.Elements != got.Start.Elements {
		t.Errorf("%s: Work holds %d elements after 16s, %d before", label, got.Counts.Elements, got.Start.Elements)
	}
	if len(got.Positions) != 41 {
		t.Fatalf("%s: %d position samples, want 41", label, len(got.Positions))
	}
	for i, sample := range got.Positions {
		if sample != got.Positions[0] {
			t.Fatalf("%s: layout moved at sample %d: %q, first %q", label, i, sample, got.Positions[0])
		}
	}
}

type redesignWorkStressClick struct {
	Found  bool                     `json:"found"`
	Hit    bool                     `json:"hit"`
	Before string                   `json:"before"`
	After  string                   `json:"after"`
	Counts redesignWorkStressCounts `json:"-"`
}

// clickRedesignWorkStress clicks the first match of selector where a user
// would, after checking that nothing covers it, and reports the state that
// read gives for the clicked node before and after, with the Work builds and
// content changes the click caused.
func clickRedesignWorkStress(t *testing.T, ctx context.Context, selector, read string) redesignWorkStressClick {
	t.Helper()
	resetRedesignWorkStressCounts(t, ctx)
	got := homepageEval[redesignWorkStressClick](t, ctx, fmt.Sprintf(`(async () => {
		const frame = () => new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
		const node = document.querySelector(%s);
		if (!node) return { found: false, hit: false, before: "", after: "" };
		const read = %s;
		node.scrollIntoView({ block: "center", inline: "center" });
		await frame();
		const box = node.getBoundingClientRect();
		const target = document.elementFromPoint(box.left + Math.min(12, box.width / 2), box.top + box.height / 2);
		const hit = Boolean(target && (target === node || node.contains(target)));
		const before = String(read(node));
		if (hit) node.click();
		await frame();
		await frame();
		return { found: true, hit: hit, before: before, after: String(read(node)) };
	})()`, jsLiteral(selector), read))
	got.Counts = resetRedesignWorkStressCounts(t, ctx)
	return got
}

const (
	redesignWorkStressBoardColumns = `Array.from(document.querySelectorAll("#work .board-column")).map((column) => column.querySelectorAll(".card").length)`
	redesignWorkStressPlanNodes    = `Array.from(document.querySelectorAll("#work .plan-group")).map((group) => group.querySelectorAll(".plan-node").length)`
)

// TestRedesignWorkStress checks on the demo's stress data how many rows Board
// and Plan draw, that 16 seconds of refreshes with unchanged data neither
// rebuild Work nor move it, and how many builds paging, expanding and
// selecting cause; the long-task budget of the same runs is checked by
// TestRedesignWorkStressPerf under make perf.
func TestRedesignWorkStress(t *testing.T) {
	t.Run("Board draws 8 cards a column and refreshes without rebuilding", func(t *testing.T) {
		ctx, requests := openRedesignWorkStressPage(t, "/redesign/?view=work", 1440)
		counts := homepageEval[[]int](t, ctx, `Array.from(document.querySelectorAll("#work .board-column")).map((column) => Number(column.querySelector(".board-head .count").textContent.replace(/,/g, "")))`)
		if fmt.Sprint(counts) != fmt.Sprint([]int{951, 387, 158, 388, 5000}) {
			t.Fatalf("stress Board column counts = %v, want the demo stress data's 951, 387, 158, 388 and 5000", counts)
		}
		if cards := homepageEval[[]int](t, ctx, redesignWorkStressBoardColumns); fmt.Sprint(cards) != fmt.Sprint([]int{8, 8, 8, 8, 8}) {
			t.Errorf("stress Board cards per column = %v, want 8 in each", cards)
		}
		pagers := homepageEval[[]string](t, ctx, `Array.from(document.querySelectorAll("#work .board-column .pager-more")).map((node) => Array.from(node.children).map((child) => child.tagName.toLowerCase() + (child.classList.contains("muted") ? ".muted" : "")).join(" "))`)
		if len(pagers) != 5 {
			t.Fatalf("stress Board pagers = %d, want one per column", len(pagers))
		}
		for i, shape := range pagers {
			if shape != "svg span span.muted" {
				t.Errorf("stress Board pager %d holds %q, want only the shared icon and two labels", i, shape)
			}
		}
		beforeDashboard := requests.dashboard.Load()
		got := observeRedesignWorkStress(t, ctx, "#work .board-column, #work .board-column .pager-more")
		if refreshes := requests.dashboard.Load() - beforeDashboard; refreshes != 3 {
			t.Errorf("dashboard refreshes in 16s = %d, want 3", refreshes)
		}
		assertRedesignWorkStressStable(t, "Board", got)
		pager := clickRedesignWorkStress(t, ctx, `#work .board-column[data-stage="queued"] .pager-more`,
			`() => document.querySelectorAll('#work .board-column[data-stage="queued"] .card').length`)
		if !pager.Found || !pager.Hit || pager.Before != "8" || pager.After != "32" {
			t.Errorf("queued pager click = %+v, want 8 then 32 cards", pager)
		}
		if pager.Counts.Builds != 1 {
			t.Errorf("queued pager click built Work %d times, want 1", pager.Counts.Builds)
		}
		if cards := homepageEval[[]int](t, ctx, redesignWorkStressBoardColumns); fmt.Sprint(cards) != fmt.Sprint([]int{32, 8, 8, 8, 8}) {
			t.Errorf("stress Board cards per column after paging = %v, want 32 queued and 8 in the others", cards)
		}
		card := clickRedesignWorkStress(t, ctx, `#work .board-column[data-stage="in-progress"] .card .card-text`,
			`(node) => node.closest(".card").getAttribute("aria-expanded")`)
		if !card.Found || !card.Hit || card.Before != "false" || card.After != "true" {
			t.Errorf("card click = %+v, want the card to expand", card)
		}
		if card.Counts.Builds != 1 || card.Counts.Removed != 0 || card.Counts.Added == 0 {
			t.Errorf("card click counts = %+v, want one build, nothing removed and the detail added", card.Counts)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("Plan draws 10 tasks and refreshes without rebuilding with and without a selection", func(t *testing.T) {
		ctx, _ := openRedesignWorkStressPage(t, "/redesign/?view=work&layout=plan", 1440)
		folded := make([]int, 9)
		if nodes := homepageEval[[]int](t, ctx, redesignWorkStressPlanNodes); fmt.Sprint(nodes) != fmt.Sprint(append([]int{26}, folded...)) {
			t.Errorf("stress Plan nodes per group = %v, want 26 in the one open task and none in the 9 folded ones", nodes)
		}
		got := observeRedesignWorkStress(t, ctx, "#work .plan-group, #work .plan-column")
		assertRedesignWorkStressStable(t, "Plan", got)
		node := clickRedesignWorkStress(t, ctx, `#work .plan-node`, `(node) => node.getAttribute("aria-pressed")`)
		if !node.Found || !node.Hit || node.Before != "false" || node.After != "true" {
			t.Errorf("plan node click = %+v, want the node selected", node)
		}
		if node.Counts.Builds != 1 {
			t.Errorf("plan node click built Work %d times, want 1", node.Counts.Builds)
		}
		relations := homepageEval[map[string]int](t, ctx, `Array.from(document.querySelectorAll("#work .plan-node")).reduce((acc, node) => { const key = node.getAttribute("data-relation") || "none"; acc[key] = (acc[key] || 0) + 1; return acc; }, {})`)
		if fmt.Sprint(relations) != fmt.Sprint(map[string]int{"selected": 1, "dependent": 2, "none": 23}) {
			t.Errorf("stress Plan relations after the selection = %v, want 1 selected, 2 dependents and 23 others", relations)
		}
		selected := observeRedesignWorkStress(t, ctx, "#work .plan-group, #work .plan-column, #work .plan-selected")
		assertRedesignWorkStressStable(t, "Plan with a selection", selected)
		toggle := clickRedesignWorkStress(t, ctx, `#work .plan-toggle[aria-expanded="false"]`, `(node) => node.getAttribute("aria-expanded")`)
		if !toggle.Found || !toggle.Hit || toggle.Before != "false" || toggle.After != "true" {
			t.Errorf("plan task toggle click = %+v, want the task opened", toggle)
		}
		if toggle.Counts.Builds != 1 {
			t.Errorf("plan task toggle click built Work %d times, want 1", toggle.Counts.Builds)
		}
		pager := clickRedesignWorkStress(t, ctx, `#work .plan > .pager > .pager-more`,
			`() => document.querySelectorAll("#work .plan-group").length`)
		if !pager.Found || !pager.Hit || pager.Before != "10" || pager.After != "20" {
			t.Errorf("plan task pager click = %+v, want 10 then 20 tasks", pager)
		}
		if pager.Counts.Builds != 1 {
			t.Errorf("plan task pager click built Work %d times, want 1", pager.Counts.Builds)
		}
		if nodes := homepageEval[[]int](t, ctx, redesignWorkStressPlanNodes); fmt.Sprint(nodes) != fmt.Sprint(append([]int{26, 40}, make([]int, 18)...)) {
			t.Errorf("stress Plan nodes per group at the end = %v, want 26 and 40 in the two open tasks and none in the 18 folded ones", nodes)
		}
		assertRedesignClean(t, ctx)
	})

	for _, width := range []int64{1440, 820, 360} {
		t.Run(fmt.Sprintf("Plan nodes show their whole number and session at %dpx", width), func(t *testing.T) {
			ctx, _ := openRedesignWorkStressPage(t, "/redesign/?view=work&layout=plan", width)
			got := homepageEval[redesignWorkStressNodeText](t, ctx, redesignWorkStressNodeTextScript)
			if !got.Found {
				t.Fatal("the Units without a task group could not be opened")
			}
			if got.Nodes != 78 || got.Projects < 2 {
				t.Errorf("Units without a task shows %d nodes from %d projects, want 78 from several", got.Nodes, got.Projects)
			}
			if got.RepoCut == 0 && width == 360 {
				t.Error("no repository name was shortened at 360px, so the check of the shortened names did not run")
			}
			if got.Sessions == 0 {
				t.Error("no node session was checked")
			}
			for _, problem := range got.Problems {
				t.Error(problem)
			}
			assertRedesignClean(t, ctx)
		})
	}
}

type redesignWorkStressNodeText struct {
	Found    bool     `json:"found"`
	Nodes    int      `json:"nodes"`
	Projects int      `json:"projects"`
	RepoCut  int      `json:"repoCut"`
	Sessions int      `json:"sessions"`
	Problems []string `json:"problems"`
}

// redesignWorkStressNodeTextScript pages the Plan tasks to the Units without a
// task group, opens it and reports every node whose number or session name
// does not lie inside the node, counting the repository names that were shortened.
const redesignWorkStressNodeTextScript = `(async () => {
	const frame = () => new Promise((resolve) => requestAnimationFrame(() => resolve(true)));
	const rootToggle = () => document.querySelector('#work .plan-group[data-key="plan:task:root"] .plan-toggle');
	for (let i = 0; i < 10 && !rootToggle(); i += 1) {
		const more = document.querySelector("#work .plan > .pager > .pager-more");
		if (!more) break;
		more.click();
		await frame();
		await frame();
	}
	const toggle = rootToggle();
	if (!toggle) return { found: false, nodes: 0, projects: 0, repoCut: 0, sessions: 0, problems: [] };
	if (toggle.getAttribute("aria-expanded") !== "true") toggle.click();
	await frame();
	await frame();
	const contentBox = (node) => {
		const box = node.getBoundingClientRect();
		const style = window.getComputedStyle(node);
		return {
			left: box.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft),
			right: box.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight),
		};
	};
	const rects = (node) => {
		const range = document.createRange();
		range.selectNodeContents(node);
		return Array.from(range.getClientRects()).filter((rect) => rect.width > 0);
	};
	const inside = (node, box) => {
		const list = rects(node);
		return list.length > 0 && list.every((rect) => rect.left >= box.left - 0.5 && rect.right <= box.right + 0.5);
	};
	const problems = [];
	const group = toggle.closest(".plan-group");
	const nodes = Array.from(group.querySelectorAll(".plan-node"));
	const projects = new Set();
	let repoCut = 0;
	for (const node of nodes) {
		const unit = node.getAttribute("data-unit") || "";
		const split = unit.lastIndexOf(":");
		const project = unit.slice(0, split);
		const id = unit.slice(split + 1);
		projects.add(project);
		const ref = node.querySelector(".plan-node-ref");
		const number = ref ? Array.from(ref.childNodes).find((child) => child.nodeType === 3) : null;
		const repo = ref ? ref.querySelector(".ref-repo") : null;
		if (!number || number.textContent !== "#" + id || !repo) {
			problems.push(unit + ": reference is " + (ref ? ref.outerHTML : "missing") + ", want the repository and #" + id);
			continue;
		}
		const box = contentBox(node);
		const refBox = ref.getBoundingClientRect();
		const numberRects = rects(number);
		if (!numberRects.every((rect) => rect.left >= refBox.left - 0.5 && rect.right <= refBox.right + 0.5) || !inside(number, box)) {
			problems.push(unit + ": number #" + id + " is cut: ref " + Math.round(refBox.left) + "-" + Math.round(refBox.right) +
				", number ends at " + Math.round(numberRects.length ? numberRects[numberRects.length - 1].right : 0) + ", node content ends at " + Math.round(box.right));
		}
		if (repo.scrollWidth > repo.clientWidth + 1) {
			repoCut += 1;
			if (window.getComputedStyle(repo).textOverflow !== "ellipsis") problems.push(unit + ": shortened repository name has no ellipsis");
		}
		if (!node.title.startsWith(project + "#" + id + " ")) problems.push(unit + ": tooltip " + JSON.stringify(node.title) + " lacks the full reference");
	}
	const sessions = Array.from(document.querySelectorAll("#work .plan-node-session"));
	for (const session of sessions) {
		const node = session.closest(".plan-node");
		if (!inside(session, contentBox(node))) {
			problems.push(node.getAttribute("data-unit") + ": session " + JSON.stringify(session.textContent) + " is cut");
		}
	}
	return { found: true, nodes: nodes.length, projects: projects.size, repoCut: repoCut, sessions: sessions.length, problems: problems.slice(0, 20) };
})()`
