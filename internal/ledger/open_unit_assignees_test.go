package ledger

import (
	"errors"
	"slices"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type openUnitRig struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	svc     Service
}

func newOpenUnitRig(t *testing.T) *openUnitRig {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	return &openUnitRig{t: t, f: f, project: project, svc: f.svc}
}

func (r *openUnitRig) session(project external.ProjectID, name string) session.SessionID {
	r.t.Helper()
	return r.f.sessions.add(name, project)
}

func (r *openUnitRig) unit(project external.ProjectID, owner, assignee session.SessionID) ItemID {
	r.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"}
	if owner != 0 {
		row.Owner = querySessionIDPtr(owner)
	}
	if assignee != 0 {
		row.Assignee = querySessionIDPtr(assignee)
	}
	if err := r.f.db.Create(&row).Error; err != nil {
		r.t.Fatalf("creating unit: %v", err)
	}
	r.event(row.ID, newEvent{Event: EventCreated})
	return row.ID
}

func (r *openUnitRig) event(item ItemID, e newEvent) EventID {
	r.t.Helper()
	e.Item = item
	return r.f.event(r.t, "", e)
}

func (r *openUnitRig) query(project external.ProjectID) []session.SessionID {
	r.t.Helper()
	got, err := r.svc.OpenUnitAssignees(r.f.db, project)
	if err != nil {
		r.t.Fatalf("OpenUnitAssignees(%d): %v", project, err)
	}
	if got == nil {
		r.t.Fatalf("OpenUnitAssignees(%d) returned a nil slice", project)
	}
	return got
}

func TestOpenUnitAssigneesOpenStates(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	p := r.project

	dispatchedOnly := r.session(p, "dispatched")
	started := r.session(p, "started")
	returned := r.session(p, "returned")
	unboarded := r.session(p, "unboarded")
	reopened := r.session(p, "reopened")
	landed := r.session(p, "landed")
	completed := r.session(p, "completed")
	withdrawn := r.session(p, "withdrawn")

	unit := r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: dispatchedOnly})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: started})
	r.event(unit, newEvent{Event: EventStarted})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: returned})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventSubmitted, Note: "for return"})
	r.event(unit, newEvent{Event: EventReturned, Note: "changes needed"})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: unboarded})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventApproved})
	r.event(unit, newEvent{Event: EventBoarded, Branch: "segment/open", Commit: "1111111", Base: "0000000"})
	r.event(unit, newEvent{Event: EventUnboarded, Note: "back out"})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: reopened})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventCompleted})
	r.event(unit, newEvent{Event: EventReopened, Note: "reopen"})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: landed})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventSubmitted, Note: "done"})
	r.event(unit, newEvent{Event: EventApproved})
	r.event(unit, newEvent{Event: EventLanded, Commit: "abc1234"})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: completed})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventCompleted})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: withdrawn})
	r.event(unit, newEvent{Event: EventWithdrawn, Note: "drop"})

	want := []session.SessionID{dispatchedOnly, started, returned, unboarded, reopened}
	if !slices.Equal(want, []session.SessionID{1, 2, 3, 4, 5}) {
		t.Fatalf("test sessions are not ordered: %v", want)
	}
	if got := r.query(p); !slices.Equal(got, want) {
		t.Fatalf("OpenUnitAssignees = %v, want %v", got, want)
	}
	for _, ended := range []session.SessionID{landed, completed, withdrawn} {
		if slices.Contains(r.query(p), ended) {
			t.Fatalf("OpenUnitAssignees includes ended assignee %d", ended)
		}
	}
}

