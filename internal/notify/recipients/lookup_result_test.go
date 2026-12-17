package recipients_test

import (
	"slices"
	"testing"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

const lookupResultCommit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

func checkLookupResults(t *testing.T, got, want []recipients.Result) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil result slice, want %+v", want)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].Event != want[i].Event {
			t.Errorf("result %d event = %q, want %q", i, got[i].Event, want[i].Event)
		}
		if !slices.Equal(got[i].Recipients, want[i].Recipients) {
			t.Errorf("result %d (%s) recipients = %v, want %v", i, got[i].Event, got[i].Recipients, want[i].Recipients)
		}
		if got[i].Text != want[i].Text {
			t.Errorf("result %d (%s) text mismatch\n got: %q\nwant: %q", i, got[i].Event, got[i].Text, want[i].Text)
		}
	}
}

// TestLookupResult_REQNotice002_REQNotice003_REQNotice004_REQNotice006_REQNotice007_REQNotice009_REQNotice016 checks every notification event from change to full Result including recipients and body.
func TestLookupResult_REQNotice002_REQNotice003_REQNotice004_REQNotice006_REQNotice007_REQNotice009_REQNotice016(t *testing.T) {
	t.Parallel()
	project := external.Project{Name: "example/app", Target: "main"}
	unitWithParent := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	unitWithoutParent := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Record landing event", Issue: 40}
	task := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "Delivery notice", Issue: 50, Owner: 101}

	cases := []struct {
		name string
		run  func() []recipients.Result
		want []recipients.Result
	}{
		{
			name: "dependency-met",
			run: func() []recipients.Result {
				c := ledger.Change{
					Kind: ledger.ChangeDependencyMet,
					Data: mustJSON(ledger.DependencyData{
						Step:          ledger.StepStart,
						CausedByItem:  12,
						CausedByEvent: ledger.EventLanded,
					}),
				}
				return recipients.FromLedger(c, recipients.Facts{
					Item:         waiting,
					Cause:        cause,
					CauseProject: project,
					Project:      project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventDependencyMet,
				Recipients: []session.SessionID{101},
				Text: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are all satisfied\n" +
					"Cause: Unit 12 (example/app#40 Record landing event) Landed",
			}},
		},
		{
			name: "dependency-unmet",
			run: func() []recipients.Result {
				c := ledger.Change{
					Kind: ledger.ChangeDependencyUnmet,
					Data: mustJSON(ledger.DependencyData{
						Step:         ledger.StepBoard,
						CausedByItem: 12,
					}),
				}
				return recipients.FromLedger(c, recipients.Facts{
					Item:    waiting,
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventDependencyUnmet,
				Recipients: []session.SessionID{101},
				Text: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are no longer satisfied\n" +
					"Cause: dependency changed",
			}},
		},
		{
			name: "unit-landed",
			run: func() []recipients.Result {
				c := ledger.Change{
					Kind: ledger.ChangeEvent,
					By:   30,
					Data: mustJSON(ledger.EventData{Event: ledger.EventLanded}),
				}
				return recipients.FromLedger(c, recipients.Facts{
					Item:    unitWithParent,
					Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: lookupResultCommit},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventUnitLanded,
				Recipients: []session.SessionID{102},
				Text:       "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
			}},
		},
		{
			name: "task-units-ended",
			run: func() []recipients.Result {
				c := ledger.Change{Kind: ledger.ChangeChildrenEnded, By: 101}
				return recipients.FromLedger(c, recipients.Facts{
					Item:    task,
					Summary: "6 units, 5 landed, 1 withdrawn",
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventTaskUnitsEnded,
				Recipients: []session.SessionID{101},
				Text:       "all units of Task 9 (example/app#50 Delivery notice) have ended\n6 units, 5 landed, 1 withdrawn",
			}},
		},
		{
			name: "unit-ended",
			run: func() []recipients.Result {
				c := ledger.Change{
					Kind: ledger.ChangeEvent,
					By:   30,
					Data: mustJSON(ledger.EventData{Event: ledger.EventWithdrawn}),
				}
				return recipients.FromLedger(c, recipients.Facts{
					Item:    unitWithoutParent,
					Event:   &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "plan no longer needed"},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventUnitEnded,
				Recipients: []session.SessionID{101},
				Text:       "Unit 12 (example/app#41 Use default on truncation) ended: Withdrawn\nReason: plan no longer needed",
			}},
		},
		{
			name: "issue-comment",
			run: func() []recipients.Result {
				c := external.Change{
					Kind: external.ChangeIssueComment,
					Data: mustJSON(external.IssueCommentData{
						Issue:     41,
						CommentID: 9001,
						Author:    "user-a",
						Body:      "Check edge cases",
						URL:       "https://github.com/example/app/issues/41#issuecomment-9",
					}),
				}
				return recipients.FromExternal(c, recipients.Facts{
					Item:    unitWithoutParent,
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventIssueComment,
				Recipients: []session.SessionID{101},
				Text: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
					"Author: user-a\n" +
					"Link: https://github.com/example/app/issues/41#issuecomment-9\n" +
					"Comment: Check edge cases",
			}},
		},
		{
			name: "pending-resolved",
			run: func() []recipients.Result {
				c := ledger.Change{Kind: ledger.ChangePendingResolved, By: 30}
				return recipients.FromLedger(c, recipients.Facts{
					Item: unitWithoutParent,
					Pending: &ledger.Pending{
						ID:         5,
						Item:       12,
						Question:   "Deploy to the test environment?",
						Resolution: "Deploy to the test environment",
					},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventPendingResolved,
				Recipients: []session.SessionID{101, 102},
				Text:       "Pending item 5 has a resolution: Deploy to the test environment?\nResolution: Deploy to the test environment",
			}},
		},
		{
			name: "target-ci-failed",
			run: func() []recipients.Result {
				c := external.Change{
					Kind: external.ChangeTargetCIFailed,
					Data: mustJSON(external.TargetCIFailedData{
						Commit: lookupResultCommit,
						Failed: []string{"build", "test"},
						URL:    "https://github.com/example/app/actions/runs/123",
					}),
				}
				return recipients.FromExternal(c, recipients.Facts{
					Owners:  []session.SessionID{102, 101},
					Unit:    unitWithParent,
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventTargetCIFailed,
				Recipients: []session.SessionID{101, 102},
				Text: "Target branch main CI failed\n" +
					"Commit a1b2c3d, in Unit 12 (example/app#41 Use default on truncation)\n" +
					"Failed checks: build, test\n" +
					"Link: https://github.com/example/app/actions/runs/123",
			}},
		},
		{
			name: "target-ci-recovered",
			run: func() []recipients.Result {
				c := external.Change{
					Kind: external.ChangeTargetCIRecovered,
					Data: mustJSON(external.TargetCIRecoveredData{Commit: lookupResultCommit}),
				}
				return recipients.FromExternal(c, recipients.Facts{
					Owners:  []session.SessionID{101},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventTargetCIRecovered,
				Recipients: []session.SessionID{101},
				Text:       "Target branch main CI recovered\nCommit a1b2c3d",
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLookupResults(t, tc.run(), tc.want)
		})
	}
}
