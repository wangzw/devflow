package recipients_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

type lookupWant struct {
	event      string
	recipients []session.SessionID
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func pointer[T any](v T) *T {
	return &v
}

func checkLookup(t *testing.T, got []recipients.Result, want ...lookupWant) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil result slice, want non-nil empty slice")
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].Event != want[i].event {
			t.Errorf("result %d event = %q, want %q", i, got[i].Event, want[i].event)
		}
		if !slices.Equal(got[i].Recipients, want[i].recipients) {
			t.Errorf("result %d (%s) recipients = %v, want %v", i, got[i].Event, got[i].Recipients, want[i].recipients)
		}
	}
}

// TestLookupDependencyEvents_REQNotice002_REQNotice016_REQNotice019 checks both dependency rows, dispatched and not dispatched selection, and that the registrar is never removed from a derived dependency notification.
func TestLookupDependencyEvents_REQNotice002_REQNotice016_REQNotice019(t *testing.T) {
	t.Parallel()
	for _, eventCase := range []struct {
		name  string
		kind  string
		event string
	}{
		{name: "dependency-met", kind: ledger.ChangeDependencyMet, event: recipients.EventDependencyMet},
		{name: "dependency-unmet", kind: ledger.ChangeDependencyUnmet, event: recipients.EventDependencyUnmet},
	} {
		t.Run(eventCase.name, func(t *testing.T) {
			t.Parallel()
			data := mustJSON(ledger.DependencyData{
				Step:          ledger.StepStart,
				CausedByItem:  12,
				CausedByEvent: ledger.EventLanded,
			})
			cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit}
			dispatched := ledger.Item{
				ID: 15, Kind: ledger.KindUnit, Owner: 10, Assignee: 20, Dispatched: true,
			}
			notDispatched := ledger.Item{
				ID: 15, Kind: ledger.KindUnit, Owner: 10, Assignee: 20, Dispatched: false,
			}
			cases := []struct {
				name        string
				item        ledger.Item
				by          session.SessionID
				missingItem bool
				want        []lookupWant
			}{
				{
					name: "dispatched registrar is assignee",
					item: dispatched,
					by:   20,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{20}}},
				},
				{
					name: "dispatched registrar is owner not recipient",
					item: dispatched,
					by:   10,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{20}}},
				},
				{
					name: "dispatched no registrar",
					item: dispatched,
					by:   0,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{20}}},
				},
				{
					name: "not dispatched registrar is owner",
					item: notDispatched,
					by:   10,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{10}}},
				},
				{
					name: "not dispatched registrar is assignee not recipient",
					item: notDispatched,
					by:   20,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{10}}},
				},
				{
					name: "not dispatched no registrar",
					item: notDispatched,
					by:   0,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{10}}},
				},
				{
					name: "not dispatched with assignee set uses owner only",
					item: ledger.Item{Kind: ledger.KindUnit, Owner: 10, Assignee: 20, Dispatched: false},
					by:   30,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{10}}},
				},
				{
					name: "not dispatched does not fall back to assignee when owner empty",
					item: ledger.Item{Kind: ledger.KindUnit, Owner: 0, Assignee: 20, Dispatched: false},
					by:   0,
					want: nil,
				},
				{
					name: "work item uses unit fields",
					item: ledger.Item{Kind: ledger.KindWorkItem, Owner: 10, Assignee: 20, Dispatched: true},
					by:   0,
					want: []lookupWant{{event: eventCase.event, recipients: []session.SessionID{20}}},
				},
				{
					name: "selected recipient empty yields no result",
					item: ledger.Item{Kind: ledger.KindUnit, Owner: 10, Assignee: 0, Dispatched: true},
					by:   0,
					want: nil,
				},
				{
					name:        "missing item panics",
					missingItem: true,
					by:          0,
					want:        nil,
				},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					c := ledger.Change{Kind: eventCase.kind, By: tc.by, Data: data}
					if tc.missingItem {
						if !panics(func() { recipients.FromLedger(c, recipients.Facts{Cause: cause}) }) {
							t.Fatal("missing item did not panic")
						}
						return
					}
					facts := recipients.Facts{Item: pointer(tc.item), Cause: cause}
					checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
				})
			}

			t.Run("latest and deletion caused changes still notify", func(t *testing.T) {
				t.Parallel()
				c := ledger.Change{
					Kind: eventCase.kind,
					By:   10,
					Data: mustJSON(ledger.DependencyData{
						Step:          ledger.StepBoard,
						CausedByItem:  12,
						CausedByEvent: ledger.EventApproved,
						Deleted:       true,
					}),
				}
				facts := recipients.Facts{
					Item:   pointer(ledger.Item{Kind: ledger.KindUnit, Owner: 10, Dispatched: false}),
					Cause:  cause,
					Latest: false,
				}
				checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
					event: eventCase.event, recipients: []session.SessionID{10},
				})
			})
		})
	}
}

