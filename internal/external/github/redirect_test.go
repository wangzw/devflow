package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestRedirectConstants checks the redirect limits and zero-value policy.
func TestRedirectConstants(t *testing.T) {
	if MaxRedirects != 10 {
		t.Fatalf("MaxRedirects = %d, want 10", MaxRedirects)
	}
	if MaxResponseBodyBytes != int64(64<<20) {
		t.Fatalf("MaxResponseBodyBytes = %d, want %d", MaxResponseBodyBytes, int64(64<<20))
	}
	var policy RedirectPolicy
	if policy != RedirectNone {
		t.Fatalf("zero RedirectPolicy = %v, want RedirectNone", policy)
	}
}

// TestRedirectNoneReturnsEveryThreeXXResponse checks RedirectNone never follows redirects.
func TestRedirectNoneReturnsEveryThreeXXResponse(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			var nextHits atomic.Int32
			next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nextHits.Add(1)
				_, _ = io.WriteString(w, "next")
			}))
			t.Cleanup(next.Close)

			var (
				mu      sync.Mutex
				headers http.Header
				body    string
			)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				headers = r.Header.Clone()
				body = string(raw)
				mu.Unlock()
				w.Header().Set("Location", next.URL+"/next")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "moved")
			}))
			t.Cleanup(origin.Close)

			requestHeader := http.Header{
				"Authorization":          {"Bearer secret-token"},
				"X-GitHub-Api-Version":   {"2022-11-28"},
				"Content-Type":           {"application/json"},
				"X-Redirect-Test-Header": {"kept"},
			}
			observed := 0
			result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
				method: http.MethodPost,
				url:    redirectTestURL(t, origin.URL+"/start"),
				header: requestHeader,
				body:   []byte("payload"),
			}, RedirectNone, redirectOptions{
				onRedirect: func(int, http.Header) error {
					observed++
					return nil
				},
			})
			if err != nil {
				t.Fatalf("followRedirects() error = %v, want nil", err)
			}
			if result.redirects != 0 {
				t.Fatalf("redirects = %d, want 0", result.redirects)
			}
			if result.response.StatusCode != status {
				t.Fatalf("status = %d, want %d", result.response.StatusCode, status)
			}
			if got := result.response.Header.Get("Location"); got != next.URL+"/next" {
				t.Fatalf("Location = %q, want original target", got)
			}
			if got := redirectTestReadBody(t, result.response); got != "moved" {
				t.Fatalf("body = %q, want moved", got)
			}
			if nextHits.Load() != 0 {
				t.Fatalf("next server hits = %d, want 0", nextHits.Load())
			}
			if observed != 0 {
				t.Fatalf("onRedirect calls = %d, want 0", observed)
			}
			mu.Lock()
			gotHeaders := headers.Clone()
			gotBody := body
			mu.Unlock()
			if gotHeaders.Get("Authorization") != "Bearer secret-token" {
				t.Fatalf("Authorization = %q, want bearer token", gotHeaders.Get("Authorization"))
			}
			if gotBody != "payload" {
				t.Fatalf("request body = %q, want payload", gotBody)
			}
		})
	}
}

// TestRedirectSameOriginFollows checks same-origin 301, 302, 307 and 308 redirects preserve method and headers.
func TestRedirectSameOriginFollows(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			var (
				mu    sync.Mutex
				paths []string
				hdrs  []http.Header
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				hdrs = append(hdrs, r.Header.Clone())
				mu.Unlock()
				switch r.URL.Path {
				case "/start":
					w.Header().Set("Location", "/final")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "moved")
				case "/final":
					_, _ = io.WriteString(w, "final")
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			requestHeader := http.Header{
				"Authorization":          {"Bearer secret-token"},
				"X-GitHub-Api-Version":   {"2022-11-28"},
				"Accept":                 {"application/vnd.github+json"},
				"User-Agent":             {"devflow"},
				"X-Redirect-Test-Header": {"kept"},
			}
			var observed []int
			result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
				method: http.MethodGet,
				url:    redirectTestURL(t, srv.URL+"/start"),
				header: requestHeader,
			}, RedirectSameOrigin, redirectOptions{
				onRedirect: func(status int, _ http.Header) error {
					observed = append(observed, status)
					return nil
				},
			})
			if err != nil {
				t.Fatalf("followRedirects() error = %v, want nil", err)
			}
			if result.redirects != 1 {
				t.Fatalf("redirects = %d, want 1", result.redirects)
			}
			if result.response.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", result.response.StatusCode)
			}
			if got := result.url.String(); got != srv.URL+"/final" {
				t.Fatalf("final URL = %q, want %q", got, srv.URL+"/final")
			}
			if got := redirectTestReadBody(t, result.response); got != "final" {
				t.Fatalf("body = %q, want final", got)
			}
			if len(observed) != 1 || observed[0] != status {
				t.Fatalf("observed statuses = %v, want [%d]", observed, status)
			}
			mu.Lock()
			gotPaths := append([]string(nil), paths...)
			gotHeaders := append([]http.Header(nil), hdrs...)
			mu.Unlock()
			if len(gotPaths) != 2 || gotPaths[0] != "/start" || gotPaths[1] != "/final" {
				t.Fatalf("paths = %v, want [/start /final]", gotPaths)
			}
			for i, h := range gotHeaders {
				if h.Get("Authorization") != "Bearer secret-token" || h.Get("X-GitHub-Api-Version") != "2022-11-28" ||
					h.Get("Accept") != "application/vnd.github+json" || h.Get("User-Agent") != "devflow" ||
					h.Get("X-Redirect-Test-Header") != "kept" {
					t.Errorf("hop %d headers = %v, want preserved request headers", i, h)
				}
			}
		})
	}

	t.Run("303 is returned as final", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusSeeOther)
			_, _ = io.WriteString(w, "see other")
		}))
		t.Cleanup(srv.Close)

		result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != 0 || result.response.StatusCode != http.StatusSeeOther {
			t.Fatalf("result = status %d redirects %d, want 303 and 0 redirects", result.response.StatusCode, result.redirects)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
		if got := redirectTestReadBody(t, result.response); got != "see other" {
			t.Fatalf("body = %q, want see other", got)
		}
	})
}

