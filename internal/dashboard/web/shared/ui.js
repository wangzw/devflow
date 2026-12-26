// Shared DOM helpers, explicit formatting, components and the pager.
// Only markup() parses HTML; nothing here looks up the message catalog
// automatically or depends on the redesign page shell.

import { locale, t, tn } from "./i18n.js";
import { absTime, clockTime, parseTime } from "./time.js";

export { absTime, clockTime, parseTime };

const SVG_NS = "http://www.w3.org/2000/svg";
const LAZY_SUBTREE = Symbol.for("devflow.lazy-listeners");

// Subtrees created after the initial build carry listeners the renderer did
// not observe, so it replaces them instead of reusing them on later renders.
function markLazyNode(node) {
  if (!node || typeof node !== "object") {
    return;
  }
  if (node.nodeType === 1) {
    node[LAZY_SUBTREE] = true;
  }
  const children = node.childNodes ? Array.from(node.childNodes) : [];
  for (const child of children) {
    markLazyNode(child);
  }
}

function appendChildren(parent, children, lazy) {
  for (const child of children) {
    if (child === null || child === undefined || child === false) {
      continue;
    }
    if (Array.isArray(child)) {
      appendChildren(parent, child, lazy);
    } else if (typeof child === "object" && typeof child.nodeType === "number") {
      if (lazy) {
        markLazyNode(child);
      }
      parent.appendChild(child);
    } else if (typeof child === "string" || typeof child === "number") {
      parent.appendChild(document.createTextNode(String(child)));
    }
  }
}

