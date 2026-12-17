package recipients_test

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

const (
	randomLookupSeed       = int64(20261217)
	randomLookupIterations = 2000
	randomOutcomeMinimum   = 20
)

var randomLedgerEvents = []ledger.Event{
	ledger.EventCreated,
	ledger.EventDispatched,
	ledger.EventReplanned,
	ledger.EventStarted,
	ledger.EventSubmitted,
	ledger.EventReturned,
	ledger.EventApproved,
	ledger.EventBoarded,
	ledger.EventUnboarded,
	ledger.EventLanded,
	ledger.EventCompleted,
	ledger.EventWithdrawn,
	ledger.EventReopened,
}

var randomNonTerminalEvents = []ledger.Event{
	ledger.EventCreated,
	ledger.EventDispatched,
	ledger.EventReplanned,
	ledger.EventStarted,
	ledger.EventSubmitted,
	ledger.EventReturned,
	ledger.EventApproved,
	ledger.EventBoarded,
	ledger.EventUnboarded,
	ledger.EventReopened,
}

type randomCase struct {
	LedgerChange   *ledger.Change
	ExternalChange *external.Change
	Facts          recipients.Facts
}

func randomSessionID(rng *rand.Rand) session.SessionID {
	return session.SessionID(rng.Intn(5))
}

func randomRoleSessionID(rng *rand.Rand) session.SessionID {
	if rng.Intn(10) == 0 {
		return 0
	}
	return session.SessionID(1 + rng.Intn(4))
}

func randomOwners(rng *rand.Rand) []session.SessionID {
	owners := make([]session.SessionID, rng.Intn(6))
	for i := range owners {
		owners[i] = randomSessionID(rng)
	}
	return owners
}

func randomItem(rng *rand.Rand) *ledger.Item {
	kinds := []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem, ledger.Kind("future-kind")}
	return &ledger.Item{
		ID:         ledger.ItemID(1 + rng.Intn(20)),
		Parent:     ledger.ItemID(rng.Intn(4)),
		Project:    external.ProjectID(1),
		Kind:       kinds[rng.Intn(len(kinds))],
		Title:      "random item",
		Issue:      rng.Intn(50) + 1,
		Owner:      randomRoleSessionID(rng),
		Assignee:   randomRoleSessionID(rng),
		Status:     randomLedgerEvents[rng.Intn(len(randomLedgerEvents))],
		Dispatched: rng.Intn(2) == 0,
		Ended:      rng.Intn(2) == 0,
	}
}

func randomProject(rng *rand.Rand) external.Project {
	return external.Project{
		ID:     external.ProjectID(1 + rng.Intn(3)),
		Name:   "example/app",
		Target: []string{"main", "develop"}[rng.Intn(2)],
	}
}

func randomPending(rng *rand.Rand, item *ledger.Item) ledger.Pending {
	var itemID ledger.ItemID
	switch rng.Intn(3) {
	case 0:
		itemID = 0
	case 1:
		if item != nil {
			itemID = item.ID
		}
	default:
		itemID = ledger.ItemID(100 + rng.Intn(10))
	}
	return ledger.Pending{
		ID:         ledger.PendingID(1 + rng.Intn(10)),
		Project:    external.ProjectID(1),
		Item:       itemID,
		Kind:       ledger.PendingDecision,
		Question:   "question",
		RaisedBy:   randomRoleSessionID(rng),
		Resolution: "resolution",
		ResolvedBy: randomRoleSessionID(rng),
	}
}

func randomEventRecord(rng *rand.Rand) ledger.EventRecord {
	return ledger.EventRecord{
		ID:         ledger.EventID(1 + rng.Intn(20)),
		Item:       ledger.ItemID(1 + rng.Intn(20)),
		By:         randomSessionID(rng),
		Event:      randomLedgerEvents[rng.Intn(len(randomLedgerEvents))],
		Commit:     fmt.Sprintf("a1b2c3d%x", rng.Intn(16)),
		Note:       "note",
		Backfilled: rng.Intn(2) == 0,
	}
}

