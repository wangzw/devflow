package recipients

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

const textTestCommit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

func checkText(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("text mismatch\n got: %q\nwant: %q", got, want)
	}
}

// TestTextDependencyCauses_REQNotice020_REQNotice021 checks both dependency events, both steps, all three cause forms, items in another project, and items with and without an issue.
func TestTextDependencyCauses_REQNotice020_REQNotice021(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	otherProject := external.Project{ID: 2, Name: "other/repo", Target: "main"}
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "记录落地事件", Issue: 40}
	baseFacts := Facts{Item: waiting, Cause: cause, CauseProject: project, Project: project}

	editFacts := baseFacts
	editFacts.Cause = nil

	otherCause := &ledger.Item{ID: 7, Kind: ledger.KindUnit, Title: "修复检查脚本", Issue: 3}
	otherFacts := Facts{Item: waiting, Cause: otherCause, CauseProject: otherProject, Project: project}

	workItem := &ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Title: "核对通知边界", Owner: 101, Assignee: 102}
	workItemFacts := Facts{Item: workItem, Cause: cause, CauseProject: project, Project: project}

	noIssueCause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "无 issue 的起因"}
	noIssueCauseFacts := baseFacts
	noIssueCauseFacts.Cause = noIssueCause

	cases := []struct {
		name       string
		event      string
		dependency ledger.DependencyData
		facts      Facts
		want       string
	}{
		{
			name:       "met start caused by landed",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventLanded},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制开工的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）已落地",
		},
		{
			name:       "unmet start caused by dependency edit",
			event:      EventDependencyUnmet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12},
			facts:      editFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制开工的依赖不再满足\n" +
				"起因：依赖有改动",
		},
		{
			name:       "met board caused by deletion",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventApproved, Deleted: true},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）删除了误登记的已批准",
		},
		{
			name:       "met board caused by deletion of landed",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventLanded, Deleted: true},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）删除了误登记的已落地",
		},
		{
			name:       "met start caused by started",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventStarted},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制开工的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）已重新开工",
		},
		{
			name:       "met board caused by deletion of started",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventStarted, Deleted: true},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）删除了误登记的开工",
		},
		{
			name:       "unmet board caused by approved",
			event:      EventDependencyUnmet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventApproved},
			facts:      baseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖不再满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）已批准",
		},
		{
			name:       "cause in another project",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 7, CausedByEvent: ledger.EventCompleted},
			facts:      otherFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制开工的依赖已全部满足\n" +
				"起因：单元 7（other/repo#3 修复检查脚本）已完成",
		},
		{
			name:       "work item without issue",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventLanded},
			facts:      workItemFacts,
			want: "工作项 13（核对通知边界）限制开工的依赖已全部满足\n" +
				"起因：单元 12（example/app#40 记录落地事件）已落地",
		},
		{
			name:       "cause without issue",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventLanded},
			facts:      noIssueCauseFacts,
			want: "单元 15（example/app#41 配置截断时用默认值）限制上车的依赖已全部满足\n" +
				"起因：单元 12（无 issue 的起因）已落地",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(tc.event, payload{Dependency: &tc.dependency}, tc.facts)
			checkText(t, got, tc.want)
		})
	}
}

// TestTextDependencyMissingCausePanics checks dependency text with CausedByEvent and nil Cause panics naming the missing fact.
func TestTextDependencyMissingCausePanics(t *testing.T) {
	t.Parallel()
	item := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41}
	dependency := ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventLanded}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = text(EventDependencyMet, payload{Dependency: &dependency}, Facts{Item: item})
	}()
	if recovered == nil {
		t.Fatal("dependency text with CausedByEvent and nil Cause did not panic")
	}
	if !strings.Contains(fmt.Sprint(recovered), "Cause") {
		t.Fatalf("panic message %q does not name the missing Cause fact", recovered)
	}
}

