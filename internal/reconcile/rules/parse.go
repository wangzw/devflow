package rules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/ledger"
)

const (
	statusLabelsKey = "status-labels"
	withinKey       = "within"
	previousKey     = "previous"
	issueStateKey   = "issue-state"
)

var (
	topLevelKeys   = []string{statusLabelsKey, withinKey, previousKey, issueStateKey}
	withinKeys     = []string{"after", "kind", "expect", "limit", "at-least", "tell"}
	previousKeys   = []string{"event", "kind", "previous", "same-commit", "require", "tell"}
	issueStateKeys = []string{"event", "kind", "state", "by"}

	allKinds  = []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem}
	allEvents = []ledger.Event{
		ledger.EventCreated,
		ledger.EventDispatched,
		ledger.EventReplanned,
		ledger.EventStarted,
		ledger.EventSubmitted,
		ledger.EventReturned,
		ledger.EventApproved,
		ledger.EventBoarded,
		ledger.EventUnboarded,
		ledger.EventLanded,
		ledger.EventCompleted,
		ledger.EventWithdrawn,
		ledger.EventReopened,
	}

	eventSet   = map[string]ledger.Event{}
	derivedSet = map[string]struct{}{
		DependencyWaiting:    {},
		DependenciesMet:      {},
		BoardDependenciesMet: {},
		ChildrenEnded:        {},
		UnitDispatched:       {},
		TargetCIStarted:      {},
		TargetCIFinished:     {},
		TargetCIFailed:       {},
		TargetCIRecovered:    {},
	}

	positiveMultipleRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

func init() {
	for _, e := range allEvents {
		eventSet[string(e)] = e
	}
}

// Parse parses and validates a rules file. It returns all problems found,
// one per line, sorted by line number and prefixed with the line number; a
// YAML syntax error is returned unchanged. When any problem exists, the
// returned *Rules is nil.
func Parse(data []byte) (*Rules, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			p := &parser{}
			p.add(1, "内容为空，必须有 status-labels、within、previous、issue-state 四个顶层键")
			return nil, p.err()
		}
		return nil, err
	}
	p := &parser{}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
	case err == nil:
		p.add(extra.Line, "出现了第二个 YAML 文档，规则文件只能有一个")
	default:
		return nil, err
	}

	p.scanForbidden(&doc)
	p.scanDuplicateKeys(&doc)
	parsed, lines, valid := p.parseDocument(&doc)
	if parsed != nil {
		dupRules, dupLines := comparedRules(parsed, lines, valid)
		for _, d := range findDuplicates(dupRules, dupLines) {
			p.add(d.Line, "%s，前一条在第 %d 行", d.Message, d.Earlier)
		}
	}
	if len(p.problems) > 0 {
		return nil, p.err()
	}
	return parsed, nil
}

type problem struct {
	line    int
	message string
}

type parser struct {
	problems []problem
}

type ruleValidity struct {
	Within     []bool
	Previous   []bool
	IssueState []bool
}

func comparedRules(r *Rules, lines ruleLines, valid ruleValidity) (*Rules, ruleLines) {
	out := &Rules{}
	var outLines ruleLines
	for i, rule := range r.Within {
		if valid.Within[i] {
			out.Within = append(out.Within, rule)
			outLines.Within = append(outLines.Within, lines.Within[i])
		}
	}
	for i, rule := range r.Previous {
		if valid.Previous[i] {
			out.Previous = append(out.Previous, rule)
			outLines.Previous = append(outLines.Previous, lines.Previous[i])
		}
	}
	for i, rule := range r.IssueState {
		if valid.IssueState[i] {
			out.IssueState = append(out.IssueState, rule)
			outLines.IssueState = append(outLines.IssueState, lines.IssueState[i])
		}
	}
	return out, outLines
}

func (p *parser) add(line int, format string, args ...any) {
	if line < 1 {
		line = 1
	}
	p.problems = append(p.problems, problem{line: line, message: escapeControl(fmt.Sprintf(format, args...))})
}

func escapeControl(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func (p *parser) err() error {
	sort.SliceStable(p.problems, func(i, j int) bool {
		return p.problems[i].line < p.problems[j].line
	})
	var b strings.Builder
	for i, pr := range p.problems {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d: %s", pr.line, pr.message)
	}
	return fmt.Errorf("%s", b.String())
}

func isAliasNode(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.AliasNode
}

func hasAlias(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}

func (p *parser) scanForbidden(n *yaml.Node) {
	if n == nil {
		return
	}
	if n.Anchor != "" {
		p.add(n.Line, "使用了锚点 &%s，规则文件不能用锚点、别名和合并键", n.Anchor)
	}
	if n.Kind == yaml.AliasNode {
		p.add(n.Line, "使用了别名 *%s，规则文件不能用锚点、别名和合并键", n.Value)
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Tag == "!!merge" {
				p.add(k.Line, "使用了合并键 <<，规则文件不能用锚点、别名和合并键")
			}
		}
	}
	for _, c := range n.Content {
		p.scanForbidden(c)
	}
}

