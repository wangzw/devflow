package rules

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/ledger"
)

const baseAllEmpty = `status-labels: []
within: []
previous: []
issue-state: []
`

const baseWithinFlow = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - {after: returned, kind: unit, expect: [started], limit: 30m, tell: [assignee]}
previous: []
issue-state: []
`

const baseWithin = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: returned
    kind: unit
    expect: [started]
    limit: 30m
    tell: [assignee]
previous: []
issue-state: []
`

const baseWithinStarted = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: started
    expect: [completed]
    limit: 30m
    tell: [owner]
previous: []
issue-state: []
`

const baseWithinBlocked = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: dependency-waiting
    kind: unit
    expect: [dependencies-met, board-dependencies-met]
    limit: 24h
    tell: [owner, assignee]
previous: []
issue-state: []
`

const baseWithinChildrenEnded = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: children-ended
    kind: task
    expect: [completed]
    limit: 1h
    tell: [owner]
previous: []
issue-state: []
`

const baseWithinTargetCIStarted = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: target-ci-started
    expect: [target-ci-finished]
    limit: 3x
    at-least: 30m
    tell: [owner]
previous: []
issue-state: []
`

const baseWithinTargetCIFailed = `status-labels: [in-progress, needs-info, needs-acceptance]
within:
  - after: target-ci-failed
    expect: [target-ci-recovered]
    limit: 2h
    tell: [owner]
previous: []
issue-state: []
`

const basePreviousFlow = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - {event: submitted, previous: [started], tell: [owner, assignee]}
issue-state: []
`

const basePrevious = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: started
    kind: unit
    previous: [dispatched, returned]
    require: dependencies-met
    tell: [owner, assignee]
issue-state: []
`

const basePreviousPrevOnly = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: submitted
    previous: [started]
    tell: [owner, assignee]
issue-state: []
`

const basePreviousRequireOnly = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: started
    kind: unit
    require: dependencies-met
    tell: [owner, assignee]
issue-state: []
`

const basePreviousSameCommit = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: approved
    previous: [submitted]
    same-commit: true
    tell: [owner, assignee]
issue-state: []
`

const basePreviousBoard = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: boarded
    previous: [approved, unboarded]
    require: board-dependencies-met
    tell: [owner, assignee]
issue-state: []
`

const basePreviousChildrenEnded = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous:
  - event: completed
    kind: task
    require: children-ended
    tell: [owner, assignee]
issue-state: []
`

const baseIssueStateFlow = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous: []
issue-state:
  - {event: submitted, kind: unit, state: [needs-acceptance], by: assignee}
`

const baseIssueState = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous: []
issue-state:
  - event: submitted
    kind: unit
    state: [needs-acceptance]
    by: assignee
`

const baseIssueStateUnitDispatched = `status-labels: [in-progress, needs-info, needs-acceptance]
within: []
previous: []
issue-state:
  - event: unit-dispatched
    kind: task
    state: [in-progress, needs-acceptance]
    by: owner
`

// TestParseDesignExample checks that the rules example in design-reconcile.md
// parses to every field in file order.
func TestParseDesignExample(t *testing.T) {
	t.Parallel()
	const data = `# issue 上表示状态的标签
status-labels: [in-progress, needs-info, needs-acceptance]

# 写法一：一件事之后，多久之内应当有另一件事
within:
  - after: returned
    expect: [started]
    limit: 30m
    tell: [assignee]

  - after: returned            # 时限加倍，发给另一方
    expect: [started]
    limit: 1h
    tell: [owner]

  - after: boarded
    expect: [landed, unboarded]
    limit: 3x                  # 平时用时的 3 倍
    at-least: 1h               # 保底时长
    tell: [assignee]

  - after: dependency-waiting
    kind: unit                 # 上车只用于单元
    expect: [dependencies-met, board-dependencies-met]
    limit: 24h
    tell: [owner, assignee]

  - after: target-ci-started
    expect: [target-ci-finished]
    limit: 3x
    at-least: 30m
    tell: [owner]

# 写法二：一件事发生时，前一件事应当是什么，什么条件应当成立
previous:
  - event: started
    kind: unit
    previous: [dispatched, returned, unboarded, submitted, approved]
    require: dependencies-met
    tell: [owner, assignee]

  - event: approved
    previous: [submitted]
    same-commit: true          # 与前一件事是同一个提交
    tell: [owner, assignee]

  - event: completed
    kind: task
    require: children-ended
    tell: [owner, assignee]

# 写法三：最近发生的是某件事时，issue 应当是什么状态，由谁改
issue-state:
  - event: approved
    state: [none]              # 没有状态标签
    by: owner

  - event: unit-dispatched
    kind: task
    state: [in-progress, needs-acceptance]
    by: owner
