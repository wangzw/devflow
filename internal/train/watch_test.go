package train

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

const watchTestHangTimeout = 5 * time.Second

var watchTestGinMode sync.Once

func watchTestSetGinMode() {
	watchTestGinMode.Do(func() { gin.SetMode(gin.TestMode) })
}

func watchTestContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), watchTestHangTimeout)
	t.Cleanup(cancel)
	return ctx, cancel
}

func watchTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main", Clone: "/tmp/" + name}
}

type watchTestGitHub struct {
	github.Client
	mu       sync.Mutex
	branches map[string]string
	errs     map[string]error
	calls    map[string]int
}

func newWatchTestGitHub(branches map[string]string) *watchTestGitHub {
	g := &watchTestGitHub{
		branches: make(map[string]string, len(branches)),
		errs:     make(map[string]error),
		calls:    make(map[string]int),
	}
	for branch, sha := range branches {
		g.branches[branch] = sha
	}
	return g
}

func (g *watchTestGitHub) setBranch(branch, sha string) {
	g.mu.Lock()
	g.branches[branch] = sha
	delete(g.errs, branch)
	g.mu.Unlock()
}

func (g *watchTestGitHub) removeBranch(branch string) {
	g.mu.Lock()
	delete(g.branches, branch)
	g.mu.Unlock()
}

func (g *watchTestGitHub) setBranchError(branch string, err error) {
	g.mu.Lock()
	g.errs[branch] = err
	g.mu.Unlock()
}

func (g *watchTestGitHub) branchHeadCallCount(branch string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[branch]
}

func (g *watchTestGitHub) BranchHead(_ context.Context, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.calls == nil {
		g.calls = make(map[string]int)
	}
	g.calls[branch]++
	if err := g.errs[branch]; err != nil {
		return "", err
	}
	if sha, ok := g.branches[branch]; ok {
		return sha, nil
	}
	return "", &github.Error{Kind: github.NotFound, Message: "branch not found"}
}

type watchTestFactory struct {
	github.Factory
	client *watchTestGitHub
}

func (f *watchTestFactory) View(string) github.Client {
	return f.client
}

func watchTestSessions(projects map[string]external.Project, defaultProject external.Project) *managerResolveSessions {
	sess := &managerResolveSessions{}
	sess.fn = func(_ context.Context, _ *gorm.DB, explicit string) (external.Project, error) {
		if explicit == "" {
			if defaultProject.ID <= 0 {
				return external.Project{}, apperr.New(apperr.InvalidArgument, "session was registered without a project; this call must specify project")
			}
			return defaultProject, nil
		}
		if project, ok := projects[explicit]; ok {
			return project, nil
		}
		if !strings.Contains(explicit, "/") {
			return external.Project{}, apperr.New(apperr.InvalidArgument, "invalid project %q", explicit)
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "registered projects: acme/app")
	}
	return sess
}

func watchTestConfig(project external.Project) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = project.Target
	if cfg.DefaultTarget == "" {
		cfg.DefaultTarget = "main"
	}
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

type watchTestEnv struct {
	manager *Manager
	db      *gorm.DB
	gh      *watchTestGitHub
	clk     *managerTestClock
	sess    *managerResolveSessions
	project external.Project
	svc     *Service
	actor   *targetActor
	repo    string
	now     time.Time
}

func newWatchTestManager(t *testing.T, configure func(*Config, *watchTestGitHub), sess *managerResolveSessions) *watchTestEnv {
	t.Helper()
	managerTestUseBaselineSeams(t)
	project := watchTestProject(501, "acme/app")
	gh := newWatchTestGitHub(map[string]string{"main": "head-main"})
	cfg := watchTestConfig(project)
	if configure != nil {
		configure(&cfg, gh)
	}
	if sess == nil {
		sess = watchTestSessions(map[string]external.Project{"acme/app": project}, project)
	}
	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.Sessions = sess
	opts.ConfigFor = func(project external.Project) (Config, error) {
		out := cfg.Normalize()
		if out.DefaultTarget == "" {
			out.DefaultTarget = project.Target
		}
		return out, nil
	}
	hook := &managerTestFactoryHook{factory: &watchTestFactory{client: gh}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	return &watchTestEnv{manager: m, db: opts.DB, gh: gh, clk: clk, sess: sess, project: project}
}

func watchTestResolve(t *testing.T, env *watchTestEnv, project, target string) (*Service, *targetActor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), watchTestHangTimeout)
	defer cancel()
	svc, err := env.manager.Resolve(ctx, project)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", project, err)
	}
	actor, perr := svc.actorFor(ctx, target, targetAutoRegister)
	if perr != nil {
		t.Fatalf("actorFor(%q) problem = %+v", target, perr)
	}
	return svc, actor
}

func newWatchTestEnv(t *testing.T, configure func(*Config, *watchTestGitHub)) (*watchTestEnv, *targetActor) {
	t.Helper()
	env := newWatchTestManager(t, configure, nil)
	svc, actor := watchTestResolve(t, env, "", "main")
	env.svc = svc
	env.actor = actor
	env.repo = svc.repoKey()
	env.now = env.clk.Now()
	return env, actor
}

type watchFrame struct {
	Event string
	Data  string
}

func readWatchFrame(r *bufio.Reader) (watchFrame, error) {
	var frame watchFrame
	var dataLines []string
	sawField := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return watchFrame{}, err
		}
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if !sawField {
				return watchFrame{}, errors.New("empty SSE frame")
			}
			break
		}
		if strings.HasPrefix(line, ":") {
			return watchFrame{}, fmt.Errorf("unexpected SSE comment: %q", line)
		}
		field, value, ok := strings.Cut(line, ":")
		if !ok {
			return watchFrame{}, fmt.Errorf("malformed SSE line: %q", line)
		}
		value = strings.TrimPrefix(value, " ")
		sawField = true
		switch field {
		case "event":
			if frame.Event != "" {
				return watchFrame{}, errors.New("duplicate SSE event field")
			}
			frame.Event = value
		case "data":
			dataLines = append(dataLines, value)
		default:
			return watchFrame{}, fmt.Errorf("unexpected SSE field %q", field)
		}
	}
	frame.Data = strings.Join(dataLines, "\n")
	return frame, nil
}

func readWatchMessageFrame(t *testing.T, r *bufio.Reader) watchFrame {
	t.Helper()
	frame, err := readWatchFrame(r)
	if err != nil {
		t.Fatalf("reading watch frame: %v", err)
	}
	if frame.Event != watchEventName {
		t.Fatalf("watch frame event = %q, want %q", frame.Event, watchEventName)
	}
	return frame
}

func readWatchEnd(t *testing.T, r *bufio.Reader) []watchFrame {
	t.Helper()
	var frames []watchFrame
	for {
		frame, err := readWatchFrame(r)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return frames
		}
		if err != nil {
			t.Fatalf("reading watch stream to end: %v", err)
		}
		if frame.Event != watchEventName {
			t.Fatalf("watch frame event = %q, want %q", frame.Event, watchEventName)
		}
		frames = append(frames, frame)
	}
}

