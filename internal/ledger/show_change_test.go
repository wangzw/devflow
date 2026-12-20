package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func showChangeRawEvent(t *testing.T, raw json.RawMessage, id EventID) map[string]json.RawMessage {
	t.Helper()
	root := showObject(t, raw)
	for _, eventRaw := range showArray(t, root["events"]) {
		eventMap := showObject(t, eventRaw)
		if string(eventMap["id"]) == strconv.FormatInt(int64(id), 10) {
			return eventMap
		}
	}
	t.Fatalf("event %d missing from raw show events %s", id, root["events"])
	return nil
}

func showChangeDecodedEvent(t *testing.T, out ledgerShowOutput, id EventID) ledgerEvent {
	t.Helper()
	for _, event := range out.Events {
		if event.ID == int64(id) {
			return event
		}
	}
	t.Fatalf("event %d missing from show events %+v", id, out.Events)
	return ledgerEvent{}
}

func showChangeAssertMapKeys(t *testing.T, label string, object map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(object))
	for key := range object {
		got = append(got, key)
	}
	slices.Sort(got)
	expected := slices.Clone(want)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Errorf("%s keys = %v, want %v", label, got, expected)
	}
}

func showChangeRequireEventOrder(t *testing.T, e *showEnv, unit ItemID, raw json.RawMessage) {
	t.Helper()
	var rows []eventRow
	if err := e.f.db.Where("item_id = ?", unit).Order("position ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading event rows: %v", err)
	}
	want := make([]int64, len(rows))
	for i, row := range rows {
		want[i] = int64(row.ID)
	}
	root := showObject(t, raw)
	rawEvents := showArray(t, root["events"])
	got := make([]int64, len(rawEvents))
	for i, eventRaw := range rawEvents {
		var id int64
		if err := json.Unmarshal(showObject(t, eventRaw)["id"], &id); err != nil {
			t.Fatalf("decoding event id: %v", err)
		}
		got[i] = id
	}
	if !slices.Equal(got, want) {
		t.Errorf("show event order = %v, want %v", got, want)
	}
}

