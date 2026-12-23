package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

func cloneLinkTable(table linkTable) linkTable {
	out := make(linkTable, len(table))
	for key, id := range table {
		out[key] = id
	}
	return out
}

// TestLinkTableFromLinks checks active agent links map by kind and ref while removed links are excluded.
func TestLinkTableFromLinks(t *testing.T) {
	t.Parallel()
	removedAt := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	table := linkTableFromLinks([]ledger.AgentLink{
		{ID: 7, Kind: ledger.LinkWorkflow, Ref: "wf_a"},
		{ID: 8, Kind: ledger.LinkAgent, Ref: "a_one"},
		{ID: 9, Kind: ledger.LinkAgent, Ref: "a_removed", RemovedAt: removedAt},
	})
	want := linkTable{
		{kind: ledger.LinkWorkflow, ref: "wf_a"}: 7,
		{kind: ledger.LinkAgent, ref: "a_one"}:   8,
	}
	if !reflect.DeepEqual(table, want) {
		t.Fatalf("link table = %v, want %v", table, want)
	}
	empty := linkTableFromLinks(nil)
	if empty == nil || len(empty) != 0 {
		t.Errorf("empty link table = %v, want non-nil empty map", empty)
	}
	batch := Batch{Links: table}
	if !reflect.DeepEqual(batch.Links, want) {
		t.Errorf("batch links = %v, want %v", batch.Links, want)
	}
}

