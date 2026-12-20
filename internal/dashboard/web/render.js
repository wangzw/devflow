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
  overdue: "overdue",
  "previous-mismatch": "previous event mismatch",
  "commit-mismatch": "commit mismatch",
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

const REPO_NAME_RE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const ISSUE_REF_RE = /^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#([1-9]\d*)$/;

/**
 * Renders the dashboard data into the six homepage sections, keeping open
 * details, keyboard focus and scroll position. Returns a promise for callers
 * that await it.
 */
export function render(data, project) {
  const root = data !== null && typeof data === "object" && !Array.isArray(data) ? data : {};
  const nowParsed = parseRfc3339(root.now);
  const openDetails = collectOpenDetails();
  const focusKey = captureFocusKey();
  const scrollX = window.scrollX;
  const scrollY = window.scrollY;

  updateSection("needs", (body) => {
    renderNeeds(body, root, nowParsed, project);
  });
  updateSection("tasks", (body) => {
    renderTasks(body, root, nowParsed, project);
  });
  updateSection("units", (body) => {
    renderUnits(body, root, nowParsed, project);
  });
  updateSection("sessions", (body) => {
    renderSessions(body, root, nowParsed, project);
  });
  updateSection("decisions", (body) => {
    renderDecisions(body, root, nowParsed, project);
  });
  updateSection("stats", (body) => {
    renderStats(body, root, nowParsed, project);
  });

  restoreOpenDetails(openDetails);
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
  appendEmpty(body);
}

function renderTasks(body, data, nowParsed, project) {
  appendEmpty(body);
}

function renderUnits(body, data, nowParsed, project) {
  appendEmpty(body);
}

function renderSessions(body, data, nowParsed, project) {
  appendEmpty(body);
}

function renderDecisions(body, data, nowParsed, project) {
  appendEmpty(body);
}

function renderStats(body, data, nowParsed, project) {
  appendEmpty(body);
}

function asArray(value) {
  return Array.isArray(value) ? value : [];
}

function validItems(value) {
  return asArray(value).filter((item) => item !== null && typeof item === "object");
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

function keyedSummary(key, text, className) {
  const summary = makeElement("summary", className, text);
  if (key) {
    summary.dataset.focusKey = key;
  }
  return summary;
}

function projectSpan(project) {
  return makeElement("span", "project multiline", fallbackText(project, "No project"));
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

function appendEmpty(parent) {
  const empty = makeElement("p", "empty", "None");
  empty.dataset.empty = "";
  parent.append(empty);
}

function updateSection(id, fill) {
  const section = document.getElementById(id);
  if (!section) {
    return;
  }
  const body = sectionBody(section);
  const candidate = makeElement("div", "section-content");
  fill(candidate);
  if (body.hasChildNodes() && normalizedContent(body) === normalizedContent(candidate)) {
    return;
  }
  body.replaceChildren(...Array.from(candidate.childNodes));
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
