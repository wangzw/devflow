package apperr

import (
	"encoding/json"
	"errors"
	nethttp "net/http"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// Responder writes problem documents, including extensions and headers of an *Error Cause.
type Responder struct{}

type problemBody struct {
	Type     string `json:"type"`
	Title    string `json:"title,omitempty"`
	Status   int    `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
}

// RespondError writes p to w with the default problem shape, merged extensions and headers.
func (Responder) RespondError(w nethttp.ResponseWriter, _ *nethttp.Request, p speedhttp.Problem) {
	ext, headers := problemMetadata(p)
	header := w.Header()
	for name, value := range headers {
		header.Set(name, value)
	}
	header.Del("Content-Length")
	header.Del("Content-Encoding")

	status := p.Status
	if status < nethttp.StatusOK || status > 599 {
		status = nethttp.StatusInternalServerError
	}
	body := problemBody{Type: p.Type, Title: p.Title, Status: status, Detail: p.Detail, Instance: p.Instance}
	if body.Type == "" {
		body.Type = "about:blank"
	}
	if body.Title == "" {
		body.Title = nethttp.StatusText(status)
	}

	encoded := encodeBody(body, ext)
	header.Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

// WriteError writes p through the single problem responder for raw handlers.
func WriteError(w nethttp.ResponseWriter, r *nethttp.Request, p speedhttp.Problem) {
	Responder{}.RespondError(w, r, p)
}

func encodeBody(body problemBody, ext Extensions) []byte {
	merged := make(map[string]any, 5+len(ext))
	hasExtension := false
	for key, value := range ext {
		if isReservedField(key) {
			continue
		}
		merged[key] = value
		hasExtension = true
	}
	if !hasExtension {
		encoded, _ := json.Marshal(body)
		return encoded
	}
	merged["type"] = body.Type
	merged["status"] = body.Status
	if body.Title != "" {
		merged["title"] = body.Title
	}
	if body.Detail != "" {
		merged["detail"] = body.Detail
	}
	if body.Instance != "" {
		merged["instance"] = body.Instance
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		encoded, _ = json.Marshal(body)
	}
	return encoded
}

func isReservedField(key string) bool {
	switch key {
	case "type", "title", "status", "detail", "instance":
		return true
	default:
		return false
	}
}

func problemMetadata(p speedhttp.Problem) (Extensions, map[string]string) {
	if p.Cause == nil {
		return nil, nil
	}
	var e *Error
	if errors.As(p.Cause, &e) && e != nil && (len(e.Extensions) > 0 || len(e.Headers) > 0) {
		return e.Extensions, e.Headers
	}
	return nil, nil
}
