// state.js reads and writes replay URL parameters, loads and paginates the
// replay response, and fetches paginated telemetry details.

const REPLAY_URL = "/api/v1/replay";
const REPLAY_TELEMETRY_URL = "/api/v1/replay/telemetry";
const INVALID_ARGUMENT_TYPE = "urn:devflow:invalid-argument";
const UNKNOWN_PROJECT_TYPE = "urn:devflow:unknown-project";
const DAY_MS = 86400000;

const FIRST_PAGE_ARRAYS = [
  "projects",
  "items",
  "initial",
  "events",
  "waits",
  "pendings",
  "decisions",
  "anomalies",
  "gaps",
  "sessions",
  "drops",
];

/**
 * parseSearch reads project, from and to from a URL query string.
 * Missing parameters are empty strings; other parameters are ignored.
 */
export function parseSearch(search) {
  const params = new URLSearchParams(search || "");
  return {
    project: params.get("project") || "",
    from: params.get("from") || "",
    to: params.get("to") || "",
  };
}

/**
 * buildSearch encodes project, from and to as a query string without a leading
 * question mark. Empty values are omitted; Date values are written as UTC RFC 3339.
 */
export function buildSearch(query = {}) {
  const value = isObject(query) ? query : {};
  const params = new URLSearchParams();
  for (const [key, raw] of [
    ["project", value.project],
    ["from", value.from],
    ["to", value.to],
  ]) {
    const value = searchValue(raw);
    if (value !== "") {
      params.append(key, value);
    }
  }
  return params.toString();
}

/**
 * quickRange returns from and to as RFC 3339 strings covering the last days days
 * up to now. It throws RangeError when now is invalid or days is not positive.
 */
export function quickRange(now, days) {
  const end = now instanceof Date ? new Date(now.getTime()) : new Date(now);
  if (Number.isNaN(end.getTime())) {
    throw new RangeError("now is not a valid time");
  }
  const count = Number(days);
  if (!Number.isFinite(count) || count <= 0) {
    throw new RangeError("days must be a positive number");
  }
  const start = new Date(end.getTime() - count * DAY_MS);
  return { from: start.toISOString(), to: end.toISOString() };
}

/**
 * loadReplay reads the first replay page and follows event and session cursors
 * until both are exhausted. It returns {ok: true, model} with the model's times
 * parsed as Date, or {ok: false, state, detail, projects} where state is
 * no-project, no-projects, unknown-project, invalid or stale.
 */
export async function loadReplay(query, fetchFn) {
  const baseQuery = normalizeReplayQuery(query);
  const fetcher = resolveFetch(fetchFn);
  const firstResult = await requestJSON(fetcher, replayURL(baseQuery));
  if (firstResult.networkError || !firstResult.ok || !firstResult.jsonOk) {
    return classifyFailure(baseQuery, firstResult, []);
  }
  const parsed = parseFirstPage(firstResult.body);
  if (!parsed) {
    return {
      ok: false,
      state: "stale",
      detail: bodyDetail(firstResult.body),
      projects: bodyProjects(firstResult.body) || [],
    };
  }
  const projects = parsed.projects.slice();
  const continuation = continuationQuery(baseQuery, parsed);

  const eventFailure = await loadEventPages(continuation, parsed, fetcher);
  if (eventFailure) {
    return staleFailure(eventFailure, projects);
  }
  const sessionFailure = await loadSessionPages(continuation, parsed, fetcher);
  if (sessionFailure) {
    return staleFailure(sessionFailure, projects);
  }

  return {
    ok: true,
    model: {
      now: parsed.now,
      from: parsed.from,
      to: parsed.to,
      rawSince: parsed.rawSince,
      bucketSeconds: parsed.bucketSeconds,
      projects,
      items: parsed.items,
      initial: parsed.initial,
      events: parsed.events,
      waits: parsed.waits,
      pendings: parsed.pendings,
      decisions: parsed.decisions,
      anomalies: parsed.anomalies,
      gaps: parsed.gaps,
      sessions: parsed.sessions,
      drops: parsed.drops,
    },
  };
}

