package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	github "github.com/wangzw/devflow/internal/external/github"
)

const (
	checkTriggerInitial = "initial"
	checkTriggerRetry   = "retry"

	checkSelfHostedJobLabel = "self-hosted"
)

type checkLifecycleStages struct{}

func (checkLifecycleStages) pollChecks(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	return stagePollChecks(ctx, s, arb, act, a, st, now)
}

func (checkLifecycleStages) schedule(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	return stageSchedule(ctx, s, arb, act, a, st, now)
}

func stagePollChecks(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.db == nil {
		return newInternalProblem(s, errors.New("train: database is not configured"))
	}
	if err := ctxErr(ctx); err != nil {
		return err
	}
	target := checkStageTarget(a, st)
	if target == "" {
		return nil
	}
	actor, err := checkStageActor(s, a, target)
	if err != nil {
		return err
	}
	if actor != nil && actor.target != "" {
		target = actor.target
	}
	now = now.UTC()
	repo := checkStageRepo(s, actor)

	open, err := s.store.openSegments(s.db, repo, target)
	if err != nil {
		return newStoreProblem(s, "loading open segments", err)
	}
	checking := make([]segmentRow, 0, len(open))
	for _, seg := range open {
		if seg.State == checkStateChecking && seg.Ended == nil {
			checking = append(checking, seg)
		}
	}
	if len(checking) == 0 {
		return nil
	}
	gh := s.githubFor(target)
	if gh == nil {
		return newProblemError(errorCodeGitHubError, "GitHub request failed", "GitHub client is not configured", nil, nil)
	}
	required, err := gh.RequiredChecks(ctx, target)
	if err != nil {
		if ctxErr := ctxErr(ctx); ctxErr != nil {
			return ctxErr
		}
		if checkLifecycleTransientGitHub(err) {
			logCheckLifecycleFailure(s, "loading required checks", target, err)
			return nil
		}
		return checkLifecycleGitHubProblem(s, err)
	}
	for _, seg := range checking {
		if err := ctxErr(ctx); err != nil {
			return err
		}
		if err := pollCheckingSegment(ctx, s, arb, act, actor, target, required, seg, st, now); err != nil {
			if ctxErr := ctxErr(ctx); ctxErr != nil {
				return ctxErr
			}
			if checkLifecycleTransientGitHub(err) {
				logCheckLifecycleFailure(s, "polling checks", target, err)
				continue
			}
			return err
		}
	}
	return nil
}

func pollCheckingSegment(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, target string, required github.RequiredChecks, seg segmentRow, st *tickState, now time.Time) error {
	gh := s.githubFor(target)
	if gh == nil {
		return newProblemError(errorCodeGitHubError, "GitHub request failed", "GitHub client is not configured", nil, nil)
	}
	repo := seg.Repo
	if repo == "" {
		repo = checkStageRepo(s, a)
	}
	pr := 0
	if seg.CheckPR != nil {
		pr = *seg.CheckPR
	}
	eval, err := evaluateSegmentChecks(ctx, gh, required, seg.Head, pr, seg.Branch)
	if err != nil {
		return err
	}

	requiredJobs := make(map[string]bool, len(eval.CheckRuns))
	for _, cr := range eval.CheckRuns {
		if cr.Name != "" {
			requiredJobs[cr.Name] = true
		}
	}
	planned := make([]checkObservationData, 0, len(eval.Runs))
	for _, obs := range eval.Runs {
		planned = append(planned, buildCheckObservationData(ctx, s, arb, gh, seg, obs, now, requiredJobs))
	}

	internalRunIDs := make(map[int64]int64, len(planned))
	active := true
	post := func(context.Context, commitResult) error {
		if !active || arb == nil {
			return nil
		}
		for _, data := range planned {
			arb.ObserveJobs(target, seg.ID, data.obs.Run.ID, data.obs.Jobs, now)
		}
		return nil
	}
	_, commitErr := a.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		if cancelErr := ctxErr(ctx); cancelErr != nil {
			return cancelErr
		}
		txNow := s.clockNow()
		cur, curFound, lookupErr := s.store.segmentByID(tx, repo, seg.ID)
		if lookupErr != nil {
			return lookupErr
		}
		if !curFound || cur.Ended != nil || cur.State != checkStateChecking {
			active = false
			return nil
		}
		suiteRunIDs := make(map[int64]int64, len(planned))
		skipSuites := make(map[int64]bool)
		for _, data := range planned {
			existing, runFound, runErr := s.store.runByGitHubAttempt(tx, repo, data.obs.Run.ID, data.attempt)
			if runErr != nil {
				return runErr
			}
			endedBeforeObservation := runFound && existing.Ended != nil && !data.finished
			row := data.row
			row.Repo = repo
			if row.SegmentID == 0 {
				row.SegmentID = seg.ID
			}
			if runFound {
				row.ID = existing.ID
				row.SegmentID = existing.SegmentID
				if existing.Ended != nil && !data.finished {
					row.Ended = existing.Ended
					row.Verdict = existing.Verdict
					row.Conclusion = existing.Conclusion
				}
				if updateErr := s.store.updateRun(tx, row); updateErr != nil {
					return updateErr
				}
			} else {
				row.ID = 0
				if insertErr := s.store.insertRun(tx, &row); insertErr != nil {
					return insertErr
				}
			}
			if row.ID > 0 && data.obs.Run.ID != 0 {
				internalRunIDs[data.obs.Run.ID] = row.ID
			}
			if row.ID > 0 && data.obs.Run.CheckSuiteID != 0 {
				suiteID := data.obs.Run.CheckSuiteID
				if endedBeforeObservation {
					if _, present := suiteRunIDs[suiteID]; !present {
						skipSuites[suiteID] = true
					}
				} else {
					suiteRunIDs[suiteID] = row.ID
					delete(skipSuites, suiteID)
				}
			}
			if !runFound {
				b.Add(checkRunStartedDraft(target, seg.ID, data, txNow))
			}
			wasFinished := runFound && existing.Ended != nil
			if data.finished && !wasFinished {
				b.Add(checkRunFinishedDraft(target, seg.ID, data, row, txNow))
			}
		}
		if upsertErr := upsertObservationCheckRuns(tx, s.store, repo, seg.ID, eval.CheckRuns, suiteRunIDs, skipSuites); upsertErr != nil {
			return upsertErr
		}
		cur.CheckWaitCount, cur.CheckWaitNames = checkWaitSummary(eval)
		if updateErr := s.store.updateSegment(tx, cur); updateErr != nil {
			return updateErr
		}
		return nil
	}, post)
	if commitErr != nil {
		return newStoreProblem(s, "recording check runs", commitErr)
	}
	if !active {
		return nil
	}

	switch eval.State {
	case checkStatePassed:
		return finalizeCheckPassed(ctx, s, arb, a, target, seg, st, eval, now)
	case checkStateFailed:
		stale, err := supersededRetryFailure(s, seg, eval)
		if err != nil {
			return newStoreProblem(s, "checking retry attempts", err)
		}
		if stale {
			return nil
		}
		return finalizeCheckFailed(ctx, s, arb, a, target, seg, st, eval, internalRunIDs, now)
	default:
		return nil
	}
}

