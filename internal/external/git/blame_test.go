package git

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func blameFile(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

func blameNewClone(t *testing.T) (*sandbox.Repo, string) {
	t.Helper()
	env := sandbox.Setup(t)
	repo := env.Repo("owner/blame")
	return repo, repo.Path()
}

func blameCheckResult(t *testing.T, label string, got []Blamed, want map[string]int) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want a non-nil slice", label)
		return
	}
	if len(want) == 0 {
		if len(got) != 0 {
			t.Errorf("%s = %+v, want empty", label, got)
		}
		return
	}
	counts := make(map[string]int, len(got))
	for i, item := range got {
		if item.Lines <= 0 {
			t.Errorf("%s[%d].Lines = %d, want positive", label, i, item.Lines)
		}
		if len(item.Commit) != 40 && len(item.Commit) != 64 {
			t.Errorf("%s[%d].Commit = %q, want full commit ID", label, i, item.Commit)
		}
		if item.Commit != strings.ToLower(item.Commit) {
			t.Errorf("%s[%d].Commit = %q, want lowercase", label, i, item.Commit)
		}
		if _, duplicate := counts[item.Commit]; duplicate {
			t.Errorf("%s repeats commit %s", label, item.Commit)
		}
		counts[item.Commit] = item.Lines
		if i > 0 {
			prev := got[i-1]
			if prev.Lines < item.Lines || (prev.Lines == item.Lines && prev.Commit >= item.Commit) {
				t.Errorf("%s order = %+v, want lines descending and commit ascending on ties", label, got)
			}
		}
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("%s = %+v (counts %v), want %v", label, got, counts, want)
	}
}

func blameSnapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			out[rel] = "link:" + target
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			out[rel] = "mode:" + info.Mode().String()
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(data)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	}); err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func blamePlainRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	commitsGitEdge(t, dir, nil, "init", "-q", "-b", "main")
	commitsGitEdge(t, dir, nil, "config", "user.name", "Devflow Test")
	commitsGitEdge(t, dir, nil, "config", "user.email", "test@devflow.invalid")
	return dir
}

func blamePlainCommit(t *testing.T, dir, message string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	commitsGitEdge(t, dir, nil, "add", "-A")
	commitsGitEdge(t, dir, nil, "commit", "-q", "-m", message)
	return strings.TrimSpace(commitsGitEdge(t, dir, nil, "rev-parse", "HEAD"))
}

