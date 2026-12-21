package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxRequestAttempts = 3

func purposeForMethod(method string) requestPurpose {
	switch method {
	case "UpdateRef", "DeleteBranch", "CancelRun", "CloseCheckRequest":
		return emergency
	case "EnsureCheckRequest", "RerunFailedJobs":
		return write
	case "Runners", "InProgressJobs", "WorkflowRunAttempt":
		return discovery
	case "BranchHead", "JobLog", "CheckRuns", "CommitStatuses", "WorkflowRuns",
		"WorkflowRun", "RunJobs", "RequiredChecks", "CompareCommits":
		return judgment
	default:
		return judgment
	}
}

func (v *clientView) token(ctx context.Context) (string, error) {
	return v.factory.Token(ctx)
}

func (v *clientView) acquire(ctx context.Context, method string) (*waiter, error) {
	probe, err := v.factory.admission.acquireProbe(ctx, purposeForMethod(method), v.tick)
	if err == nil {
		return probe, nil
	}
	if errors.Is(err, errBudgetExhausted) {
		return nil, &Error{Kind: RateLimited, Message: "request budget exhausted"}
	}
	var waitErr *rateLimitDeadlineError
	if errors.As(err, &waitErr) && waitErr != nil {
		return nil, &Error{
			Kind:       RateLimited,
			Status:     0,
			Message:    "GitHub rate limit exceeded",
			RetryAfter: waitErr.retryAfter,
			ResetAt:    waitErr.resetAt,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return nil, &Error{Kind: GitHub, Status: 0, Message: "GitHub request timed out"}
	}
	return nil, err
}

func (f *factory) buildURL(path string, query url.Values) (*url.URL, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	raw := f.baseURL + path
	if encoded := query.Encode(); encoded != "" {
		raw += "?" + encoded
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, &Error{Kind: GitHub, Message: "invalid request URL"}
	}
	return parsed, nil
}

func (f *factory) applyHeaders(req *http.Request, token string, includeAuth bool) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", f.userAgent)
	if includeAuth {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-GitHub-Api-Version", f.apiVersion)
	}
}

func newHTTPRequest(ctx context.Context, method, rawURL string, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	return http.NewRequestWithContext(ctx, method, rawURL, reader)
}

func isNetTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func checkExternalCallerContext(ctx context.Context, path string) error {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	return callerEndedReadError(ctx, path)
}

func callerEndedReadError(ctx context.Context, path string) error {
	cause := context.Cause(ctx)
	if cause == nil && ctx != nil {
		cause = ctx.Err()
	}
	if cause == nil {
		cause = context.Canceled
	}
	if path != "" {
		return fmt.Errorf("caller ended while reading %s: %w", path, cause)
	}
	return fmt.Errorf("caller ended while reading GitHub: %w", cause)
}

func (v *clientView) mapTransportError(ctx, reqCtx context.Context, err error, token string, status int, path string) (error, bool) {
	var ctxErr, reqErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	if reqCtx != nil {
		reqErr = reqCtx.Err()
	}
	timeoutErr := func() error {
		return scrubError(&Error{Kind: GitHub, Status: status, Message: "GitHub request timed out"}, token)
	}
	if ctxErr != nil {
		if v.factory.policy.callerEndedContext {
			return callerEndedReadError(ctx, path), false
		}
		if errors.Is(ctxErr, context.Canceled) {
			return ctxErr, false
		}
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			if v.factory.policy.deadlineToGitHubTimeout {
				return timeoutErr(), false
			}
			return ctxErr, false
		}
	}
	if !v.factory.policy.callerEndedContext && errors.Is(err, context.Canceled) && ctxErr == nil {
		return context.Canceled, false
	}
	timedOut := errors.Is(reqErr, context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded) ||
		isNetTimeout(err)
	if timedOut {
		return timeoutErr(), ctxErr == nil
	}
	message := "GitHub request failed"
	if err != nil {
		message = err.Error()
	}
	mapped := scrubError(&Error{Kind: GitHub, Status: status, Message: message}, token)
	return mapped, ctxErr == nil
}

func (v *clientView) requireWrites() error {
	if v.factory.policy.writesEnabled {
		return nil
	}
	return &Error{Kind: GitHub, Message: "write operations are disabled by policy"}
}

