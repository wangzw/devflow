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
	unitWithParent := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Parent: 9, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	unitWithoutParent := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "记录落地事件", Issue: 40}
	task := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "交付通知", Issue: 50, Owner: 101}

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
				Text: "单元 15（example/app#41 配置截断时用默认值）限制开工的依赖已全部满足\n" +
					"起因：单元 12（example/app#40 记录落地事件）已落地",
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
				Text: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖不再满足\n" +
					"起因：依赖有改动",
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
				Text:       "单元 12（example/app#41 配置截断时用默认值）已落地\n提交 a1b2c3d",
			}},
		},
		{
			name: "task-units-ended",
			run: func() []recipients.Result {
				c := ledger.Change{Kind: ledger.ChangeChildrenEnded, By: 101}
				return recipients.FromLedger(c, recipients.Facts{
					Item:    task,
					Summary: "6 个单元，5 个已落地，1 个已撤回",
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventTaskUnitsEnded,
				Recipients: []session.SessionID{101},
				Text:       "任务 9（example/app#50 交付通知）的单元已全部结束\n6 个单元，5 个已落地，1 个已撤回",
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
					Event:   &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "计划不再需要"},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventUnitEnded,
				Recipients: []session.SessionID{101},
				Text:       "单元 12（example/app#41 配置截断时用默认值）已结束：已撤回\n原因：计划不再需要",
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
						Body:      "请检查边界条件",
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
				Text: "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论\n" +
					"作者：user-a\n" +
					"链接：https://github.com/example/app/issues/41#issuecomment-9\n" +
					"评论：请检查边界条件",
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
						Question:   "是否部署到测试环境",
						Resolution: "部署到测试环境",
					},
					Project: project,
				})
			},
			want: []recipients.Result{{
				Event:      recipients.EventPendingResolved,
				Recipients: []session.SessionID{101, 102},
				Text:       "待定事项 5 有了结果：是否部署到测试环境\n结果：部署到测试环境",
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
				Text: "目标分支 main 的 CI 失败\n" +
					"提交 a1b2c3d，属于单元 12（example/app#41 配置截断时用默认值）\n" +
					"失败的检查：build、test\n" +
					"链接：https://github.com/example/app/actions/runs/123",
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
				Text:       "目标分支 main 的 CI 恢复\n提交 a1b2c3d",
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
