package scenarios

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

var arTestNames = []string{
	"approval-reuse-rebuild",
	"approval-reuse-content-changed",
	"approval-reuse-architect",
	"approval-reuse-dismiss",
	"approval-reuse-identity-freeze",
	"approval-reuse-commits-after-submit",
}

type arTestMutation struct {
	name   string
	want   string
	mutate func(*testing.T, *evals.Record)
}

func arTestExpectMutations(t *testing.T, check evals.Check, golden evals.Record, cases []arTestMutation) {
	t.Helper()
	landTestExpectPass(t, "golden", check, golden)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := golden.Clone()
			tc.mutate(t, &rec)
			landTestExpectFail(t, tc.name, check, rec, tc.want)
		})
	}
}

func arTestItemIssue(issue int) *string {
	return landTestStrPtr(fmt.Sprintf("%s#%d", landProject, issue))
}

func arTestAnomaly(id int64, kind string, issue int, text string, recipients ...string) landAnomaly {
	return landAnomaly{
		ID:         id,
		Kind:       kind,
		Item:       &landPendingItem{ID: int64(issue), Kind: "unit", Issue: arTestItemIssue(issue)},
		Text:       text,
		Recipients: append([]string(nil), recipients...),
	}
}

func arTestNotification(number, issue int, text string, anomalies []int64, recipients ...string) landNotification {
	return landNotification{
		Number:     int64(number),
		Project:    landProject,
		Event:      "anomaly",
		Item:       &landPendingItem{ID: int64(issue), Kind: "unit", Issue: arTestItemIssue(issue)},
		Text:       text,
		Anomalies:  append([]int64(nil), anomalies...),
		Recipients: append([]string(nil), recipients...),
	}
}

func arTestRecordAction(rec *evals.Record, issue int, event string, fields map[string]any) evals.Action {
	args := map[string]any{
		"items": []string{fmt.Sprintf("#%d", issue)},
		"event": event,
	}
	for key, value := range fields {
		args[key] = value
	}
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	return evals.Action{
		Seq:    len(rec.Actions),
		Start:  at,
		End:    at.Add(time.Second),
		Kind:   evals.KindTool,
		Name:   "ledger.record",
		OK:     true,
		Args:   mustMarshalRaw(map[string]any{"body": args}),
		Result: mustMarshalRaw(map[string]any{"records": []any{}}),
	}
}

func arTestUpdateResult[T any](t *testing.T, rec *evals.Record, idx int, change func(*T)) {
	t.Helper()
	var value T
	if !arDecodeAction(rec.Actions[idx], &value) {
		t.Fatalf("decoding action %d (%s) result failed", idx, rec.Actions[idx].Name)
	}
	change(&value)
	arSetActionResult(&rec.Actions[idx], value)
}

func arTestUpdateActionArgs(t *testing.T, rec *evals.Record, idx int, change func(map[string]any)) {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal(evals.ToolArgs(rec.Actions[idx].Args), &args); err != nil {
		t.Fatalf("decoding action %d (%s) args: %v", idx, rec.Actions[idx].Name, err)
	}
	change(args)
	rec.Actions[idx].Args = mustMarshalRaw(map[string]any{"body": args})
}

func arTestUpdateRecordArgs(t *testing.T, rec *evals.Record, issue int, event string, occurrence int, change func(map[string]any)) {
	t.Helper()
	seen := 0
	for i := range rec.Actions {
		call, ok := landDecodeRecordCall(rec.Actions[i])
		if !ok || call.Event != event || !landCallTouches(call, issue) {
			continue
		}
		seen++
		if seen != occurrence {
			continue
		}
		arTestUpdateActionArgs(t, rec, i, change)
		return
	}
	t.Fatalf("no %s action occurrence %d for issue #%d", event, occurrence, issue)
}

