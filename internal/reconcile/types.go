package reconcile

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

// AnomalyID identifies an anomaly. Zero means no anomaly.
type AnomalyID int64

// Kind identifies the kind of an anomaly.
type Kind string

// Anomaly kinds.
const (
	// KindIssueUnrecorded is an open issue with no recorded item.
	KindIssueUnrecorded Kind = "issue-unrecorded"
	// KindIssueClosedEarly is a closed issue whose item has not ended.
	KindIssueClosedEarly Kind = "issue-closed-early"
	// KindIssueLeftOpen is an open issue whose item has ended, except for
	// issue-reopened anomalies.
	KindIssueLeftOpen Kind = "issue-left-open"
	// KindRefUnrecorded is a branch, worktree or pull request whose branch is
	// not the target branch and not registered by a started or boarded event.
	KindRefUnrecorded Kind = "ref-unrecorded"
	// KindRefLeftBehind is a unit whose unused registered branch still exists
	// as a branch, worktree or open pull request.
	KindRefLeftBehind Kind = "ref-left-behind"
	// KindCommitsAfterSubmit is a submitted or approved unit whose working
	// branch has commits after submission or approval.
	KindCommitsAfterSubmit Kind = "commits-after-submit"
	// KindBranchMissing is a work branch recorded by an unfinished item that
	// is absent from the remote and all clones.
	KindBranchMissing Kind = "branch-missing"
	// KindLandedCommitMissing is a landed unit's recorded commit absent from the
	// target branch.
	KindLandedCommitMissing Kind = "landed-commit-missing"
	// KindIssueStateMismatch is an unfinished item's open issue whose status
	// labels do not match the rules.
	KindIssueStateMismatch Kind = "issue-state-mismatch"
	// KindIssueReopened is an ended item whose issue is open and was reopened
	// after the reference time; for landed and completed units and completed
	// tasks the reference time is earlier than the item's end.
	KindIssueReopened Kind = "issue-reopened"
	// KindTargetCommitUnrecorded is a commit that entered the target branch
	// after registration without belonging to a registered segment or
	// session-recorded landing.
	KindTargetCommitUnrecorded Kind = "target-commit-unrecorded"

	// KindDependencyNeverMet is a dependency of an unfinished item that can
	// never be met.
	KindDependencyNeverMet Kind = "dependency-never-met"
	// KindUnitStartDependencyGap is a dispatched or returned unit, or a started
	// unit with no work item started in its current lifecycle, whose active work
	// items are all blocked from starting.
	KindUnitStartDependencyGap Kind = "unit-start-dependency-gap"
	// KindUnitWorkItemsOpen is a submitted, approved, boarded, landed, completed
	// or withdrawn unit with a direct work item that is neither completed nor
	// withdrawn.
	KindUnitWorkItemsOpen Kind = "unit-work-items-open"
	// KindParallelismImbalance is a project with at least the configured number
	// of ready units idle for the configured age while at most the configured
	// number of units are in flight.
	KindParallelismImbalance Kind = "parallelism-imbalance"
	// KindSharedIdlePrerequisite is a prerequisite item with no work in progress
	// that blocks at least the configured number of unfinished waiting units for
	// the configured age.
	KindSharedIdlePrerequisite Kind = "shared-idle-prerequisite"
	// KindTaskCloseoutGate is an unfinished task whose direct units have all
	// ended while at least the configured number of unfinished units wait only
	// for the task to complete.
	KindTaskCloseoutGate Kind = "task-closeout-gate"
	// KindLongDependencyChain is a project whose longest chain of unfinished
	// units joined by unmet unit start dependencies exceeds the configured
	// number of units.
	KindLongDependencyChain Kind = "long-dependency-chain"
	// KindSizeDrift is an unfinished unit whose submitted change exceeds the
	// plan anchored by its latest dispatch or replan.
	KindSizeDrift Kind = "size-drift"
	// KindOverdue is an expected event that did not happen within its time
	// limit.
	KindOverdue Kind = "overdue"
	// KindPreviousMismatch is an event whose previous event is not allowed.
	KindPreviousMismatch Kind = "previous-mismatch"
	// KindCommitMismatch is an event whose commit does not match its previous
	// event's commit under a same-commit rule, including a missing commit.
	KindCommitMismatch Kind = "commit-mismatch"
	// KindApprovalContentChanged is a boarded unit whose merge segment has different
	// tree-delta content from its latest anchor event under a same-change rule.
	KindApprovalContentChanged Kind = "approval-content-changed"
	// KindConditionUnmet is an event whose required condition did not hold when
	// it was recorded and still does not hold now.
	KindConditionUnmet Kind = "condition-unmet"
	// KindContentIncorrect is an event whose reported content is missing or
	// contradicts the ledger or git.
	KindContentIncorrect Kind = "content-incorrect"
	// KindOverLimit is an unfinished unit whose planned or submitted size
	// exceeds a configured limit.
	KindOverLimit Kind = "over-limit"
	// KindWaitConflictEnded is a conflict wait whose waited item has ended.
	KindWaitConflictEnded Kind = "wait-conflict-ended"
	// KindWaitLoadIdle is a load wait open while no unit or work item is in
	// progress.
	KindWaitLoadIdle Kind = "wait-load-idle"
	// KindWaitOverdue is an open wait that exceeded the time limit for its kind.
	KindWaitOverdue Kind = "wait-overdue"
	// KindExternalUnreadable is an external source that cannot be read.
	KindExternalUnreadable Kind = "external-unreadable"
	// KindRulesInvalid is a project with an invalid rules file.
	KindRulesInvalid Kind = "rules-invalid"
	// KindNotificationShelved is a project with notification changes shelved by
	// the notify module's handler.
	KindNotificationShelved Kind = "notification-shelved"
	// KindOriginConflict is a bug-fix unit whose recorded introduced-by units
	// conflict with the units of its current code trace.
	KindOriginConflict Kind = "origin-conflict"
	// KindOriginUnrecorded is a bug-fix unit with no recorded introduced-by.
	KindOriginUnrecorded Kind = "origin-unrecorded"
	// KindOriginUnknown is a bug-fix unit submitted while its introduced-by is
	// unknown.
	KindOriginUnknown Kind = "origin-unknown"
)

