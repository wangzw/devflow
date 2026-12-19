// sessions.js renders replay session activity, waits, no-activity explanations,
// telemetry drops and busy-segment telemetry details.

import { fetchTelemetry } from "./state.js";

const DAY_MS = 86400000;
const LEVEL_EPSILON = 1e-9;
const ITEM_KIND_NAMES = {
  task: "Task",
  unit: "Unit",
  "work-item": "Work item",
};

let detailRequestSeq = 0;
const renderSelections = new WeakMap();

/**
 * renderSessions renders a row for each session in model into the replay
 * sessions element belonging to root, including busy levels, wait overlays,
 * no-activity explanations, day summaries, raw-deleted spans and telemetry
 * drops. It restricts rows to sessionFilter when it is non-empty, ignores
 * timeMs, and loads telemetry details into the details element when a busy
 * segment is activated. Rendering a different model or sessionFilter clears
 * the details element and discards responses of earlier detail requests.
 */
export function renderSessions(root, model, timeMs, sessionFilter) {
  const doc = rootDocument(root);
  const sessionsRoot = resolveElement(root, "#replay-sessions", doc);
  if (!sessionsRoot) {
    return;
  }
  const data = normalizeModel(model);
  startRenderSelection(root, model, sessionFilter, doc);
  renderDrops(resolveElement(root, "#replay-drops", doc), data.drops, doc);
  renderRows(sessionsRoot, root, data, sessionFilter, doc);
}

function startRenderSelection(root, model, sessionFilter, doc) {
  if (!root || typeof root !== "object") {
    return;
  }
  const filter = textOf(sessionFilter);
  const previous = renderSelections.get(root);
  if (previous && previous.model === model && previous.filter === filter) {
    return;
  }
  detailRequestSeq += 1;
  renderSelections.set(root, { model, filter });
  const detailsRoot = resolveElement(root, "#replay-details", doc);
  if (detailsRoot) {
    detailsRoot.replaceChildren();
  }
}

function renderRows(sessionsRoot, root, model, sessionFilter, doc) {
  const from = model.from;
  const to = model.to;
  const now = model.now || to;
  const fromMs = timeValue(from);
  const toMs = timeValue(to);
  const nowMs = timeValue(now);
  const rawSinceMs = timeValue(model.rawSince);
  const offsetMs = model.offsetMs;
  const filter = textOf(sessionFilter);
  const maxima = busyMaxima(model.sessions);
  const gapIntervals = model.gaps
    .map((gap) => intervalOf(gap && gap.from, gap && gap.to))
    .filter((interval) => interval !== null);

  sessionsRoot.replaceChildren();
  if (fromMs === null || toMs === null || toMs <= fromMs) {
    return;
  }

  const rawSince = rawSinceMs !== null && !isZeroTime(model.rawSince) ? rawSinceMs : null;

  for (const session of model.sessions) {
    if (!session || typeof session !== "object") {
      continue;
    }
    const sessionName = textOf(session.session);
    if (filter !== "" && sessionName !== filter) {
      continue;
    }
    const buckets = arrayOf(session.buckets);
    const days = arrayOf(session.days);
    const bucketByStart = new Map();
    for (const bucket of buckets) {
      if (!bucket || typeof bucket !== "object") {
        continue;
      }
      const start = timeValue(parseDate(bucket.start));
      if (start !== null) {
        bucketByStart.set(start, bucket);
      }
    }
    const dailyByDay = new Map();
    for (const day of days) {
      if (!day || typeof day !== "object") {
        continue;
      }
      const key = textOf(day.day);
      if (key !== "") {
        dailyByDay.set(key, day);
      }
    }
    const sessionWaits = model.waits.filter(
      (wait) => wait && textOf(wait.started_by) === sessionName,
    );
    const waitIntervals = sessionWaits
      .map((wait) => waitInterval(wait, nowMs))
      .filter((interval) => interval !== null);
    const pendingIntervals = model.pendings
      .filter((pending) => pending && textOf(pending.by) === sessionName)
      .map((pending) => pendingInterval(pending, nowMs))
      .filter((interval) => interval !== null);

    const segments = [];
    if (rawSince === null) {
      segments.push(...zeroRawSinceSegments(days, offsetMs));
    } else {
      segments.push(...preRawSegments(dailyByDay, fromMs, toMs, rawSince, offsetMs));
      segments.push(
        ...rawSegments(
          bucketByStart,
          fromMs,
          toMs,
          rawSince,
          model.bucketSeconds,
          maxima,
          gapIntervals,
          waitIntervals,
          pendingIntervals,
        ),
      );
    }

    const article = doc.createElement("article");
    article.className = "replay-session";
    article.dataset.session = sessionName;

    const label = doc.createElement("span");
    label.className = "session-name";
    label.textContent = sessionName;

    const track = doc.createElement("div");
    track.className = "session-track";

    for (const segment of segments) {
      const node = renderBaseSegment(doc, segment, sessionName, root);
      positionSegment(node, segment.startMs, segment.endMs, fromMs, toMs);
      track.append(node);
    }
    for (const wait of sessionWaits) {
      const interval = waitInterval(wait, nowMs);
      if (!interval) {
        continue;
      }
      const clipped = clipInterval(interval.startMs, interval.endMs, fromMs, toMs);
      if (!clipped) {
        continue;
      }
      const node = renderWaitSegment(doc, wait, clipped.startMs, clipped.endMs);
      positionSegment(node, clipped.startMs, clipped.endMs, fromMs, toMs);
      track.append(node);
    }

    article.append(label, track);
    sessionsRoot.append(article);
  }
}

