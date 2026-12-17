package external

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

type resolveLogSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *resolveLogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *resolveLogSink) records(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	data := append([]byte(nil), s.buf.Bytes()...)
	s.mu.Unlock()
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	result := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		result = append(result, record)
	}
	return result
}

func resolveCapturedContext() (context.Context, *resolveLogSink) {
	sink := &resolveLogSink{}
	logger := slog.New(slog.NewJSONHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return speedlog.WithLogger(context.Background(), logger), sink
}

func resolveRequireUnknownLog(t *testing.T, sink *resolveLogSink, wantParts ...string) {
	t.Helper()
	records := sink.records(t)
	infoCount := 0
	reason := ""
	for _, record := range records {
		if record["level"] != "INFO" {
			continue
		}
		infoCount++
		if text, ok := record["reason"].(string); ok {
			reason = text
		}
	}
	if infoCount != 1 {
		t.Fatalf("INFO log count = %d, want 1 (records: %v)", infoCount, records)
	}
	for _, part := range wantParts {
		if !strings.Contains(reason, part) {
			t.Errorf("log reason = %q, want it to contain %q", reason, part)
		}
	}
}

func resolveRequireUnknown(t *testing.T, f *fixture, id ProjectID, sha string, wantParts ...string) {
	t.Helper()
	spellings := []string{sha}
	if upper := strings.ToUpper(sha); upper != sha {
		spellings = append(spellings, upper)
	}
	for _, spelling := range spellings {
		ctx, sink := resolveCapturedContext()
		commit, state, err := f.M.ResolveCommit(ctx, id, spelling)
		if err != nil {
			t.Fatalf("ResolveCommit(%s): %v", spelling, err)
		}
		if state != CommitUnknown {
			t.Fatalf("ResolveCommit(%s) state = %q, want unknown", spelling, state)
		}
		if commit.SHA != spelling || !commit.At.IsZero() {
			t.Errorf("ResolveCommit(%s) commit = %+v, want input spelling and zero time", spelling, commit)
		}
		resolveRequireUnknownLog(t, sink, wantParts...)
	}
}

func resolveRequireExists(t *testing.T, ctx context.Context, m *module, id ProjectID, spelling, want string) Commit {
	t.Helper()
	commit, state, err := m.ResolveCommit(ctx, id, spelling)
	if err != nil {
		t.Fatalf("ResolveCommit(%s): %v", spelling, err)
	}
	if state != CommitExists || commit.SHA != want {
		t.Fatalf("ResolveCommit(%s) = %+v, %q; want %q, exists", spelling, commit, state, want)
	}
	if commit.At.IsZero() {
		t.Errorf("ResolveCommit(%s) returned zero committer date", spelling)
	}
	return commit
}

func resolveShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func resolveRunGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func resolveCommitterAt(t *testing.T, dir, sha string) time.Time {
	t.Helper()
	out, err := resolveRunGit(t, dir, "show", "-s", "--format=%cI", sha)
	if err != nil {
		t.Fatalf("read committer date of %s: %v", sha, err)
	}
	at, err := time.Parse(time.RFC3339, out)
	if err != nil {
		t.Fatalf("parse committer date %q of %s: %v", out, sha, err)
	}
	return at.UTC()
}

func resolveUseLoggingGit(t *testing.T, f *fixture) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "git.log")
	script := filepath.Join(t.TempDir(), "resolve-git")
	body := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
