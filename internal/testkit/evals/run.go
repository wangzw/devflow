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
	"syscall"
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
	// Scenario is the registered scenario name.
	Scenario string `json:"scenario"`
	// Role is the session role the scenario runs as.
	Role string `json:"role"`
	// Model is the model name requested for the tested session.
	Model string `json:"model"`
	// Real reports whether the session was a real Claude Code session.
	Real bool `json:"real"`
	// ClaudeVersion is the Claude Code version, or "fake" for a fake run.
	ClaudeVersion string `json:"claude_version"`
	// SkillCommit is the commit of the skill tree used for the run.
	SkillCommit string `json:"skill_commit"`
	// Valid reports whether the run counts toward the verdict.
	Valid bool `json:"valid"`
	// InvalidReasons lists why the run is invalid.
	InvalidReasons []string `json:"invalid_reasons,omitempty"`
	// DurationMS is the run duration in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// CostUSD is the session cost in US dollars.
	CostUSD float64 `json:"cost_usd"`
	// Planned is the number of runs planned for the scenario.
	Planned int `json:"planned"`
	// StartedAt is when the run started.
	StartedAt time.Time `json:"started_at"`
	// FinishedAt is when the run finished.
	FinishedAt time.Time `json:"finished_at"`
}

// RunCheckResult is the evaluation of one check on a single run.
type RunCheckResult struct {
	// Req is the requirement ID copied from the check.
	Req string `json:"req"`
	// Text is the failure message copied from the check.
	Text string `json:"text"`
	// Always reports whether the check must pass on every valid run.
	Always bool `json:"always"`
	// AtLeast is the minimum fraction of valid runs that must pass.
	AtLeast float64 `json:"at_least"`
	// Passed reports whether the check passed on this run.
	Passed bool `json:"passed"`
	// Error is the error text of a failed check.
	Error string `json:"error,omitempty"`
}

// RunVerdict is written per run with the check results of that run.
type RunVerdict struct {
	// Valid reports whether the run is valid.
	Valid bool `json:"valid"`
	// InvalidReasons lists why the run is invalid.
	InvalidReasons []string `json:"invalid_reasons,omitempty"`
	// Checks holds one result per scenario check, in check order.
	Checks []RunCheckResult `json:"checks"`
}

// RunResult is the outcome of one RunScenario call.
type RunResult struct {
	// Scenario is the registered scenario name.
	Scenario string
	// Valid reports whether the run is valid.
	Valid bool
	// InvalidReasons lists why the run is invalid.
	InvalidReasons []string
	// Record is the normalized record of the run.
	Record Record
	// Verdict is the verdict over the valid record, or inconclusive when the run is invalid.
	Verdict Verdict
	// Duration is the run duration.
	Duration time.Duration
	// CostUSD is the session cost in US dollars.
	CostUSD float64
	// Meta is the metadata written for the run.
	Meta RunMeta

	// activeDuration is how long the run loop waited after the scenario
	// started, excluding launch, setup and teardown.
	activeDuration time.Duration
	// hitTimeLimit reports whether the run loop stopped because the scenario
	// time limit expired.
	hitTimeLimit bool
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
	if w.gateEnabled() {
		if err := w.startGateService(); err != nil {
			w.stopGateService()
			t.Fatalf("evals: starting gate service: %v", err)
		}
		defer w.stopGateService()
	}
	w.Restart()
	w.touchKeptNames()
	project := w.currentSessionProject()
	repo := w.Repo(project)
	cloneDir := w.SessionClone(project)

	var (
		capture        *sessionCapture
		scriptDone     bool
		exitedEarly    bool
		sessionClose   error
		activeDuration time.Duration
		hitTimeLimit   bool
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

		activeStart := time.Now()
		deadline := activeStart.Add(sc.TimeLimit())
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
				hitTimeLimit = true
				break
			}
			time.Sleep(worldPollStep)
		}
		activeDuration = time.Since(activeStart)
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
		activeDuration: activeDuration,
		hitTimeLimit:   hitTimeLimit,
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

