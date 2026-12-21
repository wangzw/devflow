package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

const (
	trainsObserveAccept = "application/vnd.devflow.observe+json; version=1"
	trainsFleetSchema   = "devflow.observe.fleet/v1"
	trainsReportSchema  = "devflow.observe.report/v1"
	trainsTrainSchema   = "devflow.observe.train/v1"
)

func trainsJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode trains test JSON: %v", err)
	}
	return data
}

func trainsProblemBody(t *testing.T, kind, detail string) []byte {
	t.Helper()
	return trainsJSON(t, map[string]any{"type": kind, "detail": detail})
}

func trainsDashboardReply(t *testing.T, projects []string) []byte {
	t.Helper()
	doc := sampleDocument(t, "walkthrough")
	doc["now"] = "2026-12-17T10:00:00+08:00"
	values := make([]any, 0, len(projects))
	for _, project := range projects {
		values = append(values, project)
	}
	doc["projects"] = values
	return marshalDocument(t, doc)
}

func trainsLocationQuery(t *testing.T, location string) string {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse trains test location %q: %v", location, err)
	}
	return parsed.RawQuery
}

func trainsRequestedProjects(location string, projects []string) []string {
	parsed, err := url.Parse(location)
	if err != nil {
		return projects
	}
	if selected := parsed.Query().Get("project"); selected != "" {
		return []string{selected}
	}
	return projects
}

func waitObserveBatch(t *testing.T, api *scriptedAPI, count int) []appRequest {
	t.Helper()
	requests := make([]appRequest, 0, count)
	deadline := time.After(10 * time.Second)
	for len(requests) < count {
		select {
		case req := <-api.observeRequests:
			requests = append(requests, req)
		case <-deadline:
			t.Fatalf("timed out waiting for %d observe requests, got %d", count, len(requests))
		}
	}
	return requests
}

func waitObserveCancelled(t *testing.T, api *scriptedAPI, path, project string) appRequest {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case req := <-api.cancelled:
			if req.path == path && req.query.Get("project") == project {
				return req
			}
		case <-deadline:
			t.Fatalf("timed out waiting for cancelled observe request %s for %s", path, project)
			return appRequest{}
		}
	}
}

func assertObserveFetchCall(t *testing.T, call appObserveCall, wantURL string) {
	t.Helper()
	if call.URL != wantURL {
		t.Errorf("observe fetch URL = %q, want %q", call.URL, wantURL)
	}
	if call.Method != http.MethodGet {
		t.Errorf("observe fetch method for %s = %q, want GET", wantURL, call.Method)
	}
	if call.Cache != "no-store" {
		t.Errorf("observe fetch cache for %s = %q, want no-store", wantURL, call.Cache)
	}
	if call.Accept != trainsObserveAccept {
		t.Errorf("observe fetch Accept for %s = %q, want %q", wantURL, call.Accept, trainsObserveAccept)
	}
	if len(call.HeaderNames) != 1 || call.HeaderNames[0] != "Accept" {
		t.Errorf("observe fetch headers for %s = %v, want only Accept", wantURL, call.HeaderNames)
	}
	if !call.HasSignal {
		t.Errorf("observe fetch for %s has no abort signal", wantURL)
	}
}

func findObserveFetchCall(t *testing.T, calls []appObserveCall, wantURL string) appObserveCall {
	t.Helper()
	for _, call := range calls {
		if call.URL == wantURL {
			return call
		}
	}
	t.Fatalf("observe fetch call %q not found among %+v", wantURL, calls)
	return appObserveCall{}
}

func assertObserveRequest(t *testing.T, req appRequest, wantPath, wantProject string) {
	t.Helper()
	if req.method != http.MethodGet {
		t.Errorf("observe request method = %q, want GET", req.method)
	}
	if req.path != wantPath {
		t.Errorf("observe request path = %q, want %q", req.path, wantPath)
	}
	if got := req.query.Get("project"); got != wantProject {
		t.Errorf("observe request project = %q, want %q", got, wantProject)
	}
	if want := "project=" + url.QueryEscape(wantProject); req.rawQuery != want {
		t.Errorf("observe request query = %q, want %q", req.rawQuery, want)
	}
	if got := req.header.Get("Accept"); got != trainsObserveAccept {
		t.Errorf("observe request Accept = %q, want %q", got, trainsObserveAccept)
	}
	if got := req.header.Get("Cache-Control"); got != "no-cache" && got != "no-store" {
		t.Errorf("observe request Cache-Control = %q, want no-cache or no-store", got)
	}
	if got := req.header.Get("Pragma"); got != "" && got != "no-cache" {
		t.Errorf("observe request Pragma = %q, want no-cache", got)
	}
	if got := req.header.Get("Cookie"); got != "" {
		t.Errorf("observe request Cookie = %q, want none", got)
	}
	if got := req.header.Get("Authorization"); got != "" {
		t.Errorf("observe request Authorization = %q, want none", got)
	}
}

func findObserveRequest(t *testing.T, requests []appRequest, path, project string) appRequest {
	t.Helper()
	for _, req := range requests {
		if req.path == path && req.query.Get("project") == project {
			assertObserveRequest(t, req, path, project)
			return req
		}
	}
	t.Fatalf("observe request %s for %s not found among %d requests", path, project, len(requests))
	return appRequest{}
}

func openTrainsApp(t *testing.T, api *scriptedAPI, location string, projects []string, actions ...chromedp.Action[chromedp.Void]) (context.Context, []appRequest) {
	t.Helper()
	ctx, _ := openAppPageAtWithSetup(t, servePage(t, api), location, nil, actions...)
	req := waitAppRequest(t, api)
	assertDashboardRequest(t, req, trainsLocationQuery(t, location))
	replyApp(t, req, http.StatusOK, "application/json", trainsDashboardReply(t, projects))
	return ctx, waitObserveBatch(t, api, 2*len(trainsRequestedProjects(location, projects)))
}

func refreshTrainsDashboard(t *testing.T, ctx context.Context, api *scriptedAPI, rawQuery string, projects []string) []appRequest {
	t.Helper()
	advanceApp(t, ctx, 5*time.Second)
	req := waitAppRequest(t, api)
	assertDashboardRequest(t, req, rawQuery)
	replyApp(t, req, http.StatusOK, "application/json", trainsDashboardReply(t, projects))
	return waitObserveBatch(t, api, 2*len(projects))
}

func trainsReplyContentType(status int) string {
	if status == http.StatusOK {
		return "application/json"
	}
	return "application/problem+json"
}

func replyTrainsFleetReport(t *testing.T, requests []appRequest, project string, fleetStatus int, fleetBody []byte, reportStatus int, reportBody []byte) {
	t.Helper()
	fleet := findObserveRequest(t, requests, "/api/v1/observe/trains", project)
	report := findObserveRequest(t, requests, "/api/v1/observe/report", project)
	replyApp(t, fleet, fleetStatus, trainsReplyContentType(fleetStatus), fleetBody)
	replyApp(t, report, reportStatus, trainsReplyContentType(reportStatus), reportBody)
}

func waitTrainsContains(t *testing.T, ctx context.Context, part string) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(
		`(() => { const node = document.getElementById("trains"); return Boolean(node && (node.textContent || "").includes(%s)); })()`,
		jsLiteral(part),
	))
}

func waitTrainsMissing(t *testing.T, ctx context.Context, part string) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(
		`(() => { const node = document.getElementById("trains"); return Boolean(node && !(node.textContent || "").includes(%s)); })()`,
		jsLiteral(part),
	))
}

