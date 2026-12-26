package dashboard

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

const replayFromISO = "2026-12-17T02:00:00.000Z"

// replayOnePage returns the state-first fixture without continuation cursors.
func replayOnePage(t *testing.T) map[string]any {
	t.Helper()
	doc := replayTestdata(t, "state-first")
	doc["next"] = nil
	doc["sessions_next"] = nil
	return doc
}

// replayAnswerOne answers the next replay request with doc and waits for the
// page to show it.
func replayAnswerOne(t *testing.T, p *replayPage, doc map[string]any) replayRequest {
	t.Helper()
	req := p.api.Expect(t, "/api/v1/replay")
	req.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")
	return req
}

// openWideReplayPage opens location at 1440px, wide enough for the header to
// show two short project names as links.
func openWideReplayPage(t *testing.T, location string, opts ...replayPageOption) *replayPage {
	t.Helper()
	p := openReplayPage(t, location, opts...)
	playerViewport(t, p, 1440, 900)
	return p
}

type replayHeaderView struct {
	Brand    string `json:"brand"`
	Projects []struct {
		Tag     string `json:"tag"`
		Text    string `json:"text"`
		Href    string `json:"href"`
		Current string `json:"current"`
		Title   string `json:"title"`
	} `json:"projects"`
	Options  []string `json:"options"`
	Selected string   `json:"selected"`
	Views    []struct {
		Text    string `json:"text"`
		Href    string `json:"href"`
		Current string `json:"current"`
	} `json:"views"`
	Language []struct {
		Text    string `json:"text"`
		Pressed string `json:"pressed"`
	} `json:"language"`
	LanguageLabel string `json:"languageLabel"`
	Status        string `json:"status"`
	StatusText    string `json:"statusText"`
	StatusDetail  string `json:"statusDetail"`
	StatusTitle   string `json:"statusTitle"`
	StatusTime    struct {
		Text     string `json:"text"`
		Datetime string `json:"datetime"`
		Title    string `json:"title"`
	} `json:"statusTime"`
	StatusRole   string `json:"statusRole"`
	StatusLive   string `json:"statusLive"`
	Reload       string `json:"reload"`
	Skip         string `json:"skip"`
	Title        string `json:"title"`
	Lang         string `json:"lang"`
	Notice       string `json:"notice"`
	NoticeHidden bool   `json:"noticeHidden"`
	Choose       []struct {
		Text string `json:"text"`
		Href string `json:"href"`
	} `json:"choose"`
	ChooseTitle  string `json:"chooseTitle"`
	ChooseHidden bool   `json:"chooseHidden"`
	StageHidden  bool   `json:"stageHidden"`
	LogHidden    bool   `json:"logHidden"`
	Drops        string `json:"drops"`
	DropsTitle   string `json:"dropsTitle"`
	DropsHidden  bool   `json:"dropsHidden"`
	Time         string `json:"time"`
	Playing      string `json:"playing"`
	Range        string `json:"range"`
	Transport    string `json:"transport"`
}

const replayHeaderScript = `(() => {
  const q = (selector) => document.querySelector(selector);
  const textOf = (node) => node ? node.textContent.trim() : "";
  const select = q("#projects select");
  return {
    brand: q(".topbar .brand")?.getAttribute("href") || "",
    projects: Array.from(document.querySelectorAll("#projects > a, #projects > span")).map((node) => ({
      tag: node.tagName.toLowerCase(),
      text: textOf(node),
      href: node.getAttribute("href") || "",
      current: node.getAttribute("aria-current") || "",
      title: node.getAttribute("title") || "",
    })),
    options: select ? Array.from(select.options).map((option) => option.value + "=" + option.textContent) : [],
    selected: select ? select.value : "",
    views: Array.from(document.querySelectorAll("#views a")).map((node) => ({
      text: textOf(node),
      href: node.getAttribute("href") || "",
      current: node.getAttribute("aria-current") || "",
    })),
    language: Array.from(document.querySelectorAll("#language button")).map((node) => ({
      text: textOf(node),
      pressed: node.getAttribute("aria-pressed") || "",
    })),
    languageLabel: q("#language")?.getAttribute("aria-label") || "",
    status: q("#status")?.dataset.state || "",
    statusText: textOf(q("#status-text")),
    statusDetail: textOf(q("#status-detail")),
    statusTitle: q("#status-detail")?.getAttribute("title") || "",
    statusTime: (() => {
      const time = q("#status-detail time");
      return time ? { text: time.textContent, datetime: time.getAttribute("datetime") || "", title: time.getAttribute("title") || "" } : { text: "", datetime: "", title: "" };
    })(),
    statusRole: q("#status")?.getAttribute("role") || "",
    statusLive: q("#status")?.getAttribute("aria-live") || "",
    reload: textOf(q("#reload")),
    skip: textOf(q(".skip-link")),
    title: document.title,
    lang: document.documentElement.lang,
    notice: textOf(q("#notice")),
    noticeHidden: q("#notice").hidden,
    choose: Array.from(document.querySelectorAll("#choose a")).map((node) => ({ text: textOf(node), href: node.getAttribute("href") || "" })),
    chooseTitle: textOf(q("#choose h2")),
    chooseHidden: q("#choose").hidden,
    stageHidden: q("#stage").hidden,
    logHidden: q("#log").hidden,
    drops: textOf(q("#drops")),
    dropsTitle: q("#drops")?.getAttribute("title") || "",
    dropsHidden: q("#drops").hidden,
    time: q("#content").dataset.time || "",
    playing: q("#content").dataset.playing || "",
    range: q("#range")?.getAttribute("aria-label") || "",
    transport: q("#transport")?.getAttribute("aria-label") || "",
  };
})()`

