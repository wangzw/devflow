package notify

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

const (
	maxPageNotifications = 100
	maxPageTextBytes     = 32 * 1024
)

type page struct {
	Notifications []notifyNotification
	Last          int64
	More          bool
	LastCreatedAt time.Time
}

type notifyNotification struct {
	Number          int64                `json:"number"`
	At              time.Time            `json:"at"`
	Project         *string              `json:"project" nullable:"true"`
	Event           string               `json:"event"`
	Item            *notifyItem          `json:"item" nullable:"true"`
	Text            string               `json:"text"`
	Recipients      []string             `json:"recipients"`
	Anomalies       []int64              `json:"anomalies,omitempty"`
	ClosedAnomalies []int64              `json:"closed_anomalies,omitempty"`
	Train           *notifyTrainMetadata `json:"train,omitempty"`
	Delayed         bool                 `json:"delayed,omitempty"`
	HandedOver      *notifyHandedOver    `json:"handed_over,omitempty" description:"Present only on a notification republished by a hand-over: the original recipient and notification number"`
}

type notifyHandedOver struct {
	From   string `json:"from" required:"true" description:"Name of the session the original notification was sent to"`
	Number int64  `json:"number" required:"true" description:"Number of the original notification"`

	fromID session.SessionID
}

type notifyTrainMetadata struct {
	Target    string `json:"target" required:"true" description:"Train target"`
	EventID   int64  `json:"event_id" required:"true" description:"Train event id"`
	SegmentID int64  `json:"segment_id,omitempty" description:"Merge segment id; omitted for target-level notifications"`
}

type notifyItem struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue" nullable:"true"`
	Status string  `json:"status"`
}

