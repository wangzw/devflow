package train

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// recheckCapacityTx recomputes whether target is at capacity, writes
// train_targets.at_capacity, and appends at most one target_capacity_available
// draft when a valid target leaves capacity. It runs inside the write
// transaction that changed the open segment count.
func (s *Service) recheckCapacityTx(tx *gorm.DB, repo, target string, b *eventBatch, at time.Time) error {
	if s == nil || s.store == nil {
		return errors.New("train: database is not configured")
	}
	row, found, err := s.store.targetByKey(tx, repo, target)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if row.InvalidAt != nil {
		if !row.AtCapacity {
			return nil
		}
		return s.store.updateTargetColumns(tx, repo, target, map[string]any{"at_capacity": false})
	}
	open, err := s.store.openSegments(tx, repo, target)
	if err != nil {
		return err
	}
	capacity := s.cfg.TrainCapacity
	atCapacity := len(open) >= capacity
	if err := s.store.updateTargetColumns(tx, repo, target, map[string]any{"at_capacity": atCapacity}); err != nil {
		return err
	}
	if row.AtCapacity && !atCapacity && b != nil {
		b.Add(EventDraft{
			Type: eventTypeTargetCapacityAvailable,
			At:   at,
			Payload: TargetCapacityAvailablePayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				Open:          len(open),
				Capacity:      capacity,
			},
		})
	}
	return nil
}

// recheckStartupCapacity synchronously rechecks capacity for an existing
// target through its actor commit without resolving a calling session.
func (a *targetActor) recheckStartupCapacity(ctx context.Context) error {
	if a == nil || a.s == nil {
		return errActorStopped
	}
	_, err := a.commit(ctx, func(_ *gorm.DB, b *eventBatch) error {
		if b != nil {
			b.recheckCapacity = true
		}
		return nil
	})
	return err
}
