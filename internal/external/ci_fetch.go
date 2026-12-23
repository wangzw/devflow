package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

const (
	ciReadBudgetWindow = 60 * time.Second
	ciTrackedBatchSize = 10
)

type ciRequestKind int

const (
	ciListRequest ciRequestKind = iota
	ciAttemptRequest
	ciJobsRequest
)

// ciFetchBudget counts requests and tracks elapsed time for one CI part read.
// step5Requests counts attempt and job page requests issued while step 5
// consumes pending runs; it is the only counter limited to twenty per round.
type ciFetchBudget struct {
	startedAt     time.Time
	now           func() time.Time
	list          int
	attempt       int
	jobs          int
	step5Counting bool
	step5Requests int
}

func newCIFetchBudget(m *module, in roundInput) *ciFetchBudget {
	started := in.startedAt
	if started.IsZero() {
		started = m.readNow()
	}
	return &ciFetchBudget{
		startedAt: started.UTC().Round(0),
		now:       m.readNow,
	}
}

func (b *ciFetchBudget) count(kind ciRequestKind) {
	if b == nil {
		return
	}
	switch kind {
	case ciListRequest:
		b.list++
	case ciAttemptRequest:
		b.attempt++
		if b.step5Counting {
			b.step5Requests++
		}
	case ciJobsRequest:
		b.jobs++
		if b.step5Counting {
			b.step5Requests++
		}
	}
}

func (b *ciFetchBudget) elapsed() time.Duration {
	if b == nil || b.now == nil {
		return 0
	}
	return b.now().Sub(b.startedAt)
}

func (b *ciFetchBudget) timedOut() bool {
	return b.elapsed() >= ciReadBudgetWindow
}

func (m *module) fetchCIRecentRuns(ctx context.Context, project Project, budget *ciFetchBudget) ([]ciRun, bool, error) {
	query := url.Values{
		"branch":   {project.Target},
		"event":    {"push"},
		"per_page": {strconv.Itoa(ciPageSize)},
	}
	budget.count(ciListRequest)
	page, err := readGitHubPage(ctx, m, repositoryAPIPath(project.Name)+"/actions/runs", query)
	if err != nil {
		return nil, false, err
	}
	var payload ciRunsPage
	if err := json.Unmarshal(page.Body, &payload); err != nil {
		return nil, false, fmt.Errorf("failed to parse GitHub workflow run list: %w", err)
	}
	runs := make([]ciRun, len(payload.Runs))
	for i, item := range payload.Runs {
		runs[i] = ciRunOf(item)
	}
	return runs, payload.TotalCount <= len(runs), nil
}

func (m *module) fetchCIRun(ctx context.Context, project Project, runID int64, budget *ciFetchBudget) (ciRun, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs/" + strconv.FormatInt(runID, 10)
	budget.count(ciAttemptRequest)
	page, err := readGitHubPage(ctx, m, path, nil)
	if err != nil {
		return ciRun{}, err
	}
	var payload ciRunPayload
	if err := json.Unmarshal(page.Body, &payload); err != nil {
		return ciRun{}, fmt.Errorf("failed to parse GitHub workflow run: %w", err)
	}
	return ciRunOf(payload), nil
}

func (m *module) fetchCIAttempt(ctx context.Context, project Project, runID int64, attempt int, budget *ciFetchBudget) (ciRun, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs/" + strconv.FormatInt(runID, 10) +
		"/attempts/" + strconv.Itoa(attempt)
	budget.count(ciAttemptRequest)
	page, err := readGitHubPage(ctx, m, path, nil)
	if err != nil {
		return ciRun{}, err
	}
	var payload ciRunPayload
	if err := json.Unmarshal(page.Body, &payload); err != nil {
		return ciRun{}, fmt.Errorf("failed to parse GitHub workflow attempt: %w", err)
	}
	return ciRunOf(payload), nil
}

