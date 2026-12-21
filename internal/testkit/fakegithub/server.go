// Package fakegithub provides a fake GitHub REST API for tests.
package fakegithub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	defaultRateLimit = 5000
	defaultPerPage   = 30
	maxPerPage       = 100
)

var routeRegistrations []func(*Server)

// Server is an HTTP server that answers GitHub REST API requests from test
// data. Create one with New; the cleanup New registers closes the server and
// reports unmodelled requests.
type Server struct {
	t   testing.TB
	now func() time.Time

	url        string
	httpServer *httptest.Server
	mux        *http.ServeMux

	closing   chan struct{}
	closeOnce sync.Once

	repoMu    sync.Mutex
	repos     map[int64]*repository
	byName    map[string]int64
	redirects map[string]int64
	nextID    int64

	routeMu        sync.RWMutex
	routeCanonical map[string]string

	stateMu         sync.Mutex
	requests        []Request
	requestsChanged chan struct{}
	failures        []string
	quotaSet        bool
	quotaLimit      int
	quotaRemaining  int
	quotaReset      time.Time

	fault        faultState
	faultQueueMu sync.Mutex
	faultQueue   []queuedFault

	hooksMu sync.Mutex
	hooks   []hookEntry

	// AbnormalPaginationAfter keeps emitting a next link from this page onward
	// for list endpoints; zero disables it. Set it before requests start or
	// through SetAbnormalPaginationAfter.
	AbnormalPaginationAfter int
}

// Request is one recorded HTTP request. Status is zero until the response is
// written; Modelled is false for unregistered reads and for writes whose
// project does not have writes enabled or whose route is not registered.
type Request struct {
	// Method is the HTTP method sent by the client, such as GET.
	Method string
	// Path is the decoded URL path requested, without the query.
	Path string
	// Query is the raw URL query string, without the leading question mark.
	Query string
	// Header is a copy of the request headers without credentials.
	Header http.Header
	// Status is the response status code, or zero while the request waits.
	Status int
	// Modelled is false for unmodelled writes and reads without a registered route.
	Modelled bool
	// At is the server time when the request arrived.
	At time.Time
	// Seq is the one-based arrival sequence number.
	Seq int
	// Body is a copy of the request body; nil when the request had no body.
	Body []byte
	// Route is the canonical route template for a modelled request and empty
	// for an unmodelled request.
	Route string
}

type faultState struct {
	mu         sync.Mutex
	generation uint64
	kind       string
	retryAfter time.Duration
	noHint     bool
	path       string
	times      int
	failures   int
	pending    map[string]bool
}

type reply struct {
	Status int
	// Location is written to the Location header. Status 301 prefixes the
	// server URL; other redirect statuses use the value as given.
	Location string
	Body     any
	// ContentType non-empty selects raw body handling: RawBody is sent as-is
	// with ContentType instead of JSON encoding Body.
	ContentType string
	RawBody     []byte
	// List non-nil selects list handling; Body is ignored and empty lists must
	// be non-nil slices.
	List []any
	Wrap func(page []any, total int) any
	// ETagSeed is mixed into the response ETag so responses with identical
	// bodies and links can still have distinct deterministic ETags.
	ETagSeed string
}

type rateLimit struct {
	limit     int
	remaining int
	reset     time.Time
}

type response struct {
	status      int
	body        []byte
	etag        string
	link        string
	location    string
	contentType string
	header      http.Header
}

