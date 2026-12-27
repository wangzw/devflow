package anomalies

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const (
	projectA = "acme/widget"
	projectB = "acme/gadget"

	ownerName    = "architect-a"
	ownerBName   = "architect-b"
	assigneeName = "engineer-1"
)

func fiveMinuteConfig(grace time.Duration) testkit.Option {
	return testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
		if grace > 0 {
			c.Reconcile.Grace = grace
		}
	})
}

// longPollConfig enlarges both intervals; tests using it trigger observation
// with external.Refresh after changing GitHub, git or branch state.
func longPollConfig(grace time.Duration) testkit.Option {
	return testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 48 * time.Hour
		c.Reconcile.Interval = 5 * time.Minute
		if grace > 0 {
			c.Reconcile.Grace = grace
		}
	})
}

func newStartedHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, opts...)
	h.Start()
	return h
}

// advanceChunks advances the clock in chunks no larger than maxChunk, settling
// after each, so the service never records the gap as downtime.
func advanceChunks(t *testing.T, h *testkit.Harness, total, maxChunk time.Duration) {
	t.Helper()
	h.Settle()
	for total > 0 {
		step := total
		if step > maxChunk {
			step = maxChunk
		}
		h.Clock().Advance(step)
		h.Settle()
		total -= step
	}
}

func sessionFor(h *testkit.Harness, project, name string) *testkit.FakeSession {
	return h.Session(project, name)
}

func projectID(t *testing.T, h *testkit.Harness, project string) external.ProjectID {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var found external.Project
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var err error
		found, err = ext.Find(tx, project)
		return err
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", project, err)
	}
	return found.ID
}

func refreshProject(t *testing.T, h *testkit.Harness, project string) {
	t.Helper()
	h.Settle()
	ext := testkit.Resolve[external.Service](h)
	if err := ext.Refresh(context.Background(), projectID(t, h, project)); err != nil {
		t.Fatalf("refreshing project %q: %v", project, err)
	}
	h.Settle()
}

func itemByID(t *testing.T, h *testkit.Harness, id string) ledger.Item {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", id, err)
	}
	svc := testkit.Resolve[ledger.Service](h)
	var item ledger.Item
	err = dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = svc.Get(tx, ledger.ItemID(n))
		return getErr
	})
	if err != nil {
		t.Fatalf("reading ledger item %s: %v", id, err)
	}
	return item
}

func callRaw(t testing.TB, s *testkit.FakeSession, tool string, args map[string]any, body bool, out any) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	if body {
		args = map[string]any{"body": args}
	}
	r := s.CallRaw(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != 200 {
		t.Fatalf("tool %s failed with status %d and code %q; body %s", tool, r.Status, r.Code, r.Body)
	}
	if out != nil {
		r.Decode(t, out)
	}
}

type anomalyListOutput struct {
	Anomalies []struct {
		ID         int64           `json:"id"`
		Since      time.Time       `json:"since"`
		Kind       string          `json:"kind"`
		Item       json.RawMessage `json:"item"`
		Text       string          `json:"text"`
		Recipients []string        `json:"recipients"`
	} `json:"anomalies"`
}

func listAnomalies(t testing.TB, s *testkit.FakeSession, project string) []scene.Anomaly {
	t.Helper()
	args := map[string]any{}
	if project != "" {
		args["project"] = project
	}
	var out anomalyListOutput
	callRaw(t, s, "reconcile.list", args, false, &out)
	result := make([]scene.Anomaly, 0, len(out.Anomalies))
	for _, a := range out.Anomalies {
		result = append(result, scene.Anomaly{
			ID:         a.ID,
			Since:      a.Since,
			Kind:       a.Kind,
			Item:       anomalyItemRef(a.Item),
			Text:       a.Text,
			Recipients: append([]string(nil), a.Recipients...),
		})
	}
	return result
}

