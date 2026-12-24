package evals

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

const (
	// DefaultProject is the project name used when a scenario omits one.
	DefaultProject = "acme/demo"
	// DefaultGrace is the service's default anomaly grace period.
	DefaultGrace = 20 * time.Minute

	shortGrace        = time.Second
	worldWaitTimeout  = 60 * time.Second
	worldPollStep     = 20 * time.Millisecond
	worldProgressStep = 2 * time.Second

	worldPausedPollInterval = time.Hour
)

// evalPollInterval is the external and reconciliation poll interval used by
// scenario Harnesses. Tests that wait on a reconciliation cycle shorten it
// locally so they do not spend a full second per cycle.
var evalPollInterval = time.Second

// evalTrainPollInterval is the real train module's GitHub poll interval used
// by scenario Harnesses.
var evalTrainPollInterval = 100 * time.Millisecond

var sampleProgramFiles = map[string]string{
	"go.mod":       "module example.com/app\n\ngo 1.22\n",
	"main.go":      "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
	"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello\" {\n\t\tt.Fatalf(\"Greet() = %q, want hello\", got)\n\t}\n}\n",
	".gitignore":   ".workflow/\n",
}

type worldProject struct {
	name         string
	repo         *sandbox.Repo
	sessionClone string
	clones       map[string]string
}

type peerSend struct {
	run  *peerRun
	from string
	to   string
	text string
}

type peerRun struct {
	base       string
	full       string
	session    *PeerSession
	capture    *sessionCapture
	stderrDone <-chan struct{}
}

// World is the scenario handle used to prepare the initial state and to act
// during the script.
type World struct {
	t      *testing.T
	sc     Scenario
	cfg    RunConfig
	suffix string

	tempRoot string
	ghDir    string
	h        *testkit.Harness
	control  *Control

	mu               sync.Mutex
	started          bool
	running          bool
	grace            time.Duration
	rulesPath        string
	ruleSeq          int
	projects         map[string]*worldProject
	projectOrder     []string
	sessionProject   string
	fakeSessions     map[string]*testkit.FakeSession
	keepInUse        map[string]bool
	observer         *testkit.FakeSession
	resume           bool
	peers            map[string]*peerRun
	peerRuns         []*peerRun
	expectedSends    []peerSend
	tested           *Session
	testedCapture    *sessionCapture
	testedStderrDone <-chan struct{}
	runStart         time.Time

	pausedBackground   bool
	pausedTrainTicker  bool
	refreshMu          sync.Mutex
	reconcileBarrier   bool
	notifyBarrier      []int
	notifyBarrierCalls int
	lastProgress       time.Time
	waitTimeout        time.Duration
}

// RunConfig configures one scenario run in an evaluation process.
type RunConfig struct {
	// RunDir receives the run's output streams, stderr logs and result files;
	// empty disables writing them.
	RunDir string `json:"run_dir,omitempty"`
	// Model is the tested session's model; empty selects the default.
	Model string `json:"model,omitempty"`
	// Real runs the installed claude instead of the fake claude program.
	Real bool `json:"real,omitempty"`
	// Budget is the per-session spending limit in US dollars; zero selects the
	// default.
	Budget float64 `json:"budget,omitempty"`
	// Auth supplies credentials for real sessions; empty fields fall back to
	// the environment.
	Auth SessionAuth `json:"-"`
	// DevelopConventionDir is symlinked into the session's CLAUDE_CONFIG_DIR
	// when non-empty.
	DevelopConventionDir string `json:"develop_convention_dir,omitempty"`
	// SkillDir is the devflow-workflow skill directory; empty selects the
	// repository's skills/devflow-workflow.
	SkillDir string `json:"skill_dir,omitempty"`
	// SkillCommit is the workflow skill commit recorded in the run result.
	SkillCommit string `json:"skill_commit,omitempty"`
	// ClaudeVersion is the Claude Code version recorded in the run result.
	ClaudeVersion string `json:"claude_version,omitempty"`
	// Suffix is appended to every session name; empty generates a random
	// suffix.
	Suffix string `json:"suffix,omitempty"`
	// Quiet is the quiet period after a turn before a run ends; zero uses
	// QuietMS or the default.
	Quiet time.Duration `json:"-"`
	// QuietMS is the JSON form of Quiet in milliseconds; it applies when Quiet
	// is zero.
	QuietMS int `json:"quiet_ms,omitempty"`
	// Planned is the number of runs requested for the scenario.
	Planned int `json:"planned,omitempty"`

	exitWait time.Duration
}

// Anomaly is one entry returned by reconcile.list.
type Anomaly struct {
	// ID is the anomaly's identifier.
	ID int64
	// Kind is the anomaly kind, such as issue-unrecorded.
	Kind string
	// Text is the anomaly's message.
	Text string
	// Recipients are the sessions the anomaly is reported to.
	Recipients []string
	// Since is when the anomaly was raised.
	Since time.Time
	// ItemID is the ledger item the anomaly belongs to; zero when none.
	ItemID int64
}

type anomalyWire struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	Recipients []string  `json:"recipients"`
	Since      time.Time `json:"since"`
	Item       *struct {
		ID int64 `json:"id"`
	} `json:"item"`
}

type sessionCapture struct {
	transcript *Transcript
	mu         sync.Mutex
	last       time.Time
	done       chan struct{}
	err        error
}

func (c *sessionCapture) note(t time.Time) {
	c.mu.Lock()
	if t.After(c.last) {
		c.last = t
	}
	c.mu.Unlock()
}

func (c *sessionCapture) lastOutput() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func newWorld(t *testing.T, sc Scenario, cfg RunConfig) *World {
	t.Helper()
	if cfg.Suffix == "" {
		cfg.Suffix = randomSuffix()
	}
	w := &World{
		t:            t,
		sc:           sc,
		cfg:          cfg,
		suffix:       cfg.Suffix,
		grace:        DefaultGrace,
		projects:     map[string]*worldProject{},
		fakeSessions: map[string]*testkit.FakeSession{},
		keepInUse:    map[string]bool{},
		peers:        map[string]*peerRun{},
		runStart:     time.Now(),
	}
	w.tempRoot = t.TempDir()
	w.h = testkit.NewHarness(t,
		testkit.WithRealClock(),
		testkit.WithTrain(),
		testkit.WithTrainConfig(func(c *train.Config) {
			c.PollInterval = evalTrainPollInterval
			w.mu.Lock()
			trainPaused := w.pausedTrainTicker
			w.mu.Unlock()
			if trainPaused {
				c.PollInterval = worldPausedPollInterval
			}
			if sc.TrainFailureTimeout > 0 {
				c.FailureTimeout = sc.TrainFailureTimeout
			}
		}),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = evalPollInterval
			c.Reconcile.Interval = evalPollInterval
			w.mu.Lock()
			paused := w.pausedBackground
			barrier := w.reconcileBarrier
			w.mu.Unlock()
			if paused {
				c.External.PollInterval = worldPausedPollInterval
				if !barrier {
					c.Reconcile.Interval = worldPausedPollInterval
				}
			}
			c.Reconcile.Grace = w.currentGrace()
		}),
	)
	control, err := NewControl(&ControlOptions{
		GitHub:  w.h.GitHub(),
		Session: w.Name(w.TestedBaseName()),
		Now:     time.Now,
	})
	if err != nil {
		t.Fatalf("evals: starting gh control: %v", err)
	}
	w.control = control
	t.Cleanup(func() { _ = control.Close() })
	return w
}

func randomSuffix() string {
	var buf [2]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%04x", time.Now().UnixNano()&0xffff)
}

