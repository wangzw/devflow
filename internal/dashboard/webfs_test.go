package dashboard

import (
	"fmt"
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
	if !ok || lang != "zh-CN" {
		t.Errorf("html lang = %q, want zh-CN", lang)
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

// TestWebFSIndexReferences checks that index.html references only app.js and
// style.css at the WebFS root and points to no other address.
func TestWebFSIndexReferences(t *testing.T) {
	index := readIndex(t)
	refs := pageReferences(index)
	want := []string{"/app.js", "/style.css"}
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

func inlineViolations(index []byte) []string {
	var violations []string
	for _, tag := range tagRE.FindAllString(string(index), -1) {
		if isClosingTag(tag) {
			continue
		}
		name := tagName(tag)
		if name == "style" {
			violations = append(violations, fmt.Sprintf("index.html has a style element: %s", tag))
		}
		for _, attr := range tagAttrs(tag) {
			if attr.name == "style" {
				violations = append(violations, fmt.Sprintf("index.html has an inline style attribute: %s", tag))
			}
			if strings.HasPrefix(attr.name, "on") {
				violations = append(violations, fmt.Sprintf("index.html has an event handler attribute %q: %s", attr.name, tag))
			}
		}
	}

	opens := openScript.FindAllString(string(index), -1)
	scripts := scriptRE.FindAllSubmatch(index, -1)
	if len(opens) != len(scripts) {
		violations = append(violations, fmt.Sprintf("index.html has %d script start tags and %d closed script elements", len(opens), len(scripts)))
	}
	for _, script := range scripts {
		openingAttrs := tagAttrs("<script" + string(script[1]) + ">")
		if _, ok := attrValue(openingAttrs, "src"); !ok {
			violations = append(violations, fmt.Sprintf("inline script element has no src: %s", script[0]))
		}
		if strings.TrimSpace(string(script[2])) != "" {
			violations = append(violations, fmt.Sprintf("inline script element has content: %s", script[0]))
		}
		if scriptType, _ := attrValue(openingAttrs, "type"); scriptType != "module" {
			violations = append(violations, fmt.Sprintf("script type = %q, want module", scriptType))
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
	if !strings.Contains(body, `<html lang="zh-CN">`) || !strings.Contains(body, `<section id="waiting"`) {
		t.Errorf("GET / body is not the dashboard page: %q", body)
	}

	resp, body = get(t, http.MethodGet, "/api/v1/dashboard")
	if resp.StatusCode != http.StatusOK || body != `{"projects":[]}` {
		t.Errorf("GET /api/v1/dashboard = %d %q, want 200 API response", resp.StatusCode, body)
	}

	resp, _ = get(t, http.MethodGet, "/missing.js")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /missing.js status = %d, want 404", resp.StatusCode)
	}

	resp, _ = get(t, http.MethodPost, "/")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST / status = %d, want 405", resp.StatusCode)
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
