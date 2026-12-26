package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_record.json
var ledgerRecordDocument []byte

type ledgerRecordInput struct {
	Items      []string             `json:"items" required:"true" description:"Items; duplicates count once"`
	Event      Event                `json:"event" required:"true" description:"Event, excluding created"`
	Assignee   string               `json:"assignee" description:"Session to assign to, written as the session name"`
	Commit     string               `json:"commit" description:"Commit, may be abbreviated"`
	Base       string               `json:"base" description:"Base, may be abbreviated"`
	Branch     string               `json:"branch" description:"Branch name"`
	Note       string               `json:"note" description:"Note on the event; for returned, unboarded, withdrawn and reopened it is the reason; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1500 characters"`
	Reason     string               `json:"reason" description:"Why the event happened, one sentence; one line of inline Markdown, at most 200 characters"`
	Causes     []ledgerCauseInput   `json:"causes" description:"What caused the event; each names an event, decision, pending item or wait"`
	OccurredAt string               `json:"occurred_at" description:"When the event occurred, as RFC 3339 with a time zone"`
	Metrics    []ledgerRecordMetric `json:"metrics" description:"Metrics invisible to the service"`
	Before     *int64               `json:"before" description:"For backfilling, the event it occurred before, as an event ID"`
}

type ledgerRecordMetric struct {
	Name  string   `json:"name" required:"true" description:"Metric name"`
	Value *float64 `json:"value" required:"true" description:"Metric value, not negative"`
}

func (m *ledgerRecordMetric) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "name", "value"); err != nil {
		return err
	}
	type plain ledgerRecordMetric
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*m = ledgerRecordMetric(decoded)
	return nil
}

type ledgerRecordOutput struct {
	Records []ledgerRecordResult `json:"records" description:"Recorded results, in input order"`
}

type ledgerRecordResult struct {
	Item      ledgerItem `json:"item" description:"Item"`
	Event     Event      `json:"event" description:"Event"`
	EventID   int64      `json:"event_id" description:"Event ID"`
	At        time.Time  `json:"at" description:"Event time"`
	Duplicate bool       `json:"duplicate" description:"True when the original record was returned and nothing was added"`
}

var recordOperation = speedhttp.NewOperation[ledgerRecordInput, ledgerRecordOutput](
	"ledger.record",
	http.MethodPost,
	"/ledger/record",
	"Record the same event for one or more items",
	"Record an event; the service fills in the time and recorder. Duplicate registration returns the original record without adding a new one; backfilled events are positioned as specified by before.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "Event, items and extra fields to record.",
		Required:    true,
		Name:        "ledgerRecordBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Result recorded for each item, in input order.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

func recordTool() tool {
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: ledgerRecordDocument,
		},
		operation: recordOperation,
		handler: func(s *service) gin.HandlerFunc {
			return recordOperation.Handle(apperr.Handler(func(ctx context.Context, in ledgerRecordInput) (ledgerRecordOutput, error) {
				return s.recordEvents(ctx, in)
			}))
		},
	}
}

type recordMetric struct {
	name  string
	value float64
}

type recordTarget struct {
	id      ItemID
	kind    Kind
	project external.ProjectID
	index   int
}

type recordPrep struct {
	items      []recordTarget
	event      Event
	branch     string
	note       string
	reason     string
	causes     []ledgerCauseInput
	occurredAt time.Time
	assignee   session.SessionID
	before     EventID
	metrics    []recordMetric
	commit     string
	base       string
}

type recordCommitPlan struct {
	commit         external.Commit
	base           string
	commitResolved bool
	baseResolved   bool
	commits        []string
}

type recordOutcome struct {
	event     Event
	eventID   EventID
	at        time.Time
	duplicate bool
}

func (s *service) recordEvents(ctx context.Context, in ledgerRecordInput) (ledgerRecordOutput, error) {
	if err := recordInterrupted(ctx); err != nil {
		return ledgerRecordOutput{}, err
	}
	at := s.clock.Now()

	var prep *recordPrep
	if err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var err error
		prep, err = s.prepareRecord(ctx, tx, in, at)
		return err
	}); err != nil {
		return ledgerRecordOutput{}, err
	}

	plans, err := s.resolveRecordCommits(ctx, prep)
	if err != nil {
		return ledgerRecordOutput{}, err
	}
	if err := recordInterrupted(ctx); err != nil {
		return ledgerRecordOutput{}, err
	}

	var out ledgerRecordOutput
	if err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		if err := s.recheckWritable(w.tx, "assignee", prep.assignee); err != nil {
			return err
		}
		records, err := s.writeRecord(w, prep, plans)
		if err != nil {
			return err
		}
		out = ledgerRecordOutput{Records: records}
		return nil
	}); err != nil {
		return ledgerRecordOutput{}, err
	}
	return out, nil
}