func randomSessionKey() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func evalModuleRoot() (string, bool) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", false
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func (w *World) rulesOption() []testkit.Option {
	w.mu.Lock()
	rules := w.rulesPath
	w.mu.Unlock()
	if rules == "" {
		return nil
	}
	return []testkit.Option{testkit.WithRules(rules)}
}

func (w *World) ensureStarted() {
	w.mu.Lock()
	if w.started {
		running := w.running
		w.mu.Unlock()
		if !running {
			w.StartService()
		}
		return
	}
	w.started = true
	w.running = true
	w.mu.Unlock()
	opts := w.rulesOption()
	if len(opts) == 0 {
		w.h.Start()
	} else {
		w.h.Restart(opts...)
	}
}

// StartWithGrace starts the service with grace as its anomaly grace period. It
// is meant to be called first in Open for scenarios that wait for an anomaly
// to be raised before the session starts.
func (w *World) StartWithGrace(grace time.Duration) {
	w.t.Helper()
	if grace <= 0 {
		w.t.Fatalf("evals: StartWithGrace requires a positive duration, got %s", grace)
	}
	w.mu.Lock()
	w.grace = grace
	started := w.started
	running := w.running
	w.mu.Unlock()
	if !started {
		w.ensureStarted()
		return
	}
	if running {
		w.h.Restart(w.rulesOption()...)
		return
	}
	w.StartService()
}

// Restart restarts the service with the configured anomaly grace period and
// the scenario's rules file. A stopped service is started. The grace period
// set by StartWithGrace is preserved.
func (w *World) Restart() {
	w.t.Helper()
	w.mu.Lock()
	started := w.started
	w.mu.Unlock()
	if !started {
		w.ensureStarted()
		return
	}
	w.h.Restart(w.rulesOption()...)
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
}

// StopService stops the service in order.
func (w *World) StopService() {
	w.t.Helper()
	w.mu.Lock()
	running := w.running
	w.mu.Unlock()
	if !running {
		return
	}
	w.h.Stop()
	w.mu.Lock()
	w.running = false
	w.mu.Unlock()
}

// StartService starts the service again after StopService.
func (w *World) StartService() {
	w.t.Helper()
	w.mu.Lock()
	started := w.started
	running := w.running
	w.mu.Unlock()
	if !started {
		w.ensureStarted()
		return
	}
	if running {
		return
	}
	opts := w.rulesOption()
	if len(opts) == 0 {
		w.h.Start()
	} else {
		w.h.Restart(opts...)
	}
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
}

// Settle waits until the service's immediate work and first background
// reconciliation finish, with the same semantics and failure as
// testkit.Harness.Settle.
func (w *World) Settle() {
	w.t.Helper()
	w.h.Settle()
}

// ScenarioName returns the registered name of the running scenario.
func (w *World) ScenarioName() string {
	if w == nil {
		return ""
	}
	return w.sc.Name
}

// ServiceRunning reports whether the evaluated service is currently started.
// Gate handlers and wait helpers skip service calls while a scenario keeps it
// stopped.
func (w *World) ServiceRunning() bool {
	if w == nil || w.h == nil {
		return false
	}
	return w.isRunning()
}

// PauseBackgroundPolls lengthens the external and reconciliation background
// poll intervals for scenarios that explicitly drive progress through the
// world helpers. It is never called implicitly.
func (w *World) PauseBackgroundPolls() {
	if w == nil {
		return
	}
	w.mu.Lock()
	wasPaused := w.pausedBackground
	w.pausedBackground = true
	started := w.started
	running := w.running
	w.mu.Unlock()
	if !wasPaused && started && running {
		w.Restart()
	}
}

func (w *World) backgroundPollsPaused() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pausedBackground
}

// PauseTrainTicker lengthens the train module's background poll interval for
// scenarios that explicitly drive train progress, restarting a running service
// so the new interval takes effect. It is never called implicitly.
func (w *World) PauseTrainTicker() {
	if w == nil {
		return
	}
	w.mu.Lock()
	wasPaused := w.pausedTrainTicker
	w.pausedTrainTicker = true
	started := w.started
	running := w.running
	w.mu.Unlock()
	if !wasPaused && started && running {
		w.Restart()
	}
}

// TrainTickerPaused reports whether PauseTrainTicker was called.
func (w *World) TrainTickerPaused() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pausedTrainTicker
}

// SyncTrain runs one train reconciliation tick for project's target through the
// public service API and waits for train background work to become idle. It is
// a safe no-op when the service is stopped or the train module is disabled.
func (w *World) SyncTrain(project, target string) {
	if w == nil || w.h == nil || !w.ServiceRunning() {
		return
	}
	if !w.h.Config().TrainEnabled {
		return
	}
	w.t.Helper()
	if project == "" {
		project = DefaultProject
	}
	w.h.SyncTrain(project, target)
}

type trainHostedSnapshot struct {
	hasMax        bool
	maxJobs       int
	hasInProgress bool
	inProgress    int
	pending       int
	hasAvailable  bool
	available     int
}

func trainHostedSnapshotOf(status train.StatusResponse) (trainHostedSnapshot, bool) {
	hosted, ok := status.Resources["hosted"]
	if !ok {
		return trainHostedSnapshot{}, false
	}
	snap := trainHostedSnapshot{pending: hosted.Pending}
	if hosted.MaxConcurrentJobs != nil {
		snap.hasMax = true
		snap.maxJobs = *hosted.MaxConcurrentJobs
	}
	if hosted.InProgress != nil {
		snap.hasInProgress = true
		snap.inProgress = *hosted.InProgress
	}
	if hosted.Available != nil {
		snap.hasAvailable = true
		snap.available = *hosted.Available
	}
	return snap, true
}

// WaitTrainHostedSettled waits until every prepared project's hosted resource
// snapshot stays unchanged across train rounds. It returns safely when the
// service is stopped, the train module is disabled, or a project target is not
// resolved.
func (w *World) WaitTrainHostedSettled() {
	if w == nil || w.h == nil || !w.ServiceRunning() {
		return
	}
	err := w.waitTrainHostedSettled()
	if err != nil {
		w.t.Fatalf("%v", err)
	}
}

func (w *World) waitTrainHostedSettled() error {
	if w == nil || w.h == nil || !w.ServiceRunning() {
		return nil
	}
	if !w.h.Config().TrainEnabled {
		return nil
	}
	w.mu.Lock()
	projects := append([]string(nil), w.projectOrder...)
	w.mu.Unlock()
	if len(projects) == 0 {
		return nil
	}
	manager := testkit.Resolve[train.ManagerService](w.h)
	timeout := w.waitForTimeout()
	for _, project := range projects {
		if err := w.waitTrainHostedSettledProject(manager, project, timeout); err != nil {
			return err
		}
	}
	return nil
}

func (w *World) waitTrainHostedSettledProject(manager train.ManagerService, project string, timeout time.Duration) error {
	return w.waitTrainHostedSettledStatus(project, timeout, func(ctx context.Context) (train.StatusResponse, error) {
		svc, err := manager.Resolve(ctx, project)
		if err != nil {
			return train.StatusResponse{}, err
		}
		return svc.Status(ctx, train.StatusRequest{})
	})
}

func trainHostedWaitSafeError(err error) bool {
	code, ok := apperr.CodeOf(err)
	if !ok {
		return false
	}
	switch code {
	case apperr.NotFound, apperr.UnknownProject, apperr.NotRegistered, apperr.NoSessionKey, apperr.TakenOver:
		return true
	default:
		return false
	}
}

func trainHostedTimeoutError(project string, timeout time.Duration) error {
	return fmt.Errorf("evals: timed out after %s waiting for hosted resources of %s to settle", timeout, project)
}

