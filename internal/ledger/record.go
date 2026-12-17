package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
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
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_record.json
var ledgerRecordDocument []byte

type ledgerRecordInput struct {
	Items    []string             `json:"items" required:"true" description:"条目，重复的只算一次"`
	Event    Event                `json:"event" required:"true" description:"事件，created 除外"`
	Assignee string               `json:"assignee" description:"派给哪个会话，写会话名"`
	Commit   string               `json:"commit" description:"提交，可以写缩写"`
	Base     string               `json:"base" description:"基点，可以写缩写"`
	Branch   string               `json:"branch" description:"分支名"`
	Note     string               `json:"note" description:"说明或原因，任何事件都可以写"`
	Metrics  []ledgerRecordMetric `json:"metrics" description:"服务看不到的统计信息"`
	Before   *int64               `json:"before" description:"补登时写，它发生在哪件事之前，填事件编号"`
}

type ledgerRecordMetric struct {
	Name  string   `json:"name" required:"true" description:"统计信息的名字"`
	Value *float64 `json:"value" required:"true" description:"统计信息的数值，不小于零"`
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
	Records []ledgerRecordResult `json:"records" description:"登记的结果，次序与输入相同"`
}

type ledgerRecordResult struct {
	Item      ledgerItem `json:"item" description:"条目"`
	Event     Event      `json:"event" description:"事件"`
	EventID   int64      `json:"event_id" description:"事件编号"`
	At        time.Time  `json:"at" description:"事件时刻"`
	Duplicate bool       `json:"duplicate" description:"为真表示返回的是原来那条，没有新增"`
}

var recordOperation = speedhttp.NewOperation[ledgerRecordInput, ledgerRecordOutput](
	"ledger.record",
	http.MethodPost,
	"/ledger/record",
	"给一个或几个条目登记同一件事",
	"登记事件，由服务填写时间和登记人。重复登记返回原来的记录，不新增；补登的事按 before 指定的位置排列。",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "要登记的事件、条目和附带的内容。",
		Required:    true,
		Name:        "ledgerRecordBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "每个条目登记的结果，次序与输入相同。",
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
	items    []recordTarget
	event    Event
	branch   string
	note     string
	assignee session.SessionID
	before   EventID
	metrics  []recordMetric
	commit   string
	base     string
}

