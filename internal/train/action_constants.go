package train

const (
	actionKindCreateCheckRequest = "create_check_request"
	actionKindCloseCheckRequest  = "close_check_request"
	actionKindDeleteBranch       = "delete_branch"
	actionKindLand               = "land"
	actionKindCancelRun          = "cancel_run"
	actionKindRerunFailedJobs    = "rerun_failed_jobs"
)

type actionOutcome string

const (
	actionPending actionOutcome = "pending"
	actionDone    actionOutcome = "done"
	actionFailed  actionOutcome = "failed"
)
