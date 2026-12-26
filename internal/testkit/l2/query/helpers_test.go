package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

const (
	appProject          = "example/app"
	webProject          = "example/web"
	oldProject          = "example/old"
	decisionsProject    = "example/decisions"
	showCaseProject     = "example/show"
	statesProject       = "example/states"
	reconcileAppProject = "example/reconcile-app"
	reconcileWebProject = "example/reconcile-web"
)

type problemDocument struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

type itemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type blockedWire struct {
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
}

type listItemWire struct {
	ID       int64        `json:"id"`
	Kind     string       `json:"kind"`
	Title    string       `json:"title"`
	Issue    *string      `json:"issue"`
	Status   string       `json:"status"`
	Parent   *int64       `json:"parent"`
	Owner    *string      `json:"owner"`
	Assignee *string      `json:"assignee"`
	Branch   *string      `json:"branch"`
	StatusAt time.Time    `json:"status_at"`
	Blocked  *blockedWire `json:"blocked"`
}

type pendingWire struct {
	ID             int64      `json:"id"`
	Item           *itemWire  `json:"item"`
	Kind           string     `json:"kind"`
	Question       string     `json:"question"`
	Context        string     `json:"context"`
	Options        []string   `json:"options"`
	Recommendation string     `json:"recommendation"`
	By             string     `json:"by"`
	At             time.Time  `json:"at"`
	Resolution     *string    `json:"resolution"`
	ResolvedBy     *string    `json:"resolved_by"`
	ResolvedAt     *time.Time `json:"resolved_at"`
}

type causeWire struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Text    string `json:"text"`
	Deleted bool   `json:"deleted"`
}

type correctionWire struct {
	At     time.Time      `json:"at"`
	By     string         `json:"by"`
	Why    string         `json:"why"`
	Before map[string]any `json:"before"`
}

type decisionWire struct {
	ID          int64            `json:"id"`
	Source      string           `json:"source"`
	Question    string           `json:"question"`
	Options     []string         `json:"options"`
	Choice      string           `json:"choice"`
	Reason      string           `json:"reason"`
	Undo        string           `json:"undo"`
	By          string           `json:"by"`
	At          time.Time        `json:"at"`
	Corrections []correctionWire `json:"corrections"`
}

type dependencyWire struct {
	On       itemWire `json:"on"`
	Until    string   `json:"until"`
	Blocks   string   `json:"blocks"`
	Reason   string   `json:"reason"`
	Met      bool     `json:"met"`
	NeverMet bool     `json:"never_met"`
}

type dependentWire struct {
	Item   itemWire `json:"item"`
	Until  string   `json:"until"`
	Blocks string   `json:"blocks"`
	Met    bool     `json:"met"`
}

type deletedWire struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Reason string    `json:"reason"`
}

type changeWire struct {
	State        string  `json:"state"`
	Base         *string `json:"base"`
	Tip          *string `json:"tip"`
	Version      *int    `json:"version"`
	Rules        *string `json:"rules"`
	ObjectFormat *string `json:"object_format"`
	Digest       *string `json:"digest"`
	Files        *int    `json:"files"`
}

type eventWire struct {
	ID          int64              `json:"id"`
	At          time.Time          `json:"at"`
	By          string             `json:"by"`
	Event       string             `json:"event"`
	Commit      string             `json:"commit"`
	Base        string             `json:"base"`
	Branch      string             `json:"branch"`
	Assignee    *string            `json:"assignee"`
	Note        string             `json:"note"`
	Reason      string             `json:"reason"`
	Causes      []causeWire        `json:"causes"`
	OccurredAt  *time.Time         `json:"occurred_at"`
	Size        json.RawMessage    `json:"size"`
	Change      *changeWire        `json:"change"`
	CommitAt    *time.Time         `json:"commit_at"`
	Metrics     map[string]float64 `json:"metrics"`
	Corrections []correctionWire   `json:"corrections"`
	Backfilled  bool               `json:"backfilled"`
	Deleted     *deletedWire       `json:"deleted"`
}

