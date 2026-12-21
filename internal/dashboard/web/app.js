const DASHBOARD_URL = "/api/v1/dashboard";
const REFRESH_INTERVAL_MS = 5000;
const REQUEST_TIMEOUT_MS = 10000;
const RELOAD_MIN_INTERVAL_MS = 60000;
const LAST_RELOAD_STORAGE_KEY = "devflow.dashboard.last-reload-at";
const LAST_VIEWED_STORAGE_PREFIX = "devflow.dashboard.last-viewed:";
const LAST_VIEWED_VALUE_PREFIX = "v1:";
const UNKNOWN_PROJECT_TYPE = "urn:devflow:unknown-project";
const TRAINS_UNAVAILABLE_MESSAGE = "Trains data unavailable.";
const ARRAY_SECTIONS = [
  "projects",
  "waiting",
  "anomalies",
  "stats",
  "finished",
  "decisions",
  "sessions",
];
const DECISION_FILTER_KEYS = new Set(["all", "user", "agent", "anomaly_dismissal"]);

const project = new URLSearchParams(window.location.search).get("project") || "";
const lastViewedScope = project === "" ? "all" : `project:${encodeURIComponent(project)}`;

const statusNode = document.getElementById("status");
const projectsNode = document.getElementById("projects");
const replayLinkNode = document.getElementById("replay-link");
const refreshToggleNode = document.getElementById("refresh-toggle");
const refreshNowNode = document.getElementById("refresh-now");
const changedMarkerNode = document.getElementById("changed-marker");
const markViewedNode = document.getElementById("mark-viewed");
const overviewNode = document.getElementById("overview");
const sections = Array.from(document.querySelectorAll("main > section"));

let activeRequest = null;
let renderModulePromise = null;
let trainsModulePromise = null;
let trainsPanel = null;
let trainsScopeVersion = 0;
let moduleLoadFailed = false;
let contentTime = "";
let hasContent = false;
let unknownProject = null;
let refreshPaused = false;
let currentContentSignature = "";

const lastViewedMemory = new Map();
const lastViewedStorageUnavailable = new Set();

let statusLiveNode = null;
let statusTimeNode = null;
let statusLiveKey = "";
let statusLiveLink = null;

let suppressedActivationNode = null;

document.addEventListener("click", suppressFocusedActivation, true);
document.addEventListener("click", handleSectionToggle);
document.addEventListener("keydown", handleChartKeydown);
document.addEventListener("keydown", handleNavLinkKeydown);
document.addEventListener("keyup", clearSuppressedActivation, true);
document.addEventListener("focusin", handleChartFocusIn);
document.addEventListener("focusout", handleChartFocusOut);
document.addEventListener("pointerover", handleChartPointerOver);
document.addEventListener("pointermove", handleChartPointerMove);
document.addEventListener("pointerout", handleChartPointerOut);
prepareStatus();
initRefreshControls();
setStatus("loading", "Loading...", "");
updateReplayLink();
renderProjects([]);

// The interval is created before the first request's timeout so that when both
// are due at the same instant, the tick observes the request still in flight.
setInterval(tick, REFRESH_INTERVAL_MS);
tick();

function handleSectionToggle(event) {
  const element = event.target instanceof Element ? event.target : null;
  if (element === null) {
    return;
  }
  const overviewItem = element.closest("[data-overview-target]");
  if (overviewItem !== null) {
    event.preventDefault();
    focusOverviewTarget(overviewItem.getAttribute("data-overview-target"));
    return;
  }
  const navLink = element.closest("[data-nav-target]");
  if (navLink !== null) {
    event.preventDefault();
    handleNavLink(navLink);
    return;
  }
  const sectionToggle = element.closest(".section-toggle");
  if (sectionToggle !== null) {
    const controls = sectionToggle.getAttribute("aria-controls");
    const body = controls === null ? null : document.getElementById(controls);
    if (body !== null) {
      const expanded = sectionToggle.getAttribute("aria-expanded") === "true";
      sectionToggle.setAttribute("aria-expanded", expanded ? "false" : "true");
      body.hidden = expanded;
    }
    return;
  }
  const columnToggle = element.closest(".column-toggle");
  if (columnToggle !== null) {
    const column = columnToggle.closest(".unit-column");
    const controls = columnToggle.getAttribute("aria-controls");
    const body = controls === null ? null : document.getElementById(controls);
    if (
      column !== null &&
      body !== null &&
      column.contains(body) &&
      body.hasAttribute("data-column-body")
    ) {
      const expanded = columnToggle.getAttribute("aria-expanded") !== "true";
      columnToggle.setAttribute("aria-expanded", expanded ? "true" : "false");
      body.hidden = !expanded;
      column.dataset.expanded = expanded ? "true" : "false";
    }
    return;
  }
  if (handleDecisionFilter(element)) {
    return;
  }
  handleUnitCardToggle(element);
}