type pageRow struct {
	Number    int64     `gorm:"column:number"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	At        time.Time `gorm:"column:at"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func maxNumber(tx *gorm.DB) (int64, error) {
	var number int64
	if err := tx.Raw(`SELECT COALESCE(MAX(number), 0) FROM notifications`).Scan(&number).Error; err != nil {
		return 0, err
	}
	return number, nil
}

func hasNotificationAfter(tx *gorm.DB, id session.SessionID, after int64) (bool, error) {
	var exists int64
	if err := tx.Raw(
		`SELECT EXISTS (
			SELECT 1
			FROM notifications n
			JOIN notification_recipients r ON r.number = n.number
			WHERE r.session_id = ? AND r.number > ?
		)`,
		int64(id), after,
	).Scan(&exists).Error; err != nil {
		return false, err
	}
	return exists != 0, nil
}

func hasNotificationBetween(tx *gorm.DB, id session.SessionID, after, before int64) (bool, error) {
	var exists int64
	if err := tx.Raw(
		`SELECT EXISTS (
			SELECT 1
			FROM notifications n
			JOIN notification_recipients r ON r.number = n.number
			WHERE r.session_id = ? AND r.number > ? AND r.number < ?
		)`,
		int64(id), after, before,
	).Scan(&exists).Error; err != nil {
		return false, err
	}
	return exists != 0, nil
}

func (m *module) readPage(tx *gorm.DB, id session.SessionID, after int64) (page, error) {
	chosen, err := m.readPageRows(tx, id, after, nil)
	if err != nil {
		return page{}, err
	}
	result := page{}
	notifications, err := m.renderRows(tx, chosen)
	if err != nil {
		return page{}, err
	}
	result.Notifications = notifications
	if len(chosen) == 0 {
		more, moreErr := hasNotificationAfter(tx, id, after)
		if moreErr != nil {
			return page{}, moreErr
		}
		result.More = more
		return result, nil
	}
	result.Last = notifications[len(notifications)-1].Number
	result.LastCreatedAt = chosen[len(chosen)-1].CreatedAt
	more, err := hasNotificationAfter(tx, id, result.Last)
	if err != nil {
		return page{}, err
	}
	result.More = more
	return result, nil
}

func (m *module) readPageWindow(tx *gorm.DB, id session.SessionID, after int64, before *int64) (page, error) {
	chosen, err := m.readPageRows(tx, id, after, before)
	if err != nil {
		return page{}, err
	}
	result := page{Notifications: make([]notifyNotification, 0, min(len(chosen), maxPageNotifications))}
	if len(chosen) == 0 {
		more, moreErr := hasNotificationAfter(tx, id, after)
		if moreErr != nil {
			return page{}, moreErr
		}
		result.More = more
		return result, nil
	}
	for _, row := range chosen {
		notification, rowErr := notificationFromRow(row)
		if rowErr != nil {
			return page{}, rowErr
		}
		result.Notifications = append(result.Notifications, notification)
	}
	result.Last = result.Notifications[len(result.Notifications)-1].Number
	result.LastCreatedAt = chosen[len(chosen)-1].CreatedAt
	more, err := hasNotificationAfter(tx, id, result.Last)
	if err != nil {
		return page{}, err
	}
	result.More = more
	return result, nil
}

func (m *module) readPageRows(tx *gorm.DB, id session.SessionID, after int64, before *int64) ([]pageRow, error) {
	statement := `SELECT n.number, n.item_id, n.event, n.at, n.text, n.data, n.created_at
		FROM notifications n
		JOIN notification_recipients r ON r.number = n.number
		WHERE r.session_id = ? AND r.number > ?`
	args := []any{int64(id), after}
	if before != nil {
		statement += ` AND r.number < ?`
		args = append(args, *before)
	}
	statement += ` ORDER BY r.number ASC LIMIT ?`
	args = append(args, maxPageNotifications+1)

	var rows []pageRow
	if err := tx.Raw(statement, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	chosen := make([]pageRow, 0, min(len(rows), maxPageNotifications))
	totalTextBytes := 0
	for _, row := range rows {
		if len(chosen) >= maxPageNotifications {
			break
		}
		if len(chosen) > 0 && totalTextBytes+len(row.Text) > maxPageTextBytes {
			break
		}
		chosen = append(chosen, row)
		totalTextBytes += len(row.Text)
	}
	return chosen, nil
}

// renderRows converts rows to notifications with recipient session names and
// closed anomalies filled in. It writes nothing and is shared by readPage and
// subscription event matching.
func (m *module) renderRows(tx *gorm.DB, rows []pageRow) ([]notifyNotification, error) {
	notifications := make([]notifyNotification, 0, len(rows))
	for _, row := range rows {
		notification, err := notificationFromRow(row)
		if err != nil {
			return nil, err
		}
		notifications = append(notifications, notification)
	}
	if err := m.projectNotifications(tx, notifications); err != nil {
		return nil, err
	}
	return notifications, nil
}

// projectPage fills recipient session names and closed anomalies for the
// notifications selected into result. It writes nothing.
func (m *module) projectPage(tx *gorm.DB, result *page) error {
	return m.projectNotifications(tx, result.Notifications)
}

func (m *module) projectNotifications(tx *gorm.DB, notifications []notifyNotification) error {
	if len(notifications) == 0 {
		return nil
	}
	numbers := make([]int64, 0, len(notifications))
	for i := range notifications {
		numbers = append(numbers, notifications[i].Number)
	}
	var recipientRows []struct {
		Number    int64 `gorm:"column:number"`
		SessionID int64 `gorm:"column:session_id"`
	}
	if err := tx.Raw(
		`SELECT number, session_id FROM notification_recipients WHERE number IN ? ORDER BY number ASC, session_id ASC`,
		numbers,
	).Scan(&recipientRows).Error; err != nil {
		return err
	}
	byNumber := make(map[int64][]session.SessionID, len(notifications))
	ids := make([]session.SessionID, 0)
	seen := make(map[session.SessionID]struct{})
	addID := func(sid session.SessionID) {
		if _, ok := seen[sid]; !ok {
			seen[sid] = struct{}{}
			ids = append(ids, sid)
		}
	}
	for _, row := range recipientRows {
		sid := session.SessionID(row.SessionID)
		byNumber[row.Number] = append(byNumber[row.Number], sid)
		addID(sid)
	}
	for i := range notifications {
		if handedOver := notifications[i].HandedOver; handedOver != nil {
			addID(handedOver.fromID)
		}
	}
	slices.Sort(ids)

	names, err := m.session.Names(tx, ids)
	if err != nil {
		return err
	}
	for i := range notifications {
		notification := &notifications[i]
		sessionIDs := byNumber[notification.Number]
		notification.Recipients = make([]string, 0, len(sessionIDs))
		for _, sid := range sessionIDs {
			name, ok := names[sid]
			if !ok || name == "" {
				return fmt.Errorf("notify: session %d has no name", sid)
			}
			notification.Recipients = append(notification.Recipients, name)
		}
		if handedOver := notification.HandedOver; handedOver != nil {
			name, ok := names[handedOver.fromID]
			if !ok || name == "" {
				return fmt.Errorf("notify: session %d has no name", handedOver.fromID)
			}
			handedOver.From = name
		}
	}
	return m.projectClosedAnomalies(tx, notifications)
}

func notificationFromRow(row pageRow) (notifyNotification, error) {
	var data storedData
	if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
		return notifyNotification{}, fmt.Errorf("notify: decode data of notification %d: %w", row.Number, err)
	}
	notification := notifyNotification{
		Number: row.Number,
		At:     clock.Local(row.At),
		Event:  row.Event,
		Text:   row.Text,
	}
	if data.Project != "" {
		project := data.Project
		notification.Project = &project
	}
	if data.Item != nil {
		item := &notifyItem{
			ID:     int64(row.ItemID),
			Kind:   string(data.Item.Kind),
			Title:  data.Item.Title,
			Status: data.Item.Status,
		}
		if data.Item.Issue != "" {
			issue := data.Item.Issue
			item.Issue = &issue
		}
		notification.Item = item
	}
	if row.Event == recipients.EventAnomaly {
		notification.Anomalies = data.Anomalies
	}
	if data.Train != nil {
		notification.Train = &notifyTrainMetadata{
			Target:    data.Train.Target,
			EventID:   data.Train.EventID,
			SegmentID: data.Train.SegmentID,
		}
	}
	if data.Delayed {
		notification.Delayed = true
	}
	if data.HandedOver != nil {
		notification.HandedOver = &notifyHandedOver{
			Number: data.HandedOver.Number,
			fromID: data.HandedOver.Session,
		}
	}
	return notification, nil
}
