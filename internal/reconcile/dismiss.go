package reconcile

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type dismissGroupKey struct {
	project external.ProjectID
	item    ledger.ItemID
}

func (s *service) dismiss(tx *gorm.DB, by session.SessionID, ids []AnomalyID, reason string, now time.Time) (dismissed, gone []AnomalyID, err error) {
	unique := make([]AnomalyID, 0, len(ids))
	seen := make(map[AnomalyID]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	var missing []string
	if len(ids) == 0 {
		missing = append(missing, "ids")
	}
	if strings.TrimSpace(reason) == "" {
		missing = append(missing, "reason")
	}
	if len(missing) > 0 {
		return nil, nil, apperr.New(apperr.InvalidArgument, "missing %s", strings.Join(missing, ", "))
	}

	rawIDs := make([]int64, len(unique))
	for i, id := range unique {
		rawIDs[i] = int64(id)
	}
	var rows []anomalyRow
	if err := tx.Where("id IN ?", rawIDs).Order("id").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	byID := make(map[AnomalyID]anomalyRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}

	var notFound []string
	for _, id := range unique {
		row, ok := byID[id]
		if !ok || row.RaisedAt == nil {
			notFound = append(notFound, strconv.FormatInt(int64(id), 10))
		}
	}
	if len(notFound) > 0 {
		return nil, nil, apperr.New(apperr.NotFound, "unknown anomaly IDs: %s", strings.Join(notFound, ", "))
	}

	var notDismissible []string
	for _, id := range unique {
		row := byID[id]
		if row.Kind == KindExternalUnreadable || row.Kind == KindRulesInvalid || row.Kind == KindNotificationShelved {
			notDismissible = append(notDismissible, strconv.FormatInt(int64(id), 10))
		}
	}
	if len(notDismissible) > 0 {
		return nil, nil, apperr.New(apperr.NotDismissible, "anomaly IDs that cannot be dismissed with a reason: %s; they disappear automatically after recovery", strings.Join(notDismissible, ", "))
	}

	dismissed = make([]AnomalyID, 0, len(unique))
	gone = make([]AnomalyID, 0, len(unique))
	var live []anomalyRow
	for _, id := range unique {
		row := byID[id]
		switch {
		case row.DismissedAt != nil:
			dismissed = append(dismissed, id)
		case row.ClearedAt != nil:
			gone = append(gone, id)
		default:
			dismissed = append(dismissed, id)
			live = append(live, row)
		}
	}

	groups := make(map[dismissGroupKey][]anomalyRow)
	for _, row := range live {
		key := dismissGroupKey{project: row.ProjectID, item: row.itemID()}
		groups[key] = append(groups[key], row)
	}
	keys := make([]dismissGroupKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b dismissGroupKey) int {
		if c := cmp.Compare(a.project, b.project); c != 0 {
			return c
		}
		return cmp.Compare(a.item, b.item)
	})
	decisionIDs := make(map[dismissGroupKey]ledger.DecisionID, len(keys))
	for _, key := range keys {
		groupRows := groups[key]
		slices.SortFunc(groupRows, func(a, b anomalyRow) int {
			return cmp.Compare(a.ID, b.ID)
		})
		lines := make([]string, len(groupRows))
		for i, row := range groupRows {
			lines[i] = fmt.Sprintf("anomaly %d: %s", row.ID, row.Text)
		}
		decision := ledger.Decision{
			Project:  key.project,
			Item:     key.item,
			Question: strings.Join(lines, "\n"),
			Options:  []string{"Handle", "Do not handle"},
			Choice:   "Do not handle",
			Reason:   reason,
			Undo:     "No undo is needed after correcting it",
			By:       by,
			At:       now,
		}
		decisionID, err := s.ledger.AddDecision(tx, decision)
		if err != nil {
			return nil, nil, err
		}
		decisionIDs[key] = decisionID
	}

	for _, row := range live {
		key := dismissGroupKey{project: row.ProjectID, item: row.itemID()}
		result := tx.Model(&anomalyRow{}).
			Where("id = ?", row.ID).
			Updates(map[string]any{
				"dismissed_at":     now,
				"dismissed_basis":  row.Basis,
				"dismiss_reason":   reason,
				"dismiss_decision": int64(decisionIDs[key]),
			})
		if result.Error != nil {
			return nil, nil, result.Error
		}
		if result.RowsAffected != 1 {
			return nil, nil, errors.New("dismiss: anomaly row disappeared during update")
		}
	}
	return dismissed, gone, nil
}
