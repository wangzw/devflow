package fakegithub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"
)

func responseError(t *testing.T, body []byte) string {
	t.Helper()
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	if got.Message == "" {
		t.Fatalf("error body %q has empty message", body)
	}
	return got.Message
}

func waitForRequests(t *testing.T, s *Server, count int) []Request {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		reqs := s.Requests()
		if len(reqs) >= count {
			return reqs
		}
		changed := s.requestNotification()
		if reqs = s.Requests(); len(reqs) >= count {
			return reqs
		}
		select {
		case <-changed:
		case <-timer.C:
			t.Fatalf("waiting for %d recorded requests, have %d", count, len(s.Requests()))
		}
	}
}

// TestFaultStateIsIsolated checks that faults set on one server do not affect another server.
func TestFaultStateIsIsolated(t *testing.T) {
	t.Parallel()

	s1 := New(t, nil)
	s1.SetRepo("acme/repo", Repo{ID: 1})
	s2 := New(t, nil)
	s2.SetRepo("acme/repo", Repo{ID: 1})
	s1.Fail(Fault{Kind: "auth"})

	resp, _ := request(t, nil, http.MethodGet, s1.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("faulting server status = %d, want 401", resp.StatusCode)
	}
	resp, _ = request(t, nil, http.MethodGet, s2.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("other server status = %d, want 200", resp.StatusCode)
	}
}

// TestFaultAuthResponse checks that an auth fault answers 401 with Bad credentials.
func TestFaultAuthResponse(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.Fail(Fault{Kind: "auth"})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
	if got := responseError(t, body); got != "Bad credentials" {
		t.Errorf("message = %q, want Bad credentials", got)
	}
	checkRateLimit(t, resp, defaultRateLimit, defaultRateLimit, t0.Add(time.Hour))

	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusUnauthorized || !reqs[0].Modelled {
		t.Errorf("requests = %+v, want one modelled 401", reqs)
	}
}

// TestFaultServerErrorResponse checks that a server-error fault answers 502.
func TestFaultServerErrorResponse(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.Fail(Fault{Kind: "server-error"})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", resp.StatusCode)
	}
	responseError(t, body)
	if resp.Header.Get("X-Ratelimit-Limit") == "" || resp.Header.Get("X-Ratelimit-Remaining") == "" || resp.Header.Get("X-Ratelimit-Reset") == "" {
		t.Error("502 response lacks rate limit headers")
	}
	reqs := s.Requests()
	if len(reqs) != 1 || reqs[0].Status != http.StatusBadGateway {
		t.Errorf("requests = %+v, want one 502", reqs)
	}
}

// TestFaultRateLimitRetryAfter checks that rate-limit faults with RetryAfter answer 429 with rounded-up seconds and normal quota remaining.
func TestFaultRateLimitRetryAfter(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	reset := t0.Add(3 * time.Hour)
	s.SetQuota(123, 45, reset)

	cases := []struct {
		after time.Duration
		want  string
	}{
		{1500 * time.Millisecond, "2"},
		{2 * time.Second, "2"},
		{2500 * time.Millisecond, "3"},
		{time.Nanosecond, "1"},
	}
	for _, tc := range cases {
		s.Fail(Fault{Kind: "rate-limit", RetryAfter: tc.after})
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Errorf("RetryAfter %v: status = %d, want 429", tc.after, resp.StatusCode)
		}
		if got := resp.Header.Get("Retry-After"); got != tc.want {
			t.Errorf("RetryAfter %v: retry-after = %q, want %q", tc.after, got, tc.want)
		}
		checkRateLimit(t, resp, 123, 45, reset)
		responseError(t, body)
	}
}

