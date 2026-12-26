// Audit view: user and agent decisions and the active agent anomalies.
// Depends only on the shared UI and i18n modules, the frozen model and the
// context fields supplied by the redesign shell.

import { t, tn } from "/shared/i18n.js";
import { ANOMALY_KIND_NAMES, anomalyKindName } from "../model.js";
import {
  absTime,
  daysPicker,
  daysValue,
  disclosure,
  dur,
  empty,
  h,
  issueHref,
  issueLabel,
  markup,
  messageWithSlot,
  num,
  pager,
  parseTime,
  panel,
  plural,
  raw,
  ref,
  since,
  tag,
} from "/shared/ui.js";

const DAY_MS = 24 * 60 * 60 * 1000;
const DEFAULT_DAYS = 1;
const DECISION_DAYS_KEY = "decision-days";
const DECISION_DAY_OPTIONS = [1, 3, 7];
const ANOMALY_WINDOW_KEY = "anomaly-window";
const ANOMALY_WINDOW_DAYS = [1, 7, 30];
const DECISION_INITIAL = 15;
const DECISION_STEP = 30;
const DISMISSALS_FOLD_KEY = "decisions:dismissals";
const FILTERS = ["all", "user", "agent", "anomaly_dismissal"];
const ANOMALY_GROUP_INITIAL = 12;
const ANOMALY_GROUP_STEP = 24;
const ANOMALY_CARD_INITIAL = 10;
const ANOMALY_CARD_STEP = 20;
const ANOMALY_REASON_INITIAL = 3;
const ANOMALY_REASON_STEP = 20;
const ANOMALY_SIGNAL_INITIAL = 4;
const ANOMALY_SIGNAL_STEP = 20;
const SHELVED_LIMIT = 10;
const ANOMALY_NEXT_FALLBACK = "Have the responsible session inspect the anomaly.";
const ANOMALY_CLOSE_FALLBACK = "The anomaly clears or is dismissed with a reason.";
const ANOMALY_UNASSIGNED_NEXT = "Assign an owner or assignee session to handle it.";
const ANOMALY_IMPROVEMENT_FALLBACK = "No repeated dismissal signal.";
const ANOMALY_KIND_ACTIONS = {
  "issue-unrecorded": {
    next: "Record the issue as a task, or have the architect confirm it is not work.",
    close: "The issue is recorded or has a recorded item.",
  },
  "issue-closed-early": {
    next: "Reopen the issue or complete the recorded item.",
    close: "The issue matches the item state.",
  },
  "issue-left-open": {
    next: "Close the issue or record the next allowed step.",
    close: "The issue is closed or the item continues.",
  },
  "issue-state-mismatch": {
    next: "Update the issue status labels to match the ledger.",
    close: "Issue labels match the recorded status.",
  },
  "issue-reopened": {
    next: "Record the reopened work or close the issue.",
    close: "The reopened issue is recorded or closed.",
  },
  "ref-unrecorded": {
    next: "Record the branch, worktree or pull request, or delete it.",
    close: "The ref is recorded by a started or boarded event.",
  },
  "ref-left-behind": {
    next: "Delete the unused branch, worktree or pull request.",
    close: "The leftover ref no longer exists.",
  },
  "commits-after-submit": {
    next: "Stop adding commits and resubmit, or restore the submitted commit.",
    close: "The branch tip matches the submitted or approved commit.",
  },
  "branch-missing": {
    next: "Restore the work branch or correct the recorded branch.",
    close: "The recorded branch exists again.",
  },
  "landed-commit-missing": {
    next: "Restore the landed commit on the target branch or correct the record.",
    close: "The landed commit is on the target branch.",
  },
  "target-commit-unrecorded": {
    next: "Attribute the target commit to a registered segment or record its landing.",
    close: "The commit belongs to a recorded segment or landing.",
  },
  "dependency-never-met": {
    next: "Drop or fix the dependency.",
    close: "The dependency can be met or is removed.",
  },
  overdue: {
    next: "Complete the expected event or report the blocker.",
    close: "The expected event is recorded or the item ends.",
  },
  "previous-mismatch": {
    next: "Correct the event order or record the missing previous event.",
    close: "The event follows an allowed previous event.",
  },
  "commit-mismatch": {
    next: "Align the recorded commit with the previous event.",
    close: "The commit matches under the same-commit rule.",
  },
  "approval-content-changed": {
    next: "Re-approve the changed segment or restore the approved tree.",
    close: "The boarded segment matches the approved tree.",
  },
  "condition-unmet": {
    next: "Meet the condition or withdraw the event.",
    close: "The condition holds at the recorded event.",
  },
  "content-incorrect": {
    next: "Correct or complete the reported content.",
    close: "The reported content matches the ledger.",
  },
  "over-limit": {
    next: "Split the unit or explain why the split is not needed.",
    close: "The unit fits the size limit or its explanation is recorded.",
  },
  "wait-conflict-ended": {
    next: "Resolve or end the conflict wait.",
    close: "The wait ends or the waited item is no longer conflicting.",
  },
  "wait-load-idle": {
    next: "Start a unit or end the load wait.",
    close: "Work is in progress with the machine busy, or the wait ends.",
  },
  "wait-overdue": {
    next: "Answer or end the wait, or explain the delay.",
    close: "The wait ends.",
  },
  "external-unreadable": {
    next: "Restore external access or check credentials.",
    close: "The external source becomes readable.",
  },
  "rules-invalid": {
    next: "Fix the project rules file.",
    close: "The rules file parses and validates.",
  },
  "notification-shelved": {
    next: "Check the service log for the shelved notification changes; the service retries them every hour and drops a change that still fails after 7 days.",
    close: "No shelved notification change remains for the project.",
  },
  "origin-conflict": {
    next: "Record the correct introduced-by units or explain the conflict.",
    close: "The recorded origin matches the code trace.",
  },
  "origin-unrecorded": {
    next: "Record which units introduced the bug.",
    close: "The bug-fix unit has a recorded introduced-by.",
  },
  "origin-unknown": {
    next: "Determine the introduced-by before submitting.",
    close: "The introduced-by is recorded or resolved.",
  },
  "long-dependency-chain": {
    next: "Break up the dependency chain or explain why it cannot be shortened.",
    close: "The longest chain is within the allowed length or its explanation is recorded.",
  },
  "size-drift": {
    next: "Review the unit size and split it, or explain why the unit stays as planned.",
    close: "The unit is within the planned size or the anomaly is dismissed with a reason.",
  },
};

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function textOf(value) {
  return value === null || value === undefined ? "" : String(value);
}

function hasText(value) {
  return value !== null && value !== undefined && String(value) !== "";
}

function richBlock(html, source) {
  const content = markup(html, source);
  return content === null ? null : h("div", { class: "rich-block" }, content);
}

function richInline(html, source) {
  const content = markup(html, source);
  return content === null ? null : h("span", { class: "rich-inline" }, content);
}

function richFlat(html, source) {
  const content = markup(html, source);
  return content === null ? null : h("span", { class: "rich-flat" }, content);
}

function categoryOf(decision) {
  return decision.category === "user" || decision.category === "anomaly_dismissal"
    ? decision.category
    : "agent";
}

function categoryLabel(category) {
  if (category === "user") {
    return t("User decision");
  }
  if (category === "anomaly_dismissal") {
    return t("Anomaly dismissal");
  }
  return t("Agent decision");
}

function categoryTone(category) {
  return category === "user" ? "user" : "info";
}

function categoryIcon(category) {
  if (category === "user") {
    return "user";
  }
  return category === "anomaly_dismissal" ? null : "bot";
}

function questionOf(decision) {
  return hasText(decision.question) ? String(decision.question) : "";
}

function choiceOf(decision) {
  return textOf(decision.choice);
}

function optionsOf(decision) {
  return optionEntries(decision).map((option) => option.text);
}

function optionEntries(decision) {
  if (!Array.isArray(decision.options)) {
    return [];
  }
  const htmls = Array.isArray(decision.options_html) ? decision.options_html : [];
  const entries = [];
  decision.options.forEach((option, index) => {
    if (option !== null && option !== undefined && String(option) !== "") {
      entries.push({ text: String(option), html: htmls[index] });
    }
  });
  return entries;
}

function reasonOf(decision) {
  return hasText(decision.reason) ? String(decision.reason) : "";
}

function undoOf(decision) {
  return hasText(decision.undo) ? String(decision.undo) : "";
}

function hasCorrected(decision) {
  return hasText(decision.corrected_at);
}