function renderDrops(root, drops, doc) {
  if (!root) {
    return;
  }
  root.replaceChildren();
  for (const drop of drops) {
    if (!drop || typeof drop !== "object") {
      continue;
    }
    const day = textOf(drop.day);
    const reason = textOf(drop.reason);
    const count = numericValue(drop.count);
    const line = doc.createElement("p");
    line.dataset.dropsDay = day;
    line.dataset.dropsReason = reason;
    line.textContent = `Dropped telemetry on ${day}: ${count} (${reason})`;
    root.append(line);
  }
}

function zeroRawSinceSegments(days, offsetMs) {
  const segments = [];
  for (const entry of days) {
    if (!entry || typeof entry !== "object") {
      continue;
    }
    const key = textOf(entry.day);
    if (key === "") {
      continue;
    }
    const startMs = serviceDayStartForDayKey(key, offsetMs);
    if (startMs === null) {
      continue;
    }
    segments.push(daySummarySegment(key, startMs, startMs + DAY_MS, entry));
  }
  return segments;
}

function preRawSegments(dailyByDay, fromMs, toMs, rawSinceMs, offsetMs) {
  const segments = [];
  const preEndMs = Math.min(toMs, Math.max(fromMs, rawSinceMs));
  if (preEndMs <= fromMs) {
    return segments;
  }
  let dayStartMs = startOfServiceDay(fromMs, offsetMs);
  while (dayStartMs < preEndMs) {
    const dayEndMs = dayStartMs + DAY_MS;
    const overlapStart = Math.max(fromMs, dayStartMs);
    const overlapEnd = Math.min(toMs, dayEndMs, preEndMs);
    if (overlapEnd > overlapStart) {
      const wholeBeforeRaw =
        dayStartMs >= fromMs && dayEndMs <= toMs && dayEndMs <= rawSinceMs;
      if (wholeBeforeRaw) {
        const key = serviceDayKey(dayStartMs, offsetMs);
        const daily = dailyByDay.get(key) || {};
        segments.push(daySummarySegment(key, dayStartMs, dayEndMs, daily));
      } else {
        const last = segments[segments.length - 1];
        if (last && last.kind === "raw-deleted" && last.endMs === overlapStart) {
          last.endMs = overlapEnd;
        } else {
          segments.push({ kind: "raw-deleted", startMs: overlapStart, endMs: overlapEnd });
        }
      }
    }
    dayStartMs = dayEndMs;
  }
  return segments;
}

function daySummarySegment(day, startMs, endMs, entry) {
  return {
    kind: "day-summary",
    day,
    startMs,
    endMs,
    requests: numericValue(entry.requests),
    tokens: tokenTotal(entry.tokens),
    toolCalls: numericValue(entry.tool_calls),
  };
}

