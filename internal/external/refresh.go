package external

import (
	"context"

	"github.com/wangzw/devflow/internal/apperr"
)

func (m *module) Refresh(_ context.Context, _ ProjectID) error {
	return apperr.New(apperr.Internal, "Refresh 还没有实现")
}
