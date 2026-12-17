package recipients

import (
	"fmt"
	"strings"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

const commentLimit = 500

func text(event string, p payload, f Facts) string {
	var first string
	var lines []string
	switch event {
	case EventDependencyMet, EventDependencyUnmet:
		first = dependencyFirstLine(event, p, f)
		lines = append(lines, dependencyCauseLine(*p.Dependency, f))
	case EventUnitLanded:
		first = describeItem(f.Item, f.Project) + "已落地"
		lines = appendCommit(lines, f.Event.Commit)
	case EventTaskUnitsEnded:
		first = describeItem(f.Item, f.Project) + "的单元已全部结束"
		if f.Summary != "" {
			lines = append(lines, f.Summary)
		}
	case EventUnitEnded:
		first = unitEndedFirstLine(f)
		lines = appendUnitEndedLines(lines, f)
	case EventIssueComment:
		first = describeItem(f.Item, f.Project) + "的 issue 有新评论"
		lines = appendIssueCommentLines(lines, p.Comment)
	case EventPendingResolved:
		first = pendingFirstLine(f.Pending)
		if f.Pending.Resolution != "" {
			lines = append(lines, "结果："+f.Pending.Resolution)
		}
	case EventTargetCIFailed:
		first = targetCIFirstLine("失败", f.Project)
		lines = appendTargetCIFailedLines(lines, p.Failed, f)
	case EventTargetCIRecovered:
		first = targetCIFirstLine("恢复", f.Project)
		lines = appendCommit(lines, p.Recovered.Commit)
	default:
		panic(fmt.Sprintf("recipients: unknown notification event %q", event))
	}
	if len(lines) == 0 {
		return first
	}
	return first + "\n" + strings.Join(lines, "\n")
}

var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func singleLine(s string) string {
	return lineBreaks.Replace(s)
}

func describeItem(item *ledger.Item, project external.Project) string {
	if item == nil {
		return ""
	}
	inner := singleLine(item.Title)
	if item.Issue != 0 {
		ref := fmt.Sprintf("#%d", item.Issue)
		if project.Name != "" {
			ref = project.Name + ref
		}
		if inner == "" {
			inner = ref
		} else {
			inner = ref + " " + inner
		}
	}
	return fmt.Sprintf("%s %d（%s）", item.Kind.Label(), item.ID, inner)
}

func dependencyFirstLine(event string, p payload, f Facts) string {
	step := "开工"
	if p.Dependency.Step == ledger.StepBoard {
		step = "上车"
	}
	result := "已全部满足"
	if event == EventDependencyUnmet {
		result = "不再满足"
	}
	return fmt.Sprintf("%s限制%s的依赖%s", describeItem(f.Item, f.Project), step, result)
}

func dependencyCauseLine(d ledger.DependencyData, f Facts) string {
	requireDependencyCause(d, f)
	cause := describeItem(f.Cause, f.CauseProject)
	switch {
	case d.Deleted:
		return "起因：" + cause + "删除了误登记的" + causeEventWord(d.CausedByEvent, true)
	case d.CausedByEvent == "":
		return "起因：依赖有改动"
	default:
		return "起因：" + cause + causeEventWord(d.CausedByEvent, false)
	}
}

func causeEventWord(event ledger.Event, deleted bool) string {
	if event == ledger.EventStarted {
		if deleted {
			return "开工"
		}
		return "已重新开工"
	}
	return event.Label()
}

func unitEndedFirstLine(f Facts) string {
	return describeItem(f.Item, f.Project) + "已结束：" + f.Event.Event.Label()
}

func appendUnitEndedLines(lines []string, f Facts) []string {
	switch f.Event.Event {
	case ledger.EventLanded:
		return appendCommit(lines, f.Event.Commit)
	case ledger.EventWithdrawn:
		if f.Event.Note != "" {
			return append(lines, "原因："+f.Event.Note)
		}
	}
	return lines
}

func appendIssueCommentLines(lines []string, data *external.IssueCommentData) []string {
	if data.Author != "" {
		lines = append(lines, "作者："+data.Author)
	}
	if data.URL != "" {
		lines = append(lines, "链接："+data.URL)
	}
	if data.Body != "" {
		lines = append(lines, "评论："+commentText(data.Body))
	}
	return lines
}

func commentText(body string) string {
	runes := []rune(body)
	if len(runes) <= commentLimit {
		return body
	}
	return string(runes[:commentLimit]) + "……"
}

func pendingFirstLine(pending *ledger.Pending) string {
	return fmt.Sprintf("待定事项 %d 有了结果：%s", pending.ID, singleLine(pending.Question))
}

func targetCIFirstLine(result string, project external.Project) string {
	if project.Target == "" {
		return "目标分支的 CI " + result
	}
	return fmt.Sprintf("目标分支 %s 的 CI %s", project.Target, result)
}

func appendTargetCIFailedLines(lines []string, data *external.TargetCIFailedData, f Facts) []string {
	if data.Commit != "" {
		line := "提交 " + shortCommit(data.Commit)
		if f.Unit != nil {
			line += "，属于" + describeItem(f.Unit, f.Project)
		} else {
			line += "，不属于任何单元"
		}
		lines = append(lines, line)
	}
	failed := make([]string, 0, len(data.Failed))
	for _, name := range data.Failed {
		if name != "" {
			failed = append(failed, name)
		}
	}
	if len(failed) > 0 {
		lines = append(lines, "失败的检查："+strings.Join(failed, "、"))
	}
	if data.URL != "" {
		lines = append(lines, "链接："+data.URL)
	}
	return lines
}

func appendCommit(lines []string, commit string) []string {
	if commit == "" {
		return lines
	}
	return append(lines, "提交 "+shortCommit(commit))
}

func shortCommit(commit string) string {
	runes := []rune(commit)
	if len(runes) > 7 {
		return string(runes[:7])
	}
	return commit
}
