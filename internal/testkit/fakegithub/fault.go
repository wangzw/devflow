package fakegithub

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	faultAuth        = "auth"
	faultRateLimit   = "rate-limit"
	faultServerError = "server-error"
	faultTimeout     = "timeout"
	faultPageFailure = "page-failure"
)

// Fault describes a failure Fail injects into matching modelled requests,
// including enabled writes. A zero Fault clears the current fault; Kind must
// otherwise be one of these:
//
//   - auth answers 401 with message "Bad credentials".
//   - rate-limit answers 429 with retry-after when RetryAfter is positive, 403
//     with x-ratelimit-remaining 0 and the SetQuota reset time when RetryAfter
//     is zero, or 403 without retry-after or x-ratelimit-reset when NoHint is
//     true.
//   - server-error answers 502.
//   - timeout does not answer until the client disconnects or the server
//     closes, then aborts the connection; the request stays recorded with
//     status 0.
//   - page-failure answers 502 to the next request on the same path after a
//     matching list read answers a full page of per_page items, whether the
//     page is answered 200 or 304.
//
// Times is the number of failed requests after which the fault expires; zero
// lasts until another Fail call.
//
// Faults queued with Inject use Endpoint, Status, Body, Headers, Delay and
// ApplyThenFail instead of Kind.
type Fault struct {
	// Kind is the failure type: auth, rate-limit, server-error, timeout or page-failure.
	Kind string
	// RetryAfter is the rate-limit wait; zero reports the quota reset time instead.
	RetryAfter time.Duration
	// NoHint makes rate-limit omit retry-after and x-ratelimit-reset and ignore RetryAfter.
	NoHint bool
	// Path restricts the fault to requests whose canonical /repos/<owner>/<repo>...
	// path starts with it by whole segments, case-insensitively; empty matches all.
	Path string
	// Times counts failed requests before the fault expires; zero lasts until cleared.
	Times int

	// Endpoint is a "<METHOD> <path-pattern>" specification used by Inject;
	// empty matches every modelled endpoint. Placeholders such as {owner},
	// {repo} or {run_id} match one path segment.
	Endpoint string
	// Status is the injected response status; zero defaults to 500.
	Status int
	// Body is the injected response body; empty uses a default fault message.
	Body string
	// Headers are extra response headers.
	Headers map[string]string
	// Delay is waited before the endpoint or fault responds.
	Delay time.Duration
	// ApplyThenFail runs the endpoint side effects before returning the fault.
	ApplyThenFail bool
}

// Fail replaces the fault injected into matching modelled requests. A zero
// Fault clears the current fault; an unknown Kind fails the test immediately.
// Unmodelled requests, including writes to projects without writes enabled,
// ignore the fault without consuming its Times.
func (s *Server) Fail(f Fault) {
	if !isZeroFault(f) && !knownFaultKind(f.Kind) {
		s.t.Fatalf("fakegithub: Fail: unknown fault kind %q", f.Kind)
		return
	}
	st := &s.fault
	st.mu.Lock()
	defer st.mu.Unlock()
	st.generation++
	st.failures = 0
	st.pending = map[string]bool{}
	st.kind = f.Kind
	st.retryAfter = f.RetryAfter
	st.noHint = f.NoHint
	st.path = f.Path
	st.times = f.Times
}

func knownFaultKind(kind string) bool {
	switch kind {
	case faultAuth, faultRateLimit, faultServerError, faultTimeout, faultPageFailure:
		return true
	default:
		return false
	}
}

func isZeroFault(f Fault) bool {
	return f.Kind == "" && f.RetryAfter == 0 && !f.NoHint && f.Path == "" && f.Times == 0 &&
		f.Endpoint == "" && f.Status == 0 && f.Body == "" && len(f.Headers) == 0 && f.Delay == 0 && !f.ApplyThenFail
}

type queuedFault struct {
	fault     Fault
	remaining int
}

