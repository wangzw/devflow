package fakegithub

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConditionalETagListReadAndRedirect(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var mu sync.Mutex
	listItems := []any{"a", "b", "c", "d", "e"}
	readValue := "one"
	s.route("/test/list", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{List: append([]any(nil), listItems...)}
	})
	s.route("/test/read", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{Body: map[string]string{"value": readValue}}
	})
	s.route("/test/redirect", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusFound, Location: "/repos/acme/repo/test/read"}
	})
	s.route("/test/seeded", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"same": "body"}, ETagSeed: "one"}
	})
	s.route("/test/seeded-two", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"same": "body"}, ETagSeed: "two"}
	})
	s.writeRoute(http.MethodPost, "/test/action", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"ok": "yes"}}
	})
	strong := regexp.MustCompile(`^"[0-9a-f]{64}"$`)
	listURL := s.URL() + "/repos/acme/repo/test/list?per_page=2&page=1"
	first, body := request(t, nil, http.MethodGet, listURL, nil)
	listETag, listLink := first.Header.Get("ETag"), first.Header.Get("Link")
	if first.StatusCode != http.StatusOK || !strong.MatchString(listETag) || listLink == "" || len(body) == 0 {
		t.Fatalf("list status=%d ETag=%q Link=%q", first.StatusCode, listETag, listLink)
	}
	if repeat, _ := request(t, nil, http.MethodGet, listURL, nil); repeat.Header.Get("ETag") != listETag {
		t.Errorf("repeat ETag = %q, want %q", repeat.Header.Get("ETag"), listETag)
	}
	for _, condition := range []string{listETag, `"other", ` + listETag, "W/" + listETag, "*"} {
		resp, data := request(t, nil, http.MethodGet, listURL, map[string]string{"If-None-Match": condition})
		if resp.StatusCode != http.StatusNotModified || len(data) != 0 || resp.Header.Get("ETag") != listETag || resp.Header.Get("Link") != listLink {
			t.Errorf("If-None-Match %q status=%d ETag=%q Link=%q body=%q", condition, resp.StatusCode, resp.Header.Get("ETag"), resp.Header.Get("Link"), data)
		}
	}
	readURL := s.URL() + "/repos/acme/repo/test/read"
	readResp, _ := request(t, nil, http.MethodGet, readURL, nil)
	readETag := readResp.Header.Get("ETag")
	if readResp.StatusCode != http.StatusOK || !strong.MatchString(readETag) {
		t.Fatalf("read status=%d ETag=%q", readResp.StatusCode, readETag)
	}
	if r304, b304 := request(t, nil, http.MethodGet, readURL, map[string]string{"If-None-Match": readETag}); r304.StatusCode != http.StatusNotModified || len(b304) != 0 || r304.Header.Get("ETag") != readETag {
		t.Errorf("conditional read status=%d ETag=%q body=%q", r304.StatusCode, r304.Header.Get("ETag"), b304)
	}
	redirectURL := s.URL() + "/repos/acme/repo/test/redirect"
	redirect, _ := request(t, noRedirectClient(), http.MethodGet, redirectURL, nil)
	redirectETag := redirect.Header.Get("ETag")
	if redirect.StatusCode != http.StatusFound || redirectETag == "" {
		t.Fatalf("redirect status=%d ETag=%q", redirect.StatusCode, redirectETag)
	}
	if r304, b304 := request(t, noRedirectClient(), http.MethodGet, redirectURL, map[string]string{"If-None-Match": redirectETag}); r304.StatusCode != http.StatusNotModified || len(b304) != 0 || r304.Header.Get("ETag") != redirectETag {
		t.Errorf("conditional redirect status=%d ETag=%q body=%q", r304.StatusCode, r304.Header.Get("ETag"), b304)
	}
	seededOne, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/seeded", nil)
	seededTwo, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/seeded-two", nil)
	if e1, e2 := seededOne.Header.Get("ETag"), seededTwo.Header.Get("ETag"); e1 == "" || e1 == e2 {
		t.Errorf("seeded ETags = %q, %q", e1, e2)
	}
	mu.Lock()
	listItems = []any{"changed-a", "b", "c", "d", "e"}
	readValue = "two"
	mu.Unlock()
	changedList, _ := request(t, nil, http.MethodGet, listURL, map[string]string{"If-None-Match": listETag})
	if changedList.StatusCode != http.StatusOK || changedList.Header.Get("ETag") == "" || changedList.Header.Get("ETag") == listETag {
		t.Errorf("changed list status=%d ETag=%q old=%q", changedList.StatusCode, changedList.Header.Get("ETag"), listETag)
	}
	changedRead, _ := request(t, nil, http.MethodGet, readURL, map[string]string{"If-None-Match": readETag})
	if changedRead.StatusCode != http.StatusOK || changedRead.Header.Get("ETag") == readETag {
		t.Errorf("changed read status=%d ETag=%q old=%q", changedRead.StatusCode, changedRead.Header.Get("ETag"), readETag)
	}
	post, postBody := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte(`{}`), map[string]string{"If-None-Match": "*"})
	if post.StatusCode != http.StatusOK || post.Header.Get("ETag") != "" || len(postBody) == 0 {
		t.Errorf("POST status=%d ETag=%q body=%q", post.StatusCode, post.Header.Get("ETag"), postBody)
	}
}

