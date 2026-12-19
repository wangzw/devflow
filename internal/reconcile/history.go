package reconcile

import (
	"cmp"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

// History returns anomalies raised or still present in [from, to), ordered by
// RaisedAt then ID.
func (s *service) History(tx *gorm.DB, project external.ProjectID, from, to time.Time) ([]AnomalyRecord, error) {
	var rows []anomalyRow
	if err := tx.Model(&anomalyRow{}).
		Where("project_id = ? AND raised_at IS NOT NULL", project).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]AnomalyRecord, 0, len(rows))
	for _, row := range rows {
		if row.RaisedAt == nil || !row.RaisedAt.Before(to) {
			continue
		}
		if row.ClearedAt != nil && row.ClearedAt.Before(from) {
			continue
		}
		recipients := []session.SessionID{}
		if row.RaisedTo != nil && *row.RaisedTo != "" {
			decoded, err := decodeRaisedTo(*row.RaisedTo)
			if err != nil {
				return nil, err
			}
			recipients = decoded
		}
		var item *ledger.ItemID
		if row.ItemID != nil {
			id := ledger.ItemID(*row.ItemID)
			item = &id
		}
		record := AnomalyRecord{
			ID:         row.ID,
			Kind:       row.Kind,
			Item:       item,
			Text:       row.Text,
			Recipients: recipients,
			RaisedAt:   *row.RaisedAt,
		}
		if row.DismissedAt != nil {
			record.DismissedAt = *row.DismissedAt
		}
		if row.ClearedAt != nil {
			record.ClearedAt = *row.ClearedAt
		}
		if row.DismissReason != nil {
			record.DismissReason = *row.DismissReason
		}
		if row.DismissDecision != nil {
			record.DismissDecision = *row.DismissDecision
		}
		out = append(out, record)
	}
	slices.SortFunc(out, func(a, b AnomalyRecord) int {
		if c := a.RaisedAt.Compare(b.RaisedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Gaps returns stored service outages overlapping [from, to), ordered by start
// then ID. An ongoing outage is not synthesized.
func (s *service) Gaps(tx *gorm.DB, from, to time.Time) ([]ledger.Span, error) {
	var rows []gapRow
	if err := tx.Model(&gapRow{}).Find(&rows).Error; err != nil {
		return nil, err
	}
	matching := make([]gapRow, 0, len(rows))
	for _, row := range rows {
		if !row.From.Before(to) || !row.To.After(from) {
			continue
		}
		matching = append(matching, row)
	}
	slices.SortFunc(matching, func(a, b gapRow) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	out := make([]ledger.Span, 0, len(matching))
	for _, row := range matching {
		out = append(out, row.span())
	}
	return out, nil
}
