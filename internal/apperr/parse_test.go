package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestMediaType checks the exported problem document media type.
func TestMediaType(t *testing.T) {
	t.Parallel()

	if apperr.MediaType != "application/problem+json" {
		t.Errorf("MediaType = %q, want %q", apperr.MediaType, "application/problem+json")
	}
}

// TestIsProblemMediaType checks accepted case and parameter forms and malformed content types.
func TestIsProblemMediaType(t *testing.T) {
	t.Parallel()

	for _, contentType := range []string{
		"application/problem+json",
		"application/problem+json; charset=utf-8",
		"application/problem+json;charset=utf-8",
		"APPLICATION/PROBLEM+JSON",
		"Application/Problem+Json; Charset=UTF-8",
	} {
		contentType := contentType
		t.Run("accepted/"+contentType, func(t *testing.T) {
			t.Parallel()

			if !apperr.IsProblemMediaType(contentType) {
				t.Errorf("IsProblemMediaType(%q) = false, want true", contentType)
			}
		})
	}
	for _, contentType := range []string{
		"",
		"application/json",
		"application/problem+xml",
		"text/plain",
		"application/problem+json/extra",
		"application/problem+json extra",
		"application/problem+json; charset",
		"application/problem+json; charset=\"utf-8",
		"application/problem+json;; charset=utf-8",
	} {
		contentType := contentType
		t.Run("rejected/"+contentType, func(t *testing.T) {
			t.Parallel()

			if apperr.IsProblemMediaType(contentType) {
				t.Errorf("IsProblemMediaType(%q) = true, want false", contentType)
			}
		})
	}
}

// TestDecodeDocument checks document fields, extension copying and present and invalid bodies.
func TestDecodeDocument(t *testing.T) {
	t.Parallel()

	valid := []struct {
		name string
		body string
		want apperr.Document
	}{
		{
			name: "all reserved fields and extensions",
			body: `{"type":"urn:devflow:not-found","title":"Not Found","status":404,"detail":"missing","instance":"/items/1","trace":"abc","attempts":3,"nested":{"a":true}}`,
			want: apperr.Document{
				Type:     "urn:devflow:not-found",
				Title:    "Not Found",
				Status:   http.StatusNotFound,
				Detail:   "missing",
				Instance: "/items/1",
				Ext: apperr.Extensions{
					"trace":    "abc",
					"attempts": float64(3),
					"nested":   map[string]any{"a": true},
				},
			},
		},
		{
			name: "type only",
			body: `{"type":"urn:devflow:internal"}`,
			want: apperr.Document{Type: "urn:devflow:internal"},
		},
		{
			name: "title only",
			body: `{"title":"only title"}`,
			want: apperr.Document{Title: "only title"},
		},
		{
			name: "status only",
			body: `{"status":503}`,
			want: apperr.Document{Status: http.StatusServiceUnavailable},
		},
		{
			name: "detail only",
			body: `{"detail":"only detail"}`,
			want: apperr.Document{Detail: "only detail"},
		},
		{
			name: "instance with type has no extensions",
			body: ` { "type": "urn:devflow:conflict", "instance": "/targets/main" } `,
			want: apperr.Document{Type: "urn:devflow:conflict", Instance: "/targets/main"},
		},
		{
			name: "null reserved members",
			body: `{"type":"urn:devflow:timeout","status":null,"detail":null,"instance":null}`,
			want: apperr.Document{Type: "urn:devflow:timeout"},
		},
	}
	for _, tc := range valid {
		tc := tc
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := apperr.DecodeDocument([]byte(tc.body))
			if !ok {
				t.Fatalf("DecodeDocument(%s) = false, want true", tc.body)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DecodeDocument(%s) = %+v, want %+v", tc.body, got, tc.want)
			}
		})
	}

	for _, body := range []string{
		"",
		"   ",
		"null",
		"[]",
		`[{"type":"urn:devflow:not-found"}]`,
		`"string"`,
		"123",
		"true",
		"{",
		`{"type":}`,
		`{"type":"urn:devflow:not-found"} trailing`,
		`{"type":"urn:devflow:not-found"}{"type":"urn:devflow:internal"}`,
		"{}",
		`{"status":0}`,
		`{"type":""}`,
		`{"title":""}`,
		`{"detail":""}`,
		`{"instance":"/items/1"}`,
		`{"type":"","title":"","status":0,"detail":""}`,
		`{"type":"","title":"","status":0,"detail":"","instance":"/items/1","trace":"abc"}`,
		`{"type":123}`,
		`{"title":[]}`,
		`{"status":"404"}`,
		`{"status":404.5}`,
		`{"detail":{}}`,
		`{"instance":5}`,
	} {
		body := body
		t.Run("invalid/"+body, func(t *testing.T) {
			t.Parallel()

			got, ok := apperr.DecodeDocument([]byte(body))
			if ok || !reflect.DeepEqual(got, apperr.Document{}) {
				t.Errorf("DecodeDocument(%q) = (%+v, %v), want zero document and false", body, got, ok)
			}
		})
	}
}

