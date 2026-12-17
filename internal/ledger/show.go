package ledger

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"sort"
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

type ledgerShowInput struct {
	Item    string `query:"item" description:"要查询的条目，写条目引用（如 12、#41、example/app#41）；#41 指 project 所指的项目，没有写 project 时是会话的默认项目；不写时返回项目的未结束条目"`
	Project string `query:"project" description:"项目全名；不写时是会话的默认项目"`
}

type ledgerShowOutput struct {
	Project       string               `json:"project,omitzero" description:"项目全名"`
	Items         []ledgerListItem     `json:"items,omitzero" description:"项目里全部未结束的条目，按编号排列"`
	Pendings      []ledgerPending      `json:"pendings,omitzero" description:"待定事项，按编号排列"`
	Decisions     []ledgerDecision     `json:"decisions,omitzero" description:"决策，按编号排列"`
	OtherProjects []ledgerOtherProject `json:"other_projects,omitzero" description:"调用者负责的条目所在的其他项目，按项目名排列"`

	Item         ledgerListItem     `json:"item,omitzero" description:"要查询的条目"`
	Parent       *ledgerItem        `json:"parent,omitzero" description:"上级条目"`
	Children     []ledgerListItem   `json:"children,omitzero" description:"下一层的全部条目，按编号排列"`
	Summary      string             `json:"summary,omitzero" description:"下一层的汇总文字"`
	Dependencies []ledgerDependency `json:"dependencies,omitzero" description:"依赖，含是否满足和能否再满足"`
	StartMet     *bool              `json:"start_met,omitzero" description:"限制开工的依赖是否全部满足"`
	BoardMet     *bool              `json:"board_met,omitzero" description:"限制上车的依赖是否全部满足"`
	Dependents   []ledgerDependent  `json:"dependents,omitzero" description:"在等这个条目的条目"`
	Events       []ledgerEvent      `json:"events,omitzero" description:"按次序排列的事件，含删除过的事件"`
	Metrics      []ledgerMetric     `json:"metrics,omitzero" description:"这个条目的统计信息"`
}

type ledgerOtherProject struct {
	Project string `json:"project" description:"项目全名"`
	Open    int    `json:"open" description:"调用者负责的未结束条目个数"`
}

type ledgerPending struct {
	ID             int64       `json:"id" description:"待定事项编号"`
	Item           *ledgerItem `json:"item" nullable:"true" description:"所属条目；不属于条目时为 null"`
	Kind           string      `json:"kind" description:"种类：decision 或 blocker"`
	Question       string      `json:"question" description:"要决定或解决什么"`
	Context        string      `json:"context" description:"背景"`
	Options        []string    `json:"options" description:"选项"`
	Recommendation string      `json:"recommendation" description:"建议"`
	By             string      `json:"by" description:"提出待定事项的会话名"`
	At             time.Time   `json:"at" description:"提出的时刻"`
	Resolution     *string     `json:"resolution" nullable:"true" description:"用户的答复或怎样解决的；没有结果时为 null"`
	ResolvedBy     *string     `json:"resolved_by" nullable:"true" description:"登记结果的会话名；没有结果时为 null"`
	ResolvedAt     *time.Time  `json:"resolved_at" nullable:"true" description:"有了结果的时刻；没有结果时为 null"`
}

type ledgerDecision struct {
	ID       int64     `json:"id" description:"决策编号"`
	Question string    `json:"question" description:"决定的是什么问题"`
	Options  []string  `json:"options" description:"选项"`
	Choice   string    `json:"choice" description:"选了哪个"`
	Reason   string    `json:"reason" description:"理由"`
	Undo     string    `json:"undo" description:"怎样撤销"`
	By       string    `json:"by" description:"登记的会话名"`
	At       time.Time `json:"at" description:"登记的时刻"`
}

type ledgerDependency struct {
	On       ledgerItem `json:"on" description:"依赖的条目"`
	Until    Event      `json:"until" description:"等到发生的事"`
	Blocks   Step       `json:"blocks" description:"限制的步骤"`
	Reason   string     `json:"reason" description:"依赖的理由"`
	Met      bool       `json:"met" description:"现在是否满足"`
	NeverMet bool       `json:"never_met" description:"是否已经不能再满足"`
}

