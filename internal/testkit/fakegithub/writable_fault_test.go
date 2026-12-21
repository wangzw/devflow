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
	readBody := map[string]string{"value": "one"}
	s.route("/test/list", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{List: append([]any(nil), listItems...)}
	})
	s.route("/test/read", func(r *repository, req *http.Request) reply {
		mu.Lock()
		defer mu.Unlock()
		return reply{Body: map[string]string{"value": readBody["value"]}}
	})
	s.route("/test/redirect", func(r *repository, req *http.Request) reply {
		return reply{Status: http.StatusFound, Location: "/repos/acme/repo/test/read"}
	})
	s.route("/test/seeded", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"same": "body"}, ETagSeed: "seed-one"}
	})
	s.route("/test/seeded-two", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"same": "body"}, ETagSeed: "seed-two"}
	})
	s.writeRoute(http.MethodPost, "/test/action", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"ok": "yes"}}
	})

	strong := regexp.MustCompile(`^"[0-9a-f]{64}"$`)
	listURL := s.URL() + "/repos/acme/repo/test/list?per_page=2&page=1"
	first, body := request(t, nil, http.MethodGet, listURL, nil)
	if first.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("list status=%d body=%q", first.StatusCode, body)
	}
	listETag := first.Header.Get("ETag")
	listLink := first.Header.Get("Link")
	if !strong.MatchString(listETag) || listLink == "" {
		t.Fatalf("list ETag=%q Link=%q, want strong ETag and Link", listETag, listLink)
	}
	repeat, _ := request(t, nil, http.MethodGet, listURL, nil)
	if got := repeat.Header.Get("ETag"); got != listETag {
		t.Errorf("repeated list ETag = %q, want %q", got, listETag)
	}
	for _, condition := range []string{listETag, `"other", ` + listETag, "W/" + listETag, "*"} {
		condResp, condBody := request(t, nil, http.MethodGet, listURL, map[string]string{"If-None-Match": condition})
		if condResp.StatusCode != http.StatusNotModified || len(condBody) != 0 {
			t.Errorf("If-None-Match %q status=%d body=%q, want 304 empty", condition, condResp.StatusCode, condBody)
		}
		if got := condResp.Header.Get("ETag"); got != listETag {
			t.Errorf("If-None-Match %q ETag = %q, want %q", condition, got, listETag)
		}
		if got := condResp.Header.Get("Link"); got != listLink {
			t.Errorf("If-None-Match %q Link = %q, want %q", condition, got, listLink)
		}
	}

	readURL := s.URL() + "/repos/acme/repo/test/read"
	readResp, _ := request(t, nil, http.MethodGet, readURL, nil)
	readETag := readResp.Header.Get("ETag")
	if readResp.StatusCode != http.StatusOK || !strong.MatchString(readETag) {
		t.Fatalf("read status=%d ETag=%q", readResp.StatusCode, readETag)
	}
	notModified, body := request(t, nil, http.MethodGet, readURL, map[string]string{"If-None-Match": readETag})
	if notModified.StatusCode != http.StatusNotModified || len(body) != 0 || notModified.Header.Get("ETag") != readETag {
		t.Errorf("read conditional status=%d ETag=%q body=%q", notModified.StatusCode, notModified.Header.Get("ETag"), body)
	}

	redirectURL := s.URL() + "/repos/acme/repo/test/redirect"
	redirect, _ := request(t, noRedirectClient(), http.MethodGet, redirectURL, nil)
	redirectETag := redirect.Header.Get("ETag")
	if redirect.StatusCode != http.StatusFound || redirectETag == "" {
		t.Fatalf("redirect status=%d ETag=%q", redirect.StatusCode, redirectETag)
	}
	redirect304, body := request(t, noRedirectClient(), http.MethodGet, redirectURL, map[string]string{"If-None-Match": redirectETag})
	if redirect304.StatusCode != http.StatusNotModified || len(body) != 0 || redirect304.Header.Get("ETag") != redirectETag {
		t.Errorf("redirect conditional status=%d ETag=%q body=%q", redirect304.StatusCode, redirect304.Header.Get("ETag"), body)
	}

	seededOne, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/seeded", nil)
	seededTwo, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/seeded-two", nil)
	if e1, e2 := seededOne.Header.Get("ETag"), seededTwo.Header.Get("ETag"); e1 == "" || e1 == e2 {
		t.Errorf("seeded ETags = %q, %q, want distinct non-empty ETags", e1, e2)
	}

	mu.Lock()
	listItems = []any{"changed-a", "b", "c", "d", "e"}
	readBody["value"] = "two"
	mu.Unlock()
	changedList, _ := request(t, nil, http.MethodGet, listURL, map[string]string{"If-None-Match": listETag})
	if changedList.StatusCode != http.StatusOK || changedList.Header.Get("ETag") == "" || changedList.Header.Get("ETag") == listETag {
		t.Errorf("changed list status=%d ETag=%q old=%q", changedList.StatusCode, changedList.Header.Get("ETag"), listETag)
	}
	changedRead, _ := request(t, nil, http.MethodGet, readURL, map[string]string{"If-None-Match": readETag})
	if changedRead.StatusCode != http.StatusOK || changedRead.Header.Get("ETag") == readETag {
		t.Errorf("changed read status=%d ETag=%q old=%q", changedRead.StatusCode, changedRead.Header.Get("ETag"), readETag)
	}

	postResp, postBody := doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/action", []byte(`{}`), map[string]string{
		"If-None-Match": "*",
	})
	if postResp.StatusCode != http.StatusOK || postResp.Header.Get("ETag") != "" || len(postBody) == 0 {
		t.Errorf("write POST status=%d ETag=%q body=%q, want 200 without conditional handling", postResp.StatusCode, postResp.Header.Get("ETag"), postBody)
	}
}