type statusWriter struct {
	http.ResponseWriter
	s     *Server
	idx   int
	wrote bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if w.Header().Get("x-ratelimit-limit") == "" {
		writeRateLimitHeaders(w, w.s.currentRateLimit())
	}
	w.ResponseWriter.WriteHeader(code)
	w.s.setRequestStatus(w.idx, code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// New starts a fake GitHub server on a random 127.0.0.1 port. now supplies
// the current time; nil uses the real clock. The server is closed and recorded
// failures and unmodelled requests are reported from a cleanup registered on t.
func New(t testing.TB, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	s := &Server{
		t:               t,
		now:             now,
		mux:             http.NewServeMux(),
		closing:         make(chan struct{}),
		requestsChanged: make(chan struct{}),
		repos:           map[int64]*repository{},
		byName:          map[string]int64{},
		redirects:       map[string]int64{},
		nextID:          1,
	}
	s.mux.HandleFunc("/", s.serveUnmodelled)
	for _, register := range routeRegistrations {
		register(s)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fakegithub: listen: %v", err)
		return nil
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serveHTTP))
	srv.Listener = ln
	srv.Start()
	s.httpServer = srv
	s.url = strings.TrimRight(srv.URL, "/")

	t.Cleanup(func() {
		s.close()
		s.reportFailures()
	})
	return s
}

// URL returns the server base address without a trailing slash.
func (s *Server) URL() string {
	return s.url
}

// SetQuota sets the rate limit headers returned on every later response.
// Without a call the limit is 5000 with 5000 remaining and reset an hour ahead.
func (s *Server) SetQuota(limit, remaining int, reset time.Time) {
	s.stateMu.Lock()
	s.quotaSet = true
	s.quotaLimit = limit
	s.quotaRemaining = remaining
	s.quotaReset = reset
	s.stateMu.Unlock()
}

// Requests returns a copy of all recorded requests in arrival order.
func (s *Server) Requests() []Request {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	out := make([]Request, len(s.requests))
	for i, req := range s.requests {
		req.Header = cloneRequestHeaders(req.Header)
		req.Body = append([]byte(nil), req.Body...)
		out[i] = req
	}
	return out
}

// addRoutes registers a function that New runs once to add routes. It must
// only be called from init.
func addRoutes(register func(s *Server)) {
	routeRegistrations = append(routeRegistrations, register)
}

// route registers read for GET /repos/{owner}/{repo}<path> and
// GET /repositories/{id}<path>. read is called while the server holds its data
// lock and must not call Server setter methods, which would deadlock.
func (s *Server) route(path string, read func(r *repository, req *http.Request) reply) {
	s.routeWithCanonical(http.MethodGet, path, path, read)
}

func (s *Server) serveHTTP(w http.ResponseWriter, req *http.Request) {
	body := captureRequestBody(req)
	rewriteCommitRefPath(req)
	modelled, route := s.matchRequest(req)
	idx := s.recordRequest(req, body, modelled, route)
	sw := &statusWriter{ResponseWriter: w, s: s, idx: idx}
	if req.Method == http.MethodGet || modelled {
		s.mux.ServeHTTP(sw, req)
		return
	}
	s.writeResponse(sw, errorResponse(http.StatusNotImplemented, "Not Implemented"))
}

func (s *Server) routeHandler(handle func(r *repository, req *http.Request) reply, byID bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("User-Agent") == "" {
			s.writeResponse(w, errorResponse(http.StatusForbidden, "Request forbidden by administrative rules. Please make sure your request has a User-Agent header."))
			return
		}
		answered, watch := s.injectFault(w, req)
		if answered {
			return
		}
		queued, hasQueued := s.consumeEndpointFault(req)
		if hasQueued && queued.Delay > 0 {
			timer := time.NewTimer(queued.Delay)
			select {
			case <-timer.C:
			case <-req.Context().Done():
				timer.Stop()
				return
			}
		}
		if hasQueued && queued.Status != 0 && !queued.ApplyThenFail {
			s.writeResponse(w, faultResponse(queued))
			return
		}
		if s.runHooks(req, HookBefore) {
			panic(http.ErrAbortHandler)
		}
		resp := s.buildRouteResponse(handle, byID, req, watch)
		if routeResponseApplied(resp) && s.runHooks(req, HookAfter) {
			status := resp.status
			if hasQueued && queued.Status != 0 && queued.ApplyThenFail {
				status = queued.Status
			}
			if sw, ok := w.(*statusWriter); ok {
				sw.s.setRequestStatus(sw.idx, status)
			}
			panic(http.ErrAbortHandler)
		}
		if hasQueued && queued.Status != 0 && queued.ApplyThenFail {
			s.writeResponse(w, faultResponse(queued))
			return
		}
		s.writeResponse(w, resp)
	}
}

