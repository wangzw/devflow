package host

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
)

type lateBindFakeNotifyService struct {
	notify.Service

	mu       sync.Mutex
	calls    []notify.AnomalyStates
	recorder *[]string
}

func (s *lateBindFakeNotifyService) SetAnomalyStates(a notify.AnomalyStates) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, a)
	if s.recorder != nil {
		*s.recorder = append(*s.recorder, "bind")
	}
}

func (s *lateBindFakeNotifyService) setCalls() []notify.AnomalyStates {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notify.AnomalyStates(nil), s.calls...)
}

type lateBindFakeReconcileService struct {
	reconcile.Service
}

func (*lateBindFakeReconcileService) Closed(*gorm.DB, []int64) ([]int64, error) {
	return nil, nil
}

var (
	_ reconcile.Service    = (*lateBindFakeReconcileService)(nil)
	_ notify.AnomalyStates = (*lateBindFakeReconcileService)(nil)
)

type lateBindFakeSessionService struct {
	session.Service

	mu       sync.Mutex
	calls    [][]session.HandoverStep
	recorder *[]string
}

func (s *lateBindFakeSessionService) SetHandoverSteps(steps ...session.HandoverStep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, slices.Clone(steps))
	if s.recorder != nil {
		*s.recorder = append(*s.recorder, "bind handover")
	}
}

func (s *lateBindFakeSessionService) setCalls() [][]session.HandoverStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

type lateBindFakeLedgerService struct {
	ledger.Service
}

var (
	_ session.Service      = (*lateBindFakeSessionService)(nil)
	_ session.HandoverStep = (*lateBindFakeLedgerService)(nil)
)

func lateBindFakeProviderModule(name string, token, svc any, events *[]string) core.Module {
	return core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: token}},
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_" + strings.ReplaceAll(name, "-", "_") + ".sql": &fstest.MapFile{
				Data: []byte("CREATE TABLE IF NOT EXISTS " + strings.ReplaceAll(name, "-", "_") + " (id INTEGER PRIMARY KEY);"),
			},
		}}},
		New: func(context.Context, *core.Registry) (any, error) {
			*events = append(*events, "new "+name)
			return svc, nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "start "+name)
			return nil
		},
	}
}

func lateBindFakeNotifyModule(name string, svc *lateBindFakeNotifyService, events *[]string) core.Module {
	return core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: (*notify.Service)(nil)}},
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_fake_notify.sql": &fstest.MapFile{Data: []byte("CREATE TABLE IF NOT EXISTS fake_notify (id INTEGER PRIMARY KEY);")},
		}}},
		New: func(context.Context, *core.Registry) (any, error) {
			*events = append(*events, "new "+name)
			return svc, nil
		},
		Init: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "init "+name)
			return nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "start "+name)
			return nil
		},
		Stop: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "stop "+name)
			return nil
		},
	}
}

func lateBindFakeReconcileModule(name string, svc *lateBindFakeReconcileService, events *[]string) core.Module {
	return core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: (*reconcile.Service)(nil)}},
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_fake_reconcile.sql": &fstest.MapFile{Data: []byte("CREATE TABLE IF NOT EXISTS fake_reconcile (id INTEGER PRIMARY KEY);")},
		}}},
		New: func(context.Context, *core.Registry) (any, error) {
			*events = append(*events, "new "+name)
			return svc, nil
		},
		Init: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "init "+name)
			return nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "start "+name)
			return nil
		},
		Stop: func(context.Context, *core.Registry, any) error {
			*events = append(*events, "stop "+name)
			return nil
		},
	}
}

func lateBindStartOptions(dir string, modules []core.Module) StartOptions {
	return startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
		return modules
	})
}

