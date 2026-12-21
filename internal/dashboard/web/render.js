import { trend, trendDetails } from "/trend.js";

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
export function render(data, project) {
  const root = data !== null && typeof data === "object" && !Array.isArray(data) ? data : {};
  const nowParsed = parseRfc3339(root.now);
  const openDetails = collectOpenDetails();
  const openUnitColumns = collectOpenUnitColumns();
  const openUnitCards = collectOpenUnitCards();
  const focusKey = captureFocusKey();
  const scrollX = window.scrollX;
  const scrollY = window.scrollY;

  updateSectionCount("needs", updateSection("needs", (body) => renderNeeds(body, root, nowParsed, project)));
  updateSectionCount(
    "anomalies",
    updateSection("anomalies", (body) => renderAnomalies(body, root, nowParsed, project)),
  );
  updateSectionCount("tasks", updateSection("tasks", (body) => renderTasks(body, root, nowParsed, project)));
  updateSection("units", (body) => {
    renderUnits(body, root, nowParsed, project);
  });
  updateSection("sessions", (body) => {
    renderSessions(body, root, nowParsed, project);
  });
  updateSectionCount(
    "decisions",
    updateSection("decisions", (body) => renderDecisions(body, root, project)),
  );
  updateSection("stats", (body) => {
    renderStats(body, root, project);
  });

  restoreOpenDetails(openDetails);
  restoreOpenUnitColumns(openUnitColumns);
  restoreOpenUnitCards(openUnitCards);
  restoreFocus(focusKey);
  restoreScroll(scrollX, scrollY);
  return Promise.resolve();
}

/**
 * Formats an RFC 3339 timestamp in the browser's local time zone with an
 * explicit UTC offset label, or returns fallback when the value is invalid.
 */
export function formatLocalTime(value, fallback = "Time unknown") {
  const parsed = parseRfc3339(value);
  if (parsed === null) {
    return fallback;
  }
  const date = new Date(parsed.ms);
  if (Number.isNaN(date.getTime())) {
    return fallback;
  }
  const offsetMinutes = -date.getTimezoneOffset();
  const sign = offsetMinutes < 0 ? "-" : "+";
  const absolute = Math.abs(offsetMinutes);
  const zone = `UTC${sign}${pad2(Math.floor(absolute / 60))}:${pad2(absolute % 60)}`;
  return `${String(date.getFullYear()).padStart(4, "0")}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ` +
    `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())} ${zone}`;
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
    body.append(waitingCard(entry, nowParsed));
  }
  return waiting.length;
}

function renderAnomalies(body, data, nowParsed, project) {
  body.append(makeElement("p", "anomalies-note", "These anomalies are handled by agent sessions, not by you."));
  const anomalies = validItems(data.anomalies).filter((entry) => matchesProject(entry, project));
  if (anomalies.length === 0) {
    appendEmpty(body, "No anomalies.");
    return 0;
  }
  for (const entry of anomalies) {
    body.append(anomalyCard(entry, nowParsed));
  }
  return anomalies.length;
}

function waitingCard(entry, nowParsed) {
  const article = makeElement("article", "item waiting-item");
  setData(article, "id", entry.id);
  setData(article, "project", entry.project);
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(entry.project));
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
  appendFieldNode(fields, "Item", itemNode(entry.item), "item-field");
  const elapsed = elapsedSeconds(nowParsed, entry.raised_at);
  const waited = elapsed === null ? "None" : formatDuration(elapsed);
  appendFieldText(fields, "Waiting", waited, "waited", "None");
  article.append(fields);
  return article;
}

