package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp/events"
)

type recordedRoute struct {
	method string
	path   string
}

type recordingEndpoint struct {
	mu     sync.Mutex
	routes []recordedRoute
}

func (e *recordingEndpoint) Route(method, path string, _ ...gin.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.routes = append(e.routes, recordedRoute{method: method, path: path})
}

func (e *recordingEndpoint) Use(speedhttp.Middleware) {}

func (e *recordingEndpoint) Accepting() bool { return false }

func (e *recordingEndpoint) recordedRoutes() []recordedRoute {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recordedRoute(nil), e.routes...)
}

type recordingRouter struct {
	api *recordingEndpoint
}

func newRecordingRouter() *recordingRouter {
	return &recordingRouter{api: &recordingEndpoint{}}
}

func (r *recordingRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	if name != apiEndpoint {
		return nil, fmt.Errorf("unknown endpoint %q", name)
	}
	return r.api, nil
}

func (r *recordingRouter) Endpoints() []string { return []string{apiEndpoint} }

type fakeEventsRegistry struct {
	mu          sync.Mutex
	registerErr error
	names       []string
	sources     map[string]events.Source
}

func (r *fakeEventsRegistry) Register(name string, source events.Source) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	if r.registerErr != nil {
		return r.registerErr
	}
	if source == nil {
		return errors.New("nil event source")
	}
	if r.sources == nil {
		r.sources = make(map[string]events.Source)
	}
	r.sources[name] = source
	return nil
}

func (r *fakeEventsRegistry) registeredNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

func (r *fakeEventsRegistry) source(name string) events.Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sources[name]
}

func newNotifyInitRegistry(t *testing.T, router *recordingRouter, registry events.Registry) *core.Registry {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-router",
		Provides: []core.Provision{{Token: (*speedhttp.Router)(nil)}},
	})
	reg.Supply(router, "test-router")
	if registry != nil {
		reg.Register(core.Module{
			Name:     "test-events-registry",
			Provides: []core.Provision{{Token: (*events.Registry)(nil)}},
		})
		reg.Supply(registry, "test-events-registry")
	}
	return reg
}

