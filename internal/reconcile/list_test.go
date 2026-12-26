package reconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var listBase = time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)

func listTestTell(t *testing.T, roles ...rules.Role) string {
	t.Helper()
	raw, err := encodeTell(roles)
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	return raw
}

func listTestBasis(t *testing.T, text string, tips ...string) string {
	t.Helper()
	raw, err := encodeBasis(text, tips)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	return raw
}

func listTestRow(t *testing.T, kind Kind, key string, since time.Time) anomalyRow {
	t.Helper()
	return anomalyRow{
		ProjectID: 1,
		Kind:      kind,
		Key:       key,
		Since:     since,
		Text:      "text",
		Tell:      listTestTell(t, rules.RoleOwner),
		Basis:     listTestBasis(t, ""),
	}
}

func listTestTimePtr(value time.Time) *time.Time {
	return &value
}

func listTestStringPtr(value string) *string {
	return &value
}

func listTestCand(kind Kind, key string, item ledger.ItemID, text, basis string, grace bool, tell []rules.Role, tips []string, sources ...external.Source) candidate {
	return candidate{
		candidateKey: candidateKey{Kind: kind, Key: key},
		Project:      1,
		Item:         item,
		Tell:         tell,
		Basis:        basis,
		Tips:         tips,
		Text:         text,
		Sources:      sources,
		Grace:        grace,
	}
}

func listTestSignatures(actions []listAction) []string {
	out := make([]string, 0, len(actions))
	for _, action := range actions {
		switch action.Action {
		case listKeep:
			out = append(out, fmt.Sprintf("keep:%d", action.Row.ID))
		case listUpdate:
			out = append(out, fmt.Sprintf("update:%d:%s:%s", action.Row.ID, action.Candidate.Key, action.Candidate.Text))
		case listRaise:
			out = append(out, fmt.Sprintf("raise:%d:%s:%s", action.Row.ID, action.Candidate.Key, action.Candidate.Text))
		case listClear:
			out = append(out, fmt.Sprintf("clear:%d", action.Row.ID))
		case listDelete:
			out = append(out, fmt.Sprintf("delete:%d", action.Row.ID))
		case listCreateWatch:
			out = append(out, fmt.Sprintf("watch:%s:%s:%s:%s", action.Candidate.Kind, action.Candidate.Key, action.Candidate.Text, action.Candidate.Basis))
		case listCreateRaise:
			out = append(out, fmt.Sprintf("create:%s:%s:%s:%s", action.Candidate.Kind, action.Candidate.Key, action.Candidate.Text, action.Candidate.Basis))
		default:
			out = append(out, fmt.Sprintf("unknown:%d", int(action.Action)))
		}
	}
	return out
}

func listTestFindAction(t *testing.T, actions []listAction, rowID AnomalyID) listAction {
	t.Helper()
	for _, action := range actions {
		if action.Row.ID == rowID && action.Action != listCreateWatch && action.Action != listCreateRaise {
			return action
		}
	}
	t.Fatalf("no action for row %d in %v", rowID, listTestSignatures(actions))
	return listAction{}
}

// TestListCompareTable checks the comparison table and its supplementary
// rules against hand-built rows and judgements.
func TestListCompareTable(t *testing.T) {
	t.Parallel()

	now := listBase.Add(10 * time.Minute)
	grace := 10 * time.Minute
	owner := []rules.Role{rules.RoleOwner}
	late := listTestRow(t, KindIssueClosedEarly, "k1", now.Add(-20*time.Minute))
	late.ID = 1

	cases := []struct {
		name string
		in   listInput
		want []string
	}{
		{
			name: "new without grace raises",
			in: listInput{
				Now: now, Grace: grace,
				Result: judgement{Found: []candidate{
					listTestCand(KindOverdue, "rule/o", 1, "a", "b", false, owner, nil),
				}},
			},
			want: []string{"create:overdue:rule/o:a:b"},
		},
		{
			name: "new with grace watches",
			in: listInput{
				Now: now, Grace: grace,
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "a", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"watch:issue-closed-early:k1:a:b"},
		},
		{
			name: "new with zero grace raises",
			in: listInput{
				Now: now, Grace: 0,
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "a", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"create:issue-closed-early:k1:a:b"},
		},
		{
			name: "new in scope raises without grace",
			in: listInput{
				Now: now, Grace: grace,
				Scope: map[ledger.ItemID]bool{1: true},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "a", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"create:issue-closed-early:k1:a:b"},
		},
		{
			name: "new with gap ending after now does not raise",
			in: listInput{
				Now: now, Grace: 0, LatestGapTo: now.Add(time.Minute),
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "a", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"watch:issue-closed-early:k1:a:b"},
		},
		{
			name: "watching at exact grace raises",
			in: listInput{
				Now: now, Grace: grace, Rows: []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"raise:1:k1:new"},
		},
		{
			name: "watching before grace updates",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Since = now.Add(-grace + time.Nanosecond)
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"update:1:k1:new"},
		},
		{
			name: "watching matched deletes",
			in: listInput{
				Now: now, Grace: grace, Rows: []anomalyRow{late},
			},
			want: []string{"delete:1"},
		},
		{
			name: "watching frozen key keeps",
			in: listInput{
				Now: now, Grace: grace, Rows: []anomalyRow{late},
				Result: judgement{
					Found:  []candidate{listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub)},
					Frozen: []candidateKey{{Kind: KindIssueClosedEarly, Key: "k1"}},
				},
			},
			want: []string{"keep:1"},
		},
		{
			name: "current mismatch updates",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"update:1:k1:new"},
		},
		{
			name: "current matched clears",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					return row
				}()},
			},
			want: []string{"clear:1"},
		},
		{
			name: "current frozen kind keeps",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					return row
				}()},
				Result: judgement{Frozen: []candidateKey{{Kind: KindIssueClosedEarly}}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed unchanged basis keeps",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b", "c1"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "changed", "b", true, owner, []string{"c1"}, external.SourceGitHub),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed text basis changed clears and creates watching",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "newbasis", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"clear:1", "watch:issue-closed-early:k1:new:newbasis"},
		},
		{
			name: "dismissed basis changed without grace creates raised",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindOverdue
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindOverdue, "k1", 1, "new", "newbasis", false, owner, nil),
				}},
			},
			want: []string{"clear:1", "create:overdue:k1:new:newbasis"},
		},
		{
			name: "dismissed added tip re-raises",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindCommitsAfterSubmit
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b", "c1"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindCommitsAfterSubmit, "k1", 1, "new", "b", true, owner, []string{"c1", "c2"}, external.SourceRemote),
				}},
			},
			want: []string{"clear:1", "watch:commits-after-submit:k1:new:b"},
		},
		{
			name: "dismissed abbreviated tip of same commit keeps",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindCommitsAfterSubmit
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b", "abcdef1234567890"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindCommitsAfterSubmit, "k1", 1, "new", "b", true, owner, []string{"abcdef1"}, external.SourceRemote),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed fewer tips keeps",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindCommitsAfterSubmit
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b", "c1", "c2"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindCommitsAfterSubmit, "k1", 1, "new", "b", true, owner, []string{"c1"}, external.SourceRemote),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed empty basis never changes",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindPreviousMismatch
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindPreviousMismatch, "k1", 1, "new", "", false, owner, []string{"x"}),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed branch missing matched clears",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindBranchMissing
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b"))
					return row
				}()},
			},
			want: []string{"clear:1"},
		},
		{
			name: "dismissed other kind matched keeps",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindIssueLeftOpen
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "b"))
					return row
				}()},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed at equal now skips row and candidate",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now)
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "newbasis", false, owner, nil),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed after now skips row and candidate",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "newbasis", false, owner, nil),
				}},
			},
			want: []string{"keep:1"},
		},
		{
			name: "dismissed before now is processed",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-time.Nanosecond))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "newbasis", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"clear:1", "watch:issue-closed-early:k1:new:newbasis"},
		},
		{
			name: "scope ignores outside rows and candidates",
			in: listInput{
				Now: now, Grace: grace,
				Scope: map[ledger.ItemID]bool{2: true},
				Rows: []anomalyRow{
					func() anomalyRow {
						row := listTestRow(t, KindIssueClosedEarly, "a", now.Add(-time.Hour))
						row.ID = 1
						row.ItemID = itemIDPointer(1)
						row.RaisedAt = listTestTimePtr(now.Add(-time.Minute))
						return row
					}(),
					func() anomalyRow {
						row := listTestRow(t, KindIssueClosedEarly, "b", now.Add(-time.Hour))
						row.ID = 2
						row.ItemID = itemIDPointer(2)
						row.RaisedAt = listTestTimePtr(now.Add(-time.Minute))
						return row
					}(),
					func() anomalyRow {
						row := listTestRow(t, KindIssueClosedEarly, "c", now.Add(-time.Hour))
						row.ID = 3
						return row
					}(),
				},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "a", 1, "new", "b", true, owner, nil, external.SourceGitHub),
					listTestCand(KindIssueClosedEarly, "new", 1, "new", "b", true, owner, nil, external.SourceGitHub),
					listTestCand(KindIssueClosedEarly, "c", 0, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"keep:1", "clear:2", "keep:3"},
		},
		{
			name: "scope watching raises without grace",
			in: listInput{
				Now: now, Grace: grace,
				Scope: map[ledger.ItemID]bool{2: true},
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.ItemID = itemIDPointer(2)
					row.Since = now
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 2, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"raise:1:k1:new"},
		},
		{
			name: "scope dismissed basis changed creates raised",
			in: listInput{
				Now: now, Grace: grace,
				Scope: map[ledger.ItemID]bool{2: true},
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.ItemID = itemIDPointer(2)
					row.RaisedAt = listTestTimePtr(now.Add(-15 * time.Minute))
					row.DismissedAt = listTestTimePtr(now.Add(-5 * time.Minute))
					row.DismissedBasis = listTestStringPtr(listTestBasis(t, "old"))
					return row
				}()},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 2, "new", "newbasis", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"clear:1", "create:issue-closed-early:k1:new:newbasis"},
		},
		{
			name: "frozen whole kind leaves kind unchanged",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{
					func() anomalyRow {
						row := listTestRow(t, KindIssueClosedEarly, "a", now.Add(-time.Hour))
						row.ID = 1
						row.RaisedAt = listTestTimePtr(now.Add(-time.Minute))
						return row
					}(),
					func() anomalyRow {
						row := listTestRow(t, KindRefLeftBehind, "b", now.Add(-time.Hour))
						row.ID = 2
						row.RaisedAt = listTestTimePtr(now.Add(-time.Minute))
						return row
					}(),
				},
				Result: judgement{
					Found:  []candidate{listTestCand(KindIssueClosedEarly, "new", 1, "new", "b", false, owner, nil)},
					Frozen: []candidateKey{{Kind: KindIssueClosedEarly}},
				},
			},
			want: []string{"keep:1", "clear:2"},
		},
		{
			name: "frozen key without row blocks create",
			in: listInput{
				Now: now, Grace: grace,
				Result: judgement{
					Found:  []candidate{listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", false, owner, nil)},
					Frozen: []candidateKey{{Kind: KindIssueClosedEarly, Key: "k1"}},
				},
			},
			want: []string{},
		},
		{
			name: "frozen key of another kind does not block create",
			in: listInput{
				Now: now, Grace: grace,
				Result: judgement{
					Found:  []candidate{listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", false, owner, nil)},
					Frozen: []candidateKey{{Kind: KindIssueLeftOpen, Key: "k1"}},
				},
			},
			want: []string{"create:issue-closed-early:k1:new:b"},
		},
		{
			name: "gap ending inside grace restarts grace",
			in: listInput{
				Now: now, Grace: grace, LatestGapTo: now.Add(-5 * time.Minute),
				Rows: []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"update:1:k1:new"},
		},
		{
			name: "gap ending exactly grace ago raises",
			in: listInput{
				Now: now, Grace: grace, LatestGapTo: now.Add(-grace),
				Rows: []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"raise:1:k1:new"},
		},
		{
			name: "source recovery inside grace restarts grace",
			in: listInput{
				Now: now, Grace: grace,
				Outages: []external.Outage{{Source: external.SourceGitHub, From: now.Add(-30 * time.Minute), To: now.Add(-5 * time.Minute)}},
				Rows:    []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"update:1:k1:new"},
		},
		{
			name: "source recovery for unused source is ignored",
			in: listInput{
				Now: now, Grace: grace,
				Outages: []external.Outage{
					{Source: external.SourceGitHub, From: now.Add(-30 * time.Minute), To: now.Add(-15 * time.Minute)},
					{Source: external.SourceRemote, From: now.Add(-30 * time.Minute), To: now.Add(-2 * time.Minute)},
				},
				Rows: []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"raise:1:k1:new"},
		},
		{
			name: "gap ending after now blocks zero grace raise",
			in: listInput{
				Now: now, Grace: 0, LatestGapTo: now.Add(time.Minute),
				Rows: []anomalyRow{late},
				Result: judgement{Found: []candidate{
					listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, owner, nil, external.SourceGitHub),
				}},
			},
			want: []string{"update:1:k1:new"},
		},
		{
			name: "cleared row is ignored and candidate creates new",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.ClearedAt = listTestTimePtr(now.Add(-time.Minute))
					return row
				}()},
				Result: judgement{Found: []candidate{listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", false, owner, nil)}},
			},
			want: []string{"keep:1", "create:issue-closed-early:k1:new:b"},
		},
		{
			name: "match uses kind and key",
			in: listInput{
				Now: now, Grace: grace,
				Rows: []anomalyRow{func() anomalyRow {
					row := late
					row.Kind = KindIssueClosedEarly
					row.RaisedAt = listTestTimePtr(now.Add(-time.Minute))
					return row
				}()},
				Result: judgement{Found: []candidate{listTestCand(KindIssueLeftOpen, "k1", 1, "new", "b", false, owner, nil)}},
			},
			want: []string{"clear:1", "create:issue-left-open:k1:new:b"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actions, err := compareList(tc.in)
			if err != nil {
				t.Fatalf("compareList: %v", err)
			}
			got := listTestSignatures(actions)
			if !slices.Equal(got, tc.want) {
				t.Errorf("actions = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("raise sets raised at now and keeps candidate fields", func(t *testing.T) {
		t.Parallel()
		cand := listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", true, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, []string{"tip"}, external.SourceGitHub)
		row := late
		row.RaisedAt = nil
		row.Since = now.Add(-grace)
		actions, err := compareList(listInput{
			Now: now, Grace: grace, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		action := listTestFindAction(t, actions, 1)
		if action.Action != listRaise {
			t.Fatalf("action = %v, want raise", action.Action)
		}
		if !action.RaisedAt.Equal(now) {
			t.Errorf("RaisedAt = %v, want %v", action.RaisedAt, now)
		}
		if !slices.Equal(action.Candidate.Tell, cand.Tell) || action.Candidate.Text != cand.Text || action.Candidate.Basis != cand.Basis || !slices.Equal(action.Candidate.Tips, cand.Tips) {
			t.Errorf("candidate = %+v, want %+v", action.Candidate, cand)
		}
	})

	t.Run("create raised marks now and create watching leaves zero", func(t *testing.T) {
		t.Parallel()
		raised := listTestCand(KindOverdue, "o", 1, "a", "b", false, owner, nil)
		watching := listTestCand(KindIssueClosedEarly, "w", 2, "a", "b", true, owner, nil, external.SourceGitHub)
		actions, err := compareList(listInput{
			Now: now, Grace: grace,
			Result: judgement{Found: []candidate{raised, watching}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 2 {
			t.Fatalf("got %d actions, want 2: %v", len(actions), listTestSignatures(actions))
		}
		if actions[0].Action != listCreateRaise || !actions[0].RaisedAt.Equal(now) {
			t.Errorf("first action = %+v, want create raise at now", actions[0])
		}
		if actions[1].Action != listCreateWatch || !actions[1].RaisedAt.IsZero() {
			t.Errorf("second action = %+v, want create watch with zero raised", actions[1])
		}
	})

	t.Run("invalid stored dismissed basis returns error", func(t *testing.T) {
		t.Parallel()
		row := late
		row.RaisedAt = listTestTimePtr(now.Add(-time.Hour))
		row.DismissedAt = listTestTimePtr(now.Add(-time.Minute))
		row.DismissedBasis = listTestStringPtr("not-json")
		_, err := compareList(listInput{
			Now: now, Grace: grace, Rows: []anomalyRow{row},
			Result: judgement{Found: []candidate{listTestCand(KindIssueClosedEarly, "k1", 1, "new", "b", false, owner, nil)}},
		})
		if err == nil {
			t.Fatal("compareList returned nil error for invalid dismissed basis")
		}
	})
}

// TestListDuplicateFound checks that a duplicate in-scope candidate key is
// reported with its kind and key, and that apply leaves the list unchanged
// both when no row and when an existing row has that key.
func TestListDuplicateFound(t *testing.T) {
	t.Parallel()

	now := listBase.Add(10 * time.Minute)
	owner := []rules.Role{rules.RoleOwner}
	first := listTestCand(KindIssueClosedEarly, "dup/key", 1, "first", "b", true, owner, []string{"c1"}, external.SourceGitHub)
	second := listTestCand(KindIssueClosedEarly, "dup/key", 1, "second", "b2", true, []rules.Role{rules.RoleAssignee}, []string{"c2"}, external.SourceGitHub)

	t.Run("compareList", func(t *testing.T) {
		t.Parallel()
		_, err := compareList(listInput{Now: now, Grace: 10 * time.Minute, Result: judgement{Found: []candidate{first, second}}})
		if err == nil {
			t.Fatal("compareList returned nil error for duplicate candidate key")
		}
		if !strings.Contains(err.Error(), string(KindIssueClosedEarly)) || !strings.Contains(err.Error(), "dup/key") {
			t.Errorf("compareList error = %q, want it to name kind %s and key dup/key", err, KindIssueClosedEarly)
		}
	})

	t.Run("apply with no row", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		svc := listTestService(db, newFakeExternal(), listTestDefaultLedger(), 10*time.Minute)
		err := listTestApplyError(t, db, svc, checked{
			Project: 1, Now: now,
			Result: judgement{Found: []candidate{first, second}},
		})
		if err == nil {
			t.Fatal("apply returned nil error for duplicate candidate key")
		}
		if !strings.Contains(err.Error(), string(KindIssueClosedEarly)) || !strings.Contains(err.Error(), "dup/key") {
			t.Errorf("apply error = %q, want it to name kind %s and key dup/key", err, KindIssueClosedEarly)
		}
		if rows := listTestAllRows(t, db); len(rows) != 0 {
			t.Errorf("rows after duplicate candidate = %+v, want list unchanged", rows)
		}
	})

	t.Run("apply with existing row", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		svc := listTestService(db, newFakeExternal(), listTestDefaultLedger(), 10*time.Minute)
		existing := listTestInsert(t, db, anomalyRow{
			ProjectID: 1, Kind: KindIssueClosedEarly, Key: "dup/key", ItemID: itemIDPointer(1),
			Since: listBase, Text: "original", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "old"),
			RaisedAt: listTestTimePtr(listBase.Add(time.Minute)),
		})
		err := listTestApplyError(t, db, svc, checked{
			Project: 1, Now: now,
			Result: judgement{Found: []candidate{first, second}},
		})
		if err == nil {
			t.Fatal("apply returned nil error for duplicate candidate key")
		}
		if !strings.Contains(err.Error(), string(KindIssueClosedEarly)) || !strings.Contains(err.Error(), "dup/key") {
			t.Errorf("apply error = %q, want it to name kind %s and key dup/key", err, KindIssueClosedEarly)
		}
		rows := listTestAllRows(t, db)
		if len(rows) != 1 {
			t.Fatalf("rows after duplicate candidate = %+v, want unchanged single row", rows)
		}
		got := rows[0]
		if got.ID != existing.ID || got.Text != existing.Text || got.Tell != existing.Tell || got.Basis != existing.Basis ||
			!got.Since.Equal(existing.Since) || got.RaisedAt == nil || !got.RaisedAt.Equal(*existing.RaisedAt) ||
			got.ClearedAt != nil || got.DismissedAt != nil {
			t.Errorf("row after duplicate candidate = %+v, want unchanged from %+v", got, existing)
		}
	})
}

func listTestDefaultLedger() *fakeLedger {
	led := newFakeLedger()
	for _, item := range []ledger.Item{
		{ID: 1, Owner: 7, Assignee: 3},
		{ID: 2, Owner: 8, Assignee: 3},
		{ID: 3, Owner: 9, Assignee: 4},
	} {
		led.putItem(item)
	}
	led.putOwners(1, 7, 8, 9)
	return led
}

func listTestService(db *gorm.DB, ext external.Service, led ledger.Service, grace time.Duration) *service {
	return newService(db, ext, led, newFakeSessions(), Options{Grace: grace, Interval: time.Minute})
}

func listTestApply(t *testing.T, db *gorm.DB, svc *service, c checked) []Anomaly {
	t.Helper()
	var out []Anomaly
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		out, err = svc.apply(tx, c)
		return err
	})
	if err != nil {
		t.Fatalf("apply at %v: %v", c.Now, err)
	}
	return out
}

func listTestInsert(t *testing.T, db *gorm.DB, row anomalyRow) anomalyRow {
	t.Helper()
	if row.Tell == "" {
		row.Tell = listTestTell(t, rules.RoleOwner)
	}
	if row.Basis == "" {
		row.Basis = listTestBasis(t, "")
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert anomaly %+v: %v", row, err)
	}
	return row
}

func listTestAllRows(t *testing.T, db *gorm.DB) []anomalyRow {
	t.Helper()
	var rows []anomalyRow
	if err := db.Model(&anomalyRow{}).Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load anomalies: %v", err)
	}
	return rows
}

