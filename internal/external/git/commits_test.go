package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func commitsRepo(t *testing.T, repo *sandbox.Repo, dir string, args ...string) string {
	t.Helper()
	out, err := repo.Git(dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return strings.TrimSpace(out)
}

func commitsGitEdge(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String()
}

func commitsRepoGit(t *testing.T, repo *sandbox.Repo, clone string, stdin []byte, args ...string) string {
	t.Helper()
	var out string
	repo.Edit(clone, func() {
		out = commitsGitEdge(t, clone, stdin, args...)
	})
	return out
}

func commitsRawCommit(t *testing.T, repo *sandbox.Repo, clone, parent, author, encoding string, message []byte) string {
	t.Helper()
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")
	var b bytes.Buffer
	fmt.Fprintf(&b, "tree %s\n", tree)
	if parent != "" {
		fmt.Fprintf(&b, "parent %s\n", parent)
	}
	fmt.Fprintf(&b, "author %s 1767225600 +0000\n", author)
	fmt.Fprintf(&b, "committer %s 1767225600 +0000\n", author)
	if encoding != "" {
		fmt.Fprintf(&b, "encoding %s\n", encoding)
	}
	b.WriteByte('\n')
	b.Write(message)
	path := filepath.Join(t.TempDir(), "raw-commit")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatalf("write raw commit: %v", err)
	}
	hash, err := repo.Git(clone, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash raw commit: %v", err)
	}
	return strings.TrimSpace(hash)
}

func commitsHashObject(t *testing.T, dir, content string, write bool) string {
	t.Helper()
	args := []string{"hash-object", "-t", "commit", "--stdin"}
	if write {
		args = []string{"hash-object", "-t", "commit", "-w", "--stdin"}
	}
	return strings.TrimSpace(commitsGitEdge(t, dir, []byte(content), args...))
}

func commitsCommitterAt(t *testing.T, repo *sandbox.Repo, clone, sha string) time.Time {
	t.Helper()
	out := commitsRepo(t, repo, clone, "-c", "log.showSignature=false", "-c", "color.ui=false", "show", "-s", "--format=%cI", sha)
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("parse committer date %q for %s: %v", out, sha, err)
	}
	return at
}

func commitsDatedCommit(t *testing.T, repo *sandbox.Repo, clone string, parents []string, authorTS, committerTS int64, committerZone string) string {
	t.Helper()
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")
	var b bytes.Buffer
	fmt.Fprintf(&b, "tree %s\n", tree)
	for _, parent := range parents {
		fmt.Fprintf(&b, "parent %s\n", parent)
	}
	fmt.Fprintf(&b, "author Dated <dated@example.com> %d +0000\n", authorTS)
	fmt.Fprintf(&b, "committer Dated <dated@example.com> %d %s\n\n", committerTS, committerZone)
	b.WriteString("dated commit\n")
	path := filepath.Join(t.TempDir(), "dated-commit")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatalf("write dated commit: %v", err)
	}
	out, err := repo.Git(clone, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash dated commit: %v", err)
	}
	return strings.TrimSpace(out)
}

func commitsFastImport(t *testing.T, repo *sandbox.Repo, clone, ref string, n int) []string {
	t.Helper()
	var stream bytes.Buffer
	for i := 0; i < n; i++ {
		msg := fmt.Sprintf("commit %d", i)
		file := fmt.Sprintf("%d", i)
		ts := int64(1767225600 + i)
		fmt.Fprintf(&stream, "commit refs/heads/%s\n", ref)
		fmt.Fprintf(&stream, "author Fast Author <fast@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "committer Fast Author <fast@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(msg), msg)
		stream.WriteString("M 644 inline f\n")
		fmt.Fprintf(&stream, "data %d\n%s\n", len(file), file)
	}
	commitsRepoGit(t, repo, clone, stream.Bytes(), "fast-import", "--quiet")
	out := commitsRepo(t, repo, clone, "rev-list", "--reverse", "refs/heads/"+ref)
	hashes := strings.Fields(out)
	if len(hashes) != n {
		t.Fatalf("fast-import created %d commits, want %d", len(hashes), n)
	}
	return hashes
}

func commitsWantStrings(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s[%d] = %q, want %q (full result %v)", label, i, got[i], want[i], got)
		}
	}
}

