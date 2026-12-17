package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
)

const diffTestProject external.ProjectID = 9

func diffTestTime(minute int) time.Time {
	return time.Date(2026, 4, 5, 6, 7, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func diffTestEvent(id EventID, minute int, ev Event) bookEvent {
	return bookEvent{ID: id, At: diffTestTime(minute), Event: ev}
}

func diffTestItem(id ItemID, kind Kind, events ...bookEvent) bookItem {
	return bookItem{ID: id, Project: diffTestProject, Kind: kind, Events: events}
}

func diffTestBook(items ...bookItem) book {
	m := make(map[ItemID]bookItem, len(items))
	for _, item := range items {
		m[item.ID] = item
	}
	return book{Items: m}
}

func diffTestBookWithDeps(b book, deps ...bookDep) book {
	b.Deps = deps
	return b
}

func diffTestExpectPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want panic containing %q", want)
		}
		if text := fmt.Sprint(r); !strings.Contains(text, want) {
			t.Fatalf("panic = %q, want containing %q", text, want)
		}
	}()
	fn()
}

func diffTestCheckDepChange(t *testing.T, got Change, kind string, item, cause ItemID, step Step, event Event, deleted bool) {
	t.Helper()
	if got.Seq != 0 || !got.At.IsZero() || got.By != 0 || got.Ref != 0 {
		t.Errorf("unexpected fields in change: %+v", got)
	}
	if got.Project != diffTestProject || got.Item != item || got.Kind != kind {
		t.Errorf("change = {Project:%d Item:%d Kind:%q}, want {Project:%d Item:%d Kind:%q}",
			got.Project, got.Item, got.Kind, diffTestProject, item, kind)
	}
	var data DependencyData
	if err := json.Unmarshal(got.Data, &data); err != nil {
		t.Fatalf("unmarshal DependencyData %s: %v", got.Data, err)
	}
	want := DependencyData{Step: step, CausedByItem: cause, CausedByEvent: event, Deleted: deleted}
	if !reflect.DeepEqual(data, want) {
		t.Errorf("dependency data = %+v, want %+v", data, want)
	}
}

func diffTestCheckChildChange(t *testing.T, got Change, item ItemID) {
	t.Helper()
	if got.Seq != 0 || !got.At.IsZero() || got.By != 0 || got.Ref != 0 {
		t.Errorf("unexpected fields in change: %+v", got)
	}
	if got.Project != diffTestProject || got.Item != item || got.Kind != ChangeChildrenEnded {
		t.Errorf("change = {Project:%d Item:%d Kind:%q}, want children-ended for item %d",
			got.Project, got.Item, got.Kind, item)
	}
	if len(got.Data) != 0 {
		t.Errorf("children-ended Data = %s, want empty", got.Data)
	}
}

