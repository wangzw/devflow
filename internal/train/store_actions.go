package train

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

func actionHelperHandle(st *store, db *gorm.DB) (*gorm.DB, error) {
	if st == nil {
		return nil, errors.New("train: store is not configured")
	}
	handle := st.handle(db)
	if handle == nil {
		return nil, errors.New("train: database is not configured")
	}
	return handle, nil
}

func listLandActions(st *store, db *gorm.DB, repo, target string) ([]actionRow, error) {
	handle, err := actionHelperHandle(st, db)
	if err != nil {
		return nil, err
	}
	if err = requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []actionRow
	err = handle.Table("train_actions").
		Where("repo = ? AND target = ? AND kind = ?", repo, target, actionKindLand).
		Order("id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func findPendingLandAction(st *store, db *gorm.DB, repo, target string, segmentID int64, head string) (*actionRow, error) {
	rows, err := listLandActions(st, db, repo, target)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].Status != string(actionPending) {
			continue
		}
		intent, err := decodeActionIntent(rows[i])
		if err != nil {
			continue
		}
		if landIntentMatches(intent, segmentID, head) {
			row := rows[i]
			return &row, nil
		}
	}
	return nil, nil
}

// findUnknownLandingSegment returns the first unlanded passed segment when a
// pending land intent for it exists.
func findUnknownLandingSegment(st *store, db *gorm.DB, repo, target string) (*segmentRow, *actionRow, error) {
	handle, err := actionHelperHandle(st, db)
	if err != nil {
		return nil, nil, err
	}
	if err = requireRepo(repo); err != nil {
		return nil, nil, err
	}
	open, err := st.openSegments(handle, repo, target)
	if err != nil {
		return nil, nil, err
	}
	if len(open) == 0 || open[0].State != "passed" {
		return nil, nil, nil
	}
	seg := open[0]
	row, err := findPendingLandAction(st, handle, repo, target, seg.ID, seg.Head)
	if err != nil {
		return nil, nil, err
	}
	if row == nil {
		return nil, nil, nil
	}
	return &seg, row, nil
}

// finishPendingLandIntentsForSegmentTx ends the pending land intents of a
// segment inside the transaction that voids it. The finished time is the
// segment end time when set, otherwise the current UTC time.
func finishPendingLandIntentsForSegmentTx(st *store, tx *gorm.DB, repo string, seg segmentRow) error {
	if tx == nil {
		return errors.New("train: missing transaction")
	}
	handle, err := actionHelperHandle(st, tx)
	if err != nil {
		return err
	}
	if err = requireRepo(repo); err != nil {
		return err
	}
	if seg.Repo != "" && seg.Repo != repo {
		return fmt.Errorf("finish pending land intents for segment %d: segment repo %q does not match %q", seg.ID, seg.Repo, repo)
	}
	var rows []actionRow
	if err = handle.Table("train_actions").
		Where("repo = ? AND target = ? AND kind = ? AND status = ?", repo, seg.Target, actionKindLand, string(actionPending)).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return err
	}
	raw, err := json.Marshal(actionResult{Error: "segment ended before landing completed", ErrorKind: "segment-ended"})
	if err != nil {
		return err
	}
	finished := utcTime(time.Now())
	if seg.Ended != nil {
		finished = utcTime(*seg.Ended)
	}
	for _, row := range rows {
		intent, err := decodeActionIntent(row)
		if err != nil {
			continue
		}
		if !landIntentMatches(intent, seg.ID, seg.Head) {
			continue
		}
		if err := handle.Table("train_actions").
			Where("id = ? AND repo = ? AND status = ?", row.ID, repo, string(actionPending)).
			Updates(map[string]any{
				"status":   string(actionFailed),
				"result":   string(raw),
				"finished": finished,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

func latestSegmentDemand(st *store, db *gorm.DB, repo string, segmentID int64) map[string]int {
	if st == nil || repo == "" {
		return nil
	}
	runs, err := st.runsForSegment(db, repo, segmentID)
	if err != nil {
		return nil
	}
	for i := len(runs) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(runs[i].DemandJSON)
		if raw == "" || raw == "{}" || raw == "null" {
			continue
		}
		var parsed map[string]int
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			continue
		}
		cleaned := make(map[string]int, len(parsed))
		for pool, demand := range parsed {
			if pool != "" && demand > 0 {
				cleaned[pool] = demand
			}
		}
		if len(cleaned) > 0 {
			return cleaned
		}
	}
	return nil
}
