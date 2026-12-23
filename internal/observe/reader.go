package observe

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/train"
)

// trainReader reads one project's train state by project name.
type trainReader interface {
	StatusWithCursor(ctx context.Context, project, target string) (train.StatusResponse, int64, error)
	Config(ctx context.Context, project string) (train.ConfigResponse, error)
	Report(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, error)
	ReportWithAggregate(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error)
	ReadEvents(ctx context.Context, project string, q train.EventsQuery) (train.EventsPage, error)
}

type trainServiceOps interface {
	StatusWithCursor(ctx context.Context, in train.StatusRequest) (train.StatusResponse, int64, error)
	Config(ctx context.Context) (train.ConfigResponse, error)
	Report(ctx context.Context, in train.ReportRequest) (train.ReportResponse, error)
	ReportWithAggregate(ctx context.Context, in train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error)
	ReadEvents(ctx context.Context, q train.EventsQuery) (train.EventsPage, error)
}

type managerTrainReader struct {
	manager train.ManagerService
	opsFor  func(*train.Service) trainServiceOps
}

var _ trainReader = (*managerTrainReader)(nil)

func newManagerTrainReader(manager train.ManagerService) *managerTrainReader {
	return &managerTrainReader{manager: manager}
}

func (r *managerTrainReader) serviceOps(svc *train.Service) trainServiceOps {
	if r.opsFor != nil {
		return r.opsFor(svc)
	}
	return svc
}

func (r *managerTrainReader) resolve(ctx context.Context, project string) (trainServiceOps, *apperr.Error) {
	if r == nil || r.manager == nil {
		return nil, errInternal(errors.New("observe: train manager is unavailable"))
	}
	svc, err := r.manager.Resolve(ctx, project)
	if err != nil {
		mapped := mapCallError(ctx, err, mapResolveError)
		return nil, mapped
	}
	if svc == nil {
		return nil, errInternal(errors.New("observe: resolved train service is nil"))
	}
	ops := r.serviceOps(svc)
	if ops == nil {
		return nil, errInternal(errors.New("observe: resolved train operations are nil"))
	}
	return ops, nil
}

func (r *managerTrainReader) StatusWithCursor(ctx context.Context, project, target string) (train.StatusResponse, int64, error) {
	ops, mapErr := r.resolve(ctx, project)
	if mapErr != nil {
		return train.StatusResponse{}, 0, mapErr
	}
	out, cursor, err := ops.StatusWithCursor(ctx, train.StatusRequest{Target: target})
	if err != nil {
		return train.StatusResponse{}, 0, mapCallError(ctx, err, mapReadError)
	}
	return out, cursor, nil
}

func (r *managerTrainReader) Config(ctx context.Context, project string) (train.ConfigResponse, error) {
	ops, mapErr := r.resolve(ctx, project)
	if mapErr != nil {
		return train.ConfigResponse{}, mapErr
	}
	out, err := ops.Config(ctx)
	if err != nil {
		return train.ConfigResponse{}, mapCallError(ctx, err, mapReadError)
	}
	return out, nil
}

func (r *managerTrainReader) Report(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, error) {
	ops, mapErr := r.resolve(ctx, project)
	if mapErr != nil {
		return train.ReportResponse{}, mapErr
	}
	in.Project = ""
	out, err := ops.Report(ctx, in)
	if err != nil {
		return train.ReportResponse{}, mapCallError(ctx, err, mapReadError)
	}
	return out, nil
}

func (r *managerTrainReader) ReportWithAggregate(ctx context.Context, project string, in train.ReportRequest) (train.ReportResponse, train.ReportAggregate, error) {
	ops, mapErr := r.resolve(ctx, project)
	if mapErr != nil {
		return train.ReportResponse{}, train.ReportAggregate{}, mapErr
	}
	in.Project = ""
	out, aggregate, err := ops.ReportWithAggregate(ctx, in)
	if err != nil {
		return train.ReportResponse{}, train.ReportAggregate{}, mapCallError(ctx, err, mapReadError)
	}
	return out, aggregate, nil
}

