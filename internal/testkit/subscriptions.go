package testkit

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/vislake/speed/pkg/mcp/eventsclient"
)

type subscriptionTracker struct {
	mu   sync.Mutex
	subs map[*eventsclient.Subscription]struct{}
}

func (t *subscriptionTracker) track(sub *eventsclient.Subscription, exited *atomic.Bool) error {
	if sub == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if exited != nil && exited.Load() {
		return errSessionExited
	}
	if t.subs == nil {
		t.subs = make(map[*eventsclient.Subscription]struct{})
	}
	t.subs[sub] = struct{}{}
	return nil
}

func (t *subscriptionTracker) closeAll() {
	t.mu.Lock()
	subs := make([]*eventsclient.Subscription, 0, len(t.subs))
	for sub := range t.subs {
		subs = append(subs, sub)
	}
	clear(t.subs)
	t.mu.Unlock()
	for _, sub := range subs {
		_ = sub.Close()
	}
}

func (s *FakeSession) eventsClient() *eventsclient.Client {
	return &eventsclient.Client{
		URL:  s.endpoint,
		HTTP: s.client,
		Info: eventsclient.Implementation{Name: "devflow-testkit", Version: "1"},
	}
}

// ListEvents returns the event types offered by the MCP endpoint through the
// speed events client. It does not fail the test, returns errSessionExited
// after Exit, and returns the speed result or error unchanged.
func (s *FakeSession) ListEvents(ctx context.Context) (eventsclient.ListResult, error) {
	if s.exited.Load() {
		return eventsclient.ListResult{}, errSessionExited
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.eventsClient().List(ctx, "")
}

// Subscribe opens one event subscription through the speed events client and
// tracks it so Exit closes it. It does not fail the test, returns
// errSessionExited after Exit, and returns the speed subscription or error
// unchanged.
func (s *FakeSession) Subscribe(ctx context.Context, req eventsclient.StreamRequest) (*eventsclient.Subscription, error) {
	if s.exited.Load() {
		return nil, errSessionExited
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sub, err := s.eventsClient().Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := s.subscriptions.track(sub, &s.exited); err != nil {
		_ = sub.Close()
		return nil, err
	}
	return sub, nil
}
