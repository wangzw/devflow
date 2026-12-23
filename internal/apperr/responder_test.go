package apperr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/apperr"
)

type responderHeaderSnapshotWriter struct {
	header      http.Header
	status      int
	wroteHeader bool
	atWrite     http.Header
	body        bytes.Buffer
}

func newResponderHeaderSnapshotWriter() *responderHeaderSnapshotWriter {
	return &responderHeaderSnapshotWriter{header: make(http.Header)}
}

func (w *responderHeaderSnapshotWriter) Header() http.Header { return w.header }

func (w *responderHeaderSnapshotWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status = status
	w.atWrite = w.header.Clone()
	w.wroteHeader = true
}

func (w *responderHeaderSnapshotWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.body.Write(p)
}

func decodeResponderBody(t *testing.T, encoded []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", encoded, err)
	}
	return decoded
}

func respond(t *testing.T, p speedhttp.Problem) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	apperr.Responder{}.RespondError(recorder, httptest.NewRequest(http.MethodGet, "/things/7", nil), p)
	return recorder
}

// TestResponderWritesBaseProblemDefaults checks the default type, title, status and media type.
func TestResponderWritesBaseProblemDefaults(t *testing.T) {
	t.Parallel()

	recorder := respond(t, speedhttp.Problem{Status: http.StatusNotFound})

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
	}
	want := map[string]any{
		"type":   "about:blank",
		"title":  "Not Found",
		"status": float64(http.StatusNotFound),
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

// TestResponderWritesGivenProblemFields checks that all given base problem fields reach the response.
func TestResponderWritesGivenProblemFields(t *testing.T) {
	t.Parallel()

	recorder := respond(t, speedhttp.Problem{
		Type:     "https://example.test/problems/exists",
		Title:    "The thing exists",
		Status:   http.StatusConflict,
		Detail:   "a thing with that name is already there",
		Instance: "/things/7",
	})

	if recorder.Code != http.StatusConflict {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusConflict)
	}
	want := map[string]any{
		"type":     "https://example.test/problems/exists",
		"title":    "The thing exists",
		"status":   float64(http.StatusConflict),
		"detail":   "a thing with that name is already there",
		"instance": "/things/7",
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

// TestResponderOmitsEmptyTitleDetailAndInstance checks that empty optional fields are absent from the JSON shape.
func TestResponderOmitsEmptyTitleDetailAndInstance(t *testing.T) {
	t.Parallel()

	recorder := respond(t, speedhttp.Problem{Status: 299})
	want := map[string]any{
		"type":   "about:blank",
		"status": float64(299),
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
	if strings.Contains(recorder.Body.String(), "title") ||
		strings.Contains(recorder.Body.String(), "detail") ||
		strings.Contains(recorder.Body.String(), "instance") {
		t.Errorf("body %s carries an empty optional field", recorder.Body.String())
	}
}

// TestResponderNormalizesIllegalStatuses checks that statuses outside 200 to 599 are written as 500 and edges stay intact.
func TestResponderNormalizesIllegalStatuses(t *testing.T) {
	t.Parallel()

	for _, status := range []int{0, -1, 99, 100, 103, 199, 600, 1000} {
		status := status
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			t.Parallel()

			recorder := respond(t, speedhttp.Problem{Status: status})
			if recorder.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
			}
			body := decodeResponderBody(t, recorder.Body.Bytes())
			if body["status"] != float64(http.StatusInternalServerError) {
				t.Errorf("body status = %v, want %d", body["status"], http.StatusInternalServerError)
			}
			if body["title"] != http.StatusText(http.StatusInternalServerError) {
				t.Errorf("body title = %v, want %q", body["title"], http.StatusText(http.StatusInternalServerError))
			}
		})
	}
	for _, status := range []int{http.StatusOK, 599} {
		status := status
		t.Run(fmt.Sprintf("legal_status_%d", status), func(t *testing.T) {
			t.Parallel()

			recorder := respond(t, speedhttp.Problem{Status: status})
			if recorder.Code != status {
				t.Errorf("status = %d, want %d", recorder.Code, status)
			}
			if body := decodeResponderBody(t, recorder.Body.Bytes()); body["status"] != float64(status) {
				t.Errorf("body status = %v, want %d", body["status"], status)
			}
		})
	}
}

// TestResponderDeletesLengthAndEncodingAndKeepsOtherHeaders checks header cleanup without disturbing caller headers.
func TestResponderDeletesLengthAndEncodingAndKeepsOtherHeaders(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	recorder.Header().Set("Content-Length", "1000")
	recorder.Header().Set("Content-Encoding", "gzip")
	recorder.Header().Set("X-Existing", "keep")
	recorder.Header().Set("Cache-Control", "no-store")

	apperr.Responder{}.RespondError(recorder, httptest.NewRequest(http.MethodGet, "/things", nil), speedhttp.Problem{Status: http.StatusUnauthorized})

	if got := recorder.Header().Get("Content-Length"); got != "" {
		t.Errorf("Content-Length = %q, want removed", got)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q, want removed", got)
	}
	if got := recorder.Header().Get("X-Existing"); got != "keep" {
		t.Errorf("X-Existing = %q, want %q", got, "keep")
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
	}
}

