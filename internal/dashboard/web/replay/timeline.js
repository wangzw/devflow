// timeline.js derives unit phase rows and counts from a replay model, renders
// the timeline, and drives replay playback.

const PHASE_LABELS = {
  "in-progress": "In progress",
  rework: "Rework",
  review: "Waiting for review",
  approved: "Approved, waiting to land",
};

const MARKER_LABELS = {
  landed: "Landed",
  completed: "Completed",
  withdrawn: "Withdrawn",
};

const SPEED_MINUTES = [1, 3, 10, 60];
const SECOND_MS = 1000;
const MINUTE_MS = 60000;
const traceCache = new WeakMap();

/**
 * buildUnitRows returns one row for every unit in the replay model, with the
 * ledger event name carried by initial entries and events translated into
 * phase intervals and landed, completed or withdrawn markers. Times are Date
 * objects clipped to the model's from and to.
 */
export function buildUnitRows(model) {
  return getUnitTraces(model).map((trace) => ({
    item: trace.item,
    id: trace.id,
    title: trace.title,
    phases: trace.phases.map((phase) => ({
      phase: phase.phase,
      start: new Date(phase.start),
      end: new Date(phase.end),
    })),
    markers: trace.markers.map((marker) => ({
      marker: marker.marker,
      at: new Date(marker.at),
    })),
  }));
}

/**
 * countsAt returns the number of units in progress, waiting for review and
 * approved waiting to land at timeMs. Initial states count from the model's
 * from time, Returned statuses count nowhere, and events at timeMs apply.
 */
export function countsAt(model, timeMs) {
  const counts = { inProgress: 0, review: 0, approved: 0 };
  const time = toMillis(timeMs);
  if (time === null) {
    return counts;
  }
  for (const trace of getUnitTraces(model)) {
    let category = trace.initialCategory;
    for (const step of trace.steps) {
      if (step.at <= time) {
        category = step.category;
      } else {
        break;
      }
    }
    if (category === "in-progress") {
      counts.inProgress += 1;
    } else if (category === "review") {
      counts.review += 1;
    } else if (category === "approved") {
      counts.approved += 1;
    }
  }
  return counts;
}

/**
 * createPlayback returns a controller starting at the model's from time.
 * Each elapsed second advances timeMs by speedMinutes minutes, stopping at to.
 * onChange, when given, receives {timeMs, playing, speedMinutes} after every
 * change. prev and next move to the nearest event strictly before or after
 * the current time.
 */
export function createPlayback(model, options = {}) {
  const bounds = modelBounds(model);
  if (!bounds) {
    throw new RangeError("replay model has no valid time range");
  }
  const { fromMs, toMs } = bounds;
  const onChange =
    options && typeof options.onChange === "function" ? options.onChange : null;
  const eventTimes = collectEventTimes(model, fromMs, toMs);
  let timer = null;

  const controller = {
    timeMs: fromMs,
    playing: false,
    speedMinutes: 1,
    play,
    pause,
    setSpeed,
    seek,
    prev,
    next,
    destroy,
  };

  function notify() {
    if (onChange) {
      onChange({
        timeMs: controller.timeMs,
        playing: controller.playing,
        speedMinutes: controller.speedMinutes,
      });
    }
  }

  function stopTimer() {
    if (timer !== null) {
      clearInterval(timer);
      timer = null;
    }
  }

  function tick() {
    const next = controller.timeMs + controller.speedMinutes * MINUTE_MS;
    if (next >= toMs) {
      controller.timeMs = toMs;
      stopTimer();
      controller.playing = false;
    } else {
      controller.timeMs = next;
    }
    notify();
  }

  function play() {
    if (controller.playing) {
      return;
    }
    if (controller.timeMs >= toMs) {
      controller.timeMs = fromMs;
    }
    stopTimer();
    controller.playing = true;
    timer = setInterval(tick, SECOND_MS);
    notify();
  }

  function pause() {
    if (!controller.playing) {
      return;
    }
    stopTimer();
    controller.playing = false;
    notify();
  }

  function setSpeed(minutes) {
    const value = Number(minutes);
    if (!SPEED_MINUTES.includes(value)) {
      throw new RangeError("speed must be 1, 3, 10 or 60 minutes");
    }
    if (controller.speedMinutes === value) {
      return;
    }
    controller.speedMinutes = value;
    notify();
  }

  function moveTo(target) {
    if (target === controller.timeMs) {
      return;
    }
    controller.timeMs = target;
    if (controller.playing && target >= toMs) {
      stopTimer();
      controller.playing = false;
    }
    notify();
  }

  function seek(value) {
    const ms = seekMillis(value);
    if (ms === null) {
      return;
    }
    moveTo(Math.min(toMs, Math.max(fromMs, ms)));
  }

  function prev() {
    for (let index = eventTimes.length - 1; index >= 0; index -= 1) {
      if (eventTimes[index] < controller.timeMs) {
        moveTo(eventTimes[index]);
        return;
      }
    }
  }

  function next() {
    for (const time of eventTimes) {
      if (time > controller.timeMs) {
        moveTo(time);
        return;
      }
    }
  }

  function destroy() {
    stopTimer();
    if (!controller.playing) {
      return;
    }
    controller.playing = false;
    notify();
  }

  return controller;
}

