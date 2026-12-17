package ledger

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

func createDependencyErr(t *testing.T, err error, want apperr.Code) string {
	t.Helper()
	if err == nil {
		t.Fatalf("checkDependency returned nil, want %q", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("checkDependency error = %v, want code %q", err, want)
	}
	return err.Error()
}

// TestCreateDependencyUntilRules checks the allowed until events for each waited kind and rejects every other event.
func TestCreateDependencyUntilRules(t *testing.T) {
	t.Parallel()
	onTask := Item{ID: 10, Kind: KindTask, Title: "Task"}
	onUnit := Item{ID: 11, Kind: KindUnit, Title: "Unit"}
	onWork := Item{ID: 12, Kind: KindWorkItem, Title: "Work item"}
	waiter := Item{ID: 2, Kind: KindUnit, Title: "Waiting unit"}

	allEvents := []Event{
		EventCreated, EventDispatched, EventReplanned, EventStarted, EventSubmitted,
		EventReturned, EventApproved, EventBoarded, EventUnboarded, EventLanded,
		EventCompleted, EventWithdrawn, EventReopened, Event("unknown"),
	}
	allowed := map[ItemID][]Event{
		onTask.ID: {EventCompleted},
		onUnit.ID: {EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded, EventCompleted},
		onWork.ID: {EventStarted, EventCompleted},
	}
	allowedSet := make(map[ItemID]map[Event]bool)
	for id, events := range allowed {
		set := make(map[Event]bool, len(events))
		for _, event := range events {
			set[event] = true
		}
		allowedSet[id] = set
	}

	cases := []Item{onTask, onUnit, onWork}
	for _, on := range cases {
		on := on
		t.Run("allowed on "+string(on.Kind), func(t *testing.T) {
			for _, until := range allowed[on.ID] {
				d := dependencyInput{On: "1", Until: string(until), Blocks: "start", Reason: "reason"}
				if err := checkDependency(waiter, on, d); err != nil {
					t.Errorf("until %q on %s: %v, want nil", until, on.Kind, err)
				}
			}
		})
		t.Run("disallowed on "+string(on.Kind), func(t *testing.T) {
			for _, until := range allEvents {
				if allowedSet[on.ID][until] {
					continue
				}
				d := dependencyInput{On: "1", Until: string(until), Blocks: "start", Reason: "reason"}
				detail := createDependencyErr(t, checkDependency(waiter, on, d), apperr.InvalidArgument)
				if !strings.Contains(detail, "until") || !strings.Contains(detail, string(until)) {
					t.Errorf("until %q detail = %q", until, detail)
				}
				for _, allowedUntil := range allowed[on.ID] {
					if !strings.Contains(detail, string(allowedUntil)) {
						t.Errorf("until %q detail = %q, does not list allowed value %q", until, detail, allowedUntil)
					}
				}
			}
		})
	}
}

func dependencyCycleSeed(t *testing.T, f *fixture, project external.ProjectID, kind Kind, title string, parent ItemID, ended bool, depOn ItemID) ItemID {
	t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if err := tx.Create(&eventRow{ItemID: row.ID, Position: 1, At: f.clock.Now(), Event: EventCreated}).Error; err != nil {
			return err
		}
		if ended {
			if err := tx.Create(&eventRow{ItemID: row.ID, Position: 2, At: f.clock.Now(), Event: EventCompleted}).Error; err != nil {
				return err
			}
		}
		if depOn != 0 {
			return tx.Create(&dependencyRow{
				ItemID: row.ID, DependsOn: depOn, Until: EventStarted, Blocks: StepStart, Reason: "cycle seed",
			}).Error
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seeding cycle item %q: %v", title, err)
	}
	return row.ID
}

// TestCheckCycleSkipsEndedExpansion checks checkCycle does not expand ended items and still finds open cycles.
func TestCheckCycleSkipsEndedExpansion(t *testing.T) {
	t.Parallel()

	t.Run("query count independent of ended chain", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		project := f.external.addProject("example/app")
		makeChain := func(prefix string, n int) ItemID {
			var prev ItemID
			for i := 0; i < n; i++ {
				prev = dependencyCycleSeed(t, f, project, KindUnit, fmt.Sprintf("%s-%d", prefix, i), 0, true, prev)
			}
			return prev
		}
		chain5 := makeChain("five", 5)
		new5 := dependencyCycleSeed(t, f, project, KindUnit, "new-five", 0, false, chain5)
		chain50 := makeChain("fifty", 50)
		new50 := dependencyCycleSeed(t, f, project, KindUnit, "new-fifty", 0, false, chain50)

		measure := func(id ItemID) int {
			var cycleErr error
			count := loadTestCountQueries(t, f.db, func() {
				if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
					cycleErr = f.svc.checkCycle(tx, []ItemID{id}, nil)
					return nil
				}); err != nil {
					t.Fatalf("reading for checkCycle: %v", err)
				}
			})
			if cycleErr != nil {
				t.Fatalf("checkCycle error: %v", cycleErr)
			}
			return count
		}
		q5 := measure(new5)
		q50 := measure(new50)
		if q5 == 0 {
			t.Fatal("checkCycle issued no queries")
		}
		if q5 != q50 {
			t.Errorf("checkCycle queries: 5 ended units = %d, 50 ended units = %d", q5, q50)
		}
	})

	t.Run("open cycle next to ended item", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		project := f.external.addProject("example/app")
		a := dependencyCycleSeed(t, f, project, KindUnit, "open A", 0, false, 0)
		b := dependencyCycleSeed(t, f, project, KindUnit, "open B", 0, false, 0)
		ended := dependencyCycleSeed(t, f, project, KindUnit, "ended E", 0, true, a)
		err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Create(&[]dependencyRow{
				{ItemID: a, DependsOn: b, Until: EventStarted, Blocks: StepStart, Reason: "A waits B"},
				{ItemID: b, DependsOn: a, Until: EventStarted, Blocks: StepStart, Reason: "B waits A"},
				{ItemID: a, DependsOn: ended, Until: EventStarted, Blocks: StepStart, Reason: "A waits ended E"},
			}).Error
		})
		if err != nil {
			t.Fatalf("seeding open cycle dependencies: %v", err)
		}
		var cycleErr error
		if err = dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			cycleErr = f.svc.checkCycle(tx, []ItemID{a}, nil)
			return nil
		}); err != nil {
			t.Fatalf("reading for checkCycle: %v", err)
		}
		coded, ok := apperr.CodeOf(cycleErr)
		if !ok || coded != apperr.DependencyCycle {
			t.Fatalf("checkCycle error = %v, want %q", cycleErr, apperr.DependencyCycle)
		}
		detail := cycleErr.Error()
		for _, want := range []string{"open A", "open B", "item " + fmt.Sprint(a), "item " + fmt.Sprint(b)} {
			if !strings.Contains(detail, want) {
				t.Errorf("cycle detail %q does not contain %q", detail, want)
			}
		}
		if strings.Contains(detail, "ended E") || strings.Contains(detail, "item "+fmt.Sprint(ended)) {
			t.Errorf("cycle detail %q names ended item %d", detail, ended)
		}
	})
}

