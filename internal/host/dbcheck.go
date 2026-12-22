package host

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	gosqlite "modernc.org/sqlite"
)

const (
	sqliteErrorCode      = 1
	sqliteIOErrorCode    = 10
	sqliteCorruptCode    = 11
	sqliteNotADBCode     = 26
	minSQLiteFileSize    = 100
	integrityCaptureFunc = "devflow_integrity_capture_row"
	integrityCaptureSQL  = "SELECT count(" + integrityCaptureFunc + "(?, integrity_check)) FROM pragma_integrity_check"
	accessWOK            = 2
	readChunkSize        = 64 * 1024
)

var (
	integrityCaptureMu   sync.Mutex
	integrityCaptureRows = make(map[int64][]string)
	integrityCaptureID   atomic.Int64
)

func init() {
	if err := gosqlite.RegisterScalarFunction(integrityCaptureFunc, 2, captureIntegrityRow); err != nil {
		panic(fmt.Sprintf("failed to register integrity check function %s: %v", integrityCaptureFunc, err))
	}
}

func captureIntegrityRow(_ *gosqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	if len(args) != 2 {
		return int64(1), nil
	}
	id, ok := args[0].(int64)
	if !ok {
		return int64(1), nil
	}
	result, _ := args[1].(string)
	integrityCaptureMu.Lock()
	if rows, exists := integrityCaptureRows[id]; exists {
		integrityCaptureRows[id] = append(rows, result)
	}
	integrityCaptureMu.Unlock()
	return int64(1), nil
}

func beginIntegrityCapture() int64 {
	id := integrityCaptureID.Add(1)
	integrityCaptureMu.Lock()
	integrityCaptureRows[id] = nil
	integrityCaptureMu.Unlock()
	return id
}

func takeIntegrityRows(id int64) []string {
	integrityCaptureMu.Lock()
	rows := integrityCaptureRows[id]
	delete(integrityCaptureRows, id)
	integrityCaptureMu.Unlock()
	return rows
}

type migrationID struct {
	Module string
	File   string
}

type corruptError struct {
	Path   string
	Reason string
}

func (e *corruptError) Error() string {
	return fmt.Sprintf("database file %s is corrupt and failed the integrity check: %s. The files were not changed. Move state.db, state.db-wal and state.db-shm elsewhere and restart to begin with an empty ledger.", e.Path, e.Reason)
}

type unknownMigrationError struct {
	Path    string
	Unknown []migrationID
}

func (e *unknownMigrationError) Error() string {
	listed := make([]string, len(e.Unknown))
	for i, id := range e.Unknown {
		listed[i] = fmt.Sprintf("module %q migration file %q", id.Module, id.File)
	}
	return fmt.Sprintf("database %s contains migration records this program does not know: %s. The database was not changed; it was written by a newer version, so start it with the newer version of the program.", e.Path, strings.Join(listed, "; "))
}

func declaredMigrations(modules []core.Module) ([]migrationID, error) {
	var declared []migrationID
	for _, module := range modules {
		var sets []db.Migrations
		for _, resource := range module.Resources {
			if set, ok := resource.(db.Migrations); ok {
				sets = append(sets, set)
			}
		}
		if len(sets) == 0 {
			continue
		}
		files, err := sqliteMigrationFiles(module.Name, sets)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			declared = append(declared, migrationID{Module: module.Name, File: file})
		}
	}
	return declared, nil
}

func sqliteMigrationFiles(module string, sets []db.Migrations) ([]string, error) {
	var files []string
	seen := make(map[string]struct{})
	for _, set := range sets {
		if set.FS == nil {
			continue
		}
		dir, err := fs.Sub(set.FS, "sqlite")
		if err != nil {
			return nil, fmt.Errorf("read the sqlite migration directory of module %q: %w", module, err)
		}
		entries, err := fs.ReadDir(dir, ".")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read the sqlite migration directory of module %q: %w", module, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			switch {
			case entry.IsDir():
				return nil, fmt.Errorf("module %q has a subdirectory %q in its sqlite migration directory", module, name)
			case !entry.Type().IsRegular():
				return nil, fmt.Errorf("module %q has a non-regular file %q in its sqlite migration directory", module, name)
			case path.Ext(name) != ".sql":
				return nil, fmt.Errorf("module %q has %q in its sqlite migration directory that is not a .sql file", module, name)
			}
			if _, duplicate := seen[name]; duplicate {
				return nil, fmt.Errorf("module %q declares migration file %q more than once", module, name)
			}
			seen[name] = struct{}{}
			files = append(files, name)
		}
	}
	slices.Sort(files)
	return files, nil
}

