package telemetry

import (
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type runRow struct {
	ID              RunID             `gorm:"column:id;primaryKey;autoIncrement"`
	SessionID       session.SessionID `gorm:"column:session_id"`
	FirstReceivedAt time.Time         `gorm:"column:first_received_at"`
	LastReceivedAt  time.Time         `gorm:"column:last_received_at"`
}

func (runRow) TableName() string { return "telemetry_runs" }

type eventRow struct {
	ID            int64             `gorm:"column:id;primaryKey;autoIncrement"`
	RunID         RunID             `gorm:"column:run_id"`
	SessionID     session.SessionID `gorm:"column:session_id"`
	Name          string            `gorm:"column:name"`
	Sequence      int64             `gorm:"column:sequence"`
	At            time.Time         `gorm:"column:at"`
	ReceivedAt    time.Time         `gorm:"column:received_at"`
	Attrs         string            `gorm:"column:attrs"`
	AgentID       string            `gorm:"column:agent_id"`
	WorkflowRunID string            `gorm:"column:workflow_run_id"`
	Attributed    string            `gorm:"column:attributed"`
	LinkID        ledger.LinkID     `gorm:"column:link_id"`
}

func (eventRow) TableName() string { return "telemetry_events" }

type agentRow struct {
	RunID         RunID  `gorm:"column:run_id;primaryKey"`
	AgentID       string `gorm:"column:agent_id;primaryKey"`
	ParentAgentID string `gorm:"column:parent_agent_id"`
	WorkflowRunID string `gorm:"column:workflow_run_id"`
}

func (agentRow) TableName() string { return "telemetry_agents" }

type pointRow struct {
	ID        int64             `gorm:"column:id;primaryKey;autoIncrement"`
	RunID     RunID             `gorm:"column:run_id"`
	SessionID session.SessionID `gorm:"column:session_id"`
	Metric    string            `gorm:"column:metric"`
	StartAt   time.Time         `gorm:"column:start_at"`
	At        time.Time         `gorm:"column:at"`
	Value     float64           `gorm:"column:value"`
	Attrs     string            `gorm:"column:attrs"`
	AttrsHash string            `gorm:"column:attrs_hash"`
}

func (pointRow) TableName() string { return "telemetry_points" }

type dailyRow struct {
	SessionID            session.SessionID `gorm:"column:session_id"`
	Day                  string            `gorm:"column:day"`
	FirstAt              time.Time         `gorm:"column:first_at"`
	LastAt               time.Time         `gorm:"column:last_at"`
	Starts               int64             `gorm:"column:starts"`
	ActiveUserSeconds    float64           `gorm:"column:active_user_seconds"`
	ActiveCLISeconds     float64           `gorm:"column:active_cli_seconds"`
	APIRequests          int64             `gorm:"column:api_requests"`
	APIErrors            int64             `gorm:"column:api_errors"`
	APIRefusals          int64             `gorm:"column:api_refusals"`
	APIRetriesExhausted  int64             `gorm:"column:api_retries_exhausted"`
	ToolCalls            int64             `gorm:"column:tool_calls"`
	ToolFailures         int64             `gorm:"column:tool_failures"`
	PermissionAccepts    int64             `gorm:"column:permission_accepts"`
	PermissionRejects    int64             `gorm:"column:permission_rejects"`
	LinesAdded           int64             `gorm:"column:lines_added"`
	LinesRemoved         int64             `gorm:"column:lines_removed"`
	Commits              int64             `gorm:"column:commits"`
	PullRequests         int64             `gorm:"column:pull_requests"`
	Compactions          int64             `gorm:"column:compactions"`
	CompactionPreTokens  int64             `gorm:"column:compaction_pre_tokens"`
	CompactionPostTokens int64             `gorm:"column:compaction_post_tokens"`
	Subagents            int64             `gorm:"column:subagents"`
	SubagentDurationMS   float64           `gorm:"column:subagent_duration_ms"`
	Prompts              int64             `gorm:"column:prompts"`
	PromptLength         int64             `gorm:"column:prompt_length"`
}

func (dailyRow) TableName() string { return "telemetry_daily" }

type dailyTokenRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	Day       string            `gorm:"column:day"`
	Model     string            `gorm:"column:model"`
	Type      string            `gorm:"column:type"`
	Tokens    int64             `gorm:"column:tokens"`
}

