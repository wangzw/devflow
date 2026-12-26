package observe

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

type changesService struct {
	train    trainReader
	logger   *slog.Logger
	counters counterRecorder
	pageSize int
	now      func() time.Time
}

func newChangesService(train trainReader, logger *slog.Logger, counters counterRecorder, pageSize int, now func() time.Time) *changesService {
	if now == nil {
		now = time.Now
	}
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	return &changesService{
		train:    train,
		logger:   logger,
		counters: counters,
		pageSize: pageSize,
		now:      now,
	}
}

func (s *changesService) currentTime() time.Time {
	if s == nil {
		return time.Now().UTC()
	}
	return currentObserveTime(s.now)
}

func (s *changesService) logReadFailed(project, target string, err error) {
	if s == nil {
		return
	}
	logObserveReadFailed(s.logger, "observe.changes", project, target, err)
}

func (s *changesService) logSchemaIncompatible(target, eventType string, eventSchema *string, cursor int64) {
	if s == nil || s.logger == nil {
		return
	}
	schema := ""
	if eventSchema != nil {
		schema = *eventSchema
	}
	s.logger.Warn("observe.schema_incompatible",
		"target", sanitizedValue(target),
		"event_type", sanitizedValue(eventType),
		"event_schema", schema,
		"cursor", cursor,
	)
}

func (s *changesService) handleChanges(ctx context.Context, in ChangesRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if err := negotiateObserveAccept(in.Accept); err != nil {
		return nil, err
	}
	if err := validateObserveProject(in.Project); err != nil {
		return nil, err
	}
	if s == nil || s.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	target := decodeTargetPath(in.Target)
	_, latestCursor, err := s.train.StatusWithCursor(ctx, in.Project, target)
	if err != nil {
		if callerCanceled(ctx, err) {
			return canceledChangesReply(canceledCursor(in)), nil
		}
		s.logReadFailed(in.Project, target, err)
		return nil, mapReaderError(ctx, err, mapReadError)
	}
	baseCursor, cursorProvided, cursorErr := parseCursor(in.Cursor, latestCursor)
	if cursorErr != nil {
		return nil, cursorErr
	}
	wait, waitErr := parseWait(in.Wait)
	if waitErr != nil {
		return nil, waitErr
	}
	if !cursorProvided {
		page := ChangePage{
			Schema:          observeChangesSchema,
			Cursor:          Cursor(latestCursor),
			NextCursor:      Cursor(latestCursor),
			SupportedSchema: observeEventSchema,
			Events:          []Change{},
		}
		return withObserveCursor(speedhttp.JSONReply(http.StatusOK, page), latestCursor), nil
	}

	downstreamCtx := ctx
	if downstreamCtx == nil {
		downstreamCtx = context.Background()
	}
	downstreamCtx = metrics.WithWaitMeter(downstreamCtx, nil)
	var started time.Time
	if wait > 0 {
		started = s.currentTime()
	}
	trainPage, err := s.train.ReadEvents(downstreamCtx, in.Project, train.EventsQuery{
		Target: target,
		Since:  &baseCursor,
		Wait:   time.Duration(wait) * time.Second,
		Limit:  s.pageSize,
	})
	if wait > 0 {
		if waited := s.currentTime().Sub(started); waited > 0 {
			if meter := metrics.WaitMeterFrom(ctx); meter != nil {
				meter.AddWait(waited)
			}
		}
	}
	if err != nil {
		if callerCanceled(ctx, err) {
			return canceledChangesReply(baseCursor), nil
		}
		s.logReadFailed(in.Project, target, err)
		return nil, mapReaderError(ctx, err, mapReadError)
	}
	if callerCanceled(ctx, nil) {
		return canceledChangesReply(baseCursor), nil
	}
	page, delivered, incompatible, projectErr := projectEvents(ctx, target, baseCursor, s.pageSize, trainPage)
	if projectErr != nil {
		if callerCanceled(ctx, projectErr) {
			return canceledChangesReply(baseCursor), nil
		}
		s.logReadFailed(in.Project, target, projectErr)
		return nil, mapReaderError(ctx, projectErr, mapReadError)
	}
	if s.counters != nil {
		counterProject := in.Project
		if resolved, ok := session.ProjectFromContext(ctx); ok && metrics.ValidProject(resolved) {
			counterProject = resolved
		}
		for _, eventType := range delivered {
			s.counters.addDelivered(counterProject, eventType)
		}
		if incompatible != nil {
			s.counters.addIncompatible(counterProject, target, incompatible.eventType)
		}
	}
	if incompatible != nil {
		s.logSchemaIncompatible(target, incompatible.eventType, page.EventSchema, baseCursor)
	}
	return withObserveCursor(speedhttp.JSONReply(http.StatusOK, page), int64(page.NextCursor)), nil
}

