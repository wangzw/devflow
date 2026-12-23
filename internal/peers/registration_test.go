package peers

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func TestRegistrationJoinRetry(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	attempts := make(chan int, 4)
	var attempt int
	gw.setJoinFn(func(_ context.Context, _ string) error {
		attempt++
		attempts <- attempt
		if attempt == 1 {
			return errors.New("join rejected")
		}
		return nil
	})
	var callbacks atomic.Int32
	svc := testService(t, dir, clk, gw, nil, nil)
	svc.OnRegistered(func() { callbacks.Add(1) })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())

	select {
	case got := <-attempts:
		if got != 1 {
			t.Fatalf("first join attempt = %d, want 1", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first join attempt did not happen")
	}
	waitFor(t, "first join backoff wait", func() bool {
		return clk.WaitersFor(joinBackoffInitial) == 1
	})
	if svc.Registered() {
		t.Fatal("Registered() = true after failed join")
	}
	if got := callbacks.Load(); got != 0 {
		t.Fatalf("registration callbacks = %d before join succeeded, want 0", got)
	}
	if _, joins, _ := gw.counts(); joins != 1 {
		t.Fatalf("join calls before backoff elapsed = %d, want 1", joins)
	}

	clk.Advance(joinBackoffInitial)
	select {
	case got := <-attempts:
		if got != 2 {
			t.Fatalf("second join attempt = %d, want 2", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second join attempt did not happen after backoff")
	}
	waitFor(t, "registration after join retry", func() bool {
		return svc.Registered()
	})
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("registration callbacks = %d, want 1", got)
	}
	_, joins, _ := gw.counts()
	if joins != 2 {
		t.Fatalf("join calls = %d, want 2", joins)
	}
	gw.mu.Lock()
	topics := append([]string(nil), gw.joinTopics...)
	gw.mu.Unlock()
	for i, topic := range topics {
		if topic != deterministicTopic {
			t.Errorf("join topic %d = %q, want %q", i, topic, deterministicTopic)
		}
	}
	svc.Stop()
}

func TestRegistrationBackoffCap(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	gw.setJoinFn(func(context.Context, string) error {
		return errors.New("join rejected")
	})
	svc := testService(t, dir, clk, gw, nil, nil)
	svc.OnRegistered(func() { t.Error("callback invoked for failed join") })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())

	expected := []time.Duration{
		250 * time.Millisecond,
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	for i, want := range expected {
		waitFor(t, "backoff waiter", func() bool {
			return clk.WaitersFor(want) > 0
		})
		if _, joins, _ := gw.counts(); joins != i+1 {
			t.Fatalf("join calls before advance %d = %d, want %d", i, joins, i+1)
		}
		clk.Advance(want)
		waitFor(t, "join retry after advance", func() bool {
			_, joins, _ := gw.counts()
			return joins == i+2
		})
	}
	if svc.Registered() {
		t.Fatal("Registered() = true with repeated join failures")
	}
	svc.Stop()
}

func TestRegistrationDisconnectCancelsRetry(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	var mu sync.Mutex
	attempts := 0
	fail := true
	gw.setJoinFn(func(_ context.Context, _ string) error {
		mu.Lock()
		attempts++
		shouldFail := fail
		mu.Unlock()
		if shouldFail {
			return errors.New("join rejected")
		}
		return nil
	})
	var callbacks atomic.Int32
	svc := testService(t, dir, clk, gw, nil, nil)
	svc.OnRegistered(func() { callbacks.Add(1) })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	waitFor(t, "first join attempt", func() bool {
		_, joins, _ := gw.counts()
		return joins == 1
	})
	waitFor(t, "first join backoff wait", func() bool {
		return clk.WaitersFor(joinBackoffInitial) == 1
	})

	gw.fireDisconnected()
	if svc.Registered() {
		t.Fatal("Registered() = true after disconnect")
	}
	waitFor(t, "cancelled registration attempt", func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.active == nil
	})
	clk.Advance(30 * time.Second)
	if _, joins, _ := gw.counts(); joins != 1 {
		t.Fatalf("join calls after disconnect and clock advance = %d, want 1", joins)
	}
	if got := callbacks.Load(); got != 0 {
		t.Fatalf("callbacks = %d while join never succeeded, want 0", got)
	}

	mu.Lock()
	fail = false
	mu.Unlock()
	gw.fireRegistered(context.Background())
	waitFor(t, "registration after reconnect", func() bool {
		return svc.Registered()
	})
	if _, joins, _ := gw.counts(); joins != 2 {
		t.Fatalf("join calls after re-registration = %d, want 2", joins)
	}
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("callbacks after re-registration = %d, want 1", got)
	}
	svc.Stop()
}

func TestRegistrationDisconnectDuringJoin(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	joinEntered := make(chan struct{})
	joinCanceled := make(chan struct{})
	gw.setJoinFn(func(ctx context.Context, _ string) error {
		close(joinEntered)
		<-ctx.Done()
		close(joinCanceled)
		return ctx.Err()
	})
	svc := testService(t, dir, clk, gw, nil, nil)

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-joinEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("join was not attempted")
	}

	gw.fireDisconnected()
	select {
	case <-joinCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect did not cancel in-progress join")
	}
	waitFor(t, "registration attempt cleared", func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.active == nil
	})
	if svc.Registered() {
		t.Fatal("Registered() = true after disconnected join")
	}
	if _, joins, _ := gw.counts(); joins != 1 {
		t.Fatalf("join calls = %d, want 1", joins)
	}
	svc.Stop()
}

