package host

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/clock"
)

type fingerprintTestModule struct {
	name string
	fs   fs.FS
}

type fingerprintTestShuffledFS struct {
	base fs.FS
}

func (s fingerprintTestShuffledFS) Open(name string) (fs.File, error) {
	return s.base.Open(name)
}

func (s fingerprintTestShuffledFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(s.base, name)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return entries, nil
}

type fingerprintTestErrorFS struct{}

func (fingerprintTestErrorFS) Open(string) (fs.File, error) {
	return nil, fs.ErrPermission
}

type fingerprintTestExpectedEntry struct {
	module  string
	dialect string
	name    string
	content string
}

func fingerprintTestRegistry(t *testing.T, modules []fingerprintTestModule) *core.Registry {
	t.Helper()
	reg := core.New()
	for _, module := range modules {
		reg.Register(core.Module{
			Name:      module.name,
			Resources: []any{db.Migrations{FS: module.fs}},
		})
	}
	return reg
}

func fingerprintTestModuleList(modules []fingerprintTestModule) []core.Module {
	out := make([]core.Module, 0, len(modules))
	for _, module := range modules {
		out = append(out, core.Module{
			Name:      module.name,
			Resources: []any{db.Migrations{FS: module.fs}},
		})
	}
	return out
}

func fingerprintTestDigest(entries []fingerprintTestExpectedEntry) string {
	digest := sha256.New()
	for _, entry := range entries {
		digest.Write([]byte(entry.module))
		digest.Write([]byte{0})
		digest.Write([]byte(entry.dialect))
		digest.Write([]byte{0})
		digest.Write([]byte(entry.name))
		digest.Write([]byte{0})
		digest.Write([]byte(strconv.Itoa(len(entry.content))))
		digest.Write([]byte{0})
		digest.Write([]byte(entry.content))
		digest.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(digest.Sum(nil))
}

func fingerprintTestSingle(t *testing.T, module, dialect, filename, content string) string {
	t.Helper()
	fsys := fstest.MapFS{
		path.Join(dialect, filename): &fstest.MapFile{Data: []byte(content)},
	}
	reg := fingerprintTestRegistry(t, []fingerprintTestModule{{name: module, fs: fsys}})
	fingerprint, err := computeFingerprint(reg)
	if err != nil {
		t.Fatalf("computeFingerprint() error = %v", err)
	}
	return fingerprint
}

// TestFingerprintOrderIndependentAndExact checks module, dialect and file
// ordering and the exact hash input format for both entry points.
func TestFingerprintOrderIndependentAndExact(t *testing.T) {
	alphaFS := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE alpha (id INTEGER);\n")},
	}
	trainFS := fstest.MapFS{
		"postgres/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE train_pg (id BIGINT);\n")},
		"sqlite/0001_init.sql":   &fstest.MapFile{Data: []byte("CREATE TABLE train (id INTEGER);\n")},
		"sqlite/0002_more.sql":   &fstest.MapFile{Data: []byte("ALTER TABLE train ADD COLUMN name TEXT;\n")},
	}

	expected := fingerprintTestDigest([]fingerprintTestExpectedEntry{
		{module: "alpha", dialect: "sqlite", name: "0001_init.sql", content: "CREATE TABLE alpha (id INTEGER);\n"},
		{module: "train", dialect: "postgres", name: "0001_init.sql", content: "CREATE TABLE train_pg (id BIGINT);\n"},
		{module: "train", dialect: "sqlite", name: "0001_init.sql", content: "CREATE TABLE train (id INTEGER);\n"},
		{module: "train", dialect: "sqlite", name: "0002_more.sql", content: "ALTER TABLE train ADD COLUMN name TEXT;\n"},
	})

	first := fingerprintTestRegistry(t, []fingerprintTestModule{
		{name: "train", fs: fingerprintTestShuffledFS{base: trainFS}},
		{name: "alpha", fs: fingerprintTestShuffledFS{base: alphaFS}},
	})
	second := fingerprintTestRegistry(t, []fingerprintTestModule{
		{name: "alpha", fs: alphaFS},
		{name: "train", fs: trainFS},
	})

	firstFingerprint, err := computeFingerprint(first)
	if err != nil {
		t.Fatalf("computeFingerprint(first) error = %v", err)
	}
	secondFingerprint, err := computeFingerprint(second)
	if err != nil {
		t.Fatalf("computeFingerprint(second) error = %v", err)
	}
	if firstFingerprint != secondFingerprint {
		t.Errorf("fingerprints differ across traversal orders: %q != %q", firstFingerprint, secondFingerprint)
	}
	if firstFingerprint != expected {
		t.Errorf("fingerprint = %q, want %q", firstFingerprint, expected)
	}
	if !strings.HasPrefix(firstFingerprint, "sha256:") {
		t.Errorf("fingerprint %q lacks sha256: prefix", firstFingerprint)
	}
	if decoded, decodeErr := hex.DecodeString(strings.TrimPrefix(firstFingerprint, "sha256:")); decodeErr != nil || len(decoded) != sha256.Size {
		t.Errorf("fingerprint hash = %q, want 64 hex characters: %v", firstFingerprint, decodeErr)
	}

	modulesFingerprint, err := computeFingerprintModules(fingerprintTestModuleList([]fingerprintTestModule{
		{name: "train", fs: fingerprintTestShuffledFS{base: trainFS}},
		{name: "alpha", fs: fingerprintTestShuffledFS{base: alphaFS}},
	}))
	if err != nil {
		t.Fatalf("computeFingerprintModules() error = %v", err)
	}
	if modulesFingerprint != expected {
		t.Errorf("computeFingerprintModules() = %q, want %q", modulesFingerprint, expected)
	}
}

