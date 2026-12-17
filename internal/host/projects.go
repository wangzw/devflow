package host

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"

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
			Detail: "登记项目的接口不接受带 Origin 请求头的请求",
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

func registerProject(projects external.Service) func(context.Context, registerProjectInput) (registerProjectOutput, error) {
	return func(ctx context.Context, in registerProjectInput) (registerProjectOutput, error) {
		if in.Path == "" {
			return registerProjectOutput{}, apperr.New(apperr.InvalidArgument, "没有提供 path")
		}
		// A relative path would resolve against the service's working directory.
		if !filepath.IsAbs(in.Path) {
			return registerProjectOutput{}, apperr.New(apperr.InvalidArgument, "path 必须是绝对路径，收到的是 %q", in.Path)
		}
		project, err := projects.Register(ctx, in.Path, in.Target)
		if err != nil {
			return registerProjectOutput{}, err
		}
		return registerProjectOutput{Name: project.Name, Target: project.Target}, nil
	}
}
