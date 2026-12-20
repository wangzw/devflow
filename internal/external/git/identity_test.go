package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func identityGitOutput(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String())
}

func identityGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return identityGitOutput(t, dir, nil, args...)
}

func identityInit(t *testing.T, objectFormat string) string {
	t.Helper()
	dir := t.TempDir()
	identityGit(t, dir, "init", "-q", "--object-format="+objectFormat)
	identityGit(t, dir, "config", "user.name", "Identity Test")
	identityGit(t, dir, "config", "user.email", "identity@example.invalid")
	identityGit(t, dir, "config", "commit.gpgsign", "false")
	identityGit(t, dir, "config", "core.autocrlf", "false")
	return dir
}

func identityWriteFile(t *testing.T, dir, name string, data []byte, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create directory for %q: %v", name, err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatalf("write %q: %v", name, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod %q: %v", name, err)
	}
}

func identityCommitStaged(t *testing.T, dir, message string) string {
	t.Helper()
	identityGit(t, dir, "-c", "user.name=Identity Test", "-c", "user.email=identity@example.invalid",
		"commit", "-q", "-m", message)
	return identityGit(t, dir, "rev-parse", "HEAD")
}

func identityCommit(t *testing.T, dir, message string) string {
	t.Helper()
	identityGit(t, dir, "add", "-A")
	return identityCommitStaged(t, dir, message)
}

func identityCommitTree(t *testing.T, dir, tree, parent, message, date string) string {
	t.Helper()
	args := []string{"commit-tree", tree}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	args = append(args, "-m", message)
	env := []string{
		"GIT_AUTHOR_NAME=Identity Test",
		"GIT_AUTHOR_EMAIL=identity@example.invalid",
		"GIT_COMMITTER_NAME=Identity Test",
		"GIT_COMMITTER_EMAIL=identity@example.invalid",
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}
	return identityGitOutput(t, dir, env, args...)
}

func identityTree(t *testing.T, dir, commit string) string {
	t.Helper()
	return identityGit(t, dir, "rev-parse", commit+"^{tree}")
}

func identityFileOID(t *testing.T, dir, spec string) string {
	t.Helper()
	return identityGit(t, dir, "rev-parse", spec)
}

func identityRecordsByPath(t *testing.T, records []TreeDeltaRecord) map[string]TreeDeltaRecord {
	t.Helper()
	result := make(map[string]TreeDeltaRecord, len(records))
	for _, record := range records {
		key := string(record.Path)
		if _, duplicate := result[key]; duplicate {
			t.Fatalf("duplicate tree delta record for path %q", key)
		}
		result[key] = record
	}
	return result
}

func identityZeroOID(length int) string {
	return strings.Repeat("0", length)
}

// TestIdentityTreeDeltaSameTreeDifferentCommits checks that commit metadata,
// parents and timestamps do not affect the raw tree delta records.
func TestIdentityTreeDeltaSameTreeDifferentCommits(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, "root.txt", []byte("root\n"), 0o644)
	identityCommit(t, repo, "root")
	identityWriteFile(t, repo, "base.txt", []byte("base\n"), 0o644)
	base1 := identityCommit(t, repo, "base1")
	identityWriteFile(t, repo, "base.txt", []byte("changed\n"), 0o644)
	identityWriteFile(t, repo, "new.txt", []byte("new\n"), 0o644)
	tip1 := identityCommit(t, repo, "tip1")

	tree0 := identityTree(t, repo, base1)
	tree1 := identityTree(t, repo, tip1)
	base2 := identityCommitTree(t, repo, tree0, "", "other base", "2026-02-01T00:00:00Z")
	tip2 := identityCommitTree(t, repo, tree1, base2, "other tip", "2026-03-04T05:06:07Z")
	if base1 == base2 || tip1 == tip2 {
		t.Fatalf("rewritten commits reused IDs: base %s/%s tip %s/%s", base1, base2, tip1, tip2)
	}

	runner := New(Options{})
	delta1, err := runner.ReadTreeDelta(ctx, repo, nil, base1, tip1)
	if err != nil {
		t.Fatalf("ReadTreeDelta(base1, tip1): %v", err)
	}
	delta2, err := runner.ReadTreeDelta(ctx, repo, nil, base2, tip2)
	if err != nil {
		t.Fatalf("ReadTreeDelta(base2, tip2): %v", err)
	}
	if delta1.ObjectFormat != "sha1" || delta2.ObjectFormat != "sha1" {
		t.Errorf("object formats = %q, %q; want sha1", delta1.ObjectFormat, delta2.ObjectFormat)
	}
	if delta1.Base != base1 || delta1.Tip != tip1 {
		t.Errorf("delta1 base/tip = %s/%s, want %s/%s", delta1.Base, delta1.Tip, base1, tip1)
	}
	if delta2.Base != base2 || delta2.Tip != tip2 {
		t.Errorf("delta2 base/tip = %s/%s, want %s/%s", delta2.Base, delta2.Tip, base2, tip2)
	}
	if len(delta1.Records) != 2 {
		t.Fatalf("delta1 records = %d, want 2", len(delta1.Records))
	}
	if !reflect.DeepEqual(delta1.Records, delta2.Records) {
		t.Errorf("records for identical trees differ:\n  first:  %#v\n  second: %#v", delta1.Records, delta2.Records)
	}

	short, err := runner.ReadTreeDelta(ctx, repo, nil, base1[:8], tip1[:10])
	if err != nil {
		t.Fatalf("ReadTreeDelta(abbreviated): %v", err)
	}
	if short.Base != base1 || short.Tip != tip1 {
		t.Errorf("abbreviated resolution = %s/%s, want %s/%s", short.Base, short.Tip, base1, tip1)
	}
	if !reflect.DeepEqual(short.Records, delta1.Records) {
		t.Errorf("abbreviated records differ: %#v, want %#v", short.Records, delta1.Records)
	}
}