type ledgerDependent struct {
	Item   ledgerItem `json:"item" description:"在等的条目"`
	Until  Event      `json:"until" description:"等到发生的事"`
	Blocks Step       `json:"blocks" description:"限制的步骤"`
	Met    bool       `json:"met" description:"现在是否满足"`
}

type ledgerEvent struct {
	ID         int64          `json:"id" description:"事件编号"`
	At         time.Time      `json:"at" description:"登记的时刻；补登的事件也一样"`
	By         string         `json:"by" description:"登记的会话名；服务登记的写“服务”"`
	Event      Event          `json:"event" description:"事件"`
	Commit     string         `json:"commit" description:"提交；没有时为空字符串"`
	Base       string         `json:"base" description:"基点；没有时为空字符串"`
	Branch     string         `json:"branch" description:"分支；没有时为空字符串"`
	Assignee   *string        `json:"assignee" nullable:"true" description:"assignee 的会话名；没有时为 null"`
	Note       string         `json:"note" description:"说明或原因；没有时为空字符串"`
	Backfilled bool           `json:"backfilled" description:"是否为补登的事件"`
	Deleted    *ledgerDeleted `json:"deleted" nullable:"true" description:"删除的记录；没有删除时为 null"`
}

type ledgerDeleted struct {
	At     time.Time `json:"at" description:"删除的时刻"`
	By     string    `json:"by" description:"删除的会话名"`
	Reason string    `json:"reason" description:"删除的原因"`
}

type ledgerMetric struct {
	Name    string    `json:"name" description:"统计信息的名字"`
	Value   float64   `json:"value" description:"数值；各步用时和 target-ci 以秒计"`
	EventID *int64    `json:"event_id" nullable:"true" description:"随哪个事件上报；不随事件上报时为 null"`
	At      time.Time `json:"at" description:"记录的时刻"`
}

//go:embed openapi/ledger_show.json
var ledgerShowDocument []byte

func showTool() tool {
	op := speedhttp.NewOperation[ledgerShowInput, ledgerShowOutput](
		"ledger.show",
		http.MethodGet,
		"/ledger/show",
		"查看项目和条目的记录",
		"不写 item 时返回项目的未结束条目、待定事项、决策和其他项目；写 item 时返回这个条目的全部记录。",
		nil,
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "项目的条目一览，或者一个条目的全部记录。",
			Body:        &speedhttp.Body{MediaType: "application/json"},
		}),
		speedhttp.Public(),
		speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
	)
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: ledgerShowDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerShowInput) (ledgerShowOutput, error) {
				return s.show(ctx, in)
			}))
		},
	}
}

func (s *service) show(ctx context.Context, in ledgerShowInput) (ledgerShowOutput, error) {
	var out ledgerShowOutput
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		caller, err := s.sessions.Require(ctx, tx)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if in.Item != "" {
			result, showErr := s.showItem(ctx, tx, in)
			if showErr != nil {
				return showErr
			}
			out = result
			return nil
		}
		result, showErr := s.showProject(ctx, tx, caller, in, now)
		if showErr != nil {
			return showErr
		}
		out = result
		return nil
	})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	return out, nil
}

