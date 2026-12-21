package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func maybeRequest(t *testing.T, method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte, error) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, ok := headers["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "fakegithub-test")
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := testClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return resp, nil, readErr
	}
	return resp, data, nil
}

func TestHookOrderingAroundSideEffects(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var sideEffects atomic.Int32
	s.writeRoute(http.MethodPost, "/test/items", func(r *repository, req *http.Request) reply {
		sideEffects.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})

	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}
	s.KillOn("post /repos/{owner}/{repo}/test/items", func() {
		// Hooks run without the repository lock, so setters are safe to call.
		s.SetQuota(100, 50, time.Unix(0, 0))
		record(fmt.Sprintf("before:%d:%d", sideEffects.Load(), len(s.Requests())))
	})
	s.KillAt("POST /repos/{owner}/{repo}/test/items", HookAfter, func() {
		s.SetIssue("acme/repo", Issue{Number: 1, Title: "set by after hook"})
		record(fmt.Sprintf("after:%d:%d", sideEffects.Load(), len(s.Requests())))
	})

	resp, body, err := maybeRequest(t, http.MethodPost, s.URL()+"/repos/acme/repo/test/items?phase=1", []byte(`{"x":1}`), nil)
	if err != nil {
		t.Fatalf("POST /test/items: %v", err)
	}
	if resp.StatusCode != http.StatusCreated || string(body) != `{"ok":"yes"}` {
		t.Fatalf("response = %d %q, want 201 ok", resp.StatusCode, body)
	}
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if len(gotEvents) != 2 || gotEvents[0] != "before:0:1" || gotEvents[1] != "after:1:1" {
		t.Errorf("hook events = %v, want [before:0:1 after:1:1]", gotEvents)
	}
	if issues := s.Issues("acme/repo"); len(issues) != 1 || issues[0].Title != "set by after hook" {
		t.Errorf("issues after hook = %+v, want set by after hook", issues)
	}

	// Multiple hooks at the same point run in registration order.
	s2 := New(t, nil)
	s2.SetRepo("acme/repo", Repo{ID: 2})
	s2.route("/test/read", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"ok": "yes"}}
	})
	var order []string
	var orderMu sync.Mutex
	addOrder := func(name string) {
		orderMu.Lock()
		order = append(order, name)
		orderMu.Unlock()
	}
	s2.KillOn("GET /repos/{owner}/{repo}/test/read", func() { addOrder("one") })
	s2.KillOn("", func() { addOrder("two") })
	resp2, _ := request(t, nil, http.MethodGet, s2.URL()+"/repos/acme/repo/test/read", nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("second server read status = %d", resp2.StatusCode)
	}
	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	if strings.Join(gotOrder, ",") != "one,two" {
		t.Errorf("hook order = %v, want [one two]", gotOrder)
	}
}

func TestHookAbortAtBeforeAndAfter(t *testing.T) {
	t.Parallel()

	t.Run("before", func(t *testing.T) {
		s := New(t, nil)
		s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
		var sideEffects atomic.Int32
		s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
			sideEffects.Add(1)
			return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
		})
		var calls atomic.Int32
		s.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookBefore, func() bool {
			calls.Add(1)
			return true
		})
		if resp, _, err := maybeRequest(t, http.MethodPost, s.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil); err == nil {
			t.Fatalf("aborted before request returned usable response %d", resp.StatusCode)
		}
		if sideEffects.Load() != 0 {
			t.Errorf("before abort applied side effects %d times", sideEffects.Load())
		}
		if calls.Load() != 1 {
			t.Errorf("before abort hook calls = %d, want 1", calls.Load())
		}
		reqs := s.Requests()
		if len(reqs) != 1 || !reqs[0].Modelled || reqs[0].Status != 0 || reqs[0].Method != http.MethodPost {
			t.Errorf("before abort request record = %+v, want modelled POST with status 0", reqs)
		}
	})

	t.Run("after", func(t *testing.T) {
		s := New(t, nil)
		s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
		var sideEffects atomic.Int32
		s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
			sideEffects.Add(1)
			return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
		})
		var calls atomic.Int32
		s.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookAfter, func() bool {
			calls.Add(1)
			return true
		})
		if resp, _, err := maybeRequest(t, http.MethodPost, s.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil); err == nil {
			t.Fatalf("aborted after request returned usable response %d", resp.StatusCode)
		}
		if sideEffects.Load() != 1 {
			t.Errorf("after abort side effects = %d, want 1", sideEffects.Load())
		}
		if calls.Load() != 1 {
			t.Errorf("after abort hook calls = %d, want 1", calls.Load())
		}
		reqs := s.Requests()
		if len(reqs) != 1 || !reqs[0].Modelled || reqs[0].Status != http.StatusCreated {
			t.Errorf("after abort request record = %+v, want modelled status 201", reqs)
		}
	})

	t.Run("false does not abort", func(t *testing.T) {
		s := New(t, nil)
		s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
		var calls atomic.Int32
		s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
			return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
		})
		s.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookAfter, func() bool {
			calls.Add(1)
			return false
		})
		resp, body := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/mutate", nil, nil)
		if resp.StatusCode != http.StatusCreated || string(body) != `{"ok":"yes"}` {
			t.Errorf("non-aborting hook response status=%d body=%q", resp.StatusCode, body)
		}
		if calls.Load() != 1 {
			t.Errorf("non-aborting hook calls = %d, want 1", calls.Load())
		}
	})
}