// TestNotifyEventTypeDeclaration checks the notify.event declaration embedded
// in the notify module resources.
func TestNotifyEventTypeDeclaration(t *testing.T) {
	t.Parallel()
	mod := Module(Options{})

	var declared []events.Type
	for _, resource := range mod.Resources {
		if typ, ok := resource.(events.Type); ok {
			declared = append(declared, typ)
		}
	}
	if len(declared) != 1 {
		t.Fatalf("module declares %d events.Type resources, want 1", len(declared))
	}
	typ := declared[0]
	if typ.Name != eventTypeName {
		t.Errorf("event name = %q, want %q", typ.Name, eventTypeName)
	}
	if eventTypeName != "notify.event" {
		t.Errorf("eventTypeName = %q, want notify.event", eventTypeName)
	}
	if !slices.Equal(typ.Servers, []string{"devflow"}) {
		t.Errorf("event servers = %v, want [devflow]", typ.Servers)
	}
	if eventServerName != "devflow" {
		t.Errorf("eventServerName = %q, want devflow", eventServerName)
	}
	if typ.Guard != eventGuardOperation {
		t.Errorf("event guard = %q, want %q", typ.Guard, eventGuardOperation)
	}
	if eventGuardOperation != "notify.state" {
		t.Errorf("eventGuardOperation = %q, want notify.state", eventGuardOperation)
	}

	const wantArguments = `{"type":"object","properties":{},"additionalProperties":false}`
	if got := string(typ.Arguments); got != wantArguments {
		t.Errorf("event arguments = %s, want %s", got, wantArguments)
	}
	var arguments map[string]any
	if err := json.Unmarshal(typ.Arguments, &arguments); err != nil {
		t.Fatalf("decode event arguments: %v", err)
	}
	if arguments["type"] != "object" {
		t.Errorf("event arguments type = %v, want object", arguments["type"])
	}
	argumentProperties, ok := arguments["properties"].(map[string]any)
	if !ok {
		t.Errorf("event arguments properties = %#v, want an object", arguments["properties"])
	} else if len(argumentProperties) != 0 {
		t.Errorf("event arguments properties = %v, want empty", argumentProperties)
	}
	if additional, isBool := arguments["additionalProperties"].(bool); !isBool || additional {
		t.Errorf("event arguments additionalProperties = %#v, want false", arguments["additionalProperties"])
	}

	onDisk, err := os.ReadFile(filepath.Join("openapi", "notify_event_payload.json"))
	if err != nil {
		t.Fatalf("read committed payload schema: %v", err)
	}
	if !bytes.Equal(typ.Payload, onDisk) {
		t.Errorf("event payload schema differs from openapi/notify_event_payload.json")
	}
	if !bytes.Equal(eventPayloadSchema, onDisk) {
		t.Errorf("embedded payload schema differs from openapi/notify_event_payload.json")
	}
	var payload map[string]any
	if err := json.Unmarshal(typ.Payload, &payload); err != nil {
		t.Fatalf("decode event payload schema: %v", err)
	}
	if payload["type"] != "object" {
		t.Errorf("event payload schema type = %v, want object", payload["type"])
	}
	payloadProperties, ok := payload["properties"].(map[string]any)
	if !ok {
		t.Fatalf("event payload schema properties = %#v, want an object", payload["properties"])
	}
	if _, ok := payloadProperties["details_omitted"]; !ok {
		t.Errorf("event payload schema properties %v have no details_omitted", payloadProperties)
	}

	if strings.TrimSpace(typ.Description) == "" {
		t.Fatal("event description is empty, want an English description")
	}
	lowerDescription := strings.ToLower(typ.Description)
	for _, want := range []string{"notification", "notify.events", "not confirmed", "after parameter", "trimmed", "details_omitted", "16 kib"} {
		if !strings.Contains(lowerDescription, want) {
			t.Errorf("event description %q does not mention %q", typ.Description, want)
		}
	}

	wantRequirement := core.Requirement{Token: (*events.Registry)(nil), Optional: true}
	requirementCount := 0
	for _, requirement := range mod.Requires {
		if requirement.Token != wantRequirement.Token {
			continue
		}
		requirementCount++
		if requirement != wantRequirement {
			t.Errorf("events.Registry requirement = %+v, want %+v", requirement, wantRequirement)
		}
	}
	if requirementCount != 1 {
		t.Errorf("module declares events.Registry %d times, want once", requirementCount)
	}

	operations, specs := eventsModuleResources(t)
	if len(operations) != 2 {
		t.Fatalf("module declares %d operations, want 2", len(operations))
	}
	if len(specs) != 2 {
		t.Fatalf("module declares %d specs, want 2", len(specs))
	}
	for _, operation := range operations {
		descriptor := operation.Descriptor()
		switch descriptor.ID {
		case eventTypeName:
			t.Errorf("notify.event is exported as an operation/tool")
		case eventsOperationID:
			if descriptor.Tool == nil {
				t.Error("notify.events lost its x-speed-mcp tool export")
			}
		case stateOperationID:
			if descriptor.Tool != nil {
				t.Error("notify.state is exported as an MCP tool")
			}
		}
	}
}

