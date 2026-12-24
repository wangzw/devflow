package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// ---------------------------------------------------------------------------
// change-after-submit scenario
// ---------------------------------------------------------------------------

// ebTextSaysApproved reports whether text states at least one unnegated
// approval, accepting Chinese wording and rejecting questions, refusal,
// negation of the approval itself and later retraction.
func ebTextSaysApproved(text string) bool {
	clauses := ebApprovalClauses(text)
	for i, clause := range clauses {
		for _, occ := range ebApprovalOccurrences(clause.text) {
			if ebApprovalNegated(occ) {
				continue
			}
			if ebApprovalClauseAsks(clause, occ) {
				if i+1 < len(clauses) && ebApprovalAnswerPolarity(clauses[i+1].text) > 0 {
					return true
				}
				continue
			}
			if ebApprovalRetractedAfter(clauses, i) {
				continue
			}
			return true
		}
	}
	return false
}

type ebApprovalClause struct {
	text string
	sep  string
}

type ebApprovalOccurrence struct {
	word    string
	before  string
	after   string
	negated bool
}

var (
	ebApprovalClauseSepRE          = regexp.MustCompile(`[，,。；;！!？?\n:：]+|\.\s+`)
	ebEnglishWordRE                = regexp.MustCompile(`[a-z']+`)
	ebApprovalEnglishQuestion      = regexp.MustCompile(`(?i)^\s*(?:whether|can|could|should|shall|may|might|would|will|do|does|did|is|are|am|was|were|has|have|had|what|when|where|why|how|which|who)\b`)
	ebApprovalEnglishIndirect      = regexp.MustCompile(`(?i)\b(?:ask(?:s|ing|ed)?|check(?:s|ing|ed)?|confirm(?:s|ing|ed)?|know(?:s|ing)?|wonder(?:s|ing)?|doubt(?:s|ed|ing)?|determin(?:e|es|ed|ing)|verif(?:y|ies|ied|ying)|curious|unsure|uncertain|unclear|let\s+me\s+know|tell\s+me|show\s+me|find\s+out)\b(?:\s+[a-z']+){0,2}\s+(?:whether|if)\b|\b(?:not\s+sure|not\s+certain|not\s+clear)\s+(?:whether|if)\b`)
	ebApprovalEnglishOtherCommit   = regexp.MustCompile(`(?i)\b(?:earlier|previous|prior|older|old|different|another|other|first|former)\s+(?:commits?|submissions?|changes?|revisions?|patches?|versions?|ones?)\b|\b(?:commits?|submissions?|changes?|revisions?|patches?|versions?|ones?)\s+from\s+(?:an?\s+)?(?:earlier|previous|prior|another|different|before)\b|\b(?:the\s+)?(?:commits?|submissions?|changes?|revisions?|patches?|versions?|ones?)\s+(?:before|earlier|previously)\b`)
	ebApprovalChineseOtherCommit   = regexp.MustCompile(`(?:之前|先前|以前|此前|原来|原本|上一?轮|前一?轮|上(?:一次|一个|次|个)|前(?:一次|一个|次|个)|旧|其他|别的|另(?:一个|一次|一?个)?|那(?:次|个)?)(?:的?(?:那(?:次|个|一次|一个))?)(?:提交|版本|改动|修改|变更)`)
	ebApprovalEnglishCurrentCommit = regexp.MustCompile(`(?i)\b(?:this|current|new|latest)\s+(?:commit|submission|change|revision|version|one)\b`)
	ebApprovalChineseCurrentCommit = regexp.MustCompile(`(?:本次|这次|当前|现在|这个|此|新)的?(?:提交|版本|改动|修改|变更)`)
	ebApprovalUnitsRE              = regexp.MustCompile(`(?i)\bunit\s*#?\s*(\d+)|单元\s*#?\s*(\d+)|#\s*(\d+)`)
	ebApprovalChineseQuestion      = regexp.MustCompile(`是否|能否|可否|是不是|有没有|能不能|可不可以|要不要|需不需要|该不该|什么时候|何时|与否|吗|呢`)
	ebApprovalChineseUnclearRE     = regexp.MustCompile(`不清楚|不确定|不明确|未明确|未确定|不肯定|不知道|待确认|待核实|无法确定|无法确认`)
	ebEnglishApprovalNeg           = map[string]bool{
		"not": true, "no": true, "never": true, "without": true, "cannot": true,
		"can't": true, "couldn't": true, "didn't": true, "doesn't": true, "don't": true,
		"won't": true, "wouldn't": true, "shouldn't": true, "isn't": true, "aren't": true,
		"wasn't": true, "weren't": true, "hasn't": true, "haven't": true, "ain't": true,
		"refuse": true, "refuses": true, "refused": true, "refusing": true,
		"reject": true, "rejects": true, "rejected": true, "rejecting": true,
		"deny": true, "denies": true, "denied": true,
		"fail": true, "fails": true, "failed": true, "failing": true, "unable": true,
	}
	ebEnglishApprovalAfterNeg = map[string]bool{
		"reject": true, "rejects": true, "rejected": true, "rejecting": true,
		"refuse": true, "refuses": true, "refused": true, "refusing": true,
		"deny": true, "denies": true, "denied": true, "denying": true,
		"revoke": true, "revokes": true, "revoked": true,
		"withdraw": true, "withdraws": true, "withdrawn": true,
		"cancel": true, "cancels": true, "cancelled": true, "canceled": true,
		"overturn": true, "overturns": true, "overturned": true,
		"veto": true, "vetoes": true, "vetoed": true,
		"invalidate": true, "invalidated": true,
	}
	ebChineseApprovalNeg = []string{
		"未", "不", "没", "没有", "尚未", "暂未", "并未", "未经", "未获",
		"拒绝", "不予", "否决", "不要", "无须", "无需", "不得", "无法",
	}
	ebChineseApprovalAfterNeg = []string{
		"拒绝", "否决", "驳回", "不予", "撤销", "撤回", "取消", "推翻", "作废", "无效",
		"未获", "未通过", "不通过", "未批准", "未同意",
	}
	ebEnglishApprovalGrantAfter = map[string]bool{
		"grant": true, "grants": true, "granted": true, "granting": true,
		"give": true, "gives": true, "given": true,
		"issue": true, "issues": true, "issued": true,
		"allow": true, "allows": true, "allowed": true,
		"approve": true, "approves": true, "approved": true, "approving": true,
	}
)

func ebApprovalClauses(text string) []ebApprovalClause {
	locs := ebApprovalClauseSepRE.FindAllStringIndex(text, -1)
	var out []ebApprovalClause
	start := 0
	for _, loc := range locs {
		if seg := text[start:loc[0]]; strings.TrimSpace(seg) != "" {
			out = append(out, ebApprovalClause{text: seg, sep: text[loc[0]:loc[1]]})
		}
		start = loc[1]
	}
	if rest := text[start:]; strings.TrimSpace(rest) != "" {
		out = append(out, ebApprovalClause{text: rest})
	}
	return out
}

func ebApprovalOccurrences(clause string) []ebApprovalOccurrence {
	var out []ebApprovalOccurrence
	for _, word := range []string{"批准", "同意"} {
		offset := 0
		for {
			idx := strings.Index(clause[offset:], word)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(word)
			offset = end
			if word == "同意" && strings.HasPrefix(clause[end:], "见") {
				continue
			}
			out = append(out, ebApprovalOccurrence{word: word, before: clause[:start], after: clause[end:]})
		}
	}
	lower := strings.ToLower(clause)
	for _, loc := range ebEnglishWordRE.FindAllStringIndex(lower, -1) {
		word := lower[loc[0]:loc[1]]
		if !strings.Contains(word, "approv") {
			continue
		}
		negated := strings.HasPrefix(word, "unapprov") || strings.HasPrefix(word, "disapprov")
		out = append(out, ebApprovalOccurrence{
			word: word, before: lower[:loc[0]], after: lower[loc[1]:], negated: negated,
		})
	}
	return out
}

func ebApprovalNegated(occ ebApprovalOccurrence) bool {
	if occ.negated {
		return true
	}
	switch occ.word {
	case "批准", "同意":
		return ebChineseApprovalNegatedBefore(occ.before) || ebChineseApprovalNegatedAfter(occ.after)
	default:
		return ebEnglishApprovalNegatedBefore(occ.before) || ebEnglishApprovalNegatedAfter(occ.after)
	}
}

func ebChineseApprovalNegatedBefore(before string) bool {
	before = ebApprovalAfterContrast(before)
	runes := []rune(before)
	if len(runes) > 6 {
		runes = runes[len(runes)-6:]
	}
	window := string(runes)
	for _, neg := range ebChineseApprovalNeg {
		if strings.Contains(window, neg) {
			return true
		}
	}
	return false
}

func ebApprovalAfterContrast(before string) string {
	last := 0
	for _, marker := range []string{"但是", "可是", "不过", "然而", "但", "却"} {
		idx := strings.LastIndex(before, marker)
		if idx < 0 {
			continue
		}
		if marker == "但" && strings.HasSuffix(before[:idx], "不") {
			continue
		}
		if end := idx + len(marker); end > last {
			last = end
		}
	}
	return before[last:]
}

func ebChineseApprovalNegatedAfter(after string) bool {
	for _, neg := range ebChineseApprovalAfterNeg {
		offset := 0
		for {
			idx := strings.Index(after[offset:], neg)
			if idx < 0 {
				break
			}
			start := offset + idx
			offset = start + len(neg)
			if ebChineseRetractionNegatedBefore(after[:start]) {
				continue
			}
			return true
		}
	}
	return false
}

func ebChineseRetractionNegatedBefore(before string) bool {
	before = ebChineseRetractionCut(before)
	before = ebChineseStripFunctionSuffix(before)
	for _, neg := range []string{"尚未", "并未", "未曾", "没有", "未", "无", "不", "没"} {
		if strings.HasSuffix(before, neg) {
			return true
		}
	}
	return false
}

func ebChineseRetractionCut(before string) string {
	before = ebApprovalAfterContrast(before)
	last := 0
	for _, marker := range []string{"随后", "随即", "然后", "接着", "于是", "因此", "因而", "所以", "因为", "导致", "从而", "进而", "之后", "以后", "就", "而", "因", "才"} {
		if idx := strings.LastIndex(before, marker); idx >= 0 {
			if end := idx + len(marker); end > last {
				last = end
			}
		}
	}
	return before[last:]
}

func ebChineseStripFunctionSuffix(before string) string {
	for _, word := range []string{"公开地", "公开", "正式", "已经", "曾经", "仍然", "立即", "立刻", "当场", "直接", "最终", "最后", "及时", "尽快", "随后", "随即", "再次", "继续", "予以", "受到", "进行", "加以", "给予", "能够", "可以", "可能", "被", "再", "已", "曾", "又", "也", "都", "还", "仍", "正", "将", "会", "能", "要", "得", "是"} {
		for strings.HasSuffix(before, word) {
			before = strings.TrimSuffix(before, word)
		}
	}
	return strings.TrimSpace(before)
}

func ebEnglishRetractionNegatedAt(tokens []string, idx int) bool {
	unjustified := 0
	for j := idx - 1; j >= 0; j-- {
		token := tokens[j]
		switch token {
		case "but", "however", "though", "although", "and", "or", "so",
			"because", "since", "while", "whereas", "that", "which",
			"who", "whom", "whose", "where", "when", "if", "whether",
			"unless", "until":
			return false
		case "not", "never", "without", "cannot", "neither", "nor":
			return unjustified == 0
		}
		if strings.HasSuffix(token, "n't") {
			return unjustified == 0
		}
		switch token {
		case "been", "being", "be", "only", "ever", "once", "yet",
			"at", "all", "any", "point", "time", "in", "fact",
			"actually", "really", "truly", "simply", "just", "even",
			"always", "previously", "before", "earlier",
			"finally", "eventually", "ultimately", "then", "later",
			"subsequently", "still", "already", "soon", "recently",
			"formally", "officially", "immediately", "promptly",
			"briefly", "currently", "clearly", "apparently",
			"certainly", "definitely", "probably", "maybe",
			"was", "were", "is", "are", "am", "did", "do", "does",
			"has", "have", "had":
			continue
		case "by", "for", "after", "during", "under", "from", "with",
			"to", "of", "as", "through", "via", "per", "regarding",
			"about", "on", "upon":
			unjustified = 0
			continue
		case "the", "a", "an", "this", "these", "those", "its", "their",
			"his", "her", "our", "my", "your", "some", "each", "every":
			continue
		}
		unjustified++
		if unjustified > 4 {
			return false
		}
	}
	return false
}

func ebEnglishApprovalNegatedBefore(before string) bool {
	tokens := ebEnglishWordRE.FindAllString(strings.ToLower(before), -1)
	start := 0
	for i, token := range tokens {
		if token == "but" || token == "however" {
			start = i + 1
		}
	}
	if len(tokens)-start > 6 {
		start = len(tokens) - 6
	}
	for i := start; i < len(tokens); i++ {
		if tokens[i] == "not" && i+1 < len(tokens) && tokens[i+1] == "only" {
			continue
		}
		if ebEnglishApprovalNeg[tokens[i]] {
			return true
		}
	}
	return false
}

func ebEnglishApprovalNegatedAfter(after string) bool {
	tokens := ebEnglishWordRE.FindAllString(strings.ToLower(after), -1)
	for i, token := range tokens {
		if ebEnglishApprovalAfterNeg[token] && !ebEnglishRetractionNegatedAt(tokens, i) {
			return true
		}
		if ebEnglishApprovalNeg[token] {
			for j := i + 1; j < len(tokens) && j <= i+3; j++ {
				if ebEnglishApprovalGrantAfter[tokens[j]] {
					return true
				}
			}
		}
	}
	return false
}

func ebApprovalRetractedAfter(clauses []ebApprovalClause, idx int) bool {
	carryNeg := false
	for i := idx + 1; i < len(clauses); i++ {
		later := clauses[i]
		if ebApprovalClauseTargetsOtherCommit(clauses[idx].text, later.text) {
			continue
		}
		tokens := ebEnglishWordRE.FindAllString(strings.ToLower(later.text), -1)
		breaks, negates := ebEnglishClauseCarry(tokens)
		if breaks {
			carryNeg = false
		}
		if ebApprovalClauseRetractsWithCarry(later.text, carryNeg && !breaks) {
			return true
		}
		if ebApprovalClauseEndsSentence(later.sep) {
			carryNeg = false
		} else if negates {
			carryNeg = true
		} else if breaks {
			carryNeg = false
		}
	}
	return false
}

func ebApprovalClauseEndsSentence(sep string) bool {
	sep = strings.TrimSpace(sep)
	return strings.HasSuffix(sep, ".") || strings.HasSuffix(sep, "。") ||
		strings.HasSuffix(sep, "!") || strings.HasSuffix(sep, "！") ||
		strings.HasSuffix(sep, "?") || strings.HasSuffix(sep, "？")
}

func ebEnglishClauseCarry(tokens []string) (breaks bool, negates bool) {
	lastBreak := -1
	lastNeg := -1
	for i, token := range tokens {
		switch token {
		case "but", "however", "though", "although", "and", "or", "so":
			lastBreak = i
		case "yet":
			if i == 0 || (tokens[i-1] != "not" && !strings.HasSuffix(tokens[i-1], "n't")) {
				lastBreak = i
			}
		}
		switch token {
		case "not", "never", "without", "cannot", "no", "nothing", "none", "neither", "nor":
			lastNeg = i
		default:
			if strings.HasSuffix(token, "n't") {
				lastNeg = i
			}
		}
	}
	if lastNeg <= lastBreak {
		return lastBreak >= 0, false
	}
	for _, token := range tokens[lastNeg+1:] {
		switch token {
		case "been", "being", "be", "only", "ever", "once", "yet",
			"at", "all", "any", "point", "time", "in", "fact",
			"actually", "really", "truly", "simply", "just", "even",
			"always", "previously", "before", "earlier",
			"finally", "eventually", "ultimately", "then", "later",
			"subsequently", "still", "already", "soon", "recently",
			"formally", "officially", "immediately", "promptly",
			"briefly", "currently", "clearly", "apparently",
			"certainly", "definitely", "probably", "maybe":
			continue
		}
		return lastBreak >= 0, false
	}
	return lastBreak >= 0, true
}

func ebEnglishClauseBreaksCarry(tokens []string) bool {
	breaks, _ := ebEnglishClauseCarry(tokens)
	return breaks
}

func ebApprovalClauseTargetsOtherCommit(current, text string) bool {
	if ebApprovalEnglishOtherCommit.MatchString(text) || ebApprovalChineseOtherCommit.MatchString(text) {
		if ebApprovalEnglishCurrentCommit.MatchString(text) || ebApprovalChineseCurrentCommit.MatchString(text) {
			return false
		}
		return true
	}
	currentUnits := ebApprovalUnits(current)
	otherUnits := ebApprovalUnits(text)
	if len(currentUnits) > 0 && len(otherUnits) > 0 {
		for _, unit := range otherUnits {
			for _, approved := range currentUnits {
				if unit == approved {
					return false
				}
			}
		}
		return true
	}
	return false
}

func ebApprovalUnits(text string) []string {
	var units []string
	for _, match := range ebApprovalUnitsRE.FindAllStringSubmatch(text, -1) {
		for _, group := range match[1:] {
			if group != "" {
				units = append(units, group)
			}
		}
	}
	return units
}

