package ledger

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func noAfterCommit() {}

func (s *service) RaiseSessionQuestion(tx *gorm.DB, q SessionQuestion) (PendingID, func(), error) {
	if q.Session == 0 {
		return 0, noAfterCommit, apperr.New(apperr.InvalidArgument, "session question requires a session")
	}
	if q.Project == 0 {
		return 0, noAfterCommit, apperr.New(apperr.InvalidArgument, "session question requires a project")
	}
	if strings.TrimSpace(q.Question) == "" {
		return 0, noAfterCommit, apperr.New(apperr.InvalidArgument, "session question cannot be empty")
	}
	if strings.TrimSpace(q.Context) == "" {
		return 0, noAfterCommit, apperr.New(apperr.InvalidArgument, "session question context cannot be empty")
	}
	for i, option := range q.Options {
		if strings.TrimSpace(option) == "" {
			return 0, noAfterCommit, apperr.New(apperr.InvalidArgument, "session question %s cannot be empty", pendingOptionPrefix(i))
		}
	}

	var open []pendingRow
	if err := tx.Select("id").Where("session_id = ? AND resolved_at IS NULL", q.Session).
		Order("id ASC").Limit(1).Find(&open).Error; err != nil {
		return 0, noAfterCommit, fmt.Errorf("ledger: finding open question about session %d: %w", q.Session, err)
	}
	if len(open) > 0 {
		return open[0].ID, noAfterCommit, nil
	}

	encoded, err := encodePendingOptions(q.Options)
	if err != nil {
		return 0, noAfterCommit, err
	}
	w := &writer{s: s, tx: tx, at: s.clock.Now()}
	asked := q.Session
	row := pendingRow{
		ProjectID: q.Project,
		Kind:      PendingDecision,
		Question:  q.Question,
		Context:   q.Context,
		Options:   encoded,
		RaisedAt:  w.at,
		SessionID: &asked,
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, noAfterCommit, fmt.Errorf("ledger: creating question about session %d: %w", q.Session, err)
	}
	if err := w.note(Change{
		Project: q.Project,
		Kind:    ChangePendingRaised,
		Ref:     int64(row.ID),
	}); err != nil {
		return 0, noAfterCommit, err
	}
	return row.ID, s.wakeSubscribers, nil
}

func (s *service) ResolveSessionQuestion(tx *gorm.DB, id PendingID, resolution string) (func(), error) {
	if strings.TrimSpace(resolution) == "" {
		return noAfterCommit, apperr.New(apperr.InvalidArgument, "session question resolution cannot be empty")
	}
	var rows []pendingRow
	if err := tx.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		return noAfterCommit, fmt.Errorf("ledger: loading pending item %d: %w", id, err)
	}
	if len(rows) == 0 {
		return noAfterCommit, apperr.New(apperr.NotFound, "pending item %d does not exist", id)
	}
	row := rows[0]
	if row.SessionID == nil {
		return noAfterCommit, apperr.New(apperr.InvalidArgument, "pending item %d is not a service question about a session", id)
	}
	if row.ResolvedAt != nil {
		return noAfterCommit, nil
	}

	w := &writer{s: s, tx: tx, at: s.clock.Now()}
	updates := map[string]any{
		"resolution":  resolution,
		"resolved_at": w.at,
	}
	if err := tx.Model(&pendingRow{}).Where("id = ?", row.ID).Updates(updates).Error; err != nil {
		return noAfterCommit, fmt.Errorf("ledger: resolving question %d: %w", row.ID, err)
	}
	if err := w.note(Change{
		Project: row.ProjectID,
		Kind:    ChangePendingResolved,
		Ref:     int64(row.ID),
	}); err != nil {
		return noAfterCommit, err
	}
	return s.wakeSubscribers, nil
}
