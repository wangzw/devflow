package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

type trainStatusWire struct {
	Target     string            `json:"target"`
	TargetHead string            `json:"target_head"`
	NextBase   string            `json:"next_base"`
	ObservedAt time.Time         `json:"observed_at"`
	Cursor     int64             `json:"cursor"`
	Paused     json.RawMessage   `json:"paused"`
	Segments   []json.RawMessage `json:"segments"`
}

func decodeTrainStatus(t *testing.T, body json.RawMessage) trainStatusWire {
	t.Helper()
	var status trainStatusWire
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("decode train.status body %s: %v", body, err)
	}
	return status
}

func trainPausedState(t *testing.T, raw json.RawMessage) (bool, string) {
	t.Helper()
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "false" || trimmed == "null" {
		return false, ""
	}
	var paused struct {
		Since  string `json:"since"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &paused); err != nil {
		t.Fatalf("decode paused %s: %v", raw, err)
	}
	if paused.Since == "" {
		t.Errorf("paused object lacks since: %s", raw)
	}
	return true, paused.Reason
}

func requireTrainOK(t *testing.T, result Result, tool string) json.RawMessage {
	t.Helper()
	if result.Err != nil {
		t.Fatalf("%s failed: %v", tool, result.Err)
	}
	if result.Status != http.StatusOK {
		t.Fatalf("%s status = %d code %q, want 200; body %s", tool, result.Status, result.Code, result.Body)
	}
	return result.Body
}

func trainPause(t *testing.T, session *FakeSession, target, reason, by string) Result {
	t.Helper()
	return session.CallRaw("train.pause", map[string]any{
		"target": target,
		"body":   map[string]any{"reason": reason, "requested_by": by},
	})
}

func trainResume(t *testing.T, session *FakeSession, target, reason, by string) Result {
	t.Helper()
	return session.CallRaw("train.resume", map[string]any{
		"target": target,
		"body":   map[string]any{"reason": reason, "requested_by": by},
	})
}

func harnessHTTPGet(t *testing.T, url string) (int, []byte) {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", url, err)
	}
	return resp.StatusCode, body
}

func installFailingGHForHarness(t *testing.T, secret string) string {
	t.Helper()
	binDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "gh-invoked")
	script := "#!/bin/sh\n" +
		"printf 'invoked\\n' >> " + strconv.Quote(marker) + "\n" +
		"printf '%s\\n' " + strconv.Quote(secret) + "\n" +
		"printf '%s rejected\\n' " + strconv.Quote(secret) + " >&2\n" +
		"exit 1\n"
	ghPath := filepath.Join(binDir, "gh")
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write failing gh: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MERGE_TRAIN_GITHUB_TOKEN", secret+"-merge-train-env")
	return marker
}

func failingGHInvocationCount(t *testing.T, marker string) int {
	t.Helper()
	raw, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read gh marker %s: %v", marker, err)
	}
	return strings.Count(string(raw), "invoked\n")
}

func assertNoTrainSecret(t *testing.T, h *Harness, body []byte, secrets ...string) {
	t.Helper()
	texts := map[string]string{
		"response": string(body),
		"stderr":   h.stderr.String(),
	}
	if raw, err := os.ReadFile(filepath.Join(h.DataDir(), "logs", "devflow.log")); err == nil {
		texts["log"] = string(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read service log: %v", err)
	}
	for label, text := range texts {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(text, secret) {
				t.Errorf("%s leaks secret %q: %s", label, secret, text)
			}
		}
	}
}

// TestTrainHarnessStartsWithManifestTools checks the real train module is
// assembled and exposes exactly the repository's train MCP manifest tools.
// The plan text mentions "12 train tools"; internal/train/mcp/tools.json
// declares 11 MCP tools (train.watch is SSE-only and omitted, and train.event
// is an event type, not a tool).
func TestTrainHarnessStartsWithManifestTools(t *testing.T) {
	manifest := loadTrainToolsManifest(t)
	if len(manifest.Tools) != 11 {
		t.Fatalf("%s declares %d MCP tools, want 11 (train.watch is SSE-only and train.event is an event type)",
			trainToolsManifestPath, len(manifest.Tools))
	}
	want := trainManifestToolNames(manifest)
	for _, name := range want {
		if name == "train.watch" {
			t.Fatalf("%s declares SSE-only train.watch as an MCP tool", trainToolsManifestPath)
		}
	}

	h := NewHarness(t, WithTrain())
	h.Start()
	if !h.Config().TrainEnabled {
		t.Fatal("Harness with WithTrain has TrainEnabled false")
	}
	_ = Resolve[train.ManagerService](h)

	session := Connect(t, h.URL(), "train-harness-tools")
	t.Cleanup(session.Exit)
	tools, err := session.Tools()
	if err != nil {
		t.Fatalf("Tools() error = %v", err)
	}
	byName := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range want {
		if _, ok := byName[name]; !ok {
			t.Errorf("Harness with train lacks MCP tool %s", name)
		}
	}
	for name := range byName {
		if strings.HasPrefix(name, "train.") && !strings.Contains("\x00"+strings.Join(want, "\x00")+"\x00", "\x00"+name+"\x00") {
			t.Errorf("Harness exposed unexpected train tool %s", name)
		}
		if strings.Contains(name, "merge-train") {
			t.Errorf("Harness exposed legacy merge-train tool name %s", name)
		}
	}
	if _, ok := byName["train.watch"]; ok {
		t.Error("Harness exposed SSE-only train.watch as an MCP tool")
	}
	h.Stop()
}

// TestTrainHarnessDefaultTrainConfigDefaults checks the explicitly
// baseline-off Harness keeps train and observe disabled even though production
// LoadConfig defaults both on, and that a Harness with WithTrain keeps the
// production train.DefaultConfig values.
func TestTrainHarnessDefaultTrainConfigDefaults(t *testing.T) {
	t.Run("Harness baseline-off", func(t *testing.T) {
		h := NewHarness(t)
		h.Start()
		if h.Config().TrainEnabled || h.Config().Observe.Enabled {
			t.Fatalf("baseline-off Harness enabled train=%v observe=%v, want false/false",
				h.Config().TrainEnabled, h.Config().Observe.Enabled)
		}
		h.Stop()
	})
	t.Run("train enabled defaults", func(t *testing.T) {
		h := NewHarness(t, WithTrain())
		h.Start()
		if !h.Config().TrainEnabled {
			t.Fatal("Harness with WithTrain did not enable train")
		}
		project := external.Project{Name: "acme/widget", Target: "main"}
		cfg, err := h.Config().EffectiveTrainConfig(project)
		if err != nil {
			t.Fatalf("EffectiveTrainConfig(default) error = %v", err)
		}
		if cfg.PollInterval != 20*time.Second || cfg.MaxTargets != 64 || cfg.TrainCapacity != 8 ||
			cfg.FailureTimeout != 30*time.Minute || len(cfg.AllowedTargets) != 1 || cfg.AllowedTargets[0] != "main" {
			t.Errorf("default train config = %+v, want production train.DefaultConfig defaults", cfg)
		}
		h.Stop()
	})
}

// TestTrainHarnessConfigOverride checks WithTrainConfig overrides each
// project's effective train configuration.
func TestTrainHarnessConfigOverride(t *testing.T) {
	project := external.Project{Name: "acme/widget", Target: "main"}
	h := NewHarness(t,
		WithTrain(),
		WithTrainConfig(func(c *train.Config) {
			c.PollInterval = 7 * time.Second
			c.TrainCapacity = 3
			c.AllowedTargets = []string{"main", "release/*"}
		}),
	)
	h.Start()
	h.Register(project.Name, project.Target)
	session := h.Session(project.Name, "architect")
	body := requireTrainOK(t, session.Call("train.config", nil), "train.config")
	var reply struct {
		DefaultTarget  string   `json:"default_target"`
		AllowedTargets []string `json:"allowed_targets"`
		TrainCapacity  int      `json:"train_capacity"`
		PollInterval   string   `json:"poll_interval"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatalf("decode train.config %s: %v", body, err)
	}
	if reply.DefaultTarget != "main" || reply.TrainCapacity != 3 || reply.PollInterval != "7s" ||
		len(reply.AllowedTargets) != 2 || reply.AllowedTargets[0] != "main" || reply.AllowedTargets[1] != "release/*" {
		t.Errorf("train.config = %+v, want main, capacity 3, poll 7s, allowed [main release/*]", reply)
	}
	h.Stop()
}