func (s *service) showProject(
	ctx context.Context,
	tx *gorm.DB,
	caller session.Caller,
	in ledgerShowInput,
	now time.Time,
) (ledgerShowOutput, error) {
	project, err := s.sessions.ProjectOf(ctx, tx, in.Project)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	if project.ID == 0 {
		return ledgerShowOutput{}, apperr.New(apperr.UnknownProject, "项目没有登记")
	}
	name, err := s.showProjectName(tx, project)
	if err != nil {
		return ledgerShowOutput{}, err
	}

	ended := false
	state, items, err := s.listState(tx, Filter{Project: project.ID, Ended: &ended})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	wired, err := s.wireListItemsWithBook(tx, items, state.book)
	if err != nil {
		return ledgerShowOutput{}, err
	}

	cutoff := now.Add(-30 * 24 * time.Hour)
	var pendingRows []pendingRow
	if queryErr := tx.Where("project_id = ? AND (resolved_at IS NULL OR (item_id IS NULL AND resolved_at >= ?))",
		project.ID, cutoff).Order("id ASC").Find(&pendingRows).Error; queryErr != nil {
		return ledgerShowOutput{}, fmt.Errorf("ledger: loading pendings: %w", queryErr)
	}
	pendings, err := s.showPendings(tx, pendingRows, &state)
	if err != nil {
		return ledgerShowOutput{}, err
	}

	var decisionRows []decisionRow
	if queryErr := tx.Where("project_id = ? AND item_id IS NULL AND at >= ?", project.ID, cutoff).
		Order("id ASC").Find(&decisionRows).Error; queryErr != nil {
		return ledgerShowOutput{}, fmt.Errorf("ledger: loading decisions: %w", queryErr)
	}
	decisions, err := s.showDecisions(tx, decisionRows)
	if err != nil {
		return ledgerShowOutput{}, err
	}

	otherProjects, err := s.showOtherProjects(tx, caller.Session.ID, project.ID)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	return ledgerShowOutput{
		Project:       name,
		Items:         wired,
		Pendings:      pendings,
		Decisions:     decisions,
		OtherProjects: otherProjects,
	}, nil
}

func (s *service) showProjectName(tx *gorm.DB, project external.Project) (string, error) {
	if project.Name != "" {
		return project.Name, nil
	}
	fetched, err := s.external.Get(tx, project.ID)
	if err != nil {
		return "", fmt.Errorf("ledger: loading project %d: %w", project.ID, err)
	}
	if fetched.Name == "" {
		return "", fmt.Errorf("ledger: project %d has no name", project.ID)
	}
	return fetched.Name, nil
}

func (s *service) showOtherProjects(
	tx *gorm.DB,
	caller session.SessionID,
	current external.ProjectID,
) ([]ledgerOtherProject, error) {
	out := make([]ledgerOtherProject, 0)
	if caller == 0 {
		return out, nil
	}
	var projectRows []itemRow
	if err := tx.Model(&itemRow{}).Select("DISTINCT items.project_id").
		Where(
			"((items.kind IN (?, ?) AND items.owner = ?) OR "+
				"(items.kind = ? AND items.assignee = ?) OR "+
				"(items.kind = ? AND items.parent IN (SELECT u.id FROM items u WHERE u.owner = ? OR u.assignee = ?))) "+
				"AND items.project_id <> ?",
			KindTask, KindUnit, caller,
			KindUnit, caller,
			KindWorkItem, caller, caller,
			current,
		).Find(&projectRows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading other projects: %w", err)
	}
	counts := make(map[external.ProjectID]int, len(projectRows))
	for _, row := range projectRows {
		if row.ProjectID != current {
			counts[row.ProjectID] = 0
		}
	}
	if len(counts) == 0 {
		return out, nil
	}
	projectIDs := make([]external.ProjectID, 0, len(counts))
	for id := range counts {
		projectIDs = append(projectIDs, id)
	}
	sort.Slice(projectIDs, func(i, j int) bool { return projectIDs[i] < projectIDs[j] })
	seen := make(map[ItemID]bool)
	ended := false
	addOpen := func(projectID external.ProjectID, filter Filter) error {
		filter.Project = projectID
		filter.Ended = &ended
		items, err := s.List(tx, filter)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.Project == current || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if !item.Ended {
				counts[item.Project]++
			}
		}
		return nil
	}
	for _, projectID := range projectIDs {
		if err := addOpen(projectID, Filter{Owner: caller}); err != nil {
			return nil, err
		}
		if err := addOpen(projectID, Filter{Assignee: caller}); err != nil {
			return nil, err
		}
	}

	type namedProject struct {
		id   external.ProjectID
		name string
		open int
	}
	projects := make([]namedProject, 0, len(counts))
	for id, open := range counts {
		project, err := s.external.Get(tx, id)
		if err != nil {
			return nil, fmt.Errorf("ledger: loading project %d: %w", id, err)
		}
		if project.Name == "" {
			return nil, fmt.Errorf("ledger: project %d has no name", id)
		}
		projects = append(projects, namedProject{id: id, name: project.Name, open: open})
	}
	sort.Slice(projects, func(i, j int) bool {
		if projects[i].name != projects[j].name {
			return projects[i].name < projects[j].name
		}
		return projects[i].id < projects[j].id
	})
	for _, project := range projects {
		out = append(out, ledgerOtherProject{Project: project.name, Open: project.open})
	}
	return out, nil
}

