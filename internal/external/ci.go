package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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

func (m *module) registerCIPart() {
	m.register(part{
		source: SourceGitHub,
		name:   "ci",
		read:   m.readCIPart,
	})
}

func (m *module) readCIPart(ctx context.Context, in roundInput) (apply, error) {
	round, err := m.fetchCIHistoryRound(ctx, in)
	if err != nil {
		return nil, ciReadFail(err)
	}
	return round.apply, nil
}

// fetchCIHistoryRound fetches one CI history round in step order: recent
// runs, one carried row listing, tracked re-reads, created interval and
// pending attempts. All writes happen later in one transaction.
func (m *module) fetchCIHistoryRound(ctx context.Context, in roundInput) (ciHistoryRound, error) {
	baseline := inspectCIBaseline(in.Positions)
	roundCtx := ctx
	if baseline.State == ciBaselineBroken {
		warnCIBaseline(speedlog.FromContext(ctx), in.Project.Name, baseline)
		roundCtx = withCIBaselineWarned(ctx)
	}
	budget := newCIFetchBudget(m)
	step2, err := m.fetchCIHistoryStep2(roundCtx, in, baseline, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	carried, err := m.fetchCIHistoryCarried(roundCtx, in, budget)
	if err != nil {
		return ciHistoryRound{}, err
	}
	if carried.Selected != nil {
		roundCtx = withCICarriedReadOverlay(roundCtx, &carried)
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

type ciJudgedDeferredAttempt struct {
	Run     int64  `json:"run"`
	Attempt int    `json:"attempt"`
	Commit  string `json:"commit"`
}

type ciJudgedPayload struct {
	CreatedAt string                    `json:"created_at"`
	Run       int64                     `json:"run"`
	Commit    string                    `json:"commit"`
	Deferred  []ciJudgedDeferredAttempt `json:"deferred,omitempty"`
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

// decodeCIJudgedState parses the judged position together with attempts whose
// result changes were deferred while their commit still had unread runs.
func decodeCIJudgedState(text string) (*ciRoundOrder, []ciJudgedDeferredAttempt, error) {
	if text == "" || text == ciNoJudgedRoundValue {
		return nil, nil, nil
	}
	var payload ciJudgedPayload
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return nil, nil, err
	}
	var order *ciRoundOrder
	if payload.CreatedAt != "" || payload.Run != 0 || payload.Commit != "" {
		createdAt, err := parseTimeText(payload.CreatedAt)
		if err != nil {
			return nil, nil, err
		}
		order = &ciRoundOrder{CreatedAt: createdAt, Run: payload.Run, Commit: payload.Commit}
	}
	return order, payload.Deferred, nil
}

func encodeCIJudgedState(order *ciRoundOrder, deferred map[ciAttemptKey]ciJudgedDeferredAttempt) (string, error) {
	payload := ciJudgedPayload{}
	if order != nil {
		payload.CreatedAt = timeText(order.CreatedAt)
		payload.Run = order.Run
		payload.Commit = order.Commit
	}
	if len(deferred) > 0 {
		keys := make([]ciAttemptKey, 0, len(deferred))
		for key := range deferred {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].run != keys[j].run {
				return keys[i].run < keys[j].run
			}
			return keys[i].attempt < keys[j].attempt
		})
		payload.Deferred = make([]ciJudgedDeferredAttempt, 0, len(keys))
		for _, key := range keys {
			payload.Deferred = append(payload.Deferred, deferred[key])
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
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
