// Work view: the Board by lifecycle stage, with the Merge train panel above it,
// and the Plan grouped by dependency steps. Unit cards and the Plan selection
// share unit details with the Now view.

import { locale, t, tn } from "/shared/i18n.js";
import {
  absTime,
  breakdownText,
  daysPicker,
  daysValue,
  dur,
  elapsedMeter,
  empty,
  h,
  icon,
  issueLabel,
  num,
  pager,
  panel,
  parseTime,
  pill,
  plural,
  progressBar,
  pullRef,
  raw,
  ref,
  since,
  statusRank,
  statusText,
  tag,
} from "/shared/ui.js";
import { stableSignature } from "../patch.js";
import { trainsBlock } from "./now.js";
import {
  displayContext,
  queuedWaitText,
  unitDetails,
  waitsFor,
  waitLine,
  waitLoadText,
  waitPhrase,
} from "./units.js";

const COLUMN_INITIAL = 8;
const COLUMN_STEP = 24;
const CARD_WAITS_LIMIT = 3;
const PLAN_TASK_INITIAL = 10;
const PLAN_TASK_STEP = 10;
const PLAN_NODE_INITIAL = 10;
const PLAN_NODE_STEP = 20;
const DONE_DAYS_KEY = "done-days";
const DONE_DAYS_OPTIONS = [1, 3, 7];
const DONE_DAYS_DEFAULT = 1;
const DAY_MS = 24 * 60 * 60 * 1000;
const BOARD_COLUMNS = [
  { key: "queued", label: "Queued" },
  { key: "in-progress", label: "In progress" },
  { key: "in-review", label: "In review" },
  { key: "ready", label: "Ready to land" },
  { key: "done" },
];

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function textValue(value) {
  return typeof value === "string" ? value : "";
}

function arrayValue(value) {
  return Array.isArray(value) ? value : [];
}

function compareText(left, right) {
  const a = textValue(left);
  const b = textValue(right);
  if (a === b) {
    return 0;
  }
  return a < b ? -1 : 1;
}

function itemId(item) {
  const rawId = item && typeof item === "object" ? item.id : undefined;
  const number = typeof rawId === "number" ? rawId : Number(rawId);
  return Number.isFinite(number) ? number : 0;
}

function compareProjectItem(left, right) {
  const projectDelta = compareText(left && left.project, right && right.project);
  if (projectDelta !== 0) {
    return projectDelta;
  }
  const idDelta = itemId(left && left.item) - itemId(right && right.item);
  if (idDelta !== 0) {
    return idDelta;
  }
  return compareText(left && left.key, right && right.key);
}

function compareStatus(left, right) {
  const leftStatus = textValue(left && left.status);
  const rightStatus = textValue(right && right.status);
  const rankDelta = statusRank(leftStatus) - statusRank(rightStatus);
  if (rankDelta !== 0) {
    return rankDelta;
  }
  return compareText(leftStatus, rightStatus);
}

function compareQueued(left, right) {
  const readyDelta = Number(Boolean(right && right.ready)) - Number(Boolean(left && left.ready));
  if (readyDelta !== 0) {
    return readyDelta;
  }
  const rankDelta = (Number(left && left.rank) || 0) - (Number(right && right.rank) || 0);
  if (rankDelta !== 0) {
    return rankDelta;
  }
  const unblocksDelta = (Number(right && right.unblocks) || 0) - (Number(left && left.unblocks) || 0);
  if (unblocksDelta !== 0) {
    return unblocksDelta;
  }
  return compareStatus(left, right) || compareProjectItem(left, right);
}

function compareUnfinished(left, right) {
  const flagged =
    Number(Boolean(right && (right.warn || right.long))) -
    Number(Boolean(left && (left.warn || left.long)));
  if (flagged !== 0) {
    return flagged;
  }
  return compareStatus(left, right) || compareProjectItem(left, right);
}

function compareOther(left, right) {
  const idDelta = itemId(left && left.item) - itemId(right && right.item);
  if (idDelta !== 0) {
    return idDelta;
  }
  const projectDelta = compareText(left && left.project, right && right.project);
  if (projectDelta !== 0) {
    return projectDelta;
  }
  return compareText(left && left.key, right && right.key);
}

function blockedList(unit) {
  return arrayValue(unit && unit.blocked);
}

function blockedCount(unit) {
  return blockedList(unit).length;
}

function doneDays(ctx) {
  return daysValue(ctx && ctx.ui, DONE_DAYS_KEY, DONE_DAYS_OPTIONS, DONE_DAYS_DEFAULT);
}

function finishedWithin(model, days) {
  const start = Number(model.now) - days * DAY_MS;
  return arrayValue(model.finished).filter((entry) =>
    isObject(entry) && Number.isFinite(entry.at) && entry.at >= start);
}

function columnLabel(col) {
  return col.key === "done"
    ? tn(col.days, "Done, last day", "Done, last {n} days")
    : t(col.label);
}

function boardColumns(model, days) {
  const units = arrayValue(model.units);
  const finished = finishedWithin(model, days);
  const grouped = new Map();
  for (const def of BOARD_COLUMNS) {
    if (def.key !== "done") {
      grouped.set(def.key, { items: [], blockedTotal: 0 });
    }
  }
  const other = { items: [], blockedTotal: 0 };
  for (const unit of units) {
    if (!unit) {
      continue;
    }
    const group = unit.stage === "other" ? other : grouped.get(unit.stage);
    if (!group) {
      continue;
    }
    group.items.push(unit);
    if (blockedCount(unit) > 0) {
      group.blockedTotal += 1;
    }
  }
  const columns = [];
  for (const def of BOARD_COLUMNS) {
    if (def.key === "done") {
      columns.push({
        ...def,
        days,
        items: finished,
        statusOf: (entry) => textValue(entry && entry.item && entry.item.status),
        blockedTotal: 0,
      });
      continue;
    }
    const group = grouped.get(def.key);
    group.items.sort(def.key === "queued" ? compareQueued : compareUnfinished);
    columns.push({
      ...def,
      items: group.items,
      statusOf: (unit) => textValue(unit && unit.status),
      blockedTotal: group.blockedTotal,
    });
  }
  if (other.items.length > 0) {
    other.items.sort(compareOther);
    columns.push({
      key: "other",
      label: "Other",
      items: other.items,
      statusOf: (unit) => textValue(unit && unit.status),
      blockedTotal: other.blockedTotal,
    });
  }
  return columns;
}

function uiGet(ui, key, fallback) {
  if (ui && typeof ui.get === "function") {
    const value = ui.get(key, fallback);
    return value === undefined ? fallback : value;
  }
  return fallback;
}

function uiSet(ui, key, value) {
  if (ui && typeof ui.set === "function") {
    ui.set(key, value);
  }
}

function uiHas(ui, key) {
  if (ui && typeof ui.has === "function") {
    return ui.has(key);
  }
  if (ui && typeof ui.get === "function") {
    return ui.get(key, undefined) !== undefined;
  }
  return false;
}

function pagerStored(ui, key) {
  const rawValue = Number(uiGet(ui, `pager:${key}`, 0));
  return Number.isFinite(rawValue) ? Math.max(0, Math.floor(rawValue)) : 0;
}

function pagerShown(ui, key, items, initial) {
  const list = Array.isArray(items) ? items : [];
  return Math.min(list.length, Math.max(initial, pagerStored(ui, key)));
}

function statusSortKey(status) {
  const rank = statusRank(status);
  return status === "" || rank === 99 ? 99 : rank;
}

function remainingStatusText(items, shown, statusOf) {
  const remaining = items.slice(shown);
  if (remaining.length === 0) {
    return "";
  }
  const counts = new Map();
  for (const item of remaining) {
    const status = textValue(statusOf(item));
    counts.set(status, (counts.get(status) || 0) + 1);
  }
  const ordered = [...counts.entries()].sort((left, right) => {
    const rankDelta = statusSortKey(left[0]) - statusSortKey(right[0]);
    if (rankDelta !== 0) {
      return rankDelta;
    }
    return compareText(left[0], right[0]);
  });
  return ordered
    .map(([status, count]) => t("{n} {status}", { n: num(count), status: statusText(status) }))
    .join(t(" · "));
}

function unitKeyOf(unit) {
  const key = textValue(unit && unit.key);
  if (key !== "") {
    return key;
  }
  return `${textValue(unit && unit.project)}:${itemId(unit && unit.item)}`;
}

