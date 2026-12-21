package observe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

const (
	observeTrainsPath  = "/api/v1/observe/trains"
	observeTrainPath   = "/api/v1/observe/trains/:target"
	observeChangesPath = "/api/v1/observe/trains/:target/changes"
	observeReportPath  = "/api/v1/observe/report"
	observeMetricsPath = "/api/v1/observe/metrics"

	fleetPhaseUnknown = "unknown"
)

// TrainsRequest is the typed input for GET /api/v1/observe/trains.
type TrainsRequest struct {
	// Project is the project full name owner/repo.
	Project string `query:"project" description:"Project full name owner/repo."`
	// Accept is the observe API media type and version the caller requests.
	Accept string `header:"Accept" description:"The observe API media type and version."`
}

// TrainRequest is the typed input for GET /api/v1/observe/trains/:target.
type TrainRequest struct {
	// Target is the target branch name from the path, with / encoded as ~.
	Target string `path:"target" description:"The target branch name, with / encoded as ~."`
	// Project is the project full name owner/repo.
	Project string `query:"project" description:"Project full name owner/repo."`
	// Accept is the observe API media type and version the caller requests.
	Accept string `header:"Accept" description:"The observe API media type and version."`
	// IfNoneMatch is the entity tag of the caller's cached train view.
	IfNoneMatch string `header:"If-None-Match" description:"The entity tag of the last train view."`
}

// ChangesRequest is the typed input for GET /api/v1/observe/trains/:target/changes.
type ChangesRequest struct {
	// Target is the target branch name from the path, with / encoded as ~.
	Target string `path:"target" description:"The target branch name, with / encoded as ~."`
	// Project is the project full name owner/repo.
	Project string `query:"project" description:"Project full name owner/repo."`
	// Cursor is the cursor to continue after; omitted starts at the latest cursor.
	Cursor string `query:"cursor" description:"The cursor to continue after."`
	// Wait is the longest long-poll wait in seconds; omitted means zero.
	Wait string `query:"wait" description:"The longest wait in seconds, from 0 to 30."`
	// Accept is the observe API media type and version the caller requests.
	Accept string `header:"Accept" description:"The observe API media type and version."`
}

// ReportRequest is the typed input for GET /api/v1/observe/report.
type ReportRequest struct {
	// Project is the project full name owner/repo.
	Project string `query:"project" description:"Project full name owner/repo."`
	// Target is the target branch name; omitted means every configured target.
	Target string `query:"target" description:"The target branch name; omitted means every target."`
	// Since is the RFC 3339 window start; omitted uses observe.report-window.
	Since string `query:"since" format:"date-time" description:"The RFC 3339 window start; omitted means observe.report-window."`
	// Accept is the observe API media type and version the caller requests.
	Accept string `header:"Accept" description:"The observe API media type and version."`
}

type observeHandlers struct {
	cfg     config
	train   trainReader
	logger  *slog.Logger
	now     func() time.Time
	metrics *metricsService
}

type viewsService struct {
	train  trainReader
	logger *slog.Logger
	now    func() time.Time
}

func newViewsService(train trainReader, logger *slog.Logger, now func() time.Time) *viewsService {
	if now == nil {
		now = time.Now
	}
	return &viewsService{train: train, logger: logger, now: now}
}

func currentObserveTime(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now().UTC()
}

func logObserveReadFailed(logger *slog.Logger, operation, project, target string, err error) {
	if logger == nil || err == nil {
		return
	}
	logger.Warn("observe.train_read_failed",
		"operation", operation,
		"project", causeText(errors.New(project)),
		"target", causeText(errors.New(target)),
		"cause", causeText(err),
	)
}

func (h *observeHandlers) currentTime() time.Time {
	if h == nil {
		return time.Now().UTC()
	}
	return currentObserveTime(h.now)
}

func (h *observeHandlers) logReadFailed(operation, project, target string, err error) {
	if h == nil {
		return
	}
	logObserveReadFailed(h.logger, operation, project, target, err)
}