function handleDecisionFilter(element) {
  const button = element.closest(".decision-filter-button[data-decision-filter]");
  if (button === null) {
    return false;
  }
  const section = button.closest("#decisions");
  if (section === null) {
    return true;
  }
  const filter = button.dataset.decisionFilter || "";
  if (!DECISION_FILTER_KEYS.has(filter)) {
    return true;
  }
  for (const node of section.querySelectorAll(".decision-filter-button[data-decision-filter]")) {
    const pressed = node.dataset.decisionFilter === filter;
    node.setAttribute("aria-pressed", pressed ? "true" : "false");
  }
  for (const group of section.querySelectorAll("[data-decision-category]")) {
    const category = group.dataset.decisionCategory || "";
    group.hidden = filter !== "all" && category !== filter;
  }
  if (filter === "anomaly_dismissal") {
    const fold = section.querySelector(
      'details.decision-dismissals-fold[data-decision-category="anomaly_dismissal"]',
    );
    if (fold !== null) {
      fold.open = true;
    }
  }
  return true;
}

function handleNavLinkKeydown(event) {
  if (event.key !== "Enter" || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
    return;
  }
  const element = event.target instanceof Element ? event.target : null;
  if (element === null) {
    return;
  }
  const link = element.closest("[data-nav-target]");
  if (link === null) {
    return;
  }
  event.preventDefault();
  handleNavLink(link, true);
}

function handleNavLink(link, fromKeyboard) {
  const target = link.getAttribute("data-nav-target");
  if (target === "units") {
    navigateToUnits(link, fromKeyboard);
  } else if (target === "tasks") {
    navigateToTasks(link, fromKeyboard);
  }
}

function suppressFocusedActivation(event) {
  if (suppressedActivationNode !== null && event.target === suppressedActivationNode) {
    event.preventDefault();
    event.stopPropagation();
    suppressedActivationNode = null;
  }
}

function clearSuppressedActivation() {
  suppressedActivationNode = null;
}

function navigateToUnits(link, fromKeyboard) {
  const section = document.getElementById("units");
  if (section === null || section.hidden) {
    return;
  }
  expandSectionElement(section);
  const root = link.dataset.unitsRoot === "true";
  const taskKey = link.dataset.taskKey || "";
  const cards = Array.from(document.querySelectorAll("#units .unit-card")).filter((card) => {
    if (root) {
      return card.dataset.rootUnit === "true";
    }
    return taskKey !== "" && card.dataset.taskKey === taskKey;
  });
  clearAnchorTargets();
  if (cards.length === 0) {
    focusSectionElement(section);
    return;
  }
  for (const card of cards) {
    openAncestorDetails(card);
    card.classList.add("anchor-target");
  }
  const first = cards[0];
  if (typeof first.scrollIntoView === "function") {
    first.scrollIntoView({ block: "start" });
  }
  const toggle = first.querySelector(".unit-toggle");
  if (toggle !== null) {
    focusNavigated(toggle, fromKeyboard);
  } else {
    focusSectionElement(section);
  }
}

function navigateToTasks(link, fromKeyboard) {
  const section = document.getElementById("tasks");
  if (section === null || section.hidden) {
    return;
  }
  expandSectionElement(section);
  const taskKey = link.dataset.taskKey || "";
  const rows = Array.from(document.querySelectorAll("#tasks details.task-row")).filter(
    (row) => taskKey !== "" && row.dataset.taskKey === taskKey,
  );
  clearAnchorTargets();
  if (rows.length === 0) {
    focusSectionElement(section);
    return;
  }
  for (const row of rows) {
    row.open = true;
    row.classList.add("anchor-target");
  }
  const first = rows[0];
  if (typeof first.scrollIntoView === "function") {
    first.scrollIntoView({ block: "start" });
  }
  const summary = first.querySelector(":scope > summary");
  if (summary !== null) {
    focusNavigated(summary, fromKeyboard);
  } else {
    focusSectionElement(section);
  }
}

function focusNavigated(node, suppressClick) {
  if (suppressClick) {
    suppressedActivationNode = node;
    setTimeout(() => {
      if (suppressedActivationNode === node) {
        suppressedActivationNode = null;
      }
    }, 0);
  }
  if (node.isConnected) {
    node.focus({ preventScroll: true });
  }
}

function clearAnchorTargets() {
  for (const node of document.querySelectorAll(".anchor-target")) {
    node.classList.remove("anchor-target");
  }
}

function openAncestorDetails(node) {
  let parent = node.parentElement;
  while (parent !== null) {
    if (parent.tagName === "DETAILS") {
      parent.open = true;
    } else if (parent.classList.contains("unit-column")) {
      expandUnitColumn(parent);
    }
    parent = parent.parentElement;
  }
}

