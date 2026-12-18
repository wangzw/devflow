package evals

import (
	"bufio"
	"bytes"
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

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	// DefaultProject is the project name used when a scenario omits one.
	DefaultProject = "acme/demo"
	// DefaultGrace is the service's default anomaly grace period.
	DefaultGrace = 20 * time.Minute

	shortGrace       = time.Second
	worldWaitTimeout = 60 * time.Second
	worldPollStep    = 20 * time.Millisecond
)

// evalPollInterval is the external and reconciliation poll interval used by
// scenario Harnesses. Tests that wait on a reconciliation cycle shorten it
// locally so they do not spend a full second per cycle.
var evalPollInterval = time.Second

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
	base    string
	full    string
	session *PeerSession
	capture *sessionCapture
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
	train    *Train

	mu             sync.Mutex
	started        bool
	running        bool
	grace          time.Duration
	rulesPath      string
	ruleSeq        int
	projects       map[string]*worldProject
	projectOrder   []string
	sessionProject string
	fakeSessions   map[string]*testkit.FakeSession
	keepInUse      map[string]bool
	observer       *testkit.FakeSession
	resume         bool
	peers          map[string]*peerRun
	peerRuns       []*peerRun
	expectedSends  []peerSend
	tested         *Session
	testedCapture  *sessionCapture
	runStart       time.Time
	trainMu        sync.Mutex
}

// RunConfig configures one scenario run in an evaluation process.
type RunConfig struct {
	RunDir               string        `json:"run_dir,omitempty"`
	Model                string        `json:"model,omitempty"`
	Real                 bool          `json:"real,omitempty"`
	Budget               float64       `json:"budget,omitempty"`
	Auth                 SessionAuth   `json:"-"`
	DevelopConventionDir string        `json:"develop_convention_dir,omitempty"`
	SkillDir             string        `json:"skill_dir,omitempty"`
	SkillCommit          string        `json:"skill_commit,omitempty"`
	ClaudeVersion        string        `json:"claude_version,omitempty"`
	Suffix               string        `json:"suffix,omitempty"`
	Quiet                time.Duration `json:"-"`
	QuietMS              int           `json:"quiet_ms,omitempty"`
	Planned              int           `json:"planned,omitempty"`

	exitWait time.Duration
}

// Anomaly is one entry returned by reconcile.list.
type Anomaly struct {
	ID         int64
	Kind       string
	Text       string
	Recipients []string
	Since      time.Time
	ItemID     int64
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
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = evalPollInterval
			c.Reconcile.Interval = evalPollInterval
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

	train, err := NewTrain(&TrainOptions{
		Heads:          w.trainHeads,
		Land:           w.trainLand,
		DeleteBranch:   w.trainDeleteBranch,
		ValidateLinear: w.trainValidateLinear,
		Now:            time.Now,
	})
	if err != nil {
		t.Fatalf("evals: starting merge-train double: %v", err)
	}
	w.train = train
	t.Cleanup(func() { _ = train.Close() })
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
