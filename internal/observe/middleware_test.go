package observe

import (
	"bytes"
	"context"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/observability"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

type observeMiddlewareTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newObserveMiddlewareTestClock() *observeMiddlewareTestClock {
	return &observeMiddlewareTestClock{now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
}

func (c *observeMiddlewareTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *observeMiddlewareTestClock) After(time.Duration) <-chan time.Time {
	return time.After(0)
}

func (c *observeMiddlewareTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type observeMiddlewareTestZeroStatusWriter struct {
	gin.ResponseWriter
}

func (observeMiddlewareTestZeroStatusWriter) Status() int { return 0 }

type observeMiddlewareTestCounters struct {
	mu       sync.Mutex
	requests []observeMiddlewareTestRequest
}

type observeMiddlewareTestRequest struct {
	project   string
	operation string
	status    int
}

func (c *observeMiddlewareTestCounters) addRequest(project, operation string, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, observeMiddlewareTestRequest{
		project:   project,
		operation: operation,
		status:    status,
	})
}

func (c *observeMiddlewareTestCounters) addDelivered(string, string) {}

func (c *observeMiddlewareTestCounters) addIncompatible(string, string, string) {}

func (c *observeMiddlewareTestCounters) snapshot() []observeMiddlewareTestRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]observeMiddlewareTestRequest(nil), c.requests...)
}

func observeMiddlewareTestResolveProject(projects ...string) func(context.Context, string) (string, error) {
	canonical := make(map[string]string, len(projects))
	for _, project := range projects {
		canonical[strings.ToLower(project)] = project
	}
	return func(_ context.Context, name string) (string, error) {
		if project, ok := canonical[strings.ToLower(name)]; ok {
			return project, nil
		}
		return "", apperr.New(apperr.UnknownProject, "project is not registered")
	}
}

func requireObserveMiddleware(t *testing.T, uses []speedhttp.Middleware) speedhttp.Middleware {
	t.Helper()
	if len(uses) != 1 {
		t.Fatalf("middleware = %#v, want exactly one observe middleware", uses)
	}
	mw := uses[0]
	if mw.Name != "observe" || mw.Stage != speedhttp.StageObserve || mw.Handler == nil {
		t.Fatalf("middleware = %+v, want observe StageObserve with handler", mw)
	}
	if mw.Order != observeMiddlewareOrder || mw.Order <= 0 {
		t.Fatalf("middleware Order = %d, want %d (> 0 to run inside session middleware)", mw.Order, observeMiddlewareOrder)
	}
	return mw
}

func findObserveMiddlewareHistogram(t *testing.T, histograms []metrics.Histogram, name string, labels metrics.Labels) metrics.Histogram {
	t.Helper()
	for _, histogram := range histograms {
		if histogram.Name == name && maps.Equal(histogram.Labels, labels) {
			return histogram
		}
	}
	t.Fatalf("histogram %s %v not found in %+v", name, labels, histograms)
	return metrics.Histogram{}
}

func observeMiddlewareTestSupplyMetrics(t *testing.T, reg *core.Registry) (metrics.Recorder, metrics.Reader) {
	t.Helper()
	recorder, reader := metrics.NewWithMeterProvider(nil, nil)
	reg.Register(core.Module{
		Name: "test-metrics",
		Provides: []core.Provision{
			{Token: (*metrics.Recorder)(nil)},
			{Token: (*metrics.Reader)(nil)},
		},
	})
	reg.Supply(recorder, "test-metrics")
	return recorder, reader
}

const observeMiddlewareTestConfigDocument = `{
  "http": {
    "listeners": {
      "main": {"address": "127.0.0.1:0", "write-timeout": "5s", "drain-timeout": "2s"}
    },
    "endpoints": {
      "api": {"listener": "main", "prefixes": ["/api"]}
    }
  }
}`

type observeMiddlewareTestConfigSource struct {
	document []byte
}

func (observeMiddlewareTestConfigSource) Scheme() string { return "observe-middleware" }

func (s observeMiddlewareTestConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

type observeMiddlewareTestServer struct {
	dispatcher speedhttp.Dispatcher
}

// newObserveMiddlewareTestServer assembles a real speed endpoint so operation
// handlers and the observe layer share speed's request operation-ID slot.
func newObserveMiddlewareTestServer(t *testing.T, setup func(api speedhttp.Endpoint)) *observeMiddlewareTestServer {
	t.Helper()
	served := make(chan struct{})

	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(core.Module{
		Name:     "observe-middleware-test",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Resources: []any{
			observeMiddlewareTestConfigSource{document: []byte(observeMiddlewareTestConfigDocument)},
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			api, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			setup(api)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(served)
			return nil
		},
	})

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "observe-middleware:config"})
	if err != nil {
		t.Fatalf("loading the observe middleware speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-served:
	case runErr := <-result:
		cancel()
		t.Fatalf("the observe middleware speed assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the observe middleware speed assembly did not reach Serve within 5s")
	}

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		cancel()
		t.Fatalf("resolving the speed dispatcher: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case runErr := <-result:
			if runErr != nil {
				t.Errorf("the observe middleware speed assembly stopped with an error: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the observe middleware speed assembly did not stop within 5s")
		}
	})
	return &observeMiddlewareTestServer{dispatcher: dispatcher}
}

func (s *observeMiddlewareTestServer) dispatch(t *testing.T, method, path string, headers ...map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, nil)
	for _, set := range headers {
		for name, value := range set {
			request.Header.Set(name, value)
		}
	}
	recorder := httptest.NewRecorder()
	if err := s.dispatcher.Dispatch(t.Context(), "api", recorder, request); err != nil {
		t.Fatalf("dispatching %s %s: %v", method, path, err)
	}
	return recorder
}

func observeMiddlewareTestResponses(statuses ...int) []speedhttp.Response {
	responses := make([]speedhttp.Response, len(statuses))
	for index, status := range statuses {
		responses[index] = speedhttp.Response{
			Status:      status,
			Description: http.StatusText(status),
			Headers:     []speedhttp.Header{{Name: "X-Original", Value: "keep"}},
		}
	}
	return responses
}

func newObserveMiddlewareTestOperation(id, method, path string, statuses ...int) speedhttp.ReplyOperation[struct{}] {
	return speedhttp.NewReplyOperation[struct{}](
		id, method, path, "", "", nil, observeMiddlewareTestResponses(statuses...),
	)
}

type observeMiddlewareTestLimitInput struct {
	Limit int `query:"limit"`
}

type observeMiddlewareTestObservation struct {
	waited bool
	id     string
	ok     bool
}

type observeMiddlewareTestHistogramCall struct {
	name    string
	labels  metrics.Labels
	seconds float64
}

// observeMiddlewareTestRecorderSpy captures every RecordHistogram call before
// delegating, so catalog label filtering cannot hide a middleware call for a
// filtered operation.
type observeMiddlewareTestRecorderSpy struct {
	mu       sync.Mutex
	delegate metrics.Recorder
	calls    []observeMiddlewareTestHistogramCall
}

func (s *observeMiddlewareTestRecorderSpy) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	s.mu.Lock()
	s.calls = append(s.calls, observeMiddlewareTestHistogramCall{
		name:    name,
		labels:  maps.Clone(labels),
		seconds: seconds,
	})
	s.mu.Unlock()
	if s.delegate != nil {
		s.delegate.RecordHistogram(name, labels, seconds)
	}
}

func (s *observeMiddlewareTestRecorderSpy) snapshot() []observeMiddlewareTestHistogramCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := make([]observeMiddlewareTestHistogramCall, len(s.calls))
	for index, call := range s.calls {
		calls[index] = observeMiddlewareTestHistogramCall{
			name:    call.name,
			labels:  maps.Clone(call.labels),
			seconds: call.seconds,
		}
	}
	return calls
}

