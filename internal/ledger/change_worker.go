package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	changeWorkerName            = "change-identity"
	changeRetryBackoff          = 30 * time.Second
	changeInvalidArgumentPrefix = "invalid-argument:"
)

// changeCalculator computes the canonical identity of base..tip.
type changeCalculator interface {
	ChangeIdentity(ctx context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error)
}

// changeIdentifiedNotifier records an event-identified change in the terminal
// write transaction. The event lifecycle work connects the final change-stream
// write here.
type changeIdentifiedNotifier interface {
	NotifyEventIdentified(tx *gorm.DB, change Change, at time.Time) error
}

type ledgerChangeIdentifiedNotifier struct{}

func (ledgerChangeIdentifiedNotifier) NotifyEventIdentified(tx *gorm.DB, change Change, at time.Time) error {
	w := &writer{tx: tx, at: at}
	_, err := w.appendChange(change)
	return err
}

type changeIdentifiedData struct {
	EventID EventID `json:"event_id"`
}

type changeWorker struct {
	s    *service
	loop *worker.Loop

	mu           sync.Mutex
	started      bool
	stopped      bool
	retryBackoff time.Duration
	scheduleCh   chan struct{}
	stopCh       chan struct{}
	stopOnce     sync.Once
	schedWG      sync.WaitGroup
}

func newChangeWorker(s *service) *changeWorker {
	return newChangeWorkerWithBackoff(s, changeRetryBackoff)
}

func newChangeWorkerWithBackoff(s *service, backoff time.Duration) *changeWorker {
	w := &changeWorker{
		s:            s,
		retryBackoff: backoff,
		scheduleCh:   make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
	}
	w.loop = worker.New(s.clock, worker.Options{
		Name:  changeWorkerName,
		Every: backoff,
	}, w.run)
	return w
}

func (w *changeWorker) start(ctx context.Context) error {
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return nil
	}
	w.started = true
	w.loop.Start(ctx)
	w.schedWG.Add(1)
	go func() {
		defer w.schedWG.Done()
		w.scheduleLoop(ctx)
	}()
	w.mu.Unlock()
	return nil
}

func (w *changeWorker) stop() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.stopOnce.Do(func() { close(w.stopCh) })
	w.loop.Stop()
	w.schedWG.Wait()
}

// scheduleNextRetry asks the scheduler to arm a wake at the earliest retry
// deadline. The loop's Every timer is measured from run start, so a failure
// recorded at completion time would otherwise miss the next tick and slip by a
// full interval.
func (w *changeWorker) scheduleNextRetry() {
	select {
	case w.scheduleCh <- struct{}{}:
	default:
	}
}

func (w *changeWorker) scheduleLoop(ctx context.Context) {
	var timer <-chan time.Time
	var timerAt time.Time
	for {
		select {
		case <-w.stopCh:
			return
		case <-ctx.Done():
			return
		case <-w.scheduleCh:
			if w.stopping() {
				return
			}
			dueAt, found, err := w.nextRetryDue(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			if !found {
				timer = nil
				timerAt = time.Time{}
				continue
			}
			now := w.s.clock.Now().UTC()
			if !dueAt.After(now) {
				timer = nil
				timerAt = time.Time{}
				w.loop.Wake()
				continue
			}
			if !timerAt.IsZero() && !timerAt.After(dueAt) {
				continue
			}
			timerAt = dueAt
			timer = w.s.clock.After(dueAt.Sub(now))
		case <-timer:
			timer = nil
			timerAt = time.Time{}
			w.loop.Wake()
		}
	}
}

func (w *changeWorker) stopping() bool {
	select {
	case <-w.stopCh:
		return true
	default:
		return false
	}
}

func (w *changeWorker) nextRetryDue(ctx context.Context) (time.Time, bool, error) {
	var due time.Time
	found := false
	err := dbtx.Read(ctx, w.s.db, func(tx *gorm.DB) error {
		rows, rowsErr := loadChangeCandidateRows(tx)
		if rowsErr != nil {
			return rowsErr
		}
		now := w.s.clock.Now().UTC()
		for _, row := range rows {
			if row.State != ChangeUnavailable || isInvalidArgumentDigest(row.Digest) {
				continue
			}
			at := now
			if parsed, ok := parseChangeUpdatedAt(row.UpdatedAt); ok {
				at = parsed.Add(w.retryBackoff)
			}
			if !found || at.Before(due) {
				due = at
				found = true
			}
		}
		return nil
	})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("ledger: finding next change identity retry: %w", err)
	}
	return due, found, nil
}

