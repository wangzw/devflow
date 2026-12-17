package external

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func (m *module) Facts(_ *gorm.DB, _ ProjectID) (Facts, error) {
	return Facts{}, apperr.New(apperr.Internal, "Facts 还没有实现")
}

func (m *module) TargetCommits(_ *gorm.DB, _ ProjectID) ([]TargetCommit, error) {
	return nil, apperr.New(apperr.Internal, "TargetCommits 还没有实现")
}

func (m *module) Outages(_ *gorm.DB, _ ProjectID, _ time.Time) ([]Outage, error) {
	return nil, apperr.New(apperr.Internal, "Outages 还没有实现")
}

func (m *module) Changes(_ *gorm.DB, _ int64, _ int) ([]Change, error) {
	return nil, apperr.New(apperr.Internal, "Changes 还没有实现")
}

func (m *module) Subscribe() <-chan struct{} {
	return make(chan struct{}, 1)
}

func (m *module) clearTarget(_ *gorm.DB, _ ProjectID) error {
	return nil
}

func (m *module) targetHead(_ *gorm.DB, _ ProjectID) (string, error) {
	return "", nil
}
