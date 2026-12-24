import { formatLocalTime, parseRfc3339 } from "/shared/time.js";
import {
  barChart,
  comparisonBars,
  dataTable,
  formatCompactCount,
  formatExactCount,
  formatShare,
  rankingBars,
  trend,
} from "/trend.js";

export { formatLocalTime };

const KIND_NAMES = {
  task: "Task",
  unit: "Unit",
  "work-item": "Work item",
};

const ANOMALY_KIND_NAMES = {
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
  "wait-conflict-ended": "waiting for a conflicting item that has ended",
  "wait-load-idle": "waiting for machine load with nothing in progress",
  "wait-overdue": "waiting longer than the time limit",
};

const ANOMALY_KIND_ACTIONS = {
  "issue-unrecorded": {
    next: "Record the issue as a task, or have the architect confirm it is not work.",
    close: "The issue is recorded or has a recorded item.",
  },
  "issue-closed-early": {
    next: "Reopen the issue or complete the recorded item.",
    close: "The issue matches the item state.",
  },
  "issue-left-open": {
    next: "Close the issue or record the next allowed step.",
    close: "The issue is closed or the item continues.",
  },
  "issue-state-mismatch": {
    next: "Update the issue status labels to match the ledger.",
    close: "Issue labels match the recorded status.",
  },
  "issue-reopened": {
    next: "Record the reopened work or close the issue.",
    close: "The reopened issue is recorded or closed.",
  },
  "ref-unrecorded": {
    next: "Record the branch, worktree or pull request, or delete it.",
    close: "The ref is recorded by a started or boarded event.",
  },
  "ref-left-behind": {
    next: "Delete the unused branch, worktree or pull request.",
    close: "The leftover ref no longer exists.",
  },
  "commits-after-submit": {
    next: "Stop adding commits and resubmit, or restore the submitted commit.",
    close: "The branch tip matches the submitted or approved commit.",
  },
  "branch-missing": {
    next: "Restore the work branch or correct the recorded branch.",
    close: "The recorded branch exists again.",
  },
  "landed-commit-missing": {
    next: "Restore the landed commit on the target branch or correct the record.",
    close: "The landed commit is on the target branch.",
  },
  "target-commit-unrecorded": {
    next: "Attribute the target commit to a registered segment or record its landing.",
    close: "The commit belongs to a recorded segment or landing.",
  },
  "dependency-never-met": {
    next: "Drop or fix the dependency.",
    close: "The dependency can be met or is removed.",
  },
  overdue: {
    next: "Complete the expected event or report the blocker.",
    close: "The expected event is recorded or the item ends.",
  },
  "previous-mismatch": {
    next: "Correct the event order or record the missing previous event.",
    close: "The event follows an allowed previous event.",
  },
  "commit-mismatch": {
    next: "Align the recorded commit with the previous event.",
    close: "The commit matches under the same-commit rule.",
  },
  "approval-content-changed": {
    next: "Re-approve the changed segment or restore the approved tree.",
    close: "The boarded segment matches the approved tree.",
  },
  "condition-unmet": {
    next: "Meet the condition or withdraw the event.",
    close: "The condition holds at the recorded event.",
  },
  "content-incorrect": {
    next: "Correct or complete the reported content.",
    close: "The reported content matches the ledger.",
  },
  "over-limit": {
    next: "Split the unit or explain why the split is not needed.",
    close: "The unit fits the size limit or its explanation is recorded.",
  },
  "wait-conflict-ended": {
    next: "Resolve or end the conflict wait.",
    close: "The wait ends or the waited item is no longer conflicting.",
  },
  "wait-load-idle": {
    next: "Start a unit or end the load wait.",
    close: "A unit is in progress or the wait ends.",
  },
  "wait-overdue": {
    next: "Answer or end the wait, or explain the delay.",
    close: "The wait ends.",
  },
  "external-unreadable": {
    next: "Restore external access or check credentials.",
    close: "The external source becomes readable.",
  },
  "rules-invalid": {
    next: "Fix the project rules file.",
    close: "The rules file parses and validates.",
  },
  "origin-conflict": {
    next: "Record the correct introduced-by units or explain the conflict.",
    close: "The recorded origin matches the code trace.",
  },
  "origin-unrecorded": {
    next: "Record which units introduced the bug.",
    close: "The bug-fix unit has a recorded introduced-by.",
  },
  "origin-unknown": {
    next: "Determine the introduced-by before submitting.",
    close: "The introduced-by is recorded or resolved.",
  },
};

const ANOMALY_NOTE =
  "These anomalies are handled by agent sessions, not by you. Unassigned anomalies wait for a session to pick them up.";
const ANOMALY_NEXT_FALLBACK = "Have the responsible session inspect the anomaly.";
const ANOMALY_CLOSE_FALLBACK = "The anomaly clears or is dismissed with a reason.";
const ANOMALY_UNASSIGNED_NEXT = "Assign an owner or assignee session to handle it.";
const ANOMALY_IMPROVEMENT_FALLBACK = "No repeated dismissal signal.";
const HOUR_MS = 60 * 60 * 1000;
const DAY_MS = 24 * HOUR_MS;

const DECISION_FILTERS = [
  { key: "all", label: "All" },
  { key: "user", label: "User" },
  { key: "agent", label: "Agent" },
  { key: "anomaly_dismissal", label: "Anomaly dismissals" },
];
const DECISION_FILTER_KEYS = new Set(DECISION_FILTERS.map((entry) => entry.key));
const DECISION_CATEGORY_LABELS = {
  user: "User decision",
  agent: "Agent decision",
  anomaly_dismissal: "Anomaly dismissal",
};

const SECTOR_QUERY = "main section";

const STATUS_COLUMNS = {
  Dispatched: { key: "queued", label: "Queued", rank: 0 },
  Reopened: { key: "queued", label: "Queued", rank: 1 },
  Created: { key: "queued", label: "Queued", rank: 2 },
  Returned: { key: "in-progress", label: "In progress", rank: 3 },
  "In progress": { key: "in-progress", label: "In progress", rank: 4 },
  Submitted: { key: "in-review", label: "In review", rank: 5 },
  Boarded: { key: "ready-to-land", label: "Ready to land", rank: 6 },
  Unboarded: { key: "ready-to-land", label: "Ready to land", rank: 7 },
  Approved: { key: "ready-to-land", label: "Ready to land", rank: 8 },
  Landed: { key: "done", label: "Done, last 7 days", rank: 9 },
  Completed: { key: "done", label: "Done, last 7 days", rank: 10 },
  Withdrawn: { key: "done", label: "Done, last 7 days", rank: 11 },
};

const OTHER_COLUMN = { key: "other", label: "Other", rank: 100 };

const TASK_COLUMN_KEYS = [
  "done",
  "ready-to-land",
  "in-review",
  "in-progress",
  "queued",
  "other",
];

const TASK_COLUMN_LABELS = {
  queued: "Queued",
  "in-progress": "In progress",
  "in-review": "In review",
  "ready-to-land": "Ready to land",
  done: "Done",
  other: "Other",
};

const REPO_NAME_RE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const ISSUE_REF_RE = /^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#([1-9]\d*)$/;

/**
 * Renders the dashboard data into the seven homepage sections, keeping open
 * details, keyboard focus and scroll position. Returns a promise for callers
 * that await it.
 */
const sectionSignatures = new Map();
let overviewSignature = null;

export function render(data, project) {
  const root = data !== null && typeof data === "object" && !Array.isArray(data) ? data : {};
  const nowParsed = parseRfc3339(root.now);
  const openDetails = collectOpenDetails();
  const openUnitColumns = collectOpenUnitColumns();
  const openUnitCards = collectOpenUnitCards();
  const decisionFilter = collectDecisionFilter();
  const focusKey = captureFocusKey();
  const scrollX = window.scrollX;
  const scrollY = window.scrollY;
  const internalScroll = collectInternalScroll();

  const staged = [];
  for (const spec of sectionSpecs(root, nowParsed, project, decisionFilter)) {
    const section = document.getElementById(spec.id);
    if (!section) {
      continue;
    }
    const signature = stableSignature(spec.signature());
    if (sectionSignatures.get(spec.id) === signature) {
      continue;
    }
    const candidate = makeElement("div", "section-content");
    const result = spec.fill(candidate);
    dedupeKeys(candidate, "focusKey");
    dedupeKeys(candidate, "renderKey");
    staged.push({ ...spec, section, signature, candidate, result });
  }
  updateOverview(root, nowParsed, project);
  for (const entry of staged) {
    patchChildren(sectionBody(entry.section), entry.candidate);
    if (entry.count) {
      updateSectionCount(entry.section, entry.result);
    }
    sectionSignatures.set(entry.id, entry.signature);
  }

  applySectionToggleFocusKeys();
  restoreOpenDetails(openDetails);
  restoreOpenUnitColumns(openUnitColumns);
  restoreOpenUnitCards(openUnitCards);
  restoreInternalScroll(internalScroll);
  restoreFocus(focusKey);
  restoreScroll(scrollX, scrollY);
  return Promise.resolve();
}

function sectionSpecs(root, nowParsed, project, decisionFilter) {
  return [
    {
      id: "needs",
      count: true,
      signature: () => needsSignature(root, nowParsed, project),
      fill: (body) => renderNeeds(body, root, nowParsed, project),
    },
    {
      id: "anomalies",
      count: true,
      signature: () => anomaliesSignature(root, nowParsed, project),
      fill: (body) => renderAnomalies(body, root, nowParsed, project),
    },
    {
      id: "tasks",
      count: true,
      signature: () => tasksSignature(root, nowParsed, project),
      fill: (body) => renderTasks(body, root, nowParsed, project),
    },
    {
      id: "units",
      count: false,
      signature: () => unitsSignature(root, nowParsed, project),
      fill: (body) => renderUnits(body, root, nowParsed, project),
    },
    {
      id: "sessions",
      count: false,
      signature: () => sessionsSignature(root, nowParsed, project),
      fill: (body) => renderSessions(body, root, nowParsed, project),
    },
    {
      id: "decisions",
      count: true,
      signature: () => decisionsSignature(root, project, decisionFilter),
      fill: (body) => renderDecisions(body, root, project, decisionFilter),
    },
    {
      id: "stats",
      count: false,
      signature: () => statsSignature(root, project),
      fill: (body) => renderStats(body, root, project),
    },
  ];
}

function updateOverview(data, nowParsed, project) {
  const nav = document.getElementById("overview");
  if (!nav) {
    return;
  }
  const container = nav.querySelector("[data-overview-items]");
  if (!container) {
    return;
  }
  const items = overviewItems(data, nowParsed, project);
  const signature = stableSignature(items);
  if (overviewSignature === signature) {
    return;
  }
  if (items.length === 0) {
    container.replaceChildren();
    nav.hidden = true;
  } else {
    container.replaceChildren(...items.map(overviewItemNode));
    nav.hidden = false;
  }
  overviewSignature = signature;
}

function overviewItems(data, nowParsed, project) {
  const items = [];
  const add = (key, label, count, target) => {
    items.push({ key, label, count, target });
  };
  if (Array.isArray(data.waiting)) {
    add("needs", "Needs you", validItems(data.waiting).filter((entry) => matchesProject(entry, project)).length, "needs");
  }
  if (Array.isArray(data.anomalies)) {
    add(
      "anomalies",
      "Active anomalies",
      validItems(data.anomalies).filter((entry) => matchesProject(entry, project)).length,
      "anomalies",
    );
  }
  const active = objectItem(data.active);
  if (active !== null && Array.isArray(active.tasks)) {
    const tasks = validItems(active.tasks).filter((task) => matchesProject(task, project));
    add("open-tasks", "Open tasks", tasks.length, "tasks");
  }
  if (active !== null && Array.isArray(active.tasks) && Array.isArray(active.units)) {
    const records = activeUnitRecords(active).filter((record) =>
      matchesProject({ project: unitRecordProject(record) }, project),
    );
    const blockedCounts = records.map((record) => validItems(record.entry.blocked).length > 0);
    const usualRecords = records.filter(
      (record, index) => !blockedCounts[index] && positiveSeconds(record.entry.usual_seconds),
    );
    add("open-units", "Open units", records.length, "units");
    add(
      "in-progress",
      "In progress",
      records.filter((record) => boardColumn(recordStatus(record)).key === "in-progress").length,
      "units",
    );
    add("returned", "Returned", records.filter((record) => recordStatus(record) === "Returned").length, "units");
    add(
      "waiting",
      "Waiting",
      records.filter((record) => validItems(record.entry.waits).length > 0).length,
      "units",
    );
    add("blocked", "Blocked", blockedCounts.filter(Boolean).length, "units");
    if (usualRecords.length > 0) {
      add(
        "unusually-long",
        "Unusually long",
        usualRecords.filter((record) => unusuallyLong(record.entry, nowParsed)).length,
        "units",
      );
    }
  }
  if (Array.isArray(data.decisions)) {
    add(
      "decisions-changed",
      "Decisions changed",
      validItems(data.decisions).filter(
        (entry) => matchesProject(entry, project) && textOf(entry.corrected_at) !== "",
      ).length,
      "decisions",
    );
  }
  if (Array.isArray(data.sessions)) {
    add(
      "sessions-flagged",
      "Sessions flagged",
      validItems(data.sessions).filter((session) => sessionNeedsAttention(session, project)).length,
      "sessions",
    );
  }
  return items;
}

function overviewItemNode(item) {
  const link = makeElement("a", "overview-item");
  link.setAttribute("href", `#${item.target}`);
  setData(link, "overviewTarget", item.target);
  setData(link, "overviewKey", item.key);
  link.dataset.focusKey = `overview:${item.key}`;
  link.setAttribute("aria-label", `${item.label}: ${item.count}`);
  const label = makeElement("span", "overview-label", item.label);
  const count = makeElement("span", "overview-count", String(item.count));
  link.append(label, document.createTextNode(" "), count);
  return link;
}

function positiveSeconds(value) {
  const seconds = numericOrNull(value);
  return seconds !== null && seconds > 0;
}

function unusuallyLong(entry, nowParsed) {
  if (validItems(entry.blocked).length > 0) {
    return false;
  }
  const usualSeconds = numericOrNull(entry.usual_seconds);
  if (usualSeconds === null || usualSeconds <= 0) {
    return false;
  }
  const elapsed = elapsedSeconds(nowParsed, entry.status_at);
  if (elapsed === null) {
    return false;
  }
  return elapsed >= 5 * usualSeconds;
}

function sessionNeedsAttention(session, selectedProject) {
  if (session.no_telemetry_received === true) {
    return true;
  }
  if (validItems(session.waits).length > 0) {
    return true;
  }
  const units = validItems(session.owner_units)
    .concat(validItems(session.assignee_units))
    .filter((entry) => matchesProject(entry, selectedProject));
  return units.some((entry) => {
    const item = objectItem(entry.item);
    return item !== null && typeof item.status === "string" && WARN_STATUSES.has(item.status);
  });
}

/**
 * Maps an item status to its home board column with a canonical key, visible
 * label and display rank. Unknown statuses map to Other rather than Queued.
 */
export function boardColumn(status) {
  if (typeof status === "string" && Object.prototype.hasOwnProperty.call(STATUS_COLUMNS, status)) {
    const column = STATUS_COLUMNS[status];
    return { key: column.key, label: column.label, rank: column.rank };
  }
  return { key: OTHER_COLUMN.key, label: OTHER_COLUMN.label, rank: OTHER_COLUMN.rank };
}

/**
 * Returns the GitHub issue URL for an item with a repo#number issue
 * reference, or null when the item or project is missing or malformed.
 */
export function issueHref(project, item) {
  const projectName = typeof project === "string" ? project.trim() : "";
  if (!REPO_NAME_RE.test(projectName)) {
    return null;
  }
  if (item === null || typeof item !== "object" || Array.isArray(item)) {
    return null;
  }
  const issue = typeof item.issue === "string" ? item.issue.trim() : "";
  const match = ISSUE_REF_RE.exec(issue);
  if (match === null) {
    return null;
  }
  return `https://github.com/${match[1]}/issues/${match[2]}`;
}

function renderNeeds(body, data, nowParsed, project) {
  const waiting = validItems(data.waiting).filter((entry) => matchesProject(entry, project));
  if (waiting.length === 0) {
    appendEmpty(body, "Nothing is waiting for you.");
    return 0;
  }
  for (const entry of waiting) {
    body.append(waitingCard(entry, nowParsed, project));
  }
  return waiting.length;
}

function renderAnomalies(body, data, nowParsed, project) {
  body.append(makeElement("p", "anomalies-note", ANOMALY_NOTE));
  const shelved = shelvedChangesView(data);
  if (shelved.length > 0) {
    body.append(shelvedChangesNode(shelved));
  }
  const anomalies = validItems(data.anomalies).filter((entry) => matchesProject(entry, project));
  const summary = anomalySummaryView(data.anomaly_summary);
  if (summary !== null && (anomalies.length > 0 || anomalySummaryNonZero(summary))) {
    body.append(anomalySummaryNode(summary));
  }
  if (anomalies.length === 0) {
    appendEmpty(body, "No anomalies.");
    return anomalySectionCount(summary, anomalies);
  }
  const sessions = validItems(data.sessions);
  const groups = buildAnomalyGroups(anomalies);
  for (const group of groups) {
    body.append(anomalyGroupNode(group, nowParsed, sessions, summary, project));
  }
  return anomalySectionCount(summary, anomalies);
}

function shelvedChangesView(data) {
  const changes = [];
  for (const entry of validItems(data.shelved_changes)) {
    const source = textOf(entry.source);
    const sequence = numericOrNull(entry.sequence);
    const failures = numericOrNull(entry.failures);
    if (source === "" || sequence === null || failures === null) {
      continue;
    }
    changes.push({
      source,
      sequence,
      failures,
      lastError: textOf(entry.last_error),
      firstFailedAt: entry.first_failed_at,
      lastFailedAt: entry.last_failed_at,
    });
  }
  return changes;
}

function shelvedChangesNode(changes) {
  const section = makeElement("div", "shelved-changes");
  const list = makeElement("ul", "shelved-change-list");
  for (const change of changes) {
    const item = makeElement("li", "shelved-change");
    item.dataset.key = `shelved:${change.source}:${change.sequence}`;
    item.append(
      makeElement("span", "shelved-source", change.source),
      document.createTextNode(" "),
      makeElement("span", "shelved-sequence", `Sequence: ${change.sequence}`),
      document.createTextNode(" "),
      makeElement("span", "shelved-failures", `Failures: ${change.failures}`),
      document.createTextNode(" "),
      makeElement(
        "span",
        "shelved-last-error multiline",
        `Last error: ${fallbackText(change.lastError, "None")}`,
      ),
      document.createTextNode(" "),
      makeElement(
        "span",
        "shelved-first-failed",
        `First failed: ${formatLocalTime(change.firstFailedAt, "Time unknown")}`,
      ),
      document.createTextNode(" "),
      makeElement(
        "span",
        "shelved-last-failed",
        `Last failed: ${formatLocalTime(change.lastFailedAt, "Time unknown")}`,
      ),
    );
    list.append(item);
  }
  section.append(
    makeElement(
      "h3",
      "shelved-changes-title",
      `Shelved notification changes without a project (${changes.length})`,
    ),
    list,
  );
  return section;
}