// TestLookupUnitLanded_REQNotice003_REQNotice015_REQNotice019 checks unit-landed goes only to the unit assignee and removes the registrar.
func TestLookupUnitLanded_REQNotice003_REQNotice015_REQNotice019(t *testing.T) {
	t.Parallel()
	unit := ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10, Assignee: 20}
	cases := []struct {
		name       string
		item       ledger.Item
		event      *ledger.EventRecord
		backfilled bool
		latest     bool
		by         session.SessionID
		want       []lookupWant
	}{
		{
			name:  "registrar is assignee removed",
			item:  unit,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
			by:    20,
			want:  nil,
		},
		{
			name:  "registrar is owner not recipient",
			item:  unit,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
			by:    10,
			want:  []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
		},
		{
			name:  "no registrar",
			item:  unit,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
			by:    0,
			want:  []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
		},
		{
			name:  "registrar is another session",
			item:  unit,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
			by:    30,
			want:  []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
		},
		{
			name:  "assignee empty yields no result",
			item:  ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10},
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
			by:    0,
			want:  nil,
		},
		{
			name:  "non-unit task yields no result",
			item:  ledger.Item{ID: 9, Kind: ledger.KindTask, Owner: 10, Assignee: 20},
			event: &ledger.EventRecord{Event: ledger.EventLanded},
			by:    0,
			want:  nil,
		},
		{
			name:  "non-unit work item yields no result",
			item:  ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Parent: 12, Owner: 10, Assignee: 20},
			event: &ledger.EventRecord{Event: ledger.EventLanded},
			by:    0,
			want:  nil,
		},
		{
			name:  "deleted event yields no result",
			item:  unit,
			event: nil,
			by:    0,
			want:  nil,
		},
		{
			name:       "backfilled latest notifies",
			item:       unit,
			event:      &ledger.EventRecord{Event: ledger.EventLanded, Backfilled: true},
			backfilled: true,
			latest:     true,
			by:         0,
			want:       []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
		},
		{
			name:       "backfilled not latest yields no result",
			item:       unit,
			event:      &ledger.EventRecord{Event: ledger.EventLanded, Backfilled: true},
			backfilled: true,
			latest:     false,
			by:         0,
			want:       nil,
		},
		{
			name:       "not backfilled ignores latest false",
			item:       unit,
			event:      &ledger.EventRecord{Event: ledger.EventLanded, Backfilled: false},
			backfilled: false,
			latest:     false,
			by:         0,
			want:       []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{
				Kind: ledger.ChangeEvent,
				By:   tc.by,
				Data: mustJSON(ledger.EventData{Event: ledger.EventLanded, Backfilled: tc.backfilled}),
			}
			facts := recipients.Facts{Item: pointer(tc.item), Event: tc.event, Latest: tc.latest}
			checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
		})
	}
	t.Run("missing item panics", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{
			Kind: ledger.ChangeEvent,
			Data: mustJSON(ledger.EventData{Event: ledger.EventLanded}),
		}
		facts := recipients.Facts{Event: &ledger.EventRecord{Event: ledger.EventLanded}}
		if !panics(func() { recipients.FromLedger(c, facts) }) {
			t.Fatal("event change with missing Item did not panic")
		}
	})
}

// TestLookupUnitEnded_REQNotice006_REQNotice015 checks unit-ended goes only to the owner of a unit without a parent and removes the registrar.
func TestLookupUnitEnded_REQNotice006_REQNotice015(t *testing.T) {
	t.Parallel()
	for _, ledgerEvent := range []ledger.Event{
		ledger.EventLanded,
		ledger.EventCompleted,
		ledger.EventWithdrawn,
	} {
		t.Run(string(ledgerEvent), func(t *testing.T) {
			t.Parallel()
			unit := ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20}
			cases := []struct {
				name string
				item ledger.Item
				by   session.SessionID
				want []lookupWant
			}{
				{
					name: "registrar is owner removed",
					item: unit,
					by:   10,
					want: nil,
				},
				{
					name: "registrar is other session",
					item: unit,
					by:   30,
					want: []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
				},
				{
					name: "registrar is assignee not recipient",
					item: unit,
					by:   20,
					want: []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
				},
				{
					name: "no registrar",
					item: unit,
					by:   0,
					want: []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
				},
				{
					name: "owner empty yields no result",
					item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Assignee: 20},
					by:   0,
					want: nil,
				},
				{
					name: "unit with parent yields no unit-ended",
					item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10, Assignee: 20},
					by:   30,
					want: nil,
				},
				{
					name: "task yields no result",
					item: ledger.Item{ID: 9, Kind: ledger.KindTask, Owner: 10},
					by:   30,
					want: nil,
				},
				{
					name: "work item yields no result",
					item: ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Parent: 12, Owner: 10},
					by:   30,
					want: nil,
				},
			}
			if ledgerEvent == ledger.EventLanded {
				cases = []struct {
					name string
					item ledger.Item
					by   session.SessionID
					want []lookupWant
				}{
					{
						name: "registrar is owner removed keeps unit-landed",
						item: unit,
						by:   10,
						want: []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
					},
					{
						name: "registrar is other session",
						item: unit,
						by:   30,
						want: []lookupWant{
							{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
							{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
						},
					},
					{
						name: "registrar is assignee not recipient",
						item: unit,
						by:   20,
						want: []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
					},
					{
						name: "no registrar",
						item: unit,
						by:   0,
						want: []lookupWant{
							{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
							{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
						},
					},
					{
						name: "owner empty keeps unit-landed",
						item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Assignee: 20},
						by:   0,
						want: []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
					},
					{
						name: "unit with parent yields no unit-ended",
						item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10, Assignee: 20},
						by:   30,
						want: []lookupWant{{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}}},
					},
					{
						name: "task yields no result",
						item: ledger.Item{ID: 9, Kind: ledger.KindTask, Owner: 10},
						by:   30,
						want: nil,
					},
					{
						name: "work item yields no result",
						item: ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Parent: 12, Owner: 10},
						by:   30,
						want: nil,
					},
				}
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					c := ledger.Change{
						Kind: ledger.ChangeEvent,
						By:   tc.by,
						Data: mustJSON(ledger.EventData{Event: ledgerEvent}),
					}
					facts := recipients.Facts{
						Item:  pointer(tc.item),
						Event: &ledger.EventRecord{Event: ledgerEvent},
					}
					checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
				})
			}
		})
	}
}