func buildCheckObservationData(ctx context.Context, s *Service, arb failureArbiterRuntime, gh github.Client, seg segmentRow, obs runObservation, now time.Time, requiredJobs map[string]bool) checkObservationData {
	attempt := obs.Run.RunAttempt
	if attempt <= 0 {
		attempt = 1
	}
	failedJobs, failedTests := collectRunFailureDetails(ctx, s, gh, obs, requiredJobs)
	started := utcTimePtrIfSet(obs.Run.StartedAt)
	finished := workflowRunFinished(obs.Run)
	var ended *time.Time
	if finished {
		ended = workflowRunEndedAt(obs.Run, now)
	}
	verdict := checkVerdictOther
	if finished {
		verdict = checkConclusionVerdict(obs.Run.Conclusion)
	}
	repo := seg.Repo
	if repo == "" && s != nil {
		repo = s.repoKey()
	}
	row := runRow{
		Repo:        repo,
		SegmentID:   seg.ID,
		GitHubRunID: obs.Run.ID,
		RunAttempt:  attempt,
		URL:         obs.Run.URL,
		Started:     started,
		Ended:       ended,
		Verdict:     verdict,
		DemandJSON:  checkLifecycleDemandJSON(s, arb, obs.Jobs),
		Conclusion:  obs.Run.Conclusion,
		FailedJobs:  checkJSONStringList(failedJobs),
		FailedTests: checkJSONStringList(failedTests),
	}
	return checkObservationData{
		obs:         obs,
		attempt:     attempt,
		row:         row,
		started:     started,
		ended:       ended,
		finished:    finished,
		failedJobs:  failedJobs,
		failedTests: failedTests,
	}
}

func checkWaitSummary(eval checkEvaluation) (int, string) {
	if eval.State != checkStateChecking {
		return 0, ""
	}
	names := uniqueNonEmptyStrings(eval.PendingNames)
	count := eval.PendingCount
	if count < len(names) {
		count = len(names)
	}
	if len(names) == 0 {
		return count, ""
	}
	raw, err := json.Marshal(names)
	if err != nil {
		return count, ""
	}
	return count, string(raw)
}

func supersededRetryFailure(s *Service, seg segmentRow, eval checkEvaluation) (bool, error) {
	if s == nil || s.db == nil || len(eval.Failures) == 0 {
		return false, nil
	}
	repo := seg.Repo
	if repo == "" {
		repo = s.repoKey()
	}
	var rows []actionRow
	if err := s.db.Table("train_actions").
		Where("repo = ? AND kind = ?", repo, actionKindRerunFailedJobs).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return false, err
	}
	previousAttempts := make(map[int64]int)
	for _, row := range rows {
		if row.Status != string(actionPending) && row.Status != string(actionDone) {
			continue
		}
		intent, err := decodeActionIntent(row)
		if err != nil || intent.SegmentID != seg.ID || intent.RunID <= 0 || intent.PreviousAttempt <= 0 {
			continue
		}
		if intent.PreviousAttempt > previousAttempts[intent.RunID] {
			previousAttempts[intent.RunID] = intent.PreviousAttempt
		}
	}
	if len(previousAttempts) == 0 {
		return false, nil
	}
	for _, failure := range eval.Failures {
		if failure.Source != "check_run" || failure.WorkflowRunID <= 0 {
			return false, nil
		}
		previous, ok := previousAttempts[failure.WorkflowRunID]
		if !ok {
			return false, nil
		}
		attempt := 0
		for _, obs := range eval.Runs {
			if obs.Run.ID != failure.WorkflowRunID {
				continue
			}
			attempt = obs.Run.RunAttempt
			if attempt <= 0 {
				attempt = 1
			}
			break
		}
		if attempt == 0 || attempt > previous {
			return false, nil
		}
	}
	return true, nil
}

func checkRunStartedDraft(target string, segmentID int64, data checkObservationData, now time.Time) EventDraft {
	trigger := checkTriggerInitial
	if data.attempt > 1 {
		trigger = checkTriggerRetry
	}
	return EventDraft{
		Type: "run_started",
		At:   now,
		Payload: RunStartedPayload{
			Target:        target,
			SchemaVersion: storeEventSchemaVersion,
			SegmentID:     segmentID,
			RunID:         data.obs.Run.ID,
			RunURL:        data.obs.Run.URL,
			Trigger:       trigger,
			StartedAt:     utcTimeOrZero(data.obs.Run.StartedAt),
		},
	}
}

