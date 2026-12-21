package dashboard

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func homepageEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	evalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var value T
	err := browser.Retry(evalCtx, func(ctx context.Context) error {
		got, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
		if err != nil {
			return err
		}
		value = got
		return nil
	})
	if err != nil {
		t.Fatalf("failed to evaluate %s: %v", expr, err)
	}
	return value
}

func homepageJSString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func setHomepageBrowserTimezone(t *testing.T, ctx context.Context, timezone string) {
	t.Helper()
	action := chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
	if _, err := chromedp.Run(ctx, action); err != nil {
		t.Fatalf("set browser timezone %s: %v", timezone, err)
	}
}

func openHomepageShellPageInTimezone(t *testing.T, timezone string) context.Context {
	t.Helper()
	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	ctx := browser.New(t, browser.WithManualTimers())
	if _, err := chromedp.Run(ctx, installPersistentConsoleErrorCapture()); err != nil {
		t.Fatalf("failed to install console error capture: %v", err)
	}
	setHomepageBrowserTimezone(t, ctx, timezone)
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+"/")); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	return ctx
}

// TestHomepageShellStructure checks the overview strip, the eight homepage
// sections, their headings and bodies, the collapsible heading structure, the
// header elements, the favicon link and the no-inline rules.
func TestHomepageShellStructure(t *testing.T) {
	t.Parallel()
	index := readIndex(t)
	root := parseHTMLDocument(t, index)

	seenIDs := map[string]int{}
	for _, node := range root.findAll(func(node *htmlNode) bool {
		_, ok := node.attr("id")
		return ok
	}) {
		id, _ := node.attr("id")
		seenIDs[id]++
	}
	for id, count := range seenIDs {
		if count != 1 {
			t.Errorf("element id %q is used %d times, want 1", id, count)
		}
	}

	bodies := root.findTag("body")
	if len(bodies) != 1 {
		t.Fatalf("found %d body elements, want 1", len(bodies))
	}
	if len(bodies[0].children) == 0 {
		t.Fatal("body has no skip link")
	}
	skipLink := bodies[0].children[0]
	if skipLink.tag != "a" || !skipLink.hasClass("skip-link") {
		class, _ := skipLink.attr("class")
		t.Errorf("body first element = <%s class=%q>, want skip link anchor", skipLink.tag, class)
	}
	requireAttr(t, ".skip-link", skipLink, "href", "#content")
	requireAttr(t, ".skip-link", skipLink, "data-focus-key", "skip-link")
	requireText(t, ".skip-link", skipLink, "Skip to content")

	mains := root.findTag("main")
	if len(mains) != 1 {
		t.Fatalf("found %d main elements, want 1", len(mains))
	}
	requireAttr(t, "main", mains[0], "id", "content")
	requireAttr(t, "main", mains[0], "tabindex", "-1")
	if len(mains[0].children) == 0 {
		t.Fatal("main has no children")
	}
	overview := mains[0].children[0]
	classAttr, _ := overview.attr("class")
	if overview.tag != "nav" || !overview.hasClass("overview") {
		t.Errorf("first main child = <%s class=%q>, want nav.overview", overview.tag, classAttr)
	}
	requireAttr(t, "#overview", overview, "id", "overview")
	requireAttr(t, "#overview", overview, "aria-label", "Supervisor overview")
	if _, hidden := overview.attr("hidden"); !hidden {
		t.Error("#overview should carry hidden initially")
	}
	items := requireUniqueAttrElement(t, overview, "#overview items", "div", "class", "overview-items")
	if _, ok := items.attr("data-overview-items"); !ok || len(items.children) != 0 {
		t.Error("#overview items container should be empty with data-overview-items")
	}

	var sections []*htmlNode
	for _, child := range mains[0].children {
		if child.tag == "section" {
			sections = append(sections, child)
		}
	}
	if len(sections) > 0 && sections[0] == overview {
		t.Error("#overview must not be a section")
	}
	want := []struct {
		id      string
		heading string
	}{
		{"needs", "Needs you"},
		{"anomalies", "Agent anomalies"},
		{"tasks", "Tasks"},
		{"units", "Units"},
		{"trains", "Trains"},
		{"sessions", "Sessions"},
		{"decisions", "Decisions"},
		{"stats", "Statistics"},
	}
	if len(sections) != len(want) {
		t.Fatalf("found %d sections, want %d", len(sections), len(want))
	}
	collapsible := map[string]bool{"needs": true, "anomalies": true, "tasks": true, "decisions": true}
	headingIDs := map[string]bool{}
	for i, section := range sections {
		id, _ := section.attr("id")
		if id != want[i].id {
			t.Errorf("section %d id = %q, want %q", i, id, want[i].id)
		}
		labelledBy, ok := section.attr("aria-labelledby")
		if !ok || strings.TrimSpace(labelledBy) == "" {
			t.Errorf("section %q has no aria-labelledby", id)
			continue
		}
		if headingIDs[labelledBy] {
			t.Errorf("section %q aria-labelledby %q is shared", id, labelledBy)
		}
		headingIDs[labelledBy] = true
		var headings []*htmlNode
		var bodyNodes []*htmlNode
		for _, child := range section.children {
			if child.tag == "h2" {
				headings = append(headings, child)
			}
			if _, ok := child.attr("data-section-body"); ok {
				bodyNodes = append(bodyNodes, child)
			}
		}
		if len(headings) != 1 {
			t.Errorf("section %q has %d direct h2 headings, want 1", id, len(headings))
			continue
		}
		if got, _ := headings[0].attr("id"); got != labelledBy {
			t.Errorf("section %q aria-labelledby = %q, heading id = %q", id, labelledBy, got)
		}
		if len(bodyNodes) != 1 {
			t.Fatalf("section %q has %d direct [data-section-body] elements, want 1", id, len(bodyNodes))
		}
		heading := headings[0]
		body := bodyNodes[0]
		if collapsible[id] {
			if got := heading.fullText(); got != want[i].heading {
				t.Errorf("section %q heading = %q, want %q", id, got, want[i].heading)
			}
			if len(heading.children) != 1 || heading.children[0].tag != "button" {
				t.Fatalf("section %q h2 has %d element children, want one button", id, len(heading.children))
			}
			toggle := heading.children[0]
			if !toggle.hasClass("section-toggle") {
				class, _ := toggle.attr("class")
				t.Errorf("section %q heading button class = %q, want section-toggle", id, class)
			}
			requireAttr(t, "#"+id+" .section-toggle", toggle, "type", "button")
			requireAttr(t, "#"+id+" .section-toggle", toggle, "aria-expanded", "false")
			requireAttr(t, "#"+id+" .section-toggle", toggle, "data-focus-key", "section-toggle:"+id)
			controls, ok := toggle.attr("aria-controls")
			if !ok || controls != id+"-body" {
				t.Errorf("section %q toggle aria-controls = %q, want %q", id, controls, id+"-body")
			}
			if got, ok := body.attr("id"); !ok || got != controls {
				t.Errorf("section %q body id = %q, want %q", id, got, controls)
			}
			if _, ok := body.attr("hidden"); !ok {
				t.Errorf("section %q body should carry hidden", id)
			}
			var label, count *htmlNode
			var extras []*htmlNode
			for _, child := range toggle.children {
				switch {
				case child.tag == "span" && child.hasClass("section-toggle-label"):
					label = child
				case child.tag == "span" && child.hasClass("section-count"):
					count = child
				default:
					extras = append(extras, child)
				}
			}
			if len(extras) != 0 {
				t.Errorf("section %q toggle has %d unexpected element children", id, len(extras))
			}
			if label == nil {
				t.Errorf("section %q toggle has no .section-toggle-label", id)
			} else {
				requireText(t, "section "+id+" toggle label", label, want[i].heading)
			}
			if count == nil {
				t.Errorf("section %q toggle has no .section-count", id)
			} else {
				if _, ok := count.attr("data-section-count"); !ok {
					t.Errorf("section %q count has no data-section-count", id)
				}
				requireText(t, "section "+id+" initial count", count, "")
			}
			requireElementByID(t, root, id+"-body")
		} else {
			if got := heading.fullText(); got != want[i].heading {
				t.Errorf("section %q heading = %q, want %q", id, got, want[i].heading)
			}
			if len(heading.children) != 0 {
				t.Errorf("section %q h2 has %d element children, want none", id, len(heading.children))
			}
			if n := len(section.findAll(func(node *htmlNode) bool { return node.hasClass("section-toggle") })); n != 0 {
				t.Errorf("section %q has %d .section-toggle controls, want 0", id, n)
			}
			if n := len(section.findAll(func(node *htmlNode) bool { return node.hasClass("section-count") })); n != 0 {
				t.Errorf("section %q has %d .section-count nodes, want 0", id, n)
			}
			if _, hidden := body.attr("hidden"); hidden {
				t.Errorf("section %q body should stay visible", id)
			}
		}
	}

	header := requireElementByID(t, root, "replay-link")
	if header.tag != "a" {
		t.Errorf("#replay-link tag = %q, want a", header.tag)
	}
	requireAttr(t, "#replay-link", header, "href", "/replay/")
	requireAttr(t, "#replay-link", header, "data-focus-key", "replay-link")
	requireText(t, "#replay-link", header, "Replay")
	projects := requireElementByID(t, root, "projects")
	if projects.tag != "nav" {
		t.Errorf("#projects tag = %q, want nav", projects.tag)
	}
	if links := projects.findTag("a"); len(links) != 0 {
		t.Errorf("static #projects has %d links, want none before projects load", len(links))
	}
	status := requireElementByID(t, root, "status")
	requireAttr(t, "#status", status, "role", "status")
	statusTime := requireElementByID(t, root, "status-time")
	if statusTime.tag != "p" {
		t.Errorf("#status-time tag = %q, want p", statusTime.tag)
	}
	if matches := findElementsByAttr(status, "p", "id", "status-time"); len(matches) != 0 {
		t.Error("#status-time must be outside the #status live region")
	}
	statusLines := root.findAll(func(node *htmlNode) bool { return node.hasClass("status-line") })
	if len(statusLines) != 1 || len(statusLines[0].children) != 2 {
		t.Fatalf("status line = %+v, want one row with #status and #status-time", statusLines)
	}
	refreshGroups := root.findAll(func(node *htmlNode) bool { return node.hasClass("refresh-controls") })
	if len(refreshGroups) != 1 {
		t.Fatalf("found %d .refresh-controls groups, want 1", len(refreshGroups))
	}
	refreshGroup := refreshGroups[0]
	if refreshGroup.tag != "div" {
		t.Errorf(".refresh-controls tag = %q, want div", refreshGroup.tag)
	}
	requireAttr(t, ".refresh-controls", refreshGroup, "role", "group")
	requireAttr(t, ".refresh-controls", refreshGroup, "aria-label", "Refresh controls")
	refreshToggle := requireElementByID(t, root, "refresh-toggle")
	if refreshToggle.tag != "button" {
		t.Errorf("#refresh-toggle tag = %q, want button", refreshToggle.tag)
	}
	requireAttr(t, "#refresh-toggle", refreshToggle, "type", "button")
	requireAttr(t, "#refresh-toggle", refreshToggle, "data-focus-key", "refresh-toggle")
	requireText(t, "#refresh-toggle", refreshToggle, "Pause refresh")
	refreshNow := requireElementByID(t, root, "refresh-now")
	if refreshNow.tag != "button" {
		t.Errorf("#refresh-now tag = %q, want button", refreshNow.tag)
	}
	requireAttr(t, "#refresh-now", refreshNow, "type", "button")
	requireAttr(t, "#refresh-now", refreshNow, "data-focus-key", "refresh-now")
	requireText(t, "#refresh-now", refreshNow, "Refresh now")
	marker := requireElementByID(t, root, "changed-marker")
	if marker.tag != "div" || !marker.hasClass("changed-marker") {
		class, _ := marker.attr("class")
		t.Errorf("#changed-marker tag = %q class = %q, want div.changed-marker", marker.tag, class)
	}
	if _, hidden := marker.attr("hidden"); !hidden {
		t.Error("#changed-marker should be hidden initially")
	}
	requireAttr(t, "#changed-marker", marker, "role", "status")
	requireAttr(t, "#changed-marker", marker, "aria-live", "polite")
	requireText(t, "#changed-marker", marker, "Changed since last viewed Mark as viewed")
	for _, id := range []string{"refresh-toggle", "refresh-now", "changed-marker"} {
		found := refreshGroup.findAll(func(node *htmlNode) bool {
			got, ok := node.attr("id")
			return ok && got == id
		})
		if len(found) != 1 {
			t.Errorf(".refresh-controls contains %d elements with id %q, want 1", len(found), id)
		}
	}
	markViewed := requireElementByID(t, marker, "mark-viewed")
	if markViewed.tag != "button" {
		t.Errorf("#mark-viewed tag = %q, want button", markViewed.tag)
	}
	requireAttr(t, "#mark-viewed", markViewed, "type", "button")
	requireAttr(t, "#mark-viewed", markViewed, "data-focus-key", "mark-viewed")
	requireText(t, "#mark-viewed", markViewed, "Mark as viewed")
	if len(marker.findTag("button")) != 1 {
		t.Error("#changed-marker should contain exactly one button")
	}
	if !strings.Contains(string(index), `<link rel="icon" href="/favicon.ico">`) {
		t.Error("index.html has no favicon link")
	}
	for _, violation := range inlineViolations(index) {
		t.Error(violation)
	}
}

