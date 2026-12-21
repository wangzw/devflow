package fakegithub

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func maybeRequest(method, rawURL string, body []byte, headers map[string]string) (*http.Response, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		return nil, nil, err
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
		s.SetQuota(100, 50, time.Unix(0, 0))
		record(fmt.Sprintf("before:%d:%d", sideEffects.Load(), len(s.Requests())))
	})
	s.KillAt("POST /repos/{owner}/{repo}/test/items", HookAfter, func() {
		s.SetIssue("acme/repo", Issue{Number: 1, Title: "after"})
		record(fmt.Sprintf("after:%d:%d", sideEffects.Load(), len(s.Requests())))
	})
	resp, body, err := maybeRequest(http.MethodPost, s.URL()+"/repos/acme/repo/test/items?phase=1", []byte(`{"x":1}`), nil)
	if err != nil || resp.StatusCode != http.StatusCreated || string(body) != `{"ok":"yes"}` {
		t.Fatalf("response status=%v body=%q err=%v", resp, body, err)
	}
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if len(gotEvents) != 2 || gotEvents[0] != "before:0:1" || gotEvents[1] != "after:1:1" {
		t.Errorf("hook events = %v", gotEvents)
	}
	if issues := s.Issues("acme/repo"); len(issues) != 1 {
		t.Errorf("after hook side effect missing: %+v", issues)
	}

	s2 := New(t, nil)
	s2.SetRepo("acme/repo", Repo{ID: 2})
	s2.route("/test/read", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"ok": "yes"}}
	})
	var order []string
	var orderMu sync.Mutex
	add := func(name string) {
		orderMu.Lock()
		order = append(order, name)
		orderMu.Unlock()
	}
	s2.KillOn("GET /repos/{owner}/{repo}/test/read", func() { add("one") })
	s2.KillOn("", func() { add("two") })
	if resp, _ := request(t, nil, http.MethodGet, s2.URL()+"/repos/acme/repo/test/read", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("read status=%d", resp.StatusCode)
	}
	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	if strings.Join(gotOrder, ",") != "one,two" {
		t.Errorf("hook order = %v", gotOrder)
	}
}