func checkRunFinishedDraft(target string, segmentID int64, data checkObservationData, row runRow, now time.Time) EventDraft {
	started := time.Time{}
	if data.started != nil {
		started = data.started.UTC()
	}
	ended := time.Time{}
	if data.ended != nil {
		ended = data.ended.UTC()
	}
	return EventDraft{
		Type: "run_finished",
		At:   now,
		Payload: RunFinishedPayload{
			Target:        target,
			SchemaVersion: storeEventSchemaVersion,
			SegmentID:     segmentID,
			RunID:         data.obs.Run.ID,
			RunURL:        data.obs.Run.URL,
			Verdict:       row.Verdict,
			Conclusion:    row.Conclusion,
			StartedAt:     started,
			EndedAt:       ended,
			FailedJobs:    nonNilStrings(data.failedJobs),
			FailedTests:   nonNilStrings(data.failedTests),
		},
	}
}

func finalizeCheckPassed(ctx context.Context, s *Service, arb failureArbiterRuntime, a *targetActor, target string, seg segmentRow, st *tickState, eval checkEvaluation, now time.Time) error {
	repo := seg.Repo
	if repo == "" {
		repo = checkStageRepo(s, a)
	}
	applied := false
	post := releaseReservationPostHook(arb, target, seg.ID, func() bool { return applied })
	_, commitErr := a.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		if cancelErr := ctxErr(ctx); cancelErr != nil {
			return cancelErr
		}
		txNow := s.clockNow()
		cur, found, lookupErr := s.store.segmentByID(tx, repo, seg.ID)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || cur.Ended != nil || cur.State != checkStateChecking {
			return nil
		}
		cur.State = checkStatePassed
		if updateErr := s.store.updateSegment(tx, cur); updateErr != nil {
			return updateErr
		}
		b.Add(EventDraft{
			Type: "segment_passed",
			At:   txNow,
			Payload: SegmentPassedPayload{
				Target:          target,
				SchemaVersion:   storeEventSchemaVersion,
				SegmentID:       seg.ID,
				RunIDs:          observedRunIDs(eval.Runs),
				AcceptedFailure: false,
				Reason:          "",
			},
		})
		applied = true
		return nil
	}, post)
	if commitErr != nil {
		return newStoreProblem(s, "recording passed check", commitErr)
	}
	if !applied {
		return nil
	}
	updateTickStateSegment(st, seg.ID, curSegmentState(checkStatePassed, nil, ""))
	return nil
}

func finalizeCheckFailed(ctx context.Context, s *Service, arb failureArbiterRuntime, a *targetActor, target string, seg segmentRow, st *tickState, eval checkEvaluation, internalRunIDs map[int64]int64, now time.Time) error {
	repo := seg.Repo
	if repo == "" {
		repo = checkStageRepo(s, a)
	}
	runs, err := s.store.runsForSegment(s.db, repo, seg.ID)
	if err != nil {
		return newStoreProblem(s, "loading run attempts", err)
	}
	attempts := 1
	for _, run := range runs {
		if run.RunAttempt > attempts {
			attempts = run.RunAttempt
		}
	}
	inputs := failedCheckInputs(eval.Failures, internalRunIDs)
	gh := s.githubFor(target)
	failure, rows, buildErr := buildSegmentFailure(ctx, s, gh, segmentFailureRef{
		SegmentID: int(seg.ID),
		Target:    seg.Target,
		Base:      seg.Base,
		Head:      seg.Head,
		Branch:    seg.Branch,
	}, inputs, attempts)
	if buildErr != nil {
		if isContextError(buildErr) || ctxErr(ctx) != nil {
			return contextProblem(s, buildErr)
		}
		return newInternalProblem(s, buildErr)
	}
	fullDiff := failure.DiffFiles
	if fullDiff == nil {
		fullDiff = []string{}
	}
	if failure.DiffFileCount > len(fullDiff) {
		if files, diffErr := diffNameOnly(ctx, s, seg.Base, seg.Head); diffErr == nil && len(files) > len(fullDiff) {
			fullDiff = files
		} else if diffErr != nil && (isContextError(diffErr) || ctxErr(ctx) != nil) {
			return contextProblem(s, diffErr)
		}
	}
	diffRaw, err := json.Marshal(fullDiff)
	if err != nil {
		return newInternalProblem(s, err)
	}
	diffJSON := string(diffRaw)
	applied := false
	var failedAt time.Time
	post := releaseReservationPostHook(arb, target, seg.ID, func() bool { return applied })
	_, commitErr := a.commitWithHooks(ctx, func(tx *gorm.DB, b *eventBatch) error {
		if cancelErr := ctxErr(ctx); cancelErr != nil {
			return cancelErr
		}
		txNow := s.clockNow()
		cur, found, lookupErr := s.store.segmentByID(tx, repo, seg.ID)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || cur.Ended != nil || cur.State != checkStateChecking {
			return nil
		}
		if deleteErr := s.store.deleteFailuresForSegment(tx, repo, seg.ID); deleteErr != nil {
			return deleteErr
		}
		for _, row := range rows {
			if insertErr := s.store.insertFailure(tx, repo, seg.ID, row, diffJSON, failure.DiffFileCount); insertErr != nil {
				return insertErr
			}
		}
		failedAt = txNow
		cur.State = checkStateFailed
		cur.FailedAt = &failedAt
		cur.DiffFiles = diffJSON
		if updateErr := s.store.updateSegment(tx, cur); updateErr != nil {
			return updateErr
		}
		b.Add(EventDraft{
			Type: "segment_failed",
			At:   txNow,
			Payload: SegmentFailedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     seg.ID,
				RunIDs:        failedRunIDs(eval.Failures),
				Failure:       failure,
			},
		})
		applied = true
		return nil
	}, post)
	if commitErr != nil {
		return newStoreProblem(s, "recording failed check", commitErr)
	}
	if !applied {
		return nil
	}
	updateTickStateSegment(st, seg.ID, curSegmentState(checkStateFailed, &failedAt, diffJSON))
	return nil
}

