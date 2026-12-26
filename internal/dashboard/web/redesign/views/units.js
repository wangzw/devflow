// Shared unit rows, details, waits and task-unit rows for the Now and Work views.

import { t, tn } from "/shared/i18n.js";
import {
  absTime,
  dur,
  elapsedMeter,
  h,
  icon,
  issueLabel,
  markup,
  messageWithSlot,
  num,
  parseTime,
  pill,
  raw,
  ref,
  since,
  statusText,
  tag,
} from "/shared/ui.js";

const TERMINAL_STATUSES = new Set(["Landed", "Completed", "Withdrawn"]);
const QUEUED_WAIT_KINDS = new Set(["load", "conflict", "external"]);

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function text(value) {
  if (typeof value === "string") {
    return value;
  }
  return value === null || value === undefined ? "" : String(value);
}

function resolveParam(value) {
  if (Array.isArray(value)) {
    return value.map(resolveParam);
  }
  if (isObject(value) && typeof value.key === "string") {
    return messageText(value);
  }
  return value;
}

/**
 * Resolves a structured model message descriptor into current-language text.
 * Plain strings (including recorded content) are returned unchanged.
 */
export function messageText(value) {
  if (typeof value === "string") {
    return value;
  }
  if (!isObject(value) || typeof value.key !== "string") {
    return value === null || value === undefined ? "" : String(value);
  }
  const params = {};
  if (isObject(value.params)) {
    for (const [name, entry] of Object.entries(value.params)) {
      params[name] = resolveParam(entry);
    }
  }
  if (value.one !== undefined) {
    const parsed = Number(value.count);
    const count = Number.isFinite(parsed) ? parsed : 0;
    return tn(count, value.one, value.key, params);
  }
  return t(value.key, params);
}

/**
 * Returns a copy of the frozen view context with the single-project flag and
 * model clock injected for shared display helpers.
 */
export function displayContext(model, ctx) {
  const base = isObject(ctx) ? ctx : {};
  const source = isObject(model) ? model : {};
  const single = Boolean(source.ctx && source.ctx.single);
  const now = Number.isFinite(source.now) ? source.now : base.now;
  const selected = typeof source.project === "string" ? source.project.trim() : "";
  const projects = Array.isArray(source.projects) ? source.projects : [];
  const project = selected || (single && projects.length === 1 ? projects[0] : "");
  return { ...base, single, project, now };
}

function waitObject(wait) {
  return isObject(wait) ? wait : {};
}

function issueObject(value) {
  return isObject(value) ? value : null;
}

function itemKey(entry) {
  if (typeof entry.key === "string" && entry.key !== "") {
    return entry.key;
  }
  const item = issueObject(entry.item) || {};
  const id = item.id === undefined || item.id === null ? "" : String(item.id);
  return `${text(entry.project)}:${id}`;
}

function stateKey(entry) {
  return `unit:${itemKey(entry)}`;
}

function isFinished(unit) {
  const entry = isObject(unit) ? unit : {};
  const item = issueObject(entry.item) || {};
  const status = text(entry.status) || text(item.status);
  return entry.stage === "done" || TERMINAL_STATUSES.has(status) || entry.finished === true;
}

function addFocusKey(node, key) {
  if (
    node &&
    node.nodeType === 1 &&
    (node.tagName === "A" || node.tagName === "BUTTON") &&
    !node.hasAttribute("data-focus-key")
  ) {
    node.setAttribute("data-focus-key", key);
  }
  return node;
}

function refWithKey(item, ctx, key) {
  return addFocusKey(ref(item, ctx), key);
}