func callerCanceled(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return ctx != nil && ctx.Err() != nil
}

func canceledCursor(in ChangesRequest) int64 {
	if in.Cursor == "" {
		return 0
	}
	cursor, err := strconv.ParseInt(in.Cursor, 10, 64)
	if err != nil || cursor < 0 {
		return 0
	}
	return cursor
}

func canceledChangesReply(cursor int64) speedhttp.Reply {
	page := ChangePage{
		Schema:          observeChangesSchema,
		Cursor:          Cursor(cursor),
		NextCursor:      Cursor(cursor),
		SupportedSchema: observeEventSchema,
		Events:          []Change{},
	}
	return withObserveCursor(speedhttp.JSONReply(http.StatusOK, page), cursor)
}

type changesRawEvent struct {
	fields      map[string]any
	cursor      int64
	eventType   string
	schemaOK    bool
	schemaMajor int64
}

type incompatibleEvent struct {
	eventType string
}

func projectEvents(_ context.Context, target string, baseCursor int64, pageSize int, trainPage train.EventsPage) (ChangePage, []string, *incompatibleEvent, error) {
	rows := make([]changesRawEvent, 0, len(trainPage.Events))
	for index, event := range trainPage.Events {
		raw, err := json.Marshal(event)
		if err != nil {
			return ChangePage{}, nil, nil, apperr.Wrap(apperr.Internal,
				fmt.Errorf("observe: encode event %d: %w", index, err),
				"observe event could not be encoded")
		}
		row, decodeErr := decodeChangesRawEvent(raw)
		if decodeErr != nil {
			return ChangePage{}, nil, nil, apperr.Wrap(apperr.Internal,
				fmt.Errorf("observe: decode event %d: %w", index, decodeErr),
				"%s", decodeErr.Detail)
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b changesRawEvent) int {
		return cmp.Compare(a.cursor, b.cursor)
	})

	page := ChangePage{
		Schema:          observeChangesSchema,
		Cursor:          Cursor(baseCursor),
		NextCursor:      Cursor(baseCursor),
		SupportedSchema: observeEventSchema,
		Events:          []Change{},
	}
	delivered := make([]string, 0, len(rows))
	var incompatible *incompatibleEvent
	truncated := false

	for index := range rows {
		if len(page.Events) >= pageSize {
			truncated = true
			break
		}
		row := rows[index]
		if !row.schemaOK || row.schemaMajor != 1 {
			id := row.cursor
			page.UnsupportedEventID = &id
			page.EventSchema = row.eventSchema()
			page.HasMore = true
			incompatible = &incompatibleEvent{eventType: row.eventType}
			break
		}
		change, changeErr := row.change(target)
		if changeErr != nil {
			return ChangePage{}, nil, nil, apperr.Wrap(apperr.Internal,
				fmt.Errorf("observe: decode event %d: %w", row.cursor, changeErr),
				"%s", changeErr.Detail)
		}
		page.Events = append(page.Events, change)
		page.NextCursor = change.Cursor
		delivered = append(delivered, change.Type)
	}
	if incompatible == nil && (truncated || trainPage.HasMore) {
		page.HasMore = true
	}
	return page, delivered, incompatible, nil
}

