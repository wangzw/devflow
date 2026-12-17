//go:build !race

package perf

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	smallProjects = 2
	smallItems    = 40
	smallEvents   = 200

	smallTotalEvents      = 202
	smallDeletedEvents    = 2
	smallSessions         = 1
	smallFirstProjectSize = 20
	smallTasks            = 2
	smallUnits            = 10
	smallWorkItems        = 28
	smallOpenFirst        = 3
	smallOpenOther        = 1
	smallBookUnitMin      = 15
	smallPendings         = 2
	smallDecisions        = 2
	smallMinNotifications = 4

	notificationRetention = 30 * 24 * time.Hour
)

type smallShowItem struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type smallShowDependency struct {
	On struct {
		ID int64 `json:"id"`
	} `json:"on"`
	Until    string `json:"until"`
	Blocks   string `json:"blocks"`
	Reason   string `json:"reason"`
	Met      bool   `json:"met"`
	NeverMet bool   `json:"never_met"`
}

type smallShowDeleted struct {
	Reason string `json:"reason"`
}

type smallShowEvent struct {
	ID      int64             `json:"id"`
	At      time.Time         `json:"at"`
	Event   string            `json:"event"`
	Note    string            `json:"note"`
	Deleted *smallShowDeleted `json:"deleted"`
}

type smallShowItemResponse struct {
	Item         smallShowItem         `json:"item"`
	Dependencies []smallShowDependency `json:"dependencies"`
	Events       []smallShowEvent      `json:"events"`
}

func showItem(t *testing.T, book *Book, id ledger.ItemID) smallShowItemResponse {
	t.Helper()
	session := book.Sessions[0]
	res := session.Call("ledger.show", map[string]any{"item": strconv.FormatInt(int64(id), 10)})
	if res.Err != nil {
		t.Fatalf("ledger.show item %d: %v", id, res.Err)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("ledger.show item %d: status %d, code %q, body %s", id, res.Status, res.Code, res.Body)
	}
	var out smallShowItemResponse
	res.Decode(t, &out)
	if out.Item.ID != int64(id) {
		t.Fatalf("ledger.show item %d returned item %d", id, out.Item.ID)
	}
	return out
}

func bookSignature(t *testing.T, book *Book) []string {
	t.Helper()
	led := testkit.Resolve[ledger.Service](book.H)
	tx := book.H.DB()
	items, err := led.List(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("listing items for signature: %v", err)
	}
	var lines []string
	for _, item := range items {
		lines = append(lines, fmt.Sprintf("I|%d|%d|%d|%s|%d|%s|%d|%d|%s|%s|%t|%s|%t",
			item.ID, item.Parent, item.Project, item.Kind, item.Issue, item.Title,
			item.Owner, item.Assignee, item.Branch, item.Status, item.Ended, item.StatusAt.UTC().Format(time.RFC3339Nano), item.Dispatched))
		events, err := led.Events(tx, item.ID)
		if err != nil {
			t.Fatalf("listing events of item %d: %v", item.ID, err)
		}
		for _, ev := range events {
			lines = append(lines, fmt.Sprintf("E|%d|%d|%s|%d|%s|%s|%s|%s|%d|%s|%t|%t",
				ev.ID, ev.Item, ev.At.UTC().Format(time.RFC3339Nano), ev.By, ev.Event,
				ev.Commit, ev.Base, ev.Branch, ev.Assignee, ev.Note, ev.Backfilled, ev.ChangesStatus))
		}
	}
	return lines
}

// TestBuildSmallBook checks the shape of a small ledger, Book.Unit and
// Book.Task, that the full module assembly happens only at the end, and that
// two builds of the same Size produce identical items and events.
func TestBuildSmallBook(t *testing.T) {
	size := Size{Projects: smallProjects, Items: smallItems, Events: smallEvents}
	var signatures [2][]string
	for i, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			book := Build(t, size)
			signatures[i] = bookSignature(t, book)
			if i == 0 {
				checkSingleFullAssembly(t, book)
				checkSmallBook(t, book)
			}
		})
	}
	if len(signatures[0]) != len(signatures[1]) {
		t.Fatalf("two builds differ in line count: first %d, second %d", len(signatures[0]), len(signatures[1]))
	}
	for i := range signatures[0] {
		if signatures[0][i] != signatures[1][i] {
			t.Fatalf("two builds differ at line %d:\nfirst:  %s\nsecond: %s", i+1, signatures[0][i], signatures[1][i])
		}
	}
}

