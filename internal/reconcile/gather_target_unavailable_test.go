package reconcile

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

type targetUnavailableCall struct {
	Tx      *gorm.DB
	Project external.ProjectID
	Target  string
}

type fakeTargetUnavailableReader struct {
	mu        sync.Mutex
	calls     []targetUnavailableCall
	intervals []train.TargetUnavailableInterval
	err       error
}

func (r *fakeTargetUnavailableReader) TargetUnavailable(tx *gorm.DB, project external.ProjectID, target string) ([]train.TargetUnavailableInterval, error) {
	r.mu.Lock()
	r.calls = append(r.calls, targetUnavailableCall{Tx: tx, Project: project, Target: target})
	var intervals []train.TargetUnavailableInterval
	if r.intervals != nil {
		intervals = append([]train.TargetUnavailableInterval(nil), r.intervals...)
	}
	err := r.err
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return intervals, nil
}

func (r *fakeTargetUnavailableReader) callList() []targetUnavailableCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]targetUnavailableCall(nil), r.calls...)
}

func targetUnavailableApprovedRules() *rules.Rules {
	return &rules.Rules{Within: []rules.Within{{
		After:  string(ledger.EventApproved),
		Expect: []string{string(ledger.EventBoarded)},
		Limit:  rules.Limit{Fixed: time.Hour},
		Tell:   []rules.Role{rules.RoleOwner},
	}}}
}

// TestModuleTargetUnavailableOptionalDependency checks the optional train reader resolves to nil when absent, is taken up when provided, and propagates other resolve errors.
func TestModuleTargetUnavailableOptionalDependency(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	t.Run("missing provider leaves reader nil", func(t *testing.T) {
		t.Parallel()
		handle := dbtest.Open(t, Module(Options{}))
		ext := newFakeExternal()
		led := newFakeLedger()
		reg := moduleTestRegistry(t, handle, ext, led, &fakeNotifier{}, nil)
		result, err := Module(Options{Clock: testclock.New(now)}).New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New without train reader: %v", err)
		}
		s, ok := result.(*service)
		if !ok {
			t.Fatalf("Module.New result = %T, want *service", result)
		}
		if s.targetUnavailable != nil {
			t.Fatalf("targetUnavailable = %v, want nil without a train provider", s.targetUnavailable)
		}
		in, _, _ := gatherRunTx(t, handle, s, gatherRequest{
			Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
			Now:     now,
			Rules:   targetUnavailableApprovedRules(),
		})
		if len(in.TargetUnavailable) != 0 {
			t.Errorf("TargetUnavailable = %+v, want empty without a train provider", in.TargetUnavailable)
		}
	})

	t.Run("provided reader is resolved", func(t *testing.T) {
		t.Parallel()
		handle := dbtest.Open(t, Module(Options{}))
		reg := moduleTestRegistry(t, handle, newFakeExternal(), newFakeLedger(), &fakeNotifier{}, nil)
		reader := &fakeTargetUnavailableReader{}
		reg.Register(core.Module{
			Name:     "test-module-train-reader",
			Provides: []core.Provision{{Token: (*train.TargetUnavailableReader)(nil)}},
		})
		reg.Supply(reader, "test-module-train-reader")
		result, err := Module(Options{Clock: testclock.New(now)}).New(t.Context(), reg)
		if err != nil {
			t.Fatalf("Module.New with train reader: %v", err)
		}
		s, ok := result.(*service)
		if !ok {
			t.Fatalf("Module.New result = %T, want *service", result)
		}
		if s.targetUnavailable != reader {
			t.Errorf("targetUnavailable = %v, want the provided reader %v", s.targetUnavailable, reader)
		}
	})

	t.Run("other resolve errors are returned", func(t *testing.T) {
		t.Parallel()
		handle := dbtest.Open(t, Module(Options{}))
		reg := moduleTestRegistry(t, handle, newFakeExternal(), newFakeLedger(), &fakeNotifier{}, nil)
		for _, name := range []string{"test-module-train-reader-a", "test-module-train-reader-b"} {
			reg.Register(core.Module{
				Name:     name,
				Provides: []core.Provision{{Token: (*train.TargetUnavailableReader)(nil)}},
			})
			reg.Supply(&fakeTargetUnavailableReader{}, name)
		}
		if _, err := Module(Options{Clock: testclock.New(now)}).New(t.Context(), reg); !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Fatalf("Module.New error = %v, want ambiguous provider", err)
		}
	})
}

