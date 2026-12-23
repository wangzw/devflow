package observe

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/train"
)

type fakeManagerService struct {
	resolveCalls []string
	resolve      func(context.Context, string) (*train.Service, error)
}

func (m *fakeManagerService) Start(context.Context) error { return nil }
func (m *fakeManagerService) Stop(context.Context) error  { return nil }

func (m *fakeManagerService) Resolve(ctx context.Context, project string) (*train.Service, error) {
	m.resolveCalls = append(m.resolveCalls, project)
	if m.resolve != nil {
		return m.resolve(ctx, project)
	}
	return &train.Service{}, nil
}

func (m *fakeManagerService) SourceEvents(*gorm.DB, int64, int) ([]train.SourceEvent, error) {
	return []train.SourceEvent{}, nil
}

func (m *fakeManagerService) SourceBounds(*gorm.DB) (int64, int64, error) { return 0, 0, nil }

func (m *fakeManagerService) Subscribe() <-chan struct{} { return nil }

type fakeTrainServiceOps struct {
	svc *train.Service

	statusCalls []train.StatusRequest
	configCalls int
	reportCalls []train.ReportRequest
	eventsCalls []train.EventsQuery

	statusResp      train.StatusResponse
	statusCursor    int64
	configResp      train.ConfigResponse
	reportResp      train.ReportResponse
	reportAggregate train.ReportAggregate
	eventsResp      train.EventsPage

	statusErr error
	configErr error
	reportErr error
	eventsErr error
}

func (f *fakeTrainServiceOps) StatusWithCursor(_ context.Context, in train.StatusRequest) (train.StatusResponse, int64, error) {
	f.statusCalls = append(f.statusCalls, in)
	return f.statusResp, f.statusCursor, f.statusErr
}

func (f *fakeTrainServiceOps) Config(context.Context) (train.ConfigResponse, error) {
	f.configCalls++
	return f.configResp, f.configErr
}

func (f *fakeTrainServiceOps) Report(_ context.Context, in train.ReportRequest) (train.ReportResponse, error) {
	f.reportCalls = append(f.reportCalls, in)
	return f.reportResp, f.reportErr
}

func (f *fakeTrainServiceOps) ReportWithAggregate(_ context.Context, in train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error) {
	f.reportCalls = append(f.reportCalls, in)
	return f.reportResp, f.reportAggregate, f.reportErr
}

func (f *fakeTrainServiceOps) ReadEvents(_ context.Context, q train.EventsQuery) (train.EventsPage, error) {
	f.eventsCalls = append(f.eventsCalls, q)
	return f.eventsResp, f.eventsErr
}

func newTestTrainReader(manager train.ManagerService, ops *fakeTrainServiceOps) *managerTrainReader {
	return &managerTrainReader{
		manager: manager,
		opsFor: func(got *train.Service) trainServiceOps {
			ops.svc = got
			return ops
		},
	}
}

