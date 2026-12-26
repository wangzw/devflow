package rules

import (
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

const baseWaitsFlow = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - {wait: answer, limit: 2h}
`

const baseWaitsBlock = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - wait: answer
    limit: 2h
`

const baseLoadWaitsBlock = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - wait: load
    limit: 6h
`

// TestWaitsParse checks the waits rules accepted by Parse and their parsed fields.
func TestWaitsParse(t *testing.T) {
	t.Parallel()

	t.Run("missing waits leaves nil", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Waits != nil {
			t.Fatalf("Waits = %#v, want nil", got.Waits)
		}
	})

	t.Run("empty waits list is non-nil empty", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseAllEmpty + "waits: []\n"))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		if got.Waits == nil {
			t.Fatal("Waits = nil, want non-nil empty slice")
		}
		if len(got.Waits) != 0 {
			t.Fatalf("len(Waits) = %d, want 0", len(got.Waits))
		}
	})

	t.Run("block form one wait", func(t *testing.T) {
		t.Parallel()
		got, err := Parse([]byte(baseWaitsBlock))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Wait{{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour}}
		if !reflect.DeepEqual(got.Waits, want) {
			t.Fatalf("Waits = %#v, want %#v", got.Waits, want)
		}
	})

	t.Run("all wait kinds", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - {wait: answer, limit: 2h}
  - {wait: load, limit: 6h}
  - {wait: conflict, limit: 24h}
  - {wait: external, limit: 168h}
`
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Wait{
			{Kind: ledger.WaitAnswer, Limit: 2 * time.Hour},
			{Kind: ledger.WaitLoad, Limit: 6 * time.Hour},
			{Kind: ledger.WaitConflict, Limit: 24 * time.Hour},
			{Kind: ledger.WaitExternal, Limit: 168 * time.Hour},
		}
		if !reflect.DeepEqual(got.Waits, want) {
			t.Fatalf("Waits = %#v, want %#v", got.Waits, want)
		}
	})

	t.Run("load thresholds parsed", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - {wait: load, limit: 6h, idle-load: 0.5, idle-memory: 0.25}
`
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 0.5, IdleMemory: 0.25}}
		if !reflect.DeepEqual(got.Waits, want) {
			t.Fatalf("Waits = %#v, want %#v", got.Waits, want)
		}
	})

	t.Run("load thresholds accept integers", func(t *testing.T) {
		t.Parallel()
		const data = `status-labels: []
within: []
previous: []
issue-state: []
waits:
  - {wait: load, limit: 6h, idle-load: 1, idle-memory: 1}
`
		got, err := Parse([]byte(data))
		if err != nil {
			t.Fatalf("Parse returned error: %v", err)
		}
		want := []Wait{{Kind: ledger.WaitLoad, Limit: 6 * time.Hour, IdleLoad: 1, IdleMemory: 1}}
		if !reflect.DeepEqual(got.Waits, want) {
			t.Fatalf("Waits = %#v, want %#v", got.Waits, want)
		}
	})

	t.Run("missing other wait kinds is accepted", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{ledger.WaitAnswer, ledger.WaitLoad, ledger.WaitConflict, ledger.WaitExternal} {
			kind := kind
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				data := "status-labels: []\nwithin: []\nprevious: []\nissue-state: []\nwaits:\n  - {wait: " + kind + ", limit: 3h}\n"
				got, err := Parse([]byte(data))
				if err != nil {
					t.Fatalf("Parse rejected single %s wait: %v", kind, err)
				}
				if len(got.Waits) != 1 || got.Waits[0].Kind != kind || got.Waits[0].Limit != 3*time.Hour {
					t.Fatalf("Waits = %#v, want single %s wait of 3h", got.Waits, kind)
				}
			})
		}
	})
}

// TestWaitsInvalid checks that each malformed waits section or rule is rejected with one problem on the right line.
func TestWaitsInvalid(t *testing.T) {
	t.Parallel()
	var cases []invalidCase
	add := func(tc invalidCase) { cases = append(cases, tc) }

	add(invalidCase{
		name:           "waits not a list",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nwaits: {}\n",
		wantLineMarker: "waits: {}",
		want:           []string{"key 'waits' must be a list", "mapping"},
	})
	add(invalidCase{
		name:           "waits scalar item",
		base:           baseWaitsBlock,
		old:            "  - wait: answer\n    limit: 2h\n",
		new:            "  - answer\n",
		wantLineMarker: "  - answer",
		want:           []string{"list items of key 'waits' must be mappings", "'answer'"},
	})
	add(invalidCase{
		name:           "waits missing wait",
		base:           baseWaitsFlow,
		old:            "wait: answer, ",
		new:            "",
		wantLineMarker: "  - {limit: 2h}",
		want:           []string{"missing key 'wait'"},
	})
	add(invalidCase{
		name:           "waits missing limit",
		base:           baseWaitsFlow,
		old:            ", limit: 2h",
		new:            "",
		wantLineMarker: "  - {wait: answer}",
		want:           []string{"missing key 'limit'"},
	})
	add(invalidCase{
		name:           "waits unknown key",
		base:           baseWaitsFlow,
		old:            "limit: 2h}",
		new:            "limit: 2h, tell: [owner]}",
		wantLineMarker: "tell: [owner]",
		want:           []string{"unknown key 'tell'", "wait, limit"},
	})
	add(invalidCase{
		name:           "waits unknown wait",
		base:           baseWaitsBlock,
		old:            "wait: answer",
		new:            "wait: sleep",
		wantLineMarker: "wait: sleep",
		want:           []string{"key 'wait' value 'sleep' is unknown", "answer, load, conflict or external"},
	})
	add(invalidCase{
		name:           "waits empty wait",
		base:           baseWaitsBlock,
		old:            "wait: answer",
		new:            `wait: ""`,
		wantLineMarker: `wait: ""`,
		want:           []string{"key 'wait' value '' is unknown"},
	})
	add(invalidCase{
		name:           "waits wait wrong type",
		base:           baseWaitsBlock,
		old:            "wait: answer",
		new:            "wait: 123",
		wantLineMarker: "wait: 123",
		want:           []string{"key 'wait' must be a string", "'123'"},
	})
	add(invalidCase{
		name:           "idle-load without idle-memory",
		base:           baseLoadWaitsBlock,
		old:            "limit: 6h\n",
		new:            "limit: 6h\n    idle-load: 0.5\n",
		wantLineMarker: "  - wait: load",
		want:           []string{"missing key 'idle-memory'", "idle-load and idle-memory must be written together"},
	})
	add(invalidCase{
		name:           "idle-memory without idle-load",
		base:           baseLoadWaitsBlock,
		old:            "limit: 6h\n",
		new:            "limit: 6h\n    idle-memory: 0.25\n",
		wantLineMarker: "  - wait: load",
		want:           []string{"missing key 'idle-load'", "idle-load and idle-memory must be written together"},
	})
	add(invalidCase{
		name:           "idle-load on answer wait",
		base:           baseWaitsBlock,
		old:            "limit: 2h\n",
		new:            "limit: 2h\n    idle-load: 0.5\n",
		wantLineMarker: "    idle-load: 0.5",
		want:           []string{"key 'idle-load' can only be written in a rule whose wait is load", "the current wait is 'answer'"},
	})
	add(invalidCase{
		name:           "idle-memory on answer wait",
		base:           baseWaitsBlock,
		old:            "limit: 2h\n",
		new:            "limit: 2h\n    idle-memory: 0.25\n",
		wantLineMarker: "    idle-memory: 0.25",
		want:           []string{"key 'idle-memory' can only be written in a rule whose wait is load", "the current wait is 'answer'"},
	})
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"idle-load zero", "idle-load: 0", []string{"key 'idle-load' value '0' must be greater than zero"}},
		{"idle-load negative", "idle-load: -0.5", []string{"key 'idle-load' value '-0.5' must be greater than zero"}},
		{"idle-load string", "idle-load: half", []string{"key 'idle-load' must be a number greater than 0", "'half'"}},
		{"idle-load NaN", "idle-load: .nan", []string{"key 'idle-load' value '.nan' must be a finite number greater than 0"}},
		{"idle-load infinity", "idle-load: .inf", []string{"key 'idle-load' value '.inf' must be a finite number greater than 0"}},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseLoadWaitsBlock,
			old:            "limit: 6h\n",
			new:            "limit: 6h\n    " + tc.new + "\n    idle-memory: 0.25\n",
			wantLineMarker: "    " + tc.new,
			want:           tc.want,
		})
	}
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"idle-memory zero", "idle-memory: 0", []string{"key 'idle-memory' value '0' must be greater than zero"}},
		{"idle-memory greater than one", "idle-memory: 1.5", []string{"key 'idle-memory' value '1.5' must be greater than zero and no more than 1"}},
		{"idle-memory string", "idle-memory: half", []string{"key 'idle-memory' must be a number greater than 0 and no more than 1", "'half'"}},
		{"idle-memory infinity", "idle-memory: .inf", []string{"key 'idle-memory' value '.inf' must be a finite number greater than 0 and no more than 1"}},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseLoadWaitsBlock,
			old:            "limit: 6h\n",
			new:            "limit: 6h\n    idle-load: 0.5\n    " + tc.new + "\n",
			wantLineMarker: "    " + tc.new,
			want:           tc.want,
		})
	}
	for _, tc := range []struct {
		name string
		new  string
		want []string
	}{
		{"limit not a duration", "limit: soon", []string{"key 'limit' value 'soon' is not a valid Go duration", "for example 2h"}},
		{"limit empty", `limit: ""`, []string{"key 'limit' value '' is not a valid Go duration"}},
		{"limit zero", "limit: 0s", []string{"key 'limit' value '0s' must be greater than zero"}},
		{"limit negative", "limit: -1h", []string{"key 'limit' value '-1h' must be greater than zero"}},
		{"limit multiple", "limit: 3x", []string{"key 'limit' value '3x' cannot be a multiple", "positive Go duration"}},
		{"limit decimal multiple", "limit: 1.5x", []string{"key 'limit' value '1.5x' cannot be a multiple"}},
		{"limit wrong type", "limit: 24", []string{"key 'limit' must be a string", "'24'"}},
	} {
		add(invalidCase{
			name:           tc.name,
			base:           baseWaitsBlock,
			old:            "limit: 2h",
			new:            tc.new,
			wantLineMarker: tc.new,
			want:           tc.want,
		})
	}
	add(invalidCase{
		name:           "duplicate waits rule",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nwaits:\n  - {wait: answer, limit: 2h}\n  - {wait: answer, limit: 3h}\n",
		wantLineMarker: "  - {wait: answer, limit: 3h}",
		want:           []string{"duplicate waits rule: both rules have the same wait kind", "the previous one is on line 6"},
	})
	add(invalidCase{
		name:           "waits misspelled kind is not duplicate",
		base:           baseAllEmpty,
		old:            "issue-state: []\n",
		new:            "issue-state: []\nwaits:\n  - {wait: answr, limit: 2h}\n  - {wait: answer, limit: 2h}\n",
		wantLineMarker: "wait: answr",
		want:           []string{"key 'wait' value 'answr' is unknown"},
	})

	runInvalidCases(t, cases)
}