type recordCommitPlan struct {
	commit         string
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
		prep, err = s.prepareRecord(ctx, tx, in)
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

func (s *service) prepareRecord(ctx context.Context, tx *gorm.DB, in ledgerRecordInput) (*recordPrep, error) {
	if _, err := s.sessions.Require(ctx, tx); err != nil {
		return nil, err
	}
	if len(in.Items) == 0 {
		return nil, apperr.New(apperr.InvalidArgument, "items 不能为空")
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
	metrics, err := validateRecordMetrics(in.Metrics)
	if err != nil {
		return nil, err
	}
	var before EventID
	if in.Before != nil {
		before = EventID(*in.Before)
		if before < 0 {
			return nil, apperr.New(apperr.InvalidArgument, "before 必须是事件编号，收到 %d", before)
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
		return nil, apperr.New(apperr.InvalidArgument, "带 before 或 metrics 时 items 只能有一个条目")
	}

	for _, target := range targets {
		if !in.Event.AppliesTo(target.kind) {
			return nil, apperr.New(apperr.EventNotApplicable,
				"%s条目 %d 是%s，事件 %s 用于%s",
				recordItemPrefix(target.index), target.id, target.kind.Label(), in.Event, recordApplicableKinds(in.Event))
		}
	}

	var assigneeID session.SessionID
	if name := normalizedText(raw.Assignee); name != "" {
		target, lookupErr := s.sessions.ByName(tx, name)
		if lookupErr != nil {
			return nil, lookupErr
		}
		assigneeID = target.ID
	}

	if in.Before != nil {
		if beforeErr := checkRecordBefore(tx, targets[0].id, before); beforeErr != nil {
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

	return &recordPrep{
		items:    targets,
		event:    in.Event,
		branch:   normalizedText(raw.Branch),
		note:     normalizedText(raw.Note),
		assignee: assigneeID,
		before:   before,
		metrics:  metrics,
		commit:   commit,
		base:     base,
	}, nil
}

func recordItemPrefix(index int) string {
	return fmt.Sprintf("第 %d 项（items[%d]）：", index+1, index)
}

func recordApplicableKinds(e Event) string {
	labels := make([]string, 0, 3)
	for _, kind := range []Kind{KindTask, KindUnit, KindWorkItem} {
		if e.AppliesTo(kind) {
			labels = append(labels, kind.Label())
		}
	}
	return strings.Join(labels, "、")
}

func validateRecordMetrics(raw []ledgerRecordMetric) ([]recordMetric, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]recordMetric, 0, len(raw))
	for i, metric := range raw {
		prefix := fmt.Sprintf("第 %d 项（metrics[%d]）", i+1, i)
		if !validRecordMetricName(metric.Name) {
			return nil, apperr.New(apperr.InvalidArgument,
				"%s的 name %q 只能含小写字母、数字和连字符，也不能是 target-ci", prefix, metric.Name)
		}
		if seen[metric.Name] {
			return nil, apperr.New(apperr.InvalidArgument, "%s的 name %q 在同一次调用里重复", prefix, metric.Name)
		}
		if metric.Value == nil {
			return nil, apperr.New(apperr.InvalidArgument, "%s缺少必填字段 value", prefix)
		}
		value := *metric.Value
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return nil, apperr.New(apperr.InvalidArgument, "%s的 value 不能小于零", prefix)
		}
		seen[metric.Name] = true
		out = append(out, recordMetric{name: metric.Name, value: value})
	}
	return out, nil
}

func validRecordMetricName(name string) bool {
	if name == "" || name == "target-ci" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func checkRecordBefore(tx *gorm.DB, item ItemID, before EventID) error {
	var rows []eventRow
	if err := tx.Where("id = ?", before).Limit(1).Find(&rows).Error; err != nil {
		return fmt.Errorf("ledger: loading event %d: %w", before, err)
	}
	if len(rows) == 0 || rows[0].ItemID != item {
		return apperr.New(apperr.NotFound, "事件 %d 不属于条目 %d", before, item)
	}
	if rows[0].DeletedAt != nil {
		return apperr.New(apperr.NotFound, "事件 %d 已删除", before)
	}
	if rows[0].Event == EventCreated {
		return apperr.New(apperr.InvalidArgument, "不能把事件补登在建立之前")
	}
	return nil
}

func checkRecordBeforeInBook(events []bookEvent, item ItemID, before EventID) error {
	for _, ev := range events {
		if ev.ID != before {
			continue
		}
		if ev.Deleted {
			return apperr.New(apperr.NotFound, "事件 %d 已删除", before)
		}
		if ev.Event == EventCreated {
			return apperr.New(apperr.InvalidArgument, "不能把事件补登在建立之前")
		}
		return nil
	}
	return apperr.New(apperr.NotFound, "事件 %d 不属于条目 %d", before, item)
}

func normalizeRecordCommit(field, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) < 7 || len(value) > 64 || !isRecordHex(value) {
		return "", apperr.New(apperr.InvalidArgument, "%s 必须是 7 到 64 位的十六进制数，收到 %q", field, value)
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
			plan.base = resolved
			plan.baseResolved = ok
		}
		plans[project] = plan
	}

	if !recordNeedsSegmentCommits(prep.event, prep.base) {
		return plans, nil
	}
	for _, project := range projects {
		plan := plans[project]
		if plan.commit != "" && plan.base != "" && SameCommit(plan.commit, plan.base) {
			index := recordProjectItemIndex(prep.items, project)
			return nil, apperr.New(apperr.InvalidArgument,
				"%sbase 不能和 commit 是同一个提交 %q", recordItemPrefix(index), plan.commit)
		}
	}
	for _, project := range projects {
		plan := plans[project]
		if !plan.commitResolved || !plan.baseResolved {
			continue
		}
		commits, err := waitRecordRemote(ctx, func(lookupCtx context.Context) ([]string, error) {
			return s.external.SegmentCommits(lookupCtx, project, plan.commit, plan.base)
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
		plan.commits = commits
		plans[project] = plan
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
	return apperr.New(apperr.Stopping, "服务正在停止")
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
) (string, bool, error) {
	resolution, err := waitRecordRemote(ctx, func(lookupCtx context.Context) (recordCommitResolution, error) {
		commit, commitState, resolveErr := s.external.ResolveCommit(lookupCtx, project, sha)
		return recordCommitResolution{commit: commit, state: commitState}, resolveErr
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", false, ctxErr
		}
		if code, ok := apperr.CodeOf(err); ok && (code == apperr.InvalidArgument || code == apperr.Stopping) {
			return "", false, err
		}
		return sha, false, nil
	}
	switch resolution.state {
	case external.CommitExists:
		if resolution.commit == "" {
			return sha, false, nil
		}
		return strings.ToLower(resolution.commit), true, nil
	case external.CommitMissing:
		return "", false, apperr.New(apperr.CommitNotFound,
			"%s%s %q 不存在", recordItemPrefix(itemIndex), field, sha)
	default:
		return sha, false, nil
	}
}

type recordCommitResolution struct {
	commit string
	state  external.CommitState
}

func recordNeedsSegmentCommits(event Event, base string) bool {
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

	outcomes := make([]recordOutcome, len(prep.items))
	for i, target := range prep.items {
		item, ok := loadedBook.Items[target.id]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "条目 %d 不存在", target.id)
		}
		if prep.before != 0 {
			if beforeErr := checkRecordBeforeInBook(item.Events, target.id, prep.before); beforeErr != nil {
				return nil, beforeErr
			}
		}
		plan := plans[target.project]
		candidate := bookEvent{
			Event:      prep.event,
			Commit:     plan.commit,
			Base:       plan.base,
			Branch:     prep.branch,
			Note:       prep.note,
			Assignee:   prep.assignee,
			Backfilled: prep.before != 0,
		}
		if duplicateID, duplicate := duplicateOf(item.Events, prep.before, candidate); duplicate {
			originalEvent := prep.event
			var originalAt time.Time
			for _, ev := range item.Events {
				if ev.ID == duplicateID {
					originalEvent = ev.Event
					originalAt = ev.At
					break
				}
			}
			outcomes[i] = recordOutcome{event: originalEvent, eventID: duplicateID, at: originalAt, duplicate: true}
			continue
		}

		eventID, addErr := w.addEvent(newEvent{
			Item:     target.id,
			Event:    prep.event,
			Commit:   plan.commit,
			Base:     plan.base,
			Branch:   prep.branch,
			Note:     prep.note,
			Assignee: prep.assignee,
			Before:   prep.before,
			Commits:  plan.commits,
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
