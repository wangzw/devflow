const OBSERVE_ACCEPT = "application/vnd.devflow.observe+json; version=1";
const FLEET_SCHEMA = "devflow.observe.fleet/v1";
const REPORT_SCHEMA = "devflow.observe.report/v1";
const TRAIN_SCHEMA = "devflow.observe.train/v1";
const OBSERVE_TIMEOUT_MS = 10000;
const TRAINS_LOADING_MESSAGE = "Loading trains...";
const TRAINS_NO_PROJECTS_MESSAGE = "No projects registered.";
const TRAINS_UNAVAILABLE_MESSAGE = "Trains data unavailable.";
const OBSERVE_UNEXPECTED_MESSAGE = "Unexpected observe response";
const OBSERVE_TIMEOUT_MESSAGE = "Request timed out";
const OBSERVE_REQUEST_FAILED_MESSAGE = "Request failed";
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const DETAILS_KEY_PREFIX = "train:";

/**
 * Returns the observe fleet URL for one project.
 */
export function observeFleetURL(project) {
  return `/api/v1/observe/trains?project=${encodeURIComponent(project)}`;
}

/**
 * Returns the observe report URL for one project.
 */
export function observeReportURL(project) {
  return `/api/v1/observe/report?project=${encodeURIComponent(project)}`;
}

/**
 * Encodes a target branch for the observe target path, replacing "/" with "~".
 */
export function encodeTarget(target) {
  return encodeURIComponent(textValue(target).split("/").join("~"));
}

/**
 * Returns the observe train view URL for one project and target.
 */
export function observeTrainURL(project, target) {
  return `/api/v1/observe/trains/${encodeTarget(target)}?project=${encodeURIComponent(project)}`;
}

/**
 * Normalizes a fleet view into defensive field defaults.
 */
export function normalizeFleetView(body) {
  const root = objectValue(body) || {};
  return {
    schema: textValue(root.schema),
    targets: arrayValue(root.targets).map((entry) => normalizeFleetEntry(entry)),
  };
}

/**
 * Normalizes a report view into defensive field defaults.
 */
export function normalizeReportView(body) {
  const root = objectValue(body) || {};
  return {
    schema: textValue(root.schema),
    from: timeValue(root.from),
    to: timeValue(root.to),
    targets: arrayValue(root.targets).map((entry) => normalizeTargetReport(entry)),
    total: objectValue(root.total) || {},
    errors: arrayValue(root.errors).map((entry) => {
      const value = objectValue(entry) || {};
      return {
        target: textValue(value.target),
        cause: textValue(value.cause),
      };
    }),
  };
}

/**
 * Normalizes a train view into defensive field defaults.
 */
export function normalizeTrainView(body) {
  const root = objectValue(body) || {};
  const breakage = objectValue(root.breakage);
  const paused = objectValue(root.paused);
  return {
    schema: textValue(root.schema),
    target: textValue(root.target),
    cursor: numberValue(root.cursor),
    observed_at: timeValue(root.observed_at),
    head: textValue(root.head),
    next_base: textValue(root.next_base),
    phase: textValue(root.phase) || "unknown",
    segments: arrayValue(root.segments).map((entry) => normalizeSegment(entry)),
    breakage:
      breakage === null
        ? null
        : {
            since: timeValue(breakage.since),
            failing: breakage.failing === undefined ? null : breakage.failing,
            last_passed: typeof breakage.last_passed === "string" ? breakage.last_passed : null,
          },
    paused:
      paused === null
        ? null
        : {
            since: timeValue(paused.since),
            reason: textValue(paused.reason),
          },
    resources: arrayValue(root.resources).map((entry) => normalizeResource(entry)),
  };
}

/**
 * Creates the trains panel data and state controller. A missing root element
 * leaves the panel inert so the rest of the dashboard can load independently.
 */
export function createTrainsPanel(options = {}) {
  const doc = options.document || (typeof document === "undefined" ? null : document);
  const root =
    options.root !== undefined
      ? options.root
      : doc === null
        ? null
        : doc.getElementById("trains");
  const fetchImpl =
    typeof options.fetch === "function"
      ? options.fetch
      : (input, init) => globalThis.fetch(input, init);
  const now = typeof options.now === "function" ? options.now : () => Date.now();
  return new TrainsPanel({ root, doc, fetchImpl, now });
}

