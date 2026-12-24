package dashboard

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

const redesignCSPCaptureSource = `(() => {
  window.__cspViolations = [];
  document.addEventListener("securitypolicyviolation", (event) => {
    window.__cspViolations.push({
      violatedDirective: String(event.violatedDirective || ""),
      blockedURI: String(event.blockedURI || ""),
      sourceFile: String(event.sourceFile || ""),
      lineNumber: Number(event.lineNumber || 0),
    });
  });
})();`

type redesignCSPViolation struct {
	ViolatedDirective string `json:"violatedDirective"`
	BlockedURI        string `json:"blockedURI"`
	SourceFile        string `json:"sourceFile"`
	LineNumber        int    `json:"lineNumber"`
}

func openRedesignModulePage(t *testing.T, timezone string) context.Context {
	t.Helper()
	base := serveRedesignTestPage(t, nil)
	ctx := browser.New(t, browser.WithManualTimers())
	if err := chromedp.Do(ctx,
		installPersistentConsoleErrorCapture(),
		redesignAddInitScript(redesignCSPCaptureSource),
	); err != nil {
		t.Fatalf("failed to install redesign page scripts: %v", err)
	}
	setHomepageBrowserTimezone(t, ctx, timezone)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/redesign/")); err != nil {
		t.Fatalf("failed to open redesign page: %v", err)
	}
	waitAppCondition(t, ctx, `(() => {
		if (document.readyState !== "complete") return false;
		if (!document.getElementById("content")) return false;
		if (!document.querySelector("#views a[data-view]")) return false;
		const status = document.getElementById("status");
		return Boolean(status && status.dataset.state && status.dataset.state !== "loading");
	})()`)
	settleAppFrames(t, ctx)
	return ctx
}

type redesignCleanCaptureSnapshot struct {
	Initialized bool                   `json:"initialized"`
	Violations  []redesignCSPViolation `json:"violations"`
	Errors      []string               `json:"errors"`
}

func readRedesignCleanCapture(t *testing.T, ctx context.Context) redesignCleanCaptureSnapshot {
	t.Helper()
	return homepageEval[redesignCleanCaptureSnapshot](t, ctx, `(() => {
		const csp = window.__cspViolations;
		const errors = window.__appConsoleErrors;
		return {
			initialized: Array.isArray(csp) && Array.isArray(errors),
			violations: Array.isArray(csp) ? csp.slice() : [],
			errors: Array.isArray(errors) ? errors.slice() : [],
		};
	})()`)
}

type redesignCleanReporter interface {
	Helper()
	Fatal(args ...any)
	Errorf(format string, args ...any)
}

// assertRedesignCapturedClean centralizes the capture guard so both the UI and
// integration helpers reject missing capture arrays and report violations.
func assertRedesignCapturedClean(tb redesignCleanReporter, capture redesignCleanCaptureSnapshot) {
	tb.Helper()
	if !capture.Initialized {
		tb.Fatal("redesign CSP or console capture was not initialized")
		return
	}
	if len(capture.Violations) != 0 {
		tb.Errorf("Content Security Policy violations = %+v, want none", capture.Violations)
	}
	if len(capture.Errors) != 0 {
		tb.Errorf("console errors = %v, want none", capture.Errors)
	}
}

func assertRedesignClean(t *testing.T, ctx context.Context) {
	t.Helper()
	assertRedesignCapturedClean(t, readRedesignCleanCapture(t, ctx))
}

type redesignFakeCleanReporter struct {
	fatal  int
	errors int
}

func (r *redesignFakeCleanReporter) Helper() {}

func (r *redesignFakeCleanReporter) Fatal(args ...any) {
	r.fatal++
}

func (r *redesignFakeCleanReporter) Errorf(format string, args ...any) {
	r.errors++
}

func TestRedesignCleanCaptureGuard(t *testing.T) {
	t.Parallel()
	base := serveRedesignTestPage(t, nil)
	violation := redesignCSPViolation{ViolatedDirective: "script-src", BlockedURI: "inline", SourceFile: "test.js", LineNumber: 1}
	decisionCases := []struct {
		name       string
		capture    redesignCleanCaptureSnapshot
		wantFatal  int
		wantErrors int
	}{
		{name: "clean", capture: redesignCleanCaptureSnapshot{Initialized: true}},
		{name: "no arrays", capture: redesignCleanCaptureSnapshot{}, wantFatal: 1},
		{name: "console only", capture: redesignCleanCaptureSnapshot{Errors: []string{"console error"}}, wantFatal: 1},
		{name: "csp only", capture: redesignCleanCaptureSnapshot{Violations: []redesignCSPViolation{violation}}, wantFatal: 1},
		{
			name: "csp violation after init",
			capture: redesignCleanCaptureSnapshot{
				Initialized: true,
				Violations:  []redesignCSPViolation{violation},
			},
			wantErrors: 1,
		},
		{
			name: "console error after init",
			capture: redesignCleanCaptureSnapshot{
				Initialized: true,
				Errors:      []string{"console error"},
			},
			wantErrors: 1,
		},
	}
	for _, tc := range decisionCases {
		t.Run("decision "+tc.name, func(t *testing.T) {
			reporter := &redesignFakeCleanReporter{}
			assertRedesignCapturedClean(reporter, tc.capture)
			if reporter.fatal != tc.wantFatal || reporter.errors != tc.wantErrors {
				t.Fatalf("capture guard for %q = fatal %d errors %d, want fatal %d errors %d",
					tc.name, reporter.fatal, reporter.errors, tc.wantFatal, tc.wantErrors)
			}
		})
	}
	actions := []struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}{
		{name: "no capture"},
		{name: "console only", actions: []chromedp.Action[chromedp.Void]{installPersistentConsoleErrorCapture()}},
		{name: "csp only", actions: []chromedp.Action[chromedp.Void]{redesignAddInitScript(redesignCSPCaptureSource)}},
	}
	for _, tc := range actions {
		t.Run(tc.name, func(t *testing.T) {
			ctx := browser.New(t)
			if len(tc.actions) > 0 {
				if err := chromedp.Do(ctx, tc.actions...); err != nil {
					t.Fatalf("installing capture actions: %v", err)
				}
			}
			if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/redesign/")); err != nil {
				t.Fatalf("opening redesign page: %v", err)
			}
			capture := readRedesignCleanCapture(t, ctx)
			if capture.Initialized {
				t.Fatalf("capture guard reported initialized without all init markers: %+v", capture)
			}
			reporter := &redesignFakeCleanReporter{}
			assertRedesignCapturedClean(reporter, capture)
			if reporter.fatal != 1 {
				t.Fatalf("capture guard for %q did not fail on missing arrays: fatal %d errors %d",
					tc.name, reporter.fatal, reporter.errors)
			}
		})
	}
}

type redesignUIHelperNode struct {
	Tag             string   `json:"tag"`
	ID              string   `json:"id"`
	Class           string   `json:"class"`
	HiddenPresent   bool     `json:"hiddenPresent"`
	HiddenValue     string   `json:"hiddenValue"`
	DisabledPresent bool     `json:"disabledPresent"`
	Title           string   `json:"title"`
	AriaLabel       string   `json:"ariaLabel"`
	DataStage       string   `json:"dataStage"`
	DataTone        string   `json:"dataTone"`
	DataFocusKey    string   `json:"dataFocusKey"`
	DataSkipPresent bool     `json:"dataSkipPresent"`
	DataNoPresent   bool     `json:"dataNoPresent"`
	DataYesPresent  bool     `json:"dataYesPresent"`
	DataYesValue    string   `json:"dataYesValue"`
	Fill            string   `json:"fill"`
	ColorStyle      string   `json:"colorStyle"`
	OnClickAttr     bool     `json:"onClickAttr"`
	OnErrorAttr     bool     `json:"onErrorAttr"`
	Text            string   `json:"text"`
	ChildKinds      []string `json:"childKinds"`
	TextNodes       int      `json:"textNodes"`
	HasScript       bool     `json:"hasScript"`
	HasImg          bool     `json:"hasImg"`
	HasItalic       bool     `json:"hasItalic"`
	InjectedRan     bool     `json:"injectedRan"`
	Clicks          int      `json:"clicks"`
}

type redesignUIHelperResult struct {
	Exports               []string             `json:"exports"`
	Node                  redesignUIHelperNode `json:"node"`
	Img                   redesignUIHelperNode `json:"img"`
	Injected              redesignUIHelperNode `json:"injected"`
	RawNull               bool                 `json:"rawNull"`
	RawUndefined          bool                 `json:"rawUndefined"`
	RawEmpty              bool                 `json:"rawEmpty"`
	RawNowType            int                  `json:"rawNowType"`
	RawNowValue           string               `json:"rawNowValue"`
	RawZeroValue          string               `json:"rawZeroValue"`
	RawNowTranslated      bool                 `json:"rawNowTranslated"`
	IconDecorativeHidden  string               `json:"iconDecorativeHidden"`
	IconDecorativeRole    string               `json:"iconDecorativeRole"`
	IconDecorativeLabel   string               `json:"iconDecorativeLabel"`
	IconLabeledTag        string               `json:"iconLabeledTag"`
	IconLabeledRole       string               `json:"iconLabeledRole"`
	IconLabeledLabel      string               `json:"iconLabeledLabel"`
	IconLabeledHidden     bool                 `json:"iconLabeledHidden"`
	IconPathLength        int                  `json:"iconPathLength"`
	SVGTag                string               `json:"svgTag"`
	SVGNamespace          string               `json:"svgNamespace"`
	SVGCircleNamespace    string               `json:"svgCircleNamespace"`
	SVGDataRole           string               `json:"svgDataRole"`
	SVGVars               string               `json:"svgVars"`
	SVGHiddenPresent      bool                 `json:"svgHiddenPresent"`
	SVGClicks             int                  `json:"svgClicks"`
	ExplicitNow           string               `json:"explicitNow"`
	PanelRawNow           string               `json:"panelRawNow"`
	MixedAttrs            []string             `json:"mixedAttrs"`
	MixedClicks           int                  `json:"mixedClicks"`
	MixedSrcdoc           bool                 `json:"mixedSrcdoc"`
	MixedFormaction       bool                 `json:"mixedFormaction"`
	MixedHref             bool                 `json:"mixedHref"`
	MixedXlink            bool                 `json:"mixedXlink"`
	DangerSVGGlyphAttrs   []string             `json:"dangerSvgGlyphAttrs"`
	HrefSafeValue         string               `json:"hrefSafeValue"`
	StatefulHref          string               `json:"statefulHref"`
	StatefulCalls         int                  `json:"statefulCalls"`
	UnsafeStatefulPresent bool                 `json:"unsafeStatefulPresent"`
	UnsafeStatefulCalls   int                  `json:"unsafeStatefulCalls"`
	UnsafeURLAttrs        []string             `json:"unsafeUrlAttrs"`
}

type redesignUIStageEntry struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Statuses []string `json:"statuses"`
}

type redesignUIStageLabels struct {
	Queued     string `json:"queued"`
	InProgress string `json:"in-progress"`
	InReview   string `json:"in-review"`
	Ready      string `json:"ready"`
	Done       string `json:"done"`
	Other      string `json:"other"`
	Mystery    string `json:"mystery"`
}

type redesignUIPillInfo struct {
	Tag        string `json:"tag"`
	Cls        string `json:"cls"`
	Stage      string `json:"stage"`
	Tone       string `json:"tone"`
	Text       string `json:"text"`
	HasIcon    bool   `json:"hasIcon"`
	HasDot     bool   `json:"hasDot"`
	IconHidden string `json:"iconHidden"`
}

type redesignUITagInfo struct {
	Cls     string `json:"cls"`
	Tone    string `json:"tone"`
	Text    string `json:"text"`
	HasIcon bool   `json:"hasIcon"`
	Role    string `json:"role"`
	Label   string `json:"label"`
	Title   string `json:"title"`
}

type redesignUIStageResult struct {
	Stages       []redesignUIStageEntry        `json:"stages"`
	Warn         []string                      `json:"warn"`
	StageOf      map[string]string             `json:"stageOf"`
	Ranks        map[string]int                `json:"ranks"`
	StageLabelEn redesignUIStageLabels         `json:"stageLabelEn"`
	StageLabelZh redesignUIStageLabels         `json:"stageLabelZh"`
	PillsEn      map[string]redesignUIPillInfo `json:"pillsEn"`
	PillsZh      map[string]redesignUIPillInfo `json:"pillsZh"`
	MissingZh    []string                      `json:"missingZh"`
	Tag          redesignUITagInfo             `json:"tag"`
	LabelledTag  redesignUITagInfo             `json:"labelledTag"`
}

type redesignUISinceInfo struct {
	Tag      string `json:"tag"`
	Cls      string `json:"cls"`
	Datetime string `json:"datetime"`
	Title    string `json:"title"`
	Text     string `json:"text"`
}

type redesignUIFormatCase struct {
	Num            string              `json:"num"`
	NumInvalid     string              `json:"numInvalid"`
	CompactBig     string              `json:"compactBig"`
	CompactZh      string              `json:"compactZh"`
	CompactSmall   string              `json:"compactSmall"`
	Compact999     string              `json:"compact999"`
	Compact1000    string              `json:"compact1000"`
	Compact1250    string              `json:"compact1250"`
	Compact9999    string              `json:"compact9999"`
	Compact5278    string              `json:"compact5278"`
	Compact10000   string              `json:"compact10000"`
	Compact20000   string              `json:"compact20000"`
	Compact123456  string              `json:"compact123456"`
	CompactMillion string              `json:"compactMillion"`
	CompactYi      string              `json:"compactYi"`
	PluralOne      string              `json:"pluralOne"`
	PluralMany     string              `json:"pluralMany"`
	DurSeconds     string              `json:"durSeconds"`
	DurMinutes     string              `json:"durMinutes"`
	DurHourMin     string              `json:"durHourMin"`
	DurDays        string              `json:"durDays"`
	LocalDate      string              `json:"localDate"`
	LocalInvalid   string              `json:"localInvalid"`
	Abs            string              `json:"abs"`
	Clock          string              `json:"clock"`
	ParseValid     bool                `json:"parseValid"`
	ParseInvalid   bool                `json:"parseInvalid"`
	Since          redesignUISinceInfo `json:"since"`
	SinceSuffix    string              `json:"sinceSuffix"`
	SinceFallback  redesignUISinceInfo `json:"sinceFallback"`
}

type redesignUIFormatResult struct {
	En             redesignUIFormatCase `json:"en"`
	Zh             redesignUIFormatCase `json:"zh"`
	AbsSame        bool                 `json:"absSame"`
	ClockSame      bool                 `json:"clockSame"`
	SinceTitleSame bool                 `json:"sinceTitleSame"`
}

type redesignUIRefInfo struct {
	Tag              string `json:"tag"`
	Cls              string `json:"cls"`
	Text             string `json:"text"`
	Title            string `json:"title"`
	AriaLabel        string `json:"ariaLabel"`
	Href             string `json:"href"`
	Target           string `json:"target"`
	Rel              string `json:"rel"`
	HasRepo          bool   `json:"hasRepo"`
	RepoCls          string `json:"repoCls"`
	RepoText         string `json:"repoText"`
	RepoMaxWidth     string `json:"repoMaxWidth"`
	RepoOverflow     string `json:"repoOverflow"`
	RepoTextOverflow string `json:"repoTextOverflow"`
	RepoWhiteSpace   string `json:"repoWhiteSpace"`
	RepoScrollWidth  int    `json:"repoScrollWidth"`
	RepoClientWidth  int    `json:"repoClientWidth"`
}

type redesignUIIssueResult struct {
	HrefValid    string            `json:"hrefValid"`
	HrefInvalid  []string          `json:"hrefInvalid"`
	Labels       map[string]string `json:"labels"`
	Single       redesignUIRefInfo `json:"single"`
	Multi        redesignUIRefInfo `json:"multi"`
	Long         redesignUIRefInfo `json:"long"`
	Invalid      redesignUIRefInfo `json:"invalid"`
	Unlinked     redesignUIRefInfo `json:"unlinked"`
	ScopedSame   redesignUIRefInfo `json:"scopedSame"`
	ScopedCross  redesignUIRefInfo `json:"scopedCross"`
	ParentClicks int               `json:"parentClicks"`
}

type redesignUISegmentInfo struct {
	Stage string `json:"stage"`
	Title string `json:"title"`
	Share string `json:"share"`
}

type redesignUIComponentsResult struct {
	PanelTag            string                  `json:"panelTag"`
	PanelClass          string                  `json:"panelClass"`
	PanelID             string                  `json:"panelID"`
	PanelTitle          string                  `json:"panelTitle"`
	PanelCount          string                  `json:"panelCount"`
	PanelAside          string                  `json:"panelAside"`
	PanelBody           string                  `json:"panelBody"`
	PanelNoCount        bool                    `json:"panelNoCount"`
	PanelNoID           bool                    `json:"panelNoID"`
	PanelNoClass        string                  `json:"panelNoClass"`
	ElapsedText         string                  `json:"elapsedText"`
	ElapsedTitle        string                  `json:"elapsedTitle"`
	ElapsedMeterLabel   string                  `json:"elapsedMeterLabel"`
	ElapsedMeterRole    string                  `json:"elapsedMeterRole"`
	ElapsedFill         string                  `json:"elapsedFill"`
	ElapsedLong         string                  `json:"elapsedLong"`
	ElapsedMeterKids    []string                `json:"elapsedMeterKids"`
	NoUsualTitle        string                  `json:"noUsualTitle"`
	NoUsualText         string                  `json:"noUsualText"`
	NoUsualMeter        bool                    `json:"noUsualMeter"`
	NullElapsedText     string                  `json:"nullElapsedText"`
	NullElapsedClass    string                  `json:"nullElapsedClass"`
	Breakdown           string                  `json:"breakdown"`
	BreakdownEmpty      string                  `json:"breakdownEmpty"`
	ProgressLabel       string                  `json:"progressLabel"`
	ProgressRole        string                  `json:"progressRole"`
	Segments            []redesignUISegmentInfo `json:"segments"`
	ProgressEmptyLabel  string                  `json:"progressEmptyLabel"`
	ProgressEmptySegs   int                     `json:"progressEmptySegs"`
	ProgressCustomLabel string                  `json:"progressCustomLabel"`
}

