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
// project navigation, the overview navigation, the eight homepage sections in
// display order and the four collapsible section headings.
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
	var statusCount, projectsNavCount, overviewNavCount int
	seenIDs := map[string]int{}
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
		seenIDs[id]++
		switch name {
		case "section":
			sections = append(sections, id)
		case "nav":
			switch id {
			case "projects":
				projectsNavCount++
			case "overview":
				overviewNavCount++
			}
		default:
			if id == "status" {
				statusCount++
			}
		}
	}
	wantSections := []string{"needs", "anomalies", "tasks", "units", "trains", "sessions", "decisions", "stats"}
	if !slices.Equal(sections, wantSections) {
		t.Errorf("section ids = %v, want %v", sections, wantSections)
	}
	for id, count := range seenIDs {
		if count != 1 {
			t.Errorf("element id %q is used %d times, want 1", id, count)
		}
	}
	if statusCount != 1 {
		t.Errorf("found %d elements with id status, want 1", statusCount)
	}
	if projectsNavCount != 1 {
		t.Errorf("found %d nav elements with id projects, want 1", projectsNavCount)
	}
	if overviewNavCount != 1 {
		t.Errorf("found %d nav elements with id overview, want 1", overviewNavCount)
	}
	root := parseHTMLDocument(t, index)
	bodies := root.findTag("body")
	if len(bodies) != 1 {
		t.Fatalf("found %d body elements, want 1", len(bodies))
	}
	body := bodies[0]
	if len(body.children) == 0 {
		t.Fatal("body has no skip link")
	}
	skipLink := body.children[0]
	if skipLink.tag != "a" || !skipLink.hasClass("skip-link") {
		class, _ := skipLink.attr("class")
		t.Errorf("body first element = <%s class=%q>, want skip link anchor", skipLink.tag, class)
	}
	requireAttr(t, ".skip-link", skipLink, "href", "#content")
	requireAttr(t, ".skip-link", skipLink, "data-focus-key", "skip-link")
	main := requireElementByID(t, root, "content")
	if main.tag != "main" {
		t.Errorf("#content tag = %q, want main", main.tag)
	}
	requireAttr(t, "#content", main, "tabindex", "-1")
	refreshGroups := root.findAll(func(node *htmlNode) bool { return node.hasClass("refresh-controls") })
	if len(refreshGroups) != 1 {
		t.Fatalf("found %d .refresh-controls groups, want 1", len(refreshGroups))
	}
	refreshGroup := refreshGroups[0]
	requireAttr(t, ".refresh-controls", refreshGroup, "role", "group")
	requireAttr(t, ".refresh-controls", refreshGroup, "aria-label", "Refresh controls")
	for _, control := range []struct {
		id   string
		text string
	}{
		{"refresh-toggle", "Pause refresh"},
		{"refresh-now", "Refresh now"},
		{"mark-viewed", "Mark as viewed"},
	} {
		button := requireElementByID(t, refreshGroup, control.id)
		if button.tag != "button" {
			t.Errorf("#%s tag = %q, want button", control.id, button.tag)
		}
		requireAttr(t, "#"+control.id, button, "type", "button")
		requireAttr(t, "#"+control.id, button, "data-focus-key", control.id)
		requireText(t, "#"+control.id, button, control.text)
	}
	marker := requireElementByID(t, refreshGroup, "changed-marker")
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
	statusLine := root.findAll(func(node *htmlNode) bool { return node.hasClass("status-line") })
	if len(statusLine) != 1 || len(statusLine[0].children) != 2 {
		t.Fatalf("status line = %+v, want one row with #status and #status-time", statusLine)
	}
	if id, _ := statusLine[0].children[0].attr("id"); id != "status" {
		t.Errorf("status line first child id = %q, want status", id)
	}
	if id, _ := statusLine[0].children[1].attr("id"); id != "status-time" {
		t.Errorf("status line second child id = %q, want status-time", id)
	}
	overview := requireElementByID(t, root, "overview")
	if overview.tag != "nav" {
		t.Errorf("#overview tag = %q, want nav", overview.tag)
	}
	if !overview.hasClass("overview") {
		t.Errorf("#overview should have class overview")
	}
	requireAttr(t, "#overview", overview, "aria-label", "Supervisor overview")
	if _, ok := overview.attr("hidden"); !ok {
		t.Error("#overview should carry hidden initially")
	}
	overviewItems := requireUniqueAttrElement(t, overview, "#overview items", "div", "class", "overview-items")
	if _, ok := overviewItems.attr("data-overview-items"); !ok {
		t.Error("#overview items container should carry data-overview-items")
	}
	if len(overviewItems.children) != 0 {
		t.Errorf("#overview items container has %d children initially, want 0", len(overviewItems.children))
	}
	collapsibleHeadings := map[string]string{
		"needs":     "Needs you",
		"anomalies": "Agent anomalies",
		"tasks":     "Tasks",
		"decisions": "Decisions",
	}
	for id, heading := range collapsibleHeadings {
		section := requireElementByID(t, root, id)
		toggle := requireUniqueAttrElement(t, section, "section "+id, "button", "class", "section-toggle")
		requireAttr(t, "section "+id+" toggle", toggle, "type", "button")
		requireAttr(t, "section "+id+" toggle", toggle, "aria-expanded", "false")
		requireAttr(t, "section "+id+" toggle", toggle, "aria-controls", id+"-body")
		requireAttr(t, "section "+id+" toggle", toggle, "data-focus-key", "section-toggle:"+id)
		label := requireUniqueAttrElement(t, toggle, "section "+id+" label", "span", "class", "section-toggle-label")
		requireText(t, "section "+id+" label", label, heading)
		count := requireUniqueAttrElement(t, toggle, "section "+id+" count", "span", "class", "section-count")
		if _, ok := count.attr("data-section-count"); !ok {
			t.Errorf("section %s count has no data-section-count", id)
		}
		requireText(t, "section "+id+" initial count", count, "")
	}
	toggles := root.findAll(func(node *htmlNode) bool {
		return node.tag == "button" && node.hasClass("section-toggle")
	})
	if len(toggles) != len(collapsibleHeadings) {
		t.Errorf("found %d .section-toggle buttons, want %d", len(toggles), len(collapsibleHeadings))
	}
	counts := root.findAll(func(node *htmlNode) bool {
		_, ok := node.attr("data-section-count")
		return ok
	})
	if len(counts) != len(collapsibleHeadings) {
		t.Errorf("found %d [data-section-count] nodes, want %d", len(counts), len(collapsibleHeadings))
	}
}

