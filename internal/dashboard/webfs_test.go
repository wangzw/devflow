package dashboard

import (
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

var (
	tagRE      = regexp.MustCompile(`(?is)<\s*/?\s*[a-z][a-z0-9-]*\b[^>]*>`)
	tagNameRE  = regexp.MustCompile(`(?is)^<\s*/?\s*([a-z][a-z0-9-]*)`)
	attrRE     = regexp.MustCompile(`(?is)\s+([a-z_:][a-z0-9_:.-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>]+)))?`)
	titleRE    = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title\s*>`)
	scriptRE   = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
	openScript = regexp.MustCompile(`(?is)<\s*script\b[^>]*>`)
	sectionRE  = regexp.MustCompile(`(?is)<section\b([^>]*)>(.*?)</section\s*>`)
	h2RE       = regexp.MustCompile(`(?is)<h2\b([^>]*)>(.*?)</h2\s*>`)
)

type htmlAttr struct {
	name  string
	value string
}

func readIndex(t *testing.T) []byte {
	t.Helper()
	data, err := fs.ReadFile(WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read index.html from WebFS: %v", err)
	}
	return data
}

func readReplayIndex(t *testing.T) []byte {
	t.Helper()
	data, err := fs.ReadFile(WebFS(), "replay/index.html")
	if err != nil {
		t.Fatalf("read replay/index.html from WebFS: %v", err)
	}
	return data
}

func tagName(tag string) string {
	match := tagNameRE.FindStringSubmatch(tag)
	if match == nil {
		return ""
	}
	return strings.ToLower(match[1])
}

func isClosingTag(tag string) bool {
	trimmed := strings.TrimPrefix(tag, "<")
	return strings.HasPrefix(strings.TrimSpace(trimmed), "/")
}

func tagAttrs(tag string) []htmlAttr {
	matches := attrRE.FindAllStringSubmatch(tag, -1)
	attrs := make([]htmlAttr, 0, len(matches))
	for _, match := range matches {
		value := match[2]
		if value == "" {
			if match[3] != "" {
				value = match[3]
			} else {
				value = match[4]
			}
		}
		attrs = append(attrs, htmlAttr{name: strings.ToLower(match[1]), value: value})
	}
	return attrs
}

func attrValue(attrs []htmlAttr, name string) (string, bool) {
	for _, attr := range attrs {
		if attr.name == name {
			return attr.value, true
		}
	}
	return "", false
}

func pageReferences(index []byte) []string {
	var refs []string
	seen := map[string]bool{}
	for _, tag := range tagRE.FindAllString(string(index), -1) {
		for _, attr := range tagAttrs(tag) {
			if attr.name != "src" && attr.name != "href" {
				continue
			}
			if !seen[attr.value] {
				seen[attr.value] = true
				refs = append(refs, attr.value)
			}
		}
	}
	slices.Sort(refs)
	return refs
}

// TestWebFSRootHasIndex checks that WebFS has a non-empty index.html at its
// root and that the page references page files.
func TestWebFSRootHasIndex(t *testing.T) {
	info, err := fs.Stat(WebFS(), "index.html")
	if err != nil {
		t.Fatalf("stat index.html: %v", err)
	}
	if info.IsDir() {
		t.Fatal("index.html is a directory")
	}
	if info.Size() == 0 {
		t.Fatal("index.html is empty")
	}
	if refs := pageReferences(readIndex(t)); len(refs) == 0 {
		t.Fatal("index.html references no files")
	}
}

// TestWebFSIndexStructure checks the page language, title, status element,
// project navigation and the seven sections in display order.
func TestWebFSIndexStructure(t *testing.T) {
	index := readIndex(t)

	htmlTag := regexp.MustCompile(`(?is)<html\b[^>]*>`).Find(index)
	if htmlTag == nil {
		t.Fatal("index.html has no html element")
	}
	lang, ok := attrValue(tagAttrs(string(htmlTag)), "lang")
	if !ok || lang != "en" {
		t.Errorf("html lang = %q, want en", lang)
	}

	title := titleRE.FindSubmatch(index)
	if title == nil || strings.TrimSpace(string(title[1])) == "" {
		t.Error("index.html has no non-empty title")
	}

	var sections []string
	var statusCount, projectsNavCount int
	for _, tag := range tagRE.FindAllString(string(index), -1) {
		if isClosingTag(tag) {
			continue
		}
		name := tagName(tag)
		attrs := tagAttrs(tag)
		id, hasID := attrValue(attrs, "id")
		if !hasID {
			continue
		}
		switch name {
		case "section":
			sections = append(sections, id)
		case "nav":
			if id == "projects" {
				projectsNavCount++
			}
		default:
			if id == "status" {
				statusCount++
			}
		}
	}
	wantSections := []string{"waiting", "active", "anomalies", "stats", "finished", "decisions", "sessions"}
	if !slices.Equal(sections, wantSections) {
		t.Errorf("section ids = %v, want %v", sections, wantSections)
	}
	if statusCount != 1 {
		t.Errorf("found %d elements with id status, want 1", statusCount)
	}
	if projectsNavCount != 1 {
		t.Errorf("found %d nav elements with id projects, want 1", projectsNavCount)
	}
}

// TestWebFSIndexSectionHeadings checks that each section names its own h2 heading through aria-labelledby and that #status has role status.
func TestWebFSIndexSectionHeadings(t *testing.T) {
	index := readIndex(t)
	sections := sectionRE.FindAllSubmatch(index, -1)
	if len(sections) != 7 {
		t.Fatalf("found %d sections, want 7", len(sections))
	}
	headingIDs := map[string]bool{}
	for _, section := range sections {
		sectionAttrs := tagAttrs("<section" + string(section[1]) + ">")
		id, _ := attrValue(sectionAttrs, "id")
		labelledBy, ok := attrValue(sectionAttrs, "aria-labelledby")
		if !ok || strings.TrimSpace(labelledBy) == "" {
			t.Errorf("section %q has no aria-labelledby", id)
			continue
		}
		headings := h2RE.FindAllSubmatch(section[2], -1)
		if len(headings) != 1 {
			t.Errorf("section %q has %d h2 headings, want 1", id, len(headings))
			continue
		}
		headingAttrs := tagAttrs("<h2" + string(headings[0][1]) + ">")
		headingID, ok := attrValue(headingAttrs, "id")
		if !ok || headingID != labelledBy {
			t.Errorf("section %q aria-labelledby = %q, h2 id = %q", id, labelledBy, headingID)
		}
		if headingID == "" {
			t.Errorf("section %q h2 has no id", id)
		} else if headingIDs[headingID] {
			t.Errorf("heading id %q is used more than once", headingID)
		}
		headingIDs[headingID] = true
		if strings.TrimSpace(string(headings[0][2])) == "" {
			t.Errorf("section %q h2 heading is empty", id)
		}
	}

	var statusTags []string
	for _, tag := range tagRE.FindAllString(string(index), -1) {
		if isClosingTag(tag) {
			continue
		}
		attrs := tagAttrs(tag)
		if id, ok := attrValue(attrs, "id"); ok && id == "status" {
			statusTags = append(statusTags, tag)
		}
	}
	if len(statusTags) != 1 {
		t.Fatalf("found %d elements with id status, want 1", len(statusTags))
	}
	if role, _ := attrValue(tagAttrs(statusTags[0]), "role"); role != "status" {
		t.Errorf("#status role = %q, want status", role)
	}
}

// TestWebFSIndexReferences checks that index.html references only app.js,
// the replay page and style.css at the WebFS root and points to no other
// address.
func TestWebFSIndexReferences(t *testing.T) {
	index := readIndex(t)
	refs := pageReferences(index)
	want := []string{"/app.js", "/replay/", "/style.css"}
	if !slices.Equal(refs, want) {
		t.Errorf("index.html references = %v, want %v", refs, want)
	}
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
			t.Errorf("reference %q is not a root-relative local path", ref)
		}
		if strings.Contains(ref, "..") {
			t.Errorf("reference %q escapes the web root", ref)
		}
	}
}

// TestWebFSIndexReferencedFilesExist checks that files referenced by
// index.html are present in WebFS.
func TestWebFSIndexReferencedFilesExist(t *testing.T) {
	fsys := WebFS()
	for _, ref := range pageReferences(readIndex(t)) {
		path := strings.TrimPrefix(ref, "/")
		if strings.HasSuffix(path, "/") {
			path += "index.html"
		}
		info, err := fs.Stat(fsys, path)
		if err != nil {
			t.Errorf("index.html references %s, not in WebFS: %v", ref, err)
			continue
		}
		if info.IsDir() {
			t.Errorf("index.html references %s, which is a directory in WebFS", ref)
		}
	}
}

// TestWebFSIndexReplayLink checks that index.html has one top replay link
// before the project navigation and main sections.
func TestWebFSIndexReplayLink(t *testing.T) {
	index := string(readIndex(t))
	linkRE := regexp.MustCompile(`(?is)<a\b[^>]*\bid="replay-link"[^>]*>(.*?)</a\s*>`)
	match := linkRE.FindStringSubmatch(index)
	if match == nil {
		t.Fatal("index.html has no a[#replay-link]")
	}
	opening := tagRE.FindString(match[0])
	attrs := tagAttrs(opening)
	if href, _ := attrValue(attrs, "href"); href != "/replay/" {
		t.Errorf("#replay-link href = %q, want /replay/", href)
	}
	if _, ok := attrValue(attrs, "aria-current"); ok {
		t.Errorf("#replay-link has aria-current on the dashboard page: %s", opening)
	}
	if text := strings.TrimSpace(match[1]); text != "Replay" {
		t.Errorf("#replay-link text = %q, want Replay", text)
	}
	linkAt := strings.Index(index, match[0])
	navAt := strings.Index(index, `<nav id="projects"`)
	mainAt := strings.Index(index, "<main")
	if navAt < 0 || mainAt < 0 || linkAt < 0 || linkAt > navAt || linkAt > mainAt {
		t.Errorf("#replay-link position = %d, want before nav at %d and main at %d", linkAt, navAt, mainAt)
	}
}

// TestReplayShell checks that the embedded replay page has the shell elements,
// selectors and fixed text from the page interface, references only
// root-relative local files and contains no inline code or handlers.
func TestReplayShell(t *testing.T) {
	page := readReplayIndex(t)

	htmlTag := regexp.MustCompile(`(?is)<html\b[^>]*>`).Find(page)
	if htmlTag == nil {
		t.Fatal("replay/index.html has no html element")
	}
	if lang, _ := attrValue(tagAttrs(string(htmlTag)), "lang"); lang != "en" {
		t.Errorf("replay html lang = %q, want en", lang)
	}
	title := titleRE.FindSubmatch(page)
	if title == nil || strings.TrimSpace(string(title[1])) == "" {
		t.Error("replay/index.html has no non-empty title")
	}

	refs := pageReferences(page)
	wantRefs := []string{"/", "/replay/app.js", "/replay/style.css"}
	if !slices.Equal(refs, wantRefs) {
		t.Errorf("replay/index.html references = %v, want %v", refs, wantRefs)
	}
	fsys := WebFS()
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
			t.Errorf("reference %q is not a root-relative local path", ref)
		}
		if strings.Contains(ref, "..") {
			t.Errorf("reference %q escapes the web root", ref)
		}
		if ref == "/" {
			continue
		}
		path := strings.TrimPrefix(ref, "/")
		info, err := fs.Stat(fsys, path)
		if err != nil {
			t.Errorf("replay/index.html references %s, not in WebFS: %v", ref, err)
			continue
		}
		if info.IsDir() || info.Size() == 0 {
			t.Errorf("replay/index.html references %s, which is %s", ref, describeFile(info))
		}
	}

	for _, violation := range inlineViolationsNamed("replay/index.html", page) {
		t.Error(violation)
	}

	text := html.UnescapeString(string(page))
	required := []string{
		`id="back-link"`,
		`href="/"`,
		`id="status"`,
		`data-state="loading"`,
		`id="replay-project"`,
		`id="replay-from"`,
		`id="replay-to"`,
		`data-range="1d"`,
		`data-range="7d"`,
		`data-range="31d"`,
		`id="replay-play"`,
		`data-state="paused"`,
		`id="replay-speed"`,
		`value="1"`,
		`value="3"`,
		`value="10"`,
		`value="60"`,
		`id="replay-timeline"`,
		`id="replay-prev"`,
		`id="replay-next"`,
		`id="replay-current-time"`,
		`data-time=""`,
		`id="replay-counts"`,
		`data-count="in-progress"`,
		`data-count="review"`,
		`data-count="approved"`,
		`id="replay-units"`,
		`class="replay-unit"`,
		`data-item=""`,
		`data-phase="in-progress"`,
		`data-phase="rework"`,
		`data-phase="review"`,
		`data-phase="approved"`,
		`data-start=""`,
		`data-end=""`,
		`data-marker="landed"`,
		`data-marker="completed"`,
		`data-marker="withdrawn"`,
		`data-at=""`,
		`id="replay-session-filter"`,
		`id="replay-events"`,
		`class="replay-entry"`,
		`data-kind="event"`,
		`data-kind="wait"`,
		`data-kind="pending"`,
		`data-kind="decision"`,
		`data-kind="anomaly"`,
		`data-id=""`,
		`data-field="time"`,
		`data-field="session"`,
		`data-field="action"`,
		`data-field="item"`,
		`data-field="reason"`,
		`data-field="causes"`,
		`data-field="wait-kind"`,
		`data-field="wait-target"`,
		`data-field="text"`,
		`data-part="start"`,
		`data-part="end"`,
		`data-part="raise"`,
		`data-part="resolve"`,
		`data-part="raised"`,
		`data-part="dismissed"`,
		`data-part="cleared"`,
		`data-backfilled="true"`,
		`id="replay-sessions"`,
		`class="replay-session"`,
		`data-session=""`,
		`data-kind="busy"`,
		`data-level="1"`,
		`data-level="2"`,
		`data-level="3"`,
		`data-level="4"`,
		`data-level="5"`,
		`data-wait-id=""`,
		`data-kind="unknown"`,
		`data-kind="waiting"`,
		`data-kind="waiting-decision"`,
		`data-kind="no-telemetry"`,
		`data-kind="day-summary"`,
		`data-kind="raw-deleted"`,
		`data-day=""`,
		`id="replay-drops"`,
		`data-drops-day=""`,
		`id="replay-details"`,
		`data-record-name="api_request"`,
		`data-record-name="api_error"`,
		`data-record-name="tool_result"`,
		`Choose a project`,
		`Project <name> is not registered`,
		`No projects registered`,
		`Raw telemetry deleted`,
		`Cannot reach the service`,
		`No telemetry received`,
		`In progress`,
		`Rework`,
		`Waiting for review`,
		`Approved, waiting to land`,
		`Landed`,
		`Completed`,
		`Withdrawn`,
		`Unknown`,
		`Waiting`,
		`Waiting for user decision`,
		`No registered cause`,
		`None`,
		`Last day`,
		`Last 7 days`,
		`Last 31 days`,
		`Back to dashboard`,
		`Replay`,
		`Dropped telemetry on <day>: <count> (<reason>)`,
		`Waiting for an answer from <session>`,
		`Waiting for machine load`,
		`Waiting because of a conflict with <item>`,
		`Waiting for an external condition`,
	}
	for _, want := range required {
		if !strings.Contains(text, want) {
			t.Errorf("replay/index.html does not contain %q", want)
		}
	}
}

func describeFile(info fs.FileInfo) string {
	if info.IsDir() {
		return "a directory"
	}
	if info.Size() == 0 {
		return "empty"
	}
	return "a non-empty file"
}

func inlineViolations(index []byte) []string {
	return inlineViolationsNamed("index.html", index)
}

func inlineViolationsNamed(name string, index []byte) []string {
	var violations []string
	for _, tag := range tagRE.FindAllString(string(index), -1) {
		if isClosingTag(tag) {
			continue
		}
		element := tagName(tag)
		if element == "style" {
			violations = append(violations, fmt.Sprintf("%s has a style element: %s", name, tag))
		}
		for _, attr := range tagAttrs(tag) {
			if attr.name == "style" {
				violations = append(violations, fmt.Sprintf("%s has an inline style attribute: %s", name, tag))
			}
			if strings.HasPrefix(attr.name, "on") {
				violations = append(violations, fmt.Sprintf("%s has an event handler attribute %q: %s", name, attr.name, tag))
			}
		}
	}

	opens := openScript.FindAllString(string(index), -1)
	scripts := scriptRE.FindAllSubmatch(index, -1)
	if len(opens) != len(scripts) {
		violations = append(violations, fmt.Sprintf("%s has %d script start tags and %d closed script elements", name, len(opens), len(scripts)))
	}
	for _, script := range scripts {
		openingAttrs := tagAttrs("<script" + string(script[1]) + ">")
		if _, ok := attrValue(openingAttrs, "src"); !ok {
			violations = append(violations, fmt.Sprintf("%s has an inline script element with no src: %s", name, script[0]))
		}
		if strings.TrimSpace(string(script[2])) != "" {
			violations = append(violations, fmt.Sprintf("%s has an inline script element with content: %s", name, script[0]))
		}
		if scriptType, _ := attrValue(openingAttrs, "type"); scriptType != "module" {
			violations = append(violations, fmt.Sprintf("%s script type = %q, want module", name, scriptType))
		}
	}
	return violations
}

// TestWebFSIndexHasNoInlineCodeOrHandlers checks that index.html has no inline
// script, inline style, style attribute or event handler attribute.
func TestWebFSIndexHasNoInlineCodeOrHandlers(t *testing.T) {
	for _, violation := range inlineViolations(readIndex(t)) {
		t.Error(violation)
	}
}

// TestWebFSInlineDetectionUnquotedAttributes checks that unquoted and boolean event handler and style attributes are detected.
func TestWebFSInlineDetectionUnquotedAttributes(t *testing.T) {
	cases := []struct {
		name string
		html string
		want string
	}{
		{"unquoted event handler", `<!doctype html><a onclick=x>link</a>`, `event handler attribute "onclick"`},
		{"boolean event handler", `<!doctype html><a onclick>link</a>`, `event handler attribute "onclick"`},
		{"unquoted style", `<!doctype html><p style=color:red>text</p>`, "inline style attribute"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := strings.Join(inlineViolations([]byte(tc.html)), "\n")
			if !strings.Contains(violations, tc.want) {
				t.Errorf("inlineViolations = %q, want %q", violations, tc.want)
			}
		})
	}
}

// TestWebFSServePage checks that servePage serves index.html with the page
// headers, hands /api/v1/dashboard to the API handler and keeps headers on 404
// and 405 responses.
func TestWebFSServePage(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"projects":[]}`)
	})
	base := servePage(t, api)

	get := func(t *testing.T, method, path string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		body, err := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatalf("read %s %s response: %v", method, path, err)
		}
		if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'none'" {
			t.Errorf("%s %s Content-Security-Policy = %q", method, path, got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s %s X-Content-Type-Options = %q", method, path, got)
		}
		return resp, string(body)
	}

	resp, body := get(t, http.MethodGet, "/")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, `<section id="waiting"`) {
		t.Errorf("GET / body is not the dashboard page: %q", body)
	}

	resp, body = get(t, http.MethodGet, "/api/v1/dashboard")
	if resp.StatusCode != http.StatusOK || body != `{"projects":[]}` {
		t.Errorf("GET /api/v1/dashboard = %d %q, want 200 API response", resp.StatusCode, body)
	}

	replayPage := string(readReplayIndex(t))
	for _, path := range []string{"/replay/", "/replay"} {
		resp, body = get(t, http.MethodGet, path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", path, got)
		}
		if body != replayPage {
			t.Errorf("GET %s body is not the replay page: %q", path, body)
		}
	}

	for _, asset := range []string{"/replay/app.js", "/replay/style.css"} {
		resp, _ = get(t, http.MethodGet, asset)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", asset, resp.StatusCode)
		}
	}

	resp, _ = get(t, http.MethodGet, "/missing.js")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /missing.js status = %d, want 404", resp.StatusCode)
	}

	resp, _ = get(t, http.MethodPost, "/")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST / status = %d, want 405", resp.StatusCode)
	}

	for _, path := range []string{"/replay/", "/replay"} {
		resp, _ = get(t, http.MethodPost, path)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s status = %d, want 405", path, resp.StatusCode)
		}
	}
}

