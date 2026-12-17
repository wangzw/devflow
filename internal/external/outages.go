package external

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func (m *module) Outages(_ *gorm.DB, _ ProjectID, _ time.Time) ([]Outage, error) {
	return nil, apperr.New(apperr.Internal, "Outages 还没有实现")
}
