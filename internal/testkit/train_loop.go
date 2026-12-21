package testkit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	// TrainLoopDefaultTarget is the default target branch of a TrainLoop.
	TrainLoopDefaultTarget = "main"
	// TrainLoopDefaultSession is the default FakeSession name of a TrainLoop.
	TrainLoopDefaultSession = "engineer-1"
)

// TrainLoop is a minimal real train closed-loop fixture. It assembles the real
// host.DefaultModules with train enabled, one /mcp server named devflow, a
// writable FakeGitHub linked to the project's SandboxRepo bridge, a manual
// clock and one project-scoped FakeSession.
//
// TrainLoop is test support only. It covers one project, one target, one
// active scripted required check, check-run and workflow-run scripts, and
// explicit or session-default MCP calls. It does not replace the full scenario
// suites deferred to units 3.7-3.12 (failure retry/accept, breakage, failure
// timeouts, urgent inserts, branch protection, metrics/observe injection and
// evals). Event-stream subscription, kill/restart recovery and two-project
// write isolation have smoke coverage in the closed-loop tests; exhaustive
// contract, behavioral, journey/crash-recovery and reconnect suites remain
// deferred to units 3.7-3.12.
type TrainLoop struct {
	// Harness is the underlying test Harness.
	Harness *Harness
	// Project is the project full name registered with the Harness.
	Project string
	// Target is the target branch; it defaults to TrainLoopDefaultTarget.
	Target string
	// SessionName is the FakeSession name; it defaults to TrainLoopDefaultSession.
	SessionName string
	// Session is the project-scoped FakeSession created by Start.
	Session *FakeSession
	// Repo is the writable SandboxRepo linked to FakeGitHub.
	Repo *SandboxRepo

	t           testing.TB
	started     bool
	stopOnce    sync.Once
	nextCheckID int64
	nextSuiteID int64
	nextRunID   int64
	nextJobID   int64
	runs        map[int64]fakegithub.WorkflowRun
}

// TrainLoopCheck identifies the scripted check run, workflow run and job
// created by ScriptRequiredCheck.
type TrainLoopCheck struct {
	// Name is the required check context and workflow run name.
	Name string
	// Head is the segment head commit the check runs on.
	Head string
	// Branch is the segment branch associated with the workflow run.
	Branch string
	// CheckID is the scripted check-run identifier.
	CheckID int64
	// SuiteID is the scripted check-suite identifier.
	SuiteID int64
	// RunID is the scripted workflow-run identifier.
	RunID int64
	// JobID is the scripted job identifier.
	JobID int64
}

// TrainLoopSubmit is the input of TrainLoop.Submit.
type TrainLoopSubmit struct {
	// Project is the top-level project full name; empty uses the session default.
	Project string
	// Branch, Head and Base describe the merge segment.
	Branch, Head, Base string
	// Tag is the optional opaque caller tag.
	Tag string
	// RequestedBy identifies the caller; empty uses TrainLoop.SessionName.
	RequestedBy string
	// Mode is normal or urgent; empty uses the server default normal.
	Mode string
	// Reason is the optional urgent-insert reason.
	Reason string
}

// NewTrainLoop creates a stopped TrainLoop for project. It enables the real
// train module and marks project writable in FakeGitHub; extra options are
// applied after those defaults. Call Start to run the service.
func NewTrainLoop(t testing.TB, project string, opts ...Option) *TrainLoop {
	t.Helper()
	if strings.TrimSpace(project) == "" {
		t.Fatalf("testkit: NewTrainLoop requires a non-empty project")
		return nil
	}
	allOpts := make([]Option, 0, len(opts)+2)
	allOpts = append(allOpts, WithTrain(), WithWritableProjects(project))
	allOpts = append(allOpts, opts...)
	return &TrainLoop{
		Harness:     NewHarness(t, allOpts...),
		Project:     project,
		Target:      TrainLoopDefaultTarget,
		SessionName: TrainLoopDefaultSession,
		t:           t,
		nextCheckID: 1000,
		nextSuiteID: 2000,
		nextRunID:   5000,
		nextJobID:   6000,
		runs:        make(map[int64]fakegithub.WorkflowRun),
	}
}

// Start starts the service, registers Project with Target, connects the
// project-scoped FakeSession, runs one baseline train sync and registers
// cleanup that waits train idle, stops the service and exits the session. It
// returns the fixture for chaining.
func (f *TrainLoop) Start() *TrainLoop {
	f.t.Helper()
	if f.started {
		f.t.Fatalf("testkit: TrainLoop.Start called more than once")
		return f
	}
	if strings.TrimSpace(f.Project) == "" || strings.TrimSpace(f.Target) == "" || strings.TrimSpace(f.SessionName) == "" {
		f.t.Fatalf("testkit: TrainLoop requires project, target and session name")
		return f
	}
	f.Harness.Start()
	f.started = true
	f.t.Cleanup(f.Stop)
	f.Harness.Register(f.Project, f.Target)
	f.Repo = f.Harness.Repo(f.Project)
	f.Session = f.Harness.Session(f.Project, f.SessionName)
	f.t.Cleanup(f.Session.Exit)
	f.Sync()
	return f
}