func randomFacts(rng *rand.Rand) recipients.Facts {
	facts := recipients.Facts{
		Latest:       rng.Intn(2) == 0,
		CauseProject: randomProject(rng),
		Summary:      "6 units, 5 landed, 1 withdrawn",
		Owners:       randomOwners(rng),
		Project:      randomProject(rng),
	}
	if rng.Intn(5) != 0 {
		facts.Item = randomItem(rng)
	}
	if rng.Intn(5) != 0 {
		event := randomEventRecord(rng)
		facts.Event = &event
	}
	if rng.Intn(5) != 0 {
		facts.Cause = randomItem(rng)
	}
	if rng.Intn(5) != 0 {
		pending := randomPending(rng, facts.Item)
		facts.Pending = &pending
	}
	if rng.Intn(5) != 0 {
		facts.Unit = randomItem(rng)
	}
	return facts
}

func randomEvent(rng *rand.Rand) ledger.Event {
	switch n := rng.Intn(34); {
	case n < 12:
		return ledger.EventLanded
	case n < 18:
		return ledger.EventCompleted
	case n < 24:
		return ledger.EventWithdrawn
	default:
		return randomNonTerminalEvents[n-24]
	}
}

func randomRegistrar(rng *rand.Rand, item *ledger.Item) session.SessionID {
	if item == nil {
		return randomSessionID(rng)
	}
	switch n := rng.Intn(20); {
	case n < 5:
		return 0
	case n < 11:
		return item.Owner
	case n < 17:
		return item.Assignee
	default:
		return randomSessionID(rng)
	}
}

func randomLedgerKind(rng *rand.Rand) string {
	switch n := rng.Intn(24); {
	case n < 12:
		return ledger.ChangeEvent
	case n < 14:
		return ledger.ChangeDependencyMet
	case n < 16:
		return ledger.ChangeDependencyUnmet
	case n < 18:
		return ledger.ChangeChildrenEnded
	case n < 20:
		return ledger.ChangePendingResolved
	case n == 20:
		return ledger.ChangeEventDeleted
	case n == 21:
		return ledger.ChangePendingRaised
	case n == 22:
		return ledger.ChangeItemUpdated
	default:
		return "future-ledger-change"
	}
}

func randomExternalKind(rng *rand.Rand) string {
	switch n := rng.Intn(24); {
	case n < 9:
		return external.ChangeIssueComment
	case n < 15:
		return external.ChangeTargetCIFailed
	case n < 21:
		return external.ChangeTargetCIRecovered
	case n == 21:
		return external.ChangeTargetMoved
	case n == 22:
		return external.ChangeTargetCIFinished
	default:
		return "future-external-change"
	}
}