// TestExistsResolvesCommitSpellings checks full, short, uppercase, branch-like,
// tree, missing and empty inputs to Exists.
func TestExistsResolvesCommitSpellings(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/exists")
	clone := repo.Path()
	base := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	c2 := repo.Commit(clone, map[string]string{"two.txt": "2\n"})
	c3 := repo.Commit(clone, map[string]string{"three.txt": "3\n"})
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")

	branchName := c2[:7]
	if strings.HasPrefix(base, branchName) {
		t.Fatalf("test precondition: base %s starts with %s", base, branchName)
	}
	commitsRepo(t, repo, clone, "branch", branchName, base)
	missing := strings.Repeat("0", 40)

	r := New(Options{})
	ctx := context.Background()
	shas := []string{
		c3,
		c3[:7],
		strings.ToUpper(c3),
		strings.ToUpper(c3[:7]),
		c2,
		tree,
		branchName,
		missing,
	}
	found, err := r.Exists(ctx, clone, nil, shas)
	if err != nil {
		t.Fatalf("Exists: %v", err)
	}
	want := map[string]string{
		c3:                      c3,
		c3[:7]:                  c3,
		strings.ToUpper(c3):     c3,
		strings.ToUpper(c3[:7]): c3,
		c2:                      c2,
	}
	if len(found) != len(want) {
		t.Fatalf("Exists returned %v, want %v", found, want)
	}
	for input, full := range want {
		if got := found[input]; got != full {
			t.Errorf("Exists[%q] = %q, want %q", input, got, full)
		}
	}
	for _, absent := range []string{tree, branchName, missing} {
		if _, ok := found[absent]; ok {
			t.Errorf("Exists[%q] present, want absent", absent)
		}
	}

	empty, err := r.Exists(ctx, clone, nil, nil)
	if err != nil || len(empty) != 0 {
		t.Errorf("Exists(empty) = %v, %v; want empty map, nil", empty, err)
	}
}

// TestResolveCommitReportsCommitterDate checks full, abbreviated and uppercase
// spellings, merge commits using committer date rather than author date,
// alternates, missing and non-commit inputs, user configuration and unreadable
// committer dates.
func TestResolveCommitReportsCommitterDate(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/resolve-commit")
	clone := repo.Path()
	initial := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	child := repo.Commit(clone, map[string]string{"second.txt": "2\n"})
	merge := commitsDatedCommit(t, repo, clone, []string{initial, child}, 1767225600, 1767312000, "+0530")
	initialAt := commitsCommitterAt(t, repo, clone, initial)
	childAt := commitsCommitterAt(t, repo, clone, child)
	mergeAt := time.Unix(1767312000, 0).UTC()
	if got := commitsCommitterAt(t, repo, clone, merge); !got.Equal(mergeAt) {
		t.Fatalf("merge commit date = %v, want %v", got, mergeAt)
	}
	if mergeAt.Equal(time.Unix(1767225600, 0).UTC()) {
		t.Fatal("test precondition: author and committer dates must differ")
	}

	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")
	missing := strings.Repeat("a", 40)
	r := New(Options{})
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		sha  string
		want string
		at   time.Time
	}{
		{"initial full", initial, initial, initialAt},
		{"initial short", initial[:7], initial, initialAt},
		{"initial upper short", strings.ToUpper(initial[:7]), initial, initialAt},
		{"child full", child, child, childAt},
		{"merge full", merge, merge, mergeAt},
		{"merge short", merge[:7], merge, mergeAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := r.ResolveCommit(ctx, clone, nil, tc.sha)
			if err != nil || !ok {
				t.Fatalf("ResolveCommit(%s) = %+v, %v, %v; want found", tc.sha, got, ok, err)
			}
			if got.Commit != tc.want || !got.At.Equal(tc.at) {
				t.Fatalf("ResolveCommit(%s) = %+v, want %s at %v", tc.sha, got, tc.want, tc.at)
			}
		})
	}
	for _, sha := range []string{missing, tree} {
		if got, ok, err := r.ResolveCommit(ctx, clone, nil, sha); err != nil || ok || got != (ResolvedCommit{}) {
			t.Errorf("ResolveCommit(%s) = %+v, %v, %v; want not found", sha, got, ok, err)
		}
	}

	other := repo.Clone("resolve-commit/other")
	alternate := repo.Commit(other, map[string]string{"alternate.txt": "a\n"})
	alternateAt := commitsCommitterAt(t, repo, other, alternate)
	got, ok, err := r.ResolveCommit(ctx, clone, []string{other}, alternate[:7])
	if err != nil || !ok || got.Commit != alternate || !got.At.Equal(alternateAt) {
		t.Errorf("ResolveCommit alternate = %+v, %v, %v; want %s at %v", got, ok, err, alternate, alternateAt)
	}

	globalConfig := filepath.Join(t.TempDir(), "gitconfig")
	if writeErr := os.WriteFile(globalConfig, []byte("[log]\n\tshowSignature = true\n\tdate = relative\n\tdecorate = full\n[color]\n\tui = always\n[format]\n\tpretty = oneline\n[i18n]\n\tlogOutputEncoding = GBK\n[core]\n\tabbrev = 4\n"), 0o600); writeErr != nil {
		t.Fatalf("write global config: %v", writeErr)
	}
	for _, kv := range [][2]string{
		{"log.showSignature", "true"},
		{"log.date", "relative"},
		{"log.decorate", "full"},
		{"color.ui", "always"},
		{"format.pretty", "oneline"},
		{"i18n.logOutputEncoding", "GBK"},
		{"core.abbrev", "4"},
	} {
		commitsRepo(t, repo, clone, "config", kv[0], kv[1])
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	got, ok, err = r.ResolveCommit(ctx, clone, nil, merge[:7])
	if err != nil || !ok || got.Commit != merge || !got.At.Equal(mergeAt) {
		t.Errorf("ResolveCommit with user config = %+v, %v, %v; want %s at %v", got, ok, err, merge, mergeAt)
	}

	for _, body := range []string{
		fmt.Sprintf("tree %s\nauthor Dated <dated@example.com> 1767225600 +0000\n\nno committer\n", tree),
		fmt.Sprintf("tree %s\ncommitter Dated <dated@example.com> never +0000\n\nbad timestamp\n", tree),
		fmt.Sprintf("tree %s\ncommitter Dated <dated@example.com> 1767225600 +05x0\n\nbad zone\n", tree),
	} {
		out := fmt.Sprintf("%s commit %d\n%s\n", child, len(body), body)
		got, ok, err = parseResolvedCommit([]byte(out), child[:7])
		if err != nil || !ok || got.Commit != child || !got.At.IsZero() {
			t.Errorf("parseResolvedCommit unreadable date = %+v, %v, %v; want %s with zero At", got, ok, err, child)
		}
	}
}