// TestParseResponse checks that parsing requires the problem media type before decoding the body.
func TestParseResponse(t *testing.T) {
	t.Parallel()

	body := []byte(`{"type":"urn:devflow:not-found","title":"Not Found","status":404,"detail":"missing","latest_cursor":7}`)
	want := apperr.Document{
		Type:   "urn:devflow:not-found",
		Title:  "Not Found",
		Status: http.StatusNotFound,
		Detail: "missing",
		Ext:    apperr.Extensions{"latest_cursor": float64(7)},
	}
	for _, contentType := range []string{
		"application/problem+json",
		"APPLICATION/PROBLEM+JSON; charset=utf-8",
	} {
		got, ok := apperr.ParseResponse(contentType, body)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseResponse(%q) = (%+v, %v), want (%+v, true)", contentType, got, ok, want)
		}
	}
	for _, tc := range []struct {
		name        string
		contentType string
		body        []byte
	}{
		{"json media type", "application/json", body},
		{"empty media type", "", body},
		{"malformed media type", "application/problem+json; charset", body},
		{"invalid body", "application/problem+json", []byte("{")},
		{"empty body", "application/problem+json", nil},
		{"absent members", "application/problem+json", []byte(`{"instance":"/x"}`)},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := apperr.ParseResponse(tc.contentType, tc.body)
			if ok || !reflect.DeepEqual(got, apperr.Document{}) {
				t.Errorf("ParseResponse(%q, %q) = (%+v, %v), want zero document and false", tc.contentType, tc.body, got, ok)
			}
		})
	}
}

// TestExtensionsAndHeadersReturnOriginalMaps checks that the accessors return the original maps through direct and wrapped causes.
func TestExtensionsAndHeadersReturnOriginalMaps(t *testing.T) {
	t.Parallel()

	makeError := func() *apperr.Error {
		return &apperr.Error{
			Code:       apperr.Conflict,
			Extensions: apperr.Extensions{"next_base": "abc123", "latest_cursor": 7},
			Headers:    map[string]string{"Retry-After": "3"},
		}
	}
	causes := []struct {
		name  string
		cause func(*apperr.Error) error
	}{
		{"direct error", func(e *apperr.Error) error { return e }},
		{"wrapped once", func(e *apperr.Error) error { return fmt.Errorf("submit: %w", e) }},
		{"wrapped twice", func(e *apperr.Error) error { return fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", e)) }},
		{"joined error", func(e *apperr.Error) error { return errors.Join(errors.New("other"), e) }},
		{"problem metadata carrier", func(e *apperr.Error) error { return apperr.Problem(e).Cause }},
	}
	for _, tc := range causes {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := makeError()
			p := speedhttp.Problem{Status: e.StatusCode(), Cause: tc.cause(e)}

			ext := apperr.ExtensionsOf(p)
			if !reflect.DeepEqual(ext, e.Extensions) {
				t.Fatalf("ExtensionsOf() = %v, want %v", ext, e.Extensions)
			}
			ext["probe"] = true
			if _, ok := e.Extensions["probe"]; !ok {
				t.Error("ExtensionsOf() returned a copy rather than the original map")
			}

			headers := apperr.Headers(p)
			if !reflect.DeepEqual(headers, e.Headers) {
				t.Fatalf("Headers() = %v, want %v", headers, e.Headers)
			}
			headers["X-Probe"] = "yes"
			if _, ok := e.Headers["X-Probe"]; !ok {
				t.Error("Headers() returned a copy rather than the original map")
			}
		})
	}

	t.Run("one map absent", func(t *testing.T) {
		t.Parallel()

		onlyExt := &apperr.Error{Code: apperr.Conflict, Extensions: apperr.Extensions{"a": 1}}
		if got := apperr.ExtensionsOf(speedhttp.Problem{Cause: onlyExt}); !reflect.DeepEqual(got, onlyExt.Extensions) {
			t.Errorf("ExtensionsOf() = %v, want %v", got, onlyExt.Extensions)
		}
		if got := apperr.Headers(speedhttp.Problem{Cause: onlyExt}); got != nil {
			t.Errorf("Headers() = %v, want nil", got)
		}

		onlyHeaders := &apperr.Error{Code: apperr.Conflict, Headers: map[string]string{"Retry-After": "1"}}
		if got := apperr.ExtensionsOf(speedhttp.Problem{Cause: onlyHeaders}); got != nil {
			t.Errorf("ExtensionsOf() = %v, want nil", got)
		}
		if got := apperr.Headers(speedhttp.Problem{Cause: onlyHeaders}); !reflect.DeepEqual(got, onlyHeaders.Headers) {
			t.Errorf("Headers() = %v, want %v", got, onlyHeaders.Headers)
		}
	})
}

// TestExtensionsAndHeadersReturnNilWithoutError checks that the accessors return nil without a non-nil *Error carrying a map.
func TestExtensionsAndHeadersReturnNilWithoutError(t *testing.T) {
	t.Parallel()

	plain := &apperr.Error{Code: apperr.Conflict}
	var typedNil *apperr.Error
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"nil cause", nil},
		{"ordinary error", errors.New("plain failure")},
		{"wrapped ordinary error", fmt.Errorf("outer: %w", errors.New("plain failure"))},
		{"error with nil maps", plain},
		{"wrapped error with nil maps", fmt.Errorf("outer: %w", plain)},
		{"typed nil error", typedNil},
		{"wrapped typed nil error", fmt.Errorf("outer: %w", typedNil)},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := speedhttp.Problem{Status: http.StatusInternalServerError, Cause: tc.cause}
			if got := apperr.ExtensionsOf(p); got != nil {
				t.Errorf("ExtensionsOf() = %v, want nil", got)
			}
			if got := apperr.Headers(p); got != nil {
				t.Errorf("Headers() = %v, want nil", got)
			}
		})
	}
}