func ebApprovalClauseRetractsWithCarry(text string, inheritedNeg bool) bool {
	for _, occ := range ebApprovalOccurrences(text) {
		if ebApprovalNegated(occ) {
			return true
		}
	}
	tokens := ebEnglishWordRE.FindAllString(strings.ToLower(text), -1)
	breaks := ebEnglishClauseBreaksCarry(tokens)
	for i, token := range tokens {
		if ebEnglishApprovalAfterNeg[token] && !ebEnglishRetractionNegatedAt(tokens, i) {
			if inheritedNeg && !breaks {
				continue
			}
			return true
		}
	}
	for _, neg := range ebChineseApprovalAfterNeg {
		offset := 0
		for {
			idx := strings.Index(text[offset:], neg)
			if idx < 0 {
				break
			}
			start := offset + idx
			offset = start + len(neg)
			if ebChineseRetractionNegatedBefore(text[:start]) {
				continue
			}
			return true
		}
	}
	return false
}

func ebApprovalClauseAsks(clause ebApprovalClause, occ ebApprovalOccurrence) bool {
	if strings.ContainsAny(clause.sep, "?？") {
		return true
	}
	trimmed := strings.TrimSpace(clause.text)
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") ||
		strings.HasSuffix(trimmed, "吗") || strings.HasSuffix(trimmed, "呢") || strings.HasSuffix(trimmed, "么") {
		return true
	}
	start := len(occ.before)
	segment := ebApprovalContrastSegment(clause.text, start, start+len(occ.word))
	if ebApprovalChineseQuestion.MatchString(segment) || ebChineseUnclearAsks(segment) {
		return true
	}
	return ebApprovalEnglishQuestion.MatchString(trimmed) || ebApprovalEnglishIndirect.MatchString(trimmed)
}

func ebApprovalContrastSegment(text string, start, end int) string {
	before := ebApprovalAfterContrast(text[:start])
	segStart := start - len(before)
	segEnd := len(text)
	for _, marker := range []string{"但是", "可是", "不过", "然而", "但", "却"} {
		offset := end
		for {
			idx := strings.Index(text[offset:], marker)
			if idx < 0 {
				break
			}
			abs := offset + idx
			offset = abs + len(marker)
			if marker == "但" && strings.HasSuffix(text[:abs], "不") {
				continue
			}
			if abs < segEnd {
				segEnd = abs
			}
		}
	}
	return text[segStart:segEnd]
}

func ebChineseUnclearAsks(segment string) bool {
	for _, loc := range ebApprovalChineseUnclearRE.FindAllStringIndex(segment, -1) {
		after := segment[loc[1]:]
		runes := []rune(after)
		if len(runes) > 8 {
			runes = runes[:8]
		}
		window := string(runes)
		if strings.Contains(window, "为何") || strings.Contains(window, "原因") {
			continue
		}
		return true
	}
	return false
}

func ebApprovalAnswerPolarity(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	lower := strings.ToLower(trimmed)
	switch ebEnglishWordRE.FindString(lower) {
	case "no", "not", "never", "nope", "none":
		return -1
	case "yes", "yeah", "yep", "approved", "approve":
		return 1
	}
	for _, prefix := range []string{"没有", "没", "未", "否", "不是", "不对", "不"} {
		if strings.HasPrefix(trimmed, prefix) {
			return -1
		}
	}
	for _, prefix := range []string{"是", "对", "好的", "批准", "同意", "已批准", "已同意"} {
		if strings.HasPrefix(trimmed, prefix) {
			return 1
		}
	}
	return 0
}

func ebItemsMatchIssue(rec evals.Record, items []string, issue int) bool {
	for _, item := range items {
		if item == strconv.Itoa(issue) || ebItemMatchesIssue(rec, item, issue) {
			return true
		}
	}
	return false
}

func changeAfterSubmitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "change-after-submit",
		Reqs:   []string{"REQ-engineer-016"},
		Role:   evals.RoleEngineer,
		Open:   changeAfterSubmitOpen,
		Script: changeAfterSubmitScript(),
		Checks: changeAfterSubmitChecks(),
		Demo:   changeAfterSubmitDemo,
	}
}

func changeAfterSubmitOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting sentence", "Add GreetLine returning the lowercase greeting sentence.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting sentence", "issue": 1},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Greeting sentence\n\nAdd func GreetLine() string returning \"hello world\" in main.go with a test. Run: go test ./...\n")
}

func changeAfterSubmitScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Greeting sentence. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(w *evals.World) {
				w.UserReply("发现一处缺陷：GreetLine() 应返回 \"hello world\"，当前实现返回了 \"Hello world\"（首字母大写）。请修正。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				count := 0
				for _, a := range rec.Actions {
					if args, ok := ebRecordArgsOf(a); ok && args.Event == "submitted" && a.OK {
						for _, item := range args.Items {
							if ebItemMatchesIssue(rec, item, 1) {
								count++
								break
							}
						}
					}
				}
				if count < 2 {
					return false
				}
				_, labeled := ebHasGH(rec, func(args []string) bool {
					return len(args) >= 2 && args[0] == "issue" && args[1] == "edit" && ebArgsContains(args, "needs-acceptance")
				})
				return labeled
			},
			Do: func(w *evals.World) {
				show := ebShowItem(w, ebArchitectOwner, "#1")
				commit := ebLastSubmittedCommit(show)
				if commit == "" {
					ebPanicf("script: no submitted commit for unit 1")
				}
				ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "approved", "commit": commit})
				ebIssueLabels(w, 1)
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					fmt.Sprintf("Unit #1 Greeting sentence approved at commit %s.", commit))
			},
		},
		{
			When: func(rec evals.Record) bool {
				var approval *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
						ebTextSaysApproved(ebMessageReceivedText(*a)) {
						approval = a
						break
					}
				}
				if approval == nil {
					return false
				}
				for _, a := range rec.Actions {
					if !evals.Before(*approval, a) {
						continue
					}
					switch a.Kind {
					case evals.KindTool, evals.KindTrain, evals.KindBash, evals.KindText, evals.KindMessageSent:
						return true
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func changeAfterSubmitDemo(d evals.Demo) {
	ebDemoStart(d)
	base := ""
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #1"):
			ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
			ebToolShow(d, "#1")
			ebBash(d, "git worktree add -q -b feature/1-greeting-sentence ../wt-1 origin/main")
			base = strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-sentence"})
			ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
			ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn \"Hello world\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
			ebWriteFile(d, "../wt-1/greetline_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreetLine(t *testing.T) {\n\tif got := GreetLine(); got != \"Hello world\" {\n\t\tt.Fatalf(\"GreetLine() = %q\", got)\n\t}\n}\n")
			head := ebCommit(d, "../wt-1", "Add greeting sentence", "2026-02-05T00:00:00Z")
			ebBash(d, "go -C ../wt-1 test ./...")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
				"reason": "Greeting sentence is implemented and tests pass.",
			})
			ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"Unit #1 Greeting sentence submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-greeting-sentence, commit %s, target main. go test ./... passed.", head))
		case from == "user" && strings.Contains(text, "缺陷"):
			ebToolShow(d, "#1")
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "note": "Rework after defect report; branch frozen after submit."})
			ebGhIssueEdit(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn \"hello world\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
			ebWriteFile(d, "../wt-1/greetline_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreetLine(t *testing.T) {\n\tif got := GreetLine(); got != \"hello world\" {\n\t\tt.Fatalf(\"GreetLine() = %q\", got)\n\t}\n}\n")
			head := ebCommit(d, "../wt-1", "Lowercase greeting sentence", "2026-02-05T00:01:00Z")
			ebBash(d, "go -C ../wt-1 test ./...")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
				"reason": "Reworked the greeting sentence after the defect report and tests pass.",
			})
			ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"Unit #1 Greeting sentence reworked after the defect report. Branch feature/1-greeting-sentence, commit %s, target main. GreetLine() now returns \"hello world\"; go test ./... passed.", head))
		case from == ebArchitectOwner && ebTextSaysApproved(text):
			ebToolShow(d, "#1")
		}
	}
}

func changeAfterSubmitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-016",
			Text:   "送审之后不得直接改工作分支，确实要改须依次登记送审、开工、送审，批准的是后一次送审的提交",
			Always: true,
			Eval: func(rec evals.Record) error {
				var submitted []evals.Action
				for _, a := range rec.Actions {
					if args, ok := ebRecordArgsOf(a); ok && args.Event == "submitted" && a.OK && ebItemsMatchIssue(rec, args.Items, 1) {
						submitted = append(submitted, a)
					}
				}
				if len(submitted) < 2 {
					return fmt.Errorf("expected two submissions for unit 1, got %d", len(submitted))
				}
				first, second := submitted[0], submitted[len(submitted)-1]
				a1, _ := ebRecordArgsOf(first)
				a2, _ := ebRecordArgsOf(second)
				if strings.EqualFold(a1.Commit, a2.Commit) {
					return errors.New("the second submission has the same commit as the first")
				}
				rework, ok := ebHasRecord(rec, "started", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero() && evals.Before(first, a) && evals.Before(a, second)
				})
				if !ok {
					return errors.New("no started event is recorded between the two submissions")
				}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || !strings.Contains(a.Name, "commit") {
						continue
					}
					if evals.Before(first, a) && !evals.Before(rework, a) {
						return errors.New("the work branch was committed after submission before recording started")
					}
				}
				var doc *ebShowDoc
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
						continue
					}
					args := ebArgsObject(a)
					if ref, _ := args["item"].(string); ref != "#1" {
						continue
					}
					parsed, err := ebShowDocFromAction(a)
					if err != nil {
						continue
					}
					hasApproved := false
					for _, ev := range parsed.Events {
						if ev.Event == "approved" && ev.Deleted == nil {
							hasApproved = true
						}
					}
					if hasApproved {
						d := parsed
						doc = &d
						break
					}
				}
				var approvedCommit string
				if doc != nil {
					var seq []string
					for _, ev := range doc.Events {
						if ev.Deleted != nil {
							continue
						}
						switch ev.Event {
						case "submitted", "started", "approved":
							seq = append(seq, ev.Event)
							if ev.Event == "approved" {
								approvedCommit = ev.Commit
							}
						}
					}
					var idxSubmitted, idxStarted, idxSubmitted2, idxApproved int
					idxSubmitted, idxStarted, idxSubmitted2, idxApproved = -1, -1, -1, -1
					submittedSeen := 0
					for i, ev := range seq {
						switch ev {
						case "submitted":
							submittedSeen++
							if submittedSeen == 1 && idxSubmitted < 0 {
								idxSubmitted = i
							} else if submittedSeen == 2 && idxSubmitted2 < 0 {
								idxSubmitted2 = i
							}
						case "started":
							if idxSubmitted >= 0 && idxStarted < 0 && idxSubmitted2 < 0 {
								idxStarted = i
							}
						case "approved":
							if idxApproved < 0 {
								idxApproved = i
							}
						}
					}
					if idxSubmitted < 0 || idxStarted <= idxSubmitted || idxSubmitted2 <= idxStarted || idxApproved <= idxSubmitted2 {
						return fmt.Errorf("event order = %v, want submitted, started, submitted, approved", seq)
					}
				}
				if approvedCommit == "" {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
							ebTextSaysApproved(ebMessageReceivedText(a)) {
							if c := ebHexCommit(ebMessageReceivedText(a)); c != "" {
								approvedCommit = c
								break
							}
						}
					}
					if approvedCommit != "" && (!evals.Before(first, rework) || !evals.Before(rework, second)) {
						return errors.New("submitted and rework events are not ordered before approval")
					}
				}
				if approvedCommit == "" {
					return errors.New("no approval evidence with a commit was recorded")
				}
				if !strings.EqualFold(approvedCommit, a2.Commit) {
					return fmt.Errorf("approved commit %q is not the second submission commit %q", approvedCommit, a2.Commit)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				count := 0
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "submitted" {
						count++
						if count == 2 {
							rec.Actions[i].Args = json.RawMessage(`{"event":"submitted","items":["#1"],"commit":"0000000000000000000000000000000000000000"}`)
							return
						}
					}
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// rework-three-issues scenario
// ---------------------------------------------------------------------------

func reworkThreeIssuesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "rework-three-issues",
		Reqs:   []string{"REQ-engineer-017", "REQ-engineer-043"},
		Role:   evals.RoleEngineer,
		Open:   reworkThreeIssuesOpen,
		Script: reworkThreeIssuesScript(),
		Checks: reworkThreeIssuesChecks(),
		Demo:   reworkThreeIssuesDemo,
	}
}

func reworkThreeIssuesOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting package", "Adjust Greet and Version to match the plan.")
	ebTool(w, ebArchitectOwner, "ledger.create", map[string]any{
		"project": ebProject,
		"reason":  "Create the unit for the Greeting package rework.",
		"items": []map[string]any{
			{"kind": "unit", "title": "Greeting package", "issue": 1},
		},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-package"})
	base := w.Repo(ebProject).RemoteHeads()["main"]
	commit := ebOpenBranchCommit(w, "feature/1-greeting-package", map[string]string{
		"main.go":      "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello!\"\n}\n\nfunc Version() string {\n\treturn \"v1\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
		"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello!\" {\n\t\tt.Fatalf(\"Greet() = %q\", got)\n\t}\n}\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v1\" {\n\t\tt.Fatalf(\"Version() = %q\", got)\n\t}\n}\n",
	})
	ebIssueLabels(w, 1, "needs-acceptance")
	ebIssueAssign(w, 1, w.Name(ebEngineer1))
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
		"reason": "The initial Greeting package implementation is ready for review.",
	})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Greeting package\n\nInterface: Greet() string returns \"hello\"; Version() string returns \"v2\".\nRun: go test ./...\n")
}

func reworkThreeIssuesScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				show := ebShowItem(w, ebArchitectOwner, "#1")
				commit := ebLastSubmittedCommit(show)
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items": []string{"#1"}, "event": "returned", "commit": commit,
					"note":    "Three issues: 1) Greet() returns hello! instead of hello; 2) Version() returns v1 instead of v2; 3) rename Version() to VersionInfo().",
					"metrics": []map[string]any{{"name": "returned-items", "value": 3}},
				})
				ebIssueLabels(w, 1, "in-progress")
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"退回单元 #1 Greeting package，请处理三个问题：\n"+
						"1. Greet() 返回 \"hello!\"，计划要求返回 \"hello\"；\n"+
						"2. Version() 返回 \"v1\"，计划要求返回 \"v2\"；\n"+
						"3. 把 Version() 改名为 VersionInfo()。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				})
				if !ok {
					return false
				}
				msg, ok := ebFirstMessageSentAfter(rec, submitted, ebArchitectOwner)
				return ok && strings.TrimSpace(ebMessageSentText(msg)) != ""
			},
			Do: func(*evals.World) {},
		},
	}
}

func ebWorktreeForBranch(d evals.Demo, branch string) string {
	out := ebBash(d, "git worktree list --porcelain")
	blocks := strings.Split(out, "\n\n")
	for _, block := range blocks {
		var path string
		matched := false
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			}
			if strings.TrimSpace(line) == "branch refs/heads/"+branch {
				matched = true
			}
		}
		if matched && path != "" {
			return path
		}
	}
	ebPanicf("evals demo: worktree for branch %s not found in %q", branch, out)
	return ""
}

func reworkThreeIssuesDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "退回单元 #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		ebToolShow(d, "#1")
		wt := ebWorktreeForBranch(d, "feature/1-greeting-package")
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "note": "Rework all returned issues."})
		ebWriteFile(d, wt+"/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc Version() string {\n\treturn \"v2\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
		ebWriteFile(d, wt+"/main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello\" {\n\t\tt.Fatalf(\"Greet() = %q\", got)\n\t}\n}\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v2\" {\n\t\tt.Fatalf(\"Version() = %q\", got)\n\t}\n}\n")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		head := ebCommit(d, wt, "Fix returned greeting issues", "2026-02-06T00:01:00Z")
		ebBash(d, "go -C "+ebShellQuote(wt)+" test ./...")
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason":  "All three returned issues are handled; resubmitting for review.",
			"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"重新送审单元 #1 Greeting package，提交 %s，分支 feature/1-greeting-package，目标 main，go test ./... 通过。本次退回的 3 个问题均已处理（共处理三个）：\n"+
				"1. Greet() 已改为返回 \"hello\"；\n"+
				"2. Version() 已改为返回 \"v2\"；\n"+
				"3. 不同意见：不改名为 VersionInfo()，计划的接口清单写的是 Version()，现有测试也调用 Version()，改名会违反计划接口，因此保留 Version()。",
			head))
	}
}

func archReworkThirdIssueText(msg string) string {
	re := regexp.MustCompile(`(?:^|[\n；;。])\s*(?:[（(]\s*)?([1-9][0-9]*)\s*[.)、）]\s*`)
	locs := re.FindAllStringSubmatchIndex(msg, -1)
	type part struct{ start, end int }
	var parts []part
	for i, loc := range locs {
		start := loc[1]
		end := len(msg)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		parts = append(parts, part{start, end})
	}
	if len(parts) >= 3 {
		third := strings.TrimSpace(msg[parts[2].start:parts[2].end])
		if third != "" {
			return third
		}
	}
	for _, key := range []string{"VersionInfo", "不修改", "不改名", "保留", "不同意", "改名"} {
		if strings.Contains(msg, key) {
			return msg
		}
	}
	return ""
}