func (m *module) fetchCIAttemptJobs(ctx context.Context, project Project, runID int64, attempt int, budget *ciFetchBudget) ([]ciJob, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs/" + strconv.FormatInt(runID, 10) +
		"/attempts/" + strconv.Itoa(attempt) + "/jobs"
	query := url.Values{
		"per_page": {strconv.Itoa(ciPageSize)},
		"page":     {"1"},
	}
	var jobs []ciJob
	for {
		budget.count(ciJobsRequest)
		page, err := readGitHubPage(ctx, m, path, query)
		if err != nil {
			return nil, err
		}
		var payload ciJobsPage
		if err := json.Unmarshal(page.Body, &payload); err != nil {
			return nil, fmt.Errorf("failed to parse GitHub workflow job list: %w", err)
		}
		for _, item := range payload.Jobs {
			jobs = append(jobs, ciJobOf(item))
		}
		if page.Next == "" {
			return jobs, nil
		}
		path = page.Next
		query = nil
	}
}

func ciNormalizeRunAttempt(attempt int) int {
	if attempt <= 0 {
		return 1
	}
	return attempt
}

func ciFailedJobNames(names ...string) []string {
	seen := make(map[string]struct{}, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func ciAttemptFailedJobs(run ciRun, jobs []ciJob) []string {
	names := ciFailedJobNames(ciFailedJobs(jobs)...)
	if len(names) > 0 {
		return names
	}
	return ciFailedJobNames(ciFailedRunName(run))
}

// ciAttemptOutcome is one attempt written by steps 2 and 3 and whether it is
// a result that the fold step must process.
type ciAttemptOutcome struct {
	Attempt ciAttemptRow
	Result  bool
}

type ciTrackedLastRead struct {
	Run int64
	At  time.Time
}

// ciStep2Result is the fetched state from step 2: the recent runs page and
// the new attempts and tracked runs discovered for already-processed runs.
type ciStep2Result struct {
	Runs     []ciRun
	Complete bool
	Attempts []ciAttemptOutcome
	Tracked  []ciTrackedRow
}

func (r ciStep2Result) apply(w *snapshotWriter) error {
	if err := r.applyTracked(w); err != nil {
		return err
	}
	for _, outcome := range r.Attempts {
		if err := w.SaveCIAttempt(outcome.Attempt); err != nil {
			return err
		}
	}
	return nil
}

func (r ciStep2Result) applyTracked(w *snapshotWriter) error {
	for _, row := range r.Tracked {
		if err := w.InsertCITracked(row); err != nil {
			return err
		}
	}
	return nil
}

// ciStep3Result is the fetched state from step 3: attempt rows to save,
// tracked rows to update with their last read time, and tracked rows to remove.
type ciStep3Result struct {
	Attempts []ciAttemptOutcome
	Runs     []ciRun
	LastRead []ciTrackedLastRead
	Removed  []int64
}

func (r ciStep3Result) apply(w *snapshotWriter) error {
	if err := r.applyTracking(w); err != nil {
		return err
	}
	for _, outcome := range r.Attempts {
		if err := w.SaveCIAttempt(outcome.Attempt); err != nil {
			return err
		}
	}
	return nil
}

func (r ciStep3Result) applyTracking(w *snapshotWriter) error {
	for _, update := range r.LastRead {
		if err := w.SetCITrackedLastRead(update.Run, update.At); err != nil {
			return err
		}
	}
	for _, run := range r.Removed {
		if err := w.DeleteCITracked(run); err != nil {
			return err
		}
	}
	return nil
}

type ciHistoryReadState struct {
	tracked      []ciTrackedRow
	trackedByRun map[int64]ciTrackedRow
	carried      map[string]ciCarriedRow
	unfinished   map[string]struct{}
}

func (m *module) loadCIHistoryReadState(ctx context.Context, id ProjectID) (ciHistoryReadState, error) {
	var state ciHistoryReadState
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		tracked, err := loadCITracked(tx, id)
		if err != nil {
			return err
		}
		carriedRows, err := loadCICarriedRows(tx, id)
		if err != nil {
			return err
		}
		unfinished, err := loadUnfinishedCICarriedCommits(tx, id)
		if err != nil {
			return err
		}
		state.tracked = tracked
		state.trackedByRun = make(map[int64]ciTrackedRow, len(tracked))
		for _, row := range tracked {
			state.trackedByRun[row.Run] = row
		}
		state.carried = make(map[string]ciCarriedRow, len(carriedRows))
		for _, row := range carriedRows {
			state.carried[row.Commit] = row
		}
		state.unfinished = unfinished
		if carried := ciCarriedReadOverlay(ctx); carried != nil {
			carried.applyReadState(&state)
		}
		return nil
	})
	return state, err
}

