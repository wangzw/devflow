package stats

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	statsapi "github.com/wangzw/devflow/internal/stats"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	l2Project = "example/stats-l2"

	statsPath   = "/api/v1/stats"
	originsPath = "/api/v1/stats/origins"
)

type statsHarness struct {
	t      *testing.T
	env    *sandbox.Env
	github *fakegithub.Server
	clk    *testclock.Clock

	dataDir string
	url     string
	inst    *host.Instance
	stderr  *lockedBuffer

	mu       sync.Mutex
	registry *core.Registry
	db       *gorm.DB
	repos    map[string]*sandbox.Repo
	stopped  bool
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func localTime(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.Local)
}

func defaultRulesPath(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate helpers_test.go")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	return filepath.Join(root, "skills", "devflow-workflow", "rules.yaml")
}

func startStatsHarness(t *testing.T, start time.Time, configure func(*host.Config)) *statsHarness {
	t.Helper()
	env := sandbox.Setup(t)
	clk := testclock.New(start)
	gh := fakegithub.New(t, func() time.Time { return clk.Now() })
	port := testkit.Port(t)

	h := &statsHarness{
		t:       t,
		env:     env,
		github:  gh,
		clk:     clk,
		dataDir: t.TempDir(),
		stderr:  &lockedBuffer{},
		repos:   make(map[string]*sandbox.Repo),
	}
	cfg := host.Config{
		DataDir:      h.dataDir,
		LogLevel:     "info",
		Address:      "127.0.0.1:" + strconv.Itoa(port),
		WriteTimeout: 5 * time.Minute,
		Drain:        10 * time.Second,
	}
	cfg.External.PollInterval = time.Minute
	cfg.External.GitHubAPI = gh.URL()
	cfg.Reconcile.Rules = defaultRulesPath(t)
	cfg.Reconcile.Interval = time.Minute
	cfg.Reconcile.Grace = 20 * time.Minute
	cfg.Notify.Retention = 720 * time.Hour
	cfg.Telemetry.Retention = 2160 * time.Hour
	if configure != nil {
		configure(&cfg)
	}

	capture := core.Module{
		Name:      "stats-l2-capture",
		Resources: []any{},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			h.mu.Lock()
			h.registry = reg
			h.mu.Unlock()
			return nil
		},
	}
	var diagnostics bytes.Buffer
	inst, err := host.Start(context.Background(), host.StartOptions{
		DataDir: h.dataDir,
		Load:    func() (host.Config, error) { return cfg, nil },
		Clock:   clk,
		Modules: func(c host.Config) []core.Module {
			return append(host.DefaultModules(c, clk), capture)
		},
		Stderr:            h.stderr,
		ConfigDiagnostics: &diagnostics,
	})
	logStartDiagnostics(t, &diagnostics)
	if err != nil {
		t.Fatalf("starting stats harness: %v", err)
	}
	h.inst = inst
	h.url = "http://" + inst.Addr()
	t.Cleanup(h.cleanup)
	return h
}

func (h *statsHarness) cleanup() {
	h.mu.Lock()
	stopped := h.stopped
	h.stopped = true
	handle := h.db
	h.db = nil
	h.mu.Unlock()
	if !stopped && h.inst != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := h.inst.Stop(ctx); err != nil {
			h.t.Errorf("stats harness: stopping service: %v", err)
		}
	}
	if handle != nil {
		sqlDB, err := handle.DB()
		if err == nil {
			if closeErr := sqlDB.Close(); closeErr != nil {
				h.t.Errorf("stats harness: closing database: %v", closeErr)
			}
		}
	}
	if text := strings.TrimSpace(h.stderr.String()); text != "" && h.t.Failed() {
		h.t.Logf("service diagnostics:\n%s", text)
	}
}

func (h *statsHarness) DB() *gorm.DB {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.db == nil {
		handle, err := gorm.Open(sqlite.Dialector(dbtx.DSN(filepath.Join(h.dataDir, "state.db"))), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			h.t.Fatalf("opening service database: %v", err)
		}
		h.db = handle
	}
	return h.db
}