// TestResponderMergesExtensionsAtTopLevel checks that *Error extensions and headers appear in the response.
func TestResponderMergesExtensionsAtTopLevel(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{
		Code:   apperr.Conflict,
		Title:  "Conflict",
		Detail: "head moved",
		Extensions: apperr.Extensions{
			"next_base":       "abc123",
			"latest_cursor":   42,
			"allowed_targets": []string{"main", "release"},
		},
		Headers: map[string]string{"Retry-After": "5"},
	}
	recorder := respond(t, e.Problem())

	if recorder.Code != http.StatusConflict {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusConflict)
	}
	if got := recorder.Header().Get("Retry-After"); got != "5" {
		t.Errorf("Retry-After = %q, want %q", got, "5")
	}
	want := map[string]any{
		"type":            "urn:devflow:conflict",
		"title":           "Conflict",
		"status":          float64(http.StatusConflict),
		"detail":          "head moved",
		"next_base":       "abc123",
		"latest_cursor":   float64(42),
		"allowed_targets": []any{"main", "release"},
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

// TestResponderPreservesBaseFieldsOverExtensions checks that reserved base members cannot be overridden by extensions.
func TestResponderPreservesBaseFieldsOverExtensions(t *testing.T) {
	t.Parallel()

	t.Run("base fields present", func(t *testing.T) {
		e := &apperr.Error{
			Code:  apperr.Conflict,
			Title: "Conflict",
			Extensions: apperr.Extensions{
				"type":     "urn:devflow:evil",
				"title":    "Evil",
				"status":   999,
				"detail":   "evil detail",
				"instance": "/evil",
				"extra":    "kept",
			},
		}
		p := e.Problem()
		p.Instance = "/things/7"
		recorder := respond(t, p)

		body := decodeResponderBody(t, recorder.Body.Bytes())
		if body["type"] != "urn:devflow:conflict" {
			t.Errorf("type = %v, want base type", body["type"])
		}
		if body["title"] != http.StatusText(http.StatusConflict) {
			t.Errorf("title = %v, want %q", body["title"], http.StatusText(http.StatusConflict))
		}
		if body["status"] != float64(http.StatusConflict) {
			t.Errorf("status = %v, want %d", body["status"], http.StatusConflict)
		}
		if _, present := body["detail"]; present {
			t.Errorf("body carries extension detail: %v", body)
		}
		if body["instance"] != "/things/7" {
			t.Errorf("instance = %v, want /things/7", body["instance"])
		}
		if body["extra"] != "kept" {
			t.Errorf("extra = %v, want kept", body["extra"])
		}
	})

	t.Run("base fields empty", func(t *testing.T) {
		e := &apperr.Error{
			Code: apperr.NotFound,
			Extensions: apperr.Extensions{
				"type":     "urn:devflow:evil",
				"title":    "Evil",
				"status":   999,
				"detail":   "evil detail",
				"instance": "/evil",
				"extra":    "kept",
			},
		}
		recorder := respond(t, speedhttp.Problem{Status: http.StatusBadRequest, Cause: e})

		want := map[string]any{
			"type":   "about:blank",
			"title":  "Bad Request",
			"status": float64(http.StatusBadRequest),
			"extra":  "kept",
		}
		if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})
}

// TestResponderWritesHeadersBeforeWriteHeader checks that error and caller headers are set when WriteHeader runs.
func TestResponderWritesHeadersBeforeWriteHeader(t *testing.T) {
	t.Parallel()

	writer := newResponderHeaderSnapshotWriter()
	writer.Header().Set("X-Caller", "keep")
	writer.Header().Set("Content-Length", "1000")
	writer.Header().Set("Content-Encoding", "gzip")

	e := &apperr.Error{
		Code:    apperr.RateLimited,
		Headers: map[string]string{"Retry-After": "9", "X-Problem": "yes"},
	}
	apperr.Responder{}.RespondError(writer, httptest.NewRequest(http.MethodGet, "/things", nil), e.Problem())

	if !writer.wroteHeader {
		t.Fatal("WriteHeader was not called")
	}
	if writer.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want %d", writer.status, http.StatusServiceUnavailable)
	}
	for name, want := range map[string]string{
		"Retry-After":  "9",
		"X-Problem":    "yes",
		"X-Caller":     "keep",
		"Content-Type": "application/problem+json",
	} {
		if got := writer.atWrite.Get(name); got != want {
			t.Errorf("header %s at WriteHeader = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"Content-Length", "Content-Encoding"} {
		if got := writer.atWrite.Get(name); got != "" {
			t.Errorf("header %s at WriteHeader = %q, want removed", name, got)
		}
	}
}

// TestResponderKeepsProblemHeadersOverErrorHeaders checks that caller and error headers stay while problem response headers remain dominant.
func TestResponderKeepsProblemHeadersOverErrorHeaders(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name    string
		headers map[string]string
	}{
		{
			name: "canonical names",
			headers: map[string]string{
				"Content-Type":     "text/plain",
				"Content-Length":   "999",
				"Content-Encoding": "gzip",
			},
		},
		{
			name: "lowercase names",
			headers: map[string]string{
				"content-type":     "text/plain",
				"content-length":   "999",
				"content-encoding": "gzip",
			},
		},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			writer := newResponderHeaderSnapshotWriter()
			writer.Header().Set("X-Caller", "keep")
			writer.Header().Set("Cache-Control", "no-store")
			e := &apperr.Error{
				Code:    apperr.Conflict,
				Headers: c.headers,
			}
			e.Headers["Retry-After"] = "3"
			e.Headers["X-Problem"] = "yes"
			apperr.Responder{}.RespondError(writer, httptest.NewRequest(http.MethodPost, "/things", nil), e.Problem())

			if !writer.wroteHeader {
				t.Fatal("WriteHeader was not called")
			}
			if writer.status != http.StatusConflict {
				t.Errorf("status = %d, want %d", writer.status, http.StatusConflict)
			}
			for name, want := range map[string]string{
				"Content-Type":  "application/problem+json",
				"Retry-After":   "3",
				"X-Problem":     "yes",
				"X-Caller":      "keep",
				"Cache-Control": "no-store",
			} {
				if got := writer.atWrite.Get(name); got != want {
					t.Errorf("header %s at WriteHeader = %q, want %q", name, got, want)
				}
			}
			for _, name := range []string{"Content-Length", "Content-Encoding"} {
				if got := writer.atWrite.Get(name); got != "" {
					t.Errorf("header %s at WriteHeader = %q, want removed", name, got)
				}
			}
		})
	}
}

