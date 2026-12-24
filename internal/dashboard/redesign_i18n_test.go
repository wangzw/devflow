package dashboard

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var redesignZhEntryRE = regexp.MustCompile(`(?m)^\s*("(?:\\.|[^"\\])*")\s*:\s*("(?:\\.|[^"\\])*")\s*,?\s*$`)

// TestRedesignI18n verifies the shared i18n module and the complete Chinese
// catalog: explicit keys, placeholders, plural selection, missing-key tracking,
// storage failures, browser-language detection, <html lang> and module
// boundaries.
func TestRedesignI18n(t *testing.T) {
	t.Parallel()
	var catalogKeys []string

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
		for _, name := range []string{"index.html", "style.css", "app.js"} {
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
		if len(matches) == 0 {
			t.Fatal("shared/locale-zh.js has no catalog entries")
		}
		entries := make(map[string]string, len(matches))
		for _, match := range matches {
			key, keyErr := strconv.Unquote(match[1])
			value, valueErr := strconv.Unquote(match[2])
			if keyErr != nil || valueErr != nil {
				t.Fatalf("shared/locale-zh.js has unreadable catalog entry %q / %q: %v / %v",
					match[1], match[2], keyErr, valueErr)
			}
			if _, duplicate := entries[key]; duplicate {
				t.Errorf("shared/locale-zh.js has duplicate key %q", key)
			}
			if value == "" {
				t.Errorf("shared/locale-zh.js has empty translation for %q", key)
			}
			entries[key] = value
		}
		catalogKeys = make([]string, 0, len(entries))
		for key := range entries {
			catalogKeys = append(catalogKeys, key)
		}
		slices.Sort(catalogKeys)
		placeholderRE := regexp.MustCompile(`\{(\w+)\}`)
		for key, value := range entries {
			keyPlaceholders := redesignPlaceholders(placeholderRE, key)
			valuePlaceholders := redesignPlaceholders(placeholderRE, value)
			if !slices.Equal(keyPlaceholders, valuePlaceholders) {
				t.Errorf("shared/locale-zh.js key %q placeholders %v do not match translation %q placeholders %v",
					key, keyPlaceholders, value, valuePlaceholders)
			}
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
				zhKeys: zhKeys.slice().sort(),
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
			collected.placeholderFailures = [];
			for (const key of zhKeys) {
				if (mod.t(key) !== zhMod.ZH[key]) {
					collected.catalogMismatches.push(key);
				}
				const names = Array.from(key.matchAll(/\{(\w+)\}/g)).map((match) => match[1]);
				if (names.length > 0) {
					const params = {};
					for (const name of names) {
						params[name] = "⟦" + name + "⟧";
					}
					const text = mod.t(key, params);
					if (/\{\w+\}/.test(text) || names.some((name) => !text.includes("⟦" + name + "⟧"))) {
						collected.placeholderFailures.push(key);
					}
				}
			}
			collected.tnZh = {
				one: mod.tn(1, "{n} unit", "{n} units"),
				many: mod.tn(2, "{n} unit", "{n} units"),
				grouped: mod.tn(1200, "{n} unit", "{n} units"),
				params: mod.tn(2, "{n} failed on train {name}", "{n} failed on train {name}", { name: "app main" }),
			};
			collected.missingAfter = Array.from(mod.missingKeys()).sort();
			mod.setLocale("en");
			collected.tnEn = {
				one: mod.tn(1, "{n} unit", "{n} units"),
				many: mod.tn(2, "{n} unit", "{n} units"),
				grouped: mod.tn(1200, "{n} unit", "{n} units"),
				params: mod.tn(2, "{n} failed on train {name}", "{n} failed on train {name}", { name: "app main" }),
			};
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
			"onLocale", "setLocale", "t", "tc", "tn",
		}
		if !slices.Equal(got.Exports, wantExports) {
			t.Errorf("shared/i18n.js exports = %v, want %v", got.Exports, wantExports)
		}
		if !slices.Equal(got.ZhExports, []string{"ZH"}) {
			t.Errorf("shared/locale-zh.js exports = %v, want [ZH]", got.ZhExports)
		}
		if len(catalogKeys) == 0 || got.ZhKeyCount != len(catalogKeys) || !slices.Equal(got.ZhKeys, catalogKeys) {
			t.Errorf("ZH runtime keys (%d) differ from parsed catalog keys (%d): runtime %v parsed %v",
				got.ZhKeyCount, len(catalogKeys), got.ZhKeys, catalogKeys)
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
		if len(got.PlaceholderFailures) != 0 {
			t.Errorf("catalog keys whose placeholders were not substituted = %v", got.PlaceholderFailures)
		}
		wantTnEn := redesignI18nTnResult{
			One:     "1 unit",
			Many:    "2 units",
			Grouped: "1,200 units",
			Params:  "2 failed on train app main",
		}
		wantTnZh := redesignI18nTnResult{
			One:     "1 个单元",
			Many:    "2 个单元",
			Grouped: "1,200 个单元",
			Params:  "合并列车 app main 有 2 个合并段失败",
		}
		if got.TnEn != wantTnEn {
			t.Errorf("tn English = %+v, want %+v", got.TnEn, wantTnEn)
		}
		if got.TnZh != wantTnZh {
			t.Errorf("tn Chinese = %+v, want %+v", got.TnZh, wantTnZh)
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

	t.Run("context keys", func(t *testing.T) {
		ctx := openHomepageShellPageInTimezone(t, "UTC")
		got := homepageEval[map[string]any](t, ctx, `(async () => {
			const mod = await import("/shared/i18n.js?case=context");
			mod.setLocale("en");
			const en = [mod.tc("playback", "Next"), mod.tc("playback", "Previous"), mod.tc("playback", "Step {n}", { n: 2 })];
			mod.setLocale("zh");
			const zh = [mod.tc("playback", "Next"), mod.tc("playback", "Previous"), mod.t("Next"), mod.tc("nowhere", "Next"), mod.tc("nowhere", "Step {n}", { n: 2 })];
			const missing = Array.from(mod.missingKeys()).sort();
			mod.setLocale("en");
			localStorage.removeItem("devflow.dashboard.locale");
			return { en, zh, missing };
		})()`)
		want := map[string]any{
			"en":      []any{"Next", "Previous", "Step 2"},
			"zh":      []any{"下一件", "上一件", "下一步", "Next", "Step 2"},
			"missing": []any{"nowhere|Next", "nowhere|Step {n}"},
		}
		if !jsonEqual(got, want) {
			t.Errorf("context lookups = %v, want %v", got, want)
		}
	})

	t.Run("model message descriptors in en and zh", func(t *testing.T) {
		ctx := openHomepageShellPageInTimezone(t, "UTC")
		got := homepageEval[redesignModelI18nResult](t, ctx, `(async () => {
			const trainsMod = await import("/trains.js");
			const trainsLoader = await import("/redesign/trains-loader.js");
			await trainsLoader.loadTrains();
			const mod = await import("/redesign/model.js");
			const i18n = await import("/shared/i18n.js");
`+redesignModelFixtureJS+`
			const messageText = (message) => {
				const resolve = (value) =>
					value !== null && typeof value === "object" && typeof value.key === "string"
						? messageText(value)
						: value;
				const params = {};
				for (const [key, value] of Object.entries(message.params || {})) {
					params[key] = resolve(value);
				}
				return message.one !== undefined
					? i18n.tn(message.count, message.one, message.key, params)
					: i18n.t(message.key, params);
			};
			i18n.setLocale("en");
			const coreEnModel = mod.buildModel(raw, "", {}, {});
			const observedEnModel = mod.buildModel(raw, "", observe, {});
			const coreEn = coreEnModel.attention.map((item) => messageText(item.label));
			const observedKeys = observedEnModel.attention.map((item) => item.key);
			const observedEn = observedEnModel.attention.map((item) => messageText(item.label));
			const reasonEn = observedEnModel.sessions
				.find((session) => session.name === "architect").reasons.map(messageText);
			const anomalyEn = {};
			for (const kind of Object.keys(mod.ANOMALY_KIND_NAMES)) {
				anomalyEn[kind] = i18n.t(mod.anomalyKindName(kind));
			}
			i18n.setLocale("zh");
			const coreZhModel = mod.buildModel(raw, "", {}, {});
			const observedZhModel = mod.buildModel(raw, "", observe, {});
			const coreZh = coreZhModel.attention.map((item) => messageText(item.label));
			const observedZh = observedZhModel.attention.map((item) => messageText(item.label));
			const reasonZh = observedZhModel.sessions
				.find((session) => session.name === "architect").reasons.map(messageText);
			const anomalyZh = {};
			for (const kind of Object.keys(mod.ANOMALY_KIND_NAMES)) {
				anomalyZh[kind] = i18n.t(mod.anomalyKindName(kind));
			}
			const customKind = mod.anomalyKindName("custom-kind");
			const emptyKind = mod.anomalyKindName("");
			i18n.setLocale("en");
			return {
				coreEn,
				coreZh,
				observedKeys,
				observedEn,
				observedZh,
				reasonEn,
				reasonZh,
				anomalyEn,
				anomalyZh,
				customKind,
				emptyKind,
				modelStable:
					JSON.stringify(coreEnModel.attention) === JSON.stringify(coreZhModel.attention) &&
					JSON.stringify(observedEnModel.attention) === JSON.stringify(observedZhModel.attention) &&
					JSON.stringify(coreEnModel.sessions.map((session) => session.reasons)) ===
						JSON.stringify(coreZhModel.sessions.map((session) => session.reasons)) &&
					JSON.stringify(coreEnModel.units.map((unit) => [unit.key, unit.stage, unit.status, unit.warn, unit.long, unit.ready])) ===
						JSON.stringify(coreZhModel.units.map((unit) => [unit.key, unit.stage, unit.status, unit.warn, unit.long, unit.ready])),
				missing: Array.from(i18n.missingKeys()).sort(),
			};
		})()`)
		wantCoreEn := []string{
			"3 decisions need you",
			"1 unit returned",
			"1 unit unboarded",
			"1 unit running long",
			"1 session without telemetry",
			"2 anomalies unassigned",
			"1 anomaly open over a day",
		}
		wantCoreZh := []string{
			"3 个待定事项等你处理",
			"1 个单元已退回",
			"1 个单元已下车",
			"1 个单元超过平时 5 倍",
			"1 个会话没有遥测",
			"2 条异常没有接收者",
			"1 条异常超过一天未结",
		}
		if !slices.Equal(got.CoreEn, wantCoreEn) {
			t.Errorf("core model attention en = %v, want %v", got.CoreEn, wantCoreEn)
		}
		if !slices.Equal(got.CoreZh, wantCoreZh) {
			t.Errorf("core model attention zh = %v, want %v", got.CoreZh, wantCoreZh)
		}
		wantObservedKeys := []string{
			"needs", "train-down", "train-paused", "train-failed",
			"returned", "unboarded", "long", "telemetry", "unassigned", "stalled",
		}
		if !slices.Equal(got.ObservedKeys, wantObservedKeys) {
			t.Errorf("observed attention keys = %v, want %v", got.ObservedKeys, wantObservedKeys)
		}
		wantObservedEn := []string{
			"3 decisions need you",
			"2 trains broken or failed",
			"Train app paused: Paused",
			"1 failed on train app main",
			"1 unit returned",
			"1 unit unboarded",
			"1 unit running long",
			"1 session without telemetry",
			"2 anomalies unassigned",
			"1 anomaly open over a day",
		}
		wantObservedZh := []string{
			"3 个待定事项等你处理",
			"2 个合并列车断枝或失败",
			"合并列车 app paused：已暂停",
			"合并列车 app main 有 1 个合并段失败",
			"1 个单元已退回",
			"1 个单元已下车",
			"1 个单元超过平时 5 倍",
			"1 个会话没有遥测",
			"2 条异常没有接收者",
			"1 条异常超过一天未结",
		}
		if !slices.Equal(got.ObservedEn, wantObservedEn) {
			t.Errorf("observed model attention en = %v, want %v", got.ObservedEn, wantObservedEn)
		}
		if !slices.Equal(got.ObservedZh, wantObservedZh) {
			t.Errorf("observed model attention zh = %v, want %v", got.ObservedZh, wantObservedZh)
		}
		wantReasonEn := []string{"No telemetry received", "1 open wait", "1 returned or unboarded"}
		wantReasonZh := []string{"没有收到遥测", "1 条等待未结束", "1 个已退回或已下车"}
		if !slices.Equal(got.ReasonEn, wantReasonEn) {
			t.Errorf("session reason descriptors en = %v, want %v", got.ReasonEn, wantReasonEn)
		}
		if !slices.Equal(got.ReasonZh, wantReasonZh) {
			t.Errorf("session reason descriptors zh = %v, want %v", got.ReasonZh, wantReasonZh)
		}
		if got.AnomalyEn["notification-shelved"] != "notification changes shelved" ||
			got.AnomalyZh["notification-shelved"] != "有搁置的通知变化" ||
			got.AnomalyEn["overdue"] != "overdue" || got.AnomalyZh["overdue"] != "超时" ||
			got.AnomalyEn["issue-unrecorded"] != "issue not recorded" ||
			got.AnomalyZh["issue-unrecorded"] != "issue 没有登记" {
			t.Errorf("anomaly kind texts en/zh = %v / %v", got.AnomalyEn, got.AnomalyZh)
		}
		for kind := range got.AnomalyEn {
			if got.AnomalyEn[kind] == "" || got.AnomalyZh[kind] == "" || got.AnomalyEn[kind] == got.AnomalyZh[kind] {
				t.Errorf("anomaly kind %q not translated: en %q zh %q", kind, got.AnomalyEn[kind], got.AnomalyZh[kind])
			}
		}
		if got.CustomKind != "custom-kind" || got.EmptyKind != "unknown" {
			t.Errorf("fallback anomaly kinds = %q / %q, want custom-kind/unknown", got.CustomKind, got.EmptyKind)
		}
		if !got.ModelStable {
			t.Error("model output changed when interface locale changed")
		}
		if len(got.Missing) != 0 {
			t.Errorf("missing keys for model descriptors = %v, want empty", got.Missing)
		}
	})

	t.Run("complete Now in en and zh", func(t *testing.T) {
		ctx := openRedesignKernelTestPage(t)
		evaluateRedesignNowKernelChecks(t, ctx, `
  const at = (secondsAgo) => new Date(Date.parse("2026-12-20T12:00:00Z") - secondsAgo * 1000).toISOString();
  const dep = (id) => ({
    kind: "dependency",
    text: "waiting for Unit " + id,
    item: { project: "example/app", id, kind: "unit", title: "Unit " + id,
      issue: "example/app#" + id, status: "In progress" },
  });
  const waiting = [];
  for (let id = 0; id < 15; id += 1) {
    waiting.push({
      ...mkWaiting("example/app", id, at(600 - id * 10)),
      kind: id % 3 === 2 ? "blocker" : "decision",
      context: id < 3 ? "Raw context " + id : "",
      options: id === 0 ? ["Raw option A", "Raw option B"] : [],
      recommendation: id === 0 ? "Raw recommendation" : "",
      item: id === 0 ? {
        id: 19, kind: "unit", title: "Raw blocked unit",
        issue: "example/app#19", status: "Dispatched",
      } : null,
    });
  }
  const taskUnit = mkUnit("example/app", 10, "In progress", {
    status_at: at(300), usual_seconds: 60, usual_count: 6, session: "engineer",
    item: { id: 10, kind: "unit", title: "Raw task unit", issue: "example/app#10", status: "In progress" },
  });
  const blockedTaskUnit = mkUnit("example/app", 11, "Dispatched", {
    status_at: at(120),
    blocked: [{ kind: "pending", item: null, text: "Need a decision" }],
    item: { id: 11, kind: "unit", title: "Raw blocked task unit", issue: "example/app#11", status: "Dispatched" },
  });
  const task = {
    project: "example/app",
    owner: "architect",
    item: { id: 9, kind: "task", title: "Raw task title", issue: "example/app#9", status: "In progress" },
    summary: "2 units",
    waits: [{
      project: "example/app", id: 80, kind: "answer", waited_session: "architect",
      waited_item: null, reason: "Raw task wait", started_at: at(900),
      work_item: { id: 9, kind: "task", title: "Raw task title", issue: "example/app#9", status: "In progress" },
    }],
    units: [taskUnit, blockedTaskUnit],
    all_units: [taskUnit, blockedTaskUnit],
    total_units: 2,
    landed_units: 0,
  };
  const anomalies = [];
  const kinds = ["overdue", "notification-shelved", "issue-unrecorded", "wait-overdue"];
  for (let index = 0; index < 8; index += 1) {
    const kind = kinds[index % kinds.length];
    const recipients = index % 2 === 0 ? [] : ["architect"];
    anomalies.push({
      project: "example/app", id: "a" + index, kind,
      since: at(index < 2 ? 7200 : index < 5 ? 1800 : 120),
      recipients,
    });
  }
  const sessionUnitRef = (id, status) => ({
    project: "example/app",
    item: { id, kind: "unit", title: "Unit " + id, issue: "example/app#" + id, status },
  });
  const raw = baseRaw({
    projects: ["example/app"],
    waiting,
    decisions: [
      { project: "example/app", id: 1, category: "user", question: "Raw user decision", at: at(90) },
      { project: "example/app", id: 2, source: "agent", question: "Raw agent decision", at: at(120) },
    ],
    anomaly_summary: {
      windows: { "7d": { raised: 2, cleared: 1, dismissed: 3, recurring: 4 } },
      active_details: [],
    },
    anomalies,
    active: {
      tasks: [task],
      units: [
        mkUnit("example/app", 1, "In progress", {
          status_at: at(300), usual_seconds: 60, usual_count: 6, session: "engineer",
          item: { id: 1, kind: "unit", title: "Raw unit title", issue: "example/app#1", status: "In progress" },
        }),
        mkUnit("example/app", 2, "Dispatched", { status_at: at(600), blocked: [dep(1)] }),
        mkUnit("example/app", 3, "Dispatched", { status_at: at(600) }),
        mkUnit("example/app", 4, "Dispatched", { status_at: at(600), blocked: [dep(2)] }),
      ],
    },
    sessions: [
      mkSession("engineer", {
        owner_units: [sessionUnitRef(41, "In progress")],
        assignee_units: [sessionUnitRef(42, "Dispatched"), sessionUnitRef(43, "In progress")],
        waits: [{
          kind: "answer", waited_session: "architect", waited_item: null,
          reason: "Raw session wait", started_at: at(600), work_item: null,
        }],
        last_recorded: at(300), registered_at: at(7200), last_received: at(60),
        last_queried_at: at(120), wake: "peers",
      }),
      mkSession("architect", {
        no_telemetry_received: true, last_recorded: null, registered_at: null,
        last_received: null, last_queried_at: null, wake: "ineffective",
      }),
    ],
    finished: [
      { project: "example/app",
        item: { id: 4, kind: "unit", title: "Raw finished title", issue: "example/app#4", status: "Landed" },
        ended_at: at(300), session: "engineer" },
    ],
    activity: [
      { kind: "unit", at: at(30), unit: {
        project: "example/app", session: "engineer", status: "In progress",
        item: { id: 1, kind: "unit", title: "Raw activity unit", issue: "example/app#1", status: "In progress" },
      } },
      { kind: "finished", at: at(60), entry: {
        project: "example/app", session: "engineer",
        item: { id: 4, kind: "task", title: "Raw activity task", issue: "example/app#4", status: "Landed" },
      } },
      { kind: "decision", at: at(90), decision: {
        project: "example/app", id: 1, category: "user", question: "Raw user decision",
      } },
      { kind: "decision", at: at(120), decision: {
        project: "example/app", id: 2, category: "agent", question: "Raw agent decision",
      } },
      { kind: "needs", at: at(150), pending: {
        project: "example/app", id: 1, question: "Raw needs activity",
      } },
      { kind: "anomaly", at: at(180), anomaly: {
        project: "example/app", id: "a0", kind: "overdue",
      } },
      { kind: "unit", at: at(3600), unit: {
        project: "example/app", session: "engineer", status: "In progress",
        item: { id: 2, kind: "unit", title: "Raw old activity", issue: "example/app#2", status: "In progress" },
      } },
    ],
  });
  const mainSegments = [
    { id: 1, position: 1, kind: "fix", state: "failed", phase: "", tag: "v1",
      requested_by: "engineer-1", accepted_at: at(120), age_seconds: 120,
      blocker: { reason: "", detail: null }, failure: { job: "test", log: "boom" } },
    { id: 2, position: 2, kind: "docs", state: "passed", phase: "waiting", tag: "",
      requested_by: "", accepted_at: at(60), age_seconds: 60,
      blocker: { reason: "conflict", detail: { files: ["a.go"] } }, failure: null },
    { id: 3, position: 3, kind: "fix", state: "checking", phase: "checking", tag: "v3",
      requested_by: "engineer-3", accepted_at: at(50), age_seconds: 50,
      blocker: { reason: "", detail: null }, failure: null },
    { id: 4, position: 4, kind: "fix", state: "accepted", phase: "queued", tag: "v4",
      requested_by: "engineer-4", accepted_at: at(40), age_seconds: 40,
      blocker: { reason: "", detail: null }, failure: null },
  ];
  const mainDetail = {
    ...trainBody("main", mainSegments),
    head: "head-main", next_base: "base-main", phase: "running", observed_at: at(30),
    paused: { since: at(300), reason: "Raw pause reason" },
    breakage: { since: at(600), last_passed: "abc123", failing: { check: "unit", attempts: 2 } },
    resources: [
      { pool: "hosted", kind: "github", online: 1, busy: 0, pending: 0,
        max_concurrent_jobs: 4, in_progress: 0, available: 2 },
    ],
  };
  const fleet = fleetBody([
    fleetTarget("main", 4, 1, {
      phase: "running", source: "configured", head: "abcdef1234567890", observed_at: at(30),
    }),
    fleetTarget("quiet", 0, 0, { phase: "idle", source: "cfg", head: "head-quiet" }),
  ]);
  const report = reportBody([reportTarget("main", [landing(42, "v42")])]);
  const h = makeHarness({
    storageData: { "devflow.dashboard.last-seen": String(Date.parse("2026-12-20T11:55:00Z")) },
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
      if (url.startsWith("/api/v1/observe/trains/")) {
        const target = urlTarget(url);
        return jsonResponse(200, target === "main" ? mainDetail : trainBody(target));
      }
      if (url.startsWith("/api/v1/observe/trains?")) return jsonResponse(200, fleet);
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, report);
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  await h.flush();
  eq(Array.from(document.querySelectorAll("#content [data-block-key]"))
    .map((node) => node.getAttribute("data-block-key")), [
    "banner", "needs", "flow", "flight", "tasks", "queue",
    "sessions", "trains", "anomalies", "activity",
  ], "complete Now fixture renders ten blocks");

  const openDetails = (selector) => {
    const details = document.querySelector(selector);
    check(Boolean(details), "details present: " + selector);
    if (!details) return;
    details.open = true;
    details.dispatchEvent(new Event("toggle"));
  };
  openDetails("#needs details.disclosure");
  openDetails("#queue details.disclosure");
  document.querySelector("#flight .urow[data-unit='example/app:1'] .row-toggle").click();
  document.querySelector("#tasks article.task[data-render-key='task:example/app:9'] .row-toggle").click();
  openDetails("#sessions article.session[data-render-key='session:engineer'] details");
  openDetails("#trains article.train[data-target='main'] details");
  await h.flush();
  await h.flush();

  const text = (selector) => {
    const node = document.querySelector(selector);
    return node ? node.textContent : "";
  };
  const texts = (selector) => Array.from(document.querySelectorAll(selector)).map((node) => node.textContent);
  const queueStates = () => texts("#trains article.train[data-target='main'] ol.train-queue li.segment .segment-main .tag");
  const detailStates = () => texts("#trains article.train[data-target='main'] .train-segments .train-segment-meta")
    .map((line) => line.split(" · ").find((field) => field.startsWith("State") || field.startsWith("状态")));
  eq(queueStates(), ["failed", "passed", "checking", "accepted"], "English queue segment states");
  eq(detailStates(), ["State: failed", "State: passed", "State: checking", "State: accepted"],
    "English detail segment states");
  const en = {
    unitTitle: text("#flight .urow[data-unit='example/app:1'] .urow-text"),
    needQuestion: text("#needs article.need .need-question"),
    needWaiting: text("#needs article.need .need-head time"),
    taskTitle: text("#tasks article.task[data-render-key='task:example/app:9'] .task-title"),
    taskFoot: texts("#tasks article.task[data-render-key='task:example/app:9'] .task-foot > *"),
    unitElapsed: text("#flight .urow[data-unit='example/app:1'] .elapsed-value"),
    sessionMeta: text("#sessions article.session[data-render-key='session:engineer'] .session-meta"),
    trainHeadings: Array.from(document.querySelectorAll(
      "#trains article.train[data-target='main'] .train-detail-heading"))
      .map((node) => node.textContent),
    trainPaused: text("#trains article.train[data-target='main'] .train-detail-paused"),
    trainBreakage: text("#trains article.train[data-target='main'] .train-detail-breakage"),
    anomalyWeek: text("#anomalies-now .anomaly-week"),
    activity: text("#activity"),
  };
  check(en.unitTitle.includes("Raw unit title"), "English raw unit title");
  check(en.needQuestion === "Question 0", "English raw need question");
  check(en.needWaiting.includes("waiting 10m"), "English waiting duration");
  check(en.taskTitle === "Raw task title", "English raw task title");
  eq(en.taskFoot, ["1 in progress · 1 queued", "1 dependency step to go"],
    "English task foot has steps and no blocked count");
  eq(en.unitElapsed, "5m", "English elapsed duration");
  check(en.sessionMeta.includes("Last queried") && en.sessionMeta.includes("Wake"),
    "English session meta labels");
  eq(en.trainHeadings, ["Queued segments", "Resources"], "English train detail headings");
  check(en.trainPaused.includes("Paused since:") && en.trainPaused.includes("Raw pause reason"),
    "English train paused line keeps raw reason");
  check(en.trainBreakage.includes("Breakage since:"), "English train breakage line");
  check(en.anomalyWeek.startsWith("Last 7 days:"), "English anomaly week summary");
  check(en.activity.includes("Agent decision") && en.activity.includes("Earlier than your last visit"),
    "English activity labels");

  const beforeUrl = h.location.href;
  const beforeHistory = h.history.calls.length;
  const beforeCalls = h.calls.length;
  i18n.setLocale("zh");
  await h.flush();
  eq(document.documentElement.lang, "zh-CN", "Now language switch updates html lang");
  const zh = {
    unitTitle: text("#flight .urow[data-unit='example/app:1'] .urow-text"),
    needQuestion: text("#needs article.need .need-question"),
    needWaiting: text("#needs article.need .need-head time"),
    taskTitle: text("#tasks article.task[data-render-key='task:example/app:9'] .task-title"),
    taskFoot: texts("#tasks article.task[data-render-key='task:example/app:9'] .task-foot > *"),
    unitElapsed: text("#flight .urow[data-unit='example/app:1'] .elapsed-value"),
    sessionMeta: text("#sessions article.session[data-render-key='session:engineer'] .session-meta"),
    trainHeadings: Array.from(document.querySelectorAll(
      "#trains article.train[data-target='main'] .train-detail-heading"))
      .map((node) => node.textContent),
    trainPaused: text("#trains article.train[data-target='main'] .train-detail-paused"),
    trainBreakage: text("#trains article.train[data-target='main'] .train-detail-breakage"),
    anomalyWeek: text("#anomalies-now .anomaly-week"),
    activity: text("#activity"),
  };
  eq(zh.unitTitle, en.unitTitle, "Chinese keeps raw unit title");
  eq(zh.needQuestion, en.needQuestion, "Chinese keeps raw need question");
  eq(zh.taskTitle, en.taskTitle, "Chinese keeps raw task title");
  check(zh.needWaiting.includes("已等 10 分钟"), "Chinese waiting duration format");
  eq(zh.taskFoot, ["1 进行中 · 1 排队", "还差 1 步依赖"],
    "Chinese task foot has steps and no blocked count");
  eq(zh.unitElapsed, "5 分钟", "Chinese elapsed duration");
  check(zh.sessionMeta.includes("最近查询") && zh.sessionMeta.includes("唤醒"),
    "Chinese session meta labels");
  eq(zh.trainHeadings, ["排队的合并段", "资源"], "Chinese train detail headings");
  check(zh.trainPaused.includes("暂停于") && zh.trainPaused.includes("Raw pause reason"),
    "Chinese train paused line keeps raw reason");
  check(zh.trainBreakage.includes("断枝始于"), "Chinese train breakage line");
  eq(queueStates(), ["失败", "已通过", "检查中", "已接收"], "Chinese queue segment states");
  eq(detailStates(), ["状态：失败", "状态：已通过", "状态：检查中", "状态：已接收"],
    "Chinese detail segment states");
  check(zh.anomalyWeek.startsWith("近 7 天："), "Chinese anomaly week summary");
  check(zh.activity.includes("Agent 决策") && zh.activity.includes("以下是上次访问之前的"),
    "Chinese activity labels");
  for (const [selector, attribute, heading] of [
    ["#needs h2", "textContent", "等你处理"], [".flow", "aria-label", "单元流转"],
    ["#flight h2", "textContent", "在途单元"], ["#tasks h2", "textContent", "任务"],
    ["#queue h2", "textContent", "接下来"], ["#sessions h2", "textContent", "会话"],
    ["#trains h2", "textContent", "合并列车"],
    ["#anomalies-now h2", "textContent", "Agent 异常"],
    ["#activity h2", "textContent", "最近动态"],
  ]) {
    const node = document.querySelector(selector);
    const value = node
      ? String(attribute === "aria-label" ? node.getAttribute("aria-label") || "" : node.textContent || "")
      : "";
    check(value.includes(heading), "Chinese Now heading " + selector);
  }
  eq(h.location.href, beforeUrl, "Now language switch keeps URL");
  eq(h.history.calls.length, beforeHistory, "Now language switch keeps history");
  eq(h.calls.length, beforeCalls, "Now language switch sends no requests");
  eq(Array.from(i18n.missingKeys()).sort(), [], "complete Now fixture has no missing Chinese keys");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
	})
}

type redesignModelI18nResult struct {
	CoreEn       []string          `json:"coreEn"`
	CoreZh       []string          `json:"coreZh"`
	ObservedKeys []string          `json:"observedKeys"`
	ObservedEn   []string          `json:"observedEn"`
	ObservedZh   []string          `json:"observedZh"`
	ReasonEn     []string          `json:"reasonEn"`
	ReasonZh     []string          `json:"reasonZh"`
	AnomalyEn    map[string]string `json:"anomalyEn"`
	AnomalyZh    map[string]string `json:"anomalyZh"`
	CustomKind   string            `json:"customKind"`
	EmptyKind    string            `json:"emptyKind"`
	ModelStable  bool              `json:"modelStable"`
	Missing      []string          `json:"missing"`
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

type redesignI18nTnResult struct {
	One     string `json:"one"`
	Many    string `json:"many"`
	Grouped string `json:"grouped"`
	Params  string `json:"params"`
}

type redesignI18nRuntimeResult struct {
	Exports             []string                 `json:"exports"`
	ZhExports           []string                 `json:"zhExports"`
	ZhKeys              []string                 `json:"zhKeys"`
	ZhKeyCount          int                      `json:"zhKeyCount"`
	ZhAllStrings        bool                     `json:"zhAllStrings"`
	TnEn                redesignI18nTnResult     `json:"tnEn"`
	TnZh                redesignI18nTnResult     `json:"tnZh"`
	PlaceholderFailures []string                 `json:"placeholderFailures"`
	StoredBefore        *string                  `json:"storedBefore"`
	InitialLocale       string                   `json:"initialLocale"`
	BrowserLanguage     string                   `json:"browserLanguage"`
	Detect              redesignI18nDetectResult `json:"detect"`
	En                  redesignI18nLocaleResult `json:"en"`
	Zh                  redesignI18nLocaleResult `json:"zh"`
	ApplyZhLang         string                   `json:"applyZhLang"`
	ApplyEnLang         string                   `json:"applyEnLang"`
	MissingBefore       []string                 `json:"missingBefore"`
	CatalogMismatches   []string                 `json:"catalogMismatches"`
	MissingAfter        []string                 `json:"missingAfter"`
	ListenerSeen        []string                 `json:"listenerSeen"`
	FinalLocale         string                   `json:"finalLocale"`
	FinalLang           string                   `json:"finalLang"`
	FinalStorage        string                   `json:"finalStorage"`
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

func redesignPlaceholders(re *regexp.Regexp, text string) []string {
	matches := re.FindAllStringSubmatch(text, -1)
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, match[1])
	}
	slices.Sort(names)
	return names
}

// TestRedesignI18nListSeparator checks that the Now view joins items of one
// kind, such as idle target names and the sessions handling an anomaly, with
// the catalogue's list separator, "、" in Chinese and ", " in English, while
// fields of different kinds keep " · " in both languages.
func TestRedesignI18nListSeparator(t *testing.T) {
	t.Parallel()
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  eq(i18n.t(", "), ", ", "English list separator");
  eq(i18n.t(" · "), " · ", "English field separator");
  i18n.setLocale("zh");
  eq(i18n.t(", "), "、", "Chinese list separator");
  eq(i18n.t(" · "), " · ", "Chinese field separator");
  i18n.setLocale("en");

  const fleetByProject = {
    "example/app": fleetBody([
      fleetTarget("idle-a", 0, 0, { phase: "idle" }),
      fleetTarget("idle-b", 0, 0, { phase: "idle" }),
      fleetTarget("run", 0, 0, { phase: "running" }),
    ]),
    "example/web": fleetBody([fleetTarget("main", 0, 0, { phase: "running" })]),
  };
  const raw = baseRaw({
    projects: ["example/app", "example/web"],
    anomalies: [{
      project: "example/app", id: 1, kind: "overdue", since: "2026-12-20T11:50:00Z",
      recipients: ["architect", "engineer-1"], text: "raw anomaly",
    }],
    anomaly_summary: {
      active: 1,
      windows: { "7d": { raised: 1, cleared: 0, dismissed: 0, recurring: 0 } },
      improvement_signals: [],
      active_details: [],
    },
  });
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
      if (url.startsWith("/api/v1/observe/trains/")) return jsonResponse(200, trainBody(urlTarget(url)));
      if (url.startsWith("/api/v1/observe/trains?")) {
        return jsonResponse(200, fleetByProject[urlProject(url)] || fleetBody([]));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();
  const idleLine = () => document.querySelector('.train-group[data-render-key="train-group:example/app"] .train-idle');
  const handled = () => document.querySelector("#anomalies-now .anomaly-groups > li .muted");
  const week = () => document.querySelector("#anomalies-now .anomaly-week");
  check(Boolean(idleLine()), "idle targets folded into one line");
  eq(idleLine() && idleLine().getAttribute("title"), "idle-a, idle-b", "English idle names");
  eq(idleLine() && idleLine().textContent, "2 idle targets: idle-a, idle-b", "English idle line");
  eq(handled() && handled().textContent, "handled by architect, engineer-1", "English handling sessions");
  eq(week() && week().textContent, "Last 7 days: 1 raised · 0 cleared · 0 dismissed · 0 recurring",
    "English weekly fields");

  i18n.setLocale("zh");
  await h.flush();
  eq(idleLine() && idleLine().getAttribute("title"), "idle-a、idle-b", "Chinese idle names");
  eq(idleLine() && idleLine().textContent, "2 个空闲的 target：idle-a、idle-b", "Chinese idle line");
  eq(handled() && handled().textContent, "由 architect、engineer-1 处理", "Chinese handling sessions");
  eq(week() && week().textContent, "近 7 天：提出 1 · 消失 0 · 说明原因 0 · 重现 0", "Chinese weekly fields");
  eq(Array.from(i18n.missingKeys()).sort(), [], "no missing Chinese keys");
  i18n.setLocale("en");
  await h.flush();
  await h.cleanup();
`)
}

// TestRedesignI18nCatalogEscapes checks that the catalog parser reads entries
// whose keys and translations are string literals with escaped quotes and
// backslashes.
func TestRedesignI18nCatalogEscapes(t *testing.T) {
	t.Parallel()
	body := `
  "Plain": "普通",
  "Say \"{name}\" again": "再说一次“{name}”",
  "Path \\ {path}": "路径 \\ {path}",
  "Quoted \"end\"": "结尾\"引号\"",
`
	matches := redesignZhEntryRE.FindAllStringSubmatch(body, -1)
	if len(matches) != 4 {
		t.Fatalf("catalog parser read %d of 4 entries: %q", len(matches), matches)
	}
	got := make(map[string]string, len(matches))
	for _, match := range matches {
		key, keyErr := strconv.Unquote(match[1])
		value, valueErr := strconv.Unquote(match[2])
		if keyErr != nil || valueErr != nil {
			t.Fatalf("catalog parser left an unreadable literal %q / %q: %v / %v", match[1], match[2], keyErr, valueErr)
		}
		got[key] = value
	}
	want := map[string]string{
		"Plain":              "普通",
		`Say "{name}" again`: "再说一次“{name}”",
		`Path \ {path}`:      `路径 \ {path}`,
		`Quoted "end"`:       `结尾"引号"`,
	}
	for key, value := range want {
		if translation, ok := got[key]; !ok || translation != value {
			t.Errorf("catalog entry %q = %q (present %v), want %q", key, translation, ok, value)
		}
	}
}

// TestRedesignI18nDocumentLanguageOrder checks that setLocale notifies its
// listeners before it updates <html lang>, so that a listener chooses when the
// document language changes, and that the update still happens when a
// listener throws.
func TestRedesignI18nDocumentLanguageOrder(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModelTestPage(t, "UTC")
	got := homepageEval[struct {
		Seen       []string `json:"seen"`
		After      string   `json:"after"`
		Thrown     string   `json:"thrown"`
		AfterThrow string   `json:"afterThrow"`
	}](t, ctx, `(async () => {
  const mod = await import("/shared/i18n.js?case=document-language-order");
  mod.setLocale("en");
  const seen = [];
  const remove = mod.onLocale((value) => seen.push(value + ":" + document.documentElement.lang));
  mod.setLocale("zh");
  const after = document.documentElement.lang;
  remove();
  const removeThrowing = mod.onLocale(() => {
    throw new Error("listener failed");
  });
  let thrown = "";
  try {
    mod.setLocale("en");
  } catch (error) {
    thrown = error.message;
  }
  removeThrowing();
  return { seen, after, thrown, afterThrow: document.documentElement.lang };
})()`)
	if len(got.Seen) != 1 || got.Seen[0] != "zh:en" || got.After != "zh-CN" {
		t.Errorf("listener saw %v and <html lang> is %q after the switch, want [zh:en] and zh-CN", got.Seen, got.After)
	}
	if got.Thrown != "listener failed" || got.AfterThrow != "en" {
		t.Errorf("a throwing listener gave error %q and <html lang> %q, want listener failed and en", got.Thrown, got.AfterThrow)
	}
}