// TestLookupUnitWithoutParent_REQNotice006_REQNotice023_REQNotice015 checks that landing a unit without a parent yields unit-landed then unit-ended, omitting either when its recipients become empty.
func TestLookupUnitWithoutParent_REQNotice006_REQNotice023_REQNotice015(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		item ledger.Item
		by   session.SessionID
		want []lookupWant
	}{
		{
			name: "two results in fixed order",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20},
			by:   30,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name: "registrar is owner keeps only unit-landed",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20},
			by:   10,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
			},
		},
		{
			name: "registrar is assignee keeps only unit-ended",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20},
			by:   20,
			want: []lookupWant{
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name: "no registrar keeps both",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20},
			by:   0,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name: "same owner and assignee gets both events",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 10},
			by:   30,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{10}},
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name: "same owner and assignee registrar gets none",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 10},
			by:   10,
			want: nil,
		},
		{
			name: "empty assignee keeps only unit-ended",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10},
			by:   30,
			want: []lookupWant{
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name: "empty owner keeps only unit-landed",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit, Assignee: 20},
			by:   30,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
			},
		},
		{
			name: "both owners empty yields no result",
			item: ledger.Item{ID: 12, Kind: ledger.KindUnit},
			by:   30,
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{
				Kind: ledger.ChangeEvent,
				By:   tc.by,
				Data: mustJSON(ledger.EventData{Event: ledger.EventLanded}),
			}
			facts := recipients.Facts{
				Item:  pointer(tc.item),
				Event: &ledger.EventRecord{Event: ledger.EventLanded},
			}
			checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
		})
	}
}

// TestLookupTaskUnitsEnded_REQNotice004_REQNotice016 checks children-ended notifies the task owner including when the owner is the registrar.
func TestLookupTaskUnitsEnded_REQNotice004_REQNotice016(t *testing.T) {
	t.Parallel()
	task := ledger.Item{ID: 9, Kind: ledger.KindTask, Owner: 10}
	cases := []struct {
		name string
		item ledger.Item
		has  bool
		by   session.SessionID
		want []lookupWant
	}{
		{
			name: "registrar is owner still notified",
			item: task,
			has:  true,
			by:   10,
			want: []lookupWant{{event: recipients.EventTaskUnitsEnded, recipients: []session.SessionID{10}}},
		},
		{
			name: "registrar is another session",
			item: task,
			has:  true,
			by:   20,
			want: []lookupWant{{event: recipients.EventTaskUnitsEnded, recipients: []session.SessionID{10}}},
		},
		{
			name: "no registrar",
			item: task,
			has:  true,
			by:   0,
			want: []lookupWant{{event: recipients.EventTaskUnitsEnded, recipients: []session.SessionID{10}}},
		},
		{
			name: "owner empty yields no result",
			item: ledger.Item{ID: 9, Kind: ledger.KindTask},
			has:  true,
			by:   0,
			want: nil,
		},
		{
			name: "missing item panics",
			has:  false,
			by:   0,
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{Kind: ledger.ChangeChildrenEnded, By: tc.by}
			var facts recipients.Facts
			if tc.has {
				facts.Item = pointer(tc.item)
			}
			if !tc.has {
				if !panics(func() { recipients.FromLedger(c, facts) }) {
					t.Fatal("missing item did not panic")
				}
				return
			}
			checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
		})
	}
}

// TestLookupIssueComment_REQNotice007 checks an issue comment notifies the item owner regardless of its author and needs a corresponding item.
func TestLookupIssueComment_REQNotice007(t *testing.T) {
	t.Parallel()
	comment := mustJSON(external.IssueCommentData{
		Issue: 41, CommentID: 9001, Author: "engineer-1", Body: "looks good", URL: "https://example.test/comment/9001",
	})
	cases := []struct {
		name   string
		item   *ledger.Item
		author string
		want   []lookupWant
	}{
		{
			name:   "item owner receives",
			item:   &ledger.Item{ID: 12, Kind: ledger.KindUnit, Issue: 41, Owner: 10, Assignee: 20},
			author: "engineer-1",
			want:   []lookupWant{{event: recipients.EventIssueComment, recipients: []session.SessionID{10}}},
		},
		{
			name:   "author equal to item owner still notifies owner",
			item:   &ledger.Item{ID: 12, Kind: ledger.KindUnit, Issue: 41, Owner: 10, Assignee: 20},
			author: "architect-a",
			want:   []lookupWant{{event: recipients.EventIssueComment, recipients: []session.SessionID{10}}},
		},
		{
			name:   "owner empty yields no result",
			item:   &ledger.Item{ID: 12, Kind: ledger.KindUnit, Issue: 41, Assignee: 20},
			author: "engineer-1",
			want:   nil,
		},
		{
			name:   "no corresponding item yields no result",
			item:   nil,
			author: "engineer-1",
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := mustJSON(external.IssueCommentData{
				Issue: 41, CommentID: 9001, Author: tc.author, Body: "looks good", URL: "https://example.test/comment/9001",
			})
			facts := recipients.Facts{Item: tc.item}
			checkLookup(t, recipients.FromExternal(external.Change{Kind: external.ChangeIssueComment, Data: data}, facts), tc.want...)
		})
	}

	t.Run("author is irrelevant", func(t *testing.T) {
		t.Parallel()
		facts := recipients.Facts{Item: &ledger.Item{ID: 12, Kind: ledger.KindUnit, Issue: 41, Owner: 10}}
		checkLookup(t, recipients.FromExternal(external.Change{Kind: external.ChangeIssueComment, Data: comment}, facts), lookupWant{
			event: recipients.EventIssueComment, recipients: []session.SessionID{10},
		})
	})
}