func anomalyItemRef(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString
	}
	var asObject struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(raw, &asObject); err == nil && len(asObject.ID) > 0 {
		if scalar := scalarJSON(asObject.ID); scalar != "" {
			return scalar
		}
	}
	if scalar := scalarJSON(raw); scalar != "" {
		return scalar
	}
	return trimmed
}

func scalarJSON(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return trimmed
}

func received(t testing.TB, h *testkit.Harness, s *testkit.FakeSession, after int64) []testkit.Notification {
	t.Helper()
	h.Settle()
	var out []testkit.Notification
	cursor := after
	for {
		args := map[string]any{}
		if cursor != 0 {
			args["after"] = cursor
		}
		var list testkit.NotificationList
		callRaw(t, s, "notify.events", args, false, &list)
		out = append(out, list.Notifications...)
		if !list.More {
			break
		}
		if list.Last <= cursor {
			t.Fatalf("notify.events reported more after %d but last is %d", cursor, list.Last)
			break
		}
		cursor = list.Last
	}
	return out
}

type createOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

func createLedgerItem(t *testing.T, h *testkit.Harness, project string, s *testkit.FakeSession, item map[string]any) string {
	t.Helper()
	var out createOutput
	callRaw(t, s, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{item},
	}, true, &out)
	if len(out.Items) == 0 {
		t.Fatalf("ledger.create returned no item")
	}
	return strconv.FormatInt(out.Items[0].ID, 10)
}

// createLedgerItemWithReason creates one item with the reason the shipped
// content rules require on task and unit creations.
func createLedgerItemWithReason(t *testing.T, h *testkit.Harness, project string, s *testkit.FakeSession, item map[string]any) string {
	t.Helper()
	var out createOutput
	callRaw(t, s, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create fixture item",
		"items":   []map[string]any{item},
	}, true, &out)
	if len(out.Items) == 0 {
		t.Fatalf("ledger.create returned no item")
	}
	return strconv.FormatInt(out.Items[0].ID, 10)
}

type recordOutput struct {
	Records []struct {
		EventID int64 `json:"event_id"`
		Item    struct {
			ID int64 `json:"id"`
		} `json:"item"`
	} `json:"records"`
}

func recordLedgerEvent(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, itemID string, fields map[string]any) recordOutput {
	t.Helper()
	args := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		args[k] = v
	}
	args["items"] = []string{itemID}
	var out recordOutput
	callRaw(t, s, "ledger.record", args, true, &out)
	return out
}

type unitChildrenOutput struct {
	Children []struct {
		ID     int64  `json:"id"`
		Kind   string `json:"kind"`
		Status string `json:"status"`
	} `json:"children"`
}

// finishUnitWorkItems records completed, or withdrawn when event is
// ledger.EventWithdrawn, on every direct work item of unit that has not ended,
// so fixtures whose unit is submitted or ended keep their work items finished.
func finishUnitWorkItems(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, unit string, event ledger.Event) {
	t.Helper()
	if event != ledger.EventCompleted && event != ledger.EventWithdrawn {
		t.Fatalf("finishUnitWorkItems event = %s, want completed or withdrawn", event)
	}
	var out unitChildrenOutput
	callRaw(t, s, "ledger.show", map[string]any{"project": project, "item": unit}, false, &out)
	for _, child := range out.Children {
		if child.Kind != string(ledger.KindWorkItem) {
			continue
		}
		if child.Status == ledger.EventCompleted.Label() || child.Status == ledger.EventWithdrawn.Label() {
			continue
		}
		fields := map[string]any{"event": string(event)}
		if event == ledger.EventWithdrawn {
			fields["note"] = "work item withdrawn with its unit"
		}
		recordLedgerEvent(t, h, s, strconv.FormatInt(child.ID, 10), fields)
	}
}

var _ = scene.Received

type mailbox struct {
	s     *testkit.FakeSession
	after int64
	seen  []testkit.Notification
}

func newMailbox(s *testkit.FakeSession) *mailbox {
	return &mailbox{s: s}
}

