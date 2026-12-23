package train

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/metrics"
)

const (
	eventsDefaultLimit   = 200
	eventsMaxLimit       = 1000
	eventsMaxWaitSeconds = 30
	eventsPageBudget     = 512 * 1024
	eventsMaxWait        = time.Duration(eventsMaxWaitSeconds) * time.Second
)

type eventsReadParams struct {
	since         int64
	until         int64
	untilProvided bool
	wait          time.Duration
	limit         int
}

// ReadEvents reads the events of one of this service's registered targets
// after a cursor with optional long polling, bounded by limit and the page
// byte budget. All reads are scoped to this service's project.
func (s *Service) ReadEvents(ctx context.Context, q EventsQuery) (EventsPage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return EventsPage{}, newInternalProblem(nil, errors.New("train: service is nil"))
	}
	actor, perr := s.actorFor(ctx, q.Target, targetExistingOnly)
	if perr != nil {
		return EventsPage{}, perr
	}

	// Subscribe before the first query so a commit cannot be missed between
	// the read and the wait.
	signal := actor.eventSignal()

	oldest, latest, boundsProblem := s.eventBoundsSnapshot(ctx, q.Target)
	if boundsProblem != nil {
		return EventsPage{}, boundsProblem
	}
	params, perr := parseReadEventsQuery(q, latest)
	if perr != nil {
		return EventsPage{}, perr
	}
	if params.since < oldest {
		return EventsPage{}, newCursorExpiredProblem(oldest, latest)
	}

	var waitStart time.Time
	startedWait := false
	var timeoutCh <-chan time.Time
	var timedOut bool
	defer func() {
		if !startedWait {
			return
		}
		meter := metrics.WaitMeterFrom(ctx)
		if meter == nil {
			return
		}
		if waited := s.clockNow().Sub(waitStart); waited > 0 {
			meter.AddWait(waited)
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return EventsPage{}, contextProblem(s, err)
		}
		page, loopLatest, txErr := s.readEventsSnapshot(ctx, q.Target, params)
		if txErr != nil {
			return EventsPage{}, readProblemFromError(s, ctx, "reading events", txErr)
		}
		if params.wait > 0 && actorDone(actor) {
			// A read transaction that overlapped target retirement or a commit
			// can still hold an older WAL snapshot. Re-read outside that
			// snapshot so the final state decides, but only while the caller is
			// still waiting: the fresh read keeps the caller's context so
			// cancellation bounds connection acquisition and the query too.
			if err := ctx.Err(); err != nil {
				return EventsPage{}, contextProblem(s, err)
			}
			page, _, txErr = s.readEventsSnapshot(ctx, q.Target, params)
			if err := ctx.Err(); err != nil {
				return EventsPage{}, contextProblem(s, err)
			}
			if txErr != nil {
				return EventsPage{}, readProblemFromError(s, ctx, "reading events", txErr)
			}
			if len(page.Events) > 0 {
				return page, nil
			}
			return EventsPage{}, readEventsActorStoppedProblem()
		}
		if len(page.Events) > 0 || params.wait == 0 || timedOut ||
			(params.untilProvided && loopLatest >= params.until) {
			return page, nil
		}
		if !startedWait {
			startedWait = true
			waitStart = s.clockNow()
			if s.clock != nil {
				timeoutCh = s.clock.After(params.wait)
			} else {
				timeoutCh = time.After(params.wait)
			}
		}
		select {
		case <-signal:
			if s.clockNow().Sub(waitStart) >= params.wait {
				timedOut = true
			}
			signal = actor.eventSignal()
		case <-timeoutCh:
			timedOut = true
		case <-ctx.Done():
			return EventsPage{}, contextProblem(s, ctx.Err())
		case <-actor.done:
			// Re-read the target and events before reporting stopping.
		}
	}
}

// readEventsSnapshot validates the target and cursor and reads one page in a
// single read-only transaction. It returns the latest assigned cursor even when
// the transaction later fails.
func (s *Service) readEventsSnapshot(ctx context.Context, target string, params eventsReadParams) (page EventsPage, latest int64, txErr error) {
	txErr = dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		oldest, currentLatest, boundsProblem := s.eventsBounds(ctx, tx, target)
		if boundsProblem != nil {
			return boundsProblem
		}
		latest = currentLatest
		if params.since < oldest {
			return newCursorExpiredProblem(oldest, currentLatest)
		}
		if params.since > currentLatest {
			return eventsInvalidSinceProblem(currentLatest)
		}
		var pageProblem *apperr.Error
		page, pageProblem = s.readEventsPage(ctx, tx, target, params)
		if pageProblem != nil {
			return pageProblem
		}
		return nil
	})
	return page, latest, txErr
}

func (s *Service) eventBoundsSnapshot(ctx context.Context, target string) (oldest, latest int64, perr *apperr.Error) {
	if txErr := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var boundsProblem *apperr.Error
		oldest, latest, boundsProblem = s.eventsBounds(ctx, tx, target)
		if boundsProblem != nil {
			return boundsProblem
		}
		return nil
	}); txErr != nil {
		return 0, 0, readProblemFromError(s, ctx, "reading event bounds", txErr)
	}
	return oldest, latest, nil
}