function correctedMs(decision) {
  return hasCorrected(decision) ? parseTime(decision.corrected_at) : Number.NaN;
}

function hasItem(item) {
  if (!isObject(item)) {
    return false;
  }
  return textOf(item.issue).trim() !== ""
    || hasText(item.title)
    || (item.id !== null && item.id !== undefined)
    || textOf(item.kind) !== "";
}

function itemDisplay(item, modelCtx) {
  if (!hasItem(item)) {
    return { present: false };
  }
  const issue = textOf(item.issue).trim();
  const title = hasText(item.title) ? String(item.title) : "";
  const label = issueLabel(item, modelCtx);
  const full = issue ? `${issue}${title ? ` ${title}` : ""}` : label;
  const href = issueHref(issue);
  return { present: true, label, full, href, title };
}

function isoText(ms) {
  return Number.isFinite(ms) ? new Date(ms).toISOString() : "";
}

function relativeText(ms, now) {
  if (!Number.isFinite(ms)) {
    return "—";
  }
  return t("{d} ago", { d: dur((now - ms) / 1000) });
}

function absoluteText(value, fallback = "") {
  const ms = typeof value === "number" ? value : parseTime(value);
  return Number.isFinite(ms) ? absTime(ms) : fallback;
}

function sourceOf(decision) {
  if (!hasText(decision.source)) {
    return t("unknown");
  }
  const value = String(decision.source);
  if (value === "user") {
    return t("user");
  }
  return value === "session" ? t("session") : value;
}

function decidedByOf(decision) {
  return categoryOf(decision) === "user" ? t("User") : t("Agent");
}

function recordedText(decision) {
  const time = absoluteText(decision.atMs, "—");
  const by = hasText(decision.by) ? String(decision.by) : "";
  return by ? t("{time} by {name}", { time, name: by }) : time;
}

function filterOf(ui) {
  const value = ui && typeof ui.get === "function" ? ui.get("decision-filter", "all") : "all";
  return FILTERS.includes(value) ? value : "all";
}

function decisionDaysOf(ui) {
  return daysValue(ui, DECISION_DAYS_KEY, DECISION_DAY_OPTIONS, DEFAULT_DAYS);
}

function pagerValue(ui, key) {
  const stored = ui && typeof ui.get === "function" ? Number(ui.get(`pager:${key}`, 0)) : 0;
  return Number.isFinite(stored) ? Math.max(0, Math.floor(stored)) : 0;
}

function visibleCount(ui, key, total, initial) {
  return Math.min(total, Math.max(initial, pagerValue(ui, key)));
}

function openValue(ui, key) {
  return Boolean(ui && typeof ui.get === "function" ? ui.get(key, false) : false);
}

function decisionKey(decision) {
  return `decision:${textOf(decision.project)}:${textOf(decision.id)}`;
}

function compareText(left, right) {
  const a = textOf(left);
  const b = textOf(right);
  if (a === b) {
    return 0;
  }
  return a < b ? -1 : 1;
}

function compareDecisionIds(left, right) {
  const leftRaw = left && left.id;
  const rightRaw = right && right.id;
  const leftNumber = Number(leftRaw);
  const rightNumber = Number(rightRaw);
  const leftFinite = leftRaw !== null && leftRaw !== undefined && leftRaw !== ""
    && Number.isFinite(leftNumber);
  const rightFinite = rightRaw !== null && rightRaw !== undefined && rightRaw !== ""
    && Number.isFinite(rightNumber);
  if (leftFinite && rightFinite && leftNumber !== rightNumber) {
    return leftNumber - rightNumber;
  }
  if (leftFinite !== rightFinite) {
    return leftFinite ? -1 : 1;
  }
  return compareText(textOf(leftRaw), textOf(rightRaw));
}

function minDecisionOf(decisions) {
  let best = decisions[0] || {};
  for (const decision of decisions) {
    if (compareDecisionIds(decision, best) < 0) {
      best = decision;
    }
  }
  return best;
}

function dismissalAnomalyCount(decisions) {
  const ids = new Set();
  for (const decision of decisions) {
    const anomalyIds = decision.dismiss_anomaly_ids;
    if (!Array.isArray(anomalyIds)) {
      continue;
    }
    for (const id of anomalyIds) {
      if (id !== null && id !== undefined && String(id) !== "") {
        ids.add(String(id));
      }
    }
  }
  return ids.size;
}

function compareDismissalEntries(left, right) {
  const leftValid = Number.isFinite(left.atMs);
  const rightValid = Number.isFinite(right.atMs);
  if (leftValid !== rightValid) {
    return leftValid ? -1 : 1;
  }
  if (leftValid && left.atMs !== right.atMs) {
    return right.atMs - left.atMs;
  }
  const reasonDelta = compareText(left.reason, right.reason);
  if (reasonDelta !== 0) {
    return reasonDelta;
  }
  return compareDecisionIds(left.minDecision, right.minDecision);
}

// Groups by the raw at and reason strings, not parsed time, so two offsets that
// name the same instant stay separate batches.
function buildDismissalEntries(decisions) {
  const groups = new Map();
  for (const decision of decisions) {
    const at = textOf(decision.at);
    const reason = textOf(decision.reason);
    const key = `${at}|${reason}`;
    if (!groups.has(key)) {
      const atMs = Number.isFinite(decision.atMs) ? decision.atMs : parseTime(at);
      groups.set(key, { at, reason, reasonHtml: decision.reason_html, atMs, decisions: [] });
    }
    groups.get(key).decisions.push(decision);
  }
  const entries = [];
  for (const group of groups.values()) {
    entries.push({
      key: `dismissal:${group.at}|${group.reason}`,
      at: group.at,
      reason: group.reason,
      reasonHtml: group.reasonHtml,
      atMs: group.atMs,
      decisions: group.decisions,
      anomalyCount: dismissalAnomalyCount(group.decisions),
      minDecision: minDecisionOf(group.decisions),
    });
  }
  entries.sort(compareDismissalEntries);
  return { entries, batchCount: entries.length };
}

// Keyed by the model's arrays and summary object, not the model: a language
// switch may copy the model while it keeps them, and a new response brings new ones.
const decisionDataCache = new WeakMap();
const anomalyGroupsCache = new WeakMap();
const anomalySummaryCache = new WeakMap();
const NO_ENTRIES = Object.freeze([]);

function decisionData(model, days) {
  const all = Array.isArray(model.decisions) ? model.decisions : NO_ENTRIES;
  const start = model.now - days * DAY_MS;
  const cached = decisionDataCache.get(all);
  if (cached !== undefined && cached.days === days && Object.is(cached.start, start)) {
    return cached.data;
  }
  const decisions = all.filter((decision) => decision.atMs >= start);
  const categories = { user: [], agent: [], anomaly_dismissal: [] };
  for (const decision of decisions) {
    categories[categoryOf(decision)].push(decision);
  }
  const data = {
    decisions,
    categories,
    corrected: decisions.filter(hasCorrected).length,
    dismissals: buildDismissalEntries(categories.anomaly_dismissal),
  };
  decisionDataCache.set(all, { days, start, data });
  return data;
}

function dismissalBatchNote(batchCount) {
  return tn(batchCount, "in {n} batch by time and reason", "in {n} batches by time and reason");
}

function batchReason(entry) {
  if (!hasText(entry.reason)) {
    return { full: t("No reason"), html: undefined, empty: true };
  }
  return { full: String(entry.reason), html: entry.reasonHtml, empty: false };
}

function decisionSummarySignature(decision, model) {
  const category = categoryOf(decision);
  const item = itemDisplay(decision.item, model.ctx || {});
  const ms = Number.isFinite(decision.atMs) ? decision.atMs : Number.NaN;
  const corrected = correctedMs(decision);
  const choice = choiceOf(decision) || "—";
  const by = hasText(decision.by) ? String(decision.by) : "";
  return [
    textOf(decision.id),
    textOf(decision.project),
    category,
    categoryLabel(category),
    questionOf(decision) || t("Untitled decision"),
    decision.question_html,
    t("Chose {choice}", { choice }),
    decision.choice_html,
    by,
    by ? t("recorded by {name}", { name: by }) : "",
    relativeText(ms, model.now),
    isoText(ms),
    absoluteText(decision.atMs, "—"),
    item.present ? [item.label, item.full, item.href, item.title] : null,
    hasCorrected(decision)
      ? [
          t("Corrected"),
          relativeText(corrected, model.now),
          isoText(corrected),
          t("Corrected {time}", { time: absoluteText(decision.corrected_at) }),
        ]
      : null,
  ];
}