func TestHookAbortAndSkipAfter(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (*Server, *atomic.Int32) {
		s := New(t, nil)
		s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
		var sideEffects atomic.Int32
		s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
			sideEffects.Add(1)
			return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
		})
		return s, &sideEffects
	}

	before, beforeSide := setup(t)
	var beforeCalls atomic.Int32
	before.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookBefore, func() bool {
		beforeCalls.Add(1)
		return true
	})
	if resp, _, err := maybeRequest(http.MethodPost, before.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil); err == nil {
		t.Fatalf("abort-before returned response %v", resp)
	}
	if beforeSide.Load() != 0 || beforeCalls.Load() != 1 {
		t.Errorf("abort-before sideEffects=%d calls=%d", beforeSide.Load(), beforeCalls.Load())
	}
	if reqs := before.Requests(); len(reqs) != 1 || !reqs[0].Modelled || reqs[0].Status != 0 {
		t.Errorf("abort-before record = %+v", reqs)
	}

	after, afterSide := setup(t)
	var afterCalls atomic.Int32
	after.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookAfter, func() bool {
		afterCalls.Add(1)
		return true
	})
	if resp, _, err := maybeRequest(http.MethodPost, after.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil); err == nil {
		t.Fatalf("abort-after returned response %v", resp)
	}
	if afterSide.Load() != 1 || afterCalls.Load() != 1 {
		t.Errorf("abort-after sideEffects=%d calls=%d", afterSide.Load(), afterCalls.Load())
	}
	if reqs := after.Requests(); len(reqs) != 1 || reqs[0].Status != http.StatusCreated {
		t.Errorf("abort-after record = %+v", reqs)
	}

	noAbort, _ := setup(t)
	var noAbortCalls atomic.Int32
	noAbort.AbortAt("POST /repos/{owner}/{repo}/test/mutate", HookAfter, func() bool {
		noAbortCalls.Add(1)
		return false
	})
	resp, body := doBodyRequest(t, nil, http.MethodPost, noAbort.URL()+"/repos/acme/repo/test/mutate", nil, nil)
	if resp.StatusCode != http.StatusCreated || string(body) != `{"ok":"yes"}` || noAbortCalls.Load() != 1 {
		t.Errorf("non-aborting hook status=%d body=%q calls=%d", resp.StatusCode, body, noAbortCalls.Load())
	}

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var rejectBefore, rejectAfter, errorBefore, errorAfter atomic.Int32
	s.writeRoute(http.MethodPost, "/test/reject", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusUnprocessableEntity, Body: map[string]string{"message": "rejected"}}
	})
	s.writeRoute(http.MethodPost, "/test/error", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusInternalServerError, Body: map[string]string{"message": "failed"}}
	})
	s.KillAt("POST /repos/{owner}/{repo}/test/reject", HookBefore, func() { rejectBefore.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/reject", HookAfter, func() { rejectAfter.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/error", HookBefore, func() { errorBefore.Add(1) })
	s.KillAt("POST /repos/{owner}/{repo}/test/error", HookAfter, func() { errorAfter.Add(1) })
	if resp, _ := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/reject", nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("reject status = %d", resp.StatusCode)
	}
	if resp, _ := request(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/error", nil); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("error status = %d", resp.StatusCode)
	}
	if rejectBefore.Load() != 1 || rejectAfter.Load() != 0 || errorBefore.Load() != 1 || errorAfter.Load() != 0 {
		t.Errorf("skipped after counts = %d/%d/%d/%d", rejectBefore.Load(), rejectAfter.Load(), errorBefore.Load(), errorAfter.Load())
	}

	// Unmodelled requests and non-matching endpoints do not run hooks; matching
	// is case-insensitive and supports placeholders and repository IDs.
	tb := newRecordingTB(t)
	un := New(tb, nil)
	un.SetRepo("acme/repo", Repo{ID: 9, WriteEnabled: true})
	sawUnmodelled := atomic.Int32{}
	un.KillOn("", func() { sawUnmodelled.Add(1) })
	if resp, _ := request(t, nil, http.MethodGet, un.URL()+"/repos/acme/repo/unmodelled", nil); resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("unmodelled status = %d", resp.StatusCode)
	}
	if sawUnmodelled.Load() != 0 {
		t.Errorf("unmodelled request ran hook")
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Error("unmodelled request was not reported at cleanup")
	}
	reads := New(t, nil)
	reads.SetRepo("acme/repo", Repo{ID: 9})
	reads.route("/test/read/{id}", func(r *repository, req *http.Request) reply { return reply{Body: map[string]string{"ok": "yes"}} })
	var matched atomic.Int32
	reads.KillOn("get /repos/{owner}/{repo}/test/read/{id}", func() { matched.Add(1) })
	if resp, _ := request(t, nil, http.MethodGet, reads.URL()+"/repositories/9/test/read/7", nil); resp.StatusCode != http.StatusOK || matched.Load() != 1 {
		t.Errorf("matching hook status=%d calls=%d", resp.StatusCode, matched.Load())
	}
	if resp, _ := request(t, nil, http.MethodGet, reads.URL()+"/repos/acme/repo/test/read/7", nil); resp.StatusCode != http.StatusOK || matched.Load() != 2 {
		t.Errorf("second matching hook status=%d calls=%d", resp.StatusCode, matched.Load())
	}

	conc := New(t, nil)
	conc.SetRepo("acme/repo", Repo{ID: 1})
	conc.route("/test/read", func(r *repository, req *http.Request) reply { return reply{Body: map[string]string{"ok": "yes"}} })
	var hookCalls atomic.Int32
	conc.KillOn("GET /repos/{owner}/{repo}/test/read", func() { hookCalls.Add(1) })
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _ := request(t, nil, http.MethodGet, conc.URL()+"/repos/acme/repo/test/read", nil)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent read status = %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if hookCalls.Load() != 10 {
		t.Errorf("concurrent hook calls = %d, want 10", hookCalls.Load())
	}
}
