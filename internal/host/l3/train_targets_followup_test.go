package l3

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

func wi436EnableObserve(t *testing.T, f *trainFixture) {
	t.Helper()
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config %s: %v", f.configPath, err)
	}
	updated := append(append([]byte(nil), data...), []byte("\nobserve:\n  enabled: true\n  metrics: true\n")...)
	if err := os.WriteFile(f.configPath, updated, 0o600); err != nil {
		t.Fatalf("writing observe config %s: %v", f.configPath, err)
	}
}

func wi436TargetStatusResult(f *trainFixture, project, target string) trainFixtureResponse {
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/status", project)
	return f.Request(http.MethodGet, path, nil, nil)
}

func wi436SubmitResult(f *trainFixture, project string, body map[string]any) trainFixtureResponse {
	if _, ok := body["target"]; !ok {
		body["target"] = f.Target(project)
	}
	return f.Request(http.MethodPost, wi436ProjectPath("/api/v1/trains/submit", project), nil, body)
}

func wi436SyncResult(f *trainFixture, project, target string) trainFixtureResponse {
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/sync", project)
	return f.Request(http.MethodPost, path, nil, nil)
}

func wi436EventsResult(f *trainFixture, project, target string, since int64) trainFixtureResponse {
	query := url.Values{}
	query.Set("project", project)
	query.Set("since", strconv.FormatInt(since, 10))
	path := "/api/v1/trains/" + wi436TargetPath(target) + "/events?" + query.Encode()
	return f.Request(http.MethodGet, path, nil, nil)
}

func wi436WatchResult(f *trainFixture, project, target string) trainFixtureResponse {
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/watch", project)
	return f.Request(http.MethodGet, path, nil, nil)
}

func wi436PauseResult(f *trainFixture, project, target string, body any) trainFixtureResponse {
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/pause", project)
	return f.Request(http.MethodPost, path, nil, body)
}

func wi436ResumeResult(f *trainFixture, project, target string, body any) trainFixtureResponse {
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/resume", project)
	return f.Request(http.MethodPost, path, nil, body)
}

func wi436TargetSource(cfg train.ConfigResponse, name string) (string, bool) {
	for _, target := range cfg.Targets {
		if target.Name == name {
			return target.Source, true
		}
	}
	return "", false
}

func wi436TargetRecord(t *testing.T, f *trainFixture, target string) (exists, invalid bool, head string) {
	t.Helper()
	var invalidValue int
	err := f.DB().QueryRow("SELECT target_head, CASE WHEN invalid_at IS NULL THEN 0 ELSE 1 END FROM train_targets WHERE target = ?", target).Scan(&head, &invalidValue)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, ""
	}
	if err != nil {
		t.Fatalf("querying target record %q: %v", target, err)
	}
	return true, invalidValue != 0, head
}

type wi436StoredEvent struct {
	Type    string
	Payload map[string]any
}

func wi436StoredEvents(t *testing.T, f *trainFixture, target string) []wi436StoredEvent {
	t.Helper()
	rows, err := f.DB().Query("SELECT type, payload FROM train_events WHERE target = ? ORDER BY id", target)
	if err != nil {
		t.Fatalf("querying train_events for %q: %v", target, err)
	}
	defer func() { _ = rows.Close() }()
	var out []wi436StoredEvent
	for rows.Next() {
		var typ, payload string
		if err := rows.Scan(&typ, &payload); err != nil {
			t.Fatalf("scanning train_events row: %v", err)
		}
		item := wi436StoredEvent{Type: typ, Payload: map[string]any{}}
		if strings.TrimSpace(payload) != "" {
			if err := json.Unmarshal([]byte(payload), &item.Payload); err != nil {
				t.Fatalf("decoding event %s payload %s: %v", typ, payload, err)
			}
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating train_events rows: %v", err)
	}
	return out
}

func wi436PayloadInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func wi436PayloadContainsInt(payload map[string]any, key string, want int64) bool {
	values, ok := payload[key].([]any)
	if !ok {
		return false
	}
	for _, value := range values {
		if got, ok := wi436PayloadInt(value); ok && got == want {
			return true
		}
	}
	return false
}

type wi436WatchFrame struct {
	Data []byte
	Err  error
}

type wi436Watch struct {
	cancel context.CancelFunc
	body   io.ReadCloser
	frames chan wi436WatchFrame
	once   sync.Once
}

func wi436OpenWatch(t *testing.T, f *trainFixture, project, target string) *wi436Watch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	path := wi436ProjectPath("/api/v1/trains/"+wi436TargetPath(target)+"/watch", project)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL()+path, nil)
	if err != nil {
		cancel()
		t.Fatalf("building watch %s: %v", path, err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("opening watch %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("watch %s answered %d: %s", path, resp.StatusCode, raw)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("watch %s Content-Type = %q, want text/event-stream", path, contentType)
	}
	if cacheControl := resp.Header.Get("Cache-Control"); cacheControl != "no-store" {
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("watch %s Cache-Control = %q, want no-store", path, cacheControl)
	}
	watch := &wi436Watch{cancel: cancel, body: resp.Body, frames: make(chan wi436WatchFrame, 32)}
	t.Cleanup(watch.close)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			data, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			data = strings.TrimSpace(data)
			if data == "" {
				continue
			}
			watch.frames <- wi436WatchFrame{Data: []byte(data)}
		}
		err := scanner.Err()
		if err == nil {
			err = io.EOF
		}
		select {
		case watch.frames <- wi436WatchFrame{Err: err}:
		case <-ctx.Done():
		}
	}()
	return watch
}

func (w *wi436Watch) close() {
	if w == nil {
		return
	}
	w.once.Do(func() {
		if w.cancel != nil {
			w.cancel()
		}
		if w.body != nil {
			_ = w.body.Close()
		}
	})
}

func (w *wi436Watch) read(t *testing.T, timeout time.Duration) (wi436WatchFrame, error) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case frame := <-w.frames:
		return frame, nil
	case <-timer.C:
		w.close()
		t.Fatalf("timed out after %s reading watch stream", timeout)
		return wi436WatchFrame{}, nil
	}
}

func wi436ReadWatchReady(t *testing.T, watch *wi436Watch, target string) struct {
	Type   string `json:"type"`
	Target string `json:"target"`
	Cursor int64  `json:"cursor"`
} {
	t.Helper()
	frame, err := watch.read(t, 15*time.Second)
	if err != nil {
		t.Fatalf("reading watch ready frame: %v", err)
	}
	if frame.Err != nil {
		t.Fatalf("reading watch ready frame: %v", frame.Err)
	}
	var ready struct {
		Type   string `json:"type"`
		Target string `json:"target"`
		Cursor int64  `json:"cursor"`
	}
	if err := json.Unmarshal(frame.Data, &ready); err != nil {
		t.Fatalf("decoding watch ready %s: %v", frame.Data, err)
	}
	if ready.Type != "ready" || ready.Target != target || ready.Cursor < 0 {
		t.Fatalf("watch ready = %+v, want ready for %q with non-negative cursor", ready, target)
	}
	return ready
}

func wi436WatchUntilEnd(t *testing.T, watch *wi436Watch, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			watch.close()
			t.Fatalf("watch stream did not end within %s", timeout)
		}
		frame, err := watch.read(t, remaining)
		if err != nil {
			t.Fatalf("reading watch stream: %v", err)
		}
		if frame.Err != nil {
			if errors.Is(frame.Err, io.EOF) {
				return
			}
			t.Fatalf("watch stream ended with %v", frame.Err)
		}
	}
}

func wi436RequireProblemDocument(t *testing.T, res trainFixtureResponse, wantCode apperr.Code) apperr.Document {
	t.Helper()
	wantStatus := apperr.Status(wantCode)
	if res.Status != wantStatus {
		t.Fatalf("problem status = %d body=%s, want %d for code %s", res.Status, res.Body, wantStatus, wantCode)
	}
	if contentType := res.Header.Get("Content-Type"); !apperr.IsProblemMediaType(contentType) {
		t.Fatalf("problem Content-Type = %q, want %s; body=%s", contentType, apperr.MediaType, res.Body)
	}
	doc, ok := apperr.DecodeDocument(res.Body)
	if !ok {
		t.Fatalf("decoding problem body %q: not a problem document", res.Body)
	}
	if !apperr.InNamespace(doc.Type) {
		t.Fatalf("problem type = %q, want urn:devflow namespace; body=%s", doc.Type, res.Body)
	}
	code, known := apperr.FromType(doc.Type)
	if !known || code != wantCode {
		t.Fatalf("problem type = %q (code %q known=%t), want code %s; body=%s", doc.Type, code, known, wantCode, res.Body)
	}
	if doc.Status != wantStatus {
		t.Fatalf("problem status = %d body=%s, want %d", doc.Status, res.Body, wantStatus)
	}
	if doc.Title == "" {
		t.Fatalf("problem title is empty; body=%s", res.Body)
	}
	return doc
}

