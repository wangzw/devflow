package external

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var changesStart = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func newChangesModule(t *testing.T, extra ...core.Module) (*module, *testclock.Clock) {
	t.Helper()
	clk := testclock.New(changesStart)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute}, extra...)
	return m, clk
}

func newChangesProject(t *testing.T, m *module, name string) ProjectID {
	t.Helper()
	return addProject(t, m, Project{
		Name:         name,
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: changesStart,
	}, "")
}

func emitChange(t *testing.T, m *module, id ProjectID, kind string, at time.Time, data any) {
	t.Helper()
	err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.Emit(kind, at, data)
	}, nil)
	if err != nil {
		t.Fatalf("Emit(%s): %v", kind, err)
	}
}

func requireSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("subscriber channel has no signal")
	}
}

func requireNoSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("subscriber channel unexpectedly signaled")
	default:
	}
}

func readChanges(t *testing.T, m *module, after int64, limit int) []Change {
	t.Helper()
	changes, err := m.Changes(m.db, after, limit)
	if err != nil {
		t.Fatalf("Changes(%d, %d): %v", after, limit, err)
	}
	return changes
}

// TestChangesSequenceAndPaging checks sequence order across projects, paging,
// limit validation, and that committed sequence numbers are not reused.
func TestChangesSequenceAndPaging(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	first := newChangesProject(t, m, "owner/first")
	second := newChangesProject(t, m, "owner/second")

	next := func() time.Time {
		clk.Advance(time.Minute)
		return clk.Now()
	}
	t1 := clk.Now()
	t2 := next()
	t3 := next()
	t4 := next()
	t5 := next()
	emitChange(t, m, first, ChangeIssueComment, t1, IssueCommentData{Issue: 1, CommentID: 11, Author: "a", Body: "b", URL: "u"})
	emitChange(t, m, second, ChangeTargetMoved, t2, TargetMovedData{From: "a", To: "b"})
	emitChange(t, m, first, ChangeTargetCIFinished, t3, TargetCIFinishedData{
		Commit: "c3", Attempt: 1, StartedAt: t3.Add(time.Second), FinishedAt: t3.Add(2 * time.Second),
	})
	emitChange(t, m, second, ChangeTargetCIRecovered, t4, TargetCIRecoveredData{Commit: "c4"})
	emitChange(t, m, first, ChangeTargetCIFailed, t5, TargetCIFailedData{Commit: "c5", Failed: []string{"test"}, URL: "u"})

	all := readChanges(t, m, 0, 100)
	if len(all) != 5 {
		t.Fatalf("all change count = %d, want 5", len(all))
	}
	wantProjects := []ProjectID{first, second, first, second, first}
	wantKinds := []string{
		ChangeIssueComment, ChangeTargetMoved, ChangeTargetCIFinished,
		ChangeTargetCIRecovered, ChangeTargetCIFailed,
	}
	for i, c := range all {
		if c.Seq != int64(i+1) {
			t.Errorf("change %d seq = %d, want %d", i, c.Seq, i+1)
		}
		if c.ProjectID != wantProjects[i] {
			t.Errorf("change %d project = %d, want %d", i, c.ProjectID, wantProjects[i])
		}
		if c.Kind != wantKinds[i] {
			t.Errorf("change %d kind = %q, want %q", i, c.Kind, wantKinds[i])
		}
		if c.At.Location() != time.UTC {
			t.Errorf("change %d at location = %v, want UTC", i, c.At.Location())
		}
	}

	page := readChanges(t, m, 0, 2)
	if seqs(page) != "1,2" {
		t.Fatalf("first page = %v, want seq 1,2", seqs(page))
	}
	page = readChanges(t, m, 2, 2)
	if seqs(page) != "3,4" {
		t.Fatalf("second page = %v, want seq 3,4", seqs(page))
	}
	page = readChanges(t, m, 4, 2)
	if seqs(page) != "5" {
		t.Fatalf("third page = %v, want seq 5", seqs(page))
	}
	if rest := readChanges(t, m, 5, 2); len(rest) != 0 {
		t.Fatalf("changes after 5 = %v, want none", seqs(rest))
	}
	if far := readChanges(t, m, 100, 5); len(far) != 0 {
		t.Fatalf("changes after 100 = %v, want none", seqs(far))
	}
	if large := readChanges(t, m, 2, 100); len(large) != 3 || large[0].Seq != 3 || large[2].Seq != 5 {
		t.Fatalf("changes after 2 with large limit = %v, want seq 3,4,5", seqs(large))
	}
	for _, limit := range []int{0, -1} {
		got, err := m.Changes(m.db, 0, limit)
		if err == nil {
			t.Errorf("Changes with limit %d returned no error", limit)
		}
		if len(got) != 0 {
			t.Errorf("Changes with limit %d returned %d changes", limit, len(got))
		}
	}

	if err := m.db.Exec(`DELETE FROM external_changes WHERE seq = ?`, int64(5)).Error; err != nil {
		t.Fatalf("delete seq 5: %v", err)
	}
	emitChange(t, m, first, ChangeTargetCIRecovered, clk.Now(), TargetCIRecoveredData{Commit: "c6"})
	tail := readChanges(t, m, 4, 10)
	if seqs(tail) != "6" {
		t.Fatalf("change after deleting max row = %v, want seq 6", seqs(tail))
	}
}