// TestFaultRateLimitResetTime checks that rate-limit faults with zero RetryAfter answer 403 with zero remaining and the reset time.
func TestFaultRateLimitResetTime(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.Fail(Fault{Kind: "rate-limit"})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("default status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Errorf("default retry-after = %q, want none", got)
	}
	checkRateLimit(t, resp, defaultRateLimit, 0, t0.Add(time.Hour))
	responseError(t, body)

	reset := t0.Add(2 * time.Hour)
	s.SetQuota(123, 45, reset)
	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("quota status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Errorf("quota retry-after = %q, want none", got)
	}
	checkRateLimit(t, resp, 123, 0, reset)
	responseError(t, body)
}

// TestFaultRateLimitNoHint checks that NoHint rate-limit faults answer 403 without retry-after or reset headers and with a secondary rate limit message.
func TestFaultRateLimitNoHint(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	clk := newTestClock(t0)
	s := New(t, clk.Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetQuota(123, 45, t0.Add(2*time.Hour))
	s.Fail(Fault{Kind: "rate-limit", NoHint: true, RetryAfter: 30 * time.Second})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "" {
		t.Errorf("retry-after = %q, want none", got)
	}
	if got := resp.Header.Get("X-Ratelimit-Reset"); got != "" {
		t.Errorf("x-ratelimit-reset = %q, want none", got)
	}
	if got := resp.Header.Get("X-Ratelimit-Limit"); got != "123" {
		t.Errorf("x-ratelimit-limit = %q, want 123", got)
	}
	if got := resp.Header.Get("X-Ratelimit-Remaining"); got != "45" {
		t.Errorf("x-ratelimit-remaining = %q, want 45", got)
	}
	message := responseError(t, body)
	if !strings.Contains(message, "secondary rate limit") {
		t.Errorf("message = %q, want it to contain secondary rate limit", message)
	}
}

// TestFaultPathMatching checks path-segment prefix matching, case insensitivity, repository ID conversion and Times counting.
func TestFaultPathMatching(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 42})
	s.SetRepo("acme/other", Repo{ID: 43})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]any{"ok": true}}
	})

	s.Fail(Fault{Kind: "auth", Path: "/repos/ACME/repo"})
	paths := []struct {
		path string
		want int
	}{
		{"/repos/acme/other", http.StatusOK},
		{"/repos/acme/repo", http.StatusUnauthorized},
		{"/repos/ACME/REPO/test/items", http.StatusUnauthorized},
		{"/repositories/42", http.StatusUnauthorized},
		{"/repositories/43", http.StatusOK},
	}
	for _, tc := range paths {
		resp, _ := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
		if resp.StatusCode != tc.want {
			t.Errorf("%s with /repos/ACME/repo fault: status = %d, want %d", tc.path, resp.StatusCode, tc.want)
		}
	}

	s.Fail(Fault{Kind: "server-error", Path: "/repos/acme/repo/test/item"})
	for _, path := range []string{"/repos/acme/repo/test/items", "/repos/acme/repo"} {
		resp, _ := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s with partial-segment fault: status = %d, want 200", path, resp.StatusCode)
		}
	}

	s.Fail(Fault{Kind: "auth", Path: "/repos/acme/repo/test"})
	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/items", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("segment prefix fault: status = %d, want 401", resp.StatusCode)
	}

	s.Fail(Fault{Kind: "auth"})
	for _, path := range []string{"/repos/acme/other", "/repositories/43"} {
		otherResp, _ := request(t, nil, http.MethodGet, s.URL()+path, nil)
		if otherResp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with empty Path fault: status = %d, want 401", path, otherResp.StatusCode)
		}
	}

	s.Fail(Fault{Kind: "server-error", Path: "/repos/acme/repo", Times: 1})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("non-matching request with Times: status = %d, want 200", resp.StatusCode)
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("first matching request: status = %d, want 502", resp.StatusCode)
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("matching request after Times exhausted: status = %d, want 200", resp.StatusCode)
	}
}

