// Replay page: the address, the header, reading a replay, the playback clock,
// and the wiring between the bars, the timeline and the log.

import { applyDocumentLanguage, locale, setLocale, t, tn } from "/shared/i18n.js";
import { mountThemeSwitch } from "/shared/theme.js";
import { absTime, dur, h, icon, localDate, num } from "/shared/ui.js";
import { createLog } from "./log.js";
import { buildReplay, fetchTelemetry, loadReplay } from "./model.js";
import { SPEEDS, ZOOMS, createControls, createTimeline } from "./timeline.js";

const PAGE_PATH = "/replay/";
const DEFAULT_SPEED = 3;
// The clock moves on a fixed tick, not on frames, so a replay plays the same
// way under the test harness's manual timers.
const TICK_MS = 16;
const LABEL_MS = 140;
const DAY_MS = 86400000;
const PROJECT_LINKS = 4;
// The header chooses between project links and the select by the main page's
// rule: links at most PROJECT_LINKS, wider than NARROW_PROJECT_WIDTH, with at
// least PROJECT_LINK_MIN_BUDGET left for them in the row after
// PROJECT_LINK_MARGIN, and the status counted as its dot, the gap after it
// and a fixed reserve for its text, whatever it says.
const NARROW_PROJECT_WIDTH = 760;
const PROJECT_LINK_MIN_BUDGET = 280;
const PROJECT_LINK_MARGIN = 8;
const STATUS_RESERVE = 8 + 6 + 120;
const VIEWS = [["now", "Now"], ["work", "Work"], ["audit", "Audit"], ["stats", "Stats"]];

const $ = (id) => document.getElementById(id);

const state = {
  project: "",
  from: "",
  to: "",
  projects: [],
  status: "loading",
  reason: "",
  detail: "",
  model: null,
  // The address values the replay on screen was read for.
  shown: null,
  // The browser's clock when the last read failed.
  failedAt: 0,
  time: Number.NaN,
  playing: false,
  speed: DEFAULT_SPEED,
  zoom: ZOOMS[0],
  unitFilter: { text: "", atPlayhead: false },
  pinned: "",
};
const ui = new Map();
let controls = null;
let timeline = null;
let log = null;
let sequence = 0;
let reading = null;
let ticker = 0;
let sinceLabels = 0;
let renderedProjectControl = "";

// ---- the address ---------------------------------------------------------------

function readAddress() {
  const params = new URLSearchParams(window.location.search);
  state.project = params.get("project") || "";
  state.from = params.get("from") || "";
  state.to = params.get("to") || "";
}

function addressFor(overrides = {}) {
  const next = { project: state.project, from: state.from, to: state.to, ...overrides };
  const params = new URLSearchParams();
  for (const key of ["project", "from", "to"]) {
    if (next[key]) {
      params.set(key, next[key]);
    }
  }
  const query = params.toString();
  return query === "" ? PAGE_PATH : `${PAGE_PATH}?${query}`;
}

function mainAddress(view) {
  const params = new URLSearchParams();
  if (state.project) {
    params.set("project", state.project);
  }
  if (view !== "now") {
    params.set("view", view);
  }
  const query = params.toString();
  return query === "" ? "/" : `/?${query}`;
}

function pick(changes) {
  Object.assign(state, changes);
  window.history.pushState(null, "", addressFor());
  load();
}

function plainClick(event) {
  return event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey;
}

// ---- the view the regions see ----------------------------------------------------

// The snapshot createControls' render receives: the address (project, from,
// to; "" when absent), the model (null without a replay), the #status state,
// loading, the playhead time, playing, speed, zoom, unitFilter {text,
// atPlayhead}, pinned (the session chosen in the log) and now (the replay's
// read time, or the browser's clock without a replay).
function view() {
  return Object.freeze({
    project: state.project,
    from: state.from,
    to: state.to,
    model: state.model,
    status: state.status,
    loading: state.status === "loading",
    time: state.time,
    playing: state.playing,
    speed: state.speed,
    zoom: state.zoom,
    unitFilter: Object.freeze({ ...state.unitFilter }),
    pinned: state.pinned,
    now: state.model ? state.model.now : Date.now(),
  });
}

