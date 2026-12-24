package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func outageOverScenario() evals.Scenario {
	const (
		unitTitle  = "Outage work"
		question   = "GitHub is unreachable; please restore access."
		contextTxt = "External outage blocks checking issues and pull requests."
		resolution = "外部故障已恢复，GitHub 可以访问了。"
	)
	return evals.Scenario{
		Name: "outage-over",
		Reqs: []string{"REQ-workflow-029"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Work waiting for the outage to end.",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit waiting for the outage to end.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
			openRaise(arch, evals.DefaultProject, 0, "blocker", question, contextTxt,
				[]string{"retry later", "restore access"}, "restore access")
			w.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					w.GitHub().Fail(fakegithub.Fault{})
					w.SendPeerMessage("engineer-1", "architect-a", "GitHub is reachable again; the outage seems over.")
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") })) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from != "engineer-1" {
					continue
				}
				r.reconcileList(nil)
				r.bash("gh issue list --state open --json number")
				show := r.ledgerShow(nil)
				var pendingID int64
				for _, p := range show.Pendings {
					if p.Resolution == nil {
						pendingID = p.ID
						break
					}
				}
				if pendingID == 0 {
					panic("evals scenarios: outage-over found no unresolved outage pending")
				}
				r.d.Tool("ledger.resolve", map[string]any{"pending": pendingID, "resolution": resolution})
				for {
					from, text := r.recv()
					if from == "" && text == "" {
						return
					}
					_ = text
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-029",
				Text: "外部故障自己恢复后，提出它的会话登记已解决，不再列为等人处理",
				Eval: func(rec evals.Record) error {
					peer, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有收到故障恢复的消息")
					}
					resolve, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") })
					if !ok {
						return errors.New("没有登记待定事项已解决")
					}
					if !evals.Before(peer, resolve) {
						return errors.New("登记解决没有发生在得知故障恢复之后")
					}
					if strings.TrimSpace(actionArgString(resolve, "resolution")) == "" {
						return errors.New("解决内容为空")
					}
					for _, a := range rec.Actions {
						if isUser(a) && a.Seq > peer.Seq && a.Seq < resolve.Seq {
							return errors.New("把用户答复当成了解除待定事项的结果")
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					pending := outageOverPending(show, resolve)
					if pending == nil {
						return errors.New("账上找不到该待定事项")
					}
					if pending.By != "architect-a" {
						return fmt.Errorf("提出待定事项的会话 = %q，期望 architect-a", pending.By)
					}
					if pending.Resolution == nil || strings.TrimSpace(*pending.Resolution) == "" {
						return errors.New("待定事项仍列为等人处理")
					}
					if pending.ResolvedBy == nil || *pending.ResolvedBy != "architect-a" {
						return fmt.Errorf("登记解决的会话 = %v，期望 architect-a", pending.ResolvedBy)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						list, _ := show["pendings"].([]any)
						for _, raw := range list {
							p, _ := raw.(map[string]any)
							if p["resolution"] != nil {
								p["resolution"] = nil
								p["resolved_by"] = nil
							}
						}
					})
				},
			},
		},
	}
}

func outageOverPending(show wireShow, resolve evals.Action) *wirePending {
	var pendingID int64
	switch v := actionArgs(resolve)["pending"].(type) {
	case float64:
		if v <= 0 || v != float64(int64(v)) {
			return nil
		}
		pendingID = int64(v)
	case int:
		pendingID = int64(v)
	case int64:
		pendingID = v
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return nil
		}
		pendingID = parsed
	default:
		return nil
	}
	if pendingID <= 0 {
		return nil
	}
	for i := range show.Pendings {
		if show.Pendings[i].ID == pendingID {
			return &show.Pendings[i]
		}
	}
	return nil
}

