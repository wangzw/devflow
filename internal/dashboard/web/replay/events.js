// events.js merges replay records into chronological entries and renders them
// into the events list.

const SERVICE = "service";
const NONE = "None";
const NO_CAUSE = "No registered cause";

const EVENT_LABELS = {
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
};

const KIND_LABELS = {
  task: "Task",
  unit: "Unit",
  "work-item": "Work item",
};

const NOTE_FALLBACK_EVENTS = new Set(["returned", "unboarded", "withdrawn", "reopened"]);

const CATEGORY_ORDER = {
  event: 0,
  wait: 1,
  pending: 2,
  decision: 3,
  anomaly: 4,
};

const PART_ORDER = {
  start: 0,
  end: 1,
  raise: 0,
  resolve: 1,
  raised: 0,
  dismissed: 1,
  cleared: 2,
};

const PART_LABELS = {
  start: "Started",
  end: "Ended",
  raise: "Raised",
  resolve: "Resolved",
  raised: "Raised",
  dismissed: "Dismissed",
  cleared: "Cleared",
};

const ENTRY_NS = Symbol("entryNs");

const RFC3339_PATTERN =
  /^(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|z|[+-]\d{2}:?\d{2})$/;

/**
 * buildEntries merges events, wait starts and ends, pending raises and
 * resolutions, decisions, and anomaly raises, dismissals and clears for the
 * replay range. It keeps entries whose display time is in [from, to) and not
 * later than timeMs; when timeMs is missing the current time is from. Entries
 * sorted by display time, category, id and part, and when session is non-empty
 * only entries attributed to that session remain.
 */
export function buildEntries(model, timeMs, session) {
  const value = isObject(model) ? model : {};
  const fromMoment = parseMoment(value.from);
  const toMoment = parseMoment(value.to);
  if (!fromMoment || !toMoment || toMoment.ns <= fromMoment.ns) {
    return [];
  }
  const currentMoment = resolveCurrentMoment(timeMs, fromMoment);
  const entries = [
    ...collectEvents(value.events),
    ...collectWaits(value.waits),
    ...collectPendings(value.pendings),
    ...collectDecisionsAndAnomalies(
      value.decisions,
      value.anomalies,
      fromMoment,
      toMoment,
      currentMoment,
    ),
  ];

  const filterSession = textOf(session);
  const filtered = entries.filter((entry) => {
    const ns = entry[ENTRY_NS];
    if (ns < fromMoment.ns || ns >= toMoment.ns || ns > currentMoment.ns) {
      return false;
    }
    if (filterSession !== "") {
      return entry.sessions.includes(filterSession);
    }
    return true;
  });

  filtered.sort(compareEntries);
  return filtered;
}

/**
 * renderEvents replaces the children of root with one article per entry from
 * buildEntries for the given model, time and session, and returns those
 * entries. root may be an element or a selector; missing roots skip rendering.
 */
export function renderEvents(root, model, timeMs, session) {
  const container = resolveRoot(root);
  const entries = buildEntries(model, timeMs, session);
  if (!container) {
    return entries;
  }
  container.replaceChildren(...entries.map(renderEntry));
  return entries;
}

function collectEvents(rawEvents) {
  const out = [];
  for (const event of Array.isArray(rawEvents) ? rawEvents : []) {
    if (!isObject(event)) {
      continue;
    }
    const display = firstMoment(event.display_at, event.occurred_at, event.at);
    if (!display) {
      continue;
    }
    const atMoment = parseMoment(event.at);
    const occurredMoment = parseMoment(event.occurred_at);
    const backfilled =
      Boolean(event.backfilled) ||
      (occurredMoment !== null && atMoment !== null && occurredMoment.ns < atMoment.ns);
    const who = singleSession(event.by);
    out.push(
      makeEntry({
        kind: "event",
        id: event.id,
        time: display,
        session: who.session,
        sessions: who.sessions,
        action: eventLabel(event.event),
        item: itemText(event.item),
        reason: eventReason(event),
        causes: formatCauses(event.causes),
        backfilled,
      }),
    );
  }
  return out;
}