func (s *service) prepareRecord(ctx context.Context, tx *gorm.DB, in ledgerRecordInput, at time.Time) (*recordPrep, error) {
	if _, err := s.sessions.Require(ctx, tx); err != nil {
		return nil, err
	}
	if len(in.Items) == 0 {
		return nil, apperr.New(apperr.InvalidArgument, "items cannot be empty")
	}

	raw := recordFields{
		Event:    in.Event,
		Assignee: in.Assignee,
		Commit:   in.Commit,
		Base:     in.Base,
		Branch:   in.Branch,
		Note:     in.Note,
	}
	if err := checkEventFields(raw); err != nil {
		return nil, err
	}
	if err := mdtext.EventReason.Check("reason", in.Reason); err != nil {
		return nil, err
	}
	if err := mdtext.Note.Check("note", in.Note); err != nil {
		return nil, err
	}
	occurredAt, err := parseReportedOccurredAt(in.OccurredAt)
	if err != nil {
		return nil, err
	}
	if !occurredAt.IsZero() && occurredAt.After(at) {
		return nil, apperr.New(apperr.InvalidArgument, "occurred_at cannot be later than the recording time")
	}
	metrics, err := validateRecordMetrics(in.Metrics, in.Event)
	if err != nil {
		return nil, err
	}
	var before EventID
	if in.Before != nil {
		before = EventID(*in.Before)
		if before < 0 {
			return nil, apperr.New(apperr.InvalidArgument, "before must be an event ID, got %d", before)
		}
	}

	targets := make([]recordTarget, 0, len(in.Items))
	seen := make(map[ItemID]bool, len(in.Items))
	for i, ref := range in.Items {
		item, resolveErr := s.ResolveItem(ctx, tx, ref, "")
		if resolveErr != nil {
			return nil, appendErrorPrefix(resolveErr, recordItemPrefix(i))
		}
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		targets = append(targets, recordTarget{
			id:      item.ID,
			kind:    item.Kind,
			project: item.Project,
			index:   i,
		})
	}

	if len(targets) > 1 && (in.Before != nil || len(metrics) > 0) {
		return nil, apperr.New(apperr.InvalidArgument, "items can contain only one item when before or metrics is given")
	}

	for _, target := range targets {
		if !in.Event.AppliesTo(target.kind) {
			return nil, apperr.New(apperr.EventNotApplicable,
				"%s item %d is a %s; event %s applies to %s",
				recordItemPrefix(target.index), target.id, target.kind.Label(), in.Event, recordApplicableKinds(in.Event))
		}
	}

	var assigneeID session.SessionID
	if name := normalizedText(raw.Assignee); name != "" {
		target, lookupErr := s.writableSession(tx, "assignee", name)
		if lookupErr != nil {
			return nil, lookupErr
		}
		assigneeID = target.ID
	}

	var beforePos int
	if in.Before != nil {
		var beforeErr error
		beforePos, beforeErr = checkRecordBefore(tx, targets[0].id, before)
		if beforeErr != nil {
			return nil, beforeErr
		}
	}

	commit, err := normalizeRecordCommit("commit", normalizedText(raw.Commit))
	if err != nil {
		return nil, err
	}
	base, err := normalizeRecordCommit("base", normalizedText(raw.Base))
	if err != nil {
		return nil, err
	}
	placement := causePlacement{item: targets[0].id, beforePos: beforePos, eventAt: at}
	if _, err := validateReportedCauses(tx, in.Causes, placement); err != nil {
		return nil, err
	}

	return &recordPrep{
		items:      targets,
		event:      in.Event,
		branch:     normalizedText(raw.Branch),
		note:       normalizedText(raw.Note),
		reason:     normalizedText(in.Reason),
		causes:     in.Causes,
		occurredAt: occurredAt,
		assignee:   assigneeID,
		before:     before,
		metrics:    metrics,
		commit:     commit,
		base:       base,
	}, nil
}

