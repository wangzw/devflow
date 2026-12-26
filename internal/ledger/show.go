package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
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
	Item    string `query:"item" description:"Item to query, written as an item reference (such as 12, #41 or example/app#41); #41 refers to the project given in project, or the session's default project when project is omitted; when omitted, returns the project's unfinished items"`
	Project string `query:"project" description:"Project full name; defaults to the session's default project"`
}

type ledgerShowOutput struct {
	Project       string               `json:"project,omitzero" description:"Project full name"`
	Items         []ledgerListItem     `json:"items,omitzero" description:"All unfinished items in the project, ordered by ID"`
	Pendings      []ledgerPending      `json:"pendings,omitzero" description:"Pending items, ordered by ID"`
	Decisions     []ledgerDecision     `json:"decisions,omitzero" description:"Decisions, ordered by ID"`
	Waits         []ledgerWait         `json:"waits,omitzero" description:"Open waits in the project, including waits not attached to an item, ordered by ID; for an item query, all waits for the item including ended ones, ordered by ID"`
	OtherProjects []ledgerOtherProject `json:"other_projects,omitzero" description:"Other projects with items owned by the caller, ordered by project name"`

	Item         ledgerListItem     `json:"item,omitzero" description:"Item to query"`
	Parent       *ledgerItem        `json:"parent,omitzero" description:"Parent item"`
	Children     []ledgerListItem   `json:"children,omitzero" description:"All items one level below, ordered by ID"`
	Summary      string             `json:"summary,omitzero" description:"Summary text of one level below"`
	Dependencies []ledgerDependency `json:"dependencies,omitzero" description:"Dependencies, including whether met and whether they can still be met"`
	StartMet     *bool              `json:"start_met,omitzero" description:"Whether all dependencies blocking start are met"`
	BoardMet     *bool              `json:"board_met,omitzero" description:"Whether all dependencies blocking boarding are met"`
	Dependents   []ledgerDependent  `json:"dependents,omitzero" description:"Items waiting on this item"`
	Events       []ledgerEvent      `json:"events,omitzero" description:"Events in order, including deleted events"`
	Metrics      []ledgerMetric     `json:"metrics,omitzero" description:"Metrics for this item"`
	Agents       []ledgerAgent      `json:"agents,omitzero" description:"Agent links registered on the item, including removed ones, ordered by ID"`

	IntroducedBy *ledgerIntroducedBy `json:"introduced_by" nullable:"true" description:"Introduced by of a unit; null when the unit has no introduced_by recorded, and absent for tasks and work items"`

	OriginTraces []ledgerOriginTrace `json:"origin_traces,omitzero" description:"Code traces for each landing of a unit, ordered by landing; empty array when none, absent for tasks and work items"`
}

// MarshalJSON omits introduced_by for items that do not carry it while still
// writing null for an unregistered unit.
func (o ledgerShowOutput) MarshalJSON() ([]byte, error) {
	type plain ledgerShowOutput
	return json.Marshal(struct {
		plain
		IntroducedBy *ledgerIntroducedBy `json:"introduced_by,omitempty"`
	}{plain: plain(o), IntroducedBy: o.IntroducedBy})
}

type ledgerOtherProject struct {
	Project string `json:"project" description:"Project full name"`
	Open    int    `json:"open" description:"Number of unfinished items owned by the caller"`
}

