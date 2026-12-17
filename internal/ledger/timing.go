package ledger

import "time"

type eventDuration struct {
	Name  string
	Value time.Duration
	At    time.Time
}

func durationsOf(events []bookEvent) []eventDuration {
	var out []eventDuration
	for i, e := range events {
		if e.Deleted || e.Backfilled {
			continue
		}
		scope, changed := statusChangesAmongEventsUpTo(events[:i+1], e.ID)
		if len(changed) == 0 || !changed[len(changed)-1] {
			continue
		}
		prev := -1
		for j := len(scope) - 2; j >= 0; j-- {
			if changed[j] {
				prev = j
				break
			}
		}
		if prev < 0 {
			continue
		}
		name, value, ok := duration(scope[prev], e)
		if !ok {
			continue
		}
		out = append(out, eventDuration{Name: name, Value: value, At: e.At})
	}
	return out
}

// statusChangesAmongEventsUpTo derives status changes over the undeleted
// events with ID at most id in book order; the event with that ID is the last
// in the scope.
func statusChangesAmongEventsUpTo(events []bookEvent, id EventID) ([]bookEvent, []bool) {
	scope := make([]bookEvent, 0, len(events))
	for _, e := range events {
		if !e.Deleted && e.ID <= id {
			scope = append(scope, e)
		}
	}
	return scope, statusEvents(scope)
}
