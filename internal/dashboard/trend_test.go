package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type trendPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

type trendCircle struct {
	CX        string `json:"cx"`
	CY        string `json:"cy"`
	R         string `json:"r"`
	Date      string `json:"date"`
	Value     string `json:"value"`
	Title     string `json:"title"`
	ClassName string `json:"className"`
}

type trendCoord struct {
	Tag   string `json:"tag"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type trendPaintAttr struct {
	Tag   string `json:"tag"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type trendInspect struct {
	Tag        string           `json:"tag"`
	NS         string           `json:"ns"`
	ClassName  string           `json:"className"`
	AriaLabel  string           `json:"ariaLabel"`
	Title      string           `json:"title"`
	ViewBox    string           `json:"viewBox"`
	Circles    []trendCircle    `json:"circles"`
	Polylines  [][]string       `json:"polylines"`
	Texts      []string         `json:"texts"`
	StyleAttrs []string         `json:"styleAttrs"`
	HasStyleEl bool             `json:"hasStyleEl"`
	Coords     []trendCoord     `json:"coords"`
	Outer      string           `json:"outer"`
	MaxLabel   string           `json:"maxLabel"`
	AxisY1     string           `json:"axisY1"`
	PaintAttrs []trendPaintAttr `json:"paintAttrs"`
}

func openTrendPage(t *testing.T) (context.Context, string) {
	t.Helper()
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "test api failure", http.StatusInternalServerError)
	})
	base := servePage(t, api)
	ctx := browser.New(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(base)); err != nil {
		t.Fatalf("open page: %v", err)
	}
	return ctx, base
}

func runTrendExpr(t *testing.T, ctx context.Context, expr string) trendInspect {
	t.Helper()
	return evalValue[trendInspect](t, ctx, expr)
}

func runTrend(t *testing.T, points []trendPoint, label string) trendInspect {
	t.Helper()
	ctx, _ := openTrendPage(t)
	return runTrendExpr(t, ctx, trendExpr(t, points, label))
}

func runTrendWithFormatter(t *testing.T, points []trendPoint, label, formatter string) trendInspect {
	t.Helper()
	ctx, _ := openTrendPage(t)
	return runTrendExpr(t, ctx, trendExpr(t, points, label, formatter))
}

func trendExpr(t *testing.T, points []trendPoint, label string, formatter ...string) string {
	t.Helper()
	pointsJSON, err := json.Marshal(points)
	if err != nil {
		t.Fatalf("marshal points: %v", err)
	}
	labelJSON, err := json.Marshal(label)
	if err != nil {
		t.Fatalf("marshal label: %v", err)
	}
	call := fmt.Sprintf("%s, %s", pointsJSON, labelJSON)
	if len(formatter) > 0 {
		call += ", " + formatter[0]
	}
	return fmt.Sprintf(`(async () => {
  const { trend } = await import("/trend.js");
  const svg = trend(%s);
  const all = [svg, ...svg.querySelectorAll("*")];
  const styleAttrs = all.filter((node) => node.hasAttribute("style")).map((node) => node.tagName);
  const paintAttrs = [];
  for (const node of all) {
    for (const name of ["fill", "stroke"]) {
      if (node.hasAttribute(name)) {
        paintAttrs.push({ tag: node.tagName, name: name, value: node.getAttribute(name) });
      }
    }
  }
  const coordNames = ["x", "y", "cx", "cy", "r", "x1", "x2", "y1", "y2", "width", "height"];
  const coords = [];
  for (const node of all) {
    for (const name of coordNames) {
      if (node.hasAttribute(name)) {
        coords.push({ tag: node.tagName, name: name, value: node.getAttribute(name) });
      }
    }
  }
  const firstTitle = Array.from(svg.children).find((node) => node.tagName === "title");
  const axis = svg.querySelector(".trend-axis");
  const maxLabel = svg.querySelector(".trend-max-label");
  return {
    tag: svg.tagName,
    ns: svg.namespaceURI,
    className: svg.getAttribute("class") ?? "",
    ariaLabel: svg.getAttribute("aria-label") ?? "",
    title: firstTitle ? firstTitle.textContent : "",
    viewBox: svg.getAttribute("viewBox") ?? "",
    circles: Array.from(svg.querySelectorAll("circle")).map((node) => {
      const title = node.querySelector("title");
      return {
        cx: node.getAttribute("cx") ?? "",
        cy: node.getAttribute("cy") ?? "",
        r: node.getAttribute("r") ?? "",
        date: node.getAttribute("data-date") ?? "",
        value: node.getAttribute("data-value") ?? "",
        title: title ? title.textContent : "",
        className: node.getAttribute("class") ?? "",
      };
    }),
    polylines: Array.from(svg.querySelectorAll("polyline")).map((node) =>
      (node.getAttribute("points") ?? "").trim().split(/\s+/).filter((part) => part !== "")
    ),
    texts: Array.from(svg.querySelectorAll("text")).map((node) => node.textContent),
    styleAttrs: styleAttrs,
    hasStyleEl: svg.querySelector("style") !== null,
    coords: coords,
    outer: svg.outerHTML,
    maxLabel: maxLabel ? maxLabel.textContent : "",
    axisY1: axis ? (axis.getAttribute("y1") ?? "") : "",
    paintAttrs: paintAttrs,
  };
})()`, call)
}