// TestShowChangeStatesAndMissingRows checks ledger.show event change output:
// ready change identities expose all fields, other states expose only state,
// and events without an identity or without an identity row write no change.
func TestShowChangeStatesAndMissingRows(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	ready := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c-ready", Base: "b-ready"})
	pending := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c-pending", Base: "b-pending"})
	unavailable := e.event("engineer-1", newEvent{Item: unit, Event: EventApproved, Commit: "c-unavailable"})
	noCommits := e.event("engineer-1", newEvent{Item: unit, Event: EventBoarded, Commit: "c-none"})
	legacy := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c-legacy", Base: "b-legacy"})
	legacyApproved := e.event("engineer-1", newEvent{Item: unit, Event: EventApproved, Commit: "c-legacy-approved"})
	other := e.event("engineer-1", newEvent{Item: unit, Event: EventReturned, Note: "returned"})
	deleted := e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c-deleted", Base: "b-deleted"})
	e.deleteEvent(deleted, "engineer-1", "mistake")
	for _, id := range []EventID{legacy, legacyApproved} {
		if err := e.f.db.Where("event_id = ?", id).Delete(&eventChangeRow{}).Error; err != nil {
			t.Fatalf("deleting legacy event change row %d: %v", id, err)
		}
	}

	readyRow := eventChangeRow{
		State:        ChangeReady,
		Base:         "b-ready",
		Tip:          "c-ready",
		Version:      1,
		Rules:        "strict-tree-delta-v1",
		ObjectFormat: "sha1",
		Digest:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Files:        3,
	}
	changeTestRow(t, e.f.db, ready, readyRow)
	noisy := func(state ChangeState) eventChangeRow {
		row := readyRow
		row.State = state
		row.Base = "noisy"
		row.Tip = "noisy"
		row.Files = 99
		return row
	}
	changeTestRow(t, e.f.db, pending, noisy(ChangePending))
	changeTestRow(t, e.f.db, unavailable, noisy(ChangeUnavailable))
	changeTestRow(t, e.f.db, noCommits, noisy(ChangeNoCommits))
	changeTestRow(t, e.f.db, other, readyRow)
	changeTestRow(t, e.f.db, deleted, readyRow)

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	out := showDecode(t, raw)
	showChangeRequireEventOrder(t, e, unit, raw)

	readyEvent := showChangeDecodedEvent(t, out, ready)
	if readyEvent.Size == nil || readyEvent.Size.State != SizePending {
		t.Errorf("ready event size = %+v, want preserved pending size", readyEvent.Size)
	}
	readyChange := readyEvent.Change
	if readyChange == nil {
		t.Fatal("ready event change is nil")
	}
	if readyChange.State != ChangeReady ||
		readyChange.Base == nil || *readyChange.Base != readyRow.Base ||
		readyChange.Tip == nil || *readyChange.Tip != readyRow.Tip ||
		readyChange.Version == nil || *readyChange.Version != readyRow.Version ||
		readyChange.Rules == nil || *readyChange.Rules != readyRow.Rules ||
		readyChange.ObjectFormat == nil || *readyChange.ObjectFormat != readyRow.ObjectFormat ||
		readyChange.Digest == nil || *readyChange.Digest != readyRow.Digest ||
		readyChange.Files == nil || *readyChange.Files != readyRow.Files {
		t.Errorf("ready change = %+v, want all fields from %+v", readyChange, readyRow)
	}
	readyRaw := showChangeRawEvent(t, raw, ready)
	showChangeAssertMapKeys(t, "ready event", readyRaw, eventKeys(true, true)...)
	showAssertKeys(t, "ready change", readyRaw["change"],
		"state", "base", "tip", "version", "rules", "object_format", "digest", "files")
	var readyRawChange struct {
		State        string `json:"state"`
		Base         string `json:"base"`
		Tip          string `json:"tip"`
		Version      int    `json:"version"`
		Rules        string `json:"rules"`
		ObjectFormat string `json:"object_format"`
		Digest       string `json:"digest"`
		Files        int    `json:"files"`
	}
	if err := json.Unmarshal(readyRaw["change"], &readyRawChange); err != nil {
		t.Fatalf("decoding ready change: %v", err)
	}
	if readyRawChange.State != string(ChangeReady) ||
		readyRawChange.Base != readyRow.Base ||
		readyRawChange.Tip != readyRow.Tip ||
		readyRawChange.Version != readyRow.Version ||
		readyRawChange.Rules != readyRow.Rules ||
		readyRawChange.ObjectFormat != readyRow.ObjectFormat ||
		readyRawChange.Digest != readyRow.Digest ||
		readyRawChange.Files != readyRow.Files {
		t.Errorf("raw ready change = %+v, want %+v", readyRawChange, readyRow)
	}
	if _, ok := readyRaw["size"]; !ok {
		t.Error("ready event lost its size field")
	}

	for _, tc := range []struct {
		name    string
		id      EventID
		state   ChangeState
		hasSize bool
	}{
		{"pending", pending, ChangePending, true},
		{"unavailable", unavailable, ChangeUnavailable, false},
		{"no-commits", noCommits, ChangeNoCommits, false},
	} {
		event := showChangeDecodedEvent(t, out, tc.id)
		if event.Change == nil {
			t.Errorf("%s event change is nil", tc.name)
			continue
		}
		if event.Change.State != tc.state || event.Change.Base != nil || event.Change.Tip != nil ||
			event.Change.Version != nil || event.Change.Rules != nil ||
			event.Change.ObjectFormat != nil || event.Change.Digest != nil || event.Change.Files != nil {
			t.Errorf("%s decoded change = %+v, want only state %q", tc.name, event.Change, tc.state)
		}
		rawEvent := showChangeRawEvent(t, raw, tc.id)
		showChangeAssertMapKeys(t, tc.name+" event", rawEvent, eventKeys(tc.hasSize, true)...)
		showAssertKeys(t, tc.name+" change", rawEvent["change"], "state")
		var state string
		if err := json.Unmarshal(showObject(t, rawEvent["change"])["state"], &state); err != nil {
			t.Fatalf("decoding %s state: %v", tc.name, err)
		}
		if state != string(tc.state) {
			t.Errorf("%s state = %q, want %q", tc.name, state, tc.state)
		}
	}

	for _, tc := range []struct {
		name    string
		id      EventID
		hasSize bool
	}{
		{"legacy submitted", legacy, true},
		{"legacy approved", legacyApproved, false},
		{"other event kind", other, false},
		{"deleted event", deleted, false},
	} {
		event := showChangeDecodedEvent(t, out, tc.id)
		if event.Change != nil {
			t.Errorf("%s decoded change = %+v, want nil", tc.name, event.Change)
		}
		rawEvent := showChangeRawEvent(t, raw, tc.id)
		if got, ok := rawEvent["change"]; ok {
			t.Errorf("%s raw event writes change: %s", tc.name, got)
		}
		showChangeAssertMapKeys(t, tc.name+" event", rawEvent, eventKeys(tc.hasSize, false)...)
	}

	overviewRaw := e.rawOK("engineer-1", map[string]string{})
	overview := showDecode(t, overviewRaw)
	found := false
	for _, item := range overview.Items {
		if item.ID == int64(unit) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("project overview missing unit %d: %+v", unit, overview.Items)
	}
	if len(overview.Events) != 0 {
		t.Errorf("project overview events = %+v, want none", overview.Events)
	}
}

