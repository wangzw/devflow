// Reading a replay and turning it into what the page draws: GET /api/v1/replay
// with its event and session continuation pages, GET /api/v1/replay/telemetry,
// and the model both regions read. Every timestamp is parsed once, here.

import { t } from "/shared/i18n.js";
import { issueLabel } from "/shared/ui.js";
import { parseTime } from "/shared/time.js";

/** Path of the replay data interface. */
export const REPLAY_URL = "/api/v1/replay";

/** Path of the telemetry details interface. */
export const TELEMETRY_URL = "/api/v1/replay/telemetry";

/** Milliseconds one request may take, body included, before it counts as failed. */
export const REQUEST_TIMEOUT_MS = 20000;

/** Message keys of the four work phases a unit lane shows. */
export const PHASE_LABELS = Object.freeze({
  "in-progress": "Implementing",
  review: "Waiting for review",
  rework: "Rework",
  approved: "Approved, waiting to land",
});

/** Message keys of ledger events, by event name. */
export const EVENT_LABELS = Object.freeze({
  created: "Created",
  dispatched: "Dispatched",
  replanned: "Replanned",
  started: "In progress",
  submitted: "Submitted",
  returned: "Returned",
  approved: "Approved",
  boarded: "Boarded",
  unboarded: "Unboarded",
  landed: "Landed",
  completed: "Completed",
  withdrawn: "Withdrawn",
  reopened: "Reopened",
});

/** Message keys of the three end markers on a unit lane. */
export const MARKER_LABELS = Object.freeze({
  landed: "Landed",
  completed: "Completed",
  withdrawn: "Withdrawn",
});

/** Message keys of the three counts, by count category. */
export const COUNT_LABELS = Object.freeze({
  "in-progress": "In progress",
  review: "Waiting for review",
  approved: "Approved, waiting to land",
});

const SERVICE = "service";
const DAY_MS = 86400000;
const INVALID_ARGUMENT = "urn:devflow:invalid-argument";
const UNKNOWN_PROJECT = "urn:devflow:unknown-project";
const FIRST_PAGE_ARRAYS = [
  "projects", "items", "initial", "events", "waits", "pendings",
  "decisions", "anomalies", "gaps", "sessions", "drops",
];
const NOTE_FALLBACK_EVENTS = new Set(["returned", "unboarded", "withdrawn", "reopened"]);
const CATEGORY_ORDER = { event: 0, wait: 1, pending: 2, decision: 3, anomaly: 4 };
const PART_ORDER = { start: 0, end: 1, raise: 0, resolve: 1, raised: 0, dismissed: 1, cleared: 2 };
const COUNT_CATEGORY = {
  started: "in-progress",
  submitted: "review",
  approved: "approved",
  boarded: "approved",
  unboarded: "approved",
};
const TICK_EVENTS = new Set(["created", "dispatched", "replanned", "reopened", "boarded", "unboarded"]);
const BUSY_PERCENTILE = 0.95;
const LEVEL_EPSILON = 1e-9;
const FAILURE_STATUSES = new Set(["error", "failed", "failure", "cancelled", "canceled", "refused", "timeout"]);
const SUCCESS_STATUSES = new Set(["ok", "success", "succeeded", "completed"]);
const TOKEN_ATTRS = ["input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens"];

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function list(value) {
  return Array.isArray(value) ? value.filter(isObject) : [];
}

// The rendered HTML of a recorded text, or null when the interface sent none.
function html(value) {
  return typeof value === "string" ? value : null;
}

function text(value) {
  if (typeof value === "string") {
    return value;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? String(value) : "";
  }
  return value === null || value === undefined ? "" : String(value);
}

function amount(value) {
  const parsed = typeof value === "number"
    ? value
    : typeof value === "string" && value.trim() !== "" ? Number(value) : Number.NaN;
  return Number.isFinite(parsed) ? parsed : 0;
}

function optionalNumber(value) {
  if (value === null || value === undefined || value === "" || typeof value === "boolean") {
    return null;
  }
  const parsed = Number(value);
  return Number.isFinite(parsed) ? parsed : null;
}

function truth(value) {
  if (value === true || value === "true") {
    return true;
  }
  if (value === false || value === "false") {
    return false;
  }
  return null;
}

function compareIds(left, right) {
  const a = Number(left);
  const b = Number(right);
  if (Number.isFinite(a) && Number.isFinite(b)) {
    return a - b;
  }
  const x = text(left);
  const y = text(right);
  return x === y ? 0 : x < y ? -1 : 1;
}

// ---- time ------------------------------------------------------------------

// Nanoseconds below the millisecond: fraction digits four to nine of an
// RFC 3339 time whose seconds end at index 19. parseTime truncates to the
// millisecond, so the two parts together are the exact instant.
function subMillisecond(value) {
  if (typeof value !== "string" || value.charCodeAt(19) !== 46) {
    return 0;
  }
  let end = 20;
  while (end < value.length) {
    const code = value.charCodeAt(end);
    if (code < 48 || code > 57) {
      break;
    }
    end += 1;
  }
  if (end <= 23) {
    return 0;
  }
  return Number(value.slice(23, Math.min(end, 29)).padEnd(6, "0"));
}

function before(atA, nsA, atB, nsB) {
  return atA < atB || (atA === atB && nsA < nsB);
}

function zoneOffset(value) {
  const last = value.charCodeAt(value.length - 1);
  if (last === 90 || last === 122) {
    return 0;
  }
  let sign = "";
  let digits = "";
  if (value.charCodeAt(value.length - 3) === 58) {
    sign = value.charAt(value.length - 6);
    digits = value.slice(-5, -3) + value.slice(-2);
  } else {
    sign = value.charAt(value.length - 5);
    digits = value.slice(-4);
  }
  if (sign !== "+" && sign !== "-") {
    return null;
  }
  const minutes = Number(digits.slice(0, 2)) * 60 + Number(digits.slice(2, 4));
  if (!Number.isFinite(minutes)) {
    return null;
  }
  return sign === "-" ? -minutes : minutes;
}

function dayKeyOf(ms) {
  const date = new Date(ms);
  return `${String(date.getUTCFullYear()).padStart(4, "0")}-${String(date.getUTCMonth() + 1).padStart(2, "0")}-${String(date.getUTCDate()).padStart(2, "0")}`;
}

function dayMs(key) {
  const match = typeof key === "string" ? /^(\d{4})-(\d{2})-(\d{2})$/.exec(key) : null;
  if (!match) {
    return Number.NaN;
  }
  return Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
}

function nextDay(key) {
  const ms = dayMs(key);
  return Number.isFinite(ms) ? dayKeyOf(ms + DAY_MS) : "";
}

function dayDistance(a, b) {
  const x = dayMs(a);
  const y = dayMs(b);
  return Number.isFinite(x) && Number.isFinite(y) ? Math.round((x - y) / DAY_MS) : Infinity;
}

