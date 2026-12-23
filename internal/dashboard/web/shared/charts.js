// Chart adapter over /trend.js: adds the shared tooltip, keyboard readout,
// hidden live region, commit hook and the sparkline trend.js does not have.
// Geometry and scales stay in trend.js.

import {
  trend,
  barChart,
  comparisonBars as trendComparisonBars,
  rankingBars as trendRankingBars,
  dataTable as trendDataTable,
  formatCompactCount,
  formatExactCount,
  formatShare,
} from "/trend.js";
import { t } from "./i18n.js";
import { h, s } from "./ui.js";

export { formatCompactCount, formatExactCount, formatShare };

let tipNode = null;

function tip() {
  if (!tipNode) {
    tipNode = h("div", { class: "tip", role: "tooltip", hidden: true });
    document.body.appendChild(tipNode);
  }
  return tipNode;
}

export function showTip(clientX, clientY, value, label) {
  const node = tip();
  const children = [h("strong", null, value)];
  if (label !== null && label !== undefined && label !== "") {
    children.push(h("span", null, label));
  }
  node.replaceChildren(...children);
  node.hidden = false;
  const box = node.getBoundingClientRect();
  const margin = 8;
  const maxLeft = Math.max(margin, window.innerWidth - box.width - margin);
  const left = Math.min(Math.max(margin, clientX - box.width / 2), maxLeft);
  const above = clientY - box.height - 12;
  const top = above < margin ? clientY + 16 : above;
  node.style.setProperty("--tip-x", `${Math.round(left)}px`);
  node.style.setProperty("--tip-y", `${Math.round(top)}px`);
}

export function hideTip() {
  if (!tipNode) {
    return;
  }
  tipNode.hidden = true;
  tipNode.replaceChildren();
}

let commitHookInstalled = false;

function installCommitHook() {
  if (commitHookInstalled || typeof document === "undefined") {
    return;
  }
  commitHookInstalled = true;
  const onCommit = () => hideTip();
  document.addEventListener("devflow:render-commit", onCommit, true);
  if (typeof window !== "undefined") {
    window.addEventListener("devflow:render-commit", onCommit, true);
  }
}

installCommitHook();

export function dataTable(columns, rows, caption, key) {
  const base = t("Data table");
  const captionText = typeof caption === "string" && caption.trim() !== "" ? caption : base;
  const keyText = key === null || key === undefined ? "" : String(key).trim();
  const titleText = captionText.trim() !== base ? captionText.trim() : "";
  let accessible = base;
  if (titleText !== "" && keyText !== "") {
    accessible = `${base}: ${titleText} (${keyText})`;
  } else if (titleText !== "") {
    accessible = `${base}: ${titleText}`;
  } else if (keyText !== "") {
    accessible = `${base}: ${keyText}`;
  }
  const details = trendDataTable(columns, rows, captionText, key);
  const summary = details.querySelector("summary");
  if (summary) {
    summary.textContent = base;
    summary.setAttribute("aria-label", accessible);
  }
  return details;
}

function defaultFormat(value) {
  if (value === null || value === undefined) {
    return "—";
  }
  if (value === "") {
    return "—";
  }
  const number = Number(value);
  if (!Number.isFinite(number)) {
    return String(value);
  }
  if (Number.isInteger(number)) {
    return String(number);
  }
  return String(Number(number.toFixed(2)));
}

export function sparkline(values, label) {
  const width = 88;
  const height = 22;
  const list = Array.isArray(values) ? values : [];
  const present = list
    .map((value, index) => ({ value, index }))
    .filter((point) => typeof point.value === "number" && Number.isFinite(point.value));
  const labelText =
    label === null || label === undefined ? "" : String(label).trim();
  const attrs = {
    class: "spark",
    viewBox: `0 0 ${width} ${height}`,
    width,
    height,
  };
  if (labelText !== "") {
    attrs.role = "img";
    attrs["aria-label"] = labelText;
  } else {
    attrs["aria-hidden"] = "true";
  }
  const svg = s("svg", attrs);
  if (!present.length) {
    return svg;
  }
  const max = Math.max(...present.map((point) => point.value), 1);
  const span = Math.max(list.length - 1, 1);
  const x = (index) => 4 + (index / span) * (width - 8);
  const y = (value) => height - 4 - (value / max) * (height - 8);
  if (present.length > 1) {
    svg.appendChild(
      s("polyline", {
        class: "spark-line",
        points: present
          .map((point) => `${x(point.index).toFixed(1)},${y(point.value).toFixed(1)}`)
          .join(" "),
      }),
    );
  }
  const last = present[present.length - 1];
  svg.appendChild(
    s("circle", {
      class: "spark-end",
      cx: x(last.index).toFixed(1),
      cy: y(last.value).toFixed(1),
      r: 2.5,
    }),
  );
  return svg;
}

