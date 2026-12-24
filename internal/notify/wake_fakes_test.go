package notify

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const fakePeersDefaultTopic = "devflow-0123456789abcdef"

type fakePeersMessage struct {
	Address string
	Text    string
	SentAt  time.Time
	Err     error
}

type fakePeers struct {
	clk clock.Clock

	mu             sync.Mutex
	topic          string
	registered     bool
	callbacks      []func()
	members        []string
	membersErr     error
	sendErr        error
	failSend       map[string]error
	listed         []time.Time
	sent           []fakePeersMessage
	attempts       []fakePeersMessage
	membersCalls   int
	sendCalls      int
	topicCalls     int
	registeredReq  int
	listCtxs       []context.Context
	sendCtxs       []context.Context
	membersHook    func()
	sendHook       func()
	membersHookCtx func(context.Context)
	calls          []string
	callbackCalls  int
	registeredHook func()
}

var _ peers.Service = (*fakePeers)(nil)

func newFakePeers(clk clock.Clock) *fakePeers {
	if clk == nil {
		clk = clock.Real()
	}
	return &fakePeers{clk: clk, topic: fakePeersDefaultTopic}
}

func (p *fakePeers) SetTopic(topic string) {
	p.mu.Lock()
	p.topic = topic
	p.mu.Unlock()
}

func (p *fakePeers) SetRegistered(ok bool) {
	p.mu.Lock()
	if !ok {
		p.registered = false
		p.calls = append(p.calls, "set-registered-false")
		p.mu.Unlock()
		return
	}
	callbacks := slices.Clone(p.callbacks)
	p.mu.Unlock()
	for _, callback := range callbacks {
		if callback == nil {
			continue
		}
		p.mu.Lock()
		p.callbackCalls++
		p.calls = append(p.calls, "callback")
		p.mu.Unlock()
		callback()
	}
	p.mu.Lock()
	p.registered = true
	p.calls = append(p.calls, "set-registered-true")
	p.mu.Unlock()
}

func (p *fakePeers) forceRegistered(ok bool) {
	p.mu.Lock()
	p.registered = ok
	p.mu.Unlock()
}

func (p *fakePeers) SetMembers(addresses ...string) {
	p.mu.Lock()
	p.members = slices.Clone(addresses)
	p.mu.Unlock()
}

func (p *fakePeers) SetMembersErr(err error) {
	p.mu.Lock()
	p.membersErr = err
	p.mu.Unlock()
}

func (p *fakePeers) SetSendErr(err error) {
	p.mu.Lock()
	p.sendErr = err
	p.mu.Unlock()
}

func (p *fakePeers) FailSend(address string, err error) {
	p.mu.Lock()
	if p.failSend == nil {
		p.failSend = make(map[string]error)
	}
	if err == nil {
		delete(p.failSend, address)
	} else {
		p.failSend[address] = err
	}
	p.mu.Unlock()
}

func (p *fakePeers) Topic() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.topicCalls++
	return p.topic
}

func (p *fakePeers) Registered() bool {
	p.mu.Lock()
	hook := p.registeredHook
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.registeredReq++
	p.calls = append(p.calls, "registered")
	return p.registered
}

func (p *fakePeers) OnRegistered(f func()) {
	if f == nil {
		return
	}
	p.mu.Lock()
	p.callbacks = append(p.callbacks, f)
	p.calls = append(p.calls, "on-registered")
	p.mu.Unlock()
}

func (p *fakePeers) Members(ctx context.Context) ([]string, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	p.mu.Lock()
	hook := p.membersHook
	hookCtx := p.membersHookCtx
	p.mu.Unlock()
	if hookCtx != nil {
		hookCtx(ctx)
	}
	if hook != nil {
		hook()
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.membersCalls++
	p.listCtxs = append(p.listCtxs, ctx)
	p.listed = append(p.listed, p.clk.Now())
	p.calls = append(p.calls, "members")
	if p.membersErr != nil {
		return nil, p.membersErr
	}
	return slices.Clone(p.members), nil
}

func (p *fakePeers) Send(ctx context.Context, address, text string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	p.mu.Lock()
	hook := p.sendHook
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sendCalls++
	p.sendCtxs = append(p.sendCtxs, ctx)
	p.calls = append(p.calls, "send")
	err := p.sendErr
	if mapped, ok := p.failSend[address]; ok {
		err = mapped
	}
	message := fakePeersMessage{Address: address, Text: text, SentAt: p.clk.Now(), Err: err}
	p.attempts = append(p.attempts, message)
	if err == nil {
		p.sent = append(p.sent, message)
	}
	return err
}

func (p *fakePeers) Sent() []fakePeersMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

func (p *fakePeers) SendAttempts() []fakePeersMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.attempts)
}

func (p *fakePeers) Listed() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.listed)
}

func (p *fakePeers) MembersCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.membersCalls
}

func (p *fakePeers) SendCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sendCalls
}

func (p *fakePeers) OnRegisteredCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.callbacks)
}

func (p *fakePeers) RegisteredCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.registeredReq
}

func (p *fakePeers) CallbackCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.callbackCalls
}

func (p *fakePeers) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func (p *fakePeers) MembersContexts() []context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.listCtxs)
}

func (p *fakePeers) SendContexts() []context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sendCtxs)
}

func (p *fakePeers) setMembersHook(hook func()) {
	p.mu.Lock()
	p.membersHook = hook
	p.mu.Unlock()
}

func (p *fakePeers) setSendHook(hook func()) {
	p.mu.Lock()
	p.sendHook = hook
	p.mu.Unlock()
}

func (p *fakePeers) setMembersHookContext(hook func(context.Context)) {
	p.mu.Lock()
	p.membersHookCtx = hook
	p.mu.Unlock()
}

func (p *fakePeers) setRegisteredHook(hook func()) {
	p.mu.Lock()
	p.registeredHook = hook
	p.mu.Unlock()
}

// TestFakePeersCallbackPhaseOrderAndRegisteredState checks callbacks run in
// registration order with Registered false during callbacks and true only
// after all callbacks return, including on reconnect.
func TestFakePeersCallbackPhaseOrderAndRegisteredState(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	var (
		mu     sync.Mutex
		order  []string
		states []bool
	)
	for _, name := range []string{"first", "second"} {
		name := name
		peer.OnRegistered(func() {
			registered := peer.Registered()
			mu.Lock()
			order = append(order, name)
			states = append(states, registered)
			mu.Unlock()
		})
	}

	peer.SetRegistered(true)
	if !peer.Registered() {
		t.Fatal("Registered() is false after callbacks returned")
	}
	peer.SetRegistered(false)
	peer.SetRegistered(true)
	if !peer.Registered() {
		t.Fatal("Registered() is false after reconnect callbacks returned")
	}

	mu.Lock()
	gotOrder := append([]string(nil), order...)
	gotStates := append([]bool(nil), states...)
	mu.Unlock()
	wantOrder := []string{"first", "second", "first", "second"}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("callback order = %v, want %v", gotOrder, wantOrder)
	}
	if !slices.Equal(gotStates, []bool{false, false, false, false}) {
		t.Fatalf("Registered inside callbacks = %v, want all false", gotStates)
	}
	if peer.CallbackCalls() != 4 {
		t.Fatalf("callback calls = %d, want 4", peer.CallbackCalls())
	}
}

func cloneWakeSignals(signals map[session.SessionID]int64) map[session.SessionID]int64 {
	out := make(map[session.SessionID]int64, len(signals))
	for id, number := range signals {
		out[id] = number
	}
	return out
}