// TestFaultPathAfterRename checks that fault paths are matched against the repository's current name after a rename.
func TestFaultPathAfterRename(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("Acme/Old", Repo{ID: 7})
	s.Rename("Acme/Old", "Acme/New")

	s.Fail(Fault{Kind: "auth", Path: "/repos/acme/new"})
	for _, rawURL := range []string{s.URL() + "/repos/acme/new", s.URL() + "/repositories/7"} {
		resp, _ := request(t, nil, http.MethodGet, rawURL, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with fault on renamed path: status = %d, want 401", rawURL, resp.StatusCode)
		}
	}
	resp, _ := request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/old", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("old name with fault on renamed path: status = %d, want 401", resp.StatusCode)
	}

	s.Fail(Fault{Kind: "auth", Path: "/repos/acme/old"})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("new name with fault on old path: status = %d, want 200", resp.StatusCode)
	}
	resp, _ = request(t, noRedirectClient(), http.MethodGet, s.URL()+"/repos/acme/old", nil)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old name with fault on old path: status = %d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != s.URL()+"/repositories/7" {
		t.Errorf("old name Location = %q, want %q", loc, s.URL()+"/repositories/7")
	}

	s.SetRepo("acme/old", Repo{ID: 8})
	s.Fail(Fault{Kind: "auth", Path: "/repos/acme/old"})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("renamed repo with fault on occupied old path: status = %d, want 200", resp.StatusCode)
	}
	for _, path := range []string{"/repos/acme/old", "/repositories/8"} {
		resp, _ = request(t, nil, http.MethodGet, s.URL()+path, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s for occupied old name: status = %d, want 401", path, resp.StatusCode)
		}
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repositories/7", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("repository 7 with fault on occupied old path: status = %d, want 200", resp.StatusCode)
	}
}

// TestFaultTimesReplaceAndClear checks Times exhaustion, replacement of the active fault and clearing with a zero Fault.
func TestFaultTimesReplaceAndClear(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	rawURL := s.URL() + "/repos/acme/repo"

	s.Fail(Fault{Kind: "server-error", Times: 2})
	var got []int
	for i := 0; i < 3; i++ {
		resp, _ := request(t, nil, http.MethodGet, rawURL, nil)
		got = append(got, resp.StatusCode)
	}
	want := []int{http.StatusBadGateway, http.StatusBadGateway, http.StatusOK}
	for i, status := range want {
		if got[i] != status {
			t.Errorf("times sequence request %d: status = %d, want %d", i, got[i], status)
		}
	}

	s.Fail(Fault{Kind: "auth", Times: 5})
	s.Fail(Fault{Kind: "auth", Times: 1})
	resp, _ := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("replaced fault: status = %d, want 401", resp.StatusCode)
	}
	resp, _ = request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("replaced fault after Times: status = %d, want 200", resp.StatusCode)
	}

	s.Fail(Fault{Kind: "server-error"})
	for i := 0; i < 2; i++ {
		resp, _ = request(t, nil, http.MethodGet, rawURL, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("unlimited fault request %d: status = %d, want 502", i, resp.StatusCode)
		}
	}

	s.Fail(Fault{})
	for i := 0; i < 2; i++ {
		resp, _ = request(t, nil, http.MethodGet, rawURL, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("cleared fault request %d: status = %d, want 200", i, resp.StatusCode)
		}
	}
}

// TestFaultUnknownKindFailsTest checks that Fail with an unknown Kind fails the test immediately.
func TestFaultUnknownKindFailsTest(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	if callAndWait(func() { s.Fail(Fault{Kind: "no-such-fault"}) }) {
		t.Error("Fail with unknown Kind returned normally, want immediate failure")
	}
	if !tb.hasFailed() {
		t.Fatal("Fail with unknown Kind did not fail the test")
	}
	joined := strings.Join(tb.messagesCopy(), "\n")
	if !strings.Contains(joined, "no-such-fault") {
		t.Errorf("failure message %q does not name the unknown kind", joined)
	}
	tb.runCleanups()
}