// TestLookupIssueCommentsBefore_REQNotice052 checks the summary notifies only
// the item owner once, independent of the assignee or any actor, and yields no
// result without an owner or item.
func TestLookupIssueCommentsBefore_REQNotice052(t *testing.T) {
	t.Parallel()
	latest := time.Date(2026, 12, 16, 6, 20, 0, 0, time.UTC)
	latestText := clock.Local(latest).Format(time.RFC3339)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	cases := []struct {
		name  string
		item  *ledger.Item
		count int
		want  []lookupWant
		text  string
	}{
		{
			name:  "owner receives once",
			item:  &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Unit title", Issue: 41, Owner: 10, Assignee: 20},
			count: 2,
			want:  []lookupWant{{event: recipients.EventIssueCommentsBefore, recipients: []session.SessionID{10}}},
			text: "Unit 12 (example/app#41 Unit title) has earlier issue comments\n" +
				"2 comments, latest at " + latestText,
		},
		{
			name:  "owner zero yields no result",
			item:  &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Unit title", Issue: 41, Assignee: 20},
			count: 2,
			want:  nil,
		},
		{
			name:  "missing item yields no result",
			item:  nil,
			count: 2,
			want:  nil,
		},
		{
			name:  "zero count yields no result",
			item:  &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Unit title", Issue: 41, Owner: 10},
			count: 0,
			want:  nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := recipients.FromIssueCommentsBefore(recipients.Facts{Item: tc.item, Project: project}, tc.count, latest)
			checkLookup(t, got, tc.want...)
			if tc.text != "" && len(got) == 1 && got[0].Text != tc.text {
				t.Errorf("text mismatch\n got: %q\nwant: %q", got[0].Text, tc.text)
			}
		})
	}
}

// TestLookupPendingResolved_REQNotice009_REQNotice012_REQNotice015_REQNotice019 checks pending-resolved reaches the current item owner and assignee, falls back to the raiser only for a pending without an item, and removes the registrar.
func TestLookupPendingResolved_REQNotice009_REQNotice012_REQNotice015_REQNotice019(t *testing.T) {
	t.Parallel()
	item := ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20}
	cases := []struct {
		name      string
		item      *ledger.Item
		pending   *ledger.Pending
		by        session.SessionID
		wantPanic bool
		want      []lookupWant
	}{
		{
			name:    "registrar is owner removed",
			item:    &item,
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      10,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{20}}},
		},
		{
			name:    "registrar is assignee removed",
			item:    &item,
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      20,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{10}}},
		},
		{
			name:    "registrar is another session",
			item:    &item,
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      30,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{10, 20}}},
		},
		{
			name:    "no registrar sends to both sorted",
			item:    &item,
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      0,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{10, 20}}},
		},
		{
			name:    "same owner and assignee keeps one",
			item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 10},
			pending: &ledger.Pending{ID: 5, Item: 12},
			by:      30,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{10}}},
		},
		{
			name:    "same owner and assignee registrar removed entirely",
			item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 10},
			pending: &ledger.Pending{ID: 5, Item: 12},
			by:      10,
			want:    nil,
		},
		{
			name:    "only owner present",
			item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10},
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      0,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{10}}},
		},
		{
			name:    "only assignee present",
			item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Assignee: 20},
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      0,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{20}}},
		},
		{
			name:    "item with both roles empty does not fall back to raiser",
			item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit},
			pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:      0,
			want:    nil,
		},
		{
			name:    "item pending without item notifies raiser",
			item:    nil,
			pending: &ledger.Pending{ID: 5, Item: 0, RaisedBy: 30},
			by:      0,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{30}}},
		},
		{
			name:    "raiser is registrar removed",
			item:    nil,
			pending: &ledger.Pending{ID: 5, Item: 0, RaisedBy: 30},
			by:      30,
			want:    nil,
		},
		{
			name:    "raiser is not registrar",
			item:    nil,
			pending: &ledger.Pending{ID: 5, Item: 0, RaisedBy: 30},
			by:      10,
			want:    []lookupWant{{event: recipients.EventPendingResolved, recipients: []session.SessionID{30}}},
		},
		{
			name:    "raiser empty yields no result",
			item:    nil,
			pending: &ledger.Pending{ID: 5, Item: 0},
			by:      0,
			want:    nil,
		},
		{
			name:      "missing item for item pending panics",
			item:      nil,
			pending:   &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			by:        0,
			wantPanic: true,
			want:      nil,
		},
		{
			name:      "missing pending panics",
			item:      &item,
			pending:   nil,
			by:        0,
			wantPanic: true,
			want:      nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{Kind: ledger.ChangePendingResolved, By: tc.by}
			facts := recipients.Facts{Item: tc.item, Pending: tc.pending}
			if tc.wantPanic {
				if !panics(func() { recipients.FromLedger(c, facts) }) {
					t.Fatalf("%s did not panic", tc.name)
				}
				return
			}
			checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
		})
	}
}

// TestLookupTargetCI_REQNotice010_REQNotice012_REQNotice018 checks target branch CI notifications go to all distinct project item owners and produce nothing when there are none.
func TestLookupTargetCI_REQNotice010_REQNotice012_REQNotice018(t *testing.T) {
	t.Parallel()
	for _, eventCase := range []struct {
		name  string
		kind  string
		event string
		data  json.RawMessage
	}{
		{
			name:  "target-ci-failed",
			kind:  external.ChangeTargetCIFailed,
			event: recipients.EventTargetCIFailed,
			data: mustJSON(external.TargetCIFailedData{
				Commit: "a1b2c3d4", Failed: []string{"build", "test"}, URL: "https://example.test/run/1",
			}),
		},
		{
			name:  "target-ci-recovered",
			kind:  external.ChangeTargetCIRecovered,
			event: recipients.EventTargetCIRecovered,
			data:  mustJSON(external.TargetCIRecoveredData{Commit: "a1b2c3d4"}),
		},
	} {
		t.Run(eventCase.name, func(t *testing.T) {
			t.Parallel()
			cases := []struct {
				name   string
				owners []session.SessionID
				want   []lookupWant
			}{
				{
					name:   "owners sorted deduplicated and zero dropped",
					owners: []session.SessionID{3, 1, 3, 0, 2},
					want:   []lookupWant{{event: eventCase.event, recipients: []session.SessionID{1, 2, 3}}},
				},
				{
					name:   "single owner",
					owners: []session.SessionID{4, 4},
					want:   []lookupWant{{event: eventCase.event, recipients: []session.SessionID{4}}},
				},
				{
					name:   "no owners yields no result",
					owners: nil,
					want:   nil,
				},
				{
					name:   "only zero owners yields no result",
					owners: []session.SessionID{0, 0},
					want:   nil,
				},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					facts := recipients.Facts{Owners: tc.owners}
					c := external.Change{Kind: eventCase.kind, Data: eventCase.data}
					checkLookup(t, recipients.FromExternal(c, facts), tc.want...)
				})
			}
		})
	}
}