// TestDeriveDiffDependencyTransitions checks dependency-met and dependency-unmet changes and their unchanged cases.
func TestDeriveDiffDependencyTransitions(t *testing.T) {
	t.Parallel()
	waiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	dep := bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart, Reason: "wait"}
	withDep := func(b book) book { return diffTestBookWithDeps(b, dep) }

	onCreated := diffTestItem(1, KindUnit, diffTestEvent(10, 0, EventCreated))
	before := withDep(diffTestBook(onCreated, waiter))
	onApproved := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventApproved),
	)
	approvedBook := withDep(diffTestBook(onApproved, waiter))

	got := diff(before, approvedBook, map[ItemID]cause{1: {Event: EventApproved}}, []ItemID{2})
	if len(got) != 1 {
		t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
	}
	diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 1, StepStart, EventApproved, false)

	t.Run("unrelated event keeps unmet", func(t *testing.T) {
		onDispatched := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventDispatched),
		)
		next := withDep(diffTestBook(onDispatched, waiter))
		got := diff(before, next, map[ItemID]cause{1: {Event: EventDispatched}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("other event after until keeps met", func(t *testing.T) {
		onBoarded := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			diffTestEvent(12, 2, EventBoarded),
		)
		next := withDep(diffTestBook(onBoarded, waiter))
		got := diff(approvedBook, next, map[ItemID]cause{1: {Event: EventBoarded}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("later blocker becomes unmet", func(t *testing.T) {
		onReturned := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			diffTestEvent(12, 2, EventReturned),
		)
		next := withDep(diffTestBook(onReturned, waiter))
		got := diff(approvedBook, next, map[ItemID]cause{1: {Event: EventReturned}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyUnmet, 2, 1, StepStart, EventReturned, false)
	})
}

// TestDeriveDiffLastDependencyOnly checks that a step changes only when its last unmet dependency becomes met.
func TestDeriveDiffLastDependencyOnly(t *testing.T) {
	t.Parallel()
	waiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	on11Created := diffTestItem(11, KindUnit, diffTestEvent(110, 0, EventCreated))
	on12Created := diffTestItem(12, KindUnit, diffTestEvent(120, 0, EventCreated))
	deps := []bookDep{
		{Waiter: 2, On: 12, Until: EventApproved, Blocks: StepStart},
		{Waiter: 2, On: 11, Until: EventApproved, Blocks: StepStart},
	}
	state0 := diffTestBookWithDeps(diffTestBook(waiter, on11Created, on12Created), deps...)
	on11Approved := diffTestItem(11, KindUnit,
		diffTestEvent(110, 0, EventCreated),
		diffTestEvent(111, 1, EventApproved),
	)
	state1 := diffTestBookWithDeps(diffTestBook(waiter, on11Approved, on12Created), deps...)
	if got := diff(state0, state1, map[ItemID]cause{11: {Event: EventApproved}}, []ItemID{2}); len(got) != 0 {
		t.Fatalf("with only one of two dependencies met, changes = %+v, want none", got)
	}

	on12Approved := diffTestItem(12, KindUnit,
		diffTestEvent(120, 0, EventCreated),
		diffTestEvent(121, 2, EventApproved),
	)
	state2 := diffTestBookWithDeps(diffTestBook(waiter, on11Approved, on12Approved), deps...)
	got := diff(state1, state2, map[ItemID]cause{12: {Event: EventApproved}}, []ItemID{2})
	if len(got) != 1 {
		t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
	}
	diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 12, StepStart, EventApproved, false)

	on12Returned := diffTestItem(12, KindUnit,
		diffTestEvent(120, 0, EventCreated),
		diffTestEvent(121, 2, EventApproved),
		diffTestEvent(122, 3, EventReturned),
	)
	state3 := diffTestBookWithDeps(diffTestBook(waiter, on11Approved, on12Returned), deps...)
	got = diff(state2, state3, map[ItemID]cause{12: {Event: EventReturned}}, []ItemID{2})
	if len(got) != 1 {
		t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
	}
	diffTestCheckDepChange(t, got[0], ChangeDependencyUnmet, 2, 12, StepStart, EventReturned, false)
}

// TestDeriveDiffSkipEndedAndCreated checks that ended and newly created items get no dependency changes.
func TestDeriveDiffSkipEndedAndCreated(t *testing.T) {
	t.Parallel()
	onCreated := diffTestItem(1, KindUnit, diffTestEvent(10, 0, EventCreated))
	onApproved := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventApproved),
	)
	dep := bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart}
	waiterActive := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	before := diffTestBookWithDeps(diffTestBook(onCreated, waiterActive), dep)

	t.Run("ended after write", func(t *testing.T) {
		waiterEnded := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
		)
		after := diffTestBookWithDeps(diffTestBook(onApproved, waiterEnded), dep)
		got := diff(before, after, map[ItemID]cause{
			1: {Event: EventApproved},
			2: {Event: EventCompleted},
		}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("ended item changes = %+v, want none", got)
		}
	})

	t.Run("active after write", func(t *testing.T) {
		after := diffTestBookWithDeps(diffTestBook(onApproved, waiterActive), dep)
		got := diff(before, after, map[ItemID]cause{1: {Event: EventApproved}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 1, StepStart, EventApproved, false)
	})

	t.Run("reopened then active after write", func(t *testing.T) {
		waiterEnded := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
		)
		beforeEnded := diffTestBookWithDeps(diffTestBook(onCreated, waiterEnded), dep)
		waiterReopened := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
			diffTestEvent(22, 3, EventReopened),
		)
		after := diffTestBookWithDeps(diffTestBook(onApproved, waiterReopened), dep)
		got := diff(beforeEnded, after, map[ItemID]cause{
			1: {Event: EventApproved},
			2: {Event: EventReopened},
		}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 1, StepStart, EventApproved, false)
	})

	t.Run("reopened ignores recorded ended results", func(t *testing.T) {
		recorded := false
		waiterEnded := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
		)
		waiterEnded.EndedStartMet = &recorded
		beforeEnded := diffTestBookWithDeps(diffTestBook(onApproved, waiterEnded), dep)
		waiterReopened := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
			diffTestEvent(22, 3, EventReopened),
		)
		after := diffTestBookWithDeps(diffTestBook(onApproved, waiterReopened), dep)
		got := diff(beforeEnded, after, map[ItemID]cause{2: {Event: EventReopened}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("reopened item changes = %+v, want none", got)
		}
	})

	t.Run("created in this call", func(t *testing.T) {
		newWaiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
		beforeNew := diffTestBook(onApproved)
		afterNew := diffTestBookWithDeps(diffTestBook(onApproved, newWaiter), dep)
		got := diff(beforeNew, afterNew, map[ItemID]cause{2: {Event: EventCreated}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("created item changes = %+v, want none", got)
		}
	})
}

