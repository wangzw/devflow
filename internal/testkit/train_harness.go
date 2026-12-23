package testkit

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/train"
)

// Train harness support
//
// A Harness with WithTrain assembles the real host.DefaultModules, including
// the production train module when train.enabled is true, a manual clock, a
// temporary data directory and port, the fake GitHub server and the sandbox
// git environment. Sandbox fake gh supplies the shared GitHub credential with
// "gh auth token" lazily; the service starts without calling gh or network.
// WithWritableProjects enables writes and the SandboxRepo remote bridge only
// for the named projects; every other project stays read-only. WithTrainConfig
// wraps the real train.Module ConfigFor callback because host.Config keeps its
// train section unexported; without it the production train.DefaultConfig
// defaults apply. These helpers use the public train manager/service APIs
// (Resolve, Status, Sync, Events, WaitIdle) and never add production hooks.
// WaitForEvent reads persisted events through Service.Events; the FakeSession
// MCP event stream client (events/list and events/stream) is used by the
// closed-loop streaming smoke test. Metrics and observe configuration injection
// remain deferred to units 3.4-3.6, and the full train suites to units 3.7-3.12.

// Event is one train event returned by WaitForEvent. It is the production wire
// event shape, including the event cursor ID, Type, Target, SegmentID and the
// event-specific flattened fields such as Reason, Tag and NextBase.
type Event = train.Event

// wrapTrainModule applies the WithTrainConfig update on top of the production
// train module assembled by host.DefaultModules. The module itself stays the
// production train.Module; only its ConfigFor callback is wrapped so the
// update sees each project's effective train configuration. Without an update
// the module slice is returned unchanged.
func wrapTrainModule(modules []core.Module, c host.Config, clk clock.Clock, o options) []core.Module {
	if o.trainConfig == nil {
		return modules
	}
	for index, module := range modules {
		if module.Name != train.ModuleName {
			continue
		}
		configFor := func(project external.Project) (train.Config, error) {
			cfg, err := c.EffectiveTrainConfig(project)
			if err != nil {
				return train.Config{}, err
			}
			o.trainConfig(&cfg)
			normalized := cfg.Normalize()
			if err := normalized.Validate(); err != nil {
				return train.Config{}, err
			}
			return normalized, nil
		}
		out := append([]core.Module(nil), modules...)
		out[index] = train.Module(train.ModuleOptions{
			Clock:     clk,
			GitHubAPI: c.External.GitHubAPI,
			ConfigFor: configFor,
		})
		return out
	}
	return modules
}

func (h *Harness) registeredTarget(project string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.registered[strings.ToLower(project)]
}

func (h *Harness) registeredProjects() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	projects := make([]string, 0, len(h.registered))
	for project := range h.registered {
		projects = append(projects, project)
	}
	return projects
}