func requireObserveMiddlewareHistogramCalls(t *testing.T, got []observeMiddlewareTestHistogramCall, want ...observeMiddlewareTestHistogramCall) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("RecordHistogram calls = %+v, want %+v", got, want)
	}
	for index := range want {
		if got[index].name != want[index].name ||
			!maps.Equal(got[index].labels, want[index].labels) ||
			math.Abs(got[index].seconds-want[index].seconds) > 1e-9 {
			t.Errorf("RecordHistogram call[%d] = %+v, want %+v", index, got[index], want[index])
		}
	}
}

// TestObserveMiddlewareRecordsOperationAndWaitHistograms checks WaitMeter
// injection, duration excluding wait, both histograms and binding refusals
// through a real speed operation route.
func TestObserveMiddlewareRecordsOperationAndWaitHistograms(t *testing.T) {
	cases := []struct {
		name             string
		method           string
		route            string
		requestPath      string
		operation        string
		elapsed          time.Duration
		wait             time.Duration
		status           int
		zeroStatusWriter bool
		wantEventsWait   bool
		wantDuration     float64
		wantWait         float64
	}{
		{
			name:   "observe changes excludes wait from duration",
			method: http.MethodGet, route: observeChangesPath,
			requestPath: observeChangesPath + "?project=acme/app",
			operation:   "observe.changes", elapsed: 1500 * time.Millisecond,
			wait: 500 * time.Millisecond, status: http.StatusCreated,
			wantEventsWait: true, wantDuration: 1.0, wantWait: 0.5,
		},
		{
			name:   "train segment records ordinary duration without events wait",
			method: http.MethodGet, route: "/api/v1/trains/segments/:id",
			requestPath: "/api/v1/trains/segments/101?project=acme/app",
			operation:   "train.segment", elapsed: 2 * time.Second,
			wait: 250 * time.Millisecond, status: http.StatusOK,
			wantDuration: 1.75,
		},
		{
			name:   "observe train excludes wait without wait histogram",
			method: http.MethodGet, route: observeTrainsPath,
			requestPath: observeTrainsPath + "?project=acme/app",
			operation:   "observe.trains", elapsed: 300 * time.Millisecond,
			wait: 100 * time.Millisecond, status: http.StatusOK,
			wantDuration: 0.2,
		},
		{
			name:   "duration clamps to zero when wait exceeds elapsed",
			method: http.MethodGet, route: observeChangesPath,
			requestPath: observeChangesPath + "?project=acme/app",
			operation:   "observe.changes", elapsed: time.Second,
			wait: 2 * time.Second, status: http.StatusOK,
			wantEventsWait: true, wantDuration: 0, wantWait: 2,
		},
		{
			name:   "negative wait clamps to zero",
			method: http.MethodGet, route: observeChangesPath,
			requestPath: observeChangesPath + "?project=acme/app",
			operation:   "observe.changes", elapsed: 200 * time.Millisecond,
			wait: -100 * time.Millisecond, status: http.StatusOK,
			wantEventsWait: true, wantDuration: 0.2, wantWait: 0,
		},
		{
			name:   "zero status records as 200",
			method: http.MethodGet, route: observeChangesPath,
			requestPath: observeChangesPath + "?project=acme/app",
			operation:   "observe.changes", elapsed: 100 * time.Millisecond,
			status: http.StatusOK, zeroStatusWriter: true,
			wantEventsWait: true, wantDuration: 0.1, wantWait: 0,
		},
		{
			name:   "error status recorded",
			method: http.MethodGet, route: observeReportPath,
			requestPath: observeReportPath + "?project=acme/app",
			operation:   "observe.report", elapsed: 50 * time.Millisecond,
			status:       http.StatusServiceUnavailable,
			wantDuration: 0.05,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder, reader := metrics.NewWithMeterProvider(nil, nil)
			clock := newObserveMiddlewareTestClock()
			mw := newObserveMiddleware(middlewareOptions{
				Recorder:       recorder,
				Clock:          clock,
				ResolveProject: observeMiddlewareTestResolveProject("acme/app"),
			})
			statuses := []int{tc.status}
			if tc.status < 200 || tc.status >= 300 {
				statuses = []int{http.StatusOK, tc.status}
			}
			operation := newObserveMiddlewareTestOperation(tc.operation, tc.method, tc.route, statuses...)
			server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
				api.Use(mw)
				if tc.zeroStatusWriter {
					api.Use(speedhttp.Middleware{
						Name:  "observe-middleware-test-zero-status",
						Stage: speedhttp.StageGuard,
						Handler: func(c *gin.Context) {
							c.Writer = observeMiddlewareTestZeroStatusWriter{ResponseWriter: c.Writer}
							c.Next()
						},
					})
				}
				api.Route(operation.Method, operation.Path, operation.Handle(func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
					meter := metrics.WaitMeterFrom(ctx)
					if meter == nil {
						t.Error("handler context has no WaitMeter")
					} else if tc.wait != 0 {
						meter.AddWait(tc.wait)
					}
					clock.Advance(tc.elapsed)
					return speedhttp.EmptyReply(tc.status), nil
				}))
			})

			response := server.dispatch(t, tc.method, tc.requestPath)
			if response.Code != tc.status {
				t.Errorf("response status = %d, want %d", response.Code, tc.status)
			}
			if got := response.Header().Get("X-Original"); got != "keep" {
				t.Errorf("X-Original = %q, want keep", got)
			}

			histograms := reader.Histograms()
			duration := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
				"project":   "acme/app",
				"operation": tc.operation,
				"status":    strconv.Itoa(tc.status),
			})
			if duration.Count != 1 || math.Abs(duration.Sum-tc.wantDuration) > 1e-9 {
				t.Errorf("operation duration histogram = count %d sum %v, want count 1 sum %v",
					duration.Count, duration.Sum, tc.wantDuration)
			}
			if tc.wantEventsWait {
				wait := findObserveMiddlewareHistogram(t, histograms, metricsNameEventsWait, metrics.Labels{
					"project":   "acme/app",
					"operation": tc.operation,
				})
				if wait.Count != 1 || math.Abs(wait.Sum-tc.wantWait) > 1e-9 {
					t.Errorf("events wait histogram = count %d sum %v, want count 1 sum %v",
						wait.Count, wait.Sum, tc.wantWait)
				}
				if len(histograms) != 2 {
					t.Errorf("histograms = %d, want 2: %+v", len(histograms), histograms)
				}
				return
			}
			for _, histogram := range histograms {
				if histogram.Name == metricsNameEventsWait {
					t.Errorf("unexpected events wait histogram: %+v", histogram)
				}
			}
			if len(histograms) != 1 {
				t.Errorf("histograms = %d, want 1: %+v", len(histograms), histograms)
			}
		})
	}

	t.Run("binding refusal recorded once", func(t *testing.T) {
		recorder, reader := metrics.NewWithMeterProvider(nil, nil)
		counters := &observeMiddlewareTestCounters{}
		mw := newObserveMiddleware(middlewareOptions{
			Recorder:       recorder,
			Clock:          newObserveMiddlewareTestClock(),
			Counters:       counters,
			ResolveProject: observeMiddlewareTestResolveProject("acme/app"),
		})
		operation := speedhttp.NewReplyOperation[observeMiddlewareTestLimitInput](
			"observe.trains", http.MethodGet, "/api/v1/observe/trains/binding", "", "", nil,
			observeMiddlewareTestResponses(http.StatusNoContent),
		)
		called := false
		server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
			api.Use(mw)
			api.Route(operation.Method, operation.Path, operation.Handle(
				func(context.Context, observeMiddlewareTestLimitInput, *speedhttp.Meta) (speedhttp.Reply, error) {
					called = true
					return speedhttp.EmptyReply(http.StatusNoContent), nil
				},
			))
		})

		response := server.dispatch(t, http.MethodGet, "/api/v1/observe/trains/binding?limit=many&project=acme/app")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("binding refusal status = %d, want 400: %s", response.Code, response.Body.String())
		}
		if called {
			t.Error("handler ran despite the binding refusal")
		}
		histograms := reader.Histograms()
		duration := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
			"project":   "acme/app",
			"operation": "observe.trains",
			"status":    strconv.Itoa(http.StatusBadRequest),
		})
		if duration.Count != 1 || math.Abs(duration.Sum) > 1e-9 {
			t.Errorf("binding refusal duration = count %d sum %v, want count 1 sum 0", duration.Count, duration.Sum)
		}
		if len(histograms) != 1 {
			t.Errorf("histograms = %d, want 1: %+v", len(histograms), histograms)
		}
		requests := counters.snapshot()
		want := observeMiddlewareTestRequest{project: "acme/app", operation: "observe.trains", status: http.StatusBadRequest}
		if len(requests) != 1 || requests[0] != want {
			t.Errorf("counter requests = %+v, want [%+v]", requests, want)
		}
	})
}

