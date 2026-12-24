package anomalies

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

func sizeDriftStartHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	return newStartedHarness(t,
		testkit.WithRules(hostRulesPath(t)),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 48 * time.Hour
			c.Reconcile.Interval = 10 * time.Second
		}),
	)
}

func sizeDriftPlanMetrics(declared, code, review, files int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": declared},
		{"name": "plan-code-lines", "value": code},
		{"name": "plan-review-lines", "value": review},
		{"name": "plan-files", "value": files},
	}
}

func sizeDriftEventID(t *testing.T, out recordOutput) int64 {
	t.Helper()
	if len(out.Records) != 1 || out.Records[0].EventID <= 0 {
		t.Fatalf("ledger.record returned %+v, want one event", out)
	}
	return out.Records[0].EventID
}

func sizeDriftDispatch(t *testing.T, h *testkit.Harness, owner *testkit.FakeSession, assignee, unit string, declared, code, review, files int) int64 {
	t.Helper()
	out := recordLedgerEvent(t, h, owner, unit, map[string]any{
		"event":    "dispatched",
		"assignee": assignee,
		"metrics":  sizeDriftPlanMetrics(declared, code, review, files),
	})
	return sizeDriftEventID(t, out)
}

func sizeDriftStartBranch(t *testing.T, h *testkit.Harness, project, branch string, files map[string]string) (commit, base string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	dir := repo.Path()
	if _, err := repo.Git(dir, "fetch", "--no-write-fetch-head", "-q", "origin",
		"+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("fetching target branch: %v", err)
	}
	out, err := repo.Git(dir, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("reading target head: %v", err)
	}
	base = strings.TrimSpace(out)
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("creating work branch %s: %v", branch, err)
	}
	commit = repo.Commit(dir, files)
	repo.Push(dir, branch)
	return commit, base
}

func sizeDriftCommit(t *testing.T, h *testkit.Harness, project, branch string, files map[string]string) string {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	dir := repo.Path()
	if _, err := repo.Git(dir, "checkout", "-q", branch); err != nil {
		t.Fatalf("checking out work branch %s: %v", branch, err)
	}
	commit := repo.Commit(dir, files)
	repo.Push(dir, branch)
	return commit
}

func sizeDriftSubmitInitial(t *testing.T, h *testkit.Harness, u *scene.Unit, assignee *testkit.FakeSession, branch, commit, base, reason string) int64 {
	t.Helper()
	recordLedgerEvent(t, h, assignee, u.ID, map[string]any{
		"event":  "started",
		"branch": branch,
	})
	u.SetLabel("in-progress")
	out := recordLedgerEvent(t, h, assignee, u.ID, map[string]any{
		"event":   "submitted",
		"commit":  commit,
		"base":    base,
		"reason":  reason,
		"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
	})
	u.SetLabel("needs-acceptance")
	return sizeDriftEventID(t, out)
}

func sizeDriftResubmit(t *testing.T, h *testkit.Harness, u *scene.Unit, owner, assignee *testkit.FakeSession, branch, previousCommit, commit, base, reason string) int64 {
	t.Helper()
	recordLedgerEvent(t, h, owner, u.ID, map[string]any{
		"event":   "returned",
		"note":    "returned for revision",
		"commit":  previousCommit,
		"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
	})
	u.SetLabel("in-progress")
	recordLedgerEvent(t, h, assignee, u.ID, map[string]any{
		"event":  "started",
		"branch": branch,
	})
	u.SetLabel("in-progress")
	out := recordLedgerEvent(t, h, assignee, u.ID, map[string]any{
		"event":   "submitted",
		"commit":  commit,
		"base":    base,
		"reason":  reason,
		"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
	})
	u.SetLabel("needs-acceptance")
	return sizeDriftEventID(t, out)
}

