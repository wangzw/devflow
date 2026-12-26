// Turns one /api/v1/dashboard response and the observe cache into the model
// shared by the four views. It reads structured fields only, never the DOM,
// storage, network or recorded text.

import { ANOMALY_KIND_NAMES } from "/shared/anomaly-kinds.js";
import { parseTime } from "/shared/time.js";
import { collectRecentLandings, fleetStatus } from "./trains-loader.js";
import { STAGES, WARN_STATUSES, stageOf, statusRank } from "/shared/ui.js";

const ACTIVITY_LIMIT = 12;
const TIME_CACHE_LIMIT = 20000;
const UNOFFERED_STALE_MS = 10 * 60 * 1000;
const LANDED_HOUR_MS = 60 * 60 * 1000;
const LANDED_EIGHT_HOURS_MS = 8 * LANDED_HOUR_MS;
const LANDED_DAY_MS = 24 * LANDED_HOUR_MS;
const WAKE_STATES = new Set(["subscription", "peers", "ineffective", "none"]);
const DECISION_CATEGORIES = new Set(["user", "agent", "anomaly_dismissal"]);
const QUEUED_STATUSES = new Set(["Dispatched", "Returned", "Unboarded"]);
const OLDEST_STATUSES = new Set(["Dispatched", "Approved"]);
const QUEUED_WAIT_KINDS = ["load", "conflict", "external"];
const QUEUED_WAIT_TITLE_KEYS = {
  load: "{n} waiting for machine load",
  conflict: "{n} waiting because of a conflict",
  external: "{n} waiting for an external condition",
};
const TRAIN_TONES = {
  paused: "warn",
  broken: "critical",
  failed: "critical",
  running: "active",
  idle: "idle",
  unknown: "warn",
};

export { ANOMALY_KIND_NAMES };

// Most time strings of a refresh round repeat the previous round's, so their
// parsed values are kept across builds, keyed by the string. The map is
// cleared when a new string would take it past TIME_CACHE_LIMIT entries.
const parsedTimes = new Map();

function cachedTime(value) {
  if (typeof value !== "string") {
    return parseTime(value);
  }
  const known = parsedTimes.get(value);
  if (known !== undefined) {
    return known;
  }
  if (parsedTimes.size >= TIME_CACHE_LIMIT) {
    parsedTimes.clear();
  }
  const parsed = parseTime(value);
  parsedTimes.set(value, parsed);
  return parsed;
}

export function anomalyKindName(kind) {
  const name = typeof kind === "string" ? kind : "";
  const mapped = hasOwn(ANOMALY_KIND_NAMES, name) ? ANOMALY_KIND_NAMES[name] : "";
  return mapped || name || "unknown";
}

// Structured message descriptors keep localization in the view layer. A
// descriptor has key/params, or one/count/params for pluralized view text.
function messageLabel(key, params) {
  return { key, params: params && typeof params === "object" ? params : {} };
}

function countedLabel(count, one, many) {
  return { key: many, one, count, params: {} };
}

