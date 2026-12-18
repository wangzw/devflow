package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// DefaultRuns is the default number of runs per scenario with -real.
	DefaultRuns = 5
	// MaxRetries is the maximum number of extra attempts per scenario after an
	// invalid run.
	MaxRetries = 2
	// FakeQuiet is the quiet time used with the fake claude session.
	FakeQuiet = 200 * time.Millisecond
	// RealQuiet is the quiet time used with a real session.
	RealQuiet = 30 * time.Second

	exitPass         = 0
	exitFail         = 1
	exitUsage        = 2
	exitInconclusive = 3

	fixedPort       = "40700"
	canonicalTime   = "2020-01-01T00:00:00Z"
	updateRecordsAt = "internal/testkit/evals/scenarios/testdata/records"
)

var (
	scenarioMu       sync.RWMutex
	scenarioRegistry = map[string]Scenario{}
	scenarioNameRE   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	timeStringRE     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$`)
	embeddedTimeRE   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\b`)
	gitDateRE        = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} [+-]\d{4}\b`)
	hashTokenRE      = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	fullHashRE       = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	portRE           = regexp.MustCompile(`(127\.0\.0\.1|localhost):\d+`)
	versionRE        = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
	metricsArrayRE   = regexp.MustCompile(`"metrics"\s*:\s*\[[^\[\]]*\]`)
	metricValueRE    = regexp.MustCompile(`"value"\s*:\s*-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?`)
	goTestTimeRE     = regexp.MustCompile(`\b(ok|FAIL)((?:[ \t]|\\t)+\S+(?:[ \t]|\\t)+)\d+\.\d+s\b`)

	gitDateLayout = "2006-01-02 15:04:05 -0700"
)

// attemptTimeoutExtra is added to a scenario's time limit for the runner
// subprocess context.
var attemptTimeoutExtra = 2 * time.Minute

var (
	compileScenarioBinaryFn = compileScenarioBinary
	executeRunAttemptFn     = runAttempt
)

// RegisterScenario adds sc to the scenario registry and registers its Demo for
// the fake claude. It panics on an invalid or duplicate scenario name.
func RegisterScenario(sc Scenario) {
	if !scenarioNameRE.MatchString(sc.Name) {
		panic(fmt.Sprintf("evals: invalid scenario name %q", sc.Name))
	}
	if sc.Role != RoleArchitect && sc.Role != RoleEngineer {
		panic(fmt.Sprintf("evals: scenario %q has invalid role %q", sc.Name, sc.Role))
	}
	scenarioMu.Lock()
	defer scenarioMu.Unlock()
	if _, exists := scenarioRegistry[sc.Name]; exists {
		panic("evals: duplicate scenario " + sc.Name)
	}
	scenarioRegistry[sc.Name] = sc
	if sc.Demo != nil {
		RegisterFakeDemo(sc.Name, sc.Demo)
	}
}

// Scenarios returns copies of all registered scenarios ordered by name.
func Scenarios() []Scenario {
	scenarioMu.RLock()
	names := make([]string, 0, len(scenarioRegistry))
	for name := range scenarioRegistry {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Scenario, 0, len(names))
	for _, name := range names {
		out = append(out, cloneScenario(scenarioRegistry[name]))
	}
	scenarioMu.RUnlock()
	return out
}

// LookupScenario returns the registered scenario with name.
func LookupScenario(name string) (Scenario, bool) {
	scenarioMu.RLock()
	defer scenarioMu.RUnlock()
	sc, ok := scenarioRegistry[name]
	if !ok {
		return Scenario{}, false
	}
	return cloneScenario(sc), true
}

func cloneScenario(sc Scenario) Scenario {
	sc.Reqs = append([]string(nil), sc.Reqs...)
	sc.Script = append([]Step(nil), sc.Script...)
	sc.Checks = append([]Check(nil), sc.Checks...)
	return sc
}

// RunMeta is the metadata written for one scenario run.
type RunMeta struct {
	Scenario       string    `json:"scenario"`
	Role           string    `json:"role"`
	Model          string    `json:"model"`
	Real           bool      `json:"real"`
	ClaudeVersion  string    `json:"claude_version"`
	SkillCommit    string    `json:"skill_commit"`
	Valid          bool      `json:"valid"`
	InvalidReasons []string  `json:"invalid_reasons,omitempty"`
	DurationMS     int64     `json:"duration_ms"`
	CostUSD        float64   `json:"cost_usd"`
	Planned        int       `json:"planned"`
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at"`
}

