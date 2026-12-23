package external

import (
	"database/sql"
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

type changeRow struct {
	Seq       int64          `gorm:"column:seq"`
	ProjectID ProjectID      `gorm:"column:project_id"`
	Kind      string         `gorm:"column:kind"`
	At        sql.NullString `gorm:"column:at"`
	Data      string         `gorm:"column:data"`
}

func (changeRow) TableName() string { return "external_changes" }

// Changes returns changes with Seq greater than after in ascending Seq order,
// up to limit. It returns invalid-argument when limit is not positive.
func (m *module) Changes(tx *gorm.DB, after int64, limit int) ([]Change, error) {
	if limit <= 0 {
		return nil, apperr.New(apperr.InvalidArgument, "limit must be greater than zero")
	}
	var rows []changeRow
	if err := tx.Where("seq > ?", after).Order("seq ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Change, len(rows))
	for i, row := range rows {
		at, err := parseTimeText(validText(row.At))
		if err != nil {
			return nil, apperr.Wrap(apperr.Internal, err, "external change %d has an invalid time format", row.Seq)
		}
		out[i] = Change{
			Seq:       row.Seq,
			ProjectID: row.ProjectID,
			Kind:      row.Kind,
			At:        at,
			Data:      json.RawMessage(row.Data),
		}
	}
	return out, nil
}

// Subscribe returns a new channel of capacity 1 on every call. Each commit of
// changes wakes all subscribers; a subscriber that is not receiving does not
// block the writer.
func (m *module) Subscribe() <-chan struct{} {
	m.subscribeMu.Lock()
	defer m.subscribeMu.Unlock()
	if m.subscribers == nil {
		m.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	m.nextSubscriber++
	m.subscribers[m.nextSubscriber] = ch
	return ch
}

func (m *module) wake() {
	m.subscribeMu.Lock()
	channels := make([]chan struct{}, 0, len(m.subscribers))
	for _, ch := range m.subscribers {
		channels = append(channels, ch)
	}
	m.subscribeMu.Unlock()
	for _, ch := range channels {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Emit appends an external change and marks the transaction to wake
// subscribers after commit. Data must be the change data struct matching kind,
// passed by value or pointer; a mismatch returns an internal error. Times are
// stored in UTC.
func (w *snapshotWriter) Emit(kind string, at time.Time, data any) error {
	_, err := w.emit(kind, at, data)
	return err
}

func (w *snapshotWriter) emit(kind string, at time.Time, data any) (int64, error) {
	encoded, err := encodeChangeData(kind, data)
	if err != nil {
		return 0, err
	}
	var seq int64
	if err := w.tx.Raw(
		`INSERT INTO external_changes (project_id, kind, at, data) VALUES (?, ?, ?, ?) RETURNING seq`,
		w.project, kind, nullableText(timeText(at)), encoded,
	).Scan(&seq).Error; err != nil {
		return 0, err
	}
	w.emitted = true
	return seq, nil
}

func encodeChangeData(kind string, data any) (string, error) {
	var value any
	switch kind {
	case ChangeIssueComment:
		switch v := data.(type) {
		case IssueCommentData:
			value = v
		case *IssueCommentData:
			if v == nil {
				return "", dataMismatch(kind, data)
			}
			value = *v
		default:
			return "", dataMismatch(kind, data)
		}
	case ChangeTargetMoved:
		switch v := data.(type) {
		case TargetMovedData:
			value = v
		case *TargetMovedData:
			if v == nil {
				return "", dataMismatch(kind, data)
			}
			value = *v
		default:
			return "", dataMismatch(kind, data)
		}
	case ChangeTargetCIFinished:
		switch v := data.(type) {
		case TargetCIFinishedData:
			value = utcCIFinished(v)
		case *TargetCIFinishedData:
			if v == nil {
				return "", dataMismatch(kind, data)
			}
			value = utcCIFinished(*v)
		default:
			return "", dataMismatch(kind, data)
		}
	case ChangeTargetCIFailed:
		switch v := data.(type) {
		case TargetCIFailedData:
			value = v
		case *TargetCIFailedData:
			if v == nil {
				return "", dataMismatch(kind, data)
			}
			value = *v
		default:
			return "", dataMismatch(kind, data)
		}
	case ChangeTargetCIRecovered:
		switch v := data.(type) {
		case TargetCIRecoveredData:
			value = v
		case *TargetCIRecoveredData:
			if v == nil {
				return "", dataMismatch(kind, data)
			}
			value = *v
		default:
			return "", dataMismatch(kind, data)
		}
	default:
		return "", apperr.New(apperr.Internal, "unknown external change kind %q", kind)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", apperr.Wrap(apperr.Internal, err, "failed to encode external change data")
	}
	return string(encoded), nil
}

func utcCIFinished(data TargetCIFinishedData) TargetCIFinishedData {
	data.StartedAt = data.StartedAt.UTC()
	data.FinishedAt = data.FinishedAt.UTC()
	return data
}

func dataMismatch(kind string, data any) error {
	return apperr.New(apperr.Internal, "external change kind %q does not match data type %T", kind, data)
}