func generateLedgerCase(rng *rand.Rand, kind string) randomCase {
	facts := randomFacts(rng)
	change := ledger.Change{
		Seq:     int64(rng.Intn(1000)),
		Project: external.ProjectID(1),
		Kind:    kind,
	}
	switch kind {
	case ledger.ChangeEvent:
		if facts.Item == nil {
			facts.Item = randomItem(rng)
		}
		item := facts.Item
		if rng.Intn(20) < 17 {
			item.Kind = ledger.KindUnit
		} else {
			otherKinds := []ledger.Kind{ledger.KindTask, ledger.KindWorkItem, ledger.Kind("future-kind")}
			item.Kind = otherKinds[rng.Intn(len(otherKinds))]
		}
		if rng.Intn(5) < 3 {
			item.Parent = 0
		} else {
			item.Parent = ledger.ItemID(1 + rng.Intn(3))
		}
		event := randomEvent(rng)
		backfilled := rng.Intn(10) < 4
		change.Data = mustJSON(ledger.EventData{Event: event, Backfilled: backfilled})
		if rng.Intn(10) == 0 {
			facts.Event = nil
		} else {
			if facts.Event == nil {
				facts.Event = &ledger.EventRecord{}
			}
			facts.Event.Event = event
			facts.Event.Backfilled = backfilled
		}
		change.By = randomRegistrar(rng, item)
	case ledger.ChangeEventDeleted:
		change.Data = mustJSON(ledger.EventDeletedData{Event: randomLedgerEvents[rng.Intn(len(randomLedgerEvents))]})
		change.By = randomSessionID(rng)
	case ledger.ChangeDependencyMet, ledger.ChangeDependencyUnmet:
		if facts.Item == nil {
			facts.Item = randomItem(rng)
		}
		data := ledger.DependencyData{
			Step:         []ledger.Step{ledger.StepStart, ledger.StepBoard}[rng.Intn(2)],
			CausedByItem: ledger.ItemID(1 + rng.Intn(20)),
			Deleted:      rng.Intn(2) == 0,
		}
		if rng.Intn(4) != 0 {
			data.CausedByEvent = randomLedgerEvents[rng.Intn(len(randomLedgerEvents))]
			if facts.Cause == nil {
				facts.Cause = randomItem(rng)
			}
		}
		change.Data = mustJSON(data)
		change.By = randomSessionID(rng)
	case ledger.ChangeChildrenEnded:
		if facts.Item == nil {
			facts.Item = randomItem(rng)
		}
		change.By = randomSessionID(rng)
	case ledger.ChangePendingResolved:
		if facts.Pending == nil {
			pending := randomPending(rng, facts.Item)
			facts.Pending = &pending
		}
		if rng.Intn(4) == 0 {
			facts.Pending.Item = 0
		} else {
			if facts.Item == nil {
				facts.Item = randomItem(rng)
			}
			facts.Pending.Item = facts.Item.ID
		}
		change.By = randomRegistrar(rng, facts.Item)
	case ledger.ChangePendingRaised:
		if facts.Pending == nil {
			pending := randomPending(rng, facts.Item)
			facts.Pending = &pending
		}
		if facts.Item != nil {
			facts.Pending.Item = facts.Item.ID
		}
		change.By = randomSessionID(rng)
	case ledger.ChangeItemUpdated:
		change.Data = mustJSON(ledger.ItemUpdatedData{Fields: []string{"title"}})
		change.By = randomSessionID(rng)
	case "future-ledger-change":
		change.Data = mustJSON(map[string]any{"future": true})
		change.By = randomSessionID(rng)
	}
	if facts.Item != nil {
		change.Item = facts.Item.ID
	}
	return randomCase{LedgerChange: &change, Facts: facts}
}

func generateExternalCase(rng *rand.Rand, kind string) randomCase {
	facts := randomFacts(rng)
	change := external.Change{
		Seq:       int64(rng.Intn(1000)),
		ProjectID: external.ProjectID(1),
		Kind:      kind,
	}
	switch kind {
	case external.ChangeIssueComment:
		issue := 1 + rng.Intn(50)
		if facts.Item != nil {
			issue = facts.Item.Issue
		}
		change.Data = mustJSON(external.IssueCommentData{
			Issue:     issue,
			CommentID: int64(rng.Intn(1000)),
			Author:    "user",
			Body:      "comment body",
			URL:       "https://example.test/comment",
		})
	case external.ChangeTargetMoved:
		change.Data = mustJSON(external.TargetMovedData{
			From:   "old",
			To:     "new",
			Forced: rng.Intn(2) == 0,
		})
	case external.ChangeTargetCIFinished:
		change.Data = mustJSON(external.TargetCIFinishedData{Commit: "a1b2c3d4", Attempt: 1})
	case external.ChangeTargetCIFailed:
		change.Data = mustJSON(external.TargetCIFailedData{
			Commit: "a1b2c3d4",
			Failed: []string{"test"},
			URL:    "https://example.test/run",
		})
	case external.ChangeTargetCIRecovered:
		change.Data = mustJSON(external.TargetCIRecoveredData{Commit: "a1b2c3d4"})
	case "future-external-change":
		change.Data = mustJSON(map[string]any{"future": true})
	}
	return randomCase{ExternalChange: &change, Facts: facts}
}

func generateRandomCase(rng *rand.Rand) randomCase {
	if rng.Intn(5) < 4 {
		return generateLedgerCase(rng, randomLedgerKind(rng))
	}
	return generateExternalCase(rng, randomExternalKind(rng))
}

func generatedRandomCases() []randomCase {
	rng := rand.New(rand.NewSource(randomLookupSeed))
	cases := make([]randomCase, randomLookupIterations)
	for i := range cases {
		cases[i] = generateRandomCase(rng)
	}
	return cases
}

func modelUnitEvent(tc randomCase, events ...ledger.Event) (ledger.EventData, bool) {
	if tc.Facts.Item == nil || tc.Facts.Item.Kind != ledger.KindUnit || tc.Facts.Event == nil {
		return ledger.EventData{}, false
	}
	var data ledger.EventData
	if err := json.Unmarshal(tc.LedgerChange.Data, &data); err != nil {
		panic(err)
	}
	for _, event := range events {
		if data.Event == event {
			return data, true
		}
	}
	return ledger.EventData{}, false
}