function taskKeyOf(unit) {
  const task = unit && unit.task;
  if (!task || typeof task !== "object" || !task.item || typeof task.item !== "object") {
    return null;
  }
  if (task.item.id === undefined || task.item.id === null) {
    return null;
  }
  const project = textValue(task.project) || textValue(unit.project);
  return `task:${project}:${String(task.item.id)}`;
}

function doneTaskKey(entry) {
  const task = entry && entry.task;
  if (!task || typeof task !== "object") {
    return null;
  }
  const id = task.id !== undefined && task.id !== null
    ? task.id
    : (task.item && typeof task.item === "object" ? task.item.id : null);
  if (id === undefined || id === null) {
    return null;
  }
  const project = textValue(task.project) || textValue(entry.project);
  return `task:${project}:${String(id)}`;
}

function doneUnitKey(entry) {
  const key = textValue(entry && entry.key);
  if (key !== "") {
    return key;
  }
  return `${textValue(entry && entry.project)}:${itemId(entry && entry.item)}`;
}

function titleText(item) {
  return textValue(item && item.title) || t("Untitled");
}

function fullIssueText(item, dctx) {
  const entry = isObject(item) ? item : {};
  const issue = textValue(entry.issue).trim();
  return issue || issueLabel(entry, dctx);
}

// Not the catalog's list separator: Chinese joins name parts with a full-width comma.
function nameParts(...parts) {
  return parts.reduce((before, after) => t("{before}, {after}", { before, after }));
}

function cardAriaLabel(item, statusLabel, dctx, cue) {
  const base = nameParts(`${fullIssueText(item, dctx)} ${titleText(item)}`, statusLabel);
  return cue ? nameParts(base, cue) : base;
}

function longCueText(unit) {
  return longCue(unit) ? t("Unusually long (5× usual)") : "";
}

function sessionText(session) {
  const value = textValue(session);
  return value !== "" ? value : t("unassigned");
}

function longCue(unit) {
  if (!unit || textValue(unit.stage) === "done") {
    return false;
  }
  if (blockedList(unit).length > 0) {
    return false;
  }
  if (!unit.long) {
    return false;
  }
  const usual = Number(unit.usual);
  const elapsed = Number(unit.elapsed);
  if (!(usual > 0) || !Number.isFinite(elapsed)) {
    return false;
  }
  return elapsed >= 5 * usual;
}

function elapsedSignature(unit) {
  if (unit.elapsed === null || unit.elapsed === undefined) {
    return { value: "—", usual: null, title: null, long: false };
  }
  const elapsedText = dur(unit.elapsed);
  if (!unit.usual) {
    return {
      value: elapsedText,
      usual: t("no usual yet"),
      title: t("No usual duration: fewer than 5 records for this phase"),
      long: false,
    };
  }
  const ratio = unit.elapsed / unit.usual;
  const label = t("{elapsed} in this status, usually {usual} ({ratio}× usual)", {
    elapsed: elapsedText,
    usual: dur(unit.usual),
    ratio: ratio.toFixed(1),
  });
  return {
    value: elapsedText,
    usual: t("usual {d}", { d: dur(unit.usual) }),
    title: label,
    long: Boolean(unit.long),
  };
}

function relativeTimeText(at, now) {
  if (!Number.isFinite(at)) {
    return "—";
  }
  return t("{d} ago", { d: dur((now - at) / 1000) });
}

function dependencyStatus(dep) {
  if (dep && dep.unit && typeof dep.unit.status === "string" && dep.unit.status !== "") {
    return dep.unit.status;
  }
  if (dep && dep.item && typeof dep.item.status === "string" && dep.item.status !== "") {
    return dep.item.status;
  }
  return "not in view";
}

function waitElapsedText(wait, now) {
  const started = parseTime(wait && wait.started_at);
  return Number.isFinite(started) ? dur((now - started) / 1000) : t("time unknown");
}

function waitsForSignature(unit, dctx) {
  const blocked = blockedList(unit);
  if (blocked.length === 0) {
    return null;
  }
  const deps = arrayValue(unit.deps);
  const pending = arrayValue(unit.pending);
  const shown = deps.slice(0, CARD_WAITS_LIMIT);
  const rest = deps.length - shown.length;
  const parts = [{ after: t("after") }];
  if (shown.length > 0) {
    for (const rawDep of shown) {
      const dep = isObject(rawDep) ? rawDep : {};
      const item = isObject(dep.item) ? dep.item : null;
      if (!item) {
        parts.push({ text: textValue(dep.text) || t("Blocked") });
        continue;
      }
      const status = dependencyStatus(dep);
      parts.push({
        visible: issueLabel(item, dctx),
        full: fullIssueText(item, dctx),
        title: textValue(item.title),
        status: t(status),
        stage: dep.unit ? textValue(dep.unit.stage) : "outside",
      });
    }
    if (rest > 0) {
      parts.push({ more: t("+{n}", { n: num(rest) }) });
    }
  }
  if (pending.length > 0) {
    parts.push({ pending: tn(pending.length, "a decision", "{n} decisions") });
  }
  return parts;
}

function unitDetailsSignature(unit, model, dctx) {
  const task = unit && unit.task;
  const taskItem = isObject(task) && isObject(task.item) ? task.item : null;
  const deps = arrayValue(unit.deps);
  const pending = arrayValue(unit.pending);
  const waits = arrayValue(unit.waits);
  const dependents = arrayValue(unit.dependents);
  const shownDependents = dependents.slice(0, 24);
  return {
    task: taskItem
      ? {
          visible: issueLabel(taskItem, dctx),
          full: fullIssueText(taskItem, dctx),
          title: textValue(taskItem.title),
        }
      : null,
    project: !dctx.single && textValue(unit.project) !== "" ? textValue(unit.project) : null,
    session: textValue(unit.session) !== ""
      ? {
          name: textValue(unit.session),
          roleLabel: t(unit.role === "owner" ? "Owner" : "Assignee"),
        }
      : null,
    at: Number.isFinite(unit.at) ? absTime(unit.at) : null,
    usual: unit.usual
      ? t("{d} (median of {n} records)", {
          d: dur(unit.usual),
          n: num(unit.usualCount),
        })
      : t("No usual duration, fewer than 5 records"),
    deps: deps.map((rawDep) => {
      const dep = isObject(rawDep) ? rawDep : {};
      const item = isObject(dep.item) ? dep.item : null;
      if (!item) {
        return { text: textValue(dep.text) || t("Blocked") };
      }
      const status = dependencyStatus(dep);
      return {
        visible: issueLabel(item, dctx),
        full: fullIssueText(item, dctx),
        title: textValue(item.title),
        status: t(status),
        until: textValue(dep.until),
      };
    }),
    pending: pending.map((rawBlock) => {
      const block = isObject(rawBlock) ? rawBlock : {};
      return {
        label: block.kind === "pending" ? t("Waiting for a decision") : t("Blocked"),
        text: textValue(block.text) || t("Blocked"),
      };
    }),
    waits: waits.map((rawWait) => {
      const wait = isObject(rawWait) ? rawWait : {};
      const workItem = isObject(wait.work_item) ? wait.work_item : null;
      return {
        phrase: waitPhrase(wait, dctx),
        reason: textValue(wait.reason) || t("no reason"),
        workTitle: workItem ? textValue(workItem.title) : "",
        elapsed: waitElapsedText(wait, model.now),
      };
    }),
    dependents: shownDependents.map((rawDependent) => {
      const dep = isObject(rawDependent) ? rawDependent : {};
      const item = isObject(dep.item) ? dep.item : {};
      return {
        visible: issueLabel(item, dctx),
        full: fullIssueText(item, dctx),
        title: textValue(item.title),
        stage: textValue(dep.stage),
      };
    }),
    dependentsMore: dependents.length > 24
      ? t("and {n} more", { n: num(dependents.length - 24) })
      : null,
  };
}

const ISSUE_REF = /^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#([1-9]\d*)$/;

function boardedCheckPr(unit, model) {
  const entry = isObject(unit) ? unit : {};
  if (textValue(entry.status) !== "Boarded") {
    return null;
  }
  const project = textValue(entry.project);
  const issue = textValue(entry.item && entry.item.issue).trim();
  const match = ISSUE_REF.exec(issue);
  if (project === "" || match === null || match[1] !== project) {
    return null;
  }
  const tag = `#${match[2]}`;
  let bestId = -Infinity;
  let checkPr = null;
  for (const group of arrayValue(model && model.trains)) {
    if (!isObject(group) || textValue(group.project) !== project) {
      continue;
    }
    for (const target of arrayValue(group.targets)) {
      const detail = isObject(target && target.detail) ? target.detail : null;
      if (detail === null) {
        continue;
      }
      for (const segment of arrayValue(detail.segments)) {
        if (!isObject(segment) || textValue(segment.tag) !== tag) {
          continue;
        }
        const id = Number(segment.id);
        if (!Number.isFinite(id) || id <= 0 || id <= bestId) {
          continue;
        }
        bestId = id;
        checkPr =
          Number.isInteger(segment.check_pr) && segment.check_pr > 0
            ? segment.check_pr
            : null;
      }
    }
  }
  return checkPr;
}