func curSegmentState(state string, failedAt *time.Time, diffFiles string) func(*segmentRow) {
	return func(row *segmentRow) {
		row.State = state
		row.FailedAt = failedAt
		row.DiffFiles = diffFiles
	}
}

func updateTickStateSegment(st *tickState, segmentID int64, mutate func(*segmentRow)) {
	if st == nil || mutate == nil {
		return
	}
	for i := range st.Open {
		if st.Open[i].ID == segmentID {
			mutate(&st.Open[i])
			return
		}
	}
}

func observedRunIDs(observations []runObservation) []int64 {
	ids := make([]int64, 0, len(observations))
	seen := make(map[int64]bool, len(observations))
	for _, obs := range observations {
		if obs.Run.ID == 0 || seen[obs.Run.ID] {
			continue
		}
		seen[obs.Run.ID] = true
		ids = append(ids, obs.Run.ID)
	}
	return ids
}

func failedRunIDs(failures []failedCheck) []int64 {
	ids := make([]int64, 0, len(failures))
	seen := make(map[int64]bool, len(failures))
	for _, fc := range failures {
		if fc.WorkflowRunID == 0 || seen[fc.WorkflowRunID] {
			continue
		}
		seen[fc.WorkflowRunID] = true
		ids = append(ids, fc.WorkflowRunID)
	}
	return ids
}

func collectRunFailureDetails(ctx context.Context, s *Service, gh github.Client, obs runObservation, requiredJobs map[string]bool) ([]string, []string) {
	failedJobs := make([]string, 0)
	failedTests := make([]string, 0)
	seenTests := make(map[string]bool)
	for _, job := range obs.Jobs {
		if !requiredJobs[job.Name] {
			continue
		}
		if checkConclusionVerdict(job.Conclusion) != checkVerdictFailed {
			continue
		}
		failedJobs = append(failedJobs, job.Name)
		if gh == nil || job.ID <= 0 || len(failedTests) >= evidenceMaxTests {
			continue
		}
		logText, err := gh.JobLog(ctx, job.ID, evidenceLogTailBytes)
		if err != nil {
			logCheckLifecycleFailure(s, "reading failed job log", job.Name, err)
			continue
		}
		for _, test := range extractFailedTests(logText) {
			if seenTests[test] {
				continue
			}
			seenTests[test] = true
			failedTests = append(failedTests, test)
			if len(failedTests) >= evidenceMaxTests {
				break
			}
		}
	}
	return failedJobs, failedTests
}

func workflowRunEndedAt(run github.WorkflowRun, now time.Time) *time.Time {
	if !run.UpdatedAt.IsZero() {
		ended := run.UpdatedAt.UTC()
		return &ended
	}
	if !run.StartedAt.IsZero() {
		ended := run.StartedAt.UTC()
		return &ended
	}
	ended := now.UTC()
	return &ended
}

