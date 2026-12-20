package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// TestContractPageSamples checks that every page sample decodes strictly into
// response, serializes back to the same JSON content, and lists decisions
// newest first.
func TestContractPageSamples(t *testing.T) {
	t.Parallel()

	dir := filepath.Join("testdata", "page")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading page sample directory: %v", err)
	}
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		checked++
		path := filepath.Join(dir, entry.Name())
		t.Run(entry.Name(), func(t *testing.T) {
			t.Parallel()

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%s: reading sample: %v", path, err)
			}
			var got response
			if decodeErr := contractDecodeStrict(data, &got); decodeErr != nil {
				t.Errorf("%s: strict decode into response type failed: %v", path, decodeErr)
				return
			}
			for i := 1; i < len(got.Decisions); i++ {
				if got.Decisions[i].At.After(got.Decisions[i-1].At) {
					t.Errorf("%s: decision %d at %s is newer than preceding decision %d at %s",
						path, got.Decisions[i].ID, got.Decisions[i].At, got.Decisions[i-1].ID, got.Decisions[i-1].At)
				}
			}
			for _, task := range got.Active.Tasks {
				contractCheckWaits(t, path, "task", task.Waits)
				for _, unit := range task.Units {
					contractCheckWaits(t, path, "unit", unit.Waits)
				}
				if task.TotalUnits != len(task.AllUnits) {
					t.Errorf("%s: task %d total_units = %d, want len(all_units) %d",
						path, task.Item.ID, task.TotalUnits, len(task.AllUnits))
				}
				landed := 0
				for i, unit := range task.AllUnits {
					contractCheckWaits(t, path, "unit", unit.Waits)
					if unit.Item.Status == "Landed" {
						landed++
					}
					if i > 0 {
						prev := task.AllUnits[i-1]
						if prev.Project > unit.Project ||
							(prev.Project == unit.Project && prev.Item.ID > unit.Item.ID) {
							t.Errorf("%s: task %d all_units out of order at %d: %s/%d after %s/%d",
								path, task.Item.ID, i, unit.Project, unit.Item.ID, prev.Project, prev.Item.ID)
						}
					}
				}
				if task.LandedUnits != landed {
					t.Errorf("%s: task %d landed_units = %d, want %d from all_units",
						path, task.Item.ID, task.LandedUnits, landed)
				}
			}
			for _, unit := range got.Active.Units {
				contractCheckWaits(t, path, "unit", unit.Waits)
			}
			for _, session := range got.Sessions {
				contractCheckWaits(t, path, "session", session.Waits)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("%s: marshaling response: %v", path, err)
			}
			wantValue, err := contractDecodeJSON(data)
			if err != nil {
				t.Fatalf("%s: decoding original sample: %v", path, err)
			}
			gotValue, err := contractDecodeJSON(encoded)
			if err != nil {
				t.Fatalf("%s: decoding marshaled result: %v", path, err)
			}
			if diff := contractJSONDiff(wantValue, gotValue, "$"); diff != "" {
				t.Errorf("%s: content changed after marshaling: %s", path, diff)
			}
		})
	}
	if checked == 0 {
		t.Fatalf("no page samples in %s", dir)
	}
}