func (h *statsHarness) Resolve[T any]() T {
	h.t.Helper()
	h.mu.Lock()
	reg := h.registry
	h.mu.Unlock()
	if reg == nil {
		var zero T
		h.t.Fatalf("stats harness: registry not captured")
		return zero
	}
	value, err := core.Resolve[T](reg)
	if err != nil {
		h.t.Fatalf("stats harness: resolving %T: %v", value, err)
	}
	return value
}

func (h *statsHarness) Clock() *testclock.Clock { return h.clk }

func (h *statsHarness) GitHub() *fakegithub.Server { return h.github }

func (h *statsHarness) Repo(project string) *sandbox.Repo {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if repo, ok := h.repos[project]; ok {
		return repo
	}
	repo := h.env.Repo(project)
	h.github.SetRepo(project, fakegithub.Repo{Heads: repo.RemoteHeads})
	h.repos[project] = repo
	return repo
}

func (h *statsHarness) Settle() {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	stable := 0
	for {
		if h.inst.Idle() {
			stable++
			if stable >= 2 {
				return
			}
		} else {
			stable = 0
		}
		if time.Now().After(deadline) {
			h.mu.Lock()
			reg := h.registry
			h.mu.Unlock()
			var states []string
			if reg != nil {
				for _, idler := range core.ResolveAll[worker.Idler](reg) {
					states = append(states, fmt.Sprintf("%T Idle=%v", idler, idler.Idle()))
				}
			}
			h.t.Fatalf("stats harness: settle timed out; idlers: %v; diagnostics:\n%s", states, h.stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *statsHarness) WaitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("stats harness: timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *statsHarness) Advance(d time.Duration) {
	h.t.Helper()
	if d < 0 {
		h.t.Fatalf("stats harness: negative advance %s", d)
	}
	h.clk.Advance(d)
	h.Settle()
}

func (h *statsHarness) AdvanceTo(target time.Time) {
	h.t.Helper()
	now := h.clk.Now()
	if target.Before(now) {
		h.t.Fatalf("stats harness: target %s is before clock %s", target, now)
	}
	if target.After(now) {
		h.Advance(target.Sub(now))
	}
}

func (h *statsHarness) Register(project string) {
	h.t.Helper()
	body := struct {
		Path string `json:"path"`
	}{Path: h.Repo(project).Path()}
	payload, err := json.Marshal(body)
	if err != nil {
		h.t.Fatalf("encoding project registration: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.url+"/api/v1/projects", bytes.NewReader(payload))
	if err != nil {
		h.t.Fatalf("building project registration: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		h.t.Fatalf("registering project %q: %v", project, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		h.t.Fatalf("reading project registration response: %v", readErr)
	}
	if closeErr != nil {
		h.t.Errorf("closing project registration response: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("registering project %q: status %d: %s", project, resp.StatusCode, raw)
	}
}

func randomSessionKey(t testing.TB) string {
	t.Helper()
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generating session key: %v", err)
	}
	return hex.EncodeToString(buf)
}

func (h *statsHarness) Session(project, name string) *testkit.FakeSession {
	h.t.Helper()
	s := testkit.Connect(h.t, h.url, randomSessionKey(h.t))
	s.Do(h.t, "session.register", map[string]any{
		"name":      name,
		"takeover":  true,
		"project":   project,
		"directory": h.Repo(project).Path(),
	}, nil)
	return s
}

func (h *statsHarness) httpGet(path string) (int, http.Header, []byte) {
	h.t.Helper()
	return httpGetURL(h.t, h.url+path)
}

func httpGetURL(t testing.TB, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", rawURL, err)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", rawURL, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing GET %s: %v", rawURL, closeErr)
	}
	return resp.StatusCode, resp.Header.Clone(), raw
}

func mcpToolNames(t *testing.T, h *statsHarness) []string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.url+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatalf("building tools/list request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("posting tools/list: %v", err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading tools/list response: %v", readErr)
	}
	if closeErr != nil {
		t.Errorf("closing tools/list response: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list answered %d, want 200; body %s", resp.StatusCode, raw)
	}
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decoding tools/list response %s: %v", raw, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("tools/list returned error %s", envelope.Error)
	}
	names := make([]string, 0, len(envelope.Result.Tools))
	for _, tool := range envelope.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func statsQuery(project, from, to string) string {
	values := url.Values{}
	if project != "" {
		values.Set("project", project)
	}
	if from != "" {
		values.Set("from", from)
	}
	if to != "" {
		values.Set("to", to)
	}
	return values.Encode()
}

func decodeStrict(t testing.TB, raw []byte, out any) {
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

func decodeJSON(t testing.TB, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
}

type problemBody struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func requireNoStore(t testing.TB, header http.Header) {
	t.Helper()
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func getReport(t *testing.T, h *statsHarness, query string) (statsapi.Report, []byte) {
	t.Helper()
	status, header, raw := h.httpGet(statsPath + "?" + query)
	if status != http.StatusOK {
		t.Fatalf("GET stats status = %d, want 200: %s", status, raw)
	}
	requireNoStore(t, header)
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("stats Content-Type = %q, want application/json", got)
	}
	var out statsapi.Report
	decodeStrict(t, raw, &out)
	return out, raw
}

func getOriginsReport(t *testing.T, h *statsHarness, query string) (statsapi.OriginsReport, []byte) {
	t.Helper()
	status, header, raw := h.httpGet(originsPath + "?" + query)
	if status != http.StatusOK {
		t.Fatalf("GET origins status = %d, want 200: %s", status, raw)
	}
	requireNoStore(t, header)
	var out statsapi.OriginsReport
	decodeStrict(t, raw, &out)
	return out, raw
}

func requireProblem(t *testing.T, status int, header http.Header, raw []byte, wantStatus int, wantType string, detailParts ...string) problemBody {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d: %s", status, wantStatus, raw)
	}
	requireNoStore(t, header)
	var problem problemBody
	decodeJSON(t, raw, &problem)
	if problem.Status != wantStatus {
		t.Errorf("problem status = %d, want %d", problem.Status, wantStatus)
	}
	if problem.Type != wantType {
		t.Errorf("problem type = %q, want %q", problem.Type, wantType)
	}
	for _, part := range detailParts {
		if !strings.Contains(problem.Detail, part) {
			t.Errorf("problem detail %q does not contain %q", problem.Detail, part)
		}
	}
	return problem
}

func callTool(t testing.TB, s *testkit.FakeSession, tool string, args any, out any) {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	if out != nil {
		r.Decode(t, out)
	}
}

type createResponse struct {
	Items []struct {
		ID        int64  `json:"id"`
		Kind      string `json:"kind"`
		Title     string `json:"title"`
		Issue     *string
		Status    string `json:"status"`
		Duplicate bool   `json:"duplicate"`
	} `json:"items"`
}

func createItems(t testing.TB, s *testkit.FakeSession, project string, items []map[string]any) []int64 {
	t.Helper()
	args := map[string]any{"reason": "create stats fixture", "items": items}
	if project != "" {
		args["project"] = project
	}
	var out createResponse
	callTool(t, s, "ledger.create", args, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	ids := make([]int64, len(items))
	for i, item := range out.Items {
		if item.ID == 0 || item.Duplicate {
			t.Fatalf("ledger.create item %d = %+v, want fresh nonzero item", i, item)
		}
		ids[i] = item.ID
	}
	return ids
}

func createUnit(t testing.TB, s *testkit.FakeSession, project, title string, issue int, extra map[string]any) int64 {
	t.Helper()
	item := map[string]any{"kind": "unit", "title": title}
	if issue > 0 {
		item["issue"] = issue
	}
	for k, v := range extra {
		item[k] = v
	}
	return createItems(t, s, project, []map[string]any{item})[0]
}

func createWorkItems(t testing.TB, s *testkit.FakeSession, parent int64, titles ...string) []int64 {
	t.Helper()
	ref := strconv.FormatInt(parent, 10)
	items := make([]map[string]any, len(titles))
	for i, title := range titles {
		items[i] = map[string]any{"kind": "work-item", "title": title, "parent": ref}
	}
	return createItems(t, s, "", items)
}

type recordResult struct {
	Records []struct {
		EventID   int64  `json:"event_id"`
		Event     string `json:"event"`
		At        string `json:"at"`
		Duplicate bool   `json:"duplicate"`
	} `json:"records"`
}

func recordEvents(t testing.TB, s *testkit.FakeSession, ids []int64, event string, fields map[string]any) []int64 {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for k, v := range fields {
		args[k] = v
	}
	var out recordResult
	callTool(t, s, "ledger.record", args, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("ledger.record %s returned %d records, want %d", event, len(out.Records), len(ids))
	}
	eventIDs := make([]int64, len(ids))
	for i, rec := range out.Records {
		if rec.EventID == 0 || rec.Duplicate {
			t.Fatalf("ledger.record %s record %d = %+v, want fresh event", event, i, rec)
		}
		eventIDs[i] = rec.EventID
	}
	return eventIDs
}

func recordEvent(t testing.TB, s *testkit.FakeSession, id int64, event string, fields map[string]any) int64 {
	t.Helper()
	return recordEvents(t, s, []int64{id}, event, fields)[0]
}

type waitResponse struct {
	Wait struct {
		ID        int64      `json:"id"`
		Kind      string     `json:"kind"`
		StartedAt time.Time  `json:"started_at"`
		EndedAt   *time.Time `json:"ended_at"`
	} `json:"wait"`
	Duplicate bool `json:"duplicate"`
}

func startWait(t testing.TB, s *testkit.FakeSession, args map[string]any) int64 {
	t.Helper()
	var out waitResponse
	callTool(t, s, "ledger.start_wait", args, &out)
	if out.Wait.ID == 0 || out.Duplicate {
		t.Fatalf("ledger.start_wait %v = %+v, want new wait", args, out)
	}
	return out.Wait.ID
}

func endWait(t testing.TB, s *testkit.FakeSession, waitID int64, fields map[string]any) {
	t.Helper()
	args := map[string]any{"wait": waitID}
	for k, v := range fields {
		args[k] = v
	}
	var out waitResponse
	callTool(t, s, "ledger.end_wait", args, &out)
	if out.Wait.ID != waitID || out.Duplicate || out.Wait.EndedAt == nil {
		t.Fatalf("ledger.end_wait %d = %+v, want ended wait", waitID, out)
	}
}

type idResponse struct {
	ID int64 `json:"id"`
}

func raisePending(t testing.TB, s *testkit.FakeSession, args map[string]any) int64 {
	t.Helper()
	var out idResponse
	callTool(t, s, "ledger.raise", args, &out)
	if out.ID == 0 {
		t.Fatalf("ledger.raise %v returned zero ID", args)
	}
	return out.ID
}

func resolvePending(t testing.TB, s *testkit.FakeSession, id int64, resolution string) {
	t.Helper()
	var out idResponse
	callTool(t, s, "ledger.resolve", map[string]any{"pending": id, "resolution": resolution}, &out)
	if out.ID != id {
		t.Fatalf("ledger.resolve %d returned ID %d", id, out.ID)
	}
}

type agentResponse struct {
	Link struct {
		ID int64 `json:"id"`
	} `json:"link"`
	Duplicate bool `json:"duplicate"`
}

func linkAgent(t testing.TB, s *testkit.FakeSession, item int64, kind, ref string) int64 {
	t.Helper()
	var out agentResponse
	callTool(t, s, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(item, 10), "kind": kind, "ref": ref,
	}, &out)
	if out.Link.ID == 0 || out.Duplicate {
		t.Fatalf("ledger.link_agent %s %s = %+v, want new link", kind, ref, out)
	}
	return out.Link.ID
}

func unlinkAgent(t testing.TB, s *testkit.FakeSession, linkID int64, reason string) {
	t.Helper()
	var out agentResponse
	callTool(t, s, "ledger.unlink_agent", map[string]any{"link": linkID, "reason": reason}, &out)
	if out.Link.ID != linkID || out.Duplicate {
		t.Fatalf("ledger.unlink_agent %d = %+v, want removed link", linkID, out)
	}
}

type showEvent struct {
	ID         int64              `json:"id"`
	At         time.Time          `json:"at"`
	Event      string             `json:"event"`
	Commit     string             `json:"commit"`
	Base       string             `json:"base"`
	Metrics    map[string]float64 `json:"metrics"`
	OccurredAt *time.Time         `json:"occurred_at"`
}

type showIntroducedBy struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
	Unknown string `json:"unknown"`
}

type showTraceFix struct {
	Commit   string     `json:"commit"`
	State    string     `json:"state"`
	Detail   string     `json:"detail"`
	TracedAt *time.Time `json:"traced_at"`
}

type showTraceLine struct {
	Fix    string `json:"fix"`
	Commit string `json:"commit"`
	Lines  int    `json:"lines"`
}

type showTraceUnit struct {
	Item struct {
		ID int64 `json:"id"`
	} `json:"item"`
	Lines   int             `json:"lines"`
	Commits []showTraceLine `json:"commits"`
}

type showTrace struct {
	Event     int64           `json:"event"`
	Item      int64           `json:"item"`
	Current   bool            `json:"current"`
	State     string          `json:"state"`
	Detail    string          `json:"detail"`
	TracedAt  *time.Time      `json:"traced_at"`
	Fixes     []showTraceFix  `json:"fixes"`
	Lines     []showTraceLine `json:"lines"`
	Units     []showTraceUnit `json:"units"`
	Unmatched []showTraceLine `json:"unmatched"`
}

type showItemOutput struct {
	Item struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	} `json:"item"`
	Events       []showEvent       `json:"events"`
	IntroducedBy *showIntroducedBy `json:"introduced_by"`
	OriginTraces []showTrace       `json:"origin_traces"`
}

func showItem(t testing.TB, s *testkit.FakeSession, ref string) showItemOutput {
	t.Helper()
	var out showItemOutput
	callTool(t, s, "ledger.show", map[string]any{"item": ref}, &out)
	return out
}

func setGitHubIssue(t *testing.T, h *statsHarness, project string, number int, title, issueType string, createdAt time.Time) {
	t.Helper()
	h.github.SetIssue(project, fakegithub.Issue{
		Number:    number,
		Title:     title,
		State:     "open",
		Type:      issueType,
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	})
}

func waitTraceReady(t *testing.T, h *statsHarness, s *testkit.FakeSession, unit int64) showItemOutput {
	t.Helper()
	ref := strconv.FormatInt(unit, 10)
	deadline := time.Now().Add(20 * time.Second)
	for {
		out := showItem(t, s, ref)
		for _, trace := range out.OriginTraces {
			if trace.Current && trace.State == "ready" {
				return out
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for trace of unit %d to become ready: %+v", unit, out.OriginTraces)
		}
		h.clk.Advance(time.Minute)
		h.Settle()
		time.Sleep(5 * time.Millisecond)
	}
}

// branchFromTarget creates a branch at the current remote target head, commits
// files on it, pushes it, and returns the commit and base.
func branchFromTarget(t *testing.T, h *statsHarness, project, branch string, files map[string]string) (commit, base string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	dir := repo.Path()
	if _, err := repo.Git(dir, "fetch", "--no-write-fetch-head", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("fetching target branch: %v", err)
	}
	out, err := repo.Git(dir, "rev-parse", "refs/remotes/origin/main")
	if err != nil {
		t.Fatalf("reading target head: %v", err)
	}
	base = strings.TrimSpace(out)
	if _, err := repo.Git(dir, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("creating branch %s: %v", branch, err)
	}
	commit = repo.Commit(dir, files)
	repo.Push(dir, branch)
	return commit, base
}

func landBranch(t *testing.T, h *statsHarness, project, branch string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	repo.Land(branch)
	refreshProject(t, h, project)
}

func projectID(t *testing.T, h *statsHarness, project string) external.ProjectID {
	t.Helper()
	ext := h.Resolve[external.Service]()
	var found external.Project
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var findErr error
		found, findErr = ext.Find(tx, project)
		return findErr
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", project, err)
	}
	return found.ID
}

func refreshProject(t *testing.T, h *statsHarness, project string) {
	t.Helper()
	h.Settle()
	ext := h.Resolve[external.Service]()
	if err := ext.Refresh(context.Background(), projectID(t, h, project)); err != nil {
		t.Fatalf("refreshing project %q: %v", project, err)
	}
	h.Settle()
}

func setOriginsFrom(t *testing.T, h *statsHarness, value int64) {
	t.Helper()
	err := dbtx.Write(context.Background(), h.DB(), func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE ledger_positions SET seq = ? WHERE name = ?`, value, "origins-from")
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("updated %d origins-from rows, want 1", res.RowsAffected)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("setting origins-from to %d: %v", value, err)
	}
}

type gitShim struct {
	dir         string
	revListGate string
	blameGate   string
	callLog     string
}

// installGitShim puts a git wrapper first in PATH. It fails rev-list while
// revListGate contains fail, pauses blame while blameGate contains hold, and
// records every managed invocation in callLog.
func installGitShim(t *testing.T) *gitShim {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locating git: %v", err)
	}
	gitPath, err = filepath.Abs(gitPath)
	if err != nil {
		t.Fatalf("resolving git: %v", err)
	}
	dir := t.TempDir()
	shim := &gitShim{
		dir:         dir,
		revListGate: filepath.Join(dir, "rev-list-gate"),
		blameGate:   filepath.Join(dir, "blame-gate"),
		callLog:     filepath.Join(dir, "calls.log"),
	}
	if err := os.WriteFile(shim.revListGate, []byte("pass"), 0o600); err != nil {
		t.Fatalf("writing rev-list gate: %v", err)
	}
	if err := os.WriteFile(shim.blameGate, []byte("pass"), 0o600); err != nil {
		t.Fatalf("writing blame gate: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
if [ -f %s ] && [ "$(cat %s)" = "fail" ]; then
  case " $* " in
    *" rev-list "*) echo "rev-list disabled for test" >&2; exit 128 ;;
  esac
fi
if [ -f %s ] && [ "$(cat %s)" = "hold" ]; then
  case " $* " in
    *" blame "*) while [ "$(cat %s 2>/dev/null)" = "hold" ]; do sleep 0.02; done ;;
  esac
fi
exec %s "$@"
`, shellQuote(shim.callLog), shellQuote(shim.revListGate), shellQuote(shim.revListGate),
		shellQuote(shim.blameGate), shellQuote(shim.blameGate), shellQuote(shim.blameGate),
		shellQuote(gitPath))
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing git shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return shim
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (s *gitShim) calls() []string {
	data, err := os.ReadFile(s.callLog)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		panic("reading git call log: " + err.Error())
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}

func anyString(v string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}
}

func anyInt(v int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: v}}
}