exec %s "$@"
`, resolveShellQuote(logPath), resolveShellQuote(realGit))
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	original := f.M.git
	t.Cleanup(func() { f.M.git = original })
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
	return logPath
}

func resolveLogLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read git log: %v", err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func resolveFetchCount(lines []string) int {
	count := 0
	for _, line := range lines {
		if strings.Contains(line, " fetch ") {
			count++
		}
	}
	return count
}

type resolveCollisionCommit struct {
	body string
	full string
}

func resolveCollisionObjects(t *testing.T, repo *sandbox.Repo, clone string) (resolveCollisionCommit, resolveCollisionCommit, string) {
	t.Helper()
	treeOut, err := repo.Git(clone, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatalf("read HEAD tree: %v", err)
	}
	parentOut, err := repo.Git(clone, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("read HEAD: %v", err)
	}
	tree := strings.TrimSpace(treeOut)
	parent := strings.TrimSpace(parentOut)

	seen := make(map[string]resolveCollisionCommit)
	for i := 0; i < 1<<20; i++ {
		timestamp := int64(1767225600 + i)
		body := fmt.Sprintf(
			"tree %s\nparent %s\nauthor Resolve Tester <resolve@example.com> %d +0000\ncommitter Resolve Tester <resolve@example.com> %d +0000\n\nresolve collision %d\n",
			tree, parent, timestamp, timestamp, i,
		)
		data := make([]byte, 0, len(body)+32)
		data = append(data, fmt.Sprintf("commit %d\x00", len(body))...)
		data = append(data, body...)
		sum := sha1.Sum(data)
		full := hex.EncodeToString(sum[:])
		prefix := full[:7]
		if previous, ok := seen[prefix]; ok && previous.full != full {
			return previous, resolveCollisionCommit{body: body, full: full}, prefix
		}
		seen[prefix] = resolveCollisionCommit{body: body, full: full}
	}
	t.Fatal("no colliding 7-character commit prefix found")
	return resolveCollisionCommit{}, resolveCollisionCommit{}, ""
}

func resolveCollisionForTest(t *testing.T, repo *sandbox.Repo, clone string) (string, string, string) {
	t.Helper()
	first, second, prefix := resolveCollisionObjects(t, repo, clone)
	resolveWriteCommitObject(t, repo, clone, first.body, first.full)
	resolveWriteCommitObject(t, repo, clone, second.body, second.full)
	return first.full, second.full, prefix
}

func resolveWriteCommitObject(t *testing.T, repo *sandbox.Repo, clone, body, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "commit-object")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write commit object: %v", err)
	}
	out, err := repo.Git(clone, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash commit object: %v", err)
	}
	if got := strings.TrimSpace(out); got != want {
		t.Fatalf("git hash-object = %s, computed %s", got, want)
	}
}

type resolveResult struct {
	commit Commit
	state  CommitState
	err    error
}

func resolveWaitResult(t *testing.T, result <-chan resolveResult) resolveResult {
	t.Helper()
	select {
	case res := <-result:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ResolveCommit")
		return resolveResult{}
	}
}

// TestResolveCommitExistingAndMissing checks full, short and uppercase spellings
// already present in the registered clone and a definitely missing commit after
// a successful fetch.
func TestResolveCommitExistingAndMissing(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-basic"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"resolve-2.txt": "2\n"})
	ctx := t.Context()

	resolveRequireExists(t, ctx, f.M, project.ID, c2, c2)
	resolveRequireExists(t, ctx, f.M, project.ID, c2[:7], c2)
	resolveRequireExists(t, ctx, f.M, project.ID, strings.ToUpper(c2[:7]), c2)
	resolveRequireExists(t, ctx, f.M, project.ID, c1, c1)

	t.Run("missing after successful fetch", func(t *testing.T) {
		missing := strings.Repeat("deadbeef", 5)
		logPath := resolveUseLoggingGit(t, f)
		loggedCtx, sink := resolveCapturedContext()
		commit, state, err := f.M.ResolveCommit(loggedCtx, project.ID, missing)
		if err != nil {
			t.Fatalf("ResolveCommit(%s): %v", missing, err)
		}
		if state != CommitMissing || commit != (Commit{}) {
			t.Fatalf("ResolveCommit(%s) = %+v, %q; want zero, missing", missing, commit, state)
		}
		if records := sink.records(t); len(records) != 0 {
			t.Errorf("missing wrote logs: %v", records)
		}
		if lines := resolveLogLines(t, logPath); resolveFetchCount(lines) != 1 {
			t.Errorf("ResolveCommit missing fetch count = %d, want 1; git calls: %v", resolveFetchCount(lines), lines)
		}
	})
}

// TestResolveCommitCommitterDate checks resolved commits carry the git
// committer date for full, abbreviated and uppercase spellings, including a
// merge commit whose author and committer dates differ.
func TestResolveCommitCommitterDate(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-time"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"time-2.txt": "2\n"})
	c1At := resolveCommitterAt(t, clone, c1)
	c2At := resolveCommitterAt(t, clone, c2)

	treeOut, err := repo.Git(clone, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatalf("read HEAD tree: %v", err)
	}
	const authorSeconds, committerSeconds = int64(1767225600), int64(1767312000)
	body := fmt.Sprintf(
		"tree %s\nparent %s\nparent %s\nauthor Merge Tester <merge@example.com> %d +0000\ncommitter Merge Tester <merge@example.com> %d +0530\n\nmerge commit\n",
		strings.TrimSpace(treeOut), c1, c2, authorSeconds, committerSeconds,
	)
	path := filepath.Join(t.TempDir(), "merge-commit")
	if writeErr := os.WriteFile(path, []byte(body), 0o600); writeErr != nil {
		t.Fatalf("write merge commit: %v", writeErr)
	}
	mergeOut, err := repo.Git(clone, "hash-object", "-t", "commit", "-w", path)
	if err != nil {
		t.Fatalf("hash merge commit: %v", err)
	}
	merge := strings.TrimSpace(mergeOut)
	mergeAt := time.Unix(committerSeconds, 0).UTC()
	authorAt := time.Unix(authorSeconds, 0).UTC()
	if mergeAt.Equal(authorAt) {
		t.Fatal("test precondition: author and committer dates must differ")
	}
	if got := resolveCommitterAt(t, clone, merge); !got.Equal(mergeAt) {
		t.Fatalf("git committer date of merge = %v, want %v", got, mergeAt)
	}

	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		spelling string
		want     string
		at       time.Time
	}{
		{"full", c2, c2, c2At},
		{"abbreviated", c2[:7], c2, c2At},
		{"uppercase abbreviated", strings.ToUpper(c2[:7]), c2, c2At},
		{"initial", c1, c1, c1At},
		{"merge full", merge, merge, mergeAt},
		{"merge abbreviated", merge[:7], merge, mergeAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveRequireExists(t, ctx, f.M, project.ID, tc.spelling, tc.want)
			if !got.At.Equal(tc.at) {
				t.Fatalf("ResolveCommit(%s) At = %v, want %v", tc.spelling, got.At, tc.at)
			}
		})
	}
}

// TestResolveCommitUnreadableCommitterDate checks a commit that exists but has
// no readable committer date still resolves to its full ID with a zero At.
func TestResolveCommitUnreadableCommitterDate(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-no-date"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"no-date-2.txt": "2\n"})
	treeOut, err := repo.Git(clone, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatalf("read HEAD tree: %v", err)
	}
	body := fmt.Sprintf("tree %s\nparent %s\nauthor No Date <nodate@example.com> %d +0000\n\nno committer line\n",
		strings.TrimSpace(treeOut), c1, time.Unix(1767225600, 0).Unix())
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then want=; continue; fi
  case "$arg" in
    -C|-c) want=skip; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
if [ "$sub" = "cat-file" ]; then
  printf '%%s commit %%d\n%%s\n' %s %d %s
  exit 0
fi
exec %s "$@"
`, originShellQuote(c2), len(body), originShellQuote(body), originShellQuote(realGit)))
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

	commit, state, err := f.M.ResolveCommit(t.Context(), project.ID, c2[:7])
	if err != nil {
		t.Fatalf("ResolveCommit: %v", err)
	}
	if state != CommitExists || commit.SHA != c2 || !commit.At.IsZero() {
		t.Fatalf("ResolveCommit = %+v, %q; want %s, exists with zero At", commit, state, c2)
	}
}

