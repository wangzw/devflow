package external

import (
	"context"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

const fetchLimit = 2 * time.Minute

const emptyRegisteredCloneDetail = "the registered clone already belongs to another project; register it again with a new path"

type fetchState struct {
	mu     sync.Mutex
	run    *fetchRun
	queued []*fetchWait
}

type fetchRun struct {
	cancel  context.CancelCauseFunc
	waiters map[*fetchWait]struct{}
	done    chan struct{}
}

type fetchWait struct {
	result chan error
}

func (m *module) fetchTarget(ctx context.Context, id ProjectID) error {
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}

	m.fetchMu.Lock()
	if m.fetchStopped {
		m.fetchMu.Unlock()
		return fetchStoppedError()
	}
	if m.fetches == nil {
		m.fetches = make(map[ProjectID]*fetchState)
	}
	q := m.fetches[id]
	if q == nil {
		q = &fetchState{}
		m.fetches[id] = q
	}
	m.fetchMu.Unlock()

	w := &fetchWait{result: make(chan error, 1)}
	q.mu.Lock()
	if q.run == nil {
		if err := m.startFetchLocked(id, q, []*fetchWait{w}); err != nil {
			q.mu.Unlock()
			return err
		}
	} else {
		q.queued = append(q.queued, w)
	}
	q.mu.Unlock()

	select {
	case err := <-w.result:
		return err
	case <-ctx.Done():
		m.removeWaiter(q, w)
		return context.Cause(ctx)
	}
}

func (m *module) startFetchLocked(id ProjectID, q *fetchState, waiters []*fetchWait) error {
	m.fetchMu.Lock()
	if m.fetchStopped {
		m.fetchMu.Unlock()
		return fetchStoppedError()
	}
	m.fetchWG.Add(1)
	m.fetchMu.Unlock()

	base, cancel := context.WithCancelCause(context.Background())
	run := &fetchRun{
		cancel:  cancel,
		waiters: make(map[*fetchWait]struct{}, len(waiters)),
		done:    make(chan struct{}),
	}
	for _, w := range waiters {
		run.waiters[w] = struct{}{}
	}
	q.run = run

	go func() {
		defer m.fetchWG.Done()
		err := m.fetchOnce(base, id)
		m.finishFetch(id, q, run, err)
		cancel(context.Canceled)
		close(run.done)
	}()
	return nil
}

func (m *module) finishFetch(id ProjectID, q *fetchState, run *fetchRun, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for w := range run.waiters {
		w.result <- err
	}
	run.waiters = nil
	if q.run == run {
		q.run = nil
	}
	if len(q.queued) > 0 {
		waiters := q.queued
		q.queued = nil
		if startErr := m.startFetchLocked(id, q, waiters); startErr != nil {
			for _, w := range waiters {
				w.result <- startErr
			}
		}
	}
}

func (m *module) removeWaiter(q *fetchState, w *fetchWait) {
	var wait chan struct{}
	q.mu.Lock()
	if q.run != nil {
		delete(q.run.waiters, w)
	}
	for i, queued := range q.queued {
		if queued == w {
			q.queued = append(q.queued[:i], q.queued[i+1:]...)
			break
		}
	}
	if q.run != nil && len(q.run.waiters) == 0 {
		q.run.cancel(context.Canceled)
		wait = q.run.done
	}
	q.mu.Unlock()
	if wait != nil {
		<-wait
	}
}

func (m *module) stopFetches() {
	m.fetchMu.Lock()
	m.fetchStopped = true
	states := make([]*fetchState, 0, len(m.fetches))
	for _, q := range m.fetches {
		states = append(states, q)
	}
	m.fetchMu.Unlock()

	for _, q := range states {
		q.mu.Lock()
		if q.run != nil {
			q.run.cancel(context.Canceled)
		}
		for _, w := range q.queued {
			w.result <- fetchStoppedError()
		}
		q.queued = nil
		q.mu.Unlock()
	}
	m.fetchWG.Wait()
}

func (m *module) fetchOnce(ctx context.Context, id ProjectID) error {
	limited, cancel := withLimit(ctx, m.clock, fetchLimit)
	defer cancel()

	var clone, target string
	if err := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
		registered, _, err := m.clonesOf(tx, id)
		if err != nil {
			return err
		}
		project, err := m.Get(tx, id)
		if err != nil {
			return err
		}
		clone, target = registered, project.Target
		return nil
	}); err != nil {
		return err
	}
	if clone == "" {
		return apperr.New(apperr.ExternalUnavailable, "%s", emptyRegisteredCloneDetail)
	}
	return m.git.FetchTarget(limited, clone, target)
}

func fetchStoppedError() error {
	return apperr.New(apperr.Stopping, "the service is stopping and cannot fetch the target branch")
}