func modelBackfillAllowed(data ledger.EventData, f recipients.Facts) bool {
	return (!data.Backfilled && !f.Event.Backfilled) || f.Latest
}

type recipientTableRow struct {
	event           string
	ledgerKind      string
	externalKind    string
	condition       func(randomCase) bool
	recipients      func(randomCase) []session.SessionID
	removeRegistrar bool
}

var recipientTable = []recipientTableRow{
	{
		event:      recipients.EventDependencyMet,
		ledgerKind: ledger.ChangeDependencyMet,
		condition: func(tc randomCase) bool {
			return tc.Facts.Item != nil
		},
		recipients: func(tc randomCase) []session.SessionID {
			if tc.Facts.Item.Dispatched {
				return []session.SessionID{tc.Facts.Item.Assignee}
			}
			return []session.SessionID{tc.Facts.Item.Owner}
		},
	},
	{
		event:      recipients.EventDependencyUnmet,
		ledgerKind: ledger.ChangeDependencyUnmet,
		condition: func(tc randomCase) bool {
			return tc.Facts.Item != nil
		},
		recipients: func(tc randomCase) []session.SessionID {
			if tc.Facts.Item.Dispatched {
				return []session.SessionID{tc.Facts.Item.Assignee}
			}
			return []session.SessionID{tc.Facts.Item.Owner}
		},
	},
	{
		event:      recipients.EventUnitLanded,
		ledgerKind: ledger.ChangeEvent,
		condition: func(tc randomCase) bool {
			data, ok := modelUnitEvent(tc, ledger.EventLanded)
			return ok && modelBackfillAllowed(data, tc.Facts)
		},
		recipients: func(tc randomCase) []session.SessionID {
			return []session.SessionID{tc.Facts.Item.Assignee}
		},
		removeRegistrar: true,
	},
	{
		event:      recipients.EventTaskUnitsEnded,
		ledgerKind: ledger.ChangeChildrenEnded,
		condition: func(tc randomCase) bool {
			return tc.Facts.Item != nil
		},
		recipients: func(tc randomCase) []session.SessionID {
			return []session.SessionID{tc.Facts.Item.Owner}
		},
	},
	{
		event:      recipients.EventUnitEnded,
		ledgerKind: ledger.ChangeEvent,
		condition: func(tc randomCase) bool {
			if tc.Facts.Item == nil || tc.Facts.Item.Parent != 0 {
				return false
			}
			data, ok := modelUnitEvent(tc, ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn)
			return ok && modelBackfillAllowed(data, tc.Facts)
		},
		recipients: func(tc randomCase) []session.SessionID {
			return []session.SessionID{tc.Facts.Item.Owner}
		},
		removeRegistrar: true,
	},
	{
		event:        recipients.EventIssueComment,
		externalKind: external.ChangeIssueComment,
		condition: func(tc randomCase) bool {
			return tc.Facts.Item != nil
		},
		recipients: func(tc randomCase) []session.SessionID {
			return []session.SessionID{tc.Facts.Item.Owner}
		},
	},
	{
		event:      recipients.EventPendingResolved,
		ledgerKind: ledger.ChangePendingResolved,
		condition: func(tc randomCase) bool {
			if tc.Facts.Pending == nil {
				return false
			}
			return tc.Facts.Pending.Item == 0 || tc.Facts.Item != nil
		},
		recipients: func(tc randomCase) []session.SessionID {
			if tc.Facts.Pending.Item != 0 {
				return []session.SessionID{tc.Facts.Item.Owner, tc.Facts.Item.Assignee}
			}
			return []session.SessionID{tc.Facts.Pending.RaisedBy}
		},
		removeRegistrar: true,
	},
	{
		event:        recipients.EventTargetCIFailed,
		externalKind: external.ChangeTargetCIFailed,
		condition: func(randomCase) bool {
			return true
		},
		recipients: func(tc randomCase) []session.SessionID {
			return tc.Facts.Owners
		},
	},
	{
		event:        recipients.EventTargetCIRecovered,
		externalKind: external.ChangeTargetCIRecovered,
		condition: func(randomCase) bool {
			return true
		},
		recipients: func(tc randomCase) []session.SessionID {
			return tc.Facts.Owners
		},
	},
	{
		event: recipients.EventAnomaly,
		condition: func(randomCase) bool {
			return true
		},
		recipients: func(randomCase) []session.SessionID {
			return nil
		},
	},
}

