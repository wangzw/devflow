// Stats view. Normalizes the collected stats data without touching the DOM,
// then builds the project comparison, selected project panel and chart shells.
// Chart geometry and tables stay in /shared/charts.js.

import { t, tn, locale } from "/shared/i18n.js";
import { compact, daysPicker, daysValue, disclosure, dur, empty, h, num, panel, raw } from "/shared/ui.js";
import { dataTable, dailyColumns, dailyLine, formatExactCount, formatShare, rankingBars, sparkline } from "/shared/charts.js";

const STATS_WINDOW_KEY = "stats-window";
const STATS_WINDOW_DAYS = [1, 7, 30];
const DEFAULT_WINDOW_DAYS = 1;

const METHOD_KEYS = [
  "Phase durations and returns count ended items in that window" +
    ". Units count Landed and Completed; work items and tasks count Completed only. Withdrawn and unfinished items are excluded.",
  "Token usage counts linked agent requests attributed to the project, plus main-session and unlinked subagent tokens of the project's sessions, grouped by local calendar day.",
  "CI duration is the merge train check time: each merge segment counts once, from the earliest start to the latest end of its first check attempt, grouped by the local calendar day it ended.",
  "Reported content is the current snapshot and has no history.",
];

const PHASE_KIND_ORDER = ["unit", "work-item", "task"];
const PHASE_KIND_LABELS = {
  unit: "Unit",
  "work-item": "Work item",
  task: "Task",
};
const DAY_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const DAY_MS = 86400000;
const DURATION_TREND_FIELDS = ["median_seconds", "count"];
const TOKEN_CLASSES = [
  { field: "input", property: "input", labelKey: "Input" },
  { field: "output", property: "output", labelKey: "Output" },
  { field: "cache_read", property: "cacheRead", labelKey: "Cache read" },
  { field: "cache_creation", property: "cacheCreation", labelKey: "Cache creation" },
];
const TOKEN_ATTRIBUTIONS = [
  { field: "attributed", labelKey: "Attributed" },
  { field: "mainSessions", labelKey: "Main sessions" },
  { field: "unlinkedSubagents", labelKey: "Unlinked subagents" },
];

const OUTCOME_CHARTS = [
  { field: "units_landed", property: "unitsLanded", titleKey: "Units landed" },
  { field: "units_completed", property: "unitsCompleted", titleKey: "Units completed" },
  { field: "work_items_completed", property: "workItemsCompleted", titleKey: "Work items completed" },
  { field: "tasks_completed", property: "tasksCompleted", titleKey: "Tasks completed" },
];

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

const ownProperty = Object.getOwnPropertyDescriptor;

function hasOwn(object, key) {
  return ownProperty(object, key) !== undefined;
}

function text(value) {
  if (typeof value === "string") {
    return value;
  }
  if (value === null || value === undefined) {
    return "";
  }
  return String(value);
}

function compareText(left, right) {
  const a = text(left);
  const b = text(right);
  if (a === b) {
    return 0;
  }
  return a < b ? -1 : 1;
}

function sameProject(left, right) {
  return text(left).toLowerCase() === text(right).toLowerCase();
}

function numericField(object, key) {
  if (!isObject(object) || !hasOwn(object, key)) {
    return null;
  }
  const value = object[key];
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : null;
  }
  if (typeof value === "string" && value.trim() !== "") {
    const number = Number(value);
    return Number.isFinite(number) ? number : null;
  }
  return null;
}

