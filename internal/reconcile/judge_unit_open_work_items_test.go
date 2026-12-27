package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const unitOpenWorkItemsKind Kind = "unit-work-items-open"

func unitOpenWorkItemsFind(t *testing.T, j judgement, unit ledger.ItemID) candidate {
	t.Helper()
	return jfFindCandidate(t, j, unitOpenWorkItemsKind, fmt.Sprintf("item/%d", unit))
}

func unitOpenWorkItemsCount(j judgement, unit ledger.ItemID) int {
	key := fmt.Sprintf("item/%d", unit)
	n := 0
	for _, c := range j.Found {
		if c.Kind == unitOpenWorkItemsKind && c.Key == key {
			n++
		}
	}
	return n
}

func unitOpenUnitEvents(status ledger.Event) []ledger.Event {
	switch status {
	case ledger.EventCreated:
		return nil
	case ledger.EventDispatched:
		return []ledger.Event{ledger.EventDispatched}
	case ledger.EventStarted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted}
	case ledger.EventSubmitted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted}
	case ledger.EventReturned:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventReturned}
	case ledger.EventApproved:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved}
	case ledger.EventBoarded:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded}
	case ledger.EventUnboarded:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded}
	case ledger.EventLanded:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded}
	case ledger.EventCompleted:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved, ledger.EventCompleted}
	case ledger.EventWithdrawn:
		return []ledger.Event{ledger.EventDispatched, ledger.EventStarted, ledger.EventWithdrawn}
	default:
		return nil
	}
}

func unitOpenFixture(now time.Time, status ledger.Event) (*judgeFixture, ledger.ItemID, ledger.ItemID) {
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{}
	f.nextItem = 918
	unit := f.item(ledger.KindUnit, 0, 919, "Implement listener")
	for _, ev := range unitOpenUnitEvents(status) {
		f.record(unit, ledger.EventRecord{Event: ev})
	}
	f.nextItem = 919
	wi := f.item(ledger.KindWorkItem, unit, 0, "监听器重开的等待断言改为确定性")
	return f, unit, wi
}

// TestJudgeUnitOpenWorkItemsCandidateFields checks the exact candidate fields
// for a submitted unit with a work item that has only its created event.
func TestJudgeUnitOpenWorkItemsCandidateFields(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f, unit, wi := unitOpenFixture(now, ledger.EventSubmitted)
	unitLast := jfLastEventID(f.in, unit)
	wiLast := jfLastEventID(f.in, wi)

	j := judgeFlow(f.in)
	if len(j.Frozen) != 0 {
		t.Fatalf("Frozen = %+v, want none", j.Frozen)
	}
	if len(j.Found) != 1 {
		t.Fatalf("Found = %+v, want one candidate", j.Found)
	}
	c := unitOpenWorkItemsFind(t, j, unit)
	if c.Project != f.in.Project.ID || c.Item != unit {
		t.Errorf("candidate project/item = %d/%d, want %d/%d", c.Project, c.Item, f.in.Project.ID, unit)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
	}
	if c.Grace || c.Tips != nil || c.Sources != nil {
		t.Errorf("candidate fields = %+v, want no grace, tips or sources", c)
	}
	wantBasis := fmt.Sprintf("u:%d;w:%d:%d", unitLast, wi, wiLast)
	if c.Basis != wantBasis {
		t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
	}
	wantText := fmt.Sprintf("Unit example/app#919 (Implement listener): submitted with 1 unfinished work item: %d 监听器重开的等待断言改为确定性", wi)
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
}

