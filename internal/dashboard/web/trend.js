// trend.js draws chart primitives and accessible data tables as pure SVG/DOM.

const SVG_NS = "http://www.w3.org/2000/svg";
const VIEW_WIDTH = 320;
const VIEW_HEIGHT = 116;
const PAD_LEFT = 30;
const PAD_RIGHT = 12;
const PAD_TOP = 22;
const PAD_BOTTOM = 24;
const PLOT_WIDTH = VIEW_WIDTH - PAD_LEFT - PAD_RIGHT;
const PLOT_BOTTOM = VIEW_HEIGHT - PAD_BOTTOM;
const POINT_RADIUS = 4;
const MAX_BAR_WIDTH = 24;
const MIN_BAR_GAP = 2;
const BAR_RADIUS = 4;
const BAR_VIEW_WIDTH = 240;
const BAR_VIEW_HEIGHT = 12;
const DAY_MS = 86400000;

/**
 * trend returns an SVG element for a daily series.
 * points is [{date: "YYYY-MM-DD", value: number|null, tooltip?}], label names the
 * statistic, and formatValue optionally turns a point value into its display text.
 * A null value is a gap; dates are evenly spaced by calendar day.
 */
export function trend(points, label, formatValue, options) {
  const opts = optionsOf(options);
  const emptyText = textOption(opts.emptyText, "No data");
  const list = prepare(points);
  const visible = list.filter((point) => point.value !== null);
  const name = chartName(label, opts);
  const format = formatterOf(formatValue);
  const maxValue = visible.reduce((max, point) => Math.max(max, point.value), 0);
  const allZero = visible.length > 0 && maxValue <= 0;
  const summary = summarize(list, visible, name, format, emptyText, allZero);
  const svg = el("svg", {
    class: visible.length === 0 ? "trend trend-empty" : "trend",
    role: "img",
    "aria-label": summary,
    viewBox: `0 0 ${VIEW_WIDTH} ${VIEW_HEIGHT}`,
    width: VIEW_WIDTH,
    height: VIEW_HEIGHT,
    preserveAspectRatio: "xMidYMid meet",
  });
  svg.appendChild(el("title", {}, summary));
  appendBaseline(svg);

  if (visible.length === 0) {
    appendEmptyMessage(svg, emptyText, VIEW_HEIGHT / 2 + 4);
    return svg;
  }

  const first = list[0];
  const last = list[list.length - 1];
  const span = last.day - first.day;
  const xOf = (day) => span === 0
    ? PAD_LEFT + PLOT_WIDTH / 2
    : PAD_LEFT + ((day - first.day) / span) * PLOT_WIDTH;
  const yOf = (value) => maxValue <= 0
    ? PLOT_BOTTOM
    : PLOT_BOTTOM - (value / maxValue) * (PLOT_BOTTOM - PAD_TOP);

  svg.appendChild(el("text", {
    class: "trend-label trend-max-label",
    x: round(PAD_LEFT),
    y: round(PAD_TOP - 9),
    "text-anchor": "start",
  }, format(maxValue)));

  for (const run of runsOf(visible)) {
    const pointsAttr = run
      .map((point) => `${round(xOf(point.day))},${round(yOf(point.value))}`)
      .join(" ");
    svg.appendChild(el("polyline", {
      class: "trend-line",
      points: pointsAttr,
    }));
  }

  for (const point of visible) {
    const labelText = format(point.value);
    const tooltip = point.tooltip || `${point.date}: ${labelText}`;
    const circle = el("circle", {
      class: "trend-point chart-point",
      cx: round(xOf(point.day)),
      cy: round(yOf(point.value)),
      r: POINT_RADIUS,
      tabindex: -1,
      "data-point": "",
      "data-date": point.date,
      "data-value": rawValue(point.value),
      "data-label": labelText,
      "data-tooltip": tooltip,
    });
    circle.appendChild(el("title", {}, tooltip));
    svg.appendChild(circle);
  }

  if (allZero) {
    appendEmptyMessage(svg, emptyText, (PAD_TOP + PLOT_BOTTOM) / 2 + 4);
  }
  appendDateLabels(svg, first.date, last.date, xOf(first.day), xOf(last.day));
  return svg;
}

/**
 * trendDetails returns a collapsed Data table for a daily series, or null when
 * no point has a value. key is stored on details and its summary for restoration.
 */