// TestBlameSortOrder checks that blame orders writers by line count descending
// and commit ID ascending on ties.
func TestBlameSortOrder(t *testing.T) {
	zero := strings.Repeat("0", 40)
	aaaa := strings.Repeat("a", 40)
	bbbb := strings.Repeat("b", 40)
	cccc := strings.Repeat("c", 40)
	ffff := strings.Repeat("f", 40)
	got := []Blamed{
		{Commit: ffff, Lines: 3},
		{Commit: cccc, Lines: 3},
		{Commit: aaaa, Lines: 3},
		{Commit: zero, Lines: 7},
		{Commit: bbbb, Lines: 1},
	}
	sortBlamed(got)
	want := []Blamed{
		{Commit: zero, Lines: 7},
		{Commit: aaaa, Lines: 3},
		{Commit: cccc, Lines: 3},
		{Commit: ffff, Lines: 3},
		{Commit: bbbb, Lines: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sortBlamed = %+v, want %+v", got, want)
	}
}

// TestBlameParentsRootAndMerge checks parent lookup and blame results for a
// root commit, a linear commit and a merge commit.
func TestBlameParentsRootAndMerge(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	root := commitsRepo(t, repo, clone, "rev-parse", "HEAD")

	parents, err := runner.Parents(ctx, clone, nil, root)
	if err != nil {
		t.Fatalf("Parents(root): %v", err)
	}
	if parents == nil || len(parents) != 0 {
		t.Errorf("Parents(root) = %#v, want non-nil empty", parents)
	}
	got, err := runner.Blame(ctx, clone, nil, root)
	if err != nil {
		t.Fatalf("Blame(root): %v", err)
	}
	blameCheckResult(t, "Blame(root)", got, nil)

	child := repo.Commit(clone, map[string]string{"child.txt": "child\n"})
	parents, err = runner.Parents(ctx, clone, nil, child[:7])
	if err != nil {
		t.Fatalf("Parents(child short): %v", err)
	}
	if !reflect.DeepEqual(parents, []string{root}) {
		t.Errorf("Parents(child short) = %v, want [%s]", parents, root)
	}
	got, err = runner.Blame(ctx, clone, nil, child[:7])
	if err != nil {
		t.Fatalf("Blame(child short): %v", err)
	}
	blameCheckResult(t, "Blame(child short)", got, nil)

	featureDir := repo.Worktree(clone, "feature")
	feature := repo.Commit(featureDir, map[string]string{"feature.txt": "feature\n"})
	mainCommit := repo.Commit(clone, map[string]string{"main.txt": "main\n"})
	if _, mergeErr := repo.Git(clone, "merge", "--no-ff", "-q", "-m", "merge feature", feature); mergeErr != nil {
		t.Fatalf("merge feature: %v", mergeErr)
	}
	merge := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	parents, err = runner.Parents(ctx, clone, nil, merge)
	if err != nil {
		t.Fatalf("Parents(merge): %v", err)
	}
	if !reflect.DeepEqual(parents, []string{mainCommit, feature}) {
		t.Errorf("Parents(merge) = %v, want [%s %s]", parents, mainCommit, feature)
	}
	got, err = runner.Blame(ctx, clone, nil, merge)
	if !errors.Is(err, ErrMergeCommit) {
		t.Errorf("Blame(merge) error = %v, want ErrMergeCommit", err)
	}
	if got != nil {
		t.Errorf("Blame(merge) = %+v, want nil", got)
	}

	missing := strings.Repeat("1", 40)
	if _, err := runner.Parents(ctx, clone, nil, missing); !errors.Is(err, ErrMissing) {
		t.Errorf("Parents(missing) error = %v, want ErrMissing", err)
	}
	if _, err := runner.Blame(ctx, clone, nil, missing); !errors.Is(err, ErrMissing) {
		t.Errorf("Blame(missing) error = %v, want ErrMissing", err)
	}
	if _, err := runner.Blame(ctx, clone, nil, "not-hex"); err == nil {
		t.Error("Blame(not-hex) error = nil, want error")
	}
	if _, err := runner.Blame(ctx, t.TempDir(), nil, root); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Blame(non-repo) error = %v, want ErrNotRepo", err)
	}
	if _, err := runner.Blame(ctx, clone, []string{t.TempDir()}, root); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Blame(bad alternate) error = %v, want ErrNotRepo", err)
	}
}

func blameCollidingCommits(t *testing.T, repo *sandbox.Repo, dir string) (string, string, string) {
	t.Helper()
	tree := commitsRepo(t, repo, dir, "rev-parse", "HEAD^{tree}")
	parent := commitsRepo(t, repo, dir, "rev-parse", "HEAD")
	type candidate struct {
		body string
		full string
	}
	seen := make(map[string]candidate)
	for i := 0; i < 1<<20; i++ {
		timestamp := int64(1767225600 + i)
		body := fmt.Sprintf(
			"tree %s\nparent %s\nauthor Blame Tester <blame@example.com> %d +0000\ncommitter Blame Tester <blame@example.com> %d +0000\n\nblame collision %d\n",
			tree, parent, timestamp, timestamp, i,
		)
		data := append([]byte(fmt.Sprintf("commit %d\x00", len(body))), body...)
		sum := sha1.Sum(data)
		full := hex.EncodeToString(sum[:])
		prefix := full[:7]
		if previous, ok := seen[prefix]; ok && previous.full != full {
			first := blameWriteCommitObject(t, repo, dir, previous.body)
			second := blameWriteCommitObject(t, repo, dir, body)
			if first != previous.full || second != full {
				t.Fatalf("written commit IDs = %s, %s; want %s, %s", first, second, previous.full, full)
			}
			return first, second, prefix
		}
		seen[prefix] = candidate{body: body, full: full}
	}
	t.Fatal("no colliding 7-character commit prefix found")
	return "", "", ""
}

func blameWriteCommitObject(t *testing.T, repo *sandbox.Repo, dir, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "commit-object")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write commit object: %v", err)
	}
	out, err := repo.Git(dir, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash commit object: %v", err)
	}
	return strings.TrimSpace(out)
}