// TestTrainHarnessLazyAuthAndRedaction checks the service starts with train
// enabled without calling gh or GitHub, and that a GitHub-backed train
// operation invokes the fake gh lazily, fails when gh fails, and redacts the
// credential from the response, diagnostics and log. MERGE_TRAIN_GITHUB_TOKEN
// is not consulted.
func TestTrainHarnessLazyAuthAndRedaction(t *testing.T) {
	secret := "gho_train_harness_secret_do_not_leak_51d2"
	h := NewHarness(t, WithTrain())
	marker := installFailingGHForHarness(t, secret)
	h.Start()

	status, body := harnessHTTPGet(t, h.URL()+"/health")
	if status != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200; body %s", status, body)
	}
	if got := failingGHInvocationCount(t, marker); got != 0 {
		t.Fatalf("service invoked gh %d times at startup, want 0", got)
	}
	if requests := h.GitHub().Requests(); len(requests) != 0 {
		t.Fatalf("service called GitHub %d times at startup, want 0", len(requests))
	}

	clone := filepath.Join(t.TempDir(), "lazy-clone")
	registeredAt := h.Clock().Now().UTC()
	if err := h.DB().Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		424242, "acme/lazy", "main", strings.Repeat("c", 40), clone, registeredAt,
	).Error; err != nil {
		t.Fatalf("seed lazy project: %v", err)
	}
	if got := failingGHInvocationCount(t, marker); got != 0 {
		t.Fatalf("gh invoked %d times before any train GitHub operation, want 0", got)
	}

	status, body = harnessHTTPGet(t, h.URL()+"/api/v1/trains/main/status?project=acme/lazy")
	if status == http.StatusOK {
		t.Fatalf("train.status with failing gh succeeded, want an error; body %s", body)
	}
	if got := failingGHInvocationCount(t, marker); got == 0 {
		t.Fatalf("train.status did not invoke gh lazily")
	}
	if requests := h.GitHub().Requests(); len(requests) != 0 {
		t.Fatalf("failed auth still sent %d GitHub requests, want 0", len(requests))
	}
	assertNoTrainSecret(t, h, body, secret, secret+"-merge-train-env")

	status, body = harnessHTTPGet(t, h.URL()+"/health")
	if status != http.StatusOK {
		t.Fatalf("GET /health after auth failure = %d, want 200; body %s", status, body)
	}
	h.Stop()
}

