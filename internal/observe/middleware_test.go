package observe

import (
	"context"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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

func observeMiddlewareTestOperations() map[routeKey]string {
	operations := observeRouteOperations(true)
	operations[routeKey{Method: http.MethodGet, Route: "/api/v1/trains/:target/events"}] = "train.events"
	operations[routeKey{Method: http.MethodPost, Route: "/api/v1/trains/submit"}] = "train.submit"
	operations[routeKey{Method: http.MethodGet, Route: "/api/v1/trains/:target/watch"}] = "train.watch"
	return operations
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

func observeMiddlewareTestEngine(t *testing.T, mw speedhttp.Middleware) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if mw.Handler != nil {
		engine.Use(mw.Handler)
	}
	return engine
}

func observeMiddlewareTestSupplyMetrics(t *testing.T, reg *core.Registry) (metrics.Recorder, metrics.Reader) {
	t.Helper()
	recorder, reader := metrics.NewWithMeterProvider(nil)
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

// TestObserveMiddlewareRecordsOperationAndWaitHistograms checks WaitMeter
// injection, duration excluding wait and the two recorded histograms.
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
			name:   "train events records wait",
			method: http.MethodGet, route: "/api/v1/trains/:target/events",
			requestPath: "/api/v1/trains/main/events?project=acme/app",
			operation:   "train.events", elapsed: 2 * time.Second,
			wait: 250 * time.Millisecond, status: http.StatusOK,
			wantEventsWait: true, wantDuration: 1.75, wantWait: 0.25,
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
			recorder, reader := metrics.NewWithMeterProvider(nil)
			clock := newObserveMiddlewareTestClock()
			mw := newObserveMiddleware(middlewareOptions{
				Operations: observeMiddlewareTestOperations(),
				Recorder:   recorder,
				Clock:      clock,
			})
			engine := observeMiddlewareTestEngine(t, mw)
			engine.Handle(tc.method, tc.route, func(c *gin.Context) {
				meter := metrics.WaitMeterFrom(c.Request.Context())
				if meter == nil {
					t.Error("handler context has no WaitMeter")
				} else if tc.wait != 0 {
					meter.AddWait(tc.wait)
				}
				clock.Advance(tc.elapsed)
				if tc.zeroStatusWriter {
					c.Writer = observeMiddlewareTestZeroStatusWriter{ResponseWriter: c.Writer}
				}
				c.Header("X-Original", "keep")
				c.String(tc.status, "response-body")
			})

			request := httptest.NewRequest(tc.method, tc.requestPath, nil)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Errorf("response status = %d, want %d", response.Code, tc.status)
			}
			if got := response.Header().Get("X-Original"); got != "keep" {
				t.Errorf("X-Original = %q, want keep", got)
			}
			if got := response.Body.String(); got != "response-body" {
				t.Errorf("response body = %q, want response-body", got)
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
}

// TestObserveMiddlewareProjectResolutionAndSkipRules checks explicit and
// session project resolution, ordering inside the session layer and skips.
func TestObserveMiddlewareProjectResolutionAndSkipRules(t *testing.T) {
	t.Run("project resolution precedence", func(t *testing.T) {
		cases := []struct {
			name            string
			requestPath     string
			resolverProject string
			resolverOK      bool
			wantProject     string
			wantRecord      bool
		}{
			{
				name: "explicit query wins", requestPath: observeTrainsPath + "?project=acme/explicit",
				resolverProject: "acme/session", resolverOK: true, wantProject: "acme/explicit", wantRecord: true,
			},
			{
				name: "session project fallback", requestPath: observeTrainsPath,
				resolverProject: "acme/session", resolverOK: true, wantProject: "acme/session", wantRecord: true,
			},
			{
				name: "invalid explicit falls back to session", requestPath: observeTrainsPath + "?project=bad",
				resolverProject: "acme/session", resolverOK: true, wantProject: "acme/session", wantRecord: true,
			},
			{
				name: "invalid session project skips", requestPath: observeTrainsPath + "?project=bad",
				resolverProject: "bad", resolverOK: true, wantRecord: false,
			},
			{
				name: "missing project skips", requestPath: observeTrainsPath,
				resolverProject: "", resolverOK: false, wantRecord: false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder, reader := metrics.NewWithMeterProvider(nil)
				mw := newObserveMiddleware(middlewareOptions{
					Operations: observeMiddlewareTestOperations(),
					Recorder:   recorder,
					Clock:      newObserveMiddlewareTestClock(),
					Project: func(context.Context) (string, bool) {
						return tc.resolverProject, tc.resolverOK
					},
				})
				engine := observeMiddlewareTestEngine(t, mw)
				engine.GET(observeTrainsPath, func(c *gin.Context) {
					c.Status(http.StatusOK)
				})
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tc.requestPath, nil))
				histograms := reader.Histograms()
				if !tc.wantRecord {
					if len(histograms) != 0 {
						t.Fatalf("histograms = %+v, want none without a valid project", histograms)
					}
					return
				}
				if len(histograms) != 1 {
					t.Fatalf("histograms = %+v, want one operation duration histogram", histograms)
				}
				if got := histograms[0].Labels["project"]; got != tc.wantProject {
					t.Errorf("project label = %q, want %q", got, tc.wantProject)
				}
			})
		}
	})

	t.Run("runs inside session context and resolves after handler", func(t *testing.T) {
		type holderKey struct{}
		type projectHolder struct {
			mu      sync.Mutex
			project string
		}
		setHolderProject := func(c *gin.Context, project string) {
			holder, _ := c.Request.Context().Value(holderKey{}).(*projectHolder)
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

		recorder, reader := metrics.NewWithMeterProvider(nil)
		mw := newObserveMiddleware(middlewareOptions{
			Operations: observeMiddlewareTestOperations(),
			Recorder:   recorder,
			Clock:      newObserveMiddlewareTestClock(),
			Project: func(ctx context.Context) (string, bool) {
				recordOrder("resolver")
				return readHolderProject(ctx)
			},
		})
		if mw.Order <= 0 {
			t.Fatalf("middleware Order = %d, want > 0", mw.Order)
		}

		gin.SetMode(gin.TestMode)
		engine := gin.New()
		engine.Use(func(c *gin.Context) {
			recordOrder("session-enter")
			holder := &projectHolder{}
			ctx := context.WithValue(c.Request.Context(), holderKey{}, holder)
			c.Request = c.Request.WithContext(ctx)
			c.Next()
		}, mw.Handler)
		engine.GET(observeTrainsPath, func(c *gin.Context) {
			recordOrder("handler")
			setHolderProject(c, "acme/noted")
			c.Status(http.StatusOK)
		})
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, observeTrainsPath, nil))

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
			name          string
			method        string
			route         string
			requestPath   string
			operations    map[routeKey]string
			skipPath      func(string) bool
			wantWaitMeter bool
			recorderNil   bool
			countersNil   bool
		}{
			{
				name: "unmatched route", method: http.MethodGet, route: "/api/v1/other",
				requestPath: "/api/v1/other?project=acme/app",
				operations:  observeMiddlewareTestOperations(),
			},
			{
				name: "unmatched method", method: http.MethodGet, route: "/api/v1/trains/submit",
				requestPath: "/api/v1/trains/submit?project=acme/app",
				operations: map[routeKey]string{
					{Method: http.MethodPost, Route: "/api/v1/trains/submit"}: "train.submit",
				},
			},
			{
				name: "watch operation skipped", method: http.MethodGet, route: "/api/v1/trains/:target/watch",
				requestPath: "/api/v1/trains/main/watch?project=acme/app",
				operations: map[routeKey]string{
					{Method: http.MethodGet, Route: "/api/v1/trains/:target/watch"}: "train.watch",
				},
			},
			{
				name: "empty operation skipped", method: http.MethodGet, route: observeTrainsPath,
				requestPath: observeTrainsPath + "?project=acme/app",
				operations:  map[routeKey]string{{Method: http.MethodGet, Route: observeTrainsPath}: ""},
			},
			{
				name: "skip path predicate", method: http.MethodGet, route: observeTrainsPath,
				requestPath: observeTrainsPath + "?project=acme/app",
				operations:  observeMiddlewareTestOperations(),
				skipPath: func(path string) bool {
					return path == observeTrainsPath
				},
			},
			{
				name: "nil recorder and counters", method: http.MethodGet, route: observeTrainsPath,
				requestPath:   observeTrainsPath + "?project=acme/app",
				operations:    observeMiddlewareTestOperations(),
				wantWaitMeter: true, recorderNil: true, countersNil: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder, reader := metrics.NewWithMeterProvider(nil)
				options := middlewareOptions{
					Operations: tc.operations,
					Recorder:   recorder,
					Clock:      newObserveMiddlewareTestClock(),
					SkipPath:   tc.skipPath,
				}
				if tc.recorderNil {
					options.Recorder = nil
				}
				if tc.countersNil {
					options.Counters = nil
				}
				mw := newObserveMiddleware(options)
				engine := observeMiddlewareTestEngine(t, mw)
				waitMeterSeen := false
				engine.Handle(tc.method, tc.route, func(c *gin.Context) {
					waitMeterSeen = metrics.WaitMeterFrom(c.Request.Context()) != nil
					c.Header("X-Handler", "kept")
					c.String(http.StatusTeapot, "handler-body")
				})
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, httptest.NewRequest(tc.method, tc.requestPath, nil))
				if waitMeterSeen != tc.wantWaitMeter {
					t.Errorf("handler saw WaitMeter = %v, want %v", waitMeterSeen, tc.wantWaitMeter)
				}
				if response.Code != http.StatusTeapot || response.Header().Get("X-Handler") != "kept" || response.Body.String() != "handler-body" {
					t.Errorf("response = %d %q %q, want 418 kept handler-body",
						response.Code, response.Header().Get("X-Handler"), response.Body.String())
				}
				if histograms := reader.Histograms(); len(histograms) != 0 {
					t.Errorf("histograms = %+v, want none", histograms)
				}
			})
		}
	})

	t.Run("non-train module routes skip middleware", func(t *testing.T) {
		reg := core.New()
		reg.Register(core.Module{
			Name: train.ModuleName,
			Resources: []any{
				operationMapTestTrainOperations(),
				operationMapTestSpec(),
			},
		})
		for _, module := range operationMapTestForeignModules() {
			reg.Register(module)
		}
		operations := buildObserveOperationMap(true, reg)
		for _, key := range operationMapTestForeignRoutes() {
			if operation, ok := operations[key]; ok {
				t.Fatalf("foreign module route %v mapped to %q, want absent", key, operation)
			}
		}

		recorder, reader := metrics.NewWithMeterProvider(nil)
		counters := &observeMiddlewareTestCounters{}
		mw := newObserveMiddleware(middlewareOptions{
			Operations: operations,
			Recorder:   recorder,
			Clock:      newObserveMiddlewareTestClock(),
			Counters:   counters,
		})
		engine := observeMiddlewareTestEngine(t, mw)
		waitMeters := 0
		for _, key := range operationMapTestForeignRoutes() {
			engine.Handle(key.Method, key.Route, func(c *gin.Context) {
				if metrics.WaitMeterFrom(c.Request.Context()) != nil {
					waitMeters++
				}
				c.Status(http.StatusNoContent)
			})
		}
		for _, key := range operationMapTestForeignRoutes() {
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequest(key.Method, key.Route+"?project=acme/app", nil))
			if response.Code != http.StatusNoContent {
				t.Errorf("%s %s status = %d, want 204", key.Method, key.Route, response.Code)
			}
		}
		if waitMeters != 0 {
			t.Errorf("foreign module routes saw WaitMeter %d times, want 0", waitMeters)
		}
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Errorf("foreign module histograms = %+v, want none", histograms)
		}
		if requests := counters.snapshot(); len(requests) != 0 {
			t.Errorf("foreign module counter requests = %+v, want none", requests)
		}
	})

	t.Run("default resolver without session context skips", func(t *testing.T) {
		recorder, reader := metrics.NewWithMeterProvider(nil)
		mw := newObserveMiddleware(middlewareOptions{
			Operations: observeMiddlewareTestOperations(),
			Recorder:   recorder,
			Clock:      newObserveMiddlewareTestClock(),
		})
		engine := observeMiddlewareTestEngine(t, mw)
		engine.GET(observeTrainsPath, func(c *gin.Context) {
			c.Status(http.StatusOK)
		})
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, observeTrainsPath, nil))
		if histograms := reader.Histograms(); len(histograms) != 0 {
			t.Fatalf("histograms = %+v, want none without explicit project or session context", histograms)
		}
	})
}

