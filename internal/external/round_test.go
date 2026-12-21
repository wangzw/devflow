package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var roundStart = time.Date(2026, 4, 5, 6, 7, 8, 123456789, time.UTC)

type roundLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *roundLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *roundLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func roundContext(ctx context.Context, w io.Writer) context.Context {
	if w == nil {
		w = io.Discard
	}
	logger := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return speedlog.WithLogger(ctx, logger)
}

func roundModuleWith(t *testing.T, o Options, extra ...core.Module) (*module, ProjectID) {
	t.Helper()
	m := openModule(t, o, extra...)
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: roundStart,
	}, "/clone")
	return m, id
}

func roundModule(t *testing.T, clk *testclock.Clock, extra ...core.Module) (*module, ProjectID) {
	t.Helper()
	return roundModuleWith(t, Options{Clock: clk}, extra...)
}

func roundWriteIssue(number int) apply {
	return func(w *snapshotWriter) error {
		return w.PutIssues([]Issue{{Number: number, Title: fmt.Sprintf("issue %d", number), Open: true}})
	}
}

func roundSeedRead(t *testing.T, m *module, id ProjectID, source Source, at time.Time) {
	t.Helper()
	err := m.commitPart(t.Context(), id, nil, func(tx *gorm.DB) error {
		return m.sourceRead(tx, id, source, at)
	})
	if err != nil {
		t.Fatalf("seed sourceRead(%s): %v", source, err)
	}
}