// TestManagerTrainReaderResolvesProjectAndClearsRequestProject checks the
// project argument reaches Resolve and requests clear Project before calling Service.
func TestManagerTrainReaderResolvesProjectAndClearsRequestProject(t *testing.T) {
	sentinel := &train.Service{}
	manager := &fakeManagerService{
		resolve: func(context.Context, string) (*train.Service, error) {
			return sentinel, nil
		},
	}
	ops := &fakeTrainServiceOps{
		statusResp:      train.StatusResponse{Target: "main"},
		statusCursor:    11,
		configResp:      train.ConfigResponse{Targets: []train.TargetConfig{{Name: "main", Source: "configured"}}},
		reportResp:      train.ReportResponse{Target: "main"},
		reportAggregate: train.ReportAggregate{LandedDurations: []int64{12}, VoidedByReason: map[string]int{"cancelled": 1}},
		eventsResp:      train.EventsPage{NextCursor: 12},
	}
	reader := newTestTrainReader(manager, ops)

	ctx := context.Background()
	status, cursor, err := reader.StatusWithCursor(ctx, "acme/app", "main")
	if err != nil || status.Target != "main" || cursor != 11 {
		t.Fatalf("StatusWithCursor = (%+v, %d, %v), want cursor 11", status, cursor, err)
	}
	cfg, err := reader.Config(ctx, "acme/app")
	if err != nil || len(cfg.Targets) != 1 || cfg.Targets[0].Name != "main" {
		t.Fatalf("Config = (%+v, %v), want one target", cfg, err)
	}
	report, err := reader.Report(ctx, "acme/app", train.ReportRequest{
		Target: "main", Since: "2026-01-01T00:00:00Z", Limit: "100", Project: "leaked/project",
	})
	if err != nil || report.Target != "main" {
		t.Fatalf("Report = (%+v, %v)", report, err)
	}
	aggregateReport, aggregate, err := reader.ReportWithAggregate(ctx, "acme/app", train.ReportRequest{
		Target: "main", Since: "2026-01-01T00:00:00Z", Limit: "100", Project: "leaked/project",
	})
	if err != nil || aggregateReport.Target != "main" || len(aggregate.LandedDurations) != 1 || aggregate.VoidedByReason["cancelled"] != 1 {
		t.Fatalf("ReportWithAggregate = (%+v, %+v, %v)", aggregateReport, aggregate, err)
	}
	since := int64(1)
	until := int64(20)
	events, err := reader.ReadEvents(ctx, "acme/app", train.EventsQuery{
		Target: "main", Since: &since, Wait: 2 * time.Second, Limit: 10, Until: &until,
	})
	if err != nil || events.NextCursor != 12 {
		t.Fatalf("ReadEvents = (%+v, %v)", events, err)
	}

	if len(manager.resolveCalls) != 5 {
		t.Fatalf("Resolve calls = %v, want 5", manager.resolveCalls)
	}
	for _, project := range manager.resolveCalls {
		if project != "acme/app" {
			t.Errorf("Resolve project = %q, want acme/app", project)
		}
	}
	if ops.svc != sentinel {
		t.Errorf("opsFor received service %p, want resolved %p", ops.svc, sentinel)
	}
	if len(ops.statusCalls) != 1 || ops.statusCalls[0].Target != "main" || ops.statusCalls[0].Project != "" {
		t.Errorf("Status requests = %+v, want target main and empty project", ops.statusCalls)
	}
	if ops.configCalls != 1 {
		t.Errorf("Config calls = %d, want 1", ops.configCalls)
	}
	if len(ops.reportCalls) != 2 {
		t.Fatalf("Report calls = %+v, want 2", ops.reportCalls)
	}
	for _, reportCall := range ops.reportCalls {
		if reportCall.Target != "main" || reportCall.Since != "2026-01-01T00:00:00Z" || reportCall.Limit != "100" || reportCall.Project != "" {
			t.Errorf("Report request = %+v, want fields preserved and project cleared", reportCall)
		}
	}
	if len(ops.eventsCalls) != 1 {
		t.Fatalf("ReadEvents calls = %+v, want 1", ops.eventsCalls)
	}
	eventsCall := ops.eventsCalls[0]
	if eventsCall.Target != "main" || eventsCall.Since == nil || *eventsCall.Since != 1 ||
		eventsCall.Wait != 2*time.Second || eventsCall.Limit != 10 ||
		eventsCall.Until == nil || *eventsCall.Until != 20 {
		t.Errorf("ReadEvents query = %+v, want fields preserved", eventsCall)
	}
}