function dataAttributeName(key) {
  return `data-${String(key).replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`)}`;
}

const DANGEROUS_ATTRS = new Set([
  "srcdoc",
  "formaction",
  "xlink:href",
  "xlinkhref",
  "xmlns:xlink",
  "xmlnsxlink",
]);
const URL_ATTRS = new Set(["href", "src", "poster", "background", "cite", "action"]);

function unsafeURL(text) {
  const compact = text.replace(/[\u0000-\u0020\u007f-\u009f]/g, "").toLowerCase();
  return compact.startsWith("javascript:") || compact.startsWith("vbscript:") || compact.startsWith("data:");
}

function applyAttrs(element, attrs) {
  if (attrs === null || attrs === undefined || typeof attrs !== "object" || Array.isArray(attrs)) {
    return;
  }
  for (const [name, value] of Object.entries(attrs)) {
    if (value === null || value === undefined || value === false) {
      continue;
    }
    const lower = name.toLowerCase();
    if (lower === "class") {
      element.setAttribute("class", value === true ? "" : String(value));
      continue;
    }
    if (lower === "data") {
      if (value && typeof value === "object" && !Array.isArray(value)) {
        for (const [key, entry] of Object.entries(value)) {
          if (entry === null || entry === undefined || entry === false) {
            continue;
          }
          element.setAttribute(dataAttributeName(key), entry === true ? "" : String(entry));
        }
      }
      continue;
    }
    if (lower === "vars") {
      if (value && typeof value === "object" && !Array.isArray(value) && element.style) {
        for (const [key, entry] of Object.entries(value)) {
          if (!key.startsWith("--") || entry === null || entry === undefined || entry === false) {
            continue;
          }
          element.style.setProperty(key, entry === true ? "" : String(entry));
        }
      }
      continue;
    }
    if (lower.startsWith("on") && lower.length > 2) {
      if (typeof value === "function") {
        element.addEventListener(lower.slice(2), value);
      }
      continue;
    }
    if (DANGEROUS_ATTRS.has(lower)) {
      continue;
    }
    if (URL_ATTRS.has(lower)) {
      const text = value === true ? "" : String(value);
      if (unsafeURL(text)) {
        continue;
      }
      element.setAttribute(name, text);
      continue;
    }
    if (value === true) {
      element.setAttribute(name, "");
    } else {
      element.setAttribute(name, String(value));
    }
  }
}

/**
 * Marks recorded or otherwise literal text. It is a plain text node, never
 * looked up in the message catalog; empty values become null so a fallback
 * label can follow with ||.
 */
export function raw(text) {
  if (text === null || text === undefined || text === "") {
    return null;
  }
  return document.createTextNode(String(text));
}

export function h(tag, attrs, ...children) {
  const element = document.createElement(tag);
  applyAttrs(element, attrs);
  appendChildren(element, children);
  return element;
}

export function s(tag, attrs, ...children) {
  const element = document.createElementNS(SVG_NS, tag);
  applyAttrs(element, attrs);
  appendChildren(element, children);
  return element;
}

// ---- recorded Markdown ------------------------------------------------------

const HTML_NS = "http://www.w3.org/1999/xhtml";
const MARKUP_TAGS = new Set(["p", "br", "ul", "ol", "li", "blockquote", "pre", "code", "strong", "em", "a"]);
const WEB_URL = /^https?:\/\//;
const LIST_START = /^-?\d{1,9}$/;

function rebuildMarkup(node) {
  if (node.nodeType === 3) {
    return document.createTextNode(node.nodeValue);
  }
  if (node.nodeType !== 1) {
    return null;
  }
  const tag = node.localName;
  if (node.namespaceURI !== HTML_NS || !MARKUP_TAGS.has(tag)) {
    return raw(node.textContent);
  }
  const children = Array.from(node.childNodes, rebuildMarkup);
  if (tag === "a") {
    const href = node.getAttribute("href");
    return href !== null && WEB_URL.test(href)
      ? h("a", { href, target: "_blank", rel: "noopener" }, children)
      : children;
  }
  if (tag === "ol") {
    const start = node.getAttribute("start");
    return h("ol", { start: start !== null && LIST_START.test(start) ? String(Number(start)) : null }, children);
  }
  return h(tag, null, children);
}

/**
 * Returns the nodes of HTML the service rendered from recorded Markdown,
 * keeping only p, br, ul, ol, li, blockquote, pre, code, strong, em and a.
 * An ol keeps an integer start; an a keeps an http or https href and opens
 * in a new tab, and without one leaves only its content; any other element
 * leaves only its text. When html is not a string, source is inserted as
 * text with raw(). An empty result is null, as with raw().
 */
export function markup(html, source) {
  if (typeof html !== "string") {
    return raw(source);
  }
  const template = document.createElement("template");
  template.innerHTML = html;
  const fragment = document.createDocumentFragment();
  appendChildren(fragment, Array.from(template.content.childNodes, rebuildMarkup));
  return fragment.firstChild ? fragment : null;
}

// Builds a localized message around one placeholder that is a DOM node (for
// example a <time> or session name), so the label and value stay one message.
export function messageWithSlot(message, params, name, nodes) {
  const token = "\u0000";
  const values = { ...(params || {}), [name]: token };
  const formatted = t(message, values);
  const parts = formatted.split(token);
  const children = Array.isArray(nodes) ? nodes : [nodes];
  if (parts.length < 2) {
    return [t(message, { ...(params || {}), [name]: "" }), ...children];
  }
  const out = [];
  parts.forEach((part, index) => {
    if (index > 0) {
      out.push(...children);
    }
    if (part !== "") {
      out.push(part);
    }
  });
  return out;
}

const ICONS = {
  check: "M3.5 8.5l3 3 6-7",
  alert: "M8 2.2l6.3 11H1.7L8 2.2zM8 6.5v3.2M8 11.6v.1",
  stop: "M8 1.8a6.2 6.2 0 100 12.4A6.2 6.2 0 008 1.8zM8 4.8v3.8M8 10.9v.1",
  pause: "M5.5 3.5v9M10.5 3.5v9",
  play: "M5 3.5l7 4.5-7 4.5z",
  refresh: "M13 8a5 5 0 11-1.6-3.7M13 2.5v3h-3",
  external: "M6.5 3.5h-3v9h9v-3M9 3.5h3.5V7M12.2 3.8L7.5 8.5",
  chevron: "M6 3.5L10.5 8 6 12.5",
  clock: "M8 1.8a6.2 6.2 0 100 12.4A6.2 6.2 0 008 1.8zM8 4.5V8l2.4 1.6",
  arrow: "M3 8h10M9.5 4.5L13 8l-3.5 3.5",
  wait: "M4.5 2.5h7M4.5 13.5h7M5 2.5c0 3 6 3.5 6 5.5s-6 2.5-6 5.5M11 2.5c0 3-6 3.5-6 5.5s6 2.5 6 5.5",
  user: "M8 8.2a2.8 2.8 0 100-5.6 2.8 2.8 0 000 5.6zM2.8 13.6c.5-2.4 2.6-3.8 5.2-3.8s4.7 1.4 5.2 3.8",
  bot: "M4 6.5h8v6H4zM8 6.5V4M8 3.6v.1M6.3 9.3v.1M9.7 9.3v.1M2.5 9v2M13.5 9v2",
  search: "M7 2.5a4.5 4.5 0 100 9 4.5 4.5 0 000-9zM10.3 10.3l3.2 3.2",
};

export function icon(name, label) {
  const path = s("path", {
    d: ICONS[name] || "",
    fill: "none",
    stroke: "currentColor",
    "stroke-width": "1.6",
    "stroke-linecap": "round",
    "stroke-linejoin": "round",
  });
  const attrs = { class: `icon icon-${name}`, viewBox: "0 0 16 16", width: "16", height: "16" };
  if (label !== null && label !== undefined && label !== "") {
    return s("svg", { ...attrs, role: "img", "aria-label": label }, path);
  }
  return s("svg", { ...attrs, "aria-hidden": "true" }, path);
}

// ---- lifecycle stages -------------------------------------------------------

export const STAGES = [
  { key: "queued", label: "Queued", statuses: ["Dispatched", "Reopened", "Created"] },
  { key: "in-progress", label: "In progress", statuses: ["Returned", "In progress"] },
  { key: "in-review", label: "In review", statuses: ["Submitted"] },
  { key: "ready", label: "Ready to land", statuses: ["Boarded", "Unboarded", "Approved"] },
  { key: "done", label: "Done", statuses: ["Landed", "Completed", "Withdrawn"] },
];

const STAGE_BY_STATUS = new Map(
  STAGES.flatMap((stage) => stage.statuses.map((status) => [status, stage.key])),
);

export const WARN_STATUSES = new Set(["Returned", "Unboarded"]);

export function stageOf(status) {
  return STAGE_BY_STATUS.get(status) || "other";
}

export function stageLabel(key) {
  const stage = STAGES.find((entry) => entry.key === key);
  return t(stage ? stage.label : "Other");
}

const STATUS_RANKS = new Map();
for (const stage of STAGES) {
  for (let index = 0; index < stage.statuses.length; index += 1) {
    const status = stage.statuses[index];
    if (!STATUS_RANKS.has(status)) {
      STATUS_RANKS.set(status, index);
    }
  }
}

export function statusRank(status) {
  const rank = STATUS_RANKS.get(status);
  return rank === undefined ? 99 : rank;
}

/**
 * Returns the display text of a unit or item status: a lifecycle status of
 * STAGES, or "Unknown", in the current language; "Unknown" for an empty
 * status; any other status exactly as given, never looked up in the message
 * catalog.
 */
export function statusText(status) {
  if (status === null || status === undefined || status === "") {
    return t("Unknown");
  }
  const value = String(status);
  return value === "Unknown" || STAGE_BY_STATUS.has(value) ? t(value) : value;
}

export function pill(status, extraClass) {
  const stage = status === "Withdrawn" ? "withdrawn" : stageOf(status);
  const warn = WARN_STATUSES.has(status);
  const data = warn ? { stage, tone: "warn" } : { stage };
  return h(
    "span",
    { class: `pill${extraClass ? ` ${extraClass}` : ""}`, data },
    warn ? icon("alert") : h("i", { class: "dot", "aria-hidden": "true" }),
    statusText(status),
  );
}

/**
 * Renders a chip with an optional tone and icon. options.label, when given,
 * is the chip's tooltip and accessible name, for a chip whose visible text
 * is a short form of it; the chip is then an image to assistive technology.
 */
export function tag(text, tone, iconName, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const label = opts.label === null || opts.label === undefined ? "" : String(opts.label);
  return h(
    "span",
    {
      class: "tag",
      data: tone ? { tone } : null,
      role: label !== "" ? "img" : null,
      "aria-label": label !== "" ? label : null,
      title: label !== "" ? label : null,
    },
    iconName ? icon(iconName) : null,
    text,
  );
}

// ---- numbers and time -------------------------------------------------------

const NUMBER_FORMATS = new Map();

function numberFormat() {
  const language = locale() === "zh" ? "zh-CN" : "en-US";
  let format = NUMBER_FORMATS.get(language);
  if (!format) {
    format = new Intl.NumberFormat(language);
    NUMBER_FORMATS.set(language, format);
  }
  return format;
}

export function num(value) {
  if (!Number.isFinite(value)) {
    return "—";
  }
  return numberFormat().format(value);
}

export function compact(value) {
  if (!Number.isFinite(value)) {
    return "—";
  }
  const zh = locale() === "zh";
  const abs = Math.abs(value);
  const units = zh
    ? [[1e8, " 亿", 1e8], [1e4, " 万", 1e4]]
    : [[1e12, "T", 1e12], [1e9, "B", 1e9], [1e6, "M", 1e6], [1e4, "K", 1e3]];
  const format = numberFormat();
  for (const [limit, suffix, divisor] of units) {
    if (abs >= limit) {
      const scaled = value / divisor;
      return `${scaled >= 100 ? format.format(Math.round(scaled)) : scaled.toFixed(1)}${suffix}`;
    }
  }
  return format.format(value);
}

// plural(3, "unit") gives "3 units"; the Chinese catalog holds "{n} units".
export function plural(count, one, many) {
  return tn(count, `{n} ${one}`, `{n} ${many || `${one}s`}`);
}

export function dur(seconds) {
  if (!Number.isFinite(seconds) || seconds < 0) {
    return "—";
  }
  const zh = locale() === "zh";
  const total = Math.floor(seconds);
  if (total < 60) {
    return zh ? `${total} 秒` : `${total}s`;
  }
  const minutes = Math.floor(total / 60);
  if (minutes < 60) {
    return zh ? `${minutes} 分钟` : `${minutes}m`;
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    if (zh) {
      return minutes % 60 ? `${hours} 小时 ${minutes % 60} 分` : `${hours} 小时`;
    }
    return minutes % 60 ? `${hours}h ${minutes % 60}m` : `${hours}h`;
  }
  const days = Math.floor(hours / 24);
  if (zh) {
    return hours % 24 ? `${days} 天 ${hours % 24} 小时` : `${days} 天`;
  }
  return hours % 24 ? `${days}d ${hours % 24}h` : `${days}d`;
}

const MONTHS = [
  "Jan", "Feb", "Mar", "Apr", "May", "Jun",
  "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
];

export function localDate(value) {
  const ms = typeof value === "number" ? value : parseTime(value);
  if (!Number.isFinite(ms)) {
    return "—";
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  if (locale() === "zh") {
    return `${date.getMonth() + 1}月${date.getDate()}日`;
  }
  return `${MONTHS[date.getMonth()]} ${date.getDate()}`;
}

// Relative time with the exact local time one hover away.
export function since(value, now = Date.now(), options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const ms = typeof value === "number" ? value : parseTime(value);
  if (!Number.isFinite(ms)) {
    return h("span", { class: "muted" }, opts.fallback || "—");
  }
  const reference = Number.isFinite(now) ? now : Date.now();
  const elapsed = dur((reference - ms) / 1000);
  return h(
    "time",
    { datetime: new Date(ms).toISOString(), title: absTime(ms) },
    opts.suffix === false ? elapsed : t("{d} ago", { d: elapsed }),
  );
}

// ---- issue references -------------------------------------------------------

const ISSUE = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)#([1-9]\d*)$/;

export function issueHref(issue) {
  const match = typeof issue === "string" ? ISSUE.exec(issue.trim()) : null;
  return match ? `https://github.com/${match[1]}/${match[2]}/issues/${match[3]}` : "";
}

