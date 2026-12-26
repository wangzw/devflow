// The side region: the log of everything up to the playhead, and the
// telemetry details of a session segment or the totals of a day past
// retention.

import { ANOMALY_KIND_NAMES } from "/shared/anomaly-kinds.js";
import { locale, t, tn } from "/shared/i18n.js";
import { absTime, compact, dur, h, icon, issueLabel, markup, messageWithSlot, num, pill, raw, ref, tag } from "/shared/ui.js";
import { EVENT_LABELS, pairTelemetry, summarizeTelemetry, waitPhrase } from "./model.js";

const PAGE = 120;
const TOOL_ROWS = 8;
const SERVICE = "service";

const KINDS = Object.freeze([
  { key: "event", label: "Events", kinds: ["event"] },
  { key: "wait", label: "Waits", kinds: ["wait"] },
  { key: "decision", label: "Questions and decisions", kinds: ["pending", "decision"] },
  { key: "anomaly", label: "Anomalies", kinds: ["anomaly"] },
]);
const KIND_OF = { event: "event", wait: "wait", pending: "decision", decision: "decision", anomaly: "anomaly" };
const ANOMALY_LABELS = { raised: "Anomaly raised", dismissed: "Anomaly dismissed", cleared: "Anomaly cleared" };

// Fields a decision correction may record the earlier value of, in the order
// the decision shows them.
const BEFORE_FIELDS = [
  ["question", "Question"],
  ["options", "Options"],
  ["choice", "Choice"],
  ["reason", "Reason"],
  ["undo", "How to undo"],
];

const UI_TAB = "log:tab";
const UI_KINDS = "log:kinds";
const UI_LIMIT = "log:limit";
const UI_OPEN = "log:open";
const UI_CORRECTIONS = "log:corrections";
const UI_SCROLL = "log:scroll";
const UI_DETAILS = "log:details";

const TAB_LOG = "rp-log-tab-log";
const TAB_TELEMETRY = "rp-log-tab-telemetry";
const PANEL_LOG = "rp-log-panel-log";
const PANEL_TELEMETRY = "rp-log-panel-telemetry";

function pad(value) {
  return String(value).padStart(2, "0");
}

