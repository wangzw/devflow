package train

import (
	"context"
	"strconv"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

// Events returns the events of one of this service's targets after a cursor
// with optional long polling, bounded by limit and the page byte budget. All
// reads are scoped to this service's project. It is the legacy request wrapper
// over ReadEvents and will be removed with the old public event surface.
func (s *Service) Events(ctx context.Context, in EventsRequest) (EventsResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, perr := s.actorFor(ctx, in.Target, targetExistingOnly); perr != nil {
		return EventsResponse{}, perr
	}
	_, latest, boundsProblem := s.eventBoundsSnapshot(ctx, in.Target)
	if boundsProblem != nil {
		return EventsResponse{}, boundsProblem
	}
	query, queryProblem := parseLegacyEventsQuery(in, latest)
	if queryProblem != nil {
		return EventsResponse{}, queryProblem
	}
	page, err := s.ReadEvents(ctx, query)
	if err != nil {
		return EventsResponse{}, err
	}
	return EventsResponse{
		Events:     page.Events,
		NextCursor: page.NextCursor,
		HasMore:    page.HasMore,
	}, nil
}

func parseLegacyEventsQuery(in EventsRequest, latest int64) (EventsQuery, *apperr.Error) {
	query := EventsQuery{Target: in.Target, Limit: eventsDefaultLimit}
	if in.Since != "" {
		since, err := strconv.ParseInt(in.Since, 10, 64)
		if err != nil {
			return EventsQuery{}, newInvalidRequestProblem("since must be an integer cursor", apperr.Extensions{
				"latest_cursor": latest,
			})
		}
		if since < 0 || since > latest {
			return EventsQuery{}, eventsInvalidSinceProblem(latest)
		}
		query.Since = &since
	}
	if in.Wait != "" {
		seconds, err := strconv.Atoi(in.Wait)
		if err != nil || seconds < 0 || seconds > eventsMaxWaitSeconds {
			return EventsQuery{}, newInvalidRequestProblem("wait must be an integer between 0 and 30 seconds", nil)
		}
		query.Wait = time.Duration(seconds) * time.Second
	}
	if in.Limit != "" {
		limit, err := strconv.Atoi(in.Limit)
		if err != nil || limit < 1 || limit > eventsMaxLimit {
			return EventsQuery{}, newInvalidRequestProblem("limit must be an integer between 1 and 1000", nil)
		}
		query.Limit = limit
	}
	if in.Until != "" {
		until, err := strconv.ParseInt(in.Until, 10, 64)
		if err != nil || until < 0 {
			return EventsQuery{}, newInvalidRequestProblem("until must be a non-negative integer cursor", nil)
		}
		query.Until = &until
	}
	return query, nil
}