`
	got, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	want := &Rules{
		StatusLabels: []string{"in-progress", "needs-info", "needs-acceptance"},
		Within: []Within{
			{
				After:  "returned",
				Expect: []string{"started"},
				Limit:  Limit{Fixed: 30 * time.Minute},
				Tell:   []Role{RoleAssignee},
			},
			{
				After:  "returned",
				Expect: []string{"started"},
				Limit:  Limit{Fixed: time.Hour},
				Tell:   []Role{RoleOwner},
			},
			{
				After:  "boarded",
				Expect: []string{"landed", "unboarded"},
				Limit:  Limit{Times: 3, AtLeast: time.Hour},
				Tell:   []Role{RoleAssignee},
			},
			{
				After:  DependencyWaiting,
				Kind:   ledger.KindUnit,
				Expect: []string{DependenciesMet, BoardDependenciesMet},
				Limit:  Limit{Fixed: 24 * time.Hour},
				Tell:   []Role{RoleOwner, RoleAssignee},
			},
			{
				After:  TargetCIStarted,
				Expect: []string{TargetCIFinished},
				Limit:  Limit{Times: 3, AtLeast: 30 * time.Minute},
				Tell:   []Role{RoleOwner},
			},
		},
		Previous: []Previous{
			{
				Event:    ledger.EventStarted,
				Kind:     ledger.KindUnit,
				Previous: []ledger.Event{ledger.EventDispatched, ledger.EventReturned, ledger.EventUnboarded, ledger.EventSubmitted, ledger.EventApproved},
				Require:  DependenciesMet,
				Tell:     []Role{RoleOwner, RoleAssignee},
			},
			{
				Event:      ledger.EventApproved,
				Previous:   []ledger.Event{ledger.EventSubmitted},
				SameCommit: true,
				Tell:       []Role{RoleOwner, RoleAssignee},
			},
			{
				Event:   ledger.EventCompleted,
				Kind:    ledger.KindTask,
				Require: ChildrenEnded,
				Tell:    []Role{RoleOwner, RoleAssignee},
			},
		},
		IssueState: []IssueState{
			{
				Event:  string(ledger.EventApproved),
				States: []string{StateNone},
				By:     RoleOwner,
			},
			{
				Event:  UnitDispatched,
				Kind:   ledger.KindTask,
				States: []string{"in-progress", "needs-acceptance"},
				By:     RoleOwner,
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse() = %#v, want %#v", got, want)
	}
}

// TestParseEmptyLists checks that a file whose four top-level lists are empty parses.
func TestParseEmptyLists(t *testing.T) {
	t.Parallel()
	got, err := Parse([]byte(baseAllEmpty))
	if err != nil {
		t.Fatalf("Parse returned error: %v", err)
	}
	if !reflect.DeepEqual(got, &Rules{}) {
		t.Fatalf("Parse() = %#v, want empty Rules", got)
	}
}

func mutate(t *testing.T, base, old, new string) string {
	t.Helper()
	if old == "" {
		return base + new
	}
	if n := strings.Count(base, old); n != 1 {
		t.Fatalf("base contains %q %d times, want 1", old, n)
	}
	return strings.Replace(base, old, new, 1)
}

func errorLines(t *testing.T, err error) []string {
	t.Helper()
	lines := strings.Split(err.Error(), "\n")
	for _, line := range lines {
		colon := strings.Index(line, ": ")
		if colon <= 0 {
			t.Fatalf("error line %q has no line-number prefix", line)
		}
		for _, r := range line[:colon] {
			if r < '0' || r > '9' {
				t.Fatalf("error line %q has non-numeric line number", line)
			}
		}
	}
	return lines
}

func errorLineNumber(t *testing.T, line string) int {
	t.Helper()
	colon := strings.Index(line, ": ")
	if colon <= 0 {
		t.Fatalf("error line %q has no line-number prefix", line)
	}
	n := 0
	for _, r := range line[:colon] {
		n = n*10 + int(r-'0')
	}
	return n
}

func markerLine(t *testing.T, content, marker string, occurrence int) int {
	t.Helper()
	if occurrence == 0 {
		occurrence = 1
	}
	found := 0
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, marker) {
			found++
			if found == occurrence {
				return i + 1
			}
		}
	}
	t.Fatalf("marker %q occurrence %d not found in:\n%s", marker, occurrence, content)
	return 0
}

type invalidCase struct {
	name           string
	base           string
	old, new       string
	wantLine       int
	wantLineMarker string
	wantLineOcc    int
	want           []string
}

func runInvalidCases(t *testing.T, cases []invalidCase) {
	t.Helper()
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseRules, err := Parse([]byte(tc.base))
			if err != nil {
				t.Fatalf("base rejected: %v", err)
			}
			if baseRules == nil {
				t.Fatal("base returned nil Rules")
			}
			mutated := mutate(t, tc.base, tc.old, tc.new)
			got, err := Parse([]byte(mutated))
			if err == nil {
				t.Fatalf("mutated input accepted:\n%s", mutated)
			}
			if got != nil {
				t.Fatalf("Parse returned Rules %#v with error, want nil", got)
			}
			lines := errorLines(t, err)
			if len(lines) != 1 {
				t.Fatalf("got %d problems, want 1:\n%s", len(lines), err)
			}
			wantLine := tc.wantLine
			if wantLine == 0 {
				wantLine = markerLine(t, mutated, tc.wantLineMarker, tc.wantLineOcc)
			}
			prefix := fmt.Sprintf("%d: ", wantLine)
			if !strings.HasPrefix(lines[0], prefix) {
				t.Fatalf("error %q does not start with %q", lines[0], prefix)
			}
			for _, want := range tc.want {
				if !strings.Contains(lines[0], want) {
					t.Errorf("error %q does not contain %q", lines[0], want)
				}
			}
		})
	}
}

func derivedNames() []string {
	return []string{
		DependencyWaiting,
		DependenciesMet,
		BoardDependenciesMet,
		ChildrenEnded,
		UnitDispatched,
		TargetCIStarted,
		TargetCIFinished,
		TargetCIFailed,
		TargetCIRecovered,
	}
}

// TestParseInvalid checks that each single invalid field or rule is rejected with one problem on the right line.
func TestParseInvalid(t *testing.T) {
	t.Parallel()
	var cases []invalidCase
	add := func(tc invalidCase) { cases = append(cases, tc) }

	// Top-level keys and lists.
	for _, key := range []string{statusLabelsKey, withinKey, previousKey, issueStateKey} {
		var old string
		for _, line := range strings.Split(baseAllEmpty, "\n") {
			if strings.HasPrefix(line, key+":") {
				old = line + "\n"
			}
		}
		add(invalidCase{
			name:     "missing top-level " + key,
			base:     baseAllEmpty,
			old:      old,
			new:      "",
			wantLine: 1,
			want:     []string{"缺少顶层键", "“" + key + "”"},
		})
	}
	add(invalidCase{
		name:           "unknown top-level key",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nextra: []\n",
		wantLineMarker: "extra: []",
		want:           []string{"不认识的键 “extra”", "status-labels、within、previous、issue-state"},
	})
	for _, tc := range []struct {
		key string
		old string
	}{{"status-labels", "status-labels: []"}, {"within", "within: []"}, {"previous", "previous: []"}, {"issue-state", "issue-state: []"}} {
		add(invalidCase{
			name:           tc.key + " not a list",
			base:           baseAllEmpty,
			old:            tc.old,
			new:            tc.key + ": {}",
			wantLineMarker: tc.key + ": {}",
			want:           []string{"键 “" + tc.key + "” 应为列表", "映射"},
		})
	}
	add(invalidCase{
		name:           "status label empty string",
		base:           baseAllEmpty,
		old:            "status-labels: []",
		new:            `status-labels: [""]`,
		wantLineMarker: `status-labels: [""]`,
		want:           []string{"键 “status-labels”", "空字符串"},
	})
	add(invalidCase{
		name:           "status label duplicate",
		base:           baseAllEmpty,
		old:            "status-labels: []",
		new:            "status-labels: [in-progress, in-progress]",
		wantLineMarker: "status-labels: [in-progress, in-progress]",
		want:           []string{"键 “status-labels”", "“in-progress” 重复", "前一次在第 1 行"},
	})
	add(invalidCase{
		name:           "status label none",
		base:           baseAllEmpty,
		old:            "status-labels: []",
		new:            "status-labels: [in-progress, none]",
		wantLineMarker: "status-labels: [in-progress, none]",
		want:           []string{"键 “status-labels”", "“none”"},
	})
	add(invalidCase{
		name:           "status label not string",
		base:           baseAllEmpty,
		old:            "status-labels: []",
		new:            "status-labels: [1]",
		wantLineMarker: "status-labels: [1]",
		want:           []string{"键 “status-labels” 的列表项应为字符串", "“1”"},
	})
	add(invalidCase{
		name:           "duplicate top-level key",
		base:           baseAllEmpty,
		old:            "within: []\n",
		new:            "within: []\nwithin: []\n",
		wantLineMarker: "within: []",
		wantLineOcc:    2,
		want:           []string{"键 “within” 重复", "前一次在第 2 行"},
	})
	add(invalidCase{
		name:           "non-string key top level",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\n123: []\n",
		wantLineMarker: "123: []",
		want:           []string{"映射的键必须是字符串", "123"},
	})
	for _, tc := range []struct {
		name string
		old  string
		new  string
		key  string
	}{
		{"within scalar item", "within: []", "within: [a]", "within"},
		{"previous scalar item", "previous: []", "previous: [a]", "previous"},
		{"issue-state scalar item", "issue-state: []", "issue-state: [a]", "issue-state"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseAllEmpty,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           []string{"键 “" + tc.key + "” 的列表项必须是映射", "“a”"},
		})
	}

	// Within required fields and structure.
	for _, tc := range []struct {
		name string
		old  string
		key  string
	}{
		{"within missing after", "after: returned, ", "after"},
		{"within missing expect", "expect: [started], ", "expect"},
		{"within missing limit", "limit: 30m, ", "limit"},
		{"within missing tell", ", tell: [assignee]", "tell"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseWithinFlow,
			old:            tc.old,
			new:            "",
			wantLineMarker: "  - {",
			want:           []string{"缺少键 “" + tc.key + "”"},
		})
	}
	add(invalidCase{
		name:           "within unknown key",
		base:           baseWithinFlow,
		old:            "tell: [assignee]}",
		new:            "tell: [assignee], bogus: 1}",
		wantLineMarker: "bogus: 1",
		want:           []string{"不认识的键 “bogus”", "after、kind、expect、limit、at-least、tell"},
	})
	add(invalidCase{
		name:           "within after wrong type",
		base:           baseWithin,
		old:            "after: returned",
		new:            "after: 123",
		wantLineMarker: "after: 123",
		want:           []string{"键 “after” 应为字符串", "“123”"},
	})
	for _, value := range []string{"landed", "completed", "withdrawn", "replanned"} {
		add(invalidCase{
			name:           "within after ending or replanned " + value,
			base:           baseWithin,
			old:            "after: returned",
			new:            "after: " + value,
			wantLineMarker: "after: " + value,
			want:           []string{"键 “after”", "“" + value + "”", "不能用"},
		})
	}
	for _, value := range []string{DependenciesMet, BoardDependenciesMet, UnitDispatched, TargetCIFinished, TargetCIRecovered} {
		add(invalidCase{
			name:           "within after derived not allowed " + value,
			base:           baseWithin,
			old:            "after: returned",
			new:            "after: " + value,
			wantLineMarker: "after: " + value,
			want:           []string{"键 “after”", "“" + value + "”", "不能用于 after"},
		})
	}
	add(invalidCase{
		name:           "within after unknown",
		base:           baseWithin,
		old:            "after: returned",
		new:            "after: foo",
		wantLineMarker: "after: foo",
		want:           []string{"键 “after”", "“foo”", "不认识"},
	})

	// Within kind.
	add(invalidCase{
		name:           "within kind unknown",
		base:           baseWithin,
		old:            "kind: unit",
		new:            "kind: module",
		wantLineMarker: "kind: module",
		want:           []string{"键 “kind”", "“module”", "不认识"},
	})
	for _, kind := range []string{"task", "work-item"} {
		add(invalidCase{
			name:           "within kind not applicable " + kind,
			base:           baseWithin,
			old:            "kind: unit",
			new:            "kind: " + kind,
			wantLineMarker: "kind: " + kind,
			want:           []string{"键 “kind”", "“" + kind + "”", "不能用于 after “returned”", "只适用于 unit"},
		})
	}
	add(invalidCase{
		name:           "within dependency-waiting kind task",
		base:           baseWithinBlocked,
		old:            "kind: unit",
		new:            "kind: task",
		wantLineMarker: "kind: task",
		want:           []string{"键 “kind”", "“task”", "不能用于 after “dependency-waiting”", "只适用于 unit、work-item"},
	})
	add(invalidCase{
		name:           "within children-ended kind unit",
		base:           baseWithinChildrenEnded,
		old:            "kind: task",
		new:            "kind: unit",
		wantLineMarker: "kind: unit",
		want:           []string{"键 “kind”", "“unit”", "不能用于 after “children-ended”", "只适用于 task"},
	})
	add(invalidCase{
		name:           "within target-ci-started kind forbidden",
		base:           baseWithinTargetCIStarted,
		old:            "    expect: [target-ci-finished]\n",
		new:            "    kind: unit\n    expect: [target-ci-finished]\n",
		wantLineMarker: "kind: unit",
		want:           []string{"键 “kind”", "“unit”", "不能写在 after 是 “target-ci-started” 的规则里", "target-ci-* 不属于任何条目"},
	})
	add(invalidCase{
		name:           "within target-ci-failed kind forbidden",
		base:           baseWithinTargetCIFailed,
		old:            "    expect: [target-ci-recovered]\n",
		new:            "    kind: task\n    expect: [target-ci-recovered]\n",
		wantLineMarker: "kind: task",
		want:           []string{"键 “kind”", "“task”", "不能写在 after 是 “target-ci-failed” 的规则里"},
	})

	// Within expect.
	add(invalidCase{
		name:           "within expect empty",
		base:           baseWithin,
		old:            "expect: [started]",
		new:            "expect: []",
		wantLineMarker: "expect: []",
		want:           []string{"键 “expect” 不能是空列表"},
	})
	add(invalidCase{
		name:           "within expect duplicate",
		base:           baseWithin,
		old:            "expect: [started]",
		new:            "expect: [started, started]",
		wantLineMarker: "expect: [started, started]",
		want:           []string{"键 “expect”", "“started” 重复", "前一次在第 5 行"},
	})
	add(invalidCase{
		name:           "within expect unknown",
		base:           baseWithin,
		old:            "expect: [started]",
		new:            "expect: [bogus]",
		wantLineMarker: "expect: [bogus]",
		want:           []string{"键 “expect”", "“bogus”", "不认识"},
	})
	add(invalidCase{
		name:           "within expect item not string",
		base:           baseWithin,
		old:            "expect: [started]",
		new:            "expect: [true]",
		wantLineMarker: "expect: [true]",
		want:           []string{"键 “expect” 的列表项应为字符串", "“true”"},
	})
	add(invalidCase{
		name:           "within non-string key in rule",
		base:           baseWithinFlow,
		old:            "tell: [assignee]}",
		new:            "tell: [assignee], 123: 1}",
		wantLineMarker: "123: 1",
		want:           []string{"映射的键必须是字符串", "123"},
	})
	for _, name := range derivedNames() {
		add(invalidCase{
			name:           "within expect derived where after is event " + name,
			base:           baseWithin,
			old:            "expect: [started]",
			new:            "expect: [" + name + "]",
			wantLineMarker: "expect: [" + name + "]",
			want:           []string{"键 “expect”", "“" + name + "”", "推导名", "不能用于 after “returned”"},
		})
	}
	add(invalidCase{
		name:           "within expect not applicable to default kinds",
		base:           baseWithinStarted,
		old:            "expect: [completed]",
		new:            "expect: [submitted]",
		wantLineMarker: "expect: [submitted]",
		want:           []string{"键 “expect”", "“submitted”", "不用于 work-item", "只适用于 unit", "没有写 kind", "覆盖 after 适用的全部条目种类", "写 kind 可以缩小范围"},
	})
	add(invalidCase{
		name:           "within expect not applicable to task kind",
		base:           baseWithinChildrenEnded,
		old:            "expect: [completed]",
		new:            "expect: [submitted]",
		wantLineMarker: "expect: [submitted]",
		want:           []string{"键 “expect”", "“submitted”", "不用于 task", "只适用于 unit"},
	})
	add(invalidCase{
		name:           "within dependency-waiting board expect needs kind unit",
		base:           baseWithinBlocked,
		old:            "    kind: unit\n",
		new:            "",
		wantLineMarker: "expect: [dependencies-met, board-dependencies-met]",
		want:           []string{"键 “expect”", "“board-dependencies-met”", "不用于 work-item", "只适用于 unit", "没有写 kind", "写 kind 可以缩小范围"},
	})
	add(invalidCase{
		name:           "within dependency-waiting kind work-item board expect",
		base:           baseWithinBlocked,
		old:            "kind: unit",
		new:            "kind: work-item",
		wantLineMarker: "expect: [dependencies-met, board-dependencies-met]",
		want:           []string{"键 “expect”", "“board-dependencies-met”", "不用于 work-item", "只适用于 unit"},
	})
	add(invalidCase{
		name:           "within dependency-waiting expect event",
		base:           baseWithin,
		old:            "after: returned",
		new:            "after: dependency-waiting",
		wantLineMarker: "expect: [started]",
		want:           []string{"键 “expect”", "“started”", "dependency-waiting", "只能是 dependencies-met、board-dependencies-met"},
	})
	for _, name := range append([]string{"started", "completed", "bogus"}, derivedNames()...) {
		if name == DependenciesMet || name == BoardDependenciesMet {
			continue
		}
		want := []string{"键 “expect”", "“" + name + "”"}
		if name == "bogus" {
			want = append(want, "不认识", "只能是 dependencies-met、board-dependencies-met")
		} else {
			want = append(want, "不能用于 after “dependency-waiting”", "只能是 dependencies-met、board-dependencies-met")
		}
		add(invalidCase{
			name:           "within dependency-waiting expect disallowed " + name,
			base:           baseWithinBlocked,
			old:            "expect: [dependencies-met, board-dependencies-met]",
			new:            "expect: [" + name + "]",
			wantLineMarker: "expect: [" + name + "]",
			want:           want,
		})
	}
	for _, name := range append([]string{"started", "completed", "bogus"}, derivedNames()...) {
		if name == TargetCIFinished {
			continue
		}
		want := []string{"键 “expect”", "“" + name + "”"}
		if name == "bogus" {
			want = append(want, "不认识", "只能是 target-ci-finished")
		} else {
			want = append(want, "不能用于 after “target-ci-started”", "只能是 target-ci-finished")
		}
		add(invalidCase{
			name:           "within target-ci-started expect disallowed " + name,
			base:           baseWithinTargetCIStarted,
			old:            "expect: [target-ci-finished]",
			new:            "expect: [" + name + "]",
			wantLineMarker: "expect: [" + name + "]",
			want:           want,
		})
	}
	for _, name := range append([]string{"started", "completed", "bogus"}, derivedNames()...) {
		if name == TargetCIRecovered {
			continue
		}
		want := []string{"键 “expect”", "“" + name + "”"}
		if name == "bogus" {
			want = append(want, "不认识", "只能是 target-ci-recovered")
		} else {
			want = append(want, "不能用于 after “target-ci-failed”", "只能是 target-ci-recovered")
		}
		add(invalidCase{
			name:           "within target-ci-failed expect disallowed " + name,
			base:           baseWithinTargetCIFailed,
			old:            "expect: [target-ci-recovered]",
			new:            "expect: [" + name + "]",
			wantLineMarker: "expect: [" + name + "]",
			want:           want,
		})
	}

	// Within limit and at-least.
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{`"30"`, []string{"键 “limit”", "“30”", "不是合法的 Go 时长"}},
		{"1d", []string{"键 “limit”", "“1d”", "不是合法的 Go 时长"}},
		{"abc", []string{"键 “limit”", "“abc”", "不是合法的 Go 时长"}},
		{"0s", []string{"键 “limit”", "“0s”", "必须大于零"}},
		{"-1h", []string{"键 “limit”", "“-1h”", "必须大于零"}},
	} {
		add(invalidCase{
			name:           "within limit malformed " + tc.value,
			base:           baseWithin,
			old:            "limit: 30m",
			new:            "limit: " + tc.value,
			wantLineMarker: "limit: " + tc.value,
			want:           tc.want,
		})
	}
	add(invalidCase{
		name:           "within limit not string",
		base:           baseWithin,
		old:            "limit: 30m",
		new:            "limit: 30",
		wantLineMarker: "limit: 30",
		want:           []string{"键 “limit” 应为字符串", "Go 时长", "30m", "24h", "3x", "现在的值是“30”"},
	})
	add(invalidCase{
		name:           "within at-least not string",
		base:           baseWithinTargetCIStarted,
		old:            "at-least: 30m",
		new:            "at-least: 60",
		wantLineMarker: "at-least: 60",
		want:           []string{"键 “at-least” 应为字符串", "Go 时长", "30m", "1h", "现在的值是“60”"},
	})
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"1e2x", "不接受指数写法"},
		{"0x", "必须大于零"},
		{"-1x", "不是合法的倍数"},
		{"1.5.2x", "不是合法的倍数"},
		{"x", "不是合法的倍数"},
	} {
		add(invalidCase{
			name:           "within limit multiple malformed " + tc.value,
			base:           baseWithinTargetCIStarted,
			old:            "limit: 3x",
			new:            "limit: " + tc.value,
			wantLineMarker: "limit: " + tc.value,
			want:           []string{"键 “limit”", "“" + tc.value + "”", tc.want},
		})
	}
	for _, tc := range []struct {
		name   string
		base   string
		old    string
		new    string
		marker string
		after  string
	}{
		{"within multiple after children-ended", baseWithinChildrenEnded, "limit: 1h", "limit: 3x\n    at-least: 1h", "limit: 3x", "children-ended"},
		{"within multiple after dependency-waiting", baseWithinBlocked, "limit: 24h", "limit: 3x\n    at-least: 1h", "limit: 3x", "dependency-waiting"},
		{"within multiple after target-ci-failed", baseWithinTargetCIFailed, "limit: 2h", "limit: 3x\n    at-least: 1h", "limit: 3x", "target-ci-failed"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           tc.base,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.marker,
			want:           []string{"键 “limit”", "“3x”", "after “" + tc.after + "”", "倍数只能用于事件或 target-ci-started"},
		})
	}
	add(invalidCase{
		name:           "within at-least missing for multiple",
		base:           baseWithin,
		old:            "limit: 30m",
		new:            "limit: 3x",
		wantLineMarker: "- after: returned",
		want:           []string{"缺少键 “at-least”", "“3x”", "倍数时必须写"},
	})
	add(invalidCase{
		name:           "within at-least forbidden for fixed",
		base:           baseWithin,
		old:            "    tell: [assignee]\n",
		new:            "    at-least: 1h\n    tell: [assignee]\n",
		wantLineMarker: "at-least: 1h",
		want:           []string{"键 “at-least” 的取值 “1h” 不能写", "limit 的取值 “30m” 不是倍数"},
	})
	for _, value := range []string{"0s", "-1h", `"30"`} {
		add(invalidCase{
			name:           "within at-least malformed " + value,
			base:           baseWithinTargetCIStarted,
			old:            "at-least: 30m",
			new:            "at-least: " + value,
			wantLineMarker: "at-least: " + value,
			want:           []string{"键 “at-least”", "“" + strings.Trim(value, `"`) + "”"},
		})
	}
	add(invalidCase{
		name:           "within at-least multiple",
		base:           baseWithinTargetCIStarted,
		old:            "at-least: 30m",
		new:            "at-least: 3x",
		wantLineMarker: "at-least: 3x",
		want:           []string{"键 “at-least”", "“3x”", "不能是倍数"},
	})

	// Within tell.
	add(invalidCase{
		name:           "within tell empty",
		base:           baseWithin,
		old:            "tell: [assignee]",
		new:            "tell: []",
		wantLineMarker: "tell: []",
		want:           []string{"键 “tell” 不能是空列表"},
	})
	add(invalidCase{
		name:           "within tell duplicate",
		base:           baseWithin,
		old:            "tell: [assignee]",
		new:            "tell: [assignee, assignee]",
		wantLineMarker: "tell: [assignee, assignee]",
		want:           []string{"键 “tell”", "“assignee” 重复", "前一次在第 7 行"},
	})
	add(invalidCase{
		name:           "within tell unknown role",
		base:           baseWithin,
		old:            "tell: [assignee]",
		new:            "tell: [bot]",
		wantLineMarker: "tell: [bot]",
		want:           []string{"键 “tell”", "“bot” 不认识", "owner 或 assignee"},
	})
	add(invalidCase{
		name:           "within tell item not string",
		base:           baseWithin,
		old:            "tell: [assignee]",
		new:            "tell: [true]",
		wantLineMarker: "tell: [true]",
		want:           []string{"键 “tell” 的列表项应为字符串", "“true”"},
	})
	add(invalidCase{
		name:           "within tell not a list",
		base:           baseWithin,
		old:            "tell: [assignee]",
		new:            "tell: assignee",
		wantLineMarker: "tell: assignee",
		want:           []string{"键 “tell” 应为列表", "“assignee”"},
	})
	for _, tc := range []struct {
		base  string
		after string
		old   string
		new   string
	}{
		{baseWithinTargetCIStarted, "target-ci-started", "tell: [owner]", "tell: [assignee]"},
		{baseWithinTargetCIStarted, "target-ci-started", "tell: [owner]", "tell: [owner, assignee]"},
		{baseWithinTargetCIFailed, "target-ci-failed", "tell: [owner]", "tell: [assignee]"},
	} {
		add(invalidCase{
			name:           "within " + tc.after + " tell " + tc.new,
			base:           tc.base,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           []string{"键 “tell”", tc.new[len("tell: "):], "只能是 [owner]", tc.after},
		})
	}

	// Previous required fields and keys.
	for _, tc := range []struct {
		name string
		old  string
		key  string
	}{
		{"previous missing event", "event: submitted, ", "event"},
		{"previous missing tell", ", tell: [owner, assignee]", "tell"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           basePreviousFlow,
			old:            tc.old,
			new:            "",
			wantLineMarker: "  - {",
			want:           []string{"缺少键 “" + tc.key + "”"},
		})
	}
	add(invalidCase{
		name:           "previous unknown key",
		base:           basePreviousFlow,
		old:            "tell: [owner, assignee]}",
		new:            "tell: [owner, assignee], bogus: 1}",
		wantLineMarker: "bogus: 1",
		want:           []string{"不认识的键 “bogus”", "event、kind、previous、same-commit、require、tell"},
	})
	add(invalidCase{
		name:           "previous missing both previous and require",
		base:           basePreviousPrevOnly,
		old:            "    previous: [started]\n",
		new:            "",
		wantLineMarker: "- event: submitted",
		want:           []string{"键 “previous” 和 “require” 至少要写一个"},
	})

	// Previous event and kind.
	for _, value := range []string{"created", "replanned"} {
		add(invalidCase{
			name:           "previous event forbidden " + value,
			base:           basePrevious,
			old:            "event: started",
			new:            "event: " + value,
			wantLineMarker: "event: " + value,
			want:           []string{"键 “event”", "“" + value + "”", "不能是 created 或 replanned"},
		})
	}
	for _, name := range derivedNames() {
		add(invalidCase{
			name:           "previous event derived " + name,
			base:           basePrevious,
			old:            "event: started",
			new:            "event: " + name,
			wantLineMarker: "event: " + name,
			want:           []string{"键 “event”", "“" + name + "”", "推导名", "只能是事件"},
		})
	}
	add(invalidCase{
		name:           "previous event unknown",
		base:           basePrevious,
		old:            "event: started",
		new:            "event: foo",
		wantLineMarker: "event: foo",
		want:           []string{"键 “event”", "“foo” 不认识", "必须是事件名"},
	})
	add(invalidCase{
		name:           "previous kind unknown",
		base:           basePrevious,
		old:            "kind: unit",
		new:            "kind: module",
		wantLineMarker: "kind: module",
		want:           []string{"键 “kind”", "“module” 不认识"},
	})
	add(invalidCase{
		name:           "previous kind not applicable",
		base:           basePrevious,
		old:            "kind: unit",
		new:            "kind: task",
		wantLineMarker: "kind: task",
		want:           []string{"键 “kind”", "“task”", "不能用于 event “started”", "只适用于 unit、work-item"},
	})

	// Previous previous list.
	add(invalidCase{
		name:           "previous list empty",
		base:           basePrevious,
		old:            "previous: [dispatched, returned]",
		new:            "previous: []",
		wantLineMarker: "previous: []",
		want:           []string{"键 “previous” 不能是空列表"},
	})
	add(invalidCase{
		name:           "previous list duplicate",
		base:           basePrevious,
		old:            "previous: [dispatched, returned]",
		new:            "previous: [dispatched, dispatched]",
		wantLineMarker: "previous: [dispatched, dispatched]",
		want:           []string{"键 “previous”", "“dispatched” 重复", "前一次在第 6 行"},
	})
	for _, name := range derivedNames() {
		add(invalidCase{
			name:           "previous list derived " + name,
			base:           basePrevious,
			old:            "previous: [dispatched, returned]",
			new:            "previous: [" + name + "]",
			wantLineMarker: "previous: [" + name + "]",
			want:           []string{"键 “previous”", "“" + name + "”", "推导名", "只能是事件"},
		})
	}
	add(invalidCase{
		name:           "previous list unknown",
		base:           basePrevious,
		old:            "previous: [dispatched, returned]",
		new:            "previous: [foo]",
		wantLineMarker: "previous: [foo]",
		want:           []string{"键 “previous”", "“foo” 不认识", "必须是事件名"},
	})
	add(invalidCase{
		name:           "previous list item not string",
		base:           basePrevious,
		old:            "previous: [dispatched, returned]",
		new:            "previous: [1]",
		wantLineMarker: "previous: [1]",
		want:           []string{"键 “previous” 的列表项应为字符串", "“1”"},
	})

	// Previous same-commit.
	for _, value := range []string{"yes", "on", `"true"`} {
		add(invalidCase{
			name:           "same-commit not boolean " + value,
			base:           basePreviousSameCommit,
			old:            "same-commit: true",
			new:            "same-commit: " + value,
			wantLineMarker: "same-commit: " + value,
			want:           []string{"键 “same-commit” 应为布尔值 true 或 false"},
		})
	}
	add(invalidCase{
		name:           "same-commit true without previous",
		base:           basePreviousRequireOnly,
		old:            "    require: dependencies-met\n",
		new:            "    require: dependencies-met\n    same-commit: true\n",
		wantLineMarker: "same-commit: true",
		want:           []string{"键 “same-commit”", "必须同时有 previous", "“true”"},
	})
	add(invalidCase{
		name:           "same-commit false without previous",
		base:           basePreviousRequireOnly,
		old:            "    require: dependencies-met\n",
		new:            "    require: dependencies-met\n    same-commit: false\n",
		wantLineMarker: "same-commit: false",
		want:           []string{"键 “same-commit”", "必须同时有 previous", "“false”"},
	})

	// Previous require positions.
	add(invalidCase{
		name:           "require dependencies-met wrong event",
		base:           basePrevious,
		old:            "event: started",
		new:            "event: submitted",
		wantLineMarker: "require: dependencies-met",
		want:           []string{"键 “require”", "“dependencies-met”", "只能写在 event 是 started 的规则里", "“submitted”"},
	})
	add(invalidCase{
		name:           "require board-dependencies-met wrong event",
		base:           basePrevious,
		old:            "require: dependencies-met",
		new:            "require: board-dependencies-met",
		wantLineMarker: "require: board-dependencies-met",
		want:           []string{"键 “require”", "“board-dependencies-met”", "只能写在 event 是 boarded 的规则里"},
	})
	add(invalidCase{
		name:           "require children-ended missing kind",
		base:           basePreviousChildrenEnded,
		old:            "    kind: task\n",
		new:            "",
		wantLineMarker: "require: children-ended",
		want:           []string{"键 “require”", "“children-ended”", "必须写 kind: task"},
	})
	add(invalidCase{
		name:           "require children-ended kind unit",
		base:           basePreviousChildrenEnded,
		old:            "kind: task",
		new:            "kind: unit",
		wantLineMarker: "require: children-ended",
		want:           []string{"键 “require”", "“children-ended”", "现在的 kind 是 “unit”"},
	})
	add(invalidCase{
		name:           "require children-ended wrong event",
		base:           basePreviousChildrenEnded,
		old:            "event: completed",
		new:            "event: withdrawn",
		wantLineMarker: "require: children-ended",
		want:           []string{"键 “require”", "“children-ended”", "现在的 event 是 “withdrawn”"},
	})
	for _, name := range []string{DependencyWaiting, UnitDispatched, TargetCIStarted, TargetCIFinished, TargetCIFailed, TargetCIRecovered, "foo"} {
		want := []string{"键 “require”", "“" + name + "”"}
		if name == "foo" {
			want = append(want, "不认识", "只能是 dependencies-met、board-dependencies-met 或 children-ended")
		} else {
			want = append(want, "不能用于 require", "dependencies-met、board-dependencies-met 或 children-ended")
		}
		add(invalidCase{
			name:           "require disallowed value " + name,
			base:           basePrevious,
			old:            "require: dependencies-met",
			new:            "require: " + name,
			wantLineMarker: "require: " + name,
			want:           want,
		})
	}

	// Issue-state required fields and keys.
	for _, tc := range []struct {
		name string
		old  string
		key  string
	}{
		{"issue-state missing event", "event: submitted, ", "event"},
		{"issue-state missing state", "state: [needs-acceptance], ", "state"},
		{"issue-state missing by", ", by: assignee", "by"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseIssueStateFlow,
			old:            tc.old,
			new:            "",
			wantLineMarker: "  - {",
			want:           []string{"缺少键 “" + tc.key + "”"},
		})
	}
	add(invalidCase{
		name:           "issue-state unknown key",
		base:           baseIssueStateFlow,
		old:            "by: assignee}",
		new:            "by: assignee, bogus: 1}",
		wantLineMarker: "bogus: 1",
		want:           []string{"不认识的键 “bogus”", "event、kind、state、by"},
	})

	// Issue-state event, kind, state, by.
	for _, name := range derivedNames() {
		if name == UnitDispatched {
			continue
		}
		add(invalidCase{
			name:           "issue-state event derived " + name,
			base:           baseIssueState,
			old:            "event: submitted",
			new:            "event: " + name,
			wantLineMarker: "event: " + name,
			want:           []string{"键 “event”", "“" + name + "”", "不能用于 issue-state", "只能是事件名或 unit-dispatched"},
		})
	}
	add(invalidCase{
		name:           "issue-state event unknown",
		base:           baseIssueState,
		old:            "event: submitted",
		new:            "event: foo",
		wantLineMarker: "event: foo",
		want:           []string{"键 “event”", "“foo” 不认识", "必须是事件名或 unit-dispatched"},
	})
	add(invalidCase{
		name:           "issue-state kind unknown",
		base:           baseIssueState,
		old:            "kind: unit",
		new:            "kind: module",
		wantLineMarker: "kind: module",
		want:           []string{"键 “kind”", "“module” 不认识"},
	})
	add(invalidCase{
		name:           "issue-state kind not applicable",
		base:           baseIssueState,
		old:            "kind: unit",
		new:            "kind: task",
		wantLineMarker: "kind: task",
		want:           []string{"键 “kind”", "“task”", "不能用于 event “submitted”", "只适用于 unit"},
	})
	add(invalidCase{
		name:           "issue-state unit-dispatched kind not task",
		base:           baseIssueStateUnitDispatched,
		old:            "kind: task",
		new:            "kind: unit",
		wantLineMarker: "kind: unit",
		want:           []string{"键 “kind”", "“unit”", "不能用于 event “unit-dispatched”", "只适用于 task"},
	})
	add(invalidCase{
		name:           "issue-state state empty list",
		base:           baseIssueState,
		old:            "state: [needs-acceptance]",
		new:            "state: []",
		wantLineMarker: "state: []",
		want:           []string{"键 “state” 不能是空列表"},
	})
	add(invalidCase{
		name:           "issue-state state duplicate",
		base:           baseIssueState,
		old:            "state: [needs-acceptance]",
		new:            "state: [needs-acceptance, needs-acceptance]",
		wantLineMarker: "state: [needs-acceptance, needs-acceptance]",
		want:           []string{"键 “state”", "“needs-acceptance” 重复", "前一次在第 7 行"},
	})
	add(invalidCase{
		name:           "issue-state state unknown label",
		base:           baseIssueState,
		old:            "state: [needs-acceptance]",
		new:            "state: [unknown]",
		wantLineMarker: "state: [unknown]",
		want:           []string{"键 “state”", "“unknown” 不在 status-labels 里，也不是 none"},
	})
	add(invalidCase{
		name:           "issue-state state item not string",
		base:           baseIssueState,
		old:            "state: [needs-acceptance]",
		new:            "state: [1]",
		wantLineMarker: "state: [1]",
		want:           []string{"键 “state” 的列表项应为字符串", "“1”"},
	})
	add(invalidCase{
		name:           "issue-state state empty string",
		base:           baseIssueState,
		old:            "state: [needs-acceptance]",
		new:            `state: [""]`,
		wantLineMarker: `state: [""]`,
		want:           []string{"键 “state”", "不能是空字符串", "status-labels", "none"},
	})
	add(invalidCase{
		name:           "issue-state by unknown role",
		base:           baseIssueState,
		old:            "by: assignee",
		new:            "by: bot",
		wantLineMarker: "by: bot",
		want:           []string{"键 “by”", "“bot” 不认识", "owner 或 assignee"},
	})
	add(invalidCase{
		name:           "issue-state by wrong type",
		base:           baseIssueState,
		old:            "by: assignee",
		new:            "by: 123",
		wantLineMarker: "by: 123",
		want:           []string{"键 “by” 应为字符串", "“123”"},
	})

	// Issue-state without usable status-labels.
	add(invalidCase{
		name:           "issue-state without status-labels key",
		base:           baseIssueState,
		old:            "status-labels: [in-progress, needs-info, needs-acceptance]\n",
		new:            "",
		wantLineMarker: "within: []",
		want:           []string{"缺少顶层键", "“status-labels”"},
	})
	add(invalidCase{
		name:           "issue-state with status-labels not a list",
		base:           baseIssueState,
		old:            "status-labels: [in-progress, needs-info, needs-acceptance]",
		new:            "status-labels: in-progress",
		wantLineMarker: "status-labels: in-progress",
		want:           []string{"键 “status-labels” 应为列表", "“in-progress”"},
	})

	// Duplicate rules.
	add(invalidCase{
		name:           "within duplicate rule",
		base:           baseWithin,
		old:            "previous: []\n",
		new:            "  - after: returned\n    kind: unit\n    expect: [started]\n    limit: 1h\n    tell: [assignee]\nprevious: []\n",
		wantLineMarker: "  - after: returned",
		wantLineOcc:    2,
		want:           []string{"within 规则重复", "前一条在第 3 行"},
	})
	add(invalidCase{
		name:           "issue-state misspelled kind is not duplicate",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state:\n  - event: started\n    kind: unti\n    state: [none]\n    by: owner\n  - event: started\n    kind: work-item\n    state: [none]\n    by: assignee\n",
		wantLineMarker: "kind: unti",
		want:           []string{"键 “kind”", "“unti” 不认识"},
	})
	add(invalidCase{
		name:           "previous misspelled kind is not duplicate",
		base:           baseAllEmpty,
		old:            "previous: []\n",
		new:            "previous:\n  - event: completed\n    kind: unti\n    previous: [withdrawn]\n    tell: [owner]\n  - event: completed\n    kind: task\n    previous: [withdrawn]\n    tell: [owner]\n",
		wantLineMarker: "kind: unti",
		want:           []string{"键 “kind”", "“unti” 不认识"},
	})
	add(invalidCase{
		name:           "within misspelled tell role is not duplicate",
		base:           baseAllEmpty,
		old:            "within: []\n",
		new:            "within:\n  - {after: returned, expect: [started], limit: 30m, tell: [owner]}\n  - {after: returned, expect: [started], limit: 30m, tell: [owner, asignee]}\n",
		wantLineMarker: "asignee",
		want:           []string{"键 “tell”", "“asignee” 不认识", "owner 或 assignee"},
	})
	add(invalidCase{
		name:           "previous duplicate through parse",
		base:           baseAllEmpty,
		old:            "previous: []\n",
		new:            "previous:\n  - event: completed\n    previous: [withdrawn]\n    tell: [owner]\n  - event: completed\n    kind: task\n    previous: [withdrawn]\n    tell: [assignee]\n",
		wantLineMarker: "- event: completed",
		wantLineOcc:    2,
		want:           []string{"previous 规则重复", "前一条在第 4 行"},
	})
	add(invalidCase{
		name:           "issue-state duplicate through parse",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state:\n  - event: started\n    state: [none]\n    by: owner\n  - event: started\n    kind: work-item\n    state: [none]\n    by: assignee\n",
		wantLineMarker: "- event: started",
		wantLineOcc:    2,
		want:           []string{"issue-state 规则重复", "前一条在第 5 行"},
	})

	runInvalidCases(t, cases)
}