function anomalyKindLabel(kind) {
  const text = textOf(kind);
  return ANOMALY_KIND_NAMES[text] || fallbackText(text, "Anomaly");
}

function anomalySummaryView(value) {
  const summary = objectItem(value);
  if (summary === null) {
    return null;
  }
  const active = numericOrNull(summary.active);
  const windows = objectItem(summary.windows);
  if (active === null || windows === null) {
    return null;
  }
  const days7 = anomalyWindowView(windows["7d"]);
  const days30 = anomalyWindowView(windows["30d"]);
  if (days7 === null || days30 === null) {
    return null;
  }
  if (!Array.isArray(summary.improvement_signals) || !Array.isArray(summary.active_details)) {
    return null;
  }
  const improvementSignals = [];
  for (const entry of validItems(summary.improvement_signals)) {
    const reason = textOf(entry.reason);
    const dismissed = numericOrNull(entry.dismissed);
    if (reason === "" || dismissed === null) {
      continue;
    }
    improvementSignals.push({ reason, dismissed, kinds: anomalyKindList(entry.kinds) });
  }
  const activeDetails = new Map();
  for (const entry of validItems(summary.active_details)) {
    const id = textOf(entry.id);
    if (id === "") {
      continue;
    }
    activeDetails.set(id, {
      recurrence: nonNegativeCount(entry.recurrence),
      relatedDismissReason: textOf(entry.related_dismiss_reason),
      relatedDismissCount: nonNegativeCount(entry.related_dismiss_count),
      improvementReason: textOf(entry.improvement_reason),
      improvementDismissed: nonNegativeCount(entry.improvement_dismissed),
    });
  }
  return {
    active,
    windows: { "7d": days7, "30d": days30 },
    improvementSignals,
    activeDetails,
  };
}

function anomalyWindowView(value) {
  const window = objectItem(value);
  if (window === null) {
    return null;
  }
  const raised = numericOrNull(window.raised);
  const cleared = numericOrNull(window.cleared);
  const dismissed = numericOrNull(window.dismissed);
  const recurring = numericOrNull(window.recurring);
  if (raised === null || cleared === null || dismissed === null || recurring === null) {
    return null;
  }
  if (!Array.isArray(window.by_kind) || !Array.isArray(window.top_dismiss_reasons)) {
    return null;
  }
  const byKind = [];
  for (const entry of validItems(window.by_kind)) {
    const kind = textOf(entry.kind);
    if (kind === "") {
      continue;
    }
    byKind.push({
      kind,
      raised: nonNegativeCount(entry.raised),
      cleared: nonNegativeCount(entry.cleared),
      dismissed: nonNegativeCount(entry.dismissed),
      recurring: nonNegativeCount(entry.recurring),
    });
  }
  const topDismissReasons = [];
  for (const entry of validItems(window.top_dismiss_reasons)) {
    const reason = textOf(entry.reason);
    if (reason === "") {
      continue;
    }
    topDismissReasons.push({ reason, dismissed: nonNegativeCount(entry.dismissed) });
  }
  return { raised, cleared, dismissed, recurring, byKind, topDismissReasons };
}

function anomalyKindList(value) {
  return asArray(value)
    .map((entry) => textOf(entry))
    .filter((entry) => entry !== "");
}

function nonNegativeCount(value) {
  const number = numericOrNull(value);
  return number === null || number < 0 ? 0 : number;
}

function anomalySummaryNonZero(summary) {
  const windows = [summary.windows["7d"], summary.windows["30d"]];
  if (summary.active > 0) {
    return true;
  }
  if (
    windows.some(
      (window) => window.raised > 0 || window.cleared > 0 || window.dismissed > 0 || window.recurring > 0,
    )
  ) {
    return true;
  }
  return summary.improvementSignals.length > 0 || summary.activeDetails.size > 0;
}

function anomalySectionCount(summary, anomalies) {
  if (summary === null) {
    return anomalies.length;
  }
  const days7 = summary.windows["7d"];
  if (
    summary.active === 0 &&
    days7.raised === 0 &&
    days7.cleared === 0 &&
    days7.dismissed === 0 &&
    days7.recurring === 0
  ) {
    return "(0)";
  }
  const parts = [`active ${summary.active}`];
  if (days7.cleared + days7.dismissed > 0) {
    parts.push(`7d cleared ${days7.cleared}, dismissed ${days7.dismissed}`);
  }
  if (days7.raised > 0 && days7.byKind.length > 0) {
    const main = mainRaisedAnomalyKind(days7.byKind);
    if (main !== null) {
      parts.push(`main ${anomalyKindLabel(main)}`);
    }
  }
  return `(${parts.join(" · ")})`;
}

function mainRaisedAnomalyKind(byKind) {
  let best = null;
  for (const entry of byKind) {
    if (
      best === null ||
      entry.raised > best.raised ||
      (entry.raised === best.raised && compareText(entry.kind, best.kind) < 0)
    ) {
      best = entry;
    }
  }
  return best === null ? null : best.kind;
}

function anomalySummaryNode(summary) {
  const node = makeElement("section", "anomaly-summary");
  node.dataset.renderKey = "anomaly-summary";
  node.append(makeElement("h3", "anomaly-summary-title", "Convergence"));
  node.append(anomalyWindowNode("7d", "Last 7 days", summary.windows["7d"]));
  node.append(anomalyWindowNode("30d", "Last 30 days", summary.windows["30d"]));
  const signalsBlock = makeElement("div", "improvement-signals-block");
  signalsBlock.append(makeElement("h4", "", "Rule improvement signals"));
  const signals = makeElement("div", "improvement-signals");
  if (summary.improvementSignals.length === 0) {
    signals.append(makeElement("p", "improvement-none", ANOMALY_IMPROVEMENT_FALLBACK));
  } else {
    for (const signal of summary.improvementSignals) {
      const kinds = signal.kinds.map(anomalyKindLabel).join(", ");
      signals.append(
        makeElement(
          "p",
          "improvement-signal multiline",
          `Reason "${signal.reason}": ${signal.dismissed} dismissals (${kinds})`,
        ),
      );
    }
  }
  signalsBlock.append(signals);
  node.append(signalsBlock);
  return node;
}

function anomalyWindowNode(key, title, window) {
  const node = makeElement("section", "anomaly-window");
  node.dataset.window = key;
  node.append(makeElement("h4", "anomaly-window-title", title));
  const totals = makeElement("div", "window-totals");
  for (const [label, className, value] of [
    ["Raised", "window-raised", window.raised],
    ["Cleared", "window-cleared", window.cleared],
    ["Dismissed", "window-dismissed", window.dismissed],
    ["Recurring", "window-recurring", window.recurring],
  ]) {
    const stat = makeElement("span", "window-stat");
    stat.append(
      makeElement("span", "window-label", label),
      document.createTextNode(" "),
      makeElement("span", className, String(value)),
    );
    totals.append(stat);
  }
  node.append(totals);
  const kindList = makeElement("div", "anomaly-kind-list");
  if (window.byKind.length === 0) {
    kindList.append(makeElement("p", "kind-none", "None"));
  } else {
    for (const row of window.byKind) {
      const kindRow = makeElement("div", "kind-row");
      setData(kindRow, "kind", row.kind);
      kindRow.append(
        makeElement("span", "kind-name", anomalyKindLabel(row.kind)),
        document.createTextNode(" "),
        makeElement(
          "span",
          "kind-values",
          `Raised ${row.raised} · Cleared ${row.cleared} · Dismissed ${row.dismissed} · Recurring ${row.recurring}`,
        ),
      );
      kindList.append(kindRow);
    }
  }
  node.append(kindList);
  node.append(makeElement("h4", "", "Top dismiss reasons"));
  const reasons = makeElement("div", "top-reasons");
  if (window.topDismissReasons.length === 0) {
    reasons.append(makeElement("p", "top-reason-none", "None"));
  } else {
    for (const row of window.topDismissReasons) {
      reasons.append(makeElement("p", "top-reason multiline", `${row.reason} (${row.dismissed})`));
    }
  }
  node.append(reasons);
  return node;
}

function normalizedRecipients(entry) {
  return asArray(entry.recipients)
    .map((recipient) => textOf(recipient))
    .filter((recipient) => recipient !== "")
    .sort(compareText);
}

function buildAnomalyGroups(anomalies) {
  const groupsByKey = new Map();
  for (const entry of anomalies) {
    const project = textOf(entry.project);
    const kind = textOf(entry.kind);
    const recipients = normalizedRecipients(entry);
    const recipientKey = recipients.length > 0 ? recipients.join(",") : "unassigned";
    const key = `anomaly-group:${project}:${kind}:${recipientKey}`;
    let group = groupsByKey.get(key);
    if (!group) {
      group = { key, project, kind, recipients, recipientKey, entries: [] };
      groupsByKey.set(key, group);
    }
    group.entries.push(entry);
  }
  const groups = Array.from(groupsByKey.values());
  for (const group of groups) {
    group.cards = dedupeAnomalyCards(group);
    group.oldestMs = earliestSinceMs(group.entries);
  }
  groups.sort(compareAnomalyGroups);
  return groups;
}

function dedupeAnomalyCards(group) {
  const cardsByKey = new Map();
  for (const entry of group.entries) {
    const item = objectItem(entry.item);
    const itemID = item && textOf(item.id) !== "" ? textOf(item.id) : "none";
    const key = [
      group.project,
      group.kind,
      group.recipients.join(","),
      itemID,
      textOf(entry.text),
    ].join("\u0000");
    let card = cardsByKey.get(key);
    if (!card) {
      card = { entry, project: group.project, kind: group.kind, recipients: group.recipients, entries: [] };
      cardsByKey.set(key, card);
    }
    card.entries.push(entry);
  }
  const cards = Array.from(cardsByKey.values());
  for (const card of cards) {
    card.ids = card.entries.map((entry) => textOf(entry.id)).filter((id) => id !== "");
    card.ids.sort(compareAnomalyIDs);
    card.id = card.ids.length > 0 ? card.ids[0] : "";
    card.sinceMs = earliestSinceMs(card.entries);
    card.since = earliestSince(card.entries);
  }
  cards.sort(compareAnomalyCards);
  return cards;
}

function entrySinceMs(entry) {
  const parsed = parseRfc3339(entry.since);
  return parsed === null ? null : parsed.ms;
}

function earliestSinceMs(entries) {
  let earliest = null;
  for (const entry of entries) {
    const ms = entrySinceMs(entry);
    if (ms !== null && (earliest === null || ms < earliest)) {
      earliest = ms;
    }
  }
  return earliest;
}

function earliestSince(entries) {
  let earliestMs = null;
  let value = null;
  for (const entry of entries) {
    const ms = entrySinceMs(entry);
    if (ms !== null && (earliestMs === null || ms < earliestMs)) {
      earliestMs = ms;
      value = entry.since;
    }
  }
  if (earliestMs !== null) {
    return value;
  }
  return entries.length > 0 ? entries[0].since : null;
}

function compareAnomalyIDs(a, b) {
  const left = numericOrNull(a);
  const right = numericOrNull(b);
  if (left !== null && right !== null && left !== right) {
    return left - right;
  }
  return compareText(a, b);
}

function compareAnomalyCards(a, b) {
  if (a.sinceMs !== null && b.sinceMs !== null && a.sinceMs !== b.sinceMs) {
    return a.sinceMs - b.sinceMs;
  }
  if (a.sinceMs !== null && b.sinceMs === null) {
    return -1;
  }
  if (a.sinceMs === null && b.sinceMs !== null) {
    return 1;
  }
  return compareAnomalyIDs(a.id, b.id);
}

function compareAnomalyGroups(a, b) {
  if (a.oldestMs !== null && b.oldestMs !== null && a.oldestMs !== b.oldestMs) {
    return a.oldestMs - b.oldestMs;
  }
  if (a.oldestMs !== null && b.oldestMs === null) {
    return -1;
  }
  if (a.oldestMs === null && b.oldestMs !== null) {
    return 1;
  }
  const byProject = compareText(a.project, b.project);
  if (byProject !== 0) {
    return byProject;
  }
  const byKind = compareText(a.kind, b.kind);
  if (byKind !== 0) {
    return byKind;
  }
  return compareText(a.recipientKey, b.recipientKey);
}

function anomalyGroupNode(group, nowParsed, sessions, summary, selectedProject) {
  const details = keyedDetails("anomaly-group", group.key);
  details.dataset.renderKey = group.key;
  setData(details, "project", group.project);
  setData(details, "kind", group.kind);
  setData(details, "recipients", group.recipientKey);
  const header = keyedSummaryNode(group.key, "anomaly-group-summary");
  const appendPart = (node) => {
    if (header.childNodes.length > 0) {
      header.append(document.createTextNode(" "));
    }
    header.append(node);
  };
  if (sameProject(group.project, selectedProject)) {
    appendPart(makeElement("span", "anomaly-group-project multiline", fallbackText(group.project, "No project")));
  } else {
    appendPart(projectSpan(group.project));
  }
  appendPart(makeElement("span", "kind-tag anomaly-tag multiline", `Anomaly: ${anomalyKindLabel(group.kind)}`));
  appendPart(makeElement("span", "anomaly-group-count", `${group.entries.length} active`));
  appendPart(
    makeElement(
      "span",
      "anomaly-group-recipients",
      group.recipients.length > 0 ? `Handled by ${group.recipients.join(", ")}` : "Unassigned",
    ),
  );
  appendPart(
    makeElement("span", "anomaly-group-age", `oldest ${ageGradeForMs(nowParsed, group.oldestMs)}`),
  );
  details.append(header);
  for (const card of group.cards) {
    details.append(anomalyCard(card, nowParsed, sessions, summary, selectedProject));
  }
  return details;
}

function ageGradeForMs(nowParsed, sinceMs) {
  if (!nowParsed || sinceMs === null) {
    return "unknown";
  }
  const elapsed = nowParsed.ms - sinceMs;
  if (elapsed < HOUR_MS) {
    return "fresh";
  }
  if (elapsed < DAY_MS) {
    return "aging";
  }
  return "stalled";
}

function waitingCard(entry, nowParsed, selectedProject) {
  const article = makeElement("article", "item waiting-item");
  article.dataset.renderKey = `waiting:${attrValue(entry.project, "")}:${attrValue(entry.id, "?")}`;
  setData(article, "id", entry.id);
  setData(article, "project", entry.project);
  const meta = makeElement("div", "meta");
  appendProjectLabel(meta, entry.project, selectedProject);
  const kindLabel =
    entry.kind === "decision"
      ? "Decision needed"
      : entry.kind === "blocker"
        ? "Resolution needed"
        : fallbackText(entry.kind, "Pending item");
  meta.append(makeElement("span", "kind-tag multiline", kindLabel));
  article.append(meta);
  article.append(makeElement("h3", "question multiline", fallbackText(entry.question, "Not specified")));
  const fields = makeElement("dl", "fields");
  appendFieldText(fields, "Context", entry.context, "context multiline", "None");
  appendFieldNode(fields, "Options", optionsNode(entry.options), "options-wrap");
  appendFieldText(fields, "Recommendation", entry.recommendation, "recommendation multiline", "None");
  appendFieldText(fields, "Raised by", entry.raised_by, "raised-by multiline", "No session");
  appendFieldNode(fields, "Item", itemNode(entry.item, selectedProject), "item-field");
  const elapsed = elapsedSeconds(nowParsed, entry.raised_at);
  const waited = elapsed === null ? "None" : formatDuration(elapsed);
  appendFieldText(fields, "Waiting", waited, "waited", "None");
  article.append(fields);
  return article;
}

function anomalyCard(card, nowParsed, sessions, summary, selectedProject) {
  const entry = card.entry;
  const article = makeElement("article", "item anomaly");
  article.dataset.renderKey =
    `anomaly:${attrValue(card.project, "")}:${attrValue(card.id !== "" ? card.id : entry.id, "?")}`;
  setData(article, "id", card.id !== "" ? card.id : entry.id);
  setData(article, "project", card.project);
  if (card.ids.length > 0) {
    article.dataset.anomalyIds = card.ids.join(",");
  }
  const hasRecipients = card.recipients.length > 0;
  const status = hasRecipients ? "Active, handled by session" : "Active, no session assigned yet";
  const meta = makeElement("div", "meta");
  appendProjectLabel(meta, card.project, selectedProject);
  meta.append(makeElement("span", "kind-tag anomaly-tag multiline", `Anomaly: ${anomalyKindLabel(card.kind)}`));
  meta.append(makeElement("span", "agent-status", status));
  if (!hasRecipients) {
    meta.append(makeElement("span", "unassigned-marker", "Unassigned"));
  }
  article.append(meta);
  article.append(makeElement("p", "text multiline", fallbackText(entry.text, "No description")));
  const fields = makeElement("dl", "fields");
  appendFieldNode(fields, "Item", itemNode(entry.item, selectedProject), "item-field");
  appendFieldText(fields, "Handled by", card.recipients.join(", "), "recipients multiline", "None");
  appendFieldText(
    fields,
    "Last recorded",
    lastRecordedText(card.recipients, sessions),
    "last-recorded multiline",
    "None",
  );
  const elapsed = elapsedSeconds(nowParsed, card.since);
  const discovered = elapsed === null ? "Discovery time unknown" : `discovered ${formatDuration(elapsed)} ago`;
  appendFieldText(fields, "Discovered", discovered, "since", discovered);
  appendAgeGradeField(fields, ageGradeForMs(nowParsed, card.sinceMs));
  appendFieldText(fields, "Next step", nextStepText(card.kind, hasRecipients), "next-step multiline", "None");
  appendFieldText(fields, "Close when", closeWhenText(card.kind), "close-when multiline", "None");
  const detail = cardDetail(card, summary);
  appendFieldText(
    fields,
    "Recurrence",
    recurrenceText(detail.recurrence),
    "recurrence",
    "First occurrence",
  );
  appendFieldText(
    fields,
    "Related dismiss reason",
    relatedDismissText(detail.related),
    "related-dismiss-reason multiline",
    "None",
  );
  appendFieldText(
    fields,
    "Improvement tracker",
    improvementTrackerText(detail.improvement),
    "improvement-tracker multiline",
    ANOMALY_IMPROVEMENT_FALLBACK,
  );
  article.append(fields);
  return article;
}

