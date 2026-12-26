package ledger

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/session"
)

// ItemID identifies an item. The zero value means no item.
type ItemID int64

// EventID identifies an event. The zero value means no event.
type EventID int64

// DecisionID identifies a decision. The zero value means no decision.
type DecisionID int64

// PendingID identifies a pending item. The zero value means no pending item.
type PendingID int64

// WaitID identifies a wait. The zero value means no wait.
type WaitID int64

// LinkID identifies an agent link. The zero value means no link.
type LinkID int64

// Kind identifies the kind of an item.
type Kind string

// Event is something that happened to an item.
type Event string

// Step is a workflow step that dependencies can gate.
type Step string

// Item kinds.
const (
	KindTask     Kind = "task"
	KindUnit     Kind = "unit"
	KindWorkItem Kind = "work-item"
)

// Events recorded on items.
const (
	EventCreated    Event = "created"
	EventDispatched Event = "dispatched"
	EventReplanned  Event = "replanned"
	EventStarted    Event = "started"
	EventSubmitted  Event = "submitted"
	EventReturned   Event = "returned"
	EventApproved   Event = "approved"
	EventBoarded    Event = "boarded"
	EventUnboarded  Event = "unboarded"
	EventLanded     Event = "landed"
	EventCompleted  Event = "completed"
	EventWithdrawn  Event = "withdrawn"
	EventReopened   Event = "reopened"
)

// Dependency steps: StepStart gates starting work, StepBoard gates boarding.
const (
	StepStart Step = "start"
	StepBoard Step = "board"
)

// Item is a task, unit, or work item in the ledger.
type Item struct {
	ID            ItemID             // item ID.
	Parent        ItemID             // parent item ID; zero when there is no parent.
	Project       external.ProjectID // project the item belongs to.
	Kind          Kind               // item kind.
	Title         string             // item title.
	Issue         int                // issue number; zero when there is no issue.
	Branch        string             // work branch.
	Owner         session.SessionID  // zero when none.
	Assignee      session.SessionID  // zero when none; work items use their unit's.
	Status        Event              // most recent event that changed status.
	StatusAt      time.Time          // time of Status.
	StepStartedAt time.Time          // start of the current step's timing.
	Ended         bool               // whether the item has ended.
	EndedAt       time.Time          // when the item ended; zero while not ended.
	Dispatched    bool               // a unit was dispatched since its last creation or reopening; work items use their unit's.
}

// EventRecord is one event recorded on an item.
type EventRecord struct {
	ID                                EventID            // event ID.
	Item                              ItemID             // item the event belongs to.
	Position                          int                // position within the item, starting from 1.
	At                                time.Time          // when the event was recorded.
	By                                session.SessionID  // zero means recorded by the service.
	Event                             Event              // event name.
	Commit                            string             // commit recorded by the event; empty when none.
	CommitAt                          time.Time          // committer date of Commit; zero when none or unreadable.
	CorrectedAt                       time.Time          // latest correction time; zero when never corrected.
	Base                              string             // merge base recorded by the event; empty when none.
	Branch                            string             // branch recorded by the event; empty when none.
	Note                              string             // note recorded by the event; empty when none.
	Reason                            string             // reason recorded by the event; empty when none.
	OccurredAt                        time.Time          // when the event occurred; zero when none was recorded.
	Causes                            []Cause            // causes in recorded order; empty when none.
	Metrics                           map[string]float64 // metrics recorded on the event; empty when none.
	Assignee                          session.SessionID  // assignee recorded by the event; zero when none.
	Backfilled                        bool               // whether the event was backfilled later.
	ChangesStatus                     bool               // whether the event changed the item's status.
	StartMet, BoardMet, ChildrenEnded *bool              // conditions at recording time; nil when not applicable or backfilled
}

// Cursor resumes EventsBetween after the last event of the previous page.
type Cursor struct {
	At time.Time // display time (UTC) of the last returned event.
	ID EventID   // ID of the last returned event.
}

// ItemState is an item's status at a point in time.
type ItemState struct {
	Item   ItemID    // item ID.
	Status Event     // status at that time.
	Since  time.Time // display time (UTC) when the item entered Status.
	Rework bool      // whether the item was reworking at that time.
}

