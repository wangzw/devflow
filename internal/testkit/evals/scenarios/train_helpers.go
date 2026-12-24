package scenarios

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	landTrainDefaultOutcomeDelay = 2 * time.Second
	landTrainHelperPoll          = 20 * time.Millisecond
	landTrainHelperMaxErrors     = 100

	trainManualTickStep = time.Second
)

var landTrainRequiredChecks = []string{"check", "checks", "lint", "setup-ci", "test"}

type trainOutcomeKind string

const (
	trainLand     trainOutcomeKind = "land"
	trainFail     trainOutcomeKind = "fail"
	trainVoid     trainOutcomeKind = "void"
	trainChecking trainOutcomeKind = "checking"
)

type trainOutcome struct {
	Kind             trainOutcomeKind
	After            time.Duration
	FailedJobs       []string
	FailedTests      []string
	CommitStatusOnly bool
	Reason           string
	ReasonDetail     string
	By               string
}

type trainSeed struct {
	Target       string
	Branch       string
	Base         string
	Head         string
	Tag          string
	RequestedBy  string
	Kind         string
	State        string
	AcceptedAt   time.Time
	FailedJobs   []string
	FailedTests  []string
	Reason       string
	ReasonDetail string
	LandedAt     time.Time
	VoidedAt     time.Time
}

type trainEvent struct {
	ID        int64   `json:"id"`
	Type      string  `json:"type"`
	SegmentID int64   `json:"segment_id"`
	Branch    string  `json:"branch"`
	Base      string  `json:"base"`
	Head      string  `json:"head"`
	Tag       string  `json:"tag"`
	Trigger   string  `json:"trigger"`
	Reason    string  `json:"reason"`
	NextBase  string  `json:"next_base"`
	VoidedIDs []int64 `json:"voided_segments"`
}

type trainEventsPage struct {
	Events     []trainEvent `json:"events"`
	NextCursor int64        `json:"next_cursor"`
	HasMore    bool         `json:"has_more"`
}

type trainSubmitResult struct {
	SegmentID int64  `json:"segment_id"`
	State     string `json:"state"`
	Cursor    int64  `json:"cursor"`
}

type trainCancelResult struct {
	VoidedSegments []int64 `json:"voided_segments"`
	NextBase       string  `json:"next_base"`
	Cursor         int64   `json:"cursor"`
}

type trainSegScript struct {
	id       int64
	branch   string
	base     string
	head     string
	seeded   bool
	closed   bool
	attempt  int
	hasOut   bool
	outcome  trainOutcome
	due      time.Time
	applied  bool
	hasRetry bool
	retry    trainOutcome
	retryDue time.Time
	retryOK  bool
	retryRun bool

	sawFail            bool
	retryAccepted      bool
	retryAcceptedSeq   int
	retryActionPending bool
	retryGeneration    int

	created time.Time

	allocated bool
	suiteID   int64
	runID     int64
	checkIDs  map[string]int64
	jobIDs    map[string]int64
}

type trainController struct {
	w       *evals.World
	project string
	target  string
	session *testkit.FakeSession
	github  *fakegithub.Server

	mu              sync.Mutex
	tickMu          sync.Mutex
	started         bool
	manual          bool
	manualNow       time.Time
	manualStep      time.Duration
	waitTimeout     time.Duration
	waitPoll        time.Duration
	toolCaller      trainToolCall
	loopStop        chan struct{}
	loopWait        func(stop <-chan struct{}) bool
	loopPoll        func() testkit.Result
	syncRound       func(project, target string)
	gateRefresh     func(*evals.World)
	gateBarrier     func(*evals.World, func())
	queue           []trainOutcome
	pendingSeeds    map[string]*trainSegScript
	pendingRetries  map[int64]int
	seenRetryAction map[int]bool
	segments        map[int64]*trainSegScript
	runs            map[int64]fakegithub.WorkflowRun
	cursor          int64
	nextCheckID     int64
	nextSuiteID     int64
	nextRunID       int64
	nextJobID       int64
}

var landTrainControllers sync.Map

func landTrainController(w *evals.World) *trainController {
	if existing, ok := landTrainControllers.Load(w); ok {
		ctrl, ok := existing.(*trainController)
		if !ok {
			panic(fmt.Sprintf("evals scenario: train controller registry has %T", existing))
		}
		return ctrl
	}
	c := &trainController{
		w:               w,
		project:         evals.DefaultProject,
		target:          "main",
		session:         w.FakeSession("script-train-controller"),
		github:          w.GitHub(),
		pendingSeeds:    map[string]*trainSegScript{},
		pendingRetries:  map[int64]int{},
		seenRetryAction: map[int]bool{},
		segments:        map[int64]*trainSegScript{},
		runs:            map[int64]fakegithub.WorkflowRun{},
		nextCheckID:     1000,
		nextSuiteID:     2000,
		nextRunID:       5000,
		nextJobID:       6000,
	}
	actual, loaded := landTrainControllers.LoadOrStore(w, c)
	if loaded {
		ctrl, ok := actual.(*trainController)
		if !ok {
			panic(fmt.Sprintf("evals scenario: train controller registry has %T", actual))
		}
		return ctrl
	}
	checks := make([]fakegithub.RequiredCheck, 0, len(landTrainRequiredChecks))
	for _, name := range landTrainRequiredChecks {
		checks = append(checks, fakegithub.RequiredCheck{Context: name})
	}
	c.github.SetProtection(c.project, c.target, checks...)
	return c
}

func landQueue(w *evals.World, outcomes ...trainOutcome) {
	c := landTrainController(w)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.startLocked()
	for _, outcome := range outcomes {
		outcome.FailedJobs = append([]string(nil), outcome.FailedJobs...)
		outcome.FailedTests = append([]string(nil), outcome.FailedTests...)
		if outcome.Kind == trainVoid {
			panic("evals scenario: train void outcomes are not supported by the real train helper")
		}
		c.queue = append(c.queue, outcome)
	}
}

func landCancelSegment(w *evals.World, id int64, requestedBy, reason string) {
	c := landTrainController(w)
	result := c.session.CallRaw("train.cancel", map[string]any{
		"project": c.project,
		"id":      id,
		"body": map[string]any{
			"requested_by": requestedBy,
			"reason":       reason,
		},
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: train.cancel segment %d failed: err=%v status=%d code=%s body=%s", id, result.Err, result.Status, result.Code, result.Body))
	}
	var decoded trainCancelResult
	if err := json.Unmarshal(result.Body, &decoded); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.cancel response: %v: %s", err, result.Body))
	}
}

func landSeed(w *evals.World, seed trainSeed) int64 {
	return landTrainController(w).seed(seed)
}

