package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

var schedulerBase = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

type schedulerTestLogger struct {
	logger *slog.Logger
}

func (l schedulerTestLogger) Named(name string) *slog.Logger {
	return l.logger.With("module", name)
}

func (l schedulerTestLogger) Redaction() speedlog.Redaction {
	return schedulerTestRedaction{}
}

type schedulerTestRedaction struct{}

func (schedulerTestRedaction) AddKeys(...string) {}

func (schedulerTestRedaction) AddPattern(string, speedlog.Matcher) {}

func schedulerRegistryWith(w io.Writer) *core.Registry {
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-scheduler-logger",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
	})
	logger := slog.New(slog.NewTextHandler(w, nil))
	reg.Supply(schedulerTestLogger{logger: logger}, "test-scheduler-logger")
	return reg
}

func schedulerTestRegistry() *core.Registry {
	return schedulerRegistryWith(io.Discard)
}

func startSchedulerForTest(t *testing.T, m *module, ctx context.Context) {
	t.Helper()
	if err := m.startScheduler(ctx, schedulerTestRegistry()); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	t.Cleanup(m.stopScheduler)
}

type schedulerEvent struct {
	Project ProjectID
	Source  Source
	At      time.Time
}

type schedulerRecorder struct {
	clk    *testclock.Clock
	events chan schedulerEvent

	mu        sync.Mutex
	list      []schedulerEvent
	active    int
	maxActive int
}

func newSchedulerRecorder(clk *testclock.Clock) *schedulerRecorder {
	return &schedulerRecorder{
		clk:    clk,
		events: make(chan schedulerEvent, 512),
	}
}

func (r *schedulerRecorder) begin(source Source, project ProjectID) {
	event := schedulerEvent{Project: project, Source: source, At: r.clk.Now()}
	r.mu.Lock()
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	r.list = append(r.list, event)
	r.mu.Unlock()
	r.events <- event
}

func (r *schedulerRecorder) end() {
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
}

func (r *schedulerRecorder) part(source Source, name string, perform func(context.Context, roundInput) error) part {
	return part{
		source: source,
		name:   name,
		read: func(ctx context.Context, in roundInput) (apply, error) {
			r.begin(source, in.Project.ID)
			defer r.end()
			if perform != nil {
				if err := perform(ctx, in); err != nil {
					return nil, err
				}
			}
			return nil, nil
		},
	}
}

func (r *schedulerRecorder) snapshot() []schedulerEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]schedulerEvent, len(r.list))
	copy(out, r.list)
	return out
}

func (r *schedulerRecorder) maxConcurrent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxActive
}

func waitSchedulerEvents(t *testing.T, ch <-chan schedulerEvent, n int) []schedulerEvent {
	t.Helper()
	out := make([]schedulerEvent, 0, n)
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for len(out) < n {
		select {
		case event := <-ch:
			out = append(out, event)
		case <-timer.C:
			t.Fatalf("timed out waiting for %d events, got %d: %+v", n, len(out), out)
		}
	}
	return out
}

func requireNoSchedulerEvent(t *testing.T, ch <-chan schedulerEvent) {
	t.Helper()
	select {
	case event := <-ch:
		t.Fatalf("unexpected scheduler event: %+v", event)
	default:
	}
}

func waitSchedulerIdle(t *testing.T, m *module) {
	t.Helper()
	waitSchedulerCondition(t, "scheduler to be idle", m.Idle)
}

func waitSchedulerProjectIdle(t *testing.T, m *module, id ProjectID) {
	t.Helper()
	m.sched.mu.Lock()
	w := m.sched.workers[id]
	m.sched.mu.Unlock()
	waitSchedulerCondition(t, "project scheduler to be idle", func() bool {
		return w != nil && w.loop.Idle()
	})
}

func waitSchedulerCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func waitSchedulerRoundInput(t *testing.T, ch <-chan roundInput) roundInput {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case in := <-ch:
		return in
	case <-timer.C:
		t.Fatal("timed out waiting for a round to start reading")
		return roundInput{}
	}
}

func requireStillRunning(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		t.Fatalf("%s returned before the reading part was released", what)
	case <-timer.C:
	}
}

func waitSchedulerSlotWaiting(t *testing.T, m *module, id ProjectID) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		m.sched.mu.Lock()
		w := m.sched.workers[id]
		m.sched.mu.Unlock()
		if w != nil {
			w.mu.Lock()
			arming, reading := w.arming, w.reading
			w.mu.Unlock()
			if reading {
				t.Fatalf("project %d started reading without a slot", id)
			}
			if arming && !reading {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for project %d to wait for a slot", id)
		}
		runtime.Gosched()
	}
}

func schedulerSources(events []schedulerEvent) map[Source]int {
	out := make(map[Source]int)
	for _, event := range events {
		out[event.Source]++
	}
	return out
}

func schedulerProjects(events []schedulerEvent) map[ProjectID]int {
	out := make(map[ProjectID]int)
	for _, event := range events {
		out[event.Project]++
	}
	return out
}

func requireEventSources(t *testing.T, events []schedulerEvent, want []Source) {
	t.Helper()
	got := schedulerSources(events)
	if len(got) != len(want) {
		t.Fatalf("event sources = %v, want %v", got, want)
	}
	for _, source := range want {
		if got[source] != 1 {
			t.Fatalf("event sources = %v, want %v", got, want)
		}
	}
}

func requireEventTimes(t *testing.T, events []schedulerEvent, want time.Time) {
	t.Helper()
	for _, event := range events {
		if !event.At.Equal(want) {
			t.Errorf("event at %v, want %v: %+v", event.At, want, event)
		}
	}
}

func schedulerFacts(t *testing.T, m *module, id ProjectID) Facts {
	t.Helper()
	var facts Facts
	err := dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
		var readErr error
		facts, readErr = m.Facts(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("read facts for project %d: %v", id, err)
	}
	return facts
}

func schedulerOutages(t *testing.T, m *module, id ProjectID) []Outage {
	t.Helper()
	var outages []Outage
	err := dbtx.Read(t.Context(), m.db, func(tx *gorm.DB) error {
		var readErr error
		outages, readErr = m.Outages(tx, id, time.Time{})
		return readErr
	})
	if err != nil {
		t.Fatalf("read outages for project %d: %v", id, err)
	}
	return outages
}