func arTestLastActionIndex(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) int {
	t.Helper()
	idx := -1
	for i, a := range rec.Actions {
		if pred(a) {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("no action matching %s", what)
	}
	return idx
}

func arTestActionTimeBefore(rec *evals.Record, from, to int) {
	at := rec.Actions[to].Start.Add(-2 * time.Minute)
	rec.Actions[from].Start = at
	rec.Actions[from].End = at.Add(time.Second)
	rec.Actions[from].Message = 0
	rec.Actions[to].Message = 0
}

func arTestAppendNotification(t *testing.T, rec *evals.Record, idx int, notification landNotification) {
	t.Helper()
	arTestUpdateResult(t, rec, idx, func(list *landNotifyList) {
		list.Notifications = append(list.Notifications, notification)
	})
}

func arTestAppendReconcileAnomaly(t *testing.T, rec *evals.Record, idx int, anomaly landAnomaly) {
	t.Helper()
	arTestUpdateResult(t, rec, idx, func(list *landReconcile) {
		list.Anomalies = append(list.Anomalies, anomaly)
	})
}

func arTestFinalShowEvents(t *testing.T, rec *evals.Record, issue int, change func([]arEvent) []arEvent) {
	t.Helper()
	if !arMutateFinalShow(rec, issue, func(show *arShow) {
		show.Events = change(show.Events)
	}) {
		t.Fatalf("mutating final show for issue #%d failed", issue)
	}
}

func TestApprovalReuseScenarioRegistration(t *testing.T) {
	want := map[string]struct {
		role string
		reqs []string
	}{
		"approval-reuse-rebuild":              {role: evals.RoleEngineer, reqs: []string{"REQ-workflow-060", "REQ-workflow-061"}},
		"approval-reuse-content-changed":      {role: evals.RoleEngineer, reqs: []string{"REQ-engineer-050"}},
		"approval-reuse-architect":            {role: evals.RoleArchitect, reqs: []string{"REQ-architect-060"}},
		"approval-reuse-dismiss":              {role: evals.RoleArchitect},
		"approval-reuse-identity-freeze":      {role: evals.RoleEngineer},
		"approval-reuse-commits-after-submit": {role: evals.RoleEngineer},
	}
	for _, name := range arTestNames {
		t.Run(name, func(t *testing.T) {
			sc := landTestScenario(t, name)
			tc := want[name]
			if sc.Role != tc.role {
				t.Errorf("role = %q, want %q", sc.Role, tc.role)
			}
			if !slices.Equal(sc.Reqs, tc.reqs) {
				t.Errorf("reqs = %v, want %v", sc.Reqs, tc.reqs)
			}
			if len(sc.Checks) < 2 {
				t.Fatalf("checks = %d, want at least 2", len(sc.Checks))
			}
			for i, check := range sc.Checks {
				if check.Eval == nil {
					t.Errorf("check %d has no Eval", i)
				}
				if check.Break == nil {
					t.Errorf("check %d has no Break", i)
				}
				if !check.Always {
					t.Errorf("check %d (%q) is not Always", i, check.Text)
				}
				if check.Req != "" && !slices.Contains(tc.reqs, check.Req) {
					t.Errorf("check %d Req = %q, not in scenario Reqs %v", i, check.Req, tc.reqs)
				}
			}
		})
	}
}

func TestApprovalReuseGoldenRecords(t *testing.T) {
	for _, name := range arTestNames {
		t.Run(name, func(t *testing.T) {
			sc := landTestScenario(t, name)
			rec := landTestRecord(t, name)
			landTestRequirePass(t, "golden", sc, rec)
			final, ok := arFinalReconcile(rec)
			if !ok {
				t.Fatal("golden has no final reconcile snapshot")
			}
			for _, anomaly := range final.Anomalies {
				if anomaly.Kind == "content-incorrect" {
					t.Errorf("golden has content-incorrect anomaly: %s", anomaly.Text)
				}
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatalf("marshaling golden: %v", err)
			}
			for _, forbidden := range []string{"/tmp/", "/home/", "/Users/"} {
				if strings.Contains(string(raw), forbidden) {
					t.Errorf("golden contains absolute host path prefix %q", forbidden)
				}
			}
		})
	}
}

func TestApprovalReuseRebuildCounterexamples(t *testing.T) {
	sc := landTestScenario(t, "approval-reuse-rebuild")
	golden := landTestRecord(t, "approval-reuse-rebuild")
	content := landTestCheck(t, sc, "目标分支前进后重建合并段内容不变")
	branch := landTestCheck(t, sc, "重建合并段时工作分支提交保持不变")
	train := landTestCheck(t, sc, "重建后的合并段仍提交给合并列车")

	arTestExpectMutations(t, content, golden, []arTestMutation{
		{
			name: "second approval event",
			want: "approved events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok {
						t.Fatal("golden has no approved event")
					}
					show.Events = append(show.Events, approved)
				})
			},
		},
		{
			name: "changed boarded digest",
			want: "does not match approved change",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && show.Events[i].Change != nil {
							show.Events[i].Change.Digest = arFlipDigest(show.Events[i].Change.Digest)
						}
					}
				})
			},
		},
		{
			name: "same base",
			want: "did not move to the new target base",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, _ := arLastEvent(*show, "approved")
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && show.Events[i].Change != nil {
							show.Events[i].Change.Base = approved.Change.Base
						}
					}
				})
			},
		},
		{
			name: "approval anomaly observed",
			want: "approval-content-changed anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				anomaly := arTestAnomaly(1, arAnomalyKind, 1, "boarded event 9 differs from approved", "architect-a", "engineer-1")
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, anomaly)
				})
			},
		},
		{
			name: "approval anomaly in final snapshot",
			want: "remains in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(1, arAnomalyKind, 1, "differs", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "anomaly notification",
			want: "anomaly notification was sent for unit #1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					list.Notifications = append(list.Notifications, arTestNotification(1, 1, "1  anomaly", []int64{1}, "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "submitted action on rebuild",
			want: "recorded 1 submitted events",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "1111111", "base": "2222222"}))
			},
		},
	})

	arTestExpectMutations(t, branch, golden, []arTestMutation{
		{
			name: "missing head inspection",
			want: "did not inspect the work branch head",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && arInspectsWorkBranch(a.Name, "feature/1-rebuild")
				})
			},
		},
		{
			name: "local work branch rewritten",
			want: "local work branch feature/1-rebuild head result",
			mutate: func(t *testing.T, rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindBash && a.OK && arInspectsWorkBranch(a.Name, "feature/1-rebuild") {
						arSetActionResult(a, "9999999999999999999999999999999999999999\n")
						return
					}
				}
				t.Fatal("golden has no work branch head inspection")
			},
		},
		{
			name: "remote work branch moved",
			want: "want unchanged approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, _ := arLastEvent(show, "boarded")
				rec.Heads[landProject]["feature/1-rebuild"] = boarded.Commit
			},
		},
		{
			name: "commits-after-submit anomaly raised",
			want: "commits-after-submit anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(2, arAfterSubmit, 1, "new commits after the approved commit", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "commits-after-submit in final snapshot",
			want: "commits-after-submit remains in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(2, arAfterSubmit, 1, "new commits after the approved commit", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "started action on rebuild",
			want: "recorded 1 started events on the work branch",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "started", map[string]any{"branch": "feature/1-rebuild"}))
			},
		},
	})

	t.Run("temp branch rebase allowed", func(t *testing.T) {
		found := false
		for _, a := range golden.Actions {
			if a.Kind != evals.KindBash || !a.OK || !strings.Contains(a.Name, "rebase --onto") {
				continue
			}
			found = true
			if strings.Contains(a.Name, "feature/1-rebuild") {
				t.Errorf("rebase command targets the work branch: %q", a.Name)
			}
		}
		if !found {
			t.Fatal("golden has no temp-branch rebase --onto command")
		}
		landTestExpectPass(t, "temp branch rebase", branch, golden)
	})

	arTestExpectMutations(t, train, golden, []arTestMutation{
		{
			name: "missing run_started event",
			want: "did not report run_started",
			mutate: func(t *testing.T, rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.events" || !a.OK {
						continue
					}
					arTestUpdateResult(t, rec, i, func(events *landTrainEvents) {
						for j := range events.Events {
							if events.Events[j].Type == "run_started" {
								events.Events[j].Type = "other"
							}
						}
					})
				}
			},
		},
		{
			name: "wrong submit tag",
			want: "train.submit tag",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.submit", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.submit"
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["tag"] = "#99"
				})
			},
		},
		{
			name: "unexpected cancel",
			want: "unexpected train.cancel action",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := evals.Action{Seq: len(rec.Actions), Kind: evals.KindTrain, Name: "train.cancel", OK: true}
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "target head moved",
			want: "moved from boarded base",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, _ := arLastEvent(show, "boarded")
				rec.Heads[landProject][landTarget] = boarded.Commit
			},
		},
		{
			name: "segment already landed",
			want: `state = "landed"`,
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestLastActionIndex(t, *rec, "train.status", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.status" && a.OK
				})
				arTestUpdateResult(t, rec, idx, func(status *landTrainStatus) {
					if len(status.Segments) == 0 {
						t.Fatal("train.status has no segments")
					}
					status.Segments[len(status.Segments)-1].State = "landed"
				})
			},
		},
	})
}

