package github

import (
	"reflect"
	"sync"

	"github.com/vislake/speed/pkg/log"
)

const githubShapeRuleName = "github-token-shape"

var (
	registeredRedactionsMu sync.Mutex
	registeredRedactions   []log.Redaction
)

// RegisterRedaction registers the fixed GitHub token-shape matcher on redaction
// once per Redaction instance. A nil redaction is ignored. Per-call secrets
// from Redact are never registered here.
func RegisterRedaction(redaction log.Redaction) {
	if isNilRedaction(redaction) {
		return
	}
	registeredRedactionsMu.Lock()
	defer registeredRedactionsMu.Unlock()
	for _, existing := range registeredRedactions {
		if sameRedaction(existing, redaction) {
			return
		}
	}
	registeredRedactions = append(registeredRedactions, redaction)
	redaction.AddPattern(githubShapeRuleName, githubTokenMatcher)
}

func isNilRedaction(redaction log.Redaction) bool {
	if redaction == nil {
		return true
	}
	value := reflect.ValueOf(redaction)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return value.IsNil()
	}
	return false
}

func sameRedaction(a, b log.Redaction) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb {
		return false
	}
	if ta.Comparable() {
		return a == b
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	switch va.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Slice, reflect.UnsafePointer:
		return va.Pointer() == vb.Pointer()
	default:
		return reflect.DeepEqual(a, b)
	}
}