// TestResolveCommitOtherCloneAndFetch checks a commit only in another clone's
// unpushed branch resolves without fetching, and a commit just pushed to the
// target branch requires a fetch before it resolves.
func TestResolveCommitOtherCloneAndFetch(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-clones"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	ctx := t.Context()

	other := repo.Clone("resolve-clones/other")
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	if _, err := repo.Git(other, "checkout", "-q", "-b", "feature/local"); err != nil {
		t.Fatalf("create local branch: %v", err)
	}
	local := repo.Commit(other, map[string]string{"local.txt": "local\n"})

	logPath := resolveUseLoggingGit(t, f)
	resolveRequireExists(t, ctx, f.M, project.ID, local[:7], local)
	before := resolveLogLines(t, logPath)
	if got := resolveFetchCount(before); got != 0 {
		t.Errorf("commit found in another clone fetch count = %d, want 0: %v", got, before)
	}

	pusher := repo.Clone("resolve-clones/pusher")
	pushed := repo.Commit(pusher, map[string]string{"pushed.txt": "pushed\n"})
	repo.Push(pusher, "main")
	if _, err := repo.Git(clone, "cat-file", "-e", pushed+"^{commit}"); err == nil {
		t.Fatalf("precondition: registered clone already has pushed commit %s", pushed)
	}

	resolveRequireExists(t, ctx, f.M, project.ID, pushed, pushed)
	after := resolveLogLines(t, logPath)
	if got := resolveFetchCount(after[len(before):]); got != 1 {
		t.Errorf("commit pushed to target branch fetch count = %d, want 1; git calls: %v", got, after[len(before):])
	}
	resolveRequireExists(t, ctx, f.M, project.ID, pushed[:7], pushed)
}

// TestResolveCommitRegistrationChangeWhileQueued checks ResolveCommit opens the
// clone list again after its fetch succeeds, so a commit fetched into a newly
// registered clone is found.
func TestResolveCommitRegistrationChangeWhileQueued(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-registration-change"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	second := repo.Clone("resolve-registration-change/second")
	pusher := repo.Clone("resolve-registration-change/pusher")
	pushed := repo.Commit(pusher, map[string]string{"queued.txt": "queued\n"})
	gate := newFetchGate(t, f)

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)

	ctx, sink := resolveCapturedContext()
	result := make(chan resolveResult, 1)
	go func() {
		commit, state, err := f.M.ResolveCommit(ctx, project.ID, pushed)
		result <- resolveResult{commit: commit, state: state, err: err}
	}()
	fetchWaitFor(t, "ResolveCommit queued behind first fetch", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 1
	})
	if _, err := f.M.Register(t.Context(), second, ""); err != nil {
		t.Fatalf("Register second clone: %v", err)
	}

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	gate.nextPID(t)
	repo.Push(pusher, "main")
	gate.releaseOne(t)

	res := resolveWaitResult(t, result)
	if res.err != nil {
		t.Fatalf("ResolveCommit registered clone change error = %v, want nil", res.err)
	}
	if res.state != CommitExists || res.commit.SHA != pushed {
		t.Fatalf("ResolveCommit registered clone change = %+v, %q; want %q, exists", res.commit, res.state, pushed)
	}
	if records := sink.records(t); len(records) != 0 {
		t.Errorf("ResolveCommit success wrote logs: %v", records)
	}
}

