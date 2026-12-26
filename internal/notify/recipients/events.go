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
	// EventWaitLoadStarted notifies that a session started waiting for local
	// load on an item.
	EventWaitLoadStarted = "wait-load-started"
	// EventTargetCIFailed notifies that target branch CI failed.
	EventTargetCIFailed = "target-ci-failed"
	// EventTargetCIRecovered notifies that target branch CI recovered.
	EventTargetCIRecovered = "target-ci-recovered"
	// EventSegmentFailed notifies that a merge segment failed checks.
	EventSegmentFailed = "segment-failed"
	// EventSegmentVoided notifies that a merge segment was voided.
	EventSegmentVoided = "segment-voided"
	// EventSegmentBlocked notifies that a merge segment was blocked.
	EventSegmentBlocked = "segment-blocked"
	// EventTargetBreakageOpened notifies that target branch breakage opened.
	EventTargetBreakageOpened = "target-breakage-opened"
	// EventTargetBreakageClosed notifies that target branch breakage closed.
	EventTargetBreakageClosed = "target-breakage-closed"
	// EventTargetPaused notifies that a target was paused.
	EventTargetPaused = "target-paused"
	// EventTargetResumed notifies that a target was resumed.
	EventTargetResumed = "target-resumed"
	// EventTargetChangedExternally notifies that a target changed outside the
	// merge train.
	EventTargetChangedExternally = "target-changed-externally"
	// EventTargetMissing notifies that a target branch no longer exists.
	EventTargetMissing = "target-missing"
	// EventTargetCapacityAvailable notifies that a target has free capacity.
	EventTargetCapacityAvailable = "target-capacity-available"
	// EventSubmitWindowGranted notifies that a queued session was granted a
	// submit window.
	EventSubmitWindowGranted = "submit-window-granted"
	// EventAnomaly notifies about reconcile anomalies.
	EventAnomaly = "anomaly"
)
