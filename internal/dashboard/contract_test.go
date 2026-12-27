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
	"github.com/wangzw/devflow/internal/reconcile"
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
					contractCheckBlocked(t, path, unit.Blocked)
				}
				if task.TotalUnits != len(task.AllUnits) {
					t.Errorf("%s: task %d total_units = %d, want len(all_units) %d",
						path, task.Item.ID, task.TotalUnits, len(task.AllUnits))
				}
				landed := 0
				for i, unit := range task.AllUnits {
					contractCheckWaits(t, path, "unit", unit.Waits)
					contractCheckBlocked(t, path, unit.Blocked)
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
				contractCheckBlocked(t, path, unit.Blocked)
			}
			for _, session := range got.Sessions {
				contractCheckWaits(t, path, "session", session.Waits)
				switch session.Wake {
				case "subscription", "peers", "ineffective", "none":
				default:
					t.Errorf("%s: session %q wake = %q, want subscription, peers, ineffective or none", path, session.Name, session.Wake)
				}
			}
			contractCheckSessionReadStateKeys(t, path, data)
			if got.ShelvedChanges == nil {
				t.Errorf("%s: shelved_changes is null, want an array", path)
			}
			for _, stat := range got.Stats {
				seen := make(map[string]bool, len(stat.Phases))
				for _, phase := range stat.Phases {
					if phase.Name == "" || phase.From == "" || phase.FromLabel == "" ||
						phase.To == "" || phase.ToLabel == "" {
						t.Errorf("%s: statistics phase %+v is missing transition fields", path, phase)
					}
					key := string(phase.Kind) + ":" + phase.Name
					if seen[key] {
						t.Errorf("%s: statistics repeats phase transition %q", path, key)
					}
					seen[key] = true
				}
			}
			for _, stat := range got.Stats {
				if len(stat.Windows.Day.Returned.Trend) != 1 || len(stat.Windows.Week.Returned.Trend) != 7 {
					t.Errorf("%s: statistics windows have %d and %d date buckets, want 1 and 7", path,
						len(stat.Windows.Day.Returned.Trend), len(stat.Windows.Week.Returned.Trend))
				}
			}
			contractCheckAnomalySummary(t, path, got.AnomalySummary)
			contractCheckDecisions(t, path, got.Decisions)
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

// TestContractStatsWindowsRoundTrip checks that the one and seven day windows
// of project statistics survive strict decoding and encoding unchanged.
func TestContractStatsWindowsRoundTrip(t *testing.T) {
	t.Parallel()

	resp := response{
		Stats: wireSlice[projectStats]{{
			Project: "example/app",
			Windows: statsWindows{
				Day: statsWindow{
					Returned: returnedStats{Count: 2, Trend: wireSlice[returnedTrendPoint]{{Date: "2026-12-17", Count: 2}}},
					Tokens: tokenStats{
						Sum: 5, Input: 5,
						Attribution: tokenAttributionStats{Attributed: 3, MainSessions: 1, UnlinkedSubagents: 1},
						Trend:       wireSlice[tokenTrendPoint]{{Date: "2026-12-17", Sum: 5, Input: 5}},
					},
				},
				Week: statsWindow{
					Returned: returnedStats{Count: 3, Trend: wireSlice[returnedTrendPoint]{{Date: "2026-12-16", Count: 3}}},
				},
			},
		}},
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	var decoded response
	if err = contractDecodeStrict(encoded, &decoded); err != nil {
		t.Fatalf("strict decode of windows response: %v", err)
	}
	if !reflect.DeepEqual(decoded.Stats[0].Windows.Day.Returned, resp.Stats[0].Windows.Day.Returned) ||
		decoded.Stats[0].Windows.Week.Returned.Count != 3 || decoded.Stats[0].Windows.Day.Tokens.Sum != 5 ||
		decoded.Stats[0].Windows.Day.Tokens.Attribution != resp.Stats[0].Windows.Day.Tokens.Attribution {
		t.Errorf("decoded windows = %+v, want the encoded windows", decoded.Stats[0].Windows)
	}
	roundTrip, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshaling decoded response: %v", err)
	}
	if string(roundTrip) != string(encoded) {
		t.Errorf("round trip = %s, want %s", roundTrip, encoded)
	}
}