// TestObserveMiddlewareCountersOnlyObserveOperations checks observe request
// counters and that train operations and invalid projects are not counted.
func TestObserveMiddlewareCountersOnlyObserveOperations(t *testing.T) {
	counters := &observeMiddlewareTestCounters{}
	mw := newObserveMiddleware(middlewareOptions{
		Operations: observeMiddlewareTestOperations(),
		Clock:      newObserveMiddlewareTestClock(),
		Counters:   counters,
	})
	engine := observeMiddlewareTestEngine(t, mw)
	engine.GET(observeTrainsPath, func(c *gin.Context) { c.Status(http.StatusOK) })
	engine.GET(observeReportPath, func(c *gin.Context) { c.Status(http.StatusUnprocessableEntity) })
	engine.POST("/api/v1/trains/submit", func(c *gin.Context) { c.Status(http.StatusOK) })
	engine.GET("/api/v1/trains/:target/events", func(c *gin.Context) { c.Status(http.StatusOK) })

	send := func(method, path string) {
		t.Helper()
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(method, path, nil))
	}
	send(http.MethodGet, observeTrainsPath+"?project=acme/app")
	send(http.MethodGet, observeReportPath+"?project=acme/app")
	send(http.MethodPost, "/api/v1/trains/submit?project=acme/app")
	send(http.MethodGet, "/api/v1/trains/main/events?project=acme/app")
	send(http.MethodGet, observeTrainsPath+"?project=bad")
	send(http.MethodGet, observeTrainsPath)
	send(http.MethodGet, observeTrainsPath+"?project=acme/app")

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
}