// Local time of day to the second, with the month and day when the replay
// spans more than one day.
function clock(ms, withDate) {
  if (!Number.isFinite(ms)) {
    return "—";
  }
  const date = new Date(ms);
  const time = `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
  return withDate ? `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${time}` : time;
}

function sessionName(name) {
  return name === "" || name === SERVICE ? t("service") : name;
}

function anomalyKindName(kind) {
  if (Object.hasOwn(ANOMALY_KIND_NAMES, kind)) {
    return t(ANOMALY_KIND_NAMES[kind]);
  }
  return kind || t("unknown");
}

function anomalySummary(anomalies) {
  const counts = new Map();
  for (const anomaly of anomalies) {
    counts.set(anomaly.kind, (counts.get(anomaly.kind) || 0) + 1);
  }
  return Array.from(counts, ([kind, count]) => (count > 1 ? `${anomalyKindName(kind)} ×${count}` : anomalyKindName(kind))).join(t(", "));
}

const WAIT_KIND_LABELS = Object.freeze({
  answer: "an answer",
  load: "machine load",
  conflict: "a conflict",
  external: "an external condition",
});

function causeLabel(cause, ctx) {
  const id = cause.id === null || cause.id === undefined ? "" : String(cause.id);
  if (cause.kind === "event" && cause.item && Object.hasOwn(EVENT_LABELS, cause.event)) {
    return [ref(cause.item, ctx), " ", t(EVENT_LABELS[cause.event])];
  }
  if ((cause.kind === "decision" || cause.kind === "pending") && id !== "" && cause.question) {
    const label = cause.kind === "decision" ? t("Decision {id}", { id }) : t("Pending {id}", { id });
    return messageWithSlot("{label}: {value}", { label }, "value", markup(cause.questionHtml, cause.question));
  }
  if (cause.kind === "wait" && id !== "" && cause.wait_kind) {
    const kind = Object.hasOwn(WAIT_KIND_LABELS, cause.wait_kind) ? t(WAIT_KIND_LABELS[cause.wait_kind]) : cause.wait_kind;
    const value = cause.reason ? [`${kind}${t(", ")}`, markup(cause.reasonHtml, cause.reason)] : [kind];
    return messageWithSlot("{label}: {value}", { label: t("Wait {id}", { id }) }, "value", value);
  }
  return [cause.text || [cause.kind, id].filter(Boolean).join(" ") || t("Cause")];
}

// Joins neighbouring strings so each run of text is one text node.
function mergeText(nodes) {
  const merged = [];
  for (const node of nodes) {
    if (typeof node === "string" && typeof merged[merged.length - 1] === "string") {
      merged[merged.length - 1] += node;
    } else if (node !== "") {
      merged.push(node);
    }
  }
  return merged;
}

// Joins the text nodes that sit side by side, so a run of text stays one node.
function joined(node) {
  node.normalize();
  return node;
}

function causesNodes(causes, ctx) {
  const nodes = [];
  causes.forEach((cause, index) => {
    if (index > 0) {
      nodes.push(t("; "));
    }
    const label = causeLabel(cause, ctx);
    nodes.push(...(cause.deleted ? messageWithSlot("{cause} (deleted)", {}, "cause", label) : label));
  });
  return mergeText(nodes);
}

function beforeValue(value) {
  if (typeof value === "string") {
    return value;
  }
  if (Array.isArray(value)) {
    return value.map((item) => (typeof item === "string" ? item : JSON.stringify(item))).join(t(", "));
  }
  return value === null || value === undefined ? "" : JSON.stringify(value);
}

function durationText(ms) {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) {
    return "";
  }
  return ms < 1000 ? t("{n}ms", { n: Math.round(ms) }) : dur(ms / 1000);
}

function tokenClasses(tokens) {
  return [
    { text: `${t("Input")} ${num(tokens.input)}`, keep: true },
    { text: `${t("Output")} ${num(tokens.output)}`, keep: true },
    { text: `${t("Cache read")} ${num(tokens.cacheRead)}`, keep: true },
    { text: `${t("Cache creation")} ${num(tokens.cacheCreation)}`, keep: true },
  ];
}

// Facts separated by middle dots; a fact marked keep does not break across
// lines.
function factLine(facts, className) {
  const children = [];
  facts.forEach((fact, index) => {
    if (index > 0) {
      children.push(t(" · "));
    }
    children.push(fact.keep ? h("span", { class: "rp-fact" }, fact.text) : fact.text);
  });
  return h("p", { class: className || null }, children);
}

// ---- entries ------------------------------------------------------------------

function textLine(value, className) {
  return value ? h("p", { class: className ? `rp-text ${className}` : "rp-text" }, raw(value)) : null;
}

// A recorded text as the rendered HTML the interface gave, or as plain text
// when it gave none. Block text sits in a div, inline and flat text in a p.
function richLine(value, html, kind, className) {
  if (!value) {
    return null;
  }
  const classes = [className ? `rp-text ${className}` : "rp-text", `rich-${kind}`].join(" ");
  return h(kind === "block" ? "div" : "p", { class: classes }, markup(html, value));
}

function mutedLine(key) {
  return h("p", { class: "rp-text muted" }, t(key));
}

// Chinese labels end in a full-width colon, which takes no space after it.
function labelled(key, value, html) {
  if (!value) {
    return null;
  }
  return h(
    "p",
    { class: "rp-text rp-reason" },
    h("span", { class: "muted" }, t(key)),
    locale() === "zh" ? null : " ",
    h("span", { class: "rich-flat" }, markup(html, value)),
  );
}

function itemNode(item, ctx) {
  if (!item) {
    return null;
  }
  if (item.kind === "work-item") {
    return h("span", { class: "rp-item" }, h("span", { class: "muted" }, t("work item")), h("span", { class: "rp-item-title" }, raw(item.title || String(item.id))));
  }
  return h(
    "span",
    { class: "rp-item" },
    ref(item, ctx),
    h("span", { class: "rp-item-title", title: item.title || "" }, raw(item.title || issueLabel(item, ctx))),
  );
}

// The corrections of a decision behind a toggle of their own; fold is {open,
// id}, the toggle's state and the id of the list it controls.
function correctionsNode(decision, fold) {
  if (decision.corrections.length === 0 || !fold) {
    return null;
  }
  const count = decision.corrections.length;
  const toggle = h(
    "button",
    { type: "button", class: "link rp-corrections-toggle", "aria-expanded": String(fold.open), "aria-controls": fold.id },
    icon("chevron"),
    tn(count, "{n} correction", "{n} corrections"),
  );
  const list = h(
    "ul",
    { class: "rp-corrections muted", id: fold.id, hidden: !fold.open },
    decision.corrections.map((correction) => {
      const params = { time: absTime(correction.at), name: sessionName(correction.by) };
      const keys = Object.keys(correction.before);
      const fields = BEFORE_FIELDS.filter(([key]) => keys.includes(key));
      for (const key of keys) {
        if (!BEFORE_FIELDS.some(([known]) => known === key)) {
          fields.push([key, ""]);
        }
      }
      return h(
        "li",
        null,
        h(
          "span",
          { class: "rich-inline" },
          correction.why
            ? messageWithSlot("Corrected {time} by {name}: {why}", params, "why", markup(correction.whyHtml, correction.why))
            : t("Corrected {time} by {name}", params),
        ),
        fields.map(([key, label]) =>
          h("span", null, t("{field} before: {value}", { field: label ? t(label) : key, value: beforeValue(correction.before[key]) })),
        ),
      );
    }),
  );
  return h("div", { class: "rp-fold" }, toggle, list);
}

function correctedTag(decision) {
  const latest = decision.corrections[decision.corrections.length - 1];
  if (!latest) {
    return null;
  }
  const node = tag(t("Corrected"), "warn");
  node.setAttribute("title", t("Corrected {time}", { time: absTime(latest.at) }));
  return node;
}

function entryContent(entry, ctx, fold) {
  const who = h("strong", null, raw(sessionName(entry.who)));
  if (entry.kind === "event") {
    return [
      h("div", { class: "rp-entry-head" }, who, pill(EVENT_LABELS[entry.event] || entry.event), entry.backfilled ? tag(t("backfilled"), "warn") : null, itemNode(entry.item, ctx)),
      richLine(entry.reason, entry.reasonHtml, "block", "rp-reason") || mutedLine("No reason recorded"),
      joined(h("p", { class: "rp-cause muted" }, entry.causes.length ? messageWithSlot("Cause: {causes}", {}, "causes", causesNodes(entry.causes, ctx)) : t("No registered cause"))),
    ];
  }
  if (entry.kind === "wait") {
    return [
      h("div", { class: "rp-entry-head" }, who, tag(t(entry.part === "start" ? "Wait started" : "Wait ended"), "info", "wait"), itemNode(entry.item, ctx)),
      h("p", { class: "rp-text" }, waitPhrase(entry.wait, ctx)),
      richLine(entry.reason, entry.reasonHtml, "inline", "rp-reason"),
    ];
  }
  if (entry.kind === "pending") {
    const raised = entry.part === "raise";
    return [
      h("div", { class: "rp-entry-head" }, who, raised ? tag(t("Needs the user"), "critical", "stop") : tag(t("Resolved"), "good", "check"), itemNode(entry.item, ctx)),
      richLine(entry.text, entry.textHtml, raised ? "inline" : "block") || mutedLine("No text recorded"),
    ];
  }
  if (entry.kind === "decision") {
    const decision = entry.decision;
    const line = decision.question || decision.choice
      ? joined(h(
        "p",
        { class: "rp-text rich-inline" },
        markup(decision.questionHtml, decision.question),
        decision.question && decision.choice ? ": " : null,
        decision.choice ? h("span", { class: "rich-flat" }, markup(decision.choiceHtml, decision.choice)) : null,
      ))
      : null;
    return [
      h(
        "div",
        { class: "rp-entry-head" },
        who,
        tag(t(entry.user ? "User decision" : "Agent decision"), entry.user ? "user" : "info", entry.user ? "user" : "bot"),
        correctedTag(decision),
        itemNode(entry.item, ctx),
      ),
      line,
      labelled("Reason:", decision.reason, decision.reasonHtml),
      correctionsNode(decision, fold),
    ];
  }
  const anomalies = entry.anomalies;
  const many = anomalies.length > 1;
  const label = t(ANOMALY_LABELS[entry.part] || "Anomaly raised");
  const raised = entry.part === "raised";
  const recipients = entry.recipients.map(sessionName).join(t(", "));
  return [
    h(
      "div",
      { class: "rp-entry-head" },
      h("span", { class: "muted" }, t("for")),
      h("strong", null, recipients ? raw(recipients) : t("nobody")),
      tag(many ? `${label} ×${anomalies.length}` : label, raised ? "warn" : "info", raised ? "alert" : null),
      h("span", { class: "rp-item-title" }, anomalySummary(anomalies)),
    ),
    labelled("Reason:", entry.reason, entry.reasonHtml),
    many
      ? h("ul", { class: "rp-members" }, anomalies.map((anomaly) => h("li", null, raw(anomaly.text) || anomalyKindName(anomaly.kind))))
      : textLine(anomalies[0].text),
  ];
}

// ---- telemetry records ----------------------------------------------------------

function recordName(record) {
  if (record.type === "model") {
    return record.model || t("unknown model");
  }
  return record.tool || t("unknown tool");
}

// A row of pairTelemetry: a failed model request reads its status code and
// error from its own record, or else from the last api_error paired with it.
function recordResult(record) {
  if (record.type === "model") {
    if (!record.failed) {
      return t("ok");
    }
    const paired = record.errors.length ? record.errors[record.errors.length - 1] : null;
    const statusCode = record.statusCode ?? (paired ? paired.statusCode : null);
    const error = record.error || (paired ? paired.error : "");
    const parts = [];
    if (statusCode !== null) {
      parts.push(t("status {code}", { code: statusCode }));
    }
    if (error) {
      parts.push(error);
    }
    return parts.join(t(" · ")) || t("failed");
  }
  if (record.failed) {
    return record.errorType || t("failed");
  }
  return t(record.success === true ? "ok" : "unknown");
}

function errorLine(error) {
  return h("p", { class: "rp-record-error" }, t("Error: {error}", { error }));
}

// The details of a row of pairTelemetry: a model request's token classes,
// attempt and status, then the status code, attempt and error of each
// api_error paired with it.
function recordDetail(record) {
  const facts = [];
  if (record.type === "model") {
    if (record.tokens.present) {
      facts.push(...tokenClasses(record.tokens));
    } else if (record.tokens.total > 0) {
      facts.push({ text: `${t("Tokens")} ${num(record.tokens.total)}`, keep: true });
    }
    if (record.attempt !== null) {
      facts.push({ text: t("Attempt {n}", { n: num(record.attempt) }), keep: true });
    }
    if (record.requestStatus) {
      facts.push({ text: t("Request status: {status}", { status: record.requestStatus }) });
    }
  } else if (record.errorType) {
    facts.push({ text: t("Error type: {type}", { type: record.errorType }) });
  }
  const lines = [];
  if (facts.length) {
    lines.push(factLine(facts));
  }
  if (record.error) {
    lines.push(errorLine(record.error));
  }
  for (const paired of record.errors) {
    const errorFacts = [];
    if (paired.statusCode !== null) {
      errorFacts.push({ text: t("Status code: {code}", { code: paired.statusCode }), keep: true });
    }
    if (paired.attempt !== null) {
      errorFacts.push({ text: t("Attempt {n}", { n: num(paired.attempt) }), keep: true });
    }
    if (errorFacts.length) {
      lines.push(factLine(errorFacts));
    }
    if (paired.error) {
      lines.push(errorLine(paired.error));
    }
  }
  return lines;
}

function recordKey(record) {
  return record.id === null || record.id === undefined ? `#${record.index}` : String(record.id);
}