// TestRedirectSameOriginRejectsCrossOrigin checks cross-origin redirects fail without contacting the target.
func TestRedirectSameOriginRejectsCrossOrigin(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				_, _ = io.WriteString(w, "target")
			}))
			t.Cleanup(target.Close)
			targetURL := redirectTestURL(t, target.URL)
			targetURL.Host = "localhost:" + targetURL.Port()
			if targetURL.Port() == "" {
				targetURL.Host = "localhost"
			}

			var originHits atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				w.Header().Set("Location", targetURL.String()+"/moved")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "redirect")
			}))
			t.Cleanup(origin.Close)

			var observed []int
			requestHeader := http.Header{"Authorization": {"Bearer secret-token"}}
			result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
				method: http.MethodGet,
				url:    redirectTestURL(t, origin.URL+"/start"),
				header: requestHeader,
			}, RedirectSameOrigin, redirectOptions{
				token: "secret-token",
				onRedirect: func(status int, _ http.Header) error {
					observed = append(observed, status)
					return nil
				},
			})
			if result != nil {
				t.Fatalf("result = %+v, want nil", result)
			}
			if err == nil {
				t.Fatal("followRedirects() error = nil, want cross-origin error")
			}
			kind, ok := KindOf(err)
			if !ok || kind != GitHub {
				t.Fatalf("error = %v, want GitHub kind", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %T, want *Error", err)
			}
			if apiErr.Status != status {
				t.Fatalf("status = %d, want %d", apiErr.Status, status)
			}
			for _, want := range []string{"/start", fmt.Sprintf("HTTP %d", status), "redirected to another host", "localhost", "not following"} {
				if !strings.Contains(apiErr.Message, want) {
					t.Errorf("message %q does not contain %q", apiErr.Message, want)
				}
			}
			if strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("error %q leaked token", err)
			}
			if originHits.Load() != 1 {
				t.Fatalf("origin hits = %d, want 1", originHits.Load())
			}
			if targetHits.Load() != 0 {
				t.Fatalf("target hits = %d, want 0", targetHits.Load())
			}
			if len(observed) != 1 || observed[0] != status {
				t.Fatalf("observed statuses = %v, want [%d]", observed, status)
			}
			if requestHeader.Get("Authorization") != "Bearer secret-token" {
				t.Fatal("request headers were mutated")
			}
		})
	}
}

