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
		Dir:         dir,
		Lock:        filepath.Join(dir, "devflow.lock"),
		Database:    filepath.Join(dir, "state.db"),
		Log:         filepath.Join(dir, "logs", "devflow.log"),
		Fingerprint: filepath.Join(dir, "schema.fingerprint"),
		Backups:     filepath.Join(dir, "backups"),
		PeersTopic:  filepath.Join(dir, "peers.topic"),
	}
	if got != want {
		t.Fatalf("pathsOf(%q) = %+v, want %+v", dir, got, want)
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
	if err := os.Mkdir(p.Backups, 0o755); err != nil {
		t.Fatalf("mkdir backups dir: %v", err)
	}
	if err := os.Chmod(p.Backups, 0o755); err != nil {
		t.Fatalf("chmod backups dir: %v", err)
	}
	oldBackup := filepath.Join(p.Backups, "state-20261217T040506Z.db")
	files := []struct {
		path    string
		content string
	}{
		{p.Lock, `{"pid":7,"started_at":"2026-12-17T04:05:06Z","address":""}`},
		{p.Database, "database bytes"},
		{p.Database + "-wal", "wal bytes"},
		{p.Database + "-shm", "shm bytes"},
		{p.Fingerprint, "sha256:abc\n"},
		{p.Log, "log bytes"},
		{filepath.Join(logsDir, "devflow.log.1"), "rotated log bytes"},
		{oldBackup, "backup bytes"},
	}
	for _, f := range files {
		dataDirTestWriteFile(t, f.path, 0o644, f.content)
	}

	check := func() {
		t.Helper()
		dataDirTestCheckDir(t, dir, 0o700)
		dataDirTestCheckDir(t, logsDir, 0o700)
		dataDirTestCheckDir(t, p.Backups, 0o700)
		for _, f := range files {
			dataDirTestCheckFile(t, f.path, 0o600, f.content)
		}
	}

	if err := prepareFiles(p); err != nil {
		t.Fatalf("prepareFiles: %v", err)
	}
	check()
	if err := prepareFiles(p); err != nil {
		t.Fatalf("second prepareFiles: %v", err)
	}
	check()
}

// TestDataDirPrepareFilesNormalizesBackupsPermissions checks that an existing
// backups directory is set to 0700 from loose or read-only modes and its files
// are set to 0600 without changing their contents.
func TestDataDirPrepareFilesNormalizesBackupsPermissions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		dirMode  os.FileMode
		fileMode os.FileMode
	}{
		{name: "world-writable 0577 with 0600 file", dirMode: 0o577, fileMode: 0o600},
		{name: "read-only 0555 with 0666 file", dirMode: 0o555, fileMode: 0o666},
		{name: "loose 0755 with 0644 file", dirMode: 0o755, fileMode: 0o644},
		{name: "private 0700 with 0400 file", dirMode: 0o700, fileMode: 0o400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			p := pathsOf(dir)
			if err := os.MkdirAll(p.Backups, 0o700); err != nil {
				t.Fatalf("mkdir backups dir: %v", err)
			}
			oldBackup := filepath.Join(p.Backups, "state-20261217T040506Z.db")
			dataDirTestWriteFile(t, oldBackup, tc.fileMode, "backup bytes")
			if err := os.Chmod(p.Backups, tc.dirMode); err != nil {
				t.Fatalf("chmod backups dir %04o: %v", tc.dirMode, err)
			}
			t.Cleanup(func() { _ = os.Chmod(p.Backups, 0o700) })

			if err := prepareFiles(p); err != nil {
				t.Fatalf("prepareFiles: %v", err)
			}
			dataDirTestCheckDir(t, p.Backups, 0o700)
			dataDirTestCheckFile(t, oldBackup, 0o600, "backup bytes")
		})
	}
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
		t.Fatalf("prepareFiles created a nonexistent lock file; stat got %v", err)
	}
	for _, path := range []string{p.Fingerprint, p.Backups} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("prepareFiles created %s before it was needed; stat got %v", path, err)
		}
	}

	if err := prepareFiles(p); err != nil {
		t.Fatalf("second prepareFiles: %v", err)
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
			t.Errorf("%s permissions = %04o, want 0600", path, got)
		}
	}
}

