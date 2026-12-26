package recipients

import (
	"encoding/json"
	"fmt"

	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

// FromTrain returns the notification produced by a train event. It returns an
// empty slice for process and landing events, unknown event types, and events
// whose recipients are empty. It panics when the payload of a notification
// event cannot be decoded, is null, or misses a required field.
func FromTrain(ev train.SourceEvent, f Facts) []Result {
	out := make([]Result, 0, 1)
	event := trainEventName(ev.Type)
	if event == "" {
		return out
	}
	p := decodeTrainPayload(ev, event)
	if event == EventSubmitWindowGranted && !p.Granted.Queued {
		return out
	}
	recipients := trainRecipients(event, ev, f)
	if len(recipients) == 0 {
		return out
	}
	return append(out, Result{
		Event:      event,
		Recipients: recipients,
		Text:       trainText(event, ev, p, f),
	})
}

func trainEventName(eventType string) string {
	switch eventType {
	case "segment_failed":
		return EventSegmentFailed
	case "segment_voided":
		return EventSegmentVoided
	case "segment_blocked":
		return EventSegmentBlocked
	case "target_breakage_opened":
		return EventTargetBreakageOpened
	case "target_breakage_closed":
		return EventTargetBreakageClosed
	case "target_paused":
		return EventTargetPaused
	case "target_resumed":
		return EventTargetResumed
	case "target_changed_externally":
		return EventTargetChangedExternally
	case "target_missing":
		return EventTargetMissing
	case "target_capacity_available":
		return EventTargetCapacityAvailable
	case "submit_window_granted":
		return EventSubmitWindowGranted
	default:
		return ""
	}
}

func decodeTrainPayload(ev train.SourceEvent, event string) trainPayload {
	switch event {
	case EventSegmentFailed:
		return trainPayload{Failed: decodeTrainData[train.SegmentFailedPayload](ev,
			"SegmentFailedPayload", "segment_id", "run_ids", "failure")}
	case EventSegmentVoided:
		return trainPayload{Voided: decodeTrainData[train.SegmentVoidedPayload](ev,
			"SegmentVoidedPayload", "segment_id", "branch", "head", "reason", "reason_detail", "by", "next_base")}
	case EventSegmentBlocked:
		return trainPayload{Blocked: decodeTrainData[train.SegmentBlockedPayload](ev,
			"SegmentBlockedPayload", "segment_id", "blocked_by", "detail")}
	case EventTargetBreakageOpened:
		return trainPayload{BreakageOpened: decodeTrainData[train.TargetBreakageOpenedPayload](ev,
			"TargetBreakageOpenedPayload", "target", "since", "failing", "last_passed")}
	case EventTargetBreakageClosed:
		return trainPayload{BreakageClosed: decodeTrainData[train.TargetBreakageClosedPayload](ev,
			"TargetBreakageClosedPayload", "target", "since", "closed_at", "fixed_by")}
	case EventTargetPaused:
		return trainPayload{Paused: decodeTrainData[train.TargetPausedPayload](ev,
			"TargetPausedPayload", "target", "since", "reason", "requested_by")}
	case EventTargetResumed:
		return trainPayload{Resumed: decodeTrainData[train.TargetResumedPayload](ev,
			"TargetResumedPayload", "target", "since", "requested_by")}
	case EventTargetChangedExternally:
		return trainPayload{ChangedExternally: decodeTrainData[train.TargetChangedExternallyPayload](ev,
			"TargetChangedExternallyPayload", "target", "previous_head", "new_head", "voided_segments")}
	case EventTargetMissing:
		return trainPayload{Missing: decodeTrainData[train.TargetMissingPayload](ev,
			"TargetMissingPayload", "target", "last_head", "voided_segments")}
	case EventTargetCapacityAvailable:
		return trainPayload{CapacityAvailable: decodeTrainData[train.TargetCapacityAvailablePayload](ev,
			"TargetCapacityAvailablePayload", "target", "open", "capacity")}
	case EventSubmitWindowGranted:
		return trainPayload{Granted: decodeTrainData[train.SubmitWindowGrantedPayload](ev,
			"SubmitWindowGrantedPayload", "target", "window_id", "tag", "requested_by", "next_base", "expires_at", "queued")}
	default:
		panic("recipients: unknown train notification event " + event)
	}
}

func decodeTrainData[T any](ev train.SourceEvent, payloadName string, required ...string) *T {
	data := decodeData[T](ev.Payload, ev.Type+" "+payloadName)
	raw := make(map[string]json.RawMessage)
	if err := json.Unmarshal(ev.Payload, &raw); err != nil {
		panic(fmt.Sprintf("recipients: decode %s %s data: %v", ev.Type, payloadName, err))
	}
	for _, field := range required {
		if _, ok := raw[field]; !ok {
			panic(fmt.Sprintf("recipients: decode %s %s data: missing required field %s", ev.Type, payloadName, field))
		}
	}
	return data
}

type trainPayload struct {
	Failed            *train.SegmentFailedPayload
	Voided            *train.SegmentVoidedPayload
	Blocked           *train.SegmentBlockedPayload
	BreakageOpened    *train.TargetBreakageOpenedPayload
	BreakageClosed    *train.TargetBreakageClosedPayload
	Paused            *train.TargetPausedPayload
	Resumed           *train.TargetResumedPayload
	ChangedExternally *train.TargetChangedExternallyPayload
	Missing           *train.TargetMissingPayload
	CapacityAvailable *train.TargetCapacityAvailablePayload
	Granted           *train.SubmitWindowGrantedPayload
}

func trainRecipients(event string, ev train.SourceEvent, f Facts) []session.SessionID {
	removeActor := true
	ids := make([]session.SessionID, 0, 2)
	switch {
	case isSegmentEvent(event):
		for i := range f.Units {
			ids = append(ids, f.Units[i].Owner, f.Units[i].Assignee)
		}
		ids = append(ids, ev.SegmentSessionID)
	case event == EventSubmitWindowGranted:
		ids = append(ids, ev.WindowSessionID)
		removeActor = false
	default:
		ids = append(ids, f.Owners...)
		ids = append(ids, f.OpenAssignees...)
		if event == EventTargetCapacityAvailable {
			removeActor = false
		}
	}
	return prepareRecipients(ids, ev.ActorSessionID, removeActor)
}

func isSegmentEvent(event string) bool {
	switch event {
	case EventSegmentFailed, EventSegmentVoided, EventSegmentBlocked:
		return true
	default:
		return false
	}
}