type metricWire struct {
	Name    string    `json:"name"`
	Value   float64   `json:"value"`
	EventID *int64    `json:"event_id"`
	At      time.Time `json:"at"`
}

type otherProjectWire struct {
	Project string `json:"project"`
	Open    int    `json:"open"`
}

type waitWire struct {
	ID              int64      `json:"id"`
	Item            *itemWire  `json:"item"`
	Kind            string     `json:"kind"`
	WaitedSession   *string    `json:"waited_session"`
	WaitedItem      *itemWire  `json:"waited_item"`
	Reason          string     `json:"reason"`
	StartedAt       time.Time  `json:"started_at"`
	StartedBy       string     `json:"started_by"`
	StartOccurredAt *time.Time `json:"start_occurred_at"`
	EndedAt         *time.Time `json:"ended_at"`
	EndedBy         *string    `json:"ended_by"`
	EndedHow        *string    `json:"ended_how"`
	EndOccurredAt   *time.Time `json:"end_occurred_at"`
	HostLoad1       *float64   `json:"host_load1"`
	HostCPUs        *int       `json:"host_cpus"`
	HostMemRatio    *float64   `json:"host_mem_available_ratio"`
}

type waitWriteResponse struct {
	Wait      waitWire `json:"wait"`
	Duplicate bool     `json:"duplicate"`
}

type agentWire struct {
	ID           int64      `json:"id"`
	Item         itemWire   `json:"item"`
	Kind         string     `json:"kind"`
	Ref          string     `json:"ref"`
	At           time.Time  `json:"at"`
	By           string     `json:"by"`
	RemovedAt    *time.Time `json:"removed_at"`
	RemovedBy    *string    `json:"removed_by"`
	RemoveReason *string    `json:"remove_reason"`
}

type agentWriteResponse struct {
	Link      agentWire `json:"link"`
	Duplicate bool      `json:"duplicate"`
}

type showProjectResponse struct {
	Project       string             `json:"project"`
	Items         []listItemWire     `json:"items"`
	Pendings      []pendingWire      `json:"pendings"`
	Decisions     []decisionWire     `json:"decisions"`
	Waits         []waitWire         `json:"waits"`
	OtherProjects []otherProjectWire `json:"other_projects"`
}

type showItemResponse struct {
	Item         listItemWire     `json:"item"`
	Parent       *itemWire        `json:"parent"`
	Children     []listItemWire   `json:"children"`
	Summary      string           `json:"summary"`
	Dependencies []dependencyWire `json:"dependencies"`
	StartMet     *bool            `json:"start_met"`
	BoardMet     *bool            `json:"board_met"`
	Dependents   []dependentWire  `json:"dependents"`
	Events       []eventWire      `json:"events"`
	Decisions    []decisionWire   `json:"decisions"`
	Pendings     []pendingWire    `json:"pendings"`
	Metrics      []metricWire     `json:"metrics"`
	Waits        []waitWire       `json:"waits"`
	Agents       []agentWire      `json:"agents"`
	IntroducedBy json.RawMessage  `json:"introduced_by"`
	OriginTraces json.RawMessage  `json:"origin_traces"`
}

type createItemWire struct {
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	Title     string       `json:"title"`
	Issue     *string      `json:"issue"`
	Status    string       `json:"status"`
	Parent    *int64       `json:"parent"`
	Owner     *string      `json:"owner"`
	Assignee  *string      `json:"assignee"`
	Branch    *string      `json:"branch"`
	StatusAt  time.Time    `json:"status_at"`
	Blocked   *blockedWire `json:"blocked"`
	Duplicate bool         `json:"duplicate"`
}

type createResponse struct {
	Items []createItemWire `json:"items"`
}

type recordResultWire struct {
	Item      itemWire  `json:"item"`
	Event     string    `json:"event"`
	EventID   int64     `json:"event_id"`
	At        time.Time `json:"at"`
	Duplicate bool      `json:"duplicate"`
}

type recordResponse struct {
	Records []recordResultWire `json:"records"`
}

type deleteResponse struct {
	Item      listItemWire `json:"item"`
	Duplicate bool         `json:"duplicate"`
}

type idResponse struct {
	ID int64 `json:"id"`
}