// TestResponderTreatsTypedNilCauseAsBaseProblem checks that a typed nil *Error Cause writes the base problem without panic.
func TestResponderTreatsTypedNilCauseAsBaseProblem(t *testing.T) {
	t.Parallel()

	var typedNil *apperr.Error
	for _, c := range []struct {
		name  string
		cause error
	}{
		{"direct typed nil", typedNil},
		{"wrapped typed nil", fmt.Errorf("submit: %w", typedNil)},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			recorder := respond(t, speedhttp.Problem{
				Status: http.StatusConflict,
				Type:   "urn:devflow:conflict",
				Title:  "Conflict",
				Detail: "head moved",
				Cause:  c.cause,
			})

			if recorder.Code != http.StatusConflict {
				t.Errorf("status = %d, want %d", recorder.Code, http.StatusConflict)
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
			}
			want := map[string]any{
				"type":   "urn:devflow:conflict",
				"title":  "Conflict",
				"status": float64(http.StatusConflict),
				"detail": "head moved",
			}
			if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
				t.Errorf("body = %v, want %v", got, want)
			}
		})
	}
}

// TestResponderAppliesWrappedErrorExtensions checks that an *Error nested in fmt.Errorf wrappers still supplies extensions and headers.
func TestResponderAppliesWrappedErrorExtensions(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{
		Code:       apperr.GitHubError,
		Detail:     "upstream failed",
		Extensions: apperr.Extensions{"upstream_status": 502},
		Headers:    map[string]string{"X-Upstream": "github"},
	}
	p := e.Problem()
	p.Cause = fmt.Errorf("operation: %w", fmt.Errorf("client: %w", e))
	recorder := respond(t, p)

	if recorder.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	if got := recorder.Header().Get("X-Upstream"); got != "github" {
		t.Errorf("X-Upstream = %q, want %q", got, "github")
	}
	body := decodeResponderBody(t, recorder.Body.Bytes())
	if body["upstream_status"] != float64(502) {
		t.Errorf("upstream_status = %v, want 502", body["upstream_status"])
	}
	if body["type"] != "urn:devflow:github-error" {
		t.Errorf("type = %v, want %q", body["type"], "urn:devflow:github-error")
	}
	if body["detail"] != "upstream failed" {
		t.Errorf("detail = %v, want %q", body["detail"], "upstream failed")
	}
}

