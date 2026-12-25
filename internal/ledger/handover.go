package ledger

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

var _ session.HandoverStep = (*service)(nil)

var handOverOwnedKinds = []Kind{KindTask, KindUnit}

func (s *service) HandOver(tx *gorm.DB, from, to, by session.Session, at time.Time) (session.HandoverResult, error) {
	if to.ID == 0 {
		return s.checkRetire(tx, from)
	}
	var result session.HandoverResult
	wake, err := s.writeIn(tx, at, func(w *writer) error {
		var err error
		result, err = w.handOver(from, to, by)
		return err
	})
	if err != nil {
		return session.HandoverResult{}, err
	}
	result.AfterCommit = wake
	return result, nil
}

func (w *writer) handOver(from, to, by session.Session) (session.HandoverResult, error) {
	var result session.HandoverResult
	var err error
	w.by = by.ID
	if result.Owned, err = w.handOverOwners(from.ID, to.ID); err != nil {
		return session.HandoverResult{}, err
	}
	if result.Assigned, err = w.handOverAssignees(from, to, by); err != nil {
		return session.HandoverResult{}, err
	}
	if result.Waits, result.WaitsEnded, err = w.handOverWaits(from.ID, to.ID); err != nil {
		return session.HandoverResult{}, err
	}
	if result.Pending, err = countOpenPendings(w.tx, from.ID); err != nil {
		return session.HandoverResult{}, err
	}
	return result, nil
}

func (w *writer) handOverOwners(from, to session.SessionID) (int, error) {
	items, err := w.s.List(w.tx, Filter{Kinds: handOverOwnedKinds, Owner: from})
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, nil
	}
	ids := make([]ItemID, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	if err = w.touch(ids...); err != nil {
		return 0, err
	}
	data, err := encodeItemUpdatedChange(itemUpdateContent{owner: from}, itemUpdateContent{owner: to}, []string{"owner"})
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		if err := w.tx.Model(&itemRow{}).Where("id = ?", item.ID).Update("owner", to).Error; err != nil {
			return 0, fmt.Errorf("ledger: handing over the owner of item %d: %w", item.ID, err)
		}
		if err := w.note(Change{
			Project: item.Project,
			Item:    item.ID,
			Kind:    ChangeItemUpdated,
			Data:    data,
		}); err != nil {
			return 0, err
		}
	}
	return len(items), nil
}

func (w *writer) handOverAssignees(from, to, by session.Session) (int, error) {
	units, err := w.s.List(w.tx, Filter{Kinds: []Kind{KindUnit}, Assignee: from.ID})
	if err != nil {
		return 0, err
	}
	note := fmt.Sprintf("Handed over from %s to %s by %s", from.Name, to.Name, by.Name)
	caller := w.by
	w.by = 0
	defer func() { w.by = caller }()
	assigned := 0
	for _, unit := range units {
		if !unit.Dispatched {
			continue
		}
		if _, err := w.addEvent(newEvent{
			Item:     unit.ID,
			Event:    EventDispatched,
			Assignee: to.ID,
			Note:     note,
		}); err != nil {
			return 0, err
		}
		assigned++
	}
	return assigned, nil
}

func (w *writer) handOverWaits(from, to session.SessionID) (moved, ended int, err error) {
	var started []waitRow
	if err := w.tx.Where("ended_at IS NULL AND started_by = ?", from).
		Order("id ASC").Find(&started).Error; err != nil {
		return 0, 0, fmt.Errorf("ledger: loading open waits of session %d: %w", from, err)
	}
	for _, row := range started {
		if row.Kind == WaitAnswer && writeSessionValue(row.WaitedSessionID) == to {
			if err := w.endWaitByService(row); err != nil {
				return 0, 0, err
			}
			ended++
			continue
		}
		rewritten := row.wait()
		rewritten.StartedBy = to
		_, duplicate, err := loadOpenWait(w.tx, rewritten)
		if err != nil {
			return 0, 0, err
		}
		if duplicate {
			if err := w.endWaitByService(row); err != nil {
				return 0, 0, err
			}
			ended++
			continue
		}
		if err := w.tx.Model(&waitRow{}).Where("id = ?", row.ID).Update("started_by", to).Error; err != nil {
			return 0, 0, fmt.Errorf("ledger: handing over wait %d: %w", row.ID, err)
		}
		moved++
	}

	var asked []waitRow
	if err := w.tx.Where("ended_at IS NULL AND kind = ? AND waited_session_id = ?", WaitAnswer, from).
		Order("id ASC").Find(&asked).Error; err != nil {
		return 0, 0, fmt.Errorf("ledger: loading open waits on session %d: %w", from, err)
	}
	for _, row := range asked {
		if row.StartedBy == to {
			if err := w.endWaitByService(row); err != nil {
				return 0, 0, err
			}
			ended++
			continue
		}
		rewritten := row.wait()
		rewritten.WaitedSession = to
		_, duplicate, err := loadOpenWait(w.tx, rewritten)
		if err != nil {
			return 0, 0, err
		}
		if duplicate {
			if err := w.endWaitByService(row); err != nil {
				return 0, 0, err
			}
			ended++
			continue
		}
		if err := w.tx.Model(&waitRow{}).Where("id = ?", row.ID).Update("waited_session_id", to).Error; err != nil {
			return 0, 0, fmt.Errorf("ledger: handing over wait %d: %w", row.ID, err)
		}
		moved++
	}
	return moved, ended, nil
}

func (s *service) checkRetire(tx *gorm.DB, from session.Session) (session.HandoverResult, error) {
	owned, err := s.List(tx, Filter{Kinds: handOverOwnedKinds, Owner: from.ID})
	if err != nil {
		return session.HandoverResult{}, err
	}
	assigned, err := s.List(tx, Filter{Kinds: []Kind{KindUnit}, Assignee: from.ID})
	if err != nil {
		return session.HandoverResult{}, err
	}
	ended := make(map[ItemID]bool)
	openOwned, openAssigned := 0, 0
	for _, item := range owned {
		if item.Ended {
			ended[item.ID] = true
		} else {
			openOwned++
		}
	}
	for _, unit := range assigned {
		switch {
		case unit.Ended:
			ended[unit.ID] = true
		case unit.Dispatched:
			openAssigned++
		}
	}
	var openWaits int64
	if err = tx.Model(&waitRow{}).
		Where("ended_at IS NULL AND (started_by = ? OR (kind = ? AND waited_session_id = ?))", from.ID, WaitAnswer, from.ID).
		Count(&openWaits).Error; err != nil {
		return session.HandoverResult{}, fmt.Errorf("ledger: counting open waits of session %d: %w", from.ID, err)
	}
	if openOwned > 0 || openAssigned > 0 || openWaits > 0 {
		return session.HandoverResult{}, apperr.New(apperr.InvalidState,
			"session %s still has unfinished work: owner of %d unfinished items, assignee of %d unfinished dispatched units, %d open waits it recorded or is asked in; hand it over to another session instead of retiring it",
			from.Name, openOwned, openAssigned, openWaits)
	}
	return session.HandoverResult{Ended: len(ended)}, nil
}

func countOpenPendings(tx *gorm.DB, raisedBy session.SessionID) (int, error) {
	var count int64
	if err := tx.Model(&pendingRow{}).
		Where("raised_by = ? AND resolved_at IS NULL", raisedBy).
		Count(&count).Error; err != nil {
		return 0, fmt.Errorf("ledger: counting open pending items of session %d: %w", raisedBy, err)
	}
	return int(count), nil
}
