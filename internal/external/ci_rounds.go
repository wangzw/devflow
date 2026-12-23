package external

import (
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ciRun struct {
	ID                              int64
	Name, Path, Commit, URL         string
	Status, Conclusion              string
	Attempt                         int
	CreatedAt, StartedAt, UpdatedAt time.Time
	Jobs                            []ciJob
}

type ciJob struct {
	Name, Status, Conclusion string
	CompletedAt              time.Time
}

type ciRunState struct {
	run        ciRun
	ended      bool
	failed     bool
	conclusion string
	end        time.Time
	failedJobs []string
}

func ciRoundsOf(runs []ciRun, complete bool) []ciRound {
	byCommit := make(map[string][]ciRun)
	firstCreated := make(map[string]time.Time)
	firstRunID := make(map[string]int64)
	for _, run := range runs {
		byCommit[run.Commit] = append(byCommit[run.Commit], run)
		current, ok := firstCreated[run.Commit]
		if !ok || run.CreatedAt.Before(current) || (run.CreatedAt.Equal(current) && run.ID < firstRunID[run.Commit]) {
			firstCreated[run.Commit] = run.CreatedAt
			firstRunID[run.Commit] = run.ID
		}
	}

	commits := make([]string, 0, len(byCommit))
	for commit := range byCommit {
		commits = append(commits, commit)
	}
	sort.Slice(commits, func(i, j int) bool {
		left, right := commits[i], commits[j]
		if !firstCreated[left].Equal(firstCreated[right]) {
			return firstCreated[left].Before(firstCreated[right])
		}
		if firstRunID[left] != firstRunID[right] {
			return firstRunID[left] < firstRunID[right]
		}
		return left < right
	})
	if !complete && len(commits) > 0 {
		commits = commits[1:]
	}

	rounds := make([]ciRound, 0, len(commits))
	for _, commit := range commits {
		round, ok := ciRoundForCommit(commit, byCommit[commit])
		if !ok {
			continue
		}
		rounds = append(rounds, round)
	}
	sort.Slice(rounds, func(i, j int) bool {
		if !rounds[i].CreatedAt.Equal(rounds[j].CreatedAt) {
			return rounds[i].CreatedAt.Before(rounds[j].CreatedAt)
		}
		if rounds[i].Run != rounds[j].Run {
			return rounds[i].Run < rounds[j].Run
		}
		return rounds[i].Commit < rounds[j].Commit
	})
	return rounds
}

func ciRoundForCommit(commit string, runs []ciRun) (ciRound, bool) {
	states := make([]ciRunState, 0, len(runs))
	for _, run := range runs {
		state, ok := ciRunStateOf(run)
		if !ok {
			continue
		}
		states = append(states, state)
	}
	if len(states) == 0 {
		return ciRound{}, false
	}

	createdAt := states[0].run.CreatedAt
	firstID := states[0].run.ID
	attempt := states[0].run.Attempt
	for _, state := range states[1:] {
		if state.run.CreatedAt.Before(createdAt) {
			createdAt = state.run.CreatedAt
		}
		if state.run.ID < firstID {
			firstID = state.run.ID
		}
		if state.run.Attempt > attempt {
			attempt = state.run.Attempt
		}
	}

	var startedAt time.Time
	haveStarted := false
	for _, state := range states {
		if state.run.Attempt != attempt || state.run.StartedAt.IsZero() {
			continue
		}
		if !haveStarted || state.run.StartedAt.Before(startedAt) {
			startedAt = state.run.StartedAt
			haveStarted = true
		}
	}

	allEnded := true
	anyFailed := false
	anySuccess := false
	allConclusive := true
	var finishedAt time.Time
	haveFinished := false
	var earliestRun, earliestFailed *ciRunState
	failedNames := make(map[string]struct{})

	for i := range states {
		state := &states[i]
		if earliestRun == nil || ciRunEarlier(state.run, earliestRun.run) {
			earliestRun = state
		}
		if !state.ended {
			allEnded = false
			continue
		}
		if !haveFinished || state.end.After(finishedAt) {
			finishedAt = state.end
			haveFinished = true
		}
		if state.failed {
			anyFailed = true
			if earliestFailed == nil || ciFailedEarlier(state, earliestFailed) {
				earliestFailed = state
			}
			if len(state.failedJobs) == 0 {
				failedNames[ciFailedRunName(state.run)] = struct{}{}
			}
			for _, name := range state.failedJobs {
				failedNames[name] = struct{}{}
			}
			continue
		}
		switch state.conclusion {
		case "success":
			anySuccess = true
		case "skipped", "neutral":
		default:
			allConclusive = false
		}
	}

	round := ciRound{
		CIRound: CIRound{
			Commit:    commit,
			Attempt:   attempt,
			StartedAt: startedAt,
			URL:       earliestRun.run.URL,
		},
		CreatedAt: createdAt,
		Run:       firstID,
	}
	if !allEnded {
		finishedAt = time.Time{}
	}
	if anyFailed {
		round.Result = "failed"
		round.FinishedAt = finishedAt
		if earliestFailed != nil {
			round.URL = earliestFailed.run.URL
		}
		round.Failed = make([]string, 0, len(failedNames))
		for name := range failedNames {
			round.Failed = append(round.Failed, name)
		}
		sort.Strings(round.Failed)
		return round, true
	}
	round.FinishedAt = finishedAt
	if allEnded {
		if anySuccess && allConclusive {
			round.Result = "passed"
		} else {
			round.Result = "none"
		}
	}
	return round, true
}

func ciRunStateOf(run ciRun) (ciRunState, bool) {
	state := ciRunState{run: run}
	switch run.Status {
	case "completed":
		state.ended = true
		state.end = run.UpdatedAt
		if ciFailureConclusion(run.Conclusion) {
			state.failed = true
			state.failedJobs = ciFailedJobs(run.Jobs)
		} else {
			switch run.Conclusion {
			case "success", "skipped", "neutral":
				state.conclusion = run.Conclusion
			}
		}
		return state, true
	case "waiting":
		remaining := make([]ciJob, 0, len(run.Jobs))
		for _, job := range run.Jobs {
			if job.Status == "waiting" {
				continue
			}
			remaining = append(remaining, job)
		}
		if len(remaining) == 0 {
			if run.Attempt > 1 {
				state.ended = true
				state.end = run.UpdatedAt
				return state, true
			}
			return state, false
		}
		for _, job := range remaining {
			if job.Status != "completed" {
				return state, true
			}
		}
		state.ended = true
		for i, job := range remaining {
			if i == 0 || job.CompletedAt.After(state.end) {
				state.end = job.CompletedAt
			}
		}
		state.failedJobs = ciFailedJobs(remaining)
		if len(state.failedJobs) > 0 {
			state.failed = true
		} else {
			state.conclusion = "success"
		}
		return state, true
	default:
		return state, true
	}
}

func ciFailureConclusion(conclusion string) bool {
	switch conclusion {
	case "failure", "timed_out", "startup_failure":
		return true
	default:
		return false
	}
}

func ciFailedJobs(jobs []ciJob) []string {
	var names []string
	for _, job := range jobs {
		if job.Name == "" {
			continue
		}
		if job.Conclusion == "failure" || job.Conclusion == "timed_out" {
			names = append(names, job.Name)
		}
	}
	return names
}

func ciFailedEarlier(left, right *ciRunState) bool {
	if !left.end.Equal(right.end) {
		return left.end.Before(right.end)
	}
	return ciRunEarlier(left.run, right.run)
}

func ciFailedRunName(run ciRun) string {
	if run.Name != "" {
		return run.Name
	}
	trimmed := strings.TrimSuffix(run.Path, "/")
	if trimmed != "" {
		base := path.Base(trimmed)
		if base != "." && base != "/" && base != "" {
			return base
		}
	}
	return "run " + strconv.FormatInt(run.ID, 10)
}

func ciRunEarlier(left, right ciRun) bool {
	if !left.CreatedAt.Equal(right.CreatedAt) {
		return left.CreatedAt.Before(right.CreatedAt)
	}
	if left.ID != right.ID {
		return left.ID < right.ID
	}
	return left.URL < right.URL
}

// ciRunSnapshotState is one run's state at a point in time, derived from the
// stored attempts and the run's current GitHub state.
type ciRunSnapshotState struct {
	run        ciRun
	ended      bool
	failed     bool
	end        time.Time
	failedJobs []string
	url        string
}

func ciSyntheticAttemptJobs(names []string) []ciJob {
	if len(names) == 0 {
		return nil
	}
	jobs := make([]ciJob, 0, len(names))
	for _, name := range names {
		jobs = append(jobs, ciJob{Name: name, Status: "completed", Conclusion: "failure"})
	}
	return jobs
}

func ciNonEmptyURL(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// ciRunStatesAt computes each run's state at cutoff for one commit. A nil
// cutoff uses all known attempts and the current run state. Runs that did not
// exist yet, and waiting runs with only waiting jobs on attempt one, are
// omitted. Each run contributes at most one state: its latest attempt that
// existed by cutoff, ended or still in progress.
func ciRunStatesAt(commit string, attempts []ciAttemptRow, currentRuns map[int64]ciRun, allowed map[int64]struct{}, cutoff *time.Time) []ciRunSnapshotState {
	allowedRun := func(id int64) bool {
		if allowed == nil {
			return true
		}
		_, ok := allowed[id]
		return ok
	}

	rowsByRun := make(map[int64]map[int]ciAttemptRow)
	createdByRun := make(map[int64]time.Time)
	urlByRun := make(map[int64]string)
	for _, row := range attempts {
		if !allowedRun(row.Run) {
			continue
		}
		if rowsByRun[row.Run] == nil {
			rowsByRun[row.Run] = make(map[int]ciAttemptRow)
		}
		rowsByRun[row.Run][row.Attempt] = row
		if createdByRun[row.Run].IsZero() || (!row.CreatedAt.IsZero() && row.CreatedAt.Before(createdByRun[row.Run])) {
			createdByRun[row.Run] = row.CreatedAt
		}
		if urlByRun[row.Run] == "" {
			urlByRun[row.Run] = row.URL
		}
	}
	runIDs := make(map[int64]struct{}, len(rowsByRun))
	for id := range rowsByRun {
		runIDs[id] = struct{}{}
	}
	for id, cur := range currentRuns {
		if !allowedRun(id) || (cur.Commit != "" && cur.Commit != commit) {
			continue
		}
		runIDs[id] = struct{}{}
	}

	ids := make([]int64, 0, len(runIDs))
	for id := range runIDs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	states := make([]ciRunSnapshotState, 0, len(ids))
	for _, id := range ids {
		cur, hasCur := currentRuns[id]
		if hasCur && cur.Commit != "" && cur.Commit != commit {
			hasCur = false
		}
		createdAt := createdByRun[id]
		name, path, baseURL := "", "", urlByRun[id]
		if hasCur {
			if !cur.CreatedAt.IsZero() && (createdAt.IsZero() || cur.CreatedAt.Before(createdAt)) {
				createdAt = cur.CreatedAt
			}
			name, path = cur.Name, cur.Path
			if cur.URL != "" {
				baseURL = cur.URL
			}
		}
		rowMap := rowsByRun[id]
		stateByAttempt := make(map[int]ciRunSnapshotState)
		omit := make(map[int]struct{})

		for attempt, row := range rowMap {
			started := row.StartedAt
			if started.IsZero() {
				started = row.FinishedAt
			}
			if started.IsZero() {
				started = row.CreatedAt
			}
			if cutoff != nil {
				exists := false
				if !row.FinishedAt.IsZero() && !row.FinishedAt.After(*cutoff) {
					exists = true
				} else if !started.IsZero() && !started.After(*cutoff) {
					exists = true
				}
				if !exists {
					continue
				}
			}
			ended := !row.FinishedAt.IsZero() && (cutoff == nil || !row.FinishedAt.After(*cutoff))
			if !ended {
				stateByAttempt[attempt] = ciRunSnapshotState{
					run: ciRun{
						ID: id, Name: name, Path: path, Commit: commit, URL: ciNonEmptyURL(row.URL, baseURL),
						Status: "in_progress", Attempt: attempt, CreatedAt: createdAt,
						StartedAt: started, UpdatedAt: row.CreatedAt,
					},
					url: ciNonEmptyURL(row.URL, baseURL),
				}
				continue
			}
			failed := ciFailureConclusion(row.Conclusion)
			var failedJobs []string
			if failed {
				failedJobs = ciFailedJobNames(row.FailedJobs...)
			}
			url := ciNonEmptyURL(row.URL, baseURL)
			stateByAttempt[attempt] = ciRunSnapshotState{
				run: ciRun{
					ID: id, Name: name, Path: path, Commit: commit, URL: url,
					Status: "completed", Conclusion: row.Conclusion, Attempt: attempt, CreatedAt: createdAt,
					StartedAt: row.StartedAt, UpdatedAt: row.FinishedAt, Jobs: ciSyntheticAttemptJobs(failedJobs),
				},
				ended: true, failed: failed, end: row.FinishedAt, failedJobs: failedJobs, url: url,
			}
		}

		if hasCur {
			curAttempt := ciNormalizeRunAttempt(cur.Attempt)
			curStarted := cur.StartedAt
			if curStarted.IsZero() {
				curStarted = cur.CreatedAt
			}
			curExists := cutoff == nil
			if !curExists {
				curCreated := cur.CreatedAt
				if curCreated.IsZero() {
					curCreated = createdAt
				}
				if curCreated.IsZero() || !curCreated.After(*cutoff) {
					// An attempt beyond the first only exists from its start
					// time; a first attempt exists from run creation.
					if curAttempt <= 1 || curStarted.IsZero() || !curStarted.After(*cutoff) {
						curExists = true
					}
				}
			}
			if curExists {
				inProgress := ciRunSnapshotState{
					run: ciRun{
						ID: id, Name: name, Path: path, Commit: commit, URL: ciNonEmptyURL(cur.URL, baseURL),
						Status: "in_progress", Attempt: curAttempt, CreatedAt: createdAt,
						StartedAt: cur.StartedAt, UpdatedAt: cur.UpdatedAt,
					},
					url: ciNonEmptyURL(cur.URL, baseURL),
				}
				completedByT := false
				if cur.Status == "completed" {
					endedAt := cur.UpdatedAt
					completedByT = cutoff == nil || endedAt.IsZero() || !endedAt.After(*cutoff)
				}
				if completedByT {
					endedAt := cur.UpdatedAt
					startedAt := cur.StartedAt
					jobs := cur.Jobs
					if row, ok := rowMap[curAttempt]; ok && startedAt.IsZero() {
						startedAt = row.StartedAt
					}
					if ciFailureConclusion(cur.Conclusion) && len(ciFailedJobs(jobs)) == 0 {
						if row, ok := rowMap[curAttempt]; ok {
							jobs = append(slices.Clone(jobs), ciSyntheticAttemptJobs(row.FailedJobs)...)
						}
					}
					failedJobs := ciFailedJobNames(ciFailedJobs(jobs)...)
					stateByAttempt[curAttempt] = ciRunSnapshotState{
						run: ciRun{
							ID: id, Name: name, Path: path, Commit: commit, URL: ciNonEmptyURL(cur.URL, baseURL),
							Status: "completed", Conclusion: cur.Conclusion, Attempt: curAttempt, CreatedAt: createdAt,
							StartedAt: startedAt, UpdatedAt: endedAt, Jobs: jobs,
						},
						ended: true, failed: ciFailureConclusion(cur.Conclusion), end: endedAt,
						failedJobs: failedJobs, url: ciNonEmptyURL(cur.URL, baseURL),
					}
					delete(omit, curAttempt)
				} else {
					existing, hasRowState := stateByAttempt[curAttempt]
					if !hasRowState || !existing.ended {
						switch cur.Status {
						case "waiting":
							runState, ok := ciRunStateOf(cur)
							if !ok {
								omit[curAttempt] = struct{}{}
								delete(stateByAttempt, curAttempt)
							} else if runState.ended && (cutoff == nil || runState.end.IsZero() || !runState.end.After(*cutoff)) {
								failedJobs := ciFailedJobNames(runState.failedJobs...)
								conclusion := runState.conclusion
								if runState.failed {
									conclusion = "failure"
								}
								stateByAttempt[curAttempt] = ciRunSnapshotState{
									run: ciRun{
										ID: id, Name: name, Path: path, Commit: commit, URL: ciNonEmptyURL(cur.URL, baseURL),
										Status: "completed", Conclusion: conclusion, Attempt: curAttempt, CreatedAt: createdAt,
										StartedAt: cur.StartedAt, UpdatedAt: runState.end, Jobs: ciSyntheticAttemptJobs(failedJobs),
									},
									ended: true, failed: runState.failed, end: runState.end,
									failedJobs: failedJobs, url: ciNonEmptyURL(cur.URL, baseURL),
								}
							} else {
								stateByAttempt[curAttempt] = inProgress
							}
						default:
							stateByAttempt[curAttempt] = inProgress
						}
					}
				}
			}
		}

		maxAttempt := 0
		for attempt := range stateByAttempt {
			if attempt > maxAttempt {
				maxAttempt = attempt
			}
		}
		if _, omitted := omit[maxAttempt]; omitted && maxAttempt > 0 {
			continue
		}
		if maxAttempt == 0 {
			continue
		}
		state := stateByAttempt[maxAttempt]
		state.run.Attempt = maxAttempt
		states = append(states, state)
	}
	return states
}
