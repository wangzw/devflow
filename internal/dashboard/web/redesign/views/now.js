// "Now": what needs the supervisor, and whether work is flowing.

import { locale, t, tc, tn } from "/shared/i18n.js";
import {
  STAGES,
  absTime,
  breakdownText,
  clockTime,
  disclosure,
  dur,
  empty,
  h,
  icon,
  issueHref,
  issueLabel,
  markup,
  num,
  pager,
  panel,
  parseTime,
  pill,
  progressBar,
  pullRef,
  raw,
  ref,
  since,
  statusText,
  tag,
  truncate,
} from "/shared/ui.js";
import { trainViewStatus } from "../trains-loader.js";
import { stableSignature } from "../patch.js";
import { anomalyKindName } from "../model.js";
import {
  displayContext,
  messageText,
  taskUnitRow,
  unitRow,
  unitTableHead,
  waitLine,
  waitLoadText,
} from "./units.js";

const NEEDS_OPEN = 3;
const NEEDS_PAGE = 10;
const FLIGHT_INITIAL = 15;
const FLIGHT_STEP = 25;
const TASKS_INITIAL = 6;
const TASKS_STEP = 10;
const QUEUE_INITIAL = 8;
const QUEUE_STEP = 20;
const LATER_INITIAL = 20;
const LATER_STEP = 20;
const SESSIONS_INITIAL = 6;
const SESSIONS_STEP = 12;
const SESSION_WAITS_LIMIT = 3;
const TRAIN_GROUPS_INITIAL = 3;
const TRAIN_GROUPS_STEP = 5;
const SEGMENT_HEAD_SINGLE = 3;
const SEGMENT_HEAD_MULTI = 1;
const SEGMENT_STEP = 10;
const LANDINGS_LIMIT = 5;
const TRAIN_TONE_RANK = { critical: 0, warn: 1, active: 2, idle: 3 };
const TRAIN_DETAIL_TONES = {
  paused: "warn",
  broken: "critical",
  failed: "critical",
  running: "active",
  idle: "idle",
  unknown: "warn",
};
// The segment states and phases the train module sends. Any other value is
// shown as sent and is never looked up in the message catalog.
const SEGMENT_STATES = new Set(["accepted", "checking", "passed", "failed"]);
const SEGMENT_PHASES = new Set(["queued", "checking", "failed", "waiting", "ready", "blocked"]);
const ANOMALY_GROUPS_SHOWN = 6;
const ACTIVITY_LIMIT = 12;
const QUEUED_WAIT_KINDS = ["load", "conflict", "external"];
const QUEUED_WAIT_KEYS = {
  load: "{n} waiting for machine load",
  conflict: "{n} waiting because of a conflict",
  external: "{n} waiting for an external condition",
};

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function objectList(value) {
  return Array.isArray(value) ? value.filter(isObject) : [];
}

function text(value) {
  if (typeof value === "string") {
    return value;
  }
  return value === null || value === undefined ? "" : String(value);
}

function htmlText(value) {
  return typeof value === "string" ? value : null;
}

function htmlList(value) {
  return Array.isArray(value) ? value.map(htmlText) : [];
}

function idText(value) {
  return value === null || value === undefined ? "" : String(value);
}

function countValue(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function itemKeyOf(entry) {
  const value = isObject(entry) ? entry : {};
  if (typeof value.key === "string" && value.key !== "") {
    return value.key;
  }
  const item = isObject(value.item) ? value.item : {};
  return `${text(value.project)}:${idText(item.id)}`;
}

function currentLocale(ctx) {
  return isObject(ctx) && typeof ctx.locale === "string" && ctx.locale !== ""
    ? ctx.locale
    : locale();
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

function pageState(ctx, key) {
  const value = Number(uiGet(ctx, `pager:${key}`, 0));
  return Number.isFinite(value) && value > 0 ? value : 0;
}

function pagerShown(ctx, key, total, initial) {
  const stored = pageState(ctx, key);
  return Math.min(total, Math.max(initial, stored));
}

function joinPhrase(parts) {
  return parts.join(t(" · "));
}

function durationText(seconds) {
  return typeof seconds === "number" && Number.isFinite(seconds)
    ? dur(seconds)
    : "—";
}

function appendMessageNode(parent, key, params, name, node) {
  const marker = "\u0000";
  const formatted = t(key, { ...(params || {}), [name]: marker });
  const parts = formatted.split(marker);
  if (parts.length < 2) {
    appendText(parent, formatted);
    if (node) {
      appendText(parent, " ");
      parent.appendChild(node);
    }
    return;
  }
  appendText(parent, parts[0]);
  if (node) {
    parent.appendChild(node);
  }
  appendText(parent, parts.slice(1).join(marker));
}

function compareText(left, right) {
  return left === right ? 0 : left < right ? -1 : 1;
}

function numberValue(value) {
  const parsed = Number(value);
  return Number.isFinite(parsed) ? parsed : 0;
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

function relativeText(value, now) {
  if (!Number.isFinite(value)) {
    return "—";
  }
  const reference = Number.isFinite(now) ? now : Date.now();
  return t("{d} ago", { d: dur((reference - value) / 1000) });
}

// ---- banner -----------------------------------------------------------------

function bannerSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const localeName = currentLocale(ctx);
  const attention = objectList(root.attention);
  const needs = objectList(root.needs);
  const ariaLabel = t("Attention");
  if (attention.length === 0) {
    const counts = isObject(root.stageCounts) ? root.stageCounts : {};
    const parts = [];
    const add = (key, message) => {
      const value = Number(counts[key]);
      if (Number.isFinite(value) && value > 0) {
        parts.push(t(message, { n: num(value) }));
      }
    };
    add("in-progress", "{n} in progress");
    add("in-review", "{n} in review");
    add("ready", "{n} ready to land");
    const noteText = parts.length > 0 ? joinPhrase(parts) : t("no unit is moving");
    let last = null;
    for (const entry of objectList(root.finishedUnits)) {
      if (isObject(entry.item) && entry.item.status === "Landed") {
        last = entry;
        break;
      }
    }
    const lastAt = last && Number.isFinite(last.at) ? last.at : null;
    return {
      locale: localeName,
      mode: "none",
      tone: "good",
      icon: "check",
      ariaLabel,
      title: t("Nothing needs you"),
      parts,
      noteText,
      last: last ? { at: lastAt, text: relativeText(lastAt, root.now) } : null,
    };
  }
  const critical = attention.some((item) => item.tone === "critical");
  return {
    locale: localeName,
    mode: "attention",
    tone: critical ? "critical" : "warn",
    icon: critical ? "stop" : "alert",
    ariaLabel,
    title: needs.length > 0 ? t("Waiting for you") : t("Worth a look"),
    items: attention.map((item, index) => {
      const key = text(item.key) || String(index);
      const target = isObject(item.target) ? item.target : {};
      const title = Array.isArray(item.title)
        ? item.title.map(messageText).filter((part) => part !== "").join(t(", "))
        : messageText(item.title);
      const targetView = text(target.view);
      const targetAnchor =
        target.anchor === null || target.anchor === undefined
          ? ""
          : String(target.anchor);
      return {
        key,
        tone: item.tone === "critical" ? "critical" : "warn",
        label: messageText(item.label),
        title,
        target: {
          view: targetView,
          anchor: targetAnchor,
        },
      };
    }),
  };
}

function buildBanner(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const section = h("section", {
    class: "banner now-block",
    data: { tone: snapshot.tone },
    "aria-label": snapshot.ariaLabel,
  });
  section.appendChild(icon(snapshot.icon));
  section.appendChild(h("strong", null, snapshot.title));
  if (snapshot.mode === "none") {
    const note = h("span", { class: "banner-note" }, snapshot.noteText);
    if (snapshot.last) {
      note.appendChild(h("span", null, tc("banner", ", "), t("last landing"), " "));
      note.appendChild(
        snapshot.last.at === null
          ? h("span", { class: "muted" }, "—")
          : since(snapshot.last.at, root.now),
      );
    }
    section.appendChild(note);
    return section;
  }
  const chips = h("span", { class: "banner-chips" });
  for (const item of snapshot.items) {
    chips.appendChild(
      h(
        "button",
        {
          type: "button",
          class: "chip",
          data: { tone: item.tone, key: `attention:${item.key}` },
          "data-focus-key": `attention:${item.key}`,
          title: item.title || null,
          onclick: () => {
            if (item.target.view !== "" && view && typeof view.navigate === "function") {
              view.navigate(item.target.view, item.target.anchor);
            }
          },
        },
        item.label,
      ),
    );
  }
  section.appendChild(chips);
  return section;
}

// ---- Needs you --------------------------------------------------------------

function needKey(pending) {
  const project = text(pending.project);
  const id = pending.id === null || pending.id === undefined ? "" : String(pending.id);
  return `need:${project}:${id}`;
}

function needKind(pending) {
  if (pending.kind === "decision") {
    return "Decision needed";
  }
  if (pending.kind === "blocker") {
    return "Resolution needed";
  }
  return "Pending item";
}

function pendingAt(pending) {
  return Number.isFinite(pending.atMs) ? pending.atMs : parseTime(pending.raised_at);
}

function waitingDuration(pending, now) {
  const at = pendingAt(pending);
  if (!Number.isFinite(at) || !Number.isFinite(now)) {
    return "—";
  }
  return dur((now - at) / 1000);
}

function needHead(pending, rctx) {
  const children = [tag(t(needKind(pending)), "critical", "stop")];
  const pendingId = idText(pending.id);
  if (pendingId !== "") {
    children.push(h("span", { class: "pending-id muted nowrap" }, t("Pending {id}", { id: pendingId })));
  }
  const project = text(pending.project);
  if (!rctx.single && project !== "") {
    children.push(h("span", { class: "project", title: project }, raw(project)));
  }
  const waiting = t("waiting {d}", { d: waitingDuration(pending, rctx.now) });
  const at = pendingAt(pending);
  if (Number.isFinite(at)) {
    children.push(
      h(
        "time",
        {
          class: "muted nowrap",
          datetime: new Date(at).toISOString(),
          title: absTime(at),
        },
        waiting,
      ),
    );
  } else {
    children.push(h("span", { class: "muted nowrap" }, waiting));
  }
  return h("div", { class: "need-head" }, children);
}

function needBody(pending, rctx, key) {
  const nodes = [];
  const context = text(pending.context);
  if (context !== "") {
    nodes.push(
      h("div", { class: "need-context rich-block" }, markup(pending.context_html, context)),
    );
  }
  const fields = [];
  const options = Array.isArray(pending.options) ? pending.options : [];
  const optionsHtml = htmlList(pending.options_html);
  if (options.length > 0) {
    fields.push(
      h(
        "div",
        null,
        h("dt", null, t("Options")),
        h("dd", null, h(
            "ol",
            null,
            options.map((option, index) =>
              h("li", { class: "rich-inline" }, markup(optionsHtml[index], option)),
            ),
          )),
      ),
    );
  }
  const recommendation = text(pending.recommendation);
  if (recommendation !== "") {
    fields.push(
      h(
        "div",
        { class: "need-recommend" },
        h("dt", null, t("Recommendation")),
        h("dd", { class: "rich-block" }, markup(pending.recommendation_html, recommendation)),
      ),
    );
  }
  const raisedChildren = [raw(pending.raised_by) || t("unknown")];
  if (isObject(pending.item)) {
    raisedChildren.push(
      t(" · "),
      t("blocks"),
      " ",
      addFocusKey(ref(pending.item, rctx), `need-blocks:${key}`),
      " ",
      raw(pending.item.title),
    );
  }
  fields.push(
    h(
      "div",
      null,
      h("dt", null, t("Raised by")),
      h("dd", null, raisedChildren),
    ),
  );
  nodes.push(h("dl", { class: "need-fields" }, fields));
  return nodes;
}

function needsSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const needs = objectList(root.needs);
  const rest = needs.slice(NEEDS_OPEN);
  const open = {};
  for (const pending of rest) {
    const key = needKey(pending);
    open[key] = Boolean(uiGet(view, key, false));
  }
  const stored = Number(uiGet(view, "pager:needs", 0));
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: needs.length,
    pager: Number.isFinite(stored) ? stored : 0,
    open,
    items: needs.map((pending) => {
      const rawAt = pendingAt(pending);
      const at = Number.isFinite(rawAt) ? rawAt : null;
      return {
        key: needKey(pending),
        kind: text(pending.kind),
        label: t(needKind(pending)),
        project: text(pending.project),
        question: text(pending.question),
        questionHtml: htmlText(pending.question_html),
        context: text(pending.context),
        contextHtml: htmlText(pending.context_html),
        options: Array.isArray(pending.options) ? pending.options.map(text) : [],
        optionsHtml: htmlList(pending.options_html),
        recommendation: text(pending.recommendation),
        recommendationHtml: htmlText(pending.recommendation_html),
        raisedBy: text(pending.raised_by),
        waiting: waitingDuration(pending, root.now),
        waitingTitle: at === null ? "" : absTime(at),
        raisedAt: at === null ? "" : new Date(at).toISOString(),
        item: isObject(pending.item)
          ? {
              kind: text(pending.item.kind),
              id: pending.item.id === undefined || pending.item.id === null ? null : pending.item.id,
              project: text(pending.item.project),
              issue: text(pending.item.issue),
              title: text(pending.item.title),
              status: text(pending.item.status),
            }
          : null,
      };
    }),
  };
}

function foldedNeed(ui, key, summary, body) {
  const node = disclosure(ui, key, summary, body, {
    class: "group-toggle",
    onToggle(open, target) {
      const liveToggle = target.querySelector("summary");
      if (liveToggle) {
        liveToggle.setAttribute("aria-expanded", String(open));
      }
    },
  });
  const bodyId = `need-body-${String(key).replace(/[^A-Za-z0-9_-]+/g, "-")}`;
  const bodyNode = node.querySelector(".disclosure-body");
  if (bodyNode) {
    bodyNode.id = bodyId;
  }
  const toggle = node.querySelector("summary");
  if (toggle) {
    toggle.setAttribute("aria-expanded", String(Boolean(node.open)));
    if (bodyNode) {
      toggle.setAttribute("aria-controls", bodyId);
    }
  }
  return node;
}