func checkDatabase(ctx context.Context, path string, known []migrationID) error {
	return confirmCorruption(ctx, path,
		func(ctx context.Context) error { return checkDatabaseOnce(ctx, path, known) },
		readDatabaseFile,
	)
}

func confirmCorruption(ctx context.Context, path string, check func(context.Context) error, read func(context.Context, string) error) error {
	first := check(ctx)
	var corrupt *corruptError
	if !errors.As(first, &corrupt) {
		return first
	}
	for _, filePath := range []string{path, path + "-wal"} {
		if err := read(ctx, filePath); err != nil {
			return err
		}
	}
	return check(ctx)
}

func readDatabaseFile(ctx context.Context, path string) error {
	//nolint:gosec // G304: the database path comes from the configured data directory.
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read database file %s: %w", path, err)
	}
	buf := make([]byte, readChunkSize)
	var offset int64
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = f.Close()
			return fmt.Errorf("read database file %s canceled: %w", path, ctxErr)
		}
		n, readErr := f.ReadAt(buf, offset)
		offset += int64(n)
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			_ = f.Close()
			return fmt.Errorf("read database file %s: %w", path, readErr)
		}
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("read database file %s: %w", path, closeErr)
	}
	return nil
}

func checkDatabaseOnce(ctx context.Context, path string, known []migrationID) (err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("check database %s: %w", path, ctxErr)
	}
	//nolint:gosec // G703: the database path comes from the configured data directory.
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read attributes of database file %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("database path %s is a directory", path)
	}
	if info.Size() == 0 {
		return checkEmptyDatabase(path)
	}
	if journalErr := checkHotJournal(path); journalErr != nil {
		return journalErr
	}
	if info.Size() < minSQLiteFileSize {
		return &corruptError{Path: path, Reason: fmt.Sprintf("database file is only %d bytes, smaller than a SQLite file header", info.Size())}
	}
	if accessErr := checkDatabaseAccess(path); accessErr != nil {
		return accessErr
	}

	handle, err := gorm.Open(sqlite.Dialector(readOnlyDatabaseDSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return dbCheckError(path, "failed to open database", err)
	}
	pool, err := handle.DB()
	if err != nil {
		return fmt.Errorf("get connection pool for database %s: %w", path, err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		_ = pool.Close()
		return dbCheckError(path, "failed to get a database connection", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close connection to database %s: %w", path, closeErr)
		}
		if closeErr := pool.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close database %s: %w", path, closeErr)
		}
	}()

	if integrityErr := checkIntegrity(ctx, conn, path); integrityErr != nil {
		return integrityErr
	}
	return checkMigrations(ctx, conn, path, known)
}

func checkHotJournal(path string) error {
	journalPath := path + "-journal"
	//nolint:gosec // G703: the journal path is derived from the configured database path.
	info, err := os.Stat(journalPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read attributes of database rollback journal %s: %w", journalPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("database rollback journal %s is a directory", journalPath)
	}
	if info.Size() == 0 {
		return nil
	}
	return fmt.Errorf("database %s has an unrolled-back journal %s beside it, left by an interrupted first startup. Move %s and %s elsewhere and restart to begin with an empty ledger", path, journalPath, path, journalPath)
}

func checkEmptyDatabase(path string) error {
	walPath := path + "-wal"
	//nolint:gosec // G703: the WAL path is derived from the configured database path.
	info, err := os.Stat(walPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read attributes of database WAL file %s: %w", walPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("database WAL file %s is a directory", walPath)
	}
	if info.Size() == 0 {
		return nil
	}
	return &corruptError{Path: path, Reason: "database file is empty but the WAL beside it still has content"}
}

