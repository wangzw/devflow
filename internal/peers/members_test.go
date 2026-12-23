package peers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type sentMessage struct {
	address string
	text    string
}

type scriptedGateway struct {
	*fakeGateway

	mu         sync.Mutex
	listFn     func(context.Context, string) (gatewayTopicListing, error)
	sendFn     func(context.Context, string, string) error
	listCalls  int
	listTopics []string
	sendCalls  int
	sends      []sentMessage
}

func newScriptedGateway() *scriptedGateway {
	return &scriptedGateway{fakeGateway: newFakeGateway()}
}

func (g *scriptedGateway) ListTopic(ctx context.Context, topic string) (gatewayTopicListing, error) {
	g.mu.Lock()
	g.listCalls++
	g.listTopics = append(g.listTopics, topic)
	fn := g.listFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, topic)
	}
	return gatewayTopicListing{}, nil
}

func (g *scriptedGateway) Send(ctx context.Context, address, text string) error {
	g.mu.Lock()
	g.sendCalls++
	g.sends = append(g.sends, sentMessage{address: address, text: text})
	fn := g.sendFn
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, address, text)
	}
	return nil
}

func (g *scriptedGateway) setListFn(fn func(context.Context, string) (gatewayTopicListing, error)) {
	g.mu.Lock()
	g.listFn = fn
	g.mu.Unlock()
}

func (g *scriptedGateway) setSendFn(fn func(context.Context, string, string) error) {
	g.mu.Lock()
	g.sendFn = fn
	g.mu.Unlock()
}

func (g *scriptedGateway) callCounts() (lists, sends int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listCalls, g.sendCalls
}

func (g *scriptedGateway) sentMessages() []sentMessage {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]sentMessage(nil), g.sends...)
}

func (g *scriptedGateway) topics() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.listTopics...)
}

func startAndRegister(t *testing.T, svc *service, gw *fakeGateway) {
	t.Helper()
	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	waitFor(t, "service registration", func() bool {
		return svc.Registered()
	})
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func TestMembersUnregisteredAndUnavailableTopic(t *testing.T) {
	t.Run("not started", func(t *testing.T) {
		dir := t.TempDir()
		writeTestTopic(t, dir, deterministicTopic)
		clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		gw := newScriptedGateway()
		svc := testService(t, dir, clk, gw, nil, nil)

		members, err := svc.Members(context.Background())
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Members() error = %v, want ErrNotRegistered", err)
		}
		if members != nil {
			t.Errorf("Members() = %v, want nil", members)
		}
		if err := svc.Send(context.Background(), "member@broker", "hello"); !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
		}
		if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
			t.Fatalf("gateway calls = (lists=%d, sends=%d), want none", lists, sends)
		}
	})

	t.Run("unavailable topic", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		gw := newScriptedGateway()
		var factoryCalls atomic.Int32
		svc := testService(t, dir, clk, gw, nil, &factoryCalls)
		svc.Start()

		members, err := svc.Members(context.Background())
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Members() error = %v, want ErrNotRegistered", err)
		}
		if members != nil {
			t.Errorf("Members() = %v, want nil", members)
		}
		if err := svc.Send(context.Background(), "member@broker", "hello"); !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
		}
		if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
			t.Fatalf("gateway calls = (lists=%d, sends=%d), want none", lists, sends)
		}
		if got := factoryCalls.Load(); got != 0 {
			t.Fatalf("gateway factory calls = %d, want 0", got)
		}
		svc.Stop()
	})
}