func checkLifecycleDemandJSON(s *Service, arb failureArbiterRuntime, jobs []github.Job) string {
	labels := checkLifecycleSelfHostedLabels(s, arb)
	counts := make(map[string]int)
	conflict := false
	for _, job := range jobs {
		pool, ok := checkLifecycleJobPool(labels, job)
		if !ok {
			conflict = true
			break
		}
		counts[pool]++
	}
	if conflict {
		counts = make(map[string]int)
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func checkLifecycleSelfHostedLabels(s *Service, arb failureArbiterRuntime) []string {
	if arb != nil {
		return arb.SelfHostedLabels()
	}
	if s == nil {
		return nil
	}
	seen := make(map[string]bool, len(s.cfg.SelfHostedLabels))
	labels := make([]string, 0, len(s.cfg.SelfHostedLabels))
	for _, label := range s.cfg.SelfHostedLabels {
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		labels = append(labels, label)
	}
	return labels
}

func checkLifecycleJobPool(labels []string, job github.Job) (string, bool) {
	jobLabels := make(map[string]bool, len(job.Labels))
	for _, label := range job.Labels {
		jobLabels[label] = true
	}
	matched := make([]string, 0, 1)
	for _, configured := range labels {
		if jobLabels[configured] {
			matched = append(matched, configured)
		}
	}
	selfHosted := jobLabels[checkSelfHostedJobLabel] || len(matched) > 0
	if !selfHosted {
		return arbiterHostedPool, true
	}
	if len(matched) != 1 {
		return "", false
	}
	return matched[0], true
}

func utcTimeOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func stageReconcileExpired(ctx context.Context, s *Service, arb failureArbiterRuntime, target string) error {
	if s == nil || s.store == nil || s.db == nil || arb == nil || target == "" {
		return nil
	}
	candidates := arb.ExpiredCandidates(target)
	if len(candidates) == 0 {
		return nil
	}
	repo := s.repoKey()
	return arb.ReconcileExpired(target, candidates, s.clockNow, func(segmentID int) (bool, error) {
		if err := ctxErr(ctx); err != nil {
			return false, err
		}
		seg, found, err := s.store.segmentByID(s.db, repo, int64(segmentID))
		if err != nil {
			return false, newStoreProblem(s, "reconciling expired reservations", err)
		}
		return found && seg.Ended == nil && (seg.State == "checking" || seg.State == "accepted") && (seg.Target == "" || seg.Target == target), nil
	})
}

func stageSchedule(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, st *tickState, now time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.db == nil {
		return newInternalProblem(s, errors.New("train: database is not configured"))
	}
	if err := ctxErr(ctx); err != nil {
		return err
	}
	target := checkStageTarget(a, st)
	if target == "" {
		return nil
	}
	actor, err := checkStageActor(s, a, target)
	if err != nil {
		return err
	}
	if actor != nil && actor.target != "" {
		target = actor.target
	}
	repo := checkStageRepo(s, actor)
	now = now.UTC()

	row, found, err := s.store.targetByKey(s.db, repo, target)
	if err != nil {
		return newStoreProblem(s, "loading target", err)
	}
	if !found || row.InvalidAt != nil {
		return nil
	}
	if arb == nil {
		return nil
	}
	if reconcileErr := stageReconcileExpired(ctx, s, arb, target); reconcileErr != nil {
		return reconcileErr
	}
	admissions, err := s.collectScheduleAdmissions(ctx, arb, repo, s.clockNow())
	if err != nil {
		return err
	}
	return s.dispatchScheduleAdmissions(ctx, arb, act, actor, target, admissions, now)
}

func (s *Service) collectScheduleAdmissions(ctx context.Context, arb failureArbiterRuntime, repo string, now time.Time) ([]admission, error) {
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	targets, err := s.store.listTargets(s.db, repo)
	if err != nil {
		return nil, newStoreProblem(s, "listing targets", err)
	}
	for _, row := range targets {
		if row.Repo != repo || row.InvalidAt != nil {
			continue
		}
		if err := ctxErr(ctx); err != nil {
			return nil, err
		}
		open, err := s.store.openSegments(s.db, repo, row.Target)
		if err != nil {
			return nil, newStoreProblem(s, "loading open segments", err)
		}
		for _, seg := range open {
			if seg.State != "accepted" || seg.Ended != nil {
				continue
			}
			if row.Paused || (row.BrokenAt != nil && seg.Kind != "urgent") {
				continue
			}
			arb.Submit(segmentCandidate{
				Target:     row.Target,
				SegmentID:  int(seg.ID),
				Kind:       seg.Kind,
				AcceptedAt: seg.AcceptedAt.UTC(),
			})
		}
	}
	return arb.Admit(now), nil
}

func (s *Service) dispatchScheduleAdmissions(ctx context.Context, arb failureArbiterRuntime, act actionRuntime, currentActor *targetActor, currentTarget string, admissions []admission, now time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var firstErr error
	for i, adm := range admissions {
		if !adm.Granted {
			continue
		}
		if err := ctxErr(ctx); err != nil {
			releaseAdmissions(arb, admissions[i:])
			return err
		}
		if adm.Target == currentTarget && currentActor != nil {
			if err := startCheck(ctx, s, arb, act, currentActor, adm, now); err != nil {
				logCheckLifecycleFailure(s, "starting check", adm.Target, err)
				if firstErr == nil {
					firstErr = err
				}
			}
			continue
		}
		segmentActor, err := s.ensureActor(adm.Target)
		if err != nil {
			if arb != nil {
				arb.Release(adm.Target, adm.SegmentID)
			}
			if firstErr == nil {
				firstErr = newInternalProblem(s, err)
			}
			continue
		}
		if segmentActor == currentActor {
			if err := startCheck(ctx, s, arb, act, segmentActor, adm, now); err != nil {
				logCheckLifecycleFailure(s, "starting check", adm.Target, err)
				if firstErr == nil {
					firstErr = err
				}
			}
			continue
		}
		queued := adm
		if err := segmentActor.submit(func() error {
			if segmentActor.isStopping() {
				if arb != nil {
					arb.Release(queued.Target, queued.SegmentID)
				}
				return errActorStopped
			}
			if err := startCheck(context.WithoutCancel(ctx), s, arb, act, segmentActor, queued, now); err != nil {
				logCheckLifecycleFailure(s, "starting check", queued.Target, err)
				return err
			}
			return nil
		}); err != nil {
			if arb != nil {
				arb.Release(adm.Target, adm.SegmentID)
			}
			logCheckLifecycleFailure(s, "dispatching check", adm.Target, err)
			if firstErr == nil {
				firstErr = newInternalProblem(s, err)
			}
		}
	}
	return firstErr
}

func releaseAdmissions(arb failureArbiterRuntime, admissions []admission) {
	if arb == nil {
		return
	}
	for _, adm := range admissions {
		if adm.Granted {
			arb.Release(adm.Target, adm.SegmentID)
		}
	}
}

func startCheck(ctx context.Context, s *Service, arb failureArbiterRuntime, act actionRuntime, a *targetActor, adm admission, now time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.db == nil {
		return newInternalProblem(s, errors.New("train: database is not configured"))
	}
	if !adm.Granted {
		return nil
	}
	target := adm.Target
	if target == "" && a != nil {
		target = a.target
	}
	if target == "" || adm.SegmentID <= 0 {
		return nil
	}
	actor := a
	if actor == nil {
		var err error
		actor, err = s.ensureActor(target)
		if err != nil {
			if arb != nil {
				arb.Release(target, adm.SegmentID)
			}
			return newInternalProblem(s, err)
		}
	}
	if err := ctxErr(ctx); err != nil {
		if arb != nil {
			arb.Release(target, adm.SegmentID)
		}
		return err
	}
	if act == nil {
		if arb != nil {
			arb.Release(target, adm.SegmentID)
		}
		return newInternalProblem(s, errors.New("train: action executor is not configured"))
	}
	repo := checkStageRepo(s, actor)
	applied := false
	stale := false
	post := releaseReservationPostHook(arb, target, int64(adm.SegmentID), func() bool { return stale })
	_, commitErr := actor.commitWithHooks(ctx, func(tx *gorm.DB, _ *eventBatch) error {
		if s.isStopping() {
			stale = true
			return nil
		}
		seg, found, lookupErr := s.store.segmentByID(tx, repo, int64(adm.SegmentID))
		if lookupErr != nil {
			return lookupErr
		}
		if !found {
			stale = true
			return nil
		}
		if seg.Repo != "" && repo != "" && seg.Repo != repo {
			stale = true
			return nil
		}
		if seg.Target != "" && seg.Target != target {
			stale = true
			return nil
		}
		if seg.Ended != nil {
			stale = true
			return nil
		}
		if seg.State == checkStateChecking {
			return nil
		}
		if seg.State != "accepted" {
			stale = true
			return nil
		}
		targetRepo := repo
		if targetRepo == "" {
			targetRepo = seg.Repo
		}
		targetRow, targetFound, targetErr := s.store.targetByKey(tx, targetRepo, target)
		if targetErr != nil {
			return targetErr
		}
		if !targetFound || targetRow.InvalidAt != nil || targetRow.Paused || (failureTargetBroken(targetRow) && seg.Kind != "urgent") {
			stale = true
			return nil
		}
		seg.State = "checking"
		if updateErr := s.store.updateSegment(tx, seg); updateErr != nil {
			return updateErr
		}
		if _, enqueueErr := act.Enqueue(ctx, tx, repo, actionIntent{
			Kind:      actionKindCreateCheckRequest,
			Target:    target,
			SegmentID: seg.ID,
			Branch:    seg.Branch,
			Base:      seg.Base,
			Head:      seg.Head,
			Title:     checkRequestTitle(seg),
			Body:      checkRequestBody(seg),
		}); enqueueErr != nil {
			return enqueueErr
		}
		applied = true
		return nil
	}, post)
	if commitErr != nil {
		if arb != nil {
			arb.Release(target, adm.SegmentID)
		}
		return newStoreProblem(s, "starting check", commitErr)
	}
	if applied {
		act.Kick()
	}
	return nil
}

const (
	checkRequestTagMaxBytes   = 64
	checkRequestTitleMaxBytes = 256
	checkRequestTagEllipsis   = "…"
)

func checkRequestTitle(seg segmentRow) string {
	title := "Check merge segment " + seg.Branch
	if tag := cleanCheckRequestTag(seg.Tag); tag != "" {
		title = tag + " " + title
	}
	return truncateBytes(title, checkRequestTitleMaxBytes)
}

func cleanCheckRequestTag(tag string) string {
	tag = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, tag)
	tag = strings.Join(strings.Fields(tag), " ")
	if len(tag) > checkRequestTagMaxBytes {
		tag = truncateBytes(tag, checkRequestTagMaxBytes-len(checkRequestTagEllipsis)) + checkRequestTagEllipsis
	}
	return tag
}

func truncateBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

var checkRequestIssueTag = regexp.MustCompile(`^#[1-9][0-9]*$`)

func checkRequestBody(seg segmentRow) string {
	body := fmt.Sprintf("Check request for merge segment %d: %s..%s targeting %s", seg.ID, seg.Base, seg.Head, seg.Target)
	if tag := cleanCheckRequestTag(seg.Tag); checkRequestIssueTag.MatchString(tag) {
		body += "\nIssue: " + tag
	}
	return body
}

func createCheckRequestHandler(s *Service, arb failureArbiterRuntime) actionHandler {
	return func(ctx context.Context, _ *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		if s == nil || s.store == nil || s.db == nil {
			return actionResult{Error: "train: database is not configured", ErrorKind: "invalid-request"}, actionFailed, nil
		}
		intent, err := decodeActionIntent(row)
		if err != nil {
			return actionResult{Error: err.Error(), ErrorKind: "invalid-request"}, actionFailed, nil
		}
		repo := s.repoKey()
		if row.Repo != "" {
			repo = row.Repo
		}
		target := actionTarget(row, intent)
		if target == "" || intent.SegmentID <= 0 || strings.TrimSpace(intent.Branch) == "" || strings.TrimSpace(intent.Head) == "" {
			detail := "create_check_request intent requires target, segment_id, branch and head"
			if target != "" && intent.SegmentID > 0 {
				res := actionResult{Error: detail, ErrorKind: "invalid-request"}
				if revertErr := revertCheckStart(ctx, s, arb, target, intent.SegmentID); revertErr != nil {
					return res, actionPending, revertErr
				}
				return res, actionFailed, nil
			}
			return actionResult{Error: detail, ErrorKind: "invalid-request"}, actionFailed, nil
		}
		active, activeErr := checkActionSegmentActive(s, intent.SegmentID, target, intent.Head)
		if activeErr != nil {
			return actionResult{Error: activeErr.Error(), ErrorKind: "github-error"}, actionPending, activeErr
		}
		if prior := decodeActionResult(row.Result); prior.Number > 0 {
			return reconcileCreatedCheckRequest(ctx, s, arb, target, intent, prior)
		}
		if !active {
			return reconcileInactiveCheckRequest(ctx, s, arb, repo, target, intent, row)
		}
		gh := s.githubFor(target)
		if gh == nil {
			clientErr := errors.New("GitHub client is not configured")
			return actionResult{Error: clientErr.Error(), ErrorKind: "github-error"}, actionPending, clientErr
		}
		req := github.CheckRequest{
			HeadBranch: intent.Branch,
			BaseBranch: target,
			Title:      intent.Title,
			Body:       intent.Body,
			HeadSHA:    intent.Head,
		}
		ref, err := gh.EnsureCheckRequest(ctx, req)
		if err != nil {
			res, out, permanent := classifyCreateCheckRequestFailure(err)
			if permanent {
				if revertErr := revertCheckStart(ctx, s, arb, target, intent.SegmentID); revertErr != nil {
					return res, actionPending, revertErr
				}
			}
			return res, out, err
		}
		headSHA := ref.HeadSHA
		if headSHA == "" {
			headSHA = intent.Head
		}
		res := actionResult{Number: ref.Number, URL: ref.URL, HeadSHA: headSHA}
		if persistErr := persistCreateCheckRequestResult(context.WithoutCancel(ctx), s, row.ID, res); persistErr != nil {
			return res, actionPending, persistErr
		}
		if finalizeErr := finalizeCreatedCheckRequest(ctx, s, arb, target, intent, ref.Number); finalizeErr != nil {
			return res, actionPending, finalizeErr
		}
		return res, actionDone, nil
	}
}

func reconcileInactiveCheckRequest(ctx context.Context, s *Service, arb failureArbiterRuntime, repo, target string, intent actionIntent, row actionRow) (actionResult, actionOutcome, error) {
	gh := s.githubFor(target)
	if gh == nil {
		clientErr := errors.New("GitHub client is not configured")
		return actionResult{Error: clientErr.Error(), ErrorKind: "github-error"}, actionPending, clientErr
	}
	ref, found, err := gh.FindCheckRequest(ctx, intent.Branch, target)
	if err != nil {
		if releaseErr := releaseInactiveCheckRequestReservation(ctx, s, arb, repo, target, intent); releaseErr != nil {
			return actionResult{}, actionPending, releaseErr
		}
		res, out, _ := classifyCreateCheckRequestFailure(err)
		return res, out, err
	}
	if !found {
		if releaseErr := releaseInactiveCheckRequestReservation(ctx, s, arb, repo, target, intent); releaseErr != nil {
			return actionResult{}, actionPending, releaseErr
		}
		return actionResult{}, actionDone, nil
	}
	headSHA := ref.HeadSHA
	if headSHA == "" {
		headSHA = intent.Head
	}
	res := actionResult{Number: ref.Number, URL: ref.URL, HeadSHA: headSHA}
	if persistErr := persistCreateCheckRequestResult(context.WithoutCancel(ctx), s, row.ID, res); persistErr != nil {
		return res, actionPending, persistErr
	}
	if finalizeErr := finalizeCreatedCheckRequest(ctx, s, arb, target, intent, ref.Number); finalizeErr != nil {
		return res, actionPending, finalizeErr
	}
	return res, actionDone, nil
}

func releaseInactiveCheckRequestReservation(ctx context.Context, s *Service, arb failureArbiterRuntime, repo, target string, intent actionIntent) error {
	if arb == nil || !arb.TracksSegment(target, int(intent.SegmentID)) {
		return nil
	}
	release := false
	return modifyCheckSegmentTx(ctx, s, target, func(tx *gorm.DB) error {
		seg, found, lookupErr := s.store.segmentByID(tx, repo, intent.SegmentID)
		if lookupErr != nil {
			return lookupErr
		}
		release = checkSegmentReleaseNeeded(found, seg, false)
		return nil
	}, releaseReservationPostHook(arb, target, intent.SegmentID, func() bool { return release }))
}

func reconcileCreatedCheckRequest(ctx context.Context, s *Service, arb failureArbiterRuntime, target string, intent actionIntent, prior actionResult) (actionResult, actionOutcome, error) {
	if prior.HeadSHA == "" {
		prior.HeadSHA = intent.Head
	}
	prior.Error = ""
	prior.ErrorKind = ""
	prior.ConflictHead = ""
	if err := finalizeCreatedCheckRequest(ctx, s, arb, target, intent, prior.Number); err != nil {
		return prior, actionPending, err
	}
	return prior, actionDone, nil
}

func persistCreateCheckRequestResult(ctx context.Context, s *Service, actionID int64, res actionResult) error {
	if actionID <= 0 {
		return nil
	}
	act := s.failureActionExecutor()
	if act == nil {
		return nil
	}
	return act.writePendingResult(ctx, actionID, res)
}

func checkActionSegmentActive(s *Service, segmentID int64, target, head string) (bool, error) {
	if s == nil || s.store == nil || s.db == nil {
		return false, errors.New("train: database is not configured")
	}
	if segmentID <= 0 {
		return true, nil
	}
	seg, found, err := s.store.segmentByID(s.db, s.repoKey(), segmentID)
	if err != nil {
		return false, err
	}
	if !found || seg.Ended != nil || seg.State != checkStateChecking {
		return false, nil
	}
	if target != "" && seg.Target != "" && seg.Target != target {
		return false, nil
	}
	if head != "" && seg.Head != "" && seg.Head != head {
		return false, nil
	}
	return true, nil
}

func finalizeCreatedCheckRequest(ctx context.Context, s *Service, arb failureArbiterRuntime, target string, intent actionIntent, number int) error {
	if number <= 0 {
		return nil
	}
	act := s.failureActionExecutor()
	repo := s.repoKey()
	closeNeeded := false
	release := false
	err := modifyCheckSegmentTx(ctx, s, target, func(tx *gorm.DB) error {
		txNow := s.clockNow()
		seg, found, lookupErr := s.store.segmentByID(tx, repo, intent.SegmentID)
		if lookupErr != nil {
			return lookupErr
		}
		if found && seg.Repo != "" {
			repo = seg.Repo
		}
		release = checkSegmentReleaseNeeded(found, seg, false)
		active := found && seg.Ended == nil && seg.State == checkStateChecking &&
			(seg.Target == "" || target == "" || seg.Target == target) &&
			(seg.Head == "" || intent.Head == "" || seg.Head == intent.Head)
		if active {
			if seg.CheckPR != nil && *seg.CheckPR == number {
				return nil
			}
			return s.store.updateSegmentCheckPR(tx, repo, intent.SegmentID, number)
		}
		if found && seg.CheckPR != nil && *seg.CheckPR == number {
			return nil
		}
		inUse, claimsErr := activeSegmentClaimsCheckPR(s.store, tx, repo, target, number, "", "", intent.SegmentID)
		if claimsErr != nil {
			return claimsErr
		}
		if inUse {
			return nil
		}
		exists, existsErr := hasEquivalentCloseCheckAction(s, tx, repo, target, intent, number)
		if existsErr != nil {
			return existsErr
		}
		if exists {
			return nil
		}
		if _, enqueueErr := enqueueActionIntent(ctx, s, act, tx, repo, actionIntent{
			Kind:      actionKindCloseCheckRequest,
			Target:    target,
			SegmentID: intent.SegmentID,
			Number:    number,
			Branch:    intent.Branch,
			Head:      intent.Head,
		}, txNow); enqueueErr != nil {
			return enqueueErr
		}
		closeNeeded = true
		return nil
	}, releaseReservationPostHook(arb, target, intent.SegmentID, func() bool { return release }))
	if err != nil {
		return err
	}
	if closeNeeded && act != nil {
		act.Kick()
	}
	return nil
}

func hasEquivalentCloseCheckAction(s *Service, db *gorm.DB, repo, target string, intent actionIntent, number int) (bool, error) {
	var rows []actionRow
	if err := s.store.handle(db).Table("train_actions").
		Where("repo = ? AND target = ? AND kind = ?", repo, target, actionKindCloseCheckRequest).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return false, err
	}
	for i := range rows {
		existing, err := decodeActionIntent(rows[i])
		if err != nil {
			continue
		}
		if closeCheckIntentEquivalent(existing, intent, target, number) {
			return true, nil
		}
	}
	return false, nil
}