// TestAttributionApplyLinkChange checks linked and unlinked changes update only the matching link.
func TestAttributionApplyLinkChange(t *testing.T) {
	t.Parallel()
	agentKey := linkKey{kind: ledger.LinkAgent, ref: "a1"}
	workflowKey := linkKey{kind: ledger.LinkWorkflow, ref: "wf_1"}
	makeChange := func(kind string, id int64, data string) ledger.Change {
		return ledger.Change{Kind: kind, Ref: id, Data: json.RawMessage(data)}
	}
	cases := []struct {
		name    string
		initial linkTable
		change  ledger.Change
		want    linkTable
		wantErr bool
	}{
		{
			name:    "linked adds agent link",
			initial: linkTable{},
			change:  makeChange(ledger.ChangeAgentLinked, 7, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{agentKey: 7},
		},
		{
			name:    "linked adds workflow link",
			initial: linkTable{},
			change:  makeChange(ledger.ChangeAgentLinked, 9, `{"kind":"workflow","ref":"wf_1"}`),
			want:    linkTable{workflowKey: 9},
		},
		{
			name:    "duplicate linked keeps mapping",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 7, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{agentKey: 7},
		},
		{
			name:    "linked replaces mapping",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 8, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{agentKey: 8},
		},
		{
			name:    "unlinked removes matching link",
			initial: linkTable{agentKey: 7, workflowKey: 9},
			change:  makeChange(ledger.ChangeAgentUnlinked, 7, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{workflowKey: 9},
		},
		{
			name:    "unlinked keeps relinked link",
			initial: linkTable{agentKey: 8},
			change:  makeChange(ledger.ChangeAgentUnlinked, 7, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{agentKey: 8},
		},
		{
			name:    "duplicate unlinked changes nothing",
			initial: linkTable{workflowKey: 9},
			change:  makeChange(ledger.ChangeAgentUnlinked, 7, `{"kind":"agent","ref":"a1"}`),
			want:    linkTable{workflowKey: 9},
		},
		{
			name:    "unrelated change ignored",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeEvent, 5, `not json`),
			want:    linkTable{agentKey: 7},
		},
		{
			name:    "malformed linked data",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 8, `not json`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
		{
			name:    "malformed unlinked data",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentUnlinked, 7, `{`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
		{
			name:    "wrong linked data type",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 8, `[]`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
		{
			name:    "null linked data",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 8, `null`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
		{
			name:    "invalid linked kind",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentLinked, 8, `{"kind":"other","ref":"a1"}`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
		{
			name:    "empty unlinked ref",
			initial: linkTable{agentKey: 7},
			change:  makeChange(ledger.ChangeAgentUnlinked, 7, `{"kind":"agent","ref":""}`),
			want:    linkTable{agentKey: 7},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			table := cloneLinkTable(tc.initial)
			err := applyLinkChange(table, tc.change)
			if (err != nil) != tc.wantErr {
				t.Fatalf("applyLinkChange error = %v, wantErr %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(table, tc.want) {
				t.Errorf("link table = %v, want %v", table, tc.want)
			}
		})
	}
}

// TestAttributionTokenParse checks requestTokens reads the four token attributes with integer parsing.
func TestAttributionTokenParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		attrs map[string]any
		want  Tokens
	}{
		{
			name: "all four classes",
			attrs: map[string]any{
				"input_tokens": int64(11), "output_tokens": float64(22),
				"cache_read_tokens": int64(33), "cache_creation_tokens": float64(44),
			},
			want: Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44},
		},
		{name: "missing all", attrs: map[string]any{"model": "m"}, want: Tokens{}},
		{name: "nil attrs", attrs: nil, want: Tokens{}},
		{
			name: "explicit zeros",
			attrs: map[string]any{
				"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 0, "cache_creation_tokens": 0,
			},
			want: Tokens{},
		},
		{
			name:  "some missing",
			attrs: map[string]any{"input_tokens": 5, "cache_creation_tokens": 9},
			want:  Tokens{Input: 5, CacheCreation: 9},
		},
		{
			name: "rounded values",
			attrs: map[string]any{
				"input_tokens": 10.6, "output_tokens": 10.4, "cache_read_tokens": 2.5,
			},
			want: Tokens{Input: 11, Output: 10, CacheRead: 3},
		},
		{
			name: "numeric strings ignored",
			attrs: map[string]any{
				"input_tokens": "10", "output_tokens": true,
				"cache_read_tokens": "6.5", "cache_creation_tokens": "NaN",
			},
			want: Tokens{},
		},
		{
			name: "invalid and empty strings ignored",
			attrs: map[string]any{
				"input_tokens": "", "output_tokens": "abc",
				"cache_read_tokens": "Infinity", "cache_creation_tokens": " 10 ",
			},
			want: Tokens{},
		},
		{
			name: "decoded JSON numbers with string tokens",
			attrs: map[string]any{
				"input_tokens": "100", "output_tokens": float64(20),
				"cache_read_tokens": "5", "cache_creation_tokens": float64(50),
			},
			want: Tokens{Output: 20, CacheCreation: 50},
		},
		{
			name: "out of int64 numbers ignored",
			attrs: map[string]any{
				"input_tokens": float64(1e19), "output_tokens": float64(9223372036854775808.0),
			},
			want: Tokens{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := requestTokens(tc.attrs); got != tc.want {
				t.Errorf("requestTokens(%v) = %+v, want %+v", tc.attrs, got, tc.want)
			}
		})
	}

	attrs, err := decodeAttrs(`{"input_tokens":100,"output_tokens":20,"cache_read_tokens":5,"cache_creation_tokens":50}`)
	if err != nil {
		t.Fatalf("decodeAttrs: %v", err)
	}
	want := Tokens{Input: 100, Output: 20, CacheRead: 5, CacheCreation: 50}
	if got := requestTokens(attrs); got != want {
		t.Errorf("requestTokens(decoded) = %+v, want %+v", got, want)
	}

	stringAttrs, err := decodeAttrs(`{"input_tokens":"100","output_tokens":20,"cache_read_tokens":"5","cache_creation_tokens":"50"}`)
	if err != nil {
		t.Fatalf("decodeAttrs string tokens: %v", err)
	}
	wantString := Tokens{Output: 20}
	if got := requestTokens(stringAttrs); got != wantString {
		t.Errorf("requestTokens(decoded string tokens) = %+v, want %+v", got, wantString)
	}
}

type attributionLookupKey struct {
	runID   RunID
	agentID string
}

func attributionLookupFrom(records map[attributionLookupKey]agentRefs) agentLookup {
	return func(runID RunID, agentID string) (agentRefs, bool, error) {
		refs, ok := records[attributionLookupKey{runID: runID, agentID: agentID}]
		return refs, ok, nil
	}
}

// TestResolveAttributionCases checks direct, ancestor, workflow, overhead and unattributed resolution.
func TestResolveAttributionCases(t *testing.T) {
	t.Parallel()
	agent := func(parent, workflow string) agentRefs {
		return agentRefs{parentAgentID: parent, workflowRunID: workflow}
	}

	cases := []struct {
		name          string
		links         linkTable
		records       map[attributionLookupKey]agentRefs
		runID         RunID
		agentID       string
		workflowRunID string
		want          attribution
	}{
		{
			name: "direct agent link before workflow",
			links: linkTable{
				{kind: ledger.LinkAgent, ref: "a1"}:       7,
				{kind: ledger.LinkWorkflow, ref: "wf_ev"}: 20,
			},
			records:       map[attributionLookupKey]agentRefs{{runID: 1, agentID: "a1"}: agent("a2", "wf_agent")},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf_ev",
			want:          attribution{attributed: link, linkID: 7},
		},
		{
			name: "nearest ancestor link wins",
			links: linkTable{
				{kind: ledger.LinkAgent, ref: "a2"}:    12,
				{kind: ledger.LinkAgent, ref: "a3"}:    13,
				{kind: ledger.LinkWorkflow, ref: "wf"}: 20,
			},
			records: map[attributionLookupKey]agentRefs{
				{runID: 1, agentID: "a1"}: agent("a2", ""),
				{runID: 1, agentID: "a2"}: agent("a3", ""),
			},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf",
			want:          attribution{attributed: link, linkID: 12},
		},
		{
			name: "deeper ancestor when nearer levels unlinked",
			links: linkTable{
				{kind: ledger.LinkAgent, ref: "a3"}:    13,
				{kind: ledger.LinkWorkflow, ref: "wf"}: 20,
			},
			records: map[attributionLookupKey]agentRefs{
				{runID: 1, agentID: "a1"}: agent("a2", ""),
				{runID: 1, agentID: "a2"}: agent("a3", ""),
			},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf",
			want:          attribution{attributed: link, linkID: 13},
		},
		{
			name: "missing ancestor stops at event workflow",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_ev"}: 20,
			},
			records:       map[attributionLookupKey]agentRefs{{runID: 1, agentID: "a1"}: agent("a2", "")},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf_ev",
			want:          attribution{attributed: link, linkID: 20},
		},
		{
			name: "event workflow before agent workflow",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_ev"}:    20,
				{kind: ledger.LinkWorkflow, ref: "wf_agent"}: 21,
			},
			records:       map[attributionLookupKey]agentRefs{{runID: 1, agentID: "a1"}: agent("", "wf_agent")},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf_ev",
			want:          attribution{attributed: link, linkID: 20},
		},
		{
			name: "nearer agent workflow before farther",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_near"}: 21,
				{kind: ledger.LinkWorkflow, ref: "wf_far"}:  22,
			},
			records: map[attributionLookupKey]agentRefs{
				{runID: 1, agentID: "a1"}: agent("a2", "wf_near"),
				{runID: 1, agentID: "a2"}: agent("", "wf_far"),
			},
			runID:   1,
			agentID: "a1",
			want:    attribution{attributed: link, linkID: 21},
		},
		{
			name: "farther agent workflow when nearer unlinked",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_far"}: 22,
			},
			records: map[attributionLookupKey]agentRefs{
				{runID: 1, agentID: "a1"}: agent("a2", "wf_none"),
				{runID: 1, agentID: "a2"}: agent("", "wf_far"),
			},
			runID:   1,
			agentID: "a1",
			want:    attribution{attributed: link, linkID: 22},
		},
		{
			name: "self agent workflow link",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_self"}: 25,
			},
			records: map[attributionLookupKey]agentRefs{{runID: 1, agentID: "a1"}: agent("", "wf_self")},
			runID:   1,
			agentID: "a1",
			want:    attribution{attributed: link, linkID: 25},
		},
		{
			name: "no agent id with linked workflow",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_ev"}: 30,
			},
			runID:         1,
			workflowRunID: "wf_ev",
			want:          attribution{attributed: link, linkID: 30},
		},
		{
			name:          "no agent id without workflow link is overhead",
			links:         linkTable{{kind: ledger.LinkWorkflow, ref: "wf_ev"}: 30},
			runID:         1,
			workflowRunID: "wf_other",
			want:          attribution{attributed: overhead},
		},
		{
			name:  "no agent id and no workflow is overhead",
			links: linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7},
			runID: 1,
			want:  attribution{attributed: overhead},
		},
		{
			name: "unmatched agent is unattributed",
			links: linkTable{
				{kind: ledger.LinkWorkflow, ref: "wf_other"}: 20,
			},
			records:       map[attributionLookupKey]agentRefs{{runID: 1, agentID: "a1"}: agent("", "wf_missing")},
			runID:         1,
			agentID:       "a1",
			workflowRunID: "wf_ev",
			want:          attribution{attributed: unattributed},
		},
		{
			name: "agent refs only from the event's run",
			links: linkTable{
				{kind: ledger.LinkAgent, ref: "a2"}: 12,
			},
			records: map[attributionLookupKey]agentRefs{
				{runID: 1, agentID: "a1"}: agent("a2", ""),
			},
			runID:   2,
			agentID: "a1",
			want:    attribution{attributed: unattributed},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := resolveAttribution(tc.links, attributionLookupFrom(tc.records), tc.runID, tc.agentID, tc.workflowRunID)
			if err != nil {
				t.Fatalf("resolveAttribution: %v", err)
			}
			if got != tc.want {
				t.Errorf("resolveAttribution = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestResolveAttributionDepthLimit checks ancestor links stop after sixteen levels.
func TestResolveAttributionDepthLimit(t *testing.T) {
	t.Parallel()
	records := make(map[attributionLookupKey]agentRefs)
	for i := 0; i <= 17; i++ {
		records[attributionLookupKey{runID: 1, agentID: fmt.Sprintf("a%d", i)}] = agentRefs{
			parentAgentID: fmt.Sprintf("a%d", i+1),
		}
	}
	run := func(t *testing.T, links linkTable) (attribution, []string) {
		t.Helper()
		var calls []string
		lookup := func(runID RunID, agentID string) (agentRefs, bool, error) {
			calls = append(calls, agentID)
			refs, ok := records[attributionLookupKey{runID: runID, agentID: agentID}]
			return refs, ok, nil
		}
		got, err := resolveAttribution(links, lookup, 1, "a0", "")
		if err != nil {
			t.Fatalf("resolveAttribution: %v", err)
		}
		return got, calls
	}

	t.Run("link at sixteenth ancestor", func(t *testing.T) {
		t.Parallel()
		got, _ := run(t, linkTable{{kind: ledger.LinkAgent, ref: "a16"}: 16})
		if want := (attribution{attributed: link, linkID: 16}); got != want {
			t.Errorf("resolveAttribution = %+v, want %+v", got, want)
		}
	})
	t.Run("link at seventeenth ancestor ignored", func(t *testing.T) {
		t.Parallel()
		got, calls := run(t, linkTable{{kind: ledger.LinkAgent, ref: "a17"}: 17})
		if want := (attribution{attributed: unattributed}); got != want {
			t.Errorf("resolveAttribution = %+v, want %+v", got, want)
		}
		if len(calls) != 17 || calls[0] != "a0" || calls[16] != "a16" {
			t.Errorf("lookup calls = %v, want a0 through a16", calls)
		}
	})
	t.Run("no link in chain", func(t *testing.T) {
		t.Parallel()
		got, _ := run(t, linkTable{})
		if want := (attribution{attributed: unattributed}); got != want {
			t.Errorf("resolveAttribution = %+v, want %+v", got, want)
		}
	})
}

// TestResolveAttributionStopsAtCycle checks a repeated agent ID ends the ancestor walk.
func TestResolveAttributionStopsAtCycle(t *testing.T) {
	t.Parallel()
	var calls []string
	lookup := func(_ RunID, agentID string) (agentRefs, bool, error) {
		calls = append(calls, agentID)
		switch agentID {
		case "a":
			return agentRefs{parentAgentID: "b"}, true, nil
		case "b":
			return agentRefs{parentAgentID: "a"}, true, nil
		default:
			return agentRefs{}, false, nil
		}
	}
	got, err := resolveAttribution(linkTable{}, lookup, 1, "a", "")
	if err != nil {
		t.Fatalf("resolveAttribution: %v", err)
	}
	if want := (attribution{attributed: unattributed}); got != want {
		t.Errorf("resolveAttribution = %+v, want %+v", got, want)
	}
	if !slices.Equal(calls, []string{"a", "b"}) {
		t.Errorf("lookup calls = %v, want [a b]", calls)
	}
}

// TestResolveAttributionLookupError checks a lookup failure is returned without attribution.
func TestResolveAttributionLookupError(t *testing.T) {
	t.Parallel()
	boom := errors.New("lookup failed")
	lookup := func(RunID, string) (agentRefs, bool, error) {
		return agentRefs{}, false, boom
	}
	got, err := resolveAttribution(linkTable{}, lookup, 1, "a1", "wf_1")
	if !errors.Is(err, boom) {
		t.Fatalf("resolveAttribution error = %v, want %v", err, boom)
	}
	if got != (attribution{}) {
		t.Errorf("resolveAttribution result = %+v, want zero attribution", got)
	}
}

// TestAttributionDeltas checks attribution changes report removals and additions only when they differ.
func TestAttributionDeltas(t *testing.T) {
	t.Parallel()
	if overhead != "overhead" || link != "link" || unattributed != "unattributed" {
		t.Fatalf("attribution constants = %q, %q, %q, want overhead, link, unattributed", overhead, link, unattributed)
	}
	overheadAttr := attribution{attributed: overhead}
	unattributedAttr := attribution{attributed: unattributed}
	link7 := attribution{attributed: link, linkID: 7}
	link8 := attribution{attributed: link, linkID: 8}
	cases := []struct {
		name string
		old  attribution
		new  attribution
		want []attributionDelta
	}{
		{name: "same link", old: link7, new: link7, want: nil},
		{name: "same overhead", old: overheadAttr, new: overheadAttr, want: nil},
		{name: "same zero", old: attribution{}, new: attribution{}, want: nil},
		{
			name: "old empty",
			old:  attribution{},
			new:  link7,
			want: []attributionDelta{{attribution: link7, sign: 1}},
		},
		{
			name: "old empty new overhead",
			old:  attribution{},
			new:  overheadAttr,
			want: []attributionDelta{{attribution: overheadAttr, sign: 1}},
		},
		{
			name: "moved to another link",
			old:  link7,
			new:  link8,
			want: []attributionDelta{{attribution: link7, sign: -1}, {attribution: link8, sign: 1}},
		},
		{
			name: "link to overhead",
			old:  link7,
			new:  overheadAttr,
			want: []attributionDelta{{attribution: link7, sign: -1}, {attribution: overheadAttr, sign: 1}},
		},
		{
			name: "overhead to unattributed",
			old:  overheadAttr,
			new:  unattributedAttr,
			want: []attributionDelta{{attribution: overheadAttr, sign: -1}, {attribution: unattributedAttr, sign: 1}},
		},
		{
			name: "new empty",
			old:  link7,
			new:  attribution{},
			want: []attributionDelta{{attribution: link7, sign: -1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := attributionDeltas(tc.old, tc.new); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("attributionDeltas(%+v, %+v) = %+v, want %+v", tc.old, tc.new, got, tc.want)
			}
		})
	}
}