func TestOnRegisteredCallbacksOrderAndExclusion(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	svc := testService(t, dir, clk, gw, nil, nil)

	var mu sync.Mutex
	var calls []string
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
	}
	snapshotCalls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	var addDuringOnce sync.Once
	svc.OnRegistered(func() {
		record("first")
		addDuringOnce.Do(func() {
			svc.OnRegistered(func() { record("added-during") })
		})
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	})
	svc.OnRegistered(func() { record("second") })
	svc.OnRegistered(func() { record("third") })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first registration callback did not run")
	}
	if svc.Registered() {
		t.Fatal("Registered() = true while callbacks are blocked")
	}
	if got := snapshotCalls(); len(got) != 1 || got[0] != "first" {
		t.Fatalf("callbacks while first is blocked = %v, want [first]", got)
	}

	svc.OnRegistered(func() { record("added-while-blocked") })
	close(release)
	waitFor(t, "registration after callbacks", func() bool {
		return svc.Registered()
	})
	wantFirst := []string{"first", "second", "third"}
	if got := snapshotCalls(); !equalStrings(got, wantFirst) {
		t.Fatalf("first registration callbacks = %v, want %v", got, wantFirst)
	}

	svc.OnRegistered(func() { record("added-after-registration") })
	if got := snapshotCalls(); !equalStrings(got, wantFirst) {
		t.Fatalf("callbacks changed after adding post-registration callback: %v", got)
	}

	gw.fireDisconnected()
	if svc.Registered() {
		t.Fatal("Registered() = true after disconnect")
	}
	gw.fireRegistered(context.Background())
	waitFor(t, "second registration", func() bool {
		return svc.Registered()
	})
	wantSecond := []string{
		"first", "second", "third",
		"first", "second", "third",
		"added-during", "added-while-blocked", "added-after-registration",
	}
	if got := snapshotCalls(); !equalStrings(got, wantSecond) {
		t.Fatalf("callbacks after re-registration = %v, want %v", got, wantSecond)
	}
	svc.Stop()
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOnRegisteredDisconnectDuringCallback(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	svc := testService(t, dir, clk, gw, nil, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var calls []string
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
	}
	var blockOnce sync.Once
	svc.OnRegistered(func() {
		record("first")
		blockOnce.Do(func() {
			close(entered)
			<-release
		})
	})
	svc.OnRegistered(func() { record("second") })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first registration callback did not run")
	}
	gw.fireDisconnected()
	close(release)
	waitFor(t, "callback completion", func() bool {
		svc.mu.Lock()
		active := svc.active == nil
		svc.mu.Unlock()
		if active {
			mu.Lock()
			defer mu.Unlock()
			return len(calls) >= 1
		}
		return false
	})
	if svc.Registered() {
		t.Fatal("Registered() = true after disconnect during callbacks")
	}

	gw.fireRegistered(context.Background())
	waitFor(t, "re-registration after callback disconnect", func() bool {
		return svc.Registered()
	})
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	want := []string{"first", "first", "second"}
	if !equalStrings(got, want) {
		t.Fatalf("callbacks = %v, want %v", got, want)
	}
	svc.Stop()
}

func TestReconnectReregistersAndCallsCallbacks(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	var callbacks atomic.Int32
	svc := testService(t, dir, clk, gw, nil, nil)
	svc.OnRegistered(func() { callbacks.Add(1) })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	waitFor(t, "initial registration", func() bool {
		return svc.Registered() && callbacks.Load() == 1
	})

	gw.fireDisconnected()
	if svc.Registered() {
		t.Fatal("Registered() = true after disconnect")
	}

	gw.fireRegistered(context.Background())
	waitFor(t, "re-registration", func() bool {
		return svc.Registered() && callbacks.Load() == 2
	})
	registers, joins, _ := gw.counts()
	if registers != 1 {
		t.Fatalf("gateway Register calls = %d, want 1", registers)
	}
	if joins != 2 {
		t.Fatalf("gateway Join calls = %d, want 2", joins)
	}
	svc.Stop()
}

func TestVersionMismatchWarnsOnce(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	logger, handler := newCaptureLogger()
	svc := testService(t, dir, clk, gw, logger, nil)

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireVersionMismatch()
	if svc.Registered() {
		t.Fatal("Registered() = true on version mismatch")
	}
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() = %q, want %q", got, deterministicTopic)
	}
	svc.OnRegistered(func() { t.Error("callback invoked on version mismatch") })
	gw.fireVersionMismatch()
	gw.fireVersionMismatch()
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() after repeated mismatch = %q, want %q", got, deterministicTopic)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true after repeated mismatch")
	}
	if _, err := svc.Members(context.Background()); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("Members() error = %v, want ErrNotRegistered", err)
	}
	if err := svc.Send(context.Background(), "member@broker#1", "hello"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
	}

	logs := handler.snapshot()
	if len(logs) != 1 {
		t.Fatalf("log records = %d (%+v), want 1 warning", len(logs), logs)
	}
	if logs[0].level != slog.LevelWarn {
		t.Errorf("log level = %v, want WARN", logs[0].level)
	}
	path := topicPath(dir)
	if _, ok := logs[0].attrs["path"]; ok {
		t.Errorf("version mismatch warning has path attribute: %+v", logs[0].attrs)
	}
	if strings.Contains(logs[0].msg, path) || strings.Contains(logs[0].msg, dir) {
		t.Errorf("version mismatch warning mentions topic path: %q", logs[0].msg)
	}

	clk.Advance(time.Hour)
	registers, joins, _ := gw.counts()
	if registers != 1 {
		t.Fatalf("gateway Register calls = %d, want 1", registers)
	}
	if joins != 0 {
		t.Fatalf("gateway Join calls on version mismatch = %d, want 0", joins)
	}
	if waiters := clk.Waiters(); waiters != 0 {
		t.Fatalf("clock waiters on version mismatch = %d, want 0", waiters)
	}
	svc.Stop()
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls = %d, want 1", closes)
	}
}