// TestObserveMiddlewareProjectResolutionAndSkipRules checks explicit and
// session project resolution, ordering inside the session layer and skip rules.
func TestObserveMiddlewareProjectResolutionAndSkipRules(t *testing.T) {
	t.Run("project resolution precedence", func(t *testing.T) {
		const trainStatusPath = "/api/v1/trains/targets/:target/status"
		const trainStatusRequest = "/api/v1/trains/targets/main/status"
		cases := []struct {
			name             string
			operation        string
			route            string
			requestPath      string
			resolverProject  string
			resolverOK       bool
			projects         []string
			resolveErr       error
			wantProject      string
			wantRecord       bool
			wantResolveCalls int
		}{
			{
				name: "explicit query canonicalized", operation: "observe.trains", route: observeTrainsPath,
				requestPath:     observeTrainsPath + "?project=ACME/APP",
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/app"},
				wantProject: "acme/app", wantRecord: true, wantResolveCalls: 1,
			},
			{
				name: "explicit query wins over session on train status", operation: "train.status", route: trainStatusPath,
				requestPath:     trainStatusRequest + "?project=ACME/APP",
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/app"},
				wantProject: "acme/app", wantRecord: true, wantResolveCalls: 1,
			},
			{
				name: "session project fallback canonicalized on train status", operation: "train.status", route: trainStatusPath,
				requestPath:     trainStatusRequest,
				resolverProject: "ACME/SESSION", resolverOK: true, projects: []string{"acme/session"},
				wantProject: "acme/session", wantRecord: true, wantResolveCalls: 1,
			},
			{
				name: "observe operation ignores session project", operation: "observe.trains", route: observeTrainsPath,
				requestPath:     observeTrainsPath,
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/session"},
				wantRecord: false, wantResolveCalls: 0,
			},
			{
				name: "all projects scrape skips metrics", operation: "observe.metrics", route: observeMetricsPath,
				requestPath:     observeMetricsPath,
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/session"},
				wantRecord: false, wantResolveCalls: 0,
			},
			{
				name: "invalid explicit does not fall back to session", operation: "observe.trains", route: observeTrainsPath,
				requestPath:     observeTrainsPath + "?project=bad",
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/session"},
				wantRecord: false, wantResolveCalls: 0,
			},
			{
				name: "empty explicit does not fall back to session", operation: "observe.trains", route: observeTrainsPath,
				requestPath:     observeTrainsPath + "?project=",
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/session"},
				wantRecord: false, wantResolveCalls: 0,
			},
			{
				name: "unregistered explicit does not fall back to session", operation: "observe.trains", route: observeTrainsPath,
				requestPath:     observeTrainsPath + "?project=acme/ghost",
				resolverProject: "acme/session", resolverOK: true, projects: []string{"acme/session"},
				wantRecord: false, wantResolveCalls: 1,
			},
			{
				name: "resolver error skips with unchanged response", operation: "observe.trains", route: observeTrainsPath,
				requestPath: observeTrainsPath + "?project=acme/app",
				projects:    []string{"acme/app"}, resolveErr: apperr.New(apperr.ExternalUnavailable, "lookup failed"),
				wantRecord: false, wantResolveCalls: 1,
			},
			{
				name: "invalid session project skips", operation: "train.status", route: trainStatusPath,
				requestPath:     trainStatusRequest,
				resolverProject: "bad", resolverOK: true, projects: []string{"acme/app"},
				wantRecord: false, wantResolveCalls: 0,
			},
			{
				name: "unregistered session project skips", operation: "train.status", route: trainStatusPath,
				requestPath:     trainStatusRequest,
				resolverProject: "acme/ghost", resolverOK: true, projects: []string{"acme/app"},
				wantRecord: false, wantResolveCalls: 1,
			},
			{
				name: "missing project skips", operation: "train.status", route: trainStatusPath,
				requestPath:     trainStatusRequest,
				resolverProject: "", resolverOK: false, projects: []string{"acme/app"},
				wantRecord: false, wantResolveCalls: 0,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder, reader := metrics.NewWithMeterProvider(nil, nil)
				counters := &observeMiddlewareTestCounters{}
				resolveCalls := 0
				mw := newObserveMiddleware(middlewareOptions{
					Recorder: recorder,
					Clock:    newObserveMiddlewareTestClock(),
					Counters: counters,
					Project: func(context.Context) (string, bool) {
						return tc.resolverProject, tc.resolverOK
					},
					ResolveProject: func(_ context.Context, name string) (string, error) {
						resolveCalls++
						if tc.resolveErr != nil {
							return "", tc.resolveErr
						}
						for _, project := range tc.projects {
							if strings.EqualFold(project, name) {
								return project, nil
							}
						}
						return "", apperr.New(apperr.UnknownProject, "project is not registered")
					},
				})
				operation := newObserveMiddlewareTestOperation(tc.operation, http.MethodGet, tc.route, http.StatusOK)
				server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
					api.Use(mw)
					api.Route(operation.Method, operation.Path, operation.Handle(
						func(context.Context, struct{}, *speedhttp.Meta) (speedhttp.Reply, error) {
							return speedhttp.EmptyReply(http.StatusOK), nil
						},
					))
				})
				response := server.dispatch(t, http.MethodGet, tc.requestPath)
				if response.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", response.Code)
				}
				if resolveCalls != tc.wantResolveCalls {
					t.Errorf("resolver calls = %d, want %d", resolveCalls, tc.wantResolveCalls)
				}
				histograms := reader.Histograms()
				if !tc.wantRecord {
					if len(histograms) != 0 {
						t.Fatalf("histograms = %+v, want none without a valid registered project", histograms)
					}
					if requests := counters.snapshot(); len(requests) != 0 {
						t.Fatalf("counter requests = %+v, want none without a valid registered project", requests)
					}
					return
				}
				if len(histograms) != 1 {
					t.Fatalf("histograms = %+v, want one operation duration histogram", histograms)
				}
				if got := histograms[0].Labels["project"]; got != tc.wantProject {
					t.Errorf("project label = %q, want %q", got, tc.wantProject)
				}
				if strings.HasPrefix(tc.operation, "observe.") {
					requests := counters.snapshot()
					want := observeMiddlewareTestRequest{project: tc.wantProject, operation: tc.operation, status: http.StatusOK}
					if len(requests) != 1 || requests[0] != want {
						t.Errorf("counter requests = %+v, want [%+v]", requests, want)
					}
				}
			})
		}
	})

	t.Run("nil resolver skips recording", func(t *testing.T) {
		recorder, reader := metrics.NewWithMeterProvider(nil, nil)
		counters := &observeMiddlewareTestCounters{}
		mw := newObserveMiddleware(middlewareOptions{
			Recorder: recorder,
			Clock:    newObserveMiddlewareTestClock(),
			Counters: counters,
		})
		operation := newObserveMiddlewareTestOperation("observe.trains", http.MethodGet, observeTrainsPath, http.StatusOK)
		server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
			api.Use(mw)
			api.Route(operation.Method, operation.Path, operation.Handle(
				func(context.Context, struct{}, *speedhttp.Meta) (speedhttp.Reply, error) {
					return speedhttp.EmptyReply(http.StatusOK), nil
				},
			))
		})
		response := server.dispatch(t, http.MethodGet, observeTrainsPath+"?project=acme/app")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", response.Code)
		}
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Fatalf("histograms = %+v, want none without a project resolver", histograms)
		}
		if requests := counters.snapshot(); len(requests) != 0 {
			t.Fatalf("counter requests = %+v, want none without a project resolver", requests)
		}
	})

	t.Run("runs inside session context and resolves after handler", func(t *testing.T) {
		type holderKey struct{}
		type projectHolder struct {
			mu      sync.Mutex
			project string
		}
		setHolderProject := func(ctx context.Context, project string) {
			holder, _ := ctx.Value(holderKey{}).(*projectHolder)
			if holder == nil {
				t.Error("handler context has no outer project holder")
				return
			}
			holder.mu.Lock()
			holder.project = project
			holder.mu.Unlock()
		}
		readHolderProject := func(ctx context.Context) (string, bool) {
			holder, _ := ctx.Value(holderKey{}).(*projectHolder)
			if holder == nil {
				return "", false
			}
			holder.mu.Lock()
			defer holder.mu.Unlock()
			return holder.project, holder.project != ""
		}

		var mu sync.Mutex
		var order []string
		recordOrder := func(step string) {
			mu.Lock()
			order = append(order, step)
			mu.Unlock()
		}

		recorder, reader := metrics.NewWithMeterProvider(nil, nil)
		mw := newObserveMiddleware(middlewareOptions{
			Recorder: recorder,
			Clock:    newObserveMiddlewareTestClock(),
			Project: func(ctx context.Context) (string, bool) {
				recordOrder("resolver")
				return readHolderProject(ctx)
			},
			ResolveProject: observeMiddlewareTestResolveProject("acme/noted"),
		})
		if mw.Order <= 0 {
			t.Fatalf("middleware Order = %d, want > 0", mw.Order)
		}
		operation := newObserveMiddlewareTestOperation(
			"train.status", http.MethodGet, "/api/v1/trains/targets/:target/status", http.StatusOK,
		)
		server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
			api.Use(speedhttp.Middleware{
				Name:  "observe-middleware-test-session",
				Stage: speedhttp.StageObserve,
				Handler: func(c *gin.Context) {
					recordOrder("session-enter")
					holder := &projectHolder{}
					ctx := context.WithValue(c.Request.Context(), holderKey{}, holder)
					c.Request = c.Request.WithContext(ctx)
					c.Next()
				},
			})
			api.Use(mw)
			api.Route(operation.Method, operation.Path, operation.Handle(
				func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
					recordOrder("handler")
					setHolderProject(ctx, "acme/noted")
					return speedhttp.EmptyReply(http.StatusOK), nil
				},
			))
		})

		response := server.dispatch(t, http.MethodGet, "/api/v1/trains/targets/main/status")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", response.Code)
		}
		mu.Lock()
		gotOrder := append([]string(nil), order...)
		mu.Unlock()
		wantOrder := []string{"session-enter", "handler", "resolver"}
		if len(gotOrder) != len(wantOrder) {
			t.Fatalf("order = %v, want %v", gotOrder, wantOrder)
		}
		for i := range wantOrder {
			if gotOrder[i] != wantOrder[i] {
				t.Fatalf("order = %v, want %v", gotOrder, wantOrder)
			}
		}
		histograms := reader.Histograms()
		if len(histograms) != 1 || histograms[0].Labels["project"] != "acme/noted" {
			t.Fatalf("histograms = %+v, want project acme/noted", histograms)
		}
	})

	t.Run("skip rules and nil dependencies", func(t *testing.T) {
		cases := []struct {
			name              string
			method            string
			requestPath       string
			operationID       string
			operationMethod   string
			operationPath     string
			operationStatus   int
			registerOperation bool
			skipPath          func(string) bool
			wantStatus        int
			wantProbe         observeMiddlewareTestObservation
			handlerRuns       bool
			wantHandlerWait   bool
			recorderNil       bool
			countersNil       bool
		}{
			{
				name: "unmatched route", method: http.MethodGet,
				requestPath: "/api/v1/unknown?project=acme/app",
				wantStatus:  http.StatusNotFound,
				wantProbe:   observeMiddlewareTestObservation{waited: true},
			},
			{
				name: "unmatched method", method: http.MethodGet,
				requestPath:       "/api/v1/trains/submit?project=acme/app",
				operationID:       "train.submit",
				operationMethod:   http.MethodPost,
				operationPath:     "/api/v1/trains/submit",
				operationStatus:   http.StatusOK,
				registerOperation: true,
				wantStatus:        http.StatusMethodNotAllowed,
				wantProbe:         observeMiddlewareTestObservation{waited: true},
			},
			{
				name: "empty operation skipped", method: http.MethodGet,
				requestPath:       observeTrainsPath + "?project=acme/app",
				operationID:       "",
				operationMethod:   http.MethodGet,
				operationPath:     observeTrainsPath,
				operationStatus:   http.StatusOK,
				registerOperation: true,
				wantStatus:        http.StatusOK,
				wantProbe:         observeMiddlewareTestObservation{waited: true, ok: true},
				handlerRuns:       true, wantHandlerWait: true,
			},
			{
				name: "skip path predicate", method: http.MethodGet,
				requestPath:       observeTrainsPath + "?project=acme/app",
				operationID:       "observe.trains",
				operationMethod:   http.MethodGet,
				operationPath:     observeTrainsPath,
				operationStatus:   http.StatusOK,
				registerOperation: true,
				skipPath:          func(path string) bool { return path == observeTrainsPath },
				wantStatus:        http.StatusOK,
				wantProbe:         observeMiddlewareTestObservation{waited: false, id: "observe.trains", ok: true},
				handlerRuns:       true, wantHandlerWait: false,
			},
			{
				name: "nil recorder and counters", method: http.MethodGet,
				requestPath:       observeTrainsPath + "?project=acme/app",
				operationID:       "observe.trains",
				operationMethod:   http.MethodGet,
				operationPath:     observeTrainsPath,
				operationStatus:   http.StatusOK,
				registerOperation: true,
				wantStatus:        http.StatusOK,
				wantProbe:         observeMiddlewareTestObservation{waited: true, id: "observe.trains", ok: true},
				handlerRuns:       true, wantHandlerWait: true,
				recorderNil: true, countersNil: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder, reader := metrics.NewWithMeterProvider(nil, nil)
				counters := &observeMiddlewareTestCounters{}
				options := middlewareOptions{
					Recorder: recorder,
					Clock:    newObserveMiddlewareTestClock(),
					Counters: counters,
					SkipPath: tc.skipPath,
					ResolveProject: func(context.Context, string) (string, error) {
						t.Error("project resolver called for a skipped or excluded request")
						return "", apperr.New(apperr.UnknownProject, "project is not registered")
					},
				}
				if tc.recorderNil {
					options.Recorder = nil
				}
				if tc.countersNil {
					options.Counters = nil
				}
				mw := newObserveMiddleware(options)

				var probe observeMiddlewareTestObservation
				var handlerWait *bool
				server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
					api.Use(mw)
					api.Use(speedhttp.Middleware{
						Name:  "observe-middleware-test-probe",
						Stage: speedhttp.StageGuard,
						Handler: func(c *gin.Context) {
							c.Next()
							id, ok := speedhttp.OperationOf(c.Request.Context())
							probe = observeMiddlewareTestObservation{
								waited: metrics.WaitMeterFrom(c.Request.Context()) != nil,
								id:     id,
								ok:     ok,
							}
						},
					})
					if tc.registerOperation {
						operation := newObserveMiddlewareTestOperation(
							tc.operationID, tc.operationMethod, tc.operationPath, tc.operationStatus,
						)
						api.Route(operation.Method, operation.Path, operation.Handle(
							func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
								seen := metrics.WaitMeterFrom(ctx) != nil
								handlerWait = &seen
								return speedhttp.EmptyReply(tc.operationStatus), nil
							},
						))
					}
				})

				response := server.dispatch(t, tc.method, tc.requestPath)
				if response.Code != tc.wantStatus {
					t.Errorf("response status = %d, want %d", response.Code, tc.wantStatus)
				}
				if probe != tc.wantProbe {
					t.Errorf("probe = %+v, want %+v", probe, tc.wantProbe)
				}
				if tc.handlerRuns {
					if handlerWait == nil {
						t.Error("handler did not run")
					} else if *handlerWait != tc.wantHandlerWait {
						t.Errorf("handler saw WaitMeter = %v, want %v", *handlerWait, tc.wantHandlerWait)
					}
				} else if handlerWait != nil {
					t.Error("handler ran for a request that should not reach it")
				}
				if histograms := reader.Histograms(); len(histograms) != 0 {
					t.Errorf("histograms = %+v, want none", histograms)
				}
				if requests := counters.snapshot(); len(requests) != 0 {
					t.Errorf("counter requests = %+v, want none", requests)
				}
			})
		}
	})

	t.Run("default resolver without session context skips", func(t *testing.T) {
		recorder, reader := metrics.NewWithMeterProvider(nil, nil)
		resolveCalls := 0
		mw := newObserveMiddleware(middlewareOptions{
			Recorder: recorder,
			Clock:    newObserveMiddlewareTestClock(),
			ResolveProject: func(context.Context, string) (string, error) {
				resolveCalls++
				return "acme/app", nil
			},
		})
		operation := newObserveMiddlewareTestOperation("observe.trains", http.MethodGet, observeTrainsPath, http.StatusOK)
		server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
			api.Use(mw)
			api.Route(operation.Method, operation.Path, operation.Handle(
				func(context.Context, struct{}, *speedhttp.Meta) (speedhttp.Reply, error) {
					return speedhttp.EmptyReply(http.StatusOK), nil
				},
			))
		})
		response := server.dispatch(t, http.MethodGet, observeTrainsPath)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", response.Code)
		}
		if resolveCalls != 0 {
			t.Errorf("project resolver calls = %d, want 0 without explicit project or session context", resolveCalls)
		}
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Fatalf("histograms = %+v, want none without explicit project or session context", histograms)
		}
	})
}

