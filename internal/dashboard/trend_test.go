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
	Date    string `json:"date"`
	Value   any    `json:"value"`
	Tooltip string `json:"tooltip,omitempty"`
}

type trendCircle struct {
	CX        string `json:"cx"`
	CY        string `json:"cy"`
	R         string `json:"r"`
	Date      string `json:"date"`
	Value     string `json:"value"`
	Label     string `json:"label"`
	Tooltip   string `json:"tooltip"`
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
        label: node.getAttribute("data-label") ?? "",
        tooltip: node.getAttribute("data-tooltip") ?? "",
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

func hasText(texts []string, want string) bool {
	for _, text := range texts {
		if text == want {
			return true
		}
	}
	return false
}

// TestTrendEmpty checks that an empty series renders an SVG with an empty-state text alternative and zero baseline.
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
	if !hasText(got.Texts, "0") {
		t.Errorf("texts = %v, want a visible zero baseline label", got.Texts)
	}
	if got.AxisY1 == "" {
		t.Error("empty chart has no zero baseline")
	}
}

// TestTrendSinglePoint checks that one point is drawn with the required marker size and has a full text alternative.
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
	if circle.R != "4" {
		t.Errorf("circle radius = %q, want 4", circle.R)
	}
	if circle.Label != "3600" || circle.Tooltip != "2026-12-16: 3600" || circle.Title != circle.Tooltip {
		t.Errorf("circle label = %q tooltip = %q title = %q, want formatted value and date", circle.Label, circle.Tooltip, circle.Title)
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
	if !hasText(got.Texts, "0") {
		t.Errorf("texts = %v, want zero baseline label", got.Texts)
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

// TestTrendNullBreaksLine checks that explicit null values are gaps and custom empty text is used when no values remain.
func TestTrendNullBreaksLine(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	points := []trendPoint{
		{Date: "2026-12-14", Value: 10},
		{Date: "2026-12-15", Value: nil},
		{Date: "2026-12-17", Value: 5},
		{Date: "2026-12-18", Value: nil},
	}
	got := runTrendExpr(t, ctx, trendExpr(t, points, "CI duration"))
	checkTrendSVG(t, got)
	if len(got.Circles) != 2 {
		t.Fatalf("circles = %d, want 2 non-null points", len(got.Circles))
	}
	for _, circle := range got.Circles {
		if circle.Date == "2026-12-15" || circle.Date == "2026-12-18" {
			t.Errorf("null day received a point: %+v", circle)
		}
	}
	if len(got.Polylines) != 0 {
		t.Errorf("polylines = %v, want none across gaps", got.Polylines)
	}
	if !strings.Contains(got.AriaLabel, "2026-12-14 to 2026-12-18") ||
		!strings.Contains(got.AriaLabel, "latest value 5") {
		t.Errorf("aria-label = %q, want full date range and latest non-null value", got.AriaLabel)
	}

	allNull := []trendPoint{
		{Date: "2026-12-14", Value: nil},
		{Date: "2026-12-15", Value: nil},
	}
	emptyExpr := fmt.Sprintf(`(async () => {
  const { trend } = await import("/trend.js");
  const svg = trend(%s, "CI duration", undefined, { unit: "Median duration", emptyText: "No CI records in the last 30 days" });
  const axis = svg.querySelector(".trend-axis");
  return {
    tag: svg.tagName,
    ns: svg.namespaceURI,
    className: svg.getAttribute("class") ?? "",
    ariaLabel: svg.getAttribute("aria-label") ?? "",
    title: Array.from(svg.children).find((node) => node.tagName === "title")?.textContent ?? "",
    viewBox: svg.getAttribute("viewBox") ?? "",
    circles: [],
    polylines: [],
    texts: Array.from(svg.querySelectorAll("text")).map((node) => node.textContent),
    styleAttrs: [],
    hasStyleEl: false,
    coords: [],
    outer: svg.outerHTML,
    maxLabel: "",
    axisY1: axis ? (axis.getAttribute("y1") ?? "") : "",
    paintAttrs: [],
  };
})()`, mustJSON(t, allNull))
	emptyGot := runTrendExpr(t, ctx, emptyExpr)
	checkTrendSVG(t, emptyGot)
	if len(emptyGot.Circles) != 0 || len(emptyGot.Polylines) != 0 {
		t.Errorf("all-null series drew data: circles=%d polylines=%d", len(emptyGot.Circles), len(emptyGot.Polylines))
	}
	if !strings.Contains(emptyGot.AriaLabel, "CI duration (Median duration)") ||
		!strings.Contains(emptyGot.AriaLabel, "No CI records in the last 30 days") {
		t.Errorf("aria-label = %q, want unit and custom empty text", emptyGot.AriaLabel)
	}
	if !hasText(emptyGot.Texts, "No CI records in the last 30 days") {
		t.Errorf("texts = %v, want custom empty text", emptyGot.Texts)
	}
	if emptyGot.AxisY1 == "" {
		t.Error("all-null series has no zero baseline")
	}
}

// TestTrendAllZero checks that an all-zero series connects at the baseline and shows the empty text.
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
	if firstY <= 0 || firstY >= 116 {
		t.Errorf("baseline cy = %v, want inside the viewBox", firstY)
	}
	if !strings.Contains(got.AriaLabel, "Returns") || !strings.Contains(got.AriaLabel, "latest value 0") ||
		!strings.Contains(got.AriaLabel, "No data") {
		t.Errorf("aria-label = %q, want name, latest value 0 and empty text", got.AriaLabel)
	}
	if !hasText(got.Texts, "No data") {
		t.Errorf("texts = %v, want No data", got.Texts)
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
	if got.Circles[0].Label != "55 minutes" || got.Circles[1].Label != "1 hour" {
		t.Errorf("data-label = (%q, %q), want formatted labels", got.Circles[0].Label, got.Circles[1].Label)
	}
	wantTitles := []string{"2026-12-15: 55 minutes", "2026-12-16: 1 hour"}
	for i, want := range wantTitles {
		if got.Circles[i].Title != want || got.Circles[i].Tooltip != want {
			t.Errorf("circle %d title = %q tooltip = %q, want %q", i, got.Circles[i].Title, got.Circles[i].Tooltip, want)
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

// TestTrendTooltipAndUnit checks custom point tooltips and unit text in the accessible summary.
func TestTrendTooltipAndUnit(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	points := []trendPoint{
		{Date: "2026-12-15", Value: 3300, Tooltip: "custom tip"},
		{Date: "2026-12-16", Value: 3600},
	}
	expr := fmt.Sprintf(`(async () => {
  const { trend } = await import("/trend.js");
  const svg = trend(%s, "CI duration", (value) => String(value) + " s", { unit: "Median duration" });
  const circles = Array.from(svg.querySelectorAll("circle"));
  return {
    tag: svg.tagName,
    ns: svg.namespaceURI,
    className: svg.getAttribute("class") ?? "",
    ariaLabel: svg.getAttribute("aria-label") ?? "",
    title: Array.from(svg.children).find((node) => node.tagName === "title")?.textContent ?? "",
    viewBox: svg.getAttribute("viewBox") ?? "",
    circles: circles.map((node) => ({
      cx: node.getAttribute("cx") ?? "",
      cy: node.getAttribute("cy") ?? "",
      r: node.getAttribute("r") ?? "",
      date: node.getAttribute("data-date") ?? "",
      value: node.getAttribute("data-value") ?? "",
      label: node.getAttribute("data-label") ?? "",
      tooltip: node.getAttribute("data-tooltip") ?? "",
      title: node.querySelector("title")?.textContent ?? "",
      className: node.getAttribute("class") ?? "",
    })),
    polylines: [],
    texts: Array.from(svg.querySelectorAll("text")).map((node) => node.textContent),
    styleAttrs: [],
    hasStyleEl: false,
    coords: [],
    outer: svg.outerHTML,
    maxLabel: svg.querySelector(".trend-max-label")?.textContent ?? "",
    axisY1: svg.querySelector(".trend-axis")?.getAttribute("y1") ?? "",
    paintAttrs: [],
  };
})()`, mustJSON(t, points))
	got := runTrendExpr(t, ctx, expr)
	checkTrendSVG(t, got)
	if len(got.Circles) != 2 {
		t.Fatalf("circles = %d, want 2", len(got.Circles))
	}
	if got.Circles[0].Tooltip != "custom tip" || got.Circles[0].Title != "custom tip" {
		t.Errorf("first tooltip = %q title = %q, want custom tip", got.Circles[0].Tooltip, got.Circles[0].Title)
	}
	if got.Circles[1].Tooltip != "2026-12-16: 3600 s" || got.Circles[1].Label != "3600 s" {
		t.Errorf("second tooltip = %q label = %q, want formatted default tooltip", got.Circles[1].Tooltip, got.Circles[1].Label)
	}
	if !strings.Contains(got.AriaLabel, "CI duration (Median duration)") ||
		!strings.Contains(got.AriaLabel, "latest value 3600 s") {
		t.Errorf("aria-label = %q, want title with unit and formatted latest value", got.AriaLabel)
	}
}

type trendDetailsInspect struct {
	Tag         string     `json:"tag"`
	ClassName   string     `json:"className"`
	Open        bool       `json:"open"`
	Key         string     `json:"key"`
	FocusKey    string     `json:"focusKey"`
	Summary     string     `json:"summary"`
	Caption     string     `json:"caption"`
	Headers     []string   `json:"headers"`
	HeaderScope []string   `json:"headerScope"`
	Rows        [][]string `json:"rows"`
	TableScroll bool       `json:"tableScroll"`
	EmptyNull   bool       `json:"emptyNull"`
}

// TestTrendDetails checks that trendDetails returns a collapsed Data table with
// every point's date and formatted value, and null for an empty series.
func TestTrendDetails(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	pointsJSON := mustJSON(t, []trendPoint{
		{Date: "2026-12-15", Value: 3300},
		{Date: "2026-12-16", Value: 3600},
	})
	labelJSON := mustJSON(t, "Unit duration")
	keyJSON := mustJSON(t, "chart:test:phase")
	expr := fmt.Sprintf(`(async () => {
  const { trendDetails } = await import("/trend.js");
  const details = trendDetails(%s, %s, (value) => value === 3600 ? "1 hour" : value === 3300 ? "55 minutes" : String(value), %s);
  if (!details) {
    return null;
  }
  const withEmpty = trendDetails([], "Unit duration", undefined, "chart:empty");
  return { tag: details.tagName, className: details.className, open: details.open, key: details.dataset.key ?? "",
    focusKey: details.querySelector("summary")?.dataset.focusKey ?? "", summary: details.querySelector("summary")?.textContent ?? "",
    caption: details.querySelector("caption")?.textContent ?? "",
    headers: Array.from(details.querySelectorAll("thead th")).map((th) => th.textContent),
    headerScope: Array.from(details.querySelectorAll("thead th")).map((th) => th.getAttribute("scope") ?? ""),
    rows: Array.from(details.querySelectorAll("tbody tr")).map((tr) => Array.from(tr.children).map((td) => td.textContent)),
    tableScroll: details.querySelector(":scope > .table-scroll > table") !== null, emptyNull: withEmpty === null };
})()`, pointsJSON, labelJSON, keyJSON)
	got := evalValue[trendDetailsInspect](t, ctx, expr)
	if got.Tag != "DETAILS" {
		t.Errorf("tag = %q, want DETAILS", got.Tag)
	}
	if got.ClassName != "trend-details" {
		t.Errorf("class = %q, want trend-details", got.ClassName)
	}
	if got.Open {
		t.Error("details should be collapsed by default")
	}
	if got.Key != "chart:test:phase" || got.FocusKey != "chart:test:phase" {
		t.Errorf("key = %q focus key = %q, want chart:test:phase", got.Key, got.FocusKey)
	}
	if got.Summary != "Data table" {
		t.Errorf("summary = %q, want Data table", got.Summary)
	}
	if got.Caption != "Unit duration" {
		t.Errorf("caption = %q, want Unit duration", got.Caption)
	}
	if fmt.Sprint(got.Headers) != fmt.Sprint([]string{"Date", "Value"}) {
		t.Errorf("headers = %v, want [Date Value]", got.Headers)
	}
	for _, scope := range got.HeaderScope {
		if scope != "col" {
			t.Errorf("header scope = %q, want col", scope)
		}
	}
	if !got.TableScroll {
		t.Error("table is not wrapped in .table-scroll")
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

// TestTrendDataTable checks column headers, exact numeric cells, caption, key and scroll container.
func TestTrendDataTable(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	expr := `(async () => {
  const { dataTable } = await import("/trend.js");
  const details = dataTable(
    ["Date", { label: "Median", key: "median" }, "Median (seconds)", "Count"],
    [
      ["2026-12-15", "5 minutes", 300, 3],
      ["2026-12-16", "10 minutes", 120000, 1],
    ],
    "CI duration",
    "chart:example/app:ci",
  );
  const all = [details, ...details.querySelectorAll("*")];
  return {
    tag: details.tagName,
    className: details.className,
    open: details.open,
    key: details.dataset.key ?? "",
    focusKey: details.querySelector("summary")?.dataset.focusKey ?? "",
    summary: details.querySelector("summary")?.textContent ?? "",
    caption: details.querySelector("caption")?.textContent ?? "",
    headers: Array.from(details.querySelectorAll("thead th")).map((th) => th.textContent),
    headerScope: Array.from(details.querySelectorAll("thead th")).map((th) => th.getAttribute("scope") ?? ""),
    rows: Array.from(details.querySelectorAll("tbody tr")).map((tr) =>
      Array.from(tr.children).map((td) => td.textContent)),
    tableScroll: details.querySelector(":scope > .table-scroll > table") !== null,
    styleAttrs: all.filter((node) => node.hasAttribute("style")).map((node) => node.tagName),
    emptyNull: false,
  };
})()`
	got := evalValue[trendDetailsInspect](t, ctx, expr)
	if got.Tag != "DETAILS" || got.ClassName != "trend-details" || got.Open {
		t.Errorf("details = %+v, want collapsed trend-details", got)
	}
	if got.Key != "chart:example/app:ci" || got.FocusKey != "chart:example/app:ci" {
		t.Errorf("key = %q focus = %q, want chart:example/app:ci", got.Key, got.FocusKey)
	}
	if got.Summary != "Data table" {
		t.Errorf("summary = %q, want Data table", got.Summary)
	}
	if got.Caption != "CI duration" {
		t.Errorf("caption = %q, want CI duration", got.Caption)
	}
	wantHeaders := []string{"Date", "Median", "Median (seconds)", "Count"}
	if fmt.Sprint(got.Headers) != fmt.Sprint(wantHeaders) {
		t.Errorf("headers = %v, want %v", got.Headers, wantHeaders)
	}
	wantRows := [][]string{
		{"2026-12-15", "5 minutes", "300", "3"},
		{"2026-12-16", "10 minutes", "120,000", "1"},
	}
	if fmt.Sprint(got.Rows) != fmt.Sprint(wantRows) {
		t.Errorf("rows = %v, want %v", got.Rows, wantRows)
	}
	if !got.TableScroll {
		t.Error("table is not wrapped in .table-scroll")
	}

	styleExpr := `(async () => {
  const { dataTable } = await import("/trend.js");
  const details = dataTable(["Date", "Value"], [["2026-12-15", "1"]], "Duration", "chart:key");
  return [details, ...details.querySelectorAll("*")].filter((node) => node.hasAttribute("style")).map((node) => node.tagName);
})()`
	if styles := evalValue[[]string](t, ctx, styleExpr); len(styles) > 0 {
		t.Errorf("data table has inline style attributes: %v", styles)
	}

	noKeyExpr := `(async () => {
  const { dataTable } = await import("/trend.js");
  const details = dataTable([], [], "");
  const summary = details.querySelector("summary");
  return {
    tag: details.tagName, className: details.className, open: details.open,
    key: details.dataset.key ?? "", focusKey: summary.dataset.focusKey ?? "",
    summary: summary.textContent, caption: details.querySelector("caption")?.textContent ?? "",
    headers: [], headerScope: [], rows: [], tableScroll: true, emptyNull: false,
  };
})()`
	noKey := evalValue[trendDetailsInspect](t, ctx, noKeyExpr)
	if noKey.Key != "" || noKey.FocusKey != "" {
		t.Errorf("empty key produced key=%q focus=%q", noKey.Key, noKey.FocusKey)
	}
	if noKey.Summary != "Data table" || noKey.Caption != "Data table" {
		t.Errorf("summary=%q caption=%q, want Data table defaults", noKey.Summary, noKey.Caption)
	}
}

type barPathInspect struct {
	D      string  `json:"d"`
	Date   string  `json:"date"`
	Value  string  `json:"value"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type barHitInspect struct {
	X       string `json:"x"`
	Y       string `json:"y"`
	Width   string `json:"width"`
	Height  string `json:"height"`
	Date    string `json:"date"`
	Value   string `json:"value"`
	Label   string `json:"label"`
	Tooltip string `json:"tooltip"`
	Title   string `json:"title"`
	AnchorY string `json:"anchorY"`
}

type barInspect struct {
	Tag        string           `json:"tag"`
	NS         string           `json:"ns"`
	ClassName  string           `json:"className"`
	AriaLabel  string           `json:"ariaLabel"`
	Title      string           `json:"title"`
	ViewBox    string           `json:"viewBox"`
	Paths      []barPathInspect `json:"paths"`
	Hits       []barHitInspect  `json:"hits"`
	Texts      []string         `json:"texts"`
	MaxLabel   string           `json:"maxLabel"`
	AxisY1     string           `json:"axisY1"`
	StyleAttrs []string         `json:"styleAttrs"`
	PaintAttrs []trendPaintAttr `json:"paintAttrs"`
	Outer      string           `json:"outer"`
}

func barChartExpr(t *testing.T, points []trendPoint, label string, options map[string]any) string {
	t.Helper()
	pointsJSON := mustJSON(t, points)
	labelJSON := mustJSON(t, label)
	if options == nil {
		options = map[string]any{}
	}
	optsJSON := mustJSON(t, options)
	return fmt.Sprintf(`(async () => {
  const { barChart } = await import("/trend.js");
  const svg = barChart(%s, %s, undefined, %s);
  const host = document.createElement("div");
  host.className = "chart";
  host.append(svg);
  document.querySelector("main").replaceChildren(host);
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
  const firstTitle = Array.from(svg.children).find((node) => node.tagName === "title");
  const axis = svg.querySelector(".trend-axis");
  return {
    tag: svg.tagName,
    ns: svg.namespaceURI,
    className: svg.getAttribute("class") ?? "",
    ariaLabel: svg.getAttribute("aria-label") ?? "",
    title: firstTitle ? firstTitle.textContent : "",
    viewBox: svg.getAttribute("viewBox") ?? "",
    paths: Array.from(svg.querySelectorAll("path.chart-bar")).map((node) => {
      const box = node.getBBox();
      return { d: node.getAttribute("d") ?? "", date: node.getAttribute("data-date") ?? "",
        value: node.getAttribute("data-value") ?? "", x: box.x, y: box.y, width: box.width, height: box.height };
    }),
    hits: Array.from(svg.querySelectorAll("rect.bar-hit")).map((node) => {
      const title = node.querySelector("title");
      return { x: node.getAttribute("x") ?? "", y: node.getAttribute("y") ?? "",
        width: node.getAttribute("width") ?? "", height: node.getAttribute("height") ?? "",
        date: node.getAttribute("data-date") ?? "", value: node.getAttribute("data-value") ?? "",
        label: node.getAttribute("data-label") ?? "", tooltip: node.getAttribute("data-tooltip") ?? "",
        title: title ? title.textContent : "", anchorY: node.getAttribute("data-anchor-y") ?? "" };
    }),
    texts: Array.from(svg.querySelectorAll("text")).map((node) => node.textContent),
    maxLabel: svg.querySelector(".trend-max-label")?.textContent ?? "",
    axisY1: axis ? (axis.getAttribute("y1") ?? "") : "",
    styleAttrs: styleAttrs,
    paintAttrs: paintAttrs,
    outer: svg.outerHTML,
  };
})()`, pointsJSON, labelJSON, optsJSON)
}

// TestTrendBarChart checks vertical bar geometry, rounded data ends, baseline, zero and empty states and hit data.
func TestTrendBarChart(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	points := []trendPoint{
		{Date: "2026-12-14", Value: 10},
		{Date: "2026-12-15", Value: 20},
		{Date: "2026-12-16", Value: 5},
	}
	got := evalValue[barInspect](t, ctx, barChartExpr(t, points, "Returns", nil))
	if got.Tag != "svg" || got.NS != "http://www.w3.org/2000/svg" || !strings.Contains(got.ClassName, "bar-chart") {
		t.Errorf("root = %s/%s class %q, want SVG bar-chart", got.Tag, got.NS, got.ClassName)
	}
	if got.AriaLabel == "" || got.Title == "" || !strings.Contains(got.AriaLabel, "Returns") ||
		!strings.Contains(got.AriaLabel, "2026-12-14 to 2026-12-16") ||
		!strings.Contains(got.AriaLabel, "latest value 5") {
		t.Errorf("aria-label = %q title = %q, want label, range and latest value", got.AriaLabel, got.Title)
	}
	if len(got.Paths) != 3 || len(got.Hits) != 3 {
		t.Fatalf("paths = %d hits = %d, want 3 each", len(got.Paths), len(got.Hits))
	}
	for i, path := range got.Paths {
		if !strings.Contains(path.D, "Q") {
			t.Errorf("bar %d path %q has no rounded data end", i, path.D)
		}
		if path.Width <= 0 || path.Width > 24.01 {
			t.Errorf("bar %d width = %v, want at most 24", i, path.Width)
		}
		if path.Date != points[i].Date || path.Value != fmt.Sprint(points[i].Value) {
			t.Errorf("bar %d data = (%q, %q), want %v", i, path.Date, path.Value, points[i])
		}
		if i > 0 {
			gap := got.Paths[i].X - (got.Paths[i-1].X + got.Paths[i-1].Width)
			if gap < 2 {
				t.Errorf("gap between bars %d and %d = %v, want at least 2", i-1, i, gap)
			}
		}
	}
	if !(got.Paths[1].Y < got.Paths[0].Y && got.Paths[0].Y < got.Paths[2].Y) {
		t.Errorf("bar y positions = %v, want 20 above 10 above 5", []float64{got.Paths[1].Y, got.Paths[0].Y, got.Paths[2].Y})
	}
	baseline := parseFloatAttr(t, "line", "y1", got.AxisY1)
	if math.Abs(got.Paths[0].Y+got.Paths[0].Height-baseline) > 0.1 {
		t.Errorf("bar bottom = %v, want baseline %v", got.Paths[0].Y+got.Paths[0].Height, baseline)
	}
	if got.MaxLabel != "20" || !hasText(got.Texts, "0") {
		t.Errorf("max label = %q texts = %v, want 20 and 0 baseline", got.MaxLabel, got.Texts)
	}
	for i, hit := range got.Hits {
		if hit.Date != points[i].Date || hit.Value != fmt.Sprint(points[i].Value) {
			t.Errorf("hit %d data = (%q, %q)", i, hit.Date, hit.Value)
		}
		wantTip := fmt.Sprintf("%s: %v", points[i].Date, points[i].Value)
		if hit.Tooltip != wantTip || hit.Title != wantTip || hit.Label != fmt.Sprint(points[i].Value) {
			t.Errorf("hit %d tooltip=%q title=%q label=%q, want %q", i, hit.Tooltip, hit.Title, hit.Label, wantTip)
		}
		anchorY := parseFloatAttr(t, "hit", "anchorY", hit.AnchorY)
		if math.Abs(anchorY-got.Paths[i].Y) > 0.5 {
			t.Errorf("hit %d anchorY = %v, want visual bar top %v", i, anchorY, got.Paths[i].Y)
		}
		parseFloatAttr(t, "hit", "x", hit.X)
		parseFloatAttr(t, "hit", "y", hit.Y)
		parseFloatAttr(t, "hit", "width", hit.Width)
		parseFloatAttr(t, "hit", "height", hit.Height)
		if h := parseFloatAttr(t, "hit", "height", hit.Height); h < 24 {
			t.Errorf("hit %d height = %v, want at least 24", i, h)
		}
	}
	if len(got.StyleAttrs) != 0 {
		t.Errorf("bar chart has inline style attributes: %v", got.StyleAttrs)
	}
	if len(got.PaintAttrs) != 0 {
		t.Errorf("bar chart hardcodes paint attributes: %v", got.PaintAttrs)
	}
	for _, bad := range []string{"NaN", "Infinity", "undefined", "null"} {
		if strings.Contains(got.Outer, bad) {
			t.Errorf("bar chart output contains %q: %s", bad, got.Outer)
		}
	}

	allZero := []trendPoint{
		{Date: "2026-12-14", Value: 0},
		{Date: "2026-12-15", Value: 0},
		{Date: "2026-12-16", Value: 0},
	}
	zeroGot := evalValue[barInspect](t, ctx, barChartExpr(t, allZero, "Returns", map[string]any{"emptyText": "No returns in the last 30 days"}))
	if !strings.Contains(zeroGot.ClassName, "bar-empty") {
		t.Errorf("all-zero class = %q, want bar-empty", zeroGot.ClassName)
	}
	if len(zeroGot.Paths) != 0 {
		t.Errorf("all-zero visible bars = %d, want 0", len(zeroGot.Paths))
	}
	if len(zeroGot.Hits) != 3 {
		t.Errorf("all-zero hits = %d, want 3 for keyboard/pointer data", len(zeroGot.Hits))
	}
	for i, hit := range zeroGot.Hits {
		if anchorY := parseFloatAttr(t, "hit", "anchorY", hit.AnchorY); anchorY <= 0 || anchorY >= 116 {
			t.Errorf("all-zero hit %d anchorY = %v, want baseline inside viewBox", i, anchorY)
		}
	}
	if zeroGot.AxisY1 == "" || !hasText(zeroGot.Texts, "0") {
		t.Errorf("all-zero chart lost zero baseline: axis=%q texts=%v", zeroGot.AxisY1, zeroGot.Texts)
	}
	if !containsText(zeroGot.Texts, "No returns in the last 30 days") {
		t.Errorf("all-zero texts = %v, want empty text", zeroGot.Texts)
	}
	if !strings.Contains(zeroGot.AriaLabel, "No returns in the last 30 days") || !strings.Contains(zeroGot.AriaLabel, "latest value 0") {
		t.Errorf("all-zero aria-label = %q, want latest value and empty text", zeroGot.AriaLabel)
	}

	withGap := []trendPoint{
		{Date: "2026-12-14", Value: 2},
		{Date: "2026-12-15", Value: nil},
		{Date: "2026-12-16", Value: 4},
	}
	gapGot := evalValue[barInspect](t, ctx, barChartExpr(t, withGap, "Returns", nil))
	if len(gapGot.Paths) != 2 || len(gapGot.Hits) != 2 {
		t.Errorf("null-day bars=%d hits=%d, want 2 each", len(gapGot.Paths), len(gapGot.Hits))
	}
	for _, hit := range gapGot.Hits {
		if hit.Date == "2026-12-15" {
			t.Error("null day received a bar hit")
		}
	}
}

type trendTooltipLayout struct {
	Hidden         bool   `json:"hidden"`
	Text           string `json:"text"`
	Within         bool   `json:"within"`
	OverlapsLabels bool   `json:"overlapsLabels"`
	Labels         int    `json:"labels"`
}

type trendTooltipLayouts struct {
	Bar  []trendTooltipLayout `json:"bar"`
	Rows []trendTooltipLayout `json:"rows"`
}

// TestTrendTooltipClearOfLabels checks that bar chart and bar row tooltips stay
// inside their plot and do not overlap axis, maximum, date or row labels.
func TestTrendTooltipClearOfLabels(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 800)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
	got := evalValue[trendTooltipLayouts](t, ctx, `(async () => {
  const { barChart, comparisonBars } = await import("/trend.js");
  const host = document.createElement("article");
  host.className = "item stats";
  const makePlot = (node) => {
    const figure = document.createElement("figure");
    figure.className = "stat-chart";
    const plot = document.createElement("div");
    plot.className = "chart-plot";
    plot.tabIndex = 0;
    plot.append(node);
    figure.append(plot);
    return { figure, plot };
  };
  const bar = makePlot(barChart([
    { date: "2026-12-14", value: 10 },
    { date: "2026-12-15", value: 20 },
    { date: "2026-12-16", value: 5 },
  ], "Returns"));
  const rows = makePlot(comparisonBars([
    { label: "Unit (In progress → Submitted)", value: 1200, display: "median 1 hour · 12 times" },
    { label: "Unit (Submitted → Approved)", value: 900, display: "median 30 minutes · 8 times" },
  ]));
  host.append(bar.figure, rows.figure);
  document.querySelector("main").replaceChildren(host);
  const overlaps = (a, b) => a.left < b.right - 0.5 && b.left < a.right - 0.5 &&
    a.top < b.bottom - 0.5 && b.top < a.bottom - 0.5;
  const measure = (plot, point) => {
    point.dispatchEvent(new PointerEvent("pointerover", { bubbles: true }));
    const tooltip = plot.querySelector(":scope > .chart-tooltip");
    const plotRect = plot.getBoundingClientRect();
    const tipRect = tooltip ? tooltip.getBoundingClientRect() : null;
    const labels = Array.from(plot.querySelectorAll(
      ".trend-label,.chart-empty,.bar-label,.bar-value,.bar-details,.chart-group-title",
    )).filter((node) => {
      const rect = node.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0;
    });
    const result = {
      hidden: tooltip ? tooltip.hidden : true,
      text: tooltip ? tooltip.textContent : "",
      within: Boolean(plotRect && tipRect && tooltip && !tooltip.hidden &&
        tipRect.left >= plotRect.left - 1 && tipRect.right <= plotRect.right + 1 &&
        tipRect.top >= plotRect.top - 1 && tipRect.bottom <= plotRect.bottom + 1),
      overlapsLabels: Boolean(tipRect && tooltip && !tooltip.hidden &&
        labels.some((node) => overlaps(tipRect, node.getBoundingClientRect()))),
      labels: labels.length,
    };
    point.dispatchEvent(new PointerEvent("pointerout", { bubbles: true, relatedTarget: null }));
    return result;
  };
  return {
    bar: Array.from(bar.plot.querySelectorAll("[data-point]")).map((point) => measure(bar.plot, point)),
    rows: Array.from(rows.plot.querySelectorAll("[data-point]")).map((point) => measure(rows.plot, point)),
  };
})()`)
	if len(got.Bar) != 3 {
		t.Fatalf("bar tooltip results = %d, want 3", len(got.Bar))
	}
	for i, tip := range got.Bar {
		if tip.Hidden || tip.Text == "" || !tip.Within || tip.OverlapsLabels || tip.Labels == 0 {
			t.Errorf("bar tooltip %d = %+v, want visible, inside plot, clear of labels", i, tip)
		}
	}
	if len(got.Rows) != 2 {
		t.Fatalf("row tooltip results = %d, want 2", len(got.Rows))
	}
	for i, tip := range got.Rows {
		if tip.Hidden || tip.Text == "" || !tip.Within || tip.OverlapsLabels || tip.Labels == 0 {
			t.Errorf("row tooltip %d = %+v, want visible, inside plot, clear of labels", i, tip)
		}
	}
}

func containsText(texts []string, want string) bool {
	for _, text := range texts {
		if strings.Contains(text, want) {
			return true
		}
	}
	return false
}

type barRowInspect struct {
	ClassName string `json:"className"`
	Label     string `json:"label"`
	Value     string `json:"value"`
	Exact     string `json:"exact"`
	Share     string `json:"share"`
	Tooltip   string `json:"tooltip"`
	LabelText string `json:"labelText"`
	ValueText string `json:"valueText"`
	MetaText  string `json:"metaText"`
	ExactText string `json:"exactText"`
	ShareText string `json:"shareText"`
	HasTrack  bool   `json:"hasTrack"`
	Graphic   string `json:"graphic"`
	BarTag    string `json:"barTag"`
	BarWidth  string `json:"barWidth"`
	BarClass  string `json:"barClass"`
}

type barListInspect struct {
	Tag        string          `json:"tag"`
	ClassName  string          `json:"className"`
	LabelWrap  string          `json:"labelWrap"`
	Rows       []barRowInspect `json:"rows"`
	EmptyTexts []string        `json:"emptyTexts"`
	StyleAttrs []string        `json:"styleAttrs"`
	Outer      string          `json:"outer"`
}

func barListExpr(t *testing.T, primitive string, items any, options map[string]any) string {
	t.Helper()
	itemsJSON := mustJSON(t, items)
	if options == nil {
		options = map[string]any{}
	}
	optsJSON := mustJSON(t, options)
	return fmt.Sprintf(`(async () => {
  const mod = await import("/trend.js");
  const container = mod.%s(%s, %s);
  const host = document.createElement("div");
  host.append(container);
  document.querySelector("main").replaceChildren(host);
  const all = [container, ...container.querySelectorAll("*")];
  const styleAttrs = all.filter((node) => node.hasAttribute("style")).map((node) => node.tagName);
  const firstLabel = container.querySelector(".bar-label");
  return {
    tag: container.tagName,
    className: container.className,
    labelWrap: firstLabel ? getComputedStyle(firstLabel).overflowWrap : "",
    rows: Array.from(container.querySelectorAll(".bar-row")).map((row) => ({
      className: row.className,
      label: row.dataset.label ?? "",
      value: row.dataset.value ?? "",
      exact: row.dataset.exact ?? "",
      share: row.dataset.share ?? "",
      tooltip: row.dataset.tooltip ?? "",
      labelText: row.querySelector(".bar-label")?.textContent ?? "",
      valueText: row.querySelector(".bar-value")?.textContent ?? "",
      metaText: row.querySelector(".bar-meta")?.textContent ?? "",
      exactText: row.querySelector(".bar-exact")?.textContent ?? "",
      shareText: row.querySelector(".bar-share")?.textContent ?? "",
      hasTrack: row.querySelector(".bar-track") !== null,
      graphic: row.querySelector(".bar-graphic")?.tagName ?? "",
      barTag: row.querySelector(".bar-graphic .chart-bar")?.tagName ?? "",
      barWidth: row.querySelector(".bar-graphic .chart-bar")?.getAttribute("width") ?? "",
      barClass: row.querySelector(".bar-graphic .chart-bar")?.getAttribute("class") ?? "",
    })),
    emptyTexts: Array.from(container.querySelectorAll(".chart-empty")).map((node) => node.textContent),
    styleAttrs: styleAttrs,
    outer: container.outerHTML,
  };
})()`, primitive, itemsJSON, optsJSON)
}

// TestTrendComparisonBars checks horizontal comparison rows, ratios, wrapping labels, data attributes and empty state.
func TestTrendComparisonBars(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	items := []map[string]any{
		{"label": "Unit (In progress → Submitted)", "value": 300, "display": "median 5 minutes · 2 times", "exact": "300 seconds"},
		{"label": "Task (Queued → Started)", "value": 150, "display": "median 2 minutes · 1 time"},
		{"label": "Negative", "value": -5},
		{"label": "Malformed", "value": "bad"},
	}
	got := evalValue[barListInspect](t, ctx, barListExpr(t, "comparisonBars", items, nil))
	if got.Tag != "DIV" || !strings.Contains(got.ClassName, "comparison-bars") {
		t.Errorf("container = %s.%s, want DIV.comparison-bars", got.Tag, got.ClassName)
	}
	if got.LabelWrap != "anywhere" {
		t.Errorf("bar-label overflow-wrap = %q, want anywhere", got.LabelWrap)
	}
	if len(got.Rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(got.Rows))
	}
	wantLabels := []string{"Unit (In progress → Submitted)", "Task (Queued → Started)", "Negative", "Malformed"}
	wantWidths := []string{"240", "120", "0", "0"}
	for i, row := range got.Rows {
		if row.LabelText != wantLabels[i] || row.Label != wantLabels[i] {
			t.Errorf("row %d label = %q / %q, want %q", i, row.LabelText, row.Label, wantLabels[i])
		}
		if !strings.EqualFold(row.Graphic, "svg") || row.BarTag != "rect" || !strings.Contains(row.BarClass, "chart-bar") {
			t.Errorf("row %d graphic = %q bar = %q/%q, want SVG rect.chart-bar", i, row.Graphic, row.BarTag, row.BarClass)
		}
		if row.BarWidth != wantWidths[i] {
			t.Errorf("row %d bar width = %q, want %q", i, row.BarWidth, wantWidths[i])
		}
		if !row.HasTrack {
			t.Errorf("row %d has no .bar-track", i)
		}
	}
	if got.Rows[0].ValueText != "median 5 minutes · 2 times" || got.Rows[0].ExactText != "Exact: 300 seconds" {
		t.Errorf("row 0 visible text = %q exact = %q", got.Rows[0].ValueText, got.Rows[0].ExactText)
	}
	if got.Rows[1].ValueText != "median 2 minutes · 1 time" || got.Rows[1].ValueText == "" {
		t.Errorf("row 1 visible value = %q", got.Rows[1].ValueText)
	}
	if !strings.Contains(got.Rows[0].Tooltip, "Unit (In progress → Submitted)") ||
		!strings.Contains(got.Rows[0].Tooltip, "median 5 minutes · 2 times") ||
		!strings.Contains(got.Rows[0].Tooltip, "300 seconds") {
		t.Errorf("row 0 tooltip = %q, want label, value and exact text", got.Rows[0].Tooltip)
	}
	if got.Rows[2].Value != "0" || got.Rows[3].Value != "0" {
		t.Errorf("negative/malformed values = (%q, %q), want normalized 0", got.Rows[2].Value, got.Rows[3].Value)
	}
	if len(got.StyleAttrs) != 0 {
		t.Errorf("comparison bars have inline styles: %v", got.StyleAttrs)
	}
	for _, bad := range []string{"NaN", "Infinity", "undefined", "null"} {
		if strings.Contains(got.Outer, bad) {
			t.Errorf("comparison output contains %q: %s", bad, got.Outer)
		}
	}

	empty := evalValue[barListInspect](t, ctx, barListExpr(t, "comparisonBars", []any{}, map[string]any{"emptyText": "No completed items in the last 30 days"}))
	if len(empty.Rows) != 0 || !containsText(empty.EmptyTexts, "No completed items in the last 30 days") {
		t.Errorf("empty rows = %d texts = %v, want custom empty text", len(empty.Rows), empty.EmptyTexts)
	}
}

// TestTrendRankingBars checks descending order, tie order, compact/exact/share text, zero total and empty state.
func TestTrendRankingBars(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	items := []map[string]any{
		{"label": "Input", "value": 10000},
		{"label": "Output", "value": 30000},
		{"label": "Cache read", "value": 50000},
		{"label": "Cache creation", "value": 10000},
		{"label": "Zero", "value": 0},
	}
	got := evalValue[barListInspect](t, ctx, barListExpr(t, "rankingBars", items, nil))
	if got.Tag != "DIV" || !strings.Contains(got.ClassName, "ranking-bars") {
		t.Errorf("container = %s.%s, want DIV.ranking-bars", got.Tag, got.ClassName)
	}
	wantLabels := []string{"Cache read", "Output", "Input", "Cache creation", "Zero"}
	wantDisplay := []string{"50K", "30K", "10K", "10K", "0"}
	wantExact := []string{"Exact: 50,000", "Exact: 30,000", "Exact: 10,000", "Exact: 10,000", "Exact: 0"}
	wantShare := []string{"50.0%", "30.0%", "10.0%", "10.0%", "0.0%"}
	wantWidths := []string{"120", "72", "24", "24", "0"}
	if len(got.Rows) != len(wantLabels) {
		t.Fatalf("rows = %d, want %d", len(got.Rows), len(wantLabels))
	}
	for i, row := range got.Rows {
		if row.LabelText != wantLabels[i] {
			t.Errorf("row %d label = %q, want %q", i, row.LabelText, wantLabels[i])
		}
		if row.ValueText != wantDisplay[i] || row.ExactText != wantExact[i] || row.ShareText != wantShare[i] {
			t.Errorf("row %d texts = (%q, %q, %q), want (%q, %q, %q)",
				i, row.ValueText, row.ExactText, row.ShareText, wantDisplay[i], wantExact[i], wantShare[i])
		}
		if row.BarWidth != wantWidths[i] {
			t.Errorf("row %d bar width = %q, want %q", i, row.BarWidth, wantWidths[i])
		}
		if row.Value != strconv.Itoa(int(rowNumeric(t, items, row.Label))) {
			t.Errorf("row %d data-value = %q, want raw value", i, row.Value)
		}
		if !strings.Contains(row.Tooltip, row.LabelText) || !strings.Contains(row.Tooltip, strings.TrimPrefix(row.ExactText, "Exact: ")) ||
			!strings.Contains(row.Tooltip, row.ShareText) {
			t.Errorf("row %d tooltip = %q, want label, exact value and share", i, row.Tooltip)
		}
	}
	if len(got.StyleAttrs) != 0 {
		t.Errorf("ranking bars have inline styles: %v", got.StyleAttrs)
	}

	zeroItems := []map[string]any{
		{"label": "Input", "value": 0},
		{"label": "Output", "value": -1},
		{"label": "Cache read", "value": "bad"},
	}
	zeroGot := evalValue[barListInspect](t, ctx, barListExpr(t, "rankingBars", zeroItems, nil))
	if len(zeroGot.Rows) != 3 {
		t.Fatalf("zero total rows = %d, want 3", len(zeroGot.Rows))
	}
	for i, row := range zeroGot.Rows {
		if row.ValueText != "0" || row.ExactText != "Exact: 0" {
			t.Errorf("zero row %d value = %q exact = %q, want 0", i, row.ValueText, row.ExactText)
		}
		if row.ShareText != "" || row.Graphic != "" || row.HasTrack {
			t.Errorf("zero row %d has share=%q graphic=%q track=%v, want no share graphic or track", i, row.ShareText, row.Graphic, row.HasTrack)
		}
	}
	for _, bad := range []string{"NaN", "Infinity", "undefined", "null"} {
		if strings.Contains(zeroGot.Outer, bad) {
			t.Errorf("zero total output contains %q: %s", bad, zeroGot.Outer)
		}
	}

	empty := evalValue[barListInspect](t, ctx, barListExpr(t, "rankingBars", []any{}, map[string]any{"emptyText": "No attributed tokens in the last 30 days"}))
	if len(empty.Rows) != 0 || !containsText(empty.EmptyTexts, "No attributed tokens in the last 30 days") {
		t.Errorf("empty rows = %d texts = %v, want custom empty text", len(empty.Rows), empty.EmptyTexts)
	}
}

func rowNumeric(t *testing.T, items []map[string]any, label string) float64 {
	t.Helper()
	for _, item := range items {
		if item["label"] == label {
			switch value := item["value"].(type) {
			case int:
				return float64(value)
			case float64:
				return value
			}
		}
	}
	t.Fatalf("no numeric item labeled %q", label)
	return 0
}

type formattingInspect struct {
	CompactZero       string `json:"compactZero"`
	Compact999        string `json:"compact999"`
	Compact1000       string `json:"compact1000"`
	Compact1250       string `json:"compact1250"`
	Compact120000     string `json:"compact120000"`
	Compact1500000    string `json:"compact1500000"`
	Compact2500000000 string `json:"compact2500000000"`
	CompactString     string `json:"compactString"`
	CompactNegative   string `json:"compactNegative"`
	CompactMalformed  string `json:"compactMalformed"`
	ExactZero         string `json:"exactZero"`
	Exact999          string `json:"exact999"`
	Exact1000         string `json:"exact1000"`
	Exact120000       string `json:"exact120000"`
	Exact1500000      string `json:"exact1500000"`
	ExactNegative     string `json:"exactNegative"`
	ExactMalformed    string `json:"exactMalformed"`
	ShareHalf         string `json:"shareHalf"`
	ShareThird        string `json:"shareThird"`
	ShareTwoThirds    string `json:"shareTwoThirds"`
	ShareZero         string `json:"shareZero"`
	ShareZeroTotal    string `json:"shareZeroTotal"`
	ShareNegative     string `json:"shareNegative"`
	ShareMalformed    string `json:"shareMalformed"`
	ShareOver         string `json:"shareOver"`
}

// TestTrendFormatting checks compact, exact and share formatting including zeros, negatives and malformed values.
func TestTrendFormatting(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	expr := `(async () => {
  const { formatCompactCount, formatExactCount, formatShare } = await import("/trend.js");
  return {
    compactZero: formatCompactCount(0),
    compact999: formatCompactCount(999),
    compact1000: formatCompactCount(1000),
    compact1250: formatCompactCount(1250),
    compact120000: formatCompactCount(120000),
    compact1500000: formatCompactCount(1500000),
    compact2500000000: formatCompactCount(2500000000),
    compactString: formatCompactCount("1200"),
    compactNegative: formatCompactCount(-5),
    compactMalformed: formatCompactCount("bad"),
    exactZero: formatExactCount(0),
    exact999: formatExactCount(999),
    exact1000: formatExactCount(1000),
    exact120000: formatExactCount(120000),
    exact1500000: formatExactCount(1500000),
    exactNegative: formatExactCount(-1),
    exactMalformed: formatExactCount("bad"),
    shareHalf: formatShare(50, 100),
    shareThird: formatShare(1, 3),
    shareTwoThirds: formatShare(2, 3),
    shareZero: formatShare(0, 100),
    shareZeroTotal: formatShare(10, 0),
    shareNegative: formatShare(-5, 100),
    shareMalformed: formatShare("bad", 100),
    shareOver: formatShare(150, 100),
  };
})()`
	got := evalValue[formattingInspect](t, ctx, expr)
	checks := map[string][2]string{
		"compactZero":       {got.CompactZero, "0"},
		"compact999":        {got.Compact999, "999"},
		"compact1000":       {got.Compact1000, "1K"},
		"compact1250":       {got.Compact1250, "1.3K"},
		"compact120000":     {got.Compact120000, "120K"},
		"compact1500000":    {got.Compact1500000, "1.5M"},
		"compact2500000000": {got.Compact2500000000, "2.5B"},
		"compactString":     {got.CompactString, "1.2K"},
		"compactNegative":   {got.CompactNegative, "0"},
		"compactMalformed":  {got.CompactMalformed, "0"},
		"exactZero":         {got.ExactZero, "0"},
		"exact999":          {got.Exact999, "999"},
		"exact1000":         {got.Exact1000, "1,000"},
		"exact120000":       {got.Exact120000, "120,000"},
		"exact1500000":      {got.Exact1500000, "1,500,000"},
		"exactNegative":     {got.ExactNegative, "0"},
		"exactMalformed":    {got.ExactMalformed, "0"},
		"shareHalf":         {got.ShareHalf, "50.0%"},
		"shareThird":        {got.ShareThird, "33.3%"},
		"shareTwoThirds":    {got.ShareTwoThirds, "66.7%"},
		"shareZero":         {got.ShareZero, "0.0%"},
		"shareZeroTotal":    {got.ShareZeroTotal, "0.0%"},
		"shareNegative":     {got.ShareNegative, "0.0%"},
		"shareMalformed":    {got.ShareMalformed, "0.0%"},
		"shareOver":         {got.ShareOver, "100.0%"},
	}
	for name, pair := range checks {
		if pair[0] != pair[1] {
			t.Errorf("%s = %q, want %q", name, pair[0], pair[1])
		}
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

// TestTrendMaxLabelClearOfPoints checks that in every sample line chart the maximum
// label's bounding box does not intersect any point circle's bounding box.
func TestTrendMaxLabelClearOfPoints(t *testing.T) {
	t.Parallel()
	ctx := openRenderPage(t)
	renderSample(t, ctx, "walkthrough", "example/app")
	evalValue[bool](t, ctx, `(async () => {
		for (const details of document.querySelectorAll('#stats details')) {
			details.open = true;
		}
		await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
		return true;
	})()`)
	charts := evalValue[[]chartLabelLayout](t, ctx, `Array.from(document.querySelectorAll('#stats svg.trend')).map((svg) => {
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
	Width              float64 `json:"width"`
	Height             float64 `json:"height"`
	BarHeight          float64 `json:"barHeight"`
	FontSize           float64 `json:"fontSize"`
	TextColor          string  `json:"textColor"`
	LineColor          string  `json:"lineColor"`
	PointColor         string  `json:"pointColor"`
	PointStroke        string  `json:"pointStroke"`
	Background         string  `json:"background"`
	LineStrokeWidth    string  `json:"lineStrokeWidth"`
	PointStrokeWidth   string  `json:"pointStrokeWidth"`
	PointR             string  `json:"pointR"`
	BarColor           string  `json:"barColor"`
	ComparisonBarColor string  `json:"comparisonBarColor"`
	TooltipBg          string  `json:"tooltipBg"`
	TooltipFg          string  `json:"tooltipFg"`
	Scroll             int     `json:"scrollWidth"`
	InnerWidth         int     `json:"innerWidth"`
}

const chartMetricsExpr = `(async () => {
  const { trend, barChart, comparisonBars, rankingBars } = await import("/trend.js");
  const host = document.createElement("article");
  host.className = "item stats";
  const chart = document.createElement("div");
  chart.className = "chart";
  const plot = document.createElement("div");
  plot.className = "chart-plot";
  const svg = trend([
    { date: "2026-12-15", value: 10 },
    { date: "2026-12-16", value: 20 },
    { date: "2026-12-17", value: 5 },
  ], "CI duration");
  const bar = barChart([
    { date: "2026-12-15", value: 10 },
    { date: "2026-12-16", value: 20 },
    { date: "2026-12-17", value: 5 },
  ], "Returns");
  chart.append(svg);
  const tooltip = document.createElement("div");
  tooltip.className = "chart-tooltip";
  tooltip.textContent = "2026-12-16: 20";
  plot.append(bar, tooltip);
  const cmp = comparisonBars([
    { label: "Unit (" + "x".repeat(120) + " → Submitted)", value: 300, display: "median 5 minutes · 2 times" },
    { label: "Task (Queued → Started)", value: 150, display: "median 2 minutes · 1 time" },
  ]);
  const rank = rankingBars([
    { label: "Input", value: 120000 },
    { label: "Output", value: 60000 },
  ]);
  const figure = document.createElement("figure");
  figure.className = "stat-chart";
  figure.append(plot, cmp, rank);
  host.append(chart, figure);
  const main = document.querySelector("main");
  main.replaceChildren(host);
  const label = svg.querySelector(".trend-label");
  const line = svg.querySelector(".trend-line");
  const point = svg.querySelector(".trend-point");
  const barRect = bar.querySelector(".chart-bar");
  const cmpRect = cmp.querySelector(".chart-bar");
  const rect = svg.getBoundingClientRect();
  const barRectBox = bar.getBoundingClientRect();
  const scale = rect.width / 320;
  const labelStyle = getComputedStyle(label);
  const lineStyle = getComputedStyle(line);
  const pointStyle = getComputedStyle(point);
  const tooltipStyle = getComputedStyle(tooltip);
  return {
    width: rect.width,
    height: rect.height,
    barHeight: barRectBox.height,
    fontSize: parseFloat(labelStyle.fontSize) * scale,
    textColor: labelStyle.fill,
    lineColor: lineStyle.stroke,
    pointColor: pointStyle.fill,
    pointStroke: pointStyle.stroke,
    background: getComputedStyle(host).backgroundColor,
    lineStrokeWidth: lineStyle.strokeWidth,
    pointStrokeWidth: pointStyle.strokeWidth,
    pointR: point.getAttribute("r") ?? "",
    barColor: getComputedStyle(barRect).fill,
    comparisonBarColor: getComputedStyle(cmpRect).fill,
    tooltipBg: tooltipStyle.backgroundColor,
    tooltipFg: tooltipStyle.color,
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

func emulateMotion(t *testing.T, ctx context.Context, value string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: value}},
		})
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("emulate reduced motion %s: %v", value, err)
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

// TestTrendLayoutAndColors checks chart sizing, responsive width, marker sizing and contrast
// of text, lines, points, bars and tooltips in light and dark schemes.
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

	if light.TextColor == dark.TextColor || light.LineColor == dark.LineColor ||
		light.BarColor == dark.BarColor || light.TooltipBg == dark.TooltipBg || light.TooltipFg == dark.TooltipFg {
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
		if ratio := contrastRatio(parseRGB(t, m.BarColor), background); ratio < 3 {
			t.Errorf("%s bar contrast = %.2f, want at least 3", name, ratio)
		}
		if ratio := contrastRatio(parseRGB(t, m.ComparisonBarColor), background); ratio < 3 {
			t.Errorf("%s comparison bar contrast = %.2f, want at least 3", name, ratio)
		}
		if ratio := contrastRatio(parseRGB(t, m.TooltipFg), parseRGB(t, m.TooltipBg)); ratio < 4.5 {
			t.Errorf("%s tooltip contrast = %.2f, want at least 4.5", name, ratio)
		}
		if parseRGB(t, m.PointStroke) != background {
			t.Errorf("%s point stroke = %s, want background %s", name, m.PointStroke, m.Background)
		}
		if m.LineStrokeWidth != "2px" || m.PointStrokeWidth != "2px" {
			t.Errorf("%s stroke widths = line %q point %q, want 2px", name, m.LineStrokeWidth, m.PointStrokeWidth)
		}
		if m.PointR != "4" {
			t.Errorf("%s point radius = %q, want 4", name, m.PointR)
		}
		if m.Width > 1280 || m.Height > 120 || m.BarHeight > 120 {
			t.Errorf("%s chart size = %.1fx%.1f bar height %.1f, want height at most 120", name, m.Width, m.Height, m.BarHeight)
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
	if narrow.Height > 120 || narrow.BarHeight > 120 {
		t.Errorf("narrow chart height = %.1f bar height %.1f, want at most 120", narrow.Height, narrow.BarHeight)
	}
}

type motionInspect struct {
	PointAnimation  string `json:"pointAnimation"`
	PointTransition string `json:"pointTransition"`
	RowAnimation    string `json:"rowAnimation"`
	RowTransition   string `json:"rowTransition"`
	OverflowX       string `json:"overflowX"`
	OverflowWrap    string `json:"overflowWrap"`
	Media           string `json:"media"`
}

const motionExpr = `(async () => {
  const { trend, barChart, comparisonBars, rankingBars, dataTable } = await import("/trend.js");
  const host = document.createElement("article");
  host.className = "item stats";
  const figure = document.createElement("figure");
  figure.className = "stat-chart";
  const plot = document.createElement("div");
  plot.className = "chart-plot";
  plot.append(
    trend([
      { date: "2026-12-15", value: 10 },
      { date: "2026-12-16", value: 20 },
    ], "Duration"),
    barChart([
      { date: "2026-12-15", value: 10 },
      { date: "2026-12-16", value: 20 },
    ], "Returns"),
  );
  figure.append(
    plot,
    comparisonBars([{ label: "Unit " + "x".repeat(80), value: 10 }]),
    rankingBars([{ label: "Input", value: 10 }]),
    dataTable(["Date", "Value"], [["2026-12-16", "1"]], "Duration", "chart:test"),
  );
  host.append(figure);
  document.querySelector("main").replaceChildren(host);
  const pointStyle = getComputedStyle(host.querySelector(".trend-point"));
  const rowStyle = getComputedStyle(host.querySelector(".bar-row"));
  const scroller = host.querySelector(".table-scroll");
  const label = host.querySelector(".bar-label");
  const media = [];
  for (const sheet of document.styleSheets) {
    try {
      for (const rule of sheet.cssRules) {
        if (rule.conditionText && (rule.conditionText.includes("prefers-reduced-motion") ||
          rule.conditionText.includes("forced-colors"))) {
          media.push(rule.conditionText);
        }
      }
    } catch (error) {}
  }
  return {
    pointAnimation: pointStyle.animationName,
    pointTransition: pointStyle.transitionDuration,
    rowAnimation: rowStyle.animationName,
    rowTransition: rowStyle.transitionDuration,
    overflowX: getComputedStyle(scroller).overflowX,
    overflowWrap: getComputedStyle(label).overflowWrap,
    media: media.join(" | "),
  };
})()`

// TestTrendReducedMotionAndStyles checks reduced-motion behavior, table scrolling, label wrapping and CSS media rules.
func TestTrendReducedMotionAndStyles(t *testing.T) {
	t.Parallel()
	ctx, _ := openTrendPage(t)
	emulateMotion(t, ctx, "no-preference")
	preferred := evalValue[motionInspect](t, ctx, motionExpr)
	if preferred.PointAnimation != "none" || preferred.RowAnimation != "none" {
		t.Errorf("animations should not play by default: point=%q row=%q", preferred.PointAnimation, preferred.RowAnimation)
	}
	if !strings.Contains(preferred.PointTransition, "0.12s") || !strings.Contains(preferred.RowTransition, "0.12s") {
		t.Errorf("no-preference transitions = point %q row %q, want 0.12s", preferred.PointTransition, preferred.RowTransition)
	}
	if preferred.OverflowX != "auto" {
		t.Errorf("table-scroll overflow-x = %q, want auto", preferred.OverflowX)
	}
	if preferred.OverflowWrap != "anywhere" {
		t.Errorf("bar-label overflow-wrap = %q, want anywhere", preferred.OverflowWrap)
	}
	if !strings.Contains(preferred.Media, "prefers-reduced-motion") || !strings.Contains(preferred.Media, "forced-colors") {
		t.Errorf("chart media rules = %q, want reduced-motion and forced-colors rules", preferred.Media)
	}

	emulateMotion(t, ctx, "reduce")
	reduced := evalValue[motionInspect](t, ctx, motionExpr)
	if reduced.PointAnimation != "none" || reduced.RowAnimation != "none" {
		t.Errorf("reduced-motion animations = point %q row %q, want none", reduced.PointAnimation, reduced.RowAnimation)
	}
	for name, duration := range map[string]string{"point": reduced.PointTransition, "row": reduced.RowTransition} {
		if !allZeroDurations(duration) {
			t.Errorf("reduced-motion %s transition = %q, want 0s", name, duration)
		}
	}
}

func allZeroDurations(value string) bool {
	for _, part := range strings.Split(value, ",") {
		if strings.TrimSpace(part) != "0s" {
			return false
		}
	}
	return true
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(data)
}