func (s *service) showItem(ctx context.Context, tx *gorm.DB, in ledgerShowInput) (ledgerShowOutput, error) {
	item, err := s.ResolveItem(ctx, tx, in.Item, in.Project)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	itemWired, err := s.wireListItems(tx, []Item{item})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	if len(itemWired) != 1 {
		return ledgerShowOutput{}, fmt.Errorf("ledger: show loaded %d items for item %d", len(itemWired), item.ID)
	}

	out := ledgerShowOutput{Item: itemWired[0]}

	if item.Parent != 0 {
		parent, parentErr := s.showItemRef(tx, item.Parent)
		if parentErr != nil {
			return ledgerShowOutput{}, parentErr
		}
		out.Parent = &parent
	}

	if item.Kind != KindWorkItem {
		children, childErr := s.List(tx, Filter{Parent: item.ID})
		if childErr != nil {
			return ledgerShowOutput{}, childErr
		}
		childWired, wireErr := s.wireListItems(tx, children)
		if wireErr != nil {
			return ledgerShowOutput{}, wireErr
		}
		out.Children = childWired
		out.Summary = showSummary(item.Kind, children)
	}

	dependencies, err := s.showDependencies(tx, item.ID)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Dependencies = dependencies

	if item.Kind == KindUnit || item.Kind == KindWorkItem {
		loadedBook, bookErr := s.loadBook(tx, item.ID)
		if bookErr != nil {
			return ledgerShowOutput{}, bookErr
		}
		startMet := stepMet(loadedBook, item.ID, StepStart)
		out.StartMet = &startMet
		if item.Kind == KindUnit {
			boardMet := stepMet(loadedBook, item.ID, StepBoard)
			out.BoardMet = &boardMet
		}
	}

	dependents, err := s.showDependents(tx, item.ID)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Dependents = dependents

	events, err := s.showEvents(tx, item.ID)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Events = events

	var pendingRows []pendingRow
	if queryErr := tx.Where("item_id = ?", item.ID).Order("id ASC").Find(&pendingRows).Error; queryErr != nil {
		return ledgerShowOutput{}, fmt.Errorf("ledger: loading pendings: %w", queryErr)
	}
	pendings, err := s.showPendings(tx, pendingRows, nil)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Pendings = pendings

	var decisionRows []decisionRow
	if queryErr := tx.Where("item_id = ?", item.ID).Order("id ASC").Find(&decisionRows).Error; queryErr != nil {
		return ledgerShowOutput{}, fmt.Errorf("ledger: loading decisions: %w", queryErr)
	}
	decisions, err := s.showDecisions(tx, decisionRows)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Decisions = decisions

	var metricRows []metricRow
	if queryErr := tx.Where("item_id = ?", item.ID).Order("at ASC, rowid ASC").Find(&metricRows).Error; queryErr != nil {
		return ledgerShowOutput{}, fmt.Errorf("ledger: loading metrics: %w", queryErr)
	}
	metrics := make([]ledgerMetric, 0, len(metricRows))
	for _, row := range metricRows {
		metric := ledgerMetric{
			Name:  row.Name,
			Value: row.Value,
			At:    clock.Local(row.At),
		}
		if row.EventID != nil {
			id := int64(*row.EventID)
			metric.EventID = &id
		}
		metrics = append(metrics, metric)
	}
	out.Metrics = metrics
	return out, nil
}

func (s *service) showItemRef(tx *gorm.DB, id ItemID) (ledgerItem, error) {
	item, err := s.Get(tx, id)
	if err != nil {
		return ledgerItem{}, err
	}
	items, err := s.wireItems(tx, []Item{item})
	if err != nil {
		return ledgerItem{}, err
	}
	if len(items) != 1 {
		return ledgerItem{}, fmt.Errorf("ledger: show loaded %d items for item %d", len(items), id)
	}
	return items[0], nil
}

