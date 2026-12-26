package ledger

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/session"
)

type itemRow struct {
	ID                 ItemID             `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID          external.ProjectID `gorm:"column:project_id"`
	Kind               Kind               `gorm:"column:kind"`
	Parent             *ItemID            `gorm:"column:parent"`
	Title              string             `gorm:"column:title"`
	Issue              *int               `gorm:"column:issue"`
	Branch             string             `gorm:"column:branch"`
	Owner              *session.SessionID `gorm:"column:owner"`
	Assignee           *session.SessionID `gorm:"column:assignee"`
	EndedStartMet      *bool              `gorm:"column:ended_start_met"`
	EndedBoardMet      *bool              `gorm:"column:ended_board_met"`
	EndedChildrenEnded *bool              `gorm:"column:ended_children_ended"`
}

func (itemRow) TableName() string { return "items" }

type dependencyRow struct {
	ItemID    ItemID `gorm:"column:item_id"`
	DependsOn ItemID `gorm:"column:depends_on"`
	Until     Event  `gorm:"column:until"`
	Blocks    Step   `gorm:"column:blocks"`
	Reason    string `gorm:"column:reason"`
}

func (dependencyRow) TableName() string { return "dependencies" }

type defectOriginRow struct {
	ItemID  ItemID             `gorm:"column:item_id;primaryKey"`
	Unknown string             `gorm:"column:unknown"`
	At      time.Time          `gorm:"column:at"`
	By      *session.SessionID `gorm:"column:by"`
}

func (defectOriginRow) TableName() string { return "defect_origins" }

type defectOriginUnitRow struct {
	ItemID       ItemID `gorm:"column:item_id"`
	OriginItemID ItemID `gorm:"column:origin_item_id"`
}

func (defectOriginUnitRow) TableName() string { return "defect_origin_units" }

type eventRow struct {
	ID            EventID            `gorm:"column:id;primaryKey;autoIncrement"`
	ItemID        ItemID             `gorm:"column:item_id"`
	Position      int                `gorm:"column:position"`
	At            time.Time          `gorm:"column:at"`
	By            *session.SessionID `gorm:"column:by"`
	Event         Event              `gorm:"column:event"`
	Commit        string             `gorm:"column:commit"`
	CommitAt      *time.Time         `gorm:"column:commit_at"`
	Base          string             `gorm:"column:base"`
	Branch        string             `gorm:"column:branch"`
	Assignee      *session.SessionID `gorm:"column:assignee"`
	Note          string             `gorm:"column:note"`
	Reason        string             `gorm:"column:reason"`
	OccurredAt    *time.Time         `gorm:"column:occurred_at"`
	Backfilled    bool               `gorm:"column:backfilled"`
	StartMet      *bool              `gorm:"column:start_met"`
	BoardMet      *bool              `gorm:"column:board_met"`
	ChildrenEnded *bool              `gorm:"column:children_ended"`
	DeletedAt     *time.Time         `gorm:"column:deleted_at"`
	DeletedBy     *session.SessionID `gorm:"column:deleted_by"`
	DeleteReason  string             `gorm:"column:delete_reason"`
}

func (eventRow) TableName() string { return "events" }

type eventCauseRow struct {
	EventID  EventID `gorm:"column:event_id"`
	Position int     `gorm:"column:position"`
	Kind     string  `gorm:"column:kind"`
	Ref      int64   `gorm:"column:ref"`
}

func (eventCauseRow) TableName() string { return "event_causes" }

type sizeRow struct {
	EventID          EventID   `gorm:"column:event_id;primaryKey"`
	State            SizeState `gorm:"column:state"`
	Base             string    `gorm:"column:base"`
	BaseDerived      *bool     `gorm:"column:base_derived"`
	Commits          *int      `gorm:"column:commits"`
	CodeFiles        *int      `gorm:"column:code_files"`
	CodeAdded        *int      `gorm:"column:code_added"`
	CodeDeleted      *int      `gorm:"column:code_deleted"`
	TestFiles        *int      `gorm:"column:test_files"`
	TestAdded        *int      `gorm:"column:test_added"`
	TestDeleted      *int      `gorm:"column:test_deleted"`
	DocsFiles        *int      `gorm:"column:docs_files"`
	DocsAdded        *int      `gorm:"column:docs_added"`
	DocsDeleted      *int      `gorm:"column:docs_deleted"`
	GeneratedFiles   *int      `gorm:"column:generated_files"`
	GeneratedAdded   *int      `gorm:"column:generated_added"`
	GeneratedDeleted *int      `gorm:"column:generated_deleted"`
	Rules            *int      `gorm:"column:rules"`
	ForeignItem      *ItemID   `gorm:"column:foreign_item"`
}

func (sizeRow) TableName() string { return "event_sizes" }

type correctionRow struct {
	ID         int64              `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID  external.ProjectID `gorm:"column:project_id"`
	EventID    *EventID           `gorm:"column:event_id"`
	DecisionID *DecisionID        `gorm:"column:decision_id"`
	At         time.Time          `gorm:"column:at"`
	By         *session.SessionID `gorm:"column:by"`
	Why        string             `gorm:"column:why"`
	Before     string             `gorm:"column:before"`
}