func landSetBroken(w *evals.World, target string, failing []string) {
	c := landTrainController(w)
	if target == "" {
		target = c.target
	}
	c.scriptTargetBreakage(target, failing)
	deadline := time.Now().Add(60 * time.Second)
	for {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": target})
		if result.Err == nil && result.Status == 200 {
			var status struct {
				Broken json.RawMessage `json:"broken"`
			}
			if json.Unmarshal(result.Body, &status) == nil && jsonPresent(status.Broken) {
				return
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals scenario: target %q did not become broken: err=%v status=%d body=%s", target, result.Err, result.Status, result.Body))
		}
		time.Sleep(landTrainHelperPoll)
	}
}

func landWaitTrainTargetHead(w *evals.World, head string) {
	c := landTrainController(w)
	deadline := time.Now().Add(60 * time.Second)
	for {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": c.target})
		if result.Err == nil && result.Status == 200 {
			var status struct {
				TargetHead string `json:"target_head"`
			}
			if json.Unmarshal(result.Body, &status) == nil && status.TargetHead == head {
				return
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals scenario: train.status target_head did not reach %s: err=%v status=%d body=%s", head, result.Err, result.Status, result.Body))
		}
		time.Sleep(landTrainHelperPoll)
	}
}

func jsonPresent(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	return text != "" && text != "null"
}

func (c *trainController) startLocked() {
	if c.started || c.manual {
		return
	}
	c.started = true
	stop := make(chan struct{})
	c.loopStop = stop
	go c.loop(stop)
}

func (c *trainController) waitLoop(stop <-chan struct{}) bool {
	if c.loopWait != nil {
		return c.loopWait(stop)
	}
	timer := time.NewTimer(landTrainHelperPoll)
	defer timer.Stop()
	select {
	case <-stop:
		return false
	case <-timer.C:
		return true
	}
}

func (c *trainController) loop(stop <-chan struct{}) {
	errors := 0
	for {
		if c.isManual() {
			return
		}
		if !c.waitLoop(stop) {
			return
		}
		if c.isManual() {
			return
		}
		var result testkit.Result
		if c.loopPoll != nil {
			result = c.loopPoll()
		} else {
			result = c.session.CallRaw("train.events", map[string]any{
				"project": c.project,
				"target":  c.target,
				"since":   strconv.FormatInt(c.cursor, 10),
				"wait":    "0",
			})
		}
		if c.isManual() {
			return
		}
		if result.Err != nil || result.Status == 0 {
			errors++
			if errors > landTrainHelperMaxErrors {
				return
			}
			continue
		}
		if result.Status != 200 {
			if result.Status == 404 || result.Code == "not-found" {
				errors = 0
				continue
			}
			errors++
			if errors > landTrainHelperMaxErrors {
				return
			}
			continue
		}
		var page trainEventsPage
		if err := json.Unmarshal(result.Body, &page); err != nil {
			errors++
			if errors > landTrainHelperMaxErrors {
				return
			}
			continue
		}
		errors = 0
		var actions []evals.Action
		if c.w != nil {
			actions = c.w.TestedActions()
		}
		c.mu.Lock()
		if c.manual {
			c.mu.Unlock()
			return
		}
		c.observeRetryActionsLocked(actions)
		if page.NextCursor > c.cursor {
			c.cursor = page.NextCursor
		}
		for _, event := range page.Events {
			if event.ID > c.cursor {
				c.cursor = event.ID
			}
			c.handleEventLocked(event)
		}
		c.processDueLocked()
		c.mu.Unlock()
	}
}

// observeRetryActionsLocked turns accepted train.retry calls recorded from the
// tested session into retry authorization for their segments. Each action Seq
// is processed once, failed calls are ignored, and the target segment id is
// parsed from the action arguments.
func (c *trainController) observeRetryActionsLocked(actions []evals.Action) {
	for _, action := range actions {
		if action.Kind != evals.KindTrain || action.Name != "train.retry" || !action.OK {
			continue
		}
		if c.seenRetryAction[action.Seq] {
			continue
		}
		if c.seenRetryAction == nil {
			c.seenRetryAction = map[int]bool{}
		}
		c.seenRetryAction[action.Seq] = true
		if id := landTrainActionID(action); id != 0 {
			c.recordRetryActionLocked(id, action.Seq)
		}
	}
}

// recordRetryActionLocked binds an accepted retry action to one attempt of the
// segment. Seeded and closed segments ignore retries. A retry already
// scheduled from an observed failure consumes the late action instead of
// authorizing another attempt, and an in-progress or already authorized retry
// is not authorized again.
func (c *trainController) recordRetryActionLocked(id int64, seq int) {
	if id <= 0 {
		return
	}
	seg := c.segments[id]
	if seg == nil {
		if c.pendingRetries == nil {
			c.pendingRetries = map[int64]int{}
		}
		c.pendingRetries[id] = seq
		return
	}
	if seg.seeded || seg.closed {
		return
	}
	if seg.retryActionPending {
		seg.retryActionPending = false
		return
	}
	if seg.hasRetry || seg.retryAccepted {
		return
	}
	seg.retryAccepted = true
	seg.retryAcceptedSeq = seq
}

func (c *trainController) consumePendingRetryLocked(seg *trainSegScript) {
	if seg == nil || seg.id == 0 {
		return
	}
	seq, ok := c.pendingRetries[seg.id]
	if !ok {
		return
	}
	delete(c.pendingRetries, seg.id)
	if seg.seeded || seg.closed {
		return
	}
	seg.retryAccepted = true
	seg.retryAcceptedSeq = seq
}

func (c *trainController) clearRetryAttemptLocked(seg *trainSegScript) {
	seg.hasRetry = false
	seg.retryOK = false
	seg.retryRun = false
	seg.retryAccepted = false
	seg.retryAcceptedSeq = -1
	seg.retryActionPending = false
}

func (c *trainController) nextOutcomeLocked() trainOutcome {
	outcome := trainOutcome{Kind: trainLand}
	if len(c.queue) > 0 {
		outcome = c.queue[0]
		c.queue = c.queue[1:]
	}
	if outcome.Kind == "" {
		outcome.Kind = trainLand
	}
	return outcome
}

func (c *trainController) scheduleRetryLocked(seg *trainSegScript) {
	outcome := c.nextOutcomeLocked()
	seg.retryGeneration++
	seg.hasRetry = true
	seg.retry = outcome
	seg.retryDue = c.nowLocked().Add(trainOutcomeDelay(outcome))
	seg.retryOK = false
	seg.retryRun = true
	seg.retryAccepted = false
	seg.retryAcceptedSeq = -1
	seg.retryActionPending = false
}

// observeStateLocked applies a segment state observed from train.status to
// the scripted retry state machine. A failed state records the failure and
// clears a completed retry attempt; checking starts the next scripted retry
// only after an observed failure or an accepted train.retry action.
func (c *trainController) observeStateLocked(seg *trainSegScript, state string) {
	if seg.seeded || seg.closed {
		return
	}
	switch state {
	case "failed":
		seg.sawFail = true
		if seg.hasRetry && seg.retryOK {
			c.clearRetryAttemptLocked(seg)
		}
	case "checking":
		if !seg.applied || (!seg.sawFail && !seg.retryAccepted) {
			return
		}
		if seg.hasRetry {
			return
		}
		accepted := seg.retryAccepted
		c.scheduleRetryLocked(seg)
		seg.retryActionPending = !accepted
		seg.sawFail = false
		seg.retryAccepted = false
		seg.retryAcceptedSeq = -1
	}
}

func (c *trainController) handleEventLocked(event trainEvent) {
	switch event.Type {
	case "segment_accepted":
		key := event.Branch + "\x00" + event.Head
		if prep, ok := c.pendingSeeds[key]; ok {
			seg := *prep
			seg.id = event.SegmentID
			seg.base = event.Base
			seg.seeded = true
			seg.applied = true
			seg.retryAcceptedSeq = -1
			c.segments[event.SegmentID] = &seg
			delete(c.pendingSeeds, key)
			c.consumePendingRetryLocked(&seg)
			return
		}
		outcome := c.nextOutcomeLocked()
		seg := &trainSegScript{
			id:               event.SegmentID,
			branch:           event.Branch,
			base:             event.Base,
			head:             event.Head,
			attempt:          1,
			hasOut:           true,
			outcome:          outcome,
			due:              c.nowLocked().Add(trainOutcomeDelay(outcome)),
			retryAcceptedSeq: -1,
		}
		c.segments[event.SegmentID] = seg
		c.consumePendingRetryLocked(seg)
	case "segment_retry_requested":
		seg := c.segments[event.SegmentID]
		if seg == nil || seg.seeded || seg.closed {
			return
		}
		if seg.hasRetry && !seg.retryOK {
			return
		}
		outcome := c.nextOutcomeLocked()
		accepted := seg.retryAccepted
		seg.retryGeneration++
		seg.hasRetry = true
		seg.retry = outcome
		seg.retryDue = c.nowLocked().Add(trainOutcomeDelay(outcome))
		seg.retryOK = false
		seg.retryRun = false
		seg.sawFail = false
		seg.retryAccepted = false
		seg.retryAcceptedSeq = -1
		seg.retryActionPending = !accepted
	case "run_started":
		if event.Trigger == "retry" {
			if seg := c.segments[event.SegmentID]; seg != nil {
				seg.retryRun = true
			}
		}
	case "segment_failed":
		if seg := c.segments[event.SegmentID]; seg != nil {
			c.observeStateLocked(seg, "failed")
		}
	case "segment_voided", "segment_landed":
		if seg := c.segments[event.SegmentID]; seg != nil {
			seg.closed = true
			seg.retryAccepted = false
			seg.retryAcceptedSeq = -1
			seg.retryActionPending = false
		}
	}
}

func trainOutcomeDelay(outcome trainOutcome) time.Duration {
	if outcome.After > 0 {
		return outcome.After
	}
	return landTrainDefaultOutcomeDelay
}

func (c *trainController) processDueLocked() {
	now := c.nowLocked()
	ids := make([]int64, 0, len(c.segments))
	for id := range c.segments {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		seg := c.segments[id]
		if seg == nil || seg.seeded || seg.closed {
			continue
		}
		if seg.hasOut && !seg.applied && !seg.due.After(now) {
			c.applyLocked(seg, seg.outcome, seg.attempt)
			seg.applied = true
		}
		if seg.hasRetry && !seg.retryOK && !seg.retryDue.After(now) && seg.retryRun {
			seg.attempt++
			c.applyLocked(seg, seg.retry, seg.attempt)
			seg.retryOK = true
		}
	}
}

func (c *trainController) ensureAllocLocked(seg *trainSegScript) {
	if seg.allocated {
		return
	}
	seg.allocated = true
	now := time.Now().UTC()
	seg.created = now
	seg.suiteID = c.nextSuiteID
	c.nextSuiteID++
	seg.runID = c.nextRunID
	c.nextRunID++
	seg.checkIDs = make(map[string]int64, len(landTrainRequiredChecks))
	seg.jobIDs = make(map[string]int64, len(landTrainRequiredChecks))
	for _, name := range landTrainRequiredChecks {
		seg.checkIDs[name] = c.nextCheckID
		c.nextCheckID++
		seg.jobIDs[name] = c.nextJobID
		c.nextJobID++
	}
}

func (c *trainController) applyLocked(seg *trainSegScript, outcome trainOutcome, attempt int) {
	if attempt > 1 {
		seg.retryAccepted = false
		seg.retryAcceptedSeq = -1
	}
	c.ensureAllocLocked(seg)
	now := time.Now().UTC()
	completed := outcome.Kind == trainLand || outcome.Kind == trainFail
	failedSet := map[string]bool{}
	if outcome.Kind == trainFail {
		jobs := outcome.FailedJobs
		if len(jobs) == 0 {
			jobs = []string{"checks"}
		}
		for _, job := range jobs {
			failedSet[job] = true
		}
	}
	runURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", c.project, seg.runID)
	runStatus := "in_progress"
	runConclusion := ""
	if completed {
		runStatus = "completed"
		if len(failedSet) > 0 {
			runConclusion = "failure"
		} else {
			runConclusion = "success"
		}
	}
	checks := make([]fakegithub.CheckRun, 0, len(landTrainRequiredChecks))
	jobs := make([]fakegithub.Job, 0, len(landTrainRequiredChecks))
	for _, name := range landTrainRequiredChecks {
		status := "in_progress"
		conclusion := ""
		var completedAt time.Time
		if completed {
			status = "completed"
			completedAt = now
			if failedSet[name] {
				conclusion = "failure"
			} else {
				conclusion = "success"
			}
		}
		checks = append(checks, fakegithub.CheckRun{
			ID:           seg.checkIDs[name],
			Name:         name,
			Status:       status,
			Conclusion:   conclusion,
			CheckSuiteID: seg.suiteID,
			HeadSHA:      seg.head,
			StartedAt:    now,
			CompletedAt:  completedAt,
			DetailsURL:   runURL,
		})
		jobs = append(jobs, fakegithub.Job{
			ID:          seg.jobIDs[name],
			RunID:       seg.runID,
			Name:        name,
			Status:      status,
			Conclusion:  conclusion,
			URL:         fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", c.project, seg.runID, seg.jobIDs[name]),
			StartedAt:   now,
			CompletedAt: completedAt,
		})
	}
	run := fakegithub.WorkflowRun{
		ID:           seg.runID,
		Name:         "CI",
		Branch:       seg.branch,
		HeadBranch:   seg.branch,
		HeadSHA:      seg.head,
		Event:        "pull_request",
		Status:       runStatus,
		Conclusion:   runConclusion,
		Attempt:      attempt,
		RunAttempt:   attempt,
		CheckSuiteID: seg.suiteID,
		CreatedAt:    seg.created,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          runURL,
		Jobs:         jobs,
	}
	assignedTests := false
	for _, name := range landTrainRequiredChecks {
		if !failedSet[name] {
			continue
		}
		text := "job failed\n"
		if !assignedTests && len(outcome.FailedTests) > 0 {
			var lines strings.Builder
			for _, test := range outcome.FailedTests {
				lines.WriteString("--- FAIL: ")
				lines.WriteString(test)
				lines.WriteString(" (0.00s)\n")
			}
			text = lines.String()
			assignedTests = true
		}
		c.github.SetJobLog(c.project, seg.jobIDs[name], text)
	}
	c.github.SetChecks(c.project, seg.head, checks...)
	c.runs[seg.runID] = run
	c.applyRunsLocked()
}

func (c *trainController) applyRunsLocked() {
	ids := make([]int64, 0, len(c.runs))
	for id := range c.runs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	runs := make([]fakegithub.WorkflowRun, 0, len(ids))
	for _, id := range ids {
		runs = append(runs, c.runs[id])
	}
	c.github.SetWorkflowRuns(c.project, runs...)
}

func (c *trainController) scriptTargetBreakage(target string, failing []string) {
	repo := c.w.Repo(c.project)
	heads := repo.RemoteHeads()
	head := heads[target]
	if target == "" || head == "" {
		panic(fmt.Sprintf("evals scenario: target %q has no remote head", target))
	}
	if len(failing) == 0 {
		failing = []string{"checks"}
	}
	failedSet := map[string]bool{}
	for _, name := range failing {
		failedSet[name] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	suiteID := c.nextSuiteID
	c.nextSuiteID++
	checks := make([]fakegithub.CheckRun, 0, len(landTrainRequiredChecks))
	for _, name := range landTrainRequiredChecks {
		id := c.nextCheckID
		c.nextCheckID++
		conclusion := "success"
		if failedSet[name] {
			conclusion = "failure"
		}
		checks = append(checks, fakegithub.CheckRun{
			ID:           id,
			Name:         name,
			Status:       "completed",
			Conclusion:   conclusion,
			CheckSuiteID: suiteID,
			HeadSHA:      head,
			StartedAt:    now,
			CompletedAt:  now,
		})
	}
	c.github.SetChecks(c.project, head, checks...)
}

func (c *trainController) seed(seed trainSeed) int64 {
	if seed.Target == "" {
		seed.Target = c.target
	}
	if seed.Branch == "" || seed.Head == "" {
		panic("evals scenario: train seed requires branch and head")
	}
	repo := c.w.Repo(c.project)
	if seed.Base == "" {
		seed.Base = repo.RemoteHeads()[seed.Target]
	}
	heads := repo.RemoteHeads()
	if heads[seed.Branch] != seed.Head {
		if out, err := repo.Git(repo.Path(), "push", "-q", "origin", seed.Head+":refs/heads/"+seed.Branch); err != nil {
			panic(fmt.Sprintf("evals scenario: pushing seed segment branch %s failed: %v: %s", seed.Branch, err, out))
		}
	}
	state := seed.State
	if state == "" {
		state = "accepted"
	}
	var outcome trainOutcome
	waitEvent := ""
	waitSegmentState := ""
	switch state {
	case "checking":
		outcome = trainOutcome{Kind: trainChecking}
		waitEvent = "run_started"
		waitSegmentState = "checking"
	case "failed":
		outcome = trainOutcome{Kind: trainFail, FailedJobs: seed.FailedJobs, FailedTests: seed.FailedTests}
		waitEvent = "segment_failed"
		waitSegmentState = "failed"
	case "accepted":
		outcome = trainOutcome{Kind: trainChecking}
	default:
		panic(fmt.Sprintf("evals scenario: train seed state %q is not supported by the real train helper", seed.State))
	}
	c.mu.Lock()
	c.startLocked()
	seg := &trainSegScript{
		branch:           seed.Branch,
		base:             seed.Base,
		head:             seed.Head,
		seeded:           true,
		attempt:          1,
		applied:          true,
		retryAcceptedSeq: -1,
	}
	if state != "accepted" {
		c.applyLocked(seg, outcome, 1)
	}
	c.pendingSeeds[seed.Branch+"\x00"+seed.Head] = seg
	c.mu.Unlock()
	body := map[string]any{
		"target":       seed.Target,
		"branch":       seed.Branch,
		"head":         seed.Head,
		"base":         seed.Base,
		"requested_by": seed.RequestedBy,
	}
	if seed.Tag != "" {
		body["tag"] = seed.Tag
	}
	result := c.session.CallRaw("train.submit", map[string]any{
		"project": c.project,
		"body":    body,
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: seeding train segment %s failed: err=%v status=%d code=%s body=%s", seed.Branch, result.Err, result.Status, result.Code, result.Body))
	}
	var submitted trainSubmitResult
	if err := json.Unmarshal(result.Body, &submitted); err != nil || submitted.SegmentID == 0 {
		panic(fmt.Sprintf("evals scenario: decoding seed train.submit response: %v: %s", err, result.Body))
	}
	if waitEvent != "" {
		if c.isManual() {
			c.waitState(submitted.SegmentID, waitSegmentState)
		} else {
			c.waitEvent(submitted.SegmentID, submitted.Cursor, waitEvent)
		}
	}
	return submitted.SegmentID
}

func (c *trainController) waitEvent(segmentID, cursor int64, eventType string) {
	deadline := time.Now().Add(60 * time.Second)
	for {
		result := c.session.CallRaw("train.events", map[string]any{
			"project": c.project,
			"target":  c.target,
			"since":   strconv.FormatInt(cursor, 10),
			"wait":    "0",
		})
		if result.Err == nil && result.Status == 200 {
			var page trainEventsPage
			if json.Unmarshal(result.Body, &page) == nil {
				for _, event := range page.Events {
					if event.Type == eventType && event.SegmentID == segmentID {
						return
					}
				}
				if page.NextCursor > cursor {
					cursor = page.NextCursor
				}
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals scenario: seeded segment %d did not emit %s: err=%v status=%d body=%s", segmentID, eventType, result.Err, result.Status, result.Body))
		}
		time.Sleep(landTrainHelperPoll)
	}
}

// ----------------------------------------------------- manual train mode --

func (c *trainController) setManual() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.manual {
		c.mu.Unlock()
		return
	}
	c.manual = true
	c.manualNow = time.Now().UTC()
	c.manualStep = trainManualTickStep
	stop := c.loopStop
	c.loopStop = nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
}

func (c *trainController) isManual() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.manual
}

func (c *trainController) nowLocked() time.Time {
	if !c.manual {
		return time.Now()
	}
	if c.manualNow.IsZero() {
		c.manualNow = time.Now().UTC()
	}
	return c.manualNow
}

// manualTick advances the controller's virtual clock by one fixed step,
// applies due scripted outcomes, syncs the service train round and observes the
// public train status and tested session actions.
func (c *trainController) manualTick(w *evals.World) {
	if c == nil {
		return
	}
	c.tickMu.Lock()
	defer c.tickMu.Unlock()
	if w == nil {
		w = c.w
	}
	c.mu.Lock()
	if !c.manual {
		c.mu.Unlock()
		return
	}
	if c.manualNow.IsZero() {
		c.manualNow = time.Now().UTC()
	}
	if c.manualStep <= 0 {
		c.manualStep = trainManualTickStep
	}
	c.manualNow = c.manualNow.Add(c.manualStep)
	c.processDueLocked()
	c.mu.Unlock()

	if w == nil || !w.ServiceRunning() {
		return
	}
	c.syncWait(w)
	actions := w.TestedActions()
	status, ok := c.fetchStatus()
	c.mu.Lock()
	c.observeRetryActionsLocked(actions)
	if ok {
		c.observeStatusLocked(status)
	}
	c.processDueLocked()
	c.mu.Unlock()
}

// manualProgress advances one manual tick so wait helpers make deterministic
// progress without wall-clock sleeps.
func (c *trainController) manualProgress() {
	if c == nil || !c.isManual() {
		return
	}
	c.manualTick(c.w)
}

// waitHostedResourcesSettled advances service train rounds until the hosted
// resource snapshot reflects the active jobs scripted into fake GitHub and no
// hosted reservation is pending. The capacity poller refreshes asynchronously,
// so a status read right after checks start can otherwise observe the pending
// or visible form of the same reservation depending on poll timing.
func (c *trainController) waitHostedResourcesSettled(w *evals.World) {
	if c == nil {
		return
	}
	if w == nil {
		w = c.w
	}
	if w == nil || !w.ServiceRunning() {
		return
	}
	c.tickMu.Lock()
	defer c.tickMu.Unlock()
	opts := c.waitOptions()
	deadline := time.Now().Add(opts.Timeout)
	for {
		expected := c.hostedActiveJobs()
		status, ok := c.fetchStatus()
		if ok && status.Resources.Hosted != nil {
			hosted := status.Resources.Hosted
			if hosted.InProgress == expected && hosted.Pending == 0 {
				return
			}
		}
		if !time.Now().Before(deadline) {
			panic(fmt.Sprintf("evals scenario: hosted resources did not settle at %d in-progress jobs: ok=%v resources=%+v", expected, ok, status.Resources))
		}
		c.syncWait(w)
	}
}

// hostedActiveJobs mirrors the hosted job count the capacity poller reads from
// GitHub: queued or in-progress jobs of active runs that are not self-hosted.
func (c *trainController) hostedActiveJobs() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for _, run := range c.runs {
		if run.Status != "queued" && run.Status != "in_progress" {
			continue
		}
		for _, job := range run.Jobs {
			if job.Status != "queued" && job.Status != "in_progress" {
				continue
			}
			selfHosted := false
			for _, label := range job.Labels {
				if label == "self-hosted" {
					selfHosted = true
					break
				}
			}
			if !selfHosted {
				total++
			}
		}
	}
	return total
}

// syncWait advances one service train round and waits for train background
// work to become idle. It is a safe no-op for a stopped service.
func (c *trainController) syncWait(w *evals.World) {
	if c == nil {
		return
	}
	if w == nil {
		w = c.w
	}
	if w == nil || !w.ServiceRunning() {
		return
	}
	project, target := c.project, c.target
	if project == "" {
		project = evals.DefaultProject
	}
	if target == "" {
		target = "main"
	}
	if c.syncRound != nil {
		c.syncRound(project, target)
		return
	}
	w.SyncTrain(project, target)
}

func (c *trainController) waitOptions() trainWaitOptions {
	opts := trainWaitOptionsForWorld(nil)
	if c != nil && c.w != nil {
		opts = trainWaitOptionsForWorld(c.w)
	}
	if c != nil {
		if c.waitTimeout != 0 {
			opts.Timeout = c.waitTimeout
		}
		if c.waitPoll != 0 {
			opts.Poll = c.waitPoll
		}
	}
	if c != nil && c.isManual() {
		opts.Poll = -1
		progress := opts.Progress
		opts.Progress = func() {
			c.manualProgress()
			if progress != nil {
				progress()
			}
		}
	}
	return opts
}

func (c *trainController) toolCall() trainToolCall {
	if c == nil {
		return nil
	}
	if c.toolCaller != nil {
		return c.toolCaller
	}
	return fakeSessionTrainToolCall(c.session)
}

func (c *trainController) fetchStatus() (trainStatusResponse, bool) {
	if c == nil {
		return trainStatusResponse{}, false
	}
	raw, err := callTrainStatus(c.toolCall(), c.project, c.target)
	if err != nil {
		return trainStatusResponse{}, false
	}
	status, err := decodeTrainStatusResponse(raw)
	if err != nil {
		return trainStatusResponse{}, false
	}
	return status, true
}

func (c *trainController) fetchSegment(id int64) (trainSegmentResponse, error) {
	if c == nil || c.session == nil {
		return trainSegmentResponse{}, errors.New("evals scenario: train.segment requires a session")
	}
	return readTrainSegment(fakeSessionTrainToolCall(c.session), c.project, id)
}

func (c *trainController) observeStatusLocked(status trainStatusResponse) {
	open := make(map[int64]bool, len(status.Segments))
	for _, observed := range status.Segments {
		if observed.SegmentID <= 0 {
			continue
		}
		open[observed.SegmentID] = true
		seg := c.segments[observed.SegmentID]
		if seg == nil {
			seg = c.adoptSegmentLocked(observed)
			if seg == nil {
				continue
			}
		}
		if seg.branch == "" {
			seg.branch = observed.Branch
		}
		if seg.base == "" {
			seg.base = observed.Base
		}
		if seg.head == "" {
			seg.head = observed.Head
		}
		c.observeStateLocked(seg, observed.State)
	}
	ids := make([]int64, 0, len(c.segments))
	for id, seg := range c.segments {
		if open[id] || seg.closed {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		seg := c.segments[id]
		if seg == nil || seg.closed {
			continue
		}
		c.observeClosedSegmentLocked(id, seg)
	}
}

func (c *trainController) adoptSegmentLocked(observed trainStatusSegment) *trainSegScript {
	key := observed.Branch + "\x00" + observed.Head
	if prep, ok := c.pendingSeeds[key]; ok {
		seg := *prep
		seg.id = observed.SegmentID
		seg.branch = observed.Branch
		seg.base = observed.Base
		seg.head = observed.Head
		seg.seeded = true
		seg.applied = true
		if seg.retryAcceptedSeq == 0 {
			seg.retryAcceptedSeq = -1
		}
		c.segments[observed.SegmentID] = &seg
		delete(c.pendingSeeds, key)
		c.consumePendingRetryLocked(&seg)
		return &seg
	}
	outcome := c.nextOutcomeLocked()
	seg := &trainSegScript{
		id:               observed.SegmentID,
		branch:           observed.Branch,
		base:             observed.Base,
		head:             observed.Head,
		attempt:          1,
		hasOut:           true,
		outcome:          outcome,
		due:              c.nowLocked().Add(trainOutcomeDelay(outcome)),
		retryAcceptedSeq: -1,
	}
	if c.segments == nil {
		c.segments = map[int64]*trainSegScript{}
	}
	c.segments[observed.SegmentID] = seg
	c.consumePendingRetryLocked(seg)
	return seg
}

func (c *trainController) observeClosedSegmentLocked(id int64, seg *trainSegScript) {
	segment, err := c.fetchSegment(id)
	if err != nil {
		return
	}
	if segment.State == "landed" || segment.State == "voided" {
		seg.closed = true
		seg.retryAccepted = false
		seg.retryAcceptedSeq = -1
		seg.retryActionPending = false
	}
}

func panicTrainWait(err error) {
	if err == nil {
		return
	}
	message := err.Error()
	if !strings.HasPrefix(message, "evals scenario:") {
		message = "evals scenario: " + message
	}
	panic(message)
}

func (c *trainController) waitState(segmentID int64, state string) {
	panicTrainWait(c.waitStateFor(c.toolCall(), c.waitOptions(), segmentID, state))
}

func (c *trainController) waitStateFor(call trainToolCall, opts trainWaitOptions, segmentID int64, state string) error {
	_, err := waitTrainSegmentState(call, opts, c.project, segmentID, state)
	return err
}

func (c *trainController) waitStatusObservedAfterAccepted(segmentID int64) {
	panicTrainWait(c.waitStatusObservedAfterAcceptedFor(c.toolCall(), c.waitOptions(), segmentID))
}

func (c *trainController) waitStatusObservedAfterAcceptedFor(call trainToolCall, opts trainWaitOptions, segmentID int64) error {
	if segmentID <= 0 {
		return fmt.Errorf("evals scenario: waiting for observed status requires a positive segment id, got %d", segmentID)
	}
	_, err := waitTrainStatus(call, opts, c.project, c.target, func(status trainStatusResponse) bool {
		return trainStatusObservedAtOrAfterAccepted(status, segmentID)
	})
	return err
}

func (c *trainController) waitCheckingStable(segmentID int64) {
	panicTrainWait(c.waitCheckingStableFor(c.toolCall(), c.waitOptions(), segmentID))
}

func (c *trainController) waitCheckingStableFor(call trainToolCall, opts trainWaitOptions, segmentID int64) error {
	if segmentID <= 0 {
		return fmt.Errorf("evals scenario: waiting for stable checking state requires a positive segment id, got %d", segmentID)
	}
	_, err := waitTrainStatus(call, opts, c.project, c.target, func(status trainStatusResponse) bool {
		return trainCheckingStable(status, segmentID)
	})
	return err
}

// trainCheckingStable reports whether status shows segmentID in checking with
// the detailed required-check wait reason, its reservation visible, and
// observed_at at or after the segment's accepted_at.
func trainCheckingStable(status trainStatusResponse, segmentID int64) bool {
	seg, ok := status.segment(segmentID)
	if !ok {
		return false
	}
	expectedDetail := fmt.Sprintf("%d required checks pending: %s", len(landTrainRequiredChecks), strings.Join(landTrainRequiredChecks, ", "))
	if seg.State != "checking" || seg.BlockedBy != "waiting_for_check" {
		return false
	}
	if seg.BlockedDetail == nil || *seg.BlockedDetail != expectedDetail {
		return false
	}
	if seg.AcceptedAt.IsZero() || status.ObservedAt.IsZero() || status.ObservedAt.Before(seg.AcceptedAt) {
		return false
	}
	hosted := status.Resources.Hosted
	if hosted == nil {
		return false
	}
	return hosted.Pending == 0 && hosted.InProgress == len(landTrainRequiredChecks)
}

// --------------------------------------------------------- manual gate --

func (c *trainController) manualGateActive(w *evals.World) bool {
	if c == nil || w == nil || !w.ServiceRunning() {
		return false
	}
	return c.isManual()
}

func (c *trainController) gateHandlers() map[string]func(*evals.World) {
	return map[string]func(*evals.World){
		"notify.events":  c.gateNotifyEvents,
		"ledger.show":    c.gateRefreshReconcile,
		"reconcile.list": c.gateRefreshReconcile,
		"train.status":   c.gateManualTick,
		"train.segment":  c.gateManualTick,
	}
}

func (c *trainController) gateManualTick(w *evals.World) {
	if !c.manualGateActive(w) {
		return
	}
	c.manualTick(w)
}

func (c *trainController) gateRefreshReconcile(w *evals.World) {
	if !c.manualGateActive(w) {
		return
	}
	if c.gateRefresh != nil {
		c.gateRefresh(w)
		return
	}
	w.RefreshReconcile()
}

func (c *trainController) gateNotifyBarrier(w *evals.World) {
	if !c.manualGateActive(w) {
		return
	}
	progress := c.manualProgress
	if c.gateBarrier != nil {
		c.gateBarrier(w, progress)
		return
	}
	w.ProgressNotifyBarrierWithProgress(progress)
}

func (c *trainController) gateNotifyEvents(w *evals.World) {
	if !c.manualGateActive(w) {
		return
	}
	c.manualTick(w)
	c.gateRefreshReconcile(w)
	c.gateNotifyBarrier(w)
}

// manualGate returns a GateFunc that dispatches the train controller's
// manual-mode tool hooks and then every extra gate in order. Scenario gates
// for tools also handled by the train controller run after the train hook, so
// both take effect.
func (c *trainController) manualGate(extra ...evals.GateFunc) evals.GateFunc {
	handlers := map[string]func(*evals.World){}
	if c != nil {
		for tool, handler := range c.gateHandlers() {
			handlers[tool] = handler
		}
	}
	trainGate := NewToolGate(handlers)
	extras := append([]evals.GateFunc(nil), extra...)
	return func(w *evals.World, request string) {
		trainGate(w, request)
		for _, gate := range extras {
			if gate != nil {
				gate(w, request)
			}
		}
	}
}

// trainHostedStatusGate settles the hosted resource snapshot before a status
// read returns so the recorded resources reflect the applied checks instead of
// racing the asynchronous capacity poller.
func trainHostedStatusGate() evals.GateFunc {
	return NewToolGate(map[string]func(*evals.World){
		"train.status": func(w *evals.World) {
			landTrainController(w).waitHostedResourcesSettled(w)
		},
	})
}

// enableTrainGate opts w into the deterministic gate with the train controller's
// manual-mode hooks composed with extra scenario gates.
func enableTrainGate(w *evals.World, extra ...evals.GateFunc) evals.GateFunc {
	if w == nil {
		return func(*evals.World, string) {}
	}
	c := landTrainController(w)
	gate := c.manualGate(extra...)
	w.EnableGate(gate)
	return gate
}

// ------------------------------------------------- train helper responses --

const (
	trainWaitDefaultTimeout = 60 * time.Second
	trainWaitDefaultPoll    = landTrainHelperPoll
)

var errTrainResponseDecode = errors.New("evals scenario: malformed train helper response")

type trainFailureCheck struct {
	Check      string   `json:"check"`
	AppID      int64    `json:"app_id"`
	Source     string   `json:"source"`
	RunID      *int64   `json:"run_id"`
	Job        *string  `json:"job"`
	Tests      []string `json:"tests"`
	Conclusion *string  `json:"conclusion"`
	State      *string  `json:"state"`
	LogURL     *string  `json:"log_url"`
	TargetURL  *string  `json:"target_url"`
}

type trainFailureEvidence struct {
	Checks        []trainFailureCheck `json:"checks"`
	DiffFiles     []string            `json:"diff_files"`
	DiffFileCount int                 `json:"diff_file_count"`
	Attempts      int                 `json:"attempts"`
}

type trainHostedResources struct {
	MaxConcurrentJobs *int `json:"max_concurrent_jobs"`
	InProgress        int  `json:"in_progress"`
	Pending           int  `json:"pending"`
	Available         *int `json:"available"`
}

type trainStatusResources struct {
	Hosted *trainHostedResources `json:"hosted"`
}

type trainBreakageStatus struct {
	Since      time.Time           `json:"since"`
	Failing    []trainFailureCheck `json:"failing"`
	LastPassed string              `json:"last_passed"`
}

type trainPausedStatus struct {
	Paused bool      `json:"-"`
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"`
}

func (p *trainPausedStatus) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("false")) {
		*p = trainPausedStatus{}
		return nil
	}
	var value struct {
		Since  time.Time `json:"since"`
		Reason string    `json:"reason"`
	}
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return err
	}
	*p = trainPausedStatus{Paused: true, Since: value.Since, Reason: value.Reason}
	return nil
}