func (m *mailbox) fetch(t *testing.T, h *testkit.Harness) []testkit.Notification {
	t.Helper()
	got := received(t, h, m.s, m.after)
	for _, n := range got {
		if n.Number > m.after {
			m.after = n.Number
		}
	}
	m.seen = append(m.seen, got...)
	return got
}

func (m *mailbox) anomalies(t *testing.T, h *testkit.Harness) []testkit.Notification {
	t.Helper()
	got := m.fetch(t, h)
	var out []testkit.Notification
	for _, n := range got {
		if n.Event == "anomaly" {
			out = append(out, n)
		}
	}
	return out
}

func anomalyKinds(list []scene.Anomaly) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Kind)
	}
	return out
}

func findAnomaly(list []scene.Anomaly, kind, item string) (scene.Anomaly, bool) {
	for _, a := range list {
		if a.Kind == kind && (item == "" || a.Item == item) {
			return a, true
		}
	}
	return scene.Anomaly{}, false
}

func requireAnomaly(t *testing.T, list []scene.Anomaly, kind, item, textPart string) scene.Anomaly {
	t.Helper()
	a, ok := findAnomaly(list, kind, item)
	if !ok {
		t.Fatalf("anomalies %v have no kind %q for item %q; want kinds %v", list, kind, item, anomalyKinds(list))
	}
	if textPart != "" && !strings.Contains(a.Text, textPart) {
		t.Fatalf("anomaly %s text %q does not contain %q", kind, a.Text, textPart)
	}
	return a
}

