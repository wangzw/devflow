// The timeline region, and the time range and playback bars above it.

import { ANOMALY_KIND_NAMES } from "/shared/anomaly-kinds.js";
import { hideTip, showTip } from "/shared/charts.js";
import { t, tc, tn } from "/shared/i18n.js";
import { absTime, clockTime, compact, dur, h, icon, issueHref, issueLabel, localDate, num, pager, raw } from "/shared/ui.js";
import {
  COUNT_LABELS,
  EVENT_LABELS,
  MARKER_LABELS,
  PHASE_LABELS,
  countsAt,
  markerBefore,
  phaseAt,
  sessionStateAt,
  waitPhrase,
} from "./model.js";

/** Zoom factors of the timeline, smallest first. */
export const ZOOMS = Object.freeze([1, 2, 4, 8, 16, 32]);

/** Replay speeds in minutes of replay per second, slowest first. */
export const SPEEDS = Object.freeze([1, 3, 10, 60]);

const MINUTE_MS = 60000;
const DAY_MS = 86400000;
const PRESETS = [[1, "Last day"], [7, "Last 7 days"], [31, "Last 31 days"]];
const SESSIONS_SHOWN = 6;
const UNITS_PAGE = 60;
const MARKS_LIMIT = 200;
const DENSITY_BINS = 160;
const TICK_PIXELS = 104;
const TICK_GAP_PIXELS = 4;
const LABEL_PIXELS = 292;
const STEP_MINUTES = [1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 4320, 10080];
const SHORT_PHASES = { "in-progress": "Implementing", review: "In review", rework: "Rework", approved: "Approved" };
const STATE_LABELS = {
  busy: "active",
  unknown: "unknown, service down",
  decision: "waiting for the user",
  none: "no telemetry",
  day: "daily summary only",
  deleted: "raw telemetry deleted",
};
const UI_ALL_SESSIONS = "timeline:all-sessions";
const UI_QUIET = "timeline:quiet";
const UI_SELECTED = "timeline:selected";
const UI_SCROLL = "timeline:scroll";
const PAGER_UNITS = "timeline:units";
const PAGER_QUIET = "timeline:quiet-units";

function pad(value) {
  return String(value).padStart(2, "0");
}