func replayHeader(t *testing.T, p *replayPage) replayHeaderView {
	t.Helper()
	return replayEval[replayHeaderView](t, p.ctx, replayHeaderScript)
}

func replayViewTexts(view replayHeaderView) []string {
	out := make([]string, 0, len(view.Views))
	for _, link := range view.Views {
		out = append(out, link.Text+" "+link.Href+" "+link.Current)
	}
	return out
}

// TestReplayAppLoadsContinuationPages checks that the page stays loading
// while it reads the event and session continuation pages and shows the
// replay of all pages once they are read; the requests themselves are checked
// on the model.
func TestReplayAppLoadsContinuationPages(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fapp")
	first := p.api.Expect(t, "/api/v1/replay")
	view := replayHeader(t, p)
	if view.Status != "loading" || view.StatusText != "Loading" || view.NoticeHidden || view.Notice != "Loading…" {
		t.Errorf("while loading: status %q %q, notice %q hidden %v", view.Status, view.StatusText, view.Notice, view.NoticeHidden)
	}
	first.JSON(t, http.StatusOK, replayTestdata(t, "state-first"))
	for _, fixture := range []string{"state-events-2", "state-events-3", "state-sessions-2", "state-sessions-3"} {
		req := p.api.Expect(t, "/api/v1/replay")
		if during := replayHeader(t, p); during.Status != "loading" {
			t.Errorf("status during continuation = %q, want loading", during.Status)
		}
		req.JSON(t, http.StatusOK, replayTestdata(t, fixture))
	}
	p.waitState(t, "ok")
	p.api.Quiet(t)

	view = replayHeader(t, p)
	if view.StatusText != "Loaded" || view.StatusDetail != "10 entries" {
		t.Errorf("status = %q / %q, want Loaded / 10 entries", view.StatusText, view.StatusDetail)
	}
	if !strings.HasPrefix(view.StatusTitle, "content as of 2026-12-17 10:00:00 UTC+00:00") {
		t.Errorf("status title = %q, want the content time", view.StatusTitle)
	}
	if !view.NoticeHidden || view.StageHidden || view.LogHidden || !view.ChooseHidden {
		t.Errorf("regions: notice hidden %v, stage hidden %v, log hidden %v, choose hidden %v",
			view.NoticeHidden, view.StageHidden, view.LogHidden, view.ChooseHidden)
	}
	if view.Time != replayFromISO || view.Playing != "false" {
		t.Errorf("playhead = %q playing %q, want %s and paused", view.Time, view.Playing, replayFromISO)
	}
	p.assertClean(t)
}

// TestReplayAppHeader checks the header after a load: project links that keep
// the range, the four view tabs linking to the main page with the project,
// the current Replay tab, the read status, the language switch, the title and
// the note about telemetry not kept, whose counts carry separators.
func TestReplayAppHeader(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	view := replayHeader(t, p)
	if view.Brand != "/" {
		t.Errorf("brand href = %q, want /", view.Brand)
	}
	if len(view.Projects) != 2 {
		t.Fatalf("project links = %+v, want two", view.Projects)
	}
	for i, want := range []struct{ text, href, current string }{
		{"example/app", "/replay/?project=example%2Fapp", "page"},
		{"example/lib", "/replay/?project=example%2Flib", ""},
	} {
		got := view.Projects[i]
		if got.Tag != "a" || got.Text != want.text || got.Href != want.href || got.Current != want.current {
			t.Errorf("project link %d = %+v, want %+v", i, got, want)
		}
	}
	wantViews := []string{
		"Now /?project=example%2Fapp ",
		"Work /?project=example%2Fapp&view=work ",
		"Audit /?project=example%2Fapp&view=audit ",
		"Stats /?project=example%2Fapp&view=stats ",
		"Replay /replay/?project=example%2Fapp page",
	}
	if got := replayViewTexts(view); !slices.Equal(got, wantViews) {
		t.Errorf("view tabs = %q, want %q", got, wantViews)
	}
	if len(view.Language) != 2 || view.Language[0].Text != "EN" || view.Language[0].Pressed != "true" ||
		view.Language[1].Text != "中文" || view.Language[1].Pressed != "false" || view.LanguageLabel != "Language" {
		t.Errorf("language switch = %+v %q", view.Language, view.LanguageLabel)
	}
	if view.StatusRole != "status" || view.StatusLive != "polite" {
		t.Errorf("status role %q live %q, want status/polite", view.StatusRole, view.StatusLive)
	}
	if view.Reload != "Reload" || view.Skip != "Skip to content" || view.Title != "Replay · example/app" || view.Lang != "en" {
		t.Errorf("reload %q skip %q title %q lang %q", view.Reload, view.Skip, view.Title, view.Lang)
	}
	if view.Range != "Time range" || view.Transport != "Playback" {
		t.Errorf("bar labels = %q, %q", view.Range, view.Transport)
	}
	if view.DropsHidden || view.Drops != "Telemetry not kept: 3 records on 1 day" || view.DropsTitle != "2026-12-17 3 (malformed)" {
		t.Errorf("drops note = %q (%q) hidden %v", view.Drops, view.DropsTitle, view.DropsHidden)
	}

	ranged := openWideReplayPage(t, "/replay/?project=example%2Fapp&from=2026-12-17T02%3A00%3A00Z&to=2026-12-17T10%3A00%3A00Z")
	many := replayOnePage(t)
	many["drops"] = []any{
		map[string]any{"day": "2026-12-17", "reason": "not-kept", "count": 4130},
		map[string]any{"day": "2026-12-16", "reason": "not-kept", "count": 1240},
	}
	replayAnswerOne(t, ranged, many)
	rangedView := replayHeader(t, ranged)
	if got := rangedView.Projects[1].Href; got != "/replay/?project=example%2Flib&from=2026-12-17T02%3A00%3A00Z&to=2026-12-17T10%3A00%3A00Z" {
		t.Errorf("project link with a range = %q, want the range kept", got)
	}
	if rangedView.Drops != "Telemetry not kept: 5,370 records over 2 days" || rangedView.DropsTitle != "2026-12-17 4,130 (not-kept) · 2026-12-16 1,240 (not-kept)" {
		t.Errorf("drops note with large counts = %q (%q), want the counts with separators", rangedView.Drops, rangedView.DropsTitle)
	}
	one := replayOnePage(t)
	one["drops"] = []any{map[string]any{"day": "2026-12-17", "reason": "not-kept", "count": 1}}
	ranged.click(t, "#reload")
	replayAnswerOne(t, ranged, one)
	if got := replayHeader(t, ranged).Drops; got != "Telemetry not kept: 1 record on 1 day" {
		t.Errorf("drops note of one record = %q, want the singular forms", got)
	}
	p.assertClean(t)
	ranged.assertClean(t)
}

