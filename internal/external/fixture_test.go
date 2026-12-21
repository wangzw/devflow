package external

import (
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external/github/rest"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var fixtureStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type fixture struct {
	Env    *sandbox.Env
	GitHub *fakegithub.Server
	Clock  *testclock.Clock
	DB     *gorm.DB
	M      *module

	t     *testing.T
	mu    sync.Mutex
	repos map[string]struct{}
}

func newFixture(t *testing.T, extra ...core.Module) *fixture {
	t.Helper()
	env := sandbox.Setup(t)
	clk := testclock.New(fixtureStart)
	server := fakegithub.New(t, clk.Now)
	o := Options{
		Clock:        clk,
		PollInterval: time.Minute,
		GitHubAPI:    server.URL(),
		GH:           env.GH(),
	}
	modules := make([]core.Module, 0, 1+len(extra))
	modules = append(modules, Module(o))
	modules = append(modules, extra...)
	handle := dbtest.Open(t, modules...)
	return &fixture{
		Env:    env,
		GitHub: server,
		Clock:  clk,
		DB:     handle,
		M:      newModule(o, handle),
		t:      t,
		repos:  map[string]struct{}{},
	}
}

func (f *fixture) Repo(project string) *sandbox.Repo {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	repo := f.Env.Repo(project)
	if _, ok := f.repos[project]; !ok {
		f.GitHub.SetRepo(project, fakegithub.Repo{Heads: repo.RemoteHeads})
		f.repos[project] = struct{}{}
	}
	return repo
}

func (f *fixture) Register(project string) Project {
	f.t.Helper()
	repo := f.Repo(project)
	projectResult, err := f.M.Register(f.t.Context(), repo.Path(), "")
	if err != nil {
		f.t.Fatalf("Register(%s): %v", project, err)
	}
	return projectResult
}

func newTestGitHubCore(t *testing.T, o Options, configure ...func(*rest.CoreConfig)) *rest.Core {
	t.Helper()
	core, err := newGitHubCore(o, configure...)
	if err != nil {
		t.Fatalf("newGitHubCore: %v", err)
	}
	return core
}

func drainClockWaiters(t *testing.T, f *fixture) {
	t.Helper()
	f.Clock.Advance(24 * time.Hour)
	if got := f.Clock.Waiters(); got != 0 {
		t.Fatalf("clock waiters after draining setup timers = %d, want 0", got)
	}
}