func TestContractPhaseTransitionRoundTrip(t *testing.T) {
	t.Parallel()

	resp := response{
		Stats: wireSlice[projectStats]{{
			Project: "example/app",
			Phases: wireSlice[phaseStats]{
				{
					Kind: ledger.KindUnit, Name: "approved..boarded",
					From: ledger.EventApproved, FromLabel: "Approved",
					To: ledger.EventBoarded, ToLabel: "Boarded",
					MedianSeconds: 3600, Count: 1,
					Trend: wireSlice[phaseTrendPoint]{},
				},
				{
					Kind: ledger.KindUnit, Name: "approved..started",
					From: ledger.EventApproved, FromLabel: "Approved",
					To: ledger.EventStarted, ToLabel: "In progress",
					MedianSeconds: 6, Count: 1,
					Trend: wireSlice[phaseTrendPoint]{},
				},
			},
			Returned: returnedStats{Trend: wireSlice[returnedTrendPoint]{}},
			CI:       ciStats{Trend: wireSlice[ciTrendPoint]{}},
			Tokens:   tokenStats{Trend: wireSlice[tokenTrendPoint]{}},
		}},
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	var decoded response
	if err = contractDecodeStrict(encoded, &decoded); err != nil {
		t.Fatalf("strict decode of phase response: %v", err)
	}
	if len(decoded.Stats) != 1 || len(decoded.Stats[0].Phases) != 2 {
		t.Fatalf("decoded stats = %+v, want 1 project with 2 phases", decoded.Stats)
	}
	phases := decoded.Stats[0].Phases
	if phases[0].From != ledger.EventApproved || phases[1].From != ledger.EventApproved {
		t.Errorf("shared from = %q, %q, want Both approved", phases[0].From, phases[1].From)
	}
	if phases[0].Name != "approved..boarded" || phases[1].Name != "approved..started" ||
		phases[0].To != ledger.EventBoarded || phases[1].To != ledger.EventStarted ||
		phases[0].ToLabel != "Boarded" || phases[1].ToLabel != "In progress" {
		t.Errorf("decoded phases = %+v, want distinct transitions", phases)
	}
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
		t.Errorf("phase transition content changed after round-trip: %s", diff)
	}
}

func TestContractLegacyPhaseDecode(t *testing.T) {
	t.Parallel()

	const legacy = `{
  "stats": [{
    "project": "example/app",
    "phases": [{
      "kind": "unit", "from": "started", "from_label": "In progress",
      "median_seconds": 60, "count": 1, "trend": []
    }]
  }]
}`
	var decoded response
	if err := contractDecodeStrict([]byte(legacy), &decoded); err != nil {
		t.Fatalf("strict decode of legacy phase: %v", err)
	}
	if len(decoded.Stats) != 1 || len(decoded.Stats[0].Phases) != 1 {
		t.Fatalf("decoded stats = %+v, want one legacy phase", decoded.Stats)
	}
	phase := decoded.Stats[0].Phases[0]
	if phase.Kind != ledger.KindUnit || phase.From != ledger.EventStarted || phase.FromLabel != "In progress" ||
		phase.MedianSeconds != 60 || phase.Count != 1 {
		t.Errorf("legacy phase = %+v, want from fields preserved", phase)
	}
	if phase.Name != "" || phase.To != "" || phase.ToLabel != "" {
		t.Errorf("legacy phase transition fields = %q/%q/%q, want empty", phase.Name, phase.To, phase.ToLabel)
	}
	if decoded.Stats[0].Outcomes.UnitsLanded != 0 || decoded.Stats[0].Outcomes.UnitsCompleted != 0 ||
		decoded.Stats[0].Outcomes.WorkItemsCompleted != 0 || decoded.Stats[0].Outcomes.TasksCompleted != 0 ||
		decoded.Stats[0].Outcomes.Trend != nil {
		t.Errorf("legacy outcomes = %+v, want zero stats with nil trend", decoded.Stats[0].Outcomes)
	}
}

