// The display names of anomaly kinds.

/**
 * English message keys of anomaly kind names, by kind code. A code missing
 * here is unknown to the pages and has no message key.
 */
export const ANOMALY_KIND_NAMES = Object.freeze({
  "issue-unrecorded": "issue not recorded",
  "issue-closed-early": "issue closed early",
  "issue-left-open": "issue left open",
  "issue-reopened": "issue reopened",
  "issue-state-mismatch": "issue state mismatch",
  "ref-unrecorded": "branch or PR not recorded",
  "ref-left-behind": "branch or PR still exists",
  "commits-after-submit": "new commits after submission",
  "branch-missing": "branch missing",
  "landed-commit-missing": "landed commit not on target branch",
  "target-commit-unrecorded": "unrecorded commit on target branch",
  "dependency-never-met": "dependency can never be met",
  "unit-start-dependency-gap": "unit start blocked by all work items",
  "unit-work-items-open": "unit submitted with unfinished work items",
  "parallelism-imbalance": "low parallel throughput",
  "shared-idle-prerequisite": "units waiting on idle prerequisite",
  "task-closeout-gate": "units waiting on task closeout",
  overdue: "overdue",
  "previous-mismatch": "previous event mismatch",
  "commit-mismatch": "commit mismatch",
  "approval-content-changed": "approval content changed",
  "condition-unmet": "condition not met",
  "content-incorrect": "reported content incorrect",
  "over-limit": "unit over the size limit",
  "origin-conflict": "introduced-by conflicts with code trace",
  "origin-unrecorded": "bug-fix unit has no introduced-by record",
  "origin-unknown": "bug-fix unit submitted with unknown introduced-by",
  "external-unreadable": "cannot read external system",
  "rules-invalid": "invalid rules file",
  "notification-shelved": "notification changes shelved",
  "wait-conflict-ended": "waiting for a conflicting item that has ended",
  "wait-load-idle": "waiting for machine load while the machine is idle",
  "wait-overdue": "waiting longer than the time limit",
  "long-dependency-chain": "long start-dependency chain",
  "size-drift": "unit size drifted from plan",
});