func parseTimeString(s string) (time.Time, bool) {
	if !timeStringRE.MatchString(s) {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func normalizeRecord(rec Record, info NormalizeInfo) Record {
	out := rec.Clone()
	messageNumbers := map[int]int{}
	nextMessage := 0
	for i := range out.Actions {
		out.Actions[i].Seq = i
		if message := out.Actions[i].Message; message != 0 {
			number, ok := messageNumbers[message]
			if !ok {
				nextMessage++
				number = nextMessage
				messageNumbers[message] = number
			}
			out.Actions[i].Message = number
		}
	}
	canonicalizeVolatileRecords(&out)
	clampActionEventTimes(out.Actions)
	repls := append([][2]string(nil), info.Replacements...)
	sort.SliceStable(repls, func(i, j int) bool { return len(repls[i][0]) > len(repls[j][0]) })

	base, _ := time.Parse(time.RFC3339Nano, canonicalTime)
	canonicalTimes, coarseTimes := canonicalTimeMap(out, base)
	mapTime := func(t time.Time) time.Time {
		if t.IsZero() {
			return t
		}
		u := t.UTC()
		if mapped, ok := canonicalTimes[u.UnixNano()]; ok {
			return mapped
		}
		return u
	}

	var commitHashes []string
	seenHash := map[string]bool{}
	addHash := func(token string) {
		if len(token) != 40 || seenHash[token] {
			return
		}
		for i := 0; i < len(token); i++ {
			c := token[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return
			}
		}
		seenHash[token] = true
		commitHashes = append(commitHashes, token)
	}
	walkRecordStrings(out, func(s string) {
		for _, match := range fullHashRE.FindAllString(s, -1) {
			addHash(match)
		}
	})
	for _, hash := range info.CommitHashes {
		addHash(strings.TrimSpace(hash))
	}
	hashMap := make(map[string]string, len(commitHashes))
	for i, hash := range commitHashes {
		hashMap[hash] = fmt.Sprintf("%040x", i+1)
	}
	canonicalHashes := func(s string) string {
		if len(commitHashes) == 0 {
			return s
		}
		return hashTokenRE.ReplaceAllStringFunc(s, func(token string) string {
			if repl, ok := hashMap[token]; ok {
				return repl
			}
			for _, full := range commitHashes {
				if len(token) <= len(full) && strings.HasPrefix(full, token) {
					return hashMap[full][:len(token)]
				}
			}
			return token
		})
	}
	canonicalString := func(s string) string {
		for _, pair := range repls {
			if pair[0] != "" {
				s = strings.ReplaceAll(s, pair[0], pair[1])
			}
		}
		if info.Suffix != "" {
			s = strings.ReplaceAll(s, "-"+info.Suffix, "")
		}
		s = portRE.ReplaceAllString(s, "${1}:"+fixedPort)
		return canonicalHashes(s)
	}
	replaceEmbeddedTimes := func(s string) string {
		s = embeddedTimeRE.ReplaceAllStringFunc(s, func(match string) string {
			parsed, ok := parseTimeString(match)
			if !ok {
				return match
			}
			return mapTime(parsed).Format(time.RFC3339Nano)
		})
		s = gitDateRE.ReplaceAllStringFunc(s, func(match string) string {
			parsed, err := time.Parse(gitDateLayout, match)
			if err != nil {
				return match
			}
			return mapTime(parsed).UTC().Format(gitDateLayout)
		})
		return s
	}
	transformString := func(s string) string {
		if parsed, ok := parseTimeString(s); ok {
			return mapTime(parsed).Format(time.RFC3339Nano)
		}
		s = canonicalString(replaceEmbeddedTimes(s))
		return goTestTimeRE.ReplaceAllString(s, `${1}${2}0.000s`)
	}

	for i := range out.Actions {
		a := &out.Actions[i]
		a.Start = mapTime(a.Start)
		a.End = mapTime(a.End)
		a.Name = transformString(a.Name)
		a.Args = transformRawJSON(a.Args, transformString, transformString)
		resultTransform := transformString
		if a.Kind == KindTool && a.Name == "ledger.show" {
			resultTransform = func(s string) string {
				return canonicalizeMetricValues(transformString(s))
			}
		}
		a.Result = transformRawJSON(a.Result, resultTransform, transformString)
		if a.Kind == KindTool && a.Name == "ledger.show" {
			a.Result = canonicalizeRawMetricValues(a.Result)
		}
	}
	out.Ledger = transformRawJSON(out.Ledger, transformString, transformString)
	out.Ledger = canonicalizeRawMetricValues(out.Ledger)
	// Whole-second user text is a rounded timestamp; an issue time equalling it
	// depends on which wall-clock second the run happened in, so a pure user-text
	// key is not a stable anchor for truncated issue times. A value that also
	// appears in an action or result timestamp keeps its canonical time.
	issueKnown := canonicalTimes
	if len(coarseTimes) > 0 {
		issueKnown = make(map[int64]time.Time, len(canonicalTimes))
		for key, mapped := range canonicalTimes {
			if !coarseTimes[key] {
				issueKnown[key] = mapped
			}
		}
	}
	issueTimes := newCanonicalIssueTimes(base)
	for _, project := range sortedRecordKeys(out.Issues) {
		issues := out.Issues[project]
		for i := range issues {
			issue := &issues[i]
			issue.Title = transformString(issue.Title)
			issue.State = transformString(issue.State)
			issue.Body = transformString(issue.Body)
			issue.Type = transformString(issue.Type)
			issue.StateReason = transformString(issue.StateReason)
			issue.TransferredTo = transformString(issue.TransferredTo)
			for j := range issue.Labels {
				issue.Labels[j] = transformString(issue.Labels[j])
			}
			for j := range issue.Assignees {
				issue.Assignees[j] = transformString(issue.Assignees[j])
			}
			issue.CreatedAt = issueTimes.mapTime(issue.CreatedAt, issueKnown)
			for j := range issue.Comments {
				issue.Comments[j].Author = transformString(issue.Comments[j].Author)
				issue.Comments[j].Body = transformString(issue.Comments[j].Body)
				issue.Comments[j].CreatedAt = issueTimes.mapTime(issue.Comments[j].CreatedAt, issueKnown)
			}
			for j := range issue.ReopenedAt {
				issue.ReopenedAt[j] = issueTimes.mapTime(issue.ReopenedAt[j], issueKnown)
			}
			issue.ClosedAt = issueTimes.mapTime(issue.ClosedAt, issueKnown)
			issue.UpdatedAt = issueTimes.mapTime(issue.UpdatedAt, issueKnown)
		}
		out.Issues[project] = issues
	}
	for _, project := range sortedRecordKeys(out.Heads) {
		heads := out.Heads[project]
		for _, branch := range sortedRecordKeys(heads) {
			commit := heads[branch]
			delete(heads, branch)
			heads[canonicalString(branch)] = canonicalString(commit)
		}
		out.Heads[project] = heads
	}
	for _, project := range sortedRecordKeys(out.Local) {
		local := out.Local[project]
		for i := range local {
			local[i] = transformString(local[i])
		}
		out.Local[project] = local
	}
	files := make(map[string]string, len(out.Files))
	for _, key := range sortedRecordKeys(out.Files) {
		files[transformString(key)] = transformString(out.Files[key])
	}
	out.Files = files
	return out
}

// Issue times are truncated to seconds by the GitHub double; assigning fixed
// positions keeps repeated runs identical when truncated values collide, while
// a value that also appears in an action or result timestamp keeps that
// canonical time.
type canonicalIssueTimes struct {
	next time.Time
}

func newCanonicalIssueTimes(base time.Time) *canonicalIssueTimes {
	return &canonicalIssueTimes{next: base.Add(time.Hour)}
}

func (s *canonicalIssueTimes) mapTime(at time.Time, known map[int64]time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	out := s.next
	s.next = s.next.Add(time.Second)
	if mapped, ok := known[at.UTC().UnixNano()]; ok {
		return mapped
	}
	return out
}

type canonicalTimeInfo struct {
	at             time.Time
	resultOrder    int
	coarseFirst    int
	coarseLast     int
	toolArgActions []int
	userCoarse     bool
	nonUser        bool
	truncated      bool
	boundary       bool
}

// canonicalTimeMap maps distinct record timestamps to canonical times while
// preserving their raw order. Timestamps are never grouped by absolute
// wall-clock second. Whole-second timestamps written in user messages anchor
// tool argument timestamps from the actions between their first and last
// occurrence: the raw span from the anchor through the last related tool
// argument shares the anchor's canonical second as subsecond offsets, so
// truncation comparisons survive without reordering intermediate timestamps
// and without folding earlier unrelated actions into the text group.
//
// A truncated whole-second timestamp derived from service output can share a
// raw second with precise result timestamps; its position among them follows
// record occurrence order rather than the fractional tail, while precise
// timestamps keep their raw order. Action Start and End boundaries are exact
// instants and always keep their raw order against truncated timestamps, so
// the same raw relation normalizes identically whether the boundary shares the
// truncated second or follows it. Every whole-second non-user value outside
// action boundaries is truncated regardless of field name or container.
// Pure user-text keys are reported so truncated issue times do not anchor to
// rounded text that has no non-user appearance.
func canonicalTimeMap(rec Record, base time.Time) (map[int64]time.Time, map[int64]bool) {
	infos := map[int64]*canonicalTimeInfo{}
	nextOrder := 0
	takeOrder := func() int {
		order := nextOrder
		nextOrder++
		return order
	}
	infoFor := func(t time.Time) *canonicalTimeInfo {
		u := t.UTC()
		key := u.UnixNano()
		info, ok := infos[key]
		if !ok {
			info = &canonicalTimeInfo{at: u, resultOrder: -1, coarseFirst: -1, coarseLast: -1}
			infos[key] = info
		}
		return info
	}
	recordResultOrder := func(info *canonicalTimeInfo) {
		order := takeOrder()
		if info.resultOrder < 0 || order < info.resultOrder {
			info.resultOrder = order
		}
	}
	addBoundary := func(t time.Time) {
		if t.IsZero() {
			return
		}
		info := infoFor(t)
		info.nonUser = true
		info.boundary = true
	}
	addString := func(s string, actionIndex int, argsOfTool, userMessage bool) {
		for _, loc := range embeddedTimeRE.FindAllStringIndex(s, -1) {
			parsed, ok := parseTimeString(s[loc[0]:loc[1]])
			if !ok {
				continue
			}
			info := infoFor(parsed)
			recordResultOrder(info)
			if argsOfTool && actionIndex >= 0 {
				info.toolArgActions = append(info.toolArgActions, actionIndex)
			}
			if !userMessage {
				info.nonUser = true
				if parsed.Nanosecond() == 0 {
					info.truncated = true
				}
			} else if parsed.Nanosecond() == 0 && actionIndex >= 0 {
				info.userCoarse = true
				if info.coarseFirst < 0 || actionIndex < info.coarseFirst {
					info.coarseFirst = actionIndex
				}
				if actionIndex > info.coarseLast {
					info.coarseLast = actionIndex
				}
			}
		}
		for _, loc := range gitDateRE.FindAllStringIndex(s, -1) {
			parsed, err := time.Parse(gitDateLayout, s[loc[0]:loc[1]])
			if err != nil {
				continue
			}
			info := infoFor(parsed)
			recordResultOrder(info)
			info.nonUser = true
			if parsed.Nanosecond() == 0 {
				info.truncated = true
			}
		}
	}
	for i, a := range rec.Actions {
		addBoundary(a.Start)
		addBoundary(a.End)
		addString(a.Name, i, false, false)
		if len(a.Args) > 0 {
			addString(string(a.Args), i, a.Kind == KindTool, a.Kind == KindUser)
		}
		if len(a.Result) > 0 {
			addString(string(a.Result), i, false, false)
		}
	}
	if len(rec.Ledger) > 0 {
		addString(string(rec.Ledger), -1, false, false)
	}
	for _, project := range sortedRecordKeys(rec.Issues) {
		for _, issue := range rec.Issues[project] {
			for _, comment := range issue.Comments {
				addString(comment.Author, -1, false, false)
				addString(comment.Body, -1, false, false)
			}
			for _, s := range []string{issue.Title, issue.State, issue.Body, issue.Type, issue.StateReason, issue.TransferredTo} {
				addString(s, -1, false, false)
			}
			for _, label := range issue.Labels {
				addString(label, -1, false, false)
			}
			for _, assignee := range issue.Assignees {
				addString(assignee, -1, false, false)
			}
		}
	}
	for _, project := range sortedRecordKeys(rec.Local) {
		for _, item := range rec.Local[project] {
			addString(item, -1, false, false)
		}
	}
	for _, key := range sortedRecordKeys(rec.Files) {
		addString(key, -1, false, false)
		addString(rec.Files[key], -1, false, false)
	}

	keys := make([]int64, 0, len(infos))
	for key := range infos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	ordered := append([]int64(nil), keys...)
	for i := 0; i < len(ordered); {
		second := infos[ordered[i]].at.Truncate(time.Second)
		j := i
		for j < len(ordered) && infos[ordered[j]].at.Truncate(time.Second).Equal(second) {
			j++
		}
		if j-i > 1 {
			first := ordered[i]
			info := infos[first]
			if info.at.Equal(second) && info.truncated && !info.userCoarse && !info.boundary {
				limit := j
				for k := i + 1; k < j; k++ {
					if infos[ordered[k]].boundary {
						limit = k
						break
					}
				}
				precise := append([]int64(nil), ordered[i+1:limit]...)
				bestGap, bestViolations := 0, -1
				for gap := 0; gap <= len(precise); gap++ {
					violations := 0
					for index, key := range precise {
						if index < gap {
							if infos[key].resultOrder > info.resultOrder {
								violations++
							}
						} else if infos[key].resultOrder < info.resultOrder {
							violations++
						}
					}
					if bestViolations < 0 || violations < bestViolations {
						bestGap, bestViolations = gap, violations
					}
				}
				reordered := make([]int64, 0, limit-i)
				reordered = append(reordered, precise[:bestGap]...)
				reordered = append(reordered, first)
				reordered = append(reordered, precise[bestGap:]...)
				copy(ordered[i:limit], reordered)
			}
		}
		i = j
	}

	maxMember := map[int64]int64{}
	for _, key := range keys {
		info := infos[key]
		if info.coarseFirst < 0 || info.coarseLast < info.coarseFirst {
			continue
		}
		limit := info.at.Add(time.Second).UnixNano()
		for _, other := range keys {
			if other <= key || other >= limit {
				continue
			}
			if actionInRange(infos[other].toolArgActions, info.coarseFirst, info.coarseLast) {
				if current, ok := maxMember[key]; !ok || other > current {
					maxMember[key] = other
				}
			}
		}
	}

	assigned := map[int64]bool{}
	groups := make([][]int64, 0, len(keys))
	for _, key := range ordered {
		if assigned[key] {
			continue
		}
		group := []int64{key}
		assigned[key] = true
		if endRaw, ok := maxMember[key]; ok {
			for _, other := range ordered {
				if other == key {
					continue
				}
				if other < key || other > endRaw {
					continue
				}
				if !assigned[other] {
					assigned[other] = true
					group = append(group, other)
				}
			}
		}
		groups = append(groups, group)
	}

	mapped := make(map[int64]time.Time, len(keys))
	coarse := make(map[int64]bool, len(keys))
	for key, info := range infos {
		if info.userCoarse && !info.nonUser {
			coarse[key] = true
		}
	}
	for groupIndex, group := range groups {
		for rank, key := range group {
			mapped[key] = base.Add(time.Duration(groupIndex)*time.Second + time.Duration(rank)*time.Nanosecond)
		}
	}
	return mapped, coarse
}

func actionInRange(actions []int, first, last int) bool {
	for _, action := range actions {
		if action >= first && action <= last {
			return true
		}
	}
	return false
}

var (
	anomalyTextLineRE = regexp.MustCompile(`^(\d+)(  )(.*)$`)
	anomalyQuestionRE = regexp.MustCompile(`^(?:anomaly (\d+): |(\d+) )(.*)$`)
)

type canonicalPage struct {
	index int
	page  map[string]any
}

type canonicalNotice struct {
	old   int64
	at    string
	key   string
	obj   map[string]any
	order int64
}

func canonicalizeVolatileRecords(rec *Record) {
	var reconcilePages, notifyPages []canonicalPage
	anomalySignatures := map[int64]string{}
	anomalyMeta := map[int64]map[string]any{}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind == KindTrain && a.Name == "train.report" {
			canonicalizeTrainReportTimings(a)
			continue
		}
		if a.Kind != KindTool {
			continue
		}
		switch a.Name {
		case "reconcile.list":
			page, ok := decodeResultObject(a.Result)
			if !ok {
				continue
			}
			collectReconcileAnomalies(page, anomalySignatures, anomalyMeta)
			reconcilePages = append(reconcilePages, canonicalPage{index: i, page: page})
		case "notify.events", "notify.list":
			page, ok := decodeResultObject(a.Result)
			if !ok {
				continue
			}
			collectNotifyAnomalies(page, anomalySignatures, anomalyMeta)
			notifyPages = append(notifyPages, canonicalPage{index: i, page: page})
		}
	}
	idMap := anomalyIDMapping(anomalySignatures)
	canonicalMeta := canonicalAnomalyMeta(anomalyMeta, idMap)
	rewrittenDismiss := map[int]bool{}
	if len(idMap) > 0 {
		for _, ref := range reconcilePages {
			rewriteAnomalyIDs(ref.page, idMap)
		}
		for _, ref := range notifyPages {
			rewriteNotifyAnomalyIDs(ref.page, idMap, canonicalMeta)
		}
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind != KindTool || a.Name != "reconcile.dismiss" {
				continue
			}
			rewriteDismissArgs(a, idMap)
			if page, ok := decodeResultObject(a.Result); ok {
				rewriteAnomalyIDs(page, idMap)
				if encoded := encodeResultObject(page); encoded != nil {
					a.Result = encoded
				}
				rewrittenDismiss[i] = true
			}
		}
	}
	if len(rec.Ledger) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rec.Ledger))
		dec.UseNumber()
		var ledger any
		if dec.Decode(&ledger) == nil {
			changed := false
			if len(idMap) > 0 {
				if rewriteAnomalyIDs(ledger, idMap) {
					changed = true
				}
				if rewriteDecisionQuestionTexts(ledger, anomalySignatures, idMap) {
					changed = true
				}
			}
			if sortAnomalyArrays(ledger) {
				changed = true
			}
			if changed {
				if data, err := json.Marshal(ledger); err == nil {
					rec.Ledger = json.RawMessage(data)
				}
			}
		}
	}
	if len(idMap) > 0 {
		for i := range rec.Actions {
			a := &rec.Actions[i]
			if a.Kind == KindTool && len(a.Result) > 0 {
				rewriteActionResultDecisionQuestions(a, anomalySignatures, idMap)
			}
		}
	}
	for _, ref := range reconcilePages {
		sortReconcileAnomalies(ref.page)
		if encoded := encodeResultObject(ref.page); encoded != nil {
			rec.Actions[ref.index].Result = encoded
		}
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind == KindTool && a.Name == "reconcile.dismiss" && !rewrittenDismiss[i] {
			if page, ok := decodeResultObject(a.Result); ok {
				if encoded := encodeResultObject(page); encoded != nil {
					a.Result = encoded
				}
			}
		}
	}
	canonicalizeNotifyPages(rec, notifyPages)
}