// TestJudgeUnitOpenWorkItemsStatuses checks which unit statuses raise the
// anomaly while a direct work item is open.
func TestJudgeUnitOpenWorkItemsStatuses(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	cases := []struct {
		name   string
		status ledger.Event
		want   bool
	}{
		{name: "Created", status: ledger.EventCreated, want: false},
		{name: "Dispatched", status: ledger.EventDispatched, want: false},
		{name: "Started", status: ledger.EventStarted, want: false},
		{name: "Submitted", status: ledger.EventSubmitted, want: true},
		{name: "Returned", status: ledger.EventReturned, want: false},
		{name: "Approved", status: ledger.EventApproved, want: true},
		{name: "Boarded", status: ledger.EventBoarded, want: true},
		{name: "Unboarded", status: ledger.EventUnboarded, want: false},
		{name: "Landed", status: ledger.EventLanded, want: true},
		{name: "Completed", status: ledger.EventCompleted, want: true},
		{name: "Withdrawn", status: ledger.EventWithdrawn, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, unit, wi := unitOpenFixture(now, tc.status)
			j := judgeFlow(f.in)
			if !tc.want {
				if got := unitOpenWorkItemsCount(j, unit); got != 0 {
					t.Fatalf("candidates for unit %d = %d, want none; Found=%+v", unit, got, j.Found)
				}
				return
			}
			c := unitOpenWorkItemsFind(t, j, unit)
			if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
				t.Errorf("Tell = %+v, want owner and assignee", c.Tell)
			}
			if !strings.Contains(c.Text, fmt.Sprintf("%d", wi)) || !strings.Contains(c.Text, "监听器重开的等待断言改为确定性") {
				t.Errorf("Text = %q, want work item %d and title", c.Text, wi)
			}
			if !strings.Contains(c.Text, strings.ToLower(string(tc.status))) {
				t.Errorf("Text = %q, want unit status %s", c.Text, tc.status)
			}
		})
	}
}

// TestJudgeUnitOpenWorkItemsFinishedWorkItems checks that completed and
// withdrawn work items are not reported under eligible units.
func TestJudgeUnitOpenWorkItemsFinishedWorkItems(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	units := []ledger.Event{ledger.EventSubmitted, ledger.EventApproved, ledger.EventBoarded, ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn}
	workItems := []ledger.Event{ledger.EventCompleted, ledger.EventWithdrawn}
	for _, unitStatus := range units {
		for _, workStatus := range workItems {
			t.Run(fmt.Sprintf("%s unit %s work item", unitStatus, workStatus), func(t *testing.T) {
				t.Parallel()
				f, unit, wi := unitOpenFixture(now, unitStatus)
				f.record(wi, ledger.EventRecord{Event: workStatus})
				if got := unitOpenWorkItemsCount(judgeFlow(f.in), unit); got != 0 {
					t.Fatalf("candidates for unit %d = %d, want none", unit, got)
				}
			})
		}
	}
}

// TestJudgeUnitOpenWorkItemsMultiple checks that one anomaly lists all open
// work items, drops finished ones, and disappears when none remain open.
func TestJudgeUnitOpenWorkItemsMultiple(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f, unit, w1 := unitOpenFixture(now, ledger.EventLanded)
	w2 := f.item(ledger.KindWorkItem, unit, 0, "Second open item")

	j := judgeFlow(f.in)
	if got := unitOpenWorkItemsCount(j, unit); got != 1 {
		t.Fatalf("candidates for unit %d = %d, want one; Found=%+v", unit, got, j.Found)
	}
	c := unitOpenWorkItemsFind(t, j, unit)
	wantText := fmt.Sprintf("Unit example/app#919 (Implement listener): landed with 2 unfinished work items: %d 监听器重开的等待断言改为确定性, %d Second open item", w1, w2)
	if c.Text != wantText {
		t.Errorf("Text = %q, want %q", c.Text, wantText)
	}
	for _, wi := range []ledger.ItemID{w1, w2} {
		if !strings.Contains(c.Basis, fmt.Sprintf("w:%d:%d", wi, jfLastEventID(f.in, wi))) {
			t.Errorf("Basis = %q, want open work item %d", c.Basis, wi)
		}
	}

	f.record(w1, ledger.EventRecord{Event: ledger.EventCompleted})
	j = judgeFlow(f.in)
	c = unitOpenWorkItemsFind(t, j, unit)
	if strings.Contains(c.Text, fmt.Sprintf("%d 监听器", w1)) {
		t.Errorf("Text = %q, want completed work item %d omitted", c.Text, w1)
	}
	if !strings.Contains(c.Text, fmt.Sprintf("1 unfinished work item: %d Second open item", w2)) {
		t.Errorf("Text = %q, want only work item %d", c.Text, w2)
	}
	if strings.Contains(c.Basis, fmt.Sprintf("w:%d:", w1)) {
		t.Errorf("Basis = %q, want completed work item %d omitted", c.Basis, w1)
	}

	f.record(w2, ledger.EventRecord{Event: ledger.EventWithdrawn})
	if got := unitOpenWorkItemsCount(judgeFlow(f.in), unit); got != 0 {
		t.Fatalf("candidates for unit %d = %d, want none after all work items finished", unit, got)
	}
}