func decodeWatchReady(t *testing.T, frame watchFrame) watchReadyFrame {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(frame.Data), &raw); err != nil {
		t.Fatalf("decoding ready data %q: %v", frame.Data, err)
	}
	for _, key := range []string{"type", "target", "cursor", "observed_at"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("ready data %s lacks %q", frame.Data, key)
		}
	}
	if len(raw) != 4 {
		t.Errorf("ready data keys = %d, want 4: %s", len(raw), frame.Data)
	}
	var ready watchReadyFrame
	if err := json.Unmarshal([]byte(frame.Data), &ready); err != nil {
		t.Fatalf("decoding ready data %q: %v", frame.Data, err)
	}
	if ready.Type != "ready" {
		t.Fatalf("ready type = %q, want ready", ready.Type)
	}
	return ready
}

func decodeWatchEvent(t *testing.T, frame watchFrame) Event {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(frame.Data), &raw); err != nil {
		t.Fatalf("decoding event data %q: %v", frame.Data, err)
	}
	for _, key := range []string{"id", "type", "at", "target", "schema_version"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("event data %s lacks %q", frame.Data, key)
		}
	}
	var event Event
	if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
		t.Fatalf("decoding event data %q: %v", frame.Data, err)
	}
	if event.SchemaVersion != storeEventSchemaVersion {
		t.Errorf("event schema_version = %d, want %d", event.SchemaVersion, storeEventSchemaVersion)
	}
	return event
}

type watchTestServer struct {
	server *httptest.Server
	done   chan struct{}
}

func newWatchTestServer(t *testing.T, handler gin.HandlerFunc) *watchTestServer {
	t.Helper()
	watchTestSetGinMode()
	router := gin.New()
	done := make(chan struct{}, 64)
	router.GET("/api/v1/trains/:target/watch", func(c *gin.Context) {
		defer func() { done <- struct{}{} }()
		handler(c)
	})
	srv := httptest.NewServer(router)
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return &watchTestServer{server: srv, done: done}
}

type watchTestConfigSource struct {
	document []byte
}

func (watchTestConfigSource) Scheme() string { return "watchtest" }

func (s watchTestConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

func newWatchTestSpeedServer(t *testing.T, handler gin.HandlerFunc) *watchTestServer {
	t.Helper()
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{"address": "127.0.0.1:0"},
			},
			"endpoints": map[string]any{
				"test": map[string]any{"listener": "main", "prefixes": []string{"/"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshaling the speed config: %v", err)
	}

	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "watch-test-config",
		Resources: []any{watchTestConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name:     "watch-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			endpoint, endpointErr := router.Endpoint("test")
			if endpointErr != nil {
				return endpointErr
			}
			endpoint.Route(trainWatchOperation.Method, trainSpec.ResolvePath(trainWatchOperation.Path), handler)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})
	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "watchtest:config"})
	if err != nil {
		t.Fatalf("loading the speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the watch test endpoint stopped before serving: %v", runErr)
	case <-time.After(watchTestHangTimeout):
		cancel()
		t.Fatal("the watch test endpoint did not reach Serve")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case stopErr := <-result:
			if stopErr != nil {
				t.Errorf("the watch test endpoint stopped with an error: %v", stopErr)
			}
		case <-time.After(watchTestHangTimeout):
			t.Error("the watch test endpoint did not stop")
		}
	})

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		t.Fatalf("resolving the speed dispatcher: %v", err)
	}
	done := make(chan struct{}, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { done <- struct{}{} }()
		if err := dispatcher.Dispatch(r.Context(), "test", w, r); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return &watchTestServer{server: srv, done: done}
}

func (s *watchTestServer) openRequest(ctx context.Context, pathTarget, project string) (*http.Response, error) {
	requestURL := s.server.URL + "/api/v1/trains/" + pathTarget + "/watch"
	if project != "" {
		requestURL += "?project=" + url.QueryEscape(project)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	return s.server.Client().Do(req)
}

func (s *watchTestServer) open(t *testing.T, ctx context.Context, pathTarget string) *http.Response {
	t.Helper()
	resp, err := s.openRequest(ctx, pathTarget, "")
	if err != nil {
		t.Fatalf("opening watch stream: %v", err)
	}
	return resp
}

func (s *watchTestServer) openProject(t *testing.T, ctx context.Context, pathTarget, project string) *http.Response {
	t.Helper()
	resp, err := s.openRequest(ctx, pathTarget, project)
	if err != nil {
		t.Fatalf("opening watch stream for project %q: %v", project, err)
	}
	return resp
}

func (s *watchTestServer) waitDone(t *testing.T) {
	t.Helper()
	waitForWatchDone(t, s.done)
}

func waitForWatchDone(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(watchTestHangTimeout):
		t.Fatal("timed out waiting for watch handler to finish")
	}
}

func newWatchTestEngine(handler gin.HandlerFunc) *gin.Engine {
	watchTestSetGinMode()
	router := gin.New()
	router.GET("/api/v1/trains/:target/watch", handler)
	return router
}

func runWatchDirect(t *testing.T, engine *gin.Engine, ctx context.Context, targetPath, project string, w http.ResponseWriter) <-chan struct{} {
	t.Helper()
	requestURL := "/api/v1/trains/" + targetPath + "/watch"
	if project != "" {
		requestURL += "?project=" + url.QueryEscape(project)
	}
	req := httptest.NewRequest(http.MethodGet, requestURL, nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Errorf("watch handler panicked: %v", recovered)
			}
		}()
		engine.ServeHTTP(w, req)
	}()
	return done
}

func watchTestActorWatchCount(actor *targetActor) int {
	actor.mu.Lock()
	defer actor.mu.Unlock()
	return len(actor.watchers)
}

func waitForActorWatchCount(t *testing.T, actor *targetActor, want int) {
	t.Helper()
	deadline := time.Now().Add(watchTestHangTimeout)
	for {
		actor.mu.Lock()
		got := len(actor.watchers)
		ch := actor.change
		actor.mu.Unlock()
		if got == want {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out waiting for %d watchers, got %d", want, got)
		}
		select {
		case <-ch:
		case <-time.After(remaining):
			t.Fatalf("timed out waiting for %d watchers, got %d", want, got)
		}
	}
}

func commitWatchEvent(t *testing.T, actor *targetActor, draft EventDraft) Event {
	t.Helper()
	events := commitWatchBatch(t, actor, []EventDraft{draft})
	return events[0]
}

func commitWatchBatch(t *testing.T, actor *targetActor, drafts []EventDraft) []Event {
	t.Helper()
	result, err := actor.commit(context.Background(), func(_ *gorm.DB, b *eventBatch) error {
		for _, draft := range drafts {
			b.Add(draft)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("committing watch events: %v", err)
	}
	if len(result.Events) != len(drafts) {
		t.Fatalf("commit returned %d events, want %d", len(result.Events), len(drafts))
	}
	return result.Events
}

func watchEventDraft(typ, target string, at time.Time, marker string) EventDraft {
	switch typ {
	case "segment_accepted":
		return EventDraft{
			Type: typ,
			At:   at,
			Payload: SegmentAcceptedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     11,
				Kind:          "normal",
				Branch:        "merge/" + marker,
				Base:          "base-" + marker,
				Head:          "head-" + marker,
				Tag:           "tag-" + marker,
				RequestedBy:   "tester",
			},
		}
	case "segment_voided":
		return EventDraft{
			Type: typ,
			At:   at,
			Payload: SegmentVoidedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     12,
				Branch:        "merge/" + marker,
				Head:          "head-" + marker,
				Reason:        "cancelled",
				ReasonDetail:  marker,
				By:            "tester",
				NextBase:      "base-" + marker,
			},
		}
	case "target_paused":
		return EventDraft{
			Type: typ,
			At:   at,
			Payload: TargetPausedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         at,
				Reason:        marker,
				RequestedBy:   "tester",
			},
		}
	case "target_resumed":
		return EventDraft{
			Type: typ,
			At:   at,
			Payload: TargetResumedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         at,
				Reason:        marker,
				RequestedBy:   "tester",
			},
		}
	default:
		return EventDraft{
			Type: typ,
			At:   at,
			Payload: TargetPausedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				Since:         at,
				Reason:        marker,
				RequestedBy:   "tester",
			},
		}
	}
}

