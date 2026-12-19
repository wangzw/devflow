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

/**
 * Renders the dashboard data into the seven sections, keeping open details,
 * keyboard focus and scroll position. Chart SVGs are built synchronously before
 * the scroll position is restored. Returns a promise for callers that await it.
 */
export function render(data, project) {
  const root = data && typeof data === "object" ? data : {};
  const nowParsed = parseRfc3339(root.now);
  const openDetails = collectOpenDetails();
  const focusKey = captureFocusKey();
  const scrollX = window.scrollX;
  const scrollY = window.scrollY;

  updateSection("waiting", (body) => {
    renderWaiting(body, asArray(root.waiting), nowParsed);
  });
  updateSection("active", (body) => {
    renderActive(body, root.active, nowParsed, project);
  });
  updateSection("anomalies", (body) => {
    renderAnomalies(body, asArray(root.anomalies), nowParsed);
  });
  updateSection("stats", (body) => {
    renderStats(body, asArray(root.stats));
  });
  updateSection("finished", (body) => {
    renderFinished(body, asArray(root.finished), nowParsed);
  });
  updateSection("decisions", (body) => {
    renderDecisions(body, asArray(root.decisions), nowParsed);
  });
  updateSection("sessions", (body) => {
    renderSessions(body, asArray(root.sessions), nowParsed, project);
  });

  restoreOpenDetails(openDetails);
  restoreFocus(focusKey);
  restoreScroll(scrollX, scrollY);
  return Promise.resolve();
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
  const match = /^(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|z|[+-]\d{2}:?\d{2})$/.exec(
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
  const zone = match[8];
  let offsetMinutes = 0;
  if (zone !== "Z" && zone !== "z") {
    const sign = zone[0] === "-" ? -1 : 1;
    const digits = zone.slice(1).replace(":", "");
    offsetMinutes = sign * (Number(digits.slice(0, 2)) * 60 + Number(digits.slice(2, 4)));
  }
  const ms =
    Date.UTC(year, month - 1, day, hour, minute, second) -
    offsetMinutes * 60000 +
    Math.floor(fraction * 1000);
  return {
    ms,
    literal: `${match[1]}-${match[2]}-${match[3]} ${match[4]}:${match[5]}:${match[6] ?? "00"}`,
  };
}

function formatTime(value, fallback = "Time unknown") {
  const parsed = parseRfc3339(value);
  return parsed ? parsed.literal : fallback;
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

function renderWaiting(body, entries, nowParsed) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of items) {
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
    body.append(article);
  }
}

function renderActive(body, active, nowParsed, contextProject) {
  const tasks = validItems(active && active.tasks);
  const units = validItems(active && active.units);
  if (tasks.length === 0 && units.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const task of tasks) {
    body.append(renderTask(task, nowParsed, contextProject));
  }
  for (const unit of units) {
    body.append(renderUnit(unit, unit.project, nowParsed, contextProject));
  }
}

function renderTask(task, nowParsed, contextProject) {
  const article = makeElement("article", "item task");
  setData(article, "id", task.item && task.item.id);
  setData(article, "project", task.project);
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(task.project));
  appendItem(meta, task.item);
  article.append(meta);
  article.append(makeElement("p", "owner multiline", `owner: ${fallbackText(task.owner, "Unspecified")}`));
  article.append(makeElement("p", "summary multiline", fallbackText(task.summary, "None")));
  appendWaits(article, task.waits, nowParsed, contextProject);
  const units = validItems(task.units);
  if (units.length > 0) {
    const box = makeElement("div", "units");
    for (const unit of units) {
      box.append(renderUnit(unit, task.project, nowParsed, contextProject));
    }
    article.append(box);
  }
  return article;
}

function renderUnit(unit, fallbackProject, nowParsed, contextProject) {
  const project = unit.project !== null && unit.project !== undefined ? unit.project : fallbackProject;
  const article = makeElement("article", "item unit");
  setData(article, "id", unit.item && unit.item.id);
  setData(article, "project", project);
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(project));
  appendItem(meta, unit.item);
  article.append(meta);
  article.append(makeElement("p", "line multiline", unitLine(unit, nowParsed)));
  appendWaits(article, unit.waits, nowParsed, contextProject);
  return article;
}

function unitLine(unit, nowParsed) {
  const status = fallbackText(unit.item && unit.item.status, "Status unknown");
  const session = fallbackText(unit.session, "No session");
  const parts = [status, session];
  const blocked = validItems(unit.blocked)
    .map((item) => textOf(item.text))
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

function renderAnomalies(body, entries, nowParsed) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of items) {
    const article = makeElement("article", "item anomaly");
    setData(article, "id", entry.id);
    setData(article, "project", entry.project);
    const meta = makeElement("div", "meta");
    meta.append(projectSpan(entry.project));
    const kind = ANOMALY_KIND_NAMES[entry.kind] || fallbackText(entry.kind, "Anomaly");
    meta.append(makeElement("span", "kind-tag anomaly-tag multiline", `Anomaly: ${kind}`));
    article.append(meta);
    article.append(makeElement("p", "text multiline", fallbackText(entry.text, "No description")));
    const fields = makeElement("dl", "fields");
    appendFieldNode(fields, "Item", itemNode(entry.item), "item-field");
    const recipients = asArray(entry.recipients)
      .map((recipient) => textOf(recipient))
      .filter((text) => text !== "")
      .join(", ");
    appendFieldText(fields, "Recipients", recipients, "recipients multiline", "None");
    const elapsed = elapsedSeconds(nowParsed, entry.since);
    const since = elapsed === null ? "Discovery time unknown" : `discovered ${formatDuration(elapsed)} ago`;
    appendFieldText(fields, "Discovered", since, "since", since);
    article.append(fields);
    body.append(article);
  }
}

