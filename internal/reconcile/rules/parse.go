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
	contentKey      = "content"
	waitsKey        = "waits"
	limitsKey       = "limits"
	advisoriesKey   = "advisories"
)

var (
	requiredTopLevelKeys        = []string{statusLabelsKey, withinKey, previousKey, issueStateKey}
	topLevelKeys                = []string{statusLabelsKey, withinKey, previousKey, issueStateKey, contentKey, waitsKey, limitsKey, advisoriesKey}
	withinKeys                  = []string{"after", "kind", "expect", "limit", "at-least", "tell"}
	previousKeys                = []string{"event", "kind", "previous", "same-commit", "same-change", "require", "tell"}
	issueStateKeys              = []string{"event", "kind", "state", "by"}
	contentKeys                 = []string{"event", "kind", "require", "tell"}
	waitKeys                    = []string{"wait", "limit", "idle-load", "idle-memory"}
	limitsKeys                  = []string{"limit", "max"}
	advisoryKeys                = []string{"check", "min-ready", "max-active", "min-waiters", "min-age", "max-units", "ratio", "min-code-lines", "min-review-lines", "min-files"}
	advisoryParallelismKeys     = []string{"check", "min-ready", "max-active", "min-age"}
	advisoryWaitersKeys         = []string{"check", "min-waiters", "min-age"}
	advisoryDependencyChainKeys = []string{"check", "max-units"}
	advisorySizeDriftKeys       = []string{"check", "ratio", "min-code-lines", "min-review-lines", "min-files"}

	contentFixedMetrics = map[string][]ledger.Event{
		"tokens":              nil,
		"plan-declared-items": {ledger.EventDispatched, ledger.EventReplanned},
		"plan-code-lines":     {ledger.EventDispatched, ledger.EventReplanned},
		"plan-files":          {ledger.EventDispatched, ledger.EventReplanned},
		"plan-review-lines":   {ledger.EventDispatched, ledger.EventReplanned},
		"returned-items":      {ledger.EventReturned},
		"handled-items":       {ledger.EventSubmitted},
	}
	contentServiceMetricNames = map[string]struct{}{
		"target-ci":          {},
		"plan-work-items":    {},
		"plan-longest-chain": {},
		"plan-first-batch":   {},
	}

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
	decimalDigitsRE    = regexp.MustCompile(`^[0-9]+$`)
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
			p.add(1, "content is empty; it must have the four top-level keys status-labels, within, previous and issue-state")
			return nil, p.err()
		}
		return nil, err
	}
	p := &parser{}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
	case err == nil:
		p.add(extra.Line, "a second YAML document appeared; the rules file can contain only one")
	default:
		return nil, err
	}

	p.scanForbidden(&doc)
	p.scanDuplicateKeys(&doc)
	parsed, lines, valid := p.parseDocument(&doc)
	if parsed != nil {
		dupRules, dupLines := comparedRules(parsed, lines, valid)
		for _, d := range findDuplicates(dupRules, dupLines) {
			p.add(d.Line, "%s; the previous one is on line %d", d.Message, d.Earlier)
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
	Content    []bool
	Waits      []bool
	Limits     []bool
	Advisories []bool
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
	for i, rule := range r.Content {
		if valid.Content[i] {
			out.Content = append(out.Content, rule)
			outLines.Content = append(outLines.Content, lines.Content[i])
		}
	}
	for i, rule := range r.Waits {
		if valid.Waits[i] {
			out.Waits = append(out.Waits, rule)
			outLines.Waits = append(outLines.Waits, lines.Waits[i])
		}
	}
	for i, rule := range r.Limits {
		if valid.Limits[i] {
			out.Limits = append(out.Limits, rule)
			outLines.Limits = append(outLines.Limits, lines.Limits[i])
		}
	}
	for i, rule := range r.Advisories {
		if valid.Advisories[i] {
			out.Advisories = append(out.Advisories, rule)
			outLines.Advisories = append(outLines.Advisories, lines.Advisories[i])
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
		p.add(n.Line, "anchor &%s used; the rules file cannot use anchors, aliases or merge keys", n.Anchor)
	}
	if n.Kind == yaml.AliasNode {
		p.add(n.Line, "alias *%s used; the rules file cannot use anchors, aliases or merge keys", n.Value)
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Tag == "!!merge" {
				p.add(k.Line, "merge key << used; the rules file cannot use anchors, aliases or merge keys")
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
				p.add(k.Line, "mapping keys must be strings, but this key is %s", describeKey(k))
				continue
			}
			if prev, ok := seen[k.Value]; ok {
				p.add(k.Line, "key '%s' is duplicated; the previous one is on line %d", k.Value, prev)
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
			p.add(k.Line, "unknown key '%s'; only %s are allowed", k.Value, strings.Join(allowed, ", "))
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
		return "null value"
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" && n.Value == "" {
			return "null value"
		}
		return fmt.Sprintf("'%s'", n.Value)
	case yaml.SequenceNode:
		return "list"
	case yaml.MappingNode:
		return "mapping"
	case yaml.AliasNode:
		return "alias"
	default:
		return "unknown value"
	}
}

func describeValue(n *yaml.Node) string {
	if n == nil {
		return "null value"
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" && n.Value == "" {
			return "null value"
		}
		return fmt.Sprintf("'%s'", n.Value)
	case yaml.SequenceNode:
		return "list"
	case yaml.MappingNode:
		return "mapping"
	case yaml.DocumentNode:
		return "document"
	default:
		return "unknown value"
	}
}

func (p *parser) stringScalar(n *yaml.Node, key string) (string, bool) {
	return p.stringValue(n, key, "must be a string")
}

func (p *parser) stringValue(n *yaml.Node, key, requirement string) (string, bool) {
	if isAliasNode(n) {
		return "", false
	}
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		p.add(nodeLine(n), "key '%s' %s, but the current value is %s", key, requirement, describeValue(n))
		return "", false
	}
	return n.Value, true
}