// TestResolveCommitMultipleCompleteClones checks every complete session clone
// is searched rather than keeping only one of them.
func TestResolveCommitMultipleCompleteClones(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-multiple-complete"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	firstClone := repo.Clone("resolve-multiple/first")
	secondClone := repo.Clone("resolve-multiple/second")
	for _, clone := range []string{firstClone, secondClone} {
		if err := f.M.AddClone(f.DB, project.ID, clone); err != nil {
			t.Fatalf("AddClone %s: %v", clone, err)
		}
	}
	first := repo.Commit(firstClone, map[string]string{"first-only.txt": "one\n"})
	second := repo.Commit(secondClone, map[string]string{"second-only.txt": "two\n"})
	ctx := t.Context()

	resolveRequireExists(t, ctx, f.M, project.ID, first[:7], first)
	resolveRequireExists(t, ctx, f.M, project.ID, second[:7], second)

	got, err := f.M.NotReachable(ctx, project.ID, first, []string{second})
	if err != nil {
		t.Fatalf("NotReachable from first clone: %v", err)
	}
	if !slices.Equal(got, []string{second}) {
		t.Errorf("NotReachable from first clone = %v, want [%s]", got, second)
	}
	got, err = f.M.NotReachable(ctx, project.ID, second, []string{first})
	if err != nil {
		t.Fatalf("NotReachable from second clone: %v", err)
	}
	if !slices.Equal(got, []string{first}) {
		t.Errorf("NotReachable from second clone = %v, want [%s]", got, first)
	}
}

// TestResolveCommitShallowClone checks a commit available only in a session's
// shallow clone is still reported as existing even when the remote is broken.
func TestResolveCommitShallowClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-shallow"
	repo := f.Repo(projectName)
	project := f.Register(projectName)

	pusher := repo.Clone("resolve-shallow/pusher")
	committed := repo.Commit(pusher, map[string]string{"shallow-commit.txt": "commit\n"})
	repo.Push(pusher, "main")
	shallow := registerShallowClone(t, f, projectName)
	if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
		t.Fatalf("AddClone shallow: %v", err)
	}

	repo.Break()
	defer repo.Break()
	resolveRequireExists(t, t.Context(), f.M, project.ID, committed[:7], committed)
}

// TestResolveCommitSessionShallowCloneMissing checks a missing commit is still
// missing when only a session clone is shallow and the registered clone has
// complete readable history.
func TestResolveCommitSessionShallowCloneMissing(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-shallow-session-missing"
	project := f.Register(projectName)
	shallow := registerShallowClone(t, f, projectName)
	if err := f.M.AddClone(f.DB, project.ID, shallow); err != nil {
		t.Fatalf("AddClone shallow: %v", err)
	}
	out, err := resolveRunGit(t, shallow, "rev-parse", "--is-shallow-repository")
	if err != nil || out != "true" {
		t.Fatalf("precondition: session clone shallow = %q, %v; want true", out, err)
	}
	missing := strings.Repeat("badc0ffe", 5)
	ctx, sink := resolveCapturedContext()
	commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
	if err != nil {
		t.Fatalf("ResolveCommit(%s): %v", missing, err)
	}
	if state != CommitMissing || commit != (Commit{}) {
		t.Fatalf("ResolveCommit(%s) = %+v, %q; want zero, missing", missing, commit, state)
	}
	if records := sink.records(t); len(records) != 0 {
		t.Errorf("missing with a session shallow clone wrote logs: %v", records)
	}
}

// TestResolveCommitShallowRegisteredClone checks a commit below the shallow
// boundary of the registered clone is unknown, not missing, after a successful
// fetch.
func TestResolveCommitShallowRegisteredClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-shallow-registered"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c1 := repo.RemoteHeads()["main"]
	c2 := repo.Commit(clone, map[string]string{"shallow-2.txt": "2\n"})
	repo.Push(clone, "main")
	shallow := registerShallowClone(t, f, projectName)
	if err := f.DB.Exec(`UPDATE projects SET clone = ? WHERE id = ?`, shallow, project.ID).Error; err != nil {
		t.Fatalf("replace registered clone: %v", err)
	}
	if err := f.DB.Exec(`DELETE FROM clones WHERE project_id = ? AND path = ?`, project.ID, clone).Error; err != nil {
		t.Fatalf("remove full clone row: %v", err)
	}
	pusher := repo.Clone("resolve-shallow-registered/pusher")
	repo.Commit(pusher, map[string]string{"shallow-3.txt": "3\n"})
	repo.Push(pusher, "main")
	if _, err := resolveRunGit(t, shallow, "cat-file", "-e", c2+"^{commit}"); err != nil {
		t.Fatalf("precondition: shallow clone lacks c2 %s: %v", c2, err)
	}
	if _, err := resolveRunGit(t, shallow, "cat-file", "-e", c1+"^{commit}"); err == nil {
		t.Fatalf("precondition: shallow clone already has c1 %s", c1)
	}
	resolveRequireUnknown(t, f, project.ID, c1[:7], "incomplete history", shallow)
}