// Service days. Day keys in the response (days[], drops[]) are dates in the
// service's time zone, which the browser may not share; every timestamp the
// service writes carries the service's offset at that instant, so the
// timestamps are samples of the service's offset over time. A day starts with
// the offset in force at its midnight: the previous day's last sample when
// the offsets of two adjacent days differ (a daylight saving change during the
// day), otherwise the day's first sample; a day without samples takes the
// nearest sampled day's offset, the earlier one on a tie.
function createServiceClock() {
  const byDate = new Map();
  const byOffset = new Map();
  let dates = null;

  function add(value, ms) {
    if (typeof value !== "string" || value.length < 20 || !Number.isFinite(ms)) {
      return;
    }
    const offset = zoneOffset(value);
    if (offset === null) {
      return;
    }
    const local = Number(value.slice(11, 13)) * 3600 + Number(value.slice(14, 16)) * 60 +
      Number(value.slice(17, 19)) + (((ms % 1000) + 1000) % 1000) / 1000;
    const sample = { ms, offset, local };
    const date = value.slice(0, 10);
    const entry = byDate.get(date);
    if (!entry) {
      byDate.set(date, { first: sample, last: sample });
    } else {
      if (local < entry.first.local || (local === entry.first.local && ms < entry.first.ms)) {
        entry.first = sample;
      }
      if (local > entry.last.local || (local === entry.last.local && ms > entry.last.ms)) {
        entry.last = sample;
      }
    }
    let times = byOffset.get(offset);
    if (!times) {
      times = [];
      byOffset.set(offset, times);
    }
    times.push(ms);
    dates = null;
  }

  function sortedDates() {
    if (dates === null) {
      dates = Array.from(byDate.keys()).sort();
      for (const times of byOffset.values()) {
        times.sort((a, b) => a - b);
      }
    }
    return dates;
  }

  function offsetAtStart(key) {
    const known = sortedDates();
    const entry = byDate.get(key);
    if (entry) {
      let previous = "";
      for (const date of known) {
        if (date < key) {
          previous = date;
        }
      }
      if (previous !== "") {
        const last = byDate.get(previous).last;
        if (last.offset !== entry.first.offset && dayDistance(key, previous) <= 1) {
          return last.offset;
        }
      }
      return entry.first.offset;
    }
    let best = 0;
    let distance = Infinity;
    let earlier = false;
    for (const date of known) {
      const sampled = byDate.get(date);
      const isEarlier = date < key;
      const offset = isEarlier ? sampled.last.offset : sampled.first.offset;
      const gap = Math.abs(dayDistance(key, date));
      if (gap < distance || (gap === distance && isEarlier && !earlier)) {
        distance = gap;
        best = offset;
        earlier = isEarlier;
      }
    }
    return best;
  }

  function dayStart(key) {
    const ms = dayMs(key);
    return Number.isFinite(ms) ? ms - offsetAtStart(key) * 60000 : Number.NaN;
  }

  function dayEnd(key) {
    const next = nextDay(key);
    return next === "" ? Number.NaN : dayStart(next);
  }

  function nearest(times, ms) {
    let low = 0;
    let high = times.length;
    while (low < high) {
      const mid = (low + high) >> 1;
      if (times[mid] < ms) {
        low = mid + 1;
      } else {
        high = mid;
      }
    }
    let best = Infinity;
    if (low < times.length) {
      best = Math.abs(times[low] - ms);
    }
    if (low > 0) {
      best = Math.min(best, Math.abs(ms - times[low - 1]));
    }
    return best;
  }

  function dayOf(ms) {
    sortedDates();
    let best = "";
    let bestDistance = Infinity;
    for (const [offset, times] of byOffset) {
      const key = dayKeyOf(ms + offset * 60000);
      const start = dayStart(key);
      const end = dayEnd(key);
      if (!(ms >= start && ms < end)) {
        continue;
      }
      const distance = nearest(times, ms);
      if (distance < bestDistance) {
        bestDistance = distance;
        best = key;
      }
    }
    if (best !== "") {
      return best;
    }
    let offset = 0;
    let closest = Infinity;
    for (const [candidate, times] of byOffset) {
      const distance = nearest(times, ms);
      if (distance < closest) {
        closest = distance;
        offset = candidate;
      }
    }
    return dayKeyOf(ms + offset * 60000);
  }

  return { add, dayStart, dayEnd, dayOf };
}

// ---- reading the interfaces -----------------------------------------------

function cursorText(value) {
  return typeof value === "string" ? value : JSON.stringify(value);
}

function cursorKey(value) {
  if (isObject(value)) {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = value[key];
    }
    return `j:${JSON.stringify(sorted)}`;
  }
  return `s:${text(value)}`;
}

function hasCursor(value) {
  return value !== null && value !== undefined && value !== "";
}

function validCursor(value) {
  return value === null || value === undefined || typeof value === "string" || isObject(value);
}

function validSessionCursor(value) {
  return value === null || value === undefined || typeof value === "string";
}

function replayURL(query, extra) {
  const params = new URLSearchParams();
  for (const key of ["project", "from", "to"]) {
    if (query[key] !== "") {
      params.set(key, query[key]);
    }
  }
  if (extra) {
    for (const [key, value] of Object.entries(extra)) {
      params.set(key, cursorText(value));
    }
  }
  const search = params.toString();
  return search === "" ? REPLAY_URL : `${REPLAY_URL}?${search}`;
}

async function requestJSON(fetcher, url, signal, timeoutMs) {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal) {
    if (signal.aborted) {
      return { networkError: true };
    }
    signal.addEventListener("abort", abort, { once: true });
  }
  const timer = setTimeout(abort, timeoutMs);
  try {
    let response;
    try {
      response = await fetcher(url, { method: "GET", cache: "no-store", signal: controller.signal });
    } catch {
      return { networkError: true };
    }
    if (!response || typeof response !== "object") {
      return { networkError: true };
    }
    let body = null;
    let json = false;
    try {
      body = await response.json();
      json = true;
    } catch {
      if (controller.signal.aborted) {
        return { networkError: true };
      }
    }
    return { ok: Boolean(response.ok), status: Number(response.status) || 0, body, json };
  } finally {
    clearTimeout(timer);
    if (signal) {
      signal.removeEventListener("abort", abort);
    }
  }
}

function bodyText(body, key) {
  return isObject(body) && typeof body[key] === "string" ? body[key] : "";
}

function bodyProjects(body) {
  return isObject(body) && Array.isArray(body.projects)
    ? body.projects.filter((name) => typeof name === "string" && name !== "")
    : null;
}

function failure(state, detail, projects) {
  return { ok: false, state, detail, projects };
}

function classify(result) {
  if (result.networkError) {
    return failure("error", "", []);
  }
  const listed = bodyProjects(result.body);
  const projects = listed || [];
  const detail = bodyText(result.body, "detail");
  if (result.ok) {
    return failure("error", detail, projects);
  }
  const type = bodyText(result.body, "type");
  const none = listed !== null && listed.length === 0;
  if (type === INVALID_ARGUMENT) {
    return failure("invalid", detail, projects);
  }
  if (type === UNKNOWN_PROJECT) {
    return failure(none ? "no-projects" : "unknown-project", detail, projects);
  }
  return failure("error", detail, projects);
}

function validFirstPage(body) {
  if (!isObject(body)) {
    return false;
  }
  for (const key of FIRST_PAGE_ARRAYS) {
    if (!Array.isArray(body[key])) {
      return false;
    }
  }
  for (const key of ["now", "from", "to", "raw_since"]) {
    if (!Number.isFinite(parseTime(body[key]))) {
      return false;
    }
  }
  if (typeof body.bucket_seconds !== "number" || !Number.isFinite(body.bucket_seconds)) {
    return false;
  }
  if (!validCursor(body.next) || !validSessionCursor(body.sessions_next)) {
    return false;
  }
  if (!body.items.every((item) => isObject(item) && item.id !== undefined && item.id !== null)) {
    return false;
  }
  if (!body.events.every(isObject)) {
    return false;
  }
  return body.sessions.every((session) => isObject(session) && typeof session.session === "string");
}

function sameRange(body, from, to) {
  return isObject(body) && parseTime(body.from) === from && parseTime(body.to) === to;
}

const UNUSABLE = Object.freeze({ ok: false, detail: "" });