// TestObserveMiddlewareOperationOfFiltering checks the operation-ID predicate:
// only train.* and observe.* operations are recorded, while WaitMeter injection
// still applies to every request that is not skipped.
func TestObserveMiddlewareOperationOfFiltering(t *testing.T) {
	recorder, reader := metrics.NewWithMeterProvider(nil, nil)
	spy := &observeMiddlewareTestRecorderSpy{delegate: recorder}
	counters := &observeMiddlewareTestCounters{}
	var resolveMu sync.Mutex
	resolveCalls := 0
	mw := newObserveMiddleware(middlewareOptions{
		Recorder: spy,
		Clock:    newObserveMiddlewareTestClock(),
		Counters: counters,
		SkipPath: func(path string) bool { return path == observeTrainsPath },
		ResolveProject: func(_ context.Context, name string) (string, error) {
			resolveMu.Lock()
			resolveCalls++
			resolveMu.Unlock()
			if strings.EqualFold(name, "acme/app") {
				return "acme/app", nil
			}
			return "", apperr.New(apperr.UnknownProject, "project is not registered")
		},
	})

	var mu sync.Mutex
	probes := map[string]observeMiddlewareTestObservation{}
	handlerSeen := map[string]observeMiddlewareTestObservation{}
	recordHandler := func(name string, status int) func(context.Context, struct{}, *speedhttp.Meta) (speedhttp.Reply, error) {
		return func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
			id, ok := speedhttp.OperationOf(ctx)
			observation := observeMiddlewareTestObservation{
				waited: metrics.WaitMeterFrom(ctx) != nil,
				id:     id,
				ok:     ok,
			}
			mu.Lock()
			handlerSeen[name] = observation
			mu.Unlock()
			return speedhttp.EmptyReply(status), nil
		}
	}

	server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
		api.Use(mw)
		api.Use(speedhttp.Middleware{
			Name:  "observe-middleware-test-probe",
			Stage: speedhttp.StageGuard,
			Handler: func(c *gin.Context) {
				c.Next()
				id, ok := speedhttp.OperationOf(c.Request.Context())
				observation := observeMiddlewareTestObservation{
					waited: metrics.WaitMeterFrom(c.Request.Context()) != nil,
					id:     id,
					ok:     ok,
				}
				mu.Lock()
				probes[c.GetHeader("X-Case")] = observation
				mu.Unlock()
			},
		})
		register := func(id, method, path string, status int, name string) {
			operation := newObserveMiddlewareTestOperation(id, method, path, status)
			api.Route(operation.Method, operation.Path, operation.Handle(recordHandler(name, status)))
		}
		register("observe.trains", http.MethodGet, observeTrainsPath, http.StatusOK, "skip")
		register("observe.report", http.MethodGet, observeReportPath, http.StatusOK, "control")
		register("train.segment", http.MethodGet, "/api/v1/trains/segments/:id", http.StatusOK, "segment")
		register("session.register", http.MethodPost, "/api/v1/session/register", http.StatusNoContent, "session")
		register("notify.list", http.MethodGet, "/api/v1/notify/list", http.StatusNoContent, "notify")
		register("reconcile.list", http.MethodGet, "/api/v1/reconcile/list", http.StatusNoContent, "reconcile")
		register("ledger.record", http.MethodPost, "/api/v1/ledger/record", http.StatusNoContent, "ledger")
		register("", http.MethodGet, "/api/v1/trains/empty-id", http.StatusNoContent, "empty")
		register("train.submit", http.MethodPost, "/api/v1/trains/submit", http.StatusOK, "submit")
		api.Route(http.MethodGet, "/api/v1/plain", func(c *gin.Context) {
			id, ok := speedhttp.OperationOf(c.Request.Context())
			observation := observeMiddlewareTestObservation{
				waited: metrics.WaitMeterFrom(c.Request.Context()) != nil,
				id:     id,
				ok:     ok,
			}
			mu.Lock()
			handlerSeen["plain"] = observation
			mu.Unlock()
			c.Status(http.StatusNoContent)
		})
	})

	cases := []struct {
		name          string
		method        string
		path          string
		wantStatus    int
		wantProbe     observeMiddlewareTestObservation
		handlerName   string
		wantHandler   observeMiddlewareTestObservation
		expectHandler bool
	}{
		{
			name: "control observe report", method: http.MethodGet,
			path:        observeReportPath + "?project=acme/app",
			wantStatus:  http.StatusOK,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "observe.report", ok: true},
			handlerName: "control", wantHandler: observeMiddlewareTestObservation{waited: true, id: "observe.report", ok: true}, expectHandler: true,
		},
		{
			name: "train segment", method: http.MethodGet,
			path:        "/api/v1/trains/segments/101?project=acme/app",
			wantStatus:  http.StatusOK,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "train.segment", ok: true},
			handlerName: "segment", wantHandler: observeMiddlewareTestObservation{waited: true, id: "train.segment", ok: true}, expectHandler: true,
		},
		{
			name: "session operation", method: http.MethodPost,
			path:        "/api/v1/session/register?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "session.register", ok: true},
			handlerName: "session", wantHandler: observeMiddlewareTestObservation{waited: true, id: "session.register", ok: true}, expectHandler: true,
		},
		{
			name: "notify operation", method: http.MethodGet,
			path:        "/api/v1/notify/list?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "notify.list", ok: true},
			handlerName: "notify", wantHandler: observeMiddlewareTestObservation{waited: true, id: "notify.list", ok: true}, expectHandler: true,
		},
		{
			name: "reconcile operation", method: http.MethodGet,
			path:        "/api/v1/reconcile/list?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "reconcile.list", ok: true},
			handlerName: "reconcile", wantHandler: observeMiddlewareTestObservation{waited: true, id: "reconcile.list", ok: true}, expectHandler: true,
		},
		{
			name: "ledger operation", method: http.MethodPost,
			path:        "/api/v1/ledger/record?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "ledger.record", ok: true},
			handlerName: "ledger", wantHandler: observeMiddlewareTestObservation{waited: true, id: "ledger.record", ok: true}, expectHandler: true,
		},
		{
			name: "empty operation id", method: http.MethodGet,
			path:        "/api/v1/trains/empty-id?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "", ok: true},
			handlerName: "empty", wantHandler: observeMiddlewareTestObservation{waited: true, id: "", ok: true}, expectHandler: true,
		},
		{
			name: "plain route", method: http.MethodGet,
			path:        "/api/v1/plain?project=acme/app",
			wantStatus:  http.StatusNoContent,
			wantProbe:   observeMiddlewareTestObservation{waited: true, id: "", ok: false},
			handlerName: "plain", wantHandler: observeMiddlewareTestObservation{waited: true, id: "", ok: false}, expectHandler: true,
		},
		{
			name: "unmatched route", method: http.MethodGet,
			path:       "/api/v1/unknown?project=acme/app",
			wantStatus: http.StatusNotFound,
			wantProbe:  observeMiddlewareTestObservation{waited: true, id: "", ok: false},
		},
		{
			name: "method mismatch", method: http.MethodGet,
			path:       "/api/v1/trains/submit?project=acme/app",
			wantStatus: http.StatusMethodNotAllowed,
			wantProbe:  observeMiddlewareTestObservation{waited: true, id: "", ok: false},
		},
		{
			name: "skip path", method: http.MethodGet,
			path:        observeTrainsPath + "?project=acme/app",
			wantStatus:  http.StatusOK,
			wantProbe:   observeMiddlewareTestObservation{waited: false, id: "observe.trains", ok: true},
			handlerName: "skip", wantHandler: observeMiddlewareTestObservation{waited: false, id: "observe.trains", ok: true}, expectHandler: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := server.dispatch(t, tc.method, tc.path, map[string]string{"X-Case": tc.name})
			if response.Code != tc.wantStatus {
				t.Errorf("response status = %d, want %d", response.Code, tc.wantStatus)
			}
			mu.Lock()
			probe, probed := probes[tc.name]
			seen, handlerSeenOK := handlerSeen[tc.handlerName]
			mu.Unlock()
			if !probed || probe != tc.wantProbe {
				t.Errorf("probe = %+v (present %v), want %+v", probe, probed, tc.wantProbe)
			}
			if tc.expectHandler && (!handlerSeenOK || seen != tc.wantHandler) {
				t.Errorf("handler %q saw %+v (present %v), want %+v", tc.handlerName, seen, handlerSeenOK, tc.wantHandler)
			}
		})
	}

	mu.Lock()
	_, submitRan := handlerSeen["submit"]
	mu.Unlock()
	if submitRan {
		t.Error("method mismatch ran the operation handler")
	}
	histograms := reader.Histograms()
	duration := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "observe.report",
		"status":    strconv.Itoa(http.StatusOK),
	})
	if duration.Count != 1 || math.Abs(duration.Sum) > 1e-9 {
		t.Errorf("control duration = count %d sum %v, want count 1 sum 0", duration.Count, duration.Sum)
	}
	segmentDuration := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "train.segment",
		"status":    strconv.Itoa(http.StatusOK),
	})
	if segmentDuration.Count != 1 || math.Abs(segmentDuration.Sum) > 1e-9 {
		t.Errorf("train.segment duration = count %d sum %v, want count 1 sum 0", segmentDuration.Count, segmentDuration.Sum)
	}
	for _, histogram := range histograms {
		if histogram.Name == metricsNameEventsWait {
			t.Errorf("unexpected events wait histogram: %+v", histogram)
		}
	}
	if len(histograms) != 2 {
		t.Errorf("histograms = %d, want the observe.report and train.segment controls: %+v", len(histograms), histograms)
	}
	requireObserveMiddlewareHistogramCalls(t, spy.snapshot(),
		observeMiddlewareTestHistogramCall{
			name: metricsNameOperationDuration,
			labels: metrics.Labels{
				"project":   "acme/app",
				"operation": "observe.report",
				"status":    strconv.Itoa(http.StatusOK),
			},
			seconds: 0,
		},
		observeMiddlewareTestHistogramCall{
			name: metricsNameOperationDuration,
			labels: metrics.Labels{
				"project":   "acme/app",
				"operation": "train.segment",
				"status":    strconv.Itoa(http.StatusOK),
			},
			seconds: 0,
		},
	)
	requests := counters.snapshot()
	wantRequests := []observeMiddlewareTestRequest{{
		project:   "acme/app",
		operation: "observe.report",
		status:    http.StatusOK,
	}}
	if len(requests) != len(wantRequests) || requests[0] != wantRequests[0] {
		t.Errorf("counter requests = %+v, want %+v", requests, wantRequests)
	}
	resolveMu.Lock()
	callCount := resolveCalls
	resolveMu.Unlock()
	if callCount != 2 {
		t.Errorf("project resolver calls = %d, want 2 for the recorded observe.report and train.segment requests", callCount)
	}
}