const CHART_KEYS = new Set(["ArrowLeft", "ArrowRight", "Home", "End", "Escape"]);

function pointText(point) {
  const tooltip = point.dataset.tooltip || "";
  if (tooltip !== "") {
    return tooltip;
  }
  const date = point.dataset.date || "";
  const label = point.dataset.label || "";
  if (date !== "" && label !== "") {
    return `${date}: ${label}`;
  }
  return label || date || point.dataset.value || "";
}

function pointAnchor(point) {
  const rect = point.getBoundingClientRect();
  const centerX = rect.left + rect.width / 2;
  let top = rect.top;
  const svg = point.closest("svg");
  const anchorY = Number(point.dataset.anchorY);
  if (svg && point.dataset.anchorY !== undefined && Number.isFinite(anchorY)) {
    const svgRect = svg.getBoundingClientRect();
    const viewBox = svg.viewBox && svg.viewBox.baseVal;
    if (svgRect.width > 0 && svgRect.height > 0 && viewBox && viewBox.width > 0 && viewBox.height > 0) {
      const scale = Math.min(svgRect.width / viewBox.width, svgRect.height / viewBox.height);
      const offsetY = (svgRect.height - viewBox.height * scale) / 2;
      top = svgRect.top + offsetY + (anchorY - viewBox.y) * scale;
    }
  }
  return { x: centerX, y: top };
}

function chartPoints(plot) {
  return Array.from(plot.querySelectorAll("[data-point]"));
}

function attachChartInteraction(root, plot, readout) {
  let active = -1;

  // The renderer migrates listeners to reused live nodes, so every event
  // resolves the live plot and readout from its current target instead of the
  // detached nodes created during build.
  const liveParts = (node) => {
    const rootNode = node && node.nodeType === 1 ? node : root;
    let plotNode = plot;
    if (rootNode.classList && rootNode.classList.contains("chart-plot")) {
      plotNode = rootNode;
    } else if (rootNode.querySelector) {
      plotNode = rootNode.querySelector(".chart-plot") || plot;
    }
    const readoutNode = (plotNode.querySelector && plotNode.querySelector(".chart-readout")) || readout;
    return { rootNode, plotNode, readoutNode };
  };

  const pointFrom = (target, plotNode) => {
    if (!target || typeof target.closest !== "function") {
      return null;
    }
    const point = target.closest("[data-point]");
    if (!point || !plotNode.contains(point)) {
      return null;
    }
    return point;
  };

  const clearActive = (parts) => {
    for (const point of chartPoints(parts.plotNode)) {
      point.classList.remove("is-active");
      point.removeAttribute("data-active");
    }
    active = -1;
    parts.readoutNode.textContent = "";
    hideTip();
  };

  const setActive = (index, parts) => {
    const list = chartPoints(parts.plotNode);
    if (index < 0 || index >= list.length) {
      clearActive(parts);
      return;
    }
    list.forEach((point, current) => {
      if (current === index) {
        point.classList.add("is-active");
        point.dataset.active = "true";
      } else {
        point.classList.remove("is-active");
        point.removeAttribute("data-active");
      }
    });
    active = index;
    const point = list[index];
    const text = pointText(point);
    parts.readoutNode.textContent = text;
    const anchor = pointAnchor(point);
    showTip(anchor.x, anchor.y, text, "");
  };

  root.addEventListener("keydown", (event) => {
    if (!CHART_KEYS.has(event.key)) {
      return;
    }
    const parts = liveParts(event.currentTarget);
    if (event.target !== parts.rootNode && !parts.plotNode.contains(event.target)) {
      return;
    }
    event.preventDefault();
    if (event.key === "Escape") {
      clearActive(parts);
      return;
    }
    const list = chartPoints(parts.plotNode);
    if (!list.length) {
      return;
    }
    let next;
    if (event.key === "Home") {
      next = 0;
    } else if (event.key === "End") {
      next = list.length - 1;
    } else if (event.key === "ArrowRight") {
      next = active < 0 ? 0 : Math.min(list.length - 1, active + 1);
    } else {
      next = active < 0 ? list.length - 1 : Math.max(0, active - 1);
    }
    setActive(next, parts);
  });

  root.addEventListener("pointerover", (event) => {
    const parts = liveParts(event.currentTarget);
    const point = pointFrom(event.target, parts.plotNode);
    if (point) {
      setActive(chartPoints(parts.plotNode).indexOf(point), parts);
    }
  });

  root.addEventListener("pointerout", (event) => {
    const parts = liveParts(event.currentTarget);
    const point = pointFrom(event.target, parts.plotNode);
    if (!point) {
      return;
    }
    const related = event.relatedTarget;
    if (related && parts.plotNode.contains(related)) {
      return;
    }
    clearActive(parts);
  });

  root.addEventListener("focusin", (event) => {
    const parts = liveParts(event.currentTarget);
    const point = pointFrom(event.target, parts.plotNode);
    if (point) {
      setActive(chartPoints(parts.plotNode).indexOf(point), parts);
      return;
    }
    if ((event.target === parts.rootNode || event.target === parts.plotNode) && active >= 0) {
      setActive(active, parts);
    }
  });

  root.addEventListener("focusout", (event) => {
    if (active < 0) {
      return;
    }
    const parts = liveParts(event.currentTarget);
    const related = event.relatedTarget;
    if (related && parts.plotNode.contains(related)) {
      return;
    }
    clearActive(parts);
  });
}

