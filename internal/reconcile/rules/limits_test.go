package rules

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const baseLimitsFlow = `status-labels: []
within: []
previous: []
issue-state: []
limits:
  - {limit: plan-work-items, max: 7}
`

const baseLimitsBlock = `status-labels: []
within: []
previous: []
issue-state: []
limits:
  - limit: plan-work-items
    max: 7
`

// TestLimitsParse checks the limits sections accepted by Parse and their parsed fields.
func TestLimitsParse(t *testing.T) {
	t.Parallel()

	t.Run("missing limits leaves nil", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Limits != nil {
			t.Fatalf("Limits = %#v, want nil", got.Limits)
		}
	})

	t.Run("empty limits list is non-nil empty", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty + "limits: []\n"))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Limits == nil {
			t.Fatal("Limits = nil, want non-nil empty slice")
		}
		if len(got.Limits) != 0 {
			t.Fatalf("len(Limits) = %d, want 0", len(got.Limits))
		}
	})

	parseLimits := func(t *testing.T, data string) []SizeLimit {
		t.Helper()
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		return got.Limits
	}

	for _, tc := range []struct {
		name string
		max  int
	}{
		{"plan-work-items", 7},
		{"plan-code-lines", 3000},
		{"submitted-code-lines", 2500},
	} {
		tc := tc
		t.Run("flow "+tc.name, func(t *testing.T) {
			t.Parallel()
			data := baseAllEmpty + "limits:\n  - {limit: " + tc.name + ", max: " + strconv.Itoa(tc.max) + "}\n"
			want := []SizeLimit{{Limit: tc.name, Max: tc.max}}
			got := parseLimits(t, data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Limits = %#v, want %#v", got, want)
			}
		})
		t.Run("block "+tc.name, func(t *testing.T) {
			t.Parallel()
			data := baseAllEmpty + "limits:\n  - limit: " + tc.name + "\n    max: " + strconv.Itoa(tc.max) + "\n"
			want := []SizeLimit{{Limit: tc.name, Max: tc.max}}
			got := parseLimits(t, data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Limits = %#v, want %#v", got, want)
			}
		})
	}

	for _, pair := range [][2]string{
		{"plan-work-items", "plan-code-lines"},
		{"plan-work-items", "submitted-code-lines"},
		{"plan-code-lines", "submitted-code-lines"},
	} {
		pair := pair
		t.Run("two names flow "+pair[0]+" "+pair[1], func(t *testing.T) {
			t.Parallel()
			data := baseAllEmpty + "limits:\n  - {limit: " + pair[0] + ", max: 7}\n  - {limit: " + pair[1] + ", max: 3000}\n"
			want := []SizeLimit{{Limit: pair[0], Max: 7}, {Limit: pair[1], Max: 3000}}
			got := parseLimits(t, data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Limits = %#v, want %#v", got, want)
			}
		})
		t.Run("two names block "+pair[0]+" "+pair[1], func(t *testing.T) {
			t.Parallel()
			data := baseAllEmpty + "limits:\n  - limit: " + pair[0] + "\n    max: 7\n  - limit: " + pair[1] + "\n    max: 3000\n"
			want := []SizeLimit{{Limit: pair[0], Max: 7}, {Limit: pair[1], Max: 3000}}
			got := parseLimits(t, data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Limits = %#v, want %#v", got, want)
			}
		})
	}

	t.Run("all three names flow", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: submitted-code-lines, max: 3000}
  - {limit: plan-work-items, max: 7}
  - {limit: plan-code-lines, max: 2000}
`
		want := []SizeLimit{
			{Limit: LimitSubmittedCodeLines, Max: 3000},
			{Limit: LimitPlanWorkItems, Max: 7},
			{Limit: LimitPlanCodeLines, Max: 2000},
		}
		got := parseLimits(t, data)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Limits = %#v, want %#v", got, want)
		}
	})

	t.Run("all three names block", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - limit: plan-work-items
    max: 7
  - limit: plan-code-lines
    max: 3000
  - limit: submitted-code-lines
    max: 3000
`
		want := []SizeLimit{
			{Limit: LimitPlanWorkItems, Max: 7},
			{Limit: LimitPlanCodeLines, Max: 3000},
			{Limit: LimitSubmittedCodeLines, Max: 3000},
		}
		got := parseLimits(t, data)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Limits = %#v, want %#v", got, want)
		}
	})
}