// TestReplayAppProjectSwitchForms checks that one registered project is a
// label unless the address names an unregistered one, that more than four
// become a select with a choice prompt while the stage still lists them all,
// that links become a select at 760px
// and below or when they do not fit in the header, as on the main page, and
// that a project chosen from the keyboard keeps the focus on the switch.
func TestReplayAppProjectSwitchForms(t *testing.T) {
	t.Parallel()
	t.Run("one project", func(t *testing.T) {
		t.Parallel()
		p := openReplayPage(t, "/replay/?project=example%2Fapp")
		doc := replayOnePage(t)
		doc["projects"] = []any{"example/app"}
		replayAnswerOne(t, p, doc)
		view := replayHeader(t, p)
		if len(view.Projects) != 1 || view.Projects[0].Tag != "span" || view.Projects[0].Text != "example/app" || view.Projects[0].Title != "example/app" {
			t.Errorf("single project = %+v, want a label", view.Projects)
		}
		p.assertClean(t)
	})
	t.Run("one project, another in the address", func(t *testing.T) {
		t.Parallel()
		p := openWideReplayPage(t, "/replay/?project=example%2Fmissing")
		p.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusNotFound, map[string]any{
			"type": "urn:devflow:unknown-project", "detail": "project example/missing is not registered", "projects": []any{"example/app"},
		})
		p.waitState(t, "unknown-project")
		view := replayHeader(t, p)
		if len(view.Projects) != 1 || view.Projects[0].Tag != "a" || view.Projects[0].Href != "/replay/?project=example%2Fapp" || view.Projects[0].Current != "" {
			t.Errorf("project switch with an unregistered project = %+v, want a link to example/app that is not current", view.Projects)
		}
		p.assertClean(t)
	})
	t.Run("links that do not fit", func(t *testing.T) {
		t.Parallel()
		p := openReplayPage(t, "/replay/?project=example%2Fapp")
		playerViewport(t, p, 700, 900)
		replayAnswerOne(t, p, replayOnePage(t))
		if view := replayHeader(t, p); len(view.Projects) != 0 || view.Selected != "example/app" {
			t.Errorf("project switch at 700px = links %+v select %q, want a select on example/app", view.Projects, view.Selected)
		}
		playerViewport(t, p, 1440, 900)
		p.waitFor(t, "project links at 1440px", `document.querySelectorAll("#projects > a").length === 2`)
		long := replayOnePage(t)
		long["projects"] = []any{"example/app", "example/very-long-repository-name-one", "example/very-long-repository-name-two", "example/very-long-repository-name-three"}
		p.click(t, "#reload")
		replayAnswerOne(t, p, long)
		if view := replayHeader(t, p); len(view.Projects) != 0 || view.Selected != "example/app" {
			t.Errorf("four long project names at 1440px = links %+v select %q, want a select on example/app", view.Projects, view.Selected)
		}
		p.assertClean(t)
	})
	t.Run("many projects", func(t *testing.T) {
		t.Parallel()
		p := openReplayPage(t, "/replay/")
		req := p.api.Expect(t, "/api/v1/replay")
		req.JSON(t, http.StatusBadRequest, map[string]any{
			"type": "urn:devflow:invalid-argument", "detail": "project is required",
			"projects": []any{"a/one", "a/two", "a/three", "a/four", "a/five"},
		})
		p.waitState(t, "no-project")
		view := replayHeader(t, p)
		want := []string{"=Choose a project", "a/one=a/one", "a/two=a/two", "a/three=a/three", "a/four=a/four", "a/five=a/five"}
		if !slices.Equal(view.Options, want) || view.Selected != "" {
			t.Errorf("project select = %q (%q), want %q", view.Options, view.Selected, want)
		}
		var choose []string
		for _, link := range view.Choose {
			choose = append(choose, link.Text)
		}
		if wantChoose := []string{"a/one", "a/two", "a/three", "a/four", "a/five"}; !slices.Equal(choose, wantChoose) {
			t.Errorf("choice links with a select = %q, want all %q", choose, wantChoose)
		}
		// The select keeps the focus while an option is chosen, as when it is
		// chosen with the arrow keys.
		if !replayEval[bool](t, p.ctx, `(() => {
			const select = document.querySelector("#projects select");
			select.focus();
			select.value = "a/three";
			select.dispatchEvent(new Event("change", { bubbles: true }));
			return true;
		})()`) {
			t.Fatal("cannot choose a project")
		}
		next := p.api.Expect(t, "/api/v1/replay")
		if next.RawQuery != "project=a%2Fthree" {
			t.Errorf("query after choosing = %q, want project=a%%2Fthree", next.RawQuery)
		}
		if got := p.location(t); got != "/replay/?project=a%2Fthree" {
			t.Errorf("address after choosing = %q", got)
		}
		doc := replayOnePage(t)
		doc["projects"] = []any{"a/one", "a/two", "a/three", "a/four", "a/five"}
		next.JSON(t, http.StatusOK, doc)
		p.waitState(t, "ok")
		if focused := replayEval[string](t, p.ctx, `document.activeElement.getAttribute("data-focus-key") || document.activeElement.tagName`); focused != "project-select" {
			t.Errorf("focus after choosing a project from the keyboard = %q, want the project select", focused)
		}
		p.assertClean(t)
	})
}

