package evals

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// trainToolsData holds the declarations copied from merge-train's
// internal/train/mcp/tools.json at commit 1f495bb.
//
//go:embed testdata/train-tools.json
var trainToolsData embed.FS

const trainToolsFile = "testdata/train-tools.json"

var trainToolNames = []string{
	"train.status",
	"train.events",
	"train.report",
	"train.submit",
	"train.retry",
	"train.accept",
	"train.cancel",
	"train.config",
}

const (
	trainDefaultDelay   = 2 * time.Second
	trainDefaultTarget  = "main"
	trainMaxReasonBytes = 1024
	trainPageBudget     = 512 * 1024
)

var (
	// ErrNotDescendant reports that base is not an ancestor of head.
	ErrNotDescendant = errors.New("evals: base is not an ancestor of head")
	// ErrMergeCommit reports that base..head contains a merge commit.
	ErrMergeCommit = errors.New("evals: history between base and head contains a merge commit")
)

var trainVoidReasons = map[string]bool{
	"cancelled":      true,
	"superseded":     true,
	"timeout":        true,
	"target_changed": true,
	"urgent_insert":  true,
	"branch_changed": true,
	"target_missing": true,
}

func normalizeTrainVoidReason(reason, fallback string) (string, error) {
	if reason == "" {
		return fallback, nil
	}
	if !trainVoidReasons[reason] {
		return "", fmt.Errorf("evals: train void reason %q is invalid", reason)
	}
	return reason, nil
}

// trainScalar accepts a JSON string, number or boolean and keeps its literal
// text, matching how the merge-train MCP replay binds path and query arguments.
type trainScalar string

func (s *trainScalar) UnmarshalJSON(data []byte) error {
	text, ok := trainScalarLiteral(data)
	if !ok {
		return errors.New("must be a string, number or boolean")
	}
	*s = trainScalar(text)
	return nil
}

func (s trainScalar) String() string { return string(s) }

func trainScalarLiteral(raw []byte) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return "", true
	}
	switch trimmed[0] {
	case '"':
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", false
		}
		return value, true
	case 't', 'f':
		var value bool
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", false
		}
		if value {
			return "true", true
		}
		return "false", true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if !json.Valid(trimmed) {
			return "", false
		}
		return string(trimmed), true
	}
	return "", false
}

// TrainOptions configures a Train double. Zero fields take the documented
// defaults.
type TrainOptions struct {
	// Targets are the allowed target patterns. Nil allows only "main".
	Targets []string
	// DefaultTarget is the target used when a tool or seed omits it. Zero
	// selects the first allowed target.
	DefaultTarget string
	// Heads returns the current remote branch heads. Nil uses an internal map
	// changed by SetHead and by landings.
	Heads func() map[string]string
	// Land is called with the segment branch when a segment lands. Nil only
	// updates the internal target head.
	Land func(branch string)
	// DeleteBranch is called with the segment branch after it lands. When
	// Heads is set, callers must also supply DeleteBranch to remove the branch
	// from their remote heads; nil only removes it from the internal heads.
	DeleteBranch func(branch string)
	// ValidateLinear checks that base is an ancestor of head and that
	// base..head contains no merge commits. Return ErrNotDescendant or
	// ErrMergeCommit to choose the conflict title, or another error when the
	// history cannot be checked. Nil accepts every range.
	ValidateLinear func(base, head string) error
	// DefaultDelay is how long a submission result takes when Outcome.After is
	// zero. Zero selects two seconds.
	DefaultDelay time.Duration
	// Now returns the current time. Nil selects time.Now.
	Now func() time.Time
}

// TrainOutcomeKind is the result of a submitted or retried segment's checks.
type TrainOutcomeKind string

// Train outcome kinds.
const (
	// TrainLand passes the checks and lands the segment.
	TrainLand TrainOutcomeKind = "land"
	// TrainFail fails the checks with the given failed jobs and tests.
	TrainFail TrainOutcomeKind = "fail"
	// TrainVoid voids the segment and later open segments with Reason.
	TrainVoid TrainOutcomeKind = "void"
	// TrainChecking leaves the segment checking until further notice.
	TrainChecking TrainOutcomeKind = "checking"
)

// TrainOutcome is one scripted result in the order submissions and retries
// consume them.
type TrainOutcome struct {
	// Kind selects the result; empty means TrainLand.
	Kind TrainOutcomeKind
	// After delays the result; zero selects TrainOptions.DefaultDelay.
	After time.Duration
	// FailedJobs and FailedTests describe TrainFail evidence.
	FailedJobs  []string
	FailedTests []string
	// CommitStatusOnly marks a failure that retry cannot rerun.
	CommitStatusOnly bool
	// Reason, ReasonDetail and By describe TrainVoid. Reason must be one of
	// the report void reasons (cancelled, superseded, timeout, target_changed,
	// urgent_insert, branch_changed, target_missing) or empty for timeout.
	Reason       string
	ReasonDetail string
	By           string
}

// TrainSeed describes a segment placed before the session starts.
type TrainSeed struct {
	// Target and Branch identify the target and segment branch; Target zero
	// selects TrainOptions.DefaultTarget.
	Target, Branch string
	// Base and Head are the segment base and head commits.
	Base, Head string
	// Tag and RequestedBy copy the submit fields; Kind is "segment" (default)
	// or "urgent".
	Tag, RequestedBy string
	Kind             string
	// State is accepted (default), checking, passed, failed, landed or voided.
	State string
	// AcceptedAt is when the segment was accepted; zero uses now.
	AcceptedAt time.Time
	// FailedJobs and FailedTests describe a failed seed.
	FailedJobs  []string
	FailedTests []string
	// Reason and ReasonDetail describe an urgent seed or a voided seed. A
	// voided seed's Reason must be a report void reason or empty for
	// cancelled.
	Reason       string
	ReasonDetail string
	// LandedAt and VoidedAt set the end time of a landed or voided seed; zero
	// uses AcceptedAt.
	LandedAt, VoidedAt time.Time
}

// Train is a local merge-train MCP server double. Create one with NewTrain and
// close it with Close. All methods are safe for concurrent use.
type Train struct {
	opts TrainOptions

	mu              sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	closed          bool
	landMu          sync.Mutex
	heads           map[string]string
	knownHeads      map[string]string
	lastPassedHeads map[string]string
	targets         map[string]*trainTarget
	nextSegID       int64
	queue           []TrainOutcome
	actions         []Action

	httpServer *http.Server
	url        string
}

type trainTarget struct {
	name         string
	events       []trainEvent
	cursor       int64
	segments     []*trainSegment
	broken       *trainBrokenState
	breakages    []trainBreakageRecord
	runs         []trainRunRecord
	lastLanded   string
	lastLandedID int64
	nextRunID    int64
	eventCh      chan struct{}
}

type trainSegment struct {
	id             int64
	target         string
	kind           string
	branch         string
	base           string
	head           string
	tag            string
	requestedBy    string
	state          string
	acceptedAt     time.Time
	landedAt       time.Time
	voidedAt       time.Time
	endedAt        time.Time
	voidReason     string
	voidReasonText string
	failure        *trainFailureEvidence
	failedAt       time.Time
	runID          int64
	runAttempts    int
	runStartedAt   time.Time
	runEndedAt     time.Time
	generation     uint64
	landing        bool
	landReady      bool
	retries        int
	firstPass      bool
	deferOutcome   *TrainOutcome
	deferTrigger   string
}

func (s *trainSegment) isOpen() bool {
	switch s.state {
	case "accepted", "checking", "passed", "failed":
		return true
	default:
		return false
	}
}

type trainBrokenState struct {
	since      time.Time
	failing    []trainFailureCheck
	lastPassed string
	fixedBy    *trainFixedBy
}

type trainBreakageRecord struct {
	since    time.Time
	closedAt *time.Time
	failing  []trainFailureCheck
}

type trainRunRecord struct {
	segmentID int64
	runID     int64
	startedAt time.Time
	endedAt   time.Time
	verdict   string
}