func TestOpenUnitAssigneesDiffersFromOwners(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	p := r.project

	ownerOpen := r.session(p, "owner-open")
	ownerEnded := r.session(p, "owner-ended")
	assignee := r.session(p, "assignee")
	endedAssignee := r.session(p, "ended-assignee")
	taskOwner := r.session(p, "task-owner")

	unit := r.unit(p, ownerOpen, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: assignee})

	unit = r.unit(p, ownerEnded, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: endedAssignee})
	r.event(unit, newEvent{Event: EventWithdrawn, Note: "drop"})

	if err := r.f.db.Create(&itemRow{
		ProjectID: p,
		Kind:      KindTask,
		Title:     "task",
		Owner:     querySessionIDPtr(taskOwner),
	}).Error; err != nil {
		t.Fatalf("creating task: %v", err)
	}

	ownersBefore, err := r.svc.Owners(r.f.db, p)
	if err != nil {
		t.Fatalf("Owners before: %v", err)
	}
	got := r.query(p)
	if want := []session.SessionID{assignee}; !slices.Equal(got, want) {
		t.Fatalf("OpenUnitAssignees = %v, want %v", got, want)
	}
	if slices.Contains(got, ownerOpen) || slices.Contains(got, ownerEnded) || slices.Contains(got, taskOwner) {
		t.Fatalf("OpenUnitAssignees returned an owner: %v", got)
	}
	ownersAfter, err := r.svc.Owners(r.f.db, p)
	if err != nil {
		t.Fatalf("Owners after: %v", err)
	}
	wantOwners := []session.SessionID{ownerOpen, ownerEnded, taskOwner}
	if !slices.Equal(ownersBefore, wantOwners) || !slices.Equal(ownersAfter, wantOwners) {
		t.Fatalf("Owners = %v then %v, want %v", ownersBefore, ownersAfter, wantOwners)
	}
	if slices.Contains(ownersAfter, assignee) {
		t.Fatalf("Owners includes an assignee that is not an owner: %v", ownersAfter)
	}
}

func TestOpenUnitAssigneesDistinctAndSortedBySessionID(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	p := r.project

	zebra := r.session(p, "zebra")
	apple := r.session(p, "apple")
	mango := r.session(p, "mango")

	unit := r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: apple})
	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: zebra})
	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: mango})
	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: zebra})

	want := []session.SessionID{zebra, apple, mango}
	if !slices.Equal(want, []session.SessionID{1, 2, 3}) {
		t.Fatalf("test sessions are not ordered by ID: %v", want)
	}
	if got := r.query(p); !slices.Equal(got, want) {
		t.Fatalf("OpenUnitAssignees = %v, want %v", got, want)
	}
}

func TestOpenUnitAssigneesDispatchRules(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	p := r.project

	never := r.session(p, "never")
	old := r.session(p, "old")
	first := r.session(p, "first")
	latest := r.session(p, "latest")
	removed := r.session(p, "removed")
	kept := r.session(p, "kept")

	r.unit(p, 0, never)

	unit := r.unit(p, 0, old)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: old})
	r.event(unit, newEvent{Event: EventDispatched, Assignee: 0})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: first})
	r.event(unit, newEvent{Event: EventStarted})
	r.event(unit, newEvent{Event: EventDispatched, Assignee: latest})

	unit = r.unit(p, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: kept})
	removedEvent := r.event(unit, newEvent{Event: EventDispatched, Assignee: removed})
	if err := r.f.db.Model(&eventRow{}).
		Where("id = ?", removedEvent).
		Update("deleted_at", r.f.clock.Now()).Error; err != nil {
		t.Fatalf("marking dispatched event deleted: %v", err)
	}

	want := []session.SessionID{latest, kept}
	if got := r.query(p); !slices.Equal(got, want) {
		t.Fatalf("OpenUnitAssignees = %v, want %v", got, want)
	}
	for _, excluded := range []session.SessionID{never, old, first, removed} {
		if slices.Contains(r.query(p), excluded) {
			t.Fatalf("OpenUnitAssignees includes skipped assignee %d", excluded)
		}
	}
}