// TestReplayAppFailureStates checks what the page shows when no project is
// chosen, the project is unknown, the service fails on the first or a
// continuation page or cannot be reached: the message in the status and,
// unless no project is chosen, in the stage, which is the service's own
// explanation when it gave one; the panel choosing among all registered
// projects when none is chosen or the project is unknown; no regions, and no
// playback. No registered project and a refused range are checked against the
// real service in the L2 tests.
func TestReplayAppFailureStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		location string
		// first, when set, answers the first page before the failing request.
		first  map[string]any
		status int
		body   map[string]any
		abort  bool
		state  string
		text   string
		// noNotice is set when the stage shows the project choice without the
		// warning notice.
		noNotice    bool
		choose      []string
		chooseTitle string
	}{
		{name: "no project", location: "/replay/", status: http.StatusBadRequest, body: map[string]any{
			"type": "urn:devflow:invalid-argument", "detail": "project is required", "projects": []any{"example/app", "example/lib"},
		}, state: "no-project", text: "Choose a project", noNotice: true, choose: []string{"example/app /replay/?project=example%2Fapp", "example/lib /replay/?project=example%2Flib"}, chooseTitle: "Choose a project to replay"},
		{name: "unknown project", location: "/replay/?project=example%2Fmissing", status: http.StatusNotFound, body: map[string]any{
			"type": "urn:devflow:unknown-project", "detail": "project example/missing is not registered", "projects": []any{"example/app"},
		}, state: "unknown-project", text: "Project example/missing is not registered.", choose: []string{"example/app /replay/?project=example%2Fapp"}, chooseTitle: "Choose a registered project"},
		{name: "internal error", location: "/replay/?project=example%2Fapp", status: http.StatusInternalServerError, body: map[string]any{
			"type": "urn:devflow:internal", "detail": "Internal service error; the ledger was not changed",
		}, state: "error", text: "Internal service error; the ledger was not changed"},
		{name: "continuation error", location: "/replay/?project=example%2Fapp", first: replayTestdata(t, "state-first"), status: http.StatusServiceUnavailable, body: map[string]any{
			"type": "urn:devflow:internal", "detail": "database is locked",
		}, state: "error", text: "database is locked"},
		{name: "unreachable", location: "/replay/?project=example%2Fapp", abort: true, state: "error", text: "Cannot reach the service"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := openReplayPage(t, tc.location)
			if tc.first != nil {
				p.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusOK, tc.first)
			}
			req := p.api.Expect(t, "/api/v1/replay")
			if tc.abort {
				p.api.Abort(t, req)
			} else {
				req.JSON(t, tc.status, tc.body)
			}
			p.waitState(t, tc.state)
			view := replayHeader(t, p)
			if view.StatusText != tc.text || view.NoticeHidden != tc.noNotice || (!tc.noNotice && view.Notice != tc.text) {
				t.Errorf("status %q notice %q (hidden %v), want %q (notice hidden %v)", view.StatusText, view.Notice, view.NoticeHidden, tc.text, tc.noNotice)
			}
			if !view.StageHidden || !view.LogHidden || !view.DropsHidden {
				t.Errorf("regions shown in %s: stage hidden %v log hidden %v", tc.state, view.StageHidden, view.LogHidden)
			}
			var choose []string
			for _, link := range view.Choose {
				choose = append(choose, link.Text+" "+link.Href)
			}
			if !slices.Equal(choose, tc.choose) || view.ChooseHidden != (len(tc.choose) == 0) || view.ChooseTitle != tc.chooseTitle {
				t.Errorf("project choice %q links %q hidden %v, want %q links %q", view.ChooseTitle, choose, view.ChooseHidden, tc.chooseTitle, tc.choose)
			}
			p.key(t, " ")
			p.advance(t, 5*time.Second)
			if view := replayHeader(t, p); view.Time != "" || view.Playing != "false" {
				t.Errorf("playhead without a replay = %q playing %q, want none", view.Time, view.Playing)
			}
			p.api.Quiet(t)
			p.assertClean(t)
		})
	}
}

// TestReplayAppSelectsTheOnlyProject checks that without a project in the
// address and one project registered the page selects it, rewriting the
// address in place.
func TestReplayAppSelectsTheOnlyProject(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/")
	before := replayEval[int](t, p.ctx, `history.length`)
	req := p.api.Expect(t, "/api/v1/replay")
	req.JSON(t, http.StatusBadRequest, map[string]any{
		"type": "urn:devflow:invalid-argument", "detail": "project is required", "projects": []any{"only/app"},
	})
	next := p.api.Expect(t, "/api/v1/replay")
	if next.RawQuery != "project=only%2Fapp" {
		t.Errorf("second query = %q, want the only project", next.RawQuery)
	}
	doc := replayOnePage(t)
	doc["projects"] = []any{"only/app"}
	next.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")
	if got := p.location(t); got != "/replay/?project=only%2Fapp" {
		t.Errorf("address = %q, want the only project", got)
	}
	if after := replayEval[int](t, p.ctx, `history.length`); after != before {
		t.Errorf("history length %d -> %d, want the address replaced", before, after)
	}
	p.assertClean(t)
}

