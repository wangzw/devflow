package train

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const (
	trainL2ProjectA     = "example/app"
	trainL2ProjectB     = "example/web"
	trainL2Target       = "main"
	trainL2Timeout      = 30 * time.Second
	trainL2PollInterval = 8760 * time.Hour
)

type trainL2Fixture struct {
	t        *testing.T
	H        *testkit.Harness
	Project  string
	Target   string
	Repo     *testkit.SandboxRepo
	Session  *testkit.FakeSession
	HTTP     *trainL2HTTP
	projects map[string]*trainL2Project
	logBase  int
}

type trainL2Project struct {
	Name    string
	Target  string
	Repo    *testkit.SandboxRepo
	Session *testkit.FakeSession
}

type trainL2TwoProjectFixture struct {
	*trainL2Fixture
	A *trainL2Project
	B *trainL2Project
}

func startTrainL2Harness(t *testing.T, projects []string, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	return startTrainL2HarnessAt(t, projects, nil, opts...)
}

func startTrainL2HarnessAt(t *testing.T, projects []string, clockStart *time.Time, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	base := []testkit.Option{
		testkit.WithTrain(),
		testkit.WithWritableProjects(projects...),
		testkit.WithTimeout(trainL2Timeout),
		testkit.WithTrainConfig(func(c *trainsvc.Config) {
			c.PollInterval = trainL2PollInterval
		}),
	}
	h := testkit.NewHarness(t, append(base, opts...)...)
	if clockStart != nil {
		h.Clock().Reset(*clockStart)
	}
	h.Start()
	return h
}

func startTrainFixture(t *testing.T, opts ...testkit.Option) *trainL2Fixture {
	t.Helper()
	return startTrainFixtureAtClock(t, nil, opts...)
}

func startTrainFixtureAtClock(t *testing.T, clockStart *time.Time, opts ...testkit.Option) *trainL2Fixture {
	t.Helper()
	h := startTrainL2HarnessAt(t, []string{trainL2ProjectA}, clockStart, opts...)
	f := &trainL2Fixture{t: t, H: h, projects: map[string]*trainL2Project{}}
	f.useProject(f.AddProject(trainL2ProjectA, trainL2Target))
	f.logBase = trainL2LogMark(t, h)
	return f
}

func startTwoProjectFixture(t *testing.T, opts ...testkit.Option) *trainL2TwoProjectFixture {
	t.Helper()
	h := startTrainL2Harness(t, []string{trainL2ProjectA, trainL2ProjectB}, opts...)
	f := &trainL2Fixture{t: t, H: h, projects: map[string]*trainL2Project{}}
	a := f.AddProject(trainL2ProjectA, trainL2Target)
	f.useProject(a)
	b := f.AddProject(trainL2ProjectB, trainL2Target)
	f.logBase = trainL2LogMark(t, h)
	return &trainL2TwoProjectFixture{trainL2Fixture: f, A: a, B: b}
}

func (f *trainL2Fixture) useProject(p *trainL2Project) {
	f.Project = p.Name
	f.Target = p.Target
	f.Repo = p.Repo
	f.Session = p.Session
	f.HTTP = newTrainL2HTTP(f.t, f.H, p.Name)
}

func (f *trainL2Fixture) AddProject(name, target string) *trainL2Project {
	f.t.Helper()
	if existing, ok := f.projects[name]; ok {
		return existing
	}
	f.H.EnableWrites(name)
	return f.addProject(name, target)
}

func (f *trainL2Fixture) AddReadOnlyProject(name, target string) *trainL2Project {
	f.t.Helper()
	if existing, ok := f.projects[name]; ok {
		return existing
	}
	return f.addProject(name, target)
}

func (f *trainL2Fixture) addProject(name, target string) *trainL2Project {
	f.t.Helper()
	f.H.Register(name, target)
	repo := f.H.Repo(name)
	session := f.RegisterSession(name, "agent-"+strings.ReplaceAll(name, "/", "-"))
	p := &trainL2Project{Name: name, Target: target, Repo: repo, Session: session}
	f.projects[name] = p
	return p
}

func (f *trainL2Fixture) ProjectState(name string) *trainL2Project {
	f.t.Helper()
	p, ok := f.projects[name]
	if !ok {
		f.t.Fatalf("train l2: project %q is not part of the fixture", name)
		return nil
	}
	return p
}

func (f *trainL2Fixture) RegisterSession(project, name string) *testkit.FakeSession {
	f.t.Helper()
	session := f.H.Session(project, name)
	f.t.Cleanup(session.Exit)
	return session
}

func (f *trainL2Fixture) ConnectSession(key string) *testkit.FakeSession {
	f.t.Helper()
	session := f.H.Connect(key)
	f.t.Cleanup(session.Exit)
	return session
}

func (f *trainL2Fixture) AnonymousSession() *testkit.FakeSession {
	f.t.Helper()
	return f.ConnectSession("")
}

func (f *trainL2Fixture) HTTPFor(project string) *trainL2HTTP {
	f.t.Helper()
	return newTrainL2HTTP(f.t, f.H, project)
}

func trainL2TargetPath(target, suffix string) string {
	return "/api/v1/trains/" + strings.ReplaceAll(target, "/", "~") + suffix
}

func trainL2ProjectPath(path, project string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "project=" + url.QueryEscape(project)
}

type trainL2HTTP struct {
	t              *testing.T
	baseURL        string
	defaultProject string
	client         *http.Client
}

func newTrainL2HTTP(t *testing.T, h *testkit.Harness, project string) *trainL2HTTP {
	t.Helper()
	return &trainL2HTTP{
		t:              t,
		baseURL:        h.URL(),
		defaultProject: project,
		client: &http.Client{
			Timeout: trainL2Timeout,
			Transport: &http.Transport{
				Proxy:             nil,
				DisableKeepAlives: true,
			},
		},
	}
}

type trainL2RequestOptions struct {
	project     string
	projectSet  bool
	omitProject bool
	sessionKey  string
	headers     http.Header
	query       url.Values
	contentType string
	ctx         context.Context
}

type trainL2RequestOption func(*trainL2RequestOptions)

func trainL2WithProject(project string) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		o.project = project
		o.projectSet = true
	}
}

func trainL2WithoutProject() trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		o.omitProject = true
	}
}

func trainL2WithSessionKey(key string) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		o.sessionKey = key
	}
}

func trainL2WithHeader(name, value string) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		if o.headers == nil {
			o.headers = make(http.Header)
		}
		o.headers.Add(name, value)
	}
}

func trainL2WithQuery(name, value string) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		if o.query == nil {
			o.query = make(url.Values)
		}
		o.query.Add(name, value)
	}
}