/** Translates the kind of an open wait record into a phrase. */
export function waitPhrase(wait, ctx) {
  const entry = waitObject(wait);
  const kind = text(entry.kind);
  if (kind === "answer") {
    const session = text(entry.waited_session);
    return t("Waiting for an answer from {session}", {
      session: session || t("no session"),
    });
  }
  if (kind === "load") {
    return t("Waiting for machine load");
  }
  if (kind === "conflict") {
    const item = entry.waited_item;
    const label = issueObject(item)
      ? issueLabel(item, ctx)
      : text(item) || t("an item");
    return t("Waiting because of a conflict with {item}", { item: label });
  }
  if (kind === "external") {
    return t("Waiting for an external condition");
  }
  return t("Waiting ({kind})", { kind: kind || t("unknown kind") });
}

/** Joins the phrases of a unit's own queued waits. */
export function queuedWaitText(unit, ctx) {
  const entry = isObject(unit) ? unit : {};
  const waits = Array.isArray(entry.waits) ? entry.waits : [];
  const phrases = [];
  for (const wait of waits) {
    const item = waitObject(wait);
    if (isObject(item.work_item) || !QUEUED_WAIT_KINDS.has(text(item.kind))) {
      continue;
    }
    const phrase = waitPhrase(item, ctx);
    if (!phrases.includes(phrase)) {
      phrases.push(phrase);
    }
  }
  return phrases.join(t(", "));
}

function startCell(entry, ctx) {
  if (!entry.ready) {
    return waitsFor(entry, ctx);
  }
  const waitText = entry.queued ? queuedWaitText(entry, ctx) : "";
  return waitText !== ""
    ? tag(waitText, "info", "wait")
    : tag(t("ready to start"), "good", "check");
}

/** Returns the registration load of a load wait, or an empty string without a sample. */
export function waitLoadText(wait) {
  const entry = waitObject(wait);
  if (text(entry.kind) !== "load") {
    return "";
  }
  const load = entry.host_load1;
  const cpus = entry.host_cpus;
  const ratio = entry.host_mem_available_ratio;
  if (
    typeof load !== "number" ||
    typeof cpus !== "number" ||
    typeof ratio !== "number" ||
    !Number.isFinite(load) ||
    !Number.isFinite(cpus) ||
    !Number.isFinite(ratio)
  ) {
    return "";
  }
  return t(
    "at registration: load {load} on {cpus} CPUs, {memory} memory available",
    {
      load: String(load),
      cpus: String(Math.round(cpus)),
      memory: `${Math.round(ratio * 100)}%`,
    },
  );
}

/** Renders one open wait record as a compact line with its elapsed time. */
export function waitLine(wait, ctx) {
  const entry = waitObject(wait);
  const view = isObject(ctx) ? ctx : {};
  const started = parseTime(entry.started_at);
  const reference = Number.isFinite(view.now) ? view.now : Date.now();
  const elapsed = Number.isFinite(started)
    ? dur((reference - started) / 1000)
    : t("time unknown");
  const workItem = issueObject(entry.work_item);
  const title = workItem ? text(workItem.title) : "";
  const reason = text(entry.reason);
  const reasonNodes = reason === "" ? t("no reason") : markup(entry.reason_html, reason) || raw(reason);
  const loadText = waitLoadText(entry);
  return h(
    "p",
    { class: "wait-line" },
    icon("wait"),
    h(
      "span",
      null,
      title ? [raw(title), t(" · ")] : null,
      messageWithSlot("{what}: {reason}", { what: waitPhrase(entry, view) }, "reason", reasonNodes),
      loadText !== "" ? [t(" · "), h("span", { class: "muted" }, loadText)] : null,
    ),
    h("span", { class: "muted nowrap" }, elapsed),
  );
}

function dependencyStatus(dep) {
  if (dep.unit && typeof dep.unit.status === "string" && dep.unit.status !== "") {
    return dep.unit.status;
  }
  if (dep.item && typeof dep.item.status === "string" && dep.item.status !== "") {
    return dep.item.status;
  }
  return "";
}

function dependencyStatusText(status) {
  return status === "" ? t("not in view") : statusText(status);
}

