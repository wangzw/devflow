package dashboard

import (
	"slices"
	"strings"
	"testing"
)

// TestRedesignI18n checks the shared i18n module: catalog lookups, plurals,
// missing-key tracking, language detection and storage, the model's messages in
// both languages and <html lang>.
func TestRedesignI18n(t *testing.T) {
	t.Parallel()
	ctx := openRedesignModelTestPage(t, "UTC")

	t.Run("runtime behavior", func(t *testing.T) {
		got := homepageEval[redesignI18nRuntimeResult](t, ctx, `(async () => {
			const mod = await import("/shared/i18n.js");
			const zhMod = await import("/shared/locale-zh.js");
			const zhKeys = Object.keys(zhMod.ZH);
			const storedBefore = localStorage.getItem("devflow.dashboard.locale");
			const collected = {
				zhAllStrings: zhKeys.length > 0 &&
					zhKeys.every((key) => typeof zhMod.ZH[key] === "string" && zhMod.ZH[key].length > 0),
				storedBefore,
				initialLocale: mod.locale(),
				browserLanguage: navigator.language,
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
			collected.tnParamsZh = mod.tn(2, "{n} failed on train {name}", "{n} failed on train {name}", { name: "app main" });
			collected.missingAfter = Array.from(mod.missingKeys()).sort();
			mod.setLocale("en");
			collected.tnParamsEn = mod.tn(2, "{n} failed on train {name}", "{n} failed on train {name}", { name: "app main" });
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

		if !got.ZhAllStrings {
			t.Error("ZH is empty or has non-string or empty values")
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
		if got.TnParamsEn != "2 failed on train app main" {
			t.Errorf("tn English with params = %q, want 2 failed on train app main", got.TnParamsEn)
		}
		if got.TnParamsZh != "合并列车 app main 有 2 个合并段失败" {
			t.Errorf("tn Chinese with params = %q, want 合并列车 app main 有 2 个合并段失败", got.TnParamsZh)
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
			const auditSource = await (await fetch("/redesign/views/audit.js")).text();
			const actionsBlock = auditSource.slice(
				auditSource.indexOf("const ANOMALY_KIND_ACTIONS = {"),
				auditSource.indexOf("\n};", auditSource.indexOf("const ANOMALY_KIND_ACTIONS = {")),
			);
			const actionTexts = [];
			for (const match of actionsBlock.matchAll(/^\s+(?:next|close): "(.*)",$/gm)) {
				actionTexts.push(match[1]);
			}
			const zhModule = await import("/shared/locale-zh.js");
			const actionsUntranslated = actionTexts.filter((text) => !zhModule.ZH[text]);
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
				actionCount: actionTexts.length,
				actionsUntranslated,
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
		wantReasonEn := []string{
			"No telemetry received", "1 open wait", "1 returned or unboarded",
			"Notifications not offered for over 10m",
		}
		wantReasonZh := []string{
			"没有收到遥测", "1 条等待未结束", "1 个已退回或已下车",
			"超过 10 分钟未交出通知",
		}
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
		if got.ActionCount == 0 || len(got.ActionsUntranslated) != 0 {
			t.Errorf("anomaly kind actions: %d texts found, untranslated = %v, want some found and none untranslated",
				got.ActionCount, got.ActionsUntranslated)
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

	t.Run("document language follows the locale listeners", func(t *testing.T) {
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
  localStorage.removeItem("devflow.dashboard.locale");
  return { seen, after, thrown, afterThrow: document.documentElement.lang };
})()`)
		if len(got.Seen) != 1 || got.Seen[0] != "zh:en" || got.After != "zh-CN" {
			t.Errorf("listener saw %v and <html lang> is %q after the switch, want [zh:en] and zh-CN", got.Seen, got.After)
		}
		if got.Thrown != "listener failed" || got.AfterThrow != "en" {
			t.Errorf("a throwing listener gave error %q and <html lang> %q, want listener failed and en", got.Thrown, got.AfterThrow)
		}
	})
}

type redesignModelI18nResult struct {
	CoreEn              []string          `json:"coreEn"`
	CoreZh              []string          `json:"coreZh"`
	ObservedKeys        []string          `json:"observedKeys"`
	ObservedEn          []string          `json:"observedEn"`
	ObservedZh          []string          `json:"observedZh"`
	ReasonEn            []string          `json:"reasonEn"`
	ReasonZh            []string          `json:"reasonZh"`
	AnomalyEn           map[string]string `json:"anomalyEn"`
	AnomalyZh           map[string]string `json:"anomalyZh"`
	ActionCount         int               `json:"actionCount"`
	ActionsUntranslated []string          `json:"actionsUntranslated"`
	CustomKind          string            `json:"customKind"`
	EmptyKind           string            `json:"emptyKind"`
	ModelStable         bool              `json:"modelStable"`
	Missing             []string          `json:"missing"`
}

func stringPointer(value string) *string {
	return &value
}

type redesignI18nLocaleResult struct {
	Locale               string `json:"locale"`
	Now                  string `json:"now"`
	UnitsReturned        string `json:"unitsReturned"`
	ProjectNotRegistered string `json:"projectNotRegistered"`
	WaitSession          string `json:"waitSession"`
	UnmatchedPlaceholder string `json:"unmatchedPlaceholder"`
	OneUnit              string `json:"oneUnit"`
	ManyUnits            string `json:"manyUnits"`
	GroupedUnits         string `json:"groupedUnits"`
	HTMLLang             string `json:"htmlLang"`
	Storage              string `json:"storage"`
}

type redesignI18nRuntimeResult struct {
	ZhAllStrings        bool                     `json:"zhAllStrings"`
	TnParamsEn          string                   `json:"tnParamsEn"`
	TnParamsZh          string                   `json:"tnParamsZh"`
	PlaceholderFailures []string                 `json:"placeholderFailures"`
	StoredBefore        *string                  `json:"storedBefore"`
	InitialLocale       string                   `json:"initialLocale"`
	BrowserLanguage     string                   `json:"browserLanguage"`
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