func listTestLiveRows(rows []anomalyRow) []anomalyRow {
	out := make([]anomalyRow, 0, len(rows))
	for _, row := range rows {
		if row.ClearedAt == nil {
			out = append(out, row)
		}
	}
	return out
}

func listTestRowByID(t *testing.T, rows []anomalyRow, id AnomalyID) anomalyRow {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("no anomaly row with ID %d in %v", id, listTestRowIDs(rows))
	return anomalyRow{}
}

func listTestRowIDs(rows []anomalyRow) []AnomalyID {
	ids := make([]AnomalyID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func listTestAnomalyIDs(anomalies []Anomaly) []AnomalyID {
	ids := make([]AnomalyID, 0, len(anomalies))
	for _, anomaly := range anomalies {
		ids = append(ids, anomaly.ID)
	}
	return ids
}

func listTestMarkNotified(t *testing.T, db *gorm.DB, svc *service, ids []AnomalyID, at time.Time) {
	t.Helper()
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		return svc.markNotified(tx, ids, at)
	})
	if err != nil {
		t.Fatalf("markNotified: %v", err)
	}
}

// TestListApplyNewAndNotify checks creation, notification once, persistence
// over a day, and updating an existing current row.
func TestListApplyNewAndNotify(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	ext := newFakeExternal()
	svc := listTestService(db, ext, led, 10*time.Minute)
	now := listBase.Add(time.Minute)
	owner := []rules.Role{rules.RoleOwner, rules.RoleAssignee}

	cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "first", "b1", false, owner, nil)
	toNotify := listTestApply(t, db, svc, checked{
		Project: 1, Now: now,
		Result: judgement{Found: []candidate{cand}},
	})
	if len(toNotify) != 1 {
		t.Fatalf("got %d notifications, want 1", len(toNotify))
	}
	first := toNotify[0]
	if first.ID == 0 || first.Kind != KindIssueClosedEarly || first.Text != "first" || !first.Since.Equal(now) || first.Item == nil || *first.Item != 1 {
		t.Errorf("anomaly = %+v, want new current anomaly for item 1", first)
	}
	if !slices.Equal(first.Recipients, []session.SessionID{3, 7}) {
		t.Errorf("recipients = %v, want [3 7]", first.Recipients)
	}
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 {
		t.Fatalf("live rows = %d, want 1", len(rows))
	}
	if rows[0].ID != first.ID || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) || rows[0].NotifiedAt != nil {
		t.Errorf("stored row = %+v, want raised at %v and not yet notified", rows[0], now)
	}

	listTestMarkNotified(t, db, svc, []AnomalyID{first.ID}, now)
	rows = listTestAllRows(t, db)
	if rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
		t.Fatalf("NotifiedAt = %v, want %v", rows[0].NotifiedAt, now)
	}

	later := now.Add(24 * time.Hour)
	updated := cand
	updated.Text = "second"
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: later,
		Result: judgement{Found: []candidate{updated}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("notifications after a day = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 {
		t.Fatalf("live rows after a day = %d, want 1", len(rows))
	}
	if rows[0].ID != first.ID || rows[0].Text != "second" || !rows[0].Since.Equal(now) || rows[0].NotifiedAt == nil {
		t.Errorf("row after a day = %+v, want same ID and since, updated text", rows[0])
	}
}

