package train

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type managerResolveSessions struct {
	session.Service
	mu             sync.Mutex
	calls          int
	explicit       []string
	project        external.Project
	err            error
	fn             func(context.Context, *gorm.DB, string) (external.Project, error)
	nilTx          bool
	writeTx        bool
	projectFactory func(string) external.Project
	onCall         func(int)
	requireCalls   int
	requireCaller  session.Caller
}

func (s *managerResolveSessions) Require(ctx context.Context, tx *gorm.DB) (session.Caller, error) {
	s.mu.Lock()
	s.requireCalls++
	caller := s.requireCaller
	s.mu.Unlock()
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return session.Caller{}, ctxErr
		}
	}
	return caller, nil
}

func (s *managerResolveSessions) setRequireCaller(caller session.Caller) {
	s.mu.Lock()
	s.requireCaller = caller
	s.mu.Unlock()
}

func (s *managerResolveSessions) requireCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireCalls
}

func (s *managerResolveSessions) Displaced(context.Context) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	close(ch)
	return ch, func() {}
}

func (s *managerResolveSessions) ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error) {
	s.mu.Lock()
	s.calls++
	count := s.calls
	s.explicit = append(s.explicit, explicit)
	fn := s.fn
	project := s.project
	err := s.err
	factory := s.projectFactory
	onCall := s.onCall
	if tx == nil || tx.Statement == nil || tx.Statement.ConnPool == nil {
		s.nilTx = true
	} else if writer, ok := tx.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && writer.IsWriteTransaction() {
		s.writeTx = true
	}
	s.mu.Unlock()
	if onCall != nil {
		onCall(count)
	}
	if fn != nil {
		return fn(ctx, tx, explicit)
	}
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return external.Project{}, ctxErr
		}
	}
	if err != nil {
		return external.Project{}, err
	}
	if factory != nil {
		return factory(explicit), nil
	}
	return project, nil
}

func (s *managerResolveSessions) setProject(project external.Project) {
	s.mu.Lock()
	s.project = project
	s.mu.Unlock()
}

func (s *managerResolveSessions) setProjectFactory(fn func(string) external.Project) {
	s.mu.Lock()
	s.projectFactory = fn
	s.mu.Unlock()
}

func (s *managerResolveSessions) snapshot() (int, []string, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, append([]string(nil), s.explicit...), s.nilTx, s.writeTx
}

func (s *managerResolveSessions) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func managerResolveProject(id external.ProjectID, name, target string) external.Project {
	return external.Project{
		ID:     id,
		Name:   name,
		Target: target,
		Clone:  "/tmp/" + name,
	}
}

func managerResolveRequireProblem(t *testing.T, err error, status int, urn, title, detail string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want problem")
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) || perr == nil {
		t.Fatalf("error = %T %v, want *apperr.Error", err, err)
	}
	wire := perr.Problem()
	if wire.Status != status || wire.Type != urn || wire.Title != title || wire.Detail != detail {
		t.Errorf("problem = %+v (problem %+v), want status=%d type=%q title=%q detail=%q", perr, wire, status, urn, title, detail)
	}
	if perr.Extensions != nil || perr.Headers != nil {
		t.Errorf("problem extensions/headers = %+v/%+v, want nil", perr.Extensions, perr.Headers)
	}
	return perr
}

func managerResolveRequireBaseProblem(t *testing.T, err error, detail string) *apperr.Error {
	t.Helper()
	return managerResolveRequireProblem(t, err, http.StatusInternalServerError, "urn:devflow:internal", "Internal Server Error", detail)
}

func managerResolveRequireStoppingProblem(t *testing.T, err error) *apperr.Error {
	t.Helper()
	return managerResolveRequireProblem(t, err, http.StatusServiceUnavailable, "urn:devflow:stopping", "Service Unavailable", "train is stopping")
}

func TestManagerResolveDefaultAndExplicitProjects(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	sess := &managerResolveSessions{}
	sess.setProjectFactory(func(explicit string) external.Project {
		switch explicit {
		case "":
			return managerResolveProject(201, "acme/default", "main")
		case "acme/explicit":
			return managerResolveProject(202, "acme/explicit", "release")
		default:
			return external.Project{}
		}
	})
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	defaultSvc, err := m.Resolve(context.Background(), "")
	if err != nil {
		t.Fatalf("Resolve(default) error = %v", err)
	}
	if defaultSvc == nil || defaultSvc.project.ID != 201 || defaultSvc.repoKey() != "project:201" {
		t.Fatalf("Resolve(default) service = %+v, want project 201", defaultSvc)
	}
	if !defaultSvc.started {
		t.Error("default service not started")
	}
	explicitSvc, err := m.Resolve(context.Background(), "acme/explicit")
	if err != nil {
		t.Fatalf("Resolve(explicit) error = %v", err)
	}
	if explicitSvc == nil || explicitSvc.project.ID != 202 || explicitSvc.repoKey() != "project:202" {
		t.Fatalf("Resolve(explicit) service = %+v, want project 202", explicitSvc)
	}
	if explicitSvc.project.Target != "release" || explicitSvc.cfg.DefaultTarget != "release" {
		t.Errorf("explicit project target = %q/%q, want release", explicitSvc.project.Target, explicitSvc.cfg.DefaultTarget)
	}
	if !explicitSvc.started {
		t.Error("explicit service not started")
	}

	calls, explicit, nilTx, writeTx := sess.snapshot()
	if calls != 2 || len(explicit) != 2 || explicit[0] != "" || explicit[1] != "acme/explicit" {
		t.Errorf("ProjectOf calls = %d explicit=%v, want empty then acme/explicit", calls, explicit)
	}
	if nilTx || writeTx {
		t.Errorf("ProjectOf tx = nil:%v write:%v, want one real read-only transaction", nilTx, writeTx)
	}
	runtimes := managerTestRuntimeSnapshot(m)
	if len(runtimes) != 2 || runtimes[201] == nil || runtimes[202] == nil {
		t.Errorf("runtimes = %v, want projects 201 and 202", runtimes)
	}
	if _, tokenCalls := ext.counts(); tokenCalls != 0 {
		t.Errorf("Resolve accessed token %d times, want 0", tokenCalls)
	}
	managerTestStop(t, m)
}

func TestManagerResolveErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		status     int
		urn        string
		title      string
		detail     string
		baseDetail string
	}{
		{
			name:   "unknown project",
			err:    apperr.New(apperr.UnknownProject, "registered projects: acme/a, acme/b"),
			status: http.StatusNotFound,
			urn:    "urn:devflow:not-found",
			title:  "project not found",
			detail: "registered projects: acme/a, acme/b",
		},
		{
			name:   "wrapped unknown project",
			err:    fmt.Errorf("lookup: %w", apperr.New(apperr.UnknownProject, "project is not registered")),
			status: http.StatusNotFound,
			urn:    "urn:devflow:not-found",
			title:  "project not found",
			detail: "project is not registered",
		},
		{
			name:   "invalid argument",
			err:    apperr.New(apperr.InvalidArgument, "session was registered without a project; this call must specify project"),
			status: http.StatusBadRequest,
			urn:    "urn:devflow:invalid-argument",
			title:  "Bad Request",
			detail: "session was registered without a project; this call must specify project",
		},
		{
			name:   "no session key",
			err:    apperr.New(apperr.NoSessionKey, "session has no identifier; start it with the startup script"),
			status: http.StatusBadRequest,
			urn:    "urn:devflow:invalid-argument",
			title:  "Bad Request",
			detail: "session has no identifier; start it with the startup script",
		},
		{
			name:   "not registered",
			err:    apperr.New(apperr.NotRegistered, "register first"),
			status: http.StatusBadRequest,
			urn:    "urn:devflow:invalid-argument",
			title:  "Bad Request",
			detail: "register first",
		},
		{
			name:   "taken over",
			err:    apperr.New(apperr.TakenOver, "the name was registered by another session"),
			status: http.StatusBadRequest,
			urn:    "urn:devflow:invalid-argument",
			title:  "Bad Request",
			detail: "the name was registered by another session",
		},
		{
			name:       "internal apperr",
			err:        apperr.Wrap(apperr.Internal, errors.New("database unavailable"), "resolving project"),
			baseDetail: "internal server error",
		},
		{
			name:       "plain database error",
			err:        errors.New("disk I/O error"),
			baseDetail: "internal server error",
		},
		{
			name:       "context canceled",
			err:        fmt.Errorf("lookup: %w", context.Canceled),
			baseDetail: "internal server error",
		},
		{
			name:       "context deadline exceeded",
			err:        fmt.Errorf("lookup: %w", context.DeadlineExceeded),
			baseDetail: "internal server error",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := &managerTestExternal{}
			sess := &managerResolveSessions{err: tc.err}
			configCalls := 0
			opts := managerTestOptions(t, ext, newManagerTestClock())
			opts.Sessions = sess
			opts.ConfigFor = func(project external.Project) (Config, error) {
				configCalls++
				return managerTestConfig(project), nil
			}
			m, err := NewManager(opts)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			managerTestStart(t, m, nil)
			svc, err := m.Resolve(context.Background(), "acme/any")
			if svc != nil {
				t.Errorf("Resolve() service = %v, want nil", svc)
			}
			if tc.status == 0 {
				managerResolveRequireBaseProblem(t, err, tc.baseDetail)
			} else {
				managerResolveRequireProblem(t, err, tc.status, tc.urn, tc.title, tc.detail)
			}
			if configCalls != 0 {
				t.Errorf("ConfigFor called %d times after resolution failure, want 0", configCalls)
			}
			if len(managerTestRuntimeSnapshot(m)) != 0 {
				t.Error("runtime created after resolution failure")
			}
			calls, explicit, nilTx, writeTx := sess.snapshot()
			if calls != 1 || len(explicit) != 1 || explicit[0] != "acme/any" || nilTx || writeTx {
				t.Errorf("ProjectOf calls=%d explicit=%v nilTx=%v writeTx=%v", calls, explicit, nilTx, writeTx)
			}
			managerTestStop(t, m)
		})
	}
}

