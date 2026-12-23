package recipients

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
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
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Record landing event", Issue: 40}
	baseFacts := Facts{Item: waiting, Cause: cause, CauseProject: project, Project: project}

	editFacts := baseFacts
	editFacts.Cause = nil

	otherCause := &ledger.Item{ID: 7, Kind: ledger.KindUnit, Title: "Fix check script", Issue: 3}
	otherFacts := Facts{Item: waiting, Cause: otherCause, CauseProject: otherProject, Project: project}

	workItem := &ledger.Item{ID: 13, Kind: ledger.KindWorkItem, Title: "Check notification boundaries", Owner: 101, Assignee: 102}
	workItemFacts := Facts{Item: workItem, Cause: cause, CauseProject: project, Project: project}

	noIssueCause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "cause without issue"}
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
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) Landed",
		},
		{
			name:       "unmet start caused by dependency edit",
			event:      EventDependencyUnmet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12},
			facts:      editFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are no longer satisfied\n" +
				"Cause: dependency changed",
		},
		{
			name:       "met board caused by deletion",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventApproved, Deleted: true},
			facts:      baseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) deleted the mistakenly registered Approved",
		},
		{
			name:       "met board caused by deletion of landed",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventLanded, Deleted: true},
			facts:      baseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) deleted the mistakenly registered Landed",
		},
		{
			name:       "met start caused by started",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventStarted},
			facts:      baseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) restarted",
		},
		{
			name:       "met board caused by deletion of started",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventStarted, Deleted: true},
			facts:      baseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) deleted the mistakenly registered start",
		},
		{
			name:       "unmet board caused by approved",
			event:      EventDependencyUnmet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventApproved},
			facts:      baseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are no longer satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) Approved",
		},
		{
			name:       "cause in another project",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 7, CausedByEvent: ledger.EventCompleted},
			facts:      otherFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are all satisfied\n" +
				"Cause: Unit 7 (other/repo#3 Fix check script) Completed",
		},
		{
			name:       "work item without issue",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepStart, CausedByItem: 12, CausedByEvent: ledger.EventLanded},
			facts:      workItemFacts,
			want: "Work item 13 (Check notification boundaries): dependencies blocking start are all satisfied\n" +
				"Cause: Unit 12 (example/app#40 Record landing event) Landed",
		},
		{
			name:       "cause without issue",
			event:      EventDependencyMet,
			dependency: ledger.DependencyData{Step: ledger.StepBoard, CausedByItem: 12, CausedByEvent: ledger.EventLanded},
			facts:      noIssueCauseFacts,
			want: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are all satisfied\n" +
				"Cause: Unit 12 (cause without issue) Landed",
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
	item := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41}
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
	withIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	withoutIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Owner: 101, Assignee: 102}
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
			want:  "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
		},
		{
			name:  "short commit and no issue",
			item:  withoutIssue,
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: "abc123"},
			want:  "Unit 12 (Use default on truncation) landed\nCommit abc123",
		},
		{
			name:  "empty commit omits its line",
			item:  withIssue,
			event: &ledger.EventRecord{Event: ledger.EventLanded},
			want:  "Unit 12 (example/app#41 Use default on truncation) landed",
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
	withIssue := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "Delivery notice", Issue: 50, Owner: 101}
	withoutIssue := &ledger.Item{ID: 9, Kind: ledger.KindTask, Title: "task without issue", Owner: 101}
	cases := []struct {
		name    string
		item    *ledger.Item
		summary string
		want    string
	}{
		{
			name:    "summary with issue",
			item:    withIssue,
			summary: "6 units, 5 landed, 1 withdrawn",
			want:    "all units of Task 9 (example/app#50 Delivery notice) have ended\n6 units, 5 landed, 1 withdrawn",
		},
		{
			name:    "summary without issue",
			item:    withoutIssue,
			summary: "2 units, 1 landed, 1 withdrawn",
			want:    "all units of Task 9 (task without issue) have ended\n2 units, 1 landed, 1 withdrawn",
		},
		{
			name:    "multiline summary verbatim",
			item:    withIssue,
			summary: "6 units\n5 landed",
			want:    "all units of Task 9 (example/app#50 Delivery notice) have ended\n6 units\n5 landed",
		},
		{
			name:    "empty summary omits its line",
			item:    withIssue,
			summary: "",
			want:    "all units of Task 9 (example/app#50 Delivery notice) have ended",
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
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	cases := []struct {
		name  string
		event *ledger.EventRecord
		want  string
	}{
		{
			name:  "landed shows commit",
			event: &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
			want:  "Unit 12 (example/app#41 Use default on truncation) ended: Landed\nCommit a1b2c3d",
		},
		{
			name:  "completed has no following lines",
			event: &ledger.EventRecord{Event: ledger.EventCompleted, Commit: textTestCommit, Note: "must not appear"},
			want:  "Unit 12 (example/app#41 Use default on truncation) ended: Completed",
		},
		{
			name:  "withdrawn shows reason",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "plan no longer needed"},
			want:  "Unit 12 (example/app#41 Use default on truncation) ended: Withdrawn\nReason: plan no longer needed",
		},
		{
			name:  "withdrawn keeps multiline reason verbatim",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn, Note: "first line\nsecond line"},
			want:  "Unit 12 (example/app#41 Use default on truncation) ended: Withdrawn\nReason: first line\nsecond line",
		},
		{
			name:  "withdrawn omits empty reason line",
			event: &ledger.EventRecord{Event: ledger.EventWithdrawn},
			want:  "Unit 12 (example/app#41 Use default on truncation) ended: Withdrawn",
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
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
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
				Body:   "Check edge cases\nsecond line",
				URL:    "https://github.com/example/app/issues/41#issuecomment-9",
			},
			want: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Author: user-a\n" +
				"Link: https://github.com/example/app/issues/41#issuecomment-9\n" +
				"Comment: Check edge cases\nsecond line",
		},
		{
			name: "omits empty author",
			comment: &external.IssueCommentData{
				URL:  "https://github.com/example/app/issues/41#issuecomment-10",
				Body: "comment body",
			},
			want: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Link: https://github.com/example/app/issues/41#issuecomment-10\n" +
				"Comment: comment body",
		},
		{
			name: "omits empty author and link",
			comment: &external.IssueCommentData{
				Body: "comment only",
			},
			want: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Comment: comment only",
		},
		{
			name: "omits empty comment",
			comment: &external.IssueCommentData{
				Author: "user-a",
				URL:    "https://github.com/example/app/issues/41#issuecomment-11",
			},
			want: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Author: user-a\n" +
				"Link: https://github.com/example/app/issues/41#issuecomment-11",
		},
		{
			name:    "omits all empty fields",
			comment: &external.IssueCommentData{},
			want:    "Unit 12 (example/app#41 Use default on truncation) has a new issue comment",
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

// TestTextIssueCommentTruncation_REQNotice020 checks that comment text of 500 Unicode code points is kept and 501 is truncated with an ellipsis, including multi-byte characters and emoji.
func TestTextIssueCommentTruncation_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 1, Kind: ledger.KindUnit, Title: "Truncated", Issue: 1, Owner: 101, Assignee: 102}
	body500 := strings.Repeat("\u20ac", 250) + strings.Repeat("😀", 250)
	if len([]rune(body500)) != 500 {
		t.Fatalf("body500 has %d code points, want 500", len([]rune(body500)))
	}
	lead := "Unit 1 (example/app#1 Truncated) has a new issue comment\nAuthor: user-a\nLink: https://example.test/1\nComment: "
	want500 := lead + body500

	got := text(EventIssueComment, payload{Comment: &external.IssueCommentData{
		Author: "user-a",
		URL:    "https://example.test/1",
		Body:   body500,
	}}, Facts{Item: item, Project: project})
	checkText(t, got, want500)

	want501 := lead + body500 + "..."
	got = text(EventIssueComment, payload{Comment: &external.IssueCommentData{
		Author: "user-a",
		URL:    "https://example.test/1",
		Body:   body500 + "end",
	}}, Facts{Item: item, Project: project})
	checkText(t, got, want501)
}

