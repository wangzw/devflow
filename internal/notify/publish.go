package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

func (m *module) Publish(tx *gorm.DB, n Notice) (int64, error) {
	anomalies, err := validateNotice(n)
	if err != nil {
		return 0, err
	}
	var item *ledger.Item
	if n.Item != 0 {
		got, lookupErr := m.ledger.Get(tx, n.Item)
		if lookupErr != nil {
			return 0, lookupErr
		}
		if got.Project != n.Project {
			return 0, fmt.Errorf("notify: item %d belongs to project %d, not %d", n.Item, got.Project, n.Project)
		}
		item = &got
	}
	recipientIDs := normalizeRecipients(n.Recipients)
	if len(recipientIDs) == 0 {
		return 0, nil
	}
	var projectName string
	if n.Project != 0 {
		project, lookupErr := m.external.Get(tx, n.Project)
		if lookupErr != nil {
			return 0, lookupErr
		}
		projectName = project.Name
	}
	data, err := encodeStoredData(projectName, item, anomalies)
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
	number, err := insertStoredNotice(tx, notice)
	if err != nil {
		return 0, err
	}
	if err := insertNotificationRecipients(tx, number, recipientIDs); err != nil {
		return 0, err
	}
	return number, nil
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
		recipients.EventPendingResolved,
		recipients.EventTargetCIFailed,
		recipients.EventTargetCIRecovered,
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