// TestResponderFallsBackToBaseBodyWhenExtensionEncodingFails checks that an unmarshalable extension value writes the base problem body.
func TestResponderFallsBackToBaseBodyWhenExtensionEncodingFails(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{
		Code:   apperr.GitHubError,
		Title:  "Upstream failed",
		Detail: "github returned an error",
		Extensions: apperr.Extensions{
			"unencodable": make(chan int),
		},
		Headers: map[string]string{"Retry-After": "4"},
	}
	recorder := respond(t, e.Problem())

	if recorder.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusBadGateway)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
	}
	if got := recorder.Header().Get("Retry-After"); got != "4" {
		t.Errorf("Retry-After = %q, want %q", got, "4")
	}
	want := map[string]any{
		"type":   "urn:devflow:github-error",
		"title":  "Upstream failed",
		"status": float64(http.StatusBadGateway),
		"detail": "github returned an error",
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

// TestResponderWithoutExtensionsMatchesSpeedDefaultShape checks that absent or reserved-only extensions match speed's default body shape.
func TestResponderWithoutExtensionsMatchesSpeedDefaultShape(t *testing.T) {
	t.Parallel()

	type defaultShape struct {
		Type     string `json:"type"`
		Title    string `json:"title,omitempty"`
		Status   int    `json:"status"`
		Detail   string `json:"detail,omitempty"`
		Instance string `json:"instance,omitempty"`
	}

	cases := []struct {
		name    string
		problem speedhttp.Problem
	}{
		{
			name:    "nil cause and nil extension",
			problem: speedhttp.Problem{Status: http.StatusNotFound, Detail: "missing"},
		},
		{
			name:    "ordinary error cause",
			problem: speedhttp.Problem{Status: http.StatusInternalServerError, Cause: errors.New("secret detail")},
		},
		{
			name: "error with nil extension",
			problem: speedhttp.Problem{Status: http.StatusConflict, Cause: &apperr.Error{
				Code: apperr.Conflict,
			}},
		},
		{
			name: "error whose extension holds only reserved fields",
			problem: speedhttp.Problem{Status: http.StatusForbidden, Cause: &apperr.Error{
				Code: apperr.Conflict,
				Extensions: apperr.Extensions{
					"type":     "urn:devflow:evil",
					"title":    "Evil",
					"status":   999,
					"detail":   "evil",
					"instance": "/evil",
				},
			}},
		},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			recorder := respond(t, c.problem)
			base := c.problem
			if base.Status < http.StatusOK || base.Status > 599 {
				base.Status = http.StatusInternalServerError
			}
			if base.Type == "" {
				base.Type = "about:blank"
			}
			if base.Title == "" {
				base.Title = http.StatusText(base.Status)
			}
			expectedJSON, err := json.Marshal(defaultShape{
				Type:     base.Type,
				Title:    base.Title,
				Status:   base.Status,
				Detail:   base.Detail,
				Instance: base.Instance,
			})
			if err != nil {
				t.Fatalf("marshaling expected shape: %v", err)
			}
			want := decodeResponderBody(t, expectedJSON)
			got := decodeResponderBody(t, recorder.Body.Bytes())
			if !reflect.DeepEqual(got, want) {
				t.Errorf("body = %v, want %v", got, want)
			}
			if strings.Contains(recorder.Body.String(), "secret detail") {
				t.Errorf("body %q leaks the Cause text", recorder.Body.String())
			}
		})
	}
}

