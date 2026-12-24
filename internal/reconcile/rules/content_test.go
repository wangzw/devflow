package rules

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/ledger"
)

const baseContentFlow = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - {event: submitted, kind: unit, require: [reason], tell: [owner]}
`

const baseContentBlock = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - event: submitted
    kind: unit
    require: [reason]
    tell: [owner]
`

const baseContentBase = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - {event: submitted, kind: unit, require: [base], tell: [owner]}
`

func contentYAML(event, require string) string {
	return fmt.Sprintf(`status-labels: []
within: []
previous: []
issue-state: []
content:
  - event: %s
    require: [%s]
    tell: [owner]
`, event, require)
}

// TestContentParse checks the content rules accepted by Parse and their parsed fields.
func TestContentParse(t *testing.T) {
	t.Parallel()

	t.Run("content omitted leaves nil", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Content != nil {
			t.Fatalf("Content = %#v, want nil", got.Content)
		}
	})

	t.Run("content empty list is non-nil empty", func(t *testing.T) {
		t.Parallel()
		data := baseAllEmpty + "content: []\n"
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Content == nil {
			t.Fatal("Content = nil, want non-nil empty slice")
		}
		if len(got.Content) != 0 {
			t.Fatalf("len(Content) = %d, want 0", len(got.Content))
		}
	})

	t.Run("fields parse in order", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - event: created
    kind: unit
    require: [reason, causes, tokens]
    tell: [owner, assignee]
  - event: submitted
    require: [reason, base, handled-items]
    tell: [assignee]
  - event: landed
    require: [base]
    tell: [owner]
`
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Content{
			{
				Event:   ledger.EventCreated,
				Kind:    ledger.KindUnit,
				Require: []string{"reason", "causes", "tokens"},
				Tell:    []Role{RoleOwner, RoleAssignee},
			},
			{
				Event:   ledger.EventSubmitted,
				Require: []string{"reason", "base", "handled-items"},
				Tell:    []Role{RoleAssignee},
			},
			{
				Event:   ledger.EventLanded,
				Require: []string{"base"},
				Tell:    []Role{RoleOwner},
			},
		}
		if !reflect.DeepEqual(got.Content, want) {
			t.Fatalf("Content = %#v, want %#v", got.Content, want)
		}
	})

	t.Run("all events accept tokens", func(t *testing.T) {
		t.Parallel()
		events := []string{
			"created", "dispatched", "replanned", "started", "submitted", "returned",
			"approved", "boarded", "unboarded", "landed", "completed", "withdrawn", "reopened",
		}
		for _, event := range events {
			event := event
			t.Run(event, func(t *testing.T) {
				t.Parallel()
				got, err := Parse([]byte(contentYAML(event, "tokens")))
				if err != nil {
					t.Fatalf("Parse rejected tokens on %s: %v", event, err)
				}
				if len(got.Content) != 1 {
					t.Fatalf("len(Content) = %d, want 1", len(got.Content))
				}
				want := Content{
					Event:   ledger.Event(event),
					Require: []string{"tokens"},
					Tell:    []Role{RoleOwner},
				}
				if !reflect.DeepEqual(got.Content[0], want) {
					t.Fatalf("Content[0] = %#v, want %#v", got.Content[0], want)
				}
			})
		}
	})

	t.Run("fixed metrics on applicable events", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			metric string
			events []string
		}{
			{"plan-declared-items", []string{"dispatched", "replanned"}},
			{"plan-code-lines", []string{"dispatched", "replanned"}},
			{"plan-files", []string{"dispatched", "replanned"}},
			{"plan-review-lines", []string{"dispatched", "replanned"}},
			{"returned-items", []string{"returned"}},
			{"handled-items", []string{"submitted"}},
			{"base", []string{"submitted", "landed"}},
		}
		for _, tc := range cases {
			tc := tc
			for _, event := range tc.events {
				event := event
				t.Run(tc.metric+"/"+event, func(t *testing.T) {
					t.Parallel()
					got, err := Parse([]byte(contentYAML(event, tc.metric)))
					if err != nil {
						t.Fatalf("Parse rejected %s on %s: %v", tc.metric, event, err)
					}
					if len(got.Content) != 1 || !reflect.DeepEqual(got.Content[0].Require, []string{tc.metric}) {
						t.Fatalf("Content = %#v, want require [%s]", got.Content, tc.metric)
					}
				})
			}
		}
	})

	t.Run("kinds accepted when applicable", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			event string
			kinds []string
		}{
			{"created", []string{"task", "unit", "work-item"}},
			{"started", []string{"unit", "work-item"}},
			{"submitted", []string{"unit"}},
			{"landed", []string{"unit"}},
		}
		for _, tc := range cases {
			tc := tc
			for _, kind := range tc.kinds {
				kind := kind
				t.Run(tc.event+"/"+kind, func(t *testing.T) {
					t.Parallel()
					data := fmt.Sprintf(`status-labels: []
within: []
previous: []
issue-state: []
content:
  - {event: %s, kind: %s, require: [reason], tell: [owner]}
`, tc.event, kind)
					got, err := Parse([]byte(data))
					if err != nil {
						t.Fatalf("Parse rejected %s %s: %v", tc.event, kind, err)
					}
					if len(got.Content) != 1 || got.Content[0].Kind != ledger.Kind(kind) {
						t.Fatalf("Content = %#v, want kind %s", got.Content, kind)
					}
				})
			}
		}
	})
}

