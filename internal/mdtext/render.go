package mdtext

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// RenderBlock renders any src as block HTML made only of p, br, ul, ol (with start), li, blockquote, pre, code, strong, em and
// a elements, with an href only for http and https targets; soft line breaks become br, raw HTML and HTML blocks are shown as
// escaped text, headings become paragraphs, and other links, horizontal rules and images are shown as their source. Blank text
// renders as the empty string. Safe for concurrent use.
func RenderBlock(src string) string {
	if strings.TrimSpace(src) == "" {
		return ""
	}
	source := []byte(src)
	var b bytes.Buffer
	if err := markdown.Renderer().Render(&b, source, parse(source)); err != nil {
		return "<p>" + escapeSource(src) + "</p>"
	}
	return strings.TrimRight(b.String(), "\n")
}

// RenderInline renders any src as inline HTML made only of br, code, strong, em and a elements. Text that parses as one
// paragraph or one line of HTML block renders as RenderBlock renders its content; any other structure renders as the escaped
// source with br at each line break. Blank text renders as the empty string. Safe for concurrent use.
func RenderInline(src string) string {
	if strings.TrimSpace(src) == "" {
		return ""
	}
	source := []byte(src)
	first := parse(source).FirstChild()
	if first == nil || first.NextSibling() != nil {
		return escapeSource(src)
	}
	switch n := first.(type) {
	case *ast.Paragraph:
		var b bytes.Buffer
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			if err := markdown.Renderer().Render(&b, source, c); err != nil {
				return escapeSource(src)
			}
		}
		return strings.TrimRight(b.String(), "\n")
	case *ast.HTMLBlock:
		if lines := htmlBlockLines(n, source); len(lines) == 1 {
			return string(util.EscapeHTML(lines[0]))
		}
	}
	return escapeSource(src)
}

func escapeSource(src string) string {
	return escapeText([]byte(strings.TrimRight(src, "\r\n")))
}

type nodeRenderer struct{}

func (nodeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, renderHeading)
	reg.Register(ast.KindThematicBreak, renderThematicBreak)
	reg.Register(ast.KindFencedCodeBlock, renderFencedCodeBlock)
	reg.Register(ast.KindHTMLBlock, renderHTMLBlock)
	reg.Register(ast.KindRawHTML, renderRawHTML)
	reg.Register(ast.KindLink, renderLink)
	reg.Register(ast.KindImage, renderImage)
	reg.Register(ast.KindAutoLink, renderAutoLink)
}

func renderHeading(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<p>")
	} else {
		_, _ = w.WriteString("</p>\n")
	}
	return ast.WalkContinue, nil
}

func renderThematicBreak(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<p>")
		_, _ = w.Write(util.EscapeHTML(sourceLine(source, n.Pos())))
		_, _ = w.WriteString("</p>\n")
	}
	return ast.WalkContinue, nil
}

func renderFencedCodeBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		_, _ = w.WriteString("</code></pre>\n")
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString("<pre><code>")
	for i := range n.Lines().Len() {
		line := n.Lines().At(i)
		_, _ = w.Write(util.EscapeHTML(line.Value(source)))
	}
	return ast.WalkContinue, nil
}

func renderHTMLBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n, ok := node.(*ast.HTMLBlock)
	if !ok || !entering {
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString("<p>")
	for i, line := range htmlBlockLines(n, source) {
		if i > 0 {
			_, _ = w.WriteString("<br>\n")
		}
		_, _ = w.Write(util.EscapeHTML(line))
	}
	_, _ = w.WriteString("</p>\n")
	return ast.WalkContinue, nil
}

func renderRawHTML(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if n, ok := node.(*ast.RawHTML); ok && entering {
		for i := range n.Segments.Len() {
			segment := n.Segments.At(i)
			_, _ = w.WriteString(escapeText(segment.Value(source)))
		}
	}
	return ast.WalkSkipChildren, nil
}

func renderLink(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n, ok := node.(*ast.Link)
	if !ok {
		return ast.WalkContinue, nil
	}
	switch {
	case isWebURL(n.Destination) && entering:
		_, _ = w.WriteString(`<a href="`)
		_, _ = w.Write(util.EscapeHTML(util.URLEscape(n.Destination, true)))
		_, _ = w.WriteString(`">`)
	case isWebURL(n.Destination):
		_, _ = w.WriteString("</a>")
	case entering:
		_ = w.WriteByte('[')
	default:
		_, _ = w.Write(linkTail(n.Destination, n.Title, n.Reference))
	}
	return ast.WalkContinue, nil
}

func renderImage(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n, ok := node.(*ast.Image)
	if !ok {
		return ast.WalkContinue, nil
	}
	if entering {
		_, _ = w.WriteString("![")
	} else {
		_, _ = w.Write(linkTail(n.Destination, n.Title, n.Reference))
	}
	return ast.WalkContinue, nil
}

func linkTail(dest, title []byte, ref *ast.ReferenceLink) []byte {
	var b bytes.Buffer
	switch {
	case ref == nil:
		b.WriteString("](")
		b.Write(dest)
		if len(title) > 0 {
			b.WriteString(` "`)
			b.Write(title)
			b.WriteString(`"`)
		}
		b.WriteString(")")
	case ref.Type == ast.ReferenceLinkFull:
		b.WriteString("][")
		b.Write(ref.Value)
		b.WriteString("]")
	case ref.Type == ast.ReferenceLinkCollapsed:
		b.WriteString("][]")
	default:
		b.WriteString("]")
	}
	return util.EscapeHTML(b.Bytes())
}

func renderAutoLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n, ok := node.(*ast.AutoLink)
	if !ok || !entering {
		return ast.WalkContinue, nil
	}
	label := n.Label(source)
	if n.AutoLinkType == ast.AutoLinkURL && isWebURL(label) {
		_, _ = w.WriteString(`<a href="`)
		_, _ = w.Write(util.EscapeHTML(util.URLEscape(label, false)))
		_, _ = w.WriteString(`">`)
		_, _ = w.Write(util.EscapeHTML(label))
		_, _ = w.WriteString("</a>")
	} else {
		_, _ = w.WriteString("&lt;")
		_, _ = w.Write(util.EscapeHTML(label))
		_, _ = w.WriteString("&gt;")
	}
	return ast.WalkContinue, nil
}