func assertWatchProblem(t *testing.T, resp *http.Response, wantStatus int, wantType string) map[string]any {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	if got := resp.Header.Get("Content-Type"); strings.Contains(got, "text/event-stream") {
		t.Errorf("problem Content-Type unexpectedly advertises event stream: %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got == "no-store" {
		t.Errorf("problem response carries SSE Cache-Control: no-store")
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading problem body: %v", err)
	}
	if strings.Contains(string(body), "event:") {
		t.Errorf("problem body contains SSE framing: %q", body)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decoding problem body %q: %v", body, err)
	}
	if got := doc["type"]; got != wantType {
		t.Errorf("problem type = %v, want %q", got, wantType)
	}
	if got, ok := doc["status"].(float64); !ok || int(got) != wantStatus {
		t.Errorf("problem status = %v, want %d", doc["status"], wantStatus)
	}
	if detail, _ := doc["detail"].(string); detail == "" {
		t.Errorf("problem detail is empty: %s", body)
	}
	return doc
}

type watchBlockingResponseWriter struct {
	mu          sync.Mutex
	header      http.Header
	status      int
	wroteHeader bool
	allowWrites int
	writes      int
	buf         bytes.Buffer

	blockedCh   chan struct{}
	blockOnce   sync.Once
	unblockCh   chan struct{}
	unblockOnce sync.Once
	wroteCh     chan struct{}
	deadlineMu  sync.Mutex
	deadline    time.Time
}

func newWatchBlockingResponseWriter(allowWrites int) *watchBlockingResponseWriter {
	return &watchBlockingResponseWriter{
		header:      make(http.Header),
		allowWrites: allowWrites,
		blockedCh:   make(chan struct{}),
		unblockCh:   make(chan struct{}),
		wroteCh:     make(chan struct{}, 128),
	}
}

func (w *watchBlockingResponseWriter) Header() http.Header {
	return w.header
}

func (w *watchBlockingResponseWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.wroteHeader {
		w.wroteHeader = true
		w.status = code
	}
}

func (w *watchBlockingResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	if w.writes <= w.allowWrites {
		n, err := w.buf.Write(p)
		w.mu.Unlock()
		select {
		case w.wroteCh <- struct{}{}:
		default:
		}
		return n, err
	}
	w.mu.Unlock()
	w.blockOnce.Do(func() { close(w.blockedCh) })
	<-w.unblockCh
	return 0, errors.New("watch stream write interrupted")
}

func (w *watchBlockingResponseWriter) Flush() {}

func (w *watchBlockingResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadlineMu.Lock()
	w.deadline = deadline
	w.deadlineMu.Unlock()
	if !deadline.IsZero() {
		w.unblockOnce.Do(func() { close(w.unblockCh) })
	}
	return nil
}

func (w *watchBlockingResponseWriter) writeDeadline() (time.Time, bool) {
	w.deadlineMu.Lock()
	defer w.deadlineMu.Unlock()
	return w.deadline, !w.deadline.IsZero()
}

func requireWatchWriteDeadlineInterrupt(t *testing.T, writer *watchBlockingResponseWriter, what string) {
	t.Helper()
	deadline, ok := writer.writeDeadline()
	if !ok {
		t.Fatalf("%s did not interrupt the blocked write through SetWriteDeadline", what)
	}
	if deadline.After(time.Now()) {
		t.Errorf("%s set write deadline %v in the future, want an expired deadline", what, deadline)
	}
}

func (w *watchBlockingResponseWriter) waitBlocked(t *testing.T) {
	t.Helper()
	select {
	case <-w.blockedCh:
	case <-time.After(watchTestHangTimeout):
		t.Fatal("timed out waiting for watch write to block")
	}
}

func (w *watchBlockingResponseWriter) waitWrites(t *testing.T, want int) {
	t.Helper()
	for i := 0; i < want; i++ {
		select {
		case <-w.wroteCh:
		case <-time.After(watchTestHangTimeout):
			t.Fatalf("timed out waiting for write %d", i+1)
		}
	}
}

func (w *watchBlockingResponseWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *watchBlockingResponseWriter) statusCode() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *watchBlockingResponseWriter) writeCalls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

func (w *watchBlockingResponseWriter) wasInterrupted() bool {
	select {
	case <-w.unblockCh:
		return true
	default:
		return false
	}
}

type watchFailingResponseWriter struct {
	mu          sync.Mutex
	header      http.Header
	status      int
	wroteHeader bool
	allowWrites int
	writes      int
	buf         bytes.Buffer
}

func newWatchFailingResponseWriter(allowWrites int) *watchFailingResponseWriter {
	return &watchFailingResponseWriter{header: make(http.Header), allowWrites: allowWrites}
}

func (w *watchFailingResponseWriter) Header() http.Header {
	return w.header
}

func (w *watchFailingResponseWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.wroteHeader {
		w.wroteHeader = true
		w.status = code
	}
}

func (w *watchFailingResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	if w.writes > w.allowWrites {
		return 0, errors.New("watch stream write failed")
	}
	return w.buf.Write(p)
}

func (w *watchFailingResponseWriter) Flush() {}

func (w *watchFailingResponseWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *watchFailingResponseWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *watchFailingResponseWriter) writeCalls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// TestWatchSSEHeadersReadyAndBaseline checks the SSE headers, status and ready
// frame baseline fields.
func TestWatchSSEHeadersReadyAndBaseline(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	before := commitWatchEvent(t, actor, watchEventDraft("target_paused", "main", env.now, "before-watch"))

	ctx, cancel := watchTestContext(t)
	srv := newWatchTestServer(t, newWatchHandler(env.manager))
	resp := srv.open(t, ctx, "main")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	reader := bufio.NewReader(resp.Body)
	ready := decodeWatchReady(t, readWatchMessageFrame(t, reader))
	if ready.Target != "main" {
		t.Errorf("ready target = %q, want main", ready.Target)
	}
	if ready.Cursor != before.ID {
		t.Errorf("ready cursor = %d, want baseline %d", ready.Cursor, before.ID)
	}
	if !ready.ObservedAt.Equal(env.now) {
		t.Errorf("ready observed_at = %v, want %v", ready.ObservedAt, env.now)
	}

	after := commitWatchEvent(t, actor, watchEventDraft("target_resumed", "main", env.now.Add(time.Second), "after-ready"))
	frame := readWatchMessageFrame(t, reader)
	event := decodeWatchEvent(t, frame)
	if event.ID != after.ID {
		t.Fatalf("first event id = %d, want %d (pre-ready event %d must not be pushed)", event.ID, after.ID, before.ID)
	}
	if event.Type != "target_resumed" || event.Target != "main" {
		t.Errorf("event = %+v, want target_resumed on main", event)
	}
	stored, err := env.svc.store.eventsAfter(env.db, env.repo, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("loading stored events: %v", err)
	}
	if len(stored) != 2 || stored[1].ID != after.ID {
		t.Fatalf("stored events = %+v, want before and after", stored)
	}
	wantJSON, err := json.Marshal(stored[1])
	if err != nil {
		t.Fatalf("marshaling stored event: %v", err)
	}
	if frame.Data != string(wantJSON) {
		t.Errorf("event frame data = %s, want %s", frame.Data, wantJSON)
	}

	cancel()
	_ = resp.Body.Close()
	srv.waitDone(t)
	waitForActorWatchCount(t, actor, 0)
}

