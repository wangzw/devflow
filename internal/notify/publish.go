package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/vislake/speed/pkg/changelog"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

func (m *module) Publish(tx *gorm.DB, n Notice) (int64, error) {
	return m.publishWithMetadata(tx, n, storedMetadata{})
}

func (m *module) publishWithMetadata(tx *gorm.DB, n Notice, meta storedMetadata) (int64, error) {
	if err := requireWriteTransaction(tx); err != nil {
		return 0, err
	}
	anomalies, err := validateNotice(n)
	if err != nil {
		return 0, err
	}
	if err = validateStoredMetadata(meta); err != nil {
		return 0, err
	}
	var item *ledger.Item
	if n.Item != 0 && meta.Snapshot == nil {
		got, lookupErr := m.ledger.Get(tx, n.Item)
		if lookupErr != nil {
			return 0, lookupErr
		}
		if got.Project != n.Project {
			return 0, fmt.Errorf("notify: item %d belongs to project %d, not %d", n.Item, got.Project, n.Project)
		}
		item = &got
	}
	recipientIDs, err := m.currentRecipients(tx, n.Recipients)
	if err != nil {
		return 0, err
	}
	if len(recipientIDs) == 0 {
		return 0, nil
	}
	var projectName string
	if n.Project != 0 && meta.Snapshot == nil {
		project, lookupErr := m.external.Get(tx, n.Project)
		if lookupErr != nil {
			return 0, lookupErr
		}
		projectName = project.Name
	}
	data, err := encodeStoredData(projectName, item, anomalies, meta)
	if err != nil {
		return 0, err
	}
	now := m.clock.Now().UTC()
	at := now
	if !n.At.IsZero() {
		at = n.At.UTC()
	}
	notice := storedNotice{
		ProjectID: n.Project,
		ItemID:    n.Item,
		Event:     n.Event,
		At:        at,
		Text:      truncateText(n.Text),
		Data:      data,
		CreatedAt: now,
	}
	internalIDs := make([]int64, len(recipientIDs))
	for i, id := range recipientIDs {
		internalIDs[i] = int64(id)
	}
	slices.Sort(internalIDs)
	recordData, err := json.Marshal(struct {
		Recipients []int64 `json:"recipients"`
	}{Recipients: internalIDs})
	if err != nil {
		return 0, err
	}
	number, err := m.changelogLog.Append(tx, streamNotifications, changelog.Record{
		Kind: n.Event,
		Data: recordData,
	})
	if err != nil {
		return 0, err
	}
	notice.Number = number
	if err := insertStoredNoticeWithNumber(tx, notice); err != nil {
		return 0, err
	}
	if err := insertNotificationRecipients(tx, number, recipientIDs); err != nil {
		return 0, err
	}
	return number, nil
}

func requireWriteTransaction(tx *gorm.DB) error {
	if tx == nil || tx.Statement == nil {
		return changelog.ErrNoTransaction
	}
	marker, ok := tx.Statement.ConnPool.(interface{ IsWriteTransaction() bool })
	if !ok || !marker.IsWriteTransaction() {
		return changelog.ErrNoTransaction
	}
	return nil
}

func validateStoredMetadata(meta storedMetadata) error {
	if meta.Train == nil {
		return nil
	}
	if strings.TrimSpace(meta.Train.Target) == "" {
		return errors.New("notify: train metadata requires a target")
	}
	if meta.Train.EventID <= 0 {
		return fmt.Errorf("notify: invalid train event id %d", meta.Train.EventID)
	}
	if meta.Train.SegmentID < 0 {
		return fmt.Errorf("notify: invalid train segment id %d", meta.Train.SegmentID)
	}
	return nil
}

func validateNotice(n Notice) ([]int64, error) {
	if !validNotificationEvent(n.Event) {
		return nil, fmt.Errorf("notify: unknown event %q", n.Event)
	}
	if n.Event != recipients.EventAnomaly {
		if len(n.Data) != 0 {
			return nil, fmt.Errorf("notify: event %q takes no data", n.Event)
		}
		return nil, nil
	}
	return parseAnomalies(n.Data)
}

func validNotificationEvent(event string) bool {
	switch event {
	case recipients.EventDependencyMet,
		recipients.EventDependencyUnmet,
		recipients.EventUnitLanded,
		recipients.EventTaskUnitsEnded,
		recipients.EventUnitEnded,
		recipients.EventIssueComment,
		recipients.EventIssueCommentsBefore,
		recipients.EventPendingResolved,
		recipients.EventWaitLoadStarted,
		recipients.EventTargetCIFailed,
		recipients.EventTargetCIRecovered,
		recipients.EventSegmentFailed,
		recipients.EventSegmentVoided,
		recipients.EventSegmentBlocked,
		recipients.EventTargetBreakageOpened,
		recipients.EventTargetBreakageClosed,
		recipients.EventTargetPaused,
		recipients.EventTargetResumed,
		recipients.EventTargetChangedExternally,
		recipients.EventTargetMissing,
		recipients.EventTargetCapacityAvailable,
		recipients.EventSubmitWindowGranted,
		recipients.EventAnomaly:
		return true
	default:
		return false
	}
}

func parseAnomalies(raw json.RawMessage) ([]int64, error) {
	var payload struct {
		Anomalies []int64 `json:"anomalies"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("notify: invalid anomaly data: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("notify: invalid anomaly data: trailing content")
	}
	if len(payload.Anomalies) == 0 {
		return nil, errors.New("notify: anomaly data has no anomalies")
	}
	for _, id := range payload.Anomalies {
		if id <= 0 {
			return nil, fmt.Errorf("notify: invalid anomaly id %d", id)
		}
	}
	return payload.Anomalies, nil
}

func (m *module) currentRecipients(tx *gorm.DB, ids []session.SessionID) ([]session.SessionID, error) {
	current, err := m.session.CurrentOf(tx, ids)
	if err != nil {
		return nil, err
	}
	redirected := make([]session.SessionID, 0, len(ids))
	for _, id := range ids {
		if to, ok := current[id]; ok {
			id = to
		}
		redirected = append(redirected, id)
	}
	return normalizeRecipients(redirected), nil
}

func normalizeRecipients(ids []session.SessionID) []session.SessionID {
	seen := make(map[session.SessionID]struct{}, len(ids))
	out := make([]session.SessionID, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