// TestUnmodelledRequestsIgnoreActiveFaults checks that writes, HEAD and unregistered reads answer 501 without consuming a fault's Times.
func TestUnmodelledRequestsIgnoreActiveFaults(t *testing.T) {
	t.Parallel()

	kinds := []struct {
		kind string
		code int
	}{
		{"auth", http.StatusUnauthorized},
		{"rate-limit", http.StatusForbidden},
		{"server-error", http.StatusBadGateway},
		{"timeout", 0},
		{"page-failure", 0},
	}
	for _, tc := range kinds {
		t.Run(tc.kind, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			s.SetRepo("acme/repo", Repo{ID: 1})
			s.route("/test/items", func(r *repository, req *http.Request) reply {
				return reply{List: stringItems(5)}
			})
			s.Fail(Fault{Kind: tc.kind, Path: "", Times: 1})

			base := s.URL() + "/repos/acme/repo"
			calls := []struct{ method, rawURL string }{
				{http.MethodPost, base},
				{http.MethodHead, base},
				{http.MethodGet, base + "/not-registered"},
			}
			for _, call := range calls {
				resp, _ := request(t, noRedirectClient(), call.method, call.rawURL, nil)
				if resp.StatusCode != http.StatusNotImplemented {
					t.Errorf("%s %s with %s fault: status = %d, want 501", call.method, call.rawURL, tc.kind, resp.StatusCode)
				}
			}
			reqs := s.Requests()
			if len(reqs) != len(calls) {
				t.Fatalf("recorded %d unmodelled requests, want %d", len(reqs), len(calls))
			}
			for i, req := range reqs {
				if req.Modelled || req.Status != http.StatusNotImplemented {
					t.Errorf("unmodelled request %d record = %+v, want unmodelled 501", i, req)
				}
			}

			switch tc.kind {
			case "page-failure":
				first := base + "/test/items?per_page=2"
				resp, body := request(t, nil, http.MethodGet, first, nil)
				if resp.StatusCode != http.StatusOK {
					t.Errorf("full page after unmodelled requests: status = %d, want 200 (body %s)", resp.StatusCode, body)
				}
				resp, body = request(t, nil, http.MethodGet, first+"&page=2", nil)
				if resp.StatusCode != http.StatusBadGateway {
					t.Errorf("next page after full page: status = %d, want 502 (body %s)", resp.StatusCode, body)
				}
			case "timeout":
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
				if err != nil {
					t.Fatalf("new request: %v", err)
				}
				done := make(chan error, 1)
				go func() {
					resp, doErr := testClient.Do(req)
					if resp != nil {
						_ = resp.Body.Close()
					}
					done <- doErr
				}()
				reqs = waitForRequests(t, s, 4)
				if reqs[3].Status != 0 || !reqs[3].Modelled {
					t.Errorf("timeout request record = %+v, want modelled with status 0", reqs[3])
				}
				cancel()
				select {
				case gotErr := <-done:
					if gotErr == nil {
						t.Error("timeout request canceled by client returned no error")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("timeout request did not return after client disconnected")
				}
				resp, body := request(t, nil, http.MethodGet, base, nil)
				if resp.StatusCode != http.StatusOK {
					t.Errorf("request after Times exhausted: status = %d, want 200 (body %s)", resp.StatusCode, body)
				}
			default:
				resp, body := request(t, nil, http.MethodGet, base, nil)
				if resp.StatusCode != tc.code {
					t.Errorf("first modelled request: status = %d, want %d (body %s)", resp.StatusCode, tc.code, body)
				}
				resp, body = request(t, nil, http.MethodGet, base, nil)
				if resp.StatusCode != http.StatusOK {
					t.Errorf("request after Times exhausted: status = %d, want 200 (body %s)", resp.StatusCode, body)
				}
			}

			if tb.hasFailed() {
				t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
			}
			tb.runCleanups()
			if !tb.hasFailed() {
				t.Error("cleanup did not report unmodelled requests")
			}
		})
	}
}

