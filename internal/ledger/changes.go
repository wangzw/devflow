package ledger

import (
	"encoding/json"

	"gorm.io/gorm"
)

func (s *service) Changes(tx *gorm.DB, after int64, limit int) ([]Change, error) {
	query := tx.Where("seq > ?", after).Order("seq ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var rows []changeRow
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Change, len(rows))
	for i, row := range rows {
		change := Change{
			Seq:     row.Seq,
			Project: row.ProjectID,
			Kind:    row.Kind,
			At:      row.At.UTC(),
		}
		if row.ItemID != nil {
			change.Item = *row.ItemID
		}
		if row.Ref != nil {
			change.Ref = *row.Ref
		}
		if row.By != nil {
			change.By = *row.By
		}
		if row.Data != "" {
			change.Data = json.RawMessage([]byte(row.Data))
		}
		out[i] = change
	}
	return out, nil
}

func (s *service) LastSeq(tx *gorm.DB) (int64, error) {
	var rows []changeRow
	if err := tx.Select("seq").Order("seq DESC").Limit(1).Find(&rows).Error; err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].Seq, nil
}

func (s *service) Subscribe() <-chan struct{} {
	s.subscribeMu.Lock()
	defer s.subscribeMu.Unlock()
	if s.subscribers == nil {
		s.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	s.nextSubscriber++
	s.subscribers[s.nextSubscriber] = ch
	return ch
}

func (s *service) wakeSubscribers() {
	s.subscribeMu.Lock()
	channels := make([]chan struct{}, 0, len(s.subscribers))
	for _, ch := range s.subscribers {
		channels = append(channels, ch)
	}
	s.subscribeMu.Unlock()
	for _, ch := range channels {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