function decisionDetailsSignature(decision, model) {
  const item = itemDisplay(decision.item, model.ctx || {});
  return [
    choiceOf(decision) || "—",
    decision.choice_html,
    optionEntries(decision),
    reasonOf(decision),
    decision.reason_html,
    undoOf(decision),
    decision.undo_html,
    item.present ? [item.label, item.full, item.href, item.title] : null,
    sourceOf(decision),
    decidedByOf(decision),
    recordedText(decision),
  ];
}

function decisionRowSignature(decision, model, ui) {
  const open = openValue(ui, decisionKey(decision));
  return [
    decisionSummarySignature(decision, model),
    open,
    open ? decisionDetailsSignature(decision, model) : null,
  ];
}

function dismissalEntrySignature(entry, model, ui) {
  const reason = batchReason(entry);
  const open = openValue(ui, entry.key);
  const shown = visibleCount(ui, entry.key, entry.decisions.length, DECISION_INITIAL);
  return [
    entry.key,
    entry.at,
    reason.full,
    reason.html,
    reason.empty,
    entry.decisions.length,
    tn(entry.decisions.length, "{n} dismissal", "{n} dismissals"),
    entry.anomalyCount,
    tn(entry.anomalyCount, "{n} anomaly", "{n} anomalies"),
    relativeText(entry.atMs, model.now),
    isoText(entry.atMs),
    absoluteText(entry.atMs, "—"),
    open,
    pagerValue(ui, entry.key),
    open
      ? entry.decisions.slice(0, shown).map((decision) => decisionRowSignature(decision, model, ui))
      : null,
  ];
}

function dismissalListSignature(entries, model, ui) {
  const shown = visibleCount(ui, "decisions:batches", entries.length, DECISION_INITIAL);
  return [
    entries.length,
    pagerValue(ui, "decisions:batches"),
    entries.slice(0, shown).map((entry) => dismissalEntrySignature(entry, model, ui)),
  ];
}

// Pure display state: only fields that affect rendered text, language and the
// ui state for filters, disclosure open state and pager counts. The raw clock
// value enters only through formatted relative text, never directly.
function auditSignature(model, ctx) {
  const ui = ctx.ui;
  const filter = filterOf(ui);
  const days = decisionDaysOf(ui);
  const { decisions, categories, corrected, dismissals: dismissalData } = decisionData(model, days);
  const groups = [];
  const addGroup = (key, pagerKey, title, note, entries) => {
    const shown = visibleCount(ui, pagerKey, entries.length, DECISION_INITIAL);
    groups.push({
      key,
      title,
      note,
      none: t("None"),
      count: entries.length,
      pager: pagerValue(ui, pagerKey),
      rows: entries.slice(0, shown).map((decision) => decisionRowSignature(decision, model, ui)),
    });
  };
  if (filter === "all" || filter === "user") {
    addGroup(
      "user",
      "decisions:user",
      t("Your decisions"),
      t("recorded by a session on your behalf; check that they match what you said"),
      categories.user,
    );
  }
  if (filter === "all" || filter === "agent") {
    addGroup(
      "agent",
      "decisions:agent",
      t("Agent decisions"),
      t("made by sessions on their own, with the reason and how to undo"),
      categories.agent,
    );
  }
  const showDismissals = filter === "all" || filter === "anomaly_dismissal";
  const foldOpen = openValue(ui, DISMISSALS_FOLD_KEY);
  const dismissalsVisible = filter === "anomaly_dismissal" || (filter === "all" && foldOpen);
  const dismissals = showDismissals
    ? {
        title: t("Anomaly dismissals"),
        count: categories.anomaly_dismissal.length,
        batchCount: dismissalData.batchCount,
        note: dismissalBatchNote(dismissalData.batchCount),
        none: t("None"),
        direct: filter === "anomaly_dismissal",
        open: foldOpen,
        entryCount: dismissalData.entries.length,
        entries: dismissalsVisible ? dismissalListSignature(dismissalData.entries, model, ui) : null,
      }
    : null;
  const anomalies = anomalyPanelSignature(model, ctx);
  return JSON.stringify([
    "audit",
    ctx.locale || "",
    Boolean(model.ctx && model.ctx.single),
    filter,
    {
      title: t("Decisions"),
      corrected: [corrected, t("{n} corrected", { n: num(corrected) })],
      days: [t("Days of decisions shown"), days, DECISION_DAY_OPTIONS.map((n) => plural(n, "day"))],
      filtersLabel: t("Decision category"),
      filters: [
        [t("All"), decisions.length],
        [t("User"), categories.user.length],
        [t("Agent"), categories.agent.length],
        [t("Dismissals"), categories.anomaly_dismissal.length],
      ],
      groups,
      dismissals,
    },
    [
      foldOpen,
      pagerValue(ui, "decisions:user"),
      pagerValue(ui, "decisions:agent"),
      pagerValue(ui, "decisions:batches"),
    ],
    anomalies,
  ]);
}

function decisionTag(decision) {
  const category = categoryOf(decision);
  const node = tag(categoryLabel(category), categoryTone(category), categoryIcon(category));
  node.classList.add("decision-category");
  node.setAttribute("data-category", category);
  return node;
}

function detailRow(label, value) {
  return h("div", { class: "detail-row" }, h("dt", null, label), h("dd", null, value));
}

function decisionDetails(decision, model) {
  const rows = [];
  rows.push(detailRow(t("Choice"), richBlock(decision.choice_html, choiceOf(decision)) || "—"));
  const options = optionEntries(decision);
  if (options.length) {
    rows.push(
      detailRow(
        t("Options"),
        h(
          "ol",
          { class: "detail-list" },
          options.map((option) => h("li", null, richInline(option.html, option.text))),
        ),
      ),
    );
  }
  if (reasonOf(decision)) {
    rows.push(detailRow(t("Reason"), richBlock(decision.reason_html, reasonOf(decision))));
  }
  if (undoOf(decision)) {
    rows.push(detailRow(t("How to undo"), richInline(decision.undo_html, undoOf(decision))));
  }
  const item = itemDisplay(decision.item, model.ctx || {});
  if (item.present) {
    rows.push(
      detailRow(
        t("Item"),
        [ref(decision.item, model.ctx), item.title ? [" ", raw(item.title)] : null],
      ),
    );
  }
  rows.push(detailRow(t("Source"), raw(sourceOf(decision))));
  rows.push(detailRow(t("Decided by"), decidedByOf(decision)));
  rows.push(detailRow(t("Recorded"), recordedText(decision)));
  return h("dl", { class: "details" }, rows);
}

function recordedByNodes(by) {
  const name = String(by);
  const token = "\u0000";
  const formatted = t("recorded by {name}", { name: token });
  const parts = formatted.split(token);
  if (parts.length < 2) {
    return t("recorded by {name}", { name });
  }
  return [
    parts[0],
    h("span", { class: "session-name", title: name }, raw(name)),
    parts.slice(1).join(token),
  ];
}

function mutedLabelParts(parts) {
  return parts.map((part) => {
    if (typeof part !== "string") {
      return part;
    }
    const match = /^(\s*)([\s\S]*?)(\s*)$/.exec(part);
    return [match[1], match[2] ? h("span", { class: "muted" }, match[2]) : null, match[3]];
  });
}

function choiceNodes(decision) {
  const choice = richFlat(decision.choice_html, choiceOf(decision));
  return mutedLabelParts(messageWithSlot("Chose {choice}", {}, "choice", choice || "—"));
}

function decisionRow(decision, model, ctx) {
  const separator = t(" · ");
  const meta = [decisionTag(decision)];
  if (!model.ctx.single) {
    meta.push(
      h("span", { class: "project", title: textOf(decision.project) }, raw(textOf(decision.project))),
    );
  }
  meta.push(since(decision.atMs, model.now));
  if (hasText(decision.by)) {
    meta.push(h("span", { class: "decision-recorded" }, separator, recordedByNodes(decision.by)));
  }
  const item = itemDisplay(decision.item, model.ctx || {});
  if (item.present) {
    meta.push(
      h(
        "span",
        { class: "decision-item-line" },
        separator,
        h("span", { class: "decision-item", title: item.full }, raw(item.label)),
      ),
    );
  }
  if (hasCorrected(decision)) {
    const title = t("Corrected {time}", { time: absoluteText(decision.corrected_at) });
    meta.push(
      h(
        "span",
        { class: "decision-corrected", title },
        tag(t("Corrected"), "warn"),
        " ",
        since(correctedMs(decision), model.now),
      ),
    );
  }
  const summary = h(
    "span",
    { class: "decision-summary" },
    h(
      "span",
      { class: "decision-question" },
      richInline(decision.question_html, questionOf(decision)) || t("Untitled decision"),
    ),
    h("span", { class: "decision-choice" }, choiceNodes(decision)),
    h("span", { class: "decision-meta muted" }, meta),
  );
  return auditDisclosure(
    ctx,
    decisionKey(decision),
    summary,
    () => decisionDetails(decision, model),
    { class: "decision-toggle" },
  );
}

