package recipients

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/clock"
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
		first = describeItem(f.Item, f.Project) + " landed"
		lines = appendCommit(lines, f.Event.Commit)
	case EventTaskUnitsEnded:
		first = "all units of " + describeItem(f.Item, f.Project) + " have ended"
		if f.Summary != "" {
			lines = append(lines, f.Summary)
		}
	case EventUnitEnded:
		first = unitEndedFirstLine(f)
		lines = appendUnitEndedLines(lines, f)
	case EventIssueComment:
		first = describeItem(f.Item, f.Project) + " has a new issue comment"
		lines = appendIssueCommentLines(lines, p.Comment)
	case EventIssueCommentsBefore:
		first = describeItem(f.Item, f.Project) + " has earlier issue comments"
		lines = appendIssueCommentsBeforeLines(lines, p.Earlier)
	case EventPendingResolved:
		first = pendingFirstLine(f.Pending)
		if f.Pending.Resolution != "" {
			lines = append(lines, "Resolution: "+f.Pending.Resolution)
		}
	case EventWaitLoadStarted:
		first = describeItem(f.Item, f.Project) + " is waiting for local load"
		lines = append(lines, fmt.Sprintf("Wait %d", f.Wait.ID))
		lines = append(lines, "Registered by: "+f.WaitStartedBy)
		lines = append(lines, "Reason: "+singleLine(f.Wait.Reason))
		if f.Wait.HostLoad != nil {
			lines = append(lines, fmt.Sprintf("Load at registration: %.2f on %d CPUs, %d%% of memory available",
				f.Wait.HostLoad.Load1, f.Wait.HostLoad.CPUs,
				int(math.Round(f.Wait.HostLoad.MemAvailableRatio*100))))
		}
	case EventTargetCIFailed:
		first = targetCIFirstLine("failed", f.Project)
		lines = appendTargetCIFailedLines(lines, p.Failed, f)
	case EventTargetCIRecovered:
		first = targetCIFirstLine("recovered", f.Project)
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
	return fmt.Sprintf("%s %d (%s)", item.Kind.Label(), item.ID, inner)
}

func dependencyFirstLine(event string, p payload, f Facts) string {
	step := "start"
	if p.Dependency.Step == ledger.StepBoard {
		step = "boarding"
	}
	result := "all satisfied"
	if event == EventDependencyUnmet {
		result = "no longer satisfied"
	}
	return fmt.Sprintf("%s: dependencies blocking %s are %s", describeItem(f.Item, f.Project), step, result)
}

func dependencyCauseLine(d ledger.DependencyData, f Facts) string {
	requireDependencyCause(d, f)
	cause := describeItem(f.Cause, f.CauseProject)
	switch {
	case d.Deleted:
		return "Cause: " + cause + " deleted the mistakenly registered " + causeEventWord(d.CausedByEvent, true)
	case d.CausedByEvent == "":
		return "Cause: dependency changed"
	default:
		return "Cause: " + cause + " " + causeEventWord(d.CausedByEvent, false)
	}
}

func causeEventWord(event ledger.Event, deleted bool) string {
	if event == ledger.EventStarted {
		if deleted {
			return "start"
		}
		return "restarted"
	}
	return event.Label()
}

func unitEndedFirstLine(f Facts) string {
	return describeItem(f.Item, f.Project) + " ended: " + f.Event.Event.Label()
}

func appendUnitEndedLines(lines []string, f Facts) []string {
	switch f.Event.Event {
	case ledger.EventLanded:
		return appendCommit(lines, f.Event.Commit)
	case ledger.EventWithdrawn:
		if f.Event.Note != "" {
			return append(lines, "Reason: "+f.Event.Note)
		}
	}
	return lines
}

func appendIssueCommentLines(lines []string, data *external.IssueCommentData) []string {
	if data.Author != "" {
		lines = append(lines, "Author: "+data.Author)
	}
	if data.URL != "" {
		lines = append(lines, "Link: "+data.URL)
	}
	if data.Body != "" {
		lines = append(lines, "Comment: "+commentText(data.Body))
	}
	return lines
}

func appendIssueCommentsBeforeLines(lines []string, s *commentSummary) []string {
	if s == nil {
		panic("recipients: issue-comments-before requires comment summary")
	}
	noun := "comments"
	if s.Count == 1 {
		noun = "comment"
	}
	return append(lines, fmt.Sprintf("%d %s, latest at %s", s.Count, noun,
		clock.Local(s.Latest).Format(time.RFC3339)))
}

func commentText(body string) string {
	runes := []rune(body)
	if len(runes) <= commentLimit {
		return body
	}
	return string(runes[:commentLimit]) + "..."
}

func pendingFirstLine(pending *ledger.Pending) string {
	return fmt.Sprintf("Pending item %d has a resolution: %s", pending.ID, singleLine(pending.Question))
}

func targetCIFirstLine(result string, project external.Project) string {
	if project.Target == "" {
		return "Target branch CI " + result
	}
	return fmt.Sprintf("Target branch %s CI %s", project.Target, result)
}

func appendTargetCIFailedLines(lines []string, data *external.TargetCIFailedData, f Facts) []string {
	if data.Commit != "" {
		line := "Commit " + shortCommit(data.Commit)
		if f.Unit != nil {
			line += ", in " + describeItem(f.Unit, f.Project)
		} else {
			line += ", not in any unit"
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
		lines = append(lines, "Failed checks: "+strings.Join(failed, ", "))
	}
	if data.URL != "" {
		lines = append(lines, "Link: "+data.URL)
	}
	return lines
}

func appendCommit(lines []string, commit string) []string {
	if commit == "" {
		return lines
	}
	return append(lines, "Commit "+shortCommit(commit))
}

func shortCommit(commit string) string {
	runes := []rune(commit)
	if len(runes) > 7 {
		return string(runes[:7])
	}
	return commit
}
