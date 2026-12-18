package content

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const defaultStep = time.Minute

func writeRulesFile(t *testing.T, path, content string) {
	t.Helper()
	text := "status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"
	if content != "" {
		text += "content:\n" + content
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("writing rules file %s: %v", path, err)
	}
}

func rulesPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "rules.yaml")
}

func startHarness(t *testing.T, rules string) *testkit.Harness {
	t.Helper()
	return startHarnessWithGrace(t, rules, 0, defaultStep)
}

func startHarnessWithGrace(t *testing.T, rules string, grace, every time.Duration) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithRules(rules),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = every
			c.Reconcile.Interval = every
			c.Reconcile.Grace = grace
		}),
	)
	h.Start()
	return h
}

func establishBaseline(t *testing.T, h *testkit.Harness, step time.Duration) {
	t.Helper()
	h.Settle()
	h.Elapse(step)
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

type recordOutput struct {
	Records []struct {
		EventID int64 `json:"event_id"`
	} `json:"records"`
}

func recordEvent(t *testing.T, s *testkit.FakeSession, event string, item int64, fields map[string]any) int64 {
	t.Helper()
	args := map[string]any{
		"items": []string{strconv.FormatInt(item, 10)},
		"event": event,
	}
	for key, value := range fields {
		args[key] = value
	}
	var out recordOutput
	s.Do(t, "ledger.record", args, &out)
	if len(out.Records) != 1 || out.Records[0].EventID == 0 {
		t.Fatalf("ledger.record %s returned %+v, want one event", event, out)
	}
	return out.Records[0].EventID
}

type createOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

func createItem(t *testing.T, s *testkit.FakeSession, kind, title string, top map[string]any) int64 {
	t.Helper()
	args := map[string]any{
		"items": []map[string]any{{"kind": kind, "title": title}},
	}
	for key, value := range top {
		args[key] = value
	}
	var out createOutput
	s.Do(t, "ledger.create", args, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create returned %+v, want one item", out)
	}
	return out.Items[0].ID
}

func createUnit(t *testing.T, s *testkit.FakeSession, title string, withReason bool) int64 {
	t.Helper()
	var extra map[string]any
	if withReason {
		extra = map[string]any{"reason": "deliver " + title}
	}
	return createItem(t, s, "unit", title, extra)
}

func createWorkItem(t *testing.T, s *testkit.FakeSession, parent int64, title string) int64 {
	t.Helper()
	args := map[string]any{
		"items": []map[string]any{{
			"kind":   "work-item",
			"title":  title,
			"parent": strconv.FormatInt(parent, 10),
		}},
	}
	var out createOutput
	s.Do(t, "ledger.create", args, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create work item returned %+v, want one item", out)
	}
	return out.Items[0].ID
}

func correctEvent(t *testing.T, s *testkit.FakeSession, event int64, fields map[string]any) {
	t.Helper()
	args := map[string]any{
		"event": event,
		"why":   "correct reported content",
	}
	for key, value := range fields {
		args[key] = value
	}
	s.Do(t, "ledger.correct", args, nil)
}

func deleteEvent(t *testing.T, s *testkit.FakeSession, event int64) {
	t.Helper()
	s.Do(t, "ledger.delete", map[string]any{
		"event":  event,
		"reason": "recorded by mistake",
	}, nil)
}

func itemEvents(t *testing.T, h *testkit.Harness, item int64) []ledger.EventRecord {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var out []ledger.EventRecord
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var err error
		out, err = svc.Events(tx, ledger.ItemID(item))
		return err
	})
	if err != nil {
		t.Fatalf("loading events of item %d: %v", item, err)
	}
	return out
}

func createdEventID(t *testing.T, h *testkit.Harness, item int64) int64 {
	t.Helper()
	events := itemEvents(t, h, item)
	if len(events) == 0 || events[0].Event != ledger.EventCreated {
		t.Fatalf("item %d events = %+v, want created first", item, events)
	}
	return int64(events[0].ID)
}

func eventIDFor(t *testing.T, h *testkit.Harness, item int64, event ledger.Event) int64 {
	t.Helper()
	for _, rec := range itemEvents(t, h, item) {
		if rec.Event == event {
			return int64(rec.ID)
		}
	}
	t.Fatalf("item %d has no %s event: %+v", item, event, itemEvents(t, h, item))
	return 0
}

