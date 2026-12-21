package ledger

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/external"
)

type eventChangeRow struct {
	EventID      EventID     `gorm:"column:event_id;primaryKey"`
	State        ChangeState `gorm:"column:state"`
	Base         string      `gorm:"column:base"`
	Tip          string      `gorm:"column:tip"`
	Version      int         `gorm:"column:version"`
	Rules        string      `gorm:"column:rules"`
	ObjectFormat string      `gorm:"column:object_format"`
	Digest       string      `gorm:"column:digest"`
	Files        int         `gorm:"column:files"`
	UpdatedAt    string      `gorm:"column:updated_at"`
}

func (eventChangeRow) TableName() string { return "event_changes" }

func (r eventChangeRow) change() Change {
	change := Change{State: r.State}
	if r.State != ChangeReady {
		return change
	}
	change.Base = r.Base
	change.Tip = r.Tip
	change.Version = r.Version
	change.Rules = r.Rules
	change.ObjectFormat = r.ObjectFormat
	change.Digest = r.Digest
	change.Files = r.Files
	return change
}

func changeEventKind(kind Event) bool {
	return kind == EventSubmitted || kind == EventApproved || kind == EventBoarded
}

// changeInput is the derived identity input for one event and the source facts
// it came from. It is comparable so a worker can detect a changed event or
// anchor before overwriting a row.
type changeInput struct {
	EventID      EventID
	ItemID       ItemID
	ProjectID    external.ProjectID
	Kind         Event
	Base         string
	Tip          string
	AnchorID     EventID
	AnchorBase   string
	AnchorCommit string
}

func (in changeInput) missingCommit() bool {
	if in.Kind == EventApproved && in.AnchorID == 0 {
		return true
	}
	return in.Base == "" || in.Tip == ""
}

type changeSourceRow struct {
	ID        EventID            `gorm:"column:id"`
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Event     Event              `gorm:"column:event"`
	Commit    string             `gorm:"column:commit_text"`
	Base      string             `gorm:"column:base"`
	Position  int                `gorm:"column:position"`
}

type changeAnchorRow struct {
	ID       EventID `gorm:"column:id"`
	Base     string  `gorm:"column:base"`
	Commit   string  `gorm:"column:commit_text"`
	Position int     `gorm:"column:position"`
}

// deriveChangeInput reads the current event and its approved anchor from tx and
// returns the identity input. It returns false when the event is missing,
// deleted or not one of the kinds that carry a change identity.
func deriveChangeInput(tx *gorm.DB, eventID EventID) (changeInput, bool, error) {
	var rows []changeSourceRow
	if err := tx.Raw(`
		SELECT e.id AS id, e.item_id AS item_id, i.project_id AS project_id,
		       e.event AS event, e."commit" AS commit_text, e.base AS base, e.position AS position
		FROM events AS e
		JOIN items AS i ON i.id = e.item_id
		WHERE e.id = ? AND e.deleted_at IS NULL
	`, eventID).Scan(&rows).Error; err != nil {
		return changeInput{}, false, fmt.Errorf("ledger: loading event %d for change identity: %w", eventID, err)
	}
	if len(rows) == 0 {
		return changeInput{}, false, nil
	}
	row := rows[0]
	if !changeEventKind(row.Event) {
		return changeInput{}, false, nil
	}
	input := changeInput{
		EventID:   row.ID,
		ItemID:    row.ItemID,
		ProjectID: row.ProjectID,
		Kind:      row.Event,
		Base:      row.Base,
		Tip:       row.Commit,
	}
	if row.Event != EventApproved {
		return input, true, nil
	}
	anchor, found, err := findApprovedChangeAnchor(tx, row.ItemID, row.Position)
	if err != nil {
		return changeInput{}, false, err
	}
	if !found {
		return input, true, nil
	}
	input.AnchorID = anchor.ID
	input.AnchorBase = anchor.Base
	input.AnchorCommit = anchor.Commit
	if input.Base == "" {
		input.Base = anchor.Base
	}
	if input.Tip == "" {
		input.Tip = anchor.Commit
	}
	return input, true, nil
}

