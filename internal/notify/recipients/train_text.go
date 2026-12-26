package recipients

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/train"
)

func trainText(event string, ev train.SourceEvent, p trainPayload, f Facts) string {
	var first string
	var lines []string
	switch event {
	case EventSegmentFailed:
		first = fmt.Sprintf("Segment %d on %s failed checks", ev.SegmentID, ev.Target)
		lines = appendSegmentLines(lines, ev, f)
	case EventSegmentVoided:
		first = segmentVoidedFirstLine(ev, p.Voided.Reason)
		if p.Voided.ReasonDetail != "" {
			lines = append(lines, "Detail: "+p.Voided.ReasonDetail)
		}
		lines = appendSegmentLines(lines, ev, f)
	case EventSegmentBlocked:
		first = fmt.Sprintf("Segment %d on %s blocked: %s", ev.SegmentID, ev.Target, p.Blocked.BlockedBy)
		if p.Blocked.Detail != "" {
			lines = append(lines, "Detail: "+p.Blocked.Detail)
		}
		lines = appendSegmentLines(lines, ev, f)
	case EventTargetBreakageOpened:
		first = fmt.Sprintf("Target %s is broken", ev.Target)
		lines = appendBreakageOpenedLines(lines, p.BreakageOpened)
	case EventTargetBreakageClosed:
		first = fmt.Sprintf("Target %s is no longer broken", ev.Target)
		lines = appendBreakageClosedLines(lines, p.BreakageClosed)
	case EventTargetPaused:
		first = fmt.Sprintf("Target %s paused", ev.Target)
		lines = appendPauseLines(lines, p.Paused.Reason, p.Paused.RequestedBy)
	case EventTargetResumed:
		first = fmt.Sprintf("Target %s resumed", ev.Target)
		lines = appendPauseLines(lines, p.Resumed.Reason, p.Resumed.RequestedBy)
	case EventTargetChangedExternally:
		first = fmt.Sprintf("Target %s changed outside the merge train", ev.Target)
		lines = appendChangeLines(lines, p.ChangedExternally)
	case EventTargetMissing:
		first = fmt.Sprintf("Target %s no longer exists", ev.Target)
		lines = appendMissingLines(lines, p.Missing)
	case EventTargetCapacityAvailable:
		first = fmt.Sprintf("Target %s has free capacity again", ev.Target)
		lines = append(lines, fmt.Sprintf("Open segments: %d of %d",
			p.CapacityAvailable.Open, p.CapacityAvailable.Capacity))
	case EventSubmitWindowGranted:
		first = fmt.Sprintf("Submit window on %s granted", ev.Target)
		lines = appendGrantedLines(lines, p.Granted)
	default:
		panic(fmt.Sprintf("recipients: unknown notification event %q", event))
	}
	if len(lines) == 0 {
		return first
	}
	return first + "\n" + strings.Join(lines, "\n")
}

func segmentVoidedFirstLine(ev train.SourceEvent, reason string) string {
	if reason == "" {
		return fmt.Sprintf("Segment %d on %s voided", ev.SegmentID, ev.Target)
	}
	return fmt.Sprintf("Segment %d on %s voided: %s", ev.SegmentID, ev.Target, reason)
}

func appendSegmentLines(lines []string, ev train.SourceEvent, f Facts) []string {
	for i := range f.Units {
		lines = append(lines, "Unit: "+describeItem(&f.Units[i], f.Project))
	}
	if ev.SegmentBranch != "" {
		lines = append(lines, "Branch: "+singleLine(ev.SegmentBranch))
	}
	if ev.SegmentHead != "" {
		lines = append(lines, "Head "+shortCommit(ev.SegmentHead))
	}
	return lines
}

func appendBreakageOpenedLines(lines []string, p *train.TargetBreakageOpenedPayload) []string {
	var failing []string
	for _, check := range p.Failing {
		if check.Check != "" {
			failing = append(failing, singleLine(check.Check))
		}
	}
	if len(failing) > 0 {
		lines = append(lines, "Failing: "+strings.Join(failing, ", "))
	}
	if p.LastPassed != "" {
		lines = append(lines, "Last passed "+shortCommit(p.LastPassed))
	}
	return lines
}

func appendBreakageClosedLines(lines []string, p *train.TargetBreakageClosedPayload) []string {
	fixed := p.FixedBy
	switch {
	case fixed.SegmentID != 0:
		line := fmt.Sprintf("Fixed by segment %d", fixed.SegmentID)
		if fixed.Head != "" {
			line += ", head " + shortCommit(fixed.Head)
		}
		return append(lines, line)
	case fixed.Head != "":
		return append(lines, "Fixed externally, head "+shortCommit(fixed.Head))
	default:
		return lines
	}
}

func appendPauseLines(lines []string, reason, requestedBy string) []string {
	if reason != "" {
		lines = append(lines, "Reason: "+reason)
	}
	if requestedBy != "" {
		lines = append(lines, "Requested by: "+requestedBy)
	}
	return lines
}

func appendChangeLines(lines []string, p *train.TargetChangedExternallyPayload) []string {
	if p.PreviousHead != "" && p.NewHead != "" {
		lines = append(lines, fmt.Sprintf("From %s to %s",
			shortCommit(p.PreviousHead), shortCommit(p.NewHead)))
	}
	return appendVoidedSegments(lines, p.VoidedSegments)
}

func appendMissingLines(lines []string, p *train.TargetMissingPayload) []string {
	if p.LastHead != "" {
		lines = append(lines, "Last head "+shortCommit(p.LastHead))
	}
	return appendVoidedSegments(lines, p.VoidedSegments)
}

func appendVoidedSegments(lines []string, ids []int64) []string {
	if len(ids) == 0 {
		return lines
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return append(lines, "Voided segments: "+strings.Join(parts, ", "))
}

func appendGrantedLines(lines []string, p *train.SubmitWindowGrantedPayload) []string {
	if p.Tag != "" {
		lines = append(lines, "Tag: "+p.Tag)
	}
	lines = append(lines, "Next base "+shortCommit(p.NextBase))
	return append(lines, "Expires at "+clock.Local(p.ExpiresAt).Format(time.RFC3339))
}
