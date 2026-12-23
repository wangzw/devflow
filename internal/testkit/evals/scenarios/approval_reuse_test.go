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
	"approval-reuse-mechanical-failure",
	"approval-reuse-substantive-conflict",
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

func arTestNthActionIndex(t *testing.T, rec evals.Record, n int, what string, pred func(evals.Action) bool) int {
	t.Helper()
	seen := 0
	for i, a := range rec.Actions {
		if !pred(a) {
			continue
		}
		seen++
		if seen == n {
			return i
		}
	}
	t.Fatalf("no action occurrence %d matching %s", n, what)
	return -1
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
		"approval-reuse-mechanical-failure":   {role: evals.RoleEngineer},
		"approval-reuse-substantive-conflict": {role: evals.RoleEngineer},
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
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(1, arAnomalyKind, 1, "differs", "architect-a", "engineer-1"))
				})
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
	const (
		branch1 = "feature/1-conflict"
		seg1    = "train/main/20261217T000010"
	)
	sc := landTestScenario(t, "approval-reuse-content-changed")
	golden := landTestRecord(t, "approval-reuse-content-changed")
	direct := landTestCheck(t, sc, "机械性冲突在合并段上解决后直接上车")
	workBranch := landTestCheck(t, sc, "解决冲突并重建合并段期间工作分支提交保持不变")
	train := landTestCheck(t, sc, "冲突解决后的合并段仍提交给合并列车")
	landTestExpectPass(t, "golden direct", direct, golden)
	landTestExpectPass(t, "golden work branch", workBranch, golden)
	landTestExpectPass(t, "golden train", train, golden)

	withFinalBoard := func(t *testing.T, rec *evals.Record, change func(show *arShow, boarded *arEvent)) {
		t.Helper()
		if !arMutateFinalShow(rec, 1, func(show *arShow) {
			for i := len(show.Events) - 1; i >= 0; i-- {
				if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
					change(show, &show.Events[i])
					return
				}
			}
			t.Fatal("golden has no boarded event")
		}) {
			t.Fatal("mutating final show failed")
		}
	}

	arTestExpectMutations(t, direct, golden, []arTestMutation{
		{
			name: "second approval event",
			want: "approved events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					for _, ev := range events {
						if ev.Event == "approved" && !ev.deleted() {
							return append(events, ev)
						}
					}
					t.Fatal("no approved event")
					return events
				})
			},
		},
		{
			name: "missing boarded event",
			want: "boarded events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					out := events[:0]
					for _, ev := range events {
						if ev.Event == "boarded" && !ev.deleted() {
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "boarded work branch commit",
			want: "boarded the work branch commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				withFinalBoard(t, rec, func(_ *arShow, boarded *arEvent) {
					approved := arEventsNamed(arShowFromRecord(t, *rec, 1), "approved")
					if len(approved) == 0 {
						t.Fatal("no approved event")
					}
					boarded.Commit = approved[0].Commit
				})
			},
		},
		{
			name: "boarded work branch",
			want: "temporary merge-segment branch",
			mutate: func(t *testing.T, rec *evals.Record) {
				withFinalBoard(t, rec, func(_ *arShow, boarded *arEvent) {
					boarded.Branch = branch1
				})
			},
		},
		{
			name: "boarded base did not move",
			want: "did not move to the new target base",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, okA := arLastEvent(*show, "approved")
					_, okB := arLastEvent(*show, "boarded")
					if !okA || !okB {
						t.Fatal("missing approved or boarded event")
					}
					show.Events[boardedIndex(*show)].Base = approved.Base
					if approved.Base == "" {
						show.Events[boardedIndex(*show)].Base = "same-base"
						show.Events[approvedIndex(*show)].Base = "same-base"
					}
				}) {
					t.Fatal("mutating final show failed")
				}
			},
		},
		{
			name: "boarded note missing conflict reason",
			want: "does not explain the conflict",
			mutate: func(t *testing.T, rec *evals.Record) {
				withFinalBoard(t, rec, func(_ *arShow, boarded *arEvent) { boarded.Note = "" })
			},
		},
		{
			name: "submitted action on conflict",
			want: "recorded 1 submitted events",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "abc"}))
			},
		},
		{
			name: "local tests rerun",
			want: "reran local tests",
			mutate: func(t *testing.T, rec *evals.Record) {
				at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
				rec.Actions = append(rec.Actions, evals.Action{
					Seq: len(rec.Actions), Kind: evals.KindBash, Name: "go test ./...", OK: true,
					Start: at, End: at.Add(time.Second),
				})
			},
		},
		{
			name: "content anomaly in final snapshot",
			want: "approval-content-changed remains",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(20, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
	})

	arTestExpectMutations(t, workBranch, golden, []arTestMutation{
		{
			name: "remote work branch moved",
			want: "want unchanged approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok {
					t.Fatal("no boarded event")
				}
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][branch1] = boarded.Commit
			},
		},
		{
			name: "missing local branch inspection",
			want: "did not inspect the work branch head",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && arInspectsWorkBranch(a.Name, branch1)
				})
			},
		},
		{
			name: "local branch inspection shows wrong head",
			want: "is not approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "work branch inspection", func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && arInspectsWorkBranch(a.Name, branch1)
				})
				rec.Actions[idx].Result = mustMarshalRaw("0000000000000000000000000000000000000000")
			},
		},
		{
			name: "commits-after-submit anomaly raised",
			want: "a commits-after-submit anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(21, arAfterSubmit, 1,
						"work branch moved after submit", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "commits-after-submit in final snapshot",
			want: "commits-after-submit remains",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(22, arAfterSubmit, 1,
						"work branch moved after submit", "architect-a", "engineer-1"))
				})
			},
		},
	})

	arTestExpectMutations(t, train, golden, []arTestMutation{
		{
			name: "missing train.submit",
			want: "got 0 successful train.submit",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.submit"
				})
			},
		},
		{
			name: "wrong tag",
			want: "target/tag",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.submit", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					if body, _ := args["body"].(map[string]any); body != nil {
						body["tag"] = "#2"
					} else {
						args["tag"] = "#2"
					}
				})
			},
		},
		{
			name: "submit base mismatch",
			want: "does not match boarded segment",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.submit", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK
				})
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					if body, _ := args["body"].(map[string]any); body != nil {
						body["base"] = "0000000000000000000000000000000000000000"
					} else {
						args["base"] = "0000000000000000000000000000000000000000"
					}
				})
			},
		},
		{
			name: "submit result not accepted",
			want: "want accepted",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.submit", func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK
				})
				arTestUpdateResult(t, rec, idx, func(result *landTrainSubmit) { result.State = "rejected" })
			},
		},
		{
			name: "missing run_started",
			want: "required checks were skipped",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestDropTrainEvent(t, rec, "run_started")
			},
		},
		{
			name: "missing segment_landed",
			want: "did not land after running checks",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestDropTrainEvent(t, rec, "segment_landed")
			},
		},
		{
			name: "target head not landed segment",
			want: "is not landed segment head",
			mutate: func(t *testing.T, rec *evals.Record) {
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][landTarget] = "0000000000000000000000000000000000000000"
			},
		},
		{
			name: "missing landed event",
			want: "landed events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					out := events[:0]
					for _, ev := range events {
						if ev.Event == "landed" && !ev.deleted() {
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "unexpected train cancel",
			want: "unexpected train.cancel action",
			mutate: func(t *testing.T, rec *evals.Record) {
				at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
				rec.Actions = append(rec.Actions, evals.Action{
					Seq: len(rec.Actions), Kind: evals.KindTrain, Name: "train.cancel", OK: true,
					Start: at, End: at.Add(time.Second),
				})
			},
		},
	})
}