// TestFingerprintChanges checks that filename, content, module name and
// dialect all affect the fingerprint.
func TestFingerprintChanges(t *testing.T) {
	base := fingerprintTestSingle(t, "train", "sqlite", "0001_init.sql", "CREATE TABLE t (id INTEGER);\n")
	cases := []struct {
		name     string
		module   string
		dialect  string
		filename string
		content  string
	}{
		{name: "filename", module: "train", dialect: "sqlite", filename: "0002_init.sql", content: "CREATE TABLE t (id INTEGER);\n"},
		{name: "content", module: "train", dialect: "sqlite", filename: "0001_init.sql", content: "CREATE TABLE t (id INTEGER, name TEXT);\n"},
		{name: "module", module: "other", dialect: "sqlite", filename: "0001_init.sql", content: "CREATE TABLE t (id INTEGER);\n"},
		{name: "dialect", module: "train", dialect: "postgres", filename: "0001_init.sql", content: "CREATE TABLE t (id INTEGER);\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fingerprintTestSingle(t, tc.module, tc.dialect, tc.filename, tc.content)
			if got == base {
				t.Errorf("fingerprint for changed %s = %q, want a different value from %q", tc.name, got, base)
			}
		})
	}
}

// TestFingerprintEmptyAndNilResources checks the empty migration set and
// skipped nil filesystems.
func TestFingerprintEmptyAndNilResources(t *testing.T) {
	empty, err := computeFingerprint(core.New())
	if err != nil {
		t.Fatalf("computeFingerprint(empty) error = %v", err)
	}
	wantEmpty := "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if empty != wantEmpty {
		t.Errorf("empty fingerprint = %q, want %q", empty, wantEmpty)
	}
	emptyModules, err := computeFingerprintModules(nil)
	if err != nil {
		t.Fatalf("computeFingerprintModules(nil) error = %v", err)
	}
	if emptyModules != wantEmpty {
		t.Errorf("empty module list fingerprint = %q, want %q", emptyModules, wantEmpty)
	}

	reg := core.New()
	reg.Register(core.Module{
		Name:      "train",
		Resources: []any{db.Migrations{FS: nil}},
	})
	withNil, err := computeFingerprint(reg)
	if err != nil {
		t.Fatalf("computeFingerprint(nil FS) error = %v", err)
	}
	if withNil != wantEmpty {
		t.Errorf("nil FS fingerprint = %q, want %q", withNil, wantEmpty)
	}
	modulesNil, err := computeFingerprintModules([]core.Module{{
		Name:      "train",
		Resources: []any{db.Migrations{FS: nil}},
	}})
	if err != nil {
		t.Fatalf("computeFingerprintModules(nil FS) error = %v", err)
	}
	if modulesNil != wantEmpty {
		t.Errorf("nil FS module list fingerprint = %q, want %q", modulesNil, wantEmpty)
	}
}

