package peers

import "context"

type registrationEvent struct {
	ctx   context.Context
	epoch uint64
}

func (s *service) run(ctx context.Context, gw gateway) {
	callbacks := gatewayCallbacks{
		Registered: func(regCtx context.Context) {
			s.mu.Lock()
			epoch := s.epoch
			stopped := s.stopped
			s.mu.Unlock()
			if stopped {
				return
			}
			s.pushRegistration(regCtx, epoch)
		},
		Disconnected:    s.handleDisconnected,
		VersionMismatch: s.handleVersionMismatch,
	}
	if err := gw.Register(callbacks); err != nil {
		if ctx.Err() == nil {
			s.logger.Warn("peers: cannot register with broker", "error", err)
		}
		return
	}
	for {
		ev, ok := s.nextRegistration(ctx)
		if !ok {
			return
		}
		s.handleRegistered(ctx, gw, ev)
	}
}

func (s *service) pushRegistration(regCtx context.Context, epoch uint64) {
	s.eventsMu.Lock()
	s.events = append(s.events, registrationEvent{ctx: regCtx, epoch: epoch})
	s.eventsMu.Unlock()
	select {
	case s.eventWake <- struct{}{}:
	default:
	}
}

func (s *service) nextRegistration(ctx context.Context) (registrationEvent, bool) {
	for {
		if ctx.Err() != nil {
			return registrationEvent{}, false
		}
		s.eventsMu.Lock()
		if len(s.events) > 0 {
			ev := s.events[0]
			s.events = s.events[1:]
			s.eventsMu.Unlock()
			return ev, true
		}
		s.eventsMu.Unlock()
		select {
		case <-ctx.Done():
			return registrationEvent{}, false
		case <-s.eventWake:
		}
	}
}

func (s *service) handleDisconnected() {
	s.mu.Lock()
	s.epoch++
	s.registered = false
	s.versionMismatchLogged = false
	if s.active != nil {
		s.active.cancel()
	}
	s.resolveCallbackPhaseLocked(false)
	s.mu.Unlock()
}

func (s *service) resolveCallbackPhaseLocked(registered bool) {
	phase := s.callbackPhase
	if phase == nil || phase.resolved {
		return
	}
	phase.resolved = true
	phase.registered = registered
	s.callbackPhase = nil
	close(phase.done)
}

func (s *service) handleVersionMismatch() {
	s.mu.Lock()
	s.registered = false
	shouldLog := !s.versionMismatchLogged
	s.versionMismatchLogged = true
	s.mu.Unlock()
	if shouldLog {
		s.logger.Warn("peers: broker version mismatch; waiting for connection to drop")
	}
}

func (s *service) handleRegistered(ctx context.Context, gw gateway, ev registrationEvent) {
	if ev.ctx != nil && ev.ctx.Err() != nil {
		return
	}

	regCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if ev.ctx != nil {
		stopLink := context.AfterFunc(ev.ctx, cancel)
		defer stopLink()
	}

	attempt := &registrationAttempt{cancel: cancel}
	s.mu.Lock()
	if s.stopped || ev.epoch != s.epoch {
		s.mu.Unlock()
		return
	}
	s.registered = false
	s.versionMismatchLogged = false
	if s.active != nil {
		s.active.cancel()
	}
	s.active = attempt
	topic := s.topic
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.active == attempt {
			s.active = nil
		}
		s.mu.Unlock()
	}()

	if err := s.joinWithBackoff(regCtx, gw, topic); err != nil {
		return
	}

	phase := &callbackPhase{done: make(chan struct{})}
	s.mu.Lock()
	if s.stopped || ev.epoch != s.epoch || regCtx.Err() != nil || s.active != attempt {
		s.mu.Unlock()
		return
	}
	s.registered = false
	s.callbackPhase = phase
	callbacks := append([]func(){}, s.callbacks...)
	beforeCallbacks := s.beforeCallbacksHook
	s.mu.Unlock()

	if beforeCallbacks != nil {
		beforeCallbacks()
	}
	for _, callback := range callbacks {
		if regCtx.Err() != nil {
			break
		}
		if callback != nil {
			callback()
		}
	}

	s.mu.Lock()
	if s.callbackPhase == phase {
		succeeded := !s.stopped && ev.epoch == s.epoch && regCtx.Err() == nil && !phase.resolved
		if succeeded {
			s.registered = true
		}
		s.resolveCallbackPhaseLocked(succeeded)
	}
	s.mu.Unlock()
}

func (s *service) joinWithBackoff(ctx context.Context, gw gateway, topic string) error {
	backoff := joinBackoffInitial
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := gw.Join(ctx, topic)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		timer := s.clock.After(backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer:
		}
		if backoff < joinBackoffMax {
			backoff *= 2
			if backoff > joinBackoffMax {
				backoff = joinBackoffMax
			}
		}
	}
}