func clickTrainDetailsSummary(t *testing.T, ctx context.Context, project, target string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll("#trains details.train-target")).find(
			(node) => node.dataset.project === %s && node.dataset.target === %s,
		);
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (!summary) return false;
		summary.click();
		return true;
	})()`, jsLiteral(project), jsLiteral(target))
	if !evalValue[bool](t, ctx, expr) {
		t.Fatalf("cannot click train details for %s %s", project, target)
	}
}

func trainsFleetEntry(target, source, phase, head, observedAt string, open, failed int, broken, paused bool) map[string]any {
	return map[string]any{
		"target":          target,
		"source":          source,
		"phase":           phase,
		"cursor":          12,
		"head":            head,
		"next_base":       "base-" + target,
		"open_segments":   open,
		"failed_segments": failed,
		"broken":          broken,
		"paused":          paused,
		"observed_at":     observedAt,
	}
}

func trainsFleetBody(t *testing.T, entries ...any) []byte {
	t.Helper()
	return trainsJSON(t, map[string]any{
		"schema":  trainsFleetSchema,
		"targets": entries,
	})
}

func trainsLanded(segmentID int, tag, landedAt string, duration any) map[string]any {
	return map[string]any{
		"segment_id":       segmentID,
		"tag":              tag,
		"base":             "base",
		"head":             "head",
		"landed_at":        landedAt,
		"duration_seconds": duration,
	}
}

func trainsTargetReport(target string, landed []any) map[string]any {
	if landed == nil {
		landed = []any{}
	}
	return map[string]any{
		"target":         target,
		"landed":         landed,
		"voided":         []any{},
		"breakages":      []any{},
		"retries":        0,
		"urgent_inserts": 0,
		"performance":    nil,
		"has_more":       nil,
	}
}

func trainsReportBody(t *testing.T, targets, errors []any) []byte {
	t.Helper()
	if targets == nil {
		targets = []any{}
	}
	if errors == nil {
		errors = []any{}
	}
	return trainsJSON(t, map[string]any{
		"schema":  trainsReportSchema,
		"from":    "2026-12-16T10:00:00Z",
		"to":      "2026-12-17T10:00:00Z",
		"targets": targets,
		"total":   map[string]any{},
		"errors":  errors,
	})
}

func trainsTrainViewBody(t *testing.T, target, phase, head, nextBase, observedAt string, segments, breakage, paused, resources any) []byte {
	t.Helper()
	if segments == nil {
		segments = []any{}
	}
	if resources == nil {
		resources = []any{}
	}
	return trainsJSON(t, map[string]any{
		"schema":      trainsTrainSchema,
		"target":      target,
		"cursor":      7,
		"observed_at": observedAt,
		"head":        head,
		"next_base":   nextBase,
		"phase":       phase,
		"segments":    segments,
		"breakage":    breakage,
		"paused":      paused,
		"resources":   resources,
	})
}

// TestTrainsPanelDefaultDisabledObserveUnavailable checks that an
// observe-disabled deployment (all observe paths 404) shows the safe
// unavailable state without disturbing the other sections or dashboard cadence.
func TestTrainsPanelDefaultDisabledObserveUnavailable(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	ctx, _ := openAppPageAtWithSetup(t, servePage(t, api), "/", nil, installPersistentConsoleErrorCapture())
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	if got := api.observeRequestCount(); got != 0 {
		t.Fatalf("observe requests before the first dashboard response = %d, want 0", got)
	}
	replyApp(t, first, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	waitAppState(t, ctx, "ok")
	waitAppCondition(t, ctx, `document.querySelector("#trains [data-section-body]")?.textContent === "Trains data unavailable."`)
	waitAppCondition(t, ctx, `(() => {
		const state = globalThis.__devflowFetchCounter;
		return Boolean(state && state.observeCount === 2 && state.observeSettled === 2 && state.count === 1 && state.settled === 1);
	})()`)
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("default-disabled observe requests = %d, want 2", got)
	}
	if got := appFetch(t, ctx); got.Count != 1 || got.ObserveCount != 2 {
		t.Errorf("fetch counts after initial load = %+v, want 1 dashboard and 2 observe", got)
	}
	assertContains(t, queryText(t, ctx, "#needs"), "Decision needed", "needs section with default-disabled observe")
	assertContains(t, queryText(t, ctx, "#tasks"), "Deliver the Dashboard web page", "tasks section with default-disabled observe")
	assertContains(t, queryStatusText(t, ctx), "Updated", "status with default-disabled observe")
	trainsText := queryText(t, ctx, "#trains")
	for _, forbidden := range []string{"Unexpected observe response", "HTTP 404", "urn:devflow", "Request failed"} {
		assertNotContains(t, trainsText, forbidden, "default-disabled trains state")
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors with default-disabled observe = %v, want none", errors)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("observe requests after dashboard tick before reply = %d, want 2", got)
	}
	replyApp(t, second, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	waitAppCondition(t, ctx, `(() => {
		const state = globalThis.__devflowFetchCounter;
		return Boolean(state && state.observeCount === 4 && state.observeSettled === 4 && state.count === 2 && state.settled === 2);
	})()`)
	if got := api.observeRequestCount(); got != 4 {
		t.Errorf("default-disabled observe requests after refresh = %d, want 4", got)
	}
	waitTrainsContains(t, ctx, "Trains data unavailable.")
	assertContains(t, queryText(t, ctx, "#needs"), "Decision needed", "needs section after default-disabled refresh")
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors after default-disabled refresh = %v, want none", errors)
	}
}

// TestTrainsPanelNoProjectsAndUnknownProjectSkipObserve checks that no observe
// requests are made when there are no registered projects or the requested
// project is unknown.
func TestTrainsPanelNoProjectsAndUnknownProjectSkipObserve(t *testing.T) {
	t.Parallel()
	t.Run("no projects", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "")
		replySample(t, first, "empty")
		waitAppState(t, ctx, "no-projects")
		waitTrainsContains(t, ctx, "No projects registered.")
		settleAppFrames(t, ctx)
		if got := api.observeRequestCount(); got != 0 {
			t.Errorf("observe requests with no projects = %d, want 0", got)
		}
		if got := appFetch(t, ctx); got.ObserveCount != 0 {
			t.Errorf("observe fetch count with no projects = %d, want 0", got.ObserveCount)
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		t.Parallel()
		api := newScriptedAPI()
		ctx, _ := openAppPage(t, api, "/?project=missing%2Frepo")
		first := waitAppRequest(t, api)
		assertDashboardRequest(t, first, "project=missing%2Frepo")
		replyApp(t, first, http.StatusNotFound, "application/problem+json",
			[]byte(`{"type":"urn:devflow:unknown-project","detail":"available projects: example/app"}`))
		waitAppState(t, ctx, "unknown-project")
		settleAppFrames(t, ctx)
		if got := api.observeRequestCount(); got != 0 {
			t.Errorf("observe requests for an unknown project = %d, want 0", got)
		}
		if hidden := sectionHiddenStates(t, ctx); !allTrue(hidden) {
			t.Errorf("section hidden states for unknown project = %v, want all hidden", hidden)
		}
	})
}

// TestTrainsPanelMultiProjectRendersTargetsAndRecentLandings checks grouped
// all-project rendering, status badges, queue counts, same-name target
// isolation, recent landing ordering and the five-entry limit, and the observe
// request contract.
func TestTrainsPanelMultiProjectRendersTargetsAndRecentLandings(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app", "example/web"})

	appFleet := trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "running", "app-main-head-1234", "2026-12-17T10:00:00+08:00", 2, 1, false, false),
		trainsFleetEntry("release/stable", "implicit", "broken", "release-head", "2026-12-17T09:59:00+08:00", 0, 0, true, true),
		trainsFleetEntry("hotfix", "configured", "broken", "hotfix-head", "2026-12-17T09:58:00+08:00", 1, 0, true, false),
		trainsFleetEntry("failed-target", "configured", "failed", "failed-head", "2026-12-17T09:57:00+08:00", 0, 2, false, false),
		trainsFleetEntry("unknown-target", "", "unknown", "", "", 0, 0, false, false),
	)
	appReport := trainsReportBody(t, []any{
		trainsTargetReport("main", []any{
			trainsLanded(101, "v1.0.0", "2026-12-17T09:00:00Z", 45),
			trainsLanded(102, "", "2026-12-17T09:30:00Z", 125),
			trainsLanded(103, "v0.9.0", "2026-12-16T20:00:00Z", 3600),
			trainsLanded(104, "too-old", "2026-12-16T19:00:00Z", 5),
		}),
		trainsTargetReport("release/stable", []any{
			trainsLanded(201, "release-1", "2026-12-17T09:45:00Z", 90),
		}),
		trainsTargetReport("hotfix", []any{
			trainsLanded(301, "hot", "2026-12-17T08:00:00Z", 10),
		}),
	}, nil)
	webFleet := trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "idle", "web-main-head", "2026-12-17T10:01:00+08:00", 0, 0, false, false),
		trainsFleetEntry("paused-web", "configured", "paused", "paused-head", "2026-12-17T10:02:00+08:00", 0, 0, false, true),
	)
	webReport := trainsReportBody(t, []any{
		trainsTargetReport("main", []any{
			trainsLanded(401, "web-1", "2026-12-17T09:50:00Z", 61),
			trainsLanded(402, "web-2", "2026-12-17T09:40:00Z", 300),
			trainsLanded(403, "web-3", "2026-12-17T09:20:00Z", 1),
		}),
	}, []any{
		map[string]any{"target": "broken-target", "cause": "boom"},
	})
	replyTrainsFleetReport(t, initial, "example/app", http.StatusOK, appFleet, http.StatusOK, appReport)
	replyTrainsFleetReport(t, initial, "example/web", http.StatusOK, webFleet, http.StatusOK, webReport)

	waitTrainsContains(t, ctx, "Segment: 403")
	state := evalValue[struct {
		Groups []struct {
			Heading string `json:"heading"`
			Targets []struct {
				Target   string `json:"target"`
				Status   string `json:"status"`
				Queue    string `json:"queue"`
				Source   string `json:"source"`
				Head     string `json:"head"`
				Observed string `json:"observed"`
			} `json:"targets"`
			Notes          []string `json:"notes"`
			Landings       []string `json:"landings"`
			LandingTargets []string `json:"landingTargets"`
		} `json:"groups"`
	}](t, ctx, `(() => {
		const groups = Array.from(document.querySelectorAll("#trains .trains-project")).map((group) => ({
			heading: group.querySelector(".trains-project-heading")?.textContent || "",
			targets: Array.from(group.querySelectorAll("details.train-target")).map((details) => {
				const summary = details.querySelector(":scope > summary");
				return {
					target: details.dataset.target || "",
					status: summary?.querySelector(".train-status")?.textContent || "",
					queue: summary?.querySelector(".trains-queue")?.textContent || "",
					source: summary?.querySelector(".trains-source")?.textContent || "",
					head: summary?.querySelector(".trains-head")?.textContent || "",
					observed: summary?.querySelector(".trains-observed")?.textContent || "",
				};
			}),
			notes: Array.from(group.querySelectorAll(".trains-note")).map((node) => node.textContent || ""),
			landings: Array.from(group.querySelectorAll(".train-landing .train-landing-segment")).map((node) => node.textContent || ""),
			landingTargets: Array.from(group.querySelectorAll(".train-landing .train-landing-target")).map((node) => node.textContent || ""),
		}));
		return {
			groups: groups.map((group) => ({
				heading: group.heading,
				targets: group.targets,
				notes: group.notes,
				landings: group.landings,
				landingTargets: group.landingTargets,
			})),
		};
	})()`)
	if len(state.Groups) != 2 {
		t.Fatalf("trains project groups = %d, want 2", len(state.Groups))
	}
	if state.Groups[0].Heading != "example/app" || state.Groups[1].Heading != "example/web" {
		t.Errorf("project group headings = %q, %q, want example/app and example/web", state.Groups[0].Heading, state.Groups[1].Heading)
	}
	appTargets := state.Groups[0].Targets
	wantAppStatus := map[string]string{
		"main": "Running", "release/stable": "Paused", "hotfix": "Broken", "failed-target": "Failed", "unknown-target": "Disconnected",
	}
	if len(appTargets) != 5 {
		t.Fatalf("example/app target rows = %d, want 5", len(appTargets))
	}
	for _, target := range appTargets {
		if got := wantAppStatus[target.Target]; got == "" || target.Status != got {
			t.Errorf("target %s status = %q, want %q", target.Target, target.Status, got)
		}
		switch target.Target {
		case "main":
			if target.Queue != "2 open, 1 failed" || target.Source != "Source: configured" ||
				target.Head != "Head: app-main-head-1234" ||
				target.Observed != "Observed: 2026-12-17 02:00:00 UTC+00:00" {
				t.Errorf("main target row = %+v", target)
			}
		case "release/stable":
			if target.Queue != "0 open, 0 failed" || target.Source != "Source: implicit" {
				t.Errorf("release/stable target row = %+v", target)
			}
		case "unknown-target":
			if target.Head != "Head: —" || target.Observed != "Observed: —" {
				t.Errorf("unknown-target row = %+v, want em dashes", target)
			}
		}
	}
	webTargets := state.Groups[1].Targets
	if len(webTargets) != 2 || webTargets[0].Target != "main" || webTargets[0].Status != "Idle" ||
		webTargets[0].Queue != "0 open, 0 failed" || webTargets[0].Head != "Head: web-main-head" ||
		webTargets[0].Observed != "Observed: 2026-12-17 02:01:00 UTC+00:00" ||
		webTargets[1].Target != "paused-web" || webTargets[1].Status != "Paused" {
		t.Errorf("example/web targets = %+v", webTargets)
	}
	if !slices.Equal(state.Groups[0].Landings, []string{
		"Segment: 201", "Segment: 102", "Segment: 101", "Segment: 301", "Segment: 103",
	}) {
		t.Errorf("example/app recent landings = %v, want newest-first five landings", state.Groups[0].Landings)
	}
	if !slices.Equal(state.Groups[1].Landings, []string{
		"Segment: 401", "Segment: 402", "Segment: 403",
	}) {
		t.Errorf("example/web recent landings = %v", state.Groups[1].Landings)
	}
	if !slices.Equal(state.Groups[1].Notes, []string{"broken-target: recent landings unavailable"}) {
		t.Errorf("example/web report notes = %v", state.Groups[1].Notes)
	}
	if got := state.Groups[1].LandingTargets; len(got) != 3 || got[0] != "main" {
		t.Errorf("example/web landing targets = %v", got)
	}

	// Each project group shows only its five newest landings.
	assertNotContains(t, queryText(t, ctx, `#trains .trains-project[data-project="example/app"]`), "Segment: 104", "below-limit app landing")
	firstLanding := queryText(t, ctx, `#trains .trains-project[data-project="example/web"] .train-landing`)
	for _, want := range []string{
		"main", "Segment: 401", "Tag: web-1", "Landed: 2026-12-17 09:50:00 UTC+00:00",
		"Duration: 1m 1s (61s)",
	} {
		assertContains(t, firstLanding, want, "first recent landing")
	}
	secondLanding := queryText(t, ctx, `#trains .trains-project[data-project="example/app"] .train-landing`)
	for _, want := range []string{"release/stable", "Segment: 201", "Tag: release-1", "Duration: 1m 30s (90s)"} {
		assertContains(t, secondLanding, want, "app first recent landing")
	}
	appLandingTexts := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll('#trains .trains-project[data-project="example/app"] .train-landing')).map((node) => node.textContent || "")`)
	foundNoTag := false
	for _, text := range appLandingTexts {
		if strings.Contains(text, "Segment: 102") {
			for _, want := range []string{"Tag: —", "Duration: 2m 5s (125s)", "Landed: 2026-12-17 09:30:00 UTC+00:00"} {
				assertContains(t, text, want, "landing without tag")
			}
			foundNoTag = true
		}
	}
	if !foundNoTag {
		t.Errorf("example/app landings = %v, missing Segment: 102", appLandingTexts)
	}

	// Both projects have a target named main; their details keys stay isolated.
	if got := evalValue[[]string](t, ctx, `Array.from(document.querySelectorAll("#trains details.train-target")).map((node) => node.dataset.key || "")`); !slices.Contains(got, "train:example/app:main") || !slices.Contains(got, "train:example/web:main") {
		t.Errorf("train details keys = %v, want project-qualified main targets", got)
	}
	if got := api.observeRequestCount(); got != 4 {
		t.Errorf("observe request count = %d, want 4", got)
	}
	if got := appFetch(t, ctx); got.Count != 1 || got.ObserveCount != 4 {
		t.Errorf("fetch counts = %+v, want 1 dashboard and 4 observe", got)
	}
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(390, 800)); err != nil {
		t.Fatalf("set narrow viewport: %v", err)
	}
	settleAppFrames(t, ctx)
	layout := evalValue[struct {
		InnerWidth   int `json:"innerWidth"`
		ScrollWidth  int `json:"scrollWidth"`
		TrainsScroll int `json:"trainsScroll"`
		TrainsClient int `json:"trainsClient"`
	}](t, ctx, `(() => {
		const section = document.getElementById("trains");
		return {
			innerWidth: window.innerWidth,
			scrollWidth: document.documentElement.scrollWidth,
			trainsScroll: section ? section.scrollWidth : 0,
			trainsClient: section ? section.clientWidth : 0,
		};
	})()`)
	if layout.ScrollWidth > layout.InnerWidth {
		t.Errorf("page scrollWidth at narrow viewport = %d, want at most %d", layout.ScrollWidth, layout.InnerWidth)
	}
	if layout.TrainsScroll > layout.TrainsClient+1 {
		t.Errorf("trains section scrollWidth at narrow viewport = %d, want at most %d", layout.TrainsScroll, layout.TrainsClient)
	}
}

// TestTrainsPanelSingleProjectFilter checks that ?project= requests only that
// project explicitly and renders a single group.
func TestTrainsPanelSingleProjectFilter(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/?project=example%2Fapp", []string{"example/app", "example/web"})
	fleet := trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "running", "app-head", "2026-12-17T10:00:00+08:00", 1, 0, false, false),
	)
	report := trainsReportBody(t, []any{
		trainsTargetReport("main", []any{trainsLanded(1, "v1", "2026-12-17T09:00:00Z", 15)}),
	}, nil)
	replyTrainsFleetReport(t, initial, "example/app", http.StatusOK, fleet, http.StatusOK, report)
	waitTrainsContains(t, ctx, "Segment: 1")
	settleAppFrames(t, ctx)
	state := evalValue[struct {
		Groups   []string `json:"groups"`
		Targets  []string `json:"targets"`
		Requests int      `json:"requests"`
	}](t, ctx, `(() => ({
		groups: Array.from(document.querySelectorAll("#trains .trains-project-heading")).map((node) => node.textContent || ""),
		targets: Array.from(document.querySelectorAll("#trains details.train-target")).map((node) => node.dataset.target || ""),
		requests: globalThis.__devflowFetchCounter ? globalThis.__devflowFetchCounter.observeCount : -1,
	}))()`)
	if !slices.Equal(state.Groups, []string{"example/app"}) {
		t.Errorf("single-project groups = %v, want [example/app]", state.Groups)
	}
	if !slices.Equal(state.Targets, []string{"main"}) {
		t.Errorf("single-project targets = %v, want [main]", state.Targets)
	}
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("single-project observe request count = %d, want 2", got)
	}
	if state.Requests != 2 {
		t.Errorf("single-project observe fetch count = %d, want 2", state.Requests)
	}
}

// TestTrainsPanelTrainViewExpansionFields checks on-demand TrainView loading,
// target path encoding, rendered fields including null resources, and loading,
// error, schema-mismatch and unavailable states.
func TestTrainsPanelTrainViewExpansionFields(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	fleet := trainsFleetBody(t,
		trainsFleetEntry("release/stable", "configured", "running", "fleet-head", "2026-12-17T10:00:00+08:00", 1, 0, false, false),
		trainsFleetEntry("feature/x", "configured", "broken", "feature-head", "2026-12-17T09:59:00+08:00", 0, 0, true, false),
		trainsFleetEntry("schema-target", "configured", "idle", "schema-head", "2026-12-17T09:58:00+08:00", 0, 0, false, false),
		trainsFleetEntry("missing-target", "configured", "idle", "missing-head", "2026-12-17T09:57:00+08:00", 0, 0, false, false),
		trainsFleetEntry("empty-target", "configured", "idle", "empty-head", "2026-12-17T09:56:00+08:00", 0, 0, false, false),
	)
	report := trainsReportBody(t, nil, nil)
	replyTrainsFleetReport(t, initial, "example/app", http.StatusOK, fleet, http.StatusOK, report)
	waitTrainsContains(t, ctx, "release/stable")

	clickTrainDetailsSummary(t, ctx, "example/app", "release/stable")
	waitTrainsContains(t, ctx, "Loading train details...")
	viewReq := waitObserveBatch(t, api, 1)[0]
	if viewReq.path != "/api/v1/observe/trains/release~stable" {
		t.Errorf("train view path = %q, want /api/v1/observe/trains/release~stable", viewReq.path)
	}
	assertObserveRequest(t, viewReq, "/api/v1/observe/trains/release~stable", "example/app")
	view := trainsTrainViewBody(t,
		"release/stable", "running", "release-head", "release-base", "2026-12-17T10:02:00Z",
		[]any{
			map[string]any{
				"id": 7, "position": 1, "kind": "unit", "branch": "feature/x", "base": "base",
				"head": "head", "state": "queued", "phase": "checking", "tag": "v1.2",
				"requested_by": "architect", "accepted_at": "2026-12-17T09:00:00Z", "age_seconds": 125,
				"blocker": map[string]any{"reason": "predecessor_not_landed", "detail": map[string]any{"blocked_by": 3}},
				"failure": map[string]any{"check": "lint", "summary": "failed"},
			},
			map[string]any{
				"id": 8, "position": 2, "kind": "task", "state": "queued", "phase": "queued",
				"tag": "", "requested_by": "", "age_seconds": 5,
				"blocker": map[string]any{"reason": "", "detail": nil},
			},
		},
		map[string]any{
			"since":       "2026-12-17T09:00:00Z",
			"failing":     map[string]any{"job": "lint"},
			"last_passed": "2026-12-17T08:00:00Z",
		},
		map[string]any{"since": "2026-12-17T09:30:00Z", "reason": "maintenance window"},
		[]any{
			map[string]any{
				"pool": "hosted", "kind": "hosted", "online": 0, "busy": 2, "pending": 1,
				"in_progress": 1, "max_concurrent_jobs": nil, "available": nil,
			},
			map[string]any{
				"pool": "self", "kind": "self-hosted", "online": 3, "busy": 1, "pending": 0,
				"in_progress": 0, "max_concurrent_jobs": 2, "available": 4,
			},
		},
	)
	replyApp(t, viewReq, http.StatusOK, "application/json", view)
	detailSelector := `#trains details[data-key="train:example/app:release/stable"] .train-target-body`
	waitTrainsContains(t, ctx, "Max concurrent jobs: unlimited")
	detailText := queryText(t, ctx, detailSelector)
	for _, want := range []string{
		"Head: release-head", "Next base: release-base",
		"Observed: 2026-12-17 10:02:00 UTC+00:00",
		"Paused since: 2026-12-17 09:30:00 UTC+00:00; Reason: maintenance window",
		"Breakage since: 2026-12-17 09:00:00 UTC+00:00; Last passed: 2026-12-17T08:00:00Z; Failing: {\"job\":\"lint\"}",
		"Position: 1 · ID: 7 · Kind: unit · State: queued · Phase: checking · Tag: v1.2 · Requested by: architect · Age: 2m 5s (125s)",
		"Blocker reason: predecessor_not_landed; Detail: {\"blocked_by\":3}",
		"Failure: {\"check\":\"lint\",\"summary\":\"failed\"}",
		"Position: 2 · ID: 8 · Kind: task · State: queued · Phase: queued · Tag: — · Requested by: — · Age: 5s",
		"Pool: hosted · Kind: hosted · Online: 0 · Busy: 2 · Pending: 1 · In progress: 1 · Max concurrent jobs: unlimited · Available: —",
		"Pool: self · Kind: self-hosted · Online: 3 · Busy: 1 · Pending: 0 · In progress: 0 · Max concurrent jobs: 2 · Available: 4",
	} {
		assertContains(t, detailText, want, "expanded train view")
	}
	if got := queryText(t, ctx, `#trains details[data-key="train:example/app:release/stable"] .train-detail .train-status`); got != "Paused" {
		t.Errorf("expanded train status = %q, want Paused", got)
	}

	clickTrainDetailsSummary(t, ctx, "example/app", "feature/x")
	featureReq := waitObserveBatch(t, api, 1)[0]
	if featureReq.path != "/api/v1/observe/trains/feature~x" {
		t.Errorf("feature train view path = %q, want /api/v1/observe/trains/feature~x", featureReq.path)
	}
	assertObserveRequest(t, featureReq, "/api/v1/observe/trains/feature~x", "example/app")
	replyApp(t, featureReq, http.StatusBadGateway, "application/problem+json",
		trainsProblemBody(t, "urn:devflow:external-unavailable", "downstream timeout"))
	waitTrainsContains(t, ctx, "Train details unavailable: urn:devflow:external-unavailable: downstream timeout")

	clickTrainDetailsSummary(t, ctx, "example/app", "schema-target")
	schemaReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, schemaReq, "/api/v1/observe/trains/schema-target", "example/app")
	replyApp(t, schemaReq, http.StatusOK, "application/json", []byte(`{
		"schema": "devflow.observe.report/v1",
		"target": "schema-target",
		"segments": [{"id": 999, "position": 1}]
	}`))
	waitTrainsContains(t, ctx, "Train details unavailable: Unexpected observe response")
	schemaText := queryText(t, ctx, `#trains details[data-key="train:example/app:schema-target"] .train-target-body`)
	assertNotContains(t, schemaText, "999", "schema-mismatched train view")

	clickTrainDetailsSummary(t, ctx, "example/app", "missing-target")
	missingReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, missingReq, "/api/v1/observe/trains/missing-target", "example/app")
	replyApp(t, missingReq, http.StatusNotFound, "application/problem+json",
		trainsProblemBody(t, "urn:devflow:not-found", "target not found"))
	waitTrainsContains(t, ctx, "Train details unavailable: Trains data unavailable.")

	clickTrainDetailsSummary(t, ctx, "example/app", "empty-target")
	emptyReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, emptyReq, "/api/v1/observe/trains/empty-target", "example/app")
	replyApp(t, emptyReq, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"empty-target", "idle", "empty-head", "empty-base", "2026-12-17T10:03:00Z", nil, nil, nil, nil))
	emptySelector := `#trains details[data-key="train:example/app:empty-target"] .train-target-body`
	waitTrainsContains(t, ctx, "No resource status.")
	emptyText := queryText(t, ctx, emptySelector)
	assertContains(t, emptyText, "No queued segments.", "empty train segments state")
	assertContains(t, emptyText, "No resource status.", "empty train resources state")
	// The earlier loaded detail remains intact after later target errors.
	assertContains(t, queryText(t, ctx, detailSelector), "Head: release-head", "loaded detail after other target errors")
}

