package session

import "context"

type displacedEntry struct {
	ch      chan struct{}
	holders int
	closed  bool
}

type displacedRelease struct {
	svc      *service
	key      string
	entry    *displacedEntry
	released bool
}

var closedDisplacedChannel = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func (s *service) Displaced(ctx context.Context) (<-chan struct{}, func()) {
	key := callFrom(ctx).key()
	if key == "" {
		return closedDisplacedChannel, func() {}
	}

	s.displacedMu.Lock()
	defer s.displacedMu.Unlock()
	if s.displaced == nil {
		s.displaced = make(map[string]*displacedEntry)
	}
	entry, ok := s.displaced[key]
	if !ok {
		entry = &displacedEntry{ch: make(chan struct{})}
		s.displaced[key] = entry
	}
	entry.holders++
	r := &displacedRelease{svc: s, key: key, entry: entry}
	return entry.ch, r.release
}

func (r *displacedRelease) release() {
	r.svc.displacedMu.Lock()
	defer r.svc.displacedMu.Unlock()
	if r.released {
		return
	}
	r.released = true
	r.entry.holders--
	if current, ok := r.svc.displaced[r.key]; ok && current == r.entry && r.entry.holders == 0 {
		delete(r.svc.displaced, r.key)
	}
}

func (s *service) applyDisplacedCommit(displacedKey, requestKey string) {
	s.displacedMu.Lock()
	defer s.displacedMu.Unlock()
	if displacedKey != "" {
		if entry, ok := s.displaced[displacedKey]; ok && !entry.closed {
			entry.closed = true
			close(entry.ch)
		}
	}
	if requestKey != "" {
		if entry, ok := s.displaced[requestKey]; ok && entry.closed {
			delete(s.displaced, requestKey)
		}
	}
}