function buildNeeds(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const needs = objectList(root.needs);
  if (needs.length === 0) {
    return null;
  }
  const rctx = displayContext(root, view);
  const full = needs.slice(0, NEEDS_OPEN);
  const rest = needs.slice(NEEDS_OPEN);
  const body = [];
  for (const pending of full) {
    const key = needKey(pending);
    body.push(
      h(
        "article",
        { class: "need", "data-render-key": key, "data-focus-key": key },
        needHead(pending, rctx),
        h(
          "h3",
          { class: "need-question rich-inline" },
          markup(pending.question_html, pending.question) || t("Pending item"),
        ),
        needBody(pending, rctx, key),
      ),
    );
  }
  if (rest.length > 0) {
    const list = pager(
      view.ui,
      "needs",
      rest,
      (pending) => {
        const key = needKey(pending);
        return foldedNeed(
          view.ui,
          key,
          h(
            "span",
            { class: "need-summary" },
            needHead(pending, rctx),
            h(
              "span",
              { class: "need-line rich-inline", title: text(pending.question) },
              markup(pending.question_html, pending.question) || t("Pending item"),
            ),
          ),
          () =>
            h(
              "div",
              { class: "need need-folded" },
              h(
                "h3",
                { class: "need-question rich-inline" },
                markup(pending.question_html, pending.question) || t("Pending item"),
              ),
              needBody(pending, rctx, key),
            ),
        );
      },
      NEEDS_PAGE,
      NEEDS_PAGE,
    );
    list.setAttribute("data-render-key", "pager:needs");
    body.push(list);
  }
  const section = panel(
    t("Needs you"),
    {
      id: "needs",
      count: needs.length,
      class: "panel-needs now-block",
      aside: h(
        "span",
        { class: "muted" },
        t("Answer in any session and quote the pending ID; the session records your decision."),
      ),
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:needs");
  return section;
}

// ---- flow strip -------------------------------------------------------------

function oldestElapsed(units) {
  let oldest = -1;
  for (const unit of units) {
    if (Number.isFinite(unit.elapsed) && unit.elapsed > oldest) {
      oldest = unit.elapsed;
    }
  }
  return oldest;
}

function flowSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const units = objectList(root.units);
  const cells = [];
  for (const stage of STAGES) {
    if (stage.key === "done") {
      continue;
    }
    const stageUnits = units.filter((unit) => text(unit.stage) === stage.key);
    const warn = stageUnits.some((unit) => unit.warn === true || unit.long === true);
    let note;
    if (stage.key === "queued") {
      if (stageUnits.length === 0) {
        note = t("Nothing queued");
      } else {
        const ready = stageUnits.filter(
          (unit) => unit.ready === true && unit.queued !== true,
        ).length;
        const waiting = stageUnits.filter(
          (unit) => unit.ready !== true && unit.queued !== true,
        ).length;
        const waitCounts = new Map(QUEUED_WAIT_KINDS.map((kind) => [kind, 0]));
        for (const unit of stageUnits) {
          if (unit.queued !== true) {
            continue;
          }
          const kinds = new Set();
          for (const wait of Array.isArray(unit.waits) ? unit.waits : []) {
            if (!isObject(wait) || isObject(wait.work_item)) {
              continue;
            }
            const kind = text(wait.kind);
            if (waitCounts.has(kind)) {
              kinds.add(kind);
            }
          }
          for (const kind of kinds) {
            waitCounts.set(kind, waitCounts.get(kind) + 1);
          }
        }
        const decisions = stageUnits.filter(
          (unit) => Array.isArray(unit.pending) && unit.pending.length > 0,
        ).length;
        const parts = [
          t("{n} ready", { n: num(ready) }),
          t("{n} waiting on dependencies", { n: num(waiting) }),
        ];
        for (const kind of QUEUED_WAIT_KINDS) {
          const count = waitCounts.get(kind);
          if (count > 0) {
            parts.push(t(QUEUED_WAIT_KEYS[kind], { n: num(count) }));
          }
        }
        if (decisions > 0) {
          parts.push(t("{n} on a decision", { n: num(decisions) }));
        }
        note = joinPhrase(parts);
      }
    } else if (stage.key === "in-progress") {
      const returned = stageUnits.filter((unit) => unit.status === "Returned").length;
      const long = stageUnits.filter((unit) => unit.long === true).length;
      if (returned > 0 || long > 0) {
        const parts = [];
        if (returned > 0) {
          parts.push(t("{n} returned", { n: num(returned) }));
        }
        if (long > 0) {
          parts.push(t("{n} running long", { n: num(long) }));
        }
        note = joinPhrase(parts);
      } else if (stageUnits.length > 0) {
        note = t("longest {d}", { d: dur(oldestElapsed(stageUnits)) });
      } else {
        note = t("Nothing in progress");
      }
    } else if (stage.key === "in-review") {
      note = stageUnits.length > 0
        ? t("waiting up to {d}", { d: dur(oldestElapsed(stageUnits)) })
        : t("Nothing in review");
    } else {
      if (stageUnits.length === 0) {
        note = t("Nothing ready");
      } else {
        const by = (status) => stageUnits.filter((unit) => unit.status === status).length;
        const parts = [];
        if (by("Boarded") > 0) {
          parts.push(t("{n} on the train", { n: num(by("Boarded")) }));
        }
        if (by("Approved") > 0) {
          parts.push(t("{n} approved", { n: num(by("Approved")) }));
        }
        if (by("Unboarded") > 0) {
          parts.push(t("{n} unboarded", { n: num(by("Unboarded")) }));
        }
        note = parts.length > 0 ? joinPhrase(parts) : t("Nothing ready");
      }
    }
    cells.push({
      key: stage.key,
      label: t(stage.label),
      count: num(stageUnits.length),
      empty: stageUnits.length === 0,
      warn,
      note,
    });
  }
  const landed = isObject(root.landedCounts) ? root.landedCounts : {};
  const landedCount = (key) => (Number.isFinite(landed[key]) ? landed[key] : 0);
  cells.push({
    key: "done",
    label: t("Landed today"),
    count: num(landedCount("day")),
    empty: landedCount("day") === 0,
    warn: false,
    note: joinPhrase([
      tn(landedCount("hour"), "{n} unit in 1 hour", "{n} units in 1 hour"),
      tn(landedCount("eightHours"), "{n} unit in 8 hours", "{n} units in 8 hours"),
    ]),
  });
  return { locale: currentLocale(ctx), ariaLabel: t("Unit flow"), cells };
}

function buildFlow(snapshot, ctx) {
  const view = isObject(ctx) ? ctx : {};
  const section = h("section", {
    class: "flow now-block",
    "aria-label": snapshot.ariaLabel,
  });
  snapshot.cells.forEach((cell, index) => {
    if (index > 0) {
      section.appendChild(
        h("span", { class: "flow-arrow", "aria-hidden": "true" }),
      );
    }
    const key = `flow:${cell.key}`;
    const data = { stage: cell.key, key, empty: String(cell.empty) };
    if (cell.warn) {
      data.tone = "warn";
    }
    section.appendChild(
      h(
        "button",
        {
          type: "button",
          class: "flow-cell",
          data,
          "data-focus-key": key,
          onclick: () => {
            if (view && typeof view.navigate === "function") {
              view.navigate("work", "board");
            }
          },
        },
        h(
          "span",
          { class: "flow-label" },
          h("i", { class: "dot", "aria-hidden": "true" }),
          cell.label,
        ),
        h("span", { class: "flow-count" }, cell.count),
        h("span", { class: "flow-note" }, cell.warn ? icon("alert") : null, cell.note),
      ),
    );
  });
  return section;
}

// ---- unit helpers for In flight, Tasks and Up next --------------------------

function unitItemObject(unit) {
  return isObject(unit) && isObject(unit.item) ? unit.item : {};
}

function unitSigKey(unit) {
  const entry = isObject(unit) ? unit : {};
  if (typeof entry.key === "string" && entry.key !== "") {
    return entry.key;
  }
  const item = unitItemObject(entry);
  const id = item.id === null || item.id === undefined ? "" : String(item.id);
  return `${text(entry.project)}:${id}`;
}

function unitUiKey(unit) {
  return `unit:${unitSigKey(unit)}`;
}

function taskKeyOf(task) {
  const entry = isObject(task) ? task : {};
  const item = unitItemObject(entry);
  const id = item.id === null || item.id === undefined ? "" : String(item.id);
  return `task:${text(entry.project)}:${id}`;
}

function itemIdOf(item) {
  return isObject(item) ? numberValue(item.id) : 0;
}

function isTerminalStatus(status) {
  return status === "Landed" || status === "Completed" || status === "Withdrawn";
}

function isFinishedUnit(unit) {
  const entry = isObject(unit) ? unit : {};
  const status = text(entry.status) || text(unitItemObject(entry).status);
  return entry.stage === "done" || isTerminalStatus(status) || entry.finished === true;
}

function unitStageKey(unit) {
  const entry = isObject(unit) ? unit : {};
  const stage = text(entry.stage);
  if (stage !== "") {
    return stage === "withdrawn" ? "done" : stage;
  }
  const status = text(entry.status) || text(unitItemObject(entry).status);
  for (const candidate of STAGES) {
    if (candidate.statuses.includes(status)) {
      return candidate.key;
    }
  }
  return "other";
}

function progressKeyFor(unit) {
  const entry = isObject(unit) ? unit : {};
  const status = text(entry.status) || text(unitItemObject(entry).status);
  if (status === "Withdrawn") {
    return "withdrawn";
  }
  const stage = unitStageKey(entry);
  if (stage === "done" || stage === "ready" || stage === "in-review"
    || stage === "in-progress" || stage === "queued" || stage === "other") {
    return stage;
  }
  return "other";
}

function progressCountsFor(units) {
  const counts = {};
  for (const unit of units) {
    const key = progressKeyFor(unit);
    counts[key] = (counts[key] || 0) + 1;
  }
  return counts;
}

function itemSignature(item) {
  const entry = isObject(item) ? item : {};
  return {
    id: entry.id === null || entry.id === undefined ? "" : String(entry.id),
    kind: text(entry.kind),
    title: text(entry.title),
    issue: text(entry.issue),
    status: text(entry.status),
    project: text(entry.project),
  };
}

function blockSignature(block) {
  const entry = isObject(block) ? block : {};
  return {
    kind: text(entry.kind),
    text: text(entry.text),
    item: isObject(entry.item) ? itemSignature(entry.item) : null,
  };
}

function depSignature(dep) {
  const entry = isObject(dep) ? dep : {};
  const dependency = isObject(entry.unit) ? entry.unit : null;
  return {
    text: text(entry.text),
    until: text(entry.until),
    item: isObject(entry.item) ? itemSignature(entry.item) : null,
    unit: dependency
      ? { status: text(dependency.status), stage: text(dependency.stage) }
      : null,
  };
}

function taskRefSignature(task) {
  if (!isObject(task)) {
    return null;
  }
  const item = isObject(task.item) ? task.item : task;
  return {
    project: text(task.project),
    item: itemSignature(item),
  };
}

function waitSignature(wait, rctx) {
  const entry = isObject(wait) ? wait : {};
  const started = parseTime(entry.started_at);
  const reference = Number.isFinite(rctx.now) ? rctx.now : Date.now();
  const elapsed = Number.isFinite(started)
    ? dur((reference - started) / 1000)
    : t("time unknown");
  return {
    kind: text(entry.kind),
    waitedSession: text(entry.waited_session),
    waitedItem: isObject(entry.waited_item)
      ? itemSignature(entry.waited_item)
      : text(entry.waited_item),
    reason: text(entry.reason),
    registrationLoad: waitLoadText(entry),
    work: isObject(entry.work_item) ? itemSignature(entry.work_item) : null,
    elapsed,
  };
}

function finishedAt(unit) {
  const entry = isObject(unit) ? unit : {};
  if (Number.isFinite(entry.at)) {
    return entry.at;
  }
  const ended = parseTime(entry.ended_at);
  if (Number.isFinite(ended)) {
    return ended;
  }
  return parseTime(entry.status_at);
}

function unitDisplaySignature(unit, rctx, view, withOpen) {
  const entry = isObject(unit) ? unit : {};
  const item = unitItemObject(entry);
  const finished = isFinishedUnit(entry);
  const status = text(entry.status) || text(item.status);
  const blocked = Array.isArray(entry.blocked) ? entry.blocked.filter(isObject) : [];
  const deps = Array.isArray(entry.deps) ? entry.deps.filter(isObject) : [];
  const pending = Array.isArray(entry.pending) ? entry.pending.filter(isObject) : [];
  const waits = Array.isArray(entry.waits) ? entry.waits.filter(isObject) : [];
  const dependents = Array.isArray(entry.dependents)
    ? entry.dependents.filter(isObject)
    : [];
  const elapsedText = Number.isFinite(entry.elapsed) ? dur(entry.elapsed) : "—";
  const usualText = entry.usual ? dur(entry.usual) : "";
  const ratio = entry.usual && Number.isFinite(entry.elapsed)
    ? (entry.elapsed / entry.usual).toFixed(1)
    : "";
  const meterTitle = Number.isFinite(entry.elapsed)
    ? (entry.usual
      ? t("{elapsed} in this status, usually {usual} ({ratio}× usual)", {
          elapsed: elapsedText,
          usual: usualText,
          ratio,
        })
      : t("No usual duration: fewer than 5 records for this phase"))
    : "";
  const finishedStamp = finished ? finishedAt(entry) : null;
  const signature = {
    key: unitSigKey(entry),
    project: text(entry.project),
    item: itemSignature(item),
    status,
    stage: text(entry.stage),
    session: text(entry.session),
    role: text(entry.role),
    warn: Boolean(entry.warn),
    long: Boolean(entry.long),
    queued: Boolean(entry.queued),
    ready: Boolean(entry.ready),
    rank: numberValue(entry.rank),
    elapsed: elapsedText,
    usual: usualText,
    ratio,
    meterTitle,
    at: Number.isFinite(entry.at) ? absTime(entry.at) : "",
    usualDuration: entry.usual
      ? t("{d} (median of {n} records)", {
          d: usualText,
          n: num(numberValue(entry.usualCount)),
        })
      : (finished ? "" : t("No usual duration, fewer than 5 records")),
    blocked: blocked.map(blockSignature),
    deps: deps.map(depSignature),
    pending: pending.map(blockSignature),
    waits: waits.map((wait) => waitSignature(wait, rctx)),
    dependents: dependents.slice(0, 24).map((dependent) => ({
      item: isObject(dependent.item) ? itemSignature(dependent.item) : null,
      stage: text(dependent.stage),
    })),
    dependentCount: Array.isArray(entry.dependents) ? entry.dependents.length : 0,
    unblocks: numberValue(entry.unblocks),
    task: taskRefSignature(entry.task),
    finished,
    finishedText: finished && Number.isFinite(finishedStamp)
      ? t("{d} ago", { d: dur((rctx.now - finishedStamp) / 1000) })
      : (finished ? "—" : ""),
    finishedMeta: finished && Number.isFinite(finishedStamp)
      ? { iso: new Date(finishedStamp).toISOString(), title: absTime(finishedStamp) }
      : null,
  };
  if (withOpen) {
    signature.open = Boolean(uiGet(view, unitUiKey(entry), false));
  }
  return signature;
}

// ---- In flight --------------------------------------------------------------

function flightUnits(root) {
  const units = objectList(root.units).filter((unit) => {
    const stage = unitStageKey(unit);
    return stage !== "queued" && stage !== "done" && !isFinishedUnit(unit);
  });
  const stageIndex = (unit) => {
    const index = STAGES.findIndex((entry) => entry.key === unitStageKey(unit));
    return index === -1 ? -1 : index;
  };
  return units.sort((left, right) =>
    Number(Boolean(right.warn || right.long)) - Number(Boolean(left.warn || left.long))
    || stageIndex(right) - stageIndex(left)
    || numberValue(right.elapsed) - numberValue(left.elapsed));
}

function flightSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const units = flightUnits(root);
  const shown = pagerShown(view, "flight", units.length, FLIGHT_INITIAL);
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: units.length,
    pager: pageState(view, "flight"),
    showLink: units.length > FLIGHT_INITIAL,
    rows: units.slice(0, shown).map((unit) => unitDisplaySignature(unit, rctx, view, true)),
  };
}