// TestRedirectLocationParsing checks Location trimming, resolution, validation and fragment clearing.
func TestRedirectLocationParsing(t *testing.T) {
	current := redirectTestURL(t, "https://api.github.com/repos/owner/repo")
	cases := []struct {
		name     string
		location string
		want     string
		wantErr  string
	}{
		{name: "absolute path", location: "/next", want: "https://api.github.com/next"},
		{name: "trimmed", location: "  /next  ", want: "https://api.github.com/next"},
		{name: "relative", location: "next", want: "https://api.github.com/repos/owner/next"},
		{name: "relative with query and fragment", location: "next?page=2#frag", want: "https://api.github.com/repos/owner/next?page=2"},
		{name: "query only", location: "?page=2#frag", want: "https://api.github.com/repos/owner/repo?page=2"},
		{name: "fragment only", location: "#frag", want: "https://api.github.com/repos/owner/repo"},
		{name: "absolute", location: "https://example.com/a?b=1#frag", want: "https://example.com/a?b=1"},
		{name: "protocol relative", location: "//other.example/x", want: "https://other.example/x"},
		{name: "ipv6", location: "http://[::1]:8080/x#frag", want: "http://[::1]:8080/x"},
		{name: "missing", location: "", wantErr: "missing Location"},
		{name: "blank", location: "   ", wantErr: "missing Location"},
		{name: "bad syntax", location: "://bad", wantErr: "redirect URL is invalid"},
		{name: "bad ipv6", location: "http://[::1", wantErr: "redirect URL is invalid"},
		{name: "missing host", location: "http:///path", wantErr: "redirect URL is invalid"},
		{name: "userinfo", location: "http://user:pass@example.com/x", wantErr: "cannot contain user information"},
		{name: "username only", location: "https://user@example.com/x", wantErr: "cannot contain user information"},
		{name: "ftp", location: "ftp://example.com/x", wantErr: "must use http or https"},
		{name: "javascript", location: "javascript:alert(1)", wantErr: "must use http or https"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next, err := redirectTarget(current, tc.location)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("redirectTarget(%q) error = nil, want %q", tc.location, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				if strings.Contains(err.Error(), "user:pass") {
					t.Fatalf("error %q leaked userinfo", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("redirectTarget(%q) error = %v, want nil", tc.location, err)
			}
			if got := next.String(); got != tc.want {
				t.Fatalf("redirectTarget(%q) = %q, want %q", tc.location, got, tc.want)
			}
			if next.Fragment != "" || next.RawFragment != "" {
				t.Fatalf("fragment = %q/%q, want cleared", next.Fragment, next.RawFragment)
			}
		})
	}
	if got := current.String(); got != "https://api.github.com/repos/owner/repo" {
		t.Fatalf("current URL was mutated to %q", got)
	}
}

// TestRedirectLocationErrorsInLoop checks invalid Location responses fail and are closed in the redirect loop.
func TestRedirectLocationErrorsInLoop(t *testing.T) {
	cases := []struct {
		name     string
		location string
		set      bool
		want     string
	}{
		{name: "missing", set: false, want: "missing Location"},
		{name: "userinfo", location: "http://user:pass@example.com/next", set: true, want: "cannot contain user information"},
		{name: "non-http", location: "ftp://example.com/next", set: true, want: "must use http or https"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if tc.set {
					w.Header().Set("Location", tc.location)
				}
				w.WriteHeader(http.StatusFound)
				_, _ = io.WriteString(w, "moved")
			}))
			t.Cleanup(srv.Close)

			observed := 0
			_, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
				method: http.MethodGet,
				url:    redirectTestURL(t, srv.URL+"/start"),
			}, RedirectSameOrigin, redirectOptions{
				onRedirect: func(int, http.Header) error {
					observed++
					return nil
				},
			})
			if err == nil {
				t.Fatal("followRedirects() error = nil, want error")
			}
			kind, ok := KindOf(err)
			if !ok || kind != GitHub {
				t.Fatalf("error = %v, want GitHub kind", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %T, want *Error", err)
			}
			if apiErr.Status != http.StatusFound {
				t.Fatalf("status = %d, want 302", apiErr.Status)
			}
			for _, want := range []string{"/start", "HTTP 302", tc.want} {
				if !strings.Contains(apiErr.Message, want) {
					t.Errorf("message %q does not contain %q", apiErr.Message, want)
				}
			}
			if strings.Contains(err.Error(), "user:pass") {
				t.Fatalf("error %q leaked userinfo", err)
			}
			if hits.Load() != 1 {
				t.Fatalf("hits = %d, want 1", hits.Load())
			}
			if observed != 1 {
				t.Fatalf("onRedirect calls = %d, want 1", observed)
			}
		})
	}

	t.Run("malformed Location still observes headers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "://bad")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4321")
			w.WriteHeader(http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		var observedStatus int
		var observedHeader http.Header
		_, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/start"),
		}, RedirectSameOrigin, redirectOptions{
			onRedirect: func(status int, header http.Header) error {
				observedStatus = status
				observedHeader = header.Clone()
				return nil
			},
		})
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("error = %v, want GitHub *Error with status 302", err)
		}
		if !strings.Contains(apiErr.Message, "redirect URL is invalid") {
			t.Errorf("message = %q, want redirect URL is invalid", apiErr.Message)
		}
		if observedStatus != http.StatusFound {
			t.Fatalf("observed status = %d, want 302", observedStatus)
		}
		if got := observedHeader.Get("X-RateLimit-Remaining"); got != "4321" {
			t.Fatalf("observed X-RateLimit-Remaining = %q, want 4321", got)
		}
	})

	t.Run("fragment is not sent", func(t *testing.T) {
		var mu sync.Mutex
		var requestURI string
		var fragment string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				w.Header().Set("Location", "/final#section")
				w.WriteHeader(http.StatusFound)
				return
			}
			mu.Lock()
			requestURI = r.RequestURI
			fragment = r.URL.Fragment
			mu.Unlock()
			_, _ = io.WriteString(w, "final")
		}))
		t.Cleanup(srv.Close)

		result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.url.Fragment != "" {
			t.Fatalf("final URL fragment = %q, want empty", result.url.Fragment)
		}
		mu.Lock()
		gotURI, gotFragment := requestURI, fragment
		mu.Unlock()
		if gotURI != "/final" || gotFragment != "" {
			t.Fatalf("request URI/fragment = %q/%q, want /final and empty", gotURI, gotFragment)
		}
		_ = redirectTestReadBody(t, result.response)
	})
}