// Anomaly is an anomaly found by a reconciliation check.
type Anomaly struct {
	ID         AnomalyID           // anomaly ID.
	Project    external.ProjectID  // project the anomaly belongs to.
	Kind       Kind                // anomaly kind.
	Item       *ledger.ItemID      // nil when the anomaly is not about an item.
	Text       string              // facts only; no session names.
	Since      time.Time           // first time the mismatch was observed.
	Recipients []session.SessionID // derived at read time from the affected item's current owner and assignee, or all item owners in the project for project-wide kinds; a retired session is replaced by the session now carrying its work, or left out when none does.
}

// AnomalyRecord is a raised anomaly recorded in history.
type AnomalyRecord struct {
	ID              AnomalyID           // anomaly ID.
	Kind            Kind                // anomaly kind.
	Item            *ledger.ItemID      // nil when the anomaly is not about an item.
	Text            string              // facts only; no session names.
	Recipients      []session.SessionID // recipients when the anomaly was raised.
	RaisedAt        time.Time           // when the anomaly was raised.
	DismissedAt     time.Time           // zero when not dismissed.
	ClearedAt       time.Time           // zero when not cleared.
	DismissReason   string              // dismissal reason; empty when not dismissed.
	DismissDecision ledger.DecisionID   // decision that dismissed the anomaly; zero when none.
}

// OriginConflict is a raised, uncleared origin-conflict anomaly of a unit.
type OriginConflict struct {
	Anomaly        AnomalyID // anomaly ID.
	DismissedAt    time.Time // zero when not dismissed with a reason.
	Reason         string    // dismissal reason; empty when not dismissed.
	DismissedBasis string    // basis at dismissal with dismissed_basis decoded; empty when not dismissed.
}

// Quality summarizes reported-content quality recorded at or after a time.
type Quality struct {
	Required   int // checks that should have passed.
	Missing    int // required content still missing.
	Mismatched int // reported content still inconsistent.
	Corrected  int // corrections recorded in the window.
}

// ContentQualityRulesVersioner is implemented by the reconcile service so a
// caller rechecking one read snapshot can compare the rules part of the
// content quality fingerprint without repeating its ledger queries.
type ContentQualityRulesVersioner interface {
	ContentQualityRulesVersion() string
}

// Service is the in-process interface of the reconcile module.
type Service interface {
	// Current returns the current anomalies ordered by Since, earliest first.
	// When item is non-nil it returns only that item's anomalies and ignores
	// projects; when item is nil it returns all anomalies of projects, or none
	// when projects is empty. Recipients are redirected through
	// session.CurrentOf in tx, and its error is returned.
	Current(tx *gorm.DB, projects []external.ProjectID, item *ledger.ItemID) ([]Anomaly, error)
	// ContentQuality returns the quality figures for events recorded at or after since and after the content baseline.
	ContentQuality(tx *gorm.DB, project external.ProjectID, since time.Time) (Quality, error)
	// History returns anomalies raised or still present in [from, to), ordered
	// by RaisedAt then ID.
	History(tx *gorm.DB, project external.ProjectID, from, to time.Time) ([]AnomalyRecord, error)
	// Gaps returns stored service outages overlapping [from, to), ordered by
	// start then ID.
	Gaps(tx *gorm.DB, from, to time.Time) ([]ledger.Span, error)
	// OriginConflicts returns the raised origin-conflict anomalies of items that
	// have not cleared, indexed by item, including dismissed ones. Duplicate and
	// zero item IDs are ignored; items without such an anomaly are absent.
	OriginConflicts(tx *gorm.DB, items []ledger.ItemID) (map[ledger.ItemID]OriginConflict, error)
	// ContentQualityFingerprint returns a value that changes whenever the
	// ContentQuality results for the given projects and since can change. It
	// covers the ledger sequence, content baseline, active rules snapshot, the
	// earliest candidate event in the window across projects, and each
	// project's corrections and ready change sizes after the baseline, without
	// computing findings. It skips change sizes when the window has no
	// candidate event and returns errors from its ledger queries.
	ContentQualityFingerprint(tx *gorm.DB, projects []external.ProjectID, since time.Time) (string, error)
	// Closed returns the IDs among ids whose anomaly is cleared or dismissed,
	// in ascending order. IDs absent from the list are not returned. It reads
	// in the caller's transaction without writing.
	Closed(tx *gorm.DB, ids []int64) ([]int64, error)
}