func wi436RequireProblemTarget(t *testing.T, res trainFixtureResponse, target string, allowed []string) apperr.Document {
	t.Helper()
	doc := wi436RequireProblemDocument(t, res, apperr.InvalidArgument)
	var body struct {
		Target         string   `json:"target"`
		AllowedTargets []string `json:"allowed_targets"`
	}
	if err := json.Unmarshal(res.Body, &body); err != nil {
		t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	if body.Target != target {
		t.Fatalf("problem target = %q, want %q; body=%s", body.Target, target, res.Body)
	}
	if strings.Join(body.AllowedTargets, ",") != strings.Join(allowed, ",") {
		t.Fatalf("problem allowed_targets = %v, want %v", body.AllowedTargets, allowed)
	}
	return doc
}

func wi436RequireProblemStatus(t *testing.T, res trainFixtureResponse, wantCode apperr.Code) apperr.Document {
	t.Helper()
	return wi436RequireProblemDocument(t, res, wantCode)
}

func TestDynamicTargetsAutoRegistrationAndDisallowed(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.AllowedTargets = []string{"main", "integ/*"}
		c.MaxTargets = 10
		c.PollInterval = time.Hour
	}))
	configBefore, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config before start: %v", err)
	}
	mainBase := wi436RemoteHead(t, f, project, "main")
	wi436StartProject(t, f, project)
	if status := f.Status(project, "main"); status.TargetHead == "" {
		t.Fatal("main target has no head")
	}

	statusHead := wi436CreateBranch(t, f, project, mainBase, "integ/status", map[string]string{"dynamic/status.txt": "status\n"})
	statusResponse := f.Status(project, "integ/status")
	if statusResponse.Target != "integ/status" || statusResponse.TargetHead != statusHead {
		t.Fatalf("status registered target = %+v, want integ/status at %s", statusResponse, statusHead)
	}

	submitTargetHead := wi436CreateBranch(t, f, project, mainBase, "integ/submit", map[string]string{"dynamic/submit-target.txt": "target\n"})
	submitHead := wi436CreateBranch(t, f, project, submitTargetHead, "train/integ/submit/s1", map[string]string{"dynamic/submit-segment.txt": "segment\n"})
	submitted := wi436SubmitResult(f, project, map[string]any{
		"target": "integ/submit", "branch": "train/integ/submit/s1", "head": submitHead, "base": submitTargetHead,
		"tag": "dynamic-submit", "requested_by": "dynamic-test",
	})
	if submitted.Status != http.StatusOK {
		t.Fatalf("submit auto-registered target answered %d: %s", submitted.Status, submitted.Body)
	}
	var submitOut train.SubmitResponse
	submitted.DecodeJSON(t, &submitOut)
	if submitOut.State != "accepted" {
		t.Fatalf("submit auto-registered target state = %q, want accepted", submitOut.State)
	}

	wi436CreateBranch(t, f, project, mainBase, "integ/watch", map[string]string{"dynamic/watch.txt": "watch\n"})
	watch := wi436OpenWatch(t, f, project, "integ/watch")
	wi436ReadWatchReady(t, watch, "integ/watch")
	watch.close()

	cfg := f.Config(project)
	if cfg.DefaultTarget != "main" {
		t.Fatalf("config default_target = %q, want main", cfg.DefaultTarget)
	}
	if strings.Join(cfg.AllowedTargets, ",") != "main,integ/*" || cfg.MaxTargets != 10 {
		t.Fatalf("config allowed/max = %v/%d, want [main integ/*]/10", cfg.AllowedTargets, cfg.MaxTargets)
	}
	if source, ok := wi436TargetSource(cfg, "main"); !ok || source != "configured" {
		t.Fatalf("main source = %q (present=%t), want configured", source, ok)
	}
	for _, name := range []string{"integ/status", "integ/submit", "integ/watch"} {
		if source, ok := wi436TargetSource(cfg, name); !ok || source != "implicit" {
			t.Fatalf("target %q source = %q (present=%t), want implicit", name, source, ok)
		}
	}
	if len(cfg.Targets) != 4 {
		t.Fatalf("config targets = %+v, want main plus three implicit targets", cfg.Targets)
	}
	configAfter, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config after registration: %v", err)
	}
	if string(configAfter) != string(configBefore) {
		t.Fatalf("config file changed after auto registration:\nbefore:\n%s\nafter:\n%s", configBefore, configAfter)
	}

	allowed := []string{"main", "integ/*"}
	requestsBefore := len(f.GitHub().Requests())
	wi436RequireProblemTarget(t, wi436TargetStatusResult(f, project, "feature/blocked"), "feature/blocked", allowed)
	wi436RequireProblemTarget(t, wi436TargetStatusResult(f, project, "integ/deep/branch"), "integ/deep/branch", allowed)
	wi436RequireProblemTarget(t, wi436SubmitResult(f, project, map[string]any{
		"target": "feature/blocked", "branch": "train/feature/blocked/s1", "head": mainBase, "base": mainBase,
		"tag": "blocked", "requested_by": "dynamic-test",
	}), "feature/blocked", allowed)
	wi436RequireProblemTarget(t, wi436WatchResult(f, project, "feature/blocked"), "feature/blocked", allowed)
	wi436RequireProblemTarget(t, wi436EventsResult(f, project, "feature/blocked", 0), "feature/blocked", allowed)
	wi436RequireProblemTarget(t, wi436PauseResult(f, project, "feature/blocked", map[string]any{"reason": "hold", "requested_by": "dynamic-test"}), "feature/blocked", allowed)
	wi436RequireProblemTarget(t, wi436ResumeResult(f, project, "feature/blocked", map[string]any{"requested_by": "dynamic-test"}), "feature/blocked", allowed)
	if after := len(f.GitHub().Requests()); after != requestsBefore {
		t.Fatalf("disallowed target calls issued %d GitHub requests, want 0", after-requestsBefore)
	}
	if targets := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_targets"); targets != 4 {
		t.Fatalf("target rows after rejections = %d, want 4", targets)
	}
	if segments := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_segments"); segments != 1 {
		t.Fatalf("segment rows after rejections = %d, want 1", segments)
	}
	cfg = f.Config(project)
	for _, name := range []string{"feature/blocked", "integ/deep/branch"} {
		if _, ok := wi436TargetSource(cfg, name); ok {
			t.Fatalf("rejected target %q appears in config targets %+v", name, cfg.Targets)
		}
	}
	configAfter, err = os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config after rejections: %v", err)
	}
	if string(configAfter) != string(configBefore) {
		t.Fatal("config file changed after rejected target calls")
	}
}

func TestDynamicTargetsMaxTargets(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.AllowedTargets = []string{"main", "integ/*"}
		c.MaxTargets = 3
		c.PollInterval = time.Hour
	}))
	mainBase := wi436RemoteHead(t, f, project, "main")
	headOne := wi436CreateBranch(t, f, project, mainBase, "integ/one", map[string]string{"dynamic/one.txt": "one\n"})
	headTwo := wi436CreateBranch(t, f, project, mainBase, "integ/two", map[string]string{"dynamic/two.txt": "two\n"})
	headThree := wi436CreateBranch(t, f, project, mainBase, "integ/three", map[string]string{"dynamic/three.txt": "three\n"})
	segmentThree := wi436CreateBranch(t, f, project, headThree, "train/integ/three/s1", map[string]string{"dynamic/three-segment.txt": "segment\n"})
	wi436StartProject(t, f, project)

	if status := f.Status(project, "main"); status.TargetHead == "" {
		t.Fatal("main target has no head")
	}
	if status := f.Status(project, "integ/one"); status.TargetHead != headOne {
		t.Fatalf("integ/one head = %q, want %q", status.TargetHead, headOne)
	}
	if status := f.Status(project, "integ/two"); status.TargetHead != headTwo {
		t.Fatalf("integ/two head = %q, want %q", status.TargetHead, headTwo)
	}

	statusRes := wi436TargetStatusResult(f, project, "integ/three")
	wi436RequireProblemStatus(t, statusRes, apperr.Conflict)
	var statusProblem struct {
		MaxTargets int `json:"max_targets"`
	}
	statusRes.DecodeJSON(t, &statusProblem)
	if statusProblem.MaxTargets != 3 {
		t.Fatalf("status conflict max_targets = %d, want 3", statusProblem.MaxTargets)
	}
	watchRes := wi436WatchResult(f, project, "integ/three")
	wi436RequireProblemStatus(t, watchRes, apperr.Conflict)
	var watchProblem struct {
		MaxTargets int `json:"max_targets"`
	}
	watchRes.DecodeJSON(t, &watchProblem)
	if watchProblem.MaxTargets != 3 {
		t.Fatalf("watch conflict max_targets = %d, want 3", watchProblem.MaxTargets)
	}
	submitRes := wi436SubmitResult(f, project, map[string]any{
		"target": "integ/three", "branch": "train/integ/three/s1", "head": segmentThree, "base": headThree,
		"tag": "over-limit", "requested_by": "dynamic-test",
	})
	wi436RequireProblemStatus(t, submitRes, apperr.Conflict)
	var submitProblem struct {
		MaxTargets int `json:"max_targets"`
	}
	submitRes.DecodeJSON(t, &submitProblem)
	if submitProblem.MaxTargets != 3 {
		t.Fatalf("submit conflict max_targets = %d, want 3", submitProblem.MaxTargets)
	}

	if status := f.Status(project, "integ/one"); status.TargetHead != headOne {
		t.Fatalf("existing target head after conflict = %q, want %q", status.TargetHead, headOne)
	}
	if targets := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_targets"); targets != 3 {
		t.Fatalf("target rows = %d, want 3", targets)
	}
	if segments := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_segments"); segments != 0 {
		t.Fatalf("segment rows = %d, want 0", segments)
	}
	cfg := f.Config(project)
	if cfg.MaxTargets != 3 || len(cfg.Targets) != 3 {
		t.Fatalf("config max_targets/targets = %d/%+v, want 3 targets", cfg.MaxTargets, cfg.Targets)
	}
	if _, ok := wi436TargetSource(cfg, "integ/three"); ok {
		t.Fatal("over-limit target integ/three appears in config targets")
	}
}