// TestParseValidEdgeCases checks accepted spellings and defaults.
func TestParseValidEdgeCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data string
	}{
		{
			name: "decimal multiple",
			data: strings.Replace(baseWithinTargetCIStarted, "limit: 3x", "limit: 1.5x", 1),
		},
		{
			name: "same-commit false",
			data: strings.Replace(basePreviousSameCommit, "same-commit: true", "same-commit: false", 1),
		},
		{
			name: "dependency-waiting without kind",
			data: `status-labels: []
within:
  - after: dependency-waiting
    expect: [dependencies-met]
    limit: 24h
    tell: [owner]
previous: []
issue-state: []
`,
		},
		{
			name: "dependency-waiting work-item",
			data: `status-labels: []
within:
  - after: dependency-waiting
    kind: work-item
    expect: [dependencies-met]
    limit: 24h
    tell: [assignee]
previous: []
issue-state: []
`,
		},
		{
			name: "children-ended without kind",
			data: `status-labels: []
within:
  - after: children-ended
    expect: [completed]
    limit: 1h
    tell: [owner]
previous: []
issue-state: []
`,
		},
		{
			name: "empty status labels with none",
			data: `status-labels: []
within: []
previous: []
issue-state:
  - event: approved
    state: [none]
    by: owner
`,
		},
		{
			name: "issue-state for work item",
			data: `status-labels: [in-progress]
within: []
previous: []
issue-state:
  - event: created
    kind: work-item
    state: [in-progress]
    by: owner
`,
		},
		{
			name: "board dependencies met without kind",
			data: basePreviousBoard,
		},
		{
			name: "children ended with task",
			data: basePreviousChildrenEnded,
		},
		{
			name: "unit dispatched",
			data: baseIssueStateUnitDispatched,
		},
		{
			name: "blocked dependency with both expect names",
			data: baseWithinBlocked,
		},
		{
			name: "previous entries are not checked for applicability",
			data: `status-labels: []
within: []
previous:
  - event: started
    previous: [dispatched]
    tell: [owner]
issue-state: []
`,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.data))
			if err != nil {
				t.Fatalf("Parse returned error: %v", err)
			}
			if got == nil {
				t.Fatal("Parse returned nil Rules")
			}
		})
	}

	r, err := Parse([]byte(strings.Replace(baseWithinTargetCIStarted, "limit: 3x", "limit: 1.5x", 1)))
	if err != nil {
		t.Fatalf("decimal multiple rejected: %v", err)
	}
	if r.Within[0].Limit.Times != 1.5 || r.Within[0].Limit.AtLeast != 30*time.Minute {
		t.Fatalf("decimal multiple parsed as %+v", r.Within[0].Limit)
	}
	sc, err := Parse([]byte(strings.Replace(basePreviousSameCommit, "same-commit: true", "same-commit: false", 1)))
	if err != nil {
		t.Fatalf("same-commit false rejected: %v", err)
	}
	if len(sc.Previous) != 1 || sc.Previous[0].SameCommit {
		t.Fatalf("same-commit false parsed as %+v", sc.Previous)
	}
}

