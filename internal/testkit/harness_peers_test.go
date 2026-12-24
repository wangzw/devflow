package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
)

func harnessResolvePeers(h *Harness) (peers.Service, error) {
	h.mu.Lock()
	reg := h.registry
	h.mu.Unlock()
	if reg == nil {
		return nil, errors.New("testkit: service is not running")
	}
	return core.Resolve[peers.Service](reg)
}

func peersRegisterSession(t *testing.T, h *Harness, key, name string) map[string]json.RawMessage {
	t.Helper()
	s := h.Connect(key)
	result := s.Call("session.register", map[string]any{"name": name, "takeover": true})
	if result.Err != nil || result.Status != http.StatusOK {
		t.Fatalf("session.register = %+v, want 200", result)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(result.Body, &raw); err != nil {
		t.Fatalf("decoding session.register response %s: %v", result.Body, err)
	}
	return raw
}

func peersTopicFromResponse(t *testing.T, raw map[string]json.RawMessage) (string, bool) {
	t.Helper()
	value, ok := raw["peers_topic"]
	if !ok {
		return "", false
	}
	var topic string
	if err := json.Unmarshal(value, &topic); err != nil {
		t.Fatalf("decoding peers_topic %s: %v", value, err)
	}
	return topic, true
}

func peersProviders(modules []core.Module) []string {
	var out []string
	for _, module := range modules {
		if module.Name == peers.ModuleName {
			out = append(out, module.Name)
			continue
		}
		for _, provision := range module.Provides {
			if provision.Token == (*peers.Service)(nil) {
				out = append(out, module.Name)
				break
			}
		}
	}
	return out
}

func assertNoPeersTopicFile(t *testing.T, h *Harness) {
	t.Helper()
	path := filepath.Join(h.DataDir(), "peers.topic")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("peers.topic at %s exists or cannot be checked: %v", path, err)
	}
}