function blockerChip(dep, ctx, index, unitKey, keyPrefix) {
  const entry = isObject(dep) ? dep : {};
  const stage = entry.unit ? entry.unit.stage : "outside";
  const item = issueObject(entry.item);
  if (!item) {
    return h("span", { class: "dep", data: { stage } }, raw(entry.text) || t("Blocked"));
  }
  const status = dependencyStatus(entry);
  const title = `${text(item.title)} — ${dependencyStatusText(status)}`;
  return h(
    "span",
    { class: "dep", data: { stage }, title },
    h("i", { class: "dot", "aria-hidden": "true" }),
    refWithKey(item, ctx, `${keyPrefix}:${unitKey}:${index}`),
  );
}

/** Renders wait-target chips and pending-decision tags for a blocked unit. */
export function waitsFor(unit, ctx, limit = 4) {
  return waitsForKeyed(unit, ctx, limit, "unit-waiting");
}

// keyPrefix keeps the chip focus keys of a unit shown in two lists apart.
function waitsForKeyed(unit, ctx, limit, keyPrefix) {
  const entry = isObject(unit) ? unit : {};
  const blocked = Array.isArray(entry.blocked) ? entry.blocked : [];
  if (blocked.length === 0) {
    return null;
  }
  const deps = Array.isArray(entry.deps) ? entry.deps : [];
  const pending = Array.isArray(entry.pending) ? entry.pending : [];
  const parsedLimit = Number(limit);
  const max = Number.isFinite(parsedLimit) && parsedLimit > 0 ? Math.floor(parsedLimit) : 4;
  const shown = deps.slice(0, max);
  const rest = deps.length - shown.length;
  const children = [];
  if (shown.length > 0) {
    const unitKey = itemKey(entry);
    for (let index = 0; index < shown.length; index += 1) {
      children.push(blockerChip(shown[index], ctx, index, unitKey, keyPrefix));
    }
    if (rest > 0) {
      children.push(h("span", { class: "muted" }, t("+{n}", { n: num(rest) })));
    }
  }
  if (pending.length > 0) {
    children.push(
      tag(tn(pending.length, "a decision", "{n} decisions"), "critical", "stop"),
    );
  }
  if (children.length === 0) {
    return null;
  }
  return h("span", { class: "waits-for" }, h("span", { class: "muted" }, t("after")), children);
}

function taskItemOf(unit) {
  const task = unit && unit.task;
  if (!isObject(task)) {
    return null;
  }
  if (isObject(task.item)) {
    return task.item;
  }
  if (task.issue !== undefined || task.id !== undefined) {
    return task;
  }
  return null;
}

function dependencyUntilText(until) {
  switch (text(until)) {
    case "started":
      return t("waiting for it to start");
    case "submitted":
      return t("waiting for it to be submitted");
    case "approved":
      return t("waiting for it to be approved");
    case "boarded":
      return t("waiting for it to board");
    case "landed":
      return t("waiting for it to land");
    case "completed":
      return t("waiting for it to complete");
    default:
      return "";
  }
}

function dependencyItem(dep, ctx, unitKey, index) {
  const entry = isObject(dep) ? dep : {};
  const item = issueObject(entry.item);
  if (!item) {
    return h("li", null, raw(entry.text) || t("Blocked"));
  }
  const status = dependencyStatus(entry);
  const title = text(item.title);
  const note = dependencyUntilText(entry.until);
  return h(
    "li",
    null,
    refWithKey(item, ctx, `unit-blocked:${unitKey}:${index}`),
    title ? [" ", raw(title)] : null,
    " ",
    pill(status === "" ? dependencyStatusText(status) : status),
    note !== "" ? [t(" · "), h("span", { class: "muted" }, note)] : null,
  );
}