// TestParseEventNames checks every ledger event name is accepted in each position that allows events.
func TestParseEventNames(t *testing.T) {
	t.Parallel()
	allEventNames := []string{
		"created", "dispatched", "replanned", "started", "submitted", "returned",
		"approved", "boarded", "unboarded", "landed", "completed", "withdrawn", "reopened",
	}
	allowedAfter := []string{"created", "dispatched", "started", "submitted", "returned", "approved", "boarded", "unboarded", "reopened"}
	allowedPreviousEvent := []string{"dispatched", "started", "submitted", "returned", "approved", "boarded", "unboarded", "landed", "completed", "withdrawn", "reopened"}

	for _, event := range allowedAfter {
		event := event
		t.Run("within after "+event, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(`status-labels: []
within:
  - after: %s
    kind: unit
    expect: [completed]
    limit: 30m
    tell: [owner]
previous: []
issue-state: []
`, event)
			if _, err := Parse([]byte(data)); err != nil {
				t.Fatalf("Parse rejected: %v", err)
			}
		})
	}
	for _, event := range allowedPreviousEvent {
		event := event
		t.Run("previous event "+event, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(`status-labels: []
within: []
previous:
  - event: %s
    kind: unit
    previous: [created]
    tell: [owner]
issue-state: []
`, event)
			if _, err := Parse([]byte(data)); err != nil {
				t.Fatalf("Parse rejected: %v", err)
			}
		})
	}
	for _, event := range allEventNames {
		event := event
		t.Run("previous list "+event, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(`status-labels: []
within: []
previous:
  - event: submitted
    previous: [%s]
    tell: [owner]
issue-state: []
`, event)
			if _, err := Parse([]byte(data)); err != nil {
				t.Fatalf("Parse rejected: %v", err)
			}
		})
		t.Run("expect "+event, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(`status-labels: []
within:
  - after: created
    kind: unit
    expect: [%s]
    limit: 30m
    tell: [owner]
previous: []
issue-state: []
`, event)
			if _, err := Parse([]byte(data)); err != nil {
				t.Fatalf("Parse rejected: %v", err)
			}
		})
		t.Run("issue-state "+event, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(`status-labels: []
within: []
previous: []
issue-state:
  - event: %s
    kind: unit
    state: [none]
    by: owner
`, event)
			if _, err := Parse([]byte(data)); err != nil {
				t.Fatalf("Parse rejected: %v", err)
			}
		})
	}
}

