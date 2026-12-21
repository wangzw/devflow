package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestReadRedirectSameOriginFollows checks ordinary reads follow same-origin 301, 302, 307 and 308 redirects as GET with credentials intact.
func TestReadRedirectSameOriginFollows(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			var (
				mu   sync.Mutex
				seen []pipeTestSeen
			)
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				captured := pipeTestCapture(r)
				mu.Lock()
				seen = append(seen, captured)
				mu.Unlock()
				switch r.URL.Path {
				case "/start":
					w.Header().Set("Location", "/final?page=2#section")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "moved")
				case "/final":
					pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
				default:
					http.NotFound(w, r)
				}
			}, nil)
			var out map[string]bool
			if err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out); err != nil {
				t.Fatalf("getJSON() error = %v, want nil", err)
			}
			if !out["ok"] {
				t.Fatalf("decoded = %v, want ok", out)
			}
			mu.Lock()
			got := append([]pipeTestSeen(nil), seen...)
			mu.Unlock()
			if len(got) != 2 {
				t.Fatalf("requests = %d, want 2", len(got))
			}
			if got[0].method != http.MethodGet || got[0].path != "/start" {
				t.Fatalf("first request = %s %s, want GET /start", got[0].method, got[0].path)
			}
			if got[1].method != http.MethodGet || got[1].path != "/final" || got[1].query != "page=2" {
				t.Fatalf("second request = %s %s?%s, want GET /final?page=2", got[1].method, got[1].path, got[1].query)
			}
			for i, req := range got {
				if req.header.Get("Authorization") != "Bearer secret-token" {
					t.Errorf("request %d Authorization = %q, want bearer token", i, req.header.Get("Authorization"))
				}
				if req.header.Get("X-GitHub-Api-Version") != "2022-11-28" {
					t.Errorf("request %d X-GitHub-Api-Version = %q, want 2022-11-28", i, req.header.Get("X-GitHub-Api-Version"))
				}
				if req.header.Get("Accept") != "application/vnd.github+json" || req.header.Get("User-Agent") != "devflow" {
					t.Errorf("request %d fixed headers = %v", i, req.header)
				}
			}
		})
	}

	t.Run("relative location resolves and strips fragment", func(t *testing.T) {
		var (
			mu   sync.Mutex
			seen []pipeTestSeen
		)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			captured := pipeTestCapture(r)
			mu.Lock()
			seen = append(seen, captured)
			mu.Unlock()
			switch r.URL.Path {
			case "/repos/owner/old":
				w.Header().Set("Location", "new?page=2#section")
				w.WriteHeader(http.StatusMovedPermanently)
			case "/repos/owner/new":
				pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
			default:
				http.NotFound(w, r)
			}
		}, nil)
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/repos/owner/old", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		mu.Lock()
		got := append([]pipeTestSeen(nil), seen...)
		mu.Unlock()
		if len(got) != 2 || got[1].path != "/repos/owner/new" || got[1].query != "page=2" {
			t.Fatalf("requests = %+v, want relative target /repos/owner/new?page=2", got)
		}
	})
}

