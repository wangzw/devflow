package l3

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

func trainFixtureGitHubRequest(t *testing.T, f *trainFixture, method, path string, body any) trainFixtureResponse {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encoding %s %s body: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, f.GitHub().URL()+path, reader)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s %s response: %v", method, path, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing %s %s response: %v", method, path, closeErr)
	}
	return trainFixtureResponse{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: raw}
}

func TestTrainFixtureConfigAndBridge(t *testing.T) {
	const (
		alpha = "acme/alpha"
		beta  = "acme/beta"
	)
	concurrency := 4
	f := newTrainFixture(t,
		withTrainWritable(alpha),
		withTrainConfig(func(c *train.Config) {
			c.MaxTargets = 7
			c.TrainCapacity = 5
			c.AllowedTargets = []string{"main", "release/*"}
			c.PollInterval = 90 * time.Minute
			c.FailureTimeout = 3 * time.Hour
			c.MaxConcurrentJobs = &concurrency
			c.SelfHostedLabels = []string{"gpu"}
		}),
		withTrainProjectConfig(beta, func(c *train.Config) {
			c.AllowedTargets = []string{"develop"}
			c.TrainCapacity = 3
		}),
		withTrainProcessConfig(func(c *processConfig) {
			c.WriteTimeout = 3 * time.Minute
			c.DrainTimeout = 7 * time.Second
			c.LogLevel = "debug"
		}),
	)

	cfg, err := host.LoadConfig(f.configPath)
	if err != nil {
		t.Fatalf("host.LoadConfig(%s): %v", f.configPath, err)
	}
	if !cfg.TrainEnabled {
		t.Error("TrainEnabled = false, want true")
	}
	if got, want := filepath.Clean(cfg.DataDir), filepath.Clean(f.dataDir); got != want {
		t.Errorf("DataDir = %q, want %q", got, want)
	}
	if cfg.Address != f.address {
		t.Errorf("Address = %q, want %q", cfg.Address, f.address)
	}
	if cfg.External.GitHubAPI != f.GitHub().URL() {
		t.Errorf("External.GitHubAPI = %q, want %q", cfg.External.GitHubAPI, f.GitHub().URL())
	}
	if cfg.External.PollInterval != time.Hour {
		t.Errorf("External.PollInterval = %s, want 1h", cfg.External.PollInterval)
	}
	if cfg.Reconcile.Interval != time.Hour {
		t.Errorf("Reconcile.Interval = %s, want 1h", cfg.Reconcile.Interval)
	}
	if cfg.WriteTimeout != 3*time.Minute || cfg.Drain != 7*time.Second {
		t.Errorf("WriteTimeout/Drain = %s/%s, want 3m/7s", cfg.WriteTimeout, cfg.Drain)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want debug", cfg.LogLevel)
	}

	alphaEffective, err := cfg.EffectiveTrainConfig(external.Project{Name: alpha, Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(%s): %v", alpha, err)
	}
	if alphaEffective.DefaultTarget != "main" {
		t.Errorf("alpha DefaultTarget = %q, want main", alphaEffective.DefaultTarget)
	}
	if alphaEffective.MaxTargets != 7 {
		t.Errorf("alpha MaxTargets = %d, want 7", alphaEffective.MaxTargets)
	}
	if alphaEffective.TrainCapacity != 5 {
		t.Errorf("alpha TrainCapacity = %d, want 5", alphaEffective.TrainCapacity)
	}
	if !slices.Equal(alphaEffective.AllowedTargets, []string{"main", "release/*"}) {
		t.Errorf("alpha AllowedTargets = %v, want [main release/*]", alphaEffective.AllowedTargets)
	}
	if alphaEffective.PollInterval != 90*time.Minute {
		t.Errorf("alpha PollInterval = %s, want 1h30m", alphaEffective.PollInterval)
	}
	if alphaEffective.FailureTimeout != 3*time.Hour {
		t.Errorf("alpha FailureTimeout = %s, want 3h", alphaEffective.FailureTimeout)
	}
	if alphaEffective.MaxConcurrentJobs == nil || *alphaEffective.MaxConcurrentJobs != 4 {
		t.Errorf("alpha MaxConcurrentJobs = %v, want 4", alphaEffective.MaxConcurrentJobs)
	}
	if !slices.Equal(alphaEffective.SelfHostedLabels, []string{"gpu"}) {
		t.Errorf("alpha SelfHostedLabels = %v, want [gpu]", alphaEffective.SelfHostedLabels)
	}

	betaEffective, err := cfg.EffectiveTrainConfig(external.Project{Name: beta, Target: "develop"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(%s): %v", beta, err)
	}
	if betaEffective.DefaultTarget != "develop" {
		t.Errorf("beta DefaultTarget = %q, want develop", betaEffective.DefaultTarget)
	}
	if betaEffective.MaxTargets != 7 || betaEffective.TrainCapacity != 3 {
		t.Errorf("beta MaxTargets/TrainCapacity = %d/%d, want 7/3", betaEffective.MaxTargets, betaEffective.TrainCapacity)
	}
	if !slices.Equal(betaEffective.AllowedTargets, []string{"develop"}) {
		t.Errorf("beta AllowedTargets = %v, want [develop]", betaEffective.AllowedTargets)
	}
	if betaEffective.PollInterval != 90*time.Minute {
		t.Errorf("beta PollInterval = %s, want inherited 1h30m", betaEffective.PollInterval)
	}
	if betaEffective.MaxConcurrentJobs == nil || *betaEffective.MaxConcurrentJobs != 4 {
		t.Errorf("beta MaxConcurrentJobs = %v, want inherited 4", betaEffective.MaxConcurrentJobs)
	}
	if betaEffective.SelfHostedLabels == nil || !slices.Equal(betaEffective.SelfHostedLabels, []string{"gpu"}) {
		t.Errorf("beta SelfHostedLabels = %v, want inherited [gpu]", betaEffective.SelfHostedLabels)
	}
	upperCase, err := cfg.EffectiveTrainConfig(external.Project{Name: "ACME/BETA", Target: "develop"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(ACME/BETA): %v", err)
	}
	if upperCase.TrainCapacity != 3 || !slices.Equal(upperCase.AllowedTargets, []string{"develop"}) {
		t.Errorf("case-insensitive beta override = %+v, want TrainCapacity 3 and AllowedTargets [develop]", upperCase)
	}

	gammaEffective, err := cfg.EffectiveTrainConfig(external.Project{Name: "acme/gamma", Target: "main"})
	if err != nil {
		t.Fatalf("EffectiveTrainConfig(acme/gamma): %v", err)
	}
	if !slices.Equal(gammaEffective.AllowedTargets, []string{"main", "release/*"}) {
		t.Errorf("gamma AllowedTargets = %v, want inherited [main release/*]", gammaEffective.AllowedTargets)
	}
	if gammaEffective.TrainCapacity != 5 {
		t.Errorf("gamma TrainCapacity = %d, want inherited 5", gammaEffective.TrainCapacity)
	}
	if gammaEffective.MaxTargets != 7 {
		t.Errorf("gamma MaxTargets = %d, want inherited 7", gammaEffective.MaxTargets)
	}

	if got := trainFixtureTargetPath("release/v1"); got != "release~v1" {
		t.Errorf("trainFixtureTargetPath(release/v1) = %q, want release~v1", got)
	}

	if !f.Writable(alpha) || f.Writable(beta) {
		t.Errorf("Writable(alpha, beta) = %v, %v; want true, false", f.Writable(alpha), f.Writable(beta))
	}
	alphaRepo := f.Repo(alpha)
	alphaDetails, ok := f.GitHub().RepoDetails(alpha)
	if !ok {
		t.Fatal("FakeGitHub has no details for writable alpha")
	}
	if !alphaDetails.WriteEnabled || alphaDetails.Remote != alphaRepo {
		t.Errorf("alpha FakeGitHub wiring WriteEnabled=%v Remote=%p, want true and %p", alphaDetails.WriteEnabled, alphaDetails.Remote, alphaRepo)
	}
	if !f.GitHub().WritesEnabled(alpha) {
		t.Error("FakeGitHub writes disabled for alpha")
	}

	betaRepo := f.Repo(beta)
	betaDetails, ok := f.GitHub().RepoDetails(beta)
	if !ok {
		t.Fatal("FakeGitHub has no details for read-only beta")
	}
	if betaDetails.WriteEnabled || betaDetails.Remote != nil {
		t.Errorf("beta FakeGitHub wiring WriteEnabled=%v Remote=%v, want false and nil", betaDetails.WriteEnabled, betaDetails.Remote)
	}
	if f.GitHub().WritesEnabled(beta) {
		t.Error("FakeGitHub writes enabled for read-only beta")
	}

	f.EnableWrites(beta)
	if !f.Writable(beta) {
		t.Error("Writable(beta) = false after EnableWrites")
	}
	betaDetails, ok = f.GitHub().RepoDetails(beta)
	if !ok {
		t.Fatal("FakeGitHub has no details for beta after EnableWrites")
	}
	if !betaDetails.WriteEnabled || betaDetails.Remote != betaRepo {
		t.Errorf("beta FakeGitHub wiring after EnableWrites WriteEnabled=%v Remote=%p, want true and %p", betaDetails.WriteEnabled, betaDetails.Remote, betaRepo)
	}

	clone := alphaRepo.Path()
	nextHead := alphaRepo.Commit(clone, map[string]string{"fixture.txt": "bridge\n"})
	patch := trainFixtureGitHubRequest(t, f, http.MethodPatch, "/repos/"+alpha+"/git/refs/heads/main", map[string]any{
		"sha":   nextHead,
		"force": false,
	})
	if patch.Status != http.StatusOK {
		t.Fatalf("PATCH refs/heads/main answered %d: %s", patch.Status, patch.Body)
	}
	head, known := alphaRepo.RemoteHead("main")
	if !known || head != nextHead {
		t.Errorf("remote main after PATCH = %q (%v), want %q", head, known, nextHead)
	}
	requests := f.GitHub().Requests()
	if len(requests) == 0 {
		t.Fatal("FakeGitHub recorded no PATCH request")
	}
	last := requests[len(requests)-1]
	if !last.Modelled || last.Method != http.MethodPatch || last.Status != http.StatusOK {
		t.Errorf("last FakeGitHub request = %+v, want modelled 200 PATCH", last)
	}
	f.AssertCloneClean(alpha)
}

func TestTrainFixtureProcessLifecycle(t *testing.T) {
	const project = "acme/alpha"
	f := newTrainFixture(t,
		withTrainWritable(project),
		withTrainFixtureTimeout(20*time.Second),
	)
	f.Start()

	if res := f.Request(http.MethodGet, "/health", nil, nil); res.Status != http.StatusOK {
		t.Fatalf("GET /health answered %d: %s", res.Status, res.Body)
	}
	if res := f.Request(http.MethodGet, "/ready", nil, nil); res.Status != http.StatusOK {
		t.Fatalf("GET /ready answered %d: %s", res.Status, res.Body)
	}
	if requests := f.GitHub().Requests(); len(requests) != 0 {
		t.Fatalf("FakeGitHub requests at startup = %+v, want none", requests)
	}

	f.Register(project, "main")
	if got := f.Target(project); got != "main" {
		t.Errorf("Target(%s) after Register = %q, want main", project, got)
	}
	session := f.Session(project, "engineer-1")
	watcher := f.NotifySession(project)
	var notifyAfter int64

	tools, err := session.Tools()
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var trainTools []string
	for _, tool := range tools {
		if strings.HasPrefix(tool.Name, "train.") {
			trainTools = append(trainTools, tool.Name)
		}
		if strings.Contains(tool.Name, "merge-train") || tool.Name == "train.watch" || tool.Name == "train.events" {
			t.Errorf("tools/list declared unexpected tool %q", tool.Name)
		}
	}
	sort.Strings(trainTools)
	wantTools := []string{
		"train.accept", "train.cancel", "train.claim", "train.config",
		"train.pause", "train.release", "train.report", "train.resume",
		"train.retry", "train.segment", "train.status", "train.submit",
		"train.sync",
	}
	if !slices.Equal(trainTools, wantTools) {
		t.Errorf("train tools = %v, want %v", trainTools, wantTools)
	}

	initializeResult := f.MCPCall("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "train-fixture-test", "version": "1"},
	}, "")
	var initialize struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(initializeResult, &initialize); err != nil {
		t.Fatalf("decoding initialize result %s: %v", initializeResult, err)
	}
	if initialize.ServerInfo.Name != "devflow" {
		t.Errorf("MCP serverInfo.name = %q, want devflow", initialize.ServerInfo.Name)
	}

	var mcpStatus train.StatusResponse
	session.Do(t, "train.status", map[string]any{"target": "main"}, &mcpStatus)
	if mcpStatus.Target != "main" {
		t.Errorf("MCP train.status target = %q, want main", mcpStatus.Target)
	}

	repo := f.Repo(project)
	initialHead, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("sandbox remote has no main branch")
	}
	f.SyncTrain(project, "")
	status := f.Status(project, "")
	if status.TargetHead != initialHead {
		t.Errorf("target_head after first SyncTrain = %q, want %q", status.TargetHead, initialHead)
	}
	if status.ObservedAt.IsZero() {
		t.Error("observed_at after SyncTrain is zero")
	}
	if status.Paused.Paused {
		t.Errorf("initial paused state = %+v, want false", status.Paused)
	}

	configReply := f.Config(project)
	if configReply.DefaultTarget != "main" {
		t.Errorf("train.config default_target = %q, want main", configReply.DefaultTarget)
	}
	if interval, err := time.ParseDuration(configReply.PollInterval); err != nil || interval != time.Hour {
		t.Errorf("train.config poll_interval = %q (%v), want 1h", configReply.PollInterval, err)
	}
	var targets int
	if err := f.DB().QueryRow(`SELECT COUNT(*) FROM train_targets`).Scan(&targets); err != nil {
		t.Fatalf("query train_targets: %v", err)
	}
	if targets < 1 {
		t.Errorf("train_targets rows = %d, want at least 1", targets)
	}

	clone := repo.Path()
	nextHead := repo.Commit(clone, map[string]string{"next.txt": "next\n"})
	repo.Push(clone, "main")
	f.SyncTrain(project, "main")
	status = f.Status(project, "main")
	if status.TargetHead != nextHead {
		t.Errorf("target_head after changed remote = %q, want %q", status.TargetHead, nextHead)
	}

	pauseResult := session.CallRaw("train.pause", map[string]any{
		"target": "main",
		"body":   map[string]any{"reason": "hold", "requested_by": "engineer-1"},
	})
	if pauseResult.Err != nil || pauseResult.Status != http.StatusOK {
		t.Fatalf("MCP train.pause = %+v, want 200", pauseResult)
	}
	pausedNotif := f.WaitNotification(watcher, &notifyAfter, "target paused hold", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, project, "main", "target-paused")
	})
	pausedEvent := f.EventForNotification(project, pausedNotif)
	if pausedEvent.ID <= 0 || pausedEvent.Target != "main" || pausedEvent.Type != "target_paused" || pausedEvent.Reason != "hold" {
		t.Errorf("paused event = %+v, want positive id, target main and reason hold", pausedEvent)
	}
	if st := f.Status(project, "main"); !st.Paused.Paused || st.Paused.Reason != "hold" {
		t.Errorf("status after pause = %+v, want paused hold", st.Paused)
	}

	resumePath := trainFixtureProjectPath("/api/v1/trains/targets/main/resume", project)
	resumeRes := f.Request(http.MethodPost, resumePath, nil, map[string]any{
		"reason":       "go",
		"requested_by": "engineer-1",
	})
	if resumeRes.Status != http.StatusOK {
		t.Fatalf("HTTP resume answered %d: %s", resumeRes.Status, resumeRes.Body)
	}
	resumedNotif := f.WaitNotification(watcher, &notifyAfter, "target resumed go", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, project, "main", "target-resumed")
	})
	resumedEvent := f.EventForNotification(project, resumedNotif)
	if resumedEvent.ID <= 0 || resumedEvent.Type != "target_resumed" || resumedEvent.Reason != "go" {
		t.Errorf("resumed event = %+v, want positive id and reason go", resumedEvent)
	}
	if st := f.Status(project, "main"); st.Paused.Paused {
		t.Errorf("status after resume = %+v, want not paused", st.Paused)
	}

	crashPause := session.CallRaw("train.pause", map[string]any{
		"target": "main",
		"body":   map[string]any{"reason": "before crash", "requested_by": "engineer-1"},
	})
	if crashPause.Err != nil || crashPause.Status != http.StatusOK {
		t.Fatalf("second MCP train.pause = %+v, want 200", crashPause)
	}
	crashNotif := f.WaitNotification(watcher, &notifyAfter, "target paused before crash", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, project, "main", "target-paused")
	})
	crashEvent := f.EventForNotification(project, crashNotif)
	if crashEvent.Type != "target_paused" || crashEvent.Reason != "before crash" {
		t.Fatalf("second paused event = %+v, want reason before crash", crashEvent)
	}
	f.WaitTrainIdle()
	f.AssertNoCredentialLeak(initializeResult, pauseResult.Body, resumeRes.Body)

	fired := f.HookKillOn("GET /repos/" + project + "/git/ref/heads/main")
	syncPath := trainFixtureProjectPath("/api/v1/trains/targets/main/sync", project)
	_, _ = f.DoRequest(http.MethodPost, syncPath, nil, nil)
	select {
	case <-fired:
	case <-time.After(f.wait):
		t.Fatalf("timed out after %s waiting for FakeGitHub kill hook", f.wait)
	}
	f.WaitFor("devflow process killed by hook", func() bool {
		p := f.Process()
		return p != nil && p.isDone()
	})

	urlBeforeRestart := f.URL()
	f.Restart()
	if got := f.URL(); got != urlBeforeRestart {
		t.Errorf("URL after Restart = %q, want %q", got, urlBeforeRestart)
	}
	status = f.Status(project, "main")
	if !status.Paused.Paused || status.Paused.Reason != "before crash" {
		t.Errorf("paused state after Restart = %+v, want before crash", status.Paused)
	}
	var afterRestart train.StatusResponse
	session.Do(t, "train.status", map[string]any{"target": "main"}, &afterRestart)
	if afterRestart.Target != "main" || !afterRestart.Paused.Paused || afterRestart.Paused.Reason != "before crash" {
		t.Errorf("MCP train.status after Restart = %+v, want target main paused before crash", afterRestart)
	}
	f.AssertNoCredentialLeak()

	f.Kill()
	f.WaitFor("devflow process killed directly", func() bool {
		p := f.Process()
		return p != nil && p.isDone()
	})
	f.Restart()
	if st := f.Status(project, "main"); !st.Paused.Paused || st.Paused.Reason != "before crash" {
		t.Errorf("paused state after second Restart = %+v, want before crash", st.Paused)
	}

	f.Stop()
	f.AssertCloneClean(project)
}

