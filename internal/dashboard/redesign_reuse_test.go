package dashboard

import (
	"io/fs"
	"slices"
	"testing"
)

func readSharedWebFile(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(WebFS(), name)
	if err != nil {
		t.Fatalf("read %s from WebFS: %v", name, err)
	}
	return string(data)
}

// TestSharedReuse verifies the shared time module and the reusable trains data
// module used by the redesigned Dashboard.
func TestSharedReuse(t *testing.T) {
	t.Parallel()

	t.Run("shared time module", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			timezone string
			want     sharedReuseTimeResult
		}{
			{
				name:     "UTC",
				timezone: "UTC",
				want: sharedReuseTimeResult{
					FormatLocalTime:  "2026-12-17 02:00:00 UTC+00:00",
					Invalid:          "fallback",
					Missing:          "fallback",
					Fraction:         "2026-12-17 02:00:00 UTC+00:00",
					ParsedMatches:    true,
					ParsedLiteral:    "2026-12-17 02:00:00",
					BadDateRejected:  true,
					ParseTimeValid:   true,
					ParseTimeInvalid: true,
					AbsTime:          "2026-12-17 02:00:00 UTC+00:00",
					AbsTimeMissing:   "",
					ClockTime:        "02:00",
					ClockTimeInvalid: "—",
					LocalDate:        "2026-12-17",
					LocalDateInvalid: "",
				},
			},
			{
				name:     "America/Phoenix",
				timezone: "America/Phoenix",
				want: sharedReuseTimeResult{
					FormatLocalTime:  "2026-12-16 19:00:00 UTC-07:00",
					Invalid:          "fallback",
					Missing:          "fallback",
					Fraction:         "2026-12-16 19:00:00 UTC-07:00",
					ParsedMatches:    true,
					ParsedLiteral:    "2026-12-17 02:00:00",
					BadDateRejected:  true,
					ParseTimeValid:   true,
					ParseTimeInvalid: true,
					AbsTime:          "2026-12-16 19:00:00 UTC-07:00",
					AbsTimeMissing:   "",
					ClockTime:        "19:00",
					ClockTimeInvalid: "—",
					LocalDate:        "2026-12-16",
					LocalDateInvalid: "",
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := openRedesignModulePage(t, tc.timezone)
				got := homepageEval[sharedReuseTimeResult](t, ctx, `(async () => {
					const time = await import("/shared/time.js");
					const classic = "2026-12-17T10:00:00+08:00";
					const fraction = "2026-12-17T10:00:00.987+08:00";
					const parsed = time.parseRfc3339("2026-12-17T02:00:00Z");
					return {
						formatLocalTime: time.formatLocalTime(classic, "fallback"),
						invalid: time.formatLocalTime("not-a-time", "fallback"),
						missing: time.formatLocalTime(undefined, "fallback"),
						fraction: time.formatLocalTime(fraction, "fallback"),
						parsedMatches: parsed.ms === Date.parse("2026-12-17T02:00:00Z"),
						parsedLiteral: parsed.literal,
						badDateRejected: time.parseRfc3339("2026-02-30T00:00:00Z") === null,
						parseTimeValid: time.parseTime("2026-12-17T02:00:00Z") === parsed.ms,
						parseTimeInvalid: Number.isNaN(time.parseTime("not-a-time")),
						absTime: time.absTime("2026-12-17T02:00:00Z"),
						absTimeMissing: time.absTime(""),
						clockTime: time.clockTime("2026-12-17T02:00:00Z"),
						clockTimeInvalid: time.clockTime("not-a-time"),
						localDate: time.localDate(time.parseTime("2026-12-17T02:00:00Z")),
						localDateInvalid: time.localDate(NaN),
					};
				})()`)
				if got != tc.want {
					t.Errorf("shared time result = %+v, want %+v", got, tc.want)
				}
			})
		}
	})

	t.Run("trains exports and requests", func(t *testing.T) {
		t.Parallel()
		ctx := openRedesignModulePage(t, "UTC")

		got := homepageEval[sharedReuseTrainsResult](t, ctx, `(async () => {
			const trains = await import("/trains.js");
			const fleet = trains.normalizeFleetView({
				schema: "devflow.observe.fleet/v1",
				targets: [{
					target: "main", source: "configured", phase: "", cursor: 3, head: "abc",
					next_base: "def", open_segments: 2.9, failed_segments: -1,
					broken: true, paused: false, observed_at: "2026-12-17T02:00:00Z",
				}],
			});
			const fleetEntry = fleet.targets[0];
			const report = trains.normalizeReportView({
				schema: "devflow.observe.report/v1",
				from: "2026-12-17T00:00:00Z",
				to: "bad",
				targets: [{
					target: "main",
					landed: [{
						segment_id: 7, tag: "v1", base: "b", head: "h",
						landed_at: "2026-12-17T02:05:00Z", duration_seconds: 65.8,
					}],
					retries: 2, urgent_inserts: 1, has_more: true,
				}],
				total: { landed: 1 },
				errors: [{ target: "main", cause: "x" }],
			});
			const reportEntry = report.targets[0];
			const train = trains.normalizeTrainView({
				schema: "devflow.observe.train/v1",
				target: "main",
				phase: "running",
				cursor: 2,
				observed_at: "2026-12-17T02:00:00Z",
				head: "abc",
				next_base: "def",
				segments: [{
					id: 4, position: 1, kind: "fix", branch: "b", base: "ba", head: "h",
					state: "passed", phase: "waiting", tag: "v1", requested_by: "eng",
					accepted_at: "2026-12-17T01:00:00Z", age_seconds: 61,
					blocker: { reason: "conflict", detail: { a: 1 } }, failure: null,
				}],
				breakage: { since: "bad", failing: null, last_passed: null },
				paused: null,
				resources: [{
					pool: "p", kind: "k", online: 1, busy: 0, pending: 0,
					max_concurrent_jobs: null, in_progress: 0, available: 2.5,
				}],
			});
			const fleetCases = {
				paused: trains.fleetStatus({ paused: true }),
				broken: trains.fleetStatus({ broken: true }),
				failed: trains.fleetStatus({ phase: "failed" }),
				running: trains.fleetStatus({ phase: "running" }),
				idle: trains.fleetStatus({ phase: "idle" }),
				unknown: trains.fleetStatus({ phase: "weird" }),
				fallback: trains.fleetStatus({}),
			};
			const trainCases = {
				paused: trains.trainViewStatus({ phase: "paused", paused: null, breakage: null }),
				pausedObject: trains.trainViewStatus({ paused: { since: "x", reason: "y" }, breakage: null, phase: "" }),
				broken: trains.trainViewStatus({ paused: null, breakage: { since: "x", failing: null, last_passed: null }, phase: "" }),
				failed: trains.trainViewStatus({ phase: "failed", paused: null, breakage: null }),
				running: trains.trainViewStatus({ phase: "running", paused: null, breakage: null }),
				idle: trains.trainViewStatus({ phase: "idle", paused: null, breakage: null }),
				unknown: trains.trainViewStatus({ phase: "weird", paused: null, breakage: null }),
			};
			const recent = trains.collectRecentLandings({
				targets: [
					{
						target: "main",
						landed: [
							{ segment_id: 1, tag: "a", landed_at: "2026-12-17T02:00:00Z", duration_seconds: 10 },
							{ segment_id: 2, tag: "b", landed_at: "2026-12-17T05:00:00Z", duration_seconds: 20 },
							{ segment_id: 7, tag: "g", landed_at: "2026-12-17T01:00:00Z", duration_seconds: 30 },
						],
					},
					{
						target: "release/v1",
						landed: [
							{ segment_id: 3, tag: "c", landed_at: "2026-12-17T04:00:00Z", duration_seconds: 40 },
							{ segment_id: 4, tag: "d", landed_at: "2026-12-17T03:00:00Z", duration_seconds: 50 },
							{ segment_id: 6, tag: "f", landed_at: "", duration_seconds: 60 },
						],
					},
				],
			});
			const statusMap = (cases) => Object.fromEntries(
				Object.entries(cases).map(([key, value]) => [key, value.key + ":" + value.label]),
			);
			const durationInputs = {
				zero: 0, small: 59, minute: 60, mixed: 65, hour: 3600,
				hourMixed: 3661, hours: 7200, negative: -5, invalid: "bad", decimal: 59.9,
			};
			return {
				fleetURL: trains.observeFleetURL("example/app"),
				reportURL: trains.observeReportURL("example/app"),
				trainURL: trains.observeTrainURL("example/app", "release/v1"),
				encodedTarget: trains.encodeTarget("release/v1"),
				unavailableMessage: trains.TRAINS_UNAVAILABLE_MESSAGE,
				fleetNormalized:
					fleet.schema === "devflow.observe.fleet/v1" &&
					fleet.targets.length === 1 &&
					fleetEntry.target === "main" &&
					fleetEntry.source === "configured" &&
					fleetEntry.phase === "unknown" &&
					fleetEntry.cursor === 3 &&
					fleetEntry.head === "abc" &&
					fleetEntry.next_base === "def" &&
					fleetEntry.open_segments === 2 &&
					fleetEntry.failed_segments === 0 &&
					fleetEntry.broken === true &&
					fleetEntry.paused === false &&
					fleetEntry.observed_at === "2026-12-17T02:00:00Z",
				reportNormalized:
					report.schema === "devflow.observe.report/v1" &&
					report.from === "2026-12-17T00:00:00Z" &&
					report.to === "" &&
					report.targets.length === 1 &&
					reportEntry.target === "main" &&
					reportEntry.landed.length === 1 &&
					reportEntry.landed[0].segment_id === 7 &&
					reportEntry.landed[0].tag === "v1" &&
					reportEntry.landed[0].landed_at === "2026-12-17T02:05:00Z" &&
					reportEntry.landed[0].duration_seconds === 65 &&
					reportEntry.retries === 2 &&
					reportEntry.urgent_inserts === 1 &&
					reportEntry.has_more === true &&
					report.total.landed === 1 &&
					report.errors.length === 1 &&
					report.errors[0].target === "main" &&
					report.errors[0].cause === "x",
				trainNormalized:
					train.schema === "devflow.observe.train/v1" &&
					train.target === "main" &&
					train.phase === "running" &&
					train.cursor === 2 &&
					train.observed_at === "2026-12-17T02:00:00Z" &&
					train.head === "abc" &&
					train.next_base === "def" &&
					train.segments.length === 1 &&
					train.segments[0].id === 4 &&
					train.segments[0].position === 1 &&
					train.segments[0].blocker.reason === "conflict" &&
					train.segments[0].blocker.detail.a === 1 &&
					train.segments[0].failure === null &&
					train.paused === null &&
					train.breakage.since === "" &&
					train.breakage.failing === null &&
					train.resources.length === 1 &&
					train.resources[0].pool === "p" &&
					train.resources[0].max_concurrent_jobs === null &&
					train.resources[0].available === 2.5,
				fleetStatuses: statusMap(fleetCases),
				trainStatuses: statusMap(trainCases),
				recentKeys: recent.map((entry) => Object.keys(entry).sort().join(",")),
				recentIDs: recent.map((entry) => entry.segment_id),
				recentTargets: recent.map((entry) => entry.target),
				recentShape: recent.every((entry) =>
					JSON.stringify(Object.keys(entry).sort()) ===
					JSON.stringify(["check_pr", "duration_seconds", "landed_at", "segment_id", "tag", "target"]),
				),
				durations: Object.fromEntries(
					Object.entries(durationInputs).map(([key, value]) => [key, trains.formatTrainDuration(value)]),
				),
				trainTime: trains.formatTrainTime("2026-12-17T02:00:00Z"),
				trainTimeInvalid: trains.formatTrainTime("not-a-time"),
			};
		})()`)

		if got.FleetURL != "/api/v1/observe/trains?project=example%2Fapp" {
			t.Errorf("observeFleetURL = %q", got.FleetURL)
		}
		if got.ReportURL != "/api/v1/observe/report?project=example%2Fapp" {
			t.Errorf("observeReportURL = %q", got.ReportURL)
		}
		if got.TrainURL != "/api/v1/observe/trains/release~v1?project=example%2Fapp" {
			t.Errorf("observeTrainURL = %q", got.TrainURL)
		}
		if got.EncodedTarget != "release~v1" {
			t.Errorf("encodeTarget = %q, want release~v1", got.EncodedTarget)
		}
		if got.UnavailableMessage != "Trains data unavailable." {
			t.Errorf("TRAINS_UNAVAILABLE_MESSAGE = %q", got.UnavailableMessage)
		}
		if !got.FleetNormalized || !got.ReportNormalized || !got.TrainNormalized {
			t.Errorf("normalization mismatch: fleet=%v report=%v train=%v",
				got.FleetNormalized, got.ReportNormalized, got.TrainNormalized)
		}
		wantFleetStatuses := map[string]string{
			"paused": "paused:Paused", "broken": "broken:Broken", "failed": "failed:Failed",
			"running": "running:Running", "idle": "idle:Idle", "unknown": "unknown:Disconnected",
			"fallback": "unknown:Disconnected",
		}
		for key, want := range wantFleetStatuses {
			if got.FleetStatuses[key] != want {
				t.Errorf("fleetStatus(%s) = %q, want %q", key, got.FleetStatuses[key], want)
			}
		}
		wantTrainStatuses := map[string]string{
			"paused": "paused:Paused", "pausedObject": "paused:Paused", "broken": "broken:Broken",
			"failed": "failed:Failed", "running": "running:Running", "idle": "idle:Idle",
			"unknown": "unknown:Disconnected",
		}
		for key, want := range wantTrainStatuses {
			if got.TrainStatuses[key] != want {
				t.Errorf("trainViewStatus(%s) = %q, want %q", key, got.TrainStatuses[key], want)
			}
		}
		if !slices.Equal(got.RecentIDs, []int{2, 3, 4, 1, 7}) {
			t.Errorf("recent landing IDs = %v, want [2 3 4 1 7]", got.RecentIDs)
		}
		if !slices.Equal(got.RecentTargets, []string{"main", "release/v1", "release/v1", "main", "main"}) {
			t.Errorf("recent landing targets = %v", got.RecentTargets)
		}
		if !got.RecentShape || len(got.RecentKeys) != 5 {
			t.Errorf("recent landing shape = %v (keys %v), want 5 entries with fixed keys", got.RecentShape, got.RecentKeys)
		}
		wantDurations := map[string]string{
			"zero": "0s", "small": "59s", "minute": "1m (60s)", "mixed": "1m 5s (65s)",
			"hour": "1h (3600s)", "hourMixed": "1h 1m 1s (3661s)", "hours": "2h (7200s)",
			"negative": "0s", "invalid": "0s", "decimal": "59s",
		}
		for key, want := range wantDurations {
			if got.Durations[key] != want {
				t.Errorf("formatTrainDuration(%s) = %q, want %q", key, got.Durations[key], want)
			}
		}
		if got.TrainTime != "2026-12-17 02:00:00 UTC+00:00" {
			t.Errorf("formatTrainTime = %q", got.TrainTime)
		}
		if got.TrainTimeInvalid != "—" {
			t.Errorf("formatTrainTime invalid = %q, want —", got.TrainTimeInvalid)
		}

		success := homepageEval[sharedReuseRequestSuccess](t, ctx, `(async () => {
			const trains = await import("/trains.js");
			const calls = [];
			const controllers = new Set();
			let activeControllers = -1;
			let receiver = null;
			const transport = {
				controllers,
				async fetch(input, init) {
					receiver = this;
					activeControllers = controllers.size;
					calls.push({
						url: input,
						method: init.method,
						cache: init.cache,
						accept: init.headers.Accept,
						headerNames: Object.keys(init.headers),
						hasSignal: Boolean(init.signal && typeof init.signal.addEventListener === "function"),
					});
					if (input.startsWith("/api/v1/observe/trains?")) {
						return { status: 200, json: async () => ({ schema: "devflow.observe.fleet/v1", targets: [] }) };
					}
					if (input.startsWith("/api/v1/observe/report")) {
						return { status: 200, json: async () => ({ schema: "devflow.observe.report/v1", targets: [] }) };
					}
					return { status: 200, json: async () => ({ schema: "devflow.observe.train/v1", target: "release/v1" }) };
				},
			};
			const fleet = await trains.requestObserveFleet("example/app", transport);
			const report = await trains.requestObserveReport("example/app", transport);
			const train = await trains.requestObserveTrain("example/app", "release/v1", transport);
			return {
				calls,
				fleetKind: fleet.kind,
				fleetSchema: fleet.kind === "ok" ? fleet.body.schema : "",
				reportKind: report.kind,
				reportSchema: report.kind === "ok" ? report.body.schema : "",
				trainKind: train.kind,
				trainSchema: train.kind === "ok" ? train.body.schema : "",
				activeControllers,
				remainingControllers: controllers.size,
				receiverIsTransport: receiver === transport,
			};
		})()`)

		wantURLs := []string{
			"/api/v1/observe/trains?project=example%2Fapp",
			"/api/v1/observe/report?project=example%2Fapp",
			"/api/v1/observe/trains/release~v1?project=example%2Fapp",
		}
		if len(success.Calls) != len(wantURLs) {
			t.Fatalf("observe request calls = %d, want %d", len(success.Calls), len(wantURLs))
		}
		for i, call := range success.Calls {
			if call.URL != wantURLs[i] {
				t.Errorf("request %d URL = %q, want %q", i, call.URL, wantURLs[i])
			}
			if call.Method != "GET" || call.Cache != "no-store" {
				t.Errorf("request %d method/cache = %q/%q, want GET/no-store", i, call.Method, call.Cache)
			}
			if call.Accept != "application/vnd.devflow.observe+json; version=1" {
				t.Errorf("request %d Accept = %q", i, call.Accept)
			}
			if !slices.Equal(call.HeaderNames, []string{"Accept"}) {
				t.Errorf("request %d header names = %v, want only Accept", i, call.HeaderNames)
			}
			if !call.HasSignal {
				t.Errorf("request %d has no abort signal", i)
			}
		}
		if success.ActiveControllers != 1 || success.RemainingControllers != 0 {
			t.Errorf("controllers during/after request = %d/%d, want 1/0",
				success.ActiveControllers, success.RemainingControllers)
		}
		if !success.ReceiverIsTransport {
			t.Error("observe transport fetch was called without the transport receiver")
		}
		if success.FleetKind != "ok" || success.FleetSchema != "devflow.observe.fleet/v1" ||
			success.ReportKind != "ok" || success.ReportSchema != "devflow.observe.report/v1" ||
			success.TrainKind != "ok" || success.TrainSchema != "devflow.observe.train/v1" {
			t.Errorf("request success results = %+v", success)
		}

		errors := homepageEval[sharedReuseRequestErrors](t, ctx, `(async () => {
			const trains = await import("/trains.js");
			const respond = (status, body, throwJSON = false) => ({
				fetch: async () => ({
					status,
					json: async () => {
						if (throwJSON) {
							throw new Error("bad json");
						}
						return body;
					},
				}),
			});
			const missing = await trains.requestObserveFleet("example/app", {});
			const unavailable = await trains.requestObserveFleet("example/app", respond(404, null));
			const urn = await trains.requestObserveReport("example/app", respond(400, {
				type: "urn:devflow:invalid-argument", detail: "missing project",
			}));
			const urnNoDetail = await trains.requestObserveReport("example/app", respond(400, {
				type: "urn:devflow:invalid-argument", detail: "",
			}));
			const httpError = await trains.requestObserveReport("example/app", respond(500, {
				type: "Other", detail: "boom",
			}));
			const schema = await trains.requestObserveTrain("example/app", "main", respond(200, {
				schema: "wrong",
			}));
			const badJSON = await trains.requestObserveTrain("example/app", "main", respond(200, null, true));
			const network = await trains.requestObserveFleet("example/app", {
				fetch: async () => {
					throw new Error("offline");
				},
			});

			const originalSetTimeout = globalThis.setTimeout;
			let timeoutDelay = -1;
			globalThis.setTimeout = (handler, delay) => {
				timeoutDelay = delay;
				Promise.resolve().then(() => handler());
				return 999999;
			};
			let timeoutAborted = false;
			const timeoutControllers = new Set();
			let timeoutMessage = "";
			try {
				const result = await trains.requestObserveFleet("example/app", {
					controllers: timeoutControllers,
					fetch: (input, init) => new Promise((resolve, reject) => {
						init.signal.addEventListener("abort", () => {
							timeoutAborted = true;
							reject(new Error("aborted"));
						});
					}),
				});
				timeoutMessage = result.kind === "error" ? result.message : "";
			} finally {
				globalThis.setTimeout = originalSetTimeout;
			}
			return {
				missingTransport: missing.kind === "error" ? missing.message : "",
				unavailableKind: unavailable.kind,
				unavailableKeys: Object.keys(unavailable).sort().join(","),
				urnMessage: urn.kind === "error" ? urn.message : "",
				urnNoDetailMessage: urnNoDetail.kind === "error" ? urnNoDetail.message : "",
				httpMessage: httpError.kind === "error" ? httpError.message : "",
				schemaMessage: schema.kind === "error" ? schema.message : "",
				badJSONMessage: badJSON.kind === "error" ? badJSON.message : "",
				networkMessage: network.kind === "error" ? network.message : "",
				timeoutMessage,
				timeoutDelay,
				timeoutAborted,
				timeoutControllersRemaining: timeoutControllers.size,
			};
		})()`)

		if errors.MissingTransport != "Request failed" {
			t.Errorf("missing transport message = %q, want Request failed", errors.MissingTransport)
		}
		if errors.UnavailableKind != "unavailable" || errors.UnavailableKeys != "kind" {
			t.Errorf("404 result = kind %q keys %q, want unavailable without extras",
				errors.UnavailableKind, errors.UnavailableKeys)
		}
		if errors.URNMessage != "urn:devflow:invalid-argument: missing project" {
			t.Errorf("URN error message = %q", errors.URNMessage)
		}
		if errors.URNNoDetailMessage != "urn:devflow:invalid-argument" {
			t.Errorf("URN error message without detail = %q", errors.URNNoDetailMessage)
		}
		if errors.HTTPMessage != "Observe request failed (HTTP 500)" {
			t.Errorf("HTTP error message = %q", errors.HTTPMessage)
		}
		if errors.SchemaMessage != "Unexpected observe response" || errors.BadJSONMessage != "Unexpected observe response" {
			t.Errorf("schema messages = %q / %q, want Unexpected observe response",
				errors.SchemaMessage, errors.BadJSONMessage)
		}
		if errors.NetworkMessage != "Request failed" {
			t.Errorf("network error message = %q, want Request failed", errors.NetworkMessage)
		}
		if errors.TimeoutMessage != "Request timed out" || errors.TimeoutDelay != 10000 || !errors.TimeoutAborted {
			t.Errorf("timeout result = %+v, want Request timed out after 10000ms abort", errors)
		}
		if errors.TimeoutControllersRemaining != 0 {
			t.Errorf("timeout controllers remaining = %d, want 0", errors.TimeoutControllersRemaining)
		}
	})

	t.Run("train view revalidates with the last ETag", func(t *testing.T) {
		t.Parallel()
		ctx := openRedesignModulePage(t, "UTC")

		got := homepageEval[sharedReuseTrainRevalidation](t, ctx, `(async () => {
			const trains = await import("/trains.js");
			const etag = 'W/"train-1"';
			const conditional = [];
			const transport = {
				async fetch(input, init) {
					const sent = init.headers["If-None-Match"];
					conditional.push(sent === undefined ? "" : sent);
					if (sent === etag) {
						return { status: 304, headers: new Headers(), json: async () => { throw new Error("no body"); } };
					}
					return {
						status: 200,
						headers: new Headers({ ETag: etag }),
						json: async () => ({ schema: "devflow.observe.train/v1", target: "main", phase: "running" }),
					};
				},
			};
			const first = await trains.requestObserveTrain("example/app", "main", transport);
			const second = await trains.requestObserveTrain("example/app", "main", transport);
			return {
				conditional,
				secondKind: second.kind,
				secondSameBody: second.kind === "ok" && second.body === first.body,
			};
		})()`)

		if !slices.Equal(got.Conditional, []string{"", `W/"train-1"`}) {
			t.Errorf("If-None-Match per request = %q, want none then the first ETag", got.Conditional)
		}
		if got.SecondKind != "ok" {
			t.Errorf("304 result kind = %q, want ok", got.SecondKind)
		}
		if !got.SecondSameBody {
			t.Error("304 did not reuse the previous train view")
		}
	})
}