func (p *parser) stringItem(n *yaml.Node, key string) (string, bool) {
	if isAliasNode(n) {
		return "", false
	}
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		p.add(nodeLine(n), "list items of key '%s' must be strings, but the current value is %s", key, describeValue(n))
		return "", false
	}
	return n.Value, true
}

func (p *parser) sequenceItems(n *yaml.Node, key string) ([]*yaml.Node, bool) {
	if isAliasNode(n) {
		return nil, false
	}
	if n == nil || n.Kind != yaml.SequenceNode {
		p.add(nodeLine(n), "key '%s' must be a list, but the current value is %s", key, describeValue(n))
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
		p.add(nodeLine(n), "key '%s' cannot be an empty list", key)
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
			p.add(line, "key '%s' list: '%s' is duplicated; the previous one is on line %d", key, s, prev)
			valid = false
		} else {
			first[s] = line
		}
		switch Role(s) {
		case RoleOwner, RoleAssignee:
			roles = append(roles, Role(s))
		default:
			p.add(line, "key '%s' value '%s' is unknown; it must be owner or assignee", key, s)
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
	return strings.Join(parts, ", ")
}

func (p *parser) checkExpectApplicability(item *yaml.Node, value string, ruleKinds, itemKinds []ledger.Kind, kindWritten bool) bool {
	if len(ruleKinds) == 0 {
		return true
	}
	for _, k := range ruleKinds {
		if !slices.Contains(itemKinds, k) {
			format := "key 'expect' value '%s' does not apply to %s; it only applies to %s"
			if !kindWritten {
				format += "; the rule has no kind and covers all item kinds that after applies to; setting kind narrows the scope"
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
			p.add(1, "content is empty; it must have the four top-level keys status-labels, within, previous and issue-state")
			return nil, ruleLines{}, ruleValidity{}
		}
		root = doc.Content[0]
	}
	if isAliasNode(root) {
		return nil, ruleLines{}, ruleValidity{}
	}
	if root != nil && root.Kind == yaml.ScalarNode && root.Tag == "!!null" && root.Value == "" {
		p.add(1, "content is empty; it must have the four top-level keys status-labels, within, previous and issue-state")
		return nil, ruleLines{}, ruleValidity{}
	}
	if root == nil || root.Kind != yaml.MappingNode {
		p.add(nodeLine(root), "the top level must be a mapping containing the four top-level keys status-labels, within, previous and issue-state")
		return nil, ruleLines{}, ruleValidity{}
	}
	fields, hasMerge := p.collectFields(root, topLevelKeys)
	if !hasMerge {
		for _, key := range requiredTopLevelKeys {
			if _, ok := fields[key]; !ok {
				p.add(root.Line, "missing top-level key '%s'", key)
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
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", withinKey, describeValue(item))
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
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", previousKey, describeValue(item))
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
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", issueStateKey, describeValue(item))
					continue
				}
				st, ok := p.parseIssueStateRule(m, labelSet, labelsUsable)
				r.IssueState = append(r.IssueState, st)
				lines.IssueState = append(lines.IssueState, m.Line)
				valid.IssueState = append(valid.IssueState, ok)
			}
		}
	}
	if f, ok := fields[contentKey]; ok {
		if items, ok := p.sequenceItems(f.value, contentKey); ok {
			r.Content = make([]Content, 0, len(items))
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", contentKey, describeValue(item))
					continue
				}
				c, ok := p.parseContentRule(m)
				r.Content = append(r.Content, c)
				lines.Content = append(lines.Content, m.Line)
				valid.Content = append(valid.Content, ok)
			}
		}
	}
	if f, ok := fields[waitsKey]; ok {
		if items, ok := p.sequenceItems(f.value, waitsKey); ok {
			r.Waits = make([]Wait, 0, len(items))
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", waitsKey, describeValue(item))
					continue
				}
				w, ok := p.parseWaitRule(m)
				r.Waits = append(r.Waits, w)
				lines.Waits = append(lines.Waits, m.Line)
				valid.Waits = append(valid.Waits, ok)
			}
		}
	}
	if f, ok := fields[limitsKey]; ok {
		if items, ok := p.sequenceItems(f.value, limitsKey); ok {
			r.Limits = make([]SizeLimit, 0, len(items))
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", limitsKey, describeValue(item))
					continue
				}
				l, ok := p.parseSizeLimitRule(m)
				r.Limits = append(r.Limits, l)
				lines.Limits = append(lines.Limits, m.Line)
				valid.Limits = append(valid.Limits, ok)
			}
		}
	}
	if f, ok := fields[advisoriesKey]; ok {
		if items, ok := p.sequenceItems(f.value, advisoriesKey); ok {
			r.Advisories = make([]Advisory, 0, len(items))
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				m := item
				if m == nil || m.Kind != yaml.MappingNode {
					p.add(nodeLine(item), "list items of key '%s' must be mappings, but the current value is %s", advisoriesKey, describeValue(item))
					continue
				}
				a, ok := p.parseAdvisoryRule(m)
				r.Advisories = append(r.Advisories, a)
				lines.Advisories = append(lines.Advisories, m.Line)
				valid.Advisories = append(valid.Advisories, ok)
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
			p.add(line, "key '%s' list: '%s' is duplicated; the previous one is on line %d", statusLabelsKey, s, prev)
		} else {
			first[s] = line
		}
		if s == "" {
			p.add(line, "values in key '%s' cannot be empty strings", statusLabelsKey)
		}
		if s == StateNone {
			p.add(line, "values in key '%s' cannot be '%s'", statusLabelsKey, StateNone)
		}
		labels = append(labels, s)
	}
	return labels, usable
}