func (p *parser) scanDuplicateKeys(n *yaml.Node) {
	if n == nil {
		return
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || (k.Tag != "!!str" && k.Tag != "!!merge") {
				p.add(k.Line, "映射的键必须是字符串，现在的键是%s", describeKey(k))
				continue
			}
			if prev, ok := seen[k.Value]; ok {
				p.add(k.Line, "键 “%s” 重复，前一次在第 %d 行", k.Value, prev)
			}
			seen[k.Value] = k.Line
		}
	}
	for _, c := range n.Content {
		p.scanDuplicateKeys(c)
	}
}

type field struct {
	key   *yaml.Node
	value *yaml.Node
}

func (p *parser) collectFields(m *yaml.Node, allowed []string) (map[string]field, bool) {
	fields := map[string]field{}
	hasMerge := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		v := m.Content[i+1]
		if k.Kind != yaml.ScalarNode || (k.Tag != "!!str" && k.Tag != "!!merge") {
			continue
		}
		if k.Tag == "!!merge" {
			hasMerge = true
			continue
		}
		if !slices.Contains(allowed, k.Value) {
			p.add(k.Line, "不认识的键 “%s”，只允许 %s", k.Value, strings.Join(allowed, "、"))
			continue
		}
		if _, ok := fields[k.Value]; ok {
			continue
		}
		fields[k.Value] = field{key: k, value: v}
	}
	return fields, hasMerge
}

func nodeLine(n *yaml.Node) int {
	if n != nil && n.Line > 0 {
		return n.Line
	}
	return 1
}

func describeKey(n *yaml.Node) string {
	if n == nil {
		return "空值"
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" && n.Value == "" {
			return "空值"
		}
		return fmt.Sprintf("“%s”", n.Value)
	case yaml.SequenceNode:
		return "列表"
	case yaml.MappingNode:
		return "映射"
	case yaml.AliasNode:
		return "别名"
	default:
		return "未知值"
	}
}

func describeValue(n *yaml.Node) string {
	if n == nil {
		return "空值"
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" && n.Value == "" {
			return "空值"
		}
		return fmt.Sprintf("“%s”", n.Value)
	case yaml.SequenceNode:
		return "列表"
	case yaml.MappingNode:
		return "映射"
	case yaml.DocumentNode:
		return "文档"
	default:
		return "未知值"
	}
}

func (p *parser) stringScalar(n *yaml.Node, key string) (string, bool) {
	return p.stringValue(n, key, "应为字符串")
}

func (p *parser) stringValue(n *yaml.Node, key, requirement string) (string, bool) {
	if isAliasNode(n) {
		return "", false
	}
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		p.add(nodeLine(n), "键 “%s” %s，现在的值是%s", key, requirement, describeValue(n))
		return "", false
	}
	return n.Value, true
}

func (p *parser) stringItem(n *yaml.Node, key string) (string, bool) {
	if isAliasNode(n) {
		return "", false
	}
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		p.add(nodeLine(n), "键 “%s” 的列表项应为字符串，现在的值是%s", key, describeValue(n))
		return "", false
	}
	return n.Value, true
}

func (p *parser) sequenceItems(n *yaml.Node, key string) ([]*yaml.Node, bool) {
	if isAliasNode(n) {
		return nil, false
	}
	if n == nil || n.Kind != yaml.SequenceNode {
		p.add(nodeLine(n), "键 “%s” 应为列表，现在的值是%s", key, describeValue(n))
		return nil, false
	}
	return n.Content, true
}

func (p *parser) nonEmptySequence(n *yaml.Node, key string) ([]*yaml.Node, bool) {
	items, ok := p.sequenceItems(n, key)
	if !ok {
		return nil, false
	}
	if len(items) == 0 {
		p.add(nodeLine(n), "键 “%s” 不能是空列表", key)
		return nil, false
	}
	return items, true
}

