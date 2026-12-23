package notify

import (
	"slices"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify/recipients"
)

// SetAnomalyStates installs the anomaly state source used when projecting
// closed anomalies. A nil implementation unsets it.
func (m *module) SetAnomalyStates(a AnomalyStates) {
	if m == nil {
		return
	}
	m.anomalyMu.Lock()
	m.anomalyImpl = a
	m.anomalyMu.Unlock()
}

// anomalyStates returns the installed anomaly state source, or nil when unset.
func (m *module) anomalyStates() AnomalyStates {
	if m == nil {
		return nil
	}
	m.anomalyMu.RLock()
	defer m.anomalyMu.RUnlock()
	return m.anomalyImpl
}

// closedAnomalies asks the installed implementation which of ids are closed.
// It reports ok false without calling Closed when no implementation is
// installed or ids is empty.
func (m *module) closedAnomalies(tx *gorm.DB, ids []int64) ([]int64, bool, error) {
	states := m.anomalyStates()
	if states == nil || len(ids) == 0 {
		return nil, false, nil
	}
	closed, err := states.Closed(tx, ids)
	if err != nil {
		return nil, true, err
	}
	return closed, true, nil
}

// projectClosedAnomalies computes closed_anomalies for the anomaly
// notifications in notifications with one batched Closed call per page. It
// preserves each notification's anomalies order and writes nothing.
func (m *module) projectClosedAnomalies(tx *gorm.DB, notifications []notifyNotification) error {
	seen := make(map[int64]struct{})
	ids := make([]int64, 0)
	for i := range notifications {
		notification := &notifications[i]
		if notification.Event != recipients.EventAnomaly || len(notification.Anomalies) == 0 {
			continue
		}
		for _, id := range notification.Anomalies {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	closed, ok, err := m.closedAnomalies(tx, ids)
	if err != nil {
		return err
	}
	if !ok || len(closed) == 0 {
		return nil
	}
	closedSet := make(map[int64]struct{}, len(closed))
	for _, id := range closed {
		closedSet[id] = struct{}{}
	}
	for i := range notifications {
		notification := &notifications[i]
		if notification.Event != recipients.EventAnomaly || len(notification.Anomalies) == 0 {
			continue
		}
		projected := make([]int64, 0, len(notification.Anomalies))
		for _, id := range notification.Anomalies {
			if _, ok := closedSet[id]; ok {
				projected = append(projected, id)
			}
		}
		if len(projected) > 0 {
			notification.ClosedAnomalies = projected
		}
	}
	return nil
}