func (r *managerTrainReader) ReadEvents(ctx context.Context, project string, q train.EventsQuery) (train.EventsPage, error) {
	ops, mapErr := r.resolve(ctx, project)
	if mapErr != nil {
		return train.EventsPage{}, mapErr
	}
	out, err := ops.ReadEvents(ctx, q)
	if err != nil {
		return train.EventsPage{}, mapCallError(ctx, err, mapReadError)
	}
	return out, nil
}

// projectLister lists the registered projects for metrics collection.
type projectLister interface {
	List(ctx context.Context) ([]external.Project, error)
}

type externalProjectLister struct {
	ext external.Service
	db  speeddb.Database
}

var _ projectLister = (*externalProjectLister)(nil)

func newProjectLister(ext external.Service, database speeddb.Database) *externalProjectLister {
	return &externalProjectLister{ext: ext, db: database}
}

type projectListSourceError struct {
	err error
}

func (e *projectListSourceError) Error() string { return e.err.Error() }
func (e *projectListSourceError) Unwrap() error { return e.err }

func (l *externalProjectLister) List(ctx context.Context) ([]external.Project, error) {
	if l == nil || l.ext == nil || l.db == nil || l.db.DB() == nil {
		return nil, errInternal(errors.New("observe: project list is unavailable"))
	}
	var projects []external.Project
	err := dbtx.Read(ctx, l.db.DB(), func(tx *gorm.DB) error {
		listed, err := l.ext.List(tx)
		if err != nil {
			return &projectListSourceError{err: err}
		}
		projects = listed
		return nil
	})
	if err != nil {
		var sourceErr *projectListSourceError
		if errors.As(err, &sourceErr) && sourceErr != nil {
			mapped := mapCallError(ctx, sourceErr.err, mapReadError)
			if mapped.Code == apperr.Internal {
				return nil, &apperr.Error{
					Code:   apperr.ExternalUnavailable,
					Detail: "listing registered projects is unavailable",
				}
			}
			return nil, mapped
		}
		return nil, mapCallError(ctx, err, mapReadError)
	}
	sorted := make([]external.Project, len(projects))
	copy(sorted, projects)
	slices.SortStableFunc(sorted, func(a, b external.Project) int {
		if result := strings.Compare(a.Name, b.Name); result != 0 {
			return result
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return sorted, nil
}

// registeredProjectResolver resolves a project name to its registered canonical
// name for observe metric labels.
type registeredProjectResolver interface {
	Resolve(ctx context.Context, name string) (string, error)
}

type externalProjectResolver struct {
	ext external.Service
	db  speeddb.Database
}

var _ registeredProjectResolver = (*externalProjectResolver)(nil)

func newProjectResolver(ext external.Service, database speeddb.Database) *externalProjectResolver {
	return &externalProjectResolver{ext: ext, db: database}
}

type projectResolveSourceError struct {
	err error
}

func (e *projectResolveSourceError) Error() string { return e.err.Error() }
func (e *projectResolveSourceError) Unwrap() error { return e.err }

func (r *externalProjectResolver) Resolve(ctx context.Context, name string) (string, error) {
	if r == nil || r.ext == nil || r.db == nil || r.db.DB() == nil {
		return "", errInternal(errors.New("observe: project lookup is unavailable"))
	}
	if !metrics.ValidProject(name) {
		return "", apperr.New(apperr.UnknownProject, "project is not registered")
	}
	var canonical string
	err := dbtx.Read(ctx, r.db.DB(), func(tx *gorm.DB) error {
		project, err := r.ext.Find(tx, name)
		if err != nil {
			return &projectResolveSourceError{err: err}
		}
		canonical = project.Name
		return nil
	})
	if err != nil {
		var sourceErr *projectResolveSourceError
		if errors.As(err, &sourceErr) && sourceErr != nil {
			mapped := mapCallError(ctx, sourceErr.err, mapReadError)
			if mapped == nil {
				return "", errInternal(errors.New("observe: project lookup failed"))
			}
			if mapped.Code == apperr.Internal {
				return "", &apperr.Error{
					Code:   apperr.ExternalUnavailable,
					Detail: "resolving registered project is unavailable",
				}
			}
			return "", mapped
		}
		return "", mapCallError(ctx, err, mapReadError)
	}
	if !metrics.ValidProject(canonical) {
		return "", errInternal(errors.New("observe: registered project name is invalid"))
	}
	return canonical, nil
}