func (p *parser) roleList(n *yaml.Node, key string) ([]Role, bool) {
	items, ok := p.nonEmptySequence(n, key)
	if !ok {
		return nil, false
	}
	var roles []Role
	valid := true
	first := map[string]int{}
	for _, item := range items {
		s, ok := p.stringItem(item, key)
		if !ok {
			valid = false
			continue
		}
		line := nodeLine(item)
		if prev, dup := first[s]; dup {
			p.add(line, "键 “%s” 的列表里 “%s” 重复，前一次在第 %d 行", key, s, prev)
			valid = false
		} else {
			first[s] = line
		}
		switch Role(s) {
		case RoleOwner, RoleAssignee:
			roles = append(roles, Role(s))
		default:
			p.add(line, "键 “%s” 的取值 “%s” 不认识，必须是 owner 或 assignee", key, s)
			valid = false
		}
	}
	return roles, valid
}

func joinRoles(roles []Role) string {
	parts := make([]string, len(roles))
	for i, r := range roles {
		parts[i] = string(r)
	}
	return strings.Join(parts, ", ")
}

func eventKinds(e ledger.Event) []ledger.Kind {
	var kinds []ledger.Kind
	for _, k := range allKinds {
		if e.AppliesTo(k) {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

func derivedKinds(name string) []ledger.Kind {
	switch name {
	case DependencyWaiting, DependenciesMet:
		return []ledger.Kind{ledger.KindUnit, ledger.KindWorkItem}
	case BoardDependenciesMet:
		return []ledger.Kind{ledger.KindUnit}
	case ChildrenEnded, UnitDispatched:
		return []ledger.Kind{ledger.KindTask}
	case TargetCIStarted, TargetCIFinished, TargetCIFailed, TargetCIRecovered:
		return nil
	default:
		return nil
	}
}

func kindsOfName(name string) []ledger.Kind {
	if e, ok := eventSet[name]; ok {
		return eventKinds(e)
	}
	return derivedKinds(name)
}

func joinKinds(kinds []ledger.Kind) string {
	parts := make([]string, len(kinds))
	for i, k := range kinds {
		parts[i] = string(k)
	}
	return strings.Join(parts, "、")
}

func (p *parser) checkExpectApplicability(item *yaml.Node, value string, ruleKinds, itemKinds []ledger.Kind, kindWritten bool) bool {
	if len(ruleKinds) == 0 {
		return true
	}
	for _, k := range ruleKinds {
		if !slices.Contains(itemKinds, k) {
			format := "键 “expect” 的取值 “%s” 不用于 %s，它只适用于 %s"
			if !kindWritten {
				format += "；规则没有写 kind，覆盖 after 适用的全部条目种类，写 kind 可以缩小范围"
			}
			p.add(nodeLine(item), format, value, string(k), joinKinds(itemKinds))
			return false
		}
	}
	return true
}

func isKnownName(s string) bool {
	if _, ok := eventSet[s]; ok {
		return true
	}
	_, ok := derivedSet[s]
	return ok
}

func (p *parser) parseDocument(doc *yaml.Node) (*Rules, ruleLines, ruleValidity) {
	root := doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			p.add(1, "内容为空，必须有 status-labels、within、previous、issue-state 四个顶层键")
			return nil, ruleLines{}, ruleValidity{}
		}
		root = doc.Content[0]
	}
	if isAliasNode(root) {
		return nil, ruleLines{}, ruleValidity{}
	}
	if root != nil && root.Kind == yaml.ScalarNode && root.Tag == "!!null" && root.Value == "" {
		p.add(1, "内容为空，必须有 status-labels、within、previous、issue-state 四个顶层键")
		return nil, ruleLines{}, ruleValidity{}
	}
	if root == nil || root.Kind != yaml.MappingNode {
		p.add(nodeLine(root), "顶层必须是映射，包含 status-labels、within、previous、issue-state 四个顶层键")
		return nil, ruleLines{}, ruleValidity{}
	}
	fields, hasMerge := p.collectFields(root, topLevelKeys)
	if !hasMerge {
		for _, key := range topLevelKeys {
			if _, ok := fields[key]; !ok {
				p.add(root.Line, "缺少顶层键 “%s”", key)
			}
		}
	}

	r := &Rules{}
	var lines ruleLines
	var valid ruleValidity
	labelSet := map[string]bool{}
	labelsUsable := false
	if f, ok := fields[statusLabelsKey]; ok {
		var labels []string
		labels, labelsUsable = p.parseStatusLabels(f.value)
		r.StatusLabels = labels
		for _, label := range labels {
			labelSet[label] = true
		}
	}
	if f, ok := fields[withinKey]; ok {
		if items, ok := p.sequenceItems(f.value, withinKey); ok {
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "键 “%s” 的列表项必须是映射，现在的值是%s", withinKey, describeValue(item))
					continue
				}
				w, ok := p.parseWithinRule(m)
				r.Within = append(r.Within, w)
				lines.Within = append(lines.Within, m.Line)
				valid.Within = append(valid.Within, ok)
			}
		}
	}
	if f, ok := fields[previousKey]; ok {
		if items, ok := p.sequenceItems(f.value, previousKey); ok {
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "键 “%s” 的列表项必须是映射，现在的值是%s", previousKey, describeValue(item))
					continue
				}
				pr, ok := p.parsePreviousRule(m)
				r.Previous = append(r.Previous, pr)
				lines.Previous = append(lines.Previous, m.Line)
				valid.Previous = append(valid.Previous, ok)
			}
		}
	}
	if f, ok := fields[issueStateKey]; ok {
		if items, ok := p.sequenceItems(f.value, issueStateKey); ok {
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "键 “%s” 的列表项必须是映射，现在的值是%s", issueStateKey, describeValue(item))
					continue
				}
				st, ok := p.parseIssueStateRule(m, labelSet, labelsUsable)
				r.IssueState = append(r.IssueState, st)
				lines.IssueState = append(lines.IssueState, m.Line)
				valid.IssueState = append(valid.IssueState, ok)
			}
		}
	}
	return r, lines, valid
}

