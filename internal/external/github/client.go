package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
)

const (
	defaultAPIBase          = "https://api.github.com"
	githubAccept            = "application/vnd.github+json"
	githubAPIVersion        = "2022-11-28"
	defaultUserAgent        = "devflow"
	requestTimeout          = 20 * time.Second
	maxRedirects            = 10
	maxResponseBodyBytes    = int64(64 << 20)
	apiHost                 = "api.github.com"
	http2SendPingTimeout    = 30 * time.Second
	http2PingTimeout        = 10 * time.Second
	rejectedCredentialRetry = 10 * time.Minute
)

var (
	// ErrNotFound reports that GitHub answered 404, 410 or 409.
	ErrNotFound = errors.New("the requested content does not exist on GitHub")
	// ErrUnavailable reports an unexpected status, a connection failure, an
	// incomplete body, a timeout or an unaccepted redirect.
	ErrUnavailable       = errors.New("GitHub is temporarily unavailable")
	errRequestTimeout    = errors.New("GitHub request timed out")
	errResponseBodyLarge = errors.New("GitHub response body is too large")
)

// Options configures a Client. Empty fields select their defaults.
type Options struct {
	// API is the GitHub REST base URL, such as https://api.github.com, and may
	// carry a path prefix and a trailing slash. It must be https on
	// api.github.com or http(s) on a loopback address.
	API string
	// GH is the gh executable; empty uses gh from PATH.
	GH string
	// Clock times requests and waits; empty uses clock.Real().
	Clock clock.Clock
	// HTTP supplies the transport; empty uses a default transport clone with
	// HTTP/2 health checks. The client sets its own timeout and redirect
	// handling on a copy.
	HTTP *http.Client
}

// Page is the result of one GitHub read.
type Page struct {
	// Body is the response body. It may share storage with the cache and must
	// not be modified; a 304 response returns the cached body.
	Body []byte
	// Next is the absolute URL of the next page, or empty for the last page.
	Next string
	// Modified is false when GitHub answered 304; Body then comes from the
	// cache, and Next from the 304's Link header when present and from the
	// cache otherwise.
	Modified bool
}

// Client reads GitHub REST resources with GET requests, revalidating cached
// ETagged responses conditionally. It is safe for concurrent use, and all
// projects share one instance.
type Client struct {
	api         *url.URL
	http        *http.Client
	clk         clock.Clock
	creds       *credentials
	quota       *quota
	cache       *cache
	endMu       sync.Mutex
	authMu      sync.Mutex
	rejected    string
	rejectAt    time.Time
	probeSeq    uint64
	activeProbe uint64
	bodySize    int64
}

// New returns a Client using o. It performs no I/O.
func New(o Options) (*Client, error) {
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}

	apiText := o.API
	if apiText == "" {
		apiText = defaultAPIBase
	}
	api, err := validateAPI(apiText)
	if err != nil {
		return nil, err
	}

	var hc *http.Client
	if o.HTTP != nil {
		copied := *o.HTTP
		hc = &copied
	} else {
		var rt http.RoundTripper
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := base.Clone()
			h2 := http.HTTP2Config{}
			if tr.HTTP2 != nil {
				h2 = *tr.HTTP2
			}
			h2.SendPingTimeout = http2SendPingTimeout
			h2.PingTimeout = http2PingTimeout
			tr.HTTP2 = &h2
			rt = tr
		} else {
			rt = http.DefaultTransport
		}
		hc = &http.Client{Transport: rt}
	}
	hc.Timeout = 0
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &Client{
		api:      api,
		http:     hc,
		clk:      clk,
		creds:    newCredentials(o.GH, clk),
		quota:    newQuota(clk),
		cache:    newCache(defaultCacheLimit),
		bodySize: maxResponseBodyBytes,
	}, nil
}

func validateAPI(apiText string) (*url.URL, error) {
	api, err := url.Parse(apiText)
	if err != nil {
		return nil, invalidAPIError("address cannot be parsed")
	}
	switch {
	case api.Scheme != "http" && api.Scheme != "https":
		return nil, invalidAPIError("scheme must be http or https")
	case api.Host == "":
		return nil, invalidAPIError("missing host")
	case api.User != nil:
		return nil, invalidAPIError("cannot contain user information")
	}
	host := api.Hostname()
	if strings.EqualFold(host, apiHost) {
		if api.Scheme != "https" {
			return nil, invalidAPIError("%s can only use https", apiHost)
		}
		return api, nil
	}
	if isLoopbackHost(host) {
		return api, nil
	}
	return nil, invalidAPIError("unsupported host %s; GitHub Enterprise is not supported", host)
}