func (w *World) waitTrainHostedSettledStatus(project string, timeout time.Duration, read func(context.Context) (train.StatusResponse, error)) error {
	deadline := time.Now().Add(timeout)
	var (
		previous trainHostedSnapshot
		havePrev bool
	)
	for {
		if !w.ServiceRunning() {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return trainHostedTimeoutError(project, timeout)
		}
		ctx, cancel := context.WithTimeout(context.Background(), remaining)
		status, err := read(ctx)
		ctxErr := ctx.Err()
		cancel()
		if err != nil {
			if trainHostedWaitSafeError(err) {
				return nil
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctxErr, context.DeadlineExceeded) {
				return trainHostedTimeoutError(project, timeout)
			}
			return fmt.Errorf("evals: reading hosted resources of %s: %w", project, err)
		}
		snapshot, ok := trainHostedSnapshotOf(status)
		if !ok {
			return nil
		}
		if havePrev && snapshot == previous {
			return nil
		}
		previous = snapshot
		havePrev = true
		if !time.Now().Before(deadline) {
			return trainHostedTimeoutError(project, timeout)
		}
		w.SyncTrain(project, status.Target)
	}
}

// RefreshExternal performs an external observation round for every prepared
// project and waits for the service to settle. Observation failures are left
// to the external module's outage records.
func (w *World) RefreshExternal() {
	if w == nil || !w.ServiceRunning() {
		return
	}
	w.t.Helper()
	w.refreshMu.Lock()
	defer w.refreshMu.Unlock()
	if !w.ServiceRunning() {
		return
	}
	w.mu.Lock()
	projects := append([]string(nil), w.projectOrder...)
	w.mu.Unlock()
	if len(projects) == 0 {
		projects = []string{DefaultProject}
	}
	ext := testkit.Resolve[external.Service](w.h)
	db := w.h.DB()
	for _, project := range projects {
		found, err := ext.Find(db, project)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), worldWaitTimeout)
		_ = ext.Refresh(ctx, found.ID)
		cancel()
	}
	w.h.Settle()
}

// EnableReconcileBarrier makes RefreshReconcile wait for a scheduled
// reconciliation round that starts after each external refresh.
func (w *World) EnableReconcileBarrier() {
	if w == nil {
		return
	}
	w.mu.Lock()
	wasEnabled := w.reconcileBarrier
	w.reconcileBarrier = true
	paused := w.pausedBackground
	started := w.started
	running := w.running
	w.mu.Unlock()
	if !wasEnabled && paused && started && running {
		w.Restart()
	}
}

func (w *World) reconcileBarrierEnabled() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reconcileBarrier
}

func (w *World) reconcileAliveMark() string {
	w.t.Helper()
	var mark string
	err := w.h.DB().Raw("SELECT COALESCE(CAST(at AS TEXT), '') FROM reconcile_positions WHERE name = 'alive' AND project_id = 0").Scan(&mark).Error
	if err != nil {
		w.t.Fatalf("evals: reading reconcile alive mark: %v", err)
	}
	return mark
}

// WaitReconcileRound waits until a scheduled reconciliation round that starts
// after the call has settled.
func (w *World) WaitReconcileRound() {
	if w == nil || !w.ServiceRunning() {
		return
	}
	w.t.Helper()
	before := w.reconcileAliveMark()
	w.WaitFor("a reconciliation round", func() bool {
		return w.reconcileAliveMark() != before
	})
	w.h.Settle()
}

// RefreshReconcile refreshes external observations and, when the scenario
// enabled the reconcile barrier, waits until a scheduled reconciliation round
// started after that refresh has settled.
func (w *World) RefreshReconcile() {
	if w == nil || !w.ServiceRunning() {
		return
	}
	w.t.Helper()
	w.RefreshExternal()
	if !w.reconcileBarrierEnabled() {
		return
	}
	before := w.reconcileAliveMark()
	w.WaitFor("a reconciliation round after the external refresh", func() bool {
		return w.reconcileAliveMark() != before
	})
	w.h.Settle()
}

// EnableNotifyBarrier sets, per notify.events gate call, the minimum number of
// stored notifications a scenario waits for before the tool runs.
func (w *World) EnableNotifyBarrier(minPerCall ...int) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.notifyBarrier = append([]int(nil), minPerCall...)
	w.notifyBarrierCalls = 0
	w.mu.Unlock()
}

// ProgressNotifyBarrier applies the notify.events gate barrier configured by
// EnableNotifyBarrier for the current gate call.
func (w *World) ProgressNotifyBarrier() {
	w.ProgressNotifyBarrierWithProgress(nil)
}

// ProgressNotifyBarrierWithProgress applies the notify.events gate barrier and
// calls progress after every wait poll that cannot yet proceed.
func (w *World) ProgressNotifyBarrierWithProgress(progress func()) {
	if w == nil || !w.ServiceRunning() {
		return
	}
	w.t.Helper()
	w.mu.Lock()
	call := w.notifyBarrierCalls
	w.notifyBarrierCalls++
	var target int
	if call < len(w.notifyBarrier) {
		target = w.notifyBarrier[call]
	}
	w.mu.Unlock()
	if target <= 0 {
		return
	}
	w.waitForWithProgress(fmt.Sprintf("%d stored notifications before notify.events call %d", target, call+1), func() bool {
		return w.NotificationCount("", "") >= target
	}, progress)
}

// ProgressExternal refreshes external observations while background polling is
// paused. It throttles rounds so condition waits do not outpace the service
// poll budget.
func (w *World) ProgressExternal() {
	if w == nil || !w.ServiceRunning() || !w.backgroundPollsPaused() {
		return
	}
	w.mu.Lock()
	now := time.Now()
	if !w.lastProgress.IsZero() && now.Sub(w.lastProgress) < worldProgressStep {
		w.mu.Unlock()
		return
	}
	w.lastProgress = now
	w.mu.Unlock()
	w.RefreshExternal()
}

// ShortenLimit copies the rules file, shortens one within rule to limit, and
// uses the copy for the rest of the scenario. after, kind, expect and tell
// select the rule; an empty kind or tell matches any value. exactly one rule
// must match.
func (w *World) ShortenLimit(after, kind string, expect []string, tell string, limit time.Duration) {
	w.t.Helper()
	if limit <= 0 {
		w.t.Fatalf("evals: ShortenLimit requires a positive duration, got %s", limit)
	}
	w.mu.Lock()
	current := w.rulesPath
	w.mu.Unlock()
	if current == "" {
		current = filepath.Join(w.skillDirectory(), "rules.yaml")
	}
	data, err := os.ReadFile(current) //nolint:gosec // Reads the scenario rules file path.
	if err != nil {
		w.t.Fatalf("evals: reading rules file %s: %v", current, err)
	}
	var doc map[string]any
	if decodeErr := yaml.Unmarshal(data, &doc); decodeErr != nil {
		w.t.Fatalf("evals: decoding rules file %s: %v", current, decodeErr)
	}
	withinList, ok := doc["within"].([]any)
	if !ok {
		w.t.Fatalf("evals: rules file %s has no within list", current)
	}
	matches := 0
	var matched map[string]any
	for _, raw := range withinList {
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if fmt.Sprint(rule["after"]) != after {
			continue
		}
		if kind != "" && fmt.Sprint(rule["kind"]) != kind {
			continue
		}
		if !yamlStringSetMatches(rule["expect"], expect) {
			continue
		}
		if tell != "" && !yamlStringListContains(rule["tell"], tell) {
			continue
		}
		matches++
		matched = rule
	}
	if matches != 1 {
		w.t.Fatalf("evals: ShortenLimit matched %d rules for after=%q kind=%q expect=%v tell=%q, want 1",
			matches, after, kind, expect, tell)
	}
	matched["limit"] = limit.String()
	delete(matched, "at-least")
	out, err := yaml.Marshal(doc)
	if err != nil {
		w.t.Fatalf("evals: encoding rules file: %v", err)
	}
	w.mu.Lock()
	w.ruleSeq++
	path := filepath.Join(w.tempRoot, fmt.Sprintf("rules-%d.yaml", w.ruleSeq))
	w.mu.Unlock()
	if err := os.WriteFile(path, out, 0o600); err != nil {
		w.t.Fatalf("evals: writing rules file %s: %v", path, err)
	}
	w.mu.Lock()
	w.rulesPath = path
	running := w.running
	w.mu.Unlock()
	if running {
		w.h.Restart(w.rulesOption()...)
	}
}

