package fakegithub

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// RemoteBridge backs ref reads, updates and deletes for a writable
// repository. ref accepts an unqualified branch name or a full refs/heads/
// name; returned refs are normalised by the bridge.
type RemoteBridge interface {
	// RemoteHead returns the commit at ref and whether ref exists.
	RemoteHead(ref string) (sha string, ok bool)
	// UpdateRemoteRef fast-forwards ref to sha or returns an error.
	UpdateRemoteRef(ref, sha string) error
	// DeleteRemoteRef deletes ref or returns an error.
	DeleteRemoteRef(ref string) error
}

// RemoteComparer compares two commits in the remote repository. relation is
// "identical", "ahead", "behind" or "diverged"; found is false when either
// commit is missing.
type RemoteComparer interface {
	// CompareRemoteCommits returns relation relative to base, whether both
	// commits exist, and any remote error.
	CompareRemoteCommits(base, head string) (relation string, found bool, err error)
}

// RefUpdateFailure is a RemoteBridge ref-update error that classifies the
// rejection.
type RefUpdateFailure interface {
	error
	// IsNotFastForward reports a non-fast-forward update.
	IsNotFastForward() bool
	// IsRefNotFound reports a missing ref.
	IsRefNotFound() bool
}

// EnableWrites enables non-GET requests for an existing project. It fails the
// test when the project has no repository set by SetRepo.
func (s *Server) EnableWrites(project string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	repo := s.repoForSet(project, "EnableWrites")
	if repo == nil {
		return
	}
	repo.writeEnabled = true
}

// DisableWrites disables non-GET requests for project. Projects without a
// repository remain disabled.
func (s *Server) DisableWrites(project string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	id, ok := s.byName[strings.ToLower(project)]
	if !ok {
		return
	}
	s.repos[id].writeEnabled = false
}

// WritesEnabled reports whether non-GET requests are enabled for project.
func (s *Server) WritesEnabled(project string) bool {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	id, ok := s.byName[strings.ToLower(project)]
	if !ok {
		return false
	}
	return s.repos[id].writeEnabled
}

// writeRoute registers handle for method under both
// /repos/{owner}/{repo}<path> and /repositories/{id}<path>. Non-GET routes
// are reachable only for projects whose writes are enabled. handle runs while
// the server holds its repository lock, with the captured request body
// restored on req.Body; it must not call Server setter methods.
func (s *Server) writeRoute(method, path string, handle func(r *repository, req *http.Request) reply) {
	method = strings.ToUpper(method)
	if method == "" || method == http.MethodGet || method == http.MethodHead {
		s.t.Fatalf("fakegithub: writeRoute: method %q is not a write method", method)
		return
	}
	s.routeWithCanonical(method, path, path, handle)
}

// routeWithCanonical registers method, path and handle with a canonical route
// suffix used for Request.Route. path uses http.ServeMux wildcard syntax;
// canonical may use richer placeholders such as {base}...{head} and defaults
// to path when empty.
func (s *Server) routeWithCanonical(method, path, canonical string, handle func(r *repository, req *http.Request) reply) {
	method = strings.ToUpper(method)
	if canonical == "" {
		canonical = path
	}
	s.routeMu.Lock()
	if s.routeCanonical == nil {
		s.routeCanonical = map[string]string{}
	}
	s.routeCanonical[method+" "+path] = canonical
	s.routeMu.Unlock()
	s.mux.HandleFunc(method+" /repos/{owner}/{repo}"+path, s.routeHandler(handle, false))
	s.mux.HandleFunc(method+" /repositories/{repo_id}"+path, s.routeHandler(handle, true))
}

