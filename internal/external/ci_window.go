package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

const (
	ciWindowListMaxRequests = 10
	ciRunListCap            = ciPageSize * ciWindowListMaxRequests
	ciWindowMinSpan         = time.Second
	ciPositionOverlap       = 5 * time.Minute
)

type ciWindowState struct {
	Baseline ciBaselineInfo
	Recheck  string
}

func inspectCIWindowState(p positions) ciWindowState {
	return ciWindowState{
		Baseline: inspectCIBaseline(p),
		Recheck:  p.Get(ciRecheckKey),
	}
}

type ciWindowPosition struct {
	Since     time.Time
	Window    time.Time
	HasWindow bool
}

type ciWindowOutcomeKind int

const (
	ciWindowUnchanged ciWindowOutcomeKind = iota
	ciWindowShrunk
	ciWindowKept
	ciWindowFullyRead
)

// ciWindowOutcome describes what step 4 observed for the current interval.
// Pending lists the runs from a fully read interval that still need step 5.
type ciWindowOutcome struct {
	Kind    ciWindowOutcomeKind
	Start   time.Time
	End     time.Time
	NextEnd time.Time
	Pending []ciRun
}

// ciStep4Result is the fetched state from step 4: the runs of a fully read
// created interval, the tracked rows and step-5 queue they produce, and the
// position/window outcome to write with the round.
type ciStep4Result struct {
	Runs          []ciRun
	Tracked       []ciTrackedRow
	Pending       []ciRun
	Outcome       ciWindowOutcome
	Previous      ciWindowPosition
	RoundStart    time.Time
	Recheck       string
	ResetBaseline bool
	ResetAt       time.Time
}

// advanceCIWindowPosition is the pure step 7 position/window update for one
// round. consumed is the set of pending run IDs that step 5 fully consumed.
func advanceCIWindowPosition(current ciWindowPosition, roundStart time.Time, outcome ciWindowOutcome, consumed map[int64]struct{}) ciWindowPosition {
	switch outcome.Kind {
	case ciWindowShrunk:
		return ciWindowPosition{Since: current.Since, Window: outcome.NextEnd, HasWindow: true}
	case ciWindowKept:
		return ciWindowPosition{Since: current.Since, Window: outcome.End, HasWindow: true}
	case ciWindowFullyRead:
		return advanceCIFullyReadWindowPosition(current, roundStart, outcome, consumed)
	default:
		return current
	}
}

func advanceCIFullyReadWindowPosition(current ciWindowPosition, roundStart time.Time, outcome ciWindowOutcome, consumed map[int64]struct{}) ciWindowPosition {
	allConsumed := true
	anyConsumed := false
	var latest time.Time
	for _, run := range outcome.Pending {
		if _, ok := consumed[run.ID]; ok {
			anyConsumed = true
			if run.CreatedAt.After(latest) {
				latest = run.CreatedAt
			}
		} else {
			allConsumed = false
		}
	}
	if allConsumed {
		nextSince := outcome.End
		if outcome.End.Equal(roundStart) {
			nextSince = roundStart.Add(-ciPositionOverlap)
		}
		if nextSince.Before(current.Since) {
			nextSince = current.Since
		}
		return ciWindowPosition{Since: nextSince}
	}
	if anyConsumed {
		nextSince := current.Since
		if latest.After(nextSince) {
			nextSince = latest
		}
		return ciWindowPosition{Since: nextSince, Window: current.Window, HasWindow: current.HasWindow}
	}
	return current
}

func (r ciStep4Result) apply(w *snapshotWriter, consumed map[int64]struct{}) error {
	if r.ResetBaseline {
		keys, err := readPositionKeys(w.tx, w.project)
		if err != nil {
			return err
		}
		if inspectCIBaseline(positionSnapshot(keys)).State == ciBaselineValid {
			return nil
		}
		return writeCIBaseline(w.tx, w.project, r.ResetAt)
	}
	for _, row := range r.Tracked {
		if err := w.InsertCITracked(row); err != nil {
			return err
		}
	}
	keys, err := readPositionKeys(w.tx, w.project)
	if err != nil {
		return err
	}
	current := inspectCIBaseline(positionSnapshot(keys))
	if current.State != ciBaselineValid {
		return nil
	}
	previous := ciWindowPosition{Since: current.Since, Window: current.Window, HasWindow: current.HasWindow}
	if previous != r.Previous {
		return nil
	}
	next := advanceCIWindowPosition(previous, r.RoundStart, r.Outcome, consumed)
	if err := w.SetPosition(ciSinceKey, timeText(next.Since)); err != nil {
		return err
	}
	windowText := ""
	if next.HasWindow {
		windowText = timeText(next.Window)
	}
	return w.SetPosition(ciWindowKey, windowText)
}

