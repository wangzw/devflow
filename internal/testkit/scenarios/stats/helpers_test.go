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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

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

func requireNoStore(t testing.TB, header http.Header) {
	t.Helper()
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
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

func updateIntroducedBy(t testing.TB, s *testkit.FakeSession, item int64, introducedBy map[string]any) {
	t.Helper()
	callTool(t, s, "ledger.update", map[string]any{
		"item":          strconv.FormatInt(item, 10),
		"introduced_by": introducedBy,
	}, nil)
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

type anomalyListOutput struct {
	Anomalies []struct {
		ID   int64  `json:"id"`
		Kind string `json:"kind"`
		Item *struct {
			ID int64 `json:"id"`
		} `json:"item"`
		Text       string    `json:"text"`
		Since      time.Time `json:"since"`
		Recipients []string  `json:"recipients"`
	} `json:"anomalies"`
}

type anomalyInfo struct {
	ID         int64
	Kind       string
	ItemID     int64
	Text       string
	Recipients []string
}

func listAnomalies(t testing.TB, s *testkit.FakeSession, project string) []anomalyInfo {
	t.Helper()
	args := map[string]any{}
	if project != "" {
		args["project"] = project
	}
	var out anomalyListOutput
	callTool(t, s, "reconcile.list", args, &out)
	result := make([]anomalyInfo, 0, len(out.Anomalies))
	for _, a := range out.Anomalies {
		var itemID int64
		if a.Item != nil {
			itemID = a.Item.ID
		}
		result = append(result, anomalyInfo{
			ID: a.ID, Kind: a.Kind, ItemID: itemID, Text: a.Text,
			Recipients: append([]string(nil), a.Recipients...),
		})
	}
	return result
}

func dismissAnomaly(t testing.TB, s *testkit.FakeSession, id int64, reason string) {
	t.Helper()
	var out struct {
		Dismissed []int64 `json:"dismissed"`
		Gone      []int64 `json:"gone"`
	}
	callTool(t, s, "reconcile.dismiss", map[string]any{
		"ids": []int64{id}, "reason": reason,
	}, &out)
	if len(out.Dismissed) != 1 || out.Dismissed[0] != id || len(out.Gone) != 0 {
		t.Fatalf("reconcile.dismiss(%d) = %+v, want dismissed [%d]", id, out, id)
	}
}

func findOriginAnomaly(list []anomalyInfo, kind string, itemID int64) (anomalyInfo, bool) {
	for _, a := range list {
		if a.Kind == kind && a.ItemID == itemID {
			return a, true
		}
	}
	return anomalyInfo{}, false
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

func mergeCommitBranch(t *testing.T, h *statsHarness, project, branch string, files map[string]string) (commit, base string) {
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
	target := strings.TrimSpace(out)
	if _, checkoutErr := repo.Git(dir, "checkout", "-q", "-b", branch, target); checkoutErr != nil {
		t.Fatalf("creating branch %s: %v", branch, checkoutErr)
	}
	base = repo.Commit(dir, files)
	treeOut, err := repo.Git(dir, "rev-parse", base+"^{tree}")
	if err != nil {
		t.Fatalf("reading branch tree: %v", err)
	}
	rootsOut, err := repo.Git(dir, "rev-list", "--max-parents=0", base)
	if err != nil || strings.TrimSpace(rootsOut) == "" {
		t.Fatalf("reading root commit: %v (output %q)", err, rootsOut)
	}
	root := strings.Fields(rootsOut)[0]
	mergeOut, err := repo.Git(dir, "commit-tree", strings.TrimSpace(treeOut),
		"-p", base, "-p", root, "-m", "merge commit")
	if err != nil {
		t.Fatalf("creating merge commit: %v", err)
	}
	commit = strings.TrimSpace(mergeOut)
	if _, err := repo.Git(dir, "update-ref", "refs/heads/"+branch, commit); err != nil {
		t.Fatalf("updating branch %s to merge commit: %v", branch, err)
	}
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

func (s *gitShim) setRevList(fail bool) {
	value := "pass"
	if fail {
		value = "fail"
	}
	if err := os.WriteFile(s.revListGate, []byte(value), 0o600); err != nil {
		panic("writing rev-list gate: " + err.Error())
	}
}

func (s *gitShim) setBlameHold(hold bool) {
	value := "pass"
	if hold {
		value = "hold"
	}
	if err := os.WriteFile(s.blameGate, []byte(value), 0o600); err != nil {
		panic("writing blame gate: " + err.Error())
	}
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

func currentOriginTrace(t testing.TB, show showItemOutput) showTrace {
	t.Helper()
	for _, trace := range show.OriginTraces {
		if trace.Current {
			return trace
		}
	}
	t.Fatalf("unit %d has no current origin trace: %+v", show.Item.ID, show.OriginTraces)
	return showTrace{}
}

func waitShow(t testing.TB, s *testkit.FakeSession, ref, what string, cond func(showItemOutput) bool) showItemOutput {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last showItemOutput
	for {
		last = showItem(t, s, ref)
		if cond(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s on unit %s: %+v", what, ref, last)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func originRowByItem(t *testing.T, report statsapi.OriginsReport, itemID int64) statsapi.OriginRow {
	t.Helper()
	for _, row := range report.Units {
		if int64(row.Item.ID) == itemID {
			return row
		}
	}
	t.Fatalf("origin report has no unit %d: %+v", itemID, report.Units)
	return statsapi.OriginRow{}
}

func newQuietHarness(t *testing.T, start time.Time) *statsHarness {
	t.Helper()
	return startStatsHarness(t, start, func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	})
}

func sameIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func logStartDiagnostics(t testing.TB, diagnostics *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics.String(), "\n"), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
}