func (p *parser) parseStatusLabels(n *yaml.Node) ([]string, bool) {
	items, ok := p.sequenceItems(n, statusLabelsKey)
	if !ok {
		return nil, false
	}
	var labels []string
	first := map[string]int{}
	usable := true
	for _, item := range items {
		if isAliasNode(item) {
			usable = false
			continue
		}
		s, ok := p.stringItem(item, statusLabelsKey)
		if !ok {
			usable = false
			continue
		}
		line := nodeLine(item)
		if prev, dup := first[s]; dup {
			p.add(line, "键 “%s” 的列表里 “%s” 重复，前一次在第 %d 行", statusLabelsKey, s, prev)
		} else {
			first[s] = line
		}
		if s == "" {
			p.add(line, "键 “%s” 里的值不能是空字符串", statusLabelsKey)
		}
		if s == StateNone {
			p.add(line, "键 “%s” 里的值不能是 “%s”", statusLabelsKey, StateNone)
		}
		labels = append(labels, s)
	}
	return labels, usable
}

func (p *parser) validateWithinAfter(n *yaml.Node, s string) bool {
	if _, ok := eventSet[s]; ok {
		switch ledger.Event(s) {
		case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn, ledger.EventReplanned:
			p.add(nodeLine(n), "键 “after” 的取值 “%s” 不能用，after 不能是使条目结束的事（landed、completed、withdrawn）或 replanned", s)
			return false
		}
		return true
	}
	switch s {
	case DependencyWaiting, ChildrenEnded, TargetCIStarted, TargetCIFailed:
		return true
	case TargetCIFinished, TargetCIRecovered:
		p.add(nodeLine(n), "键 “after” 的取值 “%s” 不能用于 after，起点只能是事件名、dependency-waiting、children-ended、target-ci-started 或 target-ci-failed", s)
		return false
	default:
		if _, ok := derivedSet[s]; ok {
			p.add(nodeLine(n), "键 “after” 的取值 “%s” 不能用于 after，起点只能是事件名、dependency-waiting、children-ended、target-ci-started 或 target-ci-failed", s)
		} else {
			p.add(nodeLine(n), "键 “after” 的取值 “%s” 不认识，起点只能是事件名、dependency-waiting、children-ended、target-ci-started 或 target-ci-failed", s)
		}
		return false
	}
}

func (p *parser) parseLimit(n *yaml.Node, s string) (Limit, bool, bool) {
	if strings.HasSuffix(s, "x") {
		num := strings.TrimSuffix(s, "x")
		if positiveMultipleRE.MatchString(num) {
			v, err := strconv.ParseFloat(num, 64)
			if err == nil && v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) {
				return Limit{Times: v}, true, true
			}
			p.add(nodeLine(n), "键 “limit” 的取值 “%s” 必须大于零，例如 3x 或 1.5x", s)
			return Limit{}, true, false
		}
		if strings.ContainsAny(num, "eE") {
			p.add(nodeLine(n), "键 “limit” 的取值 “%s” 不接受指数写法，倍数要写成 3x 或 1.5x", s)
		} else {
			p.add(nodeLine(n), "键 “limit” 的取值 “%s” 不是合法的倍数，倍数必须是正数加 x，例如 3x 或 1.5x", s)
		}
		return Limit{}, true, false
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		p.add(nodeLine(n), "键 “limit” 的取值 “%s” 不是合法的 Go 时长，例如 30m、24h，或是正数倍数加 x", s)
		return Limit{}, false, false
	}
	if d <= 0 {
		p.add(nodeLine(n), "键 “limit” 的取值 “%s” 必须大于零", s)
		return Limit{}, false, false
	}
	return Limit{Fixed: d}, false, true
}

