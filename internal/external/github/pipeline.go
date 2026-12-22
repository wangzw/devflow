package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type httpResponse struct {
	Status int
	Header http.Header
	Body   []byte

	token string
}

type pageResponse struct {
	Status   int
	Header   http.Header
	Body     []byte
	Link     string
	Next     string
	FinalURL *url.URL

	token string
}

func parseAPIMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	message, _, _ := parseErrorBody(body)
	return message
}

func (c *Core) beginExternalRequest(path string) (int, error) {
	turn, err := c.admission.beginExternal()
	if err == nil {
		return turn, nil
	}
	var rl *externalRateLimit
	if errors.As(err, &rl) && rl != nil {
		now := c.now()
		retryAfter := rl.until.Sub(now)
		if retryAfter < 0 {
			retryAfter = 0
		}
		return 0, &Error{
			Kind:       RateLimited,
			Status:     0,
			Message:    "GitHub rate limit exceeded",
			RetryAfter: retryAfter,
			ResetAt:    rl.until,
		}
	}
	return 0, err
}

func (c *Core) checkExternalCredential(token, path string) (uint64, error) {
	probe, blocked := c.admission.credentialProbe(token)
	if blocked {
		return 0, &Error{
			Kind:    Auth,
			Message: "GitHub login has expired; no more requests will be sent before reading " + path + ", log in again",
		}
	}
	return probe, nil
}

type requestAttempt struct {
	token           string
	probe           *waiter
	credentialProbe uint64
	turn            int
}

func (c *Core) beginRequestAttempt(ctx context.Context, method, path string, tick *tickCounter) (requestAttempt, error) {
	if c.policy.callerEndedContext {
		if err := checkExternalCallerContext(ctx, path); err != nil {
			return requestAttempt{}, err
		}
	}
	if !c.policy.waitOnRateLimit {
		if _, err := c.beginExternalRequest(path); err != nil {
			return requestAttempt{}, err
		}
	}
	token, err := c.token(ctx)
	if err != nil {
		return requestAttempt{}, err
	}
	credentialProbe, err := c.checkExternalCredential(token, path)
	if err != nil {
		return requestAttempt{}, err
	}
	probe, err := c.acquire(ctx, method, tick)
	if err != nil {
		if credentialProbe != 0 {
			c.admission.releaseCredentialProbe(credentialProbe)
		}
		return requestAttempt{}, err
	}
	turn, err := c.beginExternalRequest(path)
	if err != nil {
		if probe != nil {
			c.admission.recordAborted(probe)
		}
		if credentialProbe != 0 {
			c.admission.releaseCredentialProbe(credentialProbe)
		}
		return requestAttempt{}, err
	}
	return requestAttempt{
		token:           token,
		probe:           probe,
		credentialProbe: credentialProbe,
		turn:            turn,
	}, nil
}

func (c *Core) rateLimitError(rl *externalRateLimit, status int, header http.Header, body []byte, token string, now time.Time) *Error {
	remaining := rl.until.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	classified := scrubError(classifyHTTP(status, header, body, now), token)
	classified.Kind = RateLimited
	if !c.admission.externalRateLimit {
		return classified
	}
	switch {
	case classified.RetryAfter > 0:
		classified.RetryAfter = remaining
	case !classified.ResetAt.IsZero():
		classified.ResetAt = rl.until
	default:
		classified.RetryAfter = remaining
		if rl.until.After(now) {
			classified.ResetAt = rl.until
		}
	}
	return classified
}

func (c *Core) observeAttempt(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus bool) *Error {
	return c.observeAttemptWithPartial(ac, status, header, body, at, credentialStatus, false)
}

func (c *Core) observeAttemptPartial(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus bool) *Error {
	return c.observeAttemptWithPartial(ac, status, header, body, at, credentialStatus, true)
}

func (c *Core) observeAttemptWithPartial(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus, partial bool) *Error {
	rl := c.admission.observeRequestResponse(ac.turn, status, header, body, at, partial, ac.probe)
	if credentialStatus {
		c.admission.observeCredentialStatus(ac.token, status, ac.credentialProbe)
	}
	if rl == nil {
		return nil
	}
	return c.rateLimitError(rl, status, header, body, ac.token, c.now())
}

func (c *Core) externalPauseRateLimitError(status int, now time.Time) *Error {
	until, paused := c.admission.externalPause()
	if !paused {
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
		ResetAt:    until,
	}
}

func (c *Core) observeRedirectAttempt(ac requestAttempt, status int, header http.Header) error {
	now := c.now()
	rl := c.admission.observeRequestResponse(ac.turn, status, header, nil, now, false, ac.probe)
	if rl != nil {
		return c.rateLimitError(rl, status, header, nil, ac.token, now)
	}
	if err := c.externalPauseRateLimitError(status, now); err != nil {
		return err
	}
	if err := c.redirectRateLimitError(status, now); err != nil {
		return err
	}
	return nil
}