// TestWatchEventFramesMatchEventsAndOrder checks watch event frames match
// train.events objects and event order.
func TestWatchEventFramesMatchEventsAndOrder(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	ctx, cancel := watchTestContext(t)
	srv := newWatchTestServer(t, newWatchHandler(env.manager))
	resp := srv.open(t, ctx, "main")
	reader := bufio.NewReader(resp.Body)
	ready := decodeWatchReady(t, readWatchMessageFrame(t, reader))
	if ready.Cursor != 0 {
		t.Fatalf("ready cursor = %d, want 0", ready.Cursor)
	}

	drafts := []EventDraft{
		watchEventDraft("segment_accepted", "main", env.now.Add(time.Second), "accepted"),
		watchEventDraft("segment_voided", "main", env.now.Add(2*time.Second), "cancelled"),
		watchEventDraft("target_paused", "main", env.now.Add(3*time.Second), "maintenance"),
	}
	committed := commitWatchBatch(t, actor, drafts)
	stored, err := env.svc.store.eventsAfter(env.db, env.repo, "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("loading stored events: %v", err)
	}
	if len(stored) != len(drafts) {
		t.Fatalf("stored events = %d, want %d", len(stored), len(drafts))
	}

	var previousID int64
	for i, want := range stored {
		frame := readWatchMessageFrame(t, reader)
		wantJSON, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("marshaling stored event: %v", err)
		}
		if frame.Data != string(wantJSON) {
			t.Errorf("frame %d data = %s, want %s", i, frame.Data, wantJSON)
		}
		event := decodeWatchEvent(t, frame)
		if event.ID != committed[i].ID || event.ID != want.ID {
			t.Errorf("frame %d id = %d, want %d", i, event.ID, want.ID)
		}
		if event.ID <= previousID {
			t.Errorf("frame %d id = %d is not after previous %d", i, event.ID, previousID)
		}
		previousID = event.ID
		if event.Type != drafts[i].Type || event.Target != "main" {
			t.Errorf("frame %d type/target = %q/%q, want %q/main", i, event.Type, event.Target, drafts[i].Type)
		}
	}
	if stored[0].Branch != "merge/accepted" || stored[0].SegmentID != 11 || stored[0].RequestedBy != "tester" {
		t.Errorf("accepted event payload = %+v", stored[0])
	}
	if stored[1].Reason != "cancelled" || stored[1].ReasonDetail != "cancelled" || stored[1].NextBase != "base-cancelled" {
		t.Errorf("voided event payload = %+v", stored[1])
	}
	if stored[2].Reason != "maintenance" || stored[2].RequestedBy != "tester" || !stored[2].Since.Equal(env.now.Add(3*time.Second)) {
		t.Errorf("paused event payload = %+v", stored[2])
	}

	cancel()
	_ = resp.Body.Close()
	srv.waitDone(t)
	waitForActorWatchCount(t, actor, 0)
}

// TestWatchPathDecodeAndAutoRegister checks ~ in the path decodes to / and an
// allowed target auto-registers.
func TestWatchPathDecodeAndAutoRegister(t *testing.T) {
	env, _ := newWatchTestEnv(t, func(_ *Config, gh *watchTestGitHub) {
		gh.setBranch("integ/release-1", "head-rel")
	})
	ctx, cancel := watchTestContext(t)
	srv := newWatchTestServer(t, newWatchHandler(env.manager))

	resp := srv.open(t, ctx, "integ~release-1")
	reader := bufio.NewReader(resp.Body)
	ready := decodeWatchReady(t, readWatchMessageFrame(t, reader))
	if ready.Target != "integ/release-1" {
		t.Fatalf("ready target = %q, want integ/release-1", ready.Target)
	}
	if ready.Cursor != 0 {
		t.Errorf("ready cursor = %d, want 0", ready.Cursor)
	}
	if !ready.ObservedAt.Equal(env.now) {
		t.Errorf("ready observed_at = %v, want %v", ready.ObservedAt, env.now)
	}
	if calls := env.gh.branchHeadCallCount("integ/release-1"); calls != 1 {
		t.Errorf("BranchHead calls for decoded target = %d, want 1", calls)
	}
	if calls := env.gh.branchHeadCallCount("integ~release-1"); calls != 0 {
		t.Errorf("BranchHead called with encoded target %d times", calls)
	}
	row, found, err := env.svc.store.targetByKey(env.db, env.repo, "integ/release-1")
	if err != nil || !found {
		t.Fatalf("auto-registered target missing: found=%v err=%v", found, err)
	}
	if row.TargetHead != "head-rel" || row.NextBase != "head-rel" || row.LastLandedHead != "head-rel" {
		t.Errorf("auto-registered baseline = %q/%q/%q, want head-rel", row.TargetHead, row.NextBase, row.LastLandedHead)
	}
	actor, ok := env.svc.actorByTarget("integ/release-1")
	if !ok || actor == nil {
		t.Fatal("auto-registered target actor missing")
	}
	event := commitWatchEvent(t, actor, watchEventDraft("target_paused", "integ/release-1", env.now.Add(time.Second), "pause"))
	frame := readWatchMessageFrame(t, reader)
	decoded := decodeWatchEvent(t, frame)
	if decoded.ID != event.ID || decoded.Target != "integ/release-1" {
		t.Errorf("event frame = %+v, want id %d on integ/release-1", decoded, event.ID)
	}

	ctx2, cancel2 := watchTestContext(t)
	resp2 := srv.open(t, ctx2, "integ~release-1")
	reader2 := bufio.NewReader(resp2.Body)
	ready2 := decodeWatchReady(t, readWatchMessageFrame(t, reader2))
	if ready2.Target != "integ/release-1" || ready2.Cursor != event.ID {
		t.Errorf("second ready = %+v, want target integ/release-1 cursor %d", ready2, event.ID)
	}
	if calls := env.gh.branchHeadCallCount("integ/release-1"); calls != 1 {
		t.Errorf("BranchHead calls after valid watch = %d, want 1", calls)
	}

	cancel()
	_ = resp.Body.Close()
	cancel2()
	_ = resp2.Body.Close()
	srv.waitDone(t)
	srv.waitDone(t)
	waitForActorWatchCount(t, actor, 0)
}

