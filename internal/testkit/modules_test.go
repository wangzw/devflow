package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

// TestModulesAllRegisterAndSettle checks that assembling every module allows
// registering a project and Settle to return.
func TestModulesAllRegisterAndSettle(t *testing.T) {
	h := NewHarness(t, WithTrain())
	h.Start()
	if !h.Config().TrainEnabled {
		t.Fatal("WithTrain did not enable train in the production configuration")
	}
	h.Register("acme/widget")
	h.Settle()
	h.Stop()
}

// TestHarnessDefaultExcludesTrain checks the baseline-off Harness leaves train
// disabled in its explicit configuration even though production LoadConfig
// defaults it on, and omits its tools.
func TestHarnessDefaultExcludesTrain(t *testing.T) {
	h := NewHarness(t)
	h.Start()
	if h.Config().TrainEnabled {
		t.Fatal("default Harness enabled train in the production configuration")
	}
	got := listMCPTools(t, h)
	if extra := overlappingTools(got, trainTools(t)); len(extra) > 0 {
		t.Fatalf("default Harness exposed train tools %v", extra)
	}
	h.Stop()
}

// TestHarnessDefaultExcludesObserve checks the baseline-off Harness leaves
// observe disabled in its explicit configuration even though production
// LoadConfig defaults it on, and exposes no observe routes.
func TestHarnessDefaultExcludesObserve(t *testing.T) {
	h := NewHarness(t)
	h.Start()
	cfg := h.Config()
	if cfg.Observe.Enabled || cfg.Observe.Metrics {
		t.Fatalf("baseline-off Harness observe = enabled %v metrics %v, want false/false", cfg.Observe.Enabled, cfg.Observe.Metrics)
	}
	status, body := harnessHTTPGet(t, h.URL()+"/api/v1/observe/trains")
	if status != http.StatusNotFound {
		t.Fatalf("GET /api/v1/observe/trains = %d, want 404 with observe disabled; body %s", status, body)
	}
	h.Stop()
}

// TestHarnessDefaultExcludesPeers checks the baseline-off Harness assembles no
// peers provider, omits peers_topic from session responses and creates no
// peers.topic file; WithPeers(nil) explicitly keeps peers closed.
func TestHarnessDefaultExcludesPeers(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{name: "default"},
		{name: "WithPeers nil", opts: []Option{WithPeers(nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHarness(t, tc.opts...)
			h.Start()
			if svc, err := harnessResolvePeers(h); err == nil {
				h.Stop()
				t.Fatalf("default Harness resolved peers service %T, want no provider", svc)
			}
			modules := h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
			if providers := peersProviders(modules); len(providers) != 0 {
				h.Stop()
				t.Fatalf("default Harness modules provide peers: %v", providers)
			}
			raw := peersRegisterSession(t, h, "default-peers-register-key", "architect")
			if _, ok := peersTopicFromResponse(t, raw); ok {
				h.Stop()
				t.Fatal("default session.register returned peers_topic")
			}
			assertNoPeersTopicFile(t, h)
			h.Stop()
		})
	}
}

// TestHarnessWithTrainIncludesTrain checks WithTrain enables the production
// train configuration gate, includes its tools, and survives Restart.
func TestHarnessWithTrainIncludesTrain(t *testing.T) {
	h := NewHarness(t, WithTrain())
	h.Start()
	if !h.Config().TrainEnabled {
		t.Fatal("WithTrain did not set TrainEnabled in the production configuration")
	}
	want := trainTools(t)
	if len(want) == 0 {
		t.Fatal("trainTools returned no train tools")
	}
	if missing := missingTools(listMCPTools(t, h), want); len(missing) > 0 {
		t.Fatalf("Harness with train missing tools %v", missing)
	}
	h.Restart()
	if !h.Config().TrainEnabled {
		t.Fatal("WithTrain did not keep TrainEnabled across Restart")
	}
	if missing := missingTools(listMCPTools(t, h), want); len(missing) > 0 {
		t.Fatalf("Harness after Restart with train missing tools %v", missing)
	}
	h.Stop()
}

// TestHarnessWithConfigTrainEnabledIncludesTrain checks WithConfig enabling
// TrainEnabled exercises the same production configuration path as WithTrain.
func TestHarnessWithConfigTrainEnabledIncludesTrain(t *testing.T) {
	h := NewHarness(t, WithConfig(func(c *host.Config) { c.TrainEnabled = true }))
	h.Start()
	if !h.Config().TrainEnabled {
		t.Fatal("WithConfig did not set TrainEnabled in the production configuration")
	}
	want := trainTools(t)
	if missing := missingTools(listMCPTools(t, h), want); len(missing) > 0 {
		t.Fatalf("Harness with TrainEnabled via WithConfig missing tools %v", missing)
	}
	h.Restart()
	if !h.Config().TrainEnabled {
		t.Fatal("WithConfig did not keep TrainEnabled across Restart")
	}
	if missing := missingTools(listMCPTools(t, h), want); len(missing) > 0 {
		t.Fatalf("Harness after Restart with TrainEnabled via WithConfig missing tools %v", missing)
	}
	h.Stop()
}

