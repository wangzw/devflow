package ledger

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const (
	unitsSegmentFullCommit       = "1111111111111111111111111111111111111111"
	unitsSegmentAbbrevFullCommit = "abcdef1234567890abcdef1234567890abcdef12"
	unitsSegmentShortCommit      = "abcdef123456"
	unitsSegmentOtherCommit      = "2222222222222222222222222222222222222222"
	unitsSegmentBranch           = "segment/units"
	unitsSegmentBase             = "0000000000000000000000000000000000000000"
)

type unitsSegmentRig struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	svc     Service
}

func newUnitsSegmentRig(t *testing.T) *unitsSegmentRig {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	return &unitsSegmentRig{t: t, f: f, project: project, svc: f.svc}
}

func (r *unitsSegmentRig) unit(project external.ProjectID, branch, commit string) ItemID {
	r.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"}
	if err := r.f.db.Create(&row).Error; err != nil {
		r.t.Fatalf("creating unit: %v", err)
	}
	r.event(newEvent{Item: row.ID, Event: EventCreated})
	r.event(newEvent{
		Item:   row.ID,
		Event:  EventBoarded,
		Commit: commit,
		Base:   unitsSegmentBase,
		Branch: branch,
	})
	return row.ID
}

func (r *unitsSegmentRig) event(e newEvent) EventID {
	r.t.Helper()
	return r.f.event(r.t, "", e)
}

func (r *unitsSegmentRig) query(project external.ProjectID, branch, commit string) []ItemID {
	r.t.Helper()
	got, err := r.svc.UnitsOfSegment(r.f.db, project, branch, commit)
	if err != nil {
		r.t.Fatalf("UnitsOfSegment(%d, %q, %q): %v", project, branch, commit, err)
	}
	if got == nil {
		r.t.Fatalf("UnitsOfSegment(%d, %q, %q) returned a nil slice", project, branch, commit)
	}
	return got
}

func TestUnitsOfSegmentCommitMatching(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	full := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	shortStored := r.unit(r.project, unitsSegmentBranch, unitsSegmentShortCommit)
	r.unit(r.project, unitsSegmentBranch, unitsSegmentOtherCommit)
	r.unit(r.project, unitsSegmentBranch, "")

	t.Run("exact full commit", func(t *testing.T) {
		want := []ItemID{full}
		if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); !reflect.DeepEqual(got, want) {
			t.Fatalf("UnitsOfSegment with full commit = %v, want %v", got, want)
		}
	})
	t.Run("abbreviated query commit", func(t *testing.T) {
		want := []ItemID{full}
		if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit[:10]); !reflect.DeepEqual(got, want) {
			t.Fatalf("UnitsOfSegment with abbreviated commit = %v, want %v", got, want)
		}
	})
	t.Run("abbreviated stored commit", func(t *testing.T) {
		want := []ItemID{shortStored}
		if got := r.query(r.project, unitsSegmentBranch, unitsSegmentAbbrevFullCommit); !reflect.DeepEqual(got, want) {
			t.Fatalf("UnitsOfSegment with stored abbreviation = %v, want %v", got, want)
		}
	})
	t.Run("different commit", func(t *testing.T) {
		want := []ItemID{}
		if got := r.query(r.project, unitsSegmentBranch, "3333333333333333333333333333333333333333"); !reflect.DeepEqual(got, want) {
			t.Fatalf("UnitsOfSegment with different commit = %v, want %v", got, want)
		}
	})
	t.Run("case-sensitive commit", func(t *testing.T) {
		for _, commit := range []string{
			strings.ToUpper(unitsSegmentAbbrevFullCommit),
			strings.ToUpper(unitsSegmentShortCommit),
		} {
			if got := r.query(r.project, unitsSegmentBranch, commit); len(got) != 0 {
				t.Fatalf("UnitsOfSegment with uppercase commit %q = %v, want empty", commit, got)
			}
		}
	})
	t.Run("empty commit", func(t *testing.T) {
		got, err := r.svc.UnitsOfSegment(r.f.db, r.project, unitsSegmentBranch, "")
		if err != nil {
			t.Fatalf("UnitsOfSegment with empty commit: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("UnitsOfSegment with empty commit = %#v, want non-nil empty slice", got)
		}
	})
}

func TestUnitsOfSegmentBranchExact(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)
	matching := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)

	for _, branch := range []string{
		"",
		"segment",
		"segment/units-extra",
		"xsegment/units",
		"Segment/units",
		"segment/Units",
	} {
		t.Run(branch, func(t *testing.T) {
			if got := r.query(r.project, branch, unitsSegmentFullCommit); len(got) != 0 {
				t.Fatalf("UnitsOfSegment with branch %q = %v, want empty", branch, got)
			}
		})
	}
	t.Run("exact", func(t *testing.T) {
		want := []ItemID{matching}
		if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); !reflect.DeepEqual(got, want) {
			t.Fatalf("UnitsOfSegment with exact branch = %v, want %v", got, want)
		}
	})
}

func TestUnitsOfSegmentProjectAndOrder(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)
	other := r.f.external.addProject("other/app")

	third := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	first := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	second := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.unit(other, unitsSegmentBranch, unitsSegmentFullCommit)

	want := []ItemID{third, first, second}
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); !reflect.DeepEqual(got, want) {
		t.Fatalf("UnitsOfSegment ordering = %v, want %v", got, want)
	}
	if got := r.query(other, unitsSegmentBranch, unitsSegmentFullCommit); len(got) != 1 || got[0] <= second {
		t.Fatalf("UnitsOfSegment for other project = %v, want only the other project's unit", got)
	}
}