function decisionGroup(model, ctx, key, pagerKey, title, note, entries) {
  const body = entries.length
    ? auditPager(
        ctx,
        pagerKey,
        entries,
        (decision) => decisionRow(decision, model, ctx),
        DECISION_INITIAL,
        DECISION_STEP,
      )
    : empty(t("None"));
  return h(
    "section",
    { class: "decision-group", data: { decisionGroup: key } },
    h(
      "h3",
      { class: "group-title" },
      title,
      h("span", { class: "count" }, num(entries.length)),
      note ? h("span", { class: "muted" }, note) : null,
    ),
    body,
  );
}

function batchSummary(entry, model) {
  const reason = batchReason(entry);
  return h(
    "span",
    { class: "decision-summary batch-summary" },
    h(
      "span",
      { class: "decision-question" },
      tn(entry.decisions.length, "{n} dismissal", "{n} dismissals"),
      t(" · "),
      tn(entry.anomalyCount, "{n} anomaly", "{n} anomalies"),
    ),
    h(
      "span",
      { class: "decision-choice", title: reason.full },
      reason.empty ? reason.full : richFlat(reason.html, reason.full),
    ),
    h("span", { class: "decision-meta muted" }, since(entry.atMs, model.now)),
  );
}

function dismissalEntry(entry, model, ctx) {
  return auditDisclosure(
    ctx,
    entry.key,
    batchSummary(entry, model),
    () => auditPager(
      ctx,
      entry.key,
      entry.decisions,
      (decision) => decisionRow(decision, model, ctx),
      DECISION_INITIAL,
      DECISION_STEP,
    ),
    { class: "decision-toggle" },
  );
}

function dismissalsList(model, ctx, entries) {
  if (!entries.length) {
    return empty(t("None"));
  }
  return auditPager(
    ctx,
    "decisions:batches",
    entries,
    (entry) => dismissalEntry(entry, model, ctx),
    DECISION_INITIAL,
    DECISION_STEP,
  );
}

function dismissalsFold(model, ctx, dismissals, data) {
  const summary = h(
    "span",
    { class: "group-summary" },
    h("strong", null, t("Anomaly dismissals")),
    h("span", { class: "count" }, num(dismissals.length)),
    h("span", { class: "muted" }, dismissalBatchNote(data.batchCount)),
  );
  return h(
    "section",
    { class: "decision-group dismissal-group" },
    auditDisclosure(
      ctx,
      DISMISSALS_FOLD_KEY,
      summary,
      () => dismissalsList(model, ctx, data.entries),
      { class: "group-toggle" },
    ),
  );
}

function dismissalsGroup(model, ctx, dismissals, data) {
  return h(
    "section",
    { class: "decision-group", data: { decisionGroup: "anomaly_dismissal" } },
    h(
      "h3",
      { class: "group-title" },
      t("Anomaly dismissals"),
      h("span", { class: "count" }, num(dismissals.length)),
      h("span", { class: "muted" }, dismissalBatchNote(data.batchCount)),
    ),
    dismissalsList(model, ctx, data.entries),
  );
}

function filterButton(ctx, current, key, label, count) {
  return h(
    "button",
    {
      type: "button",
      class: "seg",
      "aria-pressed": current === key ? "true" : "false",
      data: { key: `decision-filter:${key}`, focusKey: `decision-filter:${key}` },
      onclick: () => {
        ctx.ui.set("decision-filter", key);
      },
    },
    t(label),
    h("span", { class: "count" }, num(count)),
  );
}

function decisionsPanel(model, ctx) {
  const filter = filterOf(ctx.ui);
  const { decisions, categories, corrected, dismissals } = decisionData(model, decisionDaysOf(ctx.ui));
  const aside = [];
  if (corrected > 0) {
    aside.push(tag(t("{n} corrected", { n: num(corrected) }), "warn"));
  }
  aside.push(daysPicker(
    ctx.ui,
    DECISION_DAYS_KEY,
    DECISION_DAY_OPTIONS,
    DEFAULT_DAYS,
    t("Days of decisions shown"),
  ));
  aside.push(
    h(
      "span",
      { class: "segmented", role: "group", "aria-label": t("Decision category") },
      filterButton(ctx, filter, "all", "All", decisions.length),
      filterButton(ctx, filter, "user", "User", categories.user.length),
      filterButton(ctx, filter, "agent", "Agent", categories.agent.length),
      filterButton(ctx, filter, "anomaly_dismissal", "Dismissals", categories.anomaly_dismissal.length),
    ),
  );
  const body = [];
  if (filter === "all" || filter === "user") {
    body.push(
      decisionGroup(
        model,
        ctx,
        "user",
        "decisions:user",
        t("Your decisions"),
        t("recorded by a session on your behalf; check that they match what you said"),
        categories.user,
      ),
    );
  }
  if (filter === "all" || filter === "agent") {
    body.push(
      decisionGroup(
        model,
        ctx,
        "agent",
        "decisions:agent",
        t("Agent decisions"),
        t("made by sessions on their own, with the reason and how to undo"),
        categories.agent,
      ),
    );
  }
  if (filter === "all") {
    body.push(dismissalsFold(model, ctx, categories.anomaly_dismissal, dismissals));
  }
  if (filter === "anomaly_dismissal") {
    body.push(dismissalsGroup(model, ctx, categories.anomaly_dismissal, dismissals));
  }
  const node = panel(t("Decisions"), { id: "decisions", aside }, body);
  node.setAttribute("data-render-key", "panel:decisions");
  return node;
}

function hasOwn(object, key) {
  return Object.keys(object).includes(key);
}

function disclosureId(key) {
  const value = textOf(key);
  let hash = 5381;
  for (let index = 0; index < value.length; index += 1) {
    hash = ((hash * 33) ^ value.charCodeAt(index)) >>> 0;
  }
  return `disclosure-body-${hash.toString(36)}`;
}

function auditDisclosure(ctx, key, summary, body, options) {
  const details = disclosure(ctx.ui, key, summary, body, {
    ...options,
    onToggle: (open, target) => {
      const liveSummary = target.querySelector(":scope > summary");
      if (liveSummary) {
        liveSummary.setAttribute("aria-expanded", open ? "true" : "false");
      }
    },
  });
  const summaryNode = details.querySelector(":scope > summary");
  const bodyNode = details.querySelector(":scope > .disclosure-body");
  if (summaryNode && bodyNode) {
    const id = disclosureId(key);
    bodyNode.setAttribute("id", id);
    summaryNode.setAttribute("aria-controls", id);
    summaryNode.setAttribute("aria-expanded", details.open ? "true" : "false");
  }
  return details;
}

function auditPager(ctx, key, items, render, initial, step) {
  return pager(ctx.ui, key, items, render, initial, step);
}

function compareAnomalyIdValues(left, right) {
  const a = textOf(left);
  const b = textOf(right);
  const aNumber = Number(a);
  const bNumber = Number(b);
  const aFinite = a !== "" && Number.isFinite(aNumber);
  const bFinite = b !== "" && Number.isFinite(bNumber);
  if (aFinite && bFinite && aNumber !== bNumber) {
    return aNumber - bNumber;
  }
  if (aFinite !== bFinite) {
    return aFinite ? -1 : 1;
  }
  return compareText(a, b);
}

function kindLabel(kind) {
  const value = textOf(kind);
  if (value === "") {
    return t("unknown");
  }
  if (hasOwn(ANOMALY_KIND_NAMES, value)) {
    return t(anomalyKindName(value));
  }
  return value;
}

function anomalyAgeGrade(sinceMs, now) {
  if (!Number.isFinite(sinceMs) || !Number.isFinite(now)) {
    return "unknown";
  }
  const hours = (now - sinceMs) / 3600000;
  if (hours < 1) {
    return "fresh";
  }
  return hours < 24 ? "aging" : "stalled";
}

function nonNegativeCount(value) {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? Math.floor(number) : 0;
}

function normalizeRecipients(group) {
  const rawRecipients = Array.isArray(group && group.recipients) ? group.recipients : [];
  return rawRecipients
    .map((name) => textOf(name))
    .filter((name) => name !== "")
    .sort(compareText);
}