// TestContentInvalid checks that each content field restriction is rejected with one problem on the right line.
func TestContentInvalid(t *testing.T) {
	t.Parallel()
	var cases []invalidCase
	add := func(tc invalidCase) { cases = append(cases, tc) }

	// Content key and rule shape.
	add(invalidCase{
		name:           "content not a list",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\ncontent: {}\n",
		wantLineMarker: "content: {}",
		want:           []string{"key 'content' must be a list", "mapping"},
	})
	add(invalidCase{
		name:           "content null",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\ncontent:\n",
		wantLineMarker: "content:",
		want:           []string{"key 'content' must be a list", "null value"},
	})
	add(invalidCase{
		name:           "content scalar item",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\ncontent: [a]\n",
		wantLineMarker: "content: [a]",
		want:           []string{"list items of key 'content' must be mappings", "'a'"},
	})
	add(invalidCase{
		name:           "content rule unknown key",
		base:           baseContentFlow,
		old:            "tell: [owner]}",
		new:            "tell: [owner], bogus: 1}",
		wantLineMarker: "bogus: 1",
		want:           []string{"unknown key 'bogus'", "event, kind, require, tell"},
	})
	for _, tc := range []struct {
		name string
		old  string
		key  string
	}{
		{"content missing event", "event: submitted, ", "event"},
		{"content missing require", "require: [reason], ", "require"},
		{"content missing tell", ", tell: [owner]", "tell"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseContentFlow,
			old:            tc.old,
			new:            "",
			wantLineMarker: "  - {",
			want:           []string{"missing key '" + tc.key + "'"},
		})
	}

	// Event.
	add(invalidCase{
		name:           "content event unknown",
		base:           baseContentFlow,
		old:            "event: submitted",
		new:            "event: foo",
		wantLineMarker: "event: foo",
		want:           []string{"key 'event'", "'foo' is unknown", "it must be an event name"},
	})
	for _, name := range derivedNames() {
		add(invalidCase{
			name:           "content event derived " + name,
			base:           baseContentFlow,
			old:            "event: submitted",
			new:            "event: " + name,
			wantLineMarker: "event: " + name,
			want:           []string{"key 'event'", "'" + name + "'", "is a derived name", "must be an event"},
		})
	}
	add(invalidCase{
		name:           "content event wrong type",
		base:           baseContentFlow,
		old:            "event: submitted",
		new:            "event: 123",
		wantLineMarker: "event: 123",
		want:           []string{"key 'event' must be a string", "'123'"},
	})

	// Kind.
	add(invalidCase{
		name:           "content kind unknown",
		base:           baseContentBlock,
		old:            "kind: unit",
		new:            "kind: module",
		wantLineMarker: "kind: module",
		want:           []string{"key 'kind'", "'module' is unknown", "must be task, unit or work-item"},
	})
	add(invalidCase{
		name:           "content kind wrong type",
		base:           baseContentBlock,
		old:            "kind: unit",
		new:            "kind: 1",
		wantLineMarker: "kind: 1",
		want:           []string{"key 'kind' must be a string", "'1'"},
	})
	for _, kind := range []string{"task", "work-item"} {
		kind := kind
		add(invalidCase{
			name:           "content kind not applicable to submitted " + kind,
			base:           baseContentBlock,
			old:            "kind: unit",
			new:            "kind: " + kind,
			wantLineMarker: "kind: " + kind,
			want:           []string{"key 'kind'", "'" + kind + "'", "cannot be used with event 'submitted'", "it only applies to unit"},
		})
	}
	add(invalidCase{
		name:           "content kind not applicable to started task",
		base:           baseContentBlock,
		old:            "event: submitted\n    kind: unit",
		new:            "event: started\n    kind: task",
		wantLineMarker: "kind: task",
		want:           []string{"key 'kind'", "'task'", "cannot be used with event 'started'", "it only applies to unit, work-item"},
	})

	// Require list.
	add(invalidCase{
		name:           "content require not a list",
		base:           baseContentBlock,
		old:            "require: [reason]",
		new:            "require: reason",
		wantLineMarker: "require: reason",
		want:           []string{"key 'require' must be a list", "'reason'"},
	})
	add(invalidCase{
		name:           "content require empty list",
		base:           baseContentBlock,
		old:            "require: [reason]",
		new:            "require: []",
		wantLineMarker: "require: []",
		want:           []string{"key 'require' cannot be an empty list"},
	})
	add(invalidCase{
		name:           "content require duplicate",
		base:           baseContentBlock,
		old:            "require: [reason]",
		new:            "require: [reason, reason]",
		wantLineMarker: "require: [reason, reason]",
		want:           []string{"key 'require' list", "'reason' is duplicated", "the previous one is on line 8"},
	})
	add(invalidCase{
		name:           "content require item not a string",
		base:           baseContentBlock,
		old:            "require: [reason]",
		new:            "require: [true]",
		wantLineMarker: "require: [true]",
		want:           []string{"list items of key 'require' must be strings", "'true'"},
	})
	for _, value := range []string{"foo", "dispatched", DependencyWaiting} {
		value := value
		add(invalidCase{
			name:           "content require unknown " + value,
			base:           baseContentFlow,
			old:            "require: [reason]",
			new:            "require: [" + value + "]",
			wantLineMarker: "require: [" + value + "]",
			want:           []string{"key 'require'", "'" + value + "'", "is unknown", "it must be reason, causes, base", "plan-review-lines"},
		})
	}
	for _, name := range []string{"target-ci", "plan-work-items", "plan-longest-chain", "plan-first-batch"} {
		name := name
		add(invalidCase{
			name:           "content require service metric " + name,
			base:           baseContentFlow,
			old:            "require: [reason]",
			new:            "require: [" + name + "]",
			wantLineMarker: "require: [" + name + "]",
			want:           []string{"key 'require'", "'" + name + "'", "written by the service", "cannot be written"},
		})
	}

	// Base and fixed metric applicability.
	for _, event := range []string{"approved", "returned", "created"} {
		event := event
		add(invalidCase{
			name:           "content require base wrong event " + event,
			base:           baseContentBase,
			old:            "event: submitted",
			new:            "event: " + event,
			wantLineMarker: "require: [base]",
			want:           []string{"key 'require'", "'base'", "can only be written in a rule whose event is submitted or landed", "current event is '" + event + "'"},
		})
	}
	for _, tc := range []struct {
		metric, baseEvent, wrongEvent string
	}{
		{"plan-declared-items", "dispatched", "submitted"},
		{"plan-code-lines", "replanned", "returned"},
		{"plan-files", "dispatched", "landed"},
		{"plan-review-lines", "dispatched", "landed"},
		{"returned-items", "returned", "submitted"},
		{"handled-items", "submitted", "returned"},
	} {
		tc := tc
		add(invalidCase{
			name:           "content require " + tc.metric + " wrong event",
			base:           contentYAML(tc.baseEvent, tc.metric),
			old:            "event: " + tc.baseEvent,
			new:            "event: " + tc.wrongEvent,
			wantLineMarker: "require: [" + tc.metric + "]",
			want:           []string{"key 'require'", "'" + tc.metric + "'", "only applies to", "current event is '" + tc.wrongEvent + "'"},
		})
	}

	// Tell.
	for _, tc := range []struct {
		name string
		old  string
		new  string
		want []string
	}{
		{"content tell empty", "tell: [owner]", "tell: []", []string{"key 'tell' cannot be an empty list"}},
		{"content tell duplicate", "tell: [owner]", "tell: [owner, owner]", []string{"key 'tell' list", "'owner' is duplicated", "the previous one is on line 6"}},
		{"content tell unknown", "tell: [owner]", "tell: [bot]", []string{"key 'tell'", "'bot' is unknown", "must be owner or assignee"}},
		{"content tell item not a string", "tell: [owner]", "tell: [true]", []string{"list items of key 'tell' must be strings", "'true'"}},
		{"content tell not a list", "tell: [owner]", "tell: owner", []string{"key 'tell' must be a list", "'owner'"}},
	} {
		tc := tc
		add(invalidCase{
			name:           tc.name,
			base:           baseContentFlow,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           tc.want,
		})
	}

	runInvalidCases(t, cases)
}

