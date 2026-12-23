package train

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

func requireValidationError(t *testing.T, err error, detail string) {
	t.Helper()
	wi1AssertAppError(t, sharedErrorFrom(err), apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", detail)
}

// TestSharedRequestTextValidation checks requested_by and reason requirements and 1024-byte ASCII and multibyte limits for Cancel and Accept requests, with requested_by validated before reason.
func TestSharedRequestTextValidation(t *testing.T) {
	limitASCII := strings.Repeat("a", failureActionMaxTextBytes)
	limitBytes := strings.Repeat("界", 341) + "a"
	overASCII := strings.Repeat("a", failureActionMaxTextBytes+1)
	overBytes := strings.Repeat("界", 341) + "ab"

	t.Run("requested_by", func(t *testing.T) {
		cases := []struct {
			name       string
			value      string
			wantDetail string
		}{
			{name: "valid", value: "ops"},
			{name: "1024 ASCII bytes", value: limitASCII},
			{name: "1024 multibyte bytes", value: limitBytes},
			{name: "empty", value: "", wantDetail: "requested_by is required"},
			{name: "whitespace", value: " \t", wantDetail: "requested_by is required"},
			{name: "1025 ASCII bytes", value: overASCII, wantDetail: "requested_by must be at most 1024 bytes"},
			{name: "1025 multibyte bytes", value: overBytes, wantDetail: "requested_by must be at most 1024 bytes"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				perr := validateRequestedByField(tc.value)
				if tc.wantDetail == "" {
					if perr != nil {
						t.Fatalf("validateRequestedByField() = %v, want nil", perr)
					}
					return
				}
				requireValidationError(t, perr, tc.wantDetail)
			})
		}
	})

	t.Run("reason limit", func(t *testing.T) {
		cases := []struct {
			name       string
			value      string
			wantDetail string
		}{
			{name: "empty allowed", value: ""},
			{name: "1024 ASCII bytes", value: limitASCII},
			{name: "1024 multibyte bytes", value: limitBytes},
			{name: "1025 ASCII bytes", value: overASCII, wantDetail: "reason must be at most 1024 bytes"},
			{name: "1025 multibyte bytes", value: overBytes, wantDetail: "reason must be at most 1024 bytes"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				perr := validateReasonLimitField(tc.value)
				if tc.wantDetail == "" {
					if perr != nil {
						t.Fatalf("validateReasonLimitField() = %v, want nil", perr)
					}
					return
				}
				requireValidationError(t, perr, tc.wantDetail)
			})
		}
	})

	t.Run("cancel request", func(t *testing.T) {
		cases := []struct {
			name       string
			in         CancelRequest
			wantDetail string
		}{
			{name: "empty reason allowed", in: CancelRequest{RequestedBy: "ops"}},
			{name: "limit fields", in: CancelRequest{RequestedBy: limitBytes, Reason: limitBytes}},
			{
				name:       "requested_by checked before reason",
				in:         CancelRequest{Reason: overASCII},
				wantDetail: "requested_by is required",
			},
			{
				name:       "long requested_by wins over long reason",
				in:         CancelRequest{RequestedBy: overASCII, Reason: overASCII},
				wantDetail: "requested_by must be at most 1024 bytes",
			},
			{
				name:       "long reason",
				in:         CancelRequest{RequestedBy: "ops", Reason: overBytes},
				wantDetail: "reason must be at most 1024 bytes",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				perr := validateCancelRequest(tc.in)
				if tc.wantDetail == "" {
					if perr != nil {
						t.Fatalf("validateCancelRequest() = %v, want nil", perr)
					}
					return
				}
				requireValidationError(t, perr, tc.wantDetail)
			})
		}
	})

	t.Run("accept request", func(t *testing.T) {
		cases := []struct {
			name       string
			in         AcceptRequest
			wantDetail string
		}{
			{name: "valid", in: AcceptRequest{RequestedBy: "ops", Reason: "known flaky"}},
			{name: "limit fields", in: AcceptRequest{RequestedBy: limitBytes, Reason: limitBytes}},
			{
				name:       "requested_by checked before reason",
				in:         AcceptRequest{},
				wantDetail: "requested_by is required",
			},
			{
				name:       "long requested_by wins over missing reason",
				in:         AcceptRequest{RequestedBy: overASCII},
				wantDetail: "requested_by must be at most 1024 bytes",
			},
			{
				name:       "empty reason",
				in:         AcceptRequest{RequestedBy: "ops"},
				wantDetail: "reason is required",
			},
			{
				name:       "whitespace reason",
				in:         AcceptRequest{RequestedBy: "ops", Reason: " \t"},
				wantDetail: "reason is required",
			},
			{
				name:       "long reason",
				in:         AcceptRequest{RequestedBy: "ops", Reason: overBytes},
				wantDetail: "reason must be at most 1024 bytes",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				perr := validateAcceptRequest(tc.in)
				if tc.wantDetail == "" {
					if perr != nil {
						t.Fatalf("validateAcceptRequest() = %v, want nil", perr)
					}
					return
				}
				requireValidationError(t, perr, tc.wantDetail)
			})
		}
	})
}