func (m *module) loadCIAttemptAt(ctx context.Context, id ProjectID, run int64, attempt int) (ciAttemptRow, bool, error) {
	var (
		row   ciAttemptRow
		found bool
	)
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		loaded, ok, err := loadCIAttempt(tx, id, run, attempt)
		if err != nil {
			return err
		}
		row, found = loaded, ok
		return nil
	})
	return row, found, err
}

func (m *module) loadCIRunAttemptsInfo(ctx context.Context, id ProjectID, run int64, attempt int) (int, bool, error) {
	var (
		maxAttempt int
		exists     bool
	)
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		max, err := loadMaxCIAttempt(tx, id, run)
		if err != nil {
			return err
		}
		maxAttempt = max
		current, err := ciAttemptExists(tx, id, run, attempt)
		if err != nil {
			return err
		}
		exists = current
		return nil
	})
	return maxAttempt, exists, err
}

func (m *module) buildCICompletedAttempt(ctx context.Context, project Project, run ciRun, attempt int, carried *ciCarriedRow, baseline ciBaselineInfo, budget *ciFetchBudget) (ciAttemptOutcome, error) {
	row := ciAttemptRow{
		Run:        run.ID,
		Attempt:    attempt,
		Commit:     run.Commit,
		CreatedAt:  run.CreatedAt,
		StartedAt:  run.StartedAt,
		FinishedAt: run.UpdatedAt,
		Conclusion: run.Conclusion,
		URL:        run.URL,
	}
	result := ciAttemptIsResult(row, baseline, carried)
	if ciFailureConclusion(run.Conclusion) {
		if result {
			jobs, err := m.fetchCIAttemptJobs(ctx, project, run.ID, attempt, budget)
			if err != nil {
				return ciAttemptOutcome{}, ciReadFail(err)
			}
			row.FailedJobs = ciAttemptFailedJobs(run, jobs)
		} else {
			row.FailedJobs = ciFailedJobNames(ciFailedRunName(run))
		}
	}
	return ciAttemptOutcome{Attempt: row, Result: result}, nil
}

