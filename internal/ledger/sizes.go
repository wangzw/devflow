package ledger

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"strings"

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
		if !transactionCanceled(tx, err) {
			logger := s.logger
			if logger == nil {
				logger = log.Default()
			}
			logger.Error("ledger: loading change size failed", "event", id, "error", err)
		}
		return Size{}
	}
	return size
}

// sizeQueryChunkSize bounds each SizeOfMany query because SQLite's
// bound-variable preparation cost grows faster than linearly.
const sizeQueryChunkSize = 250

// SizeOfMany returns the recorded change sizes of submitted or landed events
// keyed by event ID. Missing rows, other event kinds, and rows with an empty
// State have no entry. A query failure is logged and returned without a
// partial result, unless the transaction context has ended and the error is a
// cancellation artifact.
func (s *service) SizeOfMany(tx *gorm.DB, events []EventID) (map[EventID]Size, error) {
	out := make(map[EventID]Size)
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
	for start := 0; start < len(unique); start += sizeQueryChunkSize {
		end := min(start+sizeQueryChunkSize, len(unique))
		values := make([]int64, end-start)
		for i, id := range unique[start:end] {
			values[i] = int64(id)
		}
		var rows []sizeRow
		if err := tx.Where("event_id IN ?", values).Find(&rows).Error; err != nil {
			s.logSizeOfManyFailure(tx, len(values), err)
			return nil, fmt.Errorf("ledger: loading change sizes: %w", err)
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
			s.logSizeOfManyFailure(tx, len(eventIDs), err)
			return nil, fmt.Errorf("ledger: loading change size events: %w", err)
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
	return out, nil
}

func (s *service) logSizeOfManyFailure(tx *gorm.DB, events int, err error) {
	if transactionCanceled(tx, err) {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change sizes failed", "events", events, "error", err)
}

// SizeFingerprint fingerprints the ready size rows of the project's
// non-deleted events with an ID greater than after, including the fields Size
// exposes. See SizeFingerprints.
func (s *service) SizeFingerprint(tx *gorm.DB, project external.ProjectID, after EventID) (string, error) {
	got, err := s.sizeFingerprints(tx, []external.ProjectID{project}, after)
	if err != nil {
		s.logSizeFingerprintFailure(tx, []external.ProjectID{project}, after, err)
		return "", err
	}
	return got[project], nil
}

// SizeFingerprints fingerprints the ready size rows, after event ID after, of
// each project's non-deleted events, including the fields Size exposes. Rows
// are streamed in project and event ID order, formatted in SQLite, and hashed
// without loading the full result into a slice. A query failure is logged and
// returned, unless the transaction context has ended and the error is a
// cancellation artifact.
func (s *service) SizeFingerprints(tx *gorm.DB, projects []external.ProjectID, after EventID) (map[external.ProjectID]string, error) {
	got, err := s.sizeFingerprints(tx, projects, after)
	if err != nil {
		s.logSizeFingerprintFailure(tx, projects, after, err)
		return nil, err
	}
	return got, nil
}

func (s *service) sizeFingerprints(tx *gorm.DB, projects []external.ProjectID, after EventID) (map[external.ProjectID]string, error) {
	out := make(map[external.ProjectID]string, len(projects))
	if len(projects) == 0 {
		return out, nil
	}
	unique := make([]external.ProjectID, 0, len(projects))
	seen := make(map[external.ProjectID]bool, len(projects))
	for _, project := range projects {
		if seen[project] {
			continue
		}
		seen[project] = true
		unique = append(unique, project)
	}
	args := make([]any, 0, len(unique)+2)
	args = append(args, string(SizeReady), int64(after))
	placeholders := make([]string, len(unique))
	for i, project := range unique {
		args = append(args, project)
		placeholders[i] = "?"
	}
	rows, err := tx.Raw(`
		SELECT i.project_id, printf('%d|%d|%s|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d',
		       es.event_id, length(es.base), es.base,
		       COALESCE(es.base_derived, 0), COALESCE(es.commits, 0),
		       COALESCE(es.code_files, 0), COALESCE(es.code_added, 0), COALESCE(es.code_deleted, 0),
		       COALESCE(es.test_files, 0), COALESCE(es.test_added, 0), COALESCE(es.test_deleted, 0),
		       COALESCE(es.docs_files, 0), COALESCE(es.docs_added, 0), COALESCE(es.docs_deleted, 0),
		       COALESCE(es.generated_files, 0), COALESCE(es.generated_added, 0), COALESCE(es.generated_deleted, 0),
		       COALESCE(es.foreign_item, 0)) AS fields
		FROM event_sizes AS es
		JOIN events AS e ON e.id = es.event_id
		JOIN items AS i ON i.id = e.item_id
		WHERE es.state = ? AND e.id > ? AND e.deleted_at IS NULL AND i.project_id IN (`+strings.Join(placeholders, ", ")+`)
		ORDER BY i.project_id ASC, es.event_id ASC
	`, args...).Rows()
	if err != nil {
		return nil, fmt.Errorf("ledger: fingerprinting change sizes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hashers := make(map[external.ProjectID]hash.Hash, len(unique))
	for rows.Next() {
		var project external.ProjectID
		var fields string
		if scanErr := rows.Scan(&project, &fields); scanErr != nil {
			return nil, fmt.Errorf("ledger: fingerprinting change sizes: %w", scanErr)
		}
		h := hashers[project]
		if h == nil {
			h = sha256.New()
			hashers[project] = h
		}
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(fields), fields)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ledger: fingerprinting change sizes: %w", err)
	}
	empty := fmt.Sprintf("sizes:%x", sha256.New().Sum(nil))
	for _, project := range unique {
		if h := hashers[project]; h != nil {
			out[project] = fmt.Sprintf("sizes:%x", h.Sum(nil))
		} else {
			out[project] = empty
		}
	}
	return out, nil
}

func (s *service) logSizeFingerprintFailure(tx *gorm.DB, projects []external.ProjectID, after EventID, err error) {
	if transactionCanceled(tx, err) {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	if len(projects) == 1 {
		logger.Error("ledger: fingerprinting change sizes failed",
			"project", projects[0], "after", int64(after), "error", err)
		return
	}
	logger.Error("ledger: fingerprinting change sizes failed",
		"projects", projects, "after", int64(after), "error", err)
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