// TestRedirectSameOriginComparison checks origin equality uses scheme, hostname and effective port.
func TestRedirectSameOriginComparison(t *testing.T) {
	cases := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{name: "default http port", a: "http://example.com/a", b: "http://example.com:80/b", want: true},
		{name: "default https port", a: "https://example.com/a", b: "https://example.com:443/b", want: true},
		{name: "scheme differs", a: "http://example.com/a", b: "https://example.com/a", want: false},
		{name: "port differs", a: "https://example.com:8443/a", b: "https://example.com/b", want: false},
		{name: "host case", a: "https://API.Example.COM/a", b: "https://api.example.com/b", want: true},
		{name: "loopback ipv4", a: "http://127.0.0.1:8080/a", b: "http://127.0.0.1:8080/b", want: true},
		{name: "loopback host differs", a: "http://127.0.0.1:8080/a", b: "http://localhost:8080/b", want: false},
		{name: "ipv6", a: "http://[::1]:8080/a", b: "http://[::1]:8080/b", want: true},
		{name: "ipv6 default port", a: "http://[::1]/a", b: "http://[::1]:80/b", want: true},
		{name: "ipv6 loopback host differs", a: "http://[::1]:8080/a", b: "http://127.0.0.1:8080/b", want: false},
		{name: "unsupported scheme", a: "ftp://example.com/a", b: "ftp://example.com/b", want: false},
		{name: "nil", a: "", b: "https://example.com/b", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var a, b *url.URL
			if tc.a != "" {
				a = redirectTestURL(t, tc.a)
			}
			b = redirectTestURL(t, tc.b)
			if got := sameOrigin(a, b); got != tc.want {
				t.Fatalf("sameOrigin(%v, %v) = %v, want %v", a, b, got, tc.want)
			}
		})
	}
}

// TestRedirectBaseURLPathPrefix checks relative targets under a BaseURL path prefix stay same-origin.
func TestRedirectBaseURLPathPrefix(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v3/repos/acme/old":
			w.Header().Set("Location", "/api/v3/repositories/77")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/api/v3/repositories/77":
			_, _ = io.WriteString(w, "ok")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	origin := redirectTestURL(t, srv.URL+"/api/v3")
	result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
		method: http.MethodGet,
		url:    redirectTestURL(t, srv.URL+"/api/v3/repos/acme/old"),
	}, RedirectSameOrigin, redirectOptions{origin: origin})
	if err != nil {
		t.Fatalf("followRedirects() error = %v, want nil", err)
	}
	if result.redirects != 1 {
		t.Fatalf("redirects = %d, want 1", result.redirects)
	}
	if got := redirectTestReadBody(t, result.response); got != "ok" {
		t.Fatalf("body = %q, want ok", got)
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[0] != "/api/v3/repos/acme/old" || gotPaths[1] != "/api/v3/repositories/77" {
		t.Fatalf("paths = %v, want prefixed old and new paths", gotPaths)
	}
}

// TestRedirectMaxHops checks redirects stop after ten hops and succeed at exactly ten.
func TestRedirectMaxHops(t *testing.T) {
	t.Run("stops after ten redirects", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "/loop")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "loop")
		}))
		t.Cleanup(srv.Close)

		observed := 0
		_, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/loop"),
		}, RedirectSameOrigin, redirectOptions{
			onRedirect: func(int, http.Header) error {
				observed++
				return nil
			},
		})
		if err == nil {
			t.Fatal("followRedirects() error = nil, want redirect limit error")
		}
		kind, ok := KindOf(err)
		if !ok || kind != GitHub {
			t.Fatalf("error = %v, want GitHub kind", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("error = %T, want *Error", err)
		}
		if apiErr.Status != http.StatusFound {
			t.Fatalf("status = %d, want 302", apiErr.Status)
		}
		for _, want := range []string{"/loop", "HTTP 302", "exceeded 10 redirects"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
		if hits.Load() != 11 {
			t.Fatalf("hits = %d, want 11", hits.Load())
		}
		if observed != 11 {
			t.Fatalf("onRedirect calls = %d, want 11", observed)
		}
	})

	t.Run("allows ten redirects", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var index int
			_, _ = fmt.Sscanf(r.URL.Path, "/hop/%d", &index)
			if index < MaxRedirects {
				w.Header().Set("Location", fmt.Sprintf("/hop/%d", index+1))
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, "done")
		}))
		t.Cleanup(srv.Close)

		result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/hop/0"),
		}, RedirectSameOrigin, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != MaxRedirects {
			t.Fatalf("redirects = %d, want %d", result.redirects, MaxRedirects)
		}
		if got := redirectTestReadBody(t, result.response); got != "done" {
			t.Fatalf("body = %q, want done", got)
		}
		if hits.Load() != MaxRedirects+1 {
			t.Fatalf("hits = %d, want %d", hits.Load(), MaxRedirects+1)
		}
	})

	t.Run("cross-origin policy also stops after ten redirects", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "/loop")
			w.WriteHeader(http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		_, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/loop"),
		}, RedirectCrossOriginStripAuth, redirectOptions{})
		if err == nil {
			t.Fatal("followRedirects() error = nil, want redirect limit error")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || !strings.Contains(apiErr.Message, "exceeded 10 redirects") {
			t.Fatalf("error = %v, want exceeded 10 redirects", err)
		}
		if hits.Load() != 11 {
			t.Fatalf("hits = %d, want 11", hits.Load())
		}
	})
}