func recordItemPrefix(index int) string {
	return fmt.Sprintf("item %d (items[%d]): ", index+1, index)
}

func recordApplicableKinds(e Event) string {
	labels := make([]string, 0, 3)
	for _, kind := range []Kind{KindTask, KindUnit, KindWorkItem} {
		if e.AppliesTo(kind) {
			labels = append(labels, kind.Label())
		}
	}
	return strings.Join(labels, ", ")
}

func validateRecordMetrics(raw []ledgerRecordMetric, event Event) ([]recordMetric, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]recordMetric, 0, len(raw))
	for i, metric := range raw {
		prefix := fmt.Sprintf("metric %d (metrics[%d])", i+1, i)
		if !validReportedMetricName(metric.Name) {
			return nil, apperr.New(apperr.InvalidArgument,
				"%s name %q may contain only lowercase letters, digits and hyphens", prefix, metric.Name)
		}
		if seen[metric.Name] {
			return nil, apperr.New(apperr.InvalidArgument, "%s name %q is repeated in the same call", prefix, metric.Name)
		}
		if metric.Value == nil {
			return nil, apperr.New(apperr.InvalidArgument, "%s is missing required field value", prefix)
		}
		value := *metric.Value
		if err := validateReportedMetric(metric.Name, value, event); err != nil {
			return nil, appendErrorPrefix(err, prefix+": ")
		}
		seen[metric.Name] = true
		out = append(out, recordMetric{name: metric.Name, value: value})
	}
	return out, nil
}

func checkRecordBefore(tx *gorm.DB, item ItemID, before EventID) (int, error) {
	var rows []eventRow
	if err := tx.Where("id = ?", before).Limit(1).Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("ledger: loading event %d: %w", before, err)
	}
	if len(rows) == 0 || rows[0].ItemID != item {
		return 0, apperr.New(apperr.NotFound, "event %d does not belong to item %d", before, item)
	}
	if rows[0].DeletedAt != nil {
		return 0, apperr.New(apperr.NotFound, "event %d is deleted", before)
	}
	if rows[0].Event == EventCreated {
		return 0, apperr.New(apperr.InvalidArgument, "an event cannot be backfilled before creation")
	}
	return rows[0].Position, nil
}

func checkRecordBeforeInBook(events []bookEvent, item ItemID, before EventID) error {
	for _, ev := range events {
		if ev.ID != before {
			continue
		}
		if ev.Deleted {
			return apperr.New(apperr.NotFound, "event %d is deleted", before)
		}
		if ev.Event == EventCreated {
			return apperr.New(apperr.InvalidArgument, "an event cannot be backfilled before creation")
		}
		return nil
	}
	return apperr.New(apperr.NotFound, "event %d does not belong to item %d", before, item)
}

func normalizeRecordCommit(field, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) < 7 || len(value) > 64 || !isRecordHex(value) {
		return "", apperr.New(apperr.InvalidArgument, "%s must be a 7 to 64 digit hexadecimal number, got %q", field, value)
	}
	return strings.ToLower(value), nil
}

func isRecordHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (s *service) resolveRecordCommits(ctx context.Context, prep *recordPrep) (map[external.ProjectID]recordCommitPlan, error) {
	plans := make(map[external.ProjectID]recordCommitPlan)
	if prep.commit == "" && prep.base == "" {
		return plans, nil
	}

	projects := make([]external.ProjectID, 0, len(prep.items))
	seen := make(map[external.ProjectID]bool, len(prep.items))
	for _, target := range prep.items {
		if seen[target.project] {
			continue
		}
		seen[target.project] = true
		projects = append(projects, target.project)
	}

	for _, project := range projects {
		index := recordProjectItemIndex(prep.items, project)
		plan := plans[project]
		if prep.commit != "" {
			resolved, ok, err := s.resolveRecordCommit(ctx, project, prep.commit, index, "commit")
			if err != nil {
				return nil, err
			}
			plan.commit = resolved
			plan.commitResolved = ok
		}
		if prep.base != "" {
			resolved, ok, err := s.resolveRecordCommit(ctx, project, prep.base, index, "base")
			if err != nil {
				return nil, err
			}
			plan.base = resolved.SHA
			plan.baseResolved = ok
		}
		plans[project] = plan
	}

	if !recordNeedsBaseCheck(prep.event, prep.base) {
		return plans, nil
	}
	for _, project := range projects {
		plan := plans[project]
		if plan.commit.SHA != "" && plan.base != "" && SameCommit(plan.commit.SHA, plan.base) {
			index := recordProjectItemIndex(prep.items, project)
			return nil, apperr.New(apperr.InvalidArgument,
				"%sbase cannot be the same commit as commit %q", recordItemPrefix(index), plan.commit.SHA)
		}
	}
	for _, project := range projects {
		plan := plans[project]
		if !plan.commitResolved || !plan.baseResolved {
			continue
		}
		commits, err := waitRecordRemote(ctx, func(lookupCtx context.Context) ([]string, error) {
			return s.external.SegmentCommits(lookupCtx, project, plan.commit.SHA, plan.base)
		})
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if code, ok := apperr.CodeOf(err); ok && (code == apperr.InvalidArgument || code == apperr.Stopping) {
				return nil, err
			}
			continue
		}
		if recordStoresSegmentCommits(prep.event, prep.base) {
			plan.commits = commits
			plans[project] = plan
		}
	}
	return plans, nil
}