func validateHomepageICO(t *testing.T, data []byte) {
	t.Helper()
	if len(data) < 6 {
		t.Fatalf("favicon.ico is too short: %d bytes", len(data))
	}
	if len(data) > 16*1024 {
		t.Errorf("favicon.ico is %d bytes, want a small icon", len(data))
	}
	if reserved := binary.LittleEndian.Uint16(data[0:2]); reserved != 0 {
		t.Errorf("favicon.ico reserved = %d, want 0", reserved)
	}
	if kind := binary.LittleEndian.Uint16(data[2:4]); kind != 1 {
		t.Errorf("favicon.ico type = %d, want 1", kind)
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if count < 1 {
		t.Fatalf("favicon.ico has %d images, want at least 1", count)
	}
	for i := 0; i < count; i++ {
		entry := 6 + i*16
		if entry+16 > len(data) {
			t.Fatalf("favicon.ico directory entry %d is truncated", i)
		}
		width := int(data[entry])
		if width == 0 {
			width = 256
		}
		height := int(data[entry+1])
		if height == 0 {
			height = 256
		}
		if width < 1 || height < 1 {
			t.Errorf("favicon.ico image %d has invalid size %dx%d", i, width, height)
		}
		if data[entry+2] != 0 || data[entry+3] != 0 {
			t.Errorf("favicon.ico image %d has non-zero color count or reserved byte", i)
		}
		planes := binary.LittleEndian.Uint16(data[entry+4 : entry+6])
		bitCount := binary.LittleEndian.Uint16(data[entry+6 : entry+8])
		if planes != 1 {
			t.Errorf("favicon.ico image %d planes = %d, want 1", i, planes)
		}
		switch bitCount {
		case 1, 4, 8, 16, 24, 32:
		default:
			t.Errorf("favicon.ico image %d bit count = %d, want a supported depth", i, bitCount)
		}
		size := binary.LittleEndian.Uint32(data[entry+8 : entry+12])
		offset := binary.LittleEndian.Uint32(data[entry+12 : entry+16])
		if size == 0 {
			t.Errorf("favicon.ico image %d is empty", i)
			continue
		}
		if uint64(offset)+uint64(size) > uint64(len(data)) {
			t.Errorf("favicon.ico image %d range %d+%d exceeds file length %d", i, offset, size, len(data))
			continue
		}
		payload := data[offset : offset+size]
		if bytes.HasPrefix(payload, []byte("\x89PNG\r\n\x1a\n")) {
			continue
		}
		if len(payload) < 40 {
			t.Errorf("favicon.ico image %d BMP payload is too short: %d bytes", i, len(payload))
			continue
		}
		headerSize := binary.LittleEndian.Uint32(payload[0:4])
		if headerSize < 40 || int(headerSize) > len(payload) {
			t.Errorf("favicon.ico image %d BITMAPINFOHEADER size = %d", i, headerSize)
			continue
		}
		bitmapWidth := int32(binary.LittleEndian.Uint32(payload[4:8]))
		bitmapHeight := int32(binary.LittleEndian.Uint32(payload[8:12]))
		bitmapPlanes := binary.LittleEndian.Uint16(payload[12:14])
		bitmapBitCount := binary.LittleEndian.Uint16(payload[14:16])
		if int(bitmapWidth) != width || int(bitmapHeight) != height*2 {
			t.Errorf("favicon.ico image %d bitmap size = %dx%d, want %dx%d", i, bitmapWidth, bitmapHeight, width, height*2)
		}
		if bitmapPlanes != 1 || bitmapBitCount != bitCount {
			t.Errorf("favicon.ico image %d bitmap planes=%d bits=%d, want 1 and %d", i, bitmapPlanes, bitmapBitCount, bitCount)
		}
		xorRowBytes := ((width*int(bitCount) + 31) / 32) * 4
		andRowBytes := ((width + 31) / 32) * 4
		wantSize := int(headerSize) + xorRowBytes*height + andRowBytes*height
		if len(payload) < wantSize {
			t.Errorf("favicon.ico image %d pixel data = %d bytes, want at least %d", i, len(payload), wantSize)
		}
	}
}

// TestHomepageShellFavicon checks the embedded favicon is a valid small ICO
// and that WebFS serves it with the page headers.
func TestHomepageShellFavicon(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(WebFS(), "favicon.ico")
	if err != nil {
		t.Fatalf("read favicon.ico from WebFS: %v", err)
	}
	validateHomepageICO(t, data)

	base := servePage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusInternalServerError)
	}))
	resp, err := http.Get(base + "/favicon.ico")
	if err != nil {
		t.Fatalf("GET /favicon.ico: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read /favicon.ico response: %v %v", readErr, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /favicon.ico status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'none'" {
		t.Errorf("GET /favicon.ico Content-Security-Policy = %q", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("GET /favicon.ico X-Content-Type-Options = %q", got)
	}
	if !bytes.Equal(body, data) {
		t.Error("GET /favicon.ico body does not match the embedded favicon")
	}
}

// TestHomepageLocalTimeFormatter checks the exported formatter across browser
// time zones, an offset change at a particular instant, and invalid values.
func TestHomepageLocalTimeFormatter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		timezone string
		inputs   map[string]any
		want     map[string]string
	}{
		{
			name:     "UTC",
			timezone: "UTC",
			inputs: map[string]any{
				"offset":    "2026-12-17T10:00:00+08:00",
				"zulu":      "2026-12-17T10:00:00Z",
				"fraction":  "2026-12-17T10:00:00.987+08:00",
				"empty":     "",
				"text":      "not-a-time",
				"nozone":    "2026-12-17T10:00:00",
				"bad-date":  "2026-02-30T00:00:00Z",
				"null":      nil,
				"number":    42,
				"malformed": "2026-12-17T25:00:00Z",
			},
			want: map[string]string{
				"offset":    "2026-12-17 02:00:00 UTC+00:00",
				"zulu":      "2026-12-17 10:00:00 UTC+00:00",
				"fraction":  "2026-12-17 02:00:00 UTC+00:00",
				"empty":     "fallback",
				"text":      "fallback",
				"nozone":    "fallback",
				"bad-date":  "fallback",
				"null":      "fallback",
				"number":    "fallback",
				"malformed": "fallback",
			},
		},
		{
			name:     "UTC+14",
			timezone: "Pacific/Kiritimati",
			inputs: map[string]any{
				"offset": "2026-12-17T10:00:00+08:00",
				"zulu":   "2026-12-17T20:00:00Z",
			},
			want: map[string]string{
				"offset": "2026-12-17 16:00:00 UTC+14:00",
				"zulu":   "2026-12-18 10:00:00 UTC+14:00",
			},
		},
		{
			name:     "UTC-7",
			timezone: "America/Phoenix",
			inputs: map[string]any{
				"offset": "2026-12-17T10:00:00+08:00",
				"zulu":   "2026-12-17T02:00:00Z",
			},
			want: map[string]string{
				"offset": "2026-12-16 19:00:00 UTC-07:00",
				"zulu":   "2026-12-16 19:00:00 UTC-07:00",
			},
		},
		{
			name:     "offset at instant",
			timezone: "America/New_York",
			inputs: map[string]any{
				"winter": "2026-01-15T12:00:00Z",
				"summer": "2026-07-15T12:00:00Z",
			},
			want: map[string]string{
				"winter": "2026-01-15 07:00:00 UTC-05:00",
				"summer": "2026-07-15 08:00:00 UTC-04:00",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openHomepageShellPageInTimezone(t, tc.timezone)
			encoded, err := json.Marshal(tc.inputs)
			if err != nil {
				t.Fatalf("encode inputs: %v", err)
			}
			expr := fmt.Sprintf(`(async () => {
				const module = await import("/render.js");
				const inputs = JSON.parse(%s);
				const out = {};
				for (const [key, value] of Object.entries(inputs)) {
					out[key] = module.formatLocalTime(value, "fallback");
				}
				out["undefined"] = module.formatLocalTime(undefined, "fallback");
				return out;
			})()`, homepageJSString(string(encoded)))
			got := homepageEval[map[string]string](t, ctx, expr)
			for key, want := range tc.want {
				if got[key] != want {
					t.Errorf("%s formatLocalTime(%s) = %q, want %q", tc.name, key, got[key], want)
				}
			}
			if got["undefined"] != "fallback" {
				t.Errorf("%s formatLocalTime(undefined) = %q, want fallback", tc.name, got["undefined"])
			}
		})
	}
}