// TestResolveCommitIgnoresUserGitConfig checks ResolveCommit runs cat-file with
// global and system user git configuration disabled.
func TestResolveCommitIgnoresUserGitConfig(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/resolve-env")
	clone := repo.Path()
	initial := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	at := commitsCommitterAt(t, repo, clone, initial)
	userConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(userConfig, []byte("[user]\n\tname = Config User\n"), 0o600); err != nil {
		t.Fatalf("write user config: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", userConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	r := New(Options{Git: writeArgEnvLogWrapper(t, argsLog, envLog)})

	got, ok, err := r.ResolveCommit(context.Background(), clone, nil, initial[:7])
	if err != nil || !ok || got.Commit != initial || !got.At.Equal(at) {
		t.Fatalf("ResolveCommit = %+v, %v, %v; want %s at %v", got, ok, err, initial, at)
	}
	argsBlocks := readArgLog(t, argsLog)
	envBlocks := readLogBlocks(t, envLog)
	if len(argsBlocks) != len(envBlocks) {
		t.Fatalf("logged %d argument blocks and %d environment blocks, want equal", len(argsBlocks), len(envBlocks))
	}
	catIndex := -1
	for i, args := range argsBlocks {
		if hasArg(args, "cat-file") {
			if catIndex >= 0 {
				t.Fatalf("cat-file invoked more than once: %q", argsBlocks)
			}
			catIndex = i
		}
	}
	if catIndex < 0 {
		t.Fatalf("no cat-file invocation in %q", argsBlocks)
	}
	values := make(map[string][]string)
	for _, entry := range envBlocks[catIndex] {
		name, value, found := strings.Cut(entry, "=")
		if found {
			values[name] = append(values[name], value)
		}
	}
	for name, want := range map[string]string{
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
	} {
		got := values[name]
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q in cat-file environment, want exactly [%q]", name, got, want)
		}
	}
}

// TestExistsRevListAncestorAlternates checks commits visible only through
// alternates, quoted paths containing colons and spaces, and unreadable
// alternates.
func TestExistsRevListAncestorAlternates(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/alternates")
	main := repo.Path()
	base := commitsRepo(t, repo, main, "rev-parse", "HEAD")
	other := repo.Clone(filepath.Join(t.TempDir(), "alt clone: with colon"))
	altCommit := repo.Commit(other, map[string]string{"alt.txt": "a\n"})

	r := New(Options{})
	ctx := context.Background()

	found, err := r.Exists(ctx, main, nil, []string{altCommit})
	if err != nil || len(found) != 0 {
		t.Errorf("Exists without alternate = %v, %v; want empty, nil", found, err)
	}
	found, err = r.Exists(ctx, main, []string{other}, []string{altCommit, altCommit[:7]})
	if err != nil {
		t.Fatalf("Exists with alternate: %v", err)
	}
	if found[altCommit] != altCommit || found[altCommit[:7]] != altCommit || len(found) != 2 {
		t.Errorf("Exists with alternate = %v, want both spellings mapped to %s", found, altCommit)
	}

	rev, err := r.RevList(ctx, main, []string{other}, []string{altCommit}, nil)
	if err != nil {
		t.Fatalf("RevList with alternate: %v", err)
	}
	commitsWantStrings(t, "RevList with alternate", rev, []string{altCommit, base})

	for _, tc := range []struct {
		name       string
		ancestor   string
		descendant string
		want       bool
	}{
		{"ancestor", base, altCommit, true},
		{"descendant", altCommit, base, false},
		{"same", altCommit, altCommit, true},
	} {
		got, err := r.IsAncestor(ctx, main, []string{other}, tc.ancestor, tc.descendant)
		if err != nil || got != tc.want {
			t.Errorf("IsAncestor(%s) = %v, %v; want %v, nil", tc.name, got, err, tc.want)
		}
	}

	ceilingBase := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", ceilingBase)
	file := filepath.Join(ceilingBase, "not-a-repo")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	emptyDir := filepath.Join(ceilingBase, "empty")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatalf("create empty dir: %v", err)
	}
	badAlternates := map[string]string{
		"missing":   filepath.Join(ceilingBase, "missing"),
		"file":      file,
		"empty dir": emptyDir,
	}
	for name, bad := range badAlternates {
		if _, err := r.Exists(ctx, main, []string{bad}, []string{altCommit}); !errors.Is(err, ErrNotRepo) {
			t.Errorf("Exists(%s alternate) error = %v, want ErrNotRepo", name, err)
		} else if !startsInEnglish(err.Error()) {
			t.Errorf("Exists(%s alternate) error = %q, want an English start", name, err.Error())
		}
		if _, err := r.RevList(ctx, main, []string{bad}, []string{altCommit}, nil); !errors.Is(err, ErrNotRepo) {
			t.Errorf("RevList(%s alternate) error = %v, want ErrNotRepo", name, err)
		}
		if _, err := r.IsAncestor(ctx, main, []string{bad}, base, altCommit); !errors.Is(err, ErrNotRepo) {
			t.Errorf("IsAncestor(%s alternate) error = %v, want ErrNotRepo", name, err)
		}
	}
	missing := badAlternates["missing"]
	if _, err := r.Exists(ctx, main, []string{other, missing}, []string{altCommit}); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Exists(valid plus missing alternate) error = %v, want ErrNotRepo", err)
	}
}