type recordRemoteResult[T any] struct {
	value T
	err   error
}

func waitRecordRemote[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	drain := speedhttp.Draining(ctx)
	if recordDrained(drain) {
		return zero, recordStopping()
	}
	lookupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan recordRemoteResult[T], 1)
	go func() {
		value, err := call(lookupCtx)
		done <- recordRemoteResult[T]{value: value, err: err}
	}()
	select {
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if recordDrained(drain) {
			return zero, recordStopping()
		}
		return result.value, result.err
	case <-ctx.Done():
		cancel()
		return zero, ctx.Err()
	case <-drain:
		cancel()
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return zero, recordStopping()
	}
}

func recordInterrupted(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if recordDrained(speedhttp.Draining(ctx)) {
		return recordStopping()
	}
	return nil
}

func recordDrained(drain <-chan struct{}) bool {
	if drain == nil {
		return false
	}
	select {
	case <-drain:
		return true
	default:
		return false
	}
}

func recordStopping() error {
	return apperr.New(apperr.Stopping, "the service is stopping")
}

func recordProjectItemIndex(items []recordTarget, project external.ProjectID) int {
	for _, target := range items {
		if target.project == project {
			return target.index
		}
	}
	return 0
}

func (s *service) resolveRecordCommit(
	ctx context.Context,
	project external.ProjectID,
	sha string,
	itemIndex int,
	field string,
) (external.Commit, bool, error) {
	resolution, err := waitRecordRemote(ctx, func(lookupCtx context.Context) (recordCommitResolution, error) {
		commit, commitState, resolveErr := s.external.ResolveCommit(lookupCtx, project, sha)
		return recordCommitResolution{commit: commit, state: commitState}, resolveErr
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return external.Commit{}, false, ctxErr
		}
		if code, ok := apperr.CodeOf(err); ok && (code == apperr.InvalidArgument || code == apperr.Stopping) {
			return external.Commit{}, false, err
		}
		return external.Commit{SHA: sha}, false, nil
	}
	switch resolution.state {
	case external.CommitExists:
		if resolution.commit.SHA == "" {
			return external.Commit{SHA: sha}, false, nil
		}
		return external.Commit{SHA: strings.ToLower(resolution.commit.SHA), At: resolution.commit.At}, true, nil
	case external.CommitMissing:
		return external.Commit{}, false, apperr.New(apperr.CommitNotFound,
			"%s%s %q does not exist", recordItemPrefix(itemIndex), field, sha)
	default:
		return external.Commit{SHA: sha}, false, nil
	}
}

type recordCommitResolution struct {
	commit external.Commit
	state  external.CommitState
}

func recordNeedsBaseCheck(event Event, base string) bool {
	return base != "" && (event == EventSubmitted || event == EventBoarded || event == EventLanded)
}

func recordStoresSegmentCommits(event Event, base string) bool {
	return event == EventBoarded || (event == EventLanded && base != "")
}