func invalidAPIError(format string, args ...any) error {
	return fmt.Errorf("invalid external.github-api configuration: %s; only https://%s or local loopback addresses (127.0.0.0/8, ::1, localhost) are accepted", fmt.Sprintf(format, args...), apiHost)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Authenticate obtains a fresh credential by running gh auth token once and
// keeps it in memory. Failures wrap ErrAuth and keep any previous credential.
// A credential different from the previous one clears pause, quota and 401
// rejection state.
func (c *Client) Authenticate(ctx context.Context) error {
	_, err := c.creds.refreshWith(ctx, c.clearAuthState)
	return err
}

// Token returns the cached GitHub credential, obtaining it lazily with
// `gh auth token --hostname github.com` when none is cached. Failures wrap
// ErrAuth and are redacted. Safe for concurrent use.
func (c *Client) Token(ctx context.Context) (string, error) {
	if tok := c.creds.token(); tok != "" {
		return tok, nil
	}
	if ctx.Err() != nil {
		return "", callerEndedError(ctx)
	}
	flight, cached, start := c.creds.joinLoad()
	if cached != "" {
		return cached, nil
	}
	if start {
		go c.runLoad(flight)
	}
	select {
	case <-flight.done:
		if ctx.Err() != nil {
			c.creds.leaveLoad(flight)
			return "", callerEndedError(ctx)
		}
		return flight.tok, flight.err
	case <-ctx.Done():
		c.creds.leaveLoad(flight)
		return "", callerEndedError(ctx)
	}
}

func (c *Client) runLoad(flight *tokenLoad) {
	defer flight.cancel(nil)
	_, err := c.creds.refreshWith(flight.ctx, c.clearAuthState)
	tok := ""
	if err == nil {
		tok = c.creds.token()
	}
	c.creds.finishLoad(flight, tok, err)
}

func (c *Client) clearAuthState() {
	c.endMu.Lock()
	c.quota.reset()
	c.endMu.Unlock()

	c.authMu.Lock()
	c.rejected = ""
	c.rejectAt = time.Time{}
	c.activeProbe = 0
	c.authMu.Unlock()
}

// Pause reports whether rate limiting has paused all requests and until when.
// A pause lasts at most 65 minutes. While paused Get returns *RateLimited
// without sending a request.
func (c *Client) Pause() (until time.Time, paused bool) {
	return c.quota.pause()
}

// Low reports whether the remaining quota is below 20 percent of the limit and
// until when the quota resets.
func (c *Client) Low() (until time.Time, low bool) {
	return c.quota.low()
}

// Get performs a GET under path, which starts with "/" or is an absolute URL
// previously returned as Page.Next. A full URL must have the same scheme and
// host as Options.API, and query must then be empty. Same-host 301, 302, 307
// and 308 redirects are followed; other redirects return ErrUnavailable. The
// whole request, including redirects and reading the body, times out after 20
// seconds on the injected clock.
//
// Errors are in English, name the path and status or reason, include GitHub's
// message when present, and never contain the credential. 200 and 304 succeed;
// a 304 must answer a conditional request, takes Body from the cache, and takes
// Next from its Link header when present and from the cache otherwise. 401 and
// non-rate-limit 403 wrap ErrAuth; after a 401 Get fails with ErrAuth without
// sending a request until Authenticate stores a different credential or 10
// minutes pass. Rate limits return *RateLimited; 404, 410 and 409 wrap
// ErrNotFound; other statuses, connection failures, incomplete bodies and
// timeouts wrap ErrUnavailable. When ctx ends first the error wraps
// context.Cause(ctx) instead. The caller judges from Body whether a redirected
// response still describes the original repository.
func (c *Client) Get(ctx context.Context, path string, query url.Values) (Page, error) {
	start := c.clk.Now()
	logger := log.FromContext(ctx)
	token := c.creds.token()

	target, err := c.resolveURL(path, query)
	if err != nil {
		return Page{}, err
	}
	displayPath := safePath(target)
	host := target.Host
	displayPath = sanitizeText(displayPath, token)
	host = sanitizeText(host, token)

	logStatus := 0
	fail := func(err error) (Page, error) {
		logger.Warn("github read failed",
			"method", http.MethodGet,
			"host", host,
			"path", displayPath,
			"status", logStatus,
			"duration", c.clk.Now().Sub(start),
			"error", sanitizeText(err.Error(), token),
		)
		return Page{}, err
	}
	succeed := func(page Page) (Page, error) {
		logger.Debug("github read",
			"method", http.MethodGet,
			"host", host,
			"path", displayPath,
			"status", logStatus,
			"duration", c.clk.Now().Sub(start),
		)
		return page, nil
	}
	logPause := func(until time.Time) {
		logger.Warn("github quota paused", "until", clock.Local(until).Format(time.RFC3339))
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		cause := context.Cause(ctx)
		if cause == nil {
			cause = ctxErr
		}
		return fail(fmt.Errorf("caller ended while reading %s: %w", displayPath, cause))
	}

	turn, err := c.quota.begin()
	if err != nil {
		var rl *RateLimited
		if errors.As(err, &rl) {
			return Page{}, fmt.Errorf("reading %s failed: %w", displayPath, err)
		}
		return Page{}, err
	}

	if token == "" {
		return fail(fmt.Errorf("%w: cannot get GitHub login credentials; authenticate before reading %s", ErrAuth, displayPath))
	}
	probe, blocked := c.rejectedBlocked(token)
	if blocked {
		return fail(fmt.Errorf("%w: GitHub login has expired; no more requests will be sent before reading %s, log in again", ErrAuth, displayPath))
	}
	if probe != 0 {
		defer c.releaseProbe(probe)
	}

	key := target.String()
	cached, hit := c.cache.lookup(key)

	reqCtx, stopTimeout := c.withRequestTimeout(ctx)
	defer stopTimeout()

	current := target
	redirects := 0
	var (
		finalStatus int
		finalHeader http.Header
		finalBody   []byte
		finalURL    *url.URL
	)
	for {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, current.String(), nil)
		if err != nil {
			return fail(fmt.Errorf("%w: cannot build request to read %s: %v", ErrUnavailable, displayPath, sanitizeText(err.Error(), token)))
		}
		req.Header.Set("Accept", githubAccept)
		req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
		req.Header.Set("User-Agent", defaultUserAgent)
		req.Header.Set("Authorization", "Bearer "+token)
		if hit {
			req.Header.Set("If-None-Match", cached.etag)
		}

		logStatus = 0
		resp, err := c.http.Do(req)
		if err != nil {
			return fail(c.transportError(err, reqCtx, displayPath, token))
		}
		logStatus = resp.StatusCode
		body, readErr := readResponseBody(resp, c.bodySize)
		if readErr != nil {
			rl, pauseUntil, pauseStarted := c.finishResponse(turn, resp.StatusCode, resp.Header, "")
			if pauseStarted {
				logPause(pauseUntil)
			}
			cause := context.Cause(reqCtx)
			if cause != nil && !errors.Is(cause, errRequestTimeout) {
				return fail(fmt.Errorf("caller ended while reading %s: %w", displayPath, cause))
			}
			if rl != nil {
				return fail(fmt.Errorf("reading %s failed: %w", displayPath, rl))
			}
			return fail(c.bodyError(readErr, reqCtx, displayPath, resp.StatusCode, token))
		}

		if isRedirectStatus(resp.StatusCode) {
			rl, pauseUntil, pauseStarted := c.finishResponse(turn, resp.StatusCode, resp.Header, "")
			if pauseStarted {
				logPause(pauseUntil)
			}
			if rl != nil {
				return fail(fmt.Errorf("reading %s failed: %w", displayPath, rl))
			}
			if until, paused := c.quota.pause(); paused {
				return fail(fmt.Errorf("reading %s failed: %w", displayPath, &RateLimited{Until: until}))
			}
			next, err := redirectTarget(current, resp.Header.Get("Location"))
			if err != nil {
				return fail(fmt.Errorf("%w: reading %s returned HTTP %d, %s", ErrUnavailable, displayPath, resp.StatusCode, err.Error()))
			}
			if !sameOrigin(next, c.api) {
				return fail(fmt.Errorf("%w: reading %s returned HTTP %d, redirected to another host %s; not following", ErrUnavailable, displayPath, resp.StatusCode, sanitizeText(next.Host, token)))
			}
			if redirects >= maxRedirects {
				return fail(fmt.Errorf("%w: reading %s returned HTTP %d, exceeded %d redirects", ErrUnavailable, displayPath, resp.StatusCode, maxRedirects))
			}
			redirects++
			current = next
			continue
		}

		finalStatus = resp.StatusCode
		finalHeader = resp.Header
		finalBody = body
		finalURL = current
		break
	}

	message := ""
	if finalStatus != http.StatusOK && finalStatus != http.StatusNotModified {
		message = truncateErrorText(sanitizeText(githubMessage(finalBody), token))
	}
	rl, pauseUntil, pauseStarted := c.finishResponse(turn, finalStatus, finalHeader, message)
	if pauseStarted {
		logPause(pauseUntil)
	}
	if credentialAccepted(finalStatus) {
		c.clearRejected(token)
	} else if finalStatus != http.StatusUnauthorized && probe != 0 {
		c.markRejected(token)
	}
	if rl != nil {
		return fail(fmt.Errorf("reading %s failed: %w", displayPath, rl))
	}

	switch finalStatus {
	case http.StatusOK:
		next := nextPageLink(finalHeader.Values("Link"), finalURL)
		etag := finalHeader.Get("ETag")
		if etag != "" {
			c.cache.store(key, etag, finalBody, next)
		} else {
			c.cache.remove(key)
		}
		return succeed(Page{Body: finalBody, Next: next, Modified: true})
	case http.StatusNotModified:
		if !hit {
			return fail(fmt.Errorf("%w: %s", ErrUnavailable, describeResponse(displayPath, finalStatus, "received 304 to an unconditional request")))
		}
		page := Page{Body: cached.body, Next: cached.next, Modified: false}
		if linkValues := finalHeader.Values("Link"); len(linkValues) > 0 {
			page.Next = nextPageLink(linkValues, finalURL)
			c.cache.store(key, cached.etag, cached.body, page.Next)
		}
		return succeed(page)
	case http.StatusUnauthorized:
		c.markRejected(token)
		return fail(fmt.Errorf("%w: GitHub login expired, %s", ErrAuth, describeResponse(displayPath, finalStatus, message)))
	case http.StatusForbidden:
		return fail(fmt.Errorf("%w: permission denied, %s", ErrAuth, describeResponse(displayPath, finalStatus, message)))
	case http.StatusNotFound, http.StatusGone, http.StatusConflict:
		return fail(fmt.Errorf("%w: %s", ErrNotFound, describeResponse(displayPath, finalStatus, message)))
	default:
		return fail(fmt.Errorf("%w: %s", ErrUnavailable, describeResponse(displayPath, finalStatus, message)))
	}
}