// TestResolveCommitSessionCloneMissing checks a vanished session clone makes a
// missing commit unknown while commits in readable clones still exist.
func TestResolveCommitSessionCloneMissing(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-session-missing"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	c2 := repo.Commit(clone, map[string]string{"session-2.txt": "2\n"})

	session := repo.Clone("resolve-session-missing/session")
	if err := f.M.AddClone(f.DB, project.ID, session); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	if err := os.Rename(session, session+".gone"); err != nil {
		t.Fatalf("move session clone: %v", err)
	}

	resolveRequireExists(t, t.Context(), f.M, project.ID, c2[:7], c2)
	missing := strings.Repeat("badc0ffe", 5)
	resolveRequireUnknown(t, f, project.ID, missing, "unreadable clones", session)
}

// TestResolveCommitRegisteredCloneMissing checks the other clones are searched
// when the registered clone cannot be opened, while an unfound commit becomes
// unknown because the fetch fails.
func TestResolveCommitRegisteredCloneMissing(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-registered-missing"
	repo := f.Repo(projectName)
	project := f.Register(projectName)

	other := repo.Clone("resolve-registered-missing/other")
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	local := repo.Commit(other, map[string]string{"other-local.txt": "local\n"})
	if err := os.Rename(repo.Path(), repo.Path()+".gone"); err != nil {
		t.Fatalf("move registered clone: %v", err)
	}

	resolveRequireExists(t, t.Context(), f.M, project.ID, local[:7], local)
	missing := strings.Repeat("cafebabe", 5)
	resolveRequireUnknown(t, f, project.ID, missing, "fetching target branch failed", "unreadable clones", repo.Path())
}

// TestResolveCommitFetchFailure checks a broken remote yields unknown for a
// commit not present locally, while a local commit still exists.
func TestResolveCommitFetchFailure(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-broken-remote"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	local := repo.Commit(clone, map[string]string{"local.txt": "local\n"})

	repo.Break()
	defer repo.Break()
	resolveRequireExists(t, t.Context(), f.M, project.ID, local[:7], local)
	missing := strings.Repeat("feedface", 5)
	resolveRequireUnknown(t, f, project.ID, missing, "fetching target branch failed")
}

// TestResolveCommitAmbiguousPrefix checks an abbreviated ID matching several
// commits is fetched once and still reported missing.
func TestResolveCommitAmbiguousPrefix(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-ambiguous"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	_, _, prefix := resolveCollisionForTest(t, repo, clone)

	logPath := resolveUseLoggingGit(t, f)
	ctx, sink := resolveCapturedContext()
	commit, state, err := f.M.ResolveCommit(ctx, project.ID, prefix)
	if err != nil {
		t.Fatalf("ResolveCommit(%s): %v", prefix, err)
	}
	if state != CommitMissing || commit != (Commit{}) {
		t.Fatalf("ResolveCommit(%s) = %+v, %q; want zero, missing", prefix, commit, state)
	}
	if records := sink.records(t); len(records) != 0 {
		t.Errorf("ambiguous missing wrote logs: %v", records)
	}
	if lines := resolveLogLines(t, logPath); resolveFetchCount(lines) != 1 {
		t.Errorf("ambiguous prefix fetch count = %d, want 1; git calls: %v", resolveFetchCount(lines), lines)
	}
}

// TestOnTargetAmbiguousPrefix checks an abbreviated ID matching several commits
// in the registered clone is treated as not found by OnTarget.
func TestOnTargetAmbiguousPrefix(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/on-target-ambiguous"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	first, second, prefix := resolveCollisionObjects(t, repo, clone)
	resolveWriteCommitObject(t, repo, clone, first.body, first.full)
	resolveWriteCommitObject(t, repo, clone, second.body, second.full)
	snapshotWrite(t, f.M, project.ID, func(w *snapshotWriter) error {
		_, _, baseline, err := w.Target()
		if err != nil {
			return err
		}
		return w.PutTarget(first.full, baseline, nil)
	})
	on, err := f.M.OnTarget(t.Context(), project.ID, prefix)
	if err != nil {
		t.Fatalf("OnTarget ambiguous prefix: %v", err)
	}
	if on {
		t.Errorf("OnTarget(%s) = true, want false for an ambiguous prefix", prefix)
	}
}

// TestResolveCommitUnreadableCloneReason checks ResolveCommit's unknown Info
// log keeps git's failure reason from the clone check while the fetch succeeds,
// so dropping the preserved reason changes the outcome.
func TestResolveCommitUnreadableCloneReason(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-clone-check-failure"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}
	const reason = "simulated shallow check refusal"
	script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
dir=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then
    if [ "$want" = C ]; then dir=$arg; fi
    want=
    continue
  fi
  case "$arg" in
    -C) want=C ;;
    -c) want=c ;;
  esac
done
if [ "$dir" = %s ]; then
  for arg in "$@"; do
    if [ "$arg" = "--is-shallow-repository" ]; then
      printf '%%s\n' %s >&2
      exit 1
    fi
  done