// TestFaultPageFailureAfterNotModifiedFullPage checks that a full page answered 304 arms the next request on its path for two rounds.
func TestFaultPageFailureAfterNotModifiedFullPage(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	base := s.URL() + "/repos/acme/repo/test/items?per_page=2"
	initial, body := request(t, nil, http.MethodGet, base, nil)
	if initial.StatusCode != http.StatusOK {
		t.Fatalf("initial full page status = %d, want 200 (body %s)", initial.StatusCode, body)
	}
	etag := initial.Header.Get("ETag")
	if etag == "" {
		t.Fatal("initial full page has no ETag")
	}
	s.Fail(Fault{Kind: "page-failure"})

	var statuses []int
	requestPage := func(name string, headers map[string]string, want int) {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, base, headers)
		statuses = append(statuses, resp.StatusCode)
		if resp.StatusCode != want {
			t.Errorf("%s: status = %d, want %d (body %s)", name, resp.StatusCode, want, body)
		}
		if want == http.StatusBadGateway {
			responseError(t, body)
		}
	}
	for round := 1; round <= 2; round++ {
		requestPage(fmt.Sprintf("round %d conditional full page", round), map[string]string{"If-None-Match": etag}, http.StatusNotModified)
		requestPage(fmt.Sprintf("round %d next request", round), nil, http.StatusBadGateway)
	}
	want := []int{http.StatusNotModified, http.StatusBadGateway, http.StatusNotModified, http.StatusBadGateway}
	if len(statuses) != len(want) {
		t.Fatalf("recorded %d responses, want %d", len(statuses), len(want))
	}
	for i := range want {
		if statuses[i] != want[i] {
			t.Errorf("response %d status = %d, want %d", i, statuses[i], want[i])
		}
	}
}

// TestFaultPageFailureIgnoresShortPageAndNonList checks that page-failure does not arm for a short 304 page or a single object with a long array.
func TestFaultPageFailureIgnoresShortPageAndNonList(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/short", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(1)}
	})
	s.route("/test/object", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]any{"number": 1, "labels": stringItems(30)}}
	})
	s.Fail(Fault{Kind: "page-failure"})

	shortURL := s.URL() + "/repos/acme/repo/test/short?per_page=2"
	resp, body := request(t, nil, http.MethodGet, shortURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("short page status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	etag := resp.Header.Get("ETag")
	resp, body = request(t, nil, http.MethodGet, shortURL, map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional short page status = %d, want 304 (body %s)", resp.StatusCode, body)
	}
	resp, body = request(t, nil, http.MethodGet, shortURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("request after short 304: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}

	objectURL := s.URL() + "/repos/acme/repo/test/object"
	for i := 0; i < 2; i++ {
		resp, body = request(t, nil, http.MethodGet, objectURL, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("non-list request %d: status = %d, want 200 (body %s)", i, resp.StatusCode, body)
		}
	}
}

// TestFaultPageFailurePagination checks that page-failure fails the next request on the same path after a full page.
func TestFaultPageFailurePagination(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	s.route("/test/other", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(1)}
	})
	s.Fail(Fault{Kind: "page-failure", Path: "/repos/acme/repo"})

	base := s.URL() + "/repos/acme/repo/test/items"
	other := s.URL() + "/repos/acme/repo/test/other"

	wantStatuses := []int{}
	expect := func(name, rawURL string, want int) {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, rawURL, nil)
		wantStatuses = append(wantStatuses, want)
		if resp.StatusCode != want {
			t.Errorf("%s: status = %d, want %d (body %s)", name, resp.StatusCode, want, body)
		}
		if want == http.StatusBadGateway {
			responseError(t, body)
		}
	}

	expect("short page first", other+"?per_page=2", http.StatusOK)
	expect("short page second", other+"?per_page=2", http.StatusOK)
	expect("full page one", base+"?per_page=2", http.StatusOK)
	expect("other path while items pending", other+"?per_page=2", http.StatusOK)
	expect("next page after full page", base+"?per_page=2&page=2", http.StatusBadGateway)
	expect("retry page two", base+"?per_page=2&page=2", http.StatusOK)
	expect("page three after full retry", base+"?per_page=2&page=3", http.StatusBadGateway)

	reqs := s.Requests()
	if len(reqs) != len(wantStatuses) {
		t.Fatalf("recorded %d requests, want %d", len(reqs), len(wantStatuses))
	}
	for i, want := range wantStatuses {
		if reqs[i].Status != want {
			t.Errorf("request %d status = %d, want %d", i, reqs[i].Status, want)
		}
	}
}