type trainToolDeclaration struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Annotations struct {
		DestructiveHint *bool `json:"destructiveHint"`
		IdempotentHint  bool  `json:"idempotentHint"`
		ReadOnlyHint    bool  `json:"readOnlyHint"`
	} `json:"annotations"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

type trainToolsDocument struct {
	Tools []trainToolDeclaration `json:"tools"`
}

func loadTrainToolDeclarations() ([]trainToolDeclaration, error) {
	data, err := trainToolsData.ReadFile(trainToolsFile)
	if err != nil {
		return nil, fmt.Errorf("evals: reading train tools: %w", err)
	}
	var doc trainToolsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("evals: decoding train tools: %w", err)
	}
	if len(doc.Tools) != len(trainToolNames) {
		return nil, fmt.Errorf("evals: train tools: got %d declarations, want %d", len(doc.Tools), len(trainToolNames))
	}
	for i, name := range trainToolNames {
		if doc.Tools[i].Name != name {
			return nil, fmt.Errorf("evals: train tools: declaration %d is %q, want %q", i, doc.Tools[i].Name, name)
		}
		if len(doc.Tools[i].InputSchema) == 0 || len(doc.Tools[i].OutputSchema) == 0 {
			return nil, fmt.Errorf("evals: train tool %s lacks a schema", name)
		}
	}
	return doc.Tools, nil
}

// NewTrain starts a merge-train MCP double on a local port. It returns an
// error when the declarations cannot be read or the listener fails.
func NewTrain(opts *TrainOptions) (*Train, error) {
	decls, err := loadTrainToolDeclarations()
	if err != nil {
		return nil, err
	}
	var o TrainOptions
	if opts != nil {
		o = *opts
	}
	if len(o.Targets) == 0 {
		o.Targets = []string{trainDefaultTarget}
	}
	o.Targets = slices.Clone(o.Targets)
	if o.DefaultTarget == "" {
		o.DefaultTarget = trainDefaultTarget
		if len(o.Targets) > 0 {
			o.DefaultTarget = o.Targets[0]
		}
	}
	if o.DefaultDelay <= 0 {
		o.DefaultDelay = trainDefaultDelay
	}
	if o.Now == nil {
		o.Now = time.Now
	}

	ctx, cancel := context.WithCancel(context.Background())
	t := &Train{
		opts:    o,
		ctx:     ctx,
		cancel:  cancel,
		targets: make(map[string]*trainTarget),
	}
	if o.Heads == nil {
		t.heads = make(map[string]string)
	}

	handlers := map[string]trainToolFunc{
		"train.status": t.handleStatus,
		"train.events": t.handleEvents,
		"train.report": t.handleReport,
		"train.submit": t.handleSubmit,
		"train.retry":  t.handleRetry,
		"train.accept": t.handleAccept,
		"train.cancel": t.handleCancel,
		"train.config": t.handleConfig,
	}

	mcpServer := mcpsdk.NewServer(
		&mcpsdk.Implementation{Name: "merge-train", Version: "0.2.0+dev-1f495bb"},
		&mcpsdk.ServerOptions{
			Capabilities: &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{}},
		},
	)
	for _, decl := range decls {
		fn, ok := handlers[decl.Name]
		if !ok {
			cancel()
			return nil, fmt.Errorf("evals: no handler for train tool %s", decl.Name)
		}
		tool := &mcpsdk.Tool{
			Name:        decl.Name,
			Title:       decl.Title,
			Description: decl.Description,
			Annotations: &mcpsdk.ToolAnnotations{
				DestructiveHint: decl.Annotations.DestructiveHint,
				IdempotentHint:  decl.Annotations.IdempotentHint,
				ReadOnlyHint:    decl.Annotations.ReadOnlyHint,
			},
			InputSchema:  json.RawMessage(bytes.Clone(decl.InputSchema)),
			OutputSchema: json.RawMessage(bytes.Clone(decl.OutputSchema)),
		}
		mcpServer.AddTool(tool, t.wrapToolHandler(decl.Name, fn))
	}

	streamable := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return mcpServer },
		&mcpsdk.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
		},
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		streamable.ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		return nil, fmt.Errorf("evals: listening for merge-train double: %w", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	t.httpServer = srv
	t.url = "http://" + ln.Addr().String() + "/mcp"
	go func() {
		_ = srv.Serve(ln)
	}()
	return t, nil
}

// URL returns the MCP endpoint of the double.
func (t *Train) URL() string { return t.url }

// Close stops the MCP server and cancels pending scripted outcomes.
func (t *Train) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()
	t.cancel()
	if t.httpServer != nil {
		if err := t.httpServer.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	return nil
}

// Actions returns the tool calls received so far, with request times and raw
// arguments and results.
func (t *Train) Actions() []Action {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cloneActions(t.actions)
}

// SetHead sets a remote branch head when TrainOptions.Heads is nil.
func (t *Train) SetHead(branch, head string) {
	t.mu.Lock()
	if t.heads == nil {
		t.heads = make(map[string]string)
	}
	t.heads[branch] = head
	t.observeHeadLocked(branch, head)
	t.mu.Unlock()
}

// Queue appends scripted check results in the order submissions and retries
// consume them. With an empty queue every result defaults to landing after
// TrainOptions.DefaultDelay. It panics when a TrainVoid outcome has an
// invalid Reason.
func (t *Train) Queue(outcomes ...TrainOutcome) {
	normalized := make([]TrainOutcome, 0, len(outcomes))
	for _, outcome := range outcomes {
		cloned := cloneTrainOutcome(outcome)
		if cloned.Kind == TrainVoid {
			reason, err := normalizeTrainVoidReason(cloned.Reason, "timeout")
			if err != nil {
				panic(err.Error())
			}
			cloned.Reason = reason
		}
		normalized = append(normalized, cloned)
	}
	t.mu.Lock()
	t.queue = append(t.queue, normalized...)
	t.mu.Unlock()
}

func cloneTrainOutcome(o TrainOutcome) TrainOutcome {
	o.FailedJobs = slices.Clone(o.FailedJobs)
	o.FailedTests = slices.Clone(o.FailedTests)
	return o
}

// Seed places a segment and the events matching its state before the session
// starts. It returns the new segment identifier, or an error when the double is
// closed or the branch, head, kind or state is invalid.
func (t *Train) Seed(seed TrainSeed) (int64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, errors.New("evals: train double is closed")
	}
	if seed.Target == "" {
		seed.Target = t.opts.DefaultTarget
	}
	if seed.Branch == "" || seed.Head == "" {
		return 0, errors.New("evals: train seed requires branch and head")
	}
	kind := seed.Kind
	if kind == "" {
		kind = "segment"
	}
	if kind != "segment" && kind != "urgent" {
		return 0, fmt.Errorf("evals: train seed kind %q is invalid", seed.Kind)
	}
	state := seed.State
	if state == "" {
		state = "accepted"
	}
	switch state {
	case "accepted", "checking", "passed", "failed", "landed", "voided":
	default:
		return 0, fmt.Errorf("evals: train seed state %q is invalid", seed.State)
	}
	voidReason := ""
	if state == "voided" {
		reason, err := normalizeTrainVoidReason(seed.Reason, "cancelled")
		if err != nil {
			return 0, err
		}
		voidReason = reason
	}
	now := t.now().UTC()
	acceptedAt := seed.AcceptedAt.UTC()
	if seed.AcceptedAt.IsZero() {
		acceptedAt = now
	}
	tg := t.ensureTargetLocked(seed.Target)
	t.nextSegID++
	id := t.nextSegID
	seg := &trainSegment{
		id:          id,
		target:      seed.Target,
		kind:        kind,
		branch:      seed.Branch,
		base:        seed.Base,
		head:        seed.Head,
		tag:         seed.Tag,
		requestedBy: seed.RequestedBy,
		state:       "accepted",
		acceptedAt:  acceptedAt,
		generation:  1,
	}
	tg.segments = append(tg.segments, seg)
	t.appendEventLocked(tg, trainEvent{
		Type:        "segment_accepted",
		At:          acceptedAt,
		SegmentID:   id,
		Kind:        kind,
		Branch:      seed.Branch,
		Base:        seed.Base,
		Head:        seed.Head,
		Tag:         seed.Tag,
		RequestedBy: seed.RequestedBy,
		Reason:      seed.Reason,
	})

	if state == "checking" {
		tg.nextRunID++
		seg.runID = tg.nextRunID
		seg.runAttempts = 1
		seg.runStartedAt = acceptedAt
		seg.state = "checking"
		t.appendEventLocked(tg, trainEvent{
			Type: "run_started", At: acceptedAt, SegmentID: id, RunID: seg.runID,
			RunURL: trainRunURL(seg.runID), Trigger: "initial", StartedAt: acceptedAt,
		})
	}
	if state == "passed" || state == "failed" || state == "landed" {
		tg.nextRunID++
		seg.runID = tg.nextRunID
		seg.runAttempts = 1
		seg.runStartedAt = acceptedAt
		t.appendEventLocked(tg, trainEvent{
			Type: "run_started", At: acceptedAt, SegmentID: id, RunID: seg.runID,
			RunURL: trainRunURL(seg.runID), Trigger: "initial", StartedAt: acceptedAt,
		})
		if state == "failed" {
			seg.state = "failed"
			seg.failedAt = acceptedAt
			seg.failure = buildTrainFailureEvidence(TrainOutcome{
				Kind: "fail", FailedJobs: seed.FailedJobs, FailedTests: seed.FailedTests,
			}, seg.runID, 1)
			verdict, conclusion := "failed", "failure"
			tg.runs = append(tg.runs, trainRunRecord{segmentID: id, runID: seg.runID, startedAt: acceptedAt, endedAt: acceptedAt, verdict: "failed"})
			t.appendEventLocked(tg, trainEvent{
				Type: "run_finished", At: acceptedAt, SegmentID: id, RunID: seg.runID,
				RunURL: trainRunURL(seg.runID), Verdict: verdict, Conclusion: conclusion,
				StartedAt: acceptedAt, EndedAt: acceptedAt,
				FailedJobs: nonNilStrings(seed.FailedJobs), FailedTests: nonNilStrings(seed.FailedTests),
			})
			t.appendEventLocked(tg, trainEvent{
				Type: "segment_failed", At: acceptedAt, SegmentID: id,
				RunIDs: []int64{seg.runID}, Failure: seg.failure,
			})
		} else {
			tg.runs = append(tg.runs, trainRunRecord{segmentID: id, runID: seg.runID, startedAt: acceptedAt, endedAt: acceptedAt, verdict: "passed"})
			t.appendEventLocked(tg, trainEvent{
				Type: "run_finished", At: acceptedAt, SegmentID: id, RunID: seg.runID,
				RunURL: trainRunURL(seg.runID), Verdict: "passed", Conclusion: "success",
				StartedAt: acceptedAt, EndedAt: acceptedAt,
				FailedJobs: []string{}, FailedTests: []string{},
			})
			t.appendEventLocked(tg, trainEvent{
				Type: "segment_passed", At: acceptedAt, SegmentID: id,
				RunIDs: []int64{seg.runID}, AcceptedFailure: false, Reason: "",
			})
			if state == "passed" {
				seg.state = "passed"
				seg.firstPass = true
				seg.landReady = true
			} else {
				seg.state = "landed"
				seg.firstPass = true
				landedAt := seed.LandedAt.UTC()
				if seed.LandedAt.IsZero() {
					landedAt = acceptedAt
				}
				seg.landedAt = landedAt
				seg.endedAt = landedAt
				tg.lastLanded = seg.head
				tg.lastLandedID = id
				duration := int64(landedAt.Sub(acceptedAt) / time.Second)
				if duration < 0 {
					duration = 0
				}
				t.appendEventLocked(tg, trainEvent{
					Type: "segment_landed", At: landedAt, SegmentID: id,
					Base: seg.base, Head: seg.head, LandedAt: landedAt, DurationSeconds: duration,
				})
			}
		}
	}
	if state == "voided" {
		voidedAt := seed.VoidedAt.UTC()
		if seed.VoidedAt.IsZero() {
			voidedAt = acceptedAt
		}
		seg.state = "voided"
		seg.voidedAt = voidedAt
		seg.endedAt = voidedAt
		t.appendEventLocked(tg, trainEvent{
			Type: "segment_voided", At: voidedAt, SegmentID: id,
			Branch: seg.branch, Head: seg.head, Reason: voidReason,
			ReasonDetail: seed.ReasonDetail, By: "system", NextBase: seg.base,
		})
	}
	return id, nil
}

// SetBroken marks target as broken, rejecting normal submissions and retries
// while urgent submissions remain accepted.
func (t *Train) SetBroken(target string, failing []string) {
	if target == "" {
		target = t.opts.DefaultTarget
	}
	heads := t.snapshotHeads()
	t.mu.Lock()
	defer t.mu.Unlock()
	tg := t.ensureTargetLocked(target)
	now := t.now().UTC()
	checks := trainFailureChecks(failing)
	t.observeHeadLocked(target, heads[target])
	if tg.broken != nil {
		tg.broken.failing = checks
		return
	}
	lastPassed := t.lastPassedHeadLocked(target)
	tg.broken = &trainBrokenState{
		since:      now,
		failing:    checks,
		lastPassed: lastPassed,
	}
	t.appendEventLocked(tg, trainEvent{
		Type: "target_breakage_opened", At: now, Since: now,
		Failing: checks, LastPassed: lastPassed,
	})
}

// ClearBroken closes the breakage of target when one is open.
func (t *Train) ClearBroken(target string) {
	if target == "" {
		target = t.opts.DefaultTarget
	}
	heads := t.snapshotHeads()
	t.mu.Lock()
	tg := t.targets[target]
	if tg == nil || tg.broken == nil {
		t.mu.Unlock()
		return
	}
	now := t.now().UTC()
	t.observeHeadLocked(target, heads[target])
	closed := now
	tg.breakages = append(tg.breakages, trainBreakageRecord{
		since:    tg.broken.since,
		closedAt: &closed,
		failing:  slices.Clone(tg.broken.failing),
	})
	broken := tg.broken
	tg.broken = nil
	var fixedBy *trainFixedBy
	if broken.fixedBy != nil {
		copied := *broken.fixedBy
		fixedBy = &copied
	}
	t.markHeadPassedLocked(target, heads[target])
	t.appendEventLocked(tg, trainEvent{
		Type: "target_breakage_closed", At: now, Since: broken.since,
		ClosedAt: now, FixedBy: fixedBy,
	})
	type deferred struct {
		target     string
		id         int64
		generation uint64
		outcome    TrainOutcome
		trigger    string
	}
	var pending []deferred
	for _, seg := range tg.segments {
		if seg.deferOutcome == nil || !seg.isOpen() {
			continue
		}
		pending = append(pending, deferred{
			target:     target,
			id:         seg.id,
			generation: seg.generation,
			outcome:    cloneTrainOutcome(*seg.deferOutcome),
			trigger:    seg.deferTrigger,
		})
		seg.deferOutcome = nil
		seg.deferTrigger = ""
	}
	t.mu.Unlock()

	for _, item := range pending {
		t.applyOutcome(item.target, item.id, item.generation, item.outcome, item.trigger)
	}
	t.tryLandNext(target)
}

// CancelSegment voids segment id and every later open segment of its target,
// recording reason as the cancellation detail. It does not record a tool-call
// action and returns an error when the segment does not exist or is not open.
func (t *Train) CancelSegment(id int64, requestedBy, reason string) error {
	heads := t.snapshotHeads()
	t.mu.Lock()
	defer t.mu.Unlock()
	tg, seg := t.findSegmentLocked(id)
	if seg == nil {
		return errors.New("evals: train segment not found")
	}
	if !seg.isOpen() || seg.state == "landed" || seg.state == "voided" {
		return errors.New("evals: train segment is not open")
	}
	now := t.now().UTC()
	nextBase := t.previousOpenHeadLocked(tg, id, heads[tg.name])
	t.voidFromLocked(tg, id, "cancelled", "superseded", reason, requestedBy, nextBase, now)
	return nil
}

// VoidSegment voids segment id and every later open segment of its target
// with reason, as a failure timeout does. Reason must be a report void reason
// or empty for timeout. It does not record a tool-call action and returns an
// error when reason is invalid, or the segment does not exist or is not open.
func (t *Train) VoidSegment(id int64, reason, detail, by string) error {
	normalized, err := normalizeTrainVoidReason(reason, "timeout")
	if err != nil {
		return err
	}
	reason = normalized
	heads := t.snapshotHeads()
	t.mu.Lock()
	defer t.mu.Unlock()
	tg, seg := t.findSegmentLocked(id)
	if seg == nil {
		return errors.New("evals: train segment not found")
	}
	if !seg.isOpen() || seg.state == "landed" || seg.state == "voided" {
		return errors.New("evals: train segment is not open")
	}
	if by == "" {
		by = "system"
	}
	now := t.now().UTC()
	nextBase := t.previousOpenHeadLocked(tg, id, heads[tg.name])
	t.voidFromLocked(tg, id, reason, reason, detail, by, nextBase, now)
	return nil
}

func (t *Train) now() time.Time { return t.opts.Now() }

func (t *Train) snapshotHeads() map[string]string {
	if t.opts.Heads != nil {
		return maps.Clone(t.opts.Heads())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return maps.Clone(t.heads)
}

func (t *Train) ensureTargetLocked(name string) *trainTarget {
	tg := t.targets[name]
	if tg == nil {
		tg = &trainTarget{
			name:    name,
			eventCh: make(chan struct{}),
			runs:    []trainRunRecord{},
		}
		t.targets[name] = tg
	}
	return tg
}

func (t *Train) observeHeadLocked(branch, head string) {
	if branch == "" || head == "" {
		return
	}
	if t.knownHeads == nil {
		t.knownHeads = map[string]string{}
	}
	if old := t.knownHeads[branch]; old != "" && old != head {
		if t.lastPassedHeads == nil {
			t.lastPassedHeads = map[string]string{}
		}
		t.lastPassedHeads[branch] = old
	}
	t.knownHeads[branch] = head
}

func (t *Train) markHeadPassedLocked(branch, head string) {
	if branch == "" || head == "" {
		return
	}
	if t.knownHeads == nil {
		t.knownHeads = map[string]string{}
	}
	if t.lastPassedHeads == nil {
		t.lastPassedHeads = map[string]string{}
	}
	t.knownHeads[branch] = head
	t.lastPassedHeads[branch] = head
}

func (t *Train) lastPassedHeadLocked(branch string) string {
	if t.lastPassedHeads == nil {
		return ""
	}
	return t.lastPassedHeads[branch]
}

func (t *Train) findSegmentLocked(id int64) (*trainTarget, *trainSegment) {
	for _, tg := range t.targets {
		for _, seg := range tg.segments {
			if seg.id == id {
				return tg, seg
			}
		}
	}
	return nil, nil
}

func (t *Train) targetAllowed(target string) bool {
	for _, pattern := range t.opts.Targets {
		if pattern == "*" || pattern == target {
			return true
		}
		if ok, err := path.Match(pattern, target); err == nil && ok {
			return true
		}
	}
	return false
}

func (t *Train) allowedTargetProblem(target string) *trainProblem {
	if target == "" {
		return newTrainInvalidArgument("target is required", nil)
	}
	if !t.targetAllowed(target) {
		return newTrainInvalidArgument("target is not allowed", map[string]any{
			"target":          target,
			"allowed_targets": slices.Clone(t.opts.Targets),
		})
	}
	return nil
}

func (t *Train) targetNotFoundProblem(target string) *trainProblem {
	return newTrainNotFound("target not found", "target branch "+target+" does not exist")
}

func (t *Train) targetHeadLocked(tg *trainTarget, heads map[string]string) string {
	if head := heads[tg.name]; head != "" {
		return head
	}
	return tg.lastLanded
}

func (tg *trainTarget) openSegments() []*trainSegment {
	var open []*trainSegment
	for _, seg := range tg.segments {
		if seg.isOpen() {
			open = append(open, seg)
		}
	}
	return open
}

func (t *Train) nextBaseLocked(tg *trainTarget, targetHead string) string {
	open := tg.openSegments()
	if len(open) > 0 {
		return open[len(open)-1].head
	}
	if targetHead != "" {
		return targetHead
	}
	return tg.lastLanded
}

func (t *Train) previousOpenHeadLocked(tg *trainTarget, id int64, targetHead string) string {
	var previous *trainSegment
	for _, seg := range tg.segments {
		if seg.id >= id {
			break
		}
		if seg.isOpen() && (previous == nil || seg.id > previous.id) {
			previous = seg
		}
	}
	if previous != nil {
		return previous.head
	}
	if targetHead != "" {
		return targetHead
	}
	return tg.lastLanded
}

func (t *Train) appendEventLocked(tg *trainTarget, ev trainEvent) int64 {
	tg.cursor++
	ev.ID = tg.cursor
	ev.Target = tg.name
	if ev.At.IsZero() {
		ev.At = t.now().UTC()
	} else {
		ev.At = ev.At.UTC()
	}
	tg.events = append(tg.events, ev)
	close(tg.eventCh)
	tg.eventCh = make(chan struct{})
	return ev.ID
}

func (t *Train) popOutcomeLocked() TrainOutcome {
	if len(t.queue) == 0 {
		return TrainOutcome{Kind: TrainLand}
	}
	outcome := t.queue[0]
	t.queue = t.queue[1:]
	switch outcome.Kind {
	case TrainLand, TrainFail, TrainVoid, TrainChecking:
	default:
		outcome.Kind = TrainLand
	}
	return outcome
}

func (t *Train) outcomeDelay(outcome TrainOutcome) time.Duration {
	if outcome.After > 0 {
		return outcome.After
	}
	return t.opts.DefaultDelay
}

func (t *Train) scheduleLocked(delay time.Duration, fn func()) {
	if t.closed {
		return
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			if t.ctx.Err() == nil {
				fn()
			}
		case <-t.ctx.Done():
		}
	}()
}

func (t *Train) recordAction(name string, args, result []byte, ok bool, start, end time.Time) {
	t.mu.Lock()
	t.actions = append(t.actions, Action{
		Seq:    len(t.actions),
		Start:  start,
		End:    end,
		Kind:   KindTrain,
		Name:   name,
		Args:   cloneRaw(args),
		Result: cloneRaw(result),
		OK:     ok,
	})
	t.mu.Unlock()
}

type trainToolFunc func(ctx context.Context, args json.RawMessage) (any, *trainProblem)

func (t *Train) wrapToolHandler(name string, fn trainToolFunc) mcpsdk.ToolHandler {
	return func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		start := t.now()
		var args json.RawMessage
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
			args = bytes.Clone(req.Params.Arguments)
		}
		result, prob := fn(ctx, args)
		if prob == nil {
			body, err := json.Marshal(result)
			if err != nil {
				prob = newTrainProblem("internal", http.StatusInternalServerError, "Internal Server Error", err.Error(), nil)
			} else {
				t.recordAction(name, args, body, true, start, t.now())
				var structured any
				_ = json.Unmarshal(body, &structured)
				return &mcpsdk.CallToolResult{
					Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: string(body)}},
					StructuredContent: structured,
				}, nil
			}
		}
		body := prob.encode()
		t.recordAction(name, args, body, false, start, t.now())
		return &mcpsdk.CallToolResult{
			IsError: true,
			Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(body)}},
		}, nil
	}
}

func decodeTrainInput(raw json.RawMessage, dst any) *trainProblem {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return newTrainInvalidArgument("invalid arguments: "+err.Error(), nil)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return newTrainInvalidArgument("invalid arguments: trailing data", nil)
	}
	return nil
}

func requireTrainField(name, value string) *trainProblem {
	if value == "" {
		return newTrainInvalidArgument(name+" is required", nil)
	}
	return nil
}

func (t *Train) handleConfig(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input struct{}
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	t.mu.Lock()
	targetNames := make([]string, 0, len(t.targets))
	for name := range t.targets {
		targetNames = append(targetNames, name)
	}
	t.mu.Unlock()
	slices.Sort(targetNames)
	targets := make([]map[string]any, 0, len(t.opts.Targets)+len(targetNames))
	seen := make(map[string]bool, len(t.opts.Targets))
	for _, name := range t.opts.Targets {
		seen[name] = true
		targets = append(targets, map[string]any{"name": name, "source": "configured"})
	}
	for _, name := range targetNames {
		if !seen[name] {
			targets = append(targets, map[string]any{"name": name, "source": "implicit"})
		}
	}
	return map[string]any{
		"default_target":      t.opts.DefaultTarget,
		"allowed_targets":     slices.Clone(t.opts.Targets),
		"max_targets":         100,
		"targets":             targets,
		"train_capacity":      20,
		"poll_interval":       "5s",
		"failure_timeout":     "30m",
		"max_concurrent_jobs": nil,
		"self_hosted_labels":  []string{},
		"history_retention":   "720h",
		"event_retention":     "168h",
		"cleanup_interval":    "1h",
	}, nil
}

type trainStatusInput struct {
	Target trainScalar `json:"target"`
}

func (t *Train) handleStatus(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainStatusInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	target := input.Target.String()
	if prob := t.allowedTargetProblem(target); prob != nil {
		return nil, prob
	}
	heads := t.snapshotHeads()
	targetHead, ok := heads[target]
	if !ok || targetHead == "" {
		return nil, t.targetNotFoundProblem(target)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tg := t.ensureTargetLocked(target)
	t.observeHeadLocked(target, targetHead)
	now := t.now().UTC()
	segments := tg.openSegments()
	statuses := make([]trainSegmentStatus, 0, len(segments))
	for i, seg := range segments {
		statuses = append(statuses, trainSegmentStatus{
			SegmentID:     seg.id,
			Kind:          seg.kind,
			Branch:        seg.branch,
			Base:          seg.base,
			Head:          seg.head,
			State:         seg.state,
			CheckPR:       nil,
			Tag:           seg.tag,
			RequestedBy:   seg.requestedBy,
			AcceptedAt:    seg.acceptedAt,
			BlockedBy:     t.blockedByLocked(tg, seg, i),
			BlockedDetail: nil,
			Failure:       t.segmentFailureLocked(seg),
		})
	}
	var broken *trainBreakageStatus
	if tg.broken != nil {
		broken = &trainBreakageStatus{
			Since:      tg.broken.since,
			Failing:    nonNilFailureChecks(tg.broken.failing),
			LastPassed: tg.broken.lastPassed,
		}
	}
	return trainStatusResponse{
		Target:     target,
		TargetHead: targetHead,
		NextBase:   t.nextBaseLocked(tg, targetHead),
		Segments:   statuses,
		Resources:  map[string]any{},
		Broken:     broken,
		Paused:     false,
		ObservedAt: now,
		Cursor:     tg.cursor,
	}, nil
}

func (t *Train) blockedByLocked(tg *trainTarget, seg *trainSegment, index int) string {
	switch seg.state {
	case "failed":
		return "failure_pending"
	case "accepted":
		if tg.broken != nil && seg.kind != "urgent" {
			return "breakage"
		}
		return "none"
	case "checking":
		return "waiting_for_check"
	case "passed":
		if tg.broken != nil && seg.kind != "urgent" {
			return "breakage"
		}
		if index > 0 {
			return "predecessor_not_landed"
		}
		return "none"
	default:
		return "none"
	}
}

func (t *Train) segmentFailureLocked(seg *trainSegment) *trainFailureEvidence {
	if seg.state != "failed" || seg.failure == nil {
		return nil
	}
	return seg.failure
}

type trainEventsInput struct {
	Target trainScalar `json:"target"`
	Since  trainScalar `json:"since"`
	Until  trainScalar `json:"until"`
	Wait   trainScalar `json:"wait"`
	Limit  trainScalar `json:"limit"`
}

func (t *Train) handleEvents(ctx context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainEventsInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	target := input.Target.String()
	if prob := t.allowedTargetProblem(target); prob != nil {
		return nil, prob
	}
	heads := t.snapshotHeads()
	if head := heads[target]; head == "" {
		return nil, t.targetNotFoundProblem(target)
	}
	t.mu.Lock()
	tg := t.ensureTargetLocked(target)
	t.observeHeadLocked(target, heads[target])
	latest := tg.cursor
	since := latest
	if input.Since != "" {
		parsed, err := strconv.ParseInt(input.Since.String(), 10, 64)
		if err != nil {
			t.mu.Unlock()
			return nil, newTrainInvalidArgument("since must be an integer cursor", map[string]any{"latest_cursor": latest})
		}
		if parsed < 0 || parsed > latest {
			t.mu.Unlock()
			return nil, newTrainInvalidArgument("since is outside the cursor range", map[string]any{"latest_cursor": latest})
		}
		since = parsed
	}
	var wait time.Duration
	if input.Wait != "" {
		seconds, err := strconv.Atoi(input.Wait.String())
		if err != nil || seconds < 0 || seconds > 30 {
			t.mu.Unlock()
			return nil, newTrainInvalidArgument("wait must be an integer between 0 and 30 seconds", nil)
		}
		wait = time.Duration(seconds) * time.Second
	}
	limit := 200
	if input.Limit != "" {
		parsed, err := strconv.Atoi(input.Limit.String())
		if err != nil || parsed < 1 || parsed > 1000 {
			t.mu.Unlock()
			return nil, newTrainInvalidArgument("limit must be an integer between 1 and 1000", nil)
		}
		limit = parsed
	}
	untilProvided := false
	var until int64
	if input.Until != "" {
		parsed, err := strconv.ParseInt(input.Until.String(), 10, 64)
		if err != nil || parsed < 0 {
			t.mu.Unlock()
			return nil, newTrainInvalidArgument("until must be a non-negative integer cursor", nil)
		}
		untilProvided = true
		until = parsed
	}

	deadline := time.Now().Add(wait)
	for {
		latest = tg.cursor
		page := t.eventsPageLocked(tg, since, untilProvided, until, limit)
		if len(page.Events) > 0 || wait == 0 || (untilProvided && latest >= until) || ctx.Err() != nil {
			t.mu.Unlock()
			return page, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.mu.Unlock()
			return page, nil
		}
		signal := tg.eventCh
		t.mu.Unlock()
		timer := time.NewTimer(remaining)
		select {
		case <-signal:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
			t.mu.Lock()
			page = t.eventsPageLocked(tg, since, untilProvided, until, limit)
			t.mu.Unlock()
			return page, nil
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			t.mu.Lock()
			page = t.eventsPageLocked(tg, since, untilProvided, until, limit)
			t.mu.Unlock()
			return page, nil
		}
		t.mu.Lock()
	}
}

func (t *Train) eventsPageLocked(tg *trainTarget, since int64, untilProvided bool, until int64, limit int) trainEventsResponse {
	matching := make([]trainEvent, 0)
	for _, ev := range tg.events {
		if ev.ID <= since {
			continue
		}
		if untilProvided && ev.ID > until {
			break
		}
		matching = append(matching, ev)
	}
	selected := make([]trainEvent, 0, len(matching))
	used := 0
	for _, ev := range matching {
		if len(selected) >= limit {
			break
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		cost := len(raw)
		if len(selected) > 0 && used+cost > trainPageBudget {
			break
		}
		selected = append(selected, ev)
		used += cost
	}
	nextCursor := since
	if len(selected) > 0 {
		nextCursor = selected[len(selected)-1].ID
	}
	return trainEventsResponse{
		Events:     selected,
		NextCursor: nextCursor,
		HasMore:    len(selected) < len(matching),
	}
}

type trainReportInput struct {
	Target trainScalar `json:"target"`
	Since  trainScalar `json:"since"`
	Limit  trainScalar `json:"limit"`
}

func (t *Train) handleReport(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainReportInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	target := input.Target.String()
	if prob := t.allowedTargetProblem(target); prob != nil {
		return nil, prob
	}
	heads := t.snapshotHeads()
	if head := heads[target]; head == "" {
		return nil, t.targetNotFoundProblem(target)
	}
	now := t.now().UTC()
	from := now.Add(-30 * 24 * time.Hour)
	if input.Since != "" {
		parsed, err := time.Parse(time.RFC3339, input.Since.String())
		if err != nil {
			return nil, newTrainInvalidArgument("since must be an RFC3339 time", nil)
		}
		from = parsed.UTC()
	}
	to := now
	limit := 200
	if input.Limit != "" {
		parsed, err := strconv.Atoi(input.Limit.String())
		if err != nil || parsed < 1 || parsed > 1000 {
			return nil, newTrainInvalidArgument("limit must be an integer between 1 and 1000", nil)
		}
		limit = parsed
	}
	inWindow := func(at time.Time) bool {
		at = at.UTC()
		return !at.Before(from) && !at.After(to)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	tg := t.ensureTargetLocked(target)
	t.observeHeadLocked(target, heads[target])

	landedAll := make([]trainReportLanded, 0)
	landedSegments := make([]*trainSegment, 0)
	for _, seg := range tg.segments {
		if seg.state != "landed" || !inWindow(seg.landedAt) {
			continue
		}
		landedSegments = append(landedSegments, seg)
		duration := int64(seg.landedAt.Sub(seg.acceptedAt) / time.Second)
		if duration < 0 {
			duration = 0
		}
		landedAll = append(landedAll, trainReportLanded{
			SegmentID:       seg.id,
			Tag:             seg.tag,
			Base:            seg.base,
			Head:            seg.head,
			LandedAt:        seg.landedAt,
			DurationSeconds: duration,
		})
	}
	slices.SortStableFunc(landedAll, func(a, b trainReportLanded) int {
		if !a.LandedAt.Equal(b.LandedAt) {
			if a.LandedAt.After(b.LandedAt) {
				return -1
			}
			return 1
		}
		if a.SegmentID > b.SegmentID {
			return -1
		}
		if a.SegmentID < b.SegmentID {
			return 1
		}
		return 0
	})
	landedList := landedAll
	hasMoreLanded := false
	if len(landedList) > limit {
		landedList = landedList[:limit]
		hasMoreLanded = true
	}

	type taggedEvent struct {
		ev  trainEvent
		tag string
	}
	voidedEvents := make([]taggedEvent, 0)
	for _, ev := range tg.events {
		if ev.Type != "segment_voided" || !inWindow(ev.At) {
			continue
		}
		tag := ""
		if _, seg := t.findSegmentLocked(ev.SegmentID); seg != nil {
			tag = seg.tag
		}
		voidedEvents = append(voidedEvents, taggedEvent{ev: ev, tag: tag})
	}
	slices.SortStableFunc(voidedEvents, func(a, b taggedEvent) int {
		if !a.ev.At.Equal(b.ev.At) {
			if a.ev.At.After(b.ev.At) {
				return -1
			}
			return 1
		}
		if a.ev.ID > b.ev.ID {
			return -1
		}
		if a.ev.ID < b.ev.ID {
			return 1
		}
		return 0
	})
	voidedAll := make([]trainReportVoided, 0, len(voidedEvents))
	for _, item := range voidedEvents {
		voidedAll = append(voidedAll, trainReportVoided{
			SegmentID:    item.ev.SegmentID,
			Tag:          item.tag,
			Reason:       item.ev.Reason,
			ReasonDetail: item.ev.ReasonDetail,
			VoidedAt:     item.ev.At,
		})
	}
	voidedList := voidedAll
	hasMoreVoided := false
	if len(voidedList) > limit {
		voidedList = voidedList[:limit]
		hasMoreVoided = true
	}

	breakagesAll := make([]trainReportBreakage, 0)
	records := append([]trainBreakageRecord(nil), tg.breakages...)
	if tg.broken != nil {
		records = append(records, trainBreakageRecord{since: tg.broken.since, failing: slices.Clone(tg.broken.failing)})
	}
	for _, record := range records {
		if record.since.After(to) {
			continue
		}
		if record.closedAt != nil && record.closedAt.Before(from) {
			continue
		}
		breakagesAll = append(breakagesAll, trainReportBreakage{
			Since:    record.since,
			ClosedAt: record.closedAt,
			Failing:  nonNilFailureChecks(record.failing),
		})
	}
	slices.SortStableFunc(breakagesAll, func(a, b trainReportBreakage) int {
		if a.Since.After(b.Since) {
			return -1
		}
		if a.Since.Before(b.Since) {
			return 1
		}
		return 0
	})
	breakageList := breakagesAll
	hasMoreBreakages := false
	if len(breakageList) > limit {
		breakageList = breakageList[:limit]
		hasMoreBreakages = true
	}

	checks := trainReportChecks{}
	durations := make([]time.Duration, 0)
	for _, run := range tg.runs {
		if !inWindow(run.endedAt) {
			continue
		}
		checks.Runs++
		switch run.verdict {
		case "passed":
			checks.Passed++
		case "failed":
			checks.Failed++
		}
		d := run.endedAt.Sub(run.startedAt)
		if d < 0 {
			d = 0
		}
		durations = append(durations, d)
	}
	checks.MedianRunSeconds = trainMedianSeconds(durations)

	retries := 0
	urgentInserts := 0
	for _, ev := range tg.events {
		if !inWindow(ev.At) {
			continue
		}
		switch ev.Type {
		case "segment_retry_requested":
			retries++
		case "segment_accepted":
			if ev.Kind == "urgent" {
				urgentInserts++
			}
		}
	}

	landedDurations := make([]time.Duration, 0, len(landedSegments))
	firstPass := 0
	for _, seg := range landedSegments {
		d := seg.landedAt.Sub(seg.acceptedAt)
		if d < 0 {
			d = 0
		}
		landedDurations = append(landedDurations, d)
		if seg.firstPass {
			firstPass++
		}
	}
	rates := trainReportRates{
		FirstPassNumerator:      int64(firstPass),
		FirstPassDenominator:    int64(len(landedSegments)),
		MedianTimeToLandSeconds: trainMedianSeconds(landedDurations),
	}
	if rates.FirstPassDenominator > 0 {
		ratio := float64(rates.FirstPassNumerator) / float64(rates.FirstPassDenominator)
		rates.FirstPass = &ratio
	}

	return trainReportResponse{
		Target:        target,
		From:          from,
		To:            to,
		Landed:        landedList,
		Voided:        voidedList,
		Checks:        checks,
		Rates:         rates,
		Breakages:     breakageList,
		Retries:       retries,
		UrgentInserts: urgentInserts,
		Performance: trainReportPerformance{
			Histograms: []any{},
			Jobs:       []any{},
		},
		HasMore: trainReportHasMore{
			Landed:    hasMoreLanded,
			Voided:    hasMoreVoided,
			Breakages: hasMoreBreakages,
		},
	}, nil
}

type trainSubmitInput struct {
	Body *trainSubmitBody `json:"body"`
}

type trainSubmitBody struct {
	Target      string `json:"target"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Base        string `json:"base"`
	Tag         string `json:"tag"`
	RequestedBy string `json:"requested_by"`
	Mode        string `json:"mode"`
	Reason      string `json:"reason"`
}

