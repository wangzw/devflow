package testkit

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit/changelogtest"
)

const harnessChangelogStream = "test.harness.events"

// TestHarnessChangelogLog checks that the default Harness keeps its baseline
// switches off while exposing the real changelog capabilities over the
// migrated tables and resolving a fresh instance after Restart.
func TestHarnessChangelogLog(t *testing.T) {
	h := NewHarness(t)
	h.Start()

	cfg := h.Config()
	if cfg.TrainEnabled {
		t.Fatal("default Harness enabled train in the production configuration")
	}
	if cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Errorf("default Harness observe = enabled %v metrics %v, want false/false",
			cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	if cfg.Peers.Enabled {
		t.Error("default Harness enabled peers in the production configuration")
	}
	if _, err := harnessResolvePeers(h); err == nil {
		t.Error("default Harness resolved a peers service")
	}

	firstLog := h.ChangelogLog()
	firstStarter := h.ChangelogStarter()
	if firstLog == nil {
		t.Fatal("ChangelogLog returned nil")
	}
	if firstStarter == nil {
		t.Fatal("ChangelogStarter returned nil")
	}
	if firstLog != Resolve[changelog.Log](h) {
		t.Error("ChangelogLog differs from Resolve[changelog.Log]")
	}
	if firstStarter != Resolve[changelog.Starter](h) {
		t.Error("ChangelogStarter differs from Resolve[changelog.Starter]")
	}

	handle := Resolve[speeddb.Database](h).DB()
	if _, err := firstLog.Latest(handle, harnessChangelogStream); !errors.Is(err, changelog.ErrUnknownStream) {
		t.Errorf("default Harness Latest on an undeclared stream = %v, want ErrUnknownStream", err)
	}
	assertHarnessChangelogSchema(t, handle)
	assertHarnessChangelogCounts(t, handle, 0, 0, 0)

	h.Restart(withTestModules(func(c host.Config, clk clock.Clock) []core.Module {
		return append(host.DefaultModules(c, clk),
			changelogtest.Streams(changelog.Stream{Name: harnessChangelogStream}))
	}))

	secondLog := h.ChangelogLog()
	secondStarter := h.ChangelogStarter()
	if secondLog == firstLog {
		t.Fatal("ChangelogLog returned the instance from before Restart")
	}
	if secondStarter == firstStarter {
		t.Fatal("ChangelogStarter returned the instance from before Restart")
	}
	if secondLog != Resolve[changelog.Log](h) {
		t.Error("ChangelogLog after Restart differs from Resolve[changelog.Log]")
	}
	if secondStarter != Resolve[changelog.Starter](h) {
		t.Error("ChangelogStarter after Restart differs from Resolve[changelog.Starter]")
	}

	restartedHandle := Resolve[speeddb.Database](h).DB()
	assertHarnessChangelogSchema(t, restartedHandle)
	assertHarnessChangelogCounts(t, restartedHandle, 0, 0, 0)

	record := changelog.Record{
		Kind: "test.harness",
		Key:  "key-1",
		Data: json.RawMessage(`{"ok":true}`),
	}
	var position int64
	if err := restartedHandle.Transaction(func(tx *gorm.DB) error {
		var err error
		position, err = secondLog.Append(tx, harnessChangelogStream, record)
		return err
	}); err != nil {
		t.Fatalf("appending on the restarted Harness database: %v", err)
	}
	if position != 1 {
		t.Errorf("first Append on the restarted Harness returned position %d, want 1", position)
	}
	page, err := secondLog.Read(restartedHandle, harnessChangelogStream, 0, 10)
	if err != nil {
		t.Fatalf("reading the restarted Harness stream: %v", err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("Read returned %d entries, want 1", len(page.Entries))
	}
	entry := page.Entries[0]
	if entry.Kind != record.Kind || string(entry.Data) != string(record.Data) {
		t.Errorf("read entry = kind %q data %s, want %q %s", entry.Kind, entry.Data, record.Kind, record.Data)
	}
	assertHarnessChangelogCounts(t, restartedHandle, 1, 1, 0)

	h.Stop()
}

func assertHarnessChangelogSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	if got := harnessQueryCount(t, db,
		"SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?",
		changelogdb.ModuleName, "0001_changelog.sql"); got != 1 {
		t.Errorf("db_migrations rows for changelog.db/0001_changelog.sql = %d, want 1", got)
	}
}

func assertHarnessChangelogCounts(t *testing.T, db *gorm.DB, streams, entries, positions int64) {
	t.Helper()
	if got := harnessQueryCount(t, db, "SELECT COUNT(*) FROM changelog_streams"); got != streams {
		t.Errorf("changelog_streams rows = %d, want %d", got, streams)
	}
	if got := harnessQueryCount(t, db, "SELECT COUNT(*) FROM changelog_entries"); got != entries {
		t.Errorf("changelog_entries rows = %d, want %d", got, entries)
	}
	if got := harnessQueryCount(t, db, "SELECT COUNT(*) FROM changelog_positions"); got != positions {
		t.Errorf("changelog_positions rows = %d, want %d", got, positions)
	}
}

func harnessQueryCount(t *testing.T, db *gorm.DB, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(query, args...).Scan(&count).Error; err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}