func (correctionRow) TableName() string { return "corrections" }

type decisionRow struct {
	ID        DecisionID         `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    *ItemID            `gorm:"column:item_id"`
	At        time.Time          `gorm:"column:at"`
	By        *session.SessionID `gorm:"column:by"`
	Source    string             `gorm:"column:source;default:session"`
	Question  string             `gorm:"column:question"`
	Options   string             `gorm:"column:options"`
	Choice    string             `gorm:"column:choice"`
	Reason    string             `gorm:"column:reason"`
	Undo      string             `gorm:"column:undo"`
}

func (decisionRow) TableName() string { return "decisions" }

type pendingRow struct {
	ID             PendingID          `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID      external.ProjectID `gorm:"column:project_id"`
	ItemID         *ItemID            `gorm:"column:item_id"`
	Kind           string             `gorm:"column:kind"`
	Question       string             `gorm:"column:question"`
	Context        string             `gorm:"column:context"`
	Options        string             `gorm:"column:options"`
	Recommendation string             `gorm:"column:recommendation"`
	RaisedAt       time.Time          `gorm:"column:raised_at"`
	RaisedBy       *session.SessionID `gorm:"column:raised_by"`
	Resolution     string             `gorm:"column:resolution"`
	ResolvedAt     *time.Time         `gorm:"column:resolved_at"`
	ResolvedBy     *session.SessionID `gorm:"column:resolved_by"`
	SessionID      *session.SessionID `gorm:"column:session_id"`
}

func (pendingRow) TableName() string { return "pending" }

type waitRow struct {
	ID              WaitID             `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID       external.ProjectID `gorm:"column:project_id"`
	ItemID          *ItemID            `gorm:"column:item_id"`
	Kind            string             `gorm:"column:kind"`
	WaitedSessionID *session.SessionID `gorm:"column:waited_session_id"`
	WaitedItemID    *ItemID            `gorm:"column:waited_item_id"`
	Reason          string             `gorm:"column:reason"`
	StartedAt       time.Time          `gorm:"column:started_at"`
	StartedBy       session.SessionID  `gorm:"column:started_by"`
	StartOccurredAt *time.Time         `gorm:"column:start_occurred_at"`
	EndedAt         *time.Time         `gorm:"column:ended_at"`
	EndedBy         *session.SessionID `gorm:"column:ended_by"`
	EndedHow        *string            `gorm:"column:ended_how"`
	EndOccurredAt   *time.Time         `gorm:"column:end_occurred_at"`
	HostLoad1       *float64           `gorm:"column:host_load1"`
	HostCPUs        *int               `gorm:"column:host_cpus"`
	HostMemRatio    *float64           `gorm:"column:host_mem_available_ratio"`
}

func (waitRow) TableName() string { return "waits" }

type agentLinkRow struct {
	ID           LinkID             `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID    external.ProjectID `gorm:"column:project_id"`
	ItemID       ItemID             `gorm:"column:item_id"`
	Kind         string             `gorm:"column:kind"`
	Ref          string             `gorm:"column:ref"`
	At           time.Time          `gorm:"column:at"`
	By           session.SessionID  `gorm:"column:by"`
	RemovedAt    *time.Time         `gorm:"column:removed_at"`
	RemovedBy    *session.SessionID `gorm:"column:removed_by"`
	RemoveReason string             `gorm:"column:remove_reason"`
}

func (agentLinkRow) TableName() string { return "agent_links" }

type originTraceRow struct {
	EventID  EventID    `gorm:"column:event_id;primaryKey"`
	ItemID   ItemID     `gorm:"column:item_id"`
	State    string     `gorm:"column:state"`
	Detail   string     `gorm:"column:detail"`
	TracedAt *time.Time `gorm:"column:traced_at"`
}

func (originTraceRow) TableName() string { return "origin_traces" }