type ledgerPending struct {
	ID             int64       `json:"id" description:"Pending item ID"`
	Item           *ledgerItem `json:"item" nullable:"true" description:"Owning item; null when not attached to an item"`
	Kind           string      `json:"kind" description:"Kind: decision or blocker"`
	Question       string      `json:"question" description:"What needs to be decided or resolved"`
	Context        string      `json:"context" description:"Context"`
	Options        []string    `json:"options" description:"Options"`
	Recommendation string      `json:"recommendation" description:"Recommendation"`
	By             string      `json:"by" description:"Session name that raised the pending item; service records are written as \"service\""`
	At             time.Time   `json:"at" description:"Time raised"`
	Resolution     *string     `json:"resolution" nullable:"true" description:"The user's answer or how it was resolved; null when unresolved"`
	ResolvedBy     *string     `json:"resolved_by" nullable:"true" description:"Session name that recorded the result; service records are written as \"service\"; null when unresolved"`
	ResolvedAt     *time.Time  `json:"resolved_at" nullable:"true" description:"Time the result was available; null when unresolved"`
	Session        string      `json:"session,omitempty" description:"Name of the session the service asks about; present only on questions the service raised about a session"`
}

type ledgerDecision struct {
	ID          int64              `json:"id" description:"Decision ID"`
	Source      string             `json:"source" description:"Who made the decision: session or user"`
	Question    string             `json:"question" description:"Question being decided"`
	Options     []string           `json:"options" description:"Options"`
	Choice      string             `json:"choice" description:"Chosen option"`
	Reason      string             `json:"reason" description:"Reason"`
	Undo        string             `json:"undo" description:"How to undo"`
	By          string             `json:"by" description:"Session name that recorded it"`
	At          time.Time          `json:"at" description:"Time recorded"`
	Corrections []ledgerCorrection `json:"corrections" description:"Corrections, ordered by time"`
}

type ledgerCorrection struct {
	At     time.Time                  `json:"at" description:"Time the correction was recorded"`
	By     string                     `json:"by" description:"Session name that recorded the correction"`
	Why    string                     `json:"why" description:"Why it was corrected"`
	Before map[string]json.RawMessage `json:"before" description:"Original content of the corrected fields"`
}

type ledgerDependency struct {
	On       ledgerItem `json:"on" description:"Item depended on"`
	Until    Event      `json:"until" description:"Event waited for"`
	Blocks   Step       `json:"blocks" description:"Blocked step"`
	Reason   string     `json:"reason" description:"Dependency reason"`
	Met      bool       `json:"met" description:"Whether currently met"`
	NeverMet bool       `json:"never_met" description:"Whether it can no longer be met"`
}

type ledgerDependent struct {
	Item   ledgerItem `json:"item" description:"Waiting item"`
	Until  Event      `json:"until" description:"Event waited for"`
	Blocks Step       `json:"blocks" description:"Blocked step"`
	Met    bool       `json:"met" description:"Whether currently met"`
}

type ledgerEvent struct {
	ID          int64              `json:"id" description:"Event ID"`
	At          time.Time          `json:"at" description:"Time recorded; same for backfilled events"`
	By          string             `json:"by" description:"Session name that recorded it; service records are written as \"service\""`
	Event       Event              `json:"event" description:"Event"`
	Commit      string             `json:"commit" description:"Commit; empty string when none"`
	Base        string             `json:"base" description:"Base; empty string when none"`
	Branch      string             `json:"branch" description:"Branch; empty string when none"`
	Assignee    *string            `json:"assignee" nullable:"true" description:"Session name of the assignee; null when none"`
	Note        string             `json:"note" description:"Note; empty string when none"`
	Reason      string             `json:"reason" description:"Why the event happened; empty string when none"`
	Causes      []ledgerCause      `json:"causes" description:"Causes, in recorded order"`
	OccurredAt  *time.Time         `json:"occurred_at" nullable:"true" description:"When the event occurred; null when none"`
	Size        *ledgerSize        `json:"size,omitempty" description:"Change size; present only on submitted and landed events with a recorded size"`
	Change      *ledgerChange      `json:"change,omitempty" description:"Change identity; present only on submitted, approved and boarded events with a recorded change identity"`
	CommitAt    *time.Time         `json:"commit_at" nullable:"true" description:"Committer time of the commit; null when none or unreadable"`
	Metrics     map[string]float64 `json:"metrics" description:"Metrics recorded with this event, by name; empty object when none"`
	Corrections []ledgerCorrection `json:"corrections" description:"Corrections, ordered by time"`
	Backfilled  bool               `json:"backfilled" description:"Whether this is a backfilled event"`
	Deleted     *ledgerDeleted     `json:"deleted" nullable:"true" description:"Deletion record; null when not deleted"`
}