// Dependency is an item's dependency on another item.
type Dependency struct {
	On       ItemID // item depended on.
	Until    Event  // event the item must reach.
	Blocks   Step   // step this dependency blocks.
	Reason   string // why the dependency exists.
	Met      bool   // whether the dependency is met now.
	NeverMet bool   // whether the dependency can no longer be met.
}

// Blocking describes the step an item is currently blocked at.
type Blocking struct {
	Step         Step         // step that is blocked.
	Dependencies []Dependency // unmet dependencies.
	Since        time.Time    // when the current blocking began.
}

// Span is a time interval. A zero To means the interval has not ended.
type Span struct {
	From time.Time // start of the interval.
	To   time.Time // end of the interval; zero while ongoing.
}

// Filter selects items, pendings, decisions, and metrics. Zero-value fields do
// not filter; a zero Project selects all projects.
type Filter struct {
	Project    external.ProjectID // project to match; zero selects all projects.
	Kinds      []Kind             // filters List and Metrics by item kind.
	Parent     ItemID             // parent item to match.
	Item       ItemID             // used by metrics, pendings, and decisions.
	Items      []ItemID           // used by Metrics; empty does not filter.
	Ended      *bool              // whether the item has ended.
	EndedSince time.Time          // inclusive lower bound on the latest end time; when non-zero, only ended items match.
	EndedUntil time.Time          // exclusive upper bound on the latest end time; when non-zero, only ended items match.
	Pending    PendingID          // selects one pending item; used by Pendings.
	Since      time.Time          // inclusive lower bound on decision and metric write times and pending raise times.
	From       time.Time          // start of [From, To); must be set together with To.
	To         time.Time          // end of [From, To); must be set together with From.
	Owner      session.SessionID  // owner to match.
	Assignee   session.SessionID  // assignee to match.
	Unresolved bool               // only pendings without a resolution.
	MetricName string             // exact name; a .. suffix matches every duration with that prefix.
}

// Decision is a decision recorded by a session.
type Decision struct {
	ID          DecisionID         // decision ID.
	Project     external.ProjectID // project the decision belongs to.
	Item        ItemID             // zero means the decision does not belong to an item.
	Question    string             // question asked.
	Options     []string           // offered choices.
	Choice      string             // chosen option.
	Reason      string             // reason for the choice.
	Undo        string             // how to undo the decision.
	By          session.SessionID  // session that recorded it.
	At          time.Time          // when it was recorded.
	Source      string             // session or user.
	CorrectedAt time.Time          // latest correction time; zero when never corrected.
}

// DecisionCorrection is one recorded correction of a user decision.
type DecisionCorrection struct {
	At     time.Time                  // when the correction was recorded.
	By     string                     // session name that recorded the correction; "service" when none.
	Why    string                     // why the correction was recorded.
	Before map[string]json.RawMessage // previous values of the corrected fields.
}

// Kinds of pending items.
const (
	PendingDecision = "decision"
	PendingBlocker  = "blocker"
)

// Pending is a question or blocker awaiting a resolution.
type Pending struct {
	ID             PendingID          // pending item ID.
	Project        external.ProjectID // project it belongs to.
	Item           ItemID             // item it belongs to; zero when none.
	Kind           string             // PendingDecision or PendingBlocker.
	Question       string             // question or blocker description.
	Context        string             // additional context.
	Options        []string           // offered choices.
	Recommendation string             // recommended choice.
	RaisedBy       session.SessionID  // session that raised it.
	RaisedAt       time.Time          // when it was raised.
	Resolution     string             // resolution; empty while unresolved.
	ResolvedBy     session.SessionID  // session that resolved it.
	ResolvedAt     time.Time          // zero means unresolved.
	Session        session.SessionID  // session a service question asks about; zero for pending items raised by a session.
}

// SessionQuestion is a decision the service asks the user about a session.
type SessionQuestion struct {
	Session  session.SessionID  // session asked about; must be non-zero.
	Project  external.ProjectID // project the question belongs to; must be non-zero.
	Question string             // question text; must not be blank.
	Context  string             // context text; must not be blank.
	Options  []string           // offered choices; none may be blank.
}

// Wait kinds.
const (
	WaitAnswer   = "answer"
	WaitLoad     = "load"
	WaitConflict = "conflict"
	WaitExternal = "external"
)

