// Shared charts: daily line and column charts drawn at a fixed pixel height,
// the sparkline, comparison and ranking bars, the Data table twin, and the
// tooltip, keyboard readout, hidden live region and commit hook they share.
// Comparison bars, default ranking bars and tables come from /trend.js.

import {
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

/**
 * Shows the shared tooltip above the anchor point, kept inside the viewport.
 * value is the bold first line; label is one line or an array of lines below it.
 */
export function showTip(clientX, clientY, value, label) {
  const node = tip();
  const children = [h("strong", null, value)];
  for (const line of Array.isArray(label) ? label : [label]) {
    if (line !== null && line !== undefined && line !== "") {
      children.push(h("span", null, line));
    }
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
    accessible = t("Data table: {title} ({key})", { title: titleText, key: keyText });
  } else if (titleText !== "") {
    accessible = t("Data table: {title}", { title: titleText });
  } else if (keyText !== "") {
    accessible = t("Data table: {key}", { key: keyText });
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
  const attrs = { class: "spark", width, height };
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
  // The end dot stays outside the stretched inner svg so a narrowed box keeps it round.
  if (present.length > 1) {
    svg.appendChild(
      s(
        "svg",
        {
          viewBox: `0 0 ${width} ${height}`,
          width: "100%",
          height: "100%",
          preserveAspectRatio: "none",
          // An inner clip changes the line's antialiasing where the outer svg does not clip.
          overflow: "visible",
        },
        s("polyline", {
          class: "spark-line",
          points: present
            .map((point) => `${x(point.index).toFixed(1)},${y(point.value).toFixed(1)}`)
            .join(" "),
          "vector-effect": "non-scaling-stroke",
        }),
      ),
    );
  }
  const last = present[present.length - 1];
  svg.appendChild(
    s("circle", {
      class: "spark-end",
      cx: `${(Number(x(last.index).toFixed(1)) / width) * 100}%`,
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
    return t("{date}: {value}", { date, value: label });
  }
  return label || date || point.dataset.value || "";
}

// Daily chart points carry their anchor height in CSS pixels from the top of
// the chart SVG; bar rows anchor at their top edge.
function pointAnchor(point) {
  const rect = point.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  const anchorY = Number(point.dataset.anchorY);
  const svg = point.closest("svg.chart-svg");
  if (svg && point.dataset.anchorY !== undefined && Number.isFinite(anchorY)) {
    return { x, y: svg.getBoundingClientRect().top + anchorY };
  }
  return { x, y: rect.top };
}

function chartPoints(plot) {
  return Array.from(plot.querySelectorAll("[data-point]"));
}

function nearestPointIndex(plot, clientX) {
  const list = chartPoints(plot);
  let nearest = -1;
  let distance = Infinity;
  list.forEach((point, index) => {
    const anchor = pointAnchor(point);
    const delta = Math.abs(anchor.x - clientX);
    if (delta < distance) {
      distance = delta;
      nearest = index;
    }
  });
  return nearest;
}

function dailyPlotSvg(plotNode) {
  if (!plotNode || !plotNode.dataset) {
    return null;
  }
  const kind = plotNode.dataset.chartPlot;
  if (kind !== "line" && kind !== "columns") {
    return null;
  }
  return plotNode.querySelector("svg.chart-svg");
}

function tipLines(point) {
  const value = point.dataset.tipValue || "";
  if (value === "") {
    return { value: pointText(point), detail: [] };
  }
  const detail = point.dataset.tipDetail || "";
  return { value, detail: detail === "" ? [] : detail.split("\n") };
}

// Moves the cursor line, hover dot and highlighted bar of a daily chart to the
// active point, or hides them when point is null.
function markDailyPoint(plotNode, point) {
  const svg = dailyPlotSvg(plotNode);
  if (!svg) {
    return;
  }
  const index = point ? point.dataset.index : "";
  for (const bar of svg.querySelectorAll(".chart-bar")) {
    bar.classList.toggle("is-active", index !== "" && bar.dataset.index === index);
  }
  const cursor = svg.querySelector(".chart-cursor");
  const dot = svg.querySelector(".chart-dot");
  if (!point) {
    if (cursor) {
      cursor.setAttribute("visibility", "hidden");
    }
    if (dot) {
      dot.setAttribute("visibility", "hidden");
    }
    return;
  }
  const x = point.dataset.x || "0%";
  if (cursor) {
    cursor.setAttribute("x1", x);
    cursor.setAttribute("x2", x);
    cursor.setAttribute("visibility", "visible");
  }
  if (dot) {
    dot.setAttribute("cx", x);
    dot.setAttribute("cy", point.dataset.anchorY || "0");
    dot.setAttribute("visibility", "visible");
  }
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
    markDailyPoint(parts.plotNode, null);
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
    parts.readoutNode.textContent = pointText(point);
    markDailyPoint(parts.plotNode, point);
    const anchor = pointAnchor(point);
    const lines = tipLines(point);
    showTip(anchor.x, anchor.y, lines.value, lines.detail);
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
    const related = event.relatedTarget;
    const svg = dailyPlotSvg(parts.plotNode);
    if (svg && (!related || !svg.contains(related))) {
      clearActive(parts);
      return;
    }
    const point = pointFrom(event.target, parts.plotNode);
    if (!point) {
      return;
    }
    if (related && parts.plotNode.contains(related)) {
      return;
    }
    clearActive(parts);
  });

  root.addEventListener("pointermove", (event) => {
    const parts = liveParts(event.currentTarget);
    const svg = dailyPlotSvg(parts.plotNode);
    if (!svg) {
      return;
    }
    const box = svg.getBoundingClientRect();
    const inside =
      event.clientX >= box.left &&
      event.clientX <= box.right &&
      event.clientY >= box.top &&
      event.clientY <= box.bottom;
    if (!inside) {
      if (active >= 0) {
        clearActive(parts);
      }
      return;
    }
    const next = nearestPointIndex(parts.plotNode, event.clientX);
    if (next >= 0 && next !== active) {
      setActive(next, parts);
    }
  });

  root.addEventListener("pointerleave", (event) => {
    const parts = liveParts(event.currentTarget);
    if (dailyPlotSvg(parts.plotNode)) {
      clearActive(parts);
    }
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

function tipDetailText(value) {
  const lines = Array.isArray(value) ? value : [value];
  return lines
    .filter((line) => line !== null && line !== undefined && String(line).trim() !== "")
    .map((line) => String(line).trim())
    .join("\n");
}

// Sorts by date, drops points without a valid calendar date, keeps null as no
// record and clamps negative values to 0, without touching the caller's array.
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
    const tipValue = point.tipValue === null || point.tipValue === undefined
      ? ""
      : String(point.tipValue).trim();
    normalized.push({
      date: String(point.date),
      day,
      value,
      tooltip,
      tipValue,
      tipDetail: tipDetailText(point.tipDetail),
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

const FRAME = { height: 124, top: 16, bottom: 18 };

// The top tick is the data maximum rounded up to 1, 2, 2.5 or 5 times a power of ten.
function niceMax(value) {
  if (!(value > 0)) {
    return 1;
  }
  const power = 10 ** Math.floor(Math.log10(value));
  for (const step of [1, 2, 2.5, 5, 10]) {
    if (value <= step * power) {
      return step * power;
    }
  }
  return value;
}

// Draws one day per slot: vertical positions are CSS pixels and horizontal ones
// percentages, so strokes and text keep their size at any width. Days without
// a record have no mark and the line runs straight across them. When no day
// has a value, a non-empty options.overlay replaces the top tick.
function dailyGraphic(kind, points, format, options) {
  const { height, top, bottom } = FRAME;
  const plotHeight = height - top - bottom;
  const count = Math.max(points.length, 1);
  const visible = points.filter((point) => point.value !== null);
  const maxValue = visible.reduce((max, point) => Math.max(max, point.value), 0);
  const overlay = visible.length === 0 ? options.overlay : "";
  const max = niceMax(maxValue);
  const center = (index) => ((index + 0.5) / count) * 100;
  const rise = (value) => (value / max) * plotHeight;
  const percent = (value) => `${value.toFixed(3)}%`;

  const svg = s("svg", {
    class: `chart-svg chart-svg-${kind}`,
    width: "100%",
    height,
    role: "img",
    "aria-label": options.summary,
  });
  svg.appendChild(s("title", null, options.summary));
  svg.appendChild(s("line", { class: "chart-gridline", x1: "0", x2: "100%", y1: top + 0.5, y2: top + 0.5 }));
  if (overlay === "") {
    svg.appendChild(s("text", { class: "chart-tick chart-tick-max", x: "0", y: top - 5 }, format(max)));
  }
  if (points.length > 0) {
    svg.appendChild(s("text", { class: "chart-tick chart-tick-date", x: "0", y: height - 4 }, shortDate(points[0].date)));
    if (points.length > 1) {
      svg.appendChild(s("text", {
        class: "chart-tick chart-tick-date",
        x: "100%",
        y: height - 4,
        "text-anchor": "end",
      }, shortDate(points[points.length - 1].date)));
    }
  }

  const present = points
    .map((point, index) => ({ point, index }))
    .filter((entry) => entry.point.value !== null);
  if (kind === "columns") {
    // Bars sit in a clipped layer and run 4px past the baseline, so only the data end is rounded.
    const layer = s("svg", { class: "chart-bars-layer", x: "0", y: top, width: "100%", height: plotHeight, overflow: "hidden" });
    const barWidth = Math.min((100 / count) * 0.68, 6);
    for (const { point, index } of present) {
      if (point.value <= 0) {
        continue;
      }
      const barHeight = Math.max(2, rise(point.value));
      layer.appendChild(s("rect", {
        class: "chart-bar",
        "data-index": index,
        x: percent(center(index) - barWidth / 2),
        width: percent(barWidth),
        y: (plotHeight - barHeight).toFixed(1),
        height: (barHeight + 4).toFixed(1),
        rx: Math.min(3, barHeight).toFixed(1),
      }));
    }
    svg.appendChild(layer);
  } else {
    if (present.length > 1) {
      const layer = s("svg", {
        class: "chart-line-layer",
        x: "0",
        y: top,
        width: "100%",
        height: plotHeight,
        viewBox: `0 0 1000 ${plotHeight}`,
        preserveAspectRatio: "none",
        overflow: "visible",
      });
      const at = ({ point, index }) => `${(center(index) * 10).toFixed(1)},${(plotHeight - rise(point.value)).toFixed(1)}`;
      const path = present.map((entry, order) => `${order ? "L" : "M"}${at(entry)}`).join("");
      const first = (center(present[0].index) * 10).toFixed(1);
      const last = (center(present[present.length - 1].index) * 10).toFixed(1);
      layer.appendChild(s("path", { class: "chart-area", d: `${path}L${last},${plotHeight}L${first},${plotHeight}Z` }));
      layer.appendChild(s("path", { class: "chart-line", d: path, "vector-effect": "non-scaling-stroke" }));
      svg.appendChild(layer);
    }
    const end = present[present.length - 1];
    if (end) {
      svg.appendChild(s("circle", {
        class: "chart-end",
        cx: percent(center(end.index)),
        cy: (top + plotHeight - rise(end.point.value)).toFixed(1),
        r: 4,
      }));
    }
  }
  svg.appendChild(s("line", {
    class: "chart-axis chart-baseline",
    x1: "0",
    x2: "100%",
    y1: top + plotHeight + 0.5,
    y2: top + plotHeight + 0.5,
  }));
  if (overlay !== "") {
    svg.appendChild(s("text", {
      class: "chart-empty chart-empty-message",
      x: "50%",
      y: top + plotHeight / 2 + 4,
      "text-anchor": "middle",
    }, overlay));
  }
  if (kind === "line") {
    svg.appendChild(s("line", { class: "chart-cursor", x1: "0", x2: "0", y1: top, y2: top + plotHeight, visibility: "hidden" }));
    svg.appendChild(s("circle", { class: "chart-dot", cx: "0", cy: "0", r: 4, visibility: "hidden" }));
  }
  for (const { point, index } of present) {
    const label = format(point.value);
    svg.appendChild(s("rect", {
      class: "chart-hit",
      x: percent((index / count) * 100),
      y: top,
      width: percent(100 / count),
      height: plotHeight,
      tabindex: "-1",
      "data-point": "",
      "data-index": index,
      "data-date": point.date,
      "data-value": String(point.value),
      "data-label": label,
      "data-tooltip": point.tooltip || t("{date}: {value}", { date: point.date, value: label }),
      "data-tip-value": point.tipValue || label,
      "data-tip-detail": point.tipDetail || point.date,
      "data-x": percent(center(index)),
      "data-anchor-y": (top + plotHeight - rise(point.value)).toFixed(1),
    }));
  }
  return svg;
}

function dailyChart(kind, options) {
  const opts = options && typeof options === "object" ? options : {};
  const title = opts.title === null || opts.title === undefined ? "" : String(opts.title);
  const unit = opts.unit === null || opts.unit === undefined ? "" : String(opts.unit);
  const format = typeof opts.format === "function" ? opts.format : defaultFormat;
  const points = normalizeDailyPoints(opts.points);
  const overlay = opts.emptyText !== null && opts.emptyText !== undefined && String(opts.emptyText).trim() !== ""
    ? String(opts.emptyText)
    : "";
  const emptyText = overlay || t("No records");
  const visibleDays = points.filter((point) => point.value !== null).length;
  const summary = visibleDays === 0
    ? [title, emptyText].filter((part) => part !== "").join(t(" · "))
    : t("{title}, {unit}. {n} days. Use the arrow keys to read values.", { title, unit, n: visibleDays });
  const plotNode = dailyGraphic(kind, points, format, { summary, overlay });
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
      "aria-label": summary || caption,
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
              h("span", { class: "muted" }, " ", unit, t(" · "), shortDate(latest.date)),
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

// One line per item: label, a bar scaled to the largest item, the display
// value and the share.
function meterList(entries, emptyText) {
  const list = h("div", { class: "meter-list" });
  if (entries.length === 0) {
    list.appendChild(h("p", { class: "chart-empty" }, emptyText));
    return list;
  }
  const peak = Math.max(1, ...entries.map((item) => item.value));
  for (const item of entries) {
    const display = item.display || formatCompactCount(item.value);
    list.appendChild(
      h(
        "div",
        {
          class: "meter-row",
          tabindex: "-1",
          data: {
            point: true,
            key: item.key || null,
            label: item.label,
            value: String(item.value),
            tooltip: item.tooltip || t("{label}: {value}", { label: item.label, value: display }),
          },
        },
        h("span", { class: "meter-label" }, item.label),
        h("span", {
          class: "meter-bar",
          "aria-hidden": "true",
          vars: { "--fill": `${((item.value / peak) * 100).toFixed(1)}%` },
        }),
        h("span", { class: "meter-value" }, display),
        h("span", { class: "meter-share muted" }, item.share || "—"),
      ),
    );
  }
  return list;
}

/**
 * Ranks items by value, largest first, ties in input order. options.layout
 * "meter" draws one line per item; any other value keeps the /trend.js rows.
 */
export function rankingBars(items, options = {}) {
  const opts = options && typeof options === "object" ? options : {};
  const emptyText = opts.emptyText !== null && opts.emptyText !== undefined && String(opts.emptyText).trim() !== ""
    ? String(opts.emptyText)
    : t("No records");
  const entries = normalizeBarItems(items);
  entries.sort((a, b) => b.value - a.value || a.order - b.order);
  const list = opts.layout === "meter"
    ? meterList(entries, emptyText)
    : trendRankingBars(entries, { ...opts, emptyText });
  return barsChart("ranking", list, entries, opts);
}