class TrainsPanel {
  constructor({ root, doc, fetchImpl, now }) {
    this.root = root;
    this.document = doc;
    this.fetch = fetchImpl;
    this.now = now;
    this.scope = { project: "", projects: [], unknownProject: false, ready: false };
    this.requestedProjects = [];
    this.projectStates = new Map();
    this.streamFlags = new Map();
    this.trainInFlight = new Map();
    this.controllers = new Set();
    this.refreshing = false;
    this.refreshPromise = null;
    this.disposed = false;
    this.placeholderText = "";
    this.boundToggle = null;
    if (this.root !== null && typeof this.root.addEventListener === "function") {
      this.boundToggle = (event) => this.handleRootToggle(event);
      this.root.addEventListener("toggle", this.boundToggle, true);
    }
  }

  setScope({ project = "", projects = [], unknownProject = false } = {}) {
    if (this.disposed) {
      return;
    }
    const cleanedProjects = [];
    const seen = new Set();
    for (const raw of Array.isArray(projects) ? projects : []) {
      if (typeof raw !== "string") {
        continue;
      }
      const name = raw.trim();
      if (name === "" || seen.has(name)) {
        continue;
      }
      seen.add(name);
      cleanedProjects.push(name);
    }
    const selected = typeof project === "string" ? project.trim() : "";
    const unknown = unknownProject === true;
    let requested = [];
    if (!unknown) {
      requested = selected !== "" ? [selected] : cleanedProjects;
    }
    this.scope = {
      project: selected,
      projects: cleanedProjects,
      unknownProject: unknown,
      ready: true,
    };
    this.requestedProjects = requested;
    if (unknown) {
      this.projectStates.clear();
      this.streamFlags.clear();
      this.trainInFlight.clear();
    }
    this.render();
  }

  refresh() {
    if (this.disposed || this.root === null) {
      return Promise.resolve(false);
    }
    if (this.refreshing) {
      return this.refreshPromise || Promise.resolve(false);
    }
    if (this.requestedProjects.length === 0) {
      this.render();
      return Promise.resolve(true);
    }
    this.refreshing = true;
    const projects = this.requestedProjects.slice();
    this.render();
    const work = Promise.allSettled(projects.map((project) => this.refreshProject(project)))
      .then(() => {
        if (!this.disposed) {
          this.render();
        }
      })
      .finally(() => {
        this.refreshing = false;
        this.refreshPromise = null;
      });
    this.refreshPromise = work;
    return work;
  }

  loadTrainView(project, target) {
    return this.requestTrainView(project, target, { render: true });
  }

  setTrainOpen(project, target, open) {
    if (this.disposed) {
      return Promise.resolve(false);
    }
    const state = this.ensureProjectState(project);
    const entry = this.ensureTrainEntry(state, target);
    entry.open = open === true;
    if (entry.open && entry.view === null && !entry.loading) {
      return this.requestTrainView(project, target, { render: true });
    }
    this.render();
    return Promise.resolve(true);
  }

  handleDetailsToggle(details) {
    if (details === null || typeof details !== "object") {
      return Promise.resolve(false);
    }
    const identity = trainDetailsIdentity(details);
    if (identity.project === "" || identity.target === "") {
      return Promise.resolve(false);
    }
    return this.setTrainOpen(identity.project, identity.target, details.open === true);
  }

  getState() {
    const projects = {};
    for (const [name, state] of this.projectStates) {
      const trains = {};
      for (const [target, entry] of state.trains) {
        trains[target] = {
          view: entry.view,
          error: entry.error,
          loading: entry.loading,
          open: entry.open,
        };
      }
      projects[name] = {
        fleet: state.fleet,
        fleetError: state.fleetError,
        report: state.report,
        reportError: state.reportError,
        stale: state.stale,
        updatedAt: state.updatedAt,
        unavailable: state.unavailable,
        trains,
      };
    }
    return {
      scope: { ...this.scope },
      requestedProjects: this.requestedProjects.slice(),
      refreshing: this.refreshing,
      projects,
    };
  }

  dispose() {
    this.disposed = true;
    if (
      this.root !== null &&
      this.boundToggle !== null &&
      typeof this.root.removeEventListener === "function"
    ) {
      this.root.removeEventListener("toggle", this.boundToggle, true);
    }
    for (const controller of this.controllers) {
      controller.abort();
    }
    this.controllers.clear();
    this.trainInFlight.clear();
    this.refreshing = false;
    this.refreshPromise = null;
  }

