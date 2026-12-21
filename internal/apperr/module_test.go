package apperr_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestModuleDescriptor checks the module name and its single non-exclusive ErrorResponder provision.
func TestModuleDescriptor(t *testing.T) {
	t.Parallel()

	if apperr.ModuleName != "apperr" {
		t.Errorf("ModuleName = %q, want %q", apperr.ModuleName, "apperr")
	}
	module := apperr.Module()
	if module.Name != apperr.ModuleName {
		t.Errorf("Module().Name = %q, want %q", module.Name, apperr.ModuleName)
	}
	if len(module.Provides) != 1 {
		t.Fatalf("Module().Provides has %d entries, want 1", len(module.Provides))
	}
	provision := module.Provides[0]
	if reflect.TypeOf(provision.Token) != reflect.TypeOf((*speedhttp.ErrorResponder)(nil)) {
		t.Errorf("Provides token type = %T, want *http.ErrorResponder", provision.Token)
	}
	if !reflect.ValueOf(provision.Token).IsNil() {
		t.Errorf("Provides token = %v, want a typed nil pointer token", provision.Token)
	}
	if provision.Exclusive {
		t.Error("Provides token is exclusive, want non-exclusive")
	}
}

// TestModuleNewResolvesResponder checks that a core.New registry drives Module to New and resolves a working Responder.
func TestModuleNewResolvesResponder(t *testing.T) {
	t.Parallel()

	reg := core.New()
	reg.Register(apperr.Module())

	driven := false
	err := reg.Drive(context.Background(), core.Drive{
		Depth:        core.StageNew,
		Participants: []string{apperr.ModuleName},
		Action: func(_ context.Context, reg *core.Registry) error {
			driven = true
			responder, err := core.Resolve[speedhttp.ErrorResponder](reg)
			if err != nil {
				return fmt.Errorf("resolving ErrorResponder: %w", err)
			}
			value, ok := responder.(apperr.Responder)
			if !ok {
				return fmt.Errorf("resolved instance is %T, want apperr.Responder", responder)
			}
			if value != (apperr.Responder{}) {
				return fmt.Errorf("resolved instance is %+v, want zero Responder", value)
			}
			recorder := httptest.NewRecorder()
			value.RespondError(recorder, httptest.NewRequest(http.MethodGet, "/things", nil), speedhttp.Problem{Status: http.StatusNotFound})
			if recorder.Code != http.StatusNotFound {
				return fmt.Errorf("resolved responder wrote status %d, want %d", recorder.Code, http.StatusNotFound)
			}
			conflict := &apperr.Error{
				Code:       apperr.Conflict,
				Extensions: apperr.Extensions{"next_base": "abc123"},
				Headers:    map[string]string{"Retry-After": "3"},
			}
			conflictRecorder := httptest.NewRecorder()
			value.RespondError(conflictRecorder, httptest.NewRequest(http.MethodGet, "/things", nil), conflict.Problem())
			if conflictRecorder.Code != http.StatusConflict {
				return fmt.Errorf("resolved responder wrote status %d, want %d", conflictRecorder.Code, http.StatusConflict)
			}
			if got := conflictRecorder.Header().Get("Retry-After"); got != "3" {
				return fmt.Errorf("Retry-After = %q, want 3", got)
			}
			if got := conflictRecorder.Header().Get("Content-Type"); got != "application/problem+json" {
				return fmt.Errorf("Content-Type = %q, want application/problem+json", got)
			}
			if !strings.Contains(conflictRecorder.Body.String(), `"next_base":"abc123"`) {
				return fmt.Errorf("body %s does not carry the problem extension", conflictRecorder.Body.String())
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("drive failed: %v", err)
	}
	if !driven {
		t.Fatal("drive did not reach Action")
	}
}