/**
 * renderTimeline paints the counts, unit phase rows, markers and current time
 * inside root (or the document when root is not a query root) as of timeMs.
 * The time is clamped to the model's from and to times.
 */
export function renderTimeline(root, model, timeMs) {
  const doc = resolveDocument(root);
  const scope = root && typeof root.querySelector === "function" ? root : doc;
  const bounds = modelBounds(model);
  if (!bounds) {
    return;
  }
  const requested = toMillis(timeMs);
  const time = Math.min(
    bounds.toMs,
    Math.max(bounds.fromMs, requested === null ? bounds.fromMs : requested),
  );
  const find = (selector) => scope.querySelector(selector) || doc.querySelector(selector);

  const counts = countsAt(model, time);
  for (const [name, value] of [
    ["in-progress", counts.inProgress],
    ["review", counts.review],
    ["approved", counts.approved],
  ]) {
    const countNode = find(`#replay-counts [data-count="${name}"]`);
    if (!countNode) {
      continue;
    }
    const valueNode = countNode.querySelector(".count-value") || countNode;
    valueNode.textContent = String(value);
  }

  const unitsNode = find("#replay-units");
  if (unitsNode) {
    const fragment = doc.createDocumentFragment();
    for (const row of buildUnitRows(model)) {
      fragment.append(buildUnitElement(doc, row, time));
    }
    unitsNode.replaceChildren(fragment);
  }

  const current = find("#replay-current-time");
  if (current) {
    current.setAttribute("data-time", new Date(time).toISOString());
    current.textContent = formatDisplayTime(time);
  }
}

function getUnitTraces(model) {
  if (!model || typeof model !== "object") {
    return [];
  }
  const cached = traceCache.get(model);
  if (cached) {
    return cached;
  }
  const bounds = modelBounds(model);
  if (!bounds) {
    traceCache.set(model, []);
    return [];
  }
  const units = collectUnits(model);
  const initialByItem = new Map();
  for (const entry of Array.isArray(model.initial) ? model.initial : []) {
    if (!entry || !entry.item || entry.item.id === undefined || entry.item.id === null) {
      continue;
    }
    const key = String(entry.item.id);
    if (!initialByItem.has(key)) {
      initialByItem.set(key, entry);
    }
  }
  const eventsByItem = new Map();
  for (const event of Array.isArray(model.events) ? model.events : []) {
    if (!event || !event.item || event.item.id === undefined || event.item.id === null) {
      continue;
    }
    const key = String(event.item.id);
    if (!eventsByItem.has(key)) {
      eventsByItem.set(key, []);
    }
    eventsByItem.get(key).push(event);
  }

  const traces = units.map((item) => {
    const key = String(item.id);
    const events = (eventsByItem.get(key) || []).slice().sort(compareEvents);
    const trace = buildTrace(
      item,
      initialByItem.get(key) || null,
      events,
      bounds.fromMs,
      bounds.toMs,
    );
    return trace;
  });
  traceCache.set(model, traces);
  return traces;
}

function collectUnits(model) {
  const units = new Map();
  const add = (item, prefer) => {
    if (!item || item.kind !== "unit" || item.id === undefined || item.id === null) {
      return;
    }
    const key = String(item.id);
    if (prefer || !units.has(key)) {
      units.set(key, item);
    }
  };
  if (model.items instanceof Map) {
    for (const item of model.items.values()) {
      add(item, true);
    }
  } else if (Array.isArray(model.items)) {
    for (const item of model.items) {
      add(item, true);
    }
  } else if (model.items && typeof model.items === "object") {
    for (const item of Object.values(model.items)) {
      add(item, true);
    }
  }
  for (const entry of Array.isArray(model.initial) ? model.initial : []) {
    if (entry) {
      add(entry.item, false);
    }
  }
  for (const event of Array.isArray(model.events) ? model.events : []) {
    if (event) {
      add(event.item, false);
    }
  }
  return Array.from(units.values()).sort(compareItems);
}