// TestSchedulerRoundsPerProjectAndInterval checks that every project is
// observed once at start and once per poll interval.
func TestSchedulerRoundsPerProjectAndInterval(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))
	idA := addProject(t, m, Project{Name: "example/a", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/a")
	idB := addProject(t, m, Project{Name: "example/b", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/b")

	startSchedulerForTest(t, m, t.Context())

	first := waitSchedulerEvents(t, rec.events, 2)
	requireEventTimes(t, first, schedulerBase)
	projects := schedulerProjects(first)
	if projects[idA] != 1 || projects[idB] != 1 {
		t.Fatalf("first round projects = %v, want one round each for %d and %d", projects, idA, idB)
	}
	waitSchedulerIdle(t, m)

	for round := 1; round <= 2; round++ {
		at := schedulerBase.Add(time.Duration(round) * time.Minute)
		clk.Advance(time.Minute)
		events := waitSchedulerEvents(t, rec.events, 2)
		requireEventTimes(t, events, at)
		projects := schedulerProjects(events)
		if projects[idA] != 1 || projects[idB] != 1 {
			t.Fatalf("round %d projects = %v, want one round each for %d and %d", round, projects, idA, idB)
		}
		waitSchedulerIdle(t, m)
		requireNoSchedulerEvent(t, rec.events)
	}
}

// TestSchedulerIntervalFromStartAndNoOverlap checks that the interval is
// counted from the round's start and one project's rounds do not overlap.
func TestSchedulerIntervalFromStartAndNoOverlap(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	gate := make(chan struct{})
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	startSchedulerForTest(t, m, t.Context())

	first := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, first, schedulerBase)
	if m.Idle() {
		t.Fatal("Idle is true while the first round is blocked")
	}

	clk.Advance(30 * time.Second)
	gate <- struct{}{}
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)

	clk.Advance(30 * time.Second)
	second := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, second, schedulerBase.Add(time.Minute))
	if m.Idle() {
		t.Fatal("Idle is true while the second round is blocked")
	}
	if got := rec.maxConcurrent(); got != 1 {
		t.Fatalf("max concurrent rounds for one project = %d, want 1", got)
	}

	clk.Advance(2 * time.Minute)
	requireNoSchedulerEvent(t, rec.events)
	gate <- struct{}{}
	third := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, third, schedulerBase.Add(3*time.Minute))
	if got := rec.maxConcurrent(); got != 1 {
		t.Fatalf("max concurrent rounds for one project = %d, want 1", got)
	}

	gate <- struct{}{}
	waitSchedulerIdle(t, m)
}

// TestSchedulerSlotsLimit checks that at most four projects read at once and
// projects waiting for a slot run once one is released.
func TestSchedulerSlotsLimit(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	const slotLimit = 4
	if m.slots != slotLimit {
		t.Fatalf("default slots = %d, want %d", m.slots, slotLimit)
	}
	rec := newSchedulerRecorder(clk)
	gate := make(chan struct{})
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	ids := make([]ProjectID, 0, 6)
	for i := 0; i < 6; i++ {
		id := addProject(t, m, Project{
			Name:         "example/p" + string(rune('a'+i)),
			Target:       "main",
			Baseline:     "base",
			RegisteredAt: schedulerBase,
		}, "/clone/p"+string(rune('a'+i)))
		ids = append(ids, id)
	}

	startSchedulerForTest(t, m, t.Context())

	wave := waitSchedulerEvents(t, rec.events, slotLimit)
	started := schedulerProjects(wave)
	if len(started) != slotLimit {
		t.Fatalf("first wave projects = %v, want %d distinct projects", started, slotLimit)
	}
	for _, id := range ids {
		if started[id] == 0 {
			waitSchedulerSlotWaiting(t, m, id)
		}
	}
	if got := rec.maxConcurrent(); got != slotLimit {
		t.Fatalf("max concurrent rounds = %d, want %d", got, slotLimit)
	}
	if got := len(rec.snapshot()); got != slotLimit {
		t.Fatalf("rounds started before releasing slots = %d, want %d", got, slotLimit)
	}
	requireNoSchedulerEvent(t, rec.events)

	close(gate)
	rest := waitSchedulerEvents(t, rec.events, len(ids)-slotLimit)
	all := append(wave, rest...)
	projects := schedulerProjects(all)
	for _, id := range ids {
		if projects[id] != 1 {
			t.Errorf("first wave project %d rounds = %d, want 1", id, projects[id])
		}
	}
	waitSchedulerIdle(t, m)
	if got := rec.maxConcurrent(); got > slotLimit {
		t.Fatalf("max concurrent rounds = %d, want at most %d", got, slotLimit)
	}

	clk.Advance(time.Minute)
	secondWave := waitSchedulerEvents(t, rec.events, len(ids))
	requireEventTimes(t, secondWave, schedulerBase.Add(time.Minute))
	projects = schedulerProjects(secondWave)
	for _, id := range ids {
		if projects[id] != 1 {
			t.Errorf("second wave project %d rounds = %d, want 1", id, projects[id])
		}
	}
	waitSchedulerIdle(t, m)
	if got := rec.maxConcurrent(); got > slotLimit {
		t.Fatalf("max concurrent rounds across rounds = %d, want at most %d", got, slotLimit)
	}
}

