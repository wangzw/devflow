package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func peersMigrationModules(modules []core.Module) []string {
	var names []string
	for _, module := range modules {
		for _, resource := range module.Resources {
			if _, ok := resource.(speeddb.Migrations); ok {
				names = append(names, module.Name)
				break
			}
		}
	}
	slices.Sort(names)
	return names
}

// TestPeersTopicMigrationAndFingerprint checks that the peers module declares
// no migrations and enabling peers changes neither the migration module set
// nor the schema fingerprint.
func TestPeersTopicMigrationAndFingerprint(t *testing.T) {
	clk := testclock.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	disabled := DefaultModules(Config{}, clk)
	peersConfig := Config{}
	peersConfig.Peers.Enabled = true
	enabled := DefaultModules(peersConfig, clk)

	peerModule := peers.Module(peers.Options{DataDir: t.TempDir(), Clock: clk})
	peerMigrations := peersMigrationModules([]core.Module{peerModule})
	if len(peerMigrations) != 0 {
		t.Errorf("peers module declares migrations: %v", peerMigrations)
	}

	disabledMigrations := peersMigrationModules(disabled)
	enabledMigrations := peersMigrationModules(enabled)
	if slices.Contains(disabledMigrations, peers.ModuleName) || slices.Contains(enabledMigrations, peers.ModuleName) {
		t.Errorf("peers declared in migration modules: disabled=%v enabled=%v", disabledMigrations, enabledMigrations)
	}
	if !slices.Equal(disabledMigrations, enabledMigrations) {
		t.Errorf("migration modules changed with peers enabled: disabled=%v enabled=%v", disabledMigrations, enabledMigrations)
	}
	if got, want := migrateTestFingerprint(t, enabled), migrateTestFingerprint(t, disabled); got != want {
		t.Errorf("enabled peers fingerprint = %s, want baseline %s", got, want)
	}
}

// TestPeersTopicOfflineMigrate checks that offline migrate neither creates a
// missing peers.topic nor modifies an existing one, even with peers enabled.
func TestPeersTopicOfflineMigrate(t *testing.T) {
	t.Run("missing file stays missing", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "peers:\n  enabled: true\n")
		if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		topic := pathsOf(dataDir).PeersTopic
		if _, err := os.Stat(topic); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("offline migrate created peers.topic; stat got %v", err)
		}
	})

	t.Run("existing file is preserved", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "peers:\n  enabled: true\n")
		topic := pathsOf(dataDir).PeersTopic
		if err := os.MkdirAll(filepath.Dir(topic), 0o700); err != nil {
			t.Fatalf("mkdir data dir: %v", err)
		}
		const content = "not-a-valid-topic\n"
		dataDirTestWriteFile(t, topic, 0o644, content)
		if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		dataDirTestCheckFile(t, topic, 0o644, content)
	})

	t.Run("unwritable file is preserved", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "peers:\n  enabled: true\n")
		topic := pathsOf(dataDir).PeersTopic
		if err := os.MkdirAll(filepath.Dir(topic), 0o700); err != nil {
			t.Fatalf("mkdir data dir: %v", err)
		}
		const content = "not-a-valid-topic\n"
		dataDirTestWriteFile(t, topic, 0o400, content)
		if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		dataDirTestCheckFile(t, topic, 0o400, content)
	})

	t.Run("directory at peers.topic is preserved", func(t *testing.T) {
		dir := t.TempDir()
		configPath, dataDir := migrateTestWriteConfig(t, dir, "peers:\n  enabled: true\n")
		topic := pathsOf(dataDir).PeersTopic
		if err := os.MkdirAll(filepath.Dir(topic), 0o700); err != nil {
			t.Fatalf("mkdir data dir: %v", err)
		}
		if err := os.Mkdir(topic, 0o755); err != nil {
			t.Fatalf("mkdir peers.topic: %v", err)
		}
		if err := os.Chmod(topic, 0o755); err != nil {
			t.Fatalf("chmod peers.topic: %v", err)
		}
		const sentinel = "keep\n"
		sentinelPath := filepath.Join(topic, "sentinel")
		dataDirTestWriteFile(t, sentinelPath, 0o600, sentinel)
		if err := runMigrateWithModules(context.Background(), configPath, DefaultModules); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		dataDirTestCheckDir(t, topic, 0o755)
		dataDirTestCheckFile(t, sentinelPath, 0o600, sentinel)
	})
}

// TestPeersTopicNotBackedUp checks that a migration safety snapshot copies only
// the database and leaves peers.topic untouched beside it.
func TestPeersTopicNotBackedUp(t *testing.T) {
	dir := t.TempDir()
	configPath, dataDir := migrateTestWriteConfig(t, dir, "peers:\n  enabled: true\n")
	paths := pathsOf(dataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}
	backupTestSeed(t, paths.Database)
	const content = "devflow-0123456789abcdef\n"
	dataDirTestWriteFile(t, paths.PeersTopic, 0o644, content)

	files := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE peers_migrate (id INTEGER PRIMARY KEY); INSERT INTO peers_migrate (id) VALUES (1);",
		)},
	}
	if err := runMigrateWithModules(context.Background(), configPath, migrateTestModulesFunc("fake-peers-migrate", files, nil)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	backups := migrateTestBackupNames(t, paths.Backups)
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one database snapshot", backups)
	}
	if backups[0] == "peers.topic" || filepath.Ext(backups[0]) != ".db" {
		t.Errorf("backup entry = %q, want only a state-<UTC>.db snapshot", backups[0])
	}
	if _, err := os.Stat(filepath.Join(paths.Backups, "peers.topic")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup directory contains peers.topic: %v", err)
	}
	dataDirTestCheckFile(t, paths.PeersTopic, 0o644, content)
}