type redesignUIDisclosureSnapshot struct {
	Open     bool   `json:"open"`
	State    bool   `json:"state"`
	Calls    int    `json:"calls"`
	BodyText string `json:"bodyText"`
}

type redesignUIDisclosureResult struct {
	Init struct {
		Tag          string `json:"tag"`
		Cls          string `json:"cls"`
		StateKey     string `json:"stateKey"`
		RenderKey    string `json:"renderKey"`
		SummaryCls   string `json:"summaryCls"`
		SummaryLabel string `json:"summaryLabel"`
		SummaryFocus string `json:"summaryFocus"`
		SummaryText  string `json:"summaryText"`
		HasIcon      bool   `json:"hasIcon"`
		IconHidden   string `json:"iconHidden"`
		BodyText     string `json:"bodyText"`
		Open         bool   `json:"open"`
		Calls        int    `json:"calls"`
	} `json:"initial"`
	AfterOpen  redesignUIDisclosureSnapshot `json:"afterOpen"`
	AfterClose redesignUIDisclosureSnapshot `json:"afterClose"`
	Reopen     struct {
		Open      bool   `json:"open"`
		Calls     int    `json:"calls"`
		BodyText  string `json:"bodyText"`
		StateKey  string `json:"stateKey"`
		RenderKey string `json:"renderKey"`
	} `json:"reopen"`
	ClosedInfo struct {
		Open     bool   `json:"open"`
		Calls    int    `json:"calls"`
		BodyText string `json:"bodyText"`
	} `json:"closedInfo"`
	StaticInfo struct {
		Open     bool   `json:"open"`
		BodyText string `json:"bodyText"`
	} `json:"staticInfo"`
}

type redesignUIDisclosureFocusResult struct {
	FirstOK     bool `json:"firstOk"`
	SecondOK    bool `json:"secondOk"`
	BeforeFocus struct {
		Key       string `json:"key"`
		Connected bool   `json:"connected"`
	} `json:"beforeFocus"`
	After struct {
		Key            string `json:"key"`
		Connected      bool   `json:"connected"`
		Rebuilt        bool   `json:"rebuilt"`
		SummaryRebuilt bool   `json:"summaryRebuilt"`
		SummaryKey     string `json:"summaryKey"`
		Text           string `json:"text"`
	} `json:"after"`
}

type redesignUIPagerSnapshot struct {
	Rows        []string `json:"rows"`
	HasButton   bool     `json:"hasButton"`
	ButtonClass string   `json:"buttonClass"`
	FocusKey    string   `json:"focusKey"`
	Spans       []string `json:"spans"`
	Store       int      `json:"store"`
	Children    int      `json:"children"`
	FirstSame   bool     `json:"firstSame"`
	SecondSame  bool     `json:"secondSame"`
	ButtonSame  bool     `json:"buttonSame"`
	RenderCount int      `json:"renderCount"`
	RawNow      string   `json:"rawNow"`
}

type redesignUIPagerSignatureResult struct {
	Initial struct {
		Rows   int `json:"rows"`
		Builds int `json:"builds"`
	} `json:"initial"`
	Unchanged struct {
		Rows   int `json:"rows"`
		Builds int `json:"builds"`
	} `json:"unchanged"`
	Grown struct {
		Rows   int `json:"rows"`
		Builds int `json:"builds"`
	} `json:"grown"`
	Full struct {
		Rows      int  `json:"rows"`
		Builds    int  `json:"builds"`
		HasButton bool `json:"hasButton"`
	} `json:"full"`
	Zh struct {
		Rows   int      `json:"rows"`
		Builds int      `json:"builds"`
		Spans  []string `json:"spans"`
	} `json:"zh"`
}

type redesignUIHugePager struct {
	Spans []string `json:"spans"`
	Rows  int      `json:"rows"`
}

type redesignUIPagerResult struct {
	Initial            redesignUIPagerSnapshot `json:"initial"`
	AfterClick         redesignUIPagerSnapshot `json:"afterClick"`
	AfterSecond        redesignUIPagerSnapshot `json:"afterSecond"`
	Rerender           redesignUIPagerSnapshot `json:"rerender"`
	Shorter            redesignUIPagerSnapshot `json:"shorter"`
	Empty              redesignUIPagerSnapshot `json:"empty"`
	Exhausted          redesignUIPagerSnapshot `json:"exhausted"`
	ZhBefore           redesignUIPagerSnapshot `json:"zhBefore"`
	ZhRerender         redesignUIPagerSnapshot `json:"zhRerender"`
	ZhAfterClick       redesignUIPagerSnapshot `json:"zhAfterClick"`
	HugeEn             redesignUIHugePager     `json:"hugeEn"`
	HugeZh             redesignUIHugePager     `json:"hugeZh"`
	OtherKey           int                     `json:"otherKey"`
	InitialRenderCount int                     `json:"initialRenderCount"`
}