func checkDatabaseAccess(path string) error {
	dir := filepath.Dir(path)
	if err := syscall.Access(dir, accessWOK); err != nil {
		return fmt.Errorf("data directory %s is not writable: %w", dir, &fs.PathError{Op: "access", Path: dir, Err: err})
	}
	files := []struct {
		suffix string
		name   string
	}{
		{suffix: "", name: "database file"},
		{suffix: "-wal", name: "database WAL file"},
		{suffix: "-shm", name: "database shared-memory file"},
	}
	for _, file := range files {
		filePath := path + file.suffix
		//nolint:gosec // G703: the sidecar path is derived from the configured database path.
		info, err := os.Stat(filePath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read attributes of %s %s: %w", file.name, filePath, err)
		}
		if info.IsDir() {
			return fmt.Errorf("%s %s is a directory", file.name, filePath)
		}
		//nolint:gosec // G304: the sidecar path is derived from the configured database path.
		f, err := os.Open(filePath)
		if err != nil {
			return fmt.Errorf("read %s %s: %w", file.name, filePath, err)
		}
		if closeErr := f.Close(); closeErr != nil {
			return fmt.Errorf("read %s %s: %w", file.name, filePath, closeErr)
		}
	}
	return nil
}

func readOnlyDatabaseDSN(path string) string {
	base := (&url.URL{Scheme: "file", Path: path}).String() + "?mode=ro"
	if _, err := os.Stat(path + "-wal"); errors.Is(err, fs.ErrNotExist) {
		if _, shmErr := os.Stat(path + "-shm"); errors.Is(shmErr, fs.ErrNotExist) {
			return base + "&immutable=1&_pragma=busy_timeout(5000)&_timezone=UTC"
		}
	}
	return base + "&_pragma=busy_timeout(5000)&_timezone=UTC"
}

func checkIntegrity(ctx context.Context, conn *sql.Conn, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrity check (database %s) canceled: %w", path, err)
	}
	id := beginIntegrityCapture()
	// Statements run with an uncancellable context; cancellation is checked at statement boundaries.
	_, execErr := conn.ExecContext(context.WithoutCancel(ctx), integrityCaptureSQL, id)
	rows := takeIntegrityRows(id)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("integrity check (database %s) canceled: %w", path, err)
	}
	if reason, corrupt := firstIntegrityFailure(rows); corrupt {
		return &corruptError{Path: path, Reason: reason}
	}
	if execErr != nil {
		return dbCheckError(path, "integrity check failed", execErr)
	}
	if len(rows) == 0 {
		return &corruptError{Path: path, Reason: "integrity check returned no result"}
	}
	return nil
}

func firstIntegrityFailure(results []string) (string, bool) {
	for _, result := range results {
		trimmed := strings.TrimSpace(result)
		if trimmed == "" || trimmed == "ok" {
			continue
		}
		return firstIntegrityReason(trimmed), true
	}
	return "", false
}

func firstIntegrityReason(result string) string {
	for _, line := range strings.Split(result, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "***") {
			continue
		}
		return line
	}
	if at := strings.IndexByte(result, '\n'); at >= 0 {
		return strings.TrimSpace(result[:at])
	}
	return result
}

// recordedMigrationFiles reads the migration files recorded for module from a
// read-only connection. Missing or empty databases and databases without a
// db_migrations table yield no files; other read failures are left for
// checkDatabase to report with its canonical classification.
func recordedMigrationFiles(ctx context.Context, path, module string) ([]string, error) {
	if err := migrationCanceled(ctx, path); err != nil {
		return nil, err
	}
	//nolint:gosec // G703: the database path comes from the configured data directory.
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return nil, nil
	}
	handle, err := gorm.Open(sqlite.Dialector(readOnlyDatabaseDSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, nil
	}
	pool, err := handle.DB()
	if err != nil {
		return nil, nil
	}
	defer func() {
		_ = pool.Close()
	}()
	conn, err := pool.Conn(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check database %s: %w", path, ctxErr)
		}
		return nil, nil
	}
	defer func() {
		_ = conn.Close()
	}()
	var tableCount int
	if scanErr := conn.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'db_migrations'",
	).Scan(&tableCount); scanErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check database %s: %w", path, ctxErr)
		}
		return nil, nil
	}
	if tableCount == 0 {
		return nil, nil
	}
	rows, err := conn.QueryContext(ctx, "SELECT file FROM db_migrations WHERE module = ?", module)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check database %s: %w", path, ctxErr)
		}
		return nil, nil
	}
	defer func() {
		_ = rows.Close()
	}()
	var files []string
	for rows.Next() {
		var file string
		if err := rows.Scan(&file); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("check database %s: %w", path, ctxErr)
			}
			return nil, nil
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check database %s: %w", path, ctxErr)
		}
		return nil, nil
	}
	return files, nil
}

