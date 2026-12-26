package mdtext

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	notAllowed = "is not allowed"
	webOnly    = "must point to http or https; write a path as inline code"
)

func (s Spec) check(path, src string, limits bool) error {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	if n := utf8.RuneCountInString(src); limits && n > s.max {
		return invalid(path, "%s characters, at most %s", count(n), count(s.max))
	}
	if s.kind != Block && strings.ContainsAny(src, "\r\n") {
		return invalid(path, "must be one line")
	}
	switch s.kind {
	case Plain:
		return nil
	case Inline:
		return checkInline(path, src)
	default:
		return checkBlock(path, src, limits)
	}
}

func invalid(path, format string, args ...any) error {
	return apperr.New(apperr.InvalidArgument, "%s: %s", path, fmt.Sprintf(format, args...))
}

func count(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func forbidden(n ast.Node, source []byte) (element, problem string) {
	switch n := n.(type) {
	case *ast.Heading:
		return "heading", notAllowed
	case *ast.ThematicBreak:
		return "horizontal rule", notAllowed
	case *ast.LinkReferenceDefinition:
		return "link reference definition", notAllowed
	case *ast.Image:
		return "image", notAllowed
	case *ast.Link:
		if !isWebURL(n.Destination) {
			return "link", webOnly
		}
	case *ast.AutoLink:
		if n.AutoLinkType != ast.AutoLinkURL || !isWebURL(n.Label(source)) {
			return "link", webOnly
		}
	}
	return "", ""
}

func checkInline(path, src string) error {
	source := []byte(src)
	first := parse(source).FirstChild()
	if first == nil || first.NextSibling() != nil || (first.Kind() != ast.KindParagraph && first.Kind() != ast.KindHTMLBlock) {
		return invalid(path, "must be one paragraph of inline Markdown; %s", readAs(first, src))
	}
	return ast.Walk(first, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if element, problem := forbidden(n, source); entering && element != "" {
			return ast.WalkStop, invalid(path, "%s %s", element, problem)
		}
		return ast.WalkContinue, nil
	})
}

func readAs(n ast.Node, src string) string {
	s := strings.TrimLeft(src, " ")
	kind := ast.KindDocument
	if n != nil {
		kind = n.Kind()
	}
	switch kind {
	case ast.KindList:
		digits := len(s) - len(strings.TrimLeft(s, "0123456789"))
		return keepAsText("a list", s, digits, digits+1, true)
	case ast.KindBlockquote:
		return keepAsText("a quote", s, 0, 1, true)
	case ast.KindHeading:
		return keepAsText("a heading", s, 0, len(s)-len(strings.TrimLeft(s, "#")), true)
	case ast.KindCodeBlock:
		return "it is read as a code block because it starts with four spaces; remove the leading spaces"
	case ast.KindLinkReferenceDefinition:
		end := strings.Index(s, "]:")
		if end >= 0 {
			end += 2
		}
		return keepAsText("a link reference definition", s, 0, end, false)
	case ast.KindThematicBreak:
		return escapeFirst("a horizontal rule")
	case ast.KindFencedCodeBlock:
		return escapeFirst("a code block")
	default:
		return escapeFirst("more than one paragraph")
	}
}

func keepAsText(what, s string, escapeAt, end int, withSpace bool) string {
	if end < 1 || end > len(s) || escapeAt > end {
		return escapeFirst(what)
	}
	if withSpace && end < len(s) && (s[end] == ' ' || s[end] == '\t') {
		end++
	}
	prefix := s[:end]
	return fmt.Sprintf(`it is read as %s because it starts with "%s"; write "%s" to keep it as text`,
		what, prefix, prefix[:escapeAt]+`\`+prefix[escapeAt:])
}

func escapeFirst(what string) string {
	return fmt.Sprintf(`it is read as %s; put "\" before its first character to keep it as text`, what)
}

type openList struct {
	number, items int
}

type blockChecker struct {
	path       string
	source     []byte
	limits     bool
	paragraphs int
	lists      int
	codeBlocks int
	quoteDepth int
	open       []openList
}

func checkBlock(path, src string, limits bool) error {
	c := &blockChecker{path: path, source: []byte(src), limits: limits}
	return ast.Walk(parse(c.source), c.visit)
}

func (c *blockChecker) visit(n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		switch n.Kind() {
		case ast.KindList:
			c.open = c.open[:len(c.open)-1]
		case ast.KindBlockquote:
			c.quoteDepth--
		}
		return ast.WalkContinue, nil
	}
	if err := c.enter(n); err != nil {
		return ast.WalkStop, err
	}
	return ast.WalkContinue, nil
}

func (c *blockChecker) at(n ast.Node, element, problem string) error {
	return invalid(c.path, "%s (line %d) %s", element, lineOf(c.source, n), problem)
}

func (c *blockChecker) tooLong(n ast.Node, part string, length, limit int) error {
	if !c.limits || length <= limit {
		return nil
	}
	return invalid(c.path, "%s (line %d) is %s characters, at most %s", part, lineOf(c.source, n), count(length), count(limit))
}

func (c *blockChecker) enter(n ast.Node) error {
	if element, problem := forbidden(n, c.source); element != "" {
		return c.at(n, element, problem)
	}
	switch n.Kind() {
	case ast.KindBlockquote:
		c.quoteDepth++
		if c.quoteDepth > 1 {
			return c.at(n, "nested blockquote", notAllowed)
		}
	case ast.KindList:
		c.lists++
		c.open = append(c.open, openList{number: c.lists})
		if len(c.open) > MaxListDepth {
			return c.at(n, "third-level list", notAllowed)
		}
		if c.limits && n.ChildCount() > MaxListItems {
			return invalid(c.path, "list %d has %d items, at most %d", c.lists, n.ChildCount(), MaxListItems)
		}
	case ast.KindListItem:
		list := &c.open[len(c.open)-1]
		list.items++
		return c.tooLong(n, fmt.Sprintf("item %d of list %d", list.items, list.number), itemLength(n, c.source), MaxListItem)
	case ast.KindParagraph, ast.KindTextBlock, ast.KindHTMLBlock:
		if p := n.Parent(); p != nil && p.Kind() == ast.KindListItem {
			return nil
		}
		c.paragraphs++
		return c.tooLong(n, fmt.Sprintf("paragraph %d", c.paragraphs), blockLength(n, c.source), MaxParagraph)
	case ast.KindCodeBlock, ast.KindFencedCodeBlock:
		c.codeBlocks++
		return c.tooLong(n, fmt.Sprintf("code block %d", c.codeBlocks), linesLength(n.Lines(), c.source), MaxCodeBlock)
	}
	return nil
}