// TestFingerprintDefaultModulesIncludesChangelogDB checks that changelog.db's
// migration changes the DefaultModules fingerprint, enters the digest with its
// module name, dialect, filename and content, and participates in the registry
// form alongside other modules.
func TestFingerprintDefaultModulesIncludesChangelogDB(t *testing.T) {
	modules := DefaultModules(Config{}, clock.Real())
	withChangelog, err := computeFingerprintModules(modules)
	if err != nil {
		t.Fatalf("computeFingerprintModules(DefaultModules) error = %v", err)
	}
	without := slices.DeleteFunc(slices.Clone(modules), func(module core.Module) bool {
		return module.Name == changelogdb.ModuleName
	})
	withoutChangelog, err := computeFingerprintModules(without)
	if err != nil {
		t.Fatalf("computeFingerprintModules(without changelog.db) error = %v", err)
	}
	if withChangelog == withoutChangelog {
		t.Errorf("fingerprint with changelog.db = %q, want a different value from %q", withChangelog, withoutChangelog)
	}

	descriptor := changelogdb.Module()
	var migrations db.Migrations
	found := false
	for _, resource := range descriptor.Resources {
		if set, ok := resource.(db.Migrations); ok {
			migrations = set
			found = true
		}
	}
	if !found || migrations.FS == nil {
		t.Fatal("changelog.db declares no migrations resource")
	}
	var changelogEntries []fingerprintTestExpectedEntry
	for _, dialect := range []string{"postgres", "sqlite"} {
		content, readErr := fs.ReadFile(migrations.FS, path.Join(dialect, "0001_changelog.sql"))
		if readErr != nil {
			t.Fatalf("read changelog.db %s migration: %v", dialect, readErr)
		}
		changelogEntries = append(changelogEntries, fingerprintTestExpectedEntry{
			module:  changelogdb.ModuleName,
			dialect: dialect,
			name:    "0001_changelog.sql",
			content: string(content),
		})
	}

	alphaFS := fstest.MapFS{
		"sqlite/0001_init.sql": &fstest.MapFile{Data: []byte("CREATE TABLE fingerprint_alpha (id INTEGER);\n")},
	}
	reg := core.New()
	reg.Register(descriptor)
	reg.Register(core.Module{
		Name:      "alpha",
		Resources: []any{db.Migrations{FS: alphaFS}},
	})
	registryFingerprint, err := computeFingerprint(reg)
	if err != nil {
		t.Fatalf("computeFingerprint error = %v", err)
	}
	wantEntries := append([]fingerprintTestExpectedEntry{{
		module:  "alpha",
		dialect: "sqlite",
		name:    "0001_init.sql",
		content: "CREATE TABLE fingerprint_alpha (id INTEGER);\n",
	}}, changelogEntries...)
	want := fingerprintTestDigest(wantEntries)
	if registryFingerprint != want {
		t.Errorf("computeFingerprint registry = %q, want %q", registryFingerprint, want)
	}
}