  refreshProject(project) {
    const state = this.ensureProjectState(project);
    const flags = this.ensureStreamFlags(project);
    const tasks = [
      this.refreshFleet(project, state, flags),
      this.refreshReport(project, state, flags),
    ];
    for (const [target, entry] of Array.from(state.trains.entries())) {
      if (entry.open) {
        tasks.push(this.requestTrainView(project, target, { render: false }));
      }
    }
    return Promise.allSettled(tasks).then(() => {
      if (!this.disposed) {
        this.syncProjectState(state, flags);
      }
    });
  }

  async refreshFleet(project, state, flags) {
    const result = await requestObserveJSON(observeFleetURL(project), FLEET_SCHEMA, this);
    if (this.disposed) {
      return;
    }
    if (result.kind === "ok") {
      state.fleet = normalizeFleetView(result.body);
      state.fleetError = null;
      flags.fleetUnavailable = false;
      state.updatedAt = this.timestamp();
    } else if (result.kind === "unavailable") {
      flags.fleetUnavailable = true;
    } else {
      flags.fleetUnavailable = false;
      state.fleetError = result.message;
    }
  }

  async refreshReport(project, state, flags) {
    const result = await requestObserveJSON(observeReportURL(project), REPORT_SCHEMA, this);
    if (this.disposed) {
      return;
    }
    if (result.kind === "ok") {
      state.report = normalizeReportView(result.body);
      state.reportError = null;
      flags.reportUnavailable = false;
      state.updatedAt = this.timestamp();
    } else if (result.kind === "unavailable") {
      flags.reportUnavailable = true;
    } else {
      flags.reportUnavailable = false;
      state.reportError = result.message;
    }
  }

  requestTrainView(project, target, options = {}) {
    if (this.disposed) {
      return Promise.resolve(false);
    }
    const state = this.ensureProjectState(project);
    const entry = this.ensureTrainEntry(state, target);
    const key = `${project}\u0000${target}`;
    const existing = this.trainInFlight.get(key);
    if (existing !== undefined) {
      return existing;
    }
    const render = options.render !== false;
    entry.loading = true;
    entry.error = null;
    if (render) {
      this.render();
    }
    const work = this.fetchTrain(project, target, entry)
      .catch(() => false)
      .finally(() => {
        entry.loading = false;
        this.trainInFlight.delete(key);
        if (render && !this.disposed) {
          this.render();
        }
      });
    this.trainInFlight.set(key, work);
    return work;
  }

  async fetchTrain(project, target, entry) {
    const result = await requestObserveJSON(observeTrainURL(project, target), TRAIN_SCHEMA, this);
    if (this.disposed) {
      return false;
    }
    if (result.kind === "ok") {
      entry.view = normalizeTrainView(result.body);
      entry.error = null;
      return true;
    }
    entry.error = result.kind === "unavailable" ? TRAINS_UNAVAILABLE_MESSAGE : result.message;
    return false;
  }

  syncProjectState(state, flags) {
    const bothUnavailable = flags.fleetUnavailable && flags.reportUnavailable;
    if (bothUnavailable) {
      state.fleetError = null;
      state.reportError = null;
      state.unavailable = true;
      state.stale = state.fleet !== null || state.report !== null;
      return;
    }
    state.unavailable = false;
    if (flags.fleetUnavailable) {
      state.fleetError = TRAINS_UNAVAILABLE_MESSAGE;
    }
    if (flags.reportUnavailable) {
      state.reportError = TRAINS_UNAVAILABLE_MESSAGE;
    }
    state.stale = state.fleetError !== null || state.reportError !== null;
  }

  handleRootToggle(event) {
    const target = event && event.target;
    if (target === null || typeof target !== "object") {
      return;
    }
    if (String(target.tagName || "").toUpperCase() !== "DETAILS") {
      return;
    }
    const hasClass =
      target.classList !== undefined &&
      target.classList !== null &&
      typeof target.classList.contains === "function" &&
      target.classList.contains("train-target");
    const key =
      typeof target.getAttribute === "function" ? target.getAttribute("data-key") || "" : "";
    if (!hasClass && !key.startsWith(DETAILS_KEY_PREFIX)) {
      return;
    }
    this.handleDetailsToggle(target);
  }

