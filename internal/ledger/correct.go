package ledger

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/mdtext"
)

type ledgerCorrectInput struct {
	Event      *int64                 `json:"event" description:"Event ID to correct; write exactly one of event or decision"`
	Decision   *int64                 `json:"decision" description:"User decision ID to correct; write exactly one of event or decision"`
	Why        string                 `json:"why" required:"true" description:"Why it is corrected; cannot be empty; one line of inline Markdown, at most 300 characters"`
	Reason     *string                `json:"reason" description:"New reason; an empty string clears it; only for events; one line of inline Markdown, at most 200 characters"`
	Causes     *[]ledgerCauseInput    `json:"causes" description:"New causes; an empty list clears them; only for events"`
	Note       *string                `json:"note" description:"New note; an empty string clears it when allowed; only for events; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1500 characters"`
	OccurredAt *string                `json:"occurred_at" description:"New occurrence time as RFC 3339 with a time zone; an empty string clears it; only for events"`
	Base       *string                `json:"base" description:"New base; an empty string clears it; only for a submitted event with a commit or a session land record"`
	Metrics    *[]ledgerCorrectMetric `json:"metrics" description:"Metric values to change; null removes a metric; an empty list changes none; only for events"`
	Question   *string                `json:"question" description:"New question; cannot be empty; only for a user decision; one line of inline Markdown, at most 200 characters"`
	Choice     *string                `json:"choice" description:"New choice; cannot be empty; only for a user decision; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1000 characters"`
}

type ledgerCorrectMetric struct {
	Name     string   `json:"name" required:"true" description:"Metric name"`
	Value    *float64 `json:"value" required:"true" nullable:"true" description:"New value, not negative; null removes the metric"`
	valueSet bool
}