func (c *Client) rejectedBlocked(token string) (uint64, bool) {
	if token == "" {
		return 0, false
	}
	c.authMu.Lock()
	defer c.authMu.Unlock()
	if c.rejected == "" || c.rejected != token {
		return 0, false
	}
	now := c.clk.Now()
	if now.Before(c.rejectAt) || !now.Before(c.rejectAt.Add(rejectedCredentialRetry)) {
		if c.activeProbe == 0 {
			c.probeSeq++
			c.activeProbe = c.probeSeq
			return c.activeProbe, false
		}
	}
	return 0, true
}

func (c *Client) releaseProbe(probe uint64) {
	c.authMu.Lock()
	if c.activeProbe == probe {
		c.activeProbe = 0
	}
	c.authMu.Unlock()
}

func (c *Client) markRejected(token string) {
	c.authMu.Lock()
	c.rejected = token
	c.rejectAt = c.clk.Now()
	c.activeProbe = 0
	c.authMu.Unlock()
}

func (c *Client) clearRejected(token string) {
	c.authMu.Lock()
	if c.rejected == token {
		c.rejected = ""
		c.rejectAt = time.Time{}
		c.activeProbe = 0
	}
	c.authMu.Unlock()
}

func credentialAccepted(status int) bool {
	switch status {
	case http.StatusOK, http.StatusNotModified, http.StatusNotFound, http.StatusGone, http.StatusConflict:
		return true
	default:
		return false
	}
}