  ensureProjectState(project) {
    let state = this.projectStates.get(project);
    if (state === undefined) {
      state = {
        fleet: null,
        fleetError: null,
        report: null,
        reportError: null,
        stale: false,
        updatedAt: "",
        unavailable: false,
        trains: new Map(),
      };
      this.projectStates.set(project, state);
    }
    return state;
  }

  ensureStreamFlags(project) {
    let flags = this.streamFlags.get(project);
    if (flags === undefined) {
      flags = { fleetUnavailable: false, reportUnavailable: false };
      this.streamFlags.set(project, flags);
    }
    return flags;
  }

  ensureTrainEntry(state, target) {
    let entry = state.trains.get(target);
    if (entry === undefined) {
      entry = { view: null, error: null, loading: false, open: false };
      state.trains.set(target, entry);
    }
    return entry;
  }

  timestamp() {
    const value = this.now();
    const date = value instanceof Date ? value : new Date(value);
    if (Number.isNaN(date.getTime())) {
      return "";
    }
    return date.toISOString();
  }

  render() {
    if (this.disposed || this.root === null) {
      return;
    }
    const body =
      typeof this.root.querySelector === "function"
        ? this.root.querySelector("[data-section-body]")
        : null;
    const container = body === null ? this.root : body;
    if (container === null || typeof container.replaceChildren !== "function") {
      return;
    }
    const lines = this.placeholderLines();
    const text = lines.join("\n");
    if (text === this.placeholderText) {
      return;
    }
    this.placeholderText = text;
    const nodes = [];
    for (const line of lines) {
      const node = this.document.createElement("p");
      node.className = "trains-placeholder";
      node.textContent = line;
      nodes.push(node);
    }
    container.replaceChildren(...nodes);
  }

  placeholderLines() {
    if (!this.scope.ready) {
      return [TRAINS_LOADING_MESSAGE];
    }
    if (this.scope.unknownProject) {
      return [TRAINS_UNAVAILABLE_MESSAGE];
    }
    if (this.requestedProjects.length === 0) {
      return [TRAINS_NO_PROJECTS_MESSAGE];
    }
    return this.requestedProjects.map((project) => this.placeholderLine(project));
  }

  placeholderLine(project) {
    const state = this.projectStates.get(project);
    if (state === undefined) {
      return `${project}: ${TRAINS_LOADING_MESSAGE}`;
    }
    if (state.unavailable) {
      return `${project}: ${TRAINS_UNAVAILABLE_MESSAGE}`;
    }
    if (state.fleet !== null) {
      const suffix = state.stale ? " (stale)" : "";
      return `${project}: ${state.fleet.targets.length} targets${suffix}`;
    }
    if (state.fleetError !== null) {
      return `${project}: Train status unavailable: ${state.fleetError}`;
    }
    if (state.report !== null) {
      return `${project}: Report loaded`;
    }
    return `${project}: ${TRAINS_LOADING_MESSAGE}`;
  }
}

async function requestObserveJSON(url, expectedSchema, panel) {
  const controller = new AbortController();
  let timedOut = false;
  const timeoutId = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, OBSERVE_TIMEOUT_MS);
  if (panel.controllers !== undefined) {
    panel.controllers.add(controller);
  }
  try {
    const response = await panel.fetch(url, {
      method: "GET",
      cache: "no-store",
      headers: { Accept: OBSERVE_ACCEPT },
      signal: controller.signal,
    });
    if (response.status === 404) {
      return { kind: "unavailable" };
    }
    if (response.status !== 200) {
      const body = await readJSON(response);
      return { kind: "error", message: observeErrorText(response.status, body) };
    }
    const body = await readJSON(response);
    if (!isSchemaDocument(body, expectedSchema)) {
      return { kind: "error", message: OBSERVE_UNEXPECTED_MESSAGE };
    }
    return { kind: "ok", body };
  } catch (_) {
    return {
      kind: "error",
      message: timedOut ? OBSERVE_TIMEOUT_MESSAGE : OBSERVE_REQUEST_FAILED_MESSAGE,
    };
  } finally {
    clearTimeout(timeoutId);
    if (panel.controllers !== undefined) {
      panel.controllers.delete(controller);
    }
  }
}

async function readJSON(response) {
  try {
    return await response.json();
  } catch (_) {
    return null;
  }
}

function isSchemaDocument(body, expectedSchema) {
  const value = objectValue(body);
  return value !== null && textValue(value.schema) === expectedSchema;
}

