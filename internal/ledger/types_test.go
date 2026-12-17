package ledger

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// TestChangeCorrectedKindLiterals checks the ledger_changes kinds for corrections keep their contract values.
func TestChangeCorrectedKindLiterals(t *testing.T) {
	t.Parallel()
	if ChangeEventCorrected != "event-corrected" {
		t.Errorf("ChangeEventCorrected = %q, want event-corrected", ChangeEventCorrected)
	}
	if ChangeDecisionCorrected != "decision-corrected" {
		t.Errorf("ChangeDecisionCorrected = %q, want decision-corrected", ChangeDecisionCorrected)
	}
}

// TestChangeDataJSONKeys checks the JSON keys of each change data struct and that values round-trip.
func TestChangeDataJSONKeys(t *testing.T) {
	cases := []struct {
		name     string
		value    any
		target   any
		wantKeys []string
	}{
		{
			name:     "EventData",
			value:    EventData{Event: EventCreated, Backfilled: true},
			target:   &EventData{},
			wantKeys: []string{"backfilled", "event"},
		},
		{
			name:     "EventDeletedData",
			value:    EventDeletedData{Event: EventReturned},
			target:   &EventDeletedData{},
			wantKeys: []string{"event"},
		},
		{
			name: "DependencyData",
			value: DependencyData{
				Step:          StepBoard,
				CausedByItem:  42,
				CausedByEvent: EventLanded,
				Deleted:       true,
			},
			target:   &DependencyData{},
			wantKeys: []string{"caused_by_event", "caused_by_item", "deleted", "step"},
		},
		{
			name:     "ItemUpdatedData",
			value:    ItemUpdatedData{Fields: []string{"title", "dependencies"}},
			target:   &ItemUpdatedData{},
			wantKeys: []string{"after", "before", "fields"},
		},
		{
			name:     "EventCorrectedData",
			value:    EventCorrectedData{Fields: []string{"reason", "base"}},
			target:   &EventCorrectedData{},
			wantKeys: []string{"fields"},
		},
		{
			name:     "DecisionCorrectedData",
			value:    DecisionCorrectedData{Fields: []string{"question", "choice"}},
			target:   &DecisionCorrectedData{},
			wantKeys: []string{"fields"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			gotKeys := make([]string, 0, len(fields))
			for key := range fields {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			if !slices.Equal(gotKeys, tc.wantKeys) {
				t.Errorf("keys = %v, want %v", gotKeys, tc.wantKeys)
			}
			if err := json.Unmarshal(data, tc.target); err != nil {
				t.Fatalf("json.Unmarshal into %T: %v", tc.target, err)
			}
			if got := reflect.ValueOf(tc.target).Elem().Interface(); !reflect.DeepEqual(got, tc.value) {
				t.Errorf("round trip = %#v, want %#v", got, tc.value)
			}
		})
	}
}

// TestChangeDataZeroJSON checks that the zero value of each change data struct
// keeps every JSON key that is not intentionally omitted, so adding omitempty
// to a field fails.
func TestChangeDataZeroJSON(t *testing.T) {
	cases := []struct {
		name     string
		value    any
		wantKeys []string
	}{
		{
			name:     "EventData",
			value:    EventData{},
			wantKeys: []string{"backfilled", "event"},
		},
		{
			name:     "EventDeletedData",
			value:    EventDeletedData{},
			wantKeys: []string{"event"},
		},
		{
			name:     "DependencyData",
			value:    DependencyData{},
			wantKeys: []string{"caused_by_item", "deleted", "step"},
		},
		{
			name:     "ItemUpdatedData",
			value:    ItemUpdatedData{},
			wantKeys: []string{"after", "before", "fields"},
		},
		{
			name:     "EventCorrectedData",
			value:    EventCorrectedData{},
			wantKeys: []string{"fields"},
		},
		{
			name:     "DecisionCorrectedData",
			value:    DecisionCorrectedData{},
			wantKeys: []string{"fields"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			gotKeys := make([]string, 0, len(fields))
			for key := range fields {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			if !slices.Equal(gotKeys, tc.wantKeys) {
				t.Errorf("keys = %v, want %v", gotKeys, tc.wantKeys)
			}
		})
	}
}

// TestDependencyDataOmitsEmptyCausedByEvent checks that caused_by_event is omitted when empty.
func TestDependencyDataOmitsEmptyCausedByEvent(t *testing.T) {
	data, err := json.Marshal(DependencyData{
		Step:         StepStart,
		CausedByItem: 7,
		Deleted:      false,
	})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if _, ok := fields["caused_by_event"]; ok {
		t.Errorf("caused_by_event is present in %s, want omitted", data)
	}
	gotKeys := make([]string, 0, len(fields))
	for key := range fields {
		gotKeys = append(gotKeys, key)
	}
	slices.Sort(gotKeys)
	wantKeys := []string{"caused_by_item", "deleted", "step"}
	if !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("keys = %v, want %v", gotKeys, wantKeys)
	}
}