func TestPaginationAbnormalAfter(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/items", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(3)}
	})
	s.route("/test/empty", func(r *repository, req *http.Request) reply {
		return reply{List: []any{}}
	})

	s.SetAbnormalPaginationAfter(2)
	base := s.URL() + "/repos/acme/repo/test/items"
	for pageNumber := 1; pageNumber <= 5; pageNumber++ {
		rawURL := fmt.Sprintf("%s?per_page=2&page=%d&filter=all", base, pageNumber)
		resp, body := request(t, nil, http.MethodGet, rawURL, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("page %d status = %d body %s", pageNumber, resp.StatusCode, body)
		}
		links := parseLinks(t, resp.Header.Get("Link"))
		if pageNumber == 1 {
			if _, ok := links["prev"]; ok {
				t.Errorf("page 1 has prev: %v", links)
			}
			if links["next"] == nil || links["next"].Query().Get("page") != "2" {
				t.Errorf("page 1 next = %v, want page 2", links["next"])
			}
		} else {
			next, ok := links["next"]
			if !ok {
				t.Errorf("page %d missing abnormal next link: %v", pageNumber, links)
				continue
			}
			if got := next.Query().Get("page"); got != fmt.Sprintf("%d", pageNumber+1) {
				t.Errorf("page %d next page = %q, want %d", pageNumber, got, pageNumber+1)
			}
			if got := next.Query().Get("per_page"); got != "2" {
				t.Errorf("page %d next per_page = %q, want 2", pageNumber, got)
			}
			if got := next.Query().Get("filter"); got != "all" {
				t.Errorf("page %d next filter = %q, want all", pageNumber, got)
			}
			if prev := links["prev"]; prev == nil || prev.Query().Get("page") != fmt.Sprintf("%d", pageNumber-1) {
				t.Errorf("page %d prev = %v, want page %d", pageNumber, prev, pageNumber-1)
			}
		}
		if links["first"] == nil || links["last"] == nil {
			t.Errorf("page %d links = %v, want first and last", pageNumber, links)
		}
		var items []string
		if err := json.Unmarshal(body, &items); err != nil {
			t.Fatalf("decode page %d: %v", pageNumber, err)
		}
		if pageNumber >= 3 && len(items) != 0 {
			t.Errorf("page %d items = %v, want empty", pageNumber, items)
		}
	}

	s.SetAbnormalPaginationAfter(1)
	emptyResp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/test/empty?per_page=2&page=1", nil)
	emptyLinks := parseLinks(t, emptyResp.Header.Get("Link"))
	if next := emptyLinks["next"]; next == nil || next.Query().Get("page") != "2" {
		t.Errorf("empty abnormal page next = %v, want page 2", next)
	}

	s.SetAbnormalPaginationAfter(0)
	normal, _ := request(t, nil, http.MethodGet, base+"?per_page=2&page=2", nil)
	if _, ok := parseLinks(t, normal.Header.Get("Link"))["next"]; ok {
		t.Error("disabled abnormal pagination still produced next on last real page")
	}

	s.SetRepo("acme/repo", Repo{ID: 1, AbnormalPaginationAfter: 1})
	repoAbnormal, _ := request(t, nil, http.MethodGet, base+"?per_page=2&page=2", nil)
	if next := parseLinks(t, repoAbnormal.Header.Get("Link"))["next"]; next == nil || next.Query().Get("page") != "3" {
		t.Errorf("per-repo abnormal next = %v, want page 3", next)
	}
	s.SetRepo("acme/repo", Repo{ID: 1})

	huge, hugeBody := request(t, nil, http.MethodGet, base+"?per_page=2&page=9223372036854775807", nil)
	if huge.StatusCode != http.StatusOK {
		t.Fatalf("huge page status = %d body %s", huge.StatusCode, hugeBody)
	}
	var hugeItems []string
	if err := json.Unmarshal(hugeBody, &hugeItems); err != nil || len(hugeItems) != 0 {
		t.Errorf("huge page items = %v err %v, want empty", hugeItems, err)
	}

	// Guard pageOffset against integer overflow directly.
	if got := pageOffset(math.MaxInt, 100, 5); got != 5 {
		t.Errorf("pageOffset(MaxInt) = %d, want 5", got)
	}
}