// TestLookupIgnoredChanges_REQNotice013 checks unlisted ledger and external changes produce no notifications.
func TestLookupIgnoredChanges_REQNotice013(t *testing.T) {
	t.Parallel()
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20, Dispatched: true}
	ignoredEvents := []ledger.Event{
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
	registrars := []struct {
		name string
		by   session.SessionID
	}{
		{name: "nobody", by: 0},
		{name: "owner", by: 10},
		{name: "assignee", by: 20},
		{name: "fourth session", by: 30},
	}
	for _, event := range ignoredEvents {
		for _, registrar := range registrars {
			t.Run("event "+string(event)+"/registrar "+registrar.name, func(t *testing.T) {
				t.Parallel()
				c := ledger.Change{
					Kind: ledger.ChangeEvent,
					By:   registrar.by,
					Data: mustJSON(ledger.EventData{Event: event}),
				}
				facts := recipients.Facts{
					Item:   unit,
					Event:  &ledger.EventRecord{Event: event, By: registrar.by},
					Latest: true,
				}
				checkLookup(t, recipients.FromLedger(c, facts))
			})
		}
	}

	ledgerCases := []struct {
		name  string
		c     ledger.Change
		facts recipients.Facts
	}{
		{
			name: "event deleted",
			c:    ledger.Change{Kind: ledger.ChangeEventDeleted, By: 10, Data: mustJSON(ledger.EventDeletedData{Event: ledger.EventLanded})},
			facts: recipients.Facts{
				Item:   unit,
				Event:  &ledger.EventRecord{Event: ledger.EventLanded},
				Latest: true,
			},
		},
		{
			name: "pending raised",
			c:    ledger.Change{Kind: ledger.ChangePendingRaised, By: 10},
			facts: recipients.Facts{
				Item:    unit,
				Pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
			},
		},
		{
			name: "item updated",
			c:    ledger.Change{Kind: ledger.ChangeItemUpdated, By: 10, Data: mustJSON(ledger.ItemUpdatedData{Fields: []string{"dependencies"}})},
			facts: recipients.Facts{
				Item: unit,
			},
		},
		{
			name: "unknown ledger change kind",
			c:    ledger.Change{Kind: "future-ledger-change", By: 10, Data: mustJSON(map[string]any{"ignored": true})},
			facts: recipients.Facts{
				Item: unit,
			},
		},
	}
	for _, tc := range ledgerCases {
		t.Run("ledger/"+tc.name, func(t *testing.T) {
			t.Parallel()
			checkLookup(t, recipients.FromLedger(tc.c, tc.facts))
		})
	}

	externalFacts := recipients.Facts{
		Item:   unit,
		Owners: []session.SessionID{10, 20},
	}
	externalCases := []struct {
		name string
		c    external.Change
	}{
		{
			name: "target moved",
			c: external.Change{
				Kind: external.ChangeTargetMoved,
				Data: mustJSON(external.TargetMovedData{From: "old", To: "new"}),
			},
		},
		{
			name: "target ci finished",
			c: external.Change{
				Kind: external.ChangeTargetCIFinished,
				Data: mustJSON(external.TargetCIFinishedData{Commit: "a1b2c3d4", Attempt: 1}),
			},
		},
		{
			name: "unknown external change kind",
			c: external.Change{
				Kind: "future-external-change",
				Data: mustJSON(map[string]any{"ignored": true}),
			},
		},
	}
	for _, tc := range externalCases {
		t.Run("external/"+tc.name, func(t *testing.T) {
			t.Parallel()
			checkLookup(t, recipients.FromExternal(tc.c, externalFacts))
		})
	}
}

// TestLookupAnomalyNotDerived_REQNotice011 checks that lookups never derive anomaly notifications, which reconcile publishes directly.
func TestLookupAnomalyNotDerived_REQNotice011(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10, Assignee: 20, Issue: 41},
		Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: "a1b2c3d4"},
		Latest:  true,
		Pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 10},
		Owners:  []session.SessionID{10, 20},
	}
	results := [][]recipients.Result{
		recipients.FromLedger(ledger.Change{
			Kind: ledger.ChangeEvent,
			Data: mustJSON(ledger.EventData{Event: ledger.EventLanded}),
		}, facts),
		recipients.FromLedger(ledger.Change{
			Kind: ledger.ChangeDependencyMet,
			Data: mustJSON(ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 11}),
		}, facts),
		recipients.FromLedger(ledger.Change{Kind: ledger.ChangePendingResolved}, facts),
		recipients.FromExternal(external.Change{
			Kind: external.ChangeIssueComment,
			Data: mustJSON(external.IssueCommentData{Issue: 41, CommentID: 1}),
		}, facts),
		recipients.FromExternal(external.Change{
			Kind: external.ChangeTargetCIFailed,
			Data: mustJSON(external.TargetCIFailedData{Commit: "a1b2c3d4"}),
		}, facts),
	}
	for _, got := range results {
		for _, result := range got {
			if result.Event == recipients.EventAnomaly {
				t.Fatalf("lookup derived anomaly result: %+v", result)
			}
		}
	}
}