func roundSeedFailures(t *testing.T, m *module, id ProjectID, source Source, n int) {
	t.Helper()
	err := m.commitPart(t.Context(), id, nil, func(tx *gorm.DB) error {
		for i := 0; i < n; i++ {
			startedAt := roundStart.Add(-time.Duration(n-i) * time.Minute)
			if err := m.sourceFailed(tx, id, source, startedAt, true, "old detail"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed sourceFailed(%s): %v", source, err)
	}
}

func roundPosition(t *testing.T, m *module, id ProjectID, source Source) positionRow {
	t.Helper()
	row, err := loadPositionRow(m.db, id, string(source))
	if err != nil {
		t.Fatalf("loadPositionRow(%s): %v", source, err)
	}
	return row
}

func roundFacts(t *testing.T, m *module, id ProjectID) Facts {
	t.Helper()
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	return facts
}

func roundIssueNumbers(t *testing.T, m *module, id ProjectID) []int {
	t.Helper()
	facts := roundFacts(t, m, id)
	numbers := make([]int, 0, len(facts.Issues))
	for _, issue := range facts.Issues {
		numbers = append(numbers, issue.Number)
	}
	return numbers
}

func roundLogRecords(t *testing.T, buf *roundLogBuffer) []map[string]any {
	t.Helper()
	text := strings.TrimSpace(buf.String())
	if text == "" {
		return nil
	}
	var records []map[string]any
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func roundLogCounts(records []map[string]any) map[string]int {
	counts := make(map[string]int)
	for _, record := range records {
		level, _ := record["level"].(string)
		counts[level]++
	}
	return counts
}

func roundFailingGH(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'not logged in' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write failing gh: %v", err)
	}
	return path
}

// TestRoundRunsSourcesConcurrently checks that all three sources start without
// waiting for each other.
func TestRoundRunsSourcesConcurrently(t *testing.T) {
	t.Parallel()

	clk := testclock.New(roundStart)
	m, id := roundModule(t, clk)
	started := make(chan Source, 3)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()

	for _, source := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		source := source
		m.register(part{
			source: source,
			name:   string(source) + "-part",
			read: func(ctx context.Context, _ roundInput) (apply, error) {
				started <- source
				select {
				case <-release:
					return nil, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		})
	}

	done := make(chan error, 1)
	var failed map[Source]string
	go func() {
		var err error
		failed, err = m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
		done <- err
	}()
	for range 3 {
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("sources did not all start concurrently")
		}
	}
	releaseAll()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("runRound did not return")
	}
	if len(failed) != 0 {
		t.Errorf("failed sources = %v, want none", failed)
	}
}

// TestRoundGitHubPartFailureKeepsOthers checks that one failing GitHub part
// does not stop the other parts, leaves an earlier ReadAt unchanged, and fails
// only the github source.
func TestRoundGitHubPartFailureKeepsOthers(t *testing.T) {
	t.Parallel()

	clk := testclock.New(roundStart)
	m, id := roundModule(t, clk)
	earlier := roundStart.Add(-time.Hour)
	roundSeedRead(t, m, id, SourceGitHub, earlier)

	names := []string{"issues", "comments", "pulls", "ci"}
	keys := []string{"issues.since", "comments.since", "pulls.since", "ci.since"}
	var order []string
	for i := range names {
		name := names[i]
		key := keys[i]
		m.register(part{
			source: SourceGitHub,
			name:   name,
			read: func(_ context.Context, _ roundInput) (apply, error) {
				order = append(order, name)
				if name == "comments" {
					return nil, readFailed("comments", errors.New("boom"))
				}
				return func(w *snapshotWriter) error {
					return w.SetPosition(key, name+"-done")
				}, nil
			},
		})
	}

	failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if len(failed) != 1 || failed[SourceGitHub] != "cannot read comments: boom" {
		t.Errorf("failed sources = %v, want github cannot read comments: boom", failed)
	}
	if strings.Join(order, ",") != "issues,comments,pulls,ci" {
		t.Errorf("part order = %v, want issues, comments, pulls, ci", order)
	}

	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		t.Fatalf("loadRound: %v", err)
	}
	for _, key := range []string{"issues.since", "pulls.since", "ci.since"} {
		if got := in.Positions.Get(key); got != strings.TrimSuffix(key, ".since")+"-done" {
			t.Errorf("position %s = %q", key, got)
		}
	}
	if got := in.Positions.Get("comments.since"); got != "" {
		t.Errorf("position comments.since = %q, want empty", got)
	}
	if got := in.Snapshot.ReadAt[SourceGitHub]; !got.Equal(earlier) {
		t.Errorf("Facts.ReadAt[github] = %v, want %v", got, earlier)
	}
	row := roundPosition(t, m, id, SourceGitHub)
	if !row.exists || row.readAt != timeText(earlier) || row.failures != 1 {
		t.Errorf("github position row = %+v, want read_at %q and failures 1", row, timeText(earlier))
	}
}

// TestRoundReadAt checks that a successful round stores the source start time
// as ReadAt and that the last part's snapshot rolls back together with ReadAt.
func TestRoundReadAt(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk)
		var order []string
		m.register(part{
			source: SourceRemote,
			name:   "first",
			read: func(_ context.Context, _ roundInput) (apply, error) {
				order = append(order, "first")
				clk.Advance(5 * time.Second)
				return nil, nil
			},
		})
		m.register(part{
			source: SourceRemote,
			name:   "second",
			read: func(_ context.Context, _ roundInput) (apply, error) {
				order = append(order, "second")
				return func(w *snapshotWriter) error {
					if err := w.SetPosition("remote.since", "done"); err != nil {
						return err
					}
					return roundWriteIssue(1)(w)
				}, nil
			},
		})

		failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if len(failed) != 0 {
			t.Errorf("failed sources = %v, want none", failed)
		}
		if strings.Join(order, ",") != "first,second" {
			t.Errorf("part order = %v, want first, second", order)
		}
		facts := roundFacts(t, m, id)
		if got := facts.ReadAt[SourceRemote]; !got.Equal(roundStart) {
			t.Errorf("ReadAt[remote] = %v, want %v", got, roundStart)
		}
		if len(facts.Issues) != 1 || facts.Issues[0].Number != 1 {
			t.Errorf("issues = %+v, want issue 1", facts.Issues)
		}
		in, err := m.loadRound(t.Context(), id)
		if err != nil {
			t.Fatalf("loadRound: %v", err)
		}
		if got := in.Positions.Get("remote.since"); got != "done" {
			t.Errorf("position remote.since = %q, want done", got)
		}
		row := roundPosition(t, m, id, SourceRemote)
		if !row.exists || row.readAt != timeText(roundStart) || row.failures != 0 {
			t.Errorf("remote position row = %+v, want read_at %q and failures 0", row, timeText(roundStart))
		}
	})

	t.Run("last part rollback", func(t *testing.T) {
		t.Parallel()
		fault := dbtest.NewWriteFault()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk, snapshotFaultModule(fault))
		m.register(part{
			source: SourceRemote,
			name:   "first",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})
		m.register(part{
			source: SourceRemote,
			name:   "second",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(2), nil
			},
		})
		// Writes: first issue, second issue, then sourceRead's positions insert.
		fault.Arm(3)
		failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: false})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		if len(failed) != 1 {
			t.Fatalf("failed sources = %v, want remote", failed)
		}
		if !strings.Contains(failed[SourceRemote], dbtest.ErrInjected.Error()) {
			t.Errorf("remote detail = %q, want injected write failure", failed[SourceRemote])
		}
		if numbers := roundIssueNumbers(t, m, id); len(numbers) != 1 || numbers[0] != 1 {
			t.Errorf("issues after rollback = %v, want [1]", numbers)
		}
		facts := roundFacts(t, m, id)
		if _, ok := facts.ReadAt[SourceRemote]; ok {
			t.Errorf("ReadAt[remote] = %v, want none after rollback", facts.ReadAt[SourceRemote])
		}
	})
}