func (s *service) writeRecord(w *writer, prep *recordPrep, plans map[external.ProjectID]recordCommitPlan) ([]ledgerRecordResult, error) {
	ids := make([]ItemID, len(prep.items))
	for i, target := range prep.items {
		ids[i] = target.id
	}
	loadedBook, err := s.loadBook(w.tx, ids...)
	if err != nil {
		return nil, err
	}

	var sharedCauses []Cause
	if prep.before == 0 {
		var causeErr error
		sharedCauses, causeErr = validateReportedCauses(w.tx, prep.causes, causePlacement{eventAt: w.at})
		if causeErr != nil {
			return nil, causeErr
		}
	}

	outcomes := make([]recordOutcome, len(prep.items))
	for i, target := range prep.items {
		item, ok := loadedBook.Items[target.id]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", target.id)
		}
		if prep.before != 0 {
			if beforeErr := checkRecordBeforeInBook(item.Events, target.id, prep.before); beforeErr != nil {
				return nil, beforeErr
			}
		}
		plan := plans[target.project]
		candidate := bookEvent{
			Event:      prep.event,
			Commit:     plan.commit.SHA,
			Base:       plan.base,
			Branch:     prep.branch,
			Note:       prep.note,
			Assignee:   prep.assignee,
			Backfilled: prep.before != 0,
		}
		originalEvents, originalErr := loadOriginalEventContent(w.tx, item.Events)
		if originalErr != nil {
			return nil, originalErr
		}
		if duplicateID, duplicate := duplicateOf(originalEvents, prep.before, candidate); duplicate {
			originalEvent := prep.event
			var originalAt time.Time
			for _, ev := range originalEvents {
				if ev.ID == duplicateID {
					originalEvent = ev.Event
					originalAt = ev.At
					break
				}
			}
			outcomes[i] = recordOutcome{event: originalEvent, eventID: duplicateID, at: originalAt, duplicate: true}
			continue
		}

		causes := sharedCauses
		if prep.before != 0 {
			rows, rowErr := w.fetchEventRows(prep.before)
			if rowErr != nil {
				return nil, rowErr
			}
			if len(rows) == 0 || rows[0].ItemID != target.id || rows[0].DeletedAt != nil {
				return nil, apperr.New(apperr.NotFound, "event %d is not available for backfilling", prep.before)
			}
			var causeErr error
			causes, causeErr = validateReportedCauses(w.tx, prep.causes,
				causePlacement{item: target.id, beforePos: rows[0].Position, eventAt: w.at})
			if causeErr != nil {
				return nil, causeErr
			}
		}

		eventID, addErr := w.addEvent(newEvent{
			Item:       target.id,
			Event:      prep.event,
			Commit:     plan.commit.SHA,
			CommitAt:   plan.commit.At,
			Base:       plan.base,
			Branch:     prep.branch,
			Note:       prep.note,
			Reason:     prep.reason,
			Causes:     causes,
			OccurredAt: prep.occurredAt,
			Assignee:   prep.assignee,
			Before:     prep.before,
			Commits:    plan.commits,
		})
		if addErr != nil {
			return nil, addErr
		}
		if metricsErr := w.recordEventMetrics(target, eventID, prep.metrics); metricsErr != nil {
			return nil, metricsErr
		}
		outcomes[i] = recordOutcome{event: prep.event, eventID: eventID, at: w.at}
	}

	loaded, err := s.loadItems(w.tx, ids...)
	if err != nil {
		return nil, err
	}
	wired, err := s.wireItems(w.tx, loaded)
	if err != nil {
		return nil, err
	}
	results := make([]ledgerRecordResult, len(wired))
	for i := range wired {
		results[i] = ledgerRecordResult{
			Item:      wired[i],
			Event:     outcomes[i].event,
			EventID:   int64(outcomes[i].eventID),
			At:        clock.Local(outcomes[i].at),
			Duplicate: outcomes[i].duplicate,
		}
	}
	return results, nil
}

func (w *writer) recordEventMetrics(target recordTarget, eventID EventID, metrics []recordMetric) error {
	if len(metrics) == 0 {
		return nil
	}
	rows := make([]metricRow, 0, len(metrics))
	for _, metric := range metrics {
		itemID := target.id
		evID := eventID
		rows = append(rows, metricRow{
			ProjectID: target.project,
			ItemID:    &itemID,
			EventID:   &evID,
			Name:      metric.name,
			Value:     metric.value,
			At:        w.at,
		})
	}
	if err := w.tx.Create(&rows).Error; err != nil {
		return fmt.Errorf("ledger: recording metrics: %w", err)
	}
	return nil
}
