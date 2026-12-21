package rest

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

func (v *clientView) beginExternalRequest(path string) (int, error) {
	turn, err := v.factory.admission.beginExternal()
	if err == nil {
		return turn, nil
	}
	var rl *externalRateLimit
	if errors.As(err, &rl) && rl != nil {
		now := v.factory.now()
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

func (v *clientView) checkExternalCredential(token, path string) (uint64, error) {
	probe, blocked := v.factory.admission.credentialProbe(token)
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

func (v *clientView) beginRequestAttempt(ctx context.Context, method, path string) (requestAttempt, error) {
	if v.factory.policy.callerEndedContext {
		if err := checkExternalCallerContext(ctx, path); err != nil {
			return requestAttempt{}, err
		}
	}
	if !v.factory.policy.waitOnRateLimit {
		if _, err := v.beginExternalRequest(path); err != nil {
			return requestAttempt{}, err
		}
	}
	token, err := v.token(ctx)
	if err != nil {
		return requestAttempt{}, err
	}
	credentialProbe, err := v.checkExternalCredential(token, path)
	if err != nil {
		return requestAttempt{}, err
	}
	probe, err := v.acquire(ctx, method)
	if err != nil {
		if credentialProbe != 0 {
			v.factory.admission.releaseCredentialProbe(credentialProbe)
		}
		return requestAttempt{}, err
	}
	turn, err := v.beginExternalRequest(path)
	if err != nil {
		if probe != nil {
			v.factory.admission.recordAborted(probe)
		}
		if credentialProbe != 0 {
			v.factory.admission.releaseCredentialProbe(credentialProbe)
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

func (v *clientView) rateLimitError(rl *externalRateLimit, status int, header http.Header, body []byte, token string, now time.Time) *Error {
	remaining := rl.until.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	classified := scrubError(classifyHTTP(status, header, body, now), token)
	classified.Kind = RateLimited
	if !v.factory.admission.externalRateLimit {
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

func (v *clientView) observeAttempt(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus bool) *Error {
	return v.observeAttemptWithPartial(ac, status, header, body, at, credentialStatus, false)
}

func (v *clientView) observeAttemptPartial(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus bool) *Error {
	return v.observeAttemptWithPartial(ac, status, header, body, at, credentialStatus, true)
}

func (v *clientView) observeAttemptWithPartial(ac requestAttempt, status int, header http.Header, body []byte, at time.Time, credentialStatus, partial bool) *Error {
	rl := v.factory.admission.observeRequestResponse(ac.turn, status, header, body, at, partial)
	if credentialStatus {
		v.factory.admission.observeCredentialStatus(ac.token, status, ac.credentialProbe)
	}
	if rl == nil {
		return nil
	}
	return v.rateLimitError(rl, status, header, body, ac.token, v.factory.now())
}

func (v *clientView) externalPauseRateLimitError(status int, now time.Time) *Error {
	until, paused := v.factory.admission.externalPause()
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

func (v *clientView) observeRedirectAttempt(ac requestAttempt, status int, header http.Header) error {
	now := v.factory.now()
	rl := v.factory.admission.observeRequestResponse(ac.turn, status, header, nil, now, false)
	if rl != nil {
		return v.rateLimitError(rl, status, header, nil, ac.token, now)
	}
	if err := v.externalPauseRateLimitError(status, now); err != nil {
		return err
	}
	if err := v.redirectRateLimitError(status, now); err != nil {
		return err
	}
	return nil
}

func (v *clientView) getPage(ctx context.Context, method string, pageURL *url.URL, conditional bool, opts ...requestOption) (pageResponse, error) {
	options := resolveRequestOptions(opts)
	attempts := v.factory.policy.maxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		ac, err := v.beginRequestAttempt(ctx, method, pageURL.Path)
		if err != nil {
			return pageResponse{}, err
		}
		page, retry, err := v.getPageAttempt(ctx, method, pageURL, conditional, options, ac, attempt, attempts)
		if ac.credentialProbe != 0 {
			v.factory.admission.releaseCredentialProbe(ac.credentialProbe)
		}
		if retry {
			continue
		}
		return page, err
	}
	return pageResponse{}, &Error{Kind: GitHub, Message: "GitHub request failed"}
}

func (v *clientView) getPageAttempt(ctx context.Context, method string, pageURL *url.URL, conditional bool, options requestOptions, ac requestAttempt, attempt, attempts int) (pageResponse, bool, error) {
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
		cached, hasCache = v.factory.cache.get(key)
		if hasCache && cached.ETag != "" {
			ifNone = cached.ETag
		}
	}
	timer := v.beginRequest(method)
	result := v.sendReadHTTP(ctx, rawURL, ac.token, ifNone, func(status int, header http.Header) error {
		return v.observeRedirectAttempt(ac, status, header)
	})
	end := v.factory.now()
	resp := result.response
	if result.err != nil {
		sendErr := result.err
		if !v.factory.policy.callerEndedContext && errors.Is(sendErr, context.Canceled) {
			timer.finish(false, end)
			v.factory.admission.recordAborted(ac.probe)
			return pageResponse{}, false, sendErr
		}
		if result.redirectErr {
			var apiErr *Error
			if errors.As(sendErr, &apiErr) {
				if rlErr := v.observeAttemptPartial(ac, apiErr.Status, nil, nil, end, true); rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				timer.finishOutcome(errorOutcome(apiErr, options), end)
			} else {
				if rlErr := v.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
					timer.finish(false, end)
					return pageResponse{}, false, sendErr
				}
				if errors.Is(sendErr, context.Canceled) {
					v.factory.admission.recordAborted(ac.probe)
				} else {
					v.factory.admission.recordTransportError()
				}
				timer.finish(false, end)
			}
			return pageResponse{}, false, sendErr
		}
		if tooLarge := responseBodyTooLarge(sendErr); tooLarge != nil {
			if resp.Status != 0 {
				rlErr := v.observeAttemptPartial(ac, resp.Status, resp.Header, nil, end, true)
				if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
					timer.finish(false, end)
					return pageResponse{}, false, callerEndedReadError(ctx, pageURL.Path)
				}
				if rlErr != nil {
					timer.finishOutcome(errorOutcome(rlErr, options), end)
					return pageResponse{}, false, rlErr
				}
				classified := scrubError(tooLarge, ac.token)
				if resp.Status >= 200 && resp.Status < 300 {
					v.factory.admission.recordTransportError()
					timer.finish(false, end)
				} else {
					timer.finishOutcome(errorOutcome(classified, options), end)
				}
				return pageResponse{}, false, classified
			}
			if rlErr := v.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
				timer.finishOutcome(errorOutcome(rlErr, options), end)
				return pageResponse{}, false, rlErr
			}
			v.factory.admission.recordTransportError()
			timer.finishOutcome(errorOutcome(scrubError(tooLarge, ac.token), options), end)
			return pageResponse{}, false, scrubError(tooLarge, ac.token)
		}
		if resp.Status != 0 {
			if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
				timer.finish(false, end)
				_ = v.observeAttemptPartial(ac, resp.Status, resp.Header, resp.Body, end, true)
				return pageResponse{}, false, callerEndedReadError(ctx, pageURL.Path)
			}
			if rlErr := v.observeAttemptPartial(ac, resp.Status, resp.Header, resp.Body, end, true); rlErr != nil {
				timer.finishOutcome(errorOutcome(rlErr, options), end)
				return pageResponse{}, false, rlErr
			}
			if resp.Status >= 200 && resp.Status < 300 {
				if errors.Is(sendErr, context.Canceled) {
					v.factory.admission.recordAborted(ac.probe)
				} else {
					v.factory.admission.recordTransportError()
				}
				timer.finish(false, end)
				if result.retryable && v.factory.policy.retryTransportError && attempt+1 < attempts {
					return pageResponse{}, true, nil
				}
				return pageResponse{}, false, sendErr
			}
			classified := scrubError(classifyHTTP(resp.Status, resp.Header, resp.Body, end), ac.token)
			timer.finishOutcome(errorOutcome(classified, options), end)
			if resp.Status >= 500 && v.factory.policy.retryServerError && result.retryable && attempt+1 < attempts {
				return pageResponse{}, true, nil
			}
			return pageResponse{}, false, classified
		}
		if v.factory.policy.callerEndedContext && ctx != nil && ctx.Err() != nil {
			timer.finish(false, end)
			_ = v.observeAttempt(ac, 0, nil, nil, end, true)
			return pageResponse{}, false, sendErr
		}
		if rlErr := v.observeAttempt(ac, 0, nil, nil, end, true); rlErr != nil {
			timer.finishOutcome(errorOutcome(rlErr, options), end)
			return pageResponse{}, false, rlErr
		}
		if errors.Is(sendErr, context.Canceled) {
			timer.finish(false, end)
			v.factory.admission.recordAborted(ac.probe)
			return pageResponse{}, false, sendErr
		}
		v.factory.admission.recordTransportError()
		timer.finish(false, end)
		if result.retryable && v.factory.policy.retryTransportError && attempt+1 < attempts {
			return pageResponse{}, true, nil
		}
		return pageResponse{}, false, sendErr
	}

	if resp.Status == http.StatusNotModified && (!conditional || !hasCache) {
		timer.finishOutcome(metricOutcomeError, end)
	} else {
		timer.finishOutcome(responseOutcome(resp.Status, resp.Header, resp.Body, end, options), end)
	}
	if rlErr := v.observeAttempt(ac, resp.Status, resp.Header, resp.Body, end, true); rlErr != nil {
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
			v.factory.cache.put(key, cacheEntry{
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
				v.factory.cache.put(key, cacheEntry{
					ETag: etag,
					Link: linkHeader(resp.Header),
					Body: resp.Body,
				})
			} else {
				v.factory.cache.delete(key)
			}
		case resp.Status == http.StatusNotFound:
			v.factory.cache.delete(key)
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
	if resp.Status >= 500 && v.factory.policy.retryServerError && attempt+1 < attempts {
		return pageResponse{}, true, nil
	}
	return pageResponse{}, false, classified
}

func (v *clientView) getJSON(ctx context.Context, method, path string, query url.Values, conditional bool, out any, opts ...requestOption) error {
	_, err := v.getJSONToken(ctx, method, path, query, conditional, out, opts...)
	return err
}

func (v *clientView) getJSONToken(ctx context.Context, method, path string, query url.Values, conditional bool, out any, opts ...requestOption) (string, error) {
	pageURL, err := v.factory.buildURL(path, query)
	if err != nil {
		return "", err
	}
	page, err := v.getPage(ctx, method, pageURL, conditional, opts...)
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

func (v *clientView) buildWriteRequest(path string, query url.Values, body any) (string, []byte, error) {
	requestURL, err := v.factory.buildURL(path, query)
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

func (v *clientView) doWrite(ctx context.Context, method, httpMethod, path string, query url.Values, body any, retry bool) (httpResponse, error) {
	if err := v.requireWrites(); err != nil {
		return httpResponse{}, err
	}
	rawURL, bodyBytes, err := v.buildWriteRequest(path, query, body)
	if err != nil {
		return httpResponse{}, err
	}
	attempts := 1
	switch {
	case retry:
		attempts = v.factory.policy.maxAttempts
	case method == "RerunFailedJobs":
		attempts = v.factory.policy.rerunFailedJobsAttempts
	}
	if attempts <= 0 {
		attempts = 1
	}
	var last httpResponse
	for attempt := 0; attempt < attempts; attempt++ {
		token, err := v.token(ctx)
		if err != nil {
			return httpResponse{}, err
		}
		probe, err := v.acquire(ctx, method)
		if err != nil {
			return httpResponse{}, err
		}
		timer := v.beginRequest(method)
		resp, sendErr, retryable := v.sendHTTP(ctx, v.factory.httpClient, httpMethod, rawURL, bodyBytes, token, "")
		end := v.factory.now()
		if sendErr != nil {
			timer.finish(false, end)
			if errors.Is(sendErr, context.Canceled) {
				v.factory.admission.recordAborted(probe)
				return httpResponse{}, sendErr
			}
			if tooLarge := responseBodyTooLarge(sendErr); tooLarge != nil {
				if resp.Status >= 200 && resp.Status < 300 {
					v.factory.admission.recordTransportError()
				} else if resp.Status != 0 {
					v.factory.admission.observeResponse(resp.Status, resp.Header, nil, end)
				} else {
					v.factory.admission.recordTransportError()
				}
				return httpResponse{}, scrubError(tooLarge, token)
			}
			if isRedirectResponseStatus(resp.Status) {
				v.factory.admission.observeResponse(resp.Status, resp.Header, resp.Body, end)
				return httpResponse{}, sendErr
			}
			if resp.Status >= 200 && resp.Status < 300 {
				v.factory.admission.recordTransportError()
				if retryable && v.factory.policy.retryTransportError && attempt+1 < attempts {
					continue
				}
				return httpResponse{}, sendErr
			}
			if resp.Status != 0 {
				v.factory.admission.observeResponse(resp.Status, resp.Header, resp.Body, end)
				if resp.Status >= 500 && v.factory.policy.retryServerError && retryable && attempt+1 < attempts {
					continue
				}
				return resp, nil
			}
			v.factory.admission.recordTransportError()
			if retryable && v.factory.policy.retryTransportError && attempt+1 < attempts {
				continue
			}
			return httpResponse{}, sendErr
		}
		timer.finish(requestOutcomeOK(resp.Status), end)
		v.factory.admission.observeResponse(resp.Status, resp.Header, resp.Body, end)
		last = resp
		if resp.Status >= 500 && v.factory.policy.retryServerError && attempt+1 < attempts {
			continue
		}
		return resp, nil
	}
	return last, nil
}