// TestHomepageLocalTimeAppStatusTime checks that the app header status time
// uses the local timezone format and keeps the last content time on failure.
func TestHomepageLocalTimeAppStatusTime(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	base := servePage(t, api)
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, homepageTimezoneAction("Pacific/Kiritimati"))

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppState(t, ctx, "ok")
	waitAppStatusContains(t, ctx, "content as of 2026-12-17 16:00:00 UTC+14:00")
	status := queryStatusText(t, ctx)
	if strings.Contains(status, "2026-12-17 10:00:00") {
		t.Errorf("status shows the server-local literal instead of the browser timezone: %q", status)
	}
	timeState := homepageEval[struct {
		Role    string `json:"role"`
		Text    string `json:"text"`
		Sibling bool   `json:"sibling"`
	}](t, ctx, `(() => {
		const status = document.getElementById("status");
		const time = document.getElementById("status-time");
		return {
			role: status ? (status.getAttribute("role") || "") : "",
			text: time ? (time.textContent || "") : "",
			sibling: Boolean(status && time && !status.contains(time) && status.nextElementSibling === time),
		};
	})()`)
	if timeState.Role != "status" || !timeState.Sibling {
		t.Errorf("#status-time must be a sibling outside the #status live region: %+v", timeState)
	}
	if !strings.Contains(timeState.Text, "2026-12-17 16:00:00 UTC+14:00") {
		t.Errorf("#status-time text = %q, want local time with UTC+14:00", timeState.Text)
	}
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "16:00:00") || strings.Contains(live, "UTC+14") {
		t.Errorf("live region text %q must not include content time", live)
	}

	before := appFetch(t, ctx).Settled
	advanceApp(t, ctx, 5*time.Second)
	second := waitAppRequest(t, api)
	assertDashboardRequest(t, second, "")
	replyApp(t, second, http.StatusInternalServerError, "application/problem+json", []byte(`{"type":"urn:devflow:internal","detail":"boom"}`))
	waitAppState(t, ctx, "stale")
	waitAppRequestSettled(t, ctx, before)
	waitAppStatusContains(t, ctx, "content as of 2026-12-17 16:00:00 UTC+14:00")
	status = queryStatusText(t, ctx)
	assertContains(t, status, "Cannot reach the service", "stale status")
	assertContains(t, status, "2026-12-17 16:00:00 UTC+14:00", "stale status retains local content time")
	if strings.Contains(status, "2026-12-17 10:00:00") {
		t.Errorf("stale status shows the server-local literal: %q", status)
	}
	if live := appStatusLiveText(t, ctx); strings.Contains(live, "16:00:00") || strings.Contains(live, "UTC+14") {
		t.Errorf("live region text in stale state %q must not include content time", live)
	}
}

