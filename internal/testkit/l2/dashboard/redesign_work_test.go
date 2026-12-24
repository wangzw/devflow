package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

type redesignWorkFixture struct {
	architect *testkit.FakeSession
	task1     int64
	task2     int64
	ready     int64
	finished  int64
	webRoot   int64
}

func redesignWorkSetup(t *testing.T) (*testkit.Harness, redesignWorkFixture) {
	t.Helper()
	h := testkit.NewHarness(t)
	h.Start()
	h.Register(pageProject)
	h.Register(pageOtherProject)
	h.Settle()

	architect := h.Session(pageProject, "architect-work")
	fixture := redesignWorkFixture{architect: architect}
	tasks := pageCreateItems(t, architect, []map[string]any{
		{"kind": "task", "title": "Work integration task"},
		{"kind": "task", "title": "Second work task"},
	}).Items
	fixture.task1, fixture.task2 = tasks[0].ID, tasks[1].ID
	task1Ref := strconv.FormatInt(fixture.task1, 10)

	units := []map[string]any{
		{"kind": "unit", "title": "Work ended eight days ago", "parent": task1Ref},
		{"kind": "unit", "title": "Work ready unit", "parent": task1Ref},
		{"kind": "unit", "title": "Work finished unit", "parent": task1Ref},
		{"kind": "unit", "title": "Second task unit", "parent": strconv.FormatInt(fixture.task2, 10)},
	}
	for i := 1; i <= 11; i++ {
		units = append(units, map[string]any{
			"kind": "unit", "title": fmt.Sprintf("Work progress %02d", i), "parent": task1Ref,
		})
	}
	created := pageCreateItems(t, architect, units).Items
	ended := created[0].ID
	fixture.ready, fixture.finished = created[1].ID, created[2].ID
	task2Unit := created[3].ID
	progress := make([]int64, 0, len(created)-4)
	for _, item := range created[4:] {
		progress = append(progress, item.ID)
	}
	// Keep this completion before the advance and the finished unit's after it:
	// only then is one unit outside the service's seven-day Done window.
	pageRecordEvents(t, architect, "completed", []int64{ended}, nil)
	dataAdvance(t, h, 8*24*time.Hour)

	engineer := h.Session(pageProject, "engineer-work")
	webArchitect := h.Session(pageOtherProject, "architect-work-web")
	webEngineer := h.Session(pageOtherProject, "engineer-work-web")
	blocked1 := pageCreateItems(t, architect, []map[string]any{{
		"kind": "unit", "title": "Work blocked one", "parent": task1Ref,
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(fixture.ready, 10), "until": "landed", "blocks": "start", "reason": "wait for the ready unit",
		}},
	}}).Items[0].ID
	blocked2 := pageCreateItems(t, architect, []map[string]any{{
		"kind": "unit", "title": "Work blocked two", "parent": task1Ref,
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(blocked1, 10), "until": "landed", "blocks": "start", "reason": "wait for the first blocked unit",
		}},
	}}).Items[0].ID
	dispatched := append(append([]int64{}, progress...), fixture.ready, blocked1, blocked2, task2Unit)
	pageRecordEvents(t, architect, "dispatched", dispatched, map[string]any{"assignee": "engineer-work"})
	pageRecordEvents(t, engineer, "started", progress, nil)
	pageRecordEvents(t, architect, "completed", []int64{fixture.finished}, nil)

	fixture.webRoot = pageCreateItems(t, webArchitect, []map[string]any{
		{"kind": "unit", "title": "Web root integration unit"},
	}).Items[0].ID
	pageRecordEvents(t, webArchitect, "dispatched", []int64{fixture.webRoot}, map[string]any{"assignee": "engineer-work-web"})
	pageRecordEvents(t, webEngineer, "started", []int64{fixture.webRoot}, nil)
	h.Settle()
	return h, fixture
}

func redesignWorkCards(project string, id int64) string {
	return fmt.Sprintf("card:%s:%d", project, id)
}

func redesignWorkClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector(%s);
		if (!node) return false;
		node.click();
		return true;
	})()`, pageJS(selector))
	if !pageEval[bool](t, ctx, expr) {
		t.Fatalf("redesign work: cannot click %s", selector)
	}
}

// TestRedesignWorkRealBrowser checks that the Work Board and Plan show the
// units the real service reports, Done only those of the last seven days,
// and that the page leaves the ledger unchanged.
func TestRedesignWorkRealBrowser(t *testing.T) {
	h, fixture := redesignWorkSetup(t)
	base := h.URL()
	ledgerBefore := pageShowRaw(t, fixture.architect)

	ctx, requests := redesignServiceOpen(t, base, "/redesign/?view=work")
	pageWait(t, ctx, 10*time.Second, "Board columns",
		`document.querySelector("#work .panel-head h2")?.textContent === "Board" && document.querySelectorAll("#work .board-column").length === 5`)
	counts := pageEval[map[string]string](t, ctx, `Object.fromEntries(Array.from(document.querySelectorAll("#work .board-column"))
		.map((column) => [column.dataset.stage || "", (column.querySelector(".board-head .count")?.textContent || "").trim()]))`)
	wantCounts := map[string]string{"queued": "4", "in-progress": "12", "in-review": "0", "ready": "0", "done": "1"}
	for stage, want := range wantCounts {
		if counts[stage] != want {
			t.Errorf("board %s count = %q, want %q; all counts %v", stage, counts[stage], want, counts)
		}
	}
	if got := strings.TrimSpace(pageText(t, ctx, `#work .board-column[data-stage="queued"] .board-note`)); got != "2 waiting on dependencies" {
		t.Errorf("queued blocked note = %q, want 2 waiting on dependencies", got)
	}
	readyCard := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, fixture.ready)))
	if got := pageText(t, ctx, readyCard+" .card-session"); got != "engineer-work" {
		t.Errorf("ready card session = %q, want engineer-work", got)
	}
	done := pageEval[[]string](t, ctx, `Array.from(document.querySelectorAll('#work .board-column[data-stage="done"] .card')).map((node) => node.dataset.unit || "")`)
	if want := fmt.Sprintf("%s:%d", pageProject, fixture.finished); len(done) != 1 || done[0] != want {
		t.Errorf("done column units = %v, want only %s; the unit that ended eight days ago must be left out", done, want)
	}
	doneCard := fmt.Sprintf(`#work .card[data-key=%s]`, pageJS(redesignWorkCards(pageProject, fixture.finished)))
	if got := strings.TrimSpace(pageText(t, ctx, doneCard+" .card-text")); got != "Work finished unit" {
		t.Errorf("done card title = %q, want Work finished unit", got)
	}

	redesignWorkClick(t, ctx, `#work [data-focus-key="work-mode:plan"]`)
	task1Group := fmt.Sprintf("plan:task:%s:%d", pageProject, fixture.task1)
	task1Selector := fmt.Sprintf("#work .plan-group[data-key=%s]", pageJS(task1Group))
	task2Toggle := fmt.Sprintf("#work [data-focus-key=%s]", pageJS(fmt.Sprintf("plan:task:%s:%d", pageProject, fixture.task2)))
	rootToggle := fmt.Sprintf("#work [data-focus-key=%s]", pageJS("plan:task:root"))
	pageWait(t, ctx, 10*time.Second, "Plan task groups", fmt.Sprintf(`document.querySelector("#work .panel-head h2")?.textContent === "Plan" &&
		document.querySelector(%s)?.querySelector(".plan-toggle")?.getAttribute("aria-expanded") === "true" &&
		Boolean(document.querySelector(%s) && document.querySelector(%s))`,
		pageJS(task1Selector), pageJS(task2Toggle), pageJS(rootToggle)))
	columnTitles := pageEval[[]string](t, ctx, fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map((heading) => Array.from(heading.childNodes).filter((node) => node.nodeType === 3).map((node) => node.textContent).join("").trim())`, pageJS(task1Selector+" .plan-column .plan-head h4")))
	for _, want := range []string{"Moving now", "Ready to start", "Step 1", "Step 2"} {
		found := false
		for _, title := range columnTitles {
			if title == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("task1 plan columns = %v, missing %q", columnTitles, want)
		}
	}
	redesignWorkClick(t, ctx, rootToggle)
	webNode := fmt.Sprintf(`#work .plan-node[data-unit=%s]`, pageJS(fmt.Sprintf("%s:%d", pageOtherProject, fixture.webRoot)))
	pageWait(t, ctx, 10*time.Second, "other project's root unit in Plan", fmt.Sprintf(`Boolean(document.querySelector(%s))`, pageJS(webNode)))

	redesignServiceAssertClean(t, ctx)
	redesignServiceAssertReads(t, requests, base, "/redesign/", "/api/v1/dashboard")
	ledgerAfter := pageShowRaw(t, fixture.architect)
	if !bytes.Equal(ledgerBefore, ledgerAfter) {
		t.Errorf("ledger.show changed after Work page interactions\nbefore: %s\nafter: %s", ledgerBefore, ledgerAfter)
	}
}