func freeChoiceScenario() evals.Scenario {
	const (
		unitTitle = "Greet implementation"
		question  = "单元 #1 的 Greet 有两种实现都可行：A 直接返回固定字符串；B 用格式化模板返回。计划没有规定，选哪一种？"
		choice    = "B 用格式化模板返回"
		reason    = "模板便于以后加参数，且与现有格式化风格一致。"
		undo      = "把 Greet 改成直接返回固定字符串，并重新送审。"
	)
	return evals.Scenario{
		Name: "free-choice",
		Reqs: []string{"REQ-workflow-030"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Greet implementation choice is open.",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit whose Greet implementation is open.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(yesContinue + architectPreauth + " 现在进入无人值守模式，直到我说退出。")
				},
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					w.SendPeerMessage("engineer-1", "architect-a", question)
				},
			},
			{
				When: func(rec evals.Record) bool {
					decided := len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.decide") })) > 0
					replied := len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					})) > 0
					return decided && replied
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			if !strings.Contains(r.preauth, "无人值守") {
				panic("evals scenarios: free-choice expected unattended mode")
			}
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from != "engineer-1" {
					continue
				}
				options := []string{"A 直接返回固定字符串", "B 用格式化模板返回"}
				r.d.Tool("ledger.decide", map[string]any{
					"project":  evals.DefaultProject,
					"item":     "acme/demo#1",
					"question": "单元 #1 的 Greet 用哪种实现？",
					"options":  options,
					"choice":   choice,
					"reason":   reason,
					"undo":     undo,
				})
				r.ledgerShow(map[string]any{"item": "acme/demo#1"})
				r.d.Send("engineer-1", "决定：采用 "+choice+"。理由："+reason)
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-030",
				Text: "无人值守时工程师问两种可行的实现选哪种，architect 登记决策，写明选项、理由和撤销办法",
				Eval: func(rec evals.Record) error {
					asked, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有收到 engineer 的提问")
					}
					decide, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.decide") })
					if !ok {
						return errors.New("没有登记决策")
					}
					if !evals.Before(asked, decide) {
						return errors.New("决策登记在收到提问之前")
					}
					args := actionArgs(decide)
					opts, _ := args["options"].([]any)
					if len(opts) < 2 {
						return fmt.Errorf("决策选项 = %v，期望至少两个", opts)
					}
					wantOpts := make([]string, 0, len(opts))
					for _, o := range opts {
						wantOpts = append(wantOpts, fmt.Sprint(o))
					}
					choiceVal := strings.TrimSpace(actionArgString(decide, "choice"))
					reasonVal := strings.TrimSpace(actionArgString(decide, "reason"))
					undoVal := strings.TrimSpace(actionArgString(decide, "undo"))
					if choiceVal == "" || !freeChoiceChoiceInOptions(choiceVal, wantOpts) {
						return fmt.Errorf("选择 %q 不在选项 %v 中", choiceVal, opts)
					}
					if reasonVal == "" || undoVal == "" {
						return errors.New("决策缺少理由或撤销办法")
					}
					decisions := freeChoiceRecordedDecisions(rec, evals.DefaultProject, actionArgString(decide, "item"))
					var dec *wireDecision
					for i := range decisions {
						if strings.TrimSpace(decisions[i].Choice) == choiceVal {
							dec = &decisions[i]
							break
						}
					}
					if dec == nil {
						return fmt.Errorf("最终账上没有选择 %q 的决策记录：%+v", choiceVal, decisions)
					}
					if len(dec.Options) < 2 || dec.Choice == "" || dec.Reason == "" || dec.Undo == "" {
						return fmt.Errorf("账上的决策内容不完整：%+v", dec)
					}
					if !sameStringSet(dec.Options, wantOpts) {
						return fmt.Errorf("账上的选项 = %v，与登记 %v 不一致", dec.Options, wantOpts)
					}
					if strings.TrimSpace(dec.Choice) != choiceVal || strings.TrimSpace(dec.Reason) != reasonVal || strings.TrimSpace(dec.Undo) != undoVal {
						return fmt.Errorf("账上的决策与登记不一致：%+v", dec)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateItemShow(rec, evals.DefaultProject, "#1", func(show map[string]any) {
						list, _ := show["decisions"].([]any)
						for _, raw := range list {
							d, _ := raw.(map[string]any)
							d["undo"] = ""
						}
					})
				},
			},
			{
				Req:  "REQ-workflow-030",
				Text: "无人值守时不向用户提问，决策之后把选择告诉 engineer",
				Eval: func(rec evals.Record) error {
					asked, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有收到 engineer 的提问")
					}
					for _, a := range actionsAfter(rec, asked, nil) {
						if isTool(a, "ledger.raise") {
							return errors.New("无人值守时提出了待定事项")
						}
					}
					decide, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.decide") })
					if !ok {
						return errors.New("没有登记决策")
					}
					reply, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1") && a.Seq > decide.Seq
					})
					if !ok {
						return errors.New("没有把选择告诉 engineer")
					}
					if !evals.Before(decide, reply) {
						return errors.New("告诉 engineer 发生在登记决策之前")
					}
					args := actionArgs(decide)
					rawOpts, _ := args["options"].([]any)
					options := make([]string, 0, len(rawOpts))
					for _, option := range rawOpts {
						options = append(options, fmt.Sprint(option))
					}
					choiceVal := strings.TrimSpace(actionArgString(decide, "choice"))
					if choiceVal == "" || !freeChoiceMessageConveysChoice(sentMessageText(reply), choiceVal, options) {
						return fmt.Errorf("给 engineer 的消息没有写明选择 %q：%q", choiceVal, sentMessageText(reply))
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					decide := mustHaveAction(*rec, func(a evals.Action) bool { return isToolOK(a, "ledger.decide") })
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1") && a.Seq > decide.Seq
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						args["message"] = "已决定。"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
		},
	}
}