fi
exec %s "$@"
`, originShellQuote(repo.Path()), originShellQuote("fatal: "+reason), originShellQuote(realGit)))
	original := f.M.git
	defer func() { f.M.git = original }()
	f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
	missing := strings.Repeat("feedface", 5)
	resolveRequireUnknown(t, f, project.ID, missing, repo.Path(), reason)
}

// TestResolveCommitAmbiguousAcrossClones checks an abbreviation colliding
// across two clones is treated as not found by ResolveCommit and NotReachable.
func TestResolveCommitAmbiguousAcrossClones(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-ambiguous-cross"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	clone := repo.Path()
	other := repo.Clone("resolve-ambiguous-cross/other")
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	first, second, prefix := resolveCollisionObjects(t, repo, clone)
	resolveWriteCommitObject(t, repo, clone, first.body, first.full)
	resolveWriteCommitObject(t, repo, other, second.body, second.full)

	logPath := resolveUseLoggingGit(t, f)
	ctx, sink := resolveCapturedContext()
	commit, state, err := f.M.ResolveCommit(ctx, project.ID, prefix)
	if err != nil {
		t.Fatalf("ResolveCommit(%s): %v", prefix, err)
	}
	if state != CommitMissing || commit != (Commit{}) {
		t.Fatalf("ResolveCommit(%s) = %+v, %q; want zero, missing", prefix, commit, state)
	}
	if records := sink.records(t); len(records) != 0 {
		t.Errorf("ambiguous missing wrote logs: %v", records)
	}
	if lines := resolveLogLines(t, logPath); resolveFetchCount(lines) != 1 {
		t.Errorf("ambiguous prefix fetch count = %d, want 1; git calls: %v", resolveFetchCount(lines), lines)
	}

	got, err := f.M.NotReachable(t.Context(), project.ID, first.full, []string{prefix})
	if err != nil {
		t.Fatalf("NotReachable with ambiguous prefix: %v", err)
	}
	if !slices.Equal(got, []string{prefix}) {
		t.Errorf("NotReachable ambiguous prefix = %v, want [%s]", got, prefix)
	}
}

// TestResolveCommitOpenAndSearchTimeouts checks a query timeout while checking
// clones or searching commits returns unknown with an Info log, and a cat-file
// failure does the same without waiting for the clock.
func TestResolveCommitOpenAndSearchTimeouts(t *testing.T) {
	t.Run("open clones timeout", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/resolve-open-timeout"
		f.Repo(projectName)
		project := f.Register(projectName)
		missing := strings.Repeat("a1b2c3d4", 5)
		marker := filepath.Join(t.TempDir(), "started")
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
printf 'started' > %s
exec sleep 30
`, originShellQuote(marker)))
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
		drainClockWaiters(t, f)

		ctx, sink := resolveCapturedContext()
		result := make(chan resolveResult, 1)
		go func() {
			commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
			result <- resolveResult{commit: commit, state: state, err: err}
		}()
		originWaitFor(t, "open clones git start", func() bool {
			_, err := os.Stat(marker)
			return err == nil
		})
		before := f.Clock.Waiters()
		if before == 0 {
			t.Fatal("ResolveCommit registered no deadline waiter")
		}
		f.Clock.Advance(29 * time.Second)
		if got := f.Clock.Waiters(); got != before {
			t.Errorf("clock waiters one second before open timeout = %d, want %d", got, before)
		}
		f.Clock.Advance(time.Second)
		res := resolveWaitResult(t, result)
		if res.err != nil {
			t.Fatalf("ResolveCommit open timeout error = %v, want nil", res.err)
		}
		if res.state != CommitUnknown || res.commit.SHA != missing || !res.commit.At.IsZero() {
			t.Fatalf("ResolveCommit open timeout = %+v, %q; want %q, unknown", res.commit, res.state, missing)
		}
		resolveRequireUnknownLog(t, sink, "verify clone timed out")
	})

	t.Run("search timeout", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/resolve-search-timeout"
		f.Repo(projectName)
		project := f.Register(projectName)
		missing := strings.Repeat("b1c2d3e4", 5)
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		marker := filepath.Join(t.TempDir(), "started")
		logPath := filepath.Join(t.TempDir(), "git.log")
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then want=; continue; fi
  case "$arg" in
    -C|-c) want=skip; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
printf '%%s\n' "$*" >> %s
if [ "$sub" = "cat-file" ]; then
  printf 'started' > %s
  exec sleep 30