// TestBlameAmbiguousPrefix checks that an abbreviated commit ID matching
// several commits returns an ambiguity error while other lookups report it missing.
func TestBlameAmbiguousPrefix(t *testing.T) {
	repo, clone := blameNewClone(t)
	first, second, prefix := blameCollidingCommits(t, repo, clone)
	if len(prefix) != 7 || first[:7] != prefix || second[:7] != prefix || first == second {
		t.Fatalf("collision helper returned %s, %s, prefix %q; want two commits sharing a 7-character prefix", first, second, prefix)
	}
	ctx := context.Background()
	runner := New(Options{})

	got, err := runner.Blame(ctx, clone, nil, prefix)
	if err == nil {
		t.Fatalf("Blame(ambiguous) = %+v, want ambiguity error", got)
	}
	if errors.Is(err, ErrMissing) {
		t.Errorf("Blame(ambiguous) error = %v, want ErrAmbiguousCommit rather than ErrMissing", err)
	}
	if !errors.Is(err, ErrAmbiguousCommit) {
		t.Errorf("Blame(ambiguous) error = %v, want ErrAmbiguousCommit", err)
	}
	if got != nil {
		t.Errorf("Blame(ambiguous) = %+v, want nil", got)
	}
	if _, err := runner.Parents(ctx, clone, nil, prefix); !errors.Is(err, ErrMissing) {
		t.Errorf("Parents(ambiguous) error = %v, want ErrMissing", err)
	}
}

// TestBlameModifyDelete checks modified and deleted lines across writers, with
// returned rows ordered by line count and commit ID.
func TestBlameModifyDelete(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"f.txt": blameFile("l01", "l02", "l03", "l04", "l05", "l06", "l07", "l08", "l09", "l10"),
	})
	writerB := repo.Commit(clone, map[string]string{
		"f.txt": blameFile("l01", "B02", "l03", "l04", "l05", "l06", "l07", "l08", "B09", "l10"),
	})
	writerC := repo.Commit(clone, map[string]string{
		"f.txt": blameFile("l01", "B02", "l03", "C04", "l05", "l06", "l07", "l08", "B09", "l10"),
	})
	target := repo.Commit(clone, map[string]string{
		"f.txt": blameFile("l01", "new", "D02", "l03", "D04", "l05", "l06", "D07", "l08", "l10"),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 2,
		base:    1,
		writerC: 1,
	})
}

// TestBlameMultipleHunks checks that every old-side line segment in one file
// contributes, including the last segment.
func TestBlameMultipleHunks(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"m01", "m02", "m03", "m04", "m05", "m06",
			"m07", "m08", "m09", "m10", "m11", "m12",
		),
	})
	writerB := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"m01", "B02", "m03", "m04", "m05", "m06",
			"m07", "m08", "m09", "m10", "B11", "m12",
		),
	})
	target := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"m01", "D02", "m03", "m04", "m05", "D06",
			"m07", "m08", "m09", "m10", "D11", "m12",
		),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 2,
		base:    1,
	})
}

// TestBlameMultipleFiles checks that line counts across files are summed by
// writer commit.
func TestBlameMultipleFiles(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	repo.Commit(clone, map[string]string{
		"a.txt": blameFile("a1", "a2", "a3", "a4", "a5"),
		"b.txt": blameFile("b1", "b2", "b3", "b4", "b5"),
	})
	writerB := repo.Commit(clone, map[string]string{
		"a.txt": blameFile("B1", "a2", "a3", "a4", "a5"),
		"b.txt": blameFile("b1", "B2", "b3", "b4", "b5"),
	})
	writerC := repo.Commit(clone, map[string]string{
		"a.txt": blameFile("B1", "a2", "a3", "C4", "a5"),
		"b.txt": blameFile("b1", "B2", "b3", "b4", "C5"),
	})
	target := repo.Commit(clone, map[string]string{
		"a.txt": blameFile("D1", "a2", "a3", "D4", "a5"),
		"b.txt": blameFile("b1", "D2", "b3", "b4", "D5"),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 2,
		writerC: 2,
	})
}

