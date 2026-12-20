package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

type segmentFixture struct {
	root  string
	bare  string
	work  string
	clone string
	main  string
}

func newSegmentFixture(t *testing.T) *segmentFixture {
	t.Helper()
	_ = sandbox.Setup(t)
	return buildSegmentFixture(t)
}

func buildSegmentFixture(t *testing.T) *segmentFixture {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	runGit(t, root, "init", "--bare", "-q", "-b", "main", bare)
	work := filepath.Join(root, "work")
	runGit(t, root, "init", "-q", "-b", "main", work)
	runGit(t, work, "remote", "add", "origin", "file://"+filepath.ToSlash(bare))
	writeTestFile(t, filepath.Join(work, "README.md"), "one\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-q", "-m", "initial")
	runGit(t, work, "push", "-q", "origin", "main")
	clone := filepath.Join(root, "clone")
	runGit(t, root, "clone", "-q", "file://"+filepath.ToSlash(bare), clone)
	main := runGit(t, clone, "rev-parse", "HEAD")
	return &segmentFixture{root: root, bare: bare, work: work, clone: clone, main: main}
}

func segmentCommit(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		writeTestFile(t, filepath.Join(dir, filepath.FromSlash(name)), files[name])
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "change")
	return runGit(t, dir, "rev-parse", "HEAD")
}

func segmentHasCommit(t *testing.T, dir, sha string) bool {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "cat-file", "-e", sha+"^{commit}")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd.Run() == nil
}

func segmentRefs(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := runGit(t, dir, "for-each-ref", "--format=%(refname)%09%(symref)%09%(objectname)")
	refs := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			t.Fatalf("malformed for-each-ref line %q", line)
		}
		value := fields[2]
		if fields[1] != "" {
			value = "symref:" + fields[1]
		}
		refs[fields[0]] = value
	}
	return refs
}

func segmentCheckfetchArgs(t *testing.T, args []string) {
	t.Helper()
	for _, pair := range [][2]string{
		{"-c", "remote.origin.followRemoteHEAD=never"},
		{"-c", "fetch.bundleURI="},
		{"-c", "fetch.unpackLimit=" + fetchUnpackLimit},
	} {
		if !hasArgPair(args, pair[0], pair[1]) {
			t.Errorf("fetch args %q missing pair %q %q", args, pair[0], pair[1])
		}
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], "hook.") {
			t.Errorf("fetch args %q disable hooks on the command line, want GIT_CONFIG_COUNT", args)
		}
	}
	for _, flag := range []string{
		"--no-tags",
		"--no-recurse-submodules",
		"--no-write-fetch-head",
		"--no-auto-maintenance",
		"--no-write-commit-graph",
		"--no-prune",
		"--refmap=",
		"origin",
	} {
		if !hasArg(args, flag) {
			t.Errorf("fetch args %q missing %q", args, flag)
		}
	}
}

func segmentBlockingGit(t *testing.T, trigger, pidFile string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	body := "#!/bin/sh\n" +
		"found=0\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = " + shellQuote(trigger) + " ]; then found=1; fi\n" +
		"done\n" +
		"if [ \"$found\" = \"1\" ]; then\n" +
		"  sleep 30 &\n" +
		"  printf '%s\\n' \"$!\" > " + shellQuote(pidFile) + "\n" +
		"  wait\n" +
		"fi\n" +
		"exec " + shellQuote(realGit) + " \"$@\"\n"
	return writeScript(t, t.TempDir(), "blocking-git", body)
}

