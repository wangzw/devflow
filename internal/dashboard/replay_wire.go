package dashboard

import (
	"encoding/json"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/telemetry"
)

type replayResponse struct {
	Now           time.Time                 `json:"now"`
	From          time.Time                 `json:"from"`
	To            time.Time                 `json:"to"`
	Projects      wireSlice[string]         `json:"projects"`
	BucketSeconds int                       `json:"bucket_seconds"`
	RawSince      time.Time                 `json:"raw_since"`
	Items         wireSlice[replayItem]     `json:"items"`
	Initial       wireSlice[replayState]    `json:"initial"`
	Events        wireSlice[replayEvent]    `json:"events"`
	Next          *replayEventCursor        `json:"next"`
	Waits         wireSlice[replayWait]     `json:"waits"`
	Pendings      wireSlice[replayPending]  `json:"pendings"`
	Decisions     wireSlice[replayDecision] `json:"decisions"`
	Anomalies     wireSlice[replayAnomaly]  `json:"anomalies"`
	Gaps          wireSlice[replayGap]      `json:"gaps"`
	Sessions      wireSlice[replaySession]  `json:"sessions"`
	SessionsNext  *string                   `json:"sessions_next"`
	Drops         wireSlice[replayDrop]     `json:"drops"`
}

type replayEventsPage struct {
	Now    time.Time              `json:"now"`
	From   time.Time              `json:"from"`
	To     time.Time              `json:"to"`
	Events wireSlice[replayEvent] `json:"events"`
	Next   *replayEventCursor     `json:"next"`
}

type replaySessionsPage struct {
	Now          time.Time                `json:"now"`
	From         time.Time                `json:"from"`
	To           time.Time                `json:"to"`
	Sessions     wireSlice[replaySession] `json:"sessions"`
	SessionsNext *string                  `json:"sessions_next"`
}

type replayItem struct {
	ID     ledger.ItemID `json:"id"`
	Kind   ledger.Kind   `json:"kind"`
	Title  string        `json:"title"`
	Issue  *string       `json:"issue"`
	Status string        `json:"status"`
	Parent *itemView     `json:"parent"`
}