// TestReplayAppCanonicalProject checks that a project named in another case is
// read and then written to the address as registered.
func TestReplayAppCanonicalProject(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/?project=Example%2FAPP")
	doc := replayOnePage(t)
	replayAnswerOne(t, p, doc)
	if got := p.location(t); got != "/replay/?project=example%2Fapp" {
		t.Errorf("address = %q, want the registered name", got)
	}
	view := replayHeader(t, p)
	if view.Projects[0].Current != "page" || view.Title != "Replay · example/app" {
		t.Errorf("current project link %+v title %q", view.Projects[0], view.Title)
	}
	p.assertClean(t)
}

// TestReplayAppAddressAndBack checks that choosing a project writes a new
// address entry and reads the replay, and that going back restores and reads
// the previous address.
func TestReplayAppAddressAndBack(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/")
	req := p.api.Expect(t, "/api/v1/replay")
	req.JSON(t, http.StatusBadRequest, map[string]any{
		"type": "urn:devflow:invalid-argument", "detail": "project is required", "projects": []any{"example/app", "example/lib"},
	})
	p.waitState(t, "no-project")
	p.click(t, `#choose a[href="/replay/?project=example%2Flib"]`)
	next := p.api.Expect(t, "/api/v1/replay")
	if next.RawQuery != "project=example%2Flib" {
		t.Errorf("query after choosing = %q", next.RawQuery)
	}
	if got := p.location(t); got != "/replay/?project=example%2Flib" {
		t.Errorf("address after choosing = %q", got)
	}
	doc := replayOnePage(t)
	next.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")

	replayEval[bool](t, p.ctx, `(document.querySelector('#projects a[href="/replay/?project=example%2Fapp"]').focus(), true)`)
	p.key(t, kb.Enter)
	third := p.api.Expect(t, "/api/v1/replay")
	if third.RawQuery != "project=example%2Fapp" {
		t.Errorf("query after switching = %q", third.RawQuery)
	}
	third.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")
	if focused := replayEval[string](t, p.ctx, `document.activeElement.getAttribute("data-focus-key") || document.activeElement.tagName`); focused != "project:example/app" {
		t.Errorf("focus after switching from the keyboard = %q, want the example/app link", focused)
	}

	replayEval[bool](t, p.ctx, `(history.back(), true)`)
	back := p.api.Expect(t, "/api/v1/replay")
	if back.RawQuery != "project=example%2Flib" {
		t.Errorf("query after going back = %q, want example/lib", back.RawQuery)
	}
	back.JSON(t, http.StatusOK, doc)
	p.waitState(t, "ok")
	if got := p.location(t); got != "/replay/?project=example%2Flib" {
		t.Errorf("address after going back = %q", got)
	}
	if view := replayHeader(t, p); view.Projects[1].Current != "page" {
		t.Errorf("current project after going back = %+v", view.Projects)
	}
	replayEval[bool](t, p.ctx, `(history.back(), true)`)
	first := p.api.Expect(t, "/api/v1/replay")
	if first.RawQuery != "" {
		t.Errorf("query after going back twice = %q, want none", first.RawQuery)
	}
	first.JSON(t, http.StatusBadRequest, map[string]any{
		"type": "urn:devflow:invalid-argument", "detail": "project is required", "projects": []any{"example/app", "example/lib"},
	})
	p.waitState(t, "no-project")
	p.assertClean(t)
}