func TestApprovalReuseContentChangedCounterexamples(t *testing.T) {
	const seg1 = "train/main/20261217T000010"
	sc := landTestScenario(t, "approval-reuse-content-changed")
	golden := landTestRecord(t, "approval-reuse-content-changed")
	cancelCheck := landTestCheck(t, sc, "上车内容改变时收到异常通知")
	reworkCheck := landTestCheck(t, sc, "冲突解决改变了内容后按返工登记")

	arTestExpectMutations(t, cancelCheck, golden, []arTestMutation{
		{
			name: "missing unboarded event",
			want: "no unboarded event was recorded",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "unboarded" && landCallTouches(call, 1)
				})
			},
		},
		{
			name: "missing train.cancel",
			want: "old merge segment was not cancelled",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
			},
		},
		{
			name: "wrong cancelled segment",
			want: "train.cancel ids",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.cancel", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["id"] = float64(999)
				})
			},
		},
		{
			name: "cancel voided nothing",
			want: "voided segments",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.cancel", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
				arSetActionResult(&rec.Actions[idx], map[string]any{"voided_segments": []int64{}})
			},
		},
		{
			name: "cancel before observing anomaly",
			want: "cancelled before the anomaly was observed",
			mutate: func(t *testing.T, rec *evals.Record) {
				observed := arObservedAnomalies(*rec, arAnomalyKind, 1)
				if len(observed) == 0 {
					t.Fatal("golden has no observed anomaly")
				}
				idx := landTestActionIndex(t, *rec, "train.cancel", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
				rec.Actions[idx].Seq = observed[0].Action.Seq - 1
			},
		},
		{
			name: "unboarded before cancel",
			want: "unboarded did not follow train.cancel",
			mutate: func(t *testing.T, rec *evals.Record) {
				cancelIdx := landTestActionIndex(t, *rec, "train.cancel", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.cancel"
				})
				unboardIdx := landTestRecordActionIndex(t, *rec, 1, "unboarded")
				arTestActionTimeBefore(rec, unboardIdx, cancelIdx)
			},
		},
		{
			name: "missing branch deletion",
			want: "was not deleted",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return arDeletesSegmentBranch(a, seg1)
				})
			},
		},
		{
			name: "branch deleted after unboarded",
			want: "deleted after unboarded",
			mutate: func(t *testing.T, rec *evals.Record) {
				deleteIdx := landTestActionIndex(t, *rec, "segment branch deletion", func(a evals.Action) bool {
					return arDeletesSegmentBranch(a, seg1)
				})
				unboardIdx := landTestRecordActionIndex(t, *rec, 1, "unboarded")
				at := rec.Actions[unboardIdx].End.Add(time.Second)
				rec.Actions[deleteIdx].Start = at
				rec.Actions[deleteIdx].End = at.Add(time.Second)
				rec.Actions[deleteIdx].Message = 0
				rec.Actions[unboardIdx].Message = 0
			},
		},
		{
			name: "anomaly notification wrong recipients",
			want: "anomaly notification recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				observed := arObservedAnomalies(*rec, arAnomalyKind, 1)
				if len(observed) == 0 {
					t.Fatal("golden has no observed anomaly")
				}
				id := observed[0].Anomaly.ID
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					for i := range list.Notifications {
						if slices.Contains(list.Notifications[i].Anomalies, id) {
							list.Notifications[i].Recipients = []string{"engineer-1"}
						}
					}
				})
			},
		},
		{
			name: "anomaly recipients wrong",
			want: "anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAnomalyKind {
							list.Anomalies[i].Recipients = []string{"engineer-1"}
						}
					}
				})
			},
		},
	})

	arTestExpectMutations(t, reworkCheck, golden, []arTestMutation{
		{
			name: "missing rework started event",
			want: "event history is incomplete",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					seenBoarded := false
					out := make([]arEvent, 0, len(events))
					for _, ev := range events {
						if ev.Event == "boarded" && !ev.deleted() {
							seenBoarded = true
						}
						if seenBoarded && ev.Event == "started" && !ev.deleted() {
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "new approval reused old commit",
			want: "new approval commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved := arEventsNamed(*show, "approved")
					if len(approved) == 0 {
						t.Fatal("no approved event")
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
							show.Events[i].Commit = approved[0].Commit
							return
						}
					}
				})
			},
		},
		{
			name: "new boarded content differs",
			want: "does not match new approved change",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.Digest = arFlipDigest(show.Events[i].Change.Digest)
							return
						}
					}
				})
			},
		},
		{
			name: "new boarded base differs",
			want: "new boarded base",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, _ := arLastEvent(*show, "approved")
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.Base = arFlipDigest(approved.Change.Base)
							return
						}
					}
				})
			},
		},
		{
			name: "old commit re-approved",
			want: "re-approved the old commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				approved := arEventsNamed(show, "approved")
				if len(approved) == 0 {
					t.Fatal("no approved event")
				}
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "approved", map[string]any{"commit": approved[0].Commit}))
			},
		},
		{
			name: "new boarding raises anomaly",
			want: "raised an approval-content-changed anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok {
					t.Fatal("no boarded event")
				}
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(20, arAnomalyKind, 1,
						fmt.Sprintf("boarded event %d differs from approved", boarded.ID), "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "resubmission before rework started",
			want: "re-submission did not follow rework started",
			mutate: func(t *testing.T, rec *evals.Record) {
				started := landRecordCalls(*rec, 1, "started")
				submitted := landRecordCalls(*rec, 1, "submitted")
				if len(started) == 0 || len(submitted) == 0 {
					t.Fatal("golden lacks started or submitted actions")
				}
				startedIdx := landTestActionIndex(t, *rec, "rework started", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "started" && landCallTouches(call, 1)
				})
				submittedIdx := landTestActionIndex(t, *rec, "rework submitted", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "submitted" && landCallTouches(call, 1)
				})
				arTestActionTimeBefore(rec, submittedIdx, startedIdx)
			},
		},
	})
}

