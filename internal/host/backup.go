package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type backupFailure struct {
	detail string
	cause  error
}

func (e *backupFailure) Error() string      { return "backup-failed: " + e.detail }
func (e *backupFailure) Unwrap() error      { return e.cause }
func (e *backupFailure) identifier() string { return "backup-failed" }

func newBackupFailure(cause error, format string, args ...any) error {
	detail := fmt.Sprintf(format, args...)
	if cause != nil {
		detail = fmt.Sprintf("%s: %v", detail, cause)
	}
	return &backupFailure{detail: detail, cause: cause}
}

type migrationFailure struct {
	detail string
	cause  error
}

func (e *migrationFailure) Error() string      { return "migration-failed: " + e.detail }
func (e *migrationFailure) Unwrap() error      { return e.cause }
func (e *migrationFailure) identifier() string { return "migration-failed" }

// maybeBackupDatabase takes a migration safety snapshot of state.db when the
// database exists and its content is non-empty and the stored schema
// fingerprint is missing or differs from currentFingerprint. The snapshot is
// not a general ledger backup. A missing database, or one of zero bytes, is
// skipped without creating the backup directory.
func maybeBackupDatabase(dbPath, fingerprintPath, backupDir string, keep int, now time.Time, currentFingerprint string) (backupPath string, err error) {
	info, err := os.Stat(dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", newBackupFailure(err, "inspecting database %q", dbPath)
	}
	if info.IsDir() {
		return "", newBackupFailure(nil, "database %q is a directory", dbPath)
	}
	if info.Size() == 0 {
		return "", nil
	}
	stored, exists, err := readFingerprint(fingerprintPath)
	if err != nil {
		return "", newBackupFailure(err, "reading schema fingerprint %q", fingerprintPath)
	}
	if exists && stored != "" && stored == currentFingerprint {
		return "", nil
	}
	if prepErr := prepareBackupDirectory(backupDir); prepErr != nil {
		return "", newBackupFailure(prepErr, "creating backup directory %q", backupDir)
	}
	temp, err := os.CreateTemp(backupDir, ".state-*.db.tmp")
	if err != nil {
		return "", newBackupFailure(err, "creating temporary backup file in %q", backupDir)
	}
	tempPath := temp.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()
	if chmodErr := temp.Chmod(0o600); chmodErr != nil {
		_ = temp.Close()
		return "", newBackupFailure(chmodErr, "setting permissions on temporary backup %q", tempPath)
	}
	if closeErr := temp.Close(); closeErr != nil {
		return "", newBackupFailure(closeErr, "closing temporary backup %q", tempPath)
	}
	if vacuumErr := backupVacuum(context.Background(), dbPath, tempPath); vacuumErr != nil {
		return "", newBackupFailure(vacuumErr, "backing up database %q", dbPath)
	}
	if chmodErr := os.Chmod(tempPath, 0o600); chmodErr != nil {
		return "", newBackupFailure(chmodErr, "setting permissions on backup %q", tempPath)
	}
	if syncErr := backupSyncFile(tempPath); syncErr != nil {
		return "", newBackupFailure(syncErr, "flushing backup %q", tempPath)
	}
	finalPath := backupPathForTime(backupDir, now)
	if _, statErr := os.Lstat(finalPath); statErr == nil {
		return "", newBackupFailure(nil, "backup %q already exists", finalPath)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", newBackupFailure(statErr, "checking backup %q", finalPath)
	}
	if renameErr := os.Rename(tempPath, finalPath); renameErr != nil {
		return "", newBackupFailure(renameErr, "renaming backup %q to %q", tempPath, finalPath)
	}
	removeTemp = false
	if syncErr := backupSyncDir(backupDir); syncErr != nil {
		return "", newBackupFailure(syncErr, "flushing backup directory %q", backupDir)
	}
	if pruneErr := backupPrune(backupDir, keep, filepath.Base(finalPath)); pruneErr != nil {
		return "", newBackupFailure(pruneErr, "pruning backups in %q", backupDir)
	}
	return finalPath, nil
}

