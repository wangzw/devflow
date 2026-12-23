package train

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

func TestMCPMissingBodyReturnsOperationError(t *testing.T) {
	f := startTrainFixture(t)
	f.Sync()

	pausePath := trainL2TargetPath(f.Target, "/pause")
	httpEmpty := f.HTTPFor(f.Project).MustDo(t, http.MethodPost, pausePath, "",
		trainL2WithContentType("application/json"))
	httpEmptyDocument := httpEmpty.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)
	if httpEmptyDocument.Status != http.StatusBadRequest {
		t.Fatalf("direct HTTP empty body problem status = %d, want 400; body %s", httpEmptyDocument.Status, httpEmpty.Text())
	}
	if httpEmptyDocument.Type != apperr.ProblemType(apperr.InvalidArgument) {
		t.Fatalf("direct HTTP empty body problem type = %q, want %q",
			httpEmptyDocument.Type, apperr.ProblemType(apperr.InvalidArgument))
	}
	if httpEmptyDocument.Detail != "" {
		t.Errorf("direct HTTP empty body problem has detail %q, want no detail", httpEmptyDocument.Detail)
	}

	t.Run("direct HTTP binding", func(t *testing.T) {
		missingFields := f.HTTPFor(f.Project).MustDo(t, http.MethodPost, pausePath, `{}`,
			trainL2WithContentType("application/json"))
		missingDocument := missingFields.RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)
		if strings.TrimSpace(missingDocument.Detail) == "" {
			t.Errorf("direct HTTP missing fields problem has no detail: %s", missingFields.Text())
		}

		for _, testCase := range []struct {
			name        string
			contentType string
		}{
			{name: "missing Content-Type", contentType: ""},
			{name: "wrong Content-Type", contentType: "text/plain"},
		} {
			t.Run(testCase.name, func(t *testing.T) {
				var options []trainL2RequestOption
				if testCase.contentType != "" {
					options = append(options, trainL2WithContentType(testCase.contentType))
				}
				response := f.HTTPFor(f.Project).MustDo(t, http.MethodPost, pausePath, `{}`, options...)
				document := response.RequireProblem(t, http.StatusUnsupportedMediaType, "about:blank")
				if strings.Contains(response.Text(), apperr.ProblemTypePrefix) {
					t.Errorf("direct HTTP %s response carries apperr URN: %s", testCase.name, response.Text())
				}
				if strings.Contains(response.Text(), "urn:") {
					t.Errorf("direct HTTP %s response carries a URN, want about:blank: %s", testCase.name, response.Text())
				}
				if document.Status != http.StatusUnsupportedMediaType {
					t.Errorf("direct HTTP %s problem status = %d, want 415", testCase.name, document.Status)
				}
			})
		}
	})

	t.Run("MCP missing body", func(t *testing.T) {
		cases := []struct {
			name      string
			tool      string
			arguments map[string]any
		}{
			{name: "pause missing body", tool: "train.pause", arguments: map[string]any{"target": f.Target}},
			{name: "pause null body", tool: "train.pause", arguments: map[string]any{"target": f.Target, "body": nil}},
			{name: "resume missing body", tool: "train.resume", arguments: map[string]any{"target": f.Target}},
			{name: "resume null body", tool: "train.resume", arguments: map[string]any{"target": f.Target, "body": nil}},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				result := f.Session.CallRaw(testCase.tool, testCase.arguments)
				document := trainL2ResultAppError(t, result, "MCP "+testCase.name, httpEmpty.Status, apperr.InvalidArgument)
				if document.Status != httpEmptyDocument.Status {
					t.Errorf("MCP %s problem status = %d, want direct HTTP status %d",
						testCase.name, document.Status, httpEmptyDocument.Status)
				}
				if document.Type != httpEmptyDocument.Type {
					t.Errorf("MCP %s problem type = %q, want direct HTTP type %q",
						testCase.name, document.Type, httpEmptyDocument.Type)
				}
				if document.Detail != "" {
					t.Errorf("MCP %s problem has detail %q, want no detail for missing body bytes", testCase.name, document.Detail)
				}
			})
		}
	})

	t.Run("zero-input operations", func(t *testing.T) {
		syncPath := trainL2TargetPath(f.Target, "/sync")
		httpSync := f.HTTPFor(f.Project).MustDo(t, http.MethodPost, syncPath, nil)
		httpSync.RequireOK(t)
		httpSyncDocument := httpSync.JSON(t)
		if _, ok := httpSyncDocument["cursor"]; ok {
			t.Errorf("direct HTTP zero-input train.sync carries cursor: %s", httpSync.Text())
		}

		cases := []struct {
			name      string
			tool      string
			arguments map[string]any
			check     func(map[string]any) bool
		}{
			{
				name: "train.config", tool: "train.config", arguments: map[string]any{},
				check: func(document map[string]any) bool {
					_, ok := document["default_target"]
					return ok
				},
			},
			{
				name: "train.status", tool: "train.status", arguments: map[string]any{"target": f.Target},
				check: func(document map[string]any) bool {
					return document["target"] == f.Target
				},
			},
			{
				name: "train.sync", tool: "train.sync", arguments: map[string]any{"target": f.Target},
				check: func(document map[string]any) bool {
					_, hasCursor := document["cursor"]
					_, hasObservedAt := document["observed_at"]
					return !hasCursor && hasObservedAt
				},
			},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				result := f.Session.CallRaw(testCase.tool, testCase.arguments)
				document := trainL2DecodeResult[map[string]any](t, result, "MCP "+testCase.tool)
				if !testCase.check(document) {
					t.Errorf("MCP %s response = %v, want declared zero-input result", testCase.tool, document)
				}
			})
		}
	})
}
