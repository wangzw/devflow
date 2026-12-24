// Refresh kernel: initial load, polling, request coalescing, timeout, stale and
// unknown-project states, the observe cache, the header and URL state, and the
// view context handed to the shared renderer.

import { applyDocumentLanguage, locale, onLocale, setLocale, t } from "/shared/i18n.js";
import { absTime } from "/shared/time.js";
import { dur } from "/shared/ui.js";
import { TRAINS_UNAVAILABLE_MESSAGE, loadTrains } from "./trains-loader.js";
import { buildModel } from "./model.js";
import { createRenderer, createUiStore, stableSignature } from "./patch.js";
import { VIEWS } from "./views.js";

const REFRESH_MS = 5000;
const CLOCK_MS = 1000;
const TIMEOUT_MS = 10000;
const PROJECT_LINK_LIMIT = 4;
const NARROW_PROJECT_WIDTH = 760;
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
  const ui = createUiStore();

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
  let unsubscribeLocale = null;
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
        renderViews({ header: false });
      },
      refreshNow() {
        return refreshNow();
      },
      ensureTrainDetail(project, target) {
        return ensureTrainDetail(project, target);
      },
    });
  }

  function buildCurrentModel(raw) {
    return buildModel(raw, state.project, derivedObserveState(), { now: now() });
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
    return renderer.render(noticeView, model, makeCtx(model));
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
    const width = Number(win && win.innerWidth);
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
    } else if (Number.isFinite(width)) {
      // Fallback values mirror the breakpoints in style.css.
      if (width <= 520) {
        fontSize = 12;
        paddingX = 8;
      } else if (width <= 760) {
        fontSize = 12;
        paddingX = 10;
      } else if (width <= 1200) {
        fontSize = 12;
        paddingX = 14;
      } else {
        fontSize = 13;
        paddingX = 20;
      }
      if (doc.body && typeof win.getComputedStyle === "function") {
        const bodyFont = win.getComputedStyle(doc.body).fontFamily;
        if (bodyFont) {
          fontFamily = bodyFont;
        }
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

  function projectNavAvailableWidth() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header.topbar") : null;
    if (!header || typeof win.getComputedStyle !== "function") {
      return null;
    }
    const headerStyle = win.getComputedStyle(header);
    const paddingLeft = parseFloat(headerStyle.paddingLeft) || 0;
    const paddingRight = parseFloat(headerStyle.paddingRight) || 0;
    const gap = parseFloat(headerStyle.columnGap || headerStyle.gap || "") || 0;
    let used = 0;
    let visibleCount = 0;
    const children = header.children ? Array.from(header.children) : [];
    for (const child of children) {
      const style = win.getComputedStyle(child);
      if (style.display === "none") {
        continue;
      }
      visibleCount += 1;
      if (child.id === "projects") {
        continue;
      }
      used += child.getBoundingClientRect().width;
    }
    const contentWidth = Number.isFinite(header.clientWidth)
      ? header.clientWidth - paddingLeft - paddingRight
      : Number(win.innerWidth) - paddingLeft - paddingRight;
    const available = contentWidth - used - gap * Math.max(0, visibleCount - 1);
    return Number.isFinite(available) && available > 0 ? available - 8 : 0;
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
      const all = make("option", null, t("All projects"));
      all.setAttribute("value", "");
      all.setAttribute("title", t("All projects"));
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
      select.setAttribute("title", selected === "" ? t("All projects") : selected);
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

  function syncHeaderOffset() {
    const header = typeof doc.querySelector === "function" ? doc.querySelector("header") : null;
    const root = doc.documentElement;
    if (!header || !root || !root.style || typeof header.getBoundingClientRect !== "function") {
      return;
    }
    const height = header.getBoundingClientRect().height;
    if (Number.isFinite(height) && height > 0) {
      root.style.setProperty("--header-offset", `${Math.ceil(height) + 8}px`);
    }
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
      setToolLabel(toggle, t(state.paused ? "Resume refresh" : "Pause refresh"));
      toggle.setAttribute("aria-pressed", state.paused ? "true" : "false");
      toggle.setAttribute("data-paused", state.paused ? "true" : "false");
    }
    const nowButton = doc.getElementById("refresh-now");
    if (nowButton) {
      setToolLabel(nowButton, t("Refresh now"));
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
    if (state.statusIssue === "render" || state.statusIssue === "network") {
      return "stale";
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
        return state.statusIssue === "render"
          ? t("Cannot display data")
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
    if (status.textContent !== text) {
      status.textContent = text;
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

  function clearContent() {
    if (stopped) {
      return;
    }
    renderer.render(EMPTY_VIEW, null, makeCtx(null));
  }

  function requestRender({ header = false } = {}) {
    if (stopped) {
      return;
    }
    if (activeRenderBatch !== null) {
      activeRenderBatch.pending = true;
      if (header) {
        activeRenderBatch.header = true;
      }
      return;
    }
    renderViews({ header });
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
    renderViews({ header });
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

  function renderViews({ header = false } = {}) {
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
    const model = buildCurrentModel(state.raw);
    const view = findView(state.view);
    if (!view || typeof view.blocks !== "function") {
      state.statusIssue = "render";
      updateStatus();
      updateStatusTime();
      return false;
    }
    setSingleMarker(model);
    const result = renderer.render(view, model, makeCtx(model));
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

  function startDetailRequest(project, target) {
    const key = `${project}\u0000${target}`;
    const existing = detailInFlight.get(key);
    if (existing !== undefined) {
      return existing;
    }
    const epoch = observeEpoch;
    const entry = ensureObserveEntry(project);
    entry.loading[target] = true;
    requestRender({ header: false });
    const work = (async () => {
      const trains = await loadTrains();
      if (stopped || epoch !== observeEpoch) {
        return null;
      }
      if (trains === null) {
        delete entry.loading[target];
        entry.detailErrors[target] = TRAINS_UNAVAILABLE_MESSAGE;
        recomputeObserveStale(entry);
        requestRender({ header: true });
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
        requestRender({ header: true });
        return detail;
      }
      entry.detailErrors[target] = result.kind === "unavailable"
        ? TRAINS_UNAVAILABLE_MESSAGE
        : result.message;
      recomputeObserveStale(entry);
      requestRender({ header: true });
      return hasOwn(entry.details, target) ? entry.details[target] : null;
    })().catch(() => {
      if (stopped || epoch !== observeEpoch) {
        return null;
      }
      delete entry.loading[target];
      return null;
    }).finally(() => {
      if (detailInFlight.get(key) === work) {
        detailInFlight.delete(key);
      }
    });
    detailInFlight.set(key, work);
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
      return existing;
    }
    if (hasOwn(entry.details, target) && entry.details[target] !== null &&
        entry.details[target] !== undefined && !(hasOwn(entry.detailErrors, target) && entry.detailErrors[target] !== "")) {
      return Promise.resolve(entry.details[target]);
    }
    return startDetailRequest(project, target);
  }

  function targetBusy(target) {
    return isObject(target) && typeof target.target === "string" && target.target !== "" &&
      (Number(target.open_segments) > 0 || Number(target.failed_segments) > 0);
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

  async function refreshObserveStreams(project) {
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
      requestRender({ header: true });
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
    requestRender({ header: true });
    if (entry.unavailable || !entry.fleet || !Array.isArray(entry.fleet.targets)) {
      return { project, targets: [] };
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
    return { project, targets: Array.from(targets) };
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
      const prepared = await Promise.all(projects.map((project) => refreshObserveStreams(project)));
      if (stopped || epoch !== observeEpoch || activeRenderBatch !== batch) {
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
          detailWork.push(startDetailRequest(item.project, target));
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
    const result = renderer.render(view, model, makeCtx(model));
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
    if (outcome.kind === "error") {
      state.statusIssue = "network";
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
    request.timerId = timers.setTimeout(() => {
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
    const nextLayout = viewKey === "work" && (anchor === "plan" || anchor === "board")
      ? anchor
      : state.layout;
    const changed = state.view !== viewKey || state.layout !== nextLayout;
    state.view = viewKey;
    state.layout = nextLayout;
    if (changed && !keepUrl) {
      syncUrl();
    }
    renderHeader();
    renderViews({ header: false });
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
    if (projectChanged) {
      cancelDashboardRequest();
      cancelObserve();
      state.project = parsed.project;
      state.view = parsed.view;
      state.layout = parsed.layout;
      resetProjectForLoad();
      requestDashboard();
      return;
    }
    state.view = parsed.view;
    state.layout = parsed.layout;
    if (viewChanged) {
      renderHeader();
      renderViews({ header: false });
      updateStatus();
      updateStatusTime();
    }
  }

  function handleLocaleChange() {
    if (stopped || !started) {
      return;
    }
    applyDocumentLanguage();
    renderHeader();
    renderViews({ header: false });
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
    if (stopped || state.paused || dashboardInFlight !== null) {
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
