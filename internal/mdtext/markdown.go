package mdtext

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// A node renderer with a priority number below the default HTML renderer's 1000 registers last and replaces it.
var markdown = goldmark.New(goldmark.WithRendererOptions(
	html.WithHardWraps(),
	renderer.WithNodeRenderers(util.Prioritized(nodeRenderer{}, 100)),
))

var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func parse(source []byte) ast.Node {
	return markdown.Parser().Parse(text.NewReader(source))
}

func isWebURL(dest []byte) bool {
	for _, scheme := range []string{"http://", "https://"} {
		if len(dest) > len(scheme) && bytes.HasPrefix(dest, []byte(scheme)) {
			return true
		}
	}
	return false
}

func trimEOL(line []byte) []byte {
	return bytes.TrimRight(line, "\r\n")
}

func lineOf(source []byte, n ast.Node) int {
	pos := 0
	for m := n; m != nil; m = m.Parent() {
		if p := m.Pos(); p >= 0 {
			pos = p
			break
		}
	}
	head := source[:min(pos, len(source))]
	return 1 + bytes.Count(head, []byte("\n")) + bytes.Count(head, []byte("\r")) - bytes.Count(head, []byte("\r\n"))
}

func sourceLine(source []byte, pos int) []byte {
	if pos < 0 || pos > len(source) {
		return nil
	}
	line := source[pos:]
	if i := bytes.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	return bytes.TrimRight(line, " \t")
}

func htmlBlockLines(n *ast.HTMLBlock, source []byte) [][]byte {
	lines := make([][]byte, 0, n.Lines().Len()+1)
	for i := range n.Lines().Len() {
		line := n.Lines().At(i)
		lines = append(lines, trimEOL(line.Value(source)))
	}
	if n.HasClosure() {
		lines = append(lines, trimEOL(n.ClosureLine.Value(source)))
	}
	return lines
}

func linesLength(lines *text.Segments, source []byte) int {
	total := 0
	for i := range lines.Len() {
		line := lines.At(i)
		total += utf8.RuneCount(trimEOL(line.Value(source)))
	}
	return total
}

func blockLength(n ast.Node, source []byte) int {
	h, ok := n.(*ast.HTMLBlock)
	if !ok {
		return linesLength(n.Lines(), source)
	}
	total := 0
	for _, line := range htmlBlockLines(h, source) {
		total += utf8.RuneCount(line)
	}
	return total
}

func itemLength(item ast.Node, source []byte) int {
	total := 0
	for c := item.FirstChild(); c != nil; c = c.NextSibling() {
		switch c.Kind() {
		case ast.KindParagraph, ast.KindTextBlock, ast.KindHTMLBlock:
			total += blockLength(c, source)
		}
	}
	return total
}

func escapeText(v []byte) string {
	lines := strings.Split(lineBreaks.Replace(string(v)), "\n")
	for i, line := range lines {
		lines[i] = string(util.EscapeHTML([]byte(line)))
	}
	return strings.Join(lines, "<br>\n")
}