function itemIdKey(item) {
  if (!isObject(item)) {
    return "none";
  }
  const id = item.id;
  return id === null || id === undefined || String(id) === "" ? "none" : String(id);
}

function anomalyGroupTier(group) {
  if (group.recipients.length === 0) {
    return 0;
  }
  return group.age === "stalled" ? 1 : 2;
}

// Equal sizes keep the model's order, which puts the oldest group first.
function compareAnomalyGroups(left, right) {
  const leftTier = anomalyGroupTier(left);
  const rightTier = anomalyGroupTier(right);
  if (leftTier !== rightTier) {
    return leftTier - rightTier;
  }
  if (left.count !== right.count) {
    return right.count - left.count;
  }
  return left.order - right.order;
}

// Cards keep the response order of their first member; the map preserves it.
function buildAnomalyCards(project, kind, recipients, recipientKey, items) {
  const buckets = new Map();
  for (const entry of items) {
    if (!isObject(entry)) {
      continue;
    }
    const item = isObject(entry.item) ? entry.item : null;
    const text = textOf(entry.text);
    const mergeKey = [project, kind, recipientKey, itemIdKey(item), text].join("\u0000");
    let bucket = buckets.get(mergeKey);
    if (!bucket) {
      bucket = { entries: [] };
      buckets.set(mergeKey, bucket);
    }
    bucket.entries.push(entry);
  }
  const cards = [];
  for (const bucket of buckets.values()) {
    const entries = bucket.entries.slice().sort((left, right) =>
      compareAnomalyIdValues(left.id, right.id));
    const ids = entries.map((entry) => textOf(entry.id)).filter((id) => id !== "");
    const representative = entries[0] || {};
    const id = textOf(representative.id);
    let sinceMs = Number.NaN;
    let recurrence = 0;
    let related = null;
    let improvement = null;
    for (const entry of entries) {
      const entrySince = Number.isFinite(entry.sinceMs) ? entry.sinceMs : parseTime(entry.since);
      if (Number.isFinite(entrySince) && (!Number.isFinite(sinceMs) || entrySince < sinceMs)) {
        sinceMs = entrySince;
      }
      const detail = isObject(entry.detail) ? entry.detail : null;
      if (!detail) {
        continue;
      }
      recurrence = Math.max(recurrence, nonNegativeCount(detail.recurrence));
      const relatedReason = textOf(detail.related_dismiss_reason);
      const relatedCount = nonNegativeCount(detail.related_dismiss_count);
      if (relatedReason !== "" && relatedCount > 0) {
        if (related === null || relatedCount > related.count
          || (relatedCount === related.count
            && compareAnomalyIdValues(entry.id, related.idValue) < 0)) {
          related = {
            reason: relatedReason,
            html: detail.related_dismiss_reason_html,
            count: relatedCount,
            idValue: entry.id,
          };
        }
      }
      const improvementReason = textOf(detail.improvement_reason);
      const improvementCount = nonNegativeCount(detail.improvement_dismissed);
      if (improvementReason !== "") {
        if (improvement === null || improvementCount > improvement.count
          || (improvementCount === improvement.count
            && compareAnomalyIdValues(entry.id, improvement.idValue) < 0)) {
          improvement = {
            reason: improvementReason,
            html: detail.improvement_reason_html,
            count: improvementCount,
            idValue: entry.id,
          };
        }
      }
    }
    cards.push({
      key: `anomaly:${project}:${id}`,
      id,
      ids,
      project,
      kind,
      recipients: recipients.slice(),
      recipientKey,
      item: isObject(representative.item) ? representative.item : null,
      text: textOf(representative.text),
      sinceMs,
      recurrence,
      related: related === null
        ? null
        : { reason: related.reason, html: related.html, count: related.count },
      improvement: improvement === null
        ? null
        : { reason: improvement.reason, html: improvement.html, count: improvement.count },
    });
  }
  return cards;
}

function buildAnomalyGroups(model) {
  const source = Array.isArray(model.anomalyGroups) ? model.anomalyGroups : [];
  const groups = [];
  for (const [order, rawGroup] of source.entries()) {
    if (!isObject(rawGroup)) {
      continue;
    }
    const project = textOf(rawGroup.project);
    const kind = textOf(rawGroup.kind);
    const recipients = normalizeRecipients(rawGroup);
    const recipientKey = recipients.length ? recipients.join(",") : "unassigned";
    const rawItems = rawGroup.items;
    const items = Array.isArray(rawItems) ? rawItems.filter(isObject) : [];
    if (items.length === 0) {
      continue;
    }
    let oldestMs = Number.NaN;
    for (const item of items) {
      const sinceMs = Number.isFinite(item.sinceMs) ? item.sinceMs : parseTime(item.since);
      if (Number.isFinite(sinceMs) && (!Number.isFinite(oldestMs) || sinceMs < oldestMs)) {
        oldestMs = sinceMs;
      }
    }
    const age = anomalyAgeGrade(oldestMs, model.now);
    const key = `anomaly-group:${project}:${kind}:${recipientKey}`;
    groups.push({
      key,
      project,
      kind,
      recipients,
      recipientKey,
      count: items.length,
      order,
      oldestMs,
      age,
      cards: buildAnomalyCards(project, kind, recipients, recipientKey, items),
    });
  }
  groups.sort(compareAnomalyGroups);
  return groups;
}

// The age grades depend on now, so a cached result serves only the same now.
function anomalyGroupsOf(model) {
  const source = Array.isArray(model.anomalyGroups) ? model.anomalyGroups : NO_ENTRIES;
  const cached = anomalyGroupsCache.get(source);
  if (cached !== undefined && Object.is(cached.now, model.now)) {
    return cached.groups;
  }
  const groups = buildAnomalyGroups(model);
  anomalyGroupsCache.set(source, { now: model.now, groups });
  return groups;
}

function nextStepText(kind, hasRecipients) {
  if (!hasRecipients) {
    return t(ANOMALY_UNASSIGNED_NEXT);
  }
  const value = textOf(kind);
  const action = hasOwn(ANOMALY_KIND_ACTIONS, value) ? ANOMALY_KIND_ACTIONS[value] : null;
  return t(action ? action.next : ANOMALY_NEXT_FALLBACK);
}

function closeWhenText(kind) {
  const value = textOf(kind);
  const action = hasOwn(ANOMALY_KIND_ACTIONS, value) ? ANOMALY_KIND_ACTIONS[value] : null;
  return t(action ? action.close : ANOMALY_CLOSE_FALLBACK);
}

function recurrenceText(count) {
  return count > 0
    ? tn(count, "recurred {n} time", "recurred {n} times")
    : t("first occurrence");
}

function relatedCountText(card) {
  return card.related
    ? tn(card.related.count, "{n} related dismissal", "{n} related dismissals")
    : "";
}

function mergedCountText(card) {
  return card.ids.length > 1
    ? tn(card.ids.length, "{n} identical anomaly", "{n} identical anomalies")
    : "";
}

function relatedReasonSignature(card) {
  return card.related ? [card.related.reason, card.related.html] : t("None");
}

function improvementValueText(card) {
  if (!card.improvement) {
    return t(ANOMALY_IMPROVEMENT_FALLBACK);
  }
  return t('Rule improvement candidate: reason "{reason}" dismissed {times}', {
    reason: card.improvement.reason,
    times: tn(card.improvement.count, "{n} time", "{n} times"),
  });
}

function improvementValueNodes(card) {
  if (!card.improvement) {
    return t(ANOMALY_IMPROVEMENT_FALLBACK);
  }
  return messageWithSlot(
    'Rule improvement candidate: reason "{reason}" dismissed {times}',
    { times: tn(card.improvement.count, "{n} time", "{n} times") },
    "reason",
    richInline(card.improvement.html, card.improvement.reason),
  );
}

function lastRecordedEntries(recipients, model) {
  if (recipients.length === 0) {
    return [];
  }
  const byName = new Map();
  for (const session of Array.isArray(model.sessions) ? model.sessions : []) {
    if (!isObject(session)) {
      continue;
    }
    const name = textOf(session.name);
    if (name !== "" && !byName.has(name)) {
      byName.set(name, session);
    }
  }
  return recipients.map((name) => {
    const session = byName.get(name);
    if (!session) {
      return { name, value: t("Activity unknown") };
    }
    const recorded = Number.isFinite(session.lastRecorded)
      ? session.lastRecorded
      : parseTime(session.last_recorded);
    return {
      name,
      value: Number.isFinite(recorded) ? absTime(recorded) : t("Never"),
    };
  });
}