// TestBlameAddedOnly checks that a commit that only adds lines or files
// returns an empty list.
func TestBlameAddedOnly(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	repo.Commit(clone, map[string]string{
		"existing.txt": blameFile("e1", "e2", "e3"),
	})
	target := repo.Commit(clone, map[string]string{
		"existing.txt": blameFile("e1", "e2", "e3", "e4", "e5"),
		"new.txt":      blameFile("n1", "n2", "n3"),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, nil)
}

// TestBlameRenameModify checks that a rename with edits blames the old path
// in the parent commit.
func TestBlameRenameModify(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"old name.txt": blameFile(
			"r01", "r02", "r03", "r04", "r05",
			"r06", "r07", "r08", "r09", "r10",
		),
	})
	writerB := repo.Commit(clone, map[string]string{
		"old name.txt": blameFile(
			"r01", "B02", "r03", "r04", "r05",
			"r06", "r07", "r08", "r09", "r10",
		),
	})
	if _, err := repo.Git(clone, "mv", "old name.txt", "new name.txt"); err != nil {
		t.Fatalf("mv: %v", err)
	}
	target := repo.Commit(clone, map[string]string{
		"new name.txt": blameFile(
			"r01", "C02", "r03", "r04", "r05",
			"r06", "r07", "r08", "C09", "r10",
		),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 1,
		base:    1,
	})
}

// TestBlameQuotedPathWithSpace checks blame for a modified file whose
// non-ASCII name with a space git quotes in diff headers.
func TestBlameQuotedPathWithSpace(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"é space.txt": blameFile("q01", "q02", "q03", "q04", "q05"),
	})
	writerB := repo.Commit(clone, map[string]string{
		"é space.txt": blameFile("q01", "B02", "q03", "q04", "q05"),
	})
	target := repo.Commit(clone, map[string]string{
		"é space.txt": blameFile("q01", "D02", "q03", "D04", "q05"),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 1,
		base:    1,
	})
}

// TestBlameQuotedRenameWithSpace checks blame for a renamed file whose quoted
// old and new paths contain spaces.
func TestBlameQuotedRenameWithSpace(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"é old name.txt": blameFile(
			"r01", "r02", "r03", "r04", "r05",
			"r06", "r07", "r08", "r09", "r10",
		),
	})
	writerB := repo.Commit(clone, map[string]string{
		"é old name.txt": blameFile(
			"r01", "B02", "r03", "r04", "r05",
			"r06", "r07", "r08", "r09", "r10",
		),
	})
	if _, err := repo.Git(clone, "mv", "é old name.txt", "é new name.txt"); err != nil {
		t.Fatalf("mv: %v", err)
	}
	target := repo.Commit(clone, map[string]string{
		"é new name.txt": blameFile(
			"r01", "D02", "r03", "D04", "r05",
			"r06", "r07", "r08", "D09", "r10",
		),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 1,
		base:    2,
	})
}

// TestBlamePureRename checks that a rename without content changes has no
// changed parent lines.
func TestBlamePureRename(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	repo.Commit(clone, map[string]string{
		"old.txt": blameFile("p1", "p2", "p3", "p4", "p5"),
	})
	if _, err := repo.Git(clone, "mv", "old.txt", "new.txt"); err != nil {
		t.Fatalf("mv: %v", err)
	}
	target := repo.Commit(clone, map[string]string{})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, nil)
}

// TestBlameWhitespaceOnly checks that changes ignored by -w produce no blamed
// parent lines.
func TestBlameWhitespaceOnly(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	repo.Commit(clone, map[string]string{
		"space.txt": "alpha beta\nsecond line\nthird line\n",
	})
	target := repo.Commit(clone, map[string]string{
		"space.txt": "alpha    beta\nsecond\tline\nthird line\n",
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, nil)
}

// TestBlameDeleteEntireFile checks that deleting a file blames every line of
// the deleted file in its parent.
func TestBlameDeleteEntireFile(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	base := repo.Commit(clone, map[string]string{
		"gone.txt": blameFile("g1", "g2", "g3", "g4", "g5", "g6", "g7"),
	})
	writerB := repo.Commit(clone, map[string]string{
		"gone.txt": blameFile("g1", "g2", "B3", "g4", "g5", "B6", "g7"),
	})
	if _, err := repo.Git(clone, "rm", "-q", "gone.txt"); err != nil {
		t.Fatalf("rm: %v", err)
	}
	target := repo.Commit(clone, map[string]string{})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		base:    5,
		writerB: 2,
	})
}