// TestListApplyGraceDeleteAndRecreate checks the watching state, grace
// boundaries, deletion of matched watching rows, clearing, and new IDs on
// reappearance.
func TestListApplyGraceDeleteAndRecreate(t *testing.T) {
	t.Parallel()

	t.Run("grace update raise clear recreate", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		start := listBase
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "t1", "b1", true, []rules.Role{rules.RoleAssignee}, nil, external.SourceGitHub)

		if got := listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{cand}}}); len(got) != 0 {
			t.Fatalf("watching notified %v, want none", listTestAnomalyIDs(got))
		}
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 {
			t.Fatalf("live rows = %d, want 1", len(rows))
		}
		firstID := rows[0].ID
		if rows[0].RaisedAt != nil || rows[0].NotifiedAt != nil || !rows[0].Since.Equal(start) {
			t.Fatalf("watching row = %+v, want nil raised and notified", rows[0])
		}

		updated := cand
		updated.Text = "t2"
		updated.Basis = "b2"
		updated.Tell = []rules.Role{rules.RoleOwner}
		listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(5 * time.Minute), Result: judgement{Found: []candidate{updated}}})
		rows = listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 || rows[0].ID != firstID || rows[0].RaisedAt != nil || !rows[0].Since.Equal(start) {
			t.Fatalf("watching row after update = %+v, want same row still watching since %v", rows[0], start)
		}
		if rows[0].Text != "t2" || rows[0].Basis != listTestBasis(t, "b2") || rows[0].Tell != listTestTell(t, rules.RoleOwner) {
			t.Errorf("watching row text/basis/tell = %q/%q/%q, want updated", rows[0].Text, rows[0].Basis, rows[0].Tell)
		}

		raisedCand := updated
		raisedCand.Tell = []rules.Role{rules.RoleAssignee}
		toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(10 * time.Minute), Result: judgement{Found: []candidate{raisedCand}}})
		if len(toNotify) != 1 || toNotify[0].ID != firstID || !slices.Equal(toNotify[0].Recipients, []session.SessionID{3}) {
			t.Fatalf("toNotify = %+v, want ID %d to assignee", toNotify, firstID)
		}
		rows = listTestLiveRows(listTestAllRows(t, db))
		if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(start.Add(10*time.Minute)) || !rows[0].Since.Equal(start) {
			t.Errorf("raised row = %+v, want raised at +10m and since %v", rows[0], start)
		}
		listTestMarkNotified(t, db, svc, []AnomalyID{firstID}, start.Add(10*time.Minute))

		clearAt := start.Add(11 * time.Minute)
		listTestApply(t, db, svc, checked{Project: 1, Now: clearAt})
		rows = listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 0 {
			t.Fatalf("live rows after match = %v, want none", listTestRowIDs(rows))
		}
		all := listTestAllRows(t, db)
		if len(all) != 1 || all[0].ClearedAt == nil || !all[0].ClearedAt.Equal(clearAt) {
			t.Fatalf("cleared rows = %+v, want original row cleared at %v", all, clearAt)
		}

		newAt := start.Add(12 * time.Minute)
		listTestApply(t, db, svc, checked{Project: 1, Now: newAt, Result: judgement{Found: []candidate{updated}}})
		rows = listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 || rows[0].ID <= firstID {
			t.Fatalf("recreated row = %+v, want new ID greater than %d", rows, firstID)
		}
		if rows[0].RaisedAt != nil || !rows[0].Since.Equal(newAt) || rows[0].ClearedAt != nil {
			t.Errorf("recreated row = %+v, want new watching row since %v", rows[0], newAt)
		}
	})

	t.Run("watching matched is deleted and recreated with new id", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "t", "b", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		start := listBase

		listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{cand}}})
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 {
			t.Fatalf("live rows = %d, want 1", len(rows))
		}
		firstID := rows[0].ID
		listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(time.Minute)})
		if all := listTestAllRows(t, db); len(all) != 0 {
			t.Fatalf("rows after watching matched = %+v, want hard deleted", all)
		}
		listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(2 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		rows = listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 || rows[0].ID <= firstID {
			t.Fatalf("recreated watching row = %+v, want new ID greater than %d", rows, firstID)
		}
	})
}

// TestListApplyEmptyRecipients checks that current anomalies without
// recipients are returned every time until a recipient appears and they are
// marked notified.
func TestListApplyEmptyRecipients(t *testing.T) {
	t.Parallel()

	t.Run("item anomaly", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 1})
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		now := listBase
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "first", "b", false, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, nil)

		got := listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || len(got[0].Recipients) != 0 {
			t.Fatalf("toNotify = %+v, want one anomaly with no recipients", got)
		}
		got = listTestApply(t, db, svc, checked{Project: 1, Now: now.Add(time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || got[0].ID != 1 || len(got[0].Recipients) != 0 {
			t.Fatalf("toNotify next check = %+v, want same anomaly with no recipients", got)
		}

		led.putItem(ledger.Item{ID: 1, Owner: 7, Assignee: 3})
		got = listTestApply(t, db, svc, checked{Project: 1, Now: now.Add(2 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || !slices.Equal(got[0].Recipients, []session.SessionID{3, 7}) {
			t.Fatalf("toNotify after owner set = %+v, want recipients [3 7]", got)
		}
		listTestMarkNotified(t, db, svc, []AnomalyID{got[0].ID}, now.Add(2*time.Minute))
		got = listTestApply(t, db, svc, checked{Project: 1, Now: now.Add(3 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 0 {
			t.Fatalf("toNotify after mark = %v, want none", listTestAnomalyIDs(got))
		}
	})

	t.Run("project anomaly", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := newFakeLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		cand := listTestCand(KindIssueUnrecorded, "issue/1", 0, "unrecorded", "b", false, []rules.Role{rules.RoleOwner}, nil)
		got := listTestApply(t, db, svc, checked{Project: 1, Now: listBase, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || len(got[0].Recipients) != 0 {
			t.Fatalf("toNotify with no project owners = %+v, want one empty-recipient anomaly", got)
		}
		led.putOwners(1, 9, 2)
		got = listTestApply(t, db, svc, checked{Project: 1, Now: listBase.Add(time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || !slices.Equal(got[0].Recipients, []session.SessionID{2, 9}) {
			t.Fatalf("toNotify after owners = %+v, want recipients [2 9]", got)
		}
	})
}

// TestListApplyDismissed checks every dismissed-row comparison outcome through
// the database.
func TestListApplyDismissed(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	now := base.Add(time.Hour)

	sameID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "same", ItemID: itemIDPointer(1),
		Since: base, Text: "old same", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "old"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(base.Add(time.Minute)),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "b1", "c1")),
	}).ID
	changedID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "changed", ItemID: itemIDPointer(1),
		Since: base, Text: "old changed", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "old"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(base.Add(time.Minute)),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "old")),
	}).ID
	branchID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindBranchMissing, Key: "branch", ItemID: itemIDPointer(2),
		Since: base, Text: "branch", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "branch"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(base.Add(time.Minute)),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "branch")),
	}).ID
	keepID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueReopened, Key: "keep", ItemID: itemIDPointer(2),
		Since: base, Text: "keep", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "keep"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(base.Add(time.Minute)),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "keep")),
	}).ID
	skipID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "skip", ItemID: itemIDPointer(3),
		Since: base, Text: "skip", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "skip"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(now),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "old-skip")),
	}).ID
	skipMatchID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "skipmatch", ItemID: itemIDPointer(3),
		Since: base, Text: "skipmatch", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "skipmatch"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(now),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "skipmatch")),
	}).ID

	found := []candidate{
		listTestCand(KindIssueLeftOpen, "same", 1, "new same", "b1", true, []rules.Role{rules.RoleOwner}, []string{"c1"}, external.SourceGitHub),
		listTestCand(KindIssueClosedEarly, "changed", 1, "new changed", "newbasis", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub),
		listTestCand(KindOverdue, "skip", 3, "new skip", "new-skip", false, []rules.Role{rules.RoleOwner}, nil),
	}
	toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: found}})
	rows := listTestAllRows(t, db)
	if row := listTestRowByID(t, rows, sameID); row.ClearedAt != nil || row.Text != "old same" || row.Basis != listTestBasis(t, "old") {
		t.Errorf("unchanged dismissed row = %+v, want unchanged fields and not cleared", row)
	}
	if row := listTestRowByID(t, rows, changedID); row.ClearedAt == nil || !row.ClearedAt.Equal(now) {
		t.Errorf("changed dismissed row cleared_at = %v, want %v", row.ClearedAt, now)
	}
	if row := listTestRowByID(t, rows, branchID); row.ClearedAt == nil || !row.ClearedAt.Equal(now) {
		t.Errorf("branch-missing dismissed row cleared_at = %v, want %v", row.ClearedAt, now)
	}
	if row := listTestRowByID(t, rows, keepID); row.ClearedAt != nil {
		t.Errorf("matched dismissed non-branch row was cleared: %+v", row)
	}
	if row := listTestRowByID(t, rows, skipID); row.ClearedAt != nil || row.DismissedAt == nil || !row.DismissedAt.Equal(now) {
		t.Errorf("dismissed-at-now row changed: %+v", row)
	}
	if row := listTestRowByID(t, rows, skipMatchID); row.ClearedAt != nil {
		t.Errorf("matched dismissed-at-now row was cleared: %+v", row)
	}

	live := listTestLiveRows(rows)
	if len(live) != 5 {
		t.Fatalf("live rows = %v, want 5", listTestRowIDs(live))
	}
	var created *anomalyRow
	for i := range live {
		if live[i].Kind == KindIssueClosedEarly && live[i].Key == "changed" {
			created = &live[i]
		}
	}
	if created == nil {
		t.Fatal("changed dismissed key did not create a new row")
	}
	if created.ID <= changedID || created.RaisedAt != nil || created.DismissedAt != nil || !created.Since.Equal(now) {
		t.Errorf("new row after changed basis = %+v, want new watching row", created)
	}
	if len(toNotify) != 0 {
		t.Errorf("toNotify = %v, want none for watching new row", listTestAnomalyIDs(toNotify))
	}
}

// TestListApplyScope checks immediate-check scope filtering for rows,
// candidates, grace and notifications.
func TestListApplyScope(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	now := base.Add(20 * time.Minute)
	raised := listTestTimePtr(base.Add(time.Minute))
	notified := listTestTimePtr(base.Add(2 * time.Minute))

	clearID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "a", ItemID: itemIDPointer(1),
		Since: base, Text: "a", Tell: listTestTell(t, rules.RoleAssignee), Basis: listTestBasis(t, "a"),
		RaisedAt: raised, NotifiedAt: notified,
	}).ID
	otherCurrent := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "b", ItemID: itemIDPointer(2),
		Since: base, Text: "b", Tell: listTestTell(t, rules.RoleAssignee), Basis: listTestBasis(t, "b"),
		RaisedAt: raised,
	}).ID
	projectCurrent := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "c", Since: base, Text: "c",
		Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "c"), RaisedAt: raised,
	}).ID
	deleteID := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "d", ItemID: itemIDPointer(1),
		Since: base, Text: "d", Tell: listTestTell(t, rules.RoleAssignee), Basis: listTestBasis(t, "d"),
	}).ID
	otherWatching := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "e", ItemID: itemIDPointer(2),
		Since: base, Text: "e", Tell: listTestTell(t, rules.RoleAssignee), Basis: listTestBasis(t, "e"),
	}).ID

	found := []candidate{
		listTestCand(KindIssueClosedEarly, "new", 1, "new in scope", "b", true, []rules.Role{rules.RoleAssignee}, nil, external.SourceGitHub),
		listTestCand(KindIssueClosedEarly, "b", 2, "outside", "b", true, []rules.Role{rules.RoleAssignee}, nil, external.SourceGitHub),
		listTestCand(KindIssueClosedEarly, "c", 0, "zero", "b", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub),
	}
	toNotify := listTestApply(t, db, svc, checked{
		Project: 1, Now: now, Scope: map[ledger.ItemID]bool{1: true},
		Result: judgement{Found: found},
	})

	rows := listTestAllRows(t, db)
	if row := listTestRowByID(t, rows, clearID); row.ClearedAt == nil || !row.ClearedAt.Equal(now) {
		t.Errorf("in-scope current matched row was not cleared: %+v", row)
	}
	if row := listTestRowByID(t, rows, otherCurrent); row.ClearedAt != nil || row.Text != "b" {
		t.Errorf("out-of-scope current row changed: %+v", row)
	}
	if row := listTestRowByID(t, rows, projectCurrent); row.ClearedAt != nil || row.Text != "c" {
		t.Errorf("item-zero current row changed: %+v", row)
	}
	if _, ok := listTestRowByIDOptional(rows, deleteID); ok {
		t.Errorf("in-scope matched watching row still exists")
	}
	if row := listTestRowByID(t, rows, otherWatching); row.ClearedAt != nil || row.Text != "e" {
		t.Errorf("out-of-scope watching row changed: %+v", row)
	}
	if len(toNotify) != 1 {
		t.Fatalf("toNotify = %v, want only in-scope new anomaly", listTestAnomalyIDs(toNotify))
	}
	if got := toNotify[0]; got.Kind != KindIssueClosedEarly || got.Text != "new in scope" || got.Item == nil || *got.Item != 1 {
		t.Errorf("toNotify anomaly = %+v, want new raised anomaly for item 1", got)
	}
	if !slices.Equal(toNotify[0].Recipients, []session.SessionID{3}) {
		t.Errorf("recipients = %v, want [3]", toNotify[0].Recipients)
	}
	if otherCurrent == toNotify[0].ID || projectCurrent == toNotify[0].ID {
		t.Errorf("toNotify leaked out-of-scope current row")
	}
}

func listTestRowByIDOptional(rows []anomalyRow, id AnomalyID) (anomalyRow, bool) {
	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}
	return anomalyRow{}, false
}

func listTestApplyError(t *testing.T, db *gorm.DB, svc *service, c checked) error {
	t.Helper()
	return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		_, err := svc.apply(tx, c)
		return err
	})
}

