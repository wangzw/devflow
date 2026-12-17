package ledger

import (
	"context"
	"encoding/json"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

const (
	externalChangesPosition = "external-changes"
	targetCIMetricName      = "target-ci"
	readChangesPageSize     = 100
)

type changePositionRow struct {
	Name string `gorm:"column:name;primaryKey"`
	Seq  int64  `gorm:"column:seq"`
}

func (changePositionRow) TableName() string { return "ledger_positions" }

// readChanges applies external changes after the stored position in one write
// transaction and returns the sequence at the end of those changes. On error it
// returns the highest sequence it read, or zero when the stored position cannot
// be read.
func (l *landing) readChanges(ctx context.Context) (seen int64, err error) {
	position, err := l.readChangesPosition(ctx)
	if err != nil {
		return 0, err
	}
	seen = position
	after := position
	var changes []external.Change
	for {
		batch, fetchErr := l.s.external.Changes(l.s.db, after, readChangesPageSize)
		if fetchErr != nil {
			return seen, fmt.Errorf("ledger: reading external changes after %d: %w", after, fetchErr)
		}
		if len(batch) == 0 {
			break
		}
		for _, change := range batch {
			if change.Seq > seen {
				seen = change.Seq
			}
		}
		changes = append(changes, batch...)
		after = seen
		if len(batch) < readChangesPageSize {
			break
		}
	}
	if len(changes) == 0 {
		return seen, nil
	}

	type targetCI struct {
		project external.ProjectID
		value   float64
	}
	var metrics []targetCI
	for _, change := range changes {
		if change.Kind != external.ChangeTargetCIFinished {
			continue
		}
		var data external.TargetCIFinishedData
		if decodeErr := json.Unmarshal(change.Data, &data); decodeErr != nil {
			return seen, fmt.Errorf("ledger: decoding target-ci-finished change %d: %w", change.Seq, decodeErr)
		}
		if data.Attempt != 1 {
			continue
		}
		value := data.FinishedAt.Sub(data.StartedAt).Seconds()
		if data.FinishedAt.Before(data.StartedAt) {
			value = 0
		}
		metrics = append(metrics, targetCI{project: change.ProjectID, value: value})
	}

	err = dbtx.Write(ctx, l.s.db, func(tx *gorm.DB) error {
		if len(metrics) > 0 {
			at := l.s.clock.Now()
			rows := make([]metricRow, len(metrics))
			for i, metric := range metrics {
				rows[i] = metricRow{
					ProjectID: metric.project,
					Name:      targetCIMetricName,
					Value:     metric.value,
					At:        at,
				}
			}
			if createErr := tx.Create(&rows).Error; createErr != nil {
				return createErr
			}
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "name"}},
			DoUpdates: clause.AssignmentColumns([]string{"seq"}),
		}).Create(&changePositionRow{Name: externalChangesPosition, Seq: seen}).Error
	})
	if err != nil {
		return seen, err
	}
	return seen, nil
}

func (l *landing) readChangesPosition(ctx context.Context) (int64, error) {
	var seq int64
	err := dbtx.Read(ctx, l.s.db, func(tx *gorm.DB) error {
		var rows []changePositionRow
		if err := tx.Where("name = ?", externalChangesPosition).Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			seq = rows[0].Seq
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return seq, nil
}