func trainSubmitConflictFields(tg *trainTarget, targetHead, mode string, fields map[string]any) map[string]any {
	if mode != "urgent" {
		return fields
	}
	var open []*trainSegment
	if tg != nil {
		open = tg.openSegments()
	}
	nextBase := targetHead
	if len(open) > 0 {
		nextBase = open[len(open)-1].head
	} else if nextBase == "" && tg != nil {
		nextBase = tg.lastLanded
	}
	points := make([]string, 0, len(open)+1)
	if targetHead != "" {
		points = append(points, targetHead)
	}
	for _, seg := range open {
		points = append(points, seg.head)
	}
	ext := map[string]any{
		"next_base":     nextBase,
		"insert_points": points,
	}
	for key, value := range fields {
		ext[key] = value
	}
	return ext
}

func (t *Train) conflictFieldsBeforeLock(target, targetHead, mode string, fields map[string]any) map[string]any {
	if mode != "urgent" {
		return fields
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return trainSubmitConflictFields(t.targets[target], targetHead, mode, fields)
}

func (t *Train) findOpenBranchLocked(branch string) (int64, string, bool) {
	var foundID int64
	var foundTarget string
	for name, tg := range t.targets {
		for _, seg := range tg.segments {
			if seg.isOpen() && seg.branch == branch {
				if foundID == 0 || seg.id < foundID {
					foundID = seg.id
					foundTarget = name
				}
			}
		}
	}
	return foundID, foundTarget, foundID != 0
}

func (t *Train) findOpenBranch(branch string) (int64, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.findOpenBranchLocked(branch)
}

func (t *Train) handleSubmit(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainSubmitInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	if input.Body == nil {
		return nil, newTrainInvalidArgument("body is required", nil)
	}
	body := input.Body
	for _, required := range []struct{ name, value string }{
		{"body.target", body.Target},
		{"body.branch", body.Branch},
		{"body.head", body.Head},
		{"body.base", body.Base},
		{"body.requested_by", body.RequestedBy},
	} {
		if prob := requireTrainField(required.name, required.value); prob != nil {
			return nil, prob
		}
	}
	if len(body.RequestedBy) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("requested_by must be at most 1024 bytes", nil)
	}
	if len(body.Reason) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("reason must be at most 1024 bytes", nil)
	}
	mode := body.Mode
	if mode == "" {
		mode = "normal"
	}
	if mode != "normal" && mode != "urgent" {
		return nil, newTrainInvalidArgument("mode must be normal or urgent", nil)
	}
	if mode == "urgent" && body.Reason == "" {
		return nil, newTrainInvalidArgument("reason is required for urgent submissions", nil)
	}
	if prob := t.allowedTargetProblem(body.Target); prob != nil {
		return nil, prob
	}
	heads := t.snapshotHeads()
	targetHeadAtRead := heads[body.Target]
	if targetHeadAtRead == "" {
		return nil, newTrainProblem("not-found", http.StatusNotFound, "target not found", "target branch "+body.Target+" does not exist", nil)
	}
	branchHead, ok := heads[body.Branch]
	if !ok || branchHead == "" {
		var fields map[string]any
		if id, _, ok := t.findOpenBranch(body.Branch); ok {
			fields = map[string]any{"branch_in_flight": id}
		}
		return nil, newTrainProblem("not-found", http.StatusNotFound, "branch not found", "branch "+body.Branch+" does not exist", fields)
	}
	if branchHead != body.Head {
		fields := map[string]any{"actual_head": branchHead}
		if id, _, ok := t.findOpenBranch(body.Branch); ok {
			fields["branch_in_flight"] = id
		}
		ext := t.conflictFieldsBeforeLock(body.Target, targetHeadAtRead, mode, fields)
		return nil, newTrainConflict("head does not match the branch", "head must equal the remote branch head", ext)
	}
	prefix := "train/" + body.Target + "/"
	if !strings.HasPrefix(body.Branch, prefix) || body.Branch == body.Target {
		var fields map[string]any
		if id, _, ok := t.findOpenBranch(body.Branch); ok {
			fields = map[string]any{"branch_in_flight": id}
		}
		return nil, newTrainInvalidArgument("branch must start with "+prefix, fields)
	}
	kind := "segment"
	if mode == "urgent" {
		kind = "urgent"
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	tg := t.ensureTargetLocked(body.Target)
	targetHead := t.targetHeadLocked(tg, heads)
	t.observeHeadLocked(body.Target, targetHead)
	if id, owner, ok := t.findOpenBranchLocked(body.Branch); ok && owner != body.Target {
		ext := trainSubmitConflictFields(tg, targetHead, mode, map[string]any{"branch_in_flight": id})
		return nil, newTrainConflict("branch is in flight", "an open segment already uses this branch", ext)
	}
	open := tg.openSegments()
	for i, seg := range open {
		if seg.branch == body.Branch && seg.head == body.Head {
			if seg.kind == kind {
				return trainSubmitResponse{
					SegmentID:      seg.id,
					State:          seg.state,
					Position:       i + 1,
					VoidedSegments: []int64{},
					Cursor:         tg.cursor,
				}, nil
			}
			ext := trainSubmitConflictFields(tg, targetHead, mode, map[string]any{"branch_in_flight": seg.id})
			return nil, newTrainConflict("branch is in flight", "an open segment already uses this branch with another mode", ext)
		}
		if seg.branch == body.Branch && seg.head != body.Head {
			ext := trainSubmitConflictFields(tg, targetHead, mode, map[string]any{"branch_in_flight": seg.id})
			return nil, newTrainConflict("branch is in flight", "an open segment already uses this branch", ext)
		}
	}

	var toVoid []*trainSegment
	if mode == "normal" {
		nextBase := t.nextBaseLocked(tg, targetHead)
		if body.Base != nextBase {
			return nil, newTrainConflict("base is stale", "base must equal next_base", map[string]any{
				"next_base":           nextBase,
				"current_target_head": targetHead,
			})
		}
		if tg.broken != nil {
			return nil, newTrainInvalidState("target is broken", "a normal segment cannot be submitted while the target is broken", nil)
		}
	} else {
		insertIndex := -1
		if body.Base == targetHead {
			insertIndex = -1
		} else {
			for i, seg := range open {
				if seg.head == body.Base {
					insertIndex = i
					break
				}
			}
			if insertIndex == -1 {
				ext := trainSubmitConflictFields(tg, targetHead, mode, nil)
				return nil, newTrainConflict("invalid insert point", "base must be the target head or an open segment head", ext)
			}
		}
		toVoid = open[insertIndex+1:]
	}
	if t.opts.ValidateLinear != nil {
		if err := t.opts.ValidateLinear(body.Base, body.Head); err != nil {
			switch {
			case errors.Is(err, ErrNotDescendant):
				ext := trainSubmitConflictFields(tg, targetHead, mode, nil)
				return nil, newTrainConflict("head is not a linear descendant of base", "base must be an ancestor of head", ext)
			case errors.Is(err, ErrMergeCommit):
				ext := trainSubmitConflictFields(tg, targetHead, mode, nil)
				return nil, newTrainConflict("history contains a merge commit", "base..head must not contain merge commits", ext)
			default:
				return nil, newTrainProblem("github-error", http.StatusBadGateway, "linear validation failed", "could not validate linear history", nil)
			}
		}
	}

	now := t.now().UTC()
	var voided []int64
	if mode == "urgent" {
		voided = make([]int64, 0, len(toVoid))
		for _, seg := range toVoid {
			seg.state = "voided"
			seg.voidedAt = now
			seg.endedAt = now
			seg.generation++
			seg.landing = false
			seg.landReady = false
			seg.voidReason = "urgent_insert"
			seg.voidReasonText = body.Reason
			voided = append(voided, seg.id)
			t.appendEventLocked(tg, trainEvent{
				Type: "segment_voided", At: now, SegmentID: seg.id,
				Branch: seg.branch, Head: seg.head, Reason: "urgent_insert",
				ReasonDetail: body.Reason, By: body.RequestedBy, NextBase: body.Head,
			})
		}
	}

	t.nextSegID++
	seg := &trainSegment{
		id:          t.nextSegID,
		target:      body.Target,
		kind:        kind,
		branch:      body.Branch,
		base:        body.Base,
		head:        body.Head,
		tag:         body.Tag,
		requestedBy: body.RequestedBy,
		state:       "accepted",
		acceptedAt:  now,
		generation:  1,
	}
	tg.segments = append(tg.segments, seg)
	accepted := trainEvent{
		Type: "segment_accepted", At: now, SegmentID: seg.id, Kind: kind,
		Branch: seg.branch, Base: seg.base, Head: seg.head, Tag: seg.tag,
		RequestedBy: seg.requestedBy,
	}
	if kind == "urgent" {
		accepted.Reason = body.Reason
		accepted.VoidedSegments = slices.Clone(voided)
	}
	cursor := t.appendEventLocked(tg, accepted)
	position := len(tg.openSegments())
	if voided == nil {
		voided = []int64{}
	}
	outcome := t.popOutcomeLocked()
	delay := t.outcomeDelay(outcome)
	segID := seg.id
	generation := seg.generation
	t.scheduleLocked(delay, func() {
		t.applyOutcome(body.Target, segID, generation, outcome, "initial")
	})
	return trainSubmitResponse{
		SegmentID:      segID,
		State:          "accepted",
		Position:       position,
		VoidedSegments: voided,
		Cursor:         cursor,
	}, nil
}

