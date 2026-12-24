package rules

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const baseAdvisoriesFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}
  - {check: task-closeout, min-waiters: 2, min-age: 1h}
  - {check: dependency-chain, max-units: 3}
  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}
`

const baseAdvisoriesBlock = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - check: parallelism
    min-ready: 4
    max-active: 1
    min-age: 1h
  - check: shared-prerequisite
    min-waiters: 3
    min-age: 30m
  - check: task-closeout
    min-waiters: 2
    min-age: 1h
  - check: dependency-chain
    max-units: 3
  - check: size-drift
    ratio: 2
    min-code-lines: 500
    min-review-lines: 1000
    min-files: 10
`

const baseAdvisoriesParallelismFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
`

const baseAdvisoriesSharedFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}
`

const baseAdvisoriesTaskFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: task-closeout, min-waiters: 2, min-age: 1h}
`

const baseAdvisoriesDependencyChainFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: dependency-chain, max-units: 3}
`

const baseAdvisoriesDependencyChainBlock = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - check: dependency-chain
    max-units: 3
`

const baseAdvisoriesSizeDriftFlow = `status-labels: []
within: []
previous: []
issue-state: []
advisories:
  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}
`

// TestAdvisoriesParse checks the advisories sections accepted by Parse and their parsed fields.
func TestAdvisoriesParse(t *testing.T) {
	t.Parallel()

	t.Run("missing advisories leaves nil", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Advisories != nil {
			t.Fatalf("Advisories = %#v, want nil", got.Advisories)
		}
	})

	t.Run("empty advisories list is non-nil empty", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty + "advisories: []\n"))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Advisories == nil {
			t.Fatal("Advisories = nil, want non-nil empty slice")
		}
		if len(got.Advisories) != 0 {
			t.Fatalf("len(Advisories) = %d, want 0", len(got.Advisories))
		}
	})

	wantAll := []Advisory{
		{Check: AdvisoryParallelism, MinReady: 4, MaxActive: 1, MinAge: time.Hour},
		{Check: AdvisorySharedPrerequisite, MinWaiters: 3, MinAge: 30 * time.Minute},
		{Check: AdvisoryTaskCloseout, MinWaiters: 2, MinAge: time.Hour},
		{Check: AdvisoryDependencyChain, MaxUnits: 3},
		{Check: AdvisorySizeDrift, Ratio: 2, MinCodeLines: 500, MinReviewLines: 1000, MinFiles: 10},
	}

	t.Run("all five checks flow", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAdvisoriesFlow))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if !reflect.DeepEqual(got.Advisories, wantAll) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, wantAll)
		}
	})

	t.Run("all five checks block", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAdvisoriesBlock))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if !reflect.DeepEqual(got.Advisories, wantAll) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, wantAll)
		}
	})

	t.Run("existing three checks without size-drift", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}
  - {check: task-closeout, min-waiters: 2, min-age: 1h}
`
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if !reflect.DeepEqual(got.Advisories, wantAll[:3]) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, wantAll[:3])
		}
	})

	t.Run("size-drift decimal ratio", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + "advisories:\n  - {check: size-drift, ratio: 1.5, min-code-lines: 1, min-review-lines: 2, min-files: 3}\n"
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Advisory{{Check: AdvisorySizeDrift, Ratio: 1.5, MinCodeLines: 1, MinReviewLines: 2, MinFiles: 3}}
		if !reflect.DeepEqual(got.Advisories, want) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
		}
	})

	t.Run("partial checks in file order", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `advisories:
  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}
  - {check: task-closeout, min-waiters: 1, min-age: 5m}
  - {check: parallelism, min-ready: 1, max-active: 0, min-age: 1m}
`
		want := []Advisory{
			{Check: AdvisorySizeDrift, Ratio: 2, MinCodeLines: 500, MinReviewLines: 1000, MinFiles: 10},
			{Check: AdvisoryTaskCloseout, MinWaiters: 1, MinAge: 5 * time.Minute},
			{Check: AdvisoryParallelism, MinReady: 1, MaxActive: 0, MinAge: time.Minute},
		}
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if !reflect.DeepEqual(got.Advisories, want) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
		}
	})

	t.Run("parallelism max-active zero is accepted", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + "advisories:\n  - {check: parallelism, min-ready: 2, max-active: 0, min-age: 2h}\n"
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Advisory{{Check: AdvisoryParallelism, MinReady: 2, MaxActive: 0, MinAge: 2 * time.Hour}}
		if !reflect.DeepEqual(got.Advisories, want) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
		}
	})

	t.Run("dependency-chain flow", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAdvisoriesDependencyChainFlow))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Advisory{{Check: AdvisoryDependencyChain, MaxUnits: 3}}
		if !reflect.DeepEqual(got.Advisories, want) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
		}
	})

	t.Run("dependency-chain block", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAdvisoriesDependencyChainBlock))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Advisory{{Check: AdvisoryDependencyChain, MaxUnits: 3}}
		if !reflect.DeepEqual(got.Advisories, want) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
		}
	})

	for _, tc := range []struct {
		value string
		want  int
	}{
		{"1", 1},
		{"7", 7},
		{"42", 42},
	} {
		t.Run("dependency-chain max-units "+tc.value, func(t *testing.T) {
			t.Parallel()
			data := strings.Replace(baseAdvisoriesDependencyChainFlow, "max-units: 3", "max-units: "+tc.value, 1)
			got, err := Parse([]byte(data))
			if err != nil {
				t.Fatalf("Parse returned error: %v", err)
			}
			want := []Advisory{{Check: AdvisoryDependencyChain, MaxUnits: tc.want}}
			if !reflect.DeepEqual(got.Advisories, want) {
				t.Fatalf("Advisories = %#v, want %#v", got.Advisories, want)
			}
		})
	}

	t.Run("all five checks in file order", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAdvisoriesFlow))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if !reflect.DeepEqual(got.Advisories, wantAll) {
			t.Fatalf("Advisories = %#v, want %#v", got.Advisories, wantAll)
		}
	})
}