function rawSegments(
  bucketByStart,
  fromMs,
  toMs,
  rawSinceMs,
  bucketSeconds,
  maxima,
  gapIntervals,
  waitIntervals,
  pendingIntervals,
) {
  const segments = [];
  const widthMs = bucketSeconds * 1000;
  const rawStartMs = Math.max(fromMs, rawSinceMs);
  for (let startMs = rawStartMs; startMs < toMs; startMs += widthMs) {
    const endMs = Math.min(startMs + widthMs, toMs);
    if (endMs <= startMs) {
      continue;
    }
    const bucket = bucketByStart.get(startMs);
    if (bucket) {
      segments.push({
        kind: "busy",
        startMs,
        endMs,
        bucket,
        level: busyLevel(bucket, maxima),
      });
      continue;
    }
    let kind = "no-telemetry";
    if (overlapsAny(gapIntervals, startMs, endMs)) {
      kind = "unknown";
    } else if (overlapsAny(waitIntervals, startMs, endMs)) {
      kind = "waiting";
    } else if (overlapsAny(pendingIntervals, startMs, endMs)) {
      kind = "waiting-decision";
    }
    segments.push({ kind, startMs, endMs });
  }
  return segments;
}

function renderBaseSegment(doc, segment, sessionName, root) {
  if (segment.kind === "day-summary") {
    const el = doc.createElement("span");
    el.dataset.kind = "day-summary";
    el.dataset.day = segment.day;
    el.dataset.start = isoTime(segment.startMs);
    el.dataset.end = isoTime(segment.endMs);
    el.dataset.requests = String(segment.requests);
    el.dataset.tokens = String(segment.tokens);
    el.dataset.toolCalls = String(segment.toolCalls);
    el.textContent = `${segment.day}: requests ${segment.requests}, tokens ${segment.tokens}, tool calls ${segment.toolCalls}`;
    return el;
  }
  if (segment.kind === "busy") {
    const el = doc.createElement("span");
    el.className = "replay-busy";
    el.dataset.kind = "busy";
    el.dataset.level = String(segment.level);
    el.dataset.start = isoTime(segment.startMs);
    el.dataset.end = isoTime(segment.endMs);
    el.dataset.activeSeconds = String(numericValue(segment.bucket.active_seconds));
    el.dataset.requests = String(numericValue(segment.bucket.requests));
    el.dataset.toolCalls = String(numericValue(segment.bucket.tool_calls));
    el.setAttribute("role", "button");
    el.setAttribute("tabindex", "0");
    el.setAttribute(
      "aria-label",
      `Busy level ${segment.level}, ${sessionName}, ${isoTime(segment.startMs)} to ${isoTime(segment.endMs)}`,
    );
    const activate = () => loadDetails(root, sessionName, segment.startMs, segment.endMs, doc);
    el.addEventListener("click", activate);
    el.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        activate();
      }
    });
    return el;
  }
  const el = doc.createElement("span");
  el.dataset.kind = segment.kind;
  el.dataset.start = isoTime(segment.startMs);
  el.dataset.end = isoTime(segment.endMs);
  el.textContent = baseSegmentText(segment.kind);
  return el;
}

function baseSegmentText(kind) {
  switch (kind) {
    case "unknown":
      return "Unknown";
    case "waiting":
      return "Waiting";
    case "waiting-decision":
      return "Waiting for user decision";
    case "raw-deleted":
      return "Raw telemetry deleted";
    default:
      return "No telemetry received";
  }
}

function renderWaitSegment(doc, wait, startMs, endMs) {
  const el = doc.createElement("span");
  el.dataset.kind = "wait";
  el.dataset.waitId = String(wait.id ?? "");
  el.dataset.waitKind = textOf(wait.kind);
  el.dataset.start = isoTime(startMs);
  el.dataset.end = isoTime(endMs);
  el.textContent = waitText(wait);
  return el;
}

function waitText(wait) {
  const phrase = waitPhrase(wait);
  const reason = textOf(wait.reason) || "No reason";
  const prefix = itemPrefix(wait.item);
  return `${prefix}${phrase}: ${reason}`;
}