// TestRoundAuthenticateFailure checks that a GitHub login failure runs no part,
// makes no request, reports the error text as detail, and leaves other sources working.
func TestRoundAuthenticateFailure(t *testing.T) {
	t.Parallel()

	clk := testclock.New(roundStart)
	server := fakegithub.New(t, clk.Now)
	badGH := roundFailingGH(t)
	m, id := roundModuleWith(t, Options{Clock: clk, GitHubAPI: server.URL(), GH: badGH})
	authErr := m.gh.Authenticate(t.Context())
	if authErr == nil {
		t.Fatal("Authenticate with failing gh succeeded")
	}

	var githubParts atomic.Int32
	for _, name := range []string{"issues", "comments", "pulls", "ci"} {
		m.register(part{
			source: SourceGitHub,
			name:   name,
			read: func(context.Context, roundInput) (apply, error) {
				githubParts.Add(1)
				return nil, nil
			},
		})
	}
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			return roundWriteIssue(1), nil
		},
	})

	failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if githubParts.Load() != 0 {
		t.Errorf("github parts ran %d times after Authenticate failed", githubParts.Load())
	}
	if len(server.Requests()) != 0 {
		t.Errorf("server received %d requests, want none", len(server.Requests()))
	}
	detail, ok := failed[SourceGitHub]
	if !ok {
		t.Fatalf("failed sources = %v, want github", failed)
	}
	if want := githubAuthenticateDetail(authErr); detail != want {
		t.Errorf("github detail = %q, want %q", detail, want)
	}
	if !strings.Contains(detail, "GitHub login problem") || strings.HasPrefix(detail, "cannot read ") {
		t.Errorf("github detail = %q, want login error text without read prefix", detail)
	}
	if numbers := roundIssueNumbers(t, m, id); len(numbers) != 1 || numbers[0] != 1 {
		t.Errorf("issues = %v, want [1] from remote", numbers)
	}
	facts := roundFacts(t, m, id)
	if got := facts.ReadAt[SourceRemote]; !got.Equal(roundStart) {
		t.Errorf("ReadAt[remote] = %v, want %v", got, roundStart)
	}
	if _, ok := facts.ReadAt[SourceGitHub]; ok {
		t.Errorf("ReadAt[github] = %v, want none", facts.ReadAt[SourceGitHub])
	}
	row := roundPosition(t, m, id, SourceGitHub)
	if !row.exists || row.readAt != "" || row.failures != 1 {
		t.Errorf("github position row = %+v, want read_at empty and failures 1", row)
	}
}

// TestRoundDetailMerging checks grouping by reason, joining What with commas,
// separating groups with semicolons, and keeping raw errors.
func TestRoundDetailMerging(t *testing.T) {
	t.Parallel()

	clk := testclock.New(roundStart)
	m, id := roundModule(t, clk)
	failures := []error{
		readFailed("issue", errors.New("login expired")),
		readFailed("comments", errors.New("login expired")),
		readFailed("PR", errors.New("timed out")),
		errors.New("custom failure"),
		readFailed("CI", errors.New("login expired")),
	}
	for i, failure := range failures {
		failure := failure
		m.register(part{
			source: SourceClone,
			name:   fmt.Sprintf("part-%d", i),
			read: func(context.Context, roundInput) (apply, error) {
				return nil, failure
			},
		})
	}

	failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: false})
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	want := "cannot read issue, comments, CI: login expired; cannot read PR: timed out; custom failure"
	if failed[SourceClone] != want {
		t.Errorf("clone detail = %q, want %q", failed[SourceClone], want)
	}
	if len(failed) != 1 {
		t.Errorf("failed sources = %v, want clone only", failed)
	}
}