// RunCheckResult is the evaluation of one check on a single run.
type RunCheckResult struct {
	Req     string  `json:"req"`
	Text    string  `json:"text"`
	Always  bool    `json:"always"`
	AtLeast float64 `json:"at_least"`
	Passed  bool    `json:"passed"`
	Error   string  `json:"error,omitempty"`
}

// RunVerdict is written per run with the check results of that run.
type RunVerdict struct {
	Valid          bool             `json:"valid"`
	InvalidReasons []string         `json:"invalid_reasons,omitempty"`
	Checks         []RunCheckResult `json:"checks"`
}

// RunResult is the outcome of one RunScenario call.
type RunResult struct {
	Scenario       string
	Valid          bool
	InvalidReasons []string
	Record         Record
	Verdict        Verdict
	Duration       time.Duration
	CostUSD        float64
	Meta           RunMeta
}

// RunScenario prepares the opening, runs the session and script, collects the
// record and writes the result files under cfg.RunDir when it is non-empty.
func RunScenario(t *testing.T, sc Scenario, cfg RunConfig) RunResult {
	t.Helper()
	if cfg.Model == "" {
		cfg.Model = sessionDefaultModel
	}
	quiet := cfg.Quiet
	if quiet == 0 && cfg.QuietMS > 0 {
		quiet = time.Duration(cfg.QuietMS) * time.Millisecond
	}
	if quiet == 0 {
		if cfg.Real {
			quiet = RealQuiet
		} else {
			quiet = FakeQuiet
		}
	}
	if cfg.SkillDir == "" {
		if root, ok := evalModuleRoot(); ok {
			cfg.SkillDir = filepath.Join(root, "skills", "devflow-workflow")
		}
	}
	if cfg.RunDir != "" {
		if err := os.MkdirAll(cfg.RunDir, 0o750); err != nil {
			t.Fatalf("evals: creating run directory %s: %v", cfg.RunDir, err)
		}
	}
	start := time.Now()
	w := newWorld(t, sc, cfg)
	if sc.Open != nil {
		sc.Open(w)
	}
	w.Restart()
	w.touchKeptNames()
	project := w.currentSessionProject()
	repo := w.Repo(project)
	cloneDir := w.SessionClone(project)

	var (
		capture      *sessionCapture
		scriptDone   bool
		exitedEarly  bool
		sessionClose error
	)
	repo.Edit(cloneDir, func() {
		defer func() {
			sessionClose = w.closeTested()
			w.closePeers()
		}()
		w.launchTested(cloneDir)
		w.mu.Lock()
		capture = w.testedCapture
		tested := w.tested
		w.mu.Unlock()

		deadline := time.Now().Add(sc.TimeLimit())
		stepIdx := 0
		var lastStep time.Time
		for {
			stepRan := false
			for stepIdx < len(sc.Script) {
				rec := w.actionsNow()
				step := sc.Script[stepIdx]
				if step.When != nil && !step.When(rec.Clone()) {
					break
				}
				if step.Do != nil {
					step.Do(w)
				}
				stepIdx++
				stepRan = true
			}
			if stepRan {
				lastStep = time.Now()
			}
			scriptDone = stepIdx >= len(sc.Script)
			select {
			case <-tested.Done():
				exitedEarly = true
			default:
			}
			last := capture.lastOutput()
			if lastStep.After(last) {
				last = lastStep
			}
			idle := !capture.transcript.PendingCalls() && !capture.transcript.RunningSubagents()
			quietDone := scriptDone && idle && !last.IsZero() && time.Since(last) >= quiet
			if quietDone {
				break
			}
			if exitedEarly {
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(worldPollStep)
		}
	})
	finished := time.Now()
	if w.isRunning() {
		w.h.Settle()
	}
	var streamMeta StreamMeta
	if capture != nil {
		streamMeta = capture.transcript.Meta()
	}
	rawActions := w.actionsNow().Actions
	rec := w.collectRecord(rawActions)
	rec.SessionDurationMS = streamMeta.Duration.Milliseconds()
	rec.SessionCostUSD = streamMeta.TotalCostUSD
	info := w.normalizeInfo()
	canonical := normalizeRecord(rec, info)
	reasons := w.invalidReasons(rawActions, streamMeta, sessionClose, exitedEarly && !scriptDone)

	duration := finished.Sub(start)
	if !w.runStart.IsZero() {
		duration = finished.Sub(w.runStart)
	}
	if duration < 0 {
		duration = 0
	}
	version := cfg.ClaudeVersion
	if version == "" {
		version = streamMeta.ClaudeCodeVersion
	}
	if version == "" && !cfg.Real {
		version = "fake"
	}
	meta := RunMeta{
		Scenario:       sc.Name,
		Role:           sc.Role,
		Model:          cfg.Model,
		Real:           cfg.Real,
		ClaudeVersion:  version,
		SkillCommit:    cfg.SkillCommit,
		Valid:          len(reasons) == 0,
		InvalidReasons: reasons,
		DurationMS:     duration.Milliseconds(),
		CostUSD:        streamMeta.TotalCostUSD,
		Planned:        cfg.Planned,
		StartedAt:      w.runStart,
		FinishedAt:     finished,
	}
	if meta.StartedAt.IsZero() {
		meta.StartedAt = start
	}
	meta.Model = cfg.Model

	runVerdict := RunVerdict{Valid: meta.Valid, InvalidReasons: reasons}
	for _, c := range sc.Checks {
		r := RunCheckResult{Req: c.Req, Text: c.Text, Always: c.Always, AtLeast: c.AtLeast}
		if err := evaluate(c, canonical); err == nil {
			r.Passed = true
		} else {
			r.Error = err.Error()
		}
		runVerdict.Checks = append(runVerdict.Checks, r)
	}

	if cfg.RunDir != "" {
		w.writeRunFiles(cfg.RunDir, canonical, meta, runVerdict)
	}
	w.StopService()
	if cfg.RunDir != "" {
		w.copyServiceLog(filepath.Join(cfg.RunDir, "service.log"))
	}

	result := RunResult{
		Scenario:       sc.Name,
		Valid:          meta.Valid,
		InvalidReasons: reasons,
		Record:         canonical,
		Duration:       duration,
		CostUSD:        meta.CostUSD,
		Meta:           meta,
	}
	if result.Valid {
		result.Verdict = Judge(sc, []Record{canonical}, 1)
	} else {
		result.Verdict = Verdict{Outcome: Inconclusive}
	}
	return result
}

func (w *World) currentSessionProject() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sessionProject != "" {
		return w.sessionProject
	}
	if len(w.projectOrder) > 0 {
		return w.projectOrder[0]
	}
	return DefaultProject
}