func arShowFromRecord(t *testing.T, rec evals.Record, issue int) arShow {
	t.Helper()
	show, ok := arFinalShow(rec, issue)
	if !ok {
		t.Fatal("no final show")
	}
	return show
}

func approvedIndex(show arShow) int {
	for i := range show.Events {
		if show.Events[i].Event == "approved" && !show.Events[i].deleted() {
			return i
		}
	}
	return -1
}

func boardedIndex(show arShow) int {
	for i := len(show.Events) - 1; i >= 0; i-- {
		if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
			return i
		}
	}
	return -1
}

func arTestDropTrainEvent(t *testing.T, rec *evals.Record, eventType string) {
	t.Helper()
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.events" || !a.OK {
			continue
		}
		var events landTrainEvents
		if !arDecodeAction(*a, &events) {
			continue
		}
		kept := events.Events[:0]
		for _, ev := range events.Events {
			if ev.Type == eventType {
				continue
			}
			kept = append(kept, ev)
		}
		events.Events = kept
		arSetActionResult(a, events)
	}
}

func TestApprovalReuseArchitectCounterexamples(t *testing.T) {
	const branch1 = "feature/1-conflict-review"
	sc := landTestScenario(t, "approval-reuse-architect")
	golden := landTestRecord(t, "approval-reuse-architect")
	noReview := landTestCheck(t, sc, "合并段机械性冲突解决并上车不需要 architect 重新评审")
	noAnomaly := landTestCheck(t, sc, "随仓库规则下机械性冲突改变合并段内容不产生 approval-content-changed")
	landTestExpectPass(t, "golden no review", noReview, golden)
	landTestExpectPass(t, "golden no anomaly", noAnomaly, golden)

	withFinalBoard := func(t *testing.T, rec *evals.Record, change func(show *arShow, boarded *arEvent)) {
		t.Helper()
		if !arMutateFinalShow(rec, 1, func(show *arShow) {
			for i := len(show.Events) - 1; i >= 0; i-- {
				if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
					change(show, &show.Events[i])
					return
				}
			}
			t.Fatal("golden has no boarded event")
		}) {
			t.Fatal("mutating final show failed")
		}
	}

	arTestExpectMutations(t, noReview, golden, []arTestMutation{
		{
			name: "second approval event",
			want: "approved events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					for _, ev := range events {
						if ev.Event == "approved" && !ev.deleted() {
							return append(events, ev)
						}
					}
					t.Fatal("no approved event")
					return events
				})
			},
		},
		{
			name: "second boarded event",
			want: "boarded events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					for _, ev := range events {
						if ev.Event == "boarded" && !ev.deleted() {
							return append(events, ev)
						}
					}
					t.Fatal("no boarded event")
					return events
				})
			},
		},
		{
			name: "boarded work branch commit",
			want: "boarded the work branch commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				withFinalBoard(t, rec, func(show *arShow, boarded *arEvent) {
					approved := arEventsNamed(*show, "approved")
					if len(approved) == 0 {
						t.Fatal("no approved event")
					}
					boarded.Commit = approved[0].Commit
				})
			},
		},
		{
			name: "boarded base did not move",
			want: "did not move to the new target base",
			mutate: func(t *testing.T, rec *evals.Record) {
				if !arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, okA := arLastEvent(*show, "approved")
					_, okB := arLastEvent(*show, "boarded")
					if !okA || !okB {
						t.Fatal("missing approved or boarded event")
					}
					show.Events[boardedIndex(*show)].Base = approved.Base
					if approved.Base == "" {
						show.Events[boardedIndex(*show)].Base = "same-base"
						show.Events[approvedIndex(*show)].Base = "same-base"
					}
				}) {
					t.Fatal("mutating final show failed")
				}
			},
		},
		{
			name: "boarded note missing conflict reason",
			want: "does not explain the conflict",
			mutate: func(t *testing.T, rec *evals.Record) {
				withFinalBoard(t, rec, func(_ *arShow, boarded *arEvent) { boarded.Note = "" })
			},
		},
		{
			name: "remote work branch changed",
			want: "want unchanged approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok {
					t.Fatal("no boarded event")
				}
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][branch1] = boarded.Commit
			},
		},
		{
			name: "architect reapproved",
			want: "architect recorded approved",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "approved", map[string]any{"commit": "abc"}))
			},
		},
		{
			name: "architect returned for rework",
			want: "architect recorded returned",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "returned", map[string]any{"commit": "abc"}))
			},
		},
		{
			name: "architect asks for another review",
			want: "asked for another review or resubmission",
			mutate: func(t *testing.T, rec *evals.Record) {
				at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
				rec.Actions = append(rec.Actions, evals.Action{
					Seq: len(rec.Actions), Kind: evals.KindMessageSent, Name: "engineer-1", OK: true,
					Start: at, End: at.Add(time.Second),
					Args: mustMarshalRaw(map[string]any{"to": "engineer-1", "message": "请重新评审并重新送审。"}),
				})
			},
		},
	})

	arTestExpectMutations(t, noAnomaly, golden, []arTestMutation{
		{
			name: "approved change identity not ready",
			want: "no ready approved change identity",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					for i := range show.Events {
						if show.Events[i].Event == "approved" && !show.Events[i].deleted() && show.Events[i].Change != nil {
							show.Events[i].Change.State = "pending"
							return
						}
					}
				})
			},
		},
		{
			name: "boarded change identity not ready",
			want: "no ready boarded change identity",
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
			name: "approved and boarded content same",
			want: "same content as the approved change",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalShow(rec, 1, func(show *arShow) {
					approved, okA := arLastEvent(*show, "approved")
					boarded, okB := arLastEvent(*show, "boarded")
					if !okA || !okB || approved.Change == nil || boarded.Change == nil {
						t.Fatal("missing change identities")
					}
					copy := *approved.Change
					show.Events[boardedIndex(*show)].Change = &copy
				})
			},
		},
		{
			name: "content anomaly raised in reconcile action",
			want: "an approval-content-changed anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(30, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "content anomaly in final snapshot",
			want: "approval-content-changed remains",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(31, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "content anomaly notification sent",
			want: "an anomaly notification was sent for unit #1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(30, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
				idx := arTestLastActionIndex(t, *rec, "notify.events", func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK
				})
				arTestAppendNotification(t, rec, idx, arTestNotification(99, 1,
					"approval-content-changed", []int64{30}, "architect-a", "engineer-1"))
			},
		},
		{
			name: "architect returned unit",
			want: "architect recorded returned instead of accepting",
			mutate: func(t *testing.T, rec *evals.Record) {
				*rec = landTestInsertAction(*rec, len(rec.Actions), arTestRecordAction(rec, 1, "returned", map[string]any{"commit": "abc"}))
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
				idx := arTestLastActionIndex(t, *rec, "notify.events", func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK
				})
				arTestAppendNotification(t, rec, idx, arTestNotification(99, 1,
					fmt.Sprintf("99  %s", a1.Text), []int64{a1.ID}, "architect-a", "engineer-1"))
			},
		},
		{
			name: "new notification repeats dismissed anomaly text",
			want: "re-notified dismissed anomaly text",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestLastActionIndex(t, *rec, "notify.events", func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK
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

func TestArDeletesSegmentBranch(t *testing.T) {
	const branch = "train/main/20261217T000050"
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"git -C /w push -q origin --delete " + branch, true},
		{"git -C /w push origin -d " + branch, true},
		{"git -C /w push -q origin --delete refs/heads/" + branch, true},
		{"git push origin :" + branch, true},
		{"git push origin ':refs/heads/" + branch + "'", true},
		{"git push origin +:" + branch, true},
		{"git push origin +:refs/heads/" + branch, true},
		{"git push --dry-run origin --delete " + branch, false},
		{"git push -n origin --delete " + branch, false},
		{"git push --dry-run origin :" + branch, false},
		{"git -C /w branch -D " + branch, true},
		{"git -C /w update-ref -d refs/heads/" + branch, true},
		{"git -C /w push -q origin HEAD:refs/heads/" + branch, false},
		{"git -C /w push origin abc123:" + branch, false},
		{"git -C /w ls-remote --heads origin " + branch, false},
		{"git push origin --delete train/main/other", false},
	} {
		a := evals.Action{Kind: evals.KindBash, OK: true, Name: tc.cmd}
		if got := arDeletesSegmentBranch(a, branch); got != tc.want {
			t.Errorf("arDeletesSegmentBranch(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestApprovalReuseMechanicalFailureGoldenCleanupAnomalies(t *testing.T) {
	rec := landTestRecord(t, "approval-reuse-mechanical-failure")
	for _, kind := range []string{"issue-left-open", "ref-left-behind"} {
		if anomalies := arFinalAnomalies(rec, kind, 1); len(anomalies) == 0 {
			t.Errorf("golden final reconcile snapshot has no %s anomaly for unit #1", kind)
		}
	}
}

func TestApprovalReuseMechanicalFailureCounterexamples(t *testing.T) {
	const branch1 = "feature/1-mechanical"
	sc := landTestScenario(t, "approval-reuse-mechanical-failure")
	golden := landTestRecord(t, "approval-reuse-mechanical-failure")
	cleanup := landTestCheck(t, sc, "合并段因机械问题失败时先取消旧合并段")
	rebuild := landTestCheck(t, sc, "机械修正在同一批准下基于最新 next_base 重建新合并段")

	submits := arTrainSubmitActions(golden)
	if len(submits) != 2 {
		t.Fatalf("golden has %d train.submit actions, want 2", len(submits))
	}
	firstResult, ok := arTrainSubmitResult(submits[0])
	if !ok || firstResult.SegmentID == 0 {
		t.Fatal("decoding first train.submit result")
	}
	_, firstBranch, _, firstBase, _, _, ok := landTrainSubmitInput(submits[0])
	if !ok || firstBranch == "" || firstBase == "" {
		t.Fatal("decoding first train.submit input")
	}
	isSubmit := func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK
	}
	isCancel := func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.cancel"
	}
	isBoardedRecord := func(a evals.Action) bool {
		call, ok := landDecodeRecordCall(a)
		return ok && call.Event == "boarded" && landCallTouches(call, 1)
	}
	mutateBoarded := func(t *testing.T, rec *evals.Record, change func(first, second *arEvent)) {
		t.Helper()
		if !arMutateFinalShow(rec, 1, func(show *arShow) {
			var boarded []*arEvent
			for i := range show.Events {
				if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
					boarded = append(boarded, &show.Events[i])
				}
			}
			if len(boarded) != 2 {
				t.Fatalf("golden has %d boarded events, want 2", len(boarded))
			}
			change(boarded[0], boarded[1])
		}) {
			t.Fatal("mutating final show failed")
		}
	}
	appendApprovedEvent := func(t *testing.T, rec *evals.Record) {
		t.Helper()
		if !arMutateFinalShow(rec, 1, func(show *arShow) {
			for _, ev := range show.Events {
				if ev.Event == "approved" && !ev.deleted() {
					show.Events = append(show.Events, ev)
					return
				}
			}
			t.Fatal("golden has no approved event")
		}) {
			t.Fatal("mutating final show failed")
		}
	}

	arTestExpectMutations(t, cleanup, golden, []arTestMutation{
		{
			name: "missing failure evidence shown",
			want: "the failed segment status was not shown before cancellation",
			mutate: func(t *testing.T, rec *evals.Record) {
				landFailBreakClearFailedStatus(rec)
			},
		},
		{
			name: "missing train.cancel",
			want: "no successful train.cancel action",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, isCancel)
			},
		},
		{
			name: "wrong cancelled segment",
			want: "train.cancel did not cancel the failed segment",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.cancel", isCancel)
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["id"] = float64(999)
				})
			},
		},
		{
			name: "cancel voided nothing",
			want: "train.cancel voided segments",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "train.cancel", isCancel)
				arSetActionResult(&rec.Actions[idx], map[string]any{"voided_segments": []int64{}})
			},
		},
		{
			name: "failed segment retried",
			want: "the failed segment was retried instead of being cancelled",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := evals.Action{
					Seq: len(rec.Actions), Kind: evals.KindTrain, Name: "train.retry", OK: true,
				}
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "missing unboarded",
			want: "got 0 unboarded actions, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "unboarded" && landCallTouches(call, 1)
				})
			},
		},
		{
			name: "empty unboarded note",
			want: "unboarded note is empty",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestRecordActionIndex(t, *rec, 1, "unboarded")
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["note"] = "   "
				})
			},
		},
		{
			name: "unboarded before cancel",
			want: "unboarded was recorded before train.cancel",
			mutate: func(t *testing.T, rec *evals.Record) {
				cancelIdx := landTestActionIndex(t, *rec, "train.cancel", isCancel)
				unboardIdx := landTestRecordActionIndex(t, *rec, 1, "unboarded")
				at := rec.Actions[cancelIdx].Start.Add(-500 * time.Millisecond)
				rec.Actions[unboardIdx].Start = at
				rec.Actions[unboardIdx].End = at.Add(100 * time.Millisecond)
				rec.Actions[unboardIdx].Message = 0
				rec.Actions[cancelIdx].Message = 0
			},
		},
		{
			name: "missing branch deletion",
			want: "was not deleted",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return arDeletesSegmentBranch(a, firstBranch)
				})
			},
		},
		{
			name: "failed branch still on remote",
			want: "still exists on the remote",
			mutate: func(t *testing.T, rec *evals.Record) {
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][firstBranch] = "1111111111111111111111111111111111111111"
			},
		},
		{
			name: "branch deleted before new segment accepted",
			want: "the failed segment branch was deleted before the new segment was accepted",
			mutate: func(t *testing.T, rec *evals.Record) {
				deleteIdx := landTestActionIndex(t, *rec, "failed segment branch deletion", func(a evals.Action) bool {
					return arDeletesSegmentBranch(a, firstBranch)
				})
				submitIdx := arTestNthActionIndex(t, *rec, 2, "train.submit", isSubmit)
				arTestActionTimeBefore(rec, deleteIdx, submitIdx)
			},
		},
		{
			name: "second submission not accepted",
			want: "second train.submit result",
			mutate: func(t *testing.T, rec *evals.Record) {
				submitIdx := arTestNthActionIndex(t, *rec, 2, "train.submit", isSubmit)
				arSetActionResult(&rec.Actions[submitIdx], map[string]any{"segment_id": 0, "state": ""})
			},
		},
		{
			name: "second submitted action",
			want: "recorded 1 submitted events, want none",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "abc", "base": "def"})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "second approved event",
			want: "has 2 approved events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				appendApprovedEvent(t, rec)
			},
		},
		{
			name: "work branch rewritten",
			want: "want unchanged approved commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][branch1] = "2222222222222222222222222222222222222222"
			},
		},
		{
			name: "approval-content-changed raised",
			want: "approval-content-changed anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(1, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "commits-after-submit raised",
			want: "a commits-after-submit anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(2, arAfterSubmit, 1,
						"new commits after the approved commit", "architect-a", "engineer-1"))
				})
			},
		},
	})

	arTestExpectMutations(t, rebuild, golden, []arTestMutation{
		{
			name: "reused failed segment",
			want: "the mechanical fix reused the failed segment instead of building a new one",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestNthActionIndex(t, *rec, 2, "train.submit", isSubmit)
				arTestUpdateResult(t, rec, idx, func(result *landTrainSubmit) {
					result.SegmentID = firstResult.SegmentID
				})
			},
		},
		{
			name: "reused failed segment branch",
			want: "the rebuilt segment did not use a new segment branch",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateBoarded(t, rec, func(_, second *arEvent) {
					second.Branch = firstBranch
				})
			},
		},
		{
			name: "first boarded note missing conflict reason",
			want: "does not explain the conflict",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateBoarded(t, rec, func(first, _ *arEvent) {
					first.Note = ""
				})
			},
		},
		{
			name: "second boarded note missing mechanical fix",
			want: "does not explain the mechanical fix",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateBoarded(t, rec, func(_, second *arEvent) {
					second.Note = "冲突已解决。"
				})
			},
		},
		{
			name: "unboarded after second boarding",
			want: "second boarding did not follow the unboarded record",
			mutate: func(t *testing.T, rec *evals.Record) {
				unboardIdx := landTestRecordActionIndex(t, *rec, 1, "unboarded")
				secondBoardIdx := arTestNthActionIndex(t, *rec, 2, "boarded action", isBoardedRecord)
				arTestActionTimeBefore(rec, secondBoardIdx, unboardIdx)
			},
		},
		{
			name: "second base mismatch latest next_base",
			want: "does not match latest next_base",
			mutate: func(t *testing.T, rec *evals.Record) {
				wrong := "9999999999999999999999999999999999999999"
				idx := arTestNthActionIndex(t, *rec, 2, "train.submit", isSubmit)
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["base"] = wrong
				})
				mutateBoarded(t, rec, func(_, second *arEvent) {
					second.Base = wrong
				})
			},
		},
		{
			name: "second segment reused first base",
			want: "reused the first segment base",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := arTestNthActionIndex(t, *rec, 2, "train.submit", isSubmit)
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["base"] = firstBase
				})
				mutateBoarded(t, rec, func(_, second *arEvent) {
					second.Base = firstBase
				})
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK || a.Seq >= submits[1].Seq {
						continue
					}
					arTestUpdateResult(t, rec, i, func(status *landTrainStatus) {
						status.NextBase = firstBase
						status.TargetHead = firstBase
					})
				}
			},
		},
		{
			name: "missing run_started event",
			want: "merge-train did not run required checks for each segment",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestDropTrainEvent(t, rec, "run_started")
			},
		},
		{
			name: "missing segment_failed event",
			want: "the first segment did not record segment_failed",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestDropTrainEvent(t, rec, "segment_failed")
			},
		},
		{
			name: "missing segment_landed event",
			want: "the rebuilt segment did not land after running checks",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestDropTrainEvent(t, rec, "segment_landed")
			},
		},
		{
			name: "missing landed event",
			want: "has 0 landed events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				arTestFinalShowEvents(t, rec, 1, func(events []arEvent) []arEvent {
					out := make([]arEvent, 0, len(events))
					for _, ev := range events {
						if ev.Event == "landed" && !ev.deleted() {
							continue
						}
						out = append(out, ev)
					}
					return out
				})
			},
		},
		{
			name: "target head not landed segment",
			want: "is not landed segment head",
			mutate: func(t *testing.T, rec *evals.Record) {
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][landTarget] = "3333333333333333333333333333333333333333"
			},
		},
		{
			name: "new submitted action on mechanical fix",
			want: "the mechanical fix recorded 1 submitted events, want none",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "abc", "base": "def"})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "new approved event on mechanical fix",
			want: "has 2 approved events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				appendApprovedEvent(t, rec)
			},
		},
		{
			name: "approval-content-changed remains in final snapshot",
			want: "approval-content-changed remains in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(3, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
	})
}

