package notify

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

var _ session.HandoverStep = Service(nil)

type handoverRow struct {
	Number    int64              `gorm:"column:number"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    ledger.ItemID      `gorm:"column:item_id"`
	Event     string             `gorm:"column:event"`
	At        time.Time          `gorm:"column:at"`
	Text      string             `gorm:"column:text"`
	Data      string             `gorm:"column:data"`
}

func (m *module) HandOver(tx *gorm.DB, from, to, _ session.Session, _ time.Time) (session.HandoverResult, error) {
	read, _, err := readNotifyRead(tx, from.ID)
	if err != nil {
		return session.HandoverResult{}, err
	}
	if to.ID == 0 {
		var unread int
		if err := tx.Raw(
			`SELECT count(*) FROM notification_recipients r
			JOIN notifications n ON n.number = r.number
			WHERE r.session_id = ? AND r.number > ?`,
			int64(from.ID), read.Acked,
		).Scan(&unread).Error; err != nil {
			return session.HandoverResult{}, err
		}
		return session.HandoverResult{Unread: unread}, nil
	}
	var rows []handoverRow
	if err := tx.Raw(
		`SELECT n.number, n.project_id, n.item_id, n.event, n.at, n.text, n.data
		FROM notification_recipients r
		JOIN notifications n ON n.number = r.number
		WHERE r.session_id = ? AND r.number > ?
			AND NOT EXISTS (
				SELECT 1 FROM notification_recipients t
				WHERE t.session_id = ? AND t.number = r.number
			)
		ORDER BY r.number ASC`,
		int64(from.ID), read.Acked, int64(to.ID),
	).Scan(&rows).Error; err != nil {
		return session.HandoverResult{}, err
	}
	for _, row := range rows {
		if err := m.republish(tx, row, from.ID, to.ID); err != nil {
			return session.HandoverResult{}, err
		}
	}
	return session.HandoverResult{Notifications: len(rows)}, nil
}

func (m *module) republish(tx *gorm.DB, row handoverRow, from, to session.SessionID) error {
	var data storedData
	if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
		return fmt.Errorf("notify: decode data of notification %d: %w", row.Number, err)
	}
	var anomalies json.RawMessage
	if row.Event == recipients.EventAnomaly {
		raw, err := json.Marshal(struct {
			Anomalies []int64 `json:"anomalies"`
		}{Anomalies: data.Anomalies})
		if err != nil {
			return err
		}
		anomalies = raw
	}
	_, err := m.publishWithMetadata(tx, Notice{
		Project:    row.ProjectID,
		Item:       row.ItemID,
		Event:      row.Event,
		Text:       row.Text,
		Data:       anomalies,
		Recipients: []session.SessionID{to},
		At:         row.At,
	}, storedMetadata{
		Train:      data.Train,
		Delayed:    data.Delayed,
		HandedOver: &storedHandedOver{Session: from, Number: row.Number},
		Snapshot:   &storedSnapshot{Project: data.Project, Item: data.Item},
	})
	return err
}