function unitCardSignature(unit, model, ctx, dctx) {
  const unitKey = unitKeyOf(unit);
  const key = `card:${unitKey}`;
  const open = Boolean(uiGet(ctx && ctx.ui, key, false));
  const item = isObject(unit.item) ? unit.item : {};
  const blocked = blockedList(unit);
  const waits = arrayValue(unit.waits);
  const queuedText = unit.queued ? queuedWaitText(unit, dctx) : "";
  const statusRaw = textValue(unit.status) || textValue(item.status);
  const statusLabel = statusText(statusRaw);
  const checkPr =
    blocked.length === 0 && !unit.ready ? boardedCheckPr(unit, model) : null;
  return {
    kind: "unit",
    key,
    open,
    aria: cardAriaLabel(item, statusLabel, dctx, longCueText(unit)),
    summary: {
      issueVisible: issueLabel(item, dctx),
      issueFull: fullIssueText(item, dctx),
      title: titleText(item),
      status: statusLabel,
      statusRaw,
      tone: unit.warn || unit.long ? "warn" : "",
      session: textValue(unit.session) !== "" ? textValue(unit.session) : null,
      sessionText: sessionText(unit.session),
      longTag: longCue(unit) ? { text: t("5× usual"), title: longCueText(unit) } : null,
      readyTag: blocked.length === 0 && unit.ready && queuedText === "" ? t("ready to start") : null,
      waitTag: blocked.length === 0 && unit.ready && queuedText !== "" ? queuedText : null,
      waitsFor: waitsForSignature(unit, dctx),
      elapsed: blocked.length === 0 && !unit.ready ? elapsedSignature(unit) : null,
      checkPr,
      waitingTag: waits.length > 0 ? t("{n} waiting", { n: num(waits.length) }) : null,
      taskKey: taskKeyOf(unit),
      rootUnit: unit.task ? null : "true",
    },
    detail: unitDetailsSignature(unit, model, dctx),
  };
}

function doneCardSignature(entry, model, dctx) {
  const unitKey = doneUnitKey(entry);
  const item = isObject(entry.item) ? entry.item : {};
  const statusRaw = textValue(item.status) || textValue(entry.status);
  const task = isObject(entry.task) ? entry.task : null;
  const atFinite = Number.isFinite(entry.at);
  const taskKey = doneTaskKey(entry);
  const rootUnit = !taskKey && textValue(item.kind) === "unit" ? "true" : null;
  return {
    kind: "done",
    key: `card:${unitKey}`,
    summary: {
      issueVisible: issueLabel(item, dctx),
      issueFull: fullIssueText(item, dctx),
      title: titleText(item),
      status: statusText(statusRaw),
      statusRaw,
      session: textValue(entry.session) !== "" ? textValue(entry.session) : null,
      taskLabel: textValue(item.kind) === "task" ? t("task") : null,
      relative: relativeTimeText(entry.at, model.now),
      absolute: atFinite ? absTime(entry.at) : "",
      task: task
        ? {
            label: t("task"),
            visible: issueLabel(task, dctx),
            full: fullIssueText(task, dctx),
            title: titleText(task),
          }
        : null,
      taskKey,
      rootUnit,
    },
  };
}

function cardSignature(col, item, model, ctx, dctx) {
  return col.key === "done"
    ? doneCardSignature(item, model, dctx)
    : unitCardSignature(item, model, ctx, dctx);
}

function columnSignature(col, model, ctx, dctx) {
  const pagerKey = `board:${col.key}`;
  const stored = pagerStored(ctx && ctx.ui, pagerKey);
  const shown = pagerShown(ctx && ctx.ui, pagerKey, col.items, COLUMN_INITIAL);
  const remaining = col.items.length - shown;
  const remainingText = remaining > 0
    ? remainingStatusText(col.items, shown, col.statusOf)
    : "";
  const label = columnLabel(col);
  const countText = num(col.items.length);
  return {
    key: col.key,
    label,
    count: countText,
    ariaLabel: nameParts(label, countText),
    empty: col.items.length === 0,
    emptyText: col.items.length === 0 ? t("None") : null,
    blockedNote: col.blockedTotal > 0
      ? t("{n} waiting on dependencies", { n: num(col.blockedTotal) })
      : null,
    pager: {
      key: pagerKey,
      storageKey: `pager:${pagerKey}`,
      stored,
      shown,
      showMore: remaining > 0
        ? t("Show {n} more", { n: num(Math.min(COLUMN_STEP, remaining)) })
        : null,
      notShown: remaining > 0 ? t("{n} not shown", { n: num(remaining) }) : null,
      statuses: remainingText,
    },
    items: col.items.slice(0, shown).map((item) => cardSignature(col, item, model, ctx, dctx)),
  };
}

function planSectionId(task) {
  const project = textValue(task && task.project);
  const item = isObject(task && task.item) ? task.item : {};
  const key = textValue(task && task.key);
  if (key !== "") {
    return key;
  }
  return `task:${project}:${itemId(item)}`;
}

function planSections(model) {
  const scope = planProjectScope(model);
  const sections = [];
  for (const task of arrayValue(model.tasks)) {
    if (!isObject(task)) {
      continue;
    }
    const sectionId = planSectionId(task);
    sections.push({
      kind: "task",
      sectionId,
      stateKey: `plan:${sectionId}`,
      openKey: `plan:${sectionId}${scope}`,
      task,
      units: arrayValue(task.units),
    });
  }
  const rootUnits = arrayValue(model.rootUnits).filter(isObject);
  if (rootUnits.length > 0) {
    sections.push({
      kind: "root",
      sectionId: "root",
      stateKey: "plan:task:root",
      openKey: `plan:task:root${scope}`,
      task: null,
      units: rootUnits,
    });
  }
  return sections;
}

function planDefaultKey(sections) {
  const tasks = sections.filter((section) => section.kind === "task");
  const moving = tasks.find((section) =>
    section.units.some((unit) => textValue(unit && unit.stage) !== "queued"));
  if (moving) {
    return moving.stateKey;
  }
  return sections.length > 0 ? sections[0].stateKey : null;
}

function planSectionOpen(ui, section, defaultKey) {
  if (uiHas(ui, section.openKey)) {
    return Boolean(uiGet(ui, section.openKey, false));
  }
  return defaultKey !== null && section.stateKey === defaultKey;
}

function collectPlanRelations(selectedUnit) {
  const relation = new Map();
  if (!isObject(selectedUnit) || typeof selectedUnit.key !== "string" || selectedUnit.key === "") {
    return relation;
  }
  relation.set(selectedUnit.key, "selected");
  const blockers = new Set([selectedUnit.key]);
  const walkBlockers = (unit) => {
    for (const dep of arrayValue(unit && unit.deps)) {
      const target = dep && dep.unit;
      if (
        !isObject(target) ||
        typeof target.key !== "string" ||
        target.key === "" ||
        blockers.has(target.key)
      ) {
        continue;
      }
      blockers.add(target.key);
      if (!relation.has(target.key)) {
        relation.set(target.key, "blocker");
      }
      walkBlockers(target);
    }
  };
  walkBlockers(selectedUnit);
  const dependents = new Set([selectedUnit.key]);
  const walkDependents = (unit) => {
    for (const rawDependent of arrayValue(unit && unit.dependents)) {
      if (
        !isObject(rawDependent) ||
        typeof rawDependent.key !== "string" ||
        rawDependent.key === "" ||
        dependents.has(rawDependent.key)
      ) {
        continue;
      }
      dependents.add(rawDependent.key);
      if (!relation.has(rawDependent.key)) {
        relation.set(rawDependent.key, "dependent");
      }
      walkDependents(rawDependent);
    }
  };
  walkDependents(selectedUnit);
  return relation;
}

// The default task is kept per project, so switching projects opens the
// default task of the project switched to.
function planDefaultStateKey(model) {
  const project = textValue(model && model.project);
  return project === "" ? "plan:default" : `plan:default:${project}`;
}

