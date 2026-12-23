package dashboard

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

var redesignZhEntryRE = regexp.MustCompile(`(?m)^\s*"([^"\n]+)"\s*:\s*"([^"\n]*)"\s*,?\s*$`)

// TestRedesignI18n verifies the shared i18n module and the complete Chinese
// catalog: explicit keys, placeholders, plural selection, missing-key tracking,
// storage failures, browser-language detection, <html lang> and module
// boundaries.
func TestRedesignI18n(t *testing.T) {
	t.Parallel()

	t.Run("catalog and shared boundaries", func(t *testing.T) {
		i18nSource := readSharedWebFile(t, "shared/i18n.js")
		catalogSource := readSharedWebFile(t, "shared/locale-zh.js")

		if !strings.Contains(i18nSource, `"devflow.dashboard.locale"`) {
			t.Error("shared/i18n.js does not use devflow.dashboard.locale")
		}
		for _, name := range []string{"shared/i18n.js", "shared/locale-zh.js"} {
			content := readSharedWebFile(t, name)
			for _, forbidden := range []string{
				"devflow.prototype", "prototype-config", "sample.js", "server.py", "playwright",
				"redesign/", "/redesign", "/app.js", "/render.js", "/trains.js", "/trend.js",
				"shared/ui.js",
			} {
				if strings.Contains(content, forbidden) {
					t.Errorf("%s contains forbidden marker %q", name, forbidden)
				}
			}
		}
		for _, forbidden := range []string{"querySelector", "createElement", "innerHTML", "textContent"} {
			if strings.Contains(i18nSource, forbidden) {
				t.Errorf("shared/i18n.js contains DOM helper/mutation marker %q", forbidden)
			}
		}
		imports := regexp.MustCompile(`(?m)^\s*import\s+.*$`).FindAllString(i18nSource, -1)
		if len(imports) != 1 || !strings.Contains(imports[0], `"./locale-zh.js"`) {
			t.Errorf("shared/i18n.js imports = %v, want only ./locale-zh.js", imports)
		}
		if regexp.MustCompile(`(?m)^\s*import\b`).MatchString(catalogSource) {
			t.Error("shared/locale-zh.js should not import other modules")
		}
		for _, name := range []string{"index.html", "style.css", "replay/index.html", "replay/style.css", "replay/app.js"} {
			content := readSharedWebFile(t, name)
			for _, forbidden := range []string{"shared/i18n.js", "shared/locale-zh.js"} {
				if strings.Contains(content, forbidden) {
					t.Errorf("%s references %s before the redesign cutover", name, forbidden)
				}
			}
		}

		start := strings.Index(catalogSource, "export const ZH = {")
		end := strings.LastIndex(catalogSource, "};")
		if start < 0 || end <= start {
			t.Fatal("shared/locale-zh.js has no ZH object literal")
		}
		body := catalogSource[start+len("export const ZH = {") : end]
		matches := redesignZhEntryRE.FindAllStringSubmatch(body, -1)
		if len(matches) != 519 {
			t.Errorf("shared/locale-zh.js entry count = %d, want 519", len(matches))
		}
		entries := make(map[string]string, len(matches))
		for _, match := range matches {
			key, value := match[1], match[2]
			if _, duplicate := entries[key]; duplicate {
				t.Errorf("shared/locale-zh.js has duplicate key %q", key)
			}
			if value == "" {
				t.Errorf("shared/locale-zh.js has empty translation for %q", key)
			}
			entries[key] = value
		}
		if len(entries) != 519 {
			t.Errorf("shared/locale-zh.js unique key count = %d, want 519", len(entries))
		}
		wantTerms := map[string]string{
			"Unit": "单元", "Task": "任务", "Work item": "工作项", "Session": "会话",
			"Pending item": "待定事项", "Wait started": "开始等待", "Anomaly": "异常",
			"Decision needed": "需要决定", "Merge train": "合并列车", "segment {id}": "合并段 {id}",
			"telemetry": "遥测", "Replay": "回放", "Usual duration": "平时用时", "Broken": "断枝",
			"Shelved notification changes without a project ({n})": "认不出项目的搁置变化（{n} 条）",
			"Created": "已建立", "Dispatched": "已派发", "In progress": "进行中", "Returned": "已退回",
			"Submitted": "已送审", "Approved": "已批准", "Boarded": "已上车", "Unboarded": "已下车",
			"Landed": "已落地", "Completed": "已完成", "Withdrawn": "已撤回", "Reopened": "已重新开始",
			"Queued": "排队", "In review": "评审中", "Ready to land": "待落地", "Done": "已结束",
			"Now": "当前", "Work": "工作", "Audit": "审计", "Stats": "统计", "Needs you": "等你处理",
			"In flight": "在途单元", "Up next": "接下来", "Latest": "最近动态", "Implementing": "实现中",
			"Waiting for review": "等评审", "Rework": "返工", "Approved, waiting to land": "已批准等落地",
			"Raised": "提出", "Cleared": "消失", "Dismissed": "说明原因", "Recurring": "重现",
			"Owner": "Owner", "Assignee": "Assignee", "Agent": "Agent", "tokens": "token", "head": "head",
		}
		for key, want := range wantTerms {
			if got := entries[key]; got != want {
				t.Errorf("ZH[%q] = %q, want %q", key, got, want)
			}
		}
	})

	t.Run("runtime behavior", func(t *testing.T) {
		ctx := openHomepageShellPageInTimezone(t, "UTC")

		got := homepageEval[redesignI18nRuntimeResult](t, ctx, `(async () => {
			const mod = await import("/shared/i18n.js");
			const zhMod = await import("/shared/locale-zh.js");
			const zhKeys = Object.keys(zhMod.ZH);
			const storedBefore = localStorage.getItem("devflow.dashboard.locale");
			const collected = {
				exports: Object.keys(mod).sort(),
				zhExports: Object.keys(zhMod).sort(),
				zhKeyCount: zhKeys.length,
				zhAllStrings: zhKeys.every((key) => typeof zhMod.ZH[key] === "string" && zhMod.ZH[key].length > 0),
				storedBefore,
				initialLocale: mod.locale(),
				browserLanguage: navigator.language,
				detect: {
					storedZhBrowserEn: mod.detectLocale("zh", "en-US"),
					storedEnBrowserZh: mod.detectLocale("en", "zh-CN"),
					invalidSavedBrowserZh: mod.detectLocale("fr", "zh-CN"),
					invalidSavedBrowserEn: mod.detectLocale("fr", "en-US"),
					nullSavedBrowserZh: mod.detectLocale(null, "zh-CN"),
					zhHansBrowser: mod.detectLocale(null, "zh-Hans-CN"),
					upperZhBrowser: mod.detectLocale(null, "ZH-TW"),
					browserEn: mod.detectLocale(null, "en-GB"),
					emptyBrowser: mod.detectLocale(null, ""),
					undefinedInputs: mod.detectLocale(undefined, undefined),
				},
			};
			const readLocaleResult = () => ({
				locale: mod.locale(),
				now: mod.t("Now"),
				unitsReturned: mod.t("{n} units returned", { n: 3 }),
				projectNotRegistered: mod.t("Project {name} is not registered.", { name: "example/app" }),
				waitSession: mod.t("Waiting for an answer from {session}", { session: "agent-a" }),
				unmatchedPlaceholder: mod.t("Waiting for an answer from {session}", {}),
				oneUnit: mod.tn(1, "{n} unit", "{n} units"),
				manyUnits: mod.tn(2, "{n} unit", "{n} units"),
				groupedUnits: mod.tn(1200, "{n} unit", "{n} units"),
				htmlLang: document.documentElement.lang,
				storage: localStorage.getItem("devflow.dashboard.locale"),
				prototypeStorage: localStorage.getItem("devflow.prototype.locale"),
			});
			mod.setLocale("en");
			collected.en = readLocaleResult();
			const listenerSeen = [];
			mod.onLocale((value) => listenerSeen.push(value));
			mod.setLocale("zh");
			collected.zh = readLocaleResult();
			document.documentElement.lang = "fr";
			mod.applyDocumentLanguage();
			collected.applyZhLang = document.documentElement.lang;
			collected.missingBefore = Array.from(mod.missingKeys()).sort();
			collected.catalogMismatches = [];
			for (const key of zhKeys) {
				if (mod.t(key) !== zhMod.ZH[key]) {
					collected.catalogMismatches.push(key);
				}
			}
			collected.missingAfter = Array.from(mod.missingKeys()).sort();
			mod.setLocale("en");
			collected.listenerSeen = listenerSeen.slice();
			collected.finalLocale = mod.locale();
			collected.finalLang = document.documentElement.lang;
			collected.finalStorage = localStorage.getItem("devflow.dashboard.locale");
			document.documentElement.lang = "fr";
			mod.applyDocumentLanguage();
			collected.applyEnLang = document.documentElement.lang;
			localStorage.removeItem("devflow.dashboard.locale");
			return collected;
		})()`)

		wantExports := []string{
			"applyDocumentLanguage", "detectLocale", "locale", "missingKeys",
			"onLocale", "setLocale", "t", "tn",
		}
		if !slices.Equal(got.Exports, wantExports) {
			t.Errorf("shared/i18n.js exports = %v, want %v", got.Exports, wantExports)
		}
		if !slices.Equal(got.ZhExports, []string{"ZH"}) {
			t.Errorf("shared/locale-zh.js exports = %v, want [ZH]", got.ZhExports)
		}
		if got.ZhKeyCount != 519 {
			t.Errorf("ZH key count = %d, want 519", got.ZhKeyCount)
		}
		if !got.ZhAllStrings {
			t.Error("ZH has non-string or empty values")
		}
		if got.StoredBefore != nil {
			t.Errorf("locale storage before import = %q, want empty", *got.StoredBefore)
		}
		wantInitial := "en"
		if strings.HasPrefix(strings.ToLower(got.BrowserLanguage), "zh") {
			wantInitial = "zh"
		}
		if got.InitialLocale != wantInitial {
			t.Errorf("initial locale = %q, want %q for browser language %q",
				got.InitialLocale, wantInitial, got.BrowserLanguage)
		}
		wantDetect := redesignI18nDetectResult{
			StoredZhBrowserEn:     "zh",
			StoredEnBrowserZh:     "en",
			InvalidSavedBrowserZh: "zh",
			InvalidSavedBrowserEn: "en",
			NullSavedBrowserZh:    "zh",
			ZhHansBrowser:         "zh",
			UpperZhBrowser:        "zh",
			BrowserEn:             "en",
			EmptyBrowser:          "en",
			UndefinedInputs:       "en",
		}
		if got.Detect != wantDetect {
			t.Errorf("detectLocale results = %+v, want %+v", got.Detect, wantDetect)
		}
		wantEn := redesignI18nLocaleResult{
			Locale:               "en",
			Now:                  "Now",
			UnitsReturned:        "3 units returned",
			ProjectNotRegistered: "Project example/app is not registered.",
			WaitSession:          "Waiting for an answer from agent-a",
			UnmatchedPlaceholder: "Waiting for an answer from {session}",
			OneUnit:              "1 unit",
			ManyUnits:            "2 units",
			GroupedUnits:         "1,200 units",
			HTMLLang:             "en",
			Storage:              "en",
		}
		if got.En != wantEn {
			t.Errorf("English behavior = %+v, want %+v", got.En, wantEn)
		}
		wantZh := redesignI18nLocaleResult{
			Locale:               "zh",
			Now:                  "当前",
			UnitsReturned:        "3 个单元已退回",
			ProjectNotRegistered: "项目 example/app 没有登记。",
			WaitSession:          "等 agent-a 答复",
			UnmatchedPlaceholder: "等 {session} 答复",
			OneUnit:              "1 个单元",
			ManyUnits:            "2 个单元",
			GroupedUnits:         "1,200 个单元",
			HTMLLang:             "zh-CN",
			Storage:              "zh",
		}
		if got.Zh != wantZh {
			t.Errorf("Chinese behavior = %+v, want %+v", got.Zh, wantZh)
		}
		if !slices.Equal(got.ListenerSeen, []string{"zh", "en"}) {
			t.Errorf("locale listener calls = %v, want [zh en]", got.ListenerSeen)
		}
		if got.FinalLocale != "en" || got.FinalLang != "en" || got.FinalStorage != "en" {
			t.Errorf("final state = locale %q lang %q storage %q, want en/en/en",
				got.FinalLocale, got.FinalLang, got.FinalStorage)
		}
		if got.ApplyZhLang != "zh-CN" || got.ApplyEnLang != "en" {
			t.Errorf("applyDocumentLanguage = %q/%q, want zh-CN/en", got.ApplyZhLang, got.ApplyEnLang)
		}
		if len(got.MissingBefore) != 0 || len(got.MissingAfter) != 0 {
			t.Errorf("missing keys before/after catalog = %v / %v, want empty",
				got.MissingBefore, got.MissingAfter)
		}
		if len(got.CatalogMismatches) != 0 {
			t.Errorf("catalog lookups that did not return their translation = %v", got.CatalogMismatches)
		}

		missing := homepageEval[redesignI18nMissingResult](t, ctx, `(async () => {
			const mod = await import("/shared/i18n.js?case=missing");
			mod.setLocale("en");
			const enUnknown = mod.t("Not a message");
			const missingAfterEn = Array.from(mod.missingKeys()).sort();
			mod.setLocale("zh");
			const missingBeforeZh = Array.from(mod.missingKeys()).sort();
			const fallback = mod.t("Not a message");
			const fallbackParam = mod.t("Missing {x}", { x: "value" });
			const trimmedFallback = mod.t("Now ");
			const embeddedFallback = mod.t("Use Now here");
			const missingAfterZh = Array.from(mod.missingKeys()).sort();
			mod.setLocale("en");
			const enAgain = mod.t("Another missing");
			const missingAfterEnAgain = Array.from(mod.missingKeys()).sort();
			localStorage.removeItem("devflow.dashboard.locale");
			return {
				enUnknown,
				enAgain,
				missingAfterEn,
				missingBeforeZh,
				fallback,
				fallbackParam,
				trimmedFallback,
				embeddedFallback,
				missingAfterZh,
				missingAfterEnAgain,
			};
		})()`)
		if missing.EnUnknown != "Not a message" || missing.EnAgain != "Another missing" {
			t.Errorf("English unknown lookups = %q / %q, want source text", missing.EnUnknown, missing.EnAgain)
		}
		if len(missing.MissingAfterEn) != 0 || len(missing.MissingBeforeZh) != 0 {
			t.Errorf("missing keys in English/before Chinese = %v / %v, want empty",
				missing.MissingAfterEn, missing.MissingBeforeZh)
		}
		if missing.Fallback != "Not a message" || missing.FallbackParam != "Missing value" ||
			missing.TrimmedFallback != "Now " || missing.EmbeddedFallback != "Use Now here" {
			t.Errorf("Chinese missing fallbacks = %q / %q / %q / %q",
				missing.Fallback, missing.FallbackParam, missing.TrimmedFallback, missing.EmbeddedFallback)
		}
		wantMissing := []string{"Missing {x}", "Not a message", "Now ", "Use Now here"}
		if !slices.Equal(missing.MissingAfterZh, wantMissing) {
			t.Errorf("missingKeys after Chinese fallbacks = %v, want %v", missing.MissingAfterZh, wantMissing)
		}
		if !slices.Equal(missing.MissingAfterEnAgain, wantMissing) {
			t.Errorf("missingKeys changed in English = %v, want %v", missing.MissingAfterEnAgain, wantMissing)
		}

		initial := homepageEval[redesignI18nInitialResult](t, ctx, `(async () => {
			const withEnvironment = async (stored, browserLanguage, query) => {
				if (stored === null) {
					localStorage.removeItem("devflow.dashboard.locale");
				} else {
					localStorage.setItem("devflow.dashboard.locale", stored);
				}
				const hadOwn = Object.prototype.hasOwnProperty.call(navigator, "language");
				const ownDesc = Object.getOwnPropertyDescriptor(navigator, "language");
				Object.defineProperty(navigator, "language", {
					configurable: true,
					get: () => browserLanguage,
				});
				try {
					const mod = await import("/shared/i18n.js?" + query);
					return {
						locale: mod.locale(),
						storedValue: localStorage.getItem("devflow.dashboard.locale"),
					};
				} finally {
					if (hadOwn && ownDesc) {
						Object.defineProperty(navigator, "language", ownDesc);
					} else {
						delete navigator.language;
					}
					localStorage.removeItem("devflow.dashboard.locale");
				}
			};
			return {
				storedZhBrowserEn: await withEnvironment("zh", "en-US", "case=stored-zh"),
				storedEnBrowserZh: await withEnvironment("en", "zh-CN", "case=stored-en"),
				invalidSavedBrowserZh: await withEnvironment("fr", "zh-CN", "case=invalid-saved"),
				nullBrowserZh: await withEnvironment(null, "zh-CN", "case=browser-zh"),
				browserZhHans: await withEnvironment(null, "zh-Hans", "case=browser-zh-hans"),
				browserUpperZh: await withEnvironment(null, "ZH-TW", "case=browser-upper-zh"),
				browserEn: await withEnvironment(null, "en-US", "case=browser-en"),
				emptyBrowser: await withEnvironment(null, "", "case=browser-empty"),
			};
		})()`)
		wantInitialCases := map[string]redesignI18nInitialCase{
			"storedZhBrowserEn":     {Locale: "zh", StoredValue: stringPointer("zh")},
			"storedEnBrowserZh":     {Locale: "en", StoredValue: stringPointer("en")},
			"invalidSavedBrowserZh": {Locale: "zh", StoredValue: stringPointer("fr")},
			"nullBrowserZh":         {Locale: "zh", StoredValue: nil},
			"browserZhHans":         {Locale: "zh", StoredValue: nil},
			"browserUpperZh":        {Locale: "zh", StoredValue: nil},
			"browserEn":             {Locale: "en", StoredValue: nil},
			"emptyBrowser":          {Locale: "en", StoredValue: nil},
		}
		gotInitialCases := map[string]redesignI18nInitialCase{
			"storedZhBrowserEn":     initial.StoredZhBrowserEn,
			"storedEnBrowserZh":     initial.StoredEnBrowserZh,
			"invalidSavedBrowserZh": initial.InvalidSavedBrowserZh,
			"nullBrowserZh":         initial.NullBrowserZh,
			"browserZhHans":         initial.BrowserZhHans,
			"browserUpperZh":        initial.BrowserUpperZh,
			"browserEn":             initial.BrowserEn,
			"emptyBrowser":          initial.EmptyBrowser,
		}
		for name, want := range wantInitialCases {
			gotCase := gotInitialCases[name]
			if gotCase.Locale != want.Locale {
				t.Errorf("%s locale = %q, want %q", name, gotCase.Locale, want.Locale)
			}
			switch {
			case want.StoredValue == nil && gotCase.StoredValue != nil:
				t.Errorf("%s stored value = %q, want empty", name, *gotCase.StoredValue)
			case want.StoredValue != nil && gotCase.StoredValue == nil:
				t.Errorf("%s stored value = nil, want %q", name, *want.StoredValue)
			case want.StoredValue != nil && *gotCase.StoredValue != *want.StoredValue:
				t.Errorf("%s stored value = %q, want %q", name, *gotCase.StoredValue, *want.StoredValue)
			}
		}

		failure := homepageEval[redesignI18nStorageFailureResult](t, ctx, `(async () => {
			localStorage.removeItem("devflow.dashboard.locale");
			const getDesc = Object.getOwnPropertyDescriptor(Storage.prototype, "getItem");
			const setDesc = Object.getOwnPropertyDescriptor(Storage.prototype, "setItem");
			const hadOwn = Object.prototype.hasOwnProperty.call(navigator, "language");
			const ownDesc = Object.getOwnPropertyDescriptor(navigator, "language");
			Object.defineProperty(navigator, "language", {
				configurable: true,
				get: () => "zh-CN",
			});
			const denied = () => {
				throw new Error("storage denied");
			};
			Object.defineProperty(Storage.prototype, "getItem", {
				configurable: true,
				writable: true,
				value: denied,
			});
			Object.defineProperty(Storage.prototype, "setItem", {
				configurable: true,
				writable: true,
				value: denied,
			});
			let outcome;
			try {
				const mod = await import("/shared/i18n.js?case=storage-failure");
				const initialLocale = mod.locale();
				const seen = [];
				mod.onLocale((value) => seen.push(value));
				mod.setLocale("en");
				outcome = {
					initialLocale,
					afterLocale: mod.locale(),
					afterLang: document.documentElement.lang,
					seen,
					missing: Array.from(mod.missingKeys()).sort(),
				};
			} catch (error) {
				outcome = { evaluationError: String(error && error.stack || error) };
			} finally {
				if (getDesc) {
					Object.defineProperty(Storage.prototype, "getItem", getDesc);
				} else {
					delete Storage.prototype.getItem;
				}
				if (setDesc) {
					Object.defineProperty(Storage.prototype, "setItem", setDesc);
				} else {
					delete Storage.prototype.setItem;
				}
				if (hadOwn && ownDesc) {
					Object.defineProperty(navigator, "language", ownDesc);
				} else {
					delete navigator.language;
				}
			}
			outcome.storedAfterRestore = localStorage.getItem("devflow.dashboard.locale");
			localStorage.removeItem("devflow.dashboard.locale");
			return outcome;
		})()`)
		if failure.EvaluationError != "" {
			t.Fatalf("storage failure evaluation error: %s", failure.EvaluationError)
		}
		if failure.InitialLocale != "zh" || failure.AfterLocale != "en" || failure.AfterLang != "en" {
			t.Errorf("storage failure locales = initial %q after %q lang %q, want zh/en/en",
				failure.InitialLocale, failure.AfterLocale, failure.AfterLang)
		}
		if !slices.Equal(failure.Seen, []string{"en"}) {
			t.Errorf("storage failure listener calls = %v, want [en]", failure.Seen)
		}
		if len(failure.Missing) != 0 {
			t.Errorf("storage failure missing keys = %v, want empty", failure.Missing)
		}
		if failure.StoredAfterRestore != nil {
			t.Errorf("locale storage after failed write = %q, want empty", *failure.StoredAfterRestore)
		}
	})
}