// Wait is a period during which a session is waiting for something.
type Wait struct {
	ID              WaitID             // wait ID.
	Project         external.ProjectID // project the wait belongs to.
	Item            ItemID             // item the wait belongs to; zero when none.
	Kind            string             // WaitAnswer, WaitLoad, WaitConflict, or WaitExternal.
	WaitedSession   session.SessionID  // session waited on; only for WaitAnswer.
	WaitedItem      ItemID             // item conflicted with; only for WaitConflict.
	Reason          string             // why the session is waiting.
	StartedAt       time.Time          // when the wait was recorded; UTC.
	StartedBy       session.SessionID  // session that recorded the wait.
	StartOccurredAt time.Time          // when the wait started; zero when not recorded.
	EndedAt         time.Time          // when the wait ended; zero while open.
	EndedBy         session.SessionID  // session that ended the wait; zero while open or ended by the service.
	EndedHow        string             // self, other, or service; empty while open.
	EndOccurredAt   time.Time          // when the wait ended; zero when not recorded.
	HostLoad        *hostload.Sample   // local load sampled at registration; nil when not recorded.
}

// DefectOrigin is the recorded origin of a defect: the units that introduced
// it, or the reason the origin is unknown.
type DefectOrigin struct {
	Item    ItemID            // unit whose defect origin is recorded.
	Items   []ItemID          // units that introduced the defect, sorted by ID; empty when Unknown is set.
	Unknown string            // reason the origin is unknown; empty when Items is set.
	At      time.Time         // when the origin was recorded; UTC.
	By      session.SessionID // session that recorded it; zero means the service.
}

// Origin trace and fix states.
const (
	TraceReady       = "ready"
	TracePending     = "pending"
	TraceUnavailable = "unavailable"
	TraceFixUntried  = "untried"
)

// OriginTrace is the recorded code trace of one landing event.
type OriginTrace struct {
	Event    EventID   // landing event ID.
	Item     ItemID    // unit of the landing.
	Current  bool      // whether this is the unit's latest non-deleted landing by position.
	State    string    // TraceReady, TracePending, or TraceUnavailable.
	Detail   string    // reason; empty when State is TraceReady.
	TracedAt time.Time // result time for terminal states, latest attempt time for pending; zero when untried.
	Fixes    []TraceFix
	Lines    []TraceLine // only populated when State is TraceReady.
}

// TraceFix is the trace state of one fix commit of a landing.
type TraceFix struct {
	Commit   string    // fix commit.
	State    string    // TraceFixUntried, TraceReady, TracePending, or TraceUnavailable.
	Detail   string    // reason; empty when State is untried or ready.
	TracedAt time.Time // latest attempt time; zero when untried.
}

// TraceLine counts lines of a fix commit written by another commit.
type TraceLine struct {
	Fix, Commit string // fix commit and the earlier commit that wrote lines it changed or deleted.
	Unit        ItemID // unit of Commit; zero when unmatched.
	Lines       int    // number of lines.
}

// WaitFilter selects waits. Zero-value fields do not filter; a zero Project
// selects all projects.
type WaitFilter struct {
	Project   external.ProjectID // project to match; zero selects all projects.
	Item      ItemID             // item the wait belongs to; zero does not filter.
	Kind      string             // wait kind; empty does not filter.
	StartedBy session.SessionID  // session that recorded the wait; zero does not filter.
	Open      *bool              // nil selects all, true only open, false only ended.
	From      time.Time          // start of [From, To); must be set together with To.
	To        time.Time          // end of [From, To); must be set together with From.
	ID        WaitID             // wait ID; zero does not filter.
}

// Agent link kinds.
const (
	LinkWorkflow = "workflow"
	LinkAgent    = "agent"
)

// AgentLink records a Workflow run or subagent working on an item.
type AgentLink struct {
	ID           LinkID             // link ID.
	Project      external.ProjectID // project the link belongs to.
	Item         ItemID             // item the link belongs to.
	Kind         string             // LinkWorkflow or LinkAgent.
	Ref          string             // identifier given by Claude Code.
	At           time.Time          // when the link was recorded; UTC.
	By           session.SessionID  // session that recorded the link.
	RemovedAt    time.Time          // when the link was removed; zero while active.
	RemovedBy    session.SessionID  // session that removed the link; zero while active.
	RemoveReason string             // why the link was removed; empty while active.
}

