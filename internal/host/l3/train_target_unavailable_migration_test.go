package l3

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/train"
)

func dormantTrainMigrationSQL(t *testing.T, file string) string {
	t.Helper()
	for _, resource := range train.MigrationModule().Resources {
		migrations, ok := resource.(speeddb.Migrations)
		if !ok || migrations.FS == nil {
			continue
		}
		data, err := fs.ReadFile(migrations.FS, "sqlite/"+file)
		if err != nil {
			t.Fatalf("read train migration %s from MigrationModule: %v", file, err)
		}
		return string(data)
	}
	t.Fatalf("train.MigrationModule declares no db.Migrations resource")
	return ""
}

func trainTargetUnavailableAssertEmpty(t *testing.T, dbPath string) {
	t.Helper()
	conn := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if got := trainIntegrationQueryInt(t, conn, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_target_unavailable'"); got != 1 {
		t.Errorf("train_target_unavailable table count = %d, want 1", got)
	}
	if got := trainIntegrationQueryInt(t, conn, "SELECT count(*) FROM train_target_unavailable"); got != 0 {
		t.Errorf("train_target_unavailable rows = %d, want empty", got)
	}
}

// TestDormantTrainPendingUnavailableMigration checks that a database recording
// train migrations 0001 and 0002 applies the pending real 0003 and 0004
// migrations while train.enabled is false, leaving train_target_unavailable
// empty, matching the train-enabled fingerprint, taking one safety backup, and
// starting without a train runtime or target unavailable reader.
func TestDormantTrainPendingUnavailableMigration(t *testing.T) {
	enabled := newProcessFixture(t, withProcessTrainEnabled(true), withProcessObserveEnabled(false))
	enabledResult := enabled.run(t, "migrate", "--config", enabled.configPath)
	wi445AssertMigrateSuccess(t, enabledResult, "reference train-enabled migrate")
	enabledFingerprint, err := os.ReadFile(filepath.Join(enabled.dataDir, "schema.fingerprint"))
	if err != nil {
		t.Fatalf("read enabled reference fingerprint: %v", err)
	}
	if !trainIntegrationFingerprintPattern.Match(enabledFingerprint) {
		t.Fatalf("enabled reference fingerprint = %q, want sha256:<64 hex> newline", enabledFingerprint)
	}
	enabledDBPath := filepath.Join(enabled.dataDir, "state.db")
	trainIntegrationAssertTrainTables(t, enabledDBPath)
	enabledDB := trainIntegrationOpenReadOnlyDB(t, enabledDBPath)
	if rows := trainIntegrationQueryInt(t, enabledDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 4 {
		t.Fatalf("enabled reference train migration rows = %d, want 4", rows)
	}

	f := newTrainFixture(t, withTrainRawConfig(trainIntegrationDisabledConfig))
	_, ghMarker := trainIntegrationInstallFailingGH(t)
	baselineResult := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, baselineResult, "disabled baseline migrate")
	dbPath := filepath.Join(f.dataDir, "state.db")
	fingerprintPath := filepath.Join(f.dataDir, "schema.fingerprint")
	if tables := trainIntegrationTrainTables(t, dbPath); len(tables) != 0 {
		t.Fatalf("baseline migrate created train tables %v, want none", tables)
	}
	trainIntegrationAssertNoBackups(t, f)

	writable := trainIntegrationOpenWritableDB(t, dbPath)
	for _, file := range []string{"0001_train_schema.sql", "0002_train_events_notifications.sql"} {
		if _, execErr := writable.Exec(dormantTrainMigrationSQL(t, file)); execErr != nil {
			t.Fatalf("apply train migration %s: %v", file, execErr)
		}
		if _, execErr := writable.Exec(
			`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
			train.ModuleName, file, "2026-01-01T00:00:00Z",
		); execErr != nil {
			t.Fatalf("record train migration %s: %v", file, execErr)
		}
	}
	if closeErr := writable.Close(); closeErr != nil {
		t.Fatalf("close seeded database: %v", closeErr)
	}
	seeded := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, seeded, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 2 {
		t.Fatalf("seeded train migration rows = %d, want 2", rows)
	}
	if got := trainIntegrationQueryInt(t, seeded, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_target_unavailable'"); got != 0 {
		t.Fatalf("seeded train_target_unavailable table count = %d, want absent before 0003", got)
	}

	result := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, result, "dormant pending unavailable migrate")
	trainIntegrationAssertTrainTables(t, dbPath)
	trainTargetUnavailableAssertEmpty(t, dbPath)
	db := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 4 {
		t.Errorf("dormant migrate train migration rows = %d, want 4", rows)
	}
	for _, file := range []string{"0001_train_schema.sql", "0002_train_events_notifications.sql", "0003_train_target_unavailable.sql", "0004_train_submit_windows.sql"} {
		if rows := trainIntegrationQueryInt(t, db, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", train.ModuleName, file); rows != 1 {
			t.Errorf("dormant migrate %s rows = %d, want 1", file, rows)
		}
	}
	fingerprint, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read dormant fingerprint: %v", err)
	}
	if string(fingerprint) != string(enabledFingerprint) {
		t.Errorf("dormant fingerprint = %q, want train-enabled %q", fingerprint, enabledFingerprint)
	}
	backups := wi445BackupNames(t, filepath.Join(f.dataDir, "backups"))
	if len(backups) != 1 {
		t.Fatalf("dormant pending migrate backups = %v, want one safety backup", backups)
	}
	backupPath := filepath.Join(f.dataDir, "backups", backups[0])
	backupDB := trainIntegrationOpenReadOnlyDB(t, backupPath)
	if rows := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 2 {
		t.Errorf("safety backup train migration rows = %d, want 2 from before 0003", rows)
	}
	if got := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_target_unavailable'"); got != 0 {
		t.Errorf("safety backup train_target_unavailable table count = %d, want absent before 0003", got)
	}
	if got := trainIntegrationQueryInt(t, backupDB, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'train_targets'"); got != 1 {
		t.Errorf("safety backup train_targets table count = %d, want the recorded 0002 schema", got)
	}
	if count := trainIntegrationGHMarkerCount(t, ghMarker); count != 0 {
		t.Errorf("dormant pending migrate invoked gh %d times, want none", count)
	}

	repeat := f.run(t, "migrate", "--config", f.configPath)
	wi445AssertMigrateSuccess(t, repeat, "repeat dormant unavailable migrate")
	if names := wi445BackupNames(t, filepath.Join(f.dataDir, "backups")); len(names) != 1 {
		t.Errorf("repeat dormant migrate backups = %v, want unchanged single backup", names)
	}
	afterRepeat, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint after repeat dormant migrate: %v", err)
	}
	if string(afterRepeat) != string(enabledFingerprint) {
		t.Errorf("repeat dormant fingerprint = %q, want unchanged %q", afterRepeat, enabledFingerprint)
	}
	trainIntegrationAssertTrainTables(t, dbPath)
	trainTargetUnavailableAssertEmpty(t, dbPath)
	afterDB := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, afterDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 4 {
		t.Errorf("repeat dormant train migration rows = %d, want 4", rows)
	}

	f.Start()
	f.waitStartupLock(t, f.Process().cmd.Process.Pid)
	trainIntegrationAssertDisabledRuntime(t, f, ghMarker)
	trainIntegrationAssertTrainTables(t, dbPath)
	trainTargetUnavailableAssertEmpty(t, dbPath)
	servedDB := trainIntegrationOpenReadOnlyDB(t, dbPath)
	if rows := trainIntegrationQueryInt(t, servedDB, "SELECT count(*) FROM db_migrations WHERE module = ?", train.ModuleName); rows != 4 {
		t.Errorf("served dormant train migration rows = %d, want retained 4", rows)
	}
	afterServe, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("read fingerprint after dormant serve: %v", err)
	}
	if string(afterServe) != string(enabledFingerprint) {
		t.Errorf("dormant serve fingerprint = %q, want unchanged %q", afterServe, enabledFingerprint)
	}
	if names := wi445BackupNames(t, filepath.Join(f.dataDir, "backups")); len(names) != 1 {
		t.Errorf("dormant serve backups = %v, want unchanged single backup", names)
	}
	trainIntegrationStopDisabled(t, f)
}