// TestBlameBinary checks that binary file changes are skipped.
func TestBlameBinary(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	repo.Commit(clone, map[string]string{
		"blob.bin": string([]byte{0x00, 0x01, 0x02, 0x03}),
	})
	target := repo.Commit(clone, map[string]string{
		"blob.bin": string([]byte{0x00, 0x01, 0x02, 0x03, 0x04}),
	})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, nil)
}

// TestBlameSubmodule checks that submodule pointer changes are skipped.
func TestBlameSubmodule(t *testing.T) {
	sandbox.Setup(t)
	ctx := context.Background()
	runner := New(Options{})
	sub := blamePlainRepo(t)
	blamePlainCommit(t, sub, "sub one", map[string]string{"s.txt": "one\n"})
	parent := blamePlainRepo(t)
	commitsGitEdge(t, parent, nil, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	commitsGitEdge(t, parent, nil, "commit", "-q", "-m", "add submodule")
	second := blamePlainCommit(t, sub, "sub two", map[string]string{"s.txt": "two\n"})
	commitsGitEdge(t, parent, nil, "update-index", "--cacheinfo", "160000,"+second+",sub")
	commitsGitEdge(t, parent, nil, "commit", "-q", "-m", "update submodule")
	target := strings.TrimSpace(commitsGitEdge(t, parent, nil, "rev-parse", "HEAD"))
	got, err := runner.Blame(ctx, parent, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, nil)
}

// TestBlameArgsAndSingleBlamePerFile checks diff arguments, one porcelain
// blame call per changed file with all ranges, and no blame for added or
// binary files.
func TestBlameArgsAndSingleBlamePerFile(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	base := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"s01", "s02", "s03", "s04", "s05", "s06",
			"s07", "s08", "s09", "s10", "s11", "s12",
		),
		"second.txt": blameFile("t01", "t02", "t03", "t04", "t05", "t06", "t07", "t08"),
		"bin.dat":    string([]byte{0x00, 0x01, 0x02, 0x03}),
	})
	writerB := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"s01", "B02", "s03", "s04", "s05", "s06",
			"s07", "s08", "s09", "s10", "B11", "s12",
		),
		"second.txt": blameFile("B01", "t02", "t03", "t04", "t05", "t06", "B07", "t08"),
		"bin.dat":    string([]byte{0x00, 0x01, 0x02, 0x03, 0x04}),
	})
	target := repo.Commit(clone, map[string]string{
		"multi.txt": blameFile(
			"s01", "D02", "s03", "s04", "s05", "D06",
			"s07", "s08", "s09", "s10", "D11", "s12", "appended1", "appended2",
		),
		"second.txt": blameFile("D01", "t02", "t03", "D04", "t05", "t06", "D07", "t08"),
		"bin.dat":    string([]byte{0x00, 0x01, 0x02, 0x03, 0x05}),
		"added.txt":  blameFile("new1", "new2"),
	})
	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	runner := New(Options{Git: writeArgEnvLogWrapper(t, argsLog, envLog)})
	got, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{
		writerB: 4,
		base:    2,
	})

	argBlocks := readLogBlocks(t, argsLog)
	envBlocks := readLogBlocks(t, envLog)
	if len(argBlocks) == 0 || len(argBlocks) != len(envBlocks) {
		t.Fatalf("recorded %d argument blocks and %d environment blocks", len(argBlocks), len(envBlocks))
	}
	var diffArgs []string
	diffCount := 0
	type blameCall struct {
		args []string
		env  []string
	}
	var blameCalls []blameCall
	for i, args := range argBlocks {
		if hasArg(args, "diff") {
			diffCount++
			diffArgs = args
		}
		if hasArg(args, "blame") {
			blameCalls = append(blameCalls, blameCall{args: args, env: envBlocks[i]})
		}
	}
	if diffCount != 1 {
		t.Fatalf("diff calls = %d, want 1", diffCount)
	}
	diffIndex := -1
	for i := range diffArgs {
		if diffArgs[i] == "-U0" && i+2 < len(diffArgs) && diffArgs[i+1] == "-w" && diffArgs[i+2] == "-M" {
			diffIndex = i
			break
		}
	}
	if diffIndex < 0 {
		t.Errorf("diff args %q do not run diff -U0 -w -M", diffArgs)
	} else if diffIndex == 0 || diffArgs[diffIndex-1] != "diff" {
		t.Errorf("diff args %q do not start the diff command with -U0 -w -M", diffArgs)
	}
	for _, want := range []string{"-U0", "-w", "-M", "--no-ext-diff", "--no-textconv", "--no-color", "--diff-algorithm=myers"} {
		if !hasArg(diffArgs, want) {
			t.Errorf("diff args %q missing %q", diffArgs, want)
		}
	}
	if !hasArg(diffArgs, writerB+".."+target) {
		t.Errorf("diff args %q missing range %s..%s", diffArgs, writerB, target)
	}
	for _, pair := range [][2]string{
		{"-c", "diff.external="},
		{"-c", "diff.renames=false"},
		{"-c", "diff.renameLimit=1000"},
		{"-c", "diff.algorithm=myers"},
		{"-c", "core.attributesFile=/dev/null"},
	} {
		if !hasArgPair(diffArgs, pair[0], pair[1]) {
			t.Errorf("diff args %q missing %q %q", diffArgs, pair[0], pair[1])
		}
	}

	wantRanges := map[string][]string{
		"multi.txt":  {"2,2", "6,6", "11,11"},
		"second.txt": {"1,1", "4,4", "7,7"},
	}
	if len(blameCalls) != len(wantRanges) {
		seen := make([]string, 0, len(blameCalls))
		for _, call := range blameCalls {
			seen = append(seen, blameTargetPath(call.args))
		}
		t.Fatalf("blame calls = %d (%v), want %d", len(blameCalls), seen, len(wantRanges))
	}
	seenPaths := make(map[string]int)
	for _, call := range blameCalls {
		path := blameTargetPath(call.args)
		seenPaths[path]++
		want, ok := wantRanges[path]
		if !ok {
			t.Errorf("unexpected blame call for %q: %q", path, call.args)
			continue
		}
		if seenPaths[path] > 1 {
			t.Errorf("blame ran %d times for %q, want once", seenPaths[path], path)
		}
		for _, wantArg := range []string{"blame", "-w", "--porcelain", writerB} {
			if !hasArg(call.args, wantArg) {
				t.Errorf("blame args %q missing %q", call.args, wantArg)
			}
		}
		var gotRanges []string
		for i := 0; i+1 < len(call.args); i++ {
			if call.args[i] == "-L" {
				gotRanges = append(gotRanges, call.args[i+1])
			}
		}
		if !reflect.DeepEqual(gotRanges, want) {
			t.Errorf("blame %q ranges = %v, want %v", path, gotRanges, want)
		}
		envValues := sizeEnvMap(call.env)
		if got := envValues["GIT_EXTERNAL_DIFF"]; len(got) != 1 || got[0] != "" {
			t.Errorf("blame env GIT_EXTERNAL_DIFF = %q, want empty", got)
		}
		if got := envValues["GIT_CONFIG_GLOBAL"]; len(got) != 1 || got[0] != os.DevNull {
			t.Errorf("blame env GIT_CONFIG_GLOBAL = %q, want %s", got, os.DevNull)
		}
		if got := envValues["GIT_CONFIG_NOSYSTEM"]; len(got) != 1 || got[0] != "1" {
			t.Errorf("blame env GIT_CONFIG_NOSYSTEM = %q, want 1", got)
		}
	}
	for path := range wantRanges {
		if seenPaths[path] != 1 {
			t.Errorf("blame calls for %q = %d, want 1", path, seenPaths[path])
		}
	}
}