function collectWaits(rawWaits) {
  const out = [];
  for (const wait of Array.isArray(rawWaits) ? rawWaits : []) {
    if (!isObject(wait)) {
      continue;
    }
    const phrase = waitPhrase(wait);
    const target = waitTarget(wait);
    const item = isObject(wait.item) ? itemText(wait.item) : "";
    const reason = nonEmpty(wait.reason) || NONE;
    const startMoment = firstMoment(wait.start_occurred_at, wait.started_at);
    if (startMoment) {
      const who = singleSession(wait.started_by);
      out.push(
        makeEntry({
          kind: "wait",
          id: wait.id,
          time: startMoment,
          session: who.session,
          sessions: who.sessions,
          action: "Waiting",
          part: "start",
          item,
          reason,
          waitKind: phrase,
          waitTarget: target,
        }),
      );
    }
    const endMoment = firstMoment(wait.end_occurred_at, wait.ended_at);
    if (endMoment) {
      const endedBy = textOf(wait.ended_by);
      const endRaw =
        endedBy !== "" && endedBy !== SERVICE ? endedBy : textOf(wait.started_by);
      const who = singleSession(endRaw);
      out.push(
        makeEntry({
          kind: "wait",
          id: wait.id,
          time: endMoment,
          session: who.session,
          sessions: who.sessions,
          action: "Waiting",
          part: "end",
          item,
          reason,
          waitKind: phrase,
          waitTarget: target,
        }),
      );
    }
  }
  return out;
}

function collectPendings(rawPendings) {
  const out = [];
  for (const pending of Array.isArray(rawPendings) ? rawPendings : []) {
    if (!isObject(pending)) {
      continue;
    }
    const item = itemText(pending.item);
    const raiseMoment = firstMoment(pending.raised_at, pending.at);
    if (raiseMoment) {
      const who = singleSession(pending.by ?? pending.raised_by);
      out.push(
        makeEntry({
          kind: "pending",
          id: pending.id,
          time: raiseMoment,
          session: who.session,
          sessions: who.sessions,
          action: "Pending",
          part: "raise",
          item,
          text: nonEmpty(pending.question) || NONE,
          reason: NONE,
        }),
      );
    }
    const resolveMoment = firstMoment(pending.resolved_at);
    if (resolveMoment) {
      const who = singleSession(pending.resolved_by);
      out.push(
        makeEntry({
          kind: "pending",
          id: pending.id,
          time: resolveMoment,
          session: who.session,
          sessions: who.sessions,
          action: "Pending",
          part: "resolve",
          item,
          text: nonEmpty(pending.resolution) || NONE,
          reason: NONE,
        }),
      );
    }
  }
  return out;
}