func TestRedesignUI(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")

	t.Run("helpers and boundaries", func(t *testing.T) {
		got := homepageEval[redesignUIHelperResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("zh");
			let clicks = 0;
			let imgClicks = 0;
			let svgClicks = 0;
			const node = ui.h("div", {
				id: "helper-node",
				class: "box wide",
				hidden: true,
				disabled: false,
				title: "Now",
				"aria-label": "Now",
				data: { stage: "queued", tone: "warn", focusKey: "data-key", skip: null, no: false, yes: true },
				vars: { "--fill": "40%", color: "red", "--empty": null },
				onclick: () => { clicks += 1; },
				onerror: "window.__injected = 9",
			}, "Now", 0, "", null, false, undefined, ["arr", ui.h("b", null, "bold")], ui.raw("<i>raw</i>"));
			document.body.appendChild(node);
			node.click();
			const describe = (element) => ({
				tag: element.tagName.toLowerCase(),
				id: element.id || "",
				class: element.className || "",
				hiddenPresent: element.hasAttribute("hidden"),
				hiddenValue: element.getAttribute("hidden") || "",
				disabledPresent: element.hasAttribute("disabled"),
				title: element.getAttribute("title") || "",
				ariaLabel: element.getAttribute("aria-label") || "",
				dataStage: element.dataset ? element.dataset.stage || "" : "",
				dataTone: element.dataset ? element.dataset.tone || "" : "",
				dataFocusKey: element.dataset ? element.dataset.focusKey || "" : "",
				dataSkipPresent: Boolean(element.dataset && Object.prototype.hasOwnProperty.call(element.dataset, "skip")),
				dataNoPresent: Boolean(element.dataset && Object.prototype.hasOwnProperty.call(element.dataset, "no")),
				dataYesPresent: Boolean(element.dataset && Object.prototype.hasOwnProperty.call(element.dataset, "yes")),
				dataYesValue: element.dataset ? element.dataset.yes || "" : "",
				fill: element.style ? element.style.getPropertyValue("--fill") : "",
				colorStyle: element.style ? element.style.getPropertyValue("color") : "",
				onClickAttr: element.hasAttribute("onclick"),
				onErrorAttr: element.hasAttribute("onerror"),
				text: element.textContent || "",
				childKinds: Array.from(element.childNodes).map((child) => child.nodeType === 3 ? "#text" : child.tagName.toLowerCase()),
				textNodes: Array.from(element.childNodes).filter((child) => child.nodeType === 3).length,
				hasScript: Boolean(element.querySelector("script")),
				hasImg: Boolean(element.querySelector("img")),
				hasItalic: Boolean(element.querySelector("i")),
				injectedRan: false,
				clicks,
			});
			window.__injected = 0;
			const injected = ui.h("div", null, "<script>window.__injected = 1</script><img src=x onerror=\"window.__injected = 2\">");
			const img = ui.h("img", {
				src: "/favicon.ico",
				onerror: "window.__injected = 3",
				onclick: () => { imgClicks += 10; },
			});
			img.click();
			const rawNow = ui.raw("Now");
			const rawZero = ui.raw(0);
			const iconDecorative = ui.icon("alert");
			const iconLabeled = ui.icon("alert", "Now");
			const svg = ui.s("svg", {
				viewBox: "0 0 10 10",
				class: "glyph",
				data: { role: "test" },
				vars: { "--x": "2px" },
				hidden: true,
				onclick: () => { svgClicks += 1; },
			}, ui.s("circle", { r: 3 }));
			svg.dispatchEvent(new MouseEvent("click", { bubbles: true }));
			const panelNode = ui.panel("Now", null, "body");
			let mixedClicks = 0;
			const mixed = ui.h("div", {
				onClick: () => { mixedClicks += 1; },
				OnMouseOver: () => { mixedClicks += 100; },
				ONERROR: "window.__injected = 5",
				SRCDOC: "<script>window.__injected = 6</script>",
				FORMACTION: "javascript:window.__injected = 7",
				href: " javascript:window.__injected = 8",
				"xlink:href": "javascript:window.__injected = 9",
			}, "mixed");
			mixed.click();
			mixed.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
			const dangerSVG = ui.s("svg", {
				XLinkHref: "javascript:window.__injected = 10",
				onLoad: "window.__injected = 11",
			});
			const safeLink = ui.h("a", { href: "https://example.com/a" }, "safe");
			let statefulCalls = 0;
			const statefulURL = {
				toString() {
					statefulCalls += 1;
					return statefulCalls === 1 ? "https://example.com/stateful" : "javascript:window.__injected = 18";
				},
			};
			const statefulLink = ui.h("a", { href: statefulURL }, "stateful");
			let unsafeStatefulCalls = 0;
			const unsafeStatefulURL = {
				toString() {
					unsafeStatefulCalls += 1;
					return unsafeStatefulCalls === 1 ? "javascript:window.__injected = 19" : "https://example.com/safe";
				},
			};
			const unsafeStatefulLink = ui.h("a", { href: unsafeStatefulURL }, "unsafe stateful");
			const unsafeNodes = [
				ui.h("a", { href: ["javascript:window.__injected = 12"] }, "array javascript"),
				ui.h("a", { href: new String("vbscript:window.__injected = 13") }, "object vbscript"),
				ui.h("img", { src: ["data:text/html,<script>window.__injected = 14</script>"] }),
				ui.h("img", { src: new String("javascript:window.__injected = 15") }),
				ui.h("form", { action: ["vbscript:window.__injected = 16"] }),
				ui.h("form", { action: new String("data:text/html,window.__injected = 17") }),
			];
			const unsafeURLAttrs = [];
			for (const element of unsafeNodes) {
				for (const attr of Array.from(element.attributes)) {
					unsafeURLAttrs.push(element.tagName.toLowerCase() + ":" + attr.name + ":" + attr.value);
				}
			}
			const attrNames = (element) => Array.from(element.attributes).map((attr) => attr.name).sort();
			return {
				exports: Object.keys(ui).sort(),
				mixedAttrs: attrNames(mixed),
				mixedClicks,
				mixedSrcdoc: mixed.hasAttribute("srcdoc"),
				mixedFormaction: mixed.hasAttribute("formaction"),
				mixedHref: mixed.hasAttribute("href"),
				mixedXlink: mixed.hasAttribute("xlink:href"),
				dangerSvgGlyphAttrs: attrNames(dangerSVG),
				hrefSafeValue: safeLink.getAttribute("href") || "",
				statefulHref: statefulLink.getAttribute("href") || "",
				statefulCalls,
				unsafeStatefulPresent: unsafeStatefulLink.hasAttribute("href"),
				unsafeStatefulCalls,
				unsafeURLAttrs,
				node: describe(node),
				img: { ...describe(img), clicks: imgClicks },
				injected: { ...describe(injected), injectedRan: window.__injected !== 0, clicks: 0 },
				rawNull: ui.raw(null) === null,
				rawUndefined: ui.raw(undefined) === null,
				rawEmpty: ui.raw("") === null,
				rawNowType: rawNow ? rawNow.nodeType : 0,
				rawNowValue: rawNow ? rawNow.nodeValue : "",
				rawZeroValue: rawZero ? rawZero.nodeValue : "",
				rawNowTranslated: rawNow ? rawNow.nodeValue === "当前" : true,
				iconDecorativeHidden: iconDecorative.getAttribute("aria-hidden") || "",
				iconDecorativeRole: iconDecorative.getAttribute("role") || "",
				iconDecorativeLabel: iconDecorative.getAttribute("aria-label") || "",
				iconLabeledTag: iconLabeled.tagName,
				iconLabeledRole: iconLabeled.getAttribute("role") || "",
				iconLabeledLabel: iconLabeled.getAttribute("aria-label") || "",
				iconLabeledHidden: iconLabeled.hasAttribute("aria-hidden"),
				iconPathLength: (iconDecorative.querySelector("path")?.getAttribute("d") || "").length,
				svgTag: svg.tagName,
				svgNamespace: svg.namespaceURI,
				svgCircleNamespace: svg.firstChild.namespaceURI,
				svgDataRole: svg.dataset.role || "",
				svgVars: svg.style.getPropertyValue("--x"),
				svgHiddenPresent: svg.hasAttribute("hidden"),
				svgClicks,
				explicitNow: i18n.t("Now"),
				panelRawNow: panelNode.querySelector("h2").childNodes[0].nodeValue,
			};
		})()`)

		wantExports := []string{
			"STAGES", "WARN_STATUSES", "absTime", "breakdownText", "clockTime", "compact",
			"disclosure", "dur", "elapsedMeter", "empty", "h", "icon", "issueHref", "issueLabel",
			"localDate", "num", "pager", "panel", "parseTime", "pill", "plural", "progressBar",
			"raw", "ref", "s", "since", "stageLabel", "stageOf", "statusRank", "statusText", "tag",
			"truncate",
		}
		slices.Sort(wantExports)
		if !slices.Equal(got.Exports, wantExports) {
			t.Errorf("shared/ui.js exports = %v, want %v", got.Exports, wantExports)
		}
		n := got.Node
		if n.Tag != "div" || n.ID != "helper-node" || n.Class != "box wide" {
			t.Errorf("h node tag/id/class = %q/%q/%q", n.Tag, n.ID, n.Class)
		}
		if !n.HiddenPresent || n.HiddenValue != "" || n.DisabledPresent {
			t.Errorf("h boolean attrs = hidden %t/%q disabled %t", n.HiddenPresent, n.HiddenValue, n.DisabledPresent)
		}
		if n.Title != "Now" || n.AriaLabel != "Now" {
			t.Errorf("h text attrs = title %q aria-label %q, want raw Now", n.Title, n.AriaLabel)
		}
		if n.DataStage != "queued" || n.DataTone != "warn" || n.DataFocusKey != "data-key" {
			t.Errorf("h data attrs = stage %q tone %q focus %q", n.DataStage, n.DataTone, n.DataFocusKey)
		}
		if n.DataSkipPresent || n.DataNoPresent || !n.DataYesPresent || n.DataYesValue != "" {
			t.Errorf("h data null/false/true = skip %t no %t yes %t/%q",
				n.DataSkipPresent, n.DataNoPresent, n.DataYesPresent, n.DataYesValue)
		}
		if n.Fill != "40%" || n.ColorStyle != "" {
			t.Errorf("h vars = --fill %q color %q, want --fill only", n.Fill, n.ColorStyle)
		}
		if n.OnClickAttr || n.OnErrorAttr || n.Clicks != 1 {
			t.Errorf("h event attrs = onclick %t onerror %t clicks %d", n.OnClickAttr, n.OnErrorAttr, n.Clicks)
		}
		if n.Text != "Now0arrbold<i>raw</i>" {
			t.Errorf("h text = %q, want plain text node content", n.Text)
		}
		wantKinds := []string{"#text", "#text", "#text", "#text", "b", "#text"}
		if !slices.Equal(n.ChildKinds, wantKinds) || n.TextNodes != 5 {
			t.Errorf("h child kinds = %v text nodes %d, want %v/5", n.ChildKinds, n.TextNodes, wantKinds)
		}
		if n.HasScript || n.HasImg || n.HasItalic || got.Injected.InjectedRan || got.Injected.HasScript || got.Injected.HasImg {
			t.Errorf("h parsed injected markup: node script %t img %t i %t; injected script %t img %t ran %t",
				n.HasScript, n.HasImg, n.HasItalic, got.Injected.HasScript, got.Injected.HasImg, got.Injected.InjectedRan)
		}
		if got.Injected.Text != "<script>window.__injected = 1</script><img src=x onerror=\"window.__injected = 2\">" {
			t.Errorf("injected text = %q, want literal string", got.Injected.Text)
		}
		if got.Img.OnErrorAttr || got.Img.Clicks != 10 {
			t.Errorf("img events = onerror attr %t clicks %d", got.Img.OnErrorAttr, got.Img.Clicks)
		}
		if !got.RawNull || !got.RawUndefined || !got.RawEmpty || got.RawNowType != 3 ||
			got.RawNowValue != "Now" || got.RawZeroValue != "0" || got.RawNowTranslated {
			t.Errorf("raw result = null %t/%t/%t type %d now %q zero %q translated %t",
				got.RawNull, got.RawUndefined, got.RawEmpty, got.RawNowType,
				got.RawNowValue, got.RawZeroValue, got.RawNowTranslated)
		}
		if got.IconDecorativeHidden != "true" || got.IconDecorativeRole != "" || got.IconDecorativeLabel != "" {
			t.Errorf("decorative icon = hidden %q role %q label %q",
				got.IconDecorativeHidden, got.IconDecorativeRole, got.IconDecorativeLabel)
		}
		if got.IconLabeledTag != "svg" || got.IconLabeledRole != "img" || got.IconLabeledLabel != "Now" || got.IconLabeledHidden {
			t.Errorf("labeled icon = tag %q role %q label %q hidden %t",
				got.IconLabeledTag, got.IconLabeledRole, got.IconLabeledLabel, got.IconLabeledHidden)
		}
		if got.IconPathLength == 0 {
			t.Error("icon path is empty")
		}
		if got.SVGTag != "svg" || got.SVGNamespace != "http://www.w3.org/2000/svg" ||
			got.SVGCircleNamespace != "http://www.w3.org/2000/svg" || got.SVGDataRole != "test" ||
			got.SVGVars != "2px" || !got.SVGHiddenPresent || got.SVGClicks != 1 {
			t.Errorf("s svg = tag %q ns %q circle %q data %q vars %q hidden %t clicks %d",
				got.SVGTag, got.SVGNamespace, got.SVGCircleNamespace, got.SVGDataRole,
				got.SVGVars, got.SVGHiddenPresent, got.SVGClicks)
		}
		if got.ExplicitNow != "当前" || got.PanelRawNow != "Now" {
			t.Errorf("explicit/raw translation = %q/%q, want 当前/Now", got.ExplicitNow, got.PanelRawNow)
		}
		if len(got.MixedAttrs) != 0 || got.MixedClicks != 101 || got.MixedSrcdoc ||
			got.MixedFormaction || got.MixedHref || got.MixedXlink {
			t.Errorf("mixed-case event/dangerous attrs = attrs %v clicks %d srcdoc %t formaction %t href %t xlink %t",
				got.MixedAttrs, got.MixedClicks, got.MixedSrcdoc, got.MixedFormaction, got.MixedHref, got.MixedXlink)
		}
		if len(got.DangerSVGGlyphAttrs) != 0 {
			t.Errorf("mixed-case SVG dangerous attrs = %v, want none", got.DangerSVGGlyphAttrs)
		}
		if got.HrefSafeValue != "https://example.com/a" {
			t.Errorf("safe href = %q", got.HrefSafeValue)
		}
		if got.StatefulHref != "https://example.com/stateful" || got.StatefulCalls != 1 {
			t.Errorf("stateful href = %q calls %d, want https://example.com/stateful after one conversion",
				got.StatefulHref, got.StatefulCalls)
		}
		if got.UnsafeStatefulPresent || got.UnsafeStatefulCalls != 1 {
			t.Errorf("unsafe stateful href present %t calls %d, want blocked after one conversion",
				got.UnsafeStatefulPresent, got.UnsafeStatefulCalls)
		}
		if len(got.UnsafeURLAttrs) != 0 {
			t.Errorf("unsafe URL attrs from arrays/String objects = %v, want none", got.UnsafeURLAttrs)
		}
	})

	t.Run("stages statuses and pills", func(t *testing.T) {
		got := homepageEval[redesignUIStageResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			const allStatuses = [];
			for (const stage of ui.STAGES) {
				for (const status of stage.statuses) allStatuses.push(status);
			}
			allStatuses.push("Unknown", "Mystery");
			const stageOf = {};
			const ranks = {};
			for (const status of allStatuses) {
				stageOf[status] = ui.stageOf(status);
				ranks[status] = ui.statusRank(status);
			}
			const stages = ui.STAGES.map((stage) => ({ key: stage.key, label: stage.label, statuses: stage.statuses.slice() }));
			const warn = Array.from(ui.WARN_STATUSES).sort();
			const pillInfo = (status, extra) => {
				const node = extra ? ui.pill(status, extra) : ui.pill(status);
				const icon = node.querySelector("svg");
				return {
					tag: node.tagName.toLowerCase(),
					cls: node.className,
					stage: node.dataset.stage || "",
					tone: node.dataset.tone || "",
					text: node.textContent || "",
					hasIcon: Boolean(icon),
					hasDot: Boolean(node.querySelector(".dot")),
					iconHidden: icon ? icon.getAttribute("aria-hidden") || "" : "",
				};
			};
			i18n.setLocale("en");
			const stageLabelEn = {};
			for (const key of ["queued", "in-progress", "in-review", "ready", "done", "other", "mystery"]) {
				stageLabelEn[key] = ui.stageLabel(key);
			}
			const pillsEn = {
				dispatched: pillInfo("Dispatched"),
				returned: pillInfo("Returned"),
				withdrawn: pillInfo("Withdrawn"),
				unknown: pillInfo("Unknown"),
				empty: pillInfo(""),
				extra: pillInfo("Dispatched", "pill-bare"),
				paused: pillInfo("Paused"),
				frozen: pillInfo("Frozen"),
			};
			i18n.setLocale("zh");
			const stageLabelZh = {};
			for (const key of ["queued", "in-progress", "in-review", "ready", "done", "other"]) {
				stageLabelZh[key] = ui.stageLabel(key);
			}
			const pillsZh = {
				dispatched: pillInfo("Dispatched"),
				returned: pillInfo("Returned"),
				unboarded: pillInfo("Unboarded"),
				withdrawn: pillInfo("Withdrawn"),
				unknown: pillInfo("Unknown"),
				extra: pillInfo("Dispatched", "pill-bare"),
				paused: pillInfo("Paused"),
				frozen: pillInfo("Frozen"),
			};
			const missingZh = Array.from(i18n.missingKeys()).filter((key) => key === "Paused" || key === "Frozen");
			i18n.setLocale("en");
			const tagInfo = (node) => ({
				cls: node.className,
				tone: node.dataset.tone || "",
				text: node.textContent || "",
				hasIcon: Boolean(node.querySelector("svg")),
				role: node.getAttribute("role") || "",
				label: node.getAttribute("aria-label") || "",
				title: node.getAttribute("title") || "",
			});
			const tagNode = ui.tag("Now", "warn", "alert");
			const labelledTag = ui.tag("5× usual", "warn", "clock", { label: "Unusually long (5× usual)" });
			return {
				stages,
				warn,
				stageOf,
				ranks,
				stageLabelEn,
				stageLabelZh,
				pillsEn,
				pillsZh,
				missingZh,
				tag: tagInfo(tagNode),
				labelledTag: tagInfo(labelledTag),
			};
		})()`)

		wantStages := []redesignUIStageEntry{
			{"queued", "Queued", []string{"Dispatched", "Reopened", "Created"}},
			{"in-progress", "In progress", []string{"Returned", "In progress"}},
			{"in-review", "In review", []string{"Submitted"}},
			{"ready", "Ready to land", []string{"Boarded", "Unboarded", "Approved"}},
			{"done", "Done", []string{"Landed", "Completed", "Withdrawn"}},
		}
		if len(got.Stages) != len(wantStages) {
			t.Errorf("STAGES = %+v, want %+v", got.Stages, wantStages)
		} else {
			for i, want := range wantStages {
				stage := got.Stages[i]
				if stage.Key != want.Key || stage.Label != want.Label || !slices.Equal(stage.Statuses, want.Statuses) {
					t.Errorf("STAGES[%d] = %+v, want %+v", i, stage, want)
				}
			}
		}
		if !slices.Equal(got.Warn, []string{"Returned", "Unboarded"}) {
			t.Errorf("WARN_STATUSES = %v, want [Returned Unboarded]", got.Warn)
		}
		for _, stage := range wantStages {
			for _, status := range stage.Statuses {
				if got.StageOf[status] != stage.Key {
					t.Errorf("stageOf(%q) = %q, want %q", status, got.StageOf[status], stage.Key)
				}
			}
			ranks := make([]int, len(stage.Statuses))
			for index, status := range stage.Statuses {
				ranks[index] = got.Ranks[status]
				if got.Ranks[status] != index {
					t.Errorf("statusRank(%q) = %d, want %d", status, got.Ranks[status], index)
				}
			}
			if !slices.IsSorted(ranks) {
				t.Errorf("stage %q status ranks not ordered: %v", stage.Key, ranks)
			}
		}
		if got.StageOf["Unknown"] != "other" || got.StageOf["Mystery"] != "other" {
			t.Errorf("unknown stageOf = %q/%q, want other", got.StageOf["Unknown"], got.StageOf["Mystery"])
		}
		if got.Ranks["Mystery"] != 99 || got.Ranks["Unknown"] != 99 {
			t.Errorf("unknown statusRank = %d/%d, want 99", got.Ranks["Mystery"], got.Ranks["Unknown"])
		}
		wantLabelEn := redesignUIStageLabels{
			Queued: "Queued", InProgress: "In progress", InReview: "In review",
			Ready: "Ready to land", Done: "Done", Other: "Other", Mystery: "Other",
		}
		if got.StageLabelEn != wantLabelEn {
			t.Errorf("stageLabel en = %+v, want %+v", got.StageLabelEn, wantLabelEn)
		}
		wantLabelZh := redesignUIStageLabels{
			Queued: "排队", InProgress: "进行中", InReview: "评审中",
			Ready: "待落地", Done: "已结束", Other: "其他",
		}
		if got.StageLabelZh != wantLabelZh {
			t.Errorf("stageLabel zh = %+v, want %+v", got.StageLabelZh, wantLabelZh)
		}
		checkPill := func(label string, pill redesignUIPillInfo, wantCls, stage, tone, text string, warn bool) {
			t.Helper()
			if pill.Tag != "span" || pill.Cls != wantCls || pill.Stage != stage || pill.Tone != tone || pill.Text != text {
				t.Errorf("%s pill = %+v, want class %q stage %q tone %q text %q",
					label, pill, wantCls, stage, tone, text)
			}
			if warn && (!pill.HasIcon || pill.HasDot || pill.IconHidden != "true") {
				t.Errorf("%s warn pill must carry a decorative icon: %+v", label, pill)
			}
			if !warn && (pill.HasIcon || !pill.HasDot) {
				t.Errorf("%s normal pill must carry a dot only: %+v", label, pill)
			}
		}
		checkPill("en dispatched", got.PillsEn["dispatched"], "pill", "queued", "", "Dispatched", false)
		checkPill("en returned", got.PillsEn["returned"], "pill", "in-progress", "warn", "Returned", true)
		checkPill("en withdrawn", got.PillsEn["withdrawn"], "pill", "withdrawn", "", "Withdrawn", false)
		checkPill("en unknown", got.PillsEn["unknown"], "pill", "other", "", "Unknown", false)
		checkPill("en empty", got.PillsEn["empty"], "pill", "other", "", "Unknown", false)
		checkPill("en extra", got.PillsEn["extra"], "pill pill-bare", "queued", "", "Dispatched", false)
		checkPill("zh dispatched", got.PillsZh["dispatched"], "pill", "queued", "", "已派发", false)
		checkPill("zh returned", got.PillsZh["returned"], "pill", "in-progress", "warn", "已退回", true)
		checkPill("zh unboarded", got.PillsZh["unboarded"], "pill", "ready", "warn", "已下车", true)
		checkPill("zh withdrawn", got.PillsZh["withdrawn"], "pill", "withdrawn", "", "已撤回", false)
		checkPill("zh unknown", got.PillsZh["unknown"], "pill", "other", "", "未知", false)
		checkPill("zh extra", got.PillsZh["extra"], "pill pill-bare", "queued", "", "已派发", false)
		checkPill("en paused", got.PillsEn["paused"], "pill", "other", "", "Paused", false)
		checkPill("en frozen", got.PillsEn["frozen"], "pill", "other", "", "Frozen", false)
		checkPill("zh paused", got.PillsZh["paused"], "pill", "other", "", "Paused", false)
		checkPill("zh frozen", got.PillsZh["frozen"], "pill", "other", "", "Frozen", false)
		if len(got.MissingZh) != 0 {
			t.Errorf("pill looked up unknown statuses in the catalogue: missing keys %v", got.MissingZh)
		}
		if got.Tag.Cls != "tag" || got.Tag.Tone != "warn" || got.Tag.Text != "Now" || !got.Tag.HasIcon ||
			got.Tag.Role != "" || got.Tag.Label != "" || got.Tag.Title != "" {
			t.Errorf("tag info = %+v, want raw text with warn tone and icon and no name of its own", got.Tag)
		}
		wantLabelled := redesignUITagInfo{
			Cls: "tag", Tone: "warn", Text: "5× usual", HasIcon: true,
			Role: "img", Label: "Unusually long (5× usual)", Title: "Unusually long (5× usual)",
		}
		if got.LabelledTag != wantLabelled {
			t.Errorf("labelled tag info = %+v, want %+v", got.LabelledTag, wantLabelled)
		}
	})

	t.Run("number time formatting in en and zh", func(t *testing.T) {
		got := homepageEval[redesignUIFormatResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			const nowMs = Date.UTC(2026, 11, 23, 12, 0, 0);
			const sinceInfo = (node) => ({
				tag: node.tagName.toLowerCase(),
				cls: node.className || "",
				datetime: node.getAttribute("datetime") || "",
				title: node.getAttribute("title") || "",
				text: node.textContent || "",
			});
			const read = () => ({
				num: ui.num(1234567),
				numInvalid: ui.num(Number.NaN),
				compactBig: ui.compact(7300000000),
				compactZh: ui.compact(7290000000),
				compactSmall: ui.compact(999),
				compact999: ui.compact(999),
				compact1000: ui.compact(1000),
				compact1250: ui.compact(1250),
				compact9999: ui.compact(9999),
				compact5278: ui.compact(5278),
				compact10000: ui.compact(10000),
				compact20000: ui.compact(20000),
				compact123456: ui.compact(123456),
				compactMillion: ui.compact(1000000),
				compactYi: ui.compact(100000000),
				pluralOne: ui.plural(1, "unit", "units"),
				pluralMany: ui.plural(3, "unit", "units"),
				durSeconds: ui.dur(45),
				durMinutes: ui.dur(18 * 60),
				durHourMin: ui.dur(80 * 60),
				durDays: ui.dur(3 * 86400 + 4 * 3600),
				localDate: ui.localDate(nowMs),
				localInvalid: ui.localDate(Number.NaN),
				abs: ui.absTime(nowMs),
				clock: ui.clockTime(nowMs),
				parseValid: ui.parseTime("2026-12-23T12:00:00Z") === nowMs,
				parseInvalid: Number.isNaN(ui.parseTime("not-a-time")),
				since: sinceInfo(ui.since(nowMs - 18 * 60 * 1000, nowMs)),
				sinceSuffix: ui.since(nowMs - 18 * 60 * 1000, nowMs, { suffix: false }).textContent || "",
				sinceFallback: sinceInfo(ui.since("bad", nowMs, { fallback: "Time unknown" })),
			});
			i18n.setLocale("en");
			const en = read();
			i18n.setLocale("zh");
			const zh = read();
			return {
				en,
				zh,
				absSame: en.abs === zh.abs,
				clockSame: en.clock === zh.clock,
				sinceTitleSame: en.since.title === zh.since.title,
			};
		})()`)

		wantEn := redesignUIFormatCase{
			Num: "1,234,567", NumInvalid: "—", CompactBig: "7.3B", CompactZh: "7.3B", CompactSmall: "999",
			Compact999: "999", Compact1000: "1,000", Compact1250: "1,250", Compact9999: "9,999",
			Compact5278: "5,278", Compact10000: "10.0K", Compact20000: "20.0K", Compact123456: "123K",
			CompactMillion: "1.0M", CompactYi: "100M",
			PluralOne: "1 unit", PluralMany: "3 units",
			DurSeconds: "45s", DurMinutes: "18m", DurHourMin: "1h 20m", DurDays: "3d 4h",
			LocalDate: "Dec 23", LocalInvalid: "—",
			Abs: "2026-12-23 12:00:00 UTC+00:00", Clock: "12:00",
			ParseValid: true, ParseInvalid: true,
			Since: redesignUISinceInfo{
				Tag: "time", Datetime: "2026-12-23T11:42:00.000Z",
				Title: "2026-12-23 11:42:00 UTC+00:00", Text: "18m ago",
			},
			SinceSuffix:   "18m",
			SinceFallback: redesignUISinceInfo{Tag: "span", Cls: "muted", Text: "Time unknown"},
		}
		wantZh := redesignUIFormatCase{
			Num: "1,234,567", NumInvalid: "—", CompactBig: "73.0 亿", CompactZh: "72.9 亿", CompactSmall: "999",
			Compact999: "999", Compact1000: "1,000", Compact1250: "1,250", Compact9999: "9,999",
			Compact5278: "5,278", Compact10000: "1.0 万", Compact20000: "2.0 万", Compact123456: "12.3 万",
			CompactMillion: "100 万", CompactYi: "1.0 亿",
			PluralOne: "1 个单元", PluralMany: "3 个单元",
			DurSeconds: "45 秒", DurMinutes: "18 分钟", DurHourMin: "1 小时 20 分", DurDays: "3 天 4 小时",
			LocalDate: "12月23日", LocalInvalid: "—",
			Abs: "2026-12-23 12:00:00 UTC+00:00", Clock: "12:00",
			ParseValid: true, ParseInvalid: true,
			Since: redesignUISinceInfo{
				Tag: "time", Datetime: "2026-12-23T11:42:00.000Z",
				Title: "2026-12-23 11:42:00 UTC+00:00", Text: "18 分钟前",
			},
			SinceSuffix:   "18 分钟",
			SinceFallback: redesignUISinceInfo{Tag: "span", Cls: "muted", Text: "Time unknown"},
		}
		if got.En != wantEn {
			t.Errorf("English formatting = %+v, want %+v", got.En, wantEn)
		}
		if got.Zh != wantZh {
			t.Errorf("Chinese formatting = %+v, want %+v", got.Zh, wantZh)
		}
		if !got.AbsSame || !got.ClockSame || !got.SinceTitleSame {
			t.Errorf("absolute time changed with locale: abs %t clock %t title %t",
				got.AbsSame, got.ClockSame, got.SinceTitleSame)
		}
	})

	t.Run("issue references", func(t *testing.T) {
		got := homepageEval[redesignUIIssueResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const item = { issue: "acme/app#12", title: "Fix it" };
			const longItem = { issue: "acme/very-long-repository-name#9" };
			const invalidItem = { issue: "not-an-issue" };
			const singleCtx = { single: true };
			const scopedCtx = { single: true, project: "acme/app" };
			const multiCtx = { single: false };
			const describe = (node) => {
				const repo = node.querySelector(".ref-repo");
				const style = repo ? getComputedStyle(repo) : null;
				return {
					tag: node.tagName.toLowerCase(),
					cls: node.className || "",
					text: node.textContent || "",
					title: node.getAttribute("title") || "",
					ariaLabel: node.getAttribute("aria-label") || "",
					href: node.getAttribute("href") || "",
					target: node.getAttribute("target") || "",
					rel: node.getAttribute("rel") || "",
					hasRepo: Boolean(repo),
					repoCls: repo ? repo.className : "",
					repoText: repo ? repo.textContent || "" : "",
					repoMaxWidth: style ? style.maxWidth : "",
					repoOverflow: style ? style.overflow : "",
					repoTextOverflow: style ? style.textOverflow : "",
					repoWhiteSpace: style ? style.whiteSpace : "",
					repoScrollWidth: repo ? repo.scrollWidth : 0,
					repoClientWidth: repo ? repo.clientWidth : 0,
				};
			};
			const single = ui.ref(item, singleCtx);
			const multi = ui.ref(item, multiCtx);
			const long = ui.ref(longItem, multiCtx);
			const invalid = ui.ref(invalidItem, multiCtx);
			const unlinked = ui.ref(item, multiCtx, { link: false });
			const scopedSame = ui.ref(item, scopedCtx);
			const scopedCross = ui.ref({ issue: "acme/web#7", title: "Elsewhere" }, scopedCtx);
			document.body.appendChild(long);
			const longInfo = describe(long);
			const holder = ui.h("div", null);
			let parentClicks = 0;
			holder.addEventListener("click", () => { parentClicks += 1; });
			holder.appendChild(multi);
			document.body.appendChild(holder);
			const prevent = (event) => event.preventDefault();
			document.addEventListener("click", prevent, true);
			multi.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
			document.removeEventListener("click", prevent, true);
			holder.remove();
			long.remove();
			return {
				hrefValid: ui.issueHref("acme/app#12"),
				hrefInvalid: [ui.issueHref("bad"), ui.issueHref("acme/app#0"), ui.issueHref(""), ui.issueHref(null)],
				labels: {
					single: ui.issueLabel(item, singleCtx),
					multi: ui.issueLabel(item, multiCtx),
					long: ui.issueLabel(longItem, multiCtx),
					invalid: ui.issueLabel(invalidItem, multiCtx),
					kindId: ui.issueLabel({ kind: "unit", id: 7 }, multiCtx),
					bare: ui.issueLabel({}, multiCtx),
					scopedSame: ui.issueLabel(item, scopedCtx),
					scopedCross: ui.issueLabel({ issue: "acme/web#7" }, scopedCtx),
				},
				single: describe(single),
				multi: describe(multi),
				long: longInfo,
				invalid: describe(invalid),
				unlinked: describe(unlinked),
				scopedSame: describe(scopedSame),
				scopedCross: describe(scopedCross),
				parentClicks,
			};
		})()`)

		if got.HrefValid != "https://github.com/acme/app/issues/12" {
			t.Errorf("issueHref valid = %q", got.HrefValid)
		}
		if !slices.Equal(got.HrefInvalid, []string{"", "", "", ""}) {
			t.Errorf("issueHref invalid = %v, want empty strings", got.HrefInvalid)
		}
		wantLabels := map[string]string{
			"single": "#12", "multi": "app#12", "long": "very-long-repository-name#9",
			"invalid": "not-an-issue", "kindId": "unit 7", "bare": "item",
			"scopedSame": "#12", "scopedCross": "web#7",
		}
		for key, want := range wantLabels {
			if got.Labels[key] != want {
				t.Errorf("issueLabel(%s) = %q, want %q", key, got.Labels[key], want)
			}
		}
		wantFull := "acme/app#12 Fix it"
		if got.Single.Tag != "a" || got.Single.Cls != "ref" || got.Single.Text != "#12" ||
			got.Single.Href != "https://github.com/acme/app/issues/12" ||
			got.Single.Target != "_blank" || got.Single.Rel != "noopener" ||
			got.Single.Title != wantFull || got.Single.AriaLabel != wantFull || got.Single.HasRepo {
			t.Errorf("single ref = %+v", got.Single)
		}
		if got.Multi.Tag != "a" || got.Multi.Text != "app#12" || !got.Multi.HasRepo ||
			got.Multi.RepoCls != "ref-repo" || got.Multi.RepoText != "app" ||
			got.Multi.Title != wantFull || got.Multi.AriaLabel != wantFull ||
			got.Multi.Href != "https://github.com/acme/app/issues/12" || got.Multi.Target != "_blank" || got.Multi.Rel != "noopener" {
			t.Errorf("multi ref = %+v", got.Multi)
		}
		wantLongFull := "acme/very-long-repository-name#9"
		if got.Long.Tag != "a" || got.Long.Text != "very-long-repository-name#9" || !got.Long.HasRepo ||
			got.Long.RepoText != "very-long-repository-name" || got.Long.Title != wantLongFull || got.Long.AriaLabel != wantLongFull ||
			!strings.HasSuffix(got.Long.RepoMaxWidth, "px") || got.Long.RepoMaxWidth == "0px" || got.Long.RepoOverflow != "hidden" ||
			got.Long.RepoTextOverflow != "ellipsis" || got.Long.RepoWhiteSpace != "nowrap" ||
			got.Long.RepoScrollWidth <= got.Long.RepoClientWidth {
			t.Errorf("long ref = %+v, want .ref-repo truncated at 9ch", got.Long)
		}
		if got.Invalid.Tag != "span" || got.Invalid.Cls != "ref" || got.Invalid.Text != "not-an-issue" ||
			got.Invalid.Title != "not-an-issue" || got.Invalid.AriaLabel != "" || got.Invalid.Href != "" || got.Invalid.HasRepo {
			t.Errorf("invalid ref = %+v", got.Invalid)
		}
		if got.Unlinked.Tag != "span" || got.Unlinked.Cls != "ref" || got.Unlinked.Text != "app#12" ||
			got.Unlinked.Href != "" || got.Unlinked.Title != wantFull || !got.Unlinked.HasRepo {
			t.Errorf("unlinked ref = %+v", got.Unlinked)
		}
		if got.ScopedSame.Text != "#12" || got.ScopedSame.HasRepo ||
			got.ScopedSame.Title != wantFull || got.ScopedSame.AriaLabel != wantFull {
			t.Errorf("scoped same-project ref = %+v", got.ScopedSame)
		}
		if got.ScopedCross.Text != "web#7" || !got.ScopedCross.HasRepo ||
			got.ScopedCross.RepoText != "web" ||
			got.ScopedCross.Title != "acme/web#7 Elsewhere" ||
			got.ScopedCross.AriaLabel != "acme/web#7 Elsewhere" ||
			got.ScopedCross.Href != "https://github.com/acme/web/issues/7" {
			t.Errorf("scoped cross-project ref = %+v", got.ScopedCross)
		}
		if got.ParentClicks != 0 {
			t.Errorf("ref click bubbled to parent %d times, want 0", got.ParentClicks)
		}
	})

	t.Run("components", func(t *testing.T) {
		got := homepageEval[redesignUIComponentsResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("zh");
			const counts = { done: 2, ready: 1, "in-progress": 3, queued: 4, other: 1, withdrawn: 1 };
			const breakdown = ui.breakdownText(counts);
			const bar = ui.progressBar(counts, 12);
			const segments = Array.from(bar.querySelectorAll(".progress-seg")).map((segment) => ({
				stage: segment.dataset.stage || "",
				title: segment.getAttribute("title") || "",
				share: segment.style.getPropertyValue("--share"),
			}));
			const emptyBar = ui.progressBar({}, 0);
			const customBar = ui.progressBar(counts, 12, "Custom label");
			const meterUnit = ui.elapsedMeter({ elapsed: 120, usual: 60, long: true });
			const meter = meterUnit.querySelector(".meter");
			const noUsual = ui.elapsedMeter({ elapsed: 30, usual: 0 });
			const nullElapsed = ui.elapsedMeter({ elapsed: null });
			const panelNode = ui.panel("Now", { id: "p1", count: 1234, class: "extra", aside: "Aside" }, ui.h("p", null, "Body"));
			const panelNoCount = ui.panel("Title", null, "Body");
			return {
				panelTag: panelNode.tagName.toLowerCase(),
				panelClass: panelNode.className,
				panelID: panelNode.id,
				panelTitle: panelNode.querySelector("h2").childNodes[0].nodeValue,
				panelCount: panelNode.querySelector(".count")?.textContent || "",
				panelAside: panelNode.querySelector(".panel-aside")?.textContent || "",
				panelBody: panelNode.querySelector("p")?.textContent || "",
				panelNoCount: Boolean(panelNoCount.querySelector(".count")),
				panelNoID: panelNoCount.hasAttribute("id"),
				panelNoClass: panelNoCount.className,
				elapsedText: meterUnit.textContent || "",
				elapsedTitle: meterUnit.getAttribute("title") || "",
				elapsedMeterLabel: meter ? meter.getAttribute("aria-label") || "" : "",
				elapsedMeterRole: meter ? meter.getAttribute("role") || "" : "",
				elapsedFill: meter ? meter.style.getPropertyValue("--fill") : "",
				elapsedLong: meterUnit.dataset.long || "",
				elapsedMeterKids: meter ? Array.from(meter.children).map((child) => child.className) : [],
				noUsualTitle: noUsual.getAttribute("title") || "",
				noUsualText: noUsual.textContent || "",
				noUsualMeter: Boolean(noUsual.querySelector(".meter")),
				nullElapsedText: nullElapsed.textContent || "",
				nullElapsedClass: nullElapsed.className || "",
				breakdown,
				breakdownEmpty: ui.breakdownText({}),
				progressLabel: bar.getAttribute("aria-label") || "",
				progressRole: bar.getAttribute("role") || "",
				segments,
				progressEmptyLabel: emptyBar.getAttribute("aria-label") || "",
				progressEmptySegs: emptyBar.querySelectorAll(".progress-seg").length,
				progressCustomLabel: customBar.getAttribute("aria-label") || "",
			};
		})()`)

		if got.PanelTag != "section" || got.PanelClass != "panel extra" || got.PanelID != "p1" ||
			got.PanelTitle != "Now" || got.PanelCount != "1,234" || got.PanelAside != "Aside" || got.PanelBody != "Body" {
			t.Errorf("panel = %+v", got)
		}
		if got.PanelNoCount || got.PanelNoID || got.PanelNoClass != "panel" {
			t.Errorf("panel without options = count %t id %t class %q", got.PanelNoCount, got.PanelNoID, got.PanelNoClass)
		}
		if got.ElapsedText != "2 分钟平时 1 分钟" {
			t.Errorf("elapsed text = %q", got.ElapsedText)
		}
		if got.ElapsedTitle != got.ElapsedMeterLabel ||
			!strings.Contains(got.ElapsedMeterLabel, "2 分钟") ||
			!strings.Contains(got.ElapsedMeterLabel, "1 分钟") ||
			!strings.Contains(got.ElapsedMeterLabel, "2.0") ||
			!strings.Contains(got.ElapsedMeterLabel, "倍") {
			t.Errorf("elapsed label/title = %q / %q, want elapsed, usual and ratio", got.ElapsedMeterLabel, got.ElapsedTitle)
		}
		if got.ElapsedMeterRole != "img" || got.ElapsedFill != "40.0%" || got.ElapsedLong != "true" ||
			!slices.Equal(got.ElapsedMeterKids, []string{"meter-fill", "meter-tick"}) {
			t.Errorf("elapsed meter = role %q fill %q long %q kids %v",
				got.ElapsedMeterRole, got.ElapsedFill, got.ElapsedLong, got.ElapsedMeterKids)
		}
		if got.NoUsualTitle != "没有平时用时：这一阶段的记录不满 5 次" ||
			!strings.Contains(got.NoUsualText, "无平时用时") || got.NoUsualMeter {
			t.Errorf("no usual meter = title %q text %q meter %t", got.NoUsualTitle, got.NoUsualText, got.NoUsualMeter)
		}
		if got.NullElapsedText != "—" || got.NullElapsedClass != "muted" {
			t.Errorf("null elapsed = %q class %q", got.NullElapsedText, got.NullElapsedClass)
		}
		wantBreakdown := "2 已结束 · 1 待落地 · 3 进行中 · 4 排队 · 1 其他 · 1 已撤回"
		if got.Breakdown != wantBreakdown || got.BreakdownEmpty != "没有单元" {
			t.Errorf("breakdown = %q / empty %q, want %q/没有单元", got.Breakdown, got.BreakdownEmpty, wantBreakdown)
		}
		if got.ProgressLabel != wantBreakdown || got.ProgressRole != "img" {
			t.Errorf("progress aria = role %q label %q", got.ProgressRole, got.ProgressLabel)
		}
		wantSegments := []redesignUISegmentInfo{
			{"done", "2 已结束", "2"},
			{"ready", "1 待落地", "1"},
			{"in-progress", "3 进行中", "3"},
			{"queued", "4 排队", "4"},
			{"other", "1 其他", "1"},
			{"withdrawn", "1 已撤回", "1"},
		}
		if !slices.Equal(got.Segments, wantSegments) {
			t.Errorf("progress segments = %+v, want %+v", got.Segments, wantSegments)
		}
		if got.ProgressEmptyLabel != "没有单元" || got.ProgressEmptySegs != 0 ||
			got.ProgressCustomLabel != "Custom label" {
			t.Errorf("empty/custom progress = %q/%d/%q",
				got.ProgressEmptyLabel, got.ProgressEmptySegs, got.ProgressCustomLabel)
		}
	})

	t.Run("disclosure state", func(t *testing.T) {
		got := homepageEval[redesignUIDisclosureResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const makeStore = () => {
				const map = new Map();
				return {
					get: (key, fallback) => map.has(key) ? map.get(key) : fallback,
					set: (key, value) => map.set(key, value),
					has: (key) => map.has(key),
					delete: (key) => map.delete(key),
				};
			};
			const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
			const store = makeStore();
			let calls = 0;
			const details = ui.disclosure(store, "d1", ui.h("span", null, "Summary text"), () => {
				calls += 1;
				return ui.h("p", null, "Body text");
			}, { label: "More info", class: "extra" });
			document.body.appendChild(details);
			const summary = details.querySelector("summary");
			const icon = summary.querySelector("svg");
			const initial = {
				tag: details.tagName.toLowerCase(),
				cls: details.className,
				stateKey: details.dataset.stateKey || "",
				renderKey: details.dataset.renderKey || "",
				summaryCls: summary.className,
				summaryLabel: summary.getAttribute("aria-label") || "",
				summaryFocus: summary.getAttribute("data-focus-key") || "",
				summaryText: summary.textContent || "",
				hasIcon: Boolean(icon),
				iconHidden: icon ? icon.getAttribute("aria-hidden") || "" : "",
				bodyText: details.querySelector(".disclosure-body").textContent || "",
				open: details.open,
				calls,
			};
			const snapshot = () => ({
				open: details.open,
				state: store.get("d1", null),
				calls,
				bodyText: details.querySelector(".disclosure-body").textContent || "",
			});
			summary.click();
			await frame();
			const afterOpen = snapshot();
			summary.click();
			await frame();
			const afterClose = snapshot();
			store.set("d1", true);
			let reopenCalls = 0;
			const reopened = ui.disclosure(store, "d1", "Summary", () => {
				reopenCalls += 1;
				return ui.h("p", null, "Reopened body");
			}, { label: "Details" });
			const reopen = {
				open: reopened.open,
				calls: reopenCalls,
				bodyText: reopened.querySelector(".disclosure-body").textContent || "",
				stateKey: reopened.dataset.stateKey || "",
				renderKey: reopened.dataset.renderKey || "",
			};
			const closedStore = makeStore();
			closedStore.set("d1", false);
			let closedCalls = 0;
			const closed = ui.disclosure(closedStore, "d1", "Summary", () => {
				closedCalls += 1;
				return "Closed body";
			});
			const closedInfo = {
				open: closed.open,
				calls: closedCalls,
				bodyText: closed.querySelector(".disclosure-body").textContent || "",
			};
			const staticNode = ui.disclosure(makeStore(), "s1", "Static", ui.h("p", null, "Static body"), {});
			const staticInfo = {
				open: staticNode.open,
				bodyText: staticNode.querySelector(".disclosure-body").textContent || "",
			};
			details.remove();
			return { initial, afterOpen, afterClose, reopen, closedInfo, staticInfo };
		})()`)

		init := got.Init
		if init.Tag != "details" || init.Cls != "disclosure" || init.StateKey != "d1" ||
			init.RenderKey != "disclosure:d1" || init.SummaryCls != "disclosure-toggle extra" ||
			init.SummaryFocus != "disclosure:d1" ||
			init.SummaryLabel != "Summary text More info" || !strings.Contains(init.SummaryText, "Summary text") ||
			!init.HasIcon || init.IconHidden != "true" || init.BodyText != "" || init.Open || init.Calls != 0 {
			t.Errorf("disclosure initial = %+v", init)
		}
		if !got.AfterOpen.Open || !got.AfterOpen.State || got.AfterOpen.Calls != 1 || got.AfterOpen.BodyText != "Body text" {
			t.Errorf("disclosure after open = %+v", got.AfterOpen)
		}
		if got.AfterClose.Open || got.AfterClose.State || got.AfterClose.Calls != 1 || got.AfterClose.BodyText != "Body text" {
			t.Errorf("disclosure after close = %+v", got.AfterClose)
		}
		if !got.Reopen.Open || got.Reopen.Calls != 1 || got.Reopen.BodyText != "Reopened body" ||
			got.Reopen.StateKey != "d1" || got.Reopen.RenderKey != "disclosure:d1" {
			t.Errorf("disclosure reopen = %+v", got.Reopen)
		}
		if got.ClosedInfo.Open || got.ClosedInfo.Calls != 0 || got.ClosedInfo.BodyText != "" {
			t.Errorf("disclosure closed store = %+v", got.ClosedInfo)
		}
		if got.StaticInfo.Open || got.StaticInfo.BodyText != "Static body" {
			t.Errorf("disclosure static body = %+v", got.StaticInfo)
		}
	})

	t.Run("disclosure ignores toggles of details outside the document", func(t *testing.T) {
		type toggleRecord struct {
			Sets    []string `json:"sets"`
			Toggles []bool   `json:"toggles"`
			Body    string   `json:"body"`
		}
		got := homepageEval[struct {
			Detached  toggleRecord `json:"detached"`
			Connected toggleRecord `json:"connected"`
		}](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const sets = [];
			const toggles = [];
			const map = new Map([["detached", true], ["connected", false]]);
			const store = {
				get: (key, fallback) => map.has(key) ? map.get(key) : fallback,
				set: (key, value) => { sets.push(key + "=" + value); map.set(key, value); },
			};
			const onToggle = (open) => toggles.push(open);
			const body = () => ui.h("p", null, "Body");
			const detached = ui.disclosure(store, "detached", "Summary", body, { onToggle });
			await new Promise((resolve) => detached.addEventListener("toggle", resolve, { once: true }));
			const detachedResult = {
				sets: sets.splice(0),
				toggles: toggles.splice(0),
				body: detached.querySelector(".disclosure-body").textContent,
			};
			const connected = ui.disclosure(store, "connected", "Summary", body, { onToggle });
			document.body.appendChild(connected);
			const fired = new Promise((resolve) => connected.addEventListener("toggle", resolve, { once: true }));
			connected.open = true;
			await fired;
			const connectedResult = {
				sets: sets.splice(0),
				toggles: toggles.splice(0),
				body: connected.querySelector(".disclosure-body").textContent,
			};
			connected.remove();
			return { detached: detachedResult, connected: connectedResult };
		})()`)
		if len(got.Detached.Sets) != 0 || len(got.Detached.Toggles) != 0 || got.Detached.Body != "Body" {
			t.Errorf("toggle of a details element outside the document = %+v, want no state write and no onToggle", got.Detached)
		}
		if !slices.Equal(got.Connected.Sets, []string{"connected=true"}) ||
			!slices.Equal(got.Connected.Toggles, []bool{true}) || got.Connected.Body != "Body" {
			t.Errorf("toggle of a details element in the document = %+v, want the state written, onToggle(true) and the body", got.Connected)
		}
	})

	t.Run("disclosure summary focus across rebuilds", func(t *testing.T) {
		got := homepageEval[redesignUIDisclosureFocusResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const patch = await import("/redesign/patch.js");
			const store = patch.createUiStore();
			const root = document.createElement("div");
			document.body.appendChild(root);
			const renderer = patch.createRenderer({ root: root, document: document, window: window });
			const view = {
				key: "focus",
				blocks(model) {
					return [{
						key: "main",
						signature: patch.stableSignature({ variant: model.variant, label: model.label }),
						build: () => ui.h(model.variant === 1 ? "section" : "article", { class: "focus-block" },
							ui.disclosure(store, "focus-demo", model.label, () => ui.h("p", null, "Body"), { label: "More" }),
						),
					}];
				},
			};
			const first = renderer.render(view, { variant: 1, label: "First summary" }, { ui: store, locale: "en" });
			const oldDetails = root.querySelector('details[data-state-key="focus-demo"]');
			const oldSummary = oldDetails.querySelector("summary");
			oldSummary.focus();
			const beforeFocus = {
				key: document.activeElement?.getAttribute("data-focus-key") || "",
				connected: root.contains(document.activeElement),
			};
			const second = renderer.render(view, { variant: 2, label: "Second summary" }, { ui: store, locale: "en" });
			const newDetails = root.querySelector('details[data-state-key="focus-demo"]');
			const newSummary = newDetails.querySelector("summary");
			const after = {
				key: document.activeElement?.getAttribute("data-focus-key") || "",
				connected: root.contains(document.activeElement),
				rebuilt: newDetails !== oldDetails,
				summaryRebuilt: newSummary !== oldSummary,
				summaryKey: newSummary.getAttribute("data-focus-key") || "",
				text: newSummary.textContent || "",
			};
			root.remove();
			return { firstOk: first.ok, secondOk: second.ok, beforeFocus, after };
		})()`)
		if !got.FirstOK || !got.SecondOK {
			t.Fatalf("disclosure focus render failed: %+v", got)
		}
		if got.BeforeFocus.Key != "disclosure:focus-demo" || !got.BeforeFocus.Connected {
			t.Errorf("initial disclosure focus = %+v", got.BeforeFocus)
		}
		if !got.After.Rebuilt || !got.After.SummaryRebuilt || got.After.SummaryKey != "disclosure:focus-demo" ||
			got.After.Key != "disclosure:focus-demo" || !got.After.Connected ||
			!strings.Contains(got.After.Text, "Second summary") {
			t.Errorf("disclosure focus after rebuild = %+v", got.After)
		}
	})

	t.Run("pager", func(t *testing.T) {
		got := homepageEval[redesignUIPagerResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			const makeStore = () => {
				const map = new Map();
				return {
					get: (key, fallback) => map.has(key) ? map.get(key) : fallback,
					set: (key, value) => map.set(key, value),
					has: (key) => map.has(key),
					delete: (key) => map.delete(key),
				};
			};
			const summarize = (box, key, store) => {
				const rows = Array.from(box.querySelectorAll(".row")).map((row) => (row.dataset.id || "") + ":" + (row.textContent || ""));
				const button = box.querySelector(".pager-more");
				return {
					rows,
					hasButton: Boolean(button),
					buttonClass: button ? button.className : "",
					focusKey: button ? button.getAttribute("data-focus-key") || "" : "",
					spans: button ? Array.from(button.querySelectorAll("span")).map((span) => span.textContent || "") : [],
					store: Number(store.get("pager:" + key, 0)),
					children: box.children.length,
					firstSame: false,
					secondSame: false,
					buttonSame: false,
					renderCount: 0,
					rawNow: "",
				};
			};
			i18n.setLocale("en");
			const items = Array.from({ length: 7 }, (_, index) => ({ id: String(index + 1), label: "Item " + (index + 1) }));
			let renderCount = 0;
			const render = (item) => {
				renderCount += 1;
				return ui.h("div", { class: "row", data: { id: item.id } }, item.label);
			};
			const store = makeStore();
			const box = ui.pager(store, "list", items, render, 2, 3);
			const initial = summarize(box, "list", store);
			const initialRenderCount = renderCount;
			const first = box.querySelectorAll(".row")[0];
			const second = box.querySelectorAll(".row")[1];
			const button = box.querySelector(".pager-more");
			const sigInitial = JSON.stringify(["list", store.get("pager:list", 0)]);
			button.click();
			const afterClick = {
				...summarize(box, "list", store),
				firstSame: box.querySelectorAll(".row")[0] === first,
				secondSame: box.querySelectorAll(".row")[1] === second,
				buttonSame: box.querySelector(".pager-more") === button,
				renderCount,
			};
			const sigAfter = JSON.stringify(["list", store.get("pager:list", 0)]);
			button.click();
			const afterSecond = {
				...summarize(box, "list", store),
				firstSame: box.querySelectorAll(".row")[0] === first,
				secondSame: box.querySelectorAll(".row")[1] === second,
				renderCount,
			};
			const rerender = summarize(ui.pager(store, "list", items, render, 2, 3), "list", store);
			const shorter = summarize(ui.pager(store, "list", items.slice(0, 3), render, 2, 3), "list", store);
			const emptyStore = makeStore();
			const empty = summarize(ui.pager(emptyStore, "empty", [], render, 2, 3), "empty", emptyStore);
			const exhaustedStore = makeStore();
			const exhausted = summarize(ui.pager(exhaustedStore, "ex", items.slice(0, 2), render, 2, 3), "ex", exhaustedStore);
			const otherKey = Number(store.get("pager:other", 0));
			const hugeItems = Array.from({ length: 1202 }, (_, index) => ({ id: String(index + 1), label: "H" }));
			const hugeRender = (item) => ui.h("div", { class: "row", data: { id: item.id } }, item.label);
			const hugeEnStore = makeStore();
			const hugeEnBox = ui.pager(hugeEnStore, "huge-en", hugeItems, hugeRender, 2, 600);
			const hugeEn = {
				spans: Array.from(hugeEnBox.querySelectorAll(".pager-more span")).map((span) => span.textContent || ""),
				rows: hugeEnBox.querySelectorAll(".row").length,
			};
			const zhItems = Array.from({ length: 7 }, (_, index) => ({
				id: String(index + 1),
				label: index === 0 ? "Now" : "Item " + (index + 1),
			}));
			const zhStore = makeStore();
			const zhBox = ui.pager(zhStore, "zh", zhItems, hugeRender, 2, 3);
			zhBox.querySelector(".pager-more").click();
			const zhBefore = summarize(zhBox, "zh", zhStore);
			i18n.setLocale("zh");
			const zhRerender = ui.pager(zhStore, "zh", zhItems, hugeRender, 2, 3);
			const zhSummary = summarize(zhRerender, "zh", zhStore);
			zhSummary.rawNow = zhRerender.querySelector(".row")?.textContent || "";
			zhRerender.querySelector(".pager-more").click();
			const zhAfterClick = summarize(zhRerender, "zh", zhStore);
			const hugeZhStore = makeStore();
			const hugeZhBox = ui.pager(hugeZhStore, "huge-zh", hugeItems, hugeRender, 2, 600);
			const hugeZh = {
				spans: Array.from(hugeZhBox.querySelectorAll(".pager-more span")).map((span) => span.textContent || ""),
				rows: hugeZhBox.querySelectorAll(".row").length,
			};
			return {
				initial,
				afterClick,
				afterSecond,
				rerender,
				shorter,
				empty,
				exhausted,
				zhBefore,
				zhRerender: zhSummary,
				zhAfterClick,
				hugeEn,
				hugeZh,
				otherKey,
				initialRenderCount,
			};
		})()`)

		if !slices.Equal(got.Initial.Rows, []string{"1:Item 1", "2:Item 2"}) ||
			!got.Initial.HasButton || got.Initial.ButtonClass != "pager-more" ||
			got.Initial.FocusKey != "pager:list" ||
			!slices.Equal(got.Initial.Spans, []string{"Show 3 more", "5 not shown"}) ||
			got.Initial.Store != 0 || got.Initial.Children != 3 || got.InitialRenderCount != 2 {
			t.Errorf("pager initial = %+v renderCount %d", got.Initial, got.InitialRenderCount)
		}
		if !slices.Equal(got.AfterClick.Rows, []string{"1:Item 1", "2:Item 2", "3:Item 3", "4:Item 4", "5:Item 5"}) ||
			!got.AfterClick.HasButton || !slices.Equal(got.AfterClick.Spans, []string{"Show 2 more", "2 not shown"}) ||
			got.AfterClick.Store != 5 || got.AfterClick.Children != 6 || got.AfterClick.RenderCount != 5 ||
			!got.AfterClick.FirstSame || !got.AfterClick.SecondSame || !got.AfterClick.ButtonSame {
			t.Errorf("pager after click = %+v", got.AfterClick)
		}
		if len(got.AfterSecond.Rows) != 7 || got.AfterSecond.HasButton ||
			got.AfterSecond.Store != 7 || got.AfterSecond.Children != 7 || got.AfterSecond.RenderCount != 7 ||
			!got.AfterSecond.FirstSame || !got.AfterSecond.SecondSame {
			t.Errorf("pager after second click = %+v", got.AfterSecond)
		}
		if len(got.Rerender.Rows) != 7 || got.Rerender.HasButton || got.Rerender.Store != 7 {
			t.Errorf("pager rerender = %+v", got.Rerender)
		}
		if len(got.Shorter.Rows) != 3 || got.Shorter.HasButton || got.Shorter.Store != 7 {
			t.Errorf("pager shorter list = %+v", got.Shorter)
		}
		if len(got.Empty.Rows) != 0 || got.Empty.HasButton || got.Empty.Children != 0 || got.Empty.Store != 0 {
			t.Errorf("pager empty = %+v", got.Empty)
		}
		if len(got.Exhausted.Rows) != 2 || got.Exhausted.HasButton || got.Exhausted.Store != 0 {
			t.Errorf("pager exhausted = %+v", got.Exhausted)
		}
		if got.OtherKey != 0 {
			t.Errorf("pager wrote unrelated key = %d, want 0", got.OtherKey)
		}
		if got.ZhBefore.Store != 5 || !got.ZhBefore.HasButton || len(got.ZhBefore.Rows) != 5 {
			t.Errorf("pager zh before = %+v", got.ZhBefore)
		}
		if got.ZhRerender.Store != 5 || len(got.ZhRerender.Rows) != 5 || !got.ZhRerender.HasButton ||
			!slices.Equal(got.ZhRerender.Spans, []string{"再显示 2 项", "还有 2 项没有显示"}) ||
			got.ZhRerender.RawNow != "Now" {
			t.Errorf("pager zh rerender = %+v", got.ZhRerender)
		}
		if len(got.ZhAfterClick.Rows) != 7 || got.ZhAfterClick.HasButton || got.ZhAfterClick.Store != 7 {
			t.Errorf("pager zh after click = %+v", got.ZhAfterClick)
		}
		if !slices.Equal(got.HugeEn.Spans, []string{"Show 600 more", "1,200 not shown"}) || got.HugeEn.Rows != 2 {
			t.Errorf("pager huge en = %+v", got.HugeEn)
		}
		if !slices.Equal(got.HugeZh.Spans, []string{"再显示 600 项", "还有 1,200 项没有显示"}) || got.HugeZh.Rows != 2 {
			t.Errorf("pager huge zh = %+v", got.HugeZh)
		}
	})

	t.Run("pager state enters block signature", func(t *testing.T) {
		got := homepageEval[redesignUIPagerSignatureResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const patch = await import("/redesign/patch.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("en");
			const store = patch.createUiStore();
			const root = document.createElement("div");
			document.body.appendChild(root);
			const renderer = patch.createRenderer({ root: root, document: document, window: window });
			const items = Array.from({ length: 7 }, (_, index) => ({ id: String(index + 1), label: "Row " + (index + 1) }));
			let builds = 0;
			const render = (item) => ui.h("div", { class: "row", data: { id: item.id } }, item.label);
			const view = {
				key: "pager-sig",
				blocks() {
					return [{
						key: "list",
						signature: patch.stableSignature({
							shown: store.get("pager:list", 0),
							locale: i18n.locale(),
							count: items.length,
						}),
						build: () => {
							builds += 1;
							return ui.pager(store, "list", items, render, 2, 3);
						},
					}];
				},
			};
			const renderNow = () => renderer.render(view, {}, { ui: store, locale: i18n.locale() });
			renderNow();
			const initial = { rows: root.querySelectorAll(".row").length, builds };
			renderNow();
			const unchanged = { rows: root.querySelectorAll(".row").length, builds };
			store.set("pager:list", 5);
			renderNow();
			const grown = { rows: root.querySelectorAll(".row").length, builds };
			store.set("pager:list", 7);
			renderNow();
			const full = {
				rows: root.querySelectorAll(".row").length,
				builds,
				hasButton: Boolean(root.querySelector(".pager-more")),
			};
			store.set("pager:list", 2);
			renderNow();
			i18n.setLocale("zh");
			renderNow();
			const zh = {
				rows: root.querySelectorAll(".row").length,
				builds,
				spans: Array.from(root.querySelectorAll(".pager-more span")).map((span) => span.textContent || ""),
			};
			root.remove();
			return { initial, unchanged, grown, full, zh };
		})()`)
		if got.Initial.Rows != 2 || got.Initial.Builds != 1 {
			t.Errorf("pager signature initial = %+v", got.Initial)
		}
		if got.Unchanged.Rows != 2 || got.Unchanged.Builds != 1 {
			t.Errorf("unchanged pager signature rebuilt: %+v", got.Unchanged)
		}
		if got.Grown.Rows != 5 || got.Grown.Builds != 2 {
			t.Errorf("pager state did not enter signature: %+v", got.Grown)
		}
		if got.Full.Rows != 7 || got.Full.Builds != 3 || got.Full.HasButton {
			t.Errorf("pager full state = %+v", got.Full)
		}
		if got.Zh.Rows != 2 || got.Zh.Builds != 5 ||
			!slices.Equal(got.Zh.Spans, []string{"再显示 3 项", "还有 5 项没有显示"}) {
			t.Errorf("pager locale signature change = %+v", got.Zh)
		}
	})

	t.Run("missing keys and page cleanliness", func(t *testing.T) {
		missing := homepageEval[[]string](t, ctx, `(async () => {
			const i18n = await import("/shared/i18n.js");
			return Array.from(i18n.missingKeys()).sort();
		})()`)
		if len(missing) != 0 {
			t.Errorf("missing Chinese message keys after UI operations = %v, want none", missing)
		}
		assertRedesignClean(t, ctx)
	})
}

