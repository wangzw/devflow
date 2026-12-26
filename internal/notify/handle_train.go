package notify

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/train"
)

func (h *changeHandler) trainChange(tx *gorm.DB, ev train.SourceEvent) error {
	return h.handleTrainChange(tx, ev)
}

func (h *changeHandler) handleTrainChange(tx *gorm.DB, ev train.SourceEvent) error {
	event, ok := trainNotificationEvent(ev.Type)
	if !ok {
		return nil
	}
	project, err := h.m.external.Get(tx, ev.Project)
	if err != nil {
		return err
	}
	facts := recipients.Facts{Project: project}
	var itemID ledger.ItemID
	switch {
	case isTrainSegmentEvent(event):
		ids, err := h.m.ledger.UnitsOfSegment(tx, ev.Project, ev.SegmentBranch, ev.SegmentHead)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			items, err := h.m.ledger.GetMany(tx, ids)
			if err != nil {
				return err
			}
			facts.Units = make([]ledger.Item, 0, len(ids))
			for _, id := range ids {
				item, found := items[id]
				if !found {
					return fmt.Errorf("notify: train segment %d unit %d not found", ev.SegmentID, id)
				}
				facts.Units = append(facts.Units, item)
			}
		}
		if len(ids) == 1 {
			itemID = ids[0]
		}
	case event == recipients.EventSubmitWindowGranted:
	default:
		owners, err := h.m.ledger.Owners(tx, ev.Project)
		if err != nil {
			return err
		}
		openAssignees, err := h.m.ledger.OpenUnitAssignees(tx, ev.Project)
		if err != nil {
			return err
		}
		facts.Owners = owners
		facts.OpenAssignees = openAssignees
	}
	meta := storedMetadataFor(tx)
	meta.Train = &storedTrainMetadata{
		Target:    ev.Target,
		EventID:   ev.ID,
		SegmentID: segmentIDFor(event, ev),
	}
	for _, result := range recipients.FromTrain(ev, facts) {
		if _, err := h.m.publishWithMetadata(tx, Notice{
			Project:    ev.Project,
			Item:       itemID,
			Event:      result.Event,
			Text:       result.Text,
			Recipients: result.Recipients,
			At:         ev.At,
		}, meta); err != nil {
			return err
		}
	}
	return nil
}

func trainNotificationEvent(eventType string) (string, bool) {
	switch eventType {
	case "segment_failed":
		return recipients.EventSegmentFailed, true
	case "segment_voided":
		return recipients.EventSegmentVoided, true
	case "segment_blocked":
		return recipients.EventSegmentBlocked, true
	case "target_breakage_opened":
		return recipients.EventTargetBreakageOpened, true
	case "target_breakage_closed":
		return recipients.EventTargetBreakageClosed, true
	case "target_paused":
		return recipients.EventTargetPaused, true
	case "target_resumed":
		return recipients.EventTargetResumed, true
	case "target_changed_externally":
		return recipients.EventTargetChangedExternally, true
	case "target_missing":
		return recipients.EventTargetMissing, true
	case "target_capacity_available":
		return recipients.EventTargetCapacityAvailable, true
	case "submit_window_granted":
		return recipients.EventSubmitWindowGranted, true
	default:
		return "", false
	}
}

func isTrainSegmentEvent(event string) bool {
	switch event {
	case recipients.EventSegmentFailed, recipients.EventSegmentVoided, recipients.EventSegmentBlocked:
		return true
	default:
		return false
	}
}

func segmentIDFor(event string, ev train.SourceEvent) int64 {
	if isTrainSegmentEvent(event) {
		return ev.SegmentID
	}
	return 0
}