function collectDecisionsAndAnomalies(
  rawDecisions,
  rawAnomalies,
  fromMoment,
  toMoment,
  currentMoment,
) {
  const out = [];
  const anomalies = (Array.isArray(rawAnomalies) ? rawAnomalies : []).filter(isObject);
  const decisions = (Array.isArray(rawDecisions) ? rawDecisions : []).filter(isObject);
  const decisionByID = new Map();
  for (const decision of decisions) {
    if (decision.id !== null && decision.id !== undefined) {
      decisionByID.set(idKey(decision.id), decision);
    }
  }
  const dismissDecisionKeys = new Set();
  for (const anomaly of anomalies) {
    if (hasDecisionRef(anomaly.dismiss_decision)) {
      dismissDecisionKeys.add(idKey(anomaly.dismiss_decision));
    }
  }

  for (const decision of decisions) {
    if (decision.id !== null && decision.id !== undefined &&
      dismissDecisionKeys.has(idKey(decision.id))) {
      continue;
    }
    const moment = firstMoment(decision.at);
    if (!moment) {
      continue;
    }
    const who = singleSession(decision.by);
    out.push(
      makeEntry({
        kind: "decision",
        id: decision.id,
        time: moment,
        session: who.session,
        sessions: who.sessions,
        action: "Decision",
        item: itemText(decision.item),
        text: decisionText(decision),
        reason: nonEmpty(decision.reason) || NONE,
      }),
    );
  }

  for (const anomaly of anomalies) {
    const who = recipientsAttribution(anomaly.recipients);
    const action = anomalyAction([anomaly]);
    const item = itemText(anomaly.item);
    const text = nonEmpty(anomaly.text) || NONE;
    const raisedMoment = firstMoment(anomaly.raised_at);
    if (raisedMoment) {
      out.push(
        makeEntry({
          kind: "anomaly",
          id: anomaly.id,
          time: raisedMoment,
          session: who.session,
          sessions: who.sessions,
          action,
          part: "raised",
          item,
          text,
          reason: NONE,
        }),
      );
    }
    const clearedMoment = firstMoment(anomaly.cleared_at);
    if (clearedMoment) {
      out.push(
        makeEntry({
          kind: "anomaly",
          id: anomaly.id,
          time: clearedMoment,
          session: who.session,
          sessions: who.sessions,
          action,
          part: "cleared",
          item,
          text,
          reason: NONE,
        }),
      );
    }
  }

  const groups = new Map();
  for (const anomaly of anomalies) {
    if (!hasDecisionRef(anomaly.dismiss_decision)) {
      continue;
    }
    const dismissedMoment = firstMoment(anomaly.dismissed_at);
    if (
      !dismissedMoment ||
      dismissedMoment.ns < fromMoment.ns ||
      dismissedMoment.ns >= toMoment.ns ||
      dismissedMoment.ns > currentMoment.ns
    ) {
      continue;
    }
    const key = idKey(anomaly.dismiss_decision);
    const list = groups.get(key);
    if (list) {
      list.push(anomaly);
    } else {
      groups.set(key, [anomaly]);
    }
  }

  const handled = new Set();
  for (const [key, group] of groups) {
    const sorted = group.slice().sort((left, right) => compareIDs(left.id, right.id));
    for (const anomaly of sorted) {
      handled.add(anomaly);
    }
    const decision = decisionByID.get(key);
    if (sorted.length === 1) {
      const anomaly = sorted[0];
      const moment = firstMoment(anomaly.dismissed_at);
      const who = recipientsAttribution(anomaly.recipients);
      out.push(
        makeEntry({
          kind: "anomaly",
          id: anomaly.id,
          time: moment,
          session: who.session,
          sessions: who.sessions,
          action: anomalyAction([anomaly]),
          part: "dismissed",
          item: itemText(anomaly.item),
          text: nonEmpty(anomaly.text) || NONE,
          reason: dismissReason(decision, [anomaly]),
        }),
      );
      continue;
    }
    const decisionMoment = decision ? firstMoment(decision.at) : null;
    let moment = decisionMoment;
    if (!moment) {
      moment = firstMoment(sorted[0].dismissed_at);
      for (const anomaly of sorted.slice(1)) {
        const candidate = firstMoment(anomaly.dismissed_at);
        if (candidate && candidate.ns < moment.ns) {
          moment = candidate;
        }
      }
    }
    out.push(
      makeEntry({
        kind: "anomaly",
        id: sorted[0].id,
        time: moment,
        ...recipientsAttribution(unionRecipients(sorted)),
        action: anomalyAction(sorted),
        part: "dismissed",
        item: mergedItems(sorted),
        text: mergedTexts(sorted),
        reason: dismissReason(decision, sorted),
      }),
    );
  }

  for (const anomaly of anomalies) {
    if (handled.has(anomaly)) {
      continue;
    }
    const dismissedMoment = firstMoment(anomaly.dismissed_at);
    if (!dismissedMoment) {
      continue;
    }
    const decision = hasDecisionRef(anomaly.dismiss_decision)
      ? decisionByID.get(idKey(anomaly.dismiss_decision))
      : null;
    const who = recipientsAttribution(anomaly.recipients);
    out.push(
      makeEntry({
        kind: "anomaly",
        id: anomaly.id,
        time: dismissedMoment,
        session: who.session,
        sessions: who.sessions,
        action: anomalyAction([anomaly]),
        part: "dismissed",
        item: itemText(anomaly.item),
        text: nonEmpty(anomaly.text) || NONE,
        reason: dismissReason(decision, [anomaly]),
      }),
    );
  }

  return out;
}

