package notify

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/changelogtest"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const notifyTestPollInterval = 20 * time.Millisecond

type notifyAssembly struct {
	DB      *gorm.DB
	Log     changelog.Log
	Starter changelog.Starter
}

func openNotifyDB(t testing.TB, o Options, extra ...core.Module) *notifyAssembly {
	t.Helper()
	return openNotifyDBWithBusyTimeout(t, o, 0, extra...)
}

func openNotifyDBWithBusyTimeout(t testing.TB, o Options, busyTimeout time.Duration, extra ...core.Module) *notifyAssembly {
	t.Helper()
	schema := core.Module{
		Name: ModuleName,
		Resources: []any{
			db.Migrations{FS: migrationFS()},
			changelog.Stream{Name: streamNotifications, Retention: o.Retention},
		},
	}
	modules := append([]core.Module{schema}, extra...)
	assembly := changelogtest.StartWith(t, changelogtest.Options{
		ChangelogItems: map[string]any{"poll-interval": notifyTestPollInterval.String()},
		BusyTimeout:    busyTimeout,
	}, modules...)
	return &notifyAssembly{DB: assembly.DB, Log: assembly.Log, Starter: assembly.Starter}
}

func openNotifyDBAt(t *testing.T, path string, o Options, extra ...core.Module) *notifyAssembly {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"db.sqlite": map[string]any{
			"dsn":                        dbtx.DSN(path),
			db.SlowStatementThresholdKey: dbtest.SlowStatementThreshold().String(),
		},
		"changelog": map[string]any{
			"db": map[string]any{"poll-interval": notifyTestPollInterval.String()},
		},
	})
	if err != nil {
		t.Fatalf("encode defaults: %v", err)
	}
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(sqlite.Module())
	reg.Register(changelogdb.Module())
	reg.Register(core.Module{
		Name:      "notify-db-defaults",
		Resources: []any{testDefaultsDocument{body: body}},
	})
	reg.Register(core.Module{
		Name: ModuleName,
		Resources: []any{
			db.Migrations{FS: migrationFS()},
			changelog.Stream{Name: streamNotifications, Retention: o.Retention},
		},
	})
	for _, module := range extra {
		reg.Register(module)
	}
	reader := loadConfigLoggingDiagnostics(t, reg, nil)
	reg.Supply(reader, config.ModuleName)

	opened := make(chan *notifyAssembly, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(context.Background(), core.Drive{
			Depth:        core.StageStart,
			Participants: []string{sqlite.ModuleName, changelogdb.ModuleName, ModuleName},
			Action: func(_ context.Context, r *core.Registry) error {
				logCap, resolveErr := core.Resolve[changelog.Log](r)
				if resolveErr != nil {
					return resolveErr
				}
				starter, resolveErr := core.Resolve[changelog.Starter](r)
				if resolveErr != nil {
					return resolveErr
				}
				database, resolveErr := core.Resolve[db.Database](r)
				if resolveErr != nil {
					return resolveErr
				}
				opened <- &notifyAssembly{DB: database.DB(), Log: logCap, Starter: starter}
				<-release
				return nil
			},
		})
	}()
	select {
	case assembly := <-opened:
		var once sync.Once
		t.Cleanup(func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("openNotifyDBAt: stopping assembly: %v", err)
				}
			})
		})
		return assembly
	case err := <-finished:
		t.Fatalf("openNotifyDBAt: %v", err)
		return nil
	}
}

func streamEntries(t testing.TB, log changelog.Log, db *gorm.DB) []changelog.Entry {
	t.Helper()
	page, err := log.Read(db, streamNotifications, 0, 1000)
	if err != nil {
		t.Fatalf("reading stream %q: %v", streamNotifications, err)
	}
	return page.Entries
}

func requireStreamLatest(t testing.TB, log changelog.Log, db *gorm.DB, want int64) {
	t.Helper()
	got, err := log.Latest(db, streamNotifications)
	if err != nil {
		t.Fatalf("latest of stream %q: %v", streamNotifications, err)
	}
	if got != want {
		t.Fatalf("latest of stream %q = %d, want %d", streamNotifications, got, want)
	}
}

func registerChangelogProviders(reg *core.Registry, assembly *notifyAssembly) {
	reg.Register(core.Module{
		Name: "test-changelog",
		Provides: []core.Provision{
			{Token: (*changelog.Log)(nil)},
			{Token: (*changelog.Starter)(nil)},
		},
	})
	reg.Supply(assembly.Log, "test-changelog")
}