// TestRequestValidationSegment checks train.segment rejects non-positive ids
// in the service and non-integer ids in HTTP binding with 400 invalid-argument.
func TestRequestValidationSegment(t *testing.T) {
	t.Run("non-positive ids", func(t *testing.T) {
		svc := &Service{}
		for _, id := range []int64{0, -1, -99} {
			resp, err := svc.Segment(context.Background(), SegmentRequest{ID: id})
			segmentQueryRequireProblem(t, err, apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", "segment id must be a positive integer")
			if resp != (SegmentResponse{}) {
				t.Errorf("id %d response = %+v, want zero", id, resp)
			}
		}
	})

	t.Run("nil service", func(t *testing.T) {
		var svc *Service
		resp, err := svc.Segment(context.Background(), SegmentRequest{ID: 1})
		segmentQueryRequireProblem(t, err, apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error")
		if resp != (SegmentResponse{}) {
			t.Errorf("response = %+v, want zero", resp)
		}
	})

	t.Run("non-integer HTTP ids rejected by binding", func(t *testing.T) {
		called := false
		handler := trainSegmentsOperation.Handle(func(_ context.Context, in SegmentRequest) (SegmentResponse, error) {
			called = true
			return SegmentResponse{SegmentID: in.ID}, nil
		})
		for _, raw := range []string{"abc", "1.5", "999999999999999999999999"} {
			t.Run(raw, func(t *testing.T) {
				called = false
				recorder := serveTrainBinding(t, http.MethodGet, pathSegment, handler,
					httptest.NewRequest(http.MethodGet, "/trains/segments/"+raw, nil))
				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("id %q answered %d, want 400: %s", raw, recorder.Code, recorder.Body.String())
				}
				if called {
					t.Errorf("handler ran for non-integer id %q", raw)
				}
				var problem map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
					t.Fatalf("decoding problem: %v: %s", err, recorder.Body.String())
				}
				if problem["type"] != apperr.ProblemType(apperr.InvalidArgument) || problem["status"] != float64(http.StatusBadRequest) {
					t.Errorf("problem = %#v, want invalid-argument 400", problem)
				}
			})
		}
	})

	t.Run("non-positive HTTP ids reach the service and return 400", func(t *testing.T) {
		resolver := &segmentQueryResolver{fn: func(context.Context, string) (*Service, error) {
			return &Service{}, nil
		}}
		ops := newHTTPOperations(resolver)
		handler := trainSegmentsOperation.Handle(ops.segment)
		for _, raw := range []string{"0", "-1"} {
			t.Run(raw, func(t *testing.T) {
				recorder := serveTrainBinding(t, http.MethodGet, pathSegment, handler,
					httptest.NewRequest(http.MethodGet, "/trains/segments/"+raw+"?project=acme%2Fapp", nil))
				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("id %s answered %d, want 400: %s", raw, recorder.Code, recorder.Body.String())
				}
				var problem map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
					t.Fatalf("decoding problem: %v: %s", err, recorder.Body.String())
				}
				if problem["type"] != apperr.ProblemType(apperr.InvalidArgument) || problem["status"] != float64(http.StatusBadRequest) ||
					problem["detail"] != "segment id must be a positive integer" {
					t.Errorf("problem = %#v, want invalid-argument 400 with id detail", problem)
				}
			})
		}
	})
}