// TestReadRedirectCrossOriginRejected checks ordinary reads reject cross-origin redirects without contacting the target.
func TestReadRedirectCrossOriginRejected(t *testing.T) {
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
				pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
			}))
			t.Cleanup(target.Close)

			var originHits atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				w.Header().Set("Location", target.URL+"/moved")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "redirect")
			}, nil)
			var out map[string]any
			err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
			if err == nil {
				t.Fatal("getJSON() error = nil, want cross-origin rejection")
			}
			if kind, ok := KindOf(err); !ok || kind != GitHub {
				t.Fatalf("error = %v, want GitHub kind", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error %T does not contain *Error", err)
			}
			if apiErr.Status != status {
				t.Fatalf("status = %d, want %d", apiErr.Status, status)
			}
			for _, want := range []string{"/start", fmt.Sprintf("HTTP %d", status), "redirected to another host", strings.TrimPrefix(target.URL, "http://"), "not following"} {
				if !strings.Contains(apiErr.Message, want) {
					t.Errorf("message %q does not contain %q", apiErr.Message, want)
				}
			}
			if strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("error %q leaked token", err.Error())
			}
			if originHits.Load() != 1 {
				t.Fatalf("origin hits = %d, want 1", originHits.Load())
			}
			if targetHits.Load() != 0 {
				t.Fatalf("target hits = %d, want 0", targetHits.Load())
			}
		})
	}

	t.Run("injected default client does not follow cross-origin", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}))
		t.Cleanup(target.Close)

		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target.URL+"/moved")
			w.WriteHeader(http.StatusFound)
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{}
		})
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want GitHub kind", err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("target hits = %d, want 0", targetHits.Load())
		}
	})

	t.Run("target host is redacted", func(t *testing.T) {
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://secret-token.invalid/moved")
			w.WriteHeader(http.StatusFound)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
		if err == nil {
			t.Fatal("getJSON() error = nil, want cross-origin rejection")
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("error %q leaked token", err.Error())
		}
		if !strings.Contains(err.Error(), "[masked]") {
			t.Fatalf("error %q does not contain redaction placeholder", err.Error())
		}
	})
}

// TestReadRedirectInvalidLocation checks missing, malformed, userinfo and non-HTTP Locations fail as GitHub errors.
func TestReadRedirectInvalidLocation(t *testing.T) {
	cases := []struct {
		name     string
		location string
		set      bool
		want     string
	}{
		{name: "missing", set: false, want: "missing Location"},
		{name: "malformed", location: "://bad", set: true, want: "redirect URL is invalid"},
		{name: "userinfo", location: "http://user:pass@example.com/next", set: true, want: "cannot contain user information"},
		{name: "non-http", location: "ftp://example.com/next", set: true, want: "must use http or https"},
		{name: "javascript", location: "javascript:alert(1)", set: true, want: "must use http or https"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if tc.set {
					w.Header().Set("Location", tc.location)
				}
				w.WriteHeader(http.StatusFound)
				_, _ = io.WriteString(w, "moved")
			}, nil)
			var out map[string]any
			err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
			if err == nil {
				t.Fatal("getJSON() error = nil, want invalid Location error")
			}
			if kind, ok := KindOf(err); !ok || kind != GitHub {
				t.Fatalf("error = %v, want GitHub kind", err)
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("error %T does not contain *Error", err)
			}
			if apiErr.Status != http.StatusFound {
				t.Fatalf("status = %d (err %v), want 302", apiErr.Status, err)
			}
			for _, want := range []string{"/start", "HTTP 302", tc.want} {
				if !strings.Contains(apiErr.Message, want) {
					t.Errorf("message %q does not contain %q", apiErr.Message, want)
				}
			}
			if strings.Contains(err.Error(), "user:pass") {
				t.Fatalf("error %q leaked userinfo", err.Error())
			}
			if hits.Load() != 1 {
				t.Fatalf("hits = %d, want 1", hits.Load())
			}
		})
	}
}

// TestReadRedirectMaxHops checks ordinary reads stop after ten redirects and succeed at exactly ten.
func TestReadRedirectMaxHops(t *testing.T) {
	t.Run("stops after ten redirects", func(t *testing.T) {
		var hits atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "/loop")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "loop")
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/loop", nil, false, &out)
		if err == nil {
			t.Fatal("getJSON() error = nil, want redirect limit error")
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want GitHub kind", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound {
			t.Fatalf("error = %v, want *Error with status 302", err)
		}
		for _, want := range []string{"/loop", "HTTP 302", "exceeded 10 redirects"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
		if hits.Load() != MaxRedirects+1 {
			t.Fatalf("hits = %d, want %d", hits.Load(), MaxRedirects+1)
		}
	})

	t.Run("allows ten redirects", func(t *testing.T) {
		var hits atomic.Int32
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var index int
			_, _ = fmt.Sscanf(r.URL.Path, "/hop/%d", &index)
			if index < MaxRedirects {
				w.Header().Set("Location", fmt.Sprintf("/hop/%d", index+1))
				w.WriteHeader(http.StatusFound)
				return
			}
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}, nil)
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/hop/0", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		if hits.Load() != MaxRedirects+1 {
			t.Fatalf("hits = %d, want %d", hits.Load(), MaxRedirects+1)
		}
	})
}