func checkTrendSVG(t *testing.T, got trendInspect) {
	t.Helper()
	if got.Tag != "svg" {
		t.Errorf("root tag = %q, want svg", got.Tag)
	}
	if got.NS != "http://www.w3.org/2000/svg" {
		t.Errorf("root namespace = %q, want SVG namespace", got.NS)
	}
	if !strings.Contains(got.ClassName, "trend") {
		t.Errorf("root class = %q, want a trend class", got.ClassName)
	}
	if got.AriaLabel == "" || got.Title == "" {
		t.Errorf("missing text alternative: aria-label=%q title=%q", got.AriaLabel, got.Title)
	}
	if got.HasStyleEl {
		t.Error("trend SVG contains a style element")
	}
	if len(got.StyleAttrs) > 0 {
		t.Errorf("elements with an inline style attribute: %v", got.StyleAttrs)
	}
	if len(got.PaintAttrs) > 0 {
		t.Errorf("trend SVG hardcodes paint attributes instead of using style.css variables: %v", got.PaintAttrs)
	}
	for _, coord := range got.Coords {
		value, err := strconv.ParseFloat(coord.Value, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			t.Errorf("invalid coordinate %s@%s=%q", coord.Tag, coord.Name, coord.Value)
		}
	}
	for _, polyline := range got.Polylines {
		for _, pair := range polyline {
			parts := strings.Split(pair, ",")
			if len(parts) != 2 {
				t.Errorf("invalid polyline point %q", pair)
				continue
			}
			for _, part := range parts {
				value, err := strconv.ParseFloat(part, 64)
				if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
					t.Errorf("invalid polyline coordinate %q", part)
				}
			}
		}
	}
	for _, bad := range []string{"NaN", "Infinity", "undefined", "null"} {
		if strings.Contains(got.Outer, bad) {
			t.Errorf("SVG output contains %q: %s", bad, got.Outer)
		}
	}
}

func parseFloatAttr(t *testing.T, node string, name, value string) float64 {
	t.Helper()
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		t.Fatalf("%s %s = %q is not a finite number", node, name, value)
	}
	return parsed
}

// TestTrendEmpty checks that an empty series renders an SVG with an empty-state text alternative.
func TestTrendEmpty(t *testing.T) {
	t.Parallel()
	got := runTrend(t, []trendPoint{}, "Duration")
	checkTrendSVG(t, got)
	if !strings.Contains(got.AriaLabel, "Duration") || !strings.Contains(got.AriaLabel, "No data") {
		t.Errorf("aria-label = %q, want the statistic name and empty state", got.AriaLabel)
	}
	if len(got.Circles) != 0 {
		t.Errorf("circles = %d, want 0", len(got.Circles))
	}
	if len(got.Polylines) != 0 {
		t.Errorf("polylines = %d, want 0", len(got.Polylines))
	}
	if !strings.Contains(strings.Join(got.Texts, " "), "No data") {
		t.Errorf("texts = %v, want No data", got.Texts)
	}
}

