import { formatLocalTime } from "/shared/time.js";

const OBSERVE_ACCEPT = "application/vnd.devflow.observe+json; version=1";
const FLEET_SCHEMA = "devflow.observe.fleet/v1";
const REPORT_SCHEMA = "devflow.observe.report/v1";
const TRAIN_SCHEMA = "devflow.observe.train/v1";
const OBSERVE_TIMEOUT_MS = 10000;
const TRAINS_LOADING_MESSAGE = "Loading trains...";
const TRAINS_NO_PROJECTS_MESSAGE = "No projects registered.";
export const TRAINS_UNAVAILABLE_MESSAGE = "Trains data unavailable.";
const TRAINS_NO_TARGETS_MESSAGE = "No trains configured.";
const TRAINS_RECENT_EMPTY_MESSAGE = "No recent landings.";
const TRAINS_RECENT_UNAVAILABLE_PREFIX = "Recent landings unavailable: ";
const TRAINS_FLEET_UNAVAILABLE_PREFIX = "Train status unavailable: ";
const TRAINS_DETAILS_LOADING_MESSAGE = "Loading train details...";
const TRAINS_DETAILS_UNAVAILABLE_PREFIX = "Train details unavailable: ";
const OBSERVE_UNEXPECTED_MESSAGE = "Unexpected observe response";
const OBSERVE_TIMEOUT_MESSAGE = "Request timed out";
const OBSERVE_REQUEST_FAILED_MESSAGE = "Request failed";
const RECENT_LANDINGS_LIMIT = 5;
const trainValidators = new WeakMap();
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const DETAILS_KEY_PREFIX = "train:";
const TRAIN_PHASE_LABELS = {
  paused: "Paused",
  broken: "Broken",
  failed: "Failed",
  running: "Running",
  idle: "Idle",
  unknown: "Disconnected",
};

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
 * Requests and validates the fleet view for one project through transport.
 */
export function requestObserveFleet(project, transport) {
  return requestObserveJSON(observeFleetURL(project), FLEET_SCHEMA, transport);
}

/**
 * Requests and validates the report view for one project through transport.
 */
export function requestObserveReport(project, transport) {
  return requestObserveJSON(observeReportURL(project), REPORT_SCHEMA, transport);
}

/**
 * Requests and validates the train view for one project and target through
 * transport.
 */