// findApprovedChangeAnchor returns the latest non-deleted submitted event after
// the item's latest lifecycle start and before the approved event.
func findApprovedChangeAnchor(tx *gorm.DB, itemID ItemID, approvedPosition int) (changeAnchorRow, bool, error) {
	var starts []struct {
		Position int `gorm:"column:position"`
	}
	if err := tx.Raw(`
		SELECT position
		FROM events
		WHERE item_id = ? AND event IN (?, ?) AND deleted_at IS NULL AND position < ?
		ORDER BY position DESC
		LIMIT 1
	`, itemID, EventCreated, EventReopened, approvedPosition).Scan(&starts).Error; err != nil {
		return changeAnchorRow{}, false, fmt.Errorf("ledger: finding lifecycle start for item %d: %w", itemID, err)
	}
	if len(starts) == 0 {
		return changeAnchorRow{}, false, nil
	}
	var anchors []changeAnchorRow
	if err := tx.Raw(`
		SELECT e.id AS id, e.base AS base, e."commit" AS commit_text, e.position AS position
		FROM events AS e
		WHERE e.item_id = ? AND e.event = ? AND e.deleted_at IS NULL
		  AND e.position > ? AND e.position < ?
		ORDER BY e.position DESC
		LIMIT 1
	`, itemID, EventSubmitted, starts[0].Position, approvedPosition).Scan(&anchors).Error; err != nil {
		return changeAnchorRow{}, false, fmt.Errorf("ledger: finding submitted anchor for item %d: %w", itemID, err)
	}
	if len(anchors) == 0 {
		return changeAnchorRow{}, false, nil
	}
	return anchors[0], true, nil
}

func createEventChangeRow(tx *gorm.DB, eventID EventID, at time.Time) error {
	row := eventChangeRow{
		EventID:   eventID,
		State:     ChangePending,
		UpdatedAt: formatChangeUpdatedAt(at),
	}
	if err := tx.Create(&row).Error; err != nil {
		return fmt.Errorf("ledger: creating change identity row for event %d: %w", eventID, err)
	}
	return nil
}

func resetChangeRowPending(tx *gorm.DB, eventID EventID, at time.Time) (bool, error) {
	result := tx.Model(&eventChangeRow{}).Where("event_id = ?", eventID).Updates(map[string]any{
		"state":         string(ChangePending),
		"base":          "",
		"tip":           "",
		"version":       0,
		"rules":         "",
		"object_format": "",
		"digest":        "",
		"files":         0,
		"updated_at":    formatChangeUpdatedAt(at),
	})
	if result.Error != nil {
		return false, fmt.Errorf("ledger: resetting change identity row for event %d: %w", eventID, result.Error)
	}
	return result.RowsAffected > 0, nil
}

func eventChangeFieldAffectsIdentity(kind Event, field string) bool {
	if !changeEventKind(kind) {
		return false
	}
	switch field {
	case "base", "commit":
		return true
	default:
		return false
	}
}

func eventChangeFieldsAffectIdentity(kind Event, fields []string) bool {
	for _, field := range fields {
		if eventChangeFieldAffectsIdentity(kind, field) {
			return true
		}
	}
	return false
}

// changeAnchorState is the anchor facts an approved event derives its identity
// input from. It is comparable so lifecycle mutations reset only approved rows
// whose anchor actually changed.
type changeAnchorState struct {
	Found  bool
	ID     EventID
	Base   string
	Commit string
}

func approvedChangeAnchorStates(tx *gorm.DB, itemID ItemID) (map[EventID]changeAnchorState, error) {
	var rows []struct {
		ID       EventID `gorm:"column:id"`
		Position int     `gorm:"column:position"`
	}
	if err := tx.Raw(`
		SELECT id, position
		FROM events
		WHERE item_id = ? AND event = ? AND deleted_at IS NULL
		ORDER BY position ASC
	`, itemID, EventApproved).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading approved events of item %d: %w", itemID, err)
	}
	states := make(map[EventID]changeAnchorState, len(rows))
	for _, row := range rows {
		anchor, found, err := findApprovedChangeAnchor(tx, itemID, row.Position)
		if err != nil {
			return nil, err
		}
		state := changeAnchorState{Found: found}
		if found {
			state.ID = anchor.ID
			state.Base = anchor.Base
			state.Commit = anchor.Commit
		}
		states[row.ID] = state
	}
	return states, nil
}