// TestTrendSinglePoint checks that one point is drawn as a point without a line and has a full text alternative.
func TestTrendSinglePoint(t *testing.T) {
	t.Parallel()
	got := runTrend(t, []trendPoint{{Date: "2026-12-16", Value: 3600}}, "Unit duration")
	checkTrendSVG(t, got)
	if len(got.Circles) != 1 {
		t.Fatalf("circles = %d, want 1", len(got.Circles))
	}
	if len(got.Polylines) != 0 {
		t.Errorf("polylines = %d, want 0 for a single point", len(got.Polylines))
	}
	circle := got.Circles[0]
	if circle.Date != "2026-12-16" || circle.Value != "3600" {
		t.Errorf("circle data = (%q, %q), want (2026-12-16, 3600)", circle.Date, circle.Value)
	}
	if !strings.Contains(circle.Title, "2026-12-16") || !strings.Contains(circle.Title, "3600") {
		t.Errorf("circle title = %q, want its date and value", circle.Title)
	}
	if !strings.HasPrefix(circle.ClassName, "trend-point") {
		t.Errorf("circle class = %q, want a trend point class", circle.ClassName)
	}
	parseFloatAttr(t, "circle", "cx", circle.CX)
	parseFloatAttr(t, "circle", "cy", circle.CY)
	if !strings.Contains(got.AriaLabel, "Unit duration") ||
		!strings.Contains(got.AriaLabel, "2026-12-16 to 2026-12-16") ||
		!strings.Contains(got.AriaLabel, "latest value 3600") {
		t.Errorf("aria-label = %q, want name, start and end dates and latest value", got.AriaLabel)
	}
}