// TestRoundPanicRecovery checks that a panicking part fails only its source,
// logs a stack, and does not stop other sources.
func TestRoundPanicRecovery(t *testing.T) {
	t.Parallel()

	t.Run("read panic", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk)
		logs := &roundLogBuffer{}
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				panic("read boom")
			},
		})
		m.register(part{
			source: SourceClone,
			name:   "clone",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})

		failed, err := m.runRound(roundContext(t.Context(), logs), id, roundOptions{Scheduled: true})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		detail, ok := failed[SourceRemote]
		if !ok || !strings.Contains(detail, "read boom") {
			t.Errorf("failed sources = %v, want remote containing read boom", failed)
		}
		if _, ok := failed[SourceClone]; ok {
			t.Errorf("clone failed: %v", failed[SourceClone])
		}
		facts := roundFacts(t, m, id)
		if len(facts.Issues) != 1 {
			t.Errorf("issues = %+v, want issue 1 from clone", facts.Issues)
		}
		if got := facts.ReadAt[SourceClone]; !got.Equal(roundStart) {
			t.Errorf("ReadAt[clone] = %v, want %v", got, roundStart)
		}
		assertRoundPanicLog(t, roundLogRecords(t, logs))
	})

	t.Run("apply panic", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk)
		logs := &roundLogBuffer{}
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				return func(*snapshotWriter) error {
					panic("apply boom")
				}, nil
			},
		})
		m.register(part{
			source: SourceClone,
			name:   "clone",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})

		failed, err := m.runRound(roundContext(t.Context(), logs), id, roundOptions{Scheduled: true})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		detail, ok := failed[SourceRemote]
		if !ok || !strings.Contains(detail, "apply boom") {
			t.Errorf("failed sources = %v, want remote containing apply boom", failed)
		}
		if _, ok := failed[SourceClone]; ok {
			t.Errorf("clone failed: %v", failed[SourceClone])
		}
		if numbers := roundIssueNumbers(t, m, id); len(numbers) != 1 || numbers[0] != 1 {
			t.Errorf("issues = %v, want [1] from clone", numbers)
		}
		facts := roundFacts(t, m, id)
		if got := facts.ReadAt[SourceClone]; !got.Equal(roundStart) {
			t.Errorf("ReadAt[clone] = %v, want %v", got, roundStart)
		}
		assertRoundPanicLog(t, roundLogRecords(t, logs))
	})
}

func assertRoundPanicLog(t *testing.T, records []map[string]any) {
	t.Helper()
	found := false
	for _, record := range records {
		stack, _ := record["stack"].(string)
		if stack == "" {
			continue
		}
		if strings.Contains(stack, "goroutine") {
			found = true
		}
	}
	if !found {
		t.Errorf("logs have no panic stack: %v", records)
	}
}