// TestWatchErrorResponses checks watch error paths return problems without SSE
// headers, including project resolution failures.
func TestWatchErrorResponses(t *testing.T) {
	t.Run("missing project", func(t *testing.T) {
		sess := watchTestSessions(nil, external.Project{})
		env := newWatchTestManager(t, nil, sess)
		ctx, _ := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandler(env.manager))
		resp := srv.open(t, ctx, "main")
		doc := assertWatchProblem(t, resp, http.StatusBadRequest, "urn:devflow:invalid-argument")
		if doc["title"] != "Bad Request" {
			t.Errorf("problem title = %v, want Bad Request", doc["title"])
		}
		srv.waitDone(t)
	})

	t.Run("invalid project", func(t *testing.T) {
		env := newWatchTestManager(t, nil, nil)
		ctx, _ := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandler(env.manager))
		resp := srv.openProject(t, ctx, "main", "invalid")
		assertWatchProblem(t, resp, http.StatusBadRequest, "urn:devflow:invalid-argument")
		srv.waitDone(t)
	})

	t.Run("unknown project", func(t *testing.T) {
		env := newWatchTestManager(t, nil, nil)
		ctx, _ := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandler(env.manager))
		resp := srv.openProject(t, ctx, "main", "acme/unknown")
		doc := assertWatchProblem(t, resp, http.StatusNotFound, "urn:devflow:not-found")
		if doc["title"] != "project not found" {
			t.Errorf("problem title = %v, want project not found", doc["title"])
		}
		srv.waitDone(t)
	})

	t.Run("disallowed target", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, nil)
		ctx, _ := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandler(env.manager))
		resp := srv.open(t, ctx, "feature~x")
		assertWatchProblem(t, resp, http.StatusBadRequest, "urn:devflow:invalid-argument")
		srv.waitDone(t)
	})

	t.Run("missing target", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, nil)
		ctx, _ := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandler(env.manager))
		resp := srv.open(t, ctx, "integ~missing")
		assertWatchProblem(t, resp, http.StatusNotFound, "urn:devflow:not-found")
		if calls := env.gh.branchHeadCallCount("integ/missing"); calls != 1 {
			t.Errorf("BranchHead calls for integ/missing = %d, want 1", calls)
		}
		if _, found, err := env.svc.store.targetByKey(env.db, env.repo, "integ/missing"); err != nil || found {
			t.Errorf("missing target record created: found=%v err=%v", found, err)
		}
		srv.waitDone(t)
	})

	t.Run("max targets", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, func(cfg *Config, gh *watchTestGitHub) {
			cfg.MaxTargets = 1
			gh.setBranch("integ/release-1", "head-rel")
		})
		ctx, _ := watchTestContext(t)
		srv := newWatchTestSpeedServer(t, newWatchHandler(env.manager))
		resp := srv.open(t, ctx, "integ~release-1")
		doc := assertWatchProblem(t, resp, http.StatusConflict, "urn:devflow:conflict")
		if doc["max_targets"] != float64(1) {
			t.Errorf("problem max_targets = %v, want 1", doc["max_targets"])
		}
		if calls := env.gh.branchHeadCallCount("integ/release-1"); calls != 0 {
			t.Errorf("BranchHead calls for over-limit target = %d, want 0", calls)
		}
		if _, found, err := env.svc.store.targetByKey(env.db, env.repo, "integ/release-1"); err != nil || found {
			t.Errorf("over-limit target record created: found=%v err=%v", found, err)
		}
		srv.waitDone(t)
	})

	t.Run("github auth and rate limit errors", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, func(_ *Config, gh *watchTestGitHub) {
			gh.setBranchError("integ/auth", &github.Error{Kind: github.Auth, Status: 401, Message: "bad token"})
			gh.setBranchError("integ/rate", &github.Error{Kind: github.RateLimited, Status: 429, Message: "slow down", RetryAfter: 2 * time.Second})
		})
		ctx, _ := watchTestContext(t)
		srv := newWatchTestSpeedServer(t, newWatchHandler(env.manager))

		respAuth := srv.open(t, ctx, "integ~auth")
		assertWatchProblem(t, respAuth, http.StatusBadGateway, "urn:devflow:auth-error")
		srv.waitDone(t)

		respRate := srv.open(t, ctx, "integ~rate")
		if got := respRate.Header.Get("Retry-After"); got != "2" {
			t.Errorf("Retry-After = %q, want 2", got)
		}
		assertWatchProblem(t, respRate, http.StatusServiceUnavailable, "urn:devflow:rate-limited")
		srv.waitDone(t)
	})

	t.Run("subscribe context errors return base 500", func(t *testing.T) {
		env, _ := newWatchTestEnv(t, nil)
		for _, tc := range []struct {
			name string
			ctx  func() (context.Context, context.CancelFunc)
		}{
			{
				name: "canceled",
				ctx: func() (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					return ctx, cancel
				},
			},
			{
				name: "deadline exceeded",
				ctx: func() (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
					return ctx, cancel
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := tc.ctx()
				defer cancel()
				perr := env.svc.watchSubscribeProblem(ctx, "main")
				if perr == nil {
					t.Fatal("watchSubscribeProblem returned nil")
				}
				wire := apperr.Problem(perr)
				if wire.Status != http.StatusInternalServerError || wire.Type != "urn:devflow:internal" ||
					wire.Title != "Internal Server Error" || wire.Detail != "internal server error" {
					t.Errorf("problem = status %d type %q title %q detail %q, want base 500",
						wire.Status, wire.Type, wire.Title, wire.Detail)
				}
			})
		}
		if perr := env.svc.watchSubscribeProblem(context.Background(), "integ/missing"); perr == nil || apperr.Problem(perr).Status != http.StatusNotFound {
			t.Errorf("missing target subscribe problem = %+v, want 404", perr)
		}
		if perr := (&Service{}).watchSubscribeProblem(context.Background(), "main"); perr == nil || apperr.Problem(perr).Status != http.StatusInternalServerError {
			t.Errorf("nil service subscribe problem = %+v, want 500", perr)
		}
	})

	t.Run("internal error returns base 500", func(t *testing.T) {
		svc, err := New(Options{
			Project: watchTestProject(509, "acme/log"),
			Config:  watchTestConfig(watchTestProject(509, "acme/log")),
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			Clock:   newManagerTestClock(),
		})
		if err != nil {
			t.Fatalf("creating service without database: %v", err)
		}
		ctx, _ := watchTestContext(t)
		perr := svc.watchSubscribeProblem(ctx, "main")
		if perr == nil {
			t.Fatal("watchSubscribeProblem returned nil")
		}
		wire := apperr.Problem(perr)
		if wire.Status != http.StatusInternalServerError || wire.Type != "urn:devflow:internal" ||
			wire.Title != "Internal Server Error" || wire.Detail != "internal server error" {
			t.Errorf("problem = %+v (problem %+v), want base 500", perr, wire)
		}
	})
}

// TestWatchWatcherBufferOverflow checks a full watcher buffer rejects further
// events and closing the watcher is idempotent.
func TestWatchWatcherBufferOverflow(t *testing.T) {
	w := newSSEWatcher()
	for i := int64(1); i <= watchBufferCapacity; i++ {
		if !w.enqueue(Event{ID: i}) {
			t.Fatalf("enqueue event %d returned false before capacity", i)
		}
	}
	if w.enqueue(Event{ID: watchBufferCapacity + 1}) {
		t.Fatal("enqueue past capacity returned true")
	}
	select {
	case <-w.closedCh:
		t.Fatal("watcher closed before its owner decided to close it")
	default:
	}
	w.close()
	w.close()
	select {
	case <-w.closedCh:
	default:
		t.Fatal("watcher close did not close closedCh")
	}
	if w.enqueue(Event{ID: watchBufferCapacity + 2}) {
		t.Fatal("enqueue after close returned true")
	}
	for i := int64(1); i <= watchBufferCapacity; i++ {
		if event := <-w.events; event.ID != i {
			t.Fatalf("buffered event = %d, want %d", event.ID, i)
		}
	}
}

