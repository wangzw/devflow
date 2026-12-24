package dashboard

import (
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type redesignLimitRuntimeResult struct {
	Truncated        string   `json:"truncated"`
	Short            string   `json:"short"`
	LimitOne         string   `json:"limitOne"`
	LimitZero        string   `json:"limitZero"`
	NonString        string   `json:"nonString"`
	RawNow           string   `json:"rawNow"`
	RepoMaxWidth     string   `json:"repoMaxWidth"`
	RepoOverflow     string   `json:"repoOverflow"`
	RepoTextOverflow string   `json:"repoTextOverflow"`
	RepoWhiteSpace   string   `json:"repoWhiteSpace"`
	RepoTruncated    bool     `json:"repoTruncated"`
	RepoTitle        string   `json:"repoTitle"`
	RepoAria         string   `json:"repoAria"`
	PagerDisplay     string   `json:"pagerDisplay"`
	PagerButtonText  []string `json:"pagerButtonText"`
	Resources        []string `json:"resources"`
	StyleSheets      []string `json:"styleSheets"`
	CSPViolations    int      `json:"cspViolations"`
}

// TestRedesignNowLimits verifies the Now pagination bounds, caps and unit
// detail truncation against a large fixture with a controlled controller.
func TestRedesignNowLimits(t *testing.T) {
	ctx := openRedesignKernelTestPage(t)
	evaluateRedesignNowKernelChecks(t, ctx, `
  const projects = [
    "example/p0", "example/p1", "example/p2",
    "example/p3", "example/p4", "example/p5",
  ];
  const active = [];
  for (let id = 1; id <= 40; id += 1) {
    active.push(mkUnit("example/p0", id, "In progress", {
      status_at: "2026-12-20T11:55:00Z",
      usual_seconds: 60,
      usual_count: 6,
    }));
  }
  const dependency = (id, projectName) => ({
    kind: "dependency",
    item: {
      id,
      project: projectName || "example/p0",
      kind: "unit",
      title: "Dependency " + id,
      issue: (projectName || "example/p0") + "#" + id,
      status: "In progress",
    },
    text: "waiting for " + id,
  });
  for (let id = 3001; id <= 3010; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", { status_at: "2026-12-20T11:50:00Z" }));
  }
  for (let id = 1001; id <= 1010; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", {
      status_at: "2026-12-20T11:50:00Z",
      blocked: [dependency(1)],
    }));
  }
  for (let id = 2001; id <= 2025; id += 1) {
    active.push(mkUnit("example/p0", id, "Dispatched", {
      status_at: "2026-12-20T11:50:00Z",
      blocked: [dependency(1001)],
    }));
  }
  const tasks = [];
  for (let index = 1; index <= 16; index += 1) {
    const id = 500 + index;
    tasks.push({
      project: "example/p0",
      owner: "owner" + index,
      item: { id, kind: "task", title: "Task " + index, issue: "example/p0#" + id, status: "In progress" },
      total_units: 0,
      landed_units: 0,
      units: [],
      all_units: [],
      waits: [],
    });
  }
  const waiting = [];
  for (let id = 1; id <= 23; id += 1) {
    waiting.push(mkWaiting("example/p0", id, "2026-12-20T10:" + String(id).padStart(2, "0") + ":00Z"));
  }
  const sessions = [];
  for (let index = 1; index <= 14; index += 1) {
    sessions.push(mkSession("session-" + String(index).padStart(2, "0"), {
      last_recorded: "2026-12-20T11:50:00Z",
      last_received: "2026-12-20T11:51:00Z",
    }));
  }
  const anomalies = [];
  for (let index = 1; index <= 8; index += 1) {
    anomalies.push({
      project: "example/p0",
      id: "a" + index,
      kind: "overdue",
      since: "2026-12-20T11:30:00Z",
      recipients: ["recipient-" + index],
    });
  }
  const finished = [];
  for (let index = 1; index <= 14; index += 1) {
    const id = 4000 + index;
    finished.push({
      project: "example/p0",
      item: {
        id,
        kind: "unit",
        title: "Finished " + index,
        issue: "example/p0#" + id,
        status: "Landed",
      },
      ended_at: "2026-12-20T11:" + String(40 - index).padStart(2, "0") + ":00Z",
      session: "engineer",
    });
  }
  const raw = baseRaw({
    projects,
    waiting,
    sessions,
    anomalies,
    finished,
    active: { tasks, units: active },
  });
  const segments = [];
  for (let index = 1; index <= 20; index += 1) {
    segments.push({
      id: index,
      tag: "v" + index,
      position: index,
      state: index <= 2 ? "failed" : "accepted",
      phase: index <= 2 ? "failed" : "queued",
      requested_by: "engineer",
      requested_at: "2026-12-20T11:00:00Z",
      failure: index <= 2 ? "failed-" + index : null,
    });
  }
  const h = makeHarness({
    responder: (call) => {
      const url = call.url;
      if (url.startsWith("/api/v1/dashboard")) return jsonResponse(200, raw);
      if (url.startsWith("/api/v1/observe/trains/")) {
        const name = urlTarget(url);
        return jsonResponse(200, name === "busy" ? trainBody("busy", segments) : trainBody(name));
      }
      if (url.startsWith("/api/v1/observe/trains?")) {
        const project = urlProject(url);
        return jsonResponse(200, fleetBody(
          project === "example/p0"
            ? [fleetTarget("busy", 18, 2)]
            : [fleetTarget("main", 0, 0)],
        ));
      }
      if (url.startsWith("/api/v1/observe/report?")) return jsonResponse(200, reportBody([]));
      return jsonResponse(404, {});
    },
  });
  h.create({ views: nowViews(h) }).start();
  await h.flush();

  const needsPanel = document.getElementById("needs");
  eq(needsPanel.querySelectorAll("article.need").length, 3, "needs full rows");
  eq(needsPanel.querySelectorAll("details.disclosure").length, 10, "needs initial folded rows");
  needsPanel.querySelector(".pager-more").click();
  eq(needsPanel.querySelectorAll("details.disclosure").length, 20, "needs next folded page");
  eq(needsPanel.querySelector(".pager-more"), null, "needs pager finished");

  const flightPanel = document.getElementById("flight");
  eq(flightPanel.querySelectorAll(".urow").length, 15, "flight initial rows");
  flightPanel.querySelector(".pager-more").click();
  eq(flightPanel.querySelectorAll(".urow").length, 40, "flight next page to total");
  eq(flightPanel.querySelector(".pager-more"), null, "flight pager finished");

  const tasksPanel = document.getElementById("tasks");
  eq(tasksPanel.querySelectorAll(".task").length, 6, "tasks initial rows");
  tasksPanel.querySelector(".pager-more").click();
  eq(tasksPanel.querySelectorAll(".task").length, 16, "tasks next page");
  tasksPanel.querySelector(".pager-more").click();
  eq(tasksPanel.querySelectorAll(".task").length, 17, "tasks root row final page");
  eq(tasksPanel.querySelector(".pager-more"), null, "tasks pager finished");

  const queuePanel = document.getElementById("queue");
  const readyPager = queuePanel.querySelector('[data-render-key="pager:queue:ready"]');
  const nextPager = queuePanel.querySelector('[data-render-key="pager:queue:next"]');
  eq(readyPager.querySelectorAll(".urow").length, 8, "ready initial rows");
  eq(nextPager.querySelectorAll(".urow").length, 8, "next initial rows");
  readyPager.querySelector(".pager-more").click();
  nextPager.querySelector(".pager-more").click();
  eq(readyPager.querySelectorAll(".urow").length, 10, "ready next page");
  eq(nextPager.querySelectorAll(".urow").length, 10, "next next page");
  const firstNext = nextPager.querySelector('.urow[data-unit="example/p0:1001"]');
  check(Boolean(firstNext), "next row with dependent chain exists");
  firstNext.querySelector(".row-toggle").click();
  eq(firstNext.querySelectorAll(".urow-detail .ref-list .dep").length, 24, "unblocks capped at 24");
  check(firstNext.querySelector(".urow-detail").textContent.includes("and 1 more"), "unblocks remainder label");
  const laterDetails = queuePanel.querySelector('details[data-state-key="queue:later"]');
  eq(laterDetails.open, false, "Later starts closed");
  laterDetails.open = true;
  laterDetails.dispatchEvent(new Event("toggle"));
  const laterLive = queuePanel.querySelector('details[data-state-key="queue:later"]');
  const laterPager = laterLive.querySelector('[data-render-key="pager:queue:later"]');
  eq(laterPager.querySelectorAll(".urow").length, 20, "Later initial rows after open");
  laterPager.querySelector(".pager-more").click();
  eq(laterLive.querySelectorAll(".urow").length, 25, "Later final page");
  eq(laterLive.querySelector(".pager-more"), null, "Later pager finished");

  const sessionsPanel = document.getElementById("sessions");
  eq(sessionsPanel.querySelectorAll(".session").length, 6, "sessions initial cards");
  sessionsPanel.querySelector(".pager-more").click();
  eq(sessionsPanel.querySelectorAll(".session").length, 14, "sessions final page");
  eq(sessionsPanel.querySelector(".pager-more"), null, "sessions pager finished");

  const trainsPanel = document.getElementById("trains");
  eq(trainsPanel.querySelectorAll(".train-group").length, 3, "trains initial groups");
  const trainsPager = trainsPanel.querySelector(":scope > .pager > .pager-more");
  check(Boolean(trainsPager), "trains group pager exists");
  trainsPager.click();
  eq(trainsPanel.querySelectorAll(".train-group").length, 6, "trains final groups");
  eq(trainsPanel.querySelector(":scope > .pager > .pager-more"), null, "trains pager finished");
  const busyQueue = trainsPanel.querySelector('.train[data-target="busy"] .train-queue');
  check(Boolean(busyQueue), "busy queue present");
  eq(busyQueue.querySelectorAll("li.segment").length, 3, "multi-project queue head and failures");
  eq(busyQueue.querySelectorAll("li.segment .tag[data-tone=\"critical\"]").length, 2, "failed segments first");
  const segmentPager = busyQueue.querySelector('[data-render-key="pager:segments:example/p0:busy"]');
  segmentPager.querySelector(".pager-more").click();
  eq(busyQueue.querySelectorAll("li.segment").length, 13, "segment queue next page");
  segmentPager.querySelector(".pager-more").click();
  eq(busyQueue.querySelectorAll("li.segment").length, 20, "segment queue final page");
  eq(segmentPager.querySelector(".pager-more"), null, "segment queue pager finished");

  const anomalyPanel = document.getElementById("anomalies-now");
  eq(anomalyPanel.querySelectorAll(".anomaly-groups > li").length, 6, "anomaly groups capped");
  check(anomalyPanel.querySelector(".more-line").textContent.includes("2 more groups"), "anomaly more count");
  eq(document.querySelectorAll("#activity .activities > li.activity").length, 12, "activity capped at 12");
  await h.cleanup();
`)
}

func TestRedesignLimits(t *testing.T) {
	t.Parallel()

	t.Run("shared source boundaries and scope", func(t *testing.T) {
		uiSource := readSharedWebFile(t, "shared/ui.js")
		chartsSource := readSharedWebFile(t, "shared/charts.js")
		componentsCSS := readSharedWebFile(t, "shared/components.css")
		index := readSharedWebFile(t, "redesign/index.html")

		for _, name := range []string{"shared/ui.js", "shared/charts.js", "shared/components.css"} {
			if strings.TrimSpace(readSharedWebFile(t, name)) == "" {
				t.Errorf("%s is empty", name)
			}
		}
		for _, name := range []string{
			"redesign/views/work.js", "redesign/views/audit.js", "redesign/views/stats.js",
			"server.py", "sample.js", "stress.js", "prototype-config.json",
		} {
			if _, err := fs.Stat(WebFS(), name); err == nil {
				t.Errorf("out-of-scope or demo file %s is present in WebFS", name)
			}
		}
		for _, name := range []string{
			"redesign/model.js", "redesign/patch.js", "redesign/kernel.js", "redesign/views.js",
			"redesign/views/now.js", "redesign/views/units.js", "redesign/trains-loader.js",
		} {
			if source := readSharedWebFile(t, name); strings.Contains(source, `from "/trains.js"`) {
				t.Errorf("%s statically imports /trains.js; use the lazy loader", name)
			}
			info, err := fs.Stat(WebFS(), name)
			if err != nil || info.IsDir() || info.Size() == 0 {
				t.Errorf("integrated redesign module %s is missing or empty: stat err=%v", name, err)
			}
		}

		importRE := regexp.MustCompile(`from\s+"([^"]+)"`)
		imports := func(source string) []string {
			var found []string
			for _, match := range importRE.FindAllStringSubmatch(source, -1) {
				found = append(found, match[1])
			}
			slices.Sort(found)
			return found
		}
		if got := imports(uiSource); !slices.Equal(got, []string{"./i18n.js", "./time.js"}) {
			t.Errorf("shared/ui.js imports = %v, want ./i18n.js and ./time.js", got)
		}
		wantChartsImports := []string{"/trend.js", "./i18n.js", "./ui.js"}
		slices.Sort(wantChartsImports)
		if got := imports(chartsSource); !slices.Equal(got, wantChartsImports) {
			t.Errorf("shared/charts.js imports = %v, want %v", got, wantChartsImports)
		}
		for _, name := range []string{"shared/ui.js", "shared/charts.js"} {
			source := readSharedWebFile(t, name)
			for _, forbidden := range []string{
				"redesign/", "/redesign", "boot.js", "app.js", "kernel.js", "model.js",
				"patch.js", "views.js", "style.css",
			} {
				if strings.Contains(source, forbidden) {
					t.Errorf("%s references shell module %q", name, forbidden)
				}
			}
			for _, forbidden := range []string{
				"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "DOMParser",
				"fetch(", "XMLHttpRequest", "localStorage", "sessionStorage", "setInterval",
			} {
				if strings.Contains(source, forbidden) {
					t.Errorf("%s contains forbidden API %q", name, forbidden)
				}
			}
		}
		for _, forbidden := range []string{"lookup(", "TRANSLATED_ATTRS", "devflow.prototype"} {
			if strings.Contains(uiSource, forbidden) {
				t.Errorf("shared/ui.js contains legacy auto-translation marker %q", forbidden)
			}
		}

		for _, want := range []string{
			".panel", ".panel-head", ".panel-aside", ".count", ".empty", ".notice",
			".pill", ".pill[data-tone=\"warn\"]", ".tag", ".tag[data-tone=\"critical\"]",
			".ref", ".ref-repo", "max-width: 9ch", "text-overflow: ellipsis",
			".elapsed", ".meter", ".meter-fill", ".progress", ".progress-seg",
			".disclosure", ".disclosure-toggle", ".disclosure-body",
			".pager", "display: contents", ".pager-more",
			".chart-grid", ".chart", ".chart-plot", ".chart-readout", ".tip",
			".trend-details", ".table-scroll", ".data-table", ".spark-line",
			"clip-path: inset(50%)", "prefers-reduced-motion: reduce",
		} {
			if !strings.Contains(componentsCSS, want) {
				t.Errorf("shared/components.css missing %q", want)
			}
		}
		lowerCSS := strings.ToLower(componentsCSS)
		for _, forbidden := range []string{
			"proto-bar", "prototype", "data-theme", "sample.js", "stress.js", "server.py",
			"playwright", "http://", "https://",
		} {
			if strings.Contains(lowerCSS, forbidden) {
				t.Errorf("shared/components.css contains forbidden marker %q", forbidden)
			}
		}
		for _, forbidden := range []string{
			".topbar", ".projects", ".views", ".topbar-tools", ".status-line",
			".refresh-controls", ".language", ".skip-link", ".project-select", "main {",
		} {
			if strings.Contains(componentsCSS, forbidden) {
				t.Errorf("shared/components.css contains shell selector %q", forbidden)
			}
		}
		hexColor := regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b`)
		if match := hexColor.FindString(componentsCSS); match != "" {
			t.Errorf("shared/components.css has hardcoded color %q, want shared tokens", match)
		}
		colorFunc := regexp.MustCompile(`(?i)\b(?:rgb|hsl)a?\(`)
		if match := colorFunc.FindString(componentsCSS); match != "" {
			t.Errorf("shared/components.css has hardcoded color function %q, want shared tokens", match)
		}

		root := parseHTMLDocument(t, []byte(index))
		var styles []string
		for _, link := range root.findTag("link") {
			if rel, _ := link.attr("rel"); rel == "stylesheet" {
				href, _ := link.attr("href")
				styles = append(styles, href)
			}
		}
		wantStyles := []string{"/shared/tokens.css", "/shared/base.css", "/shared/components.css", "./style.css"}
		if !slices.Equal(styles, wantStyles) {
			t.Errorf("shell stylesheets = %v, want %v", styles, wantStyles)
		}
		for _, violation := range redesignInlineViolations([]byte(index)) {
			t.Error(violation)
		}
		for _, forbidden := range []string{
			"shared/ui.js", "shared/charts.js", "charts.js", "model.js", "patch.js",
			"kernel.js", "views.js", "proto-bar", "prototype",
		} {
			if strings.Contains(index, forbidden) {
				t.Errorf("redesign/index.html references out-of-scope or demo marker %q", forbidden)
			}
		}
	})

	t.Run("served shared components css and headers", func(t *testing.T) {
		base := serveRedesignTestPage(t, nil)
		response, err := http.Get(base + "/shared/components.css")
		if err != nil {
			t.Fatalf("GET /shared/components.css: %v", err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read /shared/components.css: %v", err)
		}
		if response.StatusCode != http.StatusOK {
			t.Errorf("GET /shared/components.css status = %d, want 200", response.StatusCode)
		}
		if got, want := response.Header.Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'"; got != want {
			t.Errorf("Content-Security-Policy = %q, want %q", got, want)
		}
		if got := response.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/css") {
			t.Errorf("Content-Type = %q, want text/css", got)
		}
		if string(body) != readSharedWebFile(t, "shared/components.css") {
			t.Error("served /shared/components.css differs from the embedded file")
		}
		shell, err := http.Get(base + "/redesign/")
		if err != nil {
			t.Fatalf("GET /redesign/: %v", err)
		}
		defer shell.Body.Close()
		if shell.StatusCode != http.StatusOK {
			t.Errorf("GET /redesign/ status = %d, want 200", shell.StatusCode)
		}
		if got := shell.Header.Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'none'" {
			t.Errorf("shell Content-Security-Policy = %q", got)
		}
	})

	t.Run("runtime limits csp and component loading", func(t *testing.T) {
		ctx := openRedesignModulePage(t, "UTC")
		got := homepageEval[redesignLimitRuntimeResult](t, ctx, `(async () => {
			const ui = await import("/shared/ui.js");
			const i18n = await import("/shared/i18n.js");
			i18n.setLocale("zh");
			const long = ui.ref({ issue: "acme/very-long-repository-name#9" }, { single: false });
			document.body.appendChild(long);
			const repo = long.querySelector(".ref-repo");
			const repoStyle = getComputedStyle(repo);
			const refInfo = {
				maxWidth: repoStyle.maxWidth,
				overflow: repoStyle.overflow,
				textOverflow: repoStyle.textOverflow,
				whiteSpace: repoStyle.whiteSpace,
				truncated: repo.scrollWidth > repo.clientWidth,
				title: long.getAttribute("title") || "",
				aria: long.getAttribute("aria-label") || "",
			};
			long.remove();
			const map = new Map();
			const store = {
				get: (key, fallback) => map.has(key) ? map.get(key) : fallback,
				set: (key, value) => map.set(key, value),
				has: (key) => map.has(key),
				delete: (key) => map.delete(key),
			};
			const items = [{ id: "1", label: "Now" }, { id: "2", label: "Two" }];
			const box = ui.pager(store, "limits", items, (item) => ui.h("div", { class: "row" }, item.label), 1, 1);
			document.body.appendChild(box);
			const pagerDisplay = getComputedStyle(box).display;
			const button = box.querySelector(".pager-more");
			const pagerButtonText = button ? Array.from(button.querySelectorAll("span")).map((span) => span.textContent || "") : [];
			box.remove();
			const resources = performance.getEntriesByType("resource")
				.map((entry) => entry.name)
				.filter((name) => name.endsWith("/shared/components.css"));
			const styleSheets = Array.from(document.styleSheets).map((sheet) => sheet.href || "");
			return {
				truncated: ui.truncate("abcdef", 4),
				short: ui.truncate("abc", 4),
				limitOne: ui.truncate("abcdef", 1),
				limitZero: ui.truncate("abcdef", 0),
				nonString: ui.truncate(42, 4),
				rawNow: ui.truncate("Now", 10),
				repoMaxWidth: refInfo.maxWidth,
				repoOverflow: refInfo.overflow,
				repoTextOverflow: refInfo.textOverflow,
				repoWhiteSpace: refInfo.whiteSpace,
				repoTruncated: refInfo.truncated,
				repoTitle: refInfo.title,
				repoAria: refInfo.aria,
				pagerDisplay,
				pagerButtonText,
				resources,
				styleSheets,
				cspViolations: window.__cspViolations ? window.__cspViolations.length : -1,
			};
		})()`)

		if got.Truncated != "abc…" || got.Short != "abc" || got.LimitOne != "…" ||
			got.LimitZero != "" || got.NonString != "" || got.RawNow != "Now" {
			t.Errorf("truncate = %q/%q/%q/%q/%q/%q",
				got.Truncated, got.Short, got.LimitOne, got.LimitZero, got.NonString, got.RawNow)
		}
		if !strings.HasSuffix(got.RepoMaxWidth, "px") || got.RepoMaxWidth == "0px" ||
			got.RepoOverflow != "hidden" ||
			got.RepoTextOverflow != "ellipsis" || got.RepoWhiteSpace != "nowrap" || !got.RepoTruncated {
			t.Errorf("ref-repo limits = max-width %q overflow %q text-overflow %q white-space %q truncated %t",
				got.RepoMaxWidth, got.RepoOverflow, got.RepoTextOverflow, got.RepoWhiteSpace, got.RepoTruncated)
		}
		if payload := "acme/very-long-repository-name#9"; got.RepoTitle != payload || got.RepoAria != payload {
			t.Errorf("full issue tooltip = title %q aria %q, want %q", got.RepoTitle, got.RepoAria, payload)
		}
		if got.PagerDisplay != "contents" {
			t.Errorf("pager display = %q, want contents", got.PagerDisplay)
		}
		if !slices.Equal(got.PagerButtonText, []string{"再显示 1 项", "还有 1 项没有显示"}) {
			t.Errorf("pager button spans = %v", got.PagerButtonText)
		}
		if len(got.Resources) == 0 {
			t.Errorf("components.css resource not loaded: %v", got.Resources)
		}
		loadedCSS := false
		for _, href := range got.StyleSheets {
			if strings.HasSuffix(href, "/shared/components.css") {
				loadedCSS = true
			}
		}
		if !loadedCSS {
			t.Errorf("styleSheets do not include /shared/components.css: %v", got.StyleSheets)
		}
		if got.CSPViolations != 0 {
			t.Errorf("page CSP violations = %d, want 0", got.CSPViolations)
		}
		assertRedesignClean(t, ctx)
	})
}