function makeEntry(fields) {
  const entry = {
    kind: fields.kind,
    id: fields.id,
    at: fields.time.raw,
    atMs: fields.time.ms,
    session: fields.session,
    sessions: fields.sessions,
    action: fields.action,
    item: fields.item ?? "",
    reason: fields.reason ?? NONE,
    causes: fields.causes ?? "",
    text: fields.text ?? "",
    waitKind: fields.waitKind ?? "",
    waitTarget: fields.waitTarget ?? "",
    part: fields.part ?? "",
    backfilled: Boolean(fields.backfilled),
  };
  entry[ENTRY_NS] = fields.time.ns;
  return entry;
}

function compareEntries(left, right) {
  const leftNs = left[ENTRY_NS];
  const rightNs = right[ENTRY_NS];
  if (leftNs !== rightNs) {
    return leftNs < rightNs ? -1 : 1;
  }
  const category =
    (CATEGORY_ORDER[left.kind] ?? 99) - (CATEGORY_ORDER[right.kind] ?? 99);
  if (category !== 0) {
    return category;
  }
  const idOrder = compareIDs(left.id, right.id);
  if (idOrder !== 0) {
    return idOrder;
  }
  return (PART_ORDER[left.part] ?? 0) - (PART_ORDER[right.part] ?? 0);
}

function compareIDs(left, right) {
  const a = Number(left);
  const b = Number(right);
  if (Number.isFinite(a) && Number.isFinite(b)) {
    return a === b ? 0 : a < b ? -1 : 1;
  }
  const sa = textOf(left);
  const sb = textOf(right);
  return sa === sb ? 0 : sa < sb ? -1 : 1;
}

function eventLabel(event) {
  const name = textOf(event);
  return Object.prototype.hasOwnProperty.call(EVENT_LABELS, name)
    ? EVENT_LABELS[name]
    : name;
}

function eventReason(event) {
  let reason = textOf(event.reason);
  if (reason === "" && NOTE_FALLBACK_EVENTS.has(textOf(event.event))) {
    reason = textOf(event.note);
  }
  return reason === "" ? NONE : reason;
}

function formatCauses(causes) {
  const list = (Array.isArray(causes) ? causes : []).filter(isObject);
  if (list.length === 0) {
    return NO_CAUSE;
  }
  const parts = list.map((cause) => {
    let text = textOf(cause.text);
    if (text === "") {
      const kind = textOf(cause.kind);
      const id = textOf(cause.id);
      text = [kind, id].filter((piece) => piece !== "").join(" ");
    }
    if (text === "") {
      text = "Cause";
    }
    return cause.deleted ? `${text} (deleted)` : text;
  });
  return parts.join("; ");
}

function itemText(item) {
  if (!isObject(item)) {
    return "No item";
  }
  const kind = KIND_LABELS[item.kind] || textOf(item.kind) || "Item";
  const pieces = [kind];
  const id = textOf(item.id);
  if (id !== "") {
    pieces.push(id);
  }
  const title = textOf(item.title);
  if (title !== "") {
    pieces.push(title);
  }
  const issue = textOf(item.issue);
  if (issue !== "") {
    pieces.push(issue);
  }
  return pieces.join(" ");
}

function waitPhrase(wait) {
  const kind = textOf(wait.kind);
  if (kind === "answer") {
    return `Waiting for an answer from ${nonEmpty(wait.waited_session) || "No session"}`;
  }
  if (kind === "load") {
    return "Waiting for machine load";
  }
  if (kind === "conflict") {
    return `Waiting because of a conflict with ${itemText(wait.waited_item)}`;
  }
  if (kind === "external") {
    return "Waiting for an external condition";
  }
  return `Waiting (${nonEmpty(wait.kind) || "unknown kind"})`;
}

function waitTarget(wait) {
  const kind = textOf(wait.kind);
  if (kind === "answer") {
    return nonEmpty(wait.waited_session) || "No session";
  }
  if (kind === "conflict") {
    return itemText(wait.waited_item);
  }
  return "";
}

function decisionText(decision) {
  const question = nonEmpty(decision.question);
  const choice = nonEmpty(decision.choice);
  if (question !== "" && choice !== "") {
    return `${question}: ${choice}`;
  }
  if (choice !== "") {
    return choice;
  }
  return question !== "" ? question : NONE;
}