// TestObserveMiddlewareRegistersOnAPIEndpoint checks module Init registers one
// observe middleware on the api endpoint only and uses registry train routes.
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
	supply("test-external", (*external.Service)(nil), &observeModuleTestExternal{})
	supply("test-db", (*db.Database)(nil), &observeModuleTestDatabase{})
	recorder, reader := observeMiddlewareTestSupplyMetrics(t, reg)
	reg.Register(core.Module{
		Name: train.ModuleName,
		Resources: []any{
			operationMapTestTrainOperations(),
			operationMapTestSpec(),
		},
	})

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
	requireObserveMiddleware(t, api.uses)
	if len(opsEndpoint.uses) != 0 {
		t.Errorf("ops endpoint middleware = %#v, want none", opsEndpoint.uses)
	}
	if err := desc.Init(context.Background(), reg, instance); err != nil {
		t.Fatalf("repeated Init: %v", err)
	}
	if len(api.uses) != 1 {
		t.Fatalf("middleware after repeated Init = %#v, want one", api.uses)
	}

	var mu sync.Mutex
	api.Route(http.MethodGet, "/api/v1/trains/:target/events", func(c *gin.Context) {
		mu.Lock()
		recorded := metrics.WaitMeterFrom(c.Request.Context()) != nil
		mu.Unlock()
		if !recorded {
			t.Error("train route handler has no WaitMeter")
		}
		c.Status(http.StatusOK)
	})

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	for _, layer := range api.uses {
		engine.Use(layer.Handler)
	}
	for _, route := range api.routes {
		engine.Handle(route.method, route.path, route.handlers...)
	}

	observeResponse := httptest.NewRecorder()
	engine.ServeHTTP(observeResponse, httptest.NewRequest(http.MethodGet, observeTrainsPath+"?project=acme/app", nil))
	if observeResponse.Code != http.StatusNotFound {
		t.Fatalf("observe trains status = %d, want 404: %s", observeResponse.Code, observeResponse.Body.String())
	}
	trainResponse := httptest.NewRecorder()
	engine.ServeHTTP(trainResponse, httptest.NewRequest(http.MethodGet, "/api/v1/trains/main/events?project=acme/app", nil))
	if trainResponse.Code != http.StatusOK {
		t.Fatalf("train events status = %d, want 200: %s", trainResponse.Code, trainResponse.Body.String())
	}

	histograms := reader.Histograms()
	findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "observe.trains",
		"status":    strconv.Itoa(http.StatusNotFound),
	})
	findObserveMiddlewareHistogram(t, histograms, metricsNameOperationDuration, metrics.Labels{
		"project":   "acme/app",
		"operation": "train.events",
		"status":    strconv.Itoa(http.StatusOK),
	})
	findObserveMiddlewareHistogram(t, histograms, metricsNameEventsWait, metrics.Labels{
		"project":   "acme/app",
		"operation": "train.events",
	})
	if len(histograms) != 3 {
		t.Errorf("histograms = %d, want 3: %+v", len(histograms), histograms)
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
