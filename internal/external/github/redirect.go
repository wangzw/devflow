package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// RedirectPolicy selects how one logical request treats redirect responses.
type RedirectPolicy int

const (
	// RedirectNone returns every 3xx response as the final response without following it.
	RedirectNone RedirectPolicy = iota
	// RedirectSameOrigin follows 301, 302, 307 and 308 responses only to the configured origin.
	RedirectSameOrigin
	// RedirectCrossOriginStripAuth follows 302 responses across origins and drops
	// Authorization and X-GitHub-Api-Version after leaving the origin, never
	// restoring them on later hops.
	RedirectCrossOriginStripAuth
)

type redirectRequest struct {
	method string
	url    *url.URL
	header http.Header
	body   []byte
}

type redirectOptions struct {
	origin       *url.URL
	displayPath  string
	maxRedirects int
	maxBodyBytes int64
	onRedirect   func(status int, header http.Header) error
	token        string
}

type redirectResult struct {
	response  *http.Response
	url       *url.URL
	redirects int
}

// clientWithoutRedirects returns a shallow copy of client whose CheckRedirect
// returns http.ErrUseLastResponse. The input client and its Transport are not modified.
func clientWithoutRedirects(client *http.Client) *http.Client {
	if client == nil {
		return nil
	}
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &copied
}

// redirectStatusTransport records the last response status so a malformed
// Location header, which net/http rejects before CheckRedirect runs, can still
// be reported with its redirect status.
type redirectStatusTransport struct {
	base http.RoundTripper

	mu     sync.Mutex
	status int
	header http.Header
}

func (t *redirectStatusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if resp != nil {
		header := resp.Header.Clone()
		t.mu.Lock()
		t.status = resp.StatusCode
		t.header = header
		t.mu.Unlock()
	}
	return resp, err
}

func (t *redirectStatusTransport) lastResponse() (int, http.Header) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status, t.header.Clone()
}

func isLocationParseFailure(err error) bool {
	return err != nil && strings.Contains(err.Error(), "failed to parse Location header")
}

