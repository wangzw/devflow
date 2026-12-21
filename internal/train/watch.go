package train

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	watchBufferCapacity = 64
	watchEventName      = "message"
)

type watchReadyFrame struct {
	Type       string    `json:"type"`
	Target     string    `json:"target"`
	Cursor     int64     `json:"cursor"`
	ObservedAt time.Time `json:"observed_at"`
}

type sseWatcher struct {
	events       chan Event
	closedCh     chan struct{}
	gracefulCh   chan struct{}
	closedOnce   sync.Once
	gracefulOnce sync.Once
	mu           sync.Mutex
	closed       bool
}

func newSSEWatcher() *sseWatcher {
	return &sseWatcher{
		events:     make(chan Event, watchBufferCapacity),
		closedCh:   make(chan struct{}),
		gracefulCh: make(chan struct{}),
	}
}

func (w *sseWatcher) enqueue(event Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	select {
	case w.events <- event:
		return true
	default:
		return false
	}
}

func (w *sseWatcher) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.closedOnce.Do(func() { close(w.closedCh) })
}

func (w *sseWatcher) closeGraceful() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.gracefulOnce.Do(func() { close(w.gracefulCh) })
}

type watchStream struct {
	mu       sync.Mutex
	stopped  bool
	sending  bool
	stopCh   chan struct{}
	stopOnce sync.Once
}

func newWatchStream() *watchStream {
	return &watchStream{stopCh: make(chan struct{})}
}

func (s *watchStream) trySend(writer *speedhttp.SSEWriter, data []byte) (bool, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return false, nil
	}
	s.sending = true
	s.mu.Unlock()

	err := writer.Send(watchEventName, data)

	s.mu.Lock()
	s.sending = false
	s.mu.Unlock()
	return true, err
}

func (s *watchStream) terminate(writer *speedhttp.SSEWriter) {
	s.mu.Lock()
	s.stopped = true
	sending := s.sending
	s.mu.Unlock()
	s.stopOnce.Do(func() { close(s.stopCh) })
	if sending {
		_ = writer.SetWriteDeadline(time.Now())
	}
}

func writeWatchStream(writer *speedhttp.SSEWriter, sub watchSubscription, w *sseWatcher, stream *watchStream) {
	ready, err := json.Marshal(watchReadyFrame{
		Type:       "ready",
		Target:     sub.Target,
		Cursor:     sub.Cursor,
		ObservedAt: sub.ObservedAt.UTC(),
	})
	if err != nil {
		return
	}
	if ok, err := stream.trySend(writer, ready); !ok || err != nil {
		return
	}
	for {
		select {
		case <-stream.stopCh:
			return
		case <-w.closedCh:
			return
		case <-w.gracefulCh:
			drainWatchEvents(writer, w, stream)
			return
		case event := <-w.events:
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			if ok, err := stream.trySend(writer, data); !ok || err != nil {
				return
			}
		}
	}
}

func drainWatchEvents(writer *speedhttp.SSEWriter, w *sseWatcher, stream *watchStream) {
	for {
		select {
		case <-stream.stopCh:
			return
		case <-w.closedCh:
			return
		default:
		}
		select {
		case event := <-w.events:
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			if ok, err := stream.trySend(writer, data); !ok || err != nil {
				return
			}
		default:
			return
		}
	}
}

func watchFailure(perr *apperr.Error) error {
	if perr == nil {
		return baseServerProblem()
	}
	return perr
}

// watchHandler resolves the optional project query and streams the resolved
// project's target events until the stream ends.
func watchHandler(m *Manager, drainingFor func(context.Context) <-chan struct{}) func(context.Context, WatchRequest, *speedhttp.Meta) (speedhttp.Reply, error) {
	if drainingFor == nil {
		drainingFor = speedhttp.Draining
	}
	return func(ctx context.Context, in WatchRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
		svc, err := resolveProject(ctx, m, in.Project)
		if err != nil {
			return nil, watchFailure(resolveProjectProblem(err))
		}
		target := decodeTargetPath(in.Target)
		actor, perr := svc.actorFor(ctx, target, targetAutoRegister)
		if perr != nil {
			return nil, watchFailure(perr)
		}
		w := newSSEWatcher()
		sub, ok := actor.subscribeWatch(ctx, w)
		if !ok {
			return nil, watchFailure(svc.watchSubscribeProblem(ctx, target))
		}

		return speedhttp.SSEReply(http.StatusOK, func(writer *speedhttp.SSEWriter) error {
			defer actor.unsubscribeWatch(w)
			stream := newWatchStream()
			done := make(chan struct{})
			go func() {
				defer close(done)
				writeWatchStream(writer, sub, w, stream)
			}()

			draining := drainingFor(ctx)
			writerDone := false
			select {
			case <-ctx.Done():
			case <-draining:
			case <-w.closedCh:
			case <-w.gracefulCh:
				select {
				case <-done:
					writerDone = true
				case <-ctx.Done():
				case <-draining:
				case <-w.closedCh:
				}
			case <-done:
				writerDone = true
			}
			stream.terminate(writer)
			if !writerDone {
				<-done
			}
			return nil
		}), nil
	}
}

// newWatchHandler returns the watch handler wrapped by the declared reply
// operation.
func newWatchHandler(m *Manager) gin.HandlerFunc {
	return newWatchHandlerWithDraining(m, speedhttp.Draining)
}

// newWatchHandlerWithDraining returns the watch handler using drainingFor to
// obtain the draining signal; nil drainingFor uses speedhttp.Draining.
func newWatchHandlerWithDraining(m *Manager, drainingFor func(context.Context) <-chan struct{}) gin.HandlerFunc {
	return trainWatchOperation.Handle(watchHandler(m, drainingFor))
}

func (s *Service) watchSubscribeProblem(ctx context.Context, target string) *apperr.Error {
	if err := ctx.Err(); err != nil {
		return contextProblem(s, err)
	}
	if s == nil || s.store == nil || s.db == nil {
		return newInternalProblem(s, errTargetUnavailable)
	}
	row, found, err := s.store.targetByKey(s.db, s.repoKey(), target)
	if err != nil {
		return newStoreProblem(s, "loading target", err)
	}
	if !found || row.InvalidAt != nil {
		return newNotFoundProblem("target not found", "target is not registered or is invalid")
	}
	return newInternalProblem(s, errTargetUnavailable)
}