func clampActionEventTimes(actions []Action) {
	for i := range actions {
		a := &actions[i]
		if a.Kind != KindTool || a.Start.IsZero() || a.End.IsZero() || len(a.Result) == 0 {
			continue
		}
		times := actionProducedEventTimes(*a)
		if len(times) == 0 {
			continue
		}
		earliest, latest := times[0], times[0]
		for _, at := range times[1:] {
			if at.Before(earliest) {
				earliest = at
			}
			if at.After(latest) {
				latest = at
			}
		}
		if earliest.Before(a.Start) {
			a.Start = earliest
		}
		if latest.After(a.End) {
			a.End = latest
		}
	}
}

func actionProducedEventTimes(a Action) []time.Time {
	page, ok := decodeRawResultObject(a.Result)
	if !ok {
		return nil
	}
	var out []time.Time
	switch a.Name {
	case "ledger.record":
		records, _ := page["records"].([]any)
		for _, item := range records {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if duplicate, _ := obj["duplicate"].(bool); duplicate {
				continue
			}
			if at, ok := parseTimeString(jsonStringValue(obj["at"])); ok {
				out = append(out, at)
			}
		}
	case "ledger.create":
		items, _ := page["items"].([]any)
		for _, item := range items {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if duplicate, _ := obj["duplicate"].(bool); duplicate {
				continue
			}
			if at, ok := parseTimeString(jsonStringValue(obj["status_at"])); ok {
				out = append(out, at)
			}
		}
	}
	return out
}

func canonicalAnomalyMeta(meta map[int64]map[string]any, idMap map[int64]int64) map[int64]map[string]any {
	out := map[int64]map[string]any{}
	for old, canon := range idMap {
		fields := meta[old]
		if len(fields) == 0 {
			continue
		}
		merged := out[canon]
		if merged == nil {
			merged = map[string]any{}
			out[canon] = merged
		}
		for _, key := range []string{"kind", "text", "item", "recipients"} {
			if _, exists := merged[key]; exists {
				continue
			}
			if value, ok := fields[key]; ok && value != nil {
				merged[key] = value
			}
		}
	}
	return out
}

func sortAnomalyArrays(value any) bool {
	changed := false
	switch t := value.(type) {
	case map[string]any:
		if anomalies, ok := t["anomalies"].([]any); ok && len(anomalies) > 0 {
			if _, ok := anomalies[0].(map[string]any); ok {
				sort.SliceStable(anomalies, func(i, j int) bool {
					left, leftOK := anomalyObjectID(anomalies[i])
					right, rightOK := anomalyObjectID(anomalies[j])
					if leftOK && rightOK {
						return left < right
					}
					return false
				})
				t["anomalies"] = anomalies
				changed = true
			}
		}
		for _, item := range t {
			if sortAnomalyArrays(item) {
				changed = true
			}
		}
	case []any:
		for _, item := range t {
			if sortAnomalyArrays(item) {
				changed = true
			}
		}
	}
	return changed
}

func sortReconcileAnomalies(page map[string]any) {
	anomalies, ok := page["anomalies"].([]any)
	if !ok || len(anomalies) == 0 {
		return
	}
	sort.SliceStable(anomalies, func(i, j int) bool {
		left, leftOK := anomalyObjectID(anomalies[i])
		right, rightOK := anomalyObjectID(anomalies[j])
		if leftOK && rightOK {
			return left < right
		}
		leftJSON, _ := json.Marshal(anomalies[i])
		rightJSON, _ := json.Marshal(anomalies[j])
		return string(leftJSON) < string(rightJSON)
	})
	page["anomalies"] = anomalies
}

func anomalyObjectID(value any) (int64, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return 0, false
	}
	return jsonIntValue(object["id"])
}

func decodeResultObject(raw json.RawMessage) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	object, ok := value.(map[string]any)
	return object, ok
}

func decodeRawResultObject(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	if trimmed[0] == '"' {
		return decodeResultObject(raw)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	object, ok := value.(map[string]any)
	return object, ok
}

func encodeRawResultObject(object map[string]any) json.RawMessage {
	data, err := json.Marshal(object)
	if err != nil {
		return nil
	}
	return json.RawMessage(data)
}

func encodeResultObject(object map[string]any) json.RawMessage {
	data, err := json.Marshal(object)
	if err != nil {
		return nil
	}
	outer, err := json.Marshal(string(data))
	if err != nil {
		return nil
	}
	return json.RawMessage(outer)
}

func jsonIntValue(value any) (int64, bool) {
	switch t := value.(type) {
	case json.Number:
		n, err := t.Int64()
		return n, err == nil
	case float64:
		return int64(t), true
	case int64:
		return t, true
	case int:
		return int64(t), true
	default:
		return 0, false
	}
}

func jsonStringValue(value any) string {
	s, _ := value.(string)
	return s
}

func stableRecordText(s string) string {
	s = embeddedTimeRE.ReplaceAllString(s, "<time>")
	s = gitDateRE.ReplaceAllString(s, "<time>")
	s = fullHashRE.ReplaceAllString(s, "<hash>")
	s = portRE.ReplaceAllString(s, "<host>:<port>")
	return s
}

func anomalySignature(obj map[string]any) string {
	text := jsonStringValue(obj["text"])
	if strings.TrimSpace(text) == "" {
		item, _ := json.Marshal(obj["item"])
		text = jsonStringValue(obj["kind"]) + "\x00" + string(item)
	}
	return stableRecordText(text)
}

func addAnomalySignature(signatures map[int64]string, id int64, sig string) {
	if id == 0 {
		return
	}
	if prev, ok := signatures[id]; !ok || (prev == "" && sig != "") {
		signatures[id] = sig
	}
}

func collectReconcileAnomalies(page map[string]any, signatures map[int64]string, meta map[int64]map[string]any) {
	anomalies, _ := page["anomalies"].([]any)
	for _, item := range anomalies {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, ok := jsonIntValue(obj["id"])
		if !ok {
			continue
		}
		addAnomalySignature(signatures, id, anomalySignature(obj))
		fields := meta[id]
		if fields == nil {
			fields = map[string]any{}
			meta[id] = fields
		}
		for _, key := range []string{"kind", "text", "item", "recipients"} {
			if value, ok := obj[key]; ok && value != nil {
				fields[key] = value
			}
		}
	}
}

func anomalyTextSegments(text string) map[int64]string {
	segments := map[int64]string{}
	lines := strings.Split(text, "\n")
	var current int64
	var parts []string
	flush := func() {
		if current != 0 {
			segments[current] = stableRecordText(strings.Join(parts, "\n"))
		}
	}
	for _, line := range lines {
		if match := anomalyTextLineRE.FindStringSubmatch(line); match != nil {
			if id, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				flush()
				current = id
				parts = []string{match[3]}
				continue
			}
		}
		if current != 0 {
			parts = append(parts, line)
		}
	}
	flush()
	return segments
}

func collectNotifyAnomalies(page map[string]any, signatures map[int64]string, meta map[int64]map[string]any) {
	notifications, _ := page["notifications"].([]any)
	for _, item := range notifications {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ids, _ := jsonIntList(obj["anomalies"])
		event := jsonStringValue(obj["event"])
		if event != "anomaly" && len(ids) == 0 {
			continue
		}
		text := jsonStringValue(obj["text"])
		segments := anomalyTextSegments(text)
		rawSegments := anomalyTextRawSegments(text)
		for _, id := range ids {
			sig := segments[id]
			if sig == "" {
				sig = stableRecordText(strings.TrimSpace(text))
			}
			addAnomalySignature(signatures, id, sig)
			fields := meta[id]
			if fields == nil {
				fields = map[string]any{}
				meta[id] = fields
			}
			for _, key := range []string{"text", "item", "recipients"} {
				if _, exists := fields[key]; exists {
					continue
				}
				if key == "text" {
					if seg := rawSegments[id]; seg != "" {
						fields[key] = seg
					} else if text != "" {
						fields[key] = strings.TrimSpace(text)
					}
					continue
				}
				if value, ok := obj[key]; ok && value != nil {
					fields[key] = value
				}
			}
		}
		for id, sig := range segments {
			addAnomalySignature(signatures, id, sig)
		}
	}
}

func anomalyTextRawSegments(text string) map[int64]string {
	segments := map[int64]string{}
	lines := strings.Split(text, "\n")
	var current int64
	var parts []string
	flush := func() {
		if current != 0 {
			segments[current] = strings.Join(parts, "\n")
		}
	}
	for _, line := range lines {
		if match := anomalyTextLineRE.FindStringSubmatch(line); match != nil {
			if id, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				flush()
				current = id
				parts = []string{match[3]}
				continue
			}
		}
		if current != 0 {
			parts = append(parts, line)
		}
	}
	flush()
	return segments
}