function clockText(ms) {
  const date = new Date(ms);
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ` +
    `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function inputText(ms) {
  const date = new Date(ms);
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function setAttr(node, name, value) {
  if (value === null) {
    if (node.hasAttribute(name)) {
      node.removeAttribute(name);
    }
  } else if (node.getAttribute(name) !== value) {
    node.setAttribute(name, value);
  }
}

function setText(node, value) {
  if (node.textContent !== value) {
    node.textContent = value;
  }
}

function text(value) {
  return value === null || value === undefined ? "" : String(value);
}

// ---- the time range and playback bars ------------------------------------------

/**
 * Builds the time range bar in roots.range and the playback bar in
 * roots.transport, both owned by the returned controls from then on.
 * options.actions is the page's action set (see app.js). Returns
 * {render(view), setTime(time), destroy()}: render(view) draws both bars
 * for a view snapshot (the range bar always, the playback bar only while
 * view.model is not null); setTime(time) updates only what follows the
 * playhead (the clock and the three counts) and is called several times a
 * second while playing; destroy() removes listeners and leaves the roots
 * empty. render runs after every change the bars show, so it updates in
 * place and leaves keyboard focus and the caret of a text field where they
 * are; a date or time field keeps what the user typed until the range it
 * shows changes. Apply reads the range again through actions.reload while
 * both fields hold what render wrote, and selects the typed range otherwise.
 */
export function createControls(roots, options) {
  const actions = options.actions;
  let current = null;
  let shownTime = Number.NaN;
  let shownModel = null;
  const written = { from: "", to: "" };

  const presets = PRESETS.map(([days, key]) => {
    const label = document.createTextNode("");
    const button = h("button", { type: "button", class: "seg" }, label);
    button.addEventListener("click", () => {
      const now = Date.now();
      actions.selectRange({ from: new Date(now - days * DAY_MS).toISOString(), to: new Date(now).toISOString() });
    });
    return { days, key, label, button };
  });
  const quick = h("span", { class: "segmented", role: "group" }, presets.map((preset) => preset.button));
  const fromInput = h("input", { type: "datetime-local", class: "rp-input", id: "range-from" });
  const toInput = h("input", { type: "datetime-local", class: "rp-input", id: "range-to" });
  const fromLabel = document.createTextNode("");
  const toLabel = document.createTextNode("");
  const applyLabel = document.createTextNode("");
  const apply = h("button", { type: "button", class: "tool" }, applyLabel);
  apply.addEventListener("click", () => {
    if (fromInput.value === written.from && toInput.value === written.to) {
      actions.reload();
      return;
    }
    const start = new Date(fromInput.value).getTime();
    const end = new Date(toInput.value).getTime();
    if (!Number.isFinite(start) || !Number.isFinite(end)) {
      return;
    }
    actions.selectRange({ from: new Date(start).toISOString(), to: new Date(end).toISOString() });
  });
  const note = h("span", { class: "muted rp-range-note" });
  roots.range.replaceChildren(
    quick,
    h("label", { class: "rp-field", for: "range-from" }, fromLabel, fromInput),
    h("label", { class: "rp-field", for: "range-to" }, toLabel, toInput),
    apply,
    note,
  );

  const prevLabel = document.createTextNode("");
  const prev = h("button", { type: "button", class: "tool rp-prev", id: "rp-prev" }, icon("chevron"), prevLabel);
  prev.addEventListener("click", () => actions.step(-1));
  const playLabel = document.createTextNode("");
  let playIcon = icon("play");
  const play = h("button", { type: "button", class: "tool rp-play", id: "rp-play" }, playIcon, playLabel);
  play.addEventListener("click", () => actions.toggle());
  const nextLabel = document.createTextNode("");
  const next = h("button", { type: "button", class: "tool", id: "rp-next" }, nextLabel, icon("chevron"));
  next.addEventListener("click", () => actions.step(1));
  const playback = h("span", { class: "tool-group", role: "group" }, prev, play, next);
  const speeds = SPEEDS.map((value) => {
    const label = document.createTextNode("");
    const button = h("button", { type: "button", class: "seg" }, label);
    button.addEventListener("click", () => actions.setSpeed(value));
    return { value, label, button };
  });
  const speedGroup = h("span", { class: "segmented", role: "group" }, speeds.map((speed) => speed.button));
  const clock = h("time", { class: "rp-clock", id: "rp-clock" });
  const counts = Object.keys(COUNT_LABELS).map((phase) => {
    const label = document.createTextNode("");
    const value = h("strong");
    const node = h("span", { class: "rp-count", data: { phase } }, h("i", { class: "dot", "aria-hidden": "true" }), label, " ", value);
    return { phase, label, value, node };
  });
  const countGroup = h("span", { class: "rp-counts", id: "rp-counts" }, counts.map((count) => count.node));
  const filter = h("input", { type: "search", class: "rp-input rp-unit-filter", id: "rp-unit-filter" });
  filter.addEventListener("input", () => actions.setUnitFilter({ text: filter.value }));
  const atPlayheadLabel = document.createTextNode("");
  const atPlayhead = h("button", { type: "button", class: "seg rp-chip", id: "rp-at-playhead" }, atPlayheadLabel);
  atPlayhead.addEventListener("click", () => {
    actions.setUnitFilter({ atPlayhead: !(current && current.unitFilter && current.unitFilter.atPlayhead) });
  });
  const zoomBy = (step) => {
    const index = ZOOMS.indexOf(current ? current.zoom : ZOOMS[0]);
    const target = ZOOMS[index + step];
    if (index !== -1 && target !== undefined) {
      actions.setZoom(target);
    }
  };
  const zoomOut = h("button", { type: "button", class: "tool" }, "−");
  zoomOut.addEventListener("click", () => zoomBy(-1));
  const zoomLevel = h("span", { class: "rp-zoom-level muted" });
  const zoomIn = h("button", { type: "button", class: "tool" }, "+");
  zoomIn.addEventListener("click", () => zoomBy(1));
  const zoomGroup = h("span", { class: "tool-group rp-zoom", role: "group" }, zoomOut, zoomLevel, zoomIn);
  const transport = [playback, speedGroup, clock, countGroup, h("span", { class: "rp-unit-tools" }, filter, atPlayhead), zoomGroup];

  function renderRange(view) {
    const model = view.model;
    const now = Date.now();
    const parsedFrom = Date.parse(view.from);
    const parsedTo = Date.parse(view.to);
    const from = model ? model.from : Number.isFinite(parsedFrom) ? parsedFrom : now - DAY_MS;
    const to = model ? model.to : Number.isFinite(parsedTo) ? parsedTo : now;
    const span = to - from;
    const reference = model ? model.now : now;
    for (const preset of presets) {
      const active = Math.abs(span - preset.days * DAY_MS) < MINUTE_MS && Math.abs(to - reference) < 5 * MINUTE_MS;
      setText(preset.label, t(preset.key));
      setAttr(preset.button, "aria-pressed", String(active));
    }
    setAttr(quick, "aria-label", t("Quick ranges"));
    const fromValue = inputText(from);
    const toValue = inputText(to);
    if (fromValue !== written.from) {
      fromInput.value = fromValue;
      written.from = fromValue;
    }
    if (toValue !== written.to) {
      toInput.value = toValue;
      written.to = toValue;
    }
    setAttr(fromInput, "max", inputText(now));
    setAttr(toInput, "max", inputText(now + MINUTE_MS));
    setText(fromLabel, t("From"));
    setText(toLabel, t("To"));
    setText(applyLabel, t("Apply"));
    setText(note, t("{d}, times in your local zone, at most 31 days", { d: dur(span / 1000) }));
  }

  function renderTransport(view) {
    if (!view.model) {
      if (roots.transport.firstChild) {
        roots.transport.replaceChildren();
      }
      shownModel = null;
      return;
    }
    if (playback.parentNode !== roots.transport) {
      roots.transport.replaceChildren(...transport);
    }
    setText(prevLabel, tc("playback", "Previous"));
    setAttr(prev, "title", t("Previous entry (Page Up)"));
    const playing = Boolean(view.playing);
    const iconName = playing ? "pause" : "play";
    if (!playIcon.classList.contains(`icon-${iconName}`)) {
      const replacement = icon(iconName);
      play.replaceChild(replacement, playIcon);
      playIcon = replacement;
    }
    setText(playLabel, t(playing ? "Pause" : "Play"));
    setAttr(play, "title", t("Play or pause (Space)"));
    setText(nextLabel, tc("playback", "Next"));
    setAttr(next, "title", t("Next entry (Page Down)"));
    setAttr(playback, "aria-label", t("Playback"));
    for (const speed of speeds) {
      setText(speed.label, t("{n}m/s", { n: speed.value }));
      setAttr(speed.button, "aria-pressed", String(view.speed === speed.value));
      setAttr(speed.button, "title", tn(speed.value, "{n} minute of replay per second", "{n} minutes of replay per second"));
    }
    setAttr(speedGroup, "aria-label", t("Replay speed"));
    for (const count of counts) {
      setText(count.label, t(COUNT_LABELS[count.phase]));
    }
    const unitFilter = view.unitFilter || { text: "", atPlayhead: false };
    const wanted = text(unitFilter.text);
    if (filter.value !== wanted) {
      filter.value = wanted;
    }
    setAttr(filter, "placeholder", t("Filter units by number or title"));
    setAttr(filter, "aria-label", t("Filter units by number or title"));
    setText(atPlayheadLabel, t("At the playhead"));
    setAttr(atPlayhead, "aria-pressed", String(Boolean(unitFilter.atPlayhead)));
    setAttr(atPlayhead, "title", t("Only units in progress, in review or approved at the playhead"));
    const index = ZOOMS.indexOf(view.zoom);
    setAttr(zoomOut, "aria-label", t("Zoom out"));
    setAttr(zoomOut, "aria-disabled", index <= 0 ? "true" : null);
    setText(zoomLevel, `${view.zoom}×`);
    setAttr(zoomIn, "aria-label", t("Zoom in"));
    setAttr(zoomIn, "aria-disabled", index === -1 || index >= ZOOMS.length - 1 ? "true" : null);
    setAttr(zoomGroup, "aria-label", t("Zoom"));
    if (view.model !== shownModel || view.time !== shownTime) {
      shownModel = view.model;
      updateTime(view.time);
    }
  }

  function updateTime(time) {
    const model = current && current.model;
    if (!model || !Number.isFinite(time)) {
      return;
    }
    shownTime = time;
    setText(clock, clockText(time));
    setAttr(clock, "datetime", new Date(time).toISOString());
    setAttr(clock, "title", absTime(time));
    const tally = countsAt(model, time);
    for (const count of counts) {
      setText(count.value, num(tally[count.phase]));
    }
  }

  return {
    render(view) {
      current = view;
      renderRange(view);
      renderTransport(view);
    },
    setTime(time) {
      updateTime(time);
    },
    destroy() {
      current = null;
      roots.range.replaceChildren();
      roots.transport.replaceChildren();
    },
  };
}

// ---- the timeline -----------------------------------------------------------------

// Ticks fall on round local clock times from local midnight, a day step on
// local midnights, about TICK_PIXELS apart.
function axisTicks(from, to, pixels) {
  const wanted = Math.max(2, pixels / TICK_PIXELS);
  const minutes = (to - from) / wanted / MINUTE_MS;
  const step = STEP_MINUTES.find((value) => value >= minutes) || STEP_MINUTES[STEP_MINUTES.length - 1];
  const ticks = [];
  const add = (at) => {
    const date = new Date(at);
    const midnight = date.getHours() === 0 && date.getMinutes() === 0;
    ticks.push({ at, label: step >= 1440 ? localDate(at) : clockTime(at), day: midnight ? localDate(at) : "" });
  };
  const start = new Date(from);
  start.setHours(0, 0, 0, 0);
  if (step >= 1440) {
    for (const day = start; day.getTime() <= to; day.setDate(day.getDate() + step / 1440)) {
      if (day.getTime() >= from) {
        add(day.getTime());
      }
    }
  } else {
    for (let at = start.getTime(); at <= to; at += step * MINUTE_MS) {
      if (at >= from) {
        add(at);
      }
    }
  }
  return ticks;
}

function summaryText(values) {
  return [
    tn(values.requests, "{n} model request", "{n} model requests", { n: num(values.requests) }),
    tn(values.toolCalls, "{n} tool call", "{n} tool calls", { n: num(values.toolCalls) }),
    tn(values.tokens.sum, "{n} token", "{n} tokens", { n: compact(values.tokens.sum) }),
  ].join(" · ");
}

// A day's totals with the failures among the model requests and tool calls,
// as the summary panel of the day states them.
function summaryFailuresText(values) {
  const requests = { n: num(values.requests), failed: num(values.errors) };
  const calls = { n: num(values.toolCalls), failed: num(values.toolFailures) };
  return [
    values.errors
      ? tn(values.requests, "{n} model request, {failed} failed", "{n} model requests, {failed} failed", requests)
      : tn(values.requests, "{n} model request, none failed", "{n} model requests, none failed", requests),
    values.toolFailures
      ? tn(values.toolCalls, "{n} tool call, {failed} failed", "{n} tool calls, {failed} failed", calls)
      : tn(values.toolCalls, "{n} tool call, none failed", "{n} tool calls, none failed", calls),
    tn(values.tokens.sum, "{n} token", "{n} tokens", { n: compact(values.tokens.sum) }),
  ].join(" · ");
}

// The date of a summary day as the service names it (its key, YYYY-MM-DD),
// written like the timeline's other dates; the browser's zone may put the
// day's start on the day before.
function serviceDate(day) {
  const [year, month, date] = String(day.day).split("-").map(Number);
  const noon = new Date(year, month - 1, date, 12).getTime();
  return localDate(Number.isFinite(noon) ? noon : day.start);
}

// How many lanes the pages up to and including the lane at index show.
function pageEnd(index) {
  return (Math.floor(index / UNITS_PAGE) + 1) * UNITS_PAGE;
}

function unitKeysOf(units) {
  return units.map((unit) => unit.key).join(",");
}

/**
 * Builds the timeline of model (a buildReplay result) in root, which it owns
 * until destroy. options: ui (a Map that keeps the region's view state, such
 * as pages shown and toggles, across a re-creation for a language switch;
 * the page clears it when it reads a new replay; the timeline's own keys and
 * the keys it gives shared/ui.js's pager begin "timeline:"), ctx (the issue
 * label context for shared/ui.js: {single: true, project}), actions (the
 * page's action set: the timeline calls seek, step, toggle, showTelemetry and
 * showDay), time, zoom, unitFilter ({text, atPlayhead}) and pinned (the
 * session chosen in the log, "" for none). Returns {setTime(time, flags),
 * setZoom(zoom), setUnitFilter(filter), pinSession(name), revealUnit(key),
 * focus(), destroy()}: setTime moves the playhead, follows it into view when
 * flags.follow is true and leaves the row labels alone when flags.labels is
 * false (the page passes false on the frames between label updates while
 * playing); setZoom ignores a zoom outside ZOOMS; revealUnit shows and marks
 * the lane of the unit with that key unless the unit filter hides it; focus
 * moves keyboard focus to the playhead slider; destroy keeps what has to
 * survive a re-creation in options.ui and removes listeners.
 */
export function createTimeline(root, model, options) {
  const opts = options && typeof options === "object" ? options : {};
  const ui = opts.ui instanceof Map ? opts.ui : new Map();
  const ctx = opts.ctx;
  const actions = opts.actions;
  const from = model.from;
  const to = model.to;
  const span = to > from ? to - from : 1;
  const clamp = (value) => Math.min(Math.max(value, from), to);
  const pct = (value) => ((clamp(value) - from) / span) * 100;
  const moment = absTime;
  const rangeText = (start, end) => `${moment(start)} – ${moment(end)}`;
  const tips = new WeakMap();
  const place = (node, start, end) => {
    node.style.setProperty("--x", pct(start).toFixed(4));
    if (end !== undefined) {
      node.style.setProperty("--w", Math.max(0, pct(end) - pct(start)).toFixed(4));
    }
    return node;
  };
  const tipped = (node, describe) => {
    node.dataset.tip = "";
    tips.set(node, describe);
    return node;
  };
  const lanes = new Map(model.sessions.map((lane) => [lane.name, lane]));
  const ranked = model.sessions
    .slice()
    .sort((a, b) => b.activity - a.activity || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));

  const initialFilter = opts.unitFilter && typeof opts.unitFilter === "object" ? opts.unitFilter : {};
  let zoom = ZOOMS.includes(opts.zoom) ? opts.zoom : ZOOMS[0];
  let filter = { text: text(initialFilter.text), atPlayhead: Boolean(initialFilter.atPlayhead) };
  let pinned = typeof opts.pinned === "string" ? opts.pinned : "";
  let time = Number.isFinite(opts.time) ? clamp(opts.time) : from;
  let allSessions = ui.get(UI_ALL_SESSIONS) === true;
  let showQuiet = ui.get(UI_QUIET) === true;
  let selected = typeof ui.get(UI_SELECTED) === "string" ? ui.get(UI_SELECTED) : "";
  let shownUnits = "";
  let shownSessions = "";

  const sessionLabels = new Map();
  const unitLabels = new Map();
  const quietLabels = new Map();

  const ticksLayer = h("div", { class: "rp-axis-ticks", "aria-hidden": "true" });
  const slider = h("div", {
    class: "rp-axis-head",
    role: "slider",
    tabindex: "0",
    "aria-orientation": "horizontal",
    "aria-valuemin": "0",
    "aria-valuemax": String(Math.round(span / 1000)),
    "data-focus-key": "timeline:playhead",
  });
  const axisTrack = h("div", { class: "rp-track rp-axis-track" }, ticksLayer, slider);
  const gridLayer = h("div", { class: "rp-gridlines" });
  const playhead = h("div", { class: "rp-playhead" });
  const overlay = h(
    "div",
    { class: "rp-overlay", "aria-hidden": "true" },
    gridLayer,
    model.gaps.map((gap) => place(h("div", { class: "rp-gapband" }, h("span", null, t("service not running"))), gap.start, gap.end)),
    playhead,
  );
  const sessionsSection = h("div", { class: "rp-section" });
  const marksSection = h("div", { class: "rp-section" });
  const unitsSection = h("div", { class: "rp-section" });
  const quietSection = h("div", { class: "rp-section" });
  const rows = h("div", { class: "rp-rows" }, sessionsSection, marksSection, unitsSection, quietSection);
  const canvas = h(
    "div",
    { class: "rp-canvas" },
    h(
      "div",
      { class: "rp-row rp-axis" },
      h(
        "div",
        { class: "rp-label rp-axis-label", title: `${absTime(from)} – ${absTime(to)}` },
        `${localDate(from)} ${clockTime(from)} – ${localDate(to)} ${clockTime(to)}`,
      ),
      axisTrack,
    ),
    rows,
    overlay,
  );
  // The scroll container is a focus stop of its own, so the rows scroll with
  // the arrow keys while the slider's arrow keys move the playhead.
  const scroller = h("div", { class: "rp-scroll", tabindex: "0", role: "group", "aria-label": t("Timeline rows") }, canvas);
  root.replaceChildren(scroller);

  // ---- rows ---------------------------------------------------------------------

  function replaceSection(section, nodes) {
    const active = document.activeElement;
    const key = active && active !== document.body && section.contains(active) ? active.getAttribute("data-focus-key") : null;
    section.replaceChildren(...nodes.filter(Boolean));
    if (key) {
      const target = section.querySelector(`[data-focus-key="${CSS.escape(key)}"]`);
      if (target) {
        target.focus({ preventScroll: true });
      }
    }
  }

  function group(title, count, note, extra) {
    return h(
      "div",
      { class: "rp-row rp-group" },
      h("div", { class: "rp-label" }, h("strong", null, title), h("span", { class: "count" }, count), extra || null),
      h("div", { class: "rp-track rp-group-track" }, h("span", { class: "muted" }, note)),
    );
  }

  function filtering() {
    return filter.text.trim() !== "" || filter.atPlayhead;
  }

  // The count beside a group's title: the total, or how many of it match
  // while a filter is set.
  function countText(shown, total) {
    return filtering() ? t("{n} of {total}", { n: num(shown), total: num(total) }) : num(total);
  }

  function matchesText(unit, needle) {
    const item = unit.item || {};
    return needle === "" || `${text(item.issue)} ${text(item.title)}`.toLowerCase().includes(needle);
  }

  function emptyRow(message) {
    return h("div", { class: "rp-row" }, h("div", { class: "rp-label muted" }, message), h("div", { class: "rp-track" }));
  }

  function openAt(lane, at) {
    const state = sessionStateAt(model, lane, at);
    if (state.kind === "busy") {
      actions.showTelemetry(lane.name, state.bucket.start, state.bucket.end);
    } else if (state.kind === "day") {
      actions.showDay(lane.name, state.day);
    }
  }

  function sessionRow(lane) {
    const state = h("button", { type: "button", class: "rp-state muted", "data-focus-key": `timeline:state:${lane.name}` });
    state.addEventListener("click", () => {
      if (state.getAttribute("aria-disabled") !== "true") {
        openAt(lane, time);
      }
    });
    sessionLabels.set(lane.name, { node: state, lane });
    const strip = h("div", { class: "rp-strip" });
    for (const entry of lane.pendings) {
      strip.appendChild(place(h("i", { class: "rp-fill", data: { kind: "decision" } }), entry.start, entry.end));
    }
    for (const entry of lane.waits) {
      strip.appendChild(place(h("i", { class: "rp-fill", data: { kind: "waiting" } }), entry.start, entry.end));
    }
    for (const gap of model.gaps) {
      strip.appendChild(place(h("i", { class: "rp-fill", data: { kind: "unknown" } }), gap.start, gap.end));
    }
    for (const run of lane.runs) {
      strip.appendChild(place(h("i", { class: "rp-busy", data: { level: String(run.level) } }), run.start, run.end));
    }
    for (const part of model.retention.deleted) {
      strip.appendChild(place(h("i", { class: "rp-fill", data: { kind: "deleted" } }, t("raw telemetry deleted")), part.start, part.end));
    }
    for (const day of lane.days) {
      strip.appendChild(place(h("i", { class: "rp-fill", data: { kind: "day" } }, summaryText(day.summary)), day.start, day.end));
    }
    const bars = h("div", { class: "rp-bars" });
    for (const entry of lane.pendings) {
      bars.appendChild(place(h("i", { class: "rp-span", data: { kind: "decision" } }), entry.start, entry.end));
    }
    for (const entry of lane.waits) {
      bars.appendChild(place(h("i", { class: "rp-span", data: { kind: "waiting" } }), entry.start, entry.end));
    }
    return h(
      "div",
      { class: "rp-row rp-session", data: { session: lane.name, dim: String(pinned !== "" && pinned !== lane.name) } },
      h("div", { class: "rp-label" }, h("strong", { class: "rp-name", title: lane.name }, raw(lane.name)), state),
      h("div", { class: "rp-track rp-session-track", data: { session: lane.name } }, strip, bars),
    );
  }

  function describeSession(lane, at) {
    const state = sessionStateAt(model, lane, at);
    if (state.kind === "busy") {
      const values = state.bucket.values;
      const parts = [
        tn(values.requests, "{n} model request", "{n} model requests", { n: num(values.requests) }),
        tn(values.toolCalls, "{n} tool call", "{n} tool calls", { n: num(values.toolCalls) }),
        t("{n}s active", { n: Math.round(values.activeSeconds) }),
        tn(values.tokens.sum, "{n} token", "{n} tokens", { n: compact(values.tokens.sum) }),
      ];
      if (values.errors) {
        parts.push(tn(values.errors, "{n} request error", "{n} request errors", { n: num(values.errors) }));
      }
      if (values.toolFailures) {
        parts.push(tn(values.toolFailures, "{n} tool failure", "{n} tool failures", { n: num(values.toolFailures) }));
      }
      if (state.wait) {
        parts.push(waitPhrase(state.wait, ctx));
      }
      return { title: `${rangeText(state.bucket.start, state.bucket.end)} · ${t("active")}`, text: parts.join(" · ") };
    }
    const title = moment(at);
    switch (state.kind) {
      case "day":
        return { title: serviceDate(state.day), text: summaryFailuresText(state.day.summary) };
      case "deleted":
        return { title, text: t("Raw telemetry deleted") };
      case "unknown":
        return { title, text: t("Unknown: the service was not running") };
      case "waiting":
        return { title, text: t("{what}: {reason}", { what: waitPhrase(state.wait, ctx), reason: text(state.wait.reason) || t("no reason") }) };
      case "decision":
        return { title, text: t("Waiting for the user's decision: {question}", { question: text(state.pending.question) }) };
      default:
        return { title, text: t("No telemetry received") };
    }
  }

  function unitRow(labels) {
    return (unit) => {
      const state = h("span", { class: "rp-phase-now" });
      labels.set(unit.key, { node: state, unit });
      const track = h("div", { class: "rp-track rp-unit-track" });
      for (const phase of unit.phases) {
        track.appendChild(tipped(place(h("i", { class: "rp-phase", data: { phase: phase.phase } }), phase.start, phase.end), () => ({
          title: `${t(PHASE_LABELS[phase.phase])} · ${dur((phase.end - phase.start) / 1000)}`,
          text: rangeText(phase.start, phase.end),
        })));
      }
      for (const dot of unit.work) {
        track.appendChild(tipped(place(h("i", { class: "rp-work" }), dot.at), () => ({
          title: t("Work item completed"),
          text: `${moment(dot.at)} · ${dot.title}`,
        })));
      }
      for (const tick of unit.ticks) {
        track.appendChild(tipped(place(h("i", { class: "rp-tick", data: { event: tick.event } }), tick.at), () => ({
          title: EVENT_LABELS[tick.event] ? t(EVENT_LABELS[tick.event]) : tick.event,
          text: moment(tick.at),
        })));
      }
      for (const marker of unit.markers) {
        track.appendChild(tipped(place(h("i", { class: "rp-marker", data: { marker: marker.marker } }), marker.at), () => ({
          title: t(MARKER_LABELS[marker.marker]),
          text: moment(marker.at),
        })));
      }
      const item = unit.item && typeof unit.item === "object" ? unit.item : {};
      const href = issueHref(item.issue);
      const label = issueLabel(item, ctx);
      const title = text(item.title);
      return h(
        "div",
        { class: "rp-row rp-unit", data: { unit: unit.key, selected: unit.key === selected ? "true" : null } },
        h(
          "div",
          { class: "rp-label", title: title || null },
          href
            ? h("a", { class: "ref", href, target: "_blank", rel: "noopener", "data-focus-key": `timeline:unit:${unit.key}` }, label)
            : h("span", { class: "ref" }, label),
          h("span", { class: "rp-title" }, raw(title) || t("Untitled")),
          state,
        ),
        track,
      );
    };
  }

  function markTrack(marks, one, many, draw) {
    const track = h("div", { class: "rp-track rp-mark-track" });
    if (marks.length <= MARKS_LIMIT) {
      for (const mark of marks) {
        track.appendChild(draw(mark));
      }
      return track;
    }
    const bins = new Array(DENSITY_BINS).fill(0);
    for (const mark of marks) {
      bins[Math.min(DENSITY_BINS - 1, Math.max(0, Math.floor(((mark.at - from) / span) * DENSITY_BINS)))] += 1;
    }
    const peak = Math.max(...bins);
    bins.forEach((count, index) => {
      if (count === 0) {
        return;
      }
      const start = from + (index * span) / DENSITY_BINS;
      const end = from + ((index + 1) * span) / DENSITY_BINS;
      const bar = place(h("i", { class: "rp-density", vars: { "--h": (0.2 + (0.8 * count) / peak).toFixed(2) } }), start, end);
      track.appendChild(tipped(bar, () => ({ title: tn(count, one, many), text: rangeText(start, end) })));
    });
    return track;
  }

  function markRow(title, count, track) {
    return h(
      "div",
      { class: "rp-row rp-mark" },
      h("div", { class: "rp-label" }, h("span", { class: "rp-name" }, title), h("span", { class: "muted" }, num(count))),
      track,
    );
  }

  function renderMarks() {
    const decisions = markTrack(model.marks.decisions, "{n} decision", "{n} decisions", (mark) => tipped(
      place(h("i", { class: "rp-diamond", data: { user: String(mark.user) } }), mark.at),
      () => ({ title: `${t(mark.user ? "User decision" : "Agent decision")} · ${moment(mark.at)}`, text: mark.decision.question }),
    ));
    for (const mark of model.marks.pendings) {
      decisions.appendChild(tipped(place(h("i", { class: "rp-span", data: { kind: "decision" } }), mark.start, mark.end), () => ({
        title: `${t("Waiting for the user")} · ${dur((mark.end - mark.start) / 1000)}`,
        text: text(mark.pending && mark.pending.question),
      })));
    }
    const anomalies = markTrack(model.marks.anomalies, "{n} anomaly raised", "{n} anomalies raised", (mark) => tipped(
      place(h("i", { class: "rp-tick", data: { event: "anomaly" } }), mark.at),
      () => {
        const kind = mark.anomaly.kind;
        return { title: `${t("Anomaly raised")} · ${moment(mark.at)}`, text: ANOMALY_KIND_NAMES[kind] ? t(ANOMALY_KIND_NAMES[kind]) : kind };
      },
    ));
    return [
      markRow(t("Decisions and questions"), model.marks.decisions.length + model.marks.pendings.length, decisions),
      markRow(t("Anomalies raised"), model.marks.anomalies.length, anomalies),
    ];
  }

  function shownLanes() {
    let shown = allSessions ? ranked : ranked.slice(0, SESSIONS_SHOWN);
    if (pinned !== "" && !shown.some((lane) => lane.name === pinned)) {
      shown = shown.concat(ranked.filter((lane) => lane.name === pinned));
    }
    return shown;
  }

  function renderSessions() {
    sessionLabels.clear();
    const shown = shownLanes();
    shownSessions = shown.map((lane) => lane.name).join("\n");
    let toggle = null;
    if (ranked.length > SESSIONS_SHOWN) {
      toggle = h(
        "button",
        { type: "button", class: "link rp-inline-toggle", "aria-expanded": String(allSessions), "data-focus-key": "timeline:all-sessions" },
        allSessions ? t("Show the {n} most active", { n: SESSIONS_SHOWN }) : t("Show all {n}", { n: ranked.length }),
      );
      toggle.addEventListener("click", () => {
        allSessions = !allSessions;
        ui.set(UI_ALL_SESSIONS, allSessions);
        replaceSection(sessionsSection, renderSessions());
        refreshLabels();
      });
    }
    const note = ranked.length > SESSIONS_SHOWN && !allSessions
      ? t("the {n} most active; busier periods stand out more, the thin bars are open waits and questions to the user", { n: SESSIONS_SHOWN })
      : t("activity from telemetry; busier periods stand out more, the thin bars are open waits and questions to the user");
    return [
      group(t("Sessions"), num(model.sessions.length), note, toggle),
      ...(shown.length ? shown.map(sessionRow) : [emptyRow(t("No session in this range"))]),
    ];
  }

  function visibleUnits() {
    const needle = filter.text.trim().toLowerCase();
    const at = Math.min(time, to - 1);
    return model.units.filter((unit) => matchesText(unit, needle) && (!filter.atPlayhead || phaseAt(unit, at) !== null));
  }

  // The units of the group without a work phase that the text filter keeps;
  // none is in a phase at any time, so At the playhead hides the whole group.
  function visibleQuiet() {
    const needle = filter.text.trim().toLowerCase();
    return needle === "" ? model.quietUnits : model.quietUnits.filter((unit) => matchesText(unit, needle));
  }

  function renderUnits() {
    unitLabels.clear();
    const units = visibleUnits();
    shownUnits = unitKeysOf(units);
    const note = units.length !== model.units.length
      ? t("{n} match the filter; earliest first", { n: num(units.length) })
      : t("one lane per unit that was worked on, earliest first");
    let lanesNode;
    if (units.length) {
      lanesNode = pager(ui, PAGER_UNITS, units, unitRow(unitLabels), UNITS_PAGE, UNITS_PAGE);
    } else {
      lanesNode = emptyRow(model.units.length ? t("No unit matches the filter") : t("No unit was worked on"));
    }
    return [group(t("Units"), countText(units.length, model.units.length), note), lanesNode];
  }

  function renderQuiet() {
    quietLabels.clear();
    if (model.quietUnits.length === 0 || filter.atPlayhead) {
      return [];
    }
    const units = visibleQuiet();
    const toggle = h(
      "button",
      { type: "button", class: "rp-quiet-toggle", "aria-expanded": String(showQuiet), "data-focus-key": "timeline:quiet" },
      icon("chevron"),
      h("strong", null, t("No work phase in this range")),
      h("span", { class: "count" }, countText(units.length, model.quietUnits.length)),
    );
    toggle.addEventListener("click", () => {
      showQuiet = !showQuiet;
      ui.set(UI_QUIET, showQuiet);
      replaceSection(quietSection, renderQuiet());
      refreshLabels();
    });
    return [
      h(
        "div",
        { class: "rp-row rp-group rp-quiet" },
        h("div", { class: "rp-label rp-label-wide" }, toggle),
        h("div", { class: "rp-track rp-group-track" }, h("span", { class: "muted" }, t("units with events here but never in progress, in review or approved"))),
      ),
      showQuiet && units.length ? pager(ui, PAGER_QUIET, units, unitRow(quietLabels), UNITS_PAGE, UNITS_PAGE) : null,
      showQuiet && !units.length ? emptyRow(t("No unit matches the filter")) : null,
    ];
  }

  function refreshLabels() {
    if (filter.atPlayhead && unitKeysOf(visibleUnits()) !== shownUnits) {
      replaceSection(unitsSection, renderUnits());
    }
    for (const entry of sessionLabels.values()) {
      const state = sessionStateAt(model, entry.lane, time);
      const label = state.kind === "waiting" ? waitPhrase(state.wait, ctx) : t(STATE_LABELS[state.kind]);
      const actionable = state.kind === "busy" || state.kind === "day";
      setText(entry.node, label);
      if (entry.node.dataset.kind !== state.kind) {
        entry.node.dataset.kind = state.kind;
      }
      setAttr(entry.node, "aria-label", t("{label}: {value}", { label: entry.lane.name, value: label }));
      setAttr(entry.node, "aria-disabled", actionable ? null : "true");
      setAttr(entry.node, "title", actionable ? t("Show the details at the playhead") : null);
    }
    const at = Math.min(time, to - 1);
    for (const labels of [unitLabels, quietLabels]) {
      for (const entry of labels.values()) {
        const phase = phaseAt(entry.unit, at);
        const marker = phase ? null : markerBefore(entry.unit, time);
        setText(entry.node, phase ? t(SHORT_PHASES[phase]) : marker ? t(MARKER_LABELS[marker.marker]) : "");
        const kind = phase || (marker ? marker.marker : "");
        if (entry.node.dataset.phase !== kind) {
          entry.node.dataset.phase = kind;
        }
      }
    }
  }

  function select(key) {
    for (const row of rows.querySelectorAll(".rp-unit[data-selected]")) {
      delete row.dataset.selected;
    }
    selected = key;
    ui.set(UI_SELECTED, key);
    const row = rows.querySelector(`.rp-unit[data-unit="${CSS.escape(key)}"]`);
    if (row) {
      row.dataset.selected = "true";
    }
    return row;
  }

  // ---- axis, zoom and the playhead ---------------------------------------------------

  let labelWidth = LABEL_PIXELS;
  let viewport = 0;

  function measure() {
    labelWidth = parseFloat(getComputedStyle(canvas).getPropertyValue("--label")) || LABEL_PIXELS;
    viewport = scroller.clientWidth;
  }

  function trackWidth() {
    return Math.max(0, viewport - labelWidth) * zoom;
  }

  // From left to right a tick is drawn only when its label clears the last
  // label drawn by TICK_GAP_PIXELS. A label that would run past the end of the
  // axis is drawn on the left of its tick instead; when it does not fit there
  // either, the tick is left out.
  function renderAxis() {
    const ticks = axisTicks(from, to, Math.max(200, trackWidth()));
    const labels = ticks.map((tick) => place(
      h("span", { class: "rp-axis-tick", data: tick.day ? { day: "true" } : null }, tick.day && tick.label !== tick.day ? h("b", null, tick.day) : null, tick.label),
      tick.at,
    ));
    ticksLayer.replaceChildren(...labels);
    const axisWidth = ticksLayer.getBoundingClientRect().width;
    const kept = [];
    if (axisWidth > 0) {
      const widths = labels.map((label) => label.getBoundingClientRect().width);
      let end = Number.NEGATIVE_INFINITY;
      ticks.forEach((tick, index) => {
        const x = (pct(tick.at) / 100) * axisWidth;
        const atEnd = x + widths[index] > axisWidth;
        const left = atEnd ? x - widths[index] : x;
        if (left < 0 || left < end + TICK_GAP_PIXELS) {
          labels[index].remove();
          return;
        }
        if (atEnd) {
          labels[index].dataset.end = "true";
        }
        end = left + widths[index];
        kept.push(tick);
      });
    } else {
      kept.push(...ticks);
    }
    gridLayer.replaceChildren(...kept.map((tick) => place(h("i", { class: "rp-gridline" }), tick.at)));
  }

  function playheadOffset() {
    return labelWidth + ((time - from) / span) * trackWidth();
  }

  function follow() {
    const x = playheadOffset();
    const left = scroller.scrollLeft + labelWidth + 24;
    const right = scroller.scrollLeft + viewport - 48;
    if (x < left || x > right) {
      scroller.scrollLeft = x - labelWidth - (viewport - labelWidth) * 0.25;
    }
  }

  function timeAt(clientX) {
    const box = overlay.getBoundingClientRect();
    const share = box.width > 0 ? Math.min(1, Math.max(0, (clientX - box.left) / box.width)) : 0;
    return from + share * span;
  }

  function setTime(next, flags) {
    const settings = flags && typeof flags === "object" ? flags : {};
    if (Number.isFinite(next)) {
      time = clamp(next);
    }
    const x = pct(time).toFixed(4);
    playhead.style.setProperty("--x", x);
    slider.style.setProperty("--x", x);
    if (settings.labels !== false) {
      refreshLabels();
      setAttr(slider, "aria-valuenow", String(Math.round((time - from) / 1000)));
      setAttr(slider, "aria-valuetext", absTime(time));
    }
    if (settings.follow) {
      follow();
    }
  }

  function setZoom(next) {
    if (!ZOOMS.includes(next) || next === zoom) {
      return;
    }
    const anchor = playheadOffset() - scroller.scrollLeft;
    zoom = next;
    canvas.style.setProperty("--zoom", String(zoom));
    renderAxis();
    scroller.scrollLeft = playheadOffset() - anchor;
  }

  // ---- pointer, keyboard and tips ------------------------------------------------------

  let scrub = null;

  canvas.addEventListener("pointerdown", (event) => {
    const target = event.target instanceof Element ? event.target : null;
    if (event.button !== 0 || !target || target.closest(".rp-label, a, button")) {
      return;
    }
    event.preventDefault();
    hideTip();
    scrub = { id: event.pointerId, x: event.clientX, moved: false, target };
    canvas.setPointerCapture(event.pointerId);
    slider.dataset.pointer = "true";
    slider.focus({ preventScroll: true });
    actions.seek(timeAt(event.clientX), { follow: false });
  });

  canvas.addEventListener("pointermove", (event) => {
    if (scrub) {
      if (event.pointerId !== scrub.id) {
        return;
      }
      if (Math.abs(event.clientX - scrub.x) > 3) {
        scrub.moved = true;
      }
      if (scrub.moved) {
        actions.seek(timeAt(event.clientX), { follow: false });
      }
      return;
    }
    const target = event.target instanceof Element ? event.target : null;
    const marked = target ? target.closest("[data-tip]") : null;
    if (marked) {
      const tip = tips.get(marked)();
      showTip(event.clientX, event.clientY, tip.title, tip.text);
      return;
    }
    const track = target ? target.closest(".rp-session-track") : null;
    const lane = track ? lanes.get(track.dataset.session) : null;
    if (lane) {
      const tip = describeSession(lane, timeAt(event.clientX));
      showTip(event.clientX, event.clientY, tip.title, tip.text);
      return;
    }
    hideTip();
  });

  const endScrub = (event) => {
    if (!scrub || event.pointerId !== scrub.id) {
      return;
    }
    const { moved, target } = scrub;
    scrub = null;
    if (event.type !== "pointerup" || moved) {
      return;
    }
    const track = target.closest(".rp-session-track");
    const lane = track ? lanes.get(track.dataset.session) : null;
    if (lane) {
      openAt(lane, timeAt(event.clientX));
    }
  };
  canvas.addEventListener("pointerup", endScrub);
  canvas.addEventListener("pointercancel", endScrub);
  canvas.addEventListener("pointerleave", () => {
    if (!scrub) {
      hideTip();
    }
  });

  slider.addEventListener("blur", () => {
    delete slider.dataset.pointer;
  });

  slider.addEventListener("keydown", (event) => {
    delete slider.dataset.pointer;
    if (event.altKey || event.ctrlKey || event.metaKey) {
      return;
    }
    const jump = (event.shiftKey ? 10 : 1) * model.bucketMs;
    switch (event.key) {
      case "ArrowLeft":
      case "ArrowDown":
        actions.seek(time - jump, { follow: true });
        break;
      case "ArrowRight":
      case "ArrowUp":
        actions.seek(time + jump, { follow: true });
        break;
      case "Home":
        actions.seek(from, { follow: true });
        break;
      case "End":
        actions.seek(to, { follow: true });
        break;
      case "PageUp":
        actions.step(-1);
        break;
      case "PageDown":
        actions.step(1);
        break;
      case " ":
        actions.toggle();
        break;
      default:
        return;
    }
    event.preventDefault();
  });

  rows.addEventListener("click", (event) => {
    if (event.target instanceof Element && event.target.closest(".pager-more")) {
      refreshLabels();
    }
  });

  const resize = new ResizeObserver(() => {
    measure();
    renderAxis();
  });

  setAttr(slider, "aria-label", t("Replay position"));
  replaceSection(sessionsSection, renderSessions());
  replaceSection(marksSection, renderMarks());
  replaceSection(unitsSection, renderUnits());
  replaceSection(quietSection, renderQuiet());
  canvas.style.setProperty("--zoom", String(zoom));
  measure();
  renderAxis();
  const scroll = ui.get(UI_SCROLL);
  if (scroll && typeof scroll === "object") {
    scroller.scrollLeft = scroll.left;
    scroller.scrollTop = scroll.top;
  }
  setTime(time, { labels: true });
  resize.observe(scroller);

  return {
    setTime,
    setZoom,
    setUnitFilter(next) {
      const source = next && typeof next === "object" ? next : {};
      filter = {
        text: typeof source.text === "string" ? source.text : filter.text,
        atPlayhead: typeof source.atPlayhead === "boolean" ? source.atPlayhead : filter.atPlayhead,
      };
      ui.delete(`pager:${PAGER_UNITS}`);
      ui.delete(`pager:${PAGER_QUIET}`);
      replaceSection(unitsSection, renderUnits());
      replaceSection(quietSection, renderQuiet());
      refreshLabels();
    },
    pinSession(name) {
      pinned = typeof name === "string" ? name : "";
      if (shownLanes().map((lane) => lane.name).join("\n") !== shownSessions) {
        replaceSection(sessionsSection, renderSessions());
        refreshLabels();
        return;
      }
      for (const row of sessionsSection.querySelectorAll(".rp-session")) {
        row.dataset.dim = String(pinned !== "" && pinned !== row.dataset.session);
      }
    },
    revealUnit(key) {
      const target = String(key);
      if (model.quietUnits.some((unit) => unit.key === target)) {
        const quietIndex = filter.atPlayhead ? -1 : visibleQuiet().findIndex((unit) => unit.key === target);
        if (quietIndex === -1) {
          return;
        }
        const shown = Math.max(UNITS_PAGE, Number(ui.get(`pager:${PAGER_QUIET}`)) || 0);
        if (!showQuiet || quietIndex >= shown) {
          showQuiet = true;
          ui.set(UI_QUIET, true);
          ui.set(`pager:${PAGER_QUIET}`, Math.max(shown, pageEnd(quietIndex)));
          replaceSection(quietSection, renderQuiet());
          refreshLabels();
        }
      } else {
        const index = visibleUnits().findIndex((unit) => unit.key === target);
        if (index === -1) {
          return;
        }
        const shown = Math.max(UNITS_PAGE, Number(ui.get(`pager:${PAGER_UNITS}`)) || 0);
        if (index >= shown) {
          ui.set(`pager:${PAGER_UNITS}`, pageEnd(index));
          replaceSection(unitsSection, renderUnits());
          refreshLabels();
        }
      }
      const row = select(target);
      if (row) {
        row.scrollIntoView({ block: "nearest" });
      }
    },
    focus() {
      slider.focus();
    },
    destroy() {
      ui.set(UI_SCROLL, { left: scroller.scrollLeft, top: scroller.scrollTop });
      resize.disconnect();
      hideTip();
      root.replaceChildren();
    },
  };
}