func TestManagerResolveInvalidProjectMetadata(t *testing.T) {
	cases := []struct {
		name    string
		project external.Project
		detail  string
	}{
		{
			name:    "missing slash",
			project: external.Project{ID: 301, Name: "acme", Target: "main"},
			detail:  `invalid project name "acme"`,
		},
		{
			name:    "missing target",
			project: external.Project{ID: 302, Name: "acme/no-target"},
			detail:  "project target is required",
		},
		{
			name:    "missing name",
			project: external.Project{ID: 303, Target: "main"},
			detail:  "project name is required",
		},
		{
			name:    "missing id",
			project: external.Project{Name: "acme/no-id", Target: "main"},
			detail:  "project ID must be positive",
		},
		{
			name:    "lookup suffix rejected",
			project: external.Project{ID: 304, Name: "acme/app@41", Target: "main"},
			detail:  `invalid project name "acme/app@41"`,
		},
		{
			name:    "dot segment",
			project: external.Project{ID: 305, Name: "acme/.", Target: "main"},
			detail:  `invalid project name "acme/."`,
		},
		{
			name:    "dot dot segment",
			project: external.Project{ID: 306, Name: "acme/..", Target: "main"},
			detail:  `invalid project name "acme/.."`,
		},
		{
			name:    "leading dot dot segment",
			project: external.Project{ID: 307, Name: "../repo", Target: "main"},
			detail:  `invalid project name "../repo"`,
		},
		{
			name:    "empty segment",
			project: external.Project{ID: 308, Name: "acme//repo", Target: "main"},
			detail:  `invalid project name "acme//repo"`,
		},
		{
			name:    "space in name",
			project: external.Project{ID: 309, Name: "acme/re po", Target: "main"},
			detail:  `invalid project name "acme/re po"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := &managerTestExternal{}
			sess := &managerResolveSessions{project: tc.project}
			opts := managerTestOptions(t, ext, newManagerTestClock())
			opts.Sessions = sess
			m, err := NewManager(opts)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			managerTestStart(t, m, nil)
			svc, err := m.Resolve(context.Background(), "acme/anything")
			if svc != nil {
				t.Errorf("Resolve() service = %v, want nil", svc)
			}
			managerResolveRequireProblem(t, err, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request", tc.detail)
			if len(managerTestRuntimeSnapshot(m)) != 0 {
				t.Error("runtime created for invalid project metadata")
			}
			managerTestStop(t, m)
		})
	}
}

func TestManagerResolveExplicitLookupPassthrough(t *testing.T) {
	ext := &managerTestExternal{}
	sess := &managerResolveSessions{}
	sess.setProjectFactory(func(explicit string) external.Project {
		switch explicit {
		case "acme/explicit@41":
			return managerResolveProject(203, "acme/explicit", "main")
		case "acme/invalid@41":
			return managerResolveProject(204, "acme/invalid@41", "main")
		default:
			return external.Project{}
		}
	})
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	svc, err := m.Resolve(context.Background(), "acme/explicit@41")
	if err != nil {
		t.Fatalf("Resolve(lookup) error = %v", err)
	}
	if svc == nil || svc.project.ID != 203 || svc.project.Name != "acme/explicit" {
		t.Fatalf("Resolve(lookup) service = %+v, want project 203 acme/explicit", svc)
	}
	invalidSvc, err := m.Resolve(context.Background(), "acme/invalid@41")
	if invalidSvc != nil {
		t.Errorf("Resolve(invalid metadata) service = %v, want nil", invalidSvc)
	}
	managerResolveRequireProblem(t, err, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request", `invalid project name "acme/invalid@41"`)

	calls, explicit, nilTx, writeTx := sess.snapshot()
	if calls != 2 || len(explicit) != 2 || explicit[0] != "acme/explicit@41" || explicit[1] != "acme/invalid@41" {
		t.Errorf("ProjectOf calls = %d explicit=%v, want untouched lookup strings", calls, explicit)
	}
	if nilTx || writeTx {
		t.Errorf("ProjectOf tx = nil:%v write:%v, want one real read-only transaction", nilTx, writeTx)
	}
	runtimes := managerTestRuntimeSnapshot(m)
	if len(runtimes) != 1 || runtimes[203] == nil || runtimes[204] != nil {
		t.Errorf("runtimes = %v, want only project 203", runtimes)
	}
	managerTestStop(t, m)
}

func TestManagerResolveConfigError(t *testing.T) {
	t.Run("invalid config value", func(t *testing.T) {
		ext := &managerTestExternal{}
		project := managerResolveProject(401, "acme/config", "main")
		sess := &managerResolveSessions{project: project}
		logs := &runtimeErrorsTestHandler{}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.Logger = slog.New(logs)
		opts.ConfigFor = func(project external.Project) (Config, error) {
			cfg := managerTestConfig(project)
			cfg.PollInterval = 0
			return cfg, nil
		}
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		svc, err := m.Resolve(context.Background(), "acme/config")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		perr := managerResolveRequireProblem(t, err, http.StatusInternalServerError, "urn:devflow:config-error", "configuration error",
			"config-error: train.poll-interval (0s): must be greater than 0")
		if perr == nil {
			t.Fatal("missing config problem")
		}
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime created for invalid config")
		}
		if len(hook.snapshot()) != 0 {
			t.Error("GitHub factory created for invalid config")
		}
		if _, tokenCalls := ext.counts(); tokenCalls != 0 {
			t.Errorf("token accessed %d times, want 0", tokenCalls)
		}
		records := logs.snapshot()
		foundLog := false
		for _, record := range records {
			if record.level == slog.LevelError && record.attrs["project"] == "acme/config" &&
				managerResolveLogErrorContains(record.attrs["error"], "train.poll-interval") {
				foundLog = true
				break
			}
		}
		if !foundLog {
			t.Errorf("config error log missing from %+v", records)
		}
		managerTestStop(t, m)
	})

	t.Run("config provider returns ConfigError", func(t *testing.T) {
		ext := &managerTestExternal{}
		sess := &managerResolveSessions{project: managerResolveProject(402, "acme/provider", "main")}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.ConfigFor = func(external.Project) (Config, error) {
			return Config{}, apperr.NewConfigError("train.cleanup-interval", "1s", "must be at least 1m")
		}
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		svc, err := m.Resolve(context.Background(), "acme/provider")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireProblem(t, err, http.StatusInternalServerError, "urn:devflow:config-error", "configuration error",
			"config-error: train.cleanup-interval (1s): must be at least 1m")
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime created on ConfigError")
		}
		managerTestStop(t, m)
	})

	t.Run("unexpected provider error is internal", func(t *testing.T) {
		ext := &managerTestExternal{}
		sess := &managerResolveSessions{project: managerResolveProject(403, "acme/unexpected", "main")}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.ConfigFor = func(external.Project) (Config, error) {
			return Config{}, errors.New("provider failed")
		}
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		svc, err := m.Resolve(context.Background(), "acme/unexpected")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireBaseProblem(t, err, "internal server error")
		managerTestStop(t, m)
	})

	t.Run("existing runtime remains when config becomes invalid", func(t *testing.T) {
		managerTestUseBaselineSeams(t)
		ext := &managerTestExternal{}
		project := managerResolveProject(404, "acme/keep", "main")
		ext.setProjects(project)
		sess := &managerResolveSessions{project: project}
		var invalid atomic.Bool
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.ConfigFor = func(project external.Project) (Config, error) {
			cfg := managerTestConfig(project)
			if invalid.Load() {
				cfg.MaxTargets = 0
			}
			return cfg, nil
		}
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		managerTestStart(t, m, nil)
		initial := managerTestRuntimeSnapshot(m)[404]
		if initial == nil {
			t.Fatal("initial runtime missing")
		}
		invalid.Store(true)
		svc, err := m.Resolve(context.Background(), "acme/keep")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireProblem(t, err, http.StatusInternalServerError, "urn:devflow:config-error", "configuration error",
			"config-error: train.max-targets (0): must be between 1 and 1000")
		if got := managerTestRuntimeSnapshot(m)[404]; got != initial {
			t.Errorf("existing runtime replaced during config error: %p vs %p", got, initial)
		}
		if !initial.svc.started {
			t.Error("existing runtime stopped during config error")
		}
		managerTestStop(t, m)
	})
}

func managerResolveLogErrorContains(value any, fragment string) bool {
	err, ok := value.(error)
	if !ok || err == nil {
		return false
	}
	return strings.Contains(err.Error(), fragment)
}

func TestManagerResolveStartsRuntimeOnDemandAndReuses(t *testing.T) {
	t.Run("starts before first scan", func(t *testing.T) {
		managerTestUseBaselineSeams(t)
		ext := &managerTestExternal{}
		project := managerResolveProject(501, "acme/ondemand", "main")
		sess := &managerResolveSessions{project: project}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		first, err := m.Resolve(context.Background(), "acme/ondemand")
		if err != nil {
			t.Fatalf("Resolve() before Start error = %v", err)
		}
		if first == nil || first.project.ID != 501 || !first.started || first.repoKey() != "project:501" {
			t.Fatalf("resolved service = %+v, want started project 501", first)
		}
		second, err := m.Resolve(context.Background(), "acme/ondemand")
		if err != nil {
			t.Fatalf("second Resolve() error = %v", err)
		}
		if second != first {
			t.Errorf("second Resolve returned %p, want same %p", second, first)
		}
		if len(managerTestRuntimeSnapshot(m)) != 1 {
			t.Errorf("runtimes = %d, want 1", len(managerTestRuntimeSnapshot(m)))
		}
		if len(hook.snapshot()) != 1 {
			t.Errorf("factory configs = %d, want 1", len(hook.snapshot()))
		}
		if _, tokenCalls := ext.counts(); tokenCalls != 0 {
			t.Errorf("token accessed %d times, want 0", tokenCalls)
		}
		ext.setProjects(project)
		m.syncRegisteredProjects(context.Background())
		if got := managerTestRuntimeSnapshot(m)[501]; got == nil || got.svc != first {
			t.Errorf("sync scan disturbed on-demand runtime: %v vs %p", got, first)
		}
		managerTestStop(t, m)
	})

	t.Run("reuses runtime and scans do not duplicate", func(t *testing.T) {
		ext := &managerTestExternal{}
		project := managerResolveProject(502, "acme/reuse", "main")
		ext.setProjects(project)
		sess := &managerResolveSessions{project: project}
		log := newManagerTestEventLog()
		managerTestInstallBackground(t, log, 0)
		hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
		hook.install(t)
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		first := managerTestRuntimeSnapshot(m)[502]
		if first == nil {
			t.Fatal("start runtime missing")
		}
		eventsBefore := log.snapshot()
		resolved, err := m.Resolve(context.Background(), "acme/reuse")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if resolved != first.svc {
			t.Errorf("Resolve returned %p, want existing %p", resolved, first.svc)
		}
		if got := log.snapshot(); len(got) != len(eventsBefore) {
			t.Errorf("Resolve emitted lifecycle events: %v -> %v", eventsBefore, got)
		}
		managerTestStop(t, m)
	})
}

func TestManagerResolveMetadataChangeRestarts(t *testing.T) {
	ext := &managerTestExternal{}
	project := managerResolveProject(601, "acme/app", "main")
	ext.setProjects(project)
	sess := &managerResolveSessions{project: project}
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	first := managerTestRuntimeSnapshot(m)[601]
	if first == nil {
		t.Fatal("initial runtime missing")
	}
	head := "abcdef0123456789abcdef0123456789abcdef01"
	seg := &segmentRow{
		Repo:       "project:601",
		Target:     "main",
		Branch:     "train/main/feature",
		Kind:       "segment",
		Base:       head,
		Head:       head,
		State:      "accepted",
		AcceptedAt: managerTestNow,
	}
	if insertErr := first.svc.store.insertSegment(opts.DB, seg); insertErr != nil {
		t.Fatalf("insertSegment() error = %v", insertErr)
	}

	updated := project
	updated.Clone = "/tmp/acme/app-moved"
	sess.setProject(updated)
	before := log.snapshot()
	resolved, err := m.Resolve(context.Background(), "acme/app")
	if err != nil {
		t.Fatalf("Resolve(clone change) error = %v", err)
	}
	if resolved == first.svc {
		t.Fatal("clone change did not replace runtime")
	}
	if resolved.project.Clone != updated.Clone || resolved.repoKey() != "project:601" || !resolved.started {
		t.Errorf("replacement service = clone:%q key:%q started:%v", resolved.project.Clone, resolved.repoKey(), resolved.started)
	}
	first.svc.mu.Lock()
	oldStarted, oldActors := first.svc.started, len(first.svc.actors)
	first.svc.mu.Unlock()
	if oldStarted || oldActors != 0 {
		t.Errorf("old service running: started=%v actors=%d", oldStarted, oldActors)
	}
	events := log.snapshot()[len(before):]
	if len(events) < 3 || events[0] != "stop:601" || events[1] != "new:601" || events[2] != "start:601" {
		t.Errorf("restart events = %v, want stop:601 before new:601/start:601", events)
	}
	found, ok, err := resolved.store.segmentByID(opts.DB, "project:601", seg.ID)
	if err != nil || !ok || found.Branch != seg.Branch {
		t.Errorf("segment state not preserved across Resolve restart: found=%v ok=%v err=%v", found, ok, err)
	}

	updated.Target = "release"
	sess.setProject(updated)
	reconfigured, err := m.Resolve(context.Background(), "acme/app")
	if err != nil {
		t.Fatalf("Resolve(target change) error = %v", err)
	}
	if reconfigured == resolved || reconfigured.cfg.DefaultTarget != "release" || reconfigured.project.Target != "release" {
		t.Errorf("target replacement = %p cfg=%q project=%q", reconfigured, reconfigured.cfg.DefaultTarget, reconfigured.project.Target)
	}
	managerTestStop(t, m)
}

type managerResolveTestBackground struct {
	log  *managerTestEventLog
	id   external.ProjectID
	fail func() bool
}

func (b *managerResolveTestBackground) Start(context.Context) error {
	b.log.add(fmt.Sprintf("start:%d", b.id))
	if b.fail != nil && b.fail() {
		return errors.New("manager_resolve_test: background start failed")
	}
	return nil
}

func (b *managerResolveTestBackground) Stop(context.Context) error {
	b.log.add(fmt.Sprintf("stop:%d", b.id))
	return nil
}

func (*managerResolveTestBackground) WaitIdle(context.Context) error { return nil }

func managerResolveInstallBackground(t *testing.T, log *managerTestEventLog, fail func() bool) {
	t.Helper()
	managerTestUseBaselineSeams(t)
	saved := runtimeSeams
	seams := saved
	seams.newCleanupLoop = func(s *Service) backgroundService {
		log.mu.Lock()
		log.svcs[s.project.ID] = s
		log.mu.Unlock()
		log.add(fmt.Sprintf("new:%d", s.project.ID))
		return &managerResolveTestBackground{log: log, id: s.project.ID, fail: fail}
	}
	runtimeSeams = seams
	t.Cleanup(func() { runtimeSeams = saved })
}

func TestManagerResolveStartFailureCleanupAndRetry(t *testing.T) {
	ext := &managerTestExternal{}
	project := managerResolveProject(701, "acme/failing", "main")
	sess := &managerResolveSessions{project: project}
	log := newManagerTestEventLog()
	var fail atomic.Bool
	fail.Store(true)
	managerResolveInstallBackground(t, log, func() bool { return fail.Load() })
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	svc, err := m.Resolve(context.Background(), "acme/failing")
	if svc != nil {
		t.Errorf("Resolve() service = %v, want nil", svc)
	}
	managerResolveRequireBaseProblem(t, err, "internal server error")
	if len(managerTestRuntimeSnapshot(m)) != 0 {
		t.Error("failed runtime registered")
	}
	events := log.snapshot()
	if len(events) != 2 || events[0] != "new:701" || events[1] != "start:701" {
		t.Errorf("failed start events = %v, want [new:701 start:701]", events)
	}
	if failedSvc := log.service(701); failedSvc == nil {
		t.Fatal("failed service was not created")
	} else {
		failedSvc.mu.Lock()
		started, actors := failedSvc.started, len(failedSvc.actors)
		failedSvc.mu.Unlock()
		if started || actors != 0 {
			t.Errorf("failed service left running: started=%v actors=%d", started, actors)
		}
	}

	fail.Store(false)
	before := log.snapshot()
	resolved, err := m.Resolve(context.Background(), "acme/failing")
	if err != nil {
		t.Fatalf("Resolve() after recovery error = %v", err)
	}
	if resolved == nil || !resolved.started || resolved.repoKey() != "project:701" {
		t.Fatalf("recovered service = %+v, want started project 701", resolved)
	}
	afterEvents := log.snapshot()[len(before):]
	if len(afterEvents) < 2 || afterEvents[0] != "new:701" || afterEvents[1] != "start:701" {
		t.Errorf("retry events = %v, want new:701 then start:701", afterEvents)
	}
	if got := managerTestRuntimeSnapshot(m)[701]; got == nil || got.svc != resolved {
		t.Errorf("recovered runtime = %v, want resolved service", got)
	}
	managerTestStop(t, m)
}

func TestManagerResolveStoppingAndRace(t *testing.T) {
	t.Run("stopped manager refuses resolve", func(t *testing.T) {
		ext := &managerTestExternal{}
		sess := &managerResolveSessions{project: managerResolveProject(801, "acme/stopped", "main")}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		managerTestStop(t, m)
		svc, err := m.Resolve(context.Background(), "acme/stopped")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireStoppingProblem(t, err)
		if calls := sess.callCount(); calls != 0 {
			t.Errorf("ProjectOf called %d times after Stop, want 0", calls)
		}
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime created after Stop")
		}
	})

	t.Run("resolve during concurrent stop refused", func(t *testing.T) {
		ext := &managerTestExternal{}
		project := managerResolveProject(802, "acme/racing", "main")
		sess := &managerResolveSessions{project: project}
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.ConfigFor = func(project external.Project) (Config, error) {
			once.Do(func() {
				close(entered)
				<-release
			})
			return managerTestConfig(project), nil
		}
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		resolveDone := make(chan error, 1)
		go func() {
			_, resolveErr := m.Resolve(context.Background(), "acme/racing")
			resolveDone <- resolveErr
		}()
		select {
		case <-entered:
		case <-time.After(managerTestHang):
			t.Fatal("Resolve did not reach ConfigFor")
		}
		stopDone := make(chan error, 1)
		go func() { stopDone <- m.Stop(context.Background()) }()
		managerTestWaitFor(t, "manager stopping state", func() bool { return m.managerStopping() })
		close(release)
		select {
		case err := <-resolveDone:
			managerResolveRequireStoppingProblem(t, err)
		case <-time.After(managerTestHang):
			t.Fatal("Resolve did not finish during Stop")
		}
		select {
		case err := <-stopDone:
			if err != nil {
				t.Errorf("Stop() error = %v", err)
			}
		case <-time.After(managerTestHang):
			t.Fatal("Stop did not finish")
		}
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime installed during Stop")
		}
		if calls := sess.callCount(); calls != 1 {
			t.Errorf("ProjectOf called %d times, want 1", calls)
		}
	})
}

func TestManagerResolveConcurrentSingleRuntime(t *testing.T) {
	ext := &managerTestExternal{}
	project := managerResolveProject(901, "acme/shared", "main")
	sess := &managerResolveSessions{project: project}
	log := newManagerTestEventLog()
	managerTestInstallBackground(t, log, 0)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	const goroutines = 8
	allCalled := make(chan struct{})
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	sess.mu.Lock()
	sess.onCall = func(count int) {
		if count >= goroutines {
			select {
			case <-allCalled:
			default:
				close(allCalled)
			}
		}
	}
	sess.mu.Unlock()
	var configCalls atomic.Int64
	opts.ConfigFor = func(project external.Project) (Config, error) {
		configCalls.Add(1)
		select {
		case <-allCalled:
		case <-time.After(managerTestHang):
		}
		return managerTestConfig(project), nil
	}
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	start := make(chan struct{})
	type result struct {
		svc *Service
		err error
	}
	results := make(chan result, goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			<-start
			svc, err := m.Resolve(context.Background(), "acme/shared")
			results <- result{svc: svc, err: err}
		}()
	}
	close(start)
	var first *Service
	for i := 0; i < goroutines; i++ {
		select {
		case got := <-results:
			if got.err != nil {
				t.Fatalf("concurrent Resolve error = %v", got.err)
			}
			if got.svc == nil {
				t.Fatal("concurrent Resolve returned nil service")
			}
			if first == nil {
				first = got.svc
			} else if got.svc != first {
				t.Errorf("concurrent Resolve returned %p, want %p", got.svc, first)
			}
		case <-time.After(managerTestHang):
			t.Fatal("concurrent Resolve timed out")
		}
	}
	if len(managerTestRuntimeSnapshot(m)) != 1 {
		t.Errorf("runtimes = %d, want 1", len(managerTestRuntimeSnapshot(m)))
	}
	if configs := hook.snapshot(); len(configs) != 1 {
		t.Errorf("factory configs = %d, want 1", len(configs))
	}
	events := log.snapshot()
	newCount, startCount := 0, 0
	for _, event := range events {
		if event == "new:901" {
			newCount++
		}
		if event == "start:901" {
			startCount++
		}
	}
	if newCount != 1 || startCount != 1 {
		t.Errorf("lifecycle events = %v, want one new/start", events)
	}
	if configCalls.Load() < 1 {
		t.Error("ConfigFor was not called")
	}
	if _, tokenCalls := ext.counts(); tokenCalls != 0 {
		t.Errorf("token accessed %d times, want 0", tokenCalls)
	}
	managerTestStop(t, m)
}

func managerResolveWorkContext(svc *Service) context.Context {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.workCtx
}

func TestManagerResolveRuntimeLifetimeIndependentOfRequestContext(t *testing.T) {
	managerTestUseBaselineSeams(t)
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	var ticks atomic.Int64
	runtimeSeams.tryTick = func(*targetActor, context.Context) (bool, error) {
		ticks.Add(1)
		return false, nil
	}
	ext := &managerTestExternal{}
	project := managerResolveProject(1101, "acme/request-ctx", "main")
	sess := &managerResolveSessions{project: project}
	clk := newManagerTestClock()
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, clk)
	opts.Sessions = sess
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
		defer cancel()
		_ = m.Stop(ctx)
	})

	reqCtx, cancelReq := context.WithCancel(context.Background())
	svc, err := m.Resolve(reqCtx, project.Name)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if svc == nil || !svc.started {
		t.Fatal("Resolve() did not start runtime")
	}
	workCtx := managerResolveWorkContext(svc)
	if workCtx == nil || workCtx.Err() != nil {
		t.Fatalf("workCtx after Resolve = %v, want active", workCtx)
	}

	cancelReq()
	if err := workCtx.Err(); err != nil {
		t.Fatalf("workCtx canceled with request context: %v", err)
	}
	if !clk.fireLast() {
		t.Fatal("no service ticker to fire")
	}
	managerTestWaitFor(t, "first service tick after request cancellation", func() bool {
		return ticks.Load() >= 1
	})
	managerTestWaitFor(t, "second service ticker timer", func() bool {
		return clk.timerCount() >= 2
	})
	if !clk.fireLast() {
		t.Fatal("no second service ticker to fire")
	}
	managerTestWaitFor(t, "second service tick after request cancellation", func() bool {
		return ticks.Load() >= 2
	})
	if err := workCtx.Err(); err != nil {
		t.Fatalf("workCtx canceled during ticking: %v", err)
	}
	if got := managerTestRuntimeSnapshot(m)[project.ID]; got == nil || got.svc != svc {
		t.Fatalf("runtime = %v, want resolved service %p", got, svc)
	}
	managerTestStop(t, m)
}

func TestManagerStartContextCancellationKeepsRuntimeAlive(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	project := managerTestProject(1102, "acme/start-ctx")
	ext.setProjects(project)
	clk := newManagerTestClock()
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, clk)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	managerTestStart(t, m, ctx)
	rt := managerTestRuntimeSnapshot(m)[project.ID]
	if rt == nil || !rt.svc.started {
		t.Fatal("project runtime not started")
	}
	workCtx := managerResolveWorkContext(rt.svc)
	m.mu.Lock()
	done := m.syncDone
	m.mu.Unlock()
	cancel()
	select {
	case <-done:
	case <-time.After(managerTestHang):
		t.Fatal("sync loop did not exit after Start context cancellation")
	}
	if workCtx == nil || workCtx.Err() != nil {
		t.Fatalf("service workCtx = %v, want independent of Start context", workCtx)
	}
	if !rt.svc.started {
		t.Error("service stopped when Start context was canceled")
	}
	managerTestStop(t, m)
}

func TestManagerResolveReplacementUsesManagerStopContext(t *testing.T) {
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	var releaseOnce sync.Once
	var blockOnce sync.Once
	stopErrCh := make(chan error, 1)
	managerTestInstallBackgroundHooks(t, func(*Service) backgroundService {
		return &managerTestHookBackground{
			stop: func(ctx context.Context) error {
				blockOnce.Do(func() {
					close(stopEntered)
					<-stopRelease
					stopErrCh <- ctx.Err()
				})
				return nil
			},
		}
	})
	ext := &managerTestExternal{}
	project := managerResolveProject(1103, "acme/replace", "main")
	sess := &managerResolveSessions{project: project}
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Sessions = sess
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), managerTestHang)
		defer cancel()
		_ = m.Stop(ctx)
	})
	t.Cleanup(func() { releaseOnce.Do(func() { close(stopRelease) }) })

	first, err := m.Resolve(context.Background(), project.Name)
	if err != nil {
		t.Fatalf("initial Resolve() error = %v", err)
	}
	updated := project
	updated.Clone = "/tmp/acme/replaced"
	sess.setProject(updated)

	type resolveOutcome struct {
		svc *Service
		err error
	}
	reqCtx, cancelReq := context.WithCancel(context.Background())
	outcomeCh := make(chan resolveOutcome, 1)
	go func() {
		svc, resolveErr := m.Resolve(reqCtx, project.Name)
		outcomeCh <- resolveOutcome{svc: svc, err: resolveErr}
	}()
	select {
	case <-stopEntered:
	case <-time.After(managerTestHang):
		t.Fatal("replacement did not reach old service Stop")
	}
	cancelReq()
	releaseOnce.Do(func() { close(stopRelease) })
	var outcome resolveOutcome
	select {
	case outcome = <-outcomeCh:
	case <-time.After(managerTestHang):
		t.Fatal("Resolve did not finish replacement")
	}
	if outcome.err != nil {
		t.Fatalf("Resolve replacement error = %v", outcome.err)
	}
	if outcome.svc == nil || outcome.svc == first || !outcome.svc.started {
		t.Fatalf("replacement service = %+v, want new started service", outcome.svc)
	}
	if outcome.svc.project.Clone != updated.Clone {
		t.Errorf("replacement clone = %q, want %q", outcome.svc.project.Clone, updated.Clone)
	}
	select {
	case stopCtxErr := <-stopErrCh:
		if stopCtxErr != nil {
			t.Fatalf("old service Stop context err = %v, want manager-owned context", stopCtxErr)
		}
	case <-time.After(managerTestHang):
		t.Fatal("old service Stop context was not observed")
	}
	if oldWork := managerResolveWorkContext(first); oldWork == nil || oldWork.Err() == nil {
		t.Errorf("old service workCtx = %v, want canceled", oldWork)
	}
	if newWork := managerResolveWorkContext(outcome.svc); newWork == nil || newWork.Err() != nil {
		t.Errorf("new service workCtx = %v, want active after request cancellation", newWork)
	}
	if got := managerTestRuntimeSnapshot(m)[project.ID]; got == nil || got.svc != outcome.svc {
		t.Errorf("runtime = %v, want replacement service %p", got, outcome.svc)
	}
	managerTestStop(t, m)
}

func TestManagerSyncRemovalUsesManagerStopContext(t *testing.T) {
	stopEntered := make(chan struct{})
	stopRelease := make(chan struct{})
	var releaseOnce sync.Once
	var blockOnce sync.Once
	stopErrCh := make(chan error, 1)
	managerTestInstallBackgroundHooks(t, func(*Service) backgroundService {
		return &managerTestHookBackground{
			stop: func(ctx context.Context) error {
				blockOnce.Do(func() {
					close(stopEntered)
					<-stopRelease
					stopErrCh <- ctx.Err()
				})
				return nil
			},
		}
	})
	ext := &managerTestExternal{}
	project := managerTestProject(1104, "acme/remove")
	ext.setProjects(project)
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	t.Cleanup(func() { releaseOnce.Do(func() { close(stopRelease) }) })
	rt := managerTestRuntimeSnapshot(m)[project.ID]
	if rt == nil || !rt.svc.started {
		t.Fatal("project runtime not started")
	}

	ext.setProjects()
	syncCtx, cancelSync := context.WithCancel(context.Background())
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		m.syncRegisteredProjects(syncCtx)
	}()
	select {
	case <-stopEntered:
	case <-time.After(managerTestHang):
		t.Fatal("removal did not reach service Stop")
	}
	cancelSync()
	releaseOnce.Do(func() { close(stopRelease) })
	select {
	case <-syncDone:
	case <-time.After(managerTestHang):
		t.Fatal("sync did not finish removal")
	}
	select {
	case stopCtxErr := <-stopErrCh:
		if stopCtxErr != nil {
			t.Fatalf("removed service Stop context err = %v, want manager-owned context", stopCtxErr)
		}
	case <-time.After(managerTestHang):
		t.Fatal("removed service Stop context was not observed")
	}
	if got := managerTestRuntimeSnapshot(m)[project.ID]; got != nil {
		t.Errorf("removed runtime still present: %+v", got)
	}
	if work := managerResolveWorkContext(rt.svc); work == nil || work.Err() == nil {
		t.Errorf("removed service workCtx = %v, want canceled", work)
	}
	managerTestStop(t, m)
}

func TestManagerResolveContextCancellation(t *testing.T) {
	t.Run("already canceled before session lookup", func(t *testing.T) {
		ext := &managerTestExternal{}
		sess := &managerResolveSessions{project: managerResolveProject(1001, "acme/canceled", "main")}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		svc, err := m.Resolve(ctx, "acme/canceled")
		if svc != nil {
			t.Errorf("Resolve() service = %v, want nil", svc)
		}
		managerResolveRequireBaseProblem(t, err, "internal server error")
		if calls := sess.callCount(); calls != 0 {
			t.Errorf("ProjectOf called %d times with canceled ctx, want 0", calls)
		}
		managerTestStop(t, m)
	})

	t.Run("canceled during session lookup", func(t *testing.T) {
		ext := &managerTestExternal{}
		entered := make(chan struct{})
		sess := &managerResolveSessions{}
		sess.fn = func(ctx context.Context, _ *gorm.DB, _ string) (external.Project, error) {
			close(entered)
			<-ctx.Done()
			return external.Project{}, ctx.Err()
		}
		opts := managerTestOptions(t, ext, newManagerTestClock())
		opts.Sessions = sess
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		m, err := NewManager(opts)
		if err != nil {
			t.Fatalf("NewManager() error = %v", err)
		}
		managerTestStart(t, m, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, resolveErr := m.Resolve(ctx, "acme/canceled")
			done <- resolveErr
		}()
		select {
		case <-entered:
		case <-time.After(managerTestHang):
			t.Fatal("Resolve did not call ProjectOf")
		}
		cancel()
		select {
		case err := <-done:
			managerResolveRequireBaseProblem(t, err, "internal server error")
		case <-time.After(managerTestHang):
			t.Fatal("Resolve did not return after cancellation")
		}
		if len(managerTestRuntimeSnapshot(m)) != 0 {
			t.Error("runtime created after cancellation")
		}
		managerTestStop(t, m)
	})
}

func TestManagerResolveConfigEqualIncludesSubmitWindowTimeout(t *testing.T) {
	cfg := DefaultConfig()
	other := cfg
	other.SubmitWindowTimeout = cfg.SubmitWindowTimeout + time.Minute
	if managerConfigEqual(cfg, other) {
		t.Error("managerConfigEqual with different SubmitWindowTimeout = true, want false")
	}
	if !managerConfigEqual(cfg, DefaultConfig()) {
		t.Error("managerConfigEqual with equal defaults = false, want true")
	}
}