type readRedirectStreamBody struct {
	remaining int64
	reads     int64
	closed    bool
}

func (b *readRedirectStreamBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > b.remaining {
		n = b.remaining
	}
	for i := range p[:n] {
		p[i] = 'x'
	}
	b.remaining -= n
	b.reads += n
	return int(n), nil
}

func (b *readRedirectStreamBody) Close() error {
	b.closed = true
	return nil
}

// TestReadRedirectBodyTooLarge checks a redirect body over the 64 MiB limit fails without following the redirect.
func TestReadRedirectBodyTooLarge(t *testing.T) {
	body := &readRedirectStreamBody{remaining: MaxResponseBodyBytes + 1}
	transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
		if call > 0 {
			return nil, fmt.Errorf("unexpected transport call %d", call)
		}
		return redirectTestResponse(req, http.StatusFound, "/final", body), nil
	}}
	h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("unexpected server request")
	}, func(cfg *Config) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	var out map[string]any
	err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
	if err == nil {
		t.Fatal("getJSON() error = nil, want oversized redirect body error")
	}
	if kind, ok := KindOf(err); !ok || kind != GitHub {
		t.Fatalf("error = %v, want GitHub kind", err)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %T does not contain *Error", err)
	}
	if apiErr.Status != http.StatusFound {
		t.Fatalf("status = %d, want 302", apiErr.Status)
	}
	for _, want := range []string{"/start", "too large", fmt.Sprintf("limit %d bytes", MaxResponseBodyBytes)} {
		if !strings.Contains(apiErr.Message, want) {
			t.Errorf("message %q does not contain %q", apiErr.Message, want)
		}
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error %q leaked token", err.Error())
	}
	if !body.closed || body.reads != MaxResponseBodyBytes+1 {
		t.Fatalf("body closed/reads = %v/%d, want true/%d", body.closed, body.reads, MaxResponseBodyBytes+1)
	}
	if transport.calls() != 1 {
		t.Fatalf("transport calls = %d, want 1", transport.calls())
	}
}

// TestReadBoundedResponseBody checks the response body limit helper accepts exactly the limit and rejects one byte more.
func TestReadBoundedResponseBody(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("12345678"))}
	body, err := readBoundedResponseBody(resp, 8, "/body")
	if err != nil || string(body) != "12345678" {
		t.Fatalf("readBoundedResponseBody(8) = (%q, %v), want exact body", body, err)
	}
	resp = &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("123456789"))}
	body, err = readBoundedResponseBody(resp, 8, "/body")
	if responseBodyTooLarge(err) == nil || body != nil {
		t.Fatalf("readBoundedResponseBody(9) = (%q, %v), want too-large error", body, err)
	}
}