// TestListOutagesCall checks when apply queries outages, which since it
// passes, error propagation, and use of recovery times for grace.
func TestListOutagesCall(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	ext := newFakeExternal()
	svc := listTestService(db, ext, led, 10*time.Minute)
	start := listBase
	cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "first", "b", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)

	listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{cand}}})
	if len(ext.outageCalls) != 0 {
		t.Fatalf("Outages called %d times with no watching rows, want 0", len(ext.outageCalls))
	}

	next := start.Add(time.Minute)
	sentinel := errors.New("outages failed")
	ext.outagesFn = func(*gorm.DB, external.ProjectID, time.Time) ([]external.Outage, error) {
		return nil, sentinel
	}
	err := listTestApplyError(t, db, svc, checked{Project: 1, Now: next, Result: judgement{Found: []candidate{cand}}})
	if !errors.Is(err, sentinel) {
		t.Fatalf("apply error = %v, want %v", err, sentinel)
	}
	if len(ext.outageCalls) != 1 {
		t.Fatalf("Outages called %d times, want 1", len(ext.outageCalls))
	}
	call := ext.outageCalls[0]
	if call.Project != 1 || !call.Since.Equal(start) || call.Tx == nil {
		t.Errorf("Outages call = %+v, want project 1 since %v in apply transaction", call, start)
	}
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].Text != "first" || rows[0].RaisedAt != nil {
		t.Errorf("row after failed Outages = %+v, want unchanged watching row", rows)
	}

	ext.outagesFn = nil
	ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: start.Add(-time.Minute), To: start.Add(2 * time.Minute)})
	now := start.Add(11 * time.Minute)
	toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: []candidate{cand}}})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify one minute before recovery+grace = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].RaisedAt != nil || !rows[0].Since.Equal(start) {
		t.Fatalf("row one minute before recovery+grace = %+v, want still watching without raised_at", rows)
	}
	if len(ext.outageCalls) != 2 || !ext.outageCalls[1].Since.Equal(start) {
		t.Errorf("Outages calls = %+v, want second call with since %v", ext.outageCalls, start)
	}
	now = start.Add(12 * time.Minute)
	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: []candidate{cand}}})
	if len(toNotify) != 1 {
		t.Fatalf("toNotify at recovery+grace = %v, want one", listTestAnomalyIDs(toNotify))
	}
	if len(ext.outageCalls) != 3 || !ext.outageCalls[2].Since.Equal(start) {
		t.Errorf("Outages calls = %+v, want third call with since %v", ext.outageCalls, start)
	}
}

// TestListOutagesEarliestWatchingSince checks that apply passes the earliest
// watching since to Outages and that a recovery between two rows' since times
// restarts each row's grace separately.
func TestListOutagesEarliestWatchingSince(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	ext := newFakeExternal()
	svc := listTestService(db, ext, led, 20*time.Minute)
	start := listBase
	owner := []rules.Role{rules.RoleOwner}
	candA := listTestCand(KindIssueClosedEarly, "item/1", 1, "a", "b", true, owner, nil, external.SourceGitHub)
	candB := listTestCand(KindIssueClosedEarly, "item/2", 2, "b", "b", true, owner, nil, external.SourceGitHub)

	listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{candA}}})
	ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: start.Add(5 * time.Minute), To: start.Add(12 * time.Minute)})
	listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(20 * time.Minute), Result: judgement{Found: []candidate{candA, candB}}})

	toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(21 * time.Minute), Result: judgement{Found: []candidate{candA, candB}}})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify at 15:21 = %v, want none", listTestAnomalyIDs(toNotify))
	}
	if len(ext.outageCalls) != 2 || !ext.outageCalls[1].Since.Equal(start) {
		t.Fatalf("Outages calls = %+v, want second call with earliest watching since %v", ext.outageCalls, start)
	}
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 || rows[0].RaisedAt != nil || rows[1].RaisedAt != nil {
		t.Fatalf("rows at 15:21 = %+v, want two watching rows", rows)
	}

	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(31 * time.Minute), Result: judgement{Found: []candidate{candA, candB}}})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify at recovery+19m = %v, want none", listTestAnomalyIDs(toNotify))
	}
	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(32 * time.Minute), Result: judgement{Found: []candidate{candA, candB}}})
	if len(toNotify) != 1 || toNotify[0].ID != 1 {
		t.Fatalf("toNotify at recovery+20m = %+v, want only earlier row 1", toNotify)
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 2 {
		t.Fatalf("live rows at recovery+20m = %v, want two", listTestRowIDs(rows))
	}
	if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(start.Add(32*time.Minute)) {
		t.Errorf("earlier row raised_at = %v, want %v", rows[0].RaisedAt, start.Add(32*time.Minute))
	}
	if rows[1].RaisedAt != nil {
		t.Errorf("later row raised_at = %v, want nil until its own grace", rows[1].RaisedAt)
	}
}

// TestListToNotifyOrder checks that apply returns current unnotified rows
// ordered by Since then ID, including a row raised earlier with no recipients.
func TestListToNotifyOrder(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 1, Owner: 7, Assignee: 3})
	led.putItem(ledger.Item{ID: 2, Owner: 8})
	led.putItem(ledger.Item{ID: 3, Owner: 9})
	led.putItem(ledger.Item{ID: 4})
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase.Add(-10 * time.Minute)
	raised := listTestTimePtr(listBase)
	tellOwner := listTestTell(t, rules.RoleOwner)
	cases := []struct {
		key   string
		item  ledger.ItemID
		since time.Time
	}{
		{key: "a", item: 1, since: base.Add(4 * time.Minute)},
		{key: "b", item: 1, since: base.Add(time.Minute)},
		{key: "c", item: 2, since: base.Add(time.Minute)},
		{key: "d", item: 4, since: base.Add(3 * time.Minute)},
		{key: "e", item: 3, since: base.Add(2 * time.Minute)},
	}
	rowsByKey := make(map[string]anomalyRow)
	for _, tc := range cases {
		row := listTestInsert(t, db, anomalyRow{
			ProjectID: 1, Kind: KindIssueClosedEarly, Key: tc.key, ItemID: itemIDPointer(tc.item),
			Since: tc.since, Text: tc.key, Tell: tellOwner, Basis: listTestBasis(t, ""), RaisedAt: raised,
		})
		rowsByKey[tc.key] = row
	}

	found := make([]candidate, 0, len(cases))
	for _, tc := range cases {
		found = append(found, listTestCand(KindIssueClosedEarly, tc.key, tc.item, tc.key, "b", true,
			[]rules.Role{rules.RoleOwner}, nil, external.SourceGitHub))
	}
	toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: listBase.Add(5 * time.Minute), Result: judgement{Found: found}})
	wantIDs := []AnomalyID{
		rowsByKey["b"].ID,
		rowsByKey["c"].ID,
		rowsByKey["e"].ID,
		rowsByKey["d"].ID,
		rowsByKey["a"].ID,
	}
	gotIDs := listTestAnomalyIDs(toNotify)
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("toNotify IDs = %v, want %v ordered by since then ID", gotIDs, wantIDs)
	}
	if len(toNotify[3].Recipients) != 0 || toNotify[3].ID != rowsByKey["d"].ID {
		t.Errorf("no-recipient entry = %+v, want row d with empty recipients", toNotify[3])
	}
}

// TestListMarkNotified checks stamping notified_at once for selected rows.
func TestListMarkNotified(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	first := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "one", ItemID: itemIDPointer(1),
		Since: base, Text: "one", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "one"),
		RaisedAt: listTestTimePtr(base),
	})
	second := listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "two", ItemID: itemIDPointer(1),
		Since: base, Text: "two", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "two"),
		RaisedAt: listTestTimePtr(base),
	})
	at := base.Add(time.Minute)
	listTestMarkNotified(t, db, svc, []AnomalyID{first.ID}, at)
	listTestMarkNotified(t, db, svc, nil, at.Add(time.Minute))

	rows := listTestAllRows(t, db)
	if row := listTestRowByID(t, rows, first.ID); row.NotifiedAt == nil || !row.NotifiedAt.Equal(at) {
		t.Errorf("first notified_at = %v, want %v", row.NotifiedAt, at)
	}
	if row := listTestRowByID(t, rows, second.ID); row.NotifiedAt != nil {
		t.Errorf("second notified_at = %v, want nil", row.NotifiedAt)
	}
	listTestMarkNotified(t, db, svc, []AnomalyID{first.ID}, at.Add(time.Minute))
	rows = listTestAllRows(t, db)
	if row := listTestRowByID(t, rows, first.ID); row.NotifiedAt == nil || !row.NotifiedAt.Equal(at) {
		t.Errorf("first notified_at after second call = %v, want original %v", row.NotifiedAt, at)
	}
}

// TestListDismissedAt checks most recent dismissal times per candidate key,
// including cleared rows and all kinds.
func TestListDismissedAt(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	t1 := base.Add(time.Minute)
	t2 := base.Add(2 * time.Minute)
	t3 := base.Add(3 * time.Minute)
	t4 := base.Add(4 * time.Minute)

	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "one", ItemID: itemIDPointer(1),
		Since: base, Text: "old", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, ""),
		RaisedAt: listTestTimePtr(base), ClearedAt: listTestTimePtr(t2),
		DismissedAt: listTestTimePtr(t1), DismissedBasis: listTestStringPtr(listTestBasis(t, "")),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "one", ItemID: itemIDPointer(1),
		Since: base, Text: "new", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, ""),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(t3),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "")),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueLeftOpen, Key: "one", ItemID: itemIDPointer(1),
		Since: base, Text: "other kind", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, ""),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(t2),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "")),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "two", ItemID: itemIDPointer(1),
		Since: base, Text: "never dismissed", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, ""),
		RaisedAt: listTestTimePtr(base),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 2, Kind: KindIssueClosedEarly, Key: "one", ItemID: itemIDPointer(2),
		Since: base, Text: "other project", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, ""),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(t4),
		DismissedBasis: listTestStringPtr(listTestBasis(t, "")),
	})

	got, err := func() (map[candidateKey]time.Time, error) {
		var out map[candidateKey]time.Time
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var readErr error
			out, readErr = svc.dismissedAt(tx, 1)
			return readErr
		})
		return out, err
	}()
	if err != nil {
		t.Fatalf("dismissedAt: %v", err)
	}
	want := map[candidateKey]time.Time{
		{Kind: KindIssueClosedEarly, Key: "one"}: t3,
		{Kind: KindIssueLeftOpen, Key: "one"}:    t2,
	}
	if len(got) != len(want) {
		t.Fatalf("dismissedAt = %v, want %v", got, want)
	}
	for key, at := range want {
		if !got[key].Equal(at) {
			t.Errorf("dismissedAt[%v] = %v, want %v", key, got[key], at)
		}
	}
}

// TestListFlowItems checks that only current order and condition anomalies
// yield item IDs.
func TestListFlowItems(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	raised := listTestTimePtr(base.Add(time.Minute))
	dismissed := listTestTimePtr(base.Add(2 * time.Minute))
	cleared := listTestTimePtr(base.Add(3 * time.Minute))

	rows := []anomalyRow{
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "p1", ItemID: itemIDPointer(1), Since: base, Text: "p1", RaisedAt: raised},
		{ProjectID: 1, Kind: KindCommitMismatch, Key: "c2", ItemID: itemIDPointer(2), Since: base, Text: "c2", RaisedAt: raised},
		{ProjectID: 1, Kind: KindConditionUnmet, Key: "u1", ItemID: itemIDPointer(1), Since: base, Text: "u1", RaisedAt: raised},
		{ProjectID: 1, Kind: KindApprovalContentChanged, Key: "event/8", ItemID: itemIDPointer(8), Since: base, Text: "changed", RaisedAt: raised},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "watch", ItemID: itemIDPointer(3), Since: base, Text: "watch"},
		{ProjectID: 1, Kind: KindCommitMismatch, Key: "dismissed", ItemID: itemIDPointer(4), Since: base, Text: "dismissed", RaisedAt: raised, DismissedAt: dismissed, DismissedBasis: listTestStringPtr(listTestBasis(t, ""))},
		{ProjectID: 1, Kind: KindConditionUnmet, Key: "cleared", ItemID: itemIDPointer(5), Since: base, Text: "cleared", RaisedAt: raised, ClearedAt: cleared},
		{ProjectID: 1, Kind: KindOverdue, Key: "overdue", ItemID: itemIDPointer(6), Since: base, Text: "overdue", RaisedAt: raised},
		{ProjectID: 1, Kind: KindPreviousMismatch, Key: "noitem", Since: base, Text: "noitem", RaisedAt: raised},
		{ProjectID: 2, Kind: KindPreviousMismatch, Key: "other", ItemID: itemIDPointer(7), Since: base, Text: "other", RaisedAt: raised},
	}
	for _, row := range rows {
		listTestInsert(t, db, row)
	}

	got, err := func() (map[ledger.ItemID]bool, error) {
		var out map[ledger.ItemID]bool
		err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			var readErr error
			out, readErr = svc.flowItems(tx, 1)
			return readErr
		})
		return out, err
	}()
	if err != nil {
		t.Fatalf("flowItems: %v", err)
	}
	want := map[ledger.ItemID]bool{1: true, 2: true, 8: true}
	if len(got) != len(want) || !got[1] || !got[2] || !got[8] {
		t.Errorf("flowItems = %v, want %v", got, want)
	}
}

