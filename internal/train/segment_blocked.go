package train

import (
	"strings"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github"
)

const (
	segmentBlockedByBranchProtected = "branch_protected"
	segmentBlockedDetailFallback    = "branch protection rejected the update"
)

func branchProtectedDetailMessage(ghErr *github.Error) string {
	if ghErr != nil {
		if message := strings.TrimSpace(ghErr.Message); message != "" {
			return message
		}
	}
	return segmentBlockedDetailFallback
}

func segmentBlockedByForLandResult(kind string) (string, bool) {
	switch kind {
	case "branch-protected":
		return segmentBlockedByBranchProtected, true
	default:
		return "", false
	}
}

// lastBranchProtectedBlockedByTx finds the latest ended branch-protected land
// intent for seg. Land intents that ended with transient or other errors do
// not participate. Land intents only exist while the segment is passed, so
// filtering by segment identity limits the comparison to its latest passed
// episode.
func lastBranchProtectedBlockedByTx(s *Service, tx *gorm.DB, repo, target string, seg segmentRow, excludeActionID int64) (string, bool, error) {
	rows, err := listLandActions(s.store, tx, repo, target)
	if err != nil {
		return "", false, err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.ID == excludeActionID {
			continue
		}
		if row.Status != string(actionFailed) && row.Status != string(actionDone) {
			continue
		}
		intent, err := decodeActionIntent(row)
		if err != nil {
			continue
		}
		if !landIntentMatches(intent, seg.ID, seg.Head) {
			continue
		}
		blockedBy, ok := segmentBlockedByForLandResult(storedActionResult(row.Result).ErrorKind)
		if !ok {
			continue
		}
		return blockedBy, true, nil
	}
	return "", false, nil
}

func appendSegmentBlockedIfNeededTx(s *Service, tx *gorm.DB, b *eventBatch, repo, target string, seg segmentRow, actionID int64, blockedBy, detail string, now time.Time) error {
	if b == nil {
		return nil
	}
	previous, found, err := lastBranchProtectedBlockedByTx(s, tx, repo, target, seg, actionID)
	if err != nil {
		return err
	}
	if found && previous == blockedBy {
		return nil
	}
	b.Add(EventDraft{
		Type: eventTypeSegmentBlocked,
		At:   now,
		Payload: SegmentBlockedPayload{
			Target:        target,
			SchemaVersion: storeEventSchemaVersion,
			SegmentID:     seg.ID,
			BlockedBy:     blockedBy,
			Detail:        detail,
		},
	})
	return nil
}
