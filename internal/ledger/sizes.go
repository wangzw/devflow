package ledger

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"
)

func (w *writer) initEventSize(eventID EventID) error {
	return w.tx.Create(&sizeRow{EventID: eventID, State: SizePending}).Error
}

func (s *service) sizeOf(tx *gorm.DB, id EventID) (Size, error) {
	var rows []sizeRow
	if err := tx.Where("event_id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return Size{}, fmt.Errorf("ledger: loading change size for event %d: %w", id, err)
	}
	if len(rows) == 0 {
		return Size{}, nil
	}
	var events []eventRow
	if err := tx.Select("id, event").Where("id = ?", id).Limit(1).Find(&events).Error; err != nil {
		return Size{}, fmt.Errorf("ledger: loading event %d for change size: %w", id, err)
	}
	if len(events) == 0 || (events[0].Event != EventSubmitted && events[0].Event != EventLanded) {
		return Size{}, nil
	}
	return rows[0].size(), nil
}

func (s *service) SizeOf(tx *gorm.DB, id EventID) Size {
	size, err := s.sizeOf(tx, id)
	if err != nil {
		logger := s.logger
		if logger == nil {
			logger = log.Default()
		}
		logger.Error("ledger: loading change size failed", "event", id, "error", err)
		return Size{}
	}
	return size
}

func (s *service) resetSizeForBaseChange(tx *gorm.DB, id EventID) error {
	return tx.Model(&sizeRow{}).Where("event_id = ?", id).Updates(map[string]any{
		"state":             string(SizePending),
		"base":              "",
		"base_derived":      nil,
		"commits":           nil,
		"code_files":        nil,
		"code_added":        nil,
		"code_deleted":      nil,
		"test_files":        nil,
		"test_added":        nil,
		"test_deleted":      nil,
		"docs_files":        nil,
		"docs_added":        nil,
		"docs_deleted":      nil,
		"generated_files":   nil,
		"generated_added":   nil,
		"generated_deleted": nil,
		"rules":             nil,
		"foreign_item":      nil,
	}).Error
}
