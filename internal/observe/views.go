package observe

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/train"
)

func projectTrainView(status train.StatusResponse, cursor int64, now time.Time) TrainView {
	segments := make([]SegmentView, 0, len(status.Segments))
	for index, segment := range status.Segments {
		age := int64(now.Sub(segment.AcceptedAt) / time.Second)
		if age < 0 {
			age = 0
		}
		segments = append(segments, SegmentView{
			ID:          segment.SegmentID,
			Position:    index + 1,
			Kind:        segment.Kind,
			Branch:      segment.Branch,
			Base:        segment.Base,
			Head:        segment.Head,
			State:       segment.State,
			Phase:       segmentPhase(segment),
			Tag:         segment.Tag,
			CheckPR:     copyIntPtr(segment.CheckPR),
			RequestedBy: segment.RequestedBy,
			AcceptedAt:  segment.AcceptedAt,
			AgeSeconds:  age,
			Blocker: BlockerView{
				Reason: segment.BlockedBy,
				Detail: rawJSON(segment.BlockedDetail),
			},
			Failure: rawJSON(segment.Failure),
		})
	}
	return TrainView{
		Schema:     trainViewSchema,
		Target:     status.Target,
		Cursor:     cursor,
		ObservedAt: status.ObservedAt,
		Head:       status.TargetHead,
		NextBase:   status.NextBase,
		Phase:      targetPhase(status),
		Segments:   segments,
		Breakage:   projectBreakage(status.Broken),
		Paused:     projectPaused(&status.Paused),
		Resources:  projectResources(status.Resources),
	}
}

func segmentPhase(segment train.SegmentStatus) string {
	switch segment.State {
	case "accepted":
		return "queued"
	case "checking":
		return "checking"
	case "failed":
		return "failed"
	case "passed":
		switch segment.BlockedBy {
		case "predecessor_not_landed":
			return "waiting"
		case "none":
			return "ready"
		default:
			return "blocked"
		}
	default:
		return "blocked"
	}
}

func targetPhase(status train.StatusResponse) string {
	if status.Paused.Paused {
		return "paused"
	}
	if status.Broken != nil {
		return "broken"
	}
	for _, segment := range status.Segments {
		if segment.State == "failed" {
			return "failed"
		}
	}
	if len(status.Segments) > 0 {
		return "running"
	}
	return "idle"
}

func projectBreakage(broken *train.BreakageStatus) *BreakageView {
	if broken == nil {
		return nil
	}
	view := &BreakageView{
		Since:   broken.Since,
		Failing: rawJSON(broken.Failing),
	}
	if broken.LastPassed != "" {
		lastPassed := broken.LastPassed
		view.LastPassed = &lastPassed
	}
	return view
}

func projectPaused(paused *train.PausedStatus) *PausedView {
	if paused == nil || !paused.Paused {
		return nil
	}
	return &PausedView{Since: paused.Since, Reason: paused.Reason}
}

func projectResources(resources map[string]train.ResourceStatus) []ResourceView {
	views := make([]ResourceView, 0, len(resources))
	for pool, resource := range resources {
		view := ResourceView{
			Pool:      pool,
			Pending:   resource.Pending,
			Available: copyIntPtr(resource.Available),
		}
		if pool == "hosted" {
			view.Kind = "hosted"
			view.MaxConcurrentJobs = copyIntPtr(resource.MaxConcurrentJobs)
			view.InProgress = intOrZero(resource.InProgress)
		} else {
			view.Kind = "self-hosted"
			view.Online = intOrZero(resource.Online)
			view.Busy = intOrZero(resource.Busy)
		}
		views = append(views, view)
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Kind != views[j].Kind {
			return views[i].Kind < views[j].Kind
		}
		return views[i].Pool < views[j].Pool
	})
	return views
}

func unknownFleetEntry(target train.TargetConfig) FleetEntry {
	return FleetEntry{
		Target: target.Name,
		Source: target.Source,
		Phase:  fleetPhaseUnknown,
	}
}

func fleetEntryFromStatus(target train.TargetConfig, status train.StatusResponse, cursor int64) FleetEntry {
	failedSegments := 0
	for _, segment := range status.Segments {
		if segment.State == "failed" {
			failedSegments++
		}
	}
	return FleetEntry{
		Target:         target.Name,
		Source:         target.Source,
		Phase:          targetPhase(status),
		Cursor:         cursor,
		Head:           status.TargetHead,
		NextBase:       status.NextBase,
		OpenSegments:   len(status.Segments),
		FailedSegments: failedSegments,
		Broken:         status.Broken != nil,
		Paused:         status.Paused.Paused,
		ObservedAt:     status.ObservedAt,
	}
}

func rawOrNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func rawJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return rawOrNull(encoded)
}

func intOrZero(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func copyIntPtr(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