// TestHostAnomalyStatesBinding checks that host registers the Init-only late
// binding module only when notify and reconcile providers are present, calls
// SetAnomalyStates once with the resolved reconcile service after both modules
// are constructed and before any module starts, skips missing providers,
// returns resolution failures as assembly errors, and keeps offline migrate
// free of the binding.
func TestHostAnomalyStatesBinding(t *testing.T) {
	t.Run("descriptor has only Init", func(t *testing.T) {
		mod := lateBindModule()
		if mod.Name != hostNotifyAnomalyStatesModuleName {
			t.Errorf("module name = %q, want %q", mod.Name, hostNotifyAnomalyStatesModuleName)
		}
		if mod.Init == nil {
			t.Fatal("late binding module has no Init")
		}
		if mod.Prepare != nil || mod.New != nil || mod.Migrate != nil || mod.Start != nil || mod.Serve != nil || mod.Stop != nil || mod.Close != nil {
			t.Error("late binding module declares a lifecycle callback other than Init")
		}
		if len(mod.Provides) != 0 || len(mod.Resources) != 0 {
			t.Errorf("late binding module declares provides=%#v resources=%#v, want none", mod.Provides, mod.Resources)
		}
		wantRequires := []core.Requirement{
			{Token: (*notify.Service)(nil)},
			{Token: (*reconcile.Service)(nil)},
			{Token: (*session.Service)(nil), Optional: true},
			{Token: (*ledger.Service)(nil), Optional: true},
		}
		if !slices.Equal(mod.Requires, wantRequires) {
			t.Errorf("late binding requires = %#v, want %#v", mod.Requires, wantRequires)
		}
	})

	t.Run("both providers bind once before start", func(t *testing.T) {
		dir := t.TempDir()
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reconcileSvc := &lateBindFakeReconcileService{}
		modules := []core.Module{
			lateBindFakeNotifyModule("fake-notify", notifySvc, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		inst := startTestStart(t, context.Background(), lateBindStartOptions(dir, modules))
		if _, ok := inst.registry.Lookup(hostNotifyAnomalyStatesModuleName); !ok {
			t.Fatalf("late binding module was not registered: %v", moduleNames(inst.registry))
		}
		if !inst.registry.Participating(hostNotifyAnomalyStatesModuleName) {
			t.Errorf("late binding module is not participating: %v", moduleNames(inst.registry))
		}
		calls := notifySvc.setCalls()
		if len(calls) != 1 || calls[0] != notify.AnomalyStates(reconcileSvc) {
			t.Fatalf("SetAnomalyStates calls = %#v, want one call with the reconcile service instance", calls)
		}
		if got := countEvent(events, "bind"); got != 1 {
			t.Errorf("bind events = %d, want 1 (%v)", got, events)
		}
		newNotify := slices.Index(events, "new fake-notify")
		newReconcile := slices.Index(events, "new fake-reconcile")
		bind := slices.Index(events, "bind")
		if bind < 0 || newNotify < 0 || newReconcile < 0 {
			t.Fatalf("missing expected events in %v", events)
		}
		if bind < newNotify || bind < newReconcile {
			t.Errorf("bind at %d ran before New events (%d, %d): %v", bind, newNotify, newReconcile, events)
		}
		for i, event := range events {
			if strings.HasPrefix(event, "start ") && i < bind {
				t.Errorf("module started before binding: %v", events)
			}
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if calls := notifySvc.setCalls(); len(calls) != 1 {
			t.Errorf("SetAnomalyStates calls after Stop = %#v, want still one call", calls)
		}
	})

	for _, tc := range []struct {
		name    string
		modules func(notifySvc *lateBindFakeNotifyService, reconcileSvc *lateBindFakeReconcileService, events *[]string) []core.Module
	}{
		{
			name: "only notify skips binding",
			modules: func(notifySvc *lateBindFakeNotifyService, _ *lateBindFakeReconcileService, events *[]string) []core.Module {
				return []core.Module{lateBindFakeNotifyModule("fake-notify", notifySvc, events)}
			},
		},
		{
			name: "only reconcile skips binding",
			modules: func(_ *lateBindFakeNotifyService, reconcileSvc *lateBindFakeReconcileService, events *[]string) []core.Module {
				return []core.Module{lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, events)}
			},
		},
		{
			name: "no providers skips binding",
			modules: func(_ *lateBindFakeNotifyService, _ *lateBindFakeReconcileService, _ *[]string) []core.Module {
				return nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var events []string
			notifySvc := &lateBindFakeNotifyService{recorder: &events}
			reconcileSvc := &lateBindFakeReconcileService{}
			modules := tc.modules(notifySvc, reconcileSvc, &events)
			inst := startTestStart(t, context.Background(), lateBindStartOptions(dir, modules))
			if _, ok := inst.registry.Lookup(hostNotifyAnomalyStatesModuleName); ok {
				t.Fatalf("late binding module registered without both providers: %v", moduleNames(inst.registry))
			}
			if inst.registry.Participating(hostNotifyAnomalyStatesModuleName) {
				t.Errorf("late binding module participating without both providers: %v", moduleNames(inst.registry))
			}
			if calls := notifySvc.setCalls(); len(calls) != 0 {
				t.Errorf("SetAnomalyStates calls = %#v, want none", calls)
			}
		})
	}

	t.Run("resolution failure returns an assembly error", func(t *testing.T) {
		dir := t.TempDir()
		var events []string
		notifyA := &lateBindFakeNotifyService{recorder: &events}
		notifyB := &lateBindFakeNotifyService{}
		reconcileSvc := &lateBindFakeReconcileService{}
		modules := []core.Module{
			lateBindFakeNotifyModule("fake-notify-a", notifyA, &events),
			lateBindFakeNotifyModule("fake-notify-b", notifyB, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		inst, err := startTestTry(t, context.Background(), lateBindStartOptions(dir, modules))
		if err == nil {
			t.Cleanup(func() {
				stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = inst.Stop(stopCtx)
			})
			t.Fatal("Start succeeded, want a late binding resolution error")
		}
		if inst != nil {
			t.Errorf("Start returned instance %v on error, want nil", inst)
		}
		startErr := startTestExpectStartError(t, err, StartModule)
		if !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Errorf("Start error = %v, want ErrAmbiguousProvider", err)
		}
		if !strings.Contains(startErr.Error(), hostNotifyAnomalyStatesModuleName) {
			t.Errorf("Start error = %q, want late binding module %q", startErr.Error(), hostNotifyAnomalyStatesModuleName)
		}
		if calls := notifyA.setCalls(); len(calls) != 0 {
			t.Errorf("SetAnomalyStates calls on first notify provider = %#v, want none", calls)
		}
		if calls := notifyB.setCalls(); len(calls) != 0 {
			t.Errorf("SetAnomalyStates calls on second notify provider = %#v, want none", calls)
		}
		startTestAssertLockFree(t, dir)
	})

	t.Run("offline migrate does not construct or bind modules", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "")
		cfg, err := LoadConfig(configPath)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		paths := pathsOf(dataDir)
		if err := prepareFiles(paths); err != nil {
			t.Fatalf("prepareFiles: %v", err)
		}
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reconcileSvc := &lateBindFakeReconcileService{}
		modules := []core.Module{
			lateBindFakeNotifyModule("fake-notify", notifySvc, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		fingerprint := migrateTestFingerprint(t, modules)
		var diagnostics bytes.Buffer
		driveErr := driveMigrations(context.Background(), paths, cfg, modules, fingerprint, &diagnostics)
		startTestLogDiagnostics(t, &diagnostics)
		if driveErr != nil {
			t.Fatalf("driveMigrations: %v", driveErr)
		}
		if len(events) != 0 {
			t.Errorf("offline migrate ran module lifecycle: %v", events)
		}
		if calls := notifySvc.setCalls(); len(calls) != 0 {
			t.Errorf("offline migrate called SetAnomalyStates: %#v", calls)
		}
	})
}

// TestHostHandoverStepsBinding checks that the late binding module hands
// session exactly the ledger and notify services as hand-over steps, ledger
// first, once after every module is constructed and before any module starts,
// and leaves the steps unset when ledger is not assembled.
func TestHostHandoverStepsBinding(t *testing.T) {
	t.Run("ledger then notify before start", func(t *testing.T) {
		dir := t.TempDir()
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reconcileSvc := &lateBindFakeReconcileService{}
		sessionSvc := &lateBindFakeSessionService{recorder: &events}
		ledgerSvc := &lateBindFakeLedgerService{}
		modules := []core.Module{
			lateBindFakeProviderModule("fake-session", (*session.Service)(nil), sessionSvc, &events),
			lateBindFakeProviderModule("fake-ledger", (*ledger.Service)(nil), ledgerSvc, &events),
			lateBindFakeNotifyModule("fake-notify", notifySvc, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		inst := startTestStart(t, context.Background(), lateBindStartOptions(dir, modules))
		calls := sessionSvc.setCalls()
		if len(calls) != 1 {
			t.Fatalf("SetHandoverSteps calls = %#v, want one call", calls)
		}
		want := []session.HandoverStep{ledgerSvc, notifySvc}
		if !slices.Equal(calls[0], want) {
			t.Fatalf("hand-over steps = %#v, want the ledger service then the notify service %#v", calls[0], want)
		}
		if got := notifySvc.setCalls(); len(got) != 1 || got[0] != notify.AnomalyStates(reconcileSvc) {
			t.Errorf("SetAnomalyStates calls = %#v, want one call with the reconcile service instance", got)
		}
		bind := slices.Index(events, "bind handover")
		for _, name := range []string{"fake-session", "fake-ledger", "fake-notify", "fake-reconcile"} {
			if created := slices.Index(events, "new "+name); created < 0 || created > bind {
				t.Errorf("hand-over binding at %d did not follow New of %s: %v", bind, name, events)
			}
		}
		for i, event := range events {
			if strings.HasPrefix(event, "start ") && i < bind {
				t.Errorf("module started before the hand-over binding: %v", events)
			}
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})

	t.Run("missing ledger leaves the steps unset", func(t *testing.T) {
		dir := t.TempDir()
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reconcileSvc := &lateBindFakeReconcileService{}
		sessionSvc := &lateBindFakeSessionService{recorder: &events}
		modules := []core.Module{
			lateBindFakeProviderModule("fake-session", (*session.Service)(nil), sessionSvc, &events),
			lateBindFakeNotifyModule("fake-notify", notifySvc, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		inst := startTestStart(t, context.Background(), lateBindStartOptions(dir, modules))
		if calls := sessionSvc.setCalls(); len(calls) != 0 {
			t.Errorf("SetHandoverSteps calls = %#v, want none without a ledger provider", calls)
		}
		if got := notifySvc.setCalls(); len(got) != 1 {
			t.Errorf("SetAnomalyStates calls = %#v, want one call", got)
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := inst.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

func countEvent(events []string, want string) int {
	count := 0
	for _, event := range events {
		if event == want {
			count++
		}
	}
	return count
}
