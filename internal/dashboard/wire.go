package dashboard

import (
	"encoding/json"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
)

type wireSlice[T any] []T

func (s wireSlice[T]) MarshalJSON() ([]byte, error) {
	if s == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]T(s))
}

const (
	blockedKindDependency = "dependency"
	blockedKindPending    = "pending"
)

const (
	sessionRoleOwner    = "owner"
	sessionRoleAssignee = "assignee"
)

type response struct {
	Now            time.Time                `json:"now"`
	Projects       wireSlice[string]        `json:"projects"`
	Waiting        wireSlice[waitingEntry]  `json:"waiting"`
	Active         activeView               `json:"active"`
	Anomalies      wireSlice[anomalyEntry]  `json:"anomalies"`
	AnomalySummary anomalySummary           `json:"anomaly_summary"`
	Stats          wireSlice[projectStats]  `json:"stats"`
	Finished       wireSlice[finishedEntry] `json:"finished"`
	Decisions      wireSlice[decisionEntry] `json:"decisions"`
	Sessions       wireSlice[sessionEntry]  `json:"sessions"`
	ShelvedChanges wireSlice[shelvedChange] `json:"shelved_changes"`
}

type waitingEntry struct {
	Project            string            `json:"project"`
	ID                 ledger.PendingID  `json:"id"`
	Kind               string            `json:"kind"`
	Question           string            `json:"question"`
	QuestionHTML       string            `json:"question_html"`
	Context            string            `json:"context"`
	ContextHTML        string            `json:"context_html"`
	Options            wireSlice[string] `json:"options"`
	OptionsHTML        wireSlice[string] `json:"options_html"`
	Recommendation     string            `json:"recommendation"`
	RecommendationHTML string            `json:"recommendation_html"`
	RaisedBy           string            `json:"raised_by"`
	RaisedAt           time.Time         `json:"raised_at"`
	Item               *itemView         `json:"item"`
}

type itemView struct {
	ID     ledger.ItemID `json:"id"`
	Kind   ledger.Kind   `json:"kind"`
	Title  string        `json:"title"`
	Issue  *string       `json:"issue"`
	Status string        `json:"status"`
}

type activeView struct {
	Tasks wireSlice[taskEntry] `json:"tasks"`
	Units wireSlice[unitEntry] `json:"units"`
}

type taskEntry struct {
	Project     string               `json:"project"`
	Item        itemView             `json:"item"`
	Owner       *string              `json:"owner"`
	Summary     string               `json:"summary"`
	Waits       wireSlice[waitEntry] `json:"waits"`
	Units       wireSlice[unitEntry] `json:"units"`
	TotalUnits  int                  `json:"total_units"`
	LandedUnits int                  `json:"landed_units"`
	AllUnits    wireSlice[unitEntry] `json:"all_units"`
}

type unitEntry struct {
	Project      string                  `json:"project"`
	Item         itemView                `json:"item"`
	Session      *string                 `json:"session"`
	SessionRole  string                  `json:"session_role"`
	StatusAt     time.Time               `json:"status_at"`
	UsualSeconds *int64                  `json:"usual_seconds"`
	UsualCount   int                     `json:"usual_count"`
	Blocked      wireSlice[blockedEntry] `json:"blocked"`
	Waits        wireSlice[waitEntry]    `json:"waits"`
}

type waitEntry struct {
	Project       string        `json:"project"`
	ID            ledger.WaitID `json:"id"`
	Kind          string        `json:"kind"`
	WaitedSession *string       `json:"waited_session"`
	WaitedItem    *itemView     `json:"waited_item"`
	Reason        string        `json:"reason"`
	ReasonHTML    string        `json:"reason_html"`
	StartedAt     time.Time     `json:"started_at"`
	WorkItem      *itemView     `json:"work_item"`
	HostLoad1     *float64      `json:"host_load1"`
	HostCPUs      *int          `json:"host_cpus"`
	HostMemRatio  *float64      `json:"host_mem_available_ratio"`
}

type blockedEntry struct {
	Kind  string        `json:"kind"`
	Text  string        `json:"text"`
	Item  *itemView     `json:"item"`
	Until *ledger.Event `json:"until"`
}

type anomalyEntry struct {
	Project    string              `json:"project"`
	ID         reconcile.AnomalyID `json:"id"`
	Kind       reconcile.Kind      `json:"kind"`
	Item       *itemView           `json:"item"`
	Text       string              `json:"text"`
	Since      time.Time           `json:"since"`
	Recipients wireSlice[string]   `json:"recipients"`
}

