// Lazily loads the shared trains observe client. A failed module fetch must
// leave the shell and other views usable and be retried on a later refresh.

const TRAINS_UNAVAILABLE = "Trains data unavailable.";
const FALLBACK_STATUS = Object.freeze({ key: "unknown", label: "Disconnected" });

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

// Before the module loads these helpers are safe, neutral fallbacks; once it
// loads they delegate to trains.js so its logic remains the only copy.
export function fleetStatus(entry) {
  if (loaded !== null) {
    return loaded.fleetStatus(entry);
  }
  return { ...FALLBACK_STATUS };
}

export function trainViewStatus(view) {
  if (loaded !== null) {
    return loaded.trainViewStatus(view);
  }
  return { ...FALLBACK_STATUS };
}

export function formatTrainDuration(seconds) {
  if (loaded !== null) {
    return loaded.formatTrainDuration(seconds);
  }
  return "—";
}

export function collectRecentLandings(report) {
  if (loaded !== null) {
    return loaded.collectRecentLandings(report);
  }
  return [];
}