func jsonIntList(value any) ([]int64, bool) {
	array, ok := value.([]any)
	if !ok {
		return nil, false
	}
	ids := make([]int64, 0, len(array))
	for _, item := range array {
		id, ok := jsonIntValue(item)
		if !ok {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

func anomalyIDMapping(signatures map[int64]string) map[int64]int64 {
	if len(signatures) == 0 {
		return nil
	}
	type entry struct {
		sig string
		id  int64
	}
	entries := make([]entry, 0, len(signatures))
	for id, sig := range signatures {
		entries = append(entries, entry{sig: sig, id: id})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].sig != entries[j].sig {
			return entries[i].sig < entries[j].sig
		}
		return entries[i].id < entries[j].id
	})
	idMap := make(map[int64]int64, len(entries))
	for i, item := range entries {
		idMap[item.id] = int64(i + 1)
	}
	return idMap
}

func rewriteAnomalyIDList(array []any, idMap map[int64]int64) ([]any, bool) {
	ids, ok := jsonIntList(array)
	if !ok || len(ids) == 0 {
		return array, false
	}
	changed := false
	for i, id := range ids {
		if repl, found := idMap[id]; found && repl != id {
			ids[i] = repl
			changed = true
		}
	}
	if !changed {
		return array, false
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = json.Number(strconv.FormatInt(id, 10))
	}
	return out, true
}

func rewriteAnomalyIDs(value any, idMap map[int64]int64) bool {
	changed := false
	switch t := value.(type) {
	case map[string]any:
		if _, hasSince := t["since"]; hasSince {
			if _, hasKind := t["kind"]; hasKind {
				if id, ok := jsonIntValue(t["id"]); ok {
					if repl, found := idMap[id]; found && repl != id {
						t["id"] = json.Number(strconv.FormatInt(repl, 10))
						changed = true
					}
				}
			}
		}
		for _, key := range []string{"anomalies", "closed_anomalies", "dismissed", "gone"} {
			if array, ok := t[key].([]any); ok {
				if next, ch := rewriteAnomalyIDList(array, idMap); ch {
					t[key] = next
					changed = true
				}
			}
		}
		for _, item := range t {
			if rewriteAnomalyIDs(item, idMap) {
				changed = true
			}
		}
	case []any:
		for _, item := range t {
			if rewriteAnomalyIDs(item, idMap) {
				changed = true
			}
		}
	}
	return changed
}

func rewriteAnomalyTextPrefixes(text string, idMap map[int64]int64) string {
	lines := strings.Split(text, "\n")
	changed := false
	for i, line := range lines {
		match := anomalyTextLineRE.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		id, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			continue
		}
		if repl, found := idMap[id]; found && repl != id {
			lines[i] = strconv.FormatInt(repl, 10) + match[2] + match[3]
			changed = true
		}
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

func canonicalAnomalyQuestion(text string, signatures map[int64]string, idMap map[int64]int64) string {
	lines := strings.Split(text, "\n")
	changed := false
	for i, line := range lines {
		match := anomalyQuestionRE.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		prefix, suffix, idText := "", " ", match[2]
		if match[1] != "" {
			prefix, suffix, idText = "anomaly ", ": ", match[1]
		}
		raw, err := strconv.ParseInt(idText, 10, 64)
		if err != nil {
			continue
		}
		canonical, found := idMap[raw]
		if !found || signatures[raw] != stableRecordText(match[3]) || canonical == raw {
			continue
		}
		lines[i] = prefix + strconv.FormatInt(canonical, 10) + suffix + match[3]
		changed = true
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

func rewriteDecisionQuestionTexts(value any, signatures map[int64]string, idMap map[int64]int64) bool {
	changed := false
	switch t := value.(type) {
	case map[string]any:
		if question, ok := t["question"].(string); ok {
			if rewritten := canonicalAnomalyQuestion(question, signatures, idMap); rewritten != question {
				t["question"] = rewritten
				changed = true
			}
		}
		for _, item := range t {
			if rewriteDecisionQuestionTexts(item, signatures, idMap) {
				changed = true
			}
		}
	case []any:
		for _, item := range t {
			if rewriteDecisionQuestionTexts(item, signatures, idMap) {
				changed = true
			}
		}
	}
	return changed
}

func rewriteActionResultDecisionQuestions(a *Action, signatures map[int64]string, idMap map[int64]int64) {
	trimmed := bytes.TrimSpace(a.Result)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '"' {
		page, ok := decodeResultObject(a.Result)
		if !ok || !rewriteDecisionQuestionTexts(page, signatures, idMap) {
			return
		}
		if encoded := encodeResultObject(page); encoded != nil {
			a.Result = encoded
		}
		return
	}
	page, ok := decodeRawResultObject(a.Result)
	if !ok || !rewriteDecisionQuestionTexts(page, signatures, idMap) {
		return
	}
	if encoded := encodeRawResultObject(page); encoded != nil {
		a.Result = encoded
	}
}

func rewriteNotifyAnomalyIDs(page map[string]any, idMap map[int64]int64, meta map[int64]map[string]any) {
	notifications, _ := page["notifications"].([]any)
	out := make([]any, 0, len(notifications))
	for _, item := range notifications {
		obj, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		rewriteAnomalyIDs(obj, idMap)
		text := jsonStringValue(obj["text"])
		text = rewriteAnomalyTextPrefixes(text, idMap)
		obj["text"] = text
		if jsonStringValue(obj["event"]) != "anomaly" {
			out = append(out, obj)
			continue
		}
		ids, _ := jsonIntList(obj["anomalies"])
		closed, _ := jsonIntList(obj["closed_anomalies"])
		closedSet := make(map[int64]bool, len(closed))
		for _, id := range closed {
			closedSet[id] = true
		}
		segments := anomalyTextRawSegments(text)
		if len(ids) == 0 && len(segments) > 0 {
			for id := range segments {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		}
		if len(ids) == 0 {
			out = append(out, obj)
			continue
		}
		for _, id := range ids {
			notice := map[string]any{
				"at":        canonicalTime,
				"event":     "anomaly",
				"anomalies": []any{json.Number(strconv.FormatInt(id, 10))},
			}
			if closedSet[id] {
				notice["closed_anomalies"] = []any{json.Number(strconv.FormatInt(id, 10))}
			}
			if delayed, ok := obj["delayed"].(bool); ok {
				notice["delayed"] = delayed
			}
			if value, ok := obj["number"]; ok {
				notice["number"] = value
			}
			if value, ok := obj["project"]; ok {
				notice["project"] = value
			}
			fields := meta[id]
			segment := segments[id]
			if segment == "" && fields != nil {
				segment = jsonStringValue(fields["text"])
			}
			notice["text"] = strconv.FormatInt(id, 10) + "  " + segment
			if fields != nil {
				if itemValue, ok := fields["item"]; ok && itemValue != nil {
					notice["item"] = itemValue
				}
				if recipients, ok := fields["recipients"]; ok && recipients != nil {
					notice["recipients"] = recipients
				}
			}
			if _, ok := notice["item"]; !ok {
				if value, ok := obj["item"]; ok && value != nil {
					notice["item"] = value
				}
			}
			if _, ok := notice["recipients"]; !ok {
				if value, ok := obj["recipients"]; ok && value != nil {
					notice["recipients"] = value
				}
			}
			out = append(out, notice)
		}
	}
	page["notifications"] = out
}

// canonicalizeTrainReportTimings zeroes wall-clock-derived report timings so
// reports recorded at different machine speeds normalize identically.
func canonicalizeTrainReportTimings(a *Action) {
	trimmed := bytes.TrimSpace(a.Result)
	if len(trimmed) == 0 {
		return
	}
	quoted := trimmed[0] == '"'
	obj, ok := decodeRawResultObject(a.Result)
	if !ok {
		return
	}
	setZero := func(m map[string]any, keys ...string) {
		for _, key := range keys {
			if _, exists := m[key]; exists {
				m[key] = json.Number("0")
			}
		}
	}
	if checks, ok := obj["checks"].(map[string]any); ok {
		setZero(checks, "median_run_seconds")
	}
	if rates, ok := obj["rates"].(map[string]any); ok {
		setZero(rates, "median_time_to_land_seconds")
	}
	if landed, ok := obj["landed"].([]any); ok {
		for _, item := range landed {
			if segment, ok := item.(map[string]any); ok {
				setZero(segment, "duration_seconds")
			}
		}
	}
	if performance, ok := obj["performance"].(map[string]any); ok {
		if histograms, ok := performance["histograms"].([]any); ok {
			for _, item := range histograms {
				if histogram, ok := item.(map[string]any); ok {
					setZero(histogram, "sum_seconds", "p50_seconds", "p90_seconds", "p99_seconds")
					if counts, ok := histogram["counts"].([]any); ok {
						for i := range counts {
							counts[i] = json.Number("0")
						}
					}
				}
			}
		}
		if jobs, ok := performance["jobs"].([]any); ok {
			for _, item := range jobs {
				if job, ok := item.(map[string]any); ok {
					setZero(job, "median_seconds", "p90_seconds")
				}
			}
			// The service orders jobs by median seconds descending and then by
			// name ascending. Once medians are zeroed, re-sort by name so the
			// recorded order does not depend on machine speed.
			sort.SliceStable(jobs, func(i, j int) bool {
				left, _ := jobs[i].(map[string]any)
				right, _ := jobs[j].(map[string]any)
				return jsonStringValue(left["name"]) < jsonStringValue(right["name"])
			})
			performance["jobs"] = jobs
		}
	}
	var encoded json.RawMessage
	if quoted {
		encoded = encodeResultObject(obj)
	} else {
		encoded = encodeRawResultObject(obj)
	}
	if encoded != nil {
		a.Result = encoded
	}
}

func canonicalizeMetricValues(s string) string {
	return metricsArrayRE.ReplaceAllStringFunc(s, func(array string) string {
		return metricValueRE.ReplaceAllString(array, `"value":0`)
	})
}

func canonicalizeRawMetricValues(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	data, err := json.Marshal(zeroRawMetricValues(v))
	if err != nil {
		return raw
	}
	return json.RawMessage(data)
}

func zeroRawMetricValues(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, item := range t {
			if k == "metrics" {
				if metrics, ok := item.([]any); ok {
					for _, metric := range metrics {
						if object, ok := metric.(map[string]any); ok {
							if _, has := object["value"]; has {
								object["value"] = json.Number("0")
							}
						}
					}
				}
			}
			t[k] = zeroRawMetricValues(item)
		}
		return t
	case []any:
		for i := range t {
			t[i] = zeroRawMetricValues(t[i])
		}
		return t
	default:
		return v
	}
}

// walkRecordStrings visits record strings in a deterministic order.
func walkRecordStrings(rec Record, visit func(string)) {
	for _, a := range rec.Actions {
		visit(a.Name)
		if len(a.Args) > 0 {
			visit(string(a.Args))
		}
		if len(a.Result) > 0 {
			visit(string(a.Result))
		}
	}
	if len(rec.Ledger) > 0 {
		visit(string(rec.Ledger))
	}
	for _, project := range sortedRecordKeys(rec.Issues) {
		for _, issue := range rec.Issues[project] {
			visit(issue.Title)
			visit(issue.State)
			visit(issue.Body)
			visit(issue.Type)
			visit(issue.StateReason)
			visit(issue.TransferredTo)
			for _, label := range issue.Labels {
				visit(label)
			}
			for _, assignee := range issue.Assignees {
				visit(assignee)
			}
			for _, comment := range issue.Comments {
				visit(comment.Author)
				visit(comment.Body)
			}
		}
	}
	for _, project := range sortedRecordKeys(rec.Heads) {
		heads := rec.Heads[project]
		for _, branch := range sortedRecordKeys(heads) {
			visit(branch)
			visit(heads[branch])
		}
	}
	for _, project := range sortedRecordKeys(rec.Local) {
		for _, item := range rec.Local[project] {
			visit(item)
		}
	}
	for _, key := range sortedRecordKeys(rec.Files) {
		visit(key)
		visit(rec.Files[key])
	}
}

func sortedRecordKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func transformRawJSON(raw json.RawMessage, transformString func(string) string, plain func(string) string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage(plain(string(raw)))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(plain(string(raw)))
	}
	var walk func(any) any
	walk = func(value any) any {
		switch t := value.(type) {
		case string:
			return transformString(t)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
			return t
		case map[string]any:
			out := make(map[string]any, len(t))
			for _, k := range sortedRecordKeys(t) {
				out[transformString(k)] = walk(t[k])
			}
			return out
		default:
			return value
		}
	}
	v = walk(v)
	encoded, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return json.RawMessage(encoded)
}

func rewriteDismissArgs(a *Action, idMap map[int64]int64) {
	raw := bytes.TrimSpace(a.Args)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	dec := json.NewDecoder(bytes.NewReader(ToolArgs(raw)))
	dec.UseNumber()
	var merged map[string]any
	if err := dec.Decode(&merged); err != nil {
		return
	}
	ids, ok := merged["ids"].([]any)
	if !ok {
		return
	}
	next, changed := rewriteAnomalyIDList(ids, idMap)
	if !changed {
		return
	}
	nextRaw, err := json.Marshal(next)
	if err != nil {
		return
	}
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wrapper); err != nil || wrapper == nil {
		return
	}
	if _, hasTopLevel := wrapper["ids"]; hasTopLevel {
		wrapper["ids"] = nextRaw
	} else {
		bodyRaw, hasBody := wrapper[mcpBodyField]
		if !hasBody {
			return
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(bytes.TrimSpace(bodyRaw), &body); err != nil || body == nil {
			return
		}
		body["ids"] = nextRaw
		encoded, err := json.Marshal(body)
		if err != nil {
			return
		}
		wrapper[mcpBodyField] = encoded
	}
	if data, err := json.Marshal(wrapper); err == nil {
		a.Args = json.RawMessage(data)
	}
}

func noticeContentKey(obj map[string]any) string {
	parts := []string{jsonStringValue(obj["event"]), jsonStringValue(obj["project"])}
	if item, ok := obj["item"]; ok {
		data, _ := json.Marshal(item)
		parts = append(parts, stableRecordText(string(data)))
	}
	parts = append(parts, stableRecordText(jsonStringValue(obj["text"])))
	if ids, ok := jsonIntList(obj["anomalies"]); ok {
		parts = append(parts, sortedIntListKey(ids))
	}
	if train, ok := obj["train"]; ok && train != nil {
		data, _ := json.Marshal(train)
		parts = append(parts, "train:"+stableRecordText(string(data)))
	}
	if delayed, ok := obj["delayed"]; ok {
		data, _ := json.Marshal(delayed)
		parts = append(parts, "delayed:"+string(data))
	}
	if recipients, ok := obj["recipients"].([]any); ok {
		names := make([]string, 0, len(recipients))
		for _, r := range recipients {
			names = append(names, jsonStringValue(r))
		}
		sort.Strings(names)
		parts = append(parts, strings.Join(names, ","))
	}
	return strings.Join(parts, "\x00")
}

func sortedIntListKey(ids []int64) string {
	sorted := append([]int64(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	formatted := make([]string, len(sorted))
	for i, id := range sorted {
		formatted[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(formatted, ",")
}

func canonicalNoticeTime(s string) string {
	if parsed, ok := parseTimeString(s); ok {
		return parsed.UTC().Format(time.RFC3339Nano)
	}
	return s
}

func newCanonicalNotice(obj map[string]any) canonicalNotice {
	old, _ := jsonIntValue(obj["number"])
	return canonicalNotice{
		old: old,
		at:  canonicalNoticeTime(jsonStringValue(obj["at"])),
		key: noticeContentKey(obj),
		obj: obj,
	}
}

// identity separates notifications with the same content issued at different
// numbers or times. closed_anomalies is deliberately not part of the content
// key so a later read that projects it onto the same notification keeps the
// same identity.
func (n canonicalNotice) identity() string {
	return strconv.FormatInt(n.old, 10) + "\x00" + n.at + "\x00" + n.key
}

func compareNoticeTimes(left, right string) int {
	leftTime, leftOK := parseTimeString(left)
	rightTime, rightOK := parseTimeString(right)
	if leftOK && rightOK {
		if leftTime.Before(rightTime) {
			return -1
		}
		if leftTime.After(rightTime) {
			return 1
		}
		return 0
	}
	return strings.Compare(left, right)
}

// canonicalizeNotifyPages assigns dense canonical notification numbers in
// original number order across every observed page. Numbers stay monotonic and
// unique, each page is sorted by canonical number, page last matches its
// highest number, and after cursors map to the canonical boundary without
// skipping notifications.
func canonicalizeNotifyPages(rec *Record, pages []canonicalPage) {
	byIdentity := map[string]canonicalNotice{}
	pageOldNumbers := map[int][]int64{}
	for _, ref := range pages {
		notifications, _ := ref.page["notifications"].([]any)
		for _, item := range notifications {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			notice := newCanonicalNotice(obj)
			pageOldNumbers[ref.index] = append(pageOldNumbers[ref.index], notice.old)
			byIdentity[notice.identity()] = notice
		}
	}
	identities := make([]canonicalNotice, 0, len(byIdentity))
	for _, notice := range byIdentity {
		identities = append(identities, notice)
	}
	sort.Slice(identities, func(i, j int) bool {
		if identities[i].old != identities[j].old {
			return identities[i].old < identities[j].old
		}
		if cmp := compareNoticeTimes(identities[i].at, identities[j].at); cmp != 0 {
			return cmp < 0
		}
		return identities[i].key < identities[j].key
	})
	numberByIdentity := make(map[string]int64, len(identities))
	oldMaxCanonical := make(map[int64]int64, len(identities))
	for i, notice := range identities {
		number := int64(i + 1)
		numberByIdentity[notice.identity()] = number
		oldMaxCanonical[notice.old] = number
	}
	oldNumbers := make([]int64, 0, len(oldMaxCanonical))
	for old := range oldMaxCanonical {
		oldNumbers = append(oldNumbers, old)
	}
	sort.Slice(oldNumbers, func(i, j int) bool { return oldNumbers[i] < oldNumbers[j] })
	maxNumber := int64(len(identities))

	for _, ref := range pages {
		page := ref.page
		notifications, _ := page["notifications"].([]any)
		list := make([]canonicalNotice, 0, len(notifications))
		for _, item := range notifications {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			notice := newCanonicalNotice(obj)
			number := numberByIdentity[notice.identity()]
			notice.order = number
			obj["number"] = json.Number(strconv.FormatInt(number, 10))
			list = append(list, notice)
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].order != list[j].order {
				return list[i].order < list[j].order
			}
			return list[i].identity() < list[j].identity()
		})
		ordered := make([]any, len(list))
		for i := range list {
			ordered[i] = list[i].obj
		}
		page["notifications"] = ordered
		if len(ordered) > 0 {
			page["last"] = json.Number(strconv.FormatInt(list[len(list)-1].order, 10))
		} else {
			delete(page, "last")
		}
		if encoded := encodeResultObject(page); encoded != nil {
			rec.Actions[ref.index].Result = encoded
		}
	}
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != KindTool || (a.Name != "notify.events" && a.Name != "notify.list") || len(a.Args) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(a.Args))
		dec.UseNumber()
		var object map[string]any
		if err := dec.Decode(&object); err != nil {
			continue
		}
		after, ok := jsonIntValue(object["after"])
		if !ok || after <= 0 {
			continue
		}
		resetAll := false
		for _, old := range pageOldNumbers[i] {
			if old < after {
				resetAll = true
				break
			}
		}
		var replacement int64
		if resetAll {
			replacement = maxNumber + 1
		} else {
			for _, old := range oldNumbers {
				if old > after {
					break
				}
				if canonical := oldMaxCanonical[old]; canonical > replacement {
					replacement = canonical
				}
			}
		}
		if replacement == after {
			continue
		}
		object["after"] = json.Number(strconv.FormatInt(replacement, 10))
		if data, err := json.Marshal(object); err == nil {
			a.Args = json.RawMessage(data)
		}
	}
}

// CLIOptions are the parsed options of evals run.
type CLIOptions struct {
	// Runs is the number of runs per scenario requested by -n.
	Runs int
	// Jobs is the maximum number of concurrent runs requested by -j.
	Jobs int
	// OutDir is the result directory; empty selects a new temporary directory.
	OutDir string
	// Model is the model for tested sessions; empty selects the default.
	Model string
	// Real reports whether real Claude Code sessions are requested.
	Real bool
	// Budget is the per-session budget in US dollars.
	Budget float64
	// DevelopConventionDir is the develop-convention skill directory.
	DevelopConventionDir string
	// Isolated reports whether container or dedicated-user isolation is confirmed.
	Isolated bool
	// Wrap is the command prefix for each run.
	Wrap string
	// Scenarios are the scenario names to run; empty selects all registered scenarios.
	Scenarios []string
}

type cliRunSpecEnv struct {
	Scenario             string  `json:"scenario"`
	RunDir               string  `json:"run_dir"`
	Model                string  `json:"model"`
	Real                 bool    `json:"real"`
	Budget               float64 `json:"budget"`
	DevelopConventionDir string  `json:"develop_convention_dir"`
	SkillDir             string  `json:"skill_dir"`
	SkillCommit          string  `json:"skill_commit"`
	ClaudeVersion        string  `json:"claude_version"`
	Suffix               string  `json:"suffix"`
	QuietMS              int     `json:"quiet_ms"`
	Planned              int     `json:"planned"`
}

// EnvRunSpecName is the environment variable carrying the run specification
// into a scenario test process.
const EnvRunSpecName = "EVALS_RUN_SPEC"

// DecodeRunSpec reads the run specification from the environment.
func DecodeRunSpec() (name string, cfg RunConfig, ok bool) {
	raw := os.Getenv(EnvRunSpecName)
	if raw == "" {
		return "", RunConfig{}, false
	}
	var spec cliRunSpecEnv
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		panic(fmt.Sprintf("evals: invalid %s: %v", EnvRunSpecName, err))
	}
	cfg = RunConfig{
		RunDir:               spec.RunDir,
		Model:                spec.Model,
		Real:                 spec.Real,
		Budget:               spec.Budget,
		DevelopConventionDir: spec.DevelopConventionDir,
		SkillDir:             spec.SkillDir,
		SkillCommit:          spec.SkillCommit,
		ClaudeVersion:        spec.ClaudeVersion,
		Suffix:               spec.Suffix,
		QuietMS:              spec.QuietMS,
		Planned:              spec.Planned,
	}
	return spec.Scenario, cfg, true
}

// RunCLI executes the evals command line and returns the process exit code.
func RunCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: evals <list|run|report> [options]")
		return exitUsage
	}
	switch args[0] {
	case "list":
		return runList(args[1:], stdout, stderr)
	case "run":
		return runCommand(args[1:], stdout, stderr)
	case "report":
		return reportCommand(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "evals: unknown command %q\n", args[0])
		return exitUsage
	}
}