// requestContext bounds one request attempt. ExternalRead applies its total
// limit with the injected clock so redirect chains and response bodies share
// one deadline; Train uses the caller's real-time per-attempt timeout.
func (v *clientView) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if v.factory.policy.timeoutMode == policyTimeoutTotal {
		return newClockTimeoutContext(ctx, v.factory.clock.After, v.factory.requestTimeout)
	}
	return context.WithTimeout(ctx, v.factory.requestTimeout)
}

type clockTimeoutContext struct {
	context.Context

	done chan struct{}
	stop chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
}

func newClockTimeoutContext(parent context.Context, after func(time.Duration) <-chan time.Time, timeout time.Duration) (*clockTimeoutContext, context.CancelFunc) {
	c := &clockTimeoutContext{
		Context: parent,
		done:    make(chan struct{}),
		stop:    make(chan struct{}),
	}
	timer := after(timeout)
	go func() {
		select {
		case <-c.stop:
			return
		case <-parent.Done():
			c.finish()
			return
		case <-timer:
		}
		if parent.Err() != nil {
			c.finish()
			return
		}
		c.mu.Lock()
		if c.err == nil {
			c.err = context.DeadlineExceeded
		}
		c.mu.Unlock()
		c.finish()
	}()
	return c, c.cancel
}

func (c *clockTimeoutContext) Done() <-chan struct{} { return c.done }

func (c *clockTimeoutContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return c.Context.Err()
}

func (c *clockTimeoutContext) finish() {
	c.once.Do(func() {
		close(c.done)
		close(c.stop)
	})
}

func (c *clockTimeoutContext) cancel() {
	c.mu.Lock()
	if c.err == nil {
		c.err = context.Canceled
	}
	c.mu.Unlock()
	c.finish()
}

func scrubError(err *Error, token string) *Error {
	if err == nil || token == "" {
		return err
	}
	if err.Message != "" {
		err.Message = Redact(err.Message, token)
	}
	if err.CurrentHead != "" {
		err.CurrentHead = Redact(err.CurrentHead, token)
	}
	return err
}

func scrubTokens(err *Error, tokens ...string) *Error {
	if err == nil {
		return nil
	}
	if err.Message != "" {
		err.Message = Redact(err.Message, tokens...)
	}
	if err.CurrentHead != "" {
		err.CurrentHead = Redact(err.CurrentHead, tokens...)
	}
	return err
}

func (v *clientView) sendHTTP(ctx context.Context, client *http.Client, method, rawURL string, body []byte, token, ifNoneMatch string) (httpResponse, error, bool) {
	requestURL, parseErr := url.Parse(rawURL)
	if parseErr != nil || !sameOrigin(requestURL, v.factory.baseURLParsed) {
		return httpResponse{}, &Error{Kind: GitHub, Message: "request URL is outside the configured GitHub origin"}, false
	}
	// One attempt shares this deadline across redirects and body reads; a caller may wrap ctx to bound the whole operation.
	reqCtx, cancel := v.requestContext(ctx)
	defer cancel()
	req, err := newHTTPRequest(reqCtx, method, rawURL, nil)
	if err != nil {
		mapped := scrubError(&Error{Kind: GitHub, Message: "invalid request: " + err.Error()}, token)
		return httpResponse{}, mapped, false
	}
	v.factory.applyHeaders(req, token, true)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	displayPath := redirectDisplayPath(requestURL)
	var redirectHeader http.Header
	result, redirectErr := followRedirects(reqCtx, client, redirectRequest{
		method: method,
		url:    requestURL,
		header: req.Header,
		body:   body,
	}, redirectPolicyFor(v.factory.policy.writeRedirect), redirectOptions{
		origin:       v.factory.baseURLParsed,
		displayPath:  displayPath,
		maxRedirects: v.factory.policy.maxRedirects,
		maxBodyBytes: v.factory.maxResponseBodyBytes,
		token:        token,
		onRedirect: func(_ int, header http.Header) error {
			redirectHeader = header.Clone()
			return nil
		},
	})
	if redirectErr != nil {
		var apiErr *Error
		if errors.As(redirectErr, &apiErr) {
			return httpResponse{Status: apiErr.Status, Header: redirectHeader, token: token}, apiErr, false
		}
		mapped, retryable := v.mapTransportError(ctx, reqCtx, redirectErr, token, 0, requestURL.Path)
		return httpResponse{}, mapped, retryable
	}
	resp := result.response
	bodyBytes, readErr := readBoundedResponseBody(resp, v.factory.maxResponseBodyBytes, displayPath)
	if readErr != nil {
		if responseBodyTooLarge(readErr) != nil {
			return httpResponse{
				Status: resp.StatusCode,
				Header: resp.Header.Clone(),
				token:  token,
			}, readErr, false
		}
		mapped, retryable := v.mapTransportError(ctx, reqCtx, readErr, token, resp.StatusCode, requestURL.Path)
		return httpResponse{
			Status: resp.StatusCode,
			Header: resp.Header.Clone(),
			Body:   bodyBytes,
			token:  token,
		}, mapped, retryable
	}
	response := httpResponse{
		Status: resp.StatusCode,
		Header: resp.Header.Clone(),
		Body:   bodyBytes,
		token:  token,
	}
	if isRedirectResponseStatus(resp.StatusCode) {
		return response, scrubError(classifyHTTP(resp.StatusCode, resp.Header, bodyBytes, v.factory.now()), token), false
	}
	return response, nil, false
}