function listedPlanDefault(sections, value) {
  if (typeof value !== "string" || value === "") {
    return null;
  }
  return sections.some((section) => section.stateKey === value) ? value : null;
}

function preparePlan(model, ctx) {
  const sections = planSections(model);
  const defaultStateKey = planDefaultStateKey(model);
  const storedDefault = listedPlanDefault(sections, uiGet(ctx && ctx.ui, defaultStateKey, null));
  const computedDefault = planDefaultKey(sections);
  const defaultKey = storedDefault !== null ? storedDefault : computedDefault;
  for (const section of sections) {
    section.open = planSectionOpen(ctx && ctx.ui, section, defaultKey);
  }
  const unitsByKey = new Map();
  for (const section of sections) {
    for (const unit of section.units) {
      if (isObject(unit) && typeof unit.key === "string" && unit.key !== "") {
        unitsByKey.set(unit.key, unit);
      }
    }
  }
  const rawSelected = uiGet(ctx && ctx.ui, "plan:selected", "");
  const selectedKey = typeof rawSelected === "string" ? rawSelected : "";
  const selectedUnit = selectedKey !== "" ? unitsByKey.get(selectedKey) || null : null;
  const relation = collectPlanRelations(selectedUnit);
  let selectedSectionId = null;
  if (selectedUnit) {
    const owner = sections.find((section) =>
      section.units.some((unit) => unit && unit.key === selectedUnit.key));
    selectedSectionId = owner ? owner.sectionId : null;
  }
  return {
    model,
    sections,
    defaultStateKey,
    storedDefault,
    computedDefault,
    defaultKey,
    selectedKey,
    selectedUnit,
    relation,
    selecting: Boolean(selectedUnit),
    selectedSectionId,
  };
}

function comparePlanUnits(left, right) {
  const leftDependents = arrayValue(left && left.dependents).length;
  const rightDependents = arrayValue(right && right.dependents).length;
  if (rightDependents !== leftDependents) {
    return rightDependents - leftDependents;
  }
  const idDelta = itemId(left && left.item) - itemId(right && right.item);
  if (idDelta !== 0) {
    return idDelta;
  }
  return compareProjectItem(left, right);
}

function planRelationOf(plan, unit) {
  if (!plan || !plan.relation || typeof plan.relation.get !== "function") {
    return "";
  }
  return plan.relation.get(unitKeyOf(unit)) || "";
}

function planRelationRank(plan, unit) {
  return planRelationOf(plan, unit) === "" ? 1 : 0;
}

function comparePlanUnitsForSelection(left, right, plan) {
  const relationDelta = planRelationRank(plan, left) - planRelationRank(plan, right);
  if (relationDelta !== 0) {
    return relationDelta;
  }
  return comparePlanUnits(left, right);
}

function planColumns(units, dctx, plan) {
  const list = arrayValue(units);
  const sorted = [...list].sort((left, right) => comparePlanUnitsForSelection(left, right, plan));
  const columns = [];
  const flight = sorted.filter((unit) => textValue(unit && unit.stage) !== "queued");
  if (flight.length > 0) {
    columns.push({
      key: "flight",
      title: t("Moving now"),
      note: t("in progress, in review, landing"),
      units: flight,
    });
  }
  const ready = sorted.filter((unit) => Boolean(unit && unit.ready));
  if (ready.length > 0) {
    columns.push({
      key: "ready",
      title: t("Dependencies met"),
      note: t("nothing in the way"),
      units: ready,
    });
  }
  let maxRank = 0;
  for (const unit of list) {
    const rank = Number.isFinite(Number(unit && unit.rank))
      ? Math.max(0, Math.floor(Number(unit.rank)))
      : 0;
    if (rank > maxRank) {
      maxRank = rank;
    }
  }
  for (let rank = 1; rank <= maxRank; rank += 1) {
    const stepUnits = sorted.filter((unit) =>
      textValue(unit && unit.stage) === "queued" && Number(unit && unit.rank) === rank);
    if (stepUnits.length === 0) {
      continue;
    }
    columns.push({
      key: `step${rank}`,
      title: t("Step {n}", { n: num(rank) }),
      note: rank === 1
        ? t("after the units moving now")
        : t("after step {n}", { n: num(rank - 1) }),
      units: stepUnits,
    });
  }
  return columns;
}

// Units inside a task belong to the task's project, so their issues read
// against it; the root group keeps the view's own project context.
function sectionContext(section, dctx) {
  const project = section && section.kind === "task" ? textValue(section.task && section.task.project) : "";
  return project === "" ? dctx : { ...dctx, single: true, project };
}

function planNodeData(unit, nctx, plan) {
  const entry = isObject(unit) ? unit : {};
  const item = isObject(entry.item) ? entry.item : {};
  const unitKey = unitKeyOf(entry);
  const statusRaw = textValue(entry.status) || textValue(item.status);
  const session = textValue(entry.session);
  const unblocks = Number(entry.unblocks);
  const hasUnblocks = Number.isFinite(unblocks) && unblocks > 0;
  const relation = planRelationOf(plan, entry);
  const issueFull = fullIssueText(item, nctx);
  const titleRaw = textValue(item.title);
  return {
    key: `plan:${unitKey}`,
    unitKey,
    issue: issueLabel(item, nctx),
    issueFull,
    tooltip: titleRaw !== "" ? `${issueFull} ${titleRaw}` : issueFull,
    titleRaw,
    title: titleText(item),
    statusRaw,
    statusText: statusText(statusRaw),
    session,
    unblocks: hasUnblocks ? t("unblocks {n}", { n: num(unblocks) }) : null,
    cue: entry.long ? t("Unusually long (5× usual)") : null,
    tone: entry.warn || entry.long ? "warn" : "",
    stage: textValue(entry.stage),
    relation,
    selected: relation === "selected",
  };
}

function planNodeSignature(unit, nctx, plan) {
  return planNodeData(unit, nctx, plan);
}

function planSelectedKey(ctx) {
  const value = uiGet(ctx && ctx.ui, "plan:selected", "");
  return typeof value === "string" ? value : "";
}

function fixPlanDefault(ctx, plan) {
  if (!plan || !plan.defaultKey) {
    return;
  }
  const stored = uiGet(ctx && ctx.ui, plan.defaultStateKey, null);
  if (listedPlanDefault(plan.sections, stored) === null) {
    uiSet(ctx && ctx.ui, plan.defaultStateKey, plan.defaultKey);
  }
}

function togglePlanSelection(ctx, plan, unitKey) {
  const current = planSelectedKey(ctx);
  uiSet(ctx && ctx.ui, "plan:selected", current === unitKey ? "" : unitKey);
  fixPlanDefault(ctx, plan);
}

function wirePlanNode(node, ctx, plan, unitKey) {
  const activate = () => togglePlanSelection(ctx, plan, unitKey);
  node.addEventListener("click", activate);
  node.addEventListener("keydown", (event) => {
    if (!event || event.target !== event.currentTarget) {
      return;
    }
    if (event.isTrusted && event.currentTarget.tagName === "BUTTON") {
      return;
    }
    if (event.key !== "Enter" && event.key !== " ") {
      return;
    }
    event.preventDefault();
    activate();
  });
  return node;
}

function planNode(unit, nctx, plan, ctx) {
  const data = planNodeData(unit, nctx, plan);
  const metaChildren = [data.statusText];
  if (data.session !== "") {
    metaChildren.push(
      t(" · "),
      h("span", { class: "plan-node-session", title: data.session }, raw(data.session)),
    );
  }
  const refNode = ref(isObject(unit) && isObject(unit.item) ? unit.item : {}, nctx, { link: false });
  refNode.classList.add("plan-node-ref");
  refNode.removeAttribute("title");
  const node = h(
    "button",
    {
      type: "button",
      class: "plan-node",
      "aria-pressed": data.selected ? "true" : "false",
      title: data.tooltip,
      data: {
        key: data.key,
        renderKey: `plan-node:${data.unitKey}`,
        focusKey: data.key,
        unit: data.unitKey,
        stage: data.stage,
        tone: data.tone,
        relation: data.relation,
      },
    },
    h(
      "span",
      { class: "plan-node-head" },
      h("i", { class: "dot", "aria-hidden": "true" }),
      refNode,
      data.unblocks ? h("span", { class: "muted nowrap" }, data.unblocks) : null,
    ),
    h(
      "span",
      { class: "plan-node-title" },
      raw(data.titleRaw) || t("Untitled"),
    ),
    h("span", { class: "plan-node-meta muted" }, metaChildren),
    data.cue ? h("span", { class: "plan-node-cue" }, data.cue) : null,
  );
  return wirePlanNode(node, ctx, plan, data.unitKey);
}