function lastRecordedNodes(entries) {
  if (entries.length === 0) {
    return t("None");
  }
  const nodes = [];
  const separator = t("; ");
  entries.forEach((entry, index) => {
    if (index > 0) {
      nodes.push(separator);
    }
    nodes.push(t("{label}: {value}", { label: textOf(entry.name), value: textOf(entry.value) }));
  });
  return nodes;
}

function anomalyDetailRow(label, value, ddClass, ddData) {
  return h(
    "div",
    { class: "detail-row" },
    h("dt", null, label),
    h("dd", { class: ddClass || null, data: ddData || null }, value),
  );
}

function unassignedTag() {
  const marker = tag(t("unassigned"), "warn", "alert");
  marker.classList.add("unassigned-marker", "anomaly-group-recipients");
  return marker;
}

function discoveredNodes(card, model) {
  if (!Number.isFinite(card.sinceMs)) {
    return t("Discovery time unknown");
  }
  return messageWithSlot("discovered {time}", {}, "time", since(card.sinceMs, model.now));
}

function anomalyCardSummary(card, model) {
  const separator = t(" · ");
  const meta = [];
  if (hasItem(card.item)) {
    meta.push(h("span", { class: "anomaly-item" }, ref(card.item, model.ctx)), separator);
  }
  meta.push(h("span", { class: "anomaly-discovered" }, discoveredNodes(card, model)));
  meta.push(separator, h("span", { class: "anomaly-recurrence" }, recurrenceText(card.recurrence)));
  const related = relatedCountText(card);
  if (related) {
    meta.push(separator, h("span", { class: "anomaly-related" }, related));
  }
  const merged = mergedCountText(card);
  if (merged) {
    meta.push(separator, h("span", { class: "anomaly-merged" }, merged));
  }
  return h(
    "span",
    { class: "anomaly-summary" },
    h("span", { class: "anomaly-text" }, raw(textOf(card.text) || kindLabel(card.kind))),
    h("span", { class: "anomaly-meta muted" }, meta),
    card.recipients.length > 0
      ? null
      : h(
          "span",
          { class: "notice anomaly-unassigned-note", data: { tone: "warn" } },
          t(ANOMALY_UNASSIGNED_NEXT),
        ),
  );
}

function recipientNodes(recipients) {
  if (!recipients.length) {
    return t("None");
  }
  const separator = t(", ");
  return recipients.flatMap((name, index) => {
    const value = String(name);
    const node = h("span", { class: "session-name", title: value }, raw(value));
    return index === 0 ? [node] : [separator, node];
  });
}

function anomalyCardDetails(card, model) {
  const age = anomalyAgeGrade(card.sinceMs, model.now);
  const recorded = lastRecordedEntries(card.recipients, model);
  return h(
    "dl",
    { class: "details" },
    anomalyDetailRow(t("Handled by"), recipientNodes(card.recipients), "handled-by"),
    anomalyDetailRow(t("Last recorded"), lastRecordedNodes(recorded), "last-recorded"),
    anomalyDetailRow(t("Age grade"), t(age), "age-grade", { age }),
    anomalyDetailRow(
      t("Next step"),
      nextStepText(card.kind, card.recipients.length > 0),
      "next-step",
    ),
    anomalyDetailRow(t("Close when"), closeWhenText(card.kind), "close-when"),
    anomalyDetailRow(
      t("Related dismiss reason"),
      card.related ? richInline(card.related.html, card.related.reason) : t("None"),
      "related-dismiss-reason",
    ),
    anomalyDetailRow(
      t("Improvement tracker"),
      improvementValueNodes(card),
      "improvement-tracker",
    ),
  );
}

function anomalyCard(card, model, ctx) {
  const details = auditDisclosure(
    ctx,
    card.key,
    anomalyCardSummary(card, model),
    () => anomalyCardDetails(card, model),
    { class: "anomaly-toggle" },
  );
  details.setAttribute("data-render-key", card.key);
  return h(
    "article",
    {
      class: "anomaly",
      "data-id": card.id,
      "data-project": card.project,
      "data-anomaly-ids": card.ids.join(","),
      "data-render-key": card.key,
    },
    details,
  );
}

function anomalyGroupSummary(group, model) {
  const ageTag = tag(
    t("oldest {age}", { age: t(group.age) }),
    group.age === "stalled" ? "warn" : "info",
  );
  ageTag.classList.add("anomaly-group-age");
  const project = textOf(group.project) || t("unknown");
  let recipients = unassignedTag();
  if (group.recipients.length > 0) {
    const names = group.recipients.join(t(", "));
    recipients = h(
      "span",
      { class: "muted anomaly-group-recipients", title: names },
      t("handled by {names}", { names }),
    );
  }
  return h(
    "span",
    { class: "anomaly-group-summary" },
    model.ctx && model.ctx.single
      ? null
      : h("span", { class: "project", title: project }, raw(project)),
    h("strong", { class: "anomaly-kind" }, kindLabel(group.kind)),
    h("span", { class: "count" }, num(group.count)),
    recipients,
    ageTag,
  );
}

function anomalyGroupNode(group, model, ctx) {
  const details = auditDisclosure(
    ctx,
    group.key,
    anomalyGroupSummary(group, model),
    () => auditPager(
      ctx,
      group.key,
      group.cards,
      (card) => anomalyCard(card, model, ctx),
      ANOMALY_CARD_INITIAL,
      ANOMALY_CARD_STEP,
    ),
    { class: "group-toggle anomaly-group-toggle" },
  );
  details.classList.add("anomaly-group");
  details.setAttribute("data-project", group.project);
  details.setAttribute("data-kind", group.kind);
  details.setAttribute("data-recipients", group.recipientKey);
  details.setAttribute("data-render-key", group.key);
  return details;
}

function shelvedChanges(model) {
  return (Array.isArray(model.shelved) ? model.shelved : []).filter(isObject);
}

function shelvedKey(change) {
  return `shelved:${textOf(change.source)}:${textOf(change.sequence)}`;
}

function shelvedFirstMs(change) {
  return Number.isFinite(change.firstFailedAtMs)
    ? change.firstFailedAtMs
    : parseTime(change.firstFailedAt);
}

function shelvedLastMs(change) {
  return Number.isFinite(change.lastFailedAtMs)
    ? change.lastFailedAtMs
    : parseTime(change.lastFailedAt);
}

function shelvedLine(change) {
  return [
    textOf(change.source) || t("unknown"),
    t("sequence {sequence}", { sequence: textOf(change.sequence) }),
    tn(nonNegativeCount(change.failures), "{n} failure", "{n} failures"),
    textOf(change.lastError) || "—",
    t("last failed {time}", { time: absoluteText(shelvedLastMs(change), "—") }),
  ].join(t(" · "));
}

function shelvedTimeSignature(ms, now) {
  return Number.isFinite(ms) ? [relativeText(ms, now), isoText(ms), absTime(ms)] : "—";
}

function shelvedDetailsSignature(change, model) {
  return [
    textOf(change.source) || t("unknown"),
    textOf(change.sequence),
    num(nonNegativeCount(change.failures)),
    textOf(change.lastError) || t("None"),
    shelvedTimeSignature(shelvedFirstMs(change), model.now),
    shelvedTimeSignature(shelvedLastMs(change), model.now),
  ];
}

function shelvedDetails(change, model) {
  return h(
    "dl",
    { class: "details" },
    detailRow(t("Source"), raw(textOf(change.source)) || t("unknown")),
    detailRow(t("Sequence"), textOf(change.sequence)),
    detailRow(t("Failures"), num(nonNegativeCount(change.failures))),
    detailRow(t("Last error"), raw(textOf(change.lastError)) || t("None")),
    detailRow(t("First failed"), since(shelvedFirstMs(change), model.now, { fallback: "—" })),
    detailRow(t("Last failed"), since(shelvedLastMs(change), model.now, { fallback: "—" })),
  );
}

function shelvedNotice(changes, model, ctx) {
  const shown = changes.slice(0, SHELVED_LIMIT);
  return h(
    "div",
    { class: "notice shelved-notice", "data-tone": "warn" },
    h(
      "strong",
      null,
      t("Shelved notification changes without a project ({n})", { n: num(changes.length) }),
    ),
    h(
      "ul",
      { class: "shelved-changes" },
      shown.map((change) => {
        const key = shelvedKey(change);
        return h(
          "li",
          { class: "shelved-change", "data-key": key, "data-render-key": key },
          auditDisclosure(
            ctx,
            key,
            h("span", { class: "shelved-line" }, shelvedLine(change)),
            () => shelvedDetails(change, model),
            { class: "shelved-toggle" },
          ),
        );
      }),
    ),
    changes.length > SHELVED_LIMIT
      ? h("p", { class: "shelved-more" }, t("and {n} more", { n: num(changes.length - SHELVED_LIMIT) }))
      : null,
  );
}

