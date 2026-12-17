package ledger

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

func (s *service) UnitOf(tx *gorm.DB, project external.ProjectID, commit string) (ItemID, bool, error) {
	return 0, false, notImplemented("UnitOf")
}