// TestIdentityTreeDeltaEmpty checks an empty tree delta yields zero records and
// that identical base and tip are reported distinctly.
func TestIdentityTreeDeltaEmpty(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, "file.txt", []byte("content\n"), 0o644)
	base := identityCommit(t, repo, "base")
	sameTree := identityCommitTree(t, repo, identityTree(t, repo, base), base, "same tree", "2026-01-01T00:00:00Z")

	runner := New(Options{})
	delta, err := runner.ReadTreeDelta(ctx, repo, nil, base, sameTree)
	if err != nil {
		t.Fatalf("ReadTreeDelta(same tree): %v", err)
	}
	if len(delta.Records) != 0 {
		t.Errorf("same tree records = %#v, want none", delta.Records)
	}
	if delta.Base != base || delta.Tip != sameTree {
		t.Errorf("base/tip = %s/%s, want %s/%s", delta.Base, delta.Tip, base, sameTree)
	}
	if delta.ObjectFormat != "sha1" {
		t.Errorf("object format = %q, want sha1", delta.ObjectFormat)
	}

	if _, err := runner.ReadTreeDelta(ctx, repo, nil, base, base); !errors.Is(err, ErrSameCommit) {
		t.Errorf("ReadTreeDelta(base, base) error = %v, want ErrSameCommit", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, base[:8], base); !errors.Is(err, ErrSameCommit) {
		t.Errorf("ReadTreeDelta(abbreviated base, base) error = %v, want ErrSameCommit", err)
	}
}