func TestContractFinishedTaskRoundTrip(t *testing.T) {
	t.Parallel()

	endedAt := time.Date(2026, 12, 16, 15, 45, 0, 0, time.UTC)
	task := itemView{
		ID: 9, Kind: ledger.KindTask, Title: "task", Issue: wirePtr("example/app#9"), Status: "In progress",
	}
	resp := response{
		Finished: wireSlice[finishedEntry]{
			{
				Project: "example/app",
				Item: itemView{
					ID: 11, Kind: ledger.KindUnit, Title: "unit", Issue: wirePtr("example/app#11"), Status: "Landed",
				},
				EndedAt: endedAt,
				Task:    &task,
			},
			{
				Project: "example/app",
				Item: itemView{
					ID: 30, Kind: ledger.KindTask, Title: "finished task", Issue: wirePtr("example/app#30"), Status: "Completed",
				},
				EndedAt: endedAt.Add(-time.Hour),
				Task:    nil,
			},
		},
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	if !strings.Contains(string(encoded), `"task":null`) {
		t.Errorf("marshaled finished task entry missing explicit null: %s", encoded)
	}
	var decoded response
	if err = contractDecodeStrict(encoded, &decoded); err != nil {
		t.Fatalf("strict decode of finished task response: %v", err)
	}
	if len(decoded.Finished) != 2 || decoded.Finished[0].Task == nil || decoded.Finished[1].Task != nil {
		t.Fatalf("decoded finished tasks = %+v, want non-nil then nil", decoded.Finished)
	}
	dataAssertItem(t, "decoded finished task", *decoded.Finished[0].Task, task)
	roundTrip, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshaling decoded response: %v", err)
	}
	wantValue, err := contractDecodeJSON(encoded)
	if err != nil {
		t.Fatalf("decoding original JSON: %v", err)
	}
	gotValue, err := contractDecodeJSON(roundTrip)
	if err != nil {
		t.Fatalf("decoding round-trip JSON: %v", err)
	}
	if diff := contractJSONDiff(wantValue, gotValue, "$"); diff != "" {
		t.Errorf("finished task content changed after round-trip: %s", diff)
	}
}

func contractCheckWaits(t *testing.T, path, owner string, entries []waitEntry) {
	t.Helper()
	seen := make(map[ledger.WaitID]bool, len(entries))
	for i, entry := range entries {
		if entry.ID == 0 || entry.Project == "" || entry.Kind == "" || entry.Reason == "" || entry.StartedAt.IsZero() {
			t.Errorf("%s: %s wait %d is missing required fields: %+v", path, owner, entry.ID, entry)
		}
		if seen[entry.ID] {
			t.Errorf("%s: %s repeats wait id %d", path, owner, entry.ID)
		}
		seen[entry.ID] = true
		if i > 0 && entry.ID < entries[i-1].ID {
			t.Errorf("%s: %s wait %d is out of id order after %d", path, owner, entry.ID, entries[i-1].ID)
		}
	}
}

func contractDecodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing content after JSON value")
		}
		return err
	}
	return nil
}

func contractDecodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func contractJSONDiff(want, got any, path string) string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: type differs: was %s, marshaled %s", path, contractJSONValue(want), contractJSONValue(got))
		}
		keys := make([]string, 0, len(w)+len(g))
		seen := make(map[string]bool, len(w)+len(g))
		for key := range w {
			keys = append(keys, key)
			seen[key] = true
		}
		for key := range g {
			if !seen[key] {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := path + "." + key
			wv, wok := w[key]
			gv, gok := g[key]
			if !wok {
				return fmt.Sprintf("%s: extra field with value %s", child, contractJSONValue(gv))
			}
			if !gok {
				return fmt.Sprintf("%s: missing field, was %s", child, contractJSONValue(wv))
			}
			if diff := contractJSONDiff(wv, gv, child); diff != "" {
				return diff
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Sprintf("%s: type differs: was %s, marshaled %s", path, contractJSONValue(want), contractJSONValue(got))
		}
		if len(w) != len(g) {
			return fmt.Sprintf("%s: length differs: was %d, marshaled %d", path, len(w), len(g))
		}
		for i := range w {
			if diff := contractJSONDiff(w[i], g[i], fmt.Sprintf("%s[%d]", path, i)); diff != "" {
				return diff
			}
		}
		return ""
	default:
		if !reflect.DeepEqual(want, got) {
			return fmt.Sprintf("%s: value differs: was %s, marshaled %s", path, contractJSONValue(want), contractJSONValue(got))
		}
		return ""
	}
}

func contractJSONValue(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(data)
}