function navButton(key, label, ctx, targetView, anchor) {
  return h(
    "button",
    {
      type: "button",
      class: "link",
      data: { key },
      "data-focus-key": key,
      onclick: (event) => {
        if (event && typeof event.preventDefault === "function") {
          event.preventDefault();
        }
        if (event && typeof event.stopPropagation === "function") {
          event.stopPropagation();
        }
        if (ctx && typeof ctx.navigate === "function") {
          ctx.navigate(targetView, anchor);
        }
      },
    },
    label,
  );
}

function wrapPager(ui, key, items, render, initial, step) {
  const node = pager(ui, key, items, render, initial, step);
  if (node && typeof node.setAttribute === "function") {
    node.setAttribute("data-render-key", `pager:${key}`);
  }
  return node;
}

function buildFlight(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const units = flightUnits(root);
  const aside = units.length > FLIGHT_INITIAL
    ? [
        h("span", { class: "muted" }, t("units that need a look come first")),
        navButton("flight:open-board", t("Board"), view, "work", "board"),
      ]
    : null;
  const body = units.length > 0
    ? h(
        "div",
        { class: "utable", "data-render-key": "flight-table" },
        unitTableHead("flight"),
        wrapPager(
          view.ui,
          "flight",
          units,
          (unit) => unitRow(unit, rctx, "flight"),
          FLIGHT_INITIAL,
          FLIGHT_STEP,
        ),
      )
    : empty(t("No unit is in progress, in review or ready to land."));
  const section = panel(
    t("In flight"),
    {
      id: "flight",
      count: units.length,
      class: "now-block",
      aside,
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:flight");
  return section;
}

// ---- Tasks ------------------------------------------------------------------

function sortTasks(tasks) {
  return tasks.slice().sort((left, right) =>
    compareText(text(left.project), text(right.project))
    || itemIdOf(left.item) - itemIdOf(right.item)
    || compareText(taskKeyOf(left), taskKeyOf(right)));
}

function sortRootUnits(units) {
  return units.slice().sort((left, right) =>
    compareText(text(left.project), text(right.project))
    || itemIdOf(left.item) - itemIdOf(right.item)
    || compareText(unitSigKey(left), unitSigKey(right)));
}

function mergeRootUnits(model) {
  const root = isObject(model) ? model : {};
  const active = objectList(root.rootUnits);
  const seen = new Set();
  const merged = [];
  for (const unit of active) {
    const key = unitSigKey(unit);
    if (!seen.has(key)) {
      seen.add(key);
      merged.push(unit);
    }
  }
  for (const entry of objectList(root.finishedUnits)) {
    if (entry.task !== null && entry.task !== undefined) {
      continue;
    }
    if (!isObject(entry.item)) {
      continue;
    }
    const key = unitSigKey(entry);
    if (!seen.has(key)) {
      seen.add(key);
      merged.push(entry);
    }
  }
  return sortRootUnits(merged);
}

function taskDisplay(task, rctx, view) {
  const entry = isObject(task) ? task : {};
  const item = unitItemObject(entry);
  const key = taskKeyOf(entry);
  const all = objectList(entry.all);
  const counts = isObject(entry.counts) ? entry.counts : {};
  const breakdown = breakdownText(counts);
  const landed = numberValue(entry.landed);
  const total = numberValue(entry.total);
  const landedText = `${num(landed)} / ${t("{n} landed", { n: num(total) })}`;
  const progressLabel = `${breakdown}${t("; ")}${t("{landed} of {total} landed", {
    landed: num(landed),
    total: num(total),
  })}`;
  const stepsLeft = numberValue(entry.stepsLeft);
  const stepsText = stepsLeft > 0
    ? tn(stepsLeft, "{n} dependency step to go", "{n} dependency steps to go")
    : "";
  const waits = Array.isArray(entry.waits) ? entry.waits.filter(isObject) : [];
  return {
    key,
    item,
    owner: text(entry.owner),
    all,
    counts,
    breakdown,
    landed,
    total,
    landedText,
    progressLabel,
    stepsLeft,
    stepsText,
    waits,
    open: Boolean(uiGet(view, key, false)),
  };
}

function rootDisplay(model, view) {
  const root = isObject(model) ? model : {};
  const rootUnits = objectList(root.rootUnits);
  const counts = progressCountsFor(rootUnits);
  const breakdown = breakdownText(counts);
  const openCount = rootUnits.length;
  return {
    key: "task:root",
    rootUnits,
    all: mergeRootUnits(root),
    counts,
    breakdown,
    openCount,
    openText: t("{n} open", { n: num(openCount) }),
    open: Boolean(uiGet(view, "task:root", false)),
  };
}

function taskRowSnapshot(display, rctx, view) {
  return {
    key: display.key,
    item: itemSignature(display.item),
    owner: display.owner,
    open: display.open,
    breakdown: display.breakdown,
    progressLabel: display.progressLabel,
    landedText: display.landedText,
    stepsLeft: display.stepsLeft,
    stepsText: display.stepsText,
    waits: display.waits.map((wait) => waitSignature(wait, rctx)),
    all: display.open
      ? display.all.map((unit) => unitDisplaySignature(unit, rctx, view, false))
      : [],
    allCount: display.all.length,
  };
}

function rootRowSnapshot(display, rctx, view) {
  return {
    key: display.key,
    open: display.open,
    openCount: display.openCount,
    openText: display.openText,
    breakdown: display.breakdown,
    all: display.open
      ? display.all.map((unit) => unitDisplaySignature(unit, rctx, view, false))
      : [],
    allCount: display.all.length,
  };
}

function tasksSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const tasks = sortTasks(objectList(root.tasks));
  const hasRoot = objectList(root.rootUnits).length > 0;
  const totalRows = tasks.length + (hasRoot ? 1 : 0);
  const shown = pagerShown(view, "tasks", totalRows, TASKS_INITIAL);
  const rows = [];
  for (let index = 0; index < shown; index += 1) {
    if (index < tasks.length) {
      rows.push(taskRowSnapshot(taskDisplay(tasks[index], rctx, view), rctx, view));
    } else {
      rows.push(rootRowSnapshot(rootDisplay(root, view), rctx, view));
    }
  }
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: tasks.length,
    totalRows,
    pager: pageState(view, "tasks"),
    aside: t("Open plan"),
    rows,
  };
}

function taskUnitNodes(units, rctx) {
  if (units.length === 0) {
    return [empty(t("No units"))];
  }
  return units.map((unit) => taskUnitRow(unit, rctx));
}

function appendTaskUnitRows(container, units, rctx) {
  for (const node of taskUnitNodes(units, rctx)) {
    container.appendChild(node);
  }
}

function flipTask(event, key, ctx, unitsFn, rctx) {
  const current =
    event && event.currentTarget && event.currentTarget.nodeType === 1
      ? event.currentTarget
      : null;
  const host =
    current && typeof current.closest === "function"
      ? current.closest(".task")
      : null;
  const toggleNode = host ? host.querySelector(".task-head .row-toggle") : null;
  const bodyNode = host ? host.querySelector(".task-body") : null;
  const domOpen = Boolean(toggleNode && toggleNode.getAttribute("aria-expanded") === "true");
  const currentOpen = Boolean(uiGet(ctx, key, domOpen));
  const next = !currentOpen;
  uiSet(ctx, key, next);
  if (toggleNode) {
    toggleNode.setAttribute("aria-expanded", String(next));
  }
  if (bodyNode) {
    bodyNode.hidden = !next;
    if (next && !bodyNode.firstChild) {
      appendTaskUnitRows(bodyNode, unitsFn(), rctx);
    }
  }
}

function taskHeadClick(event, key, ctx, unitsFn, rctx) {
  const target = event && event.target;
  if (
    target
    && typeof target.closest === "function"
    && target.closest("a, button")
  ) {
    return;
  }
  flipTask(event, key, ctx, unitsFn, rctx);
}

function taskToggle(key, ctx, unitsFn, rctx, label) {
  return h(
    "button",
    {
      type: "button",
      class: "row-toggle",
      "aria-expanded": "false",
      "aria-controls": "",
      "aria-label": label,
      "data-key": key,
      "data-focus-key": key,
      "data-state-key": key,
      onclick: (event) => flipTask(event, key, ctx, unitsFn, rctx),
    },
    icon("chevron"),
  );
}

function taskBody(key, units, open, rctx) {
  return h(
    "div",
    {
      class: "task-body",
      id: `task-body-${String(key).replace(/[^A-Za-z0-9_-]+/g, "-")}`,
      hidden: open ? null : true,
      "data-render-key": `task-body:${key}`,
    },
    open ? taskUnitNodes(units, rctx) : null,
  );
}

function buildTaskRow(task, ctx, rctx) {
  const display = taskDisplay(task, rctx, ctx);
  const key = display.key;
  const item = display.item;
  const unitsFn = () => display.all;
  const bodyNode = taskBody(key, display.all, display.open, rctx);
  const toggle = taskToggle(
    key,
    ctx,
    unitsFn,
    rctx,
    t("Details for {issue}", { issue: issueLabel(item, rctx) }),
  );
  toggle.setAttribute("aria-expanded", String(display.open));
  toggle.setAttribute("aria-controls", bodyNode.id);
  const title = text(item.title);
  const head = h(
    "div",
    {
      class: "task-head",
      onclick: (event) => taskHeadClick(event, key, ctx, unitsFn, rctx),
    },
    toggle,
    h("span", { class: "task-ref" }, addFocusKey(ref(item, rctx), `task-issue:${key}`)),
    h("span", { class: "task-title", title }, raw(title) || t("Untitled task")),
    h(
      "span",
      { class: "task-owner muted nowrap" },
      display.owner !== ""
        ? t("owner {name}", { name: display.owner })
        : t("no owner"),
    ),
  );
  const bar = progressBar(display.counts, display.all.length, display.progressLabel);
  bar.setAttribute("title", display.progressLabel);
  const progress = h(
    "div",
    { class: "task-progress" },
    bar,
    h(
      "span",
      { class: "task-landed nowrap" },
      h("strong", null, num(display.landed)),
      " / ",
      t("{n} landed", { n: num(display.total) }),
    ),
  );
  const foot = h(
    "div",
    { class: "task-foot" },
    h("span", { class: "task-breakdown muted" }, display.breakdown),
    display.stepsText !== ""
      ? h(
          "span",
          {
            class: "muted nowrap task-steps",
            title: t("Longest chain of unmet dependencies behind the units that are moving now"),
          },
          display.stepsText,
        )
      : null,
  );
  const waits = display.waits.length > 0
    ? h("div", { class: "task-waits" }, display.waits.map((wait) => waitLine(wait, rctx)))
    : null;
  return h(
    "article",
    { class: "task", "data-render-key": key },
    head,
    progress,
    foot,
    waits,
    bodyNode,
  );
}

function buildRootRow(model, ctx, rctx) {
  const display = rootDisplay(model, ctx);
  const key = "task:root";
  const unitsFn = () => display.all;
  const bodyNode = taskBody(key, display.all, display.open, rctx);
  const toggle = taskToggle(
    key,
    ctx,
    unitsFn,
    rctx,
    t("Details for {issue}", { issue: t("Units without a task") }),
  );
  toggle.setAttribute("aria-expanded", String(display.open));
  toggle.setAttribute("aria-controls", bodyNode.id);
  const head = h(
    "div",
    {
      class: "task-head",
      onclick: (event) => taskHeadClick(event, key, ctx, unitsFn, rctx),
    },
    toggle,
    h("span", { class: "task-title" }, t("Units without a task")),
    h("span", { class: "muted nowrap" }, display.openText),
  );
  const bar = progressBar(display.counts, display.rootUnits.length, display.breakdown);
  bar.setAttribute("title", display.breakdown);
  const progress = h("div", { class: "task-progress" }, bar);
  const foot = h(
    "div",
    { class: "task-foot" },
    h("span", { class: "task-breakdown muted" }, display.breakdown),
  );
  return h(
    "article",
    { class: "task task-root", "data-render-key": key },
    head,
    progress,
    foot,
    bodyNode,
  );
}

function buildTasks(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const tasks = sortTasks(objectList(root.tasks));
  const hasRoot = objectList(root.rootUnits).length > 0;
  const rows = tasks.map((task) => ({ task }));
  if (hasRoot) {
    rows.push({ root: true });
  }
  const body = rows.length > 0
    ? wrapPager(
        view.ui,
        "tasks",
        rows,
        (row) => row.task
          ? buildTaskRow(row.task, view, rctx)
          : buildRootRow(root, view, rctx),
        TASKS_INITIAL,
        TASKS_STEP,
      )
    : empty(t("No open task."));
  const section = panel(
    t("Tasks"),
    {
      id: "tasks",
      count: tasks.length,
      class: "now-block",
      aside: navButton("tasks:open-work", t("Open plan"), view, "work", "plan"),
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:tasks");
  return section;
}

// ---- Up next ----------------------------------------------------------------

function queuedUnits(root) {
  return objectList(root.units).filter(
    (unit) => unitStageKey(unit) === "queued" && !isFinishedUnit(unit),
  );
}

function directDependentCount(unit) {
  const entry = isObject(unit) ? unit : {};
  if (Array.isArray(entry.dependents)) {
    return entry.dependents.length;
  }
  return numberValue(entry.unblocks);
}

function compareQueueImpact(left, right) {
  return directDependentCount(right) - directDependentCount(left)
    || itemIdOf(left.item) - itemIdOf(right.item);
}

function laterNote(maxRank) {
  return maxRank > 2
    ? t("2 to {n} dependency steps away", { n: num(maxRank) })
    : t("2 dependency steps away");
}

function partitionQueue(root) {
  const queued = queuedUnits(root);
  const ready = [];
  const next = [];
  const later = [];
  for (const unit of queued) {
    if (unit.ready === true) {
      ready.push(unit);
      continue;
    }
    if (numberValue(unit.rank) <= 1) {
      next.push(unit);
    } else {
      later.push(unit);
    }
  }
  ready.sort(compareQueueImpact);
  next.sort(compareQueueImpact);
  later.sort((left, right) =>
    numberValue(left.rank) - numberValue(right.rank)
    || compareQueueImpact(left, right));
  const maxRank = later.reduce(
    (max, unit) => Math.max(max, numberValue(unit.rank)),
    0,
  );
  return { queued, ready, next, later, maxRank };
}

function queueSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const groups = partitionQueue(root);
  const row = (unit) => unitDisplaySignature(unit, rctx, view, true);
  const readyShown = pagerShown(view, "queue:ready", groups.ready.length, QUEUE_INITIAL);
  const nextShown = pagerShown(view, "queue:next", groups.next.length, QUEUE_INITIAL);
  const laterOpen = Boolean(uiGet(view, "queue:later", false));
  const laterShown = laterOpen
    ? pagerShown(view, "queue:later", groups.later.length, LATER_INITIAL)
    : 0;
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: groups.queued.length,
    aside: t("Queued units, in the order their dependencies allow"),
    ready: {
      count: groups.ready.length,
      rows: groups.ready.slice(0, readyShown).map(row),
      pager: pageState(view, "queue:ready"),
    },
    next: {
      count: groups.next.length,
      rows: groups.next.slice(0, nextShown).map(row),
      pager: pageState(view, "queue:next"),
    },
    later: {
      count: groups.later.length,
      rows: laterOpen ? groups.later.slice(0, laterShown).map(row) : [],
      pager: pageState(view, "queue:later"),
      open: laterOpen,
      maxRank: groups.maxRank,
      note: groups.later.length > 0 ? laterNote(groups.maxRank) : "",
    },
  };
}