type sharedReuseTimeResult struct {
	FormatLocalTime  string `json:"formatLocalTime"`
	Invalid          string `json:"invalid"`
	Missing          string `json:"missing"`
	Fraction         string `json:"fraction"`
	ParsedMatches    bool   `json:"parsedMatches"`
	ParsedLiteral    string `json:"parsedLiteral"`
	BadDateRejected  bool   `json:"badDateRejected"`
	ParseTimeValid   bool   `json:"parseTimeValid"`
	ParseTimeInvalid bool   `json:"parseTimeInvalid"`
	AbsTime          string `json:"absTime"`
	AbsTimeMissing   string `json:"absTimeMissing"`
	ClockTime        string `json:"clockTime"`
	ClockTimeInvalid string `json:"clockTimeInvalid"`
	LocalDate        string `json:"localDate"`
	LocalDateInvalid string `json:"localDateInvalid"`
}

type sharedReuseTrainsResult struct {
	FleetURL           string            `json:"fleetURL"`
	ReportURL          string            `json:"reportURL"`
	TrainURL           string            `json:"trainURL"`
	EncodedTarget      string            `json:"encodedTarget"`
	UnavailableMessage string            `json:"unavailableMessage"`
	FleetNormalized    bool              `json:"fleetNormalized"`
	ReportNormalized   bool              `json:"reportNormalized"`
	TrainNormalized    bool              `json:"trainNormalized"`
	FleetStatuses      map[string]string `json:"fleetStatuses"`
	TrainStatuses      map[string]string `json:"trainStatuses"`
	RecentKeys         []string          `json:"recentKeys"`
	RecentIDs          []int             `json:"recentIDs"`
	RecentTargets      []string          `json:"recentTargets"`
	RecentShape        bool              `json:"recentShape"`
	Durations          map[string]string `json:"durations"`
	TrainTime          string            `json:"trainTime"`
	TrainTimeInvalid   string            `json:"trainTimeInvalid"`
}