function appendAgeGradeField(dl, grade) {
  const row = makeElement("div", "field");
  row.append(makeElement("dt", "", "Age grade"));
  const dd = makeElement("dd", "age-grade", grade);
  setData(dd, "age", grade);
  row.append(dd);
  dl.append(row);
}

function lastRecordedText(recipients, sessions) {
  if (recipients.length === 0) {
    return "";
  }
  const byName = new Map();
  for (const session of validItems(sessions)) {
    const name = textOf(session.name);
    if (name !== "" && !byName.has(name)) {
      byName.set(name, session);
    }
  }
  return recipients
    .map((name) => {
      const session = byName.get(name);
      if (session === undefined) {
        return `${name}: Activity unknown`;
      }
      return `${name}: ${formatLocalTime(session.last_recorded, "Never")}`;
    })
    .join("; ");
}

function nextStepText(kind, hasRecipients) {
  if (!hasRecipients) {
    return ANOMALY_UNASSIGNED_NEXT;
  }
  const action = ANOMALY_KIND_ACTIONS[textOf(kind)];
  return action ? action.next : ANOMALY_NEXT_FALLBACK;
}

function closeWhenText(kind) {
  const action = ANOMALY_KIND_ACTIONS[textOf(kind)];
  return action ? action.close : ANOMALY_CLOSE_FALLBACK;
}

function cardDetail(card, summary) {
  const result = { recurrence: 0, related: null, improvement: null };
  if (summary === null) {
    return result;
  }
  for (const entry of card.entries) {
    const detail = summary.activeDetails.get(textOf(entry.id));
    if (detail === undefined) {
      continue;
    }
    result.recurrence = Math.max(result.recurrence, detail.recurrence);
    if (
      result.related === null &&
      detail.relatedDismissReason !== "" &&
      detail.relatedDismissCount > 0
    ) {
      result.related = detail;
    }
    if (result.improvement === null && detail.improvementReason !== "") {
      result.improvement = detail;
    }
  }
  return result;
}

function recurrenceText(count) {
  if (!(count > 0)) {
    return "First occurrence";
  }
  return `Recurred ${count} ${plural(count, "time")}`;
}

function relatedDismissText(detail) {
  if (detail === null) {
    return "None";
  }
  const count = detail.relatedDismissCount;
  return `${detail.relatedDismissReason} (${count} ${plural(count, "dismissal")})`;
}

function improvementTrackerText(detail) {
  if (detail === null) {
    return ANOMALY_IMPROVEMENT_FALLBACK;
  }
  const count = detail.improvementDismissed;
  return `Rule improvement candidate: reason "${detail.improvementReason}" dismissed ${count} ${plural(count, "time")}`;
}

function renderTasks(body, data, nowParsed, project) {
  const active =
    data.active !== null && typeof data.active === "object" && !Array.isArray(data.active)
      ? data.active
      : {};
  const tasks = validItems(active.tasks).filter((task) => matchesProject(task, project));
  const rootUnits = validItems(active.units).filter((unit) => matchesProject(unit, project));
  if (tasks.length === 0 && rootUnits.length === 0) {
    appendEmpty(body, "No open task.");
    return 0;
  }
  const list = makeElement("div", "task-list");
  for (const task of tasks) {
    list.append(taskRow(task, nowParsed, project));
  }
  if (rootUnits.length > 0) {
    list.append(rootUnitsRow(rootUnits, nowParsed, project));
  }
  body.append(list);
  return tasks.length + (rootUnits.length > 0 ? 1 : 0);
}

function taskRow(task, nowParsed, selectedProject) {
  const rowProject = textOf(task.project) || textOf(selectedProject);
  const item = objectItem(task.item);
  const key = taskKey(task.project, item);
  const details = keyedDetails("item task-row", key);
  details.dataset.renderKey = key;
  setData(details, "id", item && item.id);
  setData(details, "project", task.project);
  setData(details, "taskKey", key);
  const summary = keyedSummaryNode(key);
  appendProjectLabel(summary, task.project, selectedProject);
  const titleWrap = makeElement("span", "task-title-wrap");
  titleWrap.append(issueLinkNode(rowProject, item, "Task", selectedProject, `task-link:${key}`));
  const title = textOf(item && item.title);
  if (title !== "") {
    titleWrap.append(document.createTextNode(" "), makeElement("span", "title multiline", title));
  }
  summary.append(titleWrap);
  summary.append(makeElement("span", "owner multiline", `owner: ${fallbackText(task.owner, "Unspecified")}`));
  const allUnits = validItems(task.all_units);
  summary.append(progressBar(allUnits));
  summary.append(progressBreakdown(allUnits));
  const landed = countText(task.landed_units);
  const total = countText(task.total_units);
  summary.append(makeElement("span", "task-landed", `${landed} / ${total} landed`));
  const breakdown = taskStatusBreakdown(allUnits);
  if (breakdown !== "") {
    summary.append(makeElement("span", "task-status-breakdown", breakdown));
  }
  appendBlockedCount(summary, allUnits);
  const taskWaits = validItems(task.waits);
  if (taskWaits.length > 0) {
    summary.append(makeElement("span", "badge wait-badge", `waiting ${taskWaits.length}`));
  }
  const unitsLink = makeElement("a", "task-units-link", "View units");
  unitsLink.setAttribute("href", "#units");
  setData(unitsLink, "navTarget", "units");
  setData(unitsLink, "taskKey", key);
  unitsLink.dataset.focusKey = `task-units-link:${key}`;
  unitsLink.setAttribute("aria-label", `View units for ${issueLabel(item, "Task")}`);
  summary.append(unitsLink);
  details.append(summary);
  const content = makeElement("div", "task-body");
  if (taskWaits.length > 0) {
    const waitsGroup = makeElement("div", "task-waits");
    waitsGroup.append(makeElement("h4", "", "Waiting"));
    waitsGroup.append(waitsNode(task.waits, nowParsed, selectedProject));
    content.append(waitsGroup);
  }
  content.append(unitList(allUnits, task.project, nowParsed, selectedProject, key));
  details.append(content);
  return details;
}

function rootUnitsRow(units, nowParsed, selectedProject) {
  const key = "units-without-task";
  const details = keyedDetails("item task-row root-units-row", key);
  details.dataset.renderKey = key;
  details.dataset.unitsRoot = "true";
  const summary = keyedSummaryNode(key);
  summary.append(makeElement("span", "title multiline", "Units without a task"));
  summary.append(progressBar(units));
  summary.append(progressBreakdown(units));
  summary.append(makeElement("span", "task-landed", `${units.length} open`));
  const breakdown = taskStatusBreakdown(units);
  if (breakdown !== "") {
    summary.append(makeElement("span", "task-status-breakdown", breakdown));
  }
  appendBlockedCount(summary, units);
  const unitsLink = makeElement("a", "task-units-link", "View units");
  unitsLink.setAttribute("href", "#units");
  setData(unitsLink, "navTarget", "units");
  unitsLink.dataset.unitsRoot = "true";
  unitsLink.dataset.focusKey = `task-units-link:${key}`;
  unitsLink.setAttribute("aria-label", "View units without a task");
  summary.append(unitsLink);
  details.append(summary);
  details.append(unitList(units, "", nowParsed, selectedProject, key));
  return details;
}

function taskKey(project, item) {
  return `task:${attrValue(project, "")}:${attrValue(item && item.id, "?")}`;
}

function taskStatusBreakdown(units) {
  if (units.length === 0) {
    return "";
  }
  const tally = new Map();
  for (const unit of units) {
    const item = objectItem(unit.item);
    const column = boardColumn(item && item.status);
    tally.set(column.key, (tally.get(column.key) || 0) + 1);
  }
  const parts = [];
  for (const key of TASK_COLUMN_KEYS) {
    const count = tally.get(key) || 0;
    if (count > 0) {
      parts.push(`${count} ${TASK_COLUMN_LABELS[key]}`);
    }
  }
  return parts.length === 0 ? "" : `Unit status: ${parts.join(", ")}`;
}

function stuckCueNode() {
  const cue = makeElement("span", "badge stuck-cue", "Unusually long (5× usual)");
  setData(cue, "stuck", "true");
  return cue;
}

function unitList(units, fallbackProject, nowParsed, contextProject, ownerKey) {
  const list = makeElement("div", "task-units");
  if (units.length === 0) {
    list.append(makeElement("p", "units-none", "No units."));
    return list;
  }
  for (const unit of units) {
    list.append(unitRow(unit, fallbackProject, nowParsed, contextProject, ownerKey));
  }
  return list;
}

function unitRow(unit, fallbackProject, nowParsed, contextProject, ownerKey) {
  const project = textOf(unit.project) !== "" ? unit.project : fallbackProject;
  const item = objectItem(unit.item);
  const row = makeElement("div", "task-unit");
  row.dataset.renderKey = `unit:${attrValue(project, "")}:${attrValue(item && item.id, "?")}`;
  setData(row, "id", item && item.id);
  setData(row, "project", project);
  const meta = makeElement("div", "meta");
  appendProjectLabel(meta, project, contextProject);
  const status = fallbackText(item && item.status, "Status unknown");
  const column = boardColumn(item && item.status);
  meta.append(makeElement("span", `status-pill column-${column.key}`, status));
  if (column.key !== "done" && unusuallyLong(unit, nowParsed)) {
    meta.append(stuckCueNode());
  }
  meta.append(
    issueLinkNode(
      project,
      item,
      "Unit",
      contextProject,
      `task-unit-link:${ownerKey}:${attrValue(project, "")}:${attrValue(item && item.id, "?")}`,
    ),
  );
  const title = textOf(item && item.title);
  if (title !== "") {
    meta.append(document.createTextNode(" "), makeElement("span", "item-title multiline", title));
  }
  row.append(meta);
  row.append(makeElement("p", "line multiline", unitLine(unit, nowParsed)));
  appendWaits(row, unit.waits, nowParsed, contextProject);
  return row;
}

function progressModel(units) {
  const segments = [];
  const tally = new Map();
  for (const unit of units) {
    const item = objectItem(unit.item);
    const status = textOf(item && item.status);
    const column = boardColumn(item && item.status);
    const label = item ? textOf(item.issue) || issueLabel(item, "Unit") : "";
    const title = `${label === "" ? "Unit" : label} ${fallbackText(status, "Status unknown")}`.trim();
    segments.push({ column: column.key, title });
    tally.set(column.key, (tally.get(column.key) || 0) + 1);
  }
  const parts = [];
  for (const key of TASK_COLUMN_KEYS) {
    const count = tally.get(key) || 0;
    if (count > 0) {
      parts.push(`${count} ${TASK_COLUMN_LABELS[key]}`);
    }
  }
  const breakdown = parts.length > 0 ? parts.join(", ") : "No units";
  return {
    segments,
    breakdown,
    label: parts.length > 0 ? `Unit progress: ${breakdown}` : "No units",
  };
}

function progressBar(units) {
  const model = progressModel(units);
  const bar = makeElement("span", "progress-bar");
  bar.setAttribute("role", "img");
  for (const segmentInfo of model.segments) {
    const segment = makeElement("span", `progress-segment column-${segmentInfo.column}`);
    setData(segment, "column", segmentInfo.column);
    segment.setAttribute("title", segmentInfo.title);
    bar.append(segment);
  }
  bar.setAttribute("aria-label", model.label);
  bar.setAttribute("title", model.label);
  return bar;
}

function progressBreakdown(units) {
  return makeElement("span", "progress-breakdown", progressModel(units).breakdown);
}

function issueLinkNode(project, item, fallbackKind, selectedProject, focusKey) {
  const label = issueLabel(item, fallbackKind);
  const shortened = shortenIssue(label, selectedProject);
  const display = shortened === null ? label : shortened.short;
  const href = issueHref(project, item);
  const idClass = issueTextMatch(item) === null ? "" : " issue-id";
  if (href !== null) {
    const link = makeElement("a", `issue-link${idClass}`, display);
    link.setAttribute("href", href);
    link.setAttribute("target", "_blank");
    link.setAttribute("rel", "noopener");
    if (shortened !== null) {
      link.setAttribute("aria-label", shortened.full);
    }
    if (focusKey) {
      link.dataset.focusKey = focusKey;
    }
    return link;
  }
  const ref = makeElement("span", `issue-ref${idClass}`, display);
  if (shortened !== null) {
    ref.setAttribute("title", shortened.full);
  }
  return ref;
}

function issueTextMatch(item) {
  if (item === null || item === undefined || typeof item !== "object" || Array.isArray(item)) {
    return null;
  }
  const issue = textOf(item.issue).trim();
  return ISSUE_REF_RE.exec(issue);
}

function issueLabel(item, fallbackKind) {
  const kindName = fallbackKind || "Item";
  if (item === null || item === undefined) {
    return `${kindName} ?`;
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    return issue;
  }
  const kind = KIND_NAMES[item.kind] || fallbackText(item.kind, kindName);
  return `${kind} ${attrValue(item.id, "?")}`;
}

function unitLine(unit, nowParsed) {
  const item = objectItem(unit.item);
  const status = fallbackText(item && item.status, "Status unknown");
  const session = fallbackText(unit.session, "No session");
  const parts = [status, session];
  const blocked = validItems(unit.blocked)
    .map((entry) => textOf(entry.text))
    .filter((text) => text !== "");
  if (blocked.length > 0) {
    parts.push(...blocked);
    return parts.join(", ");
  }
  const elapsed = elapsedSeconds(nowParsed, unit.status_at);
  parts.push(elapsed === null ? "None" : formatDuration(elapsed));
  const usualSeconds = numericOrNull(unit.usual_seconds);
  parts.push(usualSeconds === null ? "no usual duration" : `usual ${formatDuration(usualSeconds)}`);
  return parts.join(", ");
}

function countText(value) {
  const number = numericOrNull(value);
  return number === null ? "0" : String(number);
}

function matchesProject(entry, project) {
  const wanted = typeof project === "string" ? project.trim().toLowerCase() : "";
  if (wanted === "") {
    return true;
  }
  return typeof entry.project === "string" && entry.project.trim().toLowerCase() === wanted;
}

function objectItem(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value : null;
}

const UNIT_COLUMNS = [
  { key: "queued", label: "Queued" },
  { key: "in-progress", label: "In progress" },
  { key: "in-review", label: "In review" },
  { key: "ready-to-land", label: "Ready to land" },
  { key: "done", label: "Done, last 7 days" },
];

const OTHER_UNIT_COLUMN = { key: "other", label: "Other" };
const UNIT_COLUMN_ORDER = [
  "queued",
  "in-progress",
  "in-review",
  "ready-to-land",
  "done",
  "other",
];
const UNITS_CARDS_SHOWN = 5;
const UNIT_BLOCKERS_SHOWN = 5;
const PRIORITY_UNIT_COLUMNS = new Set(["queued", "in-progress"]);
const COLLAPSIBLE_UNIT_COLUMNS = new Set(["in-review", "ready-to-land", "done", "other"]);
const WARN_STATUSES = new Set(["Returned", "Unboarded"]);

function activeUnitRecords(active) {
  const records = [];
  for (const task of validItems(active.tasks)) {
    const taskItem = objectItem(task.item);
    for (const unit of validItems(task.units)) {
      records.push({
        source: "active",
        entry: unit,
        task: taskItem,
        fallbackProject: textOf(task.project),
      });
    }
  }
  for (const unit of validItems(active.units)) {
    records.push({
      source: "active",
      entry: unit,
      task: null,
      fallbackProject: "",
    });
  }
  return records;
}

function computeUnitBuckets(data, selectedProject) {
  const active = objectItem(data.active) || {};
  const activeTaskKeys = new Set();
  for (const task of validItems(active.tasks)) {
    if (matchesProject(task, selectedProject)) {
      activeTaskKeys.add(taskKey(task.project, objectItem(task.item)));
    }
  }
  const records = activeUnitRecords(active);
  for (const entry of validItems(data.finished)) {
    records.push({
      source: "finished",
      entry,
      task: objectItem(entry.task),
      fallbackProject: "",
    });
  }
  const filtered = records.filter((record) =>
    matchesProject({ project: unitRecordProject(record) }, selectedProject),
  );

  const buckets = new Map();
  for (const key of UNIT_COLUMN_ORDER) {
    buckets.set(key, []);
  }
  for (const record of filtered) {
    const item = objectItem(record.entry.item);
    const column = boardColumn(item && item.status);
    buckets.get(column.key).push(record);
  }
  for (const [key, bucket] of buckets) {
    if (key === "done") {
      bucket.sort(compareDoneRecords);
    } else {
      bucket.sort(compareActiveRecords);
    }
  }

  const columns = UNIT_COLUMNS.slice();
  if (buckets.get("other").length > 0) {
    columns.push(OTHER_UNIT_COLUMN);
  }
  return { columns, buckets, filtered, activeTaskKeys };
}

function renderUnits(body, data, nowParsed, selectedProject) {
  const { columns, buckets, filtered, activeTaskKeys } = computeUnitBuckets(data, selectedProject);
  body.append(topBlockersNode(collectTopBlockers(filtered), selectedProject));
  const usedDetailsIDs = new Set();
  const board = makeElement("div", `board units-board${columns.length > UNIT_COLUMNS.length ? " has-other" : ""}`);
  board.dataset.scrollKey = "units-board";
  for (const column of columns) {
    board.append(
      unitColumn(column, buckets.get(column.key), nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys),
    );
  }
  body.append(board);
}

function collectTopBlockers(records) {
  const blockers = new Map();
  for (const record of records) {
    const unitKey = unitRecordKey(record);
    const project = unitRecordProject(record);
    const projectKey = project.trim().toLowerCase();
    for (const blockedEntry of validItems(record.entry.blocked)) {
      const target = objectItem(blockedEntry.item);
      let key;
      let sortKey;
      let blocker;
      if (target !== null) {
        const issue = textOf(target.issue).trim();
        if (issue !== "") {
          const normalized = issue.toLowerCase();
          key = `issue:${normalized}`;
          sortKey = normalized;
          blocker = { key, sortKey, sourceProject: project, target, title: textOf(target.title), units: new Set() };
        } else {
          const kind = textOf(target.kind);
          const id = textOf(target.id);
          key = `item:${projectKey}:${kind}:${id}`;
          sortKey = `${kind}:${id}`;
          blocker = { key, sortKey, sourceProject: project, target, title: textOf(target.title), units: new Set() };
        }
      } else {
        const text = textOf(blockedEntry.text);
        key = `text:${projectKey}:${text}`;
        sortKey = text.toLowerCase();
        blocker = { key, sortKey, sourceProject: project, target: null, text, units: new Set() };
      }
      let group = blockers.get(key);
      if (group === undefined) {
        group = blocker;
        blockers.set(key, group);
      }
      group.units.add(unitKey);
    }
  }
  const list = Array.from(blockers.values()).map((group) => ({
    ...group,
    count: group.units.size,
  }));
  list.sort((a, b) => {
    if (a.count !== b.count) {
      return b.count - a.count;
    }
    const bySortKey = compareText(a.sortKey, b.sortKey);
    if (bySortKey !== 0) {
      return bySortKey;
    }
    const byProject = compareText(a.sourceProject, b.sourceProject);
    if (byProject !== 0) {
      return byProject;
    }
    return compareText(a.key, b.key);
  });
  return list;
}