func routeResponseApplied(resp response) bool {
	status := resp.status
	if status == 0 {
		status = http.StatusOK
	}
	return status >= 200 && status < 400
}

func (s *Server) serveUnmodelled(w http.ResponseWriter, req *http.Request) {
	s.writeResponse(w, errorResponse(http.StatusNotImplemented, "Not Implemented"))
}

func (s *Server) recordRequest(req *http.Request, body []byte, modelled bool, route string) int {
	at := s.now()
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	idx := len(s.requests)
	s.requests = append(s.requests, Request{
		Method:   req.Method,
		Path:     req.URL.Path,
		Query:    req.URL.RawQuery,
		Header:   copyRequestHeaders(req.Header),
		Modelled: modelled,
		At:       at,
		Seq:      idx + 1,
		Body:     append([]byte(nil), body...),
		Route:    route,
	})
	close(s.requestsChanged)
	s.requestsChanged = make(chan struct{})
	return idx
}

// RequestNotification returns a channel that is closed after the next request
// is recorded.
func (s *Server) RequestNotification() <-chan struct{} {
	return s.requestNotification()
}

// requestNotification returns a channel that is closed after the next request
// is recorded.
func (s *Server) requestNotification() <-chan struct{} {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.requestsChanged
}

func copyRequestHeaders(in http.Header) http.Header {
	if in == nil {
		return nil
	}
	out := in.Clone()
	for name := range out {
		if strings.EqualFold(name, "Authorization") {
			delete(out, name)
		}
	}
	return out
}

func cloneRequestHeaders(in http.Header) http.Header {
	if in == nil {
		return nil
	}
	return in.Clone()
}

func (s *Server) setRequestStatus(idx, status int) {
	s.stateMu.Lock()
	s.requests[idx].Status = status
	s.stateMu.Unlock()
}

func (s *Server) close() {
	s.closeOnce.Do(func() {
		if s.httpServer != nil {
			_ = s.httpServer.Listener.Close()
		}
		close(s.closing)
		if s.httpServer != nil {
			s.httpServer.Close()
		}
	})
}

func (s *Server) recordFailure(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	s.stateMu.Lock()
	s.failures = append(s.failures, message)
	s.stateMu.Unlock()
}

func (s *Server) reportFailures() {
	s.stateMu.Lock()
	failures := append([]string(nil), s.failures...)
	s.failures = nil
	var lines []string
	for _, req := range s.requests {
		if !req.Modelled {
			line := req.Method + " " + req.Path
			if req.Query != "" {
				line += "?" + req.Query
			}
			lines = append(lines, line)
		}
	}
	s.stateMu.Unlock()
	for _, message := range failures {
		s.t.Errorf("%s", message)
	}
	if len(lines) > 0 {
		s.t.Errorf("fakegithub: received unmodelled requests:\n%s", strings.Join(lines, "\n"))
	}
}

func (s *Server) buildRouteResponse(read func(r *repository, req *http.Request) reply, byID bool, req *http.Request, watch *pageWatch) response {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo, redirectTo, rest := s.lookupLocked(req, byID)
	if redirectTo != nil {
		if redirectTo.private && req.Header.Get("Authorization") == "" {
			return errorResponse(http.StatusNotFound, "Not Found")
		}
		location := "/repositories/" + strconv.FormatInt(redirectTo.id, 10) + rest
		if req.URL.RawQuery != "" {
			location += "?" + req.URL.RawQuery
		}
		abnormalAfter := s.abnormalPaginationAfter()
		if redirectTo.abnormalPaginationAfter > 0 {
			abnormalAfter = redirectTo.abnormalPaginationAfter
		}
		return s.buildReply(req, reply{Status: http.StatusMovedPermanently, Location: location}, nil, abnormalAfter)
	}
	if repo == nil {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	if repo.private && req.Header.Get("Authorization") == "" {
		return errorResponse(http.StatusNotFound, "Not Found")
	}
	abnormalAfter := s.abnormalPaginationAfter()
	if repo.abnormalPaginationAfter > 0 {
		abnormalAfter = repo.abnormalPaginationAfter
	}
	return s.buildReply(req, read(repo, req), watch, abnormalAfter)
}

func (s *Server) lookupLocked(req *http.Request, byID bool) (repo, redirectTo *repository, rest string) {
	if byID {
		id, err := strconv.ParseInt(req.PathValue("repo_id"), 10, 64)
		if err != nil {
			return nil, nil, ""
		}
		return s.repos[id], nil, ""
	}

	project := req.PathValue("owner") + "/" + req.PathValue("repo")
	key := strings.ToLower(project)
	if id, ok := s.byName[key]; ok {
		return s.repos[id], nil, ""
	}
	if id, ok := s.redirects[key]; ok {
		return nil, s.repos[id], pathRest(req.URL.EscapedPath())
	}
	return nil, nil, ""
}

func pathRest(path string) string {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) <= 3 {
		return ""
	}
	return "/" + strings.Join(parts[3:], "/")
}