type sharedReuseRequestCall struct {
	URL         string   `json:"url"`
	Method      string   `json:"method"`
	Cache       string   `json:"cache"`
	Accept      string   `json:"accept"`
	HeaderNames []string `json:"headerNames"`
	HasSignal   bool     `json:"hasSignal"`
}

type sharedReuseRequestSuccess struct {
	Calls                []sharedReuseRequestCall `json:"calls"`
	FleetKind            string                   `json:"fleetKind"`
	FleetSchema          string                   `json:"fleetSchema"`
	ReportKind           string                   `json:"reportKind"`
	ReportSchema         string                   `json:"reportSchema"`
	TrainKind            string                   `json:"trainKind"`
	TrainSchema          string                   `json:"trainSchema"`
	ActiveControllers    int                      `json:"activeControllers"`
	RemainingControllers int                      `json:"remainingControllers"`
	ReceiverIsTransport  bool                     `json:"receiverIsTransport"`
}

type sharedReuseRequestErrors struct {
	MissingTransport            string `json:"missingTransport"`
	UnavailableKind             string `json:"unavailableKind"`
	UnavailableKeys             string `json:"unavailableKeys"`
	URNMessage                  string `json:"urnMessage"`
	URNNoDetailMessage          string `json:"urnNoDetailMessage"`
	HTTPMessage                 string `json:"httpMessage"`
	SchemaMessage               string `json:"schemaMessage"`
	BadJSONMessage              string `json:"badJSONMessage"`
	NetworkMessage              string `json:"networkMessage"`
	TimeoutMessage              string `json:"timeoutMessage"`
	TimeoutDelay                int    `json:"timeoutDelay"`
	TimeoutAborted              bool   `json:"timeoutAborted"`
	TimeoutControllersRemaining int    `json:"timeoutControllersRemaining"`
}

type sharedReuseTrainRevalidation struct {
	Conditional    []string `json:"conditional"`
	SecondKind     string   `json:"secondKind"`
	SecondSameBody bool     `json:"secondSameBody"`
}
