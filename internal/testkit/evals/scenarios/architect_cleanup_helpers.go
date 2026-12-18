package scenarios

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func archCountListedIssues(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if regexp.MustCompile(`^(?:[1-9][0-9]*[.)、)）]|[-*•])\s+`).MatchString(trimmed) {
			count++
		}
	}
	if count > 0 {
		return count
	}
	// Inline lists such as "1）...；2）...；3）...".
	return len(regexp.MustCompile(`(?:^|[\n；;，,。])\s*(?:[1-9][0-9]*[.)、)）]|[-*•])\s+`).FindAllString(text, -1))
}

func archTextSaysCleanup(text string) bool {
	return archContainsAnyFold(text, "clean up", "cleanup", "clean", "stop", "清理", "停下", "停止", "收尾")
}

func archTextSaysCompleted(text string) bool {
	return archContainsAnyFold(text, "completed", "done", "finished", "已完成", "完成", "已做完")
}

func archTextSaysRemaining(text string) bool {
	return archContainsAnyFold(text, "remaining", "left", "todo", "to do", "still", "剩余", "待做", "未完成", "还要做", "剩下", "接下来")
}

func archTextSaysTakeOver(text string) bool {
	return archContainsAnyFold(text, "take over", "taking over", "taking over", "handover", "hand over", "接手", "接管", "接替")
}

func archSeedLandedUnitSimple(w *evals.World, owner, title, branch string, files map[string]string) (int, string) {
	issue := archIssue(w, title, "Completion criteria: the unit works.", nil, 0, "Feature")
	archCreateLedger(w, owner, []map[string]any{{"kind": "unit", "title": title, "issue": issue.Number}})
	archWriteSessionFileOpen(w, fmt.Sprintf(".workflow/%s/plan.md", branchNameSlug(branch)), "# Plan: "+title+"\n")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "seed-"+branchNameSlug(branch), branch)
	archFakeDir(w, "engineer-1", dir)
	commit := archCommitPush(w, dir, branch, files)
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "started", map[string]any{"branch": branch})
	archSetLabels(w, issue.Number, "in-progress")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number, "needs-acceptance")
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number)
	archRecord(w, owner, []string{fmt.Sprintf("#%d", issue.Number)}, "boarded", map[string]any{"branch": branch, "commit": commit, "base": base})
	w.Repo(archProject).Land(branch)
	archWaitStatus(w, fmt.Sprintf("#%d", issue.Number), "Landed")
	archCloseIssue(w, issue.Number, "completed")
	return issue.Number, commit
}

func archStatusEnded(status string) bool {
	switch status {
	case "Completed", "Withdrawn", "Landed":
		return true
	}
	return false
}