func (row recipientTableRow) matches(tc randomCase) bool {
	switch {
	case tc.LedgerChange != nil:
		if row.ledgerKind == "" || tc.LedgerChange.Kind != row.ledgerKind {
			return false
		}
	case tc.ExternalChange != nil:
		if row.externalKind == "" || tc.ExternalChange.Kind != row.externalKind {
			return false
		}
	default:
		return false
	}
	return row.condition(tc)
}

func modelRegistrar(tc randomCase) session.SessionID {
	if tc.LedgerChange != nil {
		return tc.LedgerChange.By
	}
	return 0
}

func modelRandomCase(tc randomCase) []recipients.Result {
	out := make([]recipients.Result, 0, 2)
	for _, row := range recipientTable {
		if !row.matches(tc) {
			continue
		}
		members := make(map[session.SessionID]struct{})
		for _, id := range row.recipients(tc) {
			if id != 0 {
				members[id] = struct{}{}
			}
		}
		if row.removeRegistrar {
			if by := modelRegistrar(tc); by != 0 {
				delete(members, by)
			}
		}
		if len(members) == 0 {
			continue
		}
		list := make([]session.SessionID, 0, len(members))
		for id := range members {
			list = append(list, id)
		}
		slices.Sort(list)
		out = append(out, recipients.Result{Event: row.event, Recipients: list})
	}
	return out
}

func checkResults(want, got []recipients.Result) error {
	if len(want) != len(got) {
		return fmt.Errorf("got %d results %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].Event != want[i].Event {
			return fmt.Errorf("result %d event = %q, want %q", i, got[i].Event, want[i].Event)
		}
		if !slices.Equal(got[i].Recipients, want[i].Recipients) {
			return fmt.Errorf("result %d (%s) recipients = %v, want %v", i, got[i].Event, got[i].Recipients, want[i].Recipients)
		}
	}
	return nil
}

func checkResultInvariants(got []recipients.Result) error {
	if got == nil {
		return fmt.Errorf("got nil result slice, want non-nil empty slice")
	}
	for i, result := range got {
		if result.Event == "" {
			return fmt.Errorf("result %d has empty event", i)
		}
		if len(result.Recipients) == 0 {
			return fmt.Errorf("result %d (%s) has empty recipients", i, result.Event)
		}
		for j, id := range result.Recipients {
			if id == 0 {
				return fmt.Errorf("result %d (%s) has empty recipient at %d", i, result.Event, j)
			}
			if j > 0 {
				prev := result.Recipients[j-1]
				if id == prev {
					return fmt.Errorf("result %d (%s) has duplicate recipient %d", i, result.Event, id)
				}
				if id < prev {
					return fmt.Errorf("result %d (%s) recipients not ascending: %v", i, result.Event, result.Recipients)
				}
			}
		}
	}
	return nil
}

func describeRandomCase(tc randomCase) string {
	payload := struct {
		LedgerChange   *ledger.Change   `json:"ledger_change,omitempty"`
		ExternalChange *external.Change `json:"external_change,omitempty"`
		Facts          recipients.Facts `json:"facts"`
	}{
		LedgerChange:   tc.LedgerChange,
		ExternalChange: tc.ExternalChange,
		Facts:          tc.Facts,
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Sprintf("%#v", tc)
	}
	return string(encoded)
}

func randomUnitTerminalEvent(tc randomCase) (ledger.EventData, bool) {
	if tc.LedgerChange == nil || tc.LedgerChange.Kind != ledger.ChangeEvent ||
		tc.Facts.Item == nil || tc.Facts.Item.Kind != ledger.KindUnit || tc.Facts.Event == nil {
		return ledger.EventData{}, false
	}
	var data ledger.EventData
	if err := json.Unmarshal(tc.LedgerChange.Data, &data); err != nil {
		return ledger.EventData{}, false
	}
	switch data.Event {
	case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
		return data, true
	default:
		return ledger.EventData{}, false
	}
}