function waitLineSignature(wait, dctx) {
  const entry = isObject(wait) ? wait : {};
  const workItem = isObject(entry.work_item) ? entry.work_item : null;
  return {
    phrase: waitPhrase(entry, dctx),
    reason: textValue(entry.reason) || t("no reason"),
    reasonHtml: typeof entry.reason_html === "string" ? entry.reason_html : null,
    registrationLoad: waitLoadText(entry),
    workTitle: workItem ? textValue(workItem.title) : "",
    elapsed: waitElapsedText(entry, dctx.now),
  };
}

function planSummaryData(section, dctx) {
  if (section.kind === "root") {
    return {
      kind: "root",
      refVisible: null,
      refFull: null,
      titleRaw: "",
      title: t("Units without a task"),
      ownerText: null,
      progress: null,
      landed: null,
      totalText: null,
      stepsLeft: 0,
      stepsText: null,
      stepsTitle: null,
      openText: t("{n} open", { n: num(section.units.length) }),
      waits: [],
    };
  }
  const task = isObject(section.task) ? section.task : {};
  const item = isObject(task.item) ? task.item : {};
  const counts = isObject(task.counts) ? task.counts : {};
  const allLength = arrayValue(task.all).length;
  const rawTotal = Number(task.total);
  const total = Number.isFinite(rawTotal) ? rawTotal : allLength;
  const rawLanded = Number(task.landed);
  const landed = Number.isFinite(rawLanded) ? rawLanded : 0;
  const rawSteps = Number(task.stepsLeft);
  const stepsLeft = Number.isFinite(rawSteps) && rawSteps > 0 ? Math.floor(rawSteps) : 0;
  const breakdown = breakdownText(counts);
  const ownerRaw = textValue(task.owner);
  return {
    kind: "task",
    refVisible: issueLabel(item, dctx),
    refFull: fullIssueText(item, dctx),
    titleRaw: textValue(item.title),
    title: textValue(item.title) || t("Untitled task"),
    ownerText: ownerRaw !== "" ? t("owner {name}", { name: ownerRaw }) : t("no owner"),
    progress: { counts, total: allLength, breakdown },
    landed: num(landed),
    totalText: t("{n} landed", { n: num(total) }),
    stepsLeft,
    stepsText: stepsLeft > 0
      ? tn(stepsLeft, "{n} dependency step to go", "{n} dependency steps to go")
      : null,
    stepsTitle: stepsLeft > 0
      ? t("Longest chain of unmet dependencies behind the units that are moving now")
      : null,
    openText: null,
    waits: arrayValue(task.waits).map((wait) => waitLineSignature(wait, dctx)),
  };
}

function planSelectedSignature(selectedUnit, model, dctx) {
  const entry = isObject(selectedUnit) ? selectedUnit : {};
  const item = isObject(entry.item) ? entry.item : {};
  const statusRaw = textValue(entry.status) || textValue(item.status);
  return {
    unit: unitKeyOf(entry),
    refVisible: issueLabel(item, dctx),
    refFull: fullIssueText(item, dctx),
    title: titleText(item),
    statusRaw,
    statusText: statusText(statusRaw),
    longTag: longCue(entry) ? { text: t("5× usual"), title: longCueText(entry) } : null,
    blockerLegend: t("must finish first"),
    dependentLegend: t("waits for this"),
    clear: t("Clear selection"),
    details: unitDetailsSignature(entry, model, dctx),
  };
}

function planColumnSignature(section, column, ctx, dctx, plan) {
  const pagerKey = `plan:${section.sectionId}:${column.key}`;
  const stored = pagerStored(ctx && ctx.ui, pagerKey);
  const shown = pagerShown(ctx && ctx.ui, pagerKey, column.units, PLAN_NODE_INITIAL);
  const remaining = column.units.length - shown;
  return {
    key: pagerKey,
    group: column.key,
    title: column.title,
    note: column.note,
    count: num(column.units.length),
    ariaLabel: nameParts(column.title, num(column.units.length)),
    pager: {
      key: pagerKey,
      storageKey: `pager:${pagerKey}`,
      stored,
      shown,
      showMore: remaining > 0
        ? t("Show {n} more", { n: num(Math.min(PLAN_NODE_STEP, remaining)) })
        : null,
      notShown: remaining > 0 ? t("{n} not shown", { n: num(remaining) }) : null,
    },
    units: column.units.slice(0, shown).map((unit) => planNodeSignature(unit, sectionContext(section, dctx), plan)),
  };
}

function planSectionSignature(section, ctx, dctx, model, plan) {
  const summary = planSummaryData(section, dctx);
  const open = Boolean(section.open);
  let columns = null;
  let emptyText = null;
  if (open) {
    if (section.units.length === 0) {
      emptyText = t("No open unit.");
    } else {
      const groups = planColumns(section.units, dctx, plan);
      columns = groups.map((column) =>
        planColumnSignature(section, column, ctx, dctx, plan));
      if (columns.length === 0) {
        emptyText = t("No open unit.");
      }
    }
  }
  const selectedHere = open && plan.selectedUnit &&
    section.units.some((unit) => unit && unit.key === plan.selectedUnit.key)
    ? plan.selectedUnit
    : null;
  return {
    key: section.stateKey,
    section: section.sectionId,
    kind: section.kind,
    open,
    summary,
    groupStructure: (columns || []).map((column) => ({
      key: column.group,
      units: column.units.map((node) => ({
        key: node.unitKey,
        relation: node.relation,
      })),
    })),
    emptyText,
    columns,
    selectedDetail: selectedHere
      ? planSelectedSignature(selectedHere, model, dctx)
      : null,
  };
}

function planSignature(model, ctx, prepared, dctx) {
  const plan = prepared.plan;
  const sections = plan.sections;
  const pagerKey = "plan:tasks";
  const stored = pagerStored(ctx && ctx.ui, pagerKey);
  const shown = pagerShown(ctx && ctx.ui, pagerKey, sections, PLAN_TASK_INITIAL);
  const remaining = sections.length - shown;
  return {
    key: "plan",
    hint: t("Each step can start once the step before it is done. Select a unit to trace what it waits for and what waits for it. Steps count unmet dependencies only."),
    defaultKey: plan.defaultKey,
    selectedKey: plan.selectedKey,
    selectedUnit: plan.selectedUnit ? plan.selectedUnit.key : null,
    selectedSection: plan.selectedSectionId,
    selecting: Boolean(plan.selecting),
    emptyText: sections.length === 0 ? t("No open task.") : null,
    pager: {
      key: pagerKey,
      storageKey: `pager:${pagerKey}`,
      stored,
      shown,
      showMore: remaining > 0
        ? t("Show {n} more", { n: num(Math.min(PLAN_TASK_STEP, remaining)) })
        : null,
      notShown: remaining > 0 ? t("{n} not shown", { n: num(remaining) }) : null,
    },
    sections: sections.slice(0, shown).map((section) =>
      planSectionSignature(section, ctx, dctx, model, plan)),
  };
}

function viewSignature(model, ctx, prepared) {
  const units = arrayValue(model.units);
  const tasks = arrayValue(model.tasks);
  const mode = prepared.mode;
  const localeCode = ctx && typeof ctx.locale === "string" ? ctx.locale : locale();
  const dctx = displayContext(model, ctx);
  const signature = {
    view: "work",
    mode,
    locale: localeCode,
    language: locale(),
    project: textValue(model.project),
    single: Boolean(model.ctx && model.ctx.single),
    title: t(mode === "plan" ? "Plan" : "Board"),
    layoutLabel: t("Work layout"),
    counts: {
      units: tn(units.length, "{n} open unit", "{n} open units"),
      tasks: tn(tasks.length, "{n} open task", "{n} open tasks"),
    },
    buttons: [
      { key: "work-mode:board", text: t("Board"), pressed: mode === "board" },
      { key: "work-mode:plan", text: t("Plan"), pressed: mode === "plan" },
    ],
  };
  if (mode === "plan") {
    return { ...signature, plan: planSignature(model, ctx, prepared, dctx) };
  }
  return {
    ...signature,
    doneDays: {
      label: t("Days shown in the Done column"),
      days: prepared.doneDays,
      buttons: DONE_DAYS_OPTIONS.map((days) => plural(days, "day")),
    },
    columns: prepared.columns.map((col) => columnSignature(col, model, ctx, dctx)),
  };
}