// Resolves to {ok: true} once every page was read, or to {ok: false, detail},
// detail being the service's explanation of a refused page or empty.
async function follow(fetcher, query, first, field, cursorField, afterParam, valid, items, signal, timeoutMs) {
  const from = parseTime(first.from);
  const to = parseTime(first.to);
  const seen = new Set();
  let cursor = first[cursorField];
  while (hasCursor(cursor)) {
    const key = cursorKey(cursor);
    if (seen.has(key)) {
      return UNUSABLE;
    }
    seen.add(key);
    const result = await requestJSON(fetcher, replayURL(query, { [afterParam]: cursor }), signal, timeoutMs);
    if (!result.networkError && !result.ok) {
      return { ok: false, detail: bodyText(result.body, "detail") };
    }
    if (result.networkError || !result.json || !sameRange(result.body, from, to)) {
      return UNUSABLE;
    }
    const page = result.body;
    if (!Array.isArray(page[field]) || !valid(page[cursorField]) || !page[field].every(isObject)) {
      return UNUSABLE;
    }
    if (page[field].length === 0 && hasCursor(page[cursorField])) {
      return UNUSABLE;
    }
    if (field === "sessions" && !page.sessions.every((session) => typeof session.session === "string")) {
      return UNUSABLE;
    }
    for (const entry of page[field]) {
      items.push(entry);
    }
    cursor = page[cursorField];
  }
  return { ok: true };
}

/**
 * Reads one replay: the first page of GET /api/v1/replay for query
 * ({project, from, to}, empty strings omitted), then the event pages its next
 * cursor leads to and the session pages its sessions_next cursor leads to.
 * Continuation requests repeat the first page's from and to. Resolves to
 * {ok: true, raw} with every page merged into raw and both cursors null, or to
 * {ok: false, state, detail, projects}: state is "no-project" (no project
 * given, the service answered with the registered projects only), "no-projects"
 * (none registered), "unknown-project", "invalid" (the
 * range was refused; detail is the service's text) or "error" (the service
 * could not be reached, timed out, refused a page, detail then being its
 * explanation when it gave one, or answered with something unusable).
 * options.fetch replaces the global fetch, options.signal aborts the reading,
 * and options.timeoutMs bounds each request (REQUEST_TIMEOUT_MS by default).
 * Every request is a GET with cache "no-store". It never rejects.
 */
export async function loadReplay(query, options = {}) {
  const opts = isObject(options) ? options : {};
  const fetcher = typeof opts.fetch === "function" ? opts.fetch : (url, init) => globalThis.fetch(url, init);
  const timeoutMs = Number.isFinite(opts.timeoutMs) ? opts.timeoutMs : REQUEST_TIMEOUT_MS;
  const source = isObject(query) ? query : {};
  const base = { project: text(source.project), from: text(source.from), to: text(source.to) };
  const first = await requestJSON(fetcher, replayURL(base), opts.signal, timeoutMs);
  if (first.networkError || !first.ok || !first.json) {
    return classify(first);
  }
  const body = first.body;
  if (base.project === "") {
    const listed = bodyProjects(body);
    if (listed !== null) {
      return failure(listed.length === 0 ? "no-projects" : "no-project", "", listed);
    }
  }
  if (!validFirstPage(body)) {
    return failure("error", bodyText(body, "detail"), bodyProjects(body) || []);
  }
  const projects = bodyProjects(body);
  const range = { project: base.project, from: text(body.from), to: text(body.to) };
  const events = body.events.slice();
  const sessions = body.sessions.slice();
  const eventsDone = await follow(fetcher, range, body, "events", "next", "after", validCursor, events, opts.signal, timeoutMs);
  if (!eventsDone.ok) {
    return failure("error", eventsDone.detail, projects);
  }
  const sessionsDone = await follow(
    fetcher, range, body, "sessions", "sessions_next", "sessions_after", validSessionCursor, sessions, opts.signal, timeoutMs,
  );
  if (!sessionsDone.ok) {
    return failure("error", sessionsDone.detail, projects);
  }
  return { ok: true, raw: { ...body, projects, events, next: null, sessions, sessions_next: null } };
}

/**
 * Reads one page of GET /api/v1/replay/telemetry for query ({session, from,
 * to}), continuing after the cursor after when it is given (an object cursor
 * is sent as JSON). Resolves to {ok: true, records, next}, records being
 * describeRecord results in the service's order and next the cursor of the
 * following page or null, or to {ok: false, detail}, detail being the
 * service's text or empty. options.fetch, options.signal and options.timeoutMs
 * work as for loadReplay. It never rejects.
 */
export async function fetchTelemetry(query, after, options = {}) {
  const opts = isObject(options) ? options : {};
  const fetcher = typeof opts.fetch === "function" ? opts.fetch : (url, init) => globalThis.fetch(url, init);
  const timeoutMs = Number.isFinite(opts.timeoutMs) ? opts.timeoutMs : REQUEST_TIMEOUT_MS;
  const source = isObject(query) ? query : {};
  const params = new URLSearchParams();
  for (const key of ["session", "from", "to"]) {
    const value = text(source[key]);
    if (value !== "") {
      params.set(key, value);
    }
  }
  if (hasCursor(after)) {
    params.set("after", cursorText(after));
  }
  const search = params.toString();
  const result = await requestJSON(fetcher, search === "" ? TELEMETRY_URL : `${TELEMETRY_URL}?${search}`, opts.signal, timeoutMs);
  if (result.networkError) {
    return { ok: false, detail: "" };
  }
  if (!result.ok || !result.json) {
    return { ok: false, detail: bodyText(result.body, "detail") };
  }
  const body = result.body;
  if (!isObject(body) || !Array.isArray(body.records) || !body.records.every(isObject) || !validCursor(body.next)) {
    return { ok: false, detail: "" };
  }
  const next = hasCursor(body.next) ? body.next : null;
  if (body.records.length === 0 && next !== null) {
    return { ok: false, detail: "" };
  }
  return { ok: true, records: body.records.map(describeRecord), next };
}

// ---- telemetry records -------------------------------------------------------

function attrNumber(attrs, key) {
  return optionalNumber(attrs[key]);
}

function modelTokens(attrs) {
  const present = TOKEN_ATTRS.some((key) => attrNumber(attrs, key) !== null);
  const input = attrNumber(attrs, "input_tokens") ?? 0;
  const output = attrNumber(attrs, "output_tokens") ?? 0;
  const cacheRead = attrNumber(attrs, "cache_read_tokens") ?? 0;
  const cacheCreation = attrNumber(attrs, "cache_creation_tokens") ?? 0;
  if (present) {
    return { present, input, output, cacheRead, cacheCreation, total: input + output + cacheRead + cacheCreation };
  }
  return { present, input: 0, output: 0, cacheRead: 0, cacheCreation: 0, total: attrNumber(attrs, "tokens") ?? 0 };
}

/**
 * Normalizes one telemetry record ({id, name, at, attrs}) for the details
 * list. type is "model" for api_request and api_error and "tool" for
 * tool_result; at is milliseconds (NaN when unreadable) and ns the
 * nanoseconds below them. A model request carries its model, tokens
 * ({present, input, output, cacheRead, cacheCreation, total}; total falls back
 * to attrs.tokens when no class is recorded), statusCode, requestStatus, error,
 * attempt and requestId. A tool call carries tool, success (true, false or
 * null when unknown; attrs.success, then attrs.ok, as booleans or the strings
 * "true" and "false") and errorType. failed is true for api_error, a model
 * request with an error, a failing request status or a false success flag,
 * and a tool call whose success is false or, when unknown, that has an error
 * type or error. durationMs is null when not recorded; attrs is the record's
 * own.
 */