// TestCommitExists checks commit presence, non-commit and missing objects, git errors, retries and invalid input.
func TestCommitExists(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	sha := segmentCommit(t, dir, map[string]string{"a.txt": "one\n"})
	tree := runGit(t, dir, "rev-parse", "HEAD^{tree}")
	missing := strings.Repeat("0", 40)
	runGit(t, dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "missing-origin.git"))

	r := New(Options{})
	ctx := context.Background()
	for name, input := range map[string]string{
		"full":  sha,
		"short": sha[:7],
		"upper": strings.ToUpper(sha),
	} {
		got, err := r.CommitExists(ctx, dir, input)
		if err != nil || !got {
			t.Errorf("CommitExists(%s) = %v, %v; want true, nil", name, got, err)
		}
	}
	for name, input := range map[string]string{"missing": missing, "tree": tree} {
		got, err := r.CommitExists(ctx, dir, input)
		if err != nil || got {
			t.Errorf("CommitExists(%s) = %v, %v; want false, nil", name, got, err)
		}
	}

	if got, err := r.CommitExists(ctx, filepath.Join(t.TempDir(), "missing"), sha); !errors.Is(err, ErrNotRepo) || got {
		t.Errorf("CommitExists(non-repo) = %v, %v; want false, ErrNotRepo", got, err)
	}
	for _, input := range []string{"", "HEAD", "main", "--all", "0x1234", "abcxyz"} {
		_, err := r.CommitExists(ctx, dir, input)
		if err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("CommitExists(%q) error = %v, want an English validation error", input, err)
		}
		var exitErr *ExitError
		if errors.As(err, &exitErr) {
			t.Errorf("CommitExists(%q) error = %v, want validation error not *ExitError", input, err)
		}
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	cancel(cause)
	if got, err := r.CommitExists(ctx, filepath.Join(t.TempDir(), "missing"), sha); !errors.Is(err, cause) || got || errors.Is(err, ErrNotRepo) {
		t.Errorf("CommitExists(canceled) = %v, %v; want false, wrapped cause", got, err)
	}

	t.Run("corrupt object", func(t *testing.T) {
		corrupt := t.TempDir()
		runGit(t, corrupt, "init", "-q", "-b", "main")
		corruptSHA := segmentCommit(t, corrupt, map[string]string{"a.txt": "one\n"})
		objPath := filepath.Join(corrupt, ".git", "objects", corruptSHA[:2], corruptSHA[2:])
		if err := os.Chmod(objPath, 0o600); err != nil {
			t.Fatalf("chmod object %s: %v", objPath, err)
		}
		if err := os.WriteFile(objPath, []byte("corrupt object data"), 0o600); err != nil {
			t.Fatalf("corrupt object %s: %v", objPath, err)
		}
		got, err := New(Options{}).CommitExists(context.Background(), corrupt, corruptSHA)
		if got || err == nil {
			t.Errorf("CommitExists(corrupt) = %v, %v; want false and an error", got, err)
		}
	})
}

// TestFetchCommitsLocalPresentSkipsRemote checks that a local commit does not trigger any fetch.
func TestFetchCommitsLocalPresentSkipsRemote(t *testing.T) {
	f := newSegmentFixture(t)
	if err := os.Rename(f.bare, f.bare+"-away"); err != nil {
		t.Fatalf("move remote away: %v", err)
	}
	log := filepath.Join(t.TempDir(), "args.log")
	r := New(Options{Git: writeArgLogWrapper(t, log)})
	ctx := context.Background()
	if err := r.FetchCommits(ctx, f.clone, f.main); err != nil {
		t.Fatalf("FetchCommits(local commit): %v", err)
	}
	for _, args := range readArgLog(t, log) {
		if hasArg(args, "fetch") {
			t.Errorf("fetch ran although the commit was local: %q", args)
		}
	}
	got, err := r.CommitExists(ctx, f.clone, f.main)
	if err != nil || !got {
		t.Errorf("CommitExists(local) = %v, %v; want true, nil", got, err)
	}
	got, err = r.CommitExists(ctx, f.clone, strings.Repeat("a", 40))
	if err != nil || got {
		t.Errorf("CommitExists(missing) = %v, %v; want false, nil", got, err)
	}
}

// TestFetchCommitsFetchesSpecifiedCommit checks that missing base/head commits are fetched by SHA without moving refs.
func TestFetchCommitsFetchesSpecifiedCommit(t *testing.T) {
	f := newSegmentFixture(t)
	runGit(t, f.work, "checkout", "-q", "-b", "feature")
	head := segmentCommit(t, f.work, map[string]string{"feature.txt": "feature\n"})
	runGit(t, f.work, "push", "-q", "origin", "feature")
	runGit(t, f.work, "tag", "remote-tag", head)
	runGit(t, f.work, "push", "-q", "origin", "refs/tags/remote-tag")
	runGit(t, f.work, "checkout", "-q", "main")
	if segmentHasCommit(t, f.clone, head) {
		t.Fatalf("test precondition: clone already has %s", head)
	}
	runGit(t, f.clone, "branch", "local-other", f.main)
	refsBefore := segmentRefs(t, f.clone)

	log := filepath.Join(t.TempDir(), "args.log")
	r := New(Options{Git: writeArgLogWrapper(t, log)})
	ctx := context.Background()
	if err := r.FetchCommits(ctx, f.clone, f.main, head, head); err != nil {
		t.Fatalf("FetchCommits(head): %v", err)
	}
	if !segmentHasCommit(t, f.clone, head) {
		t.Errorf("clone lacks fetched head %s", head)
	}
	refsAfter := segmentRefs(t, f.clone)
	if !reflect.DeepEqual(refsBefore, refsAfter) {
		t.Errorf("refs changed after fetching commits by SHA:\nbefore=%v\nafter=%v", refsBefore, refsAfter)
	}
	for _, path := range []string{
		filepath.Join(f.clone, ".git", "FETCH_HEAD"),
		filepath.Join(f.clone, ".git", "objects", "info", "commit-graph"),
	} {
		if pathExists(path) {
			t.Errorf("%s exists after fetching commits by SHA, want absent", path)
		}
	}
	if _, err := runGitAllowFail(t, f.clone, "rev-parse", "--verify", "--quiet", "refs/tags/remote-tag"); err == nil {
		t.Errorf("remote tag was fetched")
	}

	fetches := 0
	for _, args := range readArgLog(t, log) {
		if !hasArg(args, "fetch") {
			continue
		}
		fetches++
		segmentCheckfetchArgs(t, args)
		if !hasArg(args, f.main) || !hasArg(args, head) {
			t.Errorf("fetch args %q missing requested commit IDs", args)
		}
		for _, arg := range args {
			if strings.Contains(arg, "refs/remotes/") || strings.Contains(arg, "refs/heads/") {
				t.Errorf("fetch args %q include a refspec, want commit IDs only", args)
			}
		}
	}
	if fetches != 1 {
		t.Errorf("fetch ran %d times, want 1", fetches)
	}
}

