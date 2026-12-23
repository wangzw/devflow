package external

import (
	"context"
	"slices"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

const ciStep5RequestLimit = 20

// ciStep5Result is the fetched state from step 5: attempt rows read for the
// pending runs, tracked rows to keep with a new last read time or remove, and
// the set of run IDs fully consumed from the step 4 queue.
type ciStep5Result struct {
	Attempts []ciAttemptOutcome
	Runs     []ciRun
	LastRead []ciTrackedLastRead
	Removed  []int64
	Consumed map[int64]struct{}
	Requests int
}

func (r ciStep5Result) apply(w *snapshotWriter) error {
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

func (r ciStep5Result) applyTracking(w *snapshotWriter) error {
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

type ciStep5Candidate struct {
	run     ciRun
	tracked *ciTrackedRow
}

func (m *module) filterUnchangedCIOutcomes(ctx context.Context, id ProjectID, run int64, outcomes []ciAttemptOutcome) ([]ciAttemptOutcome, error) {
	if len(outcomes) == 0 {
		return outcomes, nil
	}
	existing := make([]*ciAttemptRow, len(outcomes))
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		for i, outcome := range outcomes {
			row, ok, err := loadCIAttempt(tx, id, run, outcome.Attempt.Attempt)
			if err != nil {
				return err
			}
			if ok {
				copied := row
				existing[i] = &copied
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]ciAttemptOutcome, 0, len(outcomes))
	for i, outcome := range outcomes {
		if existing[i] != nil && ciAttemptRowsEqual(*existing[i], outcome.Attempt) {
			continue
		}
		out = append(out, outcome)
	}
	return out, nil
}

// fetchCIHistoryStep5 consumes pending runs from step 4 and tracked runs from
// a carried round under the step 5 request and time budget.
func (m *module) fetchCIHistoryStep5(ctx context.Context, in roundInput, baseline ciBaselineInfo, budget *ciFetchBudget, pending []ciRun, tracked []ciTrackedRow) (ciStep5Result, error) {
	result := ciStep5Result{Consumed: make(map[int64]struct{})}
	if budget == nil {
		budget = newCIFetchBudget(m)
	}
	if len(pending) == 0 && len(tracked) == 0 {
		return result, nil
	}
	state, err := m.loadCIHistoryReadState(ctx, in.Project.ID)
	if err != nil {
		return ciStep5Result{}, err
	}
	var maxAttempts map[int64]int
	if err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		loaded, loadErr := loadCIMaxAttemptsByRun(tx, in.Project.ID)
		maxAttempts = loaded
		return loadErr
	}); err != nil {
		return ciStep5Result{}, err
	}

	seen := make(map[int64]struct{}, len(pending)+len(tracked))
	candidates := make([]ciStep5Candidate, 0, len(pending)+len(tracked))
	for _, run := range pending {
		if run.ID == 0 {
			continue
		}
		if _, ok := seen[run.ID]; ok {
			continue
		}
		seen[run.ID] = struct{}{}
		run.Attempt = ciNormalizeRunAttempt(run.Attempt)
		candidates = append(candidates, ciStep5Candidate{run: run})
	}
	for _, row := range tracked {
		if row.Run == 0 {
			continue
		}
		if _, ok := seen[row.Run]; ok {
			continue
		}
		seen[row.Run] = struct{}{}
		copied := row
		candidates = append(candidates, ciStep5Candidate{
			run:     ciRun{ID: row.Run, Commit: row.Commit, CreatedAt: row.CreatedAt, Attempt: 1},
			tracked: &copied,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].run.CreatedAt.Equal(candidates[j].run.CreatedAt) {
			return candidates[i].run.CreatedAt.Before(candidates[j].run.CreatedAt)
		}
		return candidates[i].run.ID < candidates[j].run.ID
	})

	previousCounting := budget.step5Counting
	budget.step5Counting = true
	baseRequests := budget.step5Requests
	defer func() {
		budget.step5Counting = previousCounting
	}()

	startedAny := false
	for _, candidate := range candidates {
		var carried *ciCarriedRow
		if candidate.tracked == nil {
			carried = ciCarriedPointer(state, candidate.run.Commit)
		}
		if startedAny {
			if budget.step5Requests-baseRequests >= ciStep5RequestLimit || budget.timedOut() {
				break
			}
		}
		startedAny = true

		if candidate.tracked != nil {
			row := *candidate.tracked
			run, fetchErr := m.fetchCIRun(ctx, in.Project, row.Run, budget)
			if fetchErr != nil {
				if githubReadMissing(fetchErr) {
					result.Removed = append(result.Removed, row.Run)
					result.Consumed[row.Run] = struct{}{}
					continue
				}
				return ciStep5Result{}, ciReadFail(fetchErr)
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
			carried = ciCarriedPointer(state, run.Commit)
			_, staged := state.unfinished[run.Commit]

			switch run.Status {
			case "completed":
				maxAttempt, existsCurrent, infoErr := m.loadCIRunAttemptsInfo(ctx, in.Project.ID, row.Run, run.Attempt)
				if infoErr != nil {
					return ciStep5Result{}, infoErr
				}
				firstAttempt := maxAttempt + 1
				reprocess := false
				if run.Attempt <= maxAttempt && ciFailureConclusion(run.Conclusion) && existsCurrent {
					firstAttempt = run.Attempt
					reprocess = true
				}
				outcomes, attemptErr := m.fetchCICompletedRunAttempts(
					ctx, in.Project, run, firstAttempt, carried, baseline, budget,
				)
				if attemptErr != nil {
					return ciStep5Result{}, attemptErr
				}
				if reprocess {
					outcomes, attemptErr = m.filterUnchangedCIOutcomes(ctx, in.Project.ID, row.Run, outcomes)
					if attemptErr != nil {
						return ciStep5Result{}, attemptErr
					}
				}
				for i := range outcomes {
					if staged {
						outcomes[i].Result = false
					}
				}
				result.Attempts = append(result.Attempts, outcomes...)
				result.Runs = append(result.Runs, run)
				result.Removed = append(result.Removed, row.Run)
				result.Consumed[row.Run] = struct{}{}
			case "waiting":
				jobs, jobsErr := m.fetchCIAttemptJobs(ctx, in.Project, row.Run, run.Attempt, budget)
				if jobsErr != nil {
					return ciStep5Result{}, ciReadFail(jobsErr)
				}
				run.Jobs = jobs
				result.Runs = append(result.Runs, run)
				runState, ok := ciRunStateOf(run)
				if ok && runState.ended {
					attemptRow := ciWaitingAttemptRow(run, runState)
					existing, exists, loadErr := m.loadCIAttemptAt(ctx, in.Project.ID, row.Run, run.Attempt)
					if loadErr != nil {
						return ciStep5Result{}, loadErr
					}
					if !exists || !ciAttemptRowsEqual(existing, attemptRow) {
						outcomeResult := ciAttemptIsResult(attemptRow, baseline, carried)
						if staged {
							outcomeResult = false
						}
						result.Attempts = append(result.Attempts, ciAttemptOutcome{
							Attempt: attemptRow,
							Result:  outcomeResult,
						})
					}
				}
				result.LastRead = append(result.LastRead, ciTrackedLastRead{Run: row.Run, At: m.readNow()})
				result.Consumed[row.Run] = struct{}{}
			default:
				result.Runs = append(result.Runs, run)
				result.LastRead = append(result.LastRead, ciTrackedLastRead{Run: row.Run, At: m.readNow()})
				result.Consumed[row.Run] = struct{}{}
			}
			continue
		}

		run := candidate.run
		_, staged := state.unfinished[run.Commit]
		switch run.Status {
		case "completed":
			maxAttempt := maxAttempts[run.ID]
			if run.Attempt <= maxAttempt {
				result.Runs = append(result.Runs, run)
				result.Consumed[run.ID] = struct{}{}
				continue
			}
			outcomes, attemptErr := m.fetchCICompletedRunAttempts(
				ctx, in.Project, run, maxAttempt+1, carried, baseline, budget,
			)
			if attemptErr != nil {
				return ciStep5Result{}, attemptErr
			}
			for i := range outcomes {
				if staged {
					outcomes[i].Result = false
				}
			}
			result.Attempts = append(result.Attempts, outcomes...)
			result.Runs = append(result.Runs, run)
			result.Consumed[run.ID] = struct{}{}
		case "waiting":
			jobs, jobsErr := m.fetchCIAttemptJobs(ctx, in.Project, run.ID, run.Attempt, budget)
			if jobsErr != nil {
				return ciStep5Result{}, ciReadFail(jobsErr)
			}
			run.Jobs = jobs
			result.Runs = append(result.Runs, run)
			runState, ok := ciRunStateOf(run)
			if ok && runState.ended {
				attemptRow := ciWaitingAttemptRow(run, runState)
				existing, exists, loadErr := m.loadCIAttemptAt(ctx, in.Project.ID, run.ID, run.Attempt)
				if loadErr != nil {
					return ciStep5Result{}, loadErr
				}
				if !exists || !ciAttemptRowsEqual(existing, attemptRow) {
					outcomeResult := ciAttemptIsResult(attemptRow, baseline, carried)
					if staged {
						outcomeResult = false
					}
					result.Attempts = append(result.Attempts, ciAttemptOutcome{
						Attempt: attemptRow,
						Result:  outcomeResult,
					})
				}
			}
			result.Consumed[run.ID] = struct{}{}
		default:
			result.Runs = append(result.Runs, run)
			result.Consumed[run.ID] = struct{}{}
		}
	}
	result.Requests = budget.step5Requests - baseRequests
	return result, nil
}

// ciHistoryRound combines the fetched steps of one CI round for a single
// write transaction: tracked updates, positions, attempts, changes, snapshot
// and failure state.
type ciHistoryRound struct {
	Target  string
	Step2   ciStep2Result
	Carried ciCarriedResult
	Step3   ciStep3Result
	Step4   ciStep4Result
	Step5   ciStep5Result
}

func (r ciHistoryRound) apply(w *snapshotWriter) error {
	if err := ciCheckTargetUnchanged(w, r.Target); err != nil {
		return err
	}
	preCarried, err := loadCICarriedMap(w.tx, w.project)
	if err != nil {
		return err
	}
	prePending, err := loadCICarriedPendingByCommit(w.tx, w.project)
	if err != nil {
		return err
	}
	if err = r.Carried.apply(w); err != nil {
		return err
	}
	if !r.Step4.RoundStart.IsZero() || r.Step4.ResetBaseline {
		if err = r.Step4.apply(w, r.Step5.Consumed); err != nil {
			return err
		}
	}
	if err = r.Step2.applyTracked(w); err != nil {
		return err
	}
	if err = r.Step3.applyTracking(w); err != nil {
		return err
	}
	if err = r.Step5.applyTracking(w); err != nil {
		return err
	}
	finishedCarried, deleteCarried, err := ciCarriedLifecycleAfter(w, preCarried, prePending)
	if err != nil {
		return err
	}
	attempts := make([]ciAttemptOutcome, 0, len(r.Step2.Attempts)+len(r.Step3.Attempts)+len(r.Step5.Attempts))
	attempts = append(attempts, r.Step2.Attempts...)
	attempts = append(attempts, r.Step3.Attempts...)
	attempts = append(attempts, r.Step5.Attempts...)
	currentRuns := make([]ciRun, 0, len(r.Step2.Runs)+len(r.Carried.Runs)+len(r.Step3.Runs)+len(r.Step4.Runs)+len(r.Step5.Runs))
	currentRuns = append(currentRuns, r.Step2.Runs...)
	currentRuns = append(currentRuns, r.Carried.Runs...)
	currentRuns = append(currentRuns, r.Step3.Runs...)
	currentRuns = append(currentRuns, r.Step4.Runs...)
	currentRuns = append(currentRuns, r.Step5.Runs...)
	plan := ciFoldPlan{
		Target:           r.Target,
		Attempts:         attempts,
		SnapshotRuns:     r.Step2.Runs,
		SnapshotComplete: r.Step2.Complete,
		SnapshotSkipped:  r.Step2.SnapshotSkipped,
		BaselineReset:    r.Step4.ResetBaseline,
		CurrentRuns:      currentRuns,
		CarriedFinished:  finishedCarried,
		DeleteCarried:    deleteCarried,
	}
	return plan.apply(w)
}

// ciFoldPlan contains everything needed to write the attempts of one CI round
// and update the current CI projection after processing its results.
type ciFoldPlan struct {
	Target           string
	Attempts         []ciAttemptOutcome
	SnapshotRuns     []ciRun
	SnapshotComplete bool
	SnapshotSkipped  bool
	BaselineReset    bool
	CurrentRuns      []ciRun
	CarriedFinished  []string
	DeleteCarried    []string
}

func ciMergeRunInfo(existing, next ciRun) ciRun {
	out := existing
	if next.Name != "" {
		out.Name = next.Name
	}
	if next.Path != "" {
		out.Path = next.Path
	}
	if next.Commit != "" {
		out.Commit = next.Commit
	}
	if next.URL != "" {
		out.URL = next.URL
	}
	if !next.CreatedAt.IsZero() {
		out.CreatedAt = next.CreatedAt
	}
	if !next.StartedAt.IsZero() {
		out.StartedAt = next.StartedAt
	}
	if next.Status != "" {
		out.Status = next.Status
	}
	if next.Conclusion != "" || next.Status == "completed" {
		out.Conclusion = next.Conclusion
	}
	if next.Attempt != 0 {
		out.Attempt = next.Attempt
	}
	if !next.UpdatedAt.IsZero() {
		out.UpdatedAt = next.UpdatedAt
	}
	if len(next.Jobs) > 0 {
		out.Jobs = next.Jobs
	}
	return out
}

func ciBuildCurrentRuns(runs []ciRun) map[int64]ciRun {
	out := make(map[int64]ciRun, len(runs))
	for _, run := range runs {
		if run.ID == 0 {
			continue
		}
		if existing, ok := out[run.ID]; ok {
			out[run.ID] = ciMergeRunInfo(existing, run)
			continue
		}
		out[run.ID] = run
	}
	return out
}

func ciStatesToRuns(states []ciRunSnapshotState) []ciRun {
	runs := make([]ciRun, len(states))
	for i := range states {
		runs[i] = states[i].run
	}
	return runs
}

func ciEarliestFailedState(states []ciRunSnapshotState) *ciRunSnapshotState {
	var earliest *ciRunSnapshotState
	for i := range states {
		state := &states[i]
		if !state.ended || !state.failed {
			continue
		}
		if earliest == nil {
			earliest = state
			continue
		}
		if !state.end.Equal(earliest.end) {
			if state.end.Before(earliest.end) {
				earliest = state
			}
			continue
		}
		if ciRunEarlier(state.run, earliest.run) {
			earliest = state
		}
	}
	return earliest
}

func ciFailedChangeOf(commit string, state *ciRunSnapshotState, result ciAttemptRow, round ciRound) (time.Time, TargetCIFailedData) {
	var failed []string
	var url string
	var at time.Time
	if state != nil {
		failed = ciFailedJobNames(state.failedJobs...)
		if len(failed) == 0 {
			failed = ciFailedJobNames(ciFailedRunName(state.run))
		}
		url = ciNonEmptyURL(state.url, state.run.URL)
		at = state.end
	}
	if len(failed) == 0 {
		failed = ciFailedJobNames(result.FailedJobs...)
	}
	if len(failed) == 0 {
		failed = ciFailedJobNames(ciFailedRunName(ciRun{
			ID: result.Run, Commit: commit, URL: result.URL,
		}))
	}
	if url == "" {
		url = ciNonEmptyURL(result.URL, round.URL)
	}
	if at.IsZero() {
		at = result.FinishedAt
	}
	if at.IsZero() {
		at = round.FinishedAt
	}
	return at, TargetCIFailedData{Commit: commit, Failed: failed, URL: url}
}

func ciMergeSnapshotRound(round ciRound, old *ciRound, announced int) ciRound {
	round.Announced = announced
	if old != nil {
		if old.Announced > round.Announced {
			round.Announced = old.Announced
		}
		if ciRoundKeepsStored(*old, round) {
			round.StartedAt = old.StartedAt
			round.FinishedAt = old.FinishedAt
			if round.Result == "" {
				round.Result = old.Result
				round.Failed = slices.Clone(old.Failed)
				round.URL = old.URL
			}
		}
	}
	return round
}

func ciSortRounds(rounds []ciRound) {
	sort.SliceStable(rounds, func(i, j int) bool {
		if !rounds[i].CreatedAt.Equal(rounds[j].CreatedAt) {
			return rounds[i].CreatedAt.Before(rounds[j].CreatedAt)
		}
		if rounds[i].Run != rounds[j].Run {
			return rounds[i].Run < rounds[j].Run
		}
		return rounds[i].Commit < rounds[j].Commit
	})
}

func ciLatestConclusiveRound(rounds []ciRound) (ciRound, bool) {
	for i := len(rounds) - 1; i >= 0; i-- {
		if rounds[i].Result == "passed" || rounds[i].Result == "failed" {
			return rounds[i], true
		}
	}
	return ciRound{}, false
}

func ciLatestConclusiveFromMap(rounds map[string]ciRound) (ciRound, bool) {
	list := make([]ciRound, 0, len(rounds))
	for _, round := range rounds {
		list = append(list, round)
	}
	ciSortRounds(list)
	return ciLatestConclusiveRound(list)
}

type ciAttemptKey struct {
	run     int64
	attempt int
}

func ciRunAttemptProcessed(run ciRun, attempts []ciAttemptRow) bool {
	if run.Commit == "" {
		return false
	}
	attempt := ciNormalizeRunAttempt(run.Attempt)
	for _, row := range attempts {
		if row.Run == run.ID && row.Attempt == attempt {
			return true
		}
	}
	return false
}

func ciRunWouldBeResult(run ciRun, baseline ciBaselineInfo, carried *ciCarriedRow) bool {
	row := ciAttemptRow{
		Run:        run.ID,
		Attempt:    ciNormalizeRunAttempt(run.Attempt),
		Commit:     run.Commit,
		CreatedAt:  run.CreatedAt,
		StartedAt:  run.StartedAt,
		FinishedAt: run.UpdatedAt,
		Conclusion: run.Conclusion,
		URL:        run.URL,
	}
	return ciAttemptIsResult(row, baseline, carried)
}

func ciRunHasEndedAttempt(attempts []ciAttemptRow, run int64) bool {
	latest := -1
	ended := false
	for _, attempt := range attempts {
		if attempt.Run != run || attempt.Attempt < latest {
			continue
		}
		latest = attempt.Attempt
		ended = !attempt.FinishedAt.IsZero()
	}
	return latest >= 0 && ended
}

func ciResultOutcomeLess(left, right ciAttemptOutcome) bool {
	l, r := left.Attempt, right.Attempt
	if !l.FinishedAt.Equal(r.FinishedAt) {
		return l.FinishedAt.Before(r.FinishedAt)
	}
	if l.Run != r.Run {
		return l.Run < r.Run
	}
	return l.Attempt < r.Attempt
}

func (p ciFoldPlan) apply(w *snapshotWriter) error {
	if err := ciCheckTargetUnchanged(w, p.Target); err != nil {
		return err
	}

	attemptByKey := make(map[ciAttemptKey]ciAttemptOutcome, len(p.Attempts))
	for _, outcome := range p.Attempts {
		attemptByKey[ciAttemptKey{run: outcome.Attempt.Run, attempt: outcome.Attempt.Attempt}] = outcome
	}
	attemptKeys := make([]ciAttemptKey, 0, len(attemptByKey))
	for key := range attemptByKey {
		attemptKeys = append(attemptKeys, key)
	}
	sort.Slice(attemptKeys, func(i, j int) bool {
		if attemptKeys[i].run != attemptKeys[j].run {
			return attemptKeys[i].run < attemptKeys[j].run
		}
		return attemptKeys[i].attempt < attemptKeys[j].attempt
	})
	for _, key := range attemptKeys {
		if err := w.SaveCIAttempt(attemptByKey[key].Attempt); err != nil {
			return err
		}
	}

	existingRounds, err := w.CIRounds()
	if err != nil {
		return err
	}
	oldByCommit := make(map[string]ciRound, len(existingRounds))
	for _, round := range existingRounds {
		oldByCommit[round.Commit] = round
	}
	carriedRows, err := loadCICarriedMap(w.tx, w.project)
	if err != nil {
		return err
	}
	keys, err := readPositionKeys(w.tx, w.project)
	if err != nil {
		return err
	}
	baseline := inspectCIBaseline(positionSnapshot(keys))
	attemptsCache := make(map[string][]ciAttemptRow)
	attemptsFor := func(commit string) ([]ciAttemptRow, error) {
		if rows, ok := attemptsCache[commit]; ok {
			return rows, nil
		}
		rows, loadErr := loadCIAttemptsByCommit(w.tx, w.project, commit)
		if loadErr != nil {
			return nil, loadErr
		}
		attemptsCache[commit] = rows
		return rows, nil
	}
	if len(p.CarriedFinished) > 0 {
		for _, commit := range p.CarriedFinished {
			carriedRow, ok := carriedRows[commit]
			if !ok || carriedRow.Listing != ciCarriedListingDone {
				continue
			}
			rows, loadErr := attemptsFor(commit)
			if loadErr != nil {
				return loadErr
			}
			for _, row := range rows {
				key := ciAttemptKey{run: row.Run, attempt: row.Attempt}
				rowCopy := carriedRow
				attemptByKey[key] = ciAttemptOutcome{
					Attempt: row,
					Result:  ciAttemptIsResult(row, baseline, &rowCopy),
				}
			}
		}
	}
	announced := make(map[string]int, len(oldByCommit)+len(carriedRows))
	for commit, old := range oldByCommit {
		announced[commit] = old.Announced
	}
	for commit, row := range carriedRows {
		if row.Announced > announced[commit] {
			announced[commit] = row.Announced
		}
	}
	failing, failingSince, err := w.CIFailing()
	if err != nil {
		return err
	}
	judgedText := w.Position(ciJudgedPositionKey)
	judged, deferredList, decodeErr := decodeCIJudgedState(judgedText)
	if decodeErr != nil {
		return ciReadReason("the recorded previous round is unrecognized")
	}
	deferred := make(map[ciAttemptKey]ciJudgedDeferredAttempt, len(deferredList))
	for _, item := range deferredList {
		key := ciAttemptKey{run: item.Run, attempt: item.Attempt}
		deferred[key] = item
	}
	recheck := w.Position(ciRecheckKey)
	recheckPending := recheck == ciRecheckPending

	currentRuns := ciBuildCurrentRuns(append(slices.Clone(p.SnapshotRuns), p.CurrentRuns...))
	carriedPending, err := loadCICarriedPendingByCommit(w.tx, w.project)
	if err != nil {
		return err
	}
	pendingCommits := make(map[string]struct{})
	for commit, row := range carriedRows {
		if ciCarriedListingUnfinished(row.Listing, carriedPending[commit]) {
			pendingCommits[commit] = struct{}{}
		}
	}
	changeRuns := make(map[int64]ciRun, len(currentRuns))
	for id, run := range currentRuns {
		if p.BaselineReset || run.Status != "completed" {
			changeRuns[id] = run
			continue
		}
		attempts, loadErr := attemptsFor(run.Commit)
		if loadErr != nil {
			return loadErr
		}
		if ciRunAttemptProcessed(run, attempts) {
			changeRuns[id] = run
			continue
		}
		var carried *ciCarriedRow
		if row, ok := carriedRows[run.Commit]; ok {
			copied := row
			carried = &copied
		}
		if !ciRunWouldBeResult(run, baseline, carried) {
			changeRuns[id] = run
			continue
		}
		if run.Commit != "" {
			pendingCommits[run.Commit] = struct{}{}
		}
		adjusted := run
		adjusted.Status = "in_progress"
		adjusted.Conclusion = ""
		changeRuns[id] = adjusted
	}
	readRunIDs := make(map[int64]struct{}, len(currentRuns))
	for id := range currentRuns {
		readRunIDs[id] = struct{}{}
	}
	trackedRows, err := loadCITracked(w.tx, w.project)
	if err != nil {
		return err
	}
	for _, row := range trackedRows {
		if row.Run == 0 || row.Commit == "" {
			continue
		}
		if _, read := readRunIDs[row.Run]; read {
			continue
		}
		if !row.LastReadAt.IsZero() {
			attempts, loadErr := attemptsFor(row.Commit)
			if loadErr != nil {
				return loadErr
			}
			if ciRunHasEndedAttempt(attempts, row.Run) {
				continue
			}
		}
		pendingCommits[row.Commit] = struct{}{}
	}
	deferredKeys := make([]ciAttemptKey, 0, len(deferred))
	for key := range deferred {
		deferredKeys = append(deferredKeys, key)
	}
	sort.Slice(deferredKeys, func(i, j int) bool {
		if deferredKeys[i].run != deferredKeys[j].run {
			return deferredKeys[i].run < deferredKeys[j].run
		}
		return deferredKeys[i].attempt < deferredKeys[j].attempt
	})
	for _, key := range deferredKeys {
		item := deferred[key]
		row, exists, loadErr := loadCIAttempt(w.tx, w.project, item.Run, item.Attempt)
		if loadErr != nil {
			return loadErr
		}
		if !exists {
			delete(deferred, key)
			continue
		}
		if _, pending := pendingCommits[row.Commit]; pending {
			continue
		}
		if _, present := attemptByKey[key]; present {
			delete(deferred, key)
			continue
		}
		var carried *ciCarriedRow
		if carriedRow, ok := carriedRows[row.Commit]; ok {
			copied := carriedRow
			carried = &copied
		}
		attemptByKey[key] = ciAttemptOutcome{
			Attempt: row,
			Result:  ciAttemptIsResult(row, baseline, carried),
		}
		delete(deferred, key)
	}
	finalRound := func(commit string) (ciRound, bool, error) {
		attempts, loadErr := attemptsFor(commit)
		if loadErr != nil {
			return ciRound{}, false, loadErr
		}
		states := ciRunStatesAt(commit, attempts, currentRuns, nil, nil)
		if len(states) == 0 {
			return ciRound{}, false, nil
		}
		round, ok := ciRoundForCommit(commit, ciStatesToRuns(states))
		if !ok {
			return ciRound{}, false, nil
		}
		return round, true, nil
	}

	computeRecentRounds := func(runsMap map[int64]ciRun) (map[string]ciRound, map[string]time.Time, error) {
		rounds := make(map[string]ciRound)
		failureTimes := make(map[string]time.Time)
		if p.SnapshotSkipped || len(p.SnapshotRuns) == 0 {
			return rounds, failureTimes, nil
		}
		type commitOrder struct {
			commit    string
			createdAt time.Time
			run       int64
		}
		orderByCommit := make(map[string]commitOrder)
		runIDsByCommit := make(map[string]map[int64]struct{})
		for _, run := range p.SnapshotRuns {
			commit := run.Commit
			if runIDsByCommit[commit] == nil {
				runIDsByCommit[commit] = make(map[int64]struct{})
			}
			runIDsByCommit[commit][run.ID] = struct{}{}
			info, ok := orderByCommit[commit]
			if !ok {
				orderByCommit[commit] = commitOrder{commit: commit, createdAt: run.CreatedAt, run: run.ID}
				continue
			}
			if run.CreatedAt.Before(info.createdAt) {
				info.createdAt = run.CreatedAt
			}
			if run.ID < info.run {
				info.run = run.ID
			}
			orderByCommit[commit] = info
		}
		commits := make([]commitOrder, 0, len(orderByCommit))
		for _, info := range orderByCommit {
			commits = append(commits, info)
		}
		sort.Slice(commits, func(i, j int) bool {
			if !commits[i].createdAt.Equal(commits[j].createdAt) {
				return commits[i].createdAt.Before(commits[j].createdAt)
			}
			if commits[i].run != commits[j].run {
				return commits[i].run < commits[j].run
			}
			return commits[i].commit < commits[j].commit
		})
		if !p.SnapshotComplete && len(commits) > 0 {
			commits = commits[1:]
		}
		for _, info := range commits {
			commit := info.commit
			attempts, loadErr := attemptsFor(commit)
			if loadErr != nil {
				return nil, nil, loadErr
			}
			states := ciRunStatesAt(commit, attempts, runsMap, runIDsByCommit[commit], nil)
			if len(states) == 0 {
				continue
			}
			runs := ciStatesToRuns(states)
			round, ok := ciRoundForCommit(commit, runs)
			if !ok {
				continue
			}
			rounds[commit] = round
			for _, state := range states {
				if !state.ended || !state.failed {
					continue
				}
				at := state.end
				if at.IsZero() {
					at = round.FinishedAt
				}
				current, exists := failureTimes[commit]
				if !exists || at.Before(current) {
					failureTimes[commit] = at
				}
			}
		}
		return rounds, failureTimes, nil
	}
	snapshotRounds, _, err := computeRecentRounds(currentRuns)
	if err != nil {
		return err
	}

	judgedValue := judgedText
	if recheckPending {
		recheckRounds, recheckFailureTimes, recheckErr := computeRecentRounds(changeRuns)
		if recheckErr != nil {
			return recheckErr
		}
		for commit := range pendingCommits {
			delete(recheckRounds, commit)
			delete(recheckFailureTimes, commit)
		}
		baseObservedFinish := make(map[string]time.Time, len(recheckRounds))
		for commit, round := range recheckRounds {
			baseObservedFinish[commit] = round.FinishedAt
		}
		base := make(map[string]ciRound, len(recheckRounds)+len(oldByCommit))
		for commit, round := range recheckRounds {
			var oldPtr *ciRound
			if old, ok := oldByCommit[commit]; ok {
				copied := old
				oldPtr = &copied
			}
			base[commit] = ciMergeSnapshotRound(round, oldPtr, announced[commit])
		}
		for commit, old := range oldByCommit {
			if _, pending := pendingCommits[commit]; pending {
				continue
			}
			if _, ok := base[commit]; ok || old.FinishedAt.IsZero() {
				continue
			}
			kept := old
			if announced[commit] > kept.Announced {
				kept.Announced = announced[commit]
			}
			base[commit] = kept
		}
		candidate, hasCandidate := ciLatestConclusiveFromMap(base)
		if !hasCandidate {
			if judgedValue == "" {
				judgedValue = ciNoJudgedRoundValue
			}
		} else if judged == nil || compareCIOrder(ciOrderOf(candidate), *judged) >= 0 {
			switch candidate.Result {
			case "failed":
				failedAt := recheckFailureTimes[candidate.Commit]
				if failedAt.IsZero() {
					failedAt = candidate.FinishedAt
				}
				if failing == nil || failing.Commit != candidate.Commit {
					failed := slices.Clone(candidate.Failed)
					if len(failed) == 0 {
						failed = ciFailedJobNames(ciFailedRunName(ciRun{
							ID: candidate.Run, Commit: candidate.Commit, URL: candidate.URL,
						}))
					}
					if err := w.Emit(ChangeTargetCIFailed, failedAt, TargetCIFailedData{
						Commit: candidate.Commit,
						Failed: failed,
						URL:    candidate.URL,
					}); err != nil {
						return err
					}
					if failing == nil {
						failingSince = failedAt
					}
				}
				roundCopy := candidate.CIRound
				roundCopy.Failed = slices.Clone(candidate.Failed)
				failing = &roundCopy
				order := ciOrderOf(candidate)
				judged = &order
			case "passed":
				if failing != nil {
					recoveredAt := candidate.FinishedAt
					if observed, ok := baseObservedFinish[candidate.Commit]; ok {
						recoveredAt = observed
					}
					if !failingSince.IsZero() && recoveredAt.Before(failingSince) {
						recoveredAt = failingSince
					}
					if err := w.Emit(ChangeTargetCIRecovered, recoveredAt, TargetCIRecoveredData{
						Commit: candidate.Commit,
					}); err != nil {
						return err
					}
					failing = nil
					failingSince = time.Time{}
				}
				order := ciOrderOf(candidate)
				judged = &order
			}
		}
	}

	resultByKey := make(map[ciAttemptKey]ciAttemptOutcome)
	for _, outcome := range attemptByKey {
		if outcome.Result {
			resultByKey[ciAttemptKey{run: outcome.Attempt.Run, attempt: outcome.Attempt.Attempt}] = outcome
		}
	}
	results := make([]ciAttemptOutcome, 0, len(resultByKey))
	for _, outcome := range resultByKey {
		results = append(results, outcome)
	}
	sort.SliceStable(results, func(i, j int) bool {
		return ciResultOutcomeLess(results[i], results[j])
	})

	resultCommits := make(map[string]struct{})
	for _, outcome := range results {
		attempt := outcome.Attempt
		commit := attempt.Commit
		key := ciAttemptKey{run: attempt.Run, attempt: attempt.Attempt}
		if _, pending := pendingCommits[commit]; pending {
			deferred[key] = ciJudgedDeferredAttempt{
				Run: attempt.Run, Attempt: attempt.Attempt, Commit: commit,
			}
			continue
		}
		delete(deferred, key)
		resultCommits[commit] = struct{}{}
		attempts, loadErr := attemptsFor(commit)
		if loadErr != nil {
			return loadErr
		}
		cutoff := attempt.FinishedAt
		states := ciRunStatesAt(commit, attempts, changeRuns, nil, &cutoff)
		if len(states) == 0 {
			continue
		}
		round, ok := ciRoundForCommit(commit, ciStatesToRuns(states))
		if !ok {
			continue
		}
		if ciRoundCompleted(round) && round.Attempt > announced[commit] {
			if err := w.Emit(ChangeTargetCIFinished, round.FinishedAt, TargetCIFinishedData{
				Commit:     commit,
				Attempt:    round.Attempt,
				StartedAt:  round.StartedAt,
				FinishedAt: round.FinishedAt,
			}); err != nil {
				return err
			}
			announced[commit] = round.Attempt
		}
		if round.Result != "failed" && round.Result != "passed" {
			continue
		}
		if judged != nil && compareCIOrder(ciOrderOf(round), *judged) < 0 {
			continue
		}
		if round.Result == "failed" {
			if failing == nil || failing.Commit != round.Commit {
				failState := ciEarliestFailedState(states)
				failedAt, failedData := ciFailedChangeOf(commit, failState, attempt, round)
				if err := w.Emit(ChangeTargetCIFailed, failedAt, failedData); err != nil {
					return err
				}
				if failing == nil {
					failingSince = failedAt
				}
			}
			roundCopy := round.CIRound
			roundCopy.Failed = slices.Clone(round.Failed)
			failing = &roundCopy
			order := ciOrderOf(round)
			judged = &order
			continue
		}
		if failing != nil {
			recoveredAt := attempt.FinishedAt
			if recoveredAt.IsZero() {
				recoveredAt = round.FinishedAt
			}
			if !failingSince.IsZero() && recoveredAt.Before(failingSince) {
				recoveredAt = failingSince
			}
			if err := w.Emit(ChangeTargetCIRecovered, recoveredAt, TargetCIRecoveredData{
				Commit: round.Commit,
			}); err != nil {
				return err
			}
			failing = nil
			failingSince = time.Time{}
		}
		order := ciOrderOf(round)
		judged = &order
	}

	desired := make(map[string]ciRound, len(snapshotRounds)+len(oldByCommit))
	for commit, round := range snapshotRounds {
		var oldPtr *ciRound
		if old, ok := oldByCommit[commit]; ok {
			copied := old
			oldPtr = &copied
		}
		desired[commit] = ciMergeSnapshotRound(round, oldPtr, announced[commit])
	}
	resultCommitList := make([]string, 0, len(resultCommits))
	for commit := range resultCommits {
		resultCommitList = append(resultCommitList, commit)
	}
	sort.Strings(resultCommitList)
	for _, commit := range resultCommitList {
		if _, ok := desired[commit]; ok {
			continue
		}
		round, ok, loadErr := finalRound(commit)
		if loadErr != nil {
			return loadErr
		}
		if !ok {
			continue
		}
		var oldPtr *ciRound
		if old, exists := oldByCommit[commit]; exists {
			copied := old
			oldPtr = &copied
		}
		desired[commit] = ciMergeSnapshotRound(round, oldPtr, announced[commit])
	}
	var removed []string
	for commit, old := range oldByCommit {
		if _, ok := desired[commit]; ok {
			continue
		}
		if p.SnapshotSkipped || !old.FinishedAt.IsZero() {
			kept := old
			if announced[commit] > kept.Announced {
				kept.Announced = announced[commit]
			}
			desired[commit] = kept
			continue
		}
		removed = append(removed, commit)
	}

	roundList := make([]ciRound, 0, len(desired))
	for _, round := range desired {
		roundList = append(roundList, round)
	}
	ciSortRounds(roundList)
	if err := w.PutCIRounds(roundList); err != nil {
		return err
	}
	if err := w.DeleteCIRounds(removed); err != nil {
		return err
	}
	for commit, row := range carriedRows {
		if announced[commit] > row.Announced {
			if err := syncCICarriedAnnounced(w.tx, w.project, commit, announced[commit]); err != nil {
				return err
			}
		}
	}
	if len(p.DeleteCarried) > 0 {
		trackedCounts, countErr := loadCITrackedCountByCommit(w.tx, w.project)
		if countErr != nil {
			return countErr
		}
		for _, commit := range p.DeleteCarried {
			row, ok := carriedRows[commit]
			if !ok || row.Listing != ciCarriedListingDone {
				continue
			}
			if trackedCounts[commit] > 0 {
				continue
			}
			if err := w.DeleteCICarried(commit); err != nil {
				return err
			}
		}
	}
	if err := w.SetCIFailing(failing, failingSince); err != nil {
		return err
	}
	switch {
	case judged != nil || len(deferred) > 0:
		encoded, encodeErr := encodeCIJudgedState(judged, deferred)
		if encodeErr != nil {
			return encodeErr
		}
		judgedValue = encoded
	case judgedText != "" && judgedText != ciNoJudgedRoundValue:
		judgedValue = ciNoJudgedRoundValue
	}
	if judgedValue != judgedText {
		if err := w.SetPosition(ciJudgedPositionKey, judgedValue); err != nil {
			return err
		}
	}
	if recheckPending {
		if err := w.SetPosition(ciRecheckKey, ""); err != nil {
			return err
		}
	}
	return nil
}