/** Renders the expanded details of one unit as a definition list. */
export function unitDetails(unit, ctx) {
  const entry = isObject(unit) ? unit : {};
  const view = isObject(ctx) ? ctx : {};
  const key = itemKey(entry);
  const finished = isFinished(entry);
  const rows = [];
  const row = (label, ...value) => {
    rows.push(h("div", { class: "detail-row" }, h("dt", null, label), h("dd", null, ...value)));
  };

  const taskItem = taskItemOf(entry);
  if (taskItem) {
    row(
      t("Task"),
      refWithKey(taskItem, view, `unit-task:${key}`),
      " ",
      raw(taskItem.title),
    );
  }
  if (!view.single && text(entry.project) !== "") {
    row(t("Project"), raw(entry.project));
  }
  const session = text(entry.session);
  if (session !== "") {
    row(t(entry.role === "owner" ? "Owner" : "Assignee"), raw(session));
  }
  if (Number.isFinite(entry.at)) {
    row(t("In this status since"), absTime(entry.at));
  }
  if (entry.usual) {
    row(
      t("Usual duration"),
      t("{d} (median of {n} records)", {
        d: dur(entry.usual),
        n: num(entry.usualCount),
      }),
    );
  } else if (!finished) {
    row(t("Usual duration"), t("No usual duration, fewer than 5 records"));
  }

  const deps = Array.isArray(entry.deps) ? entry.deps : [];
  if (!finished && deps.length > 0) {
    row(
      t("Blocked by"),
      h(
        "ul",
        { class: "detail-list" },
        deps.map((dep, index) => dependencyItem(dep, view, key, index)),
      ),
    );
  }

  const pending = Array.isArray(entry.pending) ? entry.pending : [];
  if (!finished) {
    for (const block of pending) {
      const value = isObject(block) ? block : {};
      const label = value.kind === "pending" ? t("Waiting for a decision") : t("Blocked");
      row(label, raw(value.text) || t("Blocked"));
    }
  }

  const waits = Array.isArray(entry.waits) ? entry.waits : [];
  if (!finished && waits.length > 0) {
    row(
      t("Open waits"),
      waits.map((wait) => waitLine(wait, view)),
    );
  }

  const dependents = Array.isArray(entry.dependents) ? entry.dependents : [];
  if (!finished && dependents.length > 0) {
    const shown = dependents.slice(0, 24);
    const rest = dependents.length - shown.length;
    row(
      t("Unblocks"),
      h(
        "span",
        { class: "ref-list" },
        shown.map((dependent, index) => {
          const dep = isObject(dependent) ? dependent : {};
          return h(
            "span",
            { class: "dep", data: { stage: dep.stage } },
            refWithKey(dep.item, view, `unit-unblocks:${key}:${index}`),
          );
        }),
        rest > 0 ? h("span", { class: "muted" }, t("and {n} more", { n: num(rest) })) : null,
      ),
    );
  }

  return h("dl", { class: "details" }, rows);
}

function uiGet(ctx, key, fallback) {
  const ui = ctx && ctx.ui;
  if (ui && typeof ui.get === "function") {
    const value = ui.get(key, fallback);
    return value === undefined ? fallback : value;
  }
  return fallback;
}

function uiSet(ctx, key, value) {
  const ui = ctx && ctx.ui;
  if (ui && typeof ui.set === "function") {
    ui.set(key, value);
  }
}

function longFlag() {
  return tag(t("5× usual"), "warn", "clock", { label: t("Unusually long (5× usual)") });
}

function rowFlags(unit) {
  const out = [];
  if (unit.long) {
    out.push(longFlag());
  }
  const waits = Array.isArray(unit.waits) ? unit.waits : [];
  if (waits.length > 0) {
    out.push(tag(t("{n} waiting", { n: num(waits.length) }), "info", "wait"));
  }
  const pending = Array.isArray(unit.pending) ? unit.pending : [];
  if (pending.length > 0 && unit.stage !== "queued") {
    out.push(tag(t("needs a decision"), "critical", "stop"));
  }
  return out;
}