func TestDynamicTargetsBranchRemovalLifecycle(t *testing.T) {
	const project = wi436Project
	concurrency := 1
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.AllowedTargets = []string{"main", "staging-*"}
		c.MaxTargets = 5
		c.MaxConcurrentJobs = &concurrency
		c.PollInterval = 10 * time.Minute
		c.FailureTimeout = 24 * time.Hour
	}))
	mainBase := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main")
	f.GitHub().SetProtection(project, "staging-temp")
	wi436StartProject(t, f, project)
	if status := f.Status(project, "main"); status.TargetHead != mainBase {
		t.Fatalf("main target head = %q, want %q", status.TargetHead, mainBase)
	}

	tempHead, tempClone := wi436CreateBranchClone(t, f, project, mainBase, "staging-temp", map[string]string{"dynamic/temp-target.txt": "temp\n"})
	tempSegmentHead := wi436CreateBranch(t, f, project, tempHead, "train/staging-temp/s1", map[string]string{"dynamic/temp-segment.txt": "segment\n"})
	mainSegmentHead := wi436CreateBranch(t, f, project, mainBase, "train/main/m1", map[string]string{"dynamic/main-segment.txt": "main\n"})
	if status := f.Status(project, "staging-temp"); status.TargetHead != tempHead {
		t.Fatalf("staging-temp head = %q, want %q", status.TargetHead, tempHead)
	}

	tempSegment := wi436Submit(t, f, project, map[string]any{
		"target": "staging-temp", "branch": "train/staging-temp/s1", "head": tempSegmentHead, "base": tempHead,
		"tag": "temp", "requested_by": "dynamic-test",
	})
	if tempSegment.State != "accepted" {
		t.Fatalf("temp segment state = %q, want accepted", tempSegment.State)
	}
	tempStatus := wi436WaitChecking(t, f, project, "staging-temp", tempSegment.SegmentID)
	if tempStatus.CheckPR == nil {
		t.Fatalf("temp segment %d has no check PR", tempSegment.SegmentID)
	}
	tempPR := *tempStatus.CheckPR
	tempSnapshot := f.Status(project, "staging-temp")
	res := tempSnapshot.Resources["hosted"]
	if res.Pending != 1 || res.Available == nil || *res.Available != 0 {
		t.Fatalf("temp hosted resources = %+v, want pending=1 available=0", res)
	}

	mainSegment := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": "train/main/m1", "head": mainSegmentHead, "base": mainBase,
		"tag": "main", "requested_by": "dynamic-test",
	})
	if mainSegment.State != "accepted" {
		t.Fatalf("main segment state = %q, want accepted", mainSegment.State)
	}
	wi436Sync(t, f, project, "main")
	mainStatus := wi436WaitStatus(t, f, project, "main", func(status train.StatusResponse) bool {
		seg, ok := wi436Segment(status, mainSegment.SegmentID)
		return ok && seg.State == "accepted"
	})
	mainSeg, _ := wi436Segment(mainStatus, mainSegment.SegmentID)
	if mainSeg.BlockedBy != "resources" || mainSeg.CheckPR != nil {
		t.Fatalf("main segment while temp holds capacity = %+v, want accepted blocked resources", mainSeg)
	}

	f.GitHub().SetChecks(project, tempSegmentHead, fakegithub.CheckRun{
		ID: 7100, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 7101, HeadSHA: tempSegmentHead,
	})
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: 7201, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: tempSegmentHead,
		HeadBranch: "train/staging-temp/s1", CheckSuiteID: 7101, RunAttempt: 1,
		URL: "https://example.test/runs/7201", PullRequests: []int{tempPR},
	})
	f.GitHub().SetJobs(project, 7201, fakegithub.Job{ID: 7301, RunID: 7201, Name: "unit", Status: "in_progress"})
	wi436Sync(t, f, project, "staging-temp")
	if got := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ? AND ended IS NULL", tempSegment.SegmentID); got != 1 {
		t.Fatalf("unfinished runs for temp segment before deletion = %d, want 1", got)
	}

	watch := wi436OpenWatch(t, f, project, "staging-temp")
	if ready := wi436ReadWatchReady(t, watch, "staging-temp"); ready.Cursor < 1 {
		t.Fatalf("staging-temp ready cursor = %d, want at least 1 after segment acceptance", ready.Cursor)
	}
	if err := f.Repo(project).DeleteRemoteRef("staging-temp"); err != nil {
		t.Fatalf("deleting remote staging-temp: %v", err)
	}
	if _, ok := f.Repo(project).RemoteHead("staging-temp"); ok {
		t.Fatal("remote staging-temp branch still exists after deletion")
	}
	wi436RequireProblemStatus(t, wi436SyncResult(f, project, "staging-temp"), apperr.NotFound)
	wi436WatchUntilEnd(t, watch, f.wait)
	watch.close()
	f.WaitFor("target_missing cleanup actions", func() bool {
		return wi436DBInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE status = 'pending'") == 0
	})

	for _, kind := range []string{"close_check_request", "cancel_run"} {
		if got := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE target = ? AND kind = ? AND status = 'done'", "staging-temp", kind); got != 1 {
			t.Fatalf("done %s actions for target_missing = %d, want 1", kind, got)
		}
	}
	closedPR := false
	for _, pull := range f.GitHub().PullRequests(project) {
		if pull.Number == tempPR && pull.State == "closed" {
			closedPR = true
		}
	}
	if !closedPR {
		t.Fatalf("check PR %d for missing target was not closed: %+v", tempPR, f.GitHub().PullRequests(project))
	}
	if count := wi436RequestCount(f, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/7201/cancel", project)); count != 1 {
		t.Fatalf("cancel requests for target_missing run 7201 = %d, want 1", count)
	}
	runRes := trainFixtureGitHubRequest(t, f, http.MethodGet, fmt.Sprintf("/repos/%s/actions/runs/7201", project), nil)
	var runInfo struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}
	runRes.DecodeJSON(t, &runInfo)
	if runInfo.Status != "completed" || runInfo.Conclusion != "cancelled" {
		t.Fatalf("fake run 7201 after target_missing cleanup = %+v, want completed cancelled", runInfo)
	}

	exists, invalid, recordedHead := wi436TargetRecord(t, f, "staging-temp")
	if !exists || !invalid || recordedHead != tempHead {
		t.Fatalf("staging-temp record after deletion = (exists=%t invalid=%t head=%q), want invalid at %q", exists, invalid, recordedHead, tempHead)
	}
	if state := wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", tempSegment.SegmentID); state != "voided" {
		t.Fatalf("temp segment state after deletion = %q, want voided", state)
	}
	foundMissing, foundVoid := false, false
	for _, event := range wi436StoredEvents(t, f, "staging-temp") {
		switch event.Type {
		case "target_missing":
			foundMissing = true
			if event.Payload["target"] != "staging-temp" || event.Payload["last_head"] != tempHead {
				t.Fatalf("target_missing payload = %#v, want target and last_head %s", event.Payload, tempHead)
			}
			if !wi436PayloadContainsInt(event.Payload, "voided_segments", tempSegment.SegmentID) {
				t.Fatalf("target_missing voided_segments = %#v, want segment %d", event.Payload["voided_segments"], tempSegment.SegmentID)
			}
		case "segment_voided":
			segmentID, _ := wi436PayloadInt(event.Payload["segment_id"])
			if segmentID != 0 && segmentID != tempSegment.SegmentID {
				continue
			}
			if event.Payload["reason"] != "target_missing" || event.Payload["next_base"] != tempHead {
				t.Fatalf("segment_voided payload = %#v, want target_missing and next_base %s", event.Payload, tempHead)
			}
			foundVoid = true
		}
	}
	if !foundMissing || !foundVoid {
		t.Fatalf("stored events missing target_missing=%t segment_voided=%t", foundMissing, foundVoid)
	}

	cfg := f.Config(project)
	if source, ok := wi436TargetSource(cfg, "staging-temp"); !ok || source != "implicit" {
		t.Fatalf("invalid target source = %q (present=%t), want implicit", source, ok)
	}
	wi436RequireProblemStatus(t, wi436TargetStatusResult(f, project, "staging-temp"), apperr.NotFound)
	wi436RequireProblemStatus(t, wi436WatchResult(f, project, "staging-temp"), apperr.NotFound)
	wi436RequireProblemStatus(t, wi436SubmitResult(f, project, map[string]any{
		"target": "staging-temp", "branch": "train/staging-temp/s1", "head": tempSegmentHead, "base": tempHead,
		"tag": "missing-target", "requested_by": "dynamic-test",
	}), apperr.NotFound)

	for attempt := 0; attempt < 4; attempt++ {
		wi436Sync(t, f, project, "main")
		status := f.Status(project, "main")
		if seg, ok := wi436Segment(status, mainSegment.SegmentID); ok && seg.State == "checking" && seg.CheckPR != nil {
			break
		}
	}
	mainStatus = wi436WaitStatus(t, f, project, "main", func(status train.StatusResponse) bool {
		seg, ok := wi436Segment(status, mainSegment.SegmentID)
		return ok && seg.State == "checking" && seg.CheckPR != nil
	})
	mainSeg, _ = wi436Segment(mainStatus, mainSegment.SegmentID)
	if mainSeg.State != "checking" || mainSeg.CheckPR == nil || *mainSeg.CheckPR <= 0 {
		t.Fatalf("main segment after reservation release = %+v, want checking with PR", mainSeg)
	}

	f.Repo(project).Push(tempClone, "staging-temp")
	if remote := wi436RemoteHead(t, f, project, "staging-temp"); remote != tempHead {
		t.Fatalf("recreated staging-temp head = %q, want %q", remote, tempHead)
	}
	recovered := wi436WaitStatus(t, f, project, "staging-temp", func(status train.StatusResponse) bool {
		return status.TargetHead == tempHead
	})
	if recovered.TargetHead != tempHead {
		t.Fatalf("recovered staging-temp head = %q, want %q", recovered.TargetHead, tempHead)
	}
	exists, invalid, recordedHead = wi436TargetRecord(t, f, "staging-temp")
	if !exists || invalid || recordedHead != tempHead {
		t.Fatalf("recovered staging-temp record = (exists=%t invalid=%t head=%q), want valid %q", exists, invalid, recordedHead, tempHead)
	}
	if rows := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_targets WHERE target = ?", "staging-temp"); rows != 1 {
		t.Fatalf("staging-temp target rows after recovery = %d, want 1", rows)
	}
	if source, ok := wi436TargetSource(f.Config(project), "staging-temp"); !ok || source != "implicit" {
		t.Fatalf("recovered target source = %q (present=%t), want implicit", source, ok)
	}
	recoveredSegment := wi436Submit(t, f, project, map[string]any{
		"target": "staging-temp", "branch": "train/staging-temp/s1", "head": tempSegmentHead, "base": tempHead,
		"tag": "temp-recovered", "requested_by": "dynamic-test",
	})
	if recoveredSegment.State != "accepted" || recoveredSegment.SegmentID == tempSegment.SegmentID {
		t.Fatalf("recovered submit = %+v, want new accepted segment", recoveredSegment)
	}
}