export function trendDetails(points, label, formatValue, key) {
  const list = prepare(points).filter((point) => point.value !== null);
  if (list.length === 0) {
    return null;
  }
  const name = String(label ?? "").trim() || "Trend";
  const format = formatterOf(formatValue);
  return dataTable(
    ["Date", "Value"],
    list.map((point) => [point.date, format(point.value)]),
    name,
    key,
  );
}

/**
 * barChart returns an SVG element for a daily vertical bar series.
 * Values of null are gaps, zero or malformed values are zero bars, and
 * options.emptyText names the no-data or all-zero message.
 */
export function barChart(points, label, formatValue, options) {
  const opts = optionsOf(options);
  const emptyText = textOption(opts.emptyText, "No data");
  const list = prepare(points);
  const visible = list.filter((point) => point.value !== null);
  const name = chartName(label, opts);
  const format = formatterOf(formatValue);
  const maxValue = visible.reduce((max, point) => Math.max(max, point.value), 0);
  const allZero = visible.length === 0 || maxValue <= 0;
  const summary = summarize(list, visible, name, format, emptyText, allZero);
  const svg = el("svg", {
    class: allZero ? "bar-chart bar-empty" : "bar-chart",
    role: "img",
    "aria-label": summary,
    viewBox: `0 0 ${VIEW_WIDTH} ${VIEW_HEIGHT}`,
    width: VIEW_WIDTH,
    height: VIEW_HEIGHT,
    preserveAspectRatio: "xMidYMid meet",
  });
  svg.appendChild(el("title", {}, summary));
  appendBaseline(svg);

  if (visible.length === 0) {
    appendEmptyMessage(svg, emptyText, VIEW_HEIGHT / 2 + 4);
    return svg;
  }

  const first = list[0];
  const last = list[list.length - 1];
  const slotCount = last.day - first.day + 1;
  const slotWidth = PLOT_WIDTH / slotCount;
  const barWidth = Math.min(MAX_BAR_WIDTH, Math.max(1, slotWidth - MIN_BAR_GAP));
  const centerOf = (day) => PAD_LEFT + ((day - first.day + 0.5) / slotCount) * PLOT_WIDTH;
  const yOf = (value) => maxValue <= 0
    ? PLOT_BOTTOM
    : PLOT_BOTTOM - (value / maxValue) * (PLOT_BOTTOM - PAD_TOP);

  svg.appendChild(el("text", {
    class: "trend-label trend-max-label",
    x: round(PAD_LEFT),
    y: round(PAD_TOP - 9),
    "text-anchor": "start",
  }, format(maxValue)));

  for (const point of visible) {
    const center = centerOf(point.day);
    const x = center - barWidth / 2;
    const y = yOf(point.value);
    const height = PLOT_BOTTOM - y;
    const labelText = format(point.value);
    const tooltip = point.tooltip || `${point.date}: ${labelText}`;
    if (height > 0) {
      svg.appendChild(el("path", {
        class: "chart-bar",
        d: barPath(x, y, barWidth, height),
        "data-date": point.date,
        "data-value": rawValue(point.value),
      }));
    }
    const hit = el("rect", {
      class: "bar-hit chart-point",
      x: round(center - slotWidth / 2),
      y: PAD_TOP,
      width: round(slotWidth),
      height: PLOT_BOTTOM - PAD_TOP,
      tabindex: -1,
      "data-point": "",
      "data-date": point.date,
      "data-value": rawValue(point.value),
      "data-label": labelText,
      "data-tooltip": tooltip,
      "data-anchor-y": round(y),
    });
    hit.appendChild(el("title", {}, tooltip));
    svg.appendChild(hit);
  }

  if (allZero) {
    appendEmptyMessage(svg, emptyText, (PAD_TOP + PLOT_BOTTOM) / 2 + 4);
  }
  appendDateLabels(svg, first.date, last.date, centerOf(first.day), centerOf(last.day));
  return svg;
}

/**
 * comparisonBars returns HTML rows with small SVG bars for items
 * [{label, value, display?, meta?, exact?, share?, tooltip?, key?}].
 */
export function comparisonBars(items, options) {
  const opts = optionsOf(options);
  const emptyText = textOption(opts.emptyText, "No data");
  const entries = validBarItems(items);
  const container = document.createElement("div");
  container.className = "comparison-bars bar-list";
  if (entries.length === 0) {
    container.appendChild(emptyMessageNode(emptyText));
    return container;
  }
  const maxValue = entries.reduce((max, item) => Math.max(max, item.value), 0);
  for (const item of entries) {
    const display = item.display || formatNumber(item.value);
    const tooltip = item.tooltip || barTooltip(item, display);
    const row = barRow(item, display, tooltip);
    if (item.meta) {
      row.details.appendChild(spanNode("bar-meta", item.meta));
    }
    if (item.exact) {
      row.details.appendChild(spanNode("bar-exact", `Exact: ${item.exact}`));
    }
    if (item.share) {
      row.details.appendChild(spanNode("bar-share", item.share));
    }
    const ratio = maxValue > 0 ? item.value / maxValue : 0;
    row.track.appendChild(barGraphic(ratio));
    container.appendChild(row.node);
  }
  return container;
}

