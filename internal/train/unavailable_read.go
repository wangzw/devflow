package train

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

// TargetUnavailableCondition identifies one recorded target unavailable state.
type TargetUnavailableCondition string

const (
	TargetUnavailableBroken TargetUnavailableCondition = "broken"
	TargetUnavailablePaused TargetUnavailableCondition = "paused"
	TargetUnavailableFull   TargetUnavailableCondition = "full"
)

// TargetUnavailableInterval is one recorded unavailable condition for a
// project target. A zero End means the condition is still active.
type TargetUnavailableInterval struct {
	Condition TargetUnavailableCondition
	Start     time.Time
	End       time.Time
}

// TargetUnavailableReader reads a project target's recorded unavailable
// intervals inside the caller's transaction. It performs no writes, GitHub
// access or target-actor mutation.
type TargetUnavailableReader interface {
	TargetUnavailable(tx *gorm.DB, project external.ProjectID, target string) ([]TargetUnavailableInterval, error)
}

var _ TargetUnavailableReader = (*Manager)(nil)

// TargetUnavailable returns every recorded unavailable interval for the
// project's target in the caller's transaction, ordered by started_at and id.
func (m *Manager) TargetUnavailable(tx *gorm.DB, project external.ProjectID, target string) ([]TargetUnavailableInterval, error) {
	if m == nil {
		return nil, errors.New("train: manager is nil")
	}
	if tx == nil {
		return nil, errors.New("train: target unavailable read requires a transaction")
	}
	if project == 0 || target == "" {
		return []TargetUnavailableInterval{}, nil
	}
	repo := fmt.Sprintf("project:%d", project)
	var registered targetRow
	err := tx.Table("train_targets").
		Where("repo = ? AND target = ?", repo, target).
		Take(&registered).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []TargetUnavailableInterval{}, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []targetUnavailableRow
	if err := tx.Table("train_target_unavailable").
		Where("repo = ? AND target = ?", repo, target).
		Order("started_at ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].StartedAt.Equal(rows[j].StartedAt) {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].StartedAt.Before(rows[j].StartedAt)
	})
	intervals := make([]TargetUnavailableInterval, 0, len(rows))
	for _, row := range rows {
		interval := TargetUnavailableInterval{
			Condition: TargetUnavailableCondition(row.Condition),
			Start:     row.StartedAt.UTC(),
		}
		if row.EndedAt != nil {
			interval.End = row.EndedAt.UTC()
		}
		intervals = append(intervals, interval)
	}
	return intervals, nil
}
