package notify

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

type notifyReadRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	QueriedAt *time.Time        `gorm:"column:queried_at"`
}

// ReadStates returns the read state of every session in the caller's
// transaction. Sessions without a notify_reads row or with a NULL queried_at
// have a nil LastQueriedAt.
func (m *module) ReadStates(tx *gorm.DB) ([]ReadState, error) {
	sessions, err := m.session.All(tx)
	if err != nil {
		return nil, err
	}
	reads, err := readNotifyReads(tx)
	if err != nil {
		return nil, err
	}
	states := make([]ReadState, 0, len(sessions))
	for _, s := range sessions {
		var lastQueriedAt *time.Time
		if queriedAt, ok := reads[s.ID]; ok {
			at := queriedAt
			lastQueriedAt = &at
		}
		states = append(states, ReadState{
			Session:       s.ID,
			LastQueriedAt: lastQueriedAt,
			Wake:          m.wakeOf(s, lastQueriedAt),
		})
	}
	return states, nil
}

func readNotifyReads(tx *gorm.DB) (map[session.SessionID]time.Time, error) {
	rows := make([]notifyReadRow, 0)
	if err := tx.Raw(`SELECT session_id, queried_at FROM notify_reads`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	reads := make(map[session.SessionID]time.Time, len(rows))
	for _, row := range rows {
		if row.QueriedAt == nil {
			continue
		}
		reads[row.SessionID] = *row.QueriedAt
	}
	return reads, nil
}

// wakeOf computes the current wake state of s from its saved address and the
// in-memory peers and wake confirmation state.
func (m *module) wakeOf(s session.Session, _ *time.Time) Wake {
	return m.wakeStatus(s.ID, s.PeersAddress)
}