function sameProject(left, right) {
  return text(left).toLowerCase() === text(right).toLowerCase();
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function list(value) {
  return Array.isArray(value) ? value.filter(isObject) : [];
}

function strings(value) {
  return Array.isArray(value)
    ? value.filter((entry) => typeof entry === "string" && entry !== "")
    : [];
}

function text(value) {
  return typeof value === "string" ? value : "";
}

function hasOwn(object, key) {
  return Object.prototype.hasOwnProperty.call(object, key);
}

function finiteNumber(value) {
  const number = typeof value === "number" ? value : Number(value);
  return Number.isFinite(number) ? number : 0;
}

function compareText(left, right) {
  const a = text(left);
  const b = text(right);
  if (a === b) {
    return 0;
  }
  return a < b ? -1 : 1;
}

function itemId(item) {
  const raw = isObject(item) ? item.id : undefined;
  const number = typeof raw === "number" ? raw : Number(raw);
  return Number.isFinite(number) ? number : 0;
}

function compareItemId(left, right) {
  return itemId(left) - itemId(right);
}

const STAGE_ORDER = new Map(STAGES.map((entry, index) => [entry.key, index]));

function stageIndex(stage) {
  const index = STAGE_ORDER.get(stage);
  return index === undefined ? STAGES.length : index;
}

export function compareUnits(a, b) {
  const left = isObject(a) ? a : {};
  const right = isObject(b) ? b : {};
  const stageDelta = stageIndex(text(left.stage)) - stageIndex(text(right.stage));
  if (stageDelta !== 0) {
    return stageDelta;
  }
  const rankDelta = statusRank(text(left.status)) - statusRank(text(right.status));
  if (rankDelta !== 0) {
    return rankDelta;
  }
  const projectDelta = compareText(left.project, right.project);
  if (projectDelta !== 0) {
    return projectDelta;
  }
  return compareItemId(left.item, right.item);
}

function resolveNow(root, options) {
  const parsed = cachedTime(root.now);
  if (Number.isFinite(parsed)) {
    return parsed;
  }
  const fallback = isObject(options) ? options.now : undefined;
  if (typeof fallback === "number" && Number.isFinite(fallback)) {
    return fallback;
  }
  if (fallback instanceof Date && Number.isFinite(fallback.getTime())) {
    return fallback.getTime();
  }
  const fallbackParsed = cachedTime(fallback);
  if (Number.isFinite(fallbackParsed)) {
    return fallbackParsed;
  }
  return Date.now();
}

function ageGrade(sinceMs, now) {
  if (!Number.isFinite(sinceMs)) {
    return "unknown";
  }
  const hours = (now - sinceMs) / 3_600_000;
  if (hours < 1) {
    return "fresh";
  }
  return hours < 24 ? "aging" : "stalled";
}

function normUnit(entry, task, now) {
  const item = isObject(entry.item) ? entry.item : {};
  const project = text(entry.project) || (task && task.project) || "";
  const status = text(item.status);
  const stage = stageOf(status);
  const at = cachedTime(entry.status_at);
  const elapsed = Number.isFinite(at) ? Math.max(0, (now - at) / 1000) : null;
  const blocked = list(entry.blocked);
  const waits = list(entry.waits);
  const queued =
    QUEUED_STATUSES.has(status) &&
    waits.some(
      (wait) => !isObject(wait.work_item) && QUEUED_WAIT_KINDS.includes(text(wait.kind)),
    );
  const rawUsual =
    entry.usual_seconds === null || entry.usual_seconds === undefined || entry.usual_seconds === ""
      ? Number.NaN
      : Number(entry.usual_seconds);
  const usual = Number.isFinite(rawUsual) && rawUsual > 0 ? rawUsual : null;
  const usualCount = finiteNumber(entry.usual_count);
  const session =
    typeof entry.session === "string" && entry.session !== "" ? entry.session : null;
  const long =
    stage !== "done" &&
    !queued &&
    blocked.length === 0 &&
    usual !== null &&
    elapsed !== null &&
    elapsed >= 5 * usual;
  return {
    key: `${project}:${item.id}`,
    project,
    item,
    status,
    stage,
    session,
    role: text(entry.session_role),
    at,
    elapsed,
    usual,
    usualCount,
    blocked,
    waits,
    task,
    warn: WARN_STATUSES.has(status),
    long,
    queued,
    deps: [],
    pending: [],
    dependents: [],
    unblocks: 0,
    rank: 0,
    ready: false,
  };
}

function resolveDependency(unit, target, byKey, byId) {
  if (target.id === undefined || target.id === null) {
    return null;
  }
  const targetProject = text(target.project);
  if (targetProject !== "") {
    return byKey.get(`${targetProject}:${target.id}`) || null;
  }
  const local = byKey.get(`${unit.project}:${target.id}`);
  if (local) {
    return local;
  }
  const candidates = byId.get(String(target.id));
  return candidates !== undefined && candidates.length === 1 ? candidates[0] : null;
}

// rank 0: moving now or free to start; rank n: n dependency steps behind the
// units that are moving now. Only unmet dependencies are known to the page.
function rankUnits(units) {
  const byKey = new Map();
  const byId = new Map();
  for (const unit of units) {
    byKey.set(unit.key, unit);
    const id = isObject(unit.item) ? unit.item.id : undefined;
    if (id !== undefined && id !== null) {
      const key = String(id);
      if (!byId.has(key)) {
        byId.set(key, []);
      }
      byId.get(key).push(unit);
    }
  }
  for (const unit of units) {
    for (const block of unit.blocked) {
      const target = isObject(block.item) ? block.item : null;
      if (block.kind === "dependency" && target) {
        const dependency = resolveDependency(unit, target, byKey, byId);
        unit.deps.push({ item: target, unit: dependency, text: text(block.text), until: text(block.until) });
        if (dependency && !dependency.dependents.includes(unit)) {
          dependency.dependents.push(unit);
        }
      } else {
        unit.pending.push(block);
      }
    }
  }
  const memo = new Map();
  const visiting = new Set();
  const visit = (unit) => {
    if (memo.has(unit)) {
      return memo.get(unit);
    }
    if (visiting.has(unit)) {
      return 0;
    }
    visiting.add(unit);
    let rank = 0;
    if (unit.stage === "queued" && unit.blocked.length > 0) {
      rank = 1;
      for (const dependency of unit.deps) {
        if (dependency.unit) {
          rank = Math.max(rank, 1 + visit(dependency.unit));
        }
      }
    }
    visiting.delete(unit);
    memo.set(unit, rank);
    return rank;
  };
  for (const unit of units) {
    unit.rank = visit(unit);
    unit.ready = unit.stage === "queued" && unit.blocked.length === 0;
  }
  for (const unit of units) {
    unit.unblocks = unit.dependents.filter((dependent) => dependent.stage !== "done").length;
  }
}

function countStages(entries) {
  const counts = {};
  for (const entry of entries) {
    const status = text(entry.status);
    const key = status === "Withdrawn" ? "withdrawn" : (text(entry.stage) || stageOf(status));
    counts[key] = (counts[key] || 0) + 1;
  }
  return counts;
}

function compareFinished(left, right) {
  const leftValid = Number.isFinite(left.at);
  const rightValid = Number.isFinite(right.at);
  if (leftValid !== rightValid) {
    return leftValid ? -1 : 1;
  }
  if (leftValid && left.at !== right.at) {
    return right.at - left.at;
  }
  const projectDelta = compareText(left.project, right.project);
  if (projectDelta !== 0) {
    return projectDelta;
  }
  return compareItemId(left.item, right.item);
}

function compareNeeds(left, right) {
  const leftValid = Number.isFinite(left.atMs);
  const rightValid = Number.isFinite(right.atMs);
  if (leftValid !== rightValid) {
    return leftValid ? -1 : 1;
  }
  if (leftValid && left.atMs !== right.atMs) {
    return left.atMs - right.atMs;
  }
  return 0;
}

function sessionStatusOrder(status) {
  const index = STAGES.findIndex((stage) => stage.statuses.includes(status));
  const rank = statusRank(status);
  return index === -1 ? STAGES.length * 10 + rank : index * 10 + rank;
}

function finiteTimeOrNull(value) {
  const parsed = cachedTime(value);
  return Number.isFinite(parsed) ? parsed : null;
}

function normSession(rawSession, matchesProject, now, units) {
  const owner = list(rawSession.owner_units).filter(matchesProject);
  const assignee = list(rawSession.assignee_units).filter(matchesProject);
  const waits = list(rawSession.waits).filter(matchesProject);
  const working = assignee.length ? assignee : owner;
  const statusTally = new Map();
  for (const entry of working) {
    const item = isObject(entry.item) ? entry.item : {};
    const status =
      typeof item.status === "string" && item.status !== "" ? item.status : "Unknown";
    statusTally.set(status, (statusTally.get(status) || 0) + 1);
  }
  const statusCounts = [...statusTally.entries()].sort(
    (left, right) => sessionStatusOrder(left[0]) - sessionStatusOrder(right[0]),
  );
  const name =
    typeof rawSession.name === "string" && rawSession.name !== "" ? rawSession.name : "unnamed";
  const oldestStatusAt = {};
  if (assignee.length > 0) {
    for (const unit of Array.isArray(units) ? units : []) {
      if (
        !isObject(unit) ||
        unit.role !== "assignee" ||
        unit.session !== name ||
        !OLDEST_STATUSES.has(unit.status) ||
        !Number.isFinite(unit.at)
      ) {
        continue;
      }
      if (
        !hasOwn(oldestStatusAt, unit.status) ||
        unit.at < oldestStatusAt[unit.status]
      ) {
        oldestStatusAt[unit.status] = unit.at;
      }
    }
  }
  const offlineSince = finiteTimeOrNull(rawSession.offline_since);
  const offline = offlineSince !== null;
  const reasons = [];
  if (rawSession.no_telemetry_received === true) {
    reasons.push(messageLabel("No telemetry received"));
  }
  if (waits.length) {
    reasons.push(countedLabel(waits.length, "{n} open wait", "{n} open waits"));
  }
  const bounced = [...owner, ...assignee].filter(
    (entry) => isObject(entry.item) && WARN_STATUSES.has(entry.item.status),
  ).length;
  if (bounced) {
    reasons.push(messageLabel("{n} returned or unboarded", { n: bounced }));
  }
  const unread = Math.max(0, Math.floor(finiteNumber(rawSession.unread)));
  const oldestUnreadAt = finiteTimeOrNull(rawSession.oldest_unread_at);
  const oldestUnofferedAt = finiteTimeOrNull(rawSession.oldest_unoffered_at);
  const unofferedOverdue =
    oldestUnofferedAt !== null &&
    Number.isFinite(now) &&
    now - oldestUnofferedAt > UNOFFERED_STALE_MS;
  if (unofferedOverdue) {
    reasons.push(messageLabel("Notifications not offered for over 10m"));
  }
  let lastQueried;
  if (hasOwn(rawSession, "last_queried_at")) {
    if (rawSession.last_queried_at === null) {
      lastQueried = null;
    } else {
      const parsed = cachedTime(rawSession.last_queried_at);
      lastQueried = Number.isFinite(parsed) ? parsed : undefined;
    }
  }
  const lastRecorded = cachedTime(rawSession.last_recorded);
  const registeredAt = cachedTime(rawSession.registered_at);
  const lastReceived = cachedTime(rawSession.last_received);
  let lastActivity = null;
  for (const [source, at] of [
    ["queried", lastQueried],
    ["telemetry", lastReceived],
    ["recorded", lastRecorded],
    ["registered", registeredAt],
  ]) {
    if (Number.isFinite(at) && (lastActivity === null || at > lastActivity.at)) {
      lastActivity = { at, source };
    }
  }
  const wake = WAKE_STATES.has(rawSession.wake) ? rawSession.wake : undefined;
  return {
    ...rawSession,
    name,
    owner: owner.length,
    assignee: assignee.length,
    owner_units: owner,
    assignee_units: assignee,
    statusCounts,
    oldestStatusAt,
    waits,
    lastRecorded,
    registeredAt,
    lastReceived,
    lastQueried,
    lastActivity,
    wake,
    unread,
    oldestUnreadAt,
    oldestUnofferedAt,
    unofferedOverdue,
    noTelemetry: rawSession.no_telemetry_received === true,
    offlineSince,
    lastCallAt: finiteTimeOrNull(rawSession.last_call_at),
    reasons: offline ? [] : reasons,
    flagged: !offline && reasons.length > 0,
  };
}

function compareAnomalyGroups(left, right) {
  const leftPriority = left.recipients.length === 0 || left.age === "stalled" ? 0 : 1;
  const rightPriority = right.recipients.length === 0 || right.age === "stalled" ? 0 : 1;
  if (leftPriority !== rightPriority) {
    return leftPriority - rightPriority;
  }
  const leftValid = Number.isFinite(left.oldest);
  const rightValid = Number.isFinite(right.oldest);
  if (leftValid !== rightValid) {
    return leftValid ? -1 : 1;
  }
  if (leftValid && left.oldest !== right.oldest) {
    return left.oldest - right.oldest;
  }
  return compareText(left.key, right.key);
}

function observeEntry(stateRoot, project) {
  if (hasOwn(stateRoot, project) && isObject(stateRoot[project])) {
    return stateRoot[project];
  }
  for (const key of Object.keys(stateRoot)) {
    if (sameProject(key, project) && isObject(stateRoot[key])) {
      return stateRoot[key];
    }
  }
  return {};
}

function buildTrainGroups(projects, selectedProject, observeState) {
  const requested = selectedProject !== "" ? [selectedProject] : projects;
  const stateRoot = isObject(observeState) ? observeState : {};
  return requested.map((project) => {
    const entry = observeEntry(stateRoot, project);
    const fleet = isObject(entry.fleet) ? entry.fleet : null;
    const report = isObject(entry.report) ? entry.report : null;
    const details = isObject(entry.details) ? entry.details : {};
    const detailErrors = isObject(entry.detailErrors) ? entry.detailErrors : {};
    const loading = isObject(entry.loading) ? entry.loading : {};
    const reportTargets = new Map();
    for (const targetReport of list(report && report.targets)) {
      const name = text(targetReport.target);
      if (name !== "" && !reportTargets.has(name)) {
        reportTargets.set(name, targetReport);
      }
    }
    const targets = list(fleet && fleet.targets).map((target) => {
      const base = fleetStatus(target);
      const name = text(target.target);
      const detail =
        hasOwn(details, name) && details[name] !== null && details[name] !== undefined
          ? details[name]
          : null;
      const detailError =
        hasOwn(detailErrors, name) && typeof detailErrors[name] === "string"
          ? detailErrors[name]
          : "";
      const busy = Number(target.open_segments) > 0 || Number(target.failed_segments) > 0;
      let lastLandedAt = "";
      const targetReport = reportTargets.get(name);
      if (targetReport !== undefined) {
        let lastLandedMs = -Infinity;
        for (const landing of list(targetReport.landed)) {
          const landedAt = text(landing.landed_at);
          const parsedAt = landedAt === "" ? Number.NaN : cachedTime(landedAt);
          if (!Number.isFinite(parsedAt) || parsedAt <= lastLandedMs) {
            continue;
          }
          lastLandedMs = parsedAt;
          lastLandedAt = landedAt;
        }
      }
      return {
        ...target,
        status: {
          key: base.key,
          label: base.label,
          tone: TRAIN_TONES[base.key] || "warn",
        },
        busy,
        detail,
        detailError,
        loading: loading[name] === true,
        lastLandedAt,
      };
    });
    const landings =
      report !== null && Array.isArray(report.targets) ? collectRecentLandings(report) : [];
    const landingsTotal =
      report !== null && Array.isArray(report.targets)
        ? report.targets.reduce((sum, targetReport) => {
            const landed =
              isObject(targetReport) && Array.isArray(targetReport.landed)
                ? targetReport.landed
                : [];
            return sum + landed.length;
          }, 0)
        : 0;
    return {
      project,
      targets,
      landings,
      landingsTotal,
      reportErrors: list(report && report.errors),
      fleetError: typeof entry.fleetError === "string" ? entry.fleetError : "",
      reportError: typeof entry.reportError === "string" ? entry.reportError : "",
      stale: entry.stale === true,
      unavailable: entry.unavailable === true,
      updatedAt: typeof entry.updatedAt === "string" ? entry.updatedAt : "",
    };
  });
}

function buildShelved(value) {
  if (!Array.isArray(value)) {
    return { shelved: [], shelvedAvailable: false };
  }
  const shelved = value.filter(isObject).map((change) => {
    const firstFailedAt =
      change.first_failed_at === null || change.first_failed_at === undefined
        ? ""
        : String(change.first_failed_at);
    const lastFailedAt =
      change.last_failed_at === null || change.last_failed_at === undefined
        ? ""
        : String(change.last_failed_at);
    return {
      source:
        change.source === null || change.source === undefined ? "" : String(change.source),
      sequence: finiteNumber(change.sequence),
      failures: finiteNumber(change.failures),
      lastError:
        change.last_error === null || change.last_error === undefined
          ? ""
          : String(change.last_error),
      firstFailedAt,
      lastFailedAt,
      firstFailedAtMs: cachedTime(firstFailedAt),
      lastFailedAtMs: cachedTime(lastFailedAt),
    };
  });
  shelved.sort(
    (left, right) =>
      compareText(left.source, right.source) || left.sequence - right.sequence,
  );
  return { shelved, shelvedAvailable: true };
}

function queuedWaitTitle(units) {
  const counts = new Map(QUEUED_WAIT_KINDS.map((kind) => [kind, 0]));
  for (const unit of units) {
    const kinds = new Set();
    for (const wait of list(unit.waits)) {
      if (isObject(wait.work_item)) {
        continue;
      }
      const kind = text(wait.kind);
      if (counts.has(kind)) {
        kinds.add(kind);
      }
    }
    for (const kind of kinds) {
      counts.set(kind, counts.get(kind) + 1);
    }
  }
  return QUEUED_WAIT_KINDS.filter((kind) => counts.get(kind) > 0).map((kind) => {
    const key = QUEUED_WAIT_TITLE_KEYS[kind];
    return { key, one: key, count: counts.get(kind), params: {} };
  });
}

// What deserves the supervisor's eyes, most urgent first. Blocked-by-dependency
// is ordinary plan order and is deliberately not in this list. There is one
// item per kind, however many projects and trains there are.
function buildAttention(model) {
  const items = [];
  const add = (tone, key, count, one, many, target) => {
    if (count > 0) {
      items.push({ tone, key, count, label: countedLabel(count, one, many), target });
    }
  };
  add(
    "critical",
    "needs",
    model.needs.length,
    "{n} decision needs you",
    "{n} decisions need you",
    { view: "now", anchor: "needs" },
  );

  const where = { view: "work", anchor: "trains" };
  const targets = model.trains.flatMap((group) =>
    group.targets.map((target) => ({ target, project: group.project })),
  );
  const name = (entry) =>
    model.ctx.single
      ? entry.target.target
      : `${String(entry.project).split("/").pop()} ${entry.target.target}`;
  const down = targets.filter((entry) => entry.target.status.tone === "critical");
  const paused = targets.filter((entry) => entry.target.status.key === "paused");
  const failing = targets.filter(
    (entry) =>
      Number(entry.target.failed_segments) > 0 && entry.target.status.tone !== "critical",
  );
  if (down.length === 1) {
    items.push({
      tone: "critical",
      key: "train-down",
      count: 1,
      label: messageLabel("Train {name}: {state}", {
        name: name(down[0]),
        state: messageLabel(down[0].target.status.label),
      }),
      target: where,
    });
  } else {
    add(
      "critical",
      "train-down",
      down.length,
      "{n} train broken or failed",
      "{n} trains broken or failed",
      where,
    );
  }
  if (paused.length === 1) {
    items.push({
      tone: "warn",
      key: "train-paused",
      count: 1,
      label: messageLabel("Train {name}: {state}", {
        name: name(paused[0]),
        state: messageLabel("Paused"),
      }),
      target: where,
    });
  } else {
    add("warn", "train-paused", paused.length, "{n} train paused", "{n} trains paused", where);
  }
  const failedSegments = failing.reduce(
    (sum, entry) => sum + finiteNumber(entry.target.failed_segments),
    0,
  );
  if (failing.length === 1) {
    items.push({
      tone: "warn",
      key: "train-failed",
      count: failedSegments,
      label: messageLabel("{n} failed on train {name}", {
        n: failedSegments,
        name: name(failing[0]),
      }),
      target: where,
    });
  } else if (failing.length > 1) {
    items.push({
      tone: "warn",
      key: "train-failed",
      count: failedSegments,
      label: messageLabel("{n} failed segments on {trains} trains", {
        n: failedSegments,
        trains: failing.length,
      }),
      target: where,
    });
  }

  const flight = { view: "now", anchor: "flight" };
  add(
    "warn",
    "returned",
    model.units.filter((unit) => unit.status === "Returned").length,
    "{n} unit returned",
    "{n} units returned",
    flight,
  );
  add(
    "warn",
    "unboarded",
    model.units.filter((unit) => unit.status === "Unboarded").length,
    "{n} unit unboarded",
    "{n} units unboarded",
    flight,
  );
  add(
    "warn",
    "long",
    model.units.filter((unit) => unit.long).length,
    "{n} unit running long",
    "{n} units running long",
    flight,
  );
  const queuedUnits = model.units.filter((unit) => unit.queued);
  if (queuedUnits.length > 0) {
    items.push({
      tone: "warn",
      key: "queued",
      count: queuedUnits.length,
      label: countedLabel(queuedUnits.length, "{n} unit queued", "{n} units queued"),
      target: { view: "now", anchor: "tasks" },
      title: queuedWaitTitle(queuedUnits),
    });
  }
  add(
    "warn",
    "telemetry",
    model.sessions.filter((session) => session.noTelemetry && session.offlineSince === null).length,
    "{n} session without telemetry",
    "{n} sessions without telemetry",
    { view: "now", anchor: "sessions" },
  );
  const audit = { view: "audit", anchor: "anomalies" };
  add(
    "warn",
    "unassigned",
    model.anomalies.filter((anomaly) => anomaly.recipients.length === 0).length,
    "{n} anomaly unassigned",
    "{n} anomalies unassigned",
    audit,
  );
  add(
    "warn",
    "stalled",
    model.anomalies.filter(
      (anomaly) => anomaly.recipients.length > 0 && anomaly.age === "stalled",
    ).length,
    "{n} anomaly open over a day",
    "{n} anomalies open over a day",
    audit,
  );
  add(
    "warn",
    "shelved",
    model.shelved.length,
    "{n} shelved notification change",
    "{n} shelved notification changes",
    audit,
  );
  return items;
}

function buildActivity(model) {
  const events = [];
  const insert = (event) => {
    let low = 0;
    let high = events.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (events[middle].at >= event.at) {
        low = middle + 1;
      } else {
        high = middle;
      }
    }
    if (low >= ACTIVITY_LIMIT) {
      return;
    }
    if (events.length < ACTIVITY_LIMIT) {
      events.push(event);
    }
    for (let index = events.length - 1; index > low; index -= 1) {
      events[index] = events[index - 1];
    }
    events[low] = event;
  };
  for (const unit of model.units) {
    if (unit.stage !== "done" && Number.isFinite(unit.at)) {
      insert({ at: unit.at, kind: "unit", unit });
    }
  }
  for (const entry of model.finished) {
    if (Number.isFinite(entry.at)) {
      insert({ at: entry.at, kind: "finished", entry });
    }
  }
  for (const decision of model.decisions) {
    if (decision.category !== "anomaly_dismissal" && Number.isFinite(decision.atMs)) {
      insert({ at: decision.atMs, kind: "decision", decision });
    }
  }
  for (const pending of model.needs) {
    if (Number.isFinite(pending.atMs)) {
      insert({ at: pending.atMs, kind: "needs", pending });
    }
  }
  for (const anomaly of model.anomalies) {
    if (Number.isFinite(anomaly.sinceMs)) {
      insert({ at: anomaly.sinceMs, kind: "anomaly", anomaly });
    }
  }
  return events;
}