func closeCheckIntentEquivalent(existing, want actionIntent, target string, number int) bool {
	if existing.Number != number {
		return false
	}
	if existing.SegmentID > 0 && want.SegmentID > 0 && existing.SegmentID != want.SegmentID {
		return false
	}
	if existing.Target != "" && target != "" && existing.Target != target {
		return false
	}
	if existing.Branch != "" && want.Branch != "" && existing.Branch != want.Branch {
		return false
	}
	if existing.Head != "" && want.Head != "" && existing.Head != want.Head {
		return false
	}
	return true
}

func classifyCreateCheckRequestFailure(err error) (actionResult, actionOutcome, bool) {
	var ghErr *github.Error
	if errors.As(err, &ghErr) && ghErr != nil {
		res := actionResult{Error: ghErr.Error(), ErrorKind: "github-error"}
		switch ghErr.Kind {
		case github.Auth:
			res.ErrorKind = "auth-error"
			return res, actionFailed, true
		case github.Conflict:
			res.ErrorKind = "conflict"
			if ghErr.CurrentHead != "" {
				res.ConflictHead = ghErr.CurrentHead
			}
			return res, actionFailed, true
		case github.NotFound:
			res.ErrorKind = "not-found"
			return res, actionFailed, true
		case github.BranchProtected:
			res.ErrorKind = "branch-protected"
			return res, actionFailed, true
		case github.RateLimited:
			res.ErrorKind = "rate-limited"
			return res, "", false
		default:
			return res, "", false
		}
	}
	return actionResult{Error: err.Error(), ErrorKind: "github-error"}, "", false
}