type resolveResponse struct {
	ID         int64     `json:"id"`
	ResolvedAt time.Time `json:"resolved_at"`
}

type anomalyWire struct {
	ID         int64     `json:"id"`
	Since      time.Time `json:"since"`
	Kind       string    `json:"kind"`
	Item       *itemWire `json:"item"`
	Text       string    `json:"text"`
	Recipients []string  `json:"recipients"`
}

type reconcileListResponse struct {
	Anomalies []anomalyWire `json:"anomalies"`
}

func decodeStrict(t *testing.T, raw []byte, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("decoding %s: unexpected trailing data (%v)", raw, err)
	}
}

func callOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	return checkOKResult(t, s.Call(tool, args), tool)
}

type toolCall struct {
	session *testkit.FakeSession
	tool    string
	args    any
}

// callOKConcurrent invokes independent tool calls in goroutines and returns their results in order.
func callOKConcurrent(t *testing.T, calls ...toolCall) []testkit.Result {
	t.Helper()
	results := make([]testkit.Result, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Add(1)
		go func(index int, c toolCall) {
			defer wg.Done()
			results[index] = c.session.Call(c.tool, c.args)
		}(i, call)
	}
	wg.Wait()
	for i, result := range results {
		results[i] = checkOKResult(t, result, calls[i].tool)
	}
	return results
}

func checkOKResult(t *testing.T, r testkit.Result, tool string) testkit.Result {
	t.Helper()
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func decodeResult(t *testing.T, r testkit.Result, out any) {
	t.Helper()
	decodeStrict(t, r.Body, out)
}

func callProblem(t *testing.T, s *testkit.FakeSession, tool string, args any, wantStatus int, wantCode string) problemDocument {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != wantStatus || r.Code != wantCode {
		t.Fatalf("tool %s = status %d, code %q, body %s; want status %d, code %q",
			tool, r.Status, r.Code, r.Body, wantStatus, wantCode)
	}
	var problem problemDocument
	decodeStrict(t, r.Body, &problem)
	if problem.Status != wantStatus {
		t.Fatalf("tool %s problem status = %d, want %d", tool, problem.Status, wantStatus)
	}
	if wantType := "urn:devflow:" + wantCode; problem.Type != wantType {
		t.Fatalf("tool %s problem type = %q, want %q", tool, problem.Type, wantType)
	}
	return problem
}

func requireDetailContains(t *testing.T, problem problemDocument, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(problem.Detail, want) {
			t.Fatalf("problem detail %q does not contain %q", problem.Detail, want)
		}
	}
}

func startQueryHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t)
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func createItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) createResponse {
	t.Helper()
	r := callOK(t, s, "ledger.create", map[string]any{"reason": "create fixture item", "items": items})
	var out createResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create item %d has zero ID", i)
		}
		if item.Duplicate {
			t.Fatalf("ledger.create item %d unexpectedly duplicate", i)
		}
	}
	return out
}

func createItemsInProject(t *testing.T, s *testkit.FakeSession, project string, items []map[string]any) createResponse {
	t.Helper()
	r := callOK(t, s, "ledger.create", map[string]any{"project": project, "reason": "create fixture item", "items": items})
	var out createResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create in %s returned %d items, want %d", project, len(out.Items), len(items))
	}
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create in %s item %d has zero ID", project, i)
		}
		if item.Duplicate {
			t.Fatalf("ledger.create in %s item %d unexpectedly duplicate", project, i)
		}
	}
	return out
}

func queryPlanMetrics() []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": 1},
		{"name": "plan-code-lines", "value": 0},
		{"name": "plan-review-lines", "value": 0},
		{"name": "plan-files", "value": 0},
	}
}

func addQueryContentDefaults(args map[string]any, event string, single bool) {
	if _, ok := args["reason"]; !ok {
		switch event {
		case "replanned", "submitted", "approved":
			args["reason"] = event + " by fixture"
		}
	}
	if !single {
		return
	}
	if _, ok := args["metrics"]; !ok {
		switch event {
		case "dispatched", "replanned":
			args["metrics"] = queryPlanMetrics()
		case "submitted":
			args["metrics"] = []map[string]any{{"name": "handled-items", "value": 1}}
		case "returned":
			args["metrics"] = []map[string]any{{"name": "returned-items", "value": 1}}
		}
	}
}