// TestTrainsPanelPartialFleetReportAndSchemaErrors checks fleet/report
// independence, 502/404 errors, schema mismatches, empty data, and stale
// retention across failed refreshes.
func TestTrainsPanelPartialFleetReportAndSchemaErrors(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})

	// Fleet 502 while ReportView succeeds: recent landings stay visible.
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusBadGateway, trainsProblemBody(t, "urn:devflow:external-unavailable", "fleet failed"),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(11, "v1", "2026-12-17T09:00:00Z", 20)}),
		}, nil))
	waitTrainsContains(t, ctx, "Train status unavailable: urn:devflow:external-unavailable: fleet failed")
	waitTrainsContains(t, ctx, "Segment: 11")
	assertContains(t, queryText(t, ctx, "#trains"), "Stale data, last updated", "fleet failure with report success")

	// Report 502 while FleetView succeeds: targets render and old landings stay.
	requests := refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "head-v2", "2026-12-17T10:05:00+08:00", 1, 0, false, false),
		),
		http.StatusBadGateway, trainsProblemBody(t, "urn:devflow:external-unavailable", "report failed"))
	waitTrainsContains(t, ctx, "Recent landings unavailable: urn:devflow:external-unavailable: report failed")
	waitTrainsContains(t, ctx, "Head: head-v2")
	assertContains(t, queryText(t, ctx, "#trains"), "Segment: 11", "stale landing retained after report failure")

	// Report 404 is also a safe unavailable message when the fleet succeeds.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "head-v3", "2026-12-17T10:06:00+08:00", 1, 0, false, false),
		),
		http.StatusNotFound, trainsProblemBody(t, "urn:devflow:not-found", "observe is disabled"))
	waitTrainsContains(t, ctx, "Recent landings unavailable: Trains data unavailable.")
	waitTrainsContains(t, ctx, "Head: head-v3")

	// A fleet response with the wrong schema shows an error and does not
	// replace the last valid targets with the wrong-shaped payload.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	fleetWrong := trainsJSON(t, map[string]any{
		"schema":  trainsReportSchema,
		"targets": []any{trainsFleetEntry("wrong-schema-target", "configured", "running", "bad", "2026-12-17T10:07:00+08:00", 0, 0, false, false)},
	})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, fleetWrong,
		http.StatusOK, trainsReportBody(t, nil, nil))
	waitTrainsContains(t, ctx, "Train status unavailable: Unexpected observe response")
	waitTrainsMissing(t, ctx, "wrong-schema-target")
	waitTrainsContains(t, ctx, "No recent landings.")
	assertContains(t, queryText(t, ctx, "#trains"), "Head: head-v3", "last valid fleet retained after schema mismatch")

	// Empty fleet targets and empty report yield explicit empty states.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t),
		http.StatusOK, trainsReportBody(t, nil, nil))
	waitTrainsContains(t, ctx, "No trains configured.")
	waitTrainsContains(t, ctx, "No recent landings.")
	waitTrainsMissing(t, ctx, "Stale data")
	waitTrainsMissing(t, ctx, "Train status unavailable")

	// A malformed report body is reported as an unexpected response.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "idle", "head-v4", "2026-12-17T10:08:00+08:00", 0, 0, false, false),
		),
		http.StatusOK, []byte(`{"schema":`))
	waitTrainsContains(t, ctx, "Recent landings unavailable: Unexpected observe response")
	waitTrainsContains(t, ctx, "Head: head-v4")

	// A well-formed report with the wrong schema is also rejected.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "idle", "head-v5", "2026-12-17T10:09:00+08:00", 0, 0, false, false),
		),
		http.StatusOK, trainsJSON(t, map[string]any{"schema": trainsFleetSchema, "targets": []any{}}))
	waitTrainsContains(t, ctx, "Recent landings unavailable: Unexpected observe response")
	waitTrainsContains(t, ctx, "Head: head-v5")
	if got := evalValue[bool](t, ctx, `document.querySelector("#trains .trains-landings") === null`); !got {
		t.Error("schema-mismatched report rendered a landing list")
	}
	if got := api.observeRequestCount(); got != 14 {
		t.Errorf("observe request count = %d, want 14 across seven refreshes", got)
	}
}