function queueGroupNodes(key, titleKey, noteKey, units, ctx, rctx) {
  if (units.length === 0) {
    return null;
  }
  return [
    h(
      "h3",
      { class: "group-title" },
      t(titleKey),
      h("span", { class: "count" }, num(units.length)),
      h("span", { class: "muted" }, t(noteKey)),
    ),
    wrapPager(
      ctx.ui,
      `queue:${key}`,
      units,
      (unit) => unitRow(unit, rctx, "queue"),
      QUEUE_INITIAL,
      QUEUE_STEP,
    ),
  ];
}

function buildQueue(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const groups = partitionQueue(root);
  let body;
  if (groups.queued.length === 0) {
    body = empty(t("Nothing is queued."));
  } else {
    const nodes = [];
    const readyNodes = queueGroupNodes(
      "ready",
      "Dependencies met",
      "nothing in the way, most unblocking first",
      groups.ready,
      view,
      rctx,
    );
    if (readyNodes) {
      nodes.push(...readyNodes);
    }
    const nextNodes = queueGroupNodes(
      "next",
      "Next",
      "waiting only on units that are moving now",
      groups.next,
      view,
      rctx,
    );
    if (nextNodes) {
      nodes.push(...nextNodes);
    }
    if (groups.later.length > 0) {
      const summary = h(
        "span",
        { class: "group-summary" },
        h("strong", null, t("Later")),
        h("span", { class: "count" }, num(groups.later.length)),
        h("span", { class: "muted" }, laterNote(groups.maxRank)),
      );
      nodes.push(
        disclosure(
          view.ui,
          "queue:later",
          summary,
          () => wrapPager(
            view.ui,
            "queue:later",
            groups.later,
            (unit) => unitRow(unit, rctx, "queue"),
            LATER_INITIAL,
            LATER_STEP,
          ),
          { class: "group-toggle" },
        ),
      );
    }
    body = h("div", { class: "utable", "data-render-key": "queue-table" }, nodes);
  }
  const section = panel(
    t("Up next"),
    {
      id: "queue",
      count: groups.queued.length,
      class: "now-block",
      aside: h(
        "span",
        { class: "muted" },
        t("Queued units, in the order their dependencies allow"),
      ),
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:queue");
  return section;
}

// ---- shared time and disclosure helpers ------------------------------------

function isoTime(ms) {
  try {
    return new Date(ms).toISOString();
  } catch (_) {
    return "";
  }
}

const ACTIVITY_SOURCE_LABELS = {
  queried: "last queried notifications",
  telemetry: "last telemetry",
  recorded: "last recorded",
  registered: "registered",
};

function timeInfo(value, now, fallback) {
  const ms = typeof value === "number" ? value : parseTime(value);
  const formatted = absTime(ms);
  if (!Number.isFinite(ms) || formatted === "") {
    return { ms: null, text: fallback, title: "", iso: "" };
  }
  const reference = Number.isFinite(now) ? now : Date.now();
  return {
    ms,
    text: t("{d} ago", { d: dur((reference - ms) / 1000) }),
    title: formatted,
    iso: isoTime(ms),
  };
}

function absoluteInfo(value, fallback) {
  const ms = typeof value === "number" ? value : parseTime(value);
  const formatted = absTime(ms);
  if (!Number.isFinite(ms) || formatted === "") {
    return { ms: null, text: fallback, title: fallback, iso: "" };
  }
  return { ms, text: formatted, title: formatted, iso: isoTime(ms) };
}

function timeNode(info, fallback) {
  if (info && info.ms !== null && info.iso !== "") {
    return h("time", { datetime: info.iso, title: info.title }, info.text);
  }
  const textValue = info && typeof info.text === "string" ? info.text : fallback;
  return h("span", { class: "muted" }, textValue);
}

function countOrZero(value) {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? Math.floor(number) : 0;
}

function pagerCount(value) {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? Math.floor(number) : 0;
}

function textOrDash(value) {
  if (value === null || value === undefined) {
    return "—";
  }
  const rendered = text(value);
  return rendered === "" ? "—" : rendered;
}

function rawText(value) {
  if (value === null || value === undefined) {
    return "—";
  }
  if (typeof value === "string") {
    return value.trim() === "" ? "—" : value;
  }
  if (typeof value === "number" || typeof value === "boolean") {
    return String(value);
  }
  return t("Unknown");
}

function appendText(parent, value) {
  if (value === null || value === undefined || value === "") {
    return;
  }
  parent.appendChild(document.createTextNode(String(value)));
}

function numberOrDash(value) {
  if (value === null || value === undefined || value === "") {
    return "—";
  }
  const number = Number(value);
  return Number.isFinite(number) ? String(value) : "—";
}

function expandableDisclosure(ui, key, summary, body, idPrefix, onToggle) {
  const node = disclosure(ui, key, summary, body, {
    onToggle(open, target) {
      const liveToggle = target.querySelector("summary");
      if (liveToggle) {
        liveToggle.setAttribute("aria-expanded", String(open));
      }
      if (typeof onToggle === "function") {
        onToggle(open, target);
      }
    },
  });
  const bodyId = `${idPrefix}-${String(key).replace(/[^A-Za-z0-9_-]+/g, "-")}`;
  const bodyNode = node.querySelector(".disclosure-body");
  if (bodyNode) {
    bodyNode.id = bodyId;
  }
  const toggle = node.querySelector("summary");
  if (toggle) {
    toggle.setAttribute("aria-expanded", String(Boolean(node.open)));
    if (bodyNode) {
      toggle.setAttribute("aria-controls", bodyId);
    }
  }
  return node;
}

// ---- Sessions ---------------------------------------------------------------

const WAKE_VALUES = new Set(["subscription", "peers", "ineffective", "none"]);

function sessionKeys(sessions) {
  const counts = new Map();
  const used = new Set();
  return sessions.map((session) => {
    const name = text(session && session.name) || "unnamed";
    const base = `session:${name}`;
    let count = (counts.get(base) || 0) + 1;
    counts.set(base, count);
    let key = count === 1 ? base : `${base}:${count}`;
    while (used.has(key)) {
      count += 1;
      counts.set(base, count);
      key = `${base}:${count}`;
    }
    used.add(key);
    return key;
  });
}

function waitItemSnapshot(value) {
  if (isObject(value)) {
    const item = {
      issue: text(value.issue),
      kind: text(value.kind),
      title: text(value.title),
    };
    if (value.id !== undefined) {
      item.id = value.id;
    }
    return item;
  }
  return text(value);
}

function waitSnapshot(wait, now) {
  const entry = isObject(wait) ? wait : {};
  const startedAt = typeof entry.started_at === "string" ? entry.started_at : "";
  const started = parseTime(startedAt);
  const elapsed = Number.isFinite(started)
    ? dur(((Number.isFinite(now) ? now : Date.now()) - started) / 1000)
    : t("time unknown");
  const workItem = isObject(entry.work_item) ? entry.work_item : null;
  return {
    kind: text(entry.kind),
    waitedSession: text(entry.waited_session),
    waitedItem: waitItemSnapshot(entry.waited_item),
    reason: text(entry.reason),
    reasonHtml: htmlText(entry.reason_html),
    startedAt,
    elapsed,
    workItemTitle: workItem ? text(workItem.title) : "",
  };
}

function waitFromSnapshot(item) {
  const wait = {
    kind: item.kind,
    waited_session: item.waitedSession,
    waited_item: item.waitedItem,
    reason: item.reason,
    reason_html: item.reasonHtml,
    started_at: item.startedAt,
    work_item: item.workItemTitle !== "" ? { title: item.workItemTitle } : null,
  };
  return wait;
}

function unreadMetaItem(entry, now) {
  const unread = countOrZero(entry.unread);
  const params = { n: num(unread) };
  if (unread > 0 && Number.isFinite(entry.oldestUnreadAt)) {
    const oldest = timeInfo(entry.oldestUnreadAt, now, "");
    if (oldest.ms !== null) {
      return {
        key: "unread",
        label: t("Unread"),
        message: "{n}, oldest {value}",
        params,
        time: oldest,
      };
    }
  }
  return { key: "unread", label: t("Unread"), text: params.n };
}

function sessionItemSnapshot(session, key, now, labels) {
  const entry = isObject(session) ? session : {};
  const name = text(entry.name) || "unnamed";
  const flagged = entry.flagged === true;
  const assignee = countOrZero(entry.assignee);
  const owner = countOrZero(entry.owner);
  const loadParts = [];
  if (assignee > 0) {
    loadParts.push(t("assignee of {n}", { n: num(assignee) }));
  }
  if (owner > 0) {
    loadParts.push(t("owner of {n}", { n: num(owner) }));
  }
  const oldestStatusAt = isObject(entry.oldestStatusAt) ? entry.oldestStatusAt : {};
  const statusCounts = [];
  if (Array.isArray(entry.statusCounts)) {
    for (const pair of entry.statusCounts) {
      if (!Array.isArray(pair) || pair.length < 2) {
        continue;
      }
      const status = text(pair[0]) || "Unknown";
      const rawCount = Number(pair[1]);
      const count = Number.isFinite(rawCount) ? rawCount : 0;
      const item = {
        status,
        label: statusText(status),
        count,
        countText: num(count),
      };
      if (
        (status === "Dispatched" || status === "Approved") &&
        Object.prototype.hasOwnProperty.call(oldestStatusAt, status)
      ) {
        const oldest = timeInfo(oldestStatusAt[status], now, "");
        if (oldest.ms !== null) {
          item.time = oldest;
        }
      }
      statusCounts.push(item);
    }
  }
  const reasons = Array.isArray(entry.reasons) ? entry.reasons : [];
  const flags = reasons.map((reason) => messageText(reason));
  const waitsRaw = Array.isArray(entry.waits) ? entry.waits : [];
  const waits = waitsRaw.slice(0, SESSION_WAITS_LIMIT).map((wait) => waitSnapshot(wait, now));
  const moreWaits = waitsRaw.length - waits.length;
  const activityAt =
    isObject(entry.lastActivity) && Number.isFinite(entry.lastActivity.at)
      ? entry.lastActivity.at
      : null;
  const activity = timeInfo(activityAt, now, labels.never);
  const activitySource = isObject(entry.lastActivity)
    ? ACTIVITY_SOURCE_LABELS[entry.lastActivity.source]
    : undefined;
  if (activity.ms !== null && activitySource !== undefined) {
    activity.title = t("{source}: {time}", { source: t(activitySource), time: activity.title });
  }
  const telemetry = entry.noTelemetry === true
    ? null
    : timeInfo(entry.lastReceived, now, labels.never);
  let lastQueried = null;
  if (entry.lastQueried === null) {
    lastQueried = { kind: "never", text: labels.never };
  } else if (entry.lastQueried !== undefined) {
    const info = timeInfo(entry.lastQueried, now, "");
    if (info.ms !== null) {
      lastQueried = { kind: "time", ...info };
    }
  }
  const wake =
    typeof entry.wake === "string" && WAKE_VALUES.has(entry.wake) ? entry.wake : null;
  const metaItems = [];
  if (telemetry !== null) {
    metaItems.push({
      key: "telemetry",
      label: tc("session", "Telemetry"),
      time: telemetry,
    });
  }
  if (lastQueried !== null) {
    if (lastQueried.kind === "never") {
      metaItems.push({
        key: "queried",
        label: labels.lastQueried,
        text: lastQueried.text,
      });
    } else {
      metaItems.push({
        key: "queried",
        label: labels.lastQueried,
        time: {
          ms: lastQueried.ms,
          text: lastQueried.text,
          title: lastQueried.title,
          iso: lastQueried.iso,
        },
      });
    }
  }
  if (wake !== null) {
    metaItems.push({
      key: "wake",
      label: labels.wake,
      text: wake,
    });
  }
  const offlineInfo = timeInfo(entry.offlineSince, now, "");
  const offline = offlineInfo.ms !== null;
  if (offline) {
    metaItems.unshift({
      key: "offline",
      label: t("Offline since"),
      time: offlineInfo,
    });
    const lastCall = timeInfo(entry.lastCallAt, now, "");
    metaItems.splice(
      1,
      0,
      lastCall.ms !== null
        ? { key: "last-call", label: t("Last call"), time: lastCall }
        : { key: "last-call", label: t("Last call"), text: t("unknown") },
    );
  }
  metaItems.push(unreadMetaItem(entry, now));
  return {
    key,
    name,
    offline,
    flagged,
    activity,
    telemetry,
    lastQueried,
    wake,
    metaItems,
    loadParts,
    noOpenUnits: labels.noOpenUnits,
    statusCounts,
    flags,
    waits,
    moreWaits,
    registered: absoluteInfo(entry.registeredAt, "—"),
    recorded: absoluteInfo(entry.lastRecorded, labels.never),
  };
}

function sessionsSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const sessions = objectList(root.sessions);
  const now = Number.isFinite(root.now) ? root.now : Date.now();
  const labels = {
    attention: t("Needs attention"),
    telemetry: t("telemetry"),
    lastQueried: t("Last queried"),
    wake: t("Wake"),
    never: t("Never"),
    noOpenUnits: t("no open units"),
    nameRegistered: t("Name registered"),
    lastRecorded: t("Last recorded"),
  };
  const keys = sessionKeys(sessions);
  const open = {};
  for (const key of keys) {
    open[key] = Boolean(uiGet(view, key, false));
  }
  const items = sessions.map((session, index) =>
    sessionItemSnapshot(session, keys[index], now, labels),
  );
  const flagged = items.filter((item) => item.flagged).length;
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    title: t("Sessions"),
    offlineTitle: t("Offline"),
    offlineOpen: Boolean(uiGet(view, "sessions:offline", false)),
    count: sessions.length,
    flagged,
    flaggedText: flagged > 0 ? t("{n} flagged", { n: num(flagged) }) : "",
    emptyText: t("None"),
    pager: pagerCount(uiGet(view, "pager:sessions", 0)),
    open,
    labels,
    items,
  };
}

function buildSessionHead(item, labels) {
  const activity = h("span", { class: "muted nowrap" });
  appendMessageNode(
    activity,
    "active {value}",
    {},
    "value",
    timeNode(item.activity, labels.never),
  );
  return h(
    "div",
    { class: "session-head" },
    item.flagged
      ? icon("alert", labels.attention)
      : h("i", { class: item.offline ? "dot offline" : "dot live", "aria-hidden": "true" }),
    h("strong", { class: "session-name", title: item.name }, raw(item.name)),
    activity,
  );
}

function buildSessionLoad(item, labels) {
  const load = h("p", { class: "session-load" });
  if (item.loadParts.length > 0) {
    item.loadParts.forEach((part, index) => {
      if (index > 0) {
        appendText(load, t(" · "));
      }
      appendText(load, part);
    });
  } else {
    appendText(load, labels.noOpenUnits);
  }
  if (item.statusCounts.length > 0) {
    const tally = h("span", { class: "session-status" });
    for (const entry of item.statusCounts) {
      const statusEntry = h(
        "span",
        { class: "nowrap" },
        pill(entry.status, "pill-bare"),
      );
      if (entry.time && entry.time.ms !== null) {
        appendMessageNode(
          statusEntry,
          "{n}, oldest {value}",
          { n: entry.countText },
          "value",
          timeNode(entry.time, labels.never),
        );
      } else {
        appendText(statusEntry, entry.countText);
      }
      tally.appendChild(statusEntry);
    }
    load.appendChild(tally);
  }
  return load;
}

