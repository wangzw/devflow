package external

import (
	"path"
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