func (s *service) showDependencies(tx *gorm.DB, id ItemID) ([]ledgerDependency, error) {
	deps, err := s.Dependencies(tx, id)
	if err != nil {
		return nil, err
	}
	out := make([]ledgerDependency, 0, len(deps))
	if len(deps) == 0 {
		return out, nil
	}
	ids := make([]ItemID, 0, len(deps))
	seen := make(map[ItemID]bool, len(deps))
	for _, dep := range deps {
		if !seen[dep.On] {
			seen[dep.On] = true
			ids = append(ids, dep.On)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	targets, err := s.loadItems(tx, ids...)
	if err != nil {
		return nil, err
	}
	wired, err := s.wireItems(tx, targets)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]ledgerItem, len(wired))
	for _, item := range wired {
		byID[item.ID] = item
	}
	for _, dep := range deps {
		on, ok := byID[int64(dep.On)]
		if !ok {
			return nil, fmt.Errorf("ledger: dependency target %d is missing", dep.On)
		}
		out = append(out, ledgerDependency{
			On:       on,
			Until:    dep.Until,
			Blocks:   dep.Blocks,
			Reason:   dep.Reason,
			Met:      dep.Met,
			NeverMet: dep.NeverMet,
		})
	}
	return out, nil
}

func (s *service) showDependents(tx *gorm.DB, id ItemID) ([]ledgerDependent, error) {
	var rows []dependencyRow
	if err := tx.Where("depends_on = ?", id).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading dependents: %w", err)
	}
	out := make([]ledgerDependent, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.ItemID != b.ItemID {
			return a.ItemID < b.ItemID
		}
		if ra, rb := depStepRank(a.Blocks), depStepRank(b.Blocks); ra != rb {
			return ra < rb
		}
		if ra, rb := depEventRank(a.Until), depEventRank(b.Until); ra != rb {
			return ra < rb
		}
		return a.Until < b.Until
	})

	waiters := make([]ItemID, 0, len(rows))
	seen := make(map[ItemID]bool, len(rows))
	for _, row := range rows {
		if !seen[row.ItemID] {
			seen[row.ItemID] = true
			waiters = append(waiters, row.ItemID)
		}
	}
	sort.Slice(waiters, func(i, j int) bool { return waiters[i] < waiters[j] })
	state, err := s.loadState(tx, waiters)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(waiters))
	for _, waiter := range waiters {
		row, ok := state.rows[waiter]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "条目 %d 不存在", waiter)
		}
		items = append(items, showItemFromRow(state, row))
	}
	wired, err := s.wireItems(tx, items)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]ledgerItem, len(wired))
	for _, item := range wired {
		byID[item.ID] = item
	}
	depCache := make(map[ItemID][]Dependency, len(waiters))
	for _, waiter := range waiters {
		depCache[waiter] = derive(state.book, waiter).Deps
	}
	for _, row := range rows {
		item, ok := byID[int64(row.ItemID)]
		if !ok {
			return nil, fmt.Errorf("ledger: dependent item %d is missing", row.ItemID)
		}
		met, found := showDependencyMet(depCache[row.ItemID], id, row.Until, row.Blocks)
		if !found {
			return nil, fmt.Errorf("ledger: dependency of item %d on item %d is missing", row.ItemID, id)
		}
		out = append(out, ledgerDependent{
			Item:   item,
			Until:  row.Until,
			Blocks: row.Blocks,
			Met:    met,
		})
	}
	return out, nil
}

func showDependencyMet(deps []Dependency, on ItemID, until Event, blocks Step) (bool, bool) {
	for _, dep := range deps {
		if dep.On == on && dep.Until == until && dep.Blocks == blocks {
			return dep.Met, true
		}
	}
	return false, false
}