function buildSessionMeta(item, labels) {
  return h(
    "dl",
    { class: "details session-meta" },
    item.metaItems.map((entry) => {
      const value = h("dd", null);
      if (entry.message) {
        appendMessageNode(
          value,
          entry.message,
          entry.params || {},
          "value",
          timeNode(entry.time, labels.never),
        );
      } else if (entry.time) {
        value.appendChild(timeNode(entry.time, labels.never));
      } else {
        appendText(value, entry.text);
      }
      return h("div", { class: "detail-row" }, h("dt", null, entry.label), value);
    }),
  );
}

function sessionTimeValue(info) {
  return info && info.ms !== null
    ? h("time", { datetime: info.iso, title: info.title }, info.text)
    : h("span", { class: "muted" }, info ? info.text : "—");
}

function buildSessionDetail(item, labels) {
  return h(
    "div",
    { class: "session-detail" },
    h(
      "dl",
      { class: "details" },
      h(
        "div",
        { class: "detail-row" },
        h("dt", null, labels.nameRegistered),
        h("dd", null, sessionTimeValue(item.registered)),
      ),
      h(
        "div",
        { class: "detail-row" },
        h("dt", null, labels.lastRecorded),
        h("dd", null, sessionTimeValue(item.recorded)),
      ),
    ),
  );
}

function buildSessionCard(item, snapshot, ui, rctx) {
  const summary = h(
    "span",
    { class: "session-summary" },
    buildSessionHead(item, snapshot.labels),
    buildSessionLoad(item, snapshot.labels),
    item.metaItems.length > 0 ? buildSessionMeta(item, snapshot.labels) : null,
    item.flags.length > 0
      ? h(
          "p",
          { class: "session-flags" },
          item.flags.map((flag) => tag(flag, "warn")),
        )
      : null,
    item.waits.length > 0
      ? h(
          "div",
          { class: "session-waits" },
          item.waits.map((wait) => waitLine(waitFromSnapshot(wait), rctx)),
          item.moreWaits > 0
            ? h("p", { class: "waits-more muted" }, t("and {n} more", { n: num(item.moreWaits) }))
            : null,
        )
      : null,
  );
  const details = expandableDisclosure(
    ui,
    item.key,
    summary,
    () => buildSessionDetail(item, snapshot.labels),
    "session-detail",
  );
  return h(
    "article",
    {
      class: "session",
      "data-key": item.key,
      "data-render-key": item.key,
      data: { tone: item.flagged ? "warn" : "" },
    },
    details,
  );
}