type redesignRealHeaderControl struct {
	Key          string  `json:"key"`
	Tag          string  `json:"tag"`
	Width        float64 `json:"width"`
	Height       float64 `json:"height"`
	Left         float64 `json:"left"`
	Top          float64 `json:"top"`
	Right        float64 `json:"right"`
	Bottom       float64 `json:"bottom"`
	FontSize     float64 `json:"fontSize"`
	Outline      string  `json:"outline"`
	OutlineWidth float64 `json:"outlineWidth"`
	OutlineOff   float64 `json:"outlineOffset"`
	FocusVisible bool    `json:"focusVisible"`
}

type redesignRealHeaderResult struct {
	DocumentOverflow        bool                        `json:"documentOverflow"`
	HeaderOverflow          bool                        `json:"headerOverflow"`
	UnknownDocumentOverflow bool                        `json:"unknownDocumentOverflow"`
	UnknownHeaderOverflow   bool                        `json:"unknownHeaderOverflow"`
	Controls                []redesignRealHeaderControl `json:"controls"`
	FontIssues              []string                    `json:"fontIssues"`
	TargetIssues            []string                    `json:"targetIssues"`
	OverlapIssues           []string                    `json:"overlapIssues"`
	RectIssues              []string                    `json:"rectIssues"`
	FocusIssues             []string                    `json:"focusIssues"`
	TruncatedLinks          []string                    `json:"truncatedLinks"`
	ProjectType             string                      `json:"projectType"`
	ProjectText             string                      `json:"projectText"`
	ProjectTitle            string                      `json:"projectTitle"`
	StatusTimeVisible       bool                        `json:"statusTimeVisible"`
	StatusTimeClipped       bool                        `json:"statusTimeClipped"`
	StatusTimeWidth         float64                     `json:"statusTimeWidth"`
	Tools                   []redesignRealHeaderTool    `json:"tools"`
	Header                  RedesignHeaderInvariants    `json:"header"`
}