type anomalySummary struct {
	Active             int                                 `json:"active"`
	Windows            anomalyWindows                      `json:"windows"`
	ImprovementSignals wireSlice[anomalyImprovementSignal] `json:"improvement_signals"`
	ActiveDetails      wireSlice[anomalyActiveDetail]      `json:"active_details"`
}

type anomalyWindows struct {
	Days1  anomalyWindow `json:"1d"`
	Days7  anomalyWindow `json:"7d"`
	Days30 anomalyWindow `json:"30d"`
}

type anomalyWindow struct {
	Raised            int                             `json:"raised"`
	Cleared           int                             `json:"cleared"`
	Dismissed         int                             `json:"dismissed"`
	Recurring         int                             `json:"recurring"`
	ByKind            wireSlice[anomalyKindSummary]   `json:"by_kind"`
	TopDismissReasons wireSlice[anomalyReasonSummary] `json:"top_dismiss_reasons"`
}

type anomalyKindSummary struct {
	Kind      reconcile.Kind `json:"kind"`
	Raised    int            `json:"raised"`
	Cleared   int            `json:"cleared"`
	Dismissed int            `json:"dismissed"`
	Recurring int            `json:"recurring"`
}

type anomalyReasonSummary struct {
	Reason     string                    `json:"reason"`
	ReasonHTML string                    `json:"reason_html"`
	Dismissed  int                       `json:"dismissed"`
	Kinds      wireSlice[reconcile.Kind] `json:"kinds"`
}

type anomalyImprovementSignal struct {
	Reason     string                    `json:"reason"`
	ReasonHTML string                    `json:"reason_html"`
	Dismissed  int                       `json:"dismissed"`
	Kinds      wireSlice[reconcile.Kind] `json:"kinds"`
	LastAt     time.Time                 `json:"last_at"`
}

type anomalyActiveDetail struct {
	ID                       reconcile.AnomalyID `json:"id"`
	Recurrence               int                 `json:"recurrence"`
	RelatedDismissReason     string              `json:"related_dismiss_reason"`
	RelatedDismissReasonHTML string              `json:"related_dismiss_reason_html"`
	RelatedDismissCount      int                 `json:"related_dismiss_count"`
	ImprovementReason        string              `json:"improvement_reason"`
	ImprovementReasonHTML    string              `json:"improvement_reason_html"`
	ImprovementDismissed     int                 `json:"improvement_dismissed"`
}

type projectStats struct {
	Project         string                `json:"project"`
	Phases          wireSlice[phaseStats] `json:"phases"`
	Returned        returnedStats         `json:"returned"`
	CI              ciStats               `json:"ci"`
	Tokens          tokenStats            `json:"tokens"`
	ReportedContent reportedContentStats  `json:"reported_content"`
	Outcomes        outcomeStats          `json:"outcomes"`
	Windows         statsWindows          `json:"windows"`
}

type statsWindows struct {
	Day  statsWindow `json:"1d"`
	Week statsWindow `json:"7d"`
}

type statsWindow struct {
	Phases          wireSlice[phaseStats] `json:"phases"`
	Returned        returnedStats         `json:"returned"`
	CI              ciStats               `json:"ci"`
	Tokens          tokenStats            `json:"tokens"`
	ReportedContent reportedContentStats  `json:"reported_content"`
	Outcomes        outcomeStats          `json:"outcomes"`
}

type reportedContentStats struct {
	Required   int `json:"required"`
	Missing    int `json:"missing"`
	Mismatched int `json:"mismatched"`
	Corrected  int `json:"corrected"`
}

type phaseStats struct {
	Kind          ledger.Kind                `json:"kind"`
	Name          string                     `json:"name"`
	From          ledger.Event               `json:"from"`
	FromLabel     string                     `json:"from_label"`
	To            ledger.Event               `json:"to"`
	ToLabel       string                     `json:"to_label"`
	MedianSeconds int64                      `json:"median_seconds"`
	Count         int                        `json:"count"`
	Trend         wireSlice[phaseTrendPoint] `json:"trend"`
}

type phaseTrendPoint struct {
	Date          string `json:"date"`
	MedianSeconds int64  `json:"median_seconds"`
	Count         int    `json:"count"`
}

type returnedStats struct {
	Count int                           `json:"count"`
	Trend wireSlice[returnedTrendPoint] `json:"trend"`
}

type returnedTrendPoint struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

type ciStats struct {
	MedianSeconds *int64                  `json:"median_seconds"`
	Count         int                     `json:"count"`
	Trend         wireSlice[ciTrendPoint] `json:"trend"`
}

