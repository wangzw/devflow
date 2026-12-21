package fakegithub

import "net/http"

// HookPoint identifies when a request hook runs relative to handler side
// effects.
type HookPoint int

const (
	// HookBefore runs before the endpoint handler applies side effects.
	HookBefore HookPoint = iota
	// HookAfter runs after the endpoint handler applied side effects and
	// before the response is written.
	HookAfter
)

type hookEntry struct {
	endpoint string
	point    HookPoint
	hook     func() bool
}

// AbortAt registers hook at point for requests matching the "<METHOD>
// <path-pattern>" endpoint specification, which may be empty to match every
// modelled request. When hook returns true the request is aborted without
// applying endpoint side effects (HookBefore) or without writing the response
// (HookAfter).
func (s *Server) AbortAt(endpoint string, point HookPoint, hook func() bool) {
	if hook == nil {
		return
	}
	s.hooksMu.Lock()
	s.hooks = append(s.hooks, hookEntry{endpoint: endpoint, point: point, hook: hook})
	s.hooksMu.Unlock()
}

// KillAt registers hook that runs at point for matching requests. Unmodelled
// requests and requests rejected before or by the handler (which skip
// HookAfter) do not run the hook.
func (s *Server) KillAt(endpoint string, point HookPoint, hook func()) {
	if hook == nil {
		return
	}
	s.AbortAt(endpoint, point, func() bool {
		hook()
		return false
	})
}

// KillOn registers hook that runs before matching endpoint side effects; it
// is equivalent to KillAt(endpoint, HookBefore, hook).
func (s *Server) KillOn(endpoint string, hook func()) {
	s.KillAt(endpoint, HookBefore, hook)
}

func (s *Server) runHooks(req *http.Request, point HookPoint) bool {
	s.hooksMu.Lock()
	entries := append([]hookEntry(nil), s.hooks...)
	s.hooksMu.Unlock()
	if len(entries) == 0 {
		return false
	}
	var paths []string
	aborted := false
	for _, entry := range entries {
		if entry.point != point {
			continue
		}
		if entry.endpoint != "" {
			if paths == nil {
				paths = s.endpointPaths(req)
			}
			if !endpointMatches(entry.endpoint, req.Method, paths) {
				continue
			}
		}
		if entry.hook() {
			aborted = true
		}
	}
	return aborted
}
