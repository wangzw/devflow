package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
)

// TestDataDirPathsOf checks that pathsOf derives every data directory path from the directory.
func TestDataDirPathsOf(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "data")
	got := pathsOf(dir)
	want := dataPaths{
		Dir:      dir,
		Lock:     filepath.Join(dir, "devflow.lock"),
		Database: filepath.Join(dir, "state.db"),
		Log:      filepath.Join(dir, "logs", "devflow.log"),
	}
	if got != want {
		t.Fatalf("pathsOf(%q) = %+v，想要 %+v", dir, got, want)
	}
}

// TestDataDirPrepareFilesTightensPermissions checks that prepareFiles tightens directory and file modes without changing contents, including on repeated calls.
func TestDataDirPrepareFilesTightensPermissions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	logsDir := filepath.Dir(p.Log)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	if err := os.Mkdir(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs dir: %v", err)
	}
	if err := os.Chmod(logsDir, 0o755); err != nil {
		t.Fatalf("chmod logs dir: %v", err)
	}
	files := []struct {
		path    string
		content string
	}{
		{p.Lock, `{"pid":7,"started_at":"2026-12-17T04:05:06Z","address":""}`},
		{p.Database, "database bytes"},
		{p.Database + "-wal", "wal bytes"},
		{p.Database + "-shm", "shm bytes"},
		{p.Log, "log bytes"},
		{filepath.Join(logsDir, "devflow.log.1"), "rotated log bytes"},
	}
	for _, f := range files {
		dataDirTestWriteFile(t, f.path, 0o644, f.content)
	}

	check := func() {
		t.Helper()
		dataDirTestCheckDir(t, dir, 0o700)
		dataDirTestCheckDir(t, logsDir, 0o700)
		for _, f := range files {
			dataDirTestCheckFile(t, f.path, 0o600, f.content)
		}
	}

	if err := prepareFiles(p); err != nil {
		t.Fatalf("prepareFiles: %v", err)
	}
	check()
	if err := prepareFiles(p); err != nil {
		t.Fatalf("第二次 prepareFiles: %v", err)
	}
	check()
}

// TestDataDirPrepareFilesCreatesLogsAndDatabase checks that prepareFiles creates the logs directory and an empty database file with the required modes.
func TestDataDirPrepareFilesCreatesLogsAndDatabase(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	if err := prepareFiles(p); err != nil {
		t.Fatalf("prepareFiles: %v", err)
	}
	dataDirTestCheckDir(t, dir, 0o700)
	dataDirTestCheckDir(t, filepath.Dir(p.Log), 0o700)
	dataDirTestCheckFile(t, p.Database, 0o600, "")
	if _, err := os.Stat(p.Lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepareFiles 建立了不存在的锁文件，stat 得到 %v", err)
	}

	if err := prepareFiles(p); err != nil {
		t.Fatalf("第二次 prepareFiles: %v", err)
	}
	dataDirTestCheckDir(t, dir, 0o700)
	dataDirTestCheckDir(t, filepath.Dir(p.Log), 0o700)
	dataDirTestCheckFile(t, p.Database, 0o600, "")
}

// TestDataDirPrepareFilesSQLitePermissions checks that SQLite creates the WAL and shared-memory files with the database file's 0600 mode.
func TestDataDirPrepareFilesSQLitePermissions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	if err := prepareFiles(p); err != nil {
		t.Fatalf("prepareFiles: %v", err)
	}
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(p.Database)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := db.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := db.Exec("INSERT INTO notes (body) VALUES (?)", "hello").Error; err != nil {
		t.Fatalf("insert row: %v", err)
	}

	for _, path := range []string{p.Database, p.Database + "-wal", p.Database + "-shm"} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s 的权限 = %04o，想要 0600", path, got)
		}
	}
}

// TestDataDirUnwritableParent checks that creating the data directory under a non-writable parent fails with the directory path in the error.
func TestDataDirUnwritableParent(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时跳过：root 不受目录权限限制")
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0o700); err != nil {
			t.Errorf("restore parent mode: %v", err)
		}
	})

	p := pathsOf(filepath.Join(parent, "data"))
	_, err := acquireLock(p, time.Date(2026, 12, 17, 4, 5, 6, 0, time.UTC))
	if err == nil {
		t.Fatalf("上级目录不可写时 acquireLock 成功了")
	}
	var locked *lockedError
	if errors.As(err, &locked) {
		t.Fatalf("上级目录不可写被报成了锁被占用：%v", err)
	}
	if !strings.Contains(err.Error(), p.Dir) {
		t.Errorf("acquireLock 的错误没有写明路径 %s：%v", p.Dir, err)
	}

	if err := prepareFiles(p); err == nil {
		t.Fatalf("上级目录不可写时 prepareFiles 成功了")
	} else if !strings.Contains(err.Error(), p.Dir) {
		t.Errorf("prepareFiles 的错误没有写明路径 %s：%v", p.Dir, err)
	}
}

// TestDataDirPrepareFilesDanglingSymlink checks that a dangling state.db symlink is refused with its path and reason instead of reporting success without a file.
func TestDataDirPrepareFilesDanglingSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	target := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := os.Symlink(target, p.Database); err != nil {
		t.Fatalf("建立悬空符号链接：%v", err)
	}

	err := prepareFiles(p)
	if err == nil {
		t.Fatalf("prepareFiles 在数据库是悬空符号链接时成功了")
	}
	if !strings.Contains(err.Error(), p.Database) {
		t.Errorf("错误说明 %q 里没有路径 %q", err.Error(), p.Database)
	}
	if !strings.Contains(err.Error(), "符号链接") {
		t.Errorf("错误说明 %q 里没有说明符号链接", err.Error())
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("prepareFiles 建立了链接目标，stat 得到 %v", statErr)
	}
}

func dataDirTestWriteFile(t *testing.T, path string, mode os.FileMode, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func dataDirTestCheckDir(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s 不是目录", path)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s 的权限 = %04o，想要 %04o", path, got, want)
	}
}

func dataDirTestCheckFile(t *testing.T, path string, wantMode os.FileMode, wantContent string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.IsDir() {
		t.Fatalf("%s 是目录，想要文件", path)
	}
	if got := info.Mode().Perm(); got != wantMode {
		t.Errorf("%s 的权限 = %04o，想要 %04o", path, got, wantMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(data) != wantContent {
		t.Errorf("%s 的内容 = %q，想要 %q", path, string(data), wantContent)
	}
}