// The action set every region gets as options.actions. selectRange({from,
// to}) writes RFC 3339 times (or "" for the default range) to a new address
// entry and reads the replay; reload reads the same address again, which
// keeps the replay on screen if the read fails; play, pause and toggle run
// the clock, which does not start while a read is in progress; step(-1 or 1) jumps to the previous or next of the log's
// entryTimes(); seek(time, {follow}) pauses and moves the playhead, clamped
// to the range; setSpeed, setZoom and setUnitFilter({text, atPlayhead},
// either part) change the view and ignore values outside SPEEDS and ZOOMS;
// pinSession(name) chooses the session the log shows ("" for all) and tells
// the timeline; revealUnit(key), showTelemetry(session, start, end) and
// showDay(session, day) pass to the timeline and the log. After a change the
// bars show, the page calls the controls' render again.
const actions = Object.freeze({
  selectRange(range) {
    const source = range && typeof range === "object" ? range : {};
    pick({ from: typeof source.from === "string" ? source.from : "", to: typeof source.to === "string" ? source.to : "" });
  },
  reload() {
    load();
  },
  play,
  pause,
  toggle() {
    if (state.playing) {
      pause();
    } else {
      play();
    }
  },
  step,
  seek(time, options) {
    if (!state.model || !Number.isFinite(time)) {
      return;
    }
    pause();
    moveTo(time, Boolean(options && options.follow));
  },
  setSpeed(minutes) {
    if (!SPEEDS.includes(minutes) || minutes === state.speed) {
      return;
    }
    state.speed = minutes;
    renderControls();
  },
  setZoom(zoom) {
    if (!ZOOMS.includes(zoom) || zoom === state.zoom) {
      return;
    }
    state.zoom = zoom;
    if (timeline) {
      timeline.setZoom(zoom);
    }
    renderControls();
  },
  setUnitFilter(filter) {
    const source = filter && typeof filter === "object" ? filter : {};
    const next = { ...state.unitFilter };
    if (typeof source.text === "string") {
      next.text = source.text;
    }
    if (typeof source.atPlayhead === "boolean") {
      next.atPlayhead = source.atPlayhead;
    }
    state.unitFilter = next;
    if (timeline) {
      timeline.setUnitFilter({ ...next });
    }
    renderControls();
  },
  pinSession(name) {
    state.pinned = typeof name === "string" ? name : "";
    if (timeline) {
      timeline.pinSession(state.pinned);
    }
  },
  revealUnit(key) {
    if (timeline) {
      timeline.revealUnit(String(key));
    }
  },
  showTelemetry(session, start, end) {
    if (log) {
      log.showTelemetry(session, start, end);
    }
  },
  showDay(session, day) {
    if (log) {
      log.showDay(session, day);
    }
  },
});

// ---- the playback clock --------------------------------------------------------------

function syncPlayhead() {
  const content = $("content");
  content.dataset.time = state.model && Number.isFinite(state.time) ? new Date(state.time).toISOString() : "";
  content.dataset.playing = String(state.playing);
}

function moveTo(time, follow) {
  const model = state.model;
  state.time = Math.min(Math.max(time, model.from), model.to);
  timeline.setTime(state.time, { follow, labels: true });
  controls.setTime(state.time);
  log.setTime(state.time);
  syncPlayhead();
}

function tick() {
  const model = state.model;
  state.time = Math.min(model.to, state.time + TICK_MS * state.speed * 60);
  sinceLabels += TICK_MS;
  const labels = sinceLabels >= LABEL_MS || state.time >= model.to;
  timeline.setTime(state.time, { follow: true, labels });
  if (labels) {
    sinceLabels = 0;
    controls.setTime(state.time);
    log.setTime(state.time);
  }
  syncPlayhead();
  if (state.time >= model.to) {
    pause();
  }
}