type redesignRealHeaderTool struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Label      string   `json:"label"`
	LabelShown bool     `json:"labelShown"`
	ShownIcons []string `json:"shownIcons"`
	Pressed    string   `json:"pressed"`
}

// assertRedesignRealHeaderLayout checks the actual rendered shell header at the
// requested widths: the header invariants of RedesignHeaderInvariantsJS,
// readable fonts, operable targets, the refresh button icons and short labels,
// the brand, no occlusion and no overflow with a long status.
func assertRedesignRealHeaderLayout(t *testing.T, ctx context.Context, widths []int) {
	t.Helper()
	for _, width := range widths {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		got := homepageEval[redesignRealHeaderResult](t, ctx, "(() => {"+RedesignHeaderInvariantsJS+`
			const header = document.querySelector("header.topbar");
			const status = document.getElementById("status");
			const statusLabel = status.querySelector(".status-text");
			const statusTime = document.getElementById("status-time");
			const originalStatusText = statusLabel.textContent;
			const originalStatusState = status.getAttribute("data-state") || "";
			const originalTimeText = statusTime.textContent;
			const originalTimeTitle = statusTime.getAttribute("title");
			statusTime.textContent = "updated 30s ago";
			const visibleControls = () => Array.from(document.querySelectorAll(
				"#projects a, #projects select, #views a, #refresh-toggle, #refresh-now, #language button, .brand"
			)).filter((element) => {
				const style = getComputedStyle(element);
				const rect = element.getBoundingClientRect();
				return style.display !== "none" && style.visibility !== "hidden" &&
					rect.width > 0 && rect.height > 0;
			});
			const controls = visibleControls();
			const clipRectSet = (value) => Boolean(value && value !== "auto" && value !== "none");
			const clippedByAncestor = (element) => {
				let ancestor = element.parentElement;
				const clipping = ["hidden", "auto", "scroll", "clip"];
				while (ancestor && ancestor !== header) {
					const style = getComputedStyle(ancestor);
					if (clipping.includes(style.overflowX) || clipping.includes(style.overflowY) ||
						(style.clipPath && style.clipPath !== "none") || clipRectSet(style.clip)) {
						return (ancestor.className || ancestor.tagName || "").toString();
					}
					ancestor = ancestor.parentElement;
				}
				return "";
			};
			const headerRect = header.getBoundingClientRect();
			const fontIssues = [];
			for (const element of Array.from(document.querySelectorAll(
				"header .brand, #projects .nav-link, #projects .project-only, #projects select, #views .nav-link, .badge, #status, #status-time, .tool, .tool-label, .seg"
			))) {
				const style = getComputedStyle(element);
				const rect = element.getBoundingClientRect();
				if (style.display === "none" || (rect.width === 0 && rect.height === 0)) {
					continue;
				}
				const size = parseFloat(style.fontSize);
				if (!Number.isFinite(size) || size < 12) {
					fontIssues.push((element.id || element.className || element.tagName) + ":" + style.fontSize);
				}
			}
			const controlInfo = [];
			const targetIssues = [];
			const rectIssues = [];
			const focusIssues = [];
			for (const element of controls) {
				const key = element.getAttribute("data-focus-key") || element.className || element.tagName;
				const rect = element.getBoundingClientRect();
				const style = getComputedStyle(element);
				const fontSize = parseFloat(style.fontSize);
				if (rect.width < 24 || rect.height < 32) {
					targetIssues.push(key + ":" + rect.width + "x" + rect.height);
				}
				if (rect.left < 3.5 || rect.right > window.innerWidth - 3.5 ||
					rect.top < -0.5 || rect.bottom > window.innerHeight - 3.5) {
					rectIssues.push(key + ":" + JSON.stringify([rect.left, rect.top, rect.right, rect.bottom]));
				}
				const clipped = clippedByAncestor(element);
				if (clipped !== "") {
					focusIssues.push("clip:" + key + ":" + clipped);
				}
				element.focus();
				const focusedStyle = getComputedStyle(element);
				const focusVisible = element.matches(":focus-visible");
				const outlineWidth = parseFloat(focusedStyle.outlineWidth) || 0;
				const outlineOff = parseFloat(focusedStyle.outlineOffset);
				if (!focusVisible || focusedStyle.outlineStyle === "none" || outlineWidth < 2 ||
					!Number.isFinite(outlineOff) || outlineOff > -2) {
					focusIssues.push("outline:" + key + ":" + focusVisible + ":" +
						focusedStyle.outlineStyle + ":" + outlineWidth + ":" + focusedStyle.outlineOffset);
				}
				if (element.blur) element.blur();
				controlInfo.push({
					key,
					tag: element.tagName.toLowerCase(),
					width: rect.width,
					height: rect.height,
					left: rect.left,
					top: rect.top,
					right: rect.right,
					bottom: rect.bottom,
					fontSize,
					outline: focusedStyle.outlineStyle,
					outlineWidth,
					outlineOff,
					focusVisible,
				});
			}
			const sorted = controlInfo.slice().sort((a, b) => a.left - b.left);
			const overlapIssues = [];
			for (let i = 0; i < sorted.length; i += 1) {
				for (let j = i + 1; j < sorted.length; j += 1) {
					const first = sorted[i];
					const second = sorted[j];
					const sameRow = first.top < second.bottom - 0.75 && second.top < first.bottom - 0.75;
					if (sameRow && first.right > second.left + 0.75) {
						overlapIssues.push(first.key + "->" + second.key + ":" +
							first.right + ">" + second.left);
					}
				}
			}
			const truncatedLinks = [];
			for (const link of Array.from(document.querySelectorAll("#projects .nav-link"))) {
				const label = (link.textContent || "").trim();
				if (label.length > 0 && link.scrollWidth > link.clientWidth + 1) {
					truncatedLinks.push(label + ":" + link.scrollWidth + ">" + link.clientWidth);
				}
			}
			const projectLink = document.querySelector("#projects .nav-link");
			const projectSelect = document.querySelector("#projects .project-select");
			const projectOnly = document.querySelector("#projects .project-only");
			const projectType = projectSelect ? "select" : projectOnly ? "label" : projectLink ? "link" : "none";
			const projectNode = projectSelect || projectOnly || projectLink;
			const statusTimeStyle = getComputedStyle(statusTime);
			const statusTimeOwnClipped = Boolean(
				(statusTimeStyle.clipPath && statusTimeStyle.clipPath !== "none") ||
				clipRectSet(statusTimeStyle.clip) ||
				(statusTimeStyle.position === "absolute" && statusTimeStyle.overflow === "hidden" &&
					parseFloat(statusTimeStyle.width) <= 1) ||
				statusTimeStyle.display === "none" || statusTimeStyle.visibility === "hidden");
			const statusTimeClipped = statusTimeOwnClipped || clippedByAncestor(statusTime) !== "";
			const statusTimeRect = statusTime.getBoundingClientRect();
			const statusTimeVisible = !statusTimeClipped && statusTimeStyle.display !== "none" &&
				statusTimeRect.width > 0 && statusTimeRect.height > 0 &&
				statusTimeRect.right <= window.innerWidth - 3.5 && statusTimeRect.left >= 3.5 &&
				statusTimeRect.top >= headerRect.top && statusTimeRect.bottom <= headerRect.bottom &&
				statusTimeRect.left >= headerRect.left && statusTimeRect.right <= headerRect.right;
			const documentOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
			const headerOverflow = header.scrollWidth > header.clientWidth + 1;
			const tools = ["refresh-toggle", "refresh-now"].map((id) => {
				const button = document.getElementById(id);
				const label = button.querySelector(".tool-label");
				const labelRect = label.getBoundingClientRect();
				const labelStyle = getComputedStyle(label);
				return {
					id,
					name: button.getAttribute("aria-label") || "",
					label: (label.textContent || "").trim(),
					labelShown: labelRect.width > 1 && labelRect.height > 1 && labelStyle.clipPath === "none" &&
						!clipRectSet(labelStyle.clip),
					shownIcons: Array.from(button.querySelectorAll(".tool-icon")).filter((icon) => {
						const rect = icon.getBoundingClientRect();
						return getComputedStyle(icon).display !== "none" && rect.width > 0 && rect.height > 0;
					}).map((icon) => String(icon.className)),
					pressed: button.getAttribute("aria-pressed") || "",
				};
			});
			const invariants = headerInvariants();
			const longName = "example/" + "very-long-unknown-project-name-".repeat(10);
			status.setAttribute("data-state", "unknown-project");
			statusLabel.textContent = "Project " + longName + " is not registered.";
			const unknownDocumentOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
			const unknownHeaderOverflow = header.scrollWidth > header.clientWidth + 1;
			statusLabel.textContent = originalStatusText;
			if (originalStatusState) {
				status.setAttribute("data-state", originalStatusState);
			} else {
				status.removeAttribute("data-state");
			}
			statusTime.textContent = originalTimeText;
			if (originalTimeTitle === null) {
				statusTime.removeAttribute("title");
			} else {
				statusTime.setAttribute("title", originalTimeTitle);
			}
			return {
				documentOverflow,
				headerOverflow,
				unknownDocumentOverflow,
				unknownHeaderOverflow,
				controls: controlInfo,
				fontIssues,
				targetIssues,
				rectIssues,
				focusIssues,
				overlapIssues,
				truncatedLinks,
				projectType,
				projectText: projectNode ? (projectNode.textContent || "").trim() : "",
				projectTitle: projectNode ? (projectNode.getAttribute("title") || "") : "",
				statusTimeVisible,
				statusTimeClipped,
				statusTimeWidth: statusTimeRect.width,
				tools,
				header: invariants,
			};
		})()`)
		if got.DocumentOverflow || got.HeaderOverflow {
			t.Errorf("width %d header/document overflow: document %t header %t", width, got.DocumentOverflow, got.HeaderOverflow)
		}
		if got.UnknownDocumentOverflow || got.UnknownHeaderOverflow {
			t.Errorf("width %d long unknown project overflow: document %t header %t",
				width, got.UnknownDocumentOverflow, got.UnknownHeaderOverflow)
		}
		for _, problem := range got.Header.Problems() {
			t.Errorf("width %d header: %s", width, problem)
		}
		if len(got.FontIssues) != 0 {
			t.Errorf("width %d header fonts below 12px: %v", width, got.FontIssues)
		}
		if len(got.TargetIssues) != 0 {
			t.Errorf("width %d header target sizes below 24x32: %v", width, got.TargetIssues)
		}
		if len(got.RectIssues) != 0 {
			t.Errorf("width %d header controls outside viewport: %v", width, got.RectIssues)
		}
		if len(got.FocusIssues) != 0 {
			t.Errorf("width %d header focus outline issues: %v", width, got.FocusIssues)
		}
		if len(got.OverlapIssues) != 0 {
			t.Errorf("width %d header controls overlap: %v", width, got.OverlapIssues)
		}
		if len(got.TruncatedLinks) != 0 {
			t.Errorf("width %d truncated project links: %v", width, got.TruncatedLinks)
		}
		if got.ProjectType == "none" {
			t.Errorf("width %d header has no project control", width)
		}
		if got.ProjectType == "link" && got.ProjectText != "" && got.ProjectTitle != "" &&
			got.ProjectTitle != got.ProjectText {
			t.Errorf("width %d project link text %q title %q differ", width, got.ProjectText, got.ProjectTitle)
		}
		if !got.StatusTimeVisible {
			t.Errorf("width %d status time visible %t clipped %t width %.1f, want visibly shown",
				width, got.StatusTimeVisible, got.StatusTimeClipped, got.StatusTimeWidth)
		}
		for _, tool := range got.Tools {
			if len(tool.ShownIcons) != 1 {
				t.Errorf("width %d %s shows icons %v, want exactly one", width, tool.ID, tool.ShownIcons)
			} else if tool.ID == "refresh-toggle" && tool.Pressed == "false" &&
				!strings.Contains(tool.ShownIcons[0], "tool-icon-pause") {
				t.Errorf("width %d running refresh toggle shows %q, want the pause icon", width, tool.ShownIcons[0])
			}
			if !tool.LabelShown {
				t.Errorf("width %d %s short label %q is not shown", width, tool.ID, tool.Label)
			}
			if tool.Label == "" || !strings.Contains(tool.Name, tool.Label) || tool.Name == tool.Label {
				t.Errorf("width %d %s accessible name %q, want a full name containing the short label %q",
					width, tool.ID, tool.Name, tool.Label)
			}
		}
		if len(got.Controls) != 11 {
			t.Errorf("width %d visible header controls = %d, want 11 with the brand: %+v",
				width, len(got.Controls), got.Controls)
		}
	}
}