func (s *Server) buildReply(req *http.Request, rp reply, watch *pageWatch, abnormalAfter int) response {
	status := rp.Status
	if status == 0 {
		status = http.StatusOK
	}

	var body []byte
	var link string
	var contentType string
	var location string
	fullList := false
	switch {
	case status == http.StatusMovedPermanently:
		location = s.url + rp.Location
	case status == http.StatusFound && rp.Location != "":
		location = rp.Location
	case status == http.StatusNoContent:
	case rp.List != nil:
		total := len(rp.List)
		page, perPage := pageParams(req.URL.Query())
		start := pageOffset(page, perPage, total)
		end := start + perPage
		if end < start || end > total {
			end = total
		}
		items := rp.List[start:end]
		if items == nil {
			items = []any{}
		}
		fullList = len(items) == perPage
		var value any = items
		if rp.Wrap != nil {
			value = rp.Wrap(items, total)
		}
		var err error
		body, err = json.Marshal(value)
		if err != nil {
			return s.encodeError(err)
		}
		link = linkHeader(s.url, req.URL, total, page, perPage, abnormalAfter)
		contentType = "application/json; charset=utf-8"
	case rp.ContentType != "":
		body = rp.RawBody
		contentType = rp.ContentType
	case rp.Body == nil && (status == http.StatusCreated || status == http.StatusAccepted || status == http.StatusNoContent || status == http.StatusResetContent):
		body = nil
		contentType = ""
	default:
		var err error
		body, err = json.Marshal(rp.Body)
		if err != nil {
			return s.encodeError(err)
		}
		contentType = "application/json; charset=utf-8"
	}

	resp := response{
		status:      status,
		body:        body,
		link:        link,
		location:    location,
		contentType: contentType,
	}
	if status == http.StatusNoContent || status == http.StatusNotModified {
		resp.body = nil
		resp.contentType = ""
	}
	if req.Method == http.MethodGet {
		etag := calcETag(status, contentType, location, link, rp.ETagSeed, body)
		resp.etag = etag
		if (status == http.StatusOK || status == http.StatusFound) && etagMatches(req.Header.Get("If-None-Match"), etag) {
			resp = response{
				status:   http.StatusNotModified,
				etag:     etag,
				link:     link,
				location: location,
			}
		}
	}
	if fullList && (resp.status == http.StatusOK || resp.status == http.StatusNotModified) {
		watch.arm()
	}
	return resp
}

func (s *Server) encodeError(err error) response {
	s.recordFailure("fakegithub: encode response: %v", err)
	return errorResponse(http.StatusInternalServerError, "Internal Server Error")
}

func errorResponse(status int, message string) response {
	body, _ := json.Marshal(struct {
		Message string `json:"message"`
	}{Message: message})
	return response{
		status:      status,
		body:        body,
		contentType: "application/json; charset=utf-8",
	}
}

func pageParams(q url.Values) (page, perPage int) {
	page = positiveInt(q.Get("page"), 1)
	perPage = positiveInt(q.Get("per_page"), defaultPerPage)
	if perPage > maxPerPage {
		perPage = maxPerPage
	}
	return page, perPage
}