// LinkFilter selects agent links. Zero-value fields do not filter; a zero
// Project selects all projects.
type LinkFilter struct {
	Project external.ProjectID // project to match; zero selects all projects.
	Items   []ItemID           // items to match; empty does not filter.
	Kind    string             // link kind; empty does not filter.
	Ref     string             // identifier given by Claude Code; empty does not filter.
	ID      LinkID             // link ID; zero does not filter.
	Active  bool               // only links that have not been removed.
}

// Metric is a recorded numeric measurement.
type Metric struct {
	Item  ItemID    // item the metric belongs to; zero when none.
	Kind  Kind      // item kind; empty when Item is zero.
	Event EventID   // zero means not attached to an event.
	Name  string    // metric name.
	Value float64   // seconds for step durations and target branch CI; values reported by sessions are stored unchanged.
	At    time.Time // when the metric was recorded.
}

// RegisteredBranch is a branch registered by starting work or boarding.
type RegisteredBranch struct {
	Item   ItemID  // item that registered the branch.
	Event  EventID // event that registered the branch.
	Branch string  // branch name.
	Use    string  // UseWork or UseSegment.
}

// RegisteredBranch.Use values: UseWork comes from starting work, UseSegment
// from boarding.
const (
	UseWork    = "work"
	UseSegment = "segment"
)

// SizeState is the state of an event's recorded change size.
type SizeState string

// Change size states.
const (
	SizeReady       SizeState = "ready"
	SizePending     SizeState = "pending"
	SizeNoCommits   SizeState = "no-commits"
	SizeUnavailable SizeState = "unavailable"
)

// Size is the recorded change size of a submitted or landed event.
type Size struct {
	State                       SizeState      // size state.
	Base                        string         // base commit used; empty when not ready.
	BaseDerived                 bool           // whether Base was derived from the target branch.
	Commits                     int            // number of commits in the change.
	Code, Test, Docs, Generated external.Lines // files and changed lines by category.
	ForeignItem                 ItemID         // most recent other unit whose event contains a commit; zero when none.
}

// ChangeState is the state of an event's recorded change identity.
type ChangeState string

// Change identity states.
const (
	ChangePending     ChangeState = "pending"
	ChangeReady       ChangeState = "ready"
	ChangeUnavailable ChangeState = "unavailable"
	ChangeNoCommits   ChangeState = "no-commits"
)

// Kinds of ledger changes.
const (
	ChangeEvent             = "event"
	ChangeEventDeleted      = "event-deleted"
	ChangeEventCorrected    = "event-corrected"
	ChangeEventSized        = "event-sized"
	ChangeEventIdentified   = "event-identified"
	ChangeDecisionCorrected = "decision-corrected"
	ChangeDependencyMet     = "dependency-met"
	ChangeDependencyUnmet   = "dependency-unmet"
	ChangeChildrenEnded     = "children-ended"
	ChangePendingRaised     = "pending-raised"
	ChangePendingResolved   = "pending-resolved"
	ChangeItemUpdated       = "item-updated"
	ChangeAgentLinked       = "agent-linked"
	ChangeAgentUnlinked     = "agent-unlinked"
	ChangeWaitStarted       = "wait-started"
)

// Change is one entry in the ledger change stream, or the recorded change
// identity of a submitted, approved or boarded event returned by ChangeOf and
// ChangeOfMany. The two uses never set each other's fields.
type Change struct {
	Seq          int64              // ascending sequence number.
	Project      external.ProjectID // project the change belongs to.
	Item         ItemID             // item the change belongs to.
	Kind         string             // one of the Change* constants.
	Ref          int64              // event ID for event, event-corrected, event-sized, event-identified, and event-deleted; decision ID for decision-corrected; pending item ID for pending-raised and pending-resolved; agent link ID for agent-linked and agent-unlinked; wait ID for wait-started; zero for other kinds.
	At           time.Time          // when the change was recorded.
	By           session.SessionID  // zero means the service.
	Data         json.RawMessage    // data for Kind; empty when Kind carries none.
	State        ChangeState        // identity state.
	Base         string             // base commit; empty unless ready.
	Tip          string             // tip commit; empty unless ready.
	Version      int                // algorithm version; zero unless ready.
	Rules        string             // rule-set identifier; empty unless ready.
	ObjectFormat string             // "sha1" or "sha256"; empty unless ready.
	Digest       string             // lowercase hex SHA-256; empty unless ready.
	Files        int                // changed tree entries; zero unless ready.
}

