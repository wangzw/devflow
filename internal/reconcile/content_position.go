package reconcile

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

const positionNameContent = "content"

func readContentBaseline(tx *gorm.DB) (ledger.EventID, bool, error) {
	return readPositionBaseline(tx, positionNameContent)
}

func readPositionBaseline(tx *gorm.DB, name string) (ledger.EventID, bool, error) {
	var rows []positionRow
	if err := tx.Where("name = ? AND project_id = ?", name, 0).Limit(1).Find(&rows).Error; err != nil {
		return 0, false, err
	}
	if len(rows) == 0 {
		return 0, false, nil
	}
	return ledger.EventID(rows[0].Seq), true, nil
}

func writeContentBaseline(tx *gorm.DB, baseline ledger.EventID) error {
	return writePositionBaseline(tx, positionNameContent, baseline)
}

func writePositionBaseline(tx *gorm.DB, name string, baseline ledger.EventID) error {
	row := positionRow{Name: name, ProjectID: 0, Seq: int64(baseline)}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}, {Name: "project_id"}},
		DoNothing: true,
	}).Create(&row).Error
}

func (s *service) contentBaseline(tx *gorm.DB, project external.ProjectID, events []ledger.EventRecord, r *rules.Rules) (ledger.EventID, error) {
	return s.baselineFor(tx, project, events, positionNameContent, r != nil && r.Content != nil)
}

func (s *service) baselineFor(tx *gorm.DB, project external.ProjectID, events []ledger.EventRecord, name string, enabled bool) (ledger.EventID, error) {
	if !enabled {
		return 0, nil
	}
	baseline, ok, err := readPositionBaseline(tx, name)
	if err != nil {
		return 0, err
	}
	if ok {
		return baseline, nil
	}
	return s.maxRegisteredEventID(tx, project, events)
}

func (s *service) maxRegisteredEventID(tx *gorm.DB, project external.ProjectID, current []ledger.EventRecord) (ledger.EventID, error) {
	projects, err := s.external.List(tx)
	if err != nil {
		return 0, err
	}
	var max ledger.EventID
	add := func(events []ledger.EventRecord) {
		for _, event := range events {
			if event.ID > max {
				max = event.ID
			}
		}
	}
	listed := false
	for _, candidate := range projects {
		if candidate.ID == project {
			listed = true
			add(current)
			continue
		}
		events, listErr := s.ledger.EventsSince(tx, candidate.ID, nil, time.Time{})
		if listErr != nil {
			return 0, listErr
		}
		add(events)
	}
	if !listed {
		add(current)
	}
	return max, nil
}