// TestTrainsPanelReportTimeoutAndInFlightSkip checks that a report request
// that does not answer within 10 seconds is aborted as a timeout and that a
// dashboard refresh while observe requests are in flight does not start a
// second observe round.
func TestTrainsPanelReportTimeoutAndInFlightSkip(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	fleet := findObserveRequest(t, initial, "/api/v1/observe/trains", "example/app")
	report := findObserveRequest(t, initial, "/api/v1/observe/report", "example/app")
	replyApp(t, fleet, http.StatusOK, "application/json", trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "running", "head-timeout", "2026-12-17T10:00:00+08:00", 1, 0, false, false),
	))

	// While the report request is unresolved, a dashboard refresh must not
	// start another fleet or report request.
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("observe requests while in flight = %d, want 2", got)
	}
	replyApp(t, second, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	waitAppState(t, ctx, "ok")
	waitTrainsContains(t, ctx, "Head: head-timeout")
	waitTrainsContains(t, ctx, "Loading recent landings...")
	settleAppFrames(t, ctx)
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("observe requests after refresh while in flight = %d, want 2", got)
	}
	appToggleSelector(t, ctx, "#refresh-toggle")
	waitAppCondition(t, ctx, `document.getElementById("refresh-toggle")?.textContent === "Resume refresh"`)

	advanceApp(t, ctx, 5*time.Second)
	waitTrainsContains(t, ctx, "Recent landings unavailable: Request timed out")
	assertContains(t, queryText(t, ctx, "#trains"), "Stale data", "report timeout stale state")
	assertContains(t, queryText(t, ctx, "#trains"), "Head: head-timeout", "fleet content retained after report timeout")
	waitObserveCancelled(t, api, "/api/v1/observe/report", "example/app")
	_ = report
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("observe request count after timeout = %d, want 2", got)
	}
}

