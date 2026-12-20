package train

import (
	"context"
	"errors"
	"testing"
)

type wi5WiredStage struct{ seamTestStages }

type wi5WiredExtension struct{ seamTestExtension }

type wi5WiredBackground struct{ name string }

func (*wi5WiredBackground) Start(context.Context) error    { return nil }
func (*wi5WiredBackground) Stop(context.Context) error     { return nil }
func (*wi5WiredBackground) WaitIdle(context.Context) error { return nil }

func TestWI5RuntimeWiringCapturesStagesAndSkipsNilExtensions(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })

	cleanup := &wi5WiredBackground{name: "cleanup"}
	follower := &wi5WiredBackground{name: "follower"}
	extension := &wi5WiredExtension{}
	var order []string
	runtimeSeams = runtimeHooks{
		stages:     wi5WiredStage{},
		newArbiter: func(*Service) failureArbiterRuntime { return nil },
		newActionExecutor: func(*Service) actionRuntime {
			order = append(order, "action")
			return nil
		},
		newTickExtension: func(*Service, failureArbiterRuntime, actionRuntime) tickExtension {
			order = append(order, "extension")
			return extension
		},
		newPostCommitHooks: func(*Service, failureArbiterRuntime, actionRuntime) runtimePostCommitHooks {
			order = append(order, "hooks")
			return runtimePostCommitHooks{Voided: seamTestVoidedHook{}, Landed: seamTestLandedHook{}}
		},
		newCleanupLoop: func(*Service) backgroundService {
			order = append(order, "cleanup")
			return cleanup
		},
		newCapacityPoller: func(*Service, failureArbiterRuntime) backgroundService {
			order = append(order, "capacity")
			return nil
		},
		newRunFollower: func(*Service) backgroundService {
			order = append(order, "follower")
			return follower
		},
	}
	svc := &Service{}
	svc.wireRuntime()
	if got := stringsJoin(order); got != "action,extension,hooks,cleanup,capacity,follower" {
		t.Errorf("hook order = %s", got)
	}
	if svc.arb != nil || svc.act != nil || svc.statusSource != nil {
		t.Error("nil-returning hooks populated runtime providers")
	}
	if svc.tickExtension != extension {
		t.Errorf("tickExtension = %T, want wired extension", svc.tickExtension)
	}
	if svc.stagesHook == nil {
		t.Fatal("stagesHook = nil")
	}
	if _, ok := svc.stages().(wi5WiredStage); !ok {
		t.Errorf("stages() = %T, want wi5WiredStage", svc.stages())
	}
	if _, ok := svc.voidSegmentHook.(seamTestVoidedHook); !ok {
		t.Errorf("voidSegmentHook = %T, want wired void hook", svc.voidSegmentHook)
	}
	if _, ok := svc.landedHook.(seamTestLandedHook); !ok {
		t.Errorf("landedHook = %T, want wired landed hook", svc.landedHook)
	}
	if svc.pendingActionHook != nil || svc.targetMissingHook != nil {
		t.Error("unset post-commit hooks were populated")
	}
	if len(svc.extensions) != 2 || svc.extensions[0] != cleanup || svc.extensions[1] != follower {
		t.Errorf("extensions = %#v, want cleanup then follower with nil entries skipped", svc.extensions)
	}

	runtimeSeams = runtimeHooks{}
	if _, ok := svc.stages().(wi5WiredStage); !ok {
		t.Errorf("wired service stages changed after seam restore: %T", svc.stages())
	}
	unwired := &Service{}
	if _, ok := unwired.stages().(noopTickStages); !ok {
		t.Errorf("unwired stages() = %T, want noopTickStages", unwired.stages())
	}
	unwired.wireRuntime()
	if _, ok := unwired.tickExtension.(noopTickExtension); !ok {
		t.Errorf("zero-hook tickExtension = %T, want noopTickExtension", unwired.tickExtension)
	}
	if _, ok := unwired.stages().(noopTickStages); !ok {
		t.Errorf("zero-hook stages() = %T, want noopTickStages", unwired.stages())
	}
	if len(unwired.extensions) != 0 {
		t.Errorf("zero-hook extensions = %d, want 0", len(unwired.extensions))
	}
	var nilSvc *Service
	nilSvc.wireRuntime()
}

func stringsJoin(values []string) string {
	out := ""
	for i, value := range values {
		if i > 0 {
			out += ","
		}
		out += value
	}
	return out
}

func TestWI5RuntimeWiringNilSeamDispatchers(t *testing.T) {
	saved := runtimeSeams
	t.Cleanup(func() { runtimeSeams = saved })
	runtimeSeams = runtimeHooks{}

	svc := &Service{}
	svc.wireRuntime()
	actor := &targetActor{s: svc}
	ctx := context.Background()
	if err := actor.runTick(ctx); err != nil {
		t.Errorf("nil seam runTick = %v, want nil", err)
	}
	if ran, err := actor.tryTick(ctx); err != nil || ran {
		t.Errorf("nil seam tryTick = (%v, %v), want (false, nil)", ran, err)
	}
	svc.bootstrapRuntime(ctx)

	runErr := errors.New("tick boom")
	runtimeSeams = runtimeHooks{
		runTick: func(got *targetActor, _ context.Context) error {
			if got != actor {
				t.Errorf("runTick actor = %v, want %v", got, actor)
			}
			return runErr
		},
		tryTick: func(got *targetActor, _ context.Context) (bool, error) {
			if got != actor {
				t.Errorf("tryTick actor = %v, want %v", got, actor)
			}
			return true, runErr
		},
		bootstrapRuntime: func(got *Service, _ context.Context) {
			if got != svc {
				t.Errorf("bootstrapRuntime service = %v, want %v", got, svc)
			}
			if _, ok := got.stages().(noopTickStages); !ok {
				t.Errorf("stages() = %T, want settled noopTickStages", got.stages())
			}
			if _, ok := got.tickExtension.(noopTickExtension); !ok {
				t.Errorf("tickExtension = %T, want settled noopTickExtension", got.tickExtension)
			}
		},
	}
	if err := actor.runTick(ctx); !errors.Is(err, runErr) {
		t.Errorf("runTick = %v, want tick boom", err)
	}
	if ran, err := actor.tryTick(ctx); ran != true || !errors.Is(err, runErr) {
		t.Errorf("tryTick = (%v, %v), want (true, tick boom)", ran, err)
	}
	svc.bootstrapRuntime(ctx)
}