function buildSessions(snapshot, model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const body = [];
  const running = snapshot.items.filter((item) => !item.offline);
  const offline = snapshot.items.filter((item) => item.offline);
  if (snapshot.items.length === 0) {
    body.push(empty(snapshot.emptyText));
  }
  if (running.length > 0) {
    body.push(
      wrapPager(
        view.ui,
        "sessions",
        running,
        (item) => buildSessionCard(item, snapshot, view.ui, rctx),
        SESSIONS_INITIAL,
        SESSIONS_STEP,
      ),
    );
  }
  if (offline.length > 0) {
    const summary = h(
      "span",
      { class: "group-summary" },
      h("strong", null, snapshot.offlineTitle),
      h("span", { class: "count" }, num(offline.length)),
    );
    const group = expandableDisclosure(
      view.ui,
      "sessions:offline",
      summary,
      () => wrapPager(
        view.ui,
        "sessions-offline",
        offline,
        (item) => buildSessionCard(item, snapshot, view.ui, rctx),
        SESSIONS_INITIAL,
        SESSIONS_STEP,
      ),
      "session-group",
    );
    const toggle = group.querySelector("summary");
    if (toggle) {
      toggle.classList.add("group-toggle");
    }
    body.push(group);
  }
  const aside =
    snapshot.flaggedText !== ""
      ? tag(snapshot.flaggedText, "warn", "alert")
      : null;
  const section = panel(
    snapshot.title,
    {
      id: "sessions",
      count: snapshot.count,
      class: "panel-sessions now-block",
      aside,
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:sessions");
  return section;
}

// ---- Merge train ------------------------------------------------------------

function targetStatus(entry) {
  const source = isObject(entry) ? entry : {};
  const status = isObject(source.status) ? source.status : {};
  return {
    key: text(status.key) || "unknown",
    labelKey: text(status.label) || "Disconnected",
    tone: text(status.tone) || "warn",
  };
}

function targetToneRank(entry) {
  const rank = TRAIN_TONE_RANK[targetStatus(entry).tone];
  return Number.isFinite(rank) ? rank : 4;
}

function isIdleTarget(entry) {
  const status = targetStatus(entry);
  return (
    status.key === "idle" &&
    countOrZero(entry && entry.open_segments) === 0 &&
    countOrZero(entry && entry.failed_segments) === 0
  );
}

function groupSortKey(group) {
  const targets = objectList(group && group.targets);
  let worst = 4;
  let failed = false;
  for (const target of targets) {
    const rank = targetToneRank(target);
    if (rank < worst) {
      worst = rank;
    }
    if (countOrZero(target.failed_segments) > 0) {
      failed = true;
    }
  }
  return { failed, worst };
}

function enumText(value, known) {
  return known.has(value) ? t(value) : value;
}

const ISSUE_TAG = /^#[1-9]\d*$/;

function tagIssue(project, tag) {
  if (!ISSUE_TAG.test(tag)) {
    return "";
  }
  const issue = `${project}${tag}`;
  return issueHref(issue) !== "" ? issue : "";
}

function checkPrNumber(value) {
  return Number.isInteger(value) && value > 0 ? value : null;
}

const PREDECESSOR_NOT_LANDED = "predecessor_not_landed";
const SEGMENT_ID = /^[1-9]\d*$/;

function segmentsById(segments) {
  const byId = new Map();
  for (const segment of segments) {
    const id = isObject(segment) ? idText(segment.id) : "";
    if (id !== "" && !byId.has(id)) {
      byId.set(id, segment);
    }
  }
  return byId;
}

function predecessorSnapshot(blocker, byId, project, focusKey) {
  if (
    blocker === null ||
    blocker.reason !== PREDECESSOR_NOT_LANDED ||
    typeof blocker.detail !== "string" ||
    !SEGMENT_ID.test(blocker.detail)
  ) {
    return null;
  }
  const segmentId = blocker.detail;
  const predecessor = byId.get(segmentId);
  const issue = predecessor ? tagIssue(project, text(predecessor.tag)) : "";
  const pr = predecessor && issue === "" ? checkPrNumber(predecessor.check_pr) : null;
  let title = t("Waiting for segment {id} to land", { id: segmentId });
  if (issue !== "") {
    title = t("Waiting for {segment} to land", { segment: issue });
  } else if (pr !== null) {
    title = t("Waiting for {segment} to land", {
      segment: t("PR {project}#{n}", { project, n: pr }),
    });
  }
  return {
    segmentId,
    issue,
    pr,
    title,
    focusKey,
  };
}

function segmentDetailFields(segment, project) {
  const entry = isObject(segment) ? segment : {};
  const state = text(entry.state);
  const phase = text(entry.phase);
  const checkPr = checkPrNumber(entry.check_pr);
  return [
    { label: "Position", value: textOrDash(entry.position) },
    { label: "Segment ID", value: textOrDash(entry.id) },
    { label: "Kind", value: textOrDash(entry.kind) },
    { label: "State", value: state !== "" ? enumText(state, SEGMENT_STATES) : "—" },
    { label: "Phase", value: phase !== "" ? enumText(phase, SEGMENT_PHASES) : "—" },
    { label: "Tag", value: textOrDash(entry.tag), issue: tagIssue(project, text(entry.tag)) },
    { label: "PR", value: checkPr === null ? "—" : `#${checkPr}`, pr: checkPr },
    { label: "Requested by", value: textOrDash(entry.requested_by) },
    { label: "Age", value: durationText(entry.age_seconds) },
  ];
}

const FAILURE_URL = /^https?:\/\//i;

function hasFailure(value) {
  return (
    value !== null &&
    value !== undefined &&
    !(typeof value === "string" && value.trim() === "")
  );
}

function failureCheckList(failure) {
  return isObject(failure) && Array.isArray(failure.checks) ? failure.checks : null;
}

function failureTests(check) {
  if (!Array.isArray(check.tests)) {
    return [];
  }
  return check.tests.map((name) => text(name).trim()).filter((name) => name !== "");
}

function failureCheckSummary(checks, attempts) {
  const names = [];
  const tests = [];
  for (const rawCheck of checks) {
    const check = isObject(rawCheck) ? rawCheck : {};
    const name = text(check.check).trim();
    if (name !== "" && !names.includes(name)) {
      names.push(name);
    }
    for (const test of failureTests(check)) {
      tests.push(test);
    }
  }
  const parts = [];
  if (names.length > 0) {
    parts.push(names.join(t(", ")));
  }
  if (tests.length > 0) {
    parts.push(
      tests.length > 1
        ? t("{test} and {n} more", { test: tests[0], n: num(tests.length - 1) })
        : tests[0],
    );
  }
  if (numberValue(attempts) > 1) {
    parts.push(t("Attempt {n}", { n: num(numberValue(attempts)) }));
  }
  return joinPhrase(parts);
}

function failureSummary(failure) {
  if (typeof failure === "string") {
    return failure;
  }
  const checks = failureCheckList(failure);
  if (checks === null) {
    return t("Failed");
  }
  const summary = failureCheckSummary(checks, failure.attempts);
  return summary !== "" ? summary : t("Failed");
}

function failureDetail(failure) {
  const checks = failureCheckList(failure);
  if (checks === null) {
    return {
      line: typeof failure === "string"
        ? t("Failure: {failure}", { failure: failureSummary(failure) })
        : t("Failed"),
    };
  }
  const items = checks.map((rawCheck) => {
    const check = isObject(rawCheck) ? rawCheck : {};
    let href = "";
    for (const candidate of [check.log_url, check.target_url]) {
      if (typeof candidate === "string" && FAILURE_URL.test(candidate)) {
        href = candidate;
        break;
      }
    }
    return {
      name: text(check.check).trim() || "—",
      href,
      tests: failureTests(check),
    };
  });
  return {
    fields: [
      { label: "Failed checks", checks: items, value: items.length === 0 ? "—" : "" },
      { label: "Attempts", value: numberOrDash(failure.attempts) },
      { label: "Changed files", value: numberOrDash(failure.diff_file_count) },
    ],
  };
}

function blockerDetailText(detail) {
  return typeof detail === "string" ? rawText(detail) : t("Unknown");
}

function breakageFailingText(failing) {
  if (Array.isArray(failing) && failing.length === 0) {
    return "—";
  }
  if (
    !Array.isArray(failing) ||
    !failing.every((item) => isObject(item) && typeof item.check === "string")
  ) {
    return t("Unknown");
  }
  const summary = failureCheckSummary(failing, 0);
  return summary !== "" ? summary : t("Unknown");
}

function segmentDetailSnapshot(segment, index, project, target, byId) {
  const entry = isObject(segment) ? segment : {};
  const blocker = isObject(entry.blocker) ? entry.blocker : null;
  const idText = textOrDash(entry.id);
  const predecessor = predecessorSnapshot(
    blocker,
    byId,
    project,
    `train-detail-wait:${project}:${target}:${idText}`,
  );
  let blockerText = "";
  if (
    predecessor === null &&
    blocker !== null &&
    (text(blocker.reason) !== "" ||
      (blocker.detail !== null && blocker.detail !== undefined))
  ) {
    blockerText = t("Blocker reason: {reason}; Detail: {detail}", {
      reason: text(blocker.reason) || "—",
      detail: blockerDetailText(blocker.detail),
    });
  }
  return {
    key: `train-segment:${idText}:${index}`,
    project,
    issueFocusKey: `train-detail-issue:${project}:${target}:${idText}`,
    prFocusKey: `train-detail-pr:${project}:${target}:${idText}`,
    fields: segmentDetailFields(entry, project),
    predecessor,
    blockerText,
    failure: hasFailure(entry.failure) ? failureDetail(entry.failure) : null,
  };
}

function resourceDetailFields(resource) {
  const entry = isObject(resource) ? resource : {};
  const maxJobs =
    entry.max_concurrent_jobs === null || entry.max_concurrent_jobs === undefined
      ? t("unlimited")
      : numberOrDash(entry.max_concurrent_jobs);
  return [
    { label: "Pool", value: textOrDash(entry.pool) },
    { label: "Kind", value: textOrDash(entry.kind) },
    { label: "Online", value: numberOrDash(entry.online) },
    { label: "Busy", value: numberOrDash(entry.busy) },
    { label: "Pending", value: numberOrDash(entry.pending) },
    { label: "In progress", value: numberOrDash(entry.in_progress) },
    { label: "Max concurrent jobs", value: maxJobs },
    { label: "Available", value: numberOrDash(entry.available) },
  ];
}

function detailSnapshot(detail, project, target) {
  if (!isObject(detail)) {
    return null;
  }
  const status = trainViewStatus(detail);
  const statusKey = text(status.key) || "unknown";
  const statusLabel = text(status.label) || "Disconnected";
  const paused = isObject(detail.paused) ? detail.paused : null;
  const breakage = isObject(detail.breakage) ? detail.breakage : null;
  const segments = Array.isArray(detail.segments) ? detail.segments : [];
  const byId = segmentsById(segments);
  const resources = Array.isArray(detail.resources) ? detail.resources : [];
  const breakageLast =
    breakage !== null &&
    typeof breakage.last_passed === "string" &&
    breakage.last_passed !== ""
      ? breakage.last_passed
      : "—";
  return {
    statusKey,
    statusText: t(statusLabel),
    statusTone: TRAIN_DETAIL_TONES[statusKey] || "warn",
    metaFields: [
      { label: "Status", status: true },
      { label: "Head", value: text(detail.head) || "—", mono: true },
      { label: "Next base", value: text(detail.next_base) || "—", mono: true },
      { label: "Observed", value: absoluteInfo(detail.observed_at, "—").text },
    ],
    pausedFields:
      paused === null
        ? []
        : [
            { label: "Paused since", value: absoluteInfo(paused.since, "—").text },
            { label: "Reason", context: "train", value: text(paused.reason) || "—" },
          ],
    breakageFields:
      breakage === null
        ? []
        : [
            { label: "Breakage since", value: absoluteInfo(breakage.since, "—").text },
            { label: "Last passed", value: breakageLast },
            { label: "Failing", value: breakageFailingText(breakage.failing) },
          ],
    segmentsHeading: t("Queued segments"),
    segmentsEmpty: t("No queued segments."),
    segments: segments.map((segment, index) =>
      segmentDetailSnapshot(segment, index, project, target, byId),
    ),
    resourcesHeading: t("Resources"),
    resourcesEmpty: t("No resource status."),
    resources: resources.map((resource) => ({
      fields: resourceDetailFields(resource),
    })),
  };
}

function queueSegmentSnapshot(segment, single, index, project, target, byId) {
  const entry = isObject(segment) ? segment : {};
  const failurePresent = hasFailure(entry.failure);
  const failureFull = failurePresent ? failureSummary(entry.failure) : "";
  const idText = textOrDash(entry.id);
  const tag = text(entry.tag);
  const blocker = isObject(entry.blocker) ? entry.blocker : null;
  const predecessor = predecessorSnapshot(
    blocker,
    byId,
    project,
    `train-wait:${project}:${target}:${idText}`,
  );
  const detailValue = blocker === null ? null : blocker.detail;
  const hasBlocker =
    predecessor === null &&
    detailValue !== null &&
    detailValue !== undefined &&
    !(typeof detailValue === "string" && detailValue.trim() === "");
  const blockerFull = hasBlocker ? blockerDetailText(detailValue) : "";
  const age = durationText(entry.age_seconds);
  const state = text(entry.state);
  const phase = text(entry.phase);
  let stateLabel = t("queued");
  if (state !== "") {
    stateLabel = enumText(state, SEGMENT_STATES);
  } else if (phase !== "") {
    stateLabel = enumText(phase, SEGMENT_PHASES);
  }
  return {
    key: `queue-segment:${idText}:${index}`,
    label: tag !== "" ? tag : t("segment {id}", { id: idText }),
    project,
    issue: tagIssue(project, tag),
    issueFocusKey: `train-issue:${project}:${target}:${idText}`,
    checkPr: checkPrNumber(entry.check_pr),
    prFocusKey: `train-pr:${project}:${target}:${idText}`,
    stateLabel,
    tone: failurePresent ? "critical" : "info",
    hasFailure: failurePresent,
    ageText: age,
    requestedBy: text(entry.requested_by),
    predecessor,
    blockerText: blockerFull === "" ? "" : truncate(blockerFull, 90),
    blockerTitle: blockerFull,
    failureText: failureFull === ""
      ? ""
      : t("Failure: {failure}", { failure: truncate(failureFull, 90) }),
    failureTitle: failureFull,
  };
}

function trainQueueSnapshot(entry, single, project, target) {
  const detail = isObject(entry.detail) ? entry.detail : null;
  const segments =
    detail !== null && Array.isArray(detail.segments)
      ? detail.segments.filter(isObject)
      : [];
  const byId = segmentsById(segments);
  const normalized = segments.map((segment, index) =>
    queueSegmentSnapshot(segment, single, index, project, target, byId),
  );
  const failed = normalized.filter((segment) => segment.hasFailure);
  const queued = normalized.filter((segment) => !segment.hasFailure);
  const head = single ? SEGMENT_HEAD_SINGLE : SEGMENT_HEAD_MULTI;
  return {
    hasDetail: detail !== null,
    first: [...failed, ...queued.slice(0, head)],
    rest: queued.slice(head),
    emptyText:
      detail !== null && normalized.length === 0 ? t("No queued segments.") : "",
  };
}

function targetSnapshot(project, target, single, view, now) {
  const entry = isObject(target) ? target : {};
  const name = text(entry.target);
  const key = `train:${project}:${name}`;
  const status = targetStatus(entry);
  const openSegments = countOrZero(entry.open_segments);
  const failedSegments = countOrZero(entry.failed_segments);
  const busy =
    entry.busy === true || openSegments > 0 || failedSegments > 0;
  const detail = detailSnapshot(entry.detail, project, name);
  const detailError = text(entry.detailError);
  const source = text(entry.source);
  const head = text(entry.head);
  return {
    key,
    project,
    target: name,
    nameText: name || "—",
    statusKey: status.key,
    statusText: t(status.labelKey),
    statusTone: status.tone,
    statusIcon:
      status.tone === "critical" || status.tone === "warn" ? "alert" : "dot",
    openSegments,
    failedSegments,
    queueText: t("{open} open, {failed} failed", {
      open: num(openSegments),
      failed: num(failedSegments),
    }),
    sourceText: source,
    headText: head || "—",
    headSummary: head !== "" ? head.slice(0, 7) : "—",
    headTitle: head,
    observed: timeInfo(entry.observed_at, now, "—"),
    busy,
    idle: isIdleTarget(entry),
    open: Boolean(uiGet(view, key, false)),
    loading: entry.loading === true,
    detail,
    detailErrorText:
      detailError !== ""
        ? t("Train details unavailable: {error}", { error: detailError })
        : "",
    loadingText: t("Loading train details..."),
    queue: busy ? trainQueueSnapshot(entry, single, project, name) : null,
    pager: pagerCount(uiGet(view, `pager:segments:${project}:${name}`, 0)),
  };
}

function targetSummarySnapshot(project, target, now) {
  const entry = isObject(target) ? target : {};
  const name = text(entry.target);
  const status = targetStatus(entry);
  const openSegments = countOrZero(entry.open_segments);
  const failedSegments = countOrZero(entry.failed_segments);
  return {
    key: `train-line:${project}:${name}`,
    project,
    target: name,
    nameText: name || "—",
    statusText: t(status.labelKey),
    statusTone: status.tone,
    statusIcon:
      status.tone === "critical" || status.tone === "warn" ? "alert" : "dot",
    queueText: t("{open} open, {failed} failed", {
      open: num(openSegments),
      failed: num(failedSegments),
    }),
    lastLanded: timeInfo(entry.lastLandedAt, now, "—"),
  };
}

function staleTextFor(stale, info) {
  if (!stale) {
    return "";
  }
  return info.ms !== null
    ? t("Stale data, last updated {time}", { time: info.text })
    : t("Stale data");
}

function groupBaseSnapshot(group, single) {
  const entry = isObject(group) ? group : {};
  const project = text(entry.project);
  const targetsRaw = objectList(entry.targets);
  const sortedTargets = targetsRaw
    .map((target, index) => ({ target, index }))
    .sort(
      (left, right) =>
        targetToneRank(left.target) - targetToneRank(right.target) ||
        left.index - right.index,
    )
    .map((item) => item.target);
  const fold = !single || sortedTargets.length > 3;
  const idleTargets = fold ? sortedTargets.filter(isIdleTarget) : [];
  const visibleTargets = fold
    ? sortedTargets.filter((target) => !isIdleTarget(target))
    : sortedTargets;
  const idleNames = idleTargets
    .map((target) => text(target && target.target) || "—")
    .join(t(", "));
  const idleText =
    idleTargets.length === 0
      ? ""
      : tn(
          idleTargets.length,
          "{n} idle target: {names}",
          "{n} idle targets: {names}",
          { names: truncate(idleNames, 64) },
        );
  const stale = entry.stale === true;
  const staleInfo = absoluteInfo(entry.updatedAt, "");
  const fleetError = text(entry.fleetError);
  const reportError = text(entry.reportError);
  const unavailable = entry.unavailable === true;
  const streamStale = unavailable ? stale : fleetError !== "" || reportError !== "";
  const reportErrors = objectList(entry.reportErrors).map((error) =>
    t("{target}: recent landings unavailable", {
      target: text(error.target) || t("unknown target"),
    }),
  );
  const landingsRaw = Array.isArray(entry.landings) ? entry.landings : [];
  const unavailableOnly =
    unavailable &&
    !stale &&
    targetsRaw.length === 0 &&
    landingsRaw.length === 0;
  return {
    project,
    heading: single ? "" : project,
    visibleTargets,
    stale,
    streamStale,
    staleInfo,
    unavailable,
    unavailableOnly,
    unavailableText: unavailable ? t("Trains data unavailable.") : "",
    fleetErrorText:
      fleetError !== ""
        ? t("Train status unavailable: {error}", { error: fleetError })
        : "",
    reportErrorText:
      reportError !== ""
        ? t("Recent landings unavailable: {error}", { error: reportError })
        : "",
    reportErrors,
    emptyTrainsText:
      !unavailable && fleetError === "" && targetsRaw.length === 0
        ? t("No trains configured.")
        : "",
    idleText,
    idleTitle: idleNames,
  };
}

function groupSnapshot(group, single, view, now) {
  const base = groupBaseSnapshot(group, single);
  const targets = base.visibleTargets.map((target) =>
    targetSnapshot(base.project, target, single, view, now),
  );
  return {
    project: base.project,
    heading: base.heading,
    staleText: staleTextFor(base.stale, base.staleInfo),
    unavailable: base.unavailable,
    unavailableOnly: base.unavailableOnly,
    unavailableText: base.unavailableText,
    fleetErrorText: base.fleetErrorText,
    reportErrorText: base.reportErrorText,
    reportErrors: base.reportErrors,
    emptyTrainsText: base.emptyTrainsText,
    targets,
    idleText: base.idleText,
    idleTitle: base.idleTitle,
  };
}

function summaryGroupSnapshot(group, single, now) {
  const base = groupBaseSnapshot(group, single);
  const targets = base.visibleTargets.map((target) =>
    targetSummarySnapshot(base.project, target, now),
  );
  return {
    project: base.project,
    heading: base.heading,
    staleText: staleTextFor(base.streamStale, base.staleInfo),
    unavailable: base.unavailable,
    unavailableOnly: base.unavailableOnly,
    unavailableText: base.unavailableText,
    fleetErrorText: base.fleetErrorText,
    reportErrorText: base.reportErrorText,
    reportErrors: base.reportErrors,
    emptyTrainsText: base.emptyTrainsText,
    targets,
    idleText: base.idleText,
    idleTitle: base.idleTitle,
  };
}

function landingSnapshot(landing, group, single, now, index) {
  const entry = isObject(landing) ? landing : {};
  const project = text(group && group.project);
  const target = text(entry.target);
  const repo = project.split("/").pop() || project;
  const whereText = single
    ? target || "—"
    : `${repo}${t(" · ")}${target || "—"}`;
  const whereTitle = single ? target : `${project} ${target}`;
  const segmentIdText = textOrDash(entry.segment_id);
  const tag = text(entry.tag);
  return {
    key: `landing:${project}:${target}:${segmentIdText}:${index}`,
    tagText: tag || "—",
    issue: tagIssue(project, tag),
    issueFocusKey: `landing-issue:${project}:${target}:${segmentIdText}`,
    whereText,
    whereTitle,
    segmentText: segmentIdText === "—" ? "—" : t("segment {id}", { id: segmentIdText }),
    segmentTitle: t("segment {id}", { id: segmentIdText }),
    project,
    checkPr: checkPrNumber(entry.check_pr),
    prFocusKey: `landing-pr:${project}:${target}:${segmentIdText}`,
    landed: timeInfo(entry.landed_at, now, "—"),
    durationText: durationText(entry.duration_seconds),
    durationTitle:
      typeof entry.duration_seconds === "number" &&
      Number.isFinite(entry.duration_seconds)
        ? t("{n}s on the train", { n: num(Math.max(0, Math.floor(entry.duration_seconds))) })
        : "",
  };
}

function recentLandingsSnapshot(groups, single, now) {
  const entries = [];
  let total = 0;
  for (const group of groups) {
    const project = text(group && group.project);
    const landings = Array.isArray(group && group.landings)
      ? group.landings.filter(isObject)
      : [];
    const rawTotal =
      typeof (group && group.landingsTotal) === "number" &&
      Number.isFinite(group.landingsTotal)
        ? group.landingsTotal
        : landings.length;
    total += Math.max(0, rawTotal);
    for (const landing of landings) {
      entries.push({ landing, group, order: entries.length });
    }
  }
  entries.sort((left, right) => {
    const leftMs = parseTime(left.landing.landed_at);
    const rightMs = parseTime(right.landing.landed_at);
    const leftValid = Number.isFinite(leftMs);
    const rightValid = Number.isFinite(rightMs);
    if (leftValid !== rightValid) {
      return leftValid ? -1 : 1;
    }
    if (leftValid && leftMs !== rightMs) {
      return rightMs - leftMs;
    }
    return left.order - right.order;
  });
  const shown = entries
    .slice(0, LANDINGS_LIMIT)
    .map((entry, index) =>
      landingSnapshot(entry.landing, entry.group, single, now, index),
    );
  return {
    heading: t("Recent landings"),
    totalText:
      total > LANDINGS_LIMIT
        ? t("{n} in the report window", { n: num(total) })
        : "",
    emptyText: t("No recent landings."),
    items: shown,
  };
}

function trainsGroupsSnapshot(root, view, buildGroup, pagerKey) {
  const rctx = displayContext(root, view);
  const single = rctx.single;
  const rawGroups = objectList(root.trains);
  const sortedGroups = rawGroups
    .map((group, index) => ({ group, index, key: groupSortKey(group) }))
    .sort(
      (left, right) =>
        Number(right.key.failed) - Number(left.key.failed) ||
        left.key.worst - right.key.worst ||
        left.index - right.index,
    )
    .map((entry) => entry.group);
  const groups = sortedGroups.map((group) => buildGroup(group, single));
  const allUnavailable =
    groups.length > 0 && groups.every((group) => group.unavailableOnly);
  return {
    locale: currentLocale(view),
    single,
    refProject: rctx.project,
    title: t("Merge train"),
    mode:
      rawGroups.length === 0
        ? "empty"
        : allUnavailable
          ? "unavailable"
          : "groups",
    emptyText: t("No trains configured."),
    unavailableText: t("Trains data unavailable."),
    pager: pagerCount(uiGet(view, `pager:${pagerKey}`, 0)),
    groups,
  };
}

function trainsSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const now = Number.isFinite(root.now) ? root.now : Date.now();
  const snapshot = trainsGroupsSnapshot(
    root,
    view,
    (group, single) => groupSnapshot(group, single, view, now),
    "trains",
  );
  return {
    ...snapshot,
    recentLandings: recentLandingsSnapshot(objectList(root.trains), snapshot.single, now),
  };
}

function trainsSummarySnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const now = Number.isFinite(root.now) ? root.now : Date.now();
  return trainsGroupsSnapshot(
    root,
    view,
    (group, single) => summaryGroupSnapshot(group, single, now),
    "trains-summary",
  );
}

function buildFieldTable(className, fields, valueNode) {
  return h(
    "dl",
    { class: `details ${className}` },
    fields.map((field) => {
      const node = typeof valueNode === "function" ? valueNode(field) : null;
      return h(
        "div",
        { class: "detail-row" },
        h("dt", null, field.context ? tc(field.context, field.label) : t(field.label)),
        h("dd", null, node || field.value),
      );
    }),
  );
}

function buildFailureChecks(items) {
  return h(
    "ul",
    { class: "detail-list" },
    items.map((item) =>
      h(
        "li",
        null,
        item.href !== ""
          ? h("a", { href: item.href, target: "_blank", rel: "noopener" }, raw(item.name))
          : h("span", null, raw(item.name)),
        item.tests.length > 0
          ? h(
              "ul",
              { class: "detail-list" },
              item.tests.map((name) => h("li", { class: "muted" }, raw(name))),
            )
          : null,
      ),
    ),
  );
}

function buildFailureTable(failure) {
  return buildFieldTable("train-segment-failure", failure.fields, (field) =>
    Array.isArray(field.checks) && field.checks.length > 0
      ? buildFailureChecks(field.checks)
      : null);
}

function trainIndicator(target) {
  return target.statusIcon === "alert"
    ? icon("alert")
    : h("i", { class: "dot", "aria-hidden": "true" });
}