// TestTrainsPanelStaleRetentionAndRecovery checks that successful fleet and
// report content survives failures, including both endpoints returning 404,
// with a formatted stale timestamp and is replaced cleanly after recovery.
func TestTrainsPanelStaleRetentionAndRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"}, installAppClock(t1))
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "old-head", "2026-12-17T09:59:00Z", 1, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(21, "old-tag", "2026-12-17T09:00:00Z", 30)}),
		}, nil))
	waitTrainsContains(t, ctx, "Head: old-head")
	waitTrainsContains(t, ctx, "Segment: 21")

	t2 := time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)
	setAppClock(t, ctx, t2)
	requests := refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusBadGateway, trainsProblemBody(t, "urn:devflow:external-unavailable", "fleet down"),
		http.StatusBadGateway, trainsProblemBody(t, "urn:devflow:external-unavailable", "report down"))
	waitTrainsContains(t, ctx, "Stale data, last updated 2026-12-17 10:00:00 UTC+00:00")
	waitTrainsContains(t, ctx, "Train status unavailable: urn:devflow:external-unavailable: fleet down")
	waitTrainsContains(t, ctx, "Recent landings unavailable: urn:devflow:external-unavailable: report down")
	assertContains(t, queryText(t, ctx, "#trains"), "Head: old-head", "stale fleet content")
	assertContains(t, queryText(t, ctx, "#trains"), "Segment: 21", "stale report content")

	// Both observe endpoints returning 404 after prior content keeps the old
	// data and shows stale with the safe unavailable note.
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusNotFound, trainsProblemBody(t, "urn:devflow:not-found", "observe is disabled"),
		http.StatusNotFound, trainsProblemBody(t, "urn:devflow:not-found", "observe is disabled"))
	waitTrainsContains(t, ctx, "Trains data unavailable.")
	waitTrainsContains(t, ctx, "Stale data, last updated 2026-12-17 10:00:00 UTC+00:00")
	waitTrainsMissing(t, ctx, "Train status unavailable")
	waitTrainsMissing(t, ctx, "Recent landings unavailable")
	trainsText := queryText(t, ctx, "#trains")
	assertContains(t, trainsText, "Head: old-head", "stale fleet content after both 404")
	assertContains(t, trainsText, "Segment: 21", "stale report content after both 404")

	t3 := time.Date(2026, 12, 17, 10, 10, 0, 0, time.UTC)
	setAppClock(t, ctx, t3)
	requests = refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "new-head", "2026-12-17T10:09:00Z", 2, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(22, "new-tag", "2026-12-17T10:08:00Z", 45)}),
		}, nil))
	waitTrainsContains(t, ctx, "Head: new-head")
	waitTrainsContains(t, ctx, "Segment: 22")
	waitTrainsMissing(t, ctx, "Stale data")
	waitTrainsMissing(t, ctx, "unavailable")
	waitTrainsMissing(t, ctx, "Segment: 21")
	assertContains(t, queryText(t, ctx, "#trains"), "Tag: new-tag", "recovered report landing")
}