// SyncTrain runs one train reconciliation tick for project's target and waits
// for the tick and train background work to become idle. It resolves the
// project's train service through the manager capability, ensures the target is
// registered (the first call may read GitHub through the sandbox fake gh), then
// calls Service.Sync and Service.WaitIdle. It is bounded by ten seconds widened
// by coretest.Scale, or by the limit set with WithTimeout, which is used as
// given. The first call auto-registers the target through Service.Status; later
// calls only run a tick. Failures fail the test. SyncTrain does not advance the
// clock; use Elapse or Clock().Advance for periodic work.
func (h *Harness) SyncTrain(project, target string) {
	h.t.Helper()
	if strings.TrimSpace(project) == "" {
		h.t.Fatalf("testkit: SyncTrain requires a non-empty project")
		return
	}
	if target == "" {
		target = h.registeredTarget(project)
	}
	if target == "" {
		h.t.Fatalf("testkit: SyncTrain requires a non-empty target")
		return
	}
	manager := Resolve[train.ManagerService](h)
	limit := h.waitLimit(settleTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	svc, err := manager.Resolve(ctx, project)
	if err != nil {
		h.t.Fatalf("testkit: SyncTrain resolving project %q: %v", project, err)
		return
	}
	if _, err := svc.Status(ctx, train.StatusRequest{Target: target}); err != nil {
		h.t.Fatalf("testkit: SyncTrain ensuring target %q of project %q: %v", target, project, err)
		return
	}
	if _, err := svc.Sync(ctx, train.SyncRequest{Target: target}); err != nil {
		h.t.Fatalf("testkit: SyncTrain syncing target %q of project %q: %v", target, project, err)
		return
	}
	if err := svc.WaitIdle(ctx); err != nil {
		h.t.Fatalf("testkit: SyncTrain waiting for train idle in project %q: %v", project, err)
	}
}

// WaitTrainIdle waits until every project registered through Harness.Register
// has no pending train actor, commit, watcher or background extension work. It
// resolves each project's train service on demand and calls Service.WaitIdle,
// bounded by ten seconds widened by coretest.Scale, or by the limit set with
// WithTimeout, which is used as given. Failures fail the test. It requires the
// train module to be enabled and the service to be running.
func (h *Harness) WaitTrainIdle() {
	h.t.Helper()
	manager := Resolve[train.ManagerService](h)
	limit := h.waitLimit(settleTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	for _, project := range h.registeredProjects() {
		svc, err := manager.Resolve(ctx, project)
		if err != nil {
			h.t.Fatalf("testkit: WaitTrainIdle resolving project %q: %v", project, err)
			return
		}
		if err := svc.WaitIdle(ctx); err != nil {
			h.t.Fatalf("testkit: WaitTrainIdle waiting for project %q: %v", project, err)
			return
		}
	}
}

// WaitForEvent returns the first train event of project matching pred, scanning
// retained events in ascending cursor order and polling for new events until
// the limit expires: ten seconds widened by coretest.Scale, or the limit set
// with WithTimeout, which is used as given. It uses the project's registered
// target (or the project default target when Register was not used through the
// Harness), ensures the target exists, and reads events through the in-process
// train service rather than the MCP event stream. pred must not be nil. Errors
// and timeouts fail the test and return the zero Event.
func (h *Harness) WaitForEvent(project string, pred func(Event) bool) Event {
	h.t.Helper()
	var zero Event
	if strings.TrimSpace(project) == "" {
		h.t.Fatalf("testkit: WaitForEvent requires a non-empty project")
		return zero
	}
	if pred == nil {
		h.t.Fatalf("testkit: WaitForEvent requires a predicate")
		return zero
	}
	manager := Resolve[train.ManagerService](h)
	limit := h.waitLimit(waitForTimeout)
	deadline := time.Now().Add(limit)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	svc, err := manager.Resolve(ctx, project)
	if err != nil {
		h.t.Fatalf("testkit: WaitForEvent resolving project %q: %v", project, err)
		return zero
	}
	target := h.registeredTarget(project)
	status, err := svc.Status(ctx, train.StatusRequest{Target: target})
	if err != nil {
		h.t.Fatalf("testkit: WaitForEvent resolving target of project %q: %v", project, err)
		return zero
	}
	target = status.Target
	var since int64
	for {
		page, err := svc.Events(ctx, train.EventsRequest{
			Target: target,
			Since:  strconv.FormatInt(since, 10),
			Limit:  "1000",
		})
		if err != nil {
			if ctx.Err() != nil {
				h.t.Fatalf("testkit: WaitForEvent timed out after %s waiting for an event in project %q", limit, project)
				return zero
			}
			h.t.Fatalf("testkit: WaitForEvent reading events of project %q: %v", project, err)
			return zero
		}
		for _, event := range page.Events {
			if pred(event) {
				return event
			}
		}
		if page.HasMore {
			since = page.NextCursor
			continue
		}
		since = page.NextCursor
		if !time.Now().Before(deadline) {
			h.t.Fatalf("testkit: WaitForEvent timed out after %s waiting for an event in project %q", limit, project)
			return zero
		}
		timer := time.NewTimer(harnessPollInterval)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			h.t.Fatalf("testkit: WaitForEvent timed out after %s waiting for an event in project %q", limit, project)
			return zero
		}
	}
}
