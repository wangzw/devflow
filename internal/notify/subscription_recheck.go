package notify

// recheckSubscriptionChannel returns the Recheck closure for one
// subscription. It holds the subscription's takeover channel and whether the
// closed channel has already been handed to speed. Speed serializes the hooks
// of one subscription, so the flag needs no lock. The closure never closes the
// channel, which is owned by session.
func recheckSubscriptionChannel(displaced <-chan struct{}) func() <-chan struct{} {
	handedOff := false
	return func() <-chan struct{} {
		if handedOff {
			return nil
		}
		if channelClosed(displaced) {
			handedOff = true
		}
		return displaced
	}
}

// watchSubscriptionDisplaced waits for sub's takeover channel to close and
// runs the structural cleanup hook under the session state lock. It exits on
// sub.closeDone when Close runs, even if the channel never closes.
func (m *module) watchSubscriptionDisplaced(st *sessionSubscriptionState, sub *openSubscription) {
	go func() {
		select {
		case <-sub.displaced:
			st.mu.Lock()
			if !sub.closed.Load() {
				m.onKeyChannelClosedLocked(st, sub)
			}
			st.mu.Unlock()
			m.flushSubscriptionWakeEvents(st)
		case <-sub.closeDone:
		}
	}()
}