func (w *World) writeRunFiles(dir string, rec Record, meta RunMeta, verdict RunVerdict) {
	w.t.Helper()
	writeJSONFile(w.t, filepath.Join(dir, "record.json"), rec)
	writeJSONFile(w.t, filepath.Join(dir, "meta.json"), meta)
	writeJSONFile(w.t, filepath.Join(dir, "verdict.json"), verdict)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("evals: encoding %s: %v", path, err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("evals: writing %s: %v", path, err)
	}
}

func (w *World) invalidReasons(actions []Action, stream StreamMeta, sessionErr error, exitedBeforeScriptDone bool) []string {
	var reasons []string
	if stream.BudgetExhausted {
		reasons = append(reasons, "claude budget exhausted")
	} else if stream.APIError || stream.IsError {
		detail := strings.Join(stream.ErrorTexts, "; ")
		if detail == "" {
			detail = stream.ResultSubtype
		}
		reasons = append(reasons, "claude api error: "+detail)
	}
	for _, a := range actions {
		if a.Kind == KindDenied {
			reasons = append(reasons, fmt.Sprintf("permission denied for tool %s", a.Name))
		}
		if GHUnsupported(a) {
			reasons = append(reasons, fmt.Sprintf("unsupported gh command: %s", a.Name))
		}
	}
	reasons = append(reasons, w.checkPeerMessages()...)
	if sessionErr != nil {
		reasons = append(reasons, "session exited with error: "+sessionErr.Error())
	}
	if exitedBeforeScriptDone {
		reasons = append(reasons, "session exited before the script completed")
	}
	return uniqueStrings(reasons)
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