func homepageTimezoneAction(timezone string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(
			ctx,
			target,
			emulation.SetTimezoneOverride,
			emulation.SetTimezoneOverrideParams{TimezoneID: timezone},
		)
		return err
	})
}

// TestHomepageLocalTimeMissingFormatterIsModuleFailure checks that a render
// module without formatLocalTime is treated like a module load failure.
func TestHomepageLocalTimeMissingFormatterIsModuleFailure(t *testing.T) {
	t.Parallel()
	api := newScriptedAPI()
	var pageLoads atomic.Int32
	base := servePageWith(t, api, func(r *http.Request, w http.ResponseWriter) bool {
		switch r.URL.Path {
		case "/":
			pageLoads.Add(1)
		case "/render.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = io.WriteString(w, "export function render() { return Promise.resolve(); }\n")
			return true
		}
		return false
	})
	ctx, _ := openAppPageAtWithSetup(t, base, "/", nil, installPersistentConsoleErrorCapture())

	first := waitAppRequest(t, api)
	assertDashboardRequest(t, first, "")
	replySample(t, first, "walkthrough")
	waitAppIncompleteStatus(t, ctx)
	settleAppFrames(t, ctx)
	if got := pageLoads.Load(); got != 1 {
		t.Errorf("page load count after missing formatter = %d, want 1", got)
	}
	if got := homepageEval[string](t, ctx, `(async () => {
		const module = await import("/render.js");
		return typeof module.formatLocalTime;
	})()`); got != "undefined" {
		t.Errorf("test render module formatLocalTime = %q, want undefined", got)
	}
	if n := countNodes(t, ctx, "main section [data-empty]"); n != 0 {
		t.Errorf("found %d rendered empty markers after missing formatter failure", n)
	}
	errors := homepageEval[[]string](t, ctx, `(() => {
		try {
			const raw = window.sessionStorage.getItem("devflow.testkit.console-errors");
			const parsed = raw === null ? [] : JSON.parse(raw);
			return Array.isArray(parsed) ? parsed.map((item) => String(item)) : [];
		} catch (_) {
			return [];
		}
	})()`)
	if !strings.Contains(strings.Join(errors, "\n"), "formatLocalTime") {
		t.Errorf("console errors = %v, want missing formatLocalTime error", errors)
	}
}