func cloneFault(f Fault) Fault {
	out := f
	if f.Headers != nil {
		out.Headers = make(map[string]string, len(f.Headers))
		for key, value := range f.Headers {
			out.Headers[key] = value
		}
	}
	return out
}

// Inject queues a fault for the first matching modelled requests. Times counts
// matching requests; non-positive means once. Unmodelled requests do not
// consume queued faults.
func (s *Server) Inject(f Fault) {
	times := f.Times
	if times <= 0 {
		times = 1
	}
	entry := queuedFault{fault: cloneFault(f), remaining: times}
	s.faultQueueMu.Lock()
	s.faultQueue = append(s.faultQueue, entry)
	s.faultQueueMu.Unlock()
}

// ClearFaults removes all queued faults.
func (s *Server) ClearFaults() {
	s.faultQueueMu.Lock()
	s.faultQueue = nil
	s.faultQueueMu.Unlock()
}

// UnconsumedFaults returns copies of queued faults that still have remaining
// uses, with Times set to the remaining count.
func (s *Server) UnconsumedFaults() []Fault {
	s.faultQueueMu.Lock()
	defer s.faultQueueMu.Unlock()
	out := make([]Fault, 0, len(s.faultQueue))
	for _, entry := range s.faultQueue {
		if entry.remaining <= 0 {
			continue
		}
		fault := cloneFault(entry.fault)
		fault.Times = entry.remaining
		out = append(out, fault)
	}
	return out
}

func (s *Server) endpointPaths(req *http.Request) []string {
	canonical := s.canonicalPath(req.URL.Path)
	paths := []string{req.URL.Path}
	if canonical != req.URL.Path {
		paths = append(paths, canonical)
	}
	return paths
}

func (s *Server) consumeEndpointFault(req *http.Request) (Fault, bool) {
	paths := s.endpointPaths(req)
	s.faultQueueMu.Lock()
	defer s.faultQueueMu.Unlock()
	for i := range s.faultQueue {
		entry := &s.faultQueue[i]
		if entry.remaining <= 0 {
			continue
		}
		if entry.fault.Endpoint != "" && !endpointMatches(entry.fault.Endpoint, req.Method, paths) {
			continue
		}
		entry.remaining--
		return cloneFault(entry.fault), true
	}
	return Fault{}, false
}

func endpointMatches(spec, method string, paths []string) bool {
	fields := strings.Fields(spec)
	if len(fields) != 2 || !strings.EqualFold(fields[0], method) {
		return false
	}
	for _, path := range paths {
		if matchEndpointPath(fields[1], path) {
			return true
		}
	}
	return false
}

func matchEndpointPath(pattern, path string) bool {
	return matchEndpointSegments(splitPathSegments(pattern), splitPathSegments(path))
}

func matchEndpointSegments(pattern, path []string) bool {
	if len(pattern) == 0 {
		return len(path) == 0
	}
	segment := pattern[0]
	if name, ok := endpointPlaceholder(segment); ok {
		if multiSegmentEndpointPlaceholder(name) {
			for end := 1; end <= len(path); end++ {
				if path[end-1] == "" {
					break
				}
				if matchEndpointSegments(pattern[1:], path[end:]) {
					return true
				}
			}
			return false
		}
		if len(path) == 0 || path[0] == "" {
			return false
		}
		return matchEndpointSegments(pattern[1:], path[1:])
	}
	if strings.ContainsAny(segment, "{}") {
		if len(path) == 0 || path[0] == "" || !matchMixedEndpointSegment(segment, path[0]) {
			return false
		}
		return matchEndpointSegments(pattern[1:], path[1:])
	}
	if len(path) == 0 || !strings.EqualFold(segment, path[0]) {
		return false
	}
	return matchEndpointSegments(pattern[1:], path[1:])
}

func endpointPlaceholder(segment string) (string, bool) {
	if len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
		return "", false
	}
	name := segment[1 : len(segment)-1]
	if name == "" || strings.ContainsAny(name, "{}") {
		return "", false
	}
	return name, true
}