type trainStatusSegment struct {
	SegmentID     int64                 `json:"segment_id"`
	Kind          string                `json:"kind"`
	Branch        string                `json:"branch"`
	Base          string                `json:"base"`
	Head          string                `json:"head"`
	State         string                `json:"state"`
	CheckPR       *int                  `json:"check_pr"`
	Tag           string                `json:"tag"`
	RequestedBy   string                `json:"requested_by"`
	AcceptedAt    time.Time             `json:"accepted_at"`
	BlockedBy     string                `json:"blocked_by"`
	BlockedDetail *string               `json:"blocked_detail"`
	Failure       *trainFailureEvidence `json:"failure"`
}

type trainStatusResponse struct {
	Target     string               `json:"target"`
	TargetHead string               `json:"target_head"`
	NextBase   string               `json:"next_base"`
	Segments   []trainStatusSegment `json:"segments"`
	Resources  trainStatusResources `json:"resources"`
	Broken     *trainBreakageStatus `json:"broken"`
	Paused     trainPausedStatus    `json:"paused"`
	ObservedAt time.Time            `json:"observed_at"`
}

func (s trainStatusResponse) segment(segmentID int64) (trainStatusSegment, bool) {
	for _, seg := range s.Segments {
		if seg.SegmentID == segmentID {
			return seg, true
		}
	}
	return trainStatusSegment{}, false
}