func itemStatus(t *testing.T, h *testkit.Harness, item int64) ledger.Item {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var got ledger.Item
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var err error
		got, err = svc.Get(tx, ledger.ItemID(item))
		return err
	})
	if err != nil {
		t.Fatalf("loading item %d: %v", item, err)
	}
	return got
}

func waitItemStatus(t *testing.T, h *testkit.Harness, item int64, want ledger.Event, step time.Duration) {
	t.Helper()
	for attempt := 0; attempt < 8; attempt++ {
		if got := itemStatus(t, h, item); got.Status == want {
			return
		}
		h.Elapse(step)
	}
	t.Fatalf("item %d status = %s, want %s", item, itemStatus(t, h, item).Status, want)
}

func eventSize(t *testing.T, h *testkit.Harness, event int64) ledger.Size {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var size ledger.Size
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		size = svc.SizeOf(tx, ledger.EventID(event))
		return nil
	})
	if err != nil {
		t.Fatalf("reading size of event %d: %v", event, err)
	}
	return size
}

func waitSizeReady(t *testing.T, h *testkit.Harness, event int64, step time.Duration) ledger.Size {
	t.Helper()
	var last ledger.Size
	for attempt := 0; attempt < 8; attempt++ {
		last = eventSize(t, h, event)
		if last.State == ledger.SizeReady {
			return last
		}
		if last.State == ledger.SizeNoCommits || last.State == ledger.SizeUnavailable {
			t.Fatalf("event %d size = %+v, want ready", event, last)
		}
		h.Elapse(step)
	}
	t.Fatalf("event %d size = %+v, want ready", event, last)
	return ledger.Size{}
}

func contentAnomalies(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project string) []scene.Anomaly {
	t.Helper()
	h.Settle()
	all := scene.Anomalies(t, s, project)
	out := make([]scene.Anomaly, 0, len(all))
	for _, anomaly := range all {
		if anomaly.Kind == "content-incorrect" {
			out = append(out, anomaly)
		}
	}
	return out
}

func dismissAnomaly(t *testing.T, s *testkit.FakeSession, id int64, reason string) {
	t.Helper()
	s.Do(t, "reconcile.dismiss", map[string]any{
		"ids":    []int64{id},
		"reason": reason,
	}, nil)
}

func anomalyNotice(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, anomalyID int64) testkit.Notification {
	t.Helper()
	for _, notice := range scene.Received(t, h, s, 0) {
		if notice.Event == "anomaly" && slices.Contains(notice.Anomalies, anomalyID) {
			return notice
		}
	}
	t.Fatalf("no anomaly notification for anomaly %d", anomalyID)
	return testkit.Notification{}
}

func qualitySince(t *testing.T, h *testkit.Harness, project string, since time.Time) reconcile.Quality {
	t.Helper()
	svc := testkit.Resolve[reconcile.Service](h)
	var got reconcile.Quality
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var err error
		got, err = svc.ContentQuality(tx, projectID(t, h, project), since)
		return err
	})
	if err != nil {
		t.Fatalf("ContentQuality(%q, %v): %v", project, since, err)
	}
	return got
}

func contentBaseline(t *testing.T, h *testkit.Harness) (int64, bool) {
	t.Helper()
	var rows []struct {
		Seq int64
	}
	if err := h.DB().Raw(`SELECT seq FROM reconcile_positions WHERE name = 'content' AND project_id = 0`).Scan(&rows).Error; err != nil {
		t.Fatalf("loading content baseline: %v", err)
	}
	if len(rows) == 0 {
		return 0, false
	}
	return rows[0].Seq, true
}

func maxEventID(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var max int64
	if err := h.DB().Raw(`SELECT COALESCE(MAX(id), 0) FROM events`).Scan(&max).Error; err != nil {
		t.Fatalf("loading max event ID: %v", err)
	}
	return max
}

func requireRecipients(t *testing.T, got, want []string) {
	t.Helper()
	gs := slices.Clone(got)
	ws := slices.Clone(want)
	slices.Sort(gs)
	slices.Sort(ws)
	if !slices.Equal(gs, ws) {
		t.Fatalf("recipients = %v, want %v", got, want)
	}
}

func cleanupBranch(t *testing.T, h *testkit.Harness, project, branch, worktree string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	if worktree != "" {
		if _, err := repo.Git(repo.Path(), "worktree", "remove", "--force", worktree); err != nil {
			t.Fatalf("removing worktree %s: %v", worktree, err)
		}
	}
	if _, err := repo.Git(repo.Path(), "branch", "-D", branch); err != nil {
		t.Fatalf("deleting branch %s: %v", branch, err)
	}
}