// Stop waits for train idle and stops the service. It is idempotent and runs
// from cleanup when the test does not call it directly.
func (f *TrainLoop) Stop() {
	f.t.Helper()
	f.stopOnce.Do(func() {
		if f.started && f.Session != nil {
			f.Harness.WaitTrainIdle()
		}
		f.Harness.Stop()
	})
}

// Sync runs one train reconciliation tick for the fixture target and waits for
// train idle.
func (f *TrainLoop) Sync() {
	f.t.Helper()
	f.requireStarted("Sync")
	f.Harness.SyncTrain(f.Project, f.Target)
}

// Advance advances the manual clock by d and waits for train idle. It steps
// through Harness.Elapse so periodic train ticks and the run follower are
// driven by the manual clock without real sleeps.
func (f *TrainLoop) Advance(d time.Duration) {
	f.t.Helper()
	f.requireStarted("Advance")
	if d < 0 {
		f.t.Fatalf("testkit: TrainLoop.Advance duration %s is negative", d)
		return
	}
	f.Harness.WaitTrainIdle()
	f.Harness.Elapse(d)
	f.Harness.WaitTrainIdle()
}

// CreateSegmentBranch creates branch from the remote target head in the
// SandboxRepo's first clone, commits files and pushes branch. branch must start
// with "train/<target>/". It returns the new head and the base commit.
func (f *TrainLoop) CreateSegmentBranch(branch string, files map[string]string) (head, base string) {
	f.t.Helper()
	f.requireStarted("CreateSegmentBranch")
	prefix := "train/" + f.Target + "/"
	if strings.TrimSpace(branch) == "" || branch == f.Target || !strings.HasPrefix(branch, prefix) {
		f.t.Fatalf("testkit: TrainLoop segment branch %q must start with %q and differ from target", branch, prefix)
		return "", ""
	}
	f.Harness.WaitTrainIdle()
	f.Repo.FetchRemote(f.Target)
	base, ok := f.Repo.RemoteHead(f.Target)
	if !ok || base == "" {
		f.t.Fatalf("testkit: TrainLoop target %q has no remote head", f.Target)
		return "", ""
	}
	clone := f.Repo.Path()
	if _, err := f.Repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		f.t.Fatalf("testkit: TrainLoop create branch %q: %v", branch, err)
		return "", ""
	}
	head = f.Repo.Commit(clone, files)
	f.Repo.Push(clone, branch)
	if got, ok := f.Repo.RemoteHead(branch); !ok || got != head {
		f.t.Fatalf("testkit: TrainLoop remote branch %q = %q, %v, want pushed head %s", branch, got, ok, head)
		return "", ""
	}
	return head, base
}

// ScriptRequiredCheck declares name as the target's required check and scripts
// an in-progress check run, workflow run and job for head on branch. Call
// CompleteCheck to finish them. Only one required check context is active at a
// time.
func (f *TrainLoop) ScriptRequiredCheck(name, head, branch string) TrainLoopCheck {
	f.t.Helper()
	f.requireStarted("ScriptRequiredCheck")
	name = strings.TrimSpace(name)
	if name == "" || strings.TrimSpace(head) == "" || strings.TrimSpace(branch) == "" {
		f.t.Fatalf("testkit: TrainLoop.ScriptRequiredCheck requires name, head and branch")
		return TrainLoopCheck{}
	}
	f.nextCheckID++
	f.nextSuiteID++
	f.nextRunID++
	f.nextJobID++
	checkID := f.nextCheckID
	suiteID := f.nextSuiteID
	runID := f.nextRunID
	jobID := f.nextJobID
	now := f.Harness.Clock().Now().UTC()
	runURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", f.Project, runID)
	jobURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", f.Project, runID, jobID)

	f.Harness.GitHub().SetProtection(f.Project, f.Target, fakegithub.RequiredCheck{Context: name})
	f.Harness.GitHub().SetChecks(f.Project, head, fakegithub.CheckRun{
		ID:           checkID,
		Name:         name,
		Status:       "in_progress",
		CheckSuiteID: suiteID,
		HeadSHA:      head,
		StartedAt:    now,
		DetailsURL:   runURL,
	})
	f.runs[runID] = fakegithub.WorkflowRun{
		ID:           runID,
		Name:         name,
		HeadBranch:   branch,
		HeadSHA:      head,
		Event:        "pull_request",
		Status:       "in_progress",
		Attempt:      1,
		RunAttempt:   1,
		CheckSuiteID: suiteID,
		CreatedAt:    now,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          runURL,
		Jobs: []fakegithub.Job{{
			ID:        jobID,
			RunID:     runID,
			Name:      name,
			Status:    "in_progress",
			URL:       jobURL,
			StartedAt: now,
		}},
	}
	f.applyWorkflowRuns()
	return TrainLoopCheck{
		Name:    name,
		Head:    head,
		Branch:  branch,
		CheckID: checkID,
		SuiteID: suiteID,
		RunID:   runID,
		JobID:   jobID,
	}
}