// TestLookupDeletedEventRules_REQNotice016 checks deleted events produce nothing while dependency changes caused by deletion still notify.
func TestLookupDeletedEventRules_REQNotice016(t *testing.T) {
	t.Parallel()
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 10, Assignee: 20}
	t.Run("event change with deleted event record", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{Kind: ledger.ChangeEvent, By: 10, Data: mustJSON(ledger.EventData{Event: ledger.EventLanded})}
		facts := recipients.Facts{Item: unit, Event: nil, Latest: true}
		checkLookup(t, recipients.FromLedger(c, facts))
	})
	t.Run("event-deleted change", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{
			Kind: ledger.ChangeEventDeleted,
			By:   10,
			Data: mustJSON(ledger.EventDeletedData{Event: ledger.EventLanded}),
		}
		facts := recipients.Facts{
			Item:  unit,
			Event: &ledger.EventRecord{Event: ledger.EventLanded},
		}
		checkLookup(t, recipients.FromLedger(c, facts))
	})
	t.Run("deletion-caused dependency change notifies", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{
			Kind: ledger.ChangeDependencyUnmet,
			By:   10,
			Data: mustJSON(ledger.DependencyData{
				Step:          ledger.StepStart,
				CausedByItem:  11,
				CausedByEvent: ledger.EventApproved,
				Deleted:       true,
			}),
		}
		facts := recipients.Facts{
			Item:   &ledger.Item{ID: 15, Kind: ledger.KindUnit, Owner: 10, Dispatched: false},
			Cause:  &ledger.Item{ID: 11, Kind: ledger.KindUnit},
			Event:  nil,
			Latest: false,
		}
		checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
			event: recipients.EventDependencyUnmet, recipients: []session.SessionID{10},
		})
	})
}

// TestLookupBackfilledLatest_REQNotice003_REQNotice006 checks backfilled landed, completed and withdrawn events notify only when latest, while ordinary events ignore Latest.
func TestLookupBackfilledLatest_REQNotice003_REQNotice006(t *testing.T) {
	t.Parallel()
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20}
	cases := []struct {
		name       string
		event      ledger.Event
		backfilled bool
		latest     bool
		want       []lookupWant
	}{
		{
			name:       "backfilled landed latest",
			event:      ledger.EventLanded,
			backfilled: true,
			latest:     true,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name:       "backfilled landed not latest",
			event:      ledger.EventLanded,
			backfilled: true,
			latest:     false,
			want:       nil,
		},
		{
			name:       "ordinary landed not latest",
			event:      ledger.EventLanded,
			backfilled: false,
			latest:     false,
			want: []lookupWant{
				{event: recipients.EventUnitLanded, recipients: []session.SessionID{20}},
				{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}},
			},
		},
		{
			name:       "backfilled completed latest",
			event:      ledger.EventCompleted,
			backfilled: true,
			latest:     true,
			want:       []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
		},
		{
			name:       "backfilled completed not latest",
			event:      ledger.EventCompleted,
			backfilled: true,
			latest:     false,
			want:       nil,
		},
		{
			name:       "ordinary completed not latest",
			event:      ledger.EventCompleted,
			backfilled: false,
			latest:     false,
			want:       []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
		},
		{
			name:       "backfilled withdrawn latest",
			event:      ledger.EventWithdrawn,
			backfilled: true,
			latest:     true,
			want:       []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
		},
		{
			name:       "backfilled withdrawn not latest",
			event:      ledger.EventWithdrawn,
			backfilled: true,
			latest:     false,
			want:       nil,
		},
		{
			name:       "ordinary withdrawn not latest",
			event:      ledger.EventWithdrawn,
			backfilled: false,
			latest:     false,
			want:       []lookupWant{{event: recipients.EventUnitEnded, recipients: []session.SessionID{10}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{
				Kind: ledger.ChangeEvent,
				By:   30,
				Data: mustJSON(ledger.EventData{Event: tc.event, Backfilled: tc.backfilled}),
			}
			facts := recipients.Facts{
				Item:   unit,
				Event:  &ledger.EventRecord{Event: tc.event, Backfilled: tc.backfilled},
				Latest: tc.latest,
			}
			checkLookup(t, recipients.FromLedger(c, facts), tc.want...)
		})
	}
}

// TestLookupCurrentRoles_REQNotice019_REQNotice002 checks notifications use the item's current owner, assignee and unit dispatch state rather than earlier roles.
func TestLookupCurrentRoles_REQNotice019_REQNotice002(t *testing.T) {
	t.Parallel()
	t.Run("unit landed notifies current assignee", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{Kind: ledger.ChangeEvent, By: 30, Data: mustJSON(ledger.EventData{Event: ledger.EventLanded})}
		facts := recipients.Facts{
			Item:  &ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Owner: 11, Assignee: 22},
			Event: &ledger.EventRecord{Event: ledger.EventLanded},
		}
		checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
			event: recipients.EventUnitLanded, recipients: []session.SessionID{22},
		})
	})
	t.Run("dependency notifies current dispatched assignee", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{
			Kind: ledger.ChangeDependencyMet,
			Data: mustJSON(ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12}),
		}
		facts := recipients.Facts{
			Item: &ledger.Item{ID: 15, Kind: ledger.KindUnit, Owner: 11, Assignee: 22, Dispatched: true},
		}
		checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
			event: recipients.EventDependencyMet, recipients: []session.SessionID{22},
		})
	})
	t.Run("dependency work item uses unit dispatch state", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{
			Kind: ledger.ChangeDependencyMet,
			Data: mustJSON(ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12}),
		}
		for _, tc := range []struct {
			name       string
			dispatched bool
			want       session.SessionID
		}{
			{name: "dispatched", dispatched: true, want: 22},
			{name: "not dispatched", dispatched: false, want: 11},
		} {
			t.Run(tc.name, func(t *testing.T) {
				facts := recipients.Facts{
					Item: &ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Owner: 11, Assignee: 22, Dispatched: tc.dispatched},
				}
				checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
					event: recipients.EventDependencyMet, recipients: []session.SessionID{tc.want},
				})
			})
		}
	})
	t.Run("pending resolved notifies current owner and assignee", func(t *testing.T) {
		t.Parallel()
		c := ledger.Change{Kind: ledger.ChangePendingResolved, By: 30}
		facts := recipients.Facts{
			Item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 11, Assignee: 22},
			Pending: &ledger.Pending{ID: 5, Item: 12, RaisedBy: 30},
		}
		checkLookup(t, recipients.FromLedger(c, facts), lookupWant{
			event: recipients.EventPendingResolved, recipients: []session.SessionID{11, 22},
		})
	})
}

