package apperr

import (
	"context"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
)

// ModuleName is the module name in the speed registry.
const ModuleName = "apperr"

// Module returns the apperr module descriptor providing the HTTP error responder and failure grader.
func Module() core.Module {
	return core.Module{
		Name: ModuleName,
		Provides: []core.Provision{
			{Token: (*speedhttp.ErrorResponder)(nil)},
			{Token: (*speedhttp.FailureGrader)(nil)},
		},
		New: func(context.Context, *core.Registry) (any, error) {
			return Responder{}, nil
		},
	}
}