func (dailyTokenRow) TableName() string { return "telemetry_daily_tokens" }

type dailyToolRow struct {
	SessionID  session.SessionID `gorm:"column:session_id"`
	Day        string            `gorm:"column:day"`
	ToolName   string            `gorm:"column:tool_name"`
	Calls      int64             `gorm:"column:calls"`
	Failures   int64             `gorm:"column:failures"`
	DurationMS float64           `gorm:"column:duration_ms"`
}

func (dailyToolRow) TableName() string { return "telemetry_daily_tools" }

type telemetrySessionRow struct {
	SessionID      session.SessionID `gorm:"column:session_id;primaryKey"`
	LastReceivedAt time.Time         `gorm:"column:last_received_at"`
}

func (telemetrySessionRow) TableName() string { return "telemetry_sessions" }

type dropRow struct {
	Day     string `gorm:"column:day"`
	Reason  string `gorm:"column:reason"`
	Records int64  `gorm:"column:records"`
}

func (dropRow) TableName() string { return "telemetry_drops" }

type linkTokenRow struct {
	LinkID    ledger.LinkID     `gorm:"column:link_id;primaryKey"`
	SessionID session.SessionID `gorm:"column:session_id;primaryKey"`
	Day       string            `gorm:"column:day;primaryKey"`
	Type      string            `gorm:"column:type;primaryKey"`
	Tokens    int64             `gorm:"column:tokens"`
	Requests  int64             `gorm:"column:requests"`
}

func (linkTokenRow) TableName() string { return "telemetry_link_tokens" }

type dailySplitRow struct {
	SessionID  session.SessionID `gorm:"column:session_id;primaryKey"`
	Day        string            `gorm:"column:day;primaryKey"`
	Attributed string            `gorm:"column:attributed;primaryKey"`
	Type       string            `gorm:"column:type;primaryKey"`
	Tokens     int64             `gorm:"column:tokens"`
	Requests   int64             `gorm:"column:requests"`
}

func (dailySplitRow) TableName() string { return "telemetry_daily_split" }

type minuteRow struct {
	SessionID session.SessionID `gorm:"column:session_id;primaryKey"`
	// Minute is the UTC minute as Unix seconds divided by 60.
	Minute              int64   `gorm:"column:minute;primaryKey"`
	Records             int64   `gorm:"column:records"`
	Requests            int64   `gorm:"column:requests"`
	Errors              int64   `gorm:"column:errors"`
	ToolCalls           int64   `gorm:"column:tool_calls"`
	ToolFailures        int64   `gorm:"column:tool_failures"`
	Compactions         int64   `gorm:"column:compactions"`
	Subagents           int64   `gorm:"column:subagents"`
	InputTokens         int64   `gorm:"column:input_tokens"`
	OutputTokens        int64   `gorm:"column:output_tokens"`
	CacheReadTokens     int64   `gorm:"column:cache_read_tokens"`
	CacheCreationTokens int64   `gorm:"column:cache_creation_tokens"`
	ActiveSeconds       float64 `gorm:"column:active_seconds"`
}

func (minuteRow) TableName() string { return "telemetry_minutes" }

type stateRow struct {
	LastCleanupAt time.Time `gorm:"column:last_cleanup_at"`
	// LastRetention is the retention period in seconds.
	LastRetention int64      `gorm:"column:last_retention"`
	CleanedUntil  *time.Time `gorm:"column:cleaned_until"`
	LedgerSeq     *int64     `gorm:"column:ledger_seq"`
}

func (stateRow) TableName() string { return "telemetry_state" }
