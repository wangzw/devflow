package peers

import (
	"context"
	"errors"
	"fmt"
)

// Members lists the unique addresses in the dedicated topic other than the
// service's own unique address.
func (s *service) Members(ctx context.Context) ([]string, error) {
	gw, topic, err := s.readyForGatewayCall(ctx)
	if err != nil {
		return nil, err
	}
	listing, err := gw.ListTopic(ctx, topic)
	if err != nil {
		return nil, mapMembersError(err)
	}
	members := make([]string, 0, len(listing.UniqueAddresses))
	seen := make(map[string]struct{}, len(listing.UniqueAddresses))
	for _, address := range listing.UniqueAddresses {
		if address == listing.SelfUniqueAddress {
			continue
		}
		if _, ok := seen[address]; ok {
			continue
		}
		seen[address] = struct{}{}
		members = append(members, address)
	}
	return members, nil
}

func mapMembersError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNotRegistered) {
		return ErrNotRegistered
	}
	if isContextError(err) {
		return err
	}
	return fmt.Errorf("peers: list topic members: %w", err)
}

// readyForGatewayCall returns the gateway and dedicated topic when the service
// is registered, or ErrNotRegistered otherwise. While a registration attempt
// is in its callback phase it waits for that attempt to resolve.
func (s *service) readyForGatewayCall(ctx context.Context) (gateway, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, "", ErrNotRegistered
	}
	if s.registered && s.gw != nil && s.topic != "" {
		gw := s.gw
		topic := s.topic
		s.mu.Unlock()
		return gw, topic, nil
	}
	phase := s.callbackPhase
	if phase == nil {
		s.mu.Unlock()
		return nil, "", ErrNotRegistered
	}
	done := phase.done
	onWait := s.onGatewayWaitHook
	s.mu.Unlock()

	if onWait != nil {
		onWait()
	}
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-done:
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !phase.registered || s.stopped {
		return nil, "", ErrNotRegistered
	}
	if !s.registered || s.gw == nil || s.topic == "" {
		return nil, "", ErrNotRegistered
	}
	return s.gw, s.topic, nil
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