type randomOutcomeCounts struct {
	Events                         map[string]int
	LandedUnitTwoResults           int
	UnitLandedSuppressedByAssignee int
	UnitEndedSuppressedByOwner     int
	BackfilledTerminalSuppressed   int
	TerminalUnitWithParent         int
}

// TestRandomRecipientLookup checks lookup results against a table model over seeded random changes and facts, checks recipient invariants, and requires each important outcome to occur often enough (REQ-notice-002, REQ-notice-003, REQ-notice-004, REQ-notice-006, REQ-notice-007, REQ-notice-009, REQ-notice-010, REQ-notice-012, REQ-notice-013, REQ-notice-015, REQ-notice-016, REQ-notice-018, REQ-notice-019).
func TestRandomRecipientLookup(t *testing.T) {
	t.Parallel()
	cases := generatedRandomCases()
	counts := randomOutcomeCounts{Events: make(map[string]int)}
	for i, tc := range cases {
		var got []recipients.Result
		if tc.LedgerChange != nil {
			got = recipients.FromLedger(*tc.LedgerChange, tc.Facts)
		} else {
			got = recipients.FromExternal(*tc.ExternalChange, tc.Facts)
		}
		want := modelRandomCase(tc)
		if err := checkResults(want, got); err != nil {
			t.Fatalf("seed=%d iteration=%d\ncase=%s\nerror=%v", randomLookupSeed, i, describeRandomCase(tc), err)
		}
		if err := checkResultInvariants(got); err != nil {
			t.Fatalf("seed=%d iteration=%d\ncase=%s\nerror=%v", randomLookupSeed, i, describeRandomCase(tc), err)
		}
		for _, result := range got {
			counts.Events[result.Event]++
		}
		if len(got) == 2 && got[0].Event == recipients.EventUnitLanded && got[1].Event == recipients.EventUnitEnded {
			counts.LandedUnitTwoResults++
		}
		if data, ok := randomUnitTerminalEvent(tc); ok {
			if modelBackfillAllowed(data, tc.Facts) {
				if data.Event == ledger.EventLanded && tc.Facts.Item.Assignee != 0 && tc.LedgerChange.By == tc.Facts.Item.Assignee {
					counts.UnitLandedSuppressedByAssignee++
				}
				if tc.Facts.Item.Parent == 0 && tc.Facts.Item.Owner != 0 && tc.LedgerChange.By == tc.Facts.Item.Owner {
					counts.UnitEndedSuppressedByOwner++
				}
				if tc.Facts.Item.Parent != 0 {
					counts.TerminalUnitWithParent++
				}
			}
			if (data.Backfilled || tc.Facts.Event.Backfilled) && !tc.Facts.Latest {
				lifted := tc
				lifted.Facts.Latest = true
				if len(modelRandomCase(tc)) == 0 && len(modelRandomCase(lifted)) > 0 {
					counts.BackfilledTerminalSuppressed++
				}
			}
		}
	}

	for _, event := range []string{
		recipients.EventDependencyMet,
		recipients.EventDependencyUnmet,
		recipients.EventUnitLanded,
		recipients.EventTaskUnitsEnded,
		recipients.EventUnitEnded,
		recipients.EventIssueComment,
		recipients.EventPendingResolved,
		recipients.EventTargetCIFailed,
		recipients.EventTargetCIRecovered,
	} {
		if counts.Events[event] < randomOutcomeMinimum {
			t.Errorf("seed=%d generated %d %q results, want at least %d", randomLookupSeed, counts.Events[event], event, randomOutcomeMinimum)
		}
	}
	for _, check := range []struct {
		name  string
		count int
	}{
		{name: "landed unit yielding two results", count: counts.LandedUnitTwoResults},
		{name: "unit-landed suppressed because registrar is assignee", count: counts.UnitLandedSuppressedByAssignee},
		{name: "unit-ended suppressed because registrar is owner", count: counts.UnitEndedSuppressedByOwner},
		{name: "backfilled terminal event suppressed because Latest is false", count: counts.BackfilledTerminalSuppressed},
		{name: "terminal event of a unit with a parent", count: counts.TerminalUnitWithParent},
	} {
		if check.count < randomOutcomeMinimum {
			t.Errorf("seed=%d generated %d cases of %s, want at least %d", randomLookupSeed, check.count, check.name, randomOutcomeMinimum)
		}
	}
	t.Logf("random counts: events=%v landed-two=%d unit-landed-suppressed-by-assignee=%d unit-ended-suppressed-by-owner=%d backfilled-terminal-suppressed=%d terminal-unit-with-parent=%d",
		counts.Events, counts.LandedUnitTwoResults, counts.UnitLandedSuppressedByAssignee, counts.UnitEndedSuppressedByOwner,
		counts.BackfilledTerminalSuppressed, counts.TerminalUnitWithParent)
}