// TestRedesignUIHeaderLayout checks the real rendered shell header across the
// required widths without synthesizing project controls.
func TestRedesignUIHeaderLayout(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")
	assertRedesignRealHeaderLayout(t, ctx, []int{360, 400, 520, 521, 760, 820, 1100, 1101, 1150, 1200, 1440})
}

// TestRedesignUIContentPadding checks the content margins: the demo's 12px
// sides at 900px and below, and the desktop bottom margin at every width.
func TestRedesignUIContentPadding(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")
	for _, width := range []int{360, 820, 900, 901, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		got := homepageEval[[]string](t, ctx, `(() => {
			const style = getComputedStyle(document.getElementById("content"));
			return [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft];
		})()`)
		want := []string{"16px", "24px", "72px", "24px"}
		if width <= 900 {
			want = []string{"12px", "12px", "72px", "12px"}
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("width %d content padding = %v, want %v", width, got, want)
		}
	}
}

// TestRedesignUIPanelHeadSegmented checks that a segmented control in a panel
// head is as high as the demo's, 2px padding around a 13px line at 1.45, so the
// panel head is as high as the demo's, and that its padding does not shrink at
// narrow widths, while the header's language switch keeps its 32px targets.
func TestRedesignUIPanelHeadSegmented(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")
	if ok := homepageEval[bool](t, ctx, `(async () => {
		const ui = await import("/shared/ui.js");
		const group = ui.h("span", { class: "segmented", role: "group", "aria-label": "Work layout" },
			ui.h("button", { type: "button", class: "seg", "aria-pressed": "true" }, "Board"),
			ui.h("button", { type: "button", class: "seg", "aria-pressed": "false" }, "Plan"));
		const section = ui.panel("Board", { id: "segmented-probe", aside: group });
		document.getElementById("content").appendChild(section);
		return true;
	})()`); !ok {
		t.Fatal("failed to build the panel head fixture")
	}
	type probe struct {
		Seg          float64   `json:"seg"`
		Group        float64   `json:"group"`
		Head         float64   `json:"head"`
		Padding      []string  `json:"padding"`
		LanguageSegs []float64 `json:"languageSegs"`
	}
	const demoSeg = 13*1.45 + 4
	for _, width := range []int{1440, 1200, 900, 760, 360} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		got := homepageEval[probe](t, ctx, `(() => {
			const panel = document.getElementById("segmented-probe");
			const seg = panel.querySelector(".seg");
			const style = getComputedStyle(seg);
			return {
				seg: seg.getBoundingClientRect().height,
				group: panel.querySelector(".segmented").getBoundingClientRect().height,
				head: panel.querySelector(".panel-head").getBoundingClientRect().height,
				padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft],
				languageSegs: Array.from(document.querySelectorAll("#language .seg")).map((node) => node.getBoundingClientRect().height),
			};
		})()`)
		if math.Abs(got.Seg-demoSeg) > 0.5 {
			t.Errorf("width %d panel head segmented button height = %.2f, want the demo's %.2f", width, got.Seg, demoSeg)
		}
		if math.Abs(got.Group-(demoSeg+6)) > 0.5 || math.Abs(got.Head-(demoSeg+6)) > 0.5 {
			t.Errorf("width %d segmented control %.2f and panel head %.2f, want the demo's %.2f",
				width, got.Group, got.Head, demoSeg+6)
		}
		if strings.Join(got.Padding, " ") != "2px 10px 2px 10px" {
			t.Errorf("width %d panel head segmented button padding = %v, want the base 2px 10px", width, got.Padding)
		}
		for _, height := range got.LanguageSegs {
			if height < 32 {
				t.Errorf("width %d header language button height = %.2f, want at least 32", width, height)
			}
		}
	}
}