func decodeChangesRawEvent(raw json.RawMessage) (changesRawEvent, *apperr.Error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return changesRawEvent{}, eventDecodeError(err, "observe event is not valid JSON")
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("trailing data after event")
		}
		return changesRawEvent{}, eventDecodeError(err, "observe event is not valid JSON")
	}
	if fields == nil {
		return changesRawEvent{}, eventDecodeError(errors.New("event is not an object"), "observe event is not an object")
	}
	idRaw, ok := fields["id"]
	if !ok || idRaw == nil {
		return changesRawEvent{}, eventDecodeError(errors.New("event has no id"), "observe event has no id")
	}
	cursor, ok := integerValue(idRaw)
	if !ok {
		return changesRawEvent{}, eventDecodeError(errors.New("event id is not an integer"), "observe event id is not an integer")
	}
	var eventType string
	if rawType, ok := fields["type"]; ok && rawType != nil {
		value, ok := rawType.(string)
		if !ok {
			return changesRawEvent{}, eventDecodeError(errors.New("event type is not a string"), "observe event type is not a string")
		}
		eventType = value
	}
	schemaOK, schemaMajor := parseSchemaVersion(fields)
	return changesRawEvent{
		fields:      fields,
		cursor:      cursor,
		eventType:   eventType,
		schemaOK:    schemaOK,
		schemaMajor: schemaMajor,
	}, nil
}

func eventDecodeError(cause error, detail string) *apperr.Error {
	return apperr.Wrap(apperr.Internal, cause, "%s", detail)
}

func parseSchemaVersion(fields map[string]any) (bool, int64) {
	raw, present := fields["schema_version"]
	if !present {
		return true, 1
	}
	version, ok := positiveInteger(raw)
	if !ok {
		return false, 0
	}
	return true, version
}

func positiveInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(typed.String(), 10, 64)
		return parsed, err == nil && parsed > 0
	case int:
		return int64(typed), typed > 0
	case int64:
		return typed, typed > 0
	default:
		return 0, false
	}
}

func integerValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		text := typed.String()
		if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
			return parsed, true
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) ||
			parsed != math.Trunc(parsed) || parsed >= float64(1<<63) || parsed < float64(-(1<<63)) {
			return 0, false
		}
		return int64(parsed), true
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) ||
			typed != math.Trunc(typed) || typed >= float64(1<<63) || typed < float64(-(1<<63)) {
			return 0, false
		}
		return int64(typed), true
	default:
		return 0, false
	}
}

func (e changesRawEvent) eventSchema() *string {
	if !e.schemaOK || e.schemaMajor <= 1 {
		return nil
	}
	schema := observeEventSchemaVersionKey + strconv.FormatInt(e.schemaMajor, 10)
	return &schema
}

func (e changesRawEvent) change(target string) (Change, *apperr.Error) {
	at, atErr := eventTime(e.fields)
	if atErr != nil {
		return Change{}, atErr
	}
	segmentID, segmentErr := eventSegmentID(e.fields)
	if segmentErr != nil {
		return Change{}, segmentErr
	}
	payload := make(map[string]any, len(e.fields))
	for key, value := range e.fields {
		switch key {
		case "id", "type", "at", "segment_id", "target":
			continue
		default:
			payload[key] = value
		}
	}
	payload["schema_version"] = 1
	return Change{
		Cursor:    Cursor(e.cursor),
		Schema:    observeEventSchema,
		Type:      e.eventType,
		At:        at,
		Target:    target,
		SegmentID: segmentID,
		Known:     isKnownEventType(e.eventType),
		Payload:   payload,
	}, nil
}

func eventTime(fields map[string]any) (time.Time, *apperr.Error) {
	raw, ok := fields["at"]
	if !ok || raw == nil {
		return time.Time{}, nil
	}
	text, ok := raw.(string)
	if !ok {
		return time.Time{}, eventDecodeError(errors.New("event at is not a string"), "observe event at is not a string")
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, eventDecodeError(err, "observe event at is not an RFC3339 timestamp")
	}
	return parsed, nil
}

func eventSegmentID(fields map[string]any) (*int64, *apperr.Error) {
	raw, ok := fields["segment_id"]
	if !ok || raw == nil {
		return nil, nil
	}
	id, ok := integerValue(raw)
	if !ok {
		return nil, eventDecodeError(errors.New("event segment_id is not an integer"), "observe event segment_id is not an integer")
	}
	return &id, nil
}

func isKnownEventType(eventType string) bool {
	switch eventType {
	case "segment_accepted", "segment_retry_requested", "run_started", "run_finished",
		"segment_failed", "segment_passed", "segment_voided", "segment_blocked", "segment_landed",
		"target_breakage_opened", "target_breakage_closed", "target_paused",
		"target_resumed", "target_changed_externally", "target_missing", "target_capacity_available",
		"submit_window_claimed", "submit_window_granted", "submit_window_ended":
		return true
	default:
		return false
	}
}
