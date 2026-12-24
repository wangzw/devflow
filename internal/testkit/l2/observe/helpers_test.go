package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const (
	observeL2ProjectA        = "example/app"
	observeL2ProjectB        = "example/web"
	observeL2TargetMain      = "main"
	observeL2TargetRelease   = "release"
	observeL2TargetInteg     = "integ/next"
	observeL2Timeout         = 30 * time.Second
	observeL2HTTPTimeout     = 60 * time.Second
	observeL2PollInterval    = 8760 * time.Hour
	observeL2QuietInterval   = 24 * time.Hour
	observeL2AllowedPatterns = "integ/*"

	observeL2HeaderSchema = "X-Devflow-Observe-Schema"
	observeL2HeaderCursor = "X-Devflow-Observe-Cursor"
	observeL2HeaderETag   = "ETag"

	observeL2SchemaHeaderValue = "devflow.observe/v1"
	observeL2FleetSchema       = "devflow.observe.fleet/v1"
	observeL2TrainSchema       = "devflow.observe.train/v1"
	observeL2ReportSchema      = "devflow.observe.report/v1"
	observeL2ChangesSchema     = "devflow.observe.changes/v1"
	observeL2EventSchema       = "devflow.observe.event/v1"
	observeL2EventSchemaKey    = "devflow.observe.event/v"

	observeL2AcceptMediaType = "application/vnd.devflow.observe+json"
	observeL2JSONMediaType   = "application/json; charset=utf-8"
	observeL2CacheControl    = "no-store"

	observeL2TrainsPath  = "/api/v1/observe/trains"
	observeL2ReportPath  = "/api/v1/observe/report"
	observeL2MetricsPath = "/api/v1/observe/metrics"
)

func observeL2BaseConfig(c *host.Config) {
	c.External.PollInterval = observeL2QuietInterval
	c.Reconcile.Interval = observeL2QuietInterval
	// Fixtures are explicitly baseline-off for observe even though production
	// LoadConfig defaults observe.enabled to true; tests opt in via configure.
	c.Observe.Enabled = false
	c.Observe.Metrics = false
}

func observeL2EnableConfig(c *host.Config) {
	c.Observe.Enabled = true
	c.Observe.Metrics = false
}

// startObserveL2Harness starts a train-enabled harness with quiet polling.
// configure receives the config after the quiet defaults; options must not
// include WithConfig, which would replace that config function.
func startObserveL2Harness(t *testing.T, configure func(*host.Config), opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	base := []testkit.Option{
		testkit.WithTrain(),
		testkit.WithTimeout(observeL2Timeout),
		testkit.WithWritableProjects(observeL2ProjectA, observeL2ProjectB),
		testkit.WithTrainConfig(func(c *trainsvc.Config) {
			c.PollInterval = observeL2PollInterval
			c.AllowedTargets = []string{
				observeL2TargetMain,
				observeL2TargetRelease,
				observeL2AllowedPatterns,
			}
		}),
		testkit.WithConfig(func(c *host.Config) {
			observeL2BaseConfig(c)
			if configure != nil {
				configure(c)
			}
		}),
	}
	h := testkit.NewHarness(t, append(base, opts...)...)
	h.Start()
	return h
}

// startObserveL2DefaultOffHarness starts the explicitly baseline-off Harness
// with observe disabled and train enabled so route absence is checked against
// the normal service; production LoadConfig defaults observe.enabled to true.
func startObserveL2DefaultOffHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	return startObserveL2Harness(t, nil, opts...)
}

type observeL2Fixture struct {
	t        *testing.T
	H        *testkit.Harness
	HTTP     *observeL2HTTP
	A        *observeL2Project
	B        *observeL2Project
	projects map[string]*observeL2Project
	order    []*observeL2Project
}

type observeL2Project struct {
	t             *testing.T
	Name          string
	DefaultTarget string
	Repo          *testkit.SandboxRepo
	heads         map[string]string
}

func (p *observeL2Project) Head(target string) string {
	p.t.Helper()
	head, ok := p.heads[target]
	if !ok || head == "" {
		p.t.Fatalf("observe l2: project %q target %q has no recorded head", p.Name, target)
		return ""
	}
	return head
}

func (p *observeL2Project) TargetHeads() map[string]string {
	out := make(map[string]string, len(p.heads))
	for target, head := range p.heads {
		out[target] = head
	}
	return out
}

func startObserveL2Fixture(t *testing.T, opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2FixtureWithConfig(t, nil, opts...)
}

func startObserveL2FixtureWithConfig(t *testing.T, configure func(*host.Config), opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2ProjectFixture(t, []string{observeL2ProjectA}, configure, opts...)
}

func startObserveL2TwoProjectFixture(t *testing.T, opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2TwoProjectFixtureWithConfig(t, nil, opts...)
}