export function describeRecord(record) {
  const source = isObject(record) ? record : {};
  const attrs = isObject(source.attrs) ? source.attrs : {};
  const name = text(source.name);
  const at = parseTime(source.at);
  const base = {
    id: source.id,
    name,
    at,
    ns: subMillisecond(source.at),
    durationMs: attrNumber(attrs, "duration_ms"),
    attrs,
  };
  if (name === "tool_result") {
    let success = truth(attrs.success);
    if (success === null) {
      success = truth(attrs.ok);
    }
    const errorType = text(attrs.error_type);
    const error = text(attrs.error);
    const failed = success === false || (success === null && (errorType !== "" || error !== ""));
    return { ...base, type: "tool", tool: text(attrs.tool_name) || text(attrs.tool), success, errorType, error, failed };
  }
  const requestStatus = text(attrs.request_status);
  const error = text(attrs.error);
  let failed = name === "api_error";
  const flag = truth(attrs.success) ?? truth(attrs.ok);
  if (flag !== null) {
    failed = !flag;
  }
  const lower = requestStatus.toLowerCase();
  if (FAILURE_STATUSES.has(lower)) {
    failed = true;
  } else if (name !== "api_error" && SUCCESS_STATUSES.has(lower)) {
    failed = false;
  }
  if (name === "api_error" || error !== "") {
    failed = true;
  }
  return {
    ...base,
    type: "model",
    model: text(attrs.model),
    tokens: modelTokens(attrs),
    statusCode: attrNumber(attrs, "status_code"),
    requestStatus,
    error,
    attempt: attrNumber(attrs, "attempt"),
    requestId: text(attrs.request_id),
    failed,
  };
}

/**
 * The rows of the telemetry details for records (describeRecord results, all
 * read so far), in their order: each record with index (its position in
 * records) and errors (the api_error records paired with it, in order),
 * except an api_error paired with an api_request. An api_error is paired with
 * the first api_request among records that carries its request_id, and that
 * request is failed whatever its own status says; an api_error without such a
 * request is a row of its own, a failed model request.
 */
export function pairTelemetry(records) {
  const source = Array.isArray(records) ? records : [];
  const requests = new Map();
  for (const record of source) {
    if (isObject(record) && record.name === "api_request" && record.requestId && !requests.has(record.requestId)) {
      requests.set(record.requestId, record);
    }
  }
  const paired = new Map();
  const isPaired = (record) => record.name === "api_error" && Boolean(record.requestId) && requests.has(record.requestId);
  for (const record of source) {
    if (isObject(record) && isPaired(record)) {
      const request = requests.get(record.requestId);
      const errors = paired.get(request) || [];
      errors.push(record);
      paired.set(request, errors);
    }
  }
  const rows = [];
  source.forEach((record, index) => {
    if (!isObject(record) || isPaired(record)) {
      return;
    }
    const errors = paired.get(record) || [];
    rows.push({ ...record, index, errors, failed: Boolean(record.failed) || errors.length > 0 });
  });
  return rows;
}

/**
 * Totals of describeRecord results, counted on their pairTelemetry rows:
 * models (api_request rows, failed and cancelled requests included, and
 * api_error rows without their request) and modelFailures (those of them that
 * failed), tools and toolFailures (tool_result records and the failed ones),
 * tokens (sum of the model rows' tokens.total) and byTool, one {tool, count,
 * failed, durationMs} per tool name, most calls first and then by name.
 */
export function summarizeTelemetry(records) {
  const summary = { models: 0, modelFailures: 0, tools: 0, toolFailures: 0, tokens: 0, byTool: [] };
  const tools = new Map();
  for (const record of pairTelemetry(records)) {
    if (record.type === "model" && (record.name === "api_request" || record.name === "api_error")) {
      summary.models += 1;
      summary.modelFailures += record.failed ? 1 : 0;
      summary.tokens += record.tokens ? record.tokens.total : 0;
    } else if (record.type === "tool") {
      summary.tools += 1;
      summary.toolFailures += record.failed ? 1 : 0;
      const entry = tools.get(record.tool) || { tool: record.tool, count: 0, failed: 0, durationMs: 0 };
      entry.count += 1;
      entry.failed += record.failed ? 1 : 0;
      entry.durationMs += record.durationMs || 0;
      tools.set(record.tool, entry);
    }
  }
  summary.byTool = Array.from(tools.values()).sort((a, b) => b.count - a.count || (a.tool < b.tool ? -1 : a.tool > b.tool ? 1 : 0));
  return summary;
}

// ---- unit traces ---------------------------------------------------------------

function initialState(entry) {
  const status = entry ? text(entry.status) : "";
  const rework = Boolean(entry && entry.rework);
  if (status === "started") {
    return { status, phase: rework ? "rework" : "in-progress", sent: rework, dispatched: true };
  }
  if (status === "returned") {
    return { status, phase: "rework", sent: rework, dispatched: true };
  }
  if (status === "submitted") {
    return { status, phase: "review", sent: true, dispatched: true };
  }
  if (status === "approved" || status === "boarded" || status === "unboarded") {
    return { status, phase: "approved", sent: true, dispatched: true };
  }
  return { status, phase: null, sent: false, dispatched: status === "dispatched" };
}

// Replays one unit's events from its state at from: "sent" remembers a
// submission or approval since the last creation or reopening, which makes
// the next start rework even without a return.
function buildTrace(item, initialEntry, events, work, from, to) {
  const start = initialState(initialEntry);
  let state = start;
  let active = start.phase;
  let opened = active === null ? null : from;
  const phases = [];
  const markers = [];
  const ticks = [];
  const steps = [];
  const close = (at) => {
    if (active !== null && opened !== null && at > opened) {
      phases.push({ phase: active, start: opened, end: Math.min(at, to) });
    }
    opened = null;
  };
  let seen = 0;
  for (const event of events) {
    const at = event.at;
    if (!Number.isFinite(at) || at < from || at > to) {
      continue;
    }
    seen += 1;
    const name = event.event;
    if (TICK_EVENTS.has(name)) {
      ticks.push({ at, event: name, id: event.id });
    }
    let changed = true;
    let next = { ...state, status: name };
    let phase = active;
    if (name === "created" || name === "reopened") {
      next = { status: name, sent: false, dispatched: false };
      phase = null;
    } else if (name === "dispatched") {
      changed = !state.dispatched;
      next = changed ? { ...state, status: name, dispatched: true } : { ...state, dispatched: true };
      if (changed) {
        phase = null;
      }
    } else if (name === "started") {
      phase = state.sent ? "rework" : "in-progress";
    } else if (name === "submitted") {
      next.sent = true;
      phase = "review";
    } else if (name === "returned") {
      phase = "rework";
    } else if (name === "approved") {
      next.sent = true;
      phase = "approved";
    } else if (name === "boarded" || name === "unboarded") {
      phase = "approved";
    } else if (name === "landed" || name === "completed" || name === "withdrawn") {
      phase = null;
      markers.push({ marker: name, at, id: event.id });
    } else {
      continue;
    }
    if (phase !== active) {
      close(at);
      active = phase;
      if (active !== null) {
        opened = at;
      }
    }
    state = next;
    if (changed) {
      steps.push({ at, category: COUNT_CATEGORY[next.status] || null, status: next.status });
    }
  }
  if (active !== null && opened !== null && to > opened) {
    phases.push({ phase: active, start: opened, end: to });
  }
  let firstAt = Infinity;
  for (const phase of phases) {
    firstAt = Math.min(firstAt, phase.start);
  }
  for (const marker of markers) {
    firstAt = Math.min(firstAt, marker.at);
  }
  for (const tick of ticks) {
    firstAt = Math.min(firstAt, tick.at);
  }
  return {
    key: String(item.id),
    item,
    phases,
    markers,
    ticks,
    work,
    steps,
    initialStatus: start.status,
    initialPhase: start.phase,
    initialCategory: COUNT_CATEGORY[start.status] || null,
    firstAt: Number.isFinite(firstAt) ? firstAt : from,
    hasPhase: phases.length > 0 || markers.length > 0,
    active: seen > 0 || work.length > 0,
  };
}