export function requestObserveTrain(project, target, transport) {
  const url = observeTrainURL(project, target);
  let cache = null;
  if (transport !== null && typeof transport === "object") {
    cache = trainValidators.get(transport);
    if (cache === undefined) {
      cache = new Map();
      trainValidators.set(transport, cache);
    }
  }
  return requestObserveJSON(url, TRAIN_SCHEMA, transport, cache === null ? undefined : { cache, url });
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
    const open = details.open === true;
    const state = this.projectStates.get(identity.project);
    const existing = state === undefined ? undefined : state.trains.get(identity.target);
    if (existing !== undefined && existing.open === open) {
      return Promise.resolve(true);
    }
    return this.setTrainOpen(identity.project, identity.target, open);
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
    const signature = this.renderSignature();
    if (signature === this.placeholderText) {
      return;
    }
    const nodes = this.buildNodes();
    this.placeholderText = signature;
    const focusKey = this.captureFocusKey(container);
    const view = this.document.defaultView || (typeof window === "undefined" ? null : window);
    const scrollX = view === null ? 0 : view.scrollX;
    const scrollY = view === null ? 0 : view.scrollY;
    container.replaceChildren(...nodes);
    this.restoreFocusKey(container, focusKey);
    if (view !== null && typeof view.scrollTo === "function" &&
      (view.scrollX !== scrollX || view.scrollY !== scrollY)) {
      view.scrollTo(scrollX, scrollY);
    }
  }

  renderSignature() {
    const projects = [];
    for (const project of this.requestedProjects) {
      const state = this.projectStates.get(project);
      if (state === undefined) {
        projects.push([project, null]);
        continue;
      }
      const trains = [];
      for (const [target, entry] of state.trains) {
        trains.push([target, entry.view, entry.error, entry.loading]);
      }
      projects.push([
        project,
        state.fleet,
        state.fleetError,
        state.report,
        state.reportError,
        state.stale,
        state.updatedAt,
        state.unavailable,
        trains,
      ]);
    }
    return JSON.stringify({
      ready: this.scope.ready,
      unknownProject: this.scope.unknownProject,
      project: this.scope.project,
      requested: this.requestedProjects,
      projects,
    });
  }

  buildNodes() {
    if (!this.scope.ready) {
      return [messageNode(this.document, "trains-loading", TRAINS_LOADING_MESSAGE)];
    }
    if (this.scope.unknownProject) {
      return [messageNode(this.document, "trains-unavailable", TRAINS_UNAVAILABLE_MESSAGE)];
    }
    if (this.requestedProjects.length === 0) {
      return [messageNode(this.document, "trains-empty", TRAINS_NO_PROJECTS_MESSAGE)];
    }
    if (this.allProjectsUnavailableWithoutContent()) {
      return [messageNode(this.document, "trains-unavailable", TRAINS_UNAVAILABLE_MESSAGE)];
    }
    return this.requestedProjects.map((project) => this.buildProjectGroup(project));
  }

  allProjectsUnavailableWithoutContent() {
    for (const project of this.requestedProjects) {
      const state = this.projectStates.get(project);
      if (
        state === undefined ||
        !state.unavailable ||
        state.fleet !== null ||
        state.report !== null
      ) {
        return false;
      }
    }
    return true;
  }

  buildProjectGroup(project) {
    const state = this.projectStates.get(project);
    const group = elementNode(this.document, "div", "trains-project");
    group.dataset.project = project;
    const heading = elementNode(this.document, "h3", "trains-project-heading", project);
    group.append(heading);
    if (state === undefined) {
      group.append(messageNode(this.document, "trains-loading", TRAINS_LOADING_MESSAGE));
      return group;
    }
    if (state.unavailable && state.fleet === null && state.report === null) {
      group.append(messageNode(this.document, "trains-unavailable", TRAINS_UNAVAILABLE_MESSAGE));
      return group;
    }
    if (state.stale) {
      group.append(staleNode(this.document, state));
    }
    if (state.unavailable) {
      group.append(messageNode(this.document, "trains-unavailable", TRAINS_UNAVAILABLE_MESSAGE));
    }
    group.append(this.buildFleetSection(project, state));
    group.append(this.buildRecentLandings(state));
    return group;
  }

  buildFleetSection(project, state) {
    const section = elementNode(this.document, "div", "trains-fleet");
    if (state.fleetError !== null && state.fleet !== null) {
      section.append(
        messageNode(
          this.document,
          "trains-error",
          `${TRAINS_FLEET_UNAVAILABLE_PREFIX}${state.fleetError}`,
        ),
      );
    }
    if (state.fleet === null) {
      if (state.fleetError !== null) {
        section.append(
          messageNode(
            this.document,
            "trains-error",
            `${TRAINS_FLEET_UNAVAILABLE_PREFIX}${state.fleetError}`,
          ),
        );
      } else if (!state.unavailable) {
        section.append(messageNode(this.document, "trains-loading", TRAINS_LOADING_MESSAGE));
      }
      return section;
    }
    if (state.fleet.targets.length === 0) {
      section.append(messageNode(this.document, "trains-empty", TRAINS_NO_TARGETS_MESSAGE));
      return section;
    }
    const list = elementNode(this.document, "div", "trains-targets");
    for (const entry of state.fleet.targets) {
      list.append(this.buildTargetRow(project, state, entry));
    }
    section.append(list);
    return section;
  }

  buildTargetRow(project, state, entry) {
    const target = entry.target;
    const trainEntry = this.ensureTrainEntry(state, target);
    const details = elementNode(this.document, "details", "train-target");
    details.dataset.key = `${DETAILS_KEY_PREFIX}${project}:${target}`;
    details.dataset.project = project;
    details.dataset.target = target;
    details.open = trainEntry.open === true;

    const summary = elementNode(this.document, "summary", "train-target-summary");
    summary.dataset.focusKey = `${DETAILS_KEY_PREFIX}${project}:${target}`;
    summary.append(elementNode(this.document, "span", "train-target-name", target || "—"));
    const status = fleetStatus(entry);
    const badge = elementNode(
      this.document,
      "span",
      `status-pill train-status train-status-${status.key}`,
      status.label,
    );
    summary.append(
      badge,
      elementNode(
        this.document,
        "span",
        "trains-queue",
        `${entry.open_segments} open, ${entry.failed_segments} failed`,
      ),
    );
    if (entry.source !== "") {
      summary.append(
        elementNode(this.document, "span", "trains-source", `Source: ${entry.source}`),
      );
    }
    summary.append(
      elementNode(this.document, "span", "trains-head", `Head: ${entry.head || "—"}`),
      elementNode(
        this.document,
        "span",
        "trains-observed",
        `Observed: ${formatTrainTime(entry.observed_at)}`,
      ),
    );
    details.append(summary);
    details.append(this.buildTargetBody(trainEntry));
    return details;
  }

  buildTargetBody(entry) {
    const body = elementNode(this.document, "div", "train-target-body");
    if (entry.view === null) {
      if (entry.error !== null) {
        body.append(
          messageNode(
            this.document,
            "trains-error",
            `${TRAINS_DETAILS_UNAVAILABLE_PREFIX}${entry.error}`,
          ),
        );
      } else if (entry.loading) {
        body.append(messageNode(this.document, "trains-loading", TRAINS_DETAILS_LOADING_MESSAGE));
      }
      return body;
    }
    if (entry.error !== null) {
      body.append(
        messageNode(
          this.document,
          "trains-error",
          `${TRAINS_DETAILS_UNAVAILABLE_PREFIX}${entry.error}`,
        ),
      );
    }
    body.append(buildTrainView(this.document, entry.view));
    return body;
  }

  buildRecentLandings(state) {
    const section = elementNode(this.document, "div", "trains-report");
    section.append(elementNode(this.document, "h4", "trains-report-heading", "Recent landings"));
    if (state.reportError !== null) {
      section.append(
        messageNode(
          this.document,
          "trains-error",
          `${TRAINS_RECENT_UNAVAILABLE_PREFIX}${state.reportError}`,
        ),
      );
    }
    if (state.report === null) {
      if (state.reportError === null && !state.unavailable) {
        section.append(
          messageNode(this.document, "trains-loading", "Loading recent landings..."),
        );
      }
      return section;
    }
    for (const entry of state.report.errors) {
      const target = entry.target === "" ? "unknown target" : entry.target;
      section.append(
        messageNode(
          this.document,
          "trains-note",
          `${target}: recent landings unavailable`,
        ),
      );
    }
    const landings = collectRecentLandings(state.report);
    if (landings.length === 0) {
      section.append(messageNode(this.document, "trains-empty", TRAINS_RECENT_EMPTY_MESSAGE));
      return section;
    }
    const list = elementNode(this.document, "ul", "trains-landings");
    for (const landing of landings) {
      const item = elementNode(this.document, "li", "train-landing");
      item.append(
        elementNode(this.document, "span", "train-landing-target", landing.target || "—"),
        elementNode(
          this.document,
          "span",
          "train-landing-segment",
          `Segment: ${landing.segment_id}`,
        ),
        elementNode(
          this.document,
          "span",
          "train-landing-tag",
          `Tag: ${landing.tag === "" ? "—" : landing.tag}`,
        ),
        elementNode(
          this.document,
          "span",
          "train-landing-time",
          `Landed: ${formatTrainTime(landing.landed_at)}`,
        ),
        elementNode(
          this.document,
          "span",
          "train-landing-duration",
          `Duration: ${formatTrainDuration(landing.duration_seconds)}`,
        ),
      );
      list.append(item);
    }
    section.append(list);
    return section;
  }

  captureFocusKey(container) {
    const active = this.document.activeElement;
    if (active === null || active === undefined) {
      return "";
    }
    if (typeof container.contains === "function" && !container.contains(active)) {
      return "";
    }
    return typeof active.dataset === "object" && active.dataset !== null
      ? textValue(active.dataset.focusKey)
      : "";
  }

  restoreFocusKey(container, focusKey) {
    if (focusKey === "" || typeof container.querySelectorAll !== "function") {
      return;
    }
    for (const node of container.querySelectorAll("[data-focus-key]")) {
      if (node.dataset.focusKey === focusKey && typeof node.focus === "function") {
        node.focus({ preventScroll: true });
        return;
      }
    }
  }
}