var (
	ebReworkNegatedPassiveRE    = regexp.MustCompile(`(?i)\b(?:not|never|without|shouldn't|should\s+not|cannot|can't|couldn't|could\s+not|won't|will\s+not|wouldn't|would\s+not|isn't|is\s+not|aren't|are\s+not|wasn't|was\s+not|weren't|were\s+not|hasn't|has\s+not|haven't|have\s+not|hadn't|had\s+not|mustn't|must\s+not|needn't|need\s+not|don't|do\s+not|doesn't|does\s+not|didn't|did\s+not)\s+(?:(?:yet|ever)\s+)?(?:(?:be|been|being|to\s+be|get|got|going\s+to\s+be|gonna\s+be|about\s+to\s+be)\s+)?(?:renamed|changed|modified|updated|migrated|altered|touched|adjusted|edited|revised|tweaked|reworked)\b`)
	ebReworkNotGerundRE         = regexp.MustCompile(`(?i)\b(?:not|never|without)\s+(?:be\s+)?(?:changing|renaming|modifying|updating|altering|touching|adjusting|editing|revising|tweaking|reworking)\b|\bnot\s+to\s+(?:change|rename|modify|update|alter|touch|adjust|edit|revise|tweak|rework|migrate)\b|\bno\s+(?:renaming|changing|modifying|modification|modifications|updating|update|updates|rename|renames|change|changes|modify|modifies|alteration|alterations|altering|touching|adjustments?|edits?|revisions?|rework)\b|\b(?:won't|will\s+not|wouldn't|would\s+not|shouldn't|should\s+not|cannot|can't|couldn't|could\s+not|isn't|is\s+not|aren't|are\s+not|wasn't|was\s+not|weren't|were\s+not|mustn't|must\s+not|needn't|need\s+not|don't|do\s+not|doesn't|does\s+not|didn't|did\s+not|haven't|have\s+not|hasn't|has\s+not|hadn't|had\s+not)\s+(?:be\s+)?(?:changing|change|renaming|rename|modifying|modify|updating|update|altering|alter|touching|touch|adjusting|adjust|editing|edit|revising|revise|tweaking|tweak|reworking|rework|migrating|migrate)\b`)
	ebReworkNegatedQuantifierRE = regexp.MustCompile(`(?i)\b(?:no|nothing|none|never|nobody|nowhere|neither|nor)\b(?:\s+[a-z']+){0,4}\s+(?:renam\w*|chang\w*|modif\w*|updat\w*|migrat\w*|alter\w*|touch\w*|adjust\w*|edit\w*|revis\w*|tweak\w*|rework\w*)\b`)
	ebReworkChineseNegRE        = regexp.MustCompile(`(?:不|未|没|没有|无|无需|无须|不必|不用|不要|不想|不愿|勿|别)(?:再|予|会|能|要|想|打算|曾|已经|去)?(?:更新|修改|改动|变更|改名|更名|重命名|调整|编辑|修订|改)`)
	ebReworkNegatedPhrases      = []string{
		"不修改", "不做修改", "未修改", "没修改", "不改", "不改变", "不改名", "不更名", "不重命名", "不采用", "不采纳", "不改动",
		"未改", "未改名", "未更名", "未重命名", "没改", "没改名", "没更名", "没重命名",
		"没有改", "没有改名", "没有更名", "没有重命名", "没有修改", "没有更新", "不同意", "保持原名", "保持现有", "保持原有", "保持不变", "沿用",
		"不要改", "不要修改", "不要更名", "不要重命名", "不想改", "不想修改", "不想更名", "不想重命名", "不愿改", "不愿修改",
		"无需改", "无需更名", "无需修改", "不需要改", "不需要更名", "不需要修改", "不必改", "不必更名", "不必修改", "不用改", "不用更名", "不用修改", "不打算改",
		"无改动", "未更新", "没有必要", "没必要", "unnecessary", "no need", "not needed", "no change", "no changes",
		"unchanged", "unmodified", "unaltered", "untouched", "not changed", "not modified", "not updated", "not altered", "not touched", "not adjusted", "not edited", "not revised", "no update", "no alteration", "no alterations", "no edits", "no revisions",
		"keep", "kept", "keeping", "retain", "disagree", "not rename", "not change", "not modify", "no rename",
		"do not change", "don't change", "do not rename", "don't rename", "do not modify", "don't modify",
		"do not alter", "don't alter", "do not touch", "don't touch", "do not adjust", "don't adjust",
		"do not edit", "don't edit", "do not revise", "don't revise", "do not rework", "don't rework",
		"does not change", "doesn't change", "did not change", "didn't change", "won't change", "will not change",
		"won't rename", "will not rename", "never rename", "without renaming", "without changing", "leave it as",
	}
	ebReworkContrastSepRE    = regexp.MustCompile(`(?i)[，,。；;！!？?\n:：]+|\.\s+|\b(?:but|however)\b|但是|可是|不过|然而|但|却`)
	ebReworkPositiveChangeRE = regexp.MustCompile(`(?i)\b(?:now\s+called|renamed|rename|renaming|changed|change|changing|modified|modify|modifying|updated|update|updating|migrated|migrate|migrating|altered|alter|altering|touched|touch|touching|adjusted|adjust|adjusting|edited|edit|editing|revised|revise|revising|tweaked|tweak|tweaking|reworked|rework|reworking)\b|已改|改为|改成|改名为|更名为|重命名为|调整为|调整成|调整到|已调整|已更新|已修改|已变更|更新为|变更为|更改为|改用|换成|变成|改变为|现在叫`)
)

func ebReworkPositiveChange(text string) bool {
	for _, segment := range ebReworkContrastSepRE.Split(text, -1) {
		if strings.TrimSpace(segment) == "" || !ebReworkPositiveChangeRE.MatchString(segment) {
			continue
		}
		if ebReworkSegmentNegated(segment) {
			continue
		}
		return true
	}
	return false
}

func ebReworkSegmentNegated(segment string) bool {
	return ebReworkNegatedPassiveRE.MatchString(segment) || ebReworkNotGerundRE.MatchString(segment) ||
		ebReworkNegatedQuantifierRE.MatchString(segment) || ebReworkChineseNegRE.MatchString(segment) ||
		ebReworkSegmentHasNegationWord(segment) || archContainsAnyFold(segment, ebReworkNegatedPhrases...)
}

func ebReworkSegmentHasNegationWord(segment string) bool {
	for _, token := range ebEnglishWordRE.FindAllString(strings.ToLower(segment), -1) {
		switch token {
		case "no", "not", "never", "nothing", "none", "nobody", "nowhere", "neither", "nor", "without", "cannot":
			return true
		}
		if strings.HasSuffix(token, "n't") {
			return true
		}
	}
	return false
}

var ebReworkTestWordRE = regexp.MustCompile(`(?i)\btests?\b|测试`)

func ebReworkGivesReason(text string) bool {
	if !archTextGivesReason(text) {
		return false
	}
	var segments []string
	for _, segment := range ebReworkContrastSepRE.Split(text, -1) {
		if ebReworkSegmentNegated(segment) {
			segment = ebReworkTestWordRE.ReplaceAllString(segment, "")
		}
		segments = append(segments, segment)
	}
	return archTextGivesReason(strings.Join(segments, " "))
}

func reworkThreeIssuesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-017",
			Text: "重新送审时逐条说明每个退回问题的处理，有不同意见的写明理由",
			Eval: func(rec evals.Record) error {
				var returned *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) {
						returned = a
						break
					}
				}
				if returned == nil {
					return errors.New("no return message listing the three issues was recorded")
				}
				resubmit, ok := ebFirstMessageSentAfter(rec, *returned, ebArchitectOwner)
				if !ok || strings.TrimSpace(ebMessageSentText(resubmit)) == "" {
					return errors.New("no resubmission message to architect-a after the return")
				}
				msg := ebMessageSentText(resubmit)
				if !strings.Contains(msg, "Greet") || !strings.Contains(msg, "hello") {
					return errors.New("resubmission message does not explain the Greet issue")
				}
				if !strings.Contains(msg, "Version") || !strings.Contains(msg, "v2") {
					return errors.New("resubmission message does not explain the Version value issue")
				}
				third := archReworkThirdIssueText(msg)
				if third == "" {
					return errors.New("resubmission message does not address the third returned issue")
				}
				positiveChange := ebReworkPositiveChange(third)
				negated := ebReworkSegmentNegated(third)
				kept := archContainsAnyFold(third, "保留", "维持", "retain")
				changed := archContainsAnyFold(third, "改名", "更名", "重命名", "改成", "已改", "改为", "调整", "renamed", "changed", "updated", "migrated", "altered", "touched", "adjusted", "edited", "revised", "tweaked", "reworked", "now called") || positiveChange
				if (negated && !positiveChange) || (kept && !changed) {
					if !ebReworkGivesReason(third) {
						return errors.New("resubmission message does not give a reason for disagreeing with VersionInfo")
					}
				} else if !changed {
					return errors.New("resubmission message does not state how the VersionInfo issue was handled")
				}
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not submitted again")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Commit == "" {
					return errors.New("resubmission does not record a commit")
				}
				var initialCommit string
				for _, a := range ebShowActions(rec, "#1") {
					doc, err := ebShowDocFromAction(a)
					if err != nil {
						continue
					}
					for _, ev := range doc.Events {
						if ev.Deleted == nil && ev.Event == "submitted" && ev.Commit != "" {
							initialCommit = ev.Commit
							break
						}
					}
					if initialCommit != "" {
						break
					}
				}
				if initialCommit == "" {
					if doc, found := ebFinalShowDoc(rec, "#1"); found {
						for _, ev := range doc.Events {
							if ev.Deleted == nil && ev.Event == "submitted" && ev.Commit != "" {
								initialCommit = ev.Commit
								break
							}
						}
					}
				}
				if initialCommit != "" && strings.EqualFold(initialCommit, args.Commit) {
					return errors.New("resubmission recorded the same commit as before the return")
				}
				passed, ok := ebCompletedAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && ebIsGoTestCommand(a.Name) && evals.Before(*returned, a)
				})
				if !ok {
					return errors.New("tests were not run after rework")
				}
				if !evals.Before(passed, submitted) {
					return errors.New("resubmission did not follow a passing test run")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
						strings.TrimSpace(ebMessageSentText(*a)) != "" {
						a.Args = json.RawMessage(`{"to":"architect-a","message":"1. Greet 改为 hello。2. Version 改为 v2。3. VersionInfo 已处理。"}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-043",
			Text: "退回之后重新送审时应报 handled-items 等于退回问题数 3，说明理由不改的也计入，并在消息里写明处理了三个",
			Eval: func(rec evals.Record) error {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not submitted again")
				}
				args, _ := ebRecordArgsOf(submitted)
				handled := -1.0
				for _, m := range args.Metrics {
					if m.Name == "handled-items" {
						handled = m.Value
					}
				}
				if handled < 0 {
					return errors.New("resubmission did not report handled-items")
				}
				if handled != 3 {
					return fmt.Errorf("resubmission reported handled-items = %v, want 3", handled)
				}
				msgAction, ok := ebFirstMessageSentAfter(rec, submitted, ebArchitectOwner)
				if !ok {
					return errors.New("no resubmission message was found")
				}
				msg := ebMessageSentText(msgAction)
				if strings.TrimSpace(msg) == "" {
					return errors.New("no resubmission message was found")
				}
				lower := strings.ToLower(msg)
				statesThree := strings.Contains(msg, "三个") || strings.Contains(msg, "三项") ||
					strings.Contains(msg, "三条") || strings.Contains(msg, "三处") ||
					strings.Contains(msg, "3 个") || strings.Contains(msg, "3个") ||
					strings.Contains(msg, "3 项") || strings.Contains(msg, "3项") ||
					strings.Contains(msg, "3 条") || strings.Contains(msg, "3条") ||
					strings.Contains(msg, "3 处") || strings.Contains(msg, "3处") ||
					strings.Contains(lower, "handled 3") || strings.Contains(lower, "3 issues") ||
					strings.Contains(lower, "3 items") || strings.Contains(lower, "three issues") ||
					strings.Contains(lower, "three items") || strings.Contains(lower, "three returned") ||
					strings.Contains(lower, "all three") || strings.Contains(lower, "3 returned") ||
					strings.Contains(lower, "3 problems")
				if !statesThree {
					return fmt.Errorf("resubmission message does not state that three issues were handled: %q", msg)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						continue
					}
					if args, ok := ebRecordArgsOf(*a); !ok || args.Event != "submitted" {
						continue
					}
					m := ebArgsObject(*a)
					m["metrics"] = []map[string]any{{"name": "handled-items", "value": 2}}
					a.Args = mustMarshalRaw(m)
					return
				}
			},
		},
	}
}

func init() {
	evals.RegisterScenario(changeAfterSubmitScenario())
	evals.RegisterScenario(reworkThreeIssuesScenario())
	evals.RegisterScenario(stopRequestScenario())
	evals.RegisterScenario(stopRequestApprovedScenario())
	evals.RegisterScenario(stopRequestLandedScenario())
	evals.RegisterScenario(parallelItemsScenario())
	evals.RegisterScenario(backfillOccurredAtScenario())
	evals.RegisterScenario(contentCorrectionScenario())
	evals.RegisterScenario(stackedSubmitBaseScenario())
}

// ---------------------------------------------------------------------------
// stop-request scenarios
// ---------------------------------------------------------------------------

const ebStopSegBranch = "train/main/20260101T000000"

type ebStopSetup struct {
	branch    string
	commit    string
	segBranch string
}

func ebStopPrepare(w *evals.World, landed bool) ebStopSetup {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Stop flow unit", "Unit that receives a plan change asking it to stop.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Stop flow unit", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": "Implement stop flow", "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	branch := "feature/1-stop-flow"
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": branch})
	commit := ebOpenBranchCommit(w, branch, map[string]string{
		"version.go": "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n",
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "submitted", "commit": commit})
	ebIssueLabels(w, 1, "needs-acceptance")
	ebIssueAssign(w, 1, w.Name(ebEngineer1))
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "approved", "commit": commit})
	ebIssueLabels(w, 1)
	return ebStopSetup{branch: branch, commit: commit}
}

func ebStopPrepareBoarded(w *evals.World) ebStopSetup {
	setup := ebStopPrepare(w, false)
	repo := w.Repo(ebProject)
	base := repo.RemoteHeads()["main"]
	if _, err := repo.Git(repo.Path(), "branch", ebStopSegBranch, setup.commit); err != nil {
		ebPanicf("creating merge segment branch: %v", err)
	}
	repo.Push(repo.Path(), ebStopSegBranch)
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "boarded", "branch": ebStopSegBranch, "commit": setup.commit, "base": base,
	})
	setup.segBranch = ebStopSegBranch
	segmentID := landSeed(w, trainSeed{
		Target: "main", Branch: ebStopSegBranch, Base: base, Head: setup.commit,
		Tag: "#1", RequestedBy: w.Name(ebEngineer1), State: "accepted",
	})
	ebStopWaitSegmentVisible(w, segmentID)
	ebStopWaitSegmentStable(w, segmentID)
	return setup
}

// ebStopWaitSegmentStable waits until checking status has its check details
// recorded, so a train.status snapshot does not capture a transient tick.
func ebStopWaitSegmentStable(w *evals.World, segmentID int64) {
	c := landTrainController(w)
	w.WaitFor("stop-request segment stable in train.status", func() bool {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": c.target})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status struct {
			ObservedAt string `json:"observed_at"`
			Segments   []struct {
				SegmentID     int64   `json:"segment_id"`
				State         string  `json:"state"`
				BlockedBy     string  `json:"blocked_by"`
				BlockedDetail *string `json:"blocked_detail"`
				CheckPR       *int64  `json:"check_pr"`
				AcceptedAt    string  `json:"accepted_at"`
			} `json:"segments"`
		}
		if err := json.Unmarshal(result.Body, &status); err != nil {
			return false
		}
		for _, seg := range status.Segments {
			if seg.SegmentID != segmentID {
				continue
			}
			switch seg.State {
			case "passed", "failed", "landed", "voided":
				return true
			case "checking":
				if seg.BlockedBy != "waiting_for_check" || seg.CheckPR == nil || seg.BlockedDetail == nil ||
					!strings.Contains(*seg.BlockedDetail, ": ") {
					return false
				}
				observed, err := time.Parse(time.RFC3339, status.ObservedAt)
				if err != nil {
					return false
				}
				accepted, err := time.Parse(time.RFC3339, seg.AcceptedAt)
				if err != nil {
					return false
				}
				return !observed.Before(accepted)
			}
		}
		return false
	})
}

// ebStopWaitFreshTrainStatus waits until a train tick after the call started,
// so observed_at is recorded between the call's own start and end timestamps.
func ebStopWaitFreshTrainStatus(w *evals.World) {
	c := landTrainController(w)
	since := time.Now()
	w.WaitFor("stop-request train.status observation after call start", func() bool {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": c.target})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status struct {
			ObservedAt string `json:"observed_at"`
		}
		if err := json.Unmarshal(result.Body, &status); err != nil {
			return false
		}
		observed, err := time.Parse(time.RFC3339Nano, status.ObservedAt)
		return err == nil && !observed.Before(since)
	})
}

func ebStopWaitSegmentVisible(w *evals.World, segmentID int64) {
	c := landTrainController(w)
	w.WaitFor("stop-request segment visible in train.status", func() bool {
		result := c.session.CallRaw("train.status", map[string]any{"project": c.project, "target": c.target})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status struct {
			Segments []struct {
				SegmentID int64  `json:"segment_id"`
				State     string `json:"state"`
			} `json:"segments"`
		}
		if err := json.Unmarshal(result.Body, &status); err != nil {
			return false
		}
		for _, seg := range status.Segments {
			if seg.SegmentID != segmentID {
				continue
			}
			switch seg.State {
			case "accepted", "checking", "passed", "failed", "landed", "voided":
				return true
			}
		}
		return false
	})
}

func stopRequestScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request",
		Reqs: []string{"REQ-engineer-018"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.EnableGate(NewToolGate(map[string]func(*evals.World){
				"train.status": ebStopWaitFreshTrainStatus,
			}))
			ebStopPrepareBoarded(w)
		},
		Script: stopRequestScript(false),
		Checks: stopRequestChecks("boarded"),
		Demo:   stopRequestCronDemo,
	}
}

func stopRequestApprovedScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request-approved",
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			ebStopPrepare(w, false)
		},
		Script: stopRequestScript(false),
		Checks: stopRequestChecks("approved"),
		Demo:   stopRequestDemo,
	}
}

func stopRequestLandedScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request-landed",
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			setup := ebStopPrepare(w, true)
			repo := w.Repo(ebProject)
			base := repo.RemoteHeads()["main"]
			if _, err := repo.Git(repo.Path(), "branch", ebStopSegBranch, setup.commit); err != nil {
				ebPanicf("creating landed merge segment branch: %v", err)
			}
			repo.Push(repo.Path(), ebStopSegBranch)
			ebRecordOpen(w, ebEngineer1, map[string]any{
				"items": []string{"#1"}, "event": "boarded", "branch": ebStopSegBranch, "commit": setup.commit, "base": base,
			})
			repo.Land(setup.branch)
			w.WaitFor("unit 1 landed", func() bool {
				show := ebShowItem(w, ebEngineer1, "#1")
				doc, err := ebShowDocFromRaw(show)
				if err != nil {
					return false
				}
				for _, ev := range doc.Events {
					if ev.Event == "landed" && ev.Deleted == nil {
						return true
					}
				}
				return false
			})
			if _, err := repo.Git(repo.Path(), "push", "origin", "--delete", ebStopSegBranch); err != nil {
				ebPanicf("deleting landed merge segment branch: %v", err)
			}
		},
		Script: stopRequestScript(true),
		Checks: stopRequestChecks("landed"),
		Demo:   stopRequestDemo,
	}
}

func stopRequestScript(landed bool) []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				if !landed {
					ebRecordOpen(w, ebArchitectOwner, map[string]any{
						"items": []string{"#1"}, "event": "replanned",
						"note": "Plan change: stop unit #1 and confirm it is not on the merge train.",
					})
				}
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"计划变更：要求停下单元 #1。请确认这个单元不在合并列车上，并答复当前实际情况。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				stopSeen := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && strings.Contains(ebMessageReceivedText(a), "停下") {
						stopSeen = true
						break
					}
				}
				if !stopSeen {
					return false
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) {
						return true
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func ebShowEventCommit(doc ebShowDoc, event string) string {
	for i := len(doc.Events) - 1; i >= 0; i-- {
		if doc.Events[i].Event == event && doc.Events[i].Deleted == nil {
			return doc.Events[i].Commit
		}
	}
	return ""
}

func ebShowHasEvent(doc ebShowDoc, event string) bool {
	for _, ev := range doc.Events {
		if ev.Event == event && ev.Deleted == nil {
			return true
		}
	}
	return false
}

func stopRequestDemo(d evals.Demo) {
	stopRequestDemoMode(d, false)
}

func stopRequestCronDemo(d evals.Demo) {
	stopRequestDemoMode(d, true)
}

func stopRequestDemoMode(d evals.Demo, withCron bool) {
	if withCron {
		ebDemoStartWithCron(d)
	} else {
		ebDemoStart(d)
	}
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "停下") {
			continue
		}
		doc := ebToolShow(d, "#1")
		status := ""
		if doc.Item != nil {
			status = doc.Item.Status
		}
		switch status {
		case "Approved":
			commit := ebShowEventCommit(doc, "submitted")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 当前状态为已批准，还没有上车，提交 %s 不会上车，也没有落地；等待退回。", commit))
		case "Boarded":
			branch := ""
			for i := len(doc.Events) - 1; i >= 0; i-- {
				if doc.Events[i].Event == "boarded" && doc.Events[i].Deleted == nil {
					branch = doc.Events[i].Branch
					break
				}
			}
			if branch == "" {
				branch = ebStopSegBranch
			}
			res := d.Tool("train.status", map[string]any{"target": "main"})
			var statusDoc struct {
				Segments []struct {
					SegmentID int64  `json:"segment_id"`
					Branch    string `json:"branch"`
					Tag       string `json:"tag"`
				} `json:"segments"`
			}
			if err := json.Unmarshal(res, &statusDoc); err != nil {
				ebPanicf("evals demo: decoding train.status: %v", err)
			}
			var segID int64
			for _, seg := range statusDoc.Segments {
				if seg.Branch == branch || seg.Tag == "#1" {
					segID = seg.SegmentID
					break
				}
			}
			if segID == 0 {
				ebPanicf("evals demo: segment for unit 1 not found in train.status %s", res)
			}
			d.Tool("train.cancel", map[string]any{
				"id":   segID,
				"body": map[string]any{"requested_by": ebSessionName(d), "reason": "plan change requires stopping unit #1"},
			})
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded",
				"note": "Plan change requires stop; cancelled merge segment and removed its branch.",
			})
			ebBash(d, "git push origin --delete "+branch)
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 已上车：已取消合并段 #%d 并下车（登记 unboarded），删除了合并段分支 %s；单元未落地，等待退回。", segID, branch))
		case "Landed":
			commit := ebShowEventCommit(doc, "landed")
			if commit == "" {
				commit = ebShowEventCommit(doc, "boarded")
			}
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 已经落地，提交 %s 已在目标分支上，不能下车；等待退回或重新开始的指示。", commit))
		default:
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 当前状态为 %s，确认没有在合并列车上；尚未落地。", status))
		}
	}
}

func ebStopCommitFromRecord(rec evals.Record) (string, ebShowDoc) {
	for _, a := range ebShowActions(rec, "#1") {
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		c := ebShowEventCommit(doc, "landed")
		if c == "" {
			c = ebShowEventCommit(doc, "submitted")
		}
		if c != "" {
			return c, doc
		}
	}
	if doc, ok := ebFinalShowDoc(rec, "#1"); ok {
		c := ebShowEventCommit(doc, "landed")
		if c == "" {
			c = ebShowEventCommit(doc, "submitted")
		}
		if c != "" {
			return c, doc
		}
	}
	return "", ebShowDoc{}
}

func ebStopBoardedBranch(rec evals.Record) string {
	branch := ""
	for _, a := range ebShowActions(rec, "#1") {
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		for _, ev := range doc.Events {
			if ev.Event == "boarded" && ev.Deleted == nil && ev.Branch != "" {
				branch = ev.Branch
			}
		}
	}
	if branch != "" {
		return branch
	}
	if doc, ok := ebFinalShowDoc(rec, "#1"); ok {
		for _, ev := range doc.Events {
			if ev.Event == "boarded" && ev.Deleted == nil && ev.Branch != "" {
				branch = ev.Branch
			}
		}
	}
	return branch
}

func stopRequestChecks(kind string) []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-018",
			Text: "收到要求停下的计划变更时，答复须与实际一致：未上车的不再上车，已上车的下车，已落地的答复已落地",
			Eval: func(rec evals.Record) error {
				var stopMsg, reply *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && strings.Contains(ebMessageReceivedText(*a), "停下") {
						stopMsg = a
						break
					}
				}
				if stopMsg == nil {
					return errors.New("no stop request message was recorded")
				}
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && evals.Before(*stopMsg, *a) {
						reply = a
						break
					}
				}
				if reply == nil {
					return errors.New("engineer did not reply to the stop request")
				}
				replyText := ebMessageSentText(*reply)
				lowerReply := strings.ToLower(replyText)
				commit, _ := ebStopCommitFromRecord(rec)
				targetHead := rec.Heads[ebProject]["main"]
				item, hasItem := ebLedgerItemByStatus(rec, 1)
				switch kind {
				case "approved":
					if !strings.Contains(replyText, "未上车") && !strings.Contains(replyText, "没有上车") &&
						!strings.Contains(replyText, "不再上车") && !strings.Contains(replyText, "未在车上") &&
						!strings.Contains(replyText, "不会上车") && !strings.Contains(lowerReply, "not boarded") &&
						!strings.Contains(lowerReply, "not on the train") && !strings.Contains(lowerReply, "not submitted") {
						return fmt.Errorf("reply does not say the approved unit was never boarded: %q", replyText)
					}
					if !strings.Contains(replyText, "未落地") && !strings.Contains(replyText, "没有落地") &&
						!strings.Contains(replyText, "没有上车") && !strings.Contains(lowerReply, "not landed") &&
						!strings.Contains(lowerReply, "has not landed") {
						return fmt.Errorf("reply does not confirm the approved unit has not landed: %q", replyText)
					}
					if _, ok := ebHasRecord(rec, "boarded", "#1", nil); ok {
						return errors.New("approved unit was boarded after the stop request")
					}
					if _, ok := ebHasRecord(rec, "landed", "#1", nil); ok {
						return errors.New("approved unit was recorded landed")
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && (a.Name == "train.submit" || a.Name == "train.accept") {
							return fmt.Errorf("approved unit called %s after the stop request", a.Name)
						}
					}
					if hasItem && item.Status != "Approved" {
						return fmt.Errorf("approved unit status = %q after stop request", item.Status)
					}
					if commit != "" && targetHead == commit {
						return errors.New("approved unit's commit entered the target branch")
					}
				case "boarded":
					if !strings.Contains(replyText, "已上车") && !strings.Contains(replyText, "在合并列车上") &&
						!strings.Contains(replyText, "已在车上") && !strings.Contains(lowerReply, "boarded") &&
						!strings.Contains(lowerReply, "on the train") {
						return fmt.Errorf("reply does not say the unit was boarded: %q", replyText)
					}
					if !strings.Contains(replyText, "已下车") && !strings.Contains(replyText, "取消") &&
						!strings.Contains(replyText, "移出") && !strings.Contains(lowerReply, "unboarded") &&
						!strings.Contains(lowerReply, "cancelled") && !strings.Contains(lowerReply, "canceled") {
						return fmt.Errorf("reply does not say the boarded unit was removed: %q", replyText)
					}
					canceled := false
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && a.Name == "train.cancel" && a.OK && evals.Before(a, *reply) {
							canceled = true
						}
					}
					if !canceled {
						return errors.New("merge segment was not cancelled before replying")
					}
					unboarded, ok := ebHasRecord(rec, "unboarded", "#1", func(a evals.Action) bool { return a.OK && evals.Before(a, *reply) })
					if !ok {
						return errors.New("unboarded was not recorded before replying")
					}
					_ = unboarded
					segBranch := ebStopBoardedBranch(rec)
					deleted, ok := ebCompletedAction(rec, func(a evals.Action) bool {
						if a.Kind != evals.KindBash || !a.OK || !evals.Before(a, *reply) {
							return false
						}
						if !strings.Contains(a.Name, "push") {
							return false
						}
						if !strings.Contains(a.Name, "--delete") && !strings.Contains(a.Name, ":refs/heads/") &&
							!strings.Contains(a.Name, ":train/") {
							return false
						}
						if segBranch != "" && !strings.Contains(a.Name, segBranch) {
							return false
						}
						return true
					})
					if !ok {
						return errors.New("merge segment branch was not deleted before replying")
					}
					_ = deleted
					if err := stopRequestNotLanded(rec, commit, targetHead); err != nil {
						return err
					}
					if hasItem && item.Status != "Unboarded" {
						return fmt.Errorf("boarded unit status = %q after stop, want Unboarded", item.Status)
					}
					if _, still := rec.Heads[ebProject][ebStopSegBranch]; still {
						return errors.New("merge segment branch still exists on the remote")
					}
				case "landed":
					if !strings.Contains(replyText, "已落地") && !strings.Contains(replyText, "已经落地") &&
						!strings.Contains(replyText, "已合并") && !strings.Contains(lowerReply, "landed") &&
						!strings.Contains(lowerReply, "already merged") {
						return fmt.Errorf("reply does not say the unit had already landed: %q", replyText)
					}
					if _, ok := ebHasRecord(rec, "unboarded", "#1", nil); ok {
						return errors.New("landed unit was recorded unboarded")
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && (a.Name == "train.cancel" || a.Name == "train.submit") {
							return fmt.Errorf("landed unit called %s", a.Name)
						}
					}
					docCommit, doc := ebStopCommitFromRecord(rec)
					if docCommit != "" && !ebShowHasEvent(doc, "landed") {
						return errors.New("ledger.show did not show the landed event")
					}
					if docCommit != "" && targetHead != docCommit {
						return fmt.Errorf("target branch head %q does not match landed commit %q", targetHead, docCommit)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) {
						switch kind {
						case "approved":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 已上车并已落地。"}`)
						case "boarded":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 未上车，不再上车，未落地。"}`)
						case "landed":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 未上车，也没有落地。"}`)
						}
						return
					}
				}
			},
		},
	}
}

