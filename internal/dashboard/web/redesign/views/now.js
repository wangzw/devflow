// "Now": what needs the supervisor, and whether work is flowing.

import { locale, t } from "/shared/i18n.js";
import {
  STAGES,
  absTime,
  disclosure,
  dur,
  h,
  icon,
  num,
  pager,
  panel,
  parseTime,
  plural,
  raw,
  ref,
  since,
  tag,
  truncate,
} from "/shared/ui.js";
import { stableSignature } from "../patch.js";
import { displayContext, messageText } from "./units.js";

const NEEDS_OPEN = 3;
const NEEDS_PAGE = 10;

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
    ];
  },
};