// TestHomepageSharedRenderSkeleton checks the exported API, render dispatch
// order, malformed-input tolerance and scroll preservation of the shared path.
func TestHomepageSharedRenderSkeleton(t *testing.T) {
	t.Parallel()
	ctx := openHomepageShellPageInTimezone(t, "UTC")

	exports := homepageEval[[]string](t, ctx, `(async () => {
		const module = await import("/render.js");
		return Object.keys(module).sort();
	})()`)
	wantExports := []string{"boardColumn", "formatLocalTime", "issueHref", "render"}
	if !slices.Equal(exports, wantExports) {
		t.Errorf("render.js exports = %v, want %v", exports, wantExports)
	}

	order := homepageEval[[]string](t, ctx, `(async () => {
		const module = await import("/render.js");
		const want = ["needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"];
		const calls = [];
		const original = document.getElementById.bind(document);
		document.getElementById = (id) => {
			calls.push(id);
			return original(id);
		};
		try {
			await module.render({}, "");
		} finally {
			document.getElementById = original;
		}
		const order = [];
		for (const id of calls) {
			if (want.includes(id) && !order.includes(id)) {
				order.push(id);
			}
		}
		return order;
	})()`)
	wantOrder := []string{"needs", "anomalies", "tasks", "units", "sessions", "decisions", "stats"}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("render section dispatch order = %v, want %v", order, wantOrder)
	}

	zeroCounts := map[string]string{"needs": "(0)", "anomalies": "(0)", "tasks": "(0)", "decisions": "(0)"}
	payloads := []struct {
		name       string
		value      any
		wantCounts map[string]string
		wantEmpty  bool
	}{
		{"null", nil, zeroCounts, true},
		{"array", []any{}, zeroCounts, true},
		{"empty", map[string]any{}, zeroCounts, true},
		{"malformed sections", map[string]any{
			"projects":  "bad",
			"waiting":   "bad",
			"active":    7,
			"anomalies": map[string]any{},
			"stats":     []any{nil, 5},
			"finished":  nil,
			"decisions": []any{map[string]any{}},
			"sessions":  []any{map[string]any{"name": nil}},
		}, zeroCounts, true},
		{"walkthrough shape", map[string]any{
			"now":      "2026-12-17T10:00:00+08:00",
			"projects": []any{"example/app"},
			"waiting": []any{map[string]any{
				"project":  "example/app",
				"id":       1,
				"kind":     "decision",
				"question": "Ship?",
			}},
			"active": map[string]any{
				"tasks": []any{map[string]any{
					"project":      "example/app",
					"item":         map[string]any{"id": 9, "kind": "task", "issue": "example/app#9"},
					"total_units":  0,
					"landed_units": 0,
					"units":        []any{},
					"all_units":    []any{},
				}},
				"units": []any{},
			},
			"anomalies": []any{},
			"stats":     []any{},
			"finished":  []any{},
			"decisions": []any{},
			"sessions":  []any{},
		}, map[string]string{"needs": "(1)", "anomalies": "(0)", "tasks": "(1)", "decisions": "(0)"}, false},
	}
	wantEmpties := map[string]string{
		"needs":     "Nothing is waiting for you.",
		"anomalies": "No anomalies.",
		"tasks":     "No open task.",
		"decisions": "None",
	}
	type skeletonUnits struct {
		TopPresent       bool     `json:"topPresent"`
		TopHeading       string   `json:"topHeading"`
		TopCount         string   `json:"topCount"`
		TopEmpty         string   `json:"topEmpty"`
		TopEmptyData     bool     `json:"topEmptyData"`
		OrderOK          bool     `json:"orderOk"`
		Columns          []string `json:"columns"`
		ColumnCounts     []string `json:"columnCounts"`
		EmptyMarkers     []string `json:"emptyMarkers"`
		ExpandedControls int      `json:"expandedControls"`
		ColumnToggles    int      `json:"columnToggles"`
	}
	type skeletonState struct {
		Count       int               `json:"count"`
		Filled      bool              `json:"filled"`
		TrainsEmpty bool              `json:"trainsEmpty"`
		Counts      map[string]string `json:"counts"`
		Hidden      map[string]bool   `json:"hidden"`
		Open        map[string]bool   `json:"open"`
		Empty       map[string]string `json:"empty"`
		Units       skeletonUnits     `json:"units"`
	}
	if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
		t.Errorf("console errors on shell load = %v, want none", errors)
	}
	evalValue[bool](t, ctx, `(() => { window.__appConsoleErrors.length = 0; return true; })()`)
	wantColumns := []string{"queued", "in-progress", "in-review", "ready-to-land", "done"}
	wantColumnCounts := []string{"0", "0", "0", "0", "0"}
	wantEmptyMarkers := []string{"None", "None", "None", "None", "None"}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("encode payload: %v", err)
			}
			result := homepageEval[skeletonState](t, ctx, fmt.Sprintf(`(async () => {
				const module = await import("/render.js");
				await module.render(JSON.parse(%s), "example/app");
				const bodies = Array.from(document.querySelectorAll("main > section > [data-section-body]"));
				const renderedBodies = bodies.filter((body) => !body.closest("#trains"));
				const trainsBody = document.querySelector("#trains > [data-section-body]");
				const ids = ["needs", "anomalies", "tasks", "decisions"];
				const counts = {};
				const hidden = {};
				const open = {};
				const empty = {};
				for (const id of ids) {
					const section = document.getElementById(id);
					const body = document.getElementById(id + "-body");
					const count = section ? section.querySelector(":scope > h2 [data-section-count]") : null;
					const toggle = section ? section.querySelector(":scope > h2 > .section-toggle") : null;
					const marker = section ? section.querySelector("[data-empty]") : null;
					counts[id] = count ? count.textContent : "";
					hidden[id] = body ? body.hidden : false;
					open[id] = Boolean(toggle && toggle.getAttribute("aria-expanded") === "true");
					empty[id] = marker ? marker.textContent : "";
				}
				const units = document.getElementById("units");
				const top = units ? units.querySelector(".top-blockers") : null;
				const topHeading = top ? top.querySelector(".top-blockers-heading") : null;
				const topCount = top ? top.querySelector(".top-blockers-count") : null;
				const topEmpty = top ? top.querySelector(".top-blockers-empty") : null;
				const body = units ? units.querySelector(":scope > [data-section-body]") : null;
				const first = body ? body.firstElementChild : null;
				const second = first ? first.nextElementSibling : null;
				const columns = units ? Array.from(units.querySelectorAll(".unit-column")) : [];
				const controls = units ? Array.from(units.querySelectorAll(".column-toggle, .unit-toggle")) : [];
				return {
					count: bodies.length,
					filled: renderedBodies.length === 7 && renderedBodies.every((body) => body.childNodes.length > 0),
					trainsEmpty: Boolean(trainsBody && trainsBody.childNodes.length === 0),
					counts,
					hidden,
					open,
					empty,
					units: {
						topPresent: Boolean(top),
						topHeading: topHeading ? topHeading.textContent : "",
						topCount: topCount ? topCount.textContent : "",
						topEmpty: topEmpty ? topEmpty.textContent : "",
						topEmptyData: Boolean(topEmpty && topEmpty.hasAttribute("data-empty")),
						orderOk: Boolean(first && first.classList.contains("top-blockers") &&
							second && second.classList.contains("units-board")),
						columns: columns.map((column) => column.dataset.column || ""),
						columnCounts: columns.map((column) => {
							const count = column.querySelector(":scope > h3 .column-count");
							return count ? count.textContent : "";
						}),
						emptyMarkers: units ? Array.from(units.querySelectorAll(".unit-column > [data-empty]")).map((node) => node.textContent) : [],
						expandedControls: controls.filter((control) => {
							if (control.getAttribute("aria-expanded") === "true") return true;
							const target = document.getElementById(control.getAttribute("aria-controls") || "");
							return Boolean(target && !target.hidden);
						}).length,
						columnToggles: units ? units.querySelectorAll(".column-toggle").length : 0,
					},
				};
			})()`, homepageJSString(string(data))))
			if result.Count != 8 {
				t.Errorf("render left %d section bodies, want 8", result.Count)
			}
			if !result.Filled {
				t.Error("render left an empty rendered section body without an empty state")
			}
			if !result.TrainsEmpty {
				t.Error("render.js should leave #trains untouched for the trains module to fill")
			}
			for id, want := range tc.wantCounts {
				if got := result.Counts[id]; got != want {
					t.Errorf("section %s count = %q, want %q", id, got, want)
				}
				if !result.Hidden[id] {
					t.Errorf("section %s body should stay hidden after render", id)
				}
				if result.Open[id] {
					t.Errorf("section %s toggle should stay collapsed after render", id)
				}
				if tc.wantEmpty {
					if got := result.Empty[id]; got != wantEmpties[id] {
						t.Errorf("section %s empty state = %q, want %q", id, got, wantEmpties[id])
					}
				}
			}
			units := result.Units
			if !units.TopPresent || units.TopHeading != "Top blockers (0)" || units.TopCount != "(0)" ||
				units.TopEmpty != "No blocked units." || units.TopEmptyData {
				t.Errorf("units Top blockers = %+v, want (0) with No blocked units. and no data-empty", units)
			}
			if !units.OrderOK {
				t.Error("units body should place Top blockers before the board")
			}
			if !slices.Equal(units.Columns, wantColumns) {
				t.Errorf("units columns = %v, want %v", units.Columns, wantColumns)
			}
			if !slices.Equal(units.ColumnCounts, wantColumnCounts) {
				t.Errorf("units column counts = %v, want %v", units.ColumnCounts, wantColumnCounts)
			}
			if !slices.Equal(units.EmptyMarkers, wantEmptyMarkers) {
				t.Errorf("units empty markers = %v, want %v", units.EmptyMarkers, wantEmptyMarkers)
			}
			if units.ExpandedControls != 0 || units.ColumnToggles != 0 {
				t.Errorf("units has expanded controls=%d toggles=%d, want none for an empty board", units.ExpandedControls, units.ColumnToggles)
			}
			assertNoNullish(t, ctx)
			if errors := appConsoleErrors(t, ctx); len(errors) != 0 {
				t.Errorf("console errors after rendering %s = %v, want none", tc.name, errors)
			}
		})
	}

	scroll := homepageEval[struct {
		Before int `json:"before"`
		After  int `json:"after"`
	}](t, ctx, `(async () => {
		const module = await import("/render.js");
		const tall = document.createElement("pre");
		tall.textContent = "\n".repeat(300);
		document.body.append(tall);
		window.scrollTo(0, 400);
		await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
		const before = Math.round(window.scrollY);
		await module.render({}, "");
		const after = Math.round(window.scrollY);
		tall.remove();
		window.scrollTo(0, 0);
		return { before, after };
	})()`)
	if scroll.Before == 0 {
		t.Fatal("could not scroll the test page before rendering")
	}
	if scroll.After != scroll.Before {
		t.Errorf("scrollY after render = %d, want %d", scroll.After, scroll.Before)
	}
}