type ciTrendPoint struct {
	Date          string `json:"date"`
	MedianSeconds int64  `json:"median_seconds"`
	Count         int    `json:"count"`
}

type tokenStats struct {
	Sum           int64                      `json:"sum"`
	Input         int64                      `json:"input"`
	Output        int64                      `json:"output"`
	CacheRead     int64                      `json:"cache_read"`
	CacheCreation int64                      `json:"cache_creation"`
	Attribution   tokenAttributionStats      `json:"attribution"`
	Trend         wireSlice[tokenTrendPoint] `json:"trend"`
}

type tokenAttributionStats struct {
	Attributed        int64 `json:"attributed"`
	MainSessions      int64 `json:"main_sessions"`
	UnlinkedSubagents int64 `json:"unlinked_subagents"`
}

type tokenTrendPoint struct {
	Date          string `json:"date"`
	Sum           int64  `json:"sum"`
	Input         int64  `json:"input"`
	Output        int64  `json:"output"`
	CacheRead     int64  `json:"cache_read"`
	CacheCreation int64  `json:"cache_creation"`
}

type outcomeStats struct {
	UnitsLanded        int                          `json:"units_landed"`
	UnitsCompleted     int                          `json:"units_completed"`
	WorkItemsCompleted int                          `json:"work_items_completed"`
	TasksCompleted     int                          `json:"tasks_completed"`
	Trend              wireSlice[outcomeTrendPoint] `json:"trend"`
}

type outcomeTrendPoint struct {
	Date               string `json:"date"`
	UnitsLanded        int    `json:"units_landed"`
	UnitsCompleted     int    `json:"units_completed"`
	WorkItemsCompleted int    `json:"work_items_completed"`
	TasksCompleted     int    `json:"tasks_completed"`
}

type finishedEntry struct {
	Project string    `json:"project"`
	Item    itemView  `json:"item"`
	EndedAt time.Time `json:"ended_at"`
	Task    *itemView `json:"task"`
}

type decisionEntry struct {
	Project           string                         `json:"project"`
	ID                ledger.DecisionID              `json:"id"`
	Source            string                         `json:"source"`
	Question          string                         `json:"question"`
	QuestionHTML      string                         `json:"question_html"`
	Options           wireSlice[string]              `json:"options"`
	OptionsHTML       wireSlice[string]              `json:"options_html"`
	Choice            string                         `json:"choice"`
	ChoiceHTML        string                         `json:"choice_html"`
	Reason            string                         `json:"reason"`
	ReasonHTML        string                         `json:"reason_html"`
	Undo              string                         `json:"undo"`
	UndoHTML          string                         `json:"undo_html"`
	By                string                         `json:"by"`
	At                time.Time                      `json:"at"`
	CorrectedAt       *time.Time                     `json:"corrected_at"`
	Item              *itemView                      `json:"item"`
	Category          string                         `json:"category"`
	DismissAnomalyIDs wireSlice[reconcile.AnomalyID] `json:"dismiss_anomaly_ids"`
}

type sessionEntry struct {
	Name                string                     `json:"name"`
	OwnerUnits          wireSlice[projectItemView] `json:"owner_units"`
	AssigneeUnits       wireSlice[projectItemView] `json:"assignee_units"`
	Waits               wireSlice[waitEntry]       `json:"waits"`
	LastRecorded        *time.Time                 `json:"last_recorded"`
	RegisteredAt        time.Time                  `json:"registered_at"`
	OfflineSince        *time.Time                 `json:"offline_since"`
	LastCallAt          *time.Time                 `json:"last_call_at"`
	LastReceived        *time.Time                 `json:"last_received"`
	NoTelemetryReceived bool                       `json:"no_telemetry_received"`
	LastQueriedAt       *time.Time                 `json:"last_queried_at"`
	Wake                string                     `json:"wake"`
	Unread              int                        `json:"unread"`
	OldestUnreadAt      *time.Time                 `json:"oldest_unread_at"`
	OldestUnofferedAt   *time.Time                 `json:"oldest_unoffered_at"`
}

type shelvedChange struct {
	Source        string    `json:"source"`
	Sequence      int64     `json:"sequence"`
	Failures      int       `json:"failures"`
	LastError     string    `json:"last_error"`
	FirstFailedAt time.Time `json:"first_failed_at"`
	LastFailedAt  time.Time `json:"last_failed_at"`
}

type projectItemView struct {
	Project string   `json:"project"`
	Item    itemView `json:"item"`
}