// TestLookupRecipientNormalization_REQNotice012_REQNotice018 checks recipient lists are ascending, deduplicated and free of empty sessions, and repeat calls return the same result.
func TestLookupRecipientNormalization_REQNotice012_REQNotice018(t *testing.T) {
	t.Parallel()
	c := ledger.Change{Kind: ledger.ChangePendingResolved}
	facts := recipients.Facts{
		Item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 9, Assignee: 3},
		Pending: &ledger.Pending{ID: 5, Item: 12},
	}
	first := recipients.FromLedger(c, facts)
	second := recipients.FromLedger(c, facts)
	checkLookup(t, first, lookupWant{
		event: recipients.EventPendingResolved, recipients: []session.SessionID{3, 9},
	})
	checkLookup(t, second, lookupWant{
		event: recipients.EventPendingResolved, recipients: []session.SessionID{3, 9},
	})

	dupFacts := recipients.Facts{
		Item:    &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 4, Assignee: 4},
		Pending: &ledger.Pending{ID: 5, Item: 12},
	}
	checkLookup(t, recipients.FromLedger(c, dupFacts), lookupWant{
		event: recipients.EventPendingResolved, recipients: []session.SessionID{4},
	})
}

// TestLookupDecodePanics checks malformed, null and incomplete Data panics for changes that decode it, while empty comment and CI fields still notify and unknown kinds return no results.
func TestLookupDecodePanics(t *testing.T) {
	t.Parallel()
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Owner: 10, Assignee: 20}
	eventFacts := recipients.Facts{Item: unit, Event: &ledger.EventRecord{Event: ledger.EventLanded}, Latest: true}
	dependencyFacts := recipients.Facts{Item: unit, Cause: &ledger.Item{ID: 11, Kind: ledger.KindUnit}}
	ciFacts := recipients.Facts{Owners: []session.SessionID{10}}
	cases := []struct {
		name string
		call func()
	}{
		{
			name: "malformed event data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeEvent, Data: json.RawMessage(`{`)}, eventFacts)
			},
		},
		{
			name: "empty event data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeEvent}, eventFacts)
			},
		},
		{
			name: "null event data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeEvent, Data: json.RawMessage(`null`)}, eventFacts)
			},
		},
		{
			name: "event data with empty event name",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeEvent, Data: json.RawMessage(`{}`)}, eventFacts)
			},
		},
		{
			name: "malformed dependency-met data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeDependencyMet, Data: json.RawMessage(`{`)}, dependencyFacts)
			},
		},
		{
			name: "malformed dependency-unmet data",
			call: func() {
				recipients.FromLedger(ledger.Change{
					Kind: ledger.ChangeDependencyUnmet,
					Data: json.RawMessage(`{"step": 1}`),
				}, dependencyFacts)
			},
		},
		{
			name: "null dependency-met data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeDependencyMet, Data: json.RawMessage(`null`)}, dependencyFacts)
			},
		},
		{
			name: "null dependency-unmet data",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeDependencyUnmet, Data: json.RawMessage(`null`)}, dependencyFacts)
			},
		},
		{
			name: "dependency data with empty step",
			call: func() {
				recipients.FromLedger(ledger.Change{Kind: ledger.ChangeDependencyMet, Data: json.RawMessage(`{}`)}, dependencyFacts)
			},
		},
		{
			name: "malformed issue comment data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeIssueComment, Data: json.RawMessage(`{`)}, recipients.Facts{Item: unit})
			},
		},
		{
			name: "null issue comment data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeIssueComment, Data: json.RawMessage(`null`)}, recipients.Facts{Item: unit})
			},
		},
		{
			name: "malformed target-ci-failed data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeTargetCIFailed, Data: json.RawMessage(`{`)}, ciFacts)
			},
		},
		{
			name: "null target-ci-failed data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeTargetCIFailed, Data: json.RawMessage(`null`)}, ciFacts)
			},
		},
		{
			name: "malformed target-ci-recovered data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeTargetCIRecovered, Data: json.RawMessage(`{`)}, ciFacts)
			},
		},
		{
			name: "null target-ci-recovered data",
			call: func() {
				recipients.FromExternal(external.Change{Kind: external.ChangeTargetCIRecovered, Data: json.RawMessage(`null`)}, ciFacts)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !panics(tc.call) {
				t.Fatalf("%s did not panic", tc.name)
			}
		})
	}

	t.Run("empty comment and CI data still notify", func(t *testing.T) {
		t.Parallel()
		checkLookup(t, recipients.FromExternal(external.Change{
			Kind: external.ChangeIssueComment,
			Data: json.RawMessage(`{}`),
		}, recipients.Facts{Item: unit}), lookupWant{
			event: recipients.EventIssueComment, recipients: []session.SessionID{10},
		})
		checkLookup(t, recipients.FromExternal(external.Change{
			Kind: external.ChangeTargetCIFailed,
			Data: json.RawMessage(`{}`),
		}, ciFacts), lookupWant{
			event: recipients.EventTargetCIFailed, recipients: []session.SessionID{10},
		})
		checkLookup(t, recipients.FromExternal(external.Change{
			Kind: external.ChangeTargetCIRecovered,
			Data: json.RawMessage(`{}`),
		}, ciFacts), lookupWant{
			event: recipients.EventTargetCIRecovered, recipients: []session.SessionID{10},
		})
	})

	t.Run("unknown kinds return empty without decoding", func(t *testing.T) {
		t.Parallel()
		checkLookup(t, recipients.FromLedger(ledger.Change{
			Kind: "unknown",
			Data: json.RawMessage(`{`),
		}, recipients.Facts{}))
		checkLookup(t, recipients.FromExternal(external.Change{
			Kind: "unknown",
			Data: json.RawMessage(`{`),
		}, recipients.Facts{}))
	})
}