func (p *parser) parseWithinRule(m *yaml.Node) (Within, bool) {
	fields, hasMerge := p.collectFields(m, withinKeys)
	var w Within
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		for _, key := range []string{"after", "expect", "limit", "tell"} {
			if _, ok := fields[key]; !ok {
				p.add(m.Line, "缺少键 “%s”", key)
				if key != "limit" {
					compareOK = false
				}
			}
		}
	}

	afterValid := false
	if f, ok := fields["after"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "after"); ok {
			afterValid = p.validateWithinAfter(f.value, s)
			if afterValid {
				w.After = s
			} else {
				compareOK = false
			}
		} else {
			compareOK = false
		}
	} else {
		compareOK = false
	}

	var kindPresent, kindEnumValid bool
	var kindVal ledger.Kind
	if f, ok := fields["kind"]; ok {
		kindPresent = true
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "kind"); ok {
			switch ledger.Kind(s) {
			case ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem:
				kindEnumValid = true
				kindVal = ledger.Kind(s)
				w.Kind = kindVal
			default:
				p.add(nodeLine(f.value), "键 “kind” 的取值 “%s” 不认识，必须是 task、unit 或 work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && afterValid {
		if w.After == TargetCIStarted || w.After == TargetCIFailed {
			p.add(nodeLine(fields["kind"].value), "键 “kind” 的取值 “%s” 不能写在 after 是 “%s” 的规则里，target-ci-* 不属于任何条目", string(kindVal), w.After)
			compareOK = false
		} else {
			allowed := kindsOfName(w.After)
			if !slices.Contains(allowed, kindVal) {
				p.add(nodeLine(fields["kind"].value), "键 “kind” 的取值 “%s” 不能用于 after “%s”，它只适用于 %s", string(kindVal), w.After, joinKinds(allowed))
				compareOK = false
			}
		}
	}

	var ruleKinds []ledger.Kind
	if afterValid {
		if w.After == TargetCIStarted || w.After == TargetCIFailed {
			ruleKinds = nil
		} else if kindPresent {
			if kindEnumValid && slices.Contains(kindsOfName(w.After), kindVal) {
				ruleKinds = []ledger.Kind{kindVal}
			}
		} else {
			ruleKinds = kindsOfName(w.After)
		}
	}

	if f, ok := fields["expect"]; ok {
		if items, ok := p.nonEmptySequence(f.value, "expect"); ok {
			first := map[string]int{}
			for _, item := range items {
				if isAliasNode(item) {
					compareOK = false
					continue
				}
				s, ok := p.stringItem(item, "expect")
				if !ok {
					compareOK = false
					continue
				}
				line := nodeLine(item)
				if prev, dup := first[s]; dup {
					p.add(line, "键 “expect” 的列表里 “%s” 重复，前一次在第 %d 行", s, prev)
					compareOK = false
				} else {
					first[s] = line
				}
				if !afterValid {
					switch {
					case isEventName(s), s == DependenciesMet, s == BoardDependenciesMet, s == TargetCIFinished, s == TargetCIRecovered:
					case isKnownName(s):
						p.add(line, "键 “expect” 的取值 “%s” 是推导名，不能用于 expect，只能是事件名或与 after 搭配的 dependencies-met、board-dependencies-met、target-ci-finished、target-ci-recovered", s)
						compareOK = false
					default:
						p.add(line, "键 “expect” 的取值 “%s” 不认识，必须是事件名或推导名", s)
						compareOK = false
					}
					w.Expect = append(w.Expect, s)
					continue
				}
				switch w.After {
				case DependencyWaiting:
					if s != DependenciesMet && s != BoardDependenciesMet {
						if isKnownName(s) {
							p.add(line, "键 “expect” 的取值 “%s” 不能用于 after “dependency-waiting”，只能是 dependencies-met、board-dependencies-met", s)
						} else {
							p.add(line, "键 “expect” 的取值 “%s” 不认识，after 是 “dependency-waiting” 时只能是 dependencies-met、board-dependencies-met", s)
						}
						compareOK = false
					} else if !p.checkExpectApplicability(item, s, ruleKinds, derivedKinds(s), kindPresent) {
						compareOK = false
					}
				case TargetCIStarted:
					if s != TargetCIFinished {
						if isKnownName(s) {
							p.add(line, "键 “expect” 的取值 “%s” 不能用于 after “target-ci-started”，只能是 target-ci-finished", s)
						} else {
							p.add(line, "键 “expect” 的取值 “%s” 不认识，after 是 “target-ci-started” 时只能是 target-ci-finished", s)
						}
						compareOK = false
					}
				case TargetCIFailed:
					if s != TargetCIRecovered {
						if isKnownName(s) {
							p.add(line, "键 “expect” 的取值 “%s” 不能用于 after “target-ci-failed”，只能是 target-ci-recovered", s)
						} else {
							p.add(line, "键 “expect” 的取值 “%s” 不认识，after 是 “target-ci-failed” 时只能是 target-ci-recovered", s)
						}
						compareOK = false
					}
				default:
					if e, ok := eventSet[s]; ok {
						if !p.checkExpectApplicability(item, s, ruleKinds, eventKinds(e), kindPresent) {
							compareOK = false
						}
					} else if isKnownName(s) {
						p.add(line, "键 “expect” 的取值 “%s” 是推导名，不能用于 after “%s”，after 不是 dependency-waiting、target-ci-started 或 target-ci-failed 时不能写推导名", s, w.After)
						compareOK = false
					} else {
						p.add(line, "键 “expect” 的取值 “%s” 不认识，必须是事件名；after 不是 dependency-waiting、target-ci-started 或 target-ci-failed 时不能写推导名", s)
						compareOK = false
					}
				}
				w.Expect = append(w.Expect, s)
			}
		} else {
			compareOK = false
		}
	}

	limitPresent, limitOK, limitMultiple := false, false, false
	limitMultipleSyntax := false
	limitValue := ""
	if f, ok := fields["limit"]; ok {
		limitPresent = true
		if !isAliasNode(f.value) {
			if s, ok := p.stringValue(f.value, "limit", "应为字符串，写 Go 时长（例如 30m、24h）或正数倍数加 x（例如 3x）"); ok {
				limitValue = s
				limitMultipleSyntax = strings.HasSuffix(s, "x")
				lim, multiple, valid := p.parseLimit(f.value, s)
				limitMultiple = multiple
				limitOK = valid
				if valid {
					w.Limit = lim
				}
			}
		}
	}

	atLeastPresent := false
	if f, ok := fields["at-least"]; ok {
		atLeastPresent = true
		if !isAliasNode(f.value) {
			if s, ok := p.stringValue(f.value, "at-least", "应为字符串，写 Go 时长（例如 30m 或 1h）"); ok {
				if strings.HasSuffix(s, "x") {
					p.add(nodeLine(f.value), "键 “at-least” 的取值 “%s” 不能是倍数，必须是大于零的 Go 时长，例如 1h", s)
				} else if d, err := time.ParseDuration(s); err != nil {
					p.add(nodeLine(f.value), "键 “at-least” 的取值 “%s” 不是合法的 Go 时长，例如 1h", s)
				} else if d <= 0 {
					p.add(nodeLine(f.value), "键 “at-least” 的取值 “%s” 必须大于零", s)
				} else {
					w.Limit.AtLeast = d
				}
				if limitPresent && limitOK && !limitMultiple {
					p.add(nodeLine(f.value), "键 “at-least” 的取值 “%s” 不能写，limit 的取值 “%s” 不是倍数", s, limitValue)
				}
			}
		}
	}
	if limitPresent && limitMultipleSyntax && !atLeastPresent && !hasMerge {
		p.add(m.Line, "缺少键 “at-least”，limit 的取值 “%s” 是倍数时必须写", limitValue)
	}
	if limitPresent && limitOK && limitMultiple {
		if afterValid {
			if _, isEvent := eventSet[w.After]; !isEvent && w.After != TargetCIStarted {
				p.add(nodeLine(fields["limit"].value), "键 “limit” 的取值 “%s” 写成倍数，after “%s” 没有平时用时，倍数只能用于事件或 target-ci-started", limitValue, w.After)
			}
		}
	}

	if f, ok := fields["tell"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else {
			roles, rolesValid := p.roleList(f.value, "tell")
			w.Tell = roles
			if !rolesValid {
				compareOK = false
			}
			if afterValid && (w.After == TargetCIStarted || w.After == TargetCIFailed) && rolesValid {
				if len(roles) != 1 || roles[0] != RoleOwner {
					p.add(nodeLine(f.value), "键 “tell” 的取值 [%s] 不合要求，after 是 “%s” 时只能是 [owner]", joinRoles(roles), w.After)
					compareOK = false
				}
			}
		}
	}
	return w, compareOK
}

func (p *parser) parsePreviousRule(m *yaml.Node) (Previous, bool) {
	fields, hasMerge := p.collectFields(m, previousKeys)
	var pr Previous
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		for _, key := range []string{"event", "tell"} {
			if _, ok := fields[key]; !ok {
				p.add(m.Line, "缺少键 “%s”", key)
				if key == "event" {
					compareOK = false
				}
			}
		}
	}
	_, prevPresent := fields["previous"]
	_, reqPresent := fields["require"]
	if !hasMerge && !prevPresent && !reqPresent {
		p.add(m.Line, "键 “previous” 和 “require” 至少要写一个")
	}

	eventValid := false
	if f, ok := fields["event"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "event"); ok {
			if e, ok := eventSet[s]; ok {
				if e == ledger.EventCreated || e == ledger.EventReplanned {
					p.add(nodeLine(f.value), "键 “event” 的取值 “%s” 不能用，previous.event 不能是 created 或 replanned", s)
					compareOK = false
				} else {
					eventValid = true
					pr.Event = e
				}
			} else if _, derived := derivedSet[s]; derived {
				p.add(nodeLine(f.value), "键 “event” 的取值 “%s” 是推导名，不是事件名，previous.event 只能是事件", s)
				compareOK = false
			} else {
				p.add(nodeLine(f.value), "键 “event” 的取值 “%s” 不认识，必须是事件名", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	} else {
		compareOK = false
	}

	kindPresent, kindEnumValid := false, false
	var kindVal ledger.Kind
	if f, ok := fields["kind"]; ok {
		kindPresent = true
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "kind"); ok {
			switch ledger.Kind(s) {
			case ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem:
				kindEnumValid = true
				kindVal = ledger.Kind(s)
				pr.Kind = kindVal
			default:
				p.add(nodeLine(f.value), "键 “kind” 的取值 “%s” 不认识，必须是 task、unit 或 work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && eventValid && !pr.Event.AppliesTo(kindVal) {
		p.add(nodeLine(fields["kind"].value), "键 “kind” 的取值 “%s” 不能用于 event “%s”，它只适用于 %s", string(kindVal), pr.Event, joinKinds(eventKinds(pr.Event)))
		compareOK = false
	}

	if f, ok := fields["previous"]; ok {
		if items, ok := p.nonEmptySequence(f.value, "previous"); ok {
			first := map[string]int{}
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				s, ok := p.stringItem(item, "previous")
				if !ok {
					continue
				}
				line := nodeLine(item)
				if prev, dup := first[s]; dup {
					p.add(line, "键 “previous” 的列表里 “%s” 重复，前一次在第 %d 行", s, prev)
				} else {
					first[s] = line
				}
				if e, ok := eventSet[s]; ok {
					pr.Previous = append(pr.Previous, e)
				} else if _, derived := derivedSet[s]; derived {
					p.add(line, "键 “previous” 的取值 “%s” 是推导名，不是事件名，只能是事件", s)
				} else {
					p.add(line, "键 “previous” 的取值 “%s” 不认识，必须是事件名", s)
				}
			}
		}
	}

	if f, ok := fields["require"]; ok {
		if s, ok := p.stringScalar(f.value, "require"); ok {
			switch s {
			case DependenciesMet:
				if eventValid && pr.Event != ledger.EventStarted {
					p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 只能写在 event 是 started 的规则里，现在的 event 是 “%s”", s, pr.Event)
				}
			case BoardDependenciesMet:
				if eventValid && pr.Event != ledger.EventBoarded {
					p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 只能写在 event 是 boarded 的规则里，现在的 event 是 “%s”", s, pr.Event)
				}
			case ChildrenEnded:
				if eventValid {
					switch {
					case pr.Event != ledger.EventCompleted:
						p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 只能写在 event 是 completed 且 kind 是 task 的规则里，现在的 event 是 “%s”", s, pr.Event)
					case !kindPresent:
						p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 只能写在 event 是 completed 且 kind 是 task 的规则里，必须写 kind: task", s)
					case kindEnumValid && kindVal != ledger.KindTask:
						p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 只能写在 event 是 completed 且 kind 是 task 的规则里，现在的 kind 是 “%s”", s, kindVal)
					}
				}
			default:
				if _, derived := derivedSet[s]; derived {
					p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 不能用于 require，只能是 dependencies-met、board-dependencies-met 或 children-ended，且位置要符合 event", s)
				} else {
					p.add(nodeLine(f.value), "键 “require” 的取值 “%s” 不认识，只能是 dependencies-met、board-dependencies-met 或 children-ended", s)
				}
			}
			pr.Require = s
		}
	}

	if f, ok := fields["same-commit"]; ok {
		if !isAliasNode(f.value) {
			r := f.value
			if r == nil || r.Kind != yaml.ScalarNode || r.Tag != "!!bool" {
				p.add(nodeLine(f.value), "键 “same-commit” 应为布尔值 true 或 false，现在的值是%s", describeValue(f.value))
			} else {
				var b bool
				if err := r.Decode(&b); err != nil {
					p.add(nodeLine(f.value), "键 “same-commit” 应为布尔值 true 或 false，现在的值是%s", describeValue(f.value))
				} else {
					pr.SameCommit = b
				}
			}
			if !prevPresent && !hasMerge {
				p.add(nodeLine(f.value), "键 “same-commit” 写了就必须同时有 previous，现在的值是%s", describeValue(f.value))
			}
		}
	}

	if f, ok := fields["tell"]; ok {
		roles, _ := p.roleList(f.value, "tell")
		pr.Tell = roles
	}
	return pr, compareOK
}

func (p *parser) parseIssueStateRule(m *yaml.Node, statusLabels map[string]bool, statusLabelsUsable bool) (IssueState, bool) {
	fields, hasMerge := p.collectFields(m, issueStateKeys)
	var st IssueState
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		for _, key := range []string{"event", "state", "by"} {
			if _, ok := fields[key]; !ok {
				p.add(m.Line, "缺少键 “%s”", key)
				if key == "event" {
					compareOK = false
				}
			}
		}
	}

	eventValid := false
	if f, ok := fields["event"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "event"); ok {
			if s == UnitDispatched || isEventName(s) {
				eventValid = true
				st.Event = s
			} else if _, derived := derivedSet[s]; derived {
				p.add(nodeLine(f.value), "键 “event” 的取值 “%s” 不能用于 issue-state，只能是事件名或 unit-dispatched", s)
				compareOK = false
			} else {
				p.add(nodeLine(f.value), "键 “event” 的取值 “%s” 不认识，必须是事件名或 unit-dispatched", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	} else {
		compareOK = false
	}

	kindEnumValid := false
	var kindVal ledger.Kind
	if f, ok := fields["kind"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "kind"); ok {
			switch ledger.Kind(s) {
			case ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem:
				kindEnumValid = true
				kindVal = ledger.Kind(s)
				st.Kind = kindVal
			default:
				p.add(nodeLine(f.value), "键 “kind” 的取值 “%s” 不认识，必须是 task、unit 或 work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && eventValid {
		allowed := kindsOfName(st.Event)
		if !slices.Contains(allowed, kindVal) {
			p.add(nodeLine(fields["kind"].value), "键 “kind” 的取值 “%s” 不能用于 event “%s”，它只适用于 %s", string(kindVal), st.Event, joinKinds(allowed))
			compareOK = false
		}
	}

	if f, ok := fields["state"]; ok {
		if items, ok := p.nonEmptySequence(f.value, "state"); ok {
			first := map[string]int{}
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				s, ok := p.stringItem(item, "state")
				if !ok {
					continue
				}
				line := nodeLine(item)
				if prev, dup := first[s]; dup {
					p.add(line, "键 “state” 的列表里 “%s” 重复，前一次在第 %d 行", s, prev)
				} else {
					first[s] = line
				}
				switch {
				case s == "":
					p.add(line, "键 “state” 的取值不能是空字符串，必须是 status-labels 里的标签或 none")
				case s == StateNone:
				case !statusLabelsUsable:
				case statusLabels[s]:
				default:
					p.add(line, "键 “state” 的取值 “%s” 不在 status-labels 里，也不是 none", s)
				}
				st.States = append(st.States, s)
			}
		}
	}

	if f, ok := fields["by"]; ok {
		if !isAliasNode(f.value) {
			if s, ok := p.stringScalar(f.value, "by"); ok {
				role := Role(s)
				switch role {
				case RoleOwner, RoleAssignee:
					st.By = role
				default:
					p.add(nodeLine(f.value), "键 “by” 的取值 “%s” 不认识，必须是 owner 或 assignee", s)
				}
			}
		}
	}
	return st, compareOK
}

func isEventName(s string) bool {
	_, ok := eventSet[s]
	return ok
}