function sameProjectIssue(match, ctx) {
  if (!(ctx && ctx.single) || !match) {
    return false;
  }
  const project = typeof ctx.project === "string" ? ctx.project.trim() : "";
  if (project === "") {
    return true;
  }
  return `${match[1]}/${match[2]}`.toLowerCase() === project.toLowerCase();
}

function fallbackLabel(item) {
  if (!item || item.id === undefined) {
    return t("item");
  }
  const params = { id: item.id };
  switch (item.kind) {
    case "task":
      return t("task {id}", params);
    case "unit":
      return t("unit {id}", params);
    case "work-item":
      return t("work item {id}", params);
    case undefined:
    case null:
    case "":
      return t("item {id}", params);
    default:
      return `${item.kind} ${item.id}`;
  }
}

// "#721" for the selected project in a single-project context; other projects
// and multi-project views keep "repo#721".
export function issueLabel(item, ctx) {
  const issue = item && typeof item.issue === "string" ? item.issue.trim() : "";
  const match = ISSUE.exec(issue);
  if (!match) {
    if (issue) {
      return issue;
    }
    return fallbackLabel(item);
  }
  return sameProjectIssue(match, ctx) ? `#${match[3]}` : `${match[2]}#${match[3]}`;
}

// Across projects the repository name is cut to a fixed width in CSS, so a long
// name cannot push the title out of its line; the full issue stays in the tooltip.
export function ref(item, ctx, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const entry = item && typeof item === "object" ? item : {};
  const issue = typeof entry.issue === "string" ? entry.issue.trim() : "";
  const match = ISSUE.exec(issue);
  const href = opts.link === false ? "" : issueHref(issue);
  const itemTitle = entry.title === null || entry.title === undefined ? "" : String(entry.title);
  const full = issue ? `${issue}${itemTitle ? ` ${itemTitle}` : ""}` : issueLabel(entry, ctx);
  const compact = Boolean(match && ctx && ctx.single && sameProjectIssue(match, ctx));
  const content = match && !compact
    ? [h("span", { class: "ref-repo" }, match[2]), `#${match[3]}`]
    : [issueLabel(entry, ctx)];
  if (!href) {
    return h("span", { class: "ref", title: full }, content);
  }
  return h(
    "a",
    {
      class: "ref",
      href,
      target: "_blank",
      rel: "noopener",
      title: full,
      "aria-label": full,
      onclick: (event) => event.stopPropagation(),
    },
    content,
  );
}