// TestTrendMissingDay checks that a day without a point breaks the line while dates stay evenly spaced.
func TestTrendMissingDay(t *testing.T) {
	t.Parallel()
	points := []trendPoint{
		{Date: "2026-12-14", Value: 10},
		{Date: "2026-12-15", Value: 20},
		{Date: "2026-12-17", Value: 5},
	}
	got := runTrend(t, points, "CI duration")
	checkTrendSVG(t, got)
	if len(got.Circles) != 3 {
		t.Fatalf("circles = %d, want 3", len(got.Circles))
	}
	for i, want := range []string{"2026-12-14", "2026-12-15", "2026-12-17"} {
		if got.Circles[i].Date != want {
			t.Errorf("circle %d date = %q, want %q", i, got.Circles[i].Date, want)
		}
	}
	if len(got.Polylines) != 1 {
		t.Fatalf("polylines = %d, want 1 run before the missing day", len(got.Polylines))
	}
	if len(got.Polylines[0]) != 2 {
		t.Fatalf("polyline points = %v, want only the adjacent pair 14 and 15", got.Polylines[0])
	}
	cx := make([]float64, len(got.Circles))
	cy := make([]float64, len(got.Circles))
	for i, circle := range got.Circles {
		cx[i] = parseFloatAttr(t, "circle", "cx", circle.CX)
		cy[i] = parseFloatAttr(t, "circle", "cy", circle.CY)
	}
	dayWidth := (cx[2] - cx[0]) / 3
	if math.Abs((cx[1]-cx[0])-dayWidth) > 0.6 || math.Abs((cx[2]-cx[1])-2*dayWidth) > 0.6 {
		t.Errorf("x positions %v are not evenly spaced by calendar day (day width %.2f)", cx, dayWidth)
	}
	if !(cy[1] < cy[0] && cy[0] < cy[2]) {
		t.Errorf("y positions %v do not put 20 above 10 above 5", cy)
	}
	baseline := parseFloatAttr(t, "line", "y1", got.AxisY1)
	d0 := baseline - cy[0]
	d1 := baseline - cy[1]
	d2 := baseline - cy[2]
	if d0 <= 0 || d1 <= 0 || d2 <= 0 {
		t.Errorf("distances from baseline y1=%v are %v, want positive values", baseline, []float64{d0, d1, d2})
	} else {
		if math.Abs(d1/d0-2) > 0.02 {
			t.Errorf("distance ratio for 20 against 10 = %.3f, want 2", d1/d0)
		}
		if math.Abs(d2/d0-0.5) > 0.02 {
			t.Errorf("distance ratio for 5 against 10 = %.3f, want 0.5", d2/d0)
		}
	}
	if len(got.Polylines[0]) != 2 {
		t.Fatalf("polyline points = %v, want 2", got.Polylines[0])
	}
	for i, pair := range got.Polylines[0] {
		parts := strings.Split(pair, ",")
		if len(parts) != 2 {
			t.Fatalf("polyline point %q is not x,y", pair)
		}
		px := parseFloatAttr(t, "polyline", "x", parts[0])
		py := parseFloatAttr(t, "polyline", "y", parts[1])
		if math.Abs(px-cx[i]) > 0.01 || math.Abs(py-cy[i]) > 0.01 {
			t.Errorf("polyline point %d = (%v, %v), want circle %d (%v, %v)", i, px, py, i, cx[i], cy[i])
		}
	}
	if !strings.Contains(got.AriaLabel, "CI duration") ||
		!strings.Contains(got.AriaLabel, "2026-12-14") ||
		!strings.Contains(got.AriaLabel, "2026-12-17") ||
		!strings.Contains(got.AriaLabel, "latest value 5") {
		t.Errorf("aria-label = %q, want name, start, end and latest value", got.AriaLabel)
	}
	for _, circle := range got.Circles {
		if strings.Contains(circle.Date, "2026-12-16") {
			t.Error("missing day received a point")
		}
	}
}

// TestTrendAllZero checks that an all-zero series connects at the baseline with finite coordinates.
func TestTrendAllZero(t *testing.T) {
	t.Parallel()
	points := []trendPoint{
		{Date: "2026-12-15", Value: 0},
		{Date: "2026-12-16", Value: 0},
		{Date: "2026-12-17", Value: 0},
	}
	got := runTrend(t, points, "Returns")
	checkTrendSVG(t, got)
	if len(got.Circles) != 3 {
		t.Fatalf("circles = %d, want 3", len(got.Circles))
	}
	if len(got.Polylines) != 1 || len(got.Polylines[0]) != 3 {
		t.Fatalf("polylines = %v, want one line through 3 points", got.Polylines)
	}
	firstY := parseFloatAttr(t, "circle", "cy", got.Circles[0].CY)
	for i, circle := range got.Circles {
		y := parseFloatAttr(t, "circle", "cy", circle.CY)
		if y != firstY {
			t.Errorf("circle %d cy = %v, want baseline %v", i, y, firstY)
		}
		if circle.Value != "0" || !strings.Contains(circle.Title, "0") {
			t.Errorf("circle %d value = %q title = %q, want 0", i, circle.Value, circle.Title)
		}
	}
	if firstY <= 0 || firstY >= 90 {
		t.Errorf("baseline cy = %v, want inside the viewBox", firstY)
	}
	if !strings.Contains(got.AriaLabel, "Returns") || !strings.Contains(got.AriaLabel, "latest value 0") {
		t.Errorf("aria-label = %q, want name and latest value 0", got.AriaLabel)
	}
}