function parseDay(date) {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(date));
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
  return Math.round(time / 86400000);
}

// Mirrors trend.js prepare() so chart, latest value and table share one order,
// filter and value coercion without touching the caller's array.
function normalizeDailyPoints(points) {
  const list = Array.isArray(points) ? points : [];
  const normalized = [];
  for (const point of list) {
    if (point === null || typeof point !== "object" || Array.isArray(point)) {
      continue;
    }
    const day = parseDay(point.date);
    if (day === null) {
      continue;
    }
    const raw = point.value;
    let value = null;
    if (raw !== null && raw !== undefined) {
      const number = Number(raw);
      value = Number.isFinite(number) && number > 0 ? number : 0;
    }
    const tooltip = point.tooltip === null || point.tooltip === undefined
      ? ""
      : String(point.tooltip).trim();
    normalized.push({
      date: String(point.date),
      day,
      value,
      tooltip,
    });
  }
  normalized.sort((a, b) => a.day - b.day);
  return normalized;
}

function shortDate(label) {
  const text = String(label);
  return /^\d{4}-\d{2}-\d{2}$/.test(text) ? text.slice(5) : text;
}

function dailyOptions(first, rest) {
  if (Array.isArray(first)) {
    const extra = rest[2] && typeof rest[2] === "object" ? rest[2] : {};
    return {
      ...extra,
      title: rest[0] !== undefined ? rest[0] : extra.title,
      points: first,
      format: rest[1] !== undefined ? rest[1] : extra.format,
    };
  }
  return first && typeof first === "object" ? first : {};
}

function dailyChart(kind, options) {
  const opts = options && typeof options === "object" ? options : {};
  const title = opts.title === null || opts.title === undefined ? "" : String(opts.title);
  const unit = opts.unit === null || opts.unit === undefined ? "" : String(opts.unit);
  const format = typeof opts.format === "function" ? opts.format : defaultFormat;
  const points = normalizeDailyPoints(opts.points);
  const emptyText = opts.emptyText !== null && opts.emptyText !== undefined && String(opts.emptyText).trim() !== ""
    ? String(opts.emptyText)
    : t("No records");
  const trendOptions = { unit, emptyText };
  const plotNode = kind === "line"
    ? trend(points, title, format, trendOptions)
    : barChart(points, title, format, trendOptions);
  const key = typeof opts.key === "string" && opts.key.trim() !== "" ? opts.key.trim() : "";
  const caption = title !== "" ? title : t("Data table");
  const columns = [t("Date"), unit !== "" ? unit : caption];
  const rows = points.map((point) => [
    point.date,
    point.value === null || point.value === undefined ? "—" : format(point.value),
  ]);
  let latest = null;
  for (let index = points.length - 1; index >= 0; index -= 1) {
    const point = points[index];
    if (point.value !== null && point.value !== undefined) {
      latest = point;
      break;
    }
  }
  const focusKey = opts.focusKey || (key !== "" ? `${key}:plot` : `chart:${kind}:plot`);
  const plot = h(
    "div",
    {
      class: "chart-plot",
      tabindex: "0",
      role: "group",
      "aria-label": plotNode.getAttribute("aria-label") || title || caption,
      "data-focus-key": focusKey,
      data: { chartPlot: kind },
    },
    plotNode,
  );
  const readout = h("div", {
    class: "chart-readout",
    role: "status",
    "aria-live": "polite",
    "aria-atomic": "true",
  });
  plot.appendChild(readout);
  const figure = h(
    "figure",
    { class: "chart", data: { chart: kind } },
    h(
      "figcaption",
      null,
      h("span", { class: "chart-title" }, title),
      h(
        "span",
        { class: "chart-latest" },
        latest
          ? [
              h("strong", null, format(latest.value)),
              h("span", { class: "muted" }, " ", unit, " · ", shortDate(latest.date)),
            ]
          : h("span", { class: "muted" }, t("No records")),
      ),
    ),
    plot,
    dataTable(columns, rows, caption, key),
  );
  attachChartInteraction(figure, plot, readout);
  return figure;
}