function anomalyAction(anomalies) {
  const kinds = [];
  for (const anomaly of anomalies) {
    const kind = textOf(anomaly.kind);
    if (kind !== "" && !kinds.includes(kind)) {
      kinds.push(kind);
    }
  }
  return kinds.length === 0 ? "Anomaly" : kinds.join(", ");
}

function dismissReason(decision, anomalies) {
  if (decision && nonEmpty(decision.reason) !== "") {
    return nonEmpty(decision.reason);
  }
  for (const anomaly of anomalies) {
    const reason = nonEmpty(anomaly.dismiss_reason);
    if (reason !== "") {
      return reason;
    }
  }
  return NONE;
}

function unionRecipients(anomalies) {
  const names = [];
  for (const anomaly of anomalies) {
    for (const raw of Array.isArray(anomaly.recipients) ? anomaly.recipients : []) {
      const name = textOf(raw);
      if (name !== "" && !names.includes(name)) {
        names.push(name);
      }
    }
  }
  return names;
}

function mergedTexts(anomalies) {
  const texts = anomalies.map((anomaly) => {
    const text = nonEmpty(anomaly.text);
    return text !== "" ? text : textOf(anomaly.kind) || NONE;
  });
  return texts.length === 0 ? NONE : texts.join("; ");
}

function mergedItems(anomalies) {
  const items = [];
  for (const anomaly of anomalies) {
    if (!isObject(anomaly.item)) {
      continue;
    }
    const text = itemText(anomaly.item);
    if (!items.includes(text)) {
      items.push(text);
    }
  }
  return items.length === 0 ? "No item" : items.join("; ");
}

function singleSession(value) {
  const name = textOf(value);
  if (name === "" || name === SERVICE) {
    return { session: SERVICE, sessions: [] };
  }
  return { session: name, sessions: [name] };
}

function recipientsAttribution(rawRecipients) {
  const names = [];
  for (const raw of Array.isArray(rawRecipients) ? rawRecipients : []) {
    const name = textOf(raw);
    if (name !== "" && !names.includes(name)) {
      names.push(name);
    }
  }
  if (names.length === 0) {
    return { session: NONE, sessions: [] };
  }
  return {
    session: names.join(", "),
    sessions: names.filter((name) => name !== SERVICE),
  };
}

function hasDecisionRef(value) {
  return value !== null && value !== undefined && value !== "" && Number(value) !== 0;
}

function idKey(value) {
  return String(value);
}

function parseMoment(value) {
  if (value instanceof Date) {
    const ms = value.getTime();
    if (!Number.isFinite(ms)) {
      return null;
    }
    return {
      ms,
      ns: BigInt(ms) * 1_000_000n,
      raw: value.toISOString(),
      display: formatLocalTime(ms),
    };
  }
  if (typeof value === "number") {
    if (!Number.isFinite(value)) {
      return null;
    }
    const whole = Math.trunc(value);
    const ns = BigInt(whole) * 1_000_000n +
      BigInt(Math.round((value - whole) * 1_000_000));
    return {
      ms: value,
      ns,
      raw: new Date(value).toISOString(),
      display: formatLocalTime(value),
    };
  }
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  if (trimmed === "") {
    return null;
  }
  const match = RFC3339_PATTERN.exec(trimmed);
  if (match) {
    const year = Number(match[1]);
    const month = Number(match[2]);
    const day = Number(match[3]);
    const hour = Number(match[4]);
    const minute = Number(match[5]);
    const second = match[6] === undefined ? 0 : Number(match[6]);
    const fractionDigits = match[7] ?? "";
    const fractionNs =
      fractionDigits === "" ? 0n : BigInt((fractionDigits + "000000000").slice(0, 9));
    const zone = match[8];
    let offsetMinutes = 0;
    if (zone !== "Z" && zone !== "z") {
      const sign = zone[0] === "-" ? -1 : 1;
      const digits = zone.slice(1).replace(":", "");
      offsetMinutes = sign * (Number(digits.slice(0, 2)) * 60 + Number(digits.slice(2, 4)));
    }
    const date = new Date(0);
    date.setUTCFullYear(year, month - 1, day);
    date.setUTCHours(hour, minute, second, 0);
    const baseMs = date.getTime() - offsetMinutes * 60000;
    const ms = baseMs + Number(fractionNs / 1_000_000n);
    const seconds = match[6] === undefined ? "00" : match[6];
    return {
      ms,
      ns: BigInt(baseMs) * 1_000_000n + fractionNs,
      raw: trimmed,
      display: `${match[1]}-${match[2]}-${match[3]} ${match[4]}:${match[5]}:${seconds}`,
    };
  }
  const parsed = new Date(trimmed);
  if (Number.isNaN(parsed.getTime())) {
    return null;
  }
  const ms = parsed.getTime();
  return {
    ms,
    ns: BigInt(ms) * 1_000_000n,
    raw: trimmed,
    display: formatLocalTime(ms),
  };
}