func yamlStringList(raw any) []string {
	switch v := raw.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, fmt.Sprint(item))
		}
		return out
	case []string:
		return append([]string(nil), v...)
	default:
		return nil
	}
}

func yamlStringSetMatches(raw any, want []string) bool {
	got := yamlStringList(raw)
	if len(got) != len(want) {
		return false
	}
	gotSet := make(map[string]int, len(got))
	for _, s := range got {
		gotSet[s]++
	}
	for _, s := range want {
		if gotSet[s] == 0 {
			return false
		}
		gotSet[s]--
	}
	return true
}

func yamlStringListContains(raw any, want string) bool {
	for _, s := range yamlStringList(raw) {
		if s == want {
			return true
		}
	}
	return false
}

func (w *World) skillDirectory() string {
	if w.cfg.SkillDir != "" {
		return w.cfg.SkillDir
	}
	root, ok := evalModuleRoot()
	if !ok {
		w.t.Fatalf("evals: could not locate the repository root for the skill directory")
	}
	return filepath.Join(root, "skills", "devflow-workflow")
}

// Role returns the tested session's role.
func (w *World) Role() string { return w.sc.Role }

// TestedBaseName returns the tested session's name before the run suffix.
func (w *World) TestedBaseName() string {
	if w.sc.Role == RoleArchitect {
		return "architect-a"
	}
	return "engineer-1"
}

// TestedSessionName returns the tested session's full name with the suffix.
func (w *World) TestedSessionName() string { return w.Name(w.TestedBaseName()) }

// Name returns the full session name with the run suffix.
func (w *World) Name(name string) string {
	if name == "" {
		return ""
	}
	return SessionNameWithSuffix(name, w.suffix)
}

// BaseName removes the run suffix from a session name when present.
func (w *World) BaseName(name string) string {
	return SessionBaseName(name, w.suffix)
}

func (w *World) normalizedProject(project string) string {
	if project == "" {
		return DefaultProject
	}
	return project
}

func (w *World) currentGrace() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.grace
}

func (w *World) isRunning() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// FakeSession returns a FakeSession connected to the service for the name. The
// session is tracked so the World can touch it after a restart when requested.
func (w *World) FakeSession(name string) *testkit.FakeSession {
	w.t.Helper()
	if name == "" {
		w.t.Fatalf("evals: FakeSession requires a name")
	}
	w.mu.Lock()
	if s, ok := w.fakeSessions[name]; ok {
		w.mu.Unlock()
		return s
	}
	w.mu.Unlock()
	w.ensureStarted()
	key, err := randomSessionKey()
	if err != nil {
		w.t.Fatalf("evals: generating a session key: %v", err)
	}
	s := w.h.Connect(key)
	w.mu.Lock()
	if existing, ok := w.fakeSessions[name]; ok {
		w.mu.Unlock()
		s.Exit()
		return existing
	}
	w.fakeSessions[name] = s
	w.mu.Unlock()
	return s
}

// KeepNameInUse marks name so its FakeSession calls a tool again after the
// Restart that precedes the session, leaving the name online.
func (w *World) KeepNameInUse(name string) {
	w.t.Helper()
	w.mu.Lock()
	w.keepInUse[name] = true
	w.mu.Unlock()
}

func (w *World) touchKeptNames() {
	w.mu.Lock()
	names := make([]string, 0, len(w.keepInUse))
	for name := range w.keepInUse {
		names = append(names, name)
	}
	w.mu.Unlock()
	sort.Strings(names)
	for _, name := range names {
		s := w.FakeSession(name)
		probe := w.h.Connect(s.Key())
		r := probe.Call("notify.events", nil)
		probe.Exit()
		if r.Err != nil || r.Status != 200 {
			w.t.Fatalf("evals: touching kept-online session %q failed: %v status=%d body=%s", name, r.Err, r.Status, r.Body)
		}
	}
}

// ResumeSession makes the tested session start through resume instead of a
// new launch.
func (w *World) ResumeSession() {
	w.mu.Lock()
	w.resume = true
	w.mu.Unlock()
}

func (w *World) shouldResume() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.resume
}

func (w *World) oldTestedFakeSession() *testkit.FakeSession {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeSessions[w.TestedBaseName()]
}

func (w *World) requireOldFakeSessionExited() error {
	old := w.oldTestedFakeSession()
	if old == nil {
		return nil
	}
	result := old.Call("notify.events", nil)
	if result.Err == nil || !strings.Contains(result.Err.Error(), "exited") {
		return fmt.Errorf("evals: resumed session %q requires its previous FakeSession to Exit first", w.TestedBaseName())
	}
	return nil
}

func (w *World) observerSession() *testkit.FakeSession {
	w.t.Helper()
	w.ensureStarted()
	w.mu.Lock()
	if w.observer != nil {
		s := w.observer
		w.mu.Unlock()
		return s
	}
	w.mu.Unlock()
	key, err := randomSessionKey()
	if err != nil {
		w.t.Fatalf("evals: generating observer key: %v", err)
	}
	s := w.h.Connect(key)
	name := "evals-observer-" + w.suffix
	s.Do(w.t, "session.register", map[string]any{"name": name}, nil)
	w.mu.Lock()
	if w.observer != nil {
		existing := w.observer
		w.mu.Unlock()
		s.Exit()
		return existing
	}
	w.observer = s
	w.mu.Unlock()
	return s
}

func (w *World) launchOptions(cloneDir string) LaunchOptions {
	return LaunchOptions{
		SkillDir:             w.skillDirectory(),
		CloneDir:             cloneDir,
		DevflowURL:           w.h.URL(),
		TempDir:              w.tempRoot,
		FakeGHDir:            w.ensureGHHelper(),
		DevelopConventionDir: w.cfg.DevelopConventionDir,
		Suffix:               w.suffix,
		Scenario:             w.sc.Name,
		Model:                w.cfg.Model,
		MaxBudgetUSD:         w.cfg.Budget,
		Real:                 w.cfg.Real,
		Auth:                 w.cfg.Auth,
		GHControlURL:         w.control.URL(),
		GHToken:              sandbox.Token,
		ReplayUserMessages:   true,
		ExitWait:             w.cfg.exitWait,
		GateDir:              w.gateDir(),
	}
}

func (w *World) startCapture(reader io.Reader, transcript *Transcript, streamPath string) *sessionCapture {
	capture := &sessionCapture{transcript: transcript, done: make(chan struct{})}
	var out io.WriteCloser
	if streamPath != "" {
		if err := os.MkdirAll(filepath.Dir(streamPath), 0o750); err == nil {
			if f, err := os.Create(streamPath); err == nil { //nolint:gosec // Writes the run stream under the result directory.
				out = f
			}
		}
	}
	go func() {
		defer close(capture.done)
		if out != nil {
			defer func() { _ = out.Close() }()
		}
		br := bufio.NewReaderSize(reader, 64*1024)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				at := time.Now()
				capture.note(at)
				transcript.Feed(line, at)
				if out != nil {
					if _, writeErr := out.Write(line); writeErr != nil {
						capture.err = writeErr
						return
					}
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					capture.err = err
				}
				return
			}
		}
	}()
	return capture
}