function expandUnitColumn(column) {
  const toggle = column.querySelector(".column-toggle[aria-controls]");
  if (toggle === null) {
    return;
  }
  const controls = toggle.getAttribute("aria-controls");
  const body = controls === null ? null : document.getElementById(controls);
  if (body === null || !column.contains(body) || !body.hasAttribute("data-column-body")) {
    return;
  }
  toggle.setAttribute("aria-expanded", "true");
  body.hidden = false;
  column.dataset.expanded = "true";
}

function expandSectionElement(section) {
  const toggle = section.querySelector(":scope > h2 > .section-toggle");
  if (toggle !== null && toggle.getAttribute("aria-expanded") === "false") {
    const controls = toggle.getAttribute("aria-controls");
    const body = controls === null ? null : document.getElementById(controls);
    toggle.setAttribute("aria-expanded", "true");
    if (body !== null) {
      body.hidden = false;
    }
  }
}

function focusOverviewTarget(sectionId) {
  if (typeof sectionId !== "string" || sectionId === "") {
    return;
  }
  focusSectionElement(document.getElementById(sectionId));
}

function focusSectionElement(section) {
  if (section === null || section.hidden) {
    return;
  }
  expandSectionElement(section);
  if (section.getAttribute("tabindex") !== "-1") {
    section.setAttribute("tabindex", "-1");
  }
  const focusKey = `section:${section.id}`;
  if (section.dataset.focusKey !== focusKey) {
    section.dataset.focusKey = focusKey;
  }
  if (typeof section.scrollIntoView === "function") {
    section.scrollIntoView({ block: "start" });
  }
  section.focus({ preventScroll: true });
}

function handleUnitCardToggle(element) {
  const button = element.closest(".unit-toggle");
  if (button !== null) {
    const card = button.closest("#units .unit-card");
    const details = unitDetailsFor(button, card);
    if (details !== null) {
      setUnitExpanded(button, details, button.getAttribute("aria-expanded") !== "true");
    }
    return;
  }
  const card = element.closest("#units .unit-card");
  if (card === null) {
    return;
  }
  if (element.closest("a, button, input, select, textarea, summary, label") !== null) {
    return;
  }
  const toggle = card.querySelector(".unit-toggle");
  const details = unitDetailsFor(toggle, card);
  if (details !== null) {
    setUnitExpanded(toggle, details, toggle.getAttribute("aria-expanded") !== "true");
  }
}

function unitDetailsFor(button, card) {
  if (button === null || card === null) {
    return null;
  }
  const controls = button.getAttribute("aria-controls");
  const details = controls === null ? null : document.getElementById(controls);
  if (details === null || details.parentElement !== card) {
    return null;
  }
  return details;
}

function setUnitExpanded(button, details, expanded) {
  button.setAttribute("aria-expanded", expanded ? "true" : "false");
  details.hidden = !expanded;
}

const CHART_KEYS = new Set(["ArrowLeft", "ArrowRight", "Home", "End", "Escape"]);

function elementOfEventTarget(target) {
  return target instanceof Element ? target : null;
}

function chartPlotFor(target) {
  const element = elementOfEventTarget(target);
  return element === null ? null : element.closest(".chart-plot");
}

function chartPointFor(target, plot) {
  const element = elementOfEventTarget(target);
  if (element === null || plot === null) {
    return null;
  }
  const point = element.closest("[data-point]");
  if (point === null || !plot.contains(point)) {
    return null;
  }
  return point;
}

function chartPointsOf(plot) {
  return Array.from(plot.querySelectorAll("[data-point]"));
}

function activeChartPoint(plot) {
  return plot.querySelector('[data-point][data-active="true"]');
}

function chartTooltipFor(plot) {
  let tooltip = plot.querySelector(":scope > .chart-tooltip");
  if (tooltip === null) {
    tooltip = document.createElement("div");
    tooltip.className = "chart-tooltip";
    tooltip.setAttribute("role", "tooltip");
    tooltip.hidden = true;
    plot.append(tooltip);
  }
  return tooltip;
}

function chartPointText(point) {
  const tooltip = point.dataset.tooltip || "";
  if (tooltip !== "") {
    return tooltip;
  }
  const date = point.dataset.date || "";
  const label = point.dataset.label || "";
  if (date !== "" && label !== "") {
    return `${date}: ${label}`;
  }
  return label || date;
}

function clearChartActive(plot) {
  for (const point of chartPointsOf(plot)) {
    point.classList.remove("is-active");
    point.removeAttribute("data-active");
  }
  const tooltip = plot.querySelector(":scope > .chart-tooltip");
  if (tooltip !== null) {
    tooltip.hidden = true;
    tooltip.textContent = "";
    tooltip.removeAttribute("style");
  }
}

function setChartActive(plot, point) {
  for (const candidate of chartPointsOf(plot)) {
    if (candidate !== point) {
      candidate.classList.remove("is-active");
      candidate.removeAttribute("data-active");
    }
  }
  if (point === null) {
    clearChartActive(plot);
    return;
  }
  point.classList.add("is-active");
  point.dataset.active = "true";
  const tooltip = chartTooltipFor(plot);
  tooltip.textContent = chartPointText(point);
  tooltip.hidden = false;
  positionChartTooltip(plot, tooltip, point);
}

