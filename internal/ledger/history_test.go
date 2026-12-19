package ledger

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

func historyObjectKeys(t *testing.T, data []byte) []string {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func historyJSONValue(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("json.Unmarshal %s: %v", raw, err)
	}
	return value
}

func historyJSONOf(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return historyJSONValue(t, data)
}

// TestHistoryEventDataItemJSON checks EventData JSON omits item without a snapshot and round-trips it with one.
func TestHistoryEventDataItemJSON(t *testing.T) {
	t.Run("without item", func(t *testing.T) {
		data, err := json.Marshal(EventData{Event: EventDispatched, Backfilled: true})
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		wantKeys := []string{"backfilled", "event"}
		if got := historyObjectKeys(t, data); !slices.Equal(got, wantKeys) {
			t.Errorf("keys = %v, want %v", got, wantKeys)
		}
	})

	t.Run("with item", func(t *testing.T) {
		parent := ItemID(12)
		issue := 34
		owner := session.SessionID(56)
		value := EventData{
			Event: EventCreated,
			Item: &ItemSnapshot{
				Kind:   KindWorkItem,
				Title:  "work",
				Parent: &parent,
				Issue:  &issue,
				Owner:  &owner,
				Dependencies: []DependencySnapshot{
					{On: 7, Until: EventStarted, Blocks: StepStart, Reason: "wait"},
				},
			},
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		wantKeys := []string{"backfilled", "event", "item"}
		if got := historyObjectKeys(t, data); !slices.Equal(got, wantKeys) {
			t.Errorf("keys = %v, want %v", got, wantKeys)
		}
		var decoded EventData
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if !reflect.DeepEqual(decoded, value) {
			t.Errorf("round trip = %#v, want %#v", decoded, value)
		}
	})
}

// TestHistoryItemSnapshotJSON checks ItemSnapshot encodes null optional fields and [] dependencies, and round-trips complete values including introduced_by.
func TestHistoryItemSnapshotJSON(t *testing.T) {
	t.Run("empty optional fields", func(t *testing.T) {
		value := ItemSnapshot{Kind: KindTask, Title: "task", Dependencies: []DependencySnapshot{}}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		wantKeys := []string{"dependencies", "introduced_by", "issue", "kind", "owner", "parent", "title"}
		if got := historyObjectKeys(t, data); !slices.Equal(got, wantKeys) {
			t.Errorf("keys = %v, want %v", got, wantKeys)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		for _, key := range []string{"introduced_by", "issue", "owner", "parent"} {
			if got := string(fields[key]); got != "null" {
				t.Errorf("%s = %s, want null", key, got)
			}
		}
		if got := string(fields["dependencies"]); got != "[]" {
			t.Errorf("dependencies = %s, want []", got)
		}
	})

	t.Run("complete", func(t *testing.T) {
		parent := ItemID(2)
		issue := 41
		owner := session.SessionID(9)
		deps := []DependencySnapshot{
			{On: 9, Until: EventCompleted, Blocks: StepStart, Reason: "later"},
			{On: 4, Until: EventApproved, Blocks: StepBoard, Reason: "second"},
			{On: 4, Until: EventApproved, Blocks: StepStart, Reason: "first"},
			{On: 4, Until: EventStarted, Blocks: StepStart, Reason: "third"},
		}
		sortDependencySnapshots(deps)
		wantDeps := []DependencySnapshot{
			{On: 4, Until: EventApproved, Blocks: StepBoard, Reason: "second"},
			{On: 4, Until: EventApproved, Blocks: StepStart, Reason: "first"},
			{On: 4, Until: EventStarted, Blocks: StepStart, Reason: "third"},
			{On: 9, Until: EventCompleted, Blocks: StepStart, Reason: "later"},
		}
		if !slices.Equal(deps, wantDeps) {
			t.Fatalf("sorted dependencies = %#v, want %#v", deps, wantDeps)
		}
		value := ItemSnapshot{
			Kind:         KindUnit,
			Title:        "unit",
			Parent:       &parent,
			Issue:        &issue,
			Owner:        &owner,
			Dependencies: deps,
			IntroducedBy: &DefectOriginSnapshot{
				Items:   []ItemID{4, 9},
				Unknown: "",
				At:      time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
				By:      session.SessionID(11),
			},
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var decoded ItemSnapshot
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if !reflect.DeepEqual(decoded, value) {
			t.Errorf("round trip = %#v, want %#v", decoded, value)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		var intro map[string]json.RawMessage
		if err := json.Unmarshal(fields["introduced_by"], &intro); err != nil {
			t.Fatalf("json.Unmarshal introduced_by: %v", err)
		}
		if got, want := historyObjectKeys(t, fields["introduced_by"]), []string{"at", "by", "items", "unknown"}; !slices.Equal(got, want) {
			t.Errorf("introduced_by keys = %v, want %v", got, want)
		}
	})

	t.Run("unknown introduced_by", func(t *testing.T) {
		value := ItemSnapshot{
			Kind:         KindUnit,
			Title:        "unit",
			Dependencies: []DependencySnapshot{},
			IntroducedBy: &DefectOriginSnapshot{
				Items:   []ItemID{},
				Unknown: "日志不全",
				At:      time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
				By:      session.SessionID(12),
			},
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if !strings.Contains(string(data), `"items":[]`) {
			t.Errorf("json = %s, want empty items array", data)
		}
		var decoded ItemSnapshot
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if !reflect.DeepEqual(decoded, value) {
			t.Errorf("round trip = %#v, want %#v", decoded, value)
		}
	})
}

// TestHistorySortDependencySnapshots checks dependency snapshots sort by on, until and blocks while keeping an empty slice.
func TestHistorySortDependencySnapshots(t *testing.T) {
	deps := []DependencySnapshot{
		{On: 8, Until: EventStarted, Blocks: StepStart, Reason: "e"},
		{On: 3, Until: EventStarted, Blocks: StepStart, Reason: "a2"},
		{On: 3, Until: EventCompleted, Blocks: StepStart, Reason: "c"},
		{On: 3, Until: EventStarted, Blocks: StepBoard, Reason: "a"},
		{On: 3, Until: EventCompleted, Blocks: StepBoard, Reason: "b"},
	}
	sortDependencySnapshots(deps)
	want := []DependencySnapshot{
		{On: 3, Until: EventCompleted, Blocks: StepBoard, Reason: "b"},
		{On: 3, Until: EventCompleted, Blocks: StepStart, Reason: "c"},
		{On: 3, Until: EventStarted, Blocks: StepBoard, Reason: "a"},
		{On: 3, Until: EventStarted, Blocks: StepStart, Reason: "a2"},
		{On: 8, Until: EventStarted, Blocks: StepStart, Reason: "e"},
	}
	if !slices.Equal(deps, want) {
		t.Errorf("sorted dependencies = %#v, want %#v", deps, want)
	}

	empty := []DependencySnapshot{}
	sortDependencySnapshots(empty)
	if len(empty) != 0 {
		t.Errorf("sorting an empty slice gave %#v, want an empty slice", empty)
	}
}

// TestHistoryItemUpdatedDataJSON checks ItemUpdatedData JSON uses the expected keys and field encodings, including null and [].
func TestHistoryItemUpdatedDataJSON(t *testing.T) {
	beforeDeps := []DependencySnapshot{}
	afterDeps := []DependencySnapshot{
		{On: 7, Until: EventCompleted, Blocks: StepStart, Reason: "wait"},
		{On: 3, Until: EventStarted, Blocks: StepStart, Reason: "start"},
	}
	sortDependencySnapshots(afterDeps)
	beforeValues := map[string]any{
		"title":        "old title",
		"issue":        nil,
		"parent":       ItemID(4),
		"owner":        session.SessionID(11),
		"dependencies": beforeDeps,
	}
	afterValues := map[string]any{
		"title":        "new title",
		"issue":        42,
		"parent":       nil,
		"owner":        session.SessionID(12),
		"dependencies": afterDeps,
	}
	before, err := encodeFieldValues(beforeValues)
	if err != nil {
		t.Fatalf("encodeFieldValues(before): %v", err)
	}
	after, err := encodeFieldValues(afterValues)
	if err != nil {
		t.Fatalf("encodeFieldValues(after): %v", err)
	}
	value := ItemUpdatedData{
		Fields: []string{"title", "issue", "parent", "owner", "dependencies"},
		Before: before,
		After:  after,
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	wantKeys := []string{"after", "before", "fields"}
	if got := historyObjectKeys(t, data); !slices.Equal(got, wantKeys) {
		t.Errorf("keys = %v, want %v", got, wantKeys)
	}
	var decoded ItemUpdatedData
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !slices.Equal(decoded.Fields, value.Fields) {
		t.Errorf("fields = %v, want %v", decoded.Fields, value.Fields)
	}
	for _, field := range value.Fields {
		for _, pair := range []struct {
			name string
			got  map[string]json.RawMessage
			want map[string]json.RawMessage
		}{
			{name: "before", got: decoded.Before, want: before},
			{name: "after", got: decoded.After, want: after},
		} {
			gotRaw, ok := pair.got[field]
			if !ok {
				t.Fatalf("%s is missing field %q", pair.name, field)
			}
			wantRaw, ok := pair.want[field]
			if !ok {
				t.Fatalf("test setup: %s is missing field %q", pair.name, field)
			}
			got, want := historyJSONValue(t, gotRaw), historyJSONValue(t, wantRaw)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s[%s] = %#v, want %#v", pair.name, field, got, want)
			}
		}
	}
	if got := string(decoded.Before["issue"]); got != "null" {
		t.Errorf("before issue = %s, want null", got)
	}
	if got := string(decoded.Before["dependencies"]); got != "[]" {
		t.Errorf("before dependencies = %s, want []", got)
	}
	if got := string(decoded.After["parent"]); got != "null" {
		t.Errorf("after parent = %s, want null", got)
	}
	var gotDeps []DependencySnapshot
	if err := json.Unmarshal(decoded.After["dependencies"], &gotDeps); err != nil {
		t.Fatalf("json.Unmarshal after dependencies: %v", err)
	}
	if !slices.Equal(gotDeps, afterDeps) {
		t.Errorf("after dependencies = %#v, want %#v", gotDeps, afterDeps)
	}

	t.Run("empty maps", func(t *testing.T) {
		data, err := json.Marshal(ItemUpdatedData{
			Fields: []string{},
			Before: map[string]json.RawMessage{},
			After:  map[string]json.RawMessage{},
		})
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		for _, key := range []string{"before", "after"} {
			if got := string(raw[key]); got != "{}" {
				t.Errorf("%s = %s, want {}", key, got)
			}
		}
	})
}

// TestHistoryEncodeFieldValues checks field values encode to their JSON forms, including null and [].
func TestHistoryEncodeFieldValues(t *testing.T) {
	deps := []DependencySnapshot{
		{On: 5, Until: EventCompleted, Blocks: StepStart, Reason: "wait"},
	}
	want := map[string]any{
		"title":              "title",
		"issue":              12,
		"parent":             nil,
		"owner":              session.SessionID(8),
		"dependencies":       deps,
		"empty_dependencies": []DependencySnapshot{},
	}
	got, err := encodeFieldValues(want)
	if err != nil {
		t.Fatalf("encodeFieldValues: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("encoded %d fields, want %d", len(got), len(want))
	}
	for field, wantValue := range want {
		raw, ok := got[field]
		if !ok {
			t.Fatalf("field %q is missing", field)
		}
		if g, w := historyJSONValue(t, raw), historyJSONOf(t, wantValue); !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %#v, want %#v", field, g, w)
		}
	}
	if got := string(got["parent"]); got != "null" {
		t.Errorf("parent = %s, want null", got)
	}
	if got := string(got["empty_dependencies"]); got != "[]" {
		t.Errorf("empty_dependencies = %s, want []", got)
	}
}

// TestHistoryEncodeFieldValueError checks unsupported values fail to encode and the error names the field.
func TestHistoryEncodeFieldValueError(t *testing.T) {
	if _, err := encodeFieldValue(func() {}); err == nil {
		t.Fatal("encodeFieldValue accepted an unsupported value")
	}
	_, err := encodeFieldValues(map[string]any{"title": make(chan int)})
	if err == nil {
		t.Fatal("encodeFieldValues accepted an unsupported value")
	}
	if !strings.Contains(err.Error(), "title") {
		t.Errorf("error = %q, want it to name the field", err)
	}
}