func (c *Client) resolveURL(path string, query url.Values) (*url.URL, error) {
	if path == "" {
		return nil, errors.New("GitHub request path is empty")
	}
	if strings.HasPrefix(path, "/") {
		ref, err := url.Parse(path)
		if err != nil || ref.Scheme != "" || ref.Host != "" || !strings.HasPrefix(ref.Path, "/") || ref.RawQuery != "" || ref.Fragment != "" {
			return nil, errors.New("invalid GitHub request path: path must start with / and query parameters are passed separately")
		}
		basePath := strings.TrimRight(c.api.Path, "/")
		u := *c.api
		u.Path = basePath + ref.Path
		u.RawPath = ""
		u.RawQuery = ""
		u.Fragment = ""
		if len(query) > 0 {
			u.RawQuery = query.Encode()
		}
		return &u, nil
	}

	ref, err := url.Parse(path)
	if err != nil || !ref.IsAbs() || ref.Host == "" || (ref.Scheme != "http" && ref.Scheme != "https") {
		return nil, errors.New("invalid GitHub URL: use a path starting with / or a full http(s) URL")
	}
	if ref.User != nil {
		return nil, errors.New("GitHub URL cannot contain user information")
	}
	if !sameOrigin(ref, c.api) {
		return nil, fmt.Errorf("host or scheme of %s does not match the configured API", safePath(ref))
	}
	if len(query) > 0 {
		return nil, errors.New("query parameters cannot be given with a full URL")
	}
	u := *ref
	u.Fragment = ""
	return &u, nil
}