func anyDouble(v float64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_DoubleValue{DoubleValue: v}}
}

func anyBool(v bool) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_BoolValue{BoolValue: v}}
}

func keyValues(attrs map[string]*commonv1.AnyValue) []*commonv1.KeyValue {
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*commonv1.KeyValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, &commonv1.KeyValue{Key: key, Value: attrs[key]})
	}
	return out
}

func logRecord(eventName string, sequence int64, at time.Time, attrs map[string]*commonv1.AnyValue) *logsv1.LogRecord {
	all := map[string]*commonv1.AnyValue{
		"event.name":      anyString(eventName),
		"event.sequence":  anyInt(sequence),
		"event.timestamp": anyString(at.Format(time.RFC3339Nano)),
	}
	for key, value := range attrs {
		all[key] = value
	}
	return &logsv1.LogRecord{
		EventName:    eventName,
		TimeUnixNano: uint64(at.UnixNano()),
		Attributes:   keyValues(all),
	}
}

func apiRequestRecord(sequence int64, at time.Time, input, output, cacheRead, cacheCreation int64, agentID, parentAgentID, workflowRunID string) *logsv1.LogRecord {
	attrs := map[string]*commonv1.AnyValue{
		"model":                 anyString("claude-test-model"),
		"duration_ms":           anyDouble(100),
		"request_status":        anyString("ok"),
		"input_tokens":          anyInt(input),
		"output_tokens":         anyInt(output),
		"cache_read_tokens":     anyInt(cacheRead),
		"cache_creation_tokens": anyInt(cacheCreation),
	}
	if agentID != "" {
		attrs["agent_id"] = anyString(agentID)
	}
	if parentAgentID != "" {
		attrs["parent_agent_id"] = anyString(parentAgentID)
	}
	if workflowRunID != "" {
		attrs["workflow.run_id"] = anyString(workflowRunID)
	}
	return logRecord("api_request", sequence, at, attrs)
}

