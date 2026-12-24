// Package scene builds the starting state shared by the component-level
// scenarios: tasks, units, their issues, branches and ledger entries.
package scene

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// Options describes the unit NewUnit creates and how far it advances.
type Options struct {
	Title     string
	Parent    string           // parent task item ID
	DependsOn []map[string]any // ledger.create depends_on
	NoIssue   bool
	Dir       string       // clone or worktree receiving commits; empty uses the registered clone
	Until     ledger.Event // event to advance to; empty stops at created
	// DiscardUnlanded lets cleanup delete branches with commits not on the
	// target; without it such deletion fails instead.
	DiscardUnlanded bool
	// PlanDeclaredItems is the work item count reported in the plan metrics of
	// dispatched and replanned events. When zero, the scene creates one default
	// work item and reports 1; callers that create their own work items set the
	// count here so the scene does not add another.
	PlanDeclaredItems int
}

// Unit is a unit, its issue, work branch and merge segment.
type Unit struct {
	ID                 string // item ID, accepted by ledger tools
	Issue              int
	Branch, Commit     string // work branch and its tip
	Segment, Tip, Base string // merge segment branch, tip and base, present after boarding

	t         testing.TB
	h         *testkit.Harness
	itemID    ledger.ItemID
	project   string
	projectID external.ProjectID
	owner     *testkit.FakeSession
	assignee  *testkit.FakeSession
	parent    string
	dir       string
	target    string

	discardUnlanded bool

	state        ledger.Event
	ended        bool
	started      bool
	segments     []string // merge segment branches awaiting cleanup
	usedSegments []string // every merge segment name this unit has used

	hasIssue          bool
	issue             fakegithub.Issue
	statusLabel       string
	nonStatusLabels   []string
	reported          map[string]any
	planDeclaredItems int
}

// Anomaly is one entry returned by reconcile.list.
type Anomaly struct {
	ID         int64     `json:"id"`
	Since      time.Time `json:"since"`
	Kind       string    `json:"kind"`
	Item       string    `json:"item"` // item ID from the returned item.id, or empty
	Text       string    `json:"text"`
	Recipients []string  `json:"recipients"`
}

type ledgerCreateOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

// Task creates a task issue and its ledger item. It returns the item ID and
// issue number.
func Task(t testing.TB, h *testkit.Harness, project string, owner *testkit.FakeSession, title string) (id string, issue int) {
	t.Helper()
	if owner == nil {
		t.Fatalf("scene: Task requires an owner session")
		return "", 0
	}
	issue = nextIssue(t, h, project)
	now := h.Clock().Now().UTC()
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    issue,
		Title:     title,
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
	var out ledgerCreateOutput
	owner.Do(t, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create task " + title,
		"items": []map[string]any{{
			"kind":  "task",
			"title": title,
			"issue": issue,
		}},
	}, &out)
	if len(out.Items) == 0 {
		t.Fatalf("scene: ledger.create returned no task item")
		return "", issue
	}
	return strconv.FormatInt(out.Items[0].ID, 10), issue
}