type trainRetryInput struct {
	ID   *trainScalar `json:"id"`
	Body *struct {
		RequestedBy string `json:"requested_by"`
	} `json:"body"`
}

func parseTrainSegmentID(input *trainScalar) (int64, *trainProblem) {
	if input == nil {
		return 0, newTrainInvalidArgument("id is required", nil)
	}
	raw := strings.TrimSpace(input.String())
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, newTrainInvalidArgument("id must be an integer", nil)
	}
	return id, nil
}

func (t *Train) handleRetry(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainRetryInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	id, prob := parseTrainSegmentID(input.ID)
	if prob != nil {
		return nil, prob
	}
	if input.Body == nil {
		return nil, newTrainInvalidArgument("body is required", nil)
	}
	if prob := requireTrainField("body.requested_by", input.Body.RequestedBy); prob != nil {
		return nil, prob
	}
	if len(input.Body.RequestedBy) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("requested_by must be at most 1024 bytes", nil)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tg, seg := t.findSegmentLocked(id)
	if seg == nil {
		return nil, newTrainNotFound("segment not found", "")
	}
	if seg.state != "failed" || !seg.isOpen() {
		return nil, newTrainInvalidState("segment is not failed", "only a failed segment can be retried", nil)
	}
	if tg.broken != nil && seg.kind != "urgent" {
		return nil, newTrainInvalidState("target is broken", "a normal segment cannot be retried while the target is broken", nil)
	}
	if seg.failure != nil && len(seg.failure.Checks) > 0 {
		allCommitStatus := true
		for _, check := range seg.failure.Checks {
			if check.Source != "commit_status" {
				allCommitStatus = false
				break
			}
		}
		if allCommitStatus {
			return nil, newTrainInvalidState("failure cannot be retried", "the failure came only from commit statuses", nil)
		}
	}
	now := t.now().UTC()
	seg.state = "checking"
	seg.failure = nil
	seg.failedAt = time.Time{}
	seg.retries++
	seg.generation++
	seg.landing = false
	seg.landReady = false
	var runIDs []int64
	if seg.runID != 0 {
		runIDs = []int64{seg.runID}
	} else {
		runIDs = []int64{}
	}
	cursor := t.appendEventLocked(tg, trainEvent{
		Type: "segment_retry_requested", At: now, SegmentID: seg.id,
		RequestedBy: input.Body.RequestedBy, RunIDs: runIDs,
	})
	outcome := t.popOutcomeLocked()
	delay := t.outcomeDelay(outcome)
	targetName := tg.name
	segID := seg.id
	generation := seg.generation
	t.scheduleLocked(delay, func() {
		t.applyOutcome(targetName, segID, generation, outcome, "retry")
	})
	return trainRetryResponse{State: "checking", Cursor: cursor}, nil
}