func (p *parser) validateWithinAfter(n *yaml.Node, s string) bool {
	if _, ok := eventSet[s]; ok {
		switch ledger.Event(s) {
		case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn, ledger.EventReplanned:
			p.add(nodeLine(n), "key 'after' value '%s' cannot be used; after cannot be an event that ends an item (landed, completed, withdrawn) or replanned", s)
			return false
		}
		return true
	}
	switch s {
	case DependencyWaiting, ChildrenEnded, TargetCIStarted, TargetCIFailed:
		return true
	case TargetCIFinished, TargetCIRecovered:
		p.add(nodeLine(n), "key 'after' value '%s' cannot be used for after; the starting point must be an event name, dependency-waiting, children-ended, target-ci-started or target-ci-failed", s)
		return false
	default:
		if _, ok := derivedSet[s]; ok {
			p.add(nodeLine(n), "key 'after' value '%s' cannot be used for after; the starting point must be an event name, dependency-waiting, children-ended, target-ci-started or target-ci-failed", s)
		} else {
			p.add(nodeLine(n), "key 'after' value '%s' is unknown; the starting point must be an event name, dependency-waiting, children-ended, target-ci-started or target-ci-failed", s)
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
			p.add(nodeLine(n), "key 'limit' value '%s' must be greater than zero, for example 3x or 1.5x", s)
			return Limit{}, true, false
		}
		if strings.ContainsAny(num, "eE") {
			p.add(nodeLine(n), "key 'limit' value '%s' does not accept exponent notation; write multiples as 3x or 1.5x", s)
		} else {
			p.add(nodeLine(n), "key 'limit' value '%s' is not a valid multiple; a multiple must be a positive number followed by x, for example 3x or 1.5x", s)
		}
		return Limit{}, true, false
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		p.add(nodeLine(n), "key 'limit' value '%s' is not a valid Go duration (for example 30m or 24h) or positive multiple followed by x", s)
		return Limit{}, false, false
	}
	if d <= 0 {
		p.add(nodeLine(n), "key 'limit' value '%s' must be greater than zero", s)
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
				p.add(m.Line, "missing key '%s'", key)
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
				p.add(nodeLine(f.value), "key 'kind' value '%s' is unknown; it must be task, unit or work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && afterValid {
		if w.After == TargetCIStarted || w.After == TargetCIFailed {
			p.add(nodeLine(fields["kind"].value), "key 'kind' value '%s' cannot be written in a rule whose after is '%s'; target-ci-* does not belong to any item", string(kindVal), w.After)
			compareOK = false
		} else {
			allowed := kindsOfName(w.After)
			if !slices.Contains(allowed, kindVal) {
				p.add(nodeLine(fields["kind"].value), "key 'kind' value '%s' cannot be used with after '%s'; it only applies to %s", string(kindVal), w.After, joinKinds(allowed))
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
					p.add(line, "key 'expect' list: '%s' is duplicated; the previous one is on line %d", s, prev)
					compareOK = false
				} else {
					first[s] = line
				}
				if !afterValid {
					switch {
					case isEventName(s), s == DependenciesMet, s == BoardDependenciesMet, s == TargetCIFinished, s == TargetCIRecovered:
					case isKnownName(s):
						p.add(line, "key 'expect' value '%s' is a derived name and cannot be used for expect; it must be an event name or, paired with after, dependencies-met, board-dependencies-met, target-ci-finished or target-ci-recovered", s)
						compareOK = false
					default:
						p.add(line, "key 'expect' value '%s' is unknown; it must be an event name or derived name", s)
						compareOK = false
					}
					w.Expect = append(w.Expect, s)
					continue
				}
				switch w.After {
				case DependencyWaiting:
					if s != DependenciesMet && s != BoardDependenciesMet {
						if isKnownName(s) {
							p.add(line, "key 'expect' value '%s' cannot be used with after 'dependency-waiting'; only dependencies-met or board-dependencies-met is allowed", s)
						} else {
							p.add(line, "key 'expect' value '%s' is unknown; when after is 'dependency-waiting', only dependencies-met or board-dependencies-met is allowed", s)
						}
						compareOK = false
					} else if !p.checkExpectApplicability(item, s, ruleKinds, derivedKinds(s), kindPresent) {
						compareOK = false
					}
				case TargetCIStarted:
					if s != TargetCIFinished {
						if isKnownName(s) {
							p.add(line, "key 'expect' value '%s' cannot be used with after 'target-ci-started'; only target-ci-finished is allowed", s)
						} else {
							p.add(line, "key 'expect' value '%s' is unknown; when after is 'target-ci-started', only target-ci-finished is allowed", s)
						}
						compareOK = false
					}
				case TargetCIFailed:
					if s != TargetCIRecovered {
						if isKnownName(s) {
							p.add(line, "key 'expect' value '%s' cannot be used with after 'target-ci-failed'; only target-ci-recovered is allowed", s)
						} else {
							p.add(line, "key 'expect' value '%s' is unknown; when after is 'target-ci-failed', only target-ci-recovered is allowed", s)
						}
						compareOK = false
					}
				default:
					if e, ok := eventSet[s]; ok {
						if !p.checkExpectApplicability(item, s, ruleKinds, eventKinds(e), kindPresent) {
							compareOK = false
						}
					} else if isKnownName(s) {
						p.add(line, "key 'expect' value '%s' is a derived name and cannot be used with after '%s'; derived names cannot be used unless after is dependency-waiting, target-ci-started or target-ci-failed", s, w.After)
						compareOK = false
					} else {
						p.add(line, "key 'expect' value '%s' is unknown; it must be an event name, and derived names cannot be used unless after is dependency-waiting, target-ci-started or target-ci-failed", s)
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
			if s, ok := p.stringValue(f.value, "limit", "must be a string: a Go duration (for example 30m or 24h) or a positive multiple followed by x (for example 3x)"); ok {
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
			if s, ok := p.stringValue(f.value, "at-least", "must be a string: a Go duration (for example 30m or 1h)"); ok {
				if strings.HasSuffix(s, "x") {
					p.add(nodeLine(f.value), "key 'at-least' value '%s' cannot be a multiple; it must be a positive Go duration, for example 1h", s)
				} else if d, err := time.ParseDuration(s); err != nil {
					p.add(nodeLine(f.value), "key 'at-least' value '%s' is not a valid Go duration, for example 1h", s)
				} else if d <= 0 {
					p.add(nodeLine(f.value), "key 'at-least' value '%s' must be greater than zero", s)
				} else {
					w.Limit.AtLeast = d
				}
				if limitPresent && limitOK && !limitMultiple {
					p.add(nodeLine(f.value), "key 'at-least' value '%s' cannot be set when limit value '%s' is not a multiple", s, limitValue)
				}
			}
		}
	}
	if limitPresent && limitMultipleSyntax && !atLeastPresent && !hasMerge {
		p.add(m.Line, "missing key 'at-least'; it is required when limit value '%s' is a multiple", limitValue)
	}
	if limitPresent && limitOK && limitMultiple {
		if afterValid {
			if _, isEvent := eventSet[w.After]; !isEvent && w.After != TargetCIStarted {
				p.add(nodeLine(fields["limit"].value), "key 'limit' value '%s' is a multiple; after '%s' has no usual duration, so a multiple can only be used for an event or target-ci-started", limitValue, w.After)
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
					p.add(nodeLine(f.value), "key 'tell' value [%s] does not meet the requirement; when after is '%s', only [owner] is allowed", joinRoles(roles), w.After)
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
				p.add(m.Line, "missing key '%s'", key)
				if key == "event" {
					compareOK = false
				}
			}
		}
	}
	_, prevPresent := fields["previous"]
	_, reqPresent := fields["require"]
	if !hasMerge && !prevPresent && !reqPresent {
		p.add(m.Line, "at least one of keys 'previous' and 'require' must be set")
	}

	eventValid := false
	if f, ok := fields["event"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "event"); ok {
			if e, ok := eventSet[s]; ok {
				if e == ledger.EventCreated || e == ledger.EventReplanned {
					p.add(nodeLine(f.value), "key 'event' value '%s' cannot be used; previous.event cannot be created or replanned", s)
					compareOK = false
				} else {
					eventValid = true
					pr.Event = e
				}
			} else if _, derived := derivedSet[s]; derived {
				p.add(nodeLine(f.value), "key 'event' value '%s' is a derived name, not an event name; previous.event must be an event", s)
				compareOK = false
			} else {
				p.add(nodeLine(f.value), "key 'event' value '%s' is unknown; it must be an event name", s)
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
				p.add(nodeLine(f.value), "key 'kind' value '%s' is unknown; it must be task, unit or work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && eventValid && !pr.Event.AppliesTo(kindVal) {
		p.add(nodeLine(fields["kind"].value), "key 'kind' value '%s' cannot be used with event '%s'; it only applies to %s", string(kindVal), pr.Event, joinKinds(eventKinds(pr.Event)))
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
					p.add(line, "key 'previous' list: '%s' is duplicated; the previous one is on line %d", s, prev)
				} else {
					first[s] = line
				}
				if e, ok := eventSet[s]; ok {
					pr.Previous = append(pr.Previous, e)
				} else if _, derived := derivedSet[s]; derived {
					p.add(line, "key 'previous' value '%s' is a derived name, not an event name; it must be an event", s)
				} else {
					p.add(line, "key 'previous' value '%s' is unknown; it must be an event name", s)
				}
			}
		}
	}

	if f, ok := fields["require"]; ok {
		if s, ok := p.stringScalar(f.value, "require"); ok {
			switch s {
			case DependenciesMet:
				if eventValid && pr.Event != ledger.EventStarted {
					p.add(nodeLine(f.value), "key 'require' value '%s' can only be written in a rule whose event is started, but the current event is '%s'", s, pr.Event)
				}
			case BoardDependenciesMet:
				if eventValid && pr.Event != ledger.EventBoarded {
					p.add(nodeLine(f.value), "key 'require' value '%s' can only be written in a rule whose event is boarded, but the current event is '%s'", s, pr.Event)
				}
			case ChildrenEnded:
				if eventValid {
					switch {
					case pr.Event != ledger.EventCompleted:
						p.add(nodeLine(f.value), "key 'require' value '%s' can only be written in a rule whose event is completed and kind is task, but the current event is '%s'", s, pr.Event)
					case !kindPresent:
						p.add(nodeLine(f.value), "key 'require' value '%s' can only be written in a rule whose event is completed and kind is task; kind: task is required", s)
					case kindEnumValid && kindVal != ledger.KindTask:
						p.add(nodeLine(f.value), "key 'require' value '%s' can only be written in a rule whose event is completed and kind is task, but the current kind is '%s'", s, kindVal)
					}
				}
			default:
				if _, derived := derivedSet[s]; derived {
					p.add(nodeLine(f.value), "key 'require' value '%s' cannot be used for require; it must be dependencies-met, board-dependencies-met or children-ended, in the position required by the event", s)
				} else {
					p.add(nodeLine(f.value), "key 'require' value '%s' is unknown; it must be dependencies-met, board-dependencies-met or children-ended", s)
				}
			}
			pr.Require = s
		}
	}

	sameCommitPresent := false
	if f, ok := fields["same-commit"]; ok {
		sameCommitPresent = true
		if !isAliasNode(f.value) {
			r := f.value
			if r == nil || r.Kind != yaml.ScalarNode || r.Tag != "!!bool" {
				p.add(nodeLine(f.value), "key 'same-commit' must be boolean true or false, but the current value is %s", describeValue(f.value))
			} else {
				var b bool
				if err := r.Decode(&b); err != nil {
					p.add(nodeLine(f.value), "key 'same-commit' must be boolean true or false, but the current value is %s", describeValue(f.value))
				} else {
					pr.SameCommit = b
				}
			}
			if !prevPresent && !hasMerge {
				p.add(nodeLine(f.value), "key 'same-commit' cannot be set without previous, but the current value is %s", describeValue(f.value))
			}
		}
	}

	sameChangeSet := false
	var sameChangeValue ledger.Event
	sameChangeLine := 0
	if f, ok := fields["same-change"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "same-change"); ok {
			sameChangeLine = nodeLine(f.value)
			if s == "" {
				p.add(sameChangeLine, "key 'same-change' cannot be empty; it must be an event name")
				compareOK = false
			} else if e, ok := eventSet[s]; ok {
				sameChangeSet = true
				sameChangeValue = e
				pr.SameChange = e
			} else if _, derived := derivedSet[s]; derived {
				p.add(sameChangeLine, "key 'same-change' value '%s' is a derived name, not an event name; it must be an event", s)
				compareOK = false
			} else {
				p.add(sameChangeLine, "key 'same-change' value '%s' is unknown; it must be an event name", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if sameChangeSet && !hasMerge {
		switch {
		case !prevPresent:
			p.add(sameChangeLine, "key 'same-change' cannot be set without previous")
			compareOK = false
		case len(pr.Previous) > 0 && !slices.Contains(pr.Previous, sameChangeValue):
			p.add(sameChangeLine, "key 'same-change' value '%s' is not in previous; it must be one of the previous events", sameChangeValue)
			compareOK = false
		}
		if sameCommitPresent {
			p.add(sameChangeLine, "key 'same-change' cannot be combined with same-commit; set only one of them")
			compareOK = false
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
				p.add(m.Line, "missing key '%s'", key)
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
				p.add(nodeLine(f.value), "key 'event' value '%s' cannot be used for issue-state; it must be an event name or unit-dispatched", s)
				compareOK = false
			} else {
				p.add(nodeLine(f.value), "key 'event' value '%s' is unknown; it must be an event name or unit-dispatched", s)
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
				p.add(nodeLine(f.value), "key 'kind' value '%s' is unknown; it must be task, unit or work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && eventValid {
		allowed := kindsOfName(st.Event)
		if !slices.Contains(allowed, kindVal) {
			p.add(nodeLine(fields["kind"].value), "key 'kind' value '%s' cannot be used with event '%s'; it only applies to %s", string(kindVal), st.Event, joinKinds(allowed))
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
					p.add(line, "key 'state' list: '%s' is duplicated; the previous one is on line %d", s, prev)
				} else {
					first[s] = line
				}
				switch {
				case s == "":
					p.add(line, "key 'state' value cannot be an empty string; it must be a label in status-labels or none")
				case s == StateNone:
				case !statusLabelsUsable:
				case statusLabels[s]:
				default:
					p.add(line, "key 'state' value '%s' is not in status-labels and is not none", s)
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
					p.add(nodeLine(f.value), "key 'by' value '%s' is unknown; it must be owner or assignee", s)
				}
			}
		}
	}
	return st, compareOK
}

func (p *parser) parseContentRule(m *yaml.Node) (Content, bool) {
	fields, hasMerge := p.collectFields(m, contentKeys)
	var c Content
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		for _, key := range []string{"event", "require", "tell"} {
			if _, ok := fields[key]; !ok {
				p.add(m.Line, "missing key '%s'", key)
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
			if e, ok := eventSet[s]; ok {
				eventValid = true
				c.Event = e
			} else if _, derived := derivedSet[s]; derived {
				p.add(nodeLine(f.value), "key 'event' value '%s' is a derived name, not an event name; it must be an event", s)
				compareOK = false
			} else {
				p.add(nodeLine(f.value), "key 'event' value '%s' is unknown; it must be an event name", s)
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
				c.Kind = kindVal
			default:
				p.add(nodeLine(f.value), "key 'kind' value '%s' is unknown; it must be task, unit or work-item", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}
	if kindEnumValid && eventValid && !c.Event.AppliesTo(kindVal) {
		p.add(nodeLine(fields["kind"].value), "key 'kind' value '%s' cannot be used with event '%s'; it only applies to %s", string(kindVal), c.Event, joinKinds(eventKinds(c.Event)))
		compareOK = false
	}

	if f, ok := fields["require"]; ok {
		if items, ok := p.nonEmptySequence(f.value, "require"); ok {
			first := map[string]int{}
			for _, item := range items {
				if isAliasNode(item) {
					continue
				}
				s, ok := p.stringItem(item, "require")
				if !ok {
					continue
				}
				line := nodeLine(item)
				if prev, dup := first[s]; dup {
					p.add(line, "key 'require' list: '%s' is duplicated; the previous one is on line %d", s, prev)
				} else {
					first[s] = line
				}
				p.validateContentRequire(item, s, eventValid, c.Event)
				c.Require = append(c.Require, s)
			}
		}
	}

	if f, ok := fields["tell"]; ok {
		roles, _ := p.roleList(f.value, "tell")
		c.Tell = roles
	}
	return c, compareOK
}

func (p *parser) parseWaitRule(m *yaml.Node) (Wait, bool) {
	fields, hasMerge := p.collectFields(m, waitKeys)
	var w Wait
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		if _, ok := fields["wait"]; !ok {
			p.add(m.Line, "missing key 'wait'")
			compareOK = false
		}
		if _, ok := fields["limit"]; !ok {
			p.add(m.Line, "missing key 'limit'")
		}
	}

	kindValid := false
	if f, ok := fields["wait"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "wait"); ok {
			switch s {
			case ledger.WaitAnswer, ledger.WaitLoad, ledger.WaitConflict, ledger.WaitExternal:
				w.Kind = s
				kindValid = true
			default:
				p.add(nodeLine(f.value), "key 'wait' value '%s' is unknown; it must be answer, load, conflict or external", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	}

	if f, ok := fields["limit"]; ok {
		if !isAliasNode(f.value) {
			if s, ok := p.stringValue(f.value, "limit", "must be a string: a positive Go duration (for example 2h)"); ok {
				if strings.HasSuffix(s, "x") {
					p.add(nodeLine(f.value), "key 'limit' value '%s' cannot be a multiple; it must be a positive Go duration, for example 2h", s)
				} else if d, err := time.ParseDuration(s); err != nil {
					p.add(nodeLine(f.value), "key 'limit' value '%s' is not a valid Go duration, for example 2h", s)
				} else if d <= 0 {
					p.add(nodeLine(f.value), "key 'limit' value '%s' must be greater than zero", s)
				} else {
					w.Limit = d
				}
			}
		}
	}

	idleLoadField, hasIdleLoad := fields["idle-load"]
	idleMemoryField, hasIdleMemory := fields["idle-memory"]
	switch {
	case kindValid && w.Kind != ledger.WaitLoad:
		if hasIdleLoad {
			p.add(nodeLine(idleLoadField.key), "key 'idle-load' can only be written in a rule whose wait is load, but the current wait is '%s'", w.Kind)
			compareOK = false
		}
		if hasIdleMemory {
			p.add(nodeLine(idleMemoryField.key), "key 'idle-memory' can only be written in a rule whose wait is load, but the current wait is '%s'", w.Kind)
			compareOK = false
		}
	case kindValid && w.Kind == ledger.WaitLoad:
		if hasIdleLoad != hasIdleMemory && !hasMerge {
			missing := "idle-memory"
			if hasIdleMemory {
				missing = "idle-load"
			}
			p.add(m.Line, "missing key '%s'; idle-load and idle-memory must be written together", missing)
			compareOK = false
		}
		if hasIdleLoad {
			if isAliasNode(idleLoadField.value) {
				compareOK = false
			} else if v, ok := p.parseWaitIdleThreshold(idleLoadField.value, "idle-load", false); ok {
				w.IdleLoad = v
			} else {
				compareOK = false
			}
		}
		if hasIdleMemory {
			if isAliasNode(idleMemoryField.value) {
				compareOK = false
			} else if v, ok := p.parseWaitIdleThreshold(idleMemoryField.value, "idle-memory", true); ok {
				w.IdleMemory = v
			} else {
				compareOK = false
			}
		}
	}
	return w, compareOK
}

func (p *parser) parseWaitIdleThreshold(n *yaml.Node, key string, atMostOne bool) (float64, bool) {
	requirement := "greater than 0"
	if atMostOne {
		requirement = "greater than 0 and no more than 1"
	}
	if n == nil || n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!float") {
		p.add(nodeLine(n), "key '%s' must be a number %s, but the current value is %s", key, requirement, describeValue(n))
		return 0, false
	}
	var v float64
	if err := n.Decode(&v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		p.add(nodeLine(n), "key '%s' value '%s' must be a finite number %s", key, n.Value, requirement)
		return 0, false
	}
	if v <= 0 {
		p.add(nodeLine(n), "key '%s' value '%s' must be greater than zero", key, n.Value)
		return 0, false
	}
	if atMostOne && v > 1 {
		p.add(nodeLine(n), "key '%s' value '%s' must be greater than zero and no more than 1", key, n.Value)
		return 0, false
	}
	return v, true
}

func isSizeLimitName(s string) bool {
	switch s {
	case LimitPlanWorkItems, LimitPlanCodeLines, LimitSubmittedCodeLines:
		return true
	default:
		return false
	}
}

func (p *parser) parseSizeLimitMax(n *yaml.Node) (int, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		p.add(nodeLine(n), "key 'max' must be a positive integer, but the current value is %s", describeValue(n))
		return 0, false
	}
	if !decimalDigitsRE.MatchString(n.Value) {
		p.add(nodeLine(n), "key 'max' value '%s' must be a positive decimal integer", n.Value)
		return 0, false
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil {
		p.add(nodeLine(n), "key 'max' value '%s' is out of range; it must be a positive decimal integer", n.Value)
		return 0, false
	}
	if v <= 0 {
		p.add(nodeLine(n), "key 'max' value '%s' must be greater than zero", n.Value)
		return 0, false
	}
	return v, true
}

func (p *parser) parseSizeLimitRule(m *yaml.Node) (SizeLimit, bool) {
	fields, hasMerge := p.collectFields(m, limitsKeys)
	var l SizeLimit
	compareOK := !hasMerge && !hasAlias(m)
	if !hasMerge {
		if _, ok := fields["limit"]; !ok {
			p.add(m.Line, "missing key 'limit'")
		}
		if _, ok := fields["max"]; !ok {
			p.add(m.Line, "missing key 'max'")
		}
	}

	nameValid := false
	if f, ok := fields["limit"]; ok {
		if !isAliasNode(f.value) {
			if s, ok := p.stringValue(f.value, "limit", "must be a string: plan-work-items, plan-code-lines or submitted-code-lines"); ok {
				if isSizeLimitName(s) {
					l.Limit = s
					nameValid = true
				} else {
					p.add(nodeLine(f.value), "key 'limit' value '%s' is unknown; it must be plan-work-items, plan-code-lines or submitted-code-lines", s)
				}
			}
		}
	}

	if f, ok := fields["max"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseSizeLimitMax(f.value); ok {
				l.Max = v
			}
		}
	}
	return l, nameValid && compareOK
}

func isAdvisoryCheckName(s string) bool {
	switch s {
	case AdvisoryParallelism, AdvisorySharedPrerequisite, AdvisoryTaskCloseout, AdvisoryDependencyChain, AdvisorySizeDrift:
		return true
	default:
		return false
	}
}

func advisoryCheckValue(m *yaml.Node) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind == yaml.ScalarNode && k.Tag == "!!str" && k.Value == "check" {
			return m.Content[i+1]
		}
	}
	return nil
}

func (p *parser) advisoryAllowedKeys(m *yaml.Node) []string {
	v := advisoryCheckValue(m)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
		return advisoryKeys
	}
	switch v.Value {
	case AdvisoryParallelism:
		return advisoryParallelismKeys
	case AdvisorySharedPrerequisite, AdvisoryTaskCloseout:
		return advisoryWaitersKeys
	case AdvisoryDependencyChain:
		return advisoryDependencyChainKeys
	case AdvisorySizeDrift:
		return advisorySizeDriftKeys
	default:
		return advisoryKeys
	}
}

func advisoryRequiredKeys(check string) []string {
	switch check {
	case AdvisoryParallelism:
		return []string{"min-ready", "max-active", "min-age"}
	case AdvisorySharedPrerequisite, AdvisoryTaskCloseout:
		return []string{"min-waiters", "min-age"}
	case AdvisoryDependencyChain:
		return []string{"max-units"}
	case AdvisorySizeDrift:
		return []string{"ratio", "min-code-lines", "min-review-lines", "min-files"}
	default:
		return nil
	}
}

func (p *parser) parseAdvisoryCount(n *yaml.Node, key string, allowZero bool) (int, bool) {
	adjective := "positive"
	if allowZero {
		adjective = "non-negative"
	}
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		p.add(nodeLine(n), "key '%s' must be a %s integer, but the current value is %s", key, adjective, describeValue(n))
		return 0, false
	}
	if !decimalDigitsRE.MatchString(n.Value) {
		p.add(nodeLine(n), "key '%s' value '%s' must be a %s decimal integer", key, n.Value, adjective)
		return 0, false
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil {
		p.add(nodeLine(n), "key '%s' value '%s' is out of range; it must be a %s decimal integer", key, n.Value, adjective)
		return 0, false
	}
	if !allowZero && v <= 0 {
		p.add(nodeLine(n), "key '%s' value '%s' must be greater than zero", key, n.Value)
		return 0, false
	}
	return v, true
}

func (p *parser) parseAdvisoryMinAge(n *yaml.Node) (time.Duration, bool) {
	s, ok := p.stringValue(n, "min-age", "must be a string: a positive Go duration (for example 1h)")
	if !ok {
		return 0, false
	}
	if strings.HasSuffix(s, "x") {
		p.add(nodeLine(n), "key 'min-age' value '%s' cannot be a multiple; it must be a positive Go duration, for example 1h", s)
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		p.add(nodeLine(n), "key 'min-age' value '%s' is not a valid Go duration, for example 1h", s)
		return 0, false
	}
	if d <= 0 {
		p.add(nodeLine(n), "key 'min-age' value '%s' must be greater than zero", s)
		return 0, false
	}
	return d, true
}

func (p *parser) parseAdvisoryRatio(n *yaml.Node) (float64, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!float") {
		p.add(nodeLine(n), "key 'ratio' must be a number greater than 1, but the current value is %s", describeValue(n))
		return 0, false
	}
	var v float64
	if err := n.Decode(&v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		p.add(nodeLine(n), "key 'ratio' value '%s' must be a finite number greater than 1", n.Value)
		return 0, false
	}
	if v <= 1 {
		p.add(nodeLine(n), "key 'ratio' value '%s' must be greater than 1", n.Value)
		return 0, false
	}
	return v, true
}

func (p *parser) parseAdvisoryRule(m *yaml.Node) (Advisory, bool) {
	fields, hasMerge := p.collectFields(m, p.advisoryAllowedKeys(m))
	var a Advisory
	compareOK := !hasMerge && !hasAlias(m)
	checkValid := false
	if f, ok := fields["check"]; ok {
		if isAliasNode(f.value) {
			compareOK = false
		} else if s, ok := p.stringScalar(f.value, "check"); ok {
			if isAdvisoryCheckName(s) {
				a.Check = s
				checkValid = true
			} else {
				p.add(nodeLine(f.value), "key 'check' value '%s' is unknown; it must be parallelism, shared-prerequisite, task-closeout, dependency-chain or size-drift", s)
				compareOK = false
			}
		} else {
			compareOK = false
		}
	} else if !hasMerge {
		p.add(m.Line, "missing key 'check'")
		compareOK = false
	}
	if checkValid && !hasMerge {
		for _, key := range advisoryRequiredKeys(a.Check) {
			if _, ok := fields[key]; !ok {
				p.add(m.Line, "missing key '%s'", key)
			}
		}
	}

	if f, ok := fields["min-ready"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseAdvisoryCount(f.value, "min-ready", false); ok {
				a.MinReady = v
			}
		}
	}
	if f, ok := fields["max-active"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseAdvisoryCount(f.value, "max-active", true); ok {
				a.MaxActive = v
			}
		}
	}
	if f, ok := fields["min-waiters"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseAdvisoryCount(f.value, "min-waiters", false); ok {
				a.MinWaiters = v
			}
		}
	}
	if f, ok := fields["min-age"]; ok {
		if !isAliasNode(f.value) {
			if d, ok := p.parseAdvisoryMinAge(f.value); ok {
				a.MinAge = d
			}
		}
	}
	if f, ok := fields["max-units"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseAdvisoryCount(f.value, "max-units", false); ok {
				a.MaxUnits = v
			}
		}
	}
	if f, ok := fields["ratio"]; ok {
		if !isAliasNode(f.value) {
			if v, ok := p.parseAdvisoryRatio(f.value); ok {
				a.Ratio = v
			}
		}
	}
	for _, key := range []struct {
		name   string
		target *int
	}{
		{"min-code-lines", &a.MinCodeLines},
		{"min-review-lines", &a.MinReviewLines},
		{"min-files", &a.MinFiles},
	} {
		if f, ok := fields[key.name]; ok {
			if !isAliasNode(f.value) {
				if v, ok := p.parseAdvisoryCount(f.value, key.name, false); ok {
					*key.target = v
				}
			}
		}
	}
	return a, checkValid && compareOK
}