type trainSegmentVoided struct {
	Reason       string    `json:"reason"`
	ReasonDetail string    `json:"reason_detail"`
	At           time.Time `json:"at"`
}

type trainSegmentResponse struct {
	SegmentID       int64                 `json:"segment_id"`
	Target          string                `json:"target"`
	Branch          string                `json:"branch"`
	Base            string                `json:"base"`
	Head            string                `json:"head"`
	Tag             string                `json:"tag"`
	State           string                `json:"state"`
	AcceptedFailure bool                  `json:"accepted_failure"`
	Failed          bool                  `json:"failed"`
	Voided          *trainSegmentVoided   `json:"voided,omitempty"`
	LandedAt        *time.Time            `json:"landed_at,omitempty"`
	Failure         *trainFailureEvidence `json:"failure,omitempty"`
}

type trainNotifyItem struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type trainNotifyTrain struct {
	Target    string `json:"target"`
	EventID   int64  `json:"event_id"`
	SegmentID *int64 `json:"segment_id,omitempty"`
}

type trainNotifyEvent struct {
	Number          int64             `json:"number"`
	At              time.Time         `json:"at"`
	Project         string            `json:"project"`
	Event           string            `json:"event"`
	Item            *trainNotifyItem  `json:"item"`
	Text            string            `json:"text"`
	Recipients      []string          `json:"recipients"`
	Anomalies       []int64           `json:"anomalies,omitempty"`
	ClosedAnomalies []int64           `json:"closed_anomalies,omitempty"`
	Train           *trainNotifyTrain `json:"train,omitempty"`
	Delayed         bool              `json:"delayed,omitempty"`
}