// TestWriteErrorDelegatesWithoutDuplicatingHeadersOrBody checks that WriteError writes exactly what the responder writes.
func TestWriteErrorDelegatesWithoutDuplicatingHeadersOrBody(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{
		Code:       apperr.InvalidState,
		Title:      "landing result is unknown",
		Detail:     "state changed",
		Extensions: apperr.Extensions{"landing_segment_id": "seg-1"},
		Headers:    map[string]string{"Retry-After": "4", "X-Problem": "yes"},
	}
	p := e.Problem()

	direct := httptest.NewRecorder()
	apperr.Responder{}.RespondError(direct, httptest.NewRequest(http.MethodPost, "/things", nil), p)

	delegated := httptest.NewRecorder()
	apperr.WriteError(delegated, httptest.NewRequest(http.MethodPost, "/things", nil), p)

	if delegated.Code != direct.Code {
		t.Errorf("WriteError status = %d, want %d", delegated.Code, direct.Code)
	}
	if !reflect.DeepEqual(delegated.Header(), direct.Header()) {
		t.Errorf("WriteError headers = %v, want %v", delegated.Header(), direct.Header())
	}
	if !bytes.Equal(delegated.Body.Bytes(), direct.Body.Bytes()) {
		t.Errorf("WriteError body = %q, want %q", delegated.Body.String(), direct.Body.String())
	}

	decoder := json.NewDecoder(bytes.NewReader(delegated.Body.Bytes()))
	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("body is not a JSON object: %v", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Errorf("body carries more than one JSON value: %s", delegated.Body.String())
	}
	want := map[string]any{
		"type":               "urn:devflow:invalid-state",
		"title":              "landing result is unknown",
		"status":             float64(http.StatusConflict),
		"detail":             "state changed",
		"landing_segment_id": "seg-1",
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	if got := delegated.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	if got := delegated.Header().Get("Retry-After"); got != "4" {
		t.Errorf("Retry-After = %q, want 4", got)
	}
	if got := delegated.Header().Get("X-Problem"); got != "yes" {
		t.Errorf("X-Problem = %q, want yes", got)
	}
}

type responderConfigSource struct {
	document []byte
}

func (responderConfigSource) Scheme() string { return "responder" }

func (s responderConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

// TestWriteErrorThroughSpeedContext checks that an assembled speed endpoint runs the apperr responder through its context, preserving metadata and a custom title.
func TestWriteErrorThroughSpeedContext(t *testing.T) {
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{"address": "127.0.0.1:0"},
			},
			"endpoints": map[string]any{
				"test": map[string]any{"listener": "main", "prefixes": []string{"/"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshaling the speed config: %v", err)
	}

	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "apperr-responder-test-config",
		Resources: []any{responderConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name:     "apperr-responder-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			endpoint, endpointErr := router.Endpoint("test")
			if endpointErr != nil {
				return endpointErr
			}
			endpoint.Route(http.MethodGet, "/problem", func(c *gin.Context) {
				e := &apperr.Error{
					Code:       apperr.InvalidState,
					Title:      "landing result is unknown",
					Detail:     "state changed",
					Extensions: apperr.Extensions{"landing_segment_id": "seg-1"},
					Headers:    map[string]string{"Retry-After": "4", "X-Problem": "yes"},
				}
				speedhttp.Fail(c, apperr.Problem(e))
			})
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "responder:config"})
	if err != nil {
		t.Fatalf("loading the speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the assembly did not reach Serve within 5s")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case runErr := <-result:
			if runErr != nil {
				t.Errorf("the assembly stopped with an error: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the assembly did not stop within 5s")
		}
	})

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	recorder := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), "test", recorder, httptest.NewRequest(http.MethodGet, "/problem", nil)); err != nil {
		t.Fatalf("dispatching the request: %v", err)
	}

	if recorder.Code != http.StatusConflict {
		t.Errorf("status = %d, want %d; body %s", recorder.Code, http.StatusConflict, recorder.Body.String())
	}
	for name, want := range map[string]string{
		"Content-Type": "application/problem+json",
		"Retry-After":  "4",
		"X-Problem":    "yes",
	} {
		if got := recorder.Header().Get(name); got != want {
			t.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	want := map[string]any{
		"type":               "urn:devflow:invalid-state",
		"title":              "landing result is unknown",
		"status":             float64(http.StatusConflict),
		"detail":             "state changed",
		"landing_segment_id": "seg-1",
	}
	if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

func startResponderAssembly(t *testing.T, register func(test, otel speedhttp.Endpoint, dispatcher speedhttp.Dispatcher)) speedhttp.Dispatcher {
	t.Helper()
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{"address": "127.0.0.1:0"},
			},
			"endpoints": map[string]any{
				"test":                  map[string]any{"listener": "main", "prefixes": []string{"/"}},
				apperr.OTLPEndpointName: map[string]any{"listener": "main", "prefixes": []string{"/otel"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshaling the speed config: %v", err)
	}

	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "apperr-responder-test-config",
		Resources: []any{responderConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name: "apperr-responder-test-route",
		Requires: []core.Requirement{
			{Token: (*speedhttp.Router)(nil)},
			{Token: (*speedhttp.Dispatcher)(nil)},
		},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			dispatcher, resolveErr := core.Resolve[speedhttp.Dispatcher](reg)
			if resolveErr != nil {
				return resolveErr
			}
			testEndpoint, endpointErr := router.Endpoint("test")
			if endpointErr != nil {
				return endpointErr
			}
			otelEndpoint, endpointErr := router.Endpoint(apperr.OTLPEndpointName)
			if endpointErr != nil {
				return endpointErr
			}
			register(testEndpoint, otelEndpoint, dispatcher)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})

	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "responder:config"})
	if err != nil {
		t.Fatalf("loading the speed config: %v", err)
	}
	reg.Supply(reader, speedconfig.ModuleName)

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		t.Fatalf("the assembly stopped before serving: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the assembly did not reach Serve within 5s")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case runErr := <-result:
			if runErr != nil {
				t.Errorf("the assembly stopped with an error: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the assembly did not stop within 5s")
		}
	})

	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		t.Fatalf("resolving the dispatcher: %v", err)
	}
	return dispatcher
}

func dispatchResponderRequest(t *testing.T, dispatcher speedhttp.Dispatcher, endpoint, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), endpoint, recorder, httptest.NewRequest(method, path, nil)); err != nil {
		t.Fatalf("dispatching %s %s to %s: %v", method, path, endpoint, err)
	}
	return recorder
}

func decodeOTLPStatusResponse(t *testing.T, recorder *httptest.ResponseRecorder, wantStatus int, wantMessage string) *statuspb.Status {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Errorf("status = %d, want %d; body %x", recorder.Code, wantStatus, recorder.Body.Bytes())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/x-protobuf" {
		t.Errorf("Content-Type = %q, want %q", got, "application/x-protobuf")
	}
	var decoded statuspb.Status
	if err := proto.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("body is not a google.rpc.Status protobuf: %v", err)
	}
	if decoded.GetCode() != 0 {
		t.Errorf("Status.code = %d, want 0", decoded.GetCode())
	}
	if len(decoded.GetDetails()) != 0 {
		t.Errorf("Status.details = %v, want empty", decoded.GetDetails())
	}
	if decoded.GetMessage() != wantMessage {
		t.Errorf("Status.message = %q, want %q", decoded.GetMessage(), wantMessage)
	}
	return &decoded
}