func TestPaginationClampAndAbnormalPagination(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(3)}
	})
	s.route("/test/five", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(5)}
	})
	s.route("/test/empty", func(r *repository, req *http.Request) reply {
		return reply{List: []any{}}
	})
	base := s.URL() + "/repos/acme/repo/test/five"
	resp, _ := request(t, nil, http.MethodGet, base+"?per_page=2&page=9", nil)
	links := parseLinks(t, resp.Header.Get("Link"))
	if prev := links["prev"]; prev == nil || prev.Query().Get("page") != "3" {
		t.Errorf("page beyond last prev = %v, want clamped page 3 (last real page)", prev)
	}
	if _, ok := links["next"]; ok {
		t.Errorf("page beyond last has next: %v", links)
	}
	if links["first"] == nil || links["last"] == nil || links["last"].Query().Get("page") != "3" {
		t.Errorf("page beyond last first/last = %v", links)
	}

	abnormal := New(t, nil)
	abnormal.AbnormalPaginationAfter = 2
	abnormal.SetRepo("acme/repo", Repo{ID: 1})
	abnormal.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(3)}
	})
	abnormal.route("/test/empty", func(r *repository, req *http.Request) reply {
		return reply{List: []any{}}
	})
	abnormalBase := abnormal.URL() + "/repos/acme/repo/test/items"
	for pageNumber := 1; pageNumber <= 5; pageNumber++ {
		pageResp, pageBody := request(t, nil, http.MethodGet, fmt.Sprintf("%s?per_page=2&page=%d&filter=all", abnormalBase, pageNumber), nil)
		if pageResp.StatusCode != http.StatusOK {
			t.Fatalf("page %d status=%d body=%s", pageNumber, pageResp.StatusCode, pageBody)
		}
		links := parseLinks(t, pageResp.Header.Get("Link"))
		if pageNumber == 1 {
			if _, ok := links["prev"]; ok {
				t.Errorf("page 1 has prev: %v", links)
			}
			if next := links["next"]; next == nil || next.Query().Get("page") != "2" || next.Query().Get("filter") != "all" {
				t.Errorf("page 1 next = %v", next)
			}
		} else {
			next, ok := links["next"]
			if !ok || next.Query().Get("page") != fmt.Sprintf("%d", pageNumber+1) || next.Query().Get("per_page") != "2" || next.Query().Get("filter") != "all" {
				t.Errorf("page %d next = %v, want page %d", pageNumber, next, pageNumber+1)
			}
			wantPrev := pageNumber - 1
			if wantPrev > 2 {
				wantPrev = 2
			}
			if prev := links["prev"]; prev == nil || prev.Query().Get("page") != fmt.Sprintf("%d", wantPrev) {
				t.Errorf("page %d prev = %v, want clamped page %d", pageNumber, prev, wantPrev)
			}
		}
		if links["first"] == nil || links["last"] == nil || links["last"].Query().Get("page") != "2" {
			t.Errorf("page %d first/last = %v", pageNumber, links)
		}
		var items []string
		if err := json.Unmarshal(pageBody, &items); err != nil {
			t.Fatalf("decode page %d: %v", pageNumber, err)
		}
		if pageNumber >= 3 && len(items) != 0 {
			t.Errorf("page %d items=%v, want empty", pageNumber, items)
		}
	}

	empty := New(t, nil)
	empty.AbnormalPaginationAfter = 1
	empty.SetRepo("acme/repo", Repo{ID: 1})
	empty.route("/test/empty", func(r *repository, req *http.Request) reply {
		return reply{List: []any{}}
	})
	resp, _ = request(t, nil, http.MethodGet, empty.URL()+"/repos/acme/repo/test/empty?per_page=2&page=1", nil)
	emptyLinks := parseLinks(t, resp.Header.Get("Link"))
	if next := emptyLinks["next"]; next == nil || next.Query().Get("page") != "2" {
		t.Errorf("empty abnormal next = %v", next)
	}
	if last := emptyLinks["last"]; last == nil || last.Query().Get("page") != "1" {
		t.Errorf("empty abnormal last = %v", last)
	}
	resp, _ = request(t, nil, http.MethodGet, empty.URL()+"/repos/acme/repo/test/empty?per_page=2&page=2", nil)
	if prev := parseLinks(t, resp.Header.Get("Link"))["prev"]; prev == nil || prev.Query().Get("page") != "1" {
		t.Errorf("empty abnormal page 2 prev = %v, want 1", prev)
	}
	if got := pageOffset(math.MaxInt, 100, 5); got != 5 {
		t.Errorf("pageOffset(MaxInt) = %d, want 5", got)
	}
	huge, hugeBody := request(t, nil, http.MethodGet, base+"?per_page=2&page=9223372036854775807", nil)
	if huge.StatusCode != http.StatusOK || strings.TrimSpace(string(hugeBody)) != "[]" {
		t.Errorf("huge page status=%d body=%s, want empty", huge.StatusCode, hugeBody)
	}
}