func anomalyIDs(list []scene.Anomaly) []int64 {
	out := make([]int64, 0, len(list))
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

func containsID(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func recipientNames(recipients []string) map[string]bool {
	out := make(map[string]bool, len(recipients))
	for _, r := range recipients {
		out[r] = true
	}
	return out
}

func requireRecipients(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("recipients = %v, want %v", got, want)
	}
	set := recipientNames(got)
	for _, name := range want {
		if !set[name] {
			t.Fatalf("recipients = %v, want %v", got, want)
		}
	}
}

func requireAnomalyNotice(t *testing.T, notes []testkit.Notification, id int64, wantRecipients []string) testkit.Notification {
	t.Helper()
	for _, n := range notes {
		if n.Event == "anomaly" && containsID(n.Anomalies, id) {
			if len(n.Recipients) != len(wantRecipients) {
				t.Fatalf("notice %d recipients = %v, want %v", n.Number, n.Recipients, wantRecipients)
			}
			set := recipientNames(n.Recipients)
			for _, name := range wantRecipients {
				if !set[name] {
					t.Fatalf("notice %d recipients = %v, want %v", n.Number, n.Recipients, wantRecipients)
				}
			}
			return n
		}
	}
	t.Fatalf("no anomaly notice for anomaly %d in %+v", id, notes)
	return testkit.Notification{}
}

func issueFor(t *testing.T, h *testkit.Harness, project string, number int) fakegithub.Issue {
	t.Helper()
	for _, issue := range h.GitHub().Issues(project) {
		if issue.Number == number {
			return issue
		}
	}
	t.Fatalf("FakeGitHub has no issue %d for %q", number, project)
	return fakegithub.Issue{}
}

func setIssueClosed(t *testing.T, h *testkit.Harness, project string, number int) {
	t.Helper()
	issue := issueFor(t, h, project, number)
	now := h.Clock().Now().UTC().Truncate(time.Second)
	issue.State = "closed"
	issue.ClosedAt = now
	issue.UpdatedAt = now
	h.GitHub().SetIssue(project, issue)
}

func setIssueReopened(t *testing.T, h *testkit.Harness, project string, number int, closeFirst bool) {
	t.Helper()
	now := h.Clock().Now().UTC().Truncate(time.Second)
	if closeFirst {
		setIssueClosed(t, h, project, number)
	}
	issue := issueFor(t, h, project, number)
	issue.State = "open"
	issue.ClosedAt = time.Time{}
	issue.ReopenedAt = append(append([]time.Time(nil), issue.ReopenedAt...), now)
	issue.UpdatedAt = now
	h.GitHub().SetIssue(project, issue)
}

func deleteLocalBranch(t *testing.T, h *testkit.Harness, repo *testkit.SandboxRepo, dir, branch string) {
	t.Helper()
	h.Settle()
	out, err := repo.Git(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("reading current branch in %s: %v", dir, err)
	}
	if strings.TrimSpace(out) == branch {
		if _, err := repo.Git(dir, "checkout", "-q", "main"); err != nil {
			t.Fatalf("leaving branch %s: %v", branch, err)
		}
	}
	if _, err := repo.Git(dir, "branch", "-D", branch); err != nil {
		t.Fatalf("deleting local branch %s: %v", branch, err)
	}
}

func deleteRemoteBranch(t *testing.T, h *testkit.Harness, repo *testkit.SandboxRepo, dir, branch string) {
	t.Helper()
	h.Settle()
	if _, err := repo.Git(dir, "push", "-q", "origin", "--delete", branch); err != nil {
		t.Fatalf("deleting remote branch %s: %v", branch, err)
	}
}

func deleteBranch(t *testing.T, h *testkit.Harness, repo *testkit.SandboxRepo, dir, branch string) {
	t.Helper()
	if _, ok := repo.RemoteHeads()[branch]; ok {
		deleteRemoteBranch(t, h, repo, dir, branch)
	}
	out, err := repo.Git(dir, "branch", "--list", branch)
	if err != nil {
		t.Fatalf("listing local branch %s: %v", branch, err)
	}
	if strings.TrimSpace(out) != "" {
		deleteLocalBranch(t, h, repo, dir, branch)
	}
}

func landKeepingWorkBranch(t *testing.T, h *testkit.Harness, project string, u *scene.Unit) {
	t.Helper()
	repo := h.Repo(project)
	h.Settle()
	repo.Land(u.Segment)
	deleteBranch(t, h, repo, repo.Path(), u.Segment)
	refreshProject(t, h, project)
	if item := itemByID(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit %s status after landing = %s, want landed", u.ID, item.Status)
	}
}

func createWorkBranch(t *testing.T, h *testkit.Harness, repo *testkit.SandboxRepo, branch, file string) string {
	t.Helper()
	h.Settle()
	dir := repo.Path()
	cur, err := repo.Git(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("reading current branch: %v", err)
	}
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch); err != nil {
		t.Fatalf("creating branch %s: %v", branch, err)
	}
	commit := repo.Commit(dir, map[string]string{file: branch + "\n"})
	if _, err := repo.Git(dir, "checkout", "-q", strings.TrimSpace(cur)); err != nil {
		t.Fatalf("restoring branch %s: %v", strings.TrimSpace(cur), err)
	}
	repo.Push(dir, branch)
	return commit
}

func hostRulesPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("locating the rules file: runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "skills", "devflow-workflow", "rules.yaml")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("locating the rules file: go.mod not found above %s", filepath.Dir(file))
		}
		dir = parent
	}
}

func copyRulesFile(t *testing.T) string {
	return copyRulesFileEdited(t, nil)
}

func copyRulesFileEdited(t *testing.T, edit func(string) string) string {
	t.Helper()
	data, err := os.ReadFile(hostRulesPath(t))
	if err != nil {
		t.Fatalf("reading shipped rules: %v", err)
	}
	text := string(data)
	if edit != nil {
		text = edit(text)
	}
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("writing temporary rules file: %v", err)
	}
	return path
}