// TestTrendFormatter checks that an optional numeric formatter is used for the
// maximum label, point titles, details and text alternative while data-value
// keeps the raw number.
func TestTrendFormatter(t *testing.T) {
	t.Parallel()
	points := []trendPoint{
		{Date: "2026-12-15", Value: 3300},
		{Date: "2026-12-16", Value: 3600},
	}
	formatter := `(value) => value === 3600 ? "1 hour" : value === 3300 ? "55 minutes" : String(value)`
	got := runTrendWithFormatter(t, points, "Unit duration", formatter)
	checkTrendSVG(t, got)
	if len(got.Circles) != 2 {
		t.Fatalf("circles = %d, want 2", len(got.Circles))
	}
	if got.Circles[0].Value != "3300" || got.Circles[1].Value != "3600" {
		t.Errorf("data-value = (%q, %q), want raw numbers (3300, 3600)", got.Circles[0].Value, got.Circles[1].Value)
	}
	wantTitles := []string{"2026-12-15: 55 minutes", "2026-12-16: 1 hour"}
	for i, want := range wantTitles {
		if got.Circles[i].Title != want {
			t.Errorf("circle %d title = %q, want %q", i, got.Circles[i].Title, want)
		}
	}
	if got.MaxLabel != "1 hour" {
		t.Errorf("max label = %q, want 1 hour", got.MaxLabel)
	}
	if !strings.Contains(got.AriaLabel, "latest value 1 hour") {
		t.Errorf("aria-label = %q, want formatted latest value", got.AriaLabel)
	}
	for _, text := range append(got.Texts, got.AriaLabel) {
		if strings.Contains(text, "3600") || strings.Contains(text, "3300") {
			t.Errorf("displayed text %q contains an unformatted number of seconds", text)
		}
	}
}

type trendDetailsInspect struct {
	Tag       string     `json:"tag"`
	Open      bool       `json:"open"`
	Key       string     `json:"key"`
	FocusKey  string     `json:"focusKey"`
	Summary   string     `json:"summary"`
	Rows      [][]string `json:"rows"`
	EmptyNull bool       `json:"emptyNull"`
}

// TestTrendDetails checks that trendDetails returns a collapsed disclosure with
// every point's date and formatted value, and null for an empty series.
func TestTrendDetails(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	pointsJSON, err := json.Marshal([]trendPoint{
		{Date: "2026-12-15", Value: 3300},
		{Date: "2026-12-16", Value: 3600},
	})
	if err != nil {
		t.Fatalf("marshal points: %v", err)
	}
	labelJSON, err := json.Marshal("Unit duration")
	if err != nil {
		t.Fatalf("marshal label: %v", err)
	}
	keyJSON, err := json.Marshal("chart:test:phase")
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	expr := fmt.Sprintf(`(async () => {
  const { trendDetails } = await import("/trend.js");
  const details = trendDetails(%s, %s, (value) => value === 3600 ? "1 hour" : value === 3300 ? "55 minutes" : String(value), %s);
  if (!details) {
    return null;
  }
  const summary = details.querySelector("summary");
  return {
    tag: details.tagName,
    open: details.open,
    key: details.dataset.key ?? "",
    focusKey: summary ? (summary.dataset.focusKey ?? "") : "",
    summary: summary ? summary.textContent : "",
    rows: Array.from(details.querySelectorAll("tbody tr")).map((tr) =>
      Array.from(tr.children).map((td) => td.textContent)),
    emptyNull: trendDetails([], "Unit duration", undefined, "chart:empty") === null,
  };
})()`, pointsJSON, labelJSON, keyJSON)
	got := evalValue[trendDetailsInspect](t, ctx, expr)
	if got.Tag != "DETAILS" {
		t.Errorf("tag = %q, want DETAILS", got.Tag)
	}
	if got.Open {
		t.Error("details should be collapsed by default")
	}
	if got.Key != "chart:test:phase" || got.FocusKey != "chart:test:phase" {
		t.Errorf("key = %q focus key = %q, want chart:test:phase", got.Key, got.FocusKey)
	}
	if strings.TrimSpace(got.Summary) == "" {
		t.Error("details summary is empty")
	}
	wantRows := [][]string{
		{"2026-12-15", "55 minutes"},
		{"2026-12-16", "1 hour"},
	}
	if fmt.Sprint(got.Rows) != fmt.Sprint(wantRows) {
		t.Errorf("rows = %v, want %v", got.Rows, wantRows)
	}
	if !got.EmptyNull {
		t.Error("trendDetails should return null for an empty series")
	}
}