function positionChartTooltip(plot, tooltip, point) {
  if (tooltip.hidden) {
    return;
  }
  tooltip.removeAttribute("style");
  const plotRect = plot.getBoundingClientRect();
  const tooltipRect = tooltip.getBoundingClientRect();
  if (plotRect.width <= 0 || plotRect.height <= 0) {
    return;
  }
  const padding = 4;
  const maxLeft = Math.max(padding, plotRect.width - tooltipRect.width - padding);
  const maxTop = Math.max(padding, plotRect.height - tooltipRect.height - padding);
  const anchor = chartPointAnchor(point);
  const preferredLeft = clamp(anchor.centerX - plotRect.left - tooltipRect.width / 2, padding, maxLeft);
  const targets = point.dataset.tooltipAnchor === "row"
    ? [anchor.top - plotRect.top + 2]
    : [
        anchor.top - plotRect.top - tooltipRect.height - 6,
        anchor.bottom - plotRect.top + 6,
      ];
  const labels = chartLabelRects(plot);
  const lefts = uniqueNumbers([preferredLeft, padding, maxLeft]);
  let best = null;
  for (const left of lefts) {
    const intervals = safeTopIntervals(
      padding,
      maxTop,
      labelTopBlocks(labels, plotRect, left, tooltipRect.width, tooltipRect.height),
    );
    for (let index = 0; index < targets.length; index += 1) {
      for (const interval of intervals) {
        const top = clamp(targets[index], interval[0], interval[1]);
        const score =
          Math.abs(top - targets[index]) + Math.abs(left - preferredLeft) * 0.2 + index * 0.5;
        if (best === null || score < best.score) {
          best = { left, top, score };
        }
      }
    }
  }
  const left = best === null ? preferredLeft : best.left;
  const top = best === null ? clamp(targets[0], padding, maxTop) : best.top;
  tooltip.style.left = `${Math.round(left)}px`;
  tooltip.style.top = `${Math.round(top)}px`;
}

function chartPointAnchor(point) {
  const rect = point.getBoundingClientRect();
  const centerX = rect.left + rect.width / 2;
  const anchorY = Number(point.dataset.anchorY);
  const svg = point.closest("svg");
  if (point.dataset.tooltipAnchor !== "row" && svg !== null && Number.isFinite(anchorY)) {
    const svgRect = svg.getBoundingClientRect();
    const viewBox = svg.viewBox && svg.viewBox.baseVal;
    const vx = viewBox && viewBox.width > 0 ? viewBox.x : 0;
    const vy = viewBox && viewBox.height > 0 ? viewBox.y : 0;
    const vw = viewBox && viewBox.width > 0 ? viewBox.width : 320;
    const vh = viewBox && viewBox.height > 0 ? viewBox.height : 116;
    const scale = Math.min(svgRect.width / vw, svgRect.height / vh);
    const offsetY = (svgRect.height - vh * scale) / 2;
    const top = svgRect.top + offsetY + (anchorY - vy) * scale;
    return { top, bottom: top, centerX };
  }
  return { top: rect.top, bottom: rect.bottom, centerX };
}

function chartLabelRects(plot) {
  const rects = [];
  const nodes = plot.querySelectorAll(
    ".trend-label, .chart-empty, .bar-label, .bar-value, .bar-details, .chart-group-title",
  );
  for (const node of nodes) {
    const rect = node.getBoundingClientRect();
    if (rect.width > 0 && rect.height > 0) {
      rects.push(rect);
    }
  }
  return rects;
}

function labelTopBlocks(labels, plotRect, left, width, height) {
  const blocks = [];
  for (const rect of labels) {
    const labelLeft = rect.left - plotRect.left;
    const labelRight = rect.right - plotRect.left;
    if (left >= labelRight || left + width <= labelLeft) {
      continue;
    }
    blocks.push({
      start: rect.top - plotRect.top - height - 1,
      end: rect.bottom - plotRect.top + 1,
    });
  }
  return blocks;
}

function safeTopIntervals(minTop, maxTop, blocks) {
  let intervals = [[minTop, maxTop]];
  for (const block of blocks) {
    const next = [];
    for (const [start, end] of intervals) {
      if (block.end <= start || block.start >= end) {
        next.push([start, end]);
        continue;
      }
      if (block.start > start) {
        next.push([start, Math.min(end, block.start)]);
      }
      if (block.end < end) {
        next.push([Math.max(start, block.end), end]);
      }
    }
    intervals = next;
  }
  return intervals.filter(([start, end]) => end >= start);
}

function uniqueNumbers(values) {
  const result = [];
  for (const value of values) {
    if (!result.some((candidate) => Math.abs(candidate - value) < 0.5)) {
      result.push(value);
    }
  }
  return result;
}

function clamp(value, min, max) {
  return Math.min(Math.max(value, min), max);
}