type originTraceFixRow struct {
	EventID   EventID    `gorm:"column:event_id"`
	FixCommit string     `gorm:"column:fix_commit"`
	State     string     `gorm:"column:state"`
	Detail    string     `gorm:"column:detail"`
	Timeouts  int        `gorm:"column:timeouts"`
	TracedAt  *time.Time `gorm:"column:traced_at"`
}

func (originTraceFixRow) TableName() string { return "origin_trace_fixes" }

type originTraceLineRow struct {
	EventID      EventID `gorm:"column:event_id"`
	FixCommit    string  `gorm:"column:fix_commit"`
	Commit       string  `gorm:"column:commit"`
	OriginItemID *ItemID `gorm:"column:origin_item_id"`
	Lines        int     `gorm:"column:lines"`
}

func (originTraceLineRow) TableName() string { return "origin_trace_lines" }

type metricRow struct {
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    *ItemID            `gorm:"column:item_id"`
	EventID   *EventID           `gorm:"column:event_id"`
	Name      string             `gorm:"column:name"`
	Value     float64            `gorm:"column:value"`
	At        time.Time          `gorm:"column:at"`
}

func (metricRow) TableName() string { return "metrics" }

type segmentCommitRow struct {
	EventID EventID `gorm:"column:event_id"`
	Commit  string  `gorm:"column:commit"`
}

func (segmentCommitRow) TableName() string { return "segment_commits" }