func stringPointer(value string) *string {
	return &value
}

type redesignI18nDetectResult struct {
	StoredZhBrowserEn     string `json:"storedZhBrowserEn"`
	StoredEnBrowserZh     string `json:"storedEnBrowserZh"`
	InvalidSavedBrowserZh string `json:"invalidSavedBrowserZh"`
	InvalidSavedBrowserEn string `json:"invalidSavedBrowserEn"`
	NullSavedBrowserZh    string `json:"nullSavedBrowserZh"`
	ZhHansBrowser         string `json:"zhHansBrowser"`
	UpperZhBrowser        string `json:"upperZhBrowser"`
	BrowserEn             string `json:"browserEn"`
	EmptyBrowser          string `json:"emptyBrowser"`
	UndefinedInputs       string `json:"undefinedInputs"`
}

type redesignI18nLocaleResult struct {
	Locale               string  `json:"locale"`
	Now                  string  `json:"now"`
	UnitsReturned        string  `json:"unitsReturned"`
	ProjectNotRegistered string  `json:"projectNotRegistered"`
	WaitSession          string  `json:"waitSession"`
	UnmatchedPlaceholder string  `json:"unmatchedPlaceholder"`
	OneUnit              string  `json:"oneUnit"`
	ManyUnits            string  `json:"manyUnits"`
	GroupedUnits         string  `json:"groupedUnits"`
	HTMLLang             string  `json:"htmlLang"`
	Storage              string  `json:"storage"`
	PrototypeStorage     *string `json:"prototypeStorage"`
}

