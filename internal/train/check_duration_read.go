package train

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

// CheckDuration is the first check attempt's duration of one merge segment.
type CheckDuration struct {
	Segment int64     // train_segments.id
	Started time.Time // earliest started among the first attempt's runs, UTC
	Ended   time.Time // latest ended among the first attempt's runs, UTC
}

// CheckDurationReader reads the first-attempt check durations of a project's
// merge segments inside the caller's transaction. It performs no writes,
// GitHub access or target-actor mutation.
type CheckDurationReader interface {
	CheckDurations(tx *gorm.DB, project external.ProjectID, since time.Time) ([]CheckDuration, error)
}

var _ CheckDurationReader = (*Manager)(nil)

// CheckDurations returns one entry per merge segment of the project whose
// first check attempt (run_attempt = 1) has finished, ordered by Ended and
// Segment. A segment is skipped when any first-attempt run lacks a start or end
// time or concluded cancelled, and when its latest end is before since. There is
// no upper bound on Ended.
func (m *Manager) CheckDurations(tx *gorm.DB, project external.ProjectID, since time.Time) ([]CheckDuration, error) {
	if m == nil {
		return nil, errors.New("train: manager is nil")
	}
	if tx == nil {
		return nil, errors.New("train: check duration read requires a transaction")
	}
	if project == 0 {
		return []CheckDuration{}, nil
	}
	var rows []struct {
		SegmentID  int64      `gorm:"column:segment_id"`
		Started    *time.Time `gorm:"column:started"`
		Ended      *time.Time `gorm:"column:ended"`
		Conclusion string     `gorm:"column:conclusion"`
	}
	if err := tx.Table("train_runs AS r").
		Select("r.segment_id AS segment_id, r.started AS started, r.ended AS ended, r.conclusion AS conclusion").
		Joins("JOIN train_segments AS s ON s.id = r.segment_id").
		Where("s.repo = ? AND r.run_attempt <= 1", fmt.Sprintf("project:%d", project)).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	type span struct {
		started, ended time.Time
		complete       bool
	}
	spans := make(map[int64]*span)
	for _, row := range rows {
		s, ok := spans[row.SegmentID]
		if !ok {
			s = &span{complete: true}
			spans[row.SegmentID] = s
		}
		if row.Started == nil || row.Ended == nil || row.Conclusion == "cancelled" {
			s.complete = false
			continue
		}
		started, ended := row.Started.UTC(), row.Ended.UTC()
		if s.started.IsZero() || started.Before(s.started) {
			s.started = started
		}
		if ended.After(s.ended) {
			s.ended = ended
		}
	}
	out := make([]CheckDuration, 0, len(spans))
	for id, s := range spans {
		if !s.complete || s.ended.Before(since) {
			continue
		}
		out = append(out, CheckDuration{Segment: id, Started: s.started, Ended: s.ended})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ended.Equal(out[j].Ended) {
			return out[i].Segment < out[j].Segment
		}
		return out[i].Ended.Before(out[j].Ended)
	})
	return out, nil
}
