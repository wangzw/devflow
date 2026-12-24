package host

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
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

func lateBindRegistry(modules []core.Module) *core.Registry {
	reg := core.New()
	for _, module := range modules {
		reg.Register(module)
	}
	registerLateBind(reg, modules)
	return reg
}

func driveLateBindRegistry(t *testing.T, reg *core.Registry, events *[]string) error {
	t.Helper()
	participants := make([]string, 0)
	for _, module := range reg.Modules() {
		participants = append(participants, module.Name)
	}
	return reg.Drive(context.Background(), core.Drive{
		Depth:        core.StageStart,
		Participants: participants,
		Action: func(context.Context, *core.Registry) error {
			*events = append(*events, "action")
			return nil
		},
	})
}

// TestHostAnomalyStatesBinding checks that host registers the Init-only late
// binding module only when notify and reconcile providers are present, calls
// SetAnomalyStates once with the resolved reconcile service after both modules
// are constructed and before any module starts, skips missing providers,
// propagates resolution errors, and keeps offline migrate free of the binding.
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
		}
		if !slices.Equal(mod.Requires, wantRequires) {
			t.Errorf("late binding requires = %#v, want %#v", mod.Requires, wantRequires)
		}
	})

	t.Run("both providers bind once before start", func(t *testing.T) {
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reconcileSvc := &lateBindFakeReconcileService{}
		modules := []core.Module{
			lateBindFakeNotifyModule("fake-notify", notifySvc, &events),
			lateBindFakeReconcileModule("fake-reconcile", reconcileSvc, &events),
		}
		reg := lateBindRegistry(modules)
		if _, ok := reg.Lookup(hostNotifyAnomalyStatesModuleName); !ok {
			t.Fatalf("late binding module was not registered: %v", moduleNames(reg))
		}
		if err := driveLateBindRegistry(t, reg, &events); err != nil {
			t.Fatalf("Drive: %v", err)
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
		if action := slices.Index(events, "action"); action < bind {
			t.Errorf("action at %d ran before bind at %d: %v", action, bind, events)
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
			var events []string
			notifySvc := &lateBindFakeNotifyService{recorder: &events}
			reconcileSvc := &lateBindFakeReconcileService{}
			modules := tc.modules(notifySvc, reconcileSvc, &events)
			reg := lateBindRegistry(modules)
			if _, ok := reg.Lookup(hostNotifyAnomalyStatesModuleName); ok {
				t.Fatalf("late binding module registered without both providers: %v", moduleNames(reg))
			}
			if err := driveLateBindRegistry(t, reg, &events); err != nil {
				t.Fatalf("Drive: %v", err)
			}
			if calls := notifySvc.setCalls(); len(calls) != 0 {
				t.Errorf("SetAnomalyStates calls = %#v, want none", calls)
			}
		})
	}

	t.Run("resolution failures are returned", func(t *testing.T) {
		mod := lateBindModule()
		if err := mod.Init(context.Background(), core.New(), nil); err == nil {
			t.Fatal("Init with no providers succeeded, want an error")
		}
		var events []string
		notifySvc := &lateBindFakeNotifyService{recorder: &events}
		reg := core.New()
		reg.Register(lateBindFakeNotifyModule("fake-notify", notifySvc, &events))
		reg.Supply(notifySvc, "fake-notify")
		if err := mod.Init(context.Background(), reg, nil); err == nil {
			t.Fatal("Init without reconcile provider succeeded, want an error")
		}
		if calls := notifySvc.setCalls(); len(calls) != 0 {
			t.Errorf("SetAnomalyStates calls = %#v, want none on resolution failure", calls)
		}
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
		if err := driveMigrations(context.Background(), paths, cfg, modules, fingerprint); err != nil {
			t.Fatalf("driveMigrations: %v", err)
		}
		if len(events) != 0 {
			t.Errorf("offline migrate ran module lifecycle: %v", events)
		}
		if calls := notifySvc.setCalls(); len(calls) != 0 {
			t.Errorf("offline migrate called SetAnomalyStates: %#v", calls)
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
