package testkit

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHarnessWaitNotify(t *testing.T) {
	t.Run("polls until match and only sends after", func(t *testing.T) {
		t.Parallel()
		const matchResponse = `{"notifications":[{"number":13,"at":"2026-12-16T15:02:10+08:00","project":"","event":"unit-landed","item":null,"text":"matched","recipients":["architect"]}],"last":13,"wake":true}`
		state := &sessionTestMCP{}
		var calls atomic.Int64
		var mu sync.Mutex
		var recorded []map[string]json.RawMessage
		state.add("notify.events", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"after": map[string]any{"type": "integer"},
				"woken": map[string]any{"type": "integer"},
			},
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := map[string]json.RawMessage{}
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return sessionTestError(err.Error()), nil
				}
			}
			mu.Lock()
			recorded = append(recorded, args)
			mu.Unlock()
			if calls.Add(1) < 3 {
				return sessionTestText(`{"notifications":[],"wake":false}`), nil
			}
			return sessionTestText(matchResponse), nil
		})
		srv := state.start(t, "")
		s := Connect(t, srv.URL, "wait-notify-key")
		t.Cleanup(s.Exit)
		h := &Harness{t: t, opts: options{timeout: 2 * time.Second}}
		list := h.WaitNotify("notification 13", s, 12, func(list NotificationList) bool {
			return len(list.Notifications) == 1 && list.Notifications[0].Number == 13
		})
		if len(list.Notifications) != 1 || list.Notifications[0].Number != 13 || list.Last != 13 || !list.Wake {
			t.Fatalf("WaitNotify result = %+v, want notification 13, last 13, wake true", list)
		}
		mu.Lock()
		gotArgs := append([]map[string]json.RawMessage(nil), recorded...)
		mu.Unlock()
		if len(gotArgs) < 3 {
			t.Fatalf("notify.events calls = %d, want at least 3 polls", len(gotArgs))
		}
		for i, args := range gotArgs {
			if len(args) != 1 {
				t.Errorf("call %d arguments = %v, want only after", i, args)
			}
			raw, ok := args["after"]
			if !ok {
				t.Errorf("call %d omitted after: %v", i, args)
				continue
			}
			var after int64
			if err := json.Unmarshal(raw, &after); err != nil || after != 12 {
				t.Errorf("call %d after = %s (err %v), want 12", i, raw, err)
			}
			if _, ok := args["woken"]; ok {
				t.Errorf("call %d sent woken argument: %v", i, args)
			}
		}
	})

	t.Run("nil arguments fail", func(t *testing.T) {
		t.Parallel()
		rec := newHarnessTB(t)
		h := &Harness{t: rec, opts: options{timeout: time.Second}}
		runInHarnessGoroutine(func() {
			h.WaitNotify("nil session", nil, 0, func(NotificationList) bool { return true })
		})
		if !rec.didFail() {
			t.Fatal("WaitNotify with nil session did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "requires a session") {
			t.Fatalf("nil session failure = %q, want it to say requires a session", message)
		}

		rec = newHarnessTB(t)
		h = &Harness{t: rec, opts: options{timeout: time.Second}}
		s := &FakeSession{t: rec}
		runInHarnessGoroutine(func() {
			h.WaitNotify("nil match", s, 0, nil)
		})
		if !rec.didFail() {
			t.Fatal("WaitNotify with nil match did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "requires a match") {
			t.Fatalf("nil match failure = %q, want it to say requires a match", message)
		}
	})

	t.Run("timeout reports what and last response", func(t *testing.T) {
		t.Parallel()
		state := &sessionTestMCP{}
		var mu sync.Mutex
		var recorded []map[string]json.RawMessage
		state.add("notify.events", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"after": map[string]any{"type": "integer"},
			},
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := map[string]json.RawMessage{}
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return sessionTestError(err.Error()), nil
				}
			}
			mu.Lock()
			recorded = append(recorded, args)
			mu.Unlock()
			return sessionTestText(`{"notifications":[],"wake":false}`), nil
		})
		srv := state.start(t, "")
		rec := newHarnessTB(t)
		// Warm the MCP connection and tool listing before the timed wait so
		// connection setup is outside WaitNotify's deadline. Each poll still
		// performs tools/list and notify.events, which under -race and parallel
		// load needs more than a few milliseconds of real time.
		s := newFakeSession(rec, srv.URL, "wait-notify-timeout-key")
		if _, err := s.Tools(); err != nil {
			t.Fatalf("warming wait-notify session: %v", err)
		}
		h := &Harness{t: rec, opts: options{timeout: 500 * time.Millisecond}}
		runInHarnessGoroutine(func() {
			defer s.Exit()
			h.WaitNotify("matching notification", s, 5, func(NotificationList) bool { return false })
		})
		if !rec.didFail() {
			t.Fatal("WaitNotify did not fail on timeout")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		for _, want := range []string{"matching notification", "0 notifications", "after=5"} {
			if !strings.Contains(message, want) {
				t.Errorf("timeout failure = %q, want it to mention %q", message, want)
			}
		}
		mu.Lock()
		gotArgs := append([]map[string]json.RawMessage(nil), recorded...)
		mu.Unlock()
		if len(gotArgs) == 0 {
			t.Fatal("WaitNotify did not poll notify.events")
		}
		for i, args := range gotArgs {
			if _, ok := args["woken"]; ok {
				t.Errorf("timeout poll %d sent woken: %v", i, args)
			}
		}
	})

	t.Run("timeout interrupts hanging poll", func(t *testing.T) {
		t.Parallel()
		state := &sessionTestMCP{}
		state.add("notify.events", nil, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(3 * time.Second):
				return sessionTestText(`{"notifications":[],"wake":false}`), nil
			}
		})
		srv := state.start(t, "")
		rec := newHarnessTB(t)
		h := &Harness{t: rec, opts: options{timeout: 30 * time.Millisecond}}
		started := time.Now()
		runInHarnessGoroutine(func() {
			s := newFakeSession(rec, srv.URL, "wait-notify-hang-key")
			defer s.Exit()
			h.WaitNotify("hanging notification", s, 9, func(NotificationList) bool { return true })
		})
		elapsed := time.Since(started)
		if !rec.didFail() {
			t.Fatal("WaitNotify did not fail on a hanging poll timeout")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		for _, want := range []string{"hanging notification", "0 notifications", "after=9"} {
			if !strings.Contains(message, want) {
				t.Errorf("hanging timeout failure = %q, want it to mention %q", message, want)
			}
		}
		if elapsed > 2*time.Second {
			t.Fatalf("WaitNotify took %s to interrupt a hanging poll under a 30ms timeout", elapsed)
		}
	})

	t.Run("does not swallow session failure", func(t *testing.T) {
		t.Parallel()
		state := &sessionTestMCP{}
		state.add("notify.events", nil, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return sessionTestError(`{"type":"urn:devflow:not-registered","title":"Unauthorized","status":401,"detail":"session is not registered"}`), nil
		})
		srv := state.start(t, "")
		rec := newHarnessTB(t)
		h := &Harness{t: rec, opts: options{timeout: time.Second}}
		runInHarnessGoroutine(func() {
			s := newFakeSession(rec, srv.URL, "wait-notify-error-key")
			defer s.Exit()
			h.WaitNotify("session error", s, 0, func(NotificationList) bool { return true })
		})
		if !rec.didFail() {
			t.Fatal("WaitNotify swallowed the FakeSession failure")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		if !strings.Contains(message, "notify.events") || !strings.Contains(message, "401") {
			t.Fatalf("failure output = %q, want notify.events and status 401", message)
		}
	})

	t.Run("manual clock and Restart", func(t *testing.T) {
		h := NewHarness(t, WithTimeout(2*time.Second), UpTo("notify"))
		h.Start()
		session := h.Session("", "solo")
		start := h.Clock().Now()
		list := h.WaitNotify("empty baseline query", session, 0, func(list NotificationList) bool {
			return len(list.Notifications) == 0
		})
		if len(list.Notifications) != 0 {
			h.Stop()
			t.Fatalf("WaitNotify baseline result = %+v, want empty", list)
		}
		if now := h.Clock().Now(); !now.Equal(start) {
			h.Stop()
			t.Fatalf("WaitNotify advanced manual clock from %v to %v", start, now)
		}
		advanced := start.Add(time.Second)
		h.Clock().Advance(time.Second)
		list = h.WaitNotify("empty after advance", session, 3, func(list NotificationList) bool {
			return len(list.Notifications) == 0
		})
		if len(list.Notifications) != 0 {
			h.Stop()
			t.Fatalf("WaitNotify after advance result = %+v, want empty", list)
		}
		if now := h.Clock().Now(); !now.Equal(advanced) {
			h.Stop()
			t.Fatalf("WaitNotify advanced manual clock from %v to %v", advanced, now)
		}
		h.Restart()
		restarted := h.Session("", "solo-restarted")
		list = h.WaitNotify("empty after restart", restarted, 0, func(list NotificationList) bool {
			return len(list.Notifications) == 0
		})
		if len(list.Notifications) != 0 {
			h.Stop()
			t.Fatalf("WaitNotify after Restart result = %+v, want empty", list)
		}
		if now := h.Clock().Now(); !now.Equal(advanced) {
			h.Stop()
			t.Fatalf("WaitNotify after Restart advanced manual clock from %v to %v", advanced, now)
		}
		h.Stop()
	})
}