func blameTargetPath(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--" {
			return args[i+1]
		}
	}
	return ""
}

// TestBlameHostileConfigReadOnly checks that user diff, textconv, rename and
// blame configuration do not change results and the clone is unchanged.
func TestBlameHostileConfigReadOnly(t *testing.T) {
	repo, clone := blameNewClone(t)
	ctx := context.Background()
	runner := New(Options{})
	baseCommit := repo.Commit(clone, map[string]string{
		".gitattributes": "*.txt diff=evil\n",
		"code.txt": blameFile(
			"c01", "c02", "c03", "c04", "c05",
			"c06", "c07", "c08", "c09", "c10",
		),
		"moved.txt": blameFile(
			"m01", "m02", "m03", "m04", "m05",
			"m06", "m07", "m08", "m09", "m10",
		),
		"gone.txt": blameFile("g1", "g2", "g3", "g4", "g5"),
		"bin.dat":  string([]byte{0x00, 0x01, 0x02, 0x03}),
	})
	writerB := repo.Commit(clone, map[string]string{
		"code.txt": blameFile(
			"c01", "B02", "c03", "c04", "c05",
			"c06", "c07", "c08", "c09", "c10",
		),
		"moved.txt": blameFile(
			"m01", "B02", "m03", "m04", "m05",
			"m06", "m07", "m08", "m09", "m10",
		),
		"gone.txt": blameFile("g1", "g2", "B3", "g4", "g5"),
	})
	if _, err := repo.Git(clone, "mv", "moved.txt", "renamed.txt"); err != nil {
		t.Fatalf("mv: %v", err)
	}
	if _, err := repo.Git(clone, "rm", "-q", "gone.txt"); err != nil {
		t.Fatalf("rm: %v", err)
	}
	target := repo.Commit(clone, map[string]string{
		"code.txt": blameFile(
			"c01", "D02", "c03", "c04", "c05",
			"c06", "c07", "D08", "c09", "c10",
		),
		"renamed.txt": blameFile(
			"m01", "D02", "m03", "m04", "D05",
			"m06", "m07", "m08", "m09", "m10",
		),
		"bin.dat": string([]byte{0x00, 0x01, 0x02, 0x03, 0x04}),
		"new.txt": blameFile("n1", "n2"),
	})
	want := map[string]int{
		writerB:    3,
		baseCommit: 6,
	}

	beforeClean := blameSnapshotTree(t, clone)
	clean, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("clean Blame: %v", err)
	}
	blameCheckResult(t, "clean Blame", clean, want)
	if after := blameSnapshotTree(t, clone); !reflect.DeepEqual(beforeClean, after) {
		t.Errorf("clean Blame changed the clone")
	}

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "ran")
	script := "#!/bin/sh\nprintf ran >> " + shellQuote(marker) + "\nexit 0\n"
	extScript := writeScript(t, hostileDir, "ext.sh", script)
	textconvScript := writeScript(t, hostileDir, "textconv.sh", script)
	hostileAttrText := "*.txt binary\n*.bin binary\n*.txt diff=evil\n"
	hostileAttrs := filepath.Join(hostileDir, "attributes")
	if err = os.WriteFile(hostileAttrs, []byte(hostileAttrText), 0o600); err != nil {
		t.Fatalf("write hostile attributes: %v", err)
	}
	ignoreRevs := filepath.Join(hostileDir, "ignore-revs")
	if err = os.WriteFile(ignoreRevs, []byte(writerB+"\n"), 0o600); err != nil {
		t.Fatalf("write ignore-revs: %v", err)
	}
	missingOrder := filepath.Join(hostileDir, "missing-order-file")
	for _, config := range [][2]string{
		{"core.attributesFile", hostileAttrs},
		{"core.bigFileThreshold", "1"},
		{"diff.external", extScript},
		{"diff.evil.command", extScript},
		{"diff.evil.textconv", textconvScript},
		{"diff.evil.binary", "true"},
		{"diff.renames", "false"},
		{"diff.noprefix", "true"},
		{"diff.mnemonicPrefix", "true"},
		{"diff.algorithm", "patience"},
		{"diff.renameLimit", "1"},
		{"diff.orderFile", missingOrder},
		{"blame.ignoreRevsFile", ignoreRevs},
		{"blame.date", "iso"},
		{"color.ui", "always"},
		{"user.name", "Hostile User"},
	} {
		if _, err = repo.Git(clone, "config", config[0], config[1]); err != nil {
			t.Fatalf("config %s: %v", config[0], err)
		}
	}
	globalPath := os.Getenv("GIT_CONFIG_GLOBAL")
	globalData, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatalf("read global git config: %v", err)
	}
	hostileGlobal := filepath.Join(hostileDir, "gitconfig")
	var globalConfig strings.Builder
	globalConfig.Write(globalData)
	fmt.Fprintf(&globalConfig, "[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", stringQuote(hostileAttrs))
	fmt.Fprintf(&globalConfig, "[diff]\n\texternal = %s\n\trenames = false\n\tnoprefix = true\n\tmnemonicPrefix = true\n\talgorithm = histogram\n\trenameLimit = 1\n\torderFile = %s\n", stringQuote(extScript), stringQuote(missingOrder))
	fmt.Fprintf(&globalConfig, "[diff \"evil\"]\n\tcommand = %s\n\ttextconv = %s\n\tbinary = true\n", stringQuote(extScript), stringQuote(textconvScript))
	fmt.Fprintf(&globalConfig, "[blame]\n\tignoreRevsFile = %s\n\tdate = iso\n", stringQuote(ignoreRevs))
	if err = os.WriteFile(hostileGlobal, []byte(globalConfig.String()), 0o600); err != nil {
		t.Fatalf("write hostile global git config: %v", err)
	}
	hostileSystem := filepath.Join(hostileDir, "system-config")
	if err = os.WriteFile(hostileSystem, []byte(fmt.Sprintf("[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", stringQuote(hostileAttrs))), 0o600); err != nil {
		t.Fatalf("write hostile system config: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGlobal)
	t.Setenv("GIT_CONFIG_SYSTEM", hostileSystem)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")
	t.Setenv("GIT_EXTERNAL_DIFF", extScript)
	t.Setenv("GIT_DIFF_OPTS", "--unified=5")

	xdgAttrs := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
	originalXDG, err := os.ReadFile(xdgAttrs)
	if err != nil {
		t.Fatalf("read global attributes: %v", err)
	}
	t.Cleanup(func() {
		if restoreErr := os.WriteFile(xdgAttrs, originalXDG, 0o600); restoreErr != nil {
			t.Errorf("restore global attributes: %v", restoreErr)
		}
	})
	if err = os.WriteFile(xdgAttrs, []byte(hostileAttrText), 0o600); err != nil {
		t.Fatalf("write hostile global attributes: %v", err)
	}
	repo.Edit(clone, func() {
		if err = os.WriteFile(filepath.Join(clone, ".gitattributes"), []byte("* binary\n"), 0o600); err != nil {
			t.Fatalf("modify worktree .gitattributes: %v", err)
		}
		infoDir := filepath.Join(clone, ".git", "info")
		if err = os.MkdirAll(infoDir, 0o700); err != nil {
			t.Fatalf("create info dir: %v", err)
		}
		if err = os.WriteFile(filepath.Join(infoDir, "attributes"), []byte("*.txt binary\n"), 0o600); err != nil {
			t.Fatalf("write info attributes: %v", err)
		}
	})

	beforeHostile := blameSnapshotTree(t, clone)
	hostile, err := runner.Blame(ctx, clone, nil, target)
	if err != nil {
		t.Fatalf("hostile Blame: %v", err)
	}
	if !reflect.DeepEqual(hostile, clean) {
		t.Errorf("hostile Blame = %+v, want clean %+v", hostile, clean)
	}
	blameCheckResult(t, "hostile Blame", hostile, want)
	if pathExists(marker) {
		t.Errorf("external diff or textconv program ran; marker %s exists", marker)
	}
	if after := blameSnapshotTree(t, clone); !reflect.DeepEqual(beforeHostile, after) {
		t.Errorf("hostile Blame changed the clone")
	}
}

func stringQuote(value string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), `"`, `\"`) + `"`
}