func (c *Core) getPage(ctx context.Context, method string, pageURL *url.URL, conditional bool, tick *tickCounter, opts ...requestOption) (pageResponse, error) {
	options := resolveRequestOptions(opts)
	attempts := c.policy.maxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		ac, err := c.beginRequestAttempt(ctx, method, pageURL.Path, tick)
		if err != nil {
			return pageResponse{}, err
		}
		page, retry, err := c.getPageAttempt(ctx, method, pageURL, conditional, options, ac, attempt, attempts)
		if ac.credentialProbe != 0 {
			c.admission.releaseCredentialProbe(ac.credentialProbe)
		}
		if retry {
			continue
		}
		if err != nil {
			return pageResponse{}, err
		}
		base := page.FinalURL
		if base == nil {
			base = pageURL
		}
		next, linkErr := resolveNextLinkHeader(page.Link, base)
		if linkErr != nil {
			return pageResponse{}, scrubError(&Error{
				Kind:    GitHub,
				Status:  page.Status,
				Message: "invalid Link header: " + linkErr.Error(),
			}, page.token)
		}
		page.Next = next
		return page, nil
	}
	return pageResponse{}, &Error{Kind: GitHub, Message: "GitHub request failed"}
}

func (c *Core) getPageAttempt(ctx context.Context, method string, pageURL *url.URL, conditional bool, options requestOptions, ac requestAttempt, attempt, attempts int) (pageResponse, bool, error) {
	rawURL := pageURL.String()
	keyPath := pageURL.EscapedPath()
	keyQuery := pageURL.Query()
	var (
		key      string
		cached   cacheEntry
		hasCache bool
		ifNone   string
	)
	if conditional {
		key = cacheKey(ac.token, http.MethodGet, keyPath, keyQuery)
		cached, hasCache = c.cache.get(key)
		if hasCache && cached.ETag != "" {
			ifNone = cached.ETag
		}
	}
	timer := c.beginRequest(method)
	result := c.sendReadHTTP(ctx, rawURL, ac.token, ifNone, func(status int, header http.Header) error {
		return c.observeRedirectAttempt(ac, status, header)
	})
	end := c.now()
	resp := result.response
	if result.err != nil {
		sendErr := result.err
		if !c.policy.callerEndedContext && errors.Is(sendErr, context.Canceled) {
			timer.finish(false, end)
			c.admission.recordAborted(ac.probe)
			return pageResponse{}, false, sendErr
		}
		if result.redirectErr {
			var apiErr *Error
			if errors.As(sendErr, &apiErr) {
				if rlErr := c.observeAttemptPartial(ac, apiErr.Status, nil, nil, end, true); rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				timer.finishOutcome(errorOutcome(apiErr, options), end)
			} else {
				if rlErr := c.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				if c.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
					timer.finish(false, end)
					return pageResponse{}, false, sendErr
				}
				if errors.Is(sendErr, context.Canceled) {
					c.admission.recordAborted(ac.probe)
				} else {
					c.admission.recordTransportError()
				}
				timer.finish(false, end)
			}
			return pageResponse{}, false, sendErr
		}
		if tooLarge := responseBodyTooLarge(sendErr); tooLarge != nil {
			if resp.Status != 0 {
				rlErr := c.observeAttemptPartial(ac, resp.Status, resp.Header, nil, end, true)
				if c.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
					timer.finish(false, end)
					return pageResponse{}, false, callerEndedReadError(ctx, pageURL.Path)
				}
				if rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				classified := scrubError(tooLarge, ac.token)
				if resp.Status >= 200 && resp.Status < 300 {
					c.admission.recordTransportError()
					timer.finish(false, end)
				} else {
					timer.finishOutcome(errorOutcome(classified, options), end)
				}
				return pageResponse{}, false, classified
			}
			if rlErr := c.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
				timer.finishOutcome(errorOutcome(rlErr, options), end)
				return pageResponse{}, false, rlErr
			}
			c.admission.recordTransportError()
			timer.finishOutcome(errorOutcome(scrubError(tooLarge, ac.token), options), end)
			return pageResponse{}, false, scrubError(tooLarge, ac.token)
		}
		if resp.Status != 0 {
			if c.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
				timer.finish(false, end)
				_ = c.observeAttemptPartial(ac, resp.Status, resp.Header, resp.Body, end, true)
				return pageResponse{}, false, callerEndedReadError(ctx, pageURL.Path)
			}
			if rlErr := c.observeAttemptPartial(ac, resp.Status, resp.Header, resp.Body, end, true); rlErr != nil {
				timer.finishOutcome(errorOutcome(rlErr, options), end)
				return pageResponse{}, false, rlErr
			}
			if resp.Status >= 200 && resp.Status < 300 {
				if errors.Is(sendErr, context.Canceled) {
					c.admission.recordAborted(ac.probe)
				} else {
					c.admission.recordTransportError()
				}
				timer.finish(false, end)
				if result.retryable && c.policy.retryTransportError && attempt+1 < attempts {
					return pageResponse{}, true, nil
				}
				return pageResponse{}, false, sendErr
			}
			classified := scrubError(classifyHTTP(resp.Status, resp.Header, resp.Body, end), ac.token)
			timer.finishOutcome(errorOutcome(classified, options), end)
			if resp.Status >= 500 && c.policy.retryServerError && result.retryable && attempt+1 < attempts {
				return pageResponse{}, true, nil
			}
			return pageResponse{}, false, classified
		}
		if c.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
			timer.finish(false, end)
			_ = c.observeAttempt(ac, 0, nil, nil, end, true)
			return pageResponse{}, false, sendErr
		}
		if rlErr := c.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
			timer.finishOutcome(errorOutcome(rlErr, options), end)
			return pageResponse{}, false, rlErr
		}
		if errors.Is(sendErr, context.Canceled) {
			timer.finish(false, end)
			c.admission.recordAborted(ac.probe)
			return pageResponse{}, false, sendErr
		}
		c.admission.recordTransportError()
		timer.finish(false, end)
		if result.retryable && c.policy.retryTransportError && attempt+1 < attempts {
			return pageResponse{}, true, nil
		}
		return pageResponse{}, false, sendErr
	}

	if resp.Status == http.StatusNotModified && (!conditional || !hasCache) {
		timer.finishOutcome(metricOutcomeError, end)
	} else {
		timer.finishOutcome(responseOutcome(resp.Status, resp.Header, resp.Body, end, options), end)
	}
	if rlErr := c.observeAttempt(ac, resp.Status, resp.Header, resp.Body, end, true); rlErr != nil {
		return pageResponse{}, false, rlErr
	}

	if resp.Status == http.StatusNotModified && !conditional {
		return pageResponse{}, false, scrubError(&Error{
			Kind:    GitHub,
			Status:  resp.Status,
			Message: fmt.Sprintf("reading %s returned HTTP 304: received 304 to an unconditional request", redirectDisplayPath(pageURL)),
		}, ac.token)
	}

	if conditional && resp.Status == http.StatusNotModified {
		if !hasCache {
			return pageResponse{}, false, scrubError(
				&Error{Kind: GitHub, Status: resp.Status, Message: "received 304 without a cached response"},
				ac.token,
			)
		}
		link := cached.Link
		base := result.finalURL
		if base == nil {
			base = pageURL
		}
		if updated, ok := updatedLinkHeader(resp.Header, base); ok {
			link = updated
			c.cache.put(key, cacheEntry{
				ETag: cached.ETag,
				Link: link,
				Body: cached.Body,
			})
		}
		return pageResponse{
			Status:   resp.Status,
			Header:   resp.Header,
			Body:     cached.Body,
			Link:     link,
			FinalURL: result.finalURL,
			token:    ac.token,
		}, false, nil
	}

	if conditional {
		switch {
		case resp.Status >= 200 && resp.Status < 300:
			if etag := headerValue(resp.Header, "ETag"); etag != "" {
				c.cache.put(key, cacheEntry{
					ETag: etag,
					Link: linkHeader(resp.Header),
					Body: resp.Body,
				})
			} else {
				c.cache.delete(key)
			}
		case resp.Status == http.StatusNotFound:
			c.cache.delete(key)
		}
	}

	if resp.Status >= 200 && resp.Status < 300 {
		return pageResponse{
			Status:   resp.Status,
			Header:   resp.Header,
			Body:     resp.Body,
			Link:     linkHeader(resp.Header),
			FinalURL: result.finalURL,
			token:    ac.token,
		}, false, nil
	}

	classified := scrubError(classifyHTTP(resp.Status, resp.Header, resp.Body, end), ac.token)
	if classified.Kind == RateLimited {
		return pageResponse{}, false, classified
	}
	if resp.Status >= 500 && c.policy.retryServerError && attempt+1 < attempts {
		return pageResponse{}, true, nil
	}
	return pageResponse{}, false, classified
}