// fetchCICompletedRunAttempts reads attempts from firstAttempt through the
// run's current attempt. It finishes the run's reads once started.
func (m *module) fetchCICompletedRunAttempts(ctx context.Context, project Project, run ciRun, firstAttempt int, carried *ciCarriedRow, baseline ciBaselineInfo, budget *ciFetchBudget) ([]ciAttemptOutcome, error) {
	current := ciNormalizeRunAttempt(run.Attempt)
	run.Attempt = current
	if firstAttempt < 1 {
		firstAttempt = 1
	}
	skipIntermediate := carried == nil && !run.StartedAt.IsZero() && run.StartedAt.Before(baseline.Baseline)
	outcomes := make([]ciAttemptOutcome, 0)
	for attempt := firstAttempt; attempt <= current; attempt++ {
		if attempt < current {
			if skipIntermediate {
				continue
			}
			attemptRun, err := m.fetchCIAttempt(ctx, project, run.ID, attempt, budget)
			if err != nil {
				return nil, ciReadFail(err)
			}
			attemptRun.ID = run.ID
			attemptRun.Attempt = attempt
			if attemptRun.Commit == "" {
				attemptRun.Commit = run.Commit
			}
			if attemptRun.Status != "completed" {
				continue
			}
			outcome, err := m.buildCICompletedAttempt(ctx, project, attemptRun, attempt, carried, baseline, budget)
			if err != nil {
				return nil, err
			}
			outcomes = append(outcomes, outcome)
			continue
		}
		outcome, err := m.buildCICompletedAttempt(ctx, project, run, attempt, carried, baseline, budget)
		if err != nil {
			return nil, err
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

func ciCarriedPointer(state ciHistoryReadState, commit string) *ciCarriedRow {
	row, ok := state.carried[commit]
	if !ok {
		return nil
	}
	copied := row
	return &copied
}

// fetchCIHistoryStep2 reads the recent 100 push runs and handles new attempts
// on runs created before the recorded CI position that are not tracked.
func (m *module) fetchCIHistoryStep2(ctx context.Context, in roundInput, baseline ciBaselineInfo, budget *ciFetchBudget) (ciStep2Result, error) {
	if budget == nil {
		budget = newCIFetchBudget(m, in)
	}
	if budget.timedOut() {
		return ciStep2Result{}, nil
	}
	if baseline.State != ciBaselineValid {
		runs, complete, err := m.fetchCIRecentRuns(ctx, in.Project, budget)
		if err != nil {
			return ciStep2Result{}, ciReadFail(err)
		}
		return ciStep2Result{Runs: runs, Complete: complete}, nil
	}
	state, err := m.loadCIHistoryReadState(ctx, in.Project.ID)
	if err != nil {
		return ciStep2Result{}, err
	}
	runs, complete, err := m.fetchCIRecentRuns(ctx, in.Project, budget)
	if err != nil {
		return ciStep2Result{}, ciReadFail(err)
	}
	result := ciStep2Result{Runs: runs, Complete: complete}

	candidates := make([]ciRun, 0, len(runs))
	for _, run := range runs {
		if _, skip := state.unfinished[run.Commit]; skip {
			continue
		}
		if _, tracked := state.trackedByRun[run.ID]; tracked {
			continue
		}
		if !run.CreatedAt.Before(baseline.Since) {
			continue
		}
		run.Attempt = ciNormalizeRunAttempt(run.Attempt)
		candidates = append(candidates, run)
	}
	if len(candidates) == 0 {
		return result, nil
	}

	maxAttempts := make(map[int64]int, len(candidates))
	err = dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		for _, run := range candidates {
			max, loadErr := loadMaxCIAttempt(tx, in.Project.ID, run.ID)
			if loadErr != nil {
				return loadErr
			}
			maxAttempts[run.ID] = max
		}
		return nil
	})
	if err != nil {
		return ciStep2Result{}, err
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})

	for _, run := range candidates {
		maxAttempt := maxAttempts[run.ID]
		if run.Attempt <= maxAttempt {
			continue
		}
		if budget.timedOut() {
			break
		}
		if run.Status != "completed" {
			result.Tracked = append(result.Tracked, ciTrackedRow{
				Run:       run.ID,
				Commit:    run.Commit,
				CreatedAt: run.CreatedAt,
				TrackedAt: m.readNow(),
			})
			continue
		}
		carried := ciCarriedPointer(state, run.Commit)
		outcomes, fetchErr := m.fetchCICompletedRunAttempts(
			ctx, in.Project, run, maxAttempt+1, carried, baseline, budget,
		)
		if fetchErr != nil {
			return ciStep2Result{}, fetchErr
		}
		result.Attempts = append(result.Attempts, outcomes...)
	}
	return result, nil
}

func ciWaitingAttemptRow(run ciRun, state ciRunState) ciAttemptRow {
	row := ciAttemptRow{
		Run:        run.ID,
		Attempt:    ciNormalizeRunAttempt(run.Attempt),
		Commit:     run.Commit,
		CreatedAt:  run.CreatedAt,
		StartedAt:  run.StartedAt,
		FinishedAt: state.end,
		URL:        run.URL,
	}
	switch {
	case state.failed:
		row.Conclusion = "failure"
		row.FailedJobs = ciFailedJobNames(state.failedJobs...)
		if len(row.FailedJobs) == 0 {
			row.FailedJobs = ciFailedJobNames(ciFailedRunName(run))
		}
	case state.conclusion != "":
		row.Conclusion = state.conclusion
	}
	return row
}