// TestTrainsPanelRefreshPreservesOpenFocusAndScroll checks that a 5-second
// refresh keeps an expanded target open, refreshes its TrainView, and keeps
// focus and window scroll in place.
func TestTrainsPanelRefreshPreservesOpenFocusAndScroll(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "summary-head-1", "2026-12-17T10:00:00Z", 1, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(31, "v1", "2026-12-17T09:00:00Z", 10)}),
		}, nil))
	waitTrainsContains(t, ctx, "Head: summary-head-1")

	clickTrainDetailsSummary(t, ctx, "example/app", "main")
	detailReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, detailReq, "/api/v1/observe/trains/main", "example/app")
	replyApp(t, detailReq, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"main", "running", "detail-head-1", "base-1", "2026-12-17T10:00:00Z", nil, nil, nil, nil))
	waitTrainsContains(t, ctx, "Head: detail-head-1")
	waitTrainsContains(t, ctx, "No queued segments.")

	before := evalValue[struct {
		Open     bool    `json:"open"`
		FocusKey string  `json:"focusKey"`
		ScrollY  float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#trains details[data-key="train:example/app:main"]');
		const summary = details ? details.querySelector(":scope > summary") : null;
		if (!summary) return { open: false, focusKey: "", scrollY: 0 };
		summary.focus();
		const filler = document.createElement("pre");
		filler.textContent = "\n".repeat(300);
		filler.dataset.testFiller = "trains";
		document.body.append(filler);
		window.scrollTo(0, 400);
		return {
			open: details.open,
			focusKey: document.activeElement === summary ? (summary.dataset.focusKey || "") : "",
			scrollY: Math.round(window.scrollY),
		};
	})()`)
	if !before.Open || before.FocusKey != "train:example/app:main" || before.ScrollY == 0 {
		t.Fatalf("trains refresh setup = %+v", before)
	}
	evalValue[bool](t, ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`)

	advanceApp(t, ctx, 5*time.Second)
	refreshReq := waitAppRequest(t, api)
	assertDashboardRequest(t, refreshReq, "")
	replyApp(t, refreshReq, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	requests := waitObserveBatch(t, api, 3)
	if len(requests) != 3 {
		t.Fatalf("refresh observe requests = %d, want fleet, report and open train view", len(requests))
	}
	fleet := findObserveRequest(t, requests, "/api/v1/observe/trains", "example/app")
	report := findObserveRequest(t, requests, "/api/v1/observe/report", "example/app")
	view := findObserveRequest(t, requests, "/api/v1/observe/trains/main", "example/app")
	replyApp(t, fleet, http.StatusOK, "application/json", trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "running", "summary-head-2", "2026-12-17T10:01:00Z", 2, 0, false, false),
	))
	replyApp(t, report, http.StatusOK, "application/json", trainsReportBody(t, []any{
		trainsTargetReport("main", []any{trainsLanded(32, "v2", "2026-12-17T10:02:00Z", 20)}),
	}, nil))
	replyApp(t, view, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"main", "running", "detail-head-2", "base-2", "2026-12-17T10:01:00Z", nil, nil, nil, nil))
	waitTrainsContains(t, ctx, "Head: summary-head-2")
	waitTrainsContains(t, ctx, "Head: detail-head-2")
	waitTrainsContains(t, ctx, "Segment: 32")

	after := evalValue[struct {
		Open     bool    `json:"open"`
		FocusKey string  `json:"focusKey"`
		ScrollY  float64 `json:"scrollY"`
	}](t, ctx, `(() => {
		const details = document.querySelector('#trains details[data-key="train:example/app:main"]');
		const summary = details ? details.querySelector(":scope > summary") : null;
		return {
			open: Boolean(details && details.open),
			focusKey: document.activeElement && document.activeElement.dataset
				? (document.activeElement.dataset.focusKey || "") : "",
			scrollY: Math.round(window.scrollY),
		};
	})()`)
	if !after.Open {
		t.Error("expanded train target closed after refresh")
	}
	if after.FocusKey != before.FocusKey {
		t.Errorf("trains focus key after refresh = %q, want %q", after.FocusKey, before.FocusKey)
	}
	if diff := after.ScrollY - before.ScrollY; diff < -1 || diff > 1 {
		t.Errorf("trains scrollY after refresh = %v, want %v", after.ScrollY, before.ScrollY)
	}
	if got := api.observeRequestCount(); got != 6 {
		t.Errorf("observe request count after refresh = %d, want 6", got)
	}
}

