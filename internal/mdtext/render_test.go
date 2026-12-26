package mdtext

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

type renderCase struct {
	name   string
	src    string
	block  string
	inline string
}

func renderCases() []renderCase {
	return []renderCase{
		{"blank", "  \n ", "", ""},
		{"html block", "<base>..<head> is the range", "<p>&lt;base&gt;..&lt;head&gt; is the range</p>", "&lt;base&gt;..&lt;head&gt; is the range"},
		{"raw html", "Compare <checkout>/tools", "<p>Compare &lt;checkout&gt;/tools</p>", "Compare &lt;checkout&gt;/tools"},
		{"script tag", "x <script>alert(1)</script>", "<p>x &lt;script&gt;alert(1)&lt;/script&gt;</p>", "x &lt;script&gt;alert(1)&lt;/script&gt;"},
		{"web link", "[ok](https://x)", `<p><a href="https://x">ok</a></p>`, `<a href="https://x">ok</a>`},
		{"link title dropped", `[ok](http://x "t")`, `<p><a href="http://x">ok</a></p>`, `<a href="http://x">ok</a>`},
		{"javascript link", "[bad](javascript:alert(1))", "<p>[bad](javascript:alert(1))</p>", "[bad](javascript:alert(1))"},
		{"relative link", "[rel](docs/a.md)", "<p>[rel](docs/a.md)</p>", "[rel](docs/a.md)"},
		{"web autolink", "<https://a.b>", `<p><a href="https://a.b">https://a.b</a></p>`, `<a href="https://a.b">https://a.b</a>`},
		{"mailto autolink", "<mailto:a@b.c>", "<p>&lt;mailto:a@b.c&gt;</p>", "&lt;mailto:a@b.c&gt;"},
		{"email autolink", "<a@b.c>", "<p>&lt;a@b.c&gt;</p>", "&lt;a@b.c&gt;"},
		{"javascript autolink", "<javascript:alert(1)>", "<p>&lt;javascript:alert(1)&gt;</p>", "&lt;javascript:alert(1)&gt;"},
		{"soft line break", "a\nb", "<p>a<br>\nb</p>", "a<br>\nb"},
		{"hard line break", "a  \nb", "<p>a<br>\nb</p>", "a<br>\nb"},
		{"heading", "# Title\n\nbody", "<p>Title</p>\n<p>body</p>", "# Title<br>\n<br>\nbody"},
		{"single heading", "# Title", "<p>Title</p>", "# Title"},
		{"horizontal rule", "a\n\n---\n\nb", "<p>a</p>\n<p>---</p>\n<p>b</p>", "a<br>\n<br>\n---<br>\n<br>\nb"},
		{"image", "![x](https://a.b/c.png)", "<p>![x](https://a.b/c.png)</p>", "![x](https://a.b/c.png)"},
		{"paragraphs", "one\n\ntwo <b>", "<p>one</p>\n<p>two &lt;b&gt;</p>", "one<br>\n<br>\ntwo &lt;b&gt;"},
		{"lists", "- a\n- b\n\n3. c", "<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n<ol start=\"3\">\n<li>c</li>\n</ol>", "- a<br>\n- b<br>\n<br>\n3. c"},
		{"blockquote", "> said **this**", "<blockquote>\n<p>said <strong>this</strong></p>\n</blockquote>", "&gt; said **this**"},
		{"fenced code", "```go\nx := <y>\n```", "<pre><code>x := &lt;y&gt;\n</code></pre>", "```go<br>\nx := &lt;y&gt;<br>\n```"},
		{"emphasis and code", "**b** *i* `<c>`", "<p><strong>b</strong> <em>i</em> <code>&lt;c&gt;</code></p>", "<strong>b</strong> <em>i</em> <code>&lt;c&gt;</code>"},
		{"html block lines", "<div>\na\n</div>", "<p>&lt;div&gt;<br>\na<br>\n&lt;/div&gt;</p>", "&lt;div&gt;<br>\na<br>\n&lt;/div&gt;"},
		{"reference link outside http", "[x][r]\n\n[r]: docs/a.md", "<p>[x][r]</p>", "[x][r]<br>\n<br>\n[r]: docs/a.md"},
	}
}

// TestRender checks the exact HTML both renderers give for raw HTML, links, line breaks, elements that writes reject and the inline fallback.
func TestRender(t *testing.T) {
	for _, tc := range renderCases() {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenderBlock(tc.src); got != tc.block {
				t.Errorf("RenderBlock(%q) = %q, want %q", tc.src, got, tc.block)
			}
			if got := RenderInline(tc.src); got != tc.inline {
				t.Errorf("RenderInline(%q) = %q, want %q", tc.src, got, tc.inline)
			}
		})
	}
}

var (
	tagPattern   = regexp.MustCompile(`<(/?)([a-z]+)((?: [a-z]+="[^"]*")*)>`)
	blockTags    = map[string]bool{"p": true, "br": true, "ul": true, "ol": true, "li": true, "blockquote": true, "pre": true, "code": true, "strong": true, "em": true, "a": true}
	inlineTags   = map[string]bool{"br": true, "code": true, "strong": true, "em": true, "a": true}
	startPattern = regexp.MustCompile(`^ start="[0-9]+"$`)
	hrefPattern  = regexp.MustCompile(`^ href="https?://[^"]+"$`)
)

func checkElements(out string, allowed map[string]bool) error {
	tags := tagPattern.FindAllStringSubmatch(out, -1)
	if strings.Count(out, "<") != len(tags) {
		return fmt.Errorf("markup outside the allowed elements in %q", out)
	}
	for _, tag := range tags {
		closing, name, attrs := tag[1] == "/", tag[2], tag[3]
		switch {
		case !allowed[name]:
			return fmt.Errorf("element %q is not allowed in %q", name, out)
		case attrs == "":
		case closing:
			return fmt.Errorf("closing tag %q has attributes", tag[0])
		case name == "ol" && startPattern.MatchString(attrs):
		case name == "a" && hrefPattern.MatchString(attrs):
		default:
			return fmt.Errorf("attributes %q are not allowed on %q", attrs, name)
		}
	}
	return nil
}

// TestRenderOutputElements checks that every rendered sample holds only the elements and attributes the interface lists.
func TestRenderOutputElements(t *testing.T) {
	var sources []string
	for _, tc := range renderCases() {
		sources = append(sources, tc.src)
	}
	for _, tc := range checkCases() {
		sources = append(sources, tc.src)
	}
	for _, src := range sources {
		if err := checkElements(RenderBlock(src), blockTags); err != nil {
			t.Errorf("RenderBlock: %v", err)
		}
		if err := checkElements(RenderInline(src), inlineTags); err != nil {
			t.Errorf("RenderInline: %v", err)
		}
	}
}