// TestWatchOverflowEndsStreamAndUnregisters checks buffer overflow ends the
// stream, interrupts a blocked write, and unregisters the watcher.
func TestWatchOverflowEndsStreamAndUnregisters(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	ctx, cancel := watchTestContext(t)
	var logs bytes.Buffer
	ctx = speedlog.WithLogger(ctx, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	engine := newWatchTestEngine(newWatchHandler(env.manager))
	writer := newWatchBlockingResponseWriter(1)
	done := runWatchDirect(t, engine, ctx, "main", "", writer)
	waitForActorWatchCount(t, actor, 1)
	writer.waitWrites(t, 1)
	if !strings.Contains(writer.body(), `"type":"ready"`) {
		t.Fatalf("ready frame not written before blocking: %q", writer.body())
	}

	commitWatchEvent(t, actor, watchEventDraft("target_paused", "main", env.now, "first"))
	writer.waitBlocked(t)
	if writer.writeCalls() != 2 {
		t.Fatalf("write calls while blocked = %d, want 2", writer.writeCalls())
	}

	burst := make([]EventDraft, 0, watchBufferCapacity)
	for i := 0; i < watchBufferCapacity; i++ {
		burst = append(burst, watchEventDraft("target_paused", "main", env.now.Add(time.Duration(i+2)*time.Millisecond), fmt.Sprintf("buffered-%d", i)))
	}
	commitWatchBatch(t, actor, burst)
	if got := watchTestActorWatchCount(actor); got != 1 {
		t.Fatalf("watcher count after filling 64-event buffer = %d, want 1", got)
	}

	overflow := commitWatchEvent(t, actor, watchEventDraft("target_paused", "main", env.now.Add(time.Second), "overflow"))
	if got := watchTestActorWatchCount(actor); got != 0 {
		t.Fatalf("watcher count after 65th buffered event = %d, want 0", got)
	}
	waitForWatchDone(t, done)
	if !writer.wasInterrupted() {
		t.Error("blocked write was not interrupted when the watcher overflowed")
	}
	requireWatchWriteDeadlineInterrupt(t, writer, "watcher overflow")
	if got := logs.String(); strings.Contains(got, "level=WARN") || strings.Contains(got, "level=ERROR") {
		t.Errorf("watcher overflow logged WARN or ERROR: %s", got)
	}
	if got := writer.statusCode(); got != http.StatusOK {
		t.Errorf("response status = %d, want 200", got)
	}
	if got := writer.writeCalls(); got != 2 {
		t.Errorf("write calls after overflow = %d, want 2 (no silent extra frame)", got)
	}
	beforeCancel := writer.body()
	if strings.Contains(beforeCancel, fmt.Sprintf(`"id":%d`, overflow.ID)) {
		t.Errorf("overflow event %d was written: %q", overflow.ID, beforeCancel)
	}
	cancel()
	waitForActorWatchCount(t, actor, 0)
}

// TestWatchMultipleWatchersAndTargetsIsolation checks watchers are isolated by
// target and a slow watcher does not block others.
func TestWatchMultipleWatchersAndTargetsIsolation(t *testing.T) {
	env, mainActor := newWatchTestEnv(t, func(_ *Config, gh *watchTestGitHub) {
		gh.setBranch("integ/release-1", "head-rel")
	})
	ctx, cancel := watchTestContext(t)
	defer cancel()
	integActor, perr := env.svc.actorFor(ctx, "integ/release-1", targetAutoRegister)
	if perr != nil {
		t.Fatalf("resolving integ target: %+v", perr)
	}

	slowCtx, slowCancel := watchTestContext(t)
	engine := newWatchTestEngine(newWatchHandler(env.manager))
	slowWriter := newWatchBlockingResponseWriter(1)
	slowDone := runWatchDirect(t, engine, slowCtx, "main", "", slowWriter)
	waitForActorWatchCount(t, mainActor, 1)
	slowWriter.waitWrites(t, 1)

	srv := newWatchTestServer(t, newWatchHandler(env.manager))
	fastCtx, fastCancel := watchTestContext(t)
	fastResp := srv.open(t, fastCtx, "main")
	fastReader := bufio.NewReader(fastResp.Body)
	decodeWatchReady(t, readWatchMessageFrame(t, fastReader))
	waitForActorWatchCount(t, mainActor, 2)

	integCtx, integCancel := watchTestContext(t)
	integResp := srv.open(t, integCtx, "integ~release-1")
	integReader := bufio.NewReader(integResp.Body)
	decodeWatchReady(t, readWatchMessageFrame(t, integReader))
	waitForActorWatchCount(t, integActor, 1)

	mainOne := commitWatchEvent(t, mainActor, watchEventDraft("target_paused", "main", env.now, "main-1"))
	slowWriter.waitBlocked(t)
	fastOne := decodeWatchEvent(t, readWatchMessageFrame(t, fastReader))
	if fastOne.ID != mainOne.ID {
		t.Fatalf("fast main first event = %d, want %d", fastOne.ID, mainOne.ID)
	}

	mainTwo := commitWatchEvent(t, mainActor, watchEventDraft("target_resumed", "main", env.now.Add(time.Second), "main-2"))
	fastTwo := decodeWatchEvent(t, readWatchMessageFrame(t, fastReader))
	if fastTwo.ID != mainTwo.ID {
		t.Fatalf("fast main second event = %d, want %d", fastTwo.ID, mainTwo.ID)
	}

	integOne := commitWatchEvent(t, integActor, watchEventDraft("target_paused", "integ/release-1", env.now.Add(2*time.Second), "integ-1"))
	integFirst := decodeWatchEvent(t, readWatchMessageFrame(t, integReader))
	if integFirst.ID != integOne.ID || integFirst.Target != "integ/release-1" {
		t.Fatalf("integ first event = %+v, want %+v", integFirst, integOne)
	}

	mainThree := commitWatchEvent(t, mainActor, watchEventDraft("target_paused", "main", env.now.Add(3*time.Second), "main-3"))
	fastThree := decodeWatchEvent(t, readWatchMessageFrame(t, fastReader))
	if fastThree.ID != mainThree.ID || fastThree.Target != "main" {
		t.Fatalf("fast main third event = %+v, want %+v", fastThree, mainThree)
	}

	integTwo := commitWatchEvent(t, integActor, watchEventDraft("target_resumed", "integ/release-1", env.now.Add(4*time.Second), "integ-2"))
	integSecond := decodeWatchEvent(t, readWatchMessageFrame(t, integReader))
	if integSecond.ID != integTwo.ID || integSecond.Target != "integ/release-1" {
		t.Fatalf("integ second event = %+v, want %+v", integSecond, integTwo)
	}

	slowCancel()
	waitForWatchDone(t, slowDone)
	if !slowWriter.wasInterrupted() {
		t.Error("slow watcher write was not interrupted by request cancellation")
	}
	requireWatchWriteDeadlineInterrupt(t, slowWriter, "request cancellation")
	waitForActorWatchCount(t, mainActor, 1)
	if got := watchTestActorWatchCount(integActor); got != 1 {
		t.Errorf("integ watchers = %d, want 1", got)
	}

	fastCancel()
	integCancel()
	_ = fastResp.Body.Close()
	_ = integResp.Body.Close()
	srv.waitDone(t)
	srv.waitDone(t)
	waitForActorWatchCount(t, mainActor, 0)
	waitForActorWatchCount(t, integActor, 0)
}

// TestWatchClientDisconnectEndsStream checks a client disconnect ends the
// stream and unregisters the watcher.
func TestWatchClientDisconnectEndsStream(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	srv := newWatchTestServer(t, newWatchHandler(env.manager))

	addr := strings.TrimPrefix(srv.server.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dialing watch server: %v", err)
	}
	fmt.Fprintf(conn, "GET /api/v1/trains/main/watch HTTP/1.1\r\nHost: %s\r\n\r\n", addr)
	rawReader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(rawReader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("reading raw response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("raw status = %d, want 200", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)
	ready := decodeWatchReady(t, readWatchMessageFrame(t, reader))
	if ready.Target != "main" {
		t.Fatalf("ready target = %q, want main", ready.Target)
	}
	waitForActorWatchCount(t, actor, 1)

	_ = conn.Close()
	srv.waitDone(t)
	waitForActorWatchCount(t, actor, 0)
	_ = resp.Body.Close()
}

// TestWatchDrainingSignalEndsStream checks a draining signal ends streams
// cleanly or interrupts a blocked write.
func TestWatchDrainingSignalEndsStream(t *testing.T) {
	t.Run("idle stream closes cleanly", func(t *testing.T) {
		env, actor := newWatchTestEnv(t, nil)
		drainCh := make(chan struct{})
		handler := newWatchHandlerWithDraining(env.manager, func(context.Context) <-chan struct{} { return drainCh })
		srv := newWatchTestServer(t, handler)
		ctx, _ := watchTestContext(t)
		resp := srv.open(t, ctx, "main")
		reader := bufio.NewReader(resp.Body)
		decodeWatchReady(t, readWatchMessageFrame(t, reader))
		waitForActorWatchCount(t, actor, 1)

		close(drainCh)
		if frames := readWatchEnd(t, reader); len(frames) != 0 {
			t.Errorf("frames after drain = %d, want 0", len(frames))
		}
		srv.waitDone(t)
		_ = resp.Body.Close()
		waitForActorWatchCount(t, actor, 0)
	})

	t.Run("blocked write is interrupted", func(t *testing.T) {
		env, actor := newWatchTestEnv(t, nil)
		drainCh := make(chan struct{})
		handler := newWatchHandlerWithDraining(env.manager, func(context.Context) <-chan struct{} { return drainCh })
		engine := newWatchTestEngine(handler)
		ctx, cancel := watchTestContext(t)
		var logs bytes.Buffer
		ctx = speedlog.WithLogger(ctx, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		writer := newWatchBlockingResponseWriter(1)
		done := runWatchDirect(t, engine, ctx, "main", "", writer)
		waitForActorWatchCount(t, actor, 1)
		writer.waitWrites(t, 1)
		commitWatchEvent(t, actor, watchEventDraft("target_paused", "main", env.now, "blocked"))
		writer.waitBlocked(t)

		close(drainCh)
		waitForWatchDone(t, done)
		if !writer.wasInterrupted() {
			t.Error("blocked write was not interrupted by the draining signal")
		}
		requireWatchWriteDeadlineInterrupt(t, writer, "draining signal")
		if got := logs.String(); strings.Contains(got, "level=WARN") || strings.Contains(got, "level=ERROR") {
			t.Errorf("draining interrupt logged WARN or ERROR: %s", got)
		}
		cancel()
		waitForActorWatchCount(t, actor, 0)
	})

	t.Run("nil draining hook uses default", func(t *testing.T) {
		env, actor := newWatchTestEnv(t, nil)
		ctx, cancel := watchTestContext(t)
		srv := newWatchTestServer(t, newWatchHandlerWithDraining(env.manager, nil))
		resp := srv.open(t, ctx, "main")
		reader := bufio.NewReader(resp.Body)
		decodeWatchReady(t, readWatchMessageFrame(t, reader))
		waitForActorWatchCount(t, actor, 1)
		cancel()
		_ = resp.Body.Close()
		srv.waitDone(t)
		waitForActorWatchCount(t, actor, 0)
	})
}

// TestWatchTargetInvalidEndsStream checks an invalidated target ends its watch
// stream after delivering target_missing and rejects new watches.
func TestWatchTargetInvalidEndsStream(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	ctx, cancel := watchTestContext(t)
	srv := newWatchTestServer(t, newWatchHandler(env.manager))
	resp := srv.open(t, ctx, "main")
	reader := bufio.NewReader(resp.Body)
	ready := decodeWatchReady(t, readWatchMessageFrame(t, reader))
	if ready.Target != "main" {
		t.Fatalf("ready target = %q, want main", ready.Target)
	}
	waitForActorWatchCount(t, actor, 1)

	env.gh.removeBranch("main")
	now := env.clk.Now()
	result, err := actor.commitWithHooks(context.Background(), func(tx *gorm.DB, b *eventBatch) error {
		cur, found, err := env.svc.store.targetByKey(tx, env.repo, "main")
		if err != nil {
			return err
		}
		if !found {
			return errors.New("target row missing")
		}
		if err := env.svc.store.updateTargetColumns(tx, env.repo, "main", map[string]any{
			"invalid_at": now,
			"updated":    now,
		}); err != nil {
			return err
		}
		b.Add(EventDraft{
			Type: "target_missing",
			At:   now,
			Payload: TargetMissingPayload{
				Target:         "main",
				SchemaVersion:  storeEventSchemaVersion,
				LastHead:       cur.TargetHead,
				VoidedSegments: []int64{},
			},
		})
		return nil
	}, func(context.Context, commitResult) error {
		env.svc.retireActor(actor)
		actor.closeWatchersGraceful()
		return nil
	})
	if err != nil {
		t.Fatalf("invalidating target: %v", err)
	}
	if len(result.Events) != 1 || result.Events[0].Type != "target_missing" {
		t.Fatalf("committed events = %+v, want one target_missing", result.Events)
	}

	frames := readWatchEnd(t, reader)
	if len(frames) == 0 {
		t.Fatal("watch stream ended without a target_missing frame")
	}
	missingFrames := 0
	for _, frame := range frames {
		event := decodeWatchEvent(t, frame)
		if event.Type != "target_missing" {
			t.Errorf("frame after target invalidation = %+v, want target_missing", event)
			continue
		}
		missingFrames++
	}
	if missingFrames != 1 {
		t.Errorf("target_missing frames = %d, want 1", missingFrames)
	}
	srv.waitDone(t)
	_ = resp.Body.Close()
	cancel()
	waitForActorWatchCount(t, actor, 0)

	row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
	if err != nil || !found {
		t.Fatalf("invalid target record missing: found=%v err=%v", found, err)
	}
	if row.InvalidAt == nil {
		t.Error("target invalid_at is nil after invalidation")
	}

	ctx2, _ := watchTestContext(t)
	resp2 := srv.open(t, ctx2, "main")
	assertWatchProblem(t, resp2, http.StatusNotFound, "urn:devflow:not-found")
	srv.waitDone(t)
}

// TestWatchWriteFailureEndsStream checks a write failure ends the stream and
// unregisters the watcher.
func TestWatchWriteFailureEndsStream(t *testing.T) {
	env, actor := newWatchTestEnv(t, nil)
	ctx, cancel := watchTestContext(t)
	var logs bytes.Buffer
	ctx = speedlog.WithLogger(ctx, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	engine := newWatchTestEngine(newWatchHandler(env.manager))
	writer := newWatchFailingResponseWriter(1)
	done := runWatchDirect(t, engine, ctx, "main", "", writer)
	waitForActorWatchCount(t, actor, 1)
	commitWatchEvent(t, actor, watchEventDraft("target_paused", "main", env.now, "write-fail"))
	waitForWatchDone(t, done)
	if got := writer.writeCalls(); got != 2 {
		t.Errorf("write calls = %d, want 2 (ready and failed event)", got)
	}
	if !strings.Contains(writer.body(), `"type":"ready"`) {
		t.Errorf("ready frame missing from body: %q", writer.body())
	}
	if got := logs.String(); strings.Contains(got, "level=WARN") || strings.Contains(got, "level=ERROR") {
		t.Errorf("watch write failure logged WARN or ERROR: %s", got)
	}
	cancel()
	waitForActorWatchCount(t, actor, 0)
}

// TestWatchProjectResolutionAndIsolation checks explicit project queries and
// session-default resolution, per-project event isolation, and actor end
// cleanup.
func TestWatchProjectResolutionAndIsolation(t *testing.T) {
	first := external.Project{ID: 601, Name: "acme/default", Target: "main", Clone: "/tmp/acme/default"}
	second := external.Project{ID: 602, Name: "acme/second", Target: "main", Clone: "/tmp/acme/second"}
	sess := watchTestSessions(map[string]external.Project{
		"acme/default": first,
		"acme/second":  second,
	}, first)
	env := newWatchTestManager(t, nil, sess)
	svcFirst, actorFirst := watchTestResolve(t, env, "", "main")
	svcSecond, actorSecond := watchTestResolve(t, env, "acme/second", "main")
	if svcFirst == svcSecond || actorFirst == actorSecond {
		t.Fatal("projects share a service or target actor")
	}
	if svcFirst.repoKey() != "project:601" || svcSecond.repoKey() != "project:602" {
		t.Fatalf("repo keys = %q/%q, want project:601/project:602", svcFirst.repoKey(), svcSecond.repoKey())
	}

	ctxDefault, cancelDefault := watchTestContext(t)
	ctxExplicit, cancelExplicit := watchTestContext(t)
	ctxSecond, cancelSecond := watchTestContext(t)
	defer cancelSecond()
	srv := newWatchTestServer(t, newWatchHandler(env.manager))

	respDefault := srv.open(t, ctxDefault, "main")
	readerDefault := bufio.NewReader(respDefault.Body)
	readyDefault := decodeWatchReady(t, readWatchMessageFrame(t, readerDefault))
	if readyDefault.Target != "main" {
		t.Errorf("default ready target = %q, want main", readyDefault.Target)
	}

	respExplicit := srv.openProject(t, ctxExplicit, "main", "acme/default")
	readerExplicit := bufio.NewReader(respExplicit.Body)
	readyExplicit := decodeWatchReady(t, readWatchMessageFrame(t, readerExplicit))
	if readyExplicit.Target != "main" {
		t.Errorf("explicit default ready target = %q, want main", readyExplicit.Target)
	}

	respSecond := srv.openProject(t, ctxSecond, "main", "acme/second")
	readerSecond := bufio.NewReader(respSecond.Body)
	readySecond := decodeWatchReady(t, readWatchMessageFrame(t, readerSecond))
	if readySecond.Target != "main" {
		t.Errorf("second ready target = %q, want main", readySecond.Target)
	}

	waitForActorWatchCount(t, actorFirst, 2)
	waitForActorWatchCount(t, actorSecond, 1)

	now := env.clk.Now()
	firstEvent := commitWatchEvent(t, actorFirst, watchEventDraft("target_paused", "main", now, "default-1"))
	secondEvent := commitWatchEvent(t, actorSecond, watchEventDraft("target_paused", "main", now.Add(time.Second), "second-1"))
	thirdEvent := commitWatchEvent(t, actorFirst, watchEventDraft("target_resumed", "main", now.Add(2*time.Second), "default-2"))

	for name, reader := range map[string]*bufio.Reader{
		"default stream":  readerDefault,
		"explicit stream": readerExplicit,
	} {
		gotFirst := decodeWatchEvent(t, readWatchMessageFrame(t, reader))
		if gotFirst.ID != firstEvent.ID || gotFirst.Target != "main" {
			t.Errorf("%s first event = %+v, want %+v", name, gotFirst, firstEvent)
		}
		gotSecond := decodeWatchEvent(t, readWatchMessageFrame(t, reader))
		if gotSecond.ID != thirdEvent.ID || gotSecond.Target != "main" {
			t.Errorf("%s second event = %+v, want %+v", name, gotSecond, thirdEvent)
		}
	}
	gotSecondProject := decodeWatchEvent(t, readWatchMessageFrame(t, readerSecond))
	if gotSecondProject.ID != secondEvent.ID || gotSecondProject.Target != "main" {
		t.Errorf("second project event = %+v, want %+v", gotSecondProject, secondEvent)
	}
	if gotSecondProject.ID == firstEvent.ID || gotSecondProject.ID == thirdEvent.ID {
		t.Errorf("second project received another project's event: %+v", gotSecondProject)
	}

	storedFirst, err := svcFirst.store.eventsAfter(env.db, svcFirst.repoKey(), "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("loading first project events: %v", err)
	}
	if len(storedFirst) != 2 || storedFirst[0].ID != firstEvent.ID || storedFirst[1].ID != thirdEvent.ID {
		t.Errorf("first project stored events = %+v, want %d and %d", storedFirst, firstEvent.ID, thirdEvent.ID)
	}
	storedSecond, err := svcSecond.store.eventsAfter(env.db, svcSecond.repoKey(), "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("loading second project events: %v", err)
	}
	if len(storedSecond) != 1 || storedSecond[0].ID != secondEvent.ID {
		t.Errorf("second project stored events = %+v, want %d", storedSecond, secondEvent.ID)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), watchTestHangTimeout)
	defer stopCancel()
	if err := svcSecond.Stop(stopCtx); err != nil {
		t.Fatalf("stopping second service: %v", err)
	}
	if frames := readWatchEnd(t, readerSecond); len(frames) != 0 {
		t.Errorf("second project frames after stop = %d, want 0", len(frames))
	}
	srv.waitDone(t)
	waitForActorWatchCount(t, actorSecond, 0)

	// The first project's watchers remain active after the second project stops.
	afterStop := commitWatchEvent(t, actorFirst, watchEventDraft("target_paused", "main", now.Add(3*time.Second), "default-3"))
	for name, reader := range map[string]*bufio.Reader{
		"default stream":  readerDefault,
		"explicit stream": readerExplicit,
	} {
		got := decodeWatchEvent(t, readWatchMessageFrame(t, reader))
		if got.ID != afterStop.ID || got.Target != "main" {
			t.Errorf("%s event after other project stop = %+v, want %+v", name, got, afterStop)
		}
	}

	cancelDefault()
	cancelExplicit()
	_ = respDefault.Body.Close()
	_ = respExplicit.Body.Close()
	srv.waitDone(t)
	srv.waitDone(t)
	waitForActorWatchCount(t, actorFirst, 0)
}