// checkSingleFullAssembly checks that the service log records exactly one
// reconcile round, which only the single full-module assembly at the end can
// start during the build.
func checkSingleFullAssembly(t *testing.T, book *Book) {
	t.Helper()
	path := filepath.Join(book.H.DataDir(), "logs", "devflow.log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading service log %s: %v", path, err)
	}
	count := 0
	for _, line := range splitLogLines(string(data)) {
		var entry struct {
			Module string `json:"module"`
			Msg    string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decoding service log line %q: %v", line, err)
		}
		if entry.Module == reconcile.ModuleName && entry.Msg == "reconcile: scheduled round finished" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("reconcile scheduled rounds during build = %d, want 1 from the final full-module assembly; service log %s",
			count, path)
	}
}

func splitLogLines(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			if i > start {
				lines = append(lines, text[start:i])
			}
			start = i + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func checkSmallBook(t *testing.T, book *Book) {
	t.Helper()
	if book.H == nil {
		t.Fatal("Book.H is nil")
	}
	if len(book.Projects) != smallProjects {
		t.Fatalf("Book.Projects has %d entries, want %d", len(book.Projects), smallProjects)
	}
	if len(book.Sessions) != smallSessions {
		t.Fatalf("Book.Sessions has %d entries, want %d", len(book.Sessions), smallSessions)
	}
	for i, fakeSession := range book.Sessions {
		if fakeSession == nil {
			t.Fatalf("Book.Sessions[%d] is nil", i)
		}
	}

	tx := book.H.DB()
	led := testkit.Resolve[ledger.Service](book.H)
	ext := testkit.Resolve[external.Service](book.H)
	sessions := testkit.Resolve[session.Service](book.H)
	recs := testkit.Resolve[reconcile.Service](book.H)

	projects, err := ext.List(tx)
	if err != nil {
		t.Fatalf("listing projects: %v", err)
	}
	if len(projects) != len(book.Projects) {
		t.Fatalf("registered projects = %d, want %d", len(projects), len(book.Projects))
	}
	projectID := make(map[string]external.ProjectID, len(projects))
	projectIndex := make(map[external.ProjectID]int, len(projects))
	for _, project := range projects {
		projectID[project.Name] = project.ID
	}
	for i, name := range book.Projects {
		id, ok := projectID[name]
		if !ok {
			t.Fatalf("project %q is not registered", name)
		}
		projectIndex[id] = i
	}
	for i := range book.Projects {
		for j := i + 1; j < len(book.Projects); j++ {
			if book.Projects[i] == book.Projects[j] {
				t.Fatalf("duplicate project name %q", book.Projects[i])
			}
		}
	}

	items, err := led.List(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("listing items: %v", err)
	}
	if len(items) != smallItems {
		t.Fatalf("items = %d, want %d", len(items), smallItems)
	}
	itemByID := make(map[ledger.ItemID]ledger.Item, len(items))
	projectItems := make([]int, smallProjects)
	kindCounts := make(map[ledger.Kind]int)
	for _, item := range items {
		idx, ok := projectIndex[item.Project]
		if !ok {
			t.Fatalf("item %d has unknown project %d", item.ID, item.Project)
		}
		itemByID[item.ID] = item
		projectItems[idx]++
		kindCounts[item.Kind]++
	}
	if projectItems[0] != smallFirstProjectSize {
		t.Fatalf("first project has %d items, want %d", projectItems[0], smallFirstProjectSize)
	}
	for i := 1; i < len(projectItems); i++ {
		if projectItems[i] > projectItems[0] {
			t.Fatalf("project %d has %d items, more than first project %d", i, projectItems[i], projectItems[0])
		}
	}
	if kindCounts[ledger.KindTask] != smallTasks || kindCounts[ledger.KindUnit] != smallUnits || kindCounts[ledger.KindWorkItem] != smallWorkItems {
		t.Fatalf("item kinds = task %d, unit %d, work-item %d; want %d, %d, %d",
			kindCounts[ledger.KindTask], kindCounts[ledger.KindUnit], kindCounts[ledger.KindWorkItem],
			smallTasks, smallUnits, smallWorkItems)
	}

	openByProject := make([]int, smallProjects)
	for _, item := range items {
		if item.Ended {
			continue
		}
		openByProject[projectIndex[item.Project]]++
	}
	if openByProject[0] < smallOpenFirst {
		t.Fatalf("first project has %d open items, want at least %d", openByProject[0], smallOpenFirst)
	}
	for i := 1; i < len(openByProject); i++ {
		if openByProject[i] < smallOpenOther {
			t.Fatalf("project %d has %d open items, want at least %d", i, openByProject[i], smallOpenOther)
		}
	}
	if openByProject[0] <= openByProject[1] {
		t.Fatalf("first project has %d open items, want more than %d", openByProject[0], openByProject[1])
	}

	shows := make(map[ledger.ItemID]smallShowItemResponse, len(items))
	eventsByItem := make(map[ledger.ItemID]int, len(items))
	returnedThenStarted := make(map[ledger.ItemID]bool)
	seenReturned := make(map[ledger.ItemID]bool)
	totalEvents := 0
	deletedEvents := 0
	now := book.H.Clock().Now()
	cutoff60 := now.Add(-60 * 24 * time.Hour)
	cutoff30 := now.Add(-30 * 24 * time.Hour)
	recent := 0
	for _, item := range items {
		show := showItem(t, book, item.ID)
		shows[item.ID] = show
		for _, ev := range show.Events {
			totalEvents++
			if ev.Deleted != nil {
				deletedEvents++
				continue
			}
			if !ev.At.Before(cutoff60) && !ev.At.After(now) {
				if !ev.At.Before(cutoff30) {
					recent++
				}
			} else {
				t.Fatalf("event %d of item %d time %s outside [%s, %s]", ev.ID, item.ID, ev.At, cutoff60, now)
			}
			if ev.Event == "returned" {
				seenReturned[item.ID] = true
			}
			if ev.Event == "started" && seenReturned[item.ID] {
				returnedThenStarted[item.ID] = true
			}
		}
		eventsByItem[item.ID] = len(show.Events)
	}
	if totalEvents != smallTotalEvents || deletedEvents != smallDeletedEvents || totalEvents-deletedEvents != smallEvents {
		t.Fatalf("events = %d total, %d deleted, %d live; want %d, %d, %d",
			totalEvents, deletedEvents, totalEvents-deletedEvents, smallTotalEvents, smallDeletedEvents, smallEvents)
	}
	recentRatio := float64(recent) / float64(totalEvents-deletedEvents)
	if recentRatio < 0.40 || recentRatio > 0.60 {
		t.Fatalf("live events in the last 30 days = %d/%d (%.3f), want about half", recent, totalEvents-deletedEvents, recentRatio)
	}

	unitTotal := 0
	unitInRange := 0
	unitReturnedRework := 0
	openMaxEvents := 0
	openMaxUnit := ledger.ItemID(0)
	for _, item := range items {
		if item.Kind != ledger.KindUnit {
			continue
		}
		unitTotal++
		count := eventsByItem[item.ID]
		if count >= 15 && count <= 25 {
			unitInRange++
		}
		if returnedThenStarted[item.ID] {
			unitReturnedRework++
		}
		if !item.Ended && count > openMaxEvents {
			openMaxEvents = count
			openMaxUnit = item.ID
		}
	}
	if unitInRange*2 <= unitTotal {
		t.Fatalf("only %d of %d units have 15-25 events", unitInRange, unitTotal)
	}
	if unitReturnedRework < 1 {
		t.Fatalf("no unit has returned work followed by a new start")
	}
	bookUnitID, err := parseItemReference(book.Unit)
	if err != nil {
		t.Fatalf("Book.Unit %q: %v", book.Unit, err)
	}
	bookUnit, ok := itemByID[ledger.ItemID(bookUnitID)]
	if !ok {
		t.Fatalf("Book.Unit %d is not an item", bookUnitID)
	}
	if bookUnit.Kind != ledger.KindUnit || bookUnit.Ended {
		t.Fatalf("Book.Unit %d is kind %s ended=%v, want an open unit", bookUnitID, bookUnit.Kind, bookUnit.Ended)
	}
	bookUnitEvents := eventsByItem[bookUnit.ID]
	if bookUnitEvents < smallBookUnitMin {
		t.Fatalf("Book.Unit has %d events, want at least %d", bookUnitEvents, smallBookUnitMin)
	}
	if bookUnitEvents != openMaxEvents || bookUnit.ID != openMaxUnit {
		t.Fatalf("Book.Unit %d has %d events, want the open unit with the most events (%d, %d)",
			bookUnit.ID, bookUnitEvents, openMaxUnit, openMaxEvents)
	}

	unitsWithDeps := make(map[ledger.ItemID]bool)
	crossProject := 0
	metDeps := 0
	unmetDeps := 0
	neverMetDeps := 0
	for _, item := range items {
		for _, dep := range shows[item.ID].Dependencies {
			targetID := ledger.ItemID(dep.On.ID)
			target, targetOK := itemByID[targetID]
			if !targetOK {
				t.Fatalf("item %d depends on missing item %d", item.ID, targetID)
			}
			if item.Kind == ledger.KindUnit {
				unitsWithDeps[item.ID] = true
			}
			if item.Project != target.Project {
				crossProject++
			}
			if dep.Met {
				metDeps++
			} else {
				unmetDeps++
			}
			if dep.NeverMet {
				neverMetDeps++
			}
		}
	}
	depRatio := float64(len(unitsWithDeps)) / float64(unitTotal)
	if depRatio < 0.20 || depRatio > 0.40 {
		t.Fatalf("units with dependencies = %d/%d (%.3f), want about 30%%",
			len(unitsWithDeps), unitTotal, depRatio)
	}
	if crossProject < 1 {
		t.Fatalf("no cross-project dependency")
	}
	if metDeps < 1 {
		t.Fatalf("no met dependency")
	}
	if unmetDeps < 1 {
		t.Fatalf("no unmet dependency")
	}
	if neverMetDeps < 1 {
		t.Fatalf("no never-met dependency")
	}

	pendings, err := led.Pendings(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("loading pendings: %v", err)
	}
	if len(pendings) != smallPendings {
		t.Fatalf("pendings = %d, want %d", len(pendings), smallPendings)
	}
	unresolved := 0
	resolved := 0
	pendingsWithItem := 0
	pendingsWithoutItem := 0
	for _, pending := range pendings {
		if pending.ResolvedAt.IsZero() {
			unresolved++
		} else {
			resolved++
		}
		if pending.Item != 0 {
			pendingsWithItem++
		} else {
			pendingsWithoutItem++
		}
	}
	if unresolved < 1 || resolved < 1 || pendingsWithItem < 1 || pendingsWithoutItem < 1 {
		t.Fatalf("pendings = %d, unresolved %d, resolved %d, with item %d, without item %d; want at least one of each",
			len(pendings), unresolved, resolved, pendingsWithItem, pendingsWithoutItem)
	}
	decisions, err := led.Decisions(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("loading decisions: %v", err)
	}
	if len(decisions) != smallDecisions {
		t.Fatalf("decisions = %d, want %d", len(decisions), smallDecisions)
	}
	decisionsWithItem := 0
	decisionsWithoutItem := 0
	for _, decision := range decisions {
		if decision.Item != 0 {
			decisionsWithItem++
		} else {
			decisionsWithoutItem++
		}
	}
	if decisionsWithItem < 1 || decisionsWithoutItem < 1 {
		t.Fatalf("decisions = %d, with item %d, without item %d; want at least one of each",
			len(decisions), decisionsWithItem, decisionsWithoutItem)
	}

	metrics, err := led.Metrics(tx, ledger.Filter{})
	if err != nil {
		t.Fatalf("loading metrics: %v", err)
	}
	tokenUnits := make(map[ledger.ItemID]bool)
	durationMetrics := 0
	for _, metric := range metrics {
		if metric.Name == "tokens" && metric.Item != 0 {
			tokenUnits[metric.Item] = true
		}
		if containsDoubleDot(metric.Name) {
			durationMetrics++
		}
	}
	if len(tokenUnits) < 1 {
		t.Fatalf("no unit reported tokens")
	}
	if durationMetrics < 1 {
		t.Fatalf("no duration metric was derived from events")
	}

	firstProjectID := projectID[book.Projects[0]]
	registered, err := sessions.All(tx)
	if err != nil {
		t.Fatalf("listing sessions: %v", err)
	}
	if len(registered) != smallSessions {
		t.Fatalf("registered sessions = %d, want %d", len(registered), smallSessions)
	}
	for _, reg := range registered {
		if reg.Project != firstProjectID {
			t.Fatalf("session %q project = %d, want first project %d", reg.Name, reg.Project, firstProjectID)
		}
	}
	for _, reg := range registered {
		owned, ownedErr := led.List(tx, ledger.Filter{Owner: reg.ID})
		if ownedErr != nil {
			t.Fatalf("listing items owned by session %q: %v", reg.Name, ownedErr)
		}
		otherOwned := 0
		for _, item := range owned {
			if item.Project != firstProjectID {
				otherOwned++
			}
		}
		if otherOwned < 1 {
			t.Fatalf("session %q owns no items in other projects", reg.Name)
		}
	}
	cutoffRetention := now.Add(-notificationRetention)
	for i, fakeSession := range book.Sessions {
		notifications := 0
		for _, notice := range sessionNotifications(t, fakeSession) {
			if notice.At.After(cutoffRetention) {
				notifications++
			}
		}
		if notifications < smallMinNotifications {
			t.Fatalf("session %d has %d notifications in retention, want at least %d", i, notifications, smallMinNotifications)
		}
	}

	bookTaskID, err := parseItemReference(book.Task)
	if err != nil {
		t.Fatalf("Book.Task %q: %v", book.Task, err)
	}
	bookTask, ok := itemByID[ledger.ItemID(bookTaskID)]
	if !ok {
		t.Fatalf("Book.Task %d is not an item", bookTaskID)
	}
	if bookTask.Kind != ledger.KindTask || bookTask.Ended {
		t.Fatalf("Book.Task %d is kind %s ended=%v, want an open task", bookTaskID, bookTask.Kind, bookTask.Ended)
	}
	taskUnits := make(map[ledger.ItemID]int)
	for _, item := range items {
		if item.Kind == ledger.KindUnit && item.Parent != 0 {
			taskUnits[item.Parent]++
		}
	}
	maxOpenTaskUnits := 0
	maxOpenTaskID := ledger.ItemID(0)
	for _, item := range items {
		if item.Kind != ledger.KindTask || item.Ended {
			continue
		}
		count := taskUnits[item.ID]
		if count > maxOpenTaskUnits {
			maxOpenTaskUnits = count
			maxOpenTaskID = item.ID
		}
	}
	bookTaskUnits := taskUnits[bookTask.ID]
	if bookTaskUnits < 1 {
		t.Fatalf("Book.Task %d has no units", bookTask.ID)
	}
	if bookTaskUnits != maxOpenTaskUnits || bookTask.ID != maxOpenTaskID {
		t.Fatalf("Book.Task %d has %d units, want the open task with the most units (%d, %d)",
			bookTask.ID, bookTaskUnits, maxOpenTaskID, maxOpenTaskUnits)
	}

	projectIDs := make([]external.ProjectID, len(book.Projects))
	for i, name := range book.Projects {
		projectIDs[i] = projectID[name]
	}
	anomalies, err := recs.Current(tx, projectIDs, nil)
	if err != nil {
		t.Fatalf("loading baseline anomalies: %v", err)
	}
	if len(anomalies) == 0 {
		t.Fatalf("baseline ledger has no reconcile anomalies under the repository rules")
	}
	previousMismatch := 0
	for _, anomaly := range anomalies {
		if anomaly.Kind == reconcile.KindPreviousMismatch {
			previousMismatch++
		}
	}
	if previousMismatch < 1 {
		t.Fatalf("baseline anomalies = %d, want at least one previous-mismatch from the shipped rules", len(anomalies))
	}
}

func containsDoubleDot(name string) bool {
	for i := 0; i+1 < len(name); i++ {
		if name[i] == '.' && name[i+1] == '.' {
			return true
		}
	}
	return false
}

func parseItemReference(ref string) (int64, error) {
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return 0, err
	}
	if id <= 0 {
		return 0, fmt.Errorf("item reference %q is not positive", ref)
	}
	return id, nil
}
