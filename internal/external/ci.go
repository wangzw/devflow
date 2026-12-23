package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
)

const (
	ciPageSize           = 100
	ciJudgedPositionKey  = "ci.judged"
	ciNoJudgedRoundValue = "-"
	ciReadName           = "target branch CI"
)

type ciReadError struct {
	inner *readError
}

func (e *ciReadError) Error() string {
	return "cannot read " + ciReadName + ": " + e.inner.Reason
}

func (e *ciReadError) Unwrap() error {
	return e.inner
}

func ciReadFail(err error) error {
	if err == nil {
		return nil
	}
	var existing *ciReadError
	if errors.As(err, &existing) {
		return err
	}
	var readErr *readError
	if errors.As(err, &readErr) {
		return &ciReadError{inner: readErr}
	}
	wrapped := readFailed(ciReadName, err)
	var wrappedErr *readError
	if errors.As(wrapped, &wrappedErr) {
		return &ciReadError{inner: wrappedErr}
	}
	return wrapped
}

func ciReadReason(reason string) error {
	return &ciReadError{inner: &readError{What: ciReadName, Reason: reason}}
}

type ciJobCache struct {
	mu   sync.Mutex
	jobs map[ciJobCacheKey][]ciJob
}

type ciJobCacheKey struct {
	project   ProjectID
	run       int64
	attempt   int
	updatedAt time.Time
}

func newCIJobCache() *ciJobCache {
	return &ciJobCache{jobs: make(map[ciJobCacheKey][]ciJob)}
}

func ciCacheKeyOf(project ProjectID, run ciRun) ciJobCacheKey {
	return ciJobCacheKey{
		project:   project,
		run:       run.ID,
		attempt:   run.Attempt,
		updatedAt: run.UpdatedAt.UTC().Round(0),
	}
}

func (c *ciJobCache) get(key ciJobCacheKey) ([]ciJob, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	jobs, ok := c.jobs[key]
	if !ok {
		return nil, false
	}
	return slices.Clone(jobs), true
}

func (c *ciJobCache) retain(project ProjectID, runs []ciRun, fresh map[ciJobCacheKey][]ciJob) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := make(map[int64]ciJobCacheKey, len(runs))
	for _, run := range runs {
		current[run.ID] = ciCacheKeyOf(project, run)
	}
	for key := range c.jobs {
		if key.project != project {
			continue
		}
		if seen, ok := current[key.run]; !ok || seen != key {
			delete(c.jobs, key)
		}
	}
	for key, jobs := range fresh {
		c.jobs[key] = slices.Clone(jobs)
	}
}

type ciRunsPage struct {
	TotalCount int            `json:"total_count"`
	Runs       []ciRunPayload `json:"workflow_runs"`
}

type ciRunPayload struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	Path         string     `json:"path"`
	HeadSHA      string     `json:"head_sha"`
	HTMLURL      string     `json:"html_url"`
	Status       string     `json:"status"`
	Conclusion   *string    `json:"conclusion"`
	RunAttempt   int        `json:"run_attempt"`
	CreatedAt    *time.Time `json:"created_at"`
	RunStartedAt *time.Time `json:"run_started_at"`
	UpdatedAt    *time.Time `json:"updated_at"`
}

type ciJobsPage struct {
	Jobs []ciJobPayload `json:"jobs"`
}

type ciJobPayload struct {
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	CompletedAt *time.Time `json:"completed_at"`
}

func ciText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func ciTime(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.UTC().Round(0)
}

func ciRunOf(payload ciRunPayload) ciRun {
	return ciRun{
		ID:         payload.ID,
		Name:       payload.Name,
		Path:       payload.Path,
		Commit:     payload.HeadSHA,
		URL:        payload.HTMLURL,
		Status:     payload.Status,
		Conclusion: ciText(payload.Conclusion),
		Attempt:    payload.RunAttempt,
		CreatedAt:  ciTime(payload.CreatedAt),
		StartedAt:  ciTime(payload.RunStartedAt),
		UpdatedAt:  ciTime(payload.UpdatedAt),
	}
}

func ciJobOf(payload ciJobPayload) ciJob {
	return ciJob{
		Name:        payload.Name,
		Status:      payload.Status,
		Conclusion:  ciText(payload.Conclusion),
		CompletedAt: ciTime(payload.CompletedAt),
	}
}

func ciRunNeedsJobs(run ciRun) bool {
	if run.Status == "waiting" {
		return true
	}
	return run.Status == "completed" && ciFailureConclusion(run.Conclusion)
}

func (m *module) registerCIPart() {
	cache := newCIJobCache()
	m.register(part{
		source: SourceGitHub,
		name:   "ci",
		read: func(ctx context.Context, in roundInput) (apply, error) {
			return m.readCIPart(ctx, in, cache)
		},
	})
}