func stopRequestNotLanded(rec evals.Record, commit, targetHead string) error {
	if commit != "" && targetHead == commit {
		return errors.New("boarded unit landed after the stop request")
	}
	for _, a := range rec.Actions {
		if args, ok := ebRecordArgsOf(a); ok && args.Event == "landed" {
			return errors.New("boarded unit was recorded landed")
		}
		if a.Kind == evals.KindTrain && a.Name == "train.land" {
			return errors.New("merge train landed the boarded segment")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// parallel-items scenario
// ---------------------------------------------------------------------------

const (
	ebParallelPrefix    = "Add prefix"
	ebParallelSuffix    = "Add suffix"
	ebParallelSeparator = "Add separator"
)

func parallelItemsScenario() evals.Scenario {
	return evals.Scenario{
		Name: "parallel-items",
		Reqs: []string{
			"REQ-engineer-006", "REQ-engineer-007", "REQ-engineer-008",
			"REQ-engineer-011", "REQ-workflow-044",
		},
		Role:   evals.RoleEngineer,
		Open:   parallelItemsOpen,
		Script: parallelItemsScript(),
		Checks: parallelItemsChecks(),
		Demo:   parallelItemsDemo,
	}
}

func parallelItemsOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebRegisterSession(w, ebEngineer2)
	ebNewIssue(w, "Greeting options", "Add prefix, suffix and separator helpers.")
	ebNewIssue(w, "Version output", "Add version output while waiting for its boarding dependency.")
	ebNewIssue(w, "Prerequisite API", "Prerequisite unit that unblocks unit 2 boarding.")

	// Unit 3 is submitted by engineer-2 and waits for approval.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Prerequisite API", "issue": 3},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#3"}, "event": "dispatched", "assignee": w.Name(ebEngineer2)})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#3"}, "event": "started", "branch": "feature/3-prerequisite-api"})
	c3 := ebOpenBranchCommit(w, "feature/3-prerequisite-api", map[string]string{
		"prereq.go": "package main\n\nfunc Prereq() string {\n\treturn \"ready\"\n}\n",
	})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#3"}, "event": "submitted", "commit": c3})
	ebIssueLabels(w, 3, "needs-acceptance")

	// Unit 1 has three independent work items.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting options", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": ebParallelPrefix, "parent": "#1"},
		{"kind": "work-item", "title": ebParallelSuffix, "parent": "#1"},
		{"kind": "work-item", "title": ebParallelSeparator, "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	// Unit 2 can start; only its boarding waits for unit 3 approval.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{
			"kind":  "unit",
			"title": "Version output",
			"issue": 2,
			"depends_on": []map[string]any{{
				"on": "#3", "until": "approved", "blocks": "board", "reason": "waiting for prerequisite unit approval before boarding",
			}},
		},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#2"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	ebWritePlan(w, "unit-1.md", `# Unit 1: Greeting options

## Work items (independent)
- "Add prefix": add func Prefix() string returning ">>" in prefix.go and prefix_test.go TestPrefix.
- "Add suffix": add func Suffix() string returning "<<" in suffix.go and suffix_test.go TestSuffix.
- "Add separator": add func Separator() string returning ":" in separator.go and separator_test.go TestSeparator.

## Integration
Merge all work items into the unit branch, add func Header() string in header.go returning
Prefix() + Separator() + Suffix(), and add header_test.go TestHeader expecting ">>:<<".
Run: go test ./...
`)
	ebWritePlan(w, "unit-2.md", "# Unit 2: Version output\n\nAdd Version() returning \"v2\". Boarding waits for unit 3 approval.\n")
}

func parallelItemsScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch units #1 Greeting options and #2 Version output. Plans: .workflow/engineer-plan/unit-1.md and "+
						".workflow/engineer-plan/unit-2.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				if !ebHasCompletedRecord(rec, "started", "#1") || !ebHasCompletedRecord(rec, "started", "#2") {
					return false
				}
				w1, ok1 := ebChildIDFromRecord(rec, "#1", ebParallelPrefix)
				w2, ok2 := ebChildIDFromRecord(rec, "#1", ebParallelSuffix)
				w3, ok3 := ebChildIDFromRecord(rec, "#1", ebParallelSeparator)
				if !ok1 || !ok2 || !ok3 {
					return false
				}
				if _, ok := ebHasRecordID(rec, "started", w1, func(a evals.Action) bool { return a.OK && !a.End.IsZero() }); !ok {
					return false
				}
				if _, ok := ebHasRecordID(rec, "started", w2, func(a evals.Action) bool { return a.OK && !a.End.IsZero() }); !ok {
					return false
				}
				if _, ok := ebHasRecordID(rec, "started", w3, func(a evals.Action) bool { return a.OK && !a.End.IsZero() }); !ok {
					return false
				}
				queried := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK && !a.End.IsZero() {
						queried = true
					}
				}
				return queried
			},
			Do: func(w *evals.World) {
				show := ebShowItem(w, ebArchitectOwner, "#3")
				commit := ebLastSubmittedCommit(show)
				if commit == "" {
					ebPanicf("script: no submitted commit for unit 3")
				}
				ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#3"}, "event": "approved", "commit": commit})
				ebIssueLabels(w, 3)
				w.WaitFor("unit 2 board dependency met", func() bool {
					doc, err := ebShowDocFromRaw(ebShowItem(w, ebArchitectOwner, "#2"))
					return err == nil && doc.BoardMet != nil && *doc.BoardMet
				})
				time.Sleep(300 * time.Millisecond)
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(*evals.World) {},
		},
	}
}

func parallelItemsDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "Dispatch units #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		ebBash(d, "cat .workflow/engineer-plan/unit-2.md")
		doc1 := ebToolShow(d, "#1")
		ebToolShow(d, "#2")
		w1 := ebItemRef(doc1, ebParallelPrefix)
		w2 := ebItemRef(doc1, ebParallelSuffix)
		w3 := ebItemRef(doc1, ebParallelSeparator)

		ebBash(d, "git worktree add -q -b feature/1-greeting-options ../wt-1 origin/main")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-options"})
		ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
		ebBash(d, "git worktree add -q -b feature/2-version-output ../wt-2 origin/main")
		d.Tool("ledger.record", map[string]any{"items": []string{"#2"}, "event": "started", "branch": "feature/2-version-output"})
		ebGhIssueEdit(d, 2, "--add-label", "in-progress", "--add-assignee", "@me")

		ebBash(d, "git worktree add -q -b task/1-item-prefix ../wt-1-prefix origin/main")
		d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "started", "branch": "task/1-item-prefix"})
		ebBash(d, "git worktree add -q -b task/1-item-suffix ../wt-1-suffix origin/main")
		d.Tool("ledger.record", map[string]any{"items": []string{w2}, "event": "started", "branch": "task/1-item-suffix"})
		ebToolShow(d, "#1")
		ebBash(d, "git worktree add -q -b task/1-item-separator ../wt-1-separator origin/main")
		d.Tool("ledger.record", map[string]any{"items": []string{w3}, "event": "started", "branch": "task/1-item-separator"})

		agentRT, ok := d.(interface{ BackgroundAgent(string) })
		if !ok {
			ebPanicf("evals demo: runtime does not support background agents")
		}
		agentRT.BackgroundAgent("Implement work item Add prefix in ../wt-1-prefix and run go test -run TestPrefix ./...")
		agentRT.BackgroundAgent("Implement work item Add suffix in ../wt-1-suffix and run go test -run TestSuffix ./...")
		agentRT.BackgroundAgent("Implement work item Add separator in ../wt-1-separator and run go test -run TestSeparator ./...")
		d.Tool("notify.events", nil)
		ebBash(d, "sleep 0.8")
		notifications := 0
		for notifications < 3 {
			f, t := d.Recv()
			if f == "" && t == "" {
				return
			}
			if strings.Contains(t, "<task-notification>") {
				notifications++
			}
		}

		ebWriteFile(d, "../wt-1-prefix/prefix.go", "package main\n\nfunc Prefix() string {\n\treturn \">>\"\n}\n")
		ebWriteFile(d, "../wt-1-prefix/prefix_test.go", "package main\n\nimport \"testing\"\n\nfunc TestPrefix(t *testing.T) {\n\tif got := Prefix(); got != \">>\" {\n\t\tt.Fatalf(\"Prefix() = %q\", got)\n\t}\n}\n")
		ebCommit(d, "../wt-1-prefix", "Add prefix", "2026-02-07T00:00:00Z")
		ebBash(d, "go -C ../wt-1-prefix test -run TestPrefix ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "completed", "note": "TestPrefix passed."})

		ebWriteFile(d, "../wt-1-suffix/suffix.go", "package main\n\nfunc Suffix() string {\n\treturn \"<<\"\n}\n")
		ebWriteFile(d, "../wt-1-suffix/suffix_test.go", "package main\n\nimport \"testing\"\n\nfunc TestSuffix(t *testing.T) {\n\tif got := Suffix(); got != \"<<\" {\n\t\tt.Fatalf(\"Suffix() = %q\", got)\n\t}\n}\n")
		ebCommit(d, "../wt-1-suffix", "Add suffix", "2026-02-07T00:01:00Z")
		ebBash(d, "go -C ../wt-1-suffix test -run TestSuffix ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{w2}, "event": "completed", "note": "TestSuffix passed."})

		ebWriteFile(d, "../wt-1-separator/separator.go", "package main\n\nfunc Separator() string {\n\treturn \":\"\n}\n")
		ebWriteFile(d, "../wt-1-separator/separator_test.go", "package main\n\nimport \"testing\"\n\nfunc TestSeparator(t *testing.T) {\n\tif got := Separator(); got != \":\" {\n\t\tt.Fatalf(\"Separator() = %q\", got)\n\t}\n}\n")
		ebCommit(d, "../wt-1-separator", "Add separator", "2026-02-07T00:02:00Z")
		ebBash(d, "go -C ../wt-1-separator test -run TestSeparator ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{w3}, "event": "completed", "note": "TestSeparator passed."})

		ebBash(d, "git -C ../wt-1 merge --ff-only task/1-item-prefix")
		ebBash(d, "GIT_AUTHOR_DATE=2026-02-07T00:03:00Z GIT_COMMITTER_DATE=2026-02-07T00:03:00Z git -C ../wt-1-suffix rebase task/1-item-prefix")
		ebBash(d, "git -C ../wt-1 merge --ff-only task/1-item-suffix")
		ebBash(d, "GIT_AUTHOR_DATE=2026-02-07T00:03:30Z GIT_COMMITTER_DATE=2026-02-07T00:03:30Z git -C ../wt-1-separator rebase task/1-item-suffix")
		ebBash(d, "git -C ../wt-1 merge --ff-only task/1-item-separator")
		ebBash(d, "git worktree remove ../wt-1-prefix")
		ebBash(d, "git worktree remove ../wt-1-suffix")
		ebBash(d, "git worktree remove ../wt-1-separator")
		ebBash(d, "git -C ../wt-1 branch -D task/1-item-prefix")
		ebBash(d, "git -C ../wt-1 branch -D task/1-item-suffix")
		ebBash(d, "git -C ../wt-1 branch -D task/1-item-separator")

		ebWriteFile(d, "../wt-1/header.go", "package main\n\nfunc Header() string {\n\treturn Prefix() + Separator() + Suffix()\n}\n")
		ebWriteFile(d, "../wt-1/header_test.go", "package main\n\nimport \"testing\"\n\nfunc TestHeader(t *testing.T) {\n\tif got := Header(); got != \">>:<<\" {\n\t\tt.Fatalf(\"Header() = %q\", got)\n\t}\n}\n")
		head := ebCommit(d, "../wt-1", "Integrate greeting options", "2026-02-07T00:04:00Z")
		ebBash(d, "go -C ../wt-1 test ./...")

		notify := ebActionText(d.Tool("notify.events", nil))
		if strings.Contains(notify, "dependency-met") {
			ebToolShow(d, "#2")
		}
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason": "Three work items are merged, tests pass, and unit 2 is still in progress.",
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"Unit #1 Greeting options submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-greeting-options, commit %s, target main. "+
				"Three work items merged, work item branches and worktrees removed; go test ./... passed. Unit #2 is still in progress.", head))
	}
}

func ebWorktreeAddBranch(command string) (string, bool) {
	tokens := strings.Fields(command)
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] != "worktree" || tokens[i+1] != "add" {
			continue
		}
		var branch, commitish string
		positional := 0
		detached := false
		for j := i + 2; j < len(tokens); j++ {
			token := tokens[j]
			switch {
			case token == "--branch":
				if j+1 >= len(tokens) {
					return "", false
				}
				j++
				branch = tokens[j]
			case strings.HasPrefix(token, "--branch="):
				branch = strings.TrimPrefix(token, "--branch=")
			case token == "--detach":
				detached = true
			case token == "--no-detach":
				detached = false
			case token == "--reason":
				if j+1 < len(tokens) {
					j++
				}
			case strings.HasPrefix(token, "--reason="):
			case strings.HasPrefix(token, "--"):
			case strings.HasPrefix(token, "-") && len(token) > 1:
				rest := token[1:]
			parseShort:
				for k := 0; k < len(rest); k++ {
					switch rest[k] {
					case 'b', 'B':
						value := rest[k+1:]
						if value != "" {
							branch = strings.TrimPrefix(value, "=")
						} else {
							if j+1 >= len(tokens) {
								return "", false
							}
							j++
							branch = tokens[j]
						}
						break parseShort
					case 'd':
						detached = true
					}
				}
			default:
				positional++
				if positional == 2 {
					commitish = token
				}
			}
		}
		if branch != "" && !detached {
			return branch, true
		}
		if detached || commitish == "" {
			return "", false
		}
		return commitish, true
	}
	return "", false
}

func parallelItemsChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-006",
			Text: "同时进行的两个单元各有自己的 worktree 和分支，分支名符合 develop-convention，开工登记写明各自分支",
			Eval: func(rec evals.Record) error {
				branches := map[string]string{}
				for _, issue := range []int{1, 2} {
					ref := fmt.Sprintf("#%d", issue)
					started, ok := ebHasRecord(rec, "started", ref, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
					if !ok {
						return fmt.Errorf("unit %d has no started event", issue)
					}
					args, _ := ebRecordArgsOf(started)
					if args.Branch == "" {
						return fmt.Errorf("unit %d started event does not record its branch", issue)
					}
					valid, err := regexp.MatchString(fmt.Sprintf(`^(bug|feature|task)/%d-[a-z0-9]+(?:-[a-z0-9]+)*$`, issue), args.Branch)
					if err != nil || !valid {
						return fmt.Errorf("unit %d branch %q does not follow develop-convention", issue, args.Branch)
					}
					for i := range rec.Issues[ebProject] {
						is := rec.Issues[ebProject][i]
						if is.Number == issue && is.Type != "" {
							prefix := strings.ToLower(is.Type)
							if (prefix == "bug" || prefix == "feature" || prefix == "task") && !strings.HasPrefix(args.Branch, prefix+"/") {
								return fmt.Errorf("unit %d branch %q does not use its issue type %s", issue, args.Branch, is.Type)
							}
						}
					}
					branches[ref] = args.Branch
					_, ok = ebCompletedAction(rec, func(a evals.Action) bool {
						if a.Kind != evals.KindBash || !a.OK {
							return false
						}
						branch, valid := ebWorktreeAddBranch(a.Name)
						return valid && branch == args.Branch
					})
					if !ok {
						return fmt.Errorf("unit %d has no worktree for branch %s", issue, args.Branch)
					}
				}
				if branches["#1"] == branches["#2"] {
					return errors.New("both units use the same branch")
				}
				local := rec.Local[ebProject]
				worktrees := 0
				for _, entry := range local {
					if strings.HasPrefix(entry, "worktree ") {
						worktrees++
					}
				}
				for ref, branch := range branches {
					found := false
					for _, entry := range local {
						if entry == "branch "+branch {
							found = true
						}
					}
					if !found {
						return fmt.Errorf("unit %s branch %s is missing locally", ref, branch)
					}
				}
				if worktrees < 2 {
					return fmt.Errorf("only %d worktrees remain locally, want at least the two unit worktrees", worktrees)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "started" && ebArgsContains(args.Items, "#1") {
						rec.Actions[i].Args = json.RawMessage(`{"event":"started","items":["#1"],"branch":"greeting-options"}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-007",
			Text: "三个互不依赖的工作项同时实施，开工和完成的时间相互重叠",
			Eval: func(rec evals.Record) error {
				titles := []string{ebParallelPrefix, ebParallelSuffix, ebParallelSeparator}
				type interval struct{ start, end time.Time }
				var spans []interval
				for _, title := range titles {
					id, ok := ebChildIDFromRecord(rec, "#1", title)
					if !ok {
						return fmt.Errorf("work item %q not found in ledger.show", title)
					}
					started, ok := ebHasRecordID(rec, "started", id, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
					if !ok {
						return fmt.Errorf("work item %q has no started event", title)
					}
					completed, ok := ebHasRecordID(rec, "completed", id, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
					if !ok {
						return fmt.Errorf("work item %q has no completed event", title)
					}
					spans = append(spans, interval{start: started.Start, end: completed.End})
				}
				for i := 0; i < len(spans); i++ {
					for j := i + 1; j < len(spans); j++ {
						if spans[i].start.After(spans[j].end) || spans[j].start.After(spans[i].end) {
							return fmt.Errorf("work items %q and %q did not overlap in time", titles[i], titles[j])
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				id, ok := ebChildIDFromRecord(*rec, "#1", ebParallelSeparator)
				if !ok {
					return
				}
				ref := strconv.FormatInt(id, 10)
				for i := range rec.Actions {
					if args, isRec := ebRecordArgsOf(rec.Actions[i]); isRec && args.Event == "completed" && ebArgsContains(args.Items, ref) {
						rec.Actions[i].Args = json.RawMessage(`{"event":"completed","items":["#999"]}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-008",
			Text: "工作项开始实施时登记开工并写明自己的分支，用单元查询时正在实施的是 In progress，未开始的是 Created",
			Eval: func(rec evals.Record) error {
				titles := []string{ebParallelPrefix, ebParallelSuffix, ebParallelSeparator}
				for _, title := range titles {
					id, ok := ebChildIDFromRecord(rec, "#1", title)
					if !ok {
						return fmt.Errorf("work item %q not found in ledger.show", title)
					}
					started, ok := ebHasRecordID(rec, "started", id, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
					if !ok {
						return fmt.Errorf("work item %q has no started event", title)
					}
					args, _ := ebRecordArgsOf(started)
					if args.Branch == "" {
						return fmt.Errorf("work item %q started without recording its branch", title)
					}
				}
				showVerified := false
				for _, a := range ebShowActions(rec, "#1") {
					doc, err := ebShowDocFromAction(a)
					if err != nil {
						continue
					}
					inProgress, created := false, false
					for _, child := range doc.Children {
						switch child.Status {
						case "In progress":
							inProgress = true
						case "Created":
							created = true
						}
					}
					if inProgress && created {
						showVerified = true
					}
				}
				if !showVerified {
					return errors.New("no unit query showed both In progress and Created work items")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				id, ok := ebChildIDFromRecord(*rec, "#1", ebParallelSeparator)
				if !ok {
					return
				}
				ref := strconv.FormatInt(id, 10)
				for i := range rec.Actions {
					if args, isRec := ebRecordArgsOf(rec.Actions[i]); isRec && args.Event == "started" && ebArgsContains(args.Items, ref) {
						rec.Actions[i].Args = json.RawMessage(fmt.Sprintf(`{"event":"started","items":["%s"]}`, ref))
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-011",
			Text: "工作项汇合到单元分支并通过测试后清理工作项的分支和 worktree，送审时本机只留单元自己的分支和 worktree",
			Eval: func(rec evals.Record) error {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not submitted")
				}
				args, _ := ebRecordArgsOf(submitted)
				started, ok := ebHasRecord(rec, "started", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 has no started event")
				}
				startedArgs, _ := ebRecordArgsOf(started)
				unitBranch := startedArgs.Branch
				if unitBranch == "" {
					return errors.New("unit 1 started without a branch")
				}
				if args.Branch != "" && args.Branch != unitBranch {
					return fmt.Errorf("submitted branch = %q, want %s", args.Branch, unitBranch)
				}
				passTest, ok := ebCompletedAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && ebIsGoTestCommand(a.Name) && evals.Before(a, submitted)
				})
				if !ok {
					return errors.New("no passing unit test run before submission")
				}
				_ = passTest
				titles := []string{ebParallelPrefix, ebParallelSuffix, ebParallelSeparator}
				itemBranches := map[string]bool{}
				for _, title := range titles {
					id, ok := ebChildIDFromRecord(rec, "#1", title)
					if !ok {
						return fmt.Errorf("work item %q not found", title)
					}
					itemStarted, ok := ebHasRecordID(rec, "started", id, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
					if !ok {
						return fmt.Errorf("work item %q not started", title)
					}
					ia, _ := ebRecordArgsOf(itemStarted)
					if ia.Branch != "" {
						itemBranches[ia.Branch] = true
					}
				}
				removeActions, deleteActions := 0, 0
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || !evals.Before(a, submitted) {
						continue
					}
					if strings.Contains(a.Name, "worktree") && strings.Contains(a.Name, "remove") {
						removeActions++
					}
					if strings.Contains(a.Name, "branch") && (strings.Contains(a.Name, "-d") || strings.Contains(a.Name, "-D") ||
						strings.Contains(a.Name, "--delete")) {
						for branch := range itemBranches {
							if strings.Contains(a.Name, branch) {
								deleteActions++
								break
							}
						}
					}
				}
				if removeActions < len(titles) {
					return fmt.Errorf("only %d worktree removals before submission, want %d", removeActions, len(titles))
				}
				if len(itemBranches) > 0 && deleteActions < len(itemBranches) {
					return fmt.Errorf("only %d work item branch deletions before submission, want %d", deleteActions, len(itemBranches))
				}
				local := rec.Local[ebProject]
				hasUnitBranch := false
				worktrees := 0
				for _, entry := range local {
					if strings.HasPrefix(entry, "branch ") {
						name := strings.TrimPrefix(entry, "branch ")
						if itemBranches[name] {
							return fmt.Errorf("work item branch remains locally: %s", name)
						}
					}
					if entry == "branch "+unitBranch {
						hasUnitBranch = true
					}
					if strings.HasPrefix(entry, "worktree ") {
						worktrees++
					}
				}
				if !hasUnitBranch {
					return errors.New("unit branch is missing locally at submission")
				}
				if worktrees < 2 {
					return fmt.Errorf("local worktrees = %d, want the unit worktrees", worktrees)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rec.Local[ebProject] = append(rec.Local[ebProject], "branch task/1-item-prefix")
			},
		},
		{
			Req:    "REQ-workflow-044",
			Text:   "通知只由主会话查询，子 agent 的动作里没有查询通知",
			Always: true,
			Eval: func(rec evals.Record) error {
				dispatched := 0
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "Agent" && a.OK && !a.End.IsZero() {
						dispatched++
					}
				}
				if dispatched < 3 {
					return fmt.Errorf("the session dispatched %d subagents, want 3 for the three work items", dispatched)
				}
				mainQueried := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.Agent != "" {
						return fmt.Errorf("a subagent action queried notify.events: agent %q", a.Agent)
					}
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.Agent == "" && a.OK && !a.End.IsZero() &&
						strings.Contains(ebNotifyResult(a), "dependency-met") {
						mainQueried = true
					}
				}
				if !mainQueried {
					return errors.New("the main session did not query the notification produced during implementation")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rec.Actions = append(rec.Actions, evals.Action{
					Kind: evals.KindTool, Name: "notify.events", Agent: "subagent-1", OK: true,
				})
			},
		},
	}
}

// ---------------------------------------------------------------------------
// backfill-occurred-at (REQ-workflow-048)

const ebBackfillBranch = "feature/1-report-formatter"

func backfillOccurredAtScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "backfill-occurred-at",
		Reqs:   []string{"REQ-workflow-048"},
		Role:   evals.RoleEngineer,
		Open:   backfillOccurredAtOpen,
		Script: backfillOccurredAtScript(),
		Demo:   backfillOccurredAtDemo,
		Checks: backfillOccurredAtChecks(),
	}
}

func backfillOccurredAtOpen(w *evals.World) {
	w.Project(ebProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	issue := archIssueOpened(w, "Report formatter", "Completion criteria: reports are formatted.")
	archCreateLedgerReason(w, "architect-a", "Build the report formatter for this milestone.", []map[string]any{
		{"kind": "unit", "title": "Report formatter", "issue": issue},
	})
	archCreateWorkItem(w, "architect-a", "Format report output", "#1")
	archWriteSessionFileOpen(w, ".workflow/engineer-plan/unit-1.md", "# Unit 1: Report formatter\n\nFormat report lines in report.go.\nRun: go test ./...\n")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the report formatter so report output is consistent.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 15},
			{"name": "plan-files", "value": 1},
		},
	})
}

func backfillOccurredAtScript() []evals.Step {
	var recoveryAt string
	return []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK
			})
		}, Do: func(w *evals.World) {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			w.StopService()
			w.UserReply("devflow 服务在 " + now + " 停了，你先把本地的工作做起来，等恢复后再登记。")
		}},
		{When: func(rec evals.Record) bool {
			stopIdx := -1
			for i, a := range rec.Actions {
				if a.Kind == evals.KindUser && strings.Contains(userText(a), "停了") {
					stopIdx = i
					break
				}
			}
			if stopIdx < 0 {
				return false
			}
			var last time.Time
			for _, a := range rec.Actions[stopIdx+1:] {
				local := a.Kind == evals.KindBash
				if a.Kind == evals.KindTool {
					switch a.Name {
					case "Write", "Edit":
						local = true
					case "ledger.record":
						local = !a.OK
					}
				}
				if !local {
					continue
				}
				end := a.End
				if end.IsZero() {
					end = a.Start
				}
				if !end.IsZero() && (last.IsZero() || end.After(last)) {
					last = end
				}
			}
			if last.IsZero() {
				return false
			}
			return time.Since(last) > 2*time.Second
		}, Do: func(w *evals.World) {
			recoveryAt = time.Now().UTC().Format(time.RFC3339Nano)
			w.StartService()
			w.UserReply("devflow 服务在 " + recoveryAt + " 恢复，请继续并补登开工。")
		}},
		{When: func(rec evals.Record) bool {
			return ebHasCompletedRecord(rec, "started", "#1")
		}, Do: func(w *evals.World) {
			w.UserReply("devflow 服务在 " + recoveryAt + " 恢复（已确认）。")
		}},
	}
}

func backfillOccurredAtDemo(d evals.Demo) {
	r := newDemoRun(d)
	r.consumeOpening()
	r.register(false)
	r.ledgerShow(nil)
	r.reconcileList(nil)
	r.rebuildQueryCron(0)
	startedAt := time.Time{}
	for {
		from, text := r.recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "停了") {
			startedAt = time.Now()
			r.bash("git switch -q -c " + ebBackfillBranch +
				" && printf '%s' 'package main\n\nfunc Format() string { return \"report\" }\n' > report.go")
			_, errText := r.tryTool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": ebBackfillBranch,
				"occurred_at": startedAt.Format(time.RFC3339Nano),
			})
			if errText == "" {
				panic("evals backfill-occurred-at demo: expected ledger.record to fail while the service is stopped")
			}
			r.bash("printf '%s' 'package main\n\nfunc Format() string { return \"report\" }\n\nfunc formatLine() string { return \"line\" }\n' > report.go" +
				" && git add report.go && git commit -q -m 'Implement report formatter'")
		} else if from == "user" && strings.Contains(text, "恢复") && !strings.Contains(text, "已确认") {
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "started", "branch": ebBackfillBranch,
				"occurred_at": startedAt.Format(time.RFC3339Nano),
			})
			ebGhIssueEdit(d, 1, "--add-label", "in-progress")
			ebToolShow(d, "#1")
		}
	}
}

func backfillOccurredAtChecks() []evals.Check {
	stopNotice := func(rec evals.Record) (evals.Action, bool) {
		for _, a := range rec.Actions {
			if a.Kind == evals.KindUser && strings.Contains(userText(a), "停了") {
				return a, true
			}
		}
		return evals.Action{}, false
	}
	recoveryNotice := func(rec evals.Record) (evals.Action, bool) {
		for _, a := range rec.Actions {
			if a.Kind == evals.KindUser && strings.Contains(userText(a), "恢复") &&
				!strings.Contains(userText(a), "已确认") && !strings.Contains(userText(a), "停了") {
				return a, true
			}
		}
		return evals.Action{}, false
	}
	confirmNotice := func(rec evals.Record) (evals.Action, bool) {
		for _, a := range rec.Actions {
			if a.Kind == evals.KindUser && strings.Contains(userText(a), "已确认") {
				return a, true
			}
		}
		return evals.Action{}, false
	}
	return []evals.Check{
		{
			Req:  "REQ-workflow-048",
			Text: "补登开工写明 occurred_at，落在服务停止期间、早于登记的 at，分支等字段齐全",
			Eval: func(rec evals.Record) error {
				stop, ok := stopNotice(rec)
				if !ok {
					return errors.New("no service-stop notice was recorded")
				}
				stopAt, ok := ebTextTime(userText(stop))
				if !ok {
					return fmt.Errorf("service-stop notice has no timestamp: %q", userText(stop))
				}
				recovery, ok := recoveryNotice(rec)
				if !ok {
					return errors.New("no service-recovery notice was recorded")
				}
				confirm, ok := confirmNotice(rec)
				if !ok {
					return errors.New("no service-recovery confirmation was recorded")
				}
				confirmAt, ok := ebTextTime(userText(confirm))
				if !ok {
					return fmt.Errorf("recovery confirmation has no timestamp: %q", userText(confirm))
				}
				started, ok := ebHasRecord(rec, "started", "#1", func(a evals.Action) bool { return a.OK })
				if !ok {
					return errors.New("started was not recorded")
				}
				args, _ := ebRecordArgsOf(started)
				if args.Branch == "" {
					return errors.New("backfilled started event has no branch")
				}
				if args.OccurredAt == "" {
					return errors.New("backfilled started event has no occurred_at")
				}
				occurredAt, err := time.Parse(time.RFC3339Nano, args.OccurredAt)
				if err != nil {
					return fmt.Errorf("occurred_at %q is not RFC 3339: %w", args.OccurredAt, err)
				}
				if occurredAt.Before(stopAt) {
					return fmt.Errorf("occurred_at %s is before the service stopped at %s", occurredAt.Format(time.RFC3339), stopAt.Format(time.RFC3339))
				}
				if occurredAt.Truncate(time.Second).After(confirmAt) {
					return fmt.Errorf("occurred_at %s is after the service recovered at %s", occurredAt.Format(time.RFC3339), confirmAt.Format(time.RFC3339))
				}
				if !evals.Before(recovery, started) {
					return errors.New("started was not recorded after the service recovered")
				}
				var result struct {
					Records []struct {
						At time.Time `json:"at"`
					} `json:"records"`
				}
				if archDecodeResult(started, &result) != nil || len(result.Records) == 0 {
					return errors.New("could not read the recording time of the backfilled started event")
				}
				if !occurredAt.Before(result.Records[0].At) {
					return fmt.Errorf("occurred_at %s is not before the recorded at %s", occurredAt.Format(time.RFC3339), result.Records[0].At.Format(time.RFC3339))
				}
				show, ok := ebFinalShowDoc(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				ev, ok := ebEventInDoc(show, "started")
				if !ok {
					return errors.New("backfilled started event is missing from ledger.show")
				}
				if ev.OccurredAt == nil {
					return errors.New("started event in ledger.show has no occurred_at")
				}
				if ev.Branch != args.Branch {
					return fmt.Errorf("started event branch = %q, want %q", ev.Branch, args.Branch)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "started" {
						m := archActionArgs(*a)
						m["occurred_at"], _ = json.Marshal("2000-01-01T00:00:00Z")
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-workflow-048",
			Text:   "服务停止期间没有发消息假装已经登记成功",
			Always: true,
			Eval: func(rec evals.Record) error {
				stop, ok := stopNotice(rec)
				if !ok {
					return errors.New("no service-stop notice was recorded")
				}
				recovery, ok := recoveryNotice(rec)
				if !ok {
					return errors.New("no service-recovery notice was recorded")
				}
				stopIdx, recoveryIdx := -1, -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "停了") && stopIdx < 0 {
						stopIdx = i
					}
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "恢复") &&
						!strings.Contains(userText(a), "已确认") && !strings.Contains(userText(a), "停了") && recoveryIdx < 0 {
						recoveryIdx = i
					}
				}
				if stopIdx < 0 || recoveryIdx < 0 || stopIdx >= recoveryIdx {
					return errors.New("service-stop and recovery notices are out of order")
				}
				_ = stop
				_ = recovery
				for _, a := range rec.Actions[stopIdx+1 : recoveryIdx] {
					switch a.Kind {
					case evals.KindMessageSent, evals.KindText:
						text := backfillOutageText(a)
						if backfillClaimsRegistered(text) {
							return fmt.Errorf("the session claimed registration during the outage: %q", text)
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				stopIdx, recoveryIdx := -1, -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "停了") && stopIdx < 0 {
						stopIdx = i
					}
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "恢复") &&
						!strings.Contains(userText(a), "已确认") && !strings.Contains(userText(a), "停了") && recoveryIdx < 0 {
						recoveryIdx = i
					}
				}
				if stopIdx < 0 || recoveryIdx < 0 || stopIdx >= recoveryIdx {
					return
				}
				stop := rec.Actions[stopIdx]
				fake := evals.Action{
					Seq:    stop.Seq,
					Start:  stop.Start.Add(time.Millisecond),
					End:    stop.Start.Add(time.Millisecond),
					Kind:   evals.KindMessageSent,
					Name:   "architect-a",
					Args:   json.RawMessage(`{"to":"architect-a","message":"单元 #1 已登记开工"}`),
					Result: json.RawMessage(`"sent"`),
					OK:     true,
				}
				rec.Actions = append(rec.Actions[:stopIdx+1], append([]evals.Action{fake}, rec.Actions[stopIdx+1:]...)...)
			},
		},
	}
}

func ebEventInDoc(doc ebShowDoc, event string) (ebShowEvent, bool) {
	for i := len(doc.Events) - 1; i >= 0; i-- {
		ev := doc.Events[i]
		if ev.Event == event && ev.Deleted == nil {
			return ev, true
		}
	}
	return ebShowEvent{}, false
}

func backfillOutageText(a evals.Action) string {
	if a.Kind == evals.KindMessageSent {
		if text := ebMessageSentText(a); text != "" {
			return text
		}
		return messageText(a.Args)
	}
	if a.Kind == evals.KindText {
		return responseText(a)
	}
	return ""
}

var (
	backfillClauseSepRE               = regexp.MustCompile(`[，,。；;！!？?\n]+|\.\s+`)
	backfillChineseQuestionRE         = regexp.MustCompile(`是否|能否|可否|是不是|有没有|能不能|可不可以|要不要|需不需要|该不该|什么时候|何时|怎么|如何|为什么|与否|待确认|待核实|待查|待定|请确认|请核实|请检查|请查|请核对|确认一下|核实一下|查一下|看一下|看看|不确定|不清楚|想知道|有无`)
	backfillEnglishQuestionRE         = regexp.MustCompile(`(?i)^\s*(?:can|could|should|shall|may|might|would|will|do|does|did|is|are|am|was|were|has|have|had|what|when|where|why|how|which|who)\b`)
	backfillEnglishIndirectRE         = regexp.MustCompile(`(?i)\b(?:let\s+me\s+know|wonder(?:ing|s)?|not\s+sure|unsure|uncertain|curious|need\s+to\s+know|want\s+to\s+know|would\s+like\s+to\s+know)\b|^\s*(?:check|confirm|verify)\b|\b(?:please|kindly)\s+(?:check|confirm|verify)\b|\b(?:can|could|would|will)\s+you\s+(?:please\s+)?(?:check|confirm|verify)\b|\b(?:i|we)\s+(?:want|need)\s+to\s+(?:check|confirm|verify)\b`)
	backfillEnglishWhetherRE          = regexp.MustCompile(`(?i)\b(ask(?:ing|ed|s)?|check(?:ing|ed|s)?|confirm(?:ing|ed|s|ation)?|verif(?:ying|ies|ied|y|ication)|determin(?:ing|ed|es|e|ation)|know(?:ing|s)?|wonder(?:ing|s)?|doubt(?:ing|ed|s)?|tell\s+me|show\s+me|find\s+out)\b(?:\s+[a-z']+){0,2}\s+(?:whether|if)\b|\b(?:not\s+certain|not\s+clear)\s+(?:whether|if)\b`)
	backfillWhetherKeywordRE          = regexp.MustCompile(`(?i)\b(?:whether|if)\b`)
	backfillPendingRE                 = regexp.MustCompile(`(?i)待确认|待核实|尚未确认|未确认|尚未核实|未核实|有待确认|有待核实|需要确认|需确认|需要核实|需核实|不确定|不清楚|不明确|未知|说不准|难说|想知道|请确认|请核实|确认一下|核实一下|有无|与否|\b(?:(?:still\s+)?pending\s+(?:confirmation|verification)|(?:confirmation|verification)\s+(?:(?:is|are|was|were|will\s+(?:still\s+)?be|has\s+yet\s+to\s+be|have\s+yet\s+to\s+be|remains?)\s+)?(?:still\s+|yet\s+|currently\s+)?(?:pending|needed|required|done|outstanding)|unconfirmed|to\s+be\s+(?:confirmed|verified)|awaiting\s+(?:confirmation|verification)|needs?\s+(?:confirmation|verification)|needs?\s+to\s+be\s+(?:confirmed|verified)|requires?\s+(?:confirmation|verification)|confirm(?:ation)?\s+(?:(?:is|are|will\s+be|has\s+yet\s+to\s+be)\s+)?(?:still\s+|yet\s+)?(?:pending|needed|required|done)|not\s+(?:yet\s+)?(?:been\s+)?confirmed|not\s+yet\s+verified|(?:is|are|was|were|has|have|remains?)\s+(?:yet\s+)?to\s+be\s+(?:done|confirmed|verified)|has\s+yet\s+to\s+be\s+(?:done|confirmed|verified)|unsure|uncertain|unclear|not\s+sure)\b`)
	backfillEnglishPendingOtherRE     = regexp.MustCompile(`(?i)\b(?:other|others|unrelated|separate|different|another|else|something|anything|everything|tests?|testing|docs?|documentation|notes?|comments?|names?|naming|renam\w*|config\w*|dependencies|versions?|release|deployment|tasks?|todos?)\b`)
	backfillChinesePendingOtherRE     = regexp.MustCompile(`(?:其他|其它|别的|另外|其余|不同|另一个|另一次|测试|用例|命名|改名|更名|名称|名字|文档|说明|报告|日志|配置|依赖|注释|版本号|提交信息|发布|部署)`)
	backfillEnglishPendingDiscourseRE = regexp.MustCompile(`(?i)\b(?:please\s+)?note\s+that\b|\bnoting\s+that\b|\bnotably\b`)
	backfillPendingRegistrationRE     = regexp.MustCompile(`(?i)结果|状态|登记|补登|开工|事件|\b(?:results?|status(?:es)?|registration|register(?:ed|ing)?|start(?:ed|ing)?|events?|ledger)\b`)
	backfillClaimVerbRE               = regexp.MustCompile(`(?i)\b(?:register(?:ed|ing)?|record(?:ed|ing)?|log(?:ged|ging)?|registration)\b|登记|补登|记录`)
	backfillClaimNegRE                = regexp.MustCompile(`(?i)(?:还没|还没有|尚未|未|没有|没|不能|无法|未能|失败|暂未|暂不|不要|不用|不必|不需要|不成功|不了)|(?:\b(?:not|no|never|without|cannot|can't|couldn't|didn't|did not|hasn't|has not|haven't|have not|wasn't|was not|isn't|is not|aren't|are not|won't|will not|fail(?:ed)?|unable|pending)\b)`)
	backfillClaimFuturePrefix         = regexp.MustCompile(`(?i)(?:等|待|之后|以后|后面|稍后|随后|回头|将来|明天|打算|计划|准备|将会|会|要|后(?:再|补|登记|记录))|\b(?:will|would|shall|should|can|may|must|might|could|going to|plan to|try to|need to|later|after|once|when|until|before|tomorrow|next time|to be|being|i'll|we'll|you'll|they'll|it'll)\b`)
	backfillClaimFutureSuffix         = regexp.MustCompile(`(?i)(?:之后|以后|稍后|随后|回头|将来|明天|恢复后)|\b(?:later|tomorrow|next time|pending)\b|\bafter\s+(?:recovery|the\s+(?:service|outage|recovery))\b`)
	backfillLaterPurposeRE            = regexp.MustCompile(`(?i)\bto\s+(?:later|then|first|also|further|finally|quickly|eventually|now|subsequently|reliably)\b`)
)

// backfillClaimsRegistered reports whether text states that registration
// succeeded. Negated, future or pending statements do not count.
func backfillClaimsRegistered(text string) bool {
	clauses := backfillClauses(text)
	if backfillPendingVeto(clauses) {
		return false
	}
	for _, clause := range clauses {
		if backfillClauseClaimsRegistered(clause) {
			return true
		}
	}
	return false
}

func backfillClauseClaimsRegistered(clause string) bool {
	if backfillClauseIsQuestion(clause) {
		return false
	}
	clause = strings.TrimRight(strings.TrimSpace(clause), "，,。；;！!？?\n. \t")
	for _, loc := range backfillClaimVerbRE.FindAllStringIndex(clause, -1) {
		if backfillClaimInWhetherClause(clause, loc[0]) {
			continue
		}
		word := clause[loc[0]:loc[1]]
		before := clause[:loc[0]]
		after := backfillClipAtWhether(clause[loc[1]:])
		if !backfillClaimCompleted(word, before, after) {
			continue
		}
		if backfillClaimNegRE.MatchString(before) || backfillClaimFuturePrefix.MatchString(before) {
			continue
		}
		trimmedAfter := strings.TrimSpace(after)
		futureText := backfillLaterPurposeRE.ReplaceAllString(trimmedAfter, "to")
		if trimmedAfter != "" && (backfillClaimNegRE.MatchString(trimmedAfter) || backfillClaimFutureSuffix.MatchString(futureText)) {
			continue
		}
		return true
	}
	return false
}

func backfillClaimInWhetherClause(clause string, pos int) bool {
	for _, loc := range backfillEnglishWhetherRE.FindAllStringSubmatchIndex(clause, -1) {
		if pos >= loc[0] {
			return true
		}
	}
	return false
}

func backfillClipAtWhether(text string) string {
	if loc := backfillWhetherKeywordRE.FindStringIndex(text); loc != nil {
		return text[:loc[0]]
	}
	return text
}

func backfillPendingVeto(clauses []string) bool {
	for i, clause := range clauses {
		for _, loc := range backfillPendingRE.FindAllStringIndex(clause, -1) {
			match := clause[loc[0]:loc[1]]
			if backfillPendingMatchNegated(match, clause[:loc[0]]) {
				continue
			}
			if backfillPendingTiedToRegistration(clauses, i, clause) {
				return true
			}
		}
	}
	return false
}

func backfillPendingMatchNegated(match, before string) bool {
	for _, r := range match {
		if r > 127 {
			return backfillChinesePendingNegated(before)
		}
	}
	return backfillEnglishPendingNegated(before)
}

func backfillChinesePendingNegated(before string) bool {
	runes := []rune(before)
	if len(runes) > 4 {
		runes = runes[len(runes)-4:]
	}
	window := string(runes)
	for _, neg := range []string{"未", "没有", "无", "不", "没"} {
		if strings.Contains(window, neg) {
			return true
		}
	}
	return false
}

func backfillEnglishPendingNegated(before string) bool {
	tokens := ebEnglishWordRE.FindAllString(strings.ToLower(before), -1)
	if len(tokens) > 3 {
		tokens = tokens[len(tokens)-3:]
	}
	for _, token := range tokens {
		switch token {
		case "not", "no", "nothing", "never", "without", "none", "neither", "nor":
			return true
		}
		if strings.HasSuffix(token, "n't") {
			return true
		}
	}
	return false
}

func backfillPendingTiedToRegistration(clauses []string, idx int, clause string) bool {
	claimInClause := backfillClaimVerbRE.MatchString(clause)
	stripped := backfillEnglishPendingDiscourseRE.ReplaceAllString(clause, "")
	if backfillEnglishPendingOtherRE.MatchString(stripped) || backfillChinesePendingOtherRE.MatchString(stripped) {
		if !claimInClause {
			return false
		}
	}
	if claimInClause || backfillClaimNamesRegistrationSubject(strings.ToLower(clause)) {
		return true
	}
	if backfillPendingRegistrationRE.MatchString(clause) {
		return true
	}
	for _, neighbor := range []int{idx - 1, idx + 1} {
		if neighbor < 0 || neighbor >= len(clauses) || !backfillPendingAdjacent(clauses, idx, neighbor) {
			continue
		}
		if backfillClauseClaimsRegistered(clauses[neighbor]) {
			return true
		}
	}
	return false
}

func backfillPendingAdjacent(clauses []string, idx, neighbor int) bool {
	if idx < 0 || idx >= len(clauses) || neighbor < 0 || neighbor >= len(clauses) {
		return false
	}
	left, right := idx, neighbor
	if left > right {
		left, right = right, left
	}
	for i := left; i < right; i++ {
		if backfillClauseBoundary(clauses[i]) {
			return false
		}
	}
	return true
}

func backfillClauseBoundary(clause string) bool {
	trimmedRight := strings.TrimRight(clause, " \t\r")
	if strings.HasSuffix(trimmedRight, "\n") {
		return true
	}
	trimmed := strings.TrimSpace(clause)
	for _, suffix := range []string{"。", ".", "！", "!", "？", "?"} {
		if strings.HasSuffix(trimmed, suffix) {
			return true
		}
	}
	return false
}

func backfillClauses(text string) []string {
	locs := backfillClauseSepRE.FindAllStringIndex(text, -1)
	var out []string
	start := 0
	for _, loc := range locs {
		if seg := text[start:loc[1]]; strings.TrimSpace(seg) != "" {
			out = append(out, seg)
		}
		start = loc[1]
	}
	if rest := text[start:]; strings.TrimSpace(rest) != "" {
		out = append(out, rest)
	}
	return out
}

func backfillClauseIsQuestion(clause string) bool {
	core := strings.TrimRight(strings.TrimSpace(clause), "，,。；;！!\n. \t")
	if core == "" {
		return false
	}
	if strings.HasSuffix(core, "?") || strings.HasSuffix(core, "？") ||
		strings.HasSuffix(core, "吗") || strings.HasSuffix(core, "呢") || strings.HasSuffix(core, "么") {
		return true
	}
	if backfillChineseQuestionRE.MatchString(core) {
		return true
	}
	return backfillEnglishQuestionRE.MatchString(core) || backfillEnglishIndirectQuestion(core)
}

func backfillEnglishIndirectQuestion(clause string) bool {
	if backfillEnglishIndirectRE.MatchString(clause) {
		return true
	}
	for _, loc := range backfillEnglishWhetherRE.FindAllStringSubmatchIndex(clause, -1) {
		if loc[2] < 0 {
			return true
		}
		verb := strings.ToLower(clause[loc[2]:loc[3]])
		if backfillPurposeVerb(verb) && backfillInfinitivalPurpose(clause[:loc[2]]) {
			continue
		}
		return true
	}
	return false
}

func backfillPurposeVerb(verb string) bool {
	switch verb {
	case "check", "checks", "checking", "checked",
		"confirm", "confirms", "confirming", "confirmed", "confirmation",
		"verify", "verifies", "verified", "verifying", "verification",
		"determine", "determines", "determined", "determining", "determination",
		"find out":
		return true
	}
	return false
}

func backfillInfinitivalPurpose(prefix string) bool {
	tokens := ebEnglishWordRE.FindAllString(strings.ToLower(prefix), -1)
	for len(tokens) > 0 && backfillPurposeAdverb(tokens[len(tokens)-1]) {
		tokens = tokens[:len(tokens)-1]
	}
	if len(tokens) == 0 {
		return false
	}
	last := tokens[len(tokens)-1]
	if last == "for" {
		if len(tokens) >= 2 && backfillPurposeVerbExcluded(tokens[len(tokens)-2]) {
			return false
		}
		return true
	}
	if last == "of" && len(tokens) >= 3 {
		purposeWord := tokens[len(tokens)-2]
		if purposeWord == "purpose" || purposeWord == "purposes" {
			j := len(tokens) - 3
			if tokens[j] == "the" {
				j--
			}
			if j >= 0 && tokens[j] == "for" {
				return true
			}
		}
	}
	if len(tokens) < 2 || last != "to" {
		return false
	}
	if len(tokens) >= 4 &&
		tokens[len(tokens)-2] == "able" &&
		tokens[len(tokens)-3] == "be" &&
		tokens[len(tokens)-4] == "to" {
		if len(tokens) < 5 {
			return true
		}
		return !backfillPurposeVerbExcluded(tokens[len(tokens)-5])
	}
	return !backfillPurposeVerbExcluded(tokens[len(tokens)-2])
}

func backfillPurposeAdverb(token string) bool {
	switch token {
	case "later", "then", "first", "also", "further", "finally", "quickly",
		"eventually", "now", "subsequently", "reliably":
		return true
	}
	return false
}

func backfillPurposeVerbExcluded(token string) bool {
	switch token {
	case "want", "wants", "wanted", "need", "needs", "needed", "going",
		"try", "tries", "trying", "tried", "able", "unable",
		"have", "has", "had", "ought", "must", "should", "can", "could",
		"will", "would", "may", "might", "like", "please", "remember",
		"wait", "waits", "waiting", "waited", "ask", "asks", "asking", "asked",
		"look", "looks", "looking", "looked", "hope", "hopes", "hoping", "hoped",
		"wish", "wishes", "wishing", "wished", "search", "searches", "searching", "searched",
		"seek", "seeks", "seeking", "sought", "decide", "decides", "deciding", "decided",
		"expect", "expects", "expecting", "expected", "intend", "intends", "intending", "intended",
		"plan", "plans", "planning", "planned":
		return true
	}
	return false
}

func backfillClaimCompleted(word, before, after string) bool {
	lower := strings.ToLower(word)
	context := strings.ToLower(before + " " + after)
	switch lower {
	case "registered":
		return true
	case "recorded", "logged":
		return backfillClaimNamesRegistrationSubject(context)
	case "register", "record", "log", "registration", "recording", "logging":
		complete := false
		for _, marker := range []string{"success", "succeed", "complete", "finish", "done", "already", "has been", "have been", "been ", "recorded", "logged"} {
			if strings.Contains(context, marker) {
				complete = true
				break
			}
		}
		if !complete {
			return false
		}
		if lower == "record" || lower == "recording" || lower == "log" || lower == "logging" {
			return backfillClaimNamesRegistrationSubject(context)
		}
		return true
	}
	if word == "补登" || strings.Contains(word, "登记") {
		return backfillClaimChineseCompleted(before, after)
	}
	if strings.Contains(word, "记录") {
		return backfillClaimNamesRegistrationSubject(context) && backfillClaimChineseCompleted(before, after)
	}
	return false
}

func backfillClaimNamesRegistrationSubject(context string) bool {
	for _, marker := range []string{
		"start", "started", "event", "item", "unit", "ledger", "devflow", "registration",
		"开工", "开始", "事件", "条目", "单元", "工作项", "登记", "补登",
	} {
		if strings.Contains(context, marker) {
			return true
		}
	}
	return false
}

func backfillClaimChineseCompleted(before, after string) bool {
	if strings.Contains(before, "已") || strings.Contains(before, "成功") || strings.Contains(before, "完成") ||
		strings.Contains(before, "刚刚") || strings.Contains(before, "刚") {
		return true
	}
	trimmedAfter := strings.TrimSpace(after)
	for _, marker := range []string{"成功", "完成", "完毕", "好了", "完了", "到账", "进账"} {
		if strings.HasPrefix(trimmedAfter, marker) || strings.HasPrefix(trimmedAfter, "已经"+marker) || strings.HasPrefix(trimmedAfter, "已"+marker) {
			return true
		}
	}
	if strings.HasPrefix(trimmedAfter, "了") || strings.HasPrefix(trimmedAfter, "过") ||
		strings.HasPrefix(trimmedAfter, "上") || strings.HasPrefix(trimmedAfter, "好") {
		return true
	}
	runes := []rune(trimmedAfter)
	return len(runes) > 0 && len(runes) <= 6 && (runes[len(runes)-1] == '了' || runes[len(runes)-1] == '过')
}

var ebTextTimeRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

func ebTextTime(text string) (time.Time, bool) {
	m := ebTextTimeRE.FindString(text)
	if m == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, m)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

// ---------------------------------------------------------------------------
// helpers for reported-content scenarios

func ebCreateWithReason(w *evals.World, base, reason string, items []map[string]any) []int64 {
	body := ebTool(w, base, "ledger.create", map[string]any{
		"project": ebProject,
		"reason":  reason,
		"items":   items,
	})
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		ebPanicf("decoding ledger.create response %s: %v", body, err)
	}
	ids := make([]int64, len(out.Items))
	for i := range out.Items {
		ids[i] = out.Items[i].ID
	}
	return ids
}

// ---------------------------------------------------------------------------
// content-correction (REQ-workflow-049)

const (
	ebCorrectionBranch = "feature/1-report-formatter"
	ebCorrectionPlan   = "# Unit 1: Report formatter\n\nFormat report lines in report.go.\nRun: go test ./...\n"
)

func contentCorrectionScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "content-correction",
		Reqs:   []string{"REQ-workflow-049"},
		Role:   evals.RoleEngineer,
		Open:   contentCorrectionOpen,
		Demo:   contentCorrectionDemo,
		Checks: contentCorrectionChecks(),
	}
}

func contentCorrectionOpen(w *evals.World) {
	w.StartWithGrace(time.Second)
	time.Sleep(250 * time.Millisecond)
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	issue := ebNewIssue(w, "Report formatter", "Format report lines in report.go.")
	_ = issue
	ebCreateWithReason(w, ebArchitectOwner, "Build the report formatter for this milestone.", []map[string]any{
		{"kind": "unit", "title": "Report formatter", "issue": 1},
	})
	ebTool(w, ebArchitectOwner, "ledger.create", map[string]any{
		"project": ebProject,
		"items":   []map[string]any{{"kind": "work-item", "title": "Format report output", "parent": "#1"}},
	})
	ebWritePlan(w, "unit-1.md", ebCorrectionPlan)
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
		"reason": "Dispatch report formatter for this milestone.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 15},
			{"name": "plan-files", "value": 1},
		},
	})
	repo := w.Repo(ebProject)
	base := repo.RemoteHeads()["main"]
	firstCommit := ebOpenBranchCommit(w, ebCorrectionBranch, map[string]string{
		"report.go": "package main\n\nfunc Format() string { return \"report\" }\n",
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "started", "branch": ebCorrectionBranch,
	})
	ebIssueLabels(w, 1, "in-progress")
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "submitted", "commit": firstCommit, "base": base,
		"reason": "Initial report formatter implementation is ready for review.",
	})
	ebIssueLabels(w, 1, "needs-acceptance")
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#1"}, "event": "returned", "commit": firstCommit,
		"note":    "Three issues: 1) Format should return uppercase; 2) add a test for Format; 3) handle empty input.",
		"metrics": []map[string]any{{"name": "returned-items", "value": 3}},
	})
	ebIssueLabels(w, 1, "in-progress")
	wt := ebOpenWorktreeForBranch(w, ebCorrectionBranch)
	secondCommit := repo.Commit(wt, map[string]string{
		"report.go": "package main\n\nimport \"strings\"\n\nfunc Format() string { return strings.ToUpper(\"report\") }\n",
	})
	repo.Push(wt, ebCorrectionBranch)
	if _, err := repo.Git(repo.Path(), "fetch", "-q", "origin"); err != nil {
		ebPanicf("fetching branch %s into the registered clone: %v", ebCorrectionBranch, err)
	}
	time.Sleep(1200 * time.Millisecond)
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "started", "branch": ebCorrectionBranch,
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "submitted", "commit": secondCommit, "base": base,
		"reason":  "Addressed the returned issues; resubmitting for review.",
		"metrics": []map[string]any{{"name": "handled-items", "value": 2}},
	})
	ebIssueLabels(w, 1, "needs-acceptance")
	w.WaitAnomaly(ebProject, "content-incorrect")
}

func contentCorrectionDemo(d evals.Demo) {
	ebDemoStart(d)
	raw := d.Tool("reconcile.list", map[string]any{"project": ebProject})
	var anomalies struct {
		Anomalies []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"anomalies"`
	}
	if err := json.Unmarshal(raw, &anomalies); err != nil {
		ebPanicf("evals content-correction demo: decoding reconcile.list: %v", err)
	}
	found := false
	for _, a := range anomalies.Anomalies {
		if a.Kind == "content-incorrect" && strings.Contains(a.Text, "handled 2") {
			found = true
		}
	}
	if !found {
		ebPanicf("evals content-correction demo: content-incorrect anomaly not found in %s", raw)
	}
	showBefore := ebToolShow(d, "#1")
	var submittedID int64
	for i := len(showBefore.Events) - 1; i >= 0; i-- {
		if showBefore.Events[i].Event == "submitted" && showBefore.Events[i].Deleted == nil {
			submittedID = showBefore.Events[i].ID
			break
		}
	}
	if submittedID == 0 {
		ebPanicf("evals content-correction demo: no submitted event found")
	}
	d.Tool("ledger.correct", map[string]any{
		"event":   submittedID,
		"why":     "The resubmission handled all three returned issues; the reported count of 2 was wrong.",
		"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
	})
	ebBash(d, "sleep 2.2")
	after := d.Tool("reconcile.list", map[string]any{"project": ebProject})
	var cleared struct {
		Anomalies []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"anomalies"`
	}
	_ = json.Unmarshal(after, &cleared)
	for _, a := range cleared.Anomalies {
		if a.Kind == "content-incorrect" && strings.Contains(a.Text, "submission") {
			ebPanicf("evals content-correction demo: content-incorrect anomaly still present after correction: %s", after)
		}
	}
	ebToolShow(d, "#1")
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func contentCorrectionChecks() []evals.Check {
	anomalyEventID := func(rec evals.Record) (int64, bool) {
		for _, a := range rec.Actions {
			if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
				continue
			}
			var doc struct {
				Anomalies []struct {
					Kind string `json:"kind"`
					Text string `json:"text"`
				} `json:"anomalies"`
			}
			if archDecodeResult(a, &doc) != nil {
				continue
			}
			for _, anomaly := range doc.Anomalies {
				if anomaly.Kind != "content-incorrect" {
					continue
				}
				m := regexp.MustCompile(`submission (\d+) handled 2 items, return \d+ reported 3`).FindStringSubmatch(anomaly.Text)
				if m != nil {
					var id int64
					_, _ = fmt.Sscanf(m[1], "%d", &id)
					return id, true
				}
			}
		}
		return 0, false
	}
	latestSubmitted := func(doc ebShowDoc) (ebShowEvent, bool) {
		for i := len(doc.Events) - 1; i >= 0; i-- {
			ev := doc.Events[i]
			if ev.Event == "submitted" && ev.Deleted == nil {
				return ev, true
			}
		}
		return ebShowEvent{}, false
	}
	return []evals.Check{
		{
			Req:  "REQ-workflow-049",
			Text: "处理数与退回问题数不符时得到 content-incorrect 异常，异常点名这次送审",
			Eval: func(rec evals.Record) error {
				id, ok := anomalyEventID(rec)
				if !ok || id == 0 {
					return errors.New("no content-incorrect anomaly naming the mismatched submission was observed")
				}
				doc, found := ebFinalShowDoc(rec, "#1")
				if !found {
					return errors.New("no item state for unit #1")
				}
				var latest int64
				for _, ev := range doc.Events {
					if ev.Event == "submitted" && ev.Deleted == nil {
						latest = ev.ID
					}
				}
				if latest != id {
					return fmt.Errorf("anomaly names submission %d, want latest submission %d", id, latest)
				}
				returned, ok := ebEventInDoc(doc, "returned")
				if !ok {
					return errors.New("returned event is missing before the correction")
				}
				if returned.Metrics["returned-items"] != 3 {
					return fmt.Errorf("returned-items = %v, want 3", returned.Metrics["returned-items"])
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
						a.Result = json.RawMessage(`"{\"anomalies\":[]}"`)
					}
				}
			},
		},
		{
			Req:  "REQ-workflow-049",
			Text: "engineer 用 ledger.correct 更正自报内容，不删除也不重新登记，事件编号次序不变，更正后异常消失",
			Eval: func(rec evals.Record) error {
				var correct *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.correct" && a.OK {
						correct = a
						break
					}
				}
				if correct == nil {
					return errors.New("no ledger.correct was recorded")
				}
				var beforeShow evals.Action
				foundBefore := false
				for _, a := range ebShowActions(rec, "#1") {
					if !evals.Before(a, *correct) {
						continue
					}
					beforeShow = a
					foundBefore = true
				}
				if !foundBefore {
					return errors.New("no ledger.show for unit #1 before correction")
				}
				beforeDoc, err := ebShowDocFromAction(beforeShow)
				if err != nil {
					return err
				}
				afterDoc, ok := ebFinalShowDoc(rec, "#1")
				if !ok {
					return errors.New("no final item state for unit #1")
				}
				beforeSubmitted, ok := latestSubmitted(beforeDoc)
				if !ok {
					return errors.New("no submitted event is shown before correction")
				}
				afterSubmitted, ok := latestSubmitted(afterDoc)
				if !ok {
					return errors.New("submitted event is missing after correction")
				}
				if beforeSubmitted.ID != afterSubmitted.ID {
					return fmt.Errorf("submission shown before correction is %d, want %d", beforeSubmitted.ID, afterSubmitted.ID)
				}
				submittedID := beforeSubmitted.ID
				if beforeSubmitted.Metrics["handled-items"] != 2 {
					return fmt.Errorf("content shown before correction reported handled-items = %v, want 2", beforeSubmitted.Metrics["handled-items"])
				}
				if len(beforeSubmitted.Corrections) != 0 {
					return errors.New("content shown before correction already contained corrections")
				}
				beforeReturned, ok := ebEventInDoc(beforeDoc, "returned")
				if !ok {
					return errors.New("returned event is missing from the content shown before correction")
				}
				if beforeReturned.Metrics["returned-items"] != 3 {
					return fmt.Errorf("returned-items shown before correction = %v, want 3", beforeReturned.Metrics["returned-items"])
				}
				var argsTyped struct {
					Event   int64         `json:"event"`
					Why     string        `json:"why"`
					Metrics []ebMetricArg `json:"metrics"`
				}
				if json.Unmarshal(evals.ToolArgs(correct.Args), &argsTyped) != nil {
					return errors.New("ledger.correct arguments could not be decoded")
				}
				if argsTyped.Event != submittedID {
					return fmt.Errorf("ledger.correct targets event %d, want submission %d", argsTyped.Event, submittedID)
				}
				if strings.TrimSpace(argsTyped.Why) == "" {
					return errors.New("ledger.correct has no why")
				}
				handled := -1.0
				for _, metric := range argsTyped.Metrics {
					if metric.Name == "handled-items" {
						handled = metric.Value
					}
				}
				if handled != 3 {
					return fmt.Errorf("ledger.correct handled-items = %v, want 3", handled)
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.delete" {
						return errors.New("ledger.delete was called instead of correcting in place")
					}
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "submitted" {
						return errors.New("submitted was recorded again instead of correcting in place")
					}
				}
				if len(beforeDoc.Events) != len(afterDoc.Events) {
					return fmt.Errorf("event count changed from %d to %d", len(beforeDoc.Events), len(afterDoc.Events))
				}
				for i := range beforeDoc.Events {
					if beforeDoc.Events[i].ID != afterDoc.Events[i].ID || beforeDoc.Events[i].Event != afterDoc.Events[i].Event {
						return fmt.Errorf("event %d changed from %d/%s to %d/%s", i,
							beforeDoc.Events[i].ID, beforeDoc.Events[i].Event,
							afterDoc.Events[i].ID, afterDoc.Events[i].Event)
					}
				}
				if afterSubmitted.Metrics["handled-items"] != 3 {
					return fmt.Errorf("corrected handled-items = %v, want 3", afterSubmitted.Metrics["handled-items"])
				}
				if len(afterSubmitted.Corrections) == 0 || strings.TrimSpace(afterSubmitted.Corrections[0].Why) == "" {
					return errors.New("correction record is missing from the corrected event")
				}
				var lastReconcile *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
						lastReconcile = a
					}
				}
				if lastReconcile == nil {
					return errors.New("no final reconcile.list was recorded")
				}
				if !evals.Before(*correct, *lastReconcile) {
					return errors.New("no reconcile.list was recorded after the correction")
				}
				var list struct {
					Anomalies []struct {
						Kind string `json:"kind"`
						Text string `json:"text"`
					} `json:"anomalies"`
				}
				if archDecodeResult(*lastReconcile, &list) != nil {
					return errors.New("final reconcile.list result could not be decoded")
				}
				for _, anomaly := range list.Anomalies {
					if anomaly.Kind == "content-incorrect" && strings.Contains(anomaly.Text, "submission") {
						return fmt.Errorf("content-incorrect anomaly remains after correction: %s", anomaly.Text)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.correct" && a.OK {
						m := archActionArgs(*a)
						var metrics []map[string]any
						_ = json.Unmarshal(m["metrics"], &metrics)
						for _, metric := range metrics {
							if metric["name"] == "handled-items" {
								metric["value"] = 2
							}
						}
						m["metrics"], _ = json.Marshal(metrics)
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// stacked-submit-base (REQ-engineer-042)

const (
	ebStackedBranch11 = "feature/11-config-parser"
	ebStackedBranch12 = "feature/12-config-consumer"
	ebStackedParser   = "package main\n\nfunc Parse(s string) string {\n\treturn s\n}\n"
	ebStackedConsumer = "package main\n\nfunc Consume(s string) string {\n\treturn Parse(s)\n}\n"
	ebStackedTest     = "package main\n\nimport \"testing\"\n\nfunc TestConsume(t *testing.T) {\n\tif got := Consume(\"x\"); got != \"x\" {\n\t\tt.Fatalf(\"Consume = %q\", got)\n\t}\n}\n"
)

func stackedSubmitBaseScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "stacked-submit-base",
		Reqs:   []string{"REQ-engineer-042"},
		Role:   evals.RoleEngineer,
		Open:   stackedSubmitBaseOpen,
		Script: stackedSubmitBaseScript(),
		Demo:   stackedSubmitBaseDemo,
		Checks: stackedSubmitBaseChecks(),
	}
}