// TestTrainHarnessFakeGHTokenAndSessionDefault checks the sandbox fake gh token
// authenticates a private FakeGitHub repository for train operations and that a
// session registered with a project resolves train tools without an explicit
// project argument.
func TestTrainHarnessFakeGHTokenAndSessionDefault(t *testing.T) {
	project := "acme/private"
	h := NewHarness(t, WithTrain())
	repo := h.Repo(project)
	details, ok := h.GitHub().RepoDetails(project)
	if !ok {
		t.Fatalf("RepoDetails(%q) missing", project)
	}
	h.GitHub().SetRepo(project, fakegithub.Repo{
		ID:            details.ID,
		DefaultBranch: "main",
		Private:       true,
		Heads:         repo.RemoteHeads,
	})
	t.Setenv("MERGE_TRAIN_GITHUB_TOKEN", "must-not-be-used")
	h.Start()
	h.Register(project, "main")
	session := h.Session(project, "architect")

	body := requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status")
	status := decodeTrainStatus(t, body)
	wantHead := repo.RemoteHeads()["main"]
	if wantHead == "" {
		t.Fatal("sandbox remote main head is empty")
	}
	if status.Target != "main" || status.TargetHead != wantHead {
		t.Errorf("train.status = target %q head %q, want main %s", status.Target, status.TargetHead, wantHead)
	}
	ext := Resolve[external.Service](h)
	token, err := ext.Token(context.Background())
	if err != nil {
		t.Fatalf("external Token() error = %v", err)
	}
	if token != sandbox.Token {
		t.Errorf("external Token() = %q, want sandbox fake gh token", token)
	}
	assertNoTrainSecret(t, h, body, sandbox.Token)

	// A session default project is used for writes too.
	res := trainPause(t, session, "main", "session default", "architect")
	requireTrainOK(t, res, "train.pause")
	body = requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status")
	paused, reason := trainPausedState(t, decodeTrainStatus(t, body).Paused)
	if !paused || reason != "session default" {
		t.Errorf("paused = %v (%q), want true (session default)", paused, reason)
	}
	h.Stop()
}