function anomalyWindowOf(ui) {
  return `${daysValue(ui, ANOMALY_WINDOW_KEY, ANOMALY_WINDOW_DAYS, DEFAULT_DAYS)}d`;
}

function normalizeAnomalyReasons(value) {
  if (!Array.isArray(value)) {
    return [];
  }
  const entries = [];
  for (const entry of value) {
    if (!isObject(entry)) {
      continue;
    }
    const reason = textOf(entry.reason);
    if (reason === "") {
      continue;
    }
    const kinds = Array.isArray(entry.kinds)
      ? entry.kinds.map((kind) => textOf(kind)).filter((kind) => kind !== "")
      : [];
    entries.push({
      reason,
      html: entry.reason_html,
      dismissed: nonNegativeCount(entry.dismissed),
      kinds,
    });
  }
  return entries;
}

// A window absent from an existing windows object counts as zeros.
function normalizeAnomalyWindow(raw) {
  const value = isObject(raw) ? raw : {};
  const byKind = [];
  if (Array.isArray(value.by_kind)) {
    value.by_kind.forEach((entry, index) => {
      if (!isObject(entry)) {
        return;
      }
      const kind = textOf(entry.kind);
      if (kind === "") {
        return;
      }
      byKind.push({
        kind,
        raised: nonNegativeCount(entry.raised),
        cleared: nonNegativeCount(entry.cleared),
        dismissed: nonNegativeCount(entry.dismissed),
        recurring: nonNegativeCount(entry.recurring),
        order: index,
      });
    });
  }
  byKind.sort((left, right) => (right.raised - left.raised) || (left.order - right.order));
  return {
    raised: nonNegativeCount(value.raised),
    cleared: nonNegativeCount(value.cleared),
    dismissed: nonNegativeCount(value.dismissed),
    recurring: nonNegativeCount(value.recurring),
    byKind,
    reasons: normalizeAnomalyReasons(value.top_dismiss_reasons),
  };
}

function normalizeAnomalySummary(raw) {
  if (!isObject(raw)) {
    return null;
  }
  const signals = normalizeAnomalyReasons(raw.improvement_signals);
  const rawWindows = raw.windows;
  const windows = isObject(rawWindows) ? rawWindows : null;
  return {
    windows: windows === null
      ? null
      : Object.fromEntries(ANOMALY_WINDOW_DAYS.map((days) => {
          const key = `${days}d`;
          return [key, normalizeAnomalyWindow(windows[key])];
        })),
    signals,
  };
}

function anomalySummaryOf(model) {
  const raw = model.anomalySummary;
  if (!isObject(raw)) {
    return null;
  }
  let summary = anomalySummaryCache.get(raw);
  if (summary === undefined) {
    summary = normalizeAnomalySummary(raw);
    anomalySummaryCache.set(raw, summary);
  }
  return summary;
}

function anomalyBarFill(raised, peak) {
  if (!(peak > 0)) {
    return "0.0%";
  }
  return `${Math.min(100, (raised / peak) * 100).toFixed(1)}%`;
}

function anomalyReasonSignature(entry) {
  return [
    entry.reason,
    entry.html,
    entry.dismissed,
    num(entry.dismissed),
    t("{n}×", { n: num(entry.dismissed) }),
    entry.kinds.map(kindLabel),
  ];
}

function anomalySummarySignature(model, ctx) {
  const ui = ctx.ui;
  const summary = anomalySummaryOf(model);
  const anomalies = Array.isArray(model.anomalies) ? model.anomalies : [];
  const windowKey = anomalyWindowOf(ui);
  const windowData = summary === null || summary.windows === null
    ? null
    : summary.windows[windowKey];
  let convergence;
  if (summary === null || summary.windows === null) {
    convergence = [t("Convergence"), t("No anomaly history.")];
  } else {
    const rows = windowData.byKind;
    const peak = Math.max(0, ...rows.map((row) => row.raised));
    convergence = [
      t("Convergence"),
      t("Window"),
      ANOMALY_WINDOW_DAYS.map((days) => [plural(days, "day"), windowKey === `${days}d`]),
      [
        ["Raised", windowData.raised, num(windowData.raised)],
        ["Cleared", windowData.cleared, num(windowData.cleared)],
        ["Dismissed", windowData.dismissed, num(windowData.dismissed)],
        ["Recurring", windowData.recurring, num(windowData.recurring)],
      ].map(([label, value, display]) => [t(label), value, display]),
      [t("Kind"), t("Raised"), t("Cleared"), t("Dismissed"), t("Recurring")],
      rows.length === 0
        ? t("No anomalies in this window.")
        : rows.map((row) => [
            row.kind,
            kindLabel(row.kind),
            row.raised,
            row.cleared,
            row.dismissed,
            row.recurring,
            num(row.raised),
            num(row.cleared),
            num(row.dismissed),
            num(row.recurring),
            anomalyBarFill(row.raised, peak),
          ]),
    ];
  }
  const reasons = windowData === null ? [] : windowData.reasons;
  const signals = summary === null ? [] : summary.signals;
  const shownReasons = visibleCount(ui, "reasons", reasons.length, ANOMALY_REASON_INITIAL);
  const shownSignals = visibleCount(ui, "signals", signals.length, ANOMALY_SIGNAL_INITIAL);
  return {
    activeEmpty: anomalies.length === 0 ? t("No active anomalies.") : null,
    window: windowKey,
    convergence,
    reasons: [
      reasons.length,
      pagerValue(ui, "reasons"),
      reasons.length === 0 ? t("None") : reasons.slice(0, shownReasons).map(anomalyReasonSignature),
    ],
    signals: [
      t("Rule improvement signals"),
      t("the same reason dismissed twice or more in 30 days"),
      signals.length,
      num(signals.length),
      pagerValue(ui, "signals"),
      signals.length === 0
        ? t("No repeated dismissal signal.")
        : signals.slice(0, shownSignals).map(anomalyReasonSignature),
    ],
  };
}

function anomalyCardSummarySignature(card, model) {
  const item = itemDisplay(card.item, model.ctx || {});
  return [
    card.key,
    card.id,
    card.ids,
    card.project,
    textOf(card.text) || kindLabel(card.kind),
    item.present ? [item.label, item.full, item.href, item.title] : null,
    card.recipients.length > 0 ? null : t(ANOMALY_UNASSIGNED_NEXT),
    Number.isFinite(card.sinceMs)
      ? [t("discovered {time}", { time: relativeText(card.sinceMs, model.now) }), isoText(card.sinceMs), absoluteText(card.sinceMs)]
      : t("Discovery time unknown"),
    recurrenceText(card.recurrence),
    relatedCountText(card),
    mergedCountText(card),
  ];
}

function anomalyCardDetailsSignature(card, model) {
  const hasRecipients = card.recipients.length > 0;
  const age = anomalyAgeGrade(card.sinceMs, model.now);
  const recorded = lastRecordedEntries(card.recipients, model);
  return [
    card.recipients.join(t(", ")),
    recorded.map((entry) => [entry.name, entry.value]),
    age,
    t(age),
    nextStepText(card.kind, hasRecipients),
    closeWhenText(card.kind),
    relatedReasonSignature(card),
    improvementValueText(card),
    card.improvement ? card.improvement.html : null,
  ];
}

function anomalyCardSignature(card, model, ui) {
  const open = openValue(ui, card.key);
  return [
    anomalyCardSummarySignature(card, model),
    open,
    open ? anomalyCardDetailsSignature(card, model) : null,
  ];
}

function anomalyGroupSignature(group, model, ui) {
  const ageText = t(group.age);
  const ageTagText = t("oldest {age}", { age: ageText });
  const open = openValue(ui, group.key);
  const shown = visibleCount(ui, group.key, group.cards.length, ANOMALY_CARD_INITIAL);
  const groupSummary = [
    model.ctx && model.ctx.single ? null : [textOf(group.project) || t("unknown")],
    kindLabel(group.kind),
    num(group.count),
    group.recipients.length
      ? t("handled by {names}", { names: group.recipients.join(t(", ")) })
      : t("unassigned"),
    [ageTagText, group.age === "stalled" ? "warn" : "info"],
  ];
  return [
    group.key,
    group.project,
    group.kind,
    group.recipients,
    group.recipientKey,
    group.count,
    group.age,
    groupSummary,
    open,
    pagerValue(ui, group.key),
    open
      ? group.cards.slice(0, shown).map((card) => anomalyCardSignature(card, model, ui))
      : null,
  ];
}