func wi436InvalidateTarget(t *testing.T, f *trainFixture, project, target, head string) {
	t.Helper()
	if err := f.Repo(project).DeleteRemoteRef(target); err != nil {
		t.Fatalf("deleting remote branch %s: %v", target, err)
	}
	wi436RequireProblemStatus(t, wi436SyncResult(f, project, target), apperr.NotFound)
	exists, invalid, recordedHead := wi436TargetRecord(t, f, target)
	if !exists || !invalid || recordedHead != head {
		t.Fatalf("target %q after deletion = (exists=%t invalid=%t head=%q), want invalid at %q", target, exists, invalid, recordedHead, head)
	}
}

func wi436RequireTargetRecovered(t *testing.T, f *trainFixture, project, target, head string) {
	t.Helper()
	exists, invalid, recordedHead := wi436TargetRecord(t, f, target)
	if !exists || invalid {
		t.Fatalf("target %q record = (exists=%t invalid=%t), want valid retained row", target, exists, invalid)
	}
	if recordedHead != head {
		t.Fatalf("target %q recorded head = %q, want %q", target, recordedHead, head)
	}
	if source, ok := wi436TargetSource(f.Config(project), target); !ok || source != "implicit" {
		t.Fatalf("target %q source = %q (present=%t), want implicit", target, source, ok)
	}
	if rows := wi436DBInt(t, f, "SELECT COUNT(*) FROM train_targets WHERE target = ?", target); rows != 1 {
		t.Fatalf("target %q rows = %d, want 1", target, rows)
	}
}

func TestDynamicTargetsRecoveryFirstCall(t *testing.T) {
	start := func(t *testing.T) *trainFixture {
		t.Helper()
		const project = wi436Project
		f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "recover-*"}
			c.MaxTargets = 5
			c.PollInterval = time.Hour
		}))
		wi436StartProject(t, f, project)
		return f
	}

	t.Run("status", func(t *testing.T) {
		const project = wi436Project
		f := start(t)
		target := "recover-status"
		base := wi436RemoteHead(t, f, project, "main")
		head, clone := wi436CreateBranchClone(t, f, project, base, target, map[string]string{"dynamic/recover-status.txt": "recovered\n"})
		if status := f.Status(project, target); status.TargetHead != head {
			t.Fatalf("registered target status = %+v, want %s", status, head)
		}
		wi436InvalidateTarget(t, f, project, target, head)
		f.Repo(project).Push(clone, target)
		recovered := f.Status(project, target)
		if recovered.Target != target || recovered.TargetHead != head {
			t.Fatalf("recovered status = %+v, want %s at %s", recovered, target, head)
		}
		wi436RequireTargetRecovered(t, f, project, target, head)
	})

	t.Run("submit", func(t *testing.T) {
		const project = wi436Project
		f := start(t)
		target := "recover-submit"
		base := wi436RemoteHead(t, f, project, "main")
		targetHead, targetClone := wi436CreateBranchClone(t, f, project, base, target, map[string]string{"dynamic/recover-submit-target.txt": "target\n"})
		segmentBranch := "train/" + target + "/s1"
		segmentHead := wi436CreateBranch(t, f, project, targetHead, segmentBranch, map[string]string{"dynamic/recover-submit-segment.txt": "segment\n"})
		if status := f.Status(project, target); status.TargetHead != targetHead {
			t.Fatalf("registered target status = %+v, want %s", status, targetHead)
		}
		wi436InvalidateTarget(t, f, project, target, targetHead)
		f.Repo(project).Push(targetClone, target)
		submitted := wi436Submit(t, f, project, map[string]any{
			"target": target, "branch": segmentBranch, "head": segmentHead, "base": targetHead,
			"tag": "recover-submit", "requested_by": "dynamic-test",
		})
		if submitted.SegmentID <= 0 || submitted.State != "accepted" || submitted.Position != 1 {
			t.Fatalf("recovered submit = %+v, want accepted at position 1", submitted)
		}
		wi436RequireTargetRecovered(t, f, project, target, targetHead)
	})

	t.Run("watch", func(t *testing.T) {
		const project = wi436Project
		f := start(t)
		target := "recover-watch"
		base := wi436RemoteHead(t, f, project, "main")
		head, clone := wi436CreateBranchClone(t, f, project, base, target, map[string]string{"dynamic/recover-watch.txt": "watch\n"})
		if status := f.Status(project, target); status.TargetHead != head {
			t.Fatalf("registered target status = %+v, want %s", status, head)
		}
		wi436InvalidateTarget(t, f, project, target, head)
		f.Repo(project).Push(clone, target)
		watch := wi436OpenWatch(t, f, project, target)
		wi436ReadWatchReady(t, watch, target)
		watch.close()
		wi436RequireTargetRecovered(t, f, project, target, head)
	})
}

type wi436PromSample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