type readSendResult struct {
	response    httpResponse
	err         error
	retryable   bool
	redirectErr bool
}

func (v *clientView) sendReadHTTP(ctx context.Context, rawURL, token, ifNoneMatch string, onRedirect func(int, http.Header) error) readSendResult {
	requestURL, parseErr := url.Parse(rawURL)
	if parseErr != nil || !sameOrigin(requestURL, v.factory.baseURLParsed) {
		return readSendResult{err: &Error{Kind: GitHub, Message: "request URL is outside the configured GitHub origin"}}
	}
	reqCtx, cancel := v.requestContext(ctx)
	defer cancel()
	req, err := newHTTPRequest(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return readSendResult{err: scrubError(&Error{Kind: GitHub, Message: "invalid request: " + err.Error()}, token)}
	}
	v.factory.applyHeaders(req, token, true)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	displayPath := redirectDisplayPath(requestURL)
	result, redirectErr := followRedirects(reqCtx, v.factory.httpClient, redirectRequest{
		method: http.MethodGet,
		url:    requestURL,
		header: req.Header,
	}, redirectPolicyFor(v.factory.policy.readRedirect), redirectOptions{
		origin:       v.factory.baseURLParsed,
		displayPath:  displayPath,
		maxRedirects: v.factory.policy.maxRedirects,
		maxBodyBytes: v.factory.maxResponseBodyBytes,
		token:        token,
		onRedirect: func(status int, header http.Header) error {
			if onRedirect != nil {
				return onRedirect(status, header)
			}
			return nil
		},
	})
	if redirectErr != nil {
		var apiErr *Error
		if errors.As(redirectErr, &apiErr) {
			return readSendResult{err: apiErr, redirectErr: apiErr.Status != 0}
		}
		mapped, retryable := v.mapTransportError(ctx, reqCtx, redirectErr, token, 0, requestURL.Path)
		return readSendResult{err: mapped, retryable: retryable}
	}
	resp := result.response
	bodyBytes, readErr := readBoundedResponseBody(resp, v.factory.maxResponseBodyBytes, displayPath)
	if readErr != nil {
		if responseBodyTooLarge(readErr) != nil {
			return readSendResult{
				response: httpResponse{Status: resp.StatusCode, Header: resp.Header.Clone(), token: token},
				err:      readErr,
			}
		}
		mapped, retryable := v.mapTransportError(ctx, reqCtx, readErr, token, resp.StatusCode, requestURL.Path)
		return readSendResult{
			response:  httpResponse{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: bodyBytes, token: token},
			err:       mapped,
			retryable: retryable,
		}
	}
	return readSendResult{response: httpResponse{
		Status: resp.StatusCode,
		Header: resp.Header.Clone(),
		Body:   bodyBytes,
		token:  token,
	}}
}