// TestParseYAMLErrors checks empty files, syntax errors, extra documents, anchors, aliases, merge keys and duplicate keys.
func TestParseYAMLErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data string
	}{
		{"empty file", ""},
		{"comments only", "# comment\n\n# another\n"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.data))
			if err == nil {
				t.Fatal("Parse accepted empty content")
			}
			if got != nil {
				t.Fatalf("Parse returned Rules %#v with error, want nil", got)
			}
			want := "1: 内容为空，必须有 status-labels、within、previous、issue-state 四个顶层键"
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err.Error(), want)
			}
		})
	}

	t.Run("syntax error verbatim", func(t *testing.T) {
		t.Parallel()
		data := []byte("status-labels: [in-progress\n")
		got, err := Parse(data)
		if err == nil {
			t.Fatal("Parse accepted invalid YAML")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		var node yaml.Node
		wantErr := yaml.NewDecoder(strings.NewReader(string(data))).Decode(&node)
		if wantErr == nil {
			t.Fatal("reference yaml decoder accepted invalid YAML")
		}
		if err.Error() != wantErr.Error() {
			t.Fatalf("error = %q, want library error %q", err.Error(), wantErr.Error())
		}
	})

	t.Run("second document", func(t *testing.T) {
		t.Parallel()
		data := baseAllEmpty + "---\nstatus-labels: [extra]\nwithin: []\nprevious: []\nissue-state: []\n"
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a second document")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "5: ") || !strings.Contains(lines[0], "第二个 YAML 文档") {
			t.Fatalf("error = %q, want second document problem on line 5", err)
		}
	})

	t.Run("anchor and alias", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: &labels [in-progress]
within: []
previous: []
issue-state:
  - event: created
    kind: unit
    state: *labels
    by: owner
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted anchor and alias")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if !strings.HasPrefix(lines[0], "1: ") || !strings.Contains(lines[0], "锚点 &labels") {
			t.Errorf("first problem = %q", lines[0])
		}
		if !strings.HasPrefix(lines[1], "7: ") || !strings.Contains(lines[1], "别名 *labels") {
			t.Errorf("second problem = %q", lines[1])
		}
	})

	t.Run("anchor only", func(t *testing.T) {
		t.Parallel()
		data := strings.Replace(baseWithin, "tell: [assignee]", "tell: &t [assignee]", 1)
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted an anchor")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 1 || !strings.Contains(lines[0], "锚点 &t") {
			t.Fatalf("error = %q, want one anchor problem", err)
		}
	})

	t.Run("merge key", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: [needs-acceptance]
within:
  - &base
    after: returned
    kind: unit
    expect: [started]
    limit: 30m
    tell: [assignee]
  - <<: *base
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a merge key")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 3 {
			t.Fatalf("got %d problems, want 3:\n%s", len(lines), err)
		}
		joined := err.Error()
		for _, want := range []string{"锚点 &base", "合并键 <<", "别名 *base"} {
			if !strings.Contains(joined, want) {
				t.Errorf("error %q does not contain %q", joined, want)
			}
		}
		if strings.Contains(joined, "缺少键") {
			t.Errorf("merge key produced missing-key problems:\n%s", err)
		}
		for i := 0; i < len(lines)-1; i++ {
			if errorLineNumber(t, lines[i]) > errorLineNumber(t, lines[i+1]) {
				t.Errorf("problems not sorted by line:\n%s", err)
			}
		}
	})

	t.Run("duplicate nested key", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - after: returned
    kind: unit
    expect: [started]
    limit: 30m
    limit: 1h
    tell: [assignee]
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a duplicate key")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		want := "7: 键 “limit” 重复，前一次在第 6 行"
		if len(lines) != 1 || lines[0] != want {
			t.Fatalf("error = %q, want %q", err, want)
		}
	})

	t.Run("root not mapping", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte("- item\n"))
		if err == nil {
			t.Fatal("Parse accepted a top-level list")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		if !strings.HasPrefix(err.Error(), "1: ") || !strings.Contains(err.Error(), "顶层必须是映射") {
			t.Fatalf("error = %q", err)
		}
	})

	t.Run("alias rule not followed", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - &a {after: foo, expect: [started], limit: 30m, tell: [owner]}
  - *a
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted an alias")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 3 {
			t.Fatalf("got %d problems, want 3:\n%s", len(lines), err)
		}
		if !strings.HasPrefix(lines[0], "3: ") || !strings.Contains(lines[0], "锚点 &a") {
			t.Errorf("first problem = %q", lines[0])
		}
		if !strings.HasPrefix(lines[1], "3: ") || !strings.Contains(lines[1], "键 “after”") || !strings.Contains(lines[1], "“foo”") {
			t.Errorf("second problem = %q", lines[1])
		}
		if !strings.HasPrefix(lines[2], "4: ") || !strings.Contains(lines[2], "别名 *a") {
			t.Errorf("third problem = %q", lines[2])
		}
		if n := strings.Count(err.Error(), "“foo”"); n != 1 {
			t.Errorf("unknown after echoed %d times, want 1:\n%s", n, err)
		}
	})

	t.Run("alias list item not followed", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - {after: &v returned, expect: [started], limit: 30m, tell: [owner]}
  - {after: returned, expect: [started, *v], limit: 30m, tell: [owner]}
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted an alias list item")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if !strings.Contains(lines[0], "锚点 &v") || !strings.Contains(lines[1], "别名 *v") {
			t.Fatalf("problems = %q, want anchor and alias", err)
		}
		if strings.Contains(err.Error(), "规则重复") || strings.Contains(err.Error(), "应为字符串") {
			t.Fatalf("alias item caused further problems:\n%s", err)
		}
	})

	t.Run("merge key skips same-commit previous check", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous:
  - &a {event: submitted, previous: [started], tell: [owner]}
  - {<<: *a, kind: unit, same-commit: true}
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a merge key")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 3 {
			t.Fatalf("got %d problems, want 3:\n%s", len(lines), err)
		}
		joined := err.Error()
		for _, want := range []string{"锚点 &a", "合并键 <<", "别名 *a"} {
			if !strings.Contains(joined, want) {
				t.Errorf("error %q does not contain %q", joined, want)
			}
		}
		if strings.Contains(joined, "same-commit") || strings.Contains(joined, "必须同时有 previous") {
			t.Errorf("merge key produced same-commit problem:\n%s", err)
		}
	})

	t.Run("alias rule and unrelated error both reported", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - {after: returned, expect: [started], limit: 30m, tell: &t [owner]}
  - {after: returned, expect: [started], limit: 30m, tell: *t}
  - {after: bogus, expect: [started], limit: 30m, tell: [owner]}
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted an alias")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 3 {
			t.Fatalf("got %d problems, want 3:\n%s", len(lines), err)
		}
		joined := err.Error()
		for _, want := range []string{"锚点 &t", "别名 *t", "“bogus” 不认识"} {
			if !strings.Contains(joined, want) {
				t.Errorf("error %q does not contain %q", joined, want)
			}
		}
		if strings.Contains(joined, "规则重复") {
			t.Errorf("alias rule reported as duplicate:\n%s", err)
		}
	})

	t.Run("block scalar value escaped", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - after: |
      returned
    expect: [started]
    limit: 30m
    tell: [owner]
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted block scalar value")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 1 || !strings.Contains(lines[0], `returned\n`) || !strings.Contains(lines[0], "“after”") {
			t.Fatalf("error = %q, want one escaped problem", err)
		}
	})

	t.Run("quoted value newline escaped", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within:
  - after: "foo\n1: 假问题"
    expect: [started]
    limit: 30m
    tell: [owner]
previous: []
issue-state: []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a value with a newline")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "“foo\\n1: 假问题”") {
			t.Fatalf("error = %q, want escaped value on one line", err)
		}
	})

	t.Run("key newline escaped", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous: []
issue-state: []
"fo\no": []
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a key with a newline")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "“fo\\no”") {
			t.Fatalf("error = %q, want escaped key on one line", err)
		}
	})
}