func runList(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: evals list")
		return exitUsage
	}
	_, _ = fmt.Fprintln(stdout, "NAME\tROLE\tREQUIREMENTS")
	for _, sc := range Scenarios() {
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\n", sc.Name, sc.Role, strings.Join(sc.Reqs, ","))
	}
	return exitPass
}

func parseRunOptions(args []string, stderr io.Writer) (CLIOptions, bool) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	n := fs.Int("n", DefaultRuns, "runs per scenario with -real")
	j := fs.Int("j", 1, "concurrent runs")
	outDir := fs.String("out", "", "result directory (default a new directory under os.TempDir())")
	model := fs.String("model", "", "model for the tested session")
	real := fs.Bool("real", false, "run real Claude Code sessions")
	budget := fs.Float64("budget", 0, "per-session budget in USD")
	developConvention := fs.String("develop-convention", "", "path to the develop-convention skill directory")
	isolated := fs.Bool("isolated", false, "confirm this runs in a container or a dedicated OS user")
	wrap := fs.String("wrap", "", "command prefix for each run, such as docker run")
	flagArgs, scenarioArgs := splitRunArgs(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		return CLIOptions{}, false
	}
	if fs.NArg() != 0 {
		scenarioArgs = append(scenarioArgs, fs.Args()...)
	}
	return CLIOptions{
		Runs:                 *n,
		Jobs:                 *j,
		OutDir:               *outDir,
		Model:                *model,
		Real:                 *real,
		Budget:               *budget,
		DevelopConventionDir: *developConvention,
		Isolated:             *isolated,
		Wrap:                 *wrap,
		Scenarios:            scenarioArgs,
	}, true
}