// TestRedirectCrossOriginStripAuth checks JobLog redirect credentials stay on the origin and stay stripped after leaving it.
func TestRedirectCrossOriginStripAuth(t *testing.T) {
	t.Run("same origin keeps credentials", func(t *testing.T) {
		var (
			mu    sync.Mutex
			hdrs  []http.Header
			paths []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hdrs = append(hdrs, r.Header.Clone())
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			switch r.URL.Path {
			case "/start":
				w.Header().Set("Location", "/final")
				w.WriteHeader(http.StatusFound)
			case "/final":
				_, _ = io.WriteString(w, "ok")
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/start"),
			header: http.Header{
				"Authorization":        {"Bearer secret-token"},
				"X-GitHub-Api-Version": {"2022-11-28"},
				"Accept":               {"application/vnd.github+json"},
				"User-Agent":           {"devflow"},
			},
		}, RedirectCrossOriginStripAuth, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != 1 {
			t.Fatalf("redirects = %d, want 1", result.redirects)
		}
		if got := redirectTestReadBody(t, result.response); got != "ok" {
			t.Fatalf("body = %q, want ok", got)
		}
		mu.Lock()
		gotHeaders := append([]http.Header(nil), hdrs...)
		gotPaths := append([]string(nil), paths...)
		mu.Unlock()
		if len(gotPaths) != 2 || gotPaths[0] != "/start" || gotPaths[1] != "/final" {
			t.Fatalf("paths = %v, want [/start /final]", gotPaths)
		}
		for i, h := range gotHeaders {
			if h.Get("Authorization") != "Bearer secret-token" || h.Get("X-GitHub-Api-Version") != "2022-11-28" {
				t.Errorf("hop %d auth headers = %q/%q, want preserved", i, h.Get("Authorization"), h.Get("X-GitHub-Api-Version"))
			}
		}
	})

	t.Run("cross origin strips credentials and does not restore them", func(t *testing.T) {
		var (
			mu     sync.Mutex
			byPath = map[string]http.Header{}
		)
		capture := func(r *http.Request) {
			mu.Lock()
			byPath[r.URL.Path] = r.Header.Clone()
			mu.Unlock()
		}
		var originURL atomic.Value
		var secondHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secondHits.Add(1)
			capture(r)
			if r.URL.Path == "/mid" {
				w.Header().Set("Location", originURL.Load().(string)+"/final")
				w.WriteHeader(http.StatusFound)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(target.Close)

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			capture(r)
			switch r.URL.Path {
			case "/start":
				w.Header().Set("Location", target.URL+"/mid")
				w.WriteHeader(http.StatusFound)
			case "/final":
				_, _ = io.WriteString(w, "done")
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(origin.Close)
		originURL.Store(origin.URL)

		requestHeader := http.Header{
			"Authorization":        {"Bearer secret-token"},
			"X-GitHub-Api-Version": {"2022-11-28"},
			"Accept":               {"application/vnd.github+json"},
			"User-Agent":           {"devflow"},
			"X-Redirect-Test":      {"kept"},
		}
		result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, origin.URL+"/start"),
			header: requestHeader,
		}, RedirectCrossOriginStripAuth, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != 2 {
			t.Fatalf("redirects = %d, want 2", result.redirects)
		}
		if got := redirectTestReadBody(t, result.response); got != "done" {
			t.Fatalf("body = %q, want done", got)
		}
		if secondHits.Load() != 1 {
			t.Fatalf("target hits = %d, want 1", secondHits.Load())
		}
		mu.Lock()
		startHeaders := byPath["/start"].Clone()
		midHeaders := byPath["/mid"].Clone()
		finalHeaders := byPath["/final"].Clone()
		mu.Unlock()
		if startHeaders.Get("Authorization") != "Bearer secret-token" ||
			startHeaders.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Fatalf("initial auth headers = %q/%q, want preserved", startHeaders.Get("Authorization"), startHeaders.Get("X-GitHub-Api-Version"))
		}
		for name, h := range map[string]http.Header{"/mid": midHeaders, "/final": finalHeaders} {
			if h.Get("Authorization") != "" {
				t.Errorf("%s Authorization = %q, want empty", name, h.Get("Authorization"))
			}
			if h.Get("X-GitHub-Api-Version") != "" {
				t.Errorf("%s X-GitHub-Api-Version = %q, want empty", name, h.Get("X-GitHub-Api-Version"))
			}
			if h.Get("Accept") != "application/vnd.github+json" || h.Get("User-Agent") != "devflow" || h.Get("X-Redirect-Test") != "kept" {
				t.Errorf("%s fixed headers = %v, want Accept, User-Agent and custom header", name, h)
			}
		}
		if requestHeader.Get("Authorization") != "Bearer secret-token" {
			t.Fatal("caller headers were mutated")
		}
	})

	t.Run("only 302 is followed", func(t *testing.T) {
		for _, status := range []int{
			http.StatusMovedPermanently,
			http.StatusSeeOther,
			http.StatusTemporaryRedirect,
			http.StatusPermanentRedirect,
		} {
			t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.Header().Set("Location", "/next")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "moved")
				}))
				t.Cleanup(srv.Close)

				result, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
					method: http.MethodGet,
					url:    redirectTestURL(t, srv.URL+"/start"),
				}, RedirectCrossOriginStripAuth, redirectOptions{})
				if err != nil {
					t.Fatalf("followRedirects() error = %v, want nil", err)
				}
				if result.redirects != 0 || result.response.StatusCode != status {
					t.Fatalf("result = status %d redirects %d, want %d and 0", result.response.StatusCode, result.redirects, status)
				}
				if hits.Load() != 1 {
					t.Fatalf("hits = %d, want 1", hits.Load())
				}
				if got := redirectTestReadBody(t, result.response); got != "moved" {
					t.Fatalf("body = %q, want moved", got)
				}
			})
		}
	})

	t.Run("invalid location errors", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			location string
			set      bool
			want     string
		}{
			{name: "missing", set: false, want: "missing Location"},
			{name: "invalid", location: "http:///missing-host", set: true, want: "redirect URL is invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if tc.set {
						w.Header().Set("Location", tc.location)
					}
					w.WriteHeader(http.StatusFound)
				}))
				t.Cleanup(srv.Close)

				_, err := followRedirects(context.Background(), &http.Client{}, redirectRequest{
					method: http.MethodGet,
					url:    redirectTestURL(t, srv.URL+"/start"),
				}, RedirectCrossOriginStripAuth, redirectOptions{})
				if err == nil {
					t.Fatal("followRedirects() error = nil, want error")
				}
				var apiErr *Error
				if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound || !strings.Contains(apiErr.Message, tc.want) {
					t.Fatalf("error = %v, want status 302 and %q", err, tc.want)
				}
			})
		}
	})
}

