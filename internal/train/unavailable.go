package train

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

type targetUnavailableCondition string

const (
	targetUnavailableBroken targetUnavailableCondition = "broken"
	targetUnavailablePaused targetUnavailableCondition = "paused"
	targetUnavailableFull   targetUnavailableCondition = "full"
)

var targetUnavailableConditionList = []targetUnavailableCondition{
	targetUnavailableBroken,
	targetUnavailablePaused,
	targetUnavailableFull,
}

type targetUnavailableRow struct {
	ID        int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo      string     `gorm:"column:repo"`
	Target    string     `gorm:"column:target"`
	Condition string     `gorm:"column:condition"`
	StartedAt time.Time  `gorm:"column:started_at"`
	EndedAt   *time.Time `gorm:"column:ended_at"`
}

func (targetUnavailableRow) TableName() string { return "train_target_unavailable" }

func targetConditionActive(row *targetRow, condition targetUnavailableCondition) bool {
	if row == nil || row.InvalidAt != nil {
		return false
	}
	switch condition {
	case targetUnavailableBroken:
		return row.BrokenAt != nil || row.BrokenHead != ""
	case targetUnavailablePaused:
		return row.Paused
	case targetUnavailableFull:
		return row.AtCapacity
	default:
		return false
	}
}

func readTargetUnavailableBaseTx(st *store, tx *gorm.DB, repo, target string) (*targetRow, error) {
	row, found, err := st.targetByKey(tx, repo, target)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &row, nil
}

func targetUnavailableTransitionTime(before, after *targetRow, batch *eventBatch, capacityAt time.Time, now time.Time) time.Time {
	if after != nil && after.InvalidAt != nil {
		return after.InvalidAt.UTC()
	}
	if batch != nil {
		for i := len(batch.drafts) - 1; i >= 0; i-- {
			if !batch.drafts[i].At.IsZero() {
				return batch.drafts[i].At.UTC()
			}
		}
	}
	if !capacityAt.IsZero() {
		return capacityAt.UTC()
	}
	return now.UTC()
}

func targetUnavailableStartedAt(condition targetUnavailableCondition, beforeValid bool, after *targetRow, at time.Time) time.Time {
	if after != nil && beforeValid {
		switch condition {
		case targetUnavailableBroken:
			if after.BrokenAt != nil && !after.BrokenAt.IsZero() {
				return after.BrokenAt.UTC()
			}
		case targetUnavailablePaused:
			if after.PausedSince != nil && !after.PausedSince.IsZero() {
				return after.PausedSince.UTC()
			}
		}
	}
	return at.UTC()
}

// recordTargetUnavailableTx records condition intervals for the target state
// transition from before to after in the caller's write transaction.
func (s *store) recordTargetUnavailableTx(tx *gorm.DB, repo, target string, before, after *targetRow, batch *eventBatch, capacityAt, now time.Time) error {
	if s == nil || tx == nil {
		return errors.New("train: database is not configured")
	}
	if err := requireRepo(repo); err != nil {
		return err
	}
	at := targetUnavailableTransitionTime(before, after, batch, capacityAt, now)
	beforeValid := before != nil && before.InvalidAt == nil
	for _, condition := range targetUnavailableConditionList {
		was := targetConditionActive(before, condition)
		is := targetConditionActive(after, condition)
		switch {
		case is && !was:
			startedAt := targetUnavailableStartedAt(condition, beforeValid, after, at)
			if err := s.openTargetUnavailableTx(tx, repo, target, condition, startedAt); err != nil {
				return err
			}
		case !is && was:
			if err := s.closeTargetUnavailableTx(tx, repo, target, condition, at); err != nil {
				return err
			}
		}
	}
	if after == nil || after.InvalidAt != nil {
		return s.closeAllTargetUnavailableTx(tx, repo, target, at)
	}
	return nil
}

func (s *store) openTargetUnavailableTx(tx *gorm.DB, repo, target string, condition targetUnavailableCondition, startedAt time.Time) error {
	var existing targetUnavailableRow
	err := s.handle(tx).Table("train_target_unavailable").
		Where("repo = ? AND target = ? AND condition = ? AND ended_at IS NULL", repo, target, string(condition)).
		Take(&existing).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	row := targetUnavailableRow{
		Repo:      repo,
		Target:    target,
		Condition: string(condition),
		StartedAt: utcTime(startedAt),
	}
	return s.handle(tx).Table("train_target_unavailable").Create(&row).Error
}

func (s *store) closeTargetUnavailableTx(tx *gorm.DB, repo, target string, condition targetUnavailableCondition, endedAt time.Time) error {
	var row targetUnavailableRow
	err := s.handle(tx).Table("train_target_unavailable").
		Where("repo = ? AND target = ? AND condition = ? AND ended_at IS NULL", repo, target, string(condition)).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.setTargetUnavailableEndedAtTx(tx, row, endedAt)
}

func (s *store) closeAllTargetUnavailableTx(tx *gorm.DB, repo, target string, endedAt time.Time) error {
	var rows []targetUnavailableRow
	if err := s.handle(tx).Table("train_target_unavailable").
		Where("repo = ? AND target = ? AND ended_at IS NULL", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if err := s.setTargetUnavailableEndedAtTx(tx, row, endedAt); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) setTargetUnavailableEndedAtTx(tx *gorm.DB, row targetUnavailableRow, endedAt time.Time) error {
	end := endedAt.UTC()
	if row.StartedAt.After(end) {
		end = row.StartedAt.UTC()
	}
	return s.handle(tx).Table("train_target_unavailable").
		Where("id = ?", row.ID).
		Update("ended_at", end).Error
}