// TestResponderWritesOTLPStatusOnOTLEndpoint checks that the otel endpoint writes google.rpc.Status bodies without causes, extensions or problem fields.
func TestResponderWritesOTLPStatusOnOTLEndpoint(t *testing.T) {
	cases := []struct {
		name        string
		problem     speedhttp.Problem
		wantStatus  int
		wantMessage string
		forbidden   []string
	}{
		{
			name: "400 detail over title",
			problem: speedhttp.Problem{
				Status:   http.StatusBadRequest,
				Title:    "Bad Request custom",
				Detail:   "bad request detail",
				Type:     "urn:devflow:invalid-argument",
				Instance: "/secret-instance",
				Cause:    errors.New("secret cause 400"),
			},
			wantStatus:  http.StatusBadRequest,
			wantMessage: "bad request detail",
			forbidden:   []string{"secret cause 400", "urn:devflow:invalid-argument", "/secret-instance"},
		},
		{
			name:        "403 title over status text",
			problem:     speedhttp.Problem{Status: http.StatusForbidden, Title: "Forbidden custom"},
			wantStatus:  http.StatusForbidden,
			wantMessage: "Forbidden custom",
		},
		{
			name:        "404 status text",
			problem:     speedhttp.Problem{Status: http.StatusNotFound},
			wantStatus:  http.StatusNotFound,
			wantMessage: http.StatusText(http.StatusNotFound),
		},
		{
			name:        "405 detail over title",
			problem:     speedhttp.Problem{Status: http.StatusMethodNotAllowed, Title: "Method title", Detail: "method detail"},
			wantStatus:  http.StatusMethodNotAllowed,
			wantMessage: "method detail",
		},
		{
			name:        "413 payload too large",
			problem:     speedhttp.Problem{Status: http.StatusRequestEntityTooLarge, Detail: "request body too large", Cause: errors.New("secret cause 413")},
			wantStatus:  http.StatusRequestEntityTooLarge,
			wantMessage: "request body too large",
			forbidden:   []string{"secret cause 413"},
		},
		{
			name:        "415 unsupported media type",
			problem:     speedhttp.Problem{Status: http.StatusUnsupportedMediaType, Detail: "unsupported Content-Type"},
			wantStatus:  http.StatusUnsupportedMediaType,
			wantMessage: "unsupported Content-Type",
		},
		{
			name:        "429 status text",
			problem:     speedhttp.Problem{Status: http.StatusTooManyRequests},
			wantStatus:  http.StatusTooManyRequests,
			wantMessage: http.StatusText(http.StatusTooManyRequests),
		},
		{
			name:        "500 title",
			problem:     speedhttp.Problem{Status: http.StatusInternalServerError, Title: "Internal custom"},
			wantStatus:  http.StatusInternalServerError,
			wantMessage: "Internal custom",
		},
		{
			name:        "502 status text",
			problem:     speedhttp.Problem{Status: http.StatusBadGateway},
			wantStatus:  http.StatusBadGateway,
			wantMessage: http.StatusText(http.StatusBadGateway),
		},
		{
			name:        "503 stopping",
			problem:     speedhttp.Problem{Status: http.StatusServiceUnavailable, Detail: "the service is stopping"},
			wantStatus:  http.StatusServiceUnavailable,
			wantMessage: "the service is stopping",
		},
		{
			name:        "504 detail",
			problem:     speedhttp.Problem{Status: http.StatusGatewayTimeout, Detail: "gateway timeout detail"},
			wantStatus:  http.StatusGatewayTimeout,
			wantMessage: "gateway timeout detail",
		},
		{
			name:        "invalid 0",
			problem:     speedhttp.Problem{Status: 0},
			wantStatus:  http.StatusInternalServerError,
			wantMessage: http.StatusText(http.StatusInternalServerError),
		},
		{
			name:        "invalid 99",
			problem:     speedhttp.Problem{Status: 99},
			wantStatus:  http.StatusInternalServerError,
			wantMessage: http.StatusText(http.StatusInternalServerError),
		},
		{
			name:        "invalid 600",
			problem:     speedhttp.Problem{Status: 600},
			wantStatus:  http.StatusInternalServerError,
			wantMessage: http.StatusText(http.StatusInternalServerError),
		},
	}

	dispatcher := startResponderAssembly(t, func(_ speedhttp.Endpoint, otel speedhttp.Endpoint, _ speedhttp.Dispatcher) {
		for i, c := range cases {
			c := c
			path := fmt.Sprintf("/otel/cases/%d", i)
			otel.Route(http.MethodPost, path, func(ctx *gin.Context) {
				speedhttp.Fail(ctx, c.problem)
			})
		}
		otel.Route(http.MethodPost, "/otel/v1/logs", func(ctx *gin.Context) {
			speedhttp.Fail(ctx, speedhttp.Problem{Status: http.StatusInternalServerError, Detail: "wrong method"})
		})
		otel.Route(http.MethodPost, "/otel/strip-headers", func(ctx *gin.Context) {
			header := ctx.Writer.Header()
			header.Set("X-Caller", "keep")
			header.Set("Content-Length", "1000")
			header.Set("Content-Encoding", "gzip")
			e := &apperr.Error{
				Code:   apperr.Conflict,
				Title:  "Conflict",
				Detail: "head moved",
				Cause:  errors.New("secret internal cause"),
				Extensions: apperr.Extensions{
					"next_base":        "abc123",
					"secret_extension": "secret-extension-value",
				},
				Headers: map[string]string{
					"Content-Type":     "text/plain",
					"Content-Length":   "999",
					"Content-Encoding": "gzip",
					"Retry-After":      "5",
					"X-Problem":        "yes",
				},
			}
			speedhttp.Fail(ctx, e.Problem())
		})
	})

	for i, c := range cases {
		c := c
		path := fmt.Sprintf("/otel/cases/%d", i)
		t.Run(c.name, func(t *testing.T) {
			recorder := dispatchResponderRequest(t, dispatcher, apperr.OTLPEndpointName, http.MethodPost, path)
			decodeOTLPStatusResponse(t, recorder, c.wantStatus, c.wantMessage)
			body := recorder.Body.Bytes()
			for _, token := range c.forbidden {
				if bytes.Contains(body, []byte(token)) {
					t.Errorf("body contains forbidden text %q: %x", token, body)
				}
			}
		})
	}

	t.Run("unmatched otel path", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, apperr.OTLPEndpointName, http.MethodPost, "/otel/v1/missing")
		decodeOTLPStatusResponse(t, recorder, http.StatusNotFound, http.StatusText(http.StatusNotFound))
	})

	t.Run("method not allowed on otel path", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, apperr.OTLPEndpointName, http.MethodGet, "/otel/v1/logs")
		decodeOTLPStatusResponse(t, recorder, http.StatusMethodNotAllowed, http.StatusText(http.StatusMethodNotAllowed))
	})

	t.Run("error headers preserved and representation headers stripped", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, apperr.OTLPEndpointName, http.MethodPost, "/otel/strip-headers")
		decodeOTLPStatusResponse(t, recorder, http.StatusConflict, "head moved")
		for name, want := range map[string]string{
			"Content-Type": "application/x-protobuf",
			"Retry-After":  "5",
			"X-Problem":    "yes",
			"X-Caller":     "keep",
		} {
			if got := recorder.Header().Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
		for _, name := range []string{"Content-Length", "Content-Encoding"} {
			if got := recorder.Header().Get(name); got != "" {
				t.Errorf("header %s = %q, want removed", name, got)
			}
		}
		body := recorder.Body.Bytes()
		for _, token := range []string{"secret internal cause", "abc123", "secret_extension", "secret-extension-value", "next_base", "urn:devflow:conflict"} {
			if bytes.Contains(body, []byte(token)) {
				t.Errorf("body contains forbidden text %q: %x", token, body)
			}
		}
	})
}