func wi436ParseMetrics(t *testing.T, body []byte) []wi436PromSample {
	t.Helper()
	var samples []wi436PromSample
	for _, raw := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		nameEnd := strings.IndexAny(line, "{ ")
		if nameEnd < 0 {
			t.Fatalf("malformed metric line %q", line)
		}
		sample := wi436PromSample{Name: line[:nameEnd], Labels: map[string]string{}}
		rest := line[nameEnd:]
		if strings.HasPrefix(rest, "{") {
			closing := strings.LastIndex(rest, "}")
			if closing < 0 {
				t.Fatalf("malformed metric labels in %q", line)
			}
			labelText := rest[1:closing]
			for _, pair := range wi436SplitLabels(labelText) {
				key, value, ok := strings.Cut(pair, "=")
				if !ok {
					t.Fatalf("malformed label pair %q in %q", pair, line)
				}
				decoded, err := strconv.Unquote(value)
				if err != nil {
					t.Fatalf("decoding label %s=%s in %q: %v", key, value, line, err)
				}
				sample.Labels[key] = decoded
			}
			rest = rest[closing+1:]
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			t.Fatalf("missing metric value in %q", line)
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			t.Fatalf("parsing metric value in %q: %v", line, err)
		}
		sample.Value = value
		samples = append(samples, sample)
	}
	return samples
}

func wi436SplitLabels(text string) []string {
	var pairs []string
	start := 0
	inQuote := false
	escaped := false
	for i := 0; i < len(text); i++ {
		switch {
		case escaped:
			escaped = false
		case text[i] == '\\' && inQuote:
			escaped = true
		case text[i] == '"':
			inQuote = !inQuote
		case text[i] == ',' && !inQuote:
			pairs = append(pairs, text[start:i])
			start = i + 1
		}
	}
	if start < len(text) {
		pairs = append(pairs, text[start:])
	}
	return pairs
}

func wi436MetricsHistogramCount(t *testing.T, samples []wi436PromSample, base string, labels map[string]string) (float64, bool) {
	t.Helper()
	for _, sample := range samples {
		if sample.Name != base+"_count" {
			continue
		}
		match := true
		for key, want := range labels {
			if sample.Labels[key] != want {
				match = false
				break
			}
		}
		if match {
			return sample.Value, true
		}
	}
	return 0, false
}

var wi436GitHubMethods = map[string]bool{
	"BranchHead": true, "CheckRuns": true, "CommitStatuses": true, "WorkflowRuns": true,
	"WorkflowRun": true, "WorkflowRunAttempt": true, "RunJobs": true, "InProgressJobs": true,
	"JobLog": true, "RequiredChecks": true, "Runners": true, "CompareCommits": true,
	"EnsureCheckRequest": true, "CloseCheckRequest": true, "DeleteBranch": true, "UpdateRef": true,
	"RerunFailedJobs": true, "CancelRun": true,
}

func TestRunFollowupMetricsAllowWorkflowRunAttempt(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.PollInterval = 2 * time.Second
		c.FailureTimeout = 10 * time.Minute
	}))
	wi436EnableObserve(t, f)
	base := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(project, base, fakegithub.CheckRun{
		ID: 9000, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: 101, HeadSHA: base,
	})
	wi436StartProject(t, f, project)

	branch := "train/main/report-run-attempt"
	head := wi436CreateBranch(t, f, project, base, branch, map[string]string{"src/report-run-attempt.txt": "ok\n"})
	submit := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branch, "head": head, "base": base,
		"tag": "report-run-attempt", "requested_by": "engineer/l3",
	})
	checking := wi436WaitChecking(t, f, project, "main", submit.SegmentID)
	if checking.CheckPR == nil {
		t.Fatalf("segment %d has no check PR", submit.SegmentID)
	}
	pr := *checking.CheckPR
	anchor := time.Now().UTC().Truncate(time.Second)
	const (
		runID   = int64(7001)
		suiteID = int64(7001)
	)
	f.GitHub().SetChecks(project, head, fakegithub.CheckRun{
		ID: 70001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
		CheckSuiteID: suiteID, HeadSHA: head, StartedAt: anchor.Add(-2 * time.Minute),
		CompletedAt: anchor.Add(-time.Minute), DetailsURL: "https://example.test/checks/unit",
	})
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress",
		HeadSHA: head, HeadBranch: branch, CheckSuiteID: suiteID, RunAttempt: 1,
		StartedAt: anchor.Add(-2 * time.Minute), UpdatedAt: anchor.Add(-2 * time.Minute),
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	f.GitHub().SetJobs(project, runID, fakegithub.Job{
		ID: 71001, RunID: runID, Name: "unit", Status: "completed", Conclusion: "failure",
		Labels: []string{}, URL: "https://example.test/jobs/71001",
	})
	f.GitHub().SetJobLog(project, 71001, "--- FAIL: TestUnit (0.00s)\n")
	wi436Sync(t, f, project, "main")
	wi436WaitSegment(t, f, project, "main", submit.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed"
	})

	attemptPath := fmt.Sprintf("/actions/runs/%d/attempts/1", runID)
	f.WaitFor("WorkflowRunAttempt follow-up request", func() bool {
		for _, request := range f.GitHub().Requests() {
			if request.Method == http.MethodGet && strings.HasSuffix(request.Path, attemptPath) {
				return true
			}
		}
		return false
	})

	_, samples := wi436Metrics(t, f)
	var found bool
	for _, sample := range samples {
		if !strings.HasPrefix(sample.Name, "devflow_github_request_duration_seconds") {
			continue
		}
		method := sample.Labels["method"]
		if method == "" || !wi436GitHubMethods[method] {
			t.Fatalf("github metric sample has invalid method label: %s %v", sample.Name, sample.Labels)
		}
	}
	count, ok := wi436MetricsHistogramCount(t, samples, "devflow_github_request_duration_seconds", map[string]string{
		"method": "WorkflowRunAttempt", "outcome": "ok",
	})
	if ok && count > 0 {
		found = true
	}
	if !found {
		t.Fatalf("github request metric method=WorkflowRunAttempt outcome=ok count=%v present=%v, want >0", count, ok)
	}
}

