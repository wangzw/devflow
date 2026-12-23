package peers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type fakeGateway struct {
	mu            sync.Mutex
	callbacks     gatewayCallbacks
	registerFn    func(gatewayCallbacks) error
	joinFn        func(context.Context, string) error
	closeFn       func() error
	registerCalls int
	joinCalls     int
	joinTopics    []string
	closeCalls    int
	entered       chan struct{}
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{entered: make(chan struct{}, 1)}
}

func (g *fakeGateway) Register(callbacks gatewayCallbacks) error {
	g.mu.Lock()
	g.callbacks = callbacks
	g.registerCalls++
	fn := g.registerFn
	g.mu.Unlock()
	select {
	case g.entered <- struct{}{}:
	default:
	}
	if fn != nil {
		return fn(callbacks)
	}
	return nil
}

func (g *fakeGateway) Join(ctx context.Context, topic string) error {
	g.mu.Lock()
	g.joinCalls++
	g.joinTopics = append(g.joinTopics, topic)
	fn := g.joinFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, topic)
	}
	return nil
}

func (g *fakeGateway) ListTopic(context.Context, string) (gatewayTopicListing, error) {
	return gatewayTopicListing{}, ErrNotRegistered
}

func (g *fakeGateway) Send(context.Context, string, string) error {
	return ErrNotRegistered
}

func (g *fakeGateway) Close() error {
	g.mu.Lock()
	g.closeCalls++
	fn := g.closeFn
	g.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func (g *fakeGateway) fireRegistered(ctx context.Context) {
	g.mu.Lock()
	callback := g.callbacks.Registered
	g.mu.Unlock()
	if callback != nil {
		callback(ctx)
	}
}

func (g *fakeGateway) fireDisconnected() {
	g.mu.Lock()
	callback := g.callbacks.Disconnected
	g.mu.Unlock()
	if callback != nil {
		callback()
	}
}

func (g *fakeGateway) fireVersionMismatch() {
	g.mu.Lock()
	callback := g.callbacks.VersionMismatch
	g.mu.Unlock()
	if callback != nil {
		callback()
	}
}

func (g *fakeGateway) setRegisterFn(fn func(gatewayCallbacks) error) {
	g.mu.Lock()
	g.registerFn = fn
	g.mu.Unlock()
}

func (g *fakeGateway) setJoinFn(fn func(context.Context, string) error) {
	g.mu.Lock()
	g.joinFn = fn
	g.mu.Unlock()
}

func (g *fakeGateway) counts() (registers, joins, closes int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.registerCalls, g.joinCalls, g.closeCalls
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeTestTopic(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(topicPath(dir), []byte(name+"\n"), 0o600); err != nil {
		t.Fatalf("write topic file: %v", err)
	}
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func testService(
	t *testing.T,
	dataDir string,
	clk *testclock.Clock,
	gw gateway,
	logger *slog.Logger,
	factoryCalls *atomic.Int32,
) *service {
	t.Helper()
	if logger == nil {
		logger = discardLogger()
	}
	return newServiceWithGateway(
		Options{DataDir: dataDir, Clock: clk},
		logger,
		func(*slog.Logger) gateway {
			if factoryCalls != nil {
				factoryCalls.Add(1)
			}
			return gw
		},
	)
}

func TestStartStopTopicAvailableReturnsImmediately(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	gw.setRegisterFn(func(gatewayCallbacks) error {
		<-release
		return nil
	})
	svc := testService(t, dir, clk, gw, nil, nil)

	returned := make(chan struct{})
	go func() {
		svc.Start()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return while gateway registration was blocked")
	}
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() = %q, want %q", got, deterministicTopic)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true before registration completed")
	}

	close(release)
	released = true
	svc.Stop()
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls = %d, want 1", closes)
	}
}

func TestStartStopUnavailableTopic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	logger, handler := newCaptureLogger()
	var factoryCalls atomic.Int32
	svc := testService(t, dir, clk, gw, logger, &factoryCalls)

	svc.Start()
	if got := svc.Topic(); got != "" {
		t.Fatalf("Topic() = %q, want empty string", got)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true with unavailable topic")
	}
	if got := factoryCalls.Load(); got != 0 {
		t.Fatalf("gateway factory calls = %d, want 0", got)
	}
	assertSingleWarning(t, handler.snapshot(), topicPath(dir))

	svc.Stop()
	svc.Stop()
	if registers, joins, closes := gw.counts(); registers != 0 || joins != 0 || closes != 0 {
		t.Fatalf("gateway calls = (%d, %d, %d), want none", registers, joins, closes)
	}
}

func TestStartStopIdempotent(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	var factoryCalls atomic.Int32
	svc := testService(t, dir, clk, gw, nil, &factoryCalls)

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	svc.Start()
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("factory calls after repeated Start = %d, want 1", got)
	}
	if registers, _, _ := gw.counts(); registers != 1 {
		t.Fatalf("gateway Register calls = %d, want 1", registers)
	}

	svc.Stop()
	svc.Stop()
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls after repeated Stop = %d, want 1", closes)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.Stop()
		}()
	}
	wg.Wait()

	svc.Start()
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("factory calls after Start following Stop = %d, want 1", got)
	}
	if registers, _, closes := gw.counts(); registers != 1 || closes != 1 {
		t.Fatalf("gateway counts after Start following Stop = (%d, %d), want (1, 1)", registers, closes)
	}
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() after Stop = %q, want %q", got, deterministicTopic)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true after Stop")
	}
}

func TestStartStopBeforeStart(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	var factoryCalls atomic.Int32
	svc := testService(t, dir, clk, gw, nil, &factoryCalls)

	svc.Stop()
	svc.Stop()
	svc.Start()
	if got := factoryCalls.Load(); got != 0 {
		t.Fatalf("factory calls after Stop before Start = %d, want 0", got)
	}
	if got := svc.Topic(); got != "" {
		t.Fatalf("Topic() after Stop before Start = %q, want empty string", got)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true after Stop before Start")
	}
}

func TestStartStopInterruptsJoinWait(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := testclock.New(start)
	gw := newFakeGateway()
	gw.setJoinFn(func(context.Context, string) error {
		return errors.New("join failed")
	})
	svc := testService(t, dir, clk, gw, nil, nil)

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	waitFor(t, "join attempt", func() bool {
		_, joins, _ := gw.counts()
		return joins == 1
	})
	waitFor(t, "join backoff wait", func() bool {
		return clk.WaitersFor(joinBackoffInitial) == 1
	})

	stopped := make(chan struct{})
	go func() {
		svc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not interrupt join backoff wait")
	}
	if svc.Registered() {
		t.Fatal("Registered() = true after Stop")
	}
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls = %d, want 1", closes)
	}
	clk.Advance(30 * time.Second)
	if _, joins, _ := gw.counts(); joins != 1 {
		t.Fatalf("join calls after Stop and clock advance = %d, want 1", joins)
	}
	svc.Stop()
}

func TestStartStopInterruptsBlockedJoin(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newFakeGateway()
	joinEntered := make(chan struct{})
	joinReturned := make(chan struct{})
	gw.setJoinFn(func(ctx context.Context, _ string) error {
		close(joinEntered)
		<-ctx.Done()
		close(joinReturned)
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

	stopped := make(chan struct{})
	go func() {
		svc.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not interrupt blocked join")
	}
	select {
	case <-joinReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("join context was not canceled by Stop")
	}
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls = %d, want 1", closes)
	}
}
