package train

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/problem"
)

type opsTestResolver struct {
	mu    sync.Mutex
	calls []string
	fn    func(context.Context, string) (*Service, error)
}

func newOpsTestResolver(fn func(context.Context, string) (*Service, error)) *opsTestResolver {
	return &opsTestResolver{fn: fn}
}

func (r *opsTestResolver) Resolve(ctx context.Context, project string) (*Service, error) {
	r.mu.Lock()
	r.calls = append(r.calls, project)
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, project)
	}
	return nil, newNotFoundProblem("project not found", "no resolver function")
}

func (r *opsTestResolver) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

type opsTestCall struct {
	name string
	call func(context.Context, httpOperations, string) (any, error)
	zero any
}

func opsTestTypedCalls() []opsTestCall {
	return []opsTestCall{
		{
			name: "train.status",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.status(ctx, StatusRequest{Target: "main", Project: project})
				return resp, err
			},
			zero: StatusResponse{},
		},
		{
			name: "train.submit",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.submit(ctx, SubmitRequest{
					Target:      "main",
					Branch:      "train/main/x",
					Head:        "head",
					Base:        "base",
					RequestedBy: "tester",
					Project:     project,
				})
				return resp, err
			},
			zero: SubmitResponse{},
		},
		{
			name: "train.cancel",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.cancel(ctx, CancelRequest{ID: 1, Reason: "reason", RequestedBy: "tester", Project: project})
				return resp, err
			},
			zero: CancelResponse{},
		},
		{
			name: "train.retry",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.retry(ctx, RetryRequest{ID: 1, RequestedBy: "tester", Project: project})
				return resp, err
			},
			zero: RetryResponse{},
		},
		{
			name: "train.accept",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.accept(ctx, AcceptRequest{ID: 1, Reason: "reason", RequestedBy: "tester", Project: project})
				return resp, err
			},
			zero: AcceptResponse{},
		},
		{
			name: "train.events",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.events(ctx, EventsRequest{Target: "main", Project: project})
				return resp, err
			},
			zero: EventsResponse{},
		},
		{
			name: "train.report",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.report(ctx, ReportRequest{Target: "main", Project: project})
				return resp, err
			},
			zero: ReportResponse{},
		},
		{
			name: "train.sync",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.sync(ctx, SyncRequest{Target: "main", Project: project})
				return resp, err
			},
			zero: SyncResponse{},
		},
		{
			name: "train.pause",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.pause(ctx, PauseRequest{Target: "main", Reason: "reason", RequestedBy: "tester", Project: project})
				return resp, err
			},
			zero: PauseResponse{},
		},
		{
			name: "train.resume",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.resume(ctx, ResumeRequest{Target: "main", Reason: "reason", RequestedBy: "tester", Project: project})
				return resp, err
			},
			zero: ResumeResponse{},
		},
		{
			name: "train.config",
			call: func(ctx context.Context, o httpOperations, project string) (any, error) {
				resp, err := o.config(ctx, ConfigRequest{Project: project})
				return resp, err
			},
			zero: ConfigResponse{},
		},
	}
}

func opsTestSeedTarget(t *testing.T, svc *Service, target, head string) {
	t.Helper()
	now := reportTestNow
	row := targetRow{
		Repo:           svc.repoKey(),
		Target:         target,
		TargetHead:     head,
		NextBase:       head,
		LastLandedHead: head,
		ObservedAt:     &now,
		Updated:        now,
	}
	if err := svc.store.createTarget(svc.db, row); err != nil {
		t.Fatalf("seeding target %s: %v", target, err)
	}
}