// TestLookupDependencyMissingCausePanics checks a dependency change with CausedByEvent and no Cause panics naming the missing fact.
func TestLookupDependencyMissingCausePanics(t *testing.T) {
	t.Parallel()
	c := ledger.Change{
		Kind: ledger.ChangeDependencyMet,
		Data: mustJSON(ledger.DependencyData{
			Step:          ledger.StepStart,
			CausedByItem:  12,
			CausedByEvent: ledger.EventLanded,
		}),
	}
	facts := recipients.Facts{Item: &ledger.Item{ID: 15, Kind: ledger.KindUnit, Owner: 10}}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		recipients.FromLedger(c, facts)
	}()
	if recovered == nil {
		t.Fatal("dependency change with CausedByEvent and nil Cause did not panic")
	}
	if !strings.Contains(fmt.Sprint(recovered), "Cause") {
		t.Fatalf("panic message %q does not name the missing Cause fact", recovered)
	}
}

// TestLookupWaitLoadStarted_REQNotice077 checks a load wait notifies the item
// owner with the item, registrar and reason, omits the registrar when it is
// the owner, and ignores other kinds.
func TestLookupWaitLoadStarted_REQNotice077(t *testing.T) {
	t.Parallel()
	unit := &ledger.Item{
		ID: 15, Kind: ledger.KindUnit, Title: "Use default on truncation",
		Issue: 41, Owner: 10, Assignee: 20,
	}
	project := external.Project{ID: 2, Name: "example/app", Target: "main"}
	cases := []struct {
		name string
		kind string
		by   session.SessionID
		wait *ledger.Wait
		want []lookupWant
		text string
	}{
		{
			name: "load wait notifies item owner",
			kind: ledger.WaitLoad,
			by:   20,
			wait: &ledger.Wait{
				ID: 12, Item: unit.ID, Kind: ledger.WaitLoad,
				Reason: "1m load 34 on 16 cores\nsecond line", StartedBy: 20,
			},
			want: []lookupWant{{event: recipients.EventWaitLoadStarted, recipients: []session.SessionID{10}}},
			text: "Unit 15 (example/app#41 Use default on truncation) is waiting for local load\n" +
				"Wait 12\n" +
				"Registered by: engineer-1\n" +
				"Reason: 1m load 34 on 16 cores second line",
		},
		{
			name: "load wait with host load adds the load line",
			kind: ledger.WaitLoad,
			by:   20,
			wait: &ledger.Wait{
				ID: 12, Item: unit.ID, Kind: ledger.WaitLoad,
				Reason: "1m load 13.20 on 128 CPUs, 92% of memory available", StartedBy: 20,
				HostLoad: &hostload.Sample{Load1: 13.2, CPUs: 128, MemAvailableRatio: 0.92},
			},
			want: []lookupWant{{event: recipients.EventWaitLoadStarted, recipients: []session.SessionID{10}}},
			text: "Unit 15 (example/app#41 Use default on truncation) is waiting for local load\n" +
				"Wait 12\n" +
				"Registered by: engineer-1\n" +
				"Reason: 1m load 13.20 on 128 CPUs, 92% of memory available\n" +
				"Load at registration: 13.20 on 128 CPUs, 92% of memory available",
		},
		{
			name: "owner registering own load wait yields no result",
			kind: ledger.WaitLoad,
			by:   10,
			wait: &ledger.Wait{
				ID: 12, Item: unit.ID, Kind: ledger.WaitLoad,
				Reason: "1m load 34 on 16 cores", StartedBy: 10,
			},
			want: nil,
		},
		{
			name: "other wait kinds yield no result",
			kind: ledger.WaitExternal,
			by:   20,
			wait: &ledger.Wait{
				ID: 12, Item: unit.ID, Kind: ledger.WaitExternal,
				Reason: "waiting on upstream", StartedBy: 20,
			},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := ledger.Change{
				Kind: ledger.ChangeWaitStarted,
				By:   tc.by,
				Data: mustJSON(ledger.WaitStartedData{Kind: tc.kind}),
			}
			facts := recipients.Facts{
				Item:          unit,
				Project:       project,
				Wait:          tc.wait,
				WaitStartedBy: "engineer-1",
			}
			got := recipients.FromLedger(c, facts)
			checkLookup(t, got, tc.want...)
			if tc.text != "" && len(got) == 1 && got[0].Text != tc.text {
				t.Errorf("text mismatch\n got: %q\nwant: %q", got[0].Text, tc.text)
			}
		})
	}
}

func panics(fn func()) (panicked bool) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	fn()
	return false
}