// TestManagerTrainReaderMapsDownstreamErrorsToAppErr checks Resolve and Service
// errors are mapped to final-catalog apperr values without legacy leakage.
func TestManagerTrainReaderMapsDownstreamErrorsToAppErr(t *testing.T) {
	resolveCases := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		wantDetail string
	}{
		{
			name: "project not found",
			err: legacyProblemStub{
				status: 404, problemType: observeTestProblemPrefix + "not-found",
				title: "project not found", detail: "project acme/missing not found",
			},
			wantCode: apperr.UnknownProject, wantStatus: 404, wantDetail: "project acme/missing not found",
		},
		{
			name: "dependency unavailable",
			err: legacyProblemStub{
				status: 503, problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail: "train unavailable",
			},
			wantCode: apperr.ExternalUnavailable, wantStatus: 502, wantDetail: "train unavailable",
		},
		{
			name: "invalid request",
			err: legacyProblemStub{
				status: 400, problemType: observeTestProblemPrefix + "invalid-request",
				detail: "bad project",
			},
			wantCode: apperr.InvalidArgument, wantStatus: 400, wantDetail: "bad project",
		},
		{
			name: "stopping",
			err: legacyProblemStub{
				status: 503, problemType: observeTestProblemPrefix + "stopping",
				detail: "service stopping",
			},
			wantCode: apperr.Stopping, wantStatus: 503, wantDetail: "service stopping",
		},
		{
			name: "manager stopping detail",
			err: legacyProblemStub{
				status: 500, detail: "train is stopping",
			},
			wantCode: apperr.Stopping, wantStatus: 503, wantDetail: "train is stopping",
		},
		{
			name:     "plain error",
			err:      errors.New("boom Authorization: Bearer abc.def token=secret"),
			wantCode: apperr.Internal, wantStatus: 500,
		},
		{
			name:     "apperr preserved",
			err:      apperr.New(apperr.InvalidArgument, "explicit project required"),
			wantCode: apperr.InvalidArgument, wantStatus: 400, wantDetail: "explicit project required",
		},
	}
	for _, tc := range resolveCases {
		t.Run("resolve/"+tc.name, func(t *testing.T) {
			manager := &fakeManagerService{
				resolve: func(context.Context, string) (*train.Service, error) {
					return nil, tc.err
				},
			}
			reader := newTestTrainReader(manager, &fakeTrainServiceOps{})
			_, err := reader.Config(context.Background(), "acme/app")
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error = %T %v, want *apperr.Error", err, err)
			}
			problem := assertObserveError(t, appErr, tc.wantCode, tc.wantStatus)
			if tc.wantDetail != "" && appErr.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
			}
			for _, secret := range []string{"abc.def", "token=secret", "dependency-unavailable", "invalid-request", observeTestProblemPrefix} {
				if strings.Contains(appErr.Detail, secret) || strings.Contains(appErr.Error(), secret) ||
					strings.Contains(problem.Detail, secret) || strings.Contains(problem.Type, secret) {
					t.Errorf("mapped error leaked %q: %+v", secret, problem)
				}
			}
		})
	}

	opsCases := []struct {
		name       string
		call       func(*managerTrainReader) error
		ops        *fakeTrainServiceOps
		wantCode   apperr.Code
		wantStatus int
		wantDetail string
	}{
		{
			name: "status legacy not found",
			call: func(r *managerTrainReader) error {
				_, _, err := r.StatusWithCursor(context.Background(), "acme/app", "main")
				return err
			},
			ops: &fakeTrainServiceOps{statusErr: legacyProblemStub{
				status: 404, problemType: observeTestProblemPrefix + "not-found",
				title: "target not found", detail: "target main not found",
			}},
			wantCode: apperr.NotFound, wantStatus: 404, wantDetail: "target main not found",
		},
		{
			name: "config dependency unavailable",
			call: func(r *managerTrainReader) error {
				_, err := r.Config(context.Background(), "acme/app")
				return err
			},
			ops: &fakeTrainServiceOps{configErr: legacyProblemStub{
				status: 503, problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail: "train unavailable",
			}},
			wantCode: apperr.ExternalUnavailable, wantStatus: 502, wantDetail: "train unavailable",
		},
		{
			name: "report invalid request",
			call: func(r *managerTrainReader) error {
				_, err := r.Report(context.Background(), "acme/app", train.ReportRequest{Target: "main"})
				return err
			},
			ops: &fakeTrainServiceOps{reportErr: legacyProblemStub{
				status: 400, problemType: observeTestProblemPrefix + "invalid-request",
				detail: "target is not allowed",
			}},
			wantCode: apperr.InvalidArgument, wantStatus: 400, wantDetail: "target is not allowed",
		},
		{
			name: "report aggregate dependency unavailable",
			call: func(r *managerTrainReader) error {
				_, _, err := r.ReportWithAggregate(context.Background(), "acme/app", train.ReportRequest{Target: "main"})
				return err
			},
			ops: &fakeTrainServiceOps{reportErr: legacyProblemStub{
				status: 503, problemType: observeTestProblemPrefix + "dependency-unavailable",
				detail: "train unavailable",
			}},
			wantCode: apperr.ExternalUnavailable, wantStatus: 502, wantDetail: "train unavailable",
		},
		{
			name: "events stopping",
			call: func(r *managerTrainReader) error {
				_, err := r.ReadEvents(context.Background(), "acme/app", train.EventsQuery{Target: "main"})
				return err
			},
			ops: &fakeTrainServiceOps{eventsErr: legacyProblemStub{
				status: 503, problemType: observeTestProblemPrefix + "stopping",
				detail: "service stopping",
			}},
			wantCode: apperr.Stopping, wantStatus: 503, wantDetail: "service stopping",
		},
		{
			name: "apperr preserved",
			call: func(r *managerTrainReader) error {
				_, _, err := r.StatusWithCursor(context.Background(), "acme/app", "main")
				return err
			},
			ops:      &fakeTrainServiceOps{statusErr: apperr.New(apperr.NotFound, "target not found")},
			wantCode: apperr.NotFound, wantStatus: 404, wantDetail: "target not found",
		},
		{
			name: "plain error redacted",
			call: func(r *managerTrainReader) error {
				_, _, err := r.StatusWithCursor(context.Background(), "acme/app", "main")
				return err
			},
			ops:      &fakeTrainServiceOps{statusErr: errors.New("upstream token=secret failed")},
			wantCode: apperr.Internal, wantStatus: 500,
		},
	}
	for _, tc := range opsCases {
		t.Run("ops/"+tc.name, func(t *testing.T) {
			manager := &fakeManagerService{}
			reader := newTestTrainReader(manager, tc.ops)
			err := tc.call(reader)
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error = %T %v, want *apperr.Error", err, err)
			}
			problem := assertObserveError(t, appErr, tc.wantCode, tc.wantStatus)
			if tc.wantDetail != "" && appErr.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", appErr.Detail, tc.wantDetail)
			}
			for _, secret := range []string{"token=secret", "dependency-unavailable", "invalid-request", observeTestProblemPrefix} {
				if strings.Contains(appErr.Detail, secret) || strings.Contains(appErr.Error(), secret) ||
					strings.Contains(problem.Detail, secret) || strings.Contains(problem.Type, secret) {
					t.Errorf("mapped error leaked %q: %+v", secret, problem)
				}
			}
		})
	}

	t.Run("context cancellation overrides downstream internal", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		manager := &fakeManagerService{
			resolve: func(context.Context, string) (*train.Service, error) {
				return nil, legacyProblemStub{status: 500, detail: "internal server error"}
			},
		}
		reader := newTestTrainReader(manager, &fakeTrainServiceOps{})
		_, err := reader.Config(ctx, "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		if appErr.Detail != "request canceled" {
			t.Errorf("detail = %q, want request canceled", appErr.Detail)
		}
	})

	t.Run("context deadline from ops", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ops := &fakeTrainServiceOps{statusErr: legacyProblemStub{status: 500, detail: "internal server error"}}
		reader := newTestTrainReader(&fakeManagerService{}, ops)
		_, _, err := reader.StatusWithCursor(ctx, "acme/app", "main")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		if appErr.Detail != "request canceled" {
			t.Errorf("detail = %q, want request canceled", appErr.Detail)
		}
	})

	t.Run("nil manager", func(t *testing.T) {
		reader := newManagerTrainReader(nil)
		_, err := reader.Config(context.Background(), "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.Internal, 500)
	})
}