// NewUnit creates the unit's issue (unless NoIssue) and ledger item, then
// advances it to Options.Until in the prescribed order. An empty Until leaves
// the unit at created; call To to continue.
func NewUnit(t testing.TB, h *testkit.Harness, project string, owner, assignee *testkit.FakeSession, o Options) *Unit {
	t.Helper()
	if owner == nil {
		t.Fatalf("scene: NewUnit requires an owner session")
		return nil
	}
	projectID, target := projectInfo(t, h, project)
	repo := h.Repo(project)
	dir := o.Dir
	if dir == "" {
		dir = repo.Path()
	}

	now := h.Clock().Now().UTC()
	issue := 0
	if !o.NoIssue {
		issue = nextIssue(t, h, project)
		h.GitHub().SetIssue(project, fakegithub.Issue{
			Number:    issue,
			Title:     o.Title,
			State:     "open",
			CreatedAt: now,
			UpdatedAt: now,
		})
	}

	item := map[string]any{
		"kind":  "unit",
		"title": o.Title,
	}
	if o.Parent != "" {
		item["parent"] = o.Parent
	}
	if !o.NoIssue {
		item["issue"] = issue
	}
	if len(o.DependsOn) > 0 {
		item["depends_on"] = o.DependsOn
	}
	var out ledgerCreateOutput
	owner.Do(t, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create unit " + o.Title,
		"items":   []map[string]any{item},
	}, &out)
	if len(out.Items) == 0 {
		t.Fatalf("scene: ledger.create returned no unit item")
		return nil
	}

	planDeclaredItems := o.PlanDeclaredItems
	if planDeclaredItems == 0 {
		planDeclaredItems = 1
	}
	u := &Unit{
		ID:                strconv.FormatInt(out.Items[0].ID, 10),
		Issue:             issue,
		t:                 t,
		h:                 h,
		itemID:            ledger.ItemID(out.Items[0].ID),
		project:           project,
		projectID:         projectID,
		owner:             owner,
		assignee:          assignee,
		parent:            o.Parent,
		dir:               dir,
		target:            target,
		discardUnlanded:   o.DiscardUnlanded,
		planDeclaredItems: planDeclaredItems,
		state:             ledger.EventCreated,
		hasIssue:          !o.NoIssue,
		nonStatusLabels:   nil,
	}
	if o.PlanDeclaredItems == 0 {
		owner.Do(t, "ledger.create", map[string]any{
			"project": project,
			"reason":  "plan work item for " + o.Title,
			"items": []map[string]any{{
				"kind":   "work-item",
				"title":  "Work item for " + o.Title,
				"parent": u.ID,
			}},
		}, nil)
	}
	if u.hasIssue {
		u.issue = fakegithub.Issue{
			Number:    issue,
			Title:     o.Title,
			State:     "open",
			CreatedAt: now,
			UpdatedAt: now,
		}
		u.captureNonStatusLabels()
	}

	if o.Until == "" || o.Until == ledger.EventCreated {
		return u
	}
	path, err := canonicalPath(o.Until)
	if err != nil {
		t.Fatalf("scene: unit %s: %v", u.ID, err)
		return u
	}
	for _, event := range path {
		if err := u.advance(event); err != nil {
			t.Fatalf("scene: advancing unit %s to %s: %v", u.ID, o.Until, err)
			return u
		}
	}
	return u
}

func canonicalPath(until ledger.Event) ([]ledger.Event, error) {
	dispatched := ledger.EventDispatched
	started := ledger.EventStarted
	submitted := ledger.EventSubmitted
	approved := ledger.EventApproved
	boarded := ledger.EventBoarded
	paths := map[ledger.Event][]ledger.Event{
		ledger.EventDispatched: {dispatched},
		ledger.EventStarted:    {dispatched, started},
		ledger.EventSubmitted:  {dispatched, started, submitted},
		ledger.EventReturned:   {dispatched, started, submitted, ledger.EventReturned},
		ledger.EventApproved:   {dispatched, started, submitted, approved},
		ledger.EventBoarded:    {dispatched, started, submitted, approved, boarded},
		ledger.EventUnboarded:  {dispatched, started, submitted, approved, boarded, ledger.EventUnboarded},
		ledger.EventLanded:     {dispatched, started, submitted, approved, boarded, ledger.EventLanded},
		ledger.EventCompleted:  {dispatched, started, submitted, approved, ledger.EventCompleted},
		ledger.EventWithdrawn:  {ledger.EventWithdrawn},
	}
	path, ok := paths[until]
	if !ok {
		return nil, fmt.Errorf("until event %q has no normal unit path", until)
	}
	return path, nil
}

func projectInfo(t testing.TB, h *testkit.Harness, project string) (external.ProjectID, string) {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var found external.Project
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var err error
		found, err = ext.Find(tx, project)
		return err
	})
	if err != nil {
		t.Fatalf("scene: finding project %q: %v", project, err)
		return 0, ""
	}
	target := found.Target
	if target == "" {
		target = "main"
	}
	return found.ID, target
}

// nextIssue chooses an issue number above every issue already recorded in the
// ledger for project and every issue stored in FakeGitHub, without assuming
// item IDs are contiguous. Reading items here is setup bookkeeping, not an
// assertion.
func nextIssue(t testing.TB, h *testkit.Harness, project string) int {
	t.Helper()
	maxIssue := 0
	for _, issue := range h.GitHub().Issues(project) {
		if issue.Number > maxIssue {
			maxIssue = issue.Number
		}
	}
	ext := testkit.Resolve[external.Service](h)
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		p, err := ext.Find(tx, project)
		if err != nil {
			return err
		}
		var ledgerMax int
		if err := tx.Raw(`SELECT COALESCE(MAX(issue), 0) FROM items WHERE project_id = ?`, p.ID).Scan(&ledgerMax).Error; err != nil {
			return err
		}
		if ledgerMax > maxIssue {
			maxIssue = ledgerMax
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scene: choosing the next issue for %q: %v", project, err)
		return 0
	}
	return maxIssue + 1
}

// To advances the unit from its current step to event in the prescribed order.
// It fails the test when event would skip a required step or is otherwise out
// of order.
func (u *Unit) To(event ledger.Event) {
	u.t.Helper()
	if err := u.advance(event); err != nil {
		u.t.Fatalf("scene: unit %s: %v", u.ID, err)
	}
}