function topBlockersNode(blockers, selectedProject) {
  const section = makeElement("div", "top-blockers");
  section.dataset.topBlockers = "";
  section.setAttribute("role", "region");
  section.setAttribute("aria-labelledby", "units-blockers-heading");
  const heading = makeElement("h3", "top-blockers-heading", "Top blockers ");
  heading.id = "units-blockers-heading";
  heading.append(makeElement("span", "top-blockers-count", `(${blockers.length})`));
  section.append(heading);
  if (blockers.length === 0) {
    section.append(makeElement("p", "top-blockers-empty", "No blocked units."));
    return section;
  }
  section.append(topBlockersList(blockers.slice(0, UNIT_BLOCKERS_SHOWN), selectedProject));
  const rest = blockers.slice(UNIT_BLOCKERS_SHOWN);
  if (rest.length > 0) {
    const details = keyedDetails("more blocker-collapse", "units-blockers-more");
    const summary = keyedSummaryNode("units-blockers-more");
    summary.textContent = `${rest.length} more blockers`;
    details.append(summary, topBlockersList(rest, selectedProject));
    section.append(details);
  }
  return section;
}

function topBlockersList(blockers, selectedProject) {
  const list = makeElement("ul", "top-blockers-list");
  for (const blocker of blockers) {
    const item = makeElement("li", "top-blocker");
    item.dataset.blockerKey = blocker.key;
    item.dataset.renderKey = `top-blocker:${blocker.key}`;
    if (blocker.target !== null) {
      item.append(
        issueLinkNode(
          blocker.sourceProject,
          blocker.target,
          "Item",
          selectedProject,
          `top-blocker:${blocker.key}`,
        ),
      );
      if (blocker.title !== "") {
        item.append(
          document.createTextNode(" "),
          makeElement("span", "top-blocker-title multiline", blocker.title),
        );
      }
    } else {
      const label = blocker.text === "" ? "Blocked" : blocker.text;
      item.append(makeElement("span", "top-blocker-text multiline", label));
    }
    item.append(
      document.createTextNode(" "),
      makeElement("span", "top-blocker-count", `${blocker.count} ${plural(blocker.count, "unit")}`),
    );
    list.append(item);
  }
  return list;
}

function unitRecordProject(record) {
  const project = textOf(record.entry.project);
  if (project !== "") {
    return project;
  }
  return record.source === "active" ? record.fallbackProject : "";
}

function recordItem(record) {
  return objectItem(record.entry.item);
}

function recordStatus(record) {
  const item = recordItem(record);
  return item ? item.status : null;
}

function compareText(a, b) {
  const left = textOf(a);
  const right = textOf(b);
  if (left < right) {
    return -1;
  }
  if (left > right) {
    return 1;
  }
  return 0;
}

function compareItemIDs(recordA, recordB) {
  const itemA = recordItem(recordA);
  const itemB = recordItem(recordB);
  const idA = numericOrNull(itemA && itemA.id);
  const idB = numericOrNull(itemB && itemB.id);
  if (idA !== null && idB !== null && idA !== idB) {
    return idA - idB;
  }
  return compareText(itemA && itemA.id, itemB && itemB.id);
}

function compareActiveRecords(recordA, recordB) {
  const columnA = boardColumn(recordStatus(recordA));
  const columnB = boardColumn(recordStatus(recordB));
  if (columnA.rank !== columnB.rank) {
    return columnA.rank - columnB.rank;
  }
  const byID = compareItemIDs(recordA, recordB);
  if (byID !== 0) {
    return byID;
  }
  return compareText(unitRecordProject(recordA), unitRecordProject(recordB));
}

function recordEndedMs(record) {
  const parsed = parseRfc3339(record.entry.ended_at);
  return parsed === null ? null : parsed.ms;
}

function compareDoneRecords(recordA, recordB) {
  const msA = recordEndedMs(recordA);
  const msB = recordEndedMs(recordB);
  if (msA !== null && msB !== null && msA !== msB) {
    return msB - msA;
  }
  if (msA === null && msB !== null) {
    return 1;
  }
  if (msA !== null && msB === null) {
    return -1;
  }
  const byProject = compareText(unitRecordProject(recordA), unitRecordProject(recordB));
  if (byProject !== 0) {
    return byProject;
  }
  return compareItemIDs(recordA, recordB);
}

function unitColumn(column, records, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys) {
  const empty = records.length === 0;
  const priority = !empty && PRIORITY_UNIT_COLUMNS.has(column.key);
  const collapsible = !empty && COLLAPSIBLE_UNIT_COLUMNS.has(column.key);
  const classes = ["column", "unit-column", `column-${column.key}`];
  if (priority) {
    classes.push("is-priority");
  }
  if (collapsible) {
    classes.push("is-collapsible");
  }
  if (empty) {
    classes.push("is-empty");
  }
  const node = makeElement("div", classes.join(" "));
  node.dataset.renderKey = `column:${column.key}`;
  setData(node, "column", column.key);
  if (priority) {
    setData(node, "priority", "true");
  }
  if (collapsible) {
    setData(node, "collapsible", "true");
    setData(node, "expanded", "false");
  }
  const blockedCount = records.filter((record) => validItems(record.entry.blocked).length > 0).length;
  const headerChildren = [
    makeElement("span", "column-label", column.label),
    document.createTextNode(" "),
    makeElement("span", "column-count", String(records.length)),
  ];
  if (blockedCount > 0) {
    headerChildren.push(
      document.createTextNode(" "),
      makeElement("span", "column-blocked-count", `${blockedCount} blocked`),
    );
  }
  const header = makeElement("h3", "column-header");
  let content = node;
  let body = null;
  if (collapsible) {
    const bodyID = `units-column-${column.key}-body`;
    const toggle = makeElement("button", "column-toggle");
    toggle.setAttribute("type", "button");
    toggle.setAttribute("aria-expanded", "false");
    toggle.setAttribute("aria-controls", bodyID);
    toggle.dataset.focusKey = `units-column:${column.key}`;
    toggle.append(...headerChildren);
    header.append(toggle);
    body = makeElement("div", "column-body");
    body.id = bodyID;
    body.dataset.columnBody = "";
    body.dataset.columnKey = `units-column:${column.key}`;
    body.hidden = true;
    content = body;
  } else {
    header.append(...headerChildren);
  }
  node.append(header);
  for (const record of records.slice(0, UNITS_CARDS_SHOWN)) {
    content.append(unitCard(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys));
  }
  const rest = records.slice(UNITS_CARDS_SHOWN);
  if (rest.length > 0) {
    content.append(unitCollapse(column, rest, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys));
  }
  if (empty) {
    appendEmpty(node, "None");
  }
  if (body !== null) {
    node.append(body);
  }
  return node;
}

function unitCollapse(column, rest, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys) {
  const key = `units-collapse:${column.key}`;
  const details = keyedDetails("more unit-collapse", key);
  details.dataset.renderKey = key;
  const summary = keyedSummaryNode(key);
  const summaryText = `${rest.length} more: ${statusCountsText(rest)}`;
  summary.textContent = summaryText;
  summary.setAttribute("aria-label", `More in ${column.label}: ${summaryText}`);
  details.append(summary);
  for (const record of rest) {
    details.append(unitCard(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys));
  }
  return details;
}

function statusCountsText(records) {
  const tally = new Map();
  for (const record of records) {
    const status = fallbackText(recordStatus(record), "Status unknown");
    tally.set(status, (tally.get(status) || 0) + 1);
  }
  const statuses = Array.from(tally.keys()).sort((a, b) => {
    const columnA = boardColumn(a);
    const columnB = boardColumn(b);
    if (columnA.rank !== columnB.rank) {
      return columnA.rank - columnB.rank;
    }
    return compareText(a, b);
  });
  return statuses.map((status) => `${tally.get(status)} ${status}`).join(", ");
}

function unitCard(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys) {
  const entry = record.entry;
  const item = recordItem(record);
  const project = unitRecordProject(record);
  const status = recordStatus(record);
  const column = boardColumn(status);
  const finished = record.source === "finished";
  const warning = typeof status === "string" && WARN_STATUSES.has(status);
  const classes = ["card", "unit", "unit-card", `column-${column.key}`];
  if (finished) {
    classes.push("ended");
  }
  if (textOf(status) === "Withdrawn") {
    classes.push("withdrawn");
  }
  if (warning) {
    classes.push("warn");
  }
  const card = makeElement("article", classes.join(" "));
  const unitKey = unitRecordKey(record);
  card.dataset.renderKey = unitKey;
  setData(card, "id", item && item.id);
  setData(card, "project", project);
  setData(card, "status", status);

  const taskItem = finished
    ? objectItem(entry.task)
    : record.task || objectItem(entry.task);
  let owningTaskKey = "";
  if (taskItem !== null) {
    const taskProject = !finished && record.task !== null ? record.fallbackProject : project;
    owningTaskKey = taskKey(taskProject, taskItem);
    setData(card, "taskKey", owningTaskKey);
  } else if (!finished) {
    card.dataset.rootUnit = "true";
  }
  const detailsID = allocateUnitDetailsID(project, item && item.id, usedDetailsIDs);

  const titleWrap = makeElement("div", "unit-title");
  titleWrap.append(issueLinkNode(project, item, "Unit", selectedProject, `unit-link:${unitKey}`));
  const title = textOf(item && item.title);
  if (title !== "") {
    titleWrap.append(document.createTextNode(" "), makeElement("span", "title multiline", title));
  }
  card.append(titleWrap);

  const meta = makeElement("div", "row meta");
  meta.append(
    makeElement(
      "span",
      `status-pill column-${column.key}${warning ? " warn" : ""}`,
      fallbackText(status, "Status unknown"),
    ),
  );
  if (!finished && column.key !== "done" && unusuallyLong(entry, nowParsed)) {
    meta.append(stuckCueNode());
  }
  if (!finished || textOf(entry.session) !== "") {
    meta.append(makeElement("span", "session", fallbackText(entry.session, "No session")));
  }
  const blocked = validItems(entry.blocked);
  const waits = validItems(entry.waits);
  if (finished) {
    meta.append(makeElement("span", "timing", endedTimingText(entry, nowParsed)));
  } else if (blocked.length === 0) {
    meta.append(makeElement("span", "timing", activeTimingText(entry, nowParsed)));
  }
  if (blocked.length > 0) {
    meta.append(makeElement("span", "summary-blocked", `${blocked.length} blocked`));
  }
  if (waits.length > 0) {
    meta.append(makeElement("span", "summary-waits", `${waits.length} waiting`));
  }
  const toggle = makeElement("button", "unit-toggle", "Details");
  toggle.setAttribute("type", "button");
  toggle.setAttribute("aria-label", `Details for ${issueLabel(item, "Unit")}`);
  toggle.setAttribute("aria-expanded", "false");
  toggle.setAttribute("aria-controls", detailsID);
  toggle.dataset.focusKey = `unit-toggle:${unitKey}`;
  meta.append(toggle);
  card.append(meta);

  const details = makeElement("div", "unit-card-details");
  details.id = detailsID;
  details.dataset.unitKey = unitKey;
  details.dataset.unitDetails = unitKey;
  details.hidden = true;
  if (taskItem !== null) {
    details.append(taskBadge(taskItem, project, selectedProject, unitKey));
  } else if (finished && item && item.kind === "task") {
    details.append(taskBadge(null, project, selectedProject, unitKey));
  }
  if (owningTaskKey !== "" && activeTaskKeys.has(owningTaskKey)) {
    const viewLink = makeElement("a", "task-view-link", "View task");
    viewLink.setAttribute("href", "#tasks");
    setData(viewLink, "navTarget", "tasks");
    setData(viewLink, "taskKey", owningTaskKey);
    viewLink.dataset.focusKey = `task-view-link:${unitKey}`;
    viewLink.setAttribute("aria-label", `View task ${issueLabel(taskItem, "Task")} in Tasks`);
    details.append(viewLink);
  }
  blocked.forEach((blockedEntry, index) => {
    details.append(blockedRow(blockedEntry, project, selectedProject, unitKey, index));
  });
  appendWaits(details, waits, nowParsed, selectedProject);
  card.append(details);
  return card;
}

function unitRecordKey(record) {
  const project = attrValue(unitRecordProject(record), "");
  const item = recordItem(record);
  const itemID = attrValue(item && item.id, "?");
  return `unit:${record.source}:${project}:${itemID}`;
}

function allocateUnitDetailsID(project, itemID, used) {
  const base = `unit-details-${sanitizeIDPart(project)}-${sanitizeIDPart(itemID)}`;
  let id = base;
  let suffix = 2;
  while (used.has(id)) {
    id = `${base}-${suffix}`;
    suffix += 1;
  }
  used.add(id);
  return id;
}