func (m *module) readCIPart(ctx context.Context, in roundInput, cache *ciJobCache) (apply, error) {
	baseline := inspectCIBaseline(in.Positions)
	var resetAt time.Time
	if baseline.State == ciBaselineBroken {
		warnCIBaseline(speedlog.FromContext(ctx), in.Project.Name, baseline)
		resetAt = m.clock.Now()
	}
	runs, complete, err := m.readCIRuns(ctx, in.Project)
	if err != nil {
		return nil, ciReadFail(err)
	}

	fresh := make(map[ciJobCacheKey][]ciJob)
	for i := range runs {
		run := &runs[i]
		if !ciRunNeedsJobs(*run) {
			continue
		}
		if run.Status == "completed" {
			key := ciCacheKeyOf(in.Project.ID, *run)
			if jobs, ok := cache.get(key); ok {
				run.Jobs = jobs
				continue
			}
			jobs, readErr := m.readCIJobs(ctx, in.Project, run.ID)
			if readErr != nil {
				return nil, ciReadFail(readErr)
			}
			run.Jobs = jobs
			fresh[key] = jobs
			continue
		}
		jobs, readErr := m.readCIJobs(ctx, in.Project, run.ID)
		if readErr != nil {
			return nil, ciReadFail(readErr)
		}
		run.Jobs = jobs
	}
	cache.retain(in.Project.ID, runs, fresh)

	rounds := ciRoundsOf(runs, complete)
	failureTimes := ciFailureTimes(runs)
	return func(w *snapshotWriter) error {
		if baseline.State == ciBaselineBroken {
			if err := writeCIBaseline(w.tx, w.project, resetAt); err != nil {
				return err
			}
		}
		return applyCIRounds(w, in, rounds, failureTimes)
	}, nil
}