function parseCalendarDate(value) {
  if (typeof value !== "string") {
    return null;
  }
  const match = DAY_RE.exec(value);
  if (!match) {
    return null;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const time = Date.UTC(year, month - 1, day);
  const check = new Date(time);
  if (
    check.getUTCFullYear() !== year ||
    check.getUTCMonth() !== month - 1 ||
    check.getUTCDate() !== day
  ) {
    return null;
  }
  return value;
}

function normalizeTrendRows(trend, fields) {
  if (!Array.isArray(trend)) {
    return [];
  }
  const rows = [];
  for (const point of trend) {
    if (!isObject(point)) {
      continue;
    }
    const date = parseCalendarDate(point.date);
    if (date === null) {
      continue;
    }
    const row = { date };
    for (const field of fields) {
      row[field] = numericField(point, field);
    }
    rows.push(row);
  }
  rows.sort((left, right) => compareText(left.date, right.date));
  return rows;
}

function windowDates(range) {
  const dates = [];
  const last = Date.parse(`${range.last}T00:00:00Z`);
  for (let time = Date.parse(`${range.first}T00:00:00Z`); time <= last; time += DAY_MS) {
    dates.push(new Date(time).toISOString().slice(0, 10));
  }
  return dates;
}

// The daily charts and sparklines place points by array index, so a trend that
// only lists days with records gets a null row for each other day in range.
function fillWindowDays(rows, range, fields) {
  if (range === null || rows.length === 0) {
    return rows;
  }
  const filled = [];
  let next = 0;
  for (const date of windowDates(range)) {
    while (next < rows.length && compareText(rows[next].date, date) < 0) {
      filled.push(rows[next]);
      next += 1;
    }
    if (next < rows.length && rows[next].date === date) {
      while (next < rows.length && rows[next].date === date) {
        filled.push(rows[next]);
        next += 1;
      }
      continue;
    }
    const row = { date };
    for (const field of fields) {
      row[field] = null;
    }
    filled.push(row);
  }
  return filled.concat(rows.slice(next));
}

function trendDateRange(trend) {
  if (!Array.isArray(trend)) {
    return null;
  }
  const dates = [];
  for (const point of trend) {
    if (!isObject(point)) {
      continue;
    }
    const date = parseCalendarDate(point.date);
    if (date !== null) {
      dates.push(date);
    }
  }
  if (dates.length === 0) {
    return null;
  }
  dates.sort(compareText);
  return { first: dates[0], last: dates[dates.length - 1] };
}

function projectWindow(entry) {
  for (const field of ["outcomes", "returned", "tokens"]) {
    const value = entry && entry[field];
    if (!isObject(value)) {
      continue;
    }
    const range = trendDateRange(value.trend);
    if (range !== null) {
      return range;
    }
  }
  return null;
}

function windowDaysOf(ctx) {
  return daysValue(ctx && ctx.ui, STATS_WINDOW_KEY, STATS_WINDOW_DAYS, DEFAULT_WINDOW_DAYS);
}

// The 30 day window is the entry itself; the other windows sit in entry.windows.
function windowEntry(entry, days) {
  if (days === 30) {
    return entry;
  }
  const windows = isObject(entry && entry.windows) ? entry.windows : null;
  const value = windows !== null ? windows[`${days}d`] : null;
  return { project: entry && entry.project, ...(isObject(value) ? value : {}) };
}

function methodParagraphs(days) {
  const first =
    days === 1
      ? t("All statistics use today, the current local calendar day, from 00:00 through the end of the day.")
      : t(
          "All statistics use the last {n} local calendar days, from 00:00 on the first day through the end of today.",
          { n: String(days) },
        );
  return [first, ...METHOD_KEYS.map((key) => t(key))];
}

function windowNote(days) {
  return days === 1 ? t("today") : t("last {n} days", { n: String(days) });
}

function formatWindow(range, days) {
  if (range === null) {
    return days === 1
      ? t("Today (local calendar day)")
      : t("Last {n} local calendar days", { n: String(days) });
  }
  if (days === 1) {
    return t("Window: {first} (today, local calendar day)", { first: range.first });
  }
  return t("Window: {first} to {last} (last {n} local calendar days)", {
    first: range.first,
    last: range.last,
    n: String(days),
  });
}

function formatDateRange(range) {
  if (range === null) {
    return t("Date range: None");
  }
  return t("Date range: {first} to {last}", {
    first: range.first,
    last: range.last,
  });
}

function kindLabel(kind) {
  if (hasOwn(PHASE_KIND_LABELS, kind)) {
    return t(PHASE_KIND_LABELS[kind]);
  }
  return kind !== "" ? kind : t("Unknown");
}

function kindSort(kind) {
  const index = PHASE_KIND_ORDER.indexOf(kind);
  return index === -1 ? PHASE_KIND_ORDER.length : index;
}

function phaseTransition(phase) {
  const fromLabel = text(phase && phase.from_label);
  const toLabel = text(phase && phase.to_label);
  const from = fromLabel !== "" ? t(fromLabel) : text(phase && phase.from);
  const to = toLabel !== "" ? t(toLabel) : text(phase && phase.to);
  if (from !== "" && to !== "") {
    return `${from} → ${to}`;
  }
  if (from === "") {
    return to;
  }
  return from;
}

function phaseLabel(phase) {
  const detail = phaseTransition(phase);
  return detail === "" ? kindLabel(text(phase && phase.kind)) : detail;
}

function shortDate(date) {
  const value = text(date);
  return /^\d{4}-\d{2}-\d{2}$/.test(value) ? value.slice(5) : value;
}

function fixCompactUnits(value) {
  return locale() === "zh" ? value.replace(/([亿万])\s+个/g, "$1个") : value;
}

function mutedCaption(phrase) {
  return { before: "", value: "", after: text(phrase) };
}

// Splits the localized phrase around its value so the caption can emphasize
// the value and mute the rest, as the shared daily chart caption does.
function valueCaption(key, field, value, date) {
  const marker = "\u0000";
  const phrase = t(key, { [field]: marker });
  const at = phrase.indexOf(marker);
  const suffix = date === undefined ? "" : ` · ${shortDate(date)}`;
  if (at < 0) {
    return mutedCaption(`${t(key, { [field]: value })}${suffix}`);
  }
  let after = phrase.slice(at + marker.length);
  if (locale() === "zh" && /[亿万]$/.test(value)) {
    after = after.replace(/^\s+(?=个)/, "");
  }
  return { before: phrase.slice(0, at), value, after: `${after}${suffix}` };
}

function noRecordsCaption() {
  return mutedCaption(t("No records"));
}

// The Chinese measure word follows what is counted, so items and returns use
// different message keys that read the same in English.
function countPerDayCaption(latest, field) {
  if (latest === null) {
    return noRecordsCaption();
  }
  const key = field === "returns" ? "{returns} per day" : "{items} per day";
  return valueCaption(key, field, formatExactCount(latest.value), latest.date);
}

function countTooltip(date, value) {
  return t("{date}: {value}", {
    date,
    value: value === null ? t("None") : formatExactCount(value),
  });
}

function durationCaption(latest) {
  if (latest === null) {
    return noRecordsCaption();
  }
  return valueCaption("{value} median", "value", dur(latest.value), latest.date);
}

// Old snapshots may omit phase.name; keep the legacy key fallbacks unique so
// the daily chart and its Data table never collide.
function phaseChartKey(project, phase, index) {
  const kind = text(phase && phase.kind);
  const name = text(phase && phase.name);
  if (name !== "") {
    return `chart:${project}:phase:${kind}:${name}`;
  }
  const from = text(phase && phase.from);
  const to = text(phase && phase.to);
  if (from !== "" || to !== "") {
    if (to !== "") {
      return `chart:${project}:phase:${kind}:${from}..${to}`;
    }
    return `chart:${project}:phase:${kind}:${from}:${index}`;
  }
  return `chart:${project}:phase:${kind}:${index}`;
}

function phaseFallbackName(phase, index) {
  const name = text(phase && phase.name);
  if (name !== "") {
    return name;
  }
  const from = text(phase && phase.from);
  const to = text(phase && phase.to);
  if (from !== "" || to !== "") {
    if (to !== "") {
      return `${from}..${to}`;
    }
    return `${from}:${index}`;
  }
  return String(index);
}

function uniqueChartKey(base, used) {
  let key = base;
  let suffix = 2;
  while (used.has(key)) {
    key = `${base}:${suffix}`;
    suffix += 1;
  }
  used.add(key);
  return key;
}

function groupPhaseEntries(phases, project, range) {
  if (!Array.isArray(phases)) {
    return { available: false, groups: [], items: [] };
  }
  const entries = [];
  phases.forEach((phase, index) => {
    if (!isObject(phase)) {
      return;
    }
    const kind = text(phase.kind);
    const name = text(phase.name);
    const transition = phaseTransition(phase);
    const fallbackName = phaseFallbackName(phase, index);
    entries.push({
      kind,
      kindLabel: kindLabel(kind),
      name,
      fallbackName,
      sparkName: transition !== "" ? transition : name !== "" ? name : fallbackName,
      transition,
      from: text(phase.from),
      to: text(phase.to),
      fromLabel: text(phase.from_label),
      toLabel: text(phase.to_label),
      label: phaseLabel(phase),
      medianSeconds: numericField(phase, "median_seconds"),
      count: numericField(phase, "count"),
      trend: fillWindowDays(normalizeTrendRows(phase.trend, DURATION_TREND_FIELDS), range, DURATION_TREND_FIELDS),
      baseKey: phaseChartKey(project, phase, index),
      index,
    });
  });
  const byKind = new Map();
  for (const entry of entries) {
    if (!byKind.has(entry.kind)) {
      byKind.set(entry.kind, { kind: entry.kind, label: entry.kindLabel, items: [] });
    }
    byKind.get(entry.kind).items.push(entry);
  }
  const groups = Array.from(byKind.values());
  groups.sort((left, right) => kindSort(left.kind) - kindSort(right.kind) || compareText(left.kind, right.kind));
  const used = new Set();
  for (const group of groups) {
    group.items.sort((left, right) => {
      const leftMedian = left.medianSeconds === null ? -Infinity : left.medianSeconds;
      const rightMedian = right.medianSeconds === null ? -Infinity : right.medianSeconds;
      if (leftMedian !== rightMedian) {
        return rightMedian - leftMedian;
      }
      const leftCount = left.count === null ? -Infinity : left.count;
      const rightCount = right.count === null ? -Infinity : right.count;
      if (leftCount !== rightCount) {
        return rightCount - leftCount;
      }
      return compareText(left.name !== "" ? left.name : left.fallbackName, right.name !== "" ? right.name : right.fallbackName);
    });
    for (const item of group.items) {
      item.key = uniqueChartKey(item.baseKey, used);
      const prefix = `chart:${project}:phase:`;
      item.phaseKey = item.key.startsWith(prefix) ? item.key.slice(prefix.length) : item.key;
    }
  }
  return {
    available: true,
    groups,
    items: groups.flatMap((group) => group.items),
  };
}

function normalizeOutcomes(entry) {
  const outcomes = isObject(entry && entry.outcomes) ? entry.outcomes : null;
  const trend = normalizeTrendRows(outcomes && outcomes.trend, [
    "units_landed",
    "units_completed",
    "work_items_completed",
    "tasks_completed",
  ]);
  const unitsLanded = numericField(outcomes, "units_landed");
  const unitsCompleted = numericField(outcomes, "units_completed");
  return {
    available: outcomes !== null,
    trendAvailable: Array.isArray(outcomes && outcomes.trend),
    unitsLanded,
    unitsCompleted,
    unitsFinished: unitsLanded !== null && unitsCompleted !== null ? unitsLanded + unitsCompleted : null,
    workItemsCompleted: numericField(outcomes, "work_items_completed"),
    tasksCompleted: numericField(outcomes, "tasks_completed"),
    trend,
    unitsFinishedTrend: trend.map((row) => ({
      date: row.date,
      value:
        row.units_landed !== null && row.units_completed !== null
          ? row.units_landed + row.units_completed
          : null,
    })),
    workItemsCompletedTrend: trend.map((row) => ({ date: row.date, value: row.work_items_completed })),
    tasksCompletedTrend: trend.map((row) => ({ date: row.date, value: row.tasks_completed })),
  };
}

function normalizeReturned(entry) {
  const returned = isObject(entry && entry.returned) ? entry.returned : null;
  const count = numericField(returned, "count");
  const trend = normalizeTrendRows(returned && returned.trend, ["count"]);
  return {
    available: count !== null,
    trendAvailable: Array.isArray(returned && returned.trend),
    count,
    trend,
  };
}

function normalizeCI(entry, range) {
  const ci = isObject(entry && entry.ci) ? entry.ci : null;
  const trend = ci
    ? fillWindowDays(normalizeTrendRows(ci.trend, DURATION_TREND_FIELDS), range, DURATION_TREND_FIELDS)
    : [];
  if (ci === null) {
    return { state: "unavailable", medianSeconds: null, count: null, trend };
  }
  const count = numericField(ci, "count");
  const median = numericField(ci, "median_seconds");
  if (median === null) {
    return { state: "none", medianSeconds: null, count, trend };
  }
  if (count === null) {
    return { state: "unavailable", medianSeconds: null, count: null, trend };
  }
  if (count === 0) {
    return { state: "none", medianSeconds: null, count, trend };
  }
  return { state: "records", medianSeconds: median, count, trend };
}

function normalizeTokens(entry) {
  const tokens = isObject(entry && entry.tokens) ? entry.tokens : null;
  const sum = numericField(tokens, "sum");
  const attribution = isObject(tokens && tokens.attribution) ? tokens.attribution : null;
  const attributed = numericField(attribution, "attributed");
  const mainSessions = numericField(attribution, "main_sessions");
  const unlinkedSubagents = numericField(attribution, "unlinked_subagents");
  return {
    present: tokens !== null,
    trendAvailable: Array.isArray(tokens && tokens.trend),
    available: sum !== null,
    sum,
    input: numericField(tokens, "input"),
    output: numericField(tokens, "output"),
    cacheRead: numericField(tokens, "cache_read"),
    cacheCreation: numericField(tokens, "cache_creation"),
    attribution:
      attributed !== null && mainSessions !== null && unlinkedSubagents !== null
        ? { attributed, mainSessions, unlinkedSubagents }
        : null,
    trend: normalizeTrendRows(tokens && tokens.trend, [
      "sum",
      "input",
      "output",
      "cache_read",
      "cache_creation",
    ]),
  };
}

function normalizeReportedContent(entry) {
  const reported = isObject(entry && entry.reported_content) ? entry.reported_content : null;
  return {
    available: reported !== null,
    required: numericField(reported, "required"),
    missing: numericField(reported, "missing"),
    mismatched: numericField(reported, "mismatched"),
    corrected: numericField(reported, "corrected"),
  };
}

function normalizeEntryData(entry) {
  const project = text(entry && entry.project);
  const range = projectWindow(entry);
  return {
    project,
    window: range,
    outcomes: normalizeOutcomes(entry),
    returned: normalizeReturned(entry),
    ci: normalizeCI(entry, range),
    tokens: normalizeTokens(entry),
    reportedContent: normalizeReportedContent(entry),
    phases: groupPhaseEntries(entry && entry.phases, project, range),
  };
}

function normalizeCompareCI(entry) {
  const ci = isObject(entry && entry.ci) ? entry.ci : null;
  const count = numericField(ci, "count");
  const median = numericField(ci, "median_seconds");
  if (ci === null) {
    return { state: "unavailable", medianSeconds: null };
  }
  if (median === null) {
    return { state: "none", medianSeconds: null };
  }
  if (count === null) {
    return { state: "unavailable", medianSeconds: null };
  }
  if (count === 0) {
    return { state: "none", medianSeconds: null };
  }
  return { state: "records", medianSeconds: median };
}

// Comparison rows only show a few headline values and sparklines; avoid
// normalizing phases, reported content and unused trends for other projects.
function normalizeCompareEntry(entry) {
  const project = text(entry && entry.project);
  const outcomes = isObject(entry && entry.outcomes) ? entry.outcomes : null;
  const outcomesTrend = normalizeTrendRows(outcomes && outcomes.trend, [
    "units_landed",
    "units_completed",
  ]);
  const unitsLanded = numericField(outcomes, "units_landed");
  const unitsCompleted = numericField(outcomes, "units_completed");
  const returned = isObject(entry && entry.returned) ? entry.returned : null;
  const tokens = isObject(entry && entry.tokens) ? entry.tokens : null;
  return {
    project,
    outcomes: {
      unitsFinished:
        unitsLanded !== null && unitsCompleted !== null
          ? unitsLanded + unitsCompleted
          : null,
      unitsFinishedTrend: outcomesTrend.map((row) => ({
        date: row.date,
        value:
          row.units_landed !== null && row.units_completed !== null
            ? row.units_landed + row.units_completed
            : null,
      })),
    },
    returned: {
      count: numericField(returned, "count"),
      trend: normalizeTrendRows(returned && returned.trend, ["count"]),
    },
    ci: normalizeCompareCI(entry),
    tokens: {
      sum: numericField(tokens, "sum"),
      trend: normalizeTrendRows(tokens && tokens.trend, ["sum"]),
    },
  };
}

function sparkDescriptor(points, labelKey) {
  if (!Array.isArray(points)) {
    return null;
  }
  const normalized = points.map((point) => ({
    date: point.date,
    value: typeof point.value === "number" && Number.isFinite(point.value) ? point.value : null,
  }));
  if (!normalized.some((point) => point.value !== null)) {
    return null;
  }
  return { label: t(labelKey), points: normalized };
}

function ciText(ci) {
  if (ci.state === "records") {
    return dur(ci.medianSeconds);
  }
  if (ci.state === "none") {
    return t("None");
  }
  return t("Unavailable");
}

function normalizeKpiCards(data, days) {
  const outcomes = data.outcomes;
  const returned = data.returned;
  const ci = data.ci;
  const tokens = data.tokens;
  const unitsAvailable = outcomes.unitsFinished !== null;
  const returnsAvailable = returned.available;
  const tokensAvailable = tokens.available;
  let ciValue = t("Unavailable");
  let ciNote = "";
  let ciSpark = null;
  if (ci.state === "records") {
    ciValue = dur(ci.medianSeconds);
    ciNote = t("median of {n} runs", { n: num(ci.count) });
    ciSpark = sparkDescriptor(
      ci.trend.map((row) => ({ date: row.date, value: row.median_seconds })),
      "CI duration per day",
    );
  } else if (ci.state === "none") {
    ciValue = t("None");
    ciNote = t("No merge train checks in this window");
  }
  return [
    {
      card: "units-finished",
      label: t("Units finished"),
      value: unitsAvailable ? num(outcomes.unitsFinished) : t("Unavailable"),
      note: unitsAvailable
        ? t("{landed} landed · {completed} completed", {
            landed: num(outcomes.unitsLanded),
            completed: num(outcomes.unitsCompleted),
          })
        : "",
      spark: unitsAvailable
        ? sparkDescriptor(outcomes.unitsFinishedTrend, "Units finished per day")
        : null,
    },
    {
      card: "work-items-completed",
      label: t("Work items completed"),
      value:
        outcomes.workItemsCompleted !== null
          ? num(outcomes.workItemsCompleted)
          : t("Unavailable"),
      note: outcomes.workItemsCompleted !== null ? windowNote(days) : "",
      spark:
        outcomes.workItemsCompleted !== null
          ? sparkDescriptor(outcomes.workItemsCompletedTrend, "Work items completed per day")
          : null,
    },
    {
      card: "tasks-completed",
      label: t("Tasks completed"),
      value:
        outcomes.tasksCompleted !== null
          ? num(outcomes.tasksCompleted)
          : t("Unavailable"),
      note: outcomes.tasksCompleted !== null ? windowNote(days) : "",
      spark:
        outcomes.tasksCompleted !== null
          ? sparkDescriptor(outcomes.tasksCompletedTrend, "Tasks completed per day")
          : null,
    },
    {
      card: "returns",
      label: t("Returns"),
      value: returnsAvailable ? num(returned.count) : t("Unavailable"),
      note: returnsAvailable ? t("on finished units") : "",
      spark: returnsAvailable
        ? sparkDescriptor(
            returned.trend.map((row) => ({ date: row.date, value: row.count })),
            "Returns per day",
          )
        : null,
    },
    {
      card: "ci-duration",
      label: t("CI duration"),
      value: ciValue,
      note: ciNote,
      spark: ciSpark,
    },
    {
      card: "tokens",
      label: t("Token usage"),
      value: tokensAvailable ? compact(tokens.sum) : t("Unavailable"),
      note: tokensAvailable
        ? fixCompactUnits(t("{n} tokens", { n: formatExactCount(tokens.sum) }))
        : "",
      spark: tokensAvailable
        ? sparkDescriptor(
            tokens.trend.map((row) => ({ date: row.date, value: row.sum })),
            "Tokens per day",
          )
        : null,
    },
  ];
}

function withoutSpark(item, keep) {
  return keep || item.spark === null ? item : { ...item, spark: null };
}

function withoutSparks(row, keep) {
  if (keep) {
    return row;
  }
  return {
    ...row,
    units: withoutSpark(row.units, false),
    returns: withoutSpark(row.returns, false),
    tokens: withoutSpark(row.tokens, false),
  };
}

function normalizeCompareRow(data, selectedProject) {
  const unitsAvailable = data.outcomes.unitsFinished !== null;
  const returnsAvailable = data.returned.count !== null;
  const tokensAvailable = data.tokens.sum !== null;
  return {
    project: data.project,
    selected: data.project === selectedProject,
    rowKey: `stats-compare:${data.project}`,
    buttonKey: `stats-project:${data.project}`,
    units: {
      text: unitsAvailable ? num(data.outcomes.unitsFinished) : t("Unavailable"),
      spark: unitsAvailable
        ? sparkDescriptor(data.outcomes.unitsFinishedTrend, "Units finished per day")
        : null,
    },
    returns: {
      text: returnsAvailable ? num(data.returned.count) : t("Unavailable"),
      spark: returnsAvailable
        ? sparkDescriptor(
            data.returned.trend.map((row) => ({ date: row.date, value: row.count })),
            "Returns per day",
          )
        : null,
    },
    ci: {
      text: ciText(data.ci),
      spark: null,
    },
    tokens: {
      text: tokensAvailable ? compact(data.tokens.sum) : t("Unavailable"),
      spark: tokensAvailable
        ? sparkDescriptor(
            data.tokens.trend.map((row) => ({ date: row.date, value: row.sum })),
            "Tokens per day",
          )
        : null,
    },
  };
}

function visibleEntries(model, ctx) {
  const stats = isObject(model) && Array.isArray(model.stats) ? model.stats.filter(isObject) : [];
  const project = text(model && model.project) || text(ctx && ctx.project);
  if (project === "") {
    return stats;
  }
  return stats.filter((entry) => sameProject(entry.project, project));
}

function uiGet(ctx, key, fallback) {
  const ui = ctx && ctx.ui;
  if (ui && typeof ui.get === "function") {
    const value = ui.get(key, fallback);
    return value === undefined ? fallback : value;
  }
  return fallback;
}

function uiSet(ctx, key, value) {
  const ui = ctx && ctx.ui;
  if (ui && typeof ui.set === "function") {
    ui.set(key, value);
  }
}

function selectProject(ctx, project) {
  uiSet(ctx, "stats-project", project);
}

// Mirrors patch.js stableSignature so the view module keeps the frozen view
// dependency set while signatures stay canonical across key order.
function canonical(value) {
  if (value === null || value === undefined) {
    return null;
  }
  if (Array.isArray(value)) {
    return value.map(canonical);
  }
  if (typeof value === "object") {
    const sorted = {};
    for (const key of Object.keys(value).sort()) {
      sorted[key] = canonical(value[key]);
    }
    return sorted;
  }
  if (typeof value === "number") {
    return Number.isFinite(value) ? value : String(value);
  }
  if (typeof value === "string" || typeof value === "boolean") {
    return value;
  }
  return String(value);
}

function stableSignature(value) {
  return JSON.stringify(canonical(value));
}

function normalizeStatsView(model, ctx) {
  const lang = text(ctx && ctx.locale) || locale();
  const entries = visibleEntries(model, ctx);
  if (entries.length === 0) {
    const message = t("No statistics yet.");
    return {
      empty: true,
      message,
      signatureData: { locale: lang, mode: "empty", message },
    };
  }
  let selectedIndex = 0;
  const stored = uiGet(ctx, "stats-project", "");
  if (typeof stored === "string" && stored !== "") {
    const found = entries.findIndex((entry) => text(entry && entry.project) === stored);
    if (found >= 0) {
      selectedIndex = found;
    }
  }
  const days = windowDaysOf(ctx);
  const daily = days > 1;
  const selectedData = normalizeEntryData(windowEntry(entries[selectedIndex], days));
  const selectedProject = selectedData.project;
  const range = selectedData.window;
  const windowText = formatWindow(range, days);
  const dateRangeText = formatDateRange(range);
  const methodKey = `stats-method:${selectedProject}`;
  const methodOpen = Boolean(uiGet(ctx, methodKey, false));
  const method = {
    key: methodKey,
    open: methodOpen,
    summary: t("How these numbers are counted"),
    paragraphs: methodParagraphs(days),
  };
  const phaseOpen = selectedData.phases.items.map((item) => {
    const key = `stats-phase:${selectedProject}:${item.phaseKey}`;
    return { key, open: Boolean(uiGet(ctx, key, false)) };
  });
  const single = Boolean(model && model.ctx && model.ctx.single) || Boolean(ctx && ctx.single);
  const compare =
    entries.length > 1
      ? {
          id: "stats-projects",
          title: t("Projects"),
          aside: t("select a project to see its details"),
          columns: [
            t("Project"),
            t("Units finished"),
            t("Returns"),
            t("CI duration"),
            t("Token usage"),
          ],
          rows: entries.map((entry, index) =>
            withoutSparks(
              normalizeCompareRow(
                index === selectedIndex ? selectedData : normalizeCompareEntry(windowEntry(entry, days)),
                selectedProject,
              ),
              daily,
            ),
          ),
        }
      : null;
  const panelData = {
    key: `stats:${selectedProject}`,
    project: selectedProject,
    showTitle: !single,
    days,
    daily,
    windowText,
    dateRangeText,
    method,
    data: selectedData,
    kpis: normalizeKpiCards(selectedData, days).map((card) => withoutSpark(card, daily)),
    headings: {
      flowQualityNote: t("Daily charts appear for 7 or 30 days."),
      cycleTime: t("Cycle time"),
      cycleTimeAside: t("open a row for its daily trend"),
      flowQuality: t("Flow and quality"),
      tokens: t("Token usage"),
      reportedContent: t("Reported content"),
      reportedContentAside: t("current snapshot"),
    },
  };
  const signatureData = {
    locale: lang,
    days,
    mode: entries.length > 1 ? "multiple" : "single",
    selectedProject,
    compare: compare === null
      ? null
      : {
          title: compare.title,
          aside: compare.aside,
          columns: compare.columns,
          rows: compare.rows,
        },
    panel: {
      key: panelData.key,
      project: panelData.project,
      showTitle: panelData.showTitle,
      windowText,
      dateRangeText,
      method: {
        key: method.key,
        open: method.open,
        summary: method.summary,
        paragraphs: method.paragraphs,
      },
      phaseOpen,
      data: selectedData,
      kpis: panelData.kpis,
      headings: panelData.headings,
    },
  };
  return {
    empty: false,
    locale: lang,
    single,
    compare,
    panel: panelData,
    signatureData,
  };
}

function buildWindowPicker(ctx) {
  return daysPicker(
    ctx && ctx.ui,
    STATS_WINDOW_KEY,
    STATS_WINDOW_DAYS,
    DEFAULT_WINDOW_DAYS,
    t("Window"),
  );
}

function buildCompareCell(cell) {
  const td = h("td", { class: "num" }, h("span", { class: "compare-value" }, cell.text));
  if (cell.spark !== null) {
    td.appendChild(
      sparkline(
        cell.spark.points.map((point) => point.value),
        cell.spark.label,
      ),
    );
  }
  return td;
}

function buildComparePanel(compare, ctx) {
  const head = h(
    "tr",
    null,
    h("th", { scope: "col" }, compare.columns[0]),
    h("th", { scope: "col", class: "num" }, compare.columns[1]),
    h("th", { scope: "col", class: "num" }, compare.columns[2]),
    h("th", { scope: "col", class: "num" }, compare.columns[3]),
    h("th", { scope: "col", class: "num" }, compare.columns[4]),
  );
  const body = h("tbody");
  for (const row of compare.rows) {
    const button = h(
      "button",
      {
        type: "button",
        class: "compare-pick",
        title: row.project !== "" ? row.project : null,
        "aria-pressed": row.selected ? "true" : "false",
        "data-focus-key": row.buttonKey,
        data: { key: row.buttonKey },
        onclick: () => selectProject(ctx, row.project),
      },
      raw(row.project) || t("No project"),
    );
    body.appendChild(
      h(
        "tr",
        { data: { renderKey: row.rowKey, current: row.selected ? "true" : "false" } },
        h("th", { scope: "row" }, button),
        buildCompareCell(row.units),
        buildCompareCell(row.returns),
        buildCompareCell(row.ci),
        buildCompareCell(row.tokens),
      ),
    );
  }
  const table = h(
    "table",
    { class: "grid-table compare-table" },
    h("thead", null, head),
    body,
  );
  const scroll = h(
    "div",
    { class: "table-scroll compare-scroll", data: { scrollKey: "stats-projects" } },
    table,
  );
  return panel(
    compare.title,
    {
      id: compare.id,
      class: "stats-projects",
      count: compare.rows.length,
      aside: [h("span", { class: "muted" }, compare.aside), buildWindowPicker(ctx)],
    },
    scroll,
  );
}

// A native disclosure whose open state lives in ui; the renderer migrates the
// listener to the live node, so the toggled details comes from the event.
function buildMethod(method, ctx) {
  const node = h(
    "details",
    {
      class: "method",
      data: { stateKey: method.key, renderKey: method.key },
      open: method.open ? true : null,
    },
    h("summary", { "data-focus-key": method.key }, method.summary),
    method.paragraphs.map((paragraph) => h("p", { class: "stats-method-text" }, paragraph)),
  );
  node.addEventListener("toggle", (event) => {
    const target = event && event.currentTarget && event.currentTarget.nodeType === 1
      ? event.currentTarget
      : node;
    uiSet(ctx, method.key, target.open);
  });
  return node;
}

function buildKeyNumbers(cards) {
  return h(
    "div",
    { class: "kpis stats-key-numbers", data: { renderKey: "stats-key-numbers" } },
    cards.map((card) => {
      const node = h(
        "div",
        { class: "kpi", data: { card: card.card } },
        h("span", { class: "kpi-label" }, card.label),
        h("span", { class: "kpi-value" }, card.value),
        h("span", { class: "kpi-note muted" }, card.note),
      );
      if (card.spark !== null) {
        node.appendChild(
          sparkline(
            card.spark.points.map((point) => point.value),
            card.spark.label,
          ),
        );
      }
      return node;
    }),
  );
}

function phaseGroupPeak(group) {
  let peak = 0;
  for (const item of group.items) {
    if (
      item.medianSeconds !== null &&
      Number.isFinite(item.medianSeconds) &&
      item.medianSeconds > peak
    ) {
      peak = item.medianSeconds;
    }
  }
  return peak;
}

function phaseBarFill(item, peak) {
  if (
    item.medianSeconds === null ||
    !Number.isFinite(item.medianSeconds) ||
    item.medianSeconds <= 0 ||
    peak <= 0
  ) {
    return "0.0%";
  }
  return `${Math.min(100, (item.medianSeconds / peak) * 100).toFixed(1)}%`;
}

function phaseTooltip(row) {
  if (row.median_seconds === null) {
    return "";
  }
  const duration = dur(row.median_seconds);
  if (row.count === null) {
    return t("{date}: {duration}", { date: row.date, duration });
  }
  return tn(
    row.count,
    "{date}: {duration}, {n} time",
    "{date}: {duration}, {n} times",
    { date: row.date, duration },
  );
}

function countTip(count, one, many) {
  return count === null ? "" : tn(count, one, many);
}

function phaseChartSpec(item, panelData) {
  const title = item.label;
  const unit = t("Median duration");
  const visible = item.trend.filter((row) => row.median_seconds !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const line = durationCaption(
    latest === null ? null : { value: latest.median_seconds, date: latest.date },
  );
  return {
    title,
    unit,
    line,
    ariaLabel: dailyChartLabel(title, unit, panelData.data.window, visible.length),
    rangeText: panelData.dateRangeText,
    rows: item.trend.map((row) => [
      row.date,
      row.median_seconds === null ? t("None") : dur(row.median_seconds),
      row.median_seconds === null ? t("None") : String(Math.round(row.median_seconds)),
      row.count === null ? t("None") : String(Math.round(row.count)),
    ]),
  };
}

function phaseMedianText(item) {
  return item.medianSeconds !== null ? dur(item.medianSeconds) : t("None");
}

function phaseCountText(item) {
  return item.count !== null ? `${compact(item.count)}×` : t("None");
}

// Rough width in ch of the row font: digits are tabular (1ch), a CJK or
// fullwidth character is about 1.8ch, a space 0.5ch and a wide Latin letter 1.4ch.
function textWidthCh(value) {
  let width = 0;
  for (const char of text(value)) {
    if (/[\u2e80-\u9fff\uf900-\ufaff\uff00-\uffef]/.test(char)) {
      width += 1.8;
    } else if (char === " ") {
      width += 0.5;
    } else if (/[mwMW]/.test(char)) {
      width += 1.4;
    } else {
      width += 1;
    }
  }
  return width;
}

// Both sets are needed: above 760px rows use the widths of all items so the
// bars share one track; at 760px and below each group uses its own.
function phaseColumnWidths(items) {
  let median = 0;
  let count = 0;
  for (const item of items) {
    median = Math.max(median, textWidthCh(phaseMedianText(item)));
    count = Math.max(count, textWidthCh(phaseCountText(item)));
  }
  return { median: `${Math.ceil(median + 0.5)}ch`, count: `${Math.ceil(count + 0.5)}ch` };
}

function phaseRowSummary(item, peak, daily) {
  return h(
    "span",
    { class: "phase" },
    h("span", { class: "phase-name", title: item.label }, item.label),
    h("span", {
      class: "bar phase-bar",
      "aria-hidden": "true",
      vars: { "--fill": phaseBarFill(item, peak) },
    }),
    h("span", { class: "phase-median" }, phaseMedianText(item)),
    h("span", { class: "phase-count muted" }, phaseCountText(item)),
    daily
      ? sparkline(
          item.trend.map((row) => row.median_seconds),
          t("Daily median for {name}", { name: item.sparkName }),
        )
      : null,
  );
}

function buildPhaseExpanded(item, panelData) {
  const spec = phaseChartSpec(item, panelData);
  const chart = dailyLine({
    title: spec.title,
    unit: spec.unit,
    points: item.trend.map((row) => ({
      date: row.date,
      value: row.median_seconds,
      tooltip: phaseTooltip(row),
      tipDetail: [row.date, countTip(row.count, "{n} time", "{n} times")],
    })),
    format: dur,
    key: item.key,
  });
  return decorateChart(chart, {
    key: item.key,
    chartType: "phase",
    title: spec.title,
    line: spec.line,
    hideTitle: true,
    rangeText: spec.rangeText,
    ariaLabel: spec.ariaLabel,
    columns: [t("Date"), t("Median"), t("Median (seconds)"), t("Count")],
    rows: spec.rows,
  });
}

function buildCycleTime(phases, panelData, ctx) {
  if (!phases.available) {
    return h("p", { class: "stat-none phase-none" }, t("Unavailable"));
  }
  if (phases.items.length === 0) {
    const node = empty(t("No phase durations in this window."));
    node.classList.add("phase-none");
    return node;
  }
  const shared = phaseColumnWidths(phases.items);
  const groups = h("div", {
    class: "phases phase-groups",
    vars: { "--phase-median-width": shared.median, "--phase-count-width": shared.count },
  });
  for (const group of phases.groups) {
    const peak = phaseGroupPeak(group);
    const own = phaseColumnWidths(group.items);
    const section = h(
      "section",
      {
        class: "phase-group",
        data: { kind: group.kind },
        vars: { "--phase-group-median-width": own.median, "--phase-group-count-width": own.count },
      },
      h(
        "h3",
        { class: "group-title phase-group-title" },
        group.label,
        h("span", { class: "count" }, num(group.items.length)),
        h("span", { class: "muted" }, t("median time per transition, longest first")),
      ),
    );
    for (const item of group.items) {
      const stateKey = `stats-phase:${panelData.project}:${item.phaseKey}`;
      if (!panelData.daily) {
        const row = h(
          "div",
          {
            class: "phase-row phase-toggle",
            data: { kind: group.kind, phaseKey: item.phaseKey, renderKey: stateKey },
          },
          phaseRowSummary(item, peak, false),
        );
        section.appendChild(row);
        continue;
      }
      const details = disclosure(
        ctx && ctx.ui,
        stateKey,
        phaseRowSummary(item, peak, true),
        () => buildPhaseExpanded(item, panelData),
        { class: "phase-toggle" },
      );
      details.classList.add("phase-row");
      details.setAttribute("data-kind", group.kind);
      details.setAttribute("data-phase-key", item.phaseKey);
      section.appendChild(details);
    }
    groups.appendChild(section);
  }
  return groups;
}

function dailyChartLabel(title, unit, range, days, state) {
  if (isObject(range)) {
    const values = { title, unit, from: range.first, to: range.last };
    if (days > 0) {
      return t("{title}, {unit}, {from} to {to}. {n} days. Use the arrow keys to read values.", {
        ...values,
        n: num(days),
      });
    }
    return t("{title}, {unit}, {from} to {to}. {summary}", { ...values, summary: state || t("No records") });
  }
  if (days > 0) {
    return t("{title}, {unit}. {n} days. Use the arrow keys to read values.", {
      title,
      unit,
      n: num(days),
    });
  }
  return t("{title}, {unit}. {summary}", { title, unit, summary: state || t("No records") });
}

function buildUnavailableFlowChart(spec, line) {
  const emptyText = t("Unavailable");
  const options = {
    title: spec.title,
    unit: spec.unit,
    points: [],
    format: spec.format,
    emptyText,
    key: spec.key,
  };
  const chart = line ? dailyLine(options) : dailyColumns(options);
  chart.classList.add("flow-chart");
  return decorateChart(chart, {
    key: spec.key,
    chartType: spec.chartType,
    title: spec.title,
    line: mutedCaption(emptyText),
    rangeText: spec.rangeText,
    ariaLabel: dailyChartLabel(spec.title, spec.unit, spec.range, 0, emptyText),
    columns: spec.columns,
    rows: [],
  });
}

// Returns null when outcomes has an empty trend: the chart is then left out.
function buildOutcomeChart(project, data, config, rangeText) {
  const key = chartKeysFor(project).outcomes(config.field);
  const title = t(config.titleKey);
  const unit = t("Count per day");
  const columns = [t("Date"), t("Count")];
  const outcomes = data.outcomes;
  if (
    !outcomes.available ||
    outcomes[config.property] === null ||
    !outcomes.trendAvailable
  ) {
    return buildUnavailableFlowChart(
      {
        key,
        chartType: "outcomes",
        title,
        unit,
        format: formatExactCount,
        rangeText,
        range: data.window,
        columns,
      },
      false,
    );
  }
  if (outcomes.trend.length === 0) {
    return null;
  }
  const points = outcomes.trend.map((row) => ({
    date: row.date,
    value: row[config.field],
    tooltip: countTooltip(row.date, row[config.field]),
  }));
  const visible = points.filter((point) => point.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const chart = dailyColumns({
    title,
    unit,
    points,
    format: formatExactCount,
    key,
  });
  chart.classList.add("flow-chart");
  return decorateChart(chart, {
    key,
    chartType: "outcomes",
    title,
    line: countPerDayCaption(latest, "items"),
    rangeText,
    ariaLabel: dailyChartLabel(title, unit, data.window, visible.length),
    columns,
    rows: points.map((point) => [
      point.date,
      point.value === null ? t("None") : formatExactCount(point.value),
    ]),
  });
}

function buildReturnsChart(project, data, rangeText) {
  const key = chartKeysFor(project).returned;
  const title = t("Returns");
  const unit = t("Returns per day");
  const columns = [t("Date"), t("Returns")];
  const returned = data.returned;
  if (!returned.available || !returned.trendAvailable) {
    return buildUnavailableFlowChart(
      {
        key,
        chartType: "returned",
        title,
        unit,
        format: formatExactCount,
        rangeText,
        range: data.window,
        columns,
      },
      false,
    );
  }
  const points = returned.trend.map((row) => ({
    date: row.date,
    value: row.count,
    tooltip: countTooltip(row.date, row.count),
  }));
  const visible = points.filter((point) => point.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const chart = dailyColumns({
    title,
    unit,
    points,
    format: formatExactCount,
    key,
  });
  chart.classList.add("flow-chart");
  return decorateChart(chart, {
    key,
    chartType: "returned",
    title,
    line: countPerDayCaption(latest, "returns"),
    rangeText,
    ariaLabel: dailyChartLabel(title, unit, data.window, visible.length),
    columns,
    rows: points.map((point) => [
      point.date,
      point.value === null ? t("None") : formatExactCount(point.value),
    ]),
  });
}

function ciTooltip(row) {
  if (row.median_seconds === null) {
    return "";
  }
  const duration = dur(row.median_seconds);
  if (row.count === null) {
    return t("{date}: {duration}", { date: row.date, duration });
  }
  return tn(
    row.count,
    "{date}: {duration}, {n} run",
    "{date}: {duration}, {n} runs",
    { date: row.date, duration },
  );
}

function buildCIChart(project, data, rangeText) {
  const ci = data.ci;
  if (ci.state === "none") {
    return null;
  }
  const key = chartKeysFor(project).ci;
  const title = t("CI duration");
  const unit = t("Median duration");
  const columns = [
    t("Date"),
    t("Median"),
    t("Median (seconds)"),
    t("Runs"),
  ];
  const points = ci.trend.map((row) => ({
    date: row.date,
    value: row.median_seconds,
    tooltip: ciTooltip(row),
    tipDetail: [row.date, countTip(row.count, "{n} run", "{n} runs")],
  }));
  const visible = points.filter((point) => point.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const chart = dailyLine({
    title,
    unit,
    points,
    format: dur,
    key,
  });
  chart.classList.add("flow-chart");
  return decorateChart(chart, {
    key,
    chartType: "ci",
    title,
    line: durationCaption(latest),
    rangeText,
    ariaLabel: dailyChartLabel(title, unit, data.window, visible.length),
    columns,
    rows: ci.trend.map((row) => [
      row.date,
      row.median_seconds === null ? t("None") : dur(row.median_seconds),
      row.median_seconds === null ? t("None") : String(Math.round(row.median_seconds)),
      row.count === null ? t("None") : String(Math.round(row.count)),
    ]),
  });
}

function reportedValueText(value) {
  if (value === null) {
    return t("Unavailable");
  }
  return formatExactCount(value);
}

function buildReportedContent(reported, headings) {
  const fields = [
    ["Required", "required", reported.required],
    ["Missing", "missing", reported.missing],
    ["Mismatched", "mismatched", reported.mismatched],
    ["Corrected", "corrected", reported.corrected],
  ];
  const list = h(
    "dl",
    { class: "kpis kpis-compact reported-content-values" },
    fields.map(([labelKey, field, value]) =>
      h(
        "div",
        { class: "kpi" },
        h("dt", { class: "kpi-label" }, t(labelKey)),
        h(
          "dd",
          { class: "kpi-value reported-content-value", data: { field } },
          reportedValueText(value),
        ),
      ),
    ),
  );
  return buildStatGroup(
    headings.reportedContent,
    "reported-content",
    list,
    h("span", { class: "muted reported-content-aside" }, headings.reportedContentAside),
  );
}

function buildFlowQuality(data, project, rangeText, panelData) {
  if (!panelData.daily) {
    return h(
      "div",
      { class: "flow-quality" },
      h("p", { class: "muted flow-daily-note" }, panelData.headings.flowQualityNote),
    );
  }
  const charts = h("div", { class: "flow-charts" });
  for (const config of OUTCOME_CHARTS) {
    const chart = buildOutcomeChart(project, data, config, rangeText);
    if (chart !== null) {
      charts.appendChild(chart);
    }
  }
  charts.appendChild(buildReturnsChart(project, data, rangeText));
  if (data.ci.state === "unavailable") {
    charts.appendChild(
      h("p", { class: "chart-empty flow-unavailable" }, t("Unavailable")),
    );
  } else {
    const ciChart = buildCIChart(project, data, rangeText);
    if (ciChart !== null) {
      charts.appendChild(ciChart);
    }
  }
  return h("div", { class: "flow-quality" }, charts);
}

function tokenDayTooltip(row) {
  const total = row.sum === null ? t("None") : formatExactCount(row.sum);
  const classes = TOKEN_CLASSES.map((config) => {
    const value =
      row[config.field] === null ? t("None") : formatExactCount(row[config.field]);
    return t("{label} {value}", { label: t(config.labelKey), value });
  }).join(t(", "));
  return t("{date}: {total} tokens ({classes})", {
    date: row.date,
    total,
    classes,
  });
}

function buildTokenDailyChart(project, data, rangeText) {
  const tokens = data.tokens;
  const key = chartKeysFor(project).tokens;
  const title = t("Token usage by day");
  const unit = t("Tokens");
  const columns = [
    t("Date"),
    t("Total"),
    t("Input"),
    t("Output"),
    t("Cache read"),
    t("Cache creation"),
  ];
  if (!tokens.present || !tokens.trendAvailable) {
    return buildUnavailableFlowChart(
      {
        key,
        chartType: "tokens",
        title,
        unit,
        format: compact,
        rangeText,
        range: data.window,
        columns,
      },
      true,
    );
  }
  const points = tokens.trend.map((row) => ({
    date: row.date,
    value: row.sum,
    tooltip: tokenDayTooltip(row),
    tipValue: row.sum === null ? "" : fixCompactUnits(t("{n} tokens", { n: formatExactCount(row.sum) })),
    tipDetail: [
      row.date,
      ...TOKEN_CLASSES.map((config) =>
        t("{label} {value}", {
          label: t(config.labelKey),
          value: row[config.field] === null ? t("None") : formatExactCount(row[config.field]),
        }),
      ),
    ],
  }));
  const visible = points.filter((point) => point.value !== null);
  const latest = visible.length > 0 ? visible[visible.length - 1] : null;
  const chart = dailyLine({
    title,
    unit,
    points,
    format: compact,
    key,
  });
  chart.classList.add("token-chart");
  return decorateChart(chart, {
    key,
    chartType: "tokens",
    title,
    line:
      latest === null
        ? noRecordsCaption()
        : valueCaption("{n} tokens", "n", compact(latest.value), latest.date),
    rangeText,
    ariaLabel: dailyChartLabel(title, unit, data.window, visible.length),
    columns,
    rows: tokens.trend.map((row) => [
      row.date,
      row.sum === null ? t("None") : formatExactCount(row.sum),
      row.input === null ? t("None") : formatExactCount(row.input),
      row.output === null ? t("None") : formatExactCount(row.output),
      row.cache_read === null ? t("None") : formatExactCount(row.cache_read),
      row.cache_creation === null ? t("None") : formatExactCount(row.cache_creation),
    ]),
  });
}

function buildUnavailableTokenClassesChart(spec) {
  const emptyText = t("Unavailable");
  const figure = rankingBars([], {
    title: spec.title,
    unit: spec.unit,
    key: spec.key,
    emptyText,
    table: false,
    layout: "meter",
  });
  figure.classList.add("token-chart");
  return decorateChart(figure, {
    key: spec.key,
    chartType: "token-classes",
    title: spec.title,
    line: mutedCaption(emptyText),
    rangeText: spec.rangeText,
    ariaLabel: dailyChartLabel(spec.title, spec.unit, spec.range, 0, emptyText),
    columns: spec.columns,
    rows: [],
  });
}

function buildTokenClassesChart(project, data, rangeText) {
  const tokens = data.tokens;
  const range = data.window;
  const key = chartKeysFor(project).tokenClasses;
  const title = t("Token usage by class");
  const unit = t("Tokens");
  const columns = [t("Class"), t("Tokens"), t("Share")];
  const available =
    tokens.present &&
    TOKEN_CLASSES.every((config) => tokens[config.property] !== null);
  if (!available) {
    return buildUnavailableTokenClassesChart({ key, title, unit, rangeText, range, columns });
  }
  const values = TOKEN_CLASSES.map((config, order) => {
    const raw = tokens[config.property];
    return {
      order,
      label: t(config.labelKey),
      value: raw > 0 ? Math.round(raw) : 0,
    };
  });
  const total = values.reduce((sum, item) => sum + item.value, 0);
  const items = values.map((item) => {
    const display = compact(item.value);
    const exact = formatExactCount(item.value);
    const share = total > 0 ? formatShare(item.value, total) : "—";
    const tooltip =
      total > 0
        ? t("{label}: {display} (Exact: {exact}, {share})", {
            label: item.label,
            display,
            exact,
            share,
          })
        : t("{label}: {display} (Exact: {exact})", {
            label: item.label,
            display,
            exact,
          });
    return { ...item, display, exact, share, tooltip };
  });
  const sorted = items.slice().sort((left, right) => right.value - left.value || left.order - right.order);
  const rows = sorted.map((item) => [item.label, item.exact, item.share]);
  const figure = rankingBars(items, {
    title,
    unit,
    key,
    table: false,
    layout: "meter",
  });
  figure.classList.add("token-chart");
  return decorateChart(figure, {
    key,
    chartType: "token-classes",
    title,
    line: mutedCaption(fixCompactUnits(t("{n} tokens", { n: formatExactCount(total) }))),
    rangeText,
    ariaLabel: isObject(range)
      ? t("{title}, {unit}, {from} to {to}. {n} classes. Use the arrow keys to read values.", {
          title,
          unit,
          from: range.first,
          to: range.last,
          n: num(TOKEN_CLASSES.length),
        })
      : t("{title}, {unit}. {n} classes. Use the arrow keys to read values.", {
          title,
          unit,
          n: num(TOKEN_CLASSES.length),
        }),
    columns,
    rows,
  });
}

// The attribution row sits above the token charts and follows the selected
// window's tokens; a missing attribution object is not read as zero.
function buildTokenAttribution(tokens) {
  if (!tokens.present) {
    return null;
  }
  if (tokens.attribution === null) {
    return h("p", { class: "muted token-attribution-unavailable" }, t("Unavailable"));
  }
  const attribution = tokens.attribution;
  const total = TOKEN_ATTRIBUTIONS.reduce((sum, config) => sum + attribution[config.field], 0);
  return h(
    "dl",
    { class: "kpis kpis-compact token-attribution" },
    TOKEN_ATTRIBUTIONS.map((config) => {
      const value = attribution[config.field];
      return h(
        "div",
        { class: "kpi" },
        h("dt", { class: "kpi-label" }, t(config.labelKey)),
        h(
          "dd",
          { class: "kpi-value", title: t("{n} tokens", { n: formatExactCount(value) }) },
          compact(value),
        ),
        h("dd", { class: "kpi-note muted" }, total > 0 ? formatShare(value, total) : "—"),
      );
    }),
  );
}

function buildTokensGroup(data, project, rangeText, daily) {
  return h(
    "div",
    { class: "token-usage" },
    buildTokenAttribution(data.tokens),
    h(
      "div",
      { class: "token-charts" },
      daily ? buildTokenDailyChart(project, data, rangeText) : null,
      buildTokenClassesChart(project, data, rangeText),
    ),
  );
}

function buildStatGroup(title, className, body, aside) {
  const node = panel(title, { class: `stat-group ${className}`, aside: aside || null }, body);
  node.setAttribute("data-render-key", className);
  return node;
}

function buildProjectPanel(panelData, ctx, withPicker) {
  const head = h("header", { class: "stats-head" });
  if (panelData.showTitle) {
    const label = raw(panelData.project) || t("No project");
    head.appendChild(
      h(
        "h2",
        { class: "stats-title", title: panelData.project !== "" ? panelData.project : null },
        label,
      ),
    );
  }
  head.appendChild(h("span", { class: "stats-window muted" }, panelData.windowText));
  if (withPicker) {
    head.appendChild(buildWindowPicker(ctx));
  }
  head.appendChild(buildMethod(panelData.method, ctx));
  const root = h(
    "section",
    {
      class: "stats-project stats",
      data: { project: panelData.project, renderKey: panelData.key },
    },
    head,
    buildKeyNumbers(panelData.kpis),
    h(
      "div",
      { class: "columns columns-even stats-columns" },
      h(
        "div",
        { class: "column-main" },
        buildStatGroup(
          panelData.headings.cycleTime,
          "stats-cycle-time",
          buildCycleTime(panelData.data.phases, panelData, ctx),
          h("span", { class: "muted" }, panelData.headings.cycleTimeAside),
        ),
      ),
      h(
        "div",
        { class: "column-side" },
        buildStatGroup(
          panelData.headings.flowQuality,
          "stats-flow-quality",
          buildFlowQuality(panelData.data, panelData.project, panelData.dateRangeText, panelData),
        ),
        buildStatGroup(
          panelData.headings.tokens,
          "stats-tokens",
          buildTokensGroup(panelData.data, panelData.project, panelData.dateRangeText, panelData.daily),
        ),
        buildReportedContent(panelData.data.reportedContent, panelData.headings),
      ),
    ),
  );
  return root;
}

function buildStatsView(view, ctx) {
  const root = h("div", { class: "stats-view" });
  if (view.empty) {
    root.appendChild(empty(view.message));
    return root;
  }
  if (view.compare !== null) {
    root.appendChild(buildComparePanel(view.compare, ctx));
  }
  root.appendChild(buildProjectPanel(view.panel, ctx, view.compare === null));
  return root;
}

// --- chart decoration shared by WI2-WI5 ------------------------------------

function chartKeysFor(project) {
  const base = `chart:${project}`;
  return {
    ci: `${base}:ci`,
    returned: `${base}:returned`,
    tokens: `${base}:tokens`,
    tokenClasses: `${base}:token-classes`,
    outcomes(field) {
      return `${base}:outcomes:${field}`;
    },
    phase(phase, index) {
      return phaseChartKey(project, phase, index);
    },
  };
}

function decorateChart(figure, spec) {
  if (!figure || typeof figure !== "object") {
    return figure;
  }
  const opts = isObject(spec) ? spec : {};
  const key = text(opts.key);
  const title = text(opts.title);
  figure.classList.add("stat-chart");
  if (text(opts.chartType) !== "") {
    figure.setAttribute("data-chart", text(opts.chartType));
  }
  if (key !== "") {
    figure.setAttribute("data-chart-key", key);
    figure.setAttribute("data-render-key", key);
  }
  let caption = figure.querySelector("figcaption");
  if (!caption) {
    caption = h("figcaption");
    figure.insertBefore(caption, figure.firstChild);
  }
  const captionParts = [];
  if (opts.hideTitle !== true) {
    captionParts.push(h("span", { class: "chart-title" }, title));
  }
  const line = isObject(opts.line) ? opts.line : mutedCaption("");
  captionParts.push(
    h(
      "span",
      { class: "chart-latest chart-current" },
      text(line.before) !== "" ? h("span", { class: "muted" }, line.before) : null,
      text(line.value) !== "" ? h("strong", null, line.value) : null,
      text(line.after) !== "" ? h("span", { class: "muted" }, line.after) : null,
    ),
  );
  caption.replaceChildren(...captionParts);
  const label = text(opts.ariaLabel);
  const plot = figure.querySelector(".chart-plot");
  if (plot) {
    plot.setAttribute("tabindex", "0");
    if (key !== "") {
      plot.setAttribute("data-focus-key", `chart-plot:${key}`);
    }
    if (!plot.getAttribute("role")) {
      plot.setAttribute("role", "group");
    }
    if (label !== "") {
      plot.setAttribute("aria-label", label);
    }
    const svg = plot.querySelector('svg[role="img"]');
    if (svg && label !== "") {
      svg.setAttribute("aria-label", label);
      const titleNode = svg.querySelector(":scope > title");
      if (titleNode) {
        titleNode.textContent = label;
      }
    }
  }
  if (Array.isArray(opts.columns) && Array.isArray(opts.rows) && key !== "") {
    const previous = figure.querySelector("details.trend-details, details.data-table");
    const tableCaption = [title, text(opts.rangeText)]
      .filter((part) => part.trim() !== "")
      .join(" · ");
    const table = dataTable(opts.columns, opts.rows, tableCaption, key);
    // The chart key stays in data-key; read aloud it would be an untranslated identifier.
    const summary = table.querySelector("summary");
    if (summary && tableCaption !== "") {
      summary.setAttribute("aria-label", t("Data table: {title}", { title: tableCaption }));
    }
    if (previous) {
      previous.replaceWith(table);
    } else {
      figure.appendChild(table);
    }
  }
  return figure;
}

export const statsView = {
  key: "stats",
  label: "Stats",
  usesObserve: false,
  badge() {
    return null;
  },
  blocks(model, ctx) {
    const view = normalizeStatsView(model, ctx);
    return [
      {
        key: "stats",
        signature: stableSignature(view.signatureData),
        build() {
          return buildStatsView(view, ctx);
        },
      },
    ];
  },
};