// TestLimitsInvalid checks that each malformed limits section or rule is rejected with one problem on the right line.
func TestLimitsInvalid(t *testing.T) {
	t.Parallel()
	var cases []invalidCase
	add := func(tc invalidCase) { cases = append(cases, tc) }

	add(invalidCase{
		name:           "limits not a list",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nlimits: {}\n",
		wantLineMarker: "limits: {}",
		want:           []string{"key 'limits' must be a list", "mapping"},
	})
	add(invalidCase{
		name:           "limits scalar item",
		base:           baseLimitsBlock,
		old:            "  - limit: plan-work-items\n    max: 7\n",
		new:            "  - plan-work-items\n",
		wantLineMarker: "  - plan-work-items",
		want:           []string{"list items of key 'limits' must be mappings", "'plan-work-items'"},
	})
	add(invalidCase{
		name:           "limits null item",
		base:           baseLimitsFlow,
		old:            "  - {limit: plan-work-items, max: 7}\n",
		new:            "  - {limit: plan-work-items, max: 7}\n  - null\n",
		wantLineMarker: "  - null",
		want:           []string{"list items of key 'limits' must be mappings", "null"},
	})
	add(invalidCase{
		name:           "limits unknown key",
		base:           baseLimitsFlow,
		old:            "max: 7}",
		new:            "max: 7, tell: [owner]}",
		wantLineMarker: "tell: [owner]",
		want:           []string{"unknown key 'tell'", "limit, max"},
	})
	add(invalidCase{
		name:           "limits missing limit",
		base:           baseLimitsFlow,
		old:            "limit: plan-work-items, ",
		new:            "",
		wantLineMarker: "  - {max: 7}",
		want:           []string{"missing key 'limit'"},
	})
	add(invalidCase{
		name:           "limits missing max",
		base:           baseLimitsFlow,
		old:            ", max: 7",
		new:            "",
		wantLineMarker: "  - {limit: plan-work-items}",
		want:           []string{"missing key 'max'"},
	})
	add(invalidCase{
		name:           "limits unknown name",
		base:           baseLimitsBlock,
		old:            "limit: plan-work-items",
		new:            "limit: plan-files",
		wantLineMarker: "limit: plan-files",
		want:           []string{"key 'limit' value 'plan-files' is unknown", "plan-work-items, plan-code-lines or submitted-code-lines"},
	})
	add(invalidCase{
		name:           "limits empty name",
		base:           baseLimitsBlock,
		old:            "limit: plan-work-items",
		new:            `limit: ""`,
		wantLineMarker: `limit: ""`,
		want:           []string{"key 'limit' value '' is unknown"},
	})
	add(invalidCase{
		name:           "limits name wrong type",
		base:           baseLimitsBlock,
		old:            "limit: plan-work-items",
		new:            "limit: 123",
		wantLineMarker: "limit: 123",
		want:           []string{"key 'limit' must be a string", "'123'"},
	})
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"max float 3.0", "max: 3.0", []string{"key 'max' must be a positive integer", "'3.0'"}},
		{"max float 3.5", "max: 3.5", []string{"key 'max' must be a positive integer", "'3.5'"}},
		{"max string 3k", "max: 3k", []string{"key 'max' must be a positive integer", "'3k'"}},
		{"max quoted string", `max: "3000"`, []string{"key 'max' must be a positive integer", "'3000'"}},
		{"max true", "max: true", []string{"key 'max' must be a positive integer", "'true'"}},
		{"max null", "max: null", []string{"key 'max' must be a positive integer", "null"}},
		{"max zero", "max: 0", []string{"key 'max' value '0' must be greater than zero"}},
		{"max negative", "max: -1", []string{"key 'max' value '-1' must be a positive decimal integer"}},
		{"max overflow", "max: 9223372036854775808", []string{"key 'max' value '9223372036854775808' is out of range", "positive decimal integer"}},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseLimitsBlock,
			old:            "max: 7",
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           tc.want,
		})
	}
	add(invalidCase{
		name:           "limits duplicate key in one rule",
		base:           baseLimitsFlow,
		old:            "max: 7}",
		new:            "max: 7, max: 8}",
		wantLineMarker: "max: 8",
		want:           []string{"key 'max' is duplicated", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "duplicate limits rule",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nlimits:\n  - {limit: plan-work-items, max: 7}\n  - {limit: plan-work-items, max: 3000}\n",
		wantLineMarker: "  - {limit: plan-work-items, max: 3000}",
		want:           []string{"duplicate limits rule: both rules have the same limit name", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "limits misspelled name is not duplicate",
		base:           baseLimitsFlow,
		old:            "  - {limit: plan-work-items, max: 7}\n",
		new:            "  - {limit: plan-work-items, max: 7}\n  - {limit: plan-files, max: 7}\n",
		wantLineMarker: "  - {limit: plan-files, max: 7}",
		want:           []string{"key 'limit' value 'plan-files' is unknown"},
	})

	runInvalidCases(t, cases)
}

// TestLimitsMultipleProblems checks that a rule reports every problem and that problems are sorted by line.
func TestLimitsMultipleProblems(t *testing.T) {
	t.Parallel()

	t.Run("unknown name and invalid max are both reported", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: plan-files, max: 0}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a limits rule with an unknown name and max 0")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		for _, line := range lines {
			if !strings.HasPrefix(line, "6: ") {
				t.Errorf("error %q does not start with %q", line, "6: ")
			}
		}
		if !strings.Contains(err.Error(), "key 'limit' value 'plan-files' is unknown") {
			t.Errorf("error %q does not mention the unknown limit name", err)
		}
		if !strings.Contains(err.Error(), "key 'max' value '0' must be greater than zero") {
			t.Errorf("error %q does not mention max 0", err)
		}
	})

	t.Run("problems are sorted by line", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: plan-work-items, max: 7}
  - {limit: plan-work-items, max: 10}
  - {limit: plan-code-lines, max: 0}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted invalid limits rules")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if n := errorLineNumber(t, lines[0]); n != 7 {
			t.Errorf("first problem is on line %d, want 7", n)
		}
		if !strings.Contains(lines[0], "duplicate limits rule: both rules have the same limit name") {
			t.Errorf("first problem %q does not report the duplicate", lines[0])
		}
		if n := errorLineNumber(t, lines[1]); n != 8 {
			t.Errorf("second problem is on line %d, want 8", n)
		}
		if !strings.Contains(lines[1], "key 'max' value '0' must be greater than zero") {
			t.Errorf("second problem %q does not report max 0", lines[1])
		}
	})

	t.Run("valid name with invalid max still reports duplicate", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: plan-work-items, max: 7}
  - {limit: plan-work-items, max: 0}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted a duplicate limits rule with max 0")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if !strings.Contains(err.Error(), "duplicate limits rule: both rules have the same limit name") {
			t.Errorf("error %q does not report the duplicate", err)
		}
		if !strings.Contains(err.Error(), "the previous one is on line 6") {
			t.Errorf("error %q does not name line 6 as the earlier rule", err)
		}
		if !strings.Contains(err.Error(), "key 'max' value '0' must be greater than zero") {
			t.Errorf("error %q does not report max 0", err)
		}
	})

	t.Run("three same names point to the first", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: plan-work-items, max: 7}
  - {limit: plan-work-items, max: 8}
  - {limit: plan-work-items, max: 9}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted three limits rules with the same name")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if n := errorLineNumber(t, lines[0]); n != 7 {
			t.Errorf("first problem is on line %d, want 7", n)
		}
		if n := errorLineNumber(t, lines[1]); n != 8 {
			t.Errorf("second problem is on line %d, want 8", n)
		}
		for _, line := range lines {
			if !strings.Contains(line, "the previous one is on line 6") {
				t.Errorf("problem %q does not name line 6 as the earlier rule", line)
			}
		}
	})

	t.Run("misspelled names do not duplicate", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {limit: plan-files, max: 7}
  - {limit: plan-files, max: 8}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted limits rules with unknown names")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if strings.Contains(err.Error(), "duplicate limits rule") {
			t.Errorf("error %q reports unknown names as duplicates", err)
		}
	})

	t.Run("missing names do not duplicate", func(t *testing.T) {
		t.Parallel()
		const data = baseAllEmpty + `limits:
  - {max: 7}
  - {max: 8}
`
		got, err := Parse([]byte(data))
		if err == nil {
			t.Fatal("Parse accepted limits rules without names")
		}
		if got != nil {
			t.Fatalf("Parse returned Rules %#v with error, want nil", got)
		}
		lines := errorLines(t, err)
		if len(lines) != 2 {
			t.Fatalf("got %d problems, want 2:\n%s", len(lines), err)
		}
		if strings.Contains(err.Error(), "duplicate limits rule") {
			t.Errorf("error %q reports missing names as duplicates", err)
		}
	})
}