func recordEvents(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) recordResponse {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	addQueryContentDefaults(args, event, len(ids) == 1)
	r := callOK(t, s, "ledger.record", args)
	var out recordResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("ledger.record returned %d records, want %d", len(out.Records), len(ids))
	}
	return out
}

func showProject(t *testing.T, s *testkit.FakeSession) (showProjectResponse, json.RawMessage) {
	t.Helper()
	r := callOK(t, s, "ledger.show", nil)
	var out showProjectResponse
	decodeStrict(t, r.Body, &out)
	requireLocalTimestamps(t, "ledger.show project", out)
	return out, r.Body
}

func showItem(t *testing.T, s *testkit.FakeSession, ref string) (showItemResponse, json.RawMessage) {
	t.Helper()
	r := callOK(t, s, "ledger.show", map[string]any{"item": ref})
	var out showItemResponse
	decodeStrict(t, r.Body, &out)
	requireLocalTimestamps(t, "ledger.show item "+ref, out)
	return out, r.Body
}

func rawObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding JSON object %s: %v", raw, err)
	}
	return out
}

func rawArray(t *testing.T, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding JSON array %s: %v", raw, err)
	}
	return out
}

func assertKeys(t *testing.T, label string, raw []byte, want ...string) map[string]json.RawMessage {
	t.Helper()
	obj := rawObject(t, raw)
	got := make([]string, 0, len(obj))
	for key := range obj {
		got = append(got, key)
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("%s keys = %v, want %v", label, got, expected)
	}
	return obj
}

func assertKeysInObject(t *testing.T, label string, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obj))
	for key := range obj {
		got = append(got, key)
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("%s keys = %v, want %v", label, got, expected)
	}
}

func assertRequiredKeys(t *testing.T, label string, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Fatalf("%s keys = %v, missing %q", label, rawKeys(obj), key)
		}
	}
}