func showItemFromRow(state loadedLedger, row itemRow) Item {
	d := derive(state.book, row.ID)
	item := Item{
		ID:            row.ID,
		Parent:        loadItemIDValue(row.Parent),
		Project:       row.ProjectID,
		Kind:          row.Kind,
		Title:         row.Title,
		Issue:         loadIntValue(row.Issue),
		Branch:        d.Branch,
		Owner:         loadSessionIDValue(row.Owner),
		Assignee:      d.Assignee,
		Status:        d.Status,
		StatusAt:      d.StatusAt,
		StepStartedAt: d.StepStartedAt,
		Ended:         d.Ended,
		EndedAt:       d.EndedAt,
		Dispatched:    d.Dispatched,
	}
	if row.Kind == KindWorkItem {
		if unitRow, ok := state.rows[item.Parent]; ok {
			item.Owner = loadSessionIDValue(unitRow.Owner)
		}
	}
	return item
}

func (s *service) showEvents(tx *gorm.DB, id ItemID) ([]ledgerEvent, error) {
	var rows []eventRow
	if err := tx.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading events: %w", err)
	}
	out := make([]ledgerEvent, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	sessionSet := make(map[session.SessionID]bool)
	addSession := func(ptr *session.SessionID) {
		if ptr != nil && *ptr != 0 {
			sessionSet[*ptr] = true
		}
	}
	for _, row := range rows {
		addSession(row.By)
		addSession(row.Assignee)
		addSession(row.DeletedBy)
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		by, err := showRecorderName(names, loadSessionIDValue(row.By))
		if err != nil {
			return nil, err
		}
		assignee, err := wireSessionName(names, loadSessionIDValue(row.Assignee))
		if err != nil {
			return nil, err
		}
		event := ledgerEvent{
			ID:         int64(row.ID),
			At:         clock.Local(row.At),
			By:         by,
			Event:      row.Event,
			Commit:     row.Commit,
			Base:       row.Base,
			Branch:     row.Branch,
			Assignee:   assignee,
			Note:       row.Note,
			Backfilled: row.Backfilled,
		}
		if row.DeletedAt != nil {
			deletedBy, err := showRecorderName(names, loadSessionIDValue(row.DeletedBy))
			if err != nil {
				return nil, err
			}
			event.Deleted = &ledgerDeleted{
				At:     clock.Local(*row.DeletedAt),
				By:     deletedBy,
				Reason: row.DeleteReason,
			}
		}
		out = append(out, event)
	}
	return out, nil
}