func (v *clientView) redirectRateLimitError(status int, now time.Time) *Error {
	g := v.factory.admission
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refreshLocked(now)
	var until time.Time
	var resetAt time.Time
	if g.resetPending && now.Before(g.resetAt) {
		until = g.resetAt
		resetAt = g.resetAt
	}
	if !g.secondaryUntil.IsZero() && now.Before(g.secondaryUntil) && g.secondaryUntil.After(until) {
		until = g.secondaryUntil
	}
	if until.IsZero() {
		return nil
	}
	retryAfter := until.Sub(now)
	if retryAfter < 0 {
		retryAfter = 0
	}
	return &Error{
		Kind:       RateLimited,
		Status:     status,
		Message:    "GitHub rate limit exceeded",
		RetryAfter: retryAfter,
		ResetAt:    resetAt,
	}
}

type tailResult struct {
	text      string
	status    int
	outcomeOK bool
	err       error

	retryableTransport bool
	retryableServer    bool
}

func (v *clientView) getTail(ctx context.Context, method, path string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		return "", nil
	}
	initialURL, err := v.factory.buildURL(path, nil)
	if err != nil {
		return "", err
	}
	attempts := v.factory.policy.maxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		ac, err := v.beginRequestAttempt(ctx, method, initialURL.Path)
		if err != nil {
			return "", err
		}
		timer := v.beginRequest(method)
		result := v.attemptTail(ctx, initialURL, maxBytes, ac)
		end := v.factory.now()
		timer.finish(result.outcomeOK, end)
		if ac.credentialProbe != 0 {
			v.factory.admission.releaseCredentialProbe(ac.credentialProbe)
		}
		if result.err == nil {
			return result.text, nil
		}
		if errors.Is(result.err, context.Canceled) {
			return "", result.err
		}
		if result.retryableTransport && v.factory.policy.retryTransportError && attempt+1 < attempts {
			continue
		}
		if result.retryableServer && v.factory.policy.retryServerError && attempt+1 < attempts {
			continue
		}
		return "", result.err
	}
	return "", &Error{Kind: GitHub, Message: "GitHub request failed"}
}

func canonicalOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil || a.Scheme == "" || a.Host == "" || b.Scheme == "" || b.Host == "" {
		return false
	}
	scheme := strings.ToLower(a.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	return canonicalOrigin(a) == canonicalOrigin(b)
}

func (v *clientView) attemptTail(ctx context.Context, initialURL *url.URL, maxBytes int64, ac requestAttempt) tailResult {
	reqCtx, cancel := v.requestContext(ctx)
	req, err := newHTTPRequest(reqCtx, http.MethodGet, initialURL.String(), nil)
	if err != nil {
		cancel()
		mapped := scrubError(&Error{Kind: GitHub, Message: "invalid request: " + err.Error()}, ac.token)
		return tailResult{err: mapped}
	}
	v.factory.applyHeaders(req, ac.token, true)
	displayPath := redirectDisplayPath(initialURL)
	result, redirectErr := followRedirects(reqCtx, v.factory.httpClient, redirectRequest{
		method: http.MethodGet,
		url:    initialURL,
		header: req.Header,
	}, redirectPolicyFor(v.factory.policy.jobLogRedirect), redirectOptions{
		origin:       initialURL,
		displayPath:  displayPath,
		maxRedirects: v.factory.policy.maxRedirects,
		maxBodyBytes: v.factory.maxResponseBodyBytes,
		token:        ac.token,
		onRedirect: func(status int, header http.Header) error {
			return v.observeRedirectAttempt(ac, status, header)
		},
	})
	if redirectErr != nil {
		var apiErr *Error
		if errors.As(redirectErr, &apiErr) {
			cancel()
			if rlErr := v.observeAttemptPartial(ac, apiErr.Status, nil, nil, v.factory.now(), true); rlErr != nil {
				return tailResult{status: apiErr.Status, outcomeOK: false, err: rlErr}
			}
			return tailResult{status: apiErr.Status, outcomeOK: false, err: apiErr}
		}
		mapped, transportRetryable := v.mapTransportError(ctx, reqCtx, redirectErr, ac.token, 0, initialURL.Path)
		cancel()
		if rlErr := v.observeAttempt(ac, 0, nil, nil, v.factory.now(), true); rlErr != nil {
			return tailResult{err: rlErr}
		}
		if errors.Is(mapped, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
			v.factory.admission.recordAborted(ac.probe)
		} else {
			v.factory.admission.recordTransportError()
		}
		return tailResult{err: mapped, retryableTransport: transportRetryable}
	}
	return v.finishTailResponse(ctx, reqCtx, cancel, result.response, maxBytes, displayPath, ac)
}