func trainL2WithQueryValues(values url.Values) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		if o.query == nil {
			o.query = make(url.Values, len(values))
		}
		for name, items := range values {
			for _, item := range items {
				o.query.Add(name, item)
			}
		}
	}
}

func trainL2WithContentType(contentType string) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		o.contentType = contentType
	}
}

func trainL2WithContext(ctx context.Context) trainL2RequestOption {
	return func(o *trainL2RequestOptions) {
		o.ctx = ctx
	}
}

type trainL2Response struct {
	Method string
	URL    string
	Status int
	Header http.Header
	Body   []byte
}

func (c *trainL2HTTP) Do(method, path string, body any, opts ...trainL2RequestOption) (*trainL2Response, error) {
	options := trainL2RequestOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if options.ctx == nil {
		options.ctx = context.Background()
	}
	reader, contentType, err := encodeTrainL2Body(body, options.contentType)
	if err != nil {
		return nil, fmt.Errorf("train l2: encoding %s %s body: %w", method, path, err)
	}
	address, err := c.targetURL(path, options)
	if err != nil {
		return nil, fmt.Errorf("train l2: building %s %s URL: %w", method, path, err)
	}
	request, err := http.NewRequestWithContext(options.ctx, method, address, reader)
	if err != nil {
		return nil, fmt.Errorf("train l2: building %s %s request: %w", method, path, err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if options.sessionKey != "" {
		request.Header.Set("Devflow-Session", options.sessionKey)
	}
	for name, values := range options.headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("train l2: %s %s: %w", method, address, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("train l2: reading %s %s response: %w", method, address, err)
	}
	return &trainL2Response{
		Method: method,
		URL:    address,
		Status: response.StatusCode,
		Header: response.Header.Clone(),
		Body:   raw,
	}, nil
}

func (c *trainL2HTTP) targetURL(path string, options trainL2RequestOptions) (string, error) {
	parsed, err := url.Parse(c.baseURL + path)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	for name, values := range options.query {
		for _, value := range values {
			query.Add(name, value)
		}
	}
	switch {
	case options.projectSet:
		if options.project == "" {
			query.Del("project")
		} else {
			query.Set("project", options.project)
		}
	case options.omitProject:
		query.Del("project")
	case query.Get("project") == "" && c.defaultProject != "":
		query.Set("project", c.defaultProject)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func encodeTrainL2Body(body any, contentType string) (io.Reader, string, error) {
	switch value := body.(type) {
	case nil:
		return nil, contentType, nil
	case []byte:
		return bytes.NewReader(value), contentType, nil
	case json.RawMessage:
		return bytes.NewReader(value), contentType, nil
	case string:
		return strings.NewReader(value), contentType, nil
	case io.Reader:
		return value, contentType, nil
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, contentType, err
		}
		if contentType == "" {
			contentType = "application/json"
		}
		return bytes.NewReader(encoded), contentType, nil
	}
}

func (c *trainL2HTTP) MustDo(t testing.TB, method, path string, body any, opts ...trainL2RequestOption) *trainL2Response {
	t.Helper()
	response, err := c.Do(method, path, body, opts...)
	if err != nil {
		t.Fatalf("%v", err)
		return nil
	}
	return response
}

func (c *trainL2HTTP) Get(path string, opts ...trainL2RequestOption) *trainL2Response {
	c.t.Helper()
	return c.MustDo(c.t, http.MethodGet, path, nil, opts...)
}

func (c *trainL2HTTP) Post(path string, body any, opts ...trainL2RequestOption) *trainL2Response {
	c.t.Helper()
	return c.MustDo(c.t, http.MethodPost, path, body, opts...)
}

func (r *trainL2Response) Text() string {
	return string(r.Body)
}

func (r *trainL2Response) RequireStatus(t testing.TB, want int) *trainL2Response {
	t.Helper()
	if r.Status != want {
		t.Fatalf("train l2: %s %s status = %d, want %d; body %s", r.Method, r.URL, r.Status, want, strings.TrimSpace(r.Text()))
	}
	return r
}

func (r *trainL2Response) RequireOK(t testing.TB) *trainL2Response {
	t.Helper()
	return r.RequireStatus(t, http.StatusOK)
}

func (r *trainL2Response) JSON(t testing.TB) map[string]any {
	t.Helper()
	return trainL2DecodeMap(t, r.Body, r.Method+" "+r.URL)
}

func (r *trainL2Response) Decode(t testing.TB, out any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, out); err != nil {
		t.Fatalf("train l2: decoding %s %s response %s: %v", r.Method, r.URL, strings.TrimSpace(r.Text()), err)
	}
}

func (r *trainL2Response) RequireProblem(t testing.TB, wantStatus int, wantType string) apperr.Document {
	t.Helper()
	if r.Status != wantStatus {
		t.Fatalf("train l2: %s %s status = %d, want %d; body %s", r.Method, r.URL, r.Status, wantStatus, strings.TrimSpace(r.Text()))
	}
	contentType := r.Header.Get("Content-Type")
	if !apperr.IsProblemMediaType(contentType) {
		t.Fatalf("train l2: %s %s Content-Type = %q, want %q", r.Method, r.URL, contentType, apperr.MediaType)
	}
	document, ok := apperr.DecodeDocument(r.Body)
	if !ok {
		t.Fatalf("train l2: %s %s response is not an apperr problem document: %s", r.Method, r.URL, strings.TrimSpace(r.Text()))
	}
	if document.Status != wantStatus {
		t.Fatalf("train l2: %s %s problem status = %d, want %d; body %s", r.Method, r.URL, document.Status, wantStatus, strings.TrimSpace(r.Text()))
	}
	if document.Type != wantType {
		t.Fatalf("train l2: %s %s problem type = %q, want %q; body %s", r.Method, r.URL, document.Type, wantType, strings.TrimSpace(r.Text()))
	}
	return document
}

func (r *trainL2Response) RequireAppError(t testing.TB, wantStatus int, wantCode apperr.Code) apperr.Document {
	t.Helper()
	document := r.RequireProblem(t, wantStatus, apperr.ProblemType(wantCode))
	if count := strings.Count(r.Text(), apperr.ProblemTypePrefix); count != 1 {
		t.Fatalf("train l2: %s %s problem body contains %d %q prefixes, want 1: %s",
			r.Method, r.URL, count, apperr.ProblemTypePrefix, strings.TrimSpace(r.Text()))
	}
	return document
}

func trainL2DecodeMap(t testing.TB, raw []byte, label string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("train l2: decoding %s JSON %s: %v", label, strings.TrimSpace(string(raw)), err)
	}
	return document
}

func trainL2DecodeJSON[T any](t testing.TB, raw []byte, label string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("train l2: decoding %s JSON %s: %v", label, strings.TrimSpace(string(raw)), err)
	}
	return value
}