function play() {
  const model = state.model;
  if (!model || state.playing || reading) {
    return;
  }
  if (state.time >= model.to) {
    state.time = model.from;
    timeline.setTime(state.time, { follow: true, labels: true });
    controls.setTime(state.time);
    log.setTime(state.time);
  }
  state.playing = true;
  sinceLabels = 0;
  ticker = window.setInterval(tick, TICK_MS);
  renderControls();
  syncPlayhead();
}

function pause() {
  if (!state.playing) {
    return;
  }
  state.playing = false;
  window.clearInterval(ticker);
  ticker = 0;
  if (state.model) {
    timeline.setTime(state.time, { follow: false, labels: true });
    controls.setTime(state.time);
    log.setTime(state.time);
  }
  renderControls();
  syncPlayhead();
}

function step(direction) {
  const model = state.model;
  if (!model) {
    return;
  }
  const times = log ? log.entryTimes() : model.entryTimes;
  let target = null;
  if (direction > 0) {
    target = times.find((at) => at > state.time);
  } else {
    for (const at of times) {
      if (at < state.time) {
        target = at;
      } else {
        break;
      }
    }
  }
  if (target === null || target === undefined) {
    return;
  }
  pause();
  moveTo(target, true);
}

// ---- header and stage ----------------------------------------------------------------

function failureText() {
  switch (state.reason) {
    case "no-project":
      return t("Choose a project");
    case "no-projects":
      return t("No projects registered");
    case "unknown-project":
      return t("Project {name} is not registered.", { name: state.project });
    case "invalid":
      return state.detail || t("The time range is not valid");
    default:
      return state.detail || t("Cannot reach the service");
  }
}

function projectLink(project, place, className = "nav-link", content = [project]) {
  const link = h("a", {
    class: className,
    href: addressFor({ project }),
    "aria-current": project === state.project ? "page" : null,
    "data-focus-key": `${place}:${project}`,
  }, content);
  link.addEventListener("click", (event) => {
    if (plainClick(event)) {
      event.preventDefault();
      pick({ project });
    }
  });
  return link;
}

function visibleChildren(node) {
  return Array.from(node.children).filter((child) => window.getComputedStyle(child).display !== "none");
}

function toolsWidth(tools) {
  const style = window.getComputedStyle(tools);
  const children = visibleChildren(tools);
  let width = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0) +
    (parseFloat(style.columnGap) || 0) * Math.max(0, children.length - 1);
  for (const child of children) {
    width += child.id === "status" ? STATUS_RESERVE : child.getBoundingClientRect().width;
  }
  return width;
}

function linksWidth(nav, projects) {
  const probe = h("span", { class: "nav-link nav-link-probe", "aria-hidden": "true" });
  nav.append(probe);
  let width = (parseFloat(window.getComputedStyle(nav).columnGap) || 0) * Math.max(0, projects.length - 1);
  for (const project of projects) {
    probe.textContent = project;
    if (project === state.project) {
      probe.setAttribute("aria-current", "page");
    } else {
      probe.removeAttribute("aria-current");
    }
    width += probe.getBoundingClientRect().width;
  }
  probe.remove();
  return width;
}

function projectLinksFit(projects) {
  if (projects.length > PROJECT_LINKS || window.innerWidth <= NARROW_PROJECT_WIDTH) {
    return false;
  }
  const header = document.querySelector("header.topbar");
  const nav = $("projects");
  const style = window.getComputedStyle(header);
  const parts = visibleChildren(header);
  let room = header.clientWidth - (parseFloat(style.paddingLeft) || 0) - (parseFloat(style.paddingRight) || 0) -
    (parseFloat(style.columnGap) || 0) * Math.max(0, parts.length - 1) - PROJECT_LINK_MARGIN;
  for (const part of parts) {
    if (part !== nav) {
      room -= part.classList.contains("topbar-tools") ? toolsWidth(part) : part.getBoundingClientRect().width;
    }
  }
  return room >= PROJECT_LINK_MIN_BUDGET && linksWidth(nav, projects) <= room;
}