// TestJudgeUnitOpenWorkItemsBasis checks that a new event on the unit or on an
// open work item changes Basis, and a dismissal only re-raises on that change.
func TestJudgeUnitOpenWorkItemsBasis(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()

	t.Run("unit event changes basis", func(t *testing.T) {
		t.Parallel()
		f, unit, _ := unitOpenFixture(now, ledger.EventSubmitted)
		c1 := unitOpenWorkItemsFind(t, judgeFlow(f.in), unit)
		approved := f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
		c2 := unitOpenWorkItemsFind(t, judgeFlow(f.in), unit)
		if c2.Key != c1.Key {
			t.Errorf("Key = %q, want %q", c2.Key, c1.Key)
		}
		if c2.Basis == c1.Basis {
			t.Errorf("Basis after Approved = %q, want changed", c2.Basis)
		}
		if !strings.HasPrefix(c2.Basis, fmt.Sprintf("u:%d;", approved)) {
			t.Errorf("Basis = %q, want unit latest event %d", c2.Basis, approved)
		}
		if !strings.Contains(c2.Text, "approved with 1 unfinished work item") {
			t.Errorf("Text = %q, want approved status", c2.Text)
		}

		dismissed := now.Add(-time.Minute)
		raised := now.Add(-time.Hour)
		dismissedBasis, err := encodeBasis(c1.Basis, nil)
		if err != nil {
			t.Fatalf("encodeBasis: %v", err)
		}
		row := anomalyRow{
			ID:             1,
			ProjectID:      f.in.Project.ID,
			Kind:           c1.Kind,
			Key:            c1.Key,
			Since:          raised,
			Text:           c1.Text,
			RaisedAt:       &raised,
			DismissedAt:    &dismissed,
			DismissedBasis: &dismissedBasis,
		}
		keep, err := compareList(listInput{
			Now:    now,
			Rows:   []anomalyRow{row},
			Result: judgement{Found: []candidate{c1}},
		})
		if err != nil {
			t.Fatalf("compareList same basis: %v", err)
		}
		if len(keep) != 1 || keep[0].Action != listKeep {
			t.Errorf("actions for same basis = %+v, want keep", keep)
		}
		reRaise, err := compareList(listInput{
			Now:    now,
			Rows:   []anomalyRow{row},
			Result: judgement{Found: []candidate{c2}},
		})
		if err != nil {
			t.Fatalf("compareList changed basis: %v", err)
		}
		if len(reRaise) != 2 || reRaise[0].Action != listClear || reRaise[1].Action != listCreateRaise {
			t.Errorf("actions for changed basis = %+v, want clear then create raise", reRaise)
		}
	})

	t.Run("work item event changes basis", func(t *testing.T) {
		t.Parallel()
		f, unit, wi := unitOpenFixture(now, ledger.EventSubmitted)
		c1 := unitOpenWorkItemsFind(t, judgeFlow(f.in), unit)
		started := f.record(wi, ledger.EventRecord{Event: ledger.EventStarted})
		c2 := unitOpenWorkItemsFind(t, judgeFlow(f.in), unit)
		if c2.Key != c1.Key {
			t.Errorf("Key = %q, want %q", c2.Key, c1.Key)
		}
		if c2.Basis == c1.Basis {
			t.Errorf("Basis after Started = %q, want changed", c2.Basis)
		}
		if !strings.Contains(c2.Basis, fmt.Sprintf("w:%d:%d", wi, started)) {
			t.Errorf("Basis = %q, want work item %d latest event %d", c2.Basis, wi, started)
		}
		if c2.Text != c1.Text {
			t.Errorf("Text after Started = %q, want %q", c2.Text, c1.Text)
		}
	})
}

// TestJudgeUnitOpenWorkItemsNoWorkItems checks that a unit with no direct work
// item child is not reported.
func TestJudgeUnitOpenWorkItemsNoWorkItems(t *testing.T) {
	t.Parallel()
	now := judgeSharedNow()
	f := newJudgeFixture(now)
	f.in.Rules = &rules.Rules{}
	unit := f.item(ledger.KindUnit, 0, 920, "No work item unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
	f.item(ledger.KindTask, unit, 0, "Not a work item")
	if got := unitOpenWorkItemsCount(judgeFlow(f.in), unit); got != 0 {
		t.Fatalf("candidates for unit %d = %d, want none", unit, got)
	}
}