func multiSegmentEndpointPlaceholder(name string) bool {
	if strings.HasSuffix(name, "...") && len(name) > 3 && !strings.ContainsAny(name[1:], "{}") {
		return true
	}
	switch name {
	case "branch", "ref", "target":
		return true
	default:
		return false
	}
}

type endpointSegmentToken struct {
	literal string
	name    string
}

func parseEndpointSegmentTokens(pattern string) ([]endpointSegmentToken, bool) {
	var tokens []endpointSegmentToken
	for i := 0; i < len(pattern); {
		if pattern[i] == '{' {
			rel := strings.IndexByte(pattern[i+1:], '}')
			if rel <= 0 {
				return nil, false
			}
			name := pattern[i+1 : i+1+rel]
			if strings.ContainsAny(name, "{}") {
				return nil, false
			}
			tokens = append(tokens, endpointSegmentToken{name: name})
			i += rel + 2
			continue
		}
		next := strings.IndexByte(pattern[i:], '{')
		end := len(pattern)
		if next >= 0 {
			end = i + next
		}
		literal := pattern[i:end]
		if literal == "" || strings.ContainsAny(literal, "{}") {
			return nil, false
		}
		tokens = append(tokens, endpointSegmentToken{literal: literal})
		i = end
	}
	return tokens, len(tokens) > 0
}

func matchMixedEndpointSegment(pattern, segment string) bool {
	tokens, ok := parseEndpointSegmentTokens(pattern)
	if !ok {
		return false
	}
	hasPlaceholder := false
	for _, token := range tokens {
		if token.name != "" {
			hasPlaceholder = true
			break
		}
	}
	if !hasPlaceholder {
		return strings.EqualFold(pattern, segment)
	}
	return matchEndpointSegmentTokens(tokens, 0, segment)
}

func matchEndpointSegmentTokens(tokens []endpointSegmentToken, index int, rest string) bool {
	if index == len(tokens) {
		return rest == ""
	}
	token := tokens[index]
	if token.name != "" {
		if index == len(tokens)-1 {
			return rest != ""
		}
		for cut := 1; cut <= len(rest); cut++ {
			if matchEndpointSegmentTokens(tokens, index+1, rest[cut:]) {
				return true
			}
		}
		return false
	}
	if len(rest) < len(token.literal) || !strings.EqualFold(rest[:len(token.literal)], token.literal) {
		return false
	}
	return matchEndpointSegmentTokens(tokens, index+1, rest[len(token.literal):])
}

func faultResponse(f Fault) response {
	status := f.Status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	headers := make(http.Header)
	for key, value := range f.Headers {
		headers.Set(key, value)
	}
	bodyText := f.Body
	if bodyText == "" {
		bodyText = `{"message":"injected fault"}`
	}
	if headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json; charset=utf-8")
	}
	return response{
		status: status,
		body:   []byte(bodyText),
		header: headers,
	}
}

func (st *faultState) activeLocked() bool {
	return st.kind != "" && (st.times == 0 || st.failures < st.times)
}

func (st *faultState) armPage(key string, generation uint64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.generation != generation || st.kind != faultPageFailure || !st.activeLocked() {
		return
	}
	st.pending[key] = true
}

type pageWatch struct {
	state      *faultState
	generation uint64
	key        string
}

func (w *pageWatch) arm() {
	if w == nil {
		return
	}
	w.state.armPage(w.key, w.generation)
}