// TestIdentityTreeDeltaChanges covers additions, deletions, modifications,
// type changes, renames as delete plus add, binary and whitespace changes,
// executable mode changes, symlinks and gitlinks.
func TestIdentityTreeDeltaChanges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git not found: %v", err)
	}
	nested := identityInit(t, "sha1")
	identityWriteFile(t, nested, "nested.txt", []byte("one\n"), 0o644)
	nestedOld := identityCommit(t, nested, "nested one")
	identityWriteFile(t, nested, "nested.txt", []byte("two\n"), 0o644)
	nestedNew := identityCommit(t, nested, "nested two")

	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, "deleted.txt", []byte("deleted\n"), 0o644)
	identityWriteFile(t, repo, "modified.txt", []byte("one\n"), 0o644)
	identityWriteFile(t, repo, "typechange", []byte("regular\n"), 0o644)
	identityWriteFile(t, repo, "rename-old.txt", []byte("rename me\n"), 0o644)
	identityWriteFile(t, repo, "binary.bin", []byte{0x00, 0x01, 0x02, 0xff, 0x00}, 0o644)
	identityWriteFile(t, repo, "whitespace.txt", []byte("a b\n"), 0o644)
	identityWriteFile(t, repo, "exec-script.sh", []byte("#!/bin/sh\necho hi\n"), 0o644)
	if err := os.Symlink("target-a", filepath.Join(repo, "link")); err != nil {
		t.Fatalf("create base symlink: %v", err)
	}
	identityGit(t, repo, "add", "-A")
	identityGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+nestedOld+",submodule")
	base := identityCommitStaged(t, repo, "base")

	if err := os.Remove(filepath.Join(repo, "deleted.txt")); err != nil {
		t.Fatalf("remove deleted.txt: %v", err)
	}
	identityWriteFile(t, repo, "added.txt", []byte("added\n"), 0o644)
	identityWriteFile(t, repo, "modified.txt", []byte("two\n"), 0o644)
	if err := os.Remove(filepath.Join(repo, "typechange")); err != nil {
		t.Fatalf("remove typechange: %v", err)
	}
	if err := os.Symlink("symlink-target", filepath.Join(repo, "typechange")); err != nil {
		t.Fatalf("create typechange symlink: %v", err)
	}
	if err := os.Rename(filepath.Join(repo, "rename-old.txt"), filepath.Join(repo, "rename-new.txt")); err != nil {
		t.Fatalf("rename file: %v", err)
	}
	identityWriteFile(t, repo, "binary.bin", []byte{0x00, 0xff, 0x10}, 0o644)
	identityWriteFile(t, repo, "whitespace.txt", []byte("a  b\n"), 0o644)
	if err := os.Chmod(filepath.Join(repo, "exec-script.sh"), 0o755); err != nil {
		t.Fatalf("chmod exec-script.sh: %v", err)
	}
	if err := os.Remove(filepath.Join(repo, "link")); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	if err := os.Symlink("target-b", filepath.Join(repo, "link")); err != nil {
		t.Fatalf("create tip symlink: %v", err)
	}
	identityGit(t, repo, "add", "-A")
	identityGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+nestedNew+",submodule")
	tip := identityCommitStaged(t, repo, "tip")

	runner := New(Options{})
	delta, err := runner.ReadTreeDelta(context.Background(), repo, nil, base, tip)
	if err != nil {
		t.Fatalf("ReadTreeDelta: %v", err)
	}
	zero := identityZeroOID(40)
	execOld := identityFileOID(t, repo, base+":exec-script.sh")
	execNew := identityFileOID(t, repo, tip+":exec-script.sh")
	typechangeOld := identityFileOID(t, repo, base+":typechange")
	typechangeNew := identityFileOID(t, repo, tip+":typechange")
	expected := map[string]TreeDeltaRecord{
		"added.txt": {
			Status: 'A', OldMode: "000000", NewMode: "100644", OldOID: zero,
			NewOID: identityFileOID(t, repo, tip+":added.txt"), Path: []byte("added.txt"),
		},
		"binary.bin": {
			Status: 'M', OldMode: "100644", NewMode: "100644",
			OldOID: identityFileOID(t, repo, base+":binary.bin"),
			NewOID: identityFileOID(t, repo, tip+":binary.bin"), Path: []byte("binary.bin"),
		},
		"deleted.txt": {
			Status: 'D', OldMode: "100644", NewMode: "000000",
			OldOID: identityFileOID(t, repo, base+":deleted.txt"), NewOID: zero,
			Path: []byte("deleted.txt"),
		},
		"exec-script.sh": {
			Status: 'M', OldMode: "100644", NewMode: "100755",
			OldOID: execOld, NewOID: execNew, Path: []byte("exec-script.sh"),
		},
		"link": {
			Status: 'M', OldMode: "120000", NewMode: "120000",
			OldOID: identityFileOID(t, repo, base+":link"),
			NewOID: identityFileOID(t, repo, tip+":link"), Path: []byte("link"),
		},
		"modified.txt": {
			Status: 'M', OldMode: "100644", NewMode: "100644",
			OldOID: identityFileOID(t, repo, base+":modified.txt"),
			NewOID: identityFileOID(t, repo, tip+":modified.txt"), Path: []byte("modified.txt"),
		},
		"rename-new.txt": {
			Status: 'A', OldMode: "000000", NewMode: "100644", OldOID: zero,
			NewOID: identityFileOID(t, repo, tip+":rename-new.txt"), Path: []byte("rename-new.txt"),
		},
		"rename-old.txt": {
			Status: 'D', OldMode: "100644", NewMode: "000000",
			OldOID: identityFileOID(t, repo, base+":rename-old.txt"), NewOID: zero,
			Path: []byte("rename-old.txt"),
		},
		"submodule": {
			Status: 'M', OldMode: "160000", NewMode: "160000",
			OldOID: nestedOld, NewOID: nestedNew, Path: []byte("submodule"),
		},
		"typechange": {
			Status: 'T', OldMode: "100644", NewMode: "120000",
			OldOID: typechangeOld, NewOID: typechangeNew, Path: []byte("typechange"),
		},
		"whitespace.txt": {
			Status: 'M', OldMode: "100644", NewMode: "100644",
			OldOID: identityFileOID(t, repo, base+":whitespace.txt"),
			NewOID: identityFileOID(t, repo, tip+":whitespace.txt"), Path: []byte("whitespace.txt"),
		},
	}
	if execOld != execNew {
		t.Errorf("executable mode-only change changed object ID: %s != %s", execOld, execNew)
	}
	got := identityRecordsByPath(t, delta.Records)
	if len(got) != len(expected) {
		t.Errorf("record count = %d, want %d", len(got), len(expected))
	}
	for path, want := range expected {
		record, ok := got[path]
		if !ok {
			t.Errorf("missing record for %q", path)
			continue
		}
		if !reflect.DeepEqual(record, want) {
			t.Errorf("record %q = %#v, want %#v", path, record, want)
		}
	}
	for path := range got {
		if _, ok := expected[path]; !ok {
			t.Errorf("unexpected record for %q", path)
		}
	}
}