// TestParseMultipleProblems checks that every problem is listed once, in line-number order.
func TestParseMultipleProblems(t *testing.T) {
	t.Parallel()
	const data = `status-labels: [needs-acceptance]
within:
  - after: returned
    kind: unit
    expect: [started]
    tell: [assignee]
    bogus: true
previous:
  - event: created
    kind: unit
    previous: [dispatched]
    tell: [owner]
issue-state:
  - event: submitted
    kind: unit
    state: [unknown]
    by: owner
`
	got, err := Parse([]byte(data))
	if err == nil {
		t.Fatal("Parse accepted invalid content")
	}
	if got != nil {
		t.Fatalf("Parse returned Rules %#v with error, want nil", got)
	}
	lines := errorLines(t, err)
	want := []struct {
		line  string
		token []string
	}{
		{"3: ", []string{"缺少键 “limit”"}},
		{"7: ", []string{"不认识的键 “bogus”"}},
		{"9: ", []string{"键 “event”", "“created”"}},
		{"16: ", []string{"键 “state”", "“unknown”"}},
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(lines), len(want), err)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w.line) {
			t.Errorf("problem %d = %q, want prefix %q", i, lines[i], w.line)
		}
		for _, token := range w.token {
			if !strings.Contains(lines[i], token) {
				t.Errorf("problem %q does not contain %q", lines[i], token)
			}
		}
	}
}