// TestDeriveDiffDependencySetChanges checks that added, removed, and replaced dependencies use the waiter as cause.
func TestDeriveDiffDependencySetChanges(t *testing.T) {
	t.Parallel()
	waiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	on1Created := diffTestItem(1, KindUnit, diffTestEvent(10, 0, EventCreated))
	on1Approved := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventApproved),
	)
	on3Approved := diffTestItem(3, KindUnit,
		diffTestEvent(30, 0, EventCreated),
		diffTestEvent(31, 2, EventApproved),
	)

	t.Run("added unmet dependency", func(t *testing.T) {
		before := diffTestBook(waiter, on1Created)
		after := diffTestBookWithDeps(diffTestBook(waiter, on1Created),
			bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart})
		got := diff(before, after, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyUnmet, 2, 2, StepStart, "", false)
	})

	t.Run("added met dependency", func(t *testing.T) {
		before := diffTestBook(waiter, on1Approved)
		after := diffTestBookWithDeps(diffTestBook(waiter, on1Approved),
			bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart})
		got := diff(before, after, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("removed unmet dependency", func(t *testing.T) {
		before := diffTestBookWithDeps(diffTestBook(waiter, on1Created),
			bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart})
		after := diffTestBook(waiter, on1Created)
		got := diff(before, after, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 2, StepStart, "", false)
	})

	t.Run("replaced dependency target", func(t *testing.T) {
		oldDep := bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart}
		newDep := bookDep{Waiter: 2, On: 3, Until: EventApproved, Blocks: StepStart}
		unmet := diffTestBookWithDeps(diffTestBook(waiter, on1Created, on3Approved), oldDep)
		met := diffTestBookWithDeps(diffTestBook(waiter, on1Created, on3Approved), newDep)
		got := diff(unmet, met, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 2, StepStart, "", false)
		got = diff(met, unmet, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyUnmet, 2, 2, StepStart, "", false)
	})

	t.Run("reason only", func(t *testing.T) {
		before := diffTestBookWithDeps(diffTestBook(waiter, on1Approved),
			bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart, Reason: "old"})
		after := diffTestBookWithDeps(diffTestBook(waiter, on1Approved),
			bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart, Reason: "new"})
		got := diff(before, after, map[ItemID]cause{2: {}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})
}

// TestDeriveDiffCauseSelection checks that the smallest changed dependency item is the cause.
func TestDeriveDiffCauseSelection(t *testing.T) {
	t.Parallel()
	waiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	on5Created := diffTestItem(5, KindUnit, diffTestEvent(50, 0, EventCreated))
	on3Created := diffTestItem(3, KindUnit, diffTestEvent(30, 0, EventCreated))
	deps := []bookDep{
		{Waiter: 2, On: 5, Until: EventApproved, Blocks: StepStart},
		{Waiter: 2, On: 3, Until: EventApproved, Blocks: StepStart},
	}
	before := diffTestBookWithDeps(diffTestBook(waiter, on5Created, on3Created), deps...)
	on5Approved := diffTestItem(5, KindUnit,
		diffTestEvent(50, 0, EventCreated),
		diffTestEvent(51, 1, EventApproved),
	)
	on3Approved := diffTestItem(3, KindUnit,
		diffTestEvent(30, 0, EventCreated),
		diffTestEvent(31, 2, EventApproved),
	)
	after := diffTestBookWithDeps(diffTestBook(waiter, on5Approved, on3Approved), deps...)
	changed := map[ItemID]cause{
		5: {Event: EventBoarded},
		3: {Event: EventApproved},
	}
	got := diff(before, after, changed, []ItemID{2})
	if len(got) != 1 {
		t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
	}
	diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 3, StepStart, EventApproved, false)
}