function anomalyCard(entry, nowParsed) {
  const article = makeElement("article", "item anomaly");
  setData(article, "id", entry.id);
  setData(article, "project", entry.project);
  const recipients = asArray(entry.recipients)
    .map((recipient) => textOf(recipient))
    .filter((text) => text !== "")
    .join(", ");
  const status = recipients === "" ? "Active, no session assigned yet" : "Active, handled by session";
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(entry.project));
  const kind = ANOMALY_KIND_NAMES[entry.kind] || fallbackText(entry.kind, "Anomaly");
  meta.append(makeElement("span", "kind-tag anomaly-tag multiline", `Anomaly: ${kind}`));
  meta.append(makeElement("span", "agent-status", status));
  article.append(meta);
  article.append(makeElement("p", "text multiline", fallbackText(entry.text, "No description")));
  const fields = makeElement("dl", "fields");
  appendFieldNode(fields, "Item", itemNode(entry.item), "item-field");
  appendFieldText(fields, "Handled by", recipients, "recipients multiline", "None");
  const elapsed = elapsedSeconds(nowParsed, entry.since);
  const since = elapsed === null ? "Discovery time unknown" : `discovered ${formatDuration(elapsed)} ago`;
  appendFieldText(fields, "Discovered", since, "since", since);
  article.append(fields);
  return article;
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
  const taskId = item ? attrValue(item.id, "?") : "?";
  const key = `task:${attrValue(task.project, "")}:${taskId}`;
  const details = keyedDetails("item task-row", key);
  setData(details, "id", item && item.id);
  setData(details, "project", task.project);
  const summary = keyedSummaryNode(key);
  appendProjectLabel(summary, task.project, selectedProject);
  const titleWrap = makeElement("span", "task-title-wrap");
  titleWrap.append(issueLinkNode(rowProject, item, "Task", selectedProject));
  const title = textOf(item && item.title);
  if (title !== "") {
    titleWrap.append(document.createTextNode(" "), makeElement("span", "title multiline", title));
  }
  summary.append(titleWrap);
  summary.append(makeElement("span", "owner multiline", `owner: ${fallbackText(task.owner, "Unspecified")}`));
  const allUnits = validItems(task.all_units);
  summary.append(progressBar(allUnits));
  const landed = countText(task.landed_units);
  const total = countText(task.total_units);
  summary.append(makeElement("span", "task-landed", `${landed} / ${total} landed`));
  appendBlockedCount(summary, allUnits);
  const taskWaits = validItems(task.waits);
  if (taskWaits.length > 0) {
    summary.append(makeElement("span", "badge wait-badge", `waiting ${taskWaits.length}`));
  }
  details.append(summary);
  const content = makeElement("div", "task-body");
  if (taskWaits.length > 0) {
    const waitsGroup = makeElement("div", "task-waits");
    waitsGroup.append(makeElement("h4", "", "Waiting"));
    waitsGroup.append(waitsNode(task.waits, nowParsed, selectedProject));
    content.append(waitsGroup);
  }
  content.append(unitList(allUnits, task.project, nowParsed, selectedProject));
  details.append(content);
  return details;
}

function rootUnitsRow(units, nowParsed, selectedProject) {
  const key = "units-without-task";
  const details = keyedDetails("item task-row root-units-row", key);
  const summary = keyedSummaryNode(key);
  summary.append(makeElement("span", "title multiline", "Units without a task"));
  summary.append(progressBar(units));
  summary.append(makeElement("span", "task-landed", `${units.length} open`));
  appendBlockedCount(summary, units);
  details.append(summary);
  details.append(unitList(units, "", nowParsed, selectedProject));
  return details;
}

function unitList(units, fallbackProject, nowParsed, contextProject) {
  const list = makeElement("div", "task-units");
  if (units.length === 0) {
    list.append(makeElement("p", "units-none", "No units."));
    return list;
  }
  for (const unit of units) {
    list.append(unitRow(unit, fallbackProject, nowParsed, contextProject));
  }
  return list;
}