// relaxedDispatchRulesFile copies the shipped rules and relaxes only the
// dispatched -> started rule so scenarios that advance the clock in 5-minute
// steps do not raise dispatch-overdue anomalies.
func relaxedDispatchRulesFile(t *testing.T) string {
	t.Helper()
	const (
		shipped = "{after: dispatched, expect: [started], limit: 3x, at-least: 5m, tell: [owner, assignee]}"
		relaxed = "{after: dispatched, expect: [started], limit: 24h, tell: [owner, assignee]}"
	)
	return copyRulesFileEdited(t, func(text string) string {
		if !strings.Contains(text, shipped) {
			t.Fatalf("shipped rules do not contain the expected dispatched rule %q", shipped)
		}
		return strings.Replace(text, shipped, relaxed, 1)
	})
}

func snapshotWorld(t *testing.T, h *testkit.Harness, project string) string {
	t.Helper()
	repo := h.Repo(project)
	repoPath := repo.Path()
	led := testkit.Resolve[ledger.Service](h)
	pid := projectID(t, h, project)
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
		for _, it := range items {
			evs, evErr := led.Events(tx, it.ID)
			if evErr != nil {
				return evErr
			}
			events[fmt.Sprint(it.ID)] = evs
			deps, depErr := led.Dependencies(tx, it.ID)
			if depErr != nil {
				return depErr
			}
			dependencies[fmt.Sprint(it.ID)] = deps
		}
		decisions, decErr := led.Decisions(tx, ledger.Filter{Project: pid})
		if decErr != nil {
			return decErr
		}
		pendings, pendErr := led.Pendings(tx, ledger.Filter{Project: pid})
		if pendErr != nil {
			return pendErr
		}
		metrics, metricErr := led.Metrics(tx, ledger.Filter{Project: pid})
		if metricErr != nil {
			return metricErr
		}
		changes, changeErr := allLedgerChanges(tx, led)
		if changeErr != nil {
			return changeErr
		}
		lastSeq, seqErr := led.LastSeq(tx)
		if seqErr != nil {
			return seqErr
		}
		branches, branchErr := led.RegisteredBranches(tx, pid)
		if branchErr != nil {
			return branchErr
		}
		parts["items"] = items
		parts["events"] = events
		parts["dependencies"] = dependencies
		parts["decisions"] = decisions
		parts["pendings"] = pendings
		parts["metrics"] = metrics
		parts["changes"] = changes
		parts["last_seq"] = lastSeq
		parts["registered_branches"] = branches
		return nil
	})
	if err != nil {
		t.Fatalf("reading ledger for snapshot: %v", err)
	}
	parts["ledger_tables"] = ledgerTablesDump(t, h)
	encoded, err := json.Marshal(parts)
	if err != nil {
		t.Fatalf("encoding snapshot: %v", err)
	}
	return string(encoded)
}

func allLedgerChanges(tx *gorm.DB, svc ledger.Service) ([]ledger.Change, error) {
	after := int64(0)
	var out []ledger.Change
	for {
		batch, err := svc.Changes(tx, after, 100)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return out, nil
		}
		out = append(out, batch...)
		after = batch[len(batch)-1].Seq
	}
}

// ledgerTablesDump keeps the ledger's tables from dbtest.Dump, excluding
// reconcile and other modules' tables that are allowed to change.
func ledgerTablesDump(t *testing.T, h *testkit.Harness) string {
	t.Helper()
	ledgerTables := map[string]bool{
		"items":               true,
		"dependencies":        true,
		"events":              true,
		"event_causes":        true,
		"event_sizes":         true,
		"decisions":           true,
		"pending":             true,
		"waits":               true,
		"metrics":             true,
		"segment_commits":     true,
		"corrections":         true,
		"defect_origins":      true,
		"defect_origin_units": true,
		"ledger_changes":      true,
		"ledger_positions":    true,
	}
	dump := dbtest.Dump(t, h.DB())
	var out strings.Builder
	keep := false
	for _, line := range strings.SplitAfter(dump, "\n") {
		if strings.HasPrefix(line, "table \"") {
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "table \""), "\"")
			keep = ledgerTables[name]
		}
		if keep {
			out.WriteString(line)
		}
	}
	return out.String()
}