func checkSegmentReleaseNeeded(found bool, seg segmentRow, revertedToAccepted bool) bool {
	if !found || seg.Ended != nil {
		return true
	}
	switch seg.State {
	case "passed", "failed":
		return true
	case checkStateChecking:
		return revertedToAccepted
	default:
		return false
	}
}

func releaseReservationPostHook(arb failureArbiterRuntime, target string, segmentID int64, release func() bool) commitPostHook {
	return func(context.Context, commitResult) error {
		if release != nil && release() && arb != nil {
			arb.Release(target, int(segmentID))
		}
		return nil
	}
}

func revertCheckStart(ctx context.Context, s *Service, arb failureArbiterRuntime, target string, segmentID int64) error {
	if segmentID <= 0 {
		return nil
	}
	repo := s.repoKey()
	release := false
	return modifyCheckSegmentTx(ctx, s, target, func(tx *gorm.DB) error {
		seg, found, lookupErr := s.store.segmentByID(tx, repo, segmentID)
		if lookupErr != nil {
			return lookupErr
		}
		if !found || seg.Ended != nil || seg.State != checkStateChecking {
			release = checkSegmentReleaseNeeded(found, seg, false)
			return nil
		}
		seg.State = "accepted"
		seg.CheckPR = nil
		if updateErr := s.store.updateSegment(tx, seg); updateErr != nil {
			return updateErr
		}
		release = true
		return nil
	}, releaseReservationPostHook(arb, target, segmentID, func() bool { return release }))
}