func trainL2DecodeResult[T any](t testing.TB, result testkit.Result, label string) T {
	t.Helper()
	trainL2ResultOK(t, result, label)
	return trainL2DecodeJSON[T](t, result.Body, label)
}

func trainL2CanonicalJSON(t testing.TB, raw []byte, label string) string {
	t.Helper()
	if len(bytes.TrimSpace(raw)) == 0 {
		return "null"
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("train l2: decoding %s JSON %s: %v", label, strings.TrimSpace(string(raw)), err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("train l2: re-encoding %s: %v", label, err)
	}
	return string(encoded)
}

func trainL2FieldString(t testing.TB, document map[string]any, key string) string {
	t.Helper()
	value, ok := document[key]
	if !ok {
		t.Fatalf("train l2: response field %q is missing in %#v", key, document)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("train l2: response field %q = %#v, want string", key, value)
	}
	return text
}

func trainL2FieldInt(t testing.TB, document map[string]any, key string) int64 {
	t.Helper()
	value, ok := document[key]
	if !ok {
		t.Fatalf("train l2: response field %q is missing in %#v", key, document)
	}
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			t.Fatalf("train l2: response field %q = %v, want integer", key, typed)
		}
		return parsed
	case float64:
		return int64(typed)
	case int64:
		return typed
	case int:
		return int64(typed)
	default:
		t.Fatalf("train l2: response field %q = %#v, want integer", key, value)
		return 0
	}
}

func trainL2ResultOK(t testing.TB, result testkit.Result, label string) testkit.Result {
	t.Helper()
	if result.Err != nil {
		t.Fatalf("train l2: %s failed: %v", label, result.Err)
	}
	if result.Status != http.StatusOK {
		t.Fatalf("train l2: %s status = %d, code %q, want 200; body %s",
			label, result.Status, result.Code, strings.TrimSpace(string(result.Body)))
	}
	return result
}

func trainL2ResultAppError(t testing.TB, result testkit.Result, label string, wantStatus int, wantCode apperr.Code) apperr.Document {
	t.Helper()
	if result.Err != nil {
		t.Fatalf("train l2: %s failed: %v", label, result.Err)
	}
	if result.Status != wantStatus || result.Code != string(wantCode) {
		t.Fatalf("train l2: %s status = %d, code %q, want status %d, code %q; body %s",
			label, result.Status, result.Code, wantStatus, wantCode, strings.TrimSpace(string(result.Body)))
	}
	document, ok := apperr.DecodeDocument(result.Body)
	if !ok {
		t.Fatalf("train l2: %s result is not an apperr problem document: %s", label, strings.TrimSpace(string(result.Body)))
	}
	if document.Status != wantStatus || document.Type != apperr.ProblemType(wantCode) {
		t.Fatalf("train l2: %s problem status=%d type=%q, want %d %q; body %s",
			label, document.Status, document.Type, wantStatus, apperr.ProblemType(wantCode), strings.TrimSpace(string(result.Body)))
	}
	if count := strings.Count(string(result.Body), apperr.ProblemTypePrefix); count != 1 {
		t.Fatalf("train l2: %s problem body contains %d %q prefixes, want 1: %s",
			label, count, apperr.ProblemTypePrefix, strings.TrimSpace(string(result.Body)))
	}
	return document
}

func trainL2ResultToolError(t testing.TB, result testkit.Result, label string, wants ...string) string {
	t.Helper()
	if result.Err == nil {
		t.Fatalf("train l2: %s returned no error; status %d, code %q, body %s",
			label, result.Status, result.Code, strings.TrimSpace(string(result.Body)))
	}
	text := result.Err.Error()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("train l2: %s error %q does not contain %q", label, text, want)
		}
	}
	return text
}

func (f *trainL2Fixture) CreateBranch(project, target, branch string, files map[string]string) (head, base string) {
	f.t.Helper()
	p := f.ProjectState(project)
	f.H.WaitTrainIdle()
	p.Repo.FetchRemote(target)
	base, ok := p.Repo.RemoteHead(target)
	if !ok || base == "" {
		f.t.Fatalf("train l2: project %q target %q has no remote head", project, target)
		return "", ""
	}
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		f.t.Fatalf("train l2: creating branch %q in project %q: %v", branch, project, err)
		return "", ""
	}
	head = p.Repo.Commit(clone, files)
	p.Repo.Push(clone, branch)
	if got, ok := p.Repo.RemoteHead(branch); !ok || got != head {
		f.t.Fatalf("train l2: project %q remote branch %q = %q, %v, want pushed head %s", project, branch, got, ok, head)
		return "", ""
	}
	return head, base
}

func (f *trainL2Fixture) CreateSegmentBranch(project, target, branch string, files map[string]string) (head, base string) {
	f.t.Helper()
	prefix := "train/" + target + "/"
	if strings.TrimSpace(branch) == "" || branch == target || !strings.HasPrefix(branch, prefix) {
		f.t.Fatalf("train l2: segment branch %q must start with %q and differ from target", branch, prefix)
		return "", ""
	}
	return f.CreateBranch(project, target, branch, files)
}

func (f *trainL2Fixture) SyncTarget(project, target string) {
	f.t.Helper()
	response := f.HTTPFor(project).Post(trainL2TargetPath(target, "/sync"), nil)
	response.RequireOK(f.t)
	document := response.JSON(f.t)
	if _, ok := document["cursor"]; !ok {
		f.t.Fatalf("train l2: train.sync response lacks cursor: %s", response.Text())
	}
	f.H.WaitTrainIdle()
}

func (f *trainL2Fixture) Sync() {
	f.t.Helper()
	f.SyncTarget(f.Project, f.Target)
}

func (f *trainL2Fixture) Status(project, target string) trainsvc.StatusResponse {
	f.t.Helper()
	response := f.HTTPFor(project).Get(trainL2TargetPath(target, "/status"))
	response.RequireOK(f.t)
	return trainL2DecodeJSON[trainsvc.StatusResponse](f.t, response.Body, "train.status")
}

func (f *trainL2Fixture) Events(project, target string, query url.Values) trainsvc.EventsResponse {
	f.t.Helper()
	options := make([]trainL2RequestOption, 0, len(query))
	for name, values := range query {
		for _, value := range values {
			options = append(options, trainL2WithQuery(name, value))
		}
	}
	response := f.HTTPFor(project).Get(trainL2TargetPath(target, "/events"), options...)
	response.RequireOK(f.t)
	return trainL2DecodeJSON[trainsvc.EventsResponse](f.t, response.Body, "train.events")
}