func startObserveL2TwoProjectFixtureWithConfig(t *testing.T, configure func(*host.Config), opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	return startObserveL2ProjectFixture(t, []string{observeL2ProjectA, observeL2ProjectB}, configure, opts...)
}

func startObserveL2ProjectFixture(t *testing.T, projects []string, configure func(*host.Config), opts ...testkit.Option) *observeL2Fixture {
	t.Helper()
	h := startObserveL2Harness(t, func(c *host.Config) {
		observeL2EnableConfig(c)
		if configure != nil {
			configure(c)
		}
	}, opts...)
	f := &observeL2Fixture{
		t:        t,
		H:        h,
		HTTP:     newObserveL2HTTP(t, h),
		projects: make(map[string]*observeL2Project, len(projects)),
	}
	for _, name := range projects {
		p := f.addProject(name)
		f.order = append(f.order, p)
		switch name {
		case observeL2ProjectA:
			f.A = p
		case observeL2ProjectB:
			f.B = p
		}
	}
	return f
}

func (f *observeL2Fixture) addProject(name string) *observeL2Project {
	f.t.Helper()
	repo := f.H.Repo(name)
	clone := repo.Path()

	mainHead := repo.Commit(clone, map[string]string{"project.txt": "project=" + name + "\n"})
	repo.Push(clone, observeL2TargetMain)
	if _, err := repo.Git(clone, "checkout", "-q", "-b", observeL2TargetRelease); err != nil {
		f.t.Fatalf("observe l2: creating release branch in %q: %v", name, err)
	}
	releaseHead := repo.Commit(clone, map[string]string{"release.txt": "release=" + name + "\n"})
	repo.Push(clone, observeL2TargetRelease)
	if _, err := repo.Git(clone, "checkout", "-q", observeL2TargetMain); err != nil {
		f.t.Fatalf("observe l2: checking out main in %q: %v", name, err)
	}

	heads := map[string]string{
		observeL2TargetMain:    mainHead,
		observeL2TargetRelease: releaseHead,
	}
	for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
		got, ok := repo.RemoteHead(target)
		if !ok || got != heads[target] {
			f.t.Fatalf("observe l2: project %q remote branch %q = %q, %v; want %q", name, target, got, ok, heads[target])
		}
	}

	f.H.Register(name, observeL2TargetMain)
	p := &observeL2Project{
		t:             f.t,
		Name:          name,
		DefaultTarget: observeL2TargetMain,
		Repo:          repo,
		heads:         heads,
	}
	f.projects[name] = p
	for _, target := range []string{observeL2TargetMain, observeL2TargetRelease} {
		f.H.SyncTrain(name, target)
	}
	return p
}

// EnsureIntegTarget creates the implicit integ branch lazily for tests that
// exercise the allowed integ/* target.
func (f *observeL2Fixture) EnsureIntegTarget() {
	f.t.Helper()
	for _, project := range f.order {
		project.ensureIntegBranch()
	}
}

func (p *observeL2Project) ensureIntegBranch() string {
	p.t.Helper()
	if head := p.heads[observeL2TargetInteg]; head != "" {
		return head
	}
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-b", observeL2TargetInteg, observeL2TargetMain); err != nil {
		p.t.Fatalf("observe l2: creating integ branch in %q: %v", p.Name, err)
		return ""
	}
	integHead := p.Repo.Commit(clone, map[string]string{"integ.txt": "integ=" + p.Name + "\n"})
	p.Repo.Push(clone, observeL2TargetInteg)
	if _, err := p.Repo.Git(clone, "checkout", "-q", observeL2TargetMain); err != nil {
		p.t.Fatalf("observe l2: checking out main in %q: %v", p.Name, err)
		return ""
	}
	if got, ok := p.Repo.RemoteHead(observeL2TargetInteg); !ok || got != integHead {
		p.t.Fatalf("observe l2: project %q remote branch %q = %q, %v; want %q",
			p.Name, observeL2TargetInteg, got, ok, integHead)
	}
	p.heads[observeL2TargetInteg] = integHead
	return integHead
}

func (f *observeL2Fixture) Project(name string) *observeL2Project {
	f.t.Helper()
	p, ok := f.projects[name]
	if !ok {
		f.t.Fatalf("observe l2: project %q is not part of the fixture", name)
		return nil
	}
	return p
}

func (f *observeL2Fixture) TargetHead(project, target string) string {
	f.t.Helper()
	return f.Project(project).Head(target)
}

func (f *observeL2Fixture) SyncTarget(project, target string) {
	f.t.Helper()
	f.H.SyncTrain(project, target)
}

func (f *observeL2Fixture) Advance(d time.Duration) {
	f.t.Helper()
	f.H.WaitTrainIdle()
	f.H.Elapse(d)
	f.H.WaitTrainIdle()
}