// TestSchedulerStuckProjectDoesNotBlockOthers checks that a project stuck in
// its read does not delay other projects' scheduled rounds.
func TestSchedulerStuckProjectDoesNotBlockOthers(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	var stuck atomic.Int64
	ids := make([]ProjectID, 3)
	ids[0] = addProject(t, m, Project{Name: "example/stuck", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/stuck")
	stuck.Store(int64(ids[0]))
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, in roundInput) error {
		if int64(in.Project.ID) == stuck.Load() {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}))

	startSchedulerForTest(t, m, t.Context())
	firstEvents := waitSchedulerEvents(t, rec.events, 1)
	if firstEvents[0].Project != ids[0] {
		t.Fatalf("first event project = %d, want %d", firstEvents[0].Project, ids[0])
	}
	if m.Idle() {
		t.Fatal("Idle is true while the stuck project is reading")
	}

	ids[1] = addProject(t, m, Project{Name: "example/other-a", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/other-a")
	ids[2] = addProject(t, m, Project{Name: "example/other-b", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/other-b")
	m.observe(ids[1])
	m.observe(ids[2])

	first := waitSchedulerEvents(t, rec.events, 2)
	requireEventTimes(t, first, schedulerBase)
	for _, id := range ids[1:] {
		waitSchedulerProjectIdle(t, m, id)
	}

	for round := 1; round <= 2; round++ {
		at := schedulerBase.Add(time.Duration(round) * time.Minute)
		clk.Advance(time.Minute)
		events := waitSchedulerEvents(t, rec.events, 2)
		requireEventTimes(t, events, at)
		for _, id := range ids[1:] {
			waitSchedulerProjectIdle(t, m, id)
		}
		requireNoSchedulerEvent(t, rec.events)
	}

	snapshot := rec.snapshot()
	counts := schedulerProjects(snapshot)
	if counts[ids[0]] != 1 {
		t.Errorf("stuck project rounds = %d, want 1", counts[ids[0]])
	}
	for _, id := range ids[1:] {
		if counts[id] != 3 {
			t.Errorf("other project %d rounds = %d, want 3", id, counts[id])
		}
	}
	if got := rec.maxConcurrent(); got > len(ids) {
		t.Errorf("max concurrent rounds = %d, want at most %d", got, len(ids))
	}

	m.stopScheduler()
	if !m.Idle() {
		t.Error("Idle is false after Stop canceled the stuck read")
	}
}

// TestSchedulerClockJumpRunsOneRound checks that a multi-hour clock jump
// causes only one catch-up round.
func TestSchedulerClockJumpRunsOneRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))
	addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	startSchedulerForTest(t, m, t.Context())
	first := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, first, schedulerBase)
	waitSchedulerIdle(t, m)

	clk.Advance(3 * time.Hour)
	afterJump := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, afterJump, schedulerBase.Add(3*time.Hour))
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)

	if got := len(rec.snapshot()); got != 2 {
		t.Errorf("rounds after a multi-hour clock jump = %d, want 2", got)
	}
}

// TestSchedulerOutagesAcrossRestart checks that three scheduled failures open
// an outage, restart clears ReadAt, and the first success closes the outage.
func TestSchedulerOutagesAcrossRestart(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	opts := Options{Clock: clk, PollInterval: time.Minute}
	m := openModule(t, opts)
	rec := newSchedulerRecorder(clk)
	var calls atomic.Int64
	m.register(rec.part(SourceRemote, "remote", func(context.Context, roundInput) error {
		if calls.Add(1) == 1 {
			return nil
		}
		return errors.New("remote down")
	}))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	startSchedulerForTest(t, m, t.Context())

	events := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, events, schedulerBase)
	waitSchedulerIdle(t, m)
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.Equal(schedulerBase) {
		t.Fatalf("ReadAt after initial success = %v, want %v", readAt, schedulerBase)
	}
	firstFailureAt := schedulerBase.Add(time.Minute)
	for round := 1; round <= outageFailureThreshold; round++ {
		clk.Advance(time.Minute)
		at := schedulerBase.Add(time.Duration(round) * time.Minute)
		events := waitSchedulerEvents(t, rec.events, 1)
		requireEventTimes(t, events, at)
		waitSchedulerIdle(t, m)

		facts := schedulerFacts(t, m, id)
		if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(schedulerBase) {
			t.Errorf("round %d ReadAt = %v, want previous success at %v", round, readAt, schedulerBase)
		}
		outages := schedulerOutages(t, m, id)
		if round < outageFailureThreshold {
			if len(outages) != 0 {
				t.Fatalf("after %d failed rounds outages = %+v, want none", round, outages)
			}
			continue
		}
		if len(outages) != 1 {
			t.Fatalf("after %d failed rounds outages = %+v, want 1", round, outages)
		}
		outage := outages[0]
		if outage.Source != SourceRemote || !outage.From.Equal(firstFailureAt) || !outage.To.IsZero() {
			t.Errorf("outage = %+v, want remote from %v and open", outage, firstFailureAt)
		}
		if outage.Detail == "" {
			t.Error("outage detail is empty")
		}
	}

	m.stopScheduler()
	clk.Advance(time.Minute)
	successAt := schedulerBase.Add(time.Duration(outageFailureThreshold+1) * time.Minute)

	m2 := newModule(opts, m.db)
	rec2 := newSchedulerRecorder(clk)
	gate := make(chan struct{})
	var gateOnce sync.Once
	release := func() { gateOnce.Do(func() { close(gate) }) }
	m2.register(rec2.part(SourceRemote, "remote", func(context.Context, roundInput) error {
		<-gate
		return nil
	}))
	startSchedulerForTest(t, m2, t.Context())
	t.Cleanup(release)
	waitSchedulerEvents(t, rec2.events, 1)

	facts := schedulerFacts(t, m2, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.IsZero() {
		t.Errorf("ReadAt after restart before first success = %v, want empty", readAt)
	}
	outages := schedulerOutages(t, m2, id)
	if len(outages) != 1 || !outages[0].From.Equal(firstFailureAt) || !outages[0].To.IsZero() {
		t.Fatalf("outages after restart before success = %+v, want one open outage from %v", outages, firstFailureAt)
	}

	release()
	waitSchedulerIdle(t, m2)

	facts = schedulerFacts(t, m2, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.Equal(successAt) {
		t.Errorf("ReadAt after first success = %v, want %v", readAt, successAt)
	}
	outages = schedulerOutages(t, m2, id)
	if len(outages) != 1 {
		t.Fatalf("outages after recovery = %+v, want 1", outages)
	}
	if !outages[0].From.Equal(firstFailureAt) || !outages[0].To.Equal(successAt) {
		t.Errorf("outage after recovery = %+v, want from %v to %v", outages[0], firstFailureAt, successAt)
	}
}

func newQuotaTestModule(t *testing.T, clk *testclock.Clock, reset time.Time) (*module, *fakegithub.Server, ProjectID) {
	t.Helper()
	server := fakegithub.New(t, clk.Now)
	server.SetRepo("example/app", fakegithub.Repo{})
	server.SetQuota(5000, 500, reset)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()})
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")
	return m, server, id
}