function buildTrainHead(target) {
  return h(
    "div",
    { class: "train-head" },
    h("strong", { class: "train-name", title: target.target }, raw(target.nameText)),
    h(
      "span",
      { class: "state", data: { tone: target.statusTone } },
      trainIndicator(target),
      target.statusText,
    ),
    h("span", { class: "muted nowrap" }, target.queueText),
  );
}

function buildTrainLine(target) {
  const landed = h("span", { class: "muted nowrap train-line-landed" });
  appendMessageNode(landed, "Last landed: {value}", {}, "value", timeNode(target.lastLanded, "—"));
  return h(
    "div",
    {
      class: "train train-line",
      "data-render-key": target.key,
    },
    h(
      "div",
      { class: "train-head" },
      h("strong", { class: "train-name", title: target.target }, raw(target.nameText)),
      h(
        "span",
        { class: "state", data: { tone: target.statusTone } },
        trainIndicator(target),
        target.statusText,
      ),
      h("span", { class: "muted nowrap train-line-queue" }, target.queueText),
      landed,
    ),
  );
}

function buildTrainMeta(target) {
  const meta = h("div", { class: "train-meta muted" });
  let first = true;
  const separate = () => {
    if (!first) {
      appendText(meta, t(" · "));
    }
    first = false;
  };
  if (target.sourceText !== "") {
    separate();
    appendText(meta, t("Source: {value}", { value: target.sourceText }));
  }
  separate();
  appendMessageNode(
    meta,
    "Head: {value}",
    {},
    "value",
    h(
      "span",
      { class: "mono", title: target.headTitle },
      raw(target.headSummary || "—"),
    ),
  );
  separate();
  appendMessageNode(meta, "Observed: {value}", {}, "value", timeNode(target.observed, "—"));
  return meta;
}

function buildDetailStatus(statusKey, statusText, statusTone) {
  return h(
    "span",
    {
      class: `state status-pill train-status train-status-${statusKey}`,
      data: { tone: statusTone },
    },
    statusTone === "critical" || statusTone === "warn"
      ? icon("alert")
      : h("i", { class: "dot", "aria-hidden": "true" }),
    statusText,
  );
}

function appendPredecessorPhrase(parent, predecessor, project, rctx) {
  let node = null;
  if (predecessor.issue !== "") {
    node = ref({ issue: predecessor.issue }, rctx);
  } else if (predecessor.pr !== null) {
    node = pullRef(project, predecessor.pr);
  }
  if (node === null) {
    appendText(parent, t("Waiting for segment {id} to land", { id: predecessor.segmentId }));
    return;
  }
  appendMessageNode(
    parent,
    "Waiting for {segment} to land",
    {},
    "segment",
    addFocusKey(node, predecessor.focusKey),
  );
}

function buildPredecessorBlocker(segment, rctx) {
  const phrase = document.createDocumentFragment();
  appendPredecessorPhrase(phrase, segment.predecessor, segment.project, rctx);
  const line = h("div", { class: "train-segment-blocker" });
  appendMessageNode(
    line,
    "Blocker reason: {reason}; Detail: {detail}",
    { reason: PREDECESSOR_NOT_LANDED },
    "detail",
    phrase,
  );
  return line;
}

function buildTrainDetail(target, rctx) {
  const wrap = h("div", { class: "train-detail" });
  if (target.loading) {
    wrap.appendChild(h("p", { class: "muted trains-loading" }, target.loadingText));
  }
  if (target.detailErrorText !== "") {
    wrap.appendChild(
      h(
        "p",
        { class: "notice trains-error", data: { tone: "warn" } },
        target.detailErrorText,
      ),
    );
  }
  if (target.detail === null) {
    if (!target.loading && target.detailErrorText === "") {
      wrap.appendChild(h("p", { class: "muted trains-loading" }, target.loadingText));
    }
    return wrap;
  }
  const detail = target.detail;
  wrap.appendChild(
    buildFieldTable("train-detail-meta", detail.metaFields, (field) => {
      if (field.status) {
        return buildDetailStatus(detail.statusKey, detail.statusText, detail.statusTone);
      }
      return field.mono ? h("span", { class: "mono" }, field.value) : null;
    }),
  );
  if (detail.pausedFields.length > 0) {
    wrap.appendChild(buildFieldTable("train-detail-paused", detail.pausedFields));
  }
  if (detail.breakageFields.length > 0) {
    wrap.appendChild(buildFieldTable("train-detail-breakage", detail.breakageFields));
  }
  wrap.appendChild(h("h4", { class: "train-detail-heading" }, detail.segmentsHeading));
  if (detail.segments.length === 0) {
    wrap.appendChild(empty(detail.segmentsEmpty));
  } else {
    const segments = h("div", { class: "train-segments" });
    for (const segment of detail.segments) {
      const row = h("div", { class: "train-segment", "data-render-key": segment.key });
      const meta = buildFieldTable("train-segment-meta", segment.fields, (field) => {
        if (Number.isInteger(field.pr)) {
          return addFocusKey(pullRef(segment.project, field.pr, field.value), segment.prFocusKey);
        }
        if (typeof field.issue === "string" && field.issue !== "") {
          return addFocusKey(ref({ issue: field.issue }, rctx), segment.issueFocusKey);
        }
        return null;
      });
      row.appendChild(meta);
      if (segment.predecessor !== null) {
        row.appendChild(buildPredecessorBlocker(segment, rctx));
      } else if (segment.blockerText !== "") {
        row.appendChild(h("div", { class: "train-segment-blocker" }, segment.blockerText));
      }
      if (segment.failure !== null) {
        row.appendChild(
          segment.failure.fields
            ? buildFailureTable(segment.failure)
            : h(
                "div",
                { class: "train-segment-failure", data: { tone: "critical" } },
                segment.failure.line,
              ),
        );
      }
      segments.appendChild(row);
    }
    wrap.appendChild(segments);
  }
  wrap.appendChild(h("h4", { class: "train-detail-heading" }, detail.resourcesHeading));
  if (detail.resources.length === 0) {
    wrap.appendChild(empty(detail.resourcesEmpty));
  } else {
    const resources = h("div", { class: "train-resources" });
    for (const resource of detail.resources) {
      resources.appendChild(
        h("div", { class: "train-resource" }, buildFieldTable("train-resource-fields", resource.fields)),
      );
    }
    wrap.appendChild(resources);
  }
  return wrap;
}

function buildQueueSegment(segment, rctx) {
  const main = h(
    "span",
    { class: "segment-main" },
    segment.issue !== ""
      ? addFocusKey(ref({ issue: segment.issue }, rctx), segment.issueFocusKey)
      : h("span", null, raw(segment.label)),
    segment.checkPr !== null
      ? addFocusKey(pullRef(segment.project, segment.checkPr), segment.prFocusKey)
      : null,
    tag(segment.stateLabel, segment.tone),
    h("span", { class: "muted nowrap" }, segment.ageText),
    h("span", { class: "muted" }, raw(segment.requestedBy)),
  );
  // Focusable from script only, so keyboard paging can move focus onto it.
  const row = h("li", { class: "segment", tabindex: "-1", "data-render-key": segment.key }, main);
  if (segment.predecessor !== null) {
    const note = h("span", { class: "segment-note muted", title: segment.predecessor.title });
    appendPredecessorPhrase(note, segment.predecessor, segment.project, rctx);
    row.appendChild(note);
  } else if (segment.blockerText !== "") {
    row.appendChild(
      h(
        "span",
        { class: "segment-note muted", title: segment.blockerTitle },
        raw(segment.blockerText),
      ),
    );
  }
  if (segment.failureText !== "") {
    row.appendChild(
      h(
        "span",
        { class: "segment-note", data: { tone: "critical" }, title: segment.failureTitle },
        raw(segment.failureText),
      ),
    );
  }
  return row;
}

function buildTrainTarget(target, view, rctx) {
  let detailRequested = false;
  const summary = h(
    "div",
    { class: "train-summary" },
    buildTrainHead(target),
    buildTrainMeta(target),
  );
  const details = expandableDisclosure(
    view.ui,
    target.key,
    summary,
    () => buildTrainDetail(target, rctx),
    "train-detail",
    (open) => {
      if (
        open &&
        !detailRequested &&
        target.detail === null &&
        !target.loading &&
        typeof view.ensureTrainDetail === "function"
      ) {
        detailRequested = true;
        view.ensureTrainDetail(target.project, target.target);
      }
    },
  );
  details.classList.add("train-disclosure");
  const article = h(
    "article",
    {
      class: "train",
      "data-key": target.key,
      "data-project": target.project,
      "data-target": target.target,
      "data-render-key": target.key,
    },
    details,
  );
  if (target.busy) {
    if (target.loading || (target.detail === null && target.detailErrorText === "")) {
      article.appendChild(
        h("p", { class: "muted trains-loading" }, target.loadingText),
      );
    }
    if (target.detailErrorText !== "") {
      article.appendChild(
        h(
          "p",
          { class: "notice trains-error", data: { tone: "warn" } },
          target.detailErrorText,
        ),
      );
    }
    const queue = target.queue;
    if (queue !== null) {
      if (queue.emptyText !== "") {
        article.appendChild(empty(queue.emptyText));
      }
      if (queue.first.length > 0 || queue.rest.length > 0) {
        const list = h("ol", { class: "segments train-queue" });
        for (const segment of queue.first) {
          list.appendChild(buildQueueSegment(segment, rctx));
        }
        if (queue.rest.length > 0) {
          const pagerNode = pager(
            view.ui,
            `segments:${target.project}:${target.target}`,
            queue.rest,
            (segment) => buildQueueSegment(segment, rctx),
            0,
            SEGMENT_STEP,
          );
          pagerNode.setAttribute(
            "data-render-key",
            `pager:segments:${target.project}:${target.target}`,
          );
          list.appendChild(pagerNode);
        }
        article.appendChild(list);
      }
    }
  }
  return article;
}

function buildTrainGroupNodes(group, targetNodes) {
  const nodes = [];
  if (group.heading !== "") {
    nodes.push(
      h(
        "h3",
        { class: "group-title" },
        h("span", { class: "train-project", title: group.heading }, raw(group.heading)),
      ),
    );
  }
  if (group.unavailableOnly) {
    nodes.push(empty(group.unavailableText));
  } else {
    if (group.staleText !== "") {
      nodes.push(
        h("p", { class: "notice trains-stale", data: { tone: "warn" } }, group.staleText),
      );
    }
    if (group.unavailableText !== "") {
      nodes.push(
        h(
          "p",
          { class: "notice trains-unavailable", data: { tone: "warn" } },
          group.unavailableText,
        ),
      );
    }
    if (group.fleetErrorText !== "") {
      nodes.push(
        h("p", { class: "notice trains-error", data: { tone: "warn" } }, group.fleetErrorText),
      );
    }
    if (group.emptyTrainsText !== "" && group.targets.length === 0 && group.idleText === "") {
      nodes.push(empty(group.emptyTrainsText));
    }
    for (const node of targetNodes) {
      nodes.push(node);
    }
    if (group.idleText !== "") {
      nodes.push(
        h("p", { class: "muted train-idle", title: group.idleTitle }, group.idleText),
      );
    }
    for (const line of group.reportErrors) {
      nodes.push(h("p", { class: "muted trains-report-error" }, line));
    }
    if (group.reportErrorText !== "") {
      nodes.push(
        h("p", { class: "notice trains-error", data: { tone: "warn" } }, group.reportErrorText),
      );
    }
  }
  return nodes;
}

function buildTrainGroup(group, view, rctx) {
  const targets = group.targets.map((target) => buildTrainTarget(target, view, rctx));
  return h(
    "div",
    { class: "train-group", "data-render-key": `train-group:${group.project}` },
    buildTrainGroupNodes(group, targets),
  );
}

function buildTrainSummaryGroup(group) {
  const targets = group.targets.map((target) => buildTrainLine(target));
  return h(
    "div",
    { class: "train-group", "data-render-key": `train-group:${group.project}` },
    buildTrainGroupNodes(group, targets),
  );
}

function buildRecentLandings(snapshot, view, rctx) {
  const summary = h(
    "span",
    { class: "group-summary trains-report-heading" },
    h("strong", null, snapshot.heading),
    snapshot.totalText !== ""
      ? h("span", { class: "muted report-window" }, snapshot.totalText)
      : null,
  );
  const details = expandableDisclosure(
    view.ui,
    "trains:recent-landings",
    summary,
    () => {
      if (snapshot.items.length === 0) {
        return empty(snapshot.emptyText);
      }
      const list = h("ul", { class: "landings" });
      for (const item of snapshot.items) {
        list.appendChild(
          h(
            "li",
            { class: "train-landing", "data-render-key": item.key },
            item.issue !== ""
              ? h(
                  "span",
                  { class: "train-landing-tag" },
                  addFocusKey(ref({ issue: item.issue }, rctx), item.issueFocusKey),
                )
              : h(
                  "span",
                  { class: "train-landing-tag", title: item.tagText },
                  raw(item.tagText),
                ),
            h(
              "span",
              { class: "landing-where muted", title: item.whereTitle },
              raw(item.whereText),
            ),
            item.checkPr !== null
              ? h(
                  "span",
                  { class: "train-landing-segment" },
                  addFocusKey(pullRef(item.project, item.checkPr), item.prFocusKey),
                )
              : h(
                  "span",
                  { class: "train-landing-segment", title: item.segmentTitle },
                  raw(item.segmentText),
                ),
            h("span", { class: "train-landing-time" }, timeNode(item.landed, "—")),
            h(
              "span",
              { class: "train-landing-duration muted nowrap", title: item.durationTitle || null },
              item.durationText,
            ),
          ),
        );
      }
      return list;
    },
    "trains-report",
  );
  return h(
    "div",
    { class: "trains-report", "data-render-key": "trains-report" },
    details,
  );
}

function buildTrains(snapshot, view) {
  const rctx = { single: snapshot.single, project: snapshot.refProject };
  const body = [];
  if (snapshot.mode === "empty") {
    body.push(empty(snapshot.emptyText));
  } else if (snapshot.mode === "unavailable") {
    body.push(empty(snapshot.unavailableText));
  } else {
    if (snapshot.single) {
      for (const group of snapshot.groups) {
        body.push(buildTrainGroup(group, view, rctx));
      }
    } else {
      const list = pager(
        view.ui,
        "trains",
        snapshot.groups,
        (group) => buildTrainGroup(group, view, rctx),
        TRAIN_GROUPS_INITIAL,
        TRAIN_GROUPS_STEP,
      );
      list.setAttribute("data-render-key", "pager:trains");
      body.push(list);
    }
    body.push(buildRecentLandings(snapshot.recentLandings, view, rctx));
  }
  const section = panel(
    snapshot.title,
    { id: "trains", class: "panel-trains now-block" },
    body,
  );
  section.setAttribute("data-render-key", "panel:trains");
  return section;
}