func (f *observeL2Fixture) CreateBranch(project, fromTarget, branch string, files map[string]string) (head, base string) {
	f.t.Helper()
	p := f.Project(project)
	f.H.WaitTrainIdle()
	p.Repo.FetchRemote(fromTarget)
	base, ok := p.Repo.RemoteHead(fromTarget)
	if !ok || base == "" {
		f.t.Fatalf("observe l2: project %q target %q has no remote head", project, fromTarget)
		return "", ""
	}
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		f.t.Fatalf("observe l2: creating branch %q in project %q: %v", branch, project, err)
		return "", ""
	}
	head = p.Repo.Commit(clone, files)
	p.Repo.Push(clone, branch)
	if got, ok := p.Repo.RemoteHead(branch); !ok || got != head {
		f.t.Fatalf("observe l2: project %q remote branch %q = %q, %v; want %q", project, branch, got, ok, head)
		return "", ""
	}
	return head, base
}

func (f *observeL2Fixture) CreateSegmentBranch(project, target, branch string, files map[string]string) (head, base string) {
	f.t.Helper()
	prefix := "train/" + target + "/"
	if strings.TrimSpace(branch) == "" || branch == target || !strings.HasPrefix(branch, prefix) {
		f.t.Fatalf("observe l2: segment branch %q must start with %q and differ from target", branch, prefix)
		return "", ""
	}
	return f.CreateBranch(project, target, branch, files)
}

func (f *observeL2Fixture) Get(project, path string, opts ...observeL2RequestOption) *observeL2Response {
	f.t.Helper()
	return f.HTTP.Get(project, path, opts...)
}

func (f *observeL2Fixture) Post(project, path string, body any, opts ...observeL2RequestOption) *observeL2Response {
	f.t.Helper()
	return f.HTTP.Post(project, path, body, opts...)
}

func observeL2TrainTargetPath(target string) string {
	return observeL2TrainsPath + "/" + strings.ReplaceAll(target, "/", "~")
}

func observeL2ChangesTargetPath(target string) string {
	return observeL2TrainTargetPath(target) + "/changes"
}

func observeL2TrainTargetAPIPath(target, suffix string) string {
	return "/api/v1/trains/targets/" + strings.ReplaceAll(target, "/", "~") + suffix
}

func observeL2ObservePaths() []string {
	return []string{
		observeL2TrainsPath,
		observeL2TrainTargetPath(observeL2TargetMain),
		observeL2ChangesTargetPath(observeL2TargetMain),
		observeL2ReportPath,
		observeL2MetricsPath,
	}
}

type observeL2HTTP struct {
	t       *testing.T
	baseURL string
	client  *http.Client
}

func newObserveL2HTTP(t *testing.T, h *testkit.Harness) *observeL2HTTP {
	t.Helper()
	return &observeL2HTTP{
		t:       t,
		baseURL: h.URL(),
		client: &http.Client{
			Timeout: observeL2HTTPTimeout,
			Transport: &http.Transport{
				Proxy:             nil,
				DisableKeepAlives: true,
			},
		},
	}
}

type observeL2RequestOptions struct {
	project     string
	projectSet  bool
	omitProject bool
	headers     http.Header
	accept      string
	query       url.Values
	contentType string
	ctx         context.Context
}

type observeL2RequestOption func(*observeL2RequestOptions)

func observeL2WithProject(project string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		o.project = project
		o.projectSet = true
		o.omitProject = false
	}
}

func observeL2WithoutProject() observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		o.omitProject = true
		o.projectSet = false
	}
}

func observeL2WithHeader(name, value string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		if o.headers == nil {
			o.headers = make(http.Header)
		}
		o.headers.Add(name, value)
	}
}

func observeL2WithAccept(value string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		o.accept = value
	}
}

func observeL2WithIfNoneMatch(value string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		if o.headers == nil {
			o.headers = make(http.Header)
		}
		o.headers.Set("If-None-Match", value)
	}
}

func observeL2WithQuery(name, value string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		if o.query == nil {
			o.query = make(url.Values)
		}
		o.query.Add(name, value)
	}
}

func observeL2WithQueryValues(values url.Values) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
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

func observeL2WithContentType(contentType string) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		o.contentType = contentType
	}
}

func observeL2WithContext(ctx context.Context) observeL2RequestOption {
	return func(o *observeL2RequestOptions) {
		o.ctx = ctx
	}
}

type observeL2Response struct {
	Method string
	URL    string
	Status int
	Header http.Header
	Body   []byte
}