// fetchCIHistoryRound fetches one CI history round in step order: recent
// runs, one carried row listing, tracked re-reads, created interval and
// pending attempts. All writes happen later in one transaction.
func (m *module) fetchCIHistoryRound(ctx context.Context, in roundInput) (ciHistoryRound, error) {
	baseline := inspectCIBaseline(in.Positions)
	budget := newCIFetchBudget(m, in)
	step2, err := m.fetchCIHistoryStep2(ctx, in, baseline, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	carried, err := m.fetchCIHistoryCarried(ctx, in, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	roundCtx := ctx
	if carried.Selected != nil {
		roundCtx = withCICarriedReadOverlay(ctx, &carried)
	}
	step3, err := m.fetchCIHistoryStep3(roundCtx, in, baseline, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	step4, err := m.fetchCIHistoryStep4(roundCtx, in, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	pendingTracked, err := m.loadCICarriedPendingTracked(roundCtx, in.Project.ID)
	if err != nil {
		return ciHistoryRound{}, err
	}
	step5, err := m.fetchCIHistoryStep5(roundCtx, in, baseline, budget, step4.Pending, pendingTracked)
	if err != nil {
		return ciHistoryRound{}, err
	}
	return ciHistoryRound{
		Target:  in.Project.Target,
		Step2:   step2,
		Carried: carried,
		Step3:   step3,
		Step4:   step4,
		Step5:   step5,
	}, nil
}

func (m *module) readCIRuns(ctx context.Context, project Project) ([]ciRun, bool, error) {
	query := url.Values{
		"branch":   {project.Target},
		"event":    {"push"},
		"per_page": {strconv.Itoa(ciPageSize)},
	}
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

func (m *module) readCIJobs(ctx context.Context, project Project, runID int64) ([]ciJob, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs/" + strconv.FormatInt(runID, 10) + "/jobs"
	query := url.Values{
		"filter":   {"latest"},
		"per_page": {strconv.Itoa(ciPageSize)},
	}
	var jobs []ciJob
	for {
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

func ciFailureTimes(runs []ciRun) map[string]time.Time {
	out := make(map[string]time.Time)
	for _, run := range runs {
		state, ok := ciRunStateOf(run)
		if !ok || !state.ended || !state.failed {
			continue
		}
		at := state.end.UTC().Round(0)
		current, exists := out[run.Commit]
		if !exists || at.Before(current) {
			out[run.Commit] = at
		}
	}
	return out
}

type ciRoundOrder struct {
	CreatedAt time.Time
	Run       int64
	Commit    string
}

func ciOrderOf(round ciRound) ciRoundOrder {
	return ciRoundOrder{CreatedAt: round.CreatedAt, Run: round.Run, Commit: round.Commit}
}

func compareCIOrder(a, b ciRoundOrder) int {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		return 1
	}
	if a.Run != b.Run {
		if a.Run < b.Run {
			return -1
		}
		return 1
	}
	switch {
	case a.Commit < b.Commit:
		return -1
	case a.Commit > b.Commit:
		return 1
	default:
		return 0
	}
}

type ciJudgedPayload struct {
	CreatedAt string `json:"created_at"`
	Run       int64  `json:"run"`
	Commit    string `json:"commit"`
}

func encodeCIJudged(round ciRound) (string, error) {
	encoded, err := json.Marshal(ciJudgedPayload{
		CreatedAt: timeText(round.CreatedAt),
		Run:       round.Run,
		Commit:    round.Commit,
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decodeCIJudged(text string) (ciRoundOrder, error) {
	var payload ciJudgedPayload
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return ciRoundOrder{}, err
	}
	createdAt, err := parseTimeText(payload.CreatedAt)
	if err != nil {
		return ciRoundOrder{}, err
	}
	return ciRoundOrder{CreatedAt: createdAt, Run: payload.Run, Commit: payload.Commit}, nil
}

func ciRoundCompleted(round ciRound) bool {
	return !round.FinishedAt.IsZero() && (round.Result == "passed" || round.Result == "failed")
}

func ciRoundKeepsStored(old, round ciRound) bool {
	return old.Attempt == round.Attempt &&
		old.Announced == old.Attempt &&
		old.Result != "none" &&
		round.Result != "none" &&
		!old.FinishedAt.IsZero()
}

func ciCheckTargetUnchanged(w *snapshotWriter, want string) error {
	target, _, _, err := w.Target()
	if err != nil {
		return err
	}
	if target != want {
		return ciReadReason(fmt.Sprintf("target branch changed from %q to %q while reading", want, target))
	}
	return nil
}

func applyCIRounds(w *snapshotWriter, in roundInput, rounds []ciRound, failureTimes map[string]time.Time) error {
	if err := ciCheckTargetUnchanged(w, in.Project.Target); err != nil {
		return err
	}

	existing, err := w.CIRounds()
	if err != nil {
		return err
	}
	carried, err := loadCICarriedAnnounced(w.tx, w.project)
	if err != nil {
		return err
	}
	oldByCommit := make(map[string]ciRound, len(existing))
	for _, round := range existing {
		oldByCommit[round.Commit] = round
	}
	observedByCommit := make(map[string]struct{}, len(rounds))
	for _, round := range rounds {
		observedByCommit[round.Commit] = struct{}{}
	}
	deletedSet := make(map[string]struct{})
	var deleted []string
	for _, old := range existing {
		if old.FinishedAt.IsZero() {
			if _, ok := observedByCommit[old.Commit]; !ok {
				deleted = append(deleted, old.Commit)
				deletedSet[old.Commit] = struct{}{}
			}
		}
	}
	if delErr := w.DeleteCIRounds(deleted); delErr != nil {
		return delErr
	}
	var earliest *ciRoundOrder
	for _, old := range existing {
		if _, ok := deletedSet[old.Commit]; ok {
			continue
		}
		order := ciOrderOf(old)
		if earliest == nil || compareCIOrder(order, *earliest) < 0 {
			copyOrder := order
			earliest = &copyOrder
		}
	}
	failing, failingSince, err := w.CIFailing()
	if err != nil {
		return err
	}

	observedFinished := make([]time.Time, len(rounds))
	merged := make([]ciRound, len(rounds))
	for i, round := range rounds {
		observedFinished[i] = round.FinishedAt
		if old, ok := oldByCommit[round.Commit]; ok {
			round.Announced = old.Announced
			if ciRoundKeepsStored(old, round) {
				round.StartedAt = old.StartedAt
				round.FinishedAt = old.FinishedAt
				if round.Result == "" {
					round.Result = old.Result
					round.Failed = slices.Clone(old.Failed)
					round.URL = old.URL
				}
			}
		}
		if carriedAnnounced, ok := carried[round.Commit]; ok && carriedAnnounced > round.Announced {
			round.Announced = carriedAnnounced
		}
		merged[i] = round
	}

	judgedText := w.Position(ciJudgedPositionKey)
	firstObservation := judgedText == ""
	var judged *ciRoundOrder
	if judgedText != "" && judgedText != ciNoJudgedRoundValue {
		order, decodeErr := decodeCIJudged(judgedText)
		if decodeErr != nil {
			return ciReadReason("the recorded previous round is unrecognized")
		}
		judged = &order
	}

	if firstObservation {
		for i := range merged {
			if ciRoundCompleted(merged[i]) {
				if _, ok := carried[merged[i].Commit]; ok {
					if merged[i].Announced < merged[i].Attempt {
						merged[i].Announced = merged[i].Attempt
					}
					continue
				}
				merged[i].Announced = merged[i].Attempt
			}
		}
	} else if earliest != nil {
		for i := range merged {
			if _, ok := oldByCommit[merged[i].Commit]; ok {
				continue
			}
			if !ciRoundCompleted(merged[i]) {
				continue
			}
			if compareCIOrder(ciOrderOf(merged[i]), *earliest) < 0 {
				if _, ok := carried[merged[i].Commit]; ok {
					if merged[i].Announced < merged[i].Attempt {
						merged[i].Announced = merged[i].Attempt
					}
					continue
				}
				merged[i].Announced = merged[i].Attempt
			}
		}
	}

	for i := range merged {
		round := &merged[i]
		if !ciRoundCompleted(*round) || round.Attempt <= round.Announced {
			continue
		}
		if err := w.Emit(ChangeTargetCIFinished, round.FinishedAt, TargetCIFinishedData{
			Commit:     round.Commit,
			Attempt:    round.Attempt,
			StartedAt:  round.StartedAt,
			FinishedAt: round.FinishedAt,
		}); err != nil {
			return err
		}
		round.Announced = round.Attempt
	}
	for _, round := range merged {
		if carriedAnnounced, ok := carried[round.Commit]; ok && round.Announced > carriedAnnounced {
			if err := syncCICarriedAnnounced(w.tx, w.project, round.Commit, round.Announced); err != nil {
				return err
			}
		}
	}
	if err := w.PutCIRounds(merged); err != nil {
		return err
	}

	candidateIndex := ciLatestConclusive(merged)
	positionText := judgedText
	if candidateIndex >= 0 {
		candidate := merged[candidateIndex]
		if ciCandidateNotOlder(candidate, judged) {
			recoveredAt := observedFinished[candidateIndex]
			if recoveredAt.IsZero() {
				recoveredAt = candidate.FinishedAt
			}
			newFailing, newSince, changed, judgeErr := ciApplyCandidate(w, candidate, failureTimes, recoveredAt, failing, failingSince)
			if judgeErr != nil {
				return judgeErr
			}
			if changed {
				if err := w.SetCIFailing(newFailing, newSince); err != nil {
					return err
				}
			}
			encoded, encodeErr := encodeCIJudged(candidate)
			if encodeErr != nil {
				return encodeErr
			}
			positionText = encoded
		}
	} else if firstObservation {
		positionText = ciNoJudgedRoundValue
	}
	if positionText != judgedText {
		if err := w.SetPosition(ciJudgedPositionKey, positionText); err != nil {
			return err
		}
	}
	return nil
}

func ciLatestConclusive(rounds []ciRound) int {
	for i := len(rounds) - 1; i >= 0; i-- {
		if rounds[i].Result == "passed" || rounds[i].Result == "failed" {
			return i
		}
	}
	return -1
}

func ciCandidateNotOlder(candidate ciRound, judged *ciRoundOrder) bool {
	if judged == nil {
		return true
	}
	return compareCIOrder(ciOrderOf(candidate), *judged) >= 0
}

func ciFailureTime(round ciRound, failureTimes map[string]time.Time) time.Time {
	if at, ok := failureTimes[round.Commit]; ok && !at.IsZero() {
		return at
	}
	return round.FinishedAt
}

func ciApplyCandidate(w *snapshotWriter, candidate ciRound, failureTimes map[string]time.Time, recoveredAt time.Time, failing *CIRound, failingSince time.Time) (*CIRound, time.Time, bool, error) {
	switch candidate.Result {
	case "failed":
		failedAt := ciFailureTime(candidate, failureTimes)
		if failing == nil || failing.Commit != candidate.Commit {
			if err := w.Emit(ChangeTargetCIFailed, failedAt, TargetCIFailedData{
				Commit: candidate.Commit,
				Failed: slices.Clone(candidate.Failed),
				URL:    candidate.URL,
			}); err != nil {
				return nil, time.Time{}, false, err
			}
			if failing == nil {
				failingSince = failedAt
			}
		}
		round := candidate.CIRound
		round.Failed = slices.Clone(candidate.Failed)
		return &round, failingSince, true, nil
	case "passed":
		if failing == nil {
			return failing, failingSince, false, nil
		}
		if !failingSince.IsZero() && recoveredAt.Before(failingSince) {
			recoveredAt = failingSince
		}
		if err := w.Emit(ChangeTargetCIRecovered, recoveredAt, TargetCIRecoveredData{
			Commit: candidate.Commit,
		}); err != nil {
			return nil, time.Time{}, false, err
		}
		return nil, time.Time{}, true, nil
	default:
		return failing, failingSince, false, nil
	}
}
