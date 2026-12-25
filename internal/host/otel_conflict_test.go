package host

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
)

// TestStartOtelRouteConflict checks that a conflicting route registration on
// the otel endpoint fails startup with speed's route conflict error.
func TestStartOtelRouteConflict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conflict := core.Module{
		Name:     "host-test-otel-route-conflict",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			endpoint, err := router.Endpoint(endpointOtelName)
			if err != nil {
				return err
			}
			endpoint.Route(http.MethodPost, "/otel/v1/logs", func(c *gin.Context) {})
			endpoint.Route(http.MethodPost, "/otel/v1/logs", func(c *gin.Context) {})
			return nil
		},
	}
	_, err := startTestTry(t, context.Background(), startTestOptions(dir, startTestConfig(dir), func(Config) []core.Module {
		return []core.Module{conflict}
	}))
	if err == nil {
		t.Fatal("Start accepted conflicting routes on the otel endpoint")
	}
	if !errors.Is(err, speedhttp.ErrRouteConflict) {
		t.Fatalf("Start error = %v, want an error wrapping speedhttp.ErrRouteConflict", err)
	}
	var startErr *StartError
	if !errors.As(err, &startErr) || startErr.Kind != StartModule {
		t.Fatalf("Start error = %#v, want StartError with kind %s", err, StartModule)
	}
}