// TestReadRedirectObservationAndLimit checks redirect hop quota headers update the gate and an exhausted quota stops the chain.
func TestReadRedirectObservationAndLimit(t *testing.T) {
	t.Run("redirect hop updates gate quota", func(t *testing.T) {
		resetAt := time.Unix(1700003600, 0)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/start":
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "4321")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				w.Header().Set("Location", "/final")
				w.WriteHeader(http.StatusFound)
			case "/final":
				pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
			default:
				http.NotFound(w, r)
			}
		}, nil)
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		h.factory.admission.mu.Lock()
		remaining := h.factory.admission.remaining
		gateReset := h.factory.admission.resetAt
		h.factory.admission.mu.Unlock()
		if remaining != 4321 {
			t.Fatalf("gate remaining = %d, want 4321 from redirect hop", remaining)
		}
		if !gateReset.Equal(resetAt) {
			t.Fatalf("gate resetAt = %v, want %v", gateReset, resetAt)
		}
	})

	t.Run("malformed Location hop observes quota headers", func(t *testing.T) {
		resetAt := time.Unix(1700003600, 0)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.Header().Set("Location", "://bad")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "moved")
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != RateLimited || apiErr.Status != http.StatusFound {
			t.Fatalf("getJSON() error = %v, want rate-limited *Error with status 302", err)
		}
		if !apiErr.ResetAt.Equal(resetAt) || apiErr.RetryAfter != time.Hour {
			t.Fatalf("RetryAfter/ResetAt = %v/%v, want 1h/%v", apiErr.RetryAfter, apiErr.ResetAt, resetAt)
		}
		h.factory.admission.mu.Lock()
		remaining := h.factory.admission.remaining
		h.factory.admission.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("gate remaining = %d, want 0 from malformed Location hop", remaining)
		}
	})

	t.Run("quota exhausted on redirect hop stops chain", func(t *testing.T) {
		var originHits, targetHits atomic.Int32
		resetAt := time.Unix(1700003600, 0)
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/a" {
				originHits.Add(1)
				w.Header().Set("X-RateLimit-Limit", "5000")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				w.Header().Set("Location", "/b")
				w.WriteHeader(http.StatusMovedPermanently)
				return
			}
			targetHits.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}, nil)
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/a", nil, false, &out)
		if err == nil {
			t.Fatal("getJSON() error = nil, want rate limit error")
		}
		if kind, ok := KindOf(err); !ok || kind != RateLimited {
			t.Fatalf("error = %v, want rate-limited", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("error %T does not contain *Error", err)
		}
		if apiErr.Status != http.StatusMovedPermanently {
			t.Fatalf("status = %d, want 301", apiErr.Status)
		}
		if !apiErr.ResetAt.Equal(resetAt) {
			t.Fatalf("ResetAt = %v, want %v", apiErr.ResetAt, resetAt)
		}
		if apiErr.RetryAfter != time.Hour {
			t.Fatalf("RetryAfter = %v, want 1h", apiErr.RetryAfter)
		}
		if originHits.Load() != 1 {
			t.Fatalf("origin hits = %d, want 1", originHits.Load())
		}
		if targetHits.Load() != 0 {
			t.Fatalf("target hits = %d, want 0", targetHits.Load())
		}
	})
}

// TestReadRedirectMetrics checks redirect chains record one final metric sample per attempt without double counting hops.
func TestReadRedirectMetrics(t *testing.T) {
	t.Run("successful chain records one sample", func(t *testing.T) {
		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/start":
				w.Header().Set("Location", "/middle")
				w.WriteHeader(http.StatusFound)
			case "/middle":
				w.Header().Set("Location", "/final")
				w.WriteHeader(http.StatusTemporaryRedirect)
			case "/final":
				pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
			default:
				http.NotFound(w, r)
			}
		}, func(cfg *Config) {
			cfg.Recorder = rec
		})
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("metric samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "ok", 0)
	})

	t.Run("cross-origin rejection records one error sample", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			pipeTestWriteJSON(w, http.StatusOK, `{"ok":true}`)
		}))
		t.Cleanup(target.Close)

		rec := &pipeTestRecorder{}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target.URL+"/moved")
			w.WriteHeader(http.StatusFound)
		}, func(cfg *Config) {
			cfg.Recorder = rec
		})
		var out map[string]any
		if err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out); err == nil {
			t.Fatal("getJSON() error = nil, want cross-origin rejection")
		}
		samples := rec.snapshot()
		if len(samples) != 1 {
			t.Fatalf("metric samples = %d, want 1", len(samples))
		}
		metricsTestAssertSample(t, samples[0], "BranchHead", "error", 0)
		if targetHits.Load() != 0 {
			t.Fatalf("target hits = %d, want 0", targetHits.Load())
		}
	})
}