type redesignI18nRuntimeResult struct {
	Exports           []string                 `json:"exports"`
	ZhExports         []string                 `json:"zhExports"`
	ZhKeyCount        int                      `json:"zhKeyCount"`
	ZhAllStrings      bool                     `json:"zhAllStrings"`
	StoredBefore      *string                  `json:"storedBefore"`
	InitialLocale     string                   `json:"initialLocale"`
	BrowserLanguage   string                   `json:"browserLanguage"`
	Detect            redesignI18nDetectResult `json:"detect"`
	En                redesignI18nLocaleResult `json:"en"`
	Zh                redesignI18nLocaleResult `json:"zh"`
	ApplyZhLang       string                   `json:"applyZhLang"`
	ApplyEnLang       string                   `json:"applyEnLang"`
	MissingBefore     []string                 `json:"missingBefore"`
	CatalogMismatches []string                 `json:"catalogMismatches"`
	MissingAfter      []string                 `json:"missingAfter"`
	ListenerSeen      []string                 `json:"listenerSeen"`
	FinalLocale       string                   `json:"finalLocale"`
	FinalLang         string                   `json:"finalLang"`
	FinalStorage      string                   `json:"finalStorage"`
}

type redesignI18nMissingResult struct {
	EnUnknown           string   `json:"enUnknown"`
	EnAgain             string   `json:"enAgain"`
	MissingAfterEn      []string `json:"missingAfterEn"`
	MissingBeforeZh     []string `json:"missingBeforeZh"`
	Fallback            string   `json:"fallback"`
	FallbackParam       string   `json:"fallbackParam"`
	TrimmedFallback     string   `json:"trimmedFallback"`
	EmbeddedFallback    string   `json:"embeddedFallback"`
	MissingAfterZh      []string `json:"missingAfterZh"`
	MissingAfterEnAgain []string `json:"missingAfterEnAgain"`
}