func (c *Client) withRequestTimeout(ctx context.Context) (context.Context, func()) {
	reqCtx, cancel := context.WithCancelCause(ctx)
	timer := c.clk.After(requestTimeout)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-timer:
			cancel(errRequestTimeout)
		case <-stop:
		}
	}()
	return reqCtx, func() {
		close(stop)
		wg.Wait()
		cancel(nil)
	}
}

func (c *Client) finishResponse(turn, status int, header http.Header, message string) (*RateLimited, time.Time, bool) {
	c.endMu.Lock()
	defer c.endMu.Unlock()

	_, pausedBefore := c.quota.pause()
	rl := c.quota.end(turn, status, header, message)
	until, pausedAfter := c.quota.pause()
	if !pausedBefore && pausedAfter {
		return rl, until, true
	}
	return rl, time.Time{}, false
}

func (c *Client) transportError(err error, reqCtx context.Context, path, token string) error {
	cause := context.Cause(reqCtx)
	if errors.Is(cause, errRequestTimeout) {
		return fmt.Errorf("%w: reading %s timed out (%s)", ErrUnavailable, path, requestTimeout)
	}
	if cause != nil {
		return fmt.Errorf("caller ended while reading %s: %w", path, cause)
	}
	for {
		var ue *url.Error
		if !errors.As(err, &ue) || ue.Err == nil {
			break
		}
		err = ue.Err
	}
	return fmt.Errorf("%w: reading %s failed: %s", ErrUnavailable, path, sanitizeText(err.Error(), token))
}

func (c *Client) bodyError(err error, reqCtx context.Context, path string, status int, token string) error {
	cause := context.Cause(reqCtx)
	if errors.Is(cause, errRequestTimeout) {
		return fmt.Errorf("%w: reading %s timed out (%s)", ErrUnavailable, path, requestTimeout)
	}
	if cause != nil {
		return fmt.Errorf("caller ended while reading %s: %w", path, cause)
	}
	if errors.Is(err, errResponseBodyLarge) {
		return fmt.Errorf("%w: response body for %s is too large (limit %d bytes)", ErrUnavailable, path, c.bodySize)
	}
	return fmt.Errorf("%w: reading response body for %s failed (HTTP %d): %s", ErrUnavailable, path, status, sanitizeText(err.Error(), token))
}

func readResponseBody(resp *http.Response, limit int64) ([]byte, error) {
	if resp.Body == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = maxResponseBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	if err != nil {
		return body, err
	}
	if int64(len(body)) > limit {
		return nil, errResponseBodyLarge
	}
	return body, nil
}

func isRedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func redirectTarget(current *url.URL, location string) (*url.URL, error) {
	location = strings.TrimSpace(location)
	if location == "" {
		return nil, errors.New("redirect is missing Location")
	}
	ref, err := url.Parse(location)
	if err != nil {
		return nil, errors.New("redirect URL is invalid")
	}
	next := current.ResolveReference(ref)
	if next.User != nil {
		return nil, errors.New("redirect URL cannot contain user information")
	}
	next.Fragment = ""
	return next, nil
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func safePath(u *url.URL) string {
	if u == nil {
		return ""
	}
	path := u.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

func describeResponse(path string, status int, message string) string {
	text := fmt.Sprintf("reading %s returned HTTP %d", path, status)
	if message != "" {
		return text + ": " + message
	}
	return text
}

func githubMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Message)
}

func nextPageLink(values []string, base *url.URL) string {
	for _, header := range values {
		for _, entry := range strings.Split(header, ",") {
			entry = strings.TrimSpace(entry)
			parts := strings.SplitN(entry, ";", 2)
			if len(parts) != 2 {
				continue
			}
			target := strings.TrimSpace(parts[0])
			if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
				continue
			}
			if !linkRelIsNext(parts[1]) {
				continue
			}
			ref, err := url.Parse(target[1 : len(target)-1])
			if err != nil {
				continue
			}
			next := base.ResolveReference(ref)
			next.Fragment = ""
			return next.String()
		}
	}
	return ""
}

func linkRelIsNext(params string) bool {
	for _, param := range strings.Split(params, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "rel") {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"`)
		for _, rel := range strings.Fields(value) {
			if strings.EqualFold(rel, "next") {
				return true
			}
		}
	}
	return false
}

func sanitizeText(text, token string) string {
	return Redact(text, token)
}