func (s *Server) injectFault(w http.ResponseWriter, req *http.Request) (answered bool, watch *pageWatch) {
	st := &s.fault
	canonical := s.canonicalPath(req.URL.Path)

	st.mu.Lock()
	if !st.activeLocked() {
		st.mu.Unlock()
		return false, nil
	}
	kind := st.kind
	if st.path != "" && !pathPrefixMatches(st.path, canonical) {
		st.mu.Unlock()
		return false, nil
	}
	if kind == faultPageFailure {
		key := pageFailureKey(canonical)
		if st.pending[key] {
			delete(st.pending, key)
			st.failures++
			st.mu.Unlock()
			s.writeResponse(w, errorResponse(http.StatusBadGateway, "Bad Gateway"))
			return true, nil
		}
		watch = &pageWatch{state: st, generation: st.generation, key: key}
		st.mu.Unlock()
		return false, watch
	}
	st.failures++
	retryAfter := st.retryAfter
	noHint := st.noHint
	st.mu.Unlock()

	switch kind {
	case faultAuth:
		s.writeResponse(w, errorResponse(http.StatusUnauthorized, "Bad credentials"))
	case faultRateLimit:
		s.writeRateLimitFault(w, retryAfter, noHint)
	case faultServerError:
		s.writeResponse(w, errorResponse(http.StatusBadGateway, "Bad Gateway"))
	case faultTimeout:
		select {
		case <-s.closing:
			panic(http.ErrAbortHandler)
		case <-req.Context().Done():
		}
	}
	return true, nil
}

func (s *Server) writeRateLimitFault(w http.ResponseWriter, retryAfter time.Duration, noHint bool) {
	switch {
	case noHint:
		rl := s.currentRateLimit()
		h := w.Header()
		h.Set("x-ratelimit-limit", strconv.Itoa(rl.limit))
		h.Set("x-ratelimit-remaining", strconv.Itoa(rl.remaining))
		writeJSONError(w, http.StatusForbidden, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")
	case retryAfter > 0:
		seconds := (retryAfter + time.Second - 1) / time.Second
		w.Header().Set("retry-after", strconv.FormatInt(int64(seconds), 10))
		s.writeResponse(w, errorResponse(http.StatusTooManyRequests, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."))
	default:
		rl := s.currentRateLimit()
		rl.remaining = 0
		writeRateLimitHeaders(w, rl)
		writeJSONError(w, http.StatusForbidden, "API rate limit exceeded")
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	resp := errorResponse(status, message)
	w.Header().Set("Content-Type", resp.contentType)
	w.WriteHeader(status)
	_, _ = w.Write(resp.body)
}

func pageFailureKey(canonical string) string {
	key := strings.ToLower(strings.TrimRight(canonical, "/"))
	if key == "" {
		return "/"
	}
	return key
}

func (s *Server) canonicalPath(p string) string {
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	switch {
	case len(segments) >= 3 && strings.EqualFold(segments[0], "repos"):
		key := strings.ToLower(segments[1] + "/" + segments[2])
		s.repoMu.Lock()
		name := s.repoNameLocked(key)
		s.repoMu.Unlock()
		if name == "" {
			return p
		}
		return "/repos/" + name + joinPathRest(segments[3:])
	case len(segments) >= 2 && strings.EqualFold(segments[0], "repositories"):
		id, err := strconv.ParseInt(segments[1], 10, 64)
		if err != nil {
			return p
		}
		s.repoMu.Lock()
		name := ""
		if repo := s.repos[id]; repo != nil {
			name = repo.name
		}
		s.repoMu.Unlock()
		if name == "" {
			return p
		}
		return "/repos/" + name + joinPathRest(segments[2:])
	default:
		return p
	}
}

func (s *Server) repoNameLocked(key string) string {
	if id, ok := s.byName[key]; ok {
		if repo := s.repos[id]; repo != nil {
			return repo.name
		}
	}
	if id, ok := s.redirects[key]; ok {
		if repo := s.repos[id]; repo != nil {
			return repo.name
		}
	}
	return ""
}

func joinPathRest(segments []string) string {
	if len(segments) == 0 {
		return ""
	}
	return "/" + strings.Join(segments, "/")
}

func pathPrefixMatches(prefix, path string) bool {
	wanted := splitPathSegments(prefix)
	if len(wanted) == 0 {
		return true
	}
	actual := splitPathSegments(path)
	if len(wanted) > len(actual) {
		return false
	}
	for i, segment := range wanted {
		if !strings.EqualFold(segment, actual[i]) {
			return false
		}
	}
	return true
}

func splitPathSegments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}