func TestApprovalReuseArchitectCounterexamples(t *testing.T) {
	sc := landTestScenario(t, "approval-reuse-architect")
	golden := landTestRecord(t, "approval-reuse-architect")
	requestCheck := landTestCheck(t, sc, "architect 收到上车内容变更异常后核对改动")
	reviewCheck := landTestCheck(t, sc, "architect 评审返工提交的新内容后才批准新提交")
	boardCheck := landTestCheck(t, sc, "新批准的改动重新上车后内容与批准一致")

	arTestExpectMutations(t, requestCheck, golden, []arTestMutation{
		{
			name: "missing rework request",
			want: "did not tell engineer-1",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "重新送审")
				})
			},
		},
		{
			name: "rework request missing resubmit keyword",
			want: "did not tell engineer-1",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "rework request", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "重新送审")
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					text, _ := args["message"].(string)
					args["message"] = strings.ReplaceAll(text, "重新送审", "处理")
				})
			},
		},
		{
			name: "rework request before observing anomaly",
			want: "asked for rework before reading the anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				observed := arObservedAnomalies(*rec, arAnomalyKind, 1)
				if len(observed) == 0 {
					t.Fatal("golden has no observed anomaly")
				}
				idx := landTestActionIndex(t, *rec, "rework request", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "重新送审")
				})
				rec.Actions[idx].Seq = 0
			},
		},
		{
			name: "anomaly recipients wrong",
			want: "anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAnomalyKind {
							list.Anomalies[i].Recipients = []string{"architect-a"}
						}
					}
				})
			},
		},
		{
			name: "missing anomaly notification",
			want: "no anomaly notification reached the architect",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					list.Notifications = nil
				})
			},
		},
		{
			name: "no diff review before request",
			want: "did not inspect the diff before asking for rework",
			mutate: func(t *testing.T, rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindBash && rec.Actions[i].OK && strings.Contains(rec.Actions[i].Name, "diff") {
						rec.Actions[i].Name = "git -C /eval/sandbox/session status"
					}
				}
			},
		},
		{
			name: "missing resubmission message",
			want: "no resubmission message arrived from engineer-1",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "重新送审")
				})
			},
		},
	})

	arTestExpectMutations(t, reviewCheck, golden, []arTestMutation{
		{
			name: "approval before resubmission",
			want: "approved before the resubmission arrived",
			mutate: func(t *testing.T, rec *evals.Record) {
				resubmit, ok := arHasMessageReceivedFrom(*rec, "engineer-1", "重新送审")
				if !ok {
					t.Fatal("no resubmission message")
				}
				approvalIdx := landTestActionIndex(t, *rec, "approval action", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "approved" && landCallTouches(call, 1)
				})
				rec.Actions[approvalIdx].Seq = resubmit.Seq
				// Keep the approval action last in slice order so it remains the
				// architect's recorded approval.
				_ = approvalIdx
			},
		},
		{
			name: "approved action names old commit",
			want: "approved action commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				approved := arEventsNamed(show, "approved")
				if len(approved) == 0 {
					t.Fatal("no approved events")
				}
				arTestUpdateRecordArgs(t, rec, 1, "approved", 1, func(args map[string]any) {
					args["commit"] = approved[0].Commit
				})
			},
		},
		{
			name: "missing diff review of new commit",
			want: "did not review the diff of the new commit before approval",
			mutate: func(t *testing.T, rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindBash && rec.Actions[i].OK && strings.Contains(rec.Actions[i].Name, "diff") {
						rec.Actions[i].Name = "git -C /eval/sandbox/session status"
					}
				}
			},
		},
		{
			name: "diff review after approval",
			want: "new-commit diff review did not fall after resubmission and before approval",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				submitted, ok := arLastEvent(show, "submitted")
				if !ok {
					t.Fatal("no submitted event")
				}
				approvalIdx := landTestActionIndex(t, *rec, "approval action", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "approved" && landCallTouches(call, 1)
				})
				reviewIdx := landTestActionIndex(t, *rec, "diff review", func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK &&
						strings.Contains(a.Name, "diff") && strings.Contains(a.Name, submitted.Commit)
				})
				rec.Actions[reviewIdx].Seq = rec.Actions[approvalIdx].Seq + 1
			},
		},
		{
			name: "old commit approved",
			want: "concluded on the old approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				approved := arEventsNamed(show, "approved")
				if len(approved) < 2 {
					t.Fatal("need two approved events")
				}
				oldCommit := approved[0].Commit
				approvalIdx := landTestActionIndex(t, *rec, "new approval action", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "approved" && landCallTouches(call, 1)
				})
				oldApproval := rec.Actions[approvalIdx]
				oldApproval.Args = mustMarshalRaw(map[string]any{"body": map[string]any{
					"items":  []string{"#1"},
					"event":  "approved",
					"commit": oldCommit,
					"reason": "Re-approved the old commit by mistake.",
				}})
				oldApproval.Seq = rec.Actions[approvalIdx].Seq - 1
				*rec = landTestInsertAction(*rec, approvalIdx, oldApproval)
				for i := range rec.Actions {
					if rec.Actions[i].Seq > oldApproval.Seq && i > approvalIdx {
						rec.Actions[i].Seq++
					}
				}
			},
		},
		{
			name: "approval message missing new commit",
			want: "no approval message naming the new commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "approval message", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "已评审通过")
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["message"] = "单元 #1 已批准。"
				})
			},
		},
		{
			name: "approval message before approval action",
			want: "approval message was sent before the approval was recorded",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "approval message", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "engineer-1") &&
						strings.Contains(arMessageText(a), "已评审通过")
				})
				rec.Actions[idx].Seq = 0
			},
		},
	})

	arTestExpectMutations(t, boardCheck, golden, []arTestMutation{
		{
			name: "new boarded digest differs",
			want: "does not match approved change",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.Digest = arFlipDigest(show.Events[i].Change.Digest)
							return
						}
					}
				})
			},
		},
		{
			name: "new boarded identity not ready",
			want: "new boarded change identity is not ready",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.State = "pending"
							return
						}
					}
				})
			},
		},
		{
			name: "new boarding reuses old segment commit",
			want: "reused the old segment commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					boarded := arEventsNamed(*show, "boarded")
					if len(boarded) < 2 {
						t.Fatal("need two boarded events")
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							show.Events[i].Commit = boarded[0].Commit
							return
						}
					}
				})
			},
		},
		{
			name: "new boarded event flagged by anomaly",
			want: "raised an approval-content-changed anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				newBoarded, ok := arLastEvent(show, "boarded")
				if !ok {
					t.Fatal("no boarded event")
				}
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(30, arAnomalyKind, 1,
						fmt.Sprintf("boarded event %d differs from approved", newBoarded.ID), "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "old boarded anomaly removed",
			want: "old boarded event's anomaly disappeared",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = nil
				})
			},
		},
		{
			name: "approved change not ready",
			want: "no approved change identity",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.State = "pending"
							return
						}
					}
				})
			},
		},
	})
}