type trainAcceptInput struct {
	ID   *trainScalar `json:"id"`
	Body *struct {
		Reason      string `json:"reason"`
		RequestedBy string `json:"requested_by"`
	} `json:"body"`
}

func (t *Train) handleAccept(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainAcceptInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	id, prob := parseTrainSegmentID(input.ID)
	if prob != nil {
		return nil, prob
	}
	if input.Body == nil {
		return nil, newTrainInvalidArgument("body is required", nil)
	}
	if prob := requireTrainField("body.reason", input.Body.Reason); prob != nil {
		return nil, prob
	}
	if prob := requireTrainField("body.requested_by", input.Body.RequestedBy); prob != nil {
		return nil, prob
	}
	if len(input.Body.Reason) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("reason must be at most 1024 bytes", nil)
	}
	if len(input.Body.RequestedBy) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("requested_by must be at most 1024 bytes", nil)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tg, seg := t.findSegmentLocked(id)
	if seg == nil {
		return nil, newTrainNotFound("segment not found", "")
	}
	if seg.state != "failed" || !seg.isOpen() {
		return nil, newTrainInvalidState("segment is not failed", "only a failed segment can be accepted", nil)
	}
	now := t.now().UTC()
	seg.state = "passed"
	seg.failure = nil
	seg.landReady = false
	var runIDs []int64
	if seg.runID != 0 {
		runIDs = []int64{seg.runID}
	} else {
		runIDs = []int64{}
	}
	runIDs = slices.Clone(runIDs)
	cursor := t.appendEventLocked(tg, trainEvent{
		Type: "segment_passed", At: now, SegmentID: seg.id,
		RunIDs: runIDs, AcceptedFailure: true, Reason: input.Body.Reason,
	})
	targetName := tg.name
	segID := seg.id
	generation := seg.generation
	t.scheduleLocked(t.opts.DefaultDelay, func() {
		t.landAccepted(targetName, segID, generation)
	})
	return trainAcceptResponse{State: "passed", Cursor: cursor}, nil
}