// TestTextUnitLanded_REQNotice020 checks the unit-landed body, seven-character commit shortening, short commits, omitted empty commit lines, and items with and without an issue.
func TestTextUnitLanded_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	withIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	withoutIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Owner: 101, Assignee: 102}
	cases := []struct {
		name  string
		item  *ledger.Item
		event *ledger.EventRecord
		want  string
	}{
		{
			name:  "seven-character commit and issue",
			item:  withIssue,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
			want:  "单元 12（example/app#41 配置截断时用默认值）已落地\n提交 a1b2c3d",
		},
		{
			name:  "short commit and no issue",
			item:  withoutIssue,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "abc123"},
			want:  "单元 12（配置截断时用默认值）已落地\n提交 abc123",
		},
		{
			name:  "empty commit omits its line",
			item:  withIssue,
			event: &ledger.EventRecord{Event: ledger.EventLanded},
			want:  "单元 12（example/app#41 配置截断时用默认值）已落地",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventUnitLanded, payload{}, Facts{Item: tc.item, Event: tc.event, Project: project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextTaskUnitsEnded_REQNotice020 checks the task summary body, verbatim multiline summary, omitted empty summary, and items with and without an issue.
func TestTextTaskUnitsEnded_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	withIssue := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "交付通知", Issue: 50, Owner: 101}
	withoutIssue := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "无 issue 的任务", Owner: 101}
	cases := []struct {
		name    string
		item    *ledger.Item
		summary string
		want    string
	}{
		{
			name:    "summary with issue",
			item:    withIssue,
			summary: "6 个单元，5 个已落地，1 个已撤回",
			want:    "任务 9（example/app#50 交付通知）的单元已全部结束\n6 个单元，5 个已落地，1 个已撤回",
		},
		{
			name:    "summary without issue",
			item:    withoutIssue,
			summary: "2 个单元，1 个已落地，1 个已撤回",
			want:    "任务 9（无 issue 的任务）的单元已全部结束\n2 个单元，1 个已落地，1 个已撤回",
		},
		{
			name:    "multiline summary verbatim",
			item:    withIssue,
			summary: "6 个单元\n5 个已落地",
			want:    "任务 9（example/app#50 交付通知）的单元已全部结束\n6 个单元\n5 个已落地",
		},
		{
			name:    "empty summary omits its line",
			item:    withIssue,
			summary: "",
			want:    "任务 9（example/app#50 交付通知）的单元已全部结束",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventTaskUnitsEnded, payload{}, Facts{Item: tc.item, Summary: tc.summary, Project: project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextUnitEnded_REQNotice020 checks unit-ended bodies for landed, completed and withdrawn units, including multiline and empty withdrawal reasons.
func TestTextUnitEnded_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	cases := []struct {
		name  string
		event *ledger.EventRecord
		want  string
	}{
		{
			name:  "landed shows commit",
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
			want:  "单元 12（example/app#41 配置截断时用默认值）已结束：已落地\n提交 a1b2c3d",
		},
		{
			name:  "completed has no following lines",
			event: &ledger.EventRecord{Event: ledger.EventCompleted, Commit: textTestCommit, Note: "不应出现"},
			want:  "单元 12（example/app#41 配置截断时用默认值）已结束：已完成",
		},
		{
			name:  "withdrawn shows reason",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "计划不再需要"},
			want:  "单元 12（example/app#41 配置截断时用默认值）已结束：已撤回\n原因：计划不再需要",
		},
		{
			name:  "withdrawn keeps multiline reason verbatim",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "第一行\n第二行"},
			want:  "单元 12（example/app#41 配置截断时用默认值）已结束：已撤回\n原因：第一行\n第二行",
		},
		{
			name:  "withdrawn omits empty reason line",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn},
			want:  "单元 12（example/app#41 配置截断时用默认值）已结束：已撤回",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventUnitEnded, payload{}, Facts{Item: item, Event: tc.event, Project: project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextIssueComment_REQNotice020_REQNotice021 checks the issue-comment body ordering, multiline comment text, and omitted empty fields.
func TestTextIssueComment_REQNotice020_REQNotice021(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	cases := []struct {
		name    string
		comment *external.IssueCommentData
		want    string
	}{
		{
			name: "author link and multiline comment in order",
			comment: &external.IssueCommentData{
				Issue:  41,
				Author: "user-a",
				Body:   "请检查边界条件\n第二行",
				URL:    "https://github.com/example/app/issues/41#issuecomment-9",
			},
			want: "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论\n" +
				"作者：user-a\n" +
				"链接：https://github.com/example/app/issues/41#issuecomment-9\n" +
				"评论：请检查边界条件\n第二行",
		},
		{
			name: "omits empty author",
			comment: &external.IssueCommentData{
				URL:  "https://github.com/example/app/issues/41#issuecomment-10",
				Body: "评论内容",
			},
			want: "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论\n" +
				"链接：https://github.com/example/app/issues/41#issuecomment-10\n" +
				"评论：评论内容",
		},
		{
			name: "omits empty author and link",
			comment: &external.IssueCommentData{
				Body: "只有评论",
			},
			want: "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论\n" +
				"评论：只有评论",
		},
		{
			name: "omits empty comment",
			comment: &external.IssueCommentData{
				Author: "user-a",
				URL:    "https://github.com/example/app/issues/41#issuecomment-11",
			},
			want: "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论\n" +
				"作者：user-a\n" +
				"链接：https://github.com/example/app/issues/41#issuecomment-11",
		},
		{
			name:    "omits all empty fields",
			comment: &external.IssueCommentData{},
			want:    "单元 12（example/app#41 配置截断时用默认值）的 issue 有新评论",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventIssueComment, payload{Comment: tc.comment}, Facts{Item: item, Project: project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextIssueCommentTruncation_REQNotice020 checks that comment text of 500 Unicode code points is kept and 501 is truncated with an ellipsis, including Chinese characters and emoji.
func TestTextIssueCommentTruncation_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 1, Kind: ledger.KindUnit, Title: "截断", Issue: 1, Owner: 101, Assignee: 102}
	body500 := strings.Repeat("中", 250) + strings.Repeat("😀", 250)
	if len([]rune(body500)) != 500 {
		t.Fatalf("body500 has %d code points, want 500", len([]rune(body500)))
	}
	lead := "单元 1（example/app#1 截断）的 issue 有新评论\n作者：user-a\n链接：https://example.test/1\n评论："
	want500 := lead + body500

	got := text(EventIssueComment, payload{Comment: &external.IssueCommentData{
		Author: "user-a",
		URL:    "https://example.test/1",
		Body:   body500,
	}}, Facts{Item: item, Project: project})
	checkText(t, got, want500)

	want501 := lead + body500 + "……"
	got = text(EventIssueComment, payload{Comment: &external.IssueCommentData{
		Author: "user-a",
		URL:    "https://example.test/1",
		Body:   body500 + "尾",
	}}, Facts{Item: item, Project: project})
	checkText(t, got, want501)
}

// TestTextPendingResolved_REQNotice020 checks the pending-resolved body, question newline replacement, verbatim multiline result, and omitted empty result.
func TestTextPendingResolved_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "不应出现在正文", Issue: 41, Owner: 101, Assignee: 102}
	cases := []struct {
		name    string
		pending *ledger.Pending
		want    string
	}{
		{
			name: "question and result",
			pending: &ledger.Pending{
				ID:         5,
				Question:   "是否部署到测试环境",
				Resolution: "部署到测试环境，30 分钟后检查",
			},
			want: "待定事项 5 有了结果：是否部署到测试环境\n结果：部署到测试环境，30 分钟后检查",
		},
		{
			name: "question newlines become spaces and multiline result stays verbatim",
			pending: &ledger.Pending{
				ID:         42,
				Question:   "是否部署\r\n到测试环境\n今天",
				Resolution: "第一行\n第二行",
			},
			want: "待定事项 42 有了结果：是否部署 到测试环境 今天\n结果：第一行\n第二行",
		},
		{
			name: "empty result omits its line",
			pending: &ledger.Pending{
				ID:       5,
				Question: "是否部署到测试环境",
			},
			want: "待定事项 5 有了结果：是否部署到测试环境",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := Facts{Item: item, Pending: tc.pending, Project: project}
			got := text(EventPendingResolved, payload{}, facts)
			checkText(t, got, tc.want)
		})
	}
}

// TestTextTargetCIFailed_REQNotice020 checks target CI failure bodies for commits belonging to a unit and to no unit, failed check lists, links, target branch names, and omitted empty lines.
func TestTextTargetCIFailed_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	releaseProject := external.Project{ID: 1, Name: "example/app", Target: "release/1.0"}
	unitWithIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "配置截断时用默认值", Issue: 41, Owner: 101, Assignee: 102}
	unitWithoutIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "无 issue 的单元", Owner: 101, Assignee: 102}
	cases := []struct {
		name    string
		project external.Project
		unit    *ledger.Item
		failed  *external.TargetCIFailedData
		want    string
	}{
		{
			name:    "belongs to unit",
			project: project,
			unit:    unitWithIssue,
			failed: &external.TargetCIFailedData{
				Commit: textTestCommit,
				Failed: []string{"build", "test"},
				URL:    "https://github.com/example/app/actions/runs/123",
			},
			want: "目标分支 main 的 CI 失败\n" +
				"提交 a1b2c3d，属于单元 12（example/app#41 配置截断时用默认值）\n" +
				"失败的检查：build、test\n" +
				"链接：https://github.com/example/app/actions/runs/123",
		},
		{
			name:    "belongs to no unit",
			project: project,
			unit:    nil,
			failed: &external.TargetCIFailedData{
				Commit: textTestCommit,
				Failed: []string{"build", "test"},
				URL:    "https://github.com/example/app/actions/runs/123",
			},
			want: "目标分支 main 的 CI 失败\n" +
				"提交 a1b2c3d，不属于任何单元\n" +
				"失败的检查：build、test\n" +
				"链接：https://github.com/example/app/actions/runs/123",
		},
		{
			name:    "unit without issue and custom target",
			project: releaseProject,
			unit:    unitWithoutIssue,
			failed: &external.TargetCIFailedData{
				Commit: textTestCommit,
				Failed: []string{"lint"},
				URL:    "https://example.test/run/1",
			},
			want: "目标分支 release/1.0 的 CI 失败\n" +
				"提交 a1b2c3d，属于单元 12（无 issue 的单元）\n" +
				"失败的检查：lint\n" +
				"链接：https://example.test/run/1",
		},
		{
			name:    "omits empty failed checks and link",
			project: project,
			unit:    nil,
			failed: &external.TargetCIFailedData{
				Commit: textTestCommit,
				Failed: []string{},
			},
			want: "目标分支 main 的 CI 失败\n" +
				"提交 a1b2c3d，不属于任何单元",
		},
		{
			name:    "omits empty commit failed checks and link",
			project: project,
			unit:    unitWithIssue,
			failed:  &external.TargetCIFailedData{},
			want:    "目标分支 main 的 CI 失败",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := Facts{Unit: tc.unit, Project: tc.project}
			got := text(EventTargetCIFailed, payload{Failed: tc.failed}, facts)
			checkText(t, got, tc.want)
		})
	}
}