// followRedirects executes req under policy on a copy of client that disables
// automatic redirect following. Redirect response bodies are drained and closed
// within maxBodyBytes; the returned final response body stays open for the caller.
func followRedirects(ctx context.Context, client *http.Client, req redirectRequest, policy RedirectPolicy, opts redirectOptions) (*redirectResult, error) {
	if req.url == nil {
		return nil, &Error{Kind: GitHub, Message: "invalid request URL"}
	}
	if client == nil {
		return nil, &Error{Kind: GitHub, Message: "HTTP client is nil"}
	}
	method := req.method
	if method == "" {
		method = http.MethodGet
	}
	initial := *req.url
	origin := opts.origin
	if origin == nil {
		origin = &initial
	}
	displayPath := opts.displayPath
	if displayPath == "" {
		displayPath = redirectDisplayPath(&initial)
	}
	maxRedirects := opts.maxRedirects
	if maxRedirects <= 0 {
		maxRedirects = MaxRedirects
	}
	maxBodyBytes := opts.maxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = MaxResponseBodyBytes
	}
	client = clientWithoutRedirects(client)
	statusTransport := &redirectStatusTransport{base: client.Transport}
	if statusTransport.base == nil {
		statusTransport.base = http.DefaultTransport
	}
	client.Transport = statusTransport
	current := initial
	headers := req.header.Clone()
	stripAuth := false
	redirects := 0
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		httpReq, err := newHTTPRequest(ctx, method, current.String(), req.body)
		if err != nil {
			return nil, scrubError(&Error{Kind: GitHub, Message: "invalid request: " + err.Error()}, opts.token)
		}
		if headers != nil {
			httpReq.Header = headers.Clone()
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if status, header := statusTransport.lastResponse(); status != 0 && isLocationParseFailure(err) {
				if opts.onRedirect != nil {
					if observeErr := opts.onRedirect(status, header); observeErr != nil {
						return nil, observeErr
					}
				}
				return nil, scrubError(&Error{
					Kind:    GitHub,
					Status:  status,
					Message: fmt.Sprintf("reading %s returned HTTP %d, %s", displayPath, status, "redirect URL is invalid"),
				}, opts.token)
			}
			return nil, err
		}
		if !followsRedirect(resp.StatusCode, policy) {
			return &redirectResult{response: resp, url: &current, redirects: redirects}, nil
		}
		bodyErr := discardRedirectBody(ctx, resp, maxBodyBytes, displayPath, opts.token)
		var observeErr error
		if opts.onRedirect != nil {
			observeErr = opts.onRedirect(resp.StatusCode, resp.Header)
		}
		if bodyErr != nil {
			return nil, bodyErr
		}
		if observeErr != nil {
			return nil, observeErr
		}
		next, err := redirectTarget(&current, headerValue(resp.Header, "Location"))
		if err != nil {
			return nil, scrubError(&Error{
				Kind:    GitHub,
				Status:  resp.StatusCode,
				Message: fmt.Sprintf("reading %s returned HTTP %d, %s", displayPath, resp.StatusCode, err.Error()),
			}, opts.token)
		}
		switch policy {
		case RedirectSameOrigin:
			if !sameOrigin(next, origin) {
				return nil, scrubError(&Error{
					Kind:    GitHub,
					Status:  resp.StatusCode,
					Message: fmt.Sprintf("reading %s returned HTTP %d, redirected to another host %s; not following", displayPath, resp.StatusCode, next.Host),
				}, opts.token)
			}
		case RedirectCrossOriginStripAuth:
			if !sameOrigin(next, origin) {
				stripAuth = true
			}
		}
		if redirects >= maxRedirects {
			return nil, scrubError(&Error{
				Kind:    GitHub,
				Status:  resp.StatusCode,
				Message: fmt.Sprintf("reading %s returned HTTP %d, exceeded %d redirects", displayPath, resp.StatusCode, maxRedirects),
			}, opts.token)
		}
		redirects++
		if stripAuth && headers != nil {
			deleteHeaderFold(headers, "Authorization")
			deleteHeaderFold(headers, "X-GitHub-Api-Version")
		}
		current = *next
	}
}

func followsRedirect(status int, policy RedirectPolicy) bool {
	switch policy {
	case RedirectSameOrigin:
		return isRedirectStatus(status)
	case RedirectCrossOriginStripAuth:
		return status == http.StatusFound
	default:
		return false
	}
}

func isRedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// isRedirectResponseStatus reports any 3xx response, including those not followed by a policy.
func isRedirectResponseStatus(status int) bool {
	return status >= 300 && status < 400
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
	if current == nil {
		return nil, errors.New("redirect URL is invalid")
	}
	next := current.ResolveReference(ref)
	if next.User != nil {
		return nil, errors.New("redirect URL cannot contain user information")
	}
	if !strings.EqualFold(next.Scheme, "http") && !strings.EqualFold(next.Scheme, "https") {
		return nil, errors.New("redirect URL must use http or https")
	}
	if next.Opaque != "" || next.Host == "" || next.Hostname() == "" {
		return nil, errors.New("redirect URL is invalid")
	}
	next.Fragment = ""
	next.RawFragment = ""
	return next, nil
}

func discardRedirectBody(ctx context.Context, resp *http.Response, limit int64, displayPath, token string) error {
	if resp == nil || resp.Body == nil {
		return nil
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	n, err := io.CopyN(io.Discard, resp.Body, limit+1)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return scrubError(&Error{
			Kind:    GitHub,
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("reading response body for %s failed: %v", displayPath, err),
		}, token)
	}
	if n > limit {
		return scrubError(&Error{
			Kind:    GitHub,
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("GitHub response body for %s is too large (limit %d bytes)", displayPath, limit),
		}, token)
	}
	return nil
}

func deleteHeaderFold(header http.Header, name string) {
	for key := range header {
		if strings.EqualFold(key, name) {
			delete(header, key)
		}
	}
}

func redirectDisplayPath(u *url.URL) string {
	if u == nil {
		return "/"
	}
	path := u.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}