// TestResponderKeepsProblemJSONOnOtherEndpointsAndWithoutEntry checks that non-otel endpoints and requests without an entry keep problem+json.
func TestResponderKeepsProblemJSONOnOtherEndpointsAndWithoutEntry(t *testing.T) {
	dispatcher := startResponderAssembly(t, func(test, _ speedhttp.Endpoint, _ speedhttp.Dispatcher) {
		test.Route(http.MethodGet, "/problem", func(c *gin.Context) {
			e := &apperr.Error{
				Code:       apperr.InvalidState,
				Title:      "landing result is unknown",
				Detail:     "state changed",
				Extensions: apperr.Extensions{"landing_segment_id": "seg-1"},
				Headers:    map[string]string{"Retry-After": "4", "X-Problem": "yes"},
			}
			speedhttp.Fail(c, e.Problem())
		})
		test.Route(http.MethodGet, "/normalize", func(c *gin.Context) {
			speedhttp.Fail(c, speedhttp.Problem{
				Status: 600,
				Title:  "out of range title",
				Detail: "out of range detail",
				Cause: &apperr.Error{
					Code:       apperr.Conflict,
					Extensions: apperr.Extensions{"extra": "kept"},
					Headers:    map[string]string{"Retry-After": "7", "X-Problem": "yes"},
				},
			})
		})
	})

	t.Run("test endpoint keeps problem json with extensions and headers", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, "test", http.MethodGet, "/problem")
		if recorder.Code != http.StatusConflict {
			t.Errorf("status = %d, want %d; body %s", recorder.Code, http.StatusConflict, recorder.Body.String())
		}
		for name, want := range map[string]string{
			"Content-Type": "application/problem+json",
			"Retry-After":  "4",
			"X-Problem":    "yes",
		} {
			if got := recorder.Header().Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
		want := map[string]any{
			"type":               "urn:devflow:invalid-state",
			"title":              "landing result is unknown",
			"status":             float64(http.StatusConflict),
			"detail":             "state changed",
			"landing_segment_id": "seg-1",
		}
		if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})

	t.Run("test endpoint normalizes illegal status", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, "test", http.MethodGet, "/normalize")
		if recorder.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want %d; body %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
		}
		for name, want := range map[string]string{
			"Content-Type": "application/problem+json",
			"Retry-After":  "7",
			"X-Problem":    "yes",
		} {
			if got := recorder.Header().Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
		want := map[string]any{
			"type":   "about:blank",
			"title":  "out of range title",
			"status": float64(http.StatusInternalServerError),
			"detail": "out of range detail",
			"extra":  "kept",
		}
		if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})

	t.Run("direct responder and WriteError without entry keep problem json", func(t *testing.T) {
		e := &apperr.Error{
			Code:       apperr.InvalidState,
			Title:      "landing result is unknown",
			Detail:     "state changed",
			Extensions: apperr.Extensions{"landing_segment_id": "seg-1"},
			Headers:    map[string]string{"Retry-After": "4", "X-Problem": "yes"},
		}
		p := e.Problem()
		request := httptest.NewRequest(http.MethodPost, "/things", nil)

		direct := httptest.NewRecorder()
		apperr.Responder{}.RespondError(direct, request, p)
		delegated := httptest.NewRecorder()
		apperr.WriteError(delegated, request, p)

		if direct.Code != http.StatusConflict {
			t.Errorf("status = %d, want %d", direct.Code, http.StatusConflict)
		}
		if got := direct.Header().Get("Content-Type"); got != "application/problem+json" {
			t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
		}
		if got := direct.Header().Get("Retry-After"); got != "4" {
			t.Errorf("Retry-After = %q, want %q", got, "4")
		}
		want := map[string]any{
			"type":               "urn:devflow:invalid-state",
			"title":              "landing result is unknown",
			"status":             float64(http.StatusConflict),
			"detail":             "state changed",
			"landing_segment_id": "seg-1",
		}
		if got := decodeResponderBody(t, direct.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
		if delegated.Code != direct.Code {
			t.Errorf("WriteError status = %d, want %d", delegated.Code, direct.Code)
		}
		if !reflect.DeepEqual(delegated.Header(), direct.Header()) {
			t.Errorf("WriteError headers = %v, want %v", delegated.Header(), direct.Header())
		}
		if !bytes.Equal(delegated.Body.Bytes(), direct.Body.Bytes()) {
			t.Errorf("WriteError body = %q, want %q", delegated.Body.String(), direct.Body.String())
		}
	})
}