/**
 * fetchTelemetry reads all pages of GET /api/v1/replay/telemetry for a session
 * and time range. It returns {ok: true, records, next} with records in page
 * order and the final cursor, or {ok: false, detail} on any failure.
 */
export async function fetchTelemetry(query, fetchFn) {
  const baseQuery = normalizeTelemetryQuery(query);
  const fetcher = resolveFetch(fetchFn);
  const records = [];
  const seen = new Set();
  let after = null;
  let lastNext = null;

  for (;;) {
    if (after !== null) {
      const key = cursorKey(after);
      if (seen.has(key)) {
        return { ok: false, detail: "" };
      }
      seen.add(key);
    }
    const result = await requestJSON(fetcher, telemetryURL(baseQuery, after));
    if (result.networkError) {
      return { ok: false, detail: "" };
    }
    if (!result.ok) {
      return { ok: false, detail: bodyDetail(result.body) };
    }
    if (!result.jsonOk) {
      return { ok: false, detail: "" };
    }
    const page = parseTelemetryPage(result.body);
    if (!page) {
      return { ok: false, detail: "" };
    }
    if (page.records.length === 0 && hasCursor(page.next)) {
      return { ok: false, detail: "" };
    }
    records.push(...page.records);
    lastNext = page.next;
    if (!hasCursor(page.next)) {
      break;
    }
    if (seen.has(cursorKey(page.next))) {
      return { ok: false, detail: "" };
    }
    after = page.next;
  }

  return { ok: true, records, next: lastNext };
}

async function loadEventPages(query, parsed, fetchFn) {
  const seen = new Set();
  let cursor = parsed.next;
  while (hasCursor(cursor)) {
    const key = cursorKey(cursor);
    if (seen.has(key)) {
      return { networkError: true };
    }
    seen.add(key);
    const result = await requestJSON(fetchFn, replayURL({ ...query, after: cursor }));
    if (result.networkError || !result.ok || !result.jsonOk) {
      return result;
    }
    if (!continuationMatchesRange(result.body, parsed)) {
      return { ...result, jsonOk: false };
    }
    const page = parseEventsPage(result.body);
    if (!page || (page.events.length === 0 && hasCursor(page.next))) {
      return { ...result, jsonOk: false };
    }
    parsed.events.push(...page.events);
    if (!hasCursor(page.next)) {
      return null;
    }
    if (seen.has(cursorKey(page.next))) {
      return { ...result, jsonOk: false };
    }
    cursor = page.next;
  }
  return null;
}

async function loadSessionPages(query, parsed, fetchFn) {
  const seen = new Set();
  let cursor = parsed.sessionsNext;
  while (hasCursor(cursor)) {
    const key = cursorKey(cursor);
    if (seen.has(key)) {
      return { networkError: true };
    }
    seen.add(key);
    const result = await requestJSON(
      fetchFn,
      replayURL({ ...query, sessions_after: cursor }),
    );
    if (result.networkError || !result.ok || !result.jsonOk) {
      return result;
    }
    if (!continuationMatchesRange(result.body, parsed)) {
      return { ...result, jsonOk: false };
    }
    const page = parseSessionsPage(result.body);
    if (!page || (page.sessions.length === 0 && hasCursor(page.next))) {
      return { ...result, jsonOk: false };
    }
    parsed.sessions.push(...page.sessions);
    if (!hasCursor(page.next)) {
      return null;
    }
    if (seen.has(cursorKey(page.next))) {
      return { ...result, jsonOk: false };
    }
    cursor = page.next;
  }
  return null;
}