// TestRevListIncludeExclude checks RevList ordering, multiple includes and
// excludes, missing IDs, non-commit objects and empty include.
func TestRevListIncludeExclude(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/revlist")
	clone := repo.Path()
	base := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	c1 := repo.Commit(clone, map[string]string{"one.txt": "1\n"})
	c2 := repo.Commit(clone, map[string]string{"two.txt": "2\n"})
	commitsRepo(t, repo, clone, "checkout", "-q", "-b", "feature", base)
	c3 := repo.Commit(clone, map[string]string{"feature.txt": "f\n"})

	r := New(Options{})
	ctx := context.Background()
	cases := []struct {
		name    string
		include []string
		exclude []string
		want    []string
	}{
		{"all", []string{c2, c3}, nil, []string{c3, c2, c1, base}},
		{"exclude parent", []string{c2}, []string{c1}, []string{c2}},
		{"exclude both bases", []string{c2, c3}, []string{base, c1}, []string{c3, c2}},
		{"exclude shared base", []string{c2, c3}, []string{base}, []string{c3, c2, c1}},
		{"exclude descendant branch", []string{c2, c3}, []string{c3}, []string{c2, c1}},
		{"exclude one ancestor", []string{c2, c3}, []string{c1}, []string{c3, c2}},
		{"empty include", nil, []string{c1}, []string{}},
	}
	for _, tc := range cases {
		got, err := r.RevList(ctx, clone, nil, tc.include, tc.exclude)
		if err != nil {
			t.Fatalf("RevList(%s): %v", tc.name, err)
		}
		commitsWantStrings(t, "RevList("+tc.name+")", got, tc.want)
	}

	missing := strings.Repeat("f", 40)
	if _, err := r.RevList(ctx, clone, nil, []string{c2, missing}, nil); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("RevList missing include error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := r.RevList(ctx, clone, nil, []string{c2}, []string{missing}); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("RevList missing exclude error = %v, want ErrMissing naming %s", err, missing)
	}
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")
	if _, err := r.RevList(ctx, clone, nil, []string{tree}, nil); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), tree) {
		t.Errorf("RevList tree error = %v, want ErrMissing naming %s", err, tree)
	}

	marker := filepath.Join(t.TempDir(), "called")
	script := writeFakeGit(t, "#!/bin/sh\nprintf called > "+shellQuote(marker)+"\nexit 1\n")
	rf := New(Options{Git: script})
	got, err := rf.RevList(ctx, t.TempDir(), []string{filepath.Join(t.TempDir(), "missing")}, nil, []string{"abc"})
	if err != nil || len(got) != 0 {
		t.Errorf("RevList(empty include) = %v, %v; want empty, nil", got, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("git ran for empty include: stat marker = %v", err)
	}
}

