package recipients

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

// payload holds the decoded Data of a change. Fields unused by the change are nil.
type payload struct {
	Dependency *ledger.DependencyData
	Comment    *external.IssueCommentData
	Earlier    *commentSummary
	Failed     *external.TargetCIFailedData
	Recovered  *external.TargetCIRecoveredData
}

type commentSummary struct {
	Count  int
	Latest time.Time
}

// FromLedger returns the notifications produced by a ledger change. A change
// can produce more than one result: landing a unit without a parent produces
// unit-landed and then unit-ended, in that order. It returns an empty slice
// when the change produces no notification. It panics when Data of a change
// that carries data cannot be decoded, is null or misses a required field, or
// when a required fact is missing: Item for event, dependency-met,
// dependency-unmet, children-ended, wait-started or pending-resolved with a
// non-zero Pending.Item, Wait for wait-started, Pending for pending-resolved,
// or Cause for a dependency change with CausedByEvent.
func FromLedger(c ledger.Change, f Facts) []Result {
	switch c.Kind {
	case ledger.ChangeEvent:
		return fromEventChange(c, f)
	case ledger.ChangeDependencyMet:
		return fromDependencyChange(c, f, EventDependencyMet)
	case ledger.ChangeDependencyUnmet:
		return fromDependencyChange(c, f, EventDependencyUnmet)
	case ledger.ChangeChildrenEnded:
		if f.Item == nil {
			panic("recipients: children-ended requires Facts.Item")
		}
		return addResult(make([]Result, 0, 1), EventTaskUnitsEnded, []session.SessionID{f.Item.Owner}, 0, false, payload{}, f)
	case ledger.ChangePendingResolved:
		return fromPendingResolved(c, f)
	case ledger.ChangeWaitStarted:
		return fromWaitStartedChange(c, f)
	default:
		return make([]Result, 0)
	}
}

// FromExternal returns the notifications produced by an external change. It
// returns an empty slice when the change produces no notification. It panics
// when Data of a change that carries data cannot be decoded or is null.
func FromExternal(c external.Change, f Facts) []Result {
	out := make([]Result, 0, 1)
	switch c.Kind {
	case external.ChangeIssueComment:
		data := decodeData[external.IssueCommentData](c.Data, "issue-comment")
		if f.Item == nil {
			return out
		}
		return addResult(out, EventIssueComment, []session.SessionID{f.Item.Owner}, 0, false, payload{Comment: data}, f)
	case external.ChangeTargetCIFailed:
		data := decodeData[external.TargetCIFailedData](c.Data, "target-ci-failed")
		return addResult(out, EventTargetCIFailed, f.Owners, 0, false, payload{Failed: data}, f)
	case external.ChangeTargetCIRecovered:
		data := decodeData[external.TargetCIRecoveredData](c.Data, "target-ci-recovered")
		return addResult(out, EventTargetCIRecovered, f.Owners, 0, false, payload{Recovered: data}, f)
	default:
		return out
	}
}

// FromIssueCommentsBefore returns the summary notification for item after it
// gained an issue with earlier comments. It uses the same recipients and body
// rules as issue-comment. It returns an empty slice when count is not positive
// or the item is missing.
func FromIssueCommentsBefore(f Facts, count int, latest time.Time) []Result {
	out := make([]Result, 0, 1)
	if f.Item == nil || count <= 0 {
		return out
	}
	return addResult(out, EventIssueCommentsBefore, []session.SessionID{f.Item.Owner}, 0, false,
		payload{Earlier: &commentSummary{Count: count, Latest: latest}}, f)
}

func fromEventChange(c ledger.Change, f Facts) []Result {
	data := decodeData[ledger.EventData](c.Data, "event")
	if data.Event == "" {
		panic("recipients: event data requires an event name")
	}
	out := make([]Result, 0, 2)
	if f.Item == nil {
		panic("recipients: event change requires Facts.Item")
	}
	if f.Event == nil || f.Item.Kind != ledger.KindUnit {
		return out
	}
	switch data.Event {
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
	default:
		return out
	}
	if (data.Backfilled || f.Event.Backfilled) && !f.Latest {
		return out
	}
	if data.Event == ledger.EventLanded {
		out = addResult(out, EventUnitLanded, []session.SessionID{f.Item.Assignee}, c.By, true, payload{}, f)
	}
	if f.Item.Parent == 0 {
		out = addResult(out, EventUnitEnded, []session.SessionID{f.Item.Owner}, c.By, true, payload{}, f)
	}
	return out
}

func fromDependencyChange(c ledger.Change, f Facts, event string) []Result {
	data := decodeData[ledger.DependencyData](c.Data, "dependency")
	if data.Step == "" {
		panic("recipients: dependency data requires a step")
	}
	out := make([]Result, 0, 1)
	if f.Item == nil {
		panic("recipients: dependency change requires Facts.Item")
	}
	requireDependencyCause(*data, f)
	recipient := f.Item.Owner
	if f.Item.Dispatched {
		recipient = f.Item.Assignee
	}
	return addResult(out, event, []session.SessionID{recipient}, c.By, false, payload{Dependency: data}, f)
}

func requireDependencyCause(data ledger.DependencyData, f Facts) {
	if data.CausedByEvent != "" && f.Cause == nil {
		panic("recipients: dependency change with CausedByEvent requires Facts.Cause")
	}
}

func fromPendingResolved(c ledger.Change, f Facts) []Result {
	out := make([]Result, 0, 1)
	if f.Pending == nil {
		panic("recipients: pending-resolved requires Facts.Pending")
	}
	var recipients []session.SessionID
	if f.Pending.Item != 0 {
		if f.Item == nil {
			panic("recipients: pending-resolved with an item pending requires Facts.Item")
		}
		recipients = []session.SessionID{f.Item.Owner, f.Item.Assignee}
	} else {
		recipients = []session.SessionID{f.Pending.RaisedBy}
	}
	return addResult(out, EventPendingResolved, recipients, c.By, true, payload{}, f)
}

func fromWaitStartedChange(c ledger.Change, f Facts) []Result {
	data := decodeData[ledger.WaitStartedData](c.Data, "wait-started")
	if data.Kind != ledger.WaitLoad {
		return make([]Result, 0)
	}
	if f.Item == nil {
		panic("recipients: wait-started requires Facts.Item")
	}
	if f.Wait == nil {
		panic("recipients: wait-started requires Facts.Wait")
	}
	return addResult(make([]Result, 0, 1), EventWaitLoadStarted, []session.SessionID{f.Item.Owner}, c.By, true, payload{}, f)
}

func addResult(out []Result, event string, recipients []session.SessionID, by session.SessionID, removeBy bool, p payload, f Facts) []Result {
	list := prepareRecipients(recipients, by, removeBy)
	if len(list) == 0 {
		return out
	}
	return append(out, Result{Event: event, Recipients: list, Text: text(event, p, f)})
}

func prepareRecipients(ids []session.SessionID, by session.SessionID, removeBy bool) []session.SessionID {
	seen := make(map[session.SessionID]struct{}, len(ids))
	out := make([]session.SessionID, 0, len(ids))
	for _, id := range ids {
		if id == 0 || (removeBy && by != 0 && id == by) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func decodeData[T any](raw json.RawMessage, what string) *T {
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		panic(fmt.Sprintf("recipients: decode %s data: %v", what, err))
	}
	if value == nil {
		panic(fmt.Sprintf("recipients: decode %s data: null", what))
	}
	return value
}