type projectListerTestDB struct {
	speeddb.Database
	handle *gorm.DB
}

func (d projectListerTestDB) DB() *gorm.DB { return d.handle }

type projectListerTestExternal struct {
	external.Service
	list func(*gorm.DB) ([]external.Project, error)
}

func (e projectListerTestExternal) List(tx *gorm.DB) ([]external.Project, error) {
	if e.list == nil {
		return nil, nil
	}
	return e.list(tx)
}

func openProjectListerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "observe.db")
	handle, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("gorm.Open: %v", err)
	}
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("handle.DB: %v", err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Errorf("closing pool: %v", err)
		}
	})
	return handle
}

// TestProjectListerReturnsSortedRegisteredProjects checks sorting, empty lists,
// db source copy semantics, and error mapping.
func TestProjectListerReturnsSortedRegisteredProjects(t *testing.T) {
	handle := openProjectListerTestDB(t)
	var listCalled bool
	input := []external.Project{
		{ID: 3, Name: "zeta/one"},
		{ID: 1, Name: "acme/two"},
		{ID: 2, Name: "acme/one"},
	}
	ext := projectListerTestExternal{list: func(tx *gorm.DB) ([]external.Project, error) {
		listCalled = true
		if tx == nil {
			t.Error("List received nil transaction")
		}
		return input, nil
	}}
	lister := newProjectLister(ext, projectListerTestDB{handle: handle})
	got, err := lister.List(context.Background())
	if err != nil {
		t.Fatalf("List error = %v", err)
	}
	if !listCalled {
		t.Fatal("external List was not called")
	}
	wantNames := []string{"acme/one", "acme/two", "zeta/one"}
	if len(got) != len(wantNames) {
		t.Fatalf("List = %+v, want %v", got, wantNames)
	}
	for i, name := range wantNames {
		if got[i].Name != name {
			t.Errorf("List[%d].Name = %q, want %q", i, got[i].Name, name)
		}
	}
	if input[0].Name != "zeta/one" || input[1].Name != "acme/two" || input[2].Name != "acme/one" {
		t.Errorf("input slice was mutated: %+v", input)
	}

	emptyLister := newProjectLister(projectListerTestExternal{}, projectListerTestDB{handle: handle})
	empty, err := emptyLister.List(context.Background())
	if err != nil {
		t.Fatalf("empty List error = %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("empty List = %+v, want len 0", empty)
	}

	t.Run("source list error maps external unavailable", func(t *testing.T) {
		errLister := newProjectLister(projectListerTestExternal{list: func(*gorm.DB) ([]external.Project, error) {
			return nil, errors.New("database unavailable token=secret")
		}}, projectListerTestDB{handle: handle})
		_, err := errLister.List(context.Background())
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		problem := assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		for _, text := range []string{appErr.Detail, appErr.Error(), problem.Detail} {
			if strings.Contains(text, "token=secret") {
				t.Errorf("output %q leaked secret", text)
			}
		}
	})

	t.Run("apperr from source list is preserved", func(t *testing.T) {
		errLister := newProjectLister(projectListerTestExternal{list: func(*gorm.DB) ([]external.Project, error) {
			return nil, apperr.New(apperr.ExternalUnavailable, "list backend down")
		}}, projectListerTestDB{handle: handle})
		_, err := errLister.List(context.Background())
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		if appErr.Detail != "list backend down" {
			t.Errorf("detail = %q, want list backend down", appErr.Detail)
		}
	})

	t.Run("db error maps internal", func(t *testing.T) {
		brokenHandle, err := gorm.Open(sqlite.Dialector(dbtx.DSN(filepath.Join(t.TempDir(), "broken.db"))), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatalf("gorm.Open: %v", err)
		}
		pool, err := brokenHandle.DB()
		if err != nil {
			t.Fatalf("handle.DB: %v", err)
		}
		if closeErr := pool.Close(); closeErr != nil {
			t.Fatalf("pool.Close: %v", closeErr)
		}
		broken := newProjectLister(projectListerTestExternal{}, projectListerTestDB{handle: brokenHandle})
		_, err = broken.List(context.Background())
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		if appErr.Code != apperr.Internal && appErr.Code != apperr.ExternalUnavailable {
			t.Errorf("code = %q, want internal or external-unavailable", appErr.Code)
		}
		if !finalCatalogCodes[appErr.Code] {
			t.Errorf("code %q is outside the final catalog", appErr.Code)
		}
	})

	t.Run("missing dependencies map internal", func(t *testing.T) {
		for _, lister := range []*externalProjectLister{
			newProjectLister(nil, projectListerTestDB{handle: handle}),
			newProjectLister(projectListerTestExternal{}, nil),
			newProjectLister(projectListerTestExternal{}, projectListerTestDB{}),
		} {
			_, err := lister.List(context.Background())
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error = %T %v, want *apperr.Error", err, err)
			}
			assertObserveError(t, appErr, apperr.Internal, 500)
		}
	})
}