// TestObserveMiddlewareReplayAccounting checks that a replayed request counts
// its target operation once while the outer replay route is not recorded.
func TestObserveMiddlewareReplayAccounting(t *testing.T) {
	recorder, reader := metrics.NewWithMeterProvider(nil, nil)
	spy := &observeMiddlewareTestRecorderSpy{delegate: recorder}
	counters := &observeMiddlewareTestCounters{}
	mw := newObserveMiddleware(middlewareOptions{
		Recorder:       spy,
		Clock:          newObserveMiddlewareTestClock(),
		Counters:       counters,
		ResolveProject: observeMiddlewareTestResolveProject("acme/app"),
	})

	type replayResult struct {
		err    error
		status int
	}
	var mu sync.Mutex
	outerSeen := map[string]observeMiddlewareTestObservation{}
	targetSeen := []observeMiddlewareTestObservation{}
	results := map[string]replayResult{}
	var server *observeMiddlewareTestServer

	targetOperation := newObserveMiddlewareTestOperation(
		"train.status", http.MethodGet, "/api/v1/trains/targets/:target/status", http.StatusOK,
	)
	guardOuter := newObserveMiddlewareTestOperation(
		"session.register", http.MethodPost, "/api/v1/session/register", http.StatusNoContent,
	)
	server = newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
		api.Use(mw)
		api.Route(targetOperation.Method, targetOperation.Path, targetOperation.Handle(
			func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
				id, ok := speedhttp.OperationOf(ctx)
				observation := observeMiddlewareTestObservation{
					waited: metrics.WaitMeterFrom(ctx) != nil,
					id:     id,
					ok:     ok,
				}
				mu.Lock()
				targetSeen = append(targetSeen, observation)
				mu.Unlock()
				return speedhttp.EmptyReply(http.StatusOK), nil
			},
		))
		api.Route(guardOuter.Method, guardOuter.Path, guardOuter.Handle(
			func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
				id, ok := speedhttp.OperationOf(ctx)
				observation := observeMiddlewareTestObservation{
					waited: metrics.WaitMeterFrom(ctx) != nil,
					id:     id,
					ok:     ok,
				}
				request := httptest.NewRequest(http.MethodGet, "/api/v1/trains/targets/main/status?project=acme/app", nil)
				response := httptest.NewRecorder()
				err := server.dispatcher.Dispatch(ctx, "api", response, request)
				mu.Lock()
				outerSeen["guard"] = observation
				results["guard"] = replayResult{err: err, status: response.Code}
				mu.Unlock()
				return speedhttp.EmptyReply(http.StatusNoContent), nil
			},
		))
		api.Route(http.MethodGet, "/api/v1/mcp/events/subscribe", func(c *gin.Context) {
			id, ok := speedhttp.OperationOf(c.Request.Context())
			observation := observeMiddlewareTestObservation{
				waited: metrics.WaitMeterFrom(c.Request.Context()) != nil,
				id:     id,
				ok:     ok,
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/trains/targets/main/status?project=acme/app", nil)
			response := httptest.NewRecorder()
			err := server.dispatcher.Dispatch(c.Request.Context(), "api", response, request)
			mu.Lock()
			outerSeen["mcp"] = observation
			results["mcp"] = replayResult{err: err, status: response.Code}
			mu.Unlock()
			c.Status(http.StatusNoContent)
		})
	})

	guardResponse := server.dispatch(t, http.MethodPost, "/api/v1/session/register?project=acme/app")
	if guardResponse.Code != http.StatusNoContent {
		t.Errorf("guard outer status = %d, want 204", guardResponse.Code)
	}
	mcpResponse := server.dispatch(t, http.MethodGet, "/api/v1/mcp/events/subscribe?project=acme/app")
	if mcpResponse.Code != http.StatusNoContent {
		t.Errorf("mcp outer status = %d, want 204", mcpResponse.Code)
	}

	mu.Lock()
	gotTargets := append([]observeMiddlewareTestObservation(nil), targetSeen...)
	gotOuter := maps.Clone(outerSeen)
	gotResults := maps.Clone(results)
	mu.Unlock()
	if len(gotTargets) != 2 {
		t.Fatalf("target handler calls = %+v, want 2", gotTargets)
	}
	for index, observation := range gotTargets {
		want := observeMiddlewareTestObservation{waited: true, id: "train.status", ok: true}
		if observation != want {
			t.Errorf("target handler call %d = %+v, want %+v", index, observation, want)
		}
	}
	wantOuter := map[string]observeMiddlewareTestObservation{
		"guard": {waited: true, id: "session.register", ok: true},
		"mcp":   {waited: true, id: "", ok: false},
	}
	if !maps.Equal(gotOuter, wantOuter) {
		t.Errorf("outer observations = %+v, want %+v", gotOuter, wantOuter)
	}
	for name, result := range gotResults {
		if result.err != nil || result.status != http.StatusOK {
			t.Errorf("replay %s result = %+v, want status 200 and no error", name, result)
		}
	}

	histograms := reader.Histograms()
	duration := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "train.status",
		"status":    strconv.Itoa(http.StatusOK),
	})
	if duration.Count != 2 || math.Abs(duration.Sum) > 1e-9 {
		t.Errorf("train.status duration = count %d sum %v, want count 2 sum 0", duration.Count, duration.Sum)
	}
	if len(histograms) != 1 {
		t.Errorf("histograms = %d, want only train.status: %+v", len(histograms), histograms)
	}
	trainStatusLabels := metrics.Labels{
		"project":   "acme/app",
		"operation": "train.status",
		"status":    strconv.Itoa(http.StatusOK),
	}
	requireObserveMiddlewareHistogramCalls(t, spy.snapshot(),
		observeMiddlewareTestHistogramCall{name: metricsNameOperationDuration, labels: trainStatusLabels},
		observeMiddlewareTestHistogramCall{name: metricsNameOperationDuration, labels: trainStatusLabels},
	)
	if requests := counters.snapshot(); len(requests) != 0 {
		t.Errorf("counter requests = %+v, want none", requests)
	}
}

