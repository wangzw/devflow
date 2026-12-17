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

	gosqlite "github.com/glebarez/go-sqlite"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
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
		panic(fmt.Sprintf("注册完整性检查函数 %s 失败：%v", integrityCaptureFunc, err))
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
	return fmt.Sprintf("数据库文件 %s 已损坏，完整性检查没有通过：%s。文件没有改动。请把 state.db、state.db-wal、state.db-shm 一起移到别处，再重新启动，就会从空的账开始。", e.Path, e.Reason)
}

type unknownMigrationError struct {
	Path    string
	Unknown []migrationID
}

func (e *unknownMigrationError) Error() string {
	listed := make([]string, len(e.Unknown))
	for i, id := range e.Unknown {
		listed[i] = fmt.Sprintf("模块 %q 的迁移文件 %q", id.Module, id.File)
	}
	return fmt.Sprintf("数据库 %s 中有这个程序不认识的迁移记录：%s。没有改动数据库；数据由更新的版本写入，请用新版本的程序启动。", e.Path, strings.Join(listed, "；"))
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
			return nil, fmt.Errorf("读取模块 %q 的 sqlite 迁移目录：%w", module, err)
		}
		entries, err := fs.ReadDir(dir, ".")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("读取模块 %q 的 sqlite 迁移目录：%w", module, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			switch {
			case entry.IsDir():
				return nil, fmt.Errorf("模块 %q 的 sqlite 迁移目录里有子目录 %q", module, name)
			case !entry.Type().IsRegular():
				return nil, fmt.Errorf("模块 %q 的 sqlite 迁移目录里的 %q 不是普通文件", module, name)
			case path.Ext(name) != ".sql":
				return nil, fmt.Errorf("模块 %q 的 sqlite 迁移目录里的 %q 不是 .sql 文件", module, name)
			}
			if _, duplicate := seen[name]; duplicate {
				return nil, fmt.Errorf("模块 %q 重复声明了迁移文件 %q", module, name)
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
		return fmt.Errorf("读取数据库文件 %s 失败：%w", path, err)
	}
	buf := make([]byte, readChunkSize)
	var offset int64
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = f.Close()
			return fmt.Errorf("读取数据库文件 %s 被取消：%w", path, ctxErr)
		}
		n, readErr := f.ReadAt(buf, offset)
		offset += int64(n)
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			_ = f.Close()
			return fmt.Errorf("读取数据库文件 %s 失败：%w", path, readErr)
		}
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("读取数据库文件 %s 失败：%w", path, closeErr)
	}
	return nil
}