func (c *Core) getJSON(ctx context.Context, tick *tickCounter, method, path string, query url.Values, conditional bool, out any, opts ...requestOption) error {
	_, err := c.getJSONToken(ctx, tick, method, path, query, conditional, out, opts...)
	return err
}

func (c *Core) getJSONToken(ctx context.Context, tick *tickCounter, method, path string, query url.Values, conditional bool, out any, opts ...requestOption) (string, error) {
	pageURL, err := c.buildURL(path, query)
	if err != nil {
		return "", err
	}
	page, err := c.getPage(ctx, method, pageURL, conditional, tick, opts...)
	if err != nil {
		return "", err
	}
	if out == nil {
		return page.token, nil
	}
	if err := json.Unmarshal(page.Body, out); err != nil {
		return page.token, scrubError(&Error{Kind: GitHub, Status: page.Status, Message: "decode response: " + err.Error()}, page.token)
	}
	return page.token, nil
}

func (c *Core) buildWriteRequest(path string, query url.Values, body any) (string, []byte, error) {
	requestURL, err := c.buildURL(path, query)
	if err != nil {
		return "", nil, err
	}
	var bodyBytes []byte
	if body != nil {
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return "", nil, &Error{Kind: GitHub, Message: "encode request body: " + err.Error()}
		}
	}
	return requestURL.String(), bodyBytes, nil
}