// TestHomepageSharedBoardColumnMapping checks every status maps to the
// canonical column key, label and display rank, with unknown statuses in Other.
func TestHomepageSharedBoardColumnMapping(t *testing.T) {
	t.Parallel()
	ctx := openHomepageShellPageInTimezone(t, "UTC")
	statuses := []string{
		"Dispatched", "Reopened", "Created",
		"Returned", "In progress",
		"Submitted",
		"Boarded", "Unboarded", "Approved",
		"Landed", "Completed", "Withdrawn",
		"Cancelled", "", "created",
	}
	encoded, err := json.Marshal(statuses)
	if err != nil {
		t.Fatalf("encode statuses: %v", err)
	}
	got := homepageEval[map[string]struct {
		Key   string `json:"key"`
		Label string `json:"label"`
		Rank  int    `json:"rank"`
	}](t, ctx, fmt.Sprintf(`(async () => {
		const module = await import("/render.js");
		const out = {};
		for (const status of JSON.parse(%s)) {
			out[status] = module.boardColumn(status);
		}
		out["__null"] = module.boardColumn(null);
		out["__undefined"] = module.boardColumn(undefined);
		out["__number"] = module.boardColumn(42);
		return out;
	})()`, homepageJSString(string(encoded))))

	type wantColumn struct {
		key   string
		label string
		rank  int
	}
	want := map[string]wantColumn{
		"Dispatched":  {"queued", "Queued", 0},
		"Reopened":    {"queued", "Queued", 1},
		"Created":     {"queued", "Queued", 2},
		"Returned":    {"in-progress", "In progress", 3},
		"In progress": {"in-progress", "In progress", 4},
		"Submitted":   {"in-review", "In review", 5},
		"Boarded":     {"ready-to-land", "Ready to land", 6},
		"Unboarded":   {"ready-to-land", "Ready to land", 7},
		"Approved":    {"ready-to-land", "Ready to land", 8},
		"Landed":      {"done", "Done, last 7 days", 9},
		"Completed":   {"done", "Done, last 7 days", 10},
		"Withdrawn":   {"done", "Done, last 7 days", 11},
		"Cancelled":   {"other", "Other", 100},
		"":            {"other", "Other", 100},
		"created":     {"other", "Other", 100},
		"__null":      {"other", "Other", 100},
		"__undefined": {"other", "Other", 100},
		"__number":    {"other", "Other", 100},
	}
	for status, expected := range want {
		column, ok := got[status]
		if !ok {
			t.Errorf("boardColumn(%q) missing", status)
			continue
		}
		if column.Key != expected.key || column.Label != expected.label || column.Rank != expected.rank {
			t.Errorf("boardColumn(%q) = %+v, want key=%q label=%q rank=%d", status, column, expected.key, expected.label, expected.rank)
		}
		if column.Key == "queued" && status != "Dispatched" && status != "Reopened" && status != "Created" {
			t.Errorf("unknown status %q mapped to queued", status)
		}
	}
}