// TestBlameSHA256 checks parent lookup and blame IDs in a SHA-256 repository.
func TestBlameSHA256(t *testing.T) {
	sandbox.Setup(t)
	ctx := context.Background()
	runner := New(Options{})
	dir := t.TempDir()
	commitsGitEdge(t, dir, nil, "init", "-q", "-b", "main", "--object-format=sha256")
	commitsGitEdge(t, dir, nil, "config", "user.name", "Devflow Test")
	commitsGitEdge(t, dir, nil, "config", "user.email", "test@devflow.invalid")
	base := blamePlainCommit(t, dir, "base", map[string]string{
		"file.txt": blameFile("x1", "x2", "x3", "x4", "x5"),
	})
	target := blamePlainCommit(t, dir, "change", map[string]string{
		"file.txt": blameFile("x1", "X2", "x3"),
	})
	if len(base) != 64 || len(target) != 64 {
		t.Fatalf("SHA-256 commit lengths = %d/%d, want 64", len(base), len(target))
	}
	parents, err := runner.Parents(ctx, dir, nil, target)
	if err != nil {
		t.Fatalf("Parents: %v", err)
	}
	if !reflect.DeepEqual(parents, []string{base}) {
		t.Errorf("Parents = %v, want [%s]", parents, base)
	}
	got, err := runner.Blame(ctx, dir, nil, target[:12])
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	blameCheckResult(t, "Blame", got, map[string]int{base: 3})
}