func toolResultRecord(sequence int64, at time.Time, toolName string, success bool) *logsv1.LogRecord {
	return logRecord("tool_result", sequence, at, map[string]*commonv1.AnyValue{
		"tool_name":   anyString(toolName),
		"success":     anyBool(success),
		"duration_ms": anyDouble(10),
	})
}

func exportLogRecords(t *testing.T, s *testkit.FakeSession, records ...*logsv1.LogRecord) {
	t.Helper()
	body, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			Resource:  &resourcev1.Resource{Attributes: keyValues(nil)},
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
		}},
	})
	if err != nil {
		t.Fatalf("marshaling logs request: %v", err)
	}
	result := s.Export("logs", body, false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("logs export = %+v, want 200 without partial success", result)
	}
}

func telemetryEventCount(t testing.TB, h *statsHarness) int64 {
	t.Helper()
	var count int64
	if err := h.DB().Raw(`SELECT count(*) FROM telemetry_events`).Scan(&count).Error; err != nil {
		t.Fatalf("counting telemetry events: %v", err)
	}
	return count
}

func telemetryStoredLedgerSeq(t testing.TB, h *statsHarness) int64 {
	t.Helper()
	var seq int64
	if err := h.DB().Raw(`SELECT COALESCE(ledger_seq, 0) FROM telemetry_state LIMIT 1`).Scan(&seq).Error; err != nil {
		t.Fatalf("reading telemetry ledger_seq: %v", err)
	}
	return seq
}

func ledgerLatestChangeSeq(t testing.TB, h *statsHarness) int64 {
	t.Helper()
	var seq int64
	if err := h.DB().Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&seq).Error; err != nil {
		t.Fatalf("reading latest ledger change: %v", err)
	}
	return seq
}

func flushTelemetryUntil(t *testing.T, h *statsHarness, what string, wantEvents int64) {
	t.Helper()
	h.clk.Advance(5 * time.Second)
	latest := ledgerLatestChangeSeq(t, h)
	deadline := time.Now().Add(30 * time.Second)
	for {
		count := telemetryEventCount(t, h)
		seq := telemetryStoredLedgerSeq(t, h)
		if count >= wantEvents && seq >= latest && h.inst.Idle() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %d telemetry events, ledger_seq %d/%d, idle %v",
				what, count, seq, latest, h.inst.Idle())
		}
		h.clk.Advance(100 * time.Millisecond)
		time.Sleep(5 * time.Millisecond)
	}
}

func flushTelemetryLedger(t *testing.T, h *statsHarness) {
	t.Helper()
	flushTelemetryUntil(t, h, "telemetry ledger sync", 0)
}

func logStartDiagnostics(t testing.TB, diagnostics *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
}