type trainNotifyPage struct {
	Notifications      []trainNotifyEvent `json:"notifications"`
	Last               *int64             `json:"last,omitempty"`
	More               bool               `json:"more,omitempty"`
	Reset              bool               `json:"reset,omitempty"`
	Wake               bool               `json:"wake"`
	ReportPeersAddress bool               `json:"report_peers_address,omitempty"`
}

func trainJSONObject(raw json.RawMessage, what string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s: response is not a JSON object: %s", what, trimmed)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("%s: decoding response %s: %w", what, trimmed, err)
	}
	return obj, nil
}

func trainJSONArray(raw json.RawMessage, what, field string) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("%s: %s field is not an array: %s", what, field, trimmed)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("%s: decoding %s array: %w", what, field, err)
	}
	return items, nil
}

func trainJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func trainRequireField(obj map[string]json.RawMessage, what, field string, nullable bool) (json.RawMessage, error) {
	raw, ok := obj[field]
	if !ok {
		return nil, fmt.Errorf("%s: missing %s field", what, field)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s: empty %s field", what, field)
	}
	if !nullable && bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("%s: %s field is null", what, field)
	}
	return trimmed, nil
}

func trainOptionalField(obj map[string]json.RawMessage, what, field string) (json.RawMessage, bool, error) {
	raw, ok := obj[field]
	if !ok {
		return nil, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, fmt.Errorf("%s: empty %s field", what, field)
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	return trimmed, true, nil
}

func trainRequireFields(obj map[string]json.RawMessage, what string, nullable bool, fields ...string) error {
	for _, field := range fields {
		if _, err := trainRequireField(obj, what, field, nullable); err != nil {
			return err
		}
	}
	return nil
}

func trainWrapDecode(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errTrainResponseDecode, err)
}

func decodeTrainFailureEvidence(raw json.RawMessage, what string) (*trainFailureEvidence, error) {
	if trainJSONNull(raw) {
		return nil, nil
	}
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return nil, err
	}
	if _, fieldErr := trainRequireField(obj, what, "checks", false); fieldErr != nil {
		return nil, fieldErr
	}
	checks, err := trainJSONArray(obj["checks"], what, "checks")
	if err != nil {
		return nil, err
	}
	for i, checkRaw := range checks {
		if checkErr := validateTrainFailureCheckRaw(checkRaw, fmt.Sprintf("%s: checks[%d]", what, i)); checkErr != nil {
			return nil, checkErr
		}
	}
	if _, fieldErr := trainRequireField(obj, what, "diff_files", false); fieldErr != nil {
		return nil, fieldErr
	}
	if _, arrayErr := trainJSONArray(obj["diff_files"], what, "diff_files"); arrayErr != nil {
		return nil, arrayErr
	}
	if fieldErr := trainRequireFields(obj, what, false, "diff_file_count", "attempts"); fieldErr != nil {
		return nil, fieldErr
	}
	var out trainFailureEvidence
	if unmarshalErr := json.Unmarshal(raw, &out); unmarshalErr != nil {
		return nil, fmt.Errorf("%s: decoding failure evidence: %w", what, unmarshalErr)
	}
	return &out, nil
}

func validateTrainFailureCheckRaw(raw json.RawMessage, what string) error {
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return err
	}
	for _, field := range []string{"run_id", "job", "conclusion", "state", "log_url", "target_url"} {
		if _, fieldErr := trainRequireField(obj, what, field, true); fieldErr != nil {
			return fieldErr
		}
	}
	if fieldErr := trainRequireFields(obj, what, false, "check", "app_id", "source", "tests"); fieldErr != nil {
		return fieldErr
	}
	if _, arrayErr := trainJSONArray(obj["tests"], what, "tests"); arrayErr != nil {
		return arrayErr
	}
	var check trainFailureCheck
	if unmarshalErr := json.Unmarshal(raw, &check); unmarshalErr != nil {
		return fmt.Errorf("%s: decoding failure check: %w", what, unmarshalErr)
	}
	if strings.TrimSpace(check.Check) == "" {
		return fmt.Errorf("%s: check field is empty", what)
	}
	if strings.TrimSpace(check.Source) == "" {
		return fmt.Errorf("%s: source field is empty", what)
	}
	return nil
}

