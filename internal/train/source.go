package train

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

// SourceEvent is one train event read across projects and targets through
// ManagerService.SourceEvents.
type SourceEvent struct {
	// ID is train_events.id.
	ID int64
	// Project is derived from train_events.repo.
	Project external.ProjectID
	// Target is train_events.target.
	Target string
	// Type is train_events.type.
	Type string
	// At is train_events.at.
	At time.Time
	// Payload is the stored train_events.payload JSON text, flattened as written.
	Payload json.RawMessage
	// SegmentID is the payload segment_id; zero for target-level events.
	SegmentID int64
	// SegmentBranch is train_events.segment_branch; empty for target-level events.
	SegmentBranch string
	// SegmentHead is train_events.segment_head; empty for target-level events.
	SegmentHead string
	// SegmentSessionID is train_events.segment_session_id; zero when NULL.
	SegmentSessionID session.SessionID
	// ActorSessionID is train_events.actor_session_id; zero when NULL.
	ActorSessionID session.SessionID
}

// SourceEvents reads events with ID greater than after across all projects and
// targets in ascending ID order, at most limit, within the caller's
// transaction. A nil tx uses the manager's database handle without opening a
// transaction. It does not go through target actors or access GitHub.
func (m *Manager) SourceEvents(tx *gorm.DB, after int64, limit int) ([]SourceEvent, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("train: source events limit must be positive, got %d", limit)
	}
	if m == nil {
		return nil, errors.New("train: manager is nil")
	}
	if tx == nil && m.db == nil {
		return nil, errors.New("train: manager database is required")
	}
	rows, err := newStore(m.db).sourceEventsAfter(tx, after, limit)
	if err != nil {
		return nil, err
	}
	events := make([]SourceEvent, 0, len(rows))
	for _, row := range rows {
		project, err := parseSourceRepo(row.Repo)
		if err != nil {
			return nil, fmt.Errorf("train: event %d: %w", row.ID, err)
		}
		segmentID, err := decodeSourceSegmentID(row.ID, row.Payload)
		if err != nil {
			return nil, err
		}
		events = append(events, SourceEvent{
			ID:               row.ID,
			Project:          project,
			Target:           row.Target,
			Type:             row.Type,
			At:               row.At,
			Payload:          json.RawMessage(row.Payload),
			SegmentID:        segmentID,
			SegmentBranch:    row.SegmentBranch,
			SegmentHead:      row.SegmentHead,
			SegmentSessionID: sourceSessionID(row.SegmentSessionID),
			ActorSessionID:   sourceSessionID(row.ActorSessionID),
		})
	}
	return events, nil
}

// SourceBounds returns the oldest retained event ID and the latest assigned
// event ID within the caller's transaction. The latest ID is the maximum
// train_targets.last_cursor, and the oldest is the minimum retained event ID,
// or latest + 1 when no events remain. A nil tx uses the manager's database
// handle without opening a transaction.
func (m *Manager) SourceBounds(tx *gorm.DB) (oldest, latest int64, err error) {
	if m == nil {
		return 0, 0, errors.New("train: manager is nil")
	}
	if tx == nil && m.db == nil {
		return 0, 0, errors.New("train: manager database is required")
	}
	return newStore(m.db).sourceBounds(tx)
}

// Subscribe signals after an event-writing transaction commits.
func (m *Manager) Subscribe() <-chan struct{} {
	// WI6 replaces this placeholder with a capacity-1 channel signalled on
	// event commit.
	return nil
}

func parseSourceRepo(repo string) (external.ProjectID, error) {
	const prefix = "project:"
	if !strings.HasPrefix(repo, prefix) {
		return 0, fmt.Errorf("repo %q is not project:<positive id>", repo)
	}
	text := strings.TrimPrefix(repo, prefix)
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != text {
		return 0, fmt.Errorf("repo %q is not project:<positive id>", repo)
	}
	return external.ProjectID(id), nil
}

func decodeSourceSegmentID(eventID int64, payload string) (int64, error) {
	trimmed := bytes.TrimSpace([]byte(payload))
	if len(trimmed) == 0 {
		return 0, fmt.Errorf("train: event %d has an empty payload", eventID)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return 0, fmt.Errorf("train: decode event %d payload: %w", eventID, err)
	}
	if fields == nil {
		return 0, fmt.Errorf("train: event %d payload is not a JSON object", eventID)
	}
	raw, ok := fields["segment_id"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return 0, nil
	}
	var segmentID int64
	if err := json.Unmarshal(raw, &segmentID); err != nil {
		return 0, fmt.Errorf("train: decode event %d segment_id: %w", eventID, err)
	}
	return segmentID, nil
}

func sourceSessionID(value *int64) session.SessionID {
	if value == nil {
		return 0
	}
	return session.SessionID(*value)
}