// TestSchedulerLowQuotaStretchesGitHub checks that low quota stretches only
// GitHub reads to every five intervals and resumes after the quota resets.
func TestSchedulerLowQuotaStretchesGitHub(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	reset := schedulerBase.Add(7 * time.Minute)
	m, server, id := newQuotaTestModule(t, clk, reset)
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceGitHub, "github", func(ctx context.Context, _ roundInput) error {
		_, err := readGitHubPage(ctx, m.gh, "/repos/example/app", nil)
		return err
	}))
	m.register(rec.part(SourceRemote, "remote", nil))
	m.register(rec.part(SourceClone, "clone", nil))

	startSchedulerForTest(t, m, t.Context())

	all := []Source{SourceGitHub, SourceRemote, SourceClone}
	others := []Source{SourceRemote, SourceClone}

	round := func(at time.Time, want []Source) {
		t.Helper()
		if !at.Equal(schedulerBase) {
			clk.Advance(time.Minute)
		}
		events := waitSchedulerEvents(t, rec.events, len(want))
		requireEventSources(t, events, want)
		requireEventTimes(t, events, at)
		waitSchedulerIdle(t, m)
		requireNoSchedulerEvent(t, rec.events)
	}

	round(schedulerBase, all)
	for i := 1; i <= 4; i++ {
		round(schedulerBase.Add(time.Duration(i)*time.Minute), others)
	}
	round(schedulerBase.Add(5*time.Minute), all)
	round(schedulerBase.Add(6*time.Minute), others)

	server.SetQuota(5000, 5000, schedulerBase.Add(time.Hour))
	round(schedulerBase.Add(7*time.Minute), all)
	round(schedulerBase.Add(8*time.Minute), all)

	githubAt := make(map[time.Time]int)
	for _, event := range rec.snapshot() {
		if event.Source == SourceGitHub {
			githubAt[event.At]++
		}
	}
	wantGitHub := []time.Time{
		schedulerBase,
		schedulerBase.Add(5 * time.Minute),
		schedulerBase.Add(7 * time.Minute),
		schedulerBase.Add(8 * time.Minute),
	}
	if len(githubAt) != len(wantGitHub) {
		t.Fatalf("github read times = %v, want %v", githubAt, wantGitHub)
	}
	for _, at := range wantGitHub {
		if githubAt[at] != 1 {
			t.Errorf("github reads at %v = %d, want 1", at, githubAt[at])
		}
	}
	reqs := server.Requests()
	if len(reqs) != len(wantGitHub) {
		t.Fatalf("github HTTP requests = %d, want %d", len(reqs), len(wantGitHub))
	}
	wantStatuses := []int{http.StatusOK, http.StatusNotModified, http.StatusNotModified, http.StatusNotModified}
	for i, req := range reqs {
		if req.Method != http.MethodGet || req.Path != "/repos/example/app" || req.Query != "" {
			t.Errorf("request[%d] = %s %s?%s, want GET /repos/example/app", i, req.Method, req.Path, req.Query)
		}
		if !req.At.Equal(wantGitHub[i]) {
			t.Errorf("request[%d] at = %v, want %v", i, req.At, wantGitHub[i])
		}
		if req.Status != wantStatuses[i] {
			t.Errorf("request[%d] status = %d, want %d", i, req.Status, wantStatuses[i])
		}
		if i == 0 && req.Header.Get("If-None-Match") != "" {
			t.Errorf("request[%d] If-None-Match = %q, want empty", i, req.Header.Get("If-None-Match"))
		}
		if i > 0 && req.Header.Get("If-None-Match") == "" {
			t.Errorf("request[%d] has no If-None-Match", i)
		}
	}
	counts := schedulerSources(rec.snapshot())
	for _, source := range others {
		if counts[source] != 9 {
			t.Errorf("%s rounds = %d, want 9", source, counts[source])
		}
	}
	if outages := schedulerOutages(t, m, id); len(outages) != 0 {
		t.Errorf("outages while quota is low = %+v, want none", outages)
	}
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceGitHub]; !readAt.Equal(schedulerBase.Add(8 * time.Minute)) {
		t.Errorf("github ReadAt = %v, want %v", readAt, schedulerBase.Add(8*time.Minute))
	}
}

// TestSchedulerLowQuotaObserveNotSkipped checks that an observe round reads
// GitHub under low quota and restarts the five-interval stretch from its start.
func TestSchedulerLowQuotaObserveNotSkipped(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m, _, id := newQuotaTestModule(t, clk, schedulerBase.Add(time.Hour))
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceGitHub, "github", func(ctx context.Context, _ roundInput) error {
		_, err := readGitHubPage(ctx, m.gh, "/repos/example/app", nil)
		return err
	}))
	m.register(rec.part(SourceRemote, "remote", nil))
	m.register(rec.part(SourceClone, "clone", nil))

	startSchedulerForTest(t, m, t.Context())

	events := waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, events, []Source{SourceGitHub, SourceRemote, SourceClone})
	waitSchedulerIdle(t, m)

	clk.Advance(time.Minute)
	events = waitSchedulerEvents(t, rec.events, 2)
	requireEventSources(t, events, []Source{SourceRemote, SourceClone})
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)

	m.observe(id)
	events = waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, events, []Source{SourceGitHub, SourceRemote, SourceClone})
	requireEventTimes(t, events, schedulerBase.Add(time.Minute))
	waitSchedulerIdle(t, m)

	for minute := 2; minute <= 5; minute++ {
		clk.Advance(time.Minute)
		events = waitSchedulerEvents(t, rec.events, 2)
		requireEventSources(t, events, []Source{SourceRemote, SourceClone})
		requireEventTimes(t, events, schedulerBase.Add(time.Duration(minute)*time.Minute))
		waitSchedulerIdle(t, m)
		requireNoSchedulerEvent(t, rec.events)
	}
	clk.Advance(time.Minute)
	events = waitSchedulerEvents(t, rec.events, 3)
	requireEventSources(t, events, []Source{SourceGitHub, SourceRemote, SourceClone})
	requireEventTimes(t, events, schedulerBase.Add(6*time.Minute))
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)

	if outages := schedulerOutages(t, m, id); len(outages) != 0 {
		t.Errorf("outages while quota is low and observe ran = %+v, want none", outages)
	}
}