func TestHarnessWaitPeersMessage(t *testing.T) {
	t.Run("returns first match without changing fake state", func(t *testing.T) {
		t.Parallel()
		fake := &FakePeers{}
		fake.SetRegistered(true)
		ctx := context.Background()
		if err := fake.Send(ctx, "alice", "first"); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if err := fake.Send(ctx, "bob", "second"); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if err := fake.Send(ctx, "alice", "third"); err != nil {
			t.Fatalf("Send: %v", err)
		}
		fake.SetRegistered(false)
		before := fake.Sent()
		h := &Harness{t: t, opts: options{timeout: time.Second}}
		got := h.WaitPeersMessage("bob message", fake, func(m PeersMessage) bool {
			return m.Address == "bob"
		})
		if got.Address != "bob" || got.Text != "second" {
			t.Fatalf("WaitPeersMessage = %+v, want bob/second", got)
		}
		first := h.WaitPeersMessage("first alice message", fake, func(m PeersMessage) bool {
			return m.Address == "alice"
		})
		if first.Text != "first" {
			t.Fatalf("WaitPeersMessage first alice = %+v, want first", first)
		}
		after := fake.Sent()
		if len(after) != len(before) {
			t.Fatalf("WaitPeersMessage changed Sent: before %d after %d", len(before), len(after))
		}
		for i := range before {
			if after[i] != before[i] {
				t.Fatalf("WaitPeersMessage changed Sent[%d]: %+v -> %+v", i, before[i], after[i])
			}
		}
		if fake.Registered() {
			t.Fatal("WaitPeersMessage changed registration state")
		}
		if len(fake.Listed()) != 0 {
			t.Fatalf("WaitPeersMessage recorded Listed %v", fake.Listed())
		}
	})

	t.Run("timeout reports what and recent messages", func(t *testing.T) {
		t.Parallel()
		rec := newHarnessTB(t)
		h := &Harness{t: rec, opts: options{timeout: 30 * time.Millisecond}}
		fake := &FakePeers{}
		fake.SetRegistered(true)
		for _, text := range []string{"zero", "one", "two", "three", "four", "five"} {
			if err := fake.Send(context.Background(), "alice", text); err != nil {
				t.Fatalf("Send %q: %v", text, err)
			}
		}
		runInHarnessGoroutine(func() {
			h.WaitPeersMessage("bob message", fake, func(m PeersMessage) bool { return m.Address == "bob" })
		})
		if !rec.didFail() {
			t.Fatal("WaitPeersMessage did not fail on timeout")
		}
		message := strings.Join(rec.failureMessages(), "\n")
		for _, want := range []string{"bob message", `alice "five" at `, "...(2 earlier)"} {
			if !strings.Contains(message, want) {
				t.Errorf("timeout failure = %q, want it to mention %q", message, want)
			}
		}
		for _, unwanted := range []string{`alice "zero"`, `alice "one"`} {
			if strings.Contains(message, unwanted) {
				t.Errorf("timeout failure = %q, should not mention old message %q", message, unwanted)
			}
		}
	})

	t.Run("retries after later matching message", func(t *testing.T) {
		t.Parallel()
		fake := &FakePeers{}
		fake.SetRegistered(true)
		if err := fake.Send(context.Background(), "alice", "first"); err != nil {
			t.Fatalf("Send: %v", err)
		}
		h := &Harness{t: t, opts: options{timeout: 2 * time.Second}}
		firstPoll := make(chan struct{})
		var once sync.Once
		result := make(chan PeersMessage, 1)
		go func() {
			result <- h.WaitPeersMessage("late message", fake, func(m PeersMessage) bool {
				if m.Text == "first" {
					once.Do(func() { close(firstPoll) })
				}
				return m.Text == "late"
			})
		}()
		select {
		case <-firstPoll:
		case <-time.After(time.Second):
			t.Fatal("WaitPeersMessage did not poll the existing message")
		}
		if err := fake.Send(context.Background(), "alice", "late"); err != nil {
			t.Fatalf("Send late: %v", err)
		}
		select {
		case got := <-result:
			if got.Address != "alice" || got.Text != "late" {
				t.Fatalf("WaitPeersMessage result = %+v, want alice/late", got)
			}
		case <-time.After(time.Second):
			t.Fatal("WaitPeersMessage did not retry and return the later matching message")
		}
	})

	t.Run("nil arguments fail", func(t *testing.T) {
		t.Parallel()
		rec := newHarnessTB(t)
		h := &Harness{t: rec, opts: options{timeout: time.Second}}
		runInHarnessGoroutine(func() {
			h.WaitPeersMessage("nil peers", nil, func(PeersMessage) bool { return true })
		})
		if !rec.didFail() {
			t.Fatal("WaitPeersMessage with nil peers did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "requires a peers fake") {
			t.Fatalf("nil peers failure = %q, want it to say requires a peers fake", message)
		}

		rec = newHarnessTB(t)
		h = &Harness{t: rec, opts: options{timeout: time.Second}}
		fake := &FakePeers{}
		runInHarnessGoroutine(func() {
			h.WaitPeersMessage("nil match", fake, nil)
		})
		if !rec.didFail() {
			t.Fatal("WaitPeersMessage with nil match did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "requires a match") {
			t.Fatalf("nil match failure = %q, want it to say requires a match", message)
		}
	})

	t.Run("manual clock and Restart keep fake", func(t *testing.T) {
		fake := &FakePeers{}
		h := NewHarness(t, WithPeers(fake), WithTimeout(2*time.Second), UpTo("session"))
		h.Start()
		h.Clock().Advance(5 * time.Second)
		h.Settle()
		now := h.Clock().Now()
		fake.SetRegistered(true)
		if err := fake.Send(context.Background(), "alice", "hello"); err != nil {
			h.Stop()
			t.Fatalf("Send: %v", err)
		}
		got := h.WaitPeersMessage("hello message", fake, func(m PeersMessage) bool {
			return m.Text == "hello"
		})
		if got.Address != "alice" || !got.SentAt.Equal(now) {
			h.Stop()
			t.Fatalf("WaitPeersMessage = %+v, want alice at %v", got, now)
		}
		if after := h.Clock().Now(); !after.Equal(now) {
			h.Stop()
			t.Fatalf("WaitPeersMessage advanced manual clock from %v to %v", now, after)
		}
		h.Restart()
		if resolved, err := harnessResolvePeers(h); err != nil || resolved != fake {
			h.Stop()
			t.Fatalf("resolved peers service after Restart = %v, %v, want same FakePeers", resolved, err)
		}
		fake.SetRegistered(true)
		restartNow := h.Clock().Now()
		if err := fake.Send(context.Background(), "alice", "restarted"); err != nil {
			h.Stop()
			t.Fatalf("Send after Restart: %v", err)
		}
		got = h.WaitPeersMessage("restarted message", fake, func(m PeersMessage) bool {
			return m.Text == "restarted"
		})
		if got.Address != "alice" || !got.SentAt.Equal(restartNow) {
			h.Stop()
			t.Fatalf("WaitPeersMessage after Restart = %+v, want alice at %v", got, restartNow)
		}
		if len(fake.Sent()) != 2 {
			h.Stop()
			t.Fatalf("Sent after Restart has %d messages, want 2", len(fake.Sent()))
		}
		h.Stop()
	})
}
