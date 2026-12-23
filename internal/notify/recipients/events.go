package recipients

// Notification event names, used as Notice.Event.
const (
	// EventDependencyMet notifies that all dependencies gating a step are met.
	EventDependencyMet = "dependency-met"
	// EventDependencyUnmet notifies that the dependencies gating a step are no
	// longer all met.
	EventDependencyUnmet = "dependency-unmet"
	// EventUnitLanded notifies that a unit landed.
	EventUnitLanded = "unit-landed"
	// EventTaskUnitsEnded notifies that all units of a task have ended.
	EventTaskUnitsEnded = "task-units-ended"
	// EventUnitEnded notifies that a unit with no parent landed, completed or
	// was withdrawn.
	EventUnitEnded = "unit-ended"
	// EventIssueComment notifies about a comment on an issue that has a
	// recorded item.
	EventIssueComment = "issue-comment"
	// EventIssueCommentsBefore notifies that an issue gained a recorded item
	// after earlier comments on it were processed without notification.
	EventIssueCommentsBefore = "issue-comments-before"
	// EventPendingResolved notifies that a pending item has a resolution; both
	// decisions and blockers count.
	EventPendingResolved = "pending-resolved"
	// EventTargetCIFailed notifies that target branch CI failed.
	EventTargetCIFailed = "target-ci-failed"
	// EventTargetCIRecovered notifies that target branch CI recovered.
	EventTargetCIRecovered = "target-ci-recovered"
	// EventAnomaly notifies about reconcile anomalies.
	EventAnomaly = "anomaly"
)