function renderStats(body, entries) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of items) {
    const projectKey = attrValue(entry.project, "");
    const article = makeElement("article", "item stats");
    setData(article, "project", entry.project);
    article.append(makeElement("h3", "stats-project multiline", fallbackText(entry.project, "No project")));

    const phasesGroup = makeElement("div", "stat-group");
    phasesGroup.append(makeElement("h4", "", "Time per phase"));
    const phases = validItems(entry.phases);
    if (phases.length === 0) {
      phasesGroup.append(makeElement("p", "stat-none", "None"));
    } else {
      const list = makeElement("div", "phases");
      phases.forEach((phase, index) => {
        const row = makeElement("div", "phase");
        const label = phaseLabel(phase);
        row.append(makeElement("span", "phase-label multiline", label));
        const median = numericOrNull(phase.median_seconds);
        const count = numericOrNull(phase.count);
        const value =
          median === null || count === null || count === 0
            ? "None"
            : `median ${formatDuration(median)}, ${count} ${plural(count, "time")}`;
        row.append(makeElement("span", "phase-value", value));
        addChart(
          row,
          mapTrend(phase.trend, "median_seconds"),
          `Time for ${label}`,
          formatDuration,
          `chart:${projectKey}:phase:${phase.kind}:${phase.from}:${index}`,
        );
        list.append(row);
      });
      phasesGroup.append(list);
    }
    article.append(phasesGroup);

    const returned = entry.returned && typeof entry.returned === "object" ? entry.returned : {};
    const returnedGroup = makeElement("div", "stat-group");
    returnedGroup.append(makeElement("h4", "", "Returns"));
    const returnedCount = numericOrNull(returned.count);
    returnedGroup.append(
      makeElement(
        "p",
        "stat-value",
        returnedCount === null ? "None" : `${returnedCount} ${plural(returnedCount, "time")}`,
      ),
    );
    addChart(
      returnedGroup,
      mapTrend(returned.trend, "count"),
      "Returns",
      undefined,
      `chart:${projectKey}:returned`,
    );
    article.append(returnedGroup);

    const ci = entry.ci && typeof entry.ci === "object" ? entry.ci : {};
    const ciGroup = makeElement("div", "stat-group");
    ciGroup.append(makeElement("h4", "", "CI duration"));
    const ciMedian = numericOrNull(ci.median_seconds);
    const ciCount = numericOrNull(ci.count);
    ciGroup.append(
      makeElement(
        "p",
        "stat-value",
        ciMedian === null || ciCount === null || ciCount === 0
          ? "None"
          : `median ${formatDuration(ciMedian)}, ${ciCount} ${plural(ciCount, "time")}`,
      ),
    );
    addChart(
      ciGroup,
      mapTrend(ci.trend, "median_seconds"),
      "CI duration",
      formatDuration,
      `chart:${projectKey}:ci`,
    );
    article.append(ciGroup);

    const tokens = entry.tokens && typeof entry.tokens === "object" ? entry.tokens : {};
    const tokensGroup = makeElement("div", "stat-group");
    tokensGroup.append(makeElement("h4", "", "Token usage"));
    const tokenSum = numericOrNull(tokens.sum);
    tokensGroup.append(makeElement("p", "stat-value", tokenSum === null ? "None" : String(tokenSum)));
    const tokenFields = makeElement("dl", "fields token-values");
    for (const [label, field, raw] of [
      ["Input", "input", tokens.input],
      ["Output", "output", tokens.output],
      ["Cache read", "cache_read", tokens.cache_read],
      ["Cache creation", "cache_creation", tokens.cache_creation],
    ]) {
      const row = makeElement("div", "field");
      const value = numericOrNull(raw);
      const dd = makeElement("dd", "token-value", String(value === null ? 0 : value));
      dd.dataset.field = field;
      row.append(makeElement("dt", "", label), dd);
      tokenFields.append(row);
    }
    tokensGroup.append(tokenFields);
    addChart(
      tokensGroup,
      mapTrend(tokens.trend, "sum"),
      "Token usage",
      undefined,
      `chart:${projectKey}:tokens`,
    );
    article.append(tokensGroup);

    const reported =
      entry.reported_content && typeof entry.reported_content === "object" ? entry.reported_content : {};
    const reportedGroup = makeElement("div", "stat-group reported-content");
    reportedGroup.append(makeElement("h4", "", "Reported content"));
    const reportedFields = makeElement("dl", "fields reported-content-values");
    for (const [label, field, raw] of [
      ["Required", "required", reported.required],
      ["Missing", "missing", reported.missing],
      ["Mismatched", "mismatched", reported.mismatched],
      ["Corrected", "corrected", reported.corrected],
    ]) {
      const row = makeElement("div", "field");
      const value = numericOrNull(raw);
      const dd = makeElement("dd", "reported-content-value", String(value === null ? 0 : value));
      dd.dataset.field = field;
      row.append(makeElement("dt", "", label), dd);
      reportedFields.append(row);
    }
    reportedGroup.append(reportedFields);
    article.append(reportedGroup);

    body.append(article);
  }
}

