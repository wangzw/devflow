import { trend, trendDetails } from "/trend.js";

const KIND_NAMES = {
  task: "任务",
  unit: "单元",
  "work-item": "工作项",
};

const ANOMALY_KIND_NAMES = {
  "issue-unrecorded": "issue 没有登记",
  "issue-closed-early": "issue 提前关闭",
  "issue-left-open": "issue 没有关闭",
  "issue-reopened": "issue 重新打开",
  "issue-state-mismatch": "issue 状态不符",
  "ref-unrecorded": "分支或 PR 没有登记",
  "ref-left-behind": "分支或 PR 还在",
  "commits-after-submit": "送审后有新提交",
  "branch-missing": "分支不见了",
  "landed-commit-missing": "落地的提交不在目标分支",
  "target-commit-unrecorded": "目标分支有未登记的提交",
  "dependency-never-met": "依赖无法满足",
  overdue: "超时",
  "previous-mismatch": "前一件事不符",
  "commit-mismatch": "提交不符",
  "condition-unmet": "条件不满足",
  "external-unreadable": "读不到外部系统",
  "rules-invalid": "规则文件无效",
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
    renderActive(body, root.active, nowParsed);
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
    renderSessions(body, asArray(root.sessions), nowParsed);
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
  return makeElement("span", "project multiline", fallbackText(project, "未指定项目"));
}

function itemNode(item) {
  const span = makeElement("span", "item-ref");
  appendItem(span, item);
  return span;
}

function appendItem(container, item) {
  if (item === null || item === undefined || typeof item !== "object") {
    container.append(makeElement("span", "item-missing", "无所属条目"));
    return;
  }
  const kind = KIND_NAMES[item.kind] || fallbackText(item.kind, "条目");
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

function appendFieldText(dl, label, value, className, fallback = "暂无") {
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
    return makeElement("span", "no-options", "没有选项");
  }
  const ol = makeElement("ol", "options");
  for (const option of list) {
    ol.append(makeElement("li", "option multiline", fallbackText(option, "暂无")));
  }
  return ol;
}

function appendEmpty(parent) {
  const empty = makeElement("p", "empty", "没有");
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

function formatTime(value, fallback = "时间未知") {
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
    return "暂无";
  }
  if (seconds < 60) {
    return "不到 1 分钟";
  }
  if (seconds < 3600) {
    return `${Math.floor(seconds / 60)} 分钟`;
  }
  if (seconds < 86400) {
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    return minutes === 0 ? `${hours} 小时` : `${hours} 小时 ${minutes} 分`;
  }
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  return hours === 0 ? `${days} 天` : `${days} 天 ${hours} 小时`;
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
      entry.kind === "decision" ? "要决定" : entry.kind === "blocker" ? "要解决" : fallbackText(entry.kind, "待定事项");
    meta.append(makeElement("span", "kind-tag multiline", kindLabel));
    article.append(meta);
    article.append(makeElement("h3", "question multiline", fallbackText(entry.question, "没有写明")));
    const fields = makeElement("dl", "fields");
    appendFieldText(fields, "背景", entry.context, "context multiline", "暂无");
    appendFieldNode(fields, "选项", optionsNode(entry.options), "options-wrap");
    appendFieldText(fields, "建议", entry.recommendation, "recommendation multiline", "暂无");
    appendFieldText(fields, "提出的会话", entry.raised_by, "raised-by multiline", "未指定会话");
    appendFieldNode(fields, "所属条目", itemNode(entry.item), "item-field");
    const elapsed = elapsedSeconds(nowParsed, entry.raised_at);
    const waited = elapsed === null ? "暂无" : `已等 ${formatDuration(elapsed)}`;
    appendFieldText(fields, "等待", waited, "waited", "暂无");
    article.append(fields);
    body.append(article);
  }
}

function renderActive(body, active, nowParsed) {
  const tasks = validItems(active && active.tasks);
  const units = validItems(active && active.units);
  if (tasks.length === 0 && units.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const task of tasks) {
    body.append(renderTask(task, nowParsed));
  }
  for (const unit of units) {
    body.append(renderUnit(unit, unit.project, nowParsed));
  }
}