// EventData is the data of event changes.
type EventData struct {
	Event      Event         `json:"event"`          // event name.
	Backfilled bool          `json:"backfilled"`     // whether the event was backfilled.
	Item       *ItemSnapshot `json:"item,omitempty"` // item content at creation; present only on created events.
}

// EventDeletedData is the data of event-deleted changes.
type EventDeletedData struct {
	Event Event `json:"event"` // event name.
}

// EventCorrectedData is the data of event-corrected changes.
type EventCorrectedData struct {
	Fields []string `json:"fields"` // corrected fields in interface field names.
}

// DecisionCorrectedData is the data of decision-corrected changes.
type DecisionCorrectedData struct {
	Fields []string `json:"fields"` // corrected fields in interface field names.
}

// DependencyData is the data of dependency-met and dependency-unmet changes.
type DependencyData struct {
	Step          Step   `json:"step"`                      // blocked step.
	CausedByItem  ItemID `json:"caused_by_item"`            // item whose change caused the dependency change.
	CausedByEvent Event  `json:"caused_by_event,omitempty"` // event name, not ID; empty when the change comes from ledger.update
	Deleted       bool   `json:"deleted"`                   // whether the cause was an event deletion.
}

// ItemUpdatedData is the data of item-updated changes.
//
// Before and After values encode by field name: title as a JSON string, issue
// and parent as integers or null, owner as a session ID integer or null,
// dependencies as a DependencySnapshot array ordered by on, until and blocks,
// or [] when there are none, and introduced_by as a DefectOriginSnapshot
// object or null when no origin was registered.
type ItemUpdatedData struct {
	Fields []string                   `json:"fields"` // changed field names in title, issue, parent, owner, dependencies, introduced_by order.
	Before map[string]json.RawMessage `json:"before"` // previous values of changed fields.
	After  map[string]json.RawMessage `json:"after"`  // new values of changed fields.
}

// AgentLinkData is the data of agent-linked and agent-unlinked changes.
type AgentLinkData struct {
	Kind string `json:"kind"` // link kind.
	Ref  string `json:"ref"`  // identifier given by Claude Code.
}

// WaitStartedData is the data of wait-started changes.
type WaitStartedData struct {
	Kind string `json:"kind"` // wait kind.
}

