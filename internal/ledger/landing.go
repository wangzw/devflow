package ledger

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/worker"
)

type landing struct {
	s    *service
	loop *worker.Loop

	mu          sync.Mutex
	seen        int64
	started     bool
	stopped     bool
	cancel      context.CancelFunc
	forwardDone chan struct{}
}

func newLanding(s *service) *landing {
	l := &landing{s: s}
	l.loop = worker.New(s.clock, worker.Options{
		Name:  "landing",
		Every: time.Minute,
	}, l.run)
	return l
}

func (l *landing) start(ctx context.Context) error {
	l.mu.Lock()
	if l.started || l.stopped {
		l.mu.Unlock()
		return nil
	}
	l.started = true
	signals := l.s.external.Subscribe()
	forwardCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	l.cancel = cancel
	l.forwardDone = done
	l.loop.Start(ctx)
	go l.forward(forwardCtx, signals, done)
	l.mu.Unlock()
	return nil
}

func (l *landing) forward(ctx context.Context, signals <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			l.loop.Wake()
		}
	}
}

func (l *landing) stop() {
	l.mu.Lock()
	l.stopped = true
	cancel := l.cancel
	done := l.forwardDone
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	l.loop.Stop()
}

func (l *landing) wake() {
	l.loop.Wake()
}

func (l *landing) run(ctx context.Context) error {
	ctx = withLandingWarnings(ctx)
	seen, readErr := l.readChanges(ctx)
	l.mu.Lock()
	if seen > l.seen {
		l.seen = seen
	}
	l.mu.Unlock()
	boardErr := l.checkBoarded(ctx)
	segmentErr := l.fillSegments(ctx)
	sizeErr := l.fillSizes(ctx)
	return errors.Join(readErr, boardErr, segmentErr, sizeErr)
}

func (l *landing) idle() bool {
	l.mu.Lock()
	if !l.started || l.stopped {
		l.mu.Unlock()
		return true
	}
	after := l.seen
	l.mu.Unlock()

	changes, err := l.s.external.Changes(l.s.db, after, 1)
	if err != nil || len(changes) > 0 {
		return false
	}
	return l.loop.Idle()
}