func (s *service) showPendings(tx *gorm.DB, rows []pendingRow, state *loadedLedger) ([]ledgerPending, error) {
	out := make([]ledgerPending, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	sessionSet := make(map[session.SessionID]bool)
	itemIDs := make([]ItemID, 0)
	seenItem := make(map[ItemID]bool)
	for _, row := range rows {
		if row.RaisedBy != nil && *row.RaisedBy != 0 {
			sessionSet[*row.RaisedBy] = true
		}
		if row.ResolvedBy != nil && *row.ResolvedBy != 0 {
			sessionSet[*row.ResolvedBy] = true
		}
		if row.ItemID != nil && *row.ItemID != 0 && !seenItem[*row.ItemID] {
			seenItem[*row.ItemID] = true
			itemIDs = append(itemIDs, *row.ItemID)
		}
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	itemsByID := make(map[ItemID]ledgerItem, len(itemIDs))
	if len(itemIDs) > 0 {
		knownIDs := make([]ItemID, 0, len(itemIDs))
		missingIDs := make([]ItemID, 0, len(itemIDs))
		for _, id := range itemIDs {
			if state != nil {
				if _, ok := state.rows[id]; ok {
					knownIDs = append(knownIDs, id)
					continue
				}
			}
			missingIDs = append(missingIDs, id)
		}
		var items []Item
		if len(knownIDs) > 0 {
			known, err := loadItemsFromState(*state, knownIDs)
			if err != nil {
				return nil, err
			}
			items = append(items, known...)
		}
		if len(missingIDs) > 0 {
			missingState, err := s.loadState(tx, missingIDs)
			if err != nil {
				return nil, err
			}
			missing, err := loadItemsFromState(missingState, missingIDs)
			if err != nil {
				return nil, err
			}
			items = append(items, missing...)
		}
		wired, err := s.wireItems(tx, items)
		if err != nil {
			return nil, err
		}
		for _, item := range wired {
			itemsByID[ItemID(item.ID)] = item
		}
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		pending, err := row.pending()
		if err != nil {
			return nil, fmt.Errorf("ledger: reading pending %d: %w", row.ID, err)
		}
		by, err := showRecorderName(names, pending.RaisedBy)
		if err != nil {
			return nil, err
		}
		item := ledgerPending{
			ID:             int64(pending.ID),
			Kind:           pending.Kind,
			Question:       pending.Question,
			Context:        pending.Context,
			Options:        showStrings(pending.Options),
			Recommendation: pending.Recommendation,
			By:             by,
			At:             clock.Local(pending.RaisedAt),
		}
		if pending.Item != 0 {
			ref, ok := itemsByID[pending.Item]
			if !ok {
				return nil, fmt.Errorf("ledger: pending item %d is missing", pending.Item)
			}
			item.Item = &ref
		}
		if !pending.ResolvedAt.IsZero() {
			resolution := pending.Resolution
			item.Resolution = &resolution
			resolvedAt := clock.Local(pending.ResolvedAt)
			item.ResolvedAt = &resolvedAt
			if pending.ResolvedBy != 0 {
				resolvedBy, err := wireSessionName(names, pending.ResolvedBy)
				if err != nil {
					return nil, err
				}
				item.ResolvedBy = resolvedBy
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *service) showDecisions(tx *gorm.DB, rows []decisionRow) ([]ledgerDecision, error) {
	out := make([]ledgerDecision, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	sessionSet := make(map[session.SessionID]bool)
	for _, row := range rows {
		if row.By != nil && *row.By != 0 {
			sessionSet[*row.By] = true
		}
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		decision, err := row.decision()
		if err != nil {
			return nil, fmt.Errorf("ledger: reading decision %d: %w", row.ID, err)
		}
		by, err := showRecorderName(names, decision.By)
		if err != nil {
			return nil, err
		}
		out = append(out, ledgerDecision{
			ID:       int64(decision.ID),
			Question: decision.Question,
			Options:  showStrings(decision.Options),
			Choice:   decision.Choice,
			Reason:   decision.Reason,
			Undo:     decision.Undo,
			By:       by,
			At:       clock.Local(decision.At),
		})
	}
	return out, nil
}

func (s *service) showSessionNames(tx *gorm.DB, ids map[session.SessionID]bool) (map[session.SessionID]string, error) {
	list := make([]session.SessionID, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	names, err := s.sessions.Names(tx, list)
	if err != nil {
		return nil, fmt.Errorf("ledger: resolving session names: %w", err)
	}
	return names, nil
}

func showRecorderName(names map[session.SessionID]string, id session.SessionID) (string, error) {
	if id != 0 {
		if _, ok := names[id]; !ok {
			return "", fmt.Errorf("ledger: session %d has no name", id)
		}
	}
	return recorderName(names, id), nil
}

func showStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func showSummary(kind Kind, children []Item) string {
	noun := ""
	switch kind {
	case KindTask:
		noun = "单元"
	case KindUnit:
		noun = "工作项"
	default:
		return ""
	}
	var landed, completed, withdrawn int
	for _, child := range children {
		switch child.Status {
		case EventLanded:
			landed++
		case EventCompleted:
			completed++
		case EventWithdrawn:
			withdrawn++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d 个%s", len(children), noun)
	if landed > 0 {
		fmt.Fprintf(&b, "，%d 个已落地", landed)
	}
	if completed > 0 {
		fmt.Fprintf(&b, "，%d 个已完成", completed)
	}
	if withdrawn > 0 {
		fmt.Fprintf(&b, "，%d 个已撤回", withdrawn)
	}
	return b.String()
}

func (s *service) Summary(tx *gorm.DB, id ItemID) (string, error) {
	item, err := s.Get(tx, id)
	if err != nil {
		return "", err
	}
	if item.Kind == KindWorkItem {
		return "", nil
	}
	if item.Kind != KindTask && item.Kind != KindUnit {
		return "", nil
	}
	children, err := s.List(tx, Filter{Parent: id})
	if err != nil {
		return "", err
	}
	return showSummary(item.Kind, children), nil
}