type trainCancelInput struct {
	ID   *trainScalar `json:"id"`
	Body *struct {
		Reason      string `json:"reason"`
		RequestedBy string `json:"requested_by"`
	} `json:"body"`
}

func (t *Train) handleCancel(_ context.Context, args json.RawMessage) (any, *trainProblem) {
	var input trainCancelInput
	if prob := decodeTrainInput(args, &input); prob != nil {
		return nil, prob
	}
	id, prob := parseTrainSegmentID(input.ID)
	if prob != nil {
		return nil, prob
	}
	if input.Body == nil {
		return nil, newTrainInvalidArgument("body is required", nil)
	}
	if prob := requireTrainField("body.reason", input.Body.Reason); prob != nil {
		return nil, prob
	}
	if prob := requireTrainField("body.requested_by", input.Body.RequestedBy); prob != nil {
		return nil, prob
	}
	if len(input.Body.Reason) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("reason must be at most 1024 bytes", nil)
	}
	if len(input.Body.RequestedBy) > trainMaxReasonBytes {
		return nil, newTrainInvalidArgument("requested_by must be at most 1024 bytes", nil)
	}
	heads := t.snapshotHeads()
	t.mu.Lock()
	defer t.mu.Unlock()
	tg, seg := t.findSegmentLocked(id)
	if seg == nil {
		return nil, newTrainNotFound("segment not found", "")
	}
	if seg.state == "landed" {
		return nil, newTrainInvalidState("segment already landed", "a landed segment cannot be cancelled", nil)
	}
	if seg.state == "voided" {
		return nil, newTrainInvalidState("segment already voided", "a voided segment cannot be cancelled", nil)
	}
	if !seg.isOpen() {
		return nil, newTrainInvalidState("segment is not open", "the segment is not open", nil)
	}
	now := t.now().UTC()
	nextBase := t.previousOpenHeadLocked(tg, seg.id, heads[tg.name])
	voided, cursor := t.voidFromLocked(tg, seg.id, "cancelled", "superseded", input.Body.Reason, input.Body.RequestedBy, nextBase, now)
	return trainCancelResponse{
		VoidedSegments: voided,
		NextBase:       nextBase,
		Cursor:         cursor,
	}, nil
}