function handleChartKeydown(event) {
  if (!CHART_KEYS.has(event.key)) {
    return;
  }
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  event.preventDefault();
  if (event.key === "Escape") {
    clearChartActive(plot);
    return;
  }
  const points = chartPointsOf(plot);
  if (points.length === 0) {
    return;
  }
  const current = points.indexOf(activeChartPoint(plot));
  let index;
  if (event.key === "Home") {
    index = 0;
  } else if (event.key === "End") {
    index = points.length - 1;
  } else if (event.key === "ArrowRight") {
    index = current < 0 ? 0 : Math.min(points.length - 1, current + 1);
  } else {
    index = current < 0 ? points.length - 1 : Math.max(0, current - 1);
  }
  setChartActive(plot, points[index]);
}

function handleChartFocusIn(event) {
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  const point = activeChartPoint(plot);
  if (point !== null) {
    setChartActive(plot, point);
  }
}

function handleChartFocusOut(event) {
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  const related = elementOfEventTarget(event.relatedTarget);
  if (related === null || !plot.contains(related)) {
    clearChartActive(plot);
  }
}

function handleChartPointerOver(event) {
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  const point = chartPointFor(event.target, plot);
  if (point !== null) {
    setChartActive(plot, point);
  }
}

function handleChartPointerMove(event) {
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  const tooltip = plot.querySelector(":scope > .chart-tooltip");
  if (tooltip === null || tooltip.hidden) {
    return;
  }
  const point = activeChartPoint(plot);
  if (point !== null) {
    positionChartTooltip(plot, tooltip, point);
  }
}

function handleChartPointerOut(event) {
  const plot = chartPlotFor(event.target);
  if (plot === null) {
    return;
  }
  const fromPoint = chartPointFor(event.target, plot);
  const related = elementOfEventTarget(event.relatedTarget);
  const relatedInPlot = related !== null && plot.contains(related);
  const toPoint = relatedInPlot ? chartPointFor(related, plot) : null;
  if (relatedInPlot && (fromPoint === null || toPoint !== null)) {
    return;
  }
  clearChartActive(plot);
}

function initRefreshControls() {
  if (refreshToggleNode !== null) {
    refreshToggleNode.addEventListener("click", () => {
      refreshPaused = !refreshPaused;
      refreshToggleNode.textContent = refreshPaused ? "Resume refresh" : "Pause refresh";
    });
  }
  if (refreshNowNode !== null) {
    refreshNowNode.addEventListener("click", () => {
      if (activeRequest === null) {
        startRequest();
      }
    });
  }
  if (markViewedNode !== null) {
    markViewedNode.addEventListener("click", () => {
      if (currentContentSignature === "") {
        return;
      }
      writeLastViewed(lastViewedScope, currentContentSignature);
      if (changedMarkerNode !== null) {
        changedMarkerNode.hidden = true;
      }
    });
  }
}

function tick() {
  if (refreshPaused || activeRequest !== null) {
    return;
  }
  startRequest();
}

function startRequest() {
  const request = {
    controller: new AbortController(),
    timeoutId: 0,
    timedOut: false,
  };
  activeRequest = request;
  request.timeoutId = setTimeout(() => {
    if (activeRequest !== request) {
      return;
    }
    request.timedOut = true;
    activeRequest = null;
    request.controller.abort();
    showStale();
  }, REQUEST_TIMEOUT_MS);

  fetch(dashboardURL(), {
    method: "GET",
    cache: "no-store",
    signal: request.controller.signal,
  })
    .then(async (response) => {
      if (activeRequest !== request) {
        return;
      }
      const result = await readResponse(response, request);
      if (activeRequest !== request || result.kind !== "data") {
        return;
      }
      await displayData(result.data, request);
    })
    .catch(() => {
      if (activeRequest !== request) {
        return;
      }
      showStale();
    })
    .finally(() => {
      clearTimeout(request.timeoutId);
      if (activeRequest === request) {
        activeRequest = null;
      }
    });
}

function dashboardURL() {
  if (project === "") {
    return DASHBOARD_URL;
  }
  return `${DASHBOARD_URL}?project=${encodeURIComponent(project)}`;
}

function updateReplayLink() {
  if (replayLinkNode === null) {
    return;
  }
  const href = project === "" ? "/replay/" : `/replay/?project=${encodeURIComponent(project)}`;
  if (replayLinkNode.getAttribute("href") !== href) {
    replayLinkNode.setAttribute("href", href);
  }
}

async function readResponse(response, request) {
  if (response.status === 404) {
    const body = await parseJSON(response);
    if (activeRequest !== request) {
      return { kind: "skip" };
    }
    if (body && typeof body === "object" && body.type === UNKNOWN_PROJECT_TYPE) {
      showUnknownProject(body.detail);
      return { kind: "handled" };
    }
    showStale();
    return { kind: "handled" };
  }
  if (response.status !== 200) {
    showStale();
    return { kind: "handled" };
  }
  const data = await parseJSON(response);
  if (activeRequest !== request) {
    return { kind: "skip" };
  }
  if (!hasDashboardSections(data)) {
    showStale();
    return { kind: "handled" };
  }
  return { kind: "data", data };
}