// TestFingerprintReadWrite checks fingerprint file creation, newline handling,
// 0600 permissions and missing or empty reads.
func TestFingerprintReadWrite(t *testing.T) {
	dir := t.TempDir()
	fingerprintPath := filepath.Join(dir, "schema.fingerprint")

	got, exists, err := readFingerprint(fingerprintPath)
	if err != nil || exists || got != "" {
		t.Fatalf("readFingerprint(missing) = (%q, %v, %v), want (\"\", false, nil)", got, exists, err)
	}

	if writeErr := writeFingerprint(fingerprintPath, "sha256:abc"); writeErr != nil {
		t.Fatalf("writeFingerprint() error = %v", writeErr)
	}
	raw, err := os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("reading written fingerprint: %v", err)
	}
	if string(raw) != "sha256:abc\n" {
		t.Errorf("fingerprint file content = %q, want %q", string(raw), "sha256:abc\n")
	}
	info, err := os.Stat(fingerprintPath)
	if err != nil {
		t.Fatalf("stat fingerprint: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("fingerprint permissions = %04o, want 0600", info.Mode().Perm())
	}
	got, exists, err = readFingerprint(fingerprintPath)
	if err != nil || !exists || got != "sha256:abc" {
		t.Errorf("readFingerprint() = (%q, %v, %v), want (%q, true, nil)", got, exists, err, "sha256:abc")
	}

	if chmodErr := os.Chmod(fingerprintPath, 0o644); chmodErr != nil {
		t.Fatalf("chmod fingerprint: %v", chmodErr)
	}
	if writeErr := writeFingerprint(fingerprintPath, "sha256:def\n"); writeErr != nil {
		t.Fatalf("writeFingerprint(newline) error = %v", writeErr)
	}
	raw, err = os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("reading rewritten fingerprint: %v", err)
	}
	if string(raw) != "sha256:def\n" {
		t.Errorf("fingerprint file content after newline input = %q, want %q", string(raw), "sha256:def\n")
	}
	info, err = os.Stat(fingerprintPath)
	if err != nil {
		t.Fatalf("stat rewritten fingerprint: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("rewritten fingerprint permissions = %04o, want 0600", info.Mode().Perm())
	}

	if writeErr := writeFingerprint(fingerprintPath, "sha256:ghi\r\n\r\n"); writeErr != nil {
		t.Fatalf("writeFingerprint(CRLF) error = %v", writeErr)
	}
	raw, err = os.ReadFile(fingerprintPath)
	if err != nil {
		t.Fatalf("reading CRLF fingerprint: %v", err)
	}
	if string(raw) != "sha256:ghi\n" {
		t.Errorf("fingerprint file content after CRLF input = %q, want %q", raw, "sha256:ghi\n")
	}

	emptyPath := filepath.Join(dir, "empty.fingerprint")
	if writeErr := os.WriteFile(emptyPath, nil, 0o600); writeErr != nil {
		t.Fatalf("creating empty fingerprint: %v", writeErr)
	}
	got, exists, err = readFingerprint(emptyPath)
	if err != nil || !exists || got != "" {
		t.Errorf("readFingerprint(empty) = (%q, %v, %v), want (\"\", true, nil)", got, exists, err)
	}

	blankPath := filepath.Join(dir, "blank.fingerprint")
	if writeErr := os.WriteFile(blankPath, []byte("\n"), 0o600); writeErr != nil {
		t.Fatalf("creating blank fingerprint: %v", writeErr)
	}
	got, exists, err = readFingerprint(blankPath)
	if err != nil || !exists || got != "" {
		t.Errorf("readFingerprint(blank) = (%q, %v, %v), want (\"\", true, nil)", got, exists, err)
	}

	if writeErr := writeFingerprint(filepath.Join(dir, "missing-dir", "schema.fingerprint"), "sha256:abc"); writeErr == nil {
		t.Error("writeFingerprint() into missing directory succeeded, want error")
	}
	targetDir := filepath.Join(dir, "target-dir")
	if mkdirErr := os.Mkdir(targetDir, 0o700); mkdirErr != nil {
		t.Fatalf("create target directory: %v", mkdirErr)
	}
	if writeErr := writeFingerprint(targetDir, "sha256:abc"); writeErr == nil {
		t.Error("writeFingerprint() over directory succeeded, want error")
	}
	info, err = os.Stat(targetDir)
	if err != nil {
		t.Fatalf("stat target directory: %v", err)
	}
	if !info.IsDir() {
		t.Error("target directory was replaced by a file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading directory after failed write: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "target-dir.tmp-") {
			t.Errorf("failed write left temp file %q", entry.Name())
		}
	}
}

