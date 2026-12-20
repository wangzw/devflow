package ledger

import (
	"encoding/json"
	"fmt"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"
)

type eventChangeRow struct {
	EventID      EventID     `gorm:"column:event_id;primaryKey"`
	State        ChangeState `gorm:"column:state"`
	Base         string      `gorm:"column:base"`
	Tip          string      `gorm:"column:tip"`
	Version      int         `gorm:"column:version"`
	Rules        string      `gorm:"column:rules"`
	ObjectFormat string      `gorm:"column:object_format"`
	Digest       string      `gorm:"column:digest"`
	Files        int         `gorm:"column:files"`
	UpdatedAt    string      `gorm:"column:updated_at"`
}

func (eventChangeRow) TableName() string { return "event_changes" }

func (r eventChangeRow) change() Change {
	change := Change{State: r.State}
	if r.State != ChangeReady {
		return change
	}
	change.Base = r.Base
	change.Tip = r.Tip
	change.Version = r.Version
	change.Rules = r.Rules
	change.ObjectFormat = r.ObjectFormat
	change.Digest = r.Digest
	change.Files = r.Files
	return change
}

func changeEventKind(kind Event) bool {
	return kind == EventSubmitted || kind == EventApproved || kind == EventBoarded
}

func (s *service) changeOf(tx *gorm.DB, id EventID) (Change, error) {
	var rows []eventChangeRow
	if err := tx.Where("event_id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return Change{}, fmt.Errorf("ledger: loading change identity for event %d: %w", id, err)
	}
	if len(rows) == 0 || rows[0].State == "" {
		return Change{}, nil
	}
	var events []eventRow
	if err := tx.Select("id, event, deleted_at").Where("id = ?", id).Limit(1).Find(&events).Error; err != nil {
		return Change{}, fmt.Errorf("ledger: loading event %d for change identity: %w", id, err)
	}
	if len(events) == 0 || events[0].DeletedAt != nil || !changeEventKind(events[0].Event) {
		return Change{}, nil
	}
	return rows[0].change(), nil
}

// ChangeOf returns the recorded change identity of a submitted, approved or
// boarded event. A missing row, another event kind, or a query failure gives
// the zero Change; a query failure is logged.
func (s *service) ChangeOf(tx *gorm.DB, id EventID) Change {
	change, err := s.changeOf(tx, id)
	if err != nil {
		s.logChangeOfFailure(id, err)
		return Change{}
	}
	return change
}

// changeQueryChunkSize bounds each ChangeOfMany query because SQLite's
// bound-variable preparation cost grows faster than linearly.
const changeQueryChunkSize = 250

// ChangeOfMany returns the recorded change identities of the given submitted,
// approved or boarded events. Events without a row, of another kind, or with an
// empty State have no entry; a query failure is logged and returned as an error
// without a partial result.
func (s *service) ChangeOfMany(tx *gorm.DB, events []EventID) (map[EventID]Change, error) {
	out := make(map[EventID]Change)
	if len(events) == 0 {
		return out, nil
	}
	unique := make([]EventID, 0, len(events))
	seen := make(map[EventID]bool, len(events))
	for _, id := range events {
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	for start := 0; start < len(unique); start += changeQueryChunkSize {
		end := min(start+changeQueryChunkSize, len(unique))
		values := make([]int64, end-start)
		for i, id := range unique[start:end] {
			values[i] = int64(id)
		}
		var rows []eventChangeRow
		if err := tx.Where("event_id IN ?", values).Find(&rows).Error; err != nil {
			s.logChangeOfManyFailure(len(values), err)
			return nil, fmt.Errorf("ledger: loading change identities: %w", err)
		}
		if len(rows) == 0 {
			continue
		}
		eventIDs := make([]int64, 0, len(rows))
		for _, row := range rows {
			eventIDs = append(eventIDs, int64(row.EventID))
		}
		var eventRows []eventRow
		if err := tx.Select("id, event, deleted_at").Where("id IN ?", eventIDs).Find(&eventRows).Error; err != nil {
			s.logChangeOfManyFailure(len(eventIDs), err)
			return nil, fmt.Errorf("ledger: loading change identity events: %w", err)
		}
		kinds := make(map[EventID]Event, len(eventRows))
		for _, row := range eventRows {
			if row.DeletedAt != nil {
				continue
			}
			kinds[row.ID] = row.Event
		}
		for _, row := range rows {
			kind, ok := kinds[row.EventID]
			if !ok || !changeEventKind(kind) {
				continue
			}
			change := row.change()
			if change.State == "" {
				continue
			}
			out[row.EventID] = change
		}
	}
	return out, nil
}

func (s *service) logChangeOfFailure(id EventID, err error) {
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change identity failed", "event", id, "error", err)
}

func (s *service) logChangeOfManyFailure(events int, err error) {
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change identities failed", "events", events, "error", err)
}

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