func runGitAllowFail(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// TestFetchCommitsFallbackFetchesHeads checks fallback to all heads, its security restrictions and that only remote-tracking refs change.
func TestFetchCommitsFallbackFetchesHeads(t *testing.T) {
	f := newSegmentFixture(t)
	runGit(t, f.work, "tag", "new-tag")
	runGit(t, f.work, "push", "-q", "origin", "refs/tags/new-tag")
	runGit(t, f.work, "checkout", "-q", "-b", "feature")
	head := segmentCommit(t, f.work, map[string]string{"feature.txt": "feature\n"})
	runGit(t, f.work, "push", "-q", "origin", "feature")
	runGit(t, f.work, "checkout", "-q", "main")
	newMain := segmentCommit(t, f.work, map[string]string{"main.txt": "main\n"})
	runGit(t, f.work, "push", "-q", "origin", "main")
	runGit(t, f.work, "branch", "bundle-extra", f.main)

	bundleFile := filepath.Join(t.TempDir(), "bundle.bundle")
	runGit(t, f.work, "bundle", "create", bundleFile, "--branches")
	bundleURI := "file://" + filepath.ToSlash(bundleFile)
	for _, kv := range [][2]string{
		{"fetch.prune", "true"},
		{"fetch.writeCommitGraph", "true"},
		{"fetch.bundleURI", bundleURI},
		{"remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/extra"},
	} {
		if _, err := runGitAllowFail(t, f.clone, "config", kv[0], kv[1]); err != nil {
			t.Fatalf("config %s: %v", kv[0], err)
		}
	}
	for _, kv := range [][2]string{
		// git 2.56 and later require a command for every configured hook event.
		{"hook.a=b.command", "true"},
		{"hook.a=b.event", "reference-transaction"},
		{"hook.simple.command", "true"},
		{"hook.simple.event", "reference-transaction"},
		{"hook.my.hook name.command", "true"},
		{"hook.my.hook name.event", "reference-transaction"},
	} {
		if _, err := runGitAllowFail(t, f.clone, "config", kv[0], kv[1]); err != nil {
			t.Fatalf("config %s: %v", kv[0], err)
		}
	}
	runGit(t, f.clone, "tag", "local-tag", f.main)
	runGit(t, f.clone, "branch", "local-other", f.main)
	readmeBefore, err := os.ReadFile(filepath.Join(f.clone, "README.md"))
	if err != nil {
		t.Fatalf("read README before: %v", err)
	}
	fetchHeadPath := filepath.Join(f.clone, ".git", "FETCH_HEAD")
	writeTestFile(t, fetchHeadPath, "sentinel\n")
	refsBefore := segmentRefs(t, f.clone)
	hookMarker := filepath.Join(t.TempDir(), "hook-ran")
	hooksDir := filepath.Join(f.clone, ".git", "hooks")
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("create hooks dir: %v", err)
	}
	hook := "#!/bin/sh\nprintf 'ran\\n' >> " + shellQuote(hookMarker) + "\n"
	if err := os.WriteFile(filepath.Join(hooksDir, "reference-transaction"), []byte(hook), 0o700); err != nil {
		t.Fatalf("write hook: %v", err)
	}

	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	r := New(Options{Git: writeArgEnvLogWrapper(t, argsLog, envLog)})
	ctx := context.Background()
	short := head[:7]
	if err := r.FetchCommits(ctx, f.clone, short); err != nil {
		t.Fatalf("FetchCommits(short head): %v", err)
	}
	if !segmentHasCommit(t, f.clone, head) {
		t.Errorf("clone lacks fetched head %s", head)
	}
	if got := runGit(t, f.clone, "rev-parse", "refs/remotes/origin/main"); got != newMain {
		t.Errorf("origin/main = %q, want %q", got, newMain)
	}
	if got := runGit(t, f.clone, "rev-parse", "refs/remotes/origin/feature"); got != head {
		t.Errorf("origin/feature = %q, want %q", got, head)
	}

	refsAfter := segmentRefs(t, f.clone)
	for name, value := range refsAfter {
		if before, ok := refsBefore[name]; ok && before == value {
			continue
		}
		if !strings.HasPrefix(name, "refs/remotes/origin/") {
			t.Errorf("ref %s changed from %q to %q, want unchanged", name, refsBefore[name], value)
		}
	}
	for name, value := range refsBefore {
		if strings.HasPrefix(name, "refs/remotes/origin/") {
			continue
		}
		if refsAfter[name] != value {
			t.Errorf("ref %s changed from %q to %q, want unchanged", name, value, refsAfter[name])
		}
	}
	if refsAfter["refs/heads/main"] != f.main {
		t.Errorf("local main = %q, want unchanged %q", refsAfter["refs/heads/main"], f.main)
	}
	if refsAfter["refs/heads/local-other"] != f.main {
		t.Errorf("local-other = %q, want unchanged %q", refsAfter["refs/heads/local-other"], f.main)
	}
	if refsAfter["refs/tags/local-tag"] != f.main {
		t.Errorf("local-tag = %q, want unchanged %q", refsAfter["refs/tags/local-tag"], f.main)
	}
	for _, ref := range []string{"refs/tags/new-tag", "refs/remotes/origin/extra", "refs/bundles/main", "refs/bundles/bundle-extra"} {
		if _, ok := refsAfter[ref]; ok {
			t.Errorf("unexpected ref %s exists after fetch", ref)
		}
	}
	for ref := range refsAfter {
		if strings.HasPrefix(ref, "refs/bundles/") {
			t.Errorf("unexpected bundle ref %s exists after fetch", ref)
		}
	}
	if headRef := runGit(t, f.clone, "symbolic-ref", "-q", "HEAD"); headRef != "refs/heads/main" {
		t.Errorf("HEAD = %q, want refs/heads/main", headRef)
	}
	if readmeAfter, err := os.ReadFile(filepath.Join(f.clone, "README.md")); err != nil || string(readmeAfter) != string(readmeBefore) {
		t.Errorf("worktree README changed: before=%q after=%q err=%v", readmeBefore, readmeAfter, err)
	}
	if status := runGit(t, f.clone, "status", "--porcelain"); status != "" {
		t.Errorf("worktree status after fetch = %q, want clean", status)
	}
	if data, err := os.ReadFile(fetchHeadPath); err != nil || string(data) != "sentinel\n" {
		t.Errorf("FETCH_HEAD = %q, %v; want unchanged sentinel", data, err)
	}
	if pathExists(hookMarker) {
		t.Errorf("configured hook ran during fetch")
	}
	for _, path := range []string{
		filepath.Join(f.clone, ".git", "objects", "info", "commit-graph"),
		filepath.Join(f.clone, ".git", "objects", "info", "commit-graphs"),
		filepath.Join(f.clone, ".git", "objects", "info", "commit-graphs", "chain"),
	} {
		if pathExists(path) {
			t.Errorf("%s exists after fetch, want absent", path)
		}
	}

	argsBlocks := readArgLog(t, argsLog)
	envBlocks := readLogBlocks(t, envLog)
	if len(argsBlocks) != len(envBlocks) {
		t.Fatalf("logged %d argument blocks and %d environment blocks, want equal", len(argsBlocks), len(envBlocks))
	}
	var fetchIndices []int
	for i, args := range argsBlocks {
		if hasArg(args, "fetch") {
			fetchIndices = append(fetchIndices, i)
			segmentCheckfetchArgs(t, args)
		}
	}
	if len(fetchIndices) != 2 {
		t.Fatalf("fetch ran %d times, want 2: %q", len(fetchIndices), argsBlocks)
	}
	if !hasArg(argsBlocks[fetchIndices[0]], short) {
		t.Errorf("first fetch args %q missing %q", argsBlocks[fetchIndices[0]], short)
	}
	fallbackArgs := argsBlocks[fetchIndices[1]]
	if !hasArg(fallbackArgs, "+refs/heads/*:refs/remotes/origin/*") {
		t.Errorf("fallback fetch args %q missing wildcard refspec", fallbackArgs)
	}
	envValues := make(map[string]string)
	for _, entry := range envBlocks[fetchIndices[1]] {
		if name, value, ok := strings.Cut(entry, "="); ok {
			envValues[name] = value
		}
	}
	for name, want := range map[string]string{
		"GIT_CONFIG_COUNT":   "3",
		"GIT_CONFIG_KEY_0":   "hook.a=b.enabled",
		"GIT_CONFIG_VALUE_0": "false",
		"GIT_CONFIG_KEY_1":   "hook.my.hook name.enabled",
		"GIT_CONFIG_VALUE_1": "false",
		"GIT_CONFIG_KEY_2":   "hook.simple.enabled",
		"GIT_CONFIG_VALUE_2": "false",
	} {
		if got := envValues[name]; got != want {
			t.Errorf("fallback fetch env %s = %q, want %q", name, got, want)
		}
	}
}