func cloneResults(in []recipients.Result) []recipients.Result {
	out := make([]recipients.Result, len(in))
	for i, result := range in {
		out[i] = result
		out[i].Recipients = slices.Clone(result.Recipients)
	}
	return out
}

type caseCorruptor func(randomCase, []recipients.Result) ([]recipients.Result, bool)

func lookupRandomCase(tc randomCase) []recipients.Result {
	if tc.LedgerChange != nil {
		return recipients.FromLedger(*tc.LedgerChange, tc.Facts)
	}
	return recipients.FromExternal(*tc.ExternalChange, tc.Facts)
}

func checkCorruptedControl(t *testing.T, cases []randomCase, corrupt caseCorruptor) {
	t.Helper()
	corruptedCount := 0
	failureCount := 0
	for _, tc := range cases {
		got := lookupRandomCase(tc)
		want := modelRandomCase(tc)
		corrupted, changed := corrupt(tc, got)
		if !changed {
			continue
		}
		corruptedCount++
		if err := checkResults(want, corrupted); err != nil {
			failureCount++
		}
	}
	if corruptedCount == 0 {
		t.Fatal("corruption applied to no generated case")
	}
	if failureCount == 0 {
		t.Fatalf("corruption applied to %d generated cases but checkResults reported no failure", corruptedCount)
	}
	if failureCount != corruptedCount {
		t.Fatalf("checkResults reported %d failures for %d corrupted generated cases", failureCount, corruptedCount)
	}
}

func corruptRestoreRegistrar(tc randomCase, got []recipients.Result) ([]recipients.Result, bool) {
	if tc.LedgerChange == nil || tc.LedgerChange.By == 0 {
		return got, false
	}
	change := *tc.LedgerChange
	change.By = 0
	corrupted := recipients.FromLedger(change, tc.Facts)
	if checkResults(got, corrupted) == nil {
		return got, false
	}
	return corrupted, true
}

func corruptOtherRole(tc randomCase, got []recipients.Result) ([]recipients.Result, bool) {
	out := cloneResults(got)
	changed := false
	for i := range out {
		for _, candidate := range otherRoleCandidates(tc, out[i].Event) {
			if candidate == 0 || slices.Contains(out[i].Recipients, candidate) {
				continue
			}
			out[i].Recipients = []session.SessionID{candidate}
			changed = true
			break
		}
	}
	return out, changed
}

func otherRoleCandidates(tc randomCase, event string) []session.SessionID {
	f := tc.Facts
	var ids []session.SessionID
	add := func(id session.SessionID) {
		if id != 0 {
			ids = append(ids, id)
		}
	}
	switch event {
	case recipients.EventUnitLanded:
		if f.Item != nil {
			add(f.Item.Owner)
		}
	case recipients.EventUnitEnded:
		if f.Item != nil {
			add(f.Item.Assignee)
		}
	case recipients.EventDependencyMet, recipients.EventDependencyUnmet:
		if f.Item != nil {
			if f.Item.Dispatched {
				add(f.Item.Owner)
			} else {
				add(f.Item.Assignee)
			}
		}
	case recipients.EventTaskUnitsEnded, recipients.EventIssueComment:
		if f.Item != nil {
			add(f.Item.Assignee)
		}
	case recipients.EventPendingResolved:
		if f.Pending != nil && f.Pending.Item != 0 {
			add(f.Pending.RaisedBy)
		}
	}
	if f.Item != nil {
		add(f.Item.Owner)
		add(f.Item.Assignee)
	}
	if f.Cause != nil {
		add(f.Cause.Owner)
		add(f.Cause.Assignee)
	}
	if f.Pending != nil {
		add(f.Pending.RaisedBy)
	}
	if f.Unit != nil {
		add(f.Unit.Owner)
		add(f.Unit.Assignee)
	}
	for _, id := range f.Owners {
		add(id)
	}
	return ids
}