func wi436ScriptSuccessSegment(t *testing.T, f *trainFixture, project, head, branch string, pr int, baseID, runID, suiteID int64, start time.Time) {
	t.Helper()
	f.GitHub().SetChecks(project, head,
		fakegithub.CheckRun{ID: baseID + 1, Name: "alpha", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID, HeadSHA: head, StartedAt: start, CompletedAt: start.Add(60 * time.Second)},
		fakegithub.CheckRun{ID: baseID + 2, Name: "beta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID, HeadSHA: head, StartedAt: start, CompletedAt: start.Add(60 * time.Second)},
		fakegithub.CheckRun{ID: baseID + 3, Name: "zeta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID, HeadSHA: head, StartedAt: start, CompletedAt: start.Add(90 * time.Second)},
	)
	f.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head,
		HeadBranch: branch, CheckSuiteID: suiteID, RunAttempt: 1,
		StartedAt: start, UpdatedAt: start.Add(2 * time.Minute),
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	f.GitHub().SetJobs(project, runID,
		fakegithub.Job{ID: baseID + 11, RunID: runID, Name: "alpha", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/alpha"},
		fakegithub.Job{ID: baseID + 12, RunID: runID, Name: "beta", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/beta"},
		fakegithub.Job{ID: baseID + 13, RunID: runID, Name: "zeta", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/zeta"},
	)
}

func wi436ReportHTTP(t *testing.T, f *trainFixture, project, target, since, limit string) train.ReportResponse {
	t.Helper()
	query := url.Values{}
	query.Set("project", project)
	if since != "" {
		query.Set("since", since)
	}
	if limit != "" {
		query.Set("limit", limit)
	}
	path := "/api/v1/trains/" + wi436TargetPath(target) + "/report?" + query.Encode()
	res := f.Request(http.MethodGet, path, nil, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("train.report answered %d: %s", res.Status, res.Body)
	}
	var out train.ReportResponse
	res.DecodeJSON(t, &out)
	return out
}

func wi436ReportHistogram(t *testing.T, report train.ReportResponse, suffix string, labels map[string]string) train.ReportHistogram {
	t.Helper()
	for _, histogram := range report.Performance.Histograms {
		if !strings.HasSuffix(histogram.Name, suffix) {
			continue
		}
		match := true
		for key, want := range labels {
			if histogram.Labels[key] != want {
				match = false
				break
			}
		}
		if match {
			return histogram
		}
	}
	t.Fatalf("report histogram suffix %q labels %v not found among %+v", suffix, labels, report.Performance.Histograms)
	return train.ReportHistogram{}
}

func wi436ReportJob(t *testing.T, report train.ReportResponse, name string) train.ReportJob {
	t.Helper()
	for _, job := range report.Performance.Jobs {
		if job.Name == name {
			return job
		}
	}
	t.Fatalf("report job %q not found in %+v", name, report.Performance.Jobs)
	return train.ReportJob{}
}

func wi436ReportLandedIDs(report train.ReportResponse) map[int64]train.ReportLanded {
	out := make(map[int64]train.ReportLanded, len(report.Landed))
	for _, item := range report.Landed {
		out[item.SegmentID] = item
	}
	return out
}

func wi436ReportVoidedByID(report train.ReportResponse) map[int64]train.ReportVoided {
	out := make(map[int64]train.ReportVoided, len(report.Voided))
	for _, item := range report.Voided {
		out[item.SegmentID] = item
	}
	return out
}

func wi436Metrics(t *testing.T, f *trainFixture) (trainFixtureResponse, []wi436PromSample) {
	t.Helper()
	res := f.Request(http.MethodGet, "/api/v1/observe/metrics", nil, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("observe metrics answered %d: %s", res.Status, res.Body)
	}
	if contentType := res.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("observe metrics Content-Type = %q, want text/plain", contentType)
	}
	return res, wi436ParseMetrics(t, res.Body)
}

func wi436MetricScalar(samples []wi436PromSample, name string, labels map[string]string) (float64, bool) {
	for _, sample := range samples {
		if sample.Name != name {
			continue
		}
		match := true
		for key, want := range labels {
			if sample.Labels[key] != want {
				match = false
				break
			}
		}
		if match {
			return sample.Value, true
		}
	}
	return 0, false
}

func TestReportPerformance(t *testing.T) {
	const project = wi436Project
	f := newTrainFixture(t, withTrainWritable(project), withTrainConfig(func(c *train.Config) {
		c.AllowedTargets = []string{"main"}
		c.PollInterval = 10 * time.Minute
		c.FailureTimeout = 24 * time.Hour
	}))
	wi436EnableObserve(t, f)
	base := wi436RemoteHead(t, f, project, "main")
	f.GitHub().SetProtection(project, "main",
		fakegithub.RequiredCheck{Context: "alpha", AppID: 1},
		fakegithub.RequiredCheck{Context: "beta", AppID: 1},
		fakegithub.RequiredCheck{Context: "zeta", AppID: 1},
	)
	f.GitHub().SetChecks(project, base,
		fakegithub.CheckRun{ID: 101, Name: "alpha", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 201, HeadSHA: base, StartedAt: time.Now().UTC().Add(-30 * time.Minute), CompletedAt: time.Now().UTC().Add(-29 * time.Minute)},
		fakegithub.CheckRun{ID: 102, Name: "beta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 201, HeadSHA: base, StartedAt: time.Now().UTC().Add(-30 * time.Minute), CompletedAt: time.Now().UTC().Add(-29 * time.Minute)},
		fakegithub.CheckRun{ID: 103, Name: "zeta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 201, HeadSHA: base, StartedAt: time.Now().UTC().Add(-30 * time.Minute), CompletedAt: time.Now().UTC().Add(-28 * time.Minute)},
	)
	wi436StartProject(t, f, project)
	start := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second)

	// Segment A: first attempt fails on two workflow runs, retry succeeds and lands.
	branchA := "train/main/report-a"
	headA := wi436CreateBranch(t, f, project, base, branchA, map[string]string{"report/a.txt": "a\n"})
	segA := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branchA, "head": headA, "base": base,
		"tag": "report-a", "requested_by": "engineer/l3",
	})
	checkA := wi436WaitChecking(t, f, project, "main", segA.SegmentID)
	if checkA.CheckPR == nil {
		t.Fatalf("segment A has no check PR")
	}
	prA := *checkA.CheckPR
	f.GitHub().SetChecks(project, headA,
		fakegithub.CheckRun{ID: 1001, Name: "alpha", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 101, HeadSHA: headA, StartedAt: start, CompletedAt: start.Add(60 * time.Second), DetailsURL: "https://example.test/checks/alpha"},
		fakegithub.CheckRun{ID: 1002, Name: "beta", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 102, HeadSHA: headA, StartedAt: start, CompletedAt: start.Add(60 * time.Second), DetailsURL: "https://example.test/checks/beta"},
		fakegithub.CheckRun{ID: 1003, Name: "zeta", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 101, HeadSHA: headA, StartedAt: start, CompletedAt: start.Add(90 * time.Second)},
	)
	f.GitHub().SetWorkflowRuns(project,
		fakegithub.WorkflowRun{
			ID: 901, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: headA,
			HeadBranch: branchA, CheckSuiteID: 101, RunAttempt: 1, StartedAt: start, UpdatedAt: start.Add(60 * time.Second),
			URL: "https://example.test/runs/901", PullRequests: []int{prA},
		},
		fakegithub.WorkflowRun{
			ID: 902, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: headA,
			HeadBranch: branchA, CheckSuiteID: 102, RunAttempt: 1, StartedAt: start, UpdatedAt: start.Add(65 * time.Second),
			URL: "https://example.test/runs/902", PullRequests: []int{prA},
		},
	)
	f.GitHub().SetJobs(project, 901,
		fakegithub.Job{ID: 1011, RunID: 901, Name: "alpha", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/1011"},
		fakegithub.Job{ID: 1012, RunID: 901, Name: "zeta", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/1012"},
	)
	f.GitHub().SetJobs(project, 902,
		fakegithub.Job{ID: 1021, RunID: 902, Name: "beta", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/1021"},
	)
	wi436Sync(t, f, project, "main")
	wi436WaitSegment(t, f, project, "main", segA.SegmentID, func(seg train.SegmentStatus) bool {
		return seg.State == "failed"
	})

	var retried train.RetryResponse
	wi436SegmentAction(t, f, project, segA.SegmentID, "retry", map[string]any{"requested_by": "engineer/l3"}, &retried)
	f.WaitTrainIdle()
	retryStart := start.Add(5 * time.Minute)
	f.GitHub().SetChecks(project, headA,
		fakegithub.CheckRun{ID: 1201, Name: "alpha", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 101, HeadSHA: headA, StartedAt: retryStart, CompletedAt: retryStart.Add(60 * time.Second)},
		fakegithub.CheckRun{ID: 1202, Name: "beta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 102, HeadSHA: headA, StartedAt: retryStart, CompletedAt: retryStart.Add(60 * time.Second)},
		fakegithub.CheckRun{ID: 1203, Name: "zeta", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 101, HeadSHA: headA, StartedAt: retryStart, CompletedAt: retryStart.Add(90 * time.Second)},
	)
	f.GitHub().SetWorkflowRuns(project,
		fakegithub.WorkflowRun{
			ID: 901, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: headA,
			HeadBranch: branchA, CheckSuiteID: 101, RunAttempt: 2, StartedAt: retryStart, UpdatedAt: retryStart.Add(2 * time.Minute),
			URL: "https://example.test/runs/901", PullRequests: []int{prA},
		},
		fakegithub.WorkflowRun{
			ID: 902, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: headA,
			HeadBranch: branchA, CheckSuiteID: 102, RunAttempt: 2, StartedAt: retryStart, UpdatedAt: retryStart.Add(2*time.Minute + 10*time.Second),
			URL: "https://example.test/runs/902", PullRequests: []int{prA},
		},
	)
	f.GitHub().SetJobs(project, 901,
		fakegithub.Job{ID: 1211, RunID: 901, Name: "alpha", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/1211"},
		fakegithub.Job{ID: 1212, RunID: 901, Name: "zeta", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/1212"},
	)
	f.GitHub().SetJobs(project, 902,
		fakegithub.Job{ID: 1221, RunID: 902, Name: "beta", Status: "completed", Conclusion: "success", URL: "https://example.test/jobs/1221"},
	)
	wi436LandSegment(t, f, project, segA.SegmentID)

	// Segment B lands on its first pass.
	branchB := "train/main/report-b"
	headB := wi436CreateBranch(t, f, project, headA, branchB, map[string]string{"report/b.txt": "b\n"})
	segB := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branchB, "head": headB, "base": headA,
		"tag": "report-b", "requested_by": "engineer/l3",
	})
	checkB := wi436WaitChecking(t, f, project, "main", segB.SegmentID)
	if checkB.CheckPR == nil {
		t.Fatalf("segment B has no check PR")
	}
	wi436ScriptSuccessSegment(t, f, project, headB, branchB, *checkB.CheckPR, 1300, 903, 103, start.Add(6*time.Minute))
	wi436LandSegment(t, f, project, segB.SegmentID)

	// Segment C is an urgent insert and lands on its first pass.
	branchC := "train/main/report-c"
	headC := wi436CreateBranch(t, f, project, headB, branchC, map[string]string{"report/c.txt": "c\n"})
	segC := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branchC, "head": headC, "base": headB,
		"tag": "report-c", "requested_by": "engineer/l3", "mode": "urgent", "reason": "hotfix",
	})
	checkC := wi436WaitChecking(t, f, project, "main", segC.SegmentID)
	if checkC.CheckPR == nil {
		t.Fatalf("segment C has no check PR")
	}
	wi436ScriptSuccessSegment(t, f, project, headC, branchC, *checkC.CheckPR, 1400, 904, 104, start.Add(7*time.Minute))
	wi436LandSegment(t, f, project, segC.SegmentID)

	// Segments D and E queue unstarted; cancelling D voids both in acceptance order.
	branchD := "train/main/report-d"
	headD := wi436CreateBranch(t, f, project, headC, branchD, map[string]string{"report/d.txt": "d\n"})
	segD := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branchD, "head": headD, "base": headC,
		"tag": "report-d", "requested_by": "engineer/l3",
	})
	branchE := "train/main/report-e"
	headE := wi436CreateBranch(t, f, project, headD, branchE, map[string]string{"report/e.txt": "e\n"})
	segE := wi436Submit(t, f, project, map[string]any{
		"target": "main", "branch": branchE, "head": headE, "base": headD,
		"tag": "report-e", "requested_by": "engineer/l3",
	})
	if segD.State != "accepted" || segE.State != "accepted" {
		t.Fatalf("queued segments D/E states = %q/%q, want accepted", segD.State, segE.State)
	}
	cancelled := wi436Cancel(t, f, project, segD.SegmentID, "batch cancelled")
	if len(cancelled.VoidedSegments) != 2 || cancelled.VoidedSegments[0] != segD.SegmentID || cancelled.VoidedSegments[1] != segE.SegmentID {
		t.Fatalf("cancel D voided_segments = %v, want [%d %d]", cancelled.VoidedSegments, segD.SegmentID, segE.SegmentID)
	}
	f.WaitTrainIdle()

	sinceTime := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	since := sinceTime.Format(time.RFC3339)
	report := wi436ReportHTTP(t, f, project, "main", since, "")
	if report.Target != "main" || !report.From.Equal(sinceTime) {
		t.Fatalf("report target/from = %q/%s, want main/%s", report.Target, report.From, sinceTime)
	}
	if len(report.Landed) != 3 {
		t.Fatalf("report landed = %+v, want A B C", report.Landed)
	}
	landed := wi436ReportLandedIDs(report)
	for _, id := range []int64{segA.SegmentID, segB.SegmentID, segC.SegmentID} {
		item, ok := landed[id]
		if !ok || item.DurationSeconds < 0 || item.LandedAt.Before(sinceTime) || item.LandedAt.After(report.To) {
			t.Fatalf("report landed[%d] = %+v (present=%t), want landed inside window", id, item, ok)
		}
	}
	if len(report.Voided) != 2 {
		t.Fatalf("report voided = %+v, want D E", report.Voided)
	}
	voided := wi436ReportVoidedByID(report)
	for _, want := range []struct {
		id     int64
		reason string
	}{{segD.SegmentID, "cancelled"}, {segE.SegmentID, "superseded"}} {
		item, ok := voided[want.id]
		if !ok || item.Reason != want.reason {
			t.Fatalf("report voided[%d] = %+v (present=%t), want %s", want.id, item, ok, want.reason)
		}
	}
	if report.Checks.Runs != 6 || report.Checks.Passed != 4 || report.Checks.Failed != 2 {
		t.Fatalf("report checks = %+v, want runs 6 passed 4 failed 2", report.Checks)
	}
	if report.Rates.FirstPassDenominator != 3 || report.Rates.FirstPassNumerator != 2 || report.Rates.FirstPass == nil {
		t.Fatalf("report rates = %+v, want first pass 2/3", report.Rates)
	}
	if delta := *report.Rates.FirstPass - 2.0/3.0; delta < -0.0001 || delta > 0.0001 {
		t.Fatalf("first pass ratio = %v, want 2/3", *report.Rates.FirstPass)
	}
	if report.Rates.MedianTimeToLandSeconds < 0 {
		t.Fatalf("median time to land = %d, want non-negative", report.Rates.MedianTimeToLandSeconds)
	}
	if report.Retries != 1 || report.UrgentInserts != 1 {
		t.Fatalf("report retries/urgent = %d/%d, want 1/1", report.Retries, report.UrgentInserts)
	}
	if len(report.Performance.Histograms) != 23 {
		t.Fatalf("report histograms = %d, want 23 fixed series", len(report.Performance.Histograms))
	}
	runPassed := wi436ReportHistogram(t, report, "check_run_duration_seconds", map[string]string{"result": "passed"})
	runFailed := wi436ReportHistogram(t, report, "check_run_duration_seconds", map[string]string{"result": "failed"})
	if runPassed.Count != 4 || runFailed.Count != 2 || runPassed.SumSeconds <= 0 || runFailed.SumSeconds <= 0 {
		t.Fatalf("check run duration histograms = passed %+v failed %+v, want 4/2 with positive sums", runPassed, runFailed)
	}
	checkPassed := wi436ReportHistogram(t, report, "check_duration_seconds", map[string]string{"result": "passed"})
	checkFailed := wi436ReportHistogram(t, report, "check_duration_seconds", map[string]string{"result": "failed"})
	if checkPassed.Count != 9 || checkFailed.Count != 3 || checkPassed.SumSeconds <= 0 || checkFailed.SumSeconds <= 0 {
		t.Fatalf("check duration histograms = passed %+v failed %+v, want 9/3", checkPassed, checkFailed)
	}
	waitSegment := wi436ReportHistogram(t, report, "check_wait_seconds", map[string]string{"kind": "segment"})
	waitUrgent := wi436ReportHistogram(t, report, "check_wait_seconds", map[string]string{"kind": "urgent"})
	if waitSegment.Count < 2 || waitUrgent.Count != 1 {
		t.Fatalf("check wait histograms = segment %+v urgent %+v, want segment >=2 urgent 1", waitSegment, waitUrgent)
	}
	landWait := wi436ReportHistogram(t, report, "land_wait_seconds", map[string]string{})
	if landWait.Count != 3 {
		t.Fatalf("land wait histogram = %+v, want 3 landed segments", landWait)
	}
	segLanded := wi436ReportHistogram(t, report, "segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "landed"})
	urgentLanded := wi436ReportHistogram(t, report, "segment_duration_seconds", map[string]string{"kind": "urgent", "outcome": "landed"})
	segVoided := wi436ReportHistogram(t, report, "segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "voided"})
	if segLanded.Count != 2 || urgentLanded.Count != 1 || segVoided.Count != 2 {
		t.Fatalf("segment duration landed/urgent/voided = %d/%d/%d, want 2/1/2", segLanded.Count, urgentLanded.Count, segVoided.Count)
	}
	failureRetry := wi436ReportHistogram(t, report, "failure_wait_seconds", map[string]string{"action": "retry"})
	if failureRetry.Count != 1 {
		t.Fatalf("failure wait retry histogram = %+v, want 1", failureRetry)
	}
	for _, name := range []string{"alpha", "beta", "zeta"} {
		job := wi436ReportJob(t, report, name)
		if job.Runs < 4 || job.Passed < 3 || job.Failed < 1 || job.MedianSeconds <= 0 {
			t.Fatalf("report job %q = %+v, want >=4 runs >=3 passed >=1 failed with positive median", name, job)
		}
	}

	limited1 := wi436ReportHTTP(t, f, project, "main", since, "1")
	if len(limited1.Landed) != 1 || !limited1.HasMore.Landed || len(limited1.Voided) != 1 || !limited1.HasMore.Voided {
		t.Fatalf("report limit=1 landed=%d voided=%d has_more=%+v, want truncated lists", len(limited1.Landed), len(limited1.Voided), limited1.HasMore)
	}
	limited2 := wi436ReportHTTP(t, f, project, "main", since, "2")
	if len(limited2.Landed) != 2 || !limited2.HasMore.Landed || len(limited2.Voided) != 2 || limited2.HasMore.Voided {
		t.Fatalf("report limit=2 landed=%d voided=%d has_more=%+v, want landed truncated and both voided", len(limited2.Landed), len(limited2.Voided), limited2.HasMore)
	}

	session := f.Session(project, "report-session")
	var mcpReport train.ReportResponse
	session.Do(t, "train.report", map[string]any{"target": "main", "since": since}, &mcpReport)
	httpCompare, mcpCompare := report, mcpReport
	httpCompare.To = time.Time{}
	mcpCompare.To = time.Time{}
	if !reflect.DeepEqual(httpCompare, mcpCompare) {
		t.Fatalf("MCP train.report differs from HTTP report\nhttp=%+v\nmcp=%+v", httpCompare, mcpCompare)
	}

	status := f.Status(project, "main")
	if status.Cursor <= 0 {
		t.Fatalf("status cursor = %d, want positive", status.Cursor)
	}
	eventsQuery := url.Values{}
	eventsQuery.Set("project", project)
	eventsQuery.Set("since", strconv.FormatInt(status.Cursor, 10))
	eventsQuery.Set("wait", "2")
	eventsQuery.Set("limit", "10")
	eventsStart := time.Now()
	eventsRes := f.Request(http.MethodGet, "/api/v1/trains/main/events?"+eventsQuery.Encode(), nil, nil)
	eventsElapsed := time.Since(eventsStart)
	if eventsRes.Status != http.StatusOK {
		t.Fatalf("train.events wait answered %d: %s", eventsRes.Status, eventsRes.Body)
	}
	var page train.EventsResponse
	eventsRes.DecodeJSON(t, &page)
	if len(page.Events) != 0 {
		t.Fatalf("train.events wait returned events %+v, want empty after latest cursor", page.Events)
	}
	if eventsElapsed < 1500*time.Millisecond {
		t.Fatalf("train.events wait=2 returned after %s, want at least 1.5s", eventsElapsed)
	}

	observeQuery := url.Values{}
	observeQuery.Set("project", project)
	trainViewRes := f.Request(http.MethodGet, "/api/v1/observe/trains/main?"+observeQuery.Encode(), nil, nil)
	if trainViewRes.Status != http.StatusOK {
		t.Fatalf("observe train view answered %d: %s", trainViewRes.Status, trainViewRes.Body)
	}
	var trainView struct {
		Schema string `json:"schema"`
		Target string `json:"target"`
		Cursor int64  `json:"cursor"`
	}
	trainViewRes.DecodeJSON(t, &trainView)
	if trainView.Schema != "devflow.observe.train/v1" || trainView.Target != "main" || trainView.Cursor <= 0 {
		t.Fatalf("observe train view = %+v, want devflow.observe.train/v1 main with cursor > 0", trainView)
	}
	changesQuery := url.Values{}
	changesQuery.Set("project", project)
	changesQuery.Set("cursor", strconv.FormatInt(trainView.Cursor, 10))
	changesQuery.Set("wait", "1")
	changesRes := f.Request(http.MethodGet, "/api/v1/observe/trains/main/changes?"+changesQuery.Encode(), nil, nil)
	if changesRes.Status != http.StatusOK {
		t.Fatalf("observe changes answered %d: %s", changesRes.Status, changesRes.Body)
	}
	var changes struct {
		Schema     string `json:"schema"`
		Cursor     int64  `json:"cursor"`
		NextCursor int64  `json:"next_cursor"`
		Events     []any  `json:"events"`
	}
	changesRes.DecodeJSON(t, &changes)
	if changes.Schema != "devflow.observe.changes/v1" || changes.Cursor != trainView.Cursor || changes.NextCursor != trainView.Cursor || len(changes.Events) != 0 {
		t.Fatalf("observe changes = %+v, want current cursor %d with no events", changes, trainView.Cursor)
	}

	t.Run("observe metrics", func(t *testing.T) {
		_, samples := wi436Metrics(t, f)
		for _, sample := range samples {
			if !strings.HasPrefix(sample.Name, "devflow_github_request_duration_seconds") {
				continue
			}
			method := sample.Labels["method"]
			if method == "" || !wi436GitHubMethods[method] {
				t.Fatalf("github metric sample has invalid method label: %s %v", sample.Name, sample.Labels)
			}
		}
		if landedGauge, ok := wi436MetricScalar(samples, "devflow_landed_30d", map[string]string{"project": project, "target": "main"}); !ok || landedGauge != 3 {
			t.Fatalf("devflow_landed_30d = %v (present=%t), want 3", landedGauge, ok)
		}
		if voidedGauge, ok := wi436MetricScalar(samples, "devflow_voided_30d", map[string]string{"project": project, "target": "main", "reason": "cancelled"}); !ok || voidedGauge != 1 {
			t.Fatalf("devflow_voided_30d cancelled = %v (present=%t), want 1", voidedGauge, ok)
		}
		if voidedGauge, ok := wi436MetricScalar(samples, "devflow_voided_30d", map[string]string{"project": project, "target": "main", "reason": "superseded"}); !ok || voidedGauge != 1 {
			t.Fatalf("devflow_voided_30d superseded = %v (present=%t), want 1", voidedGauge, ok)
		}
		if retriesGauge, ok := wi436MetricScalar(samples, "devflow_retries_30d", map[string]string{"project": project, "target": "main"}); !ok || retriesGauge != 1 {
			t.Fatalf("devflow_retries_30d = %v (present=%t), want 1", retriesGauge, ok)
		}
		if urgentGauge, ok := wi436MetricScalar(samples, "devflow_urgent_inserts_30d", map[string]string{"project": project, "target": "main"}); !ok || urgentGauge != 1 {
			t.Fatalf("devflow_urgent_inserts_30d = %v (present=%t), want 1", urgentGauge, ok)
		}
		if count, ok := wi436MetricScalar(samples, "devflow_events_wait_seconds_count", map[string]string{"project": project, "operation": "train.events"}); !ok || count < 1 {
			t.Fatalf("devflow_events_wait_seconds count for train.events = %v (present=%t), want >=1", count, ok)
		}
		if sum, ok := wi436MetricScalar(samples, "devflow_events_wait_seconds_sum", map[string]string{"project": project, "operation": "train.events"}); !ok || sum < 1.5 {
			t.Fatalf("devflow_events_wait_seconds sum for train.events = %v (present=%t), want >=1.5", sum, ok)
		}
		if count, ok := wi436MetricScalar(samples, "devflow_events_wait_seconds_count", map[string]string{"project": project, "operation": "observe.changes"}); !ok || count < 1 {
			t.Fatalf("devflow_events_wait_seconds count for observe.changes = %v (present=%t), want >=1", count, ok)
		}
		if sum, ok := wi436MetricScalar(samples, "devflow_events_wait_seconds_sum", map[string]string{"project": project, "operation": "observe.changes"}); !ok || sum < 0.8 {
			t.Fatalf("devflow_events_wait_seconds sum for observe.changes = %v (present=%t), want >=0.8", sum, ok)
		}
		operationFound := false
		for _, sample := range samples {
			if sample.Name == "devflow_operation_duration_seconds_count" &&
				sample.Labels["project"] == project &&
				sample.Labels["operation"] == "train.report" &&
				sample.Labels["status"] == "200" &&
				sample.Value >= 1 {
				operationFound = true
				break
			}
		}
		if !operationFound {
			t.Fatal("metrics lack devflow_operation_duration_seconds for train.report status 200")
		}
		for _, histogram := range report.Performance.Histograms {
			if !strings.HasPrefix(histogram.Name, "devflow_") {
				t.Fatalf("report histogram %q does not use devflow_ prefix", histogram.Name)
			}
		}
		failedHist, ok := wi436MetricsHistogramCount(t, samples, "devflow_check_run_duration_seconds", map[string]string{
			"project": project, "target": "main", "result": "failed",
		})
		if !ok || failedHist != 2 {
			t.Fatalf("metrics check_run_duration failed count = %v (present=%t), want 2", failedHist, ok)
		}
	})

	t.Run("observe changes wait", func(t *testing.T) {
		waitQuery := url.Values{}
		waitQuery.Set("project", project)
		waitQuery.Set("cursor", strconv.FormatInt(trainView.Cursor, 10))
		waitQuery.Set("wait", "1")
		start := time.Now()
		res := f.Request(http.MethodGet, "/api/v1/observe/trains/main/changes?"+waitQuery.Encode(), nil, nil)
		elapsed := time.Since(start)
		if res.Status != http.StatusOK {
			t.Fatalf("observe changes wait answered %d: %s", res.Status, res.Body)
		}
		var waited struct {
			Schema     string `json:"schema"`
			Cursor     int64  `json:"cursor"`
			NextCursor int64  `json:"next_cursor"`
			Events     []any  `json:"events"`
		}
		res.DecodeJSON(t, &waited)
		if waited.Schema != "devflow.observe.changes/v1" || waited.Cursor != trainView.Cursor || len(waited.Events) != 0 {
			t.Fatalf("observe changes wait = %+v, want current cursor %d with no events", waited, trainView.Cursor)
		}
		if elapsed < 800*time.Millisecond {
			t.Fatalf("observe changes wait=1 returned after %s, want at least 800ms", elapsed)
		}
	})

	reportBeforeRestart := report
	f.WaitTrainIdle()
	f.Restart()
	reportAfterRestart := wi436ReportHTTP(t, f, project, "main", since, "")
	beforeCompare, afterCompare := reportBeforeRestart, reportAfterRestart
	beforeCompare.To = time.Time{}
	afterCompare.To = time.Time{}
	if !reflect.DeepEqual(beforeCompare, afterCompare) {
		t.Fatalf("report changed across restart\nbefore=%+v\nafter=%+v", beforeCompare, afterCompare)
	}
}

func wi436LandSegment(t *testing.T, f *trainFixture, project string, segmentID int64) {
	t.Helper()
	for attempt := 0; attempt < 8; attempt++ {
		wi436Sync(t, f, project, "main")
		state := wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", segmentID)
		if state == "landed" {
			return
		}
	}
	t.Fatalf("segment %d did not land; state=%q", segmentID, wi436DBString(t, f, "SELECT state FROM train_segments WHERE id = ?", segmentID))
}