func backupPathForTime(backupDir string, now time.Time) string {
	stamp := now.UTC().Format("20060102T150405") + "Z"
	return filepath.Join(backupDir, "state-"+stamp+".db")
}

// startupBackupTime returns the first UTC second starting at now whose backup
// target is free. A valid existing snapshot at the same second is never
// overwritten or replaced; the new snapshot uses the next second so repeated
// startup attempts within one second still get a fresh snapshot. Any other
// existing target is left to maybeBackupDatabase to refuse.
func startupBackupTime(backupDir string, now time.Time) time.Time {
	candidate := now.UTC().Truncate(time.Second)
	for {
		target := backupPathForTime(backupDir, candidate)
		if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
			return candidate
		} else if err != nil || !isSQLiteFile(target) {
			return candidate
		}
		candidate = candidate.Add(time.Second)
	}
}

func isSQLiteFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	//nolint:gosec // G304: the target is derived from the configured backup directory.
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	var header [16]byte
	if _, readErr := io.ReadFull(file, header[:]); readErr != nil {
		return false
	}
	return string(header[:]) == "SQLite format 3\x00"
}

func prepareBackupDirectory(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		if mkdirErr := os.MkdirAll(path, 0o700); mkdirErr != nil {
			return mkdirErr
		}
		//nolint:gosec // G302: backups contain a full copy of the ledger and must stay 0700.
		return os.Chmod(path, 0o700)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("backup directory %s is not a directory", path)
	}
	if info.Mode().Perm() == 0o700 {
		return nil
	}
	//nolint:gosec // G302: backups contain a full copy of the ledger and must stay 0700.
	return os.Chmod(path, 0o700)
}

var backupVacuum = backupVacuumInto

func backupVacuumInto(ctx context.Context, dbPath, targetPath string) error {
	if !filepath.IsAbs(dbPath) {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		dbPath = wd + string(filepath.Separator) + dbPath
	}
	locator := url.URL{Scheme: "file", Path: dbPath}
	dsn := locator.String() + "?_pragma=busy_timeout(5000)&_timezone=UTC"
	handle, err := gorm.Open(sqlite.Dialector(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return err
	}
	pool, err := handle.DB()
	if err != nil {
		return err
	}
	pool.SetMaxOpenConns(1)
	//nolint:gosec // G202: SQLite VACUUM INTO takes the target path as a quoted SQL literal, not a bound parameter.
	statement := "VACUUM INTO '" + strings.ReplaceAll(targetPath, "'", "''") + "'"
	_, execErr := pool.ExecContext(ctx, statement)
	closeErr := pool.Close()
	if execErr != nil && closeErr != nil {
		return errors.Join(execErr, closeErr)
	}
	if execErr != nil {
		return execErr
	}
	return closeErr
}

func backupSyncFile(path string) error {
	//nolint:gosec // G304: the backup path is created under the configured data directory.
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

var backupSyncDir = syncBackupDirectory

func syncBackupDirectory(path string) error {
	//nolint:gosec // G304: the backup directory is derived from the configured data directory.
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func backupPrune(backupDir string, keep int, protected string) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "state-") && strings.HasSuffix(name, ".db") {
			names = append(names, name)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if keep < 1 {
		keep = 1
	}
	others := make([]string, 0, len(names))
	for _, name := range names {
		if name != protected {
			others = append(others, name)
		}
	}
	allowed := keep - 1
	if allowed < 0 {
		allowed = 0
	}
	for _, name := range others[min(allowed, len(others)):] {
		if removeErr := os.Remove(filepath.Join(backupDir, name)); removeErr != nil {
			return fmt.Errorf("removing old backup %q: %w", name, removeErr)
		}
	}
	return nil
}

func backupAvailability(backupPath string) string {
	if backupPath == "" {
		return "no backup available"
	}
	return "backup available at " + backupPath
}

func wrapMigrationError(err error, backupPath string) error {
	if err == nil {
		return nil
	}
	if !errors.Is(err, db.ErrMigrationFailed) {
		return err
	}
	return &migrationFailure{
		detail: fmt.Sprintf("migration failed: %s; %s", err.Error(), backupAvailability(backupPath)),
		cause:  err,
	}
}