func TestFaultQueueGenericHeadersDelayTimesAndApplyThenFail(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	var handlerCalls atomic.Int32
	s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
		n := handlerCalls.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]int{"n": int(n)}}
	})

	headers := map[string]string{"Retry-After": "7", "X-Custom": "yes"}
	s.Inject(Fault{
		Endpoint:      "post /repos/{owner}/{repo}/test/mutate",
		Status:        http.StatusServiceUnavailable,
		Body:          `{"message":"apply then fail"}`,
		Headers:       headers,
		Delay:         40 * time.Millisecond,
		Times:         2,
		ApplyThenFail: true,
	})
	headers["Retry-After"] = "99"
	target := s.URL() + "/repos/acme/repo/test/mutate"
	for i := 0; i < 2; i++ {
		start := time.Now()
		resp, body := doBodyRequest(t, nil, http.MethodPost, target, []byte(`{"x":1}`), nil)
		elapsed := time.Since(start)
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != `{"message":"apply then fail"}` {
			t.Fatalf("apply-then-fail %d status=%d body=%q", i, resp.StatusCode, body)
		}
		if elapsed < 35*time.Millisecond {
			t.Errorf("delayed fault %d returned after %v, want at least 40ms", i, elapsed)
		}
		if got := resp.Header.Get("Retry-After"); got != "7" {
			t.Errorf("fault %d Retry-After = %q, want 7", i, got)
		}
		if got := resp.Header.Get("X-Custom"); got != "yes" {
			t.Errorf("fault %d X-Custom = %q, want yes", i, got)
		}
		if got := handlerCalls.Load(); got != int32(i+1) {
			t.Errorf("apply-then-fail %d handler calls = %d, want %d", i, got, i+1)
		}
	}
	resp, body := doBodyRequest(t, nil, http.MethodPost, target, []byte(`{"x":1}`), nil)
	if resp.StatusCode != http.StatusCreated || string(body) == "" {
		t.Fatalf("request after fault times exhausted status=%d body=%s", resp.StatusCode, body)
	}
	if got := handlerCalls.Load(); got != 3 {
		t.Errorf("handler calls after exhaustion = %d, want 3", got)
	}
	if left := s.UnconsumedFaults(); len(left) != 0 {
		t.Errorf("unconsumed faults after exhaustion = %+v", left)
	}

	s.Inject(Fault{Endpoint: "POST /repos/{owner}/{repo}/test/mutate", Status: http.StatusInternalServerError, Times: 1})
	resp, body = doBodyRequest(t, nil, http.MethodPost, target, nil, nil)
	if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"message":"injected fault"}` {
		t.Fatalf("non-apply fault status=%d body=%q", resp.StatusCode, body)
	}
	if got := handlerCalls.Load(); got != 3 {
		t.Errorf("non-apply fault ran handler: calls = %d", got)
	}

	s.Inject(Fault{Endpoint: "POST /repos/{owner}/{repo}/test/mutate", Status: 0, Delay: 30 * time.Millisecond, Times: 1})
	start := time.Now()
	resp, _ = doBodyRequest(t, nil, http.MethodPost, target, nil, nil)
	if elapsed := time.Since(start); elapsed < 25*time.Millisecond {
		t.Errorf("delay-only fault returned after %v, want at least 30ms", elapsed)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("delay-only fault status = %d, want 201", resp.StatusCode)
	}
	if got := handlerCalls.Load(); got != 4 {
		t.Errorf("delay-only fault handler calls = %d, want 4", got)
	}
}

func TestFaultQueueOrderUnconsumedCopyAndClear(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/read", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"ok": "yes"}}
	})
	target := s.URL() + "/repos/acme/repo/test/read"

	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/read", Status: http.StatusInternalServerError, Times: 1})
	s.Inject(Fault{Status: http.StatusServiceUnavailable})
	left := s.UnconsumedFaults()
	if len(left) != 2 || left[0].Times != 1 || left[1].Times != 1 {
		t.Fatalf("unconsumed faults = %+v, want two with Times 1", left)
	}
	left[0].Status = http.StatusTeapot
	left[0].Endpoint = "changed"
	if fresh := s.UnconsumedFaults(); fresh[0].Status != http.StatusInternalServerError || !strings.Contains(fresh[0].Endpoint, "test/read") {
		t.Errorf("UnconsumedFaults copy mutation leaked: %+v", fresh[0])
	}

	for i, want := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusOK} {
		resp, body := request(t, nil, http.MethodGet, target, nil)
		if resp.StatusCode != want {
			t.Errorf("request %d status = %d, want %d (body %s)", i, resp.StatusCode, want, body)
		}
	}

	header := map[string]string{"Retry-After": "3"}
	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/read", Status: http.StatusForbidden, Headers: header, Times: 2})
	header["Retry-After"] = "88"
	resp, _ := request(t, nil, http.MethodGet, target, nil)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Retry-After") != "3" {
		t.Errorf("first copied-header fault status=%d Retry-After=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	left = s.UnconsumedFaults()
	if len(left) != 1 || left[0].Times != 1 || left[0].Headers["Retry-After"] != "3" {
		t.Fatalf("remaining fault = %+v", left)
	}
	left[0].Headers["Retry-After"] = "77"
	if fresh := s.UnconsumedFaults(); fresh[0].Headers["Retry-After"] != "3" {
		t.Errorf("UnconsumedFaults header mutation leaked: %+v", fresh[0])
	}
	s.ClearFaults()
	if left := s.UnconsumedFaults(); len(left) != 0 {
		t.Errorf("faults after ClearFaults = %+v, want none", left)
	}
	resp, _ = request(t, nil, http.MethodGet, target, nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("request after ClearFaults status = %d, want 200", resp.StatusCode)
	}
}

func TestFaultQueueEndpointMatchingAndUnmodelledIgnored(t *testing.T) {
	t.Parallel()

	tb := newRecordingTB(t)
	s := New(tb, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 42, WriteEnabled: true})
	s.route("/refs/{branch...}", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]string{"branch": req.PathValue("branch")}}
	})
	var writes atomic.Int32
	s.writeRoute(http.MethodPost, "/test/mutate", func(r *repository, req *http.Request) reply {
		writes.Add(1)
		return reply{Status: http.StatusCreated, Body: map[string]string{"ok": "yes"}}
	})

	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/refs/{branch}", Status: http.StatusServiceUnavailable, Times: 1})
	resp, _ := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/refs/feature/login?x=1", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("case-insensitive multi-segment branch fault status = %d, want 503", resp.StatusCode)
	}

	s.Inject(Fault{Endpoint: "GET /repos/ACME/REPO/refs/{branch...}", Status: http.StatusBadGateway, Times: 1})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repositories/42/refs/feature/login", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("repository id canonical fault status = %d, want 502", resp.StatusCode)
	}

	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/compare/{base}...{head}", Status: http.StatusServiceUnavailable, Times: 1})
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/compare/main...topic", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("mixed-segment compare fault status = %d, want 503 (body %s)", resp.StatusCode, body)
	}

	s.Inject(Fault{Endpoint: "POST /repos/{owner}/{repo}/test/mutate", Status: http.StatusServiceUnavailable, Times: 1})
	resp, body = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repositories/42/test/mutate", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("write by id fault status = %d, want 503 (body %s)", resp.StatusCode, body)
	}
	if writes.Load() != 0 {
		t.Errorf("faulted write ran handler %d times", writes.Load())
	}

	s.Inject(Fault{Endpoint: "DELETE /repos/{owner}/{repo}/test/mutate", Status: http.StatusTeapot})
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/repo/test/mutate", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusCreated || writes.Load() != 1 {
		t.Errorf("non-matching method write status=%d calls=%d, want 201 and 1", resp.StatusCode, writes.Load())
	}
	if left := s.UnconsumedFaults(); len(left) != 1 {
		t.Errorf("unconsumed non-matching fault = %+v, want one", left)
	}
	s.ClearFaults()

	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/refs/{branch}", Status: http.StatusBadGateway, Times: 2})
	// Disabled-project writes and unmodelled reads remain 501 without consuming faults.
	s.SetRepo("acme/other", Repo{ID: 43})
	resp, _ = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/unmodelled", nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("unmodelled status = %d, want 501", resp.StatusCode)
	}
	resp, _ = doBodyRequest(t, nil, http.MethodPost, s.URL()+"/repos/acme/other/test/mutate", []byte(`{}`), nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("disabled project write status = %d, want 501", resp.StatusCode)
	}
	if left := s.UnconsumedFaults(); len(left) != 1 || left[0].Times != 2 {
		t.Errorf("unmodelled request consumed fault: %+v", left)
	}
	if tb.hasFailed() {
		t.Fatalf("test failed before cleanup: %v", tb.messagesCopy())
	}
	tb.runCleanups()
	if !tb.hasFailed() {
		t.Fatal("cleanup did not report unmodelled request")
	}
}

func TestFaultQueueConcurrentRequests(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.route("/test/list", func(r *repository, req *http.Request) reply {
		return reply{List: stringItems(4)}
	})
	s.Inject(Fault{Endpoint: "GET /repos/{owner}/{repo}/test/list", Status: http.StatusServiceUnavailable, Times: 50})

	const workers = 4
	const iterations = 25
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
			if i%7 == 0 {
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

func TestFaultQueueApplyThenFailRealMain(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true})
	bridge := &testRemoteBridge{heads: map[string]string{"main": "base"}}
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.Inject(Fault{
		Endpoint:      "PATCH /repos/{owner}/{repo}/git/refs/heads/{branch}",
		Status:        http.StatusBadGateway,
		Body:          `{"message":"ref applied then failed"}`,
		Times:         1,
		ApplyThenFail: true,
	})
	resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main",
		[]byte(`{"sha":"next","force":false}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusBadGateway || string(body) != `{"message":"ref applied then failed"}` {
		t.Fatalf("PATCH apply-then-fail status=%d body=%q", resp.StatusCode, body)
	}
	if bridge.heads["main"] != "next" {
		t.Errorf("remote main = %q, want next after apply-then-fail", bridge.heads["main"])
	}
	if left := s.UnconsumedFaults(); len(left) != 0 {
		t.Errorf("unconsumed faults = %+v", left)
	}
}