func (m *ledgerCorrectMetric) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "name", "value"); err != nil {
		return err
	}
	var raw struct {
		Name  *string         `json:"name"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = ledgerCorrectMetric{}
	if raw.Name != nil {
		m.Name = *raw.Name
	}
	if len(raw.Value) > 0 {
		m.valueSet = true
		if !bytes.Equal(bytes.TrimSpace(raw.Value), []byte("null")) {
			var value float64
			if err := json.Unmarshal(raw.Value, &value); err != nil {
				return err
			}
			m.Value = &value
		}
	}
	return nil
}

type ledgerCorrectOutput struct {
	Event    *ledgerEvent    `json:"event,omitempty" description:"Corrected event"`
	Decision *ledgerDecision `json:"decision,omitempty" description:"Corrected decision"`
}

var correctOperation = speedhttp.NewOperation[ledgerCorrectInput, ledgerCorrectOutput](
	"ledger.correct",
	http.MethodPost,
	"/ledger/correct",
	"Correct reported content on an event or a user decision",
	"Correct reported content in place and keep the previous content in correction records. Fields that are not written stay unchanged. An empty string clears reason, occurred_at or base; an empty causes list clears causes; note can be cleared only when the event allows it; question and choice cannot be empty; a metric with a null value is removed and an empty metrics list changes none. Correcting the base of a session land record replaces its segment commits when they can be computed and clears them otherwise. When the new content equals the current content, nothing is recorded and the current content is returned.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "Event or decision to correct and the new content.",
		Required:    true,
		Name:        "ledgerCorrectBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Corrected event or decision.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

//go:embed openapi/ledger_correct.json
var ledgerCorrectDocument []byte

func correctTool() tool {
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: ledgerCorrectDocument,
		},
		operation: correctOperation,
		handler: func(s *service) gin.HandlerFunc {
			return correctOperation.Handle(apperr.Handler(func(ctx context.Context, in ledgerCorrectInput) (ledgerCorrectOutput, error) {
				return s.correct(ctx, in)
			}))
		},
	}
}

type correctionTargetKind int

const (
	correctionEvent correctionTargetKind = iota + 1
	correctionDecision
)

type correctionRequest struct {
	kind       correctionTargetKind
	eventID    EventID
	decisionID DecisionID
	why        string
	Reason     *string
	Causes     *[]ledgerCauseInput
	Note       *string
	OccurredAt *string
	Base       *string
	Metrics    *[]ledgerCorrectMetric
	Question   *string
	Choice     *string
}

type correctionMetric struct {
	name  string
	value *float64
}

type eventCorrectionValues struct {
	reason     string
	causes     []Cause
	note       string
	occurredAt time.Time
	base       string
	metrics    []correctionMetric
}

type correctionPrep struct {
	req            correctionRequest
	eventRow       eventRow
	itemRow        itemRow
	decisionRow    decisionRow
	values         eventCorrectionValues
	resolvedBase   string
	segmentCommits []string
	segmentKnown   bool
}

func parseCorrectionRequest(in ledgerCorrectInput) (correctionRequest, error) {
	var req correctionRequest
	if (in.Event == nil) == (in.Decision == nil) {
		return req, apperr.New(apperr.InvalidArgument, "write exactly one of event or decision")
	}
	if in.Event != nil {
		if *in.Event <= 0 {
			return req, apperr.New(apperr.InvalidArgument, "event must be greater than zero, got %d", *in.Event)
		}
		req.kind = correctionEvent
		req.eventID = EventID(*in.Event)
	} else {
		if *in.Decision <= 0 {
			return req, apperr.New(apperr.InvalidArgument, "decision must be greater than zero, got %d", *in.Decision)
		}
		req.kind = correctionDecision
		req.decisionID = DecisionID(*in.Decision)
	}
	if !hasText(in.Why) {
		return req, apperr.New(apperr.InvalidArgument, "missing required field why")
	}
	req.why = in.Why
	req.Reason = in.Reason
	req.Causes = in.Causes
	req.Note = in.Note
	req.OccurredAt = in.OccurredAt
	req.Base = in.Base
	req.Metrics = in.Metrics
	req.Question = in.Question
	req.Choice = in.Choice
	if in.Reason == nil && in.Causes == nil && in.Note == nil && in.OccurredAt == nil &&
		in.Base == nil && in.Metrics == nil && in.Question == nil && in.Choice == nil {
		return req, apperr.New(apperr.InvalidArgument, "at least one field to correct is required")
	}
	if req.kind == correctionEvent && (in.Question != nil || in.Choice != nil) {
		return req, apperr.New(apperr.InvalidArgument, "question and choice can only be corrected on a decision")
	}
	if req.kind == correctionDecision && (in.Reason != nil || in.Causes != nil || in.Note != nil ||
		in.OccurredAt != nil || in.Base != nil || in.Metrics != nil) {
		return req, apperr.New(apperr.InvalidArgument,
			"reason, causes, note, occurred_at, base and metrics can only be corrected on an event")
	}
	if in.Question != nil && !hasText(*in.Question) {
		return req, apperr.New(apperr.InvalidArgument, "question cannot be empty")
	}
	if in.Choice != nil && !hasText(*in.Choice) {
		return req, apperr.New(apperr.InvalidArgument, "choice cannot be empty")
	}
	if err := mdtext.Why.Check("why", in.Why); err != nil {
		return req, err
	}
	for _, c := range []struct {
		spec  mdtext.Spec
		path  string
		value *string
	}{
		{mdtext.EventReason, "reason", in.Reason},
		{mdtext.Note, "note", in.Note},
		{mdtext.Question, "question", in.Question},
		{mdtext.Choice, "choice", in.Choice},
	} {
		if c.value == nil {
			continue
		}
		if err := c.spec.Check(c.path, *c.value); err != nil {
			return req, err
		}
	}
	return req, nil
}

func (s *service) correct(ctx context.Context, in ledgerCorrectInput) (ledgerCorrectOutput, error) {
	if err := recordInterrupted(ctx); err != nil {
		return ledgerCorrectOutput{}, err
	}
	at := s.clock.Now()

	var prep *correctionPrep
	if err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		if _, err := s.sessions.Require(ctx, tx); err != nil {
			return err
		}
		req, err := parseCorrectionRequest(in)
		if err != nil {
			return err
		}
		prep, err = s.prepareCorrection(ctx, tx, req)
		return err
	}); err != nil {
		return ledgerCorrectOutput{}, err
	}

	if err := s.resolveCorrectionExternal(ctx, prep); err != nil {
		return ledgerCorrectOutput{}, err
	}
	if err := recordInterrupted(ctx); err != nil {
		return ledgerCorrectOutput{}, err
	}

	var out ledgerCorrectOutput
	if err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		var err error
		out, err = s.applyCorrection(w, prep)
		return err
	}); err != nil {
		return ledgerCorrectOutput{}, err
	}
	return out, nil
}

func (s *service) prepareCorrection(ctx context.Context, tx *gorm.DB, req correctionRequest) (*correctionPrep, error) {
	prep := &correctionPrep{req: req}
	switch req.kind {
	case correctionEvent:
		row, found, err := fetchCorrectEventRow(tx, req.eventID)
		if err != nil {
			return nil, fmt.Errorf("ledger: loading event %d: %w", req.eventID, err)
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "event %d does not exist", req.eventID)
		}
		if row.DeletedAt != nil {
			return nil, apperr.New(apperr.InvalidArgument, "event %d is deleted and cannot be corrected", req.eventID)
		}
		item, found, err := fetchCorrectItemRow(tx, row.ItemID)
		if err != nil {
			return nil, fmt.Errorf("ledger: loading item %d: %w", row.ItemID, err)
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", row.ItemID)
		}
		values, err := validateEventCorrection(tx, row, req)
		if err != nil {
			return nil, err
		}
		prep.eventRow = row
		prep.itemRow = item
		prep.values = values
	case correctionDecision:
		row, found, err := fetchCorrectDecisionRow(tx, req.decisionID)
		if err != nil {
			return nil, fmt.Errorf("ledger: loading decision %d: %w", req.decisionID, err)
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "decision %d does not exist", req.decisionID)
		}
		if err := validateDecisionCorrection(row); err != nil {
			return nil, err
		}
		prep.decisionRow = row
	default:
		return nil, fmt.Errorf("ledger: unknown correction target")
	}
	return prep, nil
}

func validateEventCorrection(tx *gorm.DB, row eventRow, req correctionRequest) (eventCorrectionValues, error) {
	var vals eventCorrectionValues
	if writeSessionValue(row.By) == 0 {
		if req.Causes != nil || req.Note != nil || req.OccurredAt != nil || req.Base != nil || req.Metrics != nil {
			return vals, apperr.New(apperr.InvalidArgument,
				"event %d was recorded by the service; only reason can be corrected", row.ID)
		}
	}
	if req.Reason != nil {
		vals.reason = normalizedText(*req.Reason)
	}
	if req.Causes != nil {
		causes, err := validateReportedCauses(tx, *req.Causes, causePlacement{
			item:      row.ItemID,
			event:     row.ID,
			eventPos:  row.Position,
			beforePos: 0,
			eventAt:   row.At.UTC(),
		})
		if err != nil {
			return vals, err
		}
		vals.causes = causes
	}
	if req.Note != nil {
		vals.note = normalizedText(*req.Note)
		if vals.note == "" && eventRequiresNote(row) {
			return vals, apperr.New(apperr.InvalidArgument,
				"note cannot be empty for %s event %d", row.Event, row.ID)
		}
	}
	if req.OccurredAt != nil {
		parsed, err := parseReportedOccurredAt(*req.OccurredAt)
		if err != nil {
			return vals, err
		}
		if !parsed.IsZero() && parsed.After(row.At.UTC()) {
			return vals, apperr.New(apperr.InvalidArgument,
				"occurred_at cannot be later than the event's recording time")
		}
		vals.occurredAt = parsed
	}
	if req.Base != nil {
		if !eventBaseCorrectable(row) {
			return vals, apperr.New(apperr.InvalidArgument,
				"base can only be corrected on a submitted event with a commit or on a session land record")
		}
		base, err := normalizeRecordCommit("base", normalizedText(*req.Base))
		if err != nil {
			return vals, err
		}
		vals.base = base
	}
	if req.Metrics != nil {
		metrics, err := validateCorrectionMetrics(*req.Metrics, row.Event)
		if err != nil {
			return vals, err
		}
		vals.metrics = metrics
	}
	return vals, nil
}

func eventBaseCorrectable(row eventRow) bool {
	if row.Event == EventSubmitted {
		return hasText(row.Commit)
	}
	return row.Event == EventLanded && writeSessionValue(row.By) != 0
}

func eventRequiresNote(row eventRow) bool {
	switch row.Event {
	case EventReplanned, EventReturned, EventUnboarded, EventWithdrawn, EventReopened:
		return true
	case EventSubmitted:
		return !hasText(row.Commit)
	default:
		return false
	}
}

func validateDecisionCorrection(row decisionRow) error {
	source := row.Source
	if source == "" {
		source = decisionSourceSession
	}
	if source != decisionSourceUser {
		return apperr.New(apperr.InvalidArgument,
			"decision %d was not made by the user and cannot be corrected", row.ID)
	}
	return nil
}

func validateCorrectionMetrics(raw []ledgerCorrectMetric, event Event) ([]correctionMetric, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]correctionMetric, 0, len(raw))
	for i, metric := range raw {
		prefix := fmt.Sprintf("metric %d (metrics[%d])", i+1, i)
		if !validReportedMetricName(metric.Name) {
			return nil, apperr.New(apperr.InvalidArgument,
				"%s name %q may contain only lowercase letters, digits and hyphens", prefix, metric.Name)
		}
		if seen[metric.Name] {
			return nil, apperr.New(apperr.InvalidArgument, "%s name %q is repeated in the same call", prefix, metric.Name)
		}
		if !metric.valueSet {
			return nil, apperr.New(apperr.InvalidArgument, "%s is missing required field value", prefix)
		}
		if metric.Value != nil {
			if err := validateReportedMetric(metric.Name, *metric.Value, event); err != nil {
				return nil, appendErrorPrefix(err, prefix+": ")
			}
			out = append(out, correctionMetric{name: metric.Name, value: metric.Value})
		} else {
			if serviceMetricNames[metric.Name] {
				return nil, apperr.New(apperr.InvalidArgument,
					"%s: metric %q is written by the service and cannot be corrected", prefix, metric.Name)
			}
			rule, fixed := fixedMetricRules[metric.Name]
			if fixed && !rule.allEvents && !metricEventAllowed(rule.events, event) {
				return nil, apperr.New(apperr.InvalidArgument,
					"%s: metric %q cannot be recorded on %s", prefix, metric.Name, event)
			}
			out = append(out, correctionMetric{name: metric.Name})
		}
		seen[metric.Name] = true
	}
	return out, nil
}

func (s *service) resolveCorrectionExternal(ctx context.Context, prep *correctionPrep) error {
	if prep.req.kind != correctionEvent || prep.req.Base == nil {
		return nil
	}
	if prep.values.base == "" {
		prep.resolvedBase = ""
		return nil
	}
	project := prep.itemRow.ProjectID
	resolved, err := s.resolveCorrectBase(ctx, project, prep.values.base)
	if err != nil {
		return err
	}
	prep.resolvedBase = resolved
	commits, known, err := s.resolveCorrectSegment(ctx, project, prep.eventRow.Commit, resolved)
	if err != nil {
		return err
	}
	prep.segmentCommits = commits
	prep.segmentKnown = known
	return nil
}

func (s *service) resolveCorrectBase(ctx context.Context, project external.ProjectID, sha string) (string, error) {
	resolution, err := waitRecordRemote(ctx, func(lookupCtx context.Context) (recordCommitResolution, error) {
		commit, state, resolveErr := s.external.ResolveCommit(lookupCtx, project, sha)
		return recordCommitResolution{commit: commit, state: state}, resolveErr
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		if code, ok := apperr.CodeOf(err); ok && (code == apperr.InvalidArgument || code == apperr.Stopping) {
			return "", err
		}
		return sha, nil
	}
	switch resolution.state {
	case external.CommitExists:
		if resolution.commit.SHA == "" {
			return sha, nil
		}
		return strings.ToLower(resolution.commit.SHA), nil
	case external.CommitMissing:
		return "", apperr.New(apperr.CommitNotFound, "base %q does not exist", sha)
	default:
		return sha, nil
	}
}

func (s *service) resolveCorrectSegment(ctx context.Context, project external.ProjectID, tip, base string) ([]string, bool, error) {
	if SameCommit(tip, base) {
		return nil, false, apperr.New(apperr.InvalidArgument, "base cannot be the same commit as commit %q", tip)
	}
	commits, err := waitRecordRemote(ctx, func(lookupCtx context.Context) ([]string, error) {
		return s.external.SegmentCommits(lookupCtx, project, tip, base)
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, ctxErr
		}
		if code, ok := apperr.CodeOf(err); ok && (code == apperr.InvalidArgument || code == apperr.Stopping) {
			return nil, false, err
		}
		return nil, false, nil
	}
	return commits, true, nil
}

func fetchCorrectEventRow(tx *gorm.DB, id EventID) (eventRow, bool, error) {
	var rows []eventRow
	if err := tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return eventRow{}, false, err
	}
	if len(rows) == 0 {
		return eventRow{}, false, nil
	}
	return rows[0], true, nil
}

func fetchCorrectItemRow(tx *gorm.DB, id ItemID) (itemRow, bool, error) {
	var rows []itemRow
	if err := tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return itemRow{}, false, err
	}
	if len(rows) == 0 {
		return itemRow{}, false, nil
	}
	return rows[0], true, nil
}

func fetchCorrectDecisionRow(tx *gorm.DB, id DecisionID) (decisionRow, bool, error) {
	var rows []decisionRow
	if err := tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return decisionRow{}, false, err
	}
	if len(rows) == 0 {
		return decisionRow{}, false, nil
	}
	return rows[0], true, nil
}

func (s *service) applyCorrection(w *writer, prep *correctionPrep) (ledgerCorrectOutput, error) {
	switch prep.req.kind {
	case correctionEvent:
		return s.applyEventCorrection(w, prep)
	case correctionDecision:
		return s.applyDecisionCorrection(w, prep)
	default:
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: unknown correction target")
	}
}

type correctionMetricOp struct {
	name   string
	value  float64
	remove bool
	insert bool
}

type eventCorrectionChanges struct {
	fields         []string
	before         map[string]any
	changeReason   bool
	changeCauses   bool
	changeNote     bool
	changeOccurred bool
	changeBase     bool
	metricOps      []correctionMetricOp
}

func (s *service) applyEventCorrection(w *writer, prep *correctionPrep) (ledgerCorrectOutput, error) {
	row, found, err := fetchCorrectEventRow(w.tx, prep.req.eventID)
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: loading event %d: %w", prep.req.eventID, err)
	}
	if !found {
		return ledgerCorrectOutput{}, apperr.New(apperr.NotFound, "event %d does not exist", prep.req.eventID)
	}
	if row.DeletedAt != nil {
		return ledgerCorrectOutput{}, apperr.New(apperr.InvalidArgument,
			"event %d is deleted and cannot be corrected", prep.req.eventID)
	}
	item, found, err := fetchCorrectItemRow(w.tx, row.ItemID)
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: loading item %d: %w", row.ItemID, err)
	}
	if !found {
		return ledgerCorrectOutput{}, apperr.New(apperr.NotFound, "item %d does not exist", row.ItemID)
	}
	vals, err := validateEventCorrection(w.tx, row, prep.req)
	if err != nil {
		return ledgerCorrectOutput{}, err
	}
	if prep.req.Base != nil {
		vals.base = prep.resolvedBase
	}
	oldCauses, oldMetrics, err := loadEventExtras(w.tx, []EventID{row.ID})
	if err != nil {
		return ledgerCorrectOutput{}, err
	}
	changes := buildEventCorrectionChanges(row, prep.req, vals, oldCauses[row.ID], oldMetrics[row.ID])
	if len(changes.fields) == 0 {
		shown, showErr := s.correctedEvent(w.tx, row.ItemID, row.ID)
		if showErr != nil {
			return ledgerCorrectOutput{}, showErr
		}
		return ledgerCorrectOutput{Event: shown}, nil
	}
	if applyErr := w.applyEventCorrectionChanges(row, item, vals, changes, prep); applyErr != nil {
		return ledgerCorrectOutput{}, applyErr
	}
	beforeJSON, err := json.Marshal(changes.before)
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: encoding correction before content: %w", err)
	}
	eventID := row.ID
	correction := correctionRow{
		ProjectID: item.ProjectID,
		EventID:   &eventID,
		At:        w.at.UTC(),
		By:        writeSessionPtr(w.by),
		Why:       prep.req.why,
		Before:    string(beforeJSON),
	}
	if createErr := w.tx.Create(&correction).Error; createErr != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: recording correction: %w", createErr)
	}
	data, err := json.Marshal(EventCorrectedData{Fields: changes.fields})
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: encoding event-corrected change data: %w", err)
	}
	if noteErr := w.note(Change{
		Project: item.ProjectID,
		Item:    row.ItemID,
		Kind:    ChangeEventCorrected,
		Ref:     int64(row.ID),
		Data:    data,
	}); noteErr != nil {
		return ledgerCorrectOutput{}, noteErr
	}
	if changes.changeBase {
		w.st().wakeLanding = true
	}
	shown, err := s.correctedEvent(w.tx, row.ItemID, row.ID)
	if err != nil {
		return ledgerCorrectOutput{}, err
	}
	return ledgerCorrectOutput{Event: shown}, nil
}

func buildEventCorrectionChanges(
	row eventRow,
	req correctionRequest,
	vals eventCorrectionValues,
	oldCauses []Cause,
	oldMetrics map[string]float64,
) eventCorrectionChanges {
	changes := eventCorrectionChanges{before: make(map[string]any)}
	if req.Reason != nil && vals.reason != row.Reason {
		changes.fields = append(changes.fields, "reason")
		changes.before["reason"] = row.Reason
		changes.changeReason = true
	}
	if req.Causes != nil && !slices.Equal(oldCauses, vals.causes) {
		changes.fields = append(changes.fields, "causes")
		changes.before["causes"] = causesJSON(oldCauses)
		changes.changeCauses = true
	}
	if req.Note != nil && vals.note != row.Note {
		changes.fields = append(changes.fields, "note")
		changes.before["note"] = row.Note
		changes.changeNote = true
	}
	if req.OccurredAt != nil && !sameOccurredAt(row.OccurredAt, vals.occurredAt) {
		changes.fields = append(changes.fields, "occurred_at")
		changes.before["occurred_at"] = occurredAtBefore(row.OccurredAt)
		changes.changeOccurred = true
	}
	if req.Base != nil && !sameCorrectionBase(row.Base, vals.base) {
		changes.fields = append(changes.fields, "base")
		changes.before["base"] = row.Base
		changes.changeBase = true
	}
	if req.Metrics != nil {
		metricBefore := make(map[string]any)
		for _, metric := range vals.metrics {
			oldValue, exists := oldMetrics[metric.name]
			if metric.value == nil {
				if !exists {
					continue
				}
				changes.metricOps = append(changes.metricOps, correctionMetricOp{name: metric.name, remove: true})
				metricBefore[metric.name] = oldValue
				continue
			}
			if exists {
				if oldValue == *metric.value {
					continue
				}
				changes.metricOps = append(changes.metricOps, correctionMetricOp{name: metric.name, value: *metric.value})
				metricBefore[metric.name] = oldValue
				continue
			}
			changes.metricOps = append(changes.metricOps, correctionMetricOp{name: metric.name, value: *metric.value, insert: true})
			metricBefore[metric.name] = nil
		}
		if len(changes.metricOps) > 0 {
			changes.fields = append(changes.fields, "metrics")
			changes.before["metrics"] = metricBefore
		}
	}
	return changes
}

func sameCorrectionBase(old, current string) bool {
	if old == "" || current == "" {
		return old == current
	}
	return SameCommit(old, current)
}

func sameOccurredAt(old *time.Time, current time.Time) bool {
	if old == nil {
		return current.IsZero()
	}
	if current.IsZero() {
		return false
	}
	return old.UTC().Equal(current.UTC())
}

func occurredAtBefore(old *time.Time) any {
	if old == nil {
		return nil
	}
	return old.UTC()
}

type causeJSON struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

func causesJSON(causes []Cause) []causeJSON {
	out := make([]causeJSON, 0, len(causes))
	for _, cause := range causes {
		out = append(out, causeJSON{Kind: cause.Kind, ID: cause.ID})
	}
	return out
}

func (w *writer) applyEventCorrectionChanges(
	row eventRow,
	item itemRow,
	vals eventCorrectionValues,
	changes eventCorrectionChanges,
	prep *correctionPrep,
) error {
	updates := make(map[string]any)
	if changes.changeReason {
		updates["reason"] = vals.reason
	}
	if changes.changeNote {
		updates["note"] = vals.note
	}
	if changes.changeOccurred {
		updates["occurred_at"] = writeTimePtr(vals.occurredAt)
	}
	if changes.changeBase {
		updates["base"] = vals.base
	}
	if len(updates) > 0 {
		if err := w.tx.Model(&eventRow{}).Where("id = ?", row.ID).Updates(updates).Error; err != nil {
			return err
		}
	}
	if affected, err := resetChangeRowsForCorrection(w.tx, row, changes.fields, w.at); err != nil {
		return err
	} else if affected {
		w.st().wakeChanges = true
	}
	if changes.changeBase {
		if err := w.s.resetSizeForBaseChange(w.tx, row.ID); err != nil {
			return err
		}
	}
	if changes.changeCauses {
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&eventCauseRow{}).Error; err != nil {
			return err
		}
		if err := w.writeEventCauses(row.ID, vals.causes); err != nil {
			return err
		}
	}
	if err := w.applyMetricCorrection(row, item, changes.metricOps); err != nil {
		return err
	}
	if changes.changeBase && row.Event == EventLanded {
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&segmentCommitRow{}).Error; err != nil {
			return err
		}
		if vals.base != "" && prep.segmentKnown {
			if err := w.writeSegmentCommits(row.ID, prep.segmentCommits); err != nil {
				return err
			}
		}
		if err := rebuildCorrectedLandedTrace(w.tx, item, row, vals, prep); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) applyMetricCorrection(row eventRow, item itemRow, ops []correctionMetricOp) error {
	for _, op := range ops {
		switch {
		case op.remove:
			if err := w.tx.Where("event_id = ? AND name = ?", row.ID, op.name).Delete(&metricRow{}).Error; err != nil {
				return err
			}
		case op.insert:
			itemID := item.ID
			eventID := row.ID
			metric := metricRow{
				ProjectID: item.ProjectID,
				ItemID:    &itemID,
				EventID:   &eventID,
				Name:      op.name,
				Value:     op.value,
				At:        row.At,
			}
			if err := w.tx.Create(&metric).Error; err != nil {
				return err
			}
		default:
			if err := w.tx.Model(&metricRow{}).Where("event_id = ? AND name = ?", row.ID, op.name).
				Update("value", op.value).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *service) applyDecisionCorrection(w *writer, prep *correctionPrep) (ledgerCorrectOutput, error) {
	row, found, err := fetchCorrectDecisionRow(w.tx, prep.req.decisionID)
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: loading decision %d: %w", prep.req.decisionID, err)
	}
	if !found {
		return ledgerCorrectOutput{}, apperr.New(apperr.NotFound, "decision %d does not exist", prep.req.decisionID)
	}
	if validateErr := validateDecisionCorrection(row); validateErr != nil {
		return ledgerCorrectOutput{}, validateErr
	}
	var fields []string
	before := make(map[string]any)
	updates := make(map[string]any)
	if prep.req.Question != nil && *prep.req.Question != row.Question {
		fields = append(fields, "question")
		before["question"] = row.Question
		updates["question"] = *prep.req.Question
	}
	if prep.req.Choice != nil && *prep.req.Choice != row.Choice {
		fields = append(fields, "choice")
		before["choice"] = row.Choice
		updates["choice"] = *prep.req.Choice
	}
	if len(fields) == 0 {
		shown, showErr := s.correctedDecision(w.tx, row.ID)
		if showErr != nil {
			return ledgerCorrectOutput{}, showErr
		}
		return ledgerCorrectOutput{Decision: shown}, nil
	}
	if updateErr := w.tx.Model(&decisionRow{}).Where("id = ?", row.ID).Updates(updates).Error; updateErr != nil {
		return ledgerCorrectOutput{}, updateErr
	}
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: encoding correction before content: %w", err)
	}
	decisionID := row.ID
	correction := correctionRow{
		ProjectID:  row.ProjectID,
		DecisionID: &decisionID,
		At:         w.at.UTC(),
		By:         writeSessionPtr(w.by),
		Why:        prep.req.why,
		Before:     string(beforeJSON),
	}
	if createErr := w.tx.Create(&correction).Error; createErr != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: recording correction: %w", createErr)
	}
	data, err := json.Marshal(DecisionCorrectedData{Fields: fields})
	if err != nil {
		return ledgerCorrectOutput{}, fmt.Errorf("ledger: encoding decision-corrected change data: %w", err)
	}
	if noteErr := w.note(Change{
		Project: row.ProjectID,
		Item:    loadItemIDValue(row.ItemID),
		Kind:    ChangeDecisionCorrected,
		Ref:     int64(row.ID),
		Data:    data,
	}); noteErr != nil {
		return ledgerCorrectOutput{}, noteErr
	}
	shown, err := s.correctedDecision(w.tx, row.ID)
	if err != nil {
		return ledgerCorrectOutput{}, err
	}
	return ledgerCorrectOutput{Decision: shown}, nil
}

func (s *service) correctedEvent(tx *gorm.DB, itemID ItemID, eventID EventID) (*ledgerEvent, error) {
	events, err := s.showEvents(tx, itemID)
	if err != nil {
		return nil, err
	}
	for i := range events {
		if events[i].ID == int64(eventID) {
			event := events[i]
			return &event, nil
		}
	}
	return nil, fmt.Errorf("ledger: corrected event %d is missing from item %d", eventID, itemID)
}

func (s *service) correctedDecision(tx *gorm.DB, decisionID DecisionID) (*ledgerDecision, error) {
	row, found, err := fetchCorrectDecisionRow(tx, decisionID)
	if err != nil {
		return nil, fmt.Errorf("ledger: loading decision %d: %w", decisionID, err)
	}
	if !found {
		return nil, apperr.New(apperr.NotFound, "decision %d does not exist", decisionID)
	}
	shown, err := s.showDecisions(tx, []decisionRow{row})
	if err != nil {
		return nil, err
	}
	if len(shown) != 1 {
		return nil, fmt.Errorf("ledger: loaded %d decisions for %d", len(shown), decisionID)
	}
	return &shown[0], nil
}

// Corrections counts the corrections recorded in the project at or after since.
// A query failure is logged and returned, unless the transaction context has
// ended and the error is a cancellation artifact.
func (s *service) Corrections(tx *gorm.DB, project external.ProjectID, since time.Time) (int, error) {
	query := tx.Model(&correctionRow{}).Where("project_id = ?", project)
	if !since.IsZero() {
		query = query.Where("at >= ?", since.UTC())
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		if !transactionCanceled(tx, err) {
			logger := s.logger
			if logger == nil {
				logger = log.Default()
			}
			logger.Warn("ledger: counting corrections failed",
				"project", project, "since", since, "error", err)
		}
		return 0, fmt.Errorf("ledger: counting corrections for project %d: %w", project, err)
	}
	return int(count), nil
}

type correctionBeforeFields struct {
	Reason     *string             `json:"reason"`
	Causes     *[]causeJSON        `json:"causes"`
	Note       *string             `json:"note"`
	OccurredAt json.RawMessage     `json:"occurred_at"`
	Base       *string             `json:"base"`
	Metrics    map[string]*float64 `json:"metrics"`
	Question   *string             `json:"question"`
	Choice     *string             `json:"choice"`
}

func parseCorrectionBefore(raw string) (correctionBeforeFields, error) {
	var before correctionBeforeFields
	if err := json.Unmarshal([]byte(raw), &before); err != nil {
		return before, err
	}
	return before, nil
}

func loadOriginalEventContent(tx *gorm.DB, events []bookEvent) ([]bookEvent, error) {
	out := append([]bookEvent(nil), events...)
	ids := make([]int64, 0, len(events))
	seen := make(map[EventID]bool, len(events))
	for _, event := range events {
		if event.ID == 0 || seen[event.ID] {
			continue
		}
		seen[event.ID] = true
		ids = append(ids, int64(event.ID))
	}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []correctionRow
	if err := forEachIDChunk(ids, func(chunk []int64) error {
		var chunkRows []correctionRow
		if err := tx.Where("event_id IN ?", chunk).Order("id ASC").Find(&chunkRows).Error; err != nil {
			return fmt.Errorf("ledger: loading event corrections: %w", err)
		}
		rows = append(rows, chunkRows...)
		return nil
	}); err != nil {
		return nil, err
	}
	type originalFields struct {
		note, base       string
		hasNote, hasBase bool
	}
	originals := make(map[EventID]*originalFields)
	for _, row := range rows {
		if row.EventID == nil {
			continue
		}
		before, err := parseCorrectionBefore(row.Before)
		if err != nil {
			return nil, fmt.Errorf("ledger: decoding correction %d: %w", row.ID, err)
		}
		original := originals[*row.EventID]
		if original == nil {
			original = &originalFields{}
			originals[*row.EventID] = original
		}
		if !original.hasNote && before.Note != nil {
			original.note = *before.Note
			original.hasNote = true
		}
		if !original.hasBase && before.Base != nil {
			original.base = *before.Base
			original.hasBase = true
		}
	}
	for i := range out {
		original := originals[out[i].ID]
		if original == nil {
			continue
		}
		if original.hasNote {
			out[i].Note = original.note
		}
		if original.hasBase {
			out[i].Base = original.base
		}
	}
	return out, nil
}

func loadOriginalDecisionContent(tx *gorm.DB, rows []decisionRow) (map[DecisionID]string, map[DecisionID]string, error) {
	questions := make(map[DecisionID]string)
	choices := make(map[DecisionID]string)
	if len(rows) == 0 {
		return questions, choices, nil
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = int64(row.ID)
	}
	var corrections []correctionRow
	if err := forEachIDChunk(ids, func(chunk []int64) error {
		var rows []correctionRow
		if err := tx.Where("decision_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading decision corrections: %w", err)
		}
		corrections = append(corrections, rows...)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	for _, correction := range corrections {
		if correction.DecisionID == nil {
			continue
		}
		id := *correction.DecisionID
		before, err := parseCorrectionBefore(correction.Before)
		if err != nil {
			return nil, nil, fmt.Errorf("ledger: decoding correction %d: %w", correction.ID, err)
		}
		if _, ok := questions[id]; !ok && before.Question != nil {
			questions[id] = *before.Question
		}
		if _, ok := choices[id]; !ok && before.Choice != nil {
			choices[id] = *before.Choice
		}
	}
	return questions, choices, nil
}