type changeRow struct {
	Seq       int64              `gorm:"column:seq;primaryKey;autoIncrement"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    *ItemID            `gorm:"column:item_id"`
	Kind      string             `gorm:"column:kind"`
	Ref       *int64             `gorm:"column:ref"`
	At        time.Time          `gorm:"column:at"`
	By        *session.SessionID `gorm:"column:by"`
	Data      string             `gorm:"column:data"`
}

func (changeRow) TableName() string { return "ledger_changes" }

type positionRow struct {
	Name string `gorm:"column:name;primaryKey"`
	Seq  int64  `gorm:"column:seq"`
}

func (positionRow) TableName() string { return "ledger_positions" }

func (r eventRow) bookEvent() bookEvent {
	var by, assignee session.SessionID
	if r.By != nil {
		by = *r.By
	}
	if r.Assignee != nil {
		assignee = *r.Assignee
	}
	return bookEvent{
		ID:         r.ID,
		At:         r.At.UTC(),
		By:         by,
		Event:      r.Event,
		Commit:     r.Commit,
		Base:       r.Base,
		Branch:     r.Branch,
		Note:       r.Note,
		Assignee:   assignee,
		Backfilled: r.Backfilled,
		Deleted:    r.DeletedAt != nil,
	}
}

func (r sizeRow) size() Size {
	size := Size{State: r.State}
	if r.State != SizeReady {
		return size
	}
	size.Base = r.Base
	size.BaseDerived = r.BaseDerived != nil && *r.BaseDerived
	size.Commits = sizeInt(r.Commits)
	size.Code = external.Lines{Files: sizeInt(r.CodeFiles), Added: sizeInt(r.CodeAdded), Deleted: sizeInt(r.CodeDeleted)}
	size.Test = external.Lines{Files: sizeInt(r.TestFiles), Added: sizeInt(r.TestAdded), Deleted: sizeInt(r.TestDeleted)}
	size.Docs = external.Lines{Files: sizeInt(r.DocsFiles), Added: sizeInt(r.DocsAdded), Deleted: sizeInt(r.DocsDeleted)}
	size.Generated = external.Lines{Files: sizeInt(r.GeneratedFiles), Added: sizeInt(r.GeneratedAdded), Deleted: sizeInt(r.GeneratedDeleted)}
	if r.ForeignItem != nil {
		size.ForeignItem = *r.ForeignItem
	}
	return size
}

func sizeInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func (r decisionRow) decision() (Decision, error) {
	options, err := decodeOptions(r.Options)
	if err != nil {
		return Decision{}, fmt.Errorf("decoding decision options: %w", err)
	}
	source := r.Source
	if source == "" {
		source = "session"
	}
	d := Decision{
		ID:       r.ID,
		Project:  r.ProjectID,
		Question: r.Question,
		Options:  options,
		Choice:   r.Choice,
		Reason:   r.Reason,
		Undo:     r.Undo,
		Source:   source,
		At:       r.At.UTC(),
	}
	if r.ItemID != nil {
		d.Item = *r.ItemID
	}
	if r.By != nil {
		d.By = *r.By
	}
	return d, nil
}

func (r pendingRow) pending() (Pending, error) {
	options, err := decodeOptions(r.Options)
	if err != nil {
		return Pending{}, fmt.Errorf("decoding pending options: %w", err)
	}
	p := Pending{
		ID:             r.ID,
		Project:        r.ProjectID,
		Kind:           r.Kind,
		Question:       r.Question,
		Context:        r.Context,
		Options:        options,
		Recommendation: r.Recommendation,
		RaisedAt:       r.RaisedAt.UTC(),
		Resolution:     r.Resolution,
	}
	if r.ItemID != nil {
		p.Item = *r.ItemID
	}
	if r.RaisedBy != nil {
		p.RaisedBy = *r.RaisedBy
	}
	if r.ResolvedAt != nil {
		p.ResolvedAt = r.ResolvedAt.UTC()
	}
	if r.ResolvedBy != nil {
		p.ResolvedBy = *r.ResolvedBy
	}
	if r.SessionID != nil {
		p.Session = *r.SessionID
	}
	return p, nil
}

func (r waitRow) wait() Wait {
	w := Wait{
		ID:            r.ID,
		Project:       r.ProjectID,
		Item:          loadItemIDValue(r.ItemID),
		Kind:          r.Kind,
		WaitedSession: loadSessionIDValue(r.WaitedSessionID),
		WaitedItem:    loadItemIDValue(r.WaitedItemID),
		Reason:        r.Reason,
		StartedAt:     r.StartedAt.UTC(),
		StartedBy:     r.StartedBy,
	}
	if r.StartOccurredAt != nil {
		w.StartOccurredAt = r.StartOccurredAt.UTC()
	}
	if r.EndedAt != nil {
		w.EndedAt = r.EndedAt.UTC()
	}
	if r.EndedBy != nil {
		w.EndedBy = *r.EndedBy
	}
	if r.EndedHow != nil {
		w.EndedHow = *r.EndedHow
	}
	if r.EndOccurredAt != nil {
		w.EndOccurredAt = r.EndOccurredAt.UTC()
	}
	if r.HostLoad1 != nil && r.HostCPUs != nil && r.HostMemRatio != nil {
		w.HostLoad = &hostload.Sample{
			Load1:             *r.HostLoad1,
			CPUs:              *r.HostCPUs,
			MemAvailableRatio: *r.HostMemRatio,
		}
	}
	return w
}

// waitRowFromWait builds an open wait row from an open Wait.
func waitRowFromWait(w Wait) waitRow {
	row := waitRow{
		ProjectID: w.Project,
		Kind:      w.Kind,
		Reason:    w.Reason,
		StartedAt: w.StartedAt.UTC(),
		StartedBy: w.StartedBy,
	}
	if w.Item != 0 {
		value := w.Item
		row.ItemID = &value
	}
	if w.WaitedSession != 0 {
		value := w.WaitedSession
		row.WaitedSessionID = &value
	}
	if w.WaitedItem != 0 {
		value := w.WaitedItem
		row.WaitedItemID = &value
	}
	if !w.StartOccurredAt.IsZero() {
		value := w.StartOccurredAt.UTC()
		row.StartOccurredAt = &value
	}
	if w.HostLoad != nil {
		load1 := w.HostLoad.Load1
		cpus := w.HostLoad.CPUs
		ratio := w.HostLoad.MemAvailableRatio
		row.HostLoad1 = &load1
		row.HostCPUs = &cpus
		row.HostMemRatio = &ratio
	}
	return row
}

func (r agentLinkRow) agentLink() AgentLink {
	link := AgentLink{
		ID:           r.ID,
		Project:      r.ProjectID,
		Item:         r.ItemID,
		Kind:         r.Kind,
		Ref:          r.Ref,
		At:           r.At.UTC(),
		By:           r.By,
		RemoveReason: r.RemoveReason,
	}
	if r.RemovedAt != nil {
		link.RemovedAt = r.RemovedAt.UTC()
	}
	if r.RemovedBy != nil {
		link.RemovedBy = *r.RemovedBy
	}
	return link
}

func agentLinkRowFromAgentLink(link AgentLink) agentLinkRow {
	row := agentLinkRow{
		ID:           link.ID,
		ProjectID:    link.Project,
		ItemID:       link.Item,
		Kind:         link.Kind,
		Ref:          link.Ref,
		At:           link.At.UTC(),
		By:           link.By,
		RemoveReason: link.RemoveReason,
	}
	if !link.RemovedAt.IsZero() {
		value := link.RemovedAt.UTC()
		row.RemovedAt = &value
	}
	if link.RemovedBy != 0 {
		value := link.RemovedBy
		row.RemovedBy = &value
	}
	return row
}

func decodeOptions(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var options []string
	if err := json.Unmarshal([]byte(raw), &options); err != nil {
		return nil, err
	}
	return options, nil
}
