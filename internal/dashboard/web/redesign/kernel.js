// Refresh kernel: initial load, polling, request coalescing, timeout, stale and
// unknown-project states, the observe cache, the header and URL state, and the
// view context handed to the shared renderer.

import { applyDocumentLanguage, locale, onLocale, setLocale, t } from "/shared/i18n.js";
import { absTime } from "/shared/time.js";
import { dur, num } from "/shared/ui.js";
import { TRAINS_UNAVAILABLE_MESSAGE, loadTrains } from "./trains-loader.js";
import { buildModel } from "./model.js";
import { createRenderer, createUiStore, stableSignature } from "./patch.js";
import { VIEWS } from "./views.js";

const REFRESH_MS = 5000;
const CLOCK_MS = 1000;
const TIMEOUT_MS = 10000;
const PROJECT_LINK_LIMIT = 4;
const NARROW_PROJECT_WIDTH = 760;
// At this width and below the status and tools always take a row of their own.
const TOOLS_OWN_ROW_WIDTH = 900;
// Header project links need a comfortable minimum budget; below it use the
// select so platform font metric differences cannot force overlap.
const PROJECT_LINK_MIN_BUDGET = 280;
const LAST_SEEN_KEY = "devflow.dashboard.last-seen";
const DASHBOARD_URL = "/api/v1/dashboard";
const DASHBOARD_ACCEPT = "application/json";
const UNKNOWN_PROJECT_TYPE = "urn:devflow:unknown-project";
const OBSERVE_FAILED_RE = /^Observe request failed \(HTTP (\d+)\)$/;
const EMPTY_VIEW = Object.freeze({
  key: "__empty",
  label: "",
  badge() {
    return null;
  },
  blocks() {
    return [];
  },
});

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function hasOwn(object, key) {
  return Object.prototype.hasOwnProperty.call(object, key);
}

function uniqueStrings(values) {
  const result = [];
  const seen = new Set();
  for (const value of Array.isArray(values) ? values : []) {
    if (typeof value !== "string" || value === "" || seen.has(value)) {
      continue;
    }
    seen.add(value);
    result.push(value);
  }
  return result;
}

function isValidDashboard(value) {
  if (!isObject(value)) {
    return false;
  }
  for (const field of ["projects", "waiting", "anomalies", "stats", "finished", "decisions", "sessions"]) {
    if (!Array.isArray(value[field])) {
      return false;
    }
  }
  return isObject(value.active)
    && Array.isArray(value.active.tasks)
    && Array.isArray(value.active.units);
}

function localizeObserveError(message) {
  if (typeof message !== "string" || message === "") {
    return "";
  }
  if (message.startsWith("urn:devflow:")) {
    return message;
  }
  if (message === TRAINS_UNAVAILABLE_MESSAGE) {
    return t("Trains data unavailable.");
  }
  const status = OBSERVE_FAILED_RE.exec(message);
  if (status) {
    return t("Observe request failed (HTTP {status})", { status: status[1] });
  }
  if (message === "Request timed out" || message === "Request failed" ||
      message === "Unexpected observe response") {
    return t(message);
  }
  return message;
}

/**
 * Creates the dashboard controller. Every browser dependency can be injected
 * so tests can drive requests, timers, storage and the address without the
 * shell or a live service.
 */