func checkMigrations(ctx context.Context, conn *sql.Conn, path string, known []migrationID) error {
	if err := migrationCanceled(ctx, path); err != nil {
		return err
	}
	// Statements run with an uncancellable context; cancellation is checked at statement boundaries.
	var tableCount int
	err := conn.QueryRowContext(context.WithoutCancel(ctx),
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'db_migrations'",
	).Scan(&tableCount)
	if err != nil {
		if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
			return ctxErr
		}
		return dbCheckError(path, "failed to query migration table", err)
	}
	if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
		return ctxErr
	}
	if tableCount == 0 {
		return nil
	}

	rows, err := conn.QueryContext(context.WithoutCancel(ctx), "SELECT module, file FROM db_migrations")
	if err != nil {
		if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
			return ctxErr
		}
		return dbCheckError(path, "failed to read migration records", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var recorded []migrationID
	for rows.Next() {
		var id migrationID
		if err := rows.Scan(&id.Module, &id.File); err != nil {
			if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
				return ctxErr
			}
			return dbCheckError(path, "failed to read migration records", err)
		}
		recorded = append(recorded, id)
	}
	if err := rows.Err(); err != nil {
		if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
			return ctxErr
		}
		return dbCheckError(path, "failed to read migration records", err)
	}
	if ctxErr := migrationCanceled(ctx, path); ctxErr != nil {
		return ctxErr
	}

	knownSet := make(map[migrationID]struct{}, len(known))
	for _, id := range known {
		knownSet[id] = struct{}{}
	}
	var unknown []migrationID
	for _, id := range recorded {
		if _, ok := knownSet[id]; !ok {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Slice(unknown, func(i, j int) bool {
		if unknown[i].Module != unknown[j].Module {
			return unknown[i].Module < unknown[j].Module
		}
		return unknown[i].File < unknown[j].File
	})
	return &unknownMigrationError{Path: path, Unknown: unknown}
}

func migrationCanceled(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check database %s: %w", path, err)
	}
	return nil
}

func dbCheckError(path, what string, err error) error {
	if isSQLiteCorruption(err) {
		return &corruptError{Path: path, Reason: err.Error()}
	}
	sanitized := sanitizedError(err)
	if isSQLiteIOError(err) {
		return fmt.Errorf("read database file %s: %w", path, sanitized)
	}
	return fmt.Errorf("%s (database %s): %w", what, path, sanitized)
}

func sanitizedError(err error) error {
	cleaned := strings.ReplaceAll(err.Error(), ": out of memory", "")
	cleaned = strings.ReplaceAll(cleaned, "out of memory", "insufficient memory")
	if cleaned == err.Error() {
		return err
	}
	return errors.New(cleaned)
}

func isSQLiteIOError(err error) bool {
	var sqliteErr *gosqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return sqliteErr.Code()&0xff == sqliteIOErrorCode
}

func isSQLiteCorruption(err error) bool {
	var sqliteErr *gosqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return isSQLiteCorruptError(sqliteErr.Code(), sqliteErr.Error())
}

func isSQLiteCorruptError(code int, message string) bool {
	if isSQLiteCorruptCode(code) {
		return true
	}
	return code&0xff == sqliteErrorCode && strings.Contains(strings.ToLower(message), "unsupported file format")
}

func isSQLiteCorruptCode(code int) bool {
	switch code & 0xff {
	case sqliteCorruptCode, sqliteNotADBCode:
		return true
	default:
		return false
	}
}