// TestContractOutcomesRoundTrip checks strict decoding and round-trip
// serialization of outcome totals and trend points.
func TestContractOutcomesRoundTrip(t *testing.T) {
	t.Parallel()

	resp := response{
		Stats: wireSlice[projectStats]{{
			Project: "example/app",
			Phases:  wireSlice[phaseStats]{},
			Returned: returnedStats{
				Trend: wireSlice[returnedTrendPoint]{},
			},
			CI:     ciStats{Trend: wireSlice[ciTrendPoint]{}},
			Tokens: tokenStats{Trend: wireSlice[tokenTrendPoint]{}},
			Outcomes: outcomeStats{
				UnitsLanded:        2,
				UnitsCompleted:     1,
				WorkItemsCompleted: 3,
				TasksCompleted:     4,
				Trend: wireSlice[outcomeTrendPoint]{
					{Date: "2026-11-18", UnitsLanded: 1, UnitsCompleted: 0, WorkItemsCompleted: 0, TasksCompleted: 0},
					{Date: "2026-12-17", UnitsLanded: 1, UnitsCompleted: 1, WorkItemsCompleted: 3, TasksCompleted: 4},
				},
			},
		}},
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	var decoded response
	if err = contractDecodeStrict(encoded, &decoded); err != nil {
		t.Fatalf("strict decode of outcome response: %v", err)
	}
	if len(decoded.Stats) != 1 {
		t.Fatalf("decoded stats = %+v, want one project", decoded.Stats)
	}
	got := decoded.Stats[0].Outcomes
	if got.UnitsLanded != 2 || got.UnitsCompleted != 1 || got.WorkItemsCompleted != 3 || got.TasksCompleted != 4 {
		t.Errorf("decoded outcomes = %+v, want totals 2/1/3/4", got)
	}
	if len(got.Trend) != 2 || got.Trend[0].Date != "2026-11-18" || got.Trend[1].Date != "2026-12-17" {
		t.Errorf("decoded outcome trend = %+v, want two dated points", got.Trend)
	}
	var sum outcomeTrendPoint
	for _, point := range got.Trend {
		sum.UnitsLanded += point.UnitsLanded
		sum.UnitsCompleted += point.UnitsCompleted
		sum.WorkItemsCompleted += point.WorkItemsCompleted
		sum.TasksCompleted += point.TasksCompleted
	}
	if sum.UnitsLanded != got.UnitsLanded || sum.UnitsCompleted != got.UnitsCompleted ||
		sum.WorkItemsCompleted != got.WorkItemsCompleted || sum.TasksCompleted != got.TasksCompleted {
		t.Errorf("outcome trend sums = %+v, want totals from %+v", sum, got)
	}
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
		t.Errorf("outcome stats content changed after round-trip: %s", diff)
	}
}