func (t *Train) voidFromLocked(tg *trainTarget, fromID int64, targetReason, nextReason, detail, by, nextBase string, now time.Time) ([]int64, int64) {
	voided := make([]int64, 0)
	cursor := tg.cursor
	for _, seg := range tg.segments {
		if seg.id < fromID || !seg.isOpen() {
			continue
		}
		reason := nextReason
		if seg.id == fromID {
			reason = targetReason
		}
		seg.state = "voided"
		seg.voidedAt = now
		seg.endedAt = now
		seg.generation++
		seg.landing = false
		seg.landReady = false
		seg.voidReason = reason
		seg.voidReasonText = detail
		voided = append(voided, seg.id)
		cursor = t.appendEventLocked(tg, trainEvent{
			Type: "segment_voided", At: now, SegmentID: seg.id,
			Branch: seg.branch, Head: seg.head, Reason: reason,
			ReasonDetail: detail, By: by, NextBase: nextBase,
		})
	}
	return voided, cursor
}

func (t *Train) applyOutcome(target string, id int64, generation uint64, outcome TrainOutcome, trigger string) {
	heads := t.snapshotHeads()
	t.mu.Lock()
	tg := t.targets[target]
	if tg == nil {
		t.mu.Unlock()
		return
	}
	var seg *trainSegment
	for _, candidate := range tg.segments {
		if candidate.id == id {
			seg = candidate
			break
		}
	}
	if seg == nil || seg.generation != generation || !seg.isOpen() {
		t.mu.Unlock()
		return
	}
	now := t.now().UTC()
	if outcome.Kind != TrainVoid && tg.broken != nil && seg.kind != "urgent" {
		deferred := cloneTrainOutcome(outcome)
		seg.deferOutcome = &deferred
		seg.deferTrigger = trigger
		t.mu.Unlock()
		return
	}

	if outcome.Kind == TrainVoid {
		reason := outcome.Reason
		if reason == "" {
			reason = "timeout"
		}
		by := outcome.By
		if by == "" {
			by = "system"
		}
		nextBase := t.previousOpenHeadLocked(tg, seg.id, heads[target])
		t.voidFromLocked(tg, seg.id, reason, reason, outcome.ReasonDetail, by, nextBase, now)
		t.mu.Unlock()
		return
	}

	if seg.runID == 0 {
		tg.nextRunID++
		seg.runID = tg.nextRunID
	}
	seg.runAttempts++
	seg.runStartedAt = now
	seg.runEndedAt = time.Time{}
	seg.state = "checking"
	seg.landReady = false
	t.appendEventLocked(tg, trainEvent{
		Type: "run_started", At: now, SegmentID: seg.id, RunID: seg.runID,
		RunURL: trainRunURL(seg.runID), Trigger: trigger, StartedAt: now,
	})

	switch outcome.Kind {
	case TrainChecking:
		t.mu.Unlock()
		return
	case TrainLand:
		verdict, conclusion := "passed", "success"
		seg.runEndedAt = now
		tg.runs = append(tg.runs, trainRunRecord{segmentID: seg.id, runID: seg.runID, startedAt: seg.runStartedAt, endedAt: now, verdict: "passed"})
		t.appendEventLocked(tg, trainEvent{
			Type: "run_finished", At: now, SegmentID: seg.id, RunID: seg.runID,
			RunURL: trainRunURL(seg.runID), Verdict: verdict, Conclusion: conclusion,
			StartedAt: seg.runStartedAt, EndedAt: now,
			FailedJobs: []string{}, FailedTests: []string{},
		})
		seg.state = "passed"
		seg.failure = nil
		seg.landReady = true
		if seg.retries == 0 {
			seg.firstPass = true
		}
		t.appendEventLocked(tg, trainEvent{
			Type: "segment_passed", At: now, SegmentID: seg.id,
			RunIDs: []int64{seg.runID}, AcceptedFailure: false, Reason: "",
		})
		t.mu.Unlock()
		t.tryLandNext(target)
	case TrainFail:
		seg.state = "failed"
		seg.failedAt = now
		seg.runEndedAt = now
		seg.failure = buildTrainFailureEvidence(outcome, seg.runID, seg.runAttempts)
		tg.runs = append(tg.runs, trainRunRecord{segmentID: seg.id, runID: seg.runID, startedAt: seg.runStartedAt, endedAt: now, verdict: "failed"})
		t.appendEventLocked(tg, trainEvent{
			Type: "run_finished", At: now, SegmentID: seg.id, RunID: seg.runID,
			RunURL: trainRunURL(seg.runID), Verdict: "failed", Conclusion: "failure",
			StartedAt: seg.runStartedAt, EndedAt: now,
			FailedJobs: nonNilStrings(outcome.FailedJobs), FailedTests: nonNilStrings(outcome.FailedTests),
		})
		t.appendEventLocked(tg, trainEvent{
			Type: "segment_failed", At: now, SegmentID: seg.id,
			RunIDs: []int64{seg.runID}, Failure: seg.failure,
		})
		t.mu.Unlock()
	default:
		seg.state = "failed"
		seg.failedAt = now
		seg.failure = buildTrainFailureEvidence(outcome, seg.runID, seg.runAttempts)
		t.mu.Unlock()
	}
}

func (t *Train) tryLandNext(target string) {
	t.mu.Lock()
	tg := t.targets[target]
	if tg == nil {
		t.mu.Unlock()
		return
	}
	open := tg.openSegments()
	if len(open) == 0 {
		t.mu.Unlock()
		return
	}
	seg := open[0]
	if seg.state != "passed" || seg.landing || !seg.landReady || (tg.broken != nil && seg.kind != "urgent") {
		t.mu.Unlock()
		return
	}
	id, generation := seg.id, seg.generation
	t.mu.Unlock()
	t.landSegment(target, id, generation)
}

func (t *Train) landAccepted(target string, id int64, generation uint64) {
	t.mu.Lock()
	tg := t.targets[target]
	var seg *trainSegment
	if tg != nil {
		for _, candidate := range tg.segments {
			if candidate.id == id {
				seg = candidate
				break
			}
		}
	}
	if seg == nil || seg.generation != generation || seg.state != "passed" || seg.landing {
		t.mu.Unlock()
		return
	}
	seg.landReady = true
	t.mu.Unlock()
	t.tryLandNext(target)
}

func (t *Train) landSegment(target string, id int64, generation uint64) {
	t.landMu.Lock()
	landed := t.landOne(target, id, generation)
	t.landMu.Unlock()
	if landed {
		t.tryLandNext(target)
	}
}

func (t *Train) landOne(target string, id int64, generation uint64) bool {
	t.mu.Lock()
	tg := t.targets[target]
	if tg == nil {
		t.mu.Unlock()
		return false
	}
	var seg *trainSegment
	for _, candidate := range tg.segments {
		if candidate.id == id {
			seg = candidate
			break
		}
	}
	if seg == nil || seg.generation != generation || seg.state != "passed" || seg.landing || (tg.broken != nil && seg.kind != "urgent") {
		t.mu.Unlock()
		return false
	}
	for _, candidate := range tg.segments {
		if candidate.id < id && candidate.isOpen() {
			t.mu.Unlock()
			return false
		}
	}
	seg.landing = true
	branch, base, head := seg.branch, seg.base, seg.head
	acceptedAt := seg.acceptedAt
	t.observeHeadLocked(target, base)
	t.mu.Unlock()

	if t.opts.Heads == nil {
		t.mu.Lock()
		if t.heads != nil {
			t.heads[target] = head
		}
		t.mu.Unlock()
	}
	if t.opts.Land != nil {
		t.opts.Land(branch)
	}
	if t.opts.DeleteBranch != nil {
		t.opts.DeleteBranch(branch)
	}

	now := t.now().UTC()
	t.mu.Lock()
	tg = t.targets[target]
	seg = nil
	if tg != nil {
		for _, candidate := range tg.segments {
			if candidate.id == id {
				seg = candidate
				break
			}
		}
	}
	if seg == nil || seg.generation != generation {
		if seg != nil {
			seg.landing = false
		}
		t.mu.Unlock()
		return false
	}
	seg.landing = false
	if seg.state != "passed" {
		t.mu.Unlock()
		return false
	}
	if t.heads != nil {
		delete(t.heads, branch)
	}
	seg.state = "landed"
	seg.landedAt = now
	seg.endedAt = now
	seg.generation++
	seg.landReady = false
	tg.lastLanded = head
	tg.lastLandedID = seg.id
	t.observeHeadLocked(target, head)
	if tg.broken != nil {
		tg.broken.fixedBy = &trainFixedBy{SegmentID: seg.id, Head: head}
	}
	duration := int64(now.Sub(acceptedAt) / time.Second)
	if duration < 0 {
		duration = 0
	}
	t.appendEventLocked(tg, trainEvent{
		Type: "segment_landed", At: now, SegmentID: seg.id,
		Base: base, Head: head, LandedAt: now, DurationSeconds: duration,
	})
	t.mu.Unlock()
	return true
}

func buildTrainFailureEvidence(outcome TrainOutcome, runID int64, attempts int) *trainFailureEvidence {
	checks := make([]trainFailureCheck, 0)
	if outcome.CommitStatusOnly {
		state := "failure"
		check := trainFailureCheck{
			Check:      "status",
			AppID:      0,
			Source:     "commit_status",
			Tests:      nonNilStrings(outcome.FailedTests),
			Conclusion: nil,
			State:      &state,
		}
		checks = append(checks, check)
	} else if len(outcome.FailedJobs) > 0 {
		for i, jobName := range outcome.FailedJobs {
			job := jobName
			conclusion := "failure"
			run := runID
			tests := []string{}
			if i == 0 {
				tests = nonNilStrings(outcome.FailedTests)
			}
			checks = append(checks, trainFailureCheck{
				Check:      jobName,
				AppID:      0,
				Source:     "check_run",
				RunID:      &run,
				Job:        &job,
				Tests:      tests,
				Conclusion: &conclusion,
			})
		}
	} else {
		conclusion := "failure"
		run := runID
		checks = append(checks, trainFailureCheck{
			Check:      "checks",
			AppID:      0,
			Source:     "check_run",
			RunID:      &run,
			Tests:      nonNilStrings(outcome.FailedTests),
			Conclusion: &conclusion,
		})
	}
	return &trainFailureEvidence{
		Checks:        checks,
		DiffFiles:     []string{},
		DiffFileCount: 0,
		Attempts:      attempts,
	}
}

func trainFailureChecks(names []string) []trainFailureCheck {
	if len(names) == 0 {
		names = []string{"check"}
	}
	checks := make([]trainFailureCheck, 0, len(names))
	for _, name := range names {
		newName := name
		conclusion := "failure"
		checks = append(checks, trainFailureCheck{
			Check:      newName,
			AppID:      0,
			Source:     "check_run",
			Job:        &newName,
			Tests:      []string{},
			Conclusion: &conclusion,
		})
	}
	return checks
}

