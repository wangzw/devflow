package host

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const projectRoutePath = "/api/v1/projects"

type registerProjectInput struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

type registerProjectOutput struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

var registerProjectOperation = speedhttp.NewOperation[registerProjectInput, registerProjectOutput](
	"projects.register",
	http.MethodPost,
	"/projects",
	"Register a project",
	"Registers a project from an existing clone path and returns its name and target branch.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "The absolute clone path and an optional target branch.",
		Required:    true,
		Name:        "registerProjectBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "The registered project name and target branch.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
)

func registerProjectRoute(api speedhttp.Endpoint, projects external.Service) {
	api.Route(registerProjectOperation.Method, projectRoutePath,
		rejectProjectOrigin,
		registerProjectOperation.Handle(apperr.Handler(registerProject(projects))))
}

// rejectProjectOrigin runs before the typed operation because speed answers an
// undeclared failure status as 500.
func rejectProjectOrigin(c *gin.Context) {
	if hasRequestHeader(c.Request.Header, "Origin") {
		speedhttp.Fail(c, speedhttp.Problem{
			Status: http.StatusForbidden,
			Detail: "The project registration endpoint does not accept requests with an Origin header",
		})
		return
	}
	c.Next()
}

func hasRequestHeader(header http.Header, name string) bool {
	for key := range header {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

type registeredProject struct {
	project external.Project
	err     error
}

func registerProject(projects external.Service) func(context.Context, registerProjectInput) (registerProjectOutput, error) {
	return func(ctx context.Context, in registerProjectInput) (registerProjectOutput, error) {
		if in.Path == "" {
			return registerProjectOutput{}, apperr.New(apperr.InvalidArgument, "path was not provided")
		}
		// A relative path would resolve against the service's working directory.
		if !filepath.IsAbs(in.Path) {
			return registerProjectOutput{}, apperr.New(apperr.InvalidArgument, "path must be an absolute path; got %q", in.Path)
		}
		signal := speedhttp.Draining(ctx)
		if draining(signal) {
			return registerProjectOutput{}, apperr.New(apperr.Stopping, "the service is stopping")
		}
		registerCtx, cancel := context.WithCancel(ctx)
		done := make(chan registeredProject, 1)
		go func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.FromContext(ctx).Error("project registration panicked",
						"panic", recovered,
						"stack", string(debug.Stack()),
					)
					done <- registeredProject{err: fmt.Errorf("project registration panicked: %v", recovered)}
				}
			}()
			project, err := projects.Register(registerCtx, in.Path, in.Target)
			done <- registeredProject{project: project, err: err}
		}()
		output, err := awaitRegistration(ctx, signal, cancel, done)
		cancel()
		return output, err
	}
}

func awaitRegistration(
	ctx context.Context,
	signal <-chan struct{},
	cancel context.CancelFunc,
	done <-chan registeredProject,
) (registerProjectOutput, error) {
	select {
	case <-signal:
		select {
		case result := <-done:
			cancel()
			return registrationResult(result, draining(signal))
		default:
			cancel()
			return registerProjectOutput{}, apperr.New(apperr.Stopping, "the service is stopping")
		}
	case result := <-done:
		cancel()
		return registrationResult(result, draining(signal))
	case <-ctx.Done():
		cancel()
		return registerProjectOutput{}, ctx.Err()
	}
}

func registrationResult(result registeredProject, stopping bool) (registerProjectOutput, error) {
	if result.err != nil {
		if stopping && errors.Is(result.err, context.Canceled) {
			return registerProjectOutput{}, apperr.New(apperr.Stopping, "the service is stopping")
		}
		return registerProjectOutput{}, result.err
	}
	return registerProjectOutput{Name: result.project.Name, Target: result.project.Target}, nil
}

func draining(signal <-chan struct{}) bool {
	if signal == nil {
		return false
	}
	select {
	case <-signal:
		return true
	default:
		return false
	}
}