const PROJECT = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)$/;

export function pullHref(project, number) {
  const match = typeof project === "string" ? PROJECT.exec(project.trim()) : null;
  return match && Number.isInteger(number) && number > 0
    ? `https://github.com/${match[1]}/${match[2]}/pull/${number}`
    : "";
}

export function pullRef(project, number, label) {
  const name = typeof project === "string" ? project.trim() : "";
  const content = typeof label === "string" && label !== "" ? label : t("PR #{n}", { n: number });
  const full = t("PR {project}#{n}", { project: name, n: number });
  const href = pullHref(name, number);
  if (!href) {
    return h("span", { class: "ref", title: full }, content);
  }
  return h(
    "a",
    {
      class: "ref",
      href,
      target: "_blank",
      rel: "noopener",
      title: full,
      "aria-label": full,
      onclick: (event) => event.stopPropagation(),
    },
    content,
  );
}

// ---- small components -------------------------------------------------------

export function empty(text) {
  return h("p", { class: "empty" }, text);
}

export function panel(title, options, ...body) {
  const opts = options && typeof options === "object" ? options : {};
  const count = opts.count !== null && opts.count !== undefined
    ? h("span", { class: "count" }, num(opts.count))
    : null;
  const head = h(
    "header",
    { class: "panel-head" },
    h("h2", null, title, count),
    opts.aside ? h("div", { class: "panel-aside" }, opts.aside) : null,
  );
  return h(
    "section",
    { class: `panel${opts.class ? ` ${opts.class}` : ""}`, id: opts.id },
    head,
    opts.note ? h("p", { class: "panel-note" }, opts.note) : null,
    ...body,
  );
}