func (h *observeHandlers) viewsService() *viewsService {
	if h == nil {
		return newViewsService(nil, nil, nil)
	}
	return newViewsService(h.train, h.logger, h.now)
}

func (s *viewsService) currentTime() time.Time {
	if s == nil {
		return time.Now().UTC()
	}
	return currentObserveTime(s.now)
}

func (s *viewsService) logReadFailed(operation, project, target string, err error) {
	if s == nil {
		return
	}
	logObserveReadFailed(s.logger, operation, project, target, err)
}

func validateObserveProject(project string) *apperr.Error {
	if strings.TrimSpace(project) == "" {
		return errInvalidArgument("project is required and must be owner/repo")
	}
	if !metrics.ValidProject(project) {
		return errInvalidArgument("project must be owner/repo")
	}
	return nil
}

func mapReaderError(ctx context.Context, err error, mapper func(error) *apperr.Error) *apperr.Error {
	if err == nil {
		return nil
	}
	mapped := mapCallError(ctx, err, mapper)
	if mapped == nil {
		return errInternal(err)
	}
	return mapped
}

func observeSuccessHeaders() []speedhttp.Header {
	return []speedhttp.Header{
		{Name: observeHeaderSchema, Description: "The observe API schema version.", Value: observeSchema},
		{Name: observeHeaderCacheControl, Description: "Always no-store: observe responses are snapshots.", Value: observeCacheControlValue},
	}
}

func observeTrainHeaderDecls() []speedhttp.Header {
	return []speedhttp.Header{
		{Name: observeHeaderETag, Description: "The target view's entity tag."},
		{Name: observeHeaderCursor, Description: "The target's event cursor at the snapshot."},
	}
}

func observeCursorHeaderDecl() speedhttp.Header {
	return speedhttp.Header{Name: observeHeaderCursor, Description: "The page's next event cursor."}
}

func observeJSONSuccess(description string, bodyType reflect.Type, extraHeaders ...speedhttp.Header) speedhttp.Response {
	headers := append(observeSuccessHeaders(), extraHeaders...)
	return speedhttp.Response{
		Status:      http.StatusOK,
		Description: description,
		Headers:     headers,
		Body:        &speedhttp.Body{MediaType: observeJSONMediaType, Structure: bodyType},
	}
}

func observeNotModified(description string) speedhttp.Response {
	headers := append(observeSuccessHeaders(), observeTrainHeaderDecls()...)
	return speedhttp.Response{
		Status:      http.StatusNotModified,
		Description: description,
		Headers:     headers,
	}
}

func observeMetricsSuccess(description string) speedhttp.Response {
	return speedhttp.Response{
		Status:      http.StatusOK,
		Description: description,
		Headers:     observeSuccessHeaders(),
		Body:        &speedhttp.Body{MediaType: observeMetricsMediaType},
	}
}