// TestContractMalformedOutcomesRejected checks strict decoding rejects
// malformed or unknown outcome fields.
func TestContractMalformedOutcomesRejected(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"wrong total type": `{"stats":[{"outcomes":{"units_landed":"three","units_completed":0,"work_items_completed":0,"tasks_completed":0,"trend":[]}}]}`,
		"unknown field":    `{"stats":[{"outcomes":{"units_landed":0,"units_completed":0,"work_items_completed":0,"tasks_completed":0,"trend":[],"withdrawn":1}}]}`,
		"wrong trend type": `{"stats":[{"outcomes":{"units_landed":0,"units_completed":0,"work_items_completed":0,"tasks_completed":0,"trend":{}}}]}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			var decoded response
			if err := contractDecodeStrict([]byte(payload), &decoded); err == nil {
				t.Errorf("strict decode of %s succeeded, want error", name)
			}
		})
	}
}

// TestContractLegacyStatsWithoutOutcomes checks a stats payload from a server
// without outcomes decodes strictly with empty outcomes.
func TestContractLegacyStatsWithoutOutcomes(t *testing.T) {
	t.Parallel()

	const legacy = `{
  "stats": [{
    "project": "example/app",
    "phases": [],
    "returned": {"count": 1, "trend": [{"date": "2026-12-16", "count": 1}]},
    "ci": {"median_seconds": null, "count": 0, "trend": []},
    "tokens": {"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
               "trend": [{"date": "2026-12-16", "sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0}]},
    "reported_content": {"required": 1, "missing": 0, "mismatched": 0, "corrected": 0}
  }]
}`
	var decoded response
	if err := contractDecodeStrict([]byte(legacy), &decoded); err != nil {
		t.Fatalf("strict decode of legacy stats: %v", err)
	}
	if len(decoded.Stats) != 1 {
		t.Fatalf("decoded stats = %+v, want one project", decoded.Stats)
	}
	stat := decoded.Stats[0]
	if stat.Project != "example/app" || stat.Returned.Count != 1 ||
		len(stat.Returned.Trend) != 1 || stat.ReportedContent.Required != 1 {
		t.Errorf("legacy stats fields = %+v, want preserved values", stat)
	}
	if stat.Tokens.Attribution != (tokenAttributionStats{}) {
		t.Errorf("legacy tokens attribution = %+v, want zeros", stat.Tokens.Attribution)
	}
	if stat.Outcomes.UnitsLanded != 0 || stat.Outcomes.UnitsCompleted != 0 ||
		stat.Outcomes.WorkItemsCompleted != 0 || stat.Outcomes.TasksCompleted != 0 ||
		stat.Outcomes.Trend != nil {
		t.Errorf("legacy outcomes = %+v, want zero stats with nil trend", stat.Outcomes)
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

func contractCheckAnomalySummary(t *testing.T, path string, summary anomalySummary) {
	t.Helper()
	checkKinds := func(scope string, kinds wireSlice[reconcile.Kind]) {
		for i := 1; i < len(kinds); i++ {
			if kinds[i] <= kinds[i-1] {
				t.Errorf("%s: anomaly summary %s kinds %v are not strictly ascending", path, scope, kinds)
				return
			}
		}
	}
	checkReasons := func(scope string, reasons wireSlice[anomalyReasonSummary]) {
		for i := 1; i < len(reasons); i++ {
			prev, cur := reasons[i-1], reasons[i]
			if cur.Dismissed > prev.Dismissed || (cur.Dismissed == prev.Dismissed && cur.Reason <= prev.Reason) {
				t.Errorf("%s: anomaly summary %s reasons are not ordered by dismissed descending then reason: %+v", path, scope, reasons)
				return
			}
		}
		for _, reason := range reasons {
			checkKinds(scope+" reason "+reason.Reason, reason.Kinds)
		}
	}
	for name, window := range map[string]anomalyWindow{
		"1d":  summary.Windows.Days1,
		"7d":  summary.Windows.Days7,
		"30d": summary.Windows.Days30,
	} {
		for i := 1; i < len(window.ByKind); i++ {
			if window.ByKind[i].Kind <= window.ByKind[i-1].Kind {
				t.Errorf("%s: anomaly summary %s by_kind %v is not sorted by kind", path, name, window.ByKind)
				break
			}
		}
		checkReasons(name, window.TopDismissReasons)
	}
	for i := 1; i < len(summary.ImprovementSignals); i++ {
		prev, cur := summary.ImprovementSignals[i-1], summary.ImprovementSignals[i]
		if cur.Dismissed > prev.Dismissed || (cur.Dismissed == prev.Dismissed && cur.Reason <= prev.Reason) {
			t.Errorf("%s: anomaly summary improvement signals are not ordered: %+v", path, summary.ImprovementSignals)
			break
		}
	}
	for _, signal := range summary.ImprovementSignals {
		checkKinds("improvement signal "+signal.Reason, signal.Kinds)
	}
	for i := 1; i < len(summary.ActiveDetails); i++ {
		if summary.ActiveDetails[i].ID <= summary.ActiveDetails[i-1].ID {
			t.Errorf("%s: anomaly summary active_details are not ascending by id: %+v", path, summary.ActiveDetails)
			break
		}
	}
}

func contractCheckDecisions(t *testing.T, path string, decisions []decisionEntry) {
	t.Helper()
	for _, decision := range decisions {
		switch decision.Category {
		case decisionCategoryUser, decisionCategoryAgent, decisionCategoryAnomalyDismissal:
		default:
			t.Errorf("%s: decision %d category %q is not user, agent or anomaly_dismissal", path, decision.ID, decision.Category)
		}
		if decision.DismissAnomalyIDs == nil {
			t.Errorf("%s: decision %d dismiss_anomaly_ids is null", path, decision.ID)
		}
		for i := 1; i < len(decision.DismissAnomalyIDs); i++ {
			if decision.DismissAnomalyIDs[i] <= decision.DismissAnomalyIDs[i-1] {
				t.Errorf("%s: decision %d dismiss_anomaly_ids %v are not strictly ascending",
					path, decision.ID, decision.DismissAnomalyIDs)
				break
			}
		}
	}
}

func contractCheckSessionReadStateKeys(t *testing.T, path string, data []byte) {
	t.Helper()
	var raw struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("%s: decoding raw sessions: %v", path, err)
	}
	for i, session := range raw.Sessions {
		for _, key := range []string{"unread", "oldest_unread_at", "oldest_unoffered_at"} {
			if _, ok := session[key]; !ok {
				t.Errorf("%s: session %d missing required key %q", path, i, key)
			}
		}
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

func contractCheckBlocked(t *testing.T, path string, entries []blockedEntry) {
	t.Helper()
	for i, entry := range entries {
		switch entry.Kind {
		case blockedKindDependency:
			if entry.Item == nil {
				t.Errorf("%s: blocked[%d] dependency has no item", path, i)
			}
			if entry.Until == nil {
				t.Errorf("%s: blocked[%d] dependency has no until", path, i)
				continue
			}
			switch *entry.Until {
			case ledger.EventStarted, ledger.EventSubmitted, ledger.EventApproved,
				ledger.EventBoarded, ledger.EventLanded, ledger.EventCompleted:
			default:
				t.Errorf("%s: blocked[%d] until = %q, want a dependency event", path, i, *entry.Until)
			}
		case blockedKindPending:
			if entry.Item != nil || entry.Until != nil {
				t.Errorf("%s: blocked[%d] pending has item %+v or until %v, want both null", path, i, entry.Item, entry.Until)
			}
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
