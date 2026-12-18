package ledger

import (
	"crypto/sha256"
	"fmt"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/external"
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

// sizeQueryChunkSize bounds each SizeOfMany query because SQLite's
// bound-variable preparation cost grows faster than linearly.
const sizeQueryChunkSize = 250

// SizeOfMany returns the recorded change sizes of submitted or landed events
// keyed by event ID. Missing rows, other event kinds, and rows with an empty
// State have no entry.
func (s *service) SizeOfMany(tx *gorm.DB, events []EventID) map[EventID]Size {
	out := make(map[EventID]Size)
	if len(events) == 0 {
		return out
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
	for start := 0; start < len(unique); start += sizeQueryChunkSize {
		end := min(start+sizeQueryChunkSize, len(unique))
		values := make([]int64, end-start)
		for i, id := range unique[start:end] {
			values[i] = int64(id)
		}
		var rows []sizeRow
		if err := tx.Where("event_id IN ?", values).Find(&rows).Error; err != nil {
			s.logSizeOfManyFailure(len(values), err)
			continue
		}
		if len(rows) == 0 {
			continue
		}
		eventIDs := make([]int64, 0, len(rows))
		for _, row := range rows {
			eventIDs = append(eventIDs, int64(row.EventID))
		}
		var eventRows []eventRow
		if err := tx.Select("id, event").Where("id IN ?", eventIDs).Find(&eventRows).Error; err != nil {
			s.logSizeOfManyFailure(len(eventIDs), err)
			continue
		}
		kinds := make(map[EventID]Event, len(eventRows))
		for _, row := range eventRows {
			kinds[row.ID] = row.Event
		}
		for _, row := range rows {
			kind, ok := kinds[row.EventID]
			if !ok || (kind != EventSubmitted && kind != EventLanded) {
				continue
			}
			size := row.size()
			if size.State == "" {
				continue
			}
			out[row.EventID] = size
		}
	}
	return out
}

func (s *service) logSizeOfManyFailure(events int, err error) {
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change sizes failed", "events", events, "error", err)
}

// SizeFingerprint fingerprints every ready size row of the project's
// non-deleted events, including the fields Size exposes.
func (s *service) SizeFingerprint(tx *gorm.DB, project external.ProjectID) string {
	var rows []sizeRow
	err := tx.Model(&sizeRow{}).
		Joins("JOIN events ON events.id = event_sizes.event_id").
		Joins("JOIN items ON items.id = events.item_id").
		Where("event_sizes.state = ? AND events.deleted_at IS NULL AND items.project_id = ?",
			string(SizeReady), project).
		Order("event_sizes.event_id ASC").
		Find(&rows).Error
	if err != nil {
		logger := s.logger
		if logger == nil {
			logger = log.Default()
		}
		logger.Error("ledger: fingerprinting change sizes failed", "project", project, "error", err)
		return ""
	}
	h := sha256.New()
	for _, row := range rows {
		derived := row.BaseDerived != nil && *row.BaseDerived
		_, _ = fmt.Fprintf(h, "%d\x00%q\x00%t\x00%d", row.EventID, row.Base, derived, sizeInt(row.Commits))
		for _, value := range []*int{
			row.CodeFiles, row.CodeAdded, row.CodeDeleted,
			row.TestFiles, row.TestAdded, row.TestDeleted,
			row.DocsFiles, row.DocsAdded, row.DocsDeleted,
			row.GeneratedFiles, row.GeneratedAdded, row.GeneratedDeleted,
		} {
			_, _ = fmt.Fprintf(h, "\x00%d", sizeInt(value))
		}
		var foreign int64
		if row.ForeignItem != nil {
			foreign = int64(*row.ForeignItem)
		}
		_, _ = fmt.Fprintf(h, "\x00%d\n", foreign)
	}
	return fmt.Sprintf("sizes:%x", h.Sum(nil))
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
