package dashboard

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

func convergenceInsertAnomaly(t *testing.T, h *testkit.Harness, projectID int64, kind, key string, itemID int64, since time.Time, text, tell string, raisedAt, clearedAt time.Time, raisedTo string) int64 {
	t.Helper()
	var itemArg any
	if itemID != 0 {
		itemArg = itemID
	}
	var clearedArg any
	if !clearedAt.IsZero() {
		clearedArg = clearedAt.UTC()
	}
	var id int64
	err := h.DB().Raw(
		`INSERT INTO anomalies (project_id, kind, "key", item_id, since, "text", tell, basis, raised_at, raised_to, cleared_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		projectID, kind, key, itemArg, since.UTC(), text, tell,
		`{"basis":"convergence fixture","tips":[]}`, raisedAt.UTC(), raisedTo, clearedArg,
	).Scan(&id).Error
	if err != nil || id == 0 {
		t.Fatalf("convergence: inserting anomaly %q: id=%d err=%v", key, id, err)
	}
	return id
}
