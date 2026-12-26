package train

import (
	"sort"
	"time"

	"gorm.io/gorm"
)

type submitWindowState string

const (
	submitWindowWaiting submitWindowState = "waiting"
	submitWindowHeld    submitWindowState = "held"
	submitWindowEnded   submitWindowState = "ended"
)

type submitWindowEndReason string

const (
	submitWindowEndReasonSubmitted submitWindowEndReason = "submitted"
	submitWindowEndReasonReleased  submitWindowEndReason = "released"
	submitWindowEndReasonExpired   submitWindowEndReason = "expired"
)

type submitWindowRow struct {
	ID          int64      `gorm:"column:id;primaryKey;autoIncrement"`
	Repo        string     `gorm:"column:repo"`
	Target      string     `gorm:"column:target"`
	SessionID   int64      `gorm:"column:session_id"`
	Tag         string     `gorm:"column:tag"`
	RequestedBy string     `gorm:"column:requested_by"`
	Segments    int        `gorm:"column:segments"`
	Submitted   int        `gorm:"column:submitted"`
	State       string     `gorm:"column:state"`
	EndReason   *string    `gorm:"column:end_reason"`
	ClaimedAt   time.Time  `gorm:"column:claimed_at"`
	GrantedAt   *time.Time `gorm:"column:granted_at"`
	ExpiresAt   *time.Time `gorm:"column:expires_at"`
	EndedAt     *time.Time `gorm:"column:ended_at"`
	SegmentID   *int64     `gorm:"column:segment_id"`
}

// TableName returns the train_submit_windows table name.
func (submitWindowRow) TableName() string { return "train_submit_windows" }

func canonicalSubmitWindow(row submitWindowRow) submitWindowRow {
	row.ClaimedAt = utcTime(row.ClaimedAt)
	row.GrantedAt = utcTimePtr(row.GrantedAt)
	row.ExpiresAt = utcTimePtr(row.ExpiresAt)
	row.EndedAt = utcTimePtr(row.EndedAt)
	return row
}

func (s *store) openSubmitWindows(tx *gorm.DB, repo, target string) ([]submitWindowRow, error) {
	if err := requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []submitWindowRow
	if err := s.handle(tx).Table("train_submit_windows").
		Where("repo = ? AND target = ? AND state IN ?", repo, target, []string{string(submitWindowHeld), string(submitWindowWaiting)}).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i] = canonicalSubmitWindow(rows[i])
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].State != rows[j].State {
			return rows[i].State == string(submitWindowHeld)
		}
		if rows[i].State == string(submitWindowWaiting) && !rows[i].ClaimedAt.Equal(rows[j].ClaimedAt) {
			return rows[i].ClaimedAt.Before(rows[j].ClaimedAt)
		}
		return rows[i].ID < rows[j].ID
	})
	return rows, nil
}