// Elapsed time against the usual duration. The track spans 0 to 5× usual, the
// point at which a unit counts as unusually long; the tick marks 1× usual.
export function elapsedMeter(unit) {
  const entry = unit && typeof unit === "object" ? unit : {};
  if (entry.elapsed === null || entry.elapsed === undefined) {
    return h("span", { class: "muted" }, "—");
  }
  const elapsedText = dur(entry.elapsed);
  const value = h("span", { class: "elapsed-value" }, elapsedText);
  if (!entry.usual) {
    return h(
      "span",
      { class: "elapsed", title: t("No usual duration: fewer than 5 records for this phase") },
      value,
      h("span", { class: "elapsed-usual muted" }, t("no usual yet")),
    );
  }
  const ratio = entry.elapsed / entry.usual;
  const label = t("{elapsed} in this status, usually {usual} ({ratio}× usual)", {
    elapsed: elapsedText,
    usual: dur(entry.usual),
    ratio: ratio.toFixed(1),
  });
  return h(
    "span",
    { class: "elapsed", title: label, data: entry.long ? { long: "true" } : null },
    value,
    h("span", { class: "elapsed-usual muted" }, t("usual {d}", { d: dur(entry.usual) })),
    h(
      "span",
      {
        class: "meter",
        role: "img",
        "aria-label": label,
        vars: { "--fill": `${Math.min(100, (ratio / 5) * 100).toFixed(1)}%` },
      },
      h("i", { class: "meter-fill" }),
      h("i", { class: "meter-tick" }),
    ),
  );
}

