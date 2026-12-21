package train

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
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
)

type eventsParams struct {
	since         int64
	until         int64
	untilProvided bool
	wait          time.Duration
	waitSeconds   int
	limit         int
}

// Events returns the events of one of this service's targets after a cursor
// with optional long polling, bounded by limit and the page byte budget. All
// reads are scoped to this service's project.
func (s *Service) Events(ctx context.Context, in EventsRequest) (EventsResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	actor, perr := s.actorFor(ctx, in.Target, targetExistingOnly)
	if perr != nil {
		return EventsResponse{}, perr
	}

	// Subscribe before the first query so a commit cannot be missed between
	// the read and the wait.
	signal := actor.eventSignal()

	oldest, latest, perr := s.eventsBounds(ctx, s.db.WithContext(ctx), in.Target)
	if perr != nil {
		return EventsResponse{}, perr
	}
	params, perr := parseEventsParams(in, latest)
	if perr != nil {
		return EventsResponse{}, perr
	}
	if params.since < oldest {
		return EventsResponse{}, newCursorExpiredProblem(oldest, latest)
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

	actorStopped := false
	for {
		if err := ctx.Err(); err != nil {
			return EventsResponse{}, contextProblem(s, err)
		}
		var (
			loopLatest int64
			page       EventsResponse
		)
		txErr := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
			oldest, latest, boundsProblem := s.eventsBounds(ctx, tx, in.Target)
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
			page, pageProblem = s.eventsPage(ctx, tx, in.Target, params)
			if pageProblem != nil {
				return pageProblem
			}
			return nil
		})
		if txErr != nil {
			if pe := passThroughProblem(txErr); pe != nil {
				return EventsResponse{}, pe
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return EventsResponse{}, contextProblem(s, ctxErr)
			}
			if isContextError(txErr) {
				return EventsResponse{}, contextProblem(s, txErr)
			}
			return EventsResponse{}, newStoreProblem(s, "reading events", txErr)
		}
		if len(page.Events) > 0 || params.waitSeconds == 0 || timedOut ||
			(params.untilProvided && loopLatest >= params.until) {
			return page, nil
		}
		if actorStopped {
			return EventsResponse{}, errActorStopped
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
			return EventsResponse{}, contextProblem(s, ctx.Err())
		case <-actor.done:
			actorStopped = true
		}
	}
}

// passThroughProblem returns the *apperr.Error in err when it was created by this service. dbtx wraps transaction failures as untitled internal errors, which stay on the context and storage mapping paths below.
func passThroughProblem(err error) *apperr.Error {
	var perr *apperr.Error
	if errors.As(err, &perr) && perr != nil && (perr.Code != apperr.Internal || perr.Title != "") {
		return perr
	}
	return nil
}

func parseEventsParams(in EventsRequest, latest int64) (eventsParams, *apperr.Error) {
	params := eventsParams{limit: eventsDefaultLimit}
	if in.Since == "" {
		params.since = latest
	} else {
		since, err := strconv.ParseInt(in.Since, 10, 64)
		if err != nil {
			return eventsParams{}, newInvalidRequestProblem("since must be an integer cursor", apperr.Extensions{
				"latest_cursor": latest,
			})
		}
		if since < 0 || since > latest {
			return eventsParams{}, eventsInvalidSinceProblem(latest)
		}
		params.since = since
	}
	if in.Wait != "" {
		seconds, err := strconv.Atoi(in.Wait)
		if err != nil || seconds < 0 || seconds > eventsMaxWaitSeconds {
			return eventsParams{}, newInvalidRequestProblem("wait must be an integer between 0 and 30 seconds", nil)
		}
		params.waitSeconds = seconds
		params.wait = time.Duration(seconds) * time.Second
	}
	if in.Limit != "" {
		limit, err := strconv.Atoi(in.Limit)
		if err != nil || limit < 1 || limit > eventsMaxLimit {
			return eventsParams{}, newInvalidRequestProblem("limit must be an integer between 1 and 1000", nil)
		}
		params.limit = limit
	}
	if in.Until != "" {
		until, err := strconv.ParseInt(in.Until, 10, 64)
		if err != nil || until < 0 {
			return eventsParams{}, newInvalidRequestProblem("until must be a non-negative integer cursor", nil)
		}
		params.until = until
		params.untilProvided = true
	}
	return params, nil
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
	if ctxErr := ctx.Err(); ctxErr != nil {
		return contextProblem(s, ctxErr)
	}
	if isContextError(err) {
		return contextProblem(s, err)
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

func (s *Service) eventsPage(ctx context.Context, db *gorm.DB, target string, params eventsParams) (EventsResponse, *apperr.Error) {
	empty := EventsResponse{Events: []Event{}, NextCursor: params.since, HasMore: false}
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
	return EventsResponse{
		Events:     returned,
		NextCursor: next,
		HasMore:    len(returned) < len(fetched),
	}, nil
}