// splitRunArgs separates options from scenario names so options may appear
// before, between or after scenario names. It stops option parsing at "--".
func splitRunArgs(fs *flag.FlagSet, args []string) (flagArgs, scenarioArgs []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			scenarioArgs = append(scenarioArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			scenarioArgs = append(scenarioArgs, arg)
			continue
		}
		trimmed := strings.TrimPrefix(arg, "-")
		trimmed = strings.TrimPrefix(trimmed, "-")
		name, _, hasValue := strings.Cut(trimmed, "=")
		def := fs.Lookup(name)
		if def == nil {
			flagArgs = append(flagArgs, arg)
			continue
		}
		flagArgs = append(flagArgs, arg)
		if boolFlag, ok := def.Value.(interface{ IsBoolFlag() bool }); ok && boolFlag.IsBoolFlag() {
			continue
		}
		if hasValue {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, scenarioArgs
}

type scenarioState struct {
	sc        Scenario
	planned   int
	scheduled int
	inFlight  int
	valid     []Record
	metas     []RunMeta
	outcome   string
	verdict   Verdict
	nextDir   int
}

type attemptFunc func(st *scenarioState, dirIndex int) attemptOutcome

func executeScenarioRuns(states []*scenarioState, jobs, maxRetries int, runOne attemptFunc) Summary {
	if jobs < 1 {
		jobs = 1
	}
	type task struct {
		st *scenarioState
	}
	type delivered struct {
		st  *scenarioState
		out attemptOutcome
	}
	queue := make([]task, 0)
	queued := make(map[*scenarioState]int, len(states))
	for _, st := range states {
		for i := 0; i < st.planned; i++ {
			queue = append(queue, task{st: st})
		}
		queued[st] += st.planned
	}
	results := make(chan delivered, jobs)
	active := 0
	for len(queue) > 0 || active > 0 {
		for active < jobs && len(queue) > 0 {
			t := queue[0]
			queue = queue[1:]
			queued[t.st]--
			dirIndex := t.st.nextDir
			t.st.nextDir++
			active++
			t.st.inFlight++
			go func(st *scenarioState, idx int) {
				results <- delivered{st: st, out: runOne(st, idx)}
			}(t.st, dirIndex)
		}
		if active == 0 {
			continue
		}
		res := <-results
		active--
		st := res.st
		st.inFlight--
		st.metas = append(st.metas, res.out.meta)
		if res.out.valid {
			st.valid = append(st.valid, res.out.record)
		}
		if len(st.valid) < st.planned && len(st.valid)+st.inFlight+queued[st] < st.planned && st.scheduled < st.planned+maxRetries {
			st.scheduled++
			queued[st]++
			queue = append(queue, task{st: st})
		}
	}
	summary := Summary{}
	for _, st := range states {
		st.verdict = Judge(st.sc, st.valid, st.planned)
		ss := summarizeScenario(st.sc, st.planned, len(st.valid), len(st.metas)-len(st.valid), st.metas, st.verdict)
		st.outcome = string(ss.Outcome)
		summary.Scenarios = append(summary.Scenarios, ss)
	}
	summary.Outcome = overallOutcome(summary.Scenarios)
	return summary
}

func writeUpdatedRecords(root string, update, real bool, states []*scenarioState) error {
	if !update || real {
		return nil
	}
	for _, st := range states {
		if len(st.valid) == 0 {
			continue
		}
		if err := writeGoldenRecord(root, st.sc.Name, st.valid[0]); err != nil {
			return fmt.Errorf("writing update record for %s: %w", st.sc.Name, err)
		}
	}
	return nil
}

func compileScenarioBinary(root string) (string, error) {
	binDir, err := os.MkdirTemp("", "devflow-evals-bin-*")
	if err != nil {
		return "", fmt.Errorf("creating build directory: %w", err)
	}
	bin := filepath.Join(binDir, "scenarios.test")
	build := exec.Command("go", "test", "-c", "-o", bin, "./internal/testkit/evals/scenarios") //nolint:gosec // Runs go with fixed arguments in the repository root.
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		_ = os.RemoveAll(binDir)
		return "", fmt.Errorf("compiling scenario test program: %w\n%s", err, output)
	}
	return bin, nil
}

func runCommand(args []string, stdout, stderr io.Writer) int {
	opts, ok := parseRunOptions(args, stderr)
	if !ok {
		return exitUsage
	}
	if opts.Runs < 1 {
		_, _ = fmt.Fprintln(stderr, "evals run: -n must be at least 1")
		return exitUsage
	}
	if opts.Jobs < 1 {
		_, _ = fmt.Fprintln(stderr, "evals run: -j must be at least 1")
		return exitUsage
	}
	selected, ok := selectScenarios(opts.Scenarios)
	if !ok {
		_, _ = fmt.Fprintf(stderr, "evals run: unknown scenario %q\n", firstUnknown(opts.Scenarios))
		return exitUsage
	}
	runs := opts.Runs
	if !opts.Real {
		runs = 1
	}
	versionText := "fake"
	if opts.Real {
		missing, claudeVersion := checkRealConditions(opts.Budget, opts.DevelopConventionDir, opts.Isolated, opts.Wrap, opts.Jobs)
		if len(missing) > 0 {
			_, _ = fmt.Fprintln(stderr, "evals run -real is missing required conditions:")
			for _, item := range missing {
				_, _ = fmt.Fprintf(stderr, "  - %s\n", item)
			}
			return exitUsage
		}
		versionText = claudeVersion
	}
	var devDir string
	if opts.DevelopConventionDir != "" {
		if abs, err := filepath.Abs(opts.DevelopConventionDir); err == nil {
			devDir = abs
		}
	}
	var wrapArgs []string
	if opts.Wrap != "" {
		tokens, err := splitCommand(opts.Wrap)
		if err == nil {
			for _, token := range tokens {
				if !token.separator {
					wrapArgs = append(wrapArgs, token.text)
				}
			}
		}
		if err != nil || len(wrapArgs) == 0 {
			_, _ = fmt.Fprintf(stderr, "evals run: invalid -wrap command %q\n", opts.Wrap)
			return exitUsage
		}
	}
	root, ok := evalModuleRoot()
	if !ok {
		_, _ = fmt.Fprintln(stderr, "evals run: could not locate the repository root")
		return exitUsage
	}
	skillDir := filepath.Join(root, "skills", "devflow-workflow")
	skillCommit := "unknown"
	if out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output(); err == nil { //nolint:gosec // Runs git in the repository root with fixed arguments.
		if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
			skillCommit = trimmed
		}
	}
	bin, err := compileScenarioBinaryFn(root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "evals run: %v\n", err)
		return exitUsage
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(bin)) }()
	outDir := opts.OutDir
	if outDir == "" {
		dir, tempErr := os.MkdirTemp("", "devflow-evals-*")
		if tempErr != nil {
			_, _ = fmt.Fprintf(stderr, "evals run: creating result directory: %v\n", tempErr)
			return exitUsage
		}
		outDir = dir
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "evals run: resolving result directory: %v\n", err)
		return exitUsage
	}
	outDir = absOut
	if mkdirErr := os.MkdirAll(outDir, 0o750); mkdirErr != nil {
		_, _ = fmt.Fprintf(stderr, "evals run: creating result directory %s: %v\n", outDir, mkdirErr)
		return exitUsage
	}
	quietMS := int(FakeQuiet / time.Millisecond)
	if opts.Real {
		quietMS = int(RealQuiet / time.Millisecond)
	}
	modelName := opts.Model
	if modelName == "" {
		modelName = sessionDefaultModel
	}

	states := make([]*scenarioState, 0, len(selected))
	for _, sc := range selected {
		states = append(states, &scenarioState{sc: sc, planned: runs, scheduled: runs, nextDir: nextRunIndex(outDir, sc.Name)})
	}
	summary := executeScenarioRuns(states, opts.Jobs, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
		dir := filepath.Join(outDir, fmt.Sprintf("%s-%04d", st.sc.Name, dirIndex))
		cfg := RunConfig{
			RunDir:               dir,
			Model:                modelName,
			Real:                 opts.Real,
			Budget:               opts.Budget,
			DevelopConventionDir: devDir,
			SkillDir:             skillDir,
			SkillCommit:          skillCommit,
			ClaudeVersion:        versionText,
			Suffix:               randomSuffix(),
			QuietMS:              quietMS,
			Planned:              runs,
		}
		_ = os.MkdirAll(dir, 0o750)
		spec := cliRunSpecEnv{
			Scenario:             st.sc.Name,
			RunDir:               dir,
			Model:                cfg.Model,
			Real:                 cfg.Real,
			Budget:               cfg.Budget,
			DevelopConventionDir: cfg.DevelopConventionDir,
			SkillDir:             cfg.SkillDir,
			SkillCommit:          cfg.SkillCommit,
			ClaudeVersion:        cfg.ClaudeVersion,
			Suffix:               cfg.Suffix,
			QuietMS:              cfg.QuietMS,
			Planned:              cfg.Planned,
		}
		return executeRunAttemptFn(st.sc, dir, spec, bin, wrapArgs, root)
	})
	if err := writeUpdatedRecords(root, os.Getenv("UPDATE") == "1", opts.Real, states); err != nil {
		_, _ = fmt.Fprintf(stderr, "evals run: %v\n", err)
		return exitUsage
	}
	writeSummaryFiles(outDir, summary)
	_, _ = fmt.Fprintf(stdout, "results: %s\n", outDir)
	printSummary(stdout, summary)
	return summaryExit(summary)
}