func checkDatabaseOnce(ctx context.Context, path string, known []migrationID) (err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("检查数据库 %s：%w", path, ctxErr)
	}
	//nolint:gosec // G703: the database path comes from the configured data directory.
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取数据库文件 %s 的属性：%w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("数据库路径 %s 是一个目录", path)
	}
	if info.Size() == 0 {
		return checkEmptyDatabase(path)
	}
	if journalErr := checkHotJournal(path); journalErr != nil {
		return journalErr
	}
	if info.Size() < minSQLiteFileSize {
		return &corruptError{Path: path, Reason: fmt.Sprintf("数据库文件只有 %d 字节，不足一个 SQLite 文件头", info.Size())}
	}
	if accessErr := checkDatabaseAccess(path); accessErr != nil {
		return accessErr
	}

	handle, err := gorm.Open(sqlite.Dialector(readOnlyDatabaseDSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return dbCheckError(path, "打开数据库失败", err)
	}
	pool, err := handle.DB()
	if err != nil {
		return fmt.Errorf("取得数据库 %s 的连接池：%w", path, err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		_ = pool.Close()
		return dbCheckError(path, "取得数据库连接失败", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("关闭数据库 %s 的连接：%w", path, closeErr)
		}
		if closeErr := pool.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("关闭数据库 %s：%w", path, closeErr)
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
		return fmt.Errorf("读取数据库回滚日志 %s 的属性：%w", journalPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("数据库回滚日志 %s 是一个目录", journalPath)
	}
	if info.Size() == 0 {
		return nil
	}
	return fmt.Errorf("数据库 %s 旁边有未回滚的回滚日志 %s：它是上次首次启动中断时留下的。请把 %s 和 %s 一起移走，再重新启动，就会从空的账开始。", path, journalPath, path, journalPath)
}

func checkEmptyDatabase(path string) error {
	walPath := path + "-wal"
	//nolint:gosec // G703: the WAL path is derived from the configured database path.
	info, err := os.Stat(walPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取数据库 WAL 文件 %s 的属性：%w", walPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("数据库 WAL 文件 %s 是一个目录", walPath)
	}
	if info.Size() == 0 {
		return nil
	}
	return &corruptError{Path: path, Reason: "数据库文件长度为 0，但旁边的 WAL 还有内容"}
}

func checkDatabaseAccess(path string) error {
	dir := filepath.Dir(path)
	if err := syscall.Access(dir, accessWOK); err != nil {
		return fmt.Errorf("数据目录 %s 不可写：%w", dir, &fs.PathError{Op: "access", Path: dir, Err: err})
	}
	files := []struct {
		suffix string
		name   string
	}{
		{suffix: "", name: "数据库文件"},
		{suffix: "-wal", name: "数据库 WAL 文件"},
		{suffix: "-shm", name: "数据库共享内存文件"},
	}
	for _, file := range files {
		filePath := path + file.suffix
		//nolint:gosec // G703: the sidecar path is derived from the configured database path.
		info, err := os.Stat(filePath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("读取%s %s 的属性：%w", file.name, filePath, err)
		}
		if info.IsDir() {
			return fmt.Errorf("%s %s 是一个目录", file.name, filePath)
		}
		//nolint:gosec // G304: the sidecar path is derived from the configured database path.
		f, err := os.Open(filePath)
		if err != nil {
			return fmt.Errorf("读取%s %s：%w", file.name, filePath, err)
		}
		if closeErr := f.Close(); closeErr != nil {
			return fmt.Errorf("读取%s %s：%w", file.name, filePath, closeErr)
		}
	}
	return nil
}

func readOnlyDatabaseDSN(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String() + "?mode=ro&_pragma=busy_timeout(5000)"
}

func checkIntegrity(ctx context.Context, conn *sql.Conn, path string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("完整性检查（数据库 %s）被取消：%w", path, err)
	}
	id := beginIntegrityCapture()
	_, execErr := conn.ExecContext(ctx, integrityCaptureSQL, id)
	rows := takeIntegrityRows(id)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("完整性检查（数据库 %s）被取消：%w", path, err)
	}
	if reason, corrupt := firstIntegrityFailure(rows); corrupt {
		return &corruptError{Path: path, Reason: reason}
	}
	if execErr != nil {
		return dbCheckError(path, "完整性检查失败", execErr)
	}
	if len(rows) == 0 {
		return &corruptError{Path: path, Reason: "完整性检查没有返回结果"}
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

func checkMigrations(ctx context.Context, conn *sql.Conn, path string, known []migrationID) error {
	var tableCount int
	err := conn.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'db_migrations'",
	).Scan(&tableCount)
	if err != nil {
		return dbCheckError(path, "查询迁移记录表失败", err)
	}
	if tableCount == 0 {
		return nil
	}

	rows, err := conn.QueryContext(ctx, "SELECT module, file FROM db_migrations")
	if err != nil {
		return dbCheckError(path, "读取迁移记录失败", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var recorded []migrationID
	for rows.Next() {
		var id migrationID
		if err := rows.Scan(&id.Module, &id.File); err != nil {
			return dbCheckError(path, "读取迁移记录失败", err)
		}
		recorded = append(recorded, id)
	}
	if err := rows.Err(); err != nil {
		return dbCheckError(path, "读取迁移记录失败", err)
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

func dbCheckError(path, what string, err error) error {
	if isSQLiteCorruption(err) {
		return &corruptError{Path: path, Reason: err.Error()}
	}
	sanitized := sanitizedError(err)
	if isSQLiteIOError(err) {
		return fmt.Errorf("读取数据库文件 %s 失败：%w", path, sanitized)
	}
	return fmt.Errorf("%s（数据库 %s）：%w", what, path, sanitized)
}

func sanitizedError(err error) error {
	cleaned := strings.ReplaceAll(err.Error(), ": out of memory", "")
	cleaned = strings.ReplaceAll(cleaned, "out of memory", "内存不足")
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