func pageOffset(page, perPage, total int) int {
	if page <= 1 {
		return 0
	}
	if page-1 > math.MaxInt/perPage {
		return total
	}
	start := (page - 1) * perPage
	if start > total {
		return total
	}
	return start
}

func positiveInt(value string, fallback int) int {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return fallback
	}
	return n
}

func linkHeader(baseURL string, reqURL *url.URL, total, page, perPage, abnormalAfter int) string {
	pages := (total + perPage - 1) / perPage
	forceNext := abnormalAfter > 0 && page >= abnormalAfter
	if pages <= 1 && !forceNext {
		return ""
	}
	lastPage := pages
	if lastPage < 1 {
		lastPage = 1
	}
	q := reqURL.Query()
	linkFor := func(p int) string {
		q.Set("page", strconv.Itoa(p))
		q.Set("per_page", strconv.Itoa(perPage))
		return baseURL + reqURL.EscapedPath() + "?" + q.Encode()
	}
	var parts []string
	add := func(p int, rel string) {
		parts = append(parts, fmt.Sprintf("<%s>; rel=%q", linkFor(p), rel))
	}
	add(1, "first")
	if page > 1 {
		add(page-1, "prev")
	}
	if page < pages || forceNext {
		add(page+1, "next")
	}
	add(lastPage, "last")
	return strings.Join(parts, ", ")
}

func calcETag(status int, contentType, location, link, seed string, body []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\n%s\n%s\n%s\n%s\n", status, contentType, location, link, seed)
	h.Write(body)
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" {
			return true
		}
		if strings.HasPrefix(part, "W/") {
			part = strings.TrimSpace(strings.TrimPrefix(part, "W/"))
		}
		if part == etag {
			return true
		}
	}
	return false
}

func (s *Server) abnormalPaginationAfter() int {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.AbnormalPaginationAfter
}

// SetAbnormalPaginationAfter sets the page from which list Link headers keep
// emitting a next link even past the real last page; zero disables abnormal
// pagination.
func (s *Server) SetAbnormalPaginationAfter(page int) {
	s.stateMu.Lock()
	s.AbnormalPaginationAfter = page
	s.stateMu.Unlock()
}

func (s *Server) currentRateLimit() rateLimit {
	s.stateMu.Lock()
	set := s.quotaSet
	rl := rateLimit{limit: s.quotaLimit, remaining: s.quotaRemaining, reset: s.quotaReset}
	s.stateMu.Unlock()
	if !set {
		return rateLimit{limit: defaultRateLimit, remaining: defaultRateLimit, reset: s.now().Add(time.Hour)}
	}
	return rl
}

func writeRateLimitHeaders(w http.ResponseWriter, rl rateLimit) {
	h := w.Header()
	h.Set("x-ratelimit-limit", strconv.Itoa(rl.limit))
	h.Set("x-ratelimit-remaining", strconv.Itoa(rl.remaining))
	h.Set("x-ratelimit-reset", strconv.FormatInt(rl.reset.Unix(), 10))
}

func (s *Server) writeResponse(w http.ResponseWriter, resp response) {
	if resp.status == 0 {
		resp.status = http.StatusOK
	}
	h := w.Header()
	writeRateLimitHeaders(w, s.currentRateLimit())
	for key, values := range resp.header {
		h.Del(key)
		for i, value := range values {
			if i == 0 {
				h.Set(key, value)
			} else {
				h.Add(key, value)
			}
		}
	}
	if resp.location != "" {
		h.Set("Location", resp.location)
	}
	if resp.etag != "" {
		h.Set("ETag", resp.etag)
	}
	if resp.link != "" {
		h.Set("Link", resp.link)
	}
	if resp.contentType != "" && resp.status != http.StatusNotModified {
		h.Set("Content-Type", resp.contentType)
	}
	w.WriteHeader(resp.status)
	if resp.status != http.StatusNotModified && len(resp.body) > 0 {
		_, _ = w.Write(resp.body)
	}
}