// TestRedesignUIHeaderScrollOffset verifies anchors and the skip link leave
// their targets below the sticky header.
func TestRedesignUIHeaderScrollOffset(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")
	if ok := homepageEval[bool](t, ctx, `(() => {
		const content = document.getElementById("content");
		for (let i = 0; i < 80; i += 1) {
			content.appendChild(document.createElement("div")).textContent = "Leading row " + i;
		}
		const target = document.createElement("div");
		target.id = "scroll-target";
		target.setAttribute("tabindex", "-1");
		target.textContent = "Scroll target";
		content.appendChild(target);
		for (let i = 0; i < 80; i += 1) {
			content.appendChild(document.createElement("div")).textContent = "Trailing row " + i;
		}
		return true;
	})()`); !ok {
		t.Fatal("failed to build tall content fixture")
	}
	for _, width := range []int{360, 400, 820, 1100, 1440} {
		if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
			t.Fatalf("setting viewport %d: %v", width, err)
		}
		got := homepageEval[struct {
			HeaderBottom   float64 `json:"headerBottom"`
			TargetTop      float64 `json:"targetTop"`
			ContentTop     float64 `json:"contentTop"`
			SkipTop        float64 `json:"skipTop"`
			DocumentHeight float64 `json:"documentHeight"`
		}](t, ctx, `(async () => {
			const frame = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
			const header = document.querySelector("header.topbar");
			const target = document.getElementById("scroll-target");
			const content = document.getElementById("content");
			const skip = document.querySelector(".skip-link");
			window.scrollTo(0, document.documentElement.scrollHeight);
			await frame();
			target.scrollIntoView({ block: "start" });
			await frame();
			const headerBottom = header.getBoundingClientRect().bottom;
			const targetTop = target.getBoundingClientRect().top;
			window.scrollTo(0, document.documentElement.scrollHeight);
			await frame();
			skip.focus();
			skip.click();
			await frame();
			return {
				headerBottom,
				targetTop,
				contentTop: content.getBoundingClientRect().top,
				skipTop: skip.getBoundingClientRect().top,
				documentHeight: document.documentElement.scrollHeight,
			};
		})()`)
		if got.DocumentHeight <= got.HeaderBottom+900 {
			t.Errorf("width %d fixture too short: document %.1f header %.1f", width, got.DocumentHeight, got.HeaderBottom)
		}
		if got.TargetTop < got.HeaderBottom-0.5 {
			t.Errorf("width %d scrollIntoView target top %.1f is above header bottom %.1f",
				width, got.TargetTop, got.HeaderBottom)
		}
		if got.ContentTop < got.HeaderBottom-0.5 {
			t.Errorf("width %d skip link target top %.1f is above header bottom %.1f",
				width, got.ContentTop, got.HeaderBottom)
		}
	}
}

// ---- chart adapter ---------------------------------------------------------

type redesignChartLineResult struct {
	Exports          []string          `json:"exports"`
	LineSame         bool              `json:"lineSame"`
	ColumnsSame      bool              `json:"columnsSame"`
	CompareSame      bool              `json:"compareSame"`
	RankSame         bool              `json:"rankSame"`
	TableSame        bool              `json:"tableSame"`
	FormatterSame    bool              `json:"formatterSame"`
	FormatSamples    map[string]string `json:"formatSamples"`
	PointCount       int               `json:"pointCount"`
	PlotTabindex     string            `json:"plotTabindex"`
	PlotFocusKey     string            `json:"plotFocusKey"`
	PlotRole         string            `json:"plotRole"`
	PlotLabel        string            `json:"plotLabel"`
	ReadoutRole      string            `json:"readoutRole"`
	ReadoutLive      string            `json:"readoutLive"`
	ReadoutAtomic    string            `json:"readoutAtomic"`
	ReadoutClass     string            `json:"readoutClass"`
	ReadoutText      string            `json:"readoutText"`
	ReadoutPosition  string            `json:"readoutPosition"`
	DetailsOpen      bool              `json:"detailsOpen"`
	DetailsKey       string            `json:"detailsKey"`
	SummaryFocus     string            `json:"summaryFocus"`
	SummaryText      string            `json:"summaryText"`
	SummaryAria      string            `json:"summaryAria"`
	TableAria        string            `json:"tableAria"`
	MultiAriaEn      []string          `json:"multiAriaEn"`
	MultiAriaZh      []string          `json:"multiAriaZh"`
	TableHeaders     []string          `json:"tableHeaders"`
	TableRows        int               `json:"tableRows"`
	FigCaption       string            `json:"figCaption"`
	SparkTag         string            `json:"sparkTag"`
	SparkClass       string            `json:"sparkClass"`
	SparkRole        string            `json:"sparkRole"`
	SparkLabel       string            `json:"sparkLabel"`
	SparkLines       int               `json:"sparkLines"`
	SparkCircles     int               `json:"sparkCircles"`
	SparkEmptyKids   int               `json:"sparkEmptyKids"`
	SparkPlainRole   bool              `json:"sparkPlainRole"`
	SparkPlainLabel  bool              `json:"sparkPlainLabel"`
	SparkPlainHidden string            `json:"sparkPlainHidden"`
	ZhSummary        string            `json:"zhSummary"`
	ZhSummaryAria    string            `json:"zhSummaryAria"`
	ZhCaption        string            `json:"zhCaption"`
	ZhOpen           bool              `json:"zhOpen"`
	ZhKey            string            `json:"zhKey"`
	ZhFocus          string            `json:"zhFocus"`
	ZhMissing        []string          `json:"zhMissing"`
}

type redesignChartInteractionResult struct {
	AfterRight1        redesignChartActive `json:"afterRight1"`
	AfterRight2        redesignChartActive `json:"afterRight2"`
	AfterLeft          redesignChartActive `json:"afterLeft"`
	AfterEnd           redesignChartActive `json:"afterEnd"`
	AfterHome          redesignChartActive `json:"afterHome"`
	AfterEscape        redesignChartActive `json:"afterEscape"`
	AfterLeftFromNil   redesignChartActive `json:"afterLeftFromNil"`
	Right1Prevented    bool                `json:"right1Prevented"`
	Right2Prevented    bool                `json:"right2Prevented"`
	EscapePrevented    bool                `json:"escapePrevented"`
	AfterHover         redesignChartActive `json:"afterHover"`
	AfterHoverOut      redesignChartActive `json:"afterHoverOut"`
	AfterFocus         redesignChartActive `json:"afterFocus"`
	BeforeSummaryFocus redesignChartActive `json:"beforeSummaryFocus"`
	AfterSummaryFocus  redesignChartActive `json:"afterSummaryFocus"`
	AfterBlur          redesignChartActive `json:"afterBlur"`
	ColumnRight        redesignChartActive `json:"columnRight"`
	ColumnEnd          redesignChartActive `json:"columnEnd"`
	ColumnEscape       redesignChartActive `json:"columnEscape"`
	CompareRight       redesignChartActive `json:"compareRight"`
	CompareEnd         redesignChartActive `json:"compareEnd"`
	CompareEscape      redesignChartActive `json:"compareEscape"`
	CompareHover       redesignChartActive `json:"compareHover"`
	RankRight          redesignChartActive `json:"rankRight"`
	RankEscape         redesignChartActive `json:"rankEscape"`
	BeforeCommitHidden bool                `json:"beforeCommitHidden"`
	CommitHidden       bool                `json:"commitHidden"`
	CommitText         string              `json:"commitText"`
	TipValue           string              `json:"tipValue"`
	TipLabel           string              `json:"tipLabel"`
	TipHiddenAfter     bool                `json:"tipHiddenAfter"`
	TableSummaryOnKey  bool                `json:"tableSummaryOnKey"`
	DetailsRows        []string            `json:"detailsRows"`
}

type redesignChartNormalizedResult struct {
	DailyRows        []string `json:"dailyRows"`
	ColumnsRows      []string `json:"columnsRows"`
	DailyPoints      []string `json:"dailyPoints"`
	ColumnPoints     []string `json:"columnPoints"`
	DailyLatest      string   `json:"dailyLatest"`
	DailyInputSame   bool     `json:"dailyInputSame"`
	CompareRows      []string `json:"compareRows"`
	CompareLabels    []string `json:"compareLabels"`
	CompareValues    []string `json:"compareValues"`
	CompareInputSame bool     `json:"compareInputSame"`
	RankRows         []string `json:"rankRows"`
	RankLabels       []string `json:"rankLabels"`
	RankValues       []string `json:"rankValues"`
	RankInputSame    bool     `json:"rankInputSame"`
}

type redesignChartActive struct {
	ActiveCount int    `json:"activeCount"`
	ActiveIndex int    `json:"activeIndex"`
	DataActive  string `json:"dataActive"`
	Readout     string `json:"readout"`
	TipHidden   bool   `json:"tipHidden"`
	TipText     string `json:"tipText"`
}