// TestIsAncestorRelations checks ancestor, descendant, equal and sibling
// commits, missing IDs, tree objects and incomplete history.
func TestIsAncestorRelations(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/ancestor")
	clone := repo.Path()
	base := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	mid := repo.Commit(clone, map[string]string{"mid.txt": "m\n"})
	tip := repo.Commit(clone, map[string]string{"tip.txt": "t\n"})
	commitsRepo(t, repo, clone, "checkout", "-q", "-b", "side", base)
	side := repo.Commit(clone, map[string]string{"side.txt": "s\n"})
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")

	r := New(Options{})
	ctx := context.Background()
	cases := []struct {
		name       string
		ancestor   string
		descendant string
		want       bool
	}{
		{"ancestor", base, tip, true},
		{"reversed", tip, base, false},
		{"same", mid, mid, true},
		{"sibling", side, tip, false},
		{"abbreviated", base[:7], tip[:7], true},
	}
	for _, tc := range cases {
		got, err := r.IsAncestor(ctx, clone, nil, tc.ancestor, tc.descendant)
		if err != nil || got != tc.want {
			t.Errorf("IsAncestor(%s) = %v, %v; want %v, nil", tc.name, got, err, tc.want)
		}
	}

	missing := strings.Repeat("e", 40)
	if _, err := r.IsAncestor(ctx, clone, nil, missing, tip); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("IsAncestor missing ancestor error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := r.IsAncestor(ctx, clone, nil, base, missing); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("IsAncestor missing descendant error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := r.IsAncestor(ctx, clone, nil, tree, tip); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), tree) {
		t.Errorf("IsAncestor tree error = %v, want ErrMissing naming %s", err, tree)
	}

	broken := t.TempDir()
	commitsRepo(t, repo, broken, "init", "-q", "-b", "main")
	commitsRepo(t, repo, broken, "commit", "--allow-empty", "-q", "-m", "one")
	b1 := commitsRepo(t, repo, broken, "rev-parse", "HEAD")
	btree := commitsRepo(t, repo, broken, "rev-parse", "HEAD^{tree}")
	makeCommit := func(parent, msg string) string {
		return fmt.Sprintf("tree %s\nparent %s\nauthor Broken <broken@example.com> 1767225600 +0000\ncommitter Broken <broken@example.com> 1767225600 +0000\n\n%s\n", btree, parent, msg)
	}
	b2 := commitsHashObject(t, broken, makeCommit(b1, "two"), false)
	var b3 string
	repo.Edit(broken, func() {
		b3 = commitsHashObject(t, broken, makeCommit(b2, "three"), true)
	})
	got, err := r.IsAncestor(ctx, broken, nil, b1, b3)
	if got {
		t.Errorf("IsAncestor on incomplete history = true, want false")
	}
	if err == nil {
		t.Fatal("IsAncestor on incomplete history succeeded, want error")
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("IsAncestor on incomplete history error = %T %v, want *ExitError", err, err)
	} else if !strings.Contains(exitErr.Stderr, "error:") {
		t.Errorf("ExitError.Stderr = %q, want error line", exitErr.Stderr)
	}
	if errors.Is(err, ErrMissing) {
		t.Errorf("IsAncestor on incomplete history error = %v, must not be ErrMissing", err)
	}
}

// TestDescribeMessages checks message first lines, author names, encodings,
// duplicates, configuration interference and missing inputs.
func TestDescribeMessages(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/describe")
	clone := repo.Path()
	parent := commitsRepo(t, repo, clone, "rev-parse", "HEAD")

	gbkAuthor := string([]byte{0xd5, 0xc5, 0xc8, 0xfd})
	var gbkMessage []byte
	gbkMessage = append(gbkMessage, 0xd6, 0xd0, 0xce, 0xc4, 0xb1, 0xea, 0xcc, 0xe2)
	gbkMessage = append(gbkMessage, '\n')
	gbkMessage = append(gbkMessage, 0xb5, 0xda, 0xb6, 0xfe, 0xd0, 0xd0)
	gbkMessage = append(gbkMessage, '\n', '\n')
	gbkMessage = append(gbkMessage, 0xd5, 0xfd, 0xce, 0xc4)
	gbkMessage = append(gbkMessage, '\n')

	gbkCommit := commitsRawCommit(t, repo, clone, parent, gbkAuthor+" <z@example.com>", "GBK", gbkMessage)
	twoLine := commitsRawCommit(t, repo, clone, parent, "Alice <alice@example.com>", "", []byte("first line\nsecond line\n\nbody\n"))
	empty := commitsRawCommit(t, repo, clone, parent, "Empty Author <empty@example.com>", "", nil)
	badUTF8 := commitsRawCommit(t, repo, clone, parent, "Bad\xffAuthor <bad@example.com>", "", []byte("bad \xff title\nbody\n"))
	crlf := commitsRawCommit(t, repo, clone, parent, "CRLF Author <crlf@example.com>", "", []byte("crlf line\r\nsecond\r\n"))
	realAuthor := commitsRawCommit(t, repo, clone, parent, "Real Author <real@example.com>", "", []byte("mapped subject\n"))

	mailmapPath := filepath.Join(t.TempDir(), "mailmap")
	if err := os.WriteFile(mailmapPath, []byte("Real Author <real@example.com> Mapped <mapped@example.com>\n"), 0o600); err != nil {
		t.Fatalf("write mailmap: %v", err)
	}
	commitsRepo(t, repo, clone, "config", "log.mailmap", "true")
	commitsRepo(t, repo, clone, "config", "mailmap.file", mailmapPath)
	commitsRepo(t, repo, clone, "config", "log.showSignature", "true")
	commitsRepo(t, repo, clone, "config", "color.ui", "always")
	commitsRepo(t, repo, clone, "config", "i18n.logOutputEncoding", "GBK")

	r := New(Options{})
	ctx := context.Background()
	inputs := []string{
		gbkCommit,
		twoLine,
		twoLine[:7],
		strings.ToUpper(twoLine),
		strings.ToUpper(twoLine[:7]),
		empty,
		badUTF8,
		crlf,
		realAuthor,
		twoLine,
	}
	got, err := r.Describe(ctx, clone, inputs)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	want := []Commit{
		{Commit: gbkCommit, Subject: "\u4e2d\u6587\u6807\u9898", Author: "\u5f20\u4e09"},
		{Commit: twoLine, Subject: "first line", Author: "Alice"},
		{Commit: twoLine, Subject: "first line", Author: "Alice"},
		{Commit: twoLine, Subject: "first line", Author: "Alice"},
		{Commit: twoLine, Subject: "first line", Author: "Alice"},
		{Commit: empty, Subject: "", Author: "Empty Author"},
		{Commit: badUTF8, Subject: "bad � title", Author: "Bad�Author"},
		{Commit: crlf, Subject: "crlf line", Author: "CRLF Author"},
		{Commit: realAuthor, Subject: "mapped subject", Author: "Real Author"},
		{Commit: twoLine, Subject: "first line", Author: "Alice"},
	}
	if len(got) != len(want) {
		t.Fatalf("Describe returned %d commits, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Describe[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	missing := strings.Repeat("a", 40)
	if _, err := r.Describe(ctx, clone, []string{missing}); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("Describe missing error = %v, want ErrMissing naming %s", err, missing)
	}
	tree := commitsRepo(t, repo, clone, "rev-parse", "HEAD^{tree}")
	if _, err := r.Describe(ctx, clone, []string{tree}); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), tree) {
		t.Errorf("Describe tree error = %v, want ErrMissing naming %s", err, tree)
	}
	branchName := realAuthor[:7]
	if strings.HasPrefix(twoLine, branchName) {
		t.Fatalf("test precondition: twoLine %s starts with %s", twoLine, branchName)
	}
	commitsRepo(t, repo, clone, "branch", branchName, twoLine)
	if _, err := r.Describe(ctx, clone, []string{branchName}); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), branchName) {
		t.Errorf("Describe branch-like error = %v, want ErrMissing naming %s", err, branchName)
	}
	if emptyResult, err := r.Describe(ctx, clone, nil); err != nil || len(emptyResult) != 0 {
		t.Errorf("Describe(empty) = %v, %v; want empty, nil", emptyResult, err)
	}
}