function buildTrainsSummary(snapshot, view) {
  const body = [];
  if (snapshot.mode === "empty") {
    body.push(empty(snapshot.emptyText));
  } else if (snapshot.mode === "unavailable") {
    body.push(empty(snapshot.unavailableText));
  } else {
    if (snapshot.single) {
      for (const group of snapshot.groups) {
        body.push(buildTrainSummaryGroup(group));
      }
    } else {
      const list = pager(
        view.ui,
        "trains-summary",
        snapshot.groups,
        (group) => buildTrainSummaryGroup(group),
        TRAIN_GROUPS_INITIAL,
        TRAIN_GROUPS_STEP,
      );
      list.setAttribute("data-render-key", "pager:trains-summary");
      body.push(list);
    }
  }
  const section = panel(
    snapshot.title,
    {
      id: "trains",
      class: "panel-trains now-block",
      aside: navButton("trains:open-work", t("Details"), view, "work", "trains"),
    },
    body,
  );
  section.setAttribute("data-render-key", "panel:trains");
  return section;
}

export function trainsBlock(model, ctx) {
  const view = isObject(ctx) ? ctx : {};
  const trains = trainsSnapshot(model, view);
  return {
    key: "trains",
    signature: stableSignature(trains),
    build: () => buildTrains(trains, view),
  };
}

// ---- Agent anomalies summary ------------------------------------------------

function anomalyGroupTier(group) {
  if (group.recipients.length === 0) {
    return 0;
  }
  return group.age === "stalled" ? 1 : 2;
}

function anomalyGroupRows(root) {
  const groups = objectList(root.anomalyGroups).map((group) => {
    const recipients = Array.isArray(group.recipients)
      ? group.recipients.filter((entry) => typeof entry === "string" && entry !== "")
      : [];
    const items = Array.isArray(group.items) ? group.items : [];
    const project = text(group.project);
    const kind = text(group.kind);
    const age = typeof group.age === "string" && group.age !== "" ? group.age : "unknown";
    const key =
      text(group.key) || `${project}|${kind}|${recipients.join(",") || "unassigned"}`;
    return { key, project, kind, recipients, itemCount: items.length, age };
  });
  groups.sort(
    (left, right) =>
      anomalyGroupTier(left) - anomalyGroupTier(right) ||
      right.itemCount - left.itemCount ||
      compareText(left.key, right.key),
  );
  return groups;
}

function anomaliesSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const single = Boolean(root.ctx && root.ctx.single);
  const anomalies = objectList(root.anomalies);
  const hasAnomalies = anomalies.length > 0;
  const groups = anomalyGroupRows(root);
  const shown = hasAnomalies ? groups.slice(0, ANOMALY_GROUPS_SHOWN) : [];
  const more = hasAnomalies ? groups.length - shown.length : 0;
  const summary = isObject(root.anomalySummary) ? root.anomalySummary : null;
  const windows = summary && isObject(summary.windows) ? summary.windows : null;
  const week = windows && isObject(windows["7d"]) ? windows["7d"] : null;
  const weekText = week
    ? t(
        "Last 7 days: {raised} raised · {cleared} cleared · {dismissed} dismissed · {recurring} recurring",
        {
          raised: num(countValue(week.raised)),
          cleared: num(countValue(week.cleared)),
          dismissed: num(countValue(week.dismissed)),
          recurring: num(countValue(week.recurring)),
        },
      )
    : null;
  return {
    locale: currentLocale(view),
    single,
    count: anomalies.length,
    title: t("Agent anomalies"),
    note: t("Handled by agent sessions, not by you."),
    emptyText: t("No active anomalies."),
    auditLabel: t("Audit"),
    moreLabel: more > 0 ? t("{n} more groups", { n: num(more) }) : "",
    more,
    hasAnomalies,
    weekText,
    groups: shown.map((group) => ({
      key: `anomaly-group:${group.project}:${group.kind}:${group.recipients.join(",") || "unassigned"}`,
      kindText: t(anomalyKindName(group.kind)),
      countText: num(group.itemCount),
      projectBadge: !single && group.project !== "" ? group.project : "",
      handledText:
        group.recipients.length > 0
          ? t("handled by {names}", {
              names: group.recipients.join(t(", ")),
            })
          : "",
      unassignedText: group.recipients.length === 0 ? t("unassigned") : "",
      ageText: t(group.age),
      ageTone: group.age === "stalled" ? "warn" : "info",
    })),
  };
}

function auditLinkButton(key, label, view) {
  return h(
    "button",
    {
      type: "button",
      class: "link",
      data: { key },
      "data-render-key": key,
      "data-focus-key": key,
      onclick: () => {
        if (view && typeof view.navigate === "function") {
          view.navigate("audit", "anomalies");
        }
      },
    },
    label,
  );
}

function buildAnomalies(snapshot, ctx) {
  const view = isObject(ctx) ? ctx : {};
  const children = [h("p", { class: "muted panel-note" }, snapshot.note)];
  if (snapshot.hasAnomalies) {
    children.push(
      h(
        "ul",
        { class: "anomaly-groups" },
        snapshot.groups.map((group) =>
          h(
            "li",
            { "data-render-key": group.key },
            h("span", { class: "anomaly-kind" }, group.kindText),
            h("span", { class: "count" }, group.countText),
            group.projectBadge !== ""
              ? h("span", { class: "project", title: group.projectBadge }, raw(group.projectBadge))
              : null,
            group.handledText !== ""
              ? h("span", { class: "muted" }, group.handledText)
              : tag(group.unassignedText, "warn", "alert"),
            tag(group.ageText, group.ageTone),
          ),
        ),
      ),
    );
  } else {
    children.push(empty(snapshot.emptyText));
  }
  if (snapshot.more > 0) {
    children.push(
      h(
        "p",
        { class: "more-line" },
        auditLinkButton("anomalies:more-groups", snapshot.moreLabel, view),
      ),
    );
  }
  if (snapshot.weekText !== null) {
    children.push(h("p", { class: "muted anomaly-week" }, snapshot.weekText));
  }
  const section = panel(
    snapshot.title,
    {
      id: "anomalies-now",
      count: snapshot.count,
      class: "panel-anomalies now-block",
      aside: auditLinkButton("anomalies:open-audit", snapshot.auditLabel, view),
    },
    ...children,
  );
  section.setAttribute("data-render-key", "panel:anomalies-now");
  return section;
}

// ---- Latest -----------------------------------------------------------------

function eventTime(value) {
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : Number.NaN;
  }
  return parseTime(value);
}

function refItemOf(item) {
  const entry = isObject(item) ? item : {};
  return {
    issue: text(entry.issue),
    title: text(entry.title),
    id: entry.id === undefined ? null : entry.id,
    kind: text(entry.kind),
    status: text(entry.status),
  };
}

function activityEventSnapshot(event, index, hasLastSeen, lastSeen) {
  const kind = text(event.kind);
  const parsedAt = eventTime(event.at);
  const at = Number.isFinite(parsedAt) ? parsedAt : null;
  const base = {
    type: "event",
    kind,
    at,
    clock: clockTime(at === null ? Number.NaN : at),
    timeTitle: at === null ? "" : absTime(at),
    datetime: at === null ? "" : new Date(at).toISOString(),
    fresh: Boolean(hasLastSeen && at !== null && at > lastSeen),
  };
  if (kind === "unit") {
    const unit = isObject(event.unit) ? event.unit : {};
    const item = isObject(unit.item) ? unit.item : {};
    const status = text(unit.status) || text(item.status);
    return {
      ...base,
      key: `activity:unit:${itemKeyOf(unit)}`,
      description: {
        type: "unit",
        refItem: refItemOf(item),
        status,
        statusText: statusText(status),
        session: text(unit.session),
      },
    };
  }
  if (kind === "finished") {
    const entry = isObject(event.entry) ? event.entry : {};
    const item = isObject(entry.item) ? entry.item : {};
    const status = text(item.status);
    const isTask = text(item.kind) === "task";
    return {
      ...base,
      key: `activity:finished:${itemKeyOf(entry)}`,
      description: {
        type: "finished",
        refItem: refItemOf(item),
        isTask,
        taskLabel: isTask ? t("task") : "",
        status,
        statusText: statusText(status),
      },
    };
  }
  if (kind === "decision") {
    const decision = isObject(event.decision) ? event.decision : {};
    const category = text(decision.category);
    const isUser = category === "user" || (category === "" && decision.source === "user");
    const question = text(decision.question);
    return {
      ...base,
      key: `activity:decision:${text(decision.project)}:${idText(decision.id)}`,
      description: {
        type: "decision",
        label: t(isUser ? "User decision" : "Agent decision"),
        tone: isUser ? "user" : "info",
        iconName: isUser ? "user" : "bot",
        question,
        questionHtml: htmlText(decision.question_html),
        title: question,
      },
    };
  }
  if (kind === "needs") {
    const pending = isObject(event.pending) ? event.pending : {};
    const question = text(pending.question);
    return {
      ...base,
      key: `activity:needs:${text(pending.project)}:${idText(pending.id)}`,
      description: {
        type: "needs",
        label: t("Needs you"),
        tone: "critical",
        iconName: "stop",
        question,
        questionHtml: htmlText(pending.question_html),
      },
    };
  }
  if (kind === "anomaly") {
    const anomaly = isObject(event.anomaly) ? event.anomaly : {};
    return {
      ...base,
      key: `activity:anomaly:${text(anomaly.project)}:${idText(anomaly.id)}`,
      description: {
        type: "anomaly",
        label: t("Anomaly"),
        tone: "info",
        iconName: null,
        kindText: t(anomalyKindName(anomaly.kind)),
      },
    };
  }
  return {
    ...base,
    key: `activity:${kind || "event"}:${index}`,
    description: { type: "raw", text: kind },
  };
}

function activitySnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const lastSeenRaw = Number(view.lastSeen);
  const lastSeen = Number.isFinite(lastSeenRaw) && lastSeenRaw > 0 ? lastSeenRaw : 0;
  const hasLastSeen = lastSeen > 0;
  const events = Array.isArray(root.activity)
    ? root.activity.slice(0, ACTIVITY_LIMIT)
    : [];
  const items = [];
  let entries = 0;
  let sawOld = false;
  for (let index = 0; index < events.length; index += 1) {
    const event = events[index];
    if (!isObject(event)) {
      continue;
    }
    const item = activityEventSnapshot(event, index, hasLastSeen, lastSeen);
    const old = hasLastSeen && item.at !== null && item.at <= lastSeen;
    if (!sawOld && old) {
      if (entries > 0) {
        items.push({
          type: "divider",
          key: "activity:divider",
          text: t("Earlier than your last visit"),
        });
      }
      sawOld = true;
    }
    items.push(item);
    entries += 1;
  }
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    lastSeen,
    title: t("Latest"),
    emptyText: t("Nothing recorded yet."),
    items,
  };
}

function buildActivityDescription(description, item, rctx) {
  const kind = description.type;
  if (kind === "unit") {
    return [
      addFocusKey(ref(description.refItem, rctx), `activity-issue:${item.key}`),
      pill(description.status),
      h("span", { class: "muted" }, raw(description.session)),
    ];
  }
  if (kind === "finished") {
    return [
      addFocusKey(ref(description.refItem, rctx), `activity-issue:${item.key}`),
      description.isTask
        ? h("span", { class: "muted" }, description.taskLabel)
        : null,
      pill(description.status),
    ];
  }
  if (kind === "decision") {
    return [
      tag(description.label, description.tone, description.iconName),
      h(
        "span",
        { class: "activity-text rich-inline", title: description.title },
        markup(description.questionHtml, description.question),
      ),
    ];
  }
  if (kind === "needs") {
    return [
      tag(description.label, description.tone, description.iconName),
      h(
        "span",
        { class: "activity-text rich-inline" },
        markup(description.questionHtml, description.question),
      ),
    ];
  }
  if (kind === "anomaly") {
    return [
      tag(description.label, description.tone),
      h("span", { class: "activity-text" }, description.kindText),
    ];
  }
  return [h("span", { class: "activity-text" }, raw(description.text))];
}

function buildActivityItem(item, rctx) {
  if (item.type === "divider") {
    return h(
      "li",
      { class: "activity-divider", "data-render-key": item.key },
      item.text,
    );
  }
  return h(
    "li",
    {
      class: "activity",
      "data-render-key": item.key,
      data: { fresh: String(Boolean(item.fresh)) },
    },
    h(
      "time",
      {
        class: "muted",
        datetime: item.datetime || null,
        title: item.timeTitle,
      },
      item.clock,
    ),
    h(
      "span",
      { class: "activity-body" },
      buildActivityDescription(item.description, item, rctx),
    ),
  );
}

function buildActivity(snapshot, model, ctx) {
  const rctx = displayContext(model, ctx);
  const children = snapshot.items.length > 0
    ? [
        h(
          "ul",
          { class: "activities" },
          snapshot.items.map((item) => buildActivityItem(item, rctx)),
        ),
      ]
    : [empty(snapshot.emptyText)];
  const section = panel(
    snapshot.title,
    { id: "activity", class: "panel-activity now-block" },
    ...children,
  );
  section.setAttribute("data-render-key", "panel:activity");
  return section;
}

// ---- view -------------------------------------------------------------------

export const nowView = {
  key: "now",
  label: "Now",
  usesObserve: true,
  badge(model) {
    const root = isObject(model) ? model : null;
    if (!root) {
      return null;
    }
    const attention = objectList(root.attention);
    if (attention.length === 0) {
      return null;
    }
    const critical = attention.some((item) => item.tone === "critical");
    const count = attention.reduce((sum, item) => {
      const value = item.count;
      return sum + (Number.isInteger(value) && value > 0 ? value : 1);
    }, 0);
    return {
      text: num(count),
      label: t("{n} attention items", { n: num(count) }),
      tone: critical ? "critical" : "warn",
    };
  },
  blocks(model, ctx) {
    const view = isObject(ctx) ? ctx : {};
    const banner = bannerSnapshot(model, view);
    const needs = needsSnapshot(model, view);
    const flow = flowSnapshot(model, view);
    const flight = flightSnapshot(model, view);
    const tasks = tasksSnapshot(model, view);
    const queue = queueSnapshot(model, view);
    const sessions = sessionsSnapshot(model, view);
    const trains = trainsSummarySnapshot(model, view);
    const anomalies = anomaliesSnapshot(model, view);
    const activity = activitySnapshot(model, view);
    return [
      {
        key: "banner",
        signature: stableSignature(banner),
        build: () => buildBanner(banner, model, view),
      },
      {
        key: "needs",
        signature: stableSignature(needs),
        build: () => buildNeeds(needs, model, view),
      },
      {
        key: "flow",
        signature: stableSignature(flow),
        build: () => buildFlow(flow, view),
      },
      {
        key: "flight",
        group: "main",
        signature: stableSignature(flight),
        build: () => buildFlight(flight, model, view),
      },
      {
        key: "tasks",
        group: "main",
        signature: stableSignature(tasks),
        build: () => buildTasks(tasks, model, view),
      },
      {
        key: "queue",
        group: "main",
        signature: stableSignature(queue),
        build: () => buildQueue(queue, model, view),
      },
      {
        key: "trains",
        group: "side",
        signature: stableSignature(trains),
        build: () => buildTrainsSummary(trains, view),
      },
      {
        key: "anomalies",
        group: "side",
        signature: stableSignature(anomalies),
        build: () => buildAnomalies(anomalies, view),
      },
      {
        key: "activity",
        group: "side",
        signature: stableSignature(activity),
        build: () => buildActivity(activity, model, view),
      },
      {
        key: "sessions",
        group: "side",
        signature: stableSignature(sessions),
        build: () => buildSessions(sessions, model, view),
      },
    ];
  },
};