type projectResolverTestExternal struct {
	external.Service
	find func(*gorm.DB, string) (external.Project, error)
}

func (e projectResolverTestExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	if e.find == nil {
		return external.Project{}, apperr.New(apperr.UnknownProject, "project is not registered")
	}
	return e.find(tx, name)
}

// TestRegisteredProjectResolver checks read-only canonical lookup, case
// folding, error mapping, malformed names and missing dependencies.
func TestRegisteredProjectResolver(t *testing.T) {
	handle := openProjectListerTestDB(t)
	resolver := newProjectResolver(projectResolverTestExternal{
		find: func(tx *gorm.DB, name string) (external.Project, error) {
			if tx == nil {
				t.Error("Find received nil transaction")
			}
			if name != "ACME/APP" {
				t.Errorf("Find name = %q, want ACME/APP", name)
			}
			return external.Project{ID: 7, Name: "acme/app"}, nil
		},
	}, projectListerTestDB{handle: handle})
	canonical, err := resolver.Resolve(context.Background(), "ACME/APP")
	if err != nil || canonical != "acme/app" {
		t.Fatalf("Resolve(ACME/APP) = (%q, %v), want acme/app", canonical, err)
	}

	t.Run("malformed name skips lookup", func(t *testing.T) {
		called := false
		resolver := newProjectResolver(projectResolverTestExternal{
			find: func(*gorm.DB, string) (external.Project, error) {
				called = true
				return external.Project{}, nil
			},
		}, projectListerTestDB{handle: handle})
		for _, name := range []string{"", "bad", "acme/", " acme/app ", "acme/app\n", "a/b/c"} {
			_, err := resolver.Resolve(context.Background(), name)
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("Resolve(%q) error = %T %v, want *apperr.Error", name, err, err)
			}
			assertObserveError(t, appErr, apperr.UnknownProject, 404)
		}
		if called {
			t.Error("Find called for malformed project names")
		}
	})

	t.Run("not found preserves unknown project", func(t *testing.T) {
		resolver := newProjectResolver(projectResolverTestExternal{
			find: func(*gorm.DB, string) (external.Project, error) {
				return external.Project{}, apperr.New(apperr.UnknownProject, "registered projects: acme/app")
			},
		}, projectListerTestDB{handle: handle})
		_, err := resolver.Resolve(context.Background(), "acme/missing")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.UnknownProject, 404)
		if appErr.Detail != "registered projects: acme/app" {
			t.Errorf("detail = %q, want registered projects list", appErr.Detail)
		}
	})

	t.Run("source failure maps external unavailable", func(t *testing.T) {
		resolver := newProjectResolver(projectResolverTestExternal{
			find: func(*gorm.DB, string) (external.Project, error) {
				return external.Project{}, errors.New("lookup backend down token=secret")
			},
		}, projectListerTestDB{handle: handle})
		_, err := resolver.Resolve(context.Background(), "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		problem := assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		for _, text := range []string{appErr.Detail, appErr.Error(), problem.Detail} {
			if strings.Contains(text, "token=secret") {
				t.Errorf("output %q leaked secret", text)
			}
		}
	})

	t.Run("source apperr external unavailable preserved", func(t *testing.T) {
		resolver := newProjectResolver(projectResolverTestExternal{
			find: func(*gorm.DB, string) (external.Project, error) {
				return external.Project{}, apperr.New(apperr.ExternalUnavailable, "lookup backend down")
			},
		}, projectListerTestDB{handle: handle})
		_, err := resolver.Resolve(context.Background(), "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.ExternalUnavailable, 502)
		if appErr.Detail != "lookup backend down" {
			t.Errorf("detail = %q, want lookup backend down", appErr.Detail)
		}
	})

	t.Run("invalid canonical name rejected", func(t *testing.T) {
		resolver := newProjectResolver(projectResolverTestExternal{
			find: func(*gorm.DB, string) (external.Project, error) {
				return external.Project{ID: 1, Name: " acme/app "}, nil
			},
		}, projectListerTestDB{handle: handle})
		_, err := resolver.Resolve(context.Background(), "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		assertObserveError(t, appErr, apperr.Internal, 500)
	})

	t.Run("db error maps internal or external unavailable", func(t *testing.T) {
		brokenHandle, err := gorm.Open(sqlite.Dialector(dbtx.DSN(filepath.Join(t.TempDir(), "broken.db"))), &gorm.Config{Logger: logger.Discard})
		if err != nil {
			t.Fatalf("gorm.Open: %v", err)
		}
		pool, err := brokenHandle.DB()
		if err != nil {
			t.Fatalf("handle.DB: %v", err)
		}
		if closeErr := pool.Close(); closeErr != nil {
			t.Fatalf("pool.Close: %v", closeErr)
		}
		broken := newProjectResolver(projectResolverTestExternal{}, projectListerTestDB{handle: brokenHandle})
		_, err = broken.Resolve(context.Background(), "acme/app")
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr == nil {
			t.Fatalf("error = %T %v, want *apperr.Error", err, err)
		}
		if appErr.Code != apperr.Internal && appErr.Code != apperr.ExternalUnavailable {
			t.Errorf("code = %q, want internal or external-unavailable", appErr.Code)
		}
		if !finalCatalogCodes[appErr.Code] {
			t.Errorf("code %q is outside the final catalog", appErr.Code)
		}
	})

	t.Run("missing dependencies map internal", func(t *testing.T) {
		resolvers := []*externalProjectResolver{
			newProjectResolver(nil, projectListerTestDB{handle: handle}),
			newProjectResolver(projectResolverTestExternal{}, nil),
			newProjectResolver(projectResolverTestExternal{}, projectListerTestDB{}),
			nil,
		}
		for _, resolver := range resolvers {
			_, err := resolver.Resolve(context.Background(), "acme/app")
			var appErr *apperr.Error
			if !errors.As(err, &appErr) || appErr == nil {
				t.Fatalf("error = %T %v, want *apperr.Error", err, err)
			}
			assertObserveError(t, appErr, apperr.Internal, 500)
		}
	})
}

// TestObservePackageDoesNotImportDispatcherOrProblem checks production observe
// sources for forbidden imports, selectors, and old problem type literals.
func TestObservePackageDoesNotImportDispatcherOrProblem(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("os.ReadDir: %v", err)
	}
	legacyProblemPackage := "/internal/" + "problem"
	parsed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed++
		path := name
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("os.ReadFile(%s): %v", path, err)
		}
		observeTestRequireOnlyDevflowURNs(t, path, string(source))
		if strings.Contains(string(source), "merge-train.observe") {
			t.Errorf("%s contains an old observe schema literal", path)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.ParseComments)
		if err != nil {
			t.Fatalf("parser.ParseFile(%s): %v", path, err)
		}
		for _, spec := range file.Imports {
			importPath := strings.Trim(spec.Path.Value, `"`)
			if strings.HasSuffix(importPath, legacyProblemPackage) {
				t.Errorf("%s imports %s", path, importPath)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.SelectorExpr:
				if typed.Sel != nil && typed.Sel.Name == "Dispatcher" {
					t.Errorf("%s references Dispatcher", path)
				}
			case *ast.ImportSpec:
				if typed.Name != nil && typed.Name.Name == "problem" {
					t.Errorf("%s aliases an import as problem", path)
				}
			}
			return true
		})
	}
	if parsed == 0 {
		t.Fatal("no production Go files were inspected")
	}
}
