package notify

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/train"
)

const streamTrain = "train"

var errTrainSourceDisabled = errors.New("notify: train source is disabled")

// trainSource wraps the optional train manager as an internal event source.
// When the train module is disabled the manager is nil and the source performs
// no calls.
type trainSource struct {
	svc train.ManagerService
}

func newTrainSource(svc train.ManagerService) trainSource {
	return trainSource{svc: svc}
}

func (s trainSource) enabled() bool {
	return s.svc != nil
}

func (s trainSource) events(tx *gorm.DB, after int64, limit int) ([]train.SourceEvent, error) {
	if !s.enabled() {
		return nil, errTrainSourceDisabled
	}
	return s.svc.SourceEvents(tx, after, limit)
}

func (s trainSource) bounds(tx *gorm.DB) (oldest, latest int64, err error) {
	if !s.enabled() {
		return 0, 0, errTrainSourceDisabled
	}
	return s.svc.SourceBounds(tx)
}

func (s trainSource) subscribe() <-chan struct{} {
	if !s.enabled() {
		return nil
	}
	return s.svc.Subscribe()
}

func (s trainSource) eventAt(tx *gorm.DB, seq int64) (train.SourceEvent, error) {
	events, err := s.events(tx, seq-1, 1)
	if err != nil {
		return train.SourceEvent{}, err
	}
	if len(events) == 0 || events[0].ID != seq {
		return train.SourceEvent{}, fmt.Errorf("notify: train event %d not found", seq)
	}
	return events[0], nil
}

// projectOf returns the project a train source event belongs to.
func projectOf(ev train.SourceEvent) external.ProjectID {
	return ev.Project
}

type trainShelvedSource struct {
	source trainSource
}

func newTrainShelvedSource(source trainSource) trainShelvedSource {
	return trainShelvedSource{source: source}
}

func (s trainShelvedSource) resolveChange(tx *gorm.DB, seq int64) (nextChange, bool, error) {
	ev, err := s.source.eventAt(tx, seq)
	if err != nil {
		return nextChange{}, false, err
	}
	return nextChange{
		key:   changeKey{stream: streamTrain, seq: ev.ID},
		at:    ev.At,
		train: ev,
	}, true, nil
}