func TestMembersListsDedupedTopicMembers(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	gw.setListFn(func(_ context.Context, topic string) (gatewayTopicListing, error) {
		if topic != deterministicTopic {
			t.Errorf("ListTopic topic = %q, want %q", topic, deterministicTopic)
		}
		return gatewayTopicListing{
			SelfUniqueAddress: "service@broker#self",
			UniqueAddresses: []string{
				"service@broker#self",
				"alice@broker#1",
				"bob@broker#2",
				"alice@broker#1",
				"carol@broker#3",
				"bob@broker#2",
			},
		}, nil
	})
	svc := testService(t, dir, clk, gw, nil, nil)
	startAndRegister(t, svc, gw.fakeGateway)

	members, err := svc.Members(context.Background())
	if err != nil {
		t.Fatalf("Members() error = %v", err)
	}
	want := []string{"alice@broker#1", "bob@broker#2", "carol@broker#3"}
	if got := sortedStrings(members); !equalStrings(got, want) {
		t.Fatalf("Members() = %v, want addresses %v", members, want)
	}
	if lists, sends := gw.callCounts(); lists != 1 || sends != 0 {
		t.Fatalf("gateway calls = (lists=%d, sends=%d), want (1, 0)", lists, sends)
	}
	if topics := gw.topics(); len(topics) != 1 || topics[0] != deterministicTopic {
		t.Fatalf("ListTopic topics = %v, want [%q]", topics, deterministicTopic)
	}
	svc.Stop()
}

