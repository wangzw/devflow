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

const eventsMaxWait = time.Duration(eventsMaxWaitSeconds) * time.Second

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

	var oldest, latest int64
	if txErr := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var boundsProblem *apperr.Error
		oldest, latest, boundsProblem = s.eventsBounds(ctx, tx, q.Target)
		if boundsProblem != nil {
			return boundsProblem
		}
		return nil
	}); txErr != nil {
		return EventsPage{}, readProblemFromError(s, ctx, "reading event bounds", txErr)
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
		var (
			loopLatest int64
			page       EventsPage
		)
		txErr := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
			oldest, latest, boundsProblem := s.eventsBounds(ctx, tx, q.Target)
			if boundsProblem != nil {
				return boundsProblem
			}
			loopLatest = latest
			if params.since < oldest {
				return newCursorExpiredProblem(oldest, latest)
			}
			if params.since > latest {
				return eventsInvalidSinceProblem(latest)
			}
			var pageProblem *apperr.Error
			page, pageProblem = s.readEventsPage(ctx, tx, q.Target, params)
			if pageProblem != nil {
				return pageProblem
			}
			return nil
		})
		if txErr != nil {
			return EventsPage{}, readProblemFromError(s, ctx, "reading events", txErr)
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
			return EventsPage{}, readEventsActorStoppedProblem()
		}
	}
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

func readEventsActorStoppedProblem() *apperr.Error {
	perr := newProblemError(apperr.Stopping, "", errActorStopped.Error(), nil, nil)
	perr.Cause = errActorStopped
	return perr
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