func (c *Core) doWrite(ctx context.Context, tick *tickCounter, method, httpMethod, path string, query url.Values, body any, retry bool) (httpResponse, error) {
	if err := c.requireWrites(); err != nil {
		return httpResponse{}, err
	}
	rawURL, bodyBytes, err := c.buildWriteRequest(path, query, body)
	if err != nil {
		return httpResponse{}, err
	}
	attempts := 1
	switch {
	case retry:
		attempts = c.policy.maxAttempts
	case method == "RerunFailedJobs":
		attempts = c.policy.rerunFailedJobsAttempts
	}
	if attempts <= 0 {
		attempts = 1
	}
	var last httpResponse
	for attempt := 0; attempt < attempts; attempt++ {
		token, err := c.token(ctx)
		if err != nil {
			return httpResponse{}, err
		}
		probe, err := c.acquire(ctx, method, tick)
		if err != nil {
			return httpResponse{}, err
		}
		timer := c.beginRequest(method)
		resp, sendErr, retryable := c.sendHTTP(ctx, c.httpClient, httpMethod, rawURL, bodyBytes, token, "")
		end := c.now()
		if sendErr != nil {
			timer.finish(false, end)
			if errors.Is(sendErr, context.Canceled) {
				c.admission.recordAborted(probe)
				return httpResponse{}, sendErr
			}
			if tooLarge := responseBodyTooLarge(sendErr); tooLarge != nil {
				if resp.Status >= 200 && resp.Status < 300 {
					c.admission.recordTransportError()
				} else if resp.Status != 0 {
					c.admission.observeResponseProbe(resp.Status, resp.Header, nil, end, probe)
				} else {
					c.admission.recordTransportError()
				}
				return httpResponse{}, scrubError(tooLarge, token)
			}
			if isRedirectResponseStatus(resp.Status) {
				c.admission.observeResponseProbe(resp.Status, resp.Header, resp.Body, end, probe)
				return httpResponse{}, sendErr
			}
			if resp.Status >= 200 && resp.Status < 300 {
				c.admission.recordTransportError()
				if retryable && c.policy.retryTransportError && attempt+1 < attempts {
					continue
				}
				return httpResponse{}, sendErr
			}
			if resp.Status != 0 {
				c.admission.observeResponseProbe(resp.Status, resp.Header, resp.Body, end, probe)
				if resp.Status >= 500 && c.policy.retryServerError && retryable && attempt+1 < attempts {
					continue
				}
				return resp, nil
			}
			c.admission.recordTransportError()
			if retryable && c.policy.retryTransportError && attempt+1 < attempts {
				continue
			}
			return httpResponse{}, sendErr
		}
		timer.finish(requestOutcomeOK(resp.Status), end)
		c.admission.observeResponseProbe(resp.Status, resp.Header, resp.Body, end, probe)
		last = resp
		if resp.Status >= 500 && c.policy.retryServerError && attempt+1 < attempts {
			continue
		}
		return resp, nil
	}
	return last, nil
}

func (v *clientView) getJSON(ctx context.Context, method, path string, query url.Values, conditional bool, out any, opts ...requestOption) error {
	return v.factory.getJSON(ctx, v.tick, method, path, query, conditional, out, opts...)
}

func (v *clientView) doWrite(ctx context.Context, method, httpMethod, path string, query url.Values, body any, retry bool) (httpResponse, error) {
	return v.factory.doWrite(ctx, v.tick, method, httpMethod, path, query, body, retry)
}