// SetLabel replaces the issue's status label with label; an empty label removes
// it.
func (u *Unit) SetLabel(label string) {
	if u == nil || u.t == nil {
		return
	}
	if !u.hasIssue {
		return
	}
	u.statusLabel = label
	u.writeIssue()
}

// CloseIssue closes the unit's issue.
func (u *Unit) CloseIssue() {
	if u == nil || u.t == nil {
		return
	}
	u.closeIssue()
}

// Anomalies returns the current anomalies of project from reconcile.list.
func Anomalies(t testing.TB, s *testkit.FakeSession, project string) []Anomaly {
	t.Helper()
	if s == nil {
		t.Fatalf("scene: Anomalies requires a session")
		return nil
	}
	var args any
	if project != "" {
		args = map[string]any{"project": project}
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
	s.Do(t, "reconcile.list", args, &out)
	result := make([]Anomaly, 0, len(out.Anomalies))
	for _, a := range out.Anomalies {
		result = append(result, Anomaly{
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
		return scalarJSON(asObject.ID)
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

// Received settles the service and returns all notifications for s after the
// given number, following More until the list ends.
func Received(t testing.TB, h *testkit.Harness, s *testkit.FakeSession, after int64) []testkit.Notification {
	t.Helper()
	if h == nil || s == nil {
		t.Fatalf("scene: Received requires a Harness and a session")
		return nil
	}
	h.Settle()
	var out []testkit.Notification
	cursor := after
	for {
		var list testkit.NotificationList
		if cursor == 0 {
			s.Do(t, "notify.events", map[string]any{"after": int64(0)}, &list)
		} else {
			list = s.Notifications(cursor)
		}
		out = append(out, list.Notifications...)
		if !list.More {
			break
		}
		if list.Last <= cursor {
			t.Fatalf("scene: notify.events reported more notifications after %d but last is %d", cursor, list.Last)
			break
		}
		cursor = list.Last
	}
	return out
}

func (u *Unit) now() time.Time {
	return u.h.Clock().Now().UTC()
}

func (u *Unit) writeIssue() {
	if !u.hasIssue {
		return
	}
	u.captureNonStatusLabels()
	labels := append([]string(nil), u.nonStatusLabels...)
	if u.statusLabel != "" {
		labels = append(labels, u.statusLabel)
	}
	u.issue.Labels = labels
	u.issue.UpdatedAt = u.now()
	u.h.GitHub().SetIssue(u.project, u.issue)
}

// captureNonStatusLabels reads the unit issue currently stored in FakeGitHub
// and keeps every label that is not a status label, so labels added outside
// the scene survive status changes made here.
func (u *Unit) captureNonStatusLabels() {
	for _, existing := range u.h.GitHub().Issues(u.project) {
		if existing.Number != u.Issue {
			continue
		}
		labels := make([]string, 0, len(existing.Labels))
		for _, label := range existing.Labels {
			if !isStatusLabel(label) {
				labels = append(labels, label)
			}
		}
		u.nonStatusLabels = labels
		return
	}
}

func (u *Unit) setStatusLabel(label string) {
	if !u.hasIssue {
		u.statusLabel = label
		return
	}
	u.statusLabel = label
	u.writeIssue()
}

func (u *Unit) closeIssue() {
	if !u.hasIssue || u.issue.State == "closed" {
		return
	}
	now := u.now()
	u.issue.State = "closed"
	u.issue.UpdatedAt = now
	u.issue.ClosedAt = now
	u.writeIssue()
}

func (u *Unit) reopenIssue() {
	if !u.hasIssue {
		return
	}
	now := u.now()
	u.issue.State = "open"
	u.issue.ClosedAt = time.Time{}
	u.issue.ReopenedAt = append(u.issue.ReopenedAt, now)
	u.issue.UpdatedAt = now
	u.statusLabel = ""
	u.writeIssue()
}

func (u *Unit) sessionName(s *testkit.FakeSession) string {
	u.t.Helper()
	if s == nil {
		u.t.Fatalf("scene: unit %s has no session for this step", u.ID)
		return ""
	}
	var name string
	// FakeSession exposes only its key, so resolve the registered name by key.
	// Reading sessions here is setup bookkeeping, not an assertion.
	err := dbtx.Read(u.t.Context(), u.h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(`SELECT name FROM sessions WHERE "key" = ?`, s.Key()).Scan(&name).Error
	})
	if err != nil {
		u.t.Fatalf("scene: looking up the name of a registered session: %v", err)
		return ""
	}
	if name == "" {
		u.t.Fatalf("scene: session %s is not registered", s.Key())
		return ""
	}
	return name
}