function modeButton(key, labelKey, mode, ctx) {
  const active = mode === key;
  return h(
    "button",
    {
      type: "button",
      class: "seg",
      "aria-pressed": active ? "true" : "false",
      "data-focus-key": `work-mode:${key}`,
      data: { key: `work-mode:${key}`, renderKey: `work-mode:${key}` },
      onclick: () => {
        if (ctx && typeof ctx.navigate === "function") {
          ctx.navigate("work", key);
        }
      },
    },
    t(labelKey),
  );
}

function setPagerTooltip(control, col, shown) {
  const text = shown < col.items.length ? remainingStatusText(col.items, shown, col.statusOf) : "";
  if (text === "") {
    control.removeAttribute("title");
  } else {
    control.setAttribute("title", text);
  }
}

function assignFocusKey(node, key) {
  if (
    node &&
    node.nodeType === 1 &&
    (node.tagName === "A" || node.tagName === "BUTTON") &&
    !node.hasAttribute("data-focus-key")
  ) {
    node.setAttribute("data-focus-key", key);
  }
  return node;
}

function ensureFocusKeys(node, prefix) {
  let index = 0;
  const visit = (entry) => {
    if (!entry || entry.nodeType !== 1) {
      return;
    }
    if (
      (entry.tagName === "A" || entry.tagName === "BUTTON") &&
      !entry.hasAttribute("data-focus-key")
    ) {
      entry.setAttribute("data-focus-key", `${prefix}:${index}`);
      index += 1;
    }
    for (const child of Array.from(entry.childNodes || [])) {
      visit(child);
    }
  };
  visit(node);
  return node;
}

function tagExtra(message, tone, iconName, extraClass, extraData, options) {
  const node = tag(message, tone, iconName, options);
  if (extraClass) {
    node.classList.add(extraClass);
  }
  if (extraData && typeof extraData === "object") {
    for (const [name, value] of Object.entries(extraData)) {
      if (value === null || value === undefined || value === false) {
        continue;
      }
      node.setAttribute(`data-${name}`, value === true ? "" : String(value));
    }
  }
  return node;
}

function encodeId(value) {
  return String(value).replace(/[^A-Za-z0-9]/g, (ch) => `_${ch.charCodeAt(0).toString(16)}`);
}

function cardDetailId(key) {
  return `card-detail-${encodeId(key)}`;
}

function cardSession(session, showUnassigned) {
  const value = textValue(session);
  if (value !== "") {
    return h("span", { class: "muted card-session", title: value }, raw(value));
  }
  if (!showUnassigned) {
    return null;
  }
  return h("span", { class: "muted card-session" }, t("unassigned"));
}

function buildUnitDetailContent(unit, dctx, unitKey) {
  const node = unitDetails(unit, dctx);
  return ensureFocusKeys(node, `card-details:${unitKey}`);
}

function makeCardToggle(ctx, key, buildDetail) {
  return (event, fallback) => {
    const liveCard =
      event && event.currentTarget && event.currentTarget.nodeType === 1
        ? event.currentTarget
        : fallback;
    if (!liveCard || typeof liveCard.querySelector !== "function") {
      return;
    }
    const domOpen = liveCard.getAttribute("aria-expanded") === "true";
    const current = Boolean(uiGet(ctx && ctx.ui, key, domOpen));
    const next = !current;
    uiSet(ctx && ctx.ui, key, next);
    liveCard.setAttribute("aria-expanded", next ? "true" : "false");
    const liveDetail = liveCard.querySelector(".card-detail");
    if (!liveDetail) {
      return;
    }
    liveDetail.hidden = !next;
    if (next && !liveDetail.firstChild) {
      const content = buildDetail();
      if (content) {
        liveDetail.appendChild(content);
      }
    }
  };
}

const cardsPressedInDetail = new WeakSet();

function wireCard(card, ctx, key, buildDetail) {
  const toggle = makeCardToggle(ctx, key, buildDetail);
  card.addEventListener("pointerdown", (event) => {
    const target = event.target;
    if (target && typeof target.closest === "function" && target.closest(".card-detail")) {
      cardsPressedInDetail.add(event.currentTarget);
    } else {
      cardsPressedInDetail.delete(event.currentTarget);
    }
  });
  card.addEventListener("click", (event) => {
    const pressedInDetail = cardsPressedInDetail.delete(event && event.currentTarget);
    const target = event && event.target;
    if (pressedInDetail || (target && typeof target.closest === "function" && target.closest("a, button, .card-detail"))) {
      return;
    }
    toggle(event, card);
  });
  card.addEventListener("keydown", (event) => {
    if (!event || event.target !== event.currentTarget) {
      return;
    }
    if (event.key !== "Enter" && event.key !== " ") {
      return;
    }
    event.preventDefault();
    toggle(event, card);
  });
  return card;
}

function buildPager(col, model, ctx, dctx) {
  const pagerKey = `board:${col.key}`;
  const box = pager(
    ctx && ctx.ui,
    pagerKey,
    col.items,
    (item) => (col.key === "done"
      ? doneCard(item, dctx)
      : unitCard(item, model, ctx, dctx)),
    COLUMN_INITIAL,
    COLUMN_STEP,
  );
  box.setAttribute("data-key", `pager:${pagerKey}`);
  box.setAttribute("data-render-key", `pager:${pagerKey}`);
  const control = box.querySelector(".pager-more");
  if (!control) {
    return box;
  }
  setPagerTooltip(control, col, pagerShown(ctx && ctx.ui, pagerKey, col.items, COLUMN_INITIAL));
  return box;
}

function cardWaits(entry, dctx, unitKey) {
  const chips = waitsFor(entry, dctx, CARD_WAITS_LIMIT);
  if (!chips) {
    return tag(t("Blocked"), "warn", "alert");
  }
  return ensureFocusKeys(chips, `card-waits:${unitKey}`);
}

function unitCard(unit, model, ctx, dctx) {
  const entry = isObject(unit) ? unit : {};
  const unitKey = unitKeyOf(entry);
  const key = `card:${unitKey}`;
  const detailId = cardDetailId(key);
  const open = Boolean(uiGet(ctx && ctx.ui, key, false));
  const item = isObject(entry.item) ? entry.item : {};
  const rawTitle = textValue(item.title);
  const blocked = blockedList(entry);
  const waits = arrayValue(entry.waits);
  const queuedText = entry.queued ? queuedWaitText(entry, dctx) : "";
  const statusRaw = textValue(entry.status) || textValue(item.status);
  const checkPr =
    blocked.length === 0 && !entry.ready ? boardedCheckPr(entry, model) : null;
  const refNode = assignFocusKey(ref(item, dctx), `card-issue:${unitKey}`);
  const titleRow = h(
    "div",
    { class: "card-title" },
    refNode,
    h("span", { class: "card-text", title: rawTitle }, raw(rawTitle) || t("Untitled")),
  );
  const meta = h(
    "div",
    { class: "card-meta" },
    pill(statusRaw),
    cardSession(entry.session, true),
  );
  const footChildren = [];
  if (blocked.length > 0) {
    footChildren.push(cardWaits(entry, dctx, unitKey));
  } else if (entry.ready && queuedText !== "") {
    footChildren.push(tag(queuedText, "info", "wait"));
  } else if (entry.ready) {
    footChildren.push(tag(t("ready to start"), "good", "check"));
  } else {
    footChildren.push(elapsedMeter(entry));
    if (checkPr !== null) {
      footChildren.push(
        assignFocusKey(pullRef(entry.project, checkPr), `card-pr:${unitKey}`),
      );
    }
  }
  const cue = longCueText(entry);
  if (cue !== "") {
    footChildren.push(longCueChip(entry));
  }
  if (waits.length > 0) {
    footChildren.push(
      tagExtra(
        t("{n} waiting", { n: num(waits.length) }),
        "info",
        "wait",
        "summary-waits",
      ),
    );
  }
  const foot = h("div", { class: "card-foot" }, footChildren);
  const detail = h(
    "div",
    {
      class: "card-detail",
      id: detailId,
      hidden: open ? null : true,
      "data-render-key": `card-detail:${unitKey}`,
    },
    open ? buildUnitDetailContent(entry, dctx, unitKey) : null,
  );
  const card = h(
    "article",
    {
      class: "card",
      role: "button",
      tabindex: "0",
      "aria-expanded": open ? "true" : "false",
      "aria-controls": detailId,
      "aria-label": cardAriaLabel(item, statusText(statusRaw), dctx, cue),
      data: {
        key,
        renderKey: key,
        focusKey: key,
        unit: unitKey,
        tone: entry.warn || entry.long ? "warn" : "",
        taskKey: taskKeyOf(entry),
        rootUnit: entry.task ? null : "true",
      },
    },
    titleRow,
    meta,
    foot,
    detail,
  );
  return wireCard(card, ctx, key, () => buildUnitDetailContent(entry, dctx, unitKey));
}