// TestFaultPageFailureNewStartPoint checks page-failure when a full page is followed by the same path with a new query, and that clearing forgets pending failures.
func TestFaultPageFailureNewStartPoint(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/issues", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	base := s.URL() + "/repos/acme/repo/test/issues"
	first := base + "?since=2026-01-01T00%3A00%3A00Z&per_page=2"
	second := base + "?since=2026-01-02T00%3A00%3A00Z&per_page=2"
	third := base + "?since=2026-01-03T00%3A00%3A00Z&per_page=2"

	s.Fail(Fault{Kind: "page-failure"})
	resp, _ := request(t, nil, http.MethodGet, first, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first start point: status = %d, want 200", resp.StatusCode)
	}

	s.Fail(Fault{})
	resp, _ = request(t, nil, http.MethodGet, second, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("after clearing pending page failure: status = %d, want 200", resp.StatusCode)
	}

	s.Fail(Fault{Kind: "page-failure"})
	resp, _ = request(t, nil, http.MethodGet, second, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("full page with new start point: status = %d, want 200", resp.StatusCode)
	}
	resp, body := request(t, nil, http.MethodGet, third, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("next start point: status = %d, want 502", resp.StatusCode)
	}
	responseError(t, body)
}

// TestFaultPageFailureTimes checks that Times on page-failure counts the 502 responses and stops arming after they are used.
func TestFaultPageFailureTimes(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	s.Fail(Fault{Kind: "page-failure", Times: 1})
	base := s.URL() + "/repos/acme/repo/test/items"

	statuses := []int{}
	for _, rawURL := range []string{
		base + "?per_page=2",
		base + "?per_page=2&page=2",
		base + "?per_page=2",
		base + "?per_page=2&page=2",
	} {
		resp, _ := request(t, nil, http.MethodGet, rawURL, nil)
		statuses = append(statuses, resp.StatusCode)
	}
	want := []int{http.StatusOK, http.StatusBadGateway, http.StatusOK, http.StatusOK}
	for i, status := range want {
		if statuses[i] != status {
			t.Errorf("request %d status = %d, want %d", i, statuses[i], status)
		}
	}
}

// TestFaultPageFailureWrappedList checks that page-failure recognizes a full page inside a wrapped list response.
func TestFaultPageFailureWrappedList(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/runs", func(r *repository, req *http.Request) reply {
		return reply{
			List: stringItems(5),
			Wrap: func(page []any, total int) any {
				return map[string]any{"workflow_runs": page, "total_count": total}
			},
		}
	})
	s.Fail(Fault{Kind: "page-failure"})
	base := s.URL() + "/repos/acme/repo/test/runs"

	resp, _ := request(t, nil, http.MethodGet, base+"?per_page=2", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wrapped full page: status = %d, want 200", resp.StatusCode)
	}
	resp, body := request(t, nil, http.MethodGet, base+"?per_page=2&page=2", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("next wrapped page: status = %d, want 502", resp.StatusCode)
	}
	responseError(t, body)
}