func TestTrainFixtureTwoProjectIsolation(t *testing.T) {
	const (
		alpha = "acme/alpha"
		beta  = "acme/beta"
	)
	f := newTrainFixture(t,
		withTrainWritable(alpha),
		withTrainFixtureTimeout(20*time.Second),
	)
	f.Start()
	f.Register(alpha, "main")
	f.Register(beta, "main")

	alphaSession := f.Session(alpha, "alpha-engineer")
	betaSession := f.Session(beta, "beta-engineer")
	alphaWatcher := f.NotifySession(alpha)
	var alphaAfter int64
	var alphaStatus, betaStatus train.StatusResponse
	alphaSession.Do(t, "train.status", map[string]any{"target": "main"}, &alphaStatus)
	betaSession.Do(t, "train.status", map[string]any{"target": "main"}, &betaStatus)
	if alphaStatus.Target != "main" || betaStatus.Target != "main" {
		t.Fatalf("session-scoped train.status targets = %q/%q, want main/main", alphaStatus.Target, betaStatus.Target)
	}

	pausePath := trainFixtureProjectPath("/api/v1/trains/targets/main/pause", alpha)
	pauseRes := f.Request(http.MethodPost, pausePath, nil, map[string]any{
		"reason":       "alpha hold",
		"requested_by": "operator",
	})
	if pauseRes.Status != http.StatusOK {
		t.Fatalf("HTTP pause alpha answered %d: %s", pauseRes.Status, pauseRes.Body)
	}
	if st := f.Status(alpha, "main"); !st.Paused.Paused || st.Paused.Reason != "alpha hold" {
		t.Errorf("alpha status after pause = %+v, want paused alpha hold", st.Paused)
	}
	if st := f.Status(beta, "main"); st.Paused.Paused {
		t.Errorf("beta status after alpha pause = %+v, want not paused", st.Paused)
	}
	pauseNotif := f.WaitNotification(alphaWatcher, &alphaAfter, "alpha target paused", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, alpha, "main", "target-paused")
	})
	pauseEvent := f.EventForNotification(alpha, pauseNotif)
	if pauseEvent.Type != "target_paused" || pauseEvent.Reason != "alpha hold" {
		t.Fatalf("alpha paused event = %+v, want reason alpha hold", pauseEvent)
	}
	betaEvents := f.Events(beta, "main", 0, 1000)
	for _, event := range betaEvents.Events {
		if event.Type == "target_paused" && event.Reason == "alpha hold" {
			t.Errorf("beta received alpha pause event %+v", event)
		}
	}
	var alphaScoped train.StatusResponse
	alphaSession.Do(t, "train.status", map[string]any{"target": "main"}, &alphaScoped)
	if !alphaScoped.Paused.Paused || alphaScoped.Paused.Reason != "alpha hold" {
		t.Errorf("alpha session-scoped status = %+v, want paused alpha hold", alphaScoped.Paused)
	}
	var betaScoped train.StatusResponse
	betaSession.Do(t, "train.status", map[string]any{"target": "main"}, &betaScoped)
	if betaScoped.Paused.Paused {
		t.Errorf("beta session-scoped status = %+v, want not paused", betaScoped.Paused)
	}

	f.AssertNoCredentialLeak()
	f.Stop()
	f.AssertCloneClean(alpha)
	f.AssertCloneClean(beta)
}