// TestFetchCommitsMissingAndUnreachable checks that missing or unreachable commits return errors and never report existence.
func TestFetchCommitsMissingAndUnreachable(t *testing.T) {
	f := newSegmentFixture(t)
	r := New(Options{})
	ctx := context.Background()
	missing1 := strings.Repeat("1", 40)
	missing2 := strings.Repeat("2", 40)
	err := r.FetchCommits(ctx, f.clone, missing1, missing2)
	if err == nil {
		t.Fatal("FetchCommits(missing) succeeded, want error")
	}
	if !errors.Is(err, ErrMissing) {
		t.Errorf("FetchCommits(missing) error = %v, want ErrMissing", err)
	}
	for _, sha := range []string{missing1, missing2} {
		got, existsErr := r.CommitExists(ctx, f.clone, sha)
		if existsErr != nil || got {
			t.Errorf("CommitExists(%s) = %v, %v; want false, nil", sha, got, existsErr)
		}
	}

	if renameErr := os.Rename(f.bare, f.bare+"-away"); renameErr != nil {
		t.Fatalf("move remote away: %v", renameErr)
	}
	missing3 := strings.Repeat("3", 40)
	if fetchErr := r.FetchCommits(ctx, f.clone, missing3); fetchErr == nil {
		t.Fatal("FetchCommits(unreachable origin) succeeded, want error")
	}
	got, err := r.CommitExists(ctx, f.clone, missing3)
	if err != nil || got {
		t.Errorf("CommitExists(%s) with unreachable origin = %v, %v; want false, nil", missing3, got, err)
	}
}