// TestTextPendingResolved_REQNotice020 checks the pending-resolved body, question newline replacement, verbatim multiline result, and omitted empty result.
func TestTextPendingResolved_REQNotice020(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "must not appear in body", Issue: 41, Owner: 101, Assignee: 102}
	cases := []struct {
		name    string
		pending *ledger.Pending
		want    string
	}{
		{
			name: "question and result",
			pending: &ledger.Pending{
				ID:         5,
				Question:   "Deploy to the test environment?",
				Resolution: "Deploy to the test environment, check in 30 minutes",
			},
			want: "Pending item 5 has a resolution: Deploy to the test environment?\nResolution: Deploy to the test environment, check in 30 minutes",
		},
		{
			name: "question newlines become spaces and multiline result stays verbatim",
			pending: &ledger.Pending{
				ID:         42,
				Question:   "Deploy\r\nto the test environment\ntoday",
				Resolution: "first line\nsecond line",
			},
			want: "Pending item 42 has a resolution: Deploy to the test environment today\nResolution: first line\nsecond line",
		},
		{
			name: "empty result omits its line",
			pending: &ledger.Pending{
				ID:       5,
				Question: "Deploy to the test environment?",
			},
			want: "Pending item 5 has a resolution: Deploy to the test environment?",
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
	unitWithIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	unitWithoutIssue := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "unit without issue", Owner: 101, Assignee: 102}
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
			want: "Target branch main CI failed\n" +
				"Commit a1b2c3d, in Unit 12 (example/app#41 Use default on truncation)\n" +
				"Failed checks: build, test\n" +
				"Link: https://github.com/example/app/actions/runs/123",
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
			want: "Target branch main CI failed\n" +
				"Commit a1b2c3d, not in any unit\n" +
				"Failed checks: build, test\n" +
				"Link: https://github.com/example/app/actions/runs/123",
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
			want: "Target branch release/1.0 CI failed\n" +
				"Commit a1b2c3d, in Unit 12 (unit without issue)\n" +
				"Failed checks: lint\n" +
				"Link: https://example.test/run/1",
		},
		{
			name:    "omits empty failed checks and link",
			project: project,
			unit:    nil,
			failed: &external.TargetCIFailedData{
				Commit: textTestCommit,
				Failed: []string{},
			},
			want: "Target branch main CI failed\n" +
				"Commit a1b2c3d, not in any unit",
		},
		{
			name:    "omits empty commit failed checks and link",
			project: project,
			unit:    unitWithIssue,
			failed:  &external.TargetCIFailedData{},
			want:    "Target branch main CI failed",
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
			want:      "Target branch main CI recovered\nCommit a1b2c3d",
		},
		{
			name:      "custom target with short commit",
			project:   releaseProject,
			recovered: &external.TargetCIRecoveredData{Commit: "abc123"},
			want:      "Target branch release/1.0 CI recovered\nCommit abc123",
		},
		{
			name:      "empty commit omits its line",
			project:   project,
			recovered: &external.TargetCIRecoveredData{},
			want:      "Target branch main CI recovered",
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
	unit := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "first line\nsecond line", Issue: 41, Owner: 101, Assignee: 102}
	unitCRLF := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "A\r\nB", Issue: 41, Owner: 101, Assignee: 102}
	waiting := &ledger.Item{ID: 15, Kind: ledger.KindUnit, Title: "waiting title", Issue: 41}
	cause := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "cause\ntitle", Issue: 40}

	got := text(EventUnitLanded, payload{}, Facts{
		Item:    unit,
		Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
		Project: project,
	})
	checkText(t, got, "Unit 12 (example/app#41 first line second line) landed\nCommit a1b2c3d")

	got = text(EventUnitEnded, payload{}, Facts{
		Item:    unitCRLF,
		Event:   &ledger.EventRecord{Event: ledger.EventLanded, Commit: textTestCommit},
		Project: project,
	})
	checkText(t, got, "Unit 12 (example/app#41 A B) ended: Landed\nCommit a1b2c3d")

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
	checkText(t, got, "Unit 15 (example/app#41 waiting title): dependencies blocking start are all satisfied\nCause: Unit 12 (example/app#40 cause title) Landed")
}