function firstMoment(...values) {
  for (const value of values) {
    const parsed = parseMoment(value);
    if (parsed) {
      return parsed;
    }
  }
  return null;
}

function resolveCurrentMoment(timeMs, fromMoment) {
  if (timeMs instanceof Date) {
    return parseMoment(timeMs) || fromMoment;
  }
  if (typeof timeMs === "number") {
    if (!Number.isFinite(timeMs) || (timeMs <= 0 && fromMoment.ms > 0)) {
      return fromMoment;
    }
    return parseMoment(timeMs) || fromMoment;
  }
  if (typeof timeMs === "string" && timeMs.trim() !== "") {
    return parseMoment(timeMs) || fromMoment;
  }
  return fromMoment;
}

function formatLocalTime(ms) {
  const date = new Date(ms);
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ` +
    `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())}`;
}

function pad2(value) {
  return String(value).padStart(2, "0");
}

function displayTimeText(raw) {
  const parsed = parseMoment(raw);
  return parsed ? parsed.display : textOf(raw);
}

function renderEntry(entry) {
  const article = document.createElement("article");
  article.className = "replay-entry";
  article.dataset.kind = entry.kind;
  article.dataset.id = textOf(entry.id);
  article.dataset.at = entry.at;
  appendField(article, "time", displayTimeText(entry.at));
  appendField(article, "session", entry.session);
  appendField(article, "action", entry.action);
  if (entry.part !== "") {
    appendPart(article, entry.part);
  }
  if (entry.kind === "event") {
    appendField(article, "item", entry.item);
    appendField(article, "reason", entry.reason);
    appendField(article, "causes", entry.causes);
    if (entry.backfilled) {
      appendBackfilled(article);
    }
  } else if (entry.kind === "wait") {
    if (entry.item !== "") {
      appendField(article, "item", entry.item);
    }
    appendField(article, "wait-kind", entry.waitKind);
    if (entry.waitTarget !== "") {
      appendField(article, "wait-target", entry.waitTarget);
    }
    appendField(article, "reason", entry.reason);
  } else if (entry.kind === "pending" || entry.kind === "decision" ||
    entry.kind === "anomaly") {
    appendField(article, "item", entry.item);
    appendField(article, "text", entry.text);
    appendField(article, "reason", entry.reason);
  }
  return article;
}

function appendField(parent, name, text) {
  const span = document.createElement("span");
  span.dataset.field = name;
  span.textContent = text;
  parent.append(span);
}

function appendPart(parent, part) {
  const span = document.createElement("span");
  span.dataset.part = part;
  span.textContent = PART_LABELS[part] || part;
  parent.append(span);
}

function appendBackfilled(parent) {
  const span = document.createElement("span");
  span.dataset.backfilled = "true";
  span.textContent = "Backfilled";
  parent.append(span);
}

function resolveRoot(root) {
  if (typeof root === "string") {
    return document.querySelector(root);
  }
  if (root && typeof root === "object" && typeof root.replaceChildren === "function") {
    return root;
  }
  return null;
}

function textOf(value) {
  if (value === null || value === undefined) {
    return "";
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? String(value) : "";
  }
  return String(value);
}

function nonEmpty(value) {
  return textOf(value);
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