func (f *trainL2Fixture) Submit(project string, body any) *trainL2Response {
	f.t.Helper()
	return f.HTTPFor(project).Post("/api/v1/trains/submit", body)
}

func (f *trainL2Fixture) PrepareTarget(project, target string) string {
	f.t.Helper()
	p := f.ProjectState(project)
	head, ok := p.Repo.RemoteHead(target)
	if !ok || head == "" {
		f.t.Fatalf("train l2: project %q target %q has no remote head", project, target)
		return ""
	}
	github := f.H.GitHub()
	github.SetProtection(project, target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	github.SetChecks(project, head, fakegithub.CheckRun{
		ID:           900001,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 900002,
		HeadSHA:      head,
	})
	f.SyncTarget(project, target)
	return head
}

type trainL2SSEFrame struct {
	Event string
	ID    string
	Data  string
}

type trainL2WatchRead struct {
	frame trainL2SSEFrame
	err   error
}

type trainL2WatchStream struct {
	resp      *http.Response
	cancel    context.CancelFunc
	transport *http.Transport
	header    http.Header
	reads     chan trainL2WatchRead
	done      chan struct{}
	loopDone  chan struct{}
	closeOnce sync.Once
}

func (c *trainL2HTTP) Watch(target string, opts ...trainL2RequestOption) *trainL2WatchStream {
	c.t.Helper()
	options := trainL2RequestOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	parent := options.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	address, err := c.targetURL(trainL2TargetPath(target, "/watch"), options)
	if err != nil {
		cancel()
		c.t.Fatalf("train l2: building train.watch URL: %v", err)
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		cancel()
		c.t.Fatalf("train l2: building train.watch request: %v", err)
		return nil
	}
	if options.sessionKey != "" {
		request.Header.Set("Devflow-Session", options.sessionKey)
	}
	for name, values := range options.headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	transport := &http.Transport{Proxy: nil, DisableCompression: true}
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		cancel()
		transport.CloseIdleConnections()
		c.t.Fatalf("train l2: opening train.watch %s: %v", address, err)
		return nil
	}
	fail := func(format string, args ...any) *trainL2WatchStream {
		cancel()
		raw, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		transport.CloseIdleConnections()
		c.t.Fatalf(format+" (status %d, body %s)", append(args, response.StatusCode, strings.TrimSpace(string(raw)))...)
		return nil
	}
	if response.StatusCode != http.StatusOK {
		return fail("train l2: opening train.watch %s", address)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		return fail("train l2: train.watch %s Content-Type = %q, want text/event-stream", address, contentType)
	}
	if cacheControl := response.Header.Get("Cache-Control"); cacheControl != "no-store" {
		return fail("train l2: train.watch %s Cache-Control = %q, want no-store", address, cacheControl)
	}
	stream := &trainL2WatchStream{
		resp:      response,
		cancel:    cancel,
		transport: transport,
		header:    response.Header.Clone(),
		reads:     make(chan trainL2WatchRead, 16),
		done:      make(chan struct{}),
		loopDone:  make(chan struct{}),
	}
	go stream.readLoop()
	return stream
}

func (f *trainL2Fixture) OpenWatch(project, target string, opts ...trainL2RequestOption) *trainL2WatchStream {
	f.t.Helper()
	return f.HTTPFor(project).Watch(target, opts...)
}

func (s *trainL2WatchStream) readLoop() {
	defer close(s.loopDone)
	reader := bufio.NewReader(s.resp.Body)
	for {
		frame, err := trainL2ReadSSE(reader)
		select {
		case s.reads <- trainL2WatchRead{frame: frame, err: err}:
		case <-s.done:
			return
		}
		if err != nil {
			return
		}
	}
}

func trainL2ReadSSE(reader *bufio.Reader) (trainL2SSEFrame, error) {
	var frame trainL2SSEFrame
	var data []string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && (frame.Event != "" || frame.ID != "" || len(data) > 0) {
				frame.Data = strings.Join(data, "\n")
				return frame, nil
			}
			return trainL2SSEFrame{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.Event != "" || frame.ID != "" || len(data) > 0 {
				frame.Data = strings.Join(data, "\n")
				return frame, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field, value = line, ""
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			frame.Event = value
		case "id":
			frame.ID = value
		case "data":
			data = append(data, value)
		}
	}
}

func (s *trainL2WatchStream) Header() http.Header {
	return s.header.Clone()
}

func (s *trainL2WatchStream) read(t testing.TB) trainL2WatchRead {
	t.Helper()
	select {
	case result := <-s.reads:
		return result
	case <-time.After(trainL2Timeout):
		t.Fatalf("train l2: timed out waiting for a train.watch frame")
		return trainL2WatchRead{}
	}
}

func (s *trainL2WatchStream) Next(t testing.TB) trainL2SSEFrame {
	t.Helper()
	result := s.read(t)
	if result.err != nil {
		t.Fatalf("train l2: reading train.watch stream: %v", result.err)
	}
	return result.frame
}

func (s *trainL2WatchStream) ExpectEnd(t testing.TB) {
	t.Helper()
	result := s.read(t)
	if result.err == nil {
		t.Fatalf("train l2: train.watch stream carried an unexpected frame: %+v", result.frame)
	}
	if !errors.Is(result.err, io.EOF) {
		t.Fatalf("train l2: train.watch stream ended with %v, want io.EOF", result.err)
	}
}

func (s *trainL2WatchStream) Close() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.cancel()
		_ = s.resp.Body.Close()
		s.transport.CloseIdleConnections()
	})
	select {
	case <-s.loopDone:
	case <-time.After(time.Second):
	}
}

type trainL2LogRecord struct {
	Level  string
	Msg    string
	Module string
	Fields map[string]any
	Line   string
}

func (r trainL2LogRecord) StringField(name string) string {
	value, _ := r.Fields[name].(string)
	return value
}

func (r trainL2LogRecord) IntField(name string) (int64, bool) {
	switch value := r.Fields[name].(type) {
	case json.Number:
		parsed, err := value.Int64()
		return parsed, err == nil
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case int:
		return int64(value), true
	default:
		return 0, false
	}
}

func (r trainL2LogRecord) BoolField(name string) bool {
	value, _ := r.Fields[name].(bool)
	return value
}

func trainL2ServiceLogPath(h *testkit.Harness) string {
	return filepath.Join(h.DataDir(), "logs", "devflow.log")
}