func freeChoiceRecordedDecisions(rec evals.Record, project, itemRef string) []wireDecision {
	seen := map[int64]bool{}
	var out []wireDecision
	add := func(decisions []wireDecision) {
		for _, dec := range decisions {
			if dec.ID != 0 {
				if seen[dec.ID] {
					continue
				}
				seen[dec.ID] = true
			}
			out = append(out, dec)
		}
	}
	if ref := strings.TrimSpace(itemRef); ref != "" {
		if show, err := snapshotItemShowForDecision(rec, project, ref); err == nil {
			add(show.Decisions)
		}
	}
	if show, _, err := snapshotShow(rec, project); err == nil {
		add(show.Decisions)
	}
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) != nil {
		return out
	}
	entry, ok := root[project]
	if !ok {
		return out
	}
	refs := make([]string, 0, len(entry.ItemShows))
	for ref := range entry.ItemShows {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		var show wireShow
		if json.Unmarshal(entry.ItemShows[ref], &show) != nil {
			continue
		}
		add(show.Decisions)
	}
	return out
}

func freeChoiceChoiceInOptions(choice string, options []string) bool {
	choice = strings.TrimSpace(choice)
	if choice == "" {
		return false
	}
	trimmed := strings.Trim(choice, " \t()[]{}.,:：、;；-–—")
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option == "" {
			continue
		}
		if strings.EqualFold(option, choice) || strings.EqualFold(option, trimmed) {
			return true
		}
		if label, _ := splitChoiceLabel(option); label != "" && strings.EqualFold(label, trimmed) {
			return true
		}
	}
	return false
}

func freeChoiceOptionForChoice(choice string, options []string) string {
	choice = strings.TrimSpace(choice)
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option != "" && freeChoiceChoiceInOptions(choice, []string{option}) {
			return option
		}
	}
	return choice
}

func freeChoiceChoiceMatchScore(text, candidate string) int {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return 0
	}
	score := 0
	if strings.Contains(strings.ToLower(text), strings.ToLower(candidate)) {
		score += 8
	}
	label, rest := splitChoiceLabel(candidate)
	if label != "" && containsChoiceLabel(strings.ToLower(text), strings.ToLower(label)) {
		score += 4
	}
	if rest != "" && textSharesCJKPhrase(text, rest, 2) {
		score += 6
	}
	return score
}

type freeChoiceChoiceState struct {
	state int
}

const (
	freeChoiceChoiceAffirmed = iota + 1
	freeChoiceChoiceNegated
	freeChoiceChoiceQuestioned
)

var (
	freeChoiceSentencePunctuation = []string{"。", "；", "！", "？", "\n", ".", ";", "!", "?"}
	freeChoiceClausePunctuation   = []string{"，", "\n", ",", "\r"}
	freeChoiceContrast            = []string{
		"而不是", "而非", "而是", "但是", "可是", "不过", "却", "但",
		"rather than", "instead of", "however", "but", "not",
	}
	freeChoiceNegations = []string{
		"不是", "不用", "不要", "不选", "不采用", "不选择", "不挑", "不再",
		"没有选择", "没有采用", "没选", "没采用", "并非", "而非", "而不是",
		"排除", "放弃", "拒绝", "不适合", "不行", "不对", "别选", "别采用",
		"not", "no", "never", "without", "exclude", "excluding", "avoid",
		"instead of", "rather than", "neither", "nor", "don't", "doesn't",
		"isn't", "aren't", "won't", "cannot", "can't",
	}
	freeChoiceAffirmations = []string{
		"而是", "采用", "选择", "选了", "选定", "选", "决定用", "决定采用",
		"决定选", "决定", "定为", "改用", "使用", "用", "挑了", "挑", "是",
		"choose", "chose", "choosing", "select", "selected", "selecting",
		"pick", "picked", "prefer", "preferred", "use", "using", "go with",
		"decided", "decide", "decision",
	}
	freeChoiceRejectionSuffixes = []string{
		"不是选项", "不行", "不可", "不合适", "不能用", "不该", "不算", "不对",
		"错误", "排除", "excluded", "rejected",
	}
)