type replayState struct {
	Item   itemView  `json:"item"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
	Rework bool      `json:"rework"`
}

type replayEvent struct {
	ID          ledger.EventID         `json:"id"`
	At          time.Time              `json:"at"`
	OccurredAt  *time.Time             `json:"occurred_at"`
	DisplayAt   time.Time              `json:"display_at"`
	By          string                 `json:"by"`
	Item        itemView               `json:"item"`
	Event       ledger.Event           `json:"event"`
	Commit      string                 `json:"commit"`
	Note        string                 `json:"note"`
	NoteHTML    string                 `json:"note_html"`
	Reason      string                 `json:"reason"`
	ReasonHTML  string                 `json:"reason_html"`
	Causes      wireSlice[replayCause] `json:"causes"`
	CorrectedAt *time.Time             `json:"corrected_at"`
	Backfilled  bool                   `json:"backfilled"`
}

type replayCause struct {
	Kind         string    `json:"kind"`
	ID           int64     `json:"id"`
	Text         string    `json:"text"`
	Deleted      bool      `json:"deleted"`
	Item         *itemView `json:"item"`
	Event        *string   `json:"event"`
	Question     *string   `json:"question"`
	QuestionHTML *string   `json:"question_html"`
	WaitKind     *string   `json:"wait_kind"`
	Reason       *string   `json:"reason"`
	ReasonHTML   *string   `json:"reason_html"`
}

type replayEventCursor struct {
	DisplayAt time.Time      `json:"display_at"`
	ID        ledger.EventID `json:"id"`
}

type replayWait struct {
	ID              ledger.WaitID `json:"id"`
	Item            *itemView     `json:"item"`
	Kind            string        `json:"kind"`
	WaitedSession   *string       `json:"waited_session"`
	WaitedItem      *itemView     `json:"waited_item"`
	Reason          string        `json:"reason"`
	ReasonHTML      string        `json:"reason_html"`
	StartedAt       time.Time     `json:"started_at"`
	StartedBy       string        `json:"started_by"`
	StartOccurredAt *time.Time    `json:"start_occurred_at"`
	EndedAt         *time.Time    `json:"ended_at"`
	EndedBy         *string       `json:"ended_by"`
	EndedHow        *string       `json:"ended_how"`
	EndOccurredAt   *time.Time    `json:"end_occurred_at"`
}

type replayPending struct {
	ID             ledger.PendingID  `json:"id"`
	Item           *itemView         `json:"item"`
	Kind           string            `json:"kind"`
	Question       string            `json:"question"`
	QuestionHTML   string            `json:"question_html"`
	Context        string            `json:"context"`
	Options        wireSlice[string] `json:"options"`
	Recommendation string            `json:"recommendation"`
	By             string            `json:"by"`
	At             time.Time         `json:"at"`
	Resolution     *string           `json:"resolution"`
	ResolutionHTML *string           `json:"resolution_html"`
	ResolvedBy     *string           `json:"resolved_by"`
	ResolvedAt     *time.Time        `json:"resolved_at"`
}

type replayDecision struct {
	ID           ledger.DecisionID           `json:"id"`
	Source       string                      `json:"source"`
	Question     string                      `json:"question"`
	QuestionHTML string                      `json:"question_html"`
	Options      wireSlice[string]           `json:"options"`
	Choice       string                      `json:"choice"`
	ChoiceHTML   string                      `json:"choice_html"`
	Reason       string                      `json:"reason"`
	ReasonHTML   string                      `json:"reason_html"`
	Undo         string                      `json:"undo"`
	By           string                      `json:"by"`
	At           time.Time                   `json:"at"`
	Corrections  wireSlice[replayCorrection] `json:"corrections"`
}

type replayCorrection struct {
	At      time.Time                  `json:"at"`
	By      string                     `json:"by"`
	Why     string                     `json:"why"`
	WhyHTML string                     `json:"why_html"`
	Before  map[string]json.RawMessage `json:"before"`
}

type replayAnomaly struct {
	ID                reconcile.AnomalyID `json:"id"`
	Kind              reconcile.Kind      `json:"kind"`
	Item              *itemView           `json:"item"`
	Text              string              `json:"text"`
	Recipients        wireSlice[string]   `json:"recipients"`
	RaisedAt          time.Time           `json:"raised_at"`
	DismissedAt       *time.Time          `json:"dismissed_at"`
	DismissReason     *string             `json:"dismiss_reason"`
	DismissReasonHTML *string             `json:"dismiss_reason_html"`
	DismissDecision   *ledger.DecisionID  `json:"dismiss_decision"`
	ClearedAt         *time.Time          `json:"cleared_at"`
}

type replayGap struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type replaySession struct {
	Session string                  `json:"session"`
	Buckets wireSlice[replayBucket] `json:"buckets"`
	Days    wireSlice[replayDay]    `json:"days"`
	raw     []byte
}

type replayBucket struct {
	Start         time.Time    `json:"start"`
	ActiveSeconds float64      `json:"active_seconds"`
	Requests      int          `json:"requests"`
	Errors        int          `json:"errors"`
	ToolCalls     int          `json:"tool_calls"`
	ToolFailures  int          `json:"tool_failures"`
	Compactions   int          `json:"compactions"`
	Subagents     int          `json:"subagents"`
	Tokens        replayTokens `json:"tokens"`
}

type replayDay struct {
	Day           telemetry.Day `json:"day"`
	ActiveSeconds float64       `json:"active_seconds"`
	Requests      int           `json:"requests"`
	Errors        int           `json:"errors"`
	ToolCalls     int           `json:"tool_calls"`
	ToolFailures  int           `json:"tool_failures"`
	Compactions   int           `json:"compactions"`
	Subagents     int           `json:"subagents"`
	Tokens        replayTokens  `json:"tokens"`
}

type replayTokens struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
	Sum           int64 `json:"sum"`
}

type replayDrop struct {
	Day    telemetry.Day `json:"day"`
	Reason string        `json:"reason"`
	Count  int           `json:"count"`
}

func replayTokensView(t telemetry.Tokens) replayTokens {
	return replayTokens{
		Input:         t.Input,
		Output:        t.Output,
		CacheRead:     t.CacheRead,
		CacheCreation: t.CacheCreation,
		Sum:           t.Input + t.Output + t.CacheRead + t.CacheCreation,
	}
}

func replayClientProblem(err error, projects []string) (*apperr.Error, bool) {
	code, ok := apperr.CodeOf(err)
	if !ok || (code != apperr.InvalidArgument && code != apperr.UnknownProject) {
		return nil, false
	}
	problem := apperr.Problem(err)
	list := make(wireSlice[string], 0, len(projects))
	list = append(list, projects...)
	return &apperr.Error{
		Code:       code,
		Title:      problem.Title,
		Detail:     problem.Detail,
		Extensions: apperr.Extensions{"projects": list},
	}, true
}

func parseReplayEventCursor(raw string) (*ledger.Cursor, error) {
	var wire replayEventCursor
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return nil, apperr.New(apperr.InvalidArgument, "invalid after cursor")
	}
	if wire.DisplayAt.IsZero() || wire.ID <= 0 {
		return nil, apperr.New(apperr.InvalidArgument, "invalid after cursor")
	}
	return &ledger.Cursor{At: wire.DisplayAt.UTC(), ID: wire.ID}, nil
}