// TestTrainHarnessHTTPProjectScope checks HTTP train calls without a session
// require project and unknown projects are rejected, while session defaults
// remain scoped to the session's project.
func TestTrainHarnessHTTPProjectScope(t *testing.T) {
	h := NewHarness(t, WithTrain())
	h.Start()
	h.Register("acme/alpha", "main")

	status, body := harnessHTTPGet(t, h.URL()+"/api/v1/trains/main/status")
	if status != http.StatusBadRequest {
		t.Errorf("GET status without project or session = %d, want 400; body %s", status, body)
	}
	status, body = harnessHTTPGet(t, h.URL()+"/api/v1/trains/main/status?project=acme/unknown")
	if status != http.StatusNotFound {
		t.Errorf("GET status for unknown project = %d, want 404; body %s", status, body)
	}
	status, body = harnessHTTPGet(t, h.URL()+"/api/v1/trains/main/status?project=acme/alpha")
	if status != http.StatusOK {
		t.Errorf("GET status for explicit project = %d, want 200; body %s", status, body)
	}
	h.Stop()
}

// TestTrainHarnessTwoProjectsIndependent checks train state, pause state and
// events stay per project, and that WithWritableProjects enables writes and the
// sandbox remote bridge only for the named project.
func TestTrainHarnessTwoProjectsIndependent(t *testing.T) {
	alpha := "acme/alpha"
	beta := "acme/beta"
	h := NewHarness(t, WithTrain(), WithWritableProjects(alpha))
	h.Start()
	alphaRepo := h.Repo(alpha)
	betaRepo := h.Repo(beta)
	if !h.GitHub().WritesEnabled(alpha) {
		t.Fatal("WithWritableProjects did not enable writes for alpha")
	}
	if h.GitHub().WritesEnabled(beta) {
		t.Fatal("WithWritableProjects enabled writes for unlisted beta")
	}
	h.Register(alpha, "main")
	h.Register(beta, "main")
	betaClone := betaRepo.Path()
	betaHead := betaRepo.Commit(betaClone, map[string]string{"beta.txt": "beta\n"})
	betaRepo.Push(betaClone, "main")
	alphaHead := alphaRepo.RemoteHeads()["main"]
	if alphaHead == "" || betaHead == "" || alphaHead == betaHead {
		t.Fatalf("heads alpha=%q beta=%q, want distinct non-empty commits", alphaHead, betaHead)
	}
	if details, ok := h.GitHub().RepoDetails(alpha); !ok || !details.WriteEnabled || details.Remote != alphaRepo {
		t.Errorf("alpha RepoDetails = %+v, want writable with remote bridge", details)
	}
	if details, ok := h.GitHub().RepoDetails(beta); !ok || details.WriteEnabled || details.Remote != nil {
		t.Errorf("beta RepoDetails = %+v, want read-only without remote bridge", details)
	}

	alphaSession := h.Session(alpha, "architect-alpha")
	betaSession := h.Session(beta, "architect-beta")
	alphaBody := requireTrainOK(t, alphaSession.Call("train.status", map[string]any{"target": "main"}), "train.status alpha")
	betaBody := requireTrainOK(t, betaSession.Call("train.status", map[string]any{"target": "main"}), "train.status beta")
	alphaStatus := decodeTrainStatus(t, alphaBody)
	betaStatus := decodeTrainStatus(t, betaBody)
	if alphaStatus.TargetHead != alphaHead {
		t.Errorf("alpha target_head = %q, want %q", alphaStatus.TargetHead, alphaHead)
	}
	if betaStatus.TargetHead != betaHead {
		t.Errorf("beta target_head = %q, want %q", betaStatus.TargetHead, betaHead)
	}

	requireTrainOK(t, trainPause(t, alphaSession, "main", "alpha hold", "architect-alpha"), "train.pause alpha")
	alphaBody = requireTrainOK(t, alphaSession.Call("train.status", map[string]any{"target": "main"}), "train.status alpha")
	betaBody = requireTrainOK(t, betaSession.Call("train.status", map[string]any{"target": "main"}), "train.status beta")
	if paused, reason := trainPausedState(t, decodeTrainStatus(t, alphaBody).Paused); !paused || reason != "alpha hold" {
		t.Errorf("alpha paused = %v (%q), want true alpha hold", paused, reason)
	}
	if paused, reason := trainPausedState(t, decodeTrainStatus(t, betaBody).Paused); paused || reason != "" {
		t.Errorf("beta paused = %v (%q), want false", paused, reason)
	}

	alphaEvents := requireTrainOK(t, alphaSession.Call("train.events", map[string]any{"target": "main", "since": "0"}), "train.events alpha")
	betaEvents := requireTrainOK(t, betaSession.Call("train.events", map[string]any{"target": "main", "since": "0"}), "train.events beta")
	var alphaPage, betaPage struct {
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal(alphaEvents, &alphaPage); err != nil {
		t.Fatalf("decode alpha events %s: %v", alphaEvents, err)
	}
	if err := json.Unmarshal(betaEvents, &betaPage); err != nil {
		t.Fatalf("decode beta events %s: %v", betaEvents, err)
	}
	pausedReasons := 0
	for _, event := range alphaPage.Events {
		if event.Type == "target_paused" {
			pausedReasons++
			if event.Reason != "alpha hold" {
				t.Errorf("alpha target_paused reason = %q, want alpha hold", event.Reason)
			}
		}
		if event.Type == "target_paused" && event.RequestedBy == "architect-beta" {
			t.Errorf("alpha events contain beta actor: %+v", event)
		}
	}
	if pausedReasons != 1 {
		t.Errorf("alpha target_paused events = %d, want 1", pausedReasons)
	}
	for _, event := range betaPage.Events {
		if event.Type == "target_paused" || event.Reason == "alpha hold" {
			t.Errorf("beta events leak alpha state: %+v", event)
		}
	}
	h.WaitTrainIdle()
	h.Stop()
}

// TestTrainHarnessRestartKeepsPortDataAndConfig checks Restart keeps the bound
// URL, data, train options and FakeSession reconnection.
func TestTrainHarnessRestartKeepsPortDataAndConfig(t *testing.T) {
	project := "acme/restart"
	h := NewHarness(t,
		WithTrain(),
		WithWritableProjects(project),
		WithTrainConfig(func(c *train.Config) { c.PollInterval = 7 * time.Second }),
	)
	h.Start()
	h.Register(project, "main")
	session := h.Session(project, "architect")
	requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status")
	requireTrainOK(t, trainPause(t, session, "main", "before restart", "architect"), "train.pause")
	firstURL := h.URL()
	firstKey := session.Key()

	h.Restart()
	if got := h.URL(); got != firstURL {
		t.Fatalf("URL after Restart = %q, want %q", got, firstURL)
	}
	if !h.Config().TrainEnabled {
		t.Fatal("Restart disabled train")
	}
	if session.Key() != firstKey {
		t.Fatalf("session key changed across Restart")
	}
	body := requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status after Restart")
	if paused, reason := trainPausedState(t, decodeTrainStatus(t, body).Paused); !paused || reason != "before restart" {
		t.Errorf("paused after Restart = %v (%q), want true before restart", paused, reason)
	}
	configBody := requireTrainOK(t, session.Call("train.config", nil), "train.config after Restart")
	var configReply struct {
		PollInterval string `json:"poll_interval"`
	}
	if err := json.Unmarshal(configBody, &configReply); err != nil {
		t.Fatalf("decode train.config after Restart %s: %v", configBody, err)
	}
	if configReply.PollInterval != "7s" {
		t.Errorf("poll_interval after Restart = %q, want 7s", configReply.PollInterval)
	}
	h.SyncTrain(project, "main")
	h.WaitTrainIdle()
	h.Stop()
}

// TestTrainHarnessHelpers checks SyncTrain observes a changed target head,
// WaitForEvent finds persisted pause and resume events, WaitTrainIdle returns,
// and the manual clock advances through Elapse without real sleeps.
func TestTrainHarnessHelpers(t *testing.T) {
	project := "acme/sync"
	h := NewHarness(t,
		WithTrain(),
		WithWritableProjects(project),
		WithTrainConfig(func(c *train.Config) { c.PollInterval = 30 * time.Second }),
	)
	h.Start()
	h.Register(project, "main")
	session := h.Session(project, "engineer-1")
	repo := h.Repo(project)
	initialHead := repo.RemoteHeads()["main"]

	h.SyncTrain(project, "main")
	body := requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status")
	status := decodeTrainStatus(t, body)
	if status.TargetHead != initialHead {
		t.Fatalf("target_head after first SyncTrain = %q, want %q", status.TargetHead, initialHead)
	}

	clone := repo.Path()
	nextHead := repo.Commit(clone, map[string]string{"next.txt": "next\n"})
	repo.Push(clone, "main")
	h.SyncTrain(project, "main")
	body = requireTrainOK(t, session.Call("train.status", map[string]any{"target": "main"}), "train.status after sync")
	status = decodeTrainStatus(t, body)
	if status.TargetHead != nextHead {
		t.Fatalf("target_head after second SyncTrain = %q, want %q", status.TargetHead, nextHead)
	}
	if status.ObservedAt.IsZero() {
		t.Fatal("observed_at after SyncTrain is zero")
	}

	requireTrainOK(t, trainPause(t, session, "main", "hold", "engineer-1"), "train.pause")
	requireTrainOK(t, trainResume(t, session, "main", "go", "engineer-1"), "train.resume")
	h.WaitTrainIdle()

	pausedEvent := h.WaitForEvent(project, func(event Event) bool {
		return event.Type == "target_paused" && event.Reason == "hold"
	})
	if pausedEvent.ID <= 0 || pausedEvent.Target != "main" || pausedEvent.Reason != "hold" {
		t.Errorf("paused event = %+v, want positive id, target main and reason hold", pausedEvent)
	}
	resumedEvent := h.WaitForEvent(project, func(event Event) bool {
		return event.Type == "target_resumed" && event.Reason == "go"
	})
	if resumedEvent.ID <= 0 || resumedEvent.Target != "main" || resumedEvent.Reason != "go" {
		t.Errorf("resumed event = %+v, want positive id, target main and reason go", resumedEvent)
	}
	if resumedEvent.ID <= pausedEvent.ID {
		t.Errorf("resumed event id %d <= paused event id %d", resumedEvent.ID, pausedEvent.ID)
	}

	before := h.Clock().Now()
	h.Elapse(30 * time.Second)
	if got, want := h.Clock().Now(), before.Add(30*time.Second); !got.Equal(want) {
		t.Errorf("clock after Elapse = %v, want %v", got, want)
	}
	h.WaitTrainIdle()
	h.Stop()
}