func TestHookAfterSkipsRejectedAndHandlerErrors(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var rejectBefore, rejectAfter atomic.Int32
	var errorBefore, errorAfter atomic.Int32
	var applyBefore, applyAfter, applySide atomic.Int32
	s.writeRoute(http.MethodPost, "/test/reject", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusUnprocessableEntity, Body: map[string]string{"message": "rejected"}}
	})
	s.writeRoute(http.MethodPost, "/test/error", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusInternalServerError, Body: map[string]string{"message": "failed"}}
	})
	s.writeRoute(http.MethodPost, "/test/apply", func(r *repository, req *http.Request) reply {
		applySide.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "applied"}}
	})
	s.KillAt("POST /repos/{owner}/{repo}/test/reject", HookBefore, func() { rejectBefore.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/reject", HookAfter, func() { rejectAfter.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/error", HookBefore, func() { errorBefore.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/error", HookAfter, func() { errorAfter.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/apply", HookBefore, func() { applyBefore.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/apply", HookAfter, func() {
		if applySide.Load() != 1 {
			t.Errorf("after hook ran before side effect: side=%d", applySide.Load())
		}
		applyAfter.Add(1)
	})

	resp, _ := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/reject", nil, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("reject status = %d, want 422", resp.StatusCode)
	}
	if rejectBefore.Load() != 1 || rejectAfter.Load() != 0 {
		t.Errorf("rejected hook counts before=%d after=%d, want 1/0", rejectBefore.Load(), rejectAfter.Load())
	}

	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/error", nil, nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("error status = %d, want 500", resp.StatusCode)
	}
	if errorBefore.Load() != 1 || errorAfter.Load() != 0 {
		t.Errorf("error hook counts before=%d after=%d, want 1/0", errorBefore.Load(), errorAfter.Load())
	}

	s.Inject(Fault{
		Endpoint:      "POST /repos/{owner}/{repo}/test/apply",
		Status:        http.StatusServiceUnavailable,
		Times:         1,
		ApplyThenFail: true,
	})
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/apply", nil, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("apply-then-fail status = %d, want 503", resp.StatusCode)
	}
	if applyBefore.Load() != 1 || applyAfter.Load() != 1 || applySide.Load() != 1 {
		t.Errorf("apply-then-fail before=%d after=%d side=%d, want 1/1/1", applyBefore.Load(), applyAfter.Load(), applySide.Load())
	}

	// Legacy faults answer before hooks run.
	var faultHooks atomic.Int32
	s.KillOn("", func() { faultHooks.Add(1) })
	s.Fail(Fault{Kind: "auth"})
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/apply", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("legacy auth fault status = %d, want 401", resp.StatusCode)
	}
	if faultHooks.Load() != 0 {
		t.Errorf("hooks ran for legacy fault %d times, want 0", faultHooks.Load())
	}
	s.Fail(Fault{})
}