function unitRow(unit, fallbackProject, nowParsed, contextProject) {
  const project = textOf(unit.project) !== "" ? unit.project : fallbackProject;
  const item = objectItem(unit.item);
  const row = makeElement("div", "task-unit");
  setData(row, "id", item && item.id);
  setData(row, "project", project);
  const meta = makeElement("div", "meta");
  appendProjectLabel(meta, project, contextProject);
  const status = fallbackText(item && item.status, "Status unknown");
  const column = boardColumn(item && item.status);
  meta.append(makeElement("span", `status-pill column-${column.key}`, status));
  meta.append(issueLinkNode(project, item, "Unit", contextProject));
  const title = textOf(item && item.title);
  if (title !== "") {
    meta.append(document.createTextNode(" "), makeElement("span", "item-title multiline", title));
  }
  row.append(meta);
  row.append(makeElement("p", "line multiline", unitLine(unit, nowParsed)));
  appendWaits(row, unit.waits, nowParsed, contextProject);
  return row;
}

function progressBar(units) {
  const bar = makeElement("span", "progress-bar");
  bar.setAttribute("role", "img");
  const tally = new Map();
  for (const unit of units) {
    const item = objectItem(unit.item);
    const status = textOf(item && item.status);
    const column = boardColumn(item && item.status);
    const segment = makeElement("span", `progress-segment column-${column.key}`);
    setData(segment, "column", column.key);
    const label = item ? textOf(item.issue) || issueLabel(item, "Unit") : "";
    const title = `${label === "" ? "Unit" : label} ${fallbackText(status, "Status unknown")}`.trim();
    segment.setAttribute("title", title);
    bar.append(segment);
    tally.set(column.key, (tally.get(column.key) || 0) + 1);
  }
  const parts = [];
  for (const key of TASK_COLUMN_KEYS) {
    const count = tally.get(key) || 0;
    if (count > 0) {
      parts.push(`${count} ${TASK_COLUMN_LABELS[key]}`);
    }
  }
  const aria = parts.length > 0 ? `Unit progress: ${parts.join(", ")}` : "No units";
  bar.setAttribute("aria-label", aria);
  bar.setAttribute("title", aria);
  return bar;
}

function issueLinkNode(project, item, fallbackKind, selectedProject) {
  const label = issueDisplayLabel(item, fallbackKind, selectedProject);
  const href = issueHref(project, item);
  const idClass = issueTextMatch(item) === null ? "" : " issue-id";
  if (href !== null) {
    const link = makeElement("a", `issue-link${idClass}`, label);
    link.setAttribute("href", href);
    link.setAttribute("target", "_blank");
    link.setAttribute("rel", "noopener");
    return link;
  }
  return makeElement("span", `issue-ref${idClass}`, label);
}

function issueTextMatch(item) {
  if (item === null || item === undefined || typeof item !== "object" || Array.isArray(item)) {
    return null;
  }
  const issue = textOf(item.issue).trim();
  return ISSUE_REF_RE.exec(issue);
}