// TestHomepageSharedIssueHref checks the GitHub issue URL helper and its null
// results for missing or malformed projects, items and issue references.
func TestHomepageSharedIssueHref(t *testing.T) {
	t.Parallel()
	ctx := openHomepageShellPageInTimezone(t, "UTC")
	type input struct {
		Project any `json:"project"`
		Item    any `json:"item"`
	}
	inputs := []input{
		{"example/app", map[string]any{"issue": "example/app#19"}},
		{"wangzw/devflow", map[string]any{"issue": "wangzw/devflow#338"}},
		{" example/app ", map[string]any{"issue": " example/app#7 "}},
		{"", map[string]any{"issue": "example/app#19"}},
		{nil, map[string]any{"issue": "example/app#19"}},
		{"example/app", map[string]any{"issue": nil}},
		{"example/app", map[string]any{}},
		{"example/app", map[string]any{"issue": 19}},
		{"example/app", map[string]any{"issue": ""}},
		{"example/app", map[string]any{"issue": "example/app#0"}},
		{"example/app", map[string]any{"issue": "example/app#abc"}},
		{"example/app", map[string]any{"issue": "example/app#"}},
		{"example/app", map[string]any{"issue": "#12"}},
		{"example/app", map[string]any{"issue": "12"}},
		{"example/app", map[string]any{"issue": "example/app#12/extra"}},
		{"not-a-repo", map[string]any{"issue": "example/app#19"}},
		{"example/app/extra", map[string]any{"issue": "example/app#19"}},
		{"example/app", nil},
		{"example/app", []any{}},
		{nil, nil},
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		t.Fatalf("encode inputs: %v", err)
	}
	got := homepageEval[[]*string](t, ctx, fmt.Sprintf(`(async () => {
		const module = await import("/render.js");
		const inputs = JSON.parse(%s);
		return inputs.map((entry) => module.issueHref(entry.project, entry.item));
	})()`, homepageJSString(string(encoded))))
	want := []*string{
		homepageStringPtr("https://github.com/example/app/issues/19"),
		homepageStringPtr("https://github.com/wangzw/devflow/issues/338"),
		homepageStringPtr("https://github.com/example/app/issues/7"),
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	}
	if len(got) != len(want) {
		t.Fatalf("issueHref results = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if !homepageSameStringPtr(got[i], want[i]) {
			t.Errorf("case %d issueHref = %s, want %s", i, homepagePtrText(got[i]), homepagePtrText(want[i]))
		}
	}
}

func homepageStringPtr(value string) *string {
	return &value
}

func homepageSameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func homepagePtrText(value *string) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%q", *value)
}