func TestRedesignCharts(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModulePage(t, "UTC")

	t.Run("trend delegation and markup", func(t *testing.T) {
		got := homepageEval[redesignChartLineResult](t, ctx, `(async () => {
			const charts = await import("/shared/charts.js");
			const trend = await import("/trend.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("en");
			const points = [
				{ date: "2026-12-21", value: 10 },
				{ date: "2026-12-22", value: 20 },
				{ date: "2026-12-23", value: 30 },
			];
			const fmt = (value) => String(value) + " u";
			const line = charts.dailyLine({ title: "Units", unit: "units", points, format: fmt, key: "chart:line" });
			const columns = charts.dailyColumns({ title: "Units", unit: "units", points, format: fmt, key: "chart:cols" });
			const lineSvg = line.querySelector("svg");
			const colsSvg = columns.querySelector("svg");
			const directLine = trend.trend(points, "Units", fmt, { unit: "units", emptyText: "No records" });
			const directCols = trend.barChart(points, "Units", fmt, { unit: "units", emptyText: "No records" });
			const compareItems = [
				{ label: "Queued", value: 4, display: "4", exact: "4" },
				{ label: "Done", value: 2 },
			];
			const compare = charts.comparisonBars(compareItems, { title: "Stages", unit: "units", key: "chart:cmp" });
			const directCompare = trend.comparisonBars(compareItems, { emptyText: "No records" });
			const rankItems = [{ label: "Input", value: 10 }, { label: "Output", value: 5 }];
			const rank = charts.rankingBars(rankItems, { title: "Classes", unit: "Tokens", key: "chart:rank" });
			const directRank = trend.rankingBars(rankItems, { emptyText: "No records" });
			const rows = [["2026-12-23", 5], ["2026-12-24", 7]];
			const table = charts.dataTable(["Date", "Value"], rows, "Caption", "chart:key");
			const directTable = trend.dataTable(["Date", "Value"], rows, "Caption", "chart:key");
			document.body.appendChild(line);
			const plot = line.querySelector(".chart-plot");
			const readout = line.querySelector(".chart-readout");
			const details = line.querySelector("details.trend-details");
			const summary = details.querySelector("summary");
			const style = getComputedStyle(readout);
			const spark = charts.sparkline([3, null, 5, 7], "Now");
			const sparkEmpty = charts.sparkline([], "Empty");
			const sparkPlain = charts.sparkline([1, 2, 3]);
			const multiEn = [
				charts.dailyLine({ title: "Units", points, key: "chart:multi-a" }),
				charts.dailyLine({ title: "Tokens", points, key: "chart:multi-b" }),
				charts.dailyLine({ title: "", points, key: "chart:multi-c" }),
				charts.dailyLine({ title: "", points, key: "chart:multi-d" }),
			].map((figure) => figure.querySelector("details summary").getAttribute("aria-label") || "");
			const labels = {
				zip: charts.formatCompactCount(1500000),
				exact: charts.formatExactCount(1200),
				share: charts.formatShare(1, 3),
			};
			i18n.setLocale("zh");
			const zhTable = charts.dataTable(["Date", "Value"], rows, "", "chart:zh");
			const zhSummary = zhTable.querySelector("summary");
			const multiZh = [
				charts.dailyLine({ title: "Units", points, key: "chart:multi-a" }),
				charts.dailyLine({ title: "Tokens", points, key: "chart:multi-b" }),
				charts.dailyLine({ title: "", points, key: "chart:multi-c" }),
				charts.dailyLine({ title: "", points, key: "chart:multi-d" }),
			].map((figure) => figure.querySelector("details summary").getAttribute("aria-label") || "");
			return {
				exports: Object.keys(charts).sort(),
				lineSame: lineSvg.outerHTML === directLine.outerHTML,
				columnsSame: colsSvg.outerHTML === directCols.outerHTML,
				compareSame: compare.querySelector(".comparison-bars").outerHTML === directCompare.outerHTML,
				rankSame: rank.querySelector(".ranking-bars").outerHTML === directRank.outerHTML,
				tableSame: (() => {
					const copy = table.cloneNode(true);
					copy.querySelector("summary").removeAttribute("aria-label");
					return copy.outerHTML === directTable.outerHTML;
				})(),
				formatterSame: charts.formatCompactCount === trend.formatCompactCount &&
					charts.formatExactCount === trend.formatExactCount &&
					charts.formatShare === trend.formatShare,
				formatSamples: labels,
				pointCount: line.querySelectorAll("[data-point]").length,
				plotTabindex: plot.getAttribute("tabindex") || "",
				plotFocusKey: plot.getAttribute("data-focus-key") || "",
				plotRole: plot.getAttribute("role") || "",
				plotLabel: plot.getAttribute("aria-label") || "",
				readoutRole: readout.getAttribute("role") || "",
				readoutLive: readout.getAttribute("aria-live") || "",
				readoutAtomic: readout.getAttribute("aria-atomic") || "",
				readoutClass: readout.className,
				readoutText: readout.textContent || "",
				readoutPosition: style.position,
				detailsOpen: details.open,
				detailsKey: details.dataset.key || "",
				summaryFocus: summary.getAttribute("data-focus-key") || "",
				summaryText: summary.textContent || "",
				summaryAria: summary.getAttribute("aria-label") || "",
				tableAria: table.querySelector("summary").getAttribute("aria-label") || "",
				multiAriaEn: multiEn,
				tableHeaders: Array.from(details.querySelectorAll("thead th")).map((th) => th.textContent || ""),
				tableRows: details.querySelectorAll("tbody tr").length,
				figCaption: line.querySelector("figcaption")?.textContent || "",
				sparkTag: spark.tagName,
				sparkClass: spark.getAttribute("class") || "",
				sparkRole: spark.getAttribute("role") || "",
				sparkLabel: spark.getAttribute("aria-label") || "",
				sparkLines: spark.querySelectorAll(".spark-line").length,
				sparkCircles: spark.querySelectorAll(".spark-end").length,
				sparkEmptyKids: sparkEmpty.children.length,
				sparkPlainRole: sparkPlain.hasAttribute("role"),
				sparkPlainLabel: sparkPlain.hasAttribute("aria-label"),
				sparkPlainHidden: sparkPlain.getAttribute("aria-hidden") || "",
				zhSummary: zhSummary.textContent || "",
				zhSummaryAria: zhSummary.getAttribute("aria-label") || "",
				multiAriaZh: multiZh,
				zhCaption: zhTable.querySelector("caption")?.textContent || "",
				zhOpen: zhTable.open,
				zhKey: zhTable.dataset.key || "",
				zhFocus: zhSummary.getAttribute("data-focus-key") || "",
				zhMissing: Array.from(i18n.missingKeys()).sort(),
			};
		})()`)

		wantExports := []string{
			"comparisonBars", "dailyColumns", "dailyLine", "dataTable", "formatCompactCount",
			"formatExactCount", "formatShare", "hideTip", "rankingBars", "showTip", "sparkline",
		}
		if !slices.Equal(got.Exports, wantExports) {
			t.Errorf("shared/charts.js exports = %v, want %v", got.Exports, wantExports)
		}
		if !got.LineSame || !got.ColumnsSame || !got.CompareSame || !got.RankSame || !got.TableSame || !got.FormatterSame {
			t.Errorf("trend.js delegation = line %t columns %t compare %t rank %t table %t formatters %t",
				got.LineSame, got.ColumnsSame, got.CompareSame, got.RankSame, got.TableSame, got.FormatterSame)
		}
		wantSamples := map[string]string{"zip": "1.5M", "exact": "1,200", "share": "33.3%"}
		for key, want := range wantSamples {
			if got.FormatSamples[key] != want {
				t.Errorf("format sample %s = %q, want %q", key, got.FormatSamples[key], want)
			}
		}
		if got.PointCount != 3 || got.PlotTabindex != "0" || got.PlotFocusKey != "chart:line:plot" ||
			got.PlotRole != "group" || !strings.Contains(got.PlotLabel, "Units") {
			t.Errorf("chart plot = points %d tabindex %q key %q role %q label %q",
				got.PointCount, got.PlotTabindex, got.PlotFocusKey, got.PlotRole, got.PlotLabel)
		}
		if got.ReadoutRole != "status" || got.ReadoutLive != "polite" || got.ReadoutAtomic != "true" ||
			got.ReadoutClass != "chart-readout" || got.ReadoutText != "" || got.ReadoutPosition != "absolute" {
			t.Errorf("hidden readout = role %q live %q atomic %q class %q text %q position %q",
				got.ReadoutRole, got.ReadoutLive, got.ReadoutAtomic, got.ReadoutClass,
				got.ReadoutText, got.ReadoutPosition)
		}
		if got.DetailsOpen || got.DetailsKey != "chart:line" || got.SummaryFocus != "chart:line" ||
			got.SummaryText != "Data table" || got.SummaryAria != "Data table: Units (chart:line)" ||
			got.TableAria != "Data table: Caption (chart:key)" ||
			!slices.Equal(got.TableHeaders, []string{"Date", "units"}) || got.TableRows != 3 ||
			!strings.Contains(got.FigCaption, "Units") || !strings.Contains(got.FigCaption, "30 u") {
			t.Errorf("chart table/caption = open %t key %q focus %q summary %q headers %v rows %d caption %q",
				got.DetailsOpen, got.DetailsKey, got.SummaryFocus, got.SummaryText,
				got.TableHeaders, got.TableRows, got.FigCaption)
		}
		if got.SparkTag != "svg" || got.SparkClass != "spark" || got.SparkRole != "img" ||
			got.SparkLabel != "Now" || got.SparkLines != 1 || got.SparkCircles != 1 || got.SparkEmptyKids != 0 {
			t.Errorf("sparkline = %+v", got)
		}
		if got.ZhSummary != "数据表" || got.ZhCaption != "数据表" || got.ZhOpen ||
			got.ZhKey != "chart:zh" || got.ZhFocus != "chart:zh" || len(got.ZhMissing) != 0 ||
			got.ZhSummaryAria != "数据表: chart:zh" {
			t.Errorf("zh data table = summary %q aria %q caption %q open %t key %q focus %q missing %v",
				got.ZhSummary, got.ZhSummaryAria, got.ZhCaption, got.ZhOpen, got.ZhKey, got.ZhFocus, got.ZhMissing)
		}
		if !slices.Equal(got.MultiAriaEn, []string{
			"Data table: Units (chart:multi-a)",
			"Data table: Tokens (chart:multi-b)",
			"Data table: chart:multi-c",
			"Data table: chart:multi-d",
		}) || !slices.Equal(got.MultiAriaZh, []string{
			"数据表: Units (chart:multi-a)",
			"数据表: Tokens (chart:multi-b)",
			"数据表: chart:multi-c",
			"数据表: chart:multi-d",
		}) {
			t.Errorf("multi-chart table names en = %v zh = %v", got.MultiAriaEn, got.MultiAriaZh)
		}
		if got.SparkPlainRole || got.SparkPlainLabel || got.SparkPlainHidden != "true" {
			t.Errorf("unlabeled sparkline = role %t label %t aria-hidden %q, want hidden decorative",
				got.SparkPlainRole, got.SparkPlainLabel, got.SparkPlainHidden)
		}
	})

	t.Run("normalized chart data", func(t *testing.T) {
		got := homepageEval[redesignChartNormalizedResult](t, ctx, `(async () => {
			const charts = await import("/shared/charts.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("en");
			const fmt = (value) => String(value) + " u";
			const rowsOf = (figure) => Array.from(figure.querySelectorAll("details.trend-details tbody tr"))
				.map((row) => Array.from(row.children).map((cell) => cell.textContent || "").join("|"));
			const pointDates = (figure) => Array.from(figure.querySelectorAll("[data-point]"))
				.map((point) => point.getAttribute("data-date") || "");
			const barLabels = (figure) => Array.from(figure.querySelectorAll(".bar-label"))
				.map((node) => node.textContent || "");
			const barValues = (figure) => Array.from(figure.querySelectorAll(".bar-value"))
				.map((node) => node.textContent || "");
			const dailyInput = [
				{ date: "2026-12-23", value: 30 },
				{ date: "2026-12-21", value: 10 },
				{ date: "2026-02-30", value: 99 },
				{ date: "bad", value: 77 },
				null,
				{ date: "2026-12-22", value: -5 },
				{ date: "2026-12-24", value: null },
				{ date: "2026-12-25", value: "12" },
			];
			const dailyBefore = JSON.stringify(dailyInput);
			const line = charts.dailyLine({ title: "Units", unit: "units", points: dailyInput, format: fmt, key: "chart:norm-line" });
			const columns = charts.dailyColumns({ title: "Units", unit: "units", points: dailyInput, format: fmt, key: "chart:norm-cols" });
			const dailyRows = rowsOf(line);
			const columnsRows = rowsOf(columns);
			const dailyPoints = pointDates(line);
			const columnPoints = pointDates(columns);
			const dailyLatest = line.querySelector(".chart-latest")?.textContent || "";
			const dailyInputSame = JSON.stringify(dailyInput) === dailyBefore;

			const compareInput = [
				{ label: " Queued ", value: 4.4, display: " 4 " },
				{ label: "", value: 99 },
				{ label: "Done", value: 2.6 },
				{ label: "Neg", value: -3 },
				{ label: "Bad", value: "x" },
				{ label: "Exact", value: 5.2, exact: " 5 " },
			];
			const compareBefore = JSON.stringify(compareInput);
			const compare = charts.comparisonBars(compareInput, { title: "Stages", unit: "units", key: "chart:norm-cmp" });
			const compareRows = rowsOf(compare);
			const compareLabels = barLabels(compare);
			const compareValues = barValues(compare);
			const compareInputSame = JSON.stringify(compareInput) === compareBefore;

			const rankInput = [
				{ label: "Low", value: 2.2 },
				{ label: "", value: 100 },
				{ label: "High", value: 10.6 },
				{ label: "Mid", value: 5, display: " 5x " },
				{ label: "TieA", value: 5 },
				{ label: "TieB", value: 5 },
				{ label: "Neg", value: -4 },
				{ label: "Bad", value: "nope" },
			];
			const rankBefore = JSON.stringify(rankInput);
			const rank = charts.rankingBars(rankInput, { title: "Classes", unit: "Tokens", key: "chart:norm-rank" });
			const rankRows = rowsOf(rank);
			const rankLabels = barLabels(rank);
			const rankValues = barValues(rank);
			const rankInputSame = JSON.stringify(rankInput) === rankBefore;
			return {
				dailyRows,
				columnsRows,
				dailyPoints,
				columnPoints,
				dailyLatest,
				dailyInputSame,
				compareRows,
				compareLabels,
				compareValues,
				compareInputSame,
				rankRows,
				rankLabels,
				rankValues,
				rankInputSame,
			};
		})()`)
		wantDailyRows := []string{
			"2026-12-21|10 u",
			"2026-12-22|0 u",
			"2026-12-23|30 u",
			"2026-12-24|—",
			"2026-12-25|12 u",
		}
		if !slices.Equal(got.DailyRows, wantDailyRows) || !slices.Equal(got.ColumnsRows, wantDailyRows) {
			t.Errorf("normalized daily rows = %v / %v, want %v", got.DailyRows, got.ColumnsRows, wantDailyRows)
		}
		wantDailyPoints := []string{"2026-12-21", "2026-12-22", "2026-12-23", "2026-12-25"}
		if !slices.Equal(got.DailyPoints, wantDailyPoints) || !slices.Equal(got.ColumnPoints, wantDailyPoints) {
			t.Errorf("normalized daily points = %v / %v, want %v", got.DailyPoints, got.ColumnPoints, wantDailyPoints)
		}
		if !strings.Contains(got.DailyLatest, "12 u") || !strings.Contains(got.DailyLatest, "12-25") {
			t.Errorf("normalized daily latest = %q, want 12 u at 12-25", got.DailyLatest)
		}
		if !got.DailyInputSame {
			t.Error("daily chart mutated its input")
		}
		wantCompareLabels := []string{"Queued", "Done", "Neg", "Bad", "Exact"}
		wantCompareValues := []string{"4", "3", "0", "0", "5"}
		wantCompareRows := []string{"Queued|4", "Done|3", "Neg|0", "Bad|0", "Exact|5"}
		if !slices.Equal(got.CompareLabels, wantCompareLabels) ||
			!slices.Equal(got.CompareValues, wantCompareValues) ||
			!slices.Equal(got.CompareRows, wantCompareRows) {
			t.Errorf("normalized comparison labels/values/rows = %v / %v / %v, want %v / %v / %v",
				got.CompareLabels, got.CompareValues, got.CompareRows,
				wantCompareLabels, wantCompareValues, wantCompareRows)
		}
		if !got.CompareInputSame {
			t.Error("comparison chart mutated its input")
		}
		wantRankLabels := []string{"High", "Mid", "TieA", "TieB", "Low", "Neg", "Bad"}
		wantRankValues := []string{"11", "5x", "5", "5", "2", "0", "0"}
		wantRankRows := []string{"High|11", "Mid|5x", "TieA|5", "TieB|5", "Low|2", "Neg|0", "Bad|0"}
		if !slices.Equal(got.RankLabels, wantRankLabels) ||
			!slices.Equal(got.RankValues, wantRankValues) ||
			!slices.Equal(got.RankRows, wantRankRows) {
			t.Errorf("normalized ranking labels/values/rows = %v / %v / %v, want %v / %v / %v",
				got.RankLabels, got.RankValues, got.RankRows,
				wantRankLabels, wantRankValues, wantRankRows)
		}
		if !got.RankInputSame {
			t.Error("ranking chart mutated its input")
		}
	})

	t.Run("keyboard hover and commit", func(t *testing.T) {
		got := homepageEval[redesignChartInteractionResult](t, ctx, `(async () => {
			const charts = await import("/shared/charts.js");
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("en");
			const points = [
				{ date: "2026-12-21", value: 10 },
				{ date: "2026-12-22", value: 20 },
				{ date: "2026-12-23", value: 30 },
			];
			const fmt = (value) => String(value) + " u";
			const host = document.createElement("div");
			document.body.appendChild(host);
			const line = charts.dailyLine({ title: "Units", unit: "units", points, format: fmt, key: "chart:line" });
			const columns = charts.dailyColumns({ title: "Units", unit: "units", points, format: fmt, key: "chart:cols" });
			const compare = charts.comparisonBars([
				{ label: "Queued", value: 4, display: "4" },
				{ label: "Done", value: 2, display: "2" },
			], { title: "Stages", unit: "units", key: "chart:cmp" });
			const rank = charts.rankingBars([
				{ label: "Input", value: 10, display: "10" },
				{ label: "Output", value: 5, display: "5" },
			], { title: "Classes", unit: "Tokens", key: "chart:rank" });
			host.append(line, columns, compare, rank);
			const activeInfo = (figure) => {
				const points = Array.from(figure.querySelectorAll("[data-point]"));
				const active = figure.querySelector("[data-point].is-active");
				const tip = document.querySelector(".tip");
				return {
					activeCount: figure.querySelectorAll("[data-point].is-active").length,
					activeIndex: active ? points.indexOf(active) : -1,
					dataActive: active ? active.getAttribute("data-active") || "" : "",
					readout: figure.querySelector(".chart-readout").textContent || "",
					tipHidden: tip ? tip.hidden : true,
					tipText: tip ? tip.textContent || "" : "",
				};
			};
			const press = (target, key) => {
				const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
				target.dispatchEvent(event);
				return event.defaultPrevented;
			};
			const linePlot = line.querySelector(".chart-plot");
			const linePoints = Array.from(line.querySelectorAll("[data-point]"));
			const right1Prevented = press(linePlot, "ArrowRight");
			const afterRight1 = activeInfo(line);
			const right2Prevented = press(linePlot, "ArrowRight");
			const afterRight2 = activeInfo(line);
			press(linePlot, "ArrowLeft");
			const afterLeft = activeInfo(line);
			press(linePlot, "End");
			const afterEnd = activeInfo(line);
			press(linePlot, "Home");
			const afterHome = activeInfo(line);
			const escapePrevented = press(linePlot, "Escape");
			const afterEscape = activeInfo(line);
			press(linePlot, "ArrowLeft");
			const afterLeftFromNil = activeInfo(line);

			linePoints[1].dispatchEvent(new PointerEvent("pointerover", { bubbles: true }));
			const afterHover = activeInfo(line);
			linePoints[1].dispatchEvent(new PointerEvent("pointerout", { bubbles: true, relatedTarget: null }));
			const afterHoverOut = activeInfo(line);
			linePoints[0].focus();
			const afterFocus = activeInfo(line);
			const tableSummary = line.querySelector("details.trend-details summary");
			linePlot.focus();
			press(linePlot, "ArrowRight");
			const beforeSummaryFocus = activeInfo(line);
			tableSummary.focus();
			const afterSummaryFocus = activeInfo(line);
			document.querySelector(".skip-link").focus();
			const afterBlur = activeInfo(line);

			const columnPlot = columns.querySelector(".chart-plot");
			press(columnPlot, "ArrowRight");
			const columnRight = activeInfo(columns);
			press(columnPlot, "End");
			const columnEnd = activeInfo(columns);
			press(columnPlot, "Escape");
			const columnEscape = activeInfo(columns);

			const comparePlot = compare.querySelector(".chart-plot");
			press(comparePlot, "ArrowRight");
			const compareRight = activeInfo(compare);
			press(comparePlot, "End");
			const compareEnd = activeInfo(compare);
			compare.querySelectorAll("[data-point]")[0].dispatchEvent(new PointerEvent("pointerover", { bubbles: true }));
			const compareHover = activeInfo(compare);
			press(comparePlot, "Escape");
			const compareEscape = activeInfo(compare);

			const rankPlot = rank.querySelector(".chart-plot");
			press(rankPlot, "ArrowRight");
			const rankRight = activeInfo(rank);
			press(rankPlot, "Escape");
			const rankEscape = activeInfo(rank);

			press(linePlot, "ArrowRight");
			const beforeCommit = activeInfo(line);
			document.dispatchEvent(new CustomEvent("devflow:render-commit"));
			const tipAfterCommit = document.querySelector(".tip");
			const commitHidden = tipAfterCommit ? tipAfterCommit.hidden : true;
			const commitText = tipAfterCommit ? tipAfterCommit.textContent || "" : "";

			charts.showTip(100, 100, "42", "units");
			const tip = document.querySelector(".tip");
			const tipValue = tip.querySelector("strong")?.textContent || "";
			const tipLabel = tip.querySelector("span")?.textContent || "";
			charts.hideTip();
			const tipHiddenAfter = tip.hidden;

			const details = line.querySelector("details.trend-details");
			const summary = details.querySelector("summary");
			const tableSummaryOnKey = press(summary, "ArrowRight");
			const detailsRows = Array.from(details.querySelectorAll("tbody tr")).map((row) =>
				Array.from(row.children).map((cell) => cell.textContent || "").join("|"));
			return {
				afterRight1,
				afterRight2,
				afterLeft,
				afterEnd,
				afterHome,
				afterEscape,
				afterLeftFromNil,
				right1Prevented,
				right2Prevented,
				escapePrevented,
				afterHover,
				afterHoverOut,
				afterFocus,
				beforeSummaryFocus,
				afterSummaryFocus,
				afterBlur,
				columnRight,
				columnEnd,
				columnEscape,
				compareRight,
				compareEnd,
				compareHover,
				compareEscape,
				rankRight,
				rankEscape,
				beforeCommitHidden: beforeCommit.tipHidden,
				commitHidden,
				commitText,
				tipValue,
				tipLabel,
				tipHiddenAfter,
				tableSummaryOnKey,
				detailsRows,
			};
		})()`)
		wantPointTooltip := func(index int) string {
			values := []string{"10 u", "20 u", "30 u"}
			return "2026-12-" + []string{"21", "22", "23"}[index] + ": " + values[index]
		}
		checkActive := func(label string, state redesignChartActive, index int, tipVisible bool) {
			t.Helper()
			if index < 0 {
				if state.ActiveCount != 0 || state.ActiveIndex != -1 || state.DataActive != "" ||
					state.Readout != "" || !state.TipHidden {
					t.Errorf("%s cleared = %+v, want no active point, empty readout and hidden tip", label, state)
				}
				return
			}
			wantTip := wantPointTooltip(index)
			if state.ActiveCount != 1 || state.ActiveIndex != index || state.DataActive != "true" ||
				state.Readout != wantTip {
				t.Errorf("%s active = %+v, want index %d readout %q", label, state, index, wantTip)
			}
			if tipVisible && (state.TipHidden || !strings.Contains(state.TipText, wantTip)) {
				t.Errorf("%s tip = hidden %t text %q, want visible with %q",
					label, state.TipHidden, state.TipText, wantTip)
			}
			if !tipVisible && (!state.TipHidden || state.Readout != "") {
				t.Errorf("%s cleared = tip hidden %t readout %q", label, state.TipHidden, state.Readout)
			}
		}
		checkActive("ArrowRight 1", got.AfterRight1, 0, true)
		checkActive("ArrowRight 2", got.AfterRight2, 1, true)
		checkActive("ArrowLeft", got.AfterLeft, 0, true)
		checkActive("End", got.AfterEnd, 2, true)
		checkActive("Home", got.AfterHome, 0, true)
		checkActive("Escape", got.AfterEscape, -1, false)
		checkActive("ArrowLeft from none", got.AfterLeftFromNil, 2, true)
		checkActive("hover", got.AfterHover, 1, true)
		checkActive("hover out", got.AfterHoverOut, -1, false)
		checkActive("focus point", got.AfterFocus, 0, true)
		checkActive("plot key before summary", got.BeforeSummaryFocus, 1, true)
		checkActive("focus moved to table summary", got.AfterSummaryFocus, -1, false)
		checkActive("blur", got.AfterBlur, -1, false)
		if !got.Right1Prevented || !got.Right2Prevented || !got.EscapePrevented {
			t.Errorf("keydown default prevented = %t/%t/%t, want true",
				got.Right1Prevented, got.Right2Prevented, got.EscapePrevented)
		}
		checkActive("columns ArrowRight", got.ColumnRight, 0, true)
		checkActive("columns End", got.ColumnEnd, 2, true)
		checkActive("columns Escape", got.ColumnEscape, -1, false)
		checkBar := func(label string, state redesignChartActive, index int, wantText string) {
			t.Helper()
			if state.ActiveCount != 1 || state.ActiveIndex != index || state.DataActive != "true" ||
				state.Readout != wantText || state.TipHidden || !strings.Contains(state.TipText, wantText) {
				t.Errorf("%s = %+v, want active index %d readout/tip %q", label, state, index, wantText)
			}
		}
		checkBar("compare ArrowRight", got.CompareRight, 0, "Queued: 4")
		checkBar("compare End", got.CompareEnd, 1, "Done: 2")
		checkBar("compare hover", got.CompareHover, 0, "Queued: 4")
		checkActive("compare Escape", got.CompareEscape, -1, false)
		if got.RankRight.ActiveCount != 1 || got.RankRight.ActiveIndex != 0 ||
			!strings.Contains(got.RankRight.Readout, "Input") || !strings.Contains(got.RankRight.Readout, "10") {
			t.Errorf("ranking ArrowRight = %+v", got.RankRight)
		}
		if got.RankEscape.ActiveCount != 0 || got.RankEscape.Readout != "" || !got.RankEscape.TipHidden {
			t.Errorf("ranking Escape = %+v", got.RankEscape)
		}
		if got.BeforeCommitHidden || !got.CommitHidden || got.CommitText != "" {
			t.Errorf("render-commit tip = before hidden %t after hidden %t text %q, want visible before and hidden/cleared after",
				got.BeforeCommitHidden, got.CommitHidden, got.CommitText)
		}
		if got.TipValue != "42" || got.TipLabel != "units" || !got.TipHiddenAfter {
			t.Errorf("showTip/hideTip = value %q label %q hidden %t", got.TipValue, got.TipLabel, got.TipHiddenAfter)
		}
		if got.TableSummaryOnKey {
			t.Error("arrow key on the data table summary should not be handled as a chart key")
		}
		wantRows := []string{"2026-12-21|10 u", "2026-12-22|20 u", "2026-12-23|30 u"}
		if !slices.Equal(got.DetailsRows, wantRows) {
			t.Errorf("data table rows = %v, want %v", got.DetailsRows, wantRows)
		}
		assertRedesignClean(t, ctx)
	})
}