// TestRedirectBodyHandling checks redirect bodies are bounded and closed while the final body stays open.
func TestRedirectBodyHandling(t *testing.T) {
	t.Run("closes redirect body and leaves final body open", func(t *testing.T) {
		redirectBody := &redirectTestBody{data: []byte("moved")}
		finalBody := &redirectTestBody{data: []byte("final")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			if call == 0 {
				return redirectTestResponse(req, http.StatusFound, "/final", redirectBody), nil
			}
			return redirectTestResponse(req, http.StatusOK, "", finalBody), nil
		}}
		result, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if !redirectBody.closed {
			t.Fatal("redirect body was not closed")
		}
		if redirectBody.reads != len("moved") {
			t.Fatalf("redirect body reads = %d, want %d", redirectBody.reads, len("moved"))
		}
		if finalBody.closed {
			t.Fatal("final body was closed before caller read it")
		}
		if result.response.Body != finalBody {
			t.Fatal("result body is not the final response body")
		}
		body, readErr := io.ReadAll(result.response.Body)
		if readErr != nil {
			t.Fatalf("read final body error = %v", readErr)
		}
		if string(body) != "final" {
			t.Fatalf("final body = %q, want final", body)
		}
		if err := result.response.Body.Close(); err != nil {
			t.Fatalf("close final body error = %v", err)
		}
		if !finalBody.closed {
			t.Fatal("final body close did not reach body")
		}
		if transport.calls() != 2 {
			t.Fatalf("transport calls = %d, want 2", transport.calls())
		}
	})
}

// TestRedirectBodyTooLargeAndReadError checks redirect body limits and read failures through the transport.
func TestRedirectBodyTooLargeAndReadError(t *testing.T) {
	t.Run("oversized body", func(t *testing.T) {
		redirectBody := &redirectTestBody{data: bytes.Repeat([]byte("x"), 100)}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			return redirectTestResponse(req, http.StatusFound, "/final", redirectBody), nil
		}}
		_, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/secret-token/start"),
			header: http.Header{"Authorization": {"Bearer secret-token"}},
		}, RedirectSameOrigin, redirectOptions{
			maxBodyBytes: 8,
			token:        "secret-token",
		})
		if err == nil {
			t.Fatal("followRedirects() error = nil, want error")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("error = %T, want *Error", err)
		}
		if apiErr.Kind != GitHub || apiErr.Status != http.StatusFound {
			t.Fatalf("error = kind %q status %d, want GitHub and 302", apiErr.Kind, apiErr.Status)
		}
		for _, want := range []string{"too large", "limit 8 bytes", "[masked]"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("error %q leaked token", err)
		}
		if !redirectBody.closed || redirectBody.reads != 9 {
			t.Fatalf("body closed/reads = %v/%d, want true/9", redirectBody.closed, redirectBody.reads)
		}
		if transport.calls() != 1 {
			t.Fatalf("transport calls = %d, want 1", transport.calls())
		}
	})

	t.Run("body exactly at limit is followed", func(t *testing.T) {
		redirectBody := &redirectTestBody{data: bytes.Repeat([]byte("y"), 8)}
		finalBody := &redirectTestBody{data: []byte("final")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			if call == 0 {
				return redirectTestResponse(req, http.StatusFound, "/final", redirectBody), nil
			}
			return redirectTestResponse(req, http.StatusOK, "", finalBody), nil
		}}
		result, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{maxBodyBytes: 8})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != 1 {
			t.Fatalf("redirects = %d, want 1", result.redirects)
		}
		if !redirectBody.closed || redirectBody.reads != 8 {
			t.Fatalf("redirect body closed/reads = %v/%d, want true/8", redirectBody.closed, redirectBody.reads)
		}
		_ = redirectTestReadBody(t, result.response)
	})

	t.Run("body read error", func(t *testing.T) {
		redirectBody := &redirectTestBody{data: []byte("abc"), errAfterData: errors.New("boom")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			return redirectTestResponse(req, http.StatusFound, "/final", redirectBody), nil
		}}
		_, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if err == nil {
			t.Fatal("followRedirects() error = nil, want error")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || !strings.Contains(apiErr.Message, "boom") {
			t.Fatalf("error = %v, want body read failure", err)
		}
		if !redirectBody.closed {
			t.Fatal("body with read error was not closed")
		}
	})

	t.Run("cross-origin rejection closes redirect body", func(t *testing.T) {
		redirectBody := &redirectTestBody{data: []byte("moved")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			return redirectTestResponse(req, http.StatusFound, "https://other.example/next", redirectBody), nil
		}}
		_, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if err == nil {
			t.Fatal("followRedirects() error = nil, want cross-origin error")
		}
		if !redirectBody.closed || redirectBody.reads != len("moved") {
			t.Fatalf("body closed/reads = %v/%d, want true/%d", redirectBody.closed, redirectBody.reads, len("moved"))
		}
	})
}