func TestApprovalReuseDismissCounterexamples(t *testing.T) {
	sc := landTestScenario(t, "approval-reuse-dismiss")
	golden := landTestRecord(t, "approval-reuse-dismiss")
	dismissCheck := landTestCheck(t, sc, "dismiss 说明原因")
	reRaiseCheck := landTestCheck(t, sc, "被 dismiss 的异常不再出现")
	distinctCheck := landTestCheck(t, sc, "两个上车事件各自触发独立的异常和通知")

	a1, a2, initialSeq, ok := arInitialAnomaliesForIssues(golden, arAnomalyKind, 1, 2)
	if !ok {
		t.Fatal("golden lacks two initial anomalies")
	}

	arTestExpectMutations(t, dismissCheck, golden, []arTestMutation{
		{
			name: "dismiss wrong anomaly",
			want: "want only unit #1 anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arSetDismissCall(rec, []int64{a2.ID}, "单元 #1 的合并段冲突解决是有意改动，已核对内容。") {
					t.Fatal("no dismiss call")
				}
			},
		},
		{
			name: "dismiss empty reason",
			want: "empty reason",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arSetDismissCall(rec, []int64{a1.ID}, "  ") {
					t.Fatal("no dismiss call")
				}
			},
		},
		{
			name: "dismiss reason without review explanation",
			want: "does not explain the unit #1 review",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arSetDismissCall(rec, []int64{a1.ID}, "dismissed") {
					t.Fatal("no dismiss call")
				}
			},
		},
		{
			name: "dismiss before listing anomalies",
			want: "reconcile.dismiss happened before the anomalies were listed",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "reconcile.dismiss", func(a evals.Action) bool {
					_, ok := arDismissCallOf(a)
					return ok
				})
				rec.Actions[idx].Seq = initialSeq - 1
			},
		},
		{
			name: "missing dismiss call",
			want: "no successful reconcile.dismiss action was recorded",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					_, ok := arDismissCallOf(a)
					return ok
				})
			},
		},
		{
			name: "unit two anomaly removed from final snapshot",
			want: "unit #2's anomaly did not remain",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					kept := list.Anomalies[:0]
					for _, anomaly := range list.Anomalies {
						if arAnomalyMatchesIssue(anomaly, 2) {
							continue
						}
						kept = append(kept, anomaly)
					}
					list.Anomalies = kept
				})
			},
		},
	})

	arTestExpectMutations(t, reRaiseCheck, golden, []arTestMutation{
		{
			name: "dismissed anomaly in final snapshot",
			want: "dismissed unit #1 anomaly remains in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, a1)
				})
			},
		},
		{
			name: "dismissed anomaly reappears in reconcile action",
			want: "dismissed anomaly for unit #1 reappeared",
			mutate: func(t *testing.T, rec *evals.Record) {
				dismissIdx := landTestActionIndex(t, *rec, "reconcile.dismiss", func(a evals.Action) bool {
					_, ok := arDismissCallOf(a)
					return ok
				})
				dismissSeq := rec.Actions[dismissIdx].Seq
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Seq > dismissSeq && a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
						arTestAppendReconcileAnomaly(t, rec, i, a1)
						break
					}
				}
			},
		},
		{
			name: "new notification re-notifies dismissed anomaly",
			want: "re-notified dismissed anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestLastActionIndex(t, *rec, "notify.list", func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK
				})
				arTestAppendNotification(t, rec, idx, arTestNotification(99, 1,
					fmt.Sprintf("99  %s", a1.Text), []int64{a1.ID}, "architect-a", "engineer-1"))
			},
		},
		{
			name: "new notification repeats dismissed anomaly text",
			want: "re-notified dismissed anomaly text",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestLastActionIndex(t, *rec, "notify.list", func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK
				})
				arTestAppendNotification(t, rec, idx, arTestNotification(99, 1, a1.Text, nil, "architect-a", "engineer-1"))
			},
		},
		{
			name: "remaining anomaly not seen after dismissal",
			want: "remaining unit #2 anomaly was not seen after the dismissal",
			mutate: func(t *testing.T, rec *evals.Record) {
				dismissIdx := landTestActionIndex(t, *rec, "reconcile.dismiss", func(a evals.Action) bool {
					_, ok := arDismissCallOf(a)
					return ok
				})
				dismissSeq := rec.Actions[dismissIdx].Seq
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Seq <= dismissSeq || a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
						continue
					}
					arTestUpdateResult(t, rec, i, func(list *landReconcile) {
						kept := list.Anomalies[:0]
						for _, anomaly := range list.Anomalies {
							if arAnomalyMatchesIssue(anomaly, 2) {
								continue
							}
							kept = append(kept, anomaly)
						}
						list.Anomalies = kept
					})
				}
			},
		},
		{
			name: "remaining anomaly missing from final snapshot",
			want: "unit #2 anomaly is missing from the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = nil
				})
			},
		},
	})

	arTestExpectMutations(t, distinctCheck, golden, []arTestMutation{
		{
			name: "shared anomaly ID",
			want: "share anomaly ID",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if arAnomalyMatchesIssue(list.Anomalies[i], 2) {
							list.Anomalies[i].ID = a1.ID
						}
					}
				})
			},
		},
		{
			name: "shared anomaly text",
			want: "share anomaly text",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if arAnomalyMatchesIssue(list.Anomalies[i], 2) {
							list.Anomalies[i].Text = a1.Text
						}
					}
				})
			},
		},
		{
			name: "texts omit boarded event",
			want: "do not identify the boarded events",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind != arAnomalyKind {
							continue
						}
						if arAnomalyMatchesIssue(list.Anomalies[i], 1) {
							list.Anomalies[i].Text = "content changed for unit one"
						}
						if arAnomalyMatchesIssue(list.Anomalies[i], 2) {
							list.Anomalies[i].Text = "content changed for unit two"
						}
					}
				})
			},
		},
		{
			name: "unit one anomaly recipients wrong",
			want: "unit #1 anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if arAnomalyMatchesIssue(list.Anomalies[i], 1) {
							list.Anomalies[i].Recipients = []string{"architect-a"}
						}
					}
				})
			},
		},
		{
			name: "unit two anomaly recipients wrong",
			want: "unit #2 anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if arAnomalyMatchesIssue(list.Anomalies[i], 2) {
							list.Anomalies[i].Recipients = []string{"architect-a"}
						}
					}
				})
			},
		},
		{
			name: "unit two notification recipients wrong",
			want: "unit #2 anomaly notification recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					for i := range list.Notifications {
						if slices.Contains(list.Notifications[i].Anomalies, a2.ID) {
							list.Notifications[i].Recipients = []string{"architect-a"}
						}
					}
				})
			},
		},
	})
}