type ledgerCause struct {
	Kind    string `json:"kind" description:"Cause kind: event, decision, pending or wait"`
	ID      int64  `json:"id" description:"ID of the causing event, decision, pending item or wait"`
	Text    string `json:"text" description:"One-line description of the cause"`
	Deleted bool   `json:"deleted" description:"Whether the causing event has been deleted"`
}

type ledgerDeleted struct {
	At     time.Time `json:"at" description:"Time deleted"`
	By     string    `json:"by" description:"Session name that deleted it"`
	Reason string    `json:"reason" description:"Reason for deletion"`
}

type ledgerSize struct {
	State       SizeState        `json:"state" description:"Size state: ready, pending, no-commits or unavailable"`
	Commits     *int             `json:"commits,omitempty" description:"Number of commits in the change; present only when state is ready"`
	Base        *string          `json:"base,omitempty" description:"Base commit used; present only when state is ready"`
	BaseDerived *bool            `json:"base_derived,omitempty" description:"Whether the base commit was derived from the target branch; present only when state is ready"`
	Code        *ledgerSizeLines `json:"code,omitempty" description:"Code file changes; present only when state is ready"`
	Test        *ledgerSizeLines `json:"test,omitempty" description:"Test file changes; present only when state is ready"`
	Docs        *ledgerSizeLines `json:"docs,omitempty" description:"Documentation file changes; present only when state is ready"`
	Generated   *ledgerSizeLines `json:"generated,omitempty" description:"Generated file changes; present only when state is ready"`
}

type ledgerSizeLines struct {
	Files   int `json:"files" description:"Number of files"`
	Added   int `json:"added" description:"Lines added"`
	Deleted int `json:"deleted" description:"Lines deleted"`
}

type ledgerChange struct {
	State        ChangeState `json:"state" required:"true" description:"Change identity state: ready, pending, no-commits or unavailable"`
	Base         *string     `json:"base,omitempty" description:"Base commit used; present only when state is ready"`
	Tip          *string     `json:"tip,omitempty" description:"Tip commit used; present only when state is ready"`
	Version      *int        `json:"version,omitempty" description:"Change identity algorithm version; present only when state is ready"`
	Rules        *string     `json:"rules,omitempty" description:"Change identity rule-set identifier; present only when state is ready"`
	ObjectFormat *string     `json:"object_format,omitempty" description:"Object format: sha1 or sha256; present only when state is ready"`
	Digest       *string     `json:"digest,omitempty" description:"Digest of the complete tree delta; present only when state is ready"`
	Files        *int        `json:"files,omitempty" description:"Number of changed tree entries; present only when state is ready"`
}

type ledgerMetric struct {
	Name    string    `json:"name" description:"Metric name"`
	Value   float64   `json:"value" description:"Value; step durations and target-ci are in seconds"`
	EventID *int64    `json:"event_id" nullable:"true" description:"Event it was reported with; null when not reported with an event"`
	At      time.Time `json:"at" description:"Time recorded"`
}

//go:embed openapi/ledger_show.json
var ledgerShowDocument []byte