// TestTrainsPanelEscapesHostileExternalText checks that hostile project,
// target, tag, head, error and TrainView strings are rendered as literal text
// without creating elements or executing handlers.
func TestTrainsPanelEscapesHostileExternalText(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"}, installPersistentConsoleErrorCapture())
	hostileTargetName := `<img src=x onerror=window.__pwned=4>`
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry(
				"main",
				`<img src=x onerror=window.__pwned=1>`,
				"running",
				`</script><script>window.__pwned=2</script>`,
				"2026-12-17T10:00:00Z",
				1, 0, false, false,
			),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{
				trainsLanded(41, `<img src=x onerror=window.__pwned=3>`, "2026-12-17T09:00:00Z", 30),
			}),
		}, []any{
			map[string]any{"target": hostileTargetName, "cause": "boom"},
		}))
	waitTrainsContains(t, ctx, `Head: </script><script>window.__pwned=2</script>`)
	waitTrainsContains(t, ctx, `Tag: <img src=x onerror=window.__pwned=3>`)
	waitTrainsContains(t, ctx, hostileTargetName+": recent landings unavailable")

	clickTrainDetailsSummary(t, ctx, "example/app", "main")
	viewReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, viewReq, "/api/v1/observe/trains/main", "example/app")
	replyApp(t, viewReq, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"main", "running", `"><b>detail-head</b>`, "base", "2026-12-17T10:00:00Z",
		[]any{
			map[string]any{
				"id": 51, "position": 1, "kind": "unit", "state": "queued", "phase": "queued",
				"tag": `<img src=x onerror=window.__pwned=5>`, "requested_by": `"\"><svg onload=window.__pwned=6>"`,
				"age_seconds": 12,
				"blocker":     map[string]any{"reason": "</script>", "detail": `<svg onload=window.__pwned=7>`},
				"failure":     `<img src=x onerror=window.__pwned=8>`,
			},
		},
		nil,
		nil,
		[]any{
			map[string]any{
				"pool": `<i>pool</i>`, "kind": `"><svg onload=window.__pwned=9>`,
				"online": 1, "busy": 0, "pending": 0, "in_progress": 0,
				"max_concurrent_jobs": nil, "available": 0,
			},
		},
	))
	waitTrainsContains(t, ctx, `Head: "><b>detail-head</b>`)
	waitTrainsContains(t, ctx, `Pool: <i>pool</i>`)
	waitTrainsContains(t, ctx, `</script><script>window.__pwned=2</script>`)

	state := evalValue[struct {
		Pwned     bool   `json:"pwned"`
		Injected  int    `json:"injected"`
		Text      string `json:"text"`
		TagCount  int    `json:"tagCount"`
		HeadCount int    `json:"headCount"`
	}](t, ctx, `(() => ({
		pwned: window.__pwned !== undefined,
		injected: document.querySelectorAll("#trains img, #trains script, #trains b, #trains svg, #trains i").length,
		text: document.getElementById("trains")?.textContent || "",
		tagCount: document.querySelectorAll("#trains .train-landing-tag").length,
		headCount: document.querySelectorAll("#trains .trains-head").length,
	}))()`)
	if state.Pwned {
		t.Error("hostile observe text executed a script handler")
	}
	if state.Injected != 0 {
		t.Errorf("hostile observe text created %d HTML elements in #trains, want 0", state.Injected)
	}
	if state.TagCount != 1 || state.HeadCount == 0 {
		t.Errorf("hostile strings disrupted rendered nodes: tags=%d heads=%d", state.TagCount, state.HeadCount)
	}
	for _, want := range []string{
		`<img src=x onerror=window.__pwned=1>`,
		`</script><script>window.__pwned=2</script>`,
		`Tag: <img src=x onerror=window.__pwned=3>`,
		hostileTargetName + ": recent landings unavailable",
		`"><b>detail-head</b>`,
		`Blocker reason: </script>; Detail: <svg onload=window.__pwned=7>`,
		`Failure: <img src=x onerror=window.__pwned=8>`,
		`Pool: <i>pool</i>`,
	} {
		assertContains(t, state.Text, want, "literal hostile text in #trains")
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors from hostile observe text = %v, want none", errors)
	}
}

// TestTrainsPanelObserveRequestOptionsAndURLEncoding checks through the
// browser fetch wrapper and scripted server that observe requests are GET with
// no-store, only the observe Accept header and an abort signal, and that the
// project query and target paths are encoded as specified.
func TestTrainsPanelObserveRequestOptionsAndURLEncoding(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("release/stable", "configured", "running", "release-fleet-head", "2026-12-17T10:00:00Z", 1, 0, false, false),
			trainsFleetEntry("a b/c+d", "configured", "idle", "encoded-fleet-head", "2026-12-17T09:59:00Z", 0, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, nil, nil))
	waitTrainsContains(t, ctx, "release/stable")
	waitTrainsContains(t, ctx, "a b/c+d")

	const fleetURL = "/api/v1/observe/trains?project=example%2Fapp"
	const reportURL = "/api/v1/observe/report?project=example%2Fapp"
	initialProbe := appFetch(t, ctx)
	if len(initialProbe.ObserveCalls) != 2 {
		t.Fatalf("initial observe fetch calls = %+v, want fleet and report", initialProbe.ObserveCalls)
	}
	for _, wantURL := range []string{fleetURL, reportURL} {
		assertObserveFetchCall(t, findObserveFetchCall(t, initialProbe.ObserveCalls, wantURL), wantURL)
	}

	clickTrainDetailsSummary(t, ctx, "example/app", "release/stable")
	releaseReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, releaseReq, "/api/v1/observe/trains/release~stable", "example/app")
	replyApp(t, releaseReq, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"release/stable", "running", "release-detail-head", "release-base", "2026-12-17T10:01:00Z", nil, nil, nil, nil))
	waitTrainsContains(t, ctx, "Head: release-detail-head")

	clickTrainDetailsSummary(t, ctx, "example/app", "a b/c+d")
	encodedReq := waitObserveBatch(t, api, 1)[0]
	assertObserveRequest(t, encodedReq, "/api/v1/observe/trains/a b~c+d", "example/app")
	replyApp(t, encodedReq, http.StatusOK, "application/json", trainsTrainViewBody(t,
		"a b/c+d", "idle", "encoded-detail-head", "encoded-base", "2026-12-17T10:02:00Z", nil, nil, nil, nil))
	waitTrainsContains(t, ctx, "Head: encoded-detail-head")

	probe := appFetch(t, ctx)
	wantURLs := []string{
		fleetURL,
		reportURL,
		"/api/v1/observe/trains/release~stable?project=example%2Fapp",
		"/api/v1/observe/trains/a%20b~c%2Bd?project=example%2Fapp",
	}
	if len(probe.ObserveCalls) != len(wantURLs) {
		t.Fatalf("observe fetch calls = %+v, want %d calls", probe.ObserveCalls, len(wantURLs))
	}
	for _, wantURL := range wantURLs {
		assertObserveFetchCall(t, findObserveFetchCall(t, probe.ObserveCalls, wantURL), wantURL)
	}
	for _, call := range probe.ObserveCalls {
		if call.Method != http.MethodGet {
			t.Errorf("observe fetch %s method = %q, want GET only", call.URL, call.Method)
		}
	}
}