func rawKeys(obj map[string]json.RawMessage) []string {
	out := make([]string, 0, len(obj))
	for key := range obj {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func assertEmptyArray(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "[]" {
		t.Fatalf("%s = %s, want []", label, got)
	}
}

func assertNull(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	if got := strings.TrimSpace(string(raw)); got != "null" {
		t.Fatalf("%s = %s, want null", label, got)
	}
}

func rawEventObjects(t *testing.T, label string, raw []byte, want int) []map[string]json.RawMessage {
	t.Helper()
	rawEvents := rawArray(t, rawObject(t, raw)["events"])
	if len(rawEvents) != want {
		t.Fatalf("%s returned %d raw events, want %d", label, len(rawEvents), want)
	}
	objects := make([]map[string]json.RawMessage, len(rawEvents))
	for i, rawEvent := range rawEvents {
		objects[i] = rawObject(t, rawEvent)
	}
	return objects
}

func assertNoEventChange(t *testing.T, label string, event eventWire, rawEvent map[string]json.RawMessage) {
	t.Helper()
	if event.Change != nil {
		t.Fatalf("%s change = %+v, want absent", label, event.Change)
	}
	if rawChange, ok := rawEvent["change"]; ok {
		t.Fatalf("%s raw change = %s, want absent", label, rawChange)
	}
}

func assertEventChangeStateOnly(t *testing.T, label string, event eventWire, rawEvent map[string]json.RawMessage, state string) {
	t.Helper()
	change := event.Change
	if change == nil {
		t.Fatalf("%s change is absent, want state %q", label, state)
	}
	if change.State != state || change.Base != nil || change.Tip != nil || change.Version != nil ||
		change.Rules != nil || change.ObjectFormat != nil || change.Digest != nil || change.Files != nil {
		t.Fatalf("%s change = %+v, want only state %q", label, change, state)
	}
	rawChange, ok := rawEvent["change"]
	if !ok {
		t.Fatalf("%s raw change is absent, want state %q", label, state)
	}
	changeObj := assertKeys(t, label+" change", rawChange, "state")
	var rawState string
	if err := json.Unmarshal(changeObj["state"], &rawState); err != nil {
		t.Fatalf("%s change.state: %v", label, err)
	}
	if rawState != state {
		t.Fatalf("%s change.state = %q, want %q", label, rawState, state)
	}
}

func assertEventReadyChange(t *testing.T, label string, event eventWire, rawEvent map[string]json.RawMessage, wantBase, wantTip string, wantFiles int) {
	t.Helper()
	change := event.Change
	if change == nil {
		t.Fatalf("%s change is absent, want ready", label)
	}
	if change.State != "ready" {
		t.Fatalf("%s change.state = %q, want ready", label, change.State)
	}
	if change.Base == nil || *change.Base != wantBase {
		t.Fatalf("%s change.base = %v, want %q", label, change.Base, wantBase)
	}
	if change.Tip == nil || *change.Tip != wantTip {
		t.Fatalf("%s change.tip = %v, want %q", label, change.Tip, wantTip)
	}
	if change.Version == nil || *change.Version != 1 {
		t.Fatalf("%s change.version = %v, want 1", label, change.Version)
	}
	if change.Rules == nil || *change.Rules != "strict-tree-delta-v1" {
		t.Fatalf("%s change.rules = %v, want strict-tree-delta-v1", label, change.Rules)
	}
	if change.ObjectFormat == nil || *change.ObjectFormat != "sha1" {
		t.Fatalf("%s change.object_format = %v, want sha1", label, change.ObjectFormat)
	}
	if change.Digest == nil || !isLowerHexSHA256(*change.Digest) {
		t.Fatalf("%s change.digest = %v, want 64 lowercase hex characters", label, change.Digest)
	}
	if change.Files == nil || *change.Files != wantFiles {
		t.Fatalf("%s change.files = %v, want %d", label, change.Files, wantFiles)
	}
	assertKeys(t, label+" change", rawEvent["change"],
		"state", "base", "tip", "version", "rules", "object_format", "digest", "files")
}

func isLowerHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func assertAbsentOrNull(t *testing.T, label string, obj map[string]json.RawMessage, key string) {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		return
	}
	assertNull(t, label, raw)
}

func requireStringPtr(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %q", label, got, want)
	}
}

func requireInt64Ptr(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", label, got, want)
	}
}

func requireLocalTimestamps(t *testing.T, label string, value any) {
	t.Helper()
	walkLocalTimes(t, label, reflect.ValueOf(value))
}

func walkLocalTimes(t *testing.T, path string, v reflect.Value) {
	if !v.IsValid() {
		return
	}
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		walkLocalTimes(t, path, v.Elem())
		return
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		walkLocalTimes(t, path, v.Elem())
		return
	}
	if v.Type() == reflect.TypeOf(time.Time{}) {
		tm := v.Interface().(time.Time)
		if tm.IsZero() {
			t.Errorf("%s is the zero time", path)
			return
		}
		_, gotOffset := tm.Zone()
		_, localOffset := tm.In(time.Local).Zone()
		if gotOffset != localOffset {
			t.Errorf("%s = %s has offset %d, want local offset %d", path, tm.Format(time.RFC3339Nano), gotOffset, localOffset)
		}
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			field := v.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			walkLocalTimes(t, path+"."+field.Name, v.Field(i))
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walkLocalTimes(t, fmt.Sprintf("%s[%d]", path, i), v.Index(i))
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			walkLocalTimes(t, fmt.Sprintf("%s[%v]", path, iter.Key()), iter.Value())
		}
	}
}

func requireSameLocalTime(t *testing.T, label string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Fatalf("%s = %s, want %s", label, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
	_, gotOffset := got.Zone()
	_, wantOffset := want.In(time.Local).Zone()
	if gotOffset != wantOffset {
		t.Fatalf("%s = %s has offset %d, want local offset %d", label, got.Format(time.RFC3339Nano), gotOffset, wantOffset)
	}
}

func findListItem(t *testing.T, items []listItemWire, id int64) listItemWire {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("item %d not found in %+v", id, items)
	return listItemWire{}
}