// TestTrainHTTPOperationsResolveProject checks every typed operation resolves
// its project through the resolver before running against the resolved
// Service and propagates project resolution failures without a service call.
func TestTrainHTTPOperationsResolveProject(t *testing.T) {
	calls := opsTestTypedCalls()
	if len(calls) != len(trainOperations)-1 {
		t.Fatalf("typed operation calls = %d, want %d", len(calls), len(trainOperations)-1)
	}

	t.Run("every operation resolves explicit project", func(t *testing.T) {
		short := &Service{cfg: Config{DefaultTarget: "none", AllowedTargets: []string{"other"}}}
		for _, tc := range calls {
			t.Run(tc.name, func(t *testing.T) {
				resolver := newOpsTestResolver(func(context.Context, string) (*Service, error) {
					return short, nil
				})
				ops := newHTTPOperations(resolver)
				_, _ = tc.call(context.Background(), ops, "acme/b")
				if got, want := resolver.snapshot(), []string{"acme/b"}; !reflect.DeepEqual(got, want) {
					t.Errorf("Resolve calls = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("uses resolved service and session default", func(t *testing.T) {
		db := newStoreTestDB(t)
		svcA, _, _ := reportTestServiceOnDB(t, db, 7, "acme/one")
		svcB, _, _ := reportTestServiceOnDB(t, db, 8, "acme/two")
		opsTestSeedTarget(t, svcA, "main", "head-one")
		opsTestSeedTarget(t, svcB, "main", "head-two")
		svcB.cfg.DefaultTarget = "release"
		resolver := newOpsTestResolver(func(_ context.Context, project string) (*Service, error) {
			switch project {
			case "":
				return svcA, nil
			case "acme/two":
				return svcB, nil
			default:
				return nil, newNotFoundProblem("project not found", "unknown project")
			}
		})
		ops := newHTTPOperations(resolver)
		ctx := context.Background()

		explicit, err := ops.status(ctx, StatusRequest{Target: "main", Project: "acme/two"})
		if err != nil {
			t.Fatalf("status explicit project: %v", err)
		}
		if explicit.TargetHead != "head-two" {
			t.Errorf("explicit project target_head = %q, want head-two", explicit.TargetHead)
		}
		fallback, err := ops.status(ctx, StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("status default project: %v", err)
		}
		if fallback.TargetHead != "head-one" {
			t.Errorf("default project target_head = %q, want head-one", fallback.TargetHead)
		}
		configExplicit, err := ops.config(ctx, ConfigRequest{Project: "acme/two"})
		if err != nil {
			t.Fatalf("config explicit project: %v", err)
		}
		if configExplicit.DefaultTarget != "release" {
			t.Errorf("explicit project default_target = %q, want release", configExplicit.DefaultTarget)
		}
		configDefault, err := ops.config(ctx, ConfigRequest{})
		if err != nil {
			t.Fatalf("config default project: %v", err)
		}
		if configDefault.DefaultTarget != "main" {
			t.Errorf("default project default_target = %q, want main", configDefault.DefaultTarget)
		}
		if got, want := resolver.snapshot(), []string{"acme/two", "", "acme/two", ""}; !reflect.DeepEqual(got, want) {
			t.Errorf("Resolve calls = %v, want %v", got, want)
		}
	})

	t.Run("maps project failures before calling service", func(t *testing.T) {
		project := watchTestProject(501, "acme/app")
		sess := watchTestSessions(map[string]external.Project{"acme/app": project}, external.Project{})
		env := newWatchTestManager(t, nil, sess)
		ops := newHTTPOperations(env.manager)
		cases := []struct {
			name    string
			project string
			status  int
			urn     string
			title   string
		}{
			{"session without project", "", http.StatusBadRequest, "urn:merge-train:invalid-request", "invalid request"},
			{"invalid project name", "invalid", http.StatusBadRequest, "urn:merge-train:invalid-request", "invalid request"},
			{"unknown project", "acme/unknown", http.StatusNotFound, "urn:merge-train:not-found", "project not found"},
		}
		for _, projectCase := range cases {
			for _, tc := range calls {
				t.Run(projectCase.name+"/"+tc.name, func(t *testing.T) {
					resp, err := tc.call(context.Background(), ops, projectCase.project)
					if err == nil {
						t.Fatal("operation succeeded, want project resolution problem")
					}
					if operationInvalidArgumentProblemType(tc.name) == problemTypeInvalidArgument {
						var aerr *apperr.Error
						if !errors.As(err, &aerr) || aerr == nil {
							t.Fatalf("error = %T %v, want *apperr.Error", err, err)
						}
						wantCode := sharedResolutionCode(projectCase.status)
						p := apperr.Problem(err)
						if aerr.Code != wantCode || p.Type != apperr.ProblemType(wantCode) ||
							p.Status != projectCase.status || p.Title != sharedResolutionTitle(projectCase.status) {
							t.Errorf("shared problem = code %q type %q status %d title %q, want %q/%q/%d/%q",
								aerr.Code, p.Type, p.Status, p.Title,
								wantCode, apperr.ProblemType(wantCode), projectCase.status, sharedResolutionTitle(projectCase.status))
						}
						if p.Detail == "" {
							t.Error("problem detail is empty")
						}
					} else {
						var perr *problem.Error
						if !errors.As(err, &perr) || perr == nil {
							t.Fatalf("error = %T %v, want *problem.Error", err, err)
						}
						if perr.Status != projectCase.status || perr.Type != projectCase.urn || perr.Title != projectCase.title {
							t.Errorf("problem = status %d type %q title %q, want %d/%q/%q",
								perr.Status, perr.Type, perr.Title, projectCase.status, projectCase.urn, projectCase.title)
						}
						if perr.Detail == "" {
							t.Error("problem detail is empty")
						}
					}
					if !reflect.DeepEqual(resp, tc.zero) {
						t.Errorf("response = %#v, want zero %#v", resp, tc.zero)
					}
				})
			}
		}
	})
}

// TestTrainHTTPOperationsTargetDecode checks operations with a target path
// decode ~ to / before running against the resolved project service.
func TestTrainHTTPOperationsTargetDecode(t *testing.T) {
	newOps := func(t *testing.T) (httpOperations, *wi1TestEnv) {
		t.Helper()
		env := wi1NewEnv(t, func(cfg *Config) {
			cfg.AllowedTargets = []string{"main", "release/*"}
		})
		env.start()
		wi1SeedTarget(t, env, "release/v1", func(row *targetRow) {
			row.ObservedAt = wi1TimePtr(env.now())
		})
		resolver := newOpsTestResolver(func(context.Context, string) (*Service, error) {
			return env.svc, nil
		})
		return newHTTPOperations(resolver), env
	}

	t.Run("status", func(t *testing.T) {
		ops, _ := newOps(t)
		resp, err := ops.status(context.Background(), StatusRequest{Target: "release~v1", Project: "acme/app"})
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if resp.Target != "release/v1" {
			t.Errorf("status target = %q, want release/v1", resp.Target)
		}
	})

	t.Run("events", func(t *testing.T) {
		ops, _ := newOps(t)
		if _, err := ops.events(context.Background(), EventsRequest{Target: "release~v1", Project: "acme/app"}); err != nil {
			t.Fatalf("events: %v", err)
		}
	})

	t.Run("report", func(t *testing.T) {
		ops, _ := newOps(t)
		resp, err := ops.report(context.Background(), ReportRequest{Target: "release~v1", Project: "acme/app"})
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		if resp.Target != "release/v1" {
			t.Errorf("report target = %q, want release/v1", resp.Target)
		}
	})

	t.Run("pause and resume", func(t *testing.T) {
		ops, env := newOps(t)
		paused, err := ops.pause(context.Background(), PauseRequest{
			Target:      "release~v1",
			Reason:      "hold",
			RequestedBy: "tester",
			Project:     "acme/app",
		})
		if err != nil {
			t.Fatalf("pause: %v", err)
		}
		if paused.State != "paused" || paused.Reason != "hold" {
			t.Errorf("pause response = %+v, want paused hold", paused)
		}
		resumed, err := ops.resume(context.Background(), ResumeRequest{
			Target:      "release~v1",
			Reason:      "go",
			RequestedBy: "tester",
			Project:     "acme/app",
		})
		if err != nil {
			t.Fatalf("resume: %v", err)
		}
		if resumed.State != "running" {
			t.Errorf("resume state = %q, want running", resumed.State)
		}
		if events := wi1Events(t, env, "release/v1"); len(events) != 2 {
			t.Errorf("events for release/v1 = %d, want 2", len(events))
		}
	})

	t.Run("sync", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.AllowedTargets = []string{"release/*"}
		svc := &Service{cfg: cfg}
		resolver := newOpsTestResolver(func(context.Context, string) (*Service, error) {
			return svc, nil
		})
		ops := newHTTPOperations(resolver)
		_, err := ops.sync(context.Background(), SyncRequest{Target: "release~v1", Project: "acme/app"})
		if err == nil {
			t.Fatal("sync succeeded without a database, want internal problem")
		}
		var perr *problem.Error
		if !errors.As(err, &perr) || perr == nil {
			t.Fatalf("sync error = %T %v, want *problem.Error", err, err)
		}
		if perr.Status != http.StatusInternalServerError || perr.Type != "" {
			t.Errorf("sync problem = status %d type %q, want internal 500", perr.Status, perr.Type)
		}
	})
}

func sharedResolutionCode(status int) apperr.Code {
	if status == http.StatusNotFound {
		return apperr.NotFound
	}
	return apperr.InvalidArgument
}

func sharedResolutionTitle(status int) string {
	if status == http.StatusNotFound {
		return "project not found"
	}
	return "Bad Request"
}

// TestTrainHTTPOperationsProblemPropagation checks resolver problem errors
// including extensions and headers reach callers unchanged for ordinary
// operations and in the shared apperr contract for Pause and Resume.
func TestTrainHTTPOperationsProblemPropagation(t *testing.T) {
	sentinel := &problem.Error{
		Status:  http.StatusBadRequest,
		Type:    problem.ProblemTypePrefix + errorCodeInvalidRequest,
		Title:   "invalid request",
		Detail:  "resolved project rejected",
		Ext:     problem.Extensions{"target": "main", "allowed_targets": []string{"main"}},
		Headers: map[string]string{"Retry-After": "7"},
	}
	resolver := newOpsTestResolver(func(context.Context, string) (*Service, error) {
		return nil, sentinel
	})
	ops := newHTTPOperations(resolver)
	for _, tc := range opsTestTypedCalls() {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := tc.call(context.Background(), ops, "acme/app")
			if !reflect.DeepEqual(resp, tc.zero) {
				t.Errorf("response = %#v, want zero %#v", resp, tc.zero)
			}
			if operationInvalidArgumentProblemType(tc.name) == problemTypeInvalidArgument {
				aerr := wi1AssertAppError(t, err, apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", sentinel.Detail)
				if !reflect.DeepEqual(aerr.Extensions, apperr.Extensions(sentinel.Ext)) || !reflect.DeepEqual(aerr.Headers, sentinel.Headers) {
					t.Errorf("shared problem metadata = %v/%v, want %v/%v", aerr.Extensions, aerr.Headers, sentinel.Ext, sentinel.Headers)
				}
				var perr *problem.Error
				if errors.As(err, &perr) && perr != nil {
					t.Errorf("shared error still carries *problem.Error %+v in its chain", perr)
				}
				return
			}
			var perr *problem.Error
			if !errors.As(err, &perr) || perr == nil {
				t.Fatalf("error = %T %v, want *problem.Error", err, err)
			}
			if perr != sentinel {
				t.Fatalf("error = %p, want sentinel %p", perr, sentinel)
			}
			if perr.Status != sentinel.Status || perr.Type != sentinel.Type || perr.Title != sentinel.Title ||
				perr.Detail != sentinel.Detail || !reflect.DeepEqual(perr.Ext, sentinel.Ext) ||
				!reflect.DeepEqual(perr.Headers, sentinel.Headers) {
				t.Errorf("problem changed: %+v, want %+v", perr, sentinel)
			}
		})
	}

	t.Run("non-problem resolver error becomes internal problem", func(t *testing.T) {
		resolver := newOpsTestResolver(func(context.Context, string) (*Service, error) {
			return nil, errors.New("resolver failed")
		})
		ops := newHTTPOperations(resolver)
		for _, tc := range opsTestTypedCalls() {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := tc.call(context.Background(), ops, "acme/app")
				if !reflect.DeepEqual(resp, tc.zero) {
					t.Errorf("response = %#v, want zero %#v", resp, tc.zero)
				}
				if operationInvalidArgumentProblemType(tc.name) == problemTypeInvalidArgument {
					wi1AssertAppError(t, err, apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error")
					return
				}
				var perr *problem.Error
				if !errors.As(err, &perr) || perr == nil {
					t.Fatalf("error = %T %v, want *problem.Error", err, err)
				}
				if perr.Status != http.StatusInternalServerError || perr.Type != "" ||
					perr.Title != http.StatusText(http.StatusInternalServerError) || perr.Detail != "internal server error" {
					t.Errorf("problem = %+v, want base internal problem", perr)
				}
			})
		}
	})
}