function doneCard(entry, dctx) {
  const value = isObject(entry) ? entry : {};
  const unitKey = doneUnitKey(value);
  const key = `card:${unitKey}`;
  const item = isObject(value.item) ? value.item : {};
  const rawTitle = textValue(item.title);
  const task = isObject(value.task) ? value.task : null;
  const taskKey = doneTaskKey(value);
  const refNode = assignFocusKey(ref(item, dctx), `card-issue:${unitKey}`);
  const titleRow = h(
    "div",
    { class: "card-title" },
    refNode,
    h("span", { class: "card-text", title: rawTitle }, raw(rawTitle) || t("Untitled")),
  );
  const meta = h(
    "div",
    { class: "card-meta" },
    pill(textValue(item.status) || textValue(value.status)),
    textValue(item.kind) === "task"
      ? h("span", { class: "muted card-kind" }, t("task"))
      : null,
    h("span", { class: "muted card-time" }, since(value.at, dctx.now)),
    cardSession(value.session, false),
    task
      ? h(
          "span",
          { class: "muted nowrap card-task" },
          t("task"),
          " ",
          assignFocusKey(ref(task, dctx), `card-task:${unitKey}`),
        )
      : null,
  );
  return h(
    "article",
    {
      class: "card card-done",
      data: {
        key,
        renderKey: key,
        unit: unitKey,
        done: "true",
        taskKey,
        rootUnit: !taskKey && textValue(item.kind) === "unit" ? "true" : null,
      },
    },
    titleRow,
    meta,
  );
}

function buildPlanSummary(section, data, dctx) {
  if (data.kind !== "task") {
    return h(
      "span",
      { class: "plan-task" },
      h(
        "span",
        { class: "task-head" },
        h("span", { class: "task-title" }, data.title),
        h("span", { class: "muted nowrap plan-open" }, data.openText),
      ),
    );
  }
  const bar = progressBar(data.progress.counts, data.progress.total, data.progress.breakdown);
  const breakdown = h("span", { class: "muted plan-progress-text" }, data.progress.breakdown);
  return h(
    "span",
    { class: "plan-task" },
    h(
      "span",
      { class: "task-head" },
      ref(isObject(section.task) ? section.task.item : {}, dctx, { link: false }),
      h(
        "span",
        { class: "task-title", title: data.titleRaw || null },
        raw(data.titleRaw) || t("Untitled task"),
      ),
      h("span", { class: "muted nowrap plan-owner", title: data.ownerText }, data.ownerText),
    ),
    h(
      "span",
      { class: "task-progress" },
      bar,
      h(
        "span",
        { class: "task-landed nowrap" },
        h("strong", null, data.landed),
        " / ",
        data.totalText,
      ),
    ),
    h(
      "span",
      { class: "task-foot" },
      breakdown,
      data.stepsText
        ? h("span", { class: "muted nowrap plan-steps", title: data.stepsTitle }, data.stepsText)
        : null,
    ),
  );
}

function buildPlanColumn(section, column, ctx, dctx, plan) {
  const nctx = sectionContext(section, dctx);
  const columnKey = `plan:${section.sectionId}:${column.key}`;
  const pagerKey = columnKey;
  const countText = num(column.units.length);
  const header = h(
    "header",
    { class: "plan-head" },
    h("h4", null, column.title, h("span", { class: "count" }, countText)),
    h("span", { class: "muted" }, column.note),
  );
  const box = pager(
    ctx && ctx.ui,
    pagerKey,
    column.units,
    (unit) => planNode(unit, nctx, plan, ctx),
    PLAN_NODE_INITIAL,
    PLAN_NODE_STEP,
  );
  box.setAttribute("data-key", `pager:${pagerKey}`);
  box.setAttribute("data-render-key", `pager:${pagerKey}`);
  return h(
    "section",
    {
      class: "plan-column",
      "aria-label": nameParts(column.title, countText),
      data: {
        key: columnKey,
        renderKey: `plan-column:${section.sectionId}:${column.key}`,
        group: column.key,
      },
    },
    header,
    box,
  );
}

function buildPlanGrid(section, ctx, dctx, plan) {
  if (section.units.length === 0) {
    return empty(t("No open unit."));
  }
  const columns = planColumns(section.units, dctx, plan);
  if (columns.length === 0) {
    return empty(t("No open unit."));
  }
  const firstKey = unitKeyOf(section.units[0]);
  const scrollKey = `plan:${firstKey}`;
  return h(
    "div",
    {
      class: "plan-grid",
      data: {
        key: `plan-grid:${section.sectionId}`,
        renderKey: `plan-grid:${section.sectionId}`,
        scrollKey,
        scroll: scrollKey,
      },
    },
    columns.map((column) => buildPlanColumn(section, column, ctx, dctx, plan)),
  );
}

function wirePlanClear(button, ctx, plan, unitKey) {
  const activate = (event, fallback) => {
    const liveButton =
      event && event.currentTarget && event.currentTarget.nodeType === 1
        ? event.currentTarget
        : fallback;
    if (!liveButton) {
      return;
    }
    const livePlan =
      liveButton.closest && liveButton.closest(".plan")
        ? liveButton.closest(".plan")
        : null;
    if (livePlan) {
      const selectedNode = Array.from(livePlan.querySelectorAll(".plan-node"))
        .find((node) => node.getAttribute("data-unit") === unitKey);
      if (selectedNode && typeof selectedNode.focus === "function") {
        try {
          selectedNode.focus({ preventScroll: true });
        } catch {
          selectedNode.focus();
        }
      }
    }
    uiSet(ctx && ctx.ui, "plan:selected", "");
    fixPlanDefault(ctx, plan);
  };
  button.addEventListener("click", (event) => activate(event, button));
  button.addEventListener("keydown", (event) => {
    if (!event || event.target !== event.currentTarget) {
      return;
    }
    if (event.isTrusted && event.currentTarget.tagName === "BUTTON") {
      return;
    }
    if (event.key !== "Enter" && event.key !== " ") {
      return;
    }
    event.preventDefault();
    activate(event, button);
  });
  return button;
}

function longCueChip(unit) {
  const cue = longCueText(unit);
  if (cue === "") {
    return null;
  }
  return tagExtra(t("5× usual"), "warn", "clock", "stuck-cue", null, { label: cue });
}

function buildPlanSelected(section, selectedUnit, ctx, dctx, plan) {
  const entry = isObject(selectedUnit) ? selectedUnit : {};
  const unitKey = unitKeyOf(entry);
  const item = isObject(entry.item) ? entry.item : {};
  const statusRaw = textValue(entry.status) || textValue(item.status);
  const refNode = assignFocusKey(ref(item, dctx), `plan-selected-link:${unitKey}`);
  const titleNode = h(
    "strong",
    { class: "plan-selected-title" },
    raw(textValue(item.title)) || t("Untitled"),
  );
  const clearButton = wirePlanClear(
    h(
      "button",
      {
        type: "button",
        class: "plan-clear",
        "data-focus-key": "plan-clear",
      },
      t("Clear selection"),
    ),
    ctx,
    plan,
    unitKey,
  );
  const head = h(
    "div",
    { class: "plan-selected-head" },
    refNode,
    titleNode,
    pill(statusRaw),
    longCueChip(entry),
    h(
      "span",
      { class: "legend" },
      h("span", { class: "legend-key", data: { relation: "blocker" } }, t("must finish first")),
      h("span", { class: "legend-key", data: { relation: "dependent" } }, t("waits for this")),
    ),
    clearButton,
  );
  const details = ensureFocusKeys(unitDetails(entry, dctx), `plan-selected-detail:${unitKey}`);
  return h(
    "section",
    {
      class: "plan-selected",
      data: {
        key: `plan-selected:${section.sectionId}`,
        renderKey: `plan-selected:${section.sectionId}`,
        unit: unitKey,
      },
    },
    head,
    details,
  );
}