// TestCreateDependencyBlocksAndFields checks blocks values, required fields, and the task and work-item combinations.
func TestCreateDependencyBlocksAndFields(t *testing.T) {
	t.Parallel()
	onUnit := Item{ID: 11, Kind: KindUnit, Title: "Waited unit"}
	waiterUnit := Item{ID: 2, Kind: KindUnit, Title: "Waiting unit"}
	waiterWork := Item{ID: 3, Kind: KindWorkItem, Title: "Waiting work item"}
	waiterTask := Item{ID: 1, Kind: KindTask, Title: "Waiting task"}

	for _, blocks := range []string{"start", "board"} {
		d := dependencyInput{On: "1", Until: "started", Blocks: blocks, Reason: "reason"}
		if err := checkDependency(waiterUnit, onUnit, d); err != nil {
			t.Errorf("unit blocks %q: %v", blocks, err)
		}
	}
	if err := checkDependency(waiterWork, onUnit, dependencyInput{
		On: "1", Until: "started", Blocks: "start", Reason: "reason",
	}); err != nil {
		t.Errorf("work item blocks start: %v", err)
	}
	detail := createDependencyErr(t, checkDependency(waiterWork, onUnit, dependencyInput{
		On: "1", Until: "started", Blocks: "board", Reason: "reason",
	}), apperr.InvalidArgument)
	for _, part := range []string{"blocks", "board", "Work item"} {
		if !strings.Contains(detail, part) {
			t.Errorf("work item board detail = %q, want %q", detail, part)
		}
	}
	detail = createDependencyErr(t, checkDependency(waiterUnit, onUnit, dependencyInput{
		On: "1", Until: "started", Blocks: "land", Reason: "reason",
	}), apperr.InvalidArgument)
	if !strings.Contains(detail, "blocks") || !strings.Contains(detail, "land") {
		t.Errorf("invalid blocks detail = %q", detail)
	}
	detail = createDependencyErr(t, checkDependency(waiterTask, onUnit, dependencyInput{
		On: "1", Until: "started", Blocks: "start", Reason: "reason",
	}), apperr.InvalidArgument)
	for _, part := range []string{"task", "unit", "dependenc"} {
		if !strings.Contains(detail, part) {
			t.Errorf("task waiter detail = %q, want %q", detail, part)
		}
	}

	fieldCases := []struct {
		name   string
		d      dependencyInput
		fields []string
	}{
		{name: "missing on", d: dependencyInput{Until: "started", Blocks: "start", Reason: "reason"}, fields: []string{"on"}},
		{name: "missing until", d: dependencyInput{On: "1", Blocks: "start", Reason: "reason"}, fields: []string{"until"}},
		{name: "missing blocks", d: dependencyInput{On: "1", Until: "started", Reason: "reason"}, fields: []string{"blocks"}},
		{name: "missing reason", d: dependencyInput{On: "1", Until: "started", Blocks: "start"}, fields: []string{"reason"}},
		{name: "whitespace reason", d: dependencyInput{On: "1", Until: "started", Blocks: "start", Reason: " \t"}, fields: []string{"reason"}},
	}
	for _, tc := range fieldCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			detail := createDependencyErr(t, checkDependency(waiterUnit, onUnit, tc.d), apperr.InvalidArgument)
			for _, field := range tc.fields {
				if !strings.Contains(detail, field) {
					t.Errorf("detail = %q, does not contain %q", detail, field)
				}
			}
		})
	}
}