func TestOpenUnitAssigneesProjectAndKinds(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	other := r.f.external.addProject("other/app")

	var specialTables int64
	if err := r.f.db.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND (name LIKE 'train_%' OR name LIKE 'notif%')`).
		Scan(&specialTables).Error; err != nil {
		t.Fatalf("listing train/notify tables: %v", err)
	}
	if specialTables != 0 {
		t.Fatalf("fixture has %d train/notify tables, want none", specialTables)
	}

	own := r.session(r.project, "own")
	foreign := r.session(other, "foreign")
	taskOwner := r.session(r.project, "task-owner")
	taskAssignee := r.session(r.project, "task-assignee")
	workItemAssignee := r.session(r.project, "work-item-assignee")

	unit := r.unit(r.project, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: own})
	unit = r.unit(other, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: foreign})

	if err := r.f.db.Create(&itemRow{
		ProjectID: r.project,
		Kind:      KindTask,
		Title:     "task",
		Owner:     querySessionIDPtr(taskOwner),
		Assignee:  querySessionIDPtr(taskAssignee),
	}).Error; err != nil {
		t.Fatalf("creating task: %v", err)
	}
	parent := r.unit(r.project, 0, 0)
	parentID := parent
	if err := r.f.db.Create(&itemRow{
		ProjectID: r.project,
		Kind:      KindWorkItem,
		Parent:    &parentID,
		Title:     "work item",
		Assignee:  querySessionIDPtr(workItemAssignee),
	}).Error; err != nil {
		t.Fatalf("creating work item: %v", err)
	}

	if got := r.query(r.project); !slices.Equal(got, []session.SessionID{own}) {
		t.Fatalf("OpenUnitAssignees(project) = %v, want [%d]", got, own)
	}
	if got := r.query(other); !slices.Equal(got, []session.SessionID{foreign}) {
		t.Fatalf("OpenUnitAssignees(other) = %v, want [%d]", got, foreign)
	}
}

func TestOpenUnitAssigneesNoMatch(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	if got := r.query(r.project); len(got) != 0 {
		t.Fatalf("OpenUnitAssignees with no items = %v, want empty", got)
	}

	empty := r.f.external.addProject("empty/app")
	s := r.session(empty, "s")
	unit := r.unit(empty, 0, 0)
	r.event(unit, newEvent{Event: EventDispatched, Assignee: s})
	r.event(unit, newEvent{Event: EventCompleted})
	if got := r.query(empty); len(got) != 0 {
		t.Fatalf("OpenUnitAssignees with only ended units = %v, want empty", got)
	}
}

func TestOpenUnitAssigneesCallerTransaction(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	p := r.project
	stale := r.session(p, "stale")
	actual := r.session(p, "actual")

	tx := r.f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback().Error
		}
	}()

	item := itemRow{ProjectID: p, Kind: KindUnit, Title: "in tx", Assignee: querySessionIDPtr(stale)}
	if err := tx.Create(&item).Error; err != nil {
		t.Fatalf("creating item in transaction: %v", err)
	}
	events := []eventRow{
		{ItemID: item.ID, Position: 1, At: r.f.clock.Now(), Event: EventCreated},
		{ItemID: item.ID, Position: 2, At: r.f.clock.Now(), Event: EventDispatched, Assignee: querySessionIDPtr(actual)},
	}
	for i := range events {
		if err := tx.Create(&events[i]).Error; err != nil {
			t.Fatalf("creating event %d in transaction: %v", i+1, err)
		}
	}

	r.f.fault.Arm(1)
	var svc Service = r.svc
	got, err := svc.OpenUnitAssignees(tx, p)
	fired := r.f.fault.Fired()
	r.f.fault.Arm(0)
	if err != nil {
		t.Fatalf("OpenUnitAssignees in transaction: %v", err)
	}
	if fired {
		t.Fatalf("OpenUnitAssignees performed a write")
	}
	want := []session.SessionID{actual}
	if !slices.Equal(got, want) {
		t.Fatalf("OpenUnitAssignees in transaction = %v, want %v", got, want)
	}

	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}
	tx = nil
	if got := r.query(p); len(got) != 0 {
		t.Fatalf("OpenUnitAssignees after rollback = %v, want empty", got)
	}
}

func TestOpenUnitAssigneesDatabaseError(t *testing.T) {
	t.Parallel()
	r := newOpenUnitRig(t)
	if err := r.f.db.Create(&itemRow{ProjectID: r.project, Kind: KindUnit, Title: "unit"}).Error; err != nil {
		t.Fatalf("creating unit: %v", err)
	}
	if err := r.f.db.Exec("DROP TABLE events").Error; err != nil {
		t.Fatalf("dropping events table: %v", err)
	}

	got, err := r.svc.OpenUnitAssignees(r.f.db, r.project)
	if err == nil {
		t.Fatalf("OpenUnitAssignees with missing events table succeeded: %v", got)
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		t.Fatalf("OpenUnitAssignees error is apperr.Error: %v", err)
	}
	if got != nil {
		t.Fatalf("OpenUnitAssignees error returned results: %v", got)
	}
}