var (
	trainsOperation = speedhttp.NewReplyOperation[TrainsRequest](
		"observe.trains",
		http.MethodGet,
		"/observe/trains",
		"List the known targets and their train summaries",
		"Returns the project's configured and implicit targets in a fleet summary ordered by target name.",
		nil,
		speedhttp.Failures(apperr.Responses(),
			observeJSONSuccess("The fleet summary", reflect.TypeOf(FleetView{})),
		),
		speedhttp.Public(),
	)

	trainOperation = speedhttp.NewReplyOperation[TrainRequest](
		"observe.train",
		http.MethodGet,
		"/observe/trains/:target",
		"Read one target's current train view",
		"Returns the target's current train view with conditional ETag support.",
		nil,
		speedhttp.Failures(apperr.Responses(),
			observeJSONSuccess("The target's current train view", reflect.TypeOf(TrainView{}), observeTrainHeaderDecls()...),
			observeNotModified("The target's train view matches the supplied entity tag"),
		),
		speedhttp.Public(),
	)

	changesOperation = speedhttp.NewReplyOperation[ChangesRequest](
		"observe.changes",
		http.MethodGet,
		"/observe/trains/:target/changes",
		"Read one target's event change page",
		"Returns a cursor-ordered page of compatible events for the target.",
		nil,
		speedhttp.Failures(apperr.Responses(),
			observeJSONSuccess("The target's event change page", reflect.TypeOf(ChangePage{}), observeCursorHeaderDecl()),
		),
		speedhttp.Public(),
	)

	reportOperation = speedhttp.NewReplyOperation[ReportRequest](
		"observe.report",
		http.MethodGet,
		"/observe/report",
		"Read a target or fleet report",
		"Returns the requested window's report.",
		nil,
		speedhttp.Failures(apperr.Responses(),
			observeJSONSuccess("The report", reflect.TypeOf(ReportView{})),
		),
		speedhttp.Public(),
	)

	metricsOperation = speedhttp.NewReplyOperation[MetricsRequest](
		"observe.metrics",
		http.MethodGet,
		"/observe/metrics",
		"Render the current Prometheus metrics",
		"Collects observe metrics and renders them in Prometheus text format.",
		nil,
		speedhttp.Failures(apperr.Responses(),
			observeMetricsSuccess("The current metrics in Prometheus text format"),
		),
		speedhttp.Public(),
	)
)

func (h *observeHandlers) handleTrains(ctx context.Context, in TrainsRequest, meta *speedhttp.Meta) (speedhttp.Reply, error) {
	return h.viewsService().handleTrains(ctx, in, meta)
}

func (h *observeHandlers) handleTrain(ctx context.Context, in TrainRequest, meta *speedhttp.Meta) (speedhttp.Reply, error) {
	return h.viewsService().handleTrain(ctx, in, meta)
}

func (s *viewsService) handleTrains(ctx context.Context, in TrainsRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if err := negotiateObserveAccept(in.Accept); err != nil {
		return nil, err
	}
	if err := validateObserveProject(in.Project); err != nil {
		return nil, err
	}
	if s == nil || s.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	cfg, err := s.train.Config(ctx, in.Project)
	if err != nil {
		s.logReadFailed("observe.trains", in.Project, "", err)
		return nil, mapReaderError(ctx, err, mapResolveError)
	}
	targets := make([]train.TargetConfig, len(cfg.Targets))
	copy(targets, cfg.Targets)
	sort.SliceStable(targets, func(i, j int) bool {
		return targets[i].Name < targets[j].Name
	})
	entries := make([]FleetEntry, 0, len(targets))
	succeeded := 0
	stopping := 0
	for _, target := range targets {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, mapReaderError(ctx, ctxErr, mapReadError)
		}
		status, statusErr := s.train.Status(ctx, in.Project, target.Name)
		if statusErr != nil {
			s.logReadFailed("observe.trains", in.Project, target.Name, statusErr)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, mapReaderError(ctx, ctxErr, mapReadError)
			}
			if errors.Is(statusErr, context.Canceled) || errors.Is(statusErr, context.DeadlineExceeded) {
				return nil, mapReaderError(ctx, statusErr, mapReadError)
			}
			if mapped := mapReaderError(ctx, statusErr, mapReadError); mapped.Code == apperr.Stopping {
				stopping++
			}
			entries = append(entries, unknownFleetEntry(target))
			continue
		}
		succeeded++
		entries = append(entries, fleetEntryFromStatus(target, status))
	}
	if len(targets) > 0 && succeeded == 0 {
		if stopping == len(targets) {
			return nil, errStopping("train is stopping")
		}
		return nil, errExternalUnavailable("train dependency is unavailable")
	}
	return speedhttp.JSONReply(http.StatusOK, FleetView{
		Schema:  fleetViewSchema,
		Targets: entries,
	}), nil
}