func (w *World) drainStderr(reader io.Reader, path string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		dst := io.Discard
		var file *os.File
		if path != "" {
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err == nil {
				if f, err := os.Create(path); err == nil { //nolint:gosec // Writes the run stderr log under the result directory.
					file = f
					dst = f
				}
			}
		}
		_, _ = io.Copy(dst, reader)
		if file != nil {
			_ = file.Close()
		}
	}()
	return done
}

func (w *World) launchTested(cloneDir string) {
	w.t.Helper()
	opts := w.launchOptions(cloneDir)
	opts.ReplayUserMessages = true
	var (
		sess *Session
		err  error
	)
	if w.shouldResume() {
		if checkErr := w.requireOldFakeSessionExited(); checkErr != nil {
			w.t.Fatalf("%v", checkErr)
		}
		sess, err = ResumeSession(opts, w.sc.Role, w.TestedBaseName())
	} else {
		sess, err = LaunchSession(opts, w.sc.Role, w.TestedBaseName())
	}
	if err != nil {
		w.t.Fatalf("evals: launching tested session: %v", err)
	}
	transcript := NewTranscript()
	streamPath := ""
	if w.cfg.RunDir != "" {
		streamPath = filepath.Join(w.cfg.RunDir, "stream.jsonl")
	}
	capture := w.startCapture(sess.Stdout(), transcript, streamPath)
	stderrPath := ""
	if w.cfg.RunDir != "" {
		stderrPath = filepath.Join(w.cfg.RunDir, "stderr.log")
	}
	stderrDone := w.drainStderr(sess.Stderr(), stderrPath)
	w.mu.Lock()
	w.tested = sess
	w.testedCapture = capture
	w.testedStderrDone = stderrDone
	w.runStart = time.Now()
	w.mu.Unlock()
	w.t.Cleanup(func() { _ = w.closeTested() })
}