// A label for the one registered project unless the address names another,
// links when they fit, a select otherwise.
function projectControl(projects) {
  if (projects.length === 0) {
    return "none";
  }
  if (projects.length === 1 && (state.project === "" || canonical(state.project, projects) !== "")) {
    return "label";
  }
  return projectLinksFit(projects) ? "links" : "select";
}

function renderProjects() {
  const nav = $("projects");
  nav.setAttribute("aria-label", t("Projects"));
  const projects = state.projects;
  const active = document.activeElement;
  const focused = active && nav.contains(active) ? active.getAttribute("data-focus-key") : null;
  renderedProjectControl = projectControl(projects);
  if (renderedProjectControl === "none") {
    nav.replaceChildren();
  } else if (renderedProjectControl === "label") {
    nav.replaceChildren(h("span", { class: "project-only", title: projects[0] }, projects[0]));
  } else if (renderedProjectControl === "select") {
    const known = projects.includes(state.project);
    const select = h(
      "select",
      { class: "project-select", "aria-label": t("Project"), "data-focus-key": "project-select" },
      known ? null : h("option", { value: "" }, t("Choose a project")),
      projects.map((project) => h("option", { value: project, selected: project === state.project ? true : null }, project)),
    );
    select.addEventListener("change", () => {
      if (select.value !== "") {
        pick({ project: select.value });
      }
    });
    nav.replaceChildren(select);
  } else {
    nav.replaceChildren(...projects.map((project) => projectLink(project, "project")));
  }
  const again = focused ? Array.from(nav.querySelectorAll("[data-focus-key]")).find((node) => node.getAttribute("data-focus-key") === focused) : null;
  if (again) {
    again.focus();
  }
}

function renderViews() {
  const nav = $("views");
  nav.setAttribute("aria-label", t("Views"));
  const links = VIEWS.map(([key, label]) => h("a", { class: "nav-link", href: mainAddress(key), "data-view": key, "data-focus-key": `nav:${key}` }, t(label)));
  const replay = h("a", { class: "nav-link", href: addressFor(), "aria-current": "page", "data-view": "replay", "data-focus-key": "nav:replay" }, t("Replay"));
  replay.addEventListener("click", (event) => {
    if (plainClick(event)) {
      event.preventDefault();
    }
  });
  nav.replaceChildren(...links, replay);
}

function setText(node, value) {
  if (node.textContent !== value) {
    node.textContent = value;
  }
}

function pad2(value) {
  return String(value).padStart(2, "0");
}

// Local time of day to the second, after the date when it is not the day of
// reference.
function momentText(ms, reference) {
  const date = new Date(ms);
  const clock = `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())}`;
  return date.toDateString() === new Date(reference).toDateString() ? clock : `${localDate(ms)} ${clock}`;
}

// The stale mark with the time of the content shown as a time element whose
// tooltip and datetime carry the full moment.
function staleDetail(ms) {
  const slot = "\u0000";
  const [before, after = ""] = t("Stale data, content as of {time}", { time: slot }).split(slot);
  const time = h("time", { datetime: new Date(ms).toISOString(), title: absTime(ms) }, momentText(ms, state.failedAt));
  return [before, time, after];
}

function renderStatus() {
  const status = $("status");
  if (status.dataset.state !== state.status) {
    status.dataset.state = state.status;
  }
  const label = state.status === "loading" ? t("Loading") : state.status === "ok" ? t("Loaded") : failureText();
  setText($("status-text"), label);
  const detail = $("status-detail");
  if (state.status === "ok" && state.model) {
    setText(detail, tn(state.model.entries.length, "{n} entry", "{n} entries"));
    detail.setAttribute("title", t("content as of {time}", { time: absTime(state.model.now) }));
  } else if (state.status === "stale" && state.model) {
    detail.replaceChildren(...staleDetail(state.model.now));
    detail.removeAttribute("title");
  } else {
    setText(detail, "");
    detail.removeAttribute("title");
  }
}