func (c *observeL2HTTP) Do(method, project, path string, body any, opts ...observeL2RequestOption) (*observeL2Response, error) {
	options := observeL2RequestOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if options.ctx == nil {
		options.ctx = context.Background()
	}
	reader, contentType, err := encodeObserveL2Body(body, options.contentType)
	if err != nil {
		return nil, fmt.Errorf("observe l2: encoding %s %s body: %w", method, path, err)
	}
	address, err := c.targetURL(project, path, options)
	if err != nil {
		return nil, fmt.Errorf("observe l2: building %s %s URL: %w", method, path, err)
	}
	request, err := http.NewRequestWithContext(options.ctx, method, address, reader)
	if err != nil {
		return nil, fmt.Errorf("observe l2: building %s %s request: %w", method, address, err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if options.accept != "" {
		request.Header.Set("Accept", options.accept)
	}
	for name, values := range options.headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("observe l2: %s %s: %w", method, address, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("observe l2: reading %s %s response: %w", method, address, err)
	}
	return &observeL2Response{
		Method: method,
		URL:    address,
		Status: response.StatusCode,
		Header: response.Header.Clone(),
		Body:   raw,
	}, nil
}

func (c *observeL2HTTP) targetURL(project, path string, options observeL2RequestOptions) (string, error) {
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
	case options.omitProject:
		query.Del("project")
	case options.projectSet:
		query.Set("project", options.project)
	case project == "":
		return "", fmt.Errorf("explicit project is required; use observeL2WithoutProject to omit it")
	default:
		query.Set("project", project)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func encodeObserveL2Body(body any, contentType string) (io.Reader, string, error) {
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

func (c *observeL2HTTP) MustDo(t testing.TB, method, project, path string, body any, opts ...observeL2RequestOption) *observeL2Response {
	t.Helper()
	response, err := c.Do(method, project, path, body, opts...)
	if err != nil {
		t.Fatalf("%v", err)
		return nil
	}
	return response
}

func (c *observeL2HTTP) Get(project, path string, opts ...observeL2RequestOption) *observeL2Response {
	c.t.Helper()
	return c.MustDo(c.t, http.MethodGet, project, path, nil, opts...)
}

func (c *observeL2HTTP) Post(project, path string, body any, opts ...observeL2RequestOption) *observeL2Response {
	c.t.Helper()
	return c.MustDo(c.t, http.MethodPost, project, path, body, opts...)
}

func (r *observeL2Response) Text() string {
	return string(r.Body)
}

func (r *observeL2Response) RequireStatus(t testing.TB, want int) *observeL2Response {
	t.Helper()
	if r.Status != want {
		t.Fatalf("observe l2: %s %s status = %d, want %d; body %s",
			r.Method, r.URL, r.Status, want, strings.TrimSpace(r.Text()))
	}
	return r
}

func (r *observeL2Response) RequireOK(t testing.TB) *observeL2Response {
	t.Helper()
	return r.RequireStatus(t, http.StatusOK)
}

func (r *observeL2Response) JSON(t testing.TB) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(r.Body))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("observe l2: decoding %s %s JSON %s: %v",
			r.Method, r.URL, strings.TrimSpace(r.Text()), err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("observe l2: decoding %s %s JSON %s: unexpected trailing data (%v)",
			r.Method, r.URL, strings.TrimSpace(r.Text()), err)
	}
	return document
}

func (r *observeL2Response) DecodeStrict(t testing.TB, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(r.Body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("observe l2: decoding %s %s JSON %s: %v",
			r.Method, r.URL, strings.TrimSpace(r.Text()), err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("observe l2: decoding %s %s JSON %s: unexpected trailing data (%v)",
			r.Method, r.URL, strings.TrimSpace(r.Text()), err)
	}
}

func requireObserveCommonHeaders(t testing.TB, resp *observeL2Response) {
	t.Helper()
	if got := resp.Header.Get(observeL2HeaderSchema); got != observeL2SchemaHeaderValue {
		t.Errorf("observe l2: %s %s %s = %q, want %q",
			resp.Method, resp.URL, observeL2HeaderSchema, got, observeL2SchemaHeaderValue)
	}
	if got := resp.Header.Get("Cache-Control"); got != observeL2CacheControl {
		t.Errorf("observe l2: %s %s Cache-Control = %q, want %q",
			resp.Method, resp.URL, got, observeL2CacheControl)
	}
}

func requireObserveSuccessHeaders(t testing.TB, resp *observeL2Response, wantSchema string) map[string]any {
	t.Helper()
	if resp.Status != http.StatusOK {
		t.Fatalf("observe l2: %s %s status = %d, want 200; body %s",
			resp.Method, resp.URL, resp.Status, strings.TrimSpace(resp.Text()))
	}
	requireObserveCommonHeaders(t, resp)
	if got := resp.Header.Get("Content-Type"); got != observeL2JSONMediaType {
		t.Errorf("observe l2: %s %s Content-Type = %q, want %q",
			resp.Method, resp.URL, got, observeL2JSONMediaType)
	}
	document := resp.JSON(t)
	gotSchema, _ := document["schema"].(string)
	if gotSchema != wantSchema {
		t.Errorf("observe l2: %s %s body schema = %q, want %q; body %s",
			resp.Method, resp.URL, gotSchema, wantSchema, strings.TrimSpace(resp.Text()))
	}
	return document
}

func observeL2ETagHeader(t testing.TB, resp *observeL2Response) string {
	t.Helper()
	tag := resp.Header.Get(observeL2HeaderETag)
	if !strings.HasPrefix(tag, `W/"`) || !strings.HasSuffix(tag, `"`) || len(tag) <= len(`W/""`) {
		t.Fatalf("observe l2: %s %s weak ETag = %q, want W/\"...\"",
			resp.Method, resp.URL, tag)
	}
	return tag
}

func observeL2CursorHeader(t testing.TB, resp *observeL2Response) int64 {
	t.Helper()
	raw := resp.Header.Get(observeL2HeaderCursor)
	if raw == "" {
		t.Fatalf("observe l2: %s %s lacks %s", resp.Method, resp.URL, observeL2HeaderCursor)
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		t.Fatalf("observe l2: %s %s %s = %q, want a non-negative integer",
			resp.Method, resp.URL, observeL2HeaderCursor, raw)
	}
	return value
}

func requireObserveCursorHeader(t testing.TB, resp *observeL2Response, want int64) {
	t.Helper()
	if got := observeL2CursorHeader(t, resp); got != want {
		t.Errorf("observe l2: %s %s %s = %d, want %d",
			resp.Method, resp.URL, observeL2HeaderCursor, got, want)
	}
}

func requireObserveNotModifiedHeaders(t testing.TB, resp *observeL2Response) (string, int64) {
	t.Helper()
	if resp.Status != http.StatusNotModified {
		t.Fatalf("observe l2: %s %s status = %d, want 304; body %s",
			resp.Method, resp.URL, resp.Status, strings.TrimSpace(resp.Text()))
	}
	requireObserveCommonHeaders(t, resp)
	etag := observeL2ETagHeader(t, resp)
	cursor := observeL2CursorHeader(t, resp)
	if len(resp.Body) != 0 {
		t.Fatalf("observe l2: %s %s 304 body = %s, want empty", resp.Method, resp.URL, strings.TrimSpace(resp.Text()))
	}
	return etag, cursor
}

func requireObserveProblem(t testing.TB, resp *observeL2Response, wantStatus int, wantCode apperr.Code) apperr.Document {
	t.Helper()
	if resp.Status != wantStatus {
		t.Fatalf("observe l2: %s %s status = %d, want %d; body %s",
			resp.Method, resp.URL, resp.Status, wantStatus, strings.TrimSpace(resp.Text()))
	}
	contentType := resp.Header.Get("Content-Type")
	if !apperr.IsProblemMediaType(contentType) {
		t.Fatalf("observe l2: %s %s Content-Type = %q, want %q",
			resp.Method, resp.URL, contentType, apperr.MediaType)
	}
	document, ok := apperr.DecodeDocument(resp.Body)
	if !ok {
		t.Fatalf("observe l2: %s %s response is not an apperr problem document: %s",
			resp.Method, resp.URL, strings.TrimSpace(resp.Text()))
	}
	if document.Status != wantStatus {
		t.Fatalf("observe l2: %s %s problem status = %d, want %d; body %s",
			resp.Method, resp.URL, document.Status, wantStatus, strings.TrimSpace(resp.Text()))
	}
	wantType := apperr.ProblemType(wantCode)
	if document.Type != wantType {
		t.Fatalf("observe l2: %s %s problem type = %q, want %q; body %s",
			resp.Method, resp.URL, document.Type, wantType, strings.TrimSpace(resp.Text()))
	}
	catalogCode, catalogOK := apperr.FromType(document.Type)
	if !catalogOK || catalogCode != wantCode {
		t.Fatalf("observe l2: %s %s problem code %q is not the catalog code %q",
			resp.Method, resp.URL, document.Type, wantCode)
	}
	if len(document.Ext) != 0 {
		t.Fatalf("observe l2: %s %s problem extensions = %v, want none",
			resp.Method, resp.URL, document.Ext)
	}
	if count := strings.Count(string(resp.Body), apperr.ProblemTypePrefix); count != 1 {
		t.Fatalf("observe l2: %s %s problem body contains %d %q prefixes, want 1: %s",
			resp.Method, resp.URL, count, apperr.ProblemTypePrefix, strings.TrimSpace(resp.Text()))
	}
	for _, name := range []string{observeL2HeaderSchema, observeL2HeaderCursor, "Cache-Control", "Retry-After"} {
		if got := resp.Header.Get(name); got != "" {
			t.Errorf("observe l2: %s %s error response header %s = %q, want absent",
				resp.Method, resp.URL, name, got)
		}
	}
	return document
}

func requireObserveNoProjectField(t testing.TB, resp *observeL2Response) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(resp.Body))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		t.Fatalf("observe l2: decoding %s %s JSON %s: %v",
			resp.Method, resp.URL, strings.TrimSpace(resp.Text()), err)
	}
	var visit func(any, string)
	visit = func(value any, path string) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				if key == "project" {
					t.Errorf("observe l2: %s %s body has project field at %s.project", resp.Method, resp.URL, path)
				}
				visit(child, path+"."+key)
			}
		case []any:
			for index, child := range typed {
				visit(child, fmt.Sprintf("%s[%d]", path, index))
			}
		}
	}
	visit(root, "$")
}