// TestTrainsPanelObserveTimeoutAbortAndRecovery checks that a report request
// with no response within 10 seconds is aborted by the browser, keeps fleet
// content with a stale marker, and allows the next dashboard refresh to start
// a fresh observe round that recovers.
func TestTrainsPanelObserveTimeoutAbortAndRecovery(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	fleet := findObserveRequest(t, initial, "/api/v1/observe/trains", "example/app")
	report := findObserveRequest(t, initial, "/api/v1/observe/report", "example/app")
	replyApp(t, fleet, http.StatusOK, "application/json", trainsFleetBody(t,
		trainsFleetEntry("main", "configured", "running", "head-timeout", "2026-12-17T10:00:00Z", 1, 0, false, false),
	))

	// A dashboard refresh while observe requests are in flight starts no new
	// observe round.
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	waitAppState(t, ctx, "ok")
	waitTrainsContains(t, ctx, "Head: head-timeout")
	waitTrainsContains(t, ctx, "Loading recent landings...")
	settleAppFrames(t, ctx)
	if got := api.observeRequestCount(); got != 2 {
		t.Errorf("observe requests while in flight = %d, want 2", got)
	}

	appToggleSelector(t, ctx, "#refresh-toggle")
	waitAppCondition(t, ctx, `document.getElementById("refresh-toggle")?.textContent === "Resume refresh"`)
	advanceApp(t, ctx, 5*time.Second)
	waitTrainsContains(t, ctx, "Recent landings unavailable: Request timed out")
	trainsText := queryText(t, ctx, "#trains")
	assertContains(t, trainsText, "Stale data", "report timeout stale state")
	assertContains(t, trainsText, "Head: head-timeout", "fleet content retained after report timeout")
	waitObserveCancelled(t, api, "/api/v1/observe/report", "example/app")

	probe := appFetch(t, ctx)
	if len(probe.ObserveCalls) != 2 {
		t.Fatalf("observe fetch calls after timeout = %+v, want 2", probe.ObserveCalls)
	}
	fleetCall := findObserveFetchCall(t, probe.ObserveCalls, "/api/v1/observe/trains?project=example%2Fapp")
	assertObserveFetchCall(t, fleetCall, "/api/v1/observe/trains?project=example%2Fapp")
	if fleetCall.Aborted {
		t.Error("answered fleet request signal was aborted")
	}
	reportCall := findObserveFetchCall(t, probe.ObserveCalls, "/api/v1/observe/report?project=example%2Fapp")
	assertObserveFetchCall(t, reportCall, "/api/v1/observe/report?project=example%2Fapp")
	if !reportCall.Aborted {
		t.Error("timed out report request signal was not aborted")
	}

	// After the timeout, resuming refresh starts a fresh observe round that
	// can clear the timeout and stale state.
	appToggleSelector(t, ctx, "#refresh-toggle")
	advanceApp(t, ctx, 5*time.Second)
	third := waitAppRequest(t, api)
	assertDashboardRequest(t, third, "")
	replyApp(t, third, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	recovery := waitObserveBatch(t, api, 2)
	replyTrainsFleetReport(t, recovery, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "head-recovered", "2026-12-17T10:05:00Z", 0, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(7, "v1", "2026-12-17T10:04:00Z", 15)}),
		}, nil))
	waitTrainsContains(t, ctx, "Head: head-recovered")
	waitTrainsContains(t, ctx, "Segment: 7")
	waitTrainsMissing(t, ctx, "Stale data")
	waitTrainsMissing(t, ctx, "Request timed out")
	if got := api.observeRequestCount(); got != 4 {
		t.Errorf("observe request count after recovery = %d, want 4", got)
	}
	_ = report
}

// TestTrainsPanelNonURNErrorAndNetworkFailure checks that non-urn problem
// responses show the HTTP status fallback and dropped connections show the
// safe network failure text.
func TestTrainsPanelNonURNErrorAndNetworkFailure(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"})
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusServiceUnavailable, trainsJSON(t, map[string]any{"type": "about:blank", "detail": "boom"}),
		http.StatusBadRequest, trainsJSON(t, map[string]any{"type": "about:blank", "detail": "bad"}))
	waitTrainsContains(t, ctx, "Train status unavailable: Observe request failed (HTTP 503)")
	waitTrainsContains(t, ctx, "Recent landings unavailable: Observe request failed (HTTP 400)")

	requests := refreshTrainsDashboard(t, ctx, api, "", []string{"example/app"})
	api.dropping.Store(true)
	for _, req := range requests {
		select {
		case req.replies <- appReply{abort: true}:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out aborting observe request %s", req.path)
		}
	}
	waitTrainsContains(t, ctx, "Train status unavailable: Request failed")
	waitTrainsContains(t, ctx, "Recent landings unavailable: Request failed")
	waitTrainsMissing(t, ctx, "Observe request failed (HTTP")
}

// TestTrainsPanelFormatsTimesInBrowserTimezone checks that target observed_at
// and recent landing landed_at use the browser local timezone format.
func TestTrainsPanelFormatsTimesInBrowserTimezone(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	ctx, initial := openTrainsApp(t, api, "/", []string{"example/app"}, homepageTimezoneAction("America/Phoenix"))
	replyTrainsFleetReport(t, initial, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "head", "2026-12-17T10:00:00Z", 0, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(71, "v1", "2026-12-17T10:05:00Z", 30)}),
		}, nil))
	waitTrainsContains(t, ctx, "Observed: 2026-12-17 03:00:00 UTC-07:00")
	waitTrainsContains(t, ctx, "Landed: 2026-12-17 03:05:00 UTC-07:00")
	trainsText := queryText(t, ctx, "#trains")
	assertNotContains(t, trainsText, "2026-12-17 10:00:00", "trains observed time in browser timezone")
	assertNotContains(t, trainsText, "UTC+00:00", "trains time with browser offset")
}

// TestTrainsPanelModuleLoadFailureKeepsDashboardWorking checks that a failed
// dynamic trains module import shows the safe unavailable state, leaves the
// other sections working, and retries on the next dashboard refresh.
func TestTrainsPanelModuleLoadFailureKeepsDashboardWorking(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	api.scriptObserve()
	var failed atomic.Bool
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/trains.js" && !failed.Swap(true) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture())
	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replyApp(t, first, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	waitAppState(t, ctx, "ok")
	waitTrainsContains(t, ctx, "Trains data unavailable.")
	if !evalValue[bool](t, ctx, `Boolean(document.querySelector("#trains [data-section-body] > p.trains-unavailable"))`) {
		t.Error("module load failure fallback is missing the trains-unavailable style")
	}
	assertContains(t, queryText(t, ctx, "#needs"), "Decision needed", "needs section after trains module failure")
	assertContains(t, queryText(t, ctx, "#tasks"), "Deliver the Dashboard web page", "tasks section after trains module failure")
	settleAppFrames(t, ctx)
	if got := api.observeRequestCount(); got != 0 {
		t.Errorf("observe requests after trains module failure = %d, want 0", got)
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors after trains module failure = %v, want none", errors)
	}

	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusOK, "application/json", trainsDashboardReply(t, []string{"example/app"}))
	requests := waitObserveBatch(t, api, 2)
	replyTrainsFleetReport(t, requests, "example/app",
		http.StatusOK, trainsFleetBody(t,
			trainsFleetEntry("main", "configured", "running", "head-after-failure", "2026-12-17T10:00:00Z", 1, 0, false, false),
		),
		http.StatusOK, trainsReportBody(t, []any{
			trainsTargetReport("main", []any{trainsLanded(61, "v1", "2026-12-17T09:00:00Z", 15)}),
		}, nil))
	waitTrainsContains(t, ctx, "Head: head-after-failure")
	waitTrainsContains(t, ctx, "Segment: 61")
	waitTrainsMissing(t, ctx, "Trains data unavailable.")
}