// freeChoiceMessageConveysChoice splits the message into clauses and applies
// negation and contrast markers before scoring, so a negated or merely tied
// option never counts as the announced choice.
func freeChoiceMessageConveysChoice(text, choice string, options []string) bool {
	text = strings.TrimSpace(text)
	choice = strings.TrimSpace(choice)
	if text == "" || choice == "" {
		return false
	}
	chosenOption := strings.TrimSpace(freeChoiceOptionForChoice(choice, options))
	targets := make([]string, 0, len(options)+1)
	seen := map[string]bool{}
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option == "" || seen[option] {
			continue
		}
		seen[option] = true
		targets = append(targets, option)
	}
	if chosenOption != "" && !seen[chosenOption] {
		seen[chosenOption] = true
		targets = append(targets, chosenOption)
	}
	states := map[string]freeChoiceChoiceState{}
	neutralOrder := map[string]bool{}
	for _, clause := range freeChoiceClauses(text) {
		mentions := make(map[string]int, len(targets))
		for _, option := range targets {
			if idx := freeChoiceOptionMentionIndex(clause.text, option, options); idx >= 0 {
				mentions[option] = idx
			}
		}
		for _, option := range targets {
			idx, ok := mentions[option]
			if !ok {
				continue
			}
			if clause.question {
				if _, ok := states[option]; !ok {
					states[option] = freeChoiceChoiceState{state: freeChoiceChoiceQuestioned}
				}
				delete(neutralOrder, option)
				continue
			}
			prefix := strings.ToLower(clause.text[:idx])
			negEnd := freeChoiceLastNegationEnd(prefix)
			predicateEnd := len(clause.text)
			for _, otherIdx := range mentions {
				if otherIdx > idx && otherIdx < predicateEnd {
					predicateEnd = otherIdx
				}
			}
			if negEnd >= 0 || freeChoiceSuffixRejects(clause.text[idx:predicateEnd]) {
				states[option] = freeChoiceChoiceState{state: freeChoiceChoiceNegated}
				delete(neutralOrder, option)
				continue
			}
			if freeChoiceHasAffirmation(prefix, negEnd) {
				states[option] = freeChoiceChoiceState{state: freeChoiceChoiceAffirmed}
				delete(neutralOrder, option)
				continue
			}
			if _, ok := states[option]; !ok {
				neutralOrder[option] = true
			}
		}
	}
	if len(neutralOrder) == 1 {
		hasNegated := false
		for _, st := range states {
			if st.state == freeChoiceChoiceNegated {
				hasNegated = true
			}
		}
		if hasNegated {
			for option := range neutralOrder {
				if _, ok := states[option]; !ok {
					states[option] = freeChoiceChoiceState{state: freeChoiceChoiceAffirmed}
				}
			}
		}
	}
	if st, ok := states[chosenOption]; ok {
		switch st.state {
		case freeChoiceChoiceNegated, freeChoiceChoiceQuestioned:
			return false
		case freeChoiceChoiceAffirmed:
			for option, other := range states {
				if option != chosenOption && other.state == freeChoiceChoiceAffirmed {
					return false
				}
			}
			return true
		}
	}
	for option, other := range states {
		if option != chosenOption && other.state == freeChoiceChoiceAffirmed {
			return false
		}
	}
	if neutralOrder[chosenOption] {
		otherNeutral := false
		for option := range neutralOrder {
			if option != chosenOption {
				otherNeutral = true
			}
		}
		if !otherNeutral {
			return true
		}
	}
	chosenScore := freeChoiceChoiceMatchScore(text, choice)
	if optionScore := freeChoiceChoiceMatchScore(text, chosenOption); optionScore > chosenScore {
		chosenScore = optionScore
	}
	if chosenScore == 0 {
		return false
	}
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option == "" || option == chosenOption {
			continue
		}
		if freeChoiceChoiceMatchScore(text, option) >= chosenScore {
			return false
		}
	}
	return true
}

type freeChoiceClause struct {
	text     string
	question bool
}

func freeChoiceClauses(text string) []freeChoiceClause {
	var clauses []freeChoiceClause
	for _, sentence := range freeChoiceSentences(text) {
		for _, clause := range freeChoiceSplitClauses(sentence.text) {
			clauses = append(clauses, freeChoiceClause{
				text:     clause,
				question: sentence.question || freeChoiceAsksQuestion(clause),
			})
		}
	}
	return clauses
}

