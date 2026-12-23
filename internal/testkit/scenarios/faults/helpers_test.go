package faults

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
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
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const (
	projectName = "acme/widget"
	ownerA      = "architect-a"
	ownerB      = "architect-b"
	engineer    = "engineer-1"
)

func fullConfig(poll, interval, grace time.Duration) testkit.Option {
	return testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = poll
		c.Reconcile.Interval = interval
		c.Reconcile.Grace = grace
		c.LogLevel = "error"
	})
}

func startHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, opts...)
	h.Start()
	return h
}

func projectID(t *testing.T, h *testkit.Harness, name string) external.ProjectID {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var id external.ProjectID
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		p, findErr := ext.Find(tx, name)
		if findErr != nil {
			return findErr
		}
		id = p.ID
		return nil
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", name, err)
	}
	return id
}

func outages(t *testing.T, h *testkit.Harness, name string) []external.Outage {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	id := projectID(t, h, name)
	var list []external.Outage
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		list, readErr = ext.Outages(tx, id, time.Time{})
		return readErr
	})
	if err != nil {
		t.Fatalf("reading outages for %q: %v", name, err)
	}
	return list
}

func openOutage(outages []external.Outage, source external.Source) (external.Outage, bool) {
	for _, o := range outages {
		if o.Source == source && o.To.IsZero() {
			return o, true
		}
	}
	return external.Outage{}, false
}

func ledgerItem(t *testing.T, h *testkit.Harness, id string) ledger.Item {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item id %q: %v", id, err)
	}
	svc := testkit.Resolve[ledger.Service](h)
	var item ledger.Item
	err = dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = svc.Get(tx, ledger.ItemID(n))
		return getErr
	})
	if err != nil {
		t.Fatalf("reading ledger item %s: %v", id, err)
	}
	return item
}

func landingIterationState(t *testing.T, h *testkit.Harness, pid external.ProjectID, id string, afterSeq int64) (ledger.Item, []ledger.EventRecord, []external.TargetCommit, int, int64) {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item id %q: %v", id, err)
	}
	led := testkit.Resolve[ledger.Service](h)
	ext := testkit.Resolve[external.Service](h)
	var item ledger.Item
	var events []ledger.EventRecord
	var commits []external.TargetCommit
	var moved int
	latest := afterSeq
	err = dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		item, readErr = led.Get(tx, ledger.ItemID(n))
		if readErr != nil {
			return readErr
		}
		events, readErr = led.Events(tx, ledger.ItemID(n))
		if readErr != nil {
			return readErr
		}
		commits, readErr = ext.TargetCommits(tx, pid)
		if readErr != nil {
			return readErr
		}
		after := afterSeq
		for {
			batch, changeErr := ext.Changes(tx, after, 100)
			if changeErr != nil {
				return changeErr
			}
			if len(batch) == 0 {
				return nil
			}
			for _, change := range batch {
				if change.Kind == external.ChangeTargetMoved {
					moved++
				}
				if change.Seq > latest {
					latest = change.Seq
				}
			}
			after = batch[len(batch)-1].Seq
			if len(batch) < 100 {
				return nil
			}
		}
	})
	if err != nil {
		t.Fatalf("reading landing iteration state for %s: %v", id, err)
	}
	return item, events, commits, moved, latest
}

func factsOf(t *testing.T, h *testkit.Harness, name string) external.Facts {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	id := projectID(t, h, name)
	var facts external.Facts
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		facts, readErr = ext.Facts(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("reading facts for %q: %v", name, err)
	}
	return facts
}

func targetCommitsOf(t *testing.T, h *testkit.Harness, name string) []external.TargetCommit {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	id := projectID(t, h, name)
	var commits []external.TargetCommit
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		commits, readErr = ext.TargetCommits(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("reading target commits for %q: %v", name, err)
	}
	return commits
}

func externalChanges(t *testing.T, h *testkit.Harness) []external.Change {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var changes []external.Change
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		after := int64(0)
		for {
			batch, readErr := ext.Changes(tx, after, 100)
			if readErr != nil {
				return readErr
			}
			if len(batch) == 0 {
				return nil
			}
			changes = append(changes, batch...)
			after = batch[len(batch)-1].Seq
		}
	})
	if err != nil {
		t.Fatalf("reading external changes: %v", err)
	}
	return changes
}

func externalChangesOfProject(t *testing.T, h *testkit.Harness, pid external.ProjectID) []external.Change {
	t.Helper()
	all := externalChanges(t, h)
	out := make([]external.Change, 0, len(all))
	for _, c := range all {
		if c.ProjectID == pid {
			out = append(out, c)
		}
	}
	return out
}

func anomaliesOfKind(list []scene.Anomaly, kind string) []scene.Anomaly {
	var out []scene.Anomaly
	for _, a := range list {
		if a.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

func sortedNames(names []string) []string {
	out := append([]string(nil), names...)
	sort.Strings(out)
	return out
}

func issue(t *testing.T, h *testkit.Harness, name string, number int) fakegithub.Issue {
	t.Helper()
	for _, it := range h.GitHub().Issues(name) {
		if it.Number == number {
			return it
		}
	}
	t.Fatalf("FakeGitHub has no issue %d for %q", number, name)
	return fakegithub.Issue{}
}

type toolResult struct {
	Status int
	Code   string
	Body   json.RawMessage
	Err    error
}

func parseLedgerCreateID(t *testing.T, s *testkit.FakeSession, project string, item map[string]any) string {
	t.Helper()
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	s.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{item},
	}, &out)
	if len(out.Items) == 0 {
		t.Fatalf("ledger.create returned no item")
	}
	return strconv.FormatInt(out.Items[0].ID, 10)
}

