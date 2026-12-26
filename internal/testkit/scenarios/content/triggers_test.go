package content

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

const triggersRules = `  - {event: submitted, require: [reason, base], tell: [assignee]}
  - {event: approved, require: [reason], tell: [owner]}
`

// TestContentTriggers covers REQ-reconcile-044 through REQ-reconcile-051 in
// real flows: event-sized after landing raises a finding on an ended unit,
// dismissing keeps a shrunk basis, a new finding clears and recreates the row
// with a new ID, and event deletion and rule removal clear findings.
func TestContentTriggers(t *testing.T) {
	path := rulesPath(t)
	writeRulesFile(t, path, triggersRules)
	h := startHarness(t, path)
	const project = "content/triggers"
	h.Register(project)
	h.Settle()
	arch := h.Session(project, "arch-triggers")
	eng := h.Session(project, "eng-triggers")
	establishBaseline(t, h, defaultStep)

	t.Run("event sized after landing raises base late", func(t *testing.T) {
		h.Settle()
		repo := h.Repo(project)
		base := repo.RemoteHeads()["main"]
		branch := "content-sized"
		wt := repo.Worktree(repo.Path(), branch)
		small := repo.Commit(wt, map[string]string{"small.go": strings.Repeat("var small = 1\n", 10)})
		unit := createUnit(t, arch, "sized unit", true)
		recordEvent(t, arch, "dispatched", unit, map[string]any{"assignee": "eng-triggers"})
		recordEvent(t, eng, "started", unit, map[string]any{"branch": branch})
		submitted := recordEvent(t, eng, "submitted", unit, map[string]any{"commit": small, "base": base, "reason": "small change"})
		subSize := waitSizeReady(t, h, submitted, defaultStep)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies before landing = %+v, want none", got)
		}

		big := repo.Commit(wt, map[string]string{"big.go": strings.Repeat("var big = 1\n", 220)})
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
		if subLines != 10 || landLines != 230 {
			t.Fatalf("code lines submission=%d landing=%d, want 10 and 230", subLines, landLines)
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

		deleteEvent(t, arch, submitted)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after deleting submission = %+v, want none", got)
		}
		cleanupBranch(t, h, project, branch, wt)
	})

	t.Run("dismissed basis shrinks grows and clears", func(t *testing.T) {
		h.Settle()
		repo := h.Repo(project)
		base := repo.RemoteHeads()["main"]
		branch := "content-dismiss"
		wt := repo.Worktree(repo.Path(), branch)
		commit := repo.Commit(wt, map[string]string{"d.go": "package d\n"})

		unit := createUnit(t, arch, "dismissed unit", true)
		createdID := createdEventID(t, h, unit)
		submitted := recordEvent(t, eng, "submitted", unit, map[string]any{"commit": commit})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		old := list[0]
		for _, want := range []string{
			fmt.Sprintf("submitted event %d is missing reason", submitted),
			fmt.Sprintf("submitted event %d is missing base", submitted),
		} {
			if !strings.Contains(old.Text, want) {
				t.Errorf("anomaly text = %q, missing %q", old.Text, want)
			}
		}
		var dismissed struct {
			Dismissed []int64 `json:"dismissed"`
		}
		arch.Do(t, "reconcile.dismiss", map[string]any{
			"ids":    []int64{old.ID},
			"reason": "waiting for the author to correct it",
		}, &dismissed)
		if !slices.Contains(dismissed.Dismissed, old.ID) {
			t.Fatalf("dismissed = %v, want anomaly %d", dismissed.Dismissed, old.ID)
		}
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after dismiss = %+v, want none", got)
		}

		correctEvent(t, eng, submitted, map[string]any{"reason": "filled reason"})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after shrinking basis = %+v, want none", got)
		}

		created := itemEvents(t, h, unit)[0]
		correctEvent(t, eng, submitted, map[string]any{
			"occurred_at": created.At.Add(-time.Hour).Format(time.RFC3339),
		})
		h.Elapse(defaultStep)
		list = contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies after adding a finding = %+v, want one", list)
		}
		renewed := list[0]
		if renewed.ID == old.ID {
			t.Fatalf("re-raised anomaly kept ID %d, want a new ID", old.ID)
		}
		for _, want := range []string{
			fmt.Sprintf("submitted event %d is missing base", submitted),
			"occurred at",
			fmt.Sprintf("earlier than previous created event %d", createdID),
		} {
			if !strings.Contains(renewed.Text, want) {
				t.Errorf("renewed text = %q, missing %q", renewed.Text, want)
			}
		}

		correctEvent(t, eng, submitted, map[string]any{
			"base":        base,
			"occurred_at": "",
		})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after fixing all findings = %+v, want none", got)
		}

		correctEvent(t, eng, submitted, map[string]any{"reason": ""})
		h.Elapse(defaultStep)
		list = contentAnomalies(t, h, arch, project)
		if len(list) != 1 {
			t.Fatalf("content anomalies after reappearing finding = %+v, want one", list)
		}
		if list[0].ID == old.ID || list[0].ID == renewed.ID {
			t.Fatalf("reappeared anomaly ID = %d, want new ID distinct from %d and %d", list[0].ID, old.ID, renewed.ID)
		}
		if !strings.Contains(list[0].Text, fmt.Sprintf("submitted event %d is missing reason", submitted)) {
			t.Errorf("reappeared text = %q, want missing reason", list[0].Text)
		}
		correctEvent(t, eng, submitted, map[string]any{"reason": "fixed again"})
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after second fix = %+v, want none", got)
		}
		cleanupBranch(t, h, project, branch, wt)
	})

	t.Run("event deleted clears finding", func(t *testing.T) {
		unit := createUnit(t, arch, "deleted event unit", true)
		approved := recordEvent(t, arch, "approved", unit, map[string]any{})
		h.Elapse(defaultStep)
		list := contentAnomalies(t, h, arch, project)
		if len(list) != 1 || !strings.Contains(list[0].Text, fmt.Sprintf("approved event %d is missing reason", approved)) {
			t.Fatalf("content anomalies = %+v, want approved event %d missing reason", list, approved)
		}
		deleteEvent(t, arch, approved)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after event deletion = %+v, want none", got)
		}
	})

	t.Run("rule removal clears finding", func(t *testing.T) {
		unit := createUnit(t, arch, "rule removal unit", true)
		recordEvent(t, arch, "approved", unit, map[string]any{})
		h.Elapse(defaultStep)
		if list := contentAnomalies(t, h, arch, project); len(list) != 1 {
			t.Fatalf("content anomalies = %+v, want one", list)
		}
		writeRulesFile(t, path, `  - {event: submitted, require: [reason, base], tell: [assignee]}
`)
		h.Elapse(defaultStep)
		if got := contentAnomalies(t, h, arch, project); len(got) != 0 {
			t.Fatalf("content anomalies after rule removal = %+v, want none", got)
		}
	})
}