func listTestFaultModule(fault *dbtest.WriteFault) core.Module {
	return core.Module{
		Name:      "test-list-write-fault",
		Resources: []any{fault.Plugin()},
	}
}

// TestListApplyWriteFault checks that a failure in any apply write leaves the
// list unchanged.
func TestListApplyWriteFault(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	db := dbtest.Open(t, Module(Options{}), listTestFaultModule(fault))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	base := listBase
	now := base.Add(20 * time.Minute)
	oldBasis := listTestBasis(t, "old")

	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindIssueClosedEarly, Key: "clear", ItemID: itemIDPointer(1),
		Since: base, Text: "clear", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "clear"),
		RaisedAt: listTestTimePtr(base), NotifiedAt: listTestTimePtr(base.Add(time.Minute)),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindRefLeftBehind, Key: "delete", ItemID: itemIDPointer(2),
		Since: base, Text: "delete", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "delete"),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindCommitMismatch, Key: "update", ItemID: itemIDPointer(3),
		Since: base, Text: "update", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "update-old"),
		RaisedAt: listTestTimePtr(base), NotifiedAt: listTestTimePtr(base.Add(time.Minute)),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindBranchMissing, Key: "raise", ItemID: itemIDPointer(1),
		Since: base, Text: "raise", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "raise-old"),
	})
	listTestInsert(t, db, anomalyRow{
		ProjectID: 1, Kind: KindOverdue, Key: "dismissed", ItemID: itemIDPointer(2),
		Since: base, Text: "dismissed", Tell: listTestTell(t, rules.RoleOwner), Basis: listTestBasis(t, "dismissed-old"),
		RaisedAt: listTestTimePtr(base), DismissedAt: listTestTimePtr(base.Add(5 * time.Minute)),
		DismissedBasis: listTestStringPtr(oldBasis),
	})

	judgementResult := judgement{Found: []candidate{
		listTestCand(KindCommitMismatch, "update", 3, "updated", "update-new", false, []rules.Role{rules.RoleOwner}, nil),
		listTestCand(KindBranchMissing, "raise", 1, "raised", "raise-new", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub),
		listTestCand(KindOverdue, "dismissed", 2, "renewed", "dismissed-new", false, []rules.Role{rules.RoleOwner}, nil),
		listTestCand(KindDependencyNeverMet, "create", 1, "created", "create-new", false, []rules.Role{rules.RoleOwner}, nil),
	}}
	check := checked{Project: 1, Now: now, Result: judgementResult}

	dbtest.FailEachWrite(t, db, fault, func() error {
		return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
			_, err := svc.apply(tx, check)
			return err
		})
	})

	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 4 {
		t.Fatalf("live rows after successful apply = %d, want 4", len(rows))
	}
}

// TestListWalkthrough follows the design walkthrough line by line with
// handwritten judgements, checking the list and notifications at every step.
func TestListWalkthrough(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	led.putItem(ledger.Item{ID: 12, Owner: 7, Assignee: 3})
	led.putOwners(1, 7)
	ext := newFakeExternal()
	svc := listTestService(db, ext, led, 20*time.Minute)
	at := func(minute int) time.Time { return time.Date(2026, 1, 2, 15, minute, 0, 0, time.UTC) }
	atAfter := func(hour, minute int) time.Time {
		return time.Date(2026, 1, 2, hour, minute, 0, 0, time.UTC)
	}

	issueLeftOpen := func() candidate {
		return listTestCand(KindIssueLeftOpen, "item/12", 12, "Unit 12 issue is open", "last/50", true,
			[]rules.Role{rules.RoleAssignee}, nil, external.SourceGitHub)
	}
	refLeftBehind := listTestCand(KindRefLeftBehind, "item/12/branch", 12, "Unit 12 branch still exists", "last/50;branch", true,
		[]rules.Role{rules.RoleAssignee}, nil, external.SourceGitHub, external.SourceRemote, external.SourceClone)
	reopened := func(reopenedAt string) candidate {
		return listTestCand(KindIssueReopened, "item/12/reopened", 12, "issue reopened after Unit 12 ended",
			"last/50;reopened:"+reopenedAt, true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
	}

	// 15:01: both issue-left-open and ref-left-behind enter watching.
	toNotify := listTestApply(t, db, svc, checked{
		Project: 1, Now: at(1),
		Result: judgement{Found: []candidate{issueLeftOpen(), refLeftBehind}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("15:01 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 {
		t.Fatalf("15:01 live rows = %v, want IDs 1 and 2", listTestRowIDs(rows))
	}
	if rows[0].Kind != KindIssueLeftOpen || rows[0].Key != "item/12" || !rows[0].Since.Equal(at(1)) || rows[0].RaisedAt != nil {
		t.Errorf("15:01 first row = %+v, want watching issue-left-open since 15:01", rows[0])
	}
	if rows[1].Kind != KindRefLeftBehind || rows[1].Key != "item/12/branch" || !rows[1].Since.Equal(at(1)) || rows[1].RaisedAt != nil {
		t.Errorf("15:01 second row = %+v, want watching ref-left-behind since 15:01", rows[1])
	}

	// 15:06: branch deleted, ref-left-behind is deleted, issue-left-open stays watching.
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: at(6),
		Result: judgement{Found: []candidate{issueLeftOpen()}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("15:06 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	all := listTestAllRows(t, db)
	if len(all) != 1 || all[0].ID != 1 || all[0].RaisedAt != nil || !all[0].Since.Equal(at(1)) {
		t.Fatalf("15:06 rows = %+v, want only watching row 1 since 15:01", all)
	}

	// 15:21: issue open for twenty minutes, row 1 is raised and notified to the assignee.
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: at(21),
		Result: judgement{Found: []candidate{issueLeftOpen()}},
	})
	if len(toNotify) != 1 || toNotify[0].ID != 1 || !slices.Equal(toNotify[0].Recipients, []session.SessionID{3}) {
		t.Fatalf("15:21 toNotify = %+v, want ID 1 to engineer-1", toNotify)
	}
	listTestMarkNotified(t, db, svc, []AnomalyID{1}, at(21))
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(at(21)) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(at(21)) {
		t.Fatalf("15:21 row = %+v, want raised and notified at 15:21", rows)
	}

	// 15:32: GitHub unreadable since 15:30; external-unreadable is added and issue-left-open is frozen.
	outages := []external.Outage{{Source: external.SourceGitHub, From: at(30), Detail: "GitHub login expired"}}
	faults := serviceFaults(1, outages, "")
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: at(32),
		Result: judgement{
			Found:  faults,
			Frozen: []candidateKey{{Kind: KindIssueLeftOpen, Key: "item/12"}},
		},
	})
	if len(toNotify) != 1 || toNotify[0].ID != 3 || toNotify[0].Kind != KindExternalUnreadable || !slices.Equal(toNotify[0].Recipients, []session.SessionID{7}) {
		t.Fatalf("15:32 toNotify = %+v, want ID 3 to architect-a", toNotify)
	}
	listTestMarkNotified(t, db, svc, []AnomalyID{3}, at(32))
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 3 {
		t.Fatalf("15:32 live rows = %v, want IDs 1 and 3", listTestRowIDs(rows))
	}
	if rows[0].RaisedAt == nil || rows[0].NotifiedAt == nil || !rows[0].RaisedAt.Equal(at(21)) || rows[0].Text != issueLeftOpen().Text {
		t.Errorf("15:32 frozen row = %+v, want unchanged current row 1", rows[0])
	}
	if rows[1].Key != "github/2026-01-02T15:30:00Z" || rows[1].ItemID != nil || rows[1].RaisedAt == nil || !rows[1].RaisedAt.Equal(at(32)) || !strings.Contains(rows[1].Text, "GitHub") || !strings.Contains(rows[1].Text, "GitHub login expired") {
		t.Errorf("15:32 external-unreadable row = %+v, want open outage row", rows[1])
	}

	// 15:40: issue closed, still invisible; rows stay frozen.
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: at(40),
		Result: judgement{
			Found:  serviceFaults(1, outages, ""),
			Frozen: []candidateKey{{Kind: KindIssueLeftOpen, Key: "item/12"}},
		},
	})
	if len(toNotify) != 0 {
		t.Fatalf("15:40 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 3 || rows[0].RaisedAt == nil || rows[1].RaisedAt == nil {
		t.Fatalf("15:40 live rows = %+v, want unchanged rows 1 and 3", rows)
	}

	// 16:00: GitHub readable, issue is closed; both rows disappear.
	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: atAfter(16, 0)})
	if len(toNotify) != 0 {
		t.Fatalf("16:00 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	all = listTestAllRows(t, db)
	if len(all) != 2 || all[0].ClearedAt == nil || !all[0].ClearedAt.Equal(atAfter(16, 0)) || all[1].ClearedAt == nil || !all[1].ClearedAt.Equal(atAfter(16, 0)) {
		t.Fatalf("16:00 rows = %+v, want rows 1 and 3 cleared at 16:00", all)
	}
	if live := listTestLiveRows(all); len(live) != 0 {
		t.Fatalf("16:00 live rows = %v, want none", listTestRowIDs(live))
	}

	reopened31 := reopened("2026-01-02T16:30:00Z")

	// 16:31: issue reopened at 16:30; issue-reopened enters watching as row 4.
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: atAfter(16, 31),
		Result: judgement{Found: []candidate{reopened31}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("16:31 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].ID != 4 || rows[0].Kind != KindIssueReopened || !rows[0].Since.Equal(atAfter(16, 31)) || rows[0].RaisedAt != nil {
		t.Fatalf("16:31 live rows = %+v, want watching row 4 since 16:31", rows)
	}

	// 16:51: twenty minutes after reopening, row 4 is raised and notified to the owner.
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: atAfter(16, 51),
		Result: judgement{Found: []candidate{reopened31}},
	})
	if len(toNotify) != 1 || toNotify[0].ID != 4 || !slices.Equal(toNotify[0].Recipients, []session.SessionID{7}) {
		t.Fatalf("16:51 toNotify = %+v, want ID 4 to architect-a", toNotify)
	}
	listTestMarkNotified(t, db, svc, []AnomalyID{4}, atAfter(16, 51))

	// 17:00: architect-a dismisses the anomaly through dismiss; one decision
	// is recorded and the row keeps the current basis.
	rows = listTestAllRows(t, db)
	row4 := listTestRowByID(t, rows, 4)
	dismissedAt := atAfter(17, 0)
	by := session.SessionID(7)
	reason := "known issue, do not handle for now"
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		dismissed, gone, dismissErr := svc.dismiss(tx, by, []AnomalyID{4}, reason, dismissedAt)
		if dismissErr != nil {
			return dismissErr
		}
		if !slices.Equal(dismissed, []AnomalyID{4}) || len(gone) != 0 {
			return fmt.Errorf("dismiss returned dismissed=%v gone=%v, want [4] []", dismissed, gone)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("dismiss anomaly 4: %v", err)
	}
	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions after 17:00 dismiss, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 12, fmt.Sprintf("anomaly 4: %s", row4.Text), reason, by, dismissedAt)

	// 17:01 and 17:05: same basis keeps the dismissed row unchanged and silent.
	sameBasis := reopened31
	sameBasis.Text = "changed text"
	for _, at := range []time.Time{atAfter(17, 1), atAfter(17, 5)} {
		toNotify = listTestApply(t, db, svc, checked{
			Project: 1, Now: at,
			Result: judgement{Found: []candidate{sameBasis}},
		})
		if len(toNotify) != 0 {
			t.Fatalf("at %v toNotify = %v, want none", at, listTestAnomalyIDs(toNotify))
		}
	}
	if got := len(dismissTestDecisions(t, db)); got != 1 {
		t.Errorf("got %d decisions after silent checks, want 1", got)
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].ID != 4 || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissedAt) {
		t.Fatalf("after dismissed checks live rows = %+v, want dismissed row 4", rows)
	}
	if rows[0].Text != reopened31.Text || rows[0].Basis != row4.Basis || rows[0].ClearedAt != nil || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(atAfter(16, 51)) {
		t.Errorf("dismissed row = %+v, want unchanged text/basis and notified at 16:51", rows[0])
	}

	// 18:01: reopening time changed; row 4 disappears and row 5 starts watching.
	reopened18 := reopened("2026-01-02T18:00:00Z")
	reopened18.Text = "reopen"
	toNotify = listTestApply(t, db, svc, checked{
		Project: 1, Now: atAfter(18, 1),
		Result: judgement{Found: []candidate{reopened18}},
	})
	if len(toNotify) != 0 {
		t.Fatalf("18:01 toNotify = %v, want none", listTestAnomalyIDs(toNotify))
	}
	all = listTestAllRows(t, db)
	cleared4 := listTestRowByID(t, all, 4)
	if cleared4.ClearedAt == nil || !cleared4.ClearedAt.Equal(atAfter(18, 1)) || cleared4.DismissedAt == nil || !cleared4.DismissedAt.Equal(dismissedAt) {
		t.Errorf("18:01 row 4 = %+v, want cleared at 18:01 and still dismissed at 17:00", cleared4)
	}
	rows = listTestLiveRows(all)
	if len(rows) != 1 || rows[0].ID != 5 || rows[0].Kind != KindIssueReopened || rows[0].Key != "item/12/reopened" {
		t.Fatalf("18:01 live rows = %+v, want new row 5", rows)
	}
	if !rows[0].Since.Equal(atAfter(18, 1)) || rows[0].RaisedAt != nil || rows[0].Text != reopened18.Text || rows[0].Basis != listTestBasis(t, reopened18.Basis) {
		t.Errorf("18:01 row 5 = %+v, want watching row with new basis", rows[0])
	}
	if rows[0].ID <= 4 {
		t.Errorf("18:01 new row ID = %d, want greater than 4", rows[0].ID)
	}
}