type wantProblem struct {
	line   int
	tokens []string
}

func checkProblems(t *testing.T, err error, want []wantProblem) {
	t.Helper()
	lines := errorLines(t, err)
	if len(lines) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(lines), len(want), err)
	}
	for i, w := range want {
		prefix := fmt.Sprintf("%d: ", w.line)
		if !strings.HasPrefix(lines[i], prefix) {
			t.Errorf("problem %d = %q, want prefix %q", i, lines[i], prefix)
		}
		for _, token := range w.tokens {
			if !strings.Contains(lines[i], token) {
				t.Errorf("problem %q does not contain %q", lines[i], token)
			}
		}
	}
}

// TestParseReportsAllProblemsInOneRule checks that invalid after and malformed limits do not hide expect and at-least problems.
func TestParseReportsAllProblemsInOneRule(t *testing.T) {
	t.Parallel()
	const tmpl = "status-labels: []\nwithin:\n  - %s\nprevious: []\nissue-state: []\n"
	tests := []struct {
		name string
		rule string
		want []wantProblem
	}{
		{
			name: "invalid after with unknown expect and malformed multiple",
			rule: "{after: foo, expect: [bar, target-ci-started], limit: 3x, tell: [owner]}",
			want: []wantProblem{
				{3, []string{"键 “after”", "“foo”", "不认识"}},
				{3, []string{"键 “expect”", "“bar”", "不认识"}},
				{3, []string{"键 “expect”", "“target-ci-started”", "推导名", "不能用于 expect"}},
				{3, []string{"缺少键 “at-least”", "“3x”"}},
			},
		},
		{
			name: "missing after with unknown expect",
			rule: "{expect: [bar], limit: 30m, tell: [owner]}",
			want: []wantProblem{
				{3, []string{"缺少键 “after”"}},
				{3, []string{"键 “expect”", "“bar”", "不认识"}},
			},
		},
		{
			name: "malformed multiple without at-least",
			rule: "{after: returned, expect: [started], limit: 0x, tell: [owner]}",
			want: []wantProblem{
				{3, []string{"键 “limit”", "“0x”", "必须大于零"}},
				{3, []string{"缺少键 “at-least”", "“0x”"}},
			},
		},
		{
			name: "wrong-type after with unknown expect",
			rule: "{after: 123, expect: [bar], limit: 30m, tell: [owner]}",
			want: []wantProblem{
				{3, []string{"键 “after” 应为字符串", "“123”"}},
				{3, []string{"键 “expect”", "“bar”", "不认识"}},
			},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := fmt.Sprintf(tmpl, tc.rule)
			got, err := Parse([]byte(data))
			if err == nil {
				t.Fatal("Parse accepted invalid rule")
			}
			if got != nil {
				t.Fatalf("Parse returned Rules %#v with error, want nil", got)
			}
			checkProblems(t, err, tc.want)
		})
	}
}