function issueDisplayLabel(item, fallbackKind, selectedProject) {
  const label = issueLabel(item, fallbackKind);
  const selected = typeof selectedProject === "string" ? selectedProject.trim() : "";
  if (selected === "") {
    return label;
  }
  const match = issueTextMatch(item);
  if (match === null || match[1].toLowerCase() !== selected.toLowerCase()) {
    return label;
  }
  return `#${match[2]}`;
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

function renderUnits(body, data, nowParsed, selectedProject) {
  const active = objectItem(data.active) || {};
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

  body.append(topBlockersNode(collectTopBlockers(filtered), selectedProject));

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
  const usedDetailsIDs = new Set();
  const board = makeElement("div", `board units-board${columns.length > UNIT_COLUMNS.length ? " has-other" : ""}`);
  for (const column of columns) {
    board.append(unitColumn(column, buckets.get(column.key), nowParsed, selectedProject, usedDetailsIDs));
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
    if (blocker.target !== null) {
      item.append(issueLinkNode(blocker.sourceProject, blocker.target, "Item", selectedProject));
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

function unitColumn(column, records, nowParsed, selectedProject, usedDetailsIDs) {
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
    content.append(unitCard(record, nowParsed, selectedProject, usedDetailsIDs));
  }
  const rest = records.slice(UNITS_CARDS_SHOWN);
  if (rest.length > 0) {
    content.append(unitCollapse(column, rest, nowParsed, selectedProject, usedDetailsIDs));
  }
  if (empty) {
    appendEmpty(node, "None");
  }
  if (body !== null) {
    node.append(body);
  }
  return node;
}

function unitCollapse(column, rest, nowParsed, selectedProject, usedDetailsIDs) {
  const key = `units-collapse:${column.key}`;
  const details = keyedDetails("more unit-collapse", key);
  const summary = keyedSummaryNode(key);
  summary.textContent = `${rest.length} more: ${statusCountsText(rest)}`;
  details.append(summary);
  for (const record of rest) {
    details.append(unitCard(record, nowParsed, selectedProject, usedDetailsIDs));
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

function unitCard(record, nowParsed, selectedProject, usedDetailsIDs) {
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
  setData(card, "id", item && item.id);
  setData(card, "project", project);
  setData(card, "status", status);

  const unitKey = unitRecordKey(record);
  const detailsID = allocateUnitDetailsID(project, item && item.id, usedDetailsIDs);

  const titleWrap = makeElement("div", "unit-title");
  titleWrap.append(issueLinkNode(project, item, "Unit", selectedProject));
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
  const taskItem = finished
    ? objectItem(entry.task)
    : record.task || objectItem(entry.task);
  if (taskItem !== null) {
    details.append(taskBadge(taskItem, project, selectedProject));
  } else if (finished && item && item.kind === "task") {
    details.append(taskBadge(null, project, selectedProject));
  }
  for (const blockedEntry of blocked) {
    details.append(blockedRow(blockedEntry, project, selectedProject));
  }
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

function taskBadge(taskItem, project, selectedProject) {
  const label = taskItem === null
    ? "task"
    : `task ${issueDisplayLabel(taskItem, "Task", selectedProject).replace(/^task\s+/i, "")}`;
  const href = taskItem === null ? null : issueHref(project, taskItem);
  const badge = makeElement(href === null ? "span" : "a", "badge task-badge", label);
  if (href !== null) {
    badge.setAttribute("href", href);
    badge.setAttribute("target", "_blank");
    badge.setAttribute("rel", "noopener");
  }
  return badge;
}

function blockedRow(blockedEntry, project, selectedProject) {
  const row = makeElement("div", "row blocked-row warn");
  setData(row, "kind", blockedEntry.kind);
  row.append(makeElement("span", "badge blocked", "blocked"));
  const target = objectItem(blockedEntry.item);
  if (target !== null) {
    row.append(document.createTextNode(" "), issueLinkNode(project, target, "Item", selectedProject));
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
  const grid = makeElement("div", "sessions-grid");
  for (const session of sessions) {
    grid.append(sessionCard(session, nowParsed, selectedProject));
  }
  body.append(grid);
}

function sessionCard(session, nowParsed, selectedProject) {
  const article = makeElement("article", "item session session-card");
  setData(article, "name", session.name);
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
  article.append(fields);
  article.append(sessionWaiting(session, nowParsed, selectedProject));
  return article;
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

function renderDecisions(body, data, selectedProject) {
  const decisions = validItems(data.decisions).filter((entry) => matchesProject(entry, selectedProject));
  if (decisions.length === 0) {
    appendEmpty(body);
    return 0;
  }
  const list = makeElement("div", "decision-list");
  for (const entry of decisions) {
    list.append(decisionRow(entry));
  }
  body.append(list);
  return decisions.length;
}

function decisionRow(entry) {
  const projectKey = attrValue(entry.project, "");
  const idKey = attrValue(entry.id, "?");
  const key = `decision:${projectKey}:${idKey}`;
  const details = keyedDetails("item decision-item decision-row", key);
  setData(details, "id", entry.id);
  setData(details, "project", entry.project);
  const summary = keyedSummaryNode(key);
  summary.append(projectSpan(entry.project));
  summary.append(
    makeElement("span", "decision-question multiline", fallbackText(entry.question, "Not specified")),
  );
  summary.append(makeElement("span", "status-pill decision-choice", fallbackText(entry.choice, "No choice")));
  const meta = makeElement("span", "decision-summary-meta");
  const sourceWrap = makeElement("span", "decision-source-wrap");
  sourceWrap.append(
    document.createTextNode("source "),
    makeElement("span", "decision-source", fallbackText(entry.source, "unknown")),
  );
  meta.append(sourceWrap);
  const userDecision = entry.source === "user";
  const who = userDecision ? "User" : "Agent";
  const whoWrap = makeElement("span", "decision-who-wrap");
  whoWrap.append(document.createTextNode("decided by "), makeElement("span", "decision-who", who));
  meta.append(whoWrap);
  const byWrap = makeElement("span", "decision-by-wrap");
  byWrap.append(
    document.createTextNode("recorded by "),
    makeElement("span", "decision-by", fallbackText(entry.by, "No session")),
  );
  meta.append(byWrap);
  meta.append(makeElement("span", "at", formatLocalTime(entry.at, "Time unknown")));
  if (textOf(entry.corrected_at) !== "") {
    const corrected = makeElement("span", "corrected-indicator");
    corrected.append(
      document.createTextNode("corrected "),
      makeElement("span", "corrected-at", formatLocalTime(entry.corrected_at, "Time unknown")),
    );
    meta.append(corrected);
  }
  summary.append(meta);
  details.append(summary);

  const fields = makeElement("dl", "fields");
  appendFieldText(fields, "Question", entry.question, "question multiline", "Not specified");
  if (!userDecision || asArray(entry.options).length > 0) {
    appendFieldNode(fields, "Options", optionsNode(entry.options), "options-wrap");
  }
  appendFieldText(fields, "Choice", entry.choice, "choice multiline", "None");
  if (!userDecision || textOf(entry.reason) !== "") {
    appendFieldText(fields, "Reason", entry.reason, "reason multiline", "None");
  }
  if (!userDecision || textOf(entry.undo) !== "") {
    appendFieldText(fields, "How to undo", entry.undo, "undo multiline", "None");
  }
  appendFieldText(fields, "Decided by", who, "decided-by");
  appendFieldText(fields, "Recorded by", entry.by, "by multiline", "No session");
  appendFieldNode(fields, "Item", itemNode(entry.item), "item-field");
  details.append(fields);
  return details;
}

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
  setData(article, "project", entry.project);
  article.append(makeElement("h3", "stats-project multiline", fallbackText(entry.project, "No project")));

  const phasesGroup = makeElement("div", "stat-group stats-phases");
  phasesGroup.append(makeElement("h4", "", "Time per phase"));
  const phases = validItems(entry.phases);
  if (phases.length === 0) {
    phasesGroup.append(makeElement("p", "stat-none", "None"));
  } else {
    const list = makeElement("div", "phases stat-tiles");
    phases.forEach((phase) => {
      const label = phaseLabel(phase);
      const row = makeElement("div", "phase tile");
      row.append(makeElement("span", "phase-label multiline", label));
      const median = numericOrNull(phase.median_seconds);
      const count = numericOrNull(phase.count);
      const value =
        median === null || count === null || count === 0
          ? "None"
          : `median ${formatDuration(median)}, ${count} ${plural(count, "time")}`;
      row.append(makeElement("span", "phase-value", value));
      list.append(row);
    });
    phasesGroup.append(list);
  }
  article.append(phasesGroup);

  const returned = objectItem(entry.returned) || {};
  const returnedGroup = makeElement("div", "stat-group stats-returned");
  returnedGroup.append(makeElement("h4", "", "Returns"));
  const returnedCount = numericOrNull(returned.count);
  const returnedTiles = makeElement("div", "stat-tiles");
  const returnedTile = makeElement("div", "tile");
  returnedTile.append(
    makeElement(
      "span",
      "stat-value",
      returnedCount === null ? "None" : `${returnedCount} ${plural(returnedCount, "time")}`,
    ),
    makeElement("span", "stat-label", "Returns"),
  );
  returnedTiles.append(returnedTile);
  returnedGroup.append(returnedTiles);
  article.append(returnedGroup);

  const ci = objectItem(entry.ci) || {};
  const ciGroup = makeElement("div", "stat-group stats-ci");
  ciGroup.append(makeElement("h4", "", "CI duration"));
  const ciMedian = numericOrNull(ci.median_seconds);
  const ciCount = numericOrNull(ci.count);
  const ciTiles = makeElement("div", "stat-tiles");
  const ciTile = makeElement("div", "tile");
  ciTile.append(
    makeElement(
      "span",
      "stat-value",
      ciMedian === null || ciCount === null || ciCount === 0
        ? "None"
        : `median ${formatDuration(ciMedian)}, ${ciCount} ${plural(ciCount, "time")}`,
    ),
    makeElement("span", "stat-label", "CI duration"),
  );
  ciTiles.append(ciTile);
  ciGroup.append(ciTiles);
  article.append(ciGroup);

  const tokens = objectItem(entry.tokens) || {};
  const tokensGroup = makeElement("div", "stat-group stats-tokens");
  tokensGroup.append(makeElement("h4", "", "Token usage"));
  const tokenSum = numericOrNull(tokens.sum);
  const totalTiles = makeElement("div", "stat-tiles");
  const totalTile = makeElement("div", "tile");
  totalTile.append(
    makeElement("span", "stat-label", "Total"),
    makeElement("span", "stat-value", tokenSum === null ? "None" : String(tokenSum)),
  );
  totalTiles.append(totalTile);
  tokensGroup.append(totalTiles);
  const tokenFields = makeElement("dl", "fields token-values stat-tiles");
  for (const [label, field, raw] of [
    ["Input", "input", tokens.input],
    ["Output", "output", tokens.output],
    ["Cache read", "cache_read", tokens.cache_read],
    ["Cache creation", "cache_creation", tokens.cache_creation],
  ]) {
    const row = makeElement("div", "field tile");
    const value = numericOrNull(raw);
    const dd = makeElement("dd", "token-value", String(value === null ? 0 : value));
    dd.dataset.field = field;
    row.append(makeElement("dt", "", label), dd);
    tokenFields.append(row);
  }
  tokensGroup.append(tokenFields);
  article.append(tokensGroup);

  const reported = objectItem(entry.reported_content) || {};
  const reportedGroup = makeElement("div", "stat-group reported-content");
  reportedGroup.append(makeElement("h4", "", "Reported content"));
  const reportedFields = makeElement("dl", "fields reported-content-values stat-tiles");
  for (const [label, field, raw] of [
    ["Required", "required", reported.required],
    ["Missing", "missing", reported.missing],
    ["Mismatched", "mismatched", reported.mismatched],
    ["Corrected", "corrected", reported.corrected],
  ]) {
    const row = makeElement("div", "field tile");
    const value = numericOrNull(raw);
    const dd = makeElement("dd", "reported-content-value", String(value === null ? 0 : value));
    dd.dataset.field = field;
    row.append(makeElement("dt", "", label), dd);
    reportedFields.append(row);
  }
  reportedGroup.append(reportedFields);
  article.append(reportedGroup);

  const trendsKey = `stats-trends:${projectKey}`;
  const trends = keyedDetails("trends", trendsKey);
  const trendsSummary = keyedSummaryNode(trendsKey);
  trendsSummary.textContent = "Trends by day";
  trends.append(trendsSummary);
  const trendsBody = makeElement("div", "trends-body");
  phases.forEach((phase, index) => {
    const label = phaseLabel(phase);
    addChart(
      trendsBody,
      mapTrend(phase.trend, "median_seconds"),
      `Time for ${label}`,
      formatDuration,
      phaseTrendKey(projectKey, phase, index),
    );
  });
  addChart(
    trendsBody,
    mapTrend(returned.trend, "count"),
    "Returns",
    undefined,
    `chart:${projectKey}:returned`,
  );
  addChart(
    trendsBody,
    mapTrend(ci.trend, "median_seconds"),
    "CI duration",
    formatDuration,
    `chart:${projectKey}:ci`,
  );
  addChart(
    trendsBody,
    mapTrend(tokens.trend, "sum"),
    "Token usage",
    undefined,
    `chart:${projectKey}:tokens`,
  );
  trends.append(trendsBody);
  article.append(trends);
  return article;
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

function mapTrend(list, field) {
  const points = [];
  for (const item of validItems(list)) {
    const date = textOf(item.date);
    if (date === "") {
      continue;
    }
    const value = numericOrNull(item[field]);
    points.push({ date, value: value === null ? 0 : value });
  }
  return points;
}

function addChart(container, points, label, formatValue, key) {
  const chart = makeElement("div", "chart");
  container.append(chart);
  const svg = trend(points, label, formatValue);
  if (svg !== null && svg !== undefined) {
    chart.append(svg);
  }
  const details = trendDetails(points, label, formatValue, key);
  if (details !== null && details !== undefined) {
    chart.append(details);
  }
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

function projectSpan(project) {
  return makeElement("span", "project multiline", fallbackText(project, "No project"));
}

function appendProjectLabel(container, project, selectedProject) {
  const selected = typeof selectedProject === "string" ? selectedProject.trim() : "";
  if (selected !== "" && textOf(project).trim().toLowerCase() === selected.toLowerCase()) {
    return;
  }
  container.append(projectSpan(project));
}

function appendBlockedCount(container, units) {
  const count = units.filter((unit) => validItems(unit.blocked).length > 0).length;
  if (count > 0) {
    container.append(makeElement("span", "badge blocked-count", `${count} blocked`));
  }
}

function itemNode(item) {
  const span = makeElement("span", "item-ref");
  appendItem(span, item);
  return span;
}

function appendItem(container, item) {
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
    wrap.append(document.createTextNode(" "), makeElement("span", "item-issue multiline", issue));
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

function updateSection(id, fill) {
  const section = document.getElementById(id);
  if (!section) {
    return undefined;
  }
  const body = sectionBody(section);
  const candidate = makeElement("div", "section-content");
  const result = fill(candidate);
  if (!(body.hasChildNodes() && normalizedContent(body) === normalizedContent(candidate))) {
    body.replaceChildren(...Array.from(candidate.childNodes));
  }
  return result;
}

function updateSectionCount(id, count) {
  if (typeof count !== "number") {
    return;
  }
  const section = document.getElementById(id);
  if (!section) {
    return;
  }
  const countNode = section.querySelector(":scope > h2 [data-section-count]");
  if (countNode) {
    countNode.textContent = `(${count})`;
  }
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

function normalizedContent(container) {
  const clone = container.cloneNode(true);
  for (const details of clone.querySelectorAll("details[open]")) {
    details.removeAttribute("open");
  }
  return clone.innerHTML;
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
    if (open.has(details.dataset.key)) {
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
    body.hidden = false;
    const column = body.closest(".unit-column");
    if (column !== null) {
      column.dataset.expanded = "true";
    }
    const toggle = column === null ? null : column.querySelector(".column-toggle[aria-controls]");
    if (toggle !== null && toggle.getAttribute("aria-controls") === body.id) {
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
    details.hidden = false;
    const card = details.parentElement;
    const toggle = card === null ? null : card.querySelector(".unit-toggle[aria-controls]");
    if (toggle !== null && toggle.getAttribute("aria-controls") === details.id) {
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

function restoreScroll(x, y) {
  if (window.scrollX !== x || window.scrollY !== y) {
    window.scrollTo(x, y);
  }
}

function parseRfc3339(value) {
  if (typeof value !== "string") {
    return null;
  }
  const match = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|z|[+-]\d{2}:?\d{2})$/.exec(
    value.trim(),
  );
  if (!match) {
    return null;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = match[6] === undefined ? 0 : Number(match[6]);
  const fraction = match[7] === undefined ? 0 : Number(`0.${match[7]}`);
  if (month < 1 || month > 12 || hour > 23 || minute > 59 || second > 59) {
    return null;
  }
  if (day < 1 || day > daysInMonth(year, month)) {
    return null;
  }
  const zone = match[8];
  let offsetMinutes = 0;
  if (zone !== "Z" && zone !== "z") {
    const sign = zone[0] === "-" ? -1 : 1;
    const digits = zone.slice(1).replace(":", "");
    const offsetHours = Number(digits.slice(0, 2));
    const offsetMins = Number(digits.slice(2, 4));
    if (offsetHours > 23 || offsetMins > 59) {
      return null;
    }
    offsetMinutes = sign * (offsetHours * 60 + offsetMins);
  }
  const date = new Date(0);
  date.setUTCFullYear(year, month - 1, day);
  date.setUTCHours(hour, minute, second, Math.floor(fraction * 1000));
  const ms = date.getTime() - offsetMinutes * 60000;
  if (!Number.isFinite(ms)) {
    return null;
  }
  return {
    ms,
    literal: `${match[1]}-${match[2]}-${match[3]} ${match[4]}:${match[5]}:${pad2(second)}`,
  };
}

function daysInMonth(year, month) {
  const date = new Date(0);
  date.setUTCFullYear(year, month, 0);
  date.setUTCHours(0, 0, 0, 0);
  return date.getUTCDate();
}

function pad2(value) {
  return String(value).padStart(2, "0");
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

function itemText(item) {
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
    text += ` ${issue}`;
  }
  return text;
}

function waitLine(wait, nowParsed, contextProject) {
  const kind = textOf(wait.kind);
  let phrase;
  if (kind === "answer") {
    phrase = `Waiting for an answer from ${fallbackText(wait.waited_session, "No session")}`;
  } else if (kind === "load") {
    phrase = "Waiting for machine load";
  } else if (kind === "conflict") {
    phrase = `Waiting because of a conflict with ${itemText(wait.waited_item)}`;
  } else if (kind === "external") {
    phrase = "Waiting for an external condition";
  } else {
    phrase = `Waiting (${fallbackText(wait.kind, "unknown kind")})`;
  }
  let prefix = "";
  const workItem = wait.work_item;
  if (workItem !== null && workItem !== undefined && typeof workItem === "object") {
    const title = textOf(workItem.title);
    prefix = title === "" ? `${itemText(workItem)}: ` : `${title}: `;
  }
  const reason = fallbackText(wait.reason, "No reason");
  const elapsed = elapsedSeconds(nowParsed, wait.started_at);
  const duration = elapsed === null ? "Time unknown" : formatDuration(elapsed);
  const line = makeElement("p", "wait multiline");
  const context = textOf(contextProject);
  if (context === "" || context.toLowerCase() !== textOf(wait.project).toLowerCase()) {
    line.append(projectSpan(wait.project), document.createTextNode(" "));
  }
  line.append(document.createTextNode(`${prefix}${phrase}: ${reason}, ${duration}`));
  return line;
}

function waitsNode(waitsValue, nowParsed, contextProject) {
  const waits = validItems(waitsValue);
  if (waits.length === 0) {
    return null;
  }
  const list = makeElement("div", "waits");
  for (const wait of waits) {
    const line = waitLine(wait, nowParsed, contextProject);
    setData(line, "waitId", wait.id);
    list.append(line);
  }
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