func (s *viewsService) handleTrain(ctx context.Context, in TrainRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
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
	status, err := s.train.Status(ctx, in.Project, target)
	if err != nil {
		s.logReadFailed("observe.train", in.Project, target, err)
		return nil, mapReaderError(ctx, err, mapReadError)
	}
	view := projectTrainView(status, s.currentTime())
	etag := trainViewETag(view)
	if etagMatches(in.IfNoneMatch, etag) {
		reply := speedhttp.EmptyReply(http.StatusNotModified)
		return withObserveTrainHeaders(reply, etag, view.Cursor), nil
	}
	reply := speedhttp.JSONReply(http.StatusOK, view)
	return withObserveTrainHeaders(reply, etag, view.Cursor), nil
}

// trainViewETag hashes view's JSON with every segment age zeroed because age
// advances with call time while the snapshot already held is unchanged.
func trainViewETag(view TrainView) string {
	content := view
	content.Segments = make([]SegmentView, len(view.Segments))
	for index, segment := range view.Segments {
		segment.AgeSeconds = 0
		content.Segments[index] = segment
	}
	encoded, _ := json.Marshal(content)
	digest := sha256.Sum256(encoded)
	return `W/"` + hex.EncodeToString(digest[:]) + `"`
}

func (h *observeHandlers) handleChanges(ctx context.Context, in ChangesRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if err := negotiateObserveAccept(in.Accept); err != nil {
		return nil, err
	}
	if err := validateObserveProject(in.Project); err != nil {
		return nil, err
	}
	if h == nil || h.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	target := decodeTargetPath(in.Target)
	status, err := h.train.Status(ctx, in.Project, target)
	if err != nil {
		h.logReadFailed("observe.changes", in.Project, target, err)
		return nil, mapReaderError(ctx, err, mapReadError)
	}
	cursor, _, cursorErr := parseCursor(in.Cursor, status.Cursor)
	if cursorErr != nil {
		return nil, cursorErr
	}
	if _, waitErr := parseWait(in.Wait); waitErr != nil {
		return nil, waitErr
	}
	page := ChangePage{
		Schema:             observeChangesSchema,
		Cursor:             Cursor(cursor),
		NextCursor:         Cursor(status.Cursor),
		HasMore:            false,
		EventSchema:        nil,
		SupportedSchema:    observeEventSchema,
		UnsupportedEventID: nil,
		Events:             []Change{},
	}
	reply := speedhttp.JSONReply(http.StatusOK, page)
	return withObserveCursor(reply, status.Cursor), nil
}

func (h *observeHandlers) handleReport(ctx context.Context, in ReportRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if err := negotiateObserveAccept(in.Accept); err != nil {
		return nil, err
	}
	if err := validateObserveProject(in.Project); err != nil {
		return nil, err
	}
	if h == nil || h.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	now := h.currentTime()
	since, sinceErr := resolveSince(in.Since, now, h.cfg.ReportWindow)
	if sinceErr != nil {
		return nil, sinceErr
	}
	cfg, err := h.train.Config(ctx, in.Project)
	if err != nil {
		h.logReadFailed("observe.report", in.Project, in.Target, err)
		return nil, mapReaderError(ctx, err, mapResolveError)
	}
	if in.Target != "" {
		if targetErr := validateReportTarget(cfg, in.Target); targetErr != nil {
			return nil, targetErr
		}
	}
	return speedhttp.JSONReply(http.StatusOK, ReportView{
		Schema:  observeReportSchema,
		From:    since,
		To:      now,
		Targets: []TargetReport{},
		Total: ReportTotals{
			VoidedByReason: map[string]int{},
		},
		Errors: []ReportError{},
	}), nil
}

func validateReportTarget(cfg train.ConfigResponse, target string) *apperr.Error {
	if !metricsTargetAllowed(cfg.AllowedTargets, target) {
		return errInvalidArgument("target is not allowed")
	}
	for _, registered := range cfg.Targets {
		if registered.Name == target {
			return nil
		}
	}
	return errNotFound("target is not registered")
}