// resetChangeRowsForAnchorChanges compares the anchors of the approved events
// present in before with the anchors after a position or lifecycle mutation and
// resets the rows whose anchor changed. It uses findApprovedChangeAnchor through
// approvedChangeAnchorStates so invalidation follows deriveChangeInput's rule.
func resetChangeRowsForAnchorChanges(tx *gorm.DB, itemID ItemID, before map[EventID]changeAnchorState, at time.Time) (bool, error) {
	if len(before) == 0 {
		return false, nil
	}
	after, err := approvedChangeAnchorStates(tx, itemID)
	if err != nil {
		return false, err
	}
	changed := false
	for eventID, beforeState := range before {
		afterState, ok := after[eventID]
		if !ok || beforeState == afterState {
			continue
		}
		reset, err := resetChangeRowPending(tx, eventID, at)
		if err != nil {
			return false, err
		}
		if reset {
			changed = true
		}
	}
	return changed, nil
}

// approvedEventsAnchoredTo must use findApprovedChangeAnchor so lifecycle
// resets follow deriveChangeInput's rule.
func approvedEventsAnchoredTo(tx *gorm.DB, itemID ItemID, submittedID EventID) ([]EventID, error) {
	states, err := approvedChangeAnchorStates(tx, itemID)
	if err != nil {
		return nil, err
	}
	var anchored []EventID
	for eventID, state := range states {
		if state.Found && state.ID == submittedID {
			anchored = append(anchored, eventID)
		}
	}
	return anchored, nil
}

func resetChangeRowsForCorrection(tx *gorm.DB, row eventRow, fields []string, at time.Time) (bool, error) {
	if !eventChangeFieldsAffectIdentity(row.Event, fields) {
		return false, nil
	}
	if _, err := resetChangeRowPending(tx, row.ID, at); err != nil {
		return false, err
	}
	if row.Event != EventSubmitted {
		return true, nil
	}
	anchored, err := approvedEventsAnchoredTo(tx, row.ItemID, row.ID)
	if err != nil {
		return false, err
	}
	for _, eventID := range anchored {
		if _, err := resetChangeRowPending(tx, eventID, at); err != nil {
			return false, err
		}
	}
	return true, nil
}

// deleteEventChangeRow removes the change identity row of a deleted event and
// reports whether a row existed.
func deleteEventChangeRow(tx *gorm.DB, eventID EventID) (bool, error) {
	result := tx.Where("event_id = ?", eventID).Delete(&eventChangeRow{})
	if result.Error != nil {
		return false, fmt.Errorf("ledger: deleting change identity row for event %d: %w", eventID, result.Error)
	}
	return result.RowsAffected > 0, nil
}

func (s *service) changeOf(tx *gorm.DB, id EventID) (Change, error) {
	var rows []eventChangeRow
	if err := tx.Where("event_id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return Change{}, fmt.Errorf("ledger: loading change identity for event %d: %w", id, err)
	}
	if len(rows) == 0 || rows[0].State == "" {
		return Change{}, nil
	}
	var events []eventRow
	if err := tx.Select("id, event, deleted_at").Where("id = ?", id).Limit(1).Find(&events).Error; err != nil {
		return Change{}, fmt.Errorf("ledger: loading event %d for change identity: %w", id, err)
	}
	if len(events) == 0 || events[0].DeletedAt != nil || !changeEventKind(events[0].Event) {
		return Change{}, nil
	}
	return rows[0].change(), nil
}

// ChangeOf returns the recorded change identity of a submitted, approved or
// boarded event. A missing row, another event kind, or a query failure gives
// the zero Change; a query failure is logged, unless the transaction context
// has ended and the error is a cancellation artifact.
func (s *service) ChangeOf(tx *gorm.DB, id EventID) Change {
	change, err := s.changeOf(tx, id)
	if err != nil {
		s.logChangeOfFailure(tx, id, err)
		return Change{}
	}
	return change
}