/**
 * rankingBars returns HTML rows with proportion SVG bars sorted by value
 * descending, keeping input order on ties.
 */
export function rankingBars(items, options) {
  const opts = optionsOf(options);
  const emptyText = textOption(opts.emptyText, "No data");
  const entries = validBarItems(items);
  entries.sort((a, b) => b.value - a.value || a.order - b.order);
  const container = document.createElement("div");
  container.className = "ranking-bars bar-list";
  if (entries.length === 0) {
    container.appendChild(emptyMessageNode(emptyText));
    return container;
  }
  const total = entries.reduce((sum, item) => sum + item.value, 0);
  for (const item of entries) {
    const display = item.display || formatCompactCount(item.value);
    const exact = item.exact || formatExactCount(item.value);
    const share = total > 0 ? (item.share || formatShare(item.value, total)) : "";
    const tooltip = item.tooltip || rankingTooltip(item, display, exact, share);
    const row = barRow(item, display, tooltip, exact, share);
    row.details.appendChild(spanNode("bar-exact", `Exact: ${exact}`));
    if (share !== "") {
      row.details.appendChild(spanNode("bar-share", share));
      row.track.appendChild(barGraphic(item.value / total));
    } else {
      row.track.remove();
    }
    container.appendChild(row.node);
  }
  return container;
}

/**
 * dataTable returns a collapsed Data table details element with a horizontally
 * scrollable table, caption, column headers and exact cell values.
 */
export function dataTable(columns, rows, caption, key) {
  const keyText = key === null || key === undefined ? "" : String(key).trim();
  const cols = (Array.isArray(columns) ? columns : []).map((column, index) => {
    if (column !== null && typeof column === "object" && !Array.isArray(column)) {
      const label = textOf(column.label ?? column.title ?? column.key);
      return { label: label === "" ? `Column ${index + 1}` : label, key: textOf(column.key) };
    }
    const label = textOf(column);
    return { label: label === "" ? `Column ${index + 1}` : label, key: "" };
  });
  const details = document.createElement("details");
  details.className = "trend-details";
  if (keyText !== "") {
    details.dataset.key = keyText;
  }
  const summary = document.createElement("summary");
  summary.textContent = "Data table";
  if (keyText !== "") {
    summary.dataset.focusKey = keyText;
  }
  details.appendChild(summary);

  const scroller = document.createElement("div");
  scroller.className = "table-scroll";
  const table = document.createElement("table");
  const captionNode = document.createElement("caption");
  captionNode.textContent = textOf(caption) || "Data table";
  table.appendChild(captionNode);
  const head = document.createElement("thead");
  const headRow = document.createElement("tr");
  for (const col of cols) {
    const cell = document.createElement("th");
    cell.setAttribute("scope", "col");
    cell.textContent = col.label;
    headRow.appendChild(cell);
  }
  head.appendChild(headRow);
  table.appendChild(head);
  const body = document.createElement("tbody");
  for (const row of Array.isArray(rows) ? rows : []) {
    const tr = document.createElement("tr");
    const cells = Array.isArray(row)
      ? cols.map((_, index) => row[index])
      : cols.map((col) => (row !== null && typeof row === "object" ? row[col.key] : undefined));
    for (const value of cells) {
      const td = document.createElement("td");
      td.textContent = cellText(value);
      tr.appendChild(td);
    }
    body.appendChild(tr);
  }
  table.appendChild(body);
  scroller.appendChild(table);
  details.appendChild(scroller);
  return details;
}

/** formatCompactCount formats non-negative counts with K/M/B units and one decimal place. */
export function formatCompactCount(value) {
  const count = countOf(value);
  if (count < 1000) {
    return String(count);
  }
  const units = [
    { size: 1000000000, suffix: "B" },
    { size: 1000000, suffix: "M" },
    { size: 1000, suffix: "K" },
  ];
  const unit = units.find((entry) => count >= entry.size);
  const rounded = Math.round((count / unit.size) * 10) / 10;
  const text = Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1);
  return `${text}${unit.suffix}`;
}

