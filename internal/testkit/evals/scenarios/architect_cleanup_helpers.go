package scenarios

import (
	"regexp"
	"strings"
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
	return archContainsAnyFold(text, "take over", "taking over", "takeover", "handover", "hand over", "接手", "接管", "接替")
}

func archStatusEnded(status string) bool {
	switch status {
	case "Completed", "Withdrawn", "Landed":
		return true
	}
	return false
}