// TestParseExpectDerivedNamesWithoutValidAfter checks that derived names that
// are never valid in expect are reported even when after is missing or invalid.
func TestParseExpectDerivedNamesWithoutValidAfter(t *testing.T) {
	t.Parallel()
	const tmpl = "status-labels: []\nwithin:\n  - %s\nprevious: []\nissue-state: []\n"
	names := []string{
		DependencyWaiting,
		ChildrenEnded,
		UnitDispatched,
		TargetCIStarted,
		TargetCIFailed,
	}
	afters := []struct {
		name  string
		field string
		want  []string
	}{
		{"missing after", "", []string{"缺少键 “after”"}},
		{"invalid after", "after: foo, ", []string{"键 “after”", "“foo”", "不认识"}},
		{"wrong-type after", "after: 123, ", []string{"键 “after” 应为字符串", "“123”"}},
	}
	for _, after := range afters {
		after := after
		for _, name := range names {
			name := name
			t.Run(after.name+" "+name, func(t *testing.T) {
				t.Parallel()
				rule := fmt.Sprintf("{%sexpect: [%s], limit: 30m, tell: [owner]}", after.field, name)
				got, err := Parse([]byte(fmt.Sprintf(tmpl, rule)))
				if err == nil {
					t.Fatal("Parse accepted invalid rule")
				}
				if got != nil {
					t.Fatalf("Parse returned Rules %#v with error, want nil", got)
				}
				checkProblems(t, err, []wantProblem{
					{3, after.want},
					{3, []string{"键 “expect”", "“" + name + "”", "推导名", "不能用于 expect"}},
				})
			})
		}
	}
}

// TestParseDuplicateComparisonIgnoresRejectedRules checks that rules with rejected comparison fields do not form duplicates.
func TestParseDuplicateComparisonIgnoresRejectedRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		data   string
		want   []wantProblem
		forbid []string
	}{
		{
			name: "misspelled after values are not duplicates",
			data: `status-labels: []
within:
  - {after: retruned, expect: [started], limit: 30m, tell: [assignee]}
  - {after: submited, expect: [started], limit: 30m, tell: [assignee]}
previous: []
issue-state: []
`,
			want: []wantProblem{
				{3, []string{"键 “after”", "“retruned”", "不认识"}},
				{4, []string{"键 “after”", "“submited”", "不认识"}},
			},
			forbid: []string{"规则重复"},
		},
		{
			name: "one typo and one real duplicate both reported",
			data: `status-labels: []
within:
  - {after: returned, expect: [started], limit: 30m, tell: [owner]}
  - {after: returned, expect: [started], limit: 1h, tell: [owner]}
  - {after: retruned, expect: [started], limit: 30m, tell: [owner]}
previous: []
issue-state: []
`,
			want: []wantProblem{
				{4, []string{"within 规则重复", "前一条在第 3 行"}},
				{5, []string{"键 “after”", "“retruned”", "不认识"}},
			},
		},
		{
			name: "fault in limit still participates in duplicate check",
			data: `status-labels: []
within:
  - {after: returned, expect: [started], limit: 30m, tell: [owner]}
  - {after: returned, expect: [started], limit: bad, tell: [owner]}
previous: []
issue-state: []
`,
			want: []wantProblem{
				{4, []string{"键 “limit”", "“bad”", "不是合法的 Go 时长"}},
				{4, []string{"within 规则重复", "前一条在第 3 行"}},
			},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.data))
			if err == nil {
				t.Fatal("Parse accepted invalid content")
			}
			if got != nil {
				t.Fatalf("Parse returned Rules %#v with error, want nil", got)
			}
			checkProblems(t, err, tc.want)
			for _, bad := range tc.forbid {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("error contains forbidden %q:\n%s", bad, err)
				}
			}
		})
	}
}

// TestParseUnusableStatusLabelsStates checks that unusable status-labels skip state membership while state faults are still reported.
func TestParseUnusableStatusLabelsStates(t *testing.T) {
	t.Parallel()
	const data = `status-labels: in-progress
within: []
previous: []
issue-state:
  - event: submitted
    kind: unit
    state: []
    by: assignee
  - event: returned
    kind: unit
    state: [none, none]
    by: assignee
  - event: approved
    kind: unit
    state: [1]
    by: assignee
  - event: started
    kind: unit
    state: [needs-acceptance, ""]
    by: assignee
`
	got, err := Parse([]byte(data))
	if err == nil {
		t.Fatal("Parse accepted invalid content")
	}
	if got != nil {
		t.Fatalf("Parse returned Rules %#v with error, want nil", got)
	}
	checkProblems(t, err, []wantProblem{
		{1, []string{"键 “status-labels”", "应为列表", "“in-progress”"}},
		{7, []string{"键 “state” 不能是空列表"}},
		{11, []string{"键 “state”", "“none” 重复", "前一次在第 11 行"}},
		{15, []string{"键 “state” 的列表项应为字符串", "“1”"}},
		{19, []string{"键 “state” 的取值不能是空字符串"}},
	})
	if strings.Contains(err.Error(), "不在 status-labels 里") {
		t.Fatalf("unusable status-labels produced membership problems:\n%s", err)
	}

	const aliasData = `within:
  - {after: returned, expect: [started], limit: 30m, tell: &l [owner]}
status-labels: *l
previous: []
issue-state:
  - event: approved
    state: [needs-acceptance]
    by: owner
`
	got, err = Parse([]byte(aliasData))
	if err == nil {
		t.Fatal("Parse accepted alias status-labels")
	}
	if got != nil {
		t.Fatalf("Parse returned Rules %#v with error, want nil", got)
	}
	checkProblems(t, err, []wantProblem{
		{2, []string{"锚点 &l"}},
		{3, []string{"别名 *l"}},
	})
	if strings.Contains(err.Error(), "不在 status-labels 里") {
		t.Fatalf("alias status-labels produced membership problems:\n%s", err)
	}
}