func TestMembersListErrors(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	svc := testService(t, dir, clk, gw, nil, nil)
	startAndRegister(t, svc, gw.fakeGateway)
	defer svc.Stop()

	t.Run("not registered mapped", func(t *testing.T) {
		gw.setListFn(func(context.Context, string) (gatewayTopicListing, error) {
			return gatewayTopicListing{}, fmt.Errorf("broker: %w", ErrNotRegistered)
		})
		members, err := svc.Members(context.Background())
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Members() error = %v, want ErrNotRegistered", err)
		}
		if members != nil {
			t.Errorf("Members() = %v, want nil", members)
		}
	})

	t.Run("ordinary error wrapped", func(t *testing.T) {
		boom := errors.New("listing failed")
		gw.setListFn(func(context.Context, string) (gatewayTopicListing, error) {
			return gatewayTopicListing{}, boom
		})
		members, err := svc.Members(context.Background())
		if errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Members() error = %v, want wrapped ordinary error", err)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("Members() error = %v, want errors.Is boom", err)
		}
		if errors.Unwrap(err) == nil {
			t.Fatalf("Members() error = %v, want wrapped error", err)
		}
		if !strings.Contains(err.Error(), boom.Error()) {
			t.Errorf("Members() error = %q, want message %q", err, boom.Error())
		}
		if members != nil {
			t.Errorf("Members() = %v, want nil", members)
		}
	})

	t.Run("context canceled preserved", func(t *testing.T) {
		gw.setListFn(func(ctx context.Context, _ string) (gatewayTopicListing, error) {
			return gatewayTopicListing{}, ctx.Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		members, err := svc.Members(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Members() error = %v, want context.Canceled", err)
		}
		if members != nil {
			t.Errorf("Members() = %v, want nil", members)
		}
	})

	t.Run("context deadline preserved", func(t *testing.T) {
		gw.setListFn(func(ctx context.Context, _ string) (gatewayTopicListing, error) {
			return gatewayTopicListing{}, ctx.Err()
		})
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := svc.Members(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Members() error = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestCallbackWaitMembersAndSend(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	gw.setListFn(func(context.Context, string) (gatewayTopicListing, error) {
		return gatewayTopicListing{
			SelfUniqueAddress: "service@broker#self",
			UniqueAddresses:   []string{"service@broker#self", "member@broker#1"},
		}, nil
	})
	svc := testService(t, dir, clk, gw, nil, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	waits := make(chan struct{}, 2)
	svc.onGatewayWaitHook = func() { waits <- struct{}{} }
	svc.OnRegistered(func() {
		close(entered)
		<-release
	})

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
		t.Fatal("registration callback did not start")
	}

	type membersResult struct {
		members []string
		err     error
	}
	membersCh := make(chan membersResult, 1)
	sendCh := make(chan error, 1)
	go func() {
		members, err := svc.Members(context.Background())
		membersCh <- membersResult{members: members, err: err}
	}()
	go func() {
		sendCh <- svc.Send(context.Background(), "member@broker#1", "hello")
	}()
	<-waits
	<-waits
	select {
	case res := <-membersCh:
		t.Fatalf("Members returned before callback finished: %+v", res)
	default:
	}
	select {
	case err := <-sendCh:
		t.Fatalf("Send returned before callback finished: %v", err)
	default:
	}
	if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
		t.Fatalf("gateway called before callback finished: lists=%d sends=%d", lists, sends)
	}

	close(release)
	select {
	case res := <-membersCh:
		if res.err != nil {
			t.Fatalf("Members() error = %v", res.err)
		}
		if got := sortedStrings(res.members); !equalStrings(got, []string{"member@broker#1"}) {
			t.Fatalf("Members() = %v, want [member@broker#1]", res.members)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Members did not return after callback finished")
	}
	select {
	case err := <-sendCh:
		if err != nil {
			t.Fatalf("Send() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not return after callback finished")
	}
	if !svc.Registered() {
		t.Fatal("Registered() = false after callback finished")
	}
	if lists, sends := gw.callCounts(); lists != 1 || sends != 1 {
		t.Fatalf("gateway calls = (lists=%d, sends=%d), want (1, 1)", lists, sends)
	}
	svc.Stop()
}

func TestCallbackWaitDisconnectDuringCallback(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	svc := testService(t, dir, clk, gw, nil, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	waits := make(chan struct{}, 2)
	svc.onGatewayWaitHook = func() { waits <- struct{}{} }
	svc.OnRegistered(func() {
		close(entered)
		<-release
	})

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
		t.Fatal("registration callback did not start")
	}

	membersCh := make(chan error, 1)
	sendCh := make(chan error, 1)
	go func() {
		_, err := svc.Members(context.Background())
		membersCh <- err
	}()
	go func() {
		sendCh <- svc.Send(context.Background(), "member@broker#1", "hello")
	}()
	<-waits
	<-waits
	select {
	case err := <-membersCh:
		t.Fatalf("Members returned before callback finished: %v", err)
	default:
	}
	select {
	case err := <-sendCh:
		t.Fatalf("Send returned before callback finished: %v", err)
	default:
	}

	gw.fireDisconnected()
	select {
	case err := <-membersCh:
		t.Fatalf("Members returned before callback finished after disconnect: %v", err)
	default:
	}
	select {
	case err := <-sendCh:
		t.Fatalf("Send returned before callback finished after disconnect: %v", err)
	default:
	}
	if _, err := svc.Members(context.Background()); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("new Members() after disconnect = %v, want ErrNotRegistered", err)
	}
	if err := svc.Send(context.Background(), "member@broker#1", "hello"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("new Send() after disconnect = %v, want ErrNotRegistered", err)
	}

	close(release)
	select {
	case err := <-membersCh:
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Members() error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Members did not return after callback finished")
	}
	select {
	case err := <-sendCh:
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not return after callback finished")
	}
	if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
		t.Fatalf("gateway called after disconnection: lists=%d sends=%d", lists, sends)
	}
	svc.Stop()
}

func TestCallbackWaitAfterJoinBeforeFirstCallback(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	gw.setListFn(func(context.Context, string) (gatewayTopicListing, error) {
		return gatewayTopicListing{
			SelfUniqueAddress: "service@broker#self",
			UniqueAddresses:   []string{"service@broker#self", "member@broker#1"},
		}, nil
	})
	svc := testService(t, dir, clk, gw, nil, nil)
	afterJoin := make(chan struct{})
	release := make(chan struct{})
	waits := make(chan struct{}, 2)
	svc.beforeCallbacksHook = func() {
		close(afterJoin)
		<-release
	}
	svc.onGatewayWaitHook = func() { waits <- struct{}{} }
	var callbackRan atomic.Bool
	svc.OnRegistered(func() { callbackRan.Store(true) })

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-afterJoin:
	case <-time.After(2 * time.Second):
		t.Fatal("join did not succeed")
	}

	type membersResult struct {
		members []string
		err     error
	}
	membersCh := make(chan membersResult, 1)
	sendCh := make(chan error, 1)
	go func() {
		members, err := svc.Members(context.Background())
		membersCh <- membersResult{members: members, err: err}
	}()
	go func() {
		sendCh <- svc.Send(context.Background(), "member@broker#1", "hello")
	}()
	<-waits
	<-waits
	select {
	case res := <-membersCh:
		t.Fatalf("Members returned before callbacks finished: %+v", res)
	default:
	}
	select {
	case err := <-sendCh:
		t.Fatalf("Send returned before callbacks finished: %v", err)
	default:
	}
	if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
		t.Fatalf("gateway called before callbacks finished: lists=%d sends=%d", lists, sends)
	}

	close(release)
	select {
	case res := <-membersCh:
		if res.err != nil {
			t.Fatalf("Members() error = %v", res.err)
		}
		if got := sortedStrings(res.members); !equalStrings(got, []string{"member@broker#1"}) {
			t.Fatalf("Members() = %v, want [member@broker#1]", res.members)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Members did not return after callbacks finished")
	}
	select {
	case err := <-sendCh:
		if err != nil {
			t.Fatalf("Send() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not return after callbacks finished")
	}
	if !callbackRan.Load() {
		t.Fatal("registration callback did not run")
	}
	if !svc.Registered() {
		t.Fatal("Registered() = false after callbacks finished")
	}
	if lists, sends := gw.callCounts(); lists != 1 || sends != 1 {
		t.Fatalf("gateway calls = (lists=%d, sends=%d), want (1, 1)", lists, sends)
	}
	svc.Stop()
}

func TestCallbackWaitCanceledContextsDuringCallback(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	svc := testService(t, dir, clk, gw, nil, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	svc.OnRegistered(func() {
		close(entered)
		<-release
	})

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
		t.Fatal("registration callback did not start")
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Members(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Members(canceled) error = %v, want context.Canceled", err)
	}
	if err := svc.Send(canceledCtx, "member@broker#1", "hello"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send(canceled) error = %v, want context.Canceled", err)
	}
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()
	if _, err := svc.Members(deadlineCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Members(deadline) error = %v, want context.DeadlineExceeded", err)
	}
	if err := svc.Send(deadlineCtx, "member@broker#1", "hello"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send(deadline) error = %v, want context.DeadlineExceeded", err)
	}
	if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
		t.Fatalf("gateway called with canceled contexts: lists=%d sends=%d", lists, sends)
	}
	close(release)
	svc.Stop()
}

func TestCallbackWaitDisconnectThenImmediateReregistration(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	gw.setListFn(func(context.Context, string) (gatewayTopicListing, error) {
		return gatewayTopicListing{
			SelfUniqueAddress: "service@broker#self",
			UniqueAddresses:   []string{"service@broker#self", "member@broker#1"},
		}, nil
	})
	svc := testService(t, dir, clk, gw, nil, nil)
	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondEntered := make(chan struct{})
	var round atomic.Int32
	svc.OnRegistered(func() {
		switch round.Add(1) {
		case 1:
			close(enteredFirst)
			<-releaseFirst
		case 2:
			close(secondEntered)
		}
	})
	waits := make(chan struct{}, 4)
	svc.onGatewayWaitHook = func() { waits <- struct{}{} }

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-enteredFirst:
	case <-time.After(2 * time.Second):
		t.Fatal("first registration callback did not start")
	}

	oldCh := make(chan error, 1)
	go func() {
		_, err := svc.Members(context.Background())
		oldCh <- err
	}()
	<-waits
	select {
	case err := <-oldCh:
		t.Fatalf("Members returned before disconnect: %v", err)
	default:
	}

	gw.fireDisconnected()
	gw.fireRegistered(context.Background())
	close(releaseFirst)
	select {
	case <-secondEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("second registration callback did not start")
	}
	members, err := svc.Members(context.Background())
	if err != nil {
		t.Fatalf("Members() during second registration error = %v", err)
	}
	if got := sortedStrings(members); !equalStrings(got, []string{"member@broker#1"}) {
		t.Fatalf("Members() during second registration = %v, want [member@broker#1]", members)
	}
	select {
	case err := <-oldCh:
		if !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("old Members() error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("old Members did not return after re-registration")
	}
	if lists, sends := gw.callCounts(); lists != 1 || sends != 0 {
		t.Fatalf("gateway calls = (lists=%d, sends=%d), want (1, 0)", lists, sends)
	}
	svc.Stop()
}

func TestMembersSendConcurrentCallbacksAndReregistration(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	gw.setListFn(func(ctx context.Context, _ string) (gatewayTopicListing, error) {
		select {
		case <-ctx.Done():
			return gatewayTopicListing{}, ctx.Err()
		default:
		}
		return gatewayTopicListing{
			SelfUniqueAddress: "service@secret-broker#self",
			UniqueAddresses:   []string{"service@secret-broker#self", "member@secret-broker#1"},
		}, nil
	})
	gw.setSendFn(func(ctx context.Context, _, _ string) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		return nil
	})
	logger, handler := newCaptureLogger()
	svc := testService(t, dir, clk, gw, logger, nil)
	var callbackCount atomic.Int32
	svc.OnRegistered(func() { callbackCount.Add(1) })
	callbacksDone := make(chan struct{}, 8)
	svc.afterCallbacksHook = func() { callbacksDone <- struct{}{} }

	svc.Start()
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case <-callbacksDone:
	case <-time.After(2 * time.Second):
		t.Fatal("initial registration callbacks did not finish")
	}
	if !svc.Registered() || callbackCount.Load() != 1 {
		t.Fatalf("initial registration: Registered() = %v, callbacks = %d; want true, 1", svc.Registered(), callbackCount.Load())
	}

	done := make(chan struct{})
	errCh := make(chan error, 8)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	var workers sync.WaitGroup
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				_ = svc.Registered()
				if _, err := svc.Members(context.Background()); err != nil && !errors.Is(err, ErrNotRegistered) {
					report(fmt.Errorf("Members() error = %w", err))
				}
				if err := svc.Send(context.Background(), "member@secret-broker#1", "secret body text"); err != nil && !errors.Is(err, ErrNotRegistered) {
					report(fmt.Errorf("Send() error = %w", err))
				}
			}
		}()
	}

	for cycle := 0; cycle < 5; cycle++ {
		gw.fireDisconnected()
		gw.fireRegistered(context.Background())
		select {
		case <-callbacksDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("re-registration %d callbacks did not finish", cycle)
		}
		want := int32(cycle + 2)
		if !svc.Registered() || callbackCount.Load() != want {
			t.Fatalf("re-registration %d: Registered() = %v, callbacks = %d; want true, %d", cycle, svc.Registered(), callbackCount.Load(), want)
		}
	}
	close(done)
	workers.Wait()
	svc.Stop()

	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if got := callbackCount.Load(); got != 6 {
		t.Errorf("registration callbacks = %d, want exactly 6", got)
	}
	for _, rec := range handler.snapshot() {
		if strings.Contains(rec.msg, "secret") || strings.Contains(rec.msg, "member@") {
			t.Errorf("log message contains address or body: %q", rec.msg)
		}
		for key, value := range rec.attrs {
			if strings.Contains(key, "secret") || strings.Contains(value, "secret") || strings.Contains(value, "member@") {
				t.Errorf("log attr %s=%q contains address or body", key, value)
			}
		}
		if rec.level == slog.LevelError {
			t.Errorf("unexpected error log: %q", rec.msg)
		}
	}
}