function waitPhrase(wait) {
  const kind = textOf(wait.kind);
  switch (kind) {
    case "answer":
      return `Waiting for an answer from ${textOf(wait.waited_session) || "No session"}`;
    case "load":
      return "Waiting for machine load";
    case "conflict":
      return `Waiting because of a conflict with ${itemText(wait.waited_item)}`;
    case "external":
      return "Waiting for an external condition";
    default:
      return `Waiting (${kind || "unknown kind"})`;
  }
}

function itemPrefix(item) {
  if (!item || typeof item !== "object") {
    return "";
  }
  const title = textOf(item.title);
  return title !== "" ? `${title}: ` : `${itemText(item)}: `;
}

function itemText(item) {
  if (!item || typeof item !== "object") {
    return "No item";
  }
  const kind = ITEM_KIND_NAMES[item.kind] || textOf(item.kind) || "Item";
  const id = item.id === null || item.id === undefined || item.id === "" ? "?" : String(item.id);
  let text = `${kind} ${id}`;
  const title = textOf(item.title);
  if (title !== "") {
    text += ` ${title}`;
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    text += ` ${issue}`;
  }
  return text;
}

function busyMaxima(sessions) {
  let active = 0;
  let requests = 0;
  let toolCalls = 0;
  for (const session of sessions) {
    if (!session || typeof session !== "object") {
      continue;
    }
    for (const bucket of arrayOf(session.buckets)) {
      if (!bucket || typeof bucket !== "object") {
        continue;
      }
      active = Math.max(active, numericValue(bucket.active_seconds));
      requests = Math.max(requests, numericValue(bucket.requests));
      toolCalls = Math.max(toolCalls, numericValue(bucket.tool_calls));
    }
  }
  return { active, requests, toolCalls };
}