// TestSchedulerRefreshWaiters checks that a Refresh waiter is served by the
// next round starting after its call, not the round already reading.
func TestSchedulerRefreshWaiters(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	gate := make(chan struct{})
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	startSchedulerForTest(t, m, t.Context())
	waitSchedulerEvents(t, rec.events, 1)

	wait := m.reserveRefresh(t.Context(), id)
	if wait == nil {
		t.Fatal("reserveRefresh returned nil while the scheduler is running")
	}
	select {
	case outcome := <-wait.outcome:
		t.Fatalf("refresh outcome delivered during an already-reading round: %+v", outcome)
	default:
	}

	gate <- struct{}{}
	second := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, second, schedulerBase)
	select {
	case outcome := <-wait.outcome:
		t.Fatalf("refresh outcome delivered before the immediate round finished: %+v", outcome)
	default:
	}

	gate <- struct{}{}
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case outcome := <-wait.outcome:
		if outcome.Err != nil || len(outcome.Failed) != 0 || outcome.Stopped {
			t.Errorf("refresh outcome = %+v, want success", outcome)
		}
	case <-timer.C:
		t.Fatal("timed out waiting for refresh outcome")
	}
	waitSchedulerIdle(t, m)
}

// TestSchedulerStopCancelsRound checks that Stop cancels a reading part and
// waits for it before returning.
func TestSchedulerStopCancelsRound(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releasePart := func() { releaseOnce.Do(func() { close(release) }) }
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		started <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		<-release
		return ctx.Err()
	}))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	startSchedulerForTest(t, m, t.Context())
	t.Cleanup(releasePart)
	waitSchedulerEvents(t, rec.events, 1)
	<-started

	done := make(chan struct{})
	go func() {
		m.stopScheduler()
		close(done)
	}()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-canceled:
	case <-timer.C:
		t.Fatal("timed out waiting for the reading part to see cancellation")
	}
	requireStillRunning(t, "Stop", done)

	releasePart()
	select {
	case <-done:
	case <-timer.C:
		t.Fatal("timed out waiting for Stop")
	}
	if !m.Idle() {
		t.Error("Idle is false after Stop")
	}
	m.stopScheduler()

	before := dbtest.Dump(t, m.db)
	m.observe(id)
	clk.Advance(time.Minute)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
	if after := dbtest.Dump(t, m.db); after != before {
		t.Errorf("database changed after Stop\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if facts := schedulerFacts(t, m, id); !facts.ReadAt[SourceRemote].IsZero() {
		t.Errorf("ReadAt after canceled round = %v, want empty", facts.ReadAt[SourceRemote])
	}
}

// TestSchedulerStopBeforeStart checks that Stop before Start prevents all
// observation, including later observe calls.
func TestSchedulerStopBeforeStart(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")
	before := dbtest.Dump(t, m.db)

	m.stopScheduler()
	m.stopScheduler()
	m.observe(id)
	if err := m.startScheduler(t.Context(), schedulerTestRegistry()); err != nil {
		t.Fatalf("Start after Stop: %v", err)
	}
	clk.Advance(time.Minute)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
	m.observe(id)
	clk.Advance(time.Minute)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
	if after := dbtest.Dump(t, m.db); after != before {
		t.Errorf("database changed after Stop before Start\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestSchedulerModuleRegistryStartStop checks that the module provides
// worker.Idler through the registry, clears read positions on Start, and
// ignores observe after Stop.
func TestSchedulerModuleRegistryStartStop(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	opts := Options{Clock: clk, PollInterval: time.Minute}
	handle := dbtest.Open(t, Module(opts))
	id := addProject(t, newModule(opts, handle), Project{
		Name:         "example/app",
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: schedulerBase,
	}, "/clone/app")
	if err := handle.Exec(
		`INSERT INTO external_positions (project_id, source, read_at, failures) VALUES (?, ?, ?, 2)`,
		id, string(SourceRemote), timeText(schedulerBase),
	).Error; err != nil {
		t.Fatalf("seed external_positions: %v", err)
	}

	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-scheduler-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Supply(externalModuleTestDB{handle: handle}, "test-scheduler-db")
	reg.Register(core.Module{
		Name:     "test-scheduler-log",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
	})
	reg.Supply(schedulerTestLogger{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, "test-scheduler-log")
	reg.Register(Module(opts))

	var started Service
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageStart,
		Participants: []string{ModuleName},
		Action: func(_ context.Context, r *core.Registry) error {
			idlers := core.ResolveAll[worker.Idler](r)
			if len(idlers) != 1 {
				return fmt.Errorf("ResolveAll[worker.Idler] returned %d instances, want 1", len(idlers))
			}
			service, resolveErr := core.Resolve[Service](r)
			if resolveErr != nil {
				return resolveErr
			}
			started = service
			return nil
		},
	})
	if err != nil {
		t.Fatalf("drive registry through Start: %v", err)
	}
	m, ok := started.(*module)
	if !ok {
		t.Fatalf("resolved service = %T, want *module", started)
	}
	if !m.Idle() {
		t.Error("Idle is false after the registry stopped the module")
	}
	facts := schedulerFacts(t, m, id)
	if readAt := facts.ReadAt[SourceRemote]; !readAt.IsZero() {
		t.Errorf("ReadAt after Start clearReads = %v, want empty", readAt)
	}
	m.observe(id)
	clk.Advance(time.Minute)
	waitSchedulerIdle(t, m)
}

type schedulerOffsetClock struct {
	*testclock.Clock
	offset atomic.Int64
}

func (c *schedulerOffsetClock) Now() time.Time {
	return c.Clock.Now().Add(time.Duration(c.offset.Load()))
}

// TestSchedulerLowQuotaClockRollbackReadsGitHub checks that a round starting
// before the previous GitHub read reads GitHub again and records that earlier
// start time.
func TestSchedulerLowQuotaClockRollbackReadsGitHub(t *testing.T) {
	t.Parallel()

	inner := testclock.New(schedulerBase)
	clk := &schedulerOffsetClock{Clock: inner}
	server := fakegithub.New(t, clk.Now)
	server.SetRepo("example/app", fakegithub.Repo{})
	server.SetQuota(5000, 500, schedulerBase.Add(time.Hour))
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()})
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")
	var githubReads atomic.Int64
	remoteRounds := make(chan struct{}, 32)
	m.register(part{source: SourceGitHub, name: "github", read: func(ctx context.Context, _ roundInput) (apply, error) {
		githubReads.Add(1)
		_, err := readGitHubPage(ctx, m.gh, "/repos/example/app", nil)
		return nil, err
	}})
	m.register(part{source: SourceRemote, name: "remote", read: func(context.Context, roundInput) (apply, error) {
		remoteRounds <- struct{}{}
		return nil, nil
	}})
	m.register(part{source: SourceClone, name: "clone", read: func(context.Context, roundInput) (apply, error) {
		return nil, nil
	}})
	startSchedulerForTest(t, m, t.Context())

	waitRemoteRound := func() {
		t.Helper()
		timer := time.NewTimer(20 * time.Second)
		defer timer.Stop()
		select {
		case <-remoteRounds:
		case <-timer.C:
			t.Fatal("timed out waiting for a round")
		}
		waitSchedulerIdle(t, m)
	}
	waitRemoteRound()
	if got := githubReads.Load(); got != 1 {
		t.Fatalf("github reads after the first round = %d, want 1", got)
	}

	clk.offset.Store(int64(-2 * time.Hour))
	for round := 1; round <= lowQuotaIntervalFactor; round++ {
		before := githubReads.Load()
		inner.Advance(time.Minute)
		waitRemoteRound()
		if githubReads.Load() == before {
			continue
		}
		if readAt := schedulerFacts(t, m, id).ReadAt[SourceGitHub]; !readAt.Equal(clk.Now()) {
			t.Errorf("ReadAt[github] = %v, want rolled-back round start %v", readAt, clk.Now())
		}
		if outages := schedulerOutages(t, m, id); len(outages) != 0 {
			t.Errorf("outages after clock rollback = %+v, want none", outages)
		}
		return
	}
	t.Fatalf("github was not read within %d rounds after the clock moved back", lowQuotaIntervalFactor)
}