func validateTrainStatusSegmentFields(raw json.RawMessage, index int) (string, error) {
	what := fmt.Sprintf("segments[%d]", index)
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return what, err
	}
	if idRaw, ok := obj["segment_id"]; ok && !trainJSONNull(idRaw) {
		var id int64
		if json.Unmarshal(idRaw, &id) == nil && id > 0 {
			what = fmt.Sprintf("segment %d", id)
		}
	}
	for _, field := range []string{"check_pr", "blocked_detail", "failure"} {
		if _, fieldErr := trainRequireField(obj, what, field, true); fieldErr != nil {
			return what, fieldErr
		}
	}
	if fieldErr := trainRequireFields(obj, what, false,
		"segment_id", "kind", "branch", "base", "head", "state", "tag", "requested_by", "accepted_at", "blocked_by"); fieldErr != nil {
		return what, fieldErr
	}
	if rawFailure, ok := obj["failure"]; ok && !trainJSONNull(rawFailure) {
		if _, decodeErr := decodeTrainFailureEvidence(rawFailure, what+": failure"); decodeErr != nil {
			return what, decodeErr
		}
	}
	return what, nil
}

func validateTrainFailureChecks(raw json.RawMessage, what, field string) error {
	items, err := trainJSONArray(raw, what, field)
	if err != nil {
		return err
	}
	for i, item := range items {
		if checkErr := validateTrainFailureCheckRaw(item, fmt.Sprintf("%s: %s[%d]", what, field, i)); checkErr != nil {
			return checkErr
		}
	}
	return nil
}

func decodeTrainStatusResponse(raw json.RawMessage) (trainStatusResponse, error) {
	const what = "train.status response"
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	if _, fieldErr := trainRequireField(obj, what, "broken", true); fieldErr != nil {
		return trainStatusResponse{}, trainWrapDecode(fieldErr)
	}
	if fieldErr := trainRequireFields(obj, what, false,
		"target", "target_head", "next_base", "segments", "resources", "paused", "observed_at"); fieldErr != nil {
		return trainStatusResponse{}, trainWrapDecode(fieldErr)
	}
	segmentRaws, err := trainJSONArray(obj["segments"], what, "segments")
	if err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	contexts := make([]string, len(segmentRaws))
	for i, segRaw := range segmentRaws {
		context, fieldErr := validateTrainStatusSegmentFields(segRaw, i)
		if fieldErr != nil {
			return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, fieldErr))
		}
		contexts[i] = context
	}
	resObj, err := trainJSONObject(obj["resources"], what+": resources")
	if err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	hostedRaw, err := trainRequireField(resObj, what+": resources", "hosted", false)
	if err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	hostedObj, err := trainJSONObject(hostedRaw, what+": resources.hosted")
	if err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	for _, field := range []string{"max_concurrent_jobs", "available"} {
		if _, err := trainRequireField(hostedObj, what+": resources.hosted", field, true); err != nil {
			return trainStatusResponse{}, trainWrapDecode(err)
		}
	}
	if err := trainRequireFields(hostedObj, what+": resources.hosted", false, "in_progress", "pending"); err != nil {
		return trainStatusResponse{}, trainWrapDecode(err)
	}
	if brokenRaw, ok := obj["broken"]; ok && !trainJSONNull(brokenRaw) {
		brokenObj, objErr := trainJSONObject(brokenRaw, what+": broken")
		if objErr != nil {
			return trainStatusResponse{}, trainWrapDecode(objErr)
		}
		if err := trainRequireFields(brokenObj, what+": broken", false, "since", "failing", "last_passed"); err != nil {
			return trainStatusResponse{}, trainWrapDecode(err)
		}
		if err := validateTrainFailureChecks(brokenObj["failing"], what+": broken", "failing"); err != nil {
			return trainStatusResponse{}, trainWrapDecode(err)
		}
	}
	if !bytes.Equal(bytes.TrimSpace(obj["paused"]), []byte("false")) {
		pausedObj, objErr := trainJSONObject(obj["paused"], what+": paused")
		if objErr != nil {
			return trainStatusResponse{}, trainWrapDecode(objErr)
		}
		if err := trainRequireFields(pausedObj, what+": paused", false, "since", "reason"); err != nil {
			return trainStatusResponse{}, trainWrapDecode(err)
		}
	}
	var out trainStatusResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: decoding response %s: %w", what, raw, err))
	}
	if strings.TrimSpace(out.Target) == "" {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: target is empty", what))
	}
	if strings.TrimSpace(out.TargetHead) == "" {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: target_head is empty", what))
	}
	if strings.TrimSpace(out.NextBase) == "" {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: next_base is empty", what))
	}
	if out.ObservedAt.IsZero() {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: observed_at is zero", what))
	}
	if out.Resources.Hosted == nil {
		return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: resources.hosted is missing", what))
	}
	for i, seg := range out.Segments {
		context := contexts[i]
		if seg.SegmentID <= 0 {
			return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: segment_id must be positive", what, context))
		}
		for field, value := range map[string]string{
			"kind": seg.Kind, "branch": seg.Branch, "base": seg.Base, "head": seg.Head,
			"state": seg.State, "requested_by": seg.RequestedBy, "blocked_by": seg.BlockedBy,
		} {
			if strings.TrimSpace(value) == "" {
				return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: %s is empty", what, context, field))
			}
		}
		if seg.AcceptedAt.IsZero() {
			return trainStatusResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: accepted_at is zero", what, context))
		}
	}
	return out, nil
}

func decodeTrainSegmentResponse(raw json.RawMessage) (trainSegmentResponse, error) {
	const what = "train.segment response"
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return trainSegmentResponse{}, trainWrapDecode(err)
	}
	context := what
	if idRaw, ok := obj["segment_id"]; ok && !trainJSONNull(idRaw) {
		var id int64
		if json.Unmarshal(idRaw, &id) == nil && id > 0 {
			context = fmt.Sprintf("segment %d", id)
		}
	}
	if err := trainRequireFields(obj, context, false,
		"segment_id", "target", "branch", "base", "head", "tag", "state", "accepted_failure", "failed"); err != nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, err))
	}
	if voidedRaw, ok, fieldErr := trainOptionalField(obj, context, "voided"); fieldErr != nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, fieldErr))
	} else if ok {
		voidedObj, objErr := trainJSONObject(voidedRaw, context+": voided")
		if objErr != nil {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, objErr))
		}
		if err := trainRequireFields(voidedObj, context+": voided", false, "reason", "reason_detail", "at"); err != nil {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, err))
		}
	}
	if landedRaw, ok, fieldErr := trainOptionalField(obj, context, "landed_at"); fieldErr != nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, fieldErr))
	} else if ok {
		var landed time.Time
		if err := json.Unmarshal(landedRaw, &landed); err != nil {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: decoding landed_at: %w", what, context, err))
		}
		if landed.IsZero() {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: landed_at is zero", what, context))
		}
	}
	if failureRaw, ok, fieldErr := trainOptionalField(obj, context, "failure"); fieldErr != nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, fieldErr))
	} else if ok {
		if _, err := decodeTrainFailureEvidence(failureRaw, context+": failure"); err != nil {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %w", what, err))
		}
	}
	var out trainSegmentResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: decoding response %s: %w", what, context, raw, err))
	}
	if out.SegmentID <= 0 {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: segment_id must be positive", what, context))
	}
	for field, value := range map[string]string{
		"target": out.Target, "branch": out.Branch, "base": out.Base, "head": out.Head, "state": out.State,
	} {
		if strings.TrimSpace(value) == "" {
			return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: %s is empty", what, context, field))
		}
	}
	if out.State == "voided" && out.Voided == nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: state is voided but voided is missing", what, context))
	}
	if out.State == "landed" && out.LandedAt == nil {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: state is landed but landed_at is missing", what, context))
	}
	if out.Voided != nil && out.Voided.At.IsZero() {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: voided.at is zero", what, context))
	}
	if out.LandedAt != nil && out.LandedAt.IsZero() {
		return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("%s: %s: landed_at is zero", what, context))
	}
	return out, nil
}