// TestWebFSSample checks that sample reads testdata/page/<name>.json.
func TestWebFSSample(t *testing.T) {
	dir := t.TempDir()
	pageDir := filepath.Join(dir, "testdata", "page")
	if err := os.MkdirAll(pageDir, 0o755); err != nil {
		t.Fatalf("mkdir testdata/page: %v", err)
	}
	const content = `{"projects":["owner/repo"]}`
	if err := os.WriteFile(filepath.Join(pageDir, "demo.json"), []byte(content), 0o644); err != nil {
		t.Fatalf("write demo.json: %v", err)
	}
	t.Chdir(dir)
	if got := string(sample(t, "demo")); got != content {
		t.Errorf("sample(demo) = %q, want %q", got, content)
	}
}

// TestPageHeadersOnStatusCodes checks that PageHeaders adds both headers on
// 200, 404 and 405 responses when installed as gin middleware.
func TestPageHeadersOnStatusCodes(t *testing.T) {
	engine := gin.New()
	engine.Use(PageHeaders)
	engine.HandleMethodNotAllowed = true
	engine.GET("/ok", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	cases := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{"200", http.MethodGet, "/ok", http.StatusOK},
		{"404", http.MethodGet, "/missing", http.StatusNotFound},
		{"405", http.MethodPost, "/ok", http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(tc.method, tc.path, nil)
			engine.ServeHTTP(recorder, request)
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.want)
			}
			if got := recorder.Header().Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'none'" {
				t.Errorf("Content-Security-Policy = %q", got)
			}
			if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}
		})
	}
}