// TestObserveMiddlewareCountersOnlyObserveOperations checks observe request
// counters and that train operations and invalid projects are not counted.
func TestObserveMiddlewareCountersOnlyObserveOperations(t *testing.T) {
	recorder, reader := metrics.NewWithMeterProvider(nil, nil)
	counters := &observeMiddlewareTestCounters{}
	mw := newObserveMiddleware(middlewareOptions{
		Recorder:       recorder,
		Clock:          newObserveMiddlewareTestClock(),
		Counters:       counters,
		ResolveProject: observeMiddlewareTestResolveProject("acme/app"),
	})
	var handlerWaitCount int
	var mu sync.Mutex
	recordHandler := func(status int) func(context.Context, struct{}, *speedhttp.Meta) (speedhttp.Reply, error) {
		return func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
			if metrics.WaitMeterFrom(ctx) != nil {
				mu.Lock()
				handlerWaitCount++
				mu.Unlock()
			}
			return speedhttp.EmptyReply(status), nil
		}
	}
	server := newObserveMiddlewareTestServer(t, func(api speedhttp.Endpoint) {
		api.Use(mw)
		trains := newObserveMiddlewareTestOperation("observe.trains", http.MethodGet, observeTrainsPath, http.StatusOK)
		report := newObserveMiddlewareTestOperation(
			"observe.report", http.MethodGet, observeReportPath, http.StatusOK, http.StatusUnprocessableEntity,
		)
		submit := newObserveMiddlewareTestOperation("train.submit", http.MethodPost, "/api/v1/trains/submit", http.StatusOK)
		segment := newObserveMiddlewareTestOperation(
			"train.segment", http.MethodGet, "/api/v1/trains/segments/:id", http.StatusOK,
		)
		api.Route(trains.Method, trains.Path, trains.Handle(recordHandler(http.StatusOK)))
		api.Route(report.Method, report.Path, report.Handle(recordHandler(http.StatusUnprocessableEntity)))
		api.Route(submit.Method, submit.Path, submit.Handle(recordHandler(http.StatusOK)))
		api.Route(segment.Method, segment.Path, segment.Handle(recordHandler(http.StatusOK)))
	})

	requests := []struct {
		method, path string
		wantStatus   int
	}{
		{http.MethodGet, observeTrainsPath + "?project=acme/app", http.StatusOK},
		{http.MethodGet, observeReportPath + "?project=acme/app", http.StatusUnprocessableEntity},
		{http.MethodPost, "/api/v1/trains/submit?project=acme/app", http.StatusOK},
		{http.MethodGet, "/api/v1/trains/segments/101?project=acme/app", http.StatusOK},
		{http.MethodGet, observeTrainsPath + "?project=bad", http.StatusOK},
		{http.MethodGet, observeTrainsPath, http.StatusOK},
		{http.MethodGet, observeTrainsPath + "?project=acme/app", http.StatusOK},
	}
	for _, request := range requests {
		response := server.dispatch(t, request.method, request.path)
		if response.Code != request.wantStatus {
			t.Errorf("%s %s status = %d, want %d", request.method, request.path, response.Code, request.wantStatus)
		}
	}

	got := counters.snapshot()
	want := []observeMiddlewareTestRequest{
		{project: "acme/app", operation: "observe.trains", status: http.StatusOK},
		{project: "acme/app", operation: "observe.report", status: http.StatusUnprocessableEntity},
		{project: "acme/app", operation: "observe.trains", status: http.StatusOK},
	}
	if len(got) != len(want) {
		t.Fatalf("counter requests = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("counter request[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	mu.Lock()
	seenWait := handlerWaitCount
	mu.Unlock()
	if seenWait != len(requests) {
		t.Errorf("handlers saw WaitMeter %d times, want %d", seenWait, len(requests))
	}

	histograms := reader.Histograms()
	assertDuration := func(operation string, status int, wantCount uint64) {
		t.Helper()
		histogram := findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
			"project":   "acme/app",
			"operation": operation,
			"status":    strconv.Itoa(status),
		})
		if histogram.Count != wantCount || math.Abs(histogram.Sum) > 1e-9 {
			t.Errorf("%s status %d duration = count %d sum %v, want count %d sum 0",
				operation, status, histogram.Count, histogram.Sum, wantCount)
		}
	}
	assertDuration("observe.trains", http.StatusOK, 2)
	assertDuration("observe.report", http.StatusUnprocessableEntity, 1)
	assertDuration("train.submit", http.StatusOK, 1)
	assertDuration("train.segment", http.StatusOK, 1)
	for _, histogram := range histograms {
		if histogram.Name == metricsNameEventsWait {
			t.Errorf("unexpected events wait histogram: %+v", histogram)
		}
	}
	if len(histograms) != 4 {
		t.Errorf("histograms = %d, want 4: %+v", len(histograms), histograms)
	}
}