function elementNode(doc, tag, className, text) {
  const node = doc.createElement(tag);
  if (className) {
    node.className = className;
  }
  if (text !== undefined && text !== null) {
    node.textContent = String(text);
  }
  return node;
}

function messageNode(doc, className, text) {
  return elementNode(doc, "p", className, text);
}

function staleNode(doc, state) {
  let text = "Stale data";
  if (state.updatedAt !== "") {
    const formatted = formatLocalTime(state.updatedAt, "");
    if (formatted !== "") {
      text = `Stale data, last updated ${formatted}`;
    }
  }
  return messageNode(doc, "trains-stale", text);
}

export function fleetStatus(entry) {
  const phase = textValue(entry.phase).toLowerCase();
  let key = "unknown";
  if (entry.paused || phase === "paused") {
    key = "paused";
  } else if (entry.broken || phase === "broken") {
    key = "broken";
  } else if (phase === "failed" || phase === "running" || phase === "idle") {
    key = phase;
  }
  return { key, label: TRAIN_PHASE_LABELS[key] || TRAIN_PHASE_LABELS.unknown };
}

export function trainViewStatus(view) {
  const phase = textValue(view.phase).toLowerCase();
  let key = "unknown";
  if (view.paused !== null || phase === "paused") {
    key = "paused";
  } else if (view.breakage !== null || phase === "broken") {
    key = "broken";
  } else if (phase === "failed" || phase === "running" || phase === "idle") {
    key = phase;
  }
  return { key, label: TRAIN_PHASE_LABELS[key] || TRAIN_PHASE_LABELS.unknown };
}