export function createController(options = {}) {
  const opts = isObject(options) ? options : {};
  const win = opts.win || (typeof window !== "undefined" ? window : globalThis);
  const doc = opts.doc || (win && win.document) || (typeof document !== "undefined" ? document : null);
  if (!doc) {
    throw new Error("createController requires a document");
  }
  const fetchImpl = typeof opts.fetchImpl === "function"
    ? opts.fetchImpl
    : (input, init) => (win && typeof win.fetch === "function" ? win.fetch(input, init) : fetch(input, init));
  const now = typeof opts.now === "function" ? opts.now : () => Date.now();
  const timerSource = isObject(opts.timers) ? opts.timers : null;
  const timers = {
    setInterval(fn, ms) {
      return timerSource && typeof timerSource.setInterval === "function"
        ? timerSource.setInterval(fn, ms)
        : win.setInterval(fn, ms);
    },
    clearInterval(id) {
      if (timerSource && typeof timerSource.clearInterval === "function") {
        timerSource.clearInterval(id);
      } else {
        win.clearInterval(id);
      }
    },
    setTimeout(fn, ms) {
      return timerSource && typeof timerSource.setTimeout === "function"
        ? timerSource.setTimeout(fn, ms)
        : win.setTimeout(fn, ms);
    },
    clearTimeout(id) {
      if (timerSource && typeof timerSource.clearTimeout === "function") {
        timerSource.clearTimeout(id);
      } else {
        win.clearTimeout(id);
      }
    },
  };
  const customStorage = hasOwn(opts, "storage");
  const providedStorage = customStorage ? opts.storage : undefined;
  const history = isObject(opts.history) ? opts.history : (win && win.history) || null;
  const location = isObject(opts.location)
    ? opts.location
    : (isObject(opts.address) ? opts.address : (win && win.location) || null);
  const views = Array.isArray(opts.views) && opts.views.length > 0 ? opts.views.slice() : VIEWS;
  const viewKeys = new Set(views.map((view) => view.key));

  const contentRoot = doc.getElementById("content");
  if (!contentRoot) {
    throw new Error("createController requires #content");
  }
  const renderer = createRenderer({ root: contentRoot, document: doc, window: win });
  const uiStore = createUiStore();
  // Changing page state, such as a pager page or an open row, renders the
  // active view again, so what the change reveals is built from the current
  // model instead of the closures of the block's last build.
  const ui = Object.freeze({
    get(key, fallback) {
      return uiStore.get(key, fallback);
    },
    has(key) {
      return uiStore.has(key);
    },
    set(key, value) {
      const changed = !uiStore.has(key) || !Object.is(uiStore.get(key), value);
      uiStore.set(key, value);
      if (changed) {
        renderUiChange();
      }
    },
    delete(key) {
      const removed = uiStore.delete(key);
      if (removed) {
        renderUiChange();
      }
      return removed;
    },
  });

  const state = {
    project: "",
    projects: [],
    view: "now",
    layout: "board",
    paused: false,
    raw: null,
    model: null,
    contentAt: 0,
    statusIssue: "",
    unknownProject: false,
    noProjects: false,
    observe: {},
    lastSeen: 0,
  };

  let started = false;
  let stopped = false;
  let refreshTimer = 0;
  let clockTimer = 0;
  let dashboardInFlight = null;
  let dashboardRequest = null;
  let requestEpoch = 0;
  let lastDashboardText = null;
  let lastDashboardProject = "";
  let lastDashboardRaw = null;
  let observeInFlight = null;
  let observeEpoch = 0;
  let activeRenderBatch = null;
  let renderDepth = 0;
  let uiRenderQueued = false;
  const modelInputs = new WeakMap();
  let unsubscribeLocale = null;
  let headerObserver = null;
  let headerOffset = "";
  const detailInFlight = new Map();
  const observeControllers = new Set();
  const listeners = [];
  const observeTransport = {
    fetch(input, init) {
      return fetchImpl(input, init);
    },
    controllers: observeControllers,
  };

  // ---- storage, address and timers -----------------------------------------

  function storageObject() {
    if (customStorage) {
      return providedStorage;
    }
    try {
      return win && win.localStorage ? win.localStorage : null;
    } catch (_) {
      return null;
    }
  }

  function readStored(key) {
    const storage = storageObject();
    if (!storage || typeof storage.getItem !== "function") {
      return null;
    }
    try {
      return storage.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeStored(key, value) {
    const storage = storageObject();
    if (!storage || typeof storage.setItem !== "function") {
      return;
    }
    try {
      storage.setItem(key, String(value));
    } catch (_) {
      // Storage is optional; the page keeps working without it.
    }
  }

  function readLastSeen() {
    const raw = readStored(LAST_SEEN_KEY);
    if (raw === null || raw === undefined) {
      return 0;
    }
    const value = Number(raw);
    return Number.isFinite(value) ? value : 0;
  }

  function writeLastSeen() {
    writeStored(LAST_SEEN_KEY, String(now()));
  }

  function searchOf() {
    if (!location) {
      return "";
    }
    if (typeof location.search === "string") {
      return location.search;
    }
    if (typeof location.href === "string") {
      const index = location.href.indexOf("?");
      return index >= 0 ? location.href.slice(index) : "";
    }
    return "";
  }

  function canonicalProject(value, projects) {
    if (typeof value !== "string") {
      return "";
    }
    const trimmed = value.trim();
    if (trimmed === "") {
      return "";
    }
    const registered = Array.isArray(projects) ? uniqueStrings(projects) : projectList();
    const lower = trimmed.toLowerCase();
    for (const project of registered) {
      if (project.trim().toLowerCase() === lower) {
        return project;
      }
    }
    return trimmed;
  }

  function parseLocation() {
    const params = new URLSearchParams(searchOf());
    const rawProject = params.get("project");
    const project = canonicalProject(rawProject === null ? "" : rawProject);
    const rawView = params.get("view");
    const view = rawView !== null && viewKeys.has(rawView)
      ? rawView
      : (viewKeys.has("now") ? "now" : (views[0] ? views[0].key : "now"));
    const layout = params.get("layout") === "plan" ? "plan" : "board";
    return { project, view, layout };
  }

  function urlFor(overrides = {}) {
    const rawProject = hasOwn(overrides, "project") ? overrides.project : state.project;
    const next = {
      project: state.project,
      view: state.view,
      layout: state.layout,
      ...overrides,
    };
    next.project = canonicalProject(rawProject);
    const params = new URLSearchParams();
    if (next.project !== "") {
      params.set("project", next.project);
    }
    if (next.view !== "now") {
      params.set("view", next.view);
    }
    if (next.view === "work" && next.layout === "plan") {
      params.set("layout", "plan");
    }
    const query = params.toString();
    return query === "" ? "./" : `./?${query}`;
  }

  function syncUrl() {
    if (!history || typeof history.pushState !== "function") {
      return;
    }
    history.pushState(null, "", urlFor());
  }

  function addListener(target, type, handler) {
    if (!target || typeof target.addEventListener !== "function") {
      return;
    }
    target.addEventListener(type, handler);
    listeners.push({ target, type, handler });
  }

  function removeListeners() {
    for (const entry of listeners.splice(0)) {
      if (entry.target && typeof entry.target.removeEventListener === "function") {
        entry.target.removeEventListener(entry.type, entry.handler);
      }
    }
  }

  // ---- DOM helpers ----------------------------------------------------------

  function make(tag, className, text) {
    const node = doc.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (text !== undefined && text !== null) {
      node.appendChild(doc.createTextNode(String(text)));
    }
    return node;
  }

  function setAttr(node, name, value) {
    if (value === null || value === undefined || value === false) {
      node.removeAttribute(name);
    } else if (value === true) {
      node.setAttribute(name, "");
    } else {
      node.setAttribute(name, String(value));
    }
  }

  function setTextIfChanged(node, text) {
    if (!node) {
      return;
    }
    if (node.textContent !== text) {
      node.textContent = text;
    }
  }

  function replaceChildren(parent, nodes) {
    if (!parent) {
      return;
    }
    if (typeof parent.replaceChildren === "function") {
      parent.replaceChildren(...nodes);
      return;
    }
    while (parent.firstChild) {
      parent.removeChild(parent.firstChild);
    }
    for (const node of nodes) {
      parent.appendChild(node);
    }
  }

  function focusKey(node) {
    return node && typeof node.getAttribute === "function"
      ? node.getAttribute("data-focus-key") || null
      : null;
  }

  function findFocusKey(key) {
    if (!key || typeof doc.querySelectorAll !== "function") {
      return null;
    }
    for (const node of doc.querySelectorAll("[data-focus-key]")) {
      if (node.getAttribute("data-focus-key") === key) {
        return node;
      }
    }
    return null;
  }

  function focusNode(node) {
    if (!node || typeof node.focus !== "function") {
      return;
    }
    try {
      node.focus({ preventScroll: true });
    } catch (_) {
      try {
        node.focus();
      } catch (_) {
        // Focus is best effort.
      }
    }
  }

  // ---- models, observe cache and context -----------------------------------

  function ensureObserveEntry(project) {
    if (!hasOwn(state.observe, project)) {
      state.observe[project] = {
        fleet: null,
        report: null,
        details: {},
        fleetError: "",
        reportError: "",
        detailErrors: {},
        loading: {},
        updatedAt: "",
        stale: false,
        unavailable: false,
      };
    }
    return state.observe[project];
  }

  function hasDetailErrors(entry) {
    for (const key of Object.keys(entry.detailErrors)) {
      if (entry.detailErrors[key] !== "") {
        return true;
      }
    }
    return false;
  }

  function recomputeObserveStale(entry) {
    if (entry.unavailable) {
      entry.stale = entry.fleet !== null || entry.report !== null;
      return;
    }
    entry.stale = entry.fleetError !== "" || entry.reportError !== "" || hasDetailErrors(entry);
  }

  function derivedObserveState() {
    const result = {};
    for (const project of Object.keys(state.observe)) {
      const entry = state.observe[project];
      const detailErrors = {};
      for (const target of Object.keys(entry.detailErrors)) {
        detailErrors[target] = localizeObserveError(entry.detailErrors[target]);
      }
      const loading = {};
      for (const target of Object.keys(entry.loading)) {
        if (entry.loading[target] === true) {
          loading[target] = true;
        }
      }
      const details = {};
      for (const target of Object.keys(entry.details)) {
        details[target] = entry.details[target];
      }
      result[project] = {
        fleet: entry.fleet,
        report: entry.report,
        details,
        fleetError: localizeObserveError(entry.fleetError),
        reportError: localizeObserveError(entry.reportError),
        detailErrors,
        loading,
        updatedAt: entry.updatedAt,
        stale: entry.stale,
        unavailable: entry.unavailable,
      };
    }
    return result;
  }

  function findView(key) {
    for (const view of views) {
      if (view && view.key === key) {
        return view;
      }
    }
    return views[0] || null;
  }

  function makeCtx(model) {
    return Object.freeze({
      model,
      view: state.view,
      project: state.project,
      layout: state.layout,
      ui,
      locale: locale(),
      lastSeen: state.lastSeen,
      navigate(viewKey, anchor, options) {
        navigate(viewKey, anchor, options);
      },
      rerender() {
        if (stopped) {
          return;
        }
        renderViews({ header: false, reuseModel: true });
      },
      refreshNow() {
        return refreshNow();
      },
      ensureTrainDetail(project, target) {
        return ensureTrainDetail(project, target);
      },
    });
  }

  // The observe state a model is built from, as values compared one by one.
  function observeInputs() {
    const values = [];
    for (const project of Object.keys(state.observe)) {
      const entry = state.observe[project];
      values.push(project, entry.fleet, entry.report, entry.fleetError, entry.reportError,
        entry.updatedAt, entry.stale, entry.unavailable);
      for (const target of Object.keys(entry.details)) {
        values.push("detail", target, entry.details[target]);
      }
      for (const target of Object.keys(entry.detailErrors)) {
        values.push("error", target, entry.detailErrors[target]);
      }
      for (const target of Object.keys(entry.loading)) {
        values.push("loading", target, entry.loading[target]);
      }
    }
    return values;
  }

  function buildCurrentModel(raw) {
    const model = buildModel(raw, state.project, derivedObserveState(), { now: now() });
    modelInputs.set(model, {
      raw,
      project: state.project,
      observe: observeInputs(),
    });
    return model;
  }

  // The observe error texts of the train groups are the only texts a model
  // holds in the current language. After a language switch the model keeps
  // every other part and only the groups whose errors read differently are
  // copied with the errors in the new language.
  function relocalizedModel(model) {
    if (!isObject(model) || !Array.isArray(model.trains) || model.trains.length === 0) {
      return model;
    }
    const observe = derivedObserveState();
    const entryFor = (project) => {
      const name = String(project).toLowerCase();
      const key = Object.keys(observe).find((candidate) => candidate.toLowerCase() === name);
      return key === undefined ? null : observe[key];
    };
    let changed = false;
    const trains = model.trains.map((group) => {
      const entry = isObject(group) ? entryFor(group.project) : null;
      if (entry === null) {
        return group;
      }
      let targetsChanged = false;
      const targets = Array.isArray(group.targets)
        ? group.targets.map((target) => {
          const detailError = hasOwn(entry.detailErrors, target.target) ? entry.detailErrors[target.target] : "";
          if (detailError === target.detailError) {
            return target;
          }
          targetsChanged = true;
          return { ...target, detailError };
        })
        : group.targets;
      if (!targetsChanged && entry.fleetError === group.fleetError && entry.reportError === group.reportError) {
        return group;
      }
      changed = true;
      return {
        ...group,
        fleetError: entry.fleetError,
        reportError: entry.reportError,
        targets: targetsChanged ? targets : group.targets,
      };
    });
    if (!changed) {
      return model;
    }
    const next = { ...model, trains };
    modelInputs.set(next, modelInputs.get(model));
    return next;
  }

  // The model of the last render while nothing it was built from has changed.
  // The language is not one of its inputs: a language switch relocalizes the
  // observe errors of the last model instead.
  function reusableModel() {
    const inputs = state.model ? modelInputs.get(state.model) : undefined;
    if (inputs === undefined || inputs.raw !== state.raw || inputs.project !== state.project) {
      return null;
    }
    const observe = observeInputs();
    if (observe.length !== inputs.observe.length) {
      return null;
    }
    for (let index = 0; index < observe.length; index += 1) {
      if (!Object.is(observe[index], inputs.observe[index])) {
        return null;
      }
    }
    return state.model;
  }

  function renderNotice(kind) {
    const project = state.project;
    let text;
    if (kind === "unknown") {
      text = project === ""
        ? t("Project is not registered")
        : t("Project {name} is not registered.", { name: project });
    } else {
      text = t("No projects registered");
    }
    const noticeView = {
      key: "__notice",
      label: "",
      badge() {
        return null;
      },
      blocks() {
        return [
          {
            key: "notice",
            signature: stableSignature({ kind, text, locale: locale() }),
            build() {
              const node = doc.createElement("p");
              node.className = kind === "unknown" ? "notice" : "empty";
              if (kind === "unknown") {
                node.setAttribute("data-tone", "warn");
              }
              node.setAttribute("data-render-key", "notice");
              node.appendChild(doc.createTextNode(text));
              return node;
            },
          },
        ];
      },
    };
    const raw = isObject(state.raw) ? state.raw : {};
    const model = buildCurrentModel(raw);
    return renderContent(noticeView, model, makeCtx(model));
  }

  // ---- header, status and title --------------------------------------------

  function checkBadge(view, model) {
    if (!view || typeof view.badge !== "function" || !model) {
      return null;
    }
    try {
      const badge = view.badge(model);
      return isObject(badge) ? badge : null;
    } catch (_) {
      return null;
    }
  }

  function projectList() {
    if (state.raw && Array.isArray(state.raw.projects)) {
      return uniqueStrings(state.raw.projects);
    }
    if (state.model && Array.isArray(state.model.projects)) {
      return uniqueStrings(state.model.projects);
    }
    return uniqueStrings(state.projects);
  }

  function narrowProjectNav() {
    const width = Number(win && win.innerWidth);
    return Number.isFinite(width) && width <= NARROW_PROJECT_WIDTH;
  }

  function projectNavMetrics() {
    let gap = 2;
    const container = doc.getElementById("projects");
    if (container && typeof win.getComputedStyle === "function") {
      const style = win.getComputedStyle(container);
      const parsed = parseFloat(style.columnGap || style.gap || "");
      if (Number.isFinite(parsed)) {
        gap = parsed;
      }
    }
    let fontSize = 13;
    let paddingX = 20;
    let fontFamily = "system-ui, -apple-system, sans-serif";
    const link = container && typeof container.querySelector === "function"
      ? container.querySelector(".nav-link")
      : null;
    if (link && typeof win.getComputedStyle === "function") {
      const style = win.getComputedStyle(link);
      const parsedSize = parseFloat(style.fontSize);
      if (Number.isFinite(parsedSize)) {
        fontSize = parsedSize;
      }
      paddingX = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0);
      if (style.fontFamily) {
        fontFamily = style.fontFamily;
      }
    } else if (doc.body && typeof win.getComputedStyle === "function") {
      const bodyFont = win.getComputedStyle(doc.body).fontFamily;
      if (bodyFont) {
        fontFamily = bodyFont;
      }
    }
    return { gap, fontSize, paddingX, fontFamily };
  }

  let measurementCanvas = null;

  function measureProjectLabel(text, fontSize, fontFamily, fontWeight) {
    const value = String(text);
    if (!measurementCanvas && doc && typeof doc.createElement === "function") {
      measurementCanvas = doc.createElement("canvas");
    }
    const context = measurementCanvas && typeof measurementCanvas.getContext === "function"
      ? measurementCanvas.getContext("2d")
      : null;
    if (context) {
      context.font = `${fontWeight || 400} ${fontSize}px ${fontFamily}`;
      const measured = context.measureText(value).width;
      if (Number.isFinite(measured)) {
        return measured;
      }
    }
    return value.length * fontSize * 0.62;
  }

  // Measure a hidden link probe inside the real project container so the
  // decision always uses the stylesheet's current breakpoint, padding and
  // current-page weight even while the container shows a select.
  function measureProjectLinks(projects, selected) {
    const container = doc.getElementById("projects");
    if (!container || !doc || typeof doc.createElement !== "function" ||
        typeof container.appendChild !== "function" ||
        typeof win.getComputedStyle !== "function") {
      return null;
    }
    const probe = doc.createElement("span");
    probe.className = "nav-link nav-link-probe";
    probe.setAttribute("aria-hidden", "true");
    container.appendChild(probe);
    try {
      let gap = 2;
      const containerStyle = win.getComputedStyle(container);
      const parsedGap = parseFloat(containerStyle.columnGap || containerStyle.gap || "");
      if (Number.isFinite(parsedGap)) {
        gap = parsedGap;
      }
      const labels = [{ text: t("All projects"), active: selected === "" }];
      for (const project of projects) {
        labels.push({ text: project, active: selected === project });
      }
      let needed = gap * Math.max(0, labels.length - 1);
      for (const label of labels) {
        probe.textContent = label.text;
        if (label.active) {
          probe.setAttribute("aria-current", "page");
        } else {
          probe.removeAttribute("aria-current");
        }
        const rect = typeof probe.getBoundingClientRect === "function"
          ? probe.getBoundingClientRect()
          : null;
        const width = rect && Number.isFinite(rect.width) ? rect.width : NaN;
        if (!Number.isFinite(width) || width <= 0) {
          return null;
        }
        needed += width;
      }
      return needed;
    } finally {
      if (probe.parentNode === container) {
        container.removeChild(probe);
      } else if (typeof probe.remove === "function") {
        probe.remove();
      }
    }
  }

  function hasClass(node, name) {
    return String((node && node.className) || "").split(/\s+/).includes(name);
  }

  function statusReserve(header) {
    const style = win.getComputedStyle(header);
    let width = 0;
    for (const name of ["--status-reserve", "--status-dot-size", "--status-dot-gap"]) {
      const value = parseFloat(style.getPropertyValue(name));
      width += Number.isFinite(value) ? value : 0;
    }
    return width;
  }

  // The width the tools take when the header lays out its rows: the status
  // line counts its reserve, whatever the status says.
  function toolsBasisWidth(header, tools) {
    const style = win.getComputedStyle(tools);
    const gap = parseFloat(style.columnGap || style.gap || "") || 0;
    let width = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0) +
      (parseFloat(style.borderLeftWidth) || 0) + (parseFloat(style.borderRightWidth) || 0);
    let count = 0;
    for (const child of tools.children ? Array.from(tools.children) : []) {
      if (win.getComputedStyle(child).display === "none") {
        continue;
      }
      count += 1;
      width += hasClass(child, "status-line") ? statusReserve(header) : child.getBoundingClientRect().width;
    }
    return width + gap * Math.max(0, count - 1);
  }

  // The visible parts of the header with the widths they take when the header
  // lays out its rows: the select counts its flex basis before it grows into
  // the room left, and the tools count the status reserve.
  function headerRowParts(header) {
    const headerStyle = win.getComputedStyle(header);
    const paddingLeft = parseFloat(headerStyle.paddingLeft) || 0;
    const paddingRight = parseFloat(headerStyle.paddingRight) || 0;
    const parts = [];
    for (const child of header.children ? Array.from(header.children) : []) {
      const style = win.getComputedStyle(child);
      if (style.display === "none") {
        continue;
      }
      let width = child.getBoundingClientRect().width;
      if (hasClass(child, "topbar-tools")) {
        width = toolsBasisWidth(header, child);
      } else if (child.id === "projects" && typeof child.querySelector === "function" &&
          child.querySelector("select")) {
        const basis = Math.max(parseFloat(style.flexBasis) || 0, parseFloat(style.minWidth) || 0);
        width = basis > 0 ? basis : width;
      }
      parts.push({ id: child.id, width });
    }
    return {
      parts,
      gap: parseFloat(headerStyle.columnGap || headerStyle.gap || "") || 0,
      content: Number.isFinite(header.clientWidth)
        ? header.clientWidth - paddingLeft - paddingRight
        : Number(win.innerWidth) - paddingLeft - paddingRight,
    };
  }

  function projectNavAvailableWidth() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header.topbar") : null;
    if (!header || typeof win.getComputedStyle !== "function") {
      return null;
    }
    const row = headerRowParts(header);
    let used = 0;
    for (const part of row.parts) {
      if (part.id !== "projects") {
        used += part.width;
      }
    }
    const available = row.content - used - row.gap * Math.max(0, row.parts.length - 1);
    return Number.isFinite(available) && available > 0 ? available - 8 : 0;
  }

  // The status shares the views' row only when the whole header fits in one
  // row with the status at its reserve; otherwise its group has a row of its
  // own. Neither depends on what the status says.
  function syncStatusRow(header) {
    if (typeof win.getComputedStyle !== "function" || typeof header.setAttribute !== "function") {
      return;
    }
    const width = Number(win.innerWidth);
    let mode = "own";
    if (Number.isFinite(width) && width > TOOLS_OWN_ROW_WIDTH) {
      const row = headerRowParts(header);
      const used = row.parts.reduce((sum, part) => sum + part.width, 0) +
        row.gap * Math.max(0, row.parts.length - 1);
      mode = used <= row.content + 0.5 ? "shared" : "own";
    }
    if (header.getAttribute("data-status-row") !== mode) {
      header.setAttribute("data-status-row", mode);
    }
  }

  function projectsNeedSelect(projects, selected) {
    if (projects.length > PROJECT_LINK_LIMIT) {
      return true;
    }
    const linkCount = projects.length + 1;
    if (linkCount <= 1 || (projects.length <= 1 && selected === "")) {
      return false;
    }
    if (narrowProjectNav()) {
      return true;
    }
    const width = Number(win && win.innerWidth);
    if (!Number.isFinite(width)) {
      return false;
    }
    let needed = measureProjectLinks(projects, selected);
    if (needed === null) {
      const metrics = projectNavMetrics();
      const labels = [{ text: t("All projects"), active: selected === "" }];
      for (const project of projects) {
        labels.push({ text: project, active: selected === project });
      }
      needed = metrics.gap * Math.max(0, labels.length - 1);
      for (const label of labels) {
        needed += measureProjectLabel(
          label.text, metrics.fontSize, metrics.fontFamily, label.active ? 600 : 400,
        ) + metrics.paddingX + 2;
      }
    }
    const measured = projectNavAvailableWidth();
    const fallback = Math.max(0, width - (width <= 900 ? 340 : width <= 1200 ? 560 : 700));
    const budget = measured !== null ? measured : fallback;
    if (budget < PROJECT_LINK_MIN_BUDGET) {
      return true;
    }
    return needed > budget;
  }

  function currentProjectControl() {
    const projects = projectList();
    const selected = canonicalProject(state.project, projects);
    const hasData = state.raw !== null || state.model !== null || state.unknownProject || state.noProjects
      || state.projects.length > 0;
    if (!hasData) {
      return "links";
    }
    if (projects.length <= 1 && selected === "") {
      return "label";
    }
    return projectsNeedSelect(projects, selected) ? "select" : "links";
  }

  let renderedProjectControl = "";

  function renderProjects(projects) {
    const container = doc.getElementById("projects");
    if (!container) {
      return;
    }
    container.setAttribute("aria-label", t("Projects"));
    const selected = canonicalProject(state.project, projects);
    const hasData = state.raw !== null || state.model !== null || state.unknownProject || state.noProjects
      || state.projects.length > 0;
    if (!hasData) {
      renderedProjectControl = "links";
      const link = make("a", "nav-link", t("All projects"));
      link.setAttribute("href", urlFor({ project: "" }));
      link.setAttribute("data-focus-key", "project:all");
      link.setAttribute("data-project", "");
      if (selected === "") {
        link.setAttribute("aria-current", "page");
      }
      replaceChildren(container, [link]);
      return;
    }
    if (projects.length <= 1 && selected === "") {
      renderedProjectControl = "label";
      const label = projects.length === 1 ? projects[0] : t("No projects registered");
      const tag = make("span", "project-only", label);
      tag.setAttribute("title", label);
      replaceChildren(container, [tag]);
      return;
    }
    if (projectsNeedSelect(projects, selected)) {
      renderedProjectControl = "select";
      const select = make("select", "project-select");
      select.setAttribute("aria-label", t("Project"));
      select.setAttribute("data-focus-key", "project-select");
      const allLabel = t("All projects ({n})", { n: num(projects.length) });
      const all = make("option", null, allLabel);
      all.setAttribute("value", "");
      all.setAttribute("title", allLabel);
      if (selected === "") {
        all.setAttribute("selected", "");
      }
      select.appendChild(all);
      for (const project of projects) {
        const option = make("option", null, project);
        option.setAttribute("value", project);
        option.setAttribute("title", project);
        if (selected === project) {
          option.setAttribute("selected", "");
        }
        select.appendChild(option);
      }
      select.setAttribute("title", selected === "" ? allLabel : selected);
      replaceChildren(container, [select]);
      return;
    }
    renderedProjectControl = "links";
    const nodes = [];
    const allLink = make("a", "nav-link", t("All projects"));
    allLink.setAttribute("href", urlFor({ project: "" }));
    allLink.setAttribute("data-focus-key", "project:all");
    allLink.setAttribute("data-project", "");
    if (selected === "") {
      allLink.setAttribute("aria-current", "page");
    }
    nodes.push(allLink);
    for (const project of projects) {
      const link = make("a", "nav-link", project);
      link.setAttribute("href", urlFor({ project }));
      link.setAttribute("data-focus-key", `project:${project}`);
      link.setAttribute("data-project", project);
      if (selected === project) {
        link.setAttribute("aria-current", "page");
      }
      nodes.push(link);
    }
    replaceChildren(container, nodes);
  }

  function renderViewsNav() {
    const container = doc.getElementById("views");
    if (!container) {
      return;
    }
    container.setAttribute("aria-label", t("Views"));
    const model = state.unknownProject || state.noProjects ? null : state.model;
    const nodes = [];
    for (const view of views) {
      const link = make("a", "nav-link", t(String(view.label)));
      link.setAttribute("href", urlFor({ view: view.key }));
      link.setAttribute("data-focus-key", `nav:${view.key}`);
      link.setAttribute("data-view", view.key);
      if (state.view === view.key) {
        link.setAttribute("aria-current", "page");
      }
      const badge = checkBadge(view, model);
      if (badge) {
        const badgeNode = make("span", "badge", badge.text === null || badge.text === undefined ? "" : String(badge.text));
        badgeNode.setAttribute("aria-label", badge.label === null || badge.label === undefined ? "" : String(badge.label));
        if (badge.tone) {
          badgeNode.setAttribute("data-tone", String(badge.tone));
        }
        link.appendChild(badgeNode);
      }
      nodes.push(link);
    }
    const replay = make("a", "nav-link", t("Replay"));
    const activeProject = canonicalProject(state.project);
    const query = activeProject === "" ? "" : `?project=${encodeURIComponent(activeProject)}`;
    replay.setAttribute("href", `/replay/${query}`);
    replay.setAttribute("data-focus-key", "nav:replay");
    nodes.push(replay);
    replaceChildren(container, nodes);
  }

  function setToolLabel(button, text) {
    if (!button) {
      return;
    }
    const label = typeof button.querySelector === "function" ? button.querySelector(".tool-label") : null;
    if (label) {
      setTextIfChanged(label, text);
    } else {
      setTextIfChanged(button, text);
    }
  }

  function setHeaderOffset(height) {
    const root = doc.documentElement;
    if (!root || !root.style || !Number.isFinite(height) || height <= 0) {
      return;
    }
    const value = `${Math.ceil(height) + 8}px`;
    if (value !== headerOffset) {
      headerOffset = value;
      root.style.setProperty("--header-offset", value);
    }
  }

  // The header offset follows every change of the header's height from a
  // ResizeObserver, after layout; where there is none it is read here.
  function syncHeaderOffset() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header") : null;
    if (!header || typeof header.getBoundingClientRect !== "function") {
      return;
    }
    if (hasClass(header, "topbar")) {
      syncStatusRow(header);
    }
    if (headerObserver === null) {
      setHeaderOffset(header.getBoundingClientRect().height);
    }
  }

  function observeHeader() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header") : null;
    if (!header || typeof win.ResizeObserver !== "function") {
      return;
    }
    headerObserver = new win.ResizeObserver((entries) => {
      for (const entry of entries) {
        const box = Array.isArray(entry.borderBoxSize) ? entry.borderBoxSize[0] : entry.borderBoxSize;
        setHeaderOffset(box && Number.isFinite(box.blockSize)
          ? box.blockSize
          : entry.target.getBoundingClientRect().height);
      }
    });
    headerObserver.observe(header, { box: "border-box" });
  }

  function renderHeader() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header") : null;
    const active = doc.activeElement;
    const activeKey = focusKey(active);
    const hadHeaderFocus = Boolean(active && header && header.contains(active));
    const projectsContainer = doc.getElementById("projects");
    const hadProjectsFocus = Boolean(active && projectsContainer && projectsContainer.contains(active));

    const skip = typeof doc.querySelector === "function" ? doc.querySelector(".skip-link") : null;
    if (skip) {
      setTextIfChanged(skip, t("Skip to content"));
    }

    renderViewsNav();
    renderProjects(projectList());

    const controls = typeof doc.querySelector === "function" ? doc.querySelector(".refresh-controls") : null;
    if (controls) {
      controls.setAttribute("aria-label", t("Refresh controls"));
    }
    const toggle = doc.getElementById("refresh-toggle");
    if (toggle) {
      setToolLabel(toggle, t(state.paused ? "Resume" : "Pause"));
      toggle.setAttribute("aria-label", t(state.paused ? "Resume refresh" : "Pause refresh"));
      toggle.setAttribute("aria-pressed", state.paused ? "true" : "false");
      toggle.setAttribute("data-paused", state.paused ? "true" : "false");
    }
    const nowButton = doc.getElementById("refresh-now");
    if (nowButton) {
      setToolLabel(nowButton, t("Refresh"));
      nowButton.setAttribute("aria-label", t("Refresh now"));
    }
    const language = doc.getElementById("language");
    if (language) {
      language.setAttribute("aria-label", t("Language"));
      if (typeof language.querySelectorAll === "function") {
        for (const button of language.querySelectorAll("button")) {
          const key = button.getAttribute("data-focus-key");
          if (key === "language:en") {
            button.setAttribute("aria-pressed", locale() === "en" ? "true" : "false");
          } else if (key === "language:zh") {
            button.setAttribute("aria-pressed", locale() === "zh" ? "true" : "false");
          }
        }
      }
    }

    const needs = state.unknownProject || state.noProjects || !state.model
      ? 0
      : state.model.needs.length;
    doc.title = needs > 0
      ? `(${needs}) ${t("devflow Dashboard")}`
      : t("devflow Dashboard");
    syncHeaderOffset();

    if (hadHeaderFocus && activeKey) {
      const next = findFocusKey(activeKey);
      if (next && next !== doc.activeElement) {
        focusNode(next);
        return;
      }
    }
    if (hadProjectsFocus) {
      const selected = canonicalProject(state.project, projectList());
      const candidates = [
        renderedProjectControl === "select" ? "project-select" : "",
        selected === "" ? "project:all" : `project:${selected}`,
        "project:all",
        "project-select",
      ];
      for (const key of candidates) {
        if (!key) {
          continue;
        }
        const next = findFocusKey(key);
        if (next && next !== doc.activeElement) {
          focusNode(next);
          break;
        }
      }
    }
  }

  function computeStatusKind() {
    if (state.statusIssue !== "") {
      return state.contentAt > 0 ? "stale" : "error";
    }
    if (state.unknownProject) {
      return "unknown-project";
    }
    if (state.noProjects) {
      return "no-projects";
    }
    if (state.contentAt === 0) {
      return "loading";
    }
    if (state.paused) {
      return "paused";
    }
    return "ok";
  }

  function statusTextFor(kind) {
    switch (kind) {
      case "loading":
        return t("Loading...");
      case "ok":
        return t("Updated");
      case "paused":
        return t("Paused");
      case "stale":
      case "error":
        if (state.statusIssue === "render") {
          return t("Cannot display data");
        }
        return state.statusIssue === "timeout"
          ? t("The service did not answer in 10 seconds")
          : t("Cannot reach the service");
      case "unknown-project":
        return state.project === ""
          ? t("Project is not registered")
          : t("Project {name} is not registered.", { name: state.project });
      case "no-projects":
        return t("No projects registered");
      default:
        return "";
    }
  }

  function updateStatus() {
    const status = doc.getElementById("status");
    if (!status) {
      return;
    }
    const kind = computeStatusKind();
    const text = statusTextFor(kind);
    if (status.getAttribute("data-state") !== kind) {
      status.setAttribute("data-state", kind);
    }
    const label = status.querySelector(".status-text");
    if (label && label.textContent !== text) {
      label.textContent = text;
    }
    // A status cut short beside the views shows its whole text on hover.
    if (text === "") {
      if (status.getAttribute("title") !== null) {
        status.removeAttribute("title");
      }
    } else if (status.getAttribute("title") !== text) {
      status.setAttribute("title", text);
    }
  }

  function updateStatusTime() {
    const time = doc.getElementById("status-time");
    if (!time) {
      return;
    }
    const kind = computeStatusKind();
    let text = "";
    let title = "";
    if (state.contentAt > 0 && kind !== "unknown-project" && kind !== "loading") {
      const age = Math.max(0, (now() - state.contentAt) / 1000);
      const shown = dur(age);
      text = kind === "stale"
        ? t("content from {d} ago", { d: shown })
        : t("{d} ago", { d: shown });
      title = absTime(state.contentAt);
    }
    if (time.textContent !== text) {
      time.textContent = text;
    }
    const currentTitle = time.getAttribute("title");
    if (title === "") {
      if (currentTitle !== null) {
        time.removeAttribute("title");
      }
    } else if (currentTitle !== title) {
      time.setAttribute("title", title);
    }
  }

  // ---- rendering ------------------------------------------------------------

  function renderContent(view, model, ctx, hooks) {
    renderDepth += 1;
    try {
      return renderer.render(view, model, ctx, hooks);
    } finally {
      renderDepth -= 1;
    }
  }

  // A page state change made while a render runs is rendered right after it.
  // It changes nothing the model is built from, so the last model is reused.
  function renderUiChange() {
    if (!started || stopped) {
      return;
    }
    if (renderDepth > 0) {
      if (!uiRenderQueued) {
        uiRenderQueued = true;
        Promise.resolve().then(() => {
          uiRenderQueued = false;
          renderUiChange();
        });
      }
      return;
    }
    renderViews({ header: false, reuseModel: true });
  }

  function clearContent() {
    if (stopped) {
      return;
    }
    renderContent(EMPTY_VIEW, null, makeCtx(null));
  }

  // A view entry sets usesObserve to false, or to a function of the current
  // layout, when it stops reading observe data; any other view is rendered
  // for observe answers.
  function viewUsesObserve(view) {
    if (!isObject(view)) {
      return true;
    }
    if (typeof view.usesObserve === "function") {
      return Boolean(view.usesObserve(state.layout));
    }
    return view.usesObserve !== false;
  }

  // An observe answer renders the active view only if the view uses observe
  // data. Otherwise only the model and the view tab badges are refreshed, and
  // an answer that changes no data, such as a loading flag, does nothing.
  function renderObserveAnswer({ header = false } = {}) {
    if (viewUsesObserve(findView(state.view)) || !state.raw || state.unknownProject || state.noProjects) {
      renderViews({ header });
      return;
    }
    if (header) {
      state.model = buildCurrentModel(state.raw);
      renderHeader();
    }
  }

  // Observe answers that belong to the active refresh round render together
  // when the round ends; any other answer renders at once.
  function requestRender({ header = false } = {}, batch = null) {
    if (stopped) {
      return;
    }
    if (batch !== null && batch === activeRenderBatch) {
      batch.pending = true;
      if (header) {
        batch.header = true;
      }
      return;
    }
    renderObserveAnswer({ header });
  }

  function beginRenderBatch() {
    const batch = { pending: false, header: false };
    activeRenderBatch = batch;
    return batch;
  }

  function flushRenderBatch(batch) {
    if (stopped || batch === null || activeRenderBatch !== batch || !batch.pending) {
      return;
    }
    const header = batch.header;
    batch.pending = false;
    batch.header = false;
    renderObserveAnswer({ header });
  }

  function endRenderBatch(batch) {
    if (batch === null || activeRenderBatch !== batch) {
      return;
    }
    flushRenderBatch(batch);
    activeRenderBatch = null;
  }

  function setSingleMarker(model) {
    const single = Boolean(model && model.ctx && model.ctx.single);
    const value = single ? "true" : "false";
    if (contentRoot.getAttribute("data-single") !== value) {
      contentRoot.setAttribute("data-single", value);
    }
  }

  // Interface changes (page state, a view's own render request, a view switch,
  // a language switch) pass reuseModel to render with the last model while
  // nothing it was built from has changed.
  function renderViews({ header = false, reuseModel = false, hooks = undefined } = {}) {
    if (stopped) {
      return true;
    }
    if (state.unknownProject) {
      const result = renderNotice("unknown");
      if (!result.ok) {
        state.statusIssue = "render";
        updateStatus();
        updateStatusTime();
        return false;
      }
      if (header) {
        renderHeader();
      }
      return true;
    }
    if (state.noProjects) {
      const result = renderNotice("no-projects");
      if (!result.ok) {
        state.statusIssue = "render";
        updateStatus();
        updateStatusTime();
        return false;
      }
      if (header) {
        renderHeader();
      }
      return true;
    }
    if (!state.raw) {
      clearContent();
      return true;
    }
    const model = (reuseModel && reusableModel()) || buildCurrentModel(state.raw);
    const view = findView(state.view);
    if (!view || typeof view.blocks !== "function") {
      state.statusIssue = "render";
      updateStatus();
      updateStatusTime();
      return false;
    }
    setSingleMarker(model);
    const result = renderContent(view, model, makeCtx(model), hooks);
    if (!result.ok) {
      state.statusIssue = "render";
      updateStatus();
      updateStatusTime();
      return false;
    }
    state.model = model;
    if (header) {
      renderHeader();
    }
    return true;
  }

  // ---- observe --------------------------------------------------------------

  // batch is the refresh round that asks for the detail, or null when the
  // user asks for it; the request renders with that round or at once.
  function startDetailRequest(project, target, batch) {
    const key = `${project}\u0000${target}`;
    const existing = detailInFlight.get(key);
    if (existing !== undefined) {
      return existing.work;
    }
    const epoch = observeEpoch;
    const entry = ensureObserveEntry(project);
    const request = { work: null, batch };
    entry.loading[target] = true;
    requestRender({ header: false }, request.batch);
    const work = (async () => {
      const trains = await loadTrains();
      if (stopped || epoch !== observeEpoch) {
        return null;
      }
      if (trains === null) {
        delete entry.loading[target];
        entry.detailErrors[target] = TRAINS_UNAVAILABLE_MESSAGE;
        recomputeObserveStale(entry);
        requestRender({ header: true }, request.batch);
        return hasOwn(entry.details, target) ? entry.details[target] : null;
      }
      const result = await trains.requestObserveTrain(project, target, observeTransport);
      if (stopped || epoch !== observeEpoch) {
        return null;
      }
      delete entry.loading[target];
      if (result.kind === "ok") {
        const detail = trains.normalizeTrainView(result.body);
        entry.details[target] = detail;
        delete entry.detailErrors[target];
        recomputeObserveStale(entry);
        requestRender({ header: true }, request.batch);
        return detail;
      }
      entry.detailErrors[target] = result.kind === "unavailable"
        ? TRAINS_UNAVAILABLE_MESSAGE
        : result.message;
      recomputeObserveStale(entry);
      requestRender({ header: true }, request.batch);
      return hasOwn(entry.details, target) ? entry.details[target] : null;
    })().catch(() => {
      if (stopped || epoch !== observeEpoch) {
        return null;
      }
      delete entry.loading[target];
      return null;
    }).finally(() => {
      if (detailInFlight.get(key) === request) {
        detailInFlight.delete(key);
      }
    });
    request.work = work;
    detailInFlight.set(key, request);
    return work;
  }

  function ensureTrainDetail(project, target) {
    if (stopped || state.unknownProject || state.noProjects ||
        typeof project !== "string" || project === "" ||
        typeof target !== "string" || target === "") {
      return Promise.resolve(null);
    }
    const entry = ensureObserveEntry(project);
    const key = `${project}\u0000${target}`;
    const existing = detailInFlight.get(key);
    if (existing !== undefined) {
      // The user now waits for this answer, so it leaves its round.
      existing.batch = null;
      return existing.work;
    }
    if (hasOwn(entry.details, target) && entry.details[target] !== null &&
        entry.details[target] !== undefined && !(hasOwn(entry.detailErrors, target) && entry.detailErrors[target] !== "")) {
      return Promise.resolve(entry.details[target]);
    }
    return startDetailRequest(project, target, null);
  }

  function targetBusy(target) {
    return isObject(target) && typeof target.target === "string" && target.target !== "" &&
      (Number(target.open_segments) > 0 || Number(target.failed_segments) > 0);
  }

  function trainDetailsShown() {
    return state.view === "work" && state.layout !== "plan";
  }

  function detailTargets(project) {
    const entry = ensureObserveEntry(project);
    if (entry.unavailable || !entry.fleet || !Array.isArray(entry.fleet.targets)) {
      return [];
    }
    const targets = new Set();
    for (const target of entry.fleet.targets) {
      if (!isObject(target) || typeof target.target !== "string" || target.target === "") {
        continue;
      }
      const name = target.target;
      const expanded = ui.get(`train:${project}:${name}`, false) === true;
      const hasDetail =
        hasOwn(entry.details, name) && entry.details[name] !== null && entry.details[name] !== undefined;
      if (targetBusy(target) || expanded || hasDetail) {
        targets.add(name);
      }
    }
    return Array.from(targets);
  }

  function visibleProjects() {
    if (state.project !== "") {
      return [state.project];
    }
    return uniqueStrings(state.raw && Array.isArray(state.raw.projects) ? state.raw.projects : []);
  }

  function requestVisibleTrainDetails() {
    if (stopped || state.unknownProject || state.noProjects || !trainDetailsShown()) {
      return;
    }
    const requests = [];
    for (const project of visibleProjects()) {
      for (const target of detailTargets(project)) {
        requests.push([project, target]);
      }
    }
    if (requests.length === 0) {
      return;
    }
    const batch = beginRenderBatch();
    try {
      for (const [project, target] of requests) {
        startDetailRequest(project, target, batch);
      }
    } finally {
      endRenderBatch(batch);
    }
  }

  function pruneDetailErrors(entry, project) {
    if (!entry.fleet || !Array.isArray(entry.fleet.targets)) {
      return;
    }
    const present = new Map();
    for (const target of entry.fleet.targets) {
      if (isObject(target) && typeof target.target === "string" && target.target !== "") {
        present.set(target.target, targetBusy(target));
      }
    }
    for (const target of Object.keys(entry.detailErrors)) {
      if (!present.has(target)) {
        delete entry.detailErrors[target];
        continue;
      }
      const expanded = ui.get(`train:${project}:${target}`, false) === true;
      const hasDetail =
        hasOwn(entry.details, target) && entry.details[target] !== null && entry.details[target] !== undefined;
      if (!present.get(target) && !expanded && !hasDetail) {
        delete entry.detailErrors[target];
      }
    }
  }

  function applyObserveStreams(entry, fleetResult, reportResult, project, trains) {
    const flags = { fleetUnavailable: false, reportUnavailable: false };
    let anyOk = false;
    if (fleetResult.kind === "ok") {
      entry.fleet = trains.normalizeFleetView(fleetResult.body);
      entry.fleetError = "";
      pruneDetailErrors(entry, project);
      anyOk = true;
    } else if (fleetResult.kind === "unavailable") {
      flags.fleetUnavailable = true;
    } else {
      entry.fleetError = fleetResult.message;
    }
    if (reportResult.kind === "ok") {
      entry.report = trains.normalizeReportView(reportResult.body);
      entry.reportError = "";
      anyOk = true;
    } else if (reportResult.kind === "unavailable") {
      flags.reportUnavailable = true;
    } else {
      entry.reportError = reportResult.message;
    }
    if (anyOk) {
      entry.updatedAt = new Date(now()).toISOString();
    }
    if (flags.fleetUnavailable && flags.reportUnavailable) {
      entry.fleetError = "";
      entry.reportError = "";
      entry.unavailable = true;
      entry.stale = entry.fleet !== null || entry.report !== null;
      return;
    }
    entry.unavailable = false;
    if (flags.fleetUnavailable) {
      entry.fleetError = TRAINS_UNAVAILABLE_MESSAGE;
    }
    if (flags.reportUnavailable) {
      entry.reportError = TRAINS_UNAVAILABLE_MESSAGE;
    }
    entry.stale = entry.fleetError !== "" || entry.reportError !== "" || hasDetailErrors(entry);
  }

  async function refreshObserveStreams(project, batch) {
    const epoch = observeEpoch;
    const entry = ensureObserveEntry(project);
    const trains = await loadTrains();
    if (stopped || epoch !== observeEpoch) {
      return null;
    }
    if (trains === null) {
      entry.fleetError = "";
      entry.reportError = "";
      entry.unavailable = true;
      entry.stale = entry.fleet !== null || entry.report !== null;
      requestRender({ header: true }, batch);
      return { project, targets: [] };
    }
    const [fleetResult, reportResult] = await Promise.all([
      trains.requestObserveFleet(project, observeTransport).catch(() => ({ kind: "error", message: "Request failed" })),
      trains.requestObserveReport(project, observeTransport).catch(() => ({ kind: "error", message: "Request failed" })),
    ]);
    if (stopped || epoch !== observeEpoch) {
      return null;
    }
    applyObserveStreams(entry, fleetResult, reportResult, project, trains);
    requestRender({ header: true }, batch);
    return { project, targets: detailTargets(project) };
  }

  function detailSettledForRefresh(project, target) {
    const entry = ensureObserveEntry(project);
    const hasDetail =
      hasOwn(entry.details, target) && entry.details[target] !== null && entry.details[target] !== undefined;
    const hasError = hasOwn(entry.detailErrors, target) && entry.detailErrors[target] !== "";
    const expanded = ui.get(`train:${project}:${target}`, false) === true;
    return (hasDetail || hasError) && !expanded;
  }

  function cancelObserve() {
    observeEpoch += 1;
    observeInFlight = null;
    activeRenderBatch = null;
    for (const controller of Array.from(observeControllers)) {
      try {
        controller.abort();
      } catch (_) {
        // The request may already have finished.
      }
    }
    observeControllers.clear();
    detailInFlight.clear();
    for (const project of Object.keys(state.observe)) {
      const entry = state.observe[project];
      for (const target of Object.keys(entry.loading)) {
        delete entry.loading[target];
      }
    }
  }

  function triggerObserveRound(raw, selectedProject) {
    if (stopped || state.unknownProject || state.noProjects || observeInFlight !== null) {
      return observeInFlight;
    }
    const projects = selectedProject !== ""
      ? [selectedProject]
      : uniqueStrings(raw && Array.isArray(raw.projects) ? raw.projects : []);
    if (projects.length === 0) {
      return null;
    }
    const epoch = observeEpoch;
    const batch = beginRenderBatch();
    let round;
    round = (async () => {
      const prepared = await Promise.all(projects.map((project) => refreshObserveStreams(project, batch)));
      if (stopped || epoch !== observeEpoch || activeRenderBatch !== batch) {
        return;
      }
      if (!trainDetailsShown()) {
        return;
      }
      const detailWork = [];
      let needsLoadingRender = false;
      for (const item of prepared) {
        if (!item) {
          continue;
        }
        for (const target of item.targets) {
          if (!detailSettledForRefresh(item.project, target)) {
            needsLoadingRender = true;
          }
          detailWork.push(startDetailRequest(item.project, target, batch));
        }
      }
      if (needsLoadingRender) {
        flushRenderBatch(batch);
      }
      await Promise.all(detailWork);
    })()
      .catch(() => undefined)
      .finally(() => {
        if (observeInFlight === round) {
          observeInFlight = null;
        }
        endRenderBatch(batch);
      });
    observeInFlight = round;
    return round;
  }

  // ---- dashboard requests and state --------------------------------

  function cancelDashboardRequest() {
    requestEpoch += 1;
    const request = dashboardRequest;
    dashboardRequest = null;
    dashboardInFlight = null;
    if (!request) {
      return;
    }
    if (request.timerId) {
      timers.clearTimeout(request.timerId);
      request.timerId = 0;
    }
    try {
      request.controller.abort();
    } catch (_) {
      // The request may already have finished.
    }
    if (typeof request.reject === "function") {
      try {
        request.reject(new Error("dashboard request cancelled"));
      } catch (_) {
        // The race may already have settled.
      }
    }
  }

  async function fetchDashboard(project, signal) {
    const url = project === ""
      ? DASHBOARD_URL
      : `${DASHBOARD_URL}?project=${encodeURIComponent(project)}`;
    const response = await fetchImpl(url, {
      method: "GET",
      cache: "no-store",
      headers: { Accept: DASHBOARD_ACCEPT },
      signal,
    });
    if (response.status === 404) {
      let body = null;
      try {
        body = await response.json();
      } catch (_) {
        body = null;
      }
      if (isObject(body) && body.type === UNKNOWN_PROJECT_TYPE) {
        return { kind: "unknown" };
      }
      return { kind: "error" };
    }
    if (response.status !== 200) {
      return { kind: "error" };
    }
    let text;
    try {
      text = await response.text();
    } catch (_) {
      return { kind: "error" };
    }
    const reusableCache =
      lastDashboardRaw !== null &&
      state.raw === lastDashboardRaw &&
      project === lastDashboardProject &&
      state.statusIssue === "" &&
      !state.unknownProject &&
      !state.noProjects;
    if (reusableCache && text === lastDashboardText) {
      return { kind: "unchanged" };
    }
    if (reusableCache) {
      const previousNow = /^\s*\{\s*"now"\s*:\s*"([^"]*)"/.exec(lastDashboardText || "");
      const currentNow = /^\s*\{\s*"now"\s*:\s*"([^"]*)"/.exec(text);
      if (
        previousNow !== null &&
        currentNow !== null &&
        (lastDashboardText || "").slice(previousNow[0].length) === text.slice(currentNow[0].length)
      ) {
        const previousMs = Date.parse(previousNow[1]);
        const currentMs = Date.parse(currentNow[1]);
        lastDashboardText = text;
        if (
          Number.isFinite(previousMs) &&
          Number.isFinite(currentMs) &&
          Math.floor(previousMs / 60000) === Math.floor(currentMs / 60000)
        ) {
          return { kind: "unchanged" };
        }
        const raw = { ...lastDashboardRaw, now: currentNow[1] };
        lastDashboardRaw = raw;
        return { kind: "ok", raw };
      }
    }
    let body;
    try {
      body = JSON.parse(text);
    } catch (_) {
      return { kind: "error" };
    }
    if (!isValidDashboard(body)) {
      return { kind: "error" };
    }
    lastDashboardText = text;
    lastDashboardProject = project;
    lastDashboardRaw = body;
    return { kind: "ok", raw: body };
  }

  function commitDashboardRaw(raw) {
    state.project = canonicalProject(state.project, raw.projects);
    if (Array.isArray(raw.projects) && raw.projects.length === 0) {
      cancelObserve();
      const result = renderNotice("no-projects");
      if (!result.ok) {
        state.statusIssue = "render";
        updateStatus();
        updateStatusTime();
        return false;
      }
      state.raw = raw;
      state.projects = uniqueStrings(raw.projects);
      state.model = null;
      state.unknownProject = false;
      state.noProjects = true;
      state.statusIssue = "";
      state.contentAt = now();
      renderHeader();
      updateStatus();
      updateStatusTime();
      return true;
    }
    const model = buildCurrentModel(raw);
    const view = findView(state.view);
    if (!view || typeof view.blocks !== "function") {
      state.statusIssue = "render";
      updateStatus();
      updateStatusTime();
      return false;
    }
    setSingleMarker(model);
    const result = renderContent(view, model, makeCtx(model));
    if (!result.ok) {
      state.statusIssue = "render";
      updateStatus();
      updateStatusTime();
      return false;
    }
    state.raw = raw;
    state.projects = uniqueStrings(raw.projects);
    state.model = model;
    state.unknownProject = false;
    state.noProjects = false;
    state.statusIssue = "";
    state.contentAt = now();
    renderHeader();
    updateStatus();
    updateStatusTime();
    triggerObserveRound(raw, state.project);
    return true;
  }

  function handleDashboardResult(outcome) {
    if (outcome.kind === "unchanged") {
      state.statusIssue = "";
      state.unknownProject = false;
      state.noProjects = false;
      state.contentAt = now();
      renderHeader();
      updateStatus();
      updateStatusTime();
      triggerObserveRound(state.raw, state.project);
      return;
    }
    if (outcome.kind === "unknown") {
      cancelObserve();
      state.unknownProject = true;
      state.noProjects = false;
      state.statusIssue = "";
      const result = renderNotice("unknown");
      if (!result.ok) {
        state.statusIssue = "render";
      }
      renderHeader();
      updateStatus();
      updateStatusTime();
      return;
    }
    if (outcome.kind === "error" || outcome.kind === "timeout") {
      state.statusIssue = outcome.kind === "timeout" ? "timeout" : "network";
      updateStatus();
      updateStatusTime();
      return;
    }
    commitDashboardRaw(outcome.raw);
  }

  function requestDashboard() {
    if (stopped) {
      return Promise.resolve(false);
    }
    if (dashboardInFlight !== null) {
      return dashboardInFlight;
    }
    const controller = new AbortController();
    let rejectTimeout;
    const timeoutPromise = new Promise((_, reject) => {
      rejectTimeout = reject;
    });
    const request = {
      controller,
      timerId: 0,
      reject: (error) => rejectTimeout(error),
      promise: null,
    };
    let timedOut = false;
    request.timerId = timers.setTimeout(() => {
      timedOut = true;
      controller.abort();
      rejectTimeout(new Error("dashboard request timed out"));
    }, TIMEOUT_MS);
    const epoch = ++requestEpoch;
    const requestProject = state.project;
    const work = (async () => {
      let outcome;
      try {
        outcome = await Promise.race([
          fetchDashboard(requestProject, controller.signal),
          timeoutPromise,
        ]);
      } catch (_) {
        outcome = { kind: "error" };
      }
      if (timedOut && outcome.kind === "error") {
        outcome = { kind: "timeout" };
      }
      if (stopped || epoch !== requestEpoch || requestProject !== state.project) {
        return outcome;
      }
      try {
        handleDashboardResult(outcome);
      } catch (_) {
        state.statusIssue = "render";
        updateStatus();
        updateStatusTime();
      }
      return outcome;
    })();
    request.promise = work;
    dashboardRequest = request;
    dashboardInFlight = work;
    work.finally(() => {
      if (request.timerId) {
        timers.clearTimeout(request.timerId);
        request.timerId = 0;
      }
      if (dashboardInFlight === work) {
        dashboardInFlight = null;
      }
      if (dashboardRequest === request) {
        dashboardRequest = null;
      }
    });
    return work;
  }

  function refreshNow() {
    if (stopped) {
      return Promise.resolve(false);
    }
    return requestDashboard();
  }

  // ---- navigation and language --------------------------------------------

  function navigate(viewKey, anchor, options) {
    if (stopped || typeof viewKey !== "string" || !viewKeys.has(viewKey)) {
      return;
    }
    const keepUrl = isObject(options) && options.keepUrl === true;
    const nextLayout = viewKey === "work" && (anchor === "plan" || anchor === "board" || anchor === "trains")
      ? (anchor === "plan" ? "plan" : "board")
      : state.layout;
    const detailsShown = trainDetailsShown();
    const changed = state.view !== viewKey || state.layout !== nextLayout;
    state.view = viewKey;
    state.layout = nextLayout;
    if (changed && !keepUrl) {
      syncUrl();
    }
    if (!detailsShown && trainDetailsShown()) {
      requestVisibleTrainDetails();
    }
    renderHeader();
    renderViews({ header: false, reuseModel: true });
    if (anchor !== undefined && anchor !== null && anchor !== "") {
      const target = doc.getElementById(String(anchor));
      if (target) {
        target.setAttribute("tabindex", "-1");
        target.setAttribute("data-focus-key", `section:${String(anchor)}`);
        if (typeof target.scrollIntoView === "function") {
          try {
            target.scrollIntoView({ block: "start" });
          } catch (_) {
            try {
              target.scrollIntoView();
            } catch (_) {
              // Scrolling is best effort.
            }
          }
        }
        focusNode(target);
      } else {
        focusNode(doc.getElementById("content"));
      }
    }
  }

  function resetProjectForLoad() {
    // Project-scoped raw data and notices must not render under another project.
    state.raw = null;
    state.model = null;
    state.contentAt = 0;
    state.statusIssue = "";
    state.unknownProject = false;
    state.noProjects = false;
    clearContent();
    renderHeader();
    updateStatus();
    updateStatusTime();
  }

  function switchProject(project) {
    const next = canonicalProject(typeof project === "string" ? project : "");
    if (next === canonicalProject(state.project)) {
      return;
    }
    cancelDashboardRequest();
    cancelObserve();
    state.project = next;
    resetProjectForLoad();
    syncUrl();
    requestDashboard();
  }

  function handlePopState() {
    if (stopped) {
      return;
    }
    const parsed = parseLocation();
    const currentProject = canonicalProject(state.project);
    if (currentProject !== state.project) {
      state.project = currentProject;
    }
    const projectChanged = parsed.project !== currentProject;
    const viewChanged = parsed.view !== state.view || parsed.layout !== state.layout;
    const detailsShown = trainDetailsShown();
    if (projectChanged) {
      cancelDashboardRequest();
      cancelObserve();
      state.project = parsed.project;
      state.view = parsed.view;
      state.layout = parsed.layout;
      resetProjectForLoad();
      if (!detailsShown && trainDetailsShown()) {
        requestVisibleTrainDetails();
      }
      requestDashboard();
      return;
    }
    state.view = parsed.view;
    state.layout = parsed.layout;
    if (!detailsShown && trainDetailsShown()) {
      requestVisibleTrainDetails();
    }
    if (viewChanged) {
      renderHeader();
      renderViews({ header: false, reuseModel: true });
      updateStatus();
      updateStatusTime();
    }
  }

  function handleLocaleChange() {
    if (stopped || !started) {
      return;
    }
    if (state.model) {
      state.model = relocalizedModel(state.model);
    }
    // The document language changes after the renderer has read the page
    // state and before it commits, and the header follows the content, so the
    // new language and content are laid out once and the header measures only
    // its own change.
    let languageApplied = false;
    const applyLanguage = () => {
      if (!languageApplied) {
        languageApplied = true;
        applyDocumentLanguage();
      }
    };
    renderViews({ header: false, reuseModel: true, hooks: { beforeCommit: applyLanguage } });
    applyLanguage();
    renderHeader();
    updateStatus();
    updateStatusTime();
  }

  // ---- events and lifecycle ------------------------------------------------

  function handleProjectsClick(event) {
    if (stopped || !event || !event.target) {
      return;
    }
    const target = event.target;
    const anchor = typeof target.closest === "function" ? target.closest("a") : null;
    if (!anchor) {
      return;
    }
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    const project = anchor.getAttribute("data-project");
    switchProject(project === null ? "" : project);
  }

  function handleProjectsChange(event) {
    if (stopped || !event || !event.target) {
      return;
    }
    const target = event.target;
    if (String(target.tagName || "").toUpperCase() !== "SELECT") {
      return;
    }
    switchProject(typeof target.value === "string" ? target.value : "");
  }

  function handleViewsClick(event) {
    if (stopped || !event || !event.target) {
      return;
    }
    const target = event.target;
    const anchor = typeof target.closest === "function" ? target.closest("a") : null;
    if (!anchor) {
      return;
    }
    if (anchor.getAttribute("data-focus-key") === "nav:replay") {
      return;
    }
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    const viewKey = anchor.getAttribute("data-view");
    if (!viewKey || !viewKeys.has(viewKey)) {
      return;
    }
    event.preventDefault();
    navigate(viewKey);
  }

  function handleLanguageClick(event) {
    if (stopped || !event || !event.target) {
      return;
    }
    const target = event.target;
    const button = typeof target.closest === "function" ? target.closest("button") : null;
    if (!button) {
      return;
    }
    const key = button.getAttribute("data-focus-key");
    if (key === "language:en") {
      setLocale("en");
    } else if (key === "language:zh") {
      setLocale("zh");
    }
  }

  function handleRefreshToggle() {
    if (stopped) {
      return;
    }
    state.paused = !state.paused;
    renderHeader();
    updateStatus();
    updateStatusTime();
  }

  function handleRefreshNow() {
    if (stopped) {
      return;
    }
    refreshNow();
  }

  function handleVisibilityChange() {
    if (stopped) {
      return;
    }
    if (doc.visibilityState === "hidden") {
      writeLastSeen();
      return;
    }
    if (doc.visibilityState === "visible" && !state.paused) {
      requestDashboard();
    }
  }

  function handlePageHide() {
    if (stopped) {
      return;
    }
    writeLastSeen();
  }

  function handleResize() {
    if (stopped) {
      return;
    }
    syncHeaderOffset();
    if (currentProjectControl() === renderedProjectControl) {
      return;
    }
    renderHeader();
  }

  function autoRefreshTick() {
    if (stopped || state.paused || dashboardInFlight !== null || doc.visibilityState === "hidden") {
      return;
    }
    requestDashboard();
  }

  function clockTick() {
    if (stopped) {
      return;
    }
    updateStatusTime();
  }

  function attachListeners() {
    addListener(doc.getElementById("projects"), "click", handleProjectsClick);
    addListener(doc.getElementById("projects"), "change", handleProjectsChange);
    addListener(doc.getElementById("views"), "click", handleViewsClick);
    addListener(doc.getElementById("language"), "click", handleLanguageClick);
    addListener(doc.getElementById("refresh-toggle"), "click", handleRefreshToggle);
    addListener(doc.getElementById("refresh-now"), "click", handleRefreshNow);
    addListener(doc, "visibilitychange", handleVisibilityChange);
    addListener(win, "popstate", handlePopState);
    addListener(win, "pagehide", handlePageHide);
    addListener(win, "resize", handleResize);
    unsubscribeLocale = onLocale(handleLocaleChange);
  }

  function start() {
    if (started) {
      return;
    }
    started = true;
    stopped = false;
    applyDocumentLanguage();
    state.lastSeen = readLastSeen();
    const parsed = parseLocation();
    state.project = parsed.project;
    state.view = parsed.view;
    state.layout = parsed.layout;
    attachListeners();
    observeHeader();
    renderHeader();
    updateStatus();
    updateStatusTime();
    refreshTimer = timers.setInterval(autoRefreshTick, REFRESH_MS);
    clockTimer = timers.setInterval(clockTick, CLOCK_MS);
    requestDashboard();
  }

  function stop() {
    if (stopped) {
      return;
    }
    stopped = true;
    if (refreshTimer) {
      timers.clearInterval(refreshTimer);
      refreshTimer = 0;
    }
    if (clockTimer) {
      timers.clearInterval(clockTimer);
      clockTimer = 0;
    }
    cancelDashboardRequest();
    cancelObserve();
    removeListeners();
    if (headerObserver !== null) {
      headerObserver.disconnect();
      headerObserver = null;
    }
    if (typeof unsubscribeLocale === "function") {
      try {
        unsubscribeLocale();
      } catch (_) {
        // The listener may already have been removed.
      }
    }
    unsubscribeLocale = null;
  }

  return {
    start,
    stop,
    refreshNow,
  };
}