func parseReadEventsQuery(q EventsQuery, latest int64) (eventsReadParams, *apperr.Error) {
	params := eventsReadParams{wait: q.Wait}
	if q.Since == nil {
		params.since = latest
	} else {
		if *q.Since < 0 || *q.Since > latest {
			return eventsReadParams{}, eventsInvalidSinceProblem(latest)
		}
		params.since = *q.Since
	}
	if q.Wait < 0 || q.Wait > eventsMaxWait {
		return eventsReadParams{}, newInvalidRequestProblem("wait must be an integer between 0 and 30 seconds", nil)
	}
	params.limit = q.Limit
	if params.limit == 0 {
		params.limit = eventsDefaultLimit
	}
	if params.limit < 0 || params.limit > eventsMaxLimit {
		return eventsReadParams{}, newInvalidRequestProblem("limit must be an integer between 1 and 1000", nil)
	}
	if q.Until != nil {
		if *q.Until < 0 {
			return eventsReadParams{}, newInvalidRequestProblem("until must be a non-negative integer cursor", nil)
		}
		params.until = *q.Until
		params.untilProvided = true
	}
	return params, nil
}

func actorDone(a *targetActor) bool {
	if a == nil {
		return true
	}
	select {
	case <-a.done:
		return true
	default:
		return false
	}
}

func readEventsActorStoppedProblem() *apperr.Error {
	perr := newProblemError(apperr.Stopping, "", errActorStopped.Error(), nil, nil)
	perr.Cause = errActorStopped
	return perr
}

// passThroughProblem returns the *apperr.Error in err when it was created by this service. dbtx wraps transaction failures as untitled internal errors, which stay on the context and storage mapping paths below.
func passThroughProblem(err error) *apperr.Error {
	var perr *apperr.Error
	if errors.As(err, &perr) && perr != nil && (perr.Code != apperr.Internal || perr.Title != "") {
		return perr
	}
	return nil
}

func eventsInvalidSinceProblem(latest int64) *apperr.Error {
	return newInvalidRequestProblem("since is outside the cursor range", apperr.Extensions{
		"latest_cursor": latest,
	})
}

func (s *Service) eventsBounds(ctx context.Context, db *gorm.DB, target string) (oldest, latest int64, perr *apperr.Error) {
	repo := s.repoKey()
	row, found, err := s.store.targetByKey(db, repo, target)
	if err != nil {
		return 0, 0, s.eventsReadProblem(ctx, "loading target", err)
	}
	if !found || row.InvalidAt != nil {
		return 0, 0, newNotFoundProblem("target not found", "target is not registered or is invalid")
	}
	oldest, latest, err = s.store.eventBounds(db, repo, target)
	if err != nil {
		return 0, 0, s.eventsReadProblem(ctx, "reading event bounds", err)
	}
	return oldest, latest, nil
}

func (s *Service) eventsReadProblem(ctx context.Context, action string, err error) *apperr.Error {
	if perr := contextProblemFromError(s, ctx, err); perr != nil {
		return perr
	}
	return newStoreProblem(s, action, err)
}

// pageBudget tracks the serialized bytes of events on one page, charging a
// separator byte between events while always admitting the first event.
type pageBudget struct {
	limit int
	used  int
	count int
}

func (b *pageBudget) tryAppend(size int) bool {
	cost := size
	if b.count > 0 {
		cost++
		if b.used+cost > b.limit {
			return false
		}
	}
	b.used += cost
	b.count++
	return true
}

func (s *Service) readEventsPage(ctx context.Context, db *gorm.DB, target string, params eventsReadParams) (EventsPage, *apperr.Error) {
	empty := EventsPage{Events: []Event{}, NextCursor: params.since, HasMore: false}
	var fetched []Event
	if !params.untilProvided || params.until > 0 {
		until := int64(0)
		if params.untilProvided {
			until = params.until
		}
		events, err := s.store.eventsAfter(db, s.repoKey(), target, params.since, until, params.limit+1)
		if err != nil {
			return empty, s.eventsReadProblem(ctx, "reading events", err)
		}
		fetched = events
	}
	if len(fetched) == 0 {
		return empty, nil
	}

	returned := make([]Event, 0, len(fetched))
	budget := pageBudget{limit: eventsPageBudget}
	for _, event := range fetched {
		if len(returned) >= params.limit {
			break
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return empty, newStoreProblem(s, "encoding event", err)
		}
		if !budget.tryAppend(len(raw)) {
			break
		}
		returned = append(returned, event)
	}
	next := params.since
	if len(returned) > 0 {
		next = returned[len(returned)-1].ID
	}
	return EventsPage{
		Events:     returned,
		NextCursor: next,
		HasMore:    len(returned) < len(fetched),
	}, nil
}