function buildTrace(item, initialEntry, events, fromMs, toMs) {
  let state = initialState(initialEntry);
  let activePhase = state.phase;
  let phaseStart = activePhase === null ? null : fromMs;
  const phases = [];
  const markers = [];
  const steps = [];

  const closePhase = (at) => {
    if (activePhase !== null && phaseStart !== null && at > phaseStart) {
      phases.push({
        phase: activePhase,
        start: phaseStart,
        end: Math.min(at, toMs),
      });
    }
    phaseStart = null;
  };
  const changePhase = (phase, at) => {
    if (phase === activePhase) {
      return;
    }
    closePhase(at);
    activePhase = phase;
    if (activePhase !== null) {
      phaseStart = at;
    }
  };

  for (const event of events) {
    const at = eventTimeMs(event);
    if (at === null || at < fromMs || at > toMs) {
      continue;
    }
    const name = event.event;
    let changed = false;
    let nextStatus = state.status;
    let nextSent = state.sentForReview;
    let nextDispatched = state.dispatched;
    let nextPhase = activePhase;
    switch (name) {
      case "created":
      case "reopened":
        changed = true;
        nextStatus = name;
        nextSent = false;
        nextDispatched = false;
        nextPhase = null;
        break;
      case "dispatched":
        changed = !state.dispatched;
        nextDispatched = true;
        if (changed) {
          nextStatus = name;
          nextPhase = null;
        }
        break;
      case "started":
        changed = true;
        nextStatus = name;
        nextPhase = nextSent ? "rework" : "in-progress";
        break;
      case "submitted":
        changed = true;
        nextStatus = name;
        nextSent = true;
        nextPhase = "review";
        break;
      case "returned":
        changed = true;
        nextStatus = name;
        nextPhase = "rework";
        break;
      case "approved":
        changed = true;
        nextStatus = name;
        nextSent = true;
        nextPhase = "approved";
        break;
      case "boarded":
      case "unboarded":
        changed = true;
        nextStatus = name;
        nextPhase = "approved";
        break;
      case "landed":
      case "completed":
      case "withdrawn":
        changed = true;
        nextStatus = name;
        nextPhase = null;
        markers.push({ marker: name, at });
        break;
      case "replanned":
      default:
        continue;
    }
    changePhase(nextPhase, at);
    state = { status: nextStatus, sentForReview: nextSent, dispatched: nextDispatched };
    if (changed) {
      steps.push({ at, category: countCategory(nextStatus) });
    }
  }

  if (activePhase !== null && phaseStart !== null && toMs > phaseStart) {
    phases.push({ phase: activePhase, start: phaseStart, end: toMs });
  }

  return {
    item,
    id: item.id,
    title: typeof item.title === "string" ? item.title : "",
    phases,
    markers,
    initialCategory: stateInitialCategory(initialEntry),
    steps,
  };
}

function initialState(entry) {
  const status =
    entry && typeof entry.status === "string" ? entry.status : "";
  let phase = null;
  let sentForReview = false;
  let dispatched = false;
  if (status === "started") {
    dispatched = true;
    sentForReview = Boolean(entry && entry.rework);
    phase = sentForReview ? "rework" : "in-progress";
  } else if (status === "returned") {
    dispatched = true;
    sentForReview = Boolean(entry && entry.rework);
    phase = "rework";
  } else if (status === "submitted") {
    dispatched = true;
    sentForReview = true;
    phase = "review";
  } else if (status === "approved" || status === "boarded" || status === "unboarded") {
    dispatched = true;
    sentForReview = true;
    phase = "approved";
  } else if (status === "dispatched") {
    dispatched = true;
  }
  return { status, phase, sentForReview, dispatched };
}

function stateInitialCategory(entry) {
  if (!entry || typeof entry.status !== "string") {
    return null;
  }
  return countCategory(entry.status);
}

function countCategory(status) {
  switch (status) {
    case "started":
      return "in-progress";
    case "submitted":
      return "review";
    case "approved":
    case "boarded":
    case "unboarded":
      return "approved";
    default:
      return null;
  }
}

function compareItems(left, right) {
  const leftNumber = Number(left.id);
  const rightNumber = Number(right.id);
  if (Number.isFinite(leftNumber) && Number.isFinite(rightNumber) && leftNumber !== rightNumber) {
    return leftNumber - rightNumber;
  }
  return String(left.id).localeCompare(String(right.id));
}