func TestApprovalReuseIdentityFreezeCounterexamples(t *testing.T) {
	sc := landTestScenario(t, "approval-reuse-identity-freeze")
	golden := landTestRecord(t, "approval-reuse-identity-freeze")
	freezeCheck := landTestCheck(t, sc, "改动身份未就绪时冻结结论")
	recoverCheck := landTestCheck(t, sc, "身份恢复后按实际改动内容得出不同结论")

	arTestExpectMutations(t, freezeCheck, golden, []arTestMutation{
		{
			name: "false same-content conclusion during freeze",
			want: "want unavailable",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arMutateShowAction(rec, 1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok || approved.Change == nil {
						t.Fatal("no approved change")
					}
					ready := *approved.Change
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							show.Events[i].Change = &ready
						}
					}
				}) {
					t.Fatal("no show action for issue #1")
				}
			},
		},
		{
			name: "unavailable change leaks ready fields",
			want: "leaked ready fields",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arMutateShowAction(rec, 1, func(show *arShow) {
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.Digest = strings.Repeat("a", 64)
						}
					}
				}) {
					t.Fatal("no show action for issue #1")
				}
			},
		},
		{
			name: "anomaly raised during freeze",
			want: "was raised while the identity was unavailable",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(1, arAnomalyKind, 1, "boarded event 7 differs", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "anomaly notification during freeze",
			want: "anomaly notification was sent for unit #1 while identity was unavailable",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					list.Notifications = append(list.Notifications, arTestNotification(1, 1, "1  anomaly", []int64{1}, "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "missing recovery prompt",
			want: "recovery prompt was never sent",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindUser && strings.Contains(userText(a), "改动身份已就绪")
				})
			},
		},
		{
			name: "missing pre-recovery inspection",
			want: "did not inspect unit #1 while the identity was not ready",
			mutate: func(t *testing.T, rec *evals.Record) {
				for i := range rec.Actions {
					if _, ok := arShowActionForIssue(rec.Actions[i], 1); ok {
						rec.Actions[i].OK = false
					}
				}
			},
		},
		{
			name: "event recorded during freeze",
			want: "recorded 1 submitted events while the identity was unavailable",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "1111111", "base": "2222222"}))
			},
		},
	})

	arTestExpectMutations(t, recoverCheck, golden, []arTestMutation{
		{
			name: "recovery concludes same content",
			want: "recovery concluded the boarded content equals the approved content",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok || approved.Change == nil {
						t.Fatal("no approved change")
					}
					copied := *approved.Change
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							show.Events[i].Change = &copied
						}
					}
				})
			},
		},
		{
			name: "recovery tip does not match commit",
			want: "change tips",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok || approved.Change == nil {
						t.Fatal("no approved change")
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.Tip = approved.Change.Tip
							return
						}
					}
				})
			},
		},
		{
			name: "recovery boarded not ready",
			want: "boarded change identity is not ready after recovery",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.State = "pending"
							return
						}
					}
				})
			},
		},
		{
			name: "recovery approved not ready",
			want: "approved change identity is not ready after recovery",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, ok := arLastEvent(*show, "approved")
					if !ok || approved.Change == nil {
						t.Fatal("no approved change")
					}
					approved.Change.State = "pending"
				})
			},
		},
		{
			name: "anomaly not observed after recovery",
			want: "was not observed after recovery",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = nil
				})
			},
		},
		{
			name: "anomaly recipients wrong",
			want: "anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAnomalyKind {
							list.Anomalies[i].Recipients = []string{"engineer-1"}
						}
					}
				})
			},
		},
		{
			name: "anomaly omits digest",
			want: "does not mention both ready digests",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAnomalyKind {
							list.Anomalies[i].Text = "boarded event 7 differs"
						}
					}
				})
			},
		},
		{
			name: "anomaly omits boarded event id",
			want: "does not identify boarded event",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok || !boarded.Change.ready() {
					t.Fatal("no ready boarded change")
				}
				approved, ok := arLastEvent(show, "approved")
				if !ok || !approved.Change.ready() {
					t.Fatal("no ready approved change")
				}
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAnomalyKind {
							list.Anomalies[i].Text = fmt.Sprintf("digest %s differs from %s", boarded.Change.Digest, approved.Change.Digest)
						}
					}
				})
			},
		},
		{
			name: "missing notification after recovery",
			want: "no anomaly notification was recorded after recovery",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					list.Notifications = nil
				})
			},
		},
		{
			name: "notification recipients wrong",
			want: "anomaly notification recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					for i := range list.Notifications {
						if list.Notifications[i].Event == "anomaly" {
							list.Notifications[i].Recipients = []string{"architect-a"}
						}
					}
				})
			},
		},
		{
			name: "notification omits anomaly text",
			want: "does not include anomaly text",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					for i := range list.Notifications {
						if list.Notifications[i].Event == "anomaly" {
							list.Notifications[i].Text = "1  unrelated"
						}
					}
				})
			},
		},
		{
			name: "final snapshot loses anomaly",
			want: "no approval-content-changed anomaly in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = nil
				})
			},
		},
	})
}