// Service is the ledger's in-process interface. Methods that take a tx join the
// caller's transaction and never commit; ResolveItem's ctx is used only to
// identify the caller.
type Service interface {
	// ResolveItem resolves an item reference in one of the accepted forms.
	ResolveItem(ctx context.Context, tx *gorm.DB, ref, project string) (Item, error)
	// Get returns the item with the given ID.
	Get(tx *gorm.DB, id ItemID) (Item, error)
	// GetMany returns the items with the given IDs keyed by ID. An empty IDs
	// slice returns an empty map, duplicate IDs are merged, and any ID that
	// does not exist returns not-found without partial results.
	GetMany(tx *gorm.DB, ids []ItemID) (map[ItemID]Item, error)
	// ByIssue returns the item recorded for an issue number, or not-recorded
	// when none exists.
	ByIssue(tx *gorm.DB, project external.ProjectID, number int) (Item, error)
	// List returns the items matching f ordered by ID.
	List(tx *gorm.DB, f Filter) ([]Item, error)
	// Summary returns the summary text of an item.
	Summary(tx *gorm.DB, id ItemID) (string, error)
	// Events returns all non-deleted events of an item in order.
	Events(tx *gorm.DB, id ItemID) ([]EventRecord, error)
	// EventsMany returns all non-deleted events of each item keyed by item ID,
	// in Events order. An empty IDs slice returns an empty map, duplicate IDs
	// are merged, and any ID that does not exist returns not-found without
	// partial results.
	EventsMany(tx *gorm.DB, ids []ItemID) (map[ItemID][]EventRecord, error)
	// EventsSince returns events of the given kinds recorded in the project at
	// or after since, ordered by item ID and, within an item, in the order
	// Events returns them. An empty events selects every kind.
	EventsSince(tx *gorm.DB, project external.ProjectID, events []Event, since time.Time) ([]EventRecord, error)
	// EventsBetween returns non-deleted events of the project whose display
	// time falls in [from, to), ordered by display time and ID, after the given
	// cursor, up to limit events. Display time is OccurredAt when recorded,
	// otherwise At. When more events remain, it returns the cursor of the last
	// event returned. Causes include the display text and deletion flag matching
	// ledger.show. Limit must be positive.
	EventsBetween(tx *gorm.DB, project external.ProjectID, from, to time.Time, after *Cursor, limit int) ([]EventRecord, *Cursor, error)
	// StatusAt returns the project items established and not ended at t, with
	// their status and rework state derived from non-deleted events whose
	// display time is strictly before t, ordered by the display time and ID of
	// the event that set the current status.
	StatusAt(tx *gorm.DB, project external.ProjectID, t time.Time) ([]ItemState, error)
	// ContentSnapshot returns the project items that have a non-deleted event
	// with ID greater than after, ordered by ID, together with all non-deleted
	// events of those items keyed by item ID in Events order. Each item has
	// its status derived from those events. Both results are empty when no
	// item has such an event.
	//
	// The returned items guarantee that ID, Kind, Status, StatusAt, Ended,
	// Title, Issue, Parent, and Project match List. The remaining derived
	// fields (Assignee, Dispatched, StepStartedAt, and a work item's Owner
	// looked up through its unit) are not guaranteed to match List. Because
	// other items are not loaded, an early-base finding's description may fall
	// back to "unit <ID>"; ContentQuality counts findings and does not emit
	// their text.
	ContentSnapshot(tx *gorm.DB, project external.ProjectID, after EventID) ([]Item, map[ItemID][]EventRecord, error)
	// WorkItemCounts returns, for each requested parent ID, the number of work
	// items whose parent is that ID and whose current status is not withdrawn.
	// Parents without such work items have no entry.
	WorkItemCounts(tx *gorm.DB, parents []ItemID) (map[ItemID]int, error)
	// Dependencies returns all dependencies of an item and whether each is met.
	Dependencies(tx *gorm.DB, id ItemID) ([]Dependency, error)
	// StepMet reports whether all dependencies gating step are met; no
	// dependencies counts as met.
	StepMet(tx *gorm.DB, id ItemID, step Step) (bool, error)
	// ChildrenEnded reports whether all units of a task have ended; no units
	// counts as ended.
	ChildrenEnded(tx *gorm.DB, id ItemID) (bool, error)
	// Blocked returns the step and unmet dependencies currently blocking an
	// item, or nil when the item is not blocked.
	Blocked(tx *gorm.DB, id ItemID) (*Blocking, error)
	// BlockedMany returns the blocking of each item with the given ID keyed by
	// ID, with nil for an item that is not blocked. An empty IDs slice returns
	// an empty map, duplicate IDs are merged, and any ID that does not exist
	// returns not-found without partial results.
	BlockedMany(tx *gorm.DB, ids []ItemID) (map[ItemID]*Blocking, error)
	// BlockedSpans returns the spans during which step was blocked by
	// dependencies, ordered by time and non-overlapping. Since must not be
	// earlier than the item's most recent creation or reopening; an earlier
	// time gives an incorrect result.
	BlockedSpans(tx *gorm.DB, id ItemID, step Step, since time.Time) ([]Span, error)
	// PendingSpans returns the spans since the given time during which the item
	// had unresolved pending items, ordered by time and non-overlapping. It
	// returns not-found when the item does not exist.
	PendingSpans(tx *gorm.DB, id ItemID, since time.Time) ([]Span, error)
	// Pendings returns the pending items matching f.
	Pendings(tx *gorm.DB, f Filter) ([]Pending, error)
	// Waits returns the waits matching f ordered by ID. It returns an empty
	// slice rather than nil when none match.
	Waits(tx *gorm.DB, f WaitFilter) ([]Wait, error)
	// AgentLinks returns the agent links matching f ordered by ID. It returns
	// an empty slice rather than nil when none match.
	AgentLinks(tx *gorm.DB, f LinkFilter) ([]AgentLink, error)
	// InProgress reports whether any unit or work item across all projects is
	// currently in progress and not ended. A work item whose unit has ended
	// does not count.
	InProgress(tx *gorm.DB) (bool, error)
	// Decisions returns the decisions matching f.
	Decisions(tx *gorm.DB, f Filter) ([]Decision, error)
	// DecisionCorrections returns the corrections of the given project
	// decisions keyed by decision ID, ordered by correction time and correction
	// ID. A requested decision with no corrections has an empty slice, and IDs
	// absent from the map have no corrections. Malformed before content and
	// correction session names that cannot be resolved return an error. It joins
	// the caller's transaction and never commits.
	DecisionCorrections(tx *gorm.DB, project external.ProjectID, ids []DecisionID) (map[DecisionID][]DecisionCorrection, error)
	// Metrics returns the metrics matching f.
	Metrics(tx *gorm.DB, f Filter) ([]Metric, error)
	// AddDecision records a decision and returns its ID. It ignores d.ID and
	// d.CorrectedAt, uses the current time when d.At is zero, stores an empty
	// d.Source as session and rejects any other source except session and user
	// with invalid-argument, does not check for duplicates, and does not append
	// a change. When d.Item is non-zero, d.Project must match the item's
	// project; a missing item gives not-found and a mismatch gives
	// invalid-argument.
	AddDecision(tx *gorm.DB, d Decision) (DecisionID, error)
	// RaiseSessionQuestion raises q as an unattached decision pending item
	// recorded under the service and appends a pending-raised change, in the
	// caller's write transaction without committing. When the session already
	// has an unresolved question it returns that question's ID and writes
	// nothing. Invalid fields give invalid-argument. The returned function is
	// never nil; call it once after the transaction commits.
	RaiseSessionQuestion(tx *gorm.DB, q SessionQuestion) (PendingID, func(), error)
	// ResolveSessionQuestion records resolution under the service on a question
	// raised by RaiseSessionQuestion and appends a pending-resolved change, in
	// the caller's write transaction without committing. A question
	// that already has a result is left unchanged. A missing pending item gives
	// not-found; a pending item raised by a session, or a blank resolution,
	// gives invalid-argument. The returned function is never nil; call it once
	// after the transaction commits.
	ResolveSessionQuestion(tx *gorm.DB, id PendingID, resolution string) (func(), error)
	// Owners returns the distinct owners of all items in the project, including
	// ended items.
	Owners(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error)
	// OpenUnitAssignees returns the distinct assignees of unfinished units in the
	// project, ordered by session ID. Each assignee comes from the unit's latest
	// non-deleted dispatched event; units that have never been dispatched, whose
	// latest dispatch has no assignee, or whose current status is landed,
	// completed or withdrawn are excluded. It returns an empty slice rather than
	// nil when none match. It joins the caller's transaction and never commits.
	OpenUnitAssignees(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error)
	// Usual returns the median and count of recorded durations from the given
	// event to the given events; an empty to takes every duration leaving from
	// except withdrawals.
	Usual(tx *gorm.DB, project external.ProjectID, kind Kind, from Event, to []Event) (median time.Duration, count int, err error)
	// UsualCI returns the median and count of target branch CI durations for the
	// project.
	UsualCI(tx *gorm.DB, project external.ProjectID) (median time.Duration, count int, err error)
	// RegisteredBranches returns the branches registered for the project.
	RegisteredBranches(tx *gorm.DB, project external.ProjectID) ([]RegisteredBranch, error)
	// UnitOf returns the unit that a target branch commit belongs to, and false
	// when none does.
	UnitOf(tx *gorm.DB, project external.ProjectID, commit string) (ItemID, bool, error)
	// UnitsOfSegment returns the distinct IDs of units in the project whose
	// non-deleted boarded event has a branch equal to branch and a commit
	// matching commit under SameCommit, ordered by item ID. It ignores later
	// events and current item status, and returns an empty slice rather than
	// nil when none match. It joins the caller's transaction and never commits.
	UnitsOfSegment(tx *gorm.DB, project external.ProjectID, branch, commit string) ([]ItemID, error)
	// Origins returns the recorded defect origins of the given units keyed by
	// item ID. Units without a recorded origin and IDs that do not exist have no
	// entry, duplicate IDs are merged, and an empty IDs slice returns an empty
	// map. It joins the caller's transaction and never commits.
	Origins(tx *gorm.DB, ids []ItemID) (map[ItemID]DefectOrigin, error)
	// Traces returns the recorded origin traces of the given units keyed by item
	// ID, ordered by landing position. Units without a trace and IDs that do not
	// exist have no entry, duplicate IDs are merged, and an empty IDs slice
	// returns an empty map. A query failure returns no partial result. Current
	// marks the trace of the unit's latest non-deleted landed event. It joins
	// the caller's transaction and never commits.
	Traces(tx *gorm.DB, ids []ItemID) (map[ItemID][]OriginTrace, error)
	// OriginsFrom returns the largest item ID existing when origin tracing was
	// introduced, or 0 when none existed. It joins the caller's transaction and
	// never writes.
	OriginsFrom(tx *gorm.DB) (ItemID, error)
	// SizeOf returns the recorded change size of a submitted or landed event. A
	// missing row, another event kind or a query failure gives the zero Size; a
	// query failure is logged, unless the transaction context has ended and the
	// error is a cancellation artifact.
	SizeOf(tx *gorm.DB, event EventID) Size
	// SizeOfMany returns the recorded change sizes of the given submitted or
	// landed events. Events without a size row, of another kind, or with an
	// empty State have no entry; a query failure is logged and returned as an
	// error without a partial result, unless the transaction context has ended
	// and the error is a cancellation artifact.
	SizeOfMany(tx *gorm.DB, events []EventID) (map[EventID]Size, error)
	// ChangeOf returns the recorded change identity of a submitted, approved or
	// boarded event. A missing row, another event kind, or a query failure gives
	// the zero Change; a query failure is logged, unless the transaction context
	// has ended and the error is a cancellation artifact. Only State is set
	// unless the state is ready, in which case all ready fields are set.
	ChangeOf(tx *gorm.DB, event EventID) Change
	// ChangeOfMany returns the recorded change identities of the given
	// submitted, approved or boarded events. Events without a row, of another
	// kind, or with an empty State have no entry; a query failure is logged and
	// returned as an error without a partial result, unless the transaction
	// context has ended and the error is a cancellation artifact. Only State is
	// set unless the state is ready, in which case all ready fields are set.
	ChangeOfMany(tx *gorm.DB, events []EventID) (map[EventID]Change, error)
	// SizeFingerprint returns a deterministic fingerprint of the ready change
	// sizes of the project's non-deleted events with an ID greater than after.
	// A query failure is logged and returned as an error, unless the transaction
	// context has ended and the error is a cancellation artifact.
	SizeFingerprint(tx *gorm.DB, project external.ProjectID, after EventID) (string, error)
	// SizeFingerprints returns the same fingerprint for each project in one
	// query. Every requested project has an entry. A query failure is logged
	// and returned as an error, unless the transaction context has ended and the
	// error is a cancellation artifact.
	SizeFingerprints(tx *gorm.DB, projects []external.ProjectID, after EventID) (map[external.ProjectID]string, error)
	// LastRecorded returns the last time the session recorded or modified the
	// ledger, including starting or ending a wait. A wait ended by the service
	// counts under no session. It returns the zero time and a nil error when
	// the session has never recorded or modified anything.
	LastRecorded(tx *gorm.DB, id session.SessionID) (time.Time, error)
	// Changes returns up to limit changes after the given sequence in ascending
	// Seq order.
	Changes(tx *gorm.DB, after int64, limit int) ([]Change, error)
	// LastSeq returns the largest existing Seq, or 0 when there are no changes.
	LastSeq(tx *gorm.DB) (int64, error)
	// Corrections returns the number of corrections recorded in the project at
	// or after since. A query failure is logged and returned as an error, unless
	// the transaction context has ended and the error is a cancellation artifact.
	Corrections(tx *gorm.DB, project external.ProjectID, since time.Time) (int, error)
	// Subscribe returns a new channel of capacity 1 on every call. Each commit
	// of changes wakes all subscribers; a subscriber that is not receiving does
	// not block the writer.
	Subscribe() <-chan struct{}
	// HandOver is the ledger's session.HandoverStep. With a non-zero to.ID it
	// makes to the owner of every task and unit owned by from, each with an
	// item-updated change recorded by by; records a service dispatched event to
	// to on every dispatched unit assigned to from, ended ones included, without
	// changing its status; moves the open waits recorded by from or asking from
	// to to, ending by the service instead those that would then wait on their
	// own recorder or repeat another open wait; and counts the unresolved
	// pending items raised by from. With a zero to.ID it changes nothing and
	// returns invalid-state when from owns an unfinished item, is the assignee
	// of an unfinished dispatched unit or has an open wait it recorded or is
	// asked in, otherwise it counts the ended tasks and units from owns or is
	// assigned. Writes use at, join tx and never commit; AfterCommit wakes the
	// ledger's readers and must be called only after tx commits.
	HandOver(tx *gorm.DB, from, to, by session.Session, at time.Time) (session.HandoverResult, error)
}
