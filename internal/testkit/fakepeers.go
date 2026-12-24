package testkit

import (
	"context"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/peers"
)

const defaultFakePeersTopic = "devflow-0123456789abcdef"

// PeersMessage is one message recorded by FakePeers.Send.
type PeersMessage struct {
	Address string
	Text    string
	SentAt  time.Time
}

type registrationPhase struct {
	done       chan struct{}
	stop       chan struct{}
	registered bool
}

// FakePeers is an in-memory peers.Service test double. The zero value is ready
// for use with the default topic devflow-0123456789abcdef and not registered.
type FakePeers struct {
	mu         sync.Mutex
	topic      string
	topicSet   bool
	registered bool
	callbacks  []func()
	regEpoch   uint64
	phase      *registrationPhase
	members    []string
	failSend   map[string]error
	sent       []PeersMessage
	listed     []time.Time
	now        func() time.Time
	onWait     func()
}

var _ peers.Service = (*FakePeers)(nil)

// Topic returns the topic set by SetTopic, or the default topic when SetTopic
// has not been called.
func (p *FakePeers) Topic() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.topicSet {
		return defaultFakePeersTopic
	}
	return p.topic
}

// Registered reports whether SetRegistered(true) completed its registration
// callbacks.
func (p *FakePeers) Registered() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.registered
}

// OnRegistered registers f to run in order when SetRegistered(true) moves the
// fake from unregistered to registered. A nil f is ignored.
func (p *FakePeers) OnRegistered(f func()) {
	if f == nil {
		return
	}
	p.mu.Lock()
	p.callbacks = append(p.callbacks, f)
	p.mu.Unlock()
}

// Members returns the addresses set by SetMembers, deduplicated, and records
// the listing time. It returns peers.ErrNotRegistered while unregistered.
func (p *FakePeers) Members(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := p.waitRegistered(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !p.registered {
		return nil, peers.ErrNotRegistered
	}
	p.listed = append(p.listed, p.nowLocked())
	return append([]string(nil), p.members...), nil
}

// Send records text sent to address and the send time. A configured FailSend
// error is returned without recording; it never retries or uses the network.
func (p *FakePeers) Send(ctx context.Context, address, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := p.waitRegistered(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.registered {
		return peers.ErrNotRegistered
	}
	if err, ok := p.failSend[address]; ok {
		return err
	}
	p.sent = append(p.sent, PeersMessage{Address: address, Text: text, SentAt: p.nowLocked()})
	return nil
}

func (p *FakePeers) waitRegistered(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	if p.registered {
		p.mu.Unlock()
		return nil
	}
	phase := p.phase
	onWait := p.onWait
	p.mu.Unlock()
	if phase == nil {
		return peers.ErrNotRegistered
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-phase.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mu.Lock()
	ok := phase.registered && p.registered
	p.mu.Unlock()
	if !ok {
		return peers.ErrNotRegistered
	}
	return nil
}

// SetTopic sets the topic returned by Topic. An empty string simulates an
// unavailable topic file.
func (p *FakePeers) SetTopic(topic string) {
	p.mu.Lock()
	p.topic = topic
	p.topicSet = true
	p.mu.Unlock()
}

// SetRegistered moves the fake between unregistered and registered. The false
// to true transition invokes the OnRegistered callbacks in order before
// Registered reports true; callbacks observe Registered as false and concurrent
// Members and Send calls wait until the callbacks return. Setting false during
// a callback phase detaches that phase and stops the remaining callbacks, as a
// disconnect does in the production peers service.
func (p *FakePeers) SetRegistered(ok bool) {
	if !ok {
		p.mu.Lock()
		p.registered = false
		p.regEpoch++
		if p.phase != nil {
			phase := p.phase
			p.phase = nil
			close(phase.stop)
		}
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	if p.registered || p.phase != nil {
		p.mu.Unlock()
		return
	}
	callbacks := append([]func(){}, p.callbacks...)
	phase := &registrationPhase{done: make(chan struct{}), stop: make(chan struct{})}
	epoch := p.regEpoch
	p.phase = phase
	p.mu.Unlock()

	completed := false
	defer func() {
		p.mu.Lock()
		succeeded := completed && p.regEpoch == epoch && p.phase == phase
		if p.phase == phase {
			p.phase = nil
		}
		if succeeded {
			p.registered = true
		}
		phase.registered = succeeded
		close(phase.done)
		p.mu.Unlock()
	}()
	for _, f := range callbacks {
		if phaseStopped(phase) {
			break
		}
		if f != nil {
			f()
		}
	}
	completed = !phaseStopped(phase)
}

func phaseStopped(phase *registrationPhase) bool {
	select {
	case <-phase.stop:
		return true
	default:
		return false
	}
}

// SetMembers sets the addresses Members returns.
func (p *FakePeers) SetMembers(addresses ...string) {
	seen := make(map[string]struct{}, len(addresses))
	members := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if _, ok := seen[address]; ok {
			continue
		}
		seen[address] = struct{}{}
		members = append(members, address)
	}
	p.mu.Lock()
	p.members = members
	p.mu.Unlock()
}

// FailSend makes Send to address return err. A nil err restores success.
func (p *FakePeers) FailSend(address string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		delete(p.failSend, address)
		return
	}
	if p.failSend == nil {
		p.failSend = make(map[string]error)
	}
	p.failSend[address] = err
}

// Sent returns a copy of the successfully sent messages.
func (p *FakePeers) Sent() []PeersMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PeersMessage(nil), p.sent...)
}

// Listed returns a copy of the timestamps recorded by successful Members calls.
func (p *FakePeers) Listed() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Time(nil), p.listed...)
}

func (p *FakePeers) nowLocked() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *FakePeers) bindClock(clk clock.Clock) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if clk == nil {
		p.now = nil
		return
	}
	p.now = clk.Now
}

func (p *FakePeers) setOnWait(f func()) {
	p.mu.Lock()
	p.onWait = f
	p.mu.Unlock()
}

func (p *FakePeers) resetRegistration() {
	p.mu.Lock()
	p.registered = false
	p.callbacks = nil
	p.regEpoch++
	if p.phase != nil {
		phase := p.phase
		p.phase = nil
		close(phase.stop)
	}
	p.mu.Unlock()
}