// TestTextIssueCommentsBefore checks the summary body first line, singular and
// plural counts, and local RFC3339 time formatting.
func TestTextIssueCommentsBefore(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41, Owner: 101, Assignee: 102}
	latest := time.Date(2026, 12, 16, 6, 20, 0, 0, time.UTC)
	latestText := clock.Local(latest).Format(time.RFC3339)
	offsetLatest := time.Date(2026, 12, 16, 14, 20, 0, 0, time.FixedZone("CST", 8*3600))
	offsetText := clock.Local(offsetLatest).Format(time.RFC3339)
	cases := []struct {
		name   string
		count  int
		latest time.Time
		want   string
	}{
		{
			name:   "single",
			count:  1,
			latest: latest,
			want: "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n" +
				"1 comment, latest at " + latestText,
		},
		{
			name:   "plural",
			count:  3,
			latest: latest,
			want: "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n" +
				"3 comments, latest at " + latestText,
		},
		{
			name:   "offset time converted to local",
			count:  2,
			latest: offsetLatest,
			want: "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n" +
				"2 comments, latest at " + offsetText,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := text(EventIssueCommentsBefore, payload{Earlier: &commentSummary{Count: tc.count, Latest: tc.latest}},
				Facts{Item: item, Project: project})
			checkText(t, got, tc.want)
		})
	}
}

// TestTextIssueCommentsBeforeMissingSummaryPanics checks the summary body
// panics when the comment summary fact is missing.
func TestTextIssueCommentsBeforeMissingSummaryPanics(t *testing.T) {
	t.Parallel()
	item := &ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "Use default on truncation", Issue: 41}
	defer func() {
		if recover() == nil {
			t.Fatal("text(EventIssueCommentsBefore) without summary did not panic")
		}
	}()
	_ = text(EventIssueCommentsBefore, payload{}, Facts{Item: item})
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