func ciWindowSpanSeconds(start, end time.Time) time.Duration {
	startSec := start.UTC().Truncate(time.Second)
	endSec := end.UTC().Truncate(time.Second)
	if !endSec.After(startSec) {
		return 0
	}
	return endSec.Sub(startSec)
}

func ciWindowCanShrink(start, end time.Time) bool {
	return ciWindowSpanSeconds(start, end) > ciWindowMinSpan
}

func ciWindowMidpoint(start, end time.Time) time.Time {
	startSec := start.UTC().Truncate(time.Second)
	endSec := end.UTC().Truncate(time.Second)
	span := endSec.Sub(startSec)
	mid := startSec.Add(span / 2).Truncate(time.Second)
	if mid.Before(startSec.Add(ciWindowMinSpan)) {
		mid = startSec.Add(ciWindowMinSpan)
	}
	if !mid.Before(endSec) {
		mid = endSec.Add(-ciWindowMinSpan)
	}
	return mid
}

func ciWindowCreatedRange(start, end time.Time) string {
	return start.UTC().Truncate(time.Second).Format(time.RFC3339) + ".." +
		end.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func dedupeCIRuns(runs []ciRun) []ciRun {
	seen := make(map[int64]struct{}, len(runs))
	out := make([]ciRun, 0, len(runs))
	for _, run := range runs {
		if _, ok := seen[run.ID]; ok {
			continue
		}
		seen[run.ID] = struct{}{}
		out = append(out, run)
	}
	return out
}

func classifyCIWindowRuns(runs []ciRun, state ciHistoryReadState, maxAttempts map[int64]int, trackedAt time.Time) ([]ciTrackedRow, []ciRun) {
	tracked := make([]ciTrackedRow, 0)
	pending := make([]ciRun, 0)
	for _, run := range runs {
		if _, skip := state.unfinished[run.Commit]; skip {
			continue
		}
		if _, already := state.trackedByRun[run.ID]; already {
			continue
		}
		run.Attempt = ciNormalizeRunAttempt(run.Attempt)
		if run.Status != "completed" {
			tracked = append(tracked, ciTrackedRow{
				Run:       run.ID,
				Commit:    run.Commit,
				CreatedAt: run.CreatedAt,
				TrackedAt: trackedAt,
			})
			continue
		}
		if run.Attempt > maxAttempts[run.ID] {
			pending = append(pending, run)
		}
	}
	return tracked, pending
}

func (m *module) loadCIStep4RunState(ctx context.Context, id ProjectID) (ciHistoryReadState, map[int64]int, error) {
	state, err := m.loadCIHistoryReadState(ctx, id)
	if err != nil {
		return ciHistoryReadState{}, nil, err
	}
	var maxAttempts map[int64]int
	err = dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		loaded, loadErr := loadCIMaxAttemptsByRun(tx, id)
		maxAttempts = loaded
		return loadErr
	})
	return state, maxAttempts, err
}

type ciWindowListResult struct {
	Runs       []ciRun
	TotalCount int
	Complete   bool
	OverCap    bool
	Issued     int
}

func ciRunInWindow(run ciRun, start, end time.Time) bool {
	return !run.CreatedAt.Before(start) && !run.CreatedAt.After(end)
}