func seqs(changes []Change) string {
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = strconv.FormatInt(c.Seq, 10)
	}
	return strings.Join(parts, ",")
}

// TestChangesDataKeysAndUTC checks every change kind accepts values and
// pointers, serializes the designed keys, and stores times in UTC.
func TestChangesDataKeysAndUTC(t *testing.T) {
	t.Parallel()
	m, _ := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")

	zone := time.FixedZone("UTC+8", 8*3600)
	started := time.Date(2026, 12, 17, 18, 30, 0, 123456789, zone)
	finished := time.Date(2026, 12, 17, 18, 35, 30, 987654321, zone)
	at := time.Date(2026, 12, 17, 18, 40, 0, 0, zone)

	issue := IssueCommentData{Issue: 42, CommentID: 9001, Author: "engineer-1", Body: "looks good", URL: "https://example.test/issues/42#issuecomment-9001"}
	moved := TargetMovedData{From: "0123456789abcdef0123456789abcdef01234567", To: "89abcdef0123456789abcdef0123456789abcdef", Forced: true}
	ciFinished := TargetCIFinishedData{Commit: "0123456789abcdef0123456789abcdef01234567", Attempt: 2, StartedAt: started, FinishedAt: finished}
	ciFailed := TargetCIFailedData{Commit: "0123456789abcdef0123456789abcdef01234567", Failed: []string{"test", "lint"}, URL: "https://example.test/runs/12345"}
	recovered := TargetCIRecoveredData{Commit: "0123456789abcdef0123456789abcdef01234567"}

	tests := []struct {
		name   string
		kind   string
		value  any
		ptr    any
		keys   []string
		decode func() any
		want   any
	}{
		{
			name:   "issue-comment",
			kind:   ChangeIssueComment,
			value:  issue,
			ptr:    &issue,
			keys:   []string{"issue", "comment_id", "author", "body", "url"},
			decode: func() any { return &IssueCommentData{} },
			want:   &issue,
		},
		{
			name:   "target-moved",
			kind:   ChangeTargetMoved,
			value:  moved,
			ptr:    &moved,
			keys:   []string{"from", "to", "forced"},
			decode: func() any { return &TargetMovedData{} },
			want:   &moved,
		},
		{
			name:   "target-ci-finished",
			kind:   ChangeTargetCIFinished,
			value:  ciFinished,
			ptr:    &ciFinished,
			keys:   []string{"commit", "attempt", "started_at", "finished_at"},
			decode: func() any { return &TargetCIFinishedData{} },
			want: &TargetCIFinishedData{
				Commit: ciFinished.Commit, Attempt: ciFinished.Attempt,
				StartedAt: started.UTC(), FinishedAt: finished.UTC(),
			},
		},
		{
			name:   "target-ci-failed",
			kind:   ChangeTargetCIFailed,
			value:  ciFailed,
			ptr:    &ciFailed,
			keys:   []string{"commit", "failed", "url"},
			decode: func() any { return &TargetCIFailedData{} },
			want:   &ciFailed,
		},
		{
			name:   "target-ci-recovered",
			kind:   ChangeTargetCIRecovered,
			value:  recovered,
			ptr:    &recovered,
			keys:   []string{"commit"},
			decode: func() any { return &TargetCIRecoveredData{} },
			want:   &recovered,
		},
	}

	for _, tc := range tests {
		emitChange(t, m, id, tc.kind, at, tc.value)
		emitChange(t, m, id, tc.kind, at, tc.ptr)
	}

	changes := readChanges(t, m, 0, 100)
	if len(changes) != 2*len(tests) {
		t.Fatalf("change count = %d, want %d", len(changes), 2*len(tests))
	}
	for i, tc := range tests {
		for j, change := range changes[2*i : 2*i+2] {
			label := tc.name + []string{" value", " pointer"}[j]
			if change.Kind != tc.kind {
				t.Errorf("%s kind = %q, want %q", label, change.Kind, tc.kind)
			}
			if !change.At.Equal(at) || change.At.Location() != time.UTC {
				t.Errorf("%s at = %v (%v), want %v in UTC", label, change.At, change.At.Location(), at)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(change.Data, &fields); err != nil {
				t.Fatalf("%s data is not JSON object: %v (%s)", label, err, change.Data)
			}
			gotKeys := make([]string, 0, len(fields))
			for key := range fields {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			wantKeys := slices.Clone(tc.keys)
			slices.Sort(wantKeys)
			if !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("%s keys = %v, want %v", label, gotKeys, wantKeys)
			}
			if tc.kind == ChangeTargetCIFinished {
				for _, key := range []string{"started_at", "finished_at"} {
					var raw string
					if err := json.Unmarshal(fields[key], &raw); err != nil {
						t.Errorf("%s %s not a string: %v", label, key, err)
					}
					if len(raw) == 0 || raw[len(raw)-1] != 'Z' {
						t.Errorf("%s %s = %q, want UTC with Z suffix", label, key, raw)
					}
				}
			}
			decoded := tc.decode()
			if err := json.Unmarshal(change.Data, decoded); err != nil {
				t.Fatalf("%s unmarshal: %v", label, err)
			}
			if !reflect.DeepEqual(decoded, tc.want) {
				t.Errorf("%s decoded = %#v, want %#v", label, decoded, tc.want)
			}
		}
		if string(changes[2*i].Data) != string(changes[2*i+1].Data) {
			t.Errorf("%s value and pointer encoded differently: %s vs %s", tc.name, changes[2*i].Data, changes[2*i+1].Data)
		}
	}
}

// TestChangesZeroAtRoundTrip checks a change emitted with a zero time comes
// back with a zero time.
func TestChangesZeroAtRoundTrip(t *testing.T) {
	t.Parallel()
	m, _ := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")

	emitChange(t, m, id, ChangeTargetMoved, time.Time{}, TargetMovedData{From: "a", To: "b"})
	changes := readChanges(t, m, 0, 10)
	if len(changes) != 1 {
		t.Fatalf("change count = %d, want 1", len(changes))
	}
	if !changes[0].At.IsZero() {
		t.Fatalf("at = %v, want zero", changes[0].At)
	}
}

// TestChangesEmitRejectsMismatch checks emitting a data type that does not
// match the kind, an unknown kind, or a nil data returns an error without
// writing a change or waking subscribers.
func TestChangesEmitRejectsMismatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		kind string
		data any
	}{
		{"issue-comment with moved", ChangeIssueComment, TargetMovedData{}},
		{"target-moved with issue-comment", ChangeTargetMoved, IssueCommentData{}},
		{"target-ci-finished with failed", ChangeTargetCIFinished, TargetCIFailedData{}},
		{"target-ci-failed with recovered", ChangeTargetCIFailed, TargetCIRecoveredData{}},
		{"target-ci-recovered with finished", ChangeTargetCIRecovered, TargetCIFinishedData{}},
		{"unknown kind", "unknown-kind", IssueCommentData{}},
		{"nil data", ChangeIssueComment, nil},
		{"nil pointer", ChangeTargetMoved, (*TargetMovedData)(nil)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, clk := newChangesModule(t)
			id := newChangesProject(t, m, "owner/repo")
			ch := m.Subscribe()
			err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
				return w.Emit(tc.kind, clk.Now(), tc.data)
			}, nil)
			if err == nil {
				t.Fatal("Emit returned no error")
			}
			requireNoSignal(t, ch)
			if changes := readChanges(t, m, 0, 10); len(changes) != 0 {
				t.Fatalf("changes after rejected emit = %v, want none", seqs(changes))
			}
		})
	}
}