func showTool() tool {
	op := speedhttp.NewOperation[ledgerShowInput, ledgerShowOutput](
		"ledger.show",
		http.MethodGet,
		"/ledger/show",
		"View project and item records",
		"When item is omitted, returns the project's unfinished items, pending items, decisions, open waits and other projects; when item is given, returns all records for that item, including its waits.",
		nil,
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Overview of a project's items, or all records for one item.",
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
		return ledgerShowOutput{}, apperr.New(apperr.UnknownProject, "project is not registered")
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
	open := true
	waitRows, err := s.Waits(tx, WaitFilter{Project: project.ID, Open: &open})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	waits, err := s.wireWaits(tx, waitRows)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	return ledgerShowOutput{
		Project:       name,
		Items:         wired,
		Pendings:      pendings,
		Decisions:     decisions,
		Waits:         waits,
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

	if item.Kind == KindUnit {
		introducedBy, introErr := s.showIntroducedBy(tx, item.ID)
		if introErr != nil {
			return ledgerShowOutput{}, introErr
		}
		out.IntroducedBy = introducedBy
		originTraces, traceErr := s.showOriginTraces(tx, item)
		if traceErr != nil {
			return ledgerShowOutput{}, traceErr
		}
		out.OriginTraces = originTraces
	}

	waitRows, err := s.Waits(tx, WaitFilter{Item: item.ID})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	waits, err := s.wireWaits(tx, waitRows)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Waits = waits

	linkRows, err := s.AgentLinks(tx, LinkFilter{Items: []ItemID{item.ID}})
	if err != nil {
		return ledgerShowOutput{}, err
	}
	agents, err := s.wireAgentLinks(tx, linkRows)
	if err != nil {
		return ledgerShowOutput{}, err
	}
	out.Agents = agents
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
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", waiter)
		}
		items = append(items, itemFromDerived(row, state.rows, derive(state.book, row.ID)))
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

func (s *service) showEvents(tx *gorm.DB, id ItemID) ([]ledgerEvent, error) {
	var rows []eventRow
	if err := tx.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading events: %w", err)
	}
	out := make([]ledgerEvent, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]EventID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	causes, metrics, err := loadEventExtras(tx, ids)
	if err != nil {
		return nil, err
	}
	shownCauses, err := s.showEventCauses(tx, ids, causes)
	if err != nil {
		return nil, err
	}
	changes, err := s.ChangeOfMany(tx, ids)
	if err != nil {
		return nil, err
	}
	var correctionRows []correctionRow
	err = forEachIDChunk(ids, func(chunk []EventID) error {
		values := make([]int64, len(chunk))
		for i, id := range chunk {
			values[i] = int64(id)
		}
		var rows []correctionRow
		if loadErr := tx.Where("event_id IN ?", values).Order("id ASC").Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading event corrections: %w", loadErr)
		}
		correctionRows = append(correctionRows, rows...)
		return nil
	})
	if err != nil {
		return nil, err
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
	for _, row := range correctionRows {
		addSession(row.By)
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	correctionsByEvent := make(map[EventID][]ledgerCorrection)
	for _, row := range correctionRows {
		if row.EventID == nil {
			continue
		}
		shown, err := showCorrection(row, names)
		if err != nil {
			return nil, err
		}
		correctionsByEvent[*row.EventID] = append(correctionsByEvent[*row.EventID], shown)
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
		eventCauses := shownCauses[row.ID]
		if eventCauses == nil {
			eventCauses = []ledgerCause{}
		}
		eventCorrections := correctionsByEvent[row.ID]
		if eventCorrections == nil {
			eventCorrections = []ledgerCorrection{}
		}
		eventMetrics := metrics[row.ID]
		if eventMetrics == nil {
			eventMetrics = map[string]float64{}
		}
		event := ledgerEvent{
			ID:          int64(row.ID),
			At:          clock.Local(row.At),
			By:          by,
			Event:       row.Event,
			Commit:      row.Commit,
			Base:        row.Base,
			Branch:      row.Branch,
			Assignee:    assignee,
			Note:        row.Note,
			Reason:      row.Reason,
			Causes:      eventCauses,
			OccurredAt:  showLocalTimePtr(row.OccurredAt),
			CommitAt:    showLocalTimePtr(row.CommitAt),
			Metrics:     eventMetrics,
			Corrections: eventCorrections,
			Backfilled:  row.Backfilled,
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
		if row.DeletedAt == nil && (row.Event == EventSubmitted || row.Event == EventLanded) {
			size, err := s.sizeOf(tx, row.ID)
			if err != nil {
				return nil, err
			}
			event.Size = showLedgerSize(size)
		}
		if change, ok := changes[row.ID]; ok {
			event.Change = showLedgerChange(change)
		}
		out = append(out, event)
	}
	return out, nil
}

func showLedgerSize(size Size) *ledgerSize {
	if size.State == "" {
		return nil
	}
	shown := &ledgerSize{State: size.State}
	if size.State != SizeReady {
		return shown
	}
	commits := size.Commits
	base := size.Base
	derived := size.BaseDerived
	shown.Commits = &commits
	shown.Base = &base
	shown.BaseDerived = &derived
	shown.Code = showLedgerSizeLines(size.Code)
	shown.Test = showLedgerSizeLines(size.Test)
	shown.Docs = showLedgerSizeLines(size.Docs)
	shown.Generated = showLedgerSizeLines(size.Generated)
	return shown
}

func showLedgerSizeLines(lines external.Lines) *ledgerSizeLines {
	return &ledgerSizeLines{
		Files:   lines.Files,
		Added:   lines.Added,
		Deleted: lines.Deleted,
	}
}

func showLedgerChange(change Change) *ledgerChange {
	if change.State == "" {
		return nil
	}
	shown := &ledgerChange{State: change.State}
	if change.State != ChangeReady {
		return shown
	}
	base := change.Base
	tip := change.Tip
	version := change.Version
	rules := change.Rules
	objectFormat := change.ObjectFormat
	digest := change.Digest
	files := change.Files
	shown.Base = &base
	shown.Tip = &tip
	shown.Version = &version
	shown.Rules = &rules
	shown.ObjectFormat = &objectFormat
	shown.Digest = &digest
	shown.Files = &files
	return shown
}

func (s *service) showEventCauses(tx *gorm.DB, eventIDs []EventID, causesByEvent map[EventID][]Cause) (map[EventID][]ledgerCause, error) {
	resolved, err := s.resolveEventCauses(tx, eventIDs, causesByEvent)
	if err != nil {
		return nil, err
	}
	out := make(map[EventID][]ledgerCause, len(eventIDs))
	for _, id := range eventIDs {
		list := make([]ledgerCause, 0, len(causesByEvent[id]))
		for _, cause := range causesByEvent[id] {
			shown, ok := resolved[cause]
			if !ok {
				return nil, fmt.Errorf("ledger: cause %s %d was not resolved", cause.Kind, cause.ID)
			}
			list = append(list, ledgerCause{Kind: shown.Kind, ID: shown.ID, Text: shown.Text, Deleted: shown.Deleted})
		}
		out[id] = list
	}
	return out, nil
}

func (s *service) resolveEventCauses(tx *gorm.DB, eventIDs []EventID, causesByEvent map[EventID][]Cause) (map[Cause]Cause, error) {
	unique := make(map[Cause]bool)
	var targetEventIDs, targetDecisionIDs, targetPendingIDs, targetWaitIDs []int64
	for _, id := range eventIDs {
		for _, cause := range causesByEvent[id] {
			if unique[cause] {
				continue
			}
			unique[cause] = true
			switch cause.Kind {
			case causeKindEvent:
				targetEventIDs = append(targetEventIDs, cause.ID)
			case causeKindDecision:
				targetDecisionIDs = append(targetDecisionIDs, cause.ID)
			case causeKindPending:
				targetPendingIDs = append(targetPendingIDs, cause.ID)
			case causeKindWait:
				targetWaitIDs = append(targetWaitIDs, cause.ID)
			default:
				return nil, fmt.Errorf("ledger: unknown cause kind %q", cause.Kind)
			}
		}
	}
	sort.Slice(targetEventIDs, func(i, j int) bool { return targetEventIDs[i] < targetEventIDs[j] })
	sort.Slice(targetDecisionIDs, func(i, j int) bool { return targetDecisionIDs[i] < targetDecisionIDs[j] })
	sort.Slice(targetPendingIDs, func(i, j int) bool { return targetPendingIDs[i] < targetPendingIDs[j] })
	sort.Slice(targetWaitIDs, func(i, j int) bool { return targetWaitIDs[i] < targetWaitIDs[j] })

	eventTargets := make(map[int64]eventRow, len(targetEventIDs))
	err := forEachIDChunk(targetEventIDs, func(chunk []int64) error {
		var rows []eventRow
		if err := tx.Select("id, item_id, event, deleted_at").Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading cause events: %w", err)
		}
		for _, row := range rows {
			eventTargets[int64(row.ID)] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	itemIDSet := make(map[ItemID]bool)
	for _, row := range eventTargets {
		itemIDSet[row.ItemID] = true
	}
	itemIDs := make([]int64, 0, len(itemIDSet))
	for id := range itemIDSet {
		itemIDs = append(itemIDs, int64(id))
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	itemTargets := make(map[ItemID]itemRow, len(itemIDs))
	err = forEachIDChunk(itemIDs, func(chunk []int64) error {
		var rows []itemRow
		if loadErr := tx.Select("id, project_id, kind, issue").Where("id IN ?", chunk).Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading cause items: %w", loadErr)
		}
		for _, row := range rows {
			itemTargets[row.ID] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	decisionTargets := make(map[int64]decisionRow, len(targetDecisionIDs))
	err = forEachIDChunk(targetDecisionIDs, func(chunk []int64) error {
		var rows []decisionRow
		if loadErr := tx.Select("id, project_id, question").Where("id IN ?", chunk).Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading cause decisions: %w", loadErr)
		}
		for _, row := range rows {
			decisionTargets[int64(row.ID)] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	pendingTargets := make(map[int64]pendingRow, len(targetPendingIDs))
	err = forEachIDChunk(targetPendingIDs, func(chunk []int64) error {
		var rows []pendingRow
		if loadErr := tx.Select("id, project_id, question").Where("id IN ?", chunk).Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading cause pendings: %w", loadErr)
		}
		for _, row := range rows {
			pendingTargets[int64(row.ID)] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	waitTargets := make(map[int64]waitRow, len(targetWaitIDs))
	err = forEachIDChunk(targetWaitIDs, func(chunk []int64) error {
		var rows []waitRow
		if loadErr := tx.Select("id, kind, reason").Where("id IN ?", chunk).Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading cause waits: %w", loadErr)
		}
		for _, row := range rows {
			waitTargets[int64(row.ID)] = row
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	projectIDs := make(map[external.ProjectID]bool)
	for _, row := range itemTargets {
		projectIDs[row.ProjectID] = true
	}
	for _, row := range decisionTargets {
		projectIDs[row.ProjectID] = true
	}
	for _, row := range pendingTargets {
		projectIDs[row.ProjectID] = true
	}
	orderedProjects := make([]external.ProjectID, 0, len(projectIDs))
	for id := range projectIDs {
		orderedProjects = append(orderedProjects, id)
	}
	sort.Slice(orderedProjects, func(i, j int) bool { return orderedProjects[i] < orderedProjects[j] })
	names := make(map[external.ProjectID]string, len(orderedProjects))
	for _, id := range orderedProjects {
		if _, err := s.projectName(tx, names, id); err != nil {
			return nil, err
		}
	}

	resolved := make(map[Cause]Cause, len(unique))
	for cause := range unique {
		switch cause.Kind {
		case causeKindEvent:
			target, ok := eventTargets[cause.ID]
			if !ok {
				return nil, fmt.Errorf("ledger: cause event %d does not exist", cause.ID)
			}
			item, ok := itemTargets[target.ItemID]
			if !ok {
				return nil, fmt.Errorf("ledger: cause event %d belongs to missing item %d", cause.ID, target.ItemID)
			}
			itemText := fmt.Sprintf("%s %d (%s)", item.Kind.Label(), int64(item.ID), names[item.ProjectID])
			if item.Issue != nil && *item.Issue != 0 {
				itemText = fmt.Sprintf("%s %s#%d", item.Kind.Label(), names[item.ProjectID], *item.Issue)
			}
			resolved[cause] = Cause{
				Kind:    cause.Kind,
				ID:      cause.ID,
				Text:    fmt.Sprintf("%s %s", itemText, target.Event.Label()),
				Deleted: target.DeletedAt != nil,
				Item:    item.ID,
				Event:   target.Event,
			}
		case causeKindDecision:
			target, ok := decisionTargets[cause.ID]
			if !ok {
				return nil, fmt.Errorf("ledger: cause decision %d does not exist", cause.ID)
			}
			resolved[cause] = Cause{
				Kind:     cause.Kind,
				ID:       cause.ID,
				Text:     fmt.Sprintf("Decision %d (%s): %s", cause.ID, names[target.ProjectID], target.Question),
				Question: target.Question,
			}
		case causeKindPending:
			target, ok := pendingTargets[cause.ID]
			if !ok {
				return nil, fmt.Errorf("ledger: cause pending item %d does not exist", cause.ID)
			}
			resolved[cause] = Cause{
				Kind:     cause.Kind,
				ID:       cause.ID,
				Text:     fmt.Sprintf("Pending %d (%s): %s", cause.ID, names[target.ProjectID], target.Question),
				Question: target.Question,
			}
		case causeKindWait:
			target, ok := waitTargets[cause.ID]
			if !ok {
				return nil, fmt.Errorf("ledger: cause wait %d does not exist", cause.ID)
			}
			resolved[cause] = Cause{
				Kind:     cause.Kind,
				ID:       cause.ID,
				Text:     fmt.Sprintf("Wait %d: %s, %s", cause.ID, target.Kind, target.Reason),
				WaitKind: target.Kind,
				Reason:   target.Reason,
			}
		}
	}
	return resolved, nil
}

func showLocalTimePtr(value *time.Time) *time.Time {
	if value == nil || value.IsZero() {
		return nil
	}
	local := clock.Local(*value)
	return &local
}

func showCorrection(row correctionRow, names map[session.SessionID]string) (ledgerCorrection, error) {
	by, err := showRecorderName(names, loadSessionIDValue(row.By))
	if err != nil {
		return ledgerCorrection{}, err
	}
	before, err := decodeCorrectionBefore(row.Before)
	if err != nil {
		return ledgerCorrection{}, fmt.Errorf("ledger: decoding correction %d: %w", row.ID, err)
	}
	return ledgerCorrection{
		At:     clock.Local(row.At),
		By:     by,
		Why:    row.Why,
		Before: before,
	}, nil
}

func decodeCorrectionBefore(raw string) (map[string]json.RawMessage, error) {
	before := make(map[string]json.RawMessage)
	if strings.TrimSpace(raw) == "" {
		return before, nil
	}
	if err := json.Unmarshal([]byte(raw), &before); err != nil {
		return nil, err
	}
	if before == nil {
		before = make(map[string]json.RawMessage)
	}
	return before, nil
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
		if row.SessionID != nil && *row.SessionID != 0 {
			sessionSet[*row.SessionID] = true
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
		if pending.Session != 0 {
			asked, err := wireSessionName(names, pending.Session)
			if err != nil {
				return nil, err
			}
			item.Session = *asked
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
			resolvedBy, err := showRecorderName(names, pending.ResolvedBy)
			if err != nil {
				return nil, err
			}
			item.ResolvedBy = &resolvedBy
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
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = int64(row.ID)
	}
	var correctionRows []correctionRow
	if err := forEachIDChunk(ids, func(chunk []int64) error {
		var rows []correctionRow
		if err := tx.Where("decision_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading decision corrections: %w", err)
		}
		correctionRows = append(correctionRows, rows...)
		return nil
	}); err != nil {
		return nil, err
	}
	sessionSet := make(map[session.SessionID]bool)
	for _, row := range rows {
		if row.By != nil && *row.By != 0 {
			sessionSet[*row.By] = true
		}
	}
	for _, row := range correctionRows {
		if row.By != nil && *row.By != 0 {
			sessionSet[*row.By] = true
		}
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	correctionsByDecision := make(map[DecisionID][]ledgerCorrection)
	for _, row := range correctionRows {
		if row.DecisionID == nil {
			continue
		}
		shown, err := showCorrection(row, names)
		if err != nil {
			return nil, err
		}
		correctionsByDecision[*row.DecisionID] = append(correctionsByDecision[*row.DecisionID], shown)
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
		corrections := correctionsByDecision[decision.ID]
		if corrections == nil {
			corrections = []ledgerCorrection{}
		}
		out = append(out, ledgerDecision{
			ID:          int64(decision.ID),
			Source:      decision.Source,
			Question:    decision.Question,
			Options:     showStrings(decision.Options),
			Choice:      decision.Choice,
			Reason:      decision.Reason,
			Undo:        decision.Undo,
			By:          by,
			At:          clock.Local(decision.At),
			Corrections: corrections,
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

func pluralNoun(noun string, count int) string {
	if count == 1 {
		return noun
	}
	return noun + "s"
}

func showSummary(kind Kind, children []Item) string {
	noun := ""
	switch kind {
	case KindTask:
		noun = "unit"
	case KindUnit:
		noun = "work item"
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
	fmt.Fprintf(&b, "%d %s", len(children), pluralNoun(noun, len(children)))
	if landed > 0 {
		fmt.Fprintf(&b, ", %d landed", landed)
	}
	if completed > 0 {
		fmt.Fprintf(&b, ", %d completed", completed)
	}
	if withdrawn > 0 {
		fmt.Fprintf(&b, ", %d withdrawn", withdrawn)
	}
	return b.String()
}

func (s *service) Summary(tx *gorm.DB, id ItemID) (string, error) {
	const query = "SELECT items.id, items.kind, COALESCE((" +
		"SELECT e.event FROM events e " +
		"WHERE e.item_id = items.id AND e.deleted_at IS NULL " +
		"AND e.event <> ? " +
		"AND NOT (e.event = ? AND EXISTS (" +
		"SELECT 1 FROM events d " +
		"WHERE d.item_id = e.item_id AND d.deleted_at IS NULL " +
		"AND d.event = ? AND d.position < e.position " +
		"AND d.position > COALESCE((" +
		"SELECT MAX(r.position) FROM events r " +
		"WHERE r.item_id = e.item_id AND r.deleted_at IS NULL " +
		"AND r.event IN (?, ?) AND r.position < e.position" +
		"), 0))) " +
		"ORDER BY e.position DESC LIMIT 1" +
		"), '') AS status " +
		"FROM items WHERE items.id = ? OR items.parent = ? ORDER BY items.id ASC"
	rows, err := tx.Raw(query,
		EventReplanned, EventDispatched, EventDispatched, EventCreated, EventReopened,
		int64(id), int64(id),
	).Rows()
	if err != nil {
		return "", fmt.Errorf("ledger: loading items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var (
		kind     Kind
		found    bool
		children []Item
	)
	for rows.Next() {
		var (
			rowID   int64
			rowKind string
			status  string
		)
		if err := rows.Scan(&rowID, &rowKind, &status); err != nil {
			return "", fmt.Errorf("ledger: loading items: %w", err)
		}
		if ItemID(rowID) == id {
			kind = Kind(rowKind)
			found = true
			continue
		}
		children = append(children, Item{ID: ItemID(rowID), Status: Event(status)})
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("ledger: loading items: %w", err)
	}
	if !found {
		return "", apperr.New(apperr.NotFound, "item %d does not exist", id)
	}
	if kind != KindTask && kind != KindUnit {
		return "", nil
	}
	return showSummary(kind, children), nil
}