func (w *changeWorker) wake() {
	w.loop.Wake()
}

func (w *changeWorker) idle() bool {
	w.mu.Lock()
	started, stopped := w.started, w.stopped
	w.mu.Unlock()
	if !started || stopped {
		return true
	}
	if !w.loop.Idle() {
		return false
	}
	return !w.hasRunnableWork(w.s.clock.Now().UTC())
}

func (s *service) wakeChanges() {
	if s.changes != nil {
		s.changes.wake()
	}
}

type changeJob struct {
	input changeInput
}

type changeCandidateRow struct {
	EventID   EventID     `gorm:"column:event_id"`
	State     ChangeState `gorm:"column:state"`
	Version   int         `gorm:"column:version"`
	Rules     string      `gorm:"column:rules"`
	Digest    string      `gorm:"column:digest"`
	UpdatedAt string      `gorm:"column:updated_at"`
}

func (w *changeWorker) run(ctx context.Context) error {
	if w.s.changeCalculator == nil {
		return fmt.Errorf("ledger: change identity worker has no calculator")
	}
	jobs, err := w.loadJobs(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	for _, job := range jobs {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if job.input.missingCommit() {
			if err := w.writeNoCommits(ctx, job.input); err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return err
			}
			continue
		}
		identity, calcErr := w.s.changeCalculator.ChangeIdentity(
			ctx, job.input.ProjectID, job.input.Base, job.input.Tip,
		)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if calcErr != nil {
			if changeCalculationCancelled(calcErr) {
				return calcErr
			}
			if err := w.writeCalculationFailure(ctx, job.input, calcErr); err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return err
			}
			continue
		}
		if err := w.writeReady(ctx, job.input, identity); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	}
	w.scheduleNextRetry()
	return nil
}