type svgBox struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type chartLabelLayout struct {
	Label    string `json:"label"`
	MaxLabel string `json:"maxLabel"`
	HasLabel bool   `json:"hasLabel"`
	LabelBox svgBox `json:"labelBox"`
	Circles  []struct {
		Box  svgBox `json:"box"`
		Date string `json:"date"`
	} `json:"circles"`
}

func svgBoxesIntersect(a, b svgBox) bool {
	return a.X < b.X+b.Width && b.X < a.X+a.Width &&
		a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
}

// TestTrendMaxLabelClearOfPoints checks that in every sample chart the maximum
// label's bounding box does not intersect any point circle's bounding box.
func TestTrendMaxLabelClearOfPoints(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	evalValue[bool](t, ctx, `(async () => {
		for (const details of document.querySelectorAll('#stats details.trends')) {
			details.open = true;
		}
		await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
		return true;
	})()`)
	charts := evalValue[[]chartLabelLayout](t, ctx, `Array.from(document.querySelectorAll('#stats svg')).map((svg) => {
		const label = svg.querySelector('.trend-max-label');
		const boxOf = (node) => {
			const box = node.getBBox();
			return { x: box.x, y: box.y, width: box.width, height: box.height };
		};
		return {
			label: svg.getAttribute('aria-label') || '',
			maxLabel: label ? label.textContent : '',
			hasLabel: Boolean(label),
			labelBox: label ? boxOf(label) : { x: 0, y: 0, width: 0, height: 0 },
			circles: Array.from(svg.querySelectorAll('circle')).map((circle) => ({
				box: boxOf(circle),
				date: circle.getAttribute('data-date') || '',
			})),
		};
	})`)
	if len(charts) == 0 {
		t.Fatal("sample contains no trend charts")
	}
	checked := 0
	for i, chart := range charts {
		if !chart.HasLabel {
			if len(chart.Circles) > 0 {
				t.Errorf("chart %d %q has %d points but no max label", i, chart.Label, len(chart.Circles))
			}
			continue
		}
		if len(chart.Circles) == 0 {
			t.Errorf("chart %d %q has max label %q but no points", i, chart.Label, chart.MaxLabel)
			continue
		}
		if chart.LabelBox.Width <= 0 || chart.LabelBox.Height <= 0 {
			t.Errorf("chart %d %q has an invalid max label bounding box: %+v", i, chart.Label, chart.LabelBox)
		}
		checked++
		for _, circle := range chart.Circles {
			if svgBoxesIntersect(chart.LabelBox, circle.Box) {
				t.Errorf("chart %d %q max label %q (%+v) intersects circle for %s (%+v)", i, chart.Label, chart.MaxLabel, chart.LabelBox, circle.Date, circle.Box)
			}
		}
	}
	if checked == 0 {
		t.Fatal("sample contains no checkable max labels")
	}
}

type chartMetrics struct {
	Width      float64 `json:"width"`
	Height     float64 `json:"height"`
	FontSize   float64 `json:"fontSize"`
	TextColor  string  `json:"textColor"`
	LineColor  string  `json:"lineColor"`
	PointColor string  `json:"pointColor"`
	Background string  `json:"background"`
	Scroll     int     `json:"scrollWidth"`
	InnerWidth int     `json:"innerWidth"`
}