func captureRequestBody(req *http.Request) []byte {
	if req.Body == nil {
		return nil
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || len(body) == 0 {
		return nil
	}
	return body
}

func (s *Server) matchRequest(req *http.Request) (modelled bool, route string) {
	_, pattern := s.mux.Handler(req)
	patternMethod, patternPath, ok := parseRoutePattern(pattern)
	if !ok {
		return false, ""
	}
	suffix, byID, ok := projectRouteSuffix(patternPath)
	if !ok {
		return false, ""
	}
	canonicalSuffix := normalizeRouteSuffix(s.canonicalSuffix(patternMethod, suffix))
	segments := requestPathSegments(req)

	var (
		owner, repoName, idText string
		repo                    *repository
		writeEnabled            bool
	)
	if byID {
		if len(segments) > 1 {
			idText = segments[1]
		}
	} else if len(segments) > 2 {
		owner, repoName = segments[1], segments[2]
	}

	s.repoMu.Lock()
	if byID {
		if id, err := strconv.ParseInt(idText, 10, 64); err == nil {
			repo = s.repos[id]
		}
	} else {
		key := strings.ToLower(owner + "/" + repoName)
		if id, exists := s.byName[key]; exists {
			repo = s.repos[id]
		} else if id, exists := s.redirects[key]; exists {
			repo = s.repos[id]
		}
	}
	if repo != nil {
		repoName = repo.name
		writeEnabled = repo.writeEnabled
	}
	s.repoMu.Unlock()

	if repo != nil {
		route = "/repos/" + repoName + canonicalSuffix
	} else if byID {
		route = "/repositories/" + idText + canonicalSuffix
	} else {
		route = "/repos/" + owner + "/" + repoName + canonicalSuffix
	}

	if req.Method == http.MethodGet {
		if patternMethod != http.MethodGet {
			return false, ""
		}
		return true, route
	}
	if patternMethod != req.Method || repo == nil || !writeEnabled {
		return false, ""
	}
	return true, route
}

func parseRoutePattern(pattern string) (method, path string, ok bool) {
	if strings.HasPrefix(pattern, "/") {
		return "", "", false
	}
	method, path, ok = strings.Cut(pattern, " ")
	if !ok || !strings.HasPrefix(path, "/") {
		return "", "", false
	}
	return method, path, true
}

func projectRouteSuffix(patternPath string) (suffix string, byID, ok bool) {
	const (
		reposPrefix = "/repos/{owner}/{repo}"
		idPrefix    = "/repositories/{repo_id}"
	)
	switch {
	case patternPath == reposPrefix || strings.HasPrefix(patternPath, reposPrefix+"/"):
		return strings.TrimPrefix(patternPath, reposPrefix), false, true
	case patternPath == idPrefix || strings.HasPrefix(patternPath, idPrefix+"/"):
		return strings.TrimPrefix(patternPath, idPrefix), true, true
	default:
		return "", false, false
	}
}

func requestPathSegments(req *http.Request) []string {
	trimmed := strings.TrimPrefix(req.URL.EscapedPath(), "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	out := make([]string, len(parts))
	for i, part := range parts {
		if decoded, err := url.PathUnescape(part); err == nil {
			out[i] = decoded
		} else {
			out[i] = part
		}
	}
	return out
}

func (s *Server) canonicalSuffix(method, suffix string) string {
	s.routeMu.RLock()
	canonical, ok := s.routeCanonical[method+" "+suffix]
	s.routeMu.RUnlock()
	if ok && canonical != "" {
		return canonical
	}
	return suffix
}

// normalizeRouteSuffix turns ServeMux multi-segment wildcards such as
// {branch...} into canonical {branch} placeholders without altering other
// template segments such as {base}...{head}.
func normalizeRouteSuffix(suffix string) string {
	if suffix == "" {
		return ""
	}
	parts := strings.Split(suffix, "/")
	for i, part := range parts {
		if len(part) > 5 && strings.HasPrefix(part, "{") && strings.HasSuffix(part, "...}") {
			name := part[1 : len(part)-4]
			if name != "" && !strings.ContainsAny(name, "{}") {
				parts[i] = "{" + name + "}"
			}
		}
	}
	return strings.Join(parts, "/")
}