// TestReadRedirectContextAndTimeout checks deadlines, timeouts and cancellation propagate across redirect chains.
func TestReadRedirectContextAndTimeout(t *testing.T) {
	t.Run("redirect hops share the request deadline", func(t *testing.T) {
		const requestTimeout = 5 * time.Second
		var (
			mu        sync.Mutex
			deadlines []time.Time
		)
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			deadline, ok := req.Context().Deadline()
			if !ok {
				return nil, errors.New("request context has no deadline")
			}
			mu.Lock()
			deadlines = append(deadlines, deadline)
			mu.Unlock()
			if call == 0 {
				return redirectTestResponse(req, http.StatusFound, "/final", io.NopCloser(strings.NewReader("moved"))), nil
			}
			return redirectTestResponse(req, http.StatusOK, "", io.NopCloser(strings.NewReader(`{"ok":true}`))), nil
		}}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("unexpected server request")
		}, func(cfg *Config) {
			cfg.RequestTimeout = requestTimeout
			cfg.HTTPClient = &http.Client{Transport: transport}
		})
		var out map[string]bool
		if err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out); err != nil {
			t.Fatalf("getJSON() error = %v, want nil", err)
		}
		mu.Lock()
		got := append([]time.Time(nil), deadlines...)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("transport hops = %d, want 2", len(got))
		}
		if !got[0].Equal(got[1]) {
			t.Fatalf("hop deadlines = %v and %v, want identical shared deadline", got[0], got[1])
		}
		if remaining := time.Until(got[0]); remaining <= 0 || remaining > requestTimeout {
			t.Fatalf("deadline remaining = %v, want within (0, %v]", remaining, requestTimeout)
		}
	})

	t.Run("timeout in a redirected hop maps to GitHub timeout", func(t *testing.T) {
		const requestTimeout = 40 * time.Millisecond
		var calls atomic.Int32
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			calls.Add(1)
			if call%2 == 0 {
				return redirectTestResponse(req, http.StatusFound, "/slow", io.NopCloser(strings.NewReader("moved"))), nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("unexpected server request")
		}, func(cfg *Config) {
			cfg.RequestTimeout = requestTimeout
			cfg.HTTPClient = &http.Client{Transport: transport}
		})
		var out map[string]any
		err := h.view.getJSON(context.Background(), "BranchHead", "/start", nil, false, &out)
		if err == nil {
			t.Fatal("getJSON() error = nil, want timeout error")
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("error = %v, want GitHub kind", err)
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != 0 {
			t.Fatalf("error = %v, want *Error with status 0", err)
		}
		if !strings.Contains(apiErr.Message, "timed out") {
			t.Fatalf("message = %q, want timed out", apiErr.Message)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want mapped *Error not raw deadline", err)
		}
		if calls.Load() != maxRequestAttempts*2 {
			t.Fatalf("transport calls = %d, want %d", calls.Load(), maxRequestAttempts*2)
		}
	})

	t.Run("cancellation between hops stops before next request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var calls atomic.Int32
		transport := &redirectTestTransport{respond: func(call int, req *http.Request) (*http.Response, error) {
			calls.Add(1)
			cancel()
			return redirectTestResponse(req, http.StatusFound, "/next", io.NopCloser(strings.NewReader("moved"))), nil
		}}
		h := newPipeTestHarness(t, func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("unexpected server request")
		}, func(cfg *Config) {
			cfg.HTTPClient = &http.Client{Transport: transport}
		})
		var out map[string]any
		err := h.view.getJSON(ctx, "BranchHead", "/start", nil, false, &out)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("getJSON() error = %v, want context.Canceled", err)
		}
		if _, ok := KindOf(err); ok {
			t.Fatalf("error = %v, must not be a github *Error", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("transport calls = %d, want 1", calls.Load())
		}
	})
}
