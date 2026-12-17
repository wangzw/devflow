package ledger

import (
	"strings"

	"github.com/wangzw/devflow/internal/apperr"
)

type recordFields struct {
	Event                                Event
	Assignee, Commit, Base, Branch, Note string
}

type recordEventRule struct {
	required []string
	either   []string
	allowed  []string
}

func checkEventFields(f recordFields) error {
	if f.Event == "" {
		return apperr.New(apperr.InvalidArgument, "event is required")
	}
	if f.Event == EventCreated {
		return apperr.New(apperr.InvalidArgument, "the created event is recorded by ledger.create and cannot be recorded through ledger.record")
	}
	rule, ok := recordEventRuleOf(f.Event)
	if !ok {
		return apperr.New(apperr.InvalidArgument, "unknown event %q", string(f.Event))
	}
	for _, field := range rule.required {
		if !hasText(recordFieldValue(f, field)) {
			return apperr.New(apperr.InvalidArgument, "recording %s requires %s", f.Event, field)
		}
	}
	if len(rule.either) > 0 {
		present := false
		for _, field := range rule.either {
			if hasText(recordFieldValue(f, field)) {
				present = true
				break
			}
		}
		if !present {
			return apperr.New(apperr.InvalidArgument, "recording %s requires %s", f.Event, strings.Join(rule.either, " or "))
		}
	}
	for _, field := range []string{"assignee", "commit", "base", "branch", "note"} {
		if !hasText(recordFieldValue(f, field)) {
			continue
		}
		if !containsString(rule.allowed, field) {
			return apperr.New(apperr.InvalidArgument, "recording %s cannot set %s", f.Event, field)
		}
	}
	if f.Event == EventSubmitted && hasText(f.Base) && !hasText(f.Commit) {
		return apperr.New(apperr.InvalidArgument, "recording submitted cannot set base without commit")
	}
	return nil
}

func recordEventRuleOf(event Event) (recordEventRule, bool) {
	switch event {
	case EventDispatched:
		return recordEventRule{
			required: []string{"assignee"},
			allowed:  []string{"assignee", "note"},
		}, true
	case EventReplanned:
		return recordEventRule{
			required: []string{"note"},
			allowed:  []string{"note"},
		}, true
	case EventStarted:
		return recordEventRule{
			allowed: []string{"branch", "note"},
		}, true
	case EventSubmitted:
		return recordEventRule{
			either:  []string{"commit", "note"},
			allowed: []string{"commit", "note", "base"},
		}, true
	case EventReturned:
		return recordEventRule{
			required: []string{"note"},
			allowed:  []string{"commit", "note"},
		}, true
	case EventApproved:
		return recordEventRule{
			allowed: []string{"commit", "note"},
		}, true
	case EventBoarded:
		return recordEventRule{
			required: []string{"branch", "commit", "base"},
			allowed:  []string{"branch", "commit", "base", "note"},
		}, true
	case EventUnboarded:
		return recordEventRule{
			required: []string{"note"},
			allowed:  []string{"note"},
		}, true
	case EventLanded:
		return recordEventRule{
			required: []string{"commit"},
			allowed:  []string{"commit", "base", "note"},
		}, true
	case EventCompleted:
		return recordEventRule{
			allowed: []string{"note"},
		}, true
	case EventWithdrawn:
		return recordEventRule{
			required: []string{"note"},
			allowed:  []string{"note"},
		}, true
	case EventReopened:
		return recordEventRule{
			required: []string{"note"},
			allowed:  []string{"note"},
		}, true
	default:
		return recordEventRule{}, false
	}
}

func recordFieldValue(f recordFields, field string) string {
	switch field {
	case "assignee":
		return f.Assignee
	case "commit":
		return f.Commit
	case "base":
		return f.Base
	case "branch":
		return f.Branch
	case "note":
		return f.Note
	default:
		return ""
	}
}

func hasText(s string) bool {
	return strings.TrimSpace(s) != ""
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func duplicateOf(events []bookEvent, before EventID, e bookEvent) (EventID, bool) {
	start := len(events) - 1
	if before != 0 {
		start = -1
		for i := range events {
			if events[i].ID == before {
				start = i - 1
				break
			}
		}
	}
	if start < 0 {
		return 0, false
	}
	changed := statusEvents(events)
	for i := start; i >= 0; i-- {
		ev := events[i]
		if ev.Deleted {
			continue
		}
		if ev.Event == e.Event {
			if sameRecordContent(ev, e) {
				return ev.ID, true
			}
			return 0, false
		}
		if ev.By != 0 && changed[i] {
			break
		}
	}
	return 0, false
}

func sameRecordContent(a, b bookEvent) bool {
	return sameCommitOrEmpty(a.Commit, b.Commit) &&
		(a.Event == EventSubmitted || sameCommitOrEmpty(a.Base, b.Base)) &&
		normalizedText(a.Branch) == normalizedText(b.Branch) &&
		a.Assignee == b.Assignee &&
		normalizedText(a.Note) == normalizedText(b.Note)
}

func sameCommitOrEmpty(a, b string) bool {
	a, b = normalizedText(a), normalizedText(b)
	if a == "" && b == "" {
		return true
	}
	return SameCommit(a, b)
}

func normalizedText(s string) string {
	if !hasText(s) {
		return ""
	}
	return s
}
