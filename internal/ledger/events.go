package ledger

import "strings"

// Label returns the Chinese display name of the event. An unknown event is
// returned unchanged.
func (e Event) Label() string {
	switch e {
	case EventCreated:
		return "已建立"
	case EventDispatched:
		return "已派发"
	case EventReplanned:
		return "计划变更"
	case EventStarted:
		return "进行中"
	case EventSubmitted:
		return "已送审"
	case EventReturned:
		return "已退回"
	case EventApproved:
		return "已批准"
	case EventBoarded:
		return "已上车"
	case EventUnboarded:
		return "已下车"
	case EventLanded:
		return "已落地"
	case EventCompleted:
		return "已完成"
	case EventWithdrawn:
		return "已撤回"
	case EventReopened:
		return "已重新开始"
	default:
		return string(e)
	}
}

// AppliesTo reports whether the event can be recorded on an item of kind k.
// Unknown events and kinds return false.
func (e Event) AppliesTo(k Kind) bool {
	switch k {
	case KindTask, KindUnit, KindWorkItem:
	default:
		return false
	}
	switch e {
	case EventCreated, EventCompleted, EventWithdrawn, EventReopened:
		return true
	case EventDispatched, EventReplanned, EventSubmitted, EventReturned,
		EventApproved, EventBoarded, EventUnboarded, EventLanded:
		return k == KindUnit
	case EventStarted:
		return k == KindUnit || k == KindWorkItem
	default:
		return false
	}
}

// Label returns the Chinese display name of the kind. An unknown kind is
// returned unchanged.
func (k Kind) Label() string {
	switch k {
	case KindTask:
		return "任务"
	case KindUnit:
		return "单元"
	case KindWorkItem:
		return "工作项"
	default:
		return string(k)
	}
}

// SameCommit reports whether a and b name the same commit, allowing one to be
// an abbreviation of the other. It returns false when either is empty.
func SameCommit(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