// TestDeriveDiffDeletedCause checks that a deleted event marks the cause and its event name.
func TestDeriveDiffDeletedCause(t *testing.T) {
	t.Parallel()
	waiter := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	dep := bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepStart}

	t.Run("deleted until event", func(t *testing.T) {
		onApproved := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
		)
		onDeleted := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			bookEvent{ID: 11, At: diffTestTime(1), Event: EventApproved, Deleted: true},
		)
		before := diffTestBookWithDeps(diffTestBook(waiter, onApproved), dep)
		after := diffTestBookWithDeps(diffTestBook(waiter, onDeleted), dep)
		got := diff(before, after, map[ItemID]cause{1: {Event: EventApproved, Deleted: true}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyUnmet, 2, 1, StepStart, EventApproved, true)
	})

	t.Run("deleted blocker event", func(t *testing.T) {
		onReturned := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			diffTestEvent(12, 2, EventReturned),
		)
		onDeleted := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			bookEvent{ID: 12, At: diffTestTime(2), Event: EventReturned, Deleted: true},
		)
		before := diffTestBookWithDeps(diffTestBook(waiter, onReturned), dep)
		after := diffTestBookWithDeps(diffTestBook(waiter, onDeleted), dep)
		got := diff(before, after, map[ItemID]cause{1: {Event: EventReturned, Deleted: true}}, []ItemID{2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 2, 1, StepStart, EventReturned, true)
	})

	t.Run("deleted event without effect", func(t *testing.T) {
		onLanded := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			diffTestEvent(12, 2, EventLanded),
		)
		onDeleted := diffTestItem(1, KindUnit,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventApproved),
			bookEvent{ID: 12, At: diffTestTime(2), Event: EventLanded, Deleted: true},
		)
		before := diffTestBookWithDeps(diffTestBook(waiter, onLanded), dep)
		after := diffTestBookWithDeps(diffTestBook(waiter, onDeleted), dep)
		got := diff(before, after, map[ItemID]cause{1: {Event: EventLanded, Deleted: true}}, []ItemID{2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})
}