// TestRedirectContextAndObservation checks cancellation, deadlines, and observation callbacks across hops.
func TestRedirectContextAndObservation(t *testing.T) {
	t.Run("pre-canceled context sends no request", func(t *testing.T) {
		transport := &redirectTestTransport{respond: func(int, *http.Request) (*http.Response, error) {
			t.Fatal("unexpected request on canceled context")
			return nil, nil
		}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := followRedirects(ctx, &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if transport.calls() != 0 {
			t.Fatalf("transport calls = %d, want 0", transport.calls())
		}
	})

	t.Run("cancellation between hops stops before next request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		body := &redirectTestBody{data: []byte("moved")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			if call > 0 {
				t.Fatalf("unexpected transport call %d", call)
			}
			cancel()
			return redirectTestResponse(req, http.StatusFound, "/next", body), nil
		}}
		_, err := followRedirects(ctx, &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if transport.calls() != 1 {
			t.Fatalf("transport calls = %d, want 1", transport.calls())
		}
		if !body.closed {
			t.Fatal("redirect body was not closed")
		}
	})

	t.Run("deadline applies across redirects", func(t *testing.T) {
		var startHits, slowHits atomic.Int32
		slowEntered := make(chan struct{})
		var slowOnce sync.Once
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				startHits.Add(1)
				w.Header().Set("Location", "/slow")
				w.WriteHeader(http.StatusFound)
				return
			}
			slowHits.Add(1)
			slowOnce.Do(func() { close(slowEntered) })
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })

		ctx := newRedirectDeadlineContext()
		errCh := make(chan error, 1)
		go func() {
			_, err := followRedirects(ctx, &http.Client{}, redirectRequest{
				method: http.MethodGet,
				url:    redirectTestURL(t, srv.URL+"/start"),
			}, RedirectSameOrigin, redirectOptions{})
			errCh <- err
		}()
		select {
		case <-slowEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("redirect target was not reached")
		}
		ctx.expire()
		select {
		case err := <-errCh:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want context.DeadlineExceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("followRedirects did not return after deadline")
		}
		if startHits.Load() != 1 {
			t.Fatalf("start hits = %d, want 1", startHits.Load())
		}
		if slowHits.Load() != 1 {
			t.Fatalf("slow hits = %d, want 1", slowHits.Load())
		}
	})

	t.Run("observation error stops chain", func(t *testing.T) {
		stop := errors.New("quota exhausted")
		body := &redirectTestBody{data: []byte("moved")}
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			if call > 0 {
				t.Fatalf("unexpected transport call %d", call)
			}
			return redirectTestResponse(req, http.StatusFound, "/next", body), nil
		}}
		var observed []int
		_, err := followRedirects(context.Background(), &http.Client{Transport: transport}, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, "http://api.github.com/start"),
		}, RedirectSameOrigin, redirectOptions{
			onRedirect: func(status int, _ http.Header) error {
				observed = append(observed, status)
				return stop
			},
		})
		if !errors.Is(err, stop) {
			t.Fatalf("error = %v, want observation error", err)
		}
		if len(observed) != 1 || observed[0] != http.StatusFound {
			t.Fatalf("observed = %v, want [302]", observed)
		}
		if transport.calls() != 1 {
			t.Fatalf("transport calls = %d, want 1", transport.calls())
		}
		if !body.closed {
			t.Fatal("redirect body was not closed")
		}
	})
}