func modifyCheckSegmentTx(ctx context.Context, s *Service, target string, fn func(tx *gorm.DB) error, post commitPostHook) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return errors.New("train: service is nil")
	}
	if target != "" {
		if a, err := s.ensureActor(target); err == nil {
			result, commitErr := a.commitWithHooks(ctx, func(tx *gorm.DB, _ *eventBatch) error {
				return fn(tx)
			}, post)
			if commitErr != nil {
				return commitErr
			}
			return result.HookErr
		}
	}
	if s.db == nil {
		return errors.New("train: database is not configured")
	}
	if err := s.db.WithContext(ctx).Transaction(fn); err != nil {
		return err
	}
	if post != nil {
		return post(context.WithoutCancel(ctx), commitResult{})
	}
	return nil
}

func checkStageTarget(a *targetActor, st *tickState) string {
	if a != nil && a.target != "" {
		return a.target
	}
	if st != nil {
		return st.Target.Target
	}
	return ""
}

func checkStageActor(s *Service, a *targetActor, target string) (*targetActor, error) {
	if a != nil {
		return a, nil
	}
	if s == nil {
		return nil, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	actor, err := s.ensureActor(target)
	if err != nil {
		return nil, newInternalProblem(s, err)
	}
	return actor, nil
}

func checkStageRepo(s *Service, a *targetActor) string {
	if a != nil && a.repo != "" {
		return a.repo
	}
	if s != nil {
		return s.repoKey()
	}
	return ""
}

func checkLifecycleTransientGitHub(err error) bool {
	kind, ok := github.KindOf(err)
	return ok && (kind == github.GitHub || kind == github.RateLimited)
}

func checkLifecycleGitHubProblem(s *Service, err error) *apperr.Error {
	if err == nil {
		return nil
	}
	if isContextError(err) {
		return contextProblem(s, err)
	}
	return problemFromGitHub(err, "", "")
}

func logCheckLifecycleFailure(s *Service, action, target string, err error) {
	if s != nil && s.logger != nil && err != nil {
		s.logWarn("train check lifecycle failed", "action", action, "target", target, "error", err)
	}
}