// TestListDismissedAfterApplyUpdate checks that a current row updated by
// apply is dismissed with its latest basis and that the same candidate does
// not raise it again afterwards.
func TestListDismissedAfterApplyUpdate(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := listTestDefaultLedger()
	svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
	start := listBase
	owner := []rules.Role{rules.RoleOwner, rules.RoleAssignee}
	initial := listTestCand(KindCommitsAfterSubmit, "commits/item/1", 1, "first", "b1", true, owner, []string{"c1"}, external.SourceRemote, external.SourceClone)
	updated := listTestCand(KindCommitsAfterSubmit, "commits/item/1", 1, "second", "b2", true, owner, []string{"c1", "c2"}, external.SourceRemote, external.SourceClone)

	listTestApply(t, db, svc, checked{Project: 1, Now: start, Result: judgement{Found: []candidate{initial}}})
	toNotify := listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(10 * time.Minute), Result: judgement{Found: []candidate{updated}}})
	if len(toNotify) != 1 {
		t.Fatalf("toNotify at grace = %v, want one", listTestAnomalyIDs(toNotify))
	}
	rows := listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 {
		t.Fatalf("live rows after raise = %d, want 1", len(rows))
	}
	id := rows[0].ID
	listTestMarkNotified(t, db, svc, []AnomalyID{id}, start.Add(10*time.Minute))

	afterUpdate := listTestCand(KindCommitsAfterSubmit, "commits/item/1", 1, "third", "b3", true, []rules.Role{rules.RoleOwner}, []string{"c1", "c2", "c3"}, external.SourceRemote, external.SourceClone)
	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(11 * time.Minute), Result: judgement{Found: []candidate{afterUpdate}}})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify after update = %v, want none", listTestAnomalyIDs(toNotify))
	}
	rows = listTestLiveRows(listTestAllRows(t, db))
	if len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("live rows after update = %+v, want row %d", rows, id)
	}
	updatedRow := rows[0]
	wantBasis := listTestBasis(t, "b3", "c1", "c2", "c3")
	if updatedRow.Text != "third" || updatedRow.Basis != wantBasis || updatedRow.Tell != listTestTell(t, rules.RoleOwner) ||
		updatedRow.RaisedAt == nil || !updatedRow.RaisedAt.Equal(start.Add(10*time.Minute)) {
		t.Fatalf("updated row = %+v, want updated text, basis, tell and original raised_at", updatedRow)
	}

	dismissedAt := start.Add(12 * time.Minute)
	by := session.SessionID(9)
	reason := "already handled"
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		dismissed, gone, dismissErr := svc.dismiss(tx, by, []AnomalyID{id}, reason, dismissedAt)
		if dismissErr != nil {
			return dismissErr
		}
		if !slices.Equal(dismissed, []AnomalyID{id}) || len(gone) != 0 {
			return fmt.Errorf("dismiss returned dismissed=%v gone=%v, want [%d] []", dismissed, gone, id)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("dismiss updated row: %v", err)
	}
	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions after dismiss, want 1", len(decisions))
	}
	assertDismissTestDecision(t, decisions[0], 1, 1, fmt.Sprintf("anomaly %d: %s", id, updatedRow.Text), reason, by, dismissedAt)

	rows = listTestAllRows(t, db)
	if len(rows) != 1 || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissedAt) ||
		rows[0].DismissedBasis == nil || *rows[0].DismissedBasis != updatedRow.Basis {
		t.Fatalf("dismissed row = %+v, want dismissed_at %v and dismissed_basis %q", rows, dismissedAt, updatedRow.Basis)
	}

	toNotify = listTestApply(t, db, svc, checked{Project: 1, Now: start.Add(13 * time.Minute), Result: judgement{Found: []candidate{afterUpdate}}})
	if len(toNotify) != 0 {
		t.Fatalf("toNotify with same candidate after dismiss = %v, want none", listTestAnomalyIDs(toNotify))
	}
	if got := len(dismissTestDecisions(t, db)); got != 1 {
		t.Errorf("got %d decisions after repeat check, want 1", got)
	}
	rows = listTestAllRows(t, db)
	if len(rows) != 1 || rows[0].ClearedAt != nil || rows[0].DismissedAt == nil || !rows[0].DismissedAt.Equal(dismissedAt) ||
		rows[0].Basis != updatedRow.Basis || rows[0].Text != updatedRow.Text {
		t.Errorf("row after same candidate = %+v, want unchanged dismissed row", rows)
	}
}

type listRandomStats struct {
	createdWatching        int
	createdRaised          int
	raisedWatching         int
	updatedWatching        int
	updatedCurrent         int
	deletedWatching        int
	clearedCurrent         int
	dismissedChanged       int
	dismissedKeep          int
	dismissedAbsentKept    int
	dismissedBranchCleared int
	keptCleared            int
	skippedEqual           int
	skippedAfter           int
	frozenRow              int
	frozenCandidate        int
	suppressedCandidate    int
	outOfScopeRow          int
	scopeIgnoredCandidate  int
	futureOutageSteps      int
	futureGapSteps         int
}

type listRandomBasis struct {
	Basis string
	Tips  []string
}

type listRandomModelRow struct {
	ID             AnomalyID
	ProjectID      external.ProjectID
	Kind           Kind
	Key            string
	Item           ledger.ItemID
	Since          time.Time
	Text           string
	Tell           []rules.Role
	Basis          string
	Tips           []string
	RaisedAt       *time.Time
	NotifiedAt     *time.Time
	DismissedAt    *time.Time
	DismissedBasis *listRandomBasis
	ClearedAt      *time.Time
}

type listRandomRowState int

const (
	listRandomStateCleared listRandomRowState = iota
	listRandomStateSkipped
	listRandomStateOutOfScope
	listRandomStateFrozen
	listRandomStateWatching
	listRandomStateCurrent
	listRandomStateDismissed
)

type listRandomMatch int

const (
	listRandomMatchAbsent listRandomMatch = iota
	listRandomMatchPresent
	listRandomMatchChanged
	listRandomMatchDue
)

type listRandomOutcome int

const (
	listRandomOutcomeKeep listRandomOutcome = iota
	listRandomOutcomeKeepSuppress
	listRandomOutcomeDelete
	listRandomOutcomeClear
	listRandomOutcomeUpdate
	listRandomOutcomeRaise
	listRandomOutcomeDismissedAbsent
	listRandomOutcomeClearAndCreate
)

type listRandomTransition struct {
	outcome  listRandomOutcome
	matched  bool
	suppress bool
}

type listRandomTransitionKey struct {
	state listRandomRowState
	match listRandomMatch
}

// listRandomTransitions is keyed by the stored row state and the matched
// judgement outcome in the design comparison table and its supplementary
// rules.
var listRandomTransitions = map[listRandomTransitionKey]listRandomTransition{
	{listRandomStateCleared, listRandomMatchAbsent}:     {outcome: listRandomOutcomeKeep},
	{listRandomStateCleared, listRandomMatchPresent}:    {outcome: listRandomOutcomeKeep},
	{listRandomStateSkipped, listRandomMatchAbsent}:     {outcome: listRandomOutcomeKeepSuppress, suppress: true},
	{listRandomStateSkipped, listRandomMatchPresent}:    {outcome: listRandomOutcomeKeepSuppress, suppress: true},
	{listRandomStateOutOfScope, listRandomMatchAbsent}:  {outcome: listRandomOutcomeKeep},
	{listRandomStateOutOfScope, listRandomMatchPresent}: {outcome: listRandomOutcomeKeep},
	{listRandomStateFrozen, listRandomMatchAbsent}:      {outcome: listRandomOutcomeKeepSuppress, suppress: true},
	{listRandomStateFrozen, listRandomMatchPresent}:     {outcome: listRandomOutcomeKeepSuppress, suppress: true},
	{listRandomStateWatching, listRandomMatchAbsent}:    {outcome: listRandomOutcomeDelete},
	{listRandomStateWatching, listRandomMatchPresent}:   {outcome: listRandomOutcomeUpdate, matched: true},
	{listRandomStateWatching, listRandomMatchDue}:       {outcome: listRandomOutcomeRaise, matched: true},
	{listRandomStateCurrent, listRandomMatchAbsent}:     {outcome: listRandomOutcomeClear},
	{listRandomStateCurrent, listRandomMatchPresent}:    {outcome: listRandomOutcomeUpdate, matched: true},
	{listRandomStateDismissed, listRandomMatchAbsent}:   {outcome: listRandomOutcomeDismissedAbsent},
	{listRandomStateDismissed, listRandomMatchPresent}:  {outcome: listRandomOutcomeKeep, matched: true},
	{listRandomStateDismissed, listRandomMatchChanged}:  {outcome: listRandomOutcomeClearAndCreate, matched: true},
}

type listRandomIdentity struct {
	kind    Kind
	key     string
	item    ledger.ItemID
	grace   bool
	bases   []string
	tips    [][]string
	tell    []rules.Role
	sources []external.Source
}

func listRandomIdentities() []listRandomIdentity {
	return []listRandomIdentity{
		{kind: KindIssueClosedEarly, key: "issue/1", item: 1, grace: true, bases: []string{"A", "B"}, tell: []rules.Role{rules.RoleOwner}, sources: []external.Source{external.SourceGitHub}},
		{kind: KindIssueLeftOpen, key: "issue/2", item: 2, grace: true, bases: []string{"A", "B"}, tell: []rules.Role{rules.RoleAssignee}, sources: []external.Source{external.SourceGitHub}},
		{kind: KindBranchMissing, key: "item/3/branch", item: 3, grace: true, bases: []string{"A", "B"}, tell: []rules.Role{rules.RoleAssignee}, sources: []external.Source{external.SourceRemote, external.SourceClone}},
		{kind: KindOverdue, key: "rule/overdue/1", item: 1, grace: false, bases: []string{"from/1", "from/2"}, tell: []rules.Role{rules.RoleOwner}, sources: []external.Source{external.SourceRemote}},
		{kind: KindPreviousMismatch, key: "event/9", item: 1, grace: false, bases: []string{""}, tell: []rules.Role{rules.RoleOwner}},
		{kind: KindCommitsAfterSubmit, key: "commits/item/1", item: 1, grace: true, bases: []string{"base"}, tips: [][]string{{"c1"}, {"c1", "c2"}, {"c2"}, nil}, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, sources: []external.Source{external.SourceRemote, external.SourceClone}},
		{kind: KindIssueUnrecorded, key: "issue/0", item: 0, grace: false, bases: []string{"A", "B"}, tell: []rules.Role{rules.RoleOwner}},
	}
}

func listRandomCand(id listRandomIdentity, r *rand.Rand, basisOverride string) candidate {
	basis := basisOverride
	if basis == "" {
		basis = id.bases[r.Intn(len(id.bases))]
	}
	var tips []string
	if len(id.tips) > 0 {
		tips = id.tips[r.Intn(len(id.tips))]
	}
	text := "text0"
	if r.Intn(2) == 0 {
		text = "text1"
	}
	return candidate{
		candidateKey: candidateKey{Kind: id.kind, Key: id.key},
		Project:      1,
		Item:         id.item,
		Tell:         id.tell,
		Basis:        basis,
		Tips:         tips,
		Text:         text,
		Sources:      id.sources,
		Grace:        id.grace,
	}
}