function parseFirstPage(body) {
  if (!isObject(body)) {
    return null;
  }
  for (const key of FIRST_PAGE_ARRAYS) {
    if (!Array.isArray(body[key])) {
      return null;
    }
  }
  const now = parseDate(body.now);
  const from = parseDate(body.from);
  const to = parseDate(body.to);
  const rawSince = parseDate(body.raw_since);
  if (!now || !from || !to || !rawSince) {
    return null;
  }
  if (typeof body.bucket_seconds !== "number" || !Number.isFinite(body.bucket_seconds)) {
    return null;
  }
  if (!validCursorValue(body.next) || !validSessionCursorValue(body.sessions_next)) {
    return null;
  }
  for (const item of body.items) {
    if (!isObject(item) || item.id === undefined || item.id === null) {
      return null;
    }
  }
  for (const event of body.events) {
    if (!isObject(event)) {
      return null;
    }
  }
  for (const session of body.sessions) {
    if (!isObject(session) || typeof session.session !== "string") {
      return null;
    }
  }
  const items = new Map();
  for (const item of body.items) {
    items.set(item.id, item);
  }
  return {
    now,
    from,
    to,
    fromText: dateText(body.from),
    toText: dateText(body.to),
    rawSince,
    bucketSeconds: body.bucket_seconds,
    projects: body.projects.slice(),
    items,
    initial: body.initial.slice(),
    events: body.events.slice(),
    waits: body.waits.slice(),
    pendings: body.pendings.slice(),
    decisions: body.decisions.slice(),
    anomalies: body.anomalies.slice(),
    gaps: body.gaps.slice(),
    sessions: body.sessions.slice(),
    drops: body.drops.slice(),
    next: body.next,
    sessionsNext: body.sessions_next,
  };
}

function parseEventsPage(body) {
  if (!isObject(body) || !Array.isArray(body.events)) {
    return null;
  }
  if (!validCursorValue(body.next)) {
    return null;
  }
  for (const event of body.events) {
    if (!isObject(event)) {
      return null;
    }
  }
  return { events: body.events.slice(), next: body.next ?? null };
}

function parseSessionsPage(body) {
  if (!isObject(body) || !Array.isArray(body.sessions)) {
    return null;
  }
  if (!validSessionCursorValue(body.sessions_next)) {
    return null;
  }
  for (const session of body.sessions) {
    if (!isObject(session) || typeof session.session !== "string") {
      return null;
    }
  }
  return { sessions: body.sessions.slice(), next: body.sessions_next ?? null };
}

function parseTelemetryPage(body) {
  if (!isObject(body) || !Array.isArray(body.records)) {
    return null;
  }
  if (!validCursorValue(body.next)) {
    return null;
  }
  for (const record of body.records) {
    if (!isObject(record)) {
      return null;
    }
  }
  return { records: body.records.slice(), next: body.next ?? null };
}

function validCursorValue(value) {
  return (
    value === null ||
    value === undefined ||
    typeof value === "string" ||
    isObject(value)
  );
}

function validSessionCursorValue(value) {
  return value === null || value === undefined || typeof value === "string";
}

function replayURL(query) {
  const parts = [];
  const base = buildSearch(query);
  if (base !== "") {
    parts.push(base);
  }
  if (hasCursor(query.after)) {
    parts.push(new URLSearchParams({ after: encodeCursor(query.after) }).toString());
  }
  if (hasCursor(query.sessions_after)) {
    parts.push(
      new URLSearchParams({ sessions_after: encodeCursor(query.sessions_after) }).toString(),
    );
  }
  return parts.length === 0 ? REPLAY_URL : `${REPLAY_URL}?${parts.join("&")}`;
}

function telemetryURL(query, after) {
  const params = new URLSearchParams();
  if (query.session !== "") {
    params.append("session", query.session);
  }
  if (query.from !== "") {
    params.append("from", query.from);
  }
  if (query.to !== "") {
    params.append("to", query.to);
  }
  if (hasCursor(after)) {
    params.append("after", encodeCursor(after));
  }
  const search = params.toString();
  return search === "" ? REPLAY_TELEMETRY_URL : `${REPLAY_TELEMETRY_URL}?${search}`;
}

function encodeCursor(value) {
  if (value === null || value === undefined) {
    return "";
  }
  return typeof value === "string" ? value : JSON.stringify(value);
}

function cursorKey(value) {
  if (typeof value === "string") {
    return `s:${value}`;
  }
  if (isObject(value)) {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = value[key];
    }
    return `j:${JSON.stringify(sorted)}`;
  }
  return `v:${String(value)}`;
}

function hasCursor(value) {
  return value !== null && value !== undefined && value !== "";
}