func relayDerivedResponse(c *gin.Context, recorder *httptest.ResponseRecorder, err error) {
	if err != nil {
		c.String(http.StatusInternalServerError, "derived dispatch: %v", err)
		return
	}
	for name, values := range recorder.Header() {
		for _, value := range values {
			c.Writer.Header().Add(name, value)
		}
	}
	c.Writer.WriteHeader(recorder.Code)
	_, _ = c.Writer.Write(recorder.Body.Bytes())
}

// TestResponderDerivedDispatchKeepsEntryEndpointShape checks that an in-process derived request reports its source entry endpoint and keeps that endpoint's error shape.
func TestResponderDerivedDispatchKeepsEntryEndpointShape(t *testing.T) {
	dispatcher := startResponderAssembly(t, func(test, otel speedhttp.Endpoint, dispatcher speedhttp.Dispatcher) {
		test.Route(http.MethodGet, "/derive-to-otel", func(c *gin.Context) {
			recorder := httptest.NewRecorder()
			inner := httptest.NewRequest(http.MethodPost, "/otel/derived-fail", nil)
			err := dispatcher.Dispatch(c.Request.Context(), apperr.OTLPEndpointName, recorder, inner)
			relayDerivedResponse(c, recorder, err)
		})
		otel.Route(http.MethodPost, "/otel/derived-fail", func(c *gin.Context) {
			entry, ok := speedhttp.EntryOf(c.Request.Context())
			c.Header("X-Inner-Entry-Endpoint", entry.Endpoint)
			c.Header("X-Inner-Entry-Derived", fmt.Sprintf("%t", entry.Derived))
			c.Header("X-Inner-Entry-Present", fmt.Sprintf("%t", ok))
			speedhttp.Fail(c, speedhttp.Problem{Status: http.StatusServiceUnavailable, Detail: "derived otel failure"})
		})
		otel.Route(http.MethodPost, "/otel/derive-to-otel", func(c *gin.Context) {
			recorder := httptest.NewRecorder()
			inner := httptest.NewRequest(http.MethodPost, "/otel/derived-fail", nil)
			err := dispatcher.Dispatch(c.Request.Context(), apperr.OTLPEndpointName, recorder, inner)
			relayDerivedResponse(c, recorder, err)
		})
	})

	t.Run("from test endpoint", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, "test", http.MethodGet, "/derive-to-otel")
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want %d; body %s", recorder.Code, http.StatusServiceUnavailable, recorder.Body.String())
		}
		if got := recorder.Header().Get("Content-Type"); got != "application/problem+json" {
			t.Errorf("Content-Type = %q, want %q", got, "application/problem+json")
		}
		for name, want := range map[string]string{
			"X-Inner-Entry-Endpoint": "test",
			"X-Inner-Entry-Derived":  "true",
			"X-Inner-Entry-Present":  "true",
		} {
			if got := recorder.Header().Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
		want := map[string]any{
			"type":   "about:blank",
			"title":  http.StatusText(http.StatusServiceUnavailable),
			"status": float64(http.StatusServiceUnavailable),
			"detail": "derived otel failure",
		}
		if got := decodeResponderBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})

	t.Run("from otel endpoint", func(t *testing.T) {
		recorder := dispatchResponderRequest(t, dispatcher, apperr.OTLPEndpointName, http.MethodPost, "/otel/derive-to-otel")
		decodeOTLPStatusResponse(t, recorder, http.StatusServiceUnavailable, "derived otel failure")
		for name, want := range map[string]string{
			"X-Inner-Entry-Endpoint": apperr.OTLPEndpointName,
			"X-Inner-Entry-Derived":  "true",
			"X-Inner-Entry-Present":  "true",
		} {
			if got := recorder.Header().Get(name); got != want {
				t.Errorf("header %s = %q, want %q", name, got, want)
			}
		}
	})
}
