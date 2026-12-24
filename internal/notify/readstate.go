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

type notifyReadStatsRow struct {
	SessionID         session.SessionID `gorm:"column:session_id"`
	Unread            int               `gorm:"column:unread"`
	OldestUnreadAt    *string           `gorm:"column:oldest_unread_at"`
	OldestUnofferedAt *string           `gorm:"column:oldest_unoffered_at"`
}

type notifyReadStats struct {
	Unread            int
	OldestUnreadAt    *time.Time
	OldestUnofferedAt *time.Time
}

const (
	readNotifyReadStatsQuery = `
SELECT nr.session_id AS session_id,
       SUM(CASE WHEN nr.number > COALESCE(r.acked, 0) THEN 1 ELSE 0 END) AS unread,
       MIN(CASE WHEN nr.number > COALESCE(r.acked, 0) THEN n.created_at END) AS oldest_unread_at,
       MIN(CASE WHEN nr.number > COALESCE(r.offered, 0) THEN n.created_at END) AS oldest_unoffered_at
FROM notification_recipients nr
JOIN notifications n ON n.number = nr.number
LEFT JOIN notify_reads r ON r.session_id = nr.session_id
GROUP BY nr.session_id`

	storedTimeLayout = "2006-01-02 15:04:05.999999999-07:00"
)

// ReadStates returns the read state of every session in the caller's
// transaction. Sessions without a notify_reads row or with a NULL queried_at
// have a nil LastQueriedAt; sessions without unread or unoffered
// notifications have Unread 0 and nil oldest times.
func (m *module) ReadStates(tx *gorm.DB) ([]ReadState, error) {
	sessions, err := m.session.All(tx)
	if err != nil {
		return nil, err
	}
	reads, err := readNotifyReadRows(tx)
	if err != nil {
		return nil, err
	}
	stats, err := readNotifyReadStats(tx)
	if err != nil {
		return nil, err
	}
	states := make([]ReadState, 0, len(sessions))
	for _, s := range sessions {
		row := reads[s.ID]
		var lastQueriedAt *time.Time
		if row.QueriedAt != nil {
			at := *row.QueriedAt
			lastQueriedAt = &at
		}
		stat := stats[s.ID]
		states = append(states, ReadState{
			Session:           s.ID,
			Acked:             row.Acked,
			Offered:           row.Offered,
			Unread:            stat.Unread,
			OldestUnreadAt:    stat.OldestUnreadAt,
			OldestUnofferedAt: stat.OldestUnofferedAt,
			LastQueriedAt:     lastQueriedAt,
			Wake:              m.wakeOf(s, lastQueriedAt),
		})
	}
	return states, nil
}

func readNotifyReadStats(tx *gorm.DB) (map[session.SessionID]notifyReadStats, error) {
	rows := make([]notifyReadStatsRow, 0)
	if err := tx.Raw(readNotifyReadStatsQuery).Scan(&rows).Error; err != nil {
		return nil, err
	}
	stats := make(map[session.SessionID]notifyReadStats, len(rows))
	for _, row := range rows {
		oldestUnread, err := parseStoredTime(row.OldestUnreadAt)
		if err != nil {
			return nil, err
		}
		oldestUnoffered, err := parseStoredTime(row.OldestUnofferedAt)
		if err != nil {
			return nil, err
		}
		stats[row.SessionID] = notifyReadStats{
			Unread:            row.Unread,
			OldestUnreadAt:    oldestUnread,
			OldestUnofferedAt: oldestUnoffered,
		}
	}
	return stats, nil
}

func parseStoredTime(value *string) (*time.Time, error) {
	if value == nil {
		return nil, nil
	}
	parsed, err := time.Parse(storedTimeLayout, *value)
	if err != nil {
		return nil, err
	}
	at := parsed.UTC()
	return &at, nil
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

// wakeOf computes the current wake state of s from its effective subscription,
// saved address and the in-memory peers and wake confirmation state.
func (m *module) wakeOf(s session.Session, _ *time.Time) Wake {
	return m.wakeStatus(s.ID, s.PeersAddress)
}