function buildTrainView(doc, view) {
  const wrap = elementNode(doc, "div", "train-detail");
  const meta = elementNode(doc, "div", "train-detail-meta");
  const status = trainViewStatus(view);
  meta.append(
    elementNode(
      doc,
      "span",
      `status-pill train-status train-status-${status.key}`,
      status.label,
    ),
    elementNode(doc, "span", "trains-head", `Head: ${view.head || "—"}`),
    elementNode(doc, "span", "trains-next-base", `Next base: ${view.next_base || "—"}`),
    elementNode(
      doc,
      "span",
      "trains-observed",
      `Observed: ${formatTrainTime(view.observed_at)}`,
    ),
  );
  wrap.append(meta);

  if (view.paused !== null) {
    wrap.append(
      messageNode(
        doc,
        "train-detail-paused",
        `Paused since: ${formatTrainTime(view.paused.since)}; Reason: ${
          view.paused.reason === "" ? "—" : view.paused.reason
        }`,
      ),
    );
  }
  if (view.breakage !== null) {
    const lastPassed =
      typeof view.breakage.last_passed === "string" && view.breakage.last_passed !== ""
        ? view.breakage.last_passed
        : "—";
    wrap.append(
      messageNode(
        doc,
        "train-detail-breakage",
        `Breakage since: ${formatTrainTime(view.breakage.since)}; Last passed: ${lastPassed}; Failing: ${
          formatJSONText(view.breakage.failing)
        }`,
      ),
    );
  }

  wrap.append(elementNode(doc, "h4", "train-detail-heading", "Queued segments"));
  if (view.segments.length === 0) {
    wrap.append(messageNode(doc, "trains-empty", "No queued segments."));
  } else {
    const segments = elementNode(doc, "div", "train-segments");
    for (const segment of view.segments) {
      const row = elementNode(doc, "div", "train-segment");
      row.append(
        elementNode(
          doc,
          "div",
          "train-segment-meta",
          `Position: ${segment.position} · ID: ${segment.id} · Kind: ${
            segment.kind || "—"
          } · State: ${segment.state || "—"} · Phase: ${segment.phase || "—"} · Tag: ${
            segment.tag || "—"
          } · Requested by: ${segment.requested_by || "—"} · Age: ${
            formatTrainDuration(segment.age_seconds)
          }`,
        ),
      );
      if (segment.blocker.reason !== "" || segment.blocker.detail !== null) {
        row.append(
          elementNode(
            doc,
            "div",
            "train-segment-blocker",
            `Blocker reason: ${segment.blocker.reason || "—"}; Detail: ${
              formatJSONText(segment.blocker.detail)
            }`,
          ),
        );
      }
      if (segment.failure !== null) {
        row.append(
          elementNode(
            doc,
            "div",
            "train-segment-failure",
            `Failure: ${formatJSONText(segment.failure)}`,
          ),
        );
      }
      segments.append(row);
    }
    wrap.append(segments);
  }

  wrap.append(elementNode(doc, "h4", "train-detail-heading", "Resources"));
  if (view.resources.length === 0) {
    wrap.append(messageNode(doc, "trains-empty", "No resource status."));
  } else {
    const resources = elementNode(doc, "div", "train-resources");
    for (const resource of view.resources) {
      const maxJobs =
        resource.max_concurrent_jobs === null ? "unlimited" : resource.max_concurrent_jobs;
      const available = resource.available === null ? "—" : resource.available;
      resources.append(
        elementNode(
          doc,
          "div",
          "train-resource",
          `Pool: ${resource.pool || "—"} · Kind: ${resource.kind || "—"} · Online: ${
            resource.online
          } · Busy: ${resource.busy} · Pending: ${resource.pending} · In progress: ${
            resource.in_progress
          } · Max concurrent jobs: ${maxJobs} · Available: ${available}`,
        ),
      );
    }
    wrap.append(resources);
  }
  return wrap;
}