// TestChangesRollbackLeavesNoChangeOrWake checks a transaction that emits a
// change and then fails leaves no change and sends no wakeup.
func TestChangesRollbackLeavesNoChangeOrWake(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	ch := m.Subscribe()
	boom := errors.New("boom")

	err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		if err := w.Emit(ChangeTargetMoved, clk.Now(), TargetMovedData{From: "a", To: "b"}); err != nil {
			return err
		}
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("commitPart apply error = %v, want %v", err, boom)
	}
	requireNoSignal(t, ch)
	if changes := readChanges(t, m, 0, 10); len(changes) != 0 {
		t.Fatalf("changes after failed apply = %v, want none", seqs(changes))
	}

	err = m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		return w.Emit(ChangeTargetMoved, clk.Now(), TargetMovedData{From: "a", To: "b"})
	}, func(*gorm.DB) error {
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("commitPart then error = %v, want %v", err, boom)
	}
	requireNoSignal(t, ch)
	if changes := readChanges(t, m, 0, 10); len(changes) != 0 {
		t.Fatalf("changes after failed then = %v, want none", seqs(changes))
	}
}

// TestChangesCommitFailureLeavesNoWake checks that a transaction whose commit
// fails after emitting a change sends no wakeup and leaves no change.
func TestChangesCommitFailureLeavesNoWake(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	ch := m.Subscribe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := m.commitPart(ctx, id, func(w *snapshotWriter) error {
		return w.Emit(ChangeTargetMoved, clk.Now(), TargetMovedData{From: "a", To: "b"})
	}, func(*gorm.DB) error {
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("commitPart with a cancelled context returned nil, want commit error")
	}
	requireNoSignal(t, ch)
	if changes := readChanges(t, m, 0, 10); len(changes) != 0 {
		t.Fatalf("changes after failed commit = %v, want none", seqs(changes))
	}
}

// TestChangesOnlyCommitPartWakes checks a commit that emits nothing and a
// direct database insert do not wake subscribers.
func TestChangesOnlyCommitPartWakes(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	ch := m.Subscribe()

	if err := m.commitPart(t.Context(), id, func(*snapshotWriter) error { return nil }, nil); err != nil {
		t.Fatalf("commitPart without emit: %v", err)
	}
	requireNoSignal(t, ch)

	if err := m.db.Exec(
		`INSERT INTO external_changes (project_id, kind, at, data) VALUES (?, ?, ?, ?)`,
		id, ChangeTargetMoved, timeText(clk.Now()), `{"from":"a","to":"b","forced":false}`,
	).Error; err != nil {
		t.Fatalf("direct insert: %v", err)
	}
	requireNoSignal(t, ch)
	if changes := readChanges(t, m, 0, 10); len(changes) != 1 {
		t.Fatalf("changes after direct insert = %v, want one", seqs(changes))
	}

	if err := m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
		_ = w.Emit(ChangeIssueComment, clk.Now(), TargetMovedData{})
		return nil
	}, nil); err != nil {
		t.Fatalf("commitPart with rejected emit: %v", err)
	}
	requireNoSignal(t, ch)
	if changes := readChanges(t, m, 0, 10); len(changes) != 1 {
		t.Fatalf("changes after rejected emit = %v, want one", seqs(changes))
	}
}