function sanitizeIDPart(value) {
  const cleaned = textOf(value)
    .replace(/[^A-Za-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "");
  return cleaned === "" ? "x" : cleaned;
}

function activeTimingText(entry, nowParsed) {
  const elapsed = elapsedSeconds(nowParsed, entry.status_at);
  const usualSeconds = numericOrNull(entry.usual_seconds);
  const elapsedText = elapsed === null ? "Time unknown" : formatDuration(elapsed);
  const usualText = usualSeconds === null ? "no usual duration" : `usual ${formatDuration(usualSeconds)}`;
  return `${elapsedText}, ${usualText}`;
}

function endedTimingText(entry, nowParsed) {
  const elapsed = elapsedSeconds(nowParsed, entry.ended_at);
  return elapsed === null ? "Ended time unknown" : `ended ${formatDuration(elapsed)} ago`;
}

function taskBadge(taskItem, project, selectedProject, unitKey) {
  const rawIssue = taskItem === null
    ? ""
    : issueLabel(taskItem, "Task").replace(/^task\s+/i, "");
  const shortened = taskItem === null ? null : shortenIssue(rawIssue, selectedProject);
  const label = taskItem === null
    ? "task"
    : `task ${shortened === null ? rawIssue : shortened.short}`;
  const fullLabel = taskItem === null ? "task" : `task ${rawIssue}`;
  const href = taskItem === null ? null : issueHref(project, taskItem);
  const badge = makeElement(href === null ? "span" : "a", "badge task-badge", label);
  if (href !== null) {
    badge.setAttribute("href", href);
    badge.setAttribute("target", "_blank");
    badge.setAttribute("rel", "noopener");
    if (unitKey) {
      badge.dataset.focusKey = `unit-task:${unitKey}`;
    }
    if (shortened !== null) {
      badge.setAttribute("aria-label", fullLabel);
    }
  } else if (shortened !== null) {
    badge.setAttribute("title", fullLabel);
  }
  return badge;
}

function blockedRow(blockedEntry, project, selectedProject, unitKey, index) {
  const row = makeElement("div", "row blocked-row warn");
  row.dataset.renderKey = `blocked:${index}`;
  setData(row, "kind", blockedEntry.kind);
  row.append(makeElement("span", "badge blocked", "blocked"));
  const target = objectItem(blockedEntry.item);
  if (target !== null) {
    row.append(
      document.createTextNode(" "),
      issueLinkNode(project, target, "Item", selectedProject, `unit-blocked:${unitKey}:${index}`),
    );
    const title = textOf(target.title);
    if (title !== "") {
      row.append(document.createTextNode(" "), makeElement("span", "blocked-title multiline", title));
    }
    return row;
  }
  const text = textOf(blockedEntry.text);
  if (text !== "") {
    row.append(document.createTextNode(" "), makeElement("span", "blocked-text multiline", text));
  } else {
    row.append(document.createTextNode(" "), makeElement("span", "blocked-text", "Blocked"));
  }
  return row;
}

function renderSessions(body, data, nowParsed, selectedProject) {
  const sessions = validItems(data.sessions);
  if (sessions.length === 0) {
    appendEmpty(body);
    return;
  }
  const flagged = [];
  const healthy = [];
  for (const session of sessions) {
    if (sessionNeedsAttention(session, selectedProject)) {
      flagged.push(session);
    } else {
      healthy.push(session);
    }
  }
  if (flagged.length > 0) {
    const flaggedGrid = makeElement("div", "sessions-grid sessions-flagged");
    for (const session of flagged) {
      flaggedGrid.append(sessionCard(session, nowParsed, selectedProject, "flagged"));
    }
    body.append(flaggedGrid);
  } else {
    body.append(makeElement("p", "sessions-healthy-note", "No sessions need attention."));
  }
  if (healthy.length > 0) {
    const details = keyedDetails("healthy-sessions", "sessions-healthy");
    const summary = keyedSummaryNode("sessions-healthy");
    summary.textContent = `Healthy sessions (${healthy.length})`;
    details.append(summary);
    const grid = makeElement("div", "sessions-grid sessions-healthy-grid");
    for (const session of healthy) {
      grid.append(sessionCard(session, nowParsed, selectedProject, "healthy"));
    }
    details.append(grid);
    body.append(details);
  }
}

function sessionCard(session, nowParsed, selectedProject, health) {
  const article = makeElement("article", "item session session-card");
  article.dataset.renderKey = `session:${attrValue(session.name, "?")}`;
  setData(article, "name", session.name);
  setData(article, "sessionHealth", health);
  article.append(makeElement("h3", "session-name multiline", fallbackText(session.name, "Unnamed session")));
  const owned = validItems(session.owner_units).filter((entry) => matchesProject(entry, selectedProject));
  const assigned = validItems(session.assignee_units).filter((entry) => matchesProject(entry, selectedProject));
  const waits = validItems(session.waits);
  const counts = makeElement("div", "row session-counts");
  counts.append(
    makeElement("span", "badge owner-count", `owner of ${owned.length}`),
    makeElement("span", "badge assignee-count", `assignee of ${assigned.length}`),
  );
  if (waits.length > 0) {
    counts.append(makeElement("span", "badge wait-badge", `waiting ${waits.length}`));
  }
  if (session.no_telemetry_received === true) {
    counts.append(makeElement("span", "badge blocked no-telemetry", "No telemetry received"));
  }
  article.append(counts);

  const statuses = sessionStatusCounts(owned, assigned);
  if (statuses.length > 0) {
    const statusRow = makeElement("div", "row session-statuses");
    for (const entry of statuses) {
      const column = boardColumn(entry.rawStatus);
      const warning = entry.rawStatus !== null && WARN_STATUSES.has(entry.rawStatus);
      const pill = makeElement(
        "span",
        `status-pill column-${column.key}${warning ? " warn" : ""}`,
        `${entry.count} ${entry.label}`,
      );
      setData(pill, "status", entry.label);
      setData(pill, "count", String(entry.count));
      statusRow.append(pill);
    }
    article.append(statusRow);
  }

  const fields = makeElement("dl", "fields session-times");
  appendFieldText(
    fields,
    "Last recorded",
    formatLocalTime(session.last_recorded, "Never"),
    "last-recorded",
    "Never",
  );
  appendFieldText(
    fields,
    "Name registered",
    formatLocalTime(session.registered_at, "Time unknown"),
    "registered",
    "Time unknown",
  );
  appendFieldText(
    fields,
    "Last queried",
    formatLocalTime(session.last_queried_at, "Never"),
    "last-queried",
    "Never",
  );
  appendFieldText(fields, "Wake", sessionWakeText(session.wake), "wake", "none");
  article.append(fields);
  article.append(sessionWaiting(session, nowParsed, selectedProject));
  return article;
}

const SESSION_WAKE_VALUES = new Set(["peers", "ineffective", "none"]);

function sessionWakeText(value) {
  return typeof value === "string" && SESSION_WAKE_VALUES.has(value) ? value : "none";
}

function sessionStatusCounts(owned, assigned) {
  const tally = new Map();
  for (const entry of owned.concat(assigned)) {
    const item = objectItem(entry.item);
    const raw = item && item.status !== null && item.status !== undefined ? item.status : null;
    const rawStatus = typeof raw === "string" && raw !== "" ? raw : null;
    const label = rawStatus === null ? "Status unknown" : rawStatus;
    const current = tally.get(label);
    if (current) {
      current.count += 1;
    } else {
      tally.set(label, { rawStatus, label, count: 1 });
    }
  }
  const statuses = Array.from(tally.values());
  statuses.sort((a, b) => {
    const columnA = boardColumn(a.rawStatus);
    const columnB = boardColumn(b.rawStatus);
    const otherA = columnA.key === "other";
    const otherB = columnB.key === "other";
    if (otherA !== otherB) {
      return otherA ? 1 : -1;
    }
    if (columnA.rank !== columnB.rank) {
      return columnB.rank - columnA.rank;
    }
    return compareText(a.label, b.label);
  });
  return statuses;
}

function renderDecisions(body, data, selectedProject, selectedFilter) {
  const decisions = validItems(data.decisions).filter((entry) => matchesProject(entry, selectedProject));
  if (decisions.length === 0) {
    appendEmpty(body);
    return 0;
  }
  const filter = DECISION_FILTER_KEYS.has(selectedFilter) ? selectedFilter : "all";
  const byCategory = { user: [], agent: [], anomaly_dismissal: [] };
  for (const entry of decisions) {
    byCategory[decisionCategory(entry)].push(entry);
  }
  body.append(decisionControls(filter));
  body.append(decisionGroup("user", byCategory.user, filter, selectedProject));
  body.append(decisionGroup("agent", byCategory.agent, filter, selectedProject));
  body.append(decisionDismissals(byCategory.anomaly_dismissal, filter, selectedProject));
  return `(${decisions.length} · ${byCategory.user.length} user)`;
}

function decisionCategory(entry) {
  const category = textOf(entry.category);
  if (Object.prototype.hasOwnProperty.call(DECISION_CATEGORY_LABELS, category)) {
    return category;
  }
  return entry.source === "user" ? "user" : "agent";
}

function collectDecisionFilter() {
  for (const button of document.querySelectorAll("#decisions .decision-filter-button[data-decision-filter]")) {
    if (button.getAttribute("aria-pressed") === "true") {
      const key = attrValue(button.dataset.decisionFilter, "");
      if (DECISION_FILTER_KEYS.has(key)) {
        return key;
      }
    }
  }
  return "all";
}

function decisionControls(selectedFilter) {
  const controls = makeElement("div", "decision-controls");
  controls.setAttribute("role", "group");
  controls.setAttribute("aria-label", "Decision categories");
  for (const definition of DECISION_FILTERS) {
    const button = makeElement("button", "decision-filter-button", definition.label);
    button.setAttribute("type", "button");
    button.dataset.decisionFilter = definition.key;
    button.dataset.focusKey = `decision-filter:${definition.key}`;
    button.setAttribute("aria-pressed", definition.key === selectedFilter ? "true" : "false");
    controls.append(button);
  }
  return controls;
}

function decisionGroup(category, entries, selectedFilter, selectedProject) {
  const group = makeElement("div", `decision-group decision-group-${category}`);
  group.dataset.renderKey = `decision-group:${category}`;
  group.dataset.decisionCategory = category;
  const title = category === "user" ? "User decisions" : "Agent decisions";
  group.append(makeElement("h3", "decision-group-heading", `${title} (${entries.length})`));
  if (entries.length === 0) {
    group.append(makeElement("p", "decision-none", "None"));
  } else {
    for (const entry of entries) {
      group.append(decisionRow(entry, selectedProject));
    }
  }
  group.hidden = selectedFilter !== "all" && selectedFilter !== category;
  return group;
}

function decisionDismissals(entries, selectedFilter, selectedProject) {
  const fold = keyedDetails("decision-dismissals-fold", "decision-dismissals-fold");
  fold.dataset.renderKey = "decision-dismissals-fold";
  fold.dataset.decisionCategory = "anomaly_dismissal";
  const summary = keyedSummaryNode("decision-dismissals-fold");
  summary.textContent = `Anomaly dismissals: ${entries.length} decisions · ${anomalyIDSet(entries).size} anomalies`;
  fold.append(summary);
  fold.append(decisionDismissalList(entries, selectedProject));
  fold.hidden = selectedFilter !== "all" && selectedFilter !== "anomaly_dismissal";
  if (selectedFilter === "anomaly_dismissal") {
    fold.open = true;
  }
  return fold;
}

function anomalyIDSet(entries) {
  const ids = new Set();
  for (const entry of entries) {
    for (const raw of asArray(entry.dismiss_anomaly_ids)) {
      const id = textOf(raw);
      if (id !== "") {
        ids.add(id);
      }
    }
  }
  return ids;
}

function decisionDismissalList(entries, selectedProject) {
  const content = makeElement("div", "decision-dismissals-body");
  if (entries.length === 0) {
    content.append(makeElement("p", "decision-none", "None"));
    return content;
  }
  const groups = [];
  const byKey = new Map();
  for (const entry of entries) {
    const at = textOf(entry.at);
    const reason = textOf(entry.reason);
    const key = `${at}\u0000${reason}`;
    let group = byKey.get(key);
    if (!group) {
      group = { at, reason, entries: [], atMs: decisionTimeMs(at), ids: [], minID: "" };
      byKey.set(key, group);
      groups.push(group);
    }
    group.entries.push(entry);
  }
  for (const group of groups) {
    group.ids = group.entries.map((entry) => attrValue(entry.id, "?")).sort(compareDecisionIDValues);
    group.minID = group.ids[0];
  }
  groups.sort(compareDecisionGroups);
  for (const group of groups) {
    if (group.entries.length === 1) {
      content.append(decisionRow(group.entries[0], selectedProject));
      continue;
    }
    const key = `decision-batch:${group.ids.join(",")}`;
    const batch = keyedDetails("item decision-batch", key);
    batch.dataset.renderKey = key;
    const summary = keyedSummaryNode(key);
    summary.textContent =
      `${group.entries.length} decisions · ${anomalyIDSet(group.entries).size} anomalies · ` +
      `${group.reason === "" ? "No reason" : group.reason} · ${formatLocalTime(group.at, "Time unknown")}`;
    batch.append(summary);
    for (const entry of group.entries) {
      batch.append(decisionRow(entry, selectedProject));
    }
    content.append(batch);
  }
  return content;
}

function decisionTimeMs(value) {
  const parsed = parseRfc3339(value);
  return parsed === null ? null : parsed.ms;
}

function compareDecisionIDValues(a, b) {
  const left = numericOrNull(a);
  const right = numericOrNull(b);
  if (left !== null && right !== null && left !== right) {
    return left - right;
  }
  return compareText(a, b);
}

function compareDecisionGroups(a, b) {
  if (a.atMs !== null && b.atMs !== null && a.atMs !== b.atMs) {
    return b.atMs - a.atMs;
  }
  if (a.atMs !== null && b.atMs === null) {
    return -1;
  }
  if (a.atMs === null && b.atMs !== null) {
    return 1;
  }
  if (a.atMs === null && b.atMs === null) {
    const atOrder = compareText(b.at, a.at);
    if (atOrder !== 0) {
      return atOrder;
    }
  }
  const reasonOrder = compareText(a.reason, b.reason);
  if (reasonOrder !== 0) {
    return reasonOrder;
  }
  return compareDecisionIDValues(a.minID, b.minID);
}

function decisionRow(entry, selectedProject) {
  const projectKey = attrValue(entry.project, "");
  const idKey = attrValue(entry.id, "?");
  const key = `decision:${projectKey}:${idKey}`;
  const category = decisionCategory(entry);
  const details = keyedDetails("item decision-item decision-row", key);
  details.dataset.renderKey = key;
  setData(details, "id", entry.id);
  setData(details, "project", entry.project);
  const summary = keyedSummaryNode(key);
  appendProjectLabel(summary, entry.project, selectedProject);
  summary.append(
    makeElement("span", "decision-question question multiline", fallbackText(entry.question, "Not specified")),
  );
  summary.append(makeElement("span", "status-pill decision-choice choice", fallbackText(entry.choice, "No choice")));
  const meta = makeElement("span", "decision-summary-meta");
  const categoryNode = makeElement("span", "decision-category", DECISION_CATEGORY_LABELS[category]);
  setData(categoryNode, "category", category);
  meta.append(categoryNode);
  const sourceWrap = makeElement("span", "decision-source-wrap");
  sourceWrap.append(
    document.createTextNode("source "),
    makeElement("span", "decision-source", fallbackText(entry.source, "unknown")),
  );
  meta.append(sourceWrap);
  const userDecision = category === "user";
  const who = userDecision ? "User" : "Agent";
  const whoWrap = makeElement("span", "decision-who-wrap");
  whoWrap.append(document.createTextNode("decided by "), makeElement("span", "decision-who decided-by", who));
  meta.append(whoWrap);
  const byWrap = makeElement("span", "decision-by-wrap");
  byWrap.append(
    document.createTextNode("recorded by "),
    makeElement("span", "decision-by by", fallbackText(entry.by, "No session")),
  );
  meta.append(byWrap);
  meta.append(makeElement("span", "at", formatLocalTime(entry.at, "Time unknown")));
  if (textOf(entry.corrected_at) !== "") {
    const corrected = makeElement("span", "corrected-indicator");
    corrected.append(
      document.createTextNode("Corrected "),
      makeElement("span", "corrected-at", formatLocalTime(entry.corrected_at, "Time unknown")),
    );
    meta.append(corrected);
  }
  summary.append(meta);
  details.append(summary);

  const fields = makeElement("dl", "fields");
  if (!userDecision || asArray(entry.options).length > 0) {
    appendFieldNode(fields, "Options", optionsNode(entry.options), "options-wrap");
  }
  if (!userDecision || textOf(entry.reason) !== "") {
    appendFieldText(fields, "Reason", entry.reason, "reason multiline", "None");
  }
  if (!userDecision || textOf(entry.undo) !== "") {
    appendFieldText(fields, "How to undo", entry.undo, "undo multiline", "None");
  }
  appendFieldNode(fields, "Item", itemNode(entry.item, selectedProject), "item-field");
  details.append(fields);
  return details;
}

const OUTCOME_CHARTS = [
  { field: "units_landed", title: "Units landed", empty: "No units landed in the last 30 days" },
  { field: "units_completed", title: "Units completed", empty: "No units completed in the last 30 days" },
  {
    field: "work_items_completed",
    title: "Work items completed",
    empty: "No work items completed in the last 30 days",
  },
  { field: "tasks_completed", title: "Tasks completed", empty: "No tasks completed in the last 30 days" },
];

const TOKEN_CLASSES = [
  { field: "input", label: "Input" },
  { field: "output", label: "Output" },
  { field: "cache_read", label: "Cache read" },
  { field: "cache_creation", label: "Cache creation" },
];

const PHASE_KIND_ORDER = ["unit", "work-item", "task"];
const CI_EMPTY_TEXT = "No CI records in the last 30 days";
const TOKEN_EMPTY_TEXT = "No attributed tokens in the last 30 days";
const RETURNS_EMPTY_TEXT = "No returns in the last 30 days";

function renderStats(body, data, selectedProject) {
  const entries = validItems(data.stats).filter((entry) => matchesProject(entry, selectedProject));
  if (entries.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of entries) {
    body.append(statsEntry(entry));
  }
}

function statsEntry(entry) {
  const projectKey = attrValue(entry.project, "");
  const article = makeElement("article", "item stats");
  article.dataset.renderKey = `stats:${projectKey}`;
  setData(article, "project", entry.project);
  article.append(makeElement("h3", "stats-project multiline", fallbackText(entry.project, "No project")));

  const window = projectWindow(entry);
  const rangeText = window === null ? "None" : `${window.first} to ${window.last}`;
  article.append(
    makeElement(
      "p",
      "stats-window",
      window === null
        ? "Window: None"
        : `Window: ${window.first} to ${window.last} (last 30 local calendar days)`,
    ),
  );
  article.append(statsMethod(projectKey));

  const outcomes = objectItem(entry.outcomes);
  const returned = objectItem(entry.returned);
  const ci = objectItem(entry.ci);
  const tokens = objectItem(entry.tokens);

  article.append(statsKeyNumbers(entry, outcomes, returned, ci, tokens));

  const phaseEntries = phaseEntriesOf(entry.phases);
  const grouped = phaseEntries === null ? null : groupPhases(phaseEntries);
  const orderedPhases = grouped === null ? [] : grouped.groups.flatMap((group) => group.entries);

  const cycle = makeElement("div", "stat-group stats-cycle-time");
  cycle.append(makeElement("h4", "", "Cycle time"));
  cycle.append(phaseCompareChart(projectKey, rangeText, phaseEntries, grouped));
  if (phaseEntries === null) {
    cycle.append(makeElement("p", "stat-none phase-trends-empty", "Unavailable"));
  } else if (orderedPhases.length === 0 || !orderedPhases.some((item) => hasPhaseTrend(item.phase))) {
    cycle.append(makeElement("p", "stat-none phase-trends-empty", "No phase trends in the last 30 days"));
  } else {
    const usedKeys = new Set();
    for (const item of orderedPhases) {
      const baseKey = phaseTrendKey(projectKey, item.phase, item.index);
      let key = baseKey;
      let suffix = 2;
      while (usedKeys.has(key)) {
        key = `${baseKey}:${suffix}`;
        suffix += 1;
      }
      usedKeys.add(key);
      cycle.append(phaseTrendChart(rangeText, item.phase, key));
    }
  }
  cycle.append(ciChart(projectKey, rangeText, ci));
  article.append(cycle);

  const flow = makeElement("div", "stat-group stats-flow-quality");
  flow.append(makeElement("h4", "", "Flow and quality"));
  for (const config of OUTCOME_CHARTS) {
    flow.append(outcomesChart(projectKey, rangeText, outcomes, config));
  }
  flow.append(returnsChart(projectKey, rangeText, returned));
  flow.append(reportedContentGroup(entry.reported_content));
  article.append(flow);

  const tokensGroup = makeElement("div", "stat-group stats-tokens");
  tokensGroup.append(makeElement("h4", "", "Token usage"));
  tokensGroup.append(tokensDailyChart(projectKey, rangeText, tokens));
  tokensGroup.append(tokenClassesChart(projectKey, rangeText, tokens));
  article.append(tokensGroup);
  return article;
}

function statsMethod(projectKey) {
  const key = `stats-method:${projectKey}`;
  const details = keyedDetails("stats-method", key);
  details.dataset.renderKey = key;
  const summary = keyedSummaryNode(key);
  summary.textContent = "How these numbers are counted";
  details.append(summary);
  for (const text of [
    "All statistics use the last 30 local calendar days, from 00:00 on the first day through the end of today.",
    "Phase durations and returns count ended items in that window. Units count Landed and Completed; work items and tasks count Completed only. Withdrawn and unfinished items are excluded.",
    "Token usage counts tokens attributed to sessions recorded in the ledger, grouped by local calendar day.",
    "CI duration uses the target-ci metric, grouped by local calendar day.",
    "Reported content is the current snapshot and has no history.",
  ]) {
    details.append(makeElement("p", "stats-method-text", text));
  }
  return details;
}

function statsKeyNumbers(entry, outcomes, returned, ci, tokens) {
  const group = makeElement("div", "stat-group stats-key-numbers");
  group.append(makeElement("h4", "", "Key numbers"));
  const tiles = makeElement("div", "stat-tiles");

  const returnsCount = returned === null ? null : numericOrNull(returned.count);
  tiles.append(
    keyCard(
      "returns",
      "Returns",
      returnsCount === null ? "Unavailable" : `${returnsCount} ${plural(returnsCount, "time")}`,
      "Last 30 days",
    ),
  );

  const ciState = classifyCI(ci);
  let ciValue = "Unavailable";
  let ciMeta = "Unavailable";
  if (ciState.state === "no-records") {
    ciValue = "None";
    ciMeta = CI_EMPTY_TEXT;
  } else if (ciState.state === "records") {
    ciValue = `median ${formatDuration(ciState.median)}`;
    ciMeta = `${ciState.count} ${plural(ciState.count, "run")}`;
  }
  tiles.append(keyCard("ci-duration", "CI duration", ciValue, ciMeta));

  const tokenSum = tokens === null ? null : numericOrNull(tokens.sum);
  tiles.append(
    keyCard(
      "tokens",
      "Token usage",
      tokenSum === null ? "Unavailable" : `${formatCompactCount(tokenSum)} tokens`,
      tokenSum === null ? "Unavailable" : `Exact: ${formatExactCount(tokenSum)} tokens`,
    ),
  );

  const landed = outcomes === null ? null : numericOrNull(outcomes.units_landed);
  const completed = outcomes === null ? null : numericOrNull(outcomes.units_completed);
  const unitsAvailable = landed !== null && completed !== null;
  tiles.append(
    keyCard(
      "units-finished",
      "Units finished",
      unitsAvailable ? String(landed + completed) : "Unavailable",
      unitsAvailable ? `${landed} landed · ${completed} completed` : "Unavailable",
    ),
  );

  group.append(tiles);
  return group;
}

function keyCard(name, label, value, meta) {
  const card = makeElement("div", "tile key-card");
  card.dataset.card = name;
  card.append(
    makeElement("span", "stat-label", label),
    makeElement("span", "stat-value", value),
    makeElement("span", "stat-meta", meta),
  );
  return card;
}

function classifyCI(ci) {
  if (ci === null) {
    return { state: "unavailable" };
  }
  const medianRaw = ci.median_seconds;
  const medianNum = numericOrNull(medianRaw);
  const countNum = numericOrNull(ci.count);
  if (medianRaw === null || countNum === 0) {
    return { state: "no-records" };
  }
  if (medianNum === null || countNum === null) {
    return { state: "unavailable" };
  }
  return { state: "records", median: medianNum, count: countNum };
}

function projectWindow(entry) {
  for (const value of [entry.outcomes, entry.returned, entry.tokens]) {
    const object = objectItem(value);
    if (object === null) {
      continue;
    }
    const range = trendDateRange(object.trend);
    if (range !== null) {
      return range;
    }
  }
  return null;
}

function trendDateRange(value) {
  if (!Array.isArray(value)) {
    return null;
  }
  const dates = [];
  for (const item of validItems(value)) {
    const date = textOf(item.date);
    if (date !== "") {
      dates.push(date);
    }
  }
  if (dates.length === 0) {
    return null;
  }
  return { first: dates[0], last: dates[dates.length - 1] };
}

function phaseEntriesOf(phases) {
  if (!Array.isArray(phases)) {
    return null;
  }
  const entries = [];
  phases.forEach((phase, index) => {
    if (phase !== null && typeof phase === "object" && !Array.isArray(phase)) {
      entries.push({ phase, index });
    }
  });
  return entries;
}

function phaseKindLabel(kind) {
  return KIND_NAMES[kind] || fallbackText(kind, "Phase");
}

function groupPhases(entries) {
  const groups = new Map();
  for (const entry of entries) {
    const kind = textOf(entry.phase.kind);
    let group = groups.get(kind);
    if (!group) {
      group = { kind, label: phaseKindLabel(kind), entries: [] };
      groups.set(kind, group);
    }
    group.entries.push(entry);
  }
  for (const group of groups.values()) {
    group.entries.sort(comparePhaseEntries);
  }
  const rankOf = (kind) => {
    const index = PHASE_KIND_ORDER.indexOf(kind);
    return index < 0 ? PHASE_KIND_ORDER.length : index;
  };
  return {
    groups: Array.from(groups.values()).sort((left, right) => {
      const leftRank = rankOf(left.kind);
      const rightRank = rankOf(right.kind);
      if (leftRank !== rightRank) {
        return leftRank - rightRank;
      }
      if (leftRank < PHASE_KIND_ORDER.length) {
        return 0;
      }
      return compareText(left.kind, right.kind);
    }),
  };
}

function comparePhaseEntries(left, right) {
  const leftMedian = numericOrNull(left.phase.median_seconds);
  const rightMedian = numericOrNull(right.phase.median_seconds);
  if (leftMedian !== rightMedian) {
    if (leftMedian === null) {
      return 1;
    }
    if (rightMedian === null) {
      return -1;
    }
    return rightMedian - leftMedian;
  }
  const leftCount = numericOrNull(left.phase.count);
  const rightCount = numericOrNull(right.phase.count);
  if (leftCount !== rightCount) {
    if (leftCount === null) {
      return 1;
    }
    if (rightCount === null) {
      return -1;
    }
    return rightCount - leftCount;
  }
  return compareText(textOf(left.phase.name), textOf(right.phase.name));
}

function phaseCompareChart(projectKey, rangeText, phaseEntries, grouped) {
  const key = `chart:${projectKey}:phase-compare`;
  const title = "Phase duration";
  const unit = "Median time per transition";
  const columns = ["Phase", "Median", "Median (seconds)", "Count"];
  if (phaseEntries === null) {
    return chartFigure({
      chartType: "phase-compare",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const entries = grouped.groups.flatMap((group) => group.entries);
  if (entries.length === 0) {
    const empty = "No completed items in the last 30 days";
    return chartFigure({
      chartType: "phase-compare",
      key,
      title,
      unit,
      current: "None",
      rangeText,
      summary: empty,
      plotNode: comparisonBars([], { emptyText: empty }),
      columns,
      rows: [],
    });
  }
  let slowest = null;
  for (const entry of entries) {
    const median = numericOrNull(entry.phase.median_seconds);
    if (median !== null && (slowest === null || median > slowest.median)) {
      slowest = { median, phase: entry.phase };
    }
  }
  const current =
    slowest === null
      ? "None"
      : `Slowest: ${formatDuration(slowest.median)} (${phaseLabel(slowest.phase)})`;
  const plotNode = makeElement("div", "phase-compare-plot");
  for (const group of grouped.groups) {
    const groupNode = makeElement("div", "chart-group");
    groupNode.append(makeElement("h5", "chart-group-title", group.label));
    const items = group.entries.map((entry) => {
      const label = phaseLabel(entry.phase);
      const median = numericOrNull(entry.phase.median_seconds);
      const display = phaseDurationSummary(entry.phase);
      return {
        label,
        value: median === null ? 0 : median,
        display,
        tooltip: `${label}: ${display}`,
      };
    });
    groupNode.append(comparisonBars(items));
    plotNode.append(groupNode);
  }
  const rows = entries.map((entry) => {
    const median = numericOrNull(entry.phase.median_seconds);
    const count = numericOrNull(entry.phase.count);
    return [
      phaseLabel(entry.phase),
      median === null ? "None" : formatDuration(median),
      median === null ? "None" : String(Math.round(median)),
      count === null ? "None" : String(count),
    ];
  });
  return chartFigure({
    chartType: "phase-compare",
    key,
    title,
    unit,
    current,
    rangeText,
    summary: `Summary: ${entries.length} ${plural(entries.length, "phase")}.`,
    plotNode,
    columns,
    rows,
  });
}

function phaseDurationSummary(phase) {
  const median = numericOrNull(phase.median_seconds);
  const count = numericOrNull(phase.count);
  if (median === null || count === null || count === 0) {
    return "None";
  }
  return `median ${formatDuration(median)} · ${count} ${plural(count, "time")}`;
}

function phaseTrendEntries(trendValue) {
  const entries = [];
  for (const item of validItems(trendValue)) {
    const date = textOf(item.date);
    if (date === "") {
      continue;
    }
    const median = numericOrNull(item.median_seconds);
    const count = numericOrNull(item.count);
    let tooltip = `${date}: ${median === null ? "None" : formatDuration(median)}`;
    if (count !== null) {
      tooltip += `, ${count} ${plural(count, "time")}`;
    }
    entries.push({ date, median, count, tooltip });
  }
  entries.sort((left, right) => compareText(left.date, right.date));
  return entries;
}

function hasPhaseTrend(phase) {
  return phaseTrendEntries(phase.trend).some((entry) => entry.median !== null);
}

function phaseTrendChart(rangeText, phase, key) {
  const title = `Time for ${phaseLabel(phase)}`;
  const unit = "Median duration";
  const entries = phaseTrendEntries(phase.trend);
  const visible = entries.filter((entry) => entry.median !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const emptyText = "No daily data for this phase";
  const allZero = visible.length > 0 && visible.every((entry) => entry.median <= 0);
  const current = latest === null ? "Latest: None" : `Latest: ${formatDuration(latest.median)} (${latest.date})`;
  const summary =
    visible.length === 0 || allZero ? emptyText : `Summary: ${visible.length} ${plural(visible.length, "day")}.`;
  const plotNode = trend(
    entries.map((entry) => ({ date: entry.date, value: entry.median, tooltip: entry.tooltip })),
    title,
    formatDuration,
    { unit, emptyText },
  );
  const rows = entries.map((entry) => [
    entry.date,
    entry.median === null ? "None" : formatDuration(entry.median),
    entry.median === null ? "None" : String(Math.round(entry.median)),
    entry.count === null ? "None" : String(entry.count),
  ]);
  return chartFigure({
    chartType: "phase",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns: ["Date", "Median", "Median (seconds)", "Count"],
    rows,
  });
}

function ciTrendEntries(trendValue) {
  const entries = [];
  for (const item of validItems(trendValue)) {
    const date = textOf(item.date);
    if (date === "") {
      continue;
    }
    const median = numericOrNull(item.median_seconds);
    const count = numericOrNull(item.count);
    let tooltip = `${date}: ${median === null ? "None" : formatDuration(median)}`;
    if (count !== null) {
      tooltip += `, ${count} ${plural(count, "run")}`;
    }
    entries.push({ date, median, count, tooltip });
  }
  entries.sort((left, right) => compareText(left.date, right.date));
  return entries;
}

function ciChart(projectKey, rangeText, ci) {
  const key = `chart:${projectKey}:ci`;
  const title = "CI duration";
  const unit = "Median duration";
  const columns = ["Date", "Median", "Median (seconds)", "Runs"];
  const state = classifyCI(ci);
  if (state.state === "unavailable") {
    return chartFigure({
      chartType: "ci",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const entries = state.state === "no-records" ? [] : ciTrendEntries(ci.trend);
  const visible = entries.filter((entry) => entry.median !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const allZero = visible.length > 0 && visible.every((entry) => entry.median <= 0);
  const current = latest === null ? "Latest: None" : `Latest: ${formatDuration(latest.median)} (${latest.date})`;
  const summary =
    visible.length === 0 || allZero ? CI_EMPTY_TEXT : `Summary: ${visible.length} ${plural(visible.length, "day")}.`;
  const plotNode = trend(
    entries.map((entry) => ({ date: entry.date, value: entry.median, tooltip: entry.tooltip })),
    title,
    formatDuration,
    { unit, emptyText: CI_EMPTY_TEXT },
  );
  const rows = entries.map((entry) => [
    entry.date,
    entry.median === null ? "None" : formatDuration(entry.median),
    entry.median === null ? "None" : String(Math.round(entry.median)),
    entry.count === null ? "None" : String(entry.count),
  ]);
  return chartFigure({
    chartType: "ci",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns,
    rows,
  });
}

function outcomeEntries(trendValue, field) {
  const entries = [];
  for (const item of validItems(trendValue)) {
    const date = textOf(item.date);
    if (date === "") {
      continue;
    }
    entries.push({ date, value: numericOrNull(item[field]) });
  }
  entries.sort((left, right) => compareText(left.date, right.date));
  return entries;
}

function outcomesChart(projectKey, rangeText, outcomes, config) {
  const key = `chart:${projectKey}:outcomes:${config.field}`;
  const title = config.title;
  const unit = "Count per day";
  const columns = ["Date", "Count"];
  const total = outcomes === null ? null : numericOrNull(outcomes[config.field]);
  if (outcomes === null || total === null || !Array.isArray(outcomes.trend)) {
    return chartFigure({
      chartType: "outcomes",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const entries = outcomeEntries(outcomes.trend, config.field);
  const visible = entries.filter((entry) => entry.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const allZero = visible.length === 0 || visible.every((entry) => entry.value <= 0);
  const current =
    latest === null ? "Latest: None" : `Latest: ${formatExactCount(latest.value)} (${latest.date})`;
  const summary = allZero ? config.empty : `Summary: ${visible.length} ${plural(visible.length, "day")}.`;
  const plotNode = barChart(
    entries.map((entry) => ({ date: entry.date, value: entry.value })),
    title,
    formatExactCount,
    { unit, emptyText: config.empty },
  );
  const rows = entries.map((entry) => [
    entry.date,
    entry.value === null ? "None" : formatExactCount(entry.value),
  ]);
  return chartFigure({
    chartType: "outcomes",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns,
    rows,
  });
}

function returnsChart(projectKey, rangeText, returned) {
  const key = `chart:${projectKey}:returned`;
  const title = "Returns";
  const unit = "Returns per day";
  const columns = ["Date", "Returns"];
  const total = returned === null ? null : numericOrNull(returned.count);
  if (returned === null || total === null || !Array.isArray(returned.trend)) {
    return chartFigure({
      chartType: "returned",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const entries = outcomeEntries(returned.trend, "count");
  const visible = entries.filter((entry) => entry.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const allZero = visible.length === 0 || visible.every((entry) => entry.value <= 0);
  const emptyText = total === 0 && allZero ? RETURNS_EMPTY_TEXT : "No daily data in the last 30 days";
  const current =
    latest === null ? "Latest: None" : `Latest: ${formatExactCount(latest.value)} (${latest.date})`;
  const summary = allZero ? emptyText : `Summary: ${visible.length} ${plural(visible.length, "day")}.`;
  const plotNode = barChart(
    entries.map((entry) => ({ date: entry.date, value: entry.value })),
    title,
    formatExactCount,
    { unit, emptyText },
  );
  const rows = entries.map((entry) => [
    entry.date,
    entry.value === null ? "None" : formatExactCount(entry.value),
  ]);
  return chartFigure({
    chartType: "returned",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns,
    rows,
  });
}

function tokenTrendEntries(trendValue) {
  const entries = [];
  for (const item of validItems(trendValue)) {
    const date = textOf(item.date);
    if (date === "") {
      continue;
    }
    const entry = { date };
    for (const field of ["sum", "input", "output", "cache_read", "cache_creation"]) {
      entry[field] = numericOrNull(item[field]);
    }
    entry.tooltip = tokenDayTooltip(entry);
    entries.push(entry);
  }
  entries.sort((left, right) => compareText(left.date, right.date));
  return entries;
}

function tokenDayTooltip(entry) {
  const total = entry.sum === null ? "None" : formatExactCount(entry.sum);
  const classes = TOKEN_CLASSES.map((item) => {
    const value = entry[item.field];
    return `${item.label} ${value === null ? "None" : formatExactCount(value)}`;
  }).join(", ");
  return `${entry.date}: ${total} tokens (${classes})`;
}

function exactOrNone(value) {
  return value === null ? "None" : formatExactCount(value);
}

function tokensDailyChart(projectKey, rangeText, tokens) {
  const key = `chart:${projectKey}:tokens`;
  const title = "Token usage by day";
  const unit = "Tokens";
  const columns = ["Date", "Total", "Input", "Output", "Cache read", "Cache creation"];
  if (tokens === null || !Array.isArray(tokens.trend)) {
    return chartFigure({
      chartType: "tokens",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const entries = tokenTrendEntries(tokens.trend);
  const visible = entries.filter((entry) => entry.sum !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const allZero = visible.length === 0 || visible.every((entry) => entry.sum <= 0);
  const current =
    latest === null
      ? "Latest: None"
      : `Latest: ${formatCompactCount(latest.sum)} tokens (exact ${formatExactCount(latest.sum)})`;
  const summary = allZero ? TOKEN_EMPTY_TEXT : `Summary: ${visible.length} ${plural(visible.length, "day")}.`;
  const plotNode = trend(
    entries.map((entry) => ({ date: entry.date, value: entry.sum, tooltip: entry.tooltip })),
    title,
    formatCompactCount,
    { unit, emptyText: TOKEN_EMPTY_TEXT },
  );
  const rows = entries.map((entry) => [
    entry.date,
    exactOrNone(entry.sum),
    exactOrNone(entry.input),
    exactOrNone(entry.output),
    exactOrNone(entry.cache_read),
    exactOrNone(entry.cache_creation),
  ]);
  return chartFigure({
    chartType: "tokens",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns,
    rows,
  });
}

function tokenClassesChart(projectKey, rangeText, tokens) {
  const key = `chart:${projectKey}:token-classes`;
  const title = "Token usage by class";
  const unit = "Tokens";
  const columns = ["Class", "Tokens", "Share"];
  let classes = null;
  if (tokens !== null) {
    const items = [];
    for (let index = 0; index < TOKEN_CLASSES.length; index += 1) {
      const config = TOKEN_CLASSES[index];
      const value = numericOrNull(tokens[config.field]);
      if (value === null) {
        items.length = 0;
        break;
      }
      items.push({
        order: index,
        label: config.label,
        value: value > 0 ? Math.round(value) : 0,
      });
    }
    if (items.length === TOKEN_CLASSES.length) {
      classes = items;
    }
  }
  if (classes === null) {
    return chartFigure({
      chartType: "token-classes",
      key,
      title,
      unit,
      current: "Unavailable",
      rangeText,
      summary: "Unavailable",
      plotNode: chartEmptyNode("Unavailable"),
      columns,
      rows: [],
    });
  }
  const total = classes.reduce((sum, item) => sum + item.value, 0);
  const sorted = classes
    .slice()
    .sort((left, right) => right.value - left.value || left.order - right.order);
  const current = `Total: ${formatCompactCount(total)} tokens (exact ${formatExactCount(total)})`;
  const summary = total === 0 ? TOKEN_EMPTY_TEXT : `Summary: ${classes.length} classes.`;
  const plotNode =
    total === 0
      ? rankingBars([], { emptyText: TOKEN_EMPTY_TEXT })
      : rankingBars(classes.map((item) => ({ label: item.label, value: item.value })));
  const rows = sorted.map((item) => [
    item.label,
    formatExactCount(item.value),
    total > 0 ? formatShare(item.value, total) : "None",
  ]);
  return chartFigure({
    chartType: "token-classes",
    key,
    title,
    unit,
    current,
    rangeText,
    summary,
    plotNode,
    columns,
    rows,
  });
}

function reportedContentGroup(reportedValue) {
  const reported = objectItem(reportedValue);
  const group = makeElement("div", "stat-group reported-content");
  group.append(makeElement("h4", "", "Reported content"));
  const fields = makeElement("dl", "fields reported-content-values stat-tiles");
  for (const [label, field] of [
    ["Required", "required"],
    ["Missing", "missing"],
    ["Mismatched", "mismatched"],
    ["Corrected", "corrected"],
  ]) {
    const value = reported === null ? null : numericOrNull(reported[field]);
    const row = makeElement("div", "field tile");
    const dd = makeElement("dd", "reported-content-value", value === null ? "Unavailable" : String(value));
    dd.dataset.field = field;
    row.append(makeElement("dt", "", label), dd);
    fields.append(row);
  }
  group.append(fields);
  return group;
}

function chartFigure({
  chartType,
  key,
  title,
  unit,
  current,
  rangeText,
  summary,
  plotNode,
  columns,
  rows,
}) {
  const figure = makeElement("figure", "stat-chart");
  figure.dataset.renderKey = key;
  figure.dataset.chart = chartType;
  figure.dataset.chartKey = key;
  const caption = makeElement("figcaption");
  caption.append(
    makeElement("h5", "chart-title", title),
    makeElement("span", "chart-unit", unit),
    makeElement("span", "chart-current", current),
    makeElement("span", "chart-range", `Date range: ${rangeText}`),
  );
  figure.append(caption);
  const plot = makeElement("div", "chart-plot");
  plot.setAttribute("tabindex", "0");
  plot.setAttribute("role", "img");
  plot.setAttribute("aria-label", chartAria(title, unit, rangeText, current, summary));
  plot.dataset.focusKey = `chart-plot:${key}`;
  plot.dataset.chartPlot = chartType;
  if (plotNode !== null && plotNode !== undefined) {
    plot.append(plotNode);
  }
  const tooltip = makeElement("div", "chart-tooltip");
  tooltip.setAttribute("role", "tooltip");
  tooltip.hidden = true;
  plot.append(tooltip);
  figure.append(plot);
  const details = dataTable(columns, rows, title, key);
  if (details !== null && details !== undefined) {
    const summary = details.querySelector(":scope > summary");
    if (summary !== null) {
      summary.setAttribute("aria-label", `Data table: ${title} (${key})`);
    }
    figure.append(details);
  }
  return figure;
}

function chartAria(title, unit, rangeText, current, summary) {
  return `${title}. Unit: ${unit}. Date range: ${rangeText}. Current: ${current}. ${summary}`;
}

function chartEmptyNode(text) {
  return makeElement("p", "chart-empty", text);
}

function phaseLabel(phase) {
  const kind = KIND_NAMES[phase.kind] || fallbackText(phase.kind, "Phase");
  const from = fallbackText(phase.from_label, textOf(phase.from));
  const to = fallbackText(phase.to_label, textOf(phase.to));
  let detail = from;
  if (from !== "" && to !== "") {
    detail = `${from} → ${to}`;
  } else if (from === "") {
    detail = to;
  }
  return detail === "" ? kind : `${kind} (${detail})`;
}

function phaseTrendKey(projectKey, phase, index) {
  const kind = textOf(phase.kind);
  const name = textOf(phase.name);
  if (name !== "") {
    return `chart:${projectKey}:phase:${kind}:${name}`;
  }
  const from = textOf(phase.from);
  const to = textOf(phase.to);
  if (from !== "" || to !== "") {
    if (to !== "") {
      return `chart:${projectKey}:phase:${kind}:${from}..${to}`;
    }
    return `chart:${projectKey}:phase:${kind}:${from}:${index}`;
  }
  return `chart:${projectKey}:phase:${kind}:${index}`;
}

function asArray(value) {
  return Array.isArray(value) ? value : [];
}

function validItems(value) {
  return asArray(value).filter((item) => item !== null && typeof item === "object" && !Array.isArray(item));
}

function makeElement(tag, className, text) {
  const node = document.createElement(tag);
  if (className) {
    node.className = className;
  }
  if (text !== undefined && text !== null) {
    node.textContent = String(text);
  }
  return node;
}

function textOf(value) {
  if (value === null || value === undefined) {
    return "";
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? String(value) : "";
  }
  return String(value);
}

function fallbackText(value, fallback) {
  const text = textOf(value);
  return text === "" ? fallback : text;
}

function attrValue(value, fallback = "") {
  const text = textOf(value);
  return text === "" ? fallback : text;
}

function numericOrNull(value) {
  if (value === null || value === undefined || value === "") {
    return null;
  }
  const number = Number(value);
  return Number.isFinite(number) ? number : null;
}

function setData(node, key, value) {
  const text = attrValue(value, "");
  if (text !== "") {
    node.dataset[key] = text;
  }
}

function keyedDetails(className, key) {
  const details = makeElement("details", className);
  if (key) {
    details.dataset.key = key;
  }
  return details;
}

function keyedSummaryNode(key, className) {
  const summary = makeElement("summary", className);
  if (key) {
    summary.dataset.focusKey = key;
  }
  return summary;
}

function sameProject(project, selectedProject) {
  const selected = typeof selectedProject === "string" ? selectedProject.trim().toLowerCase() : "";
  if (selected === "") {
    return false;
  }
  return textOf(project).trim().toLowerCase() === selected;
}

function shortenIssue(issue, selectedProject) {
  const text = textOf(issue);
  const match = ISSUE_REF_RE.exec(text);
  if (match === null || !sameProject(match[1], selectedProject)) {
    return null;
  }
  return { short: `#${match[2]}`, full: match[0] };
}

function appendProjectLabel(container, project, selectedProject) {
  if (!sameProject(project, selectedProject)) {
    container.append(projectSpan(project));
  }
}

function projectSpan(project) {
  return makeElement("span", "project multiline", fallbackText(project, "No project"));
}

function appendBlockedCount(container, units) {
  const count = units.filter((unit) => validItems(unit.blocked).length > 0).length;
  if (count > 0) {
    container.append(makeElement("span", "badge blocked-count", `${count} blocked`));
  }
}

function itemIssueNode(issue, selectedProject) {
  const shortened = shortenIssue(issue, selectedProject);
  const span = makeElement("span", "item-issue multiline", shortened === null ? issue : shortened.short);
  if (shortened !== null) {
    span.setAttribute("title", shortened.full);
  }
  return span;
}

function itemNode(item, selectedProject) {
  const span = makeElement("span", "item-ref");
  appendItem(span, item, selectedProject);
  return span;
}

function appendItem(container, item, selectedProject) {
  if (item === null || item === undefined || typeof item !== "object") {
    container.append(makeElement("span", "item-missing", "No item"));
    return;
  }
  const kind = KIND_NAMES[item.kind] || fallbackText(item.kind, "Item");
  const id = attrValue(item.id, "?");
  const wrap = makeElement("span", "item");
  wrap.append(makeElement("span", "item-kind", `${kind} ${id}`));
  const title = textOf(item.title);
  if (title !== "") {
    wrap.append(document.createTextNode(" "), makeElement("span", "item-title multiline", title));
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    wrap.append(document.createTextNode(" "), itemIssueNode(issue, selectedProject));
  }
  container.append(wrap);
}

function appendFieldText(dl, label, value, className, fallback = "None") {
  const row = makeElement("div", "field");
  row.append(
    makeElement("dt", "", label),
    makeElement("dd", className, fallbackText(value, fallback)),
  );
  dl.append(row);
}

function appendFieldNode(dl, label, node, className) {
  const row = makeElement("div", "field");
  row.append(makeElement("dt", "", label));
  const dd = makeElement("dd", className);
  dd.append(node);
  row.append(dd);
  dl.append(row);
}

function optionsNode(options) {
  const list = asArray(options);
  if (list.length === 0) {
    return makeElement("span", "no-options", "No options");
  }
  const ol = makeElement("ol", "options");
  for (const option of list) {
    ol.append(makeElement("li", "option multiline", fallbackText(option, "None")));
  }
  return ol;
}

function appendEmpty(parent, text = "None") {
  const empty = makeElement("p", "empty", text);
  empty.dataset.empty = "";
  parent.append(empty);
}

function sectionBody(section) {
  let body = section.querySelector(":scope > [data-section-body]");
  if (!body) {
    body = makeElement("div", "section-body");
    body.dataset.sectionBody = "";
    section.append(body);
  }
  return body;
}

function updateSectionCount(section, count) {
  if (typeof count !== "number" && typeof count !== "string") {
    return;
  }
  const countNode = section.querySelector(":scope > h2 [data-section-count]");
  if (countNode) {
    const text = typeof count === "string" ? count : `(${count})`;
    if (countNode.textContent !== text) {
      countNode.textContent = text;
    }
  }
}

function patchChildren(parent, candidate) {
  const existingChildren = Array.from(parent.childNodes);
  const candidateChildren = Array.from(candidate.childNodes);
  const existingByKey = new Map();
  const existingKeys = matchKeys(existingChildren);
  existingChildren.forEach((node, index) => {
    existingByKey.set(existingKeys[index], node);
  });
  const candidateKeys = matchKeys(candidateChildren);
  const ordered = candidateChildren.map((candidateNode, index) => {
    const existingNode = existingByKey.get(candidateKeys[index]);
    if (!existingNode) {
      return candidateNode;
    }
    return patchNode(existingNode, candidateNode);
  });
  for (let index = 0; index < ordered.length; index += 1) {
    const node = ordered[index];
    const current = parent.childNodes[index];
    if (current !== node) {
      parent.insertBefore(node, current || null);
    }
  }
  while (parent.childNodes.length > ordered.length) {
    parent.removeChild(parent.lastChild);
  }
}

function matchKeys(nodes) {
  const keys = [];
  const keyedCounts = new Map();
  let unkeyedIndex = 0;
  for (const node of nodes) {
    const key = node.nodeType === Node.ELEMENT_NODE ? node.getAttribute("data-render-key") : null;
    if (key) {
      const count = (keyedCounts.get(key) || 0) + 1;
      keyedCounts.set(key, count);
      keys.push(`k:${key}#${count}`);
    } else {
      keys.push(`u:${unkeyedIndex}`);
      unkeyedIndex += 1;
    }
  }
  return keys;
}

function patchNode(existing, candidate) {
  if (existing.nodeType !== candidate.nodeType) {
    return candidate;
  }
  if (existing.nodeType !== Node.ELEMENT_NODE) {
    if (existing.nodeValue !== candidate.nodeValue) {
      existing.nodeValue = candidate.nodeValue;
    }
    return existing;
  }
  if (existing.namespaceURI !== candidate.namespaceURI || existing.tagName !== candidate.tagName) {
    return candidate;
  }
  if (
    (existing.getAttribute("data-render-key") || "") !==
    (candidate.getAttribute("data-render-key") || "")
  ) {
    return candidate;
  }
  syncAttributes(existing, candidate);
  patchChildren(existing, candidate);
  return existing;
}

function syncAttributes(existing, candidate) {
  for (const attr of Array.from(candidate.attributes)) {
    if (preserveAttribute(candidate, attr.name) && !(attr.name === "open" && candidate.open)) {
      continue;
    }
    if (existing.getAttribute(attr.name) !== attr.value) {
      existing.setAttribute(attr.name, attr.value);
    }
  }
  for (const attr of Array.from(existing.attributes)) {
    if (candidate.hasAttribute(attr.name) || preserveAttribute(existing, attr.name)) {
      continue;
    }
    existing.removeAttribute(attr.name);
  }
}

function preserveAttribute(element, name) {
  if (element.tagName === "DETAILS" && name === "open") {
    return true;
  }
  if (name === "aria-expanded" && element.classList && element.classList.contains("unit-toggle")) {
    return true;
  }
  if (name === "hidden" && element.hasAttribute("data-unit-details")) {
    return true;
  }
  return false;
}

function dedupeKeys(container, property) {
  const attribute = property === "focusKey" ? "data-focus-key" : "data-render-key";
  const seen = new Map();
  for (const node of container.querySelectorAll(`[${attribute}]`)) {
    const key = node.getAttribute(attribute);
    if (!key) {
      continue;
    }
    const count = (seen.get(key) || 0) + 1;
    seen.set(key, count);
    if (count > 1) {
      let extra = count;
      let unique = `${key}#${extra}`;
      while (seen.has(unique)) {
        extra += 1;
        unique = `${key}#${extra}`;
      }
      node.setAttribute(attribute, unique);
      seen.set(unique, 1);
    }
  }
}

function collectOpenDetails() {
  const open = new Set();
  for (const details of document.querySelectorAll(`${SECTOR_QUERY} details[data-key]`)) {
    if (details.open) {
      open.add(details.dataset.key);
    }
  }
  return open;
}

function restoreOpenDetails(open) {
  if (open.size === 0) {
    return;
  }
  for (const details of document.querySelectorAll(`${SECTOR_QUERY} details[data-key]`)) {
    if (open.has(details.dataset.key) && !details.open) {
      details.open = true;
    }
  }
}

function collectOpenUnitCards() {
  const open = new Set();
  for (const details of document.querySelectorAll("#units [data-unit-details][data-unit-key]")) {
    if (!details.hidden) {
      open.add(details.dataset.unitKey);
    }
  }
  return open;
}

function collectOpenUnitColumns() {
  const open = new Set();
  for (const body of document.querySelectorAll("#units [data-column-body][data-column-key]")) {
    if (!body.hidden) {
      open.add(body.dataset.columnKey);
    }
  }
  return open;
}

function restoreOpenUnitColumns(open) {
  if (open.size === 0) {
    return;
  }
  for (const body of document.querySelectorAll("#units [data-column-body][data-column-key]")) {
    if (!open.has(body.dataset.columnKey)) {
      continue;
    }
    if (body.hidden) {
      body.hidden = false;
    }
    const column = body.closest(".unit-column");
    if (column !== null && column.dataset.expanded !== "true") {
      column.dataset.expanded = "true";
    }
    const toggle = column === null ? null : column.querySelector(".column-toggle[aria-controls]");
    if (toggle !== null && toggle.getAttribute("aria-controls") === body.id &&
      toggle.getAttribute("aria-expanded") !== "true") {
      toggle.setAttribute("aria-expanded", "true");
    }
  }
}

function restoreOpenUnitCards(open) {
  if (open.size === 0) {
    return;
  }
  for (const details of document.querySelectorAll("#units [data-unit-details][data-unit-key]")) {
    if (!open.has(details.dataset.unitKey)) {
      continue;
    }
    if (details.hidden) {
      details.hidden = false;
    }
    const card = details.parentElement;
    const toggle = card === null ? null : card.querySelector(".unit-toggle[aria-controls]");
    if (toggle !== null && toggle.getAttribute("aria-controls") === details.id &&
      toggle.getAttribute("aria-expanded") !== "true") {
      toggle.setAttribute("aria-expanded", "true");
    }
  }
}

function captureFocusKey() {
  const active = document.activeElement;
  if (!active || !active.dataset) {
    return null;
  }
  return active.dataset.focusKey || null;
}

function applySectionToggleFocusKeys() {
  for (const id of ["needs", "anomalies", "tasks", "decisions"]) {
    const section = document.getElementById(id);
    const toggle = section ? section.querySelector(":scope > h2 > .section-toggle") : null;
    if (toggle === null) {
      continue;
    }
    const key = `section-toggle:${id}`;
    if (toggle.dataset.focusKey !== key) {
      toggle.dataset.focusKey = key;
    }
  }
}

function restoreFocus(focusKey) {
  if (!focusKey) {
    return;
  }
  for (const node of document.querySelectorAll("[data-focus-key]")) {
    if (node.dataset.focusKey === focusKey) {
      node.focus({ preventScroll: true });
      return;
    }
  }
}

function collectInternalScroll() {
  const positions = new Map();
  for (const node of document.querySelectorAll("[data-scroll-key]")) {
    positions.set(node.dataset.scrollKey, { left: node.scrollLeft, top: node.scrollTop });
  }
  return positions;
}

function restoreInternalScroll(positions) {
  for (const node of document.querySelectorAll("[data-scroll-key]")) {
    const saved = positions.get(node.dataset.scrollKey);
    if (!saved) {
      continue;
    }
    if (node.scrollLeft !== saved.left) {
      node.scrollLeft = saved.left;
    }
    if (node.scrollTop !== saved.top) {
      node.scrollTop = saved.top;
    }
  }
}

function restoreScroll(x, y) {
  if (window.scrollX !== x || window.scrollY !== y) {
    window.scrollTo(x, y);
  }
}

function stableSignature(value) {
  return JSON.stringify(canonicalSignature(value));
}

function canonicalSignature(value) {
  if (value === null || value === undefined) {
    return null;
  }
  if (Array.isArray(value)) {
    return value.map(canonicalSignature);
  }
  if (typeof value === "object") {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = canonicalSignature(value[key]);
    }
    return sorted;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : String(value);
  }
  if (typeof value === "boolean" || typeof value === "string") {
    return value;
  }
  return String(value);
}

function displayItemSig(item) {
  if (item === null || item === undefined || typeof item !== "object") {
    return null;
  }
  return {
    kind: KIND_NAMES[item.kind] || fallbackText(item.kind, "Item"),
    id: attrValue(item.id, "?"),
    title: textOf(item.title),
    issue: textOf(item.issue),
  };
}

function optionsNodeSig(options) {
  return asArray(options).map((option) => fallbackText(option, "None"));
}

function itemText(item, selectedProject) {
  if (item === null || item === undefined || typeof item !== "object") {
    return "No item";
  }
  const kind = KIND_NAMES[item.kind] || fallbackText(item.kind, "Item");
  const id = attrValue(item.id, "?");
  let text = `${kind} ${id}`;
  const title = textOf(item.title);
  if (title !== "") {
    text += ` ${title}`;
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    const shortened = shortenIssue(issue, selectedProject);
    text += ` ${shortened === null ? issue : shortened.short}`;
  }
  return text;
}

function waitLineSig(wait, nowParsed, contextProject) {
  const kind = textOf(wait.kind);
  let phrase;
  if (kind === "answer") {
    phrase = `Waiting for an answer from ${fallbackText(wait.waited_session, "No session")}`;
  } else if (kind === "load") {
    phrase = "Waiting for machine load";
  } else if (kind === "conflict") {
    phrase = `Waiting because of a conflict with ${itemText(wait.waited_item, contextProject)}`;
  } else if (kind === "external") {
    phrase = "Waiting for an external condition";
  } else {
    phrase = `Waiting (${fallbackText(wait.kind, "unknown kind")})`;
  }
  let prefix = "";
  const workItem = wait.work_item;
  if (workItem !== null && workItem !== undefined && typeof workItem === "object") {
    const title = textOf(workItem.title);
    prefix = title === "" ? `${itemText(workItem, contextProject)}: ` : `${title}: `;
  }
  const reason = fallbackText(wait.reason, "No reason");
  const elapsed = elapsedSeconds(nowParsed, wait.started_at);
  const duration = elapsed === null ? "Time unknown" : formatDuration(elapsed);
  const context = textOf(contextProject);
  const showProject = !(context === "" || context.toLowerCase() === textOf(wait.project).toLowerCase());
  return {
    id: attrValue(wait.id, ""),
    project: showProject ? fallbackText(wait.project, "No project") : "",
    text: `${prefix}${phrase}: ${reason}, ${duration}`,
  };
}

function waitsSig(waitsValue, nowParsed, contextProject) {
  return validItems(waitsValue).map((wait) => waitLineSig(wait, nowParsed, contextProject));
}

function progressSignature(units) {
  return progressModel(units);
}

function needsSignature(data, nowParsed, project) {
  const waiting = validItems(data.waiting).filter((entry) => matchesProject(entry, project));
  return {
    project: textOf(project),
    waiting: waiting.map((entry) => {
      const elapsed = elapsedSeconds(nowParsed, entry.raised_at);
      const waited = elapsed === null ? "None" : formatDuration(elapsed);
      const kindLabel = entry.kind === "decision"
        ? "Decision needed"
        : entry.kind === "blocker"
          ? "Resolution needed"
          : fallbackText(entry.kind, "Pending item");
      return {
        id: attrValue(entry.id, ""),
        project: attrValue(entry.project, ""),
        projectLabel: fallbackText(entry.project, "No project"),
        kind: kindLabel,
        question: fallbackText(entry.question, "Not specified"),
        context: fallbackText(entry.context, "None"),
        options: optionsNodeSig(entry.options),
        recommendation: fallbackText(entry.recommendation, "None"),
        raisedBy: fallbackText(entry.raised_by, "No session"),
        item: displayItemSig(entry.item),
        waited,
      };
    }),
  };
}

function unitRowSig(unit, fallbackProject, nowParsed, contextProject) {
  const project = textOf(unit.project) !== "" ? unit.project : fallbackProject;
  const item = objectItem(unit.item);
  const column = boardColumn(item && item.status);
  return {
    id: attrValue(item && item.id, ""),
    project: attrValue(project, ""),
    projectLabel: fallbackText(project, "No project"),
    status: fallbackText(item && item.status, "Status unknown"),
    column: column.key,
    issueLabel: issueLabel(item, "Unit"),
    issueHref: issueHref(project, item),
    title: textOf(item && item.title),
    line: unitLine(unit, nowParsed),
    stuck: column.key !== "done" && unusuallyLong(unit, nowParsed),
    waits: waitsSig(unit.waits, nowParsed, contextProject),
  };
}

function taskRowSig(task, nowParsed, selectedProject) {
  const rowProject = textOf(task.project) || textOf(selectedProject);
  const item = objectItem(task.item);
  const key = taskKey(task.project, item);
  const allUnits = validItems(task.all_units);
  const waits = validItems(task.waits);
  return {
    key,
    id: attrValue(item && item.id, ""),
    project: attrValue(task.project, ""),
    projectLabel: fallbackText(task.project, "No project"),
    issueLabel: issueLabel(item, "Task"),
    issueHref: issueHref(rowProject, item),
    title: textOf(item && item.title),
    owner: fallbackText(task.owner, "Unspecified"),
    progress: progressSignature(allUnits),
    breakdown: taskStatusBreakdown(allUnits),
    landed: countText(task.landed_units),
    total: countText(task.total_units),
    blockedCount: allUnits.filter((unit) => validItems(unit.blocked).length > 0).length,
    waitCount: waits.length,
    waits: waitsSig(task.waits, nowParsed, selectedProject),
    units: allUnits.map((unit) => unitRowSig(unit, task.project, nowParsed, selectedProject)),
  };
}

function rootUnitsRowSig(units, nowParsed, selectedProject) {
  return {
    key: "units-without-task",
    progress: progressSignature(units),
    breakdown: taskStatusBreakdown(units),
    count: `${units.length} open`,
    blockedCount: units.filter((unit) => validItems(unit.blocked).length > 0).length,
    units: units.map((unit) => unitRowSig(unit, "", nowParsed, selectedProject)),
  };
}

function tasksSignature(data, nowParsed, project) {
  const active = objectItem(data.active) || {};
  const tasks = validItems(active.tasks).filter((task) => matchesProject(task, project));
  const rootUnits = validItems(active.units).filter((unit) => matchesProject(unit, project));
  return {
    project: textOf(project),
    tasks: tasks.map((task) => taskRowSig(task, nowParsed, project)),
    rootUnits: rootUnits.length > 0 ? rootUnitsRowSig(rootUnits, nowParsed, project) : null,
  };
}

function unitCardSig(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys) {
  const entry = record.entry;
  const item = recordItem(record);
  const project = unitRecordProject(record);
  const status = recordStatus(record);
  const column = boardColumn(status);
  const finished = record.source === "finished";
  const warning = typeof status === "string" && WARN_STATUSES.has(status);
  const unitKey = unitRecordKey(record);
  const detailsID = allocateUnitDetailsID(project, item && item.id, usedDetailsIDs);
  const blocked = validItems(entry.blocked);
  const waits = validItems(entry.waits);
  const sessionShown = !finished || textOf(entry.session) !== "";
  let timing = null;
  if (finished) {
    timing = endedTimingText(entry, nowParsed);
  } else if (blocked.length === 0) {
    timing = activeTimingText(entry, nowParsed);
  }
  const taskItem = finished ? objectItem(entry.task) : record.task || objectItem(entry.task);
  let taskBadgeSig = null;
  let owningTaskKey = "";
  if (taskItem !== null) {
    const taskProject = !finished && record.task !== null ? record.fallbackProject : project;
    owningTaskKey = taskKey(taskProject, taskItem);
    taskBadgeSig = {
      label: `task ${issueLabel(taskItem, "Task").replace(/^task\s+/i, "")}`,
      href: issueHref(project, taskItem),
    };
  } else if (finished && item && item.kind === "task") {
    taskBadgeSig = { label: "task", href: null };
  }
  const blockedRows = blocked.map((blockedEntry) => {
    const target = objectItem(blockedEntry.item);
    if (target !== null) {
      return {
        kind: attrValue(blockedEntry.kind, ""),
        targetLabel: issueLabel(target, "Item"),
        targetHref: issueHref(project, target),
        title: textOf(target.title),
        text: null,
        multiline: textOf(target.title) !== "",
      };
    }
    const text = textOf(blockedEntry.text);
    return {
      kind: attrValue(blockedEntry.kind, ""),
      targetLabel: null,
      targetHref: null,
      title: "",
      text: text !== "" ? text : "Blocked",
      multiline: text !== "",
    };
  });
  return {
    source: record.source,
    id: attrValue(item && item.id, ""),
    project: attrValue(project, ""),
    status: attrValue(status, ""),
    statusText: fallbackText(status, "Status unknown"),
    column: column.key,
    warning,
    withdrawn: textOf(status) === "Withdrawn",
    unitKey,
    detailsID,
    issueLabel: issueLabel(item, "Unit"),
    issueHref: issueHref(project, item),
    title: textOf(item && item.title),
    sessionShown,
    session: sessionShown ? fallbackText(entry.session, "No session") : "",
    timing,
    stuck: !finished && column.key !== "done" && unusuallyLong(entry, nowParsed),
    taskKey: owningTaskKey,
    rootUnit: taskItem === null && !finished,
    taskViewLink: owningTaskKey !== "" && activeTaskKeys.has(owningTaskKey),
    blockedCount: blocked.length,
    waitsCount: waits.length,
    taskBadge: taskBadgeSig,
    blockedRows,
    waits: waitsSig(entry.waits, nowParsed, selectedProject),
  };
}

function unitColumnSig(column, records, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys) {
  const visible = records
    .slice(0, UNITS_CARDS_SHOWN)
    .map((record) => unitCardSig(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys));
  const rest = records.slice(UNITS_CARDS_SHOWN);
  const collapse = rest.length > 0
    ? {
        key: `units-collapse:${column.key}`,
        summary: `${rest.length} more: ${statusCountsText(rest)}`,
        cards: rest.map((record) =>
          unitCardSig(record, nowParsed, selectedProject, usedDetailsIDs, activeTaskKeys)),
      }
    : null;
  return {
    column: column.key,
    label: column.label,
    count: records.length,
    visible,
    collapse,
    empty: records.length === 0,
  };
}

function topBlockerSig(blocker) {
  return {
    key: blocker.key,
    count: blocker.count,
    sourceProject: blocker.sourceProject,
    target: displayItemSig(blocker.target),
    title: blocker.title || "",
    text: blocker.text || "",
  };
}

function unitsSignature(data, nowParsed, selectedProject) {
  const { columns, buckets, filtered, activeTaskKeys } = computeUnitBuckets(data, selectedProject);
  const usedDetailsIDs = new Set();
  return {
    project: textOf(selectedProject),
    blockers: collectTopBlockers(filtered).map(topBlockerSig),
    activeTaskKeys: Array.from(activeTaskKeys),
    columns: columns.map((column) =>
      unitColumnSig(
        column,
        buckets.get(column.key),
        nowParsed,
        selectedProject,
        usedDetailsIDs,
        activeTaskKeys,
      )),
  };
}

function sessionsSignature(data, nowParsed, selectedProject) {
  const sessions = validItems(data.sessions);
  return {
    project: textOf(selectedProject),
    sessions: sessions.map((session) => {
      const owned = validItems(session.owner_units).filter((entry) => matchesProject(entry, selectedProject));
      const assigned = validItems(session.assignee_units).filter((entry) => matchesProject(entry, selectedProject));
      const waits = validItems(session.waits);
      const statuses = sessionStatusCounts(owned, assigned).map((entry) => {
        const column = boardColumn(entry.rawStatus);
        return {
          label: entry.label,
          count: entry.count,
          column: column.key,
          warning: entry.rawStatus !== null && WARN_STATUSES.has(entry.rawStatus),
        };
      });
      return {
        name: attrValue(session.name, ""),
        nameText: fallbackText(session.name, "Unnamed session"),
        ownerCount: owned.length,
        assigneeCount: assigned.length,
        waitCount: waits.length,
        noTelemetry: session.no_telemetry_received === true,
        statuses,
        lastRecorded: formatLocalTime(session.last_recorded, "Never"),
        registered: formatLocalTime(session.registered_at, "Time unknown"),
        lastQueried: formatLocalTime(session.last_queried_at, "Never"),
        wake: sessionWakeText(session.wake),
        waits: waitsSig(session.waits, nowParsed, selectedProject),
      };
    }),
  };
}

function anomalySummarySig(summary) {
  if (summary === null) {
    return null;
  }
  const windowSig = (window) => ({
    raised: window.raised,
    cleared: window.cleared,
    dismissed: window.dismissed,
    recurring: window.recurring,
    byKind: window.byKind.map((row) => ({
      kind: row.kind,
      raised: row.raised,
      cleared: row.cleared,
      dismissed: row.dismissed,
      recurring: row.recurring,
    })),
    topDismissReasons: window.topDismissReasons.map((row) => ({
      reason: row.reason,
      dismissed: row.dismissed,
    })),
  });
  return {
    active: summary.active,
    windows: {
      "7d": windowSig(summary.windows["7d"]),
      "30d": windowSig(summary.windows["30d"]),
    },
    improvementSignals: summary.improvementSignals.map((signal) => ({
      reason: signal.reason,
      dismissed: signal.dismissed,
      kinds: signal.kinds.slice(),
    })),
    activeDetails: Array.from(summary.activeDetails.entries())
      .sort((left, right) => compareText(left[0], right[0]))
      .map(([id, detail]) => ({
        id,
        recurrence: detail.recurrence,
        relatedDismissReason: detail.relatedDismissReason,
        relatedDismissCount: detail.relatedDismissCount,
        improvementReason: detail.improvementReason,
        improvementDismissed: detail.improvementDismissed,
      })),
  };
}

function shelvedChangesSignature(data) {
  return shelvedChangesView(data).map((change) => ({
    source: change.source,
    sequence: change.sequence,
    failures: change.failures,
    lastError: change.lastError,
    firstFailedAt: textOf(change.firstFailedAt),
    lastFailedAt: textOf(change.lastFailedAt),
  }));
}

function anomaliesSignature(data, nowParsed, project) {
  const anomalies = validItems(data.anomalies).filter((entry) => matchesProject(entry, project));
  const summary = anomalySummaryView(data.anomaly_summary);
  const sessions = validItems(data.sessions);
  const groups = buildAnomalyGroups(anomalies);
  return {
    project: textOf(project),
    summary: anomalySummarySig(summary),
    count: anomalySectionCount(summary, anomalies),
    empty: anomalies.length === 0,
    shelvedChanges: shelvedChangesSignature(data),
    groups: groups.map((group) => ({
      key: group.key,
      project: group.project,
      kind: group.kind,
      recipients: group.recipients.slice(),
      entryCount: group.entries.length,
      oldestAge: ageGradeForMs(nowParsed, group.oldestMs),
      cards: group.cards.map((card) => {
        const entry = card.entry;
        const detail = cardDetail(card, summary);
        const hasRecipients = card.recipients.length > 0;
        const elapsed = elapsedSeconds(nowParsed, card.since);
        const discovered =
          elapsed === null ? "Discovery time unknown" : `discovered ${formatDuration(elapsed)} ago`;
        return {
          ids: card.ids.slice(),
          id: card.id,
          project: card.project,
          kind: card.kind,
          recipients: card.recipients.slice(),
          status: hasRecipients ? "Active, handled by session" : "Active, no session assigned yet",
          kindLabel: anomalyKindLabel(card.kind),
          text: fallbackText(entry.text, "No description"),
          item: displayItemSig(entry.item),
          handledBy: card.recipients.join(", "),
          lastRecorded: lastRecordedText(card.recipients, sessions),
          discovered,
          ageGrade: ageGradeForMs(nowParsed, card.sinceMs),
          nextStep: nextStepText(card.kind, hasRecipients),
          closeWhen: closeWhenText(card.kind),
          recurrence: recurrenceText(detail.recurrence),
          relatedDismiss: relatedDismissText(detail.related),
          improvementTracker: improvementTrackerText(detail.improvement),
        };
      }),
    })),
  };
}

function decisionSig(entry) {
  const projectKey = attrValue(entry.project, "");
  const idKey = attrValue(entry.id, "?");
  const category = decisionCategory(entry);
  const userDecision = category === "user";
  const options = asArray(entry.options);
  return {
    key: `decision:${projectKey}:${idKey}`,
    id: attrValue(entry.id, ""),
    project: projectKey,
    projectLabel: fallbackText(entry.project, "No project"),
    category,
    categoryLabel: DECISION_CATEGORY_LABELS[category],
    question: fallbackText(entry.question, "Not specified"),
    choice: fallbackText(entry.choice, "No choice"),
    source: fallbackText(entry.source, "unknown"),
    who: userDecision ? "User" : "Agent",
    by: fallbackText(entry.by, "No session"),
    at: formatLocalTime(entry.at, "Time unknown"),
    corrected: textOf(entry.corrected_at) !== ""
      ? formatLocalTime(entry.corrected_at, "Time unknown")
      : null,
    options: !userDecision || options.length > 0 ? optionsNodeSig(options) : null,
    reason: !userDecision || textOf(entry.reason) !== "" ? fallbackText(entry.reason, "None") : null,
    undo: !userDecision || textOf(entry.undo) !== "" ? fallbackText(entry.undo, "None") : null,
    item: displayItemSig(entry.item),
    dismissAnomalyIds: asArray(entry.dismiss_anomaly_ids)
      .map((raw) => textOf(raw))
      .filter((id) => id !== ""),
  };
}

function decisionsSignature(data, selectedProject, selectedFilter) {
  const decisions = validItems(data.decisions).filter((entry) => matchesProject(entry, selectedProject));
  const filter = DECISION_FILTER_KEYS.has(selectedFilter) ? selectedFilter : "all";
  const userCount = decisions.filter((entry) => decisionCategory(entry) === "user").length;
  return {
    project: textOf(selectedProject),
    filter,
    empty: decisions.length === 0,
    count: `(${decisions.length} · ${userCount} user)`,
    decisions: decisions.map((entry) => decisionSig(entry)),
  };
}

function statsSignature(data, selectedProject) {
  const entries = validItems(data.stats).filter((entry) => matchesProject(entry, selectedProject));
  return {
    project: textOf(selectedProject),
    entries,
  };
}

function elapsedSeconds(nowParsed, value) {
  const then = parseRfc3339(value);
  if (!nowParsed || !then) {
    return null;
  }
  return Math.floor((nowParsed.ms - then.ms) / 1000);
}

function formatDuration(value) {
  const seconds = Number(value);
  if (!Number.isFinite(seconds)) {
    return "None";
  }
  if (seconds < 60) {
    return "under 1 minute";
  }
  if (seconds < 3600) {
    const minutes = Math.floor(seconds / 60);
    return `${minutes} ${plural(minutes, "minute")}`;
  }
  if (seconds < 86400) {
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    return minutes === 0
      ? `${hours} ${plural(hours, "hour")}`
      : `${hours} ${plural(hours, "hour")} ${minutes} ${plural(minutes, "minute")}`;
  }
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  return hours === 0
    ? `${days} ${plural(days, "day")}`
    : `${days} ${plural(days, "day")} ${hours} ${plural(hours, "hour")}`;
}

function plural(count, unit) {
  return count === 1 ? unit : `${unit}s`;
}

function appendItemText(container, item, selectedProject) {
  if (item === null || item === undefined || typeof item !== "object") {
    container.append(document.createTextNode("No item"));
    return;
  }
  const kind = KIND_NAMES[item.kind] || fallbackText(item.kind, "Item");
  const id = attrValue(item.id, "?");
  container.append(document.createTextNode(`${kind} ${id}`));
  const title = textOf(item.title);
  if (title !== "") {
    container.append(document.createTextNode(` ${title}`));
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    const shortened = shortenIssue(issue, selectedProject);
    if (shortened === null) {
      container.append(document.createTextNode(` ${issue}`));
    } else {
      container.append(document.createTextNode(" "), itemIssueNode(issue, selectedProject));
    }
  }
}

function waitLine(wait, nowParsed, contextProject) {
  const kind = textOf(wait.kind);
  const reason = fallbackText(wait.reason, "No reason");
  const elapsed = elapsedSeconds(nowParsed, wait.started_at);
  const duration = elapsed === null ? "Time unknown" : formatDuration(elapsed);
  const line = makeElement("p", "wait multiline");
  const context = textOf(contextProject);
  if (context === "" || context.toLowerCase() !== textOf(wait.project).toLowerCase()) {
    line.append(projectSpan(wait.project), document.createTextNode(" "));
  }
  const workItem = wait.work_item;
  if (workItem !== null && workItem !== undefined && typeof workItem === "object") {
    const title = textOf(workItem.title);
    if (title === "") {
      appendItemText(line, workItem, contextProject);
      line.append(document.createTextNode(": "));
    } else {
      line.append(document.createTextNode(`${title}: `));
    }
  }
  if (kind === "answer") {
    line.append(document.createTextNode(`Waiting for an answer from ${fallbackText(wait.waited_session, "No session")}`));
  } else if (kind === "load") {
    line.append(document.createTextNode("Waiting for machine load"));
  } else if (kind === "conflict") {
    line.append(document.createTextNode("Waiting because of a conflict with "));
    appendItemText(line, wait.waited_item, contextProject);
  } else if (kind === "external") {
    line.append(document.createTextNode("Waiting for an external condition"));
  } else {
    line.append(document.createTextNode(`Waiting (${fallbackText(wait.kind, "unknown kind")})`));
  }
  line.append(document.createTextNode(`: ${reason}, ${duration}`));
  return line;
}

function waitsNode(waitsValue, nowParsed, contextProject) {
  const waits = validItems(waitsValue);
  if (waits.length === 0) {
    return null;
  }
  const list = makeElement("div", "waits");
  waits.forEach((wait, index) => {
    const line = waitLine(wait, nowParsed, contextProject);
    line.dataset.renderKey = `wait:${attrValue(wait.id, "?")}:${index}`;
    setData(line, "waitId", wait.id);
    list.append(line);
  });
  return list;
}

function appendWaits(container, waitsValue, nowParsed, contextProject) {
  const node = waitsNode(waitsValue, nowParsed, contextProject);
  if (node !== null) {
    container.append(node);
  }
}

function sessionWaiting(session, nowParsed, contextProject) {
  const group = makeElement("div", "session-waits");
  group.append(makeElement("h4", "", "Waiting"));
  const node = waitsNode(session.waits, nowParsed, contextProject);
  if (node === null) {
    group.append(makeElement("p", "waits-none", "None"));
  } else {
    group.append(node);
  }
  return group;
}