function buildUnits(items, initial, events, from, to) {
  const byUnit = new Map();
  const touch = (item) => {
    if (!isObject(item) || item.kind !== "unit" || item.id === undefined || item.id === null) {
      return null;
    }
    const key = String(item.id);
    let unit = byUnit.get(key);
    if (!unit) {
      unit = { item: items.get(key) || item, initial: null, events: [], work: [] };
      byUnit.set(key, unit);
    }
    return unit;
  };
  for (const entry of initial) {
    const unit = touch(entry.item);
    if (unit && unit.initial === null) {
      unit.initial = entry;
    }
  }
  for (const event of events) {
    const item = event.item;
    if (!item) {
      continue;
    }
    if (item.kind === "unit") {
      touch(item).events.push(event);
    } else if (item.kind === "work-item" && event.event === "completed" && Number.isFinite(event.at) && event.at >= from && event.at <= to) {
      const known = items.get(String(item.id));
      const parent = known && isObject(known.parent) && known.parent.kind === "unit"
        ? touch(items.get(String(known.parent.id)) || known.parent)
        : null;
      if (parent) {
        parent.work.push({ at: event.at, title: text(item.title), item: known || item, id: event.id });
      }
    }
  }
  const traces = [];
  for (const unit of byUnit.values()) {
    traces.push(buildTrace(unit.item, unit.initial, unit.events, unit.work, from, to));
  }
  traces.sort((a, b) => a.firstAt - b.firstAt || compareIds(a.item.id, b.item.id));
  return traces;
}

/**
 * Returns the work phase of unit (a model trace) at time: "in-progress",
 * "review", "rework", "approved", or null outside every phase. A phase covers
 * [start, end).
 */
export function phaseAt(unit, time) {
  for (const phase of unit.phases) {
    if (time >= phase.start && time < phase.end) {
      return phase.phase;
    }
  }
  return null;
}

/**
 * Returns the last end marker ({marker, at, id}) of unit at or before time, or
 * null when none is.
 */
export function markerBefore(unit, time) {
  let last = null;
  for (const marker of unit.markers) {
    if (marker.at <= time) {
      last = marker;
    }
  }
  return last;
}

/**
 * Counts the units in each count category at time: {"in-progress", review,
 * approved}. A unit starts in the category of its state at from and moves at
 * every step at or before time; returned units count nowhere.
 */
export function countsAt(model, time) {
  const counts = { "in-progress": 0, review: 0, approved: 0 };
  for (const unit of model.traces) {
    let category = unit.initialCategory;
    for (const step of unit.steps) {
      if (step.at > time) {
        break;
      }
      category = step.category;
    }
    if (category) {
      counts[category] += 1;
    }
  }
  return counts;
}

// ---- the log ---------------------------------------------------------------------

/**
 * Describes a wait record ({kind, waited_session, waited_item}) in the
 * current interface language: who or what it waits for. Recorded names and
 * titles stay as recorded.
 */
export function waitPhrase(wait, ctx) {
  const source = isObject(wait) ? wait : {};
  const kind = text(source.kind);
  if (kind === "answer") {
    return t("Waiting for an answer from {session}", { session: text(source.waited_session) || t("no session") });
  }
  if (kind === "load") {
    return t("Waiting for machine load");
  }
  if (kind === "conflict") {
    return t("Waiting because of a conflict with {item}", { item: isObject(source.waited_item) ? issueLabel(source.waited_item, ctx) : t("an item") });
  }
  if (kind === "external") {
    return t("Waiting for an external condition");
  }
  return t("Waiting ({kind})", { kind: kind || t("unknown kind") });
}

function sessionsOf(name) {
  const value = text(name);
  return value === "" || value === SERVICE ? { who: SERVICE, sessions: [] } : { who: value, sessions: [value] };
}

function recipientsOf(names) {
  const seen = [];
  for (const name of names) {
    const value = text(name);
    if (value !== "" && !seen.includes(value)) {
      seen.push(value);
    }
  }
  return { who: seen.join(", "), recipients: seen, sessions: seen.filter((name) => name !== SERVICE) };
}

function hasDecisionRef(value) {
  return value !== null && value !== undefined && value !== "" && Number(value) !== 0;
}

function normalizeDecision(raw, clock) {
  const at = parseTime(raw.at);
  clock.add(raw.at, at);
  const corrections = list(raw.corrections).map((correction) => {
    const when = parseTime(correction.at);
    clock.add(correction.at, when);
    return {
      at: when,
      by: text(correction.by),
      why: text(correction.why),
      whyHtml: html(correction.why_html),
      before: isObject(correction.before) ? correction.before : {},
    };
  });
  corrections.sort((a, b) => a.at - b.at);
  return {
    id: raw.id,
    source: text(raw.source),
    user: raw.source === "user",
    question: text(raw.question),
    questionHtml: html(raw.question_html),
    options: Array.isArray(raw.options) ? raw.options.map(text) : [],
    choice: text(raw.choice),
    choiceHtml: html(raw.choice_html),
    reason: text(raw.reason),
    reasonHtml: html(raw.reason_html),
    undo: text(raw.undo),
    by: text(raw.by),
    at,
    ns: subMillisecond(raw.at),
    item: isObject(raw.item) ? raw.item : null,
    corrections,
  };
}

function normalizeAnomaly(raw, clock) {
  const stamp = (value) => {
    const ms = parseTime(value);
    clock.add(value, ms);
    return { ms, ns: subMillisecond(value) };
  };
  return {
    id: raw.id,
    kind: text(raw.kind),
    item: isObject(raw.item) ? raw.item : null,
    text: text(raw.text),
    recipients: Array.isArray(raw.recipients) ? raw.recipients.map(text).filter(Boolean) : [],
    raised: stamp(raw.raised_at),
    dismissed: stamp(raw.dismissed_at),
    cleared: stamp(raw.cleared_at),
    dismissReason: text(raw.dismiss_reason),
    dismissReasonHtml: html(raw.dismiss_reason_html),
    dismissDecision: hasDecisionRef(raw.dismiss_decision) ? raw.dismiss_decision : null,
  };
}

function compareEntries(a, b) {
  return a.at - b.at || a.ns - b.ns ||
    CATEGORY_ORDER[a.kind] - CATEGORY_ORDER[b.kind] ||
    compareIds(a.id, b.id) ||
    (PART_ORDER[a.part] || 0) - (PART_ORDER[b.part] || 0);
}