func requireObserveBodyExcludes(t testing.TB, resp *observeL2Response, values ...string) {
	t.Helper()
	body := resp.Text()
	for _, value := range values {
		if value == "" {
			continue
		}
		if strings.Contains(body, value) {
			t.Errorf("observe l2: %s %s body contains forbidden value %q: %s",
				resp.Method, resp.URL, value, strings.TrimSpace(body))
		}
	}
}

func requireObserveIsolated(t testing.TB, resp *observeL2Response, other *observeL2Project) {
	t.Helper()
	if other == nil {
		t.Fatalf("observe l2: requireObserveIsolated needs another project")
	}
	needles := []string{other.Name}
	targets := make([]string, 0, len(other.heads))
	for target := range other.heads {
		targets = append(targets, target)
	}
	slices.Sort(targets)
	for _, target := range targets {
		needles = append(needles, other.heads[target])
	}
	requireObserveBodyExcludes(t, resp, needles...)
}

func TestObserveHelpersDefaultOffBaseline(t *testing.T) {
	h := startObserveL2DefaultOffHarness(t)
	cfg := h.Config()
	if cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("observe l2: baseline-off Harness observe.enabled=%v observe.metrics=%v, want both false",
			cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	if !cfg.TrainEnabled {
		t.Fatal("observe l2: baseline-off harness did not enable train")
	}
	h.Register(observeL2ProjectA, observeL2TargetMain)
	client := newObserveL2HTTP(t, h)
	for _, path := range observeL2ObservePaths() {
		resp := client.Get(observeL2ProjectA, path)
		resp.RequireStatus(t, http.StatusNotFound)
		if got := resp.Header.Get(observeL2HeaderSchema); got != "" {
			t.Errorf("observe l2: disabled GET %s %s = %q, want absent", path, observeL2HeaderSchema, got)
		}
	}
}

func TestObserveHelpersFixtureAndRequests(t *testing.T) {
	f := startObserveL2TwoProjectFixture(t)
	f.EnsureIntegTarget()
	cfg := f.H.Config()
	if !cfg.TrainEnabled || !cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("observe l2: fixture train=%v observe.enabled=%v observe.metrics=%v, want true, true, false",
			cfg.TrainEnabled, cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	if f.A == nil || f.B == nil || f.A.Name != observeL2ProjectA || f.B.Name != observeL2ProjectB {
		t.Fatalf("observe l2: fixture projects = A:%+v B:%+v, want %q and %q",
			f.A, f.B, observeL2ProjectA, observeL2ProjectB)
	}
	if len(f.order) != 2 {
		t.Fatalf("observe l2: fixture project count = %d, want 2", len(f.order))
	}

	seenHeads := make(map[string]string)
	for _, project := range []*observeL2Project{f.A, f.B} {
		for _, target := range []string{observeL2TargetMain, observeL2TargetRelease, observeL2TargetInteg} {
			head := project.Head(target)
			if previous, duplicate := seenHeads[head]; duplicate {
				t.Fatalf("observe l2: %s %s head %s duplicates %s", project.Name, target, head, previous)
			}
			seenHeads[head] = project.Name + " " + target
			if got, ok := project.Repo.RemoteHead(target); !ok || got != head {
				t.Errorf("observe l2: %s remote %s head = %q, %v; want %q",
					project.Name, target, got, ok, head)
			}
		}
	}

	t.Run("fleet_view", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2TrainsPath, observeL2WithHeader("Accept", observeL2AcceptMediaType))
		document := requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveIsolated(t, resp, f.B)
		targets, ok := document["targets"].([]any)
		if !ok || len(targets) != 2 {
			t.Fatalf("observe l2: fleet targets = %#v, want 2 configured entries", document["targets"])
		}
		names := make([]string, 0, len(targets))
		for _, raw := range targets {
			entry, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("observe l2: fleet entry = %#v, want object", raw)
			}
			name, _ := entry["target"].(string)
			names = append(names, name)
		}
		if !slices.Equal(names, []string{observeL2TargetMain, observeL2TargetRelease}) {
			t.Errorf("observe l2: fleet target names = %v, want [main release]", names)
		}
		if !bytes.Contains(resp.Body, []byte(f.TargetHead(f.A.Name, observeL2TargetMain))) {
			t.Errorf("observe l2: fleet body lacks project A main head %q: %s",
				f.TargetHead(f.A.Name, observeL2TargetMain), resp.Text())
		}
	})

	t.Run("train_view_and_etag", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain))
		document := requireObserveSuccessHeaders(t, resp, observeL2TrainSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveIsolated(t, resp, f.B)
		if document["target"] != observeL2TargetMain || document["head"] != f.TargetHead(f.A.Name, observeL2TargetMain) {
			t.Errorf("observe l2: train view target/head = %v/%v, want main/%q",
				document["target"], document["head"], f.TargetHead(f.A.Name, observeL2TargetMain))
		}
		etag := observeL2ETagHeader(t, resp)
		cursor := observeL2CursorHeader(t, resp)
		bodyCursor, ok := document["cursor"].(json.Number)
		if !ok {
			t.Fatalf("observe l2: train view cursor = %#v, want number", document["cursor"])
		}
		parsedCursor, err := bodyCursor.Int64()
		if err != nil {
			t.Fatalf("observe l2: train view cursor = %v, want integer", bodyCursor)
		}
		if parsedCursor != cursor {
			t.Errorf("observe l2: train view body cursor = %d, header cursor = %d", parsedCursor, cursor)
		}

		notModified := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetMain), observeL2WithIfNoneMatch(etag))
		etagAgain, cursorAgain := requireObserveNotModifiedHeaders(t, notModified)
		if etagAgain != etag {
			t.Errorf("observe l2: 304 ETag = %q, want %q", etagAgain, etag)
		}
		if cursorAgain != cursor {
			t.Errorf("observe l2: 304 cursor = %d, want %d", cursorAgain, cursor)
		}
	})

	t.Run("tilde_target_and_changes", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2TrainTargetPath(observeL2TargetInteg))
		document := requireObserveSuccessHeaders(t, resp, observeL2TrainSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveIsolated(t, resp, f.B)
		if !strings.Contains(resp.URL, "integ~next") {
			t.Errorf("observe l2: tilde target URL = %q, want integ~next", resp.URL)
		}
		if document["target"] != observeL2TargetInteg || document["head"] != f.TargetHead(f.A.Name, observeL2TargetInteg) {
			t.Errorf("observe l2: tilde train view target/head = %v/%v, want %q/%q",
				document["target"], document["head"], observeL2TargetInteg, f.TargetHead(f.A.Name, observeL2TargetInteg))
		}

		changes := f.Get(f.A.Name, observeL2ChangesTargetPath(observeL2TargetMain))
		changesDocument := requireObserveSuccessHeaders(t, changes, observeL2ChangesSchema)
		requireObserveNoProjectField(t, changes)
		requireObserveIsolated(t, changes, f.B)
		bodyCursor, ok := changesDocument["next_cursor"].(json.Number)
		if !ok {
			t.Fatalf("observe l2: changes next_cursor = %#v, want number", changesDocument["next_cursor"])
		}
		parsedCursor, err := bodyCursor.Int64()
		if err != nil {
			t.Fatalf("observe l2: changes next_cursor = %v, want integer", bodyCursor)
		}
		requireObserveCursorHeader(t, changes, parsedCursor)
		if changesDocument["supported_schema"] != observeL2EventSchema {
			t.Errorf("observe l2: changes supported_schema = %v, want %q",
				changesDocument["supported_schema"], observeL2EventSchema)
		}
		events, ok := changesDocument["events"].([]any)
		if !ok || len(events) != 0 {
			t.Errorf("observe l2: changes events = %#v, want empty array", changesDocument["events"])
		}
	})

	t.Run("report_and_query_options", func(t *testing.T) {
		resp := f.Get(f.A.Name, observeL2ReportPath)
		document := requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
		requireObserveNoProjectField(t, resp)
		requireObserveIsolated(t, resp, f.B)
		targets, ok := document["targets"].([]any)
		if !ok || len(targets) < 2 {
			t.Fatalf("observe l2: report targets = %#v, want at least configured main and release", document["targets"])
		}
		names := make([]string, 0, len(targets))
		for _, raw := range targets {
			entry, isObject := raw.(map[string]any)
			if !isObject {
				t.Fatalf("observe l2: report target entry = %#v, want object", raw)
			}
			name, _ := entry["target"].(string)
			names = append(names, name)
		}
		if !slices.Contains(names, observeL2TargetMain) || !slices.Contains(names, observeL2TargetRelease) {
			t.Errorf("observe l2: report target names = %v, want main and release", names)
		}
		if !slices.IsSorted(names) {
			t.Errorf("observe l2: report target names = %v, want sorted", names)
		}

		single := f.Get(f.A.Name, observeL2ReportPath,
			observeL2WithQuery("target", observeL2TargetMain),
			observeL2WithAccept(observeL2AcceptMediaType))
		singleDocument := requireObserveSuccessHeaders(t, single, observeL2ReportSchema)
		singleTargets, ok := singleDocument["targets"].([]any)
		if !ok || len(singleTargets) != 1 {
			t.Fatalf("observe l2: single-target report targets = %#v, want 1 target", singleDocument["targets"])
		}
		if entry, ok := singleTargets[0].(map[string]any); !ok || entry["target"] != observeL2TargetMain {
			t.Errorf("observe l2: single-target report target = %#v, want main", singleTargets[0])
		}

		withQuery := f.Get(f.A.Name, observeL2ReportPath,
			observeL2WithQueryValues(url.Values{"target": {observeL2TargetRelease}, "since": {f.H.Clock().Now().UTC().Format(time.RFC3339)}}))
		requireObserveSuccessHeaders(t, withQuery, observeL2ReportSchema)
	})

	t.Run("two_project_isolation", func(t *testing.T) {
		respA := f.Get(f.A.Name, observeL2TrainsPath)
		requireObserveSuccessHeaders(t, respA, observeL2FleetSchema)
		requireObserveIsolated(t, respA, f.B)
		respB := f.Get(f.B.Name, observeL2TrainsPath)
		requireObserveSuccessHeaders(t, respB, observeL2FleetSchema)
		requireObserveIsolated(t, respB, f.A)
		if !bytes.Contains(respB.Body, []byte(f.TargetHead(f.B.Name, observeL2TargetMain))) {
			t.Errorf("observe l2: project B fleet body lacks B main head: %s", respB.Text())
		}
		if bytes.Contains(respA.Body, []byte(f.TargetHead(f.B.Name, observeL2TargetMain))) {
			t.Errorf("observe l2: project A fleet body contains B main head: %s", respA.Text())
		}
		if got, want := respA.URL, "/api/v1/observe/trains"; !strings.Contains(got, want) || !strings.Contains(got, "project=example%2Fapp") {
			t.Errorf("observe l2: request URL = %q, want path %q with project=example%%2Fapp", got, want)
		}
	})

	t.Run("context_cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp, err := f.HTTP.Do(http.MethodGet, f.A.Name, observeL2TrainsPath, nil, observeL2WithContext(ctx))
		if err == nil || resp != nil {
			t.Fatalf("observe l2: canceled request = %+v, %v; want error and nil response", resp, err)
		}
	})

	t.Run("post_helper", func(t *testing.T) {
		pause := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetRelease, "/pause"),
			map[string]any{"reason": "observe helper", "requested_by": "observe-l2"},
			observeL2WithContentType("application/json"))
		pause.RequireOK(t)
		resume := f.Post(f.A.Name, observeL2TrainTargetAPIPath(observeL2TargetRelease, "/resume"),
			map[string]any{"requested_by": "observe-l2"},
			observeL2WithContentType("application/json"))
		resume.RequireOK(t)
	})
}

