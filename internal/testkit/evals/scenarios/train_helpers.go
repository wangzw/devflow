package scenarios

import (
	"encoding/json"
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
	created  time.Time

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

	mu           sync.Mutex
	started      bool
	queue        []trainOutcome
	pendingSeeds map[string]*trainSegScript
	segments     map[int64]*trainSegScript
	runs         map[int64]fakegithub.WorkflowRun
	cursor       int64
	nextCheckID  int64
	nextSuiteID  int64
	nextRunID    int64
	nextJobID    int64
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
		w:            w,
		project:      evals.DefaultProject,
		target:       "main",
		session:      w.FakeSession("script-train-controller"),
		github:       w.GitHub(),
		pendingSeeds: map[string]*trainSegScript{},
		segments:     map[int64]*trainSegScript{},
		runs:         map[int64]fakegithub.WorkflowRun{},
		nextCheckID:  1000,
		nextSuiteID:  2000,
		nextRunID:    5000,
		nextJobID:    6000,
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
	if c.started {
		return
	}
	c.started = true
	go c.loop()
}

func (c *trainController) loop() {
	errors := 0
	for {
		time.Sleep(landTrainHelperPoll)
		result := c.session.CallRaw("train.events", map[string]any{
			"project": c.project,
			"target":  c.target,
			"since":   strconv.FormatInt(c.cursor, 10),
			"wait":    "0",
		})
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
		c.mu.Lock()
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
			c.segments[event.SegmentID] = &seg
			delete(c.pendingSeeds, key)
			return
		}
		outcome := trainOutcome{Kind: trainLand}
		if len(c.queue) > 0 {
			outcome = c.queue[0]
			c.queue = c.queue[1:]
		}
		if outcome.Kind == "" {
			outcome.Kind = trainLand
		}
		c.segments[event.SegmentID] = &trainSegScript{
			id:      event.SegmentID,
			branch:  event.Branch,
			base:    event.Base,
			head:    event.Head,
			attempt: 1,
			hasOut:  true,
			outcome: outcome,
			due:     time.Now().Add(trainOutcomeDelay(outcome)),
		}
	case "segment_retry_requested":
		seg := c.segments[event.SegmentID]
		if seg == nil || seg.seeded || seg.closed {
			return
		}
		outcome := trainOutcome{Kind: trainLand}
		if len(c.queue) > 0 {
			outcome = c.queue[0]
			c.queue = c.queue[1:]
		}
		if outcome.Kind == "" {
			outcome.Kind = trainLand
		}
		seg.hasRetry = true
		seg.retry = outcome
		seg.retryDue = time.Now().Add(trainOutcomeDelay(outcome))
		seg.retryOK = false
		seg.retryRun = false
	case "run_started":
		if event.Trigger == "retry" {
			if seg := c.segments[event.SegmentID]; seg != nil {
				seg.retryRun = true
			}
		}
	case "segment_voided", "segment_landed":
		if seg := c.segments[event.SegmentID]; seg != nil {
			seg.closed = true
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
	now := time.Now()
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
	switch state {
	case "checking":
		outcome = trainOutcome{Kind: trainChecking}
		waitEvent = "run_started"
	case "failed":
		outcome = trainOutcome{Kind: trainFail, FailedJobs: seed.FailedJobs, FailedTests: seed.FailedTests}
		waitEvent = "segment_failed"
	case "accepted":
		outcome = trainOutcome{Kind: trainChecking}
	default:
		panic(fmt.Sprintf("evals scenario: train seed state %q is not supported by the real train helper", seed.State))
	}
	c.mu.Lock()
	c.startLocked()
	seg := &trainSegScript{
		branch:  seed.Branch,
		base:    seed.Base,
		head:    seed.Head,
		seeded:  true,
		attempt: 1,
		applied: true,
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
		c.waitEvent(submitted.SegmentID, submitted.Cursor, waitEvent)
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