func listRandomFoundText(found []candidate) string {
	parts := make([]string, 0, len(found))
	for _, cand := range found {
		parts = append(parts, fmt.Sprintf("%s/%s=%s%s@%s", cand.Kind, cand.Key, cand.Basis, slicesToString(cand.Tips), cand.Text))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func slicesToString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return "+" + strings.Join(values, "+")
}

func listRandomFrozenText(frozen []candidateKey) string {
	parts := make([]string, 0, len(frozen))
	for _, key := range frozen {
		parts = append(parts, string(key.Kind)+"/"+key.Key)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func listRandomOutagesText(outages []external.Outage) string {
	parts := make([]string, 0, len(outages))
	for _, outage := range outages {
		to := "open"
		if !outage.To.IsZero() {
			to = outage.To.UTC().Format(time.RFC3339)
		}
		parts = append(parts, fmt.Sprintf("%s:%s->%s", outage.Source, outage.From.UTC().Format(time.RFC3339), to))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func listRandomTimePtr(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func listRandomDecodeRawBasis(raw string) (listRandomBasis, error) {
	var decoded struct {
		Basis string   `json:"basis"`
		Tips  []string `json:"tips"`
	}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return listRandomBasis{}, err
	}
	if decoded.Tips == nil {
		decoded.Tips = []string{}
	}
	return listRandomBasis{Basis: decoded.Basis, Tips: decoded.Tips}, nil
}

func listRandomModelRowFromActual(row anomalyRow) (listRandomModelRow, error) {
	var tell []rules.Role
	if err := json.Unmarshal([]byte(row.Tell), &tell); err != nil {
		return listRandomModelRow{}, fmt.Errorf("anomaly %d tell %q: %w", row.ID, row.Tell, err)
	}
	if tell == nil {
		tell = []rules.Role{}
	}
	basis, err := listRandomDecodeRawBasis(row.Basis)
	if err != nil {
		return listRandomModelRow{}, fmt.Errorf("anomaly %d basis %q: %w", row.ID, row.Basis, err)
	}
	model := listRandomModelRow{
		ID: row.ID, ProjectID: row.ProjectID, Kind: row.Kind, Key: row.Key, Item: row.itemID(),
		Since: row.Since, Text: row.Text, Tell: tell, Basis: basis.Basis, Tips: basis.Tips,
		RaisedAt: listRandomTimePtr(row.RaisedAt), NotifiedAt: listRandomTimePtr(row.NotifiedAt),
		DismissedAt: listRandomTimePtr(row.DismissedAt), ClearedAt: listRandomTimePtr(row.ClearedAt),
	}
	if row.DismissedBasis != nil {
		dismissedBasis, err := listRandomDecodeRawBasis(*row.DismissedBasis)
		if err != nil {
			return listRandomModelRow{}, fmt.Errorf("anomaly %d dismissed basis %q: %w", row.ID, *row.DismissedBasis, err)
		}
		model.DismissedBasis = &dismissedBasis
	}
	return model, nil
}

func listRandomModelText(row listRandomModelRow) string {
	formatTime := func(value *time.Time) string {
		if value == nil {
			return "nil"
		}
		return value.UTC().Format(time.RFC3339Nano)
	}
	roles := make([]string, len(row.Tell))
	for i, role := range row.Tell {
		roles[i] = string(role)
	}
	dismissedBasis := "nil"
	if row.DismissedBasis != nil {
		dismissedBasis = row.DismissedBasis.Basis + "[" + strings.Join(row.DismissedBasis.Tips, "+") + "]"
	}
	return fmt.Sprintf("id=%d project=%d kind=%s key=%s item=%d since=%s text=%q tell=%s basis=%s tips=%s raised=%s notified=%s dismissed=%s dbasis=%s cleared=%s",
		row.ID, row.ProjectID, row.Kind, row.Key, row.Item, row.Since.UTC().Format(time.RFC3339Nano), row.Text,
		strings.Join(roles, "+"), row.Basis, strings.Join(row.Tips, "+"), formatTime(row.RaisedAt), formatTime(row.NotifiedAt),
		formatTime(row.DismissedAt), dismissedBasis, formatTime(row.ClearedAt))
}

func listRandomCanonical(rows []listRandomModelRow) []string {
	cloned := slices.Clone(rows)
	slices.SortFunc(cloned, func(a, b listRandomModelRow) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	out := make([]string, len(cloned))
	for i, row := range cloned {
		out[i] = listRandomModelText(row)
	}
	return out
}

func listRandomModelUpdate(row *listRandomModelRow, cand candidate) {
	row.Text = cand.Text
	row.Tell = slices.Clone(cand.Tell)
	row.Basis = cand.Basis
	row.Tips = slices.Clone(cand.Tips)
}

func listRandomModelCreate(cand candidate, now time.Time, nextID *AnomalyID, due bool) listRandomModelRow {
	*nextID++
	row := listRandomModelRow{
		ID: *nextID, ProjectID: cand.Project, Kind: cand.Kind, Key: cand.Key, Item: cand.Item,
		Since: now, Text: cand.Text, Tell: slices.Clone(cand.Tell), Basis: cand.Basis, Tips: slices.Clone(cand.Tips),
	}
	if due {
		raised := now
		row.RaisedAt = &raised
	}
	return row
}

func listRandomApplyActual(rows []anomalyRow, actions []listAction, now time.Time, nextID AnomalyID) ([]anomalyRow, AnomalyID, error) {
	byID := make(map[AnomalyID]listAction)
	var creates []listAction
	for _, action := range actions {
		switch action.Action {
		case listCreateWatch, listCreateRaise:
			creates = append(creates, action)
		default:
			if _, duplicate := byID[action.Row.ID]; duplicate {
				return nil, 0, fmt.Errorf("duplicate action for row %d", action.Row.ID)
			}
			byID[action.Row.ID] = action
		}
	}
	out := make([]anomalyRow, 0, len(rows)+len(creates))
	for _, row := range rows {
		action, ok := byID[row.ID]
		if !ok {
			return nil, 0, fmt.Errorf("no action for row %d", row.ID)
		}
		delete(byID, row.ID)
		switch action.Action {
		case listKeep:
			out = append(out, row)
		case listUpdate, listRaise:
			tell, basis, err := encodeCandidateFields(action.Candidate)
			if err != nil {
				return nil, 0, err
			}
			row.Text = action.Candidate.Text
			row.Tell = tell
			row.Basis = basis
			if action.Action == listRaise {
				raised := now
				row.RaisedAt = &raised
			}
			out = append(out, row)
		case listClear:
			cleared := now
			row.ClearedAt = &cleared
			out = append(out, row)
		case listDelete:
		default:
			return nil, 0, fmt.Errorf("unexpected action %d for row %d", action.Action, row.ID)
		}
	}
	if len(byID) != 0 {
		return nil, 0, fmt.Errorf("actions for unknown rows: %v", byID)
	}
	for _, action := range creates {
		tell, basis, err := encodeCandidateFields(action.Candidate)
		if err != nil {
			return nil, 0, err
		}
		nextID++
		row := anomalyRow{
			ID:        nextID,
			ProjectID: 1,
			Kind:      action.Candidate.Kind,
			Key:       action.Candidate.Key,
			ItemID:    itemIDPointer(action.Candidate.Item),
			Since:     now,
			Text:      action.Candidate.Text,
			Tell:      tell,
			Basis:     basis,
		}
		if action.Action == listCreateRaise {
			raised := now
			row.RaisedAt = &raised
		}
		out = append(out, row)
	}
	return out, nextID, nil
}

func listRandomInScope(item ledger.ItemID, scope map[ledger.ItemID]bool) bool {
	return len(scope) == 0 || (item != 0 && scope[item])
}

func listRandomBasisChanged(cand candidate, old *listRandomBasis) bool {
	if cand.Basis == "" {
		return false
	}
	var oldBasis string
	var oldTips []string
	if old != nil {
		oldBasis = old.Basis
		oldTips = old.Tips
	}
	if cand.Basis != oldBasis {
		return true
	}
	for _, tip := range cand.Tips {
		found := false
		for _, oldTip := range oldTips {
			if ledger.SameCommit(tip, oldTip) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func listRandomDue(cand candidate, since, now time.Time, grace time.Duration, latestGap time.Time, outages []external.Outage, scope map[ledger.ItemID]bool) bool {
	if len(scope) > 0 || !cand.Grace {
		return true
	}
	if latestGap.After(now) {
		return false
	}
	start := since
	for _, outage := range outages {
		if outage.To.IsZero() || !slices.Contains(cand.Sources, outage.Source) {
			continue
		}
		if outage.To.After(start) {
			start = outage.To
		}
	}
	if latestGap.After(start) {
		start = latestGap
	}
	return now.Sub(start) >= grace
}

func listRandomStateOf(row listRandomModelRow, now time.Time, scope map[ledger.ItemID]bool, frozen func(candidateKey) bool) listRandomRowState {
	key := candidateKey{Kind: row.Kind, Key: row.Key}
	switch {
	case row.ClearedAt != nil:
		return listRandomStateCleared
	case row.DismissedAt != nil && !row.DismissedAt.Before(now):
		return listRandomStateSkipped
	case !listRandomInScope(row.Item, scope):
		return listRandomStateOutOfScope
	case frozen(key):
		return listRandomStateFrozen
	case row.DismissedAt != nil:
		return listRandomStateDismissed
	case row.RaisedAt == nil:
		return listRandomStateWatching
	default:
		return listRandomStateCurrent
	}
}

func listRandomModelStep(rows []listRandomModelRow, result judgement, now time.Time, grace time.Duration, latestGap time.Time, outages []external.Outage, scope map[ledger.ItemID]bool, nextID AnomalyID, buggy bool, stats *listRandomStats) ([]listRandomModelRow, AnomalyID, error) {
	if latestGap.After(now) {
		stats.futureGapSteps++
	}
	for _, outage := range outages {
		if !outage.To.IsZero() && outage.To.After(now) {
			stats.futureOutageSteps++
			break
		}
	}

	frozenKinds := make(map[Kind]bool)
	frozenKeys := make(map[candidateKey]bool)
	for _, key := range result.Frozen {
		if key.Key == "" {
			frozenKinds[key.Kind] = true
		} else {
			frozenKeys[key] = true
		}
	}
	frozen := func(key candidateKey) bool {
		return frozenKinds[key.Kind] || frozenKeys[key]
	}

	candidates := make(map[candidateKey]candidate)
	order := make([]candidate, 0, len(result.Found))
	for _, cand := range result.Found {
		if !listRandomInScope(cand.Item, scope) {
			stats.scopeIgnoredCandidate++
			continue
		}
		key := cand.candidateKey
		if _, exists := candidates[key]; exists {
			return nil, 0, fmt.Errorf("duplicate candidate kind %s key %s", cand.Kind, cand.Key)
		}
		candidates[key] = cand
		order = append(order, cand)
	}

	out := make([]listRandomModelRow, 0, len(rows)+len(order))
	matched := make(map[candidateKey]bool)
	suppressed := make(map[candidateKey]bool)
	for _, row := range rows {
		key := candidateKey{Kind: row.Kind, Key: row.Key}
		state := listRandomStateOf(row, now, scope, frozen)
		cand, found := candidates[key]
		match := listRandomMatchAbsent
		if found {
			switch state {
			case listRandomStateWatching:
				if listRandomDue(cand, row.Since, now, grace, latestGap, outages, scope) {
					match = listRandomMatchDue
				} else {
					match = listRandomMatchPresent
				}
			case listRandomStateDismissed:
				if !buggy && listRandomBasisChanged(cand, row.DismissedBasis) {
					match = listRandomMatchChanged
				} else {
					match = listRandomMatchPresent
				}
			default:
				match = listRandomMatchPresent
			}
		}
		transition, ok := listRandomTransitions[listRandomTransitionKey{state: state, match: match}]
		if !ok {
			return nil, 0, fmt.Errorf("no transition for state %d match %d", state, match)
		}
		if transition.matched {
			matched[key] = true
		}
		if transition.suppress {
			suppressed[key] = true
		}
		switch transition.outcome {
		case listRandomOutcomeKeep:
			out = append(out, row)
			switch state {
			case listRandomStateCleared:
				stats.keptCleared++
			case listRandomStateOutOfScope:
				stats.outOfScopeRow++
			case listRandomStateDismissed:
				stats.dismissedKeep++
			}
		case listRandomOutcomeKeepSuppress:
			out = append(out, row)
			switch state {
			case listRandomStateSkipped:
				if row.DismissedAt != nil {
					switch {
					case row.DismissedAt.Equal(now):
						stats.skippedEqual++
					case row.DismissedAt.After(now):
						stats.skippedAfter++
					}
				}
			case listRandomStateFrozen:
				stats.frozenRow++
			}
		case listRandomOutcomeDelete:
			stats.deletedWatching++
		case listRandomOutcomeClear:
			cleared := row
			clearedAt := now
			cleared.ClearedAt = &clearedAt
			out = append(out, cleared)
			stats.clearedCurrent++
		case listRandomOutcomeUpdate:
			updated := row
			if found {
				listRandomModelUpdate(&updated, cand)
			}
			out = append(out, updated)
			switch state {
			case listRandomStateCurrent:
				stats.updatedCurrent++
			case listRandomStateWatching:
				stats.updatedWatching++
			}
		case listRandomOutcomeRaise:
			raised := row
			listRandomModelUpdate(&raised, cand)
			raisedAt := now
			raised.RaisedAt = &raisedAt
			out = append(out, raised)
			stats.raisedWatching++
		case listRandomOutcomeDismissedAbsent:
			if row.Kind == KindBranchMissing {
				cleared := row
				clearedAt := now
				cleared.ClearedAt = &clearedAt
				out = append(out, cleared)
				stats.dismissedBranchCleared++
			} else {
				out = append(out, row)
				stats.dismissedAbsentKept++
			}
		case listRandomOutcomeClearAndCreate:
			cleared := row
			clearedAt := now
			cleared.ClearedAt = &clearedAt
			out = append(out, cleared)
			stats.dismissedChanged++
			created := listRandomModelCreate(cand, now, &nextID, listRandomDue(cand, now, now, grace, latestGap, outages, scope))
			out = append(out, created)
			if created.RaisedAt != nil {
				stats.createdRaised++
			} else {
				stats.createdWatching++
			}
		default:
			return nil, 0, fmt.Errorf("unexpected outcome %d", transition.outcome)
		}
	}
	for _, cand := range order {
		key := cand.candidateKey
		if matched[key] {
			continue
		}
		if suppressed[key] {
			stats.suppressedCandidate++
			continue
		}
		if frozen(key) {
			stats.frozenCandidate++
			continue
		}
		created := listRandomModelCreate(cand, now, &nextID, listRandomDue(cand, now, now, grace, latestGap, outages, scope))
		out = append(out, created)
		if created.RaisedAt != nil {
			stats.createdRaised++
		} else {
			stats.createdWatching++
		}
	}
	return out, nextID, nil
}

func listRandomDismissActual(rows []anomalyRow, ids map[AnomalyID]bool, at time.Time) []anomalyRow {
	out := slices.Clone(rows)
	for i := range out {
		if !ids[out[i].ID] {
			continue
		}
		dismissedAt := at
		stored := out[i].Basis
		out[i].DismissedAt = &dismissedAt
		out[i].DismissedBasis = &stored
	}
	return out
}

func listRandomDismissModel(rows []listRandomModelRow, ids map[AnomalyID]bool, at time.Time) []listRandomModelRow {
	out := slices.Clone(rows)
	for i := range out {
		if !ids[out[i].ID] {
			continue
		}
		dismissedAt := at
		stored := listRandomBasis{Basis: out[i].Basis, Tips: slices.Clone(out[i].Tips)}
		out[i].DismissedAt = &dismissedAt
		out[i].DismissedBasis = &stored
	}
	return out
}

func listRandomCurrentIDs(rows []anomalyRow) []AnomalyID {
	var ids []AnomalyID
	for _, row := range rows {
		if row.RaisedAt != nil && row.DismissedAt == nil && row.ClearedAt == nil {
			ids = append(ids, row.ID)
		}
	}
	return ids
}

func listRandomIDSet(ids []AnomalyID) map[AnomalyID]bool {
	set := make(map[AnomalyID]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func listRunRandom(seed int64, buggy bool) (listRandomStats, error) {
	var stats listRandomStats
	r := rand.New(rand.NewSource(seed))
	identities := listRandomIdentities()
	actual := []anomalyRow{}
	model := []listRandomModelRow{}
	var nextIDActual, nextIDModel AnomalyID
	now := listBase
	grace := 5 * time.Minute
	var latestGap time.Time
	var transcript strings.Builder
	const steps = 120
	deltas := make([]time.Duration, steps+2)
	for i := 1; i <= steps+1; i++ {
		deltas[i] = time.Duration(1+r.Intn(4)) * time.Minute
	}

	for step := 1; step <= steps; step++ {
		delta := deltas[step]
		now = now.Add(delta)

		var outages []external.Outage
		var scope map[ledger.ItemID]bool
		if step > 14 {
			for _, source := range []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone} {
				if r.Intn(100) < 30 {
					to := now.Add(-time.Duration(r.Intn(9)) * time.Minute)
					if r.Intn(100) < 20 {
						to = now.Add(time.Duration(1+r.Intn(5)) * time.Minute)
					}
					outages = append(outages, external.Outage{Source: source, From: to.Add(-2 * time.Minute), To: to})
					if r.Intn(100) < 25 {
						second := now.Add(-time.Duration(r.Intn(9)) * time.Minute)
						outages = append(outages, external.Outage{Source: source, From: second.Add(-time.Minute), To: second})
					}
				}
				if r.Intn(100) < 15 {
					outages = append(outages, external.Outage{Source: source, From: now.Add(-time.Minute)})
				}
			}
			if r.Intn(100) < 8 {
				latestGap = now.Add(time.Duration(1+r.Intn(5)) * time.Minute)
			} else if r.Intn(100) < 12 {
				end := now.Add(-time.Duration(r.Intn(7)) * time.Minute)
				if end.After(latestGap) {
					latestGap = end
				}
			}
			if r.Intn(100) < 20 {
				scope = map[ledger.ItemID]bool{ledger.ItemID(1 + r.Intn(3)): true}
			}
		}
		if step == 15 {
			outages = append(outages, external.Outage{Source: external.SourceGitHub, From: now.Add(-time.Minute), To: now.Add(5 * time.Minute)})
		}
		if step == 16 {
			latestGap = now.Add(5 * time.Minute)
		}

		var found []candidate
		var frozen []candidateKey
		switch {
		case step <= 7:
			found = append(found,
				listRandomCand(identities[0], r, "A"),
				listRandomCand(identities[2], r, "A"),
			)
			if step == 7 {
				scope = map[ledger.ItemID]bool{1: true}
				found = append(found, listRandomCand(identities[6], r, "A"))
			} else if r.Intn(100) < 30 {
				found = append(found, listRandomCand(identities[5], r, ""))
			}
		case step == 8:
			found = append(found,
				listRandomCand(identities[0], r, "A"),
				listRandomCand(identities[2], r, "A"),
			)
		case step == 9:
			found = append(found, listRandomCand(identities[0], r, "B"))
		case step == 10:
			found = append(found,
				listRandomCand(identities[3], r, "from/1"),
				listRandomCand(identities[4], r, ""),
				listRandomCand(identities[6], r, ""),
			)
		case step == 11:
			found = append(found,
				listRandomCand(identities[0], r, "B"),
				listRandomCand(identities[3], r, "from/1"),
				listRandomCand(identities[4], r, ""),
			)
		case step == 12:
			found = append(found, listRandomCand(identities[3], r, "from/1"))
		case step == 13:
			frozen = append(frozen,
				candidateKey{Kind: identities[3].kind},
				candidateKey{Kind: identities[1].kind, Key: identities[1].key},
			)
			found = append(found,
				listRandomCand(identities[3], r, "from/1"),
				listRandomCand(identities[1], r, "A"),
			)
		case step == 14:
			found = append(found, listRandomCand(identities[0], r, "B"))
		default:
			for _, id := range identities {
				roll := r.Intn(100)
				switch {
				case roll < 35:
					found = append(found, listRandomCand(id, r, ""))
				case roll < 52:
					frozen = append(frozen, candidateKey{Kind: id.kind, Key: id.key})
					if r.Intn(2) == 0 {
						found = append(found, listRandomCand(id, r, ""))
					}
				case roll < 62:
					frozen = append(frozen, candidateKey{Kind: id.kind})
					if r.Intn(2) == 0 {
						found = append(found, listRandomCand(id, r, ""))
					}
				}
			}
		}

		result := judgement{Found: found, Frozen: frozen}
		fmt.Fprintf(&transcript, "step %d now=%s delta=%s scope=%v found=%s frozen=%s outages=%s gap=%s\n",
			step, now.Format(time.RFC3339), delta, scope, listRandomFoundText(found), listRandomFrozenText(frozen),
			listRandomOutagesText(outages), latestGap.Format(time.RFC3339))

		actions, err := compareList(listInput{
			Now: now, Grace: grace, Project: 1, Rows: actual, Result: result,
			Scope: scope, Outages: outages, LatestGapTo: latestGap,
		})
		if err != nil {
			return stats, fmt.Errorf("seed %d step %d compareList: %w\nscenario:\n%s", seed, step, err, transcript.String())
		}
		applied, newNextID, err := listRandomApplyActual(actual, actions, now, nextIDActual)
		if err != nil {
			return stats, fmt.Errorf("seed %d step %d apply actions: %w\nscenario:\n%s", seed, step, err, transcript.String())
		}
		actual, nextIDActual = applied, newNextID
		model, nextIDModel, err = listRandomModelStep(model, result, now, grace, latestGap, outages, scope, nextIDModel, buggy, &stats)
		if err != nil {
			return stats, fmt.Errorf("seed %d step %d model: %w\nscenario:\n%s", seed, step, err, transcript.String())
		}

		actualModel := make([]listRandomModelRow, len(actual))
		for i, row := range actual {
			decoded, decodeErr := listRandomModelRowFromActual(row)
			if decodeErr != nil {
				return stats, fmt.Errorf("seed %d step %d actual row: %w\nscenario:\n%s", seed, step, decodeErr, transcript.String())
			}
			actualModel[i] = decoded
		}
		got := listRandomCanonical(actualModel)
		want := listRandomCanonical(model)
		if !slices.Equal(got, want) || nextIDActual != nextIDModel {
			return stats, fmt.Errorf("seed %d step %d mismatch\nscenario:\n%sactual rows:\n%s\nmodel rows:\n%s\nnextID actual=%d model=%d",
				seed, step, transcript.String(), strings.Join(got, "\n"), strings.Join(want, "\n"), nextIDActual, nextIDModel)
		}

		if step == 8 {
			ids := listRandomCurrentIDs(actual)
			if len(ids) == 0 {
				return stats, fmt.Errorf("seed %d step 8 had no current rows to dismiss\nscenario:\n%s", seed, transcript.String())
			}
			set := listRandomIDSet(ids)
			actual = listRandomDismissActual(actual, set, now)
			model = listRandomDismissModel(model, set, now)
			fmt.Fprintf(&transcript, "  dismiss at %s ids=%v\n", now.Format(time.RFC3339), ids)
		} else if step == 10 {
			ids := listRandomCurrentIDs(actual)
			if len(ids) < 2 {
				return stats, fmt.Errorf("seed %d step 10 had %d current rows, want at least 2\nscenario:\n%s", seed, len(ids), transcript.String())
			}
			nextNow := now.Add(deltas[step+1])
			for _, dismissal := range []struct {
				id AnomalyID
				at time.Time
			}{
				{id: ids[0], at: nextNow},
				{id: ids[1], at: nextNow.Add(2 * time.Minute)},
			} {
				set := map[AnomalyID]bool{dismissal.id: true}
				actual = listRandomDismissActual(actual, set, dismissal.at)
				model = listRandomDismissModel(model, set, dismissal.at)
				fmt.Fprintf(&transcript, "  dismiss %d at %s\n", dismissal.id, dismissal.at.Format(time.RFC3339))
			}
		} else if step > 14 && r.Intn(100) < 15 {
			ids := listRandomCurrentIDs(actual)
			if len(ids) > 0 {
				id := ids[r.Intn(len(ids))]
				var at time.Time
				switch (step - 15) % 3 {
				case 0:
					at = now
				case 1:
					at = now.Add(deltas[step+1])
				default:
					at = now.Add(deltas[step+1] + time.Duration(1+r.Intn(3))*time.Minute)
				}
				set := map[AnomalyID]bool{id: true}
				actual = listRandomDismissActual(actual, set, at)
				model = listRandomDismissModel(model, set, at)
				fmt.Fprintf(&transcript, "  dismiss %d at %s\n", id, at.Format(time.RFC3339))
			}
		}
	}
	return stats, nil
}

// TestListRandomModel compares random sequences of judgements, freezes,
// scopes and dismissals against a table-driven model and checks a mutant
// control.
func TestListRandomModel(t *testing.T) {
	t.Parallel()

	for _, seed := range []int64{1, 20261217, 987654321} {
		seed := seed
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			stats, err := listRunRandom(seed, false)
			if err != nil {
				t.Fatalf("random list comparison: %v", err)
			}
			coverage := []struct {
				name  string
				value int
			}{
				{"createdWatching", stats.createdWatching},
				{"createdRaised", stats.createdRaised},
				{"raisedWatching", stats.raisedWatching},
				{"updatedWatching", stats.updatedWatching},
				{"updatedCurrent", stats.updatedCurrent},
				{"deletedWatching", stats.deletedWatching},
				{"clearedCurrent", stats.clearedCurrent},
				{"dismissedChanged", stats.dismissedChanged},
				{"dismissedKeep", stats.dismissedKeep},
				{"dismissedAbsentKept", stats.dismissedAbsentKept},
				{"dismissedBranchCleared", stats.dismissedBranchCleared},
				{"keptCleared", stats.keptCleared},
				{"skippedEqual", stats.skippedEqual},
				{"skippedAfter", stats.skippedAfter},
				{"frozenRow", stats.frozenRow},
				{"frozenCandidate", stats.frozenCandidate},
				{"suppressedCandidate", stats.suppressedCandidate},
				{"outOfScopeRow", stats.outOfScopeRow},
				{"scopeIgnoredCandidate", stats.scopeIgnoredCandidate},
				{"futureOutageSteps", stats.futureOutageSteps},
				{"futureGapSteps", stats.futureGapSteps},
			}
			for _, item := range coverage {
				if item.value == 0 {
					t.Errorf("seed %d coverage %s = 0; stats = %+v", seed, item.name, stats)
				}
			}
		})
	}

	t.Run("control omitted basis-change rule fails", func(t *testing.T) {
		t.Parallel()
		_, err := listRunRandom(20261217, true)
		if err == nil {
			t.Fatal("mutant model omitting basis-change rule matched; control check did not fail")
		}
		if !strings.Contains(err.Error(), "seed 20261217") {
			t.Errorf("mutant error lacks seed and scenario: %v", err)
		}
	})
}