export function dailyLine(options, ...rest) {
  return dailyChart("line", dailyOptions(options, rest));
}

export function dailyColumns(options, ...rest) {
  return dailyChart("columns", dailyOptions(options, rest));
}

function barsChart(kind, list, items, options) {
  const opts = options && typeof options === "object" ? options : {};
  const title = opts.title === null || opts.title === undefined ? "" : String(opts.title);
  const unit = opts.unit === null || opts.unit === undefined ? "" : String(opts.unit);
  const key = typeof opts.key === "string" && opts.key.trim() !== "" ? opts.key.trim() : "";
  const caption = typeof opts.caption === "string" && opts.caption.trim() !== "" ? opts.caption : title || t("Data table");
  const focusKey = opts.focusKey || (key !== "" ? `${key}:plot` : `chart:${kind}:plot`);
  const plot = h(
    "div",
    {
      class: "chart-plot chart-bars",
      tabindex: "0",
      role: "group",
      "aria-label": opts.ariaLabel || title || opts.label || caption,
      "data-focus-key": focusKey,
      data: { chartPlot: kind },
    },
    list,
  );
  const readout = h("div", {
    class: "chart-readout",
    role: "status",
    "aria-live": "polite",
    "aria-atomic": "true",
  });
  plot.appendChild(readout);
  const source = Array.isArray(items) ? items : [];
  const columns = Array.isArray(opts.columns)
    ? opts.columns
    : [t("Item"), unit !== "" ? unit : t("Share")];
  const rows = Array.isArray(opts.rows)
    ? opts.rows
    : source.map((item) => [
        item.label,
        String(
          item.display || item.exact ||
            (kind === "ranking" ? formatCompactCount(item.value) : formatExactCount(item.value)),
        ),
      ]);
  const children = [];
  if (title !== "") {
    children.push(
      h(
        "figcaption",
        null,
        h("span", { class: "chart-title" }, title),
        unit !== "" ? h("span", { class: "chart-latest muted" }, unit) : null,
      ),
    );
  }
  children.push(plot);
  if (opts.table !== false) {
    children.push(dataTable(columns, rows, caption, key));
  }
  const figure = h("figure", { class: "chart chart-bars", data: { chart: kind } }, children);
  attachChartInteraction(figure, plot, readout);
  return figure;
}

function barText(value) {
  return value === null || value === undefined ? "" : String(value);
}

function barCount(value) {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) {
    return 0;
  }
  return Math.round(number);
}

// Mirrors trend.js validBarItems() so table rows and rendered bars are
// filtered, trimmed and rounded from the same entries.
function normalizeBarItems(items) {
  const source = Array.isArray(items) ? items : [];
  const normalized = [];
  source.forEach((item, index) => {
    if (item === null || typeof item !== "object" || Array.isArray(item)) {
      return;
    }
    const label = barText(item.label).trim();
    if (label === "") {
      return;
    }
    normalized.push({
      order: index,
      key: barText(item.key).trim(),
      label,
      value: barCount(item.value),
      display: barText(item.display).trim(),
      meta: barText(item.meta).trim(),
      exact: barText(item.exact).trim(),
      share: barText(item.share).trim(),
      tooltip: barText(item.tooltip).trim(),
    });
  });
  return normalized;
}

export function comparisonBars(items, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const emptyText = opts.emptyText !== null && opts.emptyText !== undefined && String(opts.emptyText).trim() !== ""
    ? String(opts.emptyText)
    : t("No records");
  const entries = normalizeBarItems(items);
  const list = trendComparisonBars(entries, { ...opts, emptyText });
  return barsChart("comparison", list, entries, opts);
}

export function rankingBars(items, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const emptyText = opts.emptyText !== null && opts.emptyText !== undefined && String(opts.emptyText).trim() !== ""
    ? String(opts.emptyText)
    : t("No records");
  const entries = normalizeBarItems(items);
  entries.sort((a, b) => b.value - a.value || a.order - b.order);
  const list = trendRankingBars(entries, { ...opts, emptyText });
  return barsChart("ranking", list, entries, opts);
}