func TestFaultQueueGenericAndApplyThenFail(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var calls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusCreated, Body: map[string]int{"n": int(calls.Add(1))}}
	})
	headers := map[string]string{"Retry-After": "7", "X-Custom": "yes"}
	s.Inject(Fault{
		Endpoint: "post /repos/{owner}/{repo}/test/mutate", Status: http.StatusServiceUnavailable,
		Body: `{"message":"apply then fail"}`, Headers: headers, Delay: 30 * time.Millisecond, Times: 2, ApplyThenFail: true,
	})
	headers["Retry-After"] = "99"
	target := s.URL() + "/repos/acme/repo/test/mutate"
	for i := 0; i < 2; i++ {
		start := time.Now()
		resp, body := doBodyRequest(t, nil, http.MethodPost, target, []byte(`{"x":1}`), nil)
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != `{"message":"apply then fail"}` ||
			resp.Header.Get("Retry-After") != "7" || resp.Header.Get("X-Custom") != "yes" || time.Since(start) < 25*time.Millisecond {
			t.Fatalf("apply-then-fail %d status=%d body=%q headers=%v elapsed=%v", i, resp.StatusCode, body, resp.Header, time.Since(start))
		}
		if int(calls.Load()) != i+1 {
			t.Errorf("handler calls = %d, want %d", calls.Load(), i+1)
		}
	}
	if resp, _ := doBodyRequest(t, nil, http.MethodPost, target, nil, nil); resp.StatusCode != http.StatusCreated || len(s.UnconsumedFaults()) != 0 {
		t.Errorf("post-exhaustion status=%d unconsumed=%+v", resp.StatusCode, s.UnconsumedFaults())
	}
	s.Inject(Fault{Endpoint: "POST /repos/{owner}/{repo}/test/mutate", Status: http.StatusInternalServerError, Times: 1})
	resp, body := doBodyRequest(t, nil, http.MethodPost, target, nil, nil)
	if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"message":"injected fault"}` || calls.Load() != 3 {
		t.Errorf("non-apply fault status=%d body=%q calls=%d", resp.StatusCode, body, calls.Load())
	}
	s.Inject(Fault{Endpoint: "POST /repos/{owner}/{repo}/test/mutate", Delay: 25 * time.Millisecond, Times: 1})
	start := time.Now()
	resp, _ = doBodyRequest(t, nil, http.MethodPost, target, nil, nil)
	if resp.StatusCode != http.StatusCreated || time.Since(start) < 20*time.Millisecond || calls.Load() != 4 {
		t.Errorf("delay-only status=%d elapsed=%v calls=%d", resp.StatusCode, time.Since(start), calls.Load())
	}
}

func TestFaultQueueOrderCopyClearAndEndpointMatching(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 42, WriteEnabled: true})
	s.SetRepo("acme/other", Repo{ID: 43})
	s.route("/test/read", func(r *repository, req *http.Request) reply { return reply{Body: map[string]string{"ok": "yes"}} })
	s.route("/refs/{branch...}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"branch": req.PathValue("branch")}}
	})
	var writes atomic.Int32
	s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
		writes.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})
	readURL := s.URL() + "/repos/acme/repo/test/read"
	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/read", Status: http.StatusInternalServerError, Times: 1})
	s.Inject(Fault{Status: http.StatusServiceUnavailable})
	left := s.UnconsumedFaults()
	if len(left) != 2 || left[0].Times != 1 || left[1].Times != 1 {
		t.Fatalf("unconsumed faults = %+v", left)
	}
	left[0].Status, left[0].Endpoint = http.StatusTeapot, "changed"
	if fresh := s.UnconsumedFaults(); fresh[0].Status != http.StatusInternalServerError || !strings.Contains(fresh[0].Endpoint, "test/read") {
		t.Errorf("UnconsumedFaults copy leaked: %+v", fresh[0])
	}
	for i, want := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusOK} {
		if resp, body := request(t, nil, http.MethodGet, readURL, nil); resp.StatusCode != want {
			t.Errorf("request %d status=%d want %d body=%s", i, resp.StatusCode, want, body)
		}
	}
	header := map[string]string{"Retry-After": "3"}
	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/read", Status: http.StatusForbidden, Headers: header, Times: 2})
	header["Retry-After"] = "88"
	resp, _ := request(t, nil, http.MethodGet, readURL, nil)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Retry-After") != "3" {
		t.Errorf("copied header fault status=%d retry=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if left = s.UnconsumedFaults(); len(left) != 1 || left[0].Times != 1 || left[0].Headers["Retry-After"] != "3" {
		t.Errorf("remaining fault = %+v", left)
	}
	left[0].Headers["Retry-After"] = "77"
	if fresh := s.UnconsumedFaults(); fresh[0].Headers["Retry-After"] != "3" {
		t.Errorf("header copy leaked: %+v", fresh[0])
	}
	s.ClearFaults()
	if left = s.UnconsumedFaults(); len(left) != 0 {
		t.Errorf("faults after ClearFaults = %+v", left)
	}

	for _, tc := range []struct {
		endpoint, path, method string
		status                 int
	}{
		{"GET /repos/{owner}/{repo}/refs/{branch}", "/repos/acme/repo/refs/feature/login?x=1", http.MethodGet, http.StatusServiceUnavailable},
		{"GET /repos/ACME/REPO/refs/{branch...}", "/repositories/42/refs/feature/login", http.MethodGet, http.StatusBadGateway},
		{"GET /repos/{owner}/{repo}/compare/{base}...{head}", "/repos/acme/repo/compare/main...topic", http.MethodGet, http.StatusServiceUnavailable},
		{"POST /repos/{owner}/{repo}/test/mutate", "/repositories/42/test/mutate", http.MethodPost, http.StatusServiceUnavailable},
	} {
		s.Inject(Fault{Endpoint: tc.endpoint, Status: tc.status, Times: 1})
		faultResp, faultBody := doBodyRequest(t, nil, tc.method, s.URL()+tc.path, []byte(`{}`), nil)
		if faultResp.StatusCode != tc.status {
			t.Errorf("%s %s status=%d body=%s want %d", tc.method, tc.path, faultResp.StatusCode, faultBody, tc.status)
		}
	}
	if writes.Load() != 0 {
		t.Errorf("faulted write ran handler %d times", writes.Load())
	}
	s.Inject(Fault{Endpoint: "DELETE /repos/{owner}/{repo}/test/mutate", Status: http.StatusTeapot})
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusCreated || writes.Load() != 1 || len(s.UnconsumedFaults()) != 1 {
		t.Errorf("non-matching method status=%d writes=%d left=%+v", resp.StatusCode, writes.Load(), s.UnconsumedFaults())
	}
	s.ClearFaults()

	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/refs/{branch}", Status: http.StatusBadGateway, Times: 2})
	if unmodelledResp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/unmodelled", nil); unmodelledResp.StatusCode != http.StatusNotImplemented {
		t.Errorf("unmodelled read status=%d", unmodelledResp.StatusCode)
	}
	if disabledResp, _ := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/other/test/mutate", []byte(`{}`), nil); disabledResp.StatusCode != http.StatusNotImplemented {
		t.Errorf("disabled write status=%d", disabledResp.StatusCode)
	}
	if left = s.UnconsumedFaults(); len(left) != 1 || left[0].Times != 2 {
		t.Errorf("unmodelled request consumed fault: %+v", left)
	}
	tb.runCleanups()
	if !tb.hasFailed() || !strings.Contains(strings.Join(tb.messagesCopy(), "\n"), "unmodelled requests") {
		t.Errorf("unmodelled cleanup = %v", tb.messagesCopy())
	}

	s2 := New(t, nil)
	bridge := newTestBridge(map[string]string{"main": "base"})
	s2.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s2.Inject(Fault{
		Endpoint: "PATCH /repos/{owner}/{repo}/git/refs/heads/{branch}", Status: http.StatusBadGateway,
		Body: `{"message":"ref applied then failed"}`, Times: 1, ApplyThenFail: true,
	})
	resp, body := doBodyRequest(t, nil, http.MethodPatch, s2.URL()+"/repos/acme/repo/git/refs/heads/main",
		[]byte(`{"sha":"next","force":false}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusBadGateway || string(body) != `{"message":"ref applied then failed"}` || bridge.heads["main"] != "next" {
		t.Errorf("ref apply-then-fail status=%d body=%q head=%q", resp.StatusCode, body, bridge.heads["main"])
	}
}

func TestFaultQueueConcurrentRequests(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/list", func(r *repository, req *http.Request) reply { return reply{List: stringItems(4)} })
	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/list", Status: http.StatusServiceUnavailable, Times: 40})
	const workers, iterations = 4, 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations+iterations)
	start := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/list", Status: http.StatusBadGateway, Times: 2})
			_ = s.UnconsumedFaults()
			if i%5 == 0 {
				s.ClearFaults()
			}
		}
	}()
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				rawURL := fmt.Sprintf("%s/repos/acme/repo/test/list?per_page=2&page=%d", s.URL(), i%3+1)
				req, err := http.NewRequest(http.MethodGet, rawURL, nil)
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
				_, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if readErr != nil {
					errs <- readErr
					return
				}
				switch resp.StatusCode {
				case http.StatusOK, http.StatusBadGateway, http.StatusServiceUnavailable:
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
	if got := len(s.Requests()); got != workers*iterations {
		t.Errorf("recorded %d requests, want %d", got, workers*iterations)
	}
}