// TestFetchCommitsRejectsSymbolicRemoteRefs checks that a symbolic remote-tracking ref pointing outside refs/remotes/origin/ blocks the fallback fetch.
func TestFetchCommitsRejectsSymbolicRemoteRefs(t *testing.T) {
	f := newSegmentFixture(t)
	runGit(t, f.work, "checkout", "-q", "-b", "feature")
	head := segmentCommit(t, f.work, map[string]string{"feature.txt": "feature\n"})
	runGit(t, f.work, "push", "-q", "origin", "feature")
	runGit(t, f.work, "checkout", "-q", "main")
	if _, err := runGitAllowFail(t, f.clone, "symbolic-ref", "refs/remotes/origin/main", "refs/heads/main"); err != nil {
		t.Fatalf("set symbolic origin/main: %v", err)
	}
	log := filepath.Join(t.TempDir(), "args.log")
	r := New(Options{Git: writeArgLogWrapper(t, log)})
	err := r.FetchCommits(context.Background(), f.clone, head[:7])
	if err == nil || !strings.Contains(err.Error(), "symbolic ref") {
		t.Fatalf("FetchCommits with symbolic remote ref error = %v, want symbolic ref error", err)
	}
	fetches := 0
	for _, args := range readArgLog(t, log) {
		if hasArg(args, "fetch") {
			fetches++
			if hasArg(args, "+refs/heads/*:refs/remotes/origin/*") {
				t.Errorf("fallback fetch ran despite symbolic remote ref: %q", args)
			}
		}
	}
	if fetches != 1 {
		t.Errorf("fetch ran %d times, want 1", fetches)
	}
	if got := runGit(t, f.clone, "rev-parse", "refs/heads/main"); got != f.main {
		t.Errorf("local main = %q, want unchanged %q", got, f.main)
	}
}

