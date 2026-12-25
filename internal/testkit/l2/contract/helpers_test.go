package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wangzw/devflow/internal/testkit"
)

const (
	projectA = "example/app"
	projectB = "example/web"
)

type problemDocument struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

type sessionResponse struct {
	Name       string  `json:"name"`
	Project    *string `json:"project"`
	Directory  *string `json:"directory"`
	PeersTopic *string `json:"peers_topic"`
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
	CommitAt    *time.Time         `json:"commit_at"`
	Metrics     map[string]float64 `json:"metrics"`
	Corrections []correctionWire   `json:"corrections"`
	Backfilled  bool               `json:"backfilled"`
	Deleted     *deletedWire       `json:"deleted"`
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
	Session        *string    `json:"session"`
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

type showResponse struct {
	Project       string             `json:"project"`
	Items         []listItemWire     `json:"items"`
	Pendings      []pendingWire      `json:"pendings"`
	Decisions     []decisionWire     `json:"decisions"`
	Waits         []json.RawMessage  `json:"waits"`
	OtherProjects []otherProjectWire `json:"other_projects"`
	Item          *listItemWire      `json:"item"`
	Parent        *itemWire          `json:"parent"`
	Children      []listItemWire     `json:"children"`
	Summary       string             `json:"summary"`
	Dependencies  []dependencyWire   `json:"dependencies"`
	StartMet      *bool              `json:"start_met"`
	BoardMet      *bool              `json:"board_met"`
	Dependents    []dependentWire    `json:"dependents"`
	Events        []eventWire        `json:"events"`
	Metrics       []metricWire       `json:"metrics"`
	Agents        []json.RawMessage  `json:"agents"`
	IntroducedBy  json.RawMessage    `json:"introduced_by"`
	OriginTraces  json.RawMessage    `json:"origin_traces"`
}

type createResponse struct {
	Items []createItemWire `json:"items"`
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

type recordResponse struct {
	Records []recordResultWire `json:"records"`
}

type recordResultWire struct {
	Item      itemWire  `json:"item"`
	Event     string    `json:"event"`
	EventID   int64     `json:"event_id"`
	At        time.Time `json:"at"`
	Duplicate bool      `json:"duplicate"`
}

type noticeItemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type noticeWire struct {
	Number     int64           `json:"number"`
	At         time.Time       `json:"at"`
	Project    *string         `json:"project"`
	Event      string          `json:"event"`
	Item       *noticeItemWire `json:"item"`
	Text       string          `json:"text"`
	Recipients []string        `json:"recipients"`
	Anomalies  []int64         `json:"anomalies"`
}

type noticeListWire struct {
	Notifications      []noticeWire `json:"notifications"`
	Last               *int64       `json:"last"`
	More               *bool        `json:"more"`
	Reset              *bool        `json:"reset"`
	Wake               bool         `json:"wake"`
	ReportPeersAddress *bool        `json:"report_peers_address"`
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

func writeEmptyRules(t *testing.T) string {
	t.Helper()
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(rules, []byte("status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"), 0o600); err != nil {
		t.Fatalf("writing empty rules: %v", err)
	}
	return rules
}

func startHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithRules(writeEmptyRules(t)), testkit.WithTrain())
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func callOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func requireProblem(t *testing.T, tool string, r testkit.Result, wantStatus int, wantCode string) problemDocument {
	t.Helper()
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

func registerArgs(name, project, directory string, takeover bool) map[string]any {
	args := map[string]any{"name": name}
	if project != "" {
		args["project"] = project
		args["directory"] = directory
	}
	if takeover {
		args["takeover"] = true
	}
	return args
}

func createItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) createResponse {
	t.Helper()
	r := callOK(t, s, "ledger.create", map[string]any{"items": items})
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
	r := callOK(t, s, "ledger.record", args)
	var out recordResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("ledger.record returned %d records, want %d", len(out.Records), len(ids))
	}
	return out
}

func showProject(t *testing.T, s *testkit.FakeSession, project string) showResponse {
	t.Helper()
	var args any
	if project != "" {
		args = map[string]any{"project": project}
	}
	r := callOK(t, s, "ledger.show", args)
	var out showResponse
	decodeStrict(t, r.Body, &out)
	return out
}

func showItem(t *testing.T, s *testkit.FakeSession, id int64) showResponse {
	t.Helper()
	r := callOK(t, s, "ledger.show", map[string]any{"item": strconv.FormatInt(id, 10)})
	var out showResponse
	decodeStrict(t, r.Body, &out)
	if out.Item == nil {
		t.Fatalf("ledger.show item %d response has no item: %s", id, r.Body)
	}
	if out.Item.ID != id {
		t.Fatalf("ledger.show item ID = %d, want %d", out.Item.ID, id)
	}
	return out
}

func listNotices(t *testing.T, s *testkit.FakeSession, after *int64) noticeListWire {
	t.Helper()
	var args any
	if after != nil {
		args = map[string]any{"after": *after}
	}
	r := callOK(t, s, "notify.events", args)
	var out noticeListWire
	decodeStrict(t, r.Body, &out)
	if out.Notifications == nil {
		out.Notifications = []noticeWire{}
	}
	return out
}

func showEquals(a, b showResponse) bool {
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(aj, bj)
}

type toolCallRecord struct {
	Session  string
	Project  string
	Tool     string
	Status   int
	Code     string
	Canceled *bool
}

func logFilePath(h *testkit.Harness) string {
	return filepath.Join(h.DataDir(), "logs", "devflow.log")
}

func readLogText(t *testing.T, h *testkit.Harness) string {
	t.Helper()
	data, err := os.ReadFile(logFilePath(h))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("reading service log %s: %v", logFilePath(h), err)
	}
	return string(data)
}