func TestHarnessWithPeersBaselineAndTopic(t *testing.T) {
	fake := &FakePeers{}
	h := NewHarness(t, WithPeers(fake), UpTo(session.ModuleName))
	h.Start()
	resolved, err := harnessResolvePeers(h)
	if err != nil {
		h.Stop()
		t.Fatalf("resolving peers service: %v", err)
	}
	if resolved != fake {
		h.Stop()
		t.Fatalf("resolved peers service = %T, want the injected FakePeers", resolved)
	}

	s := h.Connect("peers-register-key")
	result := s.Call("session.register", map[string]any{"name": "architect", "takeover": true})
	if result.Err != nil || result.Status != http.StatusOK {
		h.Stop()
		t.Fatalf("session.register = %+v, want 200", result)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(result.Body, &raw); err != nil {
		h.Stop()
		t.Fatalf("decoding session.register response %s: %v", result.Body, err)
	}
	topic, ok := peersTopicFromResponse(t, raw)
	if !ok || topic != "devflow-0123456789abcdef" {
		h.Stop()
		t.Fatalf("session.register peers_topic = %q (present %v), want default topic", topic, ok)
	}

	fake.SetTopic("")
	result = s.Call("session.rename", map[string]any{"to": "renamed-architect"})
	if result.Err != nil || result.Status != http.StatusOK {
		h.Stop()
		t.Fatalf("session.rename = %+v, want 200", result)
	}
	raw = nil
	if err := json.Unmarshal(result.Body, &raw); err != nil {
		h.Stop()
		t.Fatalf("decoding session.rename response %s: %v", result.Body, err)
	}
	if _, ok := peersTopicFromResponse(t, raw); ok {
		h.Stop()
		t.Fatal("session.rename returned peers_topic with an empty topic")
	}
	raw = peersRegisterSession(t, h, "peers-register-empty-key", "engineer")
	if _, ok := peersTopicFromResponse(t, raw); ok {
		h.Stop()
		t.Fatal("session.register returned peers_topic with an empty topic")
	}
	assertNoPeersTopicFile(t, h)
	h.Stop()
}

func TestHarnessWithPeersFiltersProductionModule(t *testing.T) {
	prodModule := func(calls *atomic.Int64, served *FakePeers) core.Module {
		return core.Module{
			Name:     peers.ModuleName,
			Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
			New: func(context.Context, *core.Registry) (any, error) {
				calls.Add(1)
				return served, nil
			},
		}
	}

	t.Run("baseline filters production module", func(t *testing.T) {
		var prodCalls atomic.Int64
		baseline := NewHarness(t, withTestModules(staticModules(prodModule(&prodCalls, &FakePeers{}))))
		baseline.Start()
		if svc, err := harnessResolvePeers(baseline); err == nil {
			baseline.Stop()
			t.Fatalf("baseline Harness resolved a production peers module %T", svc)
		}
		if got := prodCalls.Load(); got != 0 {
			baseline.Stop()
			t.Fatalf("baseline Harness constructed production peers module %d times, want 0", got)
		}
		assertNoPeersTopicFile(t, baseline)
		baseline.Stop()
	})

	t.Run("fake replaces production module", func(t *testing.T) {
		var prodCalls atomic.Int64
		fake := &FakePeers{}
		h := NewHarness(t, WithPeers(fake), withTestModules(staticModules(prodModule(&prodCalls, &FakePeers{}))), UpTo(peers.ModuleName))
		h.Start()
		resolved, err := harnessResolvePeers(h)
		if err != nil || resolved != fake {
			h.Stop()
			t.Fatalf("resolved peers service = %v, %v, want injected FakePeers", resolved, err)
		}
		if got := prodCalls.Load(); got != 0 {
			h.Stop()
			t.Fatalf("Harness constructed production peers module %d times, want 0", got)
		}
		modules := h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
		if providers := peersProviders(modules); len(providers) != 1 || providers[0] != peers.ModuleName {
			h.Stop()
			t.Fatalf("peers providers with UpTo(peers) = %v, want one peers module", providers)
		}
		if modules[0].Name != peers.ModuleName {
			h.Stop()
			t.Fatalf("first module = %q, want peers provider first", modules[0].Name)
		}
		h.Restart(UpTo(""))
		if got := prodCalls.Load(); got != 0 {
			h.Stop()
			t.Fatalf("Harness after Restart constructed production peers module %d times, want 0", got)
		}
		resolved, err = harnessResolvePeers(h)
		if err != nil || resolved != fake {
			h.Stop()
			t.Fatalf("resolved peers service after full Restart = %v, %v, want injected FakePeers", resolved, err)
		}
		modules = h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
		if providers := peersProviders(modules); len(providers) != 1 || providers[0] != peers.ModuleName || modules[0].Name != peers.ModuleName {
			h.Stop()
			t.Fatalf("peers providers after full Restart = %v (first %q), want one first peers module", providers, modules[0].Name)
		}
		h.Stop()
	})

	t.Run("UpTo external keeps one fake provider", func(t *testing.T) {
		fake := &FakePeers{}
		h := NewHarness(t, WithPeers(fake), UpTo("external"))
		h.Start()
		if resolved, err := harnessResolvePeers(h); err != nil || resolved != fake {
			h.Stop()
			t.Fatalf("resolved peers service with UpTo(external) = %v, %v, want injected FakePeers", resolved, err)
		}
		modules := h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
		if providers := peersProviders(modules); len(providers) != 1 || providers[0] != peers.ModuleName || modules[0].Name != peers.ModuleName {
			h.Stop()
			t.Fatalf("peers providers with UpTo(external) = %v (first %q), want one first peers module", providers, modules[0].Name)
		}
		h.Stop()
	})

	t.Run("WithConfig does not enable peers", func(t *testing.T) {
		h := NewHarness(t, WithConfig(func(*host.Config) {}))
		h.Start()
		if svc, err := harnessResolvePeers(h); err == nil {
			h.Stop()
			t.Fatalf("WithConfig Harness resolved a peers provider %T", svc)
		}
		modules := h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
		if providers := peersProviders(modules); len(providers) != 0 {
			h.Stop()
			t.Fatalf("WithConfig Harness modules provide peers: %v", providers)
		}
		h.Stop()
	})
}

func TestHarnessWithPeersRestart(t *testing.T) {
	var initialCallbacks, oldCallbacks, newCallbacks atomic.Int64
	fake := &FakePeers{}
	fake.SetTopic("devflow-initial")
	fake.OnRegistered(func() { initialCallbacks.Add(1) })
	fake.SetRegistered(true)
	if got := initialCallbacks.Load(); got != 1 {
		t.Fatalf("pre-Start callback count = %d, want 1", got)
	}

	h := NewHarness(t, WithPeers(fake), UpTo(session.ModuleName))
	h.Start()
	if !fake.Registered() {
		h.Stop()
		t.Fatal("initial Start did not keep registration set before Start")
	}
	raw := peersRegisterSession(t, h, "peers-restart-first-key", "architect")
	if topic, ok := peersTopicFromResponse(t, raw); !ok || topic != "devflow-initial" {
		h.Stop()
		t.Fatalf("initial register peers_topic = %q (present %v), want devflow-initial", topic, ok)
	}
	fake.SetMembers("alice")
	fake.FailSend("blocked", peers.ErrNotFound)
	if err := fake.Send(context.Background(), "alice", "before"); err != nil {
		h.Stop()
		t.Fatalf("Send before Restart: %v", err)
	}
	if _, err := fake.Members(context.Background()); err != nil {
		h.Stop()
		t.Fatalf("Members before Restart: %v", err)
	}
	fake.OnRegistered(func() { oldCallbacks.Add(1) })

	h.Restart()
	if resolved, err := harnessResolvePeers(h); err != nil || resolved != fake {
		h.Stop()
		t.Fatalf("resolved peers service after Restart = %v, %v, want same FakePeers", resolved, err)
	}
	if fake.Registered() {
		h.Stop()
		t.Fatal("Restart did not reset FakePeers registration")
	}
	if got := fake.Topic(); got != "devflow-initial" {
		h.Stop()
		t.Fatalf("Restart did not preserve topic: %q", got)
	}
	if len(fake.Sent()) != 1 || len(fake.Listed()) != 1 {
		h.Stop()
		t.Fatalf("Restart did not preserve records: Sent=%d Listed=%d", len(fake.Sent()), len(fake.Listed()))
	}
	raw = peersRegisterSession(t, h, "peers-restart-second-key", "engineer")
	if topic, ok := peersTopicFromResponse(t, raw); !ok || topic != "devflow-initial" {
		h.Stop()
		t.Fatalf("post-Restart register peers_topic = %q (present %v), want devflow-initial", topic, ok)
	}

	fake.OnRegistered(func() { newCallbacks.Add(1) })
	fake.SetRegistered(true)
	if !fake.Registered() {
		h.Stop()
		t.Fatal("FakePeers not registered after post-Restart SetRegistered(true)")
	}
	if got := initialCallbacks.Load(); got != 1 {
		h.Stop()
		t.Fatalf("old pre-Start callback ran after Restart: count %d, want 1", got)
	}
	if got := oldCallbacks.Load(); got != 0 {
		h.Stop()
		t.Fatalf("old callback registered before Restart ran: count %d, want 0", got)
	}
	if got := newCallbacks.Load(); got != 1 {
		h.Stop()
		t.Fatalf("new callback count after Restart = %d, want 1", got)
	}
	members, err := fake.Members(context.Background())
	if err != nil || len(members) != 1 || members[0] != "alice" {
		h.Stop()
		t.Fatalf("Members after Restart = %v, %v, want [alice]", members, err)
	}
	if err := fake.Send(context.Background(), "blocked", "no"); !errors.Is(err, peers.ErrNotFound) {
		h.Stop()
		t.Fatalf("FailSend not preserved across Restart: %v", err)
	}
	now := h.Clock().Now()
	if err := fake.Send(context.Background(), "alice", "after"); err != nil {
		h.Stop()
		t.Fatalf("Send after Restart: %v", err)
	}
	if got := fake.Sent()[len(fake.Sent())-1].SentAt; !got.Equal(now) {
		h.Stop()
		t.Fatalf("SentAt after Restart = %v, want manual clock %v", got, now)
	}

	h.Restart()
	if resolved, err := harnessResolvePeers(h); err != nil || resolved != fake {
		h.Stop()
		t.Fatalf("Restart without WithPeers did not keep fake: %v, %v", resolved, err)
	}

	other := &FakePeers{}
	other.SetTopic("devflow-other")
	h.Restart(WithPeers(other))
	if resolved, err := harnessResolvePeers(h); err != nil || resolved != other {
		h.Stop()
		t.Fatalf("Restart(WithPeers(other)) resolved %v, %v", resolved, err)
	}
	raw = peersRegisterSession(t, h, "peers-restart-other-key", "reviewer")
	if topic, ok := peersTopicFromResponse(t, raw); !ok || topic != "devflow-other" {
		h.Stop()
		t.Fatalf("register with other fake peers_topic = %q (present %v), want devflow-other", topic, ok)
	}
	h.Restart()
	if resolved, err := harnessResolvePeers(h); err != nil || resolved != other {
		h.Stop()
		t.Fatalf("Restart without WithPeers did not keep replacement fake: %v, %v", resolved, err)
	}

	h.Restart(WithPeers(nil))
	if svc, err := harnessResolvePeers(h); err == nil {
		h.Stop()
		t.Fatalf("Restart(WithPeers(nil)) still resolved peers service %T", svc)
	}
	raw = peersRegisterSession(t, h, "peers-restart-nil-key", "auditor")
	if _, ok := peersTopicFromResponse(t, raw); ok {
		h.Stop()
		t.Fatal("session.register returned peers_topic after WithPeers(nil)")
	}
	modules := h.modulesFor(h.Config(), h.currentClock(), h.opts, nil)
	if providers := peersProviders(modules); len(providers) != 0 {
		h.Stop()
		t.Fatalf("WithPeers(nil) modules still provide peers: %v", providers)
	}
	assertNoPeersTopicFile(t, h)
	h.Stop()
}

func TestHarnessWithPeersClock(t *testing.T) {
	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	fake := &FakePeers{}
	h := NewHarness(t, WithPeers(fake), WithClockStart(start), UpTo(session.ModuleName))
	h.Start()
	fake.SetRegistered(true)
	fake.SetMembers("alice")
	if err := fake.Send(context.Background(), "alice", "first"); err != nil {
		h.Stop()
		t.Fatalf("Send: %v", err)
	}
	if _, err := fake.Members(context.Background()); err != nil {
		h.Stop()
		t.Fatalf("Members: %v", err)
	}
	if got := fake.Sent()[0].SentAt; !got.Equal(start) {
		h.Stop()
		t.Fatalf("SentAt = %v, want clock start %v", got, start)
	}
	if got := fake.Listed()[0]; !got.Equal(start) {
		h.Stop()
		t.Fatalf("Listed = %v, want clock start %v", got, start)
	}
	later := start.Add(90 * time.Second)
	h.Clock().Advance(90 * time.Second)
	if err := fake.Send(context.Background(), "alice", "second"); err != nil {
		h.Stop()
		t.Fatalf("second Send: %v", err)
	}
	if _, err := fake.Members(context.Background()); err != nil {
		h.Stop()
		t.Fatalf("second Members: %v", err)
	}
	if got := fake.Sent()[1].SentAt; !got.Equal(later) {
		h.Stop()
		t.Fatalf("second SentAt = %v, want %v", got, later)
	}
	if got := fake.Listed()[1]; !got.Equal(later) {
		h.Stop()
		t.Fatalf("second Listed = %v, want %v", got, later)
	}
	h.Stop()
}