func firstUnknown(args []string) string {
	for _, arg := range args {
		if _, ok := LookupScenario(arg); !ok {
			return arg
		}
	}
	return ""
}

func selectScenarios(args []string) ([]Scenario, bool) {
	if len(args) == 0 {
		return Scenarios(), true
	}
	out := make([]Scenario, 0, len(args))
	seen := map[string]bool{}
	for _, name := range args {
		sc, ok := LookupScenario(name)
		if !ok {
			return nil, false
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, sc)
	}
	return out, true
}

func checkRealConditions(budget float64, developConvention string, isolated bool, wrap string, jobs int) ([]string, string) {
	var missing []string
	if budget <= 0 {
		missing = append(missing, "budget (-budget)")
	}
	if os.Getenv("ANTHROPIC_API_KEY") == "" && os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") == "" {
		missing = append(missing, "one authentication variable (ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN)")
	}
	if developConvention == "" {
		missing = append(missing, "develop-convention (-develop-convention)")
	} else if info, err := os.Stat(developConvention); err != nil || !info.IsDir() {
		missing = append(missing, fmt.Sprintf("develop-convention directory %q is missing or not a directory", developConvention))
	}
	if !isolated {
		missing = append(missing, "isolation (-isolated)")
	}
	if wrap == "" && jobs != 1 {
		missing = append(missing, "wrap (-wrap is required when -j > 1 with -real)")
	}
	version, err := claudeVersion()
	if err != nil {
		missing = append(missing, "claude --version >= 2.1.330 ("+err.Error()+")")
	} else if version == "" {
		missing = append(missing, "claude --version >= 2.1.330 (could not parse version)")
	}
	return missing, version
}

func claudeVersion() (string, error) {
	cmd := exec.Command("claude", "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("claude --version failed: %w", err)
	}
	text := strings.TrimSpace(string(out))
	m := versionRE.FindStringSubmatch(text)
	if m == nil {
		return "", fmt.Errorf("unexpected version output %q", text)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	if major < 2 || (major == 2 && minor < 1) || (major == 2 && minor == 1 && patch < 330) {
		return "", fmt.Errorf("version %d.%d.%d is older than 2.1.330", major, minor, patch)
	}
	return fmt.Sprintf("%d.%d.%d", major, minor, patch), nil
}

func nextRunIndex(outDir, scenario string) int {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return 1
	}
	prefix := scenario + "-"
	max := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		suffix := strings.TrimPrefix(entry.Name(), prefix)
		n, err := strconv.Atoi(suffix)
		if err == nil && n > max {
			max = n
		}
	}
	return max + 1
}

type attemptOutcome struct {
	meta   RunMeta
	record Record
	valid  bool
	reason []string
}

func runAttempt(sc Scenario, dir string, spec cliRunSpecEnv, bin string, wrapArgs []string, root string) attemptOutcome {
	failure := func(meta RunMeta) attemptOutcome {
		writeRunMetaFile(dir, meta)
		return attemptOutcome{meta: meta, reason: append([]string(nil), meta.InvalidReasons...)}
	}
	data, err := json.Marshal(spec)
	if err != nil {
		reason := fmt.Sprintf("harness failure: encoding run spec: %v", err)
		return failure(RunMeta{
			Scenario: sc.Name, Role: sc.Role, Model: spec.Model, ClaudeVersion: spec.ClaudeVersion,
			SkillCommit: spec.SkillCommit, Valid: false, InvalidReasons: []string{reason}, Planned: spec.Planned,
		})
	}
	args := append([]string(nil), wrapArgs...)
	args = append(args, bin, "-test.run", "^TestEndToEnd$")
	ctx, cancel := context.WithTimeout(context.Background(), sc.TimeLimit()+attemptTimeoutExtra)
	defer cancel()
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // Runs the compiled scenario binary or the configured wrap prefix.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = root
	cmd.Env = withoutEnv(os.Environ(), EnvRunSpecName)
	cmd.Env = append(cmd.Env, EnvRunSpecName+"="+string(data))
	var output bytes.Buffer
	cmdErr := runAttemptCommand(ctx, cmd, &output)
	logPath := filepath.Join(dir, "runner.log")
	_ = os.WriteFile(logPath, output.Bytes(), 0o600)
	metaRaw, metaErr := os.ReadFile(filepath.Join(dir, "meta.json")) //nolint:gosec // Reads a file inside the run result directory.
	if metaErr != nil {
		reason := fmt.Sprintf("harness failure: run process failed: %v", cmdErr)
		if ctx.Err() == context.DeadlineExceeded {
			reason = "harness failure: run process timed out"
		}
		if tail := tailString(output.String(), 4000); tail != "" {
			reason += "\n" + tail
		}
		return failure(RunMeta{
			Scenario:       sc.Name,
			Role:           sc.Role,
			Model:          spec.Model,
			ClaudeVersion:  spec.ClaudeVersion,
			SkillCommit:    spec.SkillCommit,
			Valid:          false,
			InvalidReasons: []string{reason},
			Planned:        spec.Planned,
		})
	}
	var meta RunMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		reason := fmt.Sprintf("harness failure: decoding run metadata: %v", err)
		return failure(RunMeta{
			Scenario: sc.Name, Role: sc.Role, Model: spec.Model, ClaudeVersion: spec.ClaudeVersion,
			SkillCommit: spec.SkillCommit, Valid: false, InvalidReasons: []string{reason}, Planned: spec.Planned,
		})
	}
	out := attemptOutcome{meta: meta, valid: meta.Valid, reason: append([]string(nil), meta.InvalidReasons...)}
	if cmdErr != nil {
		reason := fmt.Sprintf("harness failure: run process failed: %v", cmdErr)
		if tail := tailString(output.String(), 4000); tail != "" {
			reason += "\n" + tail
		}
		out.meta.Valid = false
		out.meta.InvalidReasons = append(out.meta.InvalidReasons, reason)
		out.valid = false
		out.reason = out.meta.InvalidReasons
		writeRunMetaFile(dir, out.meta)
		return out
	}
	if meta.Valid {
		recordRaw, readErr := os.ReadFile(filepath.Join(dir, "record.json")) //nolint:gosec // Reads a file inside the run result directory.
		if readErr != nil {
			reason := fmt.Sprintf("harness failure: reading record: %v", readErr)
			out.meta.Valid = false
			out.meta.InvalidReasons = append(out.meta.InvalidReasons, reason)
			out.valid = false
			out.reason = out.meta.InvalidReasons
			writeRunMetaFile(dir, out.meta)
			return out
		}
		var rec Record
		if unmarshalErr := json.Unmarshal(recordRaw, &rec); unmarshalErr != nil {
			reason := fmt.Sprintf("harness failure: decoding record: %v", unmarshalErr)
			out.meta.Valid = false
			out.meta.InvalidReasons = append(out.meta.InvalidReasons, reason)
			out.valid = false
			out.reason = out.meta.InvalidReasons
			writeRunMetaFile(dir, out.meta)
			return out
		}
		out.record = rec
	}
	return out
}

const (
	attemptKillGrace = 300 * time.Millisecond
	attemptGroupWait = time.Second
	attemptPollStep  = 5 * time.Millisecond
)

func runAttemptCommand(ctx context.Context, cmd *exec.Cmd, output io.Writer) error {
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = stdout.Close() }()
	// The child writes through an *os.File so cmd.Wait returns at main process
	// exit instead of waiting for descendants that still hold stdout or stderr.
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stdoutWriter
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(output, stdout)
	}()
	startErr := cmd.Start()
	_ = stdoutWriter.Close()
	if startErr != nil {
		<-copied
		return startErr
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitCh:
		stopAttemptProcessGroup(cmd.Process.Pid)
	case <-ctx.Done():
		waitErr = terminateAttemptProcessGroup(cmd.Process.Pid, waitCh)
	}
	<-copied
	return waitErr
}

func terminateAttemptProcessGroup(pgid int, waitCh <-chan error) error {
	signalAttemptProcessGroup(pgid, syscall.SIGTERM)
	timer := time.NewTimer(attemptKillGrace)
	defer timer.Stop()
	var waitErr error
	waited := false
	for {
		if waited && attemptProcessGroupGone(pgid) {
			return waitErr
		}
		select {
		case err := <-waitCh:
			waitErr = err
			waited = true
			waitCh = nil
			if attemptProcessGroupGone(pgid) {
				return waitErr
			}
		case <-timer.C:
			signalAttemptProcessGroup(pgid, syscall.SIGKILL)
			if !waited {
				waitErr = <-waitCh
			}
			attemptWaitProcessGroupGone(pgid, attemptGroupWait)
			return waitErr
		case <-time.After(attemptPollStep):
		}
	}
}

func stopAttemptProcessGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	signalAttemptProcessGroup(pgid, syscall.SIGTERM)
	if attemptWaitProcessGroupGone(pgid, attemptKillGrace) {
		return
	}
	signalAttemptProcessGroup(pgid, syscall.SIGKILL)
	attemptWaitProcessGroupGone(pgid, attemptGroupWait)
}

func signalAttemptProcessGroup(pgid int, sig syscall.Signal) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, sig)
}

func attemptProcessGroupGone(pgid int) bool {
	if pgid <= 0 {
		return true
	}
	return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

func attemptWaitProcessGroupGone(pgid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for !attemptProcessGroupGone(pgid) {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(attemptPollStep)
	}
	return true
}

func writeRunMetaFile(dir string, meta RunMeta) {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), data, 0o600)
}