// changeQueryChunkSize bounds each ChangeOfMany query because SQLite's
// bound-variable preparation cost grows faster than linearly.
const changeQueryChunkSize = 250

// ChangeOfMany returns the recorded change identities of the given submitted,
// approved or boarded events. Events without a row, of another kind, or with an
// empty State have no entry; a query failure is logged and returned as an error
// without a partial result, unless the transaction context has ended and the
// error is a cancellation artifact.
func (s *service) ChangeOfMany(tx *gorm.DB, events []EventID) (map[EventID]Change, error) {
	out := make(map[EventID]Change)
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
	for start := 0; start < len(unique); start += changeQueryChunkSize {
		end := min(start+changeQueryChunkSize, len(unique))
		values := make([]int64, end-start)
		for i, id := range unique[start:end] {
			values[i] = int64(id)
		}
		var rows []eventChangeRow
		if err := tx.Where("event_id IN ?", values).Find(&rows).Error; err != nil {
			s.logChangeOfManyFailure(tx, len(values), err)
			return nil, fmt.Errorf("ledger: loading change identities: %w", err)
		}
		if len(rows) == 0 {
			continue
		}
		eventIDs := make([]int64, 0, len(rows))
		for _, row := range rows {
			eventIDs = append(eventIDs, int64(row.EventID))
		}
		var eventRows []eventRow
		if err := tx.Select("id, event, deleted_at").Where("id IN ?", eventIDs).Find(&eventRows).Error; err != nil {
			s.logChangeOfManyFailure(tx, len(eventIDs), err)
			return nil, fmt.Errorf("ledger: loading change identity events: %w", err)
		}
		kinds := make(map[EventID]Event, len(eventRows))
		for _, row := range eventRows {
			if row.DeletedAt != nil {
				continue
			}
			kinds[row.ID] = row.Event
		}
		for _, row := range rows {
			kind, ok := kinds[row.EventID]
			if !ok || !changeEventKind(kind) {
				continue
			}
			change := row.change()
			if change.State == "" {
				continue
			}
			out[row.EventID] = change
		}
	}
	return out, nil
}

func (s *service) logChangeOfFailure(tx *gorm.DB, id EventID, err error) {
	if transactionCanceled(tx, err) {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change identity failed", "event", id, "error", err)
}

func (s *service) logChangeOfManyFailure(tx *gorm.DB, events int, err error) {
	if transactionCanceled(tx, err) {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Error("ledger: loading change identities failed", "events", events, "error", err)
}

func (s *service) Changes(tx *gorm.DB, after int64, limit int) ([]Change, error) {
	query := tx.Where("seq > ?", after).Order("seq ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var rows []changeRow
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Change, len(rows))
	for i, row := range rows {
		change := Change{
			Seq:     row.Seq,
			Project: row.ProjectID,
			Kind:    row.Kind,
			At:      row.At.UTC(),
		}
		if row.ItemID != nil {
			change.Item = *row.ItemID
		}
		if row.Ref != nil {
			change.Ref = *row.Ref
		}
		if row.By != nil {
			change.By = *row.By
		}
		if row.Data != "" {
			change.Data = json.RawMessage([]byte(row.Data))
		}
		out[i] = change
	}
	return out, nil
}

func (s *service) LastSeq(tx *gorm.DB) (int64, error) {
	var rows []changeRow
	if err := tx.Select("seq").Order("seq DESC").Limit(1).Find(&rows).Error; err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].Seq, nil
}

func (s *service) Subscribe() <-chan struct{} {
	s.subscribeMu.Lock()
	defer s.subscribeMu.Unlock()
	if s.subscribers == nil {
		s.subscribers = make(map[int]chan struct{})
	}
	ch := make(chan struct{}, 1)
	s.nextSubscriber++
	s.subscribers[s.nextSubscriber] = ch
	return ch
}

func (s *service) wakeSubscribers() {
	s.subscribeMu.Lock()
	channels := make([]chan struct{}, 0, len(s.subscribers))
	for _, ch := range s.subscribers {
		channels = append(channels, ch)
	}
	s.subscribeMu.Unlock()
	for _, ch := range channels {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