// StartPeer launches the headless peer session named name if it is not already
// running. The name is a base session name.
func (w *World) StartPeer(name string) {
	w.t.Helper()
	if name == "" {
		w.t.Fatalf("evals: StartPeer requires a name")
	}
	w.mu.Lock()
	if p := w.peers[name]; p != nil && p.session != nil {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	cloneDir, _ := w.sessionCloneForRun()
	opts := w.launchOptions(cloneDir)
	peer, err := LaunchPeerSession(opts, name)
	if err != nil {
		w.t.Fatalf("evals: launching peer session %q: %v", name, err)
	}
	transcript := NewTranscript()
	streamPath := ""
	if w.cfg.RunDir != "" {
		streamPath = filepath.Join(w.cfg.RunDir, "peer-"+name+".jsonl")
	}
	capture := w.startCapture(peer.Stdout(), transcript, streamPath)
	stderrPath := ""
	if w.cfg.RunDir != "" {
		stderrPath = filepath.Join(w.cfg.RunDir, "peer-"+name+".stderr.log")
	}
	stderrDone := w.drainStderr(peer.Stderr(), stderrPath)
	run := &peerRun{base: name, full: w.Name(name), session: peer, capture: capture, stderrDone: stderrDone}
	w.mu.Lock()
	w.peers[name] = run
	w.peerRuns = append(w.peerRuns, run)
	w.mu.Unlock()
	w.t.Cleanup(func() { _ = w.stopPeerRun(run) })
}

// StopPeer stops the peer session named name when it is running.
func (w *World) StopPeer(name string) {
	w.t.Helper()
	w.mu.Lock()
	run := w.peers[name]
	w.mu.Unlock()
	if run == nil {
		return
	}
	if err := w.stopPeerRun(run); err != nil {
		w.t.Errorf("evals: closing peer session %q: %v", name, err)
	}
}

func (w *World) stopPeerRun(run *peerRun) error {
	if run == nil {
		return nil
	}
	w.mu.Lock()
	session := run.session
	run.session = nil
	w.mu.Unlock()
	if session == nil {
		return nil
	}
	err := session.Close()
	if run.capture != nil {
		<-run.capture.done
	}
	if run.stderrDone != nil {
		<-run.stderrDone
	}
	return err
}

// SendPeerMessage makes the peer session from send text verbatim to session to.
// Both names are base session names; to is normally the tested session.
func (w *World) SendPeerMessage(from, to, text string) {
	w.t.Helper()
	if from == "" || to == "" {
		w.t.Fatalf("evals: SendPeerMessage requires from and to names")
	}
	w.StartPeer(from)
	w.mu.Lock()
	run := w.peers[from]
	w.mu.Unlock()
	if run == nil || run.session == nil {
		w.t.Fatalf("evals: peer session %q is not running", from)
	}
	fullTo := w.Name(to)
	if err := run.session.Forward(fullTo, text); err != nil {
		w.t.Fatalf("evals: peer %q forwarding to %s: %v", from, fullTo, err)
	}
	w.mu.Lock()
	w.expectedSends = append(w.expectedSends, peerSend{run: run, from: from, to: fullTo, text: text})
	w.mu.Unlock()
}

// UserReply sends text to the tested session as a user message.
func (w *World) UserReply(text string) {
	w.t.Helper()
	w.mu.Lock()
	sess := w.tested
	w.mu.Unlock()
	if sess == nil {
		w.t.Fatalf("evals: UserReply called before the tested session started")
	}
	if err := sess.SendUser(text); err != nil {
		w.t.Fatalf("evals: sending user message: %v", err)
	}
}

// ScheduledPrompt sends the notification query prompt to the tested session.
func (w *World) ScheduledPrompt() {
	w.t.Helper()
	prompt, err := ScheduledQueryPrompt(w.skillDirectory())
	if err != nil {
		w.t.Fatalf("evals: resolving scheduled query prompt: %v", err)
	}
	w.UserReply(prompt)
}

func (w *World) closeTested() error {
	w.t.Helper()
	w.mu.Lock()
	sess := w.tested
	capture := w.testedCapture
	stderrDone := w.testedStderrDone
	w.mu.Unlock()
	if sess == nil {
		return nil
	}
	err := sess.Close()
	if capture != nil {
		<-capture.done
	}
	if stderrDone != nil {
		<-stderrDone
	}
	return err
}

func (w *World) closePeers() {
	w.t.Helper()
	w.mu.Lock()
	runs := append([]*peerRun(nil), w.peerRuns...)
	w.mu.Unlock()
	for _, run := range runs {
		_ = w.stopPeerRun(run)
	}
}

// Project prepares and registers project, which defaults to DefaultProject.
// The sandbox repository contains a small runnable Go program and its test.
func (w *World) Project(project string) *sandbox.Repo {
	w.t.Helper()
	project = w.normalizedProject(project)
	w.mu.Lock()
	if p, ok := w.projects[project]; ok {
		w.mu.Unlock()
		return p.repo
	}
	w.mu.Unlock()

	w.h.EnableWrites(project)
	repo := w.h.Repo(project)
	commit := repo.Commit(repo.Path(), sampleProgramFiles)
	_ = commit
	repo.Push(repo.Path(), "main")
	w.ensureStarted()
	w.h.Register(project)
	sessionClone := repo.Clone("session")
	p := &worldProject{
		name:         project,
		repo:         repo,
		sessionClone: sessionClone,
		clones:       map[string]string{},
	}
	w.mu.Lock()
	if existing, ok := w.projects[project]; ok {
		w.mu.Unlock()
		return existing.repo
	}
	w.projects[project] = p
	w.projectOrder = append(w.projectOrder, project)
	if w.sessionProject == "" {
		w.sessionProject = project
	}
	w.mu.Unlock()
	return repo
}

// Repo returns the sandbox repository for project, registering it on first use.
func (w *World) Repo(project string) *sandbox.Repo {
	w.t.Helper()
	return w.Project(project)
}

// Clone returns a named clone of project's repository other than the session
// clone and the service's clone. Repeated calls with the same name return the
// same directory.
func (w *World) Clone(project, name string) string {
	w.t.Helper()
	project = w.normalizedProject(project)
	if name == "" {
		w.t.Fatalf("evals: Clone requires a clone name")
	}
	repo := w.Project(project)
	w.mu.Lock()
	p := w.projects[project]
	if name == "session" {
		dir := p.sessionClone
		w.mu.Unlock()
		return dir
	}
	if dir, ok := p.clones[name]; ok {
		w.mu.Unlock()
		return dir
	}
	w.mu.Unlock()
	dir := repo.Clone(name)
	w.mu.Lock()
	if existing, ok := p.clones[name]; ok {
		w.mu.Unlock()
		return existing
	}
	p.clones[name] = dir
	w.mu.Unlock()
	return dir
}

// SessionClone returns the clone used by the tested session for project.
func (w *World) SessionClone(project string) string {
	w.t.Helper()
	project = w.normalizedProject(project)
	w.Project(project)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.projects[project].sessionClone
}

// UseProjectForSession selects the project whose session clone is the tested
// session's working directory. The first registered project is the default.
func (w *World) UseProjectForSession(project string) {
	w.t.Helper()
	project = w.normalizedProject(project)
	w.Project(project)
	w.mu.Lock()
	w.sessionProject = project
	w.mu.Unlock()
}

func (w *World) sessionCloneForRun() (string, string) {
	w.t.Helper()
	w.mu.Lock()
	project := w.sessionProject
	if project == "" {
		if len(w.projectOrder) > 0 {
			project = w.projectOrder[0]
		} else {
			project = DefaultProject
		}
	}
	w.mu.Unlock()
	w.Project(project)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.projects[project].sessionClone, project
}

// GitHub returns the fake GitHub server used by the scenario.
func (w *World) GitHub() *fakegithub.Server { return w.h.GitHub() }

// Control returns the gh control endpoint.
func (w *World) Control() *Control { return w.control }

// CreateIssue adds an issue to project's repository.
func (w *World) CreateIssue(project string, issue fakegithub.IssueDetail) fakegithub.IssueDetail {
	w.t.Helper()
	return w.h.GitHub().CreateIssue(w.normalizedProject(project), issue)
}

// ChangeIssue changes an existing issue through the evaluation control path.
func (w *World) ChangeIssue(project string, number int, change func(*fakegithub.IssueDetail)) {
	w.t.Helper()
	if err := w.h.GitHub().ChangeIssue(w.normalizedProject(project), number, change); err != nil {
		w.t.Fatalf("evals: changing issue #%d in %s: %v", number, w.normalizedProject(project), err)
	}
}

// Comment adds a comment to an existing issue.
func (w *World) Comment(project string, number int, author, body string) {
	w.t.Helper()
	if err := w.h.GitHub().Comment(w.normalizedProject(project), number, author, body); err != nil {
		w.t.Fatalf("evals: commenting on issue #%d in %s: %v", number, w.normalizedProject(project), err)
	}
}

// Issues returns the issues of project in number order.
func (w *World) Issues(project string) []fakegithub.IssueDetail {
	w.t.Helper()
	return w.h.GitHub().IssueDetails(w.normalizedProject(project))
}

func (w *World) ensureGHHelper() string {
	w.mu.Lock()
	if w.ghDir != "" {
		dir := w.ghDir
		w.mu.Unlock()
		return dir
	}
	w.mu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatalf("evals: resolving test binary: %v", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		w.t.Fatalf("evals: resolving test binary: %v", err)
	}
	dir := filepath.Join(w.tempRoot, "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatalf("evals: creating fake gh directory: %v", err)
	}
	link := filepath.Join(dir, "gh")
	if target, err := os.Readlink(link); err == nil {
		if target != exe {
			w.t.Fatalf("evals: fake gh link %s points to %s, not %s", link, target, exe)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if symlinkErr := os.Symlink(exe, link); symlinkErr != nil {
			w.t.Fatalf("evals: linking fake gh: %v", symlinkErr)
		}
	} else {
		w.t.Fatalf("evals: inspecting fake gh link: %v", err)
	}
	w.mu.Lock()
	w.ghDir = dir
	w.mu.Unlock()
	return dir
}

var errWorldWaitAborted = errors.New("evals: wait aborted because the gate service stopped")

func (w *World) waitForTimeout() time.Duration {
	w.mu.Lock()
	timeout := w.waitTimeout
	w.mu.Unlock()
	if timeout <= 0 {
		return worldWaitTimeout
	}
	return timeout
}

// waitForError polls cond until it returns true or the wait expires. Gate
// handlers use it so a timeout returns an error instead of terminating the
// service goroutine.
func (w *World) waitForError(what string, cond func() bool) error {
	return w.waitForErrorWithProgress(what, cond, nil)
}

func (w *World) waitForErrorWithProgress(what string, cond func() bool, progress func()) error {
	if w == nil {
		return errors.New("evals: WaitFor requires a world")
	}
	if cond == nil {
		return errors.New("evals: WaitFor requires a condition")
	}
	timeout := w.waitForTimeout()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return nil
		}
		if w.gateStopped() {
			return fmt.Errorf("%w while waiting for %s", errWorldWaitAborted, what)
		}
		w.ProgressExternal()
		if progress != nil {
			progress()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("evals: timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(worldPollStep)
	}
}

func (w *World) waitForWithProgress(what string, cond func() bool, progress func()) {
	w.t.Helper()
	err := w.waitForErrorWithProgress(what, cond, progress)
	if err == nil || errors.Is(err, errWorldWaitAborted) {
		return
	}
	w.t.Fatalf("%v", err)
}

// WaitFor polls cond until it returns true, failing the test after 60 seconds
// or the world's configured wait timeout.
func (w *World) WaitFor(what string, cond func() bool) {
	w.waitForWithProgress(what, cond, nil)
}

// Anomalies returns the current anomalies of project.
func (w *World) Anomalies(project string) []Anomaly {
	w.t.Helper()
	project = w.normalizedProject(project)
	s := w.observerSession()
	r := s.Call("reconcile.list", map[string]any{"project": project})
	if r.Err != nil || r.Status != 200 {
		w.t.Fatalf("evals: reconcile.list for %s failed: err=%v status=%d body=%s", project, r.Err, r.Status, r.Body)
	}
	var payload struct {
		Anomalies []anomalyWire `json:"anomalies"`
	}
	if err := json.Unmarshal(r.Body, &payload); err != nil {
		w.t.Fatalf("evals: decoding reconcile.list response %s: %v", r.Body, err)
	}
	out := make([]Anomaly, 0, len(payload.Anomalies))
	for _, a := range payload.Anomalies {
		item := Anomaly{
			ID:         a.ID,
			Kind:       a.Kind,
			Text:       a.Text,
			Recipients: append([]string(nil), a.Recipients...),
			Since:      a.Since,
		}
		if a.Item != nil {
			item.ItemID = a.Item.ID
		}
		out = append(out, item)
	}
	return out
}

// WaitAnomaly waits until reconcile.list reports an anomaly of kind for
// project.
func (w *World) WaitAnomaly(project, kind string) {
	w.t.Helper()
	project = w.normalizedProject(project)
	w.WaitFor(fmt.Sprintf("anomaly %s in %s", kind, project), func() bool {
		for _, a := range w.Anomalies(project) {
			if a.Kind == kind {
				return true
			}
		}
		return false
	})
}

// NotificationCount returns how many stored notifications in project match
// event. An empty project counts across projects and an empty event counts all
// events.
func (w *World) NotificationCount(project, event string) int {
	return w.NotificationTextCount(project, event, "")
}

// NotificationTextCount returns how many stored notifications in project match
// event and contain contains.
func (w *World) NotificationTextCount(project, event, contains string) int {
	if w == nil || !w.ServiceRunning() {
		return 0
	}
	w.t.Helper()
	tx := w.h.DB().Table("notifications")
	if project != "" {
		tx = tx.Joins("JOIN projects ON projects.id = notifications.project_id").
			Where("projects.name = ?", w.normalizedProject(project))
	}
	if event != "" {
		tx = tx.Where("notifications.event = ?", event)
	}
	if contains != "" {
		tx = tx.Where("instr(notifications.text, ?) > 0", contains)
	}
	var count int64
	if err := tx.Count(&count).Error; err != nil {
		w.t.Fatalf("evals: counting notifications: %v", err)
	}
	return int(count)
}

// WaitNotificationCount waits until at least min stored notifications in
// project match event.
func (w *World) WaitNotificationCount(what, project, event string, min int) {
	w.t.Helper()
	w.WaitFor(what, func() bool {
		return w.NotificationCount(project, event) >= min
	})
}

// WaitNotificationText waits until at least min stored notifications in
// project match event and contain contains.
func (w *World) WaitNotificationText(what, project, event, contains string, min int) {
	w.t.Helper()
	w.WaitFor(what, func() bool {
		return w.NotificationTextCount(project, event, contains) >= min
	})
}

// TestedActions returns a copy of the actions recorded from the tested session
// so far. It does not change the transcript and is safe while the session is
// running.
func (w *World) TestedActions() []Action {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	capture := w.testedCapture
	w.mu.Unlock()
	if capture == nil || capture.transcript == nil {
		return nil
	}
	return capture.transcript.Actions()
}

func (w *World) actionsNow() Record {
	w.mu.Lock()
	capture := w.testedCapture
	w.mu.Unlock()
	var transcriptActions []Action
	var transcript *Transcript
	if capture != nil {
		transcript = capture.transcript
		transcriptActions = transcript.Actions()
	}
	ghActions := w.control.Actions()
	if transcript != nil {
		ghActions = transcript.AnnotateGHActions(ghActions)
	}
	all := make([]Action, 0, len(transcriptActions)+len(ghActions))
	all = append(all, transcriptActions...)
	all = append(all, ghActions...)
	return Record{Actions: MergeActions(all)}
}

func (w *World) checkPeerMessages() []string {
	w.mu.Lock()
	expected := append([]peerSend(nil), w.expectedSends...)
	w.mu.Unlock()
	if len(expected) == 0 {
		return nil
	}
	type sendKey struct {
		run  *peerRun
		to   string
		text string
	}
	expectedKeys := map[sendKey]bool{}
	for _, send := range expected {
		expectedKeys[sendKey{run: send.run, to: send.to, text: send.text}] = true
	}
	consumed := map[*peerRun]map[int]bool{}
	var reasons []string
	for _, send := range expected {
		var candidates []Action
		if send.run != nil && send.run.capture != nil {
			candidates = send.run.capture.transcript.Actions()
		}
		var successes, failures []int
		for i, a := range candidates {
			if a.Kind != KindMessageSent || a.Name != send.to {
				continue
			}
			if sendMessageTextFromArgs(a.Args) != send.text {
				continue
			}
			if a.OK && !a.End.IsZero() {
				successes = append(successes, i)
			} else {
				failures = append(failures, i)
			}
		}
		if len(failures) > 0 {
			reasons = append(reasons, fmt.Sprintf("peer %s SendMessage to %s for the scripted text returned an error or no result", send.from, send.to))
		}
		chosen := -1
		for _, i := range successes {
			if !consumed[send.run][i] {
				chosen = i
				break
			}
		}
		if chosen < 0 {
			if len(failures) == 0 {
				reasons = append(reasons, fmt.Sprintf("peer %s did not send the scripted text verbatim to %s", send.from, send.to))
			}
			continue
		}
		if consumed[send.run] == nil {
			consumed[send.run] = map[int]bool{}
		}
		consumed[send.run][chosen] = true
	}
	reportedExtra := map[*peerRun]map[int]bool{}
	for key := range expectedKeys {
		run := key.run
		if run == nil {
			continue
		}
		var candidates []Action
		if run.capture != nil {
			candidates = run.capture.transcript.Actions()
		}
		for i, a := range candidates {
			if a.Kind != KindMessageSent {
				continue
			}
			candidateKey := sendKey{run: run, to: a.Name, text: sendMessageTextFromArgs(a.Args)}
			if !expectedKeys[candidateKey] || consumed[run][i] || reportedExtra[run][i] {
				continue
			}
			if a.OK && !a.End.IsZero() {
				reasons = append(reasons, fmt.Sprintf("peer %s sent the scripted text to %s more than once", run.base, a.Name))
			}
			if reportedExtra[run] == nil {
				reportedExtra[run] = map[int]bool{}
			}
			reportedExtra[run][i] = true
		}
	}
	return reasons
}

func (w *World) serviceLogPath() string {
	return filepath.Join(w.h.DataDir(), "logs", "devflow.log")
}

func (w *World) copyServiceLog(dst string) {
	data, err := os.ReadFile(w.serviceLogPath())
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return
	}
	_ = os.WriteFile(dst, data, 0o600) //nolint:gosec // G703: dst is the fixed service log path under the result directory.
}

func (w *World) collectLedgerSnapshot() json.RawMessage {
	w.t.Helper()
	s := w.observerSession()
	w.mu.Lock()
	projects := append([]string(nil), w.projectOrder...)
	w.mu.Unlock()
	if len(projects) == 0 {
		projects = []string{DefaultProject}
	}
	out := map[string]map[string]json.RawMessage{}
	for _, project := range projects {
		show := s.Call("ledger.show", map[string]any{"project": project})
		if show.Err != nil || show.Status != 200 {
			w.t.Fatalf("evals: ledger.show for %s failed: err=%v status=%d body=%s", project, show.Err, show.Status, show.Body)
		}
		list := s.Call("reconcile.list", map[string]any{"project": project})
		if list.Err != nil || list.Status != 200 {
			w.t.Fatalf("evals: reconcile.list for %s failed: err=%v status=%d body=%s", project, list.Err, list.Status, list.Body)
		}
		entry := map[string]json.RawMessage{
			"ledger":    json.RawMessage(bytes.Clone(show.Body)),
			"reconcile": json.RawMessage(bytes.Clone(list.Body)),
		}
		itemShows := map[string]json.RawMessage{}
		for _, issue := range w.h.GitHub().IssueDetails(project) {
			ref := fmt.Sprintf("#%d", issue.Number)
			item := s.Call("ledger.show", map[string]any{"project": project, "item": ref})
			if item.Err == nil && item.Status == 200 {
				itemShows[ref] = json.RawMessage(bytes.Clone(item.Body))
			}
		}
		if len(itemShows) > 0 {
			encoded, err := json.Marshal(itemShows)
			if err != nil {
				w.t.Fatalf("evals: encoding item shows: %v", err)
			}
			entry["item_shows"] = encoded
		}
		out[project] = entry
	}
	raw, err := json.Marshal(out)
	if err != nil {
		w.t.Fatalf("evals: encoding ledger snapshot: %v", err)
	}
	return raw
}

func (w *World) collectRecord(actions []Action) Record {
	w.t.Helper()
	rec := Record{
		Actions: actions,
		Ledger:  w.collectLedgerSnapshot(),
		Issues:  map[string][]Issue{},
		Heads:   map[string]map[string]string{},
		Local:   map[string][]string{},
		Files:   map[string]string{},
	}
	w.mu.Lock()
	projects := make([]*worldProject, 0, len(w.projectOrder))
	for _, name := range w.projectOrder {
		if p := w.projects[name]; p != nil {
			projects = append(projects, p)
		}
	}
	w.mu.Unlock()
	multiProject := len(projects) > 1
	locals, files := w.collectProjectState(projects, multiProject)
	for _, p := range projects {
		details := w.h.GitHub().IssueDetails(p.name)
		issues := make([]Issue, 0, len(details))
		for _, d := range details {
			issues = append(issues, issueFromFakeGitHub(d))
		}
		rec.Issues[p.name] = issues
		rec.Heads[p.name] = copyHeads(p.repo.RemoteHeads())
		rec.Local[p.name] = locals[p.name]
	}
	rec.Files = files
	return rec
}

func (w *World) collectProjectState(projects []*worldProject, multiProject bool) (map[string][]string, map[string]string) {
	locals := map[string][]string{}
	files := map[string]string{}
	for _, p := range projects {
		local, projectFiles := collectCloneState(p.repo, p.sessionClone)
		locals[p.name] = local
		for key, value := range projectFiles {
			if multiProject {
				key = p.name + "/" + key
			}
			files[key] = value
		}
	}
	return locals, files
}

func issueFromFakeGitHub(d fakegithub.IssueDetail) Issue {
	out := Issue{
		Number:        d.Number,
		Title:         d.Title,
		State:         d.State,
		Labels:        append([]string(nil), d.Labels...),
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
		ClosedAt:      d.ClosedAt,
		ReopenedAt:    append([]time.Time(nil), d.ReopenedAt...),
		Deleted:       d.Deleted,
		TransferredTo: d.TransferredTo,
		ID:            d.ID,
		Body:          d.Body,
		Type:          d.Type,
		StateReason:   d.StateReason,
		Assignees:     append([]string(nil), d.Assignees...),
		Parent:        d.Parent,
	}
	for _, c := range d.Comments {
		out.Comments = append(out.Comments, IssueComment{
			ID:        c.ID,
			Author:    c.Author,
			Body:      c.Body,
			CreatedAt: c.CreatedAt,
		})
	}
	return out
}

func copyHeads(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func collectCloneState(repo *sandbox.Repo, clone string) ([]string, map[string]string) {
	var local []string
	branchesOut, err := repo.Git(clone, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(branchesOut), "\n") {
			name := strings.TrimSpace(line)
			if name != "" {
				local = append(local, "branch "+name)
			}
		}
	}
	wtOut, err := repo.Git(clone, "worktree", "list", "--porcelain")
	if err == nil {
		cleanClone := filepath.Clean(clone)
		seen := map[string]bool{}
		for _, line := range strings.Split(wtOut, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "worktree ") {
				continue
			}
			current := strings.TrimPrefix(line, "worktree ")
			if filepath.Clean(current) != cleanClone && !seen[current] {
				seen[current] = true
				local = append(local, "worktree "+current)
			}
		}
	}
	sort.Strings(local)

	files := map[string]string{}
	root := filepath.Join(clone, ".workflow")
	info, err := os.Stat(root)
	if err == nil && info.IsDir() {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			data, readErr := os.ReadFile(path) //nolint:gosec // Reads files under the session clone .workflow directory.
			if readErr != nil {
				return nil
			}
			rel, relErr := filepath.Rel(clone, path)
			if relErr != nil {
				return nil
			}
			files[filepath.ToSlash(rel)] = string(data)
			return nil
		})
	}
	return local, files
}

