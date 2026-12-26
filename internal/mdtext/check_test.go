package mdtext

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

func chars(n int) string { return strings.Repeat("a", n) }

func wide(n int) string { return strings.Repeat("\u5b57", n) }

func blockText(n int) string {
	var b strings.Builder
	left := n
	for left > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
			left -= 2
		}
		k := min(left, 300)
		b.WriteString(chars(k))
		left -= k
	}
	return b.String()
}

type checkCase struct {
	name string
	spec Spec
	path string
	src  string
	want string
}

func checkCases() []checkCase {
	const notOneParagraph = "question: must be one paragraph of inline Markdown; "
	cases := []checkCase{
		{"paragraph at limit", Context, "context", wide(400), ""},
		{"paragraph over limit", Context, "context", "intro\n\n" + chars(401), "context: paragraph 2 (line 3) is 401 characters, at most 400"},
		{"paragraph lines summed", Context, "context", chars(200) + "\n" + chars(200), ""},
		{"paragraph lines summed over limit", Context, "context", chars(201) + "\n" + chars(200), "context: paragraph 1 (line 1) is 401 characters, at most 400"},
		{"quoted paragraph at limit", Context, "context", "> " + chars(400), ""},
		{"quoted paragraph over limit", Context, "context", "> " + chars(401), "context: paragraph 1 (line 1) is 401 characters, at most 400"},
		{"html block at limit", Context, "context", "<div> " + chars(394), ""},
		{"html block over limit", Context, "context", "<div> " + chars(395), "context: paragraph 1 (line 1) is 401 characters, at most 400"},
		{"list item at limit", Context, "context", "- " + chars(300), ""},
		{"list item over limit", Context, "context", "- a\n- b\n- " + chars(301), "context: item 3 of list 1 (line 3) is 301 characters, at most 300"},
		{"nested list item measured apart", Context, "context", "- " + chars(200) + "\n  - " + chars(200), ""},
		{"item paragraphs summed", Context, "context", "- " + chars(150) + "\n\n  " + chars(151), "context: item 1 of list 1 (line 1) is 301 characters, at most 300"},
		{"list at limit", Context, "context", strings.Repeat("- a\n", 10), ""},
		{"list over limit", Note, "note", strings.Repeat("- a\n", 11), "note: list 1 has 11 items, at most 10"},
		{"lists numbered in order", Context, "context", "- a\n\npara\n\n- " + chars(301), "context: item 1 of list 2 (line 5) is 301 characters, at most 300"},
		{"ordered list starts anywhere", Context, "context", "7. seven\n8. eight", ""},
		{"code block at limit", Context, "context", "```\n" + chars(200) + "\n" + chars(200) + "\n```", ""},
		{"fenced code block over limit", Context, "context", "text\n\n```sh\n" + chars(401) + "\n```", "context: code block 1 (line 3) is 401 characters, at most 400"},
		{"indented code block over limit", Context, "context", "    " + chars(401), "context: code block 1 (line 1) is 401 characters, at most 400"},

		{"context at limit", Context, "context", blockText(1500), ""},
		{"context over limit", Context, "context", blockText(1501), "context: 1,501 characters, at most 1,500"},
		{"recommendation at limit", Recommendation, "recommendation", blockText(600), ""},
		{"recommendation over limit", Recommendation, "recommendation", blockText(601), "recommendation: 601 characters, at most 600"},
		{"resolution at limit", Resolution, "resolution", blockText(1000), ""},
		{"resolution over limit", Resolution, "resolution", blockText(1001), "resolution: 1,001 characters, at most 1,000"},
		{"choice at limit", Choice, "choice", blockText(1000), ""},
		{"choice over limit", Choice, "choice", blockText(1001), "choice: 1,001 characters, at most 1,000"},
		{"decision reason at limit", DecisionReason, "reason", blockText(800), ""},
		{"decision reason over limit", DecisionReason, "reason", blockText(801), "reason: 801 characters, at most 800"},
		{"note at limit", Note, "note", blockText(1500), ""},
		{"note over limit", Note, "note", blockText(1501), "note: 1,501 characters, at most 1,500"},

		{"heading", Context, "context", "intro\n\n# Title", "context: heading (line 3) is not allowed"},
		{"setext heading", Context, "context", "Title\n=====", "context: heading (line 1) is not allowed"},
		{"horizontal rule", Context, "context", "a\n\n---\n\nb", "context: horizontal rule (line 3) is not allowed"},
		{"image", Context, "context", "see\n![x](https://a.b/c.png)", "context: image (line 2) is not allowed"},
		{"link reference definition", Context, "context", "a\n\n[1]: https://x", "context: link reference definition (line 3) is not allowed"},
		{"one blockquote", Context, "context", "> a\n> b", ""},
		{"nested blockquote", Context, "context", "> a\n>\n> > b", "context: nested blockquote (line 3) is not allowed"},
		{"two-level list", Context, "context", "- a\n  - b", ""},
		{"third-level list", Context, "context", "- a\n  - b\n    - c", "context: third-level list (line 3) is not allowed"},
		{"relative link", Note, "note", "a\n[rel](docs/a.md)", "note: link (line 2) must point to http or https; write a path as inline code"},
		{"javascript link", Context, "context", "[bad](javascript:alert(1))", "context: link (line 1) must point to http or https; write a path as inline code"},
		{"mailto autolink", Context, "context", "<mailto:a@b.c>", "context: link (line 1) must point to http or https; write a path as inline code"},
		{"email autolink", Context, "context", "<a@b.c>", "context: link (line 1) must point to http or https; write a path as inline code"},
		{"allowed block elements", Context, "context", "Some **bold**, *italic* and `code`.\n\n- one\n- two\n\n1. first\n2. second\n\n> quoted\n\n```\ncode\n```\n\nSee [ok](https://x), <https://a.b> and <base>..<head>.", ""},
		{"html block of placeholders", Context, "context", "<base>..<head> is the range", ""},
		{"soft and hard breaks", Context, "context", "a\nb  \nc\\\nd", ""},
		{"first problem only", Context, "context", "# h\n\n---", "context: heading (line 1) is not allowed"},
		{"crlf line numbers", Context, "context", "a\r\n\r\n# h", "context: heading (line 3) is not allowed"},

		{"question at limit", Question, "question", wide(200), ""},
		{"question over limit", Question, "question", chars(201), "question: 201 characters, at most 200"},
		{"option at limit", Option, "option 2 (options[1])", chars(120), ""},
		{"option over limit", Option, "option 2 (options[1])", chars(121), "option 2 (options[1]): 121 characters, at most 120"},
		{"event reason at limit", EventReason, "reason", chars(200), ""},
		{"event reason over limit", EventReason, "reason", chars(201), "reason: 201 characters, at most 200"},
		{"wait reason at limit", WaitReason, "reason", chars(200), ""},
		{"wait reason over limit", WaitReason, "reason", chars(201), "reason: 201 characters, at most 200"},
		{"dismiss reason at limit", DismissReason, "reason", chars(400), ""},
		{"dismiss reason over limit", DismissReason, "reason", chars(401), "reason: 401 characters, at most 400"},
		{"undo at limit", Undo, "undo", chars(200), ""},
		{"undo over limit", Undo, "undo", chars(201), "undo: 201 characters, at most 200"},
		{"why at limit", Why, "why", chars(300), ""},
		{"why over limit", Why, "why", chars(301), "why: 301 characters, at most 300"},
		{"inline newline", Question, "question", "a\nb", "question: must be one line"},
		{"inline carriage return", Question, "question", "a\rb", "question: must be one line"},
		{"inline ordered list", Question, "question", "1. foo", notOneParagraph + `it is read as a list because it starts with "1. "; write "1\. " to keep it as text`},
		{"inline bullet list", Question, "question", "- foo", notOneParagraph + `it is read as a list because it starts with "- "; write "\- " to keep it as text`},
		{"inline quote", Question, "question", "> foo", notOneParagraph + `it is read as a quote because it starts with "> "; write "\> " to keep it as text`},
		{"inline heading", Question, "question", "# foo", notOneParagraph + `it is read as a heading because it starts with "# "; write "\# " to keep it as text`},
		{"inline indented code", Question, "question", "    foo", notOneParagraph + "it is read as a code block because it starts with four spaces; remove the leading spaces"},
		{"inline link reference definition", Question, "question", "[WIP]: foo", notOneParagraph + `it is read as a link reference definition because it starts with "[WIP]:"; write "\[WIP]:" to keep it as text`},
		{"inline horizontal rule", Question, "question", "***", notOneParagraph + `it is read as a horizontal rule; put "\" before its first character to keep it as text`},
		{"escaped ordered list", Question, "question", `1\. foo`, ""},
		{"escaped bullet list", Question, "question", `\- foo`, ""},
		{"escaped quote", Question, "question", `\> foo`, ""},
		{"escaped heading", Question, "question", `\# foo`, ""},
		{"escaped link reference definition", Question, "question", `\[WIP]: foo`, ""},
		{"inline html block", Question, "question", "<base>..<head> is the range", ""},
		{"inline raw html", Question, "question", "Compare <checkout>/tools", ""},
		{"inline elements", Question, "question", "**a** *b* `c` [ok](https://x) <https://a.b>", ""},
		{"inline relative link", Question, "question", "[rel](docs/a.md)", "question: link must point to http or https; write a path as inline code"},
		{"inline mailto autolink", Question, "question", "<mailto:a@b.c>", "question: link must point to http or https; write a path as inline code"},
		{"inline image", Question, "question", "![x](https://a.b/c.png)", "question: image is not allowed"},

		{"title at limit", Title, "item 1 (items[0]) title", wide(80), ""},
		{"title over limit", Title, "item 1 (items[0]) title", chars(81), "item 1 (items[0]) title: 81 characters, at most 80"},
		{"title with list marker", Title, "item 1 (items[0]) title", "1. foo", ""},
		{"title with heading marker", Title, "item 1 (items[0]) title", "# foo", ""},
		{"title with backticks", Title, "item 1 (items[0]) title", "rename `ledger.show`", ""},
		{"title with newline", Title, "item 1 (items[0]) title", "a\nb", "item 1 (items[0]) title: must be one line"},

		{"blank block", Context, "context", "  \n\t", ""},
		{"blank inline", Question, "question", "   ", ""},
		{"blank title", Title, "title", "  ", ""},
	}
	return cases
}