func validateTrainNotifyEventRaw(raw json.RawMessage, index int) (trainNotifyEvent, error) {
	what := fmt.Sprintf("notifications[%d]", index)
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return trainNotifyEvent{}, err
	}
	if numberRaw, ok := obj["number"]; ok && !trainJSONNull(numberRaw) {
		var number int64
		if json.Unmarshal(numberRaw, &number) == nil && number > 0 {
			what = fmt.Sprintf("notification %d", number)
		}
	}
	if err := trainRequireFields(obj, what, false, "number", "at", "event", "text", "recipients"); err != nil {
		return trainNotifyEvent{}, err
	}
	if _, err := trainJSONArray(obj["recipients"], what, "recipients"); err != nil {
		return trainNotifyEvent{}, err
	}
	if projectRaw, ok := obj["project"]; ok && !trainJSONNull(projectRaw) {
		var project string
		if err := json.Unmarshal(projectRaw, &project); err != nil {
			return trainNotifyEvent{}, fmt.Errorf("%s: decoding project: %w", what, err)
		}
	}
	if itemRaw, ok, err := trainOptionalField(obj, what, "item"); err != nil {
		return trainNotifyEvent{}, err
	} else if ok {
		itemObj, err := trainJSONObject(itemRaw, what+": item")
		if err != nil {
			return trainNotifyEvent{}, err
		}
		if _, err := trainRequireField(itemObj, what+": item", "issue", true); err != nil {
			return trainNotifyEvent{}, err
		}
		if err := trainRequireFields(itemObj, what+": item", false, "id", "kind", "title", "status"); err != nil {
			return trainNotifyEvent{}, err
		}
	}
	for _, field := range []string{"anomalies", "closed_anomalies"} {
		if itemsRaw, ok, err := trainOptionalField(obj, what, field); err != nil {
			return trainNotifyEvent{}, err
		} else if ok {
			if _, err := trainJSONArray(itemsRaw, what, field); err != nil {
				return trainNotifyEvent{}, err
			}
		}
	}
	if trainRaw, ok, err := trainOptionalField(obj, what, "train"); err != nil {
		return trainNotifyEvent{}, err
	} else if ok {
		trainObj, err := trainJSONObject(trainRaw, what+": train")
		if err != nil {
			return trainNotifyEvent{}, err
		}
		if err := trainRequireFields(trainObj, what+": train", false, "target", "event_id"); err != nil {
			return trainNotifyEvent{}, err
		}
		if segRaw, ok, err := trainOptionalField(trainObj, what+": train", "segment_id"); err != nil {
			return trainNotifyEvent{}, err
		} else if ok {
			var id int64
			if err := json.Unmarshal(segRaw, &id); err != nil || id <= 0 {
				return trainNotifyEvent{}, fmt.Errorf("%s: train.segment_id must be a positive integer", what)
			}
		}
	}
	if rawDelayed, ok := obj["delayed"]; ok {
		var delayed bool
		if err := json.Unmarshal(rawDelayed, &delayed); err != nil || !delayed {
			return trainNotifyEvent{}, fmt.Errorf("%s: delayed=%s, want only true when present", what, bytes.TrimSpace(rawDelayed))
		}
	}
	var out trainNotifyEvent
	if err := json.Unmarshal(raw, &out); err != nil {
		return trainNotifyEvent{}, fmt.Errorf("%s: decoding notification: %w", what, err)
	}
	if out.Number <= 0 {
		return trainNotifyEvent{}, fmt.Errorf("%s: number must be positive", what)
	}
	if out.At.IsZero() {
		return trainNotifyEvent{}, fmt.Errorf("%s: at is zero", what)
	}
	if strings.TrimSpace(out.Event) == "" {
		return trainNotifyEvent{}, fmt.Errorf("%s: event is empty", what)
	}
	if out.Train != nil {
		if strings.TrimSpace(out.Train.Target) == "" {
			return trainNotifyEvent{}, fmt.Errorf("%s: train.target is empty", what)
		}
		if out.Train.EventID <= 0 {
			return trainNotifyEvent{}, fmt.Errorf("%s: train.event_id must be positive", what)
		}
	}
	return out, nil
}

func decodeTrainNotifyPage(raw json.RawMessage) (trainNotifyPage, error) {
	const what = "notify.events response"
	obj, err := trainJSONObject(raw, what)
	if err != nil {
		return trainNotifyPage{}, trainWrapDecode(err)
	}
	if _, fieldErr := trainRequireField(obj, what, "notifications", false); fieldErr != nil {
		return trainNotifyPage{}, trainWrapDecode(fieldErr)
	}
	rawNotices, err := trainJSONArray(obj["notifications"], what, "notifications")
	if err != nil {
		return trainNotifyPage{}, trainWrapDecode(err)
	}
	var notices []trainNotifyEvent
	for i, noticeRaw := range rawNotices {
		if trainJSONNull(noticeRaw) {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: notification at index %d is null", what, i))
		}
		notice, noticeErr := validateTrainNotifyEventRaw(noticeRaw, i)
		if noticeErr != nil {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: %w", what, noticeErr))
		}
		notices = append(notices, notice)
	}
	if _, err := trainRequireField(obj, what, "wake", false); err != nil {
		return trainNotifyPage{}, trainWrapDecode(err)
	}
	if rawMore, ok := obj["more"]; ok {
		var more bool
		if err := json.Unmarshal(rawMore, &more); err != nil || !more {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: more=%s, want only true when present", what, bytes.TrimSpace(rawMore)))
		}
		if len(notices) == 0 {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: more=true without notifications", what))
		}
	}
	if rawReset, ok := obj["reset"]; ok {
		var reset bool
		if err := json.Unmarshal(rawReset, &reset); err != nil || !reset {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: reset=%s, want only true when present", what, bytes.TrimSpace(rawReset)))
		}
	}
	if rawReport, ok := obj["report_peers_address"]; ok {
		var report bool
		if err := json.Unmarshal(rawReport, &report); err != nil || !report {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: report_peers_address=%s, want only true when present", what, bytes.TrimSpace(rawReport)))
		}
	}
	rawLast, hasLast := obj["last"]
	if hasLast != (len(notices) > 0) {
		return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: has %d notifications and last present=%v", what, len(notices), hasLast))
	}
	var last *int64
	if hasLast {
		if trainJSONNull(rawLast) {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: last field is null", what))
		}
		if unmarshalErr := json.Unmarshal(rawLast, &last); unmarshalErr != nil || last == nil {
			if unmarshalErr != nil {
				return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: decoding last field %s: %w", what, bytes.TrimSpace(rawLast), unmarshalErr))
			}
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: last field is null", what))
		}
		if len(notices) > 0 && *last != notices[len(notices)-1].Number {
			return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: last = %d, want highest returned notification %d", what, *last, notices[len(notices)-1].Number))
		}
	}
	var out trainNotifyPage
	if err := json.Unmarshal(raw, &out); err != nil {
		return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: decoding response %s: %w", what, raw, err))
	}
	if out.Last != nil && *out.Last <= 0 {
		return trainNotifyPage{}, trainWrapDecode(fmt.Errorf("%s: last must be positive, got %d", what, *out.Last))
	}
	return out, nil
}

// ------------------------------------------------------ helper conditions --

func trainStatusObservedAtOrAfterAccepted(status trainStatusResponse, segmentID int64) bool {
	seg, ok := status.segment(segmentID)
	if !ok {
		return false
	}
	return !status.ObservedAt.Before(seg.AcceptedAt)
}

func trainSegmentInState(seg trainSegmentResponse, state string) bool {
	return seg.State == state
}

type trainNotifyFilter struct {
	Project        string
	Event          string
	TrainTarget    string
	TrainEventID   int64
	TrainSegmentID int64
	TextContains   string
}

func (f trainNotifyFilter) matches(event trainNotifyEvent) bool {
	if f.Project != "" && event.Project != f.Project {
		return false
	}
	if f.Event != "" && event.Event != f.Event {
		return false
	}
	if f.TrainTarget != "" && (event.Train == nil || event.Train.Target != f.TrainTarget) {
		return false
	}
	if f.TrainEventID != 0 && (event.Train == nil || event.Train.EventID != f.TrainEventID) {
		return false
	}
	if f.TrainSegmentID != 0 && (event.Train == nil || event.Train.SegmentID == nil || *event.Train.SegmentID != f.TrainSegmentID) {
		return false
	}
	if f.TextContains != "" && !strings.Contains(event.Text, f.TextContains) {
		return false
	}
	return true
}

func (f trainNotifyFilter) describe() string {
	var parts []string
	if f.Project != "" {
		parts = append(parts, fmt.Sprintf("project=%q", f.Project))
	}
	if f.Event != "" {
		parts = append(parts, fmt.Sprintf("event=%q", f.Event))
	}
	if f.TrainTarget != "" {
		parts = append(parts, fmt.Sprintf("train.target=%q", f.TrainTarget))
	}
	if f.TrainEventID != 0 {
		parts = append(parts, fmt.Sprintf("train.event_id=%d", f.TrainEventID))
	}
	if f.TrainSegmentID != 0 {
		parts = append(parts, fmt.Sprintf("train.segment_id=%d", f.TrainSegmentID))
	}
	if f.TextContains != "" {
		parts = append(parts, fmt.Sprintf("text contains %q", f.TextContains))
	}
	if len(parts) == 0 {
		return "any notification"
	}
	return strings.Join(parts, " ")
}

// ---------------------------------------------------------- wait helpers --

// trainToolCall invokes one devflow tool and returns its raw JSON response.
type trainToolCall func(tool string, args map[string]any) (json.RawMessage, error)

//nolint:unused // Part of the shared train wait helper set for scenario migrations.
func fakeSessionTrainToolCall(s *testkit.FakeSession) trainToolCall {
	return func(tool string, args map[string]any) (json.RawMessage, error) {
		if s == nil {
			return nil, errors.New("nil session")
		}
		result := s.CallRaw(tool, args)
		if result.Err != nil {
			return nil, fmt.Errorf("%s: %w", tool, result.Err)
		}
		if result.Status != 200 {
			return nil, fmt.Errorf("%s returned status %d code %q body %s", tool, result.Status, result.Code, string(result.Body))
		}
		return append(json.RawMessage(nil), result.Body...), nil
	}
}

//nolint:unused // Part of the shared train wait helper set for scenario migrations.
func demoTrainToolCall(d evals.Demo) trainToolCall {
	return func(tool string, args map[string]any) (json.RawMessage, error) {
		if d == nil {
			return nil, errors.New("nil demo")
		}
		return d.Tool(tool, args), nil
	}
}

type trainWaitOptions struct {
	Timeout  time.Duration
	Poll     time.Duration
	Progress func()
}

func defaultTrainWaitOptions() trainWaitOptions {
	return trainWaitOptions{Timeout: trainWaitDefaultTimeout, Poll: trainWaitDefaultPoll}
}

func (o trainWaitOptions) normalized() trainWaitOptions {
	if o.Timeout == 0 {
		o.Timeout = trainWaitDefaultTimeout
	}
	if o.Poll == 0 {
		o.Poll = trainWaitDefaultPoll
	}
	return o
}

func trainWaitOptionsForWorld(w *evals.World) trainWaitOptions {
	opts := defaultTrainWaitOptions()
	if w != nil {
		opts.Progress = w.ProgressExternal
	}
	return opts
}