// TestDataDirUnwritableParent checks that creating the data directory under a non-writable parent fails with the directory path in the error.
func TestDataDirUnwritableParent(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("skipped when running as root: root is not limited by directory permissions")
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
		t.Fatalf("acquireLock succeeded when the parent directory is not writable")
	}
	var locked *lockedError
	if errors.As(err, &locked) {
		t.Fatalf("unwritable parent directory was reported as a held lock: %v", err)
	}
	if !strings.Contains(err.Error(), p.Dir) {
		t.Errorf("acquireLock error does not name path %s: %v", p.Dir, err)
	}

	if err := prepareFiles(p); err == nil {
		t.Fatalf("prepareFiles succeeded when the parent directory is not writable")
	} else if !strings.Contains(err.Error(), p.Dir) {
		t.Errorf("prepareFiles error does not name path %s: %v", p.Dir, err)
	}
}

// TestDataDirPrepareFilesDanglingSymlink checks that a dangling state.db symlink is refused with its path and reason instead of reporting success without a file.
func TestDataDirPrepareFilesDanglingSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := pathsOf(dir)
	target := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := os.Symlink(target, p.Database); err != nil {
		t.Fatalf("create dangling symbolic link: %v", err)
	}

	err := prepareFiles(p)
	if err == nil {
		t.Fatalf("prepareFiles succeeded when the database is a dangling symbolic link")
	}
	if !strings.Contains(err.Error(), p.Database) {
		t.Errorf("error %q does not contain path %q", err.Error(), p.Database)
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("error %q does not mention a symbolic link", err.Error())
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("prepareFiles created the link target; stat got %v", statErr)
	}
}

// TestDataDirPeersTopicUntouched checks that prepareFiles leaves peers.topic
// alone: it neither creates a missing file nor modifies existing content,
// modes or a directory at that path.
func TestDataDirPeersTopicUntouched(t *testing.T) {
	t.Parallel()

	t.Run("missing file is not created", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := pathsOf(dir)
		if err := prepareFiles(p); err != nil {
			t.Fatalf("prepareFiles: %v", err)
		}
		if _, err := os.Stat(p.PeersTopic); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("prepareFiles created peers.topic; stat got %v", err)
		}
	})

	for _, tc := range []struct {
		name    string
		mode    os.FileMode
		content string
	}{
		{name: "valid file", mode: 0o644, content: "devflow-0123456789abcdef\n"},
		{name: "corrupt file", mode: 0o666, content: "not-a-topic\n"},
		{name: "unwritable file", mode: 0o400, content: "devflow-0123456789abcdef\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			p := pathsOf(dir)
			dataDirTestWriteFile(t, p.PeersTopic, tc.mode, tc.content)
			if err := prepareFiles(p); err != nil {
				t.Fatalf("prepareFiles: %v", err)
			}
			dataDirTestCheckFile(t, p.PeersTopic, tc.mode, tc.content)
		})
	}

	t.Run("directory at peers.topic is not an error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := pathsOf(dir)
		if err := os.Mkdir(p.PeersTopic, 0o755); err != nil {
			t.Fatalf("mkdir peers.topic: %v", err)
		}
		if err := os.Chmod(p.PeersTopic, 0o755); err != nil {
			t.Fatalf("chmod peers.topic: %v", err)
		}
		if err := prepareFiles(p); err != nil {
			t.Fatalf("prepareFiles: %v", err)
		}
		dataDirTestCheckDir(t, p.PeersTopic, 0o755)
	})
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
		t.Fatalf("%s is not a directory", path)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permissions = %04o, want %04o", path, got, want)
	}
}

func dataDirTestCheckFile(t *testing.T, path string, wantMode os.FileMode, wantContent string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.IsDir() {
		t.Fatalf("%s is a directory, want a file", path)
	}
	if got := info.Mode().Perm(); got != wantMode {
		t.Errorf("%s permissions = %04o, want %04o", path, got, wantMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(data) != wantContent {
		t.Errorf("%s content = %q, want %q", path, string(data), wantContent)
	}
}