func assertDetail(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("error = %v, want nil", err)
		}
		return
	}
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error = %v, want %s with detail %q", err, apperr.InvalidArgument, want)
	}
	if ae.Code != apperr.InvalidArgument || ae.Detail != want {
		t.Fatalf("error = %s %q, want %s %q", ae.Code, ae.Detail, apperr.InvalidArgument, want)
	}
}

// TestCheck checks that each rule accepts a value right at its limit and rejects one beyond it or with a forbidden element, naming the part.
func TestCheck(t *testing.T) {
	for _, tc := range checkCases() {
		t.Run(tc.name, func(t *testing.T) {
			assertDetail(t, tc.spec.Check(tc.path, tc.src), tc.want)
		})
	}
}

// TestCheckStructure checks that the structure check keeps the element rules and drops every length and count limit.
func TestCheckStructure(t *testing.T) {
	cases := []checkCase{
		{"long paragraph", Context, "context", chars(2000), ""},
		{"long list", Context, "context", strings.Repeat("- "+chars(350)+"\n", 11), ""},
		{"long code block", Context, "context", "```\n" + chars(500) + "\n```", ""},
		{"heading", Context, "context", "# h", "context: heading (line 1) is not allowed"},
		{"relative link", Note, "note", "[rel](docs/a.md)", "note: link (line 1) must point to http or https; write a path as inline code"},
		{"long question", Question, "question", chars(500), ""},
		{"question newline", Question, "question", "a\nb", "question: must be one line"},
		{"question list", Question, "question", "- foo", `question: must be one paragraph of inline Markdown; it is read as a list because it starts with "- "; write "\- " to keep it as text`},
		{"long title", Title, "title", chars(100), ""},
		{"title newline", Title, "title", "a\nb", "title: must be one line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertDetail(t, tc.spec.CheckStructure(tc.path, tc.src), tc.want)
		})
	}
}

func readSample(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(data), "\n")
}

// TestCheckSamples checks real ledger text: a 715-character background in one paragraph, one split into three paragraphs and an offline question with a list.
func TestCheckSamples(t *testing.T) {
	cases := []struct {
		file, want string
	}{
		{"context-one-paragraph.md", "context: paragraph 1 (line 1) is 715 characters, at most 400"},
		{"context-three-paragraphs.md", "context: paragraph 3 (line 5) is 412 characters, at most 400"},
		{"offline-question-context.md", "context: paragraph 1 (line 1) is 403 characters, at most 400"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			src := readSample(t, tc.file)
			assertDetail(t, Context.Check("context", src), tc.want)
			assertDetail(t, Context.CheckStructure("context", src), "")
		})
	}
}