// TestExistsRevListDescribeLargeHistory checks ambiguous short IDs and inputs
// with thousands of IDs.
func TestExistsRevListDescribeLargeHistory(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/large")
	clone := repo.Path()
	const n = 2200
	hashes := commitsFastImport(t, repo, clone, "imported", n)

	byPrefix := make(map[string][]string)
	for _, h := range hashes {
		byPrefix[h[:4]] = append(byPrefix[h[:4]], h)
	}
	var ambiguous, uniquePrefix string
	for p, hs := range byPrefix {
		if len(hs) > 1 && ambiguous == "" {
			ambiguous = p
		}
		if len(hs) == 1 && uniquePrefix == "" {
			uniquePrefix = p
		}
	}
	if ambiguous == "" {
		t.Fatal("no ambiguous 4-character prefix in imported history")
	}
	if uniquePrefix == "" {
		t.Fatal("no unique 4-character prefix in imported history")
	}

	r := New(Options{})
	ctx := context.Background()
	found, err := r.Exists(ctx, clone, nil, []string{ambiguous, uniquePrefix})
	if err != nil {
		t.Fatalf("Exists(ambiguous): %v", err)
	}
	if _, ok := found[ambiguous]; ok {
		t.Errorf("Exists[%q] = %q, want absent for ambiguous prefix", ambiguous, found[ambiguous])
	}
	wantUnique := byPrefix[uniquePrefix][0]
	if len(found) != 1 || found[uniquePrefix] != wantUnique {
		t.Errorf("Exists(unique prefix) = %v, want only %s", found, wantUnique)
	}

	if _, revErr := r.RevList(ctx, clone, nil, []string{ambiguous}, nil); !errors.Is(revErr, ErrMissing) {
		t.Errorf("RevList ambiguous error = %v, want ErrMissing", revErr)
	}
	if _, descErr := r.Describe(ctx, clone, []string{ambiguous}); !errors.Is(descErr, ErrMissing) {
		t.Errorf("Describe ambiguous error = %v, want ErrMissing", descErr)
	}
	if _, ancErr := r.IsAncestor(ctx, clone, nil, ambiguous, hashes[n-1]); !errors.Is(ancErr, ErrMissing) {
		t.Errorf("IsAncestor ambiguous error = %v, want ErrMissing", ancErr)
	}

	found, err = r.Exists(ctx, clone, nil, hashes)
	if err != nil {
		t.Fatalf("Exists(thousands): %v", err)
	}
	if len(found) != n {
		t.Fatalf("Exists(thousands) returned %d entries, want %d", len(found), n)
	}
	for _, h := range hashes {
		if found[h] != h {
			t.Errorf("Exists[%s] = %q, want %q", h, found[h], h)
		}
	}

	got, err := r.RevList(ctx, clone, nil, hashes, []string{hashes[0]})
	if err != nil {
		t.Fatalf("RevList(thousands include): %v", err)
	}
	wantRev := make([]string, 0, n-1)
	for i := n - 1; i >= 1; i-- {
		wantRev = append(wantRev, hashes[i])
	}
	commitsWantStrings(t, "RevList(thousands include)", got, wantRev)

	half := n / 2
	got, err = r.RevList(ctx, clone, nil, []string{hashes[n-1]}, hashes[:half])
	if err != nil {
		t.Fatalf("RevList(thousands exclude): %v", err)
	}
	wantRev = make([]string, 0, n-half)
	for i := n - 1; i >= half; i-- {
		wantRev = append(wantRev, hashes[i])
	}
	commitsWantStrings(t, "RevList(thousands exclude)", got, wantRev)

	described, err := r.Describe(ctx, clone, hashes)
	if err != nil {
		t.Fatalf("Describe(thousands): %v", err)
	}
	if len(described) != n {
		t.Fatalf("Describe(thousands) returned %d commits, want %d", len(described), n)
	}
	for i, h := range hashes {
		want := Commit{Commit: h, Subject: fmt.Sprintf("commit %d", i), Author: "Fast Author"}
		if described[i] != want {
			t.Fatalf("Describe(thousands)[%d] = %+v, want %+v", i, described[i], want)
		}
	}
}