func parseToolCalls(t *testing.T, text string) []toolCallRecord {
	t.Helper()
	var out []toolCallRecord
	if text == "" {
		return out
	}
	complete := text
	if !strings.HasSuffix(complete, "\n") {
		idx := strings.LastIndexByte(complete, '\n')
		complete = complete[:idx+1]
	}
	for _, line := range strings.Split(complete, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("service log line is not a JSON object: %q: %v", line, err)
		}
		var msg string
		if raw, ok := record["msg"]; ok {
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("service log msg is not a string: %q: %v", line, err)
			}
		}
		if msg != "tool call" {
			continue
		}
		call := toolCallRecord{}
		readString := func(key string, target *string) {
			raw, ok := record[key]
			if !ok {
				t.Fatalf("tool call log line is missing %q: %s", key, line)
			}
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatalf("tool call log %q is not a string: %s: %v", key, line, err)
			}
		}
		readString("session", &call.Session)
		readString("project", &call.Project)
		readString("tool", &call.Tool)
		readString("code", &call.Code)
		statusRaw, ok := record["status"]
		if !ok {
			t.Fatalf("tool call log line is missing %q: %s", "status", line)
		}
		var statusNumber json.Number
		decoder := json.NewDecoder(bytes.NewReader(statusRaw))
		decoder.UseNumber()
		if err := decoder.Decode(&statusNumber); err != nil {
			t.Fatalf("tool call log status is not a number: %s: %v", line, err)
		}
		status, err := strconv.Atoi(statusNumber.String())
		if err != nil {
			t.Fatalf("tool call log status %q is not an integer: %s: %v", statusNumber, line, err)
		}
		call.Status = status
		if raw, ok := record["canceled"]; ok {
			var canceled bool
			if err := json.Unmarshal(raw, &canceled); err != nil {
				t.Fatalf("tool call log canceled is not a boolean: %s: %v", line, err)
			}
			call.Canceled = &canceled
		}
		out = append(out, call)
	}
	return out
}

func toolCalls(t *testing.T, h *testkit.Harness) []toolCallRecord {
	t.Helper()
	return parseToolCalls(t, readLogText(t, h))
}

func callWithOneLog(t *testing.T, h *testkit.Harness, do func() testkit.Result) (testkit.Result, toolCallRecord) {
	t.Helper()
	before := len(toolCalls(t, h))
	r := do()
	after := toolCalls(t, h)
	if len(after) != before+1 {
		t.Fatalf("tool call log lines after call = %d, before = %d; want exactly one new line", len(after), before)
	}
	return r, after[len(after)-1]
}

func requireToolLog(t *testing.T, got, want toolCallRecord) {
	t.Helper()
	if got.Session != want.Session || got.Project != want.Project || got.Tool != want.Tool ||
		got.Status != want.Status || got.Code != want.Code {
		t.Fatalf("tool call log = %+v, want session %q project %q tool %q status %d code %q",
			got, want.Session, want.Project, want.Tool, want.Status, want.Code)
	}
	if (got.Canceled == nil) != (want.Canceled == nil) {
		t.Fatalf("tool call log canceled = %v, want %v", got.Canceled, want.Canceled)
	}
	if got.Canceled != nil && *got.Canceled != *want.Canceled {
		t.Fatalf("tool call log canceled = %v, want %v", *got.Canceled, *want.Canceled)
	}
}

type headerConfig struct {
	set   bool
	value string
}

type headerTransport struct {
	base http.RoundTripper
	cfg  headerConfig
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	if t.cfg.set {
		clone.Header["Devflow-Session"] = []string{t.cfg.value}
	} else {
		clone.Header.Del("Devflow-Session")
	}
	return t.base.RoundTrip(clone)
}

func connectToolClient(t *testing.T, h *testkit.Harness, cfg headerConfig) *mcp.ClientSession {
	t.Helper()
	transport := &http.Transport{MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second}
	client := mcp.NewClient(&mcp.Implementation{Name: "devflow-contract-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: &headerTransport{base: transport, cfg: cfg}}
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             h.URL() + "/mcp",
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("connecting MCP client: %v", err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		transport.CloseIdleConnections()
	})
	return cs
}

func listTools(t *testing.T, h *testkit.Harness) []*mcp.Tool {
	t.Helper()
	cs := connectToolClient(t, h, headerConfig{})
	var tools []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for {
		res, err := cs.ListTools(context.Background(), params)
		if err != nil {
			t.Fatalf("tools/list: %v", err)
		}
		tools = append(tools, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		params = &mcp.ListToolsParams{Cursor: res.NextCursor}
	}
	return tools
}

func customResult(tool string, res *mcp.CallToolResult) testkit.Result {
	if res == nil {
		return testkit.Result{Err: io.ErrUnexpectedEOF}
	}
	text := ""
	for _, content := range res.Content {
		if tc, ok := content.(*mcp.TextContent); ok {
			text = tc.Text
			break
		}
	}
	if !res.IsError {
		if text == "" {
			return testkit.Result{Status: http.StatusOK}
		}
		return testkit.Result{Status: http.StatusOK, Body: json.RawMessage(text)}
	}
	var problem struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal([]byte(text), &problem); err != nil || problem.Type == "" || problem.Status == 0 {
		return testkit.Result{Err: io.ErrUnexpectedEOF}
	}
	code := strings.TrimPrefix(problem.Type, "urn:devflow:")
	if code == problem.Type {
		code = ""
	}
	return testkit.Result{Status: problem.Status, Code: code, Body: json.RawMessage(text)}
}

func callToolClient(cs *mcp.ClientSession, tool string, arguments map[string]any) testkit.Result {
	var args any
	if arguments != nil {
		args = arguments
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return testkit.Result{Err: err}
	}
	return customResult(tool, res)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