function buildEntries(data, range) {
  const out = [];
  const push = (entry) => {
    if (Number.isFinite(entry.at) && !before(entry.at, entry.ns, range.from, range.fromNs) && before(entry.at, entry.ns, range.to, range.toNs)) {
      entry.key = `${entry.kind}:${entry.part}:${text(entry.id)}`;
      out.push(entry);
    }
  };

  for (const event of data.events) {
    push({
      kind: "event",
      part: "",
      id: event.id,
      at: event.at,
      ns: event.ns,
      ...sessionsOf(event.by),
      item: event.item,
      event: event.event,
      reason: event.reason,
      reasonHtml: event.reasonHtml,
      note: event.note,
      noteHtml: event.noteHtml,
      commit: event.commit,
      causes: event.causes,
      backfilled: event.backfilled,
      correctedAt: event.correctedAt,
    });
  }

  for (const wait of data.waits) {
    const shared = { kind: "wait", id: wait.id, item: wait.item, wait: wait.raw, reason: wait.reason, reasonHtml: wait.reasonHtml };
    push({ ...shared, part: "start", at: wait.start, ns: wait.startNs, ...sessionsOf(wait.startedBy) });
    push({ ...shared, part: "end", at: wait.end, ns: wait.endNs, ...sessionsOf(wait.endedBy !== "" && wait.endedBy !== SERVICE ? wait.endedBy : wait.startedBy) });
  }

  for (const pending of data.pendings) {
    const shared = { kind: "pending", id: pending.id, item: pending.item, pending: pending.raw };
    push({ ...shared, part: "raise", at: pending.raised, ns: pending.raisedNs, ...sessionsOf(pending.by), text: pending.question, textHtml: pending.questionHtml });
    push({ ...shared, part: "resolve", at: pending.resolved, ns: pending.resolvedNs, ...sessionsOf(pending.resolvedBy), text: pending.resolution, textHtml: pending.resolutionHtml });
  }

  for (const decision of data.decisions) {
    if (data.dismissDecisions.has(String(decision.id))) {
      continue;
    }
    push({
      kind: "decision",
      part: "",
      id: decision.id,
      at: decision.at,
      ns: decision.ns,
      ...sessionsOf(decision.by),
      item: decision.item,
      user: decision.user,
      decision,
    });
  }

  // Raised (and cleared) anomalies in the range of one second and one set of
  // recipients, in whatever order each lists them, are one entry: one
  // reconcile round raises many at once.
  const fold = (part) => {
    const groups = new Map();
    for (const anomaly of data.anomalies) {
      const stamp = anomaly[part];
      if (!Number.isFinite(stamp.ms) || before(stamp.ms, stamp.ns, range.from, range.fromNs) || !before(stamp.ms, stamp.ns, range.to, range.toNs)) {
        continue;
      }
      const who = recipientsOf(anomaly.recipients);
      const key = `${Math.floor(stamp.ms / 1000)}|${JSON.stringify(who.recipients.slice().sort())}`;
      let group = groups.get(key);
      if (!group) {
        group = { at: stamp.ms, ns: stamp.ns, who, members: [] };
        groups.set(key, group);
      } else if (before(stamp.ms, stamp.ns, group.at, group.ns)) {
        group.at = stamp.ms;
        group.ns = stamp.ns;
      }
      group.members.push(anomaly);
    }
    for (const group of groups.values()) {
      group.members.sort((a, b) => compareIds(a.id, b.id));
      push({
        kind: "anomaly",
        part,
        id: group.members[0].id,
        at: group.at,
        ns: group.ns,
        ...group.who,
        item: null,
        anomalies: group.members,
        reason: "",
        reasonHtml: null,
        decision: null,
      });
    }
  };
  fold("raised");
  fold("cleared");

  // Anomalies dismissed by one decision are one entry; the decision itself is
  // not listed.
  const dismissed = new Map();
  for (const anomaly of data.anomalies) {
    if (!Number.isFinite(anomaly.dismissed.ms)) {
      continue;
    }
    const key = anomaly.dismissDecision !== null ? `d:${anomaly.dismissDecision}` : `a:${text(anomaly.id)}`;
    let members = dismissed.get(key);
    if (!members) {
      members = [];
      dismissed.set(key, members);
    }
    members.push(anomaly);
  }
  for (const [key, members] of dismissed) {
    members.sort((a, b) => compareIds(a.id, b.id));
    const decision = key.startsWith("d:") ? data.decisionsById.get(key.slice(2)) || null : null;
    let at = members[0].dismissed.ms;
    let ns = members[0].dismissed.ns;
    if (members.length > 1 && decision && Number.isFinite(decision.at)) {
      at = decision.at;
      ns = decision.ns;
    } else {
      for (const member of members) {
        if (before(member.dismissed.ms, member.dismissed.ns, at, ns)) {
          at = member.dismissed.ms;
          ns = member.dismissed.ns;
        }
      }
    }
    const who = recipientsOf(members.flatMap((member) => member.recipients));
    let reason = "";
    let reasonHtml = null;
    if (decision && decision.reason) {
      reason = decision.reason;
      reasonHtml = decision.reasonHtml;
    } else {
      const member = members.find((candidate) => candidate.dismissReason);
      if (member) {
        reason = member.dismissReason;
        reasonHtml = member.dismissReasonHtml;
      }
    }
    push({ kind: "anomaly", part: "dismissed", id: members[0].id, at, ns, ...who, item: null, anomalies: members, reason, reasonHtml, decision });
  }

  out.sort(compareEntries);
  return out;
}

/**
 * Returns how many of entries (sorted by display time, as model.entries is)
 * are at or before time.
 */
export function countEntriesAt(entries, time) {
  let low = 0;
  let high = entries.length;
  while (low < high) {
    const mid = (low + high) >> 1;
    if (entries[mid].at <= time) {
      low = mid + 1;
    } else {
      high = mid;
    }
  }
  return low;
}

// ---- session lanes ---------------------------------------------------------------

function percentile(values, share) {
  if (values.length === 0) {
    return 0;
  }
  const sorted = Float64Array.from(values).sort();
  return sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil(share * sorted.length) - 1))];
}

function busyLevel(bucket, caps) {
  const share = (value, cap) => (cap > 0 ? Math.min(1, value / cap) : 0);
  const average = (share(bucket.activeSeconds, caps.active) + share(bucket.requests, caps.requests) + share(bucket.toolCalls, caps.tools)) / 3;
  if (average <= 0.2 + LEVEL_EPSILON) {
    return 1;
  }
  if (average <= 0.4 + LEVEL_EPSILON) {
    return 2;
  }
  if (average <= 0.6 + LEVEL_EPSILON) {
    return 3;
  }
  if (average <= 0.8 + LEVEL_EPSILON) {
    return 4;
  }
  return 5;
}

function tokensOf(value) {
  if (typeof value === "number" || typeof value === "string") {
    const total = amount(value);
    return { input: 0, output: 0, cacheRead: 0, cacheCreation: 0, sum: total };
  }
  const source = isObject(value) ? value : {};
  const input = amount(source.input);
  const output = amount(source.output);
  const cacheRead = amount(source.cache_read);
  const cacheCreation = amount(source.cache_creation);
  const sum = optionalNumber(source.sum);
  return { input, output, cacheRead, cacheCreation, sum: sum === null ? input + output + cacheRead + cacheCreation : sum };
}

function activityOf(source) {
  return {
    activeSeconds: amount(source.active_seconds),
    requests: amount(source.requests),
    errors: amount(source.errors),
    toolCalls: amount(source.tool_calls),
    toolFailures: amount(source.tool_failures),
    compactions: amount(source.compactions),
    subagents: amount(source.subagents),
    tokens: tokensOf(source.tokens),
  };
}

function clip(start, end, from, to) {
  if (!Number.isFinite(start) || !Number.isFinite(end)) {
    return null;
  }
  const clipped = { start: Math.max(start, from), end: Math.min(end, to) };
  return clipped.end > clipped.start ? clipped : null;
}

function inside(intervals, time) {
  for (const entry of intervals) {
    if (time >= entry.start && time < entry.end) {
      return entry;
    }
  }
  return null;
}

function retentionOf(range, rawSince, rawSessions, clock) {
  const days = [];
  const deleted = [];
  if (!Number.isFinite(rawSince)) {
    const keys = new Set();
    for (const session of rawSessions) {
      for (const day of list(session.days)) {
        keys.add(text(day.day));
      }
    }
    for (const key of Array.from(keys).sort()) {
      const start = clock.dayStart(key);
      const end = clock.dayEnd(key);
      if (Number.isFinite(start) && Number.isFinite(end) && end > start) {
        days.push({ day: key, start, end });
      }
    }
    return { days, deleted };
  }
  const preEnd = Math.min(range.to, Math.max(range.from, rawSince));
  if (preEnd <= range.from) {
    return { days, deleted };
  }
  let key = clock.dayOf(range.from);
  for (let guard = 0; key !== "" && guard < 64; guard += 1) {
    const start = clock.dayStart(key);
    const end = clock.dayEnd(key);
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start || start >= preEnd) {
      break;
    }
    const overlapStart = Math.max(range.from, start);
    const overlapEnd = Math.min(range.to, end, preEnd);
    if (overlapEnd > overlapStart) {
      if (end <= rawSince) {
        days.push({ day: key, start: overlapStart, end: overlapEnd });
      } else {
        const last = deleted[deleted.length - 1];
        if (last && last.end === overlapStart) {
          last.end = overlapEnd;
        } else {
          deleted.push({ start: overlapStart, end: overlapEnd });
        }
      }
    }
    key = nextDay(key);
  }
  return { days, deleted };
}

