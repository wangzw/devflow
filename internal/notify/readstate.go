package notify

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

type notifyReadRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	Acked     int64             `gorm:"column:acked"`
	Offered   int64             `gorm:"column:offered"`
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
	reads, err := readNotifyReadRows(tx)
	if err != nil {
		return nil, err
	}
	states := make([]ReadState, 0, len(sessions))
	for _, s := range sessions {
		var lastQueriedAt *time.Time
		if row, ok := reads[s.ID]; ok && row.QueriedAt != nil {
			at := *row.QueriedAt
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

func readNotifyReadRows(tx *gorm.DB) (map[session.SessionID]notifyReadRow, error) {
	rows := make([]notifyReadRow, 0)
	if err := tx.Raw(
		`SELECT session_id, acked, offered, queried_at FROM notify_reads WHERE session_id <> 0`,
	).Scan(&rows).Error; err != nil {
		return nil, err
	}
	reads := make(map[session.SessionID]notifyReadRow, len(rows))
	for _, row := range rows {
		reads[row.SessionID] = row
	}
	return reads, nil
}

func readNotifyReads(tx *gorm.DB) (map[session.SessionID]time.Time, error) {
	rows, err := readNotifyReadRows(tx)
	if err != nil {
		return nil, err
	}
	reads := make(map[session.SessionID]time.Time, len(rows))
	for id, row := range rows {
		if row.QueriedAt == nil {
			continue
		}
		reads[id] = *row.QueriedAt
	}
	return reads, nil
}

func readNotifyRead(tx *gorm.DB, id session.SessionID) (notifyReadRow, bool, error) {
	rows := make([]notifyReadRow, 0, 1)
	if err := tx.Raw(
		`SELECT session_id, acked, offered, queried_at FROM notify_reads WHERE session_id = ? AND session_id <> 0`,
		int64(id),
	).Scan(&rows).Error; err != nil {
		return notifyReadRow{}, false, err
	}
	if len(rows) == 0 {
		return notifyReadRow{SessionID: id}, false, nil
	}
	return rows[0], true, nil
}

// wakeOf computes the current wake state of s from its saved address and the
// in-memory peers and wake confirmation state.
func (m *module) wakeOf(s session.Session, _ *time.Time) Wake {
	return m.wakeStatus(s.ID, s.PeersAddress)
}