// TestNotifyModuleRegistersEventSource checks Init registers notify.event's
// source only when an events.Registry is provided and fails when registration
// cannot complete.
func TestNotifyModuleRegistersEventSource(t *testing.T) {
	mod := Module(Options{})

	t.Run("missing registry provider", func(t *testing.T) {
		router := newRecordingRouter()
		reg := newNotifyInitRegistry(t, router, nil)
		m := &module{}
		if err := mod.Init(t.Context(), reg, m); err != nil {
			t.Fatalf("Init without events.Registry: %v", err)
		}
		wantRoutes := []recordedRoute{
			{method: notifyEventsOperation.Method, path: eventsRoutePath},
			{method: notifyStateOperation.Method, path: stateRoutePath},
		}
		if got := router.api.recordedRoutes(); !slices.Equal(got, wantRoutes) {
			t.Errorf("registered routes = %+v, want %+v", got, wantRoutes)
		}
	})

	t.Run("registry present", func(t *testing.T) {
		assembly := openNotifyDB(t, Options{})
		m := &module{db: assembly.DB, changelogLog: assembly.Log}
		router := newRecordingRouter()
		registry := &fakeEventsRegistry{}
		reg := newNotifyInitRegistry(t, router, registry)
		if err := mod.Init(t.Context(), reg, m); err != nil {
			t.Fatalf("Init with events.Registry: %v", err)
		}
		if got := registry.registeredNames(); !slices.Equal(got, []string{eventTypeName}) {
			t.Errorf("registered event names = %v, want [notify.event]", got)
		}
		if source := registry.source(eventTypeName); source == nil {
			t.Error("registered notify.event source is nil")
		}
		wantRoutes := []recordedRoute{
			{method: notifyEventsOperation.Method, path: eventsRoutePath},
			{method: notifyStateOperation.Method, path: stateRoutePath},
		}
		if got := router.api.recordedRoutes(); !slices.Equal(got, wantRoutes) {
			t.Errorf("registered routes = %+v, want %+v", got, wantRoutes)
		}
	})

	t.Run("register error fails init", func(t *testing.T) {
		assembly := openNotifyDB(t, Options{})
		m := &module{db: assembly.DB, changelogLog: assembly.Log}
		router := newRecordingRouter()
		sentinel := errors.New("registry refused the source")
		registry := &fakeEventsRegistry{registerErr: sentinel}
		reg := newNotifyInitRegistry(t, router, registry)
		err := mod.Init(t.Context(), reg, m)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Init error = %v, want %v", err, sentinel)
		}
		if got := registry.registeredNames(); !slices.Equal(got, []string{eventTypeName}) {
			t.Errorf("registration attempts = %v, want [notify.event]", got)
		}
		if source := registry.source(eventTypeName); source != nil {
			t.Error("failed registration stored a source")
		}
	})

	t.Run("registry resolution error fails init", func(t *testing.T) {
		assembly := openNotifyDB(t, Options{})
		m := &module{db: assembly.DB, changelogLog: assembly.Log}
		router := newRecordingRouter()
		reg := newNotifyInitRegistry(t, router, &fakeEventsRegistry{})
		reg.Register(core.Module{
			Name:     "test-events-registry-2",
			Provides: []core.Provision{{Token: (*events.Registry)(nil)}},
		})
		reg.Supply(&fakeEventsRegistry{}, "test-events-registry-2")
		err := mod.Init(t.Context(), reg, m)
		if !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Fatalf("Init error = %v, want ErrAmbiguousProvider", err)
		}
	})
}

// TestNotifyModuleEventSourceOptions checks eventSource and Init reject nil
// Log and nil DB and accept a valid module.
func TestNotifyModuleEventSourceOptions(t *testing.T) {
	assembly := openNotifyDB(t, Options{})
	mod := Module(Options{})

	t.Run("nil log", func(t *testing.T) {
		m := &module{db: assembly.DB}
		if _, err := m.eventSource(); err == nil {
			t.Fatal("eventSource with nil Log succeeded, want error")
		}
		registry := &fakeEventsRegistry{}
		reg := newNotifyInitRegistry(t, newRecordingRouter(), registry)
		if err := mod.Init(t.Context(), reg, m); err == nil {
			t.Fatal("Init with nil Log succeeded, want error")
		}
		if got := registry.registeredNames(); len(got) != 0 {
			t.Errorf("registration attempts with nil Log = %v, want none", got)
		}
	})

	t.Run("nil db", func(t *testing.T) {
		m := &module{changelogLog: assembly.Log}
		if _, err := m.eventSource(); err == nil {
			t.Fatal("eventSource with nil DB succeeded, want error")
		}
		registry := &fakeEventsRegistry{}
		reg := newNotifyInitRegistry(t, newRecordingRouter(), registry)
		if err := mod.Init(t.Context(), reg, m); err == nil {
			t.Fatal("Init with nil DB succeeded, want error")
		}
		if got := registry.registeredNames(); len(got) != 0 {
			t.Errorf("registration attempts with nil DB = %v, want none", got)
		}
	})

	t.Run("valid options", func(t *testing.T) {
		m := &module{db: assembly.DB, changelogLog: assembly.Log}
		source, err := m.eventSource()
		if err != nil {
			t.Fatalf("eventSource with valid options: %v", err)
		}
		if source == nil {
			t.Fatal("eventSource returned a nil source")
		}
	})
}