func eventKeys(hasSize, hasChange bool) []string {
	keys := []string{
		"id", "at", "by", "event", "commit", "base", "branch", "assignee", "note",
		"reason", "causes", "occurred_at", "commit_at", "metrics", "corrections",
		"backfilled", "deleted",
	}
	if hasSize {
		keys = append(keys, "size")
	}
	if hasChange {
		keys = append(keys, "change")
	}
	return keys
}

// TestShowChangeReadFailure checks a failed identity read fails ledger.show.
func TestShowChangeReadFailure(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	unit := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit"})[0]
	e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1", Base: "b1"})

	var fired atomic.Bool
	const callbackName = "ledger-test-fail-event-changes-read"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "event_changes" {
			fired.Store(true)
			tx.AddError(errors.New("event_changes read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering event_changes read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing event_changes read failure: %v", err)
		}
	})

	res := e.call("engineer-1", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	if !fired.Load() {
		t.Fatal("event_changes read failure did not fire")
	}
	if res.Status != http.StatusInternalServerError || res.Code != apperr.Internal {
		t.Fatalf("ledger.show status = %d code = %q body = %s, want internal error",
			res.Status, res.Code, res.Body)
	}
}

// TestShowChangeOpenAPI checks the ledger_show OpenAPI schema matches the change
// output shape and its required and optional fields.
func TestShowChangeOpenAPI(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("openapi", "ledger_show.json"))
	if err != nil {
		t.Fatalf("reading ledger_show.json: %v", err)
	}
	if !bytes.Equal(raw, ledgerShowDocument) {
		t.Error("embedded ledger_show document differs from openapi/ledger_show.json")
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decoding ledger_show.json: %v", err)
	}
	eventSchema, ok := doc.Components.Schemas["ledgerEvent"]
	if !ok {
		t.Fatal("ledger_show.json lacks ledgerEvent schema")
	}
	changeProp, ok := eventSchema.Properties["change"]
	if !ok {
		t.Fatal("ledgerEvent has no change property")
	}
	if ref, _ := changeProp["$ref"].(string); ref != "#/components/schemas/ledgerChange" {
		t.Errorf("ledgerEvent.change ref = %q, want ledgerChange", ref)
	}
	if desc, _ := changeProp["description"].(string); desc == "" {
		t.Error("ledgerEvent.change has no description")
	}
	if slices.Contains(eventSchema.Required, "change") {
		t.Error("ledgerEvent requires change, but events without identity rows omit it")
	}

	changeSchema, ok := doc.Components.Schemas["ledgerChange"]
	if !ok {
		t.Fatal("ledger_show.json lacks ledgerChange schema")
	}
	wantKeys := []string{"base", "digest", "files", "object_format", "rules", "state", "tip", "version"}
	gotKeys := make([]string, 0, len(changeSchema.Properties))
	for name := range changeSchema.Properties {
		gotKeys = append(gotKeys, name)
	}
	slices.Sort(gotKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("ledgerChange properties = %v, want %v", gotKeys, wantKeys)
	}
	if !slices.Equal(changeSchema.Required, []string{"state"}) {
		t.Errorf("ledgerChange required = %v, want [state]", changeSchema.Required)
	}
	wantTypes := map[string]string{
		"state": "string", "base": "string", "tip": "string", "version": "integer",
		"rules": "string", "object_format": "string", "digest": "string", "files": "integer",
	}
	for name, prop := range changeSchema.Properties {
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("ledgerChange.%s has no description", name)
		}
		if typ, _ := prop["type"].(string); typ != wantTypes[name] {
			t.Errorf("ledgerChange.%s type = %v, want %s", name, prop["type"], wantTypes[name])
		}
	}

	readyChange := Change{
		State: ChangeReady, Base: "b", Tip: "t", Version: 1, Rules: "strict-tree-delta-v1",
		ObjectFormat: "sha1", Digest: "digest", Files: 0,
	}
	readyRaw, err := json.Marshal(showLedgerChange(readyChange))
	if err != nil {
		t.Fatalf("marshaling ready change: %v", err)
	}
	showAssertKeys(t, "ready change output", readyRaw, wantKeys...)
	nonReady := Change{State: ChangePending, Base: "b", Tip: "t", Version: 1, Files: 2}
	nonReadyRaw, err := json.Marshal(showLedgerChange(nonReady))
	if err != nil {
		t.Fatalf("marshaling non-ready change: %v", err)
	}
	showAssertKeys(t, "non-ready change output", nonReadyRaw, "state")
	if got := showLedgerChange(Change{}); got != nil {
		t.Errorf("empty change output = %+v, want nil", got)
	}
}