function sessionTitle(unit, hasSession) {
  if (!hasSession) {
    return "";
  }
  return unit.role === "owner" ? t("Owner") : t("Assignee");
}

function detailIdFor(entry) {
  return `unit-detail-${itemKey(entry).replace(/[^A-Za-z0-9_-]/g, "-")}`;
}

/** Renders one expandable unit row for In flight ("flight") or Up next ("queue"). */
export function unitRow(unit, ctx, mode = "flight") {
  const entry = isObject(unit) ? unit : {};
  const view = isObject(ctx) ? ctx : {};
  const rowMode = mode === "queue" ? "queue" : "flight";
  const key = stateKey(entry);
  const unitKey = itemKey(entry);
  const item = issueObject(entry.item) || {};
  const open = Boolean(uiGet(view, key, false));
  const detailId = detailIdFor(entry);
  const detail = h(
    "div",
    {
      class: "urow-detail",
      id: detailId,
      hidden: open ? null : true,
      "data-render-key": `unit-detail:${unitKey}`,
    },
    open ? unitDetails(entry, view) : null,
  );
  const toggle = h(
    "button",
    {
      type: "button",
      class: "row-toggle",
      "aria-expanded": String(open),
      "aria-controls": detailId,
      "aria-label": t("Details for {issue}", { issue: issueLabel(item, view) }),
      "data-key": key,
      "data-focus-key": key,
      "data-state-key": key,
      onclick: (event) => flip(event, toggle),
    },
    icon("chevron"),
  );

  const flip = (event, fallback) => {
    const current =
      event && event.currentTarget && event.currentTarget.nodeType === 1
        ? event.currentTarget
        : fallback;
    const host =
      current && typeof current.closest === "function" ? current.closest(".urow") : null;
    const toggleNode = host ? host.querySelector(".row-toggle") : toggle;
    const detailNode = host ? host.querySelector(".urow-detail") : detail;
    const domOpen = Boolean(
      toggleNode && toggleNode.getAttribute("aria-expanded") === "true",
    );
    const currentOpen = Boolean(uiGet(view, key, domOpen));
    const next = !currentOpen;
    uiSet(view, key, next);
    if (toggleNode) {
      toggleNode.setAttribute("aria-expanded", String(next));
    }
    if (detailNode) {
      detailNode.hidden = !next;
      if (next && !detailNode.firstChild) {
        detailNode.appendChild(unitDetails(entry, view));
      }
    }
  };

  const title = text(item.title);
  const titleNode = h(
    "span",
    { class: "urow-title" },
    h("span", { class: "urow-text", title }, raw(title) || t("Untitled")),
    rowFlags(entry),
  );
  const issueNode = h(
    "span",
    { class: "urow-ref" },
    refWithKey(item, view, `unit-issue:${unitKey}`),
  );
  const hasSession = text(entry.session) !== "";
  const sessionNode = h(
    "span",
    { class: "urow-session", title: sessionTitle(entry, hasSession) },
    hasSession ? raw(entry.session) : h("span", { class: "muted" }, t("unassigned")),
  );

  let cells;
  if (rowMode === "queue") {
    const dependents = Array.isArray(entry.dependents) ? entry.dependents : [];
    const count = dependents.length > 0
      ? dependents.length
      : Number.isFinite(entry.unblocks)
        ? entry.unblocks
        : 0;
    cells = [
      h(
        "span",
        { class: "urow-deps" },
        startCell(entry, view),
      ),
      h(
        "span",
        { class: "urow-unblocks muted nowrap" },
        count > 0 ? t("unblocks {n}", { n: num(count) }) : null,
      ),
    ];
  } else {
    const blocked = Array.isArray(entry.blocked) ? entry.blocked : [];
    const waiting = blocked.length > 0 ? waitsFor(entry, view, 2) : null;
    cells = [
      h("span", { class: "urow-status" }, pill(text(entry.status) || text(item.status))),
      sessionNode,
      h("span", { class: "urow-time" }, waiting || elapsedMeter(entry)),
    ];
  }

  const line = h(
    "div",
    {
      class: "urow-line",
      onclick: (event) => {
        const target = event && event.target;
        if (
          target &&
          typeof target.closest === "function" &&
          target.closest("a, button")
        ) {
          return;
        }
        flip(event, line);
      },
    },
    toggle,
    issueNode,
    titleNode,
    ...cells,
  );

  return h(
    "div",
    {
      class: "urow",
      "data-render-key": key,
      data: {
        mode: rowMode,
        unit: unitKey,
        tone: entry.warn || entry.long ? "warn" : "",
      },
    },
    line,
    detail,
  );
}

