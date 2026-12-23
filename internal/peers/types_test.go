package peers

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

type contractService struct{}

func (contractService) Topic() string                              { return "" }
func (contractService) Registered() bool                           { return false }
func (contractService) OnRegistered(func())                        {}
func (contractService) Members(context.Context) ([]string, error)  { return nil, nil }
func (contractService) Send(context.Context, string, string) error { return nil }

var _ Service = contractService{}

type fixedClock struct {
	now time.Time
}

func (c *fixedClock) Now() time.Time                       { return c.now }
func (c *fixedClock) After(time.Duration) <-chan time.Time { return make(chan time.Time) }

func TestServiceContract(t *testing.T) {
	t.Run("Service signature", func(t *testing.T) {
		typ := reflect.TypeOf((*Service)(nil)).Elem()
		if typ.Kind() != reflect.Interface {
			t.Fatalf("Service kind = %s, want interface", typ.Kind())
		}
		ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
		errorType := reflect.TypeOf((*error)(nil)).Elem()
		funcType := reflect.TypeOf(func() {})
		want := map[string]reflect.Type{
			"Topic":        reflect.FuncOf(nil, []reflect.Type{reflect.TypeOf("")}, false),
			"Registered":   reflect.FuncOf(nil, []reflect.Type{reflect.TypeOf(false)}, false),
			"OnRegistered": reflect.FuncOf([]reflect.Type{funcType}, nil, false),
			"Members":      reflect.FuncOf([]reflect.Type{ctxType}, []reflect.Type{reflect.TypeOf([]string(nil)), errorType}, false),
			"Send":         reflect.FuncOf([]reflect.Type{ctxType, reflect.TypeOf(""), reflect.TypeOf("")}, []reflect.Type{errorType}, false),
		}
		if typ.NumMethod() != len(want) {
			t.Fatalf("Service methods = %d, want %d", typ.NumMethod(), len(want))
		}
		for name, wantType := range want {
			got, ok := typ.MethodByName(name)
			if !ok {
				t.Errorf("Service missing method %s", name)
				continue
			}
			if got.Type != wantType {
				t.Errorf("Service.%s type = %s, want %s", name, got.Type, wantType)
			}
		}
	})

	t.Run("sentinel errors", func(t *testing.T) {
		errs := []struct {
			name string
			err  error
		}{
			{"ErrNotRegistered", ErrNotRegistered},
			{"ErrNotFound", ErrNotFound},
			{"ErrNotVisible", ErrNotVisible},
			{"ErrInboxUnwritable", ErrInboxUnwritable},
		}
		for i, item := range errs {
			if item.err == nil {
				t.Errorf("%s is nil", item.name)
				continue
			}
			typ := reflect.TypeOf(item.err)
			if typ.Kind() != reflect.Pointer || typ.Elem().PkgPath() != "errors" {
				t.Errorf("%s type = %s, want a plain sentinel from errors", item.name, typ)
			}
			wrapped := fmt.Errorf("wrapped %s: %w", item.name, item.err)
			if !errors.Is(wrapped, item.err) {
				t.Errorf("errors.Is did not recognize wrapped %s", item.name)
			}
			for j, other := range errs {
				if i == j {
					continue
				}
				if errors.Is(item.err, other.err) {
					t.Errorf("%s and %s are the same value", item.name, other.name)
				}
				if errors.Is(item.err, other.err) {
					t.Errorf("errors.Is(%s, %s) = true, want false", item.name, other.name)
				}
				if errors.Is(wrapped, other.err) {
					t.Errorf("errors.Is(wrapped %s, %s) = true, want false", item.name, other.name)
				}
			}
		}
	})

	t.Run("Options exported fields", func(t *testing.T) {
		typ := reflect.TypeOf(Options{})
		if typ.NumField() != 2 {
			t.Fatalf("Options fields = %d, want 2", typ.NumField())
		}
		want := []struct {
			name string
			typ  reflect.Type
		}{
			{"DataDir", reflect.TypeOf("")},
			{"Clock", reflect.TypeOf((*clock.Clock)(nil)).Elem()},
		}
		for i, field := range want {
			got := typ.Field(i)
			if got.Name != field.name {
				t.Errorf("Options field %d name = %s, want %s", i, got.Name, field.name)
			}
			if !got.IsExported() {
				t.Errorf("Options field %s is not exported", got.Name)
			}
			if got.Type != field.typ {
				t.Errorf("Options field %s type = %s, want %s", got.Name, got.Type, field.typ)
			}
		}
	})

	t.Run("Clock nil uses real clock", func(t *testing.T) {
		original := newRealClock
		t.Cleanup(func() { newRealClock = original })

		fallback := &fixedClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
		called := false
		newRealClock = func() clock.Clock {
			called = true
			return fallback
		}
		if got := (Options{}).clockOrDefault(); got != fallback {
			t.Errorf("clockOrDefault() = %v, want fallback clock", got)
		}
		if !called {
			t.Error("clockOrDefault() did not call the real clock constructor when Clock is nil")
		}

		injected := &fixedClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
		newRealClock = func() clock.Clock {
			t.Fatal("real clock constructor called when Clock is set")
			return nil
		}
		if got := (Options{Clock: injected}).clockOrDefault(); got != injected {
			t.Errorf("clockOrDefault() = %v, want injected clock", got)
		}

		newRealClock = original
		got := (Options{}).clockOrDefault()
		if got == nil {
			t.Fatal("clockOrDefault() = nil, want real clock")
		}
		if delta := time.Since(got.Now()); delta < -time.Second || delta > time.Second {
			t.Errorf("real clock Now() differs from system time by %v", delta)
		}
	})

	t.Run("ModuleName", func(t *testing.T) {
		if ModuleName != "peers" {
			t.Errorf("ModuleName = %q, want %q", ModuleName, "peers")
		}
	})
}