function tile(label, value, note, tone) {
  return h(
    "div",
    { class: "kpi", data: tone ? { tone } : null },
    h("span", { class: "kpi-label" }, label),
    h("span", { class: "kpi-value" }, value),
    h("span", { class: "kpi-note muted" }, note),
  );
}

function failedNote(count) {
  return count ? t("{n} failed", { n: num(count) }) : t("none failed");
}

function toolRow(name, title, count, failed, fill) {
  return h(
    "div",
    { class: "meter-row", data: fill === null ? { rest: "true" } : null },
    h("span", { class: "rp-tool-name", title }, name),
    h("span", { class: "bar", "aria-hidden": "true", vars: fill === null ? null : { "--fill": fill } }),
    h("span", { class: "num" }, num(count)),
    h("span", { class: "num muted" }, failed ? t("{n} failed", { n: num(failed) }) : ""),
  );
}

// The most called tools one row each and the rest in one row, so that the
// counts add up to the tool calls of the summary. byTool is ordered by count
// and then by name.
function toolRows(byTool, peak) {
  const rows = byTool.slice(0, TOOL_ROWS).map((entry) => {
    const name = entry.tool || t("unknown tool");
    return toolRow(name, name, entry.count, entry.failed, `${((entry.count / peak) * 100).toFixed(1)}%`);
  });
  const rest = byTool.slice(TOOL_ROWS);
  if (rest.length) {
    const calls = rest.reduce((sum, entry) => sum + entry.count, 0);
    const failed = rest.reduce((sum, entry) => sum + entry.failed, 0);
    const names = rest.map((entry) => entry.tool || t("unknown tool")).join(t(", "));
    rows.push(toolRow(tn(rest.length, "{n} other tool", "{n} other tools"), names, calls, failed, null));
  }
  return rows;
}