func trainTools(t *testing.T) []string {
	t.Helper()
	var modules []core.Module
	for _, module := range host.DefaultModules(host.Config{TrainEnabled: true}, clock.Real()) {
		if module.Name == train.ModuleName {
			modules = append(modules, module)
		}
	}
	if len(modules) == 0 {
		t.Fatal("train module is not in DefaultModules with TrainEnabled")
	}
	return moduleTools(modules)
}

// TestModulesUpToStartsAndToolsFollowCutoff checks that every UpTo cutoff
// starts, exposes the tools of the modules within the cutoff, and exposes none
// of the tools of modules beyond it.
func TestModulesUpToStartsAndToolsFollowCutoff(t *testing.T) {
	modules := host.DefaultModules(host.Config{TrainEnabled: true}, clock.Real())
	cuts := []string{
		external.ModuleName,
		session.ModuleName,
		ledger.ModuleName,
		notify.ModuleName,
		reconcile.ModuleName,
	}

	h := NewHarness(t, WithTrain(), UpTo(cuts[0]))
	h.Start()
	if !h.Config().TrainEnabled {
		t.Fatal("WithTrain did not set TrainEnabled in the production configuration")
	}
	for i, cut := range cuts {
		if i > 0 {
			h.Restart(UpTo(cut))
		}
		index := -1
		for j, module := range modules {
			if module.Name == cut {
				index = j
				break
			}
		}
		if index < 0 {
			t.Fatalf("module %q is not in DefaultModules", cut)
		}
		present := moduleTools(modules[:index+1])
		absent := moduleTools(modules[index+1:])
		got := listMCPTools(t, h)
		if missing := missingTools(got, present); len(missing) > 0 {
			t.Fatalf("tools with UpTo(%q) = %v, missing %v", cut, got, missing)
		}
		if extra := overlappingTools(got, absent); len(extra) > 0 {
			t.Fatalf("tools with UpTo(%q) = %v, exposed tools beyond cutoff %v", cut, got, extra)
		}
	}

	allTools := moduleTools(modules)
	h.Restart(UpTo(""))
	got := listMCPTools(t, h)
	if missing := missingTools(got, allTools); len(missing) > 0 {
		t.Fatalf("tools with all modules = %v, missing %v", got, missing)
	}
	h.Stop()
}

func moduleTools(modules []core.Module) []string {
	seen := map[string]struct{}{}
	var tools []string
	for _, module := range modules {
		for _, resource := range module.Resources {
			operations, ok := resource.(speedhttp.Operations)
			if !ok {
				continue
			}
			for _, operation := range operations {
				descriptor := operation.Descriptor()
				if descriptor.Tool == nil {
					continue
				}
				if _, ok := seen[descriptor.ID]; ok {
					continue
				}
				seen[descriptor.ID] = struct{}{}
				tools = append(tools, descriptor.ID)
			}
		}
	}
	slices.Sort(tools)
	return tools
}

func missingTools(got, want []string) []string {
	set := make(map[string]struct{}, len(got))
	for _, tool := range got {
		set[tool] = struct{}{}
	}
	var missing []string
	for _, tool := range want {
		if _, ok := set[tool]; !ok {
			missing = append(missing, tool)
		}
	}
	return missing
}

func overlappingTools(got, disallowed []string) []string {
	disallowedSet := make(map[string]struct{}, len(disallowed))
	for _, tool := range disallowed {
		disallowedSet[tool] = struct{}{}
	}
	var overlapping []string
	for _, tool := range got {
		if _, ok := disallowedSet[tool]; ok {
			overlapping = append(overlapping, tool)
		}
	}
	return overlapping
}

// TestHarnessUpToMatchesModuleName checks that UpTo cuts the module list by
// Module.Name, including when the list is reordered or contains new modules.
func TestHarnessUpToMatchesModuleName(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	record := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, name)
	}
	module := func(name string) core.Module {
		return core.Module{
			Name: name,
			New: func(context.Context, *core.Registry) (any, error) {
				record(name)
				return struct{}{}, nil
			},
		}
	}
	shuffled := []core.Module{
		module(notify.ModuleName),
		module("dashboard"),
		module(ledger.ModuleName),
		module(session.ModuleName),
		module(external.ModuleName),
		module("webui-test"),
		module(reconcile.ModuleName),
	}
	check := func(want ...string) {
		t.Helper()
		mu.Lock()
		got := append([]string(nil), seen...)
		seen = nil
		mu.Unlock()
		slices.Sort(got)
		wantSorted := append([]string(nil), want...)
		slices.Sort(wantSorted)
		if !slices.Equal(got, wantSorted) {
			t.Fatalf("assembled modules = %v, want %v", got, want)
		}
	}

	h := NewHarness(t, withTestModules(staticModules(shuffled...)), UpTo(ledger.ModuleName))
	h.Start()
	check(notify.ModuleName, "dashboard", ledger.ModuleName)
	h.Restart(UpTo(session.ModuleName))
	check(notify.ModuleName, "dashboard", ledger.ModuleName, session.ModuleName)
	h.Restart(UpTo("dashboard"))
	check(notify.ModuleName, "dashboard")
	h.Restart(UpTo(""))
	check(notify.ModuleName, "dashboard", ledger.ModuleName, session.ModuleName, external.ModuleName, "webui-test", reconcile.ModuleName)
	h.Stop()
}