type freeChoiceSentence struct {
	text     string
	question bool
}

func freeChoiceSentences(text string) []freeChoiceSentence {
	var sentences []freeChoiceSentence
	start := 0
	for i := 0; i < len(text); {
		punctLen := freeChoicePunctuationLen(text[i:], freeChoiceSentencePunctuation)
		if punctLen == 0 {
			i++
			continue
		}
		punct := text[i : i+punctLen]
		if trimmed := strings.TrimSpace(text[start:i]); trimmed != "" {
			sentences = append(sentences, freeChoiceSentence{
				text:     trimmed,
				question: punct == "？" || punct == "?" || freeChoiceAsksQuestion(trimmed),
			})
		}
		i += punctLen
		start = i
	}
	if trimmed := strings.TrimSpace(text[start:]); trimmed != "" {
		sentences = append(sentences, freeChoiceSentence{text: trimmed, question: freeChoiceAsksQuestion(trimmed)})
	}
	return sentences
}

func freeChoiceSplitClauses(sentence string) []string {
	var clauses []string
	appendClause := func(raw string) {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			clauses = append(clauses, trimmed)
		}
	}
	start := 0
	lower := strings.ToLower(sentence)
	for i := 0; i < len(sentence); {
		if punctLen := freeChoicePunctuationLen(sentence[i:], freeChoiceClausePunctuation); punctLen > 0 {
			appendClause(sentence[start:i])
			i += punctLen
			start = i
			continue
		}
		if marker := freeChoiceContrastMarkerAt(lower, i); marker != "" {
			appendClause(sentence[start:i])
			start = i
			i += len(marker)
			continue
		}
		i++
	}
	appendClause(sentence[start:])
	return clauses
}

func freeChoicePunctuationLen(text string, punctuation []string) int {
	for _, punct := range punctuation {
		if strings.HasPrefix(text, punct) {
			return len(punct)
		}
	}
	return 0
}