// CompleteCheck completes the scripted check run and its workflow run and job
// with conclusion; an empty conclusion defaults to success.
func (f *TrainLoop) CompleteCheck(check TrainLoopCheck, conclusion string) {
	f.t.Helper()
	f.requireStarted("CompleteCheck")
	if strings.TrimSpace(check.Head) == "" || check.CheckID <= 0 || check.RunID <= 0 {
		f.t.Fatalf("testkit: TrainLoop.CompleteCheck requires a check returned by ScriptRequiredCheck")
		return
	}
	if conclusion == "" {
		conclusion = "success"
	}
	run, ok := f.runs[check.RunID]
	if !ok {
		f.t.Fatalf("testkit: TrainLoop.CompleteCheck has no scripted workflow run %d", check.RunID)
		return
	}
	now := f.Harness.Clock().Now().UTC()
	f.Harness.GitHub().CompleteCheck(f.Project, check.Head, check.CheckID, conclusion)
	run.Status = "completed"
	run.Conclusion = conclusion
	run.UpdatedAt = now
	jobs := append([]fakegithub.Job(nil), run.Jobs...)
	for i := range jobs {
		if jobs[i].StartedAt.IsZero() {
			jobs[i].StartedAt = run.StartedAt
		}
		jobs[i].Status = "completed"
		jobs[i].Conclusion = conclusion
		jobs[i].CompletedAt = now
	}
	run.Jobs = jobs
	f.runs[check.RunID] = run
	f.applyWorkflowRuns()
}

// Submit calls the MCP train.submit tool with a body containing Target,
// Branch, Head, Base and RequestedBy and the optional Tag, Mode and Reason. A
// non-empty Project is sent as the top-level project argument; empty omits it
// so the service resolves the session's default project.
func (f *TrainLoop) Submit(args TrainLoopSubmit) Result {
	f.t.Helper()
	f.requireStarted("Submit")
	requestedBy := strings.TrimSpace(args.RequestedBy)
	if requestedBy == "" {
		requestedBy = f.SessionName
	}
	body := map[string]any{
		"target":       f.Target,
		"branch":       args.Branch,
		"head":         args.Head,
		"base":         args.Base,
		"requested_by": requestedBy,
	}
	if args.Tag != "" {
		body["tag"] = args.Tag
	}
	if args.Mode != "" {
		body["mode"] = args.Mode
	}
	if args.Reason != "" {
		body["reason"] = args.Reason
	}
	arguments := map[string]any{"body": body}
	if args.Project != "" {
		arguments["project"] = args.Project
	}
	return f.Session.CallRaw("train.submit", arguments)
}

// AssertNoCredentialLeak fails the test when the given response bodies, the
// service stderr or the service log contain the sandbox fake gh token.
func (f *TrainLoop) AssertNoCredentialLeak(bodies ...[]byte) {
	f.t.Helper()
	texts := map[string]string{
		"stderr": f.Harness.stderr.String(),
	}
	for index, body := range bodies {
		texts[fmt.Sprintf("response[%d]", index)] = string(body)
	}
	path := filepath.Join(f.Harness.DataDir(), filepath.FromSlash(reportServiceLogRel))
	//nolint:gosec // G304: the log path is built from the Harness data directory and a fixed relative path.
	data, err := os.ReadFile(path)
	if err == nil {
		texts["log"] = string(data)
	} else if !errors.Is(err, fs.ErrNotExist) {
		f.t.Fatalf("testkit: TrainLoop reading service log: %v", err)
		return
	}
	for label, text := range texts {
		if strings.Contains(text, sandbox.Token) {
			f.t.Errorf("testkit: TrainLoop %s leaks the sandbox GitHub credential", label)
		}
	}
}

func (f *TrainLoop) requireStarted(method string) {
	f.t.Helper()
	if f.Harness == nil || !f.started || f.Session == nil || f.Repo == nil {
		f.t.Fatalf("testkit: TrainLoop.%s called before Start", method)
	}
}

func (f *TrainLoop) applyWorkflowRuns() {
	ids := make([]int64, 0, len(f.runs))
	for id := range f.runs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	runs := make([]fakegithub.WorkflowRun, 0, len(ids))
	for _, id := range ids {
		runs = append(runs, f.runs[id])
	}
	f.Harness.GitHub().SetWorkflowRuns(f.Project, runs...)
}