export function collectRecentLandings(report) {
  const items = [];
  for (const targetReport of report.targets) {
    for (const landing of targetReport.landed) {
      items.push({
        target: targetReport.target,
        segment_id: landing.segment_id,
        tag: landing.tag,
        landed_at: landing.landed_at,
        duration_seconds: landing.duration_seconds,
        check_pr: landing.check_pr,
      });
    }
  }
  items.sort((left, right) => landingTimestamp(right.landed_at) - landingTimestamp(left.landed_at));
  return items.slice(0, RECENT_LANDINGS_LIMIT);
}

function landingTimestamp(value) {
  if (value === "") {
    return -Infinity;
  }
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : -Infinity;
}

export function formatTrainTime(value) {
  return formatLocalTime(value, "—");
}

export function formatTrainDuration(seconds) {
  const value = Number.isFinite(seconds) ? Math.max(0, Math.floor(seconds)) : 0;
  if (value < 60) {
    return `${value}s`;
  }
  const hours = Math.floor(value / 3600);
  const minutes = Math.floor((value % 3600) / 60);
  const rest = value % 60;
  const parts = [];
  if (hours > 0) {
    parts.push(`${hours}h`);
  }
  if (minutes > 0 || hours > 0) {
    if (minutes > 0) {
      parts.push(`${minutes}m`);
    }
  }
  if (rest > 0) {
    parts.push(`${rest}s`);
  }
  if (parts.length === 0) {
    parts.push("0s");
  }
  return `${parts.join(" ")} (${value}s)`;
}

function formatJSONText(value) {
  if (value === null || value === undefined) {
    return "—";
  }
  if (typeof value === "string") {
    return value.trim() === "" ? "—" : value;
  }
  if (typeof value === "number" || typeof value === "boolean") {
    return String(value);
  }
  try {
    const text = JSON.stringify(value);
    return text === undefined || text === "" ? "—" : text;
  } catch (_) {
    return "—";
  }
}

async function requestObserveJSON(url, expectedSchema, transport, validator) {
  const controller = new AbortController();
  const controllers =
    transport !== null && typeof transport === "object" ? transport.controllers : undefined;
  let timedOut = false;
  const timeoutId = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, OBSERVE_TIMEOUT_MS);
  if (controllers !== undefined) {
    controllers.add(controller);
  }
  try {
    const fetchTransport =
      transport !== null && typeof transport === "object" && typeof transport.fetch === "function"
        ? transport
        : null;
    if (fetchTransport === null) {
      throw new Error(OBSERVE_REQUEST_FAILED_MESSAGE);
    }
    const headers = { Accept: OBSERVE_ACCEPT };
    const validated = validator === undefined ? undefined : validator.cache.get(validator.url);
    if (validated !== undefined) {
      headers["If-None-Match"] = validated.etag;
    }
    const response = await fetchTransport.fetch(url, {
      method: "GET",
      cache: "no-store",
      headers,
      signal: controller.signal,
    });
    if (response.status === 304 && validated !== undefined) {
      return { kind: "ok", body: validated.body };
    }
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
    if (validator !== undefined) {
      const etag = response.headers && typeof response.headers.get === "function" ? response.headers.get("ETag") : null;
      if (typeof etag === "string" && etag !== "") {
        validator.cache.set(validator.url, { etag, body });
      } else {
        validator.cache.delete(validator.url);
      }
    }
    return { kind: "ok", body };
  } catch (_) {
    return {
      kind: "error",
      message: timedOut ? OBSERVE_TIMEOUT_MESSAGE : OBSERVE_REQUEST_FAILED_MESSAGE,
    };
  } finally {
    clearTimeout(timeoutId);
    if (controllers !== undefined) {
      controllers.delete(controller);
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
        check_pr: positiveIntegerOrNull(landed.check_pr),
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
    check_pr: positiveIntegerOrNull(segment.check_pr),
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

function positiveIntegerOrNull(value) {
  return Number.isInteger(value) && value > 0 ? value : null;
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