// TestIdentityTreeDeltaPaths checks that raw path bytes are preserved without
// quoting, escaping or Unicode normalization.
func TestIdentityTreeDeltaPaths(t *testing.T) {
	repo := identityInit(t, "sha1")
	identityGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	base := identityGit(t, repo, "rev-parse", "HEAD")
	names := []string{
		"dir with space/file name.txt",
		"café-文件-😀.txt",
		"cafe\u0301.txt",
		string([]byte{'b', 'a', 'd', '-', 0xff, '-', 0xfe, '.', 't', 'x', 't'}),
		"line\nbreak.txt",
	}
	for _, name := range names {
		identityWriteFile(t, repo, name, []byte("content\n"), 0o644)
	}
	tip := identityCommit(t, repo, "paths")

	delta, err := New(Options{}).ReadTreeDelta(context.Background(), repo, nil, base, tip)
	if err != nil {
		t.Fatalf("ReadTreeDelta: %v", err)
	}
	if len(delta.Records) != len(names) {
		t.Fatalf("record count = %d, want %d", len(delta.Records), len(names))
	}
	got := identityRecordsByPath(t, delta.Records)
	for _, name := range names {
		record, ok := got[name]
		if !ok {
			t.Errorf("missing raw path %q (% x)", name, []byte(name))
			continue
		}
		if !bytes.Equal(record.Path, []byte(name)) {
			t.Errorf("path = % x, want % x", record.Path, []byte(name))
		}
		if record.Status != 'A' {
			t.Errorf("status for %q = %q, want A", name, record.Status)
		}
	}
	if len(got) != len(names) {
		t.Errorf("unique paths = %d, want %d", len(got), len(names))
	}
}

// TestIdentityTreeDeltaSHA256 checks object format selection and 64-character
// object IDs in a SHA-256 repository.
func TestIdentityTreeDeltaSHA256(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha256")
	identityWriteFile(t, repo, "file.txt", []byte("one\n"), 0o644)
	base := identityCommit(t, repo, "base")
	identityWriteFile(t, repo, "file.txt", []byte("two\n"), 0o644)
	identityWriteFile(t, repo, "added.txt", []byte("add\n"), 0o644)
	tip := identityCommit(t, repo, "tip")

	runner := New(Options{})
	if format, err := runner.ObjectFormat(ctx, repo); err != nil || format != "sha256" {
		t.Fatalf("ObjectFormat = %q, %v; want sha256, nil", format, err)
	}
	delta, err := runner.ReadTreeDelta(ctx, repo, nil, base, tip)
	if err != nil {
		t.Fatalf("ReadTreeDelta: %v", err)
	}
	if delta.ObjectFormat != "sha256" {
		t.Errorf("object format = %q, want sha256", delta.ObjectFormat)
	}
	if len(delta.Base) != 64 || len(delta.Tip) != 64 {
		t.Errorf("base/tip lengths = %d/%d, want 64/64", len(delta.Base), len(delta.Tip))
	}
	if delta.Base != base || delta.Tip != tip {
		t.Errorf("base/tip = %s/%s, want %s/%s", delta.Base, delta.Tip, base, tip)
	}
	if len(delta.Records) != 2 {
		t.Fatalf("record count = %d, want 2", len(delta.Records))
	}
	got := identityRecordsByPath(t, delta.Records)
	for path, record := range got {
		for label, oid := range map[string]string{"old": record.OldOID, "new": record.NewOID} {
			if len(oid) != 64 || !validOID(oid, 64) {
				t.Errorf("%s %s OID = %q, want 64 lowercase hex characters", path, label, oid)
			}
		}
	}
	added := got["added.txt"]
	if added.OldOID != identityZeroOID(64) {
		t.Errorf("added old OID = %q, want all-zero 64-character OID", added.OldOID)
	}
}