func listMCPTools(t *testing.T, h *Harness) []string {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.URL()+"/mcp",
		bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)))
	if err != nil {
		t.Fatalf("building tools/list request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2025-11-25")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("posting tools/list: %v", err)
	}
	raw, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading tools/list response: %v", readErr)
	}
	if closeErr != nil {
		t.Errorf("closing tools/list response: %v", closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tools/list answered %d, want 200; body %s", response.StatusCode, raw)
	}
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decoding tools/list response %s: %v", raw, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("tools/list returned error %s", envelope.Error)
	}
	names := make([]string, 0, len(envelope.Result.Tools))
	for _, tool := range envelope.Result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

type ledgerCreated struct {
	Items []struct {
		ID    int64   `json:"id"`
		Kind  string  `json:"kind"`
		Title string  `json:"title"`
		Issue *string `json:"issue"`
	} `json:"items"`
}

// TestModulesRegisterSessionCreateReadAndRestart checks that the real modules
// register a project and session, create an item, read it through ledger.Service
// and survive Kill and Restart with the session still registered.
func TestModulesRegisterSessionCreateReadAndRestart(t *testing.T) {
	h := NewHarness(t, UpTo(ledger.ModuleName))
	h.Start()
	h.Register("acme/widget")
	h.Settle()
	first := h.Session("acme/widget", "architect")

	var created ledgerCreated
	first.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "First task", "issue": 41}},
	}, &created)
	if len(created.Items) != 1 {
		t.Fatalf("ledger.create returned %d items, want 1", len(created.Items))
	}
	firstItem := created.Items[0]
	if firstItem.ID == 0 || firstItem.Title != "First task" {
		t.Fatalf("ledger.create item = %+v, want non-zero ID and title First task", firstItem)
	}
	checkTaskItem(t, h, ledger.ItemID(firstItem.ID), "First task", 41)

	h.Kill()
	h.Restart()
	h.Settle()

	var second ledgerCreated
	first.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "Second task", "issue": 42}},
	}, &second)
	if len(second.Items) != 1 {
		t.Fatalf("ledger.create after restart returned %d items, want 1", len(second.Items))
	}
	checkTaskItem(t, h, ledger.ItemID(firstItem.ID), "First task", 41)
	checkTaskItem(t, h, ledger.ItemID(second.Items[0].ID), "Second task", 42)
	h.Stop()
}

func checkTaskItem(t *testing.T, h *Harness, id ledger.ItemID, title string, issue int) {
	t.Helper()
	svc := Resolve[ledger.Service](h)
	db := h.DB()
	item, err := svc.Get(db, id)
	if err != nil {
		t.Fatalf("ledger.Service.Get(%d): %v", id, err)
	}
	if item.ID != id || item.Kind != ledger.KindTask || item.Title != title || item.Issue != issue {
		t.Fatalf("ledger.Service.Get(%d) = %+v, want task %q with issue %d", id, item, title, issue)
	}
	if item.Project == 0 {
		t.Fatalf("ledger.Service.Get(%d) has zero project", id)
	}
	if item.Status == "" {
		t.Fatalf("ledger.Service.Get(%d) has no status", id)
	}
	byIssue, err := svc.ByIssue(db, item.Project, issue)
	if err != nil {
		t.Fatalf("ledger.Service.ByIssue(%d, %d): %v", item.Project, issue, err)
	}
	if byIssue.ID != id {
		t.Fatalf("ledger.Service.ByIssue(%d, %d) = item %d, want %d", item.Project, issue, byIssue.ID, id)
	}
}

// TestModulesSessionTakeover checks that registering a second session with the
// same name while the first is still online succeeds, and the first session's
// next call reports taken-over.
func TestModulesSessionTakeover(t *testing.T) {
	h := NewHarness(t, UpTo(ledger.ModuleName))
	h.Start()
	h.Register("acme/widget")

	old := h.Session("acme/widget", "engineer-1")
	current := h.Session("acme/widget", "engineer-1")
	if old.Key() == current.Key() {
		t.Fatalf("takeover reused the displaced session key %q", old.Key())
	}
	result := old.Call("ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "After takeover"}},
	})
	if result.Err != nil {
		t.Fatalf("displaced session Call failed: %v", result.Err)
	}
	if result.Status != http.StatusConflict || result.Code != string(apperr.TakenOver) {
		t.Fatalf("displaced session Call = (%d, %q, %s), want 409 taken-over",
			result.Status, result.Code, result.Body)
	}
	current.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "From current session"}},
	}, nil)
	h.Stop()
}