type redesignI18nInitialCase struct {
	Locale      string  `json:"locale"`
	StoredValue *string `json:"storedValue"`
}

type redesignI18nInitialResult struct {
	StoredZhBrowserEn     redesignI18nInitialCase `json:"storedZhBrowserEn"`
	StoredEnBrowserZh     redesignI18nInitialCase `json:"storedEnBrowserZh"`
	InvalidSavedBrowserZh redesignI18nInitialCase `json:"invalidSavedBrowserZh"`
	NullBrowserZh         redesignI18nInitialCase `json:"nullBrowserZh"`
	BrowserZhHans         redesignI18nInitialCase `json:"browserZhHans"`
	BrowserUpperZh        redesignI18nInitialCase `json:"browserUpperZh"`
	BrowserEn             redesignI18nInitialCase `json:"browserEn"`
	EmptyBrowser          redesignI18nInitialCase `json:"emptyBrowser"`
}

type redesignI18nStorageFailureResult struct {
	EvaluationError    string   `json:"evaluationError"`
	InitialLocale      string   `json:"initialLocale"`
	AfterLocale        string   `json:"afterLocale"`
	AfterLang          string   `json:"afterLang"`
	Seen               []string `json:"seen"`
	Missing            []string `json:"missing"`
	StoredAfterRestore *string  `json:"storedAfterRestore"`
}
