// Lazily loads the shared trains observe client. A failed module fetch must
// leave the shell and other views usable and be retried on a later refresh.

const TRAINS_UNAVAILABLE = "Trains data unavailable.";
const PHASE_LABELS = {
  paused: "Paused",
  broken: "Broken",
  failed: "Failed",
  running: "Running",
  idle: "Idle",
  unknown: "Disconnected",
};
const RECENT_LANDINGS_LIMIT = 5;

let loaded = null;
let pending = null;
let failedAttempts = 0;

export const TRAINS_UNAVAILABLE_MESSAGE = TRAINS_UNAVAILABLE;

export function loadTrains() {
  if (loaded !== null) {
    return Promise.resolve(loaded);
  }
  if (pending !== null) {
    return pending;
  }
  const attempt = failedAttempts;
  failedAttempts += 1;
  const path = attempt === 0 ? "/trains.js" : `/trains.js?retry=${attempt}`;
  pending = import(path).then(
    (mod) => {
      loaded = mod;
      pending = null;
      return mod;
    },
    () => {
      pending = null;
      return null;
    },
  );
  return pending;
}

function valueText(value) {
  return value === undefined || value === null ? "" : String(value);
}

export function fleetStatus(entry) {
  if (loaded !== null && typeof loaded.fleetStatus === "function") {
    return loaded.fleetStatus(entry);
  }
  const source = entry && typeof entry === "object" ? entry : {};
  const phase = valueText(source.phase).toLowerCase();
  let key = "unknown";
  if (source.paused || phase === "paused") {
    key = "paused";
  } else if (source.broken || phase === "broken") {
    key = "broken";
  } else if (phase === "failed" || phase === "running" || phase === "idle") {
    key = phase;
  }
  return { key, label: PHASE_LABELS[key] || PHASE_LABELS.unknown };
}

export function trainViewStatus(view) {
  if (loaded !== null && typeof loaded.trainViewStatus === "function") {
    return loaded.trainViewStatus(view);
  }
  const source = view && typeof view === "object" ? view : {};
  const phase = valueText(source.phase).toLowerCase();
  let key = "unknown";
  if (source.paused !== null || phase === "paused") {
    key = "paused";
  } else if (source.breakage !== null || phase === "broken") {
    key = "broken";
  } else if (phase === "failed" || phase === "running" || phase === "idle") {
    key = phase;
  }
  return { key, label: PHASE_LABELS[key] || PHASE_LABELS.unknown };
}

export function formatTrainDuration(seconds) {
  if (loaded !== null && typeof loaded.formatTrainDuration === "function") {
    return loaded.formatTrainDuration(seconds);
  }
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

function landingTimestamp(value) {
  if (value === "") {
    return -Infinity;
  }
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : -Infinity;
}

export function collectRecentLandings(report) {
  if (loaded !== null && typeof loaded.collectRecentLandings === "function") {
    return loaded.collectRecentLandings(report);
  }
  const items = [];
  const targets = report && Array.isArray(report.targets) ? report.targets : [];
  for (const targetReport of targets) {
    const landed = targetReport && Array.isArray(targetReport.landed) ? targetReport.landed : [];
    for (const landing of landed) {
      items.push({
        target: targetReport.target,
        segment_id: landing.segment_id,
        tag: landing.tag,
        landed_at: landing.landed_at,
        duration_seconds: landing.duration_seconds,
      });
    }
  }
  items.sort((left, right) => landingTimestamp(right.landed_at) - landingTimestamp(left.landed_at));
  return items.slice(0, RECENT_LANDINGS_LIMIT);
}