func (m *module) listCIWindowRuns(ctx context.Context, project Project, budget *ciFetchBudget, start, end time.Time, maxRequests int) (ciWindowListResult, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs"
	base := url.Values{
		"branch":   {project.Target},
		"event":    {"push"},
		"created":  {ciWindowCreatedRange(start, end)},
		"per_page": {strconv.Itoa(ciPageSize)},
	}
	var result ciWindowListResult
	for page := 1; ; page++ {
		if result.Issued >= maxRequests {
			return result, nil
		}
		if budget != nil && budget.timedOut() {
			return result, nil
		}
		query := cloneQuery(base)
		query.Set("page", strconv.Itoa(page))
		if budget != nil {
			budget.count(ciListRequest)
		}
		result.Issued++
		rawPage, err := readGitHubPage(ctx, m, path, query)
		if err != nil {
			return ciWindowListResult{}, err
		}
		var payload ciRunsPage
		if err := json.Unmarshal(rawPage.Body, &payload); err != nil {
			return ciWindowListResult{}, fmt.Errorf("failed to parse GitHub workflow run list: %w", err)
		}
		if page == 1 {
			result.TotalCount = payload.TotalCount
			if payload.TotalCount > ciRunListCap && ciWindowCanShrink(start, end) {
				result.OverCap = true
				return result, nil
			}
		}
		for _, item := range payload.Runs {
			run := ciRunOf(item)
			if !ciRunInWindow(run, start, end) {
				continue
			}
			result.Runs = append(result.Runs, run)
		}
		if len(payload.Runs) < ciPageSize {
			result.Complete = true
			return result, nil
		}
		if result.TotalCount <= ciRunListCap {
			if page*ciPageSize >= result.TotalCount {
				result.Complete = true
				return result, nil
			}
			continue
		}
		if page*ciPageSize >= ciRunListCap {
			result.Complete = true
			return result, nil
		}
	}
}

// fetchCIHistoryStep4 lists runs created in the current interval and records
// unfinished runs as tracked and completed runs with missing attempts for step 5.
func (m *module) fetchCIHistoryStep4(ctx context.Context, in roundInput, budget *ciFetchBudget) (ciStep4Result, error) {
	roundStart := in.startedAt
	if roundStart.IsZero() {
		roundStart = m.readNow()
	}
	roundStart = roundStart.UTC().Round(0)
	state := inspectCIWindowState(in.Positions)
	result := ciStep4Result{RoundStart: roundStart, Recheck: state.Recheck}
	baseline := state.Baseline
	if baseline.State != ciBaselineValid {
		result.ResetBaseline = true
		result.ResetAt = roundStart
		result.Outcome = ciWindowOutcome{Kind: ciWindowUnchanged}
		if baseline.State == ciBaselineBroken && !ciBaselineWarned(ctx) {
			warnCIBaseline(speedlog.FromContext(ctx), in.Project.Name, baseline)
		}
		return result, nil
	}
	result.Previous = ciWindowPosition{
		Since:     baseline.Since,
		Window:    baseline.Window,
		HasWindow: baseline.HasWindow,
	}
	if budget == nil {
		budget = newCIFetchBudget(m)
	}
	start := baseline.Since
	end := roundStart
	if baseline.HasWindow {
		end = baseline.Window
	}
	if roundStart.Before(start) {
		result.Outcome = ciWindowOutcome{Kind: ciWindowUnchanged, Start: start, End: end}
		return result, nil
	}
	if end.Before(start) {
		end = start
	}
	if !end.After(start) {
		result.Outcome = ciWindowOutcome{Kind: ciWindowUnchanged, Start: start, End: end}
		return result, nil
	}

	currentEnd := end
	issued := 0
	var listed ciWindowListResult
	for {
		remaining := ciWindowListMaxRequests - issued
		var err error
		listed, err = m.listCIWindowRuns(ctx, in.Project, budget, start, currentEnd, remaining)
		if err != nil {
			return ciStep4Result{}, ciReadFail(err)
		}
		issued += listed.Issued
		if listed.OverCap {
			currentEnd = ciWindowMidpoint(start, currentEnd)
			continue
		}
		if listed.Complete {
			break
		}
		outcome := ciWindowOutcome{Start: start, End: currentEnd}
		switch {
		case issued == 0:
			outcome.Kind = ciWindowUnchanged
		case listed.Issued == 0:
			outcome.Kind = ciWindowShrunk
			outcome.NextEnd = currentEnd
		case ciWindowCanShrink(start, currentEnd):
			outcome.Kind = ciWindowShrunk
			outcome.NextEnd = ciWindowMidpoint(start, currentEnd)
		default:
			outcome.Kind = ciWindowKept
		}
		result.Outcome = outcome
		return result, nil
	}

	result.Runs = dedupeCIRuns(listed.Runs)
	readState, maxAttempts, err := m.loadCIStep4RunState(ctx, in.Project.ID)
	if err != nil {
		return ciStep4Result{}, err
	}
	result.Tracked, result.Pending = classifyCIWindowRuns(result.Runs, readState, maxAttempts, m.readNow())
	result.Outcome = ciWindowOutcome{
		Kind:    ciWindowFullyRead,
		Start:   start,
		End:     currentEnd,
		Pending: result.Pending,
	}
	return result, nil
}
