package apperr

import (
	"encoding/json"
	"errors"
	"mime"
	"strings"

	speedhttp "github.com/vislake/speed/pkg/http"
)

// MediaType is the media type of a problem document response.
const MediaType = "application/problem+json"

// Document is a decoded problem document.
type Document struct {
	Type     string
	Title    string
	Status   int
	Detail   string
	Instance string
	Ext      Extensions
}

// IsProblemMediaType reports whether contentType is the problem media type, accepting case differences and parameters.
func IsProblemMediaType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && strings.EqualFold(mediaType, MediaType)
}

// DecodeDocument decodes body as a JSON problem document object. It returns false for non-object or invalid JSON and for a document without type, title, status or detail. Non-reserved top-level members become Ext, which is nil when none exist.
func DecodeDocument(body []byte) (Document, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return Document{}, false
	}
	var doc Document
	for key, raw := range members {
		var err error
		switch key {
		case "type":
			err = json.Unmarshal(raw, &doc.Type)
		case "title":
			err = json.Unmarshal(raw, &doc.Title)
		case "status":
			err = json.Unmarshal(raw, &doc.Status)
		case "detail":
			err = json.Unmarshal(raw, &doc.Detail)
		case "instance":
			err = json.Unmarshal(raw, &doc.Instance)
		default:
			if doc.Ext == nil {
				doc.Ext = make(Extensions)
			}
			var value any
			if err = json.Unmarshal(raw, &value); err == nil {
				doc.Ext[key] = value
			}
		}
		if err != nil {
			return Document{}, false
		}
	}
	if doc.Type == "" && doc.Title == "" && doc.Status == 0 && doc.Detail == "" {
		return Document{}, false
	}
	return doc, true
}

// ParseResponse decodes body as a problem document only when contentType is the problem media type.
func ParseResponse(contentType string, body []byte) (Document, bool) {
	if !IsProblemMediaType(contentType) {
		return Document{}, false
	}
	return DecodeDocument(body)
}

// ExtensionsOf returns the extension map of the *Error in p.Cause, directly or wrapped, or nil.
func ExtensionsOf(p speedhttp.Problem) Extensions {
	e := causeError(p.Cause)
	if e == nil {
		return nil
	}
	return e.Extensions
}

// Headers returns the response header map of the *Error in p.Cause, directly or wrapped, or nil.
func Headers(p speedhttp.Problem) map[string]string {
	e := causeError(p.Cause)
	if e == nil {
		return nil
	}
	return e.Headers
}

func causeError(cause error) *Error {
	if cause == nil {
		return nil
	}
	var e *Error
	if errors.As(cause, &e) && e != nil {
		return e
	}
	return nil
}
