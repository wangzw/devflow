// "Now": what needs the supervisor, and whether work is flowing.

import { locale, t, tn } from "/shared/i18n.js";
import {
  STAGES,
  absTime,
  breakdownText,
  disclosure,
  dur,
  empty,
  h,
  icon,
  issueLabel,
  num,
  pager,
  panel,
  parseTime,
  plural,
  progressBar,
  raw,
  ref,
  since,
  tag,
  truncate,
} from "/shared/ui.js";
import { stableSignature } from "../patch.js";
import {
  displayContext,
  messageText,
  taskUnitRow,
  unitRow,
  unitTableHead,
  waitLine,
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
    const noteText = parts.length > 0 ? parts.join(" · ") : t("no unit is moving");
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
      return {
        key,
        tone: item.tone === "critical" ? "critical" : "warn",
        label: messageText(item.label),
        target: {
          view: text(target.view),
          anchor:
            target.anchor === null || target.anchor === undefined
              ? ""
              : String(target.anchor),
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
      note.appendChild(h("span", null, " · ", t("last landing"), " "));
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
          onclick: () => {
            if (item.target.view !== "" && view && typeof view.navigate === "function") {
              view.navigate(item.target.view, item.target.anchor, { keepUrl: true });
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
    nodes.push(h("p", { class: "need-context" }, raw(context)));
  }
  const fields = [];
  const options = Array.isArray(pending.options) ? pending.options : [];
  if (options.length > 0) {
    fields.push(
      h(
        "div",
        null,
        h("dt", null, t("Options")),
        h("dd", null, h("ol", null, options.map((option) => h("li", null, raw(option))))),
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
        h("dd", null, raw(recommendation)),
      ),
    );
  }
  const raisedChildren = [raw(pending.raised_by) || t("unknown")];
  if (isObject(pending.item)) {
    raisedChildren.push(
      " · ",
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
        context: text(pending.context),
        options: Array.isArray(pending.options) ? pending.options.map(text) : [],
        recommendation: text(pending.recommendation),
        raisedBy: text(pending.raised_by),
        waiting: waitingDuration(pending, root.now),
        waitingTitle: at === null ? "" : absTime(at),
        raisedAt: at === null ? "" : new Date(at).toISOString(),
        item: isObject(pending.item)
          ? {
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
  const node = disclosure(ui, key, summary, body, { class: "group-toggle" });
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
  node.addEventListener("toggle", (event) => {
    const target = event && event.currentTarget && event.currentTarget.nodeType === 1
      ? event.currentTarget
      : node;
    const liveToggle = target.querySelector("summary");
    if (liveToggle) {
      liveToggle.setAttribute("aria-expanded", String(Boolean(target.open)));
    }
  });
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
        h("h3", { class: "need-question" }, raw(pending.question) || t("Pending item")),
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
        const question = truncate(text(pending.question), 120);
        return foldedNeed(
          view.ui,
          key,
          h(
            "span",
            { class: "need-summary" },
            needHead(pending, rctx),
            h(
              "span",
              { class: "need-line", title: text(pending.question) },
              raw(question) || t("Pending item"),
            ),
          ),
          () =>
            h(
              "div",
              { class: "need need-folded" },
              h(
                "h3",
                { class: "need-question" },
                raw(pending.question) || t("Pending item"),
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
        t("Answer in any session; the session records your decision."),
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
  const finishedUnits = objectList(root.finishedUnits);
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
        const ready = stageUnits.filter((unit) => unit.ready === true).length;
        const waiting = stageUnits.length - ready;
        const decisions = stageUnits.filter(
          (unit) => Array.isArray(unit.pending) && unit.pending.length > 0,
        ).length;
        const parts = [
          t("{n} ready", { n: num(ready) }),
          t("{n} waiting on dependencies", { n: num(waiting) }),
        ];
        if (decisions > 0) {
          parts.push(t("{n} on a decision", { n: num(decisions) }));
        }
        note = parts.join(" · ");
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
        note = parts.join(" · ");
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
        note = parts.length > 0 ? parts.join(" · ") : t("Nothing ready");
      }
    }
    cells.push({
      key: stage.key,
      label: t(stage.label),
      count: num(stageUnits.length),
      warn,
      note,
    });
  }
  const landedToday = Number.isFinite(root.landedToday) ? root.landedToday : 0;
  cells.push({
    key: "done",
    label: t("Landed today"),
    count: num(landedToday),
    warn: false,
    note: t("{units} finished in 7 days", {
      units: plural(finishedUnits.length, "unit"),
    }),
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
        h("span", { class: "flow-arrow", "aria-hidden": "true" }, icon("chevron")),
      );
    }
    const key = `flow:${cell.key}`;
    const data = { stage: cell.key, key };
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

const UNIT_STATUS_ORDER = [
  ["done", "Done"],
  ["ready", "Ready to land"],
  ["in-review", "In review"],
  ["in-progress", "In progress"],
  ["queued", "Queued"],
  ["other", "Other"],
];

function unitStatusText(units) {
  if (!Array.isArray(units) || units.length === 0) {
    return "";
  }
  const tally = {};
  for (const unit of units) {
    let key = unitStageKey(unit);
    if (key === "withdrawn") {
      key = "done";
    }
    if (!UNIT_STATUS_ORDER.some(([entryKey]) => entryKey === key)) {
      key = "other";
    }
    tally[key] = (tally[key] || 0) + 1;
  }
  const parts = [];
  for (const [key, label] of UNIT_STATUS_ORDER) {
    if (tally[key]) {
      parts.push(`${num(tally[key])} ${t(label)}`);
    }
  }
  return parts.length > 0
    ? t("Unit status: {summary}", { summary: parts.join(", ") })
    : "";
}

function blockedUnitCount(units) {
  const seen = new Set();
  let count = 0;
  for (const unit of units) {
    const entry = isObject(unit) ? unit : {};
    const blocked = Array.isArray(entry.blocked) ? entry.blocked : [];
    if (blocked.length === 0) {
      continue;
    }
    const key = unitSigKey(entry);
    if (!seen.has(key)) {
      seen.add(key);
      count += 1;
    }
  }
  return count;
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
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: units.length,
    pager: pageState(view, "flight"),
    showLink: units.length > FLIGHT_INITIAL,
    rows: units.map((unit) => unitDisplaySignature(unit, rctx, view, true)),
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
    icon("arrow"),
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
  const progressLabel = `${breakdown}; ${t("{landed} of {total} landed", {
    landed: num(landed),
    total: num(total),
  })}`;
  const statusText = unitStatusText(all);
  const blocked = blockedUnitCount(all);
  const blockedText = blocked > 0 ? t("{n} blocked", { n: num(blocked) }) : "";
  const stepsLeft = numberValue(entry.stepsLeft);
  const stepsText = stepsLeft > 0
    ? tn(stepsLeft, "{n} dependency step to go", "{n} dependency steps to go")
    : "";
  const waits = Array.isArray(entry.waits) ? entry.waits.filter(isObject) : [];
  return {
    key,
    project: text(entry.project),
    item,
    owner: text(entry.owner),
    all,
    counts,
    breakdown,
    landed,
    total,
    landedText,
    progressLabel,
    statusText,
    blocked,
    blockedText,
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
  const statusText = unitStatusText(rootUnits);
  const blocked = blockedUnitCount(rootUnits);
  const blockedText = blocked > 0 ? t("{n} blocked", { n: num(blocked) }) : "";
  const openCount = rootUnits.length;
  return {
    key: "task:root",
    rootUnits,
    all: mergeRootUnits(root),
    counts,
    breakdown,
    statusText,
    blocked,
    blockedText,
    openCount,
    openText: t("{n} open", { n: num(openCount) }),
    open: Boolean(uiGet(view, "task:root", false)),
  };
}

function taskRowSnapshot(display, rctx, view) {
  return {
    key: display.key,
    project: display.project,
    item: itemSignature(display.item),
    owner: display.owner,
    open: display.open,
    breakdown: display.breakdown,
    progressLabel: display.progressLabel,
    landedText: display.landedText,
    statusText: display.statusText,
    blocked: display.blocked,
    blockedText: display.blockedText,
    stepsLeft: display.stepsLeft,
    stepsText: display.stepsText,
    waits: display.waits.map((wait) => waitSignature(wait, rctx)),
    all: display.all.map((unit) => unitDisplaySignature(unit, rctx, view, false)),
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
    statusText: display.statusText,
    blocked: display.blocked,
    blockedText: display.blockedText,
    all: display.all.map((unit) => unitDisplaySignature(unit, rctx, view, false)),
    allCount: display.all.length,
  };
}

function tasksSnapshot(model, ctx) {
  const root = isObject(model) ? model : {};
  const view = isObject(ctx) ? ctx : {};
  const rctx = displayContext(root, view);
  const tasks = sortTasks(objectList(root.tasks));
  const hasRoot = objectList(root.rootUnits).length > 0;
  const rows = tasks.map((task) => taskRowSnapshot(taskDisplay(task, rctx, view), rctx, view));
  if (hasRoot) {
    rows.push(rootRowSnapshot(rootDisplay(root, view), rctx, view));
  }
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: tasks.length,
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
  const project = display.project !== ""
    ? h("span", { class: "project", title: display.project }, raw(display.project))
    : null;
  const head = h(
    "div",
    {
      class: "task-head",
      onclick: (event) => taskHeadClick(event, key, ctx, unitsFn, rctx),
    },
    toggle,
    h("span", { class: "task-ref" }, addFocusKey(ref(item, rctx), `task-issue:${key}`)),
    h("span", { class: "task-title", title }, raw(title) || t("Untitled task")),
    !rctx.single ? project : null,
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
    display.statusText !== ""
      ? h("span", { class: "task-status-breakdown" }, display.statusText)
      : null,
    display.blockedText !== ""
      ? h("span", { class: "badge blocked-count" }, display.blockedText)
      : null,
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
    display.statusText !== ""
      ? h("span", { class: "task-status-breakdown" }, display.statusText)
      : null,
    display.blockedText !== ""
      ? h("span", { class: "badge blocked-count" }, display.blockedText)
      : null,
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
  return {
    locale: currentLocale(view),
    single: Boolean(root.ctx && root.ctx.single),
    count: groups.queued.length,
    aside: t("Queued units, in the order their dependencies allow"),
    ready: {
      rows: groups.ready.map(row),
      pager: pageState(view, "queue:ready"),
    },
    next: {
      rows: groups.next.map(row),
      pager: pageState(view, "queue:next"),
    },
    later: {
      rows: groups.later.map(row),
      pager: pageState(view, "queue:later"),
      open: Boolean(uiGet(view, "queue:later", false)),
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
      "Ready to start",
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

// ---- view -------------------------------------------------------------------

export const nowView = {
  key: "now",
  label: "Now",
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
    const count = attention.length;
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
        signature: stableSignature(flight),
        build: () => buildFlight(flight, model, view),
      },
      {
        key: "tasks",
        signature: stableSignature(tasks),
        build: () => buildTasks(tasks, model, view),
      },
      {
        key: "queue",
        signature: stableSignature(queue),
        build: () => buildQueue(queue, model, view),
      },
    ];
  },
};
