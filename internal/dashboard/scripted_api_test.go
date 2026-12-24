package dashboard

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

type appRequest struct {
	method   string
	path     string
	rawQuery string
	query    url.Values
	header   http.Header
	replies  chan appReply
}

type appReply struct {
	status      int
	contentType string
	body        []byte
	abort       bool
}

const observePathPrefix = "/api/v1/observe/"

type scriptedAPI struct {
	requests        chan appRequest
	observeRequests chan appRequest
	cancelled       chan appRequest
	observeScripted atomic.Bool
	observeSeen     atomic.Int32
	dropping        atomic.Bool
}

func newScriptedAPI() *scriptedAPI {
	return &scriptedAPI{
		requests:        make(chan appRequest, 64),
		observeRequests: make(chan appRequest, 64),
		cancelled:       make(chan appRequest, 64),
	}
}

func (a *scriptedAPI) recordCancelled(req appRequest) {
	select {
	case a.cancelled <- req:
	default:
	}
}

func dropHTTPConnection(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (a *scriptedAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	observe := strings.HasPrefix(r.URL.Path, observePathPrefix)
	if observe {
		a.observeSeen.Add(1)
		if !a.observeScripted.Load() {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:not-found","detail":"observe is not enabled"}`))
			return
		}
	}
	if a.dropping.Load() {
		dropHTTPConnection(w)
		return
	}
	req := appRequest{
		method:   r.Method,
		path:     r.URL.Path,
		rawQuery: r.URL.RawQuery,
		query:    r.URL.Query(),
		header:   r.Header.Clone(),
		replies:  make(chan appReply, 1),
	}
	target := a.requests
	if observe {
		target = a.observeRequests
	}
	select {
	case target <- req:
	case <-r.Context().Done():
		a.recordCancelled(req)
		return
	}
	var reply appReply
	select {
	case reply = <-req.replies:
	case <-r.Context().Done():
		a.recordCancelled(req)
		return
	}
	if reply.abort {
		dropHTTPConnection(w)
		return
	}
	if reply.contentType != "" {
		w.Header().Set("Content-Type", reply.contentType)
	}
	if reply.status == 0 {
		reply.status = http.StatusOK
	}
	w.WriteHeader(reply.status)
	_, _ = w.Write(reply.body)
}

func openAppPage(t *testing.T, api http.Handler, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAt(t, servePage(t, api), location, opts...)
}

func openAppPageAt(t *testing.T, base, location string, opts ...browser.Option) (context.Context, string) {
	t.Helper()
	return openAppPageAtWithSetup(t, base, location, opts)
}

const appTestTimezone = "UTC"

func openAppPageAtWithSetup(t *testing.T, base, location string, opts []browser.Option, actions ...chromedp.Action[chromedp.Void]) (context.Context, string) {
	t.Helper()
	allOpts := append([]browser.Option{browser.WithManualTimers()}, opts...)
	ctx := browser.New(t, allOpts...)
	steps := append([]chromedp.Action[chromedp.Void]{installFetchCounter(), homepageTimezoneAction(appTestTimezone)}, actions...)
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatalf("failed to install page script: %v", err)
	}
	if _, err := chromedp.Run(ctx, chromedp.Navigate(base+location)); err != nil {
		t.Fatalf("failed to open page: %v", err)
	}
	return ctx, base
}

func waitAppRequest(t *testing.T, api *scriptedAPI) appRequest {
	t.Helper()
	select {
	case req := <-api.requests:
		return req
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the page to make a request")
		return appRequest{}
	}
}

func replyApp(t *testing.T, req appRequest, status int, contentType string, body []byte) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("request has no reply channel")
	}
	select {
	case req.replies <- appReply{status: status, contentType: contentType, body: body}:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out sending reply to page")
	}
}

func abortApp(t *testing.T, api *scriptedAPI, req appRequest) {
	t.Helper()
	if req.replies == nil {
		t.Fatal("request has no reply channel")
	}
	api.dropping.Store(true)
	select {
	case req.replies <- appReply{abort: true}:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out sending abort notice to page")
	}
}