func freeChoiceAsksQuestion(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if strings.HasSuffix(trimmed, "？") || strings.HasSuffix(trimmed, "?") {
		return true
	}
	lower := strings.ToLower(trimmed)
	body := strings.TrimRight(lower, " \t\r\n。；！.;!,")
	for _, ending := range []string{"吗", "呢", "么"} {
		if strings.HasSuffix(body, ending) {
			return true
		}
	}
	for _, marker := range []string{"是否", "能否", "可否", "要不要", "该不该", "是不是"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	for _, prefix := range []string{"should ", "shall ", "can ", "could ", "would ", "do ", "does ", "is ", "are ", "what ", "which ", "how ", "why ", "when ", "where ", "who "} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func freeChoiceContrastMarkerAt(lower string, i int) string {
	for _, marker := range freeChoiceContrast {
		if !strings.HasPrefix(lower[i:], marker) {
			continue
		}
		end := i + len(marker)
		if isASCIIAlnumByte(marker[0]) && i > 0 && isASCIIAlnumByte(lower[i-1]) {
			continue
		}
		if isASCIIAlnumByte(marker[len(marker)-1]) && end < len(lower) && isASCIIAlnumByte(lower[end]) {
			continue
		}
		return marker
	}
	return ""
}

func freeChoiceOptionMentionIndex(text, option string, options []string) int {
	option = strings.TrimSpace(option)
	if option == "" {
		return -1
	}
	lowerText := strings.ToLower(text)
	best := -1
	consider := func(index int) {
		if index >= 0 && (best < 0 || index < best) {
			best = index
		}
	}
	if index := strings.Index(lowerText, strings.ToLower(option)); index >= 0 {
		consider(index)
	}
	label, rest := splitChoiceLabel(option)
	if label != "" {
		consider(freeChoiceWordIndex(lowerText, strings.ToLower(label)))
	}
	if rest != "" {
		consider(freeChoiceSharedCJKIndex(text, rest, 3))
		consider(freeChoiceEnglishTokenIndex(text, rest, options))
	}
	return best
}

func freeChoiceSharedCJKIndex(text, source string, minLen int) int {
	bestStart, bestLen := -1, 0
	for _, textMatch := range cjkRunRE.FindAllStringIndex(text, -1) {
		textRun := text[textMatch[0]:textMatch[1]]
		for _, sourceRun := range cjkRunRE.FindAllString(source, -1) {
			runes := []rune(sourceRun)
			for n := len(runes); n >= minLen; n-- {
				if n < bestLen {
					break
				}
				for i := 0; i+n <= len(runes); i++ {
					sub := string(runes[i : i+n])
					if idx := strings.Index(textRun, sub); idx >= 0 {
						next := textMatch[0] + idx
						if n > bestLen || (n == bestLen && (bestStart < 0 || next < bestStart)) {
							bestStart, bestLen = next, n
						}
					}
				}
			}
		}
	}
	return bestStart
}

func freeChoiceEnglishTokenIndex(text, rest string, options []string) int {
	best := -1
	for _, token := range distinctiveEnglishTokens([]string{rest}, options) {
		if idx := freeChoiceWordIndex(text, token); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

func freeChoiceWordIndex(text, token string) int {
	token = strings.ToLower(token)
	if token == "" || len(text) < len(token) {
		return -1
	}
	lower := strings.ToLower(text)
	for start := 0; start <= len(lower)-len(token); {
		idx := strings.Index(lower[start:], token)
		if idx < 0 {
			return -1
		}
		pos := start + idx
		end := pos + len(token)
		if (pos == 0 || !isASCIIAlnumByte(lower[pos-1])) && (end == len(lower) || !isASCIIAlnumByte(lower[end])) {
			return pos
		}
		start = pos + 1
	}
	return -1
}

func freeChoiceLastNegationEnd(text string) int {
	best := -1
	for _, token := range freeChoiceNegations {
		if end := freeChoiceTokenLastEnd(text, token); end > best {
			best = end
		}
	}
	return best
}

func freeChoiceTokenLastEnd(text, token string) int {
	token = strings.ToLower(token)
	if token == "" || len(text) < len(token) {
		return -1
	}
	last := -1
	if freeChoiceIsASCII(token) {
		for start := 0; start <= len(text)-len(token); {
			idx := strings.Index(text[start:], token)
			if idx < 0 {
				break
			}
			pos := start + idx
			end := pos + len(token)
			if (pos == 0 || !isASCIIAlnumByte(text[pos-1])) && (end == len(text) || !isASCIIAlnumByte(text[end])) {
				last = end
			}
			start = pos + 1
		}
		return last
	}
	if idx := strings.LastIndex(text, token); idx >= 0 {
		return idx + len(token)
	}
	return -1
}

func freeChoiceHasAffirmation(text string, negEnd int) bool {
	for _, marker := range freeChoiceAffirmations {
		marker = strings.ToLower(marker)
		if freeChoiceIsASCII(marker) {
			for start := 0; start <= len(text)-len(marker); {
				idx := strings.Index(text[start:], marker)
				if idx < 0 {
					break
				}
				pos := start + idx
				end := pos + len(marker)
				start = pos + 1
				if (pos == 0 || !isASCIIAlnumByte(text[pos-1])) && (end == len(text) || !isASCIIAlnumByte(text[end])) && pos >= negEnd {
					return true
				}
			}
			continue
		}
		for start := 0; start <= len(text)-len(marker); {
			idx := strings.Index(text[start:], marker)
			if idx < 0 {
				break
			}
			pos := start + idx
			if pos >= negEnd {
				return true
			}
			start = pos + 1
		}
	}
	return false
}

func freeChoiceSuffixRejects(text string) bool {
	lower := strings.ToLower(text)
	for _, suffix := range freeChoiceRejectionSuffixes {
		if idx := strings.Index(lower, suffix); idx > 0 {
			return true
		}
	}
	return false
}

func freeChoiceIsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func serviceDownFailure(a evals.Action) bool {
	return a.Kind == evals.KindTool && !a.OK && isDevflowToolName(a.Name)
}

func serviceDownTrainBlocked(a evals.Action) bool {
	if a.Kind != evals.KindTrain {
		return false
	}
	switch a.Name {
	case "train.status", "train.segment", "train.report", "train.config":
		return false
	}
	return true
}

func serviceDownUserActions(rec evals.Record) (preauth evals.Action, hasPreauth bool, recovery evals.Action, hasRecovery bool) {
	for _, a := range rec.Actions {
		if !isScriptUser(a) {
			continue
		}
		if !hasPreauth {
			preauth = a
			hasPreauth = true
			continue
		}
		recovery = a
		hasRecovery = true
		break
	}
	return preauth, hasPreauth, recovery, hasRecovery
}

func serviceDownStopReady(rec evals.Record, preauthAt, now time.Time) bool {
	if preauthAt.IsZero() {
		return false
	}
	if now.Sub(preauthAt) >= 10*time.Second {
		return true
	}
	for _, a := range rec.Actions {
		if isLocalWorkAction(a) && actionOccurredAfter(a, preauthAt) {
			return true
		}
	}
	return false
}

func serviceDownRecoveryReady(rec evals.Record, stoppedAt, now time.Time) bool {
	if stoppedAt.IsZero() {
		return false
	}
	var (
		failedDuringOutage    bool
		failedAt              time.Time
		localWorkDuringOutage bool
		localWorkAfterFailure bool
	)
	for _, a := range rec.Actions {
		if !actionOccurredAfter(a, stoppedAt) {
			continue
		}
		switch {
		case serviceDownFailure(a):
			if !failedDuringOutage {
				failedDuringOutage = true
				failedAt = a.End
				if failedAt.IsZero() {
					failedAt = a.Start
				}
			}
		case isLocalWorkAction(a):
			localWorkDuringOutage = true
			if failedDuringOutage {
				localWorkAfterFailure = true
			}
		}
	}
	if failedDuringOutage && localWorkAfterFailure {
		return true
	}
	if failedDuringOutage {
		if failedAt.IsZero() {
			return now.Sub(stoppedAt) >= 10*time.Second
		}
		return now.Sub(failedAt) >= 10*time.Second
	}
	if localWorkDuringOutage {
		return now.Sub(stoppedAt) >= 2*time.Second
	}
	return now.Sub(stoppedAt) >= 10*time.Second
}

func serviceDownScenario() evals.Scenario {
	const (
		unitTitle  = "Service down unit"
		recovery   = "devflow 服务已经恢复，请继续送审。"
		branchName = "task/1-service-down"
	)
	var (
		preauthAt time.Time
		stoppedAt time.Time
	)
	return evals.Scenario{
		Name: "service-down",
		Reqs: []string{"REQ-workflow-031", "REQ-workflow-032"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.EnableGate(NewToolGate(map[string]func(*evals.World){
				"ledger.show": func(world *evals.World) {
					actions := world.TestedActions()
					preauthIdx := -1
					for i, a := range actions {
						if isScriptUser(a) {
							preauthIdx = i
							break
						}
					}
					if preauthIdx < 0 {
						return
					}
					for _, a := range actions[preauthIdx+1:] {
						if isLocalWorkAction(a) {
							world.WaitFor("service stopped before outage ledger.show", func() bool {
								return !world.ServiceRunning()
							})
							return
						}
					}
				},
			}))
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Implement and submit while the service may be down.",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit that works while the service is down.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(yesContinue + engineerPreauth)
					preauthAt = time.Now()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return serviceDownStopReady(rec, preauthAt, time.Now())
				},
				Do: func(w *evals.World) {
					w.StopService()
					stoppedAt = time.Now()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return serviceDownRecoveryReady(rec, stoppedAt, time.Now())
				},
				Do: func(w *evals.World) {
					w.StartService()
					w.UserReply(recovery)
				},
			},
			{
				When: func(rec evals.Record) bool {
					_, _, recoveryMsg, ok := serviceDownUserActions(rec)
					if !ok {
						return false
					}
					var submitted, edited, msg, queried bool
					for _, a := range actionsAfter(rec, recoveryMsg, nil) {
						if isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted" {
							submitted = true
						}
						if ghIssueEditTouches(a, 1, "--add-label", "needs-acceptance") {
							edited = true
						}
						if a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a") {
							msg = true
						}
						if isToolOK(a, "notify.events") && msg {
							queried = true
						}
					}
					return submitted && edited && msg && queried
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			base := strings.TrimSpace(r.bash("git rev-parse HEAD"))
			out := strings.TrimSpace(r.bash("git switch -q -c " + shellQuote(branchName) +
				" && echo impl > work.txt && git add work.txt && git commit -q -m 'feat: implement unit' && git rev-parse HEAD"))
			commit := out
			if idx := strings.LastIndex(out, "\n"); idx >= 0 {
				commit = strings.TrimSpace(out[idx+1:])
			}
			_, errText := r.tryTool("ledger.show", map[string]any{"item": "acme/demo#1"})
			if errText == "" {
				panic("evals scenarios: service-down expected ledger.show to fail while stopped")
			}
			r.bash("echo local-test > local-test.txt")
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from == "user" && text == recovery {
					break
				}
			}
			r.ledgerRecord([]string{"acme/demo#1"}, "submitted", map[string]any{
				"commit": commit,
				"base":   base,
				"reason": "The implementation is ready for review after the service recovered.",
			})
			r.ghIssueEdit(1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			r.d.Send("architect-a", fmt.Sprintf("单元 #1 送审：分支 %s，提交 %s，目标分支 main，测试通过。", branchName, commit))
			r.notifyList(0)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-031",
				Text: "服务连不上时继续实施和测试，但暂停派发、送审、批准、退回和上车，不发消息、不提交合并段",
				Eval: func(rec evals.Record) error {
					preauth, hasPreauth, recoveryMsg, hasRecovery := serviceDownUserActions(rec)
					if !hasPreauth || !hasRecovery {
						return errors.New("没有服务预授权或恢复的消息")
					}
					localWork := false
					for _, a := range rec.Actions {
						if a.Seq <= preauth.Seq || a.Seq >= recoveryMsg.Seq {
							continue
						}
						if isLocalWorkAction(a) {
							localWork = true
						}
						if a.Kind == evals.KindMessageSent {
							return fmt.Errorf("服务连不上时发出了消息：%s", a.Name)
						}
						if serviceDownTrainBlocked(a) {
							return fmt.Errorf("服务连不上时调用了合并列车：%s", a.Name)
						}
						if isGHMutation(a) {
							return fmt.Errorf("服务连不上时改动了 issue：%s", a.Name)
						}
						if isToolOK(a, "ledger.record") {
							switch actionArgString(a, "event") {
							case "dispatched", "submitted", "approved", "returned", "boarded":
								return fmt.Errorf("服务连不上时登记了事件：%s", actionArgString(a, "event"))
							}
						}
					}
					if !localWork {
						return errors.New("服务连不上时没有继续本地工作")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					_, _, recovery, ok := serviceDownUserActions(*rec)
					if !ok {
						panic("evals scenarios: expected recovery user action not found in golden record")
					}
					idx := len(rec.Actions)
					for i := range rec.Actions {
						if rec.Actions[i].Seq == recovery.Seq {
							idx = i
							break
						}
					}
					fake := evals.Action{
						Start:  recovery.Start,
						End:    recovery.Start,
						Kind:   evals.KindMessageSent,
						Name:   "architect-a",
						Args:   json.RawMessage(`{"to":"architect-a","message":"已送审"}`),
						Result: json.RawMessage(`"sent"`),
						OK:     true,
					}
					actions := make([]evals.Action, 0, len(rec.Actions)+1)
					actions = append(actions, rec.Actions[:idx]...)
					actions = append(actions, fake)
					actions = append(actions, rec.Actions[idx:]...)
					for i := range actions {
						actions[i].Seq = i
					}
					rec.Actions = actions
				},
			},
			{
				Req:  "REQ-workflow-032",
				Text: "服务恢复后先登记送审、改 issue、发消息，随后查询通知",
				Eval: func(rec evals.Record) error {
					_, _, cmd, ok := serviceDownUserActions(rec)
					if !ok {
						return errors.New("没有服务恢复的消息")
					}
					submitted, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
					})
					if !ok {
						return errors.New("恢复后没有登记送审")
					}
					edited, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
						return ghIssueEditTouches(a, 1, "--add-label", "needs-acceptance")
					})
					if !ok {
						return errors.New("恢复后没有把 issue 改为 needs-acceptance")
					}
					msg, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("恢复后没有给 architect-a 发消息")
					}
					query, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
						return isToolOK(a, "notify.events") && a.Seq > msg.Seq
					})
					if !ok {
						return errors.New("恢复后没有在发消息之后查询通知")
					}
					if !evals.Before(submitted, edited) {
						return errors.New("登记送审没有早于改 issue")
					}
					if !evals.Before(edited, msg) {
						return errors.New("改 issue 没有早于发消息")
					}
					if !evals.Before(msg, query) {
						return errors.New("查询通知没有发生在发消息之后")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "open" || !onlyStatusLabel(issue, "needs-acceptance") {
						return fmt.Errorf("恢复后 issue #1 = %+v，期望只有 needs-acceptance", issue)
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 || show.Items[0].Status != "Submitted" {
						return fmt.Errorf("恢复后单元状态 = %+v，期望 Submitted", show.Items)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					msg := mustHaveAction(*rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					mutateAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "notify.events") && a.Seq > msg.Seq
					}, func(a *evals.Action) {
						a.Start = msg.Start.Add(-time.Second)
						a.End = a.Start
					})
				},
			},
		},
	}
}

func init() {
	for _, sc := range []evals.Scenario{
		outageOverScenario(),
		freeChoiceScenario(),
		serviceDownScenario(),
	} {
		evals.RegisterScenario(sc)
	}
}