func (v *clientView) finishTailResponse(ctx, reqCtx context.Context, cancel context.CancelFunc, resp *http.Response, maxBytes int64, displayPath string, ac requestAttempt) tailResult {
	status := resp.StatusCode
	var (
		text           string
		bodyForObserve []byte
		readErr        error
	)
	if status >= 200 && status < 300 {
		text, readErr = readTail(resp.Body, maxBytes)
		_ = resp.Body.Close()
	} else {
		bodyForObserve, readErr = readBoundedResponseBody(resp, v.factory.maxResponseBodyBytes, displayPath)
	}
	if readErr != nil {
		if tooLarge := responseBodyTooLarge(readErr); tooLarge != nil {
			cancel()
			now := v.factory.now()
			rlErr := v.observeAttemptPartial(ac, status, resp.Header, nil, now, true)
			if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
				return tailResult{status: status, outcomeOK: false, err: callerEndedReadError(ctx, displayPath)}
			}
			if rlErr != nil {
				return tailResult{status: status, outcomeOK: false, err: rlErr}
			}
			return tailResult{
				status:    status,
				outcomeOK: false,
				err:       scrubError(tooLarge, ac.token),
			}
		}
		mapped, transportRetryable := v.mapTransportError(ctx, reqCtx, readErr, ac.token, status, displayPath)
		cancel()
		if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
			_ = v.observeAttemptPartial(ac, status, resp.Header, bodyForObserve, v.factory.now(), true)
			return tailResult{status: status, outcomeOK: false, err: mapped}
		}
		now := v.factory.now()
		rlErr := v.observeAttemptPartial(ac, status, resp.Header, bodyForObserve, now, true)
		if rlErr != nil {
			return tailResult{status: status, outcomeOK: false, err: rlErr}
		}
		if errors.Is(mapped, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
			v.factory.admission.recordAborted(ac.probe)
			return tailResult{status: status, outcomeOK: false, err: mapped}
		}
		if status >= 200 && status < 300 {
			v.factory.admission.recordTransportError()
			return tailResult{
				status:             status,
				outcomeOK:          false,
				err:                mapped,
				retryableTransport: transportRetryable,
			}
		}
		classified := scrubError(classifyHTTP(status, resp.Header, bodyForObserve, now), ac.token)
		return tailResult{
			status:          status,
			outcomeOK:       false,
			err:             classified,
			retryableServer: status >= 500 && transportRetryable,
		}
	}
	now := v.factory.now()
	cancel()
	rlErr := v.observeAttempt(ac, status, resp.Header, bodyForObserve, now, true)
	if rlErr != nil {
		return tailResult{
			status:    status,
			outcomeOK: false,
			err:       rlErr,
		}
	}
	outcomeOK := requestOutcomeOK(status)
	if status >= 200 && status < 300 {
		return tailResult{text: text, status: status, outcomeOK: true}
	}
	classified := scrubError(classifyHTTP(status, resp.Header, bodyForObserve, now), ac.token)
	return tailResult{
		status:          status,
		outcomeOK:       outcomeOK,
		err:             classified,
		retryableServer: status >= 500,
	}
}

func readTail(r io.Reader, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		return "", nil
	}
	maxInt := int64(int(^uint(0) >> 1))
	limit := maxBytes
	if limit > maxInt {
		limit = maxInt
	}
	initialCap := int64(32 * 1024)
	if limit < initialCap {
		initialCap = limit
	}
	chunk := make([]byte, 32*1024)
	tail := make([]byte, 0, int(initialCap))
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			part := chunk[:n]
			partLen := int64(len(part))
			if partLen >= limit {
				tail = append(tail[:0], part[len(part)-int(limit):]...)
			} else {
				if total := int64(len(tail)) + partLen; total > limit {
					drop := int(total - limit)
					copy(tail, tail[drop:])
					tail = tail[:len(tail)-drop]
				}
				tail = append(tail, part...)
			}
		}
		if err == io.EOF {
			return string(tail), nil
		}
		if err != nil {
			return "", err
		}
	}
}