// TestRedirectClientIsolation checks default clients disable automatic redirects and injected clients stay unchanged.
func TestRedirectClientIsolation(t *testing.T) {
	t.Run("default client disables automatic redirects", func(t *testing.T) {
		f, err := New(Config{Owner: "owner", Repo: "repo", Token: "tok"})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		fac := f.(*factory)
		if fac.httpClient == nil || fac.httpClient.CheckRedirect == nil {
			t.Fatal("default HTTPClient CheckRedirect = nil, want ErrUseLastResponse")
		}
		if err := fac.httpClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("default HTTPClient CheckRedirect = %v, want ErrUseLastResponse", err)
		}
		if fac.noRedirectClient == nil || fac.noRedirectClient == fac.httpClient {
			t.Fatal("noRedirectClient is not a separate copy")
		}
		if fac.noRedirectClient.Transport != fac.httpClient.Transport {
			t.Fatal("noRedirectClient does not share the default transport")
		}
		if err := fac.noRedirectClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("noRedirectClient CheckRedirect = %v, want ErrUseLastResponse", err)
		}
	})

	t.Run("injected client and transport stay unchanged", func(t *testing.T) {
		transport := &http.Transport{MaxIdleConns: 3, MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 11 * time.Second}
		redirect := func(*http.Request, []*http.Request) error { return nil }
		client := &http.Client{Transport: transport, Timeout: 7 * time.Second, CheckRedirect: redirect}
		f, err := New(Config{
			Owner:      "owner",
			Repo:       "repo",
			Token:      "tok",
			HTTPClient: client,
		})
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		fac := f.(*factory)
		if fac.httpClient != client {
			t.Fatal("factory did not keep the injected HTTPClient")
		}
		if fac.noRedirectClient == client || fac.noRedirectClient.Transport != transport {
			t.Fatal("noRedirectClient is not a distinct copy sharing the injected transport")
		}
		if checkErr := fac.noRedirectClient.CheckRedirect(nil, nil); !errors.Is(checkErr, http.ErrUseLastResponse) {
			t.Fatalf("noRedirectClient CheckRedirect = %v, want ErrUseLastResponse", checkErr)
		}

		var pathsMu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pathsMu.Lock()
			paths = append(paths, r.URL.Path)
			pathsMu.Unlock()
			if r.URL.Path == "/start" {
				w.Header().Set("Location", "/final")
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, "ok")
		}))
		t.Cleanup(srv.Close)

		observed := 0
		result, err := followRedirects(context.Background(), client, redirectRequest{
			method: http.MethodGet,
			url:    redirectTestURL(t, srv.URL+"/start"),
		}, RedirectSameOrigin, redirectOptions{
			onRedirect: func(int, http.Header) error {
				observed++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("followRedirects() error = %v, want nil", err)
		}
		if result.redirects != 1 || observed != 1 {
			t.Fatalf("redirects/observed = %d/%d, want 1/1", result.redirects, observed)
		}
		if got := redirectTestReadBody(t, result.response); got != "ok" {
			t.Fatalf("body = %q, want ok", got)
		}
		pathsMu.Lock()
		gotPaths := append([]string(nil), paths...)
		pathsMu.Unlock()
		if len(gotPaths) != 2 || gotPaths[0] != "/start" || gotPaths[1] != "/final" {
			t.Fatalf("paths = %v, want [/start /final]", gotPaths)
		}
		if client.Transport != transport {
			t.Fatal("injected client Transport changed")
		}
		if client.Timeout != 7*time.Second {
			t.Fatalf("injected client Timeout = %v, want 7s", client.Timeout)
		}
		if client.CheckRedirect == nil || client.CheckRedirect(nil, nil) != nil {
			t.Fatal("injected client CheckRedirect changed")
		}
		if transport.MaxIdleConns != 3 || transport.MaxIdleConnsPerHost != 2 || transport.ResponseHeaderTimeout != 11*time.Second {
			t.Fatalf("injected transport was modified: %+v", transport)
		}
		if clientWithoutRedirects(nil) != nil {
			t.Fatal("clientWithoutRedirects(nil) != nil")
		}
	})
}

type redirectTestTransport struct {
	mu      sync.Mutex
	callsN  int
	respond func(call int, req *http.Request) (*http.Response, error)
}

func (t *redirectTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	call := t.callsN
	t.callsN++
	t.mu.Unlock()
	return t.respond(call, req)
}

func (t *redirectTestTransport) calls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.callsN
}

func redirectTestResponse(req *http.Request, status int, location string, body io.ReadCloser) *http.Response {
	header := make(http.Header)
	if location != "" {
		header.Set("Location", location)
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Header:        header,
		Body:          body,
		ContentLength: -1,
		Request:       req,
	}
}

type redirectTestBody struct {
	data         []byte
	errAfterData error
	reads        int
	closed       bool
}

func (b *redirectTestBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		if b.errAfterData != nil {
			err := b.errAfterData
			b.errAfterData = nil
			return 0, err
		}
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	b.reads += n
	return n, nil
}

func (b *redirectTestBody) Close() error {
	b.closed = true
	return nil
}

// redirectDeadlineContext is a context whose deadline is triggered explicitly,
// keeping redirect deadline tests independent of wall-clock scheduling.
type redirectDeadlineContext struct {
	mu   sync.Mutex
	done chan struct{}
	err  error
}

func newRedirectDeadlineContext() *redirectDeadlineContext {
	return &redirectDeadlineContext{done: make(chan struct{})}
}

func (c *redirectDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *redirectDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *redirectDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *redirectDeadlineContext) Value(any) any { return nil }

func (c *redirectDeadlineContext) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = context.DeadlineExceeded
		close(c.done)
	}
}

func redirectTestURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q) error = %v", raw, err)
	}
	return parsed
}

func redirectTestReadBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	if resp == nil || resp.Body == nil {
		t.Fatal("response body = nil")
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body error = %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close response body error = %v", err)
	}
	return string(body)
}