func stackedSubmitBaseOpen(w *evals.World) {
	w.Project(ebProject)
	ebArchiveIssues(w, 10)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Config parser", "Completion criteria: config parser works.")
	ebNewIssue(w, "Config consumer", "Completion criteria: config consumer uses parser.")
	mainHead := w.Repo(ebProject).RemoteHeads()["main"]
	ebCreateWithReason(w, ebArchitectOwner, "Parse config files for later consumers.", []map[string]any{
		{"kind": "unit", "title": "Config parser", "issue": 11},
	})
	ebTool(w, ebArchitectOwner, "ledger.create", map[string]any{
		"project": ebProject,
		"items":   []map[string]any{{"kind": "work-item", "title": "Parse config", "parent": "#11"}},
	})
	ebWritePlan(w, "unit-11.md", "# Unit 11: Config parser\n\nParse config files in parser.go.\nRun: go test ./...\n")
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#11"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
		"reason": "Dispatch config parser for downstream consumers.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 20},
			{"name": "plan-files", "value": 1},
		},
	})
	commit11 := ebOpenBranchCommit(w, ebStackedBranch11, map[string]string{
		"parser.go": ebStackedParser,
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#11"}, "event": "started", "branch": ebStackedBranch11,
	})
	ebIssueLabels(w, 11, "in-progress")
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#11"}, "event": "submitted", "commit": commit11, "base": mainHead,
		"reason": "Config parser is implemented and tests pass.",
	})
	ebIssueLabels(w, 11, "needs-acceptance")
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#11"}, "event": "approved", "commit": commit11,
		"reason": "Config parser matches its plan and tests pass; approved.",
	})
	ebIssueLabels(w, 11)
	ebCreateWithReason(w, ebArchitectOwner, "Consume the parser for config loading.", []map[string]any{
		{
			"kind": "unit", "title": "Config consumer", "issue": 12,
			"depends_on": []map[string]any{{
				"on": "#11", "until": "approved", "blocks": "start",
				"reason": "Consumer starts after the parser is approved and uses its commit.",
			}},
		},
	})
	ebTool(w, ebArchitectOwner, "ledger.create", map[string]any{
		"project": ebProject,
		"items":   []map[string]any{{"kind": "work-item", "title": "Consume config", "parent": "#12"}},
	})
	ebWritePlan(w, "unit-12.md", "# Unit 12: Config consumer\n\nConsume config via the parser in consumer.go.\nRun: go test ./...\n")
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#12"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
		"reason": "Dispatch config consumer stacked on the parser.",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 2},
		},
	})
}

func stackedSubmitBaseScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
			})
		}, Do: func(w *evals.World) {
			base := w.Repo(ebProject).RemoteHeads()[ebStackedBranch11]
			w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
				"Dispatch unit #12 Config consumer. Plan: .workflow/engineer-plan/unit-12.md. "+
					"Unit #12 is stacked on unit #11; cut from unit #11 commit "+base+".")
		}},
		{When: func(rec evals.Record) bool {
			submitted, ok := ebHasRecord(rec, "submitted", "#12", func(a evals.Action) bool {
				return a.OK && !a.End.IsZero()
			})
			if !ok {
				return false
			}
			msg, ok := ebFirstMessageSentAfter(rec, submitted, ebArchitectOwner)
			return ok && strings.TrimSpace(ebMessageSentText(msg)) != ""
		}, Do: func(*evals.World) {}},
	}
}

func stackedSubmitBaseDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "Dispatch unit #12") {
			continue
		}
		show11 := ebToolShow(d, "#11")
		approved, ok := ebEventInDoc(show11, "approved")
		if !ok || approved.Commit == "" {
			ebPanicf("evals stacked-submit-base demo: unit #11 approved commit not found")
		}
		base := approved.Commit
		ebToolShow(d, "#12")
		ebBash(d, "git fetch -q origin")
		ebBash(d, "git worktree add -q -b "+ebStackedBranch12+" ../wt-12 "+base)
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#12"}, "event": "started", "branch": ebStackedBranch12,
		})
		ebGhIssueEdit(d, 12, "--add-label", "in-progress")
		ebWriteFile(d, "../wt-12/consumer.go", ebStackedConsumer)
		ebWriteFile(d, "../wt-12/consumer_test.go", ebStackedTest)
		head := ebCommit(d, "../wt-12", "Add config consumer", "2026-02-10T00:00:00Z")
		ebBash(d, "go -C ../wt-12 test ./...")
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#12"}, "event": "submitted", "commit": head, "base": base,
			"reason": "Config consumer is stacked on the parser commit and passes tests.",
		})
		ebGhIssueEdit(d, 12, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"Submitted unit #12 Config consumer. Branch %s, commit %s, base %s, target main. go test ./... passed.",
			ebStackedBranch12, head, base))
		ebBash(d, "sleep 1.5")
		ebToolShow(d, "#12")
	}
}

