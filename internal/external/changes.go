package external

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

func (m *module) Changes(_ *gorm.DB, _ int64, _ int) ([]Change, error) {
	return nil, apperr.New(apperr.Internal, "Changes 还没有实现")
}

func (m *module) Subscribe() <-chan struct{} {
	return make(chan struct{}, 1)
}

func (m *module) wake() {}