func sizeDriftRequireSize(t *testing.T, h *testkit.Harness, eventID int64, code, review, files int) {
	t.Helper()
	h.Settle()
	svc := testkit.Resolve[ledger.Service](h)
	var size ledger.Size
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		size = svc.SizeOf(tx, ledger.EventID(eventID))
		return nil
	})
	if err != nil {
		t.Fatalf("reading size of event %d: %v", eventID, err)
	}
	if size.State != ledger.SizeReady {
		t.Fatalf("event %d size = %+v, want ready", eventID, size)
	}
	gotCode := size.Code.Added + size.Code.Deleted
	gotReview := size.Test.Added + size.Test.Deleted +
		size.Docs.Added + size.Docs.Deleted +
		size.Generated.Added + size.Generated.Deleted
	gotFiles := size.Code.Files + size.Test.Files + size.Docs.Files + size.Generated.Files
	if gotCode != code || gotReview != review || gotFiles != files {
		t.Fatalf("event %d size code/review/files = %d/%d/%d, want %d/%d/%d; size = %+v",
			eventID, gotCode, gotReview, gotFiles, code, review, files, size)
	}
}

type sizeDriftAnomalyRow struct {
	ID          int64
	Kind        string
	Key         string `gorm:"column:key"`
	ItemID      *int64 `gorm:"column:item_id"`
	Text        string
	Basis       string
	DismissedAt *time.Time
	ClearedAt   *time.Time
}

func (sizeDriftAnomalyRow) TableName() string {
	return "anomalies"
}

func sizeDriftRows(t *testing.T, h *testkit.Harness) []sizeDriftAnomalyRow {
	t.Helper()
	h.Settle()
	var rows []sizeDriftAnomalyRow
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Where("kind = ?", "size-drift").Order("id ASC").Find(&rows).Error
	})
	if err != nil {
		t.Fatalf("reading size-drift anomalies: %v", err)
	}
	return rows
}

func sizeDriftRowByKey(t *testing.T, rows []sizeDriftAnomalyRow, key string) sizeDriftAnomalyRow {
	t.Helper()
	for _, row := range rows {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("anomalies %+v have no key %q", rows, key)
	return sizeDriftAnomalyRow{}
}

func sizeDriftBasis(t *testing.T, row sizeDriftAnomalyRow) string {
	t.Helper()
	var stored struct {
		Basis string `json:"basis"`
	}
	if err := json.Unmarshal([]byte(row.Basis), &stored); err != nil {
		t.Fatalf("decoding basis of anomaly %d: %v", row.ID, err)
	}
	return stored.Basis
}

func sizeDriftExpectedBasis(planEvent, submittedEvent int64, dimensions string) string {
	return fmt.Sprintf("plan:%d;submitted:%d;%s", planEvent, submittedEvent, dimensions)
}

func sizeDriftExpectedText(project string, issue int, unit, title string, facts []string, planEvent, submittedEvent int64) string {
	return fmt.Sprintf("Unit %s (%s#%d %s): %s; thresholds: ratio 2, min-code-lines 500, min-review-lines 1000, min-files 10 (plan event %d, submitted event %d)",
		unit, project, issue, title, strings.Join(facts, "; "), planEvent, submittedEvent)
}

func sizeDriftReadOnlySnapshot(t *testing.T, h *testkit.Harness, project string) string {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	repoPath := repo.Path()
	pid := projectID(t, h, project)
	led := testkit.Resolve[ledger.Service](h)
	parts := make(map[string]any)
	parts["issues"] = h.GitHub().Issues(project)
	parts["remote_heads"] = repo.RemoteHeads()
	localHeads, err := repo.Git(repoPath, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	if err != nil {
		t.Fatalf("listing local refs for snapshot: %v", err)
	}
	parts["local_heads"] = localHeads
	worktrees, err := repo.Git(repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("listing worktrees for snapshot: %v", err)
	}
	parts["worktrees"] = worktrees
	status, err := repo.Git(repoPath, "status", "--porcelain")
	if err != nil {
		t.Fatalf("reading clone status for snapshot: %v", err)
	}
	parts["status"] = status
	err = dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		items, listErr := led.List(tx, ledger.Filter{Project: pid})
		if listErr != nil {
			return listErr
		}
		events := make(map[string][]ledger.EventRecord, len(items))
		dependencies := make(map[string][]ledger.Dependency, len(items))
		sizes := make(map[string]ledger.Size)
		for _, item := range items {
			evs, evErr := led.Events(tx, item.ID)
			if evErr != nil {
				return evErr
			}
			events[fmt.Sprint(item.ID)] = evs
			for _, ev := range evs {
				if ev.Event == ledger.EventSubmitted || ev.Event == ledger.EventLanded {
					sizes[fmt.Sprint(ev.ID)] = led.SizeOf(tx, ev.ID)
				}
			}
			deps, depErr := led.Dependencies(tx, item.ID)
			if depErr != nil {
				return depErr
			}
			dependencies[fmt.Sprint(item.ID)] = deps
		}
		parts["items"] = items
		parts["events"] = events
		parts["dependencies"] = dependencies
		parts["sizes"] = sizes
		return nil
	})
	if err != nil {
		t.Fatalf("reading ledger for snapshot: %v", err)
	}
	encoded, err := json.Marshal(parts)
	if err != nil {
		t.Fatalf("encoding snapshot: %v", err)
	}
	return string(encoded)
}