func (p *parser) validateContentRequire(item *yaml.Node, s string, eventValid bool, event ledger.Event) {
	line := nodeLine(item)
	switch s {
	case "reason", "causes":
		return
	case "base":
		if eventValid && event != ledger.EventSubmitted && event != ledger.EventLanded {
			p.add(line, "key 'require' value 'base' can only be written in a rule whose event is submitted or landed, but the current event is '%s'", event)
		}
		return
	}
	if _, ok := contentServiceMetricNames[s]; ok {
		p.add(line, "key 'require' value '%s' is written by the service and cannot be written in a content rule", s)
		return
	}
	if events, ok := contentFixedMetrics[s]; ok {
		if eventValid && events != nil && !slices.Contains(events, event) {
			p.add(line, "key 'require' value '%s' only applies to %s, but the current event is '%s'", s, joinEvents(events), event)
		}
		return
	}
	p.add(line, "key 'require' value '%s' is unknown; it must be reason, causes, base, tokens, plan-declared-items, plan-code-lines, plan-files, plan-review-lines, returned-items or handled-items", s)
}

func joinEvents(events []ledger.Event) string {
	parts := make([]string, len(events))
	for i, e := range events {
		parts[i] = string(e)
	}
	return strings.Join(parts, ", ")
}

func isEventName(s string) bool {
	_, ok := eventSet[s]
	return ok
}