// TestGatherTargetUnavailableReadConditions checks the reader is called at most once only for a full gather with Approved or Unboarded timing rules.
func TestGatherTargetUnavailableReadConditions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 4, 6, 7, 8, 9, 0, time.UTC)
	project := external.Project{ID: 7, Name: "example/app", Target: "release"}
	relevant := targetUnavailableApprovedRules()
	unrelated := &rules.Rules{Within: []rules.Within{
		{
			After:  string(ledger.EventDispatched),
			Expect: []string{string(ledger.EventStarted)},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		},
		{
			After:  rules.TargetCIStarted,
			Expect: []string{rules.TargetCIFinished},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		},
	}}

	cases := []struct {
		name string
		req  gatherRequest
	}{
		{name: "skip target", req: gatherRequest{Project: project, Now: now, Rules: relevant, SkipTarget: true}},
		{name: "no rules", req: gatherRequest{Project: project, Now: now}},
		{name: "no within rules", req: gatherRequest{Project: project, Now: now, Rules: &rules.Rules{StatusLabels: []string{"in-progress"}}}},
		{name: "unrelated timing rules", req: gatherRequest{Project: project, Now: now, Rules: unrelated}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, _, _, svc := newGatherService(t, now)
			reader := &fakeTargetUnavailableReader{err: errors.New("reader must not be called")}
			svc.targetUnavailable = reader
			in, _, _ := gatherRunTx(t, db, svc, tc.req)
			if len(in.TargetUnavailable) != 0 {
				t.Errorf("TargetUnavailable = %+v, want empty", in.TargetUnavailable)
			}
			if calls := reader.callList(); len(calls) != 0 {
				t.Errorf("reader calls = %+v, want none", calls)
			}
		})
	}

	t.Run("train disabled", func(t *testing.T) {
		t.Parallel()
		db, _, _, svc := newGatherService(t, now)
		if svc.targetUnavailable != nil {
			t.Fatalf("newGatherService targetUnavailable = %v, want nil by default", svc.targetUnavailable)
		}
		in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: relevant})
		if len(in.TargetUnavailable) != 0 {
			t.Errorf("TargetUnavailable = %+v, want empty when train is disabled", in.TargetUnavailable)
		}
	})
}

// TestGatherTargetUnavailableReadsOnceForCanonicalTarget checks a full gather queries the project's canonical target once in the caller transaction and preserves interval bounds unclipped.
func TestGatherTargetUnavailableReadsOnceForCanonicalTarget(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 7, 8, 9, 10, 0, time.UTC)
	project := external.Project{ID: 7, Name: "example/app", Target: "release"}
	firstStart := now.Add(-3 * time.Hour)
	firstEnd := now.Add(-2 * time.Hour)
	secondStart := now.Add(-30 * time.Minute)
	thirdStart := now.Add(-10 * time.Minute)
	thirdEnd := now.Add(time.Hour) // beyond now: gather must not clip it

	db, _, _, svc := newGatherService(t, now)
	reader := &fakeTargetUnavailableReader{intervals: []train.TargetUnavailableInterval{
		{Condition: train.TargetUnavailableBroken, Start: firstStart, End: firstEnd},
		{Condition: train.TargetUnavailablePaused, Start: secondStart},
		{Condition: train.TargetUnavailableFull, Start: thirdStart, End: thirdEnd},
	}}
	svc.targetUnavailable = reader
	r := &rules.Rules{Within: []rules.Within{
		{
			After:  string(ledger.EventApproved),
			Expect: []string{string(ledger.EventBoarded)},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		},
		{
			After:  string(ledger.EventUnboarded),
			Expect: []string{string(ledger.EventStarted)},
			Limit:  rules.Limit{Fixed: time.Hour},
			Tell:   []rules.Role{rules.RoleOwner},
		},
	}}

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
	calls := reader.callList()
	if len(calls) != 1 {
		t.Fatalf("reader calls = %+v, want exactly one", calls)
	}
	if calls[0].Tx != tx {
		t.Errorf("reader tx = %p, want caller tx %p", calls[0].Tx, tx)
	}
	if calls[0].Project != project.ID || calls[0].Target != project.Target {
		t.Errorf("reader query = project %d target %q, want project %d target %q",
			calls[0].Project, calls[0].Target, project.ID, project.Target)
	}
	want := []unavailableSpan{
		{Start: firstStart, End: firstEnd},
		{Start: secondStart},
		{Start: thirdStart, End: thirdEnd},
	}
	if len(in.TargetUnavailable) != len(want) {
		t.Fatalf("TargetUnavailable = %+v, want %+v", in.TargetUnavailable, want)
	}
	for i := range want {
		got := in.TargetUnavailable[i]
		if !got.Start.Equal(want[i].Start) || !got.End.Equal(want[i].End) {
			t.Errorf("TargetUnavailable[%d] = %+v, want %+v", i, got, want[i])
		}
	}
}