function hasDashboardSections(data) {
  if (data === null || typeof data !== "object" || Array.isArray(data)) {
    return false;
  }
  for (const key of ARRAY_SECTIONS) {
    if (!Array.isArray(data[key])) {
      return false;
    }
  }
  if (data.active === null || typeof data.active !== "object" || Array.isArray(data.active)) {
    return false;
  }
  return Array.isArray(data.active.tasks) && Array.isArray(data.active.units);
}

async function parseJSON(response) {
  try {
    return await response.json();
  } catch (_) {
    return null;
  }
}

async function displayData(data, request) {
  let renderer;
  try {
    renderer = await loadRender();
  } catch (error) {
    console.error(error);
    if (activeRequest === request) {
      showIncomplete();
    }
    return;
  }
  moduleLoadFailed = false;
  if (activeRequest !== request) {
    return;
  }

  const nextContentTime = formatContentTime(data.now, renderer.formatLocalTime);
  try {
    await renderer.render(data, project);
  } catch (error) {
    console.error(error);
    if (activeRequest === request) {
      showStale();
    }
    return;
  }
  if (activeRequest !== request) {
    return;
  }
  contentTime = nextContentTime;
  hasContent = true;
  updateChangedMarker(data);

  const projects = data.projects.filter((name) => typeof name === "string");
  renderProjects(projects);
  showSections();
  unknownProject = null;
  if (projects.length === 0) {
    setStatus("no-projects", "No projects registered", "");
  } else {
    const timeText = contentTime === "" ? "" : `, content as of ${contentTime}`;
    setStatus("ok", "Updated", timeText);
  }
  refreshTrainsPanel(projects);
}

function loadRender() {
  if (renderModulePromise === null) {
    renderModulePromise = import("/trend.js")
      .then(() => import("/render.js"))
      .then((module) => {
        if (typeof module.render !== "function") {
          throw new Error("render.js does not export render");
        }
        if (typeof module.formatLocalTime !== "function") {
          throw new Error("render.js does not export formatLocalTime");
        }
        return { render: module.render, formatLocalTime: module.formatLocalTime };
      })
      .catch((error) => {
        renderModulePromise = null;
        throw error;
      });
  }
  return renderModulePromise;
}

function refreshTrainsPanel(projects) {
  trainsScopeVersion += 1;
  const version = trainsScopeVersion;
  loadTrainsModule()
    .then((module) => {
      if (unknownProject !== null || version !== trainsScopeVersion) {
        return undefined;
      }
      if (trainsPanel === null) {
        trainsPanel = module.createTrainsPanel({ root: document.getElementById("trains") });
      }
      trainsPanel.setScope({ project, projects, unknownProject: false });
      return trainsPanel.refresh();
    })
    .catch(() => {
      showTrainsUnavailable();
    });
}

function updateTrainsUnknownProject() {
  trainsScopeVersion += 1;
  if (trainsPanel === null) {
    return;
  }
  trainsPanel.setScope({ project, projects: [], unknownProject: true });
}

function loadTrainsModule() {
  if (trainsModulePromise === null) {
    trainsModulePromise = import("/trains.js")
      .then((module) => {
        if (typeof module.createTrainsPanel !== "function") {
          throw new Error("trains.js does not export createTrainsPanel");
        }
        return module;
      })
      .catch((error) => {
        trainsModulePromise = null;
        throw error;
      });
  }
  return trainsModulePromise;
}

function showTrainsUnavailable() {
  const root = document.getElementById("trains");
  if (root === null) {
    return;
  }
  const body = root.querySelector("[data-section-body]");
  const container = body === null ? root : body;
  if (container.textContent === TRAINS_UNAVAILABLE_MESSAGE) {
    return;
  }
  const message = document.createElement("p");
  message.className = "trains-unavailable";
  message.textContent = TRAINS_UNAVAILABLE_MESSAGE;
  container.replaceChildren(message);
}

function showStale() {
  if (unknownProject !== null) {
    const prefix =
      unknownProject.detail === ""
        ? `${unknownProject.lead}: cannot reach the service `
        : `${unknownProject.lead}: cannot reach the service, ${unknownProject.detail} `;
    setStatus("stale", prefix, "", "All projects", "/");
    return;
  }
  let timeText = "";
  if (!hasContent) {
    timeText = ", no content loaded yet";
  } else if (contentTime === "") {
    timeText = ", content time unknown";
  } else {
    timeText = `, content as of ${contentTime}`;
  }
  setStatus("stale", "Cannot reach the service", timeText);
}