// TestFaultConcurrentFailAndRequests checks that replacing faults while requests run is race-free and records every request sent.
func TestFaultConcurrentFailAndRequests(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(3)}
	})
	s.Fail(Fault{Kind: "page-failure"})

	const iterations = 20
	start := make(chan struct{})
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	client, transport := newCountingClient()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			switch i % 5 {
			case 0:
				s.Fail(Fault{Kind: "page-failure", Times: 2})
			case 1:
				s.Fail(Fault{Kind: "auth", Path: "/repos/acme/repo/test/items"})
			case 2:
				s.Fail(Fault{Kind: "rate-limit", RetryAfter: time.Second})
			case 3:
				s.Fail(Fault{Kind: "server-error"})
			case 4:
				s.Fail(Fault{})
			}
		}
	}()
	for worker := 0; worker < 3; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			targets := []string{
				s.URL() + "/repos/acme/repo",
				s.URL() + "/repos/acme/repo/test/items?per_page=2",
				s.URL() + "/repositories/1/test/items?per_page=2&page=2",
			}
			for i := 0; i < iterations; i++ {
				resp, err := client.Get(targets[(i+worker)%len(targets)])
				if err != nil {
					errs <- err
					return
				}
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					_ = resp.Body.Close()
					errs <- err
					return
				}
				if err := resp.Body.Close(); err != nil {
					errs <- err
					return
				}
				switch resp.StatusCode {
				case http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway:
				default:
					errs <- fmt.Errorf("unexpected status %d", resp.StatusCode)
					return
				}
			}
		}(worker)
	}

	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent fault request: %v", err)
	}
	sent := int(transport.requests.Load())
	if got := len(s.Requests()); got != sent {
		t.Errorf("recorded %d requests, want %d sent", got, sent)
	}
}