const chartMetricsExpr = `(async () => {
  const { trend } = await import("/trend.js");
  const host = document.createElement("article");
  host.className = "item stats";
  const chart = document.createElement("div");
  chart.className = "chart";
  host.append(chart);
  const main = document.querySelector("main");
  main.replaceChildren(host);
  const svg = trend([
    { date: "2026-12-15", value: 10 },
    { date: "2026-12-16", value: 20 },
    { date: "2026-12-17", value: 5 },
  ], "CI duration");
  chart.append(svg);
  const label = svg.querySelector(".trend-label");
  const line = svg.querySelector(".trend-line");
  const point = svg.querySelector(".trend-point");
  const rect = svg.getBoundingClientRect();
  const scale = rect.width / 320;
  return {
    width: rect.width,
    height: rect.height,
    fontSize: parseFloat(getComputedStyle(label).fontSize) * scale,
    textColor: getComputedStyle(label).fill,
    lineColor: getComputedStyle(line).stroke,
    pointColor: getComputedStyle(point).fill,
    background: getComputedStyle(host).backgroundColor,
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  };
})()`

func emulateColorScheme(t *testing.T, ctx context.Context, scheme string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}},
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("emulate color scheme %s: %v", scheme, err)
	}
}

func measureChart(t *testing.T, ctx context.Context) chartMetrics {
	t.Helper()
	return evalValue[chartMetrics](t, ctx, chartMetricsExpr)
}

func parseRGB(t *testing.T, value string) [3]float64 {
	t.Helper()
	var r, g, b int
	if _, err := fmt.Sscanf(value, "rgb(%d, %d, %d)", &r, &g, &b); err != nil {
		if _, err2 := fmt.Sscanf(value, "rgba(%d, %d, %d,", &r, &g, &b); err2 != nil {
			t.Fatalf("cannot parse color %q", value)
		}
	}
	return [3]float64{float64(r) / 255, float64(g) / 255, float64(b) / 255}
}

func relativeLuminance(rgb [3]float64) float64 {
	linear := func(c float64) float64 {
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(rgb[0]) + 0.7152*linear(rgb[1]) + 0.0722*linear(rgb[2])
}

func contrastRatio(a, b [3]float64) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestTrendLayoutAndColors checks chart sizing, responsive width and contrast
// of text, line and points in light and dark schemes.
func TestTrendLayoutAndColors(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	emulateColorScheme(t, ctx, "light")
	light := measureChart(t, ctx)
	emulateColorScheme(t, ctx, "dark")
	dark := measureChart(t, ctx)

	if light.TextColor == dark.TextColor || light.LineColor == dark.LineColor {
		t.Errorf("chart colors do not change with color scheme: light=%+v dark=%+v", light, dark)
	}
	for name, m := range map[string]chartMetrics{"light": light, "dark": dark} {
		background := parseRGB(t, m.Background)
		if ratio := contrastRatio(parseRGB(t, m.TextColor), background); ratio < 4.5 {
			t.Errorf("%s text contrast = %.2f, want at least 4.5", name, ratio)
		}
		if ratio := contrastRatio(parseRGB(t, m.LineColor), background); ratio < 3 {
			t.Errorf("%s line contrast = %.2f, want at least 3", name, ratio)
		}
		if ratio := contrastRatio(parseRGB(t, m.PointColor), background); ratio < 3 {
			t.Errorf("%s point contrast = %.2f, want at least 3", name, ratio)
		}
		if m.Width > 1280 || m.Height > 120 {
			t.Errorf("%s chart size = %.1fx%.1f, want height at most 120", name, m.Width, m.Height)
		}
		if m.FontSize > 16 {
			t.Errorf("%s on-screen chart font size = %.2fpx, want at most 16px", name, m.FontSize)
		}
	}

	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(360, 800)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	narrow := measureChart(t, ctx)
	if narrow.InnerWidth != 360 {
		t.Errorf("viewport width = %d, want 360", narrow.InnerWidth)
	}
	if narrow.Scroll > narrow.InnerWidth {
		t.Errorf("scrollWidth = %d, greater than viewport width %d", narrow.Scroll, narrow.InnerWidth)
	}
	if narrow.Height > 120 {
		t.Errorf("narrow chart height = %.1f, want at most 120", narrow.Height)
	}
}