func trainWaitTimeoutError(what string, timeout time.Duration, lastRaw json.RawMessage, lastErr error) error {
	parts := make([]string, 0, 2)
	if lastErr != nil {
		parts = append(parts, fmt.Sprintf("last error: %v", lastErr))
	}
	if len(bytes.TrimSpace(lastRaw)) > 0 {
		parts = append(parts, fmt.Sprintf("last response: %s", bytes.TrimSpace(lastRaw)))
	}
	if len(parts) == 0 {
		parts = append(parts, "no response")
	}
	return fmt.Errorf("evals scenario: timed out after %s waiting for %s: %s", timeout, what, strings.Join(parts, "; "))
}

func callTrainStatus(call trainToolCall, project, target string) (json.RawMessage, error) {
	if call == nil {
		return nil, errors.New("train.status requires a tool caller")
	}
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("train.status requires a target")
	}
	args := map[string]any{"target": target}
	if project != "" {
		args["project"] = project
	}
	return call("train.status", args)
}

func callTrainSegment(call trainToolCall, project string, segmentID int64) (json.RawMessage, error) {
	if call == nil {
		return nil, errors.New("train.segment requires a tool caller")
	}
	if segmentID <= 0 {
		return nil, fmt.Errorf("train.segment requires a positive segment id, got %d", segmentID)
	}
	args := map[string]any{"id": segmentID}
	if project != "" {
		args["project"] = project
	}
	return call("train.segment", args)
}

func readTrainStatus(call trainToolCall, project, target string) (trainStatusResponse, error) {
	raw, err := callTrainStatus(call, project, target)
	if err != nil {
		return trainStatusResponse{}, fmt.Errorf("evals scenario: train.status target %q: %w", target, err)
	}
	status, err := decodeTrainStatusResponse(raw)
	if err != nil {
		return trainStatusResponse{}, fmt.Errorf("evals scenario: train.status target %q: %w", target, err)
	}
	return status, nil
}

func readTrainSegment(call trainToolCall, project string, segmentID int64) (trainSegmentResponse, error) {
	raw, err := callTrainSegment(call, project, segmentID)
	if err != nil {
		return trainSegmentResponse{}, fmt.Errorf("evals scenario: train.segment segment %d: %w", segmentID, err)
	}
	seg, err := decodeTrainSegmentResponse(raw)
	if err != nil {
		return trainSegmentResponse{}, fmt.Errorf("evals scenario: train.segment segment %d: %w", segmentID, err)
	}
	if seg.SegmentID != segmentID {
		return trainSegmentResponse{}, fmt.Errorf("evals scenario: train.segment segment %d: response has segment_id %d", segmentID, seg.SegmentID)
	}
	return seg, nil
}

func waitTrainStatus(call trainToolCall, opts trainWaitOptions, project, target string, match func(trainStatusResponse) bool) (trainStatusResponse, error) {
	if match == nil {
		return trainStatusResponse{}, errors.New("evals scenario: waiting for train.status requires a condition")
	}
	if strings.TrimSpace(target) == "" {
		return trainStatusResponse{}, errors.New("evals scenario: waiting for train.status requires a target")
	}
	opts = opts.normalized()
	what := fmt.Sprintf("train.status target %q", target)
	deadline := time.Now().Add(opts.Timeout)
	var (
		found   trainStatusResponse
		lastRaw json.RawMessage
		lastErr error
	)
	for {
		raw, callErr := callTrainStatus(call, project, target)
		if len(bytes.TrimSpace(raw)) > 0 {
			lastRaw = raw
		}
		if callErr != nil {
			lastErr = callErr
		} else {
			status, decodeErr := decodeTrainStatusResponse(raw)
			if decodeErr != nil {
				return trainStatusResponse{}, fmt.Errorf("evals scenario: waiting for %s: %w", what, decodeErr)
			}
			lastErr = nil
			if match(status) {
				found = status
				break
			}
		}
		if opts.Progress != nil {
			opts.Progress()
		}
		if !time.Now().Before(deadline) {
			return trainStatusResponse{}, trainWaitTimeoutError(what, opts.Timeout, lastRaw, lastErr)
		}
		if opts.Poll > 0 {
			time.Sleep(opts.Poll)
		}
	}
	return found, nil
}

//nolint:unused // Part of the shared train wait helper set for scenario migrations.
func waitTrainSegment(call trainToolCall, opts trainWaitOptions, project string, segmentID int64, match func(trainSegmentResponse) bool) (trainSegmentResponse, error) {
	return waitTrainSegmentFor(call, opts, project, segmentID, fmt.Sprintf("train.segment segment %d", segmentID), match)
}

func waitTrainSegmentFor(call trainToolCall, opts trainWaitOptions, project string, segmentID int64, what string, match func(trainSegmentResponse) bool) (trainSegmentResponse, error) {
	if match == nil {
		return trainSegmentResponse{}, errors.New("evals scenario: waiting for train.segment requires a condition")
	}
	if segmentID <= 0 {
		return trainSegmentResponse{}, fmt.Errorf("evals scenario: waiting for train.segment requires a positive segment id, got %d", segmentID)
	}
	opts = opts.normalized()
	deadline := time.Now().Add(opts.Timeout)
	var (
		found   trainSegmentResponse
		lastRaw json.RawMessage
		lastErr error
	)
	for {
		raw, callErr := callTrainSegment(call, project, segmentID)
		if len(bytes.TrimSpace(raw)) > 0 {
			lastRaw = raw
		}
		if callErr != nil {
			lastErr = callErr
		} else {
			seg, decodeErr := decodeTrainSegmentResponse(raw)
			if decodeErr != nil {
				return trainSegmentResponse{}, fmt.Errorf("evals scenario: waiting for %s: %w", what, decodeErr)
			}
			if seg.SegmentID != segmentID {
				return trainSegmentResponse{}, trainWrapDecode(fmt.Errorf("evals scenario: waiting for %s: response has segment_id %d", what, seg.SegmentID))
			}
			lastErr = nil
			if match(seg) {
				found = seg
				break
			}
		}
		if opts.Progress != nil {
			opts.Progress()
		}
		if !time.Now().Before(deadline) {
			return trainSegmentResponse{}, trainWaitTimeoutError(what, opts.Timeout, lastRaw, lastErr)
		}
		if opts.Poll > 0 {
			time.Sleep(opts.Poll)
		}
	}
	return found, nil
}

func waitTrainSegmentState(call trainToolCall, opts trainWaitOptions, project string, segmentID int64, state string) (trainSegmentResponse, error) {
	if strings.TrimSpace(state) == "" {
		return trainSegmentResponse{}, errors.New("evals scenario: waiting for train.segment state requires a state")
	}
	what := fmt.Sprintf("train.segment segment %d to reach state %q", segmentID, state)
	return waitTrainSegmentFor(call, opts, project, segmentID, what, func(seg trainSegmentResponse) bool {
		return trainSegmentInState(seg, state)
	})
}

func trainNotifyNextAfter(current int64, page trainNotifyPage) int64 {
	if page.Last != nil {
		return *page.Last
	}
	if page.Reset {
		return 0
	}
	return current
}

func waitTrainNotify(call trainToolCall, opts trainWaitOptions, after int64, filter trainNotifyFilter) (trainNotifyEvent, trainNotifyPage, int64, error) {
	return waitTrainNotifyMatch(call, opts, after, "notify.events matching "+filter.describe(), filter.matches)
}

func waitTrainNotifyMatch(call trainToolCall, opts trainWaitOptions, after int64, what string, match func(trainNotifyEvent) bool) (trainNotifyEvent, trainNotifyPage, int64, error) {
	if call == nil {
		return trainNotifyEvent{}, trainNotifyPage{}, 0, errors.New("evals scenario: waiting for notify.events requires a tool caller")
	}
	if match == nil {
		return trainNotifyEvent{}, trainNotifyPage{}, 0, errors.New("evals scenario: waiting for notify.events requires a condition")
	}
	if after < 0 {
		return trainNotifyEvent{}, trainNotifyPage{}, 0, fmt.Errorf("evals scenario: waiting for %s requires a non-negative after, got %d", what, after)
	}
	opts = opts.normalized()
	cursor := after
	deadline := time.Now().Add(opts.Timeout)
	var (
		lastRaw json.RawMessage
		lastErr error
	)
	for {
		args := map[string]any{}
		if cursor > 0 {
			args["after"] = cursor
		}
		raw, callErr := call("notify.events", args)
		if callErr == nil {
			lastRaw = raw
			page, decodeErr := decodeTrainNotifyPage(raw)
			if decodeErr != nil {
				return trainNotifyEvent{}, trainNotifyPage{}, cursor, fmt.Errorf("evals scenario: waiting for %s: %w", what, decodeErr)
			}
			lastErr = nil
			for _, notice := range page.Notifications {
				if match(notice) {
					return notice, page, trainNotifyNextAfter(cursor, page), nil
				}
			}
			next := trainNotifyNextAfter(cursor, page)
			if page.More && next == cursor {
				return trainNotifyEvent{}, trainNotifyPage{}, cursor, fmt.Errorf("evals scenario: waiting for %s: notify.events returned more=true without advancing last from %d", what, cursor)
			}
			cursor = next
			if page.More {
				if !time.Now().Before(deadline) {
					return trainNotifyEvent{}, trainNotifyPage{}, cursor, trainWaitTimeoutError(what, opts.Timeout, lastRaw, lastErr)
				}
				continue
			}
		} else {
			lastErr = callErr
		}
		if opts.Progress != nil {
			opts.Progress()
		}
		if !time.Now().Before(deadline) {
			return trainNotifyEvent{}, trainNotifyPage{}, cursor, trainWaitTimeoutError(what, opts.Timeout, lastRaw, lastErr)
		}
		if opts.Poll > 0 {
			time.Sleep(opts.Poll)
		}
	}
}