// TestFaultTimeout checks that timeout requests wait without blocking other requests, setters or cleanup, and exit on disconnect or server close.
func TestFaultTimeout(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.Fail(Fault{Kind: "timeout", Times: 2})
	rawURL := s.URL() + "/repos/acme/repo"
	timeoutTransport := &http.Transport{}
	timeoutClient := &http.Client{Transport: timeoutTransport}
	t.Cleanup(timeoutTransport.CloseIdleConnections)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	req1, err := http.NewRequestWithContext(ctx1, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	done1 := make(chan error, 1)
	go func() {
		resp, doErr := timeoutClient.Do(req1)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done1 <- doErr
	}()

	reqs := waitForRequests(t, s, 1)
	if reqs[0].Path != "/repos/acme/repo" || !reqs[0].Modelled || reqs[0].Status != 0 {
		t.Fatalf("in-flight timeout record = %+v", reqs[0])
	}
	select {
	case gotErr := <-done1:
		t.Fatalf("timeout request answered before client disconnected: %v", gotErr)
	default:
	}
	cancel1()
	select {
	case gotErr := <-done1:
		if gotErr == nil {
			t.Error("timeout request canceled by client returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout request did not return after client disconnected")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, err := http.NewRequestWithContext(ctx2, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	done2 := make(chan error, 1)
	go func() {
		resp, doErr := timeoutClient.Do(req2)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done2 <- doErr
	}()
	reqs = waitForRequests(t, s, 2)
	if reqs[1].Path != "/repos/acme/repo" || !reqs[1].Modelled || reqs[1].Status != 0 {
		t.Fatalf("second in-flight timeout record = %+v", reqs[1])
	}

	ctx3, cancel3 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel3()
	req3, err := http.NewRequestWithContext(ctx3, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp3, err := testClient.Do(req3)
	if err != nil {
		t.Fatalf("request while timeout in flight: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Errorf("request while timeout in flight: status = %d, want 200", resp3.StatusCode)
	}

	setDone := make(chan struct{})
	go func() {
		s.SetRepo("acme/repo", Repo{ID: 1, DefaultBranch: "main"})
		s.SetQuota(100, 50, time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC))
		close(setDone)
	}()
	select {
	case <-setDone:
	case <-time.After(5 * time.Second):
		t.Fatal("setters blocked while a timeout request was waiting")
	}
	select {
	case <-done2:
		t.Fatal("timeout request finished while the fault was active")
	default:
	}

	beforeClose := len(s.Requests())
	cleanupDone := make(chan struct{})
	go func() {
		tb.runCleanups()
		close(cleanupDone)
	}()
	select {
	case <-cleanupDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server cleanup blocked by a timeout request")
	}
	select {
	case gotErr := <-done2:
		if gotErr == nil {
			t.Error("timeout request after server close returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout request did not return after server close")
	}

	reqs = s.Requests()
	if len(reqs) != beforeClose || len(reqs) != 3 {
		t.Fatalf("recorded %d requests after server close, want %d (before close %d)", len(reqs), 3, beforeClose)
	}
	if reqs[0].Status != 0 || reqs[1].Status != 0 {
		t.Errorf("timeout request statuses = %d, %d, want 0, 0", reqs[0].Status, reqs[1].Status)
	}
	if reqs[2].Status != http.StatusOK {
		t.Errorf("normal request status = %d, want 200", reqs[2].Status)
	}
	if tb.hasFailed() {
		t.Fatalf("test failed: %v", tb.messagesCopy())
	}
}

// TestFaultTimeoutHandlerExitsOnClientDisconnect checks that a timeout handler returns after the client cancels its request.
func TestFaultTimeoutHandlerExitsOnClientDisconnect(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.Fail(Fault{Kind: "timeout"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, s.URL()+"/repos/acme/repo", nil)
	req.Header.Set("User-Agent", "fakegithub-test")
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.serveHTTP(rec, req)
	}()

	reqs := waitForRequests(t, s, 1)
	if reqs[0].Status != 0 || !reqs[0].Modelled {
		t.Fatalf("timeout request record = %+v, want modelled with status 0", reqs[0])
	}
	select {
	case <-done:
		t.Fatal("timeout handler returned before the client disconnected")
	default:
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout handler did not exit after client disconnected")
	}
}

// TestFaultTimeoutOnServerCloseWithReusedConnection checks that closing the server aborts a timeout request on a reused connection without recording another request.
func TestFaultTimeoutOnServerCloseWithReusedConnection(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	transport := &http.Transport{}
	client := &http.Client{Transport: transport}
	t.Cleanup(transport.CloseIdleConnections)
	rawURL := s.URL() + "/repos/acme/repo"

	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("initial GET: %v", err)
	}
	if _, copyErr := io.Copy(io.Discard, resp.Body); copyErr != nil {
		_ = resp.Body.Close()
		t.Fatalf("read initial body: %v", copyErr)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("close initial body: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial GET status = %d, want 200", resp.StatusCode)
	}

	s.Fail(Fault{Kind: "timeout"})
	gotConn := make(chan bool, 1)
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			select {
			case gotConn <- info.Reused:
			default:
			}
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("new timeout request: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		resp, doErr := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- doErr
	}()
	reqs := waitForRequests(t, s, 2)
	if !<-gotConn {
		t.Error("timeout request did not reuse the earlier connection")
	}
	if reqs[1].Status != 0 || !reqs[1].Modelled {
		t.Fatalf("timeout request record = %+v, want modelled with status 0", reqs[1])
	}

	cleanupDone := make(chan struct{})
	go func() {
		tb.runCleanups()
		close(cleanupDone)
	}()
	select {
	case <-cleanupDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server cleanup blocked by a timeout request")
	}
	select {
	case gotErr := <-done:
		if gotErr == nil {
			t.Error("timeout request after server close returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout request did not return after server close")
	}
	reqs = s.Requests()
	if len(reqs) != 2 {
		t.Errorf("recorded %d requests after server close, want 2", len(reqs))
	}
	if reqs[1].Status != 0 || !reqs[1].Modelled {
		t.Errorf("timeout request record after server close = %+v, want modelled with status 0", reqs[1])
	}
	if tb.hasFailed() {
		t.Fatalf("test failed: %v", tb.messagesCopy())
	}
}