// TestContentDuplicates checks duplicate content rules by event and written kind.
func TestContentDuplicates(t *testing.T) {
	t.Parallel()
	const head = `status-labels: []
within: []
previous: []
issue-state: []
content:
`

	t.Run("same event and kind with different require and tell", func(t *testing.T) {
		t.Parallel()
		data := head + `  - event: submitted
    kind: unit
    require: [reason]
    tell: [owner]
  - event: submitted
    kind: unit
    require: [base]
    tell: [assignee]
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted duplicate content rules")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{10, []string{"duplicate content rule", "the previous one is on line 6"}},
		})
	})

	t.Run("both omit kind", func(t *testing.T) {
		t.Parallel()
		data := head + `  - event: submitted
    require: [reason]
    tell: [owner]
  - event: submitted
    require: [causes]
    tell: [assignee]
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted duplicate content rules")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{9, []string{"duplicate content rule", "the previous one is on line 6"}},
		})
	})

	t.Run("three matching rules name the first", func(t *testing.T) {
		t.Parallel()
		data := head + `  - event: started
    require: [reason]
    tell: [owner]
  - event: started
    require: [causes]
    tell: [owner]
  - event: started
    require: [tokens]
    tell: [owner]
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted duplicate content rules")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{9, []string{"duplicate content rule", "the previous one is on line 6"}},
			{12, []string{"duplicate content rule", "the previous one is on line 6"}},
		})
	})

	notDuplicate := []struct {
		name string
		data string
	}{
		{
			name: "different kinds",
			data: head + `  - event: created
    kind: task
    require: [reason]
    tell: [owner]
  - event: created
    kind: unit
    require: [reason]
    tell: [owner]
`,
		},
		{
			name: "one kind omitted and one written",
			data: head + `  - event: submitted
    require: [reason]
    tell: [owner]
  - event: submitted
    kind: unit
    require: [reason]
    tell: [owner]
`,
		},
		{
			name: "different events",
			data: head + `  - event: submitted
    require: [reason]
    tell: [owner]
  - event: returned
    require: [reason]
    tell: [owner]
`,
		},
	}
	for _, tc := range notDuplicate {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.data))
			if err != nil {
				t.Fatalf("Parse rejected non-duplicate rules: %v", err)
			}
			if len(got.Content) != 2 {
				t.Fatalf("len(Content) = %d, want 2", len(got.Content))
			}
		})
	}

	t.Run("rejected kind does not form duplicate", func(t *testing.T) {
		t.Parallel()
		data := head + `  - event: started
    kind: unti
    require: [reason]
    tell: [owner]
  - event: started
    kind: unit
    require: [reason]
    tell: [owner]
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted unknown kind")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{7, []string{"key 'kind'", "'unti' is unknown"}},
		})
		if strings.Contains(err.Error(), "duplicate content rule") {
			t.Fatalf("rejected kind produced a duplicate problem:\n%s", err)
		}
	})

	t.Run("rejected event does not form duplicate", func(t *testing.T) {
		t.Parallel()
		data := head + `  - event: foo
    require: [reason]
    tell: [owner]
  - event: foo
    require: [reason]
    tell: [owner]
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted unknown event")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{6, []string{"key 'event'", "'foo' is unknown"}},
			{9, []string{"key 'event'", "'foo' is unknown"}},
		})
		if strings.Contains(err.Error(), "duplicate content rule") {
			t.Fatalf("rejected event produced a duplicate problem:\n%s", err)
		}
	})
}

// TestContentMultipleProblems checks that content problems in one file are all listed in line order.
func TestContentMultipleProblems(t *testing.T) {
	t.Parallel()
	const data = `status-labels: []
within: []
previous: []
issue-state: []
content:
  - event: created
    kind: unit
    require: [reason]
    tell: [owner]
    bogus: 1
  - event: submitted
    tell: [owner]
  - event: returned
    require: [foo]
    tell: [owner]
  - event: approved
    require: [reason]
    tell: [owner]
  - event: approved
    require: [causes]
    tell: [owner]
`
	got, err := Parse([]byte(data))
	if err == nil {
		t.Fatal("Parse accepted invalid content rules")
	}
	if got != nil {
		t.Fatalf("Parse returned Rules %#v with error, want nil", got)
	}
	firstApproved := markerLine(t, data, "- event: approved", 1)
	checkProblems(t, err, []wantProblem{
		{markerLine(t, data, "bogus: 1", 0), []string{"unknown key 'bogus'", "event, kind, require, tell"}},
		{markerLine(t, data, "- event: submitted", 0), []string{"missing key 'require'"}},
		{markerLine(t, data, "require: [foo]", 0), []string{"key 'require'", "'foo' is unknown"}},
		{markerLine(t, data, "- event: approved", 2), []string{"duplicate content rule", fmt.Sprintf("the previous one is on line %d", firstApproved)}},
	})
}