func TestUnitsOfSegmentDuplicatesAndMultipleUnits(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	one := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.event(newEvent{
		Item:   one,
		Event:  EventBoarded,
		Commit: unitsSegmentFullCommit[:15],
		Base:   unitsSegmentBase,
		Branch: unitsSegmentBranch,
	})
	two := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)

	want := []ItemID{one, two}
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); !reflect.DeepEqual(got, want) {
		t.Fatalf("UnitsOfSegment with duplicate boarded events = %v, want %v", got, want)
	}
}

func TestUnitsOfSegmentDeletedAndReboarded(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	item := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	var events []eventRow
	if err := r.f.db.Where("item_id = ? AND event = ?", item, string(EventBoarded)).Find(&events).Error; err != nil {
		t.Fatalf("loading boarded events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("boarded events = %d, want 1", len(events))
	}
	if err := r.f.db.Model(&eventRow{}).Where("id = ?", events[0].ID).Update("deleted_at", r.f.clock.Now()).Error; err != nil {
		t.Fatalf("marking boarded event deleted: %v", err)
	}
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); len(got) != 0 {
		t.Fatalf("UnitsOfSegment after deleting boarded = %v, want empty", got)
	}

	r.event(newEvent{
		Item:   item,
		Event:  EventBoarded,
		Commit: unitsSegmentOtherCommit,
		Base:   unitsSegmentBase,
		Branch: unitsSegmentBranch,
	})
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); len(got) != 0 {
		t.Fatalf("UnitsOfSegment with old commit = %v, want empty", got)
	}
	want := []ItemID{item}
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentOtherCommit); !reflect.DeepEqual(got, want) {
		t.Fatalf("UnitsOfSegment after reboarding = %v, want %v", got, want)
	}
}

func TestUnitsOfSegmentIgnoresLaterEventsAndSegmentCommits(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	unboarded := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.event(newEvent{Item: unboarded, Event: EventUnboarded, Note: "not this one"})
	landed := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.event(newEvent{Item: landed, Event: EventLanded, Commit: unitsSegmentFullCommit})
	completed := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.event(newEvent{Item: completed, Event: EventCompleted})
	withdrawn := r.unit(r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	r.event(newEvent{Item: withdrawn, Event: EventWithdrawn, Note: "withdrawn"})

	want := []ItemID{unboarded, landed, completed, withdrawn}
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); !reflect.DeepEqual(got, want) {
		t.Fatalf("UnitsOfSegment after later events = %v, want %v", got, want)
	}
	var count int64
	if err := r.f.db.Table("segment_commits").Count(&count).Error; err != nil {
		t.Fatalf("counting segment_commits: %v", err)
	}
	if count != 0 {
		t.Fatalf("segment_commits rows = %d, want 0", count)
	}
}

func TestUnitsOfSegmentNoMatch(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	got, err := r.svc.UnitsOfSegment(r.f.db, r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	if err != nil {
		t.Fatalf("UnitsOfSegment: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("UnitsOfSegment with no items = %#v, want non-nil empty slice", got)
	}
}

func TestUnitsOfSegmentDatabaseError(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)
	if err := r.f.db.Create(&itemRow{ProjectID: r.project, Kind: KindUnit, Title: "unit"}).Error; err != nil {
		t.Fatalf("creating unit: %v", err)
	}
	if err := r.f.db.Exec("DROP TABLE events").Error; err != nil {
		t.Fatalf("dropping events table: %v", err)
	}

	got, err := r.svc.UnitsOfSegment(r.f.db, r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	if err == nil {
		t.Fatalf("UnitsOfSegment with missing events table succeeded: %v", got)
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		t.Fatalf("UnitsOfSegment error is apperr.Error: %v", err)
	}
	if got != nil {
		t.Fatalf("UnitsOfSegment error returned results: %v", got)
	}
}

func TestUnitsOfSegmentCallerTransaction(t *testing.T) {
	t.Parallel()
	r := newUnitsSegmentRig(t)

	tx := r.f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback().Error
		}
	}()
	item := itemRow{ProjectID: r.project, Kind: KindUnit, Title: "in tx"}
	if err := tx.Create(&item).Error; err != nil {
		t.Fatalf("creating item in transaction: %v", err)
	}
	if err := tx.Create(&eventRow{
		ItemID:   item.ID,
		Position: 1,
		At:       r.f.clock.Now(),
		Event:    EventBoarded,
		Commit:   unitsSegmentFullCommit,
		Base:     unitsSegmentBase,
		Branch:   unitsSegmentBranch,
	}).Error; err != nil {
		t.Fatalf("creating event in transaction: %v", err)
	}

	r.f.fault.Arm(1)
	got, err := r.svc.UnitsOfSegment(tx, r.project, unitsSegmentBranch, unitsSegmentFullCommit)
	fired := r.f.fault.Fired()
	r.f.fault.Arm(0)
	if err != nil {
		t.Fatalf("UnitsOfSegment in transaction: %v", err)
	}
	if fired {
		t.Fatalf("UnitsOfSegment performed a write")
	}
	want := []ItemID{item.ID}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("UnitsOfSegment in transaction = %v, want %v", got, want)
	}

	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}
	tx = nil
	if got := r.query(r.project, unitsSegmentBranch, unitsSegmentFullCommit); len(got) != 0 {
		t.Fatalf("UnitsOfSegment after rollback = %v, want empty", got)
	}
}