func (w *changeWorker) loadJobs(ctx context.Context) ([]changeJob, error) {
	now := w.s.clock.Now().UTC()
	var jobs []changeJob
	err := dbtx.Write(ctx, w.s.db, func(tx *gorm.DB) error {
		rows, err := loadChangeCandidateRows(tx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			switch row.State {
			case ChangeReady:
				if row.Version == external.ChangeIdentityVersion && row.Rules == external.ChangeIdentityRules {
					continue
				}
				input, found, inputErr := deriveChangeInput(tx, row.EventID)
				if inputErr != nil {
					return inputErr
				}
				if !found {
					continue
				}
				if _, resetErr := resetChangeRowPending(tx, row.EventID, now); resetErr != nil {
					return resetErr
				}
				jobs = append(jobs, changeJob{input: input})
			case ChangePending:
				input, found, inputErr := deriveChangeInput(tx, row.EventID)
				if inputErr != nil {
					return inputErr
				}
				if !found {
					continue
				}
				jobs = append(jobs, changeJob{input: input})
			case ChangeUnavailable:
				if isInvalidArgumentDigest(row.Digest) {
					input, found, inputErr := deriveChangeInput(tx, row.EventID)
					if inputErr != nil {
						return inputErr
					}
					if !found || row.Digest == changeInvalidArgumentMarker(input) {
						continue
					}
					if _, resetErr := resetChangeRowPending(tx, row.EventID, now); resetErr != nil {
						return resetErr
					}
					jobs = append(jobs, changeJob{input: input})
					continue
				}
				if !w.retryDue(row.UpdatedAt, now) {
					continue
				}
				input, found, inputErr := deriveChangeInput(tx, row.EventID)
				if inputErr != nil {
					return inputErr
				}
				if !found {
					continue
				}
				jobs = append(jobs, changeJob{input: input})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ledger: finding pending change identities: %w", err)
	}
	return jobs, nil
}

func (w *changeWorker) hasRunnableWork(now time.Time) bool {
	runnable := false
	err := dbtx.Read(context.Background(), w.s.db, func(tx *gorm.DB) error {
		rows, err := loadChangeCandidateRows(tx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			switch row.State {
			case ChangePending:
				runnable = true
				return nil
			case ChangeReady:
				if row.Version != external.ChangeIdentityVersion || row.Rules != external.ChangeIdentityRules {
					runnable = true
					return nil
				}
			case ChangeUnavailable:
				if isInvalidArgumentDigest(row.Digest) {
					input, found, inputErr := deriveChangeInput(tx, row.EventID)
					if inputErr != nil {
						return inputErr
					}
					if found && row.Digest != changeInvalidArgumentMarker(input) {
						runnable = true
						return nil
					}
				} else if w.retryDue(row.UpdatedAt, now) {
					runnable = true
					return nil
				}
			}
		}
		return nil
	})
	if err != nil {
		return true
	}
	return runnable
}

func loadChangeCandidateRows(tx *gorm.DB) ([]changeCandidateRow, error) {
	var rows []changeCandidateRow
	err := tx.Raw(`
		SELECT ec.event_id AS event_id, ec.state AS state, ec.version AS version,
		       ec.rules AS rules, ec.digest AS digest, ec.updated_at AS updated_at
		FROM event_changes AS ec
		JOIN events AS e ON e.id = ec.event_id
		WHERE e.deleted_at IS NULL AND e.event IN (?, ?, ?)
		ORDER BY ec.event_id ASC
	`, EventSubmitted, EventApproved, EventBoarded).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ledger: loading change identity rows: %w", err)
	}
	return rows, nil
}

func currentChangeRow(tx *gorm.DB, eventID EventID) (eventChangeRow, bool, error) {
	var rows []eventChangeRow
	if err := tx.Where("event_id = ?", eventID).Limit(1).Find(&rows).Error; err != nil {
		return eventChangeRow{}, false, fmt.Errorf("ledger: rechecking change identity row for event %d: %w", eventID, err)
	}
	if len(rows) == 0 {
		return eventChangeRow{}, false, nil
	}
	return rows[0], true, nil
}

func changeRowAcceptsResult(row eventChangeRow) bool {
	if row.State == ChangePending {
		return true
	}
	return row.State == ChangeUnavailable && !isInvalidArgumentUnavailable(row)
}

func (w *changeWorker) writeReady(ctx context.Context, input changeInput, identity external.ChangeIdentity) error {
	now := w.s.clock.Now().UTC()
	notified := false
	err := dbtx.Write(ctx, w.s.db, func(tx *gorm.DB) error {
		row, found, rowErr := currentChangeRow(tx, input.EventID)
		if rowErr != nil || !found {
			return rowErr
		}
		if !changeRowAcceptsResult(row) {
			return nil
		}
		derived, ok, inputErr := deriveChangeInput(tx, input.EventID)
		if inputErr != nil {
			return inputErr
		}
		if !ok || derived != input {
			return nil
		}
		result := tx.Model(&eventChangeRow{}).
			Where("event_id = ? AND state = ?", input.EventID, string(row.State)).
			Updates(map[string]any{
				"state":         string(ChangeReady),
				"base":          identity.Base,
				"tip":           identity.Tip,
				"version":       identity.Version,
				"rules":         identity.Rules,
				"object_format": identity.ObjectFormat,
				"digest":        identity.Digest,
				"files":         identity.Files,
				"updated_at":    formatChangeUpdatedAt(now),
			})
		if result.Error != nil {
			return fmt.Errorf("ledger: recording ready change identity for event %d: %w", input.EventID, result.Error)
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if notifyErr := w.notifyIdentified(tx, input, now); notifyErr != nil {
			return notifyErr
		}
		notified = true
		return nil
	})
	if err != nil {
		return err
	}
	if notified {
		w.s.wakeSubscribers()
	}
	return nil
}

func (w *changeWorker) writeNoCommits(ctx context.Context, input changeInput) error {
	now := w.s.clock.Now().UTC()
	notified := false
	err := dbtx.Write(ctx, w.s.db, func(tx *gorm.DB) error {
		row, found, rowErr := currentChangeRow(tx, input.EventID)
		if rowErr != nil || !found {
			return rowErr
		}
		if row.State != ChangePending {
			return nil
		}
		derived, ok, inputErr := deriveChangeInput(tx, input.EventID)
		if inputErr != nil {
			return inputErr
		}
		if !ok || derived != input {
			return nil
		}
		result := tx.Model(&eventChangeRow{}).
			Where("event_id = ? AND state = ?", input.EventID, string(ChangePending)).
			Updates(map[string]any{
				"state":         string(ChangeNoCommits),
				"base":          "",
				"tip":           "",
				"version":       0,
				"rules":         "",
				"object_format": "",
				"digest":        "",
				"files":         0,
				"updated_at":    formatChangeUpdatedAt(now),
			})
		if result.Error != nil {
			return fmt.Errorf("ledger: recording no-commits change identity for event %d: %w", input.EventID, result.Error)
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if notifyErr := w.notifyIdentified(tx, input, now); notifyErr != nil {
			return notifyErr
		}
		notified = true
		return nil
	})
	if err != nil {
		return err
	}
	if notified {
		w.s.wakeSubscribers()
	}
	return nil
}

func (w *changeWorker) writeCalculationFailure(ctx context.Context, input changeInput, calcErr error) error {
	code, ok := apperr.CodeOf(calcErr)
	invalidArgument := ok && code == apperr.InvalidArgument
	marker := ""
	if invalidArgument {
		marker = changeInvalidArgumentMarker(input)
	}
	now := w.s.clock.Now().UTC()
	notified := false
	err := dbtx.Write(ctx, w.s.db, func(tx *gorm.DB) error {
		row, found, rowErr := currentChangeRow(tx, input.EventID)
		if rowErr != nil || !found {
			return rowErr
		}
		if !changeRowAcceptsResult(row) {
			return nil
		}
		derived, ok, inputErr := deriveChangeInput(tx, input.EventID)
		if inputErr != nil {
			return inputErr
		}
		if !ok || derived != input {
			return nil
		}
		if invalidArgument && isInvalidArgumentUnavailable(row) && row.Digest == marker {
			return nil
		}
		result := tx.Model(&eventChangeRow{}).
			Where("event_id = ? AND state = ?", input.EventID, string(row.State)).
			Updates(map[string]any{
				"state":         string(ChangeUnavailable),
				"base":          "",
				"tip":           "",
				"version":       0,
				"rules":         "",
				"object_format": "",
				"digest":        marker,
				"files":         0,
				"updated_at":    formatChangeUpdatedAt(now),
			})
		if result.Error != nil {
			return fmt.Errorf("ledger: recording unavailable change identity for event %d: %w", input.EventID, result.Error)
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if invalidArgument {
			if notifyErr := w.notifyIdentified(tx, input, now); notifyErr != nil {
				return notifyErr
			}
			notified = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if notified {
		w.s.wakeSubscribers()
	}
	if !invalidArgument {
		log.FromContext(ctx).Warn("ledger: change identity unavailable; retrying later", "event", input.EventID)
	}
	return nil
}

func (w *changeWorker) notifyIdentified(tx *gorm.DB, input changeInput, at time.Time) error {
	data, err := json.Marshal(changeIdentifiedData{EventID: input.EventID})
	if err != nil {
		return fmt.Errorf("ledger: encoding event-identified change data: %w", err)
	}
	change := Change{
		Project: input.ProjectID,
		Item:    input.ItemID,
		Kind:    ChangeEventIdentified,
		Ref:     int64(input.EventID),
		At:      at,
		Data:    data,
	}
	notifier := w.s.changeNotifications
	if notifier == nil {
		notifier = ledgerChangeIdentifiedNotifier{}
	}
	if err := notifier.NotifyEventIdentified(tx, change, at); err != nil {
		return fmt.Errorf("ledger: recording event-identified change for event %d: %w", input.EventID, err)
	}
	return nil
}

func changeCalculationCancelled(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	code, ok := apperr.CodeOf(err)
	return ok && code == apperr.Stopping
}

func isInvalidArgumentDigest(digest string) bool {
	return strings.HasPrefix(digest, changeInvalidArgumentPrefix)
}

func isInvalidArgumentUnavailable(row eventChangeRow) bool {
	return row.State == ChangeUnavailable && isInvalidArgumentDigest(row.Digest)
}

func changeInvalidArgumentMarker(input changeInput) string {
	raw, err := json.Marshal(struct {
		Base         string  `json:"base"`
		Tip          string  `json:"tip"`
		AnchorID     EventID `json:"anchor_id"`
		AnchorBase   string  `json:"anchor_base"`
		AnchorCommit string  `json:"anchor_commit"`
	}{
		Base:         input.Base,
		Tip:          input.Tip,
		AnchorID:     input.AnchorID,
		AnchorBase:   input.AnchorBase,
		AnchorCommit: input.AnchorCommit,
	})
	if err != nil {
		return changeInvalidArgumentPrefix
	}
	return changeInvalidArgumentPrefix + string(raw)
}

func (w *changeWorker) retryDue(updatedAt string, now time.Time) bool {
	parsed, ok := parseChangeUpdatedAt(updatedAt)
	if !ok {
		return true
	}
	return !parsed.After(now.Add(-w.retryBackoff))
}

func parseChangeUpdatedAt(text string) (time.Time, bool) {
	if text == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, text)
	}
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func formatChangeUpdatedAt(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}