// TestTextTargetCIRecovered_REQNotice020 checks target CI recovery bodies, commit shortening, target branch names, and omitted empty commit lines.
func TestTextTargetCIRecovered_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	releaseProject := external.Project{ID: 1, Name: "example/app", Target: "release/1.0"}
	cases := []struct {
		name      string
		project   external.Project
		recovered *external.TargetCIRecoveredData
		want      string
	}{
		{
			name:      "main with seven-character commit",
			project:   project,
			recovered: &external.TargetCIRecoveredData{Commit: textTestCommit},
			want:      "目标分支 main 的 CI 恢复\n提交 a1b2c3d",
		},
		{
			name:      "custom target with short commit",
			project:   releaseProject,
			recovered: &external.TargetCIRecoveredData{Commit: "abc123"},
			want:      "目标分支 release/1.0 的 CI 恢复\n提交 abc123",
		},
		{
			name:      "empty commit omits its line",
			project:   project,
			recovered: &external.TargetCIRecoveredData{},
			want:      "目标分支 main 的 CI 恢复",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventTargetCIRecovered, payload{Recovered: tc.recovered}, Facts{Project: tc.project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextNewlinesInTitle_REQNotice020 checks that newlines in titles become spaces wherever an item is described.
func TestTextNewlinesInTitle_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "第一行\n第二行", Issue: 41, Owner: 101, Assignee: 102}
	unitCRLF := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "甲\r\n乙", Issue: 41, Owner: 101, Assignee: 102}
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "等待的标题", Issue: 41}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "起因\n标题", Issue: 40}

	got := text(EventUnitLanded, payload{}, Facts{
		Item:    unit,
		Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
		Project: project,
	})
	checkText(t, got, "单元 12（example/app#41 第一行 第二行）已落地\n提交 a1b2c3d")

	got = text(EventUnitEnded, payload{}, Facts{
		Item:    unitCRLF,
		Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
		Project: project,
	})
	checkText(t, got, "单元 12（example/app#41 甲 乙）已结束：已落地\n提交 a1b2c3d")

	got = text(EventDependencyMet, payload{Dependency: &ledger.DependencyData{
		Step:          ledger.StepStart,
		CausedByItem:  12,
		CausedByEvent: ledger.EventLanded,
	}}, Facts{
		Item:         waiting,
		Cause:        cause,
		CauseProject: project,
		Project:      project,
	})
	checkText(t, got, "单元 15（example/app#41 等待的标题）限制开工的依赖已全部满足\n起因：单元 12（example/app#40 起因 标题）已落地")
}

// TestTextUnknownEventPanics checks that text panics for an empty or unrecognized event name.
func TestTextUnknownEventPanics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		event string
	}{
		{name: "empty", event: ""},
		{name: "unknown", event: "not-an-event"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("text(%q) did not panic", tc.event)
				}
			}()
			_ = text(tc.event, payload{}, Facts{})
		})
	}
}