/** Renders the column headings for an In flight or Up next unit table. */
export function unitTableHead(mode) {
  const rowMode = mode === "queue" ? "queue" : "flight";
  const labels = rowMode === "queue"
    ? [null, "Unit", null, "Starts after", null]
    : [null, "Unit", null, "Status", "Session", "Time in status"];
  return h(
    "div",
    { class: "urow-head", data: { mode: rowMode }, "aria-hidden": "true" },
    labels.map((label) => h("span", null, label === null ? null : t(label))),
  );
}

function finishedAt(unit) {
  if (Number.isFinite(unit.at)) {
    return unit.at;
  }
  const ended = parseTime(unit.ended_at);
  if (Number.isFinite(ended)) {
    return ended;
  }
  return parseTime(unit.status_at);
}

/** Renders one compact unit row for a task or root-unit expansion. */
export function taskUnitRow(unit, ctx) {
  const entry = isObject(unit) ? unit : {};
  const view = isObject(ctx) ? ctx : {};
  const key = stateKey(entry);
  const unitKey = itemKey(entry);
  const item = issueObject(entry.item) || {};
  const finished = isFinished(entry);
  const status = text(entry.status) || text(item.status);
  const title = text(item.title);
  const hasSession = text(entry.session) !== "";
  const flags = [];
  if (!finished && entry.long) {
    flags.push(longFlag());
  }
  const taskItem = taskItemOf(entry);
  if (taskItem) {
    flags.push(
      h(
        "span",
        { class: "task-badge task-marker" },
        t("task"),
        " ",
        refWithKey(taskItem, view, `task-unit-task:${unitKey}`),
      ),
    );
  }
  const blocked = Array.isArray(entry.blocked) ? entry.blocked : [];
  let timing;
  if (finished) {
    timing = since(finishedAt(entry), view.now);
  } else if (blocked.length > 0) {
    timing = waitsForKeyed(entry, view, 2, "task-unit-waiting") || elapsedMeter(entry);
  } else {
    timing = elapsedMeter(entry);
  }
  const line = h(
    "div",
    { class: "urow-line" },
    h(
      "span",
      { class: "urow-ref" },
      refWithKey(item, view, `task-unit-issue:${unitKey}`),
    ),
    h(
      "span",
      { class: "urow-title" },
      h("span", { class: "urow-text", title }, raw(title) || t("Untitled")),
      flags,
    ),
    h("span", { class: "urow-status" }, pill(status)),
    h(
      "span",
      { class: "urow-session", title: sessionTitle(entry, hasSession) },
      hasSession ? raw(entry.session) : h("span", { class: "muted" }, t("unassigned")),
    ),
    h("span", { class: "urow-time" }, timing),
  );
  const waits = Array.isArray(entry.waits) ? entry.waits : [];
  const waitsNode =
    !finished && waits.length > 0
      ? h(
          "div",
          { class: "waits" },
          waits.map((wait) => waitLine(wait, view)),
        )
      : null;
  return h(
    "div",
    {
      class: "urow urow-compact",
      "data-render-key": key,
      data: {
        mode: "task",
        unit: unitKey,
        tone: entry.warn || (!finished && entry.long) ? "warn" : "",
      },
    },
    line,
    waitsNode,
  );
}