/** formatExactCount formats non-negative counts with en-US thousands separators. */
export function formatExactCount(value) {
  const count = countOf(value);
  return String(count).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

/** formatShare returns value as a one-decimal percentage of total, or 0.0% when total is zero. */
export function formatShare(value, total) {
  const amount = Number(value);
  const whole = Number(total);
  if (!Number.isFinite(amount) || !Number.isFinite(whole) || amount <= 0 || whole <= 0) {
    return "0.0%";
  }
  const ratio = Math.min(1, amount / whole);
  const percent = Math.round(ratio * 1000) / 10;
  return `${percent.toFixed(1)}%`;
}

function el(name, attrs, text) {
  const node = document.createElementNS(SVG_NS, name);
  for (const [key, value] of Object.entries(attrs)) {
    node.setAttribute(key, String(value));
  }
  if (text !== undefined) {
    node.textContent = text;
  }
  return node;
}

function appendBaseline(svg) {
  svg.appendChild(el("line", {
    class: "trend-axis chart-baseline",
    x1: round(PAD_LEFT),
    y1: round(PLOT_BOTTOM),
    x2: round(VIEW_WIDTH - PAD_RIGHT),
    y2: round(PLOT_BOTTOM),
  }));
  svg.appendChild(el("text", {
    class: "trend-label trend-zero-label",
    x: round(PAD_LEFT - 8),
    y: round(PLOT_BOTTOM + 4),
    "text-anchor": "end",
  }, "0"));
}

function appendEmptyMessage(svg, text, y) {
  svg.appendChild(el("text", {
    class: "trend-label trend-empty-message chart-empty",
    x: round(VIEW_WIDTH / 2),
    y: round(y),
    "text-anchor": "middle",
  }, text));
}

function appendDateLabels(svg, firstDate, lastDate, firstX, lastX) {
  const labelY = round(VIEW_HEIGHT - 6);
  if (firstDate === lastDate) {
    svg.appendChild(el("text", {
      class: "trend-label trend-date-label",
      x: round(firstX),
      y: labelY,
      "text-anchor": "middle",
    }, firstDate));
    return;
  }
  svg.appendChild(el("text", {
    class: "trend-label trend-date-label",
    x: round(firstX),
    y: labelY,
    "text-anchor": "start",
  }, firstDate));
  svg.appendChild(el("text", {
    class: "trend-label trend-date-label",
    x: round(lastX),
    y: labelY,
    "text-anchor": "end",
  }, lastDate));
}

function barPath(x, y, width, height) {
  const r = Math.min(BAR_RADIUS, width / 2, height);
  const left = round(x);
  const right = round(x + width);
  const top = round(y);
  const bottom = round(PLOT_BOTTOM);
  const corner = round(r);
  return `M ${left} ${bottom} L ${left} ${round(y + r)} ` +
    `Q ${left} ${top} ${round(x + r)} ${top} ` +
    `L ${round(x + width - r)} ${top} ` +
    `Q ${right} ${top} ${right} ${round(y + r)} ` +
    `L ${right} ${bottom} Z`;
}

function barGraphic(ratio) {
  const clamped = Math.max(0, Math.min(1, Number.isFinite(ratio) ? ratio : 0));
  const svg = el("svg", {
    class: "bar-graphic",
    viewBox: `0 0 ${BAR_VIEW_WIDTH} ${BAR_VIEW_HEIGHT}`,
    width: "100%",
    height: BAR_VIEW_HEIGHT,
    preserveAspectRatio: "none",
    "aria-hidden": "true",
    focusable: "false",
  });
  svg.appendChild(el("rect", {
    class: "chart-bar",
    x: 0,
    y: 0,
    width: round(clamped * BAR_VIEW_WIDTH),
    height: BAR_VIEW_HEIGHT,
    rx: BAR_RADIUS,
  }));
  return svg;
}

function barRow(item, display, tooltip, exact, share) {
  const node = document.createElement("div");
  node.className = "bar-row chart-row";
  node.tabIndex = -1;
  node.dataset.point = "";
  node.dataset.tooltipAnchor = "row";
  if (item.key !== "") {
    node.dataset.key = item.key;
  }
  node.dataset.label = item.label;
  node.dataset.value = rawValue(item.value);
  node.dataset.tooltip = tooltip;
  if (exact !== undefined) {
    node.dataset.exact = exact;
  }
  if (share !== undefined) {
    node.dataset.share = share;
  }
  const label = spanNode("bar-label", item.label);
  const value = spanNode("bar-value", display);
  const details = document.createElement("span");
  details.className = "bar-details";
  const track = document.createElement("span");
  track.className = "bar-track";
  node.append(label, value, details, track);
  return { node, details, track };
}

function spanNode(className, text) {
  const node = document.createElement("span");
  node.className = className;
  node.textContent = text;
  return node;
}

function emptyMessageNode(text) {
  const node = document.createElement("p");
  node.className = "chart-empty";
  node.textContent = text;
  return node;
}

function validBarItems(items) {
  const list = [];
  const source = Array.isArray(items) ? items : [];
  source.forEach((item, index) => {
    if (item === null || typeof item !== "object" || Array.isArray(item)) {
      return;
    }
    const label = textOf(item.label).trim();
    if (label === "") {
      return;
    }
    list.push({
      order: index,
      key: textOf(item.key),
      label,
      value: countOf(item.value),
      display: textOf(item.display).trim(),
      meta: textOf(item.meta).trim(),
      exact: textOf(item.exact).trim(),
      share: textOf(item.share).trim(),
      tooltip: textOf(item.tooltip).trim(),
    });
  });
  return list;
}

function barTooltip(item, display) {
  let text = `${item.label}: ${display}`;
  if (item.meta !== "") {
    text += ` (${item.meta})`;
  }
  if (item.exact !== "") {
    text += `, Exact: ${item.exact}`;
  }
  if (item.share !== "") {
    text += `, ${item.share}`;
  }
  return text;
}

function rankingTooltip(item, display, exact, share) {
  let text = `${item.label}: ${display} (Exact: ${exact}`;
  if (share !== "") {
    text += `, ${share}`;
  }
  return `${text})`;
}

function chartName(label, opts) {
  const name = String(label ?? "").trim() || "Trend";
  const unit = textOption(opts.unit, "");
  return unit === "" ? name : `${name} (${unit})`;
}

function optionsOf(options) {
  return options !== null && typeof options === "object" && !Array.isArray(options) ? options : {};
}

function textOption(value, fallback) {
  if (value === null || value === undefined) {
    return fallback;
  }
  const text = String(value).trim();
  return text === "" ? fallback : text;
}

function textOf(value) {
  if (value === null || value === undefined) {
    return "";
  }
  return String(value);
}

function prepare(points) {
  const list = [];
  for (const point of Array.isArray(points) ? points : []) {
    const day = parseDay(point?.date);
    if (day === null) {
      continue;
    }
    const raw = point?.value;
    let value = null;
    if (raw !== null && raw !== undefined) {
      const number = Number(raw);
      value = Number.isFinite(number) && number > 0 ? number : 0;
    }
    const tooltip = point?.tooltip === null || point?.tooltip === undefined
      ? ""
      : String(point.tooltip).trim();
    list.push({
      date: String(point.date),
      day,
      value,
      tooltip,
    });
  }
  list.sort((a, b) => a.day - b.day);
  return list;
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
  return Math.round(time / DAY_MS);
}

function runsOf(list) {
  const runs = [];
  let run = [list[0]];
  for (let i = 1; i < list.length; i++) {
    if (list[i].day - list[i - 1].day === 1) {
      run.push(list[i]);
    } else {
      if (run.length > 1) {
        runs.push(run);
      }
      run = [list[i]];
    }
  }
  if (run.length > 1) {
    runs.push(run);
  }
  return runs;
}

function summarize(list, visible, name, format, emptyText, emptyState) {
  if (visible.length === 0) {
    return `${name}: ${emptyText}`;
  }
  const first = list[0];
  const last = list[list.length - 1];
  const latest = visible[visible.length - 1];
  const latestText = `latest value ${format(latest.value)}`;
  if (emptyState) {
    return `${name}: ${first.date} to ${last.date}, ${latestText}, ${emptyText}`;
  }
  return `${name}: ${first.date} to ${last.date}, ${latestText}`;
}

function formatterOf(formatValue) {
  return typeof formatValue === "function" ? formatValue : formatNumber;
}

function formatNumber(value) {
  if (Number.isInteger(value)) {
    return String(value);
  }
  return String(Number(value.toFixed(2)));
}

function countOf(value) {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) {
    return 0;
  }
  return Math.round(number);
}

function cellText(value) {
  if (typeof value === "number") {
    return formatExactCount(value);
  }
  return textOf(value);
}

function rawValue(value) {
  return String(value);
}

function round(value) {
  const rounded = Math.round(value * 100) / 100;
  return Object.is(rounded, -0) ? 0 : rounded;
}
