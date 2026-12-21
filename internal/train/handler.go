package train

import (
	"context"
	"errors"

	"github.com/wangzw/devflow/internal/problem"
)

// projectResolver resolves a request project to the train Service scoped to
// that project. *Manager is the production implementation.
type projectResolver interface {
	Resolve(ctx context.Context, project string) (*Service, error)
}

// operationHandler resolves a request's project before a typed operation runs
// against the resolved project's Service.
type operationHandler struct {
	resolver projectResolver
}

func newOperationHandler(resolver projectResolver) operationHandler {
	return operationHandler{resolver: resolver}
}

func (h operationHandler) resolve(ctx context.Context, project string) (*Service, error) {
	if h.resolver == nil {
		return nil, newInternalProblem(nil, errors.New("train: project resolver is nil"))
	}
	svc, err := h.resolver.Resolve(ctx, project)
	if err != nil {
		var perr *problem.Error
		if errors.As(err, &perr) && perr != nil {
			return nil, perr
		}
		return nil, newInternalProblem(nil, err)
	}
	if svc == nil {
		return nil, newInternalProblem(nil, errors.New("train: resolved service is nil"))
	}
	return svc, nil
}

// resolveShared resolves a request project and reports failures in the shared
// apperr contract used by Pause and Resume.
func (h operationHandler) resolveShared(ctx context.Context, project string) (*Service, error) {
	svc, err := h.resolve(ctx, project)
	if err != nil {
		return nil, sharedErrorFrom(err)
	}
	return svc, nil
}

func withResolvedService[Out any](
	ctx context.Context,
	handler operationHandler,
	project string,
	call func(*Service) (Out, error),
) (Out, error) {
	var zero Out
	svc, err := handler.resolve(ctx, project)
	if err != nil {
		return zero, err
	}
	return call(svc)
}

func withResolvedServiceShared[Out any](
	ctx context.Context,
	handler operationHandler,
	project string,
	call func(*Service) (Out, error),
) (Out, error) {
	var zero Out
	svc, err := handler.resolveShared(ctx, project)
	if err != nil {
		return zero, err
	}
	return call(svc)
}