function showIncomplete() {
  const retry = moduleLoadFailed;
  moduleLoadFailed = true;
  setStatus("incomplete", "The page did not load completely; it will reload automatically", "");
  if (retry) {
    reloadForModuleFailure();
  }
}

function reloadForModuleFailure() {
  try {
    const storage = window.sessionStorage;
    const now = Date.now();
    const last = storage.getItem(LAST_RELOAD_STORAGE_KEY);
    if (last !== null) {
      const lastAt = Number(last);
      if (Number.isFinite(lastAt) && lastAt <= now && now - lastAt < RELOAD_MIN_INTERVAL_MS) {
        return;
      }
    }
    storage.setItem(LAST_RELOAD_STORAGE_KEY, String(now));
  } catch (_) {
    return;
  }
  window.location.reload();
}

function showUnknownProject(detail) {
  updateTrainsUnknownProject();
  for (const section of sections) {
    section.hidden = true;
  }
  if (overviewNode !== null) {
    overviewNode.hidden = true;
  }
  const lead = project === "" ? "Project is not registered" : `Project ${project} is not registered`;
  const detailText = typeof detail === "string" ? detail.trim() : "";
  unknownProject = { lead, detail: detailText };
  const prefix = detailText === "" ? `${lead} ` : `${lead}: ${detailText} `;
  setStatus("unknown-project", prefix, "", "All projects", "/");
}

function prepareStatus() {
  const existingTime = document.getElementById("status-time");
  let live = statusNode.querySelector('[role="status"], [aria-live]');
  const statusIsLive =
    statusNode.getAttribute("role") === "status" || statusNode.hasAttribute("aria-live");
  if (live === null && statusIsLive && existingTime !== null && !statusNode.contains(existingTime)) {
    live = statusNode;
  }
  if (live === null) {
    const existingText = statusNode.textContent;
    live = document.createElement("span");
    live.id = "status-live";
    live.setAttribute("role", "status");
    live.setAttribute("aria-live", "polite");
    statusNode.replaceChildren(live);
    live.textContent = existingText;
  }
  if (live !== statusNode) {
    statusNode.removeAttribute("role");
    statusNode.removeAttribute("aria-live");
  }
  statusLiveNode = live;
  statusTimeNode = existingTime;
  if (statusTimeNode === null) {
    statusTimeNode = document.createElement("span");
    statusTimeNode.id = "status-time";
    statusNode.append(statusTimeNode);
  }
}

function setStatus(state, message, timeText, linkText = null, linkHref = null) {
  if (statusNode.dataset.state !== state) {
    statusNode.dataset.state = state;
  }
  setLiveContent(message, linkText, linkHref);
  const inline = statusTimeNode.parentNode === statusNode;
  const shown = timeText === "" ? "" : inline ? timeText : timeText.replace(/^,\s*/, "");
  if (statusTimeNode.textContent !== shown) {
    statusTimeNode.textContent = shown;
  }
}

function setLiveContent(message, linkText = null, linkHref = null) {
  const key = `${message}\u0000${linkText ?? ""}\u0000${linkHref ?? ""}`;
  if (key === statusLiveKey) {
    return;
  }
  statusLiveKey = key;
  if (linkText === null) {
    statusLiveNode.textContent = message;
    statusLiveLink = null;
    return;
  }

  let link = statusLiveLink;
  if (link === null || !link.isConnected) {
    link = document.createElement("a");
    statusLiveLink = link;
  }
  if (link.getAttribute("href") !== linkHref) {
    link.setAttribute("href", linkHref);
  }
  if (link.textContent !== linkText) {
    link.textContent = linkText;
  }

  let textNode = statusLiveNode.firstChild;
  if (textNode === null || textNode.nodeType !== Node.TEXT_NODE) {
    textNode = document.createTextNode(message);
  } else if (textNode.textContent !== message) {
    textNode.textContent = message;
  }
  const children = statusLiveNode.childNodes;
  if (children.length === 2 && children[0] === textNode && children[1] === link) {
    return;
  }
  statusLiveNode.replaceChildren(textNode, link);
}