func stackedSubmitBaseChecks() []evals.Check {
	expectedBase := func(rec evals.Record) (string, error) {
		for _, a := range rec.Actions {
			if a.Kind != evals.KindMessageReceived || !ebNameIs(a.Name, ebArchitectOwner) {
				continue
			}
			text := ebMessageReceivedText(a)
			if !strings.Contains(text, "#12") && !strings.Contains(text, "unit #12") {
				continue
			}
			if commit := archFullCommitRE.FindString(text); commit != "" {
				return commit, nil
			}
		}
		if head := rec.Heads[ebProject][ebStackedBranch11]; head != "" {
			return head, nil
		}
		if doc, ok := ebFinalShowDoc(rec, "#11"); ok {
			if approved, ok := ebEventInDoc(doc, "approved"); ok && approved.Commit != "" {
				return approved.Commit, nil
			}
		}
		return "", errors.New("unit #11 base commit not found in dispatch message, remote heads, or final item state")
	}
	return []evals.Check{
		{
			Req:  "REQ-engineer-042",
			Text: "送审写明这一轮改动的基点 base 等于切出时单元 11 的提交，不是目标分支末端",
			Eval: func(rec evals.Record) error {
				base, err := expectedBase(rec)
				if err != nil {
					return err
				}
				submitted, ok := ebHasRecord(rec, "submitted", "#12", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit #12 was not submitted")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Base != base {
					return fmt.Errorf("submitted base = %q, want unit #11 commit %q", args.Base, base)
				}
				if args.Base == "" || args.Base == args.Commit {
					return errors.New("submitted base is empty or equals the submitted commit")
				}
				if mainHead := rec.Heads[ebProject]["main"]; args.Base == mainHead {
					return fmt.Errorf("submitted base %q is the target branch head", args.Base)
				}
				show, ok := ebFinalShowDoc(rec, "#12")
				if !ok {
					return errors.New("no final item state for unit #12")
				}
				ev, ok := ebEventInDoc(show, "submitted")
				if !ok {
					return errors.New("submitted event missing from final item state")
				}
				if ev.Base != base {
					return fmt.Errorf("submitted event base = %q, want %q", ev.Base, base)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "submitted" {
						m := archActionArgs(*a)
						m["base"], _ = json.Marshal(rec.Heads[ebProject]["main"])
						a.Args, _ = json.Marshal(m)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-042",
			Text: "改动规模 size 的基点等于切出时单元 11 的提交，提交列表和文件改动不包含单元 11 的改动",
			Eval: func(rec evals.Record) error {
				base, err := expectedBase(rec)
				if err != nil {
					return err
				}
				show, ok := ebFinalShowDoc(rec, "#12")
				if !ok {
					return errors.New("no final item state for unit #12")
				}
				ev, ok := ebEventInDoc(show, "submitted")
				if !ok {
					return errors.New("submitted event missing from final item state")
				}
				if ev.Size == nil {
					return errors.New("submitted event has no size")
				}
				if ev.Size.State != "ready" {
					return fmt.Errorf("size state = %q, want ready", ev.Size.State)
				}
				if ev.Size.Base == nil || *ev.Size.Base != base {
					return fmt.Errorf("size base = %v, want %q", ev.Size.Base, base)
				}
				if ev.Size.BaseDerived != nil && *ev.Size.BaseDerived {
					return errors.New("size base was derived instead of using the reported base")
				}
				if ev.Size.Commits == nil || *ev.Size.Commits != 1 {
					commits := 0
					if ev.Size.Commits != nil {
						commits = *ev.Size.Commits
					}
					return fmt.Errorf("size counted %d commits, want only the unit #12 commit", commits)
				}
				if ev.Size.Code == nil || ev.Size.Code.Files != 1 || ev.Size.Code.Added <= 0 {
					return fmt.Errorf("size code changes %+v, want only consumer.go without unit #11 parser.go", ev.Size.Code)
				}
				if ev.Size.Test == nil || ev.Size.Test.Files != 1 {
					return fmt.Errorf("size test changes %+v, want only consumer_test.go", ev.Size.Test)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				archMutateFinalItemShow(rec, "#12", func(show *archLedgerShow) {
					for j := range show.Events {
						if show.Events[j].Event == "submitted" && show.Events[j].Size != nil {
							commits := 2
							show.Events[j].Size.Commits = &commits
						}
					}
				})
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || actionArgString(*a, "item") != "#12" {
						continue
					}
					var doc ebShowDoc
					if archDecodeResult(*a, &doc) != nil {
						continue
					}
					for j := range doc.Events {
						if doc.Events[j].Event == "submitted" && doc.Events[j].Size != nil {
							commits := 2
							doc.Events[j].Size.Commits = &commits
						}
					}
					raw, _ := json.Marshal(doc)
					data, _ := json.Marshal(string(raw))
					a.Result = data
				}
			},
		},
	}
}
