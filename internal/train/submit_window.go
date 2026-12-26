package train

import (
	"fmt"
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

func (s *store) heldSubmitWindow(tx *gorm.DB, repo, target string) (*submitWindowRow, error) {
	if err := requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []submitWindowRow
	if err := s.handle(tx).Table("train_submit_windows").
		Where("repo = ? AND target = ? AND state = ?", repo, target, string(submitWindowHeld)).
		Order("id ASC").
		Limit(1).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	row := canonicalSubmitWindow(rows[0])
	return &row, nil
}

func submitWindowNullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func (s *store) insertSubmitWindow(tx *gorm.DB, row *submitWindowRow) error {
	if err := requireRepo(row.Repo); err != nil {
		return err
	}
	*row = canonicalSubmitWindow(*row)
	return s.handle(tx).Table("train_submit_windows").Create(row).Error
}

func (s *store) updateSubmitWindow(tx *gorm.DB, row submitWindowRow) error {
	if err := requireRepo(row.Repo); err != nil {
		return err
	}
	row = canonicalSubmitWindow(row)
	updates := map[string]any{
		"tag":          row.Tag,
		"requested_by": row.RequestedBy,
		"segments":     row.Segments,
		"submitted":    row.Submitted,
		"state":        row.State,
		"end_reason":   submitWindowNullableString(row.EndReason),
		"claimed_at":   row.ClaimedAt,
		"granted_at":   timeValue(row.GrantedAt),
		"expires_at":   timeValue(row.ExpiresAt),
		"ended_at":     timeValue(row.EndedAt),
		"segment_id":   int64Value(row.SegmentID),
	}
	res := s.handle(tx).Table("train_submit_windows").
		Where("repo = ? AND id = ?", row.Repo, row.ID).
		Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("update submit window %d: %w", row.ID, gorm.ErrRecordNotFound)
	}
	return nil
}

func (s *Service) handOverSubmitWindowTx(tx *gorm.DB, b *eventBatch, repo, target string, now time.Time, timeout time.Duration) error {
	open, err := s.store.openSubmitWindows(tx, repo, target)
	if err != nil {
		return err
	}
	var next *submitWindowRow
	for i := range open {
		if open[i].State == string(submitWindowWaiting) {
			next = &open[i]
			break
		}
	}
	if next == nil {
		return nil
	}
	targetInfo, found, err := s.store.targetByKey(tx, repo, target)
	if err != nil {
		return err
	}
	if !found || targetInfo.InvalidAt != nil {
		return newNotFoundProblem("target not found", "target is not registered or is invalid")
	}
	openSegments, err := s.store.openSegments(tx, repo, target)
	if err != nil {
		return err
	}
	now = now.UTC()
	expiresAt := now.Add(timeout)
	next.State = string(submitWindowHeld)
	next.GrantedAt = &now
	next.ExpiresAt = &expiresAt
	if err := s.store.updateSubmitWindow(tx, *next); err != nil {
		return err
	}
	if b != nil {
		b.Add(EventDraft{
			Type: eventTypeSubmitWindowGranted,
			At:   now,
			Payload: SubmitWindowGrantedPayload{
				Target:        target,
				SchemaVersion: storeEventSchemaVersion,
				WindowID:      next.ID,
				Tag:           next.Tag,
				RequestedBy:   next.RequestedBy,
				NextBase:      nextBaseFor(targetInfo, openSegments),
				ExpiresAt:     expiresAt,
				Queued:        true,
			},
		})
	}
	return nil
}

func (s *Service) endSubmitWindowTx(tx *gorm.DB, b *eventBatch, row submitWindowRow, reason submitWindowEndReason, now time.Time, timeout time.Duration) error {
	wasHeld := row.State == string(submitWindowHeld)
	now = now.UTC()
	reasonValue := string(reason)
	row.State = string(submitWindowEnded)
	row.EndReason = &reasonValue
	row.EndedAt = &now
	if err := s.store.updateSubmitWindow(tx, row); err != nil {
		return err
	}
	if b != nil {
		b.Add(EventDraft{
			Type: eventTypeSubmitWindowEnded,
			At:   now,
			Payload: SubmitWindowEndedPayload{
				Target:             row.Target,
				SchemaVersion:      storeEventSchemaVersion,
				WindowID:           row.ID,
				Tag:                row.Tag,
				RequestedBy:        row.RequestedBy,
				EndReason:          reasonValue,
				Segments:           row.Segments,
				Submitted:          row.Submitted,
				SubmittedSegmentID: row.SegmentID,
			},
		})
	}
	if wasHeld {
		return s.handOverSubmitWindowTx(tx, b, row.Repo, row.Target, now, timeout)
	}
	return nil
}
