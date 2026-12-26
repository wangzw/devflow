package train

import "time"

type targetRow struct {
	Repo             string     `gorm:"column:repo"`
	Target           string     `gorm:"column:target"`
	TargetHead       string     `gorm:"column:target_head"`
	NextBase         string     `gorm:"column:next_base"`
	LastLandedHead   string     `gorm:"column:last_landed_head"`
	LastCursor       int64      `gorm:"column:last_cursor"`
	CleanedEventID   int64      `gorm:"column:cleaned_event_id"`
	ObservedAt       *time.Time `gorm:"column:observed_at"`
	InvalidAt        *time.Time `gorm:"column:invalid_at"`
	BrokenAt         *time.Time `gorm:"column:broken_at"`
	BrokenHead       string     `gorm:"column:broken_head"`
	BrokenDetail     string     `gorm:"column:broken_detail"`
	BrokenLastPassed string     `gorm:"column:broken_last_passed"`
	FixSegmentID     *int64     `gorm:"column:fix_segment_id"`
	Paused           bool       `gorm:"column:paused"`
	PausedSince      *time.Time `gorm:"column:paused_since"`
	PausedReason     string     `gorm:"column:paused_reason"`
	Updated          time.Time  `gorm:"column:updated"`
	AtCapacity       bool       `gorm:"column:at_capacity"`
}

// TableName returns the train_targets table name.
func (targetRow) TableName() string { return "train_targets" }

type segmentRow struct {
	ID               int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo             string     `gorm:"column:repo"`
	Target           string     `gorm:"column:target"`
	Branch           string     `gorm:"column:branch"`
	Kind             string     `gorm:"column:kind"`
	Base             string     `gorm:"column:base"`
	Head             string     `gorm:"column:head"`
	Tag              string     `gorm:"column:tag"`
	RequestedBy      string     `gorm:"column:requested_by"`
	State            string     `gorm:"column:state"`
	CheckPR          *int       `gorm:"column:check_pr"`
	AcceptedAt       time.Time  `gorm:"column:accepted_at"`
	Ended            *time.Time `gorm:"column:ended"`
	Why              string     `gorm:"column:why"`
	AcceptedFailure  bool       `gorm:"column:accepted_failure"`
	AcceptReason     string     `gorm:"column:accept_reason"`
	FailedAt         *time.Time `gorm:"column:failed_at"`
	DiffFiles        string     `gorm:"column:diff_files"`
	CheckWaitCount   int        `gorm:"column:check_wait_count"`
	CheckWaitNames   string     `gorm:"column:check_wait_names"`
	SessionID        *int64     `gorm:"column:session_id"`
	VoidReason       string     `gorm:"column:void_reason"`
	VoidReasonDetail string     `gorm:"column:void_reason_detail"`
	VoidedAt         *time.Time `gorm:"column:voided_at"`
}

// TableName returns the train_segments table name.
func (segmentRow) TableName() string { return "train_segments" }

type runRow struct {
	ID          int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo        string     `gorm:"column:repo"`
	SegmentID   int64      `gorm:"column:segment_id"`
	GitHubRunID int64      `gorm:"column:github_run_id"`
	RunAttempt  int        `gorm:"column:run_attempt"`
	URL         string     `gorm:"column:url"`
	Started     *time.Time `gorm:"column:started"`
	Ended       *time.Time `gorm:"column:ended"`
	Verdict     string     `gorm:"column:verdict"`
	DemandJSON  string     `gorm:"column:demand_json"`
	Conclusion  string     `gorm:"column:conclusion"`
	FailedJobs  string     `gorm:"column:failed_jobs"`
	FailedTests string     `gorm:"column:failed_tests"`
}

// TableName returns the train_runs table name.
func (runRow) TableName() string { return "train_runs" }

type actionRow struct {
	ID       int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo     string     `gorm:"column:repo"`
	Target   string     `gorm:"column:target"`
	Kind     string     `gorm:"column:kind"`
	Intent   string     `gorm:"column:intent"`
	Result   string     `gorm:"column:result"`
	Status   string     `gorm:"column:status"`
	Created  time.Time  `gorm:"column:created"`
	Finished *time.Time `gorm:"column:finished"`
}

// TableName returns the train_actions table name.
func (actionRow) TableName() string { return "train_actions" }

type eventRow struct {
	ID               int64     `gorm:"column:id;primaryKey;autoIncrement"`
	Repo             string    `gorm:"column:repo"`
	Target           string    `gorm:"column:target"`
	At               time.Time `gorm:"column:at"`
	Type             string    `gorm:"column:type"`
	Payload          string    `gorm:"column:payload"`
	SegmentBranch    string    `gorm:"column:segment_branch"`
	SegmentHead      string    `gorm:"column:segment_head"`
	SegmentSessionID *int64    `gorm:"column:segment_session_id"`
	ActorSessionID   *int64    `gorm:"column:actor_session_id"`
	WindowSessionID  *int64    `gorm:"column:window_session_id"`
}

// TableName returns the train_events table name.
func (eventRow) TableName() string { return "train_events" }

type checkRunRow struct {
	ID         int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo       string     `gorm:"column:repo"`
	RunID      *int64     `gorm:"column:run_id"`
	SegmentID  int64      `gorm:"column:segment_id"`
	CheckRunID int64      `gorm:"column:check_run_id"`
	Name       string     `gorm:"column:name"`
	AppID      int64      `gorm:"column:app_id"`
	Conclusion string     `gorm:"column:conclusion"`
	State      string     `gorm:"column:state"`
	Started    *time.Time `gorm:"column:started"`
	Completed  *time.Time `gorm:"column:completed"`
}

// TableName returns the train_check_runs table name.
func (checkRunRow) TableName() string { return "train_check_runs" }

type failureRecord struct {
	ID            int64  `gorm:"column:id;primaryKey;autoIncrement"`
	Repo          string `gorm:"column:repo"`
	SegmentID     int64  `gorm:"column:segment_id"`
	RunID         *int64 `gorm:"column:run_id"`
	Source        string `gorm:"column:source"`
	CheckName     string `gorm:"column:check_name"`
	AppID         int64  `gorm:"column:app_id"`
	Context       string `gorm:"column:context"`
	Test          string `gorm:"column:test"`
	Job           string `gorm:"column:job"`
	Conclusion    string `gorm:"column:conclusion"`
	State         string `gorm:"column:state"`
	LogURL        string `gorm:"column:log_url"`
	TargetURL     string `gorm:"column:target_url"`
	Evidence      string `gorm:"column:evidence"`
	DiffFilesJSON string `gorm:"column:diff_files_json"`
	DiffFileCount int    `gorm:"column:diff_file_count"`
}

// TableName returns the train_failures table name.
func (failureRecord) TableName() string { return "train_failures" }