function renderHeader() {
  setText(document.querySelector(".skip-link"), t("Skip to content"));
  renderViews();
  renderStatus();
  $("reload").replaceChildren(icon("refresh"), h("span", { class: "tool-label" }, t("Reload")));
  const language = $("language");
  language.setAttribute("aria-label", t("Language"));
  for (const button of language.querySelectorAll("button")) {
    const key = button.getAttribute("lang") === "zh-CN" ? "zh" : "en";
    button.setAttribute("aria-pressed", String(locale() === key));
  }
  // Last, so the choice between links and the select measures the rest of
  // the header in the current language.
  renderProjects();
  $("range").setAttribute("aria-label", t("Time range"));
  $("transport").setAttribute("aria-label", t("Playback"));
  $("timeline").setAttribute("aria-label", t("Timeline"));
  $("log").setAttribute("aria-label", t("Log and telemetry"));
  document.title = state.project ? `${t("Replay")} · ${state.project}` : t("devflow Replay");
}

function renderDrops() {
  const drops = $("drops");
  const summary = state.model ? state.model.drops : null;
  if (!summary || summary.list.length === 0) {
    drops.hidden = true;
    drops.replaceChildren();
    drops.removeAttribute("title");
    return;
  }
  const params = { total: num(summary.total) };
  drops.textContent = summary.total === 1
    ? tn(summary.days, "Telemetry not kept: {total} record on {n} day", "Telemetry not kept: {total} record over {n} days", params)
    : tn(summary.days, "Telemetry not kept: {total} records on {n} day", "Telemetry not kept: {total} records over {n} days", params);
  drops.setAttribute("title", summary.list.map((drop) => `${drop.day} ${num(drop.count)} (${drop.reason})`).join(" · "));
  drops.hidden = false;
}

// The same span as the range bar's note before a replay is read.
function addressSpan() {
  const now = Date.now();
  const from = Date.parse(state.from);
  const to = Date.parse(state.to);
  return (Number.isFinite(to) ? to : now) - (Number.isFinite(from) ? from : now - DAY_MS);
}

function renderChoose(shown) {
  const choose = $("choose");
  choose.hidden = !shown;
  if (!shown) {
    choose.replaceChildren();
    return;
  }
  const title = state.status === "unknown-project" ? t("Choose a registered project") : t("Choose a project to replay");
  const range = t("{d}, times in your local zone, at most 31 days", { d: dur(addressSpan() / 1000) });
  const cards = state.projects.map((project) => h("li", null, projectLink(project, "choose", "nav-link rp-choose-card", [
    h("span", { class: "rp-choose-name" }, project),
  ])));
  choose.replaceChildren(
    h("h2", { id: "choose-title" }, icon("play"), title),
    h("p", { class: "rp-choose-about" }, t("Replay plays one project's history over a time range: sessions busy and idle, unit stages, decisions and questions, waits and anomalies. Click an active stretch on a session row to see its telemetry.")),
    h("p", { class: "rp-choose-range" }, t("Time range played: {range}. Change it in the time range bar above.", { range })),
    h("ul", { class: "rp-choose-list" }, cards),
  );
}

function renderStage() {
  const loaded = state.model !== null;
  const notice = $("notice");
  notice.hidden = loaded || state.status === "no-project";
  if (!notice.hidden) {
    setText(notice, state.status === "loading" ? t("Loading…") : failureText());
  }
  renderChoose(!loaded && (state.status === "no-project" || state.status === "unknown-project") && state.projects.length > 0);
  $("stage").hidden = !loaded;
  $("log").hidden = !loaded;
  renderDrops();
}

function renderControls() {
  if (controls) {
    controls.render(view());
  }
}

function destroyRegions() {
  if (timeline) {
    timeline.destroy();
  }
  if (log) {
    log.destroy();
  }
  timeline = null;
  log = null;
}