// TestMergeCommits checks merge commit detection for linear, merge, equal, abbreviated and invalid ranges.
func TestMergeCommits(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	a := segmentCommit(t, dir, map[string]string{"a.txt": "a\n"})
	b := segmentCommit(t, dir, map[string]string{"b.txt": "b\n"})
	c := segmentCommit(t, dir, map[string]string{"c.txt": "c\n"})
	runGit(t, dir, "checkout", "-q", "-b", "side", b)
	d := segmentCommit(t, dir, map[string]string{"d.txt": "d\n"})
	runGit(t, dir, "checkout", "-q", "main")
	runGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	m := runGit(t, dir, "rev-parse", "HEAD")

	r := New(Options{})
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		base string
		head string
		want []string
	}{
		{"linear", a, c, []string{}},
		{"equal", c, c, []string{}},
		{"linear range", b, c, []string{}},
		{"merge", a, m, []string{m}},
		{"abbreviated", a[:7], m[:7], []string{m}},
		{"non-descendant range", c, d, []string{}},
	} {
		got, err := r.MergeCommits(ctx, dir, tc.base, tc.head)
		if err != nil {
			t.Fatalf("MergeCommits(%s): %v", tc.name, err)
		}
		if got == nil {
			t.Errorf("MergeCommits(%s) = nil, want non-nil slice", tc.name)
		}
		commitsWantStrings(t, "MergeCommits("+tc.name+")", got, tc.want)
	}

	missing := strings.Repeat("e", 40)
	for _, pair := range [][2]string{{a, missing}, {missing, m}} {
		_, err := r.MergeCommits(ctx, dir, pair[0], pair[1])
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
			t.Errorf("MergeCommits(%s, %s) error = %v, want ErrMissing naming %s", pair[0], pair[1], err, missing)
		}
	}
	if _, err := r.MergeCommits(ctx, dir, "HEAD", m); err == nil || !startsInEnglish(err.Error()) {
		t.Errorf("MergeCommits(non-hex) error = %v, want validation error", err)
	}
	subdir := filepath.Join(dir, "sub")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatalf("create subdir: %v", err)
	}
	if _, err := r.MergeCommits(ctx, subdir, a, m); !errors.Is(err, ErrNotRepo) {
		t.Errorf("MergeCommits(subdir) error = %v, want ErrNotRepo", err)
	}
	canceled, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	cancel(cause)
	if _, err := r.MergeCommits(canceled, subdir, a, m); !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
		t.Errorf("MergeCommits(canceled) error = %v, want wrapped cause", err)
	}
}