func withoutEnv(env []string, name string) []string {
	out := make([]string, 0, len(env))
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func tailString(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[len(s)-limit:]
}

// ScenarioSummary is the aggregate result of one scenario.
type ScenarioSummary struct {
	// Name is the registered scenario name.
	Name string `json:"name"`
	// Role is the session role of the scenario.
	Role string `json:"role"`
	// Planned is the number of runs requested for the scenario.
	Planned int `json:"planned"`
	// Attempts is the number of run attempts recorded.
	Attempts int `json:"attempts"`
	// Valid is the number of valid runs recorded.
	Valid int `json:"valid"`
	// Invalid is the number of invalid runs recorded.
	Invalid int `json:"invalid"`
	// Outcome is the scenario's verdict.
	Outcome Outcome `json:"outcome"`
	// Model is the model recorded from the runs.
	Model string `json:"model"`
	// ClaudeVersion is the Claude Code version recorded from the runs.
	ClaudeVersion string `json:"claude_version"`
	// SkillCommit is the skill commit recorded from the runs.
	SkillCommit string `json:"skill_commit"`
	// DurationMS is the sum of recorded run durations in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// CostUSD is the sum of recorded session costs in US dollars.
	CostUSD float64 `json:"cost_usd"`
	// Checks holds the aggregate result of each scenario check, in check order.
	Checks []SummaryCheck `json:"checks"`
	// InvalidReasons collects the reasons from invalid runs.
	InvalidReasons []string `json:"invalid_reasons,omitempty"`
}

// SummaryCheck is the aggregate result of one check.
type SummaryCheck struct {
	// Req is the requirement ID copied from the check.
	Req string `json:"req"`
	// Text is the failure message copied from the check.
	Text string `json:"text"`
	// Always reports whether the check must pass on every valid run.
	Always bool `json:"always"`
	// AtLeast is the minimum fraction of valid runs that must pass.
	AtLeast float64 `json:"at_least"`
	// Satisfied is the number of valid runs that passed the check.
	Satisfied int `json:"satisfied"`
	// Valid is the number of valid runs judged.
	Valid int `json:"valid"`
	// Needed is the number of valid runs that must pass the check.
	Needed int `json:"needed"`
	// Outcome is the check's aggregate verdict.
	Outcome Outcome `json:"outcome"`
	// Failures holds the error text of each failed run.
	Failures []string `json:"failures,omitempty"`
}

// Summary is the aggregate result of a result directory or run command.
type Summary struct {
	// Outcome is the overall outcome across scenarios.
	Outcome Outcome `json:"outcome"`
	// Scenarios holds the aggregate result of each scenario.
	Scenarios []ScenarioSummary `json:"scenarios"`
}

func summarizeScenario(sc Scenario, planned, valid, invalid int, metas []RunMeta, verdict Verdict) ScenarioSummary {
	ss := ScenarioSummary{
		Name:     sc.Name,
		Role:     sc.Role,
		Planned:  planned,
		Attempts: len(metas),
		Valid:    valid,
		Invalid:  invalid,
		Outcome:  verdict.Outcome,
	}
	for _, meta := range metas {
		if ss.Model == "" {
			ss.Model = meta.Model
		}
		if ss.ClaudeVersion == "" {
			ss.ClaudeVersion = meta.ClaudeVersion
		}
		if ss.SkillCommit == "" || ss.SkillCommit == "unknown" {
			if meta.SkillCommit != "" {
				ss.SkillCommit = meta.SkillCommit
			}
		}
		ss.DurationMS += meta.DurationMS
		ss.CostUSD += meta.CostUSD
		if !meta.Valid {
			for _, reason := range meta.InvalidReasons {
				if reason != "" {
					ss.InvalidReasons = append(ss.InvalidReasons, reason)
				}
			}
		}
	}
	for _, result := range verdict.Results {
		c := SummaryCheck{
			Req:       result.Check.Req,
			Text:      result.Check.Text,
			Always:    result.Check.Always,
			AtLeast:   result.Check.AtLeast,
			Satisfied: result.Satisfied,
			Valid:     result.Valid,
			Needed:    result.Needed,
			Outcome:   result.Outcome,
		}
		for _, failure := range result.Failures {
			if failure != nil {
				c.Failures = append(c.Failures, failure.Error())
			}
		}
		ss.Checks = append(ss.Checks, c)
	}
	return ss
}

func overallOutcome(scenarios []ScenarioSummary) Outcome {
	outcome := Pass
	for _, sc := range scenarios {
		switch sc.Outcome {
		case Fail:
			return Fail
		case Inconclusive:
			outcome = Inconclusive
		}
	}
	return outcome
}

func summaryExit(summary Summary) int {
	switch summary.Outcome {
	case Fail:
		return exitFail
	case Inconclusive:
		return exitInconclusive
	default:
		return exitPass
	}
}

func writeSummaryFiles(dir string, summary Summary) {
	data, err := json.MarshalIndent(summary, "", "  ")
	if err == nil {
		data = append(data, '\n')
		_ = os.WriteFile(filepath.Join(dir, "summary.json"), data, 0o600)
	}
	var buf bytes.Buffer
	printSummary(&buf, summary)
	_ = os.WriteFile(filepath.Join(dir, "summary.txt"), buf.Bytes(), 0o600)
}

func printSummary(w io.Writer, summary Summary) {
	for _, sc := range summary.Scenarios {
		_, _ = fmt.Fprintf(w, "%s role=%s outcome=%s planned=%d attempts=%d valid=%d invalid=%d model=%s claude=%s skill=%s duration_ms=%d cost_usd=%.4f\n",
			sc.Name, sc.Role, sc.Outcome, sc.Planned, sc.Attempts, sc.Valid, sc.Invalid,
			sc.Model, sc.ClaudeVersion, sc.SkillCommit, sc.DurationMS, sc.CostUSD)
		for _, c := range sc.Checks {
			req := c.Req
			if req == "" {
				req = "-"
			}
			_, _ = fmt.Fprintf(w, "  %s %s %d/%d (needed %d) %s\n", req, c.Outcome, c.Satisfied, c.Valid, c.Needed, c.Text)
			for _, failure := range c.Failures {
				_, _ = fmt.Fprintf(w, "    - %s\n", failure)
			}
		}
		for _, reason := range sc.InvalidReasons {
			_, _ = fmt.Fprintf(w, "  invalid: %s\n", strings.ReplaceAll(reason, "\n", "\n    "))
		}
	}
}

func writeGoldenRecord(root, name string, rec Record) error {
	dir := filepath.Join(root, filepath.FromSlash(updateRecordsAt))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(filepath.Join(dir, name+".json"), data, 0o600)
}

func reportRunMeta(runDir, name string) (RunMeta, bool, error) {
	metaRaw, err := os.ReadFile(filepath.Join(runDir, "meta.json")) //nolint:gosec // Reads a file inside the run result directory.
	if err == nil {
		var meta RunMeta
		if unmarshalErr := json.Unmarshal(metaRaw, &meta); unmarshalErr != nil {
			sc, ok := scenarioFromRunDir(name)
			if !ok {
				return RunMeta{}, false, fmt.Errorf("decoding %s/meta.json: %w", name, unmarshalErr)
			}
			return missingMetaResult(sc, fmt.Sprintf("harness failure: decoding run metadata: %v", unmarshalErr)), true, nil
		}
		return meta, true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return RunMeta{}, false, fmt.Errorf("reading %s/meta.json: %w", name, err)
	}
	sc, ok := scenarioFromRunDir(name)
	if !ok {
		return RunMeta{}, false, nil
	}
	if _, statErr := os.Stat(filepath.Join(runDir, "runner.log")); statErr != nil {
		return RunMeta{}, false, nil
	}
	reason := "harness failure: run directory has no meta.json"
	if logRaw, readErr := os.ReadFile(filepath.Join(runDir, "runner.log")); readErr == nil { //nolint:gosec // Reads a file inside the run result directory.
		if tail := tailString(string(logRaw), 4000); tail != "" {
			reason += "\n" + tail
		}
	}
	return missingMetaResult(sc, reason), true, nil
}

func missingMetaResult(sc Scenario, reason string) RunMeta {
	return RunMeta{Scenario: sc.Name, Role: sc.Role, Valid: false, InvalidReasons: []string{reason}}
}

func scenarioFromRunDir(name string) (Scenario, bool) {
	index := strings.LastIndex(name, "-")
	if index <= 0 || index == len(name)-1 {
		return Scenario{}, false
	}
	for _, r := range name[index+1:] {
		if r < '0' || r > '9' {
			return Scenario{}, false
		}
	}
	return LookupScenario(name[:index])
}

func reportCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: evals report <dir>")
		return exitUsage
	}
	dir := args[0]
	entries, err := os.ReadDir(dir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "evals report: reading %s: %v\n", dir, err)
		return exitUsage
	}
	type group struct {
		planned int
		metas   []RunMeta
		valid   []Record
	}
	groups := map[string]*group{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		runDir := filepath.Join(dir, entry.Name())
		meta, found, err := reportRunMeta(runDir, entry.Name())
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "evals report: %v\n", err)
			return exitUsage
		}
		if !found {
			continue
		}
		var rec *Record
		if meta.Valid {
			recordRaw, readErr := os.ReadFile(filepath.Join(runDir, "record.json")) //nolint:gosec // Reads a file inside the run result directory.
			if readErr != nil {
				meta.Valid = false
				meta.InvalidReasons = append(meta.InvalidReasons, fmt.Sprintf("harness failure: reading record: %v", readErr))
			} else {
				var value Record
				if unmarshalErr := json.Unmarshal(recordRaw, &value); unmarshalErr != nil {
					meta.Valid = false
					meta.InvalidReasons = append(meta.InvalidReasons, fmt.Sprintf("harness failure: decoding record: %v", unmarshalErr))
				} else {
					rec = &value
				}
			}
		}
		g := groups[meta.Scenario]
		if g == nil {
			g = &group{planned: meta.Planned}
			groups[meta.Scenario] = g
		}
		if g.planned == 0 && meta.Planned != 0 {
			g.planned = meta.Planned
		}
		g.metas = append(g.metas, meta)
		if rec != nil {
			g.valid = append(g.valid, *rec)
		}
	}
	if len(groups) == 0 {
		_, _ = fmt.Fprintf(stderr, "evals report: no runs found under %s\n", dir)
		return exitUsage
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	summary := Summary{}
	for _, name := range names {
		sc, ok := LookupScenario(name)
		if !ok {
			_, _ = fmt.Fprintf(stderr, "evals report: scenario %q is not registered\n", name)
			return exitUsage
		}
		g := groups[name]
		planned := g.planned
		if planned == 0 {
			planned = len(g.metas)
		}
		verdict := Judge(sc, g.valid, planned)
		ss := summarizeScenario(sc, planned, len(g.valid), len(g.metas)-len(g.valid), g.metas, verdict)
		summary.Scenarios = append(summary.Scenarios, ss)
	}
	summary.Outcome = overallOutcome(summary.Scenarios)
	writeSummaryFiles(dir, summary)
	printSummary(stdout, summary)
	return summaryExit(summary)
}