export function buildModel(raw, selectedProject, observeState = {}, options = {}) {
  const root = isObject(raw) ? raw : {};
  const requestedProject =
    typeof selectedProject === "string" ? selectedProject.trim() : "";
  const now = resolveNow(root, options);
  const projects = strings(root.projects);
  const project =
    requestedProject === ""
      ? ""
      : projects.find((entry) => sameProject(entry, requestedProject)) || requestedProject;
  const single = project !== "" || projects.length <= 1;
  const matchesProject = (entry) => project === "" || sameProject(entry.project, project);
  const active = isObject(root.active) ? root.active : {};

  const tasks = list(active.tasks)
    .filter(matchesProject)
    .map((task) => {
      const taskProject = text(task.project);
      const taskItem = isObject(task.item) ? task.item : {};
      const ref = { project: taskProject, item: taskItem };
      const allRaw = list(task.all_units);
      const units = list(task.units).map((unit) => normUnit(unit, ref, now));
      const activeByKey = new Map();
      for (const unit of units) {
        if (isObject(unit.item) && unit.item.id !== undefined && unit.item.id !== null) {
          activeByKey.set(unit.key, unit);
        }
      }
      const all = allRaw.map((unit) => {
        const entry = isObject(unit) ? unit : {};
        const item = isObject(entry.item) ? entry.item : {};
        if (item.id !== undefined && item.id !== null) {
          const project = text(entry.project) || taskProject;
          const active = activeByKey.get(`${project}:${item.id}`);
          if (active !== undefined) {
            return active;
          }
        }
        return normUnit(unit, ref, now);
      });
      return {
        key: `task:${taskProject}:${taskItem.id}`,
        project: taskProject,
        item: taskItem,
        owner: task.owner || null,
        waits: list(task.waits),
        units,
        all,
        counts: countStages(all),
        total: Number.isFinite(task.total_units) ? task.total_units : all.length,
        landed: Number.isFinite(task.landed_units) ? task.landed_units : 0,
        stepsLeft: 0,
      };
    });
  const rootUnits = list(active.units)
    .filter(matchesProject)
    .map((unit) => normUnit(unit, null, now));
  const units = [...tasks.flatMap((task) => task.units), ...rootUnits];
  rankUnits(units);
  for (const task of tasks) {
    task.stepsLeft = task.units.reduce((max, unit) => Math.max(max, unit.rank), 0);
  }
  units.sort(compareUnits);

  const stageCounts = {};
  for (const unit of units) {
    stageCounts[unit.stage] = (stageCounts[unit.stage] || 0) + 1;
  }

  const finished = [];
  for (const entry of Array.isArray(root.finished) ? root.finished : []) {
    if (!isObject(entry) || !matchesProject(entry)) {
      continue;
    }
    const item = isObject(entry.item) ? entry.item : {};
    const entryProject = text(entry.project);
    const session =
      typeof entry.session === "string" && entry.session !== "" ? entry.session : null;
    finished.push({
      ...entry,
      key: `${entryProject}:${item.id}`,
      project: entryProject,
      item,
      at: cachedTime(entry.ended_at),
      task: isObject(entry.task) ? entry.task : null,
      session,
    });
  }
  let finishedSorted = true;
  for (let index = 1; index < finished.length; index += 1) {
    if (compareFinished(finished[index - 1], finished[index]) > 0) {
      finishedSorted = false;
      break;
    }
  }
  if (!finishedSorted) {
    finished.sort(compareFinished);
  }
  const finishedUnits = [];
  const landedCounts = { hour: 0, eightHours: 0, day: 0 };
  for (const entry of finished) {
    if (entry.item.kind !== "unit") {
      continue;
    }
    finishedUnits.push(entry);
    if (entry.item.status !== "Landed" || !Number.isFinite(entry.at) || entry.at > now) {
      continue;
    }
    const age = now - entry.at;
    if (age <= LANDED_DAY_MS) {
      landedCounts.day += 1;
    }
    if (age <= LANDED_EIGHT_HOURS_MS) {
      landedCounts.eightHours += 1;
    }
    if (age <= LANDED_HOUR_MS) {
      landedCounts.hour += 1;
    }
  }

  const needs = list(root.waiting)
    .filter(matchesProject)
    .map((entry) => ({ ...entry, atMs: cachedTime(entry.raised_at) }))
    .sort(compareNeeds);

  const sessions = list(root.sessions)
    .map((session, index) => ({ session: normSession(session, matchesProject, now, units), index }))
    .sort(
      (left, right) =>
        Number(left.session.offlineSince !== null) - Number(right.session.offlineSince !== null) ||
        Number(right.session.flagged) - Number(left.session.flagged) ||
        left.index - right.index,
    )
    .map((entry) => entry.session);

  const anomalySummary = isObject(root.anomaly_summary) ? root.anomaly_summary : null;
  const anomalyDetails = new Map();
  if (anomalySummary !== null) {
    for (const detail of list(anomalySummary.active_details)) {
      if (detail.id !== undefined && detail.id !== null) {
        anomalyDetails.set(String(detail.id), detail);
      }
    }
  }
  const anomalies = [];
  for (const anomaly of Array.isArray(root.anomalies) ? root.anomalies : []) {
    if (!isObject(anomaly) || !matchesProject(anomaly)) {
      continue;
    }
    const sinceMs = cachedTime(anomaly.since);
    const idKey = anomaly.id === undefined || anomaly.id === null ? "" : String(anomaly.id);
    anomalies.push({
      ...anomaly,
      recipients: strings(anomaly.recipients).slice().sort(),
      sinceMs,
      age: ageGrade(sinceMs, now),
      detail: anomalyDetails.has(idKey) ? anomalyDetails.get(idKey) : null,
    });
  }
  const groups = new Map();
  for (const anomaly of anomalies) {
    const kind = text(anomaly.kind);
    const key = `${text(anomaly.project)}|${kind}|${anomaly.recipients.join(",") || "unassigned"}`;
    if (!groups.has(key)) {
      groups.set(key, {
        key,
        project: text(anomaly.project),
        kind,
        recipients: anomaly.recipients.slice(),
        items: [],
        oldest: Infinity,
      });
    }
    const group = groups.get(key);
    group.items.push(anomaly);
    if (Number.isFinite(anomaly.sinceMs)) {
      group.oldest = Math.min(group.oldest, anomaly.sinceMs);
    }
  }
  const anomalyGroups = [...groups.values()];
  for (const group of anomalyGroups) {
    group.age = ageGrade(group.oldest, now);
  }
  anomalyGroups.sort(compareAnomalyGroups);

  const decisions = [];
  for (const decision of Array.isArray(root.decisions) ? root.decisions : []) {
    if (!isObject(decision) || !matchesProject(decision)) {
      continue;
    }
    const category = DECISION_CATEGORIES.has(decision.category)
      ? decision.category
      : decision.source === "user"
        ? "user"
        : "agent";
    decisions.push({ ...decision, category, atMs: cachedTime(decision.at) });
  }

  const stats = list(root.stats).filter(matchesProject);
  const trains = buildTrainGroups(projects, project, observeState);
  const { shelved, shelvedAvailable } = buildShelved(root.shelved_changes);

  const model = {
    now,
    projects,
    project,
    ctx: { single, now },
    stageCounts,
    units,
    tasks,
    rootUnits,
    finished,
    finishedUnits,
    landedCounts,
    needs,
    sessions,
    anomalies,
    anomalyGroups,
    anomalySummary,
    decisions,
    stats,
    trains,
    shelved,
    shelvedAvailable,
    attention: [],
    activity: [],
  };
  model.attention = buildAttention(model);
  model.activity = buildActivity(model);
  return model;
}