func trainL2ReadLogLines(t testing.TB, h *testkit.Harness) []string {
	t.Helper()
	path := trainL2ServiceLogPath(h)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("train l2: reading service log %s: %v", path, err)
	}
	text := string(data)
	raw := strings.Split(text, "\n")
	lines := make([]string, 0, len(raw))
	for index, line := range raw {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if index == len(raw)-1 && !strings.HasSuffix(text, "\n") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines
}

func trainL2ParseLogRecord(t testing.TB, line string) trainL2LogRecord {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		t.Fatalf("train l2: decoding service log line %q: %v", line, err)
	}
	record := trainL2LogRecord{Fields: fields, Line: line}
	if level, ok := fields["level"].(string); ok {
		record.Level = strings.ToUpper(level)
	} else if raw, ok := fields["level"]; ok {
		record.Level = strings.ToUpper(fmt.Sprint(raw))
	}
	record.Msg, _ = fields["msg"].(string)
	record.Module, _ = fields["module"].(string)
	return record
}

func trainL2ReadLogRecords(t testing.TB, h *testkit.Harness) []trainL2LogRecord {
	t.Helper()
	lines := trainL2ReadLogLines(t, h)
	records := make([]trainL2LogRecord, 0, len(lines))
	for _, line := range lines {
		records = append(records, trainL2ParseLogRecord(t, line))
	}
	return records
}

func trainL2LogMark(t testing.TB, h *testkit.Harness) int {
	t.Helper()
	return len(trainL2ReadLogLines(t, h))
}

func (f *trainL2Fixture) MarkLogs() int {
	f.t.Helper()
	return trainL2LogMark(f.t, f.H)
}

func (f *trainL2Fixture) LogRecords() []trainL2LogRecord {
	f.t.Helper()
	return trainL2ReadLogRecords(f.t, f.H)
}

func (f *trainL2Fixture) LogRecordsSince(mark int) []trainL2LogRecord {
	f.t.Helper()
	lines := trainL2ReadLogLines(f.t, f.H)
	if mark < 0 || mark > len(lines) {
		f.t.Fatalf("train l2: log mark %d is outside the %d service log lines", mark, len(lines))
	}
	records := make([]trainL2LogRecord, 0, len(lines)-mark)
	for _, line := range lines[mark:] {
		records = append(records, trainL2ParseLogRecord(f.t, line))
	}
	return records
}

func (f *trainL2Fixture) WaitForLog(mark int, what string, pred func(trainL2LogRecord) bool) trainL2LogRecord {
	f.t.Helper()
	var found trainL2LogRecord
	f.H.WaitFor(what, func() bool {
		for _, record := range f.LogRecordsSince(mark) {
			if pred(record) {
				found = record
				return true
			}
		}
		return false
	})
	return found
}

// trainL2IsEnvironmentalSlowStatementWarn reports whether a parsed service log
// record is speed's db.sqlite slow-statement timing diagnostic. Only this exact
// triple is load-dependent environmental noise; production log levels and all
// other WARN/ERROR assertions remain unchanged.
func trainL2IsEnvironmentalSlowStatementWarn(level, module, msg string) bool {
	return strings.EqualFold(level, "WARN") && module == "db.sqlite" && msg == "slow statement"
}

func (f *trainL2Fixture) RequireNoWarnOrErrorLogs(mark int) {
	f.t.Helper()
	var bad []string
	for _, record := range f.LogRecordsSince(mark) {
		switch record.Level {
		case "WARN", "WARNING", "ERROR":
			if trainL2IsEnvironmentalSlowStatementWarn(record.Level, record.Module, record.Msg) {
				continue
			}
			bad = append(bad, record.Line)
		}
	}
	if len(bad) > 0 {
		f.t.Fatalf("train l2: service wrote %d WARN or ERROR log records:\n%s", len(bad), strings.Join(bad, "\n"))
	}
}

func trainL2LogIntField(t testing.TB, record trainL2LogRecord, name string) int64 {
	t.Helper()
	value, ok := record.IntField(name)
	if !ok {
		t.Fatalf("train l2: log field %q = %#v, want integer; line %s", name, record.Fields[name], record.Line)
	}
	return value
}

func TestHelperFixtureSetupAndProjectResolution(t *testing.T) {
	f := startTwoProjectFixture(t)
	if !f.H.Config().TrainEnabled {
		t.Fatal("train l2: fixture did not enable the train module")
	}
	if f.Project != trainL2ProjectA || f.Target != trainL2Target {
		t.Fatalf("train l2: primary project = %q target = %q, want %q %q", f.Project, f.Target, trainL2ProjectA, trainL2Target)
	}
	if f.A == nil || f.B == nil || f.B.Name != trainL2ProjectB {
		t.Fatalf("train l2: two-project fixture = A:%+v B:%+v", f.A, f.B)
	}

	tools, err := f.Session.Tools()
	if err != nil {
		t.Fatalf("train l2: listing MCP tools: %v", err)
	}
	byName := make(map[string]testkit.Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{
		"train.accept", "train.cancel", "train.config", "train.events",
		"train.pause", "train.report", "train.resume", "train.retry",
		"train.status", "train.submit", "train.sync",
	} {
		if _, ok := byName[name]; !ok {
			t.Errorf("train l2: tools/list lacks %q", name)
		}
	}
	for _, absent := range []string{"train.watch", "train.event"} {
		if _, ok := byName[absent]; ok {
			t.Errorf("train l2: tools/list exposes non-tool %q", absent)
		}
	}
	for name := range byName {
		if strings.HasPrefix(name, "mcp__") {
			t.Errorf("train l2: tools/list exposes prefixed tool name %q", name)
		}
	}

	configResponse := f.HTTP.Get("/api/v1/trains/config")
	configResponse.RequireOK(t)
	config := configResponse.JSON(t)
	if config["default_target"] != trainL2Target {
		t.Errorf("train l2: config default_target = %v, want %q", config["default_target"], trainL2Target)
	}

	sessionResponse := f.HTTP.MustDo(t, http.MethodGet, "/api/v1/trains/config", nil,
		trainL2WithoutProject(), trainL2WithSessionKey(f.Session.Key()))
	sessionResponse.RequireOK(t)

	overrideResponse := f.HTTP.MustDo(t, http.MethodGet, "/api/v1/trains/config", nil,
		trainL2WithProject(trainL2ProjectB), trainL2WithSessionKey(f.Session.Key()))
	overrideResponse.RequireOK(t)
	explicitResponse := f.HTTPFor(trainL2ProjectB).Get("/api/v1/trains/config")
	explicitResponse.RequireOK(t)
	if got, want := trainL2CanonicalJSON(t, overrideResponse.Body, "override config"),
		trainL2CanonicalJSON(t, explicitResponse.Body, "explicit config"); got != want {
		t.Errorf("train l2: explicit project override config = %s, want explicit project config %s", got, want)
	}

	pauseBody := map[string]any{"reason": "helper scope", "requested_by": "ops"}
	pausePath := trainL2TargetPath(trainL2Target, "/pause")
	projectless := f.RegisterSession("", "projectless-helper")
	projectlessResponse := f.HTTP.MustDo(t, http.MethodPost, pausePath, pauseBody,
		trainL2WithoutProject(), trainL2WithSessionKey(projectless.Key()))
	projectlessResponse.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)

	missingResponse := f.HTTP.MustDo(t, http.MethodPost, pausePath, pauseBody, trainL2WithoutProject())
	missingResponse.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)

	anonymous := f.AnonymousSession()
	explicit := anonymous.CallRaw("train.config", map[string]any{"project": trainL2ProjectB})
	trainL2ResultOK(t, explicit, "train.config anonymous explicit project")
	noProject := anonymous.CallRaw("train.pause", map[string]any{"target": trainL2Target, "body": pauseBody})
	trainL2ResultAppError(t, noProject, "train.pause anonymous", http.StatusBadRequest, apperr.InvalidArgument)
}