// TestGatherTargetUnavailableUnboardedOnlyRule checks an Unboarded-only timing rule reads the project's canonical target once in the caller transaction and preserves interval bounds when mapping them to unavailable spans.
func TestGatherTargetUnavailableUnboardedOnlyRule(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 8, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 9, Name: "example/app", Target: "release"}
	firstStart := now.Add(-4 * time.Hour)
	firstEnd := now.Add(-3 * time.Hour)
	secondStart := now.Add(-20 * time.Minute)
	secondEnd := now.Add(30 * time.Minute) // beyond now: gather must not clip it

	db, _, _, svc := newGatherService(t, now)
	reader := &fakeTargetUnavailableReader{intervals: []train.TargetUnavailableInterval{
		{Condition: train.TargetUnavailableBroken, Start: firstStart, End: firstEnd},
		{Condition: train.TargetUnavailableFull, Start: secondStart, End: secondEnd},
	}}
	svc.targetUnavailable = reader
	r := &rules.Rules{Within: []rules.Within{{
		After:  string(ledger.EventUnboarded),
		Expect: []string{string(ledger.EventStarted)},
		Limit:  rules.Limit{Fixed: time.Hour},
		Tell:   []rules.Role{rules.RoleOwner},
	}}}

	in, _, tx := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: r})
	calls := reader.callList()
	if len(calls) != 1 {
		t.Fatalf("reader calls = %+v, want exactly one", calls)
	}
	if calls[0].Tx != tx {
		t.Errorf("reader tx = %p, want caller tx %p", calls[0].Tx, tx)
	}
	if calls[0].Project != project.ID || calls[0].Target != project.Target {
		t.Errorf("reader query = project %d target %q, want project %d target %q",
			calls[0].Project, calls[0].Target, project.ID, project.Target)
	}
	want := []unavailableSpan{
		{Start: firstStart, End: firstEnd},
		{Start: secondStart, End: secondEnd},
	}
	if len(in.TargetUnavailable) != len(want) {
		t.Fatalf("TargetUnavailable = %+v, want %+v", in.TargetUnavailable, want)
	}
	for i := range want {
		got := in.TargetUnavailable[i]
		if !got.Start.Equal(want[i].Start) || !got.End.Equal(want[i].End) {
			t.Errorf("TargetUnavailable[%d] = %+v, want %+v", i, got, want[i])
		}
	}
}

// TestGatherTargetUnavailableEmptyResult checks nil and empty reader results leave the input empty without failing.
func TestGatherTargetUnavailableEmptyResult(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 8, 9, 10, 11, 0, time.UTC)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	cases := []struct {
		name      string
		intervals []train.TargetUnavailableInterval
	}{
		{name: "nil result"},
		{name: "empty result", intervals: []train.TargetUnavailableInterval{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, _, _, svc := newGatherService(t, now)
			reader := &fakeTargetUnavailableReader{intervals: tc.intervals}
			svc.targetUnavailable = reader
			in, _, _ := gatherRunTx(t, db, svc, gatherRequest{Project: project, Now: now, Rules: targetUnavailableApprovedRules()})
			if len(reader.callList()) != 1 {
				t.Errorf("reader calls = %+v, want one", reader.callList())
			}
			if len(in.TargetUnavailable) != 0 {
				t.Errorf("TargetUnavailable = %+v, want empty", in.TargetUnavailable)
			}
		})
	}
}

// TestGatherTargetUnavailableError checks a reader error fails gather wrapped as target unavailable without continuing.
func TestGatherTargetUnavailableError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 9, 10, 11, 12, 0, time.UTC)
	sentinel := errors.New("target unavailable read failed")
	db, _, _, svc := newGatherService(t, now)
	reader := &fakeTargetUnavailableReader{err: sentinel}
	svc.targetUnavailable = reader
	_, _, err := gatherTry(t, db, svc, gatherRequest{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Now:     now,
		Rules:   targetUnavailableApprovedRules(),
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("gather error = %v, want wrapped %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "reconcile: gathering target unavailable:") {
		t.Errorf("gather error = %q, want gathering target unavailable wrapper", err.Error())
	}
	if calls := reader.callList(); len(calls) != 1 {
		t.Errorf("reader calls = %+v, want one", calls)
	}
}

// TestCheckTargetUnavailableErrorLeavesStateUnchanged checks the second gather reads intervals once and a reader error aborts the check before any judgement is applied.
func TestCheckTargetUnavailableErrorLeavesStateUnchanged(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Waiting task", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 2, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.led.putOwners(1, 1)
	f.led.putChanges(ledger.Change{Seq: 9, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	raised := now.Add(-2 * time.Minute)
	gatherInsertAnomaly(t, f.db, anomalyRow{
		ProjectID: 1,
		Kind:      KindIssueUnrecorded,
		Key:       "issue/7",
		Since:     raised,
		Text:      "unchanged",
		RaisedAt:  &raised,
	})
	before := loadCheckAnomalies(t, f.db)

	sentinel := errors.New("target unavailable read failed")
	reader := &fakeTargetUnavailableReader{err: sentinel}
	f.svc.targetUnavailable = reader
	err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: targetUnavailableApprovedRules()})
	if !errors.Is(err, sentinel) {
		t.Fatalf("check error = %v, want %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "reconcile: gathering target unavailable:") {
		t.Errorf("check error = %q, want gathering target unavailable wrapper", err.Error())
	}
	if calls := reader.callList(); len(calls) != 1 {
		t.Fatalf("reader calls = %+v, want one on the full second gather only", calls)
	}
	if calls := reader.callList(); calls[0].Project != 1 || calls[0].Target != "main" {
		t.Errorf("reader query = project %d target %q, want project 1 target main", calls[0].Project, calls[0].Target)
	}
	if after := loadCheckAnomalies(t, f.db); !reflect.DeepEqual(after, before) {
		t.Errorf("anomalies changed after reader error: before %+v after %+v", before, after)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices = %+v, want none after reader error", notices)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("flow position = %+v, want absent after reader error", pos)
	}
}