func trainRunURL(runID int64) string {
	return fmt.Sprintf("http://merge-train.invalid/runs/%d", runID)
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return slices.Clone(in)
}

func nonNilInt64s(in []int64) []int64 {
	if in == nil {
		return []int64{}
	}
	return slices.Clone(in)
}

func nonNilFailureChecks(in []trainFailureCheck) []trainFailureCheck {
	if in == nil {
		return []trainFailureCheck{}
	}
	return slices.Clone(in)
}

func trainMedianSeconds(durations []time.Duration) int64 {
	if len(durations) == 0 {
		return 0
	}
	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return int64(sorted[mid] / time.Second)
	}
	total := sorted[mid-1] + sorted[mid]
	return int64((total / 2) / time.Second)
}

type trainFixedBy struct {
	SegmentID int64  `json:"segment_id"`
	Head      string `json:"head"`
}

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

type trainEvent struct {
	ID              int64
	Type            string
	At              time.Time
	Target          string
	SegmentID       int64
	Kind            string
	Branch          string
	Base            string
	Head            string
	Tag             string
	RequestedBy     string
	Reason          string
	ReasonDetail    string
	By              string
	NextBase        string
	VoidedSegments  []int64
	RunIDs          []int64
	RunID           int64
	RunURL          string
	Trigger         string
	StartedAt       time.Time
	EndedAt         time.Time
	Verdict         string
	Conclusion      string
	FailedJobs      []string
	FailedTests     []string
	Failure         *trainFailureEvidence
	AcceptedFailure bool
	LandedAt        time.Time
	DurationSeconds int64
	Since           time.Time
	ClosedAt        time.Time
	Failing         []trainFailureCheck
	LastPassed      string
	FixedBy         *trainFixedBy
}

func (e trainEvent) MarshalJSON() ([]byte, error) {
	fields := map[string]any{
		"id":             e.ID,
		"type":           e.Type,
		"at":             e.At.UTC(),
		"target":         e.Target,
		"schema_version": 1,
	}
	switch e.Type {
	case "segment_accepted":
		fields["segment_id"] = e.SegmentID
		fields["kind"] = e.Kind
		fields["branch"] = e.Branch
		fields["base"] = e.Base
		fields["head"] = e.Head
		fields["tag"] = e.Tag
		fields["requested_by"] = e.RequestedBy
		if e.Kind == "urgent" {
			fields["reason"] = e.Reason
			fields["voided_segments"] = nonNilInt64s(e.VoidedSegments)
		}
	case "segment_retry_requested":
		fields["segment_id"] = e.SegmentID
		fields["requested_by"] = e.RequestedBy
		fields["run_ids"] = nonNilInt64s(e.RunIDs)
	case "run_started":
		fields["segment_id"] = e.SegmentID
		fields["run_id"] = e.RunID
		fields["run_url"] = e.RunURL
		fields["trigger"] = e.Trigger
		fields["started_at"] = e.StartedAt.UTC()
	case "run_finished":
		fields["segment_id"] = e.SegmentID
		fields["run_id"] = e.RunID
		fields["run_url"] = e.RunURL
		fields["verdict"] = e.Verdict
		fields["conclusion"] = e.Conclusion
		fields["started_at"] = e.StartedAt.UTC()
		fields["ended_at"] = e.EndedAt.UTC()
		fields["failed_jobs"] = nonNilStrings(e.FailedJobs)
		fields["failed_tests"] = nonNilStrings(e.FailedTests)
	case "segment_failed":
		fields["segment_id"] = e.SegmentID
		fields["run_ids"] = nonNilInt64s(e.RunIDs)
		failure := trainFailureEvidence{}
		if e.Failure != nil {
			failure = *e.Failure
		}
		failure.Checks = nonNilFailureChecks(failure.Checks)
		failure.DiffFiles = nonNilStrings(failure.DiffFiles)
		fields["failure"] = failure
	case "segment_passed":
		fields["segment_id"] = e.SegmentID
		fields["run_ids"] = nonNilInt64s(e.RunIDs)
		fields["accepted_failure"] = e.AcceptedFailure
		fields["reason"] = e.Reason
	case "segment_voided":
		fields["segment_id"] = e.SegmentID
		fields["branch"] = e.Branch
		fields["head"] = e.Head
		fields["reason"] = e.Reason
		fields["reason_detail"] = e.ReasonDetail
		fields["by"] = e.By
		fields["next_base"] = e.NextBase
	case "segment_landed":
		fields["segment_id"] = e.SegmentID
		fields["base"] = e.Base
		fields["head"] = e.Head
		fields["landed_at"] = e.LandedAt.UTC()
		fields["duration_seconds"] = e.DurationSeconds
	case "target_breakage_opened":
		fields["since"] = e.Since.UTC()
		fields["failing"] = nonNilFailureChecks(e.Failing)
		fields["last_passed"] = e.LastPassed
	case "target_breakage_closed":
		fields["since"] = e.Since.UTC()
		fields["closed_at"] = e.ClosedAt.UTC()
		fixed := trainFixedBy{}
		if e.FixedBy != nil {
			fixed = *e.FixedBy
		}
		fields["fixed_by"] = fixed
	}
	return json.Marshal(fields)
}

type trainEventsResponse struct {
	Events     []trainEvent `json:"events"`
	NextCursor int64        `json:"next_cursor"`
	HasMore    bool         `json:"has_more"`
}

type trainStatusResponse struct {
	Target     string               `json:"target"`
	TargetHead string               `json:"target_head"`
	NextBase   string               `json:"next_base"`
	Segments   []trainSegmentStatus `json:"segments"`
	Resources  map[string]any       `json:"resources"`
	Broken     *trainBreakageStatus `json:"broken"`
	Paused     bool                 `json:"paused"`
	ObservedAt time.Time            `json:"observed_at"`
	Cursor     int64                `json:"cursor"`
}

type trainSegmentStatus struct {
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

type trainBreakageStatus struct {
	Since      time.Time           `json:"since"`
	Failing    []trainFailureCheck `json:"failing"`
	LastPassed string              `json:"last_passed"`
}

type trainSubmitResponse struct {
	SegmentID      int64   `json:"segment_id"`
	State          string  `json:"state"`
	Position       int     `json:"position"`
	VoidedSegments []int64 `json:"voided_segments"`
	Cursor         int64   `json:"cursor"`
}

type trainRetryResponse struct {
	State  string `json:"state"`
	Cursor int64  `json:"cursor"`
}

type trainAcceptResponse struct {
	State  string `json:"state"`
	Cursor int64  `json:"cursor"`
}

type trainCancelResponse struct {
	VoidedSegments []int64 `json:"voided_segments"`
	NextBase       string  `json:"next_base"`
	Cursor         int64   `json:"cursor"`
}

type trainReportResponse struct {
	Target        string                 `json:"target"`
	From          time.Time              `json:"from"`
	To            time.Time              `json:"to"`
	Landed        []trainReportLanded    `json:"landed"`
	Voided        []trainReportVoided    `json:"voided"`
	Checks        trainReportChecks      `json:"checks"`
	Rates         trainReportRates       `json:"rates"`
	Breakages     []trainReportBreakage  `json:"breakages"`
	Retries       int                    `json:"retries"`
	UrgentInserts int                    `json:"urgent_inserts"`
	Performance   trainReportPerformance `json:"performance"`
	HasMore       trainReportHasMore     `json:"has_more"`
}

type trainReportLanded struct {
	SegmentID       int64     `json:"segment_id"`
	Tag             string    `json:"tag"`
	Base            string    `json:"base"`
	Head            string    `json:"head"`
	LandedAt        time.Time `json:"landed_at"`
	DurationSeconds int64     `json:"duration_seconds"`
}

type trainReportVoided struct {
	SegmentID    int64     `json:"segment_id"`
	Tag          string    `json:"tag"`
	Reason       string    `json:"reason"`
	ReasonDetail string    `json:"reason_detail"`
	VoidedAt     time.Time `json:"voided_at"`
}

type trainReportChecks struct {
	Runs             int   `json:"runs"`
	Passed           int   `json:"passed"`
	Failed           int   `json:"failed"`
	MedianRunSeconds int64 `json:"median_run_seconds"`
}

type trainReportRates struct {
	FirstPass               *float64 `json:"first_pass,omitempty"`
	FirstPassNumerator      int64    `json:"first_pass_numerator"`
	FirstPassDenominator    int64    `json:"first_pass_denominator"`
	MedianTimeToLandSeconds int64    `json:"median_time_to_land_seconds"`
}

type trainReportBreakage struct {
	Since    time.Time           `json:"since"`
	ClosedAt *time.Time          `json:"closed_at,omitempty"`
	Failing  []trainFailureCheck `json:"failing"`
}

type trainReportPerformance struct {
	Histograms []any `json:"histograms"`
	Jobs       []any `json:"jobs"`
}

type trainReportHasMore struct {
	Landed    bool `json:"landed"`
	Voided    bool `json:"voided"`
	Breakages bool `json:"breakages"`
}

type trainProblem struct {
	Type   string
	Title  string
	Status int
	Detail string
	Ext    map[string]any
}

func newTrainProblem(code string, status int, title, detail string, ext map[string]any) *trainProblem {
	return &trainProblem{
		Type:   "urn:devflow:" + code,
		Title:  title,
		Status: status,
		Detail: detail,
		Ext:    ext,
	}
}

func newTrainInvalidArgument(detail string, ext map[string]any) *trainProblem {
	return newTrainProblem("invalid-argument", http.StatusBadRequest, "Bad Request", detail, ext)
}

func newTrainNotFound(title, detail string) *trainProblem {
	if title == "" {
		title = "Not Found"
	}
	return newTrainProblem("not-found", http.StatusNotFound, title, detail, nil)
}

func newTrainInvalidState(title, detail string, ext map[string]any) *trainProblem {
	if title == "" {
		title = "invalid state"
	}
	return newTrainProblem("invalid-state", http.StatusConflict, title, detail, ext)
}

func newTrainConflict(title, detail string, ext map[string]any) *trainProblem {
	if title == "" {
		title = "conflict"
	}
	return newTrainProblem("conflict", http.StatusConflict, title, detail, ext)
}

func (p *trainProblem) encode() []byte {
	body := map[string]any{
		"type":   p.Type,
		"title":  p.Title,
		"status": p.Status,
	}
	if p.Detail != "" {
		body["detail"] = p.Detail
	}
	for key, value := range p.Ext {
		switch key {
		case "type", "title", "status", "detail", "instance":
			continue
		}
		body[key] = value
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return []byte(`{"type":"urn:devflow:internal","title":"Internal Server Error","status":500}`)
	}
	return encoded
}