// TestRoundCancellation checks that canceling the context stops the round
// without recording a source failure or running later parts.
func TestRoundCancellation(t *testing.T) {
	t.Parallel()

	t.Run("during part", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk)
		logs := &roundLogBuffer{}
		ctx, cancel := context.WithCancel(roundContext(t.Context(), logs))
		defer cancel()
		started := make(chan struct{})
		var laterRan atomic.Bool
		m.register(part{
			source: SourceRemote,
			name:   "first",
			read: func(ctx context.Context, _ roundInput) (apply, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		m.register(part{
			source: SourceRemote,
			name:   "later",
			read: func(context.Context, roundInput) (apply, error) {
				laterRan.Store(true)
				return nil, nil
			},
		})

		done := make(chan error, 1)
		var failed map[Source]string
		go func() {
			var err error
			failed, err = m.runRound(ctx, id, roundOptions{Scheduled: true})
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("part did not start")
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runRound after cancel: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("runRound did not return after cancel")
		}
		if len(failed) != 0 {
			t.Errorf("failed sources after cancel = %v, want none", failed)
		}
		if laterRan.Load() {
			t.Error("later part ran after cancel")
		}
		if row := roundPosition(t, m, id, SourceRemote); row.exists {
			t.Errorf("position row after cancel = %+v, want none", row)
		}
		if counts := roundLogCounts(roundLogRecords(t, logs)); counts["WARN"] != 0 || counts["ERROR"] != 0 {
			t.Errorf("log counts after cancel = %v, want no warnings or errors", counts)
		}
	})

	t.Run("before run", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk)
		ctx, cancel := context.WithCancel(roundContext(t.Context(), nil))
		cancel()
		var ran atomic.Bool
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				ran.Store(true)
				return nil, nil
			},
		})
		before := dbtest.Dump(t, m.db)
		failed, err := m.runRound(ctx, id, roundOptions{Scheduled: true})
		if err != nil {
			t.Fatalf("runRound with canceled context: %v", err)
		}
		if len(failed) != 0 {
			t.Errorf("failed sources = %v, want none", failed)
		}
		if ran.Load() {
			t.Error("part ran with canceled context")
		}
		if after := dbtest.Dump(t, m.db); after != before {
			t.Errorf("database changed on canceled round\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestRoundWriteFaults checks that failing each write statement makes the
// source fail, rolls back its transaction, and keeps parts already committed.
func TestRoundWriteFaults(t *testing.T) {
	t.Parallel()

	t.Run("single part fail each write", func(t *testing.T) {
		t.Parallel()
		fault := dbtest.NewWriteFault()
		clk := testclock.New(roundStart)
		m, id := roundModule(t, clk, snapshotFaultModule(fault))
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})

		dbtest.FailEachWrite(t, m.db, fault, func() error {
			failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: false})
			if err != nil {
				return err
			}
			if len(failed) != 0 {
				return fmt.Errorf("source failed: %v", failed)
			}
			return nil
		})
		if numbers := roundIssueNumbers(t, m, id); len(numbers) != 1 || numbers[0] != 1 {
			t.Errorf("issues after FailEachWrite = %v, want [1]", numbers)
		}
		facts := roundFacts(t, m, id)
		if got := facts.ReadAt[SourceRemote]; !got.Equal(roundStart) {
			t.Errorf("ReadAt[remote] = %v, want %v", got, roundStart)
		}
	})

	// Each write statement of a two-part successful source is failed in turn.
	for n := 1; n <= 4; n++ {
		n := n
		t.Run(fmt.Sprintf("multi part write %d", n), func(t *testing.T) {
			t.Parallel()
			fault := dbtest.NewWriteFault()
			clk := testclock.New(roundStart)
			m, id := roundModule(t, clk, snapshotFaultModule(fault))
			m.register(part{
				source: SourceRemote,
				name:   "first",
				read: func(context.Context, roundInput) (apply, error) {
					return roundWriteIssue(1), nil
				},
			})
			m.register(part{
				source: SourceRemote,
				name:   "second",
				read: func(context.Context, roundInput) (apply, error) {
					return roundWriteIssue(2), nil
				},
			})
			fault.Arm(n)
			failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
			if err != nil {
				t.Fatalf("runRound: %v", err)
			}
			if !fault.Fired() {
				t.Fatal("write fault did not fire")
			}
			if len(failed) != 1 {
				t.Fatalf("failed sources = %v, want remote", failed)
			}
			if !strings.Contains(failed[SourceRemote], dbtest.ErrInjected.Error()) {
				t.Errorf("remote detail = %q, want injected failure", failed[SourceRemote])
			}
			wantIssues := []int{1}
			if n == 1 {
				wantIssues = []int{2}
			}
			if numbers := roundIssueNumbers(t, m, id); fmt.Sprint(numbers) != fmt.Sprint(wantIssues) {
				t.Errorf("issues after failed write %d = %v, want %v", n, numbers, wantIssues)
			}
			facts := roundFacts(t, m, id)
			if _, ok := facts.ReadAt[SourceRemote]; ok {
				t.Errorf("ReadAt[remote] = %v, want none", facts.ReadAt[SourceRemote])
			}
			row := roundPosition(t, m, id, SourceRemote)
			if !row.exists || row.readAt != "" || row.failures != 1 {
				t.Errorf("remote position row = %+v, want failures 1 and no read_at", row)
			}
		})
	}

	t.Run("source failure write with open outage", func(t *testing.T) {
		t.Parallel()
		for n := 1; n <= 3; n++ {
			n := n
			t.Run(fmt.Sprintf("write %d", n), func(t *testing.T) {
				t.Parallel()
				fault := dbtest.NewWriteFault()
				clk := testclock.New(roundStart)
				m, id := roundModule(t, clk, snapshotFaultModule(fault))
				roundSeedFailures(t, m, id, SourceRemote, 3)
				m.register(part{
					source: SourceRemote,
					name:   "first",
					read: func(context.Context, roundInput) (apply, error) {
						return nil, readFailed("issue", errors.New("read failed"))
					},
				})
				m.register(part{
					source: SourceRemote,
					name:   "second",
					read: func(context.Context, roundInput) (apply, error) {
						return roundWriteIssue(1), nil
					},
				})

				fault.Arm(n)
				failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
				if !fault.Fired() {
					t.Fatal("write fault did not fire")
				}
				if len(failed) != 1 {
					t.Fatalf("failed sources = %v, want remote", failed)
				}
				switch n {
				case 1:
					if err != nil {
						t.Fatalf("runRound: %v", err)
					}
					if got := failed[SourceRemote]; got != "cannot read issue: read failed; dbtest: injected write failure" {
						t.Errorf("remote detail = %q", got)
					}
					if numbers := roundIssueNumbers(t, m, id); len(numbers) != 0 {
						t.Errorf("issues = %v, want none", numbers)
					}
					row := roundPosition(t, m, id, SourceRemote)
					if row.failures != 4 {
						t.Errorf("failures = %d, want 4", row.failures)
					}
				case 2, 3:
					if err == nil {
						t.Fatal("runRound error = nil, want source failure write error")
					}
					if got := failed[SourceRemote]; got != "cannot read issue: read failed" {
						t.Errorf("remote detail = %q", got)
					}
					if numbers := roundIssueNumbers(t, m, id); len(numbers) != 1 || numbers[0] != 1 {
						t.Errorf("issues = %v, want [1] kept", numbers)
					}
					row := roundPosition(t, m, id, SourceRemote)
					if row.failures != 3 {
						t.Errorf("failures = %d, want 3 unchanged", row.failures)
					}
					outages, outageErr := m.Outages(m.db, id, time.Time{})
					if outageErr != nil {
						t.Fatalf("Outages: %v", outageErr)
					}
					if len(outages) != 1 || outages[0].Detail != "old detail" {
						t.Errorf("outages = %+v, want one unchanged outage", outages)
					}
				}
			})
		}
	})

	t.Run("source failure insert outage", func(t *testing.T) {
		t.Parallel()
		for n := 1; n <= 2; n++ {
			n := n
			t.Run(fmt.Sprintf("write %d", n), func(t *testing.T) {
				t.Parallel()
				fault := dbtest.NewWriteFault()
				clk := testclock.New(roundStart)
				m, id := roundModule(t, clk, snapshotFaultModule(fault))
				roundSeedFailures(t, m, id, SourceRemote, 2)
				m.register(part{
					source: SourceRemote,
					name:   "remote",
					read: func(context.Context, roundInput) (apply, error) {
						return nil, readFailed("issue", errors.New("read failed"))
					},
				})

				fault.Arm(n)
				failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
				if !fault.Fired() {
					t.Fatal("write fault did not fire")
				}
				if err == nil {
					t.Fatal("runRound error = nil, want source failure write error")
				}
				if len(failed) != 1 || failed[SourceRemote] != "cannot read issue: read failed" {
					t.Errorf("failed sources = %v, want remote read failed", failed)
				}
				row := roundPosition(t, m, id, SourceRemote)
				if row.failures != 2 {
					t.Errorf("failures = %d, want 2 unchanged", row.failures)
				}
				outages, outageErr := m.Outages(m.db, id, time.Time{})
				if outageErr != nil {
					t.Fatalf("Outages: %v", outageErr)
				}
				if len(outages) != 0 {
					t.Errorf("outages = %+v, want none after rollback", outages)
				}
			})
		}
	})
}