function normalizeReplayQuery(query) {
  const value = isObject(query) ? query : {};
  return {
    project: searchValue(value.project),
    from: searchValue(value.from),
    to: searchValue(value.to),
  };
}

function continuationQuery(query, parsed) {
  return {
    project: query.project,
    from: parsed.fromText,
    to: parsed.toText,
  };
}

function continuationMatchesRange(body, parsed) {
  if (!isObject(body)) {
    return false;
  }
  const from = parseDate(body.from);
  const to = parseDate(body.to);
  return (
    from !== null &&
    to !== null &&
    from.getTime() === parsed.from.getTime() &&
    to.getTime() === parsed.to.getTime()
  );
}

function dateText(value) {
  if (typeof value === "string") {
    return value;
  }
  if (value instanceof Date && !Number.isNaN(value.getTime())) {
    return value.toISOString();
  }
  return "";
}

function normalizeTelemetryQuery(query) {
  const value = isObject(query) ? query : {};
  return {
    session: searchValue(value.session),
    from: searchValue(value.from),
    to: searchValue(value.to),
  };
}

function searchValue(value) {
  if (value === null || value === undefined) {
    return "";
  }
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? "" : value.toISOString();
  }
  return String(value);
}

function parseDate(value) {
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? null : new Date(value.getTime());
  }
  if (typeof value !== "string" || value === "") {
    return null;
  }
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? null : parsed;
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function resolveFetch(fetchFn) {
  if (typeof fetchFn === "function") {
    return fetchFn;
  }
  return (url, init) => globalThis.fetch(url, init);
}

async function requestJSON(fetchFn, url) {
  let response;
  try {
    response = await fetchFn(url, { method: "GET", cache: "no-store" });
  } catch {
    return { networkError: true };
  }
  if (!response || typeof response !== "object") {
    return { networkError: true };
  }
  const status =
    typeof response.status === "number" ? response.status : response.ok ? 200 : 0;
  const ok =
    typeof response.ok === "boolean" ? response.ok : status >= 200 && status < 300;
  let body = null;
  let jsonOk = false;
  try {
    body = await response.json();
    jsonOk = true;
  } catch {
    jsonOk = false;
  }
  return { status, ok, body: jsonOk ? body : null, jsonOk };
}

function classifyFailure(query, result, fallbackProjects) {
  if (result.networkError) {
    return {
      ok: false,
      state: "stale",
      detail: "",
      projects: fallbackProjects.slice(),
    };
  }
  const body = result.body;
  const listed = bodyProjects(body);
  if (!result.ok) {
    const detail = bodyDetail(body);
    const projects = listed !== null ? listed : fallbackProjects.slice();
    const type = bodyType(body);
    if (type === INVALID_ARGUMENT_TYPE) {
      if (searchValue(query.project) === "") {
        return {
          ok: false,
          state: listed !== null && listed.length === 0 ? "no-projects" : "no-project",
          detail,
          projects,
        };
      }
      return { ok: false, state: "invalid", detail, projects };
    }
    if (type === UNKNOWN_PROJECT_TYPE) {
      return {
        ok: false,
        state: listed !== null && listed.length === 0 ? "no-projects" : "unknown-project",
        detail,
        projects,
      };
    }
    return { ok: false, state: "stale", detail, projects };
  }
  return {
    ok: false,
    state: "stale",
    detail: bodyDetail(body),
    projects: listed !== null ? listed : fallbackProjects.slice(),
  };
}

function staleFailure(result, fallbackProjects) {
  const body = result && !result.networkError ? result.body : null;
  const listed = bodyProjects(body);
  const projects =
    fallbackProjects.length > 0
      ? fallbackProjects.slice()
      : listed !== null
        ? listed
        : [];
  return {
    ok: false,
    state: "stale",
    detail: bodyDetail(body),
    projects,
  };
}

function bodyType(body) {
  return isObject(body) && typeof body.type === "string" ? body.type : "";
}

function bodyDetail(body) {
  return isObject(body) && typeof body.detail === "string" ? body.detail : "";
}

function bodyProjects(body) {
  return isObject(body) && Array.isArray(body.projects) ? body.projects.slice() : null;
}