function renderProjects(projects) {
  const activeHref =
    projectsNode.contains(document.activeElement) && document.activeElement.tagName === "A"
      ? document.activeElement.getAttribute("href")
      : null;

  const desired = [{ href: "/", label: "All projects", current: project === "", focusKey: "project:all" }];
  const currentKey = project.toLowerCase();
  for (const name of projects) {
    desired.push({
      href: `/?project=${encodeURIComponent(name)}`,
      label: name,
      current: currentKey !== "" && name.toLowerCase() === currentKey,
      focusKey: `project:${name}`,
    });
  }

  const existing = new Map();
  for (const child of Array.from(projectsNode.children)) {
    if (child.tagName === "A") {
      existing.set(child.getAttribute("href"), child);
    }
  }
  const oldChildren = Array.from(projectsNode.childNodes);
  const nodes = [];
  desired.forEach((item, index) => {
    if (index > 0) {
      const separator = oldChildren[index * 2 - 1];
      nodes.push(
        separator && separator.nodeType === Node.TEXT_NODE
          ? separator
          : document.createTextNode(" "),
      );
    }
    let link = existing.get(item.href);
    if (link === undefined) {
      link = document.createElement("a");
      link.setAttribute("href", item.href);
    }
    if (link.textContent !== item.label) {
      link.textContent = item.label;
    }
    if (link.dataset.focusKey !== item.focusKey) {
      link.dataset.focusKey = item.focusKey;
    }
    if (item.current) {
      if (link.getAttribute("aria-current") !== "page") {
        link.setAttribute("aria-current", "page");
      }
    } else if (link.hasAttribute("aria-current")) {
      link.removeAttribute("aria-current");
    }
    nodes.push(link);
  });

  const unchanged =
    oldChildren.length === nodes.length &&
    oldChildren.every((node, index) => node === nodes[index]);
  if (!unchanged) {
    projectsNode.replaceChildren(...nodes);
  }
  if (activeHref !== null) {
    const target = Array.from(projectsNode.querySelectorAll("a[href]")).find(
      (link) => link.getAttribute("href") === activeHref,
    );
    if (target && document.activeElement !== target) {
      target.focus({ preventScroll: true });
    }
  }
}

function formatContentTime(value, formatLocalTime) {
  if (typeof value !== "string") {
    return "";
  }
  const text = value.trim();
  if (text === "") {
    return "";
  }
  const formatted = formatLocalTime(text, "");
  return typeof formatted === "string" ? formatted : "";
}

function showSections() {
  for (const section of sections) {
    section.hidden = false;
  }
  if (overviewNode !== null) {
    overviewNode.hidden = overviewNode.querySelector(".overview-item") === null;
  }
}

function updateChangedMarker(data) {
  const signature = contentSignature(data);
  currentContentSignature = signature;
  let viewed = readLastViewed(lastViewedScope);
  if (viewed === null) {
    writeLastViewed(lastViewedScope, signature);
    viewed = signature;
  }
  if (changedMarkerNode !== null) {
    changedMarkerNode.hidden = viewed === signature;
  }
}

function contentSignature(data) {
  const digest = digestString(canonicalJSON(data, true));
  return `${LAST_VIEWED_VALUE_PREFIX}${digest}`;
}

function canonicalJSON(value, root) {
  if (value === null) {
    return "null";
  }
  if (typeof value === "string") {
    return JSON.stringify(value);
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? JSON.stringify(value) : "null";
  }
  if (typeof value === "boolean") {
    return value ? "true" : "false";
  }
  if (Array.isArray(value)) {
    return `[${value.map((item) => canonicalJSON(item, false)).join(",")}]`;
  }
  if (typeof value === "object") {
    const keys = Object.keys(value)
      .filter((key) => !(root && key === "now"))
      .sort();
    const parts = [];
    for (const key of keys) {
      const item = value[key];
      if (item === undefined) {
        continue;
      }
      parts.push(`${JSON.stringify(key)}:${canonicalJSON(item, false)}`);
    }
    return `{${parts.join(",")}}`;
  }
  return "null";
}

function digestString(text) {
  let first = 0x811c9dc5;
  let second = 0x9e3779b9;
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i);
    first = Math.imul(first ^ code, 0x01000193) >>> 0;
    second = Math.imul(second ^ code, 0x85ebca6b) >>> 0;
    second = (second ^ (second >>> 13)) >>> 0;
  }
  return (
    first.toString(16).padStart(8, "0") +
    second.toString(16).padStart(8, "0") +
    text.length.toString(16)
  );
}

function lastViewedKey(scope) {
  return `${LAST_VIEWED_STORAGE_PREFIX}${scope}`;
}

function isValidLastViewedValue(value) {
  return (
    typeof value === "string" &&
    value.startsWith(LAST_VIEWED_VALUE_PREFIX) &&
    value.length > LAST_VIEWED_VALUE_PREFIX.length
  );
}

function readLastViewed(scope) {
  if (lastViewedMemory.has(scope)) {
    return lastViewedMemory.get(scope);
  }
  if (lastViewedStorageUnavailable.has(scope)) {
    return null;
  }
  let raw;
  try {
    raw = window.localStorage.getItem(lastViewedKey(scope));
  } catch (_) {
    lastViewedStorageUnavailable.add(scope);
    return null;
  }
  if (raw === null) {
    return null;
  }
  if (!isValidLastViewedValue(raw)) {
    lastViewedStorageUnavailable.add(scope);
    return null;
  }
  lastViewedMemory.set(scope, raw);
  return raw;
}

function writeLastViewed(scope, signature) {
  lastViewedMemory.set(scope, signature);
  if (lastViewedStorageUnavailable.has(scope)) {
    return;
  }
  try {
    window.localStorage.setItem(lastViewedKey(scope), signature);
  } catch (_) {
    lastViewedStorageUnavailable.add(scope);
  }
}