fi
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(marker), originShellQuote(realGit)))
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})
		drainClockWaiters(t, f)

		ctx, sink := resolveCapturedContext()
		result := make(chan resolveResult, 1)
		go func() {
			commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
			result <- resolveResult{commit: commit, state: state, err: err}
		}()
		originWaitFor(t, "cat-file start", func() bool {
			_, err := os.Stat(marker)
			return err == nil
		})
		before := f.Clock.Waiters()
		if before == 0 {
			t.Fatal("ResolveCommit registered no deadline waiter")
		}
		f.Clock.Advance(29 * time.Second)
		if got := f.Clock.Waiters(); got != before {
			t.Errorf("clock waiters one second before search timeout = %d, want %d", got, before)
		}
		f.Clock.Advance(time.Second)
		res := resolveWaitResult(t, result)
		if res.err != nil {
			t.Fatalf("ResolveCommit search timeout error = %v, want nil", res.err)
		}
		if res.state != CommitUnknown || res.commit.SHA != missing || !res.commit.At.IsZero() {
			t.Fatalf("ResolveCommit search timeout = %+v, %q; want %q, unknown", res.commit, res.state, missing)
		}
		resolveRequireUnknownLog(t, sink, "commit lookup timed out")
		if lines := resolveLogLines(t, logPath); resolveFetchCount(lines) != 0 {
			t.Errorf("search timeout fetch count = %d, want 0; git calls: %v", resolveFetchCount(lines), lines)
		}
	})

	t.Run("cat-file failure", func(t *testing.T) {
		f := newFixture(t)
		const projectName = "example/resolve-cat-file-failure"
		f.Repo(projectName)
		project := f.Register(projectName)
		missing := strings.Repeat("c1d2e3f4", 5)
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("look up git: %v", err)
		}
		logPath := filepath.Join(t.TempDir(), "git.log")
		script := registerFakeGit(t, fmt.Sprintf(`#!/bin/sh
sub=
want=
for arg in "$@"; do
  if [ -n "$want" ]; then want=; continue; fi
  case "$arg" in
    -C|-c) want=skip; continue ;;
  esac
  if [ -z "$sub" ]; then sub=$arg; fi
done
printf '%%s\n' "$*" >> %s
if [ "$sub" = "cat-file" ]; then
  printf 'fatal: simulated cat-file failure\n' >&2
  exit 1
fi
exec %s "$@"
`, originShellQuote(logPath), originShellQuote(realGit)))
		f.M.git = git.New(git.Options{Git: script, GH: f.Env.GH()})

		resolveRequireUnknown(t, f, project.ID, missing, "commit lookup failed", "simulated cat-file failure")
		if lines := resolveLogLines(t, logPath); resolveFetchCount(lines) != 0 {
			t.Errorf("cat-file failure fetch count = %d, want 0; git calls: %v", resolveFetchCount(lines), lines)
		}
	})
}

// TestResolveCommitEmptyRegisteredClone checks another project taking the
// registered clone leaves session clones searchable and makes misses unknown.
func TestResolveCommitEmptyRegisteredClone(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-empty-registered"
	project := f.Register(projectName)
	repo := f.Repo(projectName)
	registered := repo.Path()
	other := repo.Clone("resolve-empty/other")
	local := repo.Commit(other, map[string]string{"local.txt": "local\n"})
	if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
		t.Fatalf("AddClone other: %v", err)
	}
	const receiverName = "example/resolve-empty-receiver"
	receiver := f.Register(receiverName)
	if err := f.M.AddClone(f.DB, receiver.ID, registered); err != nil {
		t.Fatalf("AddClone registered path to receiver: %v", err)
	}
	resolveRequireExists(t, t.Context(), f.M, project.ID, local[:7], local)
	missing := strings.Repeat("d1e2f3a4", 5)
	resolveRequireUnknown(t, f, project.ID, missing, "the registered clone already belongs to another project; register it again with a new path")
}

// TestResolveCommitTimeoutWaitingForFetch checks a fetch that never finishes
// turns the call into unknown at 30 seconds and ends the fetch's git process.
func TestResolveCommitTimeoutWaitingForFetch(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-timeout"
	f.Repo(projectName)
	project := f.Register(projectName)
	gate := newFetchGate(t, f)
	drainClockWaiters(t, f)
	missing := strings.Repeat("abcdef01", 5)

	ctx, sink := resolveCapturedContext()
	result := make(chan resolveResult, 1)
	go func() {
		commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
		result <- resolveResult{commit: commit, state: state, err: err}
	}()
	pid := gate.nextPID(t)

	before := f.Clock.Waiters()
	if before == 0 {
		t.Fatal("ResolveCommit registered no deadline waiter")
	}
	f.Clock.Advance(29 * time.Second)
	if got := f.Clock.Waiters(); got != before {
		t.Errorf("clock waiters one second before the ResolveCommit limit = %d, want %d", got, before)
	}
	f.Clock.Advance(time.Second)
	res := resolveWaitResult(t, result)
	if res.err != nil {
		t.Fatalf("ResolveCommit timeout error = %v, want nil", res.err)
	}
	if res.state != CommitUnknown || res.commit.SHA != missing || !res.commit.At.IsZero() {
		t.Fatalf("ResolveCommit timeout = %+v, %q; want %q, unknown", res.commit, res.state, missing)
	}
	resolveRequireUnknownLog(t, sink, "timed out")
	if fetchAlive(pid) {
		t.Errorf("fetch process %d is still running after ResolveCommit timeout", pid)
	}
}