function busyLevel(bucket, maxima) {
  const active = maxima.active > 0 ? numericValue(bucket.active_seconds) / maxima.active : 0;
  const requests = maxima.requests > 0 ? numericValue(bucket.requests) / maxima.requests : 0;
  const toolCalls = maxima.toolCalls > 0 ? numericValue(bucket.tool_calls) / maxima.toolCalls : 0;
  const average = (active + requests + toolCalls) / 3;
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

function waitInterval(wait, nowMs) {
  const start = parseDate(wait.start_occurred_at) || parseDate(wait.started_at);
  if (!start) {
    return null;
  }
  const end =
    parseDate(wait.end_occurred_at) ||
    parseDate(wait.ended_at) ||
    (nowMs === null ? null : new Date(nowMs));
  if (!end) {
    return null;
  }
  const startMs = start.getTime();
  const endMs = end.getTime();
  return endMs > startMs ? { startMs, endMs } : null;
}

function pendingInterval(pending, nowMs) {
  const start = parseDate(pending.at);
  if (!start) {
    return null;
  }
  const end = parseDate(pending.resolved_at) || (nowMs === null ? null : new Date(nowMs));
  if (!end) {
    return null;
  }
  const startMs = start.getTime();
  const endMs = end.getTime();
  return endMs > startMs ? { startMs, endMs } : null;
}

function intervalOf(fromValue, toValue) {
  const from = parseDate(fromValue);
  const to = parseDate(toValue);
  if (!from || !to) {
    return null;
  }
  const startMs = from.getTime();
  const endMs = to.getTime();
  return endMs > startMs ? { startMs, endMs } : null;
}

function overlapsAny(intervals, startMs, endMs) {
  for (const interval of intervals) {
    if (interval.startMs < endMs && interval.endMs > startMs) {
      return true;
    }
  }
  return false;
}

function clipInterval(startMs, endMs, fromMs, toMs) {
  const clippedStart = Math.max(startMs, fromMs);
  const clippedEnd = Math.min(endMs, toMs);
  return clippedEnd > clippedStart ? { startMs: clippedStart, endMs: clippedEnd } : null;
}

function positionSegment(el, startMs, endMs, fromMs, toMs) {
  const span = toMs - fromMs;
  const start = Math.max(startMs, fromMs);
  const end = Math.min(endMs, toMs);
  if (span <= 0 || end <= start) {
    el.style.display = "none";
    return;
  }
  el.style.left = `${((start - fromMs) / span) * 100}%`;
  el.style.width = `${((end - start) / span) * 100}%`;
}

async function loadDetails(root, sessionName, startMs, endMs, doc) {
  const seq = ++detailRequestSeq;
  const currentDoc = doc || rootDocument(root);
  const detailsRoot = resolveElement(root, "#replay-details", currentDoc);
  if (detailsRoot) {
    detailsRoot.replaceChildren();
  }
  let result;
  try {
    result = await fetchTelemetry({
      session: sessionName,
      from: isoTime(startMs),
      to: isoTime(endMs),
    });
  } catch {
    result = { ok: false, detail: "" };
  }
  if (seq !== detailRequestSeq) {
    return;
  }
  const target = resolveElement(root, "#replay-details", currentDoc);
  if (!target) {
    return;
  }
  target.replaceChildren();
  if (!result || !result.ok) {
    const error = currentDoc.createElement("p");
    error.className = "replay-detail-error";
    error.textContent = (result && result.detail) || "Cannot reach the service";
    target.append(error);
    return;
  }
  for (const record of result.records) {
    const node = detailNode(currentDoc, record);
    if (node) {
      target.append(node);
    }
  }
}

function detailNode(doc, record) {
  if (!record || typeof record !== "object") {
    return null;
  }
  const name = textOf(record.name);
  if (name === "api_request" || name === "api_error") {
    return modelRequestNode(doc, record, name);
  }
  if (name === "tool_result") {
    return toolResultNode(doc, record);
  }
  return null;
}

function detailBase(doc, record, name) {
  const node = doc.createElement("p");
  node.className = "replay-detail";
  node.dataset.recordName = name;
  node.dataset.recordId = record.id === null || record.id === undefined ? "" : String(record.id);
  const at = parseDate(record.at);
  node.dataset.at = at ? isoTime(at.getTime()) : textOf(record.at);
  return node;
}

function appendField(doc, parent, label, field, value) {
  parent.append(doc.createTextNode(label));
  const span = doc.createElement("span");
  span.dataset.field = field;
  span.textContent = value;
  parent.append(span);
}

function modelRequestNode(doc, record, name) {
  const attrs = record.attrs && typeof record.attrs === "object" ? record.attrs : {};
  const node = detailBase(doc, record, name);
  const model = textOf(attrs.model) || "unknown";
  const tokens = tokenSummary(attrs);
  const duration = durationText(attrs.duration_ms);
  const result = requestResult(attrs, name);
  const errorText = requestErrorText(attrs);

  appendField(doc, node, "Model request: model ", "model", model);
  appendField(doc, node, ", tokens ", "tokens", String(tokens.total));
  if (tokens.present) {
    node.append(
      doc.createTextNode(
        ` (input ${tokens.input}, output ${tokens.output}, cache read ${tokens.cacheRead}, cache creation ${tokens.cacheCreation})`,
      ),
    );
  }
  appendField(doc, node, ", duration ", "duration", duration.value);
  node.append(doc.createTextNode(duration.unit));
  appendField(doc, node, ", result ", "result", result.text);
  const resultSpan = node.querySelector('[data-field="result"]');
  if (resultSpan) {
    resultSpan.dataset.result = result.severity;
  }
  if (errorText !== "") {
    appendField(doc, node, ", error ", "error", errorText);
  }
  return node;
}

function toolResultNode(doc, record) {
  const attrs = record.attrs && typeof record.attrs === "object" ? record.attrs : {};
  const node = detailBase(doc, record, "tool_result");
  const tool = textOf(attrs.tool_name) || textOf(attrs.tool) || "unknown";
  const duration = durationText(attrs.duration_ms);
  const result = toolResult(attrs);
  appendField(doc, node, "Tool call: tool ", "tool", tool);
  appendField(doc, node, ", duration ", "duration", duration.value);
  node.append(doc.createTextNode(duration.unit));
  appendField(doc, node, ", result ", "result", result);
  const resultSpan = node.querySelector('[data-field="result"]');
  if (resultSpan) {
    resultSpan.dataset.result = result;
  }
  return node;
}

function tokenSummary(attrs) {
  const keys = ["input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens"];
  const present = keys.some((key) => attrNumber(attrs, key) !== null);
  const input = attrNumber(attrs, "input_tokens") ?? 0;
  const output = attrNumber(attrs, "output_tokens") ?? 0;
  const cacheRead = attrNumber(attrs, "cache_read_tokens") ?? 0;
  const cacheCreation = attrNumber(attrs, "cache_creation_tokens") ?? 0;
  if (present) {
    return {
      present: true,
      input,
      output,
      cacheRead,
      cacheCreation,
      total: input + output + cacheRead + cacheCreation,
    };
  }
  const generic = attrNumber(attrs, "tokens") ?? 0;
  return {
    present: false,
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheCreation: 0,
    total: generic,
  };
}

function tokenTotal(tokens) {
  if (typeof tokens === "number" && Number.isFinite(tokens)) {
    return tokens;
  }
  if (!tokens || typeof tokens !== "object") {
    return 0;
  }
  const sum = attrNumber(tokens, "sum");
  if (sum !== null) {
    return sum;
  }
  return (
    (attrNumber(tokens, "input") ?? 0) +
    (attrNumber(tokens, "output") ?? 0) +
    (attrNumber(tokens, "cache_read") ?? 0) +
    (attrNumber(tokens, "cache_creation") ?? 0)
  );
}

function requestResult(attrs, name) {
  let severity = name === "api_error" ? "failure" : "success";
  if (typeof attrs.success === "boolean") {
    severity = attrs.success ? "success" : "failure";
  } else if (typeof attrs.ok === "boolean") {
    severity = attrs.ok ? "success" : "failure";
  }
  const status = textOf(attrs.request_status);
  if (status !== "") {
    const lower = status.toLowerCase();
    if (["error", "failed", "failure", "cancelled", "canceled", "refused", "timeout"].includes(lower)) {
      severity = "failure";
    } else if (
      name !== "api_error" &&
      ["ok", "success", "succeeded", "completed"].includes(lower)
    ) {
      severity = "success";
    }
  }
  if (name === "api_error") {
    severity = "failure";
  } else if (attrs.error !== null && attrs.error !== undefined && attrs.error !== "") {
    severity = "failure";
  }
  const text = status !== "" && status.toLowerCase() !== severity ? `${severity} (${status})` : severity;
  return { severity, text };
}

function requestErrorText(attrs) {
  const parts = [];
  const status = attrNumber(attrs, "status_code");
  if (status !== null) {
    parts.push(`status ${status}`);
  }
  const message = textOf(attrs.error);
  if (message !== "") {
    parts.push(message);
  }
  const attempt = attrNumber(attrs, "attempt");
  if (attempt !== null) {
    parts.push(`attempt ${attempt}`);
  }
  return parts.join(", ");
}

function toolResult(attrs) {
  if (typeof attrs.success === "boolean") {
    return attrs.success ? "success" : "failure";
  }
  if (typeof attrs.ok === "boolean") {
    return attrs.ok ? "success" : "failure";
  }
  if (textOf(attrs.error_type) !== "" || textOf(attrs.error) !== "") {
    return "failure";
  }
  return "unknown";
}

function durationText(value) {
  const number = attrNumber({ duration_ms: value }, "duration_ms");
  if (number === null) {
    return { value: "unknown", unit: "" };
  }
  return { value: String(number), unit: " ms" };
}

function normalizeModel(model) {
  const source = model && typeof model === "object" ? model : {};
  return {
    now: parseDate(source.now),
    from: parseDate(source.from),
    to: parseDate(source.to),
    rawSince: parseDate(source.rawSince),
    offsetMs: serviceOffsetMinutes(source) * 60000,
    bucketSeconds: positiveNumber(source.bucketSeconds, 60),
    sessions: arrayOf(source.sessions),
    waits: arrayOf(source.waits),
    pendings: arrayOf(source.pendings),
    gaps: arrayOf(source.gaps),
    drops: arrayOf(source.drops),
  };
}

function rootDocument(root) {
  if (root && root.ownerDocument) {
    return root.ownerDocument;
  }
  if (root && typeof root.createElement === "function") {
    return root;
  }
  return typeof document === "undefined" ? null : document;
}

function resolveElement(root, selector, doc) {
  if (root && typeof root.matches === "function" && root.matches(selector)) {
    return root;
  }
  if (root && typeof root.querySelector === "function") {
    const found = root.querySelector(selector);
    if (found) {
      return found;
    }
  }
  return doc ? doc.querySelector(selector) : null;
}

function parseDate(value) {
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? null : new Date(value.getTime());
  }
  if (typeof value === "number" && Number.isFinite(value)) {
    const parsed = new Date(value);
    return Number.isNaN(parsed.getTime()) ? null : parsed;
  }
  if (typeof value === "string" && value !== "") {
    const parsed = new Date(value);
    return Number.isNaN(parsed.getTime()) ? null : parsed;
  }
  return null;
}

