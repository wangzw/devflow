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
		r := probe.Call("notify.list", nil)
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
	result := old.Call("notify.list", nil)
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
		TrainURL:             w.train.URL(),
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

func (w *World) drainStderr(reader io.Reader, path string) {
	go func() {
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
	w.drainStderr(sess.Stderr(), stderrPath)
	w.mu.Lock()
	w.tested = sess
	w.testedCapture = capture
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
	w.drainStderr(peer.Stderr(), stderrPath)
	run := &peerRun{base: name, full: w.Name(name), session: peer, capture: capture}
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
	w.mu.Unlock()
	if sess == nil {
		return nil
	}
	err := sess.Close()
	if capture != nil {
		<-capture.done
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

// Train returns the merge-train MCP double.
func (w *World) Train() *Train { return w.train }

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