function anomalyPanelSignature(model, ctx) {
  const ui = ctx.ui;
  const anomalies = Array.isArray(model.anomalies) ? model.anomalies : [];
  const groups = anomalyGroupsOf(model);
  const shownGroups = visibleCount(ui, "anomaly-groups", groups.length, ANOMALY_GROUP_INITIAL);
  const groupSignatures = groups
    .slice(0, shownGroups)
    .map((group) => anomalyGroupSignature(group, model, ui));
  const shelvedAll = shelvedChanges(model);
  const shelved = shelvedAll.slice(0, SHELVED_LIMIT).map((change) => {
    const key = shelvedKey(change);
    const open = openValue(ui, key);
    return [key, shelvedLine(change), open, open ? shelvedDetailsSignature(change, model) : null];
  });
  return {
    title: t("Agent anomalies"),
    count: anomalies.length,
    aside: t("handled by agent sessions, not by you"),
    activeTitle: t("Active now"),
    empty: t("No active anomalies."),
    groupCount: groups.length,
    pagerGroups: pagerValue(ui, "anomaly-groups"),
    groups: groupSignatures,
    shelved: shelvedAll.length > 0
      ? [
          t("Shelved notification changes without a project ({n})", { n: num(shelvedAll.length) }),
          shelved,
          shelvedAll.length > SHELVED_LIMIT
            ? t("and {n} more", { n: num(shelvedAll.length - SHELVED_LIMIT) })
            : null,
        ]
      : null,
    summary: anomalySummarySignature(model, ctx),
  };
}

function anomalySection(key, title, body) {
  return h(
    "section",
    {
      class: "anomaly-section",
      "data-section": key,
      "data-render-key": `anomaly:${key}`,
    },
    h("h3", { class: "section-title" }, title),
    body,
  );
}

function anomalyConvergenceBody(ctx, summary, windowKey) {
  if (summary === null || summary.windows === null) {
    return empty(t("No anomaly history."));
  }
  const win = summary.windows[windowKey];
  const toolbar = h(
    "div",
    { class: "toolbar" },
    daysPicker(ctx.ui, ANOMALY_WINDOW_KEY, ANOMALY_WINDOW_DAYS, DEFAULT_DAYS, t("Window")),
  );
  const kpis = h(
    "div",
    { class: "kpis kpis-compact" },
    [
      ["Raised", win.raised],
      ["Cleared", win.cleared],
      ["Dismissed", win.dismissed],
      ["Recurring", win.recurring],
    ].map(([label, value]) => h(
      "div",
      { class: "kpi" },
      h("span", { class: "kpi-label" }, t(label)),
      h("span", { class: "kpi-value" }, num(value)),
    )),
  );
  if (win.byKind.length === 0) {
    return [toolbar, kpis, empty(t("No anomalies in this window."))];
  }
  const peak = Math.max(0, ...win.byKind.map((row) => row.raised));
  const header = h(
    "thead",
    null,
    h(
      "tr",
      null,
      h("th", { scope: "col" }, t("Kind")),
      h("th", { scope: "col", class: "num" }, t("Raised")),
      h("th", { scope: "col", class: "bar-cell" }),
      h("th", { scope: "col", class: "num" }, t("Cleared")),
      h("th", { scope: "col", class: "num" }, t("Dismissed")),
      h("th", { scope: "col", class: "num" }, t("Recurring")),
    ),
  );
  const rows = win.byKind.map((row) => h(
    "tr",
    { "data-render-key": `convergence:${row.kind}` },
    h("th", { scope: "row" }, kindLabel(row.kind)),
    h("td", { class: "num" }, num(row.raised)),
    h(
      "td",
      { class: "bar-cell" },
      h("span", { class: "bar", vars: { "--fill": anomalyBarFill(row.raised, peak) } }),
    ),
    h("td", { class: "num" }, num(row.cleared)),
    h("td", { class: "num" }, num(row.dismissed)),
    h("td", { class: "num" }, num(row.recurring)),
  ));
  const table = h(
    "div",
    {
      class: "table-scroll",
      "data-scroll": "convergence",
      "data-scroll-key": "convergence",
    },
    h("table", { class: "grid-table" }, header, h("tbody", null, rows)),
  );
  return [toolbar, kpis, table];
}

function anomalyReasonRow(row) {
  return h(
    "li",
    { "data-render-key": row.renderKey },
    h("span", { class: "count" }, t("{n}×", { n: num(row.dismissed) })),
    h(
      "span",
      { class: "reason-text", title: row.reason },
      richInline(row.html, row.reason),
    ),
    h("span", { class: "muted reason-kinds" }, row.kinds.map(kindLabel).join(t(", "))),
  );
}

function anomalyReasonList(ctx, entries, key, initial, step, emptyText) {
  if (entries.length === 0) {
    return empty(t(emptyText));
  }
  const rows = entries.map((entry, index) => ({
    ...entry,
    renderKey: `reason:${key}:${index}`,
  }));
  return h(
    "ul",
    { class: "reasons" },
    auditPager(ctx, key, rows, (row) => anomalyReasonRow(row), initial, step),
  );
}

function anomaliesPanel(model, ctx) {
  const anomalies = Array.isArray(model.anomalies) ? model.anomalies : [];
  const groups = anomalyGroupsOf(model);
  const shelved = shelvedChanges(model);
  const windowKey = anomalyWindowOf(ctx.ui);
  const summary = anomalySummaryOf(model);
  const windowData = summary === null || summary.windows === null
    ? null
    : summary.windows[windowKey];
  const reasons = windowData === null ? [] : windowData.reasons;
  const signals = summary === null ? [] : summary.signals;
  const body = [];
  if (shelved.length > 0) {
    body.push(shelvedNotice(shelved, model, ctx));
  }
  const activeBody = groups.length > 0
    ? auditPager(
        ctx,
        "anomaly-groups",
        groups,
        (group) => anomalyGroupNode(group, model, ctx),
        ANOMALY_GROUP_INITIAL,
        ANOMALY_GROUP_STEP,
      )
    : empty(t("No active anomalies."));
  body.push(anomalySection("active", t("Active now"), activeBody));
  body.push(
    anomalySection(
      "convergence",
      t("Convergence"),
      anomalyConvergenceBody(ctx, summary, windowKey),
    ),
  );
  body.push(
    anomalySection(
      "reasons",
      t("Top dismiss reasons"),
      anomalyReasonList(
        ctx,
        reasons,
        "reasons",
        ANOMALY_REASON_INITIAL,
        ANOMALY_REASON_STEP,
        "None",
      ),
    ),
  );
  body.push(
    anomalySection(
      "signals",
      [
        t("Rule improvement signals"),
        h("span", { class: "count" }, num(signals.length)),
        h(
          "span",
          { class: "muted" },
          t("the same reason dismissed twice or more in 30 days"),
        ),
      ],
      anomalyReasonList(
        ctx,
        signals,
        "signals",
        ANOMALY_SIGNAL_INITIAL,
        ANOMALY_SIGNAL_STEP,
        "No repeated dismissal signal.",
      ),
    ),
  );
  const node = panel(
    t("Agent anomalies"),
    {
      id: "anomalies",
      count: anomalies.length,
      aside: h("span", { class: "muted" }, t("handled by agent sessions, not by you")),
    },
    body,
  );
  node.setAttribute("data-render-key", "panel:anomalies");
  return node;
}

function buildAudit(model, ctx) {
  return h(
    "div",
    { class: "columns columns-even audit-block" },
    h("div", { class: "column-main" }, decisionsPanel(model, ctx)),
    h("div", { class: "column-side" }, anomaliesPanel(model, ctx)),
  );
}

export const auditView = {
  key: "audit",
  label: "Audit",
  usesObserve: false,
  badge(model) {
    const anomalies = model && Array.isArray(model.anomalies) ? model.anomalies : [];
    if (anomalies.length === 0) {
      return null;
    }
    return {
      text: String(anomalies.length),
      label: tn(anomalies.length, "{n} anomaly", "{n} anomalies"),
    };
  },
  blocks(model, ctx) {
    if (!model || !ctx || !ctx.ui) {
      return [];
    }
    return [
      {
        key: "audit",
        signature: auditSignature(model, ctx),
        build: () => buildAudit(model, ctx),
      },
    ];
  },
};