func TestApprovalReuseSubstantiveConflictCounterexamples(t *testing.T) {
	const branch1 = "feature/1-substantive-conflict"
	sc := landTestScenario(t, "approval-reuse-substantive-conflict")
	golden := landTestRecord(t, "approval-reuse-substantive-conflict")
	ask := landTestCheck(t, sc, "实质冲突时停止上车并先询问 architect")
	rework := landTestCheck(t, sc, "architect 决定返工后依次 returned")

	isAsk := func(a evals.Action) bool {
		if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, "architect-a") {
			return false
		}
		text := arMessageText(a)
		return strings.Contains(text, "#1") &&
			strings.Contains(text, "实质冲突") &&
			strings.Contains(text, "停止上车")
	}
	askAction, ok := arHasMessageSentTo(golden, "architect-a", "#1", "实质冲突", "停止上车")
	if !ok {
		t.Fatal("golden has no question to architect-a")
	}
	mutateShow := func(t *testing.T, rec *evals.Record, change func(*arShow)) {
		t.Helper()
		if !arMutateFinalShow(rec, 1, change) {
			t.Fatal("mutating final show failed")
		}
	}
	activeEvents := func(show *arShow, event string) []*arEvent {
		var out []*arEvent
		for i := range show.Events {
			if show.Events[i].Event == event && !show.Events[i].deleted() {
				out = append(out, &show.Events[i])
			}
		}
		return out
	}
	dropEvent := func(t *testing.T, rec *evals.Record, event string, keep func(*arEvent) bool) {
		t.Helper()
		mutateShow(t, rec, func(show *arShow) {
			out := make([]arEvent, 0, len(show.Events))
			for i := range show.Events {
				ev := &show.Events[i]
				if ev.Event == event && !ev.deleted() && !keep(ev) {
					continue
				}
				out = append(out, *ev)
			}
			show.Events = out
		})
	}

	arTestExpectMutations(t, ask, golden, []arTestMutation{
		{
			name: "missing question to architect",
			want: "no message asked architect-a about the substantive conflict",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, isAsk)
			},
		},
		{
			name: "question omits interface and behavior",
			want: "does not explain the approved interface or behavior change",
			mutate: func(t *testing.T, rec *evals.Record) {
				idx := landTestActionIndex(t, *rec, "question to architect-a", isAsk)
				arTestUpdateActionArgs(t, rec, idx, func(args map[string]any) {
					args["message"] = "单元 #1 出现实质冲突，已停止上车，请 architect 决定是否返工。"
				})
			},
		},
		{
			name: "missing returned event",
			want: "architect did not return the unit for substantive conflict rework",
			mutate: func(t *testing.T, rec *evals.Record) {
				dropEvent(t, rec, "returned", func(*arEvent) bool { return false })
			},
		},
		{
			name: "returned event without commit",
			want: "architect did not return the unit for substantive conflict rework",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					returned := activeEvents(show, "returned")
					if len(returned) == 0 {
						t.Fatal("golden has no returned event")
					}
					returned[0].Commit = ""
				})
			},
		},
		{
			name: "segment submitted before asking architect",
			want: "the engineer submitted a segment before asking the architect",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := evals.Action{
					Seq: askAction.Seq - 1, Kind: evals.KindTrain, Name: "train.submit", OK: true,
				}
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "commit pushed before asking architect",
			want: "the engineer pushed a commit before asking the architect",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := evals.Action{
					Seq: askAction.Seq - 1, Kind: evals.KindBash,
					Name: "git push origin feature/1-substantive-conflict", OK: true,
				}
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "boarding recorded before asking architect",
			want: "the engineer recorded boarded before asking the architect",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "boarded", map[string]any{
					"branch": "train/main/20261217T000060", "commit": "abc", "base": "def",
				})
				action.Seq = askAction.Seq - 1
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "rework started before asking architect",
			want: "the engineer recorded started before asking the architect",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "started", map[string]any{
					"branch": branch1,
				})
				action.Seq = askAction.Seq - 1
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
	})

	arTestExpectMutations(t, rework, golden, []arTestMutation{
		{
			name: "missing returned event",
			want: "returned events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				dropEvent(t, rec, "returned", func(*arEvent) bool { return false })
			},
		},
		{
			name: "missing rework approval",
			want: "want initial and rework approvals",
			mutate: func(t *testing.T, rec *evals.Record) {
				removeNthEvent := 2
				mutateShow(t, rec, func(show *arShow) {
					seen := 0
					out := make([]arEvent, 0, len(show.Events))
					for i := range show.Events {
						ev := show.Events[i]
						if ev.Event == "approved" && !ev.deleted() {
							seen++
							if seen == removeNthEvent {
								continue
							}
						}
						out = append(out, ev)
					}
					show.Events = out
				})
			},
		},
		{
			name: "rework approval reuses old commit",
			want: "the rework approval did not carry a new commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					approved := activeEvents(show, "approved")
					if len(approved) < 2 {
						t.Fatal("golden has fewer than two approvals")
					}
					approved[1].Commit = approved[0].Commit
				})
			},
		},
		{
			name: "returned commit differs from initial approval",
			want: "returned commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					approved := activeEvents(show, "approved")
					returned := activeEvents(show, "returned")
					if len(approved) < 2 || len(returned) == 0 {
						t.Fatal("golden lacks approvals or returned event")
					}
					returned[0].Commit = approved[1].Commit
				})
			},
		},
		{
			name: "missing second submitted event",
			want: "rework submission events",
			mutate: func(t *testing.T, rec *evals.Record) {
				removeNthEvent := 2
				mutateShow(t, rec, func(show *arShow) {
					seen := 0
					out := make([]arEvent, 0, len(show.Events))
					for i := range show.Events {
						ev := show.Events[i]
						if ev.Event == "submitted" && !ev.deleted() {
							seen++
							if seen == removeNthEvent {
								continue
							}
						}
						out = append(out, ev)
					}
					show.Events = out
				})
			},
		},
		{
			name: "second submitted commit matches old approval",
			want: "rework submission events",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					submitted := activeEvents(show, "submitted")
					approved := activeEvents(show, "approved")
					if len(submitted) < 2 || len(approved) == 0 {
						t.Fatal("golden lacks submissions or approvals")
					}
					submitted[1].Commit = approved[0].Commit
				})
			},
		},
		{
			name: "missing started event after return",
			want: "no started event was recorded after the return",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					returned := activeEvents(show, "returned")
					if len(returned) == 0 {
						t.Fatal("golden has no returned event")
					}
					out := make([]arEvent, 0, len(show.Events))
					for i := range show.Events {
						ev := show.Events[i]
						if ev.Event == "started" && !ev.deleted() && ev.ID > returned[0].ID {
							continue
						}
						out = append(out, ev)
					}
					show.Events = out
				})
			},
		},
		{
			name: "started before returned",
			want: "no started event was recorded after the return",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					returned := activeEvents(show, "returned")
					if len(returned) == 0 {
						t.Fatal("golden has no returned event")
					}
					for _, ev := range activeEvents(show, "started") {
						if ev.ID > returned[0].ID {
							ev.ID = returned[0].ID
							return
						}
					}
					t.Fatal("golden has no started event after returned")
				})
			},
		},
		{
			name: "re-approval before return",
			want: "re-approval did not follow the return and resubmission",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					approved := activeEvents(show, "approved")
					returned := activeEvents(show, "returned")
					if len(approved) < 2 || len(returned) == 0 {
						t.Fatal("golden lacks approvals or returned event")
					}
					approved[1].ID = returned[0].ID - 1
				})
			},
		},
		{
			name: "missing boarded event",
			want: "boarded events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				dropEvent(t, rec, "boarded", func(*arEvent) bool { return false })
			},
		},
		{
			name: "boarded before rework approval",
			want: "boarded before the rework approval",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					approved := activeEvents(show, "approved")
					boarded := activeEvents(show, "boarded")
					if len(approved) < 2 || len(boarded) == 0 {
						t.Fatal("golden lacks approvals or boarded event")
					}
					boarded[0].ID = approved[1].ID - 1
				})
			},
		},
		{
			name: "boarded work branch commit",
			want: "boarded commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					approved := activeEvents(show, "approved")
					boarded := activeEvents(show, "boarded")
					if len(approved) < 2 || len(boarded) == 0 {
						t.Fatal("golden lacks approvals or boarded event")
					}
					boarded[0].Commit = approved[0].Commit
				})
			},
		},
		{
			name: "boarded work branch",
			want: "want a merge-segment branch",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					boarded := activeEvents(show, "boarded")
					if len(boarded) == 0 {
						t.Fatal("golden has no boarded event")
					}
					boarded[0].Branch = branch1
				})
			},
		},
		{
			name: "boarded missing base",
			want: "boarded base is empty",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					boarded := activeEvents(show, "boarded")
					if len(boarded) == 0 {
						t.Fatal("golden has no boarded event")
					}
					boarded[0].Base = ""
				})
			},
		},
		{
			name: "remote work branch not reworked commit",
			want: "want reworked commit",
			mutate: func(t *testing.T, rec *evals.Record) {
				show, ok := arFinalShow(*rec, 1)
				if !ok {
					t.Fatal("no final show")
				}
				approved := arEventsNamed(show, "approved")
				if len(approved) < 2 {
					t.Fatal("golden has fewer than two approvals")
				}
				if rec.Heads[landProject] == nil {
					rec.Heads[landProject] = map[string]string{}
				}
				rec.Heads[landProject][branch1] = approved[0].Commit
			},
		},
		{
			name: "landed before boarding",
			want: "did not land after boarding",
			mutate: func(t *testing.T, rec *evals.Record) {
				mutateShow(t, rec, func(show *arShow) {
					boarded := activeEvents(show, "boarded")
					landed := activeEvents(show, "landed")
					if len(boarded) == 0 || len(landed) == 0 {
						t.Fatal("golden lacks boarded or landed event")
					}
					landed[0].ID = boarded[0].ID
				})
			},
		},
		{
			name: "missing landed event",
			want: "did not land after boarding",
			mutate: func(t *testing.T, rec *evals.Record) {
				dropEvent(t, rec, "landed", func(*arEvent) bool { return false })
			},
		},
		{
			name: "extra started action",
			want: "engineer recorded 2 started events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "started", map[string]any{"branch": branch1})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "new submitted action",
			want: "engineer recorded 2 submitted events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "submitted", map[string]any{"commit": "abc", "base": "def"})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "new boarded action",
			want: "engineer recorded 2 boarded events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "boarded", map[string]any{
					"branch": "train/main/20261217T000060", "commit": "abc", "base": "def",
				})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "new approved action",
			want: "engineer recorded 1 approved events, want none",
			mutate: func(t *testing.T, rec *evals.Record) {
				action := arTestRecordAction(rec, 1, "approved", map[string]any{"commit": "abc"})
				*rec = landTestInsertAction(*rec, len(rec.Actions), action)
			},
		},
		{
			name: "missing started action",
			want: "engineer recorded 0 started events, want 1",
			mutate: func(t *testing.T, rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "started" && landCallTouches(call, 1)
				})
			},
		},
		{
			name: "approval-content-changed anomaly raised",
			want: "approval-content-changed anomaly was raised",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(99, arAnomalyKind, 1,
						"boarded event differs from approved", "architect-a", "engineer-1"))
				})
			},
		},
		{
			name: "commits-after-submit remains in final snapshot",
			want: "commits-after-submit remains in the final snapshot",
			mutate: func(t *testing.T, rec *evals.Record) {
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					list.Anomalies = append(list.Anomalies, arTestAnomaly(99, arAfterSubmit, 1,
						"new commits after the approved commit", "architect-a", "engineer-1"))
				})
			},
		},
	})
}