func taskWithoutIssue(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, project, title string) string {
	t.Helper()
	return parseLedgerCreateID(t, s, project, map[string]any{"kind": "task", "title": title})
}

// callTool invokes one tool through a FakeSession's MCP client, the same path
// a real session uses, without reloading the tool schemas on every call. It
// returns the raw result for high-frequency setup and fault-injection calls;
// assertions use FakeSession helpers unless noted. args is the tool's own
// argument object; tools whose schema wraps arguments in body receive that
// wrapper here.
func callTool(t testing.TB, s *testkit.FakeSession, tool string, args map[string]any) toolResult {
	t.Helper()
	if s == nil {
		t.Fatalf("callTool: session is nil for %s", tool)
	}
	arguments := args
	if toolTakesBody(tool) {
		if arguments == nil {
			arguments = map[string]any{}
		}
		arguments = map[string]any{"body": arguments}
	}
	res := s.CallRaw(tool, arguments)
	return toolResult{Status: res.Status, Code: res.Code, Body: res.Body, Err: res.Err}
}

func toolTakesBody(tool string) bool {
	switch tool {
	case "session.register", "ledger.create", "ledger.record", "ledger.delete", "reconcile.dismiss":
		return true
	default:
		return false
	}
}

// fastSession connects and registers a session through the session tool, for
// opening setup.
func fastSession(t testing.TB, h *testkit.Harness, project, name string) *testkit.FakeSession {
	t.Helper()
	sum := sha256.Sum256([]byte(project + "/" + name))
	s := h.Connect(hex.EncodeToString(sum[:]))
	res := callTool(t, s, "session.register", map[string]any{
		"name":      name,
		"takeover":  true,
		"project":   project,
		"directory": h.Repo(project).Path(),
	})
	if err := toolCallError("session.register", res); err != nil {
		t.Fatalf("fastSession: %v", err)
	}
	return s
}

// createItemREST creates one ledger item through the ledger.create tool and
// returns its ID.
func createItemREST(t testing.TB, h *testkit.Harness, s *testkit.FakeSession, project string, item map[string]any) string {
	t.Helper()
	res := callTool(t, s, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create fixture item",
		"items":   []map[string]any{item},
	})
	if err := toolCallError("ledger.create", res); err != nil {
		t.Fatalf("createItemREST: %v", err)
	}
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil || len(out.Items) == 0 {
		t.Fatalf("createItemREST: bad response %s: %v", res.Body, err)
	}
	return strconv.FormatInt(out.Items[0].ID, 10)
}

func recordREST(t testing.TB, h *testkit.Harness, s *testkit.FakeSession, args map[string]any) {
	t.Helper()
	res := callTool(t, s, "ledger.record", args)
	if err := toolCallError("ledger.record", res); err != nil {
		t.Fatalf("recordREST: %v", err)
	}
}

// listNotificationsREST reads notify.events through the session's MCP client and
// follows more pages. It returns the same notification fields as
// FakeSession.Notifications.
func listNotificationsREST(t testing.TB, s *testkit.FakeSession, after int64) []testkit.Notification {
	t.Helper()
	var out []testkit.Notification
	cursor := after
	for {
		var args map[string]any
		if cursor != 0 {
			args = map[string]any{"after": cursor}
		}
		res := callTool(t, s, "notify.events", args)
		if err := toolCallError("notify.events", res); err != nil {
			t.Fatalf("listNotificationsREST: %v", err)
		}
		var page struct {
			Notifications []testkit.Notification `json:"notifications"`
			Last          int64                  `json:"last"`
			More          bool                   `json:"more"`
		}
		if err := json.Unmarshal(res.Body, &page); err != nil {
			t.Fatalf("decoding notify.events response %s: %v", res.Body, err)
		}
		out = append(out, page.Notifications...)
		if !page.More {
			break
		}
		if page.Last <= cursor {
			t.Fatalf("notify.events reported more after %d but last is %d", cursor, page.Last)
		}
		cursor = page.Last
	}
	return out
}

// listAnomaliesREST reads reconcile.list through the session's MCP client and
// returns the same anomaly fields as scene.Anomalies.
func listAnomaliesREST(t testing.TB, s *testkit.FakeSession, project string) []scene.Anomaly {
	t.Helper()
	var args map[string]any
	if project != "" {
		args = map[string]any{"project": project}
	}
	res := callTool(t, s, "reconcile.list", args)
	if err := toolCallError("reconcile.list", res); err != nil {
		t.Fatalf("listAnomaliesREST: %v", err)
	}
	var out struct {
		Anomalies []struct {
			ID         int64           `json:"id"`
			Since      time.Time       `json:"since"`
			Kind       string          `json:"kind"`
			Item       json.RawMessage `json:"item"`
			Text       string          `json:"text"`
			Recipients []string        `json:"recipients"`
		} `json:"anomalies"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding reconcile.list response %s: %v", res.Body, err)
	}
	result := make([]scene.Anomaly, 0, len(out.Anomalies))
	for _, a := range out.Anomalies {
		item := ""
		trimmed := strings.TrimSpace(string(a.Item))
		if trimmed != "" && trimmed != "null" {
			var asString string
			if err := json.Unmarshal(a.Item, &asString); err == nil {
				item = asString
			} else {
				var obj struct {
					ID json.RawMessage `json:"id"`
				}
				if err := json.Unmarshal(a.Item, &obj); err == nil && len(obj.ID) > 0 {
					item = strings.TrimSpace(string(obj.ID))
				} else {
					item = trimmed
				}
			}
		}
		result = append(result, scene.Anomaly{
			ID:         a.ID,
			Since:      a.Since,
			Kind:       a.Kind,
			Item:       item,
			Text:       a.Text,
			Recipients: append([]string(nil), a.Recipients...),
		})
	}
	return result
}