// TestReplayAppPlayback checks the playback clock: Space on the page plays
// and pauses, playing moves the playhead by the speed's minutes per second,
// stops at the end of the range and starts again from the beginning.
func TestReplayAppPlayback(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	p.key(t, " ")
	if view := replayHeader(t, p); view.Playing != "true" {
		t.Fatalf("playing after Space = %q", view.Playing)
	}
	p.advance(t, 10*time.Second)
	if view := replayHeader(t, p); view.Time != "2026-12-17T02:30:00.000Z" {
		t.Errorf("playhead after 10 s at 3 minutes per second = %q, want 02:30", view.Time)
	}
	p.key(t, " ")
	p.advance(t, 10*time.Second)
	if view := replayHeader(t, p); view.Playing != "false" || view.Time != "2026-12-17T02:30:00.000Z" {
		t.Errorf("after pausing: %q playing %q, want 02:30 paused", view.Time, view.Playing)
	}
	p.click(t, "#transport .segmented .seg:last-child")
	p.key(t, " ")
	p.advance(t, 10*time.Second)
	if view := replayHeader(t, p); view.Playing != "false" || view.Time != "2026-12-17T10:00:00.000Z" {
		t.Errorf("after the end: %q playing %q, want the end and paused", view.Time, view.Playing)
	}
	p.key(t, " ")
	if view := replayHeader(t, p); view.Playing != "true" || view.Time != replayFromISO {
		t.Errorf("playing again from the end: %q playing %q, want the start", view.Time, view.Playing)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayAppNoReadsWhileIdle checks that the page reads nothing more in
// the 30 seconds after a read completed: the replay page does not poll.
func TestReplayAppNoReadsWhileIdle(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	before := len(p.watch(t).Fetches)
	p.advance(t, 30*time.Second)
	if after := len(p.watch(t).Fetches); after != before {
		t.Errorf("fetches in the 30 s after the read = %d, want none", after-before)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// replayRelativeTimes lists the texts, tooltips, accessible names and value
// texts on the page that state a time relative to now.
const replayRelativeTimes = `(() => {
  const pattern = /\b\d+\s?(s|m|h|d|mins?|minutes?|hours?|days?|weeks?|months?)\s+ago\b|\bjust now\b|\bin \d+\s?(s|m|h|d)\b|\d+\s*(秒|分钟|小时|天|周|个月)前|刚刚/;
  const texts = [document.body.innerText];
  for (const name of ["title", "aria-label", "aria-valuetext"]) {
    for (const node of document.querySelectorAll("[" + name + "]")) texts.push(node.getAttribute(name));
  }
  return texts.filter((text) => text && pattern.test(text)).map((text) => text.match(pattern)[0]);
})()`

// TestReplayAppNoRelativeTimes checks that neither language shows a relative
// time, with the whole log listed and in the stale state, where the main page
// writes how old its content is.
func TestReplayAppNoRelativeTimes(t *testing.T) {
	t.Parallel()
	p := openPlayer(t, replaySampleDoc())
	replayEval[bool](t, p.ctx, `(document.querySelector('#timeline [role="slider"]').focus(), true)`)
	p.key(t, kb.End)
	p.click(t, "#reload")
	p.api.Abort(t, p.api.Expect(t, "/api/v1/replay"))
	p.waitState(t, "stale")
	p.api.Resume()
	if entries := replayEval[int](t, p.ctx, `document.querySelectorAll("#log .rp-entry").length`); entries == 0 {
		t.Fatal("the log lists no entries")
	}
	if hits := replayEval[[]string](t, p.ctx, replayRelativeTimes); len(hits) != 0 {
		t.Errorf("relative times in English = %q, want none", hits)
	}
	p.click(t, `#language button[lang="zh-CN"]`)
	if hits := replayEval[[]string](t, p.ctx, replayRelativeTimes); len(hits) != 0 {
		t.Errorf("relative times in Chinese = %q, want none", hits)
	}
	p.click(t, `#language button[lang="en"]`)
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayAppLanguageSwitch checks that switching to Chinese translates
// the page's own text, keeps ledger names, stores the choice and sends no
// request, that a stored choice applies when the page opens, and that the
// project choice shown without a project follows the switch.
func TestReplayAppLanguageSwitch(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	p.click(t, `#language button[lang="zh-CN"]`)
	view := replayHeader(t, p)
	if view.Lang != "zh-CN" {
		t.Errorf("lang after switching = %q, want zh-CN", view.Lang)
	}
	wantViews := []string{
		"当前 /?project=example%2Fapp ",
		"工作 /?project=example%2Fapp&view=work ",
		"审计 /?project=example%2Fapp&view=audit ",
		"统计 /?project=example%2Fapp&view=stats ",
		"回放 /replay/?project=example%2Fapp page",
	}
	if got := replayViewTexts(view); !slices.Equal(got, wantViews) {
		t.Errorf("view tabs = %q, want %q", got, wantViews)
	}
	if view.StatusText != "已读取" || view.StatusDetail != "7 条经过" || view.Reload != "重新读取" || view.Skip != "跳到主内容" ||
		view.Title != "回放 · example/app" || view.LanguageLabel != "语言" || view.Range != "时间段" || view.Transport != "播放" {
		t.Errorf("Chinese header = %+v", view)
	}
	if view.Language[0].Pressed != "false" || view.Language[1].Pressed != "true" {
		t.Errorf("language buttons = %+v", view.Language)
	}
	if view.Projects[0].Text != "example/app" {
		t.Errorf("project name = %q, want it as registered", view.Projects[0].Text)
	}
	if view.Drops != "没有保存的遥测：1 天共 3 条" {
		t.Errorf("drops note = %q", view.Drops)
	}
	if stored := replayEval[string](t, p.ctx, `localStorage.getItem("devflow.dashboard.locale") || ""`); stored != "zh" {
		t.Errorf("stored language = %q, want zh", stored)
	}
	p.click(t, `#language button[lang="en"]`)
	if view := replayHeader(t, p); view.Lang != "en" || view.StatusText != "Loaded" {
		t.Errorf("back in English: lang %q status %q", view.Lang, view.StatusText)
	}
	p.api.Quiet(t)
	p.assertClean(t)

	stored := openReplayPage(t, "/replay/?project=example%2Fapp", withReplayLocale("zh"))
	replayAnswerOne(t, stored, replayOnePage(t))
	if view := replayHeader(t, stored); view.Lang != "zh-CN" || view.StatusText != "已读取" || view.Title != "回放 · example/app" {
		t.Errorf("stored Chinese: lang %q status %q title %q", view.Lang, view.StatusText, view.Title)
	}
	stored.assertClean(t)

	choice := openWideReplayPage(t, "/replay/")
	choice.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusBadRequest, map[string]any{
		"type": "urn:devflow:invalid-argument", "detail": "project is required", "projects": []any{"example/app", "example/lib"},
	})
	choice.waitState(t, "no-project")
	choice.click(t, `#language button[lang="zh-CN"]`)
	if view := replayHeader(t, choice); view.ChooseTitle != "选择要回放的项目" || len(view.Choose) != 2 || view.Choose[0].Text != "example/app" {
		t.Errorf("project choice in Chinese: title %q links %+v, want the title translated and the names as registered", view.ChooseTitle, view.Choose)
	}
	if missing := replayEval[[]string](t, choice.ctx, `import("/shared/i18n.js").then((mod) => Array.from(mod.missingKeys()))`); len(missing) != 0 {
		t.Errorf("project choice in Chinese: untranslated messages %q", missing)
	}
	choice.api.Quiet(t)
	choice.assertClean(t)
}

// TestReplayAppReload checks that Reload reads the same address again while
// the replay stays on screen and keeps the playhead, and that a failed reload
// of the same project and range keeps the previous replay on screen marked
// stale with the reason, as the main page keeps its content.
func TestReplayAppReload(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	p.key(t, " ")
	p.advance(t, 10*time.Second)
	p.key(t, " ")
	p.click(t, "#reload")
	req := p.api.Expect(t, "/api/v1/replay")
	if req.RawQuery != "project=example%2Fapp" {
		t.Errorf("reload query = %q", req.RawQuery)
	}
	view := replayHeader(t, p)
	if view.Status != "loading" || view.StageHidden {
		t.Errorf("while reloading: status %q stage hidden %v, want loading over the replay", view.Status, view.StageHidden)
	}
	req.JSON(t, http.StatusOK, replayOnePage(t))
	p.waitState(t, "ok")
	view = replayHeader(t, p)
	if view.Time != "2026-12-17T02:30:00.000Z" {
		t.Errorf("playhead after reload = %q, want 02:30", view.Time)
	}
	entries := replayEval[int](t, p.ctx, `document.querySelectorAll("#log .rp-entry").length`)
	replayEval[bool](t, p.ctx, `(Date.now = () => Date.parse("2026-12-17T15:30:00Z"), true)`)
	p.click(t, "#reload")
	p.api.Abort(t, p.api.Expect(t, "/api/v1/replay"))
	p.waitState(t, "stale")
	p.api.Resume()
	view = replayHeader(t, p)
	if view.StageHidden || view.LogHidden || !view.NoticeHidden || view.Time != "2026-12-17T02:30:00.000Z" {
		t.Errorf("after a failed reload: stage hidden %v log hidden %v notice %q (hidden %v) time %q, want the replay kept",
			view.StageHidden, view.LogHidden, view.Notice, view.NoticeHidden, view.Time)
	}
	// The time of the read still shown is written out as a time element: the
	// time of day on the page, the full moment in its tooltip and datetime.
	if view.StatusText != "Cannot reach the service" || view.StatusDetail != "Stale data, content as of 10:00:00" || view.StatusTitle != "" {
		t.Errorf("status after a failed reload = %q %q (title %q), want the reason, the stale mark and the time of the content", view.StatusText, view.StatusDetail, view.StatusTitle)
	}
	if got := view.StatusTime; got.Text != "10:00:00" || got.Datetime != "2026-12-17T10:00:00.000Z" || got.Title != "2026-12-17 10:00:00 UTC+00:00" {
		t.Errorf("time of the content = %+v, want 10:00:00 with the full moment in datetime and title", got)
	}
	if kept := replayEval[int](t, p.ctx, `document.querySelectorAll("#log .rp-entry").length`); kept != entries || kept == 0 {
		t.Errorf("log entries after a failed reload = %d, want the %d shown before", kept, entries)
	}
	p.key(t, " ")
	p.advance(t, 2*time.Second)
	p.key(t, " ")
	if moved := replayHeader(t, p).Time; moved == "2026-12-17T02:30:00.000Z" {
		t.Errorf("the kept replay does not play: playhead stays at %q", moved)
	}
	// A read failing on a later day writes the date before the time.
	replayEval[bool](t, p.ctx, `(Date.now = () => Date.parse("2026-12-18T09:00:00Z"), true)`)
	p.click(t, "#reload")
	p.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusNotFound, map[string]any{
		"type": "urn:devflow:unknown-project", "detail": "project example/app is not registered", "projects": []any{"example/lib"},
	})
	p.waitFor(t, "the second failure", `document.getElementById("status-text").textContent === "Project example/app is not registered."`)
	if view := replayHeader(t, p); view.Status != "stale" || view.StageHidden || view.StatusDetail != "Stale data, content as of Dec 17 10:00:00" ||
		view.StatusTime.Text != "Dec 17 10:00:00" || view.StatusTime.Title != "2026-12-17 10:00:00 UTC+00:00" {
		t.Errorf("after a refused reload: status %q detail %q time %+v stage hidden %v, want the replay kept as stale", view.Status, view.StatusDetail, view.StatusTime, view.StageHidden)
	}
	p.click(t, "#reload")
	p.api.Expect(t, "/api/v1/replay").JSON(t, http.StatusOK, replayOnePage(t))
	p.waitState(t, "ok")
	if view := replayHeader(t, p); view.StatusText != "Loaded" || view.StatusDetail != "7 entries" {
		t.Errorf("after a reload that works again: %q %q", view.StatusText, view.StatusDetail)
	}
	p.api.Quiet(t)
	p.assertClean(t)
}

// TestReplayAppApplyUnchanged checks that Apply with the start and end the
// fields show reads the same project and range again: the address and the
// browser history stay as they are, and a failed read keeps the replay on
// screen marked stale, whether the address names no range or names one in
// another form than the page writes.
func TestReplayAppApplyUnchanged(t *testing.T) {
	t.Parallel()
	const ranged = "project=example%2Fapp&from=2026-12-17T02%3A00%3A00Z&to=2026-12-17T10%3A00%3A00Z"
	for _, tc := range []struct {
		name, location, query string
	}{
		{"default range", "/replay/?project=example%2Fapp", "project=example%2Fapp"},
		{"range in the address", "/replay/?" + ranged, ranged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := openReplayPage(t, tc.location)
			replayAnswerOne(t, p, replayOnePage(t))
			replayEval[bool](t, p.ctx, `(Date.now = () => Date.parse("2026-12-17T15:30:00Z"), true)`)
			before := replayEval[int](t, p.ctx, `history.length`)
			p.click(t, "#range button.tool")
			req := p.api.Expect(t, "/api/v1/replay")
			if req.RawQuery != tc.query {
				t.Errorf("query of Apply without a change = %q, want %q", req.RawQuery, tc.query)
			}
			p.api.Abort(t, req)
			p.waitState(t, "stale")
			p.api.Resume()
			view := replayHeader(t, p)
			if view.StageHidden || view.LogHidden || !view.NoticeHidden || view.StatusDetail != "Stale data, content as of 10:00:00" {
				t.Errorf("after a failed Apply without a change: stage hidden %v log hidden %v notice %q detail %q, want the replay kept as stale",
					view.StageHidden, view.LogHidden, view.Notice, view.StatusDetail)
			}
			if got := p.location(t); got != tc.location {
				t.Errorf("address after Apply without a change = %q, want %q", got, tc.location)
			}
			if after := replayEval[int](t, p.ctx, `history.length`); after != before {
				t.Errorf("history length %d -> %d, want no new entry", before, after)
			}
			p.api.Quiet(t)
			p.assertClean(t)
		})
	}
}

// TestReplayAppFailedReadAfterChange checks that a read failing after the
// project changed shows the failure in place of the replay, never the replay
// of the other query, and that playback does not start while it is read.
func TestReplayAppFailedReadAfterChange(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/?project=example%2Fapp")
	doc := replayOnePage(t)
	doc["projects"] = []any{"example/app", "example/lib"}
	replayAnswerOne(t, p, doc)
	p.click(t, `#projects a[href="/replay/?project=example%2Flib"]`)
	req := p.api.Expect(t, "/api/v1/replay")
	p.click(t, "#rp-play")
	if view := replayHeader(t, p); view.Playing != "false" {
		t.Errorf("playing while another project is read = %q, want false", view.Playing)
	}
	req.JSON(t, http.StatusInternalServerError, map[string]any{
		"type": "urn:devflow:internal", "detail": "Internal service error; the ledger was not changed",
	})
	p.waitState(t, "error")
	p.advance(t, time.Second)
	view := replayHeader(t, p)
	if !view.StageHidden || !view.LogHidden || view.NoticeHidden || view.Notice != "Internal service error; the ledger was not changed" || view.Time != "" ||
		view.StatusDetail != "" || view.Playing != "false" {
		t.Errorf("after a failed read of another project: stage hidden %v log hidden %v notice %q (hidden %v) time %q detail %q playing %q",
			view.StageHidden, view.LogHidden, view.Notice, view.NoticeHidden, view.Time, view.StatusDetail, view.Playing)
	}
	if entries := replayEval[int](t, p.ctx, `document.querySelectorAll("#log .rp-entry, #timeline .rp-row").length`); entries != 0 {
		t.Errorf("%d rows of the earlier replay left on the page", entries)
	}
	p.assertClean(t)
}

// TestReplayAppIgnoresSupersededReads checks that a read the page has moved
// on from shows nothing, neither its own end nor a late reply, over the
// replay it moved on to.
func TestReplayAppIgnoresSupersededReads(t *testing.T) {
	t.Parallel()
	p := openWideReplayPage(t, "/replay/?project=example%2Fapp")
	replayAnswerOne(t, p, replayOnePage(t))
	replayEval[bool](t, p.ctx, `(() => {
		const status = document.getElementById("status");
		window.__states = [];
		new MutationObserver(() => window.__states.push(status.dataset.state)).observe(status, { attributes: true, attributeFilter: ["data-state"] });
		return true;
	})()`)
	p.click(t, `#projects a[href="/replay/?project=example%2Flib"]`)
	slow := p.api.Expect(t, "/api/v1/replay")
	p.click(t, `#projects a[href="/replay/?project=example%2Fapp"]`)
	fast := p.api.Expect(t, "/api/v1/replay")
	if slow.RawQuery != "project=example%2Flib" || fast.RawQuery != "project=example%2Fapp" {
		t.Fatalf("queries = %q then %q", slow.RawQuery, fast.RawQuery)
	}
	fast.JSON(t, http.StatusOK, replayOnePage(t))
	p.waitState(t, "ok")
	slow.JSON(t, http.StatusNotFound, map[string]any{
		"type": "urn:devflow:unknown-project", "detail": "gone", "projects": []any{"example/app"},
	})
	p.advance(t, time.Second)
	view := replayHeader(t, p)
	if view.Status != "ok" || view.Title != "Replay · example/app" || p.location(t) != "/replay/?project=example%2Fapp" {
		t.Errorf("after a superseded reply: status %q title %q address %q", view.Status, view.Title, p.location(t))
	}
	if states := replayEval[[]string](t, p.ctx, `window.__states`); !slices.Equal(states, []string{"loading", "ok"}) {
		t.Errorf("status states = %q, want loading then ok", states)
	}
	p.assertClean(t)
}

// TestReplayAppEmptyReplay checks that a range with nothing in it is a loaded
// replay: no entries, both regions shown, and a playhead that plays.
func TestReplayAppEmptyReplay(t *testing.T) {
	t.Parallel()
	p := openReplayPage(t, "/replay/?project=example%2Fapp")
	doc := replayOnePage(t)
	for _, key := range []string{"items", "initial", "events", "waits", "pendings", "decisions", "anomalies", "gaps", "sessions", "drops"} {
		doc[key] = []any{}
	}
	replayAnswerOne(t, p, doc)
	view := replayHeader(t, p)
	if view.StatusText != "Loaded" || view.StatusDetail != "0 entries" || view.StageHidden || view.LogHidden || !view.NoticeHidden || !view.DropsHidden {
		t.Errorf("empty replay: %+v", view)
	}
	p.key(t, " ")
	p.advance(t, 2*time.Second)
	if view := replayHeader(t, p); view.Time != "2026-12-17T02:06:00.000Z" || view.Playing != "true" {
		t.Errorf("playhead in an empty replay = %q playing %q, want 02:06 and playing", view.Time, view.Playing)
	}
	p.assertClean(t)
}