// TestRoundSkipsSources checks that skipped sources and sources with no parts
// are not read, failed, or authenticated.
func TestRoundSkipsSources(t *testing.T) {
	t.Parallel()

	t.Run("skip github", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModuleWith(t, Options{Clock: clk, GH: "/nonexistent/devflow-gh"})
		var githubRan atomic.Bool
		m.register(part{
			source: SourceGitHub,
			name:   "issues",
			read: func(context.Context, roundInput) (apply, error) {
				githubRan.Store(true)
				return nil, nil
			},
		})
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})

		failed, err := m.runRound(roundContext(t.Context(), nil), id,
			roundOptions{Scheduled: true, Skip: map[Source]bool{SourceGitHub: true}})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if len(failed) != 0 {
			t.Errorf("failed sources = %v, want none", failed)
		}
		if githubRan.Load() {
			t.Error("skipped github part ran")
		}
		facts := roundFacts(t, m, id)
		if _, ok := facts.ReadAt[SourceGitHub]; ok {
			t.Errorf("ReadAt[github] = %v, want none", facts.ReadAt[SourceGitHub])
		}
		if got := facts.ReadAt[SourceRemote]; !got.Equal(roundStart) {
			t.Errorf("ReadAt[remote] = %v, want %v", got, roundStart)
		}
	})

	t.Run("source without parts", func(t *testing.T) {
		t.Parallel()
		clk := testclock.New(roundStart)
		m, id := roundModuleWith(t, Options{Clock: clk, GH: "/nonexistent/devflow-gh"})
		m.register(part{
			source: SourceRemote,
			name:   "remote",
			read: func(context.Context, roundInput) (apply, error) {
				return roundWriteIssue(1), nil
			},
		})

		failed, err := m.runRound(roundContext(t.Context(), nil), id, roundOptions{Scheduled: true})
		if err != nil {
			t.Fatalf("runRound: %v", err)
		}
		if len(failed) != 0 {
			t.Errorf("failed sources = %v, want none", failed)
		}
		facts := roundFacts(t, m, id)
		if _, ok := facts.ReadAt[SourceGitHub]; ok {
			t.Errorf("ReadAt[github] = %v, want none", facts.ReadAt[SourceGitHub])
		}
		if _, ok := facts.ReadAt[SourceClone]; ok {
			t.Errorf("ReadAt[clone] = %v, want none", facts.ReadAt[SourceClone])
		}
	})
}