function timeValue(value) {
  const parsed = parseDate(value);
  return parsed ? parsed.getTime() : null;
}

function isoTime(ms) {
  return new Date(ms).toISOString();
}

function isZeroTime(value) {
  const date = parseDate(value);
  return !date || date.getUTCFullYear() <= 1;
}

function serviceOffsetMinutes(model) {
  const offset = findTimestampOffset(model, 0);
  return offset === null ? 0 : offset;
}

function findTimestampOffset(value, depth) {
  if (depth > 6 || value === null || value === undefined) {
    return null;
  }
  if (typeof value === "string") {
    return offsetFromTimestamp(value);
  }
  if (typeof value !== "object" || value instanceof Date) {
    return null;
  }
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = findTimestampOffset(item, depth + 1);
      if (found !== null) {
        return found;
      }
    }
    return null;
  }
  if (value instanceof Map || value instanceof Set) {
    return null;
  }
  for (const key of Object.keys(value)) {
    const found = findTimestampOffset(value[key], depth + 1);
    if (found !== null) {
      return found;
    }
  }
  return null;
}

function offsetFromTimestamp(value) {
  const match = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|z|[+-]\d{2}:?\d{2})$/.exec(value.trim());
  if (!match) {
    return null;
  }
  const zone = match[8];
  if (zone === "Z" || zone === "z") {
    return 0;
  }
  const sign = zone[0] === "-" ? -1 : 1;
  const digits = zone.slice(1).replace(":", "");
  return sign * (Number(digits.slice(0, 2)) * 60 + Number(digits.slice(2, 4)));
}

