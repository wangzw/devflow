package reconcile

import (
	"cmp"
	"slices"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type recipientKey struct {
	project external.ProjectID
	item    ledger.ItemID
	tell    string
	kind    Kind
	key     string
}

// Current returns the current anomalies ordered by Since, then ID, with
// recipients derived from the items' current owners and assignees. When item
// is non-nil it returns only that item's anomalies and ignores projects;
// otherwise it returns the anomalies of projects and an empty slice when
// projects is empty.
func (s *service) Current(tx *gorm.DB, projects []external.ProjectID, item *ledger.ItemID) ([]Anomaly, error) {
	if item == nil && len(projects) == 0 {
		return []Anomaly{}, nil
	}

	query := tx.Model(&anomalyRow{}).
		Where("raised_at IS NOT NULL AND dismissed_at IS NULL AND cleared_at IS NULL")
	if item != nil {
		query = query.Where("item_id = ?", int64(*item))
	} else {
		query = query.Where("project_id IN ?", projects)
	}

	var rows []anomalyRow
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b anomalyRow) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	cache := make(map[recipientKey][]session.SessionID)
	events := make(map[ledger.ItemID][]ledger.EventRecord)
	waits := make(map[external.ProjectID][]ledger.Wait)
	out := make([]Anomaly, 0, len(rows))
	for _, row := range rows {
		itemID := row.itemID()
		key := recipientKey{project: row.ProjectID, item: itemID, tell: row.Tell, kind: row.Kind, key: row.Key}
		recips, ok := cache[key]
		if !ok {
			tell, err := decodeTell(row.Tell)
			if err != nil {
				return nil, err
			}
			recips, err = s.recipientsForRow(tx, row, tell, events, waits)
			if err != nil {
				return nil, err
			}
			cache[key] = recips
		}
		anomaly := row.anomaly()
		anomaly.Recipients = slices.Clone(recips)
		out = append(out, anomaly)
	}
	return out, nil
}