// TestRoundLogs checks the round info record, per-source warning, duration from
// the injected clock, and absence of credentials.
func TestRoundLogs(t *testing.T) {
	t.Parallel()

	clk := testclock.New(roundStart)
	m, id := roundModule(t, clk)
	logs := &roundLogBuffer{}
	m.register(part{
		source: SourceGitHub,
		name:   "issues",
		read: func(context.Context, roundInput) (apply, error) {
			return nil, nil
		},
	})
	m.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(context.Context, roundInput) (apply, error) {
			clk.Advance(3 * time.Second)
			return nil, readFailed("issue", errors.New("login expired"))
		},
	})

	failed, err := m.runRound(roundContext(t.Context(), logs), id, roundOptions{Scheduled: false})
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if len(failed) != 1 || failed[SourceRemote] != "cannot read issue: login expired" {
		t.Errorf("failed sources = %v", failed)
	}
	rawLogs := logs.String()
	if strings.Contains(rawLogs, "devflow-test-token") {
		t.Error("logs contain the GitHub credential")
	}
	records := roundLogRecords(t, logs)
	counts := roundLogCounts(records)
	if counts["INFO"] != 1 || counts["WARN"] != 1 {
		t.Fatalf("log counts = %v, want one INFO and one WARN", counts)
	}
	var info, warn map[string]any
	for _, record := range records {
		switch record["level"] {
		case "INFO":
			info = record
		case "WARN":
			warn = record
		}
	}
	if info == nil {
		t.Fatal("no INFO record")
	}
	if info["msg"] != "observation round" || info["project"] != "example/app" {
		t.Errorf("info record = %v, want observation round for example/app", info)
	}
	if duration, ok := info["duration"].(float64); !ok || duration != float64(3*time.Second) {
		t.Errorf("info duration = %v, want %v", info["duration"], 3*time.Second)
	}
	failedSources, ok := info["failed_sources"].([]any)
	if !ok || len(failedSources) != 1 || failedSources[0] != string(SourceRemote) {
		t.Errorf("info failed_sources = %v, want [remote]", info["failed_sources"])
	}
	if warn == nil {
		t.Fatal("no WARN record")
	}
	if warn["source"] != string(SourceRemote) || warn["detail"] != "cannot read issue: login expired" {
		t.Errorf("warn record = %v", warn)
	}
}