// TestSubscribeWakesAllSubscribers checks every subscriber gets a new
// capacity-1 channel and each commit wakes all current subscribers.
func TestSubscribeWakesAllSubscribers(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	channels := []<-chan struct{}{m.Subscribe(), m.Subscribe(), m.Subscribe()}
	for i, ch := range channels {
		if cap(ch) != 1 {
			t.Errorf("channel %d capacity = %d, want 1", i, cap(ch))
		}
		for j := 0; j < i; j++ {
			if ch == channels[j] {
				t.Errorf("Subscribe reused channel %d for %d", j, i)
			}
		}
		requireNoSignal(t, ch)
	}

	emitChange(t, m, id, ChangeTargetMoved, clk.Now(), TargetMovedData{From: "a", To: "b"})
	for _, ch := range channels {
		requireSignal(t, ch)
		requireNoSignal(t, ch)
	}

	late := m.Subscribe()
	requireNoSignal(t, late)
	emitChange(t, m, id, ChangeTargetMoved, clk.Now(), TargetMovedData{From: "b", To: "c"})
	for _, ch := range append(channels, late) {
		requireSignal(t, ch)
	}
}

// TestSubscribeUnreadChannelDoesNotBlockWriter checks a full subscriber
// channel does not block commits and coalesces wakeups.
func TestSubscribeUnreadChannelDoesNotBlockWriter(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	unread := m.Subscribe()

	commitWithTimeout := func() {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			done <- m.commitPart(t.Context(), id, func(w *snapshotWriter) error {
				return w.Emit(ChangeTargetMoved, clk.Now(), TargetMovedData{From: "a", To: "b"})
			}, nil)
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("commitPart: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("commit blocked while subscriber channel was not read")
		}
	}
	commitWithTimeout()
	commitWithTimeout()

	requireSignal(t, unread)
	requireNoSignal(t, unread)
	if changes := readChanges(t, m, 0, 10); len(changes) != 2 {
		t.Fatalf("changes after two commits = %v, want two", seqs(changes))
	}
}

// TestChangesReadableWhenWoken checks a change is already readable from the
// database when the wakeup signal is received.
func TestChangesReadableWhenWoken(t *testing.T) {
	t.Parallel()
	m, clk := newChangesModule(t)
	id := newChangesProject(t, m, "owner/repo")
	ch := m.Subscribe()
	at := clk.Now()

	emitChange(t, m, id, ChangeTargetMoved, at, TargetMovedData{From: "old", To: "new", Forced: true})
	requireSignal(t, ch)

	changes := readChanges(t, m, 0, 10)
	if len(changes) != 1 {
		t.Fatalf("changes when woken = %v, want one", seqs(changes))
	}
	change := changes[0]
	if change.Seq != 1 || change.ProjectID != id || change.Kind != ChangeTargetMoved || !change.At.Equal(at) {
		t.Fatalf("change when woken = %+v", change)
	}
	var data TargetMovedData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if data != (TargetMovedData{From: "old", To: "new", Forced: true}) {
		t.Fatalf("data when woken = %+v", data)
	}
}