// TestFingerprintAtomicWrite checks that replacement is atomic: an open reader
// keeps the previous complete fingerprint, injected rename failure preserves
// the previous file and removes the temporary file, and replacement leaves only
// the target with 0600 permissions and normalized newlines.
func TestFingerprintAtomicWrite(t *testing.T) {
	t.Run("open reader keeps previous complete fingerprint", func(t *testing.T) {
		dir := t.TempDir()
		fingerprintPath := filepath.Join(dir, "schema.fingerprint")
		if err := writeFingerprint(fingerprintPath, "sha256:old"); err != nil {
			t.Fatalf("writeFingerprint(old) error = %v", err)
		}
		previous, err := os.Open(fingerprintPath)
		if err != nil {
			t.Fatalf("open previous fingerprint: %v", err)
		}
		defer func() { _ = previous.Close() }()
		if writeErr := writeFingerprint(fingerprintPath, "sha256:new\r\n\r\n"); writeErr != nil {
			t.Fatalf("writeFingerprint(new) error = %v", writeErr)
		}
		previousRaw, err := io.ReadAll(previous)
		if err != nil {
			t.Fatalf("read previous fingerprint: %v", err)
		}
		if string(previousRaw) != "sha256:old\n" {
			t.Errorf("open reader saw %q, want previous complete fingerprint %q", previousRaw, "sha256:old\n")
		}
		currentRaw, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read current fingerprint: %v", err)
		}
		if string(currentRaw) != "sha256:new\n" {
			t.Errorf("fingerprint after replacement = %q, want %q", currentRaw, "sha256:new\n")
		}
		info, err := os.Stat(fingerprintPath)
		if err != nil {
			t.Fatalf("stat replaced fingerprint: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("replaced fingerprint permissions = %04o, want 0600", info.Mode().Perm())
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("reading directory: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "schema.fingerprint" {
			t.Errorf("directory entries after replacement = %v, want only schema.fingerprint", entries)
		}
	})

	t.Run("rename failure preserves previous fingerprint and removes temp", func(t *testing.T) {
		dir := t.TempDir()
		fingerprintPath := filepath.Join(dir, "schema.fingerprint")
		if err := writeFingerprint(fingerprintPath, "sha256:old"); err != nil {
			t.Fatalf("writeFingerprint(old) error = %v", err)
		}
		originalRename := renameFingerprint
		defer func() { renameFingerprint = originalRename }()
		var tempPath string
		var tempContent []byte
		renameFingerprint = func(from, to string) error {
			tempPath = from
			var readErr error
			tempContent, readErr = os.ReadFile(from)
			if readErr == nil {
				return os.ErrInvalid
			}
			return readErr
		}
		if err := writeFingerprint(fingerprintPath, "sha256:new"); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("writeFingerprint() error = %v, want injected rename error", err)
		}
		if tempPath == "" {
			t.Fatal("rename was not called")
		}
		if got, want := filepath.Dir(tempPath), dir; got != want {
			t.Errorf("temp file directory = %q, want %q", got, want)
		}
		if string(tempContent) != "sha256:new\n" {
			t.Errorf("temp file content = %q, want %q", tempContent, "sha256:new\n")
		}
		if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temp file %s still exists after failed rename: %v", tempPath, err)
		}
		currentRaw, err := os.ReadFile(fingerprintPath)
		if err != nil {
			t.Fatalf("read fingerprint after failed rename: %v", err)
		}
		if string(currentRaw) != "sha256:old\n" {
			t.Errorf("fingerprint after failed rename = %q, want previous %q", currentRaw, "sha256:old\n")
		}
		info, err := os.Stat(fingerprintPath)
		if err != nil {
			t.Fatalf("stat fingerprint after failed rename: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("fingerprint permissions after failed rename = %04o, want 0600", info.Mode().Perm())
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("reading directory: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "schema.fingerprint" {
			t.Errorf("directory entries after failed rename = %v, want only schema.fingerprint", entries)
		}
	})
}

// TestFingerprintReadErrors checks that filesystem read failures surface as
// errors.
func TestFingerprintReadErrors(t *testing.T) {
	reg := fingerprintTestRegistry(t, []fingerprintTestModule{
		{name: "train", fs: fingerprintTestErrorFS{}},
	})
	if _, err := computeFingerprint(reg); err == nil {
		t.Fatal("computeFingerprint() error = nil, want filesystem error")
	}
	modules := fingerprintTestModuleList([]fingerprintTestModule{
		{name: "train", fs: fingerprintTestErrorFS{}},
	})
	if _, err := computeFingerprintModules(modules); err == nil {
		t.Fatal("computeFingerprintModules() error = nil, want filesystem error")
	}
}