function observeErrorText(status, body) {
  const value = objectValue(body);
  if (value !== null) {
    const type = textValue(value.type).trim();
    const detail = textValue(value.detail).trim();
    if (type.startsWith("urn:devflow:")) {
      return detail === "" ? type : `${type}: ${detail}`;
    }
  }
  return `Observe request failed (HTTP ${status})`;
}

function normalizeFleetEntry(value) {
  const entry = objectValue(value) || {};
  return {
    target: textValue(entry.target),
    source: textValue(entry.source),
    phase: textValue(entry.phase) || "unknown",
    cursor: numberValue(entry.cursor),
    head: textValue(entry.head),
    next_base: textValue(entry.next_base),
    open_segments: countValue(entry.open_segments),
    failed_segments: countValue(entry.failed_segments),
    broken: booleanValue(entry.broken),
    paused: booleanValue(entry.paused),
    observed_at: timeValue(entry.observed_at),
  };
}

function normalizeTargetReport(value) {
  const entry = objectValue(value) || {};
  return {
    target: textValue(entry.target),
    landed: arrayValue(entry.landed).map((item) => {
      const landed = objectValue(item) || {};
      return {
        segment_id: numberValue(landed.segment_id),
        tag: textValue(landed.tag),
        base: textValue(landed.base),
        head: textValue(landed.head),
        landed_at: timeValue(landed.landed_at),
        duration_seconds: countValue(landed.duration_seconds),
      };
    }),
    voided: arrayValue(entry.voided),
    breakages: arrayValue(entry.breakages),
    retries: countValue(entry.retries),
    urgent_inserts: countValue(entry.urgent_inserts),
    performance: entry.performance === undefined ? null : entry.performance,
    has_more: entry.has_more === undefined ? null : entry.has_more,
  };
}

function normalizeSegment(value) {
  const segment = objectValue(value) || {};
  const blocker = objectValue(segment.blocker) || {};
  return {
    id: numberValue(segment.id),
    position: countValue(segment.position),
    kind: textValue(segment.kind),
    branch: textValue(segment.branch),
    base: textValue(segment.base),
    head: textValue(segment.head),
    state: textValue(segment.state),
    phase: textValue(segment.phase),
    tag: textValue(segment.tag),
    requested_by: textValue(segment.requested_by),
    accepted_at: timeValue(segment.accepted_at),
    age_seconds: countValue(segment.age_seconds),
    blocker: {
      reason: textValue(blocker.reason),
      detail: blocker.detail === undefined ? null : blocker.detail,
    },
    failure: segment.failure === undefined ? null : segment.failure,
  };
}

function normalizeResource(value) {
  const resource = objectValue(value) || {};
  return {
    pool: textValue(resource.pool),
    kind: textValue(resource.kind),
    online: countValue(resource.online),
    busy: countValue(resource.busy),
    pending: countValue(resource.pending),
    max_concurrent_jobs: nullableNumber(resource.max_concurrent_jobs),
    in_progress: countValue(resource.in_progress),
    available: nullableNumber(resource.available),
  };
}

function trainDetailsIdentity(details) {
  const dataset = details.dataset || {};
  const project = textValue(dataset.project).trim();
  const target = textValue(dataset.target).trim();
  if (project !== "" && target !== "") {
    return { project, target };
  }
  const key = textValue(dataset.key).trim();
  if (!key.startsWith(DETAILS_KEY_PREFIX)) {
    return { project: "", target: "" };
  }
  const rest = key.slice(DETAILS_KEY_PREFIX.length);
  const separator = rest.indexOf(":");
  if (separator <= 0 || separator === rest.length - 1) {
    return { project: "", target: "" };
  }
  return { project: rest.slice(0, separator), target: rest.slice(separator + 1) };
}

function objectValue(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value : null;
}

function arrayValue(value) {
  return Array.isArray(value) ? value : [];
}

function textValue(value) {
  return typeof value === "string" ? value : "";
}

function numberValue(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function countValue(value) {
  const number = numberValue(value);
  return number < 0 ? 0 : Math.floor(number);
}

function nullableNumber(value) {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function booleanValue(value) {
  return value === true;
}

function timeValue(value) {
  if (typeof value !== "string") {
    return "";
  }
  const text = value.trim();
  if (text === "" || !RFC3339_RE.test(text) || Number.isNaN(Date.parse(text))) {
    return "";
  }
  return text;
}