// TestDeriveDiffChildrenEnded checks when children-ended is appended for a task and when it is not.
func TestDeriveDiffChildrenEnded(t *testing.T) {
	t.Parallel()
	taskActive := diffTestItem(1, KindTask, diffTestEvent(10, 0, EventCreated))

	t.Run("last active unit withdrawn", func(t *testing.T) {
		unitEnded := diffTestItem(3, KindUnit,
			diffTestEvent(30, 0, EventCreated),
			diffTestEvent(31, 2, EventLanded),
		)
		unitEnded.Parent = 1
		unitActive := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
		unitActive.Parent = 1
		unitWithdrawn := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 3, EventWithdrawn),
		)
		unitWithdrawn.Parent = 1
		before := diffTestBook(taskActive, unitEnded, unitActive)
		after := diffTestBook(taskActive, unitEnded, unitWithdrawn)
		got := diff(before, after, map[ItemID]cause{2: {Event: EventWithdrawn}}, []ItemID{1, 2})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckChildChange(t, got[0], 1)
	})

	t.Run("task and unit end in same write", func(t *testing.T) {
		unit := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
		unit.Parent = 1
		before := diffTestBook(taskActive, unit)
		taskWithdrawn := diffTestItem(1, KindTask,
			diffTestEvent(10, 0, EventCreated),
			diffTestEvent(11, 1, EventWithdrawn),
		)
		unitWithdrawn := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 1, EventWithdrawn),
		)
		unitWithdrawn.Parent = 1
		after := diffTestBook(taskWithdrawn, unitWithdrawn)
		got := diff(before, after, map[ItemID]cause{
			1: {Event: EventWithdrawn},
			2: {Event: EventWithdrawn},
		}, []ItemID{1, 2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("last open unit moved out", func(t *testing.T) {
		endedUnit := diffTestItem(10, KindUnit,
			diffTestEvent(100, 0, EventCreated),
			diffTestEvent(101, 2, EventLanded),
		)
		endedUnit.Parent = 1
		activeUnit := diffTestItem(11, KindUnit, diffTestEvent(110, 0, EventCreated))
		activeUnit.Parent = 1
		otherTask := diffTestItem(2, KindTask, diffTestEvent(20, 0, EventCreated))
		before := diffTestBook(taskActive, otherTask, endedUnit, activeUnit)
		movedUnit := activeUnit
		movedUnit.Parent = 2
		after := diffTestBook(taskActive, otherTask, endedUnit, movedUnit)
		got := diff(before, after, map[ItemID]cause{11: {}}, []ItemID{2, 1, 11})
		if len(got) != 1 {
			t.Fatalf("len(changes) = %d, want 1: %+v", len(got), got)
		}
		diffTestCheckChildChange(t, got[0], 1)
	})

	t.Run("sole unit moved out", func(t *testing.T) {
		activeUnit := diffTestItem(11, KindUnit, diffTestEvent(110, 0, EventCreated))
		activeUnit.Parent = 1
		otherTask := diffTestItem(2, KindTask, diffTestEvent(20, 0, EventCreated))
		before := diffTestBook(taskActive, otherTask, activeUnit)
		movedUnit := activeUnit
		movedUnit.Parent = 2
		after := diffTestBook(taskActive, otherTask, movedUnit)
		got := diff(before, after, map[ItemID]cause{11: {}}, []ItemID{2, 1, 11})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("ended unit moved into empty task", func(t *testing.T) {
		endedUnit := diffTestItem(10, KindUnit,
			diffTestEvent(100, 0, EventCreated),
			diffTestEvent(101, 2, EventLanded),
		)
		before := diffTestBook(taskActive, endedUnit)
		movedUnit := endedUnit
		movedUnit.Parent = 1
		after := diffTestBook(taskActive, movedUnit)
		got := diff(before, after, map[ItemID]cause{10: {}}, []ItemID{1, 10})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})

	t.Run("unit reopened", func(t *testing.T) {
		unitEnded := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
		)
		unitEnded.Parent = 1
		unitReopened := diffTestItem(2, KindUnit,
			diffTestEvent(20, 0, EventCreated),
			diffTestEvent(21, 2, EventCompleted),
			diffTestEvent(22, 3, EventReopened),
		)
		unitReopened.Parent = 1
		before := diffTestBook(taskActive, unitEnded)
		after := diffTestBook(taskActive, unitReopened)
		got := diff(before, after, map[ItemID]cause{2: {Event: EventReopened}}, []ItemID{1, 2})
		if len(got) != 0 {
			t.Errorf("changes = %+v, want none", got)
		}
	})
}

// TestDeriveDiffOrder checks dependency change and children-ended ordering independent of affected order.
func TestDeriveDiffOrder(t *testing.T) {
	t.Parallel()
	task5 := diffTestItem(5, KindTask, diffTestEvent(50, 0, EventCreated))
	unit6Before := diffTestItem(6, KindUnit, diffTestEvent(60, 0, EventCreated))
	unit6Before.Parent = 5
	unit6After := diffTestItem(6, KindUnit,
		diffTestEvent(60, 0, EventCreated),
		diffTestEvent(61, 2, EventCompleted),
	)
	unit6After.Parent = 5
	task9 := diffTestItem(9, KindTask, diffTestEvent(90, 0, EventCreated))
	unit8Before := diffTestItem(8, KindUnit, diffTestEvent(80, 0, EventCreated))
	unit8Before.Parent = 9
	unit8After := diffTestItem(8, KindUnit,
		diffTestEvent(80, 0, EventCreated),
		diffTestEvent(81, 2, EventCompleted),
	)
	unit8After.Parent = 9

	unit1Before := diffTestItem(1, KindUnit, diffTestEvent(10, 0, EventCreated))
	unit1After := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventLanded),
	)
	unit2Before := diffTestItem(2, KindUnit, diffTestEvent(20, 0, EventCreated))
	unit2After := diffTestItem(2, KindUnit,
		diffTestEvent(20, 0, EventCreated),
		diffTestEvent(21, 1, EventApproved),
	)
	unit3Before := diffTestItem(3, KindUnit, diffTestEvent(30, 0, EventCreated))
	unit3After := diffTestItem(3, KindUnit,
		diffTestEvent(30, 0, EventCreated),
		diffTestEvent(31, 1, EventApproved),
	)
	waiter10 := diffTestItem(10, KindUnit, diffTestEvent(100, 0, EventCreated))
	waiter20 := diffTestItem(20, KindUnit, diffTestEvent(200, 0, EventCreated))
	deps := []bookDep{
		{Waiter: 20, On: 2, Until: EventApproved, Blocks: StepStart},
		{Waiter: 10, On: 1, Until: EventLanded, Blocks: StepBoard},
		{Waiter: 10, On: 3, Until: EventApproved, Blocks: StepStart},
	}
	before := diffTestBookWithDeps(diffTestBook(
		unit3Before, waiter20, task5, unit6Before, unit1Before, unit2Before,
		task9, unit8Before, waiter10,
	), deps...)
	after := diffTestBookWithDeps(diffTestBook(
		unit3After, waiter20, task5, unit6After, unit1After, unit2After,
		task9, unit8After, waiter10,
	), deps...)
	changed := map[ItemID]cause{
		6: {Event: EventCompleted},
		8: {Event: EventCompleted},
		1: {Event: EventLanded},
		2: {Event: EventApproved},
		3: {Event: EventApproved},
	}
	affected := []ItemID{20, 10, 6, 9, 2, 5, 10, 1, 8, 3}
	got := diff(before, after, changed, affected)
	if len(got) != 5 {
		t.Fatalf("len(changes) = %d, want 5: %+v", len(got), got)
	}
	diffTestCheckDepChange(t, got[0], ChangeDependencyMet, 10, 3, StepStart, EventApproved, false)
	diffTestCheckDepChange(t, got[1], ChangeDependencyMet, 10, 1, StepBoard, EventLanded, false)
	diffTestCheckDepChange(t, got[2], ChangeDependencyMet, 20, 2, StepStart, EventApproved, false)
	diffTestCheckChildChange(t, got[3], 5)
	diffTestCheckChildChange(t, got[4], 9)
}

