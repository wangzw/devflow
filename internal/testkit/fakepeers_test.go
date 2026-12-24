package testkit

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func TestFakePeersDefaultsAndSettings(t *testing.T) {
	t.Parallel()
	var p FakePeers
	if got := p.Topic(); got != "devflow-0123456789abcdef" {
		t.Fatalf("zero FakePeers.Topic() = %q, want default topic", got)
	}
	if p.Registered() {
		t.Fatal("zero FakePeers reports registered")
	}
	p.SetTopic("devflow-custom")
	if got := p.Topic(); got != "devflow-custom" {
		t.Fatalf("Topic after SetTopic = %q, want devflow-custom", got)
	}
	p.SetTopic("")
	if got := p.Topic(); got != "" {
		t.Fatalf("Topic after SetTopic(\"\") = %q, want empty", got)
	}

	p.SetMembers("bob", "alice", "bob")
	if _, err := p.Members(context.Background()); !errors.Is(err, peers.ErrNotRegistered) {
		t.Fatalf("Members before registration error = %v, want ErrNotRegistered", err)
	}
	if err := p.Send(context.Background(), "alice", "hi"); !errors.Is(err, peers.ErrNotRegistered) {
		t.Fatalf("Send before registration error = %v, want ErrNotRegistered", err)
	}
	if len(p.Listed()) != 0 || len(p.Sent()) != 0 {
		t.Fatalf("unregistered calls recorded listed=%v sent=%v", p.Listed(), p.Sent())
	}

	p.SetRegistered(true)
	members, err := p.Members(context.Background())
	if err != nil {
		t.Fatalf("Members: %v", err)
	}
	if !slices.Equal(members, []string{"bob", "alice"}) {
		t.Fatalf("Members = %v, want deduplicated [bob alice]", members)
	}
	if len(p.Listed()) != 1 {
		t.Fatalf("Listed count = %d, want 1", len(p.Listed()))
	}
	members[0] = "mutated"
	again, err := p.Members(context.Background())
	if err != nil {
		t.Fatalf("second Members: %v", err)
	}
	if again[0] != "bob" {
		t.Fatalf("caller mutation changed fake members: %v", again)
	}

	if err := p.Send(context.Background(), "alice", "hello"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	sent := p.Sent()
	if len(sent) != 1 || sent[0].Address != "alice" || sent[0].Text != "hello" {
		t.Fatalf("Sent = %+v, want one message to alice", sent)
	}
	sent[0].Text = "mutated"
	if p.Sent()[0].Text != "hello" {
		t.Fatal("caller mutation changed recorded sent message")
	}
	listed := p.Listed()
	listed[0] = listed[0].Add(time.Hour)
	if p.Listed()[0].Equal(listed[0]) {
		t.Fatal("caller mutation changed recorded listed time")
	}
}

func TestFakePeersSendErrorsAndClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	clk := testclock.New(start)
	var p FakePeers
	p.bindClock(clk)
	p.SetRegistered(true)

	if err := p.Send(context.Background(), "alice", "one"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, err := p.Members(context.Background()); err != nil {
		t.Fatalf("Members: %v", err)
	}
	clk.Advance(5 * time.Second)
	if err := p.Send(context.Background(), "alice", "two"); err != nil {
		t.Fatalf("second Send: %v", err)
	}
	sent := p.Sent()
	if len(sent) != 2 {
		t.Fatalf("Sent count = %d, want 2", len(sent))
	}
	if !sent[0].SentAt.Equal(start) || !sent[1].SentAt.Equal(start.Add(5*time.Second)) {
		t.Fatalf("SentAt = %v and %v, want %v and %v", sent[0].SentAt, sent[1].SentAt, start, start.Add(5*time.Second))
	}
	if listed := p.Listed(); len(listed) != 1 || !listed[0].Equal(start) {
		t.Fatalf("Listed = %v, want [%v]", listed, start)
	}

	ordinary := errors.New("temporary failure")
	for _, fail := range []error{peers.ErrNotFound, peers.ErrNotVisible, peers.ErrInboxUnwritable, peers.ErrNotRegistered, ordinary} {
		p.FailSend("bob", fail)
		err := p.Send(context.Background(), "bob", "blocked")
		if !errors.Is(err, fail) {
			t.Fatalf("Send to failing address error = %v, want errors.Is %v", err, fail)
		}
	}
	if got := len(p.Sent()); got != 2 {
		t.Fatalf("failed sends recorded: Sent count = %d, want 2", got)
	}
	p.FailSend("bob", nil)
	if err := p.Send(context.Background(), "bob", "ok"); err != nil {
		t.Fatalf("Send after clearing failure: %v", err)
	}
	if got := len(p.Sent()); got != 3 {
		t.Fatalf("Sent count after clearing failure = %d, want 3", got)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Send(canceled, "alice", "canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send with canceled context error = %v, want context.Canceled", err)
	}
	if _, err := p.Members(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Members with canceled context error = %v, want context.Canceled", err)
	}
	if len(p.Sent()) != 3 || len(p.Listed()) != 1 {
		t.Fatalf("canceled calls recorded: Sent=%d Listed=%d", len(p.Sent()), len(p.Listed()))
	}

	var real FakePeers
	real.SetRegistered(true)
	before := time.Now()
	if err := real.Send(context.Background(), "alice", "real"); err != nil {
		t.Fatalf("standalone Send: %v", err)
	}
	after := time.Now()
	at := real.Sent()[0].SentAt
	if at.Before(before) || at.After(after) {
		t.Fatalf("standalone SentAt = %v, want between %v and %v", at, before, after)
	}
}

func TestFakePeersRegistrationCallbacks(t *testing.T) {
	t.Parallel()
	var p FakePeers
	p.SetMembers("m1")
	waitEntered := make(chan struct{}, 8)
	p.setOnWait(func() { waitEntered <- struct{}{} })
	var mu sync.Mutex
	var order []int
	var registeredDuring []bool
	started := make(chan struct{})
	secondStarted := make(chan struct{})
	release := make(chan struct{})
	var startOnce, secondOnce sync.Once
	p.OnRegistered(func() {
		mu.Lock()
		order = append(order, 1)
		registeredDuring = append(registeredDuring, p.Registered())
		mu.Unlock()
		startOnce.Do(func() { close(started) })
	})
	p.OnRegistered(func() {
		mu.Lock()
		order = append(order, 2)
		registeredDuring = append(registeredDuring, p.Registered())
		mu.Unlock()
		secondOnce.Do(func() { close(secondStarted) })
		<-release
	})

	registeredDone := make(chan struct{})
	go func() {
		p.SetRegistered(true)
		close(registeredDone)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first registration callback did not start")
	}
	select {
	case <-secondStarted:
	case <-time.After(time.Second):
		t.Fatal("second registration callback did not start")
	}
	if p.Registered() {
		t.Fatal("Registered reports true while registration callbacks run")
	}

	membersDone := make(chan struct {
		members []string
		err     error
	}, 1)
	go func() {
		members, err := p.Members(context.Background())
		membersDone <- struct {
			members []string
			err     error
		}{members, err}
	}()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Members did not enter the registration wait")
	}
	sendDone := make(chan error, 1)
	go func() { sendDone <- p.Send(context.Background(), "alice", "waited") }()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Send did not enter the registration wait")
	}
	select {
	case got := <-membersDone:
		t.Fatalf("Members returned during callbacks: %v, %v", got.members, got.err)
	default:
	}
	select {
	case err := <-sendDone:
		t.Fatalf("Send returned during callbacks: %v", err)
	default:
	}

	waitCtx, waitCancel := context.WithCancel(context.Background())
	waitingSend := make(chan error, 1)
	go func() { waitingSend <- p.Send(waitCtx, "bob", "canceled wait") }()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Send with cancelable context did not enter the wait")
	}
	waitCancel()
	select {
	case err := <-waitingSend:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Send waiting on callbacks error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Send waiting on callbacks ignored context cancellation")
	}

	membersCancelCtx, cancelMembers := context.WithCancel(context.Background())
	canceledMembers := make(chan error, 1)
	go func() {
		_, err := p.Members(membersCancelCtx)
		canceledMembers <- err
	}()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Members with cancelable context did not enter the wait")
	}
	cancelMembers()
	select {
	case err := <-canceledMembers:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Members waiting on callbacks error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Members waiting on callbacks ignored context cancellation")
	}

	deadlineCtx := newTestDeadlineContext()
	deadlineSend := make(chan error, 1)
	go func() { deadlineSend <- p.Send(deadlineCtx, "carol", "deadline wait") }()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Send with deadline context did not enter the wait")
	}
	deadlineCtx.expire(context.DeadlineExceeded)
	select {
	case err := <-deadlineSend:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Send waiting on callbacks deadline error = %v, want DeadlineExceeded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Send waiting on callbacks ignored context deadline")
	}

	deadlineMembersCtx := newTestDeadlineContext()
	deadlineMembers := make(chan error, 1)
	go func() {
		_, err := p.Members(deadlineMembersCtx)
		deadlineMembers <- err
	}()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("Members with deadline context did not enter the wait")
	}
	deadlineMembersCtx.expire(context.DeadlineExceeded)
	select {
	case err := <-deadlineMembers:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Members waiting on callbacks deadline error = %v, want DeadlineExceeded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Members waiting on callbacks ignored context deadline")
	}

	close(release)
	select {
	case <-registeredDone:
	case <-time.After(time.Second):
		t.Fatal("SetRegistered(true) did not return after callbacks")
	}
	if !p.Registered() {
		t.Fatal("Registered reports false after callbacks returned")
	}
	mu.Lock()
	gotOrder := append([]int(nil), order...)
	gotDuring := append([]bool(nil), registeredDuring...)
	mu.Unlock()
	if !slices.Equal(gotOrder, []int{1, 2}) {
		t.Fatalf("callback order = %v, want [1 2]", gotOrder)
	}
	if !slices.Equal(gotDuring, []bool{false, false}) {
		t.Fatalf("Registered during callbacks = %v, want [false false]", gotDuring)
	}
	select {
	case got := <-membersDone:
		if got.err != nil || !slices.Equal(got.members, []string{"m1"}) {
			t.Fatalf("Members after callbacks = %v, %v", got.members, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("Members did not return after callbacks")
	}
	select {
	case err := <-sendDone:
		if err != nil {
			t.Fatalf("Send after callbacks: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Send did not return after callbacks")
	}
	if len(p.Listed()) != 1 || len(p.Sent()) != 1 {
		t.Fatalf("recorded after callbacks: Listed=%d Sent=%d", len(p.Listed()), len(p.Sent()))
	}

	p.SetRegistered(true)
	mu.Lock()
	if len(order) != 2 {
		t.Fatalf("SetRegistered(true) when registered re-ran callbacks: order %v", order)
	}
	mu.Unlock()

	p.SetRegistered(false)
	if p.Registered() {
		t.Fatal("Registered reports true after SetRegistered(false)")
	}
	if _, err := p.Members(context.Background()); !errors.Is(err, peers.ErrNotRegistered) {
		t.Fatalf("Members after unregister error = %v, want ErrNotRegistered", err)
	}
	p.SetRegistered(true)
	mu.Lock()
	if len(order) != 4 {
		t.Fatalf("re-registration callback order = %v, want four callback runs", order)
	}
	mu.Unlock()
}

func TestFakePeersDisconnectDuringCallbacks(t *testing.T) {
	t.Parallel()
	var p FakePeers
	p.SetMembers("m1")
	waitEntered := make(chan struct{}, 4)
	p.setOnWait(func() { waitEntered <- struct{}{} })
	var firstCalls, secondCalls atomic.Int64
	callbackStarted := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	p.OnRegistered(func() {
		if firstCalls.Add(1) == 1 {
			startOnce.Do(func() { close(callbackStarted) })
			<-release
		}
	})
	newCallbackRan := make(chan struct{}, 1)
	p.OnRegistered(func() {
		secondCalls.Add(1)
		select {
		case newCallbackRan <- struct{}{}:
		default:
		}
	})

	oldDone := make(chan struct{})
	go func() {
		p.SetRegistered(true)
		close(oldDone)
	}()
	select {
	case <-callbackStarted:
	case <-time.After(time.Second):
		t.Fatal("old registration callback did not start")
	}

	oldWaiter := make(chan error, 1)
	go func() {
		_, err := p.Members(context.Background())
		oldWaiter <- err
	}()
	select {
	case <-waitEntered:
	case <-time.After(time.Second):
		t.Fatal("waiter did not enter the old registration wait")
	}

	p.SetRegistered(false)
	if p.Registered() {
		t.Fatal("Registered reports true after disconnect during callbacks")
	}
	select {
	case err := <-oldWaiter:
		t.Fatalf("old waiter returned while old callback is blocked: %v", err)
	default:
	}
	newCaller := make(chan error, 1)
	go func() {
		_, err := p.Members(context.Background())
		newCaller <- err
	}()
	select {
	case err := <-newCaller:
		if !errors.Is(err, peers.ErrNotRegistered) {
			t.Fatalf("Members after disconnect error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Members after disconnect waited on the detached phase")
	}
	newSend := make(chan error, 1)
	go func() { newSend <- p.Send(context.Background(), "alice", "after disconnect") }()
	select {
	case err := <-newSend:
		if !errors.Is(err, peers.ErrNotRegistered) {
			t.Fatalf("Send after disconnect error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Send after disconnect waited on the detached phase")
	}

	newDone := make(chan struct{})
	go func() {
		p.SetRegistered(true)
		close(newDone)
	}()
	select {
	case <-newCallbackRan:
	case <-time.After(time.Second):
		t.Fatal("SetRegistered(true) after disconnect did not run callbacks")
	}
	select {
	case <-newDone:
	case <-time.After(time.Second):
		t.Fatal("new registration did not finish while old callback is blocked")
	}
	if !p.Registered() {
		t.Fatal("Registered reports false after new registration")
	}

	close(release)
	select {
	case <-oldDone:
	case <-time.After(time.Second):
		t.Fatal("old registration did not finish after release")
	}
	select {
	case err := <-oldWaiter:
		if !errors.Is(err, peers.ErrNotRegistered) {
			t.Fatalf("old waiter error = %v, want ErrNotRegistered", err)
		}
	case <-time.After(time.Second):
		t.Fatal("old waiter did not resolve after old callbacks finished")
	}
	if got := secondCalls.Load(); got != 1 {
		t.Fatalf("second callback calls = %d, want 1 (old loop must stop after disconnect)", got)
	}
	if got := firstCalls.Load(); got != 2 {
		t.Fatalf("first callback calls = %d, want 2", got)
	}
	if !p.Registered() {
		t.Fatal("old registration completion changed the new registration state")
	}
}

type testDeadlineContext struct {
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func newTestDeadlineContext() *testDeadlineContext {
	return &testDeadlineContext{done: make(chan struct{})}
}

func (c *testDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *testDeadlineContext) Done() <-chan struct{}       { return c.done }
func (c *testDeadlineContext) Value(any) any               { return nil }

func (c *testDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *testDeadlineContext) expire(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	close(c.done)
}

func TestFakePeersConcurrent(t *testing.T) {
	t.Parallel()
	var p FakePeers
	p.SetRegistered(true)
	p.SetMembers("alice", "bob")
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 50 {
				switch (worker + i) % 8 {
				case 0:
					_ = p.Send(context.Background(), "alice", "text")
				case 1:
					_, _ = p.Members(context.Background())
				case 2:
					p.SetMembers("alice", "carol")
				case 3:
					p.SetTopic("devflow-topic")
				case 4:
					p.FailSend("bob", peers.ErrNotFound)
				case 5:
					p.FailSend("bob", nil)
				case 6:
					_ = p.Sent()
					_ = p.Listed()
				case 7:
					p.SetRegistered(i%2 == 0)
				}
			}
		}(worker)
	}
	wg.Wait()
	p.SetRegistered(true)
	if !p.Registered() {
		t.Fatal("FakePeers not registered after concurrent use")
	}
}