// TestDiffNames checks added, modified, renamed and deleted paths, names with spaces, empty diffs, errors and parsing.
func TestDiffNames(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	base := segmentCommit(t, dir, map[string]string{
		"keep.txt":                 "keep\n",
		"remove.txt":               "old\n",
		"old name.txt":             "rename me\n",
		"dir/file with spaces.txt": "space\n",
		"unchanged.txt":            "same\n",
	})
	writeTestFile(t, filepath.Join(dir, "keep.txt"), "changed\n")
	if err := os.Remove(filepath.Join(dir, "remove.txt")); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	runGit(t, dir, "mv", "old name.txt", "new name.txt")
	writeTestFile(t, filepath.Join(dir, "dir", "file with spaces.txt"), "space changed\n")
	writeTestFile(t, filepath.Join(dir, "added.txt"), "new\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "head")
	head := runGit(t, dir, "rev-parse", "HEAD")

	r := New(Options{})
	ctx := context.Background()
	want := []string{"added.txt", "dir/file with spaces.txt", "keep.txt", "new name.txt", "remove.txt"}
	got, err := r.DiffNames(ctx, dir, base, head)
	if err != nil {
		t.Fatalf("DiffNames: %v", err)
	}
	commitsWantStrings(t, "DiffNames", got, want)
	got, err = r.DiffNames(ctx, dir, base[:7], head[:7])
	if err != nil {
		t.Fatalf("DiffNames(abbreviated): %v", err)
	}
	commitsWantStrings(t, "DiffNames(abbreviated)", got, want)

	got, err = r.DiffNames(ctx, dir, head, head)
	if err != nil {
		t.Fatalf("DiffNames(same revision): %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("DiffNames(same revision) = %#v, want empty non-nil slice", got)
	}

	missing := strings.Repeat("f", 40)
	got, err = r.DiffNames(ctx, dir, base, missing)
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("DiffNames(missing head) error = %v, want ErrMissing naming %s", err, missing)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("DiffNames(missing head) = %#v, want empty non-nil slice", got)
	}
	for _, pair := range [][2]string{{"", head}, {base, ""}} {
		got, err = r.DiffNames(ctx, dir, pair[0], pair[1])
		if err == nil || got == nil || len(got) != 0 {
			t.Errorf("DiffNames(%q, %q) = %#v, %v; want empty non-nil slice and error", pair[0], pair[1], got, err)
		}
	}

	parsed := parseDiffNames([]byte("a b.txt\r\n\r\n  \n c \n"))
	commitsWantStrings(t, "parseDiffNames", parsed, []string{"a b.txt", " c "})
	for _, name := range []string{"empty input"} {
		if empty := parseDiffNames(nil); empty == nil || len(empty) != 0 {
			t.Errorf("parseDiffNames(%s) = %#v, want empty non-nil slice", name, empty)
		}
	}
}

// TestSegmentCommandsCancelAndTimeout checks that the new primitives stop git process groups and return context errors on cancellation and timeout.
func TestSegmentCommandsCancelAndTimeout(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "origin.git"))
	sha := segmentCommit(t, dir, map[string]string{"a.txt": "a\n"})
	missing := strings.Repeat("4", 40)

	cases := []struct {
		name    string
		trigger string
		run     func(context.Context, *Runner) error
	}{
		{"CommitExists", "cat-file", func(ctx context.Context, r *Runner) error {
			_, err := r.CommitExists(ctx, dir, sha)
			return err
		}},
		{"FetchCommits", "fetch", func(ctx context.Context, r *Runner) error {
			return r.FetchCommits(ctx, dir, missing)
		}},
		{"MergeCommits", "rev-list", func(ctx context.Context, r *Runner) error {
			_, err := r.MergeCommits(ctx, dir, sha, sha)
			return err
		}},
		{"DiffNames", "diff", func(ctx context.Context, r *Runner) error {
			_, err := r.DiffNames(ctx, dir, sha, sha)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "child.pid")
			r := New(Options{Git: segmentBlockingGit(t, tc.trigger, pidFile)})
			ctx, cancel := context.WithCancelCause(context.Background())
			cause := errors.New("stop " + tc.name)
			done := make(chan error, 1)
			go func() {
				done <- tc.run(ctx, r)
			}()
			text := waitForFileContent(t, pidFile, 5*time.Second)
			pid, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				t.Fatalf("malformed pid %q: %v", text, err)
			}
			start := time.Now()
			cancel(cause)
			select {
			case err := <-done:
				if elapsed := time.Since(start); elapsed > time.Second {
					t.Errorf("%s returned after %v, want within 1s", tc.name, elapsed)
				}
				if !errors.Is(err, cause) {
					t.Errorf("%s error = %v, want cause wrapped", tc.name, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not return within two seconds after cancel", tc.name)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Errorf("%s grandchild %d still exists after return: %v", tc.name, pid, err)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		r := New(Options{Git: segmentBlockingGit(t, "diff", pidFile)})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		_, err := r.DiffNames(ctx, dir, sha, sha)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("DiffNames returned after %v, want within 2s", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("DiffNames timeout error = %v, want context.DeadlineExceeded", err)
		}
		if !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "git") {
			t.Errorf("DiffNames timeout error = %q, want an English git timeout", err.Error())
		}
		text, readErr := os.ReadFile(pidFile)
		if readErr != nil {
			t.Fatalf("read blocking pid: %v", readErr)
		}
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(text)))
		if parseErr != nil {
			t.Fatalf("malformed pid %q: %v", text, parseErr)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("grandchild %d still exists after timeout: %v", pid, err)
		}
	})
}

// TestFetchCommitsErrorsDoNotLeakCredentials checks that authentication failures and URL credentials are redacted.
func TestFetchCommitsErrorsDoNotLeakCredentials(t *testing.T) {
	_ = sandbox.Setup(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "http:file")
	remote := newHTTPRemote(t, "x-access-token", sandbox.Token)
	f := buildSegmentFixture(t)
	runGit(t, f.clone, "remote", "set-url", "origin", remote.server.URL+"/repo.git")

	marker := filepath.Join(t.TempDir(), "gh.log")
	gh := writeGHHelper(t, marker, "gh-secret-token")
	argsFile := filepath.Join(t.TempDir(), "git-args")
	wrapper := writeGitWrapper(t, argsFile)
	r := New(Options{Git: wrapper, GH: gh})
	ctx := context.Background()
	err := r.FetchCommits(ctx, f.clone, remote.mainCommit)
	if err == nil {
		t.Fatal("FetchCommits with wrong credentials succeeded, want error")
	}
	if !pathExists(marker) {
		t.Errorf("gh helper was not tried; marker %s missing", marker)
	}
	for _, secret := range []string{"gh-secret-token", sandbox.Token} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("FetchCommits error leaks %q: %v", secret, err)
		}
		var exitErr *ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Stderr, secret) {
			t.Errorf("ExitError.Stderr leaks %q: %q", secret, exitErr.Stderr)
		}
	}
	args, readErr := os.ReadFile(argsFile)
	if readErr != nil {
		t.Fatalf("read git args: %v", readErr)
	}
	if strings.Contains(string(args), "gh-secret-token") || strings.Contains(string(args), sandbox.Token) {
		t.Errorf("git command line contains credentials: %s", args)
	}

	t.Run("url password", func(t *testing.T) {
		other := buildSegmentFixture(t)
		runGit(t, other.clone, "remote", "set-url", "origin", "http://alice:verysecret@127.0.0.1:1/owner/repo.git")
		err := New(Options{}).FetchCommits(context.Background(), other.clone, strings.Repeat("5", 40))
		if err == nil {
			t.Fatal("FetchCommits to unreachable origin succeeded, want error")
		}
		if strings.Contains(err.Error(), "verysecret") || strings.Contains(err.Error(), "alice") {
			t.Errorf("FetchCommits error leaks URL credentials: %v", err)
		}
		var exitErr *ExitError
		if errors.As(err, &exitErr) && strings.Contains(exitErr.Stderr, "verysecret") {
			t.Errorf("ExitError.Stderr leaks URL password: %q", exitErr.Stderr)
		}
	})
}