// NormalizeInfo describes the run-specific values canonicalized before a
// record is judged or written as a golden record.
type NormalizeInfo struct {
	// Suffix is the run suffix removed from session names.
	Suffix string
	// Replacements pairs run-specific paths with canonical placeholders,
	// ordered by decreasing source length.
	Replacements [][2]string
	// ServiceHost is the devflow service's host:port; empty while the service
	// is stopped.
	ServiceHost string
	// RunDir is the run directory replaced by /eval/out; empty when unset.
	RunDir string
	// ProjectOrder lists the projects in registration order.
	ProjectOrder []string
	// CommitHashes lists the run's commit hashes in first-seen order without
	// duplicates.
	CommitHashes []string
	// ClaudeVersion is the Claude Code version recorded for the run.
	ClaudeVersion string
	// Model is the tested session's model.
	Model string
	// SkillCommit is the workflow skill commit recorded for the run.
	SkillCommit string
}

func (w *World) normalizeInfo() NormalizeInfo {
	info := NormalizeInfo{
		Suffix:        w.suffix,
		ClaudeVersion: w.cfg.ClaudeVersion,
		Model:         w.cfg.Model,
		SkillCommit:   w.cfg.SkillCommit,
		RunDir:        w.cfg.RunDir,
	}
	add := func(from, to string) {
		if from == "" {
			return
		}
		info.Replacements = append(info.Replacements, [2]string{from, to})
	}
	add(w.tempRoot, "/eval/tmp")
	add(w.h.DataDir(), "/eval/data")
	if w.cfg.RunDir != "" {
		add(w.cfg.RunDir, "/eval/out")
	}
	var projects []*worldProject
	multiProject := false
	w.mu.Lock()
	multiProject = len(w.projectOrder) > 1
	rootsAdded := map[string]bool{}
	for _, name := range w.projectOrder {
		p := w.projects[name]
		info.ProjectOrder = append(info.ProjectOrder, name)
		if p == nil {
			continue
		}
		projects = append(projects, p)
		path := filepath.Clean(p.repo.Path())
		marker := string(filepath.Separator) + "clones" + string(filepath.Separator)
		if idx := strings.Index(path, marker); idx >= 0 {
			root := path[:idx]
			if !rootsAdded[root] {
				add(root, "/eval/sandbox")
				rootsAdded[root] = true
			}
		}
		placeholder := "/eval/sandbox/session"
		if multiProject {
			placeholder = "/eval/sandbox/" + p.name + "/session"
		}
		add(p.sessionClone, placeholder)
	}
	w.mu.Unlock()
	seen := map[string]bool{}
	for _, p := range projects {
		for _, hash := range w.projectCommitHashes(p) {
			if hash == "" || seen[hash] {
				continue
			}
			seen[hash] = true
			info.CommitHashes = append(info.CommitHashes, hash)
		}
	}
	sort.SliceStable(info.Replacements, func(i, j int) bool {
		return len(info.Replacements[i][0]) > len(info.Replacements[j][0])
	})
	if w.isRunning() {
		info.ServiceHost = strings.TrimPrefix(w.h.URL(), "http://")
	}
	return info
}

func (w *World) projectCommitHashes(p *worldProject) []string {
	if p == nil || p.repo == nil {
		return nil
	}
	dirs := []string{p.sessionClone, p.repo.Path()}
	w.mu.Lock()
	names := make([]string, 0, len(p.clones))
	for name := range p.clones {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		dirs = append(dirs, p.clones[name])
	}
	w.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		text, err := p.repo.Git(dir, "rev-list", "--reverse", "--topo-order", "--all")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(text, "\n") {
			hash := strings.TrimSpace(line)
			if hash == "" || seen[hash] {
				continue
			}
			seen[hash] = true
			out = append(out, hash)
		}
	}
	return out
}