// TestIdentityTreeDeltaIsolation checks that repository, global and system diff
// configuration, attributes, textconv and external diff settings, and worktree
// contents cannot change the result.
func TestIdentityTreeDeltaIsolation(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, ".gitattributes", []byte("* diff=evil\n"), 0o644)
	identityWriteFile(t, repo, "a.txt", []byte("old\n"), 0o644)
	identityWriteFile(t, repo, "b.txt", []byte("keep\n"), 0o644)
	base := identityCommit(t, repo, "base")
	identityWriteFile(t, repo, "a.txt", []byte("new\n"), 0o644)
	if err := os.Rename(filepath.Join(repo, "b.txt"), filepath.Join(repo, "c.txt")); err != nil {
		t.Fatalf("rename b.txt: %v", err)
	}
	identityWriteFile(t, repo, "added.bin", []byte{0x00, 0xff}, 0o644)
	tip := identityCommit(t, repo, "tip")

	runner := New(Options{})
	baseline, err := runner.ReadTreeDelta(ctx, repo, nil, base, tip)
	if err != nil {
		t.Fatalf("baseline ReadTreeDelta: %v", err)
	}

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "ran")
	script := "#!/bin/sh\nprintf ran >> " + shellQuote(marker) + "\nprintf 'hostile output'\n"
	extScript := filepath.Join(hostileDir, "ext.sh")
	textconvScript := filepath.Join(hostileDir, "textconv.sh")
	for _, path := range []string{extScript, textconvScript} {
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatalf("write hostile script %s: %v", path, err)
		}
	}
	hostileAttrs := filepath.Join(hostileDir, "attributes")
	if err := os.WriteFile(hostileAttrs, []byte("* binary\n* diff=evil\n"), 0o600); err != nil {
		t.Fatalf("write hostile attributes: %v", err)
	}
	missingOrder := filepath.Join(hostileDir, "missing-order")
	for _, config := range [][2]string{
		{"core.attributesFile", hostileAttrs},
		{"core.bigFileThreshold", "1"},
		{"diff.external", extScript},
		{"diff.evil.command", extScript},
		{"diff.evil.textconv", textconvScript},
		{"diff.evil.binary", "true"},
		{"diff.renames", "true"},
		{"diff.noprefix", "true"},
		{"diff.relative", "true"},
		{"diff.algorithm", "histogram"},
		{"diff.renameLimit", "1"},
		{"diff.orderFile", missingOrder},
		{"diff.ignoreSubmodules", "all"},
	} {
		identityGit(t, repo, "config", config[0], config[1])
	}
	infoDir := filepath.Join(repo, ".git", "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		t.Fatalf("create info dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(infoDir, "attributes"), []byte("*.txt binary\n* diff=evil\n"), 0o600); err != nil {
		t.Fatalf("write info/attributes: %v", err)
	}

	globalConfig := filepath.Join(hostileDir, "gitconfig")
	var configText strings.Builder
	configText.WriteString("[core]\n\tattributesFile = " + strconv.Quote(hostileAttrs) + "\n\tbigFileThreshold = 1\n")
	configText.WriteString("[diff]\n\texternal = " + strconv.Quote(extScript) + "\n\trenames = true\n\tnoprefix = true\n\talgorithm = histogram\n\tignoreSubmodules = all\n")
	configText.WriteString("\torderFile = " + strconv.Quote(missingOrder) + "\n")
	configText.WriteString("[diff \"evil\"]\n\tcommand = " + strconv.Quote(extScript) + "\n\ttextconv = " + strconv.Quote(textconvScript) + "\n\tbinary = true\n")
	if err := os.WriteFile(globalConfig, []byte(configText.String()), 0o600); err != nil {
		t.Fatalf("write hostile global config: %v", err)
	}
	systemConfig := filepath.Join(hostileDir, "gitconfig-system")
	if err := os.WriteFile(systemConfig, []byte("[core]\n\tattributesFile = "+strconv.Quote(hostileAttrs)+"\n"), 0o600); err != nil {
		t.Fatalf("write hostile system config: %v", err)
	}
	xdg := filepath.Join(hostileDir, "xdg")
	if err := os.MkdirAll(filepath.Join(xdg, "git"), 0o700); err != nil {
		t.Fatalf("create hostile xdg dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "git", "attributes"), []byte("* binary\n* diff=evil\n"), 0o600); err != nil {
		t.Fatalf("write hostile global attributes: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	t.Setenv("GIT_CONFIG_SYSTEM", systemConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_EXTERNAL_DIFF", extScript)
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")
	t.Setenv("XDG_CONFIG_HOME", xdg)

	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("worktree change\n"), 0o600); err != nil {
		t.Fatalf("modify worktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("* diff=evil\n* binary\n"), 0o600); err != nil {
		t.Fatalf("modify worktree attributes: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}

	hostile, err := runner.ReadTreeDelta(ctx, repo, nil, base, tip)
	if err != nil {
		t.Fatalf("hostile ReadTreeDelta: %v", err)
	}
	if !reflect.DeepEqual(hostile.Records, baseline.Records) {
		t.Errorf("hostile records = %#v, want baseline %#v", hostile.Records, baseline.Records)
	}
	if hostile.ObjectFormat != baseline.ObjectFormat || hostile.Base != baseline.Base || hostile.Tip != baseline.Tip {
		t.Errorf("hostile delta metadata = %+v, want baseline format/base/tip %q/%s/%s",
			hostile, baseline.ObjectFormat, baseline.Base, baseline.Tip)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("hostile diff script ran: stat %s = %v", marker, err)
	}
}

// TestIdentityTreeDeltaReadOnly checks that reading the object format and tree
// delta leaves refs, FETCH_HEAD, index and worktree unchanged and does not
// contact the configured remote.
func TestIdentityTreeDeltaReadOnly(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha1")
	identityGit(t, repo, "remote", "add", "origin", "https://unreachable.invalid/owner/repo.git")
	identityWriteFile(t, repo, "file.txt", []byte("base\n"), 0o644)
	base := identityCommit(t, repo, "base")
	identityWriteFile(t, repo, "file.txt", []byte("tip\n"), 0o644)
	identityWriteFile(t, repo, "added.txt", []byte("new\n"), 0o644)
	tip := identityCommit(t, repo, "tip")

	statusBefore := identityGit(t, repo, "status", "--porcelain=v1", "--untracked-files=all")
	refsBefore := identityGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
	fetchPath := filepath.Join(repo, ".git", "FETCH_HEAD")
	fetchBefore, fetchErrBefore := os.ReadFile(fetchPath)
	before := sandbox.Take(t, repo)

	runner := New(Options{})
	if _, err := runner.ObjectFormat(ctx, repo); err != nil {
		t.Fatalf("ObjectFormat: %v", err)
	}
	delta, err := runner.ReadTreeDelta(ctx, repo, nil, base, tip)
	if err != nil {
		t.Fatalf("ReadTreeDelta: %v", err)
	}
	if len(delta.Records) != 2 {
		t.Fatalf("record count = %d, want 2", len(delta.Records))
	}

	statusAfter := identityGit(t, repo, "status", "--porcelain=v1", "--untracked-files=all")
	refsAfter := identityGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
	if statusAfter != statusBefore {
		t.Errorf("git status changed: before %q, after %q", statusBefore, statusAfter)
	}
	if refsAfter != refsBefore {
		t.Errorf("refs changed:\nbefore:\n%s\nafter:\n%s", refsBefore, refsAfter)
	}
	fetchAfter, fetchErrAfter := os.ReadFile(fetchPath)
	if (fetchErrBefore == nil) != (fetchErrAfter == nil) || !bytes.Equal(fetchBefore, fetchAfter) {
		t.Errorf("FETCH_HEAD changed: before %q (%v), after %q (%v)",
			fetchBefore, fetchErrBefore, fetchAfter, fetchErrAfter)
	}
	after := sandbox.Take(t, repo)
	sandbox.AssertReadOnly(t, before, after, "__devflow_no_target__")
}

// TestIdentityTreeDeltaCancel checks that context cancellation kills the git
// process group and returns an error wrapping the context cause.
func TestIdentityTreeDeltaCancel(t *testing.T) {
	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, "file.txt", []byte("base\n"), 0o644)
	base := identityCommit(t, repo, "base")
	identityWriteFile(t, repo, "file.txt", []byte("tip\n"), 0o644)
	tip := identityCommit(t, repo, "tip")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"diff-tree\" ]; then\n" +
		"    printf '%s' \"$$\" > " + shellQuote(pidFile) + "\n" +
		"    sleep 30\n" +
		"    exit 0\n" +
		"  fi\n" +
		"done\n" +
		"exec " + shellQuote(realGit) + " \"$@\"\n"
	runner := New(Options{Git: writeFakeGit(t, script)})
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("identity test canceled")
	done := make(chan error, 1)
	go func() {
		_, err := runner.ReadTreeDelta(ctx, repo, nil, base, tip)
		done <- err
	}()

	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, readErr := os.ReadFile(pidFile)
		if readErr == nil && len(data) > 0 {
			pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				cancel(cause)
				t.Fatalf("parse diff-tree pid %q: %v", data, err)
			}
			break
		}
		if time.Now().After(deadline) {
			cancel(cause)
			t.Fatalf("diff-tree did not start: %v", readErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	cancel(cause)
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("ReadTreeDelta succeeded after cancellation")
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want wrapped cause %v", err, cause)
		}
		if !strings.Contains(err.Error(), "canceled") {
			t.Errorf("error = %v, want cancellation context error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadTreeDelta did not return after cancellation")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("cancellation took %v", elapsed)
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		killErr := syscall.Kill(-pid, 0)
		if errors.Is(killErr, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("process group %d still exists after cancellation", pid)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestIdentityTreeDeltaErrors checks invalid IDs, missing commits, non-ancestor
// commits, non-repositories and unsupported object formats.
func TestIdentityTreeDeltaErrors(t *testing.T) {
	ctx := context.Background()
	repo := identityInit(t, "sha1")
	identityWriteFile(t, repo, "file.txt", []byte("base\n"), 0o644)
	base := identityCommit(t, repo, "base")
	identityWriteFile(t, repo, "file.txt", []byte("tip\n"), 0o644)
	tip := identityCommit(t, repo, "tip")
	identityGit(t, repo, "checkout", "-q", "-b", "side", base)
	identityWriteFile(t, repo, "side.txt", []byte("side\n"), 0o644)
	sideTip := identityCommit(t, repo, "side")

	runner := New(Options{})
	missing := strings.Repeat("a", 40)
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, "not-hex", tip); err == nil || errors.Is(err, ErrMissing) {
		t.Errorf("invalid base error = %v, want non-missing validation error", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, base, ""); err == nil || errors.Is(err, ErrMissing) {
		t.Errorf("empty tip error = %v, want non-missing validation error", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, missing, tip); !errors.Is(err, ErrMissing) {
		t.Errorf("missing base error = %v, want ErrMissing", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, base, missing); !errors.Is(err, ErrMissing) {
		t.Errorf("missing tip error = %v, want ErrMissing", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, base, base); !errors.Is(err, ErrSameCommit) {
		t.Errorf("same commit error = %v, want ErrSameCommit", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, sideTip, tip); !errors.Is(err, ErrNotAncestor) {
		t.Errorf("diverged commits error = %v, want ErrNotAncestor", err)
	}
	if _, err := runner.ReadTreeDelta(ctx, repo, nil, tip, base); !errors.Is(err, ErrNotAncestor) {
		t.Errorf("reversed commits error = %v, want ErrNotAncestor", err)
	}
	notRepo := t.TempDir()
	if _, err := runner.ReadTreeDelta(ctx, notRepo, nil, base, tip); !errors.Is(err, ErrNotRepo) {
		t.Errorf("non-repository error = %v, want ErrNotRepo", err)
	}
	if _, err := runner.ObjectFormat(ctx, notRepo); !errors.Is(err, ErrNotRepo) {
		t.Errorf("ObjectFormat non-repository error = %v, want ErrNotRepo", err)
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	unsupportedScript := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *--show-object-format*) printf 'sha512\\n'; exit 0 ;;\n" +
		"esac\n" +
		"exec " + shellQuote(realGit) + " \"$@\"\n"
	unsupported := New(Options{Git: writeFakeGit(t, unsupportedScript)})
	if format, err := unsupported.ObjectFormat(ctx, repo); err == nil || format != "" {
		t.Errorf("unsupported ObjectFormat = %q, %v; want error", format, err)
	}
	if _, err := unsupported.ReadTreeDelta(ctx, repo, nil, base, tip); err == nil {
		t.Error("ReadTreeDelta with unsupported object format succeeded")
	}
}

func identityParseRecord(header string, path []byte) []byte {
	result := make([]byte, 0, len(header)+len(path)+2)
	result = append(result, header...)
	result = append(result, 0)
	result = append(result, path...)
	result = append(result, 0)
	return result
}

// TestIdentityTreeDeltaParse checks strict parsing of raw diff-tree records.
func TestIdentityTreeDeltaParse(t *testing.T) {
	oid1 := strings.Repeat("1", 40)
	oid2 := strings.Repeat("2", 40)
	zero40 := strings.Repeat("0", 40)
	valid := append(
		identityParseRecord(":000000 100644 "+zero40+" "+oid1+" A", []byte("space name.txt")),
		identityParseRecord(":100755 000000 "+oid2+" "+zero40+" D", []byte{'b', 'a', 'd', 0xff, '.', 't', 'x', 't'})...,
	)
	valid = append(valid, identityParseRecord(":120000 120000 "+oid1+" "+oid2+" M", []byte("café-文件.txt"))...)
	valid = append(valid, identityParseRecord(":100644 120000 "+oid1+" "+oid2+" T", []byte("type"))...)

	records, err := parseTreeDelta(valid, 40)
	if err != nil {
		t.Fatalf("parseTreeDelta(valid): %v", err)
	}
	if len(records) != 4 {
		t.Fatalf("records = %d, want 4", len(records))
	}
	if records[0].Status != 'A' || records[0].OldMode != "000000" || records[0].NewMode != "100644" ||
		records[0].OldOID != zero40 || records[0].NewOID != oid1 ||
		!bytes.Equal(records[0].Path, []byte("space name.txt")) {
		t.Errorf("record 0 = %#v", records[0])
	}
	if records[1].Status != 'D' || !bytes.Equal(records[1].Path, []byte{'b', 'a', 'd', 0xff, '.', 't', 'x', 't'}) {
		t.Errorf("record 1 = %#v", records[1])
	}
	if records[2].Status != 'M' || !bytes.Equal(records[2].Path, []byte("café-文件.txt")) {
		t.Errorf("record 2 = %#v", records[2])
	}
	if records[3].Status != 'T' || records[3].OldMode != "100644" || records[3].NewMode != "120000" {
		t.Errorf("record 3 = %#v", records[3])
	}

	if empty, err := parseTreeDelta(nil, 40); err != nil || len(empty) != 0 {
		t.Errorf("parseTreeDelta(empty) = %#v, %v; want empty slice, nil", empty, err)
	}
	if empty, err := parseTreeDelta([]byte{}, 64); err != nil || len(empty) != 0 {
		t.Errorf("parseTreeDelta(empty sha256) = %#v, %v; want empty slice, nil", empty, err)
	}

	oid64 := strings.Repeat("a", 64)
	zero64 := strings.Repeat("0", 64)
	validSHA256 := identityParseRecord(":100644 100644 "+oid64+" "+zero64+" M", []byte("file"))
	if shaRecords, err := parseTreeDelta(validSHA256, 64); err != nil || len(shaRecords) != 1 {
		t.Errorf("parseTreeDelta(sha256) = %#v, %v; want one record", shaRecords, err)
	}

	baseHeader := ":100644 100644 " + oid1 + " " + oid2 + " M"
	badCases := []struct {
		name   string
		output []byte
		oidLen int
	}{
		{"missing NUL after header", []byte(baseHeader), 40},
		{"missing NUL after path", append([]byte(baseHeader+"\x00"), []byte("path")...), 40},
		{"empty path", identityParseRecord(baseHeader, nil), 40},
		{"trailing NUL", append(identityParseRecord(baseHeader, []byte("path")), 0), 40},
		{"header missing colon", identityParseRecord("100644 100644 "+oid1+" "+oid2+" M", []byte("path")), 40},
		{"header too few fields", identityParseRecord(":100644 100644 "+oid1+" M", []byte("path")), 40},
		{"header too many fields", identityParseRecord(baseHeader+" extra", []byte("path")), 40},
		{"empty header", identityParseRecord("", []byte("path")), 40},
		{"status U", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" U", []byte("path")), 40},
		{"status X", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" X", []byte("path")), 40},
		{"status R100", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" R100", []byte("path")), 40},
		{"status C75", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" C75", []byte("path")), 40},
		{"status lowercase", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" m", []byte("path")), 40},
		{"status two chars", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" MM", []byte("path")), 40},
		{"status empty", identityParseRecord(":100644 100644 "+oid1+" "+oid2+" ", []byte("path")), 40},
		{"old mode short", identityParseRecord(":10064 100644 "+oid1+" "+oid2+" M", []byte("path")), 40},
		{"new mode long", identityParseRecord(":100644 1006440 "+oid1+" "+oid2+" M", []byte("path")), 40},
		{"old mode non-octal", identityParseRecord(":100648 100644 "+oid1+" "+oid2+" M", []byte("path")), 40},
		{"new mode letter", identityParseRecord(":100644 10064a "+oid1+" "+oid2+" M", []byte("path")), 40},
		{"old OID uppercase", identityParseRecord(":100644 100644 "+strings.Repeat("A", 40)+" "+oid2+" M", []byte("path")), 40},
		{"new OID short", identityParseRecord(":100644 100644 "+oid1+" "+oid2[:39]+" M", []byte("path")), 40},
		{"old OID long", identityParseRecord(":100644 100644 "+oid1+"0 "+oid2+" M", []byte("path")), 40},
		{"new OID non-hex", identityParseRecord(":100644 100644 "+oid1+" "+strings.Repeat("g", 40)+" M", []byte("path")), 40},
		{"OID wrong format length", identityParseRecord(baseHeader, []byte("path")), 64},
		{"duplicate path", append(identityParseRecord(baseHeader, []byte("path")), identityParseRecord(baseHeader, []byte("path"))...), 40},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTreeDelta(tc.output, tc.oidLen)
			if err == nil {
				t.Fatalf("parseTreeDelta = %#v, nil; want error", got)
			}
			if got != nil {
				t.Errorf("parseTreeDelta returned partial records %#v on error", got)
			}
		})
	}
}
