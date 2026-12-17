package ledger

import "time"

func diff(before, after book, changed map[ItemID]cause, affected []ItemID) []Change {
	panic("ledger: diff is not implemented")
}

func blockedSpans(changes []Change, met bool, since time.Time) []Span {
	panic("ledger: blockedSpans is not implemented")
}

func duration(prev, this bookEvent) (name string, d time.Duration, ok bool) {
	panic("ledger: duration is not implemented")
}

func median(ds []time.Duration) time.Duration {
	panic("ledger: median is not implemented")
}