// TestResolveCommitTimeoutLeavesOtherWaiter checks a ResolveCommit timeout does
// not disturb another caller queued for the next fetch.
func TestResolveCommitTimeoutLeavesOtherWaiter(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-timeout-waiter"
	f.Repo(projectName)
	project := f.Register(projectName)
	gate := newFetchGate(t, f)
	missing := strings.Repeat("0123abcd", 5)

	first := fetchCall(f.M, context.Background(), project.ID)
	gate.nextPID(t)

	ctx, sink := resolveCapturedContext()
	result := make(chan resolveResult, 1)
	go func() {
		commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
		result <- resolveResult{commit: commit, state: state, err: err}
	}()
	other := fetchCall(f.M, context.Background(), project.ID)
	fetchWaitFor(t, "queued resolve and waiter", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 2
	})

	f.Clock.Advance(30 * time.Second)
	res := resolveWaitResult(t, result)
	if res.err != nil {
		t.Fatalf("ResolveCommit timeout error = %v, want nil", res.err)
	}
	if res.state != CommitUnknown || res.commit.SHA != missing || !res.commit.At.IsZero() {
		t.Fatalf("ResolveCommit timeout = %+v, %q; want %q, unknown", res.commit, res.state, missing)
	}
	resolveRequireUnknownLog(t, sink, "timed out")
	fetchWaitFor(t, "remaining queued waiter", func() bool {
		return fetchQueuedCount(f.M, project.ID) == 1
	})

	gate.releaseOne(t)
	if err := fetchResult(t, "first fetch", first); err != nil {
		t.Fatalf("first fetchTarget: %v", err)
	}
	gate.nextPID(t)
	gate.releaseOne(t)
	if err := fetchResult(t, "other waiter", other); err != nil {
		t.Fatalf("other fetchTarget: %v", err)
	}
}

// TestResolveCommitCallerCancel checks canceling the caller returns an error
// without a resolution result.
func TestResolveCommitCallerCancel(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-cancel"
	f.Repo(projectName)
	project := f.Register(projectName)
	missing := strings.Repeat("9876fedc", 5)

	preCanceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	commit, state, err := f.M.ResolveCommit(preCanceled, project.ID, missing)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ResolveCommit with canceled context error = %v, want context.Canceled", err)
	}
	if commit != (Commit{}) || state != "" {
		t.Errorf("ResolveCommit canceled = %+v, %q; want empty values", commit, state)
	}

	gate := newFetchGate(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan resolveResult, 1)
	go func() {
		commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
		result <- resolveResult{commit: commit, state: state, err: err}
	}()
	pid := gate.nextPID(t)
	cancel()
	res := resolveWaitResult(t, result)
	if !errors.Is(res.err, context.Canceled) {
		t.Fatalf("ResolveCommit canceled while waiting error = %v, want context.Canceled", res.err)
	}
	if res.commit != (Commit{}) || res.state != "" {
		t.Errorf("ResolveCommit canceled while waiting = %+v, %q; want empty values", res.commit, res.state)
	}
	if fetchAlive(pid) {
		t.Errorf("fetch process %d is still running after caller canceled", pid)
	}
}

// TestResolveCommitAfterStop checks a stopped service returns unknown promptly
// when a commit must be fetched, keeping the input spelling and zero time.
func TestResolveCommitAfterStop(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-stopped"
	f.Repo(projectName)
	project := f.Register(projectName)
	missing := strings.Repeat("0123abcd", 5)
	f.M.stopFetches()

	ctx, sink := resolveCapturedContext()
	commit, state, err := f.M.ResolveCommit(ctx, project.ID, missing)
	if err != nil {
		t.Fatalf("ResolveCommit after stop: %v", err)
	}
	if state != CommitUnknown || commit.SHA != missing || !commit.At.IsZero() {
		t.Fatalf("ResolveCommit after stop = %+v, %q; want %q, unknown", commit, state, missing)
	}
	resolveRequireUnknownLog(t, sink, "fetching target branch failed", "stopping")
}

// TestResolveCommitValidation checks parameter checks and unknown projects.
func TestResolveCommitValidation(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/resolve-validation"
	repo := f.Repo(projectName)
	project := f.Register(projectName)
	c1 := repo.RemoteHeads()["main"]
	ctx := t.Context()

	cases := []struct {
		name string
		sha  string
	}{
		{"too short", "abcdef"},
		{"empty", ""},
		{"non hexadecimal", "zzzzzzz"},
		{"too long", strings.Repeat("a", 65)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit, state, err := f.M.ResolveCommit(ctx, project.ID, tc.sha)
			if commit != (Commit{}) || state != "" {
				t.Errorf("ResolveCommit(%q) = %+v, %q; want empty values", tc.sha, commit, state)
			}
			appErr := originRequireCode(t, err, apperr.InvalidArgument)
			if !strings.Contains(appErr.Detail, "sha") {
				t.Errorf("detail = %q, want parameter name sha", appErr.Detail)
			}
		})
	}

	commit, state, err := f.M.ResolveCommit(ctx, ProjectID(999999), c1)
	if commit != (Commit{}) || state != "" {
		t.Errorf("unknown project = %+v, %q; want empty values", commit, state)
	}
	originRequireCode(t, err, apperr.UnknownProject)
}