func TestObserveHelpersProblems(t *testing.T) {
	f := startObserveL2Fixture(t)
	if f.B != nil {
		t.Fatal("observe l2: single-project fixture set project B")
	}
	cases := []struct {
		name       string
		project    string
		path       string
		opts       []observeL2RequestOption
		wantStatus int
		wantCode   apperr.Code
	}{
		{
			name:       "missing project",
			path:       observeL2TrainsPath,
			opts:       []observeL2RequestOption{observeL2WithoutProject()},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "empty project",
			project:    observeL2ProjectA,
			path:       observeL2TrainsPath,
			opts:       []observeL2RequestOption{observeL2WithProject("")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "malformed project",
			project:    "not-a-project",
			path:       observeL2TrainsPath,
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "unknown project",
			project:    "example/missing",
			path:       observeL2TrainsPath,
			wantStatus: http.StatusNotFound,
			wantCode:   apperr.UnknownProject,
		},
		{
			name:       "unsupported accept version",
			project:    observeL2ProjectA,
			path:       observeL2TrainTargetPath(observeL2TargetMain),
			opts:       []observeL2RequestOption{observeL2WithAccept(observeL2AcceptMediaType + "; version=2")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
		{
			name:       "invalid since",
			project:    observeL2ProjectA,
			path:       observeL2ReportPath,
			opts:       []observeL2RequestOption{observeL2WithQuery("since", "not-a-timestamp")},
			wantStatus: http.StatusBadRequest,
			wantCode:   apperr.InvalidArgument,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.Get(tc.project, tc.path, tc.opts...)
			document := requireObserveProblem(t, resp, tc.wantStatus, tc.wantCode)
			if document.Type != apperr.ProblemType(tc.wantCode) {
				t.Errorf("observe l2: problem type = %q, want %q", document.Type, apperr.ProblemType(tc.wantCode))
			}
		})
	}
}