// TestDeriveDiffMissingEntries checks that diff panics with the missing item ID for incomplete books.
func TestDeriveDiffMissingEntries(t *testing.T) {
	t.Parallel()
	item := func(id ItemID) bookItem {
		return diffTestItem(id, KindUnit, diffTestEvent(EventID(id*10), 0, EventCreated))
	}
	dep := bookDep{Waiter: 2, On: 1, Until: EventStarted, Blocks: StepStart}

	t.Run("missing after item", func(t *testing.T) {
		before := diffTestBook(item(2))
		after := diffTestBook()
		diffTestExpectPanic(t, "missing item 2", func() {
			diff(before, after, nil, []ItemID{2})
		})
	})

	t.Run("missing before item", func(t *testing.T) {
		before := diffTestBook()
		after := diffTestBook(item(2))
		diffTestExpectPanic(t, "missing item 2", func() {
			diff(before, after, nil, []ItemID{2})
		})
	})

	t.Run("missing dependency target in before", func(t *testing.T) {
		before := diffTestBookWithDeps(diffTestBook(item(2)), dep)
		after := diffTestBookWithDeps(diffTestBook(item(1), item(2)), dep)
		diffTestExpectPanic(t, "missing item 1", func() {
			diff(before, after, map[ItemID]cause{1: {Event: EventStarted}}, []ItemID{2})
		})
	})

	t.Run("missing dependency target in after", func(t *testing.T) {
		before := diffTestBookWithDeps(diffTestBook(item(1), item(2)), dep)
		after := diffTestBookWithDeps(diffTestBook(item(2)), dep)
		diffTestExpectPanic(t, "missing item 1", func() {
			diff(before, after, map[ItemID]cause{1: {Event: EventStarted}}, []ItemID{2})
		})
	})

	t.Run("missing unit for work item", func(t *testing.T) {
		workItem := diffTestItem(3, KindWorkItem, diffTestEvent(30, 0, EventCreated))
		workItem.Parent = 2
		b := diffTestBook(workItem)
		diffTestExpectPanic(t, "missing unit 2", func() {
			diff(b, b, nil, []ItemID{3})
		})
	})
}

// TestDeriveDiffDeletedEndingGap checks that deleting a mistaken ending does not report dependency changes missed while ended.
func TestDeriveDiffDeletedEndingGap(t *testing.T) {
	t.Parallel()
	t10, t20 := diffTestTime(10), diffTestTime(20)
	unit1Approved := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventApproved),
	)
	unit1Returned := diffTestItem(1, KindUnit,
		diffTestEvent(10, 0, EventCreated),
		diffTestEvent(11, 1, EventApproved),
		diffTestEvent(12, 30, EventReturned),
	)
	unit2Approved := diffTestItem(2, KindUnit,
		diffTestEvent(20, 0, EventCreated),
		diffTestEvent(21, 10, EventApproved),
	)
	unit2Withdrawn := diffTestItem(2, KindUnit,
		diffTestEvent(20, 0, EventCreated),
		diffTestEvent(21, 10, EventApproved),
		diffTestEvent(22, 20, EventWithdrawn),
	)
	unit2DeletedWithdrawal := diffTestItem(2, KindUnit,
		diffTestEvent(20, 0, EventCreated),
		diffTestEvent(21, 10, EventApproved),
		bookEvent{ID: 22, At: t20, Event: EventWithdrawn, Deleted: true},
	)
	dep := bookDep{Waiter: 2, On: 1, Until: EventApproved, Blocks: StepBoard, Reason: "wait"}
	bookAt := func(unit1, unit2 bookItem) book {
		return diffTestBookWithDeps(diffTestBook(unit1, unit2), dep)
	}
	at10 := bookAt(unit1Approved, unit2Approved)
	at20 := bookAt(unit1Approved, unit2Withdrawn)
	at30 := bookAt(unit1Returned, unit2Withdrawn)
	at40 := bookAt(unit1Returned, unit2DeletedWithdrawal)

	if got := diff(at10, at20, map[ItemID]cause{2: {Event: EventWithdrawn}}, []ItemID{2}); len(got) != 0 {
		t.Errorf("withdrawal changes = %+v, want none", got)
	}
	if got := diff(at20, at30, map[ItemID]cause{1: {Event: EventReturned}}, []ItemID{1, 2}); len(got) != 0 {
		t.Errorf("dependency flip while ended changes = %+v, want none", got)
	}
	if got := diff(at30, at40, map[ItemID]cause{2: {Event: EventWithdrawn, Deleted: true}}, []ItemID{2}); len(got) != 0 {
		t.Errorf("deleting withdrawal changes = %+v, want none", got)
	}

	got := derive(at40, 2)
	if got.Status != EventApproved || !got.StatusAt.Equal(t10) {
		t.Errorf("Status = %q at %v, want approved at %v", got.Status, got.StatusAt, t10)
	}
	if got.Blocked == nil || got.Blocked.Step != StepBoard || !got.Blocked.Since.Equal(t10) {
		t.Errorf("Blocked = %+v, want board since %v", got.Blocked, t10)
	}
	if spans := blockedSpans(nil, false, got.Blocked.Since); !reflect.DeepEqual(spans, []Span{{From: t10}}) {
		t.Errorf("spans = %+v, want open span from %v", spans, t10)
	}
}