// Re-creates both regions for the replay on screen; follow brings the
// playhead into view, which a re-creation for a language switch must not do,
// since the timeline keeps its scroll position.
function mountRegions(follow) {
  destroyRegions();
  const model = state.model;
  if (!model) {
    return;
  }
  const ctx = { single: true, project: state.project };
  timeline = createTimeline($("timeline"), model, {
    ui,
    ctx,
    actions,
    time: state.time,
    zoom: state.zoom,
    unitFilter: { ...state.unitFilter },
    pinned: state.pinned,
  });
  log = createLog($("log"), model, {
    ui,
    ctx,
    actions,
    time: state.time,
    pinned: state.pinned,
    fetchTelemetry: (query, after, options) => fetchTelemetry(query, after, options),
  });
  timeline.setTime(state.time, { follow, labels: true });
  log.setTime(state.time);
}

function render() {
  renderHeader();
  renderStage();
  renderControls();
  mountRegions(true);
  if (state.model) {
    controls.setTime(state.time);
  }
  syncPlayhead();
}

// ---- reading ---------------------------------------------------------------------------

function canonical(project, projects) {
  const lower = project.toLowerCase();
  return projects.find((name) => name.toLowerCase() === lower) || "";
}

async function load() {
  const id = ++sequence;
  if (reading) {
    reading.abort();
  }
  const controller = new AbortController();
  reading = controller;
  pause();
  state.status = "loading";
  state.detail = "";
  renderStatus();
  if (!state.model) {
    renderStage();
  }
  renderControls();
  const result = await loadReplay({ project: state.project, from: state.from, to: state.to }, { signal: controller.signal });
  if (id !== sequence) {
    return;
  }
  reading = null;
  if (!result.ok) {
    state.failedAt = Date.now();
    if (result.state !== "error" || result.projects.length > 0) {
      state.projects = result.projects;
    }
    if (result.state === "no-project" && state.projects.length === 1) {
      state.project = state.projects[0];
      window.history.replaceState(null, "", addressFor());
      load();
      return;
    }
    state.reason = result.state;
    state.detail = result.detail;
    // Reading the replay on screen again keeps it, marked stale; a failure
    // for another project or range never shows the old replay.
    const shown = state.shown;
    if (state.model && shown && shown.project === state.project && shown.from === state.from && shown.to === state.to) {
      state.status = "stale";
      renderStatus();
      renderControls();
      return;
    }
    state.status = result.state;
    state.model = null;
    state.shown = null;
    state.time = Number.NaN;
    destroyRegions();
    ui.clear();
    render();
    return;
  }
  const model = buildReplay(result.raw);
  state.projects = model.projects;
  const name = canonical(state.project, model.projects);
  if (name !== "" && name !== state.project) {
    state.project = name;
    window.history.replaceState(null, "", addressFor());
  }
  const kept = state.model ? state.time : Number.NaN;
  destroyRegions();
  ui.clear();
  state.model = model;
  state.shown = { project: state.project, from: state.from, to: state.to };
  state.time = Number.isFinite(kept) ? Math.min(Math.max(kept, model.from), model.to) : model.from;
  state.pinned = "";
  state.status = "ok";
  state.reason = "";
  render();
}

// ---- language and events ---------------------------------------------------------------

function changeLanguage(next) {
  if (next === locale()) {
    return;
  }
  setLocale(next);
  renderHeader();
  renderStage();
  renderControls();
  if (state.model) {
    mountRegions(false);
    controls.setTime(state.time);
  }
}

$("language").addEventListener("click", (event) => {
  const button = event.target instanceof Element ? event.target.closest("button[lang]") : null;
  if (button) {
    changeLanguage(button.getAttribute("lang") === "zh-CN" ? "zh" : "en");
  }
});

$("reload").addEventListener("click", () => load());

window.addEventListener("resize", () => {
  if (projectControl(state.projects) !== renderedProjectControl) {
    renderProjects();
  }
});

document.addEventListener("keydown", (event) => {
  if (event.key !== " " || event.target !== document.body || event.altKey || event.ctrlKey || event.metaKey || !state.model) {
    return;
  }
  event.preventDefault();
  actions.toggle();
});

window.addEventListener("popstate", () => {
  readAddress();
  load();
});

applyDocumentLanguage();
readAddress();
controls = createControls({ range: $("range"), transport: $("transport") }, { actions });
render();
load();
mountThemeSwitch($("theme"));