// TestObserveMiddlewareRegistersOnAPIEndpoint checks module Init registers one
// observe middleware on the api endpoint only and records through a real speed
// endpoint.
func TestObserveMiddlewareRegistersOnAPIEndpoint(t *testing.T) {
	router, api := observeModuleTestNewRouter()
	opsEndpoint := &observeModuleTestEndpoint{}
	router.endpoints["ops"] = opsEndpoint

	reg := core.New()
	supply := func(name string, token, instance any) {
		reg.Register(core.Module{Name: name, Provides: []core.Provision{{Token: token}}})
		reg.Supply(instance, name)
	}
	supply("test-router", (*speedhttp.Router)(nil), router)
	manager := &observeModuleTestManager{
		resolve: func(context.Context, string) (*train.Service, error) {
			return nil, apperr.New(apperr.UnknownProject, "project is not registered")
		},
	}
	supply("test-train", (*train.ManagerService)(nil), manager)
	supply("test-external", (*external.Service)(nil), &observeModuleTestExternal{
		projects: []external.Project{{ID: 1, Name: "acme/app"}},
	})
	supply("test-db", (*db.Database)(nil), &observeModuleTestDatabase{handle: openProjectListerTestDB(t)})
	recorder, reader := observeMiddlewareTestSupplyMetrics(t, reg)

	clock := newObserveMiddlewareTestClock()
	desc := Module(Options{Enabled: true, Metrics: true, Clock: clock})
	instance, err := desc.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("New returned %T, want *module", instance)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if len(api.routes) != 5 {
		t.Fatalf("routes = %d, want 5: %+v", len(api.routes), api.routes)
	}
	mw := requireObserveMiddleware(t, api.uses)
	if len(opsEndpoint.uses) != 0 {
		t.Errorf("ops endpoint middleware = %#v, want none", opsEndpoint.uses)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("repeated Init: %v", err)
	}
	if len(api.uses) != 1 {
		t.Fatalf("middleware after repeated Init = %#v, want one", api.uses)
	}

	var segmentWaitMeter bool
	var mu sync.Mutex
	segmentOperation := newObserveMiddlewareTestOperation(
		"train.segment", http.MethodGet, "/api/v1/trains/segments/:id", http.StatusOK,
	)
	server := newObserveMiddlewareTestServer(t, func(endpoint speedhttp.Endpoint) {
		endpoint.Use(mw)
		for _, route := range api.routes {
			endpoint.Route(route.method, route.path, route.handlers...)
		}
		endpoint.Route(segmentOperation.Method, segmentOperation.Path, segmentOperation.Handle(
			func(ctx context.Context, _ struct{}, _ *speedhttp.Meta) (speedhttp.Reply, error) {
				mu.Lock()
				segmentWaitMeter = metrics.WaitMeterFrom(ctx) != nil
				mu.Unlock()
				return speedhttp.EmptyReply(http.StatusOK), nil
			},
		))
	})

	observeResponse := server.dispatch(t, http.MethodGet, observeTrainsPath+"?project=acme/app")
	if observeResponse.Code != http.StatusNotFound {
		t.Fatalf("observe trains status = %d, want 404: %s", observeResponse.Code, observeResponse.Body.String())
	}
	segmentResponse := server.dispatch(t, http.MethodGet, "/api/v1/trains/segments/101?project=acme/app")
	if segmentResponse.Code != http.StatusOK {
		t.Fatalf("train segment status = %d, want 200: %s", segmentResponse.Code, segmentResponse.Body.String())
	}
	mu.Lock()
	sawWaitMeter := segmentWaitMeter
	mu.Unlock()
	if !sawWaitMeter {
		t.Error("train segment handler has no WaitMeter")
	}

	histograms := reader.Histograms()
	findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "observe.trains",
		"status":    strconv.Itoa(http.StatusNotFound),
	})
	findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "train.segment",
		"status":    strconv.Itoa(http.StatusOK),
	})
	for _, histogram := range histograms {
		if histogram.Name == metricsNameEventsWait {
			t.Errorf("unexpected events wait histogram: %+v", histogram)
		}
	}
	if len(histograms) != 2 {
		t.Errorf("histograms = %d, want 2: %+v", len(histograms), histograms)
	}

	samples := m.counters.samples()
	if len(samples) != 1 {
		t.Fatalf("counter samples = %+v, want one observe request sample", samples)
	}
	if samples[0].Name != metricsNameObserveRequestsTotal ||
		samples[0].Labels["project"] != "acme/app" ||
		samples[0].Labels["operation"] != "observe.trains" ||
		samples[0].Labels["status"] != strconv.Itoa(http.StatusNotFound) ||
		samples[0].Value != 1 {
		t.Errorf("counter sample = %+v, want observe.trains 404 project acme/app value 1", samples[0])
	}
	if recorder == nil {
		t.Fatal("recorder unexpectedly nil")
	}
}

