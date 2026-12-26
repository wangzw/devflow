package content

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

const sixChecksRules = `  - {event: submitted, require: [reason, base], tell: [assignee]}
  - {event: returned, require: [returned-items], tell: [owner]}
  - {event: approved, require: [reason], tell: [owner]}
`

func recordMetrics(pairs ...any) []map[string]any {
	out := make([]map[string]any, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"name": pairs[i], "value": pairs[i+1]})
	}
	return out
}

// TestContentSixChecks covers REQ-reconcile-043 through REQ-reconcile-049 in a
// real ledger, reconcile and external service: each finding appears with a
// message naming the item, event and values, then disappears after correction.
func TestContentSixChecks(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, sixChecksRules)
	h := startHarness(t, path)
	const project = "content/six-checks"
	h.Register(project)
	h.Settle()
	arch := h.Session(project, "arch-six")
	eng := h.Session(project, "eng-six")
	establishBaseline(t, h, defaultStep)

	t.Run("missing content", func(t *testing.T) {
		unit := createUnit(t, arch, "missing unit", true)
		sub := recordEvent(t, eng, "submitted", unit, map[string]any{"note": "no commits"})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		if list[0].Item != strconv.FormatInt(unit, 10) {
			t.Errorf("anomaly item = %q, want unit %d", list[0].Item, unit)
		}
		want := fmt.Sprintf("submitted event %d is missing reason", sub)
		if !strings.Contains(list[0].Text, want) {
			t.Errorf("anomaly text = %q, want %q", list[0].Text, want)
		}
		correctEvent(t, eng, sub, map[string]any{"reason": "filled missing reason"})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
	})

	t.Run("return count", func(t *testing.T) {
		unit := createUnit(t, arch, "return count unit", true)
		ret := recordEvent(t, arch, "returned", unit, map[string]any{
			"note":    "tests are missing",
			"metrics": recordMetrics("returned-items", 2),
		})
		sub := recordEvent(t, eng, "submitted", unit, map[string]any{
			"note":    "reworked",
			"reason":  "fixed one of two items",
			"metrics": recordMetrics("handled-items", 1),
		})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		for _, want := range []string{
			fmt.Sprintf("submitted event %d handled 1 item", sub),
			fmt.Sprintf("returned event %d reported 2", ret),
		} {
			if !strings.Contains(list[0].Text, want) {
				t.Errorf("anomaly text = %q, missing %q", list[0].Text, want)
			}
		}
		correctEvent(t, eng, sub, map[string]any{
			"metrics": recordMetrics("handled-items", 2),
		})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
	})

	t.Run("work item count", func(t *testing.T) {
		unit := createUnit(t, arch, "work item count unit", true)
		createWorkItem(t, arch, unit, "first work item")
		createWorkItem(t, arch, unit, "second work item")
		dispatch := recordEvent(t, arch, "dispatched", unit, map[string]any{
			"assignee": "eng-six",
			"metrics":  recordMetrics("plan-declared-items", 3),
		})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		for _, want := range []string{
			fmt.Sprintf("dispatched event %d declared 3 work items", dispatch),
			"the unit has 2 work items",
		} {
			if !strings.Contains(list[0].Text, want) {
				t.Errorf("anomaly text = %q, missing %q", list[0].Text, want)
			}
		}
		correctEvent(t, arch, dispatch, map[string]any{
			"metrics": recordMetrics("plan-declared-items", 2),
		})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
	})

	t.Run("occurred time", func(t *testing.T) {
		unit := createUnit(t, arch, "occurred time unit", true)
		created := itemEvents(t, h, unit)[0]
		createdID := int64(created.ID)
		occurred := created.At.Add(-time.Hour)
		approved := recordEvent(t, arch, "approved", unit, map[string]any{
			"reason":      "done",
			"occurred_at": occurred.Format(time.RFC3339),
		})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		for _, want := range []string{
			fmt.Sprintf("approved event %d occurred at %s", approved, occurred.In(time.Local).Format(time.RFC3339)),
			fmt.Sprintf("earlier than previous created event %d at %s", createdID, created.At.In(time.Local).Format(time.RFC3339)),
		} {
			if !strings.Contains(list[0].Text, want) {
				t.Errorf("anomaly text = %q, missing %q", list[0].Text, want)
			}
		}
		correctEvent(t, arch, approved, map[string]any{"occurred_at": ""})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
	})

	t.Run("base early", func(t *testing.T) {
		h.Settle()
		repo := h.Repo(project)
		base := repo.RemoteHeads()["main"]
		branchA := "content-base-early-a"
		branchB := "content-base-early-b"
		wtA := repo.Worktree(repo.Path(), branchA)
		commitA := repo.Commit(wtA, map[string]string{"a.go": "package a\n\nconst A = 1\n"})
		if _, err := repo.Git(repo.Path(), "branch", branchB, commitA); err != nil {
			t.Fatalf("creating branch %s at %s: %v", branchB, commitA, err)
		}
		wtB := repo.Worktree(repo.Path(), branchB)
		commitB := repo.Commit(wtB, map[string]string{"b.go": "package b\n\nconst B = 1\n"})

		unitA := createUnit(t, arch, "base early source unit", true)
		recordEvent(t, arch, "dispatched", unitA, map[string]any{"assignee": "eng-six"})
		recordEvent(t, eng, "started", unitA, map[string]any{"branch": branchA})
		subA := recordEvent(t, eng, "submitted", unitA, map[string]any{"commit": commitA, "base": base, "reason": "source unit"})

		unitB := createUnit(t, arch, "base early target unit", true)
		recordEvent(t, arch, "dispatched", unitB, map[string]any{"assignee": "eng-six"})
		recordEvent(t, eng, "started", unitB, map[string]any{"branch": branchB})
		subB := recordEvent(t, eng, "submitted", unitB, map[string]any{"commit": commitB, "base": base, "reason": "target unit"})

		waitSizeReady(t, h, subA, defaultStep)
		waitSizeReady(t, h, subB, defaultStep)
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		for _, want := range []string{
			fmt.Sprintf("submitted event %d base contains commits from", subB),
			fmt.Sprintf("Unit %d (", unitA),
		} {
			if !strings.Contains(list[0].Text, want) {
				t.Errorf("anomaly text = %q, missing %q", list[0].Text, want)
			}
		}
		correctEvent(t, eng, subB, map[string]any{"base": commitA})
		waitSizeReady(t, h, subB, defaultStep)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
	})

	t.Run("base late", func(t *testing.T) {
		h.Settle()
		repo := h.Repo(project)
		base := repo.RemoteHeads()["main"]
		branch := "content-base-late"
		wt := repo.Worktree(repo.Path(), branch)
		prior := repo.Commit(wt, map[string]string{"prior.go": strings.Repeat("var prior = 1\n", 220)})
		small := repo.Commit(wt, map[string]string{"small.go": strings.Repeat("var small = 1\n", 10)})

		unit := createUnit(t, arch, "base late unit", true)
		recordEvent(t, arch, "dispatched", unit, map[string]any{"assignee": "eng-six"})
		recordEvent(t, eng, "started", unit, map[string]any{"branch": branch})
		submitted := recordEvent(t, eng, "submitted", unit, map[string]any{"commit": small, "base": prior, "reason": "small change"})
		subSize := waitSizeReady(t, h, submitted, defaultStep)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies before landing = %+v, want none", got)
		}

		big := repo.Commit(wt, map[string]string{"big.go": strings.Repeat("var big = 1\n", 10)})
		recordEvent(t, arch, "approved", unit, map[string]any{"commit": big, "reason": "approved for boarding"})
		recordEvent(t, eng, "boarded", unit, map[string]any{"branch": branch, "commit": big, "base": base})
		repo.Land(branch)
		refreshProject(t, h, project)
		waitItemStatus(t, h, unit, ledger.EventLanded, defaultStep)
		landed := eventIDFor(t, h, unit, ledger.EventLanded)
		landSize := waitSizeReady(t, h, landed, defaultStep)
		h.Elapse(defaultStep)

		subLines := subSize.Code.Added + subSize.Code.Deleted
		landLines := landSize.Code.Added + landSize.Code.Deleted
		if subLines != 10 || landLines != 240 {
			t.Fatalf("code lines submission=%d landing=%d, want 10 and 240", subLines, landLines)
		}
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies after landing = %+v, want one", list)
		}
		for _, want := range []string{
			fmt.Sprintf("submitted event %d changed %d code lines", submitted, subLines),
			fmt.Sprintf("landed event %d changed %d code lines", landed, landLines),
		} {
			if !strings.Contains(list[0].Text, want) {
				t.Errorf("anomaly text = %q, missing %q", list[0].Text, want)
			}
		}
		correctEvent(t, eng, submitted, map[string]any{"base": base})
		fixedSize := waitSizeReady(t, h, submitted, defaultStep)
		if got := fixedSize.Code.Added + fixedSize.Code.Deleted; got != 230 {
			t.Fatalf("corrected submission changed %d code lines, want 230", got)
		}
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after correction = %+v, want none", got)
		}
		cleanupBranch(t, h, project, branch, wt)
	})
}