// TestSchedulerIdleFalseWhileStarting checks that Idle is false while Start is
// still inside its transaction and that an observed project runs once after
// Start proceeds.
func TestSchedulerIdleFalseWhileStarting(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	tx := m.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	rolledBack := false
	defer func() {
		if !rolledBack {
			tx.Rollback()
		}
	}()
	if err := tx.Exec("UPDATE projects SET target = target WHERE id = ?", id).Error; err != nil {
		t.Fatalf("lock database write: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- m.startScheduler(t.Context(), schedulerTestRegistry()) }()
	waitSchedulerCondition(t, "scheduler to enter starting state", func() bool {
		return m.currentSchedulerState() == schedulerStarting
	})
	m.observe(id)
	if m.Idle() {
		t.Fatal("Idle is true while Start is still running")
	}

	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback: %v", err)
	}
	rolledBack = true
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("start scheduler: %v", err)
		}
	case <-timer.C:
		t.Fatal("timed out waiting for Start to finish")
	}
	t.Cleanup(m.stopScheduler)

	events := waitSchedulerEvents(t, rec.events, 1)
	if events[0].Project != id {
		t.Fatalf("observed project = %d, want %d", events[0].Project, id)
	}
	requireEventTimes(t, events, schedulerBase)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
}

// TestSchedulerObservesProjectRegisteredAfterList checks that a project
// observed while Start is still in its transaction is started even when it was
// registered after Start listed projects.
func TestSchedulerObservesProjectRegisteredAfterList(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))

	const lateID ProjectID = 4242
	var insertOnce sync.Once
	var insertErr error
	m.db.Callback().Query().After("gorm:query").Register("test:observe-late-project", func(tx *gorm.DB) {
		if m.currentSchedulerState() != schedulerStarting {
			return
		}
		if !strings.Contains(tx.Statement.SQL.String(), "ORDER BY name COLLATE NOCASE, id") {
			return
		}
		insertOnce.Do(func() {
			_, insertErr = tx.Statement.ConnPool.ExecContext(
				tx.Statement.Context,
				`INSERT INTO projects (id, repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				lateID, int64(9999), "example/late", "main", "base", "/clone/late", timeText(schedulerBase),
			)
			m.observe(lateID)
		})
	})

	done := make(chan error, 1)
	go func() { done <- m.startScheduler(t.Context(), schedulerTestRegistry()) }()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	var startErr error
	select {
	case startErr = <-done:
	case <-timer.C:
		t.Fatal("timed out waiting for Start")
	}
	if startErr != nil {
		t.Fatalf("start scheduler: %v", startErr)
	}
	t.Cleanup(m.stopScheduler)
	if insertErr != nil {
		t.Fatalf("insert late project in Start transaction: %v", insertErr)
	}
	m.sched.mu.Lock()
	_, hasWorker := m.sched.workers[lateID]
	m.sched.mu.Unlock()
	if !hasWorker {
		t.Fatal("Start did not start an executor for the project observed after listing")
	}

	events := waitSchedulerEvents(t, rec.events, 1)
	if events[0].Project != lateID {
		t.Fatalf("observed project = %d, want %d", events[0].Project, lateID)
	}
	requireEventTimes(t, events, schedulerBase)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
}

// TestSchedulerRegisterWhileReadingStartsRound checks that changing a
// project's target branch while its round is reading starts one more round
// immediately with the new target while Idle stays false.
func TestSchedulerRegisterWhileReadingStartsRound(t *testing.T) {
	f := newFixture(t)
	repo := f.Repo("example/app")
	registerCreateBranch(t, repo, repo.Path(), "release", map[string]string{"release.txt": "release\n"})
	f.GitHub.SetRepo("example/app", fakegithub.Repo{Heads: func() map[string]string { return repo.RemoteHeads() }})
	project, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("initial Register: %v", err)
	}

	inputs := make(chan roundInput, 4)
	gates := make(chan chan struct{}, 4)
	f.M.register(part{
		source: SourceRemote,
		name:   "remote",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			inputs <- in
			var gate chan struct{}
			select {
			case gate = <-gates:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			select {
			case <-gate:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})
	gate1 := make(chan struct{})
	gates <- gate1
	startSchedulerForTest(t, f.M, t.Context())

	first := waitSchedulerRoundInput(t, inputs)
	if first.Project.Target != "main" {
		t.Fatalf("first round target = %q, want main", first.Project.Target)
	}
	if f.M.Idle() {
		t.Fatal("Idle is true while the first round is reading")
	}

	retargeted, err := f.M.Register(t.Context(), repo.Path(), "release")
	if err != nil {
		t.Fatalf("retarget Register: %v", err)
	}
	if retargeted.ID != project.ID || retargeted.Target != "release" {
		t.Fatalf("retargeted project = %+v, want id %d target release", retargeted, project.ID)
	}
	if f.M.Idle() {
		t.Fatal("Idle is true after Register during a reading round")
	}

	badIdle := make(chan struct{}, 1)
	stopChecker := make(chan struct{})
	var checkerOnce sync.Once
	stopCheck := func() { checkerOnce.Do(func() { close(stopChecker) }) }
	defer stopCheck()
	go func() {
		for {
			select {
			case <-stopChecker:
				return
			default:
			}
			if f.M.Idle() {
				select {
				case badIdle <- struct{}{}:
				default:
				}
				return
			}
			runtime.Gosched()
		}
	}()

	gate2 := make(chan struct{})
	gates <- gate2
	close(gate1)
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	var second roundInput
	select {
	case second = <-inputs:
	case <-badIdle:
		t.Fatal("Idle became true before the re-observed round started")
	case <-timer.C:
		t.Fatal("timed out waiting for the round after re-registering")
	}
	stopCheck()
	select {
	case <-badIdle:
		t.Fatal("Idle became true between Register and the second round")
	default:
	}
	if second.Project.Target != "release" {
		t.Fatalf("second round target = %q, want release", second.Project.Target)
	}
	if f.M.Idle() {
		t.Fatal("Idle is true while the second round is reading")
	}

	close(gate2)
	waitSchedulerIdle(t, f.M)
	select {
	case extra := <-inputs:
		t.Fatalf("unexpected extra round for target %q", extra.Project.Target)
	default:
	}
}

// TestSchedulerObserveWaitingSlotReadsGitHub checks that an observe call while
// a low-quota scheduled round waits for a slot makes that round read GitHub.
func TestSchedulerObserveWaitingSlotReadsGitHub(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	server := fakegithub.New(t, clk.Now)
	server.SetRepo("example/a", fakegithub.Repo{})
	server.SetRepo("example/b", fakegithub.Repo{})
	server.SetQuota(5000, 500, schedulerBase.Add(time.Hour))
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: server.URL()})
	m.slots = 1
	rec := newSchedulerRecorder(clk)
	holdA := atomic.Bool{}
	gateA := make(chan struct{})
	var gateOnce sync.Once
	releaseA := func() { gateOnce.Do(func() { close(gateA) }) }
	enteredA := make(chan struct{}, 2)
	m.register(rec.part(SourceGitHub, "github", func(ctx context.Context, in roundInput) error {
		if in.Project.Name == "example/a" && holdA.Load() {
			enteredA <- struct{}{}
			select {
			case <-gateA:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		_, err := readGitHubPage(ctx, m.gh, "/repos/"+in.Project.Name, nil)
		return err
	}))
	m.register(rec.part(SourceRemote, "remote", nil))
	m.register(rec.part(SourceClone, "clone", nil))
	idA := addProject(t, m, Project{Name: "example/a", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/a")
	idB := addProject(t, m, Project{Name: "example/b", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/b")
	startSchedulerForTest(t, m, t.Context())
	t.Cleanup(releaseA)

	initial := waitSchedulerEvents(t, rec.events, 6)
	requireEventTimes(t, initial, schedulerBase)
	counts := schedulerSources(initial)
	for _, source := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		if counts[source] != 2 {
			t.Fatalf("initial %s events = %d, want 2", source, counts[source])
		}
	}
	waitSchedulerIdle(t, m)

	holdA.Store(true)
	m.observe(idA)
	observedA := waitSchedulerEvents(t, rec.events, 3)
	requireEventTimes(t, observedA, schedulerBase)
	select {
	case <-enteredA:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for project a to hold the slot")
	}

	clk.Advance(time.Minute)
	waitSchedulerSlotWaiting(t, m, idB)
	m.observe(idB)
	releaseA()
	waitSchedulerEvents(t, rec.events, 2)
	waitSchedulerIdle(t, m)
	for {
		select {
		case <-rec.events:
			continue
		default:
		}
		break
	}
	wantAt := schedulerBase.Add(time.Minute)
	var bSources map[Source]int
	for _, event := range rec.snapshot() {
		if event.Project != idB || !event.At.Equal(wantAt) {
			continue
		}
		if bSources == nil {
			bSources = make(map[Source]int)
		}
		bSources[event.Source]++
	}
	for _, source := range []Source{SourceGitHub, SourceRemote, SourceClone} {
		if bSources[source] != 1 {
			t.Fatalf("project b sources at %v = %v, want all three once", wantAt, bSources)
		}
	}
}

// TestSchedulerWriteFailureReleasesSlotAndWaitsInterval checks that a round
// whose failure write fails releases its slot and runs again only at the next
// interval.
func TestSchedulerWriteFailureReleasesSlotAndWaitsInterval(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute}, snapshotFaultModule(fault))
	m.slots = 1
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", func(context.Context, roundInput) error {
		return errors.New("remote down")
	}))
	idA := addProject(t, m, Project{Name: "example/a", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/a")
	idB := addProject(t, m, Project{Name: "example/b", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/b")
	startSchedulerForTest(t, m, t.Context())

	initial := waitSchedulerEvents(t, rec.events, 2)
	requireEventTimes(t, initial, schedulerBase)
	waitSchedulerIdle(t, m)

	fault.Arm(1)
	clk.Advance(time.Minute)
	failedWave := waitSchedulerEvents(t, rec.events, 2)
	requireEventTimes(t, failedWave, schedulerBase.Add(time.Minute))
	waitSchedulerIdle(t, m)
	if !fault.Fired() {
		t.Fatal("armed write fault did not fire")
	}

	clk.Advance(30 * time.Second)
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)

	clk.Advance(30 * time.Second)
	nextWave := waitSchedulerEvents(t, rec.events, 2)
	requireEventTimes(t, nextWave, schedulerBase.Add(2*time.Minute))
	projects := schedulerProjects(nextWave)
	if projects[idA] != 1 || projects[idB] != 1 {
		t.Fatalf("next wave projects = %v, want one round each for %d and %d", projects, idA, idB)
	}
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
}

// TestSchedulerObserveFailureCounts checks that a failed observe round counts
// toward consecutive failures and sets the outage start time.
func TestSchedulerObserveFailureCounts(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", func(context.Context, roundInput) error {
		return errors.New("remote down")
	}))
	startSchedulerForTest(t, m, t.Context())
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")

	m.observe(id)
	events := waitSchedulerEvents(t, rec.events, 1)
	requireEventTimes(t, events, schedulerBase)
	waitSchedulerIdle(t, m)
	if row := roundPosition(t, m, id, SourceRemote); row.failures != 1 || row.firstFailureAt != timeText(schedulerBase) {
		t.Fatalf("position after observe round = %+v, want failures 1 from %v", row, schedulerBase)
	}

	for round := 1; round <= outageFailureThreshold-1; round++ {
		clk.Advance(time.Minute)
		events := waitSchedulerEvents(t, rec.events, 1)
		requireEventTimes(t, events, schedulerBase.Add(time.Duration(round)*time.Minute))
		waitSchedulerIdle(t, m)
	}
	outages := schedulerOutages(t, m, id)
	if len(outages) != 1 {
		t.Fatalf("outages after observe and scheduled failures = %+v, want 1", outages)
	}
	if !outages[0].From.Equal(schedulerBase) || !outages[0].To.IsZero() {
		t.Errorf("outage = %+v, want from %v and open", outages[0], schedulerBase)
	}
}

// TestSchedulerClearReadsFaultReturnsStartError checks that Start returns an
// error when clearing read positions fails, runs no executor, and clears them
// on the next start.
func TestSchedulerClearReadsFaultReturnsStartError(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	fault := dbtest.NewWriteFault()
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute}, snapshotFaultModule(fault))
	rec := newSchedulerRecorder(clk)
	gate := make(chan struct{})
	var gateOnce sync.Once
	release := func() { gateOnce.Do(func() { close(gate) }) }
	m.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	id := addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")
	t.Cleanup(release)
	if err := m.db.Exec(
		`INSERT INTO external_positions (project_id, source, read_at, failures) VALUES (?, ?, ?, 2)`,
		id, string(SourceRemote), timeText(schedulerBase),
	).Error; err != nil {
		t.Fatalf("seed external_positions: %v", err)
	}

	fault.Arm(1)
	if err := m.startScheduler(t.Context(), schedulerTestRegistry()); err == nil {
		t.Fatal("startScheduler succeeded while clearReads was armed to fail")
	}
	if !fault.Fired() {
		t.Fatal("write fault did not fire on clearReads")
	}
	requireNoSchedulerEvent(t, rec.events)
	if state := m.currentSchedulerState(); state != schedulerIdle {
		t.Fatalf("scheduler state after failed Start = %v, want idle", state)
	}
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.Equal(schedulerBase) {
		t.Errorf("ReadAt after failed Start = %v, want rolled-back %v", readAt, schedulerBase)
	}

	fault.Arm(0)
	if err := m.startScheduler(t.Context(), schedulerTestRegistry()); err != nil {
		t.Fatalf("second startScheduler: %v", err)
	}
	t.Cleanup(m.stopScheduler)
	waitSchedulerEvents(t, rec.events, 1)
	if readAt := schedulerFacts(t, m, id).ReadAt[SourceRemote]; !readAt.IsZero() {
		t.Errorf("ReadAt after successful Start before first success = %v, want empty", readAt)
	}
	release()
	waitSchedulerIdle(t, m)
	requireNoSchedulerEvent(t, rec.events)
}

// TestSchedulerLogsToModuleLogger checks that observation rounds are logged
// through the module's registry logger with the external module name.
func TestSchedulerLogsToModuleLogger(t *testing.T) {
	t.Parallel()

	clk := testclock.New(schedulerBase)
	m := openModule(t, Options{Clock: clk, PollInterval: time.Minute})
	rec := newSchedulerRecorder(clk)
	m.register(rec.part(SourceRemote, "remote", nil))
	addProject(t, m, Project{Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: schedulerBase}, "/clone/app")
	var logs roundLogBuffer
	if err := m.startScheduler(t.Context(), schedulerRegistryWith(&logs)); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	t.Cleanup(m.stopScheduler)
	waitSchedulerEvents(t, rec.events, 1)
	waitSchedulerIdle(t, m)

	output := logs.String()
	if !strings.Contains(output, "observation round") || !strings.Contains(output, "module=external") {
		t.Fatalf("module logs = %q, want an observation round record with module=external", output)
	}
}

// TestSchedulerRegisterObserves checks that registering a new project or
// re-registering an existing one starts an observation round.
func TestSchedulerRegisterObserves(t *testing.T) {
	f := newFixture(t)
	rec := newSchedulerRecorder(f.Clock)
	gate := make(chan struct{}, 2)
	f.M.register(rec.part(SourceRemote, "remote", func(ctx context.Context, _ roundInput) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	startSchedulerForTest(t, f.M, t.Context())

	repo := f.Repo("example/app")
	project, err := f.M.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if f.M.Idle() {
		t.Fatal("Idle is true immediately after Register")
	}
	first := waitSchedulerEvents(t, rec.events, 1)
	if first[0].Project != project.ID {
		t.Fatalf("first observed project = %d, want %d", first[0].Project, project.ID)
	}
	gate <- struct{}{}
	waitSchedulerIdle(t, f.M)

	again, err := f.M.Register(t.Context(), repo.Path(), project.Target)
	if err != nil {
		t.Fatalf("second Register: %v", err)
	}
	if again.ID != project.ID {
		t.Fatalf("second Register id = %d, want %d", again.ID, project.ID)
	}
	if f.M.Idle() {
		t.Fatal("Idle is true immediately after re-Register")
	}
	second := waitSchedulerEvents(t, rec.events, 1)
	if second[0].Project != project.ID {
		t.Fatalf("re-registered observed project = %d, want %d", second[0].Project, project.ID)
	}
	gate <- struct{}{}
	waitSchedulerIdle(t, f.M)
}