// TestSegmentPrimitivesRejectInvalidInputs checks that invalid commit IDs and empty fetch input are rejected before git runs.
func TestSegmentPrimitivesRejectInvalidInputs(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "invoked")
	script := writeFakeGit(t, "#!/bin/sh\nprintf called > "+shellQuote(marker)+"\nexit 1\n")
	r := New(Options{Git: script})
	ctx := context.Background()
	dir := t.TempDir()
	valid := strings.Repeat("a", 40)
	for _, id := range []string{"", "HEAD", "main", "--all", "-n1", "0x1234", "abcxyz", "^HEAD"} {
		if _, err := r.CommitExists(ctx, dir, id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("CommitExists(%q) error = %v, want an English error", id, err)
		}
		if _, err := r.MergeCommits(ctx, dir, id, valid); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("MergeCommits(%q, valid) error = %v, want an English error", id, err)
		}
		if _, err := r.MergeCommits(ctx, dir, valid, id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("MergeCommits(valid, %q) error = %v, want an English error", id, err)
		}
		if _, err := r.DiffNames(ctx, dir, id, valid); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("DiffNames(%q, valid) error = %v, want an English error", id, err)
		}
		if _, err := r.DiffNames(ctx, dir, valid, id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("DiffNames(valid, %q) error = %v, want an English error", id, err)
		}
		if err := r.FetchCommits(ctx, dir, id); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("FetchCommits(%q) error = %v, want an English error", id, err)
		}
	}
	if err := r.FetchCommits(ctx, dir); err != nil {
		t.Errorf("FetchCommits(empty) error = %v, want nil", err)
	}
	if pathExists(marker) {
		t.Errorf("git was invoked for invalid or empty input")
	}
}

// TestSegmentPrimitivesCanceledAndSubdirectory checks canceled contexts and repository-root validation.
func TestSegmentPrimitivesCanceledAndSubdirectory(t *testing.T) {
	_ = sandbox.Setup(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	sha := segmentCommit(t, dir, map[string]string{"a.txt": "a\n"})
	subdir := filepath.Join(dir, "sub")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatalf("create subdir: %v", err)
	}
	r := New(Options{})

	canceled, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("stop test")
	cancel(cause)
	missing := filepath.Join(t.TempDir(), "missing")
	checks := []struct {
		name string
		run  func() error
	}{
		{"CommitExists", func() error { _, err := r.CommitExists(canceled, missing, sha); return err }},
		{"FetchCommits", func() error { return r.FetchCommits(canceled, missing, sha) }},
		{"MergeCommits", func() error { _, err := r.MergeCommits(canceled, missing, sha, sha); return err }},
		{"DiffNames", func() error { _, err := r.DiffNames(canceled, missing, sha, sha); return err }},
	}
	for _, check := range checks {
		err := check.run()
		if !errors.Is(err, cause) || errors.Is(err, ErrNotRepo) {
			t.Errorf("%s canceled error = %v, want wrapped cause and not ErrNotRepo", check.name, err)
		}
	}

	ctx := context.Background()
	if _, err := r.CommitExists(ctx, subdir, sha); !errors.Is(err, ErrNotRepo) {
		t.Errorf("CommitExists(subdir) error = %v, want ErrNotRepo", err)
	}
	if err := r.FetchCommits(ctx, subdir, sha); !errors.Is(err, ErrNotRepo) {
		t.Errorf("FetchCommits(subdir) error = %v, want ErrNotRepo", err)
	}
	if _, err := r.MergeCommits(ctx, subdir, sha, sha); !errors.Is(err, ErrNotRepo) {
		t.Errorf("MergeCommits(subdir) error = %v, want ErrNotRepo", err)
	}
	if _, err := r.DiffNames(ctx, subdir, sha, sha); !errors.Is(err, ErrNotRepo) {
		t.Errorf("DiffNames(subdir) error = %v, want ErrNotRepo", err)
	}
}