function buildPlanSectionBody(section, ctx, dctx, plan) {
  const nodes = [buildPlanGrid(section, ctx, dctx, plan)];
  if (
    plan.selectedUnit &&
    section.units.some((unit) => unit && unit.key === plan.selectedUnit.key)
  ) {
    nodes.push(buildPlanSelected(section, plan.selectedUnit, ctx, dctx, plan));
  }
  return nodes;
}

function markLazyRoot(node) {
  if (node && node.nodeType === 1) {
    node[Symbol.for("devflow.lazy-listeners")] = true;
  }
  return node;
}

function wirePlanGroup(group, button, ctx, plan, section, dctx) {
  const toggle = (event, fallback) => {
    const liveButton =
      event && event.currentTarget && event.currentTarget.nodeType === 1
        ? event.currentTarget
        : fallback;
    if (!liveButton) {
      return;
    }
    const liveGroup =
      liveButton.closest && liveButton.closest(".plan-group")
        ? liveButton.closest(".plan-group")
        : group;
    fixPlanDefault(ctx, plan);
    const next = liveButton.getAttribute("aria-expanded") !== "true";
    uiSet(ctx && ctx.ui, section.openKey, next);
    liveButton.setAttribute("aria-expanded", next ? "true" : "false");
    const liveBody = liveGroup ? liveGroup.querySelector(".disclosure-body") : null;
    if (liveBody) {
      liveBody.hidden = !next;
    }
    // Setting the state renders the view again, which opens the section with
    // the current model; the body of this build fills in only when that did not.
    const body = liveGroup && liveGroup.isConnected ? liveGroup.querySelector(".disclosure-body") : null;
    if (next && body && !body.firstChild) {
      for (const child of buildPlanSectionBody(section, ctx, dctx, plan)) {
        body.appendChild(markLazyRoot(child));
      }
    }
  };
  button.addEventListener("click", (event) => toggle(event, button));
  button.addEventListener("keydown", (event) => {
    if (!event || event.target !== event.currentTarget) {
      return;
    }
    if (event.isTrusted && event.currentTarget.tagName === "BUTTON") {
      return;
    }
    if (event.key !== "Enter" && event.key !== " ") {
      return;
    }
    event.preventDefault();
    toggle(event, button);
  });
  return group;
}

function planProjectScope(model) {
  const project = textValue(model && model.project);
  return project === "" ? "" : `@${project}`;
}

function buildPlanGroup(section, ctx, dctx, plan) {
  const open = Boolean(section.open);
  const data = planSummaryData(section, dctx);
  const bodyId = `plan-body-${encodeId(section.stateKey)}`;
  // No data-state-key: the renderer would put back the expanded state the
  // toggle had before a refresh over a default task chosen again.
  const button = h(
    "button",
    {
      type: "button",
      class: "disclosure-toggle plan-toggle",
      "data-focus-key": section.stateKey,
      "aria-expanded": open ? "true" : "false",
      "aria-controls": bodyId,
    },
    icon("chevron"),
    buildPlanSummary(section, data, dctx),
  );
  const taskWaits = section.kind === "task" && isObject(section.task)
    ? arrayValue(section.task.waits)
    : [];
  const waitsNode = taskWaits.length > 0
    ? h(
        "div",
        { class: "plan-task-waits" },
        taskWaits.map((wait) => waitLine(wait, dctx)),
      )
    : null;
  const body = h(
    "div",
    {
      class: "disclosure-body",
      id: bodyId,
      hidden: open ? null : true,
      "data-render-key": `plan-body:${section.sectionId}`,
    },
    open ? buildPlanSectionBody(section, ctx, dctx, plan) : null,
  );
  const group = h(
    "div",
    {
      class: "plan-group",
      data: {
        key: section.stateKey,
        renderKey: `plan-group:${section.sectionId}${planProjectScope(plan && plan.model)}`,
        section: section.sectionId,
        kind: section.kind,
      },
    },
    h("div", { class: "plan-group-head" }, button, waitsNode),
    body,
  );
  return wirePlanGroup(group, button, ctx, plan, section, dctx);
}

function buildPlan(model, ctx, prepared) {
  const dctx = displayContext(model, ctx);
  const plan = prepared.plan;
  const hint = h(
    "p",
    { class: "muted plan-hint" },
    t("Each step can start once the step before it is done. Select a unit to trace what it waits for and what waits for it. Steps count unmet dependencies only."),
  );
  let content;
  if (plan.sections.length === 0) {
    content = empty(t("No open task."));
  } else {
    content = pager(
      ctx && ctx.ui,
      "plan:tasks",
      plan.sections,
      (section) => buildPlanGroup(section, ctx, dctx, plan),
      PLAN_TASK_INITIAL,
      PLAN_TASK_STEP,
    );
    content.setAttribute("data-key", "pager:plan:tasks");
    content.setAttribute("data-render-key", "pager:plan:tasks");
  }
  fixPlanDefault(ctx, plan);
  return h(
    "div",
    {
      class: "plan",
      data: {
        key: "plan",
        renderKey: "plan",
        selecting: plan.selecting ? "true" : "false",
      },
    },
    hint,
    content,
  );
}

function buildColumn(col, model, ctx, dctx) {
  const label = columnLabel(col);
  const countText = num(col.items.length);
  const header = h(
    "header",
    { class: "board-head" },
    h("i", { class: "dot", "aria-hidden": "true" }),
    h("h3", null, label),
    h("span", { class: "count" }, countText),
    col.blockedTotal > 0
      ? h(
          "span",
          { class: "muted board-note" },
          t("{n} waiting on dependencies", { n: num(col.blockedTotal) }),
        )
      : null,
  );
  const body = col.items.length > 0
    ? buildPager(col, model, ctx, dctx)
    : empty(t("None"));
  return h(
    "section",
    {
      class: "board-column",
      "aria-label": nameParts(label, countText),
      data: {
        key: `board-column:${col.key}`,
        renderKey: `board-column:${col.key}`,
        stage: col.key,
        empty: String(col.items.length === 0),
      },
    },
    header,
    h("div", { class: "board-cards" }, body),
  );
}

function buildView(model, ctx, prepared) {
  const dctx = displayContext(model, ctx);
  const units = arrayValue(model.units);
  const tasks = arrayValue(model.tasks);
  const counts = h(
    "span",
    { class: "muted work-counts" },
    `${tn(units.length, "{n} open unit", "{n} open units")}${t(" · ")}${tn(tasks.length, "{n} open task", "{n} open tasks")}`,
  );
  const mode = prepared.mode;
  const toggle = h(
    "span",
    { class: "segmented work-layout", role: "group", "aria-label": t("Work layout") },
    modeButton("board", "Board", mode, ctx),
    modeButton("plan", "Plan", mode, ctx),
  );
  const days = mode === "plan"
    ? null
    : daysPicker(
        ctx && ctx.ui,
        DONE_DAYS_KEY,
        DONE_DAYS_OPTIONS,
        DONE_DAYS_DEFAULT,
        t("Days shown in the Done column"),
      );
  const body = mode === "plan"
    ? buildPlan(model, ctx, prepared)
    : h(
        "div",
        {
          class: "board",
          data: {
            key: "board",
            renderKey: "board",
            scrollKey: "board",
            scroll: "board",
          },
        },
        prepared.columns.map((col) => buildColumn(col, model, ctx, dctx)),
      );
  const node = panel(
    t(mode === "plan" ? "Plan" : "Board"),
    { id: "work", class: "panel-wide", aside: [counts, days, toggle] },
    body,
  );
  node.setAttribute("data-key", "work");
  return node;
}

// ---- view -------------------------------------------------------------------

export const workView = {
  key: "work",
  label: "Work",
  usesObserve(layout) {
    return layout !== "plan";
  },
  badge(model) {
    if (!model || typeof model !== "object" || !Array.isArray(model.units)) {
      return null;
    }
    const count = model.units.length;
    return {
      text: num(count),
      label: tn(count, "{n} open unit", "{n} open units"),
    };
  },
  blocks(model, ctx) {
    if (!model || typeof model !== "object") {
      return [];
    }
    const mode = ctx && ctx.layout === "plan" ? "plan" : "board";
    const days = doneDays(ctx);
    const prepared = mode === "plan"
      ? { mode, columns: [], plan: preparePlan(model, ctx) }
      : { mode, doneDays: days, columns: boardColumns(model, days) };
    const signature = stableSignature(viewSignature(model, ctx, prepared));
    const blocks = [];
    if (mode === "board") {
      blocks.push(trainsBlock(model, ctx));
    }
    blocks.push({
      key: "work",
      signature,
      build() {
        return buildView(model, ctx, prepared);
      },
    });
    return blocks;
  },
};