// TestAdvisoriesInvalid checks that each malformed advisories section or rule is rejected with one problem on the right line.
func TestAdvisoriesInvalid(t *testing.T) {
	t.Parallel()
	var cases []invalidCase
	add := func(tc invalidCase) { cases = append(cases, tc) }

	for _, tc := range []struct {
		name  string
		value string
		want  []string
	}{
		{"mapping", "{}", []string{"key 'advisories' must be a list", "mapping"}},
		{"scalar", "parallelism", []string{"key 'advisories' must be a list", "'parallelism'"}},
		{"null", "null", []string{"key 'advisories' must be a list", "null"}},
	} {
		add(invalidCase{
			name:           "advisories not a list " + tc.name,
			base:           baseAllEmpty,
			old:            "issue-state: []\n",
			new:            "issue-state: []\nadvisories: " + tc.value + "\n",
			wantLineMarker: "advisories: " + tc.value,
			want:           tc.want,
		})
	}
	add(invalidCase{
		name:           "advisories scalar item",
		base:           baseAdvisoriesParallelismFlow,
		old:            "  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n",
		new:            "  - parallelism\n",
		wantLineMarker: "  - parallelism",
		want:           []string{"list items of key 'advisories' must be mappings", "'parallelism'"},
	})
	add(invalidCase{
		name:           "advisories null item",
		base:           baseAdvisoriesParallelismFlow,
		old:            "  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n",
		new:            "  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n  - null\n",
		wantLineMarker: "  - null",
		want:           []string{"list items of key 'advisories' must be mappings", "null"},
	})

	// check field.
	add(invalidCase{
		name:           "advisories missing check",
		base:           baseAdvisoriesParallelismFlow,
		old:            "check: parallelism, ",
		new:            "",
		wantLineMarker: "  - {min-ready: 4, max-active: 1, min-age: 1h}",
		want:           []string{"missing key 'check'"},
	})
	add(invalidCase{
		name:           "advisories unknown check",
		base:           baseAdvisoriesParallelismFlow,
		old:            "check: parallelism",
		new:            "check: parallel",
		wantLineMarker: "check: parallel",
		want:           []string{"key 'check' value 'parallel' is unknown", "parallelism, shared-prerequisite, task-closeout, dependency-chain or size-drift"},
	})
	add(invalidCase{
		name:           "advisories empty check",
		base:           baseAdvisoriesParallelismFlow,
		old:            "check: parallelism",
		new:            `check: ""`,
		wantLineMarker: `check: ""`,
		want:           []string{"key 'check' value '' is unknown"},
	})
	add(invalidCase{
		name:           "advisories check wrong type",
		base:           baseAdvisoriesParallelismFlow,
		old:            "check: parallelism",
		new:            "check: 123",
		wantLineMarker: "check: 123",
		want:           []string{"key 'check' must be a string", "'123'"},
	})
	add(invalidCase{
		name:           "advisories check null",
		base:           baseAdvisoriesParallelismFlow,
		old:            "check: parallelism",
		new:            "check: null",
		wantLineMarker: "check: null",
		want:           []string{"key 'check' must be a string", "null"},
	})

	// Missing per-check fields.
	for _, tc := range []struct {
		name string
		base string
		old  string
		new  string
		key  string
		mark string
	}{
		{"parallelism missing min-ready", baseAdvisoriesParallelismFlow, "min-ready: 4, ", "", "min-ready", "  - {check: parallelism"},
		{"parallelism missing max-active", baseAdvisoriesParallelismFlow, "max-active: 1, ", "", "max-active", "  - {check: parallelism"},
		{"parallelism missing min-age", baseAdvisoriesParallelismFlow, ", min-age: 1h}", "}", "min-age", "  - {check: parallelism"},
		{"shared-prerequisite missing min-waiters", baseAdvisoriesSharedFlow, "min-waiters: 3, ", "", "min-waiters", "  - {check: shared-prerequisite"},
		{"shared-prerequisite missing min-age", baseAdvisoriesSharedFlow, ", min-age: 30m}", "}", "min-age", "  - {check: shared-prerequisite"},
		{"task-closeout missing min-waiters", baseAdvisoriesTaskFlow, "min-waiters: 2, ", "", "min-waiters", "  - {check: task-closeout"},
		{"task-closeout missing min-age", baseAdvisoriesTaskFlow, ", min-age: 1h}", "}", "min-age", "  - {check: task-closeout"},
		{"dependency-chain missing max-units", baseAdvisoriesDependencyChainFlow, "check: dependency-chain, max-units: 3", "check: dependency-chain", "max-units", "  - {check: dependency-chain}"},
		{"size-drift missing check", baseAdvisoriesSizeDriftFlow, "check: size-drift, ", "", "check", "  - {ratio: 2"},
		{"size-drift missing ratio", baseAdvisoriesSizeDriftFlow, "ratio: 2, ", "", "ratio", "  - {check: size-drift"},
		{"size-drift missing min-code-lines", baseAdvisoriesSizeDriftFlow, "min-code-lines: 500, ", "", "min-code-lines", "  - {check: size-drift"},
		{"size-drift missing min-review-lines", baseAdvisoriesSizeDriftFlow, "min-review-lines: 1000, ", "", "min-review-lines", "  - {check: size-drift"},
		{"size-drift missing min-files", baseAdvisoriesSizeDriftFlow, ", min-files: 10}", "}", "min-files", "  - {check: size-drift"},
	} {
		add(invalidCase{
			name:           "advisories " + tc.name,
			base:           tc.base,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.mark,
			want:           []string{"missing key '" + tc.key + "'"},
		})
	}

	// Unknown keys per check.
	add(invalidCase{
		name:           "parallelism unknown key min-waiters",
		base:           baseAdvisoriesParallelismFlow,
		old:            "min-age: 1h}",
		new:            "min-age: 1h, min-waiters: 3}",
		wantLineMarker: "min-waiters: 3",
		want:           []string{"unknown key 'min-waiters'", "check, min-ready, max-active, min-age"},
	})
	add(invalidCase{
		name:           "shared-prerequisite unknown key min-ready",
		base:           baseAdvisoriesSharedFlow,
		old:            "min-age: 30m}",
		new:            "min-age: 30m, min-ready: 4}",
		wantLineMarker: "min-ready: 4",
		want:           []string{"unknown key 'min-ready'", "check, min-waiters, min-age"},
	})
	add(invalidCase{
		name:           "task-closeout unknown key max-active",
		base:           baseAdvisoriesTaskFlow,
		old:            "min-age: 1h}",
		new:            "min-age: 1h, max-active: 1}",
		wantLineMarker: "max-active: 1",
		want:           []string{"unknown key 'max-active'", "check, min-waiters, min-age"},
	})
	add(invalidCase{
		name:           "advisories unknown key tell",
		base:           baseAdvisoriesParallelismFlow,
		old:            "min-age: 1h}",
		new:            "min-age: 1h, tell: [owner]}",
		wantLineMarker: "tell: [owner]",
		want:           []string{"unknown key 'tell'", "check, min-ready, max-active, min-age"},
	})
	for _, tc := range []struct {
		name   string
		old    string
		new    string
		marker string
		key    string
	}{
		{"dependency-chain unknown key min-age", "max-units: 3}", "max-units: 3, min-age: 1h}", "min-age: 1h", "min-age"},
		{"dependency-chain unknown key tell", "max-units: 3}", "max-units: 3, tell: [owner]}", "tell: [owner]", "tell"},
		{"dependency-chain unknown key min-waiters", "max-units: 3}", "max-units: 3, min-waiters: 2}", "min-waiters: 2", "min-waiters"},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseAdvisoriesDependencyChainFlow,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.marker,
			want:           []string{"unknown key '" + tc.key + "'", "only check, max-units are allowed"},
		})
	}
	add(invalidCase{
		name:           "task-closeout unknown key max-units",
		base:           baseAdvisoriesTaskFlow,
		old:            "min-age: 1h}",
		new:            "min-age: 1h, max-units: 3}",
		wantLineMarker: "max-units: 3",
		want:           []string{"unknown key 'max-units'", "check, min-waiters, min-age"},
	})
	for _, tc := range []struct {
		name string
		old  string
		new  string
		key  string
	}{
		{"tell", "min-files: 10}", "min-files: 10, tell: [owner]}", "tell"},
		{"min-age", "min-files: 10}", "min-files: 10, min-age: 1h}", "min-age"},
		{"min-ready", "min-files: 10}", "min-files: 10, min-ready: 4}", "min-ready"},
	} {
		add(invalidCase{
			name:           "size-drift unknown key " + tc.name,
			base:           baseAdvisoriesSizeDriftFlow,
			old:            tc.old,
			new:            tc.new,
			wantLineMarker: tc.key + ":",
			want:           []string{"unknown key '" + tc.key + "'", "check, ratio, min-code-lines, min-review-lines, min-files"},
		})
	}

	// Numeric fields.
	for _, field := range []struct {
		name      string
		base      string
		old       string
		adjective string
	}{
		{"min-ready", baseAdvisoriesParallelismFlow, "min-ready: 4", "positive"},
		{"max-active", baseAdvisoriesParallelismFlow, "max-active: 1", "non-negative"},
		{"min-waiters", baseAdvisoriesSharedFlow, "min-waiters: 3", "positive"},
		{"max-units", baseAdvisoriesDependencyChainFlow, "max-units: 3", "positive"},
	} {
		field := field
		for _, tc := range []struct {
			name string
			new  string
			want []string
		}{
			{"float", field.old[:strings.Index(field.old, ":")] + ": 3.0", []string{"key '" + field.name + "' must be a " + field.adjective + " integer", "'3.0'"}},
			{"string", field.old[:strings.Index(field.old, ":")] + ": 3k", []string{"key '" + field.name + "' must be a " + field.adjective + " integer", "'3k'"}},
			{"quoted", field.old[:strings.Index(field.old, ":")] + `: "3"`, []string{"key '" + field.name + "' must be a " + field.adjective + " integer", "'3'"}},
			{"bool", field.old[:strings.Index(field.old, ":")] + ": true", []string{"key '" + field.name + "' must be a " + field.adjective + " integer", "'true'"}},
			{"null", field.old[:strings.Index(field.old, ":")] + ": null", []string{"key '" + field.name + "' must be a " + field.adjective + " integer", "null"}},
			{"zero", field.old[:strings.Index(field.old, ":")] + ": 0", []string{"key '" + field.name + "' value '0' must be greater than zero"}},
			{"negative", field.old[:strings.Index(field.old, ":")] + ": -1", []string{"key '" + field.name + "' value '-1' must be a " + field.adjective + " decimal integer"}},
			{"overflow", field.old[:strings.Index(field.old, ":")] + ": 9223372036854775808", []string{"key '" + field.name + "' value '9223372036854775808' is out of range", field.adjective + " decimal integer"}},
		} {
			if tc.name == "zero" && field.name == "max-active" {
				continue
			}
			add(invalidCase{
				name:           field.name + " " + tc.name,
				base:           field.base,
				old:            field.old,
				new:            tc.new,
				wantLineMarker: tc.new,
				want:           tc.want,
			})
		}
	}

	// min-age field.
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"not string", "min-age: 60", []string{"key 'min-age' must be a string", "Go duration", "1h", "'60'"}},
		{"null", "min-age: null", []string{"key 'min-age' must be a string", "null"}},
		{"empty", `min-age: ""`, []string{"key 'min-age' value '' is not a valid Go duration"}},
		{"malformed", "min-age: soon", []string{"key 'min-age' value 'soon' is not a valid Go duration", "for example 1h"}},
		{"quoted digits", `min-age: "30"`, []string{"key 'min-age' value '30' is not a valid Go duration"}},
		{"zero", "min-age: 0s", []string{"key 'min-age' value '0s' must be greater than zero"}},
		{"negative", "min-age: -1h", []string{"key 'min-age' value '-1h' must be greater than zero"}},
		{"multiple", "min-age: 3x", []string{"key 'min-age' value '3x' cannot be a multiple", "positive Go duration"}},
		{"decimal multiple", "min-age: 1.5x", []string{"key 'min-age' value '1.5x' cannot be a multiple"}},
	} {
		tc := tc
		add(invalidCase{
			name:           "min-age " + tc.name,
			base:           baseAdvisoriesSharedFlow,
			old:            "min-age: 30m",
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           tc.want,
		})
	}

	// size-drift ratio field.
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"one", "ratio: 1", []string{"key 'ratio' value '1' must be greater than 1"}},
		{"zero", "ratio: 0", []string{"key 'ratio' value '0' must be greater than 1"}},
		{"negative", "ratio: -1", []string{"key 'ratio' value '-1' must be greater than 1"}},
		{"NaN", "ratio: .nan", []string{"key 'ratio' value '.nan' must be a finite number greater than 1"}},
		{"positive infinity", "ratio: .inf", []string{"key 'ratio' value '.inf' must be a finite number greater than 1"}},
		{"negative infinity", "ratio: -.inf", []string{"key 'ratio' value '-.inf' must be a finite number greater than 1"}},
		{"quoted string", `ratio: "2"`, []string{"key 'ratio' must be a number greater than 1", "'2'"}},
		{"string", "ratio: two", []string{"key 'ratio' must be a number greater than 1", "'two'"}},
		{"bool", "ratio: true", []string{"key 'ratio' must be a number greater than 1", "'true'"}},
		{"null", "ratio: null", []string{"key 'ratio' must be a number greater than 1", "null"}},
	} {
		add(invalidCase{
			name:           "ratio " + tc.name,
			base:           baseAdvisoriesSizeDriftFlow,
			old:            "ratio: 2",
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           tc.want,
		})
	}

	// size-drift floor fields.
	for _, field := range []struct {
		name string
		old  string
	}{
		{"min-code-lines", "min-code-lines: 500"},
		{"min-review-lines", "min-review-lines: 1000"},
		{"min-files", "min-files: 10"},
	} {
		field := field
		key := field.old[:strings.Index(field.old, ":")]
		for _, tc := range []struct {
			name string
			new  string
			want []string
		}{
			{"zero", key + ": 0", []string{"key '" + field.name + "' value '0' must be greater than zero"}},
			{"negative", key + ": -1", []string{"key '" + field.name + "' value '-1' must be a positive decimal integer"}},
			{"decimal", key + ": 1.5", []string{"key '" + field.name + "' must be a positive integer", "'1.5'"}},
			{"string", key + ": 3k", []string{"key '" + field.name + "' must be a positive integer", "'3k'"}},
			{"quoted", key + `: "3"`, []string{"key '" + field.name + "' must be a positive integer", "'3'"}},
			{"bool", key + ": true", []string{"key '" + field.name + "' must be a positive integer", "'true'"}},
			{"null", key + ": null", []string{"key '" + field.name + "' must be a positive integer", "null"}},
		} {
			add(invalidCase{
				name:           field.name + " " + tc.name,
				base:           baseAdvisoriesSizeDriftFlow,
				old:            field.old,
				new:            tc.new,
				wantLineMarker: tc.new,
				want:           tc.want,
			})
		}
	}

	// Duplicate checks.
	add(invalidCase{
		name:           "duplicate advisories check",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nadvisories:\n  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n  - {check: parallelism, min-ready: 5, max-active: 1, min-age: 1h}\n",
		wantLineMarker: "  - {check: parallelism, min-ready: 5, max-active: 1, min-age: 1h}",
		want:           []string{"duplicate advisories rule: both rules have the same check name", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "duplicate dependency-chain check",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nadvisories:\n  - {check: dependency-chain, max-units: 3}\n  - {check: dependency-chain, max-units: 5}\n",
		wantLineMarker: "  - {check: dependency-chain, max-units: 5}",
		want:           []string{"duplicate advisories rule: both rules have the same check name", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "duplicate size-drift check",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nadvisories:\n  - {check: size-drift, ratio: 2, min-code-lines: 500, min-review-lines: 1000, min-files: 10}\n  - {check: size-drift, ratio: 3, min-code-lines: 500, min-review-lines: 1000, min-files: 10}\n",
		wantLineMarker: "  - {check: size-drift, ratio: 3, min-code-lines: 500, min-review-lines: 1000, min-files: 10}",
		want:           []string{"duplicate advisories rule: both rules have the same check name", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "advisories misspelled check is not duplicate",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nadvisories:\n  - {check: parallel, min-ready: 4, max-active: 1, min-age: 1h}\n  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n",
		wantLineMarker: "check: parallel",
		want:           []string{"key 'check' value 'parallel' is unknown"},
	})
	add(invalidCase{
		name:           "advisories different checks are not duplicate",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nadvisories:\n  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}\n  - {check: parallel, min-ready: 5, max-active: 1, min-age: 1h}\n  - {check: shared-prerequisite, min-waiters: 3, min-age: 30m}\n",
		wantLineMarker: "check: parallel,",
		want:           []string{"key 'check' value 'parallel' is unknown"},
	})
	add(invalidCase{
		name:           "advisories duplicate key in one rule",
		base:           baseAdvisoriesParallelismFlow,
		old:            "min-age: 1h}",
		new:            "min-age: 1h, min-age: 2h}",
		wantLineMarker: "min-age: 2h",
		want:           []string{"key 'min-age' is duplicated", "the previous one is on line 6"},
	})

	runInvalidCases(t, cases)
}

// TestAdvisoriesMultipleProblems checks that every problem is reported and sorted by line.
func TestAdvisoriesMultipleProblems(t *testing.T) {
	t.Parallel()

	t.Run("unknown check, invalid counts and missing field", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `advisories:
  - {check: bogus, min-ready: 0}
  - {check: parallelism, min-ready: 0, max-active: -1}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted invalid advisories")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{6, []string{"key 'check' value 'bogus' is unknown"}},
			{6, []string{"key 'min-ready' value '0' must be greater than zero"}},
			{7, []string{"missing key 'min-age'"}},
			{7, []string{"key 'min-ready' value '0' must be greater than zero"}},
			{7, []string{"key 'max-active' value '-1' must be a non-negative decimal integer"}},
		})
	})

	t.Run("size-drift reports every invalid value", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `advisories:
  - {check: size-drift, ratio: 1, min-code-lines: 0, min-review-lines: 1.5, min-files: -2}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted invalid advisories")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		checkProblems(t, err, []wantProblem{
			{6, []string{"key 'ratio' value '1' must be greater than 1"}},
			{6, []string{"key 'min-code-lines' value '0' must be greater than zero"}},
			{6, []string{"key 'min-review-lines' must be a positive integer"}},
			{6, []string{"key 'min-files' value '-2' must be a positive decimal integer"}},
		})
	})

	t.Run("invalid count still reports duplicate check", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `advisories:
  - {check: parallelism, min-ready: 4, max-active: 1, min-age: 1h}
  - {check: parallelism, min-ready: 0, max-active: 1, min-age: 1h}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted invalid advisories")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		joined := err.Error()
		for _, want := range []string{
			"duplicate advisories rule: both rules have the same check name",
			"the previous one is on line 6",
			"key 'min-ready' value '0' must be greater than zero",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("error %q does not contain %q", joined, want)
			}
		}
		for _, line := range lines {
			if errorLineNumber(t, line) != 7 {
				t.Errorf("problem %q is not on line 7", line)
			}
		}
	})
}

// TestAdvisoriesShippedRulesFile checks that the shipped rules file parses and carries the default advisory checks.
func TestAdvisoriesShippedRulesFile(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../skills/devflow-workflow/rules.yaml")
	if err != nil {
		t.Fatalf("read shipped rules.yaml: %v", err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse shipped rules.yaml returned error: %v", err)
	}
	want := []Advisory{
		{Check: AdvisoryParallelism, MinReady: 4, MaxActive: 1, MinAge: time.Hour},
		{Check: AdvisorySharedPrerequisite, MinWaiters: 3, MinAge: 30 * time.Minute},
		{Check: AdvisoryTaskCloseout, MinWaiters: 2, MinAge: time.Hour},
		{Check: AdvisoryDependencyChain, MaxUnits: 3},
		{Check: AdvisorySizeDrift, Ratio: 2, MinCodeLines: 500, MinReviewLines: 1000, MinFiles: 10},
	}
	if !reflect.DeepEqual(got.Advisories, want) {
		t.Fatalf("shipped Advisories = %#v, want %#v", got.Advisories, want)
	}
}