// ---- the region -------------------------------------------------------------------

let instances = 0;

/**
 * Builds the log and telemetry details of model (a buildReplay result) in
 * root, which it owns until destroy. options: ui (a Map that keeps the
 * region's view state across a re-creation for a language switch; the page
 * clears it when it reads a new replay; the log's keys begin "log:"), ctx
 * (the issue label context for shared/ui.js: {single: true, project}),
 * actions (the page's action set), time, pinned (the session chosen, "" for
 * all) and fetchTelemetry(query, after, {signal}), which reads one page of
 * telemetry details for {session, from, to} as model.js's fetchTelemetry does
 * and stops when signal aborts. Returns
 * {setTime(time), entryTimes(), showTelemetry(session, start, end),
 * showDay(session, day), pinSession(name), destroy()}: setTime lists the
 * entries up to time; entryTimes returns the display times, ascending, of the
 * entries the log lists under its current filters (the page steps to the
 * previous and next of them); showTelemetry shows the model requests and tool
 * calls of a session between two times; showDay shows the summary of a lane
 * day past retention ({day, start, end, summary}); pinSession sets the
 * session filter; destroy keeps what has to survive a re-creation in
 * options.ui, drops telemetry replies still to come and removes listeners.
 */
export function createLog(root, model, options) {
  const opts = options && typeof options === "object" ? options : {};
  const ui = opts.ui instanceof Map ? opts.ui : new Map();
  const ctx = opts.ctx || { single: true };
  const actions = opts.actions || {};
  const fetchTelemetry = typeof opts.fetchTelemetry === "function" ? opts.fetchTelemetry : null;
  const instance = (instances += 1);
  const storedKinds = ui.get(UI_KINDS);
  let open = ui.get(UI_OPEN);
  if (!(open instanceof Set)) {
    open = new Set();
    ui.set(UI_OPEN, open);
  }
  let corrected = ui.get(UI_CORRECTIONS);
  if (!(corrected instanceof Set)) {
    corrected = new Set();
    ui.set(UI_CORRECTIONS, corrected);
  }
  let folds = 0;
  const state = {
    tab: ui.get(UI_TAB) === "telemetry" ? "telemetry" : "log",
    session: typeof opts.pinned === "string" ? opts.pinned : "",
    kinds: new Set(Array.isArray(storedKinds) ? storedKinds : KINDS.map((kind) => kind.key)),
    limit: Number.isFinite(ui.get(UI_LIMIT)) ? ui.get(UI_LIMIT) : PAGE,
    time: Number.isFinite(opts.time) ? opts.time : model.from,
    filtered: [],
    times: [],
    counts: {},
    index: 0,
    shownFirst: 0,
    shownIndex: 0,
    details: ui.get(UI_DETAILS) || null,
  };
  let destroyed = false;
  let sequence = 0;
  const nodes = new Map();
  const entryOf = new WeakMap();

  // ---- frame --------------------------------------------------------------------

  const tabLog = h("button", { type: "button", role: "tab", class: "rp-tab", id: TAB_LOG, "aria-controls": PANEL_LOG }, t("Log"));
  const tabTelemetry = h("button", { type: "button", role: "tab", class: "rp-tab", id: TAB_TELEMETRY, "aria-controls": PANEL_TELEMETRY }, t("Telemetry"));
  const tabs = h("div", { class: "rp-tabs", role: "tablist", "aria-label": t("Log and telemetry") }, tabLog, tabTelemetry);

  const sessions = model.sessions.map((lane) => lane.name);
  if (state.session !== "" && !sessions.includes(state.session)) {
    sessions.push(state.session);
  }
  const select = h(
    "select",
    { class: "rp-select", "aria-label": t("Only this session") },
    h("option", { value: "" }, t("All sessions")),
    sessions.map((name) => h("option", { value: name }, name)),
  );
  select.value = state.session;
  const count = h("span", { class: "muted rp-log-count" });
  const chips = KINDS.map((kind) => {
    const counter = h("span", { class: "count" });
    const chip = h("button", { type: "button", class: "seg rp-chip", data: { kind: kind.key } }, t(kind.label), counter);
    return { kind, chip, counter };
  });
  const entriesNode = h("div", { class: "rp-entries" });
  const earlier = h("button", { type: "button", class: "link rp-earlier", hidden: true }, t("Show earlier entries"));
  const logPanel = h(
    "div",
    { class: "rp-panel", id: PANEL_LOG, role: "tabpanel", "aria-labelledby": TAB_LOG },
    h("div", { class: "rp-filters" }, select, count),
    h("div", { class: "rp-chips", role: "group", "aria-label": t("Kinds of entry") }, chips.map((entry) => entry.chip)),
    entriesNode,
    earlier,
  );
  const telemetryPanel = h("div", { class: "rp-panel", id: PANEL_TELEMETRY, role: "tabpanel", "aria-labelledby": TAB_TELEMETRY, tabindex: "0" });
  const live = h("p", { class: "rp-live", role: "status" });
  root.replaceChildren(tabs, logPanel, telemetryPanel, live);

  function renderTabs() {
    for (const [tab, key] of [[tabLog, "log"], [tabTelemetry, "telemetry"]]) {
      const selected = state.tab === key;
      tab.setAttribute("aria-selected", String(selected));
      tab.setAttribute("tabindex", selected ? "0" : "-1");
    }
    logPanel.hidden = state.tab !== "log";
    telemetryPanel.hidden = state.tab !== "telemetry";
  }

  function selectTab(key, focus) {
    state.tab = key;
    ui.set(UI_TAB, key);
    renderTabs();
    if (focus) {
      (key === "log" ? tabLog : tabTelemetry).focus();
    }
  }

  // ---- the log ----------------------------------------------------------------------

  function upper(time) {
    let low = 0;
    let high = state.times.length;
    while (low < high) {
      const mid = (low + high) >> 1;
      if (state.times[mid] <= time) {
        low = mid + 1;
      } else {
        high = mid;
      }
    }
    return low;
  }

  function entryNode(entry) {
    const fold = entry.kind === "decision" ? { open: corrected.has(entry.key), id: `rp-corrections-${instance}-${(folds += 1)}` } : null;
    const node = h(
      "article",
      { class: "rp-entry", data: { kind: entry.kind, key: entry.key, open: String(open.has(entry.key)) } },
      h("button", { type: "button", class: "rp-entry-time", title: t("{time}: move the playhead here", { time: absTime(entry.at) }) }, clock(entry.at, model.multiDay)),
      h("div", { class: "rp-entry-body" }, entryContent(entry, ctx, fold)),
    );
    entryOf.set(node, entry);
    nodes.set(entry.key, node);
    return node;
  }

  function dropNode(index) {
    const key = state.filtered[index].key;
    const node = nodes.get(key);
    if (node) {
      node.remove();
      nodes.delete(key);
    }
  }

  function renderCount() {
    count.textContent = t("{n} of {total} so far", { n: num(state.index), total: num(state.filtered.length) });
  }

  // Shows entries [first, index) of the filtered list, newest on top. Entries
  // that stay must keep their nodes, or focus is lost when the playhead moves.
  function renderWindow(redraw) {
    const index = state.index;
    const first = Math.max(0, index - state.limit);
    const from = state.shownFirst;
    const to = state.shownIndex;
    if (index === first) {
      nodes.clear();
      entriesNode.replaceChildren(
        h("p", { class: "empty" }, t(state.filtered.length ? "Nothing has happened yet at this point. Play, or move the playhead." : "Nothing in this range matches the filters.")),
      );
    } else if (redraw || to === from || first >= to || index <= from) {
      nodes.clear();
      const list = [];
      for (let i = index - 1; i >= first; i -= 1) {
        list.push(entryNode(state.filtered[i]));
      }
      entriesNode.replaceChildren(...list);
    } else {
      for (let i = to - 1; i >= index; i -= 1) {
        dropNode(i);
      }
      for (let i = from; i < first; i += 1) {
        dropNode(i);
      }
      for (let i = to; i < index; i += 1) {
        entriesNode.prepend(entryNode(state.filtered[i]));
      }
      for (let i = from - 1; i >= first; i -= 1) {
        entriesNode.append(entryNode(state.filtered[i]));
      }
    }
    state.shownFirst = first;
    state.shownIndex = index;
    earlier.hidden = first === 0;
    renderCount();
  }

  function renderChips() {
    for (const { kind, chip, counter } of chips) {
      chip.setAttribute("aria-pressed", String(state.kinds.has(kind.key)));
      counter.textContent = String(state.counts[kind.key] || 0);
    }
  }

  function refilter(keepLimit) {
    const allowed = new Set();
    for (const kind of KINDS) {
      if (state.kinds.has(kind.key)) {
        for (const name of kind.kinds) {
          allowed.add(name);
        }
      }
    }
    const counts = { event: 0, wait: 0, decision: 0, anomaly: 0 };
    const filtered = [];
    const times = [];
    for (const entry of model.entries) {
      if (state.session !== "" && !entry.sessions.includes(state.session)) {
        continue;
      }
      counts[KIND_OF[entry.kind]] += 1;
      if (allowed.has(entry.kind)) {
        filtered.push(entry);
        times.push(entry.at);
      }
    }
    state.filtered = filtered;
    state.times = times;
    state.counts = counts;
    if (!keepLimit) {
      state.limit = PAGE;
      ui.set(UI_LIMIT, PAGE);
    }
    state.index = upper(state.time);
    renderChips();
    renderWindow(true);
  }

  function setSession(name) {
    state.session = name;
    if (select.value !== name) {
      if (name !== "" && !Array.from(select.options).some((option) => option.value === name)) {
        select.append(h("option", { value: name }, name));
      }
      select.value = name;
    }
    refilter(false);
  }

  select.addEventListener("change", () => {
    setSession(select.value);
    if (typeof actions.pinSession === "function") {
      actions.pinSession(state.session);
    }
  });

  for (const { kind, chip } of chips) {
    chip.addEventListener("click", () => {
      if (state.kinds.has(kind.key)) {
        state.kinds.delete(kind.key);
      } else {
        state.kinds.add(kind.key);
      }
      ui.set(UI_KINDS, Array.from(state.kinds));
      refilter(false);
    });
  }

  earlier.addEventListener("click", () => {
    state.limit += PAGE;
    ui.set(UI_LIMIT, state.limit);
    renderWindow(false);
  });

  entriesNode.addEventListener("click", (event) => {
    const target = event.target instanceof Element ? event.target : null;
    const node = target ? target.closest(".rp-entry") : null;
    const entry = node ? entryOf.get(node) : null;
    if (!entry) {
      return;
    }
    if (target.closest(".rp-entry-time")) {
      if (typeof actions.seek === "function") {
        actions.seek(entry.at, { follow: true });
      }
      if (entry.item && entry.item.kind === "unit" && typeof actions.revealUnit === "function") {
        actions.revealUnit(String(entry.item.id));
      }
      return;
    }
    const toggle = target.closest(".rp-corrections-toggle");
    if (toggle) {
      const expanded = toggle.getAttribute("aria-expanded") !== "true";
      if (expanded) {
        corrected.add(entry.key);
      } else {
        corrected.delete(entry.key);
      }
      toggle.setAttribute("aria-expanded", String(expanded));
      const list = document.getElementById(toggle.getAttribute("aria-controls"));
      if (list) {
        list.hidden = !expanded;
      }
      return;
    }
    if (!target.closest(".rp-entry-body") || target.closest("a, button")) {
      return;
    }
    const selection = window.getSelection();
    if (selection && selection.toString() !== "") {
      return;
    }
    if (open.has(entry.key)) {
      open.delete(entry.key);
    } else {
      open.add(entry.key);
    }
    node.dataset.open = String(open.has(entry.key));
  });

  // ---- telemetry details ------------------------------------------------------------

  function rangeText(selection) {
    return `${clock(selection.start, model.multiDay)} – ${clock(selection.end, false)}`;
  }

  function recordsCountText(selection, shown, total) {
    const params = { n: num(shown), total: num(total) };
    return selection.next
      ? tn(total, "{n} of {total} record, more to load", "{n} of {total} records, more to load", params)
      : tn(total, "{n} of {total} record", "{n} of {total} records", params);
  }

  // The rows the details list under the failures filter of selection.
  function shownRows(selection, rows) {
    return selection.failuresOnly ? rows.filter((row) => row.failed) : rows;
  }

  function request(selection) {
    if (!fetchTelemetry) {
      return;
    }
    const query = { session: selection.session, from: new Date(selection.start).toISOString(), to: new Date(selection.end).toISOString() };
    const after = selection.records.length ? selection.next : null;
    const controller = new AbortController();
    selection.pending = true;
    selection.moreError = null;
    selection.inflight = {
      controller,
      owner: 0,
      reply: Promise.resolve().then(() => fetchTelemetry(query, after, { signal: controller.signal })),
    };
    receive(selection);
  }

  // Shows the reply of selection's read in flight, which this log may have
  // taken over from the one it replaces.
  function receive(selection) {
    const id = (sequence += 1);
    const inflight = selection.inflight;
    inflight.owner = instance;
    const settle = (page) => {
      if (destroyed || id !== sequence || state.details !== selection) {
        return;
      }
      selection.pending = false;
      selection.inflight = null;
      if (page && page.ok) {
        selection.records = selection.records.concat(page.records);
        selection.next = page.next;
        selection.loaded = true;
        selection.error = null;
      } else {
        // A later page that fails keeps the records already read.
        const failure = { detail: page && typeof page.detail === "string" ? page.detail : "" };
        if (selection.loaded) {
          selection.moreError = failure;
        } else {
          selection.error = failure;
        }
      }
      renderDetails();
      announce(selection);
    };
    inflight.reply.then(settle, () => settle(null));
  }

  function abortRead(selection) {
    if (selection && selection.inflight) {
      selection.inflight.controller.abort();
      selection.inflight = null;
    }
  }

  function failureText(failure) {
    return failure.detail || t("Cannot reach the service");
  }

  function firstReadFailure(selection) {
    return t("Telemetry details unavailable: {error}", { error: failureText(selection.error) });
  }

  function announce(selection) {
    if (selection.error) {
      live.textContent = firstReadFailure(selection);
      return;
    }
    if (selection.moreError) {
      live.textContent = failureText(selection.moreError);
      return;
    }
    const shown = shownRows(selection, pairTelemetry(selection.records)).length;
    live.textContent = tn(shown, "Telemetry of {session}, {range}: {n} record", "Telemetry of {session}, {range}: {n} records", {
      session: selection.session,
      range: rangeText(selection),
    });
  }

  function detailHead(session, when, title) {
    return h("div", { class: "rp-tele-head" }, h("strong", null, raw(session)), h("span", { class: "muted", title: title || null }, when));
  }

  function dayContent(selection) {
    const summary = selection.day.summary;
    const tokens = summary.tokens;
    const classes = tokens.input + tokens.output + tokens.cacheRead + tokens.cacheCreation > 0;
    return [
      detailHead(selection.session, selection.day.day),
      h("p", { class: "muted rp-tele-note" }, t("Raw telemetry of this day is past retention; only the day's totals are kept.")),
      h(
        "div",
        { class: "kpis kpis-compact rp-tele-kpis" },
        tile(t("Model requests"), num(summary.requests), failedNote(summary.errors), summary.errors ? "warn" : null),
        tile(t("Tool calls"), num(summary.toolCalls), failedNote(summary.toolFailures), summary.toolFailures ? "warn" : null),
        tile(t("Tokens"), compact(tokens.sum), t("for the whole day")),
      ),
      classes ? factLine(tokenClasses(tokens), "muted rp-day-tokens") : null,
    ];
  }

  // record is a row of pairTelemetry.
  function recordNode(record, selection) {
    const name = recordName(record);
    const result = recordResult(record);
    const cells = [
      h("span", { class: "muted", title: absTime(record.at) || null }, clock(record.at, false)),
      icon(record.type === "model" ? "bot" : "wait"),
      h("span", { class: "rp-record-name", title: name }, name),
      h("span", { class: "num muted" }, durationText(record.durationMs)),
      h("span", { class: "rp-record-result", title: record.failed ? result : null }, record.failed ? tag(result, "critical") : result),
    ];
    const data = { type: record.type, failed: String(record.failed) };
    const detail = recordDetail(record);
    if (detail.length === 0) {
      return h("li", { data }, h("div", { class: "rp-record" }, cells));
    }
    const key = recordKey(record);
    const expanded = selection.open.includes(key);
    const id = `rp-record-${instance}-${record.index}`;
    return h(
      "li",
      { data },
      h("button", { type: "button", class: "rp-record", "aria-expanded": String(expanded), "aria-controls": id, data: { record: key } }, cells),
      h("div", { class: "rp-record-detail", id, hidden: !expanded }, detail),
    );
  }

  function segmentContent(selection) {
    const head = detailHead(selection.session, rangeText(selection), `${absTime(selection.start)} – ${absTime(selection.end)}`);
    if (selection.error) {
      return [
        head,
        h("p", { class: "notice", data: { tone: "warn" } }, firstReadFailure(selection)),
        h("div", { class: "rp-tele-more-row" }, h("button", { type: "button", class: "link rp-tele-retry" }, t("Retry"))),
      ];
    }
    if (!selection.loaded) {
      return [head, h("p", { class: "empty rp-tele-loading" }, t("Loading…"))];
    }
    // Paired again over all records read so far, so a pair split over two
    // pages is one row.
    const rows = pairTelemetry(selection.records);
    const summary = summarizeTelemetry(selection.records);
    const peak = Math.max(1, ...summary.byTool.map((entry) => entry.count));
    const shown = shownRows(selection, rows);
    return [
      head,
      h(
        "div",
        { class: "kpis kpis-compact rp-tele-kpis" },
        tile(t("Model requests"), num(summary.models), failedNote(summary.modelFailures), summary.modelFailures ? "warn" : null),
        tile(t("Tool calls"), num(summary.tools), failedNote(summary.toolFailures), summary.toolFailures ? "warn" : null),
        tile(t("Tokens"), compact(summary.tokens), t(selection.next ? "in the records loaded" : "in this segment")),
      ),
      summary.byTool.length ? h("div", { class: "meter-list rp-tools" }, toolRows(summary.byTool, peak)) : null,
      h(
        "div",
        { class: "rp-filters" },
        h("button", { type: "button", class: "seg rp-chip rp-tele-failures", "aria-pressed": String(selection.failuresOnly) }, t("Failures only")),
        h("span", { class: "muted" }, recordsCountText(selection, shown.length, rows.length)),
      ),
      shown.length
        ? h("ol", { class: "rp-records" }, shown.map((record) => recordNode(record, selection)))
        : h("p", { class: "empty rp-tele-empty" }, t(selection.failuresOnly ? "No failures in the records loaded." : "No model requests or tool calls in this segment.")),
      selection.next
        ? h(
            "div",
            { class: "rp-tele-more-row" },
            h("button", { type: "button", class: "link rp-tele-more" }, t("Load more records")),
            selection.moreError ? h("span", { class: "rp-tele-more-failed" }, failureText(selection.moreError)) : null,
          )
        : null,
    ];
  }

  // A control that had focus gets it back after the redraw, or the panel
  // does when the control is gone.
  function renderDetails() {
    const active = document.activeElement;
    const focused = active instanceof Element && telemetryPanel.contains(active)
      ? ["rp-tele-failures", "rp-tele-more"].find((name) => active.classList.contains(name)) || "panel"
      : "";
    const selection = state.details;
    if (!selection) {
      telemetryPanel.replaceChildren(h("p", { class: "empty" }, t("Select an active segment on a session lane to list its model requests and tool calls.")));
    } else if (selection.kind === "day") {
      telemetryPanel.replaceChildren(...dayContent(selection).filter(Boolean));
    } else {
      telemetryPanel.replaceChildren(...segmentContent(selection).filter(Boolean));
    }
    if (focused !== "") {
      const target = focused === "panel" ? null : telemetryPanel.querySelector(`.${focused}`);
      (target || telemetryPanel).focus();
    }
  }

  function choose(selection) {
    abortRead(state.details);
    sequence += 1;
    state.details = selection;
    ui.set(UI_DETAILS, selection);
    selectTab("telemetry", false);
    telemetryPanel.scrollTop = 0;
    renderDetails();
  }

  telemetryPanel.addEventListener("click", (event) => {
    const target = event.target instanceof Element ? event.target : null;
    const selection = state.details;
    if (!target || !selection || selection.kind !== "segment") {
      return;
    }
    const row = target.closest("button.rp-record");
    if (row) {
      const key = row.dataset.record;
      const expanded = row.getAttribute("aria-expanded") !== "true";
      row.setAttribute("aria-expanded", String(expanded));
      const panel = document.getElementById(row.getAttribute("aria-controls"));
      if (panel) {
        panel.hidden = !expanded;
      }
      selection.open = expanded ? selection.open.concat(key) : selection.open.filter((value) => value !== key);
      return;
    }
    if (target.closest(".rp-tele-failures")) {
      selection.failuresOnly = !selection.failuresOnly;
      renderDetails();
      return;
    }
    if (target.closest(".rp-tele-retry") && selection.error && !selection.pending) {
      selection.error = null;
      request(selection);
      renderDetails();
      return;
    }
    if (target.closest(".rp-tele-more") && selection.next && !selection.pending) {
      const retry = selection.moreError !== null && selection.moreError !== undefined;
      request(selection);
      if (retry) {
        renderDetails();
      }
    }
  });

  tabs.addEventListener("click", (event) => {
    const target = event.target instanceof Element ? event.target.closest("[role=tab]") : null;
    if (target) {
      selectTab(target === tabTelemetry ? "telemetry" : "log", false);
    }
  });

  tabs.addEventListener("keydown", (event) => {
    if (event.altKey || event.ctrlKey || event.metaKey) {
      return;
    }
    const order = ["log", "telemetry"];
    const at = order.indexOf(state.tab);
    let next = "";
    if (event.key === "ArrowRight") {
      next = order[(at + 1) % order.length];
    } else if (event.key === "ArrowLeft") {
      next = order[(at + order.length - 1) % order.length];
    } else if (event.key === "Home") {
      next = order[0];
    } else if (event.key === "End") {
      next = order[order.length - 1];
    }
    if (next !== "") {
      event.preventDefault();
      selectTab(next, true);
    }
  });

  // ---- first draw ----------------------------------------------------------------------

  refilter(true);
  renderTabs();
  renderDetails();
  const scroll = ui.get(UI_SCROLL);
  if (scroll) {
    logPanel.scrollTop = scroll.log;
    telemetryPanel.scrollTop = scroll.telemetry;
  }
  if (state.details && state.details.kind === "segment" && state.details.pending) {
    if (state.details.inflight) {
      receive(state.details);
    } else {
      request(state.details);
    }
  }

  return {
    setTime(time) {
      if (!Number.isFinite(time)) {
        return;
      }
      state.time = time;
      const index = upper(time);
      if (index !== state.index) {
        state.index = index;
        renderWindow(false);
      }
    },
    entryTimes() {
      return state.times;
    },
    showTelemetry(session, start, end) {
      if (typeof session !== "string" || !Number.isFinite(start) || !Number.isFinite(end)) {
        return;
      }
      const selection = { kind: "segment", session, start, end, records: [], next: null, loaded: false, pending: false, error: null, failuresOnly: false, open: [] };
      choose(selection);
      request(selection);
    },
    showDay(session, day) {
      if (typeof session !== "string" || !day || typeof day !== "object" || !day.summary) {
        return;
      }
      choose({ kind: "day", session, day });
    },
    pinSession(name) {
      const value = typeof name === "string" ? name : "";
      if (value !== state.session) {
        setSession(value);
      }
    },
    destroy() {
      destroyed = true;
      // A log re-created at once with the same ui map, as for a language
      // switch, takes the read over; otherwise it is aborted.
      const selection = state.details;
      const inflight = selection && selection.inflight;
      if (inflight) {
        queueMicrotask(() => {
          if (inflight.owner === instance && selection.inflight === inflight) {
            abortRead(selection);
          }
        });
      }
      ui.set(UI_SCROLL, { log: logPanel.scrollTop, telemetry: telemetryPanel.scrollTop });
      root.replaceChildren();
      nodes.clear();
    },
  };
}