// TestWebFSIndexSectionHeadings checks that each section names its own h2 heading through aria-labelledby, that the four summary headings nest their toggle button and count span, and that #status has role status.
func TestWebFSIndexSectionHeadings(t *testing.T) {
	index := readIndex(t)
	root := parseHTMLDocument(t, index)
	sections := root.findTag("section")
	if len(sections) != 8 {
		t.Fatalf("found %d sections, want 8", len(sections))
	}
	wantHeadings := map[string]string{
		"needs":     "Needs you",
		"anomalies": "Agent anomalies",
		"tasks":     "Tasks",
		"units":     "Units",
		"trains":    "Trains",
		"sessions":  "Sessions",
		"decisions": "Decisions",
		"stats":     "Statistics",
	}
	collapsible := map[string]bool{"needs": true, "anomalies": true, "tasks": true, "decisions": true}
	headingIDs := map[string]bool{}
	for _, section := range sections {
		id, _ := section.attr("id")
		labelledBy, ok := section.attr("aria-labelledby")
		if !ok || strings.TrimSpace(labelledBy) == "" {
			t.Errorf("section %q has no aria-labelledby", id)
			continue
		}
		var headings []*htmlNode
		var bodies []*htmlNode
		for _, child := range section.children {
			if child.tag == "h2" {
				headings = append(headings, child)
			}
			if _, isBody := child.attr("data-section-body"); isBody {
				bodies = append(bodies, child)
			}
		}
		if len(headings) != 1 {
			t.Errorf("section %q has %d h2 headings, want 1", id, len(headings))
			continue
		}
		if len(bodies) != 1 {
			t.Errorf("section %q has %d direct [data-section-body] elements, want 1", id, len(bodies))
			continue
		}
		heading := headings[0]
		body := bodies[0]
		headingID, ok := heading.attr("id")
		if !ok || headingID != labelledBy {
			t.Errorf("section %q aria-labelledby = %q, h2 id = %q", id, labelledBy, headingID)
		}
		if headingID == "" {
			t.Errorf("section %q h2 has no id", id)
		} else if headingIDs[headingID] {
			t.Errorf("heading id %q is used more than once", headingID)
		}
		headingIDs[headingID] = true
		want, known := wantHeadings[id]
		if got := heading.fullText(); got == "" {
			t.Errorf("section %q h2 heading is empty", id)
		} else if known && got != want {
			t.Errorf("section %q h2 heading = %q, want %q", id, got, want)
		}
		if collapsible[id] {
			if len(heading.children) != 1 || heading.children[0].tag != "button" {
				t.Errorf("section %q h2 has %d element children, want one button", id, len(heading.children))
				continue
			}
			toggle := heading.children[0]
			if !toggle.hasClass("section-toggle") {
				class, _ := toggle.attr("class")
				t.Errorf("section %q heading button class = %q, want section-toggle", id, class)
			}
			requireAttr(t, "section "+id+" toggle", toggle, "type", "button")
			requireAttr(t, "section "+id+" toggle", toggle, "aria-expanded", "false")
			controls, _ := toggle.attr("aria-controls")
			if controls != id+"-body" {
				t.Errorf("section %q toggle aria-controls = %q, want %q", id, controls, id+"-body")
			}
			var label, count *htmlNode
			for _, child := range toggle.children {
				if child.tag != "span" {
					continue
				}
				if child.hasClass("section-toggle-label") {
					label = child
				}
				if child.hasClass("section-count") {
					count = child
				}
			}
			if label == nil {
				t.Errorf("section %q toggle has no .section-toggle-label", id)
			} else if known {
				requireText(t, "section "+id+" label", label, want)
			}
			if count == nil {
				t.Errorf("section %q toggle has no .section-count", id)
			} else {
				if _, ok := count.attr("data-section-count"); !ok {
					t.Errorf("section %q count has no data-section-count", id)
				}
				requireText(t, "section "+id+" initial count", count, "")
			}
			if bodyID, ok := body.attr("id"); !ok || bodyID != controls {
				t.Errorf("section %q body id = %q, want %q", id, bodyID, controls)
			}
			if _, ok := body.attr("hidden"); !ok {
				t.Errorf("section %q body should carry hidden", id)
			}
		} else {
			if len(heading.children) != 0 {
				t.Errorf("section %q h2 has %d element children, want none", id, len(heading.children))
			}
			if n := len(section.findAll(func(node *htmlNode) bool { return node.hasClass("section-toggle") })); n != 0 {
				t.Errorf("section %q has %d .section-toggle controls, want 0", id, n)
			}
			if _, hidden := body.attr("hidden"); hidden {
				t.Errorf("section %q body should stay visible", id)
			}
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

// TestWebFSIndexReferences checks that index.html references only the skip
// target, app.js, the favicon, the replay page and style.css at the WebFS root
// and points to no other address.
func TestWebFSIndexReferences(t *testing.T) {
	index := readIndex(t)
	refs := pageReferences(index)
	want := []string{"#content", "/app.js", "/favicon.ico", "/replay/", "/style.css"}
	if !slices.Equal(refs, want) {
		t.Errorf("index.html references = %v, want %v", refs, want)
	}
	for _, ref := range refs {
		if ref == "#content" {
			continue
		}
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
		if strings.HasPrefix(ref, "#") {
			continue
		}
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
	if key, _ := attrValue(attrs, "data-focus-key"); key != "replay-link" {
		t.Errorf("#replay-link data-focus-key = %q, want replay-link", key)
	}
	linkAt := strings.Index(index, match[0])
	navAt := strings.Index(index, `<nav id="projects"`)
	mainAt := strings.Index(index, "<main")
	if navAt < 0 || mainAt < 0 || linkAt < 0 || linkAt > navAt || linkAt > mainAt {
		t.Errorf("#replay-link position = %d, want before nav at %d and main at %d", linkAt, navAt, mainAt)
	}
}

var htmlTokenRE = regexp.MustCompile(`(?is)<!--.*?-->|<![^>]*>|<\s*(/?)\s*([a-z][a-z0-9-]*)\b([^>]*)>`)

var voidHTMLTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

type htmlNode struct {
	tag      string
	attrs    []htmlAttr
	text     string
	children []*htmlNode
}

func parseHTMLDocument(t *testing.T, data []byte) *htmlNode {
	t.Helper()
	root := &htmlNode{tag: "#document"}
	stack := []*htmlNode{root}
	source := string(data)
	previous := 0
	for _, match := range htmlTokenRE.FindAllStringSubmatchIndex(source, -1) {
		if match[0] > previous {
			stack[len(stack)-1].text += html.UnescapeString(source[previous:match[0]])
		}
		token := source[match[0]:match[1]]
		previous = match[1]
		if strings.HasPrefix(token, "<!--") || strings.HasPrefix(token, "<!") {
			continue
		}
		closing := source[match[2]:match[3]] == "/"
		name := strings.ToLower(source[match[4]:match[5]])
		if closing {
			if len(stack) == 1 || stack[len(stack)-1].tag != name {
				t.Fatalf("unexpected closing tag %s", token)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		node := &htmlNode{tag: name, attrs: tagAttrs(token)}
		parent := stack[len(stack)-1]
		parent.children = append(parent.children, node)
		selfClosing := strings.HasSuffix(strings.TrimSpace(strings.TrimSuffix(token, ">")), "/")
		if !voidHTMLTags[name] && !selfClosing {
			stack = append(stack, node)
		}
	}
	if previous < len(source) {
		stack[len(stack)-1].text += html.UnescapeString(source[previous:])
	}
	if len(stack) != 1 {
		t.Fatalf("found %d unclosed HTML elements", len(stack)-1)
	}
	return root
}

func (n *htmlNode) attr(name string) (string, bool) {
	return attrValue(n.attrs, name)
}

func (n *htmlNode) hasClass(class string) bool {
	value, ok := n.attr("class")
	if !ok {
		return false
	}
	return slices.Contains(strings.Fields(value), class)
}

func (n *htmlNode) findAll(match func(*htmlNode) bool) []*htmlNode {
	var found []*htmlNode
	for _, child := range n.children {
		if match(child) {
			found = append(found, child)
		}
		found = append(found, child.findAll(match)...)
	}
	return found
}

func (n *htmlNode) findTag(tag string) []*htmlNode {
	return n.findAll(func(node *htmlNode) bool { return node.tag == tag })
}

func (n *htmlNode) fullText() string {
	var builder strings.Builder
	builder.WriteString(n.text)
	for _, child := range n.children {
		builder.WriteString(child.fullText())
	}
	return strings.TrimSpace(builder.String())
}

func findElementsByAttr(scope *htmlNode, tag, attr, value string) []*htmlNode {
	return scope.findAll(func(node *htmlNode) bool {
		if node.tag != tag {
			return false
		}
		got, ok := node.attr(attr)
		return ok && got == value
	})
}

func requireElementByID(t *testing.T, root *htmlNode, id string) *htmlNode {
	t.Helper()
	matches := root.findAll(func(node *htmlNode) bool {
		got, ok := node.attr("id")
		return ok && got == id
	})
	if len(matches) != 1 {
		t.Fatalf("found %d elements with id %q, want 1", len(matches), id)
	}
	return matches[0]
}

func requireUniqueAttrElement(t *testing.T, scope *htmlNode, label, tag, attr, value string) *htmlNode {
	t.Helper()
	matches := findElementsByAttr(scope, tag, attr, value)
	if len(matches) != 1 {
		t.Fatalf("%s: found %d elements with %s=%q, want 1", label, len(matches), attr, value)
	}
	return matches[0]
}

func requireText(t *testing.T, label string, node *htmlNode, want string) {
	t.Helper()
	if got := node.fullText(); got != want {
		t.Errorf("%s text = %q, want %q", label, got, want)
	}
}

func requireAttr(t *testing.T, label string, node *htmlNode, name, want string) {
	t.Helper()
	got, ok := node.attr(name)
	if !ok {
		t.Errorf("%s has no %s attribute", label, name)
		return
	}
	if got != want {
		t.Errorf("%s %s = %q, want %q", label, name, got, want)
	}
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

	getWith := func(t *testing.T, client *http.Client, method, path string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := client.Do(req)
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
	get := func(t *testing.T, method, path string) (*http.Response, string) {
		t.Helper()
		return getWith(t, http.DefaultClient, method, path)
	}

	resp, body := get(t, http.MethodGet, "/")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, `<section id="needs"`) {
		t.Errorf("GET / body is not the dashboard page: %q", body)
	}

	resp, body = get(t, http.MethodGet, "/favicon.ico")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /favicon.ico status = %d, want 200", resp.StatusCode)
	}
	if body == "" {
		t.Error("GET /favicon.ico returned an empty body")
	}

	resp, body = get(t, http.MethodGet, "/api/v1/dashboard")
	if resp.StatusCode != http.StatusOK || body != `{"projects":[]}` {
		t.Errorf("GET /api/v1/dashboard = %d %q, want 200 API response", resp.StatusCode, body)
	}

	replayPage := string(readReplayIndex(t))
	resp, body = get(t, http.MethodGet, "/replay/")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /replay/ status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET /replay/ Cache-Control = %q, want no-cache", got)
	}
	if body != replayPage {
		t.Errorf("GET /replay/ body is not the replay page: %q", body)
	}

	// The default client follows the redirect from /replay to the replay page,
	// matching browser and bookmark behavior.
	resp, body = get(t, http.MethodGet, "/replay")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /replay (following redirect) status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET /replay (following redirect) Cache-Control = %q, want no-cache", got)
	}
	if body != replayPage {
		t.Errorf("GET /replay (following redirect) body is not the replay page: %q", body)
	}

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, body = getWith(t, noRedirect, http.MethodGet, "/replay")
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("GET /replay status = %d, want 301", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/replay/" {
		t.Errorf("GET /replay Location = %q, want /replay/", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("GET /replay Cache-Control = %q, want no-cache", got)
	}
	if body != "" {
		t.Errorf("GET /replay body = %q, want empty", body)
	}

	resp, _ = getWith(t, noRedirect, http.MethodGet, "/replay?project=example%2Fapp")
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("GET /replay?project=example%%2Fapp status = %d, want 301", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/replay/?project=example%2Fapp" {
		t.Errorf("GET /replay?project=example%%2Fapp Location = %q, want /replay/?project=example%%2Fapp", got)
	}

	// servePage registers GET only, so HEAD /replay is covered by calling
	// serveReplayPage directly.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodHead, "/replay", nil)
	if !serveReplayPage(recorder, request) {
		t.Fatal("serveReplayPage did not handle HEAD /replay")
	}
	if recorder.Code != http.StatusMovedPermanently {
		t.Errorf("HEAD /replay status = %d, want 301", recorder.Code)
	}
	if got := recorder.Header().Get("Location"); got != "/replay/" {
		t.Errorf("HEAD /replay Location = %q, want /replay/", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("HEAD /replay Cache-Control = %q, want no-cache", got)
	}
	if recorder.Body.Len() != 0 {
		t.Errorf("HEAD /replay body = %q, want empty", recorder.Body.String())
	}

	for _, asset := range []string{"/app.js", "/render.js", "/trend.js", "/trains.js", "/style.css", "/replay/app.js", "/replay/replay.css"} {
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