function buildSessions(data, range, now, bucketMs, rawSince) {
  const cut = Number.isFinite(rawSince) ? Math.max(range.from, rawSince) : range.from;
  const active = [];
  const requests = [];
  const tools = [];
  const parsed = data.sessions.map((session) => {
    const buckets = [];
    for (const raw of list(session.buckets)) {
      const start = parseTime(raw.start);
      data.clock.add(raw.start, start);
      if (!Number.isFinite(start)) {
        continue;
      }
      const values = activityOf(raw);
      if (values.activeSeconds > 0) {
        active.push(values.activeSeconds);
      }
      if (values.requests > 0) {
        requests.push(values.requests);
      }
      if (values.toolCalls > 0) {
        tools.push(values.toolCalls);
      }
      const end = Math.min(start + bucketMs, range.to);
      buckets.push({ start: start < cut && end > cut ? cut : start, end, level: 0, values });
    }
    buckets.sort((a, b) => a.start - b.start);
    return { session, buckets };
  });
  const caps = {
    active: percentile(active, BUSY_PERCENTILE),
    requests: percentile(requests, BUSY_PERCENTILE),
    tools: percentile(tools, BUSY_PERCENTILE),
  };

  const waitsBy = new Map();
  for (const wait of data.waits) {
    const span = clip(wait.start, Number.isFinite(wait.end) ? wait.end : now, range.from, range.to);
    if (!span) {
      continue;
    }
    const lane = waitsBy.get(wait.startedBy) || [];
    lane.push({ ...span, wait: wait.raw });
    waitsBy.set(wait.startedBy, lane);
  }
  const pendingsBy = new Map();
  for (const pending of data.pendings) {
    const span = clip(pending.raised, Number.isFinite(pending.resolved) ? pending.resolved : now, range.from, range.to);
    if (!span) {
      continue;
    }
    const lane = pendingsBy.get(pending.by) || [];
    lane.push({ ...span, pending: pending.raw });
    pendingsBy.set(pending.by, lane);
  }

  return parsed.map(({ session, buckets }) => {
    const name = text(session.session);
    const runs = [];
    for (const bucket of buckets) {
      bucket.level = busyLevel(bucket.values, caps);
      const last = runs[runs.length - 1];
      if (last && last.level === bucket.level && Math.abs(last.end - bucket.start) < 1) {
        last.end = bucket.end;
      } else {
        runs.push({ start: bucket.start, end: bucket.end, level: bucket.level });
      }
    }
    return {
      name,
      buckets,
      runs,
      waits: waitsBy.get(name) || [],
      pendings: pendingsBy.get(name) || [],
      days: [],
      activity: 0,
    };
  });
}

// The model requests and tool calls of each lane in the range: the daily
// summaries on the days past retention and the segments everywhere else, so
// that a stretch of time counts once.
function rankActivity(lanes, retention) {
  for (const lane of lanes) {
    let total = 0;
    for (const day of lane.days) {
      total += day.summary.requests + day.summary.toolCalls;
    }
    for (const bucket of lane.buckets) {
      if (retention.days.length === 0 || !inside(retention.days, bucket.start)) {
        total += bucket.values.requests + bucket.values.toolCalls;
      }
    }
    lane.activity = total;
  }
}

// A lane gets the days past retention the service summarized for it; on the
// others it reads as a session without received telemetry.
function attachRetention(lanes, rawSessions, retention) {
  const summaries = new Map(rawSessions.map((session) => [
    text(session.session),
    new Map(list(session.days).map((day) => [text(day.day), day])),
  ]));
  for (const lane of lanes) {
    const own = summaries.get(lane.name) || new Map();
    for (const day of retention.days) {
      const summary = own.get(day.day);
      if (summary) {
        lane.days.push({ ...day, summary: activityOf(summary) });
      }
    }
  }
}

function bucketAt(lane, time) {
  let low = 0;
  let high = lane.buckets.length - 1;
  while (low <= high) {
    const mid = (low + high) >> 1;
    const bucket = lane.buckets[mid];
    if (time < bucket.start) {
      high = mid - 1;
    } else if (time >= bucket.end) {
      low = mid + 1;
    } else {
      return bucket;
    }
  }
  return null;
}

/**
 * Says what the session of lane (one of model.sessions) was doing at time.
 * Returns {kind: "day", day} on a day whose raw telemetry is past retention
 * and which the service summarized for the session (day is the lane's {day,
 * start, end, summary}), {kind: "deleted"} on the
 * part of raw_since's day before it, {kind: "busy", bucket, wait} in a
 * segment with telemetry (wait is an open wait record or null), and without
 * telemetry the first that applies of {kind: "unknown"} (the service was not
 * running), {kind: "waiting", wait}, {kind: "decision", pending} (a question
 * to the user it raised was open) and {kind: "none"} (no telemetry received).
 * A time at or after model.to reads as the last moment of the range.
 */
export function sessionStateAt(model, lane, moment) {
  const time = Math.min(moment, model.to - 1);
  const day = inside(lane.days, time);
  if (day) {
    return { kind: "day", day };
  }
  if (inside(model.retention.deleted, time)) {
    return { kind: "deleted" };
  }
  const bucket = bucketAt(lane, time);
  const wait = inside(lane.waits, time);
  if (bucket) {
    return { kind: "busy", bucket, wait: wait ? wait.wait : null };
  }
  if (inside(model.gaps, time)) {
    return { kind: "unknown" };
  }
  if (wait) {
    return { kind: "waiting", wait: wait.wait };
  }
  const pending = inside(lane.pendings, time);
  if (pending) {
    return { kind: "decision", pending: pending.pending };
  }
  return { kind: "none" };
}

// ---- the whole model -------------------------------------------------------------

function isZeroTime(ms) {
  return !Number.isFinite(ms) || new Date(ms).getUTCFullYear() <= 1;
}

function normalizeEvents(raw, clock) {
  const events = [];
  for (const source of list(raw.events)) {
    const display = typeof source.display_at === "string" && source.display_at !== ""
      ? source.display_at
      : typeof source.occurred_at === "string" && source.occurred_at !== "" ? source.occurred_at : source.at;
    const at = parseTime(display);
    const registered = parseTime(source.at);
    const occurred = parseTime(source.occurred_at);
    clock.add(display, at);
    clock.add(source.at, registered);
    clock.add(source.occurred_at, occurred);
    const name = text(source.event);
    let reason = text(source.reason);
    let reasonHtml = html(source.reason_html);
    const note = text(source.note);
    const noteHtml = html(source.note_html);
    if (reason === "" && NOTE_FALLBACK_EVENTS.has(name)) {
      reason = note;
      reasonHtml = noteHtml;
    }
    const occurredBefore = Number.isFinite(occurred) && Number.isFinite(registered) &&
      before(occurred, subMillisecond(source.occurred_at), registered, subMillisecond(source.at));
    events.push({
      id: source.id,
      at,
      ns: subMillisecond(display),
      registeredAt: registered,
      occurredAt: occurred,
      by: text(source.by),
      item: isObject(source.item) ? source.item : null,
      event: name,
      reason,
      reasonHtml,
      note,
      noteHtml,
      commit: text(source.commit),
      causes: list(source.causes).map((cause) => ({
        kind: text(cause.kind),
        id: cause.id,
        text: text(cause.text),
        deleted: Boolean(cause.deleted),
        item: isObject(cause.item) ? cause.item : null,
        event: text(cause.event),
        question: text(cause.question),
        questionHtml: html(cause.question_html),
        wait_kind: text(cause.wait_kind),
        reason: text(cause.reason),
        reasonHtml: html(cause.reason_html),
      })),
      backfilled: Boolean(source.backfilled) || occurredBefore,
      correctedAt: parseTime(source.corrected_at),
    });
  }
  events.sort((a, b) => a.at - b.at || a.ns - b.ns || compareIds(a.id, b.id));
  return events;
}