function startOfServiceDay(ms, offsetMs) {
  return Math.floor((ms + offsetMs) / DAY_MS) * DAY_MS - offsetMs;
}

function serviceDayKey(ms, offsetMs) {
  const local = new Date(ms + offsetMs);
  const year = String(local.getUTCFullYear()).padStart(4, "0");
  const month = String(local.getUTCMonth() + 1).padStart(2, "0");
  const day = String(local.getUTCDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

function serviceDayStartForDayKey(key, offsetMs) {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key);
  if (!match) {
    return null;
  }
  return Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3])) - offsetMs;
}

function attrNumber(attrs, key) {
  if (!attrs || typeof attrs !== "object") {
    return null;
  }
  const value = attrs[key];
  if (typeof value === "number" && Number.isFinite(value)) {
    return value;
  }
  if (typeof value === "string" && value.trim() !== "") {
    const parsed = Number(value);
    return Number.isFinite(parsed) ? parsed : null;
  }
  return null;
}

function numericValue(value) {
  const number = attrNumber({ value }, "value");
  return number === null ? 0 : number;
}

function positiveNumber(value, fallback) {
  const number = attrNumber({ value }, "value");
  return number !== null && number > 0 ? number : fallback;
}

function textOf(value) {
  if (typeof value === "string") {
    return value;
  }
  if (value === null || value === undefined) {
    return "";
  }
  return String(value);
}

function arrayOf(value) {
  return Array.isArray(value) ? value.filter((item) => item !== null && item !== undefined) : [];
}