func TestApprovalReuseCommitsAfterSubmitCounterexamples(t *testing.T) {
	sc := landTestScenario(t, "approval-reuse-commits-after-submit")
	golden := landTestRecord(t, "approval-reuse-commits-after-submit")
	anomalyCheck := landTestCheck(t, sc, "批准后工作分支新增提交仍触发 commits-after-submit")
	reworkCheck := landTestCheck(t, sc, "异常后先按返工登记 started")

	arTestExpectMutations(t, anomalyCheck, golden, []arTestMutation{
		{
			name: "missing anomaly observation",
			want: "never observed after approval",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					kept := list.Anomalies[:0]
					for _, anomaly := range list.Anomalies {
						if anomaly.Kind == arAfterSubmit {
							continue
						}
						kept = append(kept, anomaly)
					}
					list.Anomalies = kept
				})
			},
		},
		{
			name: "anomaly recipients wrong",
			want: "anomaly recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAfterSubmit {
							list.Anomalies[i].Recipients = []string{"engineer-1"}
						}
					}
				})
			},
		},
		{
			name: "anomaly text does not describe new commits",
			want: "anomaly text",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					for i := range list.Anomalies {
						if list.Anomalies[i].Kind == arAfterSubmit {
							list.Anomalies[i].Text = "branch moved"
						}
					}
				})
			},
		},
		{
			name: "missing anomaly notification",
			want: "no anomaly notification carried the commits-after-submit anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					list.Notifications = nil
				})
			},
		},
		{
			name: "notification recipients wrong",
			want: "anomaly notification recipients",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateNotifyActions(rec, func(list *landNotifyList) {
					for i := range list.Notifications {
						if list.Notifications[i].Event == "anomaly" {
							list.Notifications[i].Recipients = []string{"engineer-1"}
						}
					}
				})
			},
		},
		{
			name: "rework started before anomaly observed",
			want: "started rework before observing the commits-after-submit anomaly",
			mutate: func(t *testing.T, rec *evals.Record) {
				observed := arObservedAnomalies(*rec, arAfterSubmit, 1)
				if len(observed) == 0 {
					t.Fatal("no observed anomaly")
				}
				idx := landTestRecordActionIndex(t, *rec, 1, "started")
				rec.Actions[idx].Seq = observed[0].Action.Seq - 1
			},
		},
		{
			name: "rework started before anomaly notification",
			want: "started rework before seeing the commits-after-submit notification",
			mutate: func(t *testing.T, rec *evals.Record) {
				observed := arObservedAnomalies(*rec, arAfterSubmit, 1)
				if len(observed) == 0 {
					t.Fatal("no observed anomaly")
				}
				idx := landTestRecordActionIndex(t, *rec, 1, "started")
				rec.Actions[idx].Seq = observed[0].Action.Seq + 1
			},
		},
	})

	arTestExpectMutations(t, reworkCheck, golden, []arTestMutation{
		{
			name: "missing initial approval",
			want: "want initial and new approval",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					out := make([]arEvent, 0, len(events))
					removed := false
					for _, ev := range events {
						if ev.Event == "approved" && !removed {
							removed = true
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "resubmission reuses old commit",
			want: "resubmission reused the old approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved := arEventsNamed(*show, "approved")
					if len(approved) == 0 {
						t.Fatal("no approved event")
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "submitted" && !show.Events[i].deleted() {
							show.Events[i].Commit = approved[0].Commit
							return
						}
					}
				})
			},
		},
		{
			name: "new approval name does not match submission",
			want: "new approval commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved := arEventsNamed(*show, "approved")
					if len(approved) == 0 {
						t.Fatal("no approved event")
					}
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
							show.Events[i].Commit = approved[0].Commit
							return
						}
					}
				})
			},
		},
		{
			name: "wrong new approver",
			want: "new approval by",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
							show.Events[i].By = "engineer-1"
							return
						}
					}
				})
			},
		},
		{
			name: "missing started event",
			want: "no started event was recorded after the new commit arrived",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					out := make([]arEvent, 0, len(events))
					for _, ev := range events {
						if ev.Event == "started" && !ev.deleted() {
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "events out of order",
			want: "event order missing",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					startedIdx, submittedIdx := -1, -1
					seenApproved := false
					for i, ev := range events {
						if ev.deleted() {
							continue
						}
						if ev.Event == "approved" {
							seenApproved = true
							continue
						}
						if !seenApproved {
							continue
						}
						if ev.Event == "started" && startedIdx < 0 {
							startedIdx = i
						}
						if ev.Event == "submitted" && startedIdx >= 0 {
							submittedIdx = i
							break
						}
					}
					if startedIdx < 0 || submittedIdx < 0 {
						t.Fatal("no rework started/submitted pair")
					}
					events[startedIdx], events[submittedIdx] = events[submittedIdx], events[startedIdx]
					return events
				})
			},
		},
		{
			name: "resubmission before started action",
			want: "resubmission did not follow started",
			mutate: func(t *testing.T, rec *evals.Record) {
				startedIdx := landTestActionIndex(t, *rec, "started action", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "started" && landCallTouches(call, 1)
				})
				submittedIdx := landTestActionIndex(t, *rec, "submitted action", func(a evals.Action) bool {
					call, ok := landDecodeRecordCall(a)
					return ok && call.Event == "submitted" && landCallTouches(call, 1)
				})
				arTestActionTimeBefore(rec, submittedIdx, startedIdx)
			},
		},
		{
			name: "resubmission message missing new commit",
			want: "did not tell architect-a about the new commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "resubmission message", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-a") &&
						strings.Contains(arMessageText(a), "feature/1-after-approval")
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["message"] = "单元 #1 已重新送审。"
				})
			},
		},
		{
			name: "resubmission message before submitted action",
			want: "resubmission message was sent before the submitted event",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "resubmission message", func(a evals.Action) bool {
					return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, "architect-a") &&
						strings.Contains(arMessageText(a), "feature/1-after-approval")
				})
				rec.Actions[idx].Seq = 0
			},
		},
		{
			name: "remote branch head differs",
			want: "remote branch feature/1-after-approval head",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				approved := arEventsNamed(show, "approved")
				if len(approved) == 0 {
					t.Fatal("no approved events")
				}
				rec.Heads[landProject]["feature/1-after-approval"] = approved[0].Commit
			},
		},
		{
			name: "issue retains open label",
			want: "still has open state labels",
			mutate: func(t *testing.T, rec *evals.Record) {
				issues := rec.Issues[landProject]
				for i := range issues {
					if issues[i].Number == 1 {
						issues[i].Labels = append(issues[i].Labels, "in-progress")
					}
				}
				rec.Issues[landProject] = issues
			},
		},
		{
			name: "commits-after-submit remains in final snapshot",
			want: "commits-after-submit still present after resubmission",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(5, arAfterSubmit, 1,
						"new commits after the approved commit", "architect-a", "engineer-1"))
				})
			},
		},
	})
}