func TestHelperHTTPClientProjectScopeAndIsolation(t *testing.T) {
	f := startTwoProjectFixture(t)

	rawPause := `{"reason":"default-project","requested_by":"ops"}`
	pauseResponse := f.HTTP.MustDo(t, http.MethodPost, trainL2TargetPath(trainL2Target, "/pause"), rawPause,
		trainL2WithContentType("application/json"))
	pauseResponse.RequireOK(t)
	statusA := f.Status(f.A.Name, f.A.Target)
	if !statusA.Paused.Paused || statusA.Paused.Reason != "default-project" {
		t.Errorf("train l2: project A paused = %v reason %q, want true default-project", statusA.Paused.Paused, statusA.Paused.Reason)
	}
	statusB := f.Status(f.B.Name, f.B.Target)
	if statusB.Paused.Paused {
		t.Errorf("train l2: project B paused = %v, want false", statusB.Paused.Paused)
	}

	resumeResponse := f.HTTP.MustDo(t, http.MethodPost, trainL2TargetPath(trainL2Target, "/resume"),
		map[string]any{"requested_by": "ops"}, trainL2WithoutProject(), trainL2WithSessionKey(f.Session.Key()))
	resumeResponse.RequireOK(t)
	statusA = f.Status(f.A.Name, f.A.Target)
	if statusA.Paused.Paused {
		t.Errorf("train l2: project A paused after session resume = %v, want false", statusA.Paused.Paused)
	}

	pauseB := f.HTTP.MustDo(t, http.MethodPost, trainL2TargetPath(trainL2Target, "/pause"),
		map[string]any{"reason": "beta-hold", "requested_by": "ops"}, trainL2WithProject(f.B.Name))
	pauseB.RequireOK(t)
	statusB = f.Status(f.B.Name, f.B.Target)
	if !statusB.Paused.Paused || statusB.Paused.Reason != "beta-hold" {
		t.Errorf("train l2: project B paused = %v reason %q, want true beta-hold", statusB.Paused.Paused, statusB.Paused.Reason)
	}
	statusA = f.Status(f.A.Name, f.A.Target)
	if statusA.Paused.Paused {
		t.Errorf("train l2: project A paused after project B pause = %v, want false", statusA.Paused.Paused)
	}
	if response := f.HTTPFor(f.B.Name).Get("/api/v1/trains/config"); response.Status != http.StatusOK {
		t.Errorf("train l2: HTTPFor B config status = %d, want 200; body %s", response.Status, response.Text())
	}
	if response := f.HTTP.Get(trainL2ProjectPath("/api/v1/trains/config", f.B.Name)); response.Status != http.StatusOK {
		t.Errorf("train l2: project path config status = %d, want 200; body %s", response.Status, response.Text())
	}

	eventsCtx, cancelEvents := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelEvents()
	eventsResponse := f.HTTP.MustDo(t, http.MethodGet, trainL2TargetPath(trainL2Target, "/events"), nil,
		trainL2WithQueryValues(url.Values{"since": {"0"}, "limit": {"1000"}}),
		trainL2WithHeader("Accept", "application/json"),
		trainL2WithContext(eventsCtx))
	eventsResponse.RequireOK(t)
	eventsDocument := eventsResponse.JSON(t)
	if _, ok := eventsDocument["events"].([]any); !ok {
		t.Errorf("train l2: events response = %s, want events array", eventsResponse.Text())
	}
}

func TestHelperFakeSessionEventsAndWatch(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	listed, err := f.Session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("train l2: ListEvents: %v", err)
	}
	foundEvent := false
	for _, eventType := range listed.Events {
		if eventType.Name == "train.event" {
			foundEvent = true
			break
		}
	}
	if !foundEvent {
		t.Fatalf("train l2: events/list = %+v, want train.event", listed.Events)
	}

	stream, err := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": f.Project, "target": f.Target},
	})
	if err != nil {
		t.Fatalf("train l2: OpenEventStream: %v", err)
	}
	active, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("train l2: event stream Next active: %v", err)
	}
	if active.Kind != testkit.EventFrameActive || active.Active == nil || active.Active.Cursor != "0" {
		t.Fatalf("train l2: first event stream frame = %+v, want active cursor 0", active)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("train l2: closing event stream: %v", err)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, testkit.ErrEventStreamClosed) {
		t.Fatalf("train l2: Next after Close = %v, want ErrEventStreamClosed", err)
	}

	watch := f.OpenWatch(f.Project, f.Target)
	t.Cleanup(watch.Close)
	ready := watch.Next(t)
	if ready.Event != "message" {
		t.Fatalf("train l2: watch ready event = %q, want message", ready.Event)
	}
	readyDocument := trainL2DecodeMap(t, []byte(ready.Data), "watch ready")
	if readyDocument["type"] != "ready" || readyDocument["target"] != f.Target {
		t.Errorf("train l2: watch ready = %v, want type ready target %q", readyDocument, f.Target)
	}

	pauseResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/pause"),
		map[string]any{"reason": "watch-hold", "requested_by": "ops"})
	pauseResponse.RequireOK(t)
	pausedFrame := watch.Next(t)
	pausedDocument := trainL2DecodeMap(t, []byte(pausedFrame.Data), "watch pause event")
	if pausedDocument["type"] != "target_paused" || pausedDocument["target"] != f.Target || pausedDocument["reason"] != "watch-hold" {
		t.Errorf("train l2: watch pause event = %v, want target_paused on %q with reason watch-hold", pausedDocument, f.Target)
	}
	watch.Close()
}

