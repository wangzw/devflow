package notify

import "gorm.io/gorm"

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
