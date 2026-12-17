// trend.js draws a statistic's daily trend as an SVG element and provides its
// keyboard- and touch-accessible table.

const SVG_NS = "http://www.w3.org/2000/svg";
const VIEW_WIDTH = 320;
const VIEW_HEIGHT = 90;
const PAD_LEFT = 12;
const PAD_RIGHT = 12;
const PAD_TOP = 22;
const PAD_BOTTOM = 24;
const PLOT_WIDTH = VIEW_WIDTH - PAD_LEFT - PAD_RIGHT;
const PLOT_BOTTOM = VIEW_HEIGHT - PAD_BOTTOM;
const DAY_MS = 86400000;

/**
 * trend returns an SVG element for a daily series.
 * points is [{date: "YYYY-MM-DD", value: number}], label names the statistic,
 * and formatValue optionally turns a point value into its display text.
 * Dates are spaced evenly by calendar day, negative or non-finite values count as 0,
 * and only adjacent calendar days are joined by a line.
 */
export function trend(points, label, formatValue) {
  const list = prepare(points);
  const name = String(label ?? "").trim() || "Trend";
  const format = formatterOf(formatValue);
  const summary = summarize(list, name, format);
  const svg = el("svg", {
    class: list.length === 0 ? "trend trend-empty" : "trend",
    role: "img",
    "aria-label": summary,
    viewBox: `0 0 ${VIEW_WIDTH} ${VIEW_HEIGHT}`,
    width: VIEW_WIDTH,
    height: VIEW_HEIGHT,
    preserveAspectRatio: "xMidYMid meet",
  });
  svg.appendChild(el("title", {}, summary));

  if (list.length === 0) {
    svg.appendChild(el("text", {
      class: "trend-label trend-empty-message",
      x: round(VIEW_WIDTH / 2),
      y: round(VIEW_HEIGHT / 2 + 4),
      "text-anchor": "middle",
    }, "No data"));
    return svg;
  }

  const first = list[0];
  const last = list[list.length - 1];
  const span = last.day - first.day;
  const maxValue = list.reduce((max, point) => Math.max(max, point.value), 0);
  const xOf = (day) => span === 0
    ? PAD_LEFT + PLOT_WIDTH / 2
    : PAD_LEFT + ((day - first.day) / span) * PLOT_WIDTH;
  const yOf = (value) => maxValue <= 0
    ? PLOT_BOTTOM
    : PLOT_BOTTOM - (value / maxValue) * (PLOT_BOTTOM - PAD_TOP);

  svg.appendChild(el("line", {
    class: "trend-axis",
    x1: round(PAD_LEFT),
    y1: round(PLOT_BOTTOM),
    x2: round(VIEW_WIDTH - PAD_RIGHT),
    y2: round(PLOT_BOTTOM),
  }));
  svg.appendChild(el("text", {
    class: "trend-label trend-max-label",
    x: round(PAD_LEFT),
    y: round(PAD_TOP - 9),
    "text-anchor": "start",
  }, format(maxValue)));

  for (const run of runsOf(list)) {
    const pointsAttr = run
      .map((point) => `${round(xOf(point.day))},${round(yOf(point.value))}`)
      .join(" ");
    svg.appendChild(el("polyline", {
      class: "trend-line",
      points: pointsAttr,
    }));
  }

  for (const point of list) {
    const circle = el("circle", {
      class: "trend-point",
      cx: round(xOf(point.day)),
      cy: round(yOf(point.value)),
      r: 3,
      "data-date": point.date,
      "data-value": rawValue(point.value),
    });
    circle.appendChild(el("title", {}, `${point.date}: ${format(point.value)}`));
    svg.appendChild(circle);
  }

  const labelY = round(VIEW_HEIGHT - 6);
  if (first.date === last.date) {
    svg.appendChild(el("text", {
      class: "trend-label trend-date-label",
      x: round(xOf(first.day)),
      y: labelY,
      "text-anchor": "middle",
    }, first.date));
  } else {
    svg.appendChild(el("text", {
      class: "trend-label trend-date-label",
      x: round(PAD_LEFT),
      y: labelY,
      "text-anchor": "start",
    }, first.date));
    svg.appendChild(el("text", {
      class: "trend-label trend-date-label",
      x: round(VIEW_WIDTH - PAD_RIGHT),
      y: labelY,
      "text-anchor": "end",
    }, last.date));
  }
  return svg;
}

/**
 * trendDetails returns a collapsed details element listing every point's date
 * and formatted value, or null for an empty series. key, when non-empty, is
 * stored on details and its summary so the page can restore open state and focus.
 */
export function trendDetails(points, label, formatValue, key) {
  const list = prepare(points);
  if (list.length === 0) {
    return null;
  }
  const name = String(label ?? "").trim() || "Trend";
  const format = formatterOf(formatValue);
  const keyText = key === null || key === undefined ? "" : String(key).trim();
  const details = document.createElement("details");
  details.className = "trend-details";
  if (keyText !== "") {
    details.dataset.key = keyText;
  }
  const summary = document.createElement("summary");
  summary.textContent = "Date and value for each point";
  if (keyText !== "") {
    summary.dataset.focusKey = keyText;
  }
  details.appendChild(summary);

  const table = document.createElement("table");
  const caption = document.createElement("caption");
  caption.textContent = name;
  table.appendChild(caption);
  const head = document.createElement("thead");
  const headRow = document.createElement("tr");
  for (const title of ["Date", "Value"]) {
    const cell = document.createElement("th");
    cell.setAttribute("scope", "col");
    cell.textContent = title;
    headRow.appendChild(cell);
  }
  head.appendChild(headRow);
  table.appendChild(head);
  const body = document.createElement("tbody");
  for (const point of list) {
    const row = document.createElement("tr");
    const date = document.createElement("td");
    date.textContent = point.date;
    const value = document.createElement("td");
    value.textContent = format(point.value);
    row.append(date, value);
    body.appendChild(row);
  }
  table.appendChild(body);
  details.appendChild(table);
  return details;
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

function prepare(points) {
  const list = [];
  for (const point of Array.isArray(points) ? points : []) {
    const day = parseDay(point?.date);
    if (day === null) {
      continue;
    }
    const value = Number(point?.value);
    list.push({
      date: String(point.date),
      day,
      value: Number.isFinite(value) && value > 0 ? value : 0,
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

function summarize(list, name, format) {
  if (list.length === 0) {
    return `${name}: No data`;
  }
  const first = list[0];
  const last = list[list.length - 1];
  return `${name}: ${first.date} to ${last.date}, latest value ${format(last.value)}`;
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

function rawValue(value) {
  return String(value);
}

function round(value) {
  const rounded = Math.round(value * 100) / 100;
  return Object.is(rounded, -0) ? 0 : rounded;
}