function compareEvents(left, right) {
  const leftTime = eventTimeMs(left);
  const rightTime = eventTimeMs(right);
  if (leftTime !== rightTime) {
    if (leftTime === null) {
      return 1;
    }
    if (rightTime === null) {
      return -1;
    }
    return leftTime - rightTime;
  }
  const leftID = Number(left && left.id);
  const rightID = Number(right && right.id);
  if (Number.isFinite(leftID) && Number.isFinite(rightID) && leftID !== rightID) {
    return leftID - rightID;
  }
  return String(left && left.id).localeCompare(String(right && right.id));
}

function eventTimeMs(event) {
  if (!event || typeof event !== "object") {
    return null;
  }
  for (const value of [event.display_at, event.occurred_at, event.at]) {
    const ms = toMillis(value);
    if (ms !== null) {
      return ms;
    }
  }
  return null;
}

function collectEventTimes(model, fromMs, toMs) {
  const times = new Set();
  for (const event of Array.isArray(model && model.events) ? model.events : []) {
    const at = eventTimeMs(event);
    if (at !== null && at >= fromMs && at <= toMs) {
      times.add(at);
    }
  }
  return Array.from(times).sort((left, right) => left - right);
}

function modelBounds(model) {
  const fromMs = toMillis(model && model.from);
  const toMs = toMillis(model && model.to);
  if (fromMs === null || toMs === null) {
    return null;
  }
  return { fromMs, toMs };
}

function toMillis(value) {
  if (value instanceof Date) {
    const ms = value.getTime();
    return Number.isNaN(ms) ? null : ms;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : null;
  }
  if (typeof value === "string" && value.trim() !== "") {
    const ms = Date.parse(value);
    return Number.isNaN(ms) ? null : ms;
  }
  return null;
}

function seekMillis(value) {
  if (typeof value === "string" && value.trim() !== "") {
    const trimmed = value.trim();
    if (/^-?\d+(?:\.\d+)?$/.test(trimmed)) {
      return Number(trimmed);
    }
    return toMillis(trimmed);
  }
  return toMillis(value);
}

function resolveDocument(root) {
  if (root && root.nodeType === 9) {
    return root;
  }
  if (root && root.ownerDocument) {
    return root.ownerDocument;
  }
  return document;
}

function buildUnitElement(doc, row, time) {
  const template = doc.getElementById("replay-unit-template");
  const prototype =
    template && template.content
      ? template.content.querySelector("article.replay-unit")
      : null;
  const article = prototype ? prototype.cloneNode(false) : doc.createElement("article");
  if (!article.classList.contains("replay-unit")) {
    article.classList.add("replay-unit");
  }
  article.setAttribute("data-item", String(row.id));

  const title = doc.createElement("span");
  title.className = "replay-unit-title";
  title.textContent = row.title !== "" ? row.title : `Unit ${row.id}`;
  article.append(title, doc.createTextNode(" "));

  const nodes = [];
  for (const phase of row.phases) {
    const start = toMillis(phase.start);
    const end = toMillis(phase.end);
    if (start === null || end === null || start > time) {
      continue;
    }
    nodes.push({
      time: start,
      order: 0,
      kind: "phase",
      phase: phase.phase,
      start,
      end: Math.min(end, time),
    });
  }
  for (const marker of row.markers) {
    const at = toMillis(marker.at);
    if (at === null || at > time) {
      continue;
    }
    nodes.push({ time: at, order: 1, kind: "marker", marker: marker.marker, at });
  }
  nodes.sort((left, right) => left.time - right.time || left.order - right.order);

  for (const node of nodes) {
    if (node.kind === "phase") {
      const element = templateNode(
        doc,
        template,
        `[data-phase="${node.phase}"]`,
        "span",
        "replay-phase",
        PHASE_LABELS[node.phase] || node.phase,
      );
      element.setAttribute("data-phase", node.phase);
      element.setAttribute("data-start", new Date(node.start).toISOString());
      element.setAttribute("data-end", new Date(node.end).toISOString());
      article.append(element);
    } else {
      const element = templateNode(
        doc,
        template,
        `[data-marker="${node.marker}"]`,
        "span",
        "replay-marker",
        MARKER_LABELS[node.marker] || node.marker,
      );
      element.setAttribute("data-marker", node.marker);
      element.setAttribute("data-at", new Date(node.at).toISOString());
      article.append(element);
    }
  }
  return article;
}

function templateNode(doc, template, selector, tag, className, label) {
  const prototype =
    template && template.content ? template.content.querySelector(selector) : null;
  if (prototype) {
    return prototype.cloneNode(true);
  }
  const element = doc.createElement(tag);
  element.className = className;
  element.textContent = label;
  return element;
}

function formatDisplayTime(ms) {
  const date = new Date(ms);
  const pad = (value, width = 2) => String(value).padStart(width, "0");
  return `${pad(date.getFullYear(), 4)}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}