func TestHookEndpointMatchingAndUnmodelled(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 42, WriteEnabled: true})
	s.route("/refs/{branch...}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"branch": req.PathValue("branch")}}
	})
	s.writeRoute(http.MethodPost, "/test/action", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})
	var branchBefore, branchAfter, actionHooks, unmatched, allHooks atomic.Int32
	s.KillOn("get /repos/{owner}/{repo}/refs/{branch}", func() { branchBefore.Add(1) })
	s.KillAt("GET /repos/ACME/REPO/refs/{branch...}", HookAfter, func() { branchAfter.Add(1) })
	s.KillOn("POST /repos/{owner}/{repo}/test/action", func() { actionHooks.Add(1) })
	s.KillOn("DELETE /repos/{owner}/{repo}/test/action", func() { unmatched.Add(1) })
	s.KillOn("", func() { allHooks.Add(1) })

	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/refs/feature/login?x=1", nil)
	if resp.StatusCode != http.StatusOK || branchBefore.Load() != 1 || branchAfter.Load() != 1 {
		t.Errorf("case/multi-segment branch response=%d before=%d after=%d, want 200/1/1", resp.StatusCode, branchBefore.Load(), branchAfter.Load())
	}
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repositories/42/refs/feature/login", nil)
	if resp.StatusCode != http.StatusOK || branchBefore.Load() != 2 || branchAfter.Load() != 2 {
		t.Errorf("repository id hook response=%d before=%d after=%d, want 200/2/2", resp.StatusCode, branchBefore.Load(), branchAfter.Load())
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repositories/42/test/action?q=1", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusCreated || actionHooks.Load() != 1 || unmatched.Load() != 0 {
		t.Errorf("write hook response=%d action=%d unmatched=%d, want 201/1/0", resp.StatusCode, actionHooks.Load(), unmatched.Load())
	}
	if allHooks.Load() != 3 {
		t.Errorf("empty endpoint hook calls = %d, want 3", allHooks.Load())
	}

	tb := newRecordingTB(t)
	us := New(tb, nil)
	us.SetRepo("Acme/Repo", Repo{ID: 42})
	var unmodelledHooks atomic.Int32
	us.KillOn("", func() { unmodelledHooks.Add(1) })
	resp, _ = request(t, nil, http.MethodGet, us.URL()+"/repos/acme/repo/unmodelled", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("unmodelled GET status = %d, want 501", resp.StatusCode)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPost, us.URL()+"/repos/acme/repo/unmodelled", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("unmodelled write status = %d, want 501", resp.StatusCode)
	}
	if unmodelledHooks.Load() != 0 {
		t.Errorf("hooks ran for unmodelled requests %d times, want 0", unmodelledHooks.Load())
	}
	if tb.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report unmodelled requests")
	}
}

func TestHookConcurrentRequests(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var sideEffects atomic.Int64
	s.writeRoute(http.MethodPost, "/test/echo/{id}", func(r *repository, req *http.Request) reply {
		sideEffects.Add(1)
		body, _ := io.ReadAll(req.Body)
		return reply{Body: map[string]string{"id": req.PathValue("id"), "body": string(body)}}
	})
	var baseHooks atomic.Int64
	s.KillOn("", func() { baseHooks.Add(1) })

	const count = 30
	var wg sync.WaitGroup
	errs := make(chan error, count+count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rawURL := fmt.Sprintf("%s/repos/acme/repo/test/echo/%d", s.URL(), i)
			req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader([]byte(fmt.Sprintf("body-%02d", i))))
			if err != nil {
				errs <- err
				return
			}
			req.Header.Set("User-Agent", "fakegithub-test")
			resp, err := testClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				errs <- readErr
				return
			}
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("status %d body %s", resp.StatusCode, data)
				return
			}
			var got map[string]string
			if err := json.Unmarshal(data, &got); err != nil || got["id"] != fmt.Sprintf("%d", i) || got["body"] != fmt.Sprintf("body-%02d", i) {
				errs <- fmt.Errorf("response %s err %w", data, err)
			}
		}(i)
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.KillAt("POST /repos/{owner}/{repo}/test/echo/{id}", HookAfter, func() {})
			s.AbortAt("POST /repos/{owner}/{repo}/test/echo/{id}", HookBefore, func() bool { return false })
			_ = s.Requests()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent hook request: %v", err)
	}
	if sideEffects.Load() != count {
		t.Errorf("side effects = %d, want %d", sideEffects.Load(), count)
	}
	if baseHooks.Load() != count {
		t.Errorf("baseline hook calls = %d, want %d", baseHooks.Load(), count)
	}
}