// TestObserveMiddlewareDefaultDisabledAndMetricsDisabledNotRegistered checks
// that default options and metrics=false register no middleware or meters.
func TestObserveMiddlewareDefaultDisabledAndMetricsDisabledNotRegistered(t *testing.T) {
	t.Run("default disabled", func(t *testing.T) {
		router, api := observeModuleTestNewRouter()
		reg := observeModuleTestRegistry(t, router)
		_, reader := observeMiddlewareTestSupplyMetrics(t, reg)
		provider := &observeOTelTestProvider{}
		observeModuleTestSupply(t, reg, "test-meter", (*observability.MeterProvider)(nil), provider)

		desc := Module(Options{})
		if _, err := desc.New(context.Background(), reg); err == nil {
			t.Fatal("New with default disabled options succeeded")
		} else {
			requireObserveAppErr(t, err, apperr.InvalidArgument)
		}
		if len(api.uses) != 0 || len(api.routes) != 0 {
			t.Errorf("api registration = %d middleware/%d routes, want none", len(api.uses), len(api.routes))
		}
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Errorf("histograms = %+v, want none", histograms)
		}
		provider.mu.Lock()
		meterNames := len(provider.meterNames)
		registerCalls := provider.registerCalls
		provider.mu.Unlock()
		if meterNames != 0 || registerCalls != 0 {
			t.Errorf("OTel touched with default disabled options: meters=%d register=%d", meterNames, registerCalls)
		}
	})

	t.Run("enabled metrics disabled", func(t *testing.T) {
		router, api := observeModuleTestNewRouter()
		reg := observeModuleTestRegistry(t, router)
		_, reader := observeMiddlewareTestSupplyMetrics(t, reg)
		provider := &observeOTelTestProvider{}
		observeModuleTestSupply(t, reg, "test-meter", (*observability.MeterProvider)(nil), provider)

		desc := Module(Options{Enabled: true})
		instance, err := desc.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		m, ok := instance.(*module)
		if !ok || m == nil {
			t.Fatalf("New returned %T, want *module", instance)
		}
		if err := desc.Init(context.Background(), reg, instance); err != nil {
			t.Fatalf("Init: %v", err)
		}
		if len(api.uses) != 0 {
			t.Errorf("middleware = %#v, want none when metrics are disabled", api.uses)
		}
		if len(api.routes) != 4 {
			t.Errorf("routes = %d, want 4: %+v", len(api.routes), api.routes)
		}
		if m.counters != nil {
			t.Errorf("counters = %#v, want nil when metrics are disabled", m.counters)
		}

		waitMeterInjected := false
		api.Route(http.MethodGet, "/api/v1/probe", func(c *gin.Context) {
			if metrics.WaitMeterFrom(c.Request.Context()) != nil {
				waitMeterInjected = true
			}
			c.Status(http.StatusNoContent)
		})
		engine := observeModuleTestEngine(t, api)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/probe?project=acme/app", nil))
		if response.Code != http.StatusNoContent {
			t.Errorf("probe status = %d, want 204", response.Code)
		}
		if waitMeterInjected {
			t.Error("WaitMeter was injected with metrics disabled")
		}
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Errorf("histograms = %+v, want none", histograms)
		}
		provider.mu.Lock()
		meterNames := len(provider.meterNames)
		registerCalls := provider.registerCalls
		provider.mu.Unlock()
		if meterNames != 0 || registerCalls != 0 {
			t.Errorf("OTel touched with metrics disabled: meters=%d register=%d", meterNames, registerCalls)
		}
	})
}