function phaseLabel(phase) {
  const kind = KIND_NAMES[phase.kind] || fallbackText(phase.kind, "Phase");
  const from = fallbackText(phase.from_label, textOf(phase.from));
  return from === "" ? kind : `${kind} (${from})`;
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

function renderFinished(body, entries, nowParsed) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of items) {
    const item = entry.item;
    const article = makeElement("article", "item finished-item");
    setData(article, "id", item && item.id);
    setData(article, "project", entry.project);
    const meta = makeElement("div", "meta");
    meta.append(projectSpan(entry.project));
    appendItem(meta, item);
    if (item && item.status !== null && item.status !== undefined && item.status !== "") {
      meta.append(makeElement("span", "status-tag multiline", String(item.status)));
    }
    article.append(meta);
    const line = makeElement("p", "ended");
    line.append(
      document.createTextNode("Ended at "),
      makeElement("span", "time", formatTime(entry.ended_at, "Time unknown")),
    );
    const elapsed = elapsedSeconds(nowParsed, entry.ended_at);
    if (elapsed !== null) {
      line.append(
        document.createTextNode(" ("),
        makeElement("span", "elapsed", `${formatDuration(elapsed)} ago`),
        document.createTextNode(")"),
      );
    }
    article.append(line);
    body.append(article);
  }
}

function renderDecisions(body, entries, nowParsed) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const entry of items) {
    const article = makeElement("article", "item decision-item");
    setData(article, "id", entry.id);
    setData(article, "project", entry.project);
    const meta = makeElement("div", "meta");
    meta.append(projectSpan(entry.project));
    article.append(meta);
    article.append(makeElement("h3", "question multiline", fallbackText(entry.question, "Not specified")));
    const fields = makeElement("dl", "fields");
    const userDecision = entry.source === "user";
    appendFieldText(fields, "Decided by", userDecision ? "User" : "Agent", "decided-by");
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
    appendFieldText(fields, "Recorded by", entry.by, "by multiline", "No session");
    appendFieldText(fields, "Time", formatTime(entry.at, "Time unknown"), "at", "Time unknown");
    if (textOf(entry.corrected_at) !== "") {
      appendFieldText(
        fields,
        "Corrected",
        formatTime(entry.corrected_at, "Time unknown"),
        "corrected-at",
        "Time unknown",
      );
    }
    appendFieldNode(fields, "Item", itemNode(entry.item), "item-field");
    article.append(fields);
    body.append(article);
  }
}

function renderSessions(body, entries, nowParsed, contextProject) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const session of items) {
    const article = makeElement("article", "item session");
    setData(article, "name", session.name);
    article.append(makeElement("h3", "session-name multiline", fallbackText(session.name, "Unnamed session")));
    const fields = makeElement("dl", "fields");
    const lastRecorded =
      session.last_recorded === null || session.last_recorded === undefined || session.last_recorded === ""
        ? "Never"
        : formatTime(session.last_recorded, "Never");
    appendFieldText(fields, "Last recorded", lastRecorded, "last-recorded", "Never");
    appendFieldText(
      fields,
      "Name registered",
      formatTime(session.registered_at, "Time unknown"),
      "registered",
      "Time unknown",
    );
    article.append(fields);
    if (session.no_telemetry_received === true) {
      article.append(makeElement("p", "no-telemetry", "No telemetry received"));
    }
    article.append(
      unitGroup("owner", "Units as owner", session.owner_units, session.name),
    );
    article.append(
      unitGroup("assignee", "Units as assignee", session.assignee_units, session.name),
    );
    article.append(sessionWaiting(session, nowParsed, contextProject));
    body.append(article);
  }
}

function unitGroup(role, title, unitsValue, sessionName) {
  const units = validItems(unitsValue);
  const key = `session:${attrValue(sessionName, "")}:${role}`;
  const details = makeElement("details", "unit-group");
  details.dataset.key = key;
  const summary = makeElement("summary", "multiline", `${title} (${units.length})`);
  summary.dataset.focusKey = key;
  details.append(summary);
  if (units.length === 0) {
    details.append(makeElement("p", "units-none", "None"));
    return details;
  }
  const list = makeElement("ul", "units");
  for (const entry of units) {
    const li = makeElement("li", "unit-ref");
    setData(li, "project", entry.project);
    li.append(projectSpan(entry.project), document.createTextNode(" "));
    appendItem(li, entry.item);
    list.append(li);
  }
  details.append(list);
  return details;
}