const BREAKDOWN = [
  ["done", "{n} done"],
  ["ready", "{n} ready to land"],
  ["in-review", "{n} in review"],
  ["in-progress", "{n} in progress"],
  ["queued", "{n} queued"],
  ["other", "{n} other"],
  ["withdrawn", "{n} withdrawn"],
];

// Thin segmented bar: one segment per unit, in lifecycle order.
export function progressBar(counts, total, label) {
  const tally = counts && typeof counts === "object" ? counts : {};
  const accessible = label === null || label === undefined || label === ""
    ? breakdownText(tally)
    : String(label);
  const bar = h("span", { class: "progress", role: "img", "aria-label": accessible });
  if (!total) {
    return bar;
  }
  for (const [key, message] of BREAKDOWN) {
    const count = tally[key] || 0;
    if (!count) {
      continue;
    }
    bar.appendChild(
      h("i", {
        class: "progress-seg",
        data: { stage: key },
        vars: { "--share": String(count) },
        title: t(message, { n: num(count) }),
      }),
    );
  }
  return bar;
}

export function breakdownText(counts) {
  const tally = counts && typeof counts === "object" ? counts : {};
  const parts = BREAKDOWN
    .filter(([key]) => tally[key])
    .map(([key, message]) => t(message, { n: num(tally[key]) }));
  return parts.length ? parts.join(t(" · ")) : t("No units");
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

export function daysValue(ui, key, options, fallback) {
  const value = uiGet(ui, key, fallback);
  return Array.isArray(options) && options.includes(value) ? value : fallback;
}

// Segmented day-count buttons; the choice lives in `ui` under `key`.
export function daysPicker(ui, key, options, fallback, label) {
  const current = daysValue(ui, key, options, fallback);
  return h(
    "span",
    { class: "segmented", role: "group", "aria-label": label },
    options.map((days) =>
      h(
        "button",
        {
          type: "button",
          class: "seg",
          "aria-pressed": current === days ? "true" : "false",
          data: { key: `${key}:${days}`, focusKey: `${key}:${days}` },
          onclick: () => {
            uiSet(ui, key, days);
          },
        },
        plural(days, "day"),
      ),
    ),
  );
}

// A disclosure whose open state lives in `ui`, not only in the DOM.
// options.onToggle(open, details) runs after each toggle; use it instead of a
// second toggle listener, which a re-render on the state change would skip.
export function disclosure(ui, key, summary, body, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const open = Boolean(uiGet(ui, key, false));
  const summaryNode = h(
    "summary",
    {
      class: `disclosure-toggle${opts.class ? ` ${opts.class}` : ""}`,
      "data-focus-key": `disclosure:${key}`,
    },
    icon("chevron"),
    summary,
  );
  const label = opts.label === null || opts.label === undefined ? "" : String(opts.label).trim();
  if (label !== "") {
    const summaryText = (summaryNode.textContent || "").trim();
    summaryNode.setAttribute("aria-label", [summaryText, label].filter(Boolean).join(" "));
  }
  const bodyNode = h("div", { class: "disclosure-body" });
  let built = false;
  const appendBody = (target, lazy) => {
    if (built) {
      return;
    }
    built = true;
    appendChildren(target || bodyNode, [typeof body === "function" ? body() : body], lazy === true);
  };
  if (open || typeof body !== "function") {
    appendBody(bodyNode, false);
  }
  const details = h(
    "details",
    {
      class: "disclosure",
      data: { stateKey: key, renderKey: `disclosure:${key}` },
      open: open ? true : null,
    },
    summaryNode,
    bodyNode,
  );
  // The renderer migrates listeners to reused live nodes, so resolve the
  // toggled details and its body from the event rather than the build-time nodes.
  // The body of this build fills in only when no re-render filled it already.
  // A details element built open fires toggle even outside the document, as
  // every discarded render candidate does, so only a connected one counts.
  details.addEventListener("toggle", (event) => {
    const target = event && event.currentTarget && event.currentTarget.nodeType === 1
      ? event.currentTarget
      : details;
    if (!target.isConnected) {
      return;
    }
    const next = target.open;
    uiSet(ui, key, next);
    if (next) {
      const liveBody = target.querySelector(".disclosure-body") || bodyNode;
      if (!liveBody.firstChild) {
        appendBody(liveBody, true);
      }
    }
    if (typeof opts.onToggle === "function") {
      opts.onToggle(next, target);
    }
  });
  return details;
}

function insertRendered(parent, child, before, lazy) {
  if (child === null || child === undefined || child === false) {
    return;
  }
  if (Array.isArray(child)) {
    for (const entry of child) {
      insertRendered(parent, entry, before, lazy);
    }
    return;
  }
  if (typeof child === "object" && typeof child.nodeType === "number") {
    if (lazy) {
      markLazyNode(child);
    }
    parent.insertBefore(child, before);
  } else if (typeof child === "string" || typeof child === "number") {
    parent.insertBefore(document.createTextNode(String(child)), before);
  }
}

const FOCUSABLE =
  "a[href], button:not([disabled]), summary, input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]";

function elementsBefore(container, node) {
  let count = 0;
  for (let child = container.firstElementChild; child && child !== node; child = child.nextElementSibling) {
    count += 1;
  }
  return count;
}

// Focuses a row a pager revealed: the row itself when it takes focus,
// otherwise its first visible control, otherwise the row made focusable.
function focusRevealedRow(row) {
  if (!row || row.nodeType !== 1 || typeof row.focus !== "function") {
    return;
  }
  let target = row.matches(FOCUSABLE)
    ? row
    : Array.from(row.querySelectorAll(FOCUSABLE))
      .find((node) => node.tabIndex >= 0 && node.getClientRects().length > 0) || null;
  if (target === null) {
    row.setAttribute("tabindex", "-1");
    target = row;
  }
  target.focus();
}

// A list that may be very long shows its first items and grows a page at a
// time. How many are shown is kept in `ui` under "pager:"+key, so it survives
// re-rendering, language switches and view switches. The wrapper has no box of
// its own; the items stay children of the layout they were written for. A
// keyboard activation of the control moves focus to the first new row.
export function pager(ui, key, items, render, initial, step) {
  const list = Array.isArray(items) ? items : [];
  const storageKey = `pager:${key}`;
  const initialSize = Number.isFinite(Number(initial))
    ? Math.max(0, Math.floor(Number(initial)))
    : 0;
  const stepSize = Number.isFinite(Number(step)) && Number(step) > 0
    ? Math.max(1, Math.floor(Number(step)))
    : 1;
  const storedRaw = Number(uiGet(ui, storageKey, 0));
  const stored = Number.isFinite(storedRaw) ? Math.max(0, Math.floor(storedRaw)) : 0;
  let shown = Math.min(list.length, Math.max(initialSize, stored));
  const box = h("div", { class: "pager" });
  for (const item of list.slice(0, shown)) {
    appendChildren(box, [render(item)]);
  }
  if (shown >= list.length) {
    return box;
  }
  const control = h("button", {
    type: "button",
    class: "pager-more",
    "data-focus-key": storageKey,
  });
  const label = (target) => {
    const controlNode = target || control;
    const left = list.length - shown;
    controlNode.replaceChildren(
      icon("chevron"),
      h("span", null, t("Show {n} more", { n: num(Math.min(stepSize, left)) })),
      h("span", { class: "muted" }, t("{n} not shown", { n: num(left) })),
    );
  };
  // Reused live controls keep this listener, so insert rows into the live
  // container and update the live control rather than the build-time nodes.
  // The rows of this build are inserted only when no re-render moved the control.
  control.addEventListener("click", (event) => {
    const controlNode = event && event.currentTarget && event.currentTarget.nodeType === 1
      ? event.currentTarget
      : control;
    const container = controlNode.parentNode && controlNode.parentNode.nodeType === 1
      ? controlNode.parentNode
      : box;
    const next = Math.min(list.length, shown + stepSize);
    const before = controlNode.previousSibling;
    const firstNew = elementsBefore(container, controlNode);
    uiSet(ui, storageKey, next);
    if (controlNode.parentNode === container && controlNode.previousSibling === before) {
      for (const item of list.slice(shown, next)) {
        insertRendered(container, render(item), controlNode, true);
      }
      shown = next;
      if (shown >= list.length) {
        controlNode.remove();
      } else {
        label(controlNode);
      }
    }
    const keyboard = Boolean(event) && event.detail === 0;
    const row = container.children[firstNew];
    if (keyboard && row && row !== controlNode) {
      focusRevealedRow(row);
    }
  });
  label(control);
  box.appendChild(control);
  return box;
}

export function truncate(text, limit) {
  const value = typeof text === "string" ? text : "";
  const max = Number.isFinite(limit) ? Math.floor(limit) : 0;
  if (max <= 0) {
    return "";
  }
  if (value.length <= max) {
    return value;
  }
  return `${value.slice(0, max - 1).trimEnd()}…`;
}