func ciAttemptRowsEqual(a, b ciAttemptRow) bool {
	return a.Run == b.Run &&
		a.Attempt == b.Attempt &&
		a.Commit == b.Commit &&
		a.CreatedAt.Equal(b.CreatedAt) &&
		a.StartedAt.Equal(b.StartedAt) &&
		a.FinishedAt.Equal(b.FinishedAt) &&
		a.Conclusion == b.Conclusion &&
		a.URL == b.URL &&
		slices.Equal(a.FailedJobs, b.FailedJobs)
}

// fetchCIHistoryStep3 re-reads up to ten tracked runs in last-read order.
func (m *module) fetchCIHistoryStep3(ctx context.Context, in roundInput, baseline ciBaselineInfo, budget *ciFetchBudget) (ciStep3Result, error) {
	if baseline.State != ciBaselineValid {
		return ciStep3Result{}, nil
	}
	if budget == nil {
		budget = newCIFetchBudget(m, in)
	}
	state, err := m.loadCIHistoryReadState(ctx, in.Project.ID)
	if err != nil {
		return ciStep3Result{}, err
	}
	candidates := make([]ciTrackedRow, 0, ciTrackedBatchSize)
	for _, row := range state.tracked {
		if _, skip := state.unfinished[row.Commit]; skip {
			continue
		}
		candidates = append(candidates, row)
		if len(candidates) >= ciTrackedBatchSize {
			break
		}
	}
	if len(candidates) == 0 {
		return ciStep3Result{}, nil
	}

	var result ciStep3Result
	for _, row := range candidates {
		if budget.timedOut() {
			break
		}
		run, fetchErr := m.fetchCIRun(ctx, in.Project, row.Run, budget)
		if fetchErr != nil {
			if githubReadMissing(fetchErr) {
				result.Removed = append(result.Removed, row.Run)
				continue
			}
			return ciStep3Result{}, ciReadFail(fetchErr)
		}
		if run.ID == 0 {
			run.ID = row.Run
		}
		if run.Commit == "" {
			run.Commit = row.Commit
		}
		if run.CreatedAt.IsZero() {
			run.CreatedAt = row.CreatedAt
		}
		run.Attempt = ciNormalizeRunAttempt(run.Attempt)
		result.Runs = append(result.Runs, run)
		carried := ciCarriedPointer(state, run.Commit)

		switch run.Status {
		case "completed":
			maxAttempt, existsCurrent, infoErr := m.loadCIRunAttemptsInfo(ctx, in.Project.ID, row.Run, run.Attempt)
			if infoErr != nil {
				return ciStep3Result{}, infoErr
			}
			firstAttempt := maxAttempt + 1
			if run.Attempt <= maxAttempt && ciFailureConclusion(run.Conclusion) && existsCurrent {
				firstAttempt = run.Attempt
			}
			outcomes, attemptErr := m.fetchCICompletedRunAttempts(
				ctx, in.Project, run, firstAttempt, carried, baseline, budget,
			)
			if attemptErr != nil {
				return ciStep3Result{}, attemptErr
			}
			result.Attempts = append(result.Attempts, outcomes...)
			result.Removed = append(result.Removed, row.Run)
		case "waiting":
			jobs, jobsErr := m.fetchCIAttemptJobs(ctx, in.Project, row.Run, run.Attempt, budget)
			if jobsErr != nil {
				return ciStep3Result{}, ciReadFail(jobsErr)
			}
			run.Jobs = jobs
			runState, ok := ciRunStateOf(run)
			if ok && runState.ended {
				attemptRow := ciWaitingAttemptRow(run, runState)
				existing, exists, loadErr := m.loadCIAttemptAt(ctx, in.Project.ID, row.Run, run.Attempt)
				if loadErr != nil {
					return ciStep3Result{}, loadErr
				}
				if !exists || !ciAttemptRowsEqual(existing, attemptRow) {
					result.Attempts = append(result.Attempts, ciAttemptOutcome{
						Attempt: attemptRow,
						Result:  ciAttemptIsResult(attemptRow, baseline, carried),
					})
				}
			}
			result.LastRead = append(result.LastRead, ciTrackedLastRead{Run: row.Run, At: m.readNow()})
		default:
			result.LastRead = append(result.LastRead, ciTrackedLastRead{Run: row.Run, At: m.readNow()})
		}
	}
	return result, nil
}