func corruptDuplicate(tc randomCase, got []recipients.Result) ([]recipients.Result, bool) {
	out := cloneResults(got)
	changed := false
	for i := range out {
		if len(out[i].Recipients) == 0 {
			continue
		}
		duplicated := slices.Clone(out[i].Recipients)
		duplicated = append(duplicated, duplicated[0])
		slices.Sort(duplicated)
		out[i].Recipients = duplicated
		changed = true
	}
	return out, changed
}

func corruptIgnoreRule7(tc randomCase, got []recipients.Result) ([]recipients.Result, bool) {
	if tc.LedgerChange == nil || tc.LedgerChange.Kind != ledger.ChangeEvent || tc.Facts.Latest {
		return got, false
	}
	facts := tc.Facts
	facts.Latest = true
	corrupted := recipients.FromLedger(*tc.LedgerChange, facts)
	if checkResults(got, corrupted) == nil {
		return got, false
	}
	return corrupted, true
}

// TestRandomLookupCheckControls_REQNotice015_REQNotice016 checks that corrupting seeded lookup outputs for each recipient rule and each recipient invariant is reported.
func TestRandomLookupCheckControls_REQNotice015_REQNotice016(t *testing.T) {
	t.Parallel()
	cases := generatedRandomCases()
	t.Run("keeping the registrar is reported against the model", func(t *testing.T) {
		t.Parallel()
		checkCorruptedControl(t, cases, corruptRestoreRegistrar)
	})
	t.Run("using another role is reported against the model", func(t *testing.T) {
		t.Parallel()
		checkCorruptedControl(t, cases, corruptOtherRole)
	})
	t.Run("keeping duplicate recipients is reported against the model", func(t *testing.T) {
		t.Parallel()
		checkCorruptedControl(t, cases, corruptDuplicate)
	})
	t.Run("ignoring rule 7 is reported against the model", func(t *testing.T) {
		t.Parallel()
		checkCorruptedControl(t, cases, corruptIgnoreRule7)
	})

	pendingBoth := func() []recipients.Result {
		return recipients.FromLedger(ledger.Change{Kind: ledger.ChangePendingResolved}, recipients.Facts{
			Item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 4, Assignee: 1},
			Pending: &ledger.Pending{ID: 5, Item: 12},
		})
	}
	t.Run("duplicate session fails invariant check", func(t *testing.T) {
		t.Parallel()
		want := pendingBoth()
		corrupted := cloneResults(want)
		corrupted[0].Recipients = []session.SessionID{1, 4, 4}
		if err := checkResultInvariants(corrupted); err == nil {
			t.Fatal("checkResultInvariants accepted a duplicate recipient")
		}
	})
	t.Run("empty session fails invariant check", func(t *testing.T) {
		t.Parallel()
		want := pendingBoth()
		corrupted := cloneResults(want)
		corrupted[0].Recipients = []session.SessionID{0, 1, 4}
		if err := checkResultInvariants(corrupted); err == nil {
			t.Fatal("checkResultInvariants accepted an empty recipient")
		}
	})
	t.Run("unsorted sessions fail invariant check", func(t *testing.T) {
		t.Parallel()
		want := pendingBoth()
		corrupted := cloneResults(want)
		corrupted[0].Recipients = []session.SessionID{4, 1}
		if err := checkResultInvariants(corrupted); err == nil {
			t.Fatal("checkResultInvariants accepted unsorted recipients")
		}
	})
	t.Run("empty recipient list fails invariant check", func(t *testing.T) {
		t.Parallel()
		want := pendingBoth()
		corrupted := cloneResults(want)
		corrupted = append(corrupted, recipients.Result{Event: recipients.EventUnitEnded})
		if err := checkResultInvariants(corrupted); err == nil {
			t.Fatal("checkResultInvariants accepted an empty recipient list")
		}
	})
	t.Run("nil slice fails invariant check", func(t *testing.T) {
		t.Parallel()
		if err := checkResultInvariants(nil); err == nil {
			t.Fatal("checkResultInvariants accepted a nil slice")
		}
	})
}