// TestRejectNonHexAndEmptyInputs checks that non-hexadecimal IDs are rejected
// before git runs and that empty input lists do not run git.
func TestRejectNonHexAndEmptyInputs(t *testing.T) {
	_ = sandbox.Setup(t)
	marker := filepath.Join(t.TempDir(), "invoked")
	script := writeFakeGit(t, "#!/bin/sh\nprintf called > "+shellQuote(marker)+"\nexit 1\n")
	r := New(Options{Git: script})
	ctx := context.Background()
	dir := t.TempDir()
	badIDs := []string{"", "HEAD", "main", "--all", "-n1", "0x1234", "abcxyz", "^HEAD"}
	for _, id := range badIDs {
		if _, err := r.Exists(ctx, dir, nil, []string{id}); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("Exists(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.RevList(ctx, dir, nil, []string{id}, nil); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("RevList include(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.RevList(ctx, dir, nil, []string{"abcd"}, []string{id}); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("RevList exclude(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.IsAncestor(ctx, dir, nil, id, "abcd"); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("IsAncestor ancestor(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.IsAncestor(ctx, dir, nil, "abcd", id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("IsAncestor descendant(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.Describe(ctx, dir, []string{id}); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("Describe(%q) error = %v, want an English error", id, err)
		}
		if _, _, err := r.ResolveCommit(ctx, dir, nil, id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("ResolveCommit(%q) error = %v, want an English error", id, err)
		}
	}

	found, err := r.Exists(ctx, dir, nil, nil)
	if err != nil || len(found) != 0 {
		t.Errorf("Exists(empty) = %v, %v; want empty, nil", found, err)
	}
	rev, err := r.RevList(ctx, dir, nil, nil, []string{"abcd"})
	if err != nil || len(rev) != 0 {
		t.Errorf("RevList(empty include) = %v, %v; want empty, nil", rev, err)
	}
	described, err := r.Describe(ctx, dir, nil)
	if err != nil || len(described) != 0 {
		t.Errorf("Describe(empty) = %v, %v; want empty, nil", described, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("git was invoked for invalid or empty input: stat marker = %v", err)
	}
}

func commitsCommitAt(t *testing.T, dir, tree, parent, timestamp, message string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "commit-tree", tree, "-m", message)
	if parent != "" {
		cmd.Args = append(cmd.Args, "-p", parent)
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Skew",
		"GIT_AUTHOR_EMAIL=skew@example.com",
		"GIT_COMMITTER_NAME=Skew",
		"GIT_COMMITTER_EMAIL=skew@example.com",
		"GIT_AUTHOR_DATE=@"+timestamp+" +0000",
		"GIT_COMMITTER_DATE=@"+timestamp+" +0000",
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git commit-tree at %s: %v", timestamp, err)
	}
	return strings.TrimSpace(string(out))
}

// TestRevListCommitTimeSkew checks that include/exclude reachability is not
// affected when excluded history has earlier commit timestamps.
func TestRevListCommitTimeSkew(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	commitsGitEdge(t, dir, nil, "init", "-q", "-b", "main")
	tree := strings.TrimSpace(commitsGitEdge(t, dir, nil, "mktree"))

	r := commitsCommitAt(t, dir, tree, "", "1700000000", "R")
	q := commitsCommitAt(t, dir, tree, r, "1700000100", "Q")
	prev := q
	for i := 0; i < 10; i++ {
		ts := fmt.Sprintf("%d", 1000010+i)
		prev = commitsCommitAt(t, dir, tree, prev, ts, fmt.Sprintf("old %d", i))
	}
	e := commitsCommitAt(t, dir, tree, prev, "1700000500", "E")
	tt := commitsCommitAt(t, dir, tree, q, "1700000400", "T")

	runner := New(Options{})
	ctx := context.Background()
	ancestor, err := runner.IsAncestor(ctx, dir, nil, q, e)
	if err != nil || !ancestor {
		t.Fatalf("IsAncestor(Q, E) = %v, %v; want true, nil", ancestor, err)
	}
	got, err := runner.RevList(ctx, dir, nil, []string{q}, []string{e})
	if err != nil {
		t.Fatalf("RevList([Q], [E]): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("RevList([Q], [E]) = %v, want empty", got)
	}
	got, err = runner.RevList(ctx, dir, nil, []string{tt}, []string{e})
	if err != nil {
		t.Fatalf("RevList([T], [E]): %v", err)
	}
	commitsWantStrings(t, "RevList([T], [E])", got, []string{tt})
}

// TestRevListEmptyDifferenceRunsOneRevList checks that RevList runs a single
// rev-list when include is reachable from exclude.
func TestRevListEmptyDifferenceRunsOneRevList(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	commitsGitEdge(t, dir, nil, "init", "-q", "-b", "main")
	const n = 100
	var stream bytes.Buffer
	for i := 0; i < n; i++ {
		ts := int64(1767225600 + i)
		fmt.Fprintf(&stream, "commit refs/heads/main\n")
		fmt.Fprintf(&stream, "author Fast Author <fast@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "committer Fast Author <fast@example.com> %d +0000\n", ts)
		stream.WriteString("data 1\nx\n")
	}
	commitsGitEdge(t, dir, stream.Bytes(), "fast-import", "--quiet")
	root := strings.TrimSpace(commitsGitEdge(t, dir, nil, "rev-list", "--max-parents=0", "refs/heads/main"))
	tip := strings.TrimSpace(commitsGitEdge(t, dir, nil, "rev-parse", "refs/heads/main"))

	logPath := filepath.Join(t.TempDir(), "revlist.log")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	wrapper := writeFakeGit(t, "#!/bin/sh\nprintf 'BEGIN\\000' >> "+shellQuote(logPath)+"\nfor arg in \"$@\"; do printf '%s\\000' \"$arg\" >> "+shellQuote(logPath)+"; done\nexec "+shellQuote(realGit)+" \"$@\"\n")
	runner := New(Options{Git: wrapper})
	got, err := runner.RevList(context.Background(), dir, nil, []string{root}, []string{tip})
	if err != nil {
		t.Fatalf("RevList: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("RevList returned %d commits, want empty", len(got))
	}
	revListCalls := 0
	for _, args := range readArgLog(t, logPath) {
		if hasArg(args, "rev-list") {
			revListCalls++
		}
	}
	if revListCalls != 1 {
		t.Errorf("RevList ran %d rev-list commands, want 1", revListCalls)
	}
}

// TestGraftIgnored checks that info/grafts does not change ancestry or rev-list
// answers and does not produce a deprecation warning in errors.
func TestGraftIgnored(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, filepath.Dir(dir), "init", "-q", "-b", "main", dir)
	runGit(t, dir, "commit", "--allow-empty", "-q", "-m", "A")
	a := runGit(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "commit", "--allow-empty", "-q", "-m", "B")
	b := runGit(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "checkout", "-q", "--orphan", "unrelated")
	runGit(t, dir, "commit", "--allow-empty", "-q", "-m", "U")
	u := runGit(t, dir, "rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o700); err != nil {
		t.Fatalf("create info dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "grafts"), []byte(b+" "+u+"\n"), 0o600); err != nil {
		t.Fatalf("write grafts: %v", err)
	}

	runner := New(Options{})
	ctx := context.Background()
	if ok, err := runner.IsAncestor(ctx, dir, nil, a, b); err != nil || !ok {
		t.Errorf("IsAncestor(A, B) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := runner.IsAncestor(ctx, dir, nil, u, b); err != nil || ok {
		t.Errorf("IsAncestor(U, B) = %v, %v; want false, nil", ok, err)
	}
	got, err := runner.RevList(ctx, dir, nil, []string{b}, nil)
	if err != nil {
		t.Fatalf("RevList([B]): %v", err)
	}
	commitsWantStrings(t, "RevList([B])", got, []string{b, a})

	bad := strings.Repeat("0", 40) + "\n"
	_, err = runner.run(ctx, call{dir: dir, args: []string{"rev-list", "--stdin"}, stdin: []byte(bad)})
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("rev-list with bad object error = %v, want *ExitError", err)
	}
	if strings.Contains(strings.ToLower(exitErr.Stderr), "graft") {
		t.Errorf("stderr contains graft warning: %q", exitErr.Stderr)
	}
}

// TestCommitQueriesCanceledContext checks that canceled contexts win over
// missing paths and missing alternates.
func TestCommitQueriesCanceledContext(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "missing")
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	cancel(cause)
	runner := New(Options{})
	sha := strings.Repeat("a", 40)

	if _, err := runner.Exists(ctx, dir, nil, []string{sha}); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("Exists cancel error = %v, want cause wrapped", err)
	}
	if _, err := runner.RevList(ctx, dir, nil, []string{sha}, nil); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("RevList cancel error = %v, want cause wrapped", err)
	}
	if _, err := runner.IsAncestor(ctx, dir, nil, sha, sha); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("IsAncestor cancel error = %v, want cause wrapped", err)
	}
	if _, err := runner.Describe(ctx, dir, []string{sha}); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("Describe cancel error = %v, want cause wrapped", err)
	}
	if _, err := runner.objectDir(ctx, missing); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("objectDir cancel error = %v, want cause wrapped", err)
	}
}