function normalizeWaits(raw, clock) {
  return list(raw.waits).map((wait) => {
    const startText = typeof wait.start_occurred_at === "string" && wait.start_occurred_at !== "" ? wait.start_occurred_at : wait.started_at;
    const endText = typeof wait.end_occurred_at === "string" && wait.end_occurred_at !== "" ? wait.end_occurred_at : wait.ended_at;
    const start = parseTime(startText);
    const end = parseTime(endText);
    clock.add(startText, start);
    clock.add(endText, end);
    return {
      id: wait.id,
      raw: wait,
      item: isObject(wait.item) ? wait.item : null,
      reason: text(wait.reason),
      reasonHtml: html(wait.reason_html),
      start,
      startNs: subMillisecond(startText),
      end,
      endNs: subMillisecond(endText),
      startedBy: text(wait.started_by),
      endedBy: text(wait.ended_by),
    };
  });
}

function normalizePendings(raw, clock) {
  return list(raw.pendings).map((pending) => {
    const raisedText = typeof pending.raised_at === "string" && pending.raised_at !== "" ? pending.raised_at : pending.at;
    const raised = parseTime(raisedText);
    const resolved = parseTime(pending.resolved_at);
    clock.add(raisedText, raised);
    clock.add(pending.resolved_at, resolved);
    return {
      id: pending.id,
      raw: pending,
      item: isObject(pending.item) ? pending.item : null,
      question: text(pending.question),
      questionHtml: html(pending.question_html),
      resolution: text(pending.resolution),
      resolutionHtml: html(pending.resolution_html),
      raised,
      raisedNs: subMillisecond(raisedText),
      resolved,
      resolvedNs: subMillisecond(pending.resolved_at),
      by: text(pending.by ?? pending.raised_by),
      resolvedBy: text(pending.resolved_by),
    };
  });
}

/**
 * Builds the model of one loaded replay (the raw value loadReplay resolves
 * with). It does not depend on the interface language. Times are
 * milliseconds; sub-millisecond order is kept in the ns fields. The model has:
 * from, to, now, span (to - from), bucketMs, rawSince (NaN when the service
 * keeps no raw telemetry), multiDay (from and the last instant before to fall
 * on different local days), projects; items (Map of String(id) to item);
 * units (traces of units with a phase or end marker in the range, earliest
 * activity first), quietUnits (traces of units with only other events here),
 * traces (all of them) and unitsByKey; entries (the log, in display order,
 * each with a stable key) and entryTimes; sessions (lanes: name, buckets with
 * busy level 1 to 5, runs, waits, pendings, retention days, activity: the
 * model requests and tool calls the lanes are ranked by); gaps;
 * retention ({days, deleted}); marks ({decisions, pendings, anomalies}); drops
 * ({total, days, list}); and decisions (all of them, normalized, corrections
 * included).
 */
export function buildReplay(raw) {
  const source = isObject(raw) ? raw : {};
  const clock = createServiceClock();
  const stamp = (value) => {
    const ms = parseTime(value);
    clock.add(value, ms);
    return ms;
  };
  const from = stamp(source.from);
  const to = stamp(source.to);
  const parsedNow = stamp(source.now);
  const now = Number.isFinite(parsedNow) ? parsedNow : to;
  const rawSinceMs = parseTime(source.raw_since);
  const rawSince = isZeroTime(rawSinceMs) ? Number.NaN : rawSinceMs;
  if (Number.isFinite(rawSince)) {
    clock.add(source.raw_since, rawSince);
  }
  const range = { from, fromNs: subMillisecond(source.from), to, toNs: subMillisecond(source.to) };
  const bucketMs = (amount(source.bucket_seconds) || 60) * 1000;

  const items = new Map();
  for (const item of list(source.items)) {
    items.set(String(item.id), item);
  }
  const initial = list(source.initial);
  for (const entry of initial) {
    stamp(entry.since);
  }
  const events = normalizeEvents(source, clock);
  const waits = normalizeWaits(source, clock);
  const pendings = normalizePendings(source, clock);
  const decisions = list(source.decisions).map((decision) => normalizeDecision(decision, clock));
  const decisionsById = new Map(decisions.map((decision) => [String(decision.id), decision]));
  const anomalies = list(source.anomalies).map((anomaly) => normalizeAnomaly(anomaly, clock));
  const dismissDecisions = new Set(anomalies.filter((anomaly) => anomaly.dismissDecision !== null).map((anomaly) => String(anomaly.dismissDecision)));
  const gaps = [];
  for (const gap of list(source.gaps)) {
    const start = stamp(gap.from);
    const end = stamp(gap.to);
    const span = clip(start, Number.isFinite(end) ? end : now, from, to);
    if (span) {
      gaps.push(span);
    }
  }
  gaps.sort((a, b) => a.start - b.start);
  const rawSessions = list(source.sessions);
  const data = { events, waits, pendings, decisions, decisionsById, anomalies, dismissDecisions, sessions: rawSessions, clock };

  const traces = buildUnits(items, initial, events, from, to);
  const entries = buildEntries(data, range);
  // Bucket starts are offset samples too, so the lanes come before the
  // service days are worked out.
  const lanes = buildSessions(data, range, now, bucketMs, rawSince);
  const retention = retentionOf(range, rawSince, rawSessions, clock);
  attachRetention(lanes, rawSessions, retention);
  rankActivity(lanes, retention);

  const drops = list(source.drops).map((drop) => ({ day: text(drop.day), reason: text(drop.reason), count: amount(drop.count) }));
  const lastDay = new Date(to - 1);
  const firstDay = new Date(from);
  return {
    from,
    to,
    now,
    span: to - from,
    bucketMs,
    rawSince,
    multiDay: firstDay.toDateString() !== lastDay.toDateString(),
    projects: Array.isArray(source.projects) ? source.projects.filter((name) => typeof name === "string") : [],
    items,
    traces,
    units: traces.filter((unit) => unit.hasPhase),
    quietUnits: traces.filter((unit) => !unit.hasPhase && unit.active),
    unitsByKey: new Map(traces.map((unit) => [unit.key, unit])),
    entries,
    entryTimes: entries.map((entry) => entry.at),
    sessions: lanes,
    gaps,
    retention,
    marks: {
      decisions: decisions
        .filter((decision) => !dismissDecisions.has(String(decision.id)) && decision.at >= from && decision.at < to)
        .map((decision) => ({ at: decision.at, user: decision.user, decision })),
      pendings: pendings
        .map((pending) => {
          const span = clip(pending.raised, Number.isFinite(pending.resolved) ? pending.resolved : now, from, to);
          return span ? { ...span, pending: pending.raw } : null;
        })
        .filter(Boolean),
      anomalies: anomalies
        .filter((anomaly) => anomaly.raised.ms >= from && anomaly.raised.ms < to)
        .map((anomaly) => ({ at: anomaly.raised.ms, anomaly })),
    },
    drops: {
      total: drops.reduce((sum, drop) => sum + drop.count, 0),
      days: new Set(drops.map((drop) => drop.day)).size,
      list: drops,
    },
    decisions,
  };
}