func TestHelperLoggingCapture(t *testing.T) {
	f := startTrainFixture(t)
	mark := f.MarkLogs()
	result := f.Session.Call("train.config", nil)
	trainL2ResultOK(t, result, "train.config")

	record := f.WaitForLog(mark, "tool call log", func(record trainL2LogRecord) bool {
		return record.Msg == "tool call" && record.StringField("tool") != ""
	})
	if record.Level != "INFO" {
		t.Errorf("train l2: tool call log level = %q, want INFO", record.Level)
	}
	if tool := record.StringField("tool"); tool == "" {
		t.Errorf("train l2: tool call log tool is empty: %s", record.Line)
	}
	if status := trainL2LogIntField(t, record, "status"); status != http.StatusOK {
		t.Errorf("train l2: tool call log status = %d, want 200", status)
	}
	if code := record.StringField("code"); code != "" {
		t.Errorf("train l2: tool call log code = %q, want empty", code)
	}
	if name := record.StringField("session"); name == "" {
		t.Errorf("train l2: tool call log session is empty: %s", record.Line)
	}
	if records := f.LogRecordsSince(mark); len(records) == 0 {
		t.Errorf("train l2: no log records after mark %d", mark)
	}
	f.RequireNoWarnOrErrorLogs(mark)
}

func TestHelperSlowStatementWarnClassification(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		ignored bool
	}{
		{
			name:    "exact slow statement warn",
			line:    `{"time":"2026-12-22T04:56:17.255599066Z","level":"WARN","msg":"slow statement","module":"db.sqlite","threshold":200000000,"elapsed":390253627,"rows":1,"statement":"SELECT * FROM train_targets WHERE repo = ? ORDER BY repo ASC, target ASC","caller":".../internal/train/store.go:191"}`,
			ignored: true,
		},
		{
			name:    "slow statement error",
			line:    `{"level":"ERROR","msg":"slow statement","module":"db.sqlite"}`,
			ignored: false,
		},
		{
			name:    "another db sqlite warn",
			line:    `{"level":"WARN","msg":"gorm warning","module":"db.sqlite"}`,
			ignored: false,
		},
		{
			name:    "slow statement warn from another module",
			line:    `{"level":"WARN","msg":"slow statement","module":"train"}`,
			ignored: false,
		},
		{
			name:    "statement failed error",
			line:    `{"level":"ERROR","msg":"statement failed","module":"db.sqlite"}`,
			ignored: false,
		},
		{
			name:    "other error",
			line:    `{"level":"ERROR","msg":"boom","module":"train"}`,
			ignored: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := trainL2ParseLogRecord(t, tc.line)
			got := trainL2IsEnvironmentalSlowStatementWarn(record.Level, record.Module, record.Msg)
			if got != tc.ignored {
				t.Fatalf("trainL2IsEnvironmentalSlowStatementWarn(%q, %q, %q) = %v, want %v",
					record.Level, record.Module, record.Msg, got, tc.ignored)
			}
			isWarnOrError := record.Level == "WARN" || record.Level == "WARNING" || record.Level == "ERROR"
			if !tc.ignored && !isWarnOrError {
				t.Fatalf("case %q is not a WARN or ERROR record: %s", tc.name, record.Line)
			}
		})
	}
}

