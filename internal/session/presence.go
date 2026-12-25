package session

import (
	"context"
	"log/slog"
	"maps"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	presenceEvery      = time.Minute
	presenceWorkerName = "session.presence"
)

type offlineMark struct {
	id    SessionID
	since time.Time
}

func (m offlineMark) same(other offlineMark) bool {
	return m.id == other.id && m.since.Equal(other.since)
}

type presenceWrite struct {
	id           SessionID
	lastCall     time.Time
	offlineSince time.Time
}

type presencePlan struct {
	writes []presenceWrite
	marked map[string]offlineMark
}

func newPresenceLoop(s *service) *worker.Loop {
	return worker.New(s.clock, worker.Options{Name: presenceWorkerName, Every: presenceEvery}, s.presenceRound)
}

func (s *service) startPresence(ctx context.Context) {
	if !s.presenceOn {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}
	s.mu.Lock()
	s.startedAt = s.clock.Now()
	s.mu.Unlock()
	if err := s.loadOffline(ctx); err != nil {
		logger.Error("read offline sessions on start", "error", err)
	}
	s.presence.Start(log.WithLogger(ctx, logger))
}

func (s *service) loadOffline(ctx context.Context) error {
	rows, err := s.readPresenceRows(ctx)
	if err != nil {
		return err
	}
	s.planPresence(rows, nil, s.clock.Now(), false)
	return nil
}

func (s *service) stopPresence(ctx context.Context) {
	if !s.presenceOn {
		return
	}
	s.presence.Stop()
	if err := s.saveCalls(ctx); err != nil {
		logger := s.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error("save last calls on stop", "error", err)
	}
}

// Idle reports whether the presence work has nothing to run now.
func (s *service) Idle() bool {
	return s.presence.Idle()
}

func (s *service) recordCall(key string) (time.Time, offlineMark, bool) {
	at := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.online[key] = at
	if s.presenceOn {
		s.unsaved[key] = at
	}
	mark, offline := s.offline[key]
	return at, mark, offline
}

func (s *service) noteSuccess(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	at, mark, offline := s.recordCall(key)
	if !offline {
		return nil
	}
	saved := false
	err := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		rows := make([]sessionRow, 0, 1)
		if err := tx.Table("sessions").
			Select(`id, "key", last_call_at, offline_since`).
			Where("id = ? AND retired_at IS NULL", int64(mark.id)).
			Limit(1).
			Find(&rows).Error; err != nil {
			return apperr.Wrap(apperr.Internal, err, "")
		}
		if len(rows) == 0 || rows[0].Key != key || rows[0].OfflineSince == nil {
			return nil
		}
		saved = true
		return writePresence(tx, presenceWrite{id: mark.id, lastCall: latest(utcOrZero(rows[0].LastCallAt), at)})
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	if current, ok := s.offline[key]; ok && current.same(mark) {
		delete(s.offline, key)
	}
	if saved && s.unsaved[key].Equal(at) {
		delete(s.unsaved, key)
	}
	s.mu.Unlock()
	return nil
}

func (s *service) presenceRound(ctx context.Context) error {
	return s.persist(ctx, true)
}

func (s *service) saveCalls(ctx context.Context) error {
	return s.persist(ctx, false)
}

func (s *service) persist(ctx context.Context, mark bool) error {
	now := s.clock.Now()
	calls := s.unsavedCalls()
	if !mark && len(calls) == 0 {
		return nil
	}
	rows, err := s.readPresenceRows(ctx)
	if err != nil {
		return err
	}
	plan := s.planPresence(rows, calls, now, mark)
	marked := plan.marked
	if len(plan.writes) > 0 {
		err = dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
			fresh, readErr := presenceRows(tx)
			if readErr != nil {
				return readErr
			}
			plan = s.planPresence(fresh, calls, now, mark)
			maps.Copy(marked, plan.marked)
			for _, w := range plan.writes {
				if writeErr := writePresence(tx, w); writeErr != nil {
					return writeErr
				}
			}
			return nil
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		for key, m := range marked {
			if current, ok := s.offline[key]; ok && current.same(m) {
				delete(s.offline, key)
			}
		}
		return err
	}
	for key, at := range calls {
		if s.unsaved[key].Equal(at) {
			delete(s.unsaved, key)
		}
	}
	return nil
}

func (s *service) readPresenceRows(ctx context.Context) ([]sessionRow, error) {
	var rows []sessionRow
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		var err error
		rows, err = presenceRows(tx)
		return err
	})
	return rows, err
}

func presenceRows(tx *gorm.DB) ([]sessionRow, error) {
	rows := make([]sessionRow, 0)
	if err := tx.Table("sessions").
		Select(`id, "key", last_call_at, offline_since`).
		Where("retired_at IS NULL").
		Find(&rows).Error; err != nil {
		return nil, apperr.Wrap(apperr.Internal, err, "")
	}
	return rows, nil
}

func (s *service) unsavedCalls() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Time, len(s.unsaved))
	for key, at := range s.unsaved {
		out[key] = at
	}
	return out
}

// planPresence holds s.mu while it reads the in-memory call times and publishes the
// offline set. A call either reaches s.online before a plan, which then does not mark its
// session, or finds the session marked and clears the mark itself: its write transaction
// runs after this round's write commits, or before it, and then the recheck no longer marks it.
func (s *service) planPresence(rows []sessionRow, calls map[string]time.Time, now time.Time, mark bool) presencePlan {
	s.mu.Lock()
	defer s.mu.Unlock()
	plan := presencePlan{marked: make(map[string]offlineMark)}
	offline := make(map[string]offlineMark, len(s.offline))
	for _, row := range rows {
		w := presenceWrite{id: row.ID, lastCall: utcOrZero(row.LastCallAt), offlineSince: utcOrZero(row.OfflineSince)}
		changed := false
		if at, ok := calls[row.Key]; ok {
			if at.After(w.lastCall) {
				w.lastCall = at
				changed = true
			}
			if !w.offlineSince.IsZero() && !at.Before(w.offlineSince) {
				w.offlineSince = time.Time{}
				changed = true
			}
		}
		if mark && w.offlineSince.IsZero() && !s.startedAt.IsZero() {
			due := latest(latest(w.lastCall, s.startedAt), s.online[row.Key]).Add(s.offlineAfter)
			if !now.Before(due) {
				w.offlineSince = due
				changed = true
				plan.marked[row.Key] = offlineMark{id: row.ID, since: due}
			}
		}
		if !w.offlineSince.IsZero() {
			offline[row.Key] = offlineMark{id: row.ID, since: w.offlineSince}
		}
		if changed {
			plan.writes = append(plan.writes, w)
		}
	}
	s.offline = offline
	return plan
}

func writePresence(tx *gorm.DB, w presenceWrite) error {
	if err := tx.Exec(
		`UPDATE sessions SET last_call_at = ?, offline_since = ? WHERE id = ? AND retired_at IS NULL`,
		nullableTime(w.lastCall), nullableTime(w.offlineSince), int64(w.id),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func nullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC()
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