func sizeDriftRequireUnchanged(t *testing.T, h *testkit.Harness, project, before, label string) {
	t.Helper()
	if after := sizeDriftReadOnlySnapshot(t, h, project); after != before {
		t.Fatalf("%s changed ledger items, events, dependencies or external GitHub/git state:\n before %s\n  after %s", label, before, after)
	}
}

func sizeDriftRequireSingleNotice(t *testing.T, notes []testkit.Notification, id int64, recipients ...string) testkit.Notification {
	t.Helper()
	if len(notes) != 1 {
		t.Fatalf("anomaly notifications = %+v, want one for anomaly %d", notes, id)
	}
	if len(notes[0].Anomalies) != 1 || notes[0].Anomalies[0] != id {
		t.Fatalf("anomaly notification %d lists %v, want only anomaly %d", notes[0].Number, notes[0].Anomalies, id)
	}
	requireRecipients(t, notes[0].Recipients, recipients...)
	return notes[0]
}

// TestSizeDriftScenario covers size-drift with the shipped rules and real
// Harness: raising for two unit shapes, owner-only notifications, dismissal,
// re-raising on basis changes, clearing when conditions disappear and
// read-only ledger and external state throughout.
func TestSizeDriftScenario(t *testing.T) {
	h := sizeDriftStartHarness(t)
	const p = "drift101/app"
	const ownerAName, assigneeAName = "architect-drift-a", "engineer-drift-a"
	const ownerBName, assigneeBName = "architect-drift-b", "engineer-drift-b"
	const ownerCName, assigneeCName = "architect-drift-c", "engineer-drift-c"
	ownerA, assigneeA := projectSessions(t, h, p, ownerAName, assigneeAName)
	ownerB := sessionFor(h, p, ownerBName)
	assigneeB := sessionFor(h, p, assigneeBName)
	ownerC := sessionFor(h, p, ownerCName)
	assigneeC := sessionFor(h, p, assigneeCName)
	mailA := newMailbox(ownerA)
	mailB := newMailbox(ownerB)
	mailC := newMailbox(ownerC)
	engA := newMailbox(assigneeA)
	engB := newMailbox(assigneeB)
	engC := newMailbox(assigneeC)

	const titleA, titleB, titleC = "Code and review drift", "Files drift", "Within plan"
	uA := scene.NewUnit(t, h, p, ownerA, assigneeA, scene.Options{Title: titleA})
	uB := scene.NewUnit(t, h, p, ownerB, assigneeB, scene.Options{Title: titleB})
	uC := scene.NewUnit(t, h, p, ownerC, assigneeC, scene.Options{Title: titleC})

	planA := sizeDriftDispatch(t, h, ownerA, assigneeAName, uA.ID, 1, 200, 200, 10)
	planB := sizeDriftDispatch(t, h, ownerB, assigneeBName, uB.ID, 1, 500, 1000, 5)
	_ = sizeDriftDispatch(t, h, ownerC, assigneeCName, uC.ID, 1, 900, 500, 12)

	const branchA = "feature/drift-code-review"
	const branchB = "feature/drift-files"
	const branchC = "feature/drift-within-plan"
	filesA := map[string]string{
		"pkg/main.go":         strings.Repeat("code := 1\n", 727),
		"pkg/feature_test.go": strings.Repeat("test := 1\n", 10000),
		"docs/guide.md":       strings.Repeat("docs\n", 10000),
		"go.sum":              strings.Repeat("mod v1.0.0 h1:abc\n", 10500),
	}
	filesB := map[string]string{
		"pkg/main.go": strings.Repeat("code := 1\n", 600),
	}
	for i := 1; i <= 4; i++ {
		filesB[fmt.Sprintf("pkg/mod_%d.go", i)] = "package pkg\n"
	}
	for i := 1; i <= 12; i++ {
		filesB[fmt.Sprintf("tests/case_%02d.txt", i)] = "case\n"
	}
	for i := 1; i <= 10; i++ {
		filesB[fmt.Sprintf("docs/note_%02d.md", i)] = "note\n"
	}
	for _, name := range []string{"go.sum", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "Cargo.lock", "poetry.lock", "uv.lock"} {
		filesB[name] = "lock v1\n"
	}
	filesC := map[string]string{
		"pkg/main.go":       strings.Repeat("code := 1\n", 500),
		"pkg/helper.go":     strings.Repeat("code := 1\n", 500),
		"pkg/check_test.go": strings.Repeat("test := 1\n", 400),
	}
	for i := 1; i <= 9; i++ {
		filesC[fmt.Sprintf("docs/c_%02d.md", i)] = "note\n"
	}
	commitA, baseA := sizeDriftStartBranch(t, h, p, branchA, filesA)
	commitB, baseB := sizeDriftStartBranch(t, h, p, branchB, filesB)
	commitC, baseC := sizeDriftStartBranch(t, h, p, branchC, filesC)
	submittedA := sizeDriftSubmitInitial(t, h, uA, assigneeA, branchA, commitA, baseA, "ready with code and review drift")
	submittedB := sizeDriftSubmitInitial(t, h, uB, assigneeB, branchB, commitB, baseB, "ready with file count drift")
	submittedC := sizeDriftSubmitInitial(t, h, uC, assigneeC, branchC, commitC, baseC, "ready within plan")

	sizeDriftRequireSize(t, h, submittedA, 727, 30500, 4)
	sizeDriftRequireSize(t, h, submittedB, 604, 29, 34)
	sizeDriftRequireSize(t, h, submittedC, 1000, 409, 12)
	refreshProject(t, h, p)

	// First check raises one size-drift anomaly each for units A and B, not C.
	ro := sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "first check")
	list := listAnomalies(t, ownerA, p)
	drifts := make([]scene.Anomaly, 0, 2)
	for _, anomaly := range list {
		if anomaly.Kind == "size-drift" {
			drifts = append(drifts, anomaly)
		}
	}
	if len(drifts) != 2 {
		t.Fatalf("size-drift anomalies = %+v, want one each for units %s and %s", drifts, uA.ID, uB.ID)
	}
	a1, ok := findAnomaly(list, "size-drift", uA.ID)
	if !ok {
		t.Fatalf("anomalies = %+v, want size-drift for unit %s", list, uA.ID)
	}
	b1, ok := findAnomaly(list, "size-drift", uB.ID)
	if !ok {
		t.Fatalf("anomalies = %+v, want size-drift for unit %s", list, uB.ID)
	}
	if _, foundC := findAnomaly(list, "size-drift", uC.ID); foundC {
		t.Fatalf("anomalies = %+v, want no size-drift for within-plan unit %s", list, uC.ID)
	}
	requireRecipients(t, a1.Recipients, ownerAName)
	requireRecipients(t, b1.Recipients, ownerBName)
	wantTextA1 := sizeDriftExpectedText(p, uA.Issue, uA.ID, titleA, []string{
		"plan estimated 200 code lines, submitted changed 727",
		"plan estimated 200 review lines, submitted changed 30500",
	}, planA, submittedA)
	if a1.Text != wantTextA1 {
		t.Fatalf("unit A size-drift text = %q, want %q", a1.Text, wantTextA1)
	}
	wantTextB1 := sizeDriftExpectedText(p, uB.Issue, uB.ID, titleB, []string{
		"plan estimated 5 files, submitted changed 34",
	}, planB, submittedB)
	if b1.Text != wantTextB1 {
		t.Fatalf("unit B size-drift text = %q, want %q", b1.Text, wantTextB1)
	}

	keyA := "item/" + uA.ID + "/size-drift"
	keyB := "item/" + uB.ID + "/size-drift"
	wantBasisA1 := sizeDriftExpectedBasis(planA, submittedA, "code:200:727;review:200:30500;files:10:4")
	wantBasisB1 := sizeDriftExpectedBasis(planB, submittedB, "code:500:604;review:1000:29;files:5:34")
	rows := sizeDriftRows(t, h)
	if len(rows) != 2 {
		t.Fatalf("size-drift rows = %+v, want two", rows)
	}
	rowA1 := sizeDriftRowByKey(t, rows, keyA)
	if rowA1.ID != a1.ID || rowA1.ItemID == nil || *rowA1.ItemID != mustItemID(t, uA.ID) ||
		rowA1.DismissedAt != nil || rowA1.ClearedAt != nil || sizeDriftBasis(t, rowA1) != wantBasisA1 {
		t.Fatalf("unit A row = %+v basis %q, want active %d with basis %q", rowA1, sizeDriftBasis(t, rowA1), a1.ID, wantBasisA1)
	}
	rowB1 := sizeDriftRowByKey(t, rows, keyB)
	if rowB1.ID != b1.ID || rowB1.ItemID == nil || *rowB1.ItemID != mustItemID(t, uB.ID) ||
		rowB1.DismissedAt != nil || rowB1.ClearedAt != nil || sizeDriftBasis(t, rowB1) != wantBasisB1 {
		t.Fatalf("unit B row = %+v basis %q, want active %d with basis %q", rowB1, sizeDriftBasis(t, rowB1), b1.ID, wantBasisB1)
	}

	sizeDriftRequireSingleNotice(t, mailA.anomalies(t, h), a1.ID, ownerAName)
	sizeDriftRequireSingleNotice(t, mailB.anomalies(t, h), b1.ID, ownerBName)
	requireNoAnomalyNotices(t, h, mailC, engA, engB, engC)

	// Dismissal with the same basis stays dismissed and sends no new notice.
	ro = sizeDriftReadOnlySnapshot(t, h, p)
	var dismissed dismissOutput
	callRaw(t, ownerA, "reconcile.dismiss", map[string]any{
		"ids":    []int64{a1.ID},
		"reason": "accepted the code and review growth for this unit",
	}, true, &dismissed)
	if len(dismissed.Dismissed) != 1 || dismissed.Dismissed[0] != a1.ID || len(dismissed.Gone) != 0 {
		t.Fatalf("dismiss response = %+v, want dismissed [%d]", dismissed, a1.ID)
	}
	sizeDriftRequireUnchanged(t, h, p, ro, "dismiss")
	if _, remainsA := findAnomaly(listAnomalies(t, ownerA, p), "size-drift", uA.ID); remainsA {
		t.Fatalf("unit A size-drift remains listed after dismissal")
	}
	rows = sizeDriftRows(t, h)
	rowA1 = sizeDriftRowByKey(t, rows, keyA)
	if rowA1.ID != a1.ID || rowA1.DismissedAt == nil || rowA1.ClearedAt != nil {
		t.Fatalf("unit A row after dismissal = %+v, want dismissed and uncleared %d", rowA1, a1.ID)
	}

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "check with dismissed row")
	if got := listAnomalies(t, ownerA, p); func() bool {
		_, present := findAnomaly(got, "size-drift", uA.ID)
		return present
	}() {
		t.Fatalf("dismissed unit A size-drift reappeared without a basis change")
	}
	rows = sizeDriftRows(t, h)
	if len(rows) != 2 {
		t.Fatalf("size-drift rows after dismissed check = %+v, want still two", rows)
	}
	rowA1 = sizeDriftRowByKey(t, rows, keyA)
	if rowA1.DismissedAt == nil || rowA1.ClearedAt != nil {
		t.Fatalf("dismissed row after unchanged check = %+v, want kept", rowA1)
	}
	requireNoAnomalyNotices(t, h, mailA, mailB, mailC, engA, engB, engC)

	// A new submission changes the basis and raises a new anomaly and notice.
	commitA2 := sizeDriftCommit(t, h, p, branchA, map[string]string{
		"pkg/more.go": strings.Repeat("more := 1\n", 800),
	})
	submittedA2 := sizeDriftResubmit(t, h, uA, ownerA, assigneeA, branchA, commitA, commitA2, baseA, "resubmitted with more code")
	sizeDriftRequireSize(t, h, submittedA2, 1527, 30500, 5)
	refreshProject(t, h, p)

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "new submission check")
	list = listAnomalies(t, ownerA, p)
	a2, ok := findAnomaly(list, "size-drift", uA.ID)
	if !ok {
		t.Fatalf("anomalies = %+v, want unit A size-drift after new submission", list)
	}
	if a2.ID == a1.ID {
		t.Fatalf("new submission reused dismissed anomaly ID %d", a1.ID)
	}
	requireRecipients(t, a2.Recipients, ownerAName)
	wantTextA2 := sizeDriftExpectedText(p, uA.Issue, uA.ID, titleA, []string{
		"plan estimated 200 code lines, submitted changed 1527",
		"plan estimated 200 review lines, submitted changed 30500",
	}, planA, submittedA2)
	if a2.Text != wantTextA2 {
		t.Fatalf("resubmitted unit A size-drift text = %q, want %q", a2.Text, wantTextA2)
	}
	if b, foundB := findAnomaly(list, "size-drift", uB.ID); !foundB || b.ID != b1.ID {
		t.Fatalf("unit B size-drift after unit A resubmission = %+v (found=%v), want unchanged %d", b, foundB, b1.ID)
	}
	wantBasisA2 := sizeDriftExpectedBasis(planA, submittedA2, "code:200:1527;review:200:30500;files:10:5")
	rows = sizeDriftRows(t, h)
	if len(rows) != 3 {
		t.Fatalf("size-drift rows after resubmission = %+v, want three", rows)
	}
	allA := sizeDriftRowsByKey(rows, keyA)
	if len(allA) != 2 {
		t.Fatalf("unit A rows after resubmission = %+v, want old cleared and new active", allA)
	}
	oldA1 := sizeDriftRowByID(t, allA, a1.ID)
	if oldA1.DismissedAt == nil || oldA1.ClearedAt == nil || oldA1.Key != keyA {
		t.Fatalf("old unit A row after resubmission = %+v, want cleared dismissed row", oldA1)
	}
	rowA2 := sizeDriftRowByID(t, allA, a2.ID)
	if rowA2.DismissedAt != nil || rowA2.ClearedAt != nil || rowA2.Key != keyA ||
		sizeDriftBasis(t, rowA2) != wantBasisA2 || rowA2.Text != wantTextA2 {
		t.Fatalf("new unit A row = %+v basis %q, want active basis %q", rowA2, sizeDriftBasis(t, rowA2), wantBasisA2)
	}
	sizeDriftRequireSingleNotice(t, mailA.anomalies(t, h), a2.ID, ownerAName)
	requireNoAnomalyNotices(t, h, mailB, mailC, engA, engB, engC)

	// A new plan clears the active row until another submission exists.
	replanOut := recordLedgerEvent(t, h, ownerA, uA.ID, map[string]any{
		"event":   "replanned",
		"note":    "plan adjusted after review",
		"reason":  "plan adjusted after review",
		"metrics": sizeDriftPlanMetrics(1, 300, 300, 10),
	})
	planA2 := sizeDriftEventID(t, replanOut)
	h.Settle()

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "replanned check")
	list = listAnomalies(t, ownerA, p)
	if _, remainsA := findAnomaly(list, "size-drift", uA.ID); remainsA {
		t.Fatalf("unit A size-drift remains after replan without a new submission: %+v", list)
	}
	if b, foundB := findAnomaly(list, "size-drift", uB.ID); !foundB || b.ID != b1.ID {
		t.Fatalf("unit B size-drift after unit A replan = %+v (found=%v), want unchanged %d", b, foundB, b1.ID)
	}
	rows = sizeDriftRows(t, h)
	allA = sizeDriftRowsByKey(rows, keyA)
	if len(allA) != 2 {
		t.Fatalf("unit A rows after replan = %+v, want cleared old rows only", allA)
	}
	if row := sizeDriftRowByID(t, allA, a2.ID); row.ClearedAt == nil {
		t.Fatalf("unit A row after replan = %+v, want cleared", row)
	}
	requireNoAnomalyNotices(t, h, mailA, mailB, mailC, engA, engB, engC)

	// A new submission that stays within the replanned thresholds raises nothing.
	commitA3 := sizeDriftCommit(t, h, p, branchA, map[string]string{
		"pkg/small.go": strings.Repeat("small := 1\n", 50),
	})
	submittedA3 := sizeDriftResubmit(t, h, uA, ownerA, assigneeA, branchA, commitA2, commitA3, commitA2, "small follow-up")
	sizeDriftRequireSize(t, h, submittedA3, 50, 0, 1)
	refreshProject(t, h, p)

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "within-plan submission check")
	list = listAnomalies(t, ownerA, p)
	if _, raisedA := findAnomaly(list, "size-drift", uA.ID); raisedA {
		t.Fatalf("unit A size-drift raised for a within-plan submission: %+v", list)
	}
	rows = sizeDriftRows(t, h)
	if got := sizeDriftRowsByKey(rows, keyA); len(got) != 2 {
		t.Fatalf("unit A rows after within-plan submission = %+v, want still two", got)
	}
	requireNoAnomalyNotices(t, h, mailA, mailB, mailC, engA, engB, engC)

	// Another submission satisfies the replanned thresholds and notifies anew.
	commitA4 := sizeDriftCommit(t, h, p, branchA, map[string]string{
		"pkg/drift.go":      strings.Repeat("drift := 1\n", 700),
		"pkg/drift_test.go": strings.Repeat("driftTest := 1\n", 800),
		"docs/drift.md":     strings.Repeat("drift docs\n", 400),
		"go.sum":            strings.Repeat("mod v1.0.0 h1:abc\n", 10800),
	})
	submittedA4 := sizeDriftResubmit(t, h, uA, ownerA, assigneeA, branchA, commitA3, commitA4, commitA3, "resubmitted with drift after replan")
	sizeDriftRequireSize(t, h, submittedA4, 700, 1500, 4)
	refreshProject(t, h, p)

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "re-satisfied check")
	list = listAnomalies(t, ownerA, p)
	a4, ok := findAnomaly(list, "size-drift", uA.ID)
	if !ok {
		t.Fatalf("anomalies = %+v, want unit A size-drift after re-satisfying thresholds", list)
	}
	if a4.ID == a1.ID || a4.ID == a2.ID {
		t.Fatalf("re-satisfied unit A anomaly reused earlier ID %d (previous %d, %d)", a4.ID, a1.ID, a2.ID)
	}
	requireRecipients(t, a4.Recipients, ownerAName)
	wantTextA4 := sizeDriftExpectedText(p, uA.Issue, uA.ID, titleA, []string{
		"plan estimated 300 code lines, submitted changed 700",
		"plan estimated 300 review lines, submitted changed 1500",
	}, planA2, submittedA4)
	if a4.Text != wantTextA4 {
		t.Fatalf("re-satisfied unit A size-drift text = %q, want %q", a4.Text, wantTextA4)
	}
	if b, foundB := findAnomaly(list, "size-drift", uB.ID); !foundB || b.ID != b1.ID {
		t.Fatalf("unit B size-drift after unit A re-satisfied = %+v (found=%v), want unchanged %d", b, foundB, b1.ID)
	}
	wantBasisA4 := sizeDriftExpectedBasis(planA2, submittedA4, "code:300:700;review:300:1500;files:10:4")
	rows = sizeDriftRows(t, h)
	if len(rows) != 4 {
		t.Fatalf("size-drift rows after re-satisfied = %+v, want four", rows)
	}
	allA = sizeDriftRowsByKey(rows, keyA)
	if len(allA) != 3 {
		t.Fatalf("unit A rows after re-satisfied = %+v, want two cleared and one active", allA)
	}
	rowA4 := sizeDriftRowByID(t, allA, a4.ID)
	if rowA4.DismissedAt != nil || rowA4.ClearedAt != nil || rowA4.Key != keyA ||
		sizeDriftBasis(t, rowA4) != wantBasisA4 || rowA4.Text != wantTextA4 {
		t.Fatalf("re-satisfied unit A row = %+v basis %q, want active basis %q", rowA4, sizeDriftBasis(t, rowA4), wantBasisA4)
	}
	for _, old := range allA {
		if old.ID == a4.ID {
			continue
		}
		if old.ClearedAt == nil || old.Key != keyA {
			t.Fatalf("old unit A row = %+v, want cleared", old)
		}
	}
	sizeDriftRequireSingleNotice(t, mailA.anomalies(t, h), a4.ID, ownerAName)
	requireNoAnomalyNotices(t, h, mailB, mailC, engA, engB, engC)

	// Ending unit B clears its size-drift without another notification.
	withdrawOut := recordLedgerEvent(t, h, ownerB, uB.ID, map[string]any{
		"event": "withdrawn",
		"note":  "withdrawn before completion",
	})
	if len(withdrawOut.Records) != 1 || withdrawOut.Records[0].EventID <= 0 {
		t.Fatalf("ledger.record withdrawn returned %+v, want one event", withdrawOut)
	}
	uB.CloseIssue()
	refreshProject(t, h, p)

	ro = sizeDriftReadOnlySnapshot(t, h, p)
	h.Elapse(10 * time.Second)
	sizeDriftRequireUnchanged(t, h, p, ro, "ended unit check")
	list = listAnomalies(t, ownerA, p)
	if _, remainsB := findAnomaly(list, "size-drift", uB.ID); remainsB {
		t.Fatalf("unit B size-drift remains listed after withdrawal: %+v", list)
	}
	if a, foundA := findAnomaly(list, "size-drift", uA.ID); !foundA || a.ID != a4.ID {
		t.Fatalf("unit A size-drift after unit B withdrawal = %+v (found=%v), want unchanged %d", a, foundA, a4.ID)
	}
	rows = sizeDriftRows(t, h)
	if len(rows) != 4 {
		t.Fatalf("size-drift rows after unit B withdrawal = %+v, want four", rows)
	}
	if row := sizeDriftRowByID(t, rows, b1.ID); row.ClearedAt == nil {
		t.Fatalf("unit B row after withdrawal = %+v, want cleared", row)
	}
	if row := sizeDriftRowByID(t, rows, a4.ID); row.ClearedAt != nil {
		t.Fatalf("unit A row after unit B withdrawal = %+v, want still active", row)
	}
	requireNoAnomalyNotices(t, h, mailA, mailB, mailC, engA, engB, engC)
}

func mustItemID(t *testing.T, id string) int64 {
	t.Helper()
	parsed, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", id, err)
	}
	return parsed
}

func sizeDriftRowsByKey(rows []sizeDriftAnomalyRow, key string) []sizeDriftAnomalyRow {
	out := make([]sizeDriftAnomalyRow, 0, 1)
	for _, row := range rows {
		if row.Key == key {
			out = append(out, row)
		}
	}
	return out
}

func sizeDriftRowByID(t *testing.T, rows []sizeDriftAnomalyRow, id int64) sizeDriftAnomalyRow {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("anomalies %+v have no ID %d", rows, id)
	return sizeDriftAnomalyRow{}
}