func TestHelperIntegrationFlowsMapping(t *testing.T) {
	f := startTrainFixture(t, testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = trainL2PollInterval
		c.AllowedTargets = []string{trainL2Target, "integ/*"}
	}))
	base := f.PrepareTarget(f.Project, f.Target)

	configResponse := f.HTTP.Get("/api/v1/trains/config")
	configResponse.RequireOK(t)
	configDocument := configResponse.JSON(t)
	if got := trainL2FieldString(t, configDocument, "default_target"); got != trainL2Target {
		t.Errorf("train l2: config default_target = %q, want %q", got, trainL2Target)
	}
	if capacity := trainL2FieldInt(t, configDocument, "train_capacity"); capacity <= 0 {
		t.Errorf("train l2: config train_capacity = %d, want positive", capacity)
	}

	status := f.Status(f.Project, f.Target)
	if status.Target != f.Target || status.TargetHead != base || status.NextBase != base {
		t.Fatalf("train l2: initial status = target=%q target_head=%q next_base=%q, want %q %q %q",
			status.Target, status.TargetHead, status.NextBase, f.Target, base, base)
	}
	if len(status.Segments) != 0 || status.Paused.Paused {
		t.Errorf("train l2: initial status segments=%+v paused=%v, want empty and running", status.Segments, status.Paused.Paused)
	}

	const branch = "train/main/helper-flow"
	head, segmentBase := f.CreateSegmentBranch(f.Project, f.Target, branch, map[string]string{"helper.txt": "helper\n"})
	if segmentBase != base {
		t.Errorf("train l2: segment base = %q, want %q", segmentBase, base)
	}
	submitRequest := map[string]any{
		"target":       f.Target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          "helper-flow",
		"requested_by": "tester",
	}
	submitResponse := f.Submit(f.Project, submitRequest)
	submitResponse.RequireOK(t)
	submit := trainL2DecodeJSON[trainsvc.SubmitResponse](t, submitResponse.Body, "train.submit")
	if submit.SegmentID <= 0 || submit.State != "accepted" || submit.Position != 1 {
		t.Fatalf("train l2: submit = %+v, want accepted first segment", submit)
	}
	if want := f.H.Clock().Now(); !submit.AcceptedAt.Equal(want) {
		t.Errorf("train l2: accepted_at = %v, want clock time %v", submit.AcceptedAt, want)
	}

	f.H.WaitTrainIdle()
	f.H.Clock().Advance(time.Minute)
	replayResponse := f.Submit(f.Project, submitRequest)
	replayResponse.RequireOK(t)
	replay := trainL2DecodeJSON[trainsvc.SubmitResponse](t, replayResponse.Body, "train.submit replay")
	if replay.SegmentID != submit.SegmentID || !replay.AcceptedAt.Equal(submit.AcceptedAt) {
		t.Errorf("train l2: idempotent submit = %+v, want segment %d accepted_at %v", replay, submit.SegmentID, submit.AcceptedAt)
	}

	events := f.Events(f.Project, f.Target, url.Values{"since": {"0"}, "limit": {"1000"}})
	if len(events.Events) == 0 || events.Events[0].Type != "segment_accepted" || events.Events[0].SegmentID != submit.SegmentID {
		t.Fatalf("train l2: events after submit = %+v, want segment_accepted for %d", events.Events, submit.SegmentID)
	}

	f.SyncTarget(f.Project, f.Target)
	status = f.Status(f.Project, f.Target)
	if len(status.Segments) != 1 || status.Segments[0].SegmentID != submit.SegmentID {
		t.Fatalf("train l2: status after sync = %+v, want open segment %d", status.Segments, submit.SegmentID)
	}

	watch := f.OpenWatch(f.Project, f.Target)
	t.Cleanup(watch.Close)
	ready := watch.Next(t)
	readyDocument := trainL2DecodeMap(t, []byte(ready.Data), "watch ready")
	if readyDocument["type"] != "ready" || readyDocument["target"] != f.Target {
		t.Errorf("train l2: watch ready = %v, want ready %q", readyDocument, f.Target)
	}

	f.H.Clock().Advance(time.Minute)
	pauseResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/pause"),
		map[string]any{"reason": "maintenance", "requested_by": "ops"})
	pauseResponse.RequireOK(t)
	if document := pauseResponse.JSON(t); document["state"] != "paused" || document["reason"] != "maintenance" {
		t.Errorf("train l2: pause response = %v, want paused maintenance", document)
	}
	pausedEvent := trainL2DecodeMap(t, []byte(watch.Next(t).Data), "watch pause event")
	if pausedEvent["type"] != "target_paused" || pausedEvent["target"] != f.Target || pausedEvent["reason"] != "maintenance" {
		t.Errorf("train l2: watch pause event = %v, want target_paused maintenance", pausedEvent)
	}

	f.H.Clock().Advance(time.Minute)
	resumeResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/resume"),
		map[string]any{"requested_by": "ops"})
	resumeResponse.RequireOK(t)
	resumedEvent := trainL2DecodeMap(t, []byte(watch.Next(t).Data), "watch resume event")
	if resumedEvent["type"] != "target_resumed" || resumedEvent["target"] != f.Target {
		t.Errorf("train l2: watch resume event = %v, want target_resumed", resumedEvent)
	}
	watch.Close()

	cancelResponse := f.HTTPFor(f.Project).Post(fmt.Sprintf("/api/v1/trains/segments/%d/cancel", submit.SegmentID),
		map[string]any{"reason": "stop", "requested_by": "ops"})
	cancelResponse.RequireOK(t)
	cancelDocument := cancelResponse.JSON(t)
	voided, ok := cancelDocument["voided_segments"].([]any)
	if !ok || len(voided) != 1 || len(voided) == 1 && voided[0] != json.Number(strconv.FormatInt(submit.SegmentID, 10)) {
		t.Errorf("train l2: cancel voided_segments = %v, want [%d]", cancelDocument["voided_segments"], submit.SegmentID)
	}
	if cancelDocument["next_base"] != base {
		t.Errorf("train l2: cancel next_base = %v, want %q", cancelDocument["next_base"], base)
	}

	conflictResponse := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/resume"),
		map[string]any{"requested_by": "ops"})
	conflictResponse.RequireAppError(t, http.StatusConflict, apperr.InvalidState)

	integHead, _ := f.CreateBranch(f.Project, f.Target, "integ/release-1", map[string]string{"integ.txt": "integ\n"})
	integResponse := f.HTTPFor(f.Project).Get(trainL2TargetPath("integ/release-1", "/status"))
	integResponse.RequireOK(t)
	if !strings.Contains(integResponse.URL, "integ~release-1") {
		t.Errorf("train l2: tilde status URL = %q, want integ~release-1", integResponse.URL)
	}
	integDocument := integResponse.JSON(t)
	if integDocument["target"] != "integ/release-1" || integDocument["target_head"] != integHead {
		t.Errorf("train l2: tilde status = target %v target_head %v, want integ/release-1 %q",
			integDocument["target"], integDocument["target_head"], integHead)
	}
}

func TestHelperMCPDispatchMapping(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	mcpResult := f.Session.Call("train.config", nil)
	trainL2ResultOK(t, mcpResult, "MCP train.config")
	httpResponse := f.HTTP.Get("/api/v1/trains/config")
	httpResponse.RequireOK(t)
	if got, want := trainL2CanonicalJSON(t, mcpResult.Body, "MCP config"),
		trainL2CanonicalJSON(t, httpResponse.Body, "HTTP config"); got != want {
		t.Errorf("train l2: MCP train.config = %s, want HTTP config %s", got, want)
	}
	mcpStatus := trainL2DecodeResult[trainsvc.StatusResponse](t,
		f.Session.Call("train.status", map[string]any{"target": f.Target}), "MCP train.status")
	if mcpStatus.Target != f.Target {
		t.Errorf("train l2: MCP train.status target = %q, want %q", mcpStatus.Target, f.Target)
	}

	missing := f.Session.CallRaw("train.status", map[string]any{})
	trainL2ResultToolError(t, missing, "train.status missing target", `the required path argument "target" is missing`)
	if missing.Status != 0 || len(missing.Body) != 0 {
		t.Errorf("train l2: pre-replay refusal = status %d body %s, want no replayed response", missing.Status, missing.Body)
	}

	unknown := f.Session.CallRaw("train.unknown", map[string]any{})
	trainL2ResultToolError(t, unknown, "unknown tool", "unknown tool", "train.unknown")

	conflict := f.Session.CallRaw("train.resume", map[string]any{
		"target": f.Target,
		"body":   map[string]any{"requested_by": "ops"},
	})
	trainL2ResultAppError(t, conflict, "MCP train.resume conflict", http.StatusConflict, apperr.InvalidState)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	stream, err := f.Session.OpenEventStream(ctx, testkit.EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": "example/unknown", "target": f.Target},
	})
	if stream != nil {
		_ = stream.Close()
		t.Fatalf("train l2: guard refusal returned a stream: %#v", stream)
	}
	var refusal *testkit.EventsRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("train l2: guard refusal error = %T %v, want *EventsRefusalError", err, err)
	}
	if refusal.HTTPStatus != http.StatusOK || refusal.JSONRPCError.Code != -32024 || strings.TrimSpace(refusal.JSONRPCError.Message) == "" {
		t.Errorf("train l2: guard refusal = HTTP %d code %d message %q, want 200 -32024 with message",
			refusal.HTTPStatus, refusal.JSONRPCError.Code, refusal.JSONRPCError.Message)
	}

	eventTool, ok, err := f.Session.Tool(ctx, "train.event")
	if err != nil {
		t.Fatalf("train l2: Tool(train.event): %v", err)
	}
	if ok {
		t.Errorf("train l2: tools/list exposes train.event: %+v", eventTool)
	}
}