function renderTask(task, nowParsed) {
  const article = makeElement("article", "item task");
  setData(article, "id", task.item && task.item.id);
  setData(article, "project", task.project);
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(task.project));
  appendItem(meta, task.item);
  article.append(meta);
  article.append(makeElement("p", "owner multiline", `owner：${fallbackText(task.owner, "未指定")}`));
  article.append(makeElement("p", "summary multiline", fallbackText(task.summary, "暂无")));
  const units = validItems(task.units);
  if (units.length > 0) {
    const box = makeElement("div", "units");
    for (const unit of units) {
      box.append(renderUnit(unit, task.project, nowParsed));
    }
    article.append(box);
  }
  return article;
}

function renderUnit(unit, fallbackProject, nowParsed) {
  const project = unit.project !== null && unit.project !== undefined ? unit.project : fallbackProject;
  const article = makeElement("article", "item unit");
  setData(article, "id", unit.item && unit.item.id);
  setData(article, "project", project);
  const meta = makeElement("div", "meta");
  meta.append(projectSpan(project));
  appendItem(meta, unit.item);
  article.append(meta);
  article.append(makeElement("p", "line multiline", unitLine(unit, nowParsed)));
  return article;
}

function unitLine(unit, nowParsed) {
  const status = fallbackText(unit.item && unit.item.status, "状态未知");
  const session = fallbackText(unit.session, "未指定会话");
  const parts = [status, session];
  const blocked = validItems(unit.blocked)
    .map((item) => textOf(item.text))
    .filter((text) => text !== "");
  if (blocked.length > 0) {
    parts.push(...blocked);
    return parts.join("，");
  }
  const elapsed = elapsedSeconds(nowParsed, unit.status_at);
  parts.push(elapsed === null ? "暂无" : formatDuration(elapsed));
  const usualSeconds = numericOrNull(unit.usual_seconds);
  parts.push(usualSeconds === null ? "平时暂无" : `平时 ${formatDuration(usualSeconds)}`);
  return parts.join("，");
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
    const kind = ANOMALY_KIND_NAMES[entry.kind] || fallbackText(entry.kind, "异常");
    meta.append(makeElement("span", "kind-tag anomaly-tag multiline", `异常：${kind}`));
    article.append(meta);
    article.append(makeElement("p", "text multiline", fallbackText(entry.text, "没有说明")));
    const fields = makeElement("dl", "fields");
    appendFieldNode(fields, "所属条目", itemNode(entry.item), "item-field");
    const recipients = asArray(entry.recipients)
      .map((recipient) => textOf(recipient))
      .filter((text) => text !== "")
      .join("，");
    appendFieldText(fields, "接收者", recipients, "recipients multiline", "没有");
    const elapsed = elapsedSeconds(nowParsed, entry.since);
    const since = elapsed === null ? "发现时间未知" : `${formatDuration(elapsed)}前发现`;
    appendFieldText(fields, "发现", since, "since", since);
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
    article.append(makeElement("h3", "stats-project multiline", fallbackText(entry.project, "未指定项目")));

    const phasesGroup = makeElement("div", "stat-group");
    phasesGroup.append(makeElement("h4", "", "各阶段用时"));
    const phases = validItems(entry.phases);
    if (phases.length === 0) {
      phasesGroup.append(makeElement("p", "stat-none", "没有"));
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
            ? "暂无"
            : `中位数 ${formatDuration(median)}，${count} 次`;
        row.append(makeElement("span", "phase-value", value));
        addChart(
          row,
          mapTrend(phase.trend, "median_seconds"),
          `${label}的用时`,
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
    returnedGroup.append(makeElement("h4", "", "退回次数"));
    const returnedCount = numericOrNull(returned.count);
    returnedGroup.append(
      makeElement("p", "stat-value", returnedCount === null ? "暂无" : `${returnedCount} 次`),
    );
    addChart(
      returnedGroup,
      mapTrend(returned.trend, "count"),
      "退回次数",
      undefined,
      `chart:${projectKey}:returned`,
    );
    article.append(returnedGroup);

    const ci = entry.ci && typeof entry.ci === "object" ? entry.ci : {};
    const ciGroup = makeElement("div", "stat-group");
    ciGroup.append(makeElement("h4", "", "CI 耗时"));
    const ciMedian = numericOrNull(ci.median_seconds);
    const ciCount = numericOrNull(ci.count);
    ciGroup.append(
      makeElement(
        "p",
        "stat-value",
        ciMedian === null || ciCount === null || ciCount === 0
          ? "暂无"
          : `中位数 ${formatDuration(ciMedian)}，${ciCount} 次`,
      ),
    );
    addChart(
      ciGroup,
      mapTrend(ci.trend, "median_seconds"),
      "CI 耗时",
      formatDuration,
      `chart:${projectKey}:ci`,
    );
    article.append(ciGroup);

    const tokens = entry.tokens && typeof entry.tokens === "object" ? entry.tokens : {};
    const tokensGroup = makeElement("div", "stat-group");
    tokensGroup.append(makeElement("h4", "", "token 用量"));
    const tokenSum = numericOrNull(tokens.sum);
    tokensGroup.append(makeElement("p", "stat-value", tokenSum === null ? "暂无" : String(tokenSum)));
    addChart(
      tokensGroup,
      mapTrend(tokens.trend, "sum"),
      "token 用量",
      undefined,
      `chart:${projectKey}:tokens`,
    );
    article.append(tokensGroup);

    body.append(article);
  }
}

function phaseLabel(phase) {
  const kind = KIND_NAMES[phase.kind] || fallbackText(phase.kind, "阶段");
  const from = fallbackText(phase.from_label, textOf(phase.from));
  return from === "" ? kind : `${kind}，${from}`;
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
      document.createTextNode("结束于 "),
      makeElement("span", "time", formatTime(entry.ended_at, "时间未知")),
    );
    const elapsed = elapsedSeconds(nowParsed, entry.ended_at);
    if (elapsed !== null) {
      line.append(
        document.createTextNode("（"),
        makeElement("span", "elapsed", `${formatDuration(elapsed)}前`),
        document.createTextNode("）"),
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
    article.append(makeElement("h3", "question multiline", fallbackText(entry.question, "没有写明")));
    const fields = makeElement("dl", "fields");
    appendFieldNode(fields, "选项", optionsNode(entry.options), "options-wrap");
    appendFieldText(fields, "选择", entry.choice, "choice multiline", "暂无");
    appendFieldText(fields, "理由", entry.reason, "reason multiline", "暂无");
    appendFieldText(fields, "撤销的办法", entry.undo, "undo multiline", "暂无");
    appendFieldText(fields, "登记的会话", entry.by, "by multiline", "未指定会话");
    appendFieldText(fields, "时间", formatTime(entry.at, "时间未知"), "at", "时间未知");
    appendFieldNode(fields, "所属条目", itemNode(entry.item), "item-field");
    article.append(fields);
    body.append(article);
  }
}

function renderSessions(body, entries, nowParsed) {
  const items = validItems(entries);
  if (items.length === 0) {
    appendEmpty(body);
    return;
  }
  for (const session of items) {
    const article = makeElement("article", "item session");
    setData(article, "name", session.name);
    article.append(makeElement("h3", "session-name multiline", fallbackText(session.name, "未命名会话")));
    const fields = makeElement("dl", "fields");
    const lastRecorded =
      session.last_recorded === null || session.last_recorded === undefined || session.last_recorded === ""
        ? "还没有"
        : formatTime(session.last_recorded, "还没有");
    appendFieldText(fields, "最近一次登记", lastRecorded, "last-recorded", "还没有");
    appendFieldText(
      fields,
      "登记名字的时间",
      formatTime(session.registered_at, "时间未知"),
      "registered",
      "时间未知",
    );
    article.append(fields);
    article.append(
      unitGroup("owner", "作为 owner 负责的单元", session.owner_units, session.name),
    );
    article.append(
      unitGroup("assignee", "作为 assignee 负责的单元", session.assignee_units, session.name),
    );
    body.append(article);
  }
}

function unitGroup(role, title, unitsValue, sessionName) {
  const units = validItems(unitsValue);
  const key = `session:${attrValue(sessionName, "")}:${role}`;
  const details = makeElement("details", "unit-group");
  details.dataset.key = key;
  const summary = makeElement("summary", "multiline", `${title}（${units.length}）`);
  summary.dataset.focusKey = key;
  details.append(summary);
  if (units.length === 0) {
    details.append(makeElement("p", "units-none", "没有"));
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