// TestDeriveBlockedSpansNoChanges checks that without changes met decides the whole span.
func TestDeriveBlockedSpansNoChanges(t *testing.T) {
	t.Parallel()
	since := diffTestTime(1)
	if got := blockedSpans(nil, true, since); got != nil {
		t.Errorf("met with no changes = %+v, want nil", got)
	}
	if got := blockedSpans([]Change{}, true, since); got != nil {
		t.Errorf("met with empty changes = %+v, want nil", got)
	}
	got := blockedSpans(nil, false, since)
	want := []Span{{From: since}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unmet with no changes = %+v, want %+v", got, want)
	}
}

// TestDeriveBlockedSpansTransitions checks span boundaries from ordered dependency changes.
func TestDeriveBlockedSpansTransitions(t *testing.T) {
	t.Parallel()
	since := diffTestTime(1)
	zero := time.Time{}
	t2, t3, t4, t5 := diffTestTime(2), diffTestTime(3), diffTestTime(4), diffTestTime(5)
	cases := []struct {
		name    string
		since   time.Time
		changes []Change
		met     bool
		want    []Span
	}{
		{
			name:    "one met closes initial span",
			since:   since,
			changes: []Change{{Seq: 1, Kind: ChangeDependencyMet, At: t2}},
			met:     true,
			want:    []Span{{From: since, To: t2}},
		},
		{
			name:    "one unmet opens later span",
			since:   since,
			changes: []Change{{Seq: 1, Kind: ChangeDependencyUnmet, At: t3}},
			met:     false,
			want:    []Span{{From: t3, To: zero}},
		},
		{
			name:  "alternating ends met",
			since: since,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: t2},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: t3},
				{Seq: 3, Kind: ChangeDependencyMet, At: t4},
			},
			met:  true,
			want: []Span{{From: since, To: t2}, {From: t3, To: t4}},
		},
		{
			name:  "alternating ends unmet",
			since: since,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: t2},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: t3},
				{Seq: 3, Kind: ChangeDependencyMet, At: t4},
				{Seq: 4, Kind: ChangeDependencyUnmet, At: t5},
			},
			met:  false,
			want: []Span{{From: since, To: t2}, {From: t3, To: t4}, {From: t5, To: zero}},
		},
		{
			name:  "unmet then met",
			since: since,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyUnmet, At: t2},
				{Seq: 2, Kind: ChangeDependencyMet, At: t3},
			},
			met:  true,
			want: []Span{{From: t2, To: t3}},
		},
		{
			name:  "non dependency change ignored",
			since: since,
			changes: []Change{
				{Seq: 1, Kind: ChangeEvent, At: t2},
				{Seq: 2, Kind: ChangeDependencyMet, At: t3},
			},
			met:  true,
			want: []Span{{From: since, To: t3}},
		},
		{
			name:  "change before since then met",
			since: t2,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyUnmet, At: diffTestTime(1)},
				{Seq: 2, Kind: ChangeDependencyMet, At: t4},
			},
			met:  true,
			want: []Span{{From: t2, To: t4}},
		},
		{
			name:  "change before since then unmet",
			since: t2,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: diffTestTime(1)},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: t4},
			},
			met:  false,
			want: []Span{{From: t4, To: zero}},
		},
		{
			name:  "change times run backwards",
			since: since,
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: diffTestTime(4)},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: diffTestTime(3)},
				{Seq: 3, Kind: ChangeDependencyMet, At: diffTestTime(5)},
			},
			met:  true,
			want: []Span{{From: since, To: diffTestTime(4)}, {From: diffTestTime(4), To: diffTestTime(5)}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := blockedSpans(tc.changes, tc.met, tc.since)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("spans = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestDeriveBlockedSpansSameTime checks that zero-length blocked spans are omitted at equal times.
func TestDeriveBlockedSpansSameTime(t *testing.T) {
	t.Parallel()
	t1, t2, t3 := diffTestTime(1), diffTestTime(2), diffTestTime(3)
	zero := time.Time{}
	cases := []struct {
		name    string
		changes []Change
		met     bool
		want    []Span
	}{
		{
			name: "blocked on both sides of same instant",
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: t2},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: t2},
			},
			met:  false,
			want: []Span{{From: t1, To: t2}, {From: t2, To: zero}},
		},
		{
			name: "zero length blocked omitted",
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyUnmet, At: t2},
				{Seq: 2, Kind: ChangeDependencyMet, At: t2},
			},
			met:  true,
			want: nil,
		},
		{
			name:    "met at since",
			changes: []Change{{Seq: 1, Kind: ChangeDependencyMet, At: t1}},
			met:     true,
			want:    nil,
		},
		{
			name:    "unmet at since",
			changes: []Change{{Seq: 1, Kind: ChangeDependencyUnmet, At: t1}},
			met:     false,
			want:    []Span{{From: t1, To: zero}},
		},
		{
			name: "unmet at since then met",
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyUnmet, At: t1},
				{Seq: 2, Kind: ChangeDependencyMet, At: t3},
			},
			met:  true,
			want: []Span{{From: t1, To: t3}},
		},
		{
			name: "met at since then unmet",
			changes: []Change{
				{Seq: 1, Kind: ChangeDependencyMet, At: t1},
				{Seq: 2, Kind: ChangeDependencyUnmet, At: t3},
			},
			met:  false,
			want: []Span{{From: t3, To: zero}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := blockedSpans(tc.changes, tc.met, t1)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("spans = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestDeriveDurationRules checks duration names, skipped events, and reversed timestamps.
func TestDeriveDurationRules(t *testing.T) {
	t.Parallel()
	prev := bookEvent{ID: 1, At: diffTestTime(2), Event: EventStarted}
	this := bookEvent{ID: 2, At: diffTestTime(5), Event: EventSubmitted}
	backfilledPrev := prev
	backfilledPrev.Backfilled = true
	backfilledThis := this
	backfilledThis.Backfilled = true
	deletedPrev := prev
	deletedPrev.Deleted = true
	deletedThis := this
	deletedThis.Deleted = true
	reversedPrev := bookEvent{ID: 3, At: diffTestTime(5), Event: EventStarted}
	reversedThis := bookEvent{ID: 4, At: diffTestTime(2), Event: EventSubmitted}
	samePrev := bookEvent{ID: 5, At: diffTestTime(5), Event: EventStarted}
	sameThis := bookEvent{ID: 6, At: diffTestTime(5), Event: EventSubmitted}
	backfilledReversed := backfilledPrev
	backfilledReversed.At = diffTestTime(9)

	cases := []struct {
		name     string
		prev     bookEvent
		this     bookEvent
		wantName string
		wantD    time.Duration
		wantOK   bool
	}{
		{"normal", prev, this, "started..submitted", 3 * time.Minute, true},
		{"backfilled prev", backfilledPrev, this, "started..submitted", 0, false},
		{"backfilled this", prev, backfilledThis, "started..submitted", 0, false},
		{"both backfilled", backfilledPrev, backfilledThis, "started..submitted", 0, false},
		{"deleted prev", deletedPrev, this, "started..submitted", 0, false},
		{"deleted this", prev, deletedThis, "started..submitted", 0, false},
		{"backfilled reversed", backfilledReversed, this, "started..submitted", 0, false},
		{"reversed", reversedPrev, reversedThis, "started..submitted", 0, true},
		{"equal times", samePrev, sameThis, "started..submitted", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, d, ok := duration(tc.prev, tc.this)
			if name != tc.wantName || d != tc.wantD || ok != tc.wantOK {
				t.Errorf("duration = (%q, %v, %v), want (%q, %v, %v)",
					name, d, ok, tc.wantName, tc.wantD, tc.wantOK)
			}
		})
	}
}

// TestDeriveMedian checks median over empty, odd, even, and large slices without changing input.
func TestDeriveMedian(t *testing.T) {
	t.Parallel()
	maxDuration := time.Duration(1<<63 - 1)
	cases := []struct {
		name string
		in   []time.Duration
		want time.Duration
	}{
		{"nil", nil, 0},
		{"empty", []time.Duration{}, 0},
		{"single", []time.Duration{7 * time.Second}, 7 * time.Second},
		{"odd unsorted", []time.Duration{5 * time.Second, 1 * time.Second, 3 * time.Second}, 3 * time.Second},
		{"even fractional", []time.Duration{4 * time.Second, 1 * time.Second, 3 * time.Second, 2 * time.Second}, 2500 * time.Millisecond},
		{"even whole", []time.Duration{1 * time.Second, 3 * time.Second}, 2 * time.Second},
		{"even truncates", []time.Duration{1, 2}, 1},
		{"large", []time.Duration{maxDuration, maxDuration}, maxDuration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := append([]time.Duration(nil), tc.in...)
			if got := median(tc.in); got != tc.want {
				t.Errorf("median = %v, want %v", got, tc.want)
			}
			if len(tc.in) > 0 && !reflect.DeepEqual(tc.in, original) {
				t.Errorf("median modified input to %v, want %v", tc.in, original)
			}
		})
	}
}
