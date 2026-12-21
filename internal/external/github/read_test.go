package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

func newReadPageTestCore(t *testing.T, handler http.HandlerFunc) (*Core, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{
		BaseURL: server.URL,
		Token:   "secret-token",
	})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	return core, server
}

// TestReadPageConditional304 checks ReadPage conditional 200/304 semantics,
// cache reuse, and Link updates from 304 responses.
func TestReadPageConditional304(t *testing.T) {
	t.Run("304 reuses cached body and next", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  int
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			count++
			current := count
			mu.Unlock()
			if current > 1 {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"e1"`)
			w.Header().Set("Link", `</list?page=2>; rel="next"`)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`["item"]`))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		first, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("first ReadPage() error = %v, want nil", err)
		}
		if !first.Modified || string(first.Body) != `["item"]` {
			t.Fatalf("first page = (%q, modified=%v), want modified body", first.Body, first.Modified)
		}
		wantNext := server.URL + "/list?page=2"
		if first.Next != wantNext {
			t.Fatalf("first Next = %q, want %q", first.Next, wantNext)
		}
		first.Body[0] = 'X'
		second, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("second ReadPage() error = %v, want nil", err)
		}
		if second.Modified {
			t.Error("second Modified = true, want false")
		}
		if string(second.Body) != `["item"]` {
			t.Fatalf("second Body = %q, want original cached body", second.Body)
		}
		if second.Next != wantNext {
			t.Fatalf("second Next = %q, want cached %q", second.Next, wantNext)
		}
		mu.Lock()
		gotIfNone := append([]string(nil), ifNone...)
		mu.Unlock()
		if !slices.Equal(gotIfNone, []string{"", `"e1"`}) {
			t.Fatalf("If-None-Match = %v, want [\"\" e1]", gotIfNone)
		}
		entry, ok := core.cache.get(cacheKey("secret-token", http.MethodGet, "/list", nil))
		if !ok || entry.ETag != `"e1"` || entry.Link != `</list?page=2>; rel="next"` || string(entry.Body) != `["item"]` {
			t.Fatalf("cached entry = (%+v, %v), want cached page with link and body", entry, ok)
		}
	})

	t.Run("304 Link updates cache without Link keeps cached next", func(t *testing.T) {
		var (
			mu          sync.Mutex
			step        int
			ifNoneMatch []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNoneMatch = append(ifNoneMatch, r.Header.Get("If-None-Match"))
			step++
			current := step
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch current {
			case 1:
				w.Header().Set("ETag", `"list-etag"`)
				_, _ = w.Write([]byte(`["item"]`))
			case 2:
				w.Header().Set("Link", `</list?page=2>; rel="next"`)
				w.WriteHeader(http.StatusNotModified)
			case 3:
				w.WriteHeader(http.StatusNotModified)
			case 4:
				w.Header().Set("Link", `</list?page=3>; rel="next"`)
				w.WriteHeader(http.StatusNotModified)
			default:
				w.WriteHeader(http.StatusNotModified)
			}
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		first, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("first ReadPage() error = %v, want nil", err)
		}
		if first.Next != "" || !first.Modified {
			t.Fatalf("first page = %+v, want modified last page", first)
		}
		steps := []string{
			server.URL + "/list?page=2",
			server.URL + "/list?page=2",
			server.URL + "/list?page=3",
			server.URL + "/list?page=3",
		}
		for i, wantNext := range steps {
			page, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
			if err != nil {
				t.Fatalf("ReadPage() step %d error = %v, want nil", i+2, err)
			}
			if page.Modified {
				t.Errorf("step %d Modified = true, want false", i+2)
			}
			if string(page.Body) != `["item"]` {
				t.Errorf("step %d Body = %q, want cached body", i+2, page.Body)
			}
			if page.Next != wantNext {
				t.Errorf("step %d Next = %q, want %q", i+2, page.Next, wantNext)
			}
		}
		mu.Lock()
		gotHeaders := append([]string(nil), ifNoneMatch...)
		mu.Unlock()
		wantHeaders := []string{"", `"list-etag"`, `"list-etag"`, `"list-etag"`, `"list-etag"`}
		if !slices.Equal(gotHeaders, wantHeaders) {
			t.Fatalf("If-None-Match = %v, want %v", gotHeaders, wantHeaders)
		}
	})

	t.Run("304 empty or malformed Link keeps cached next", func(t *testing.T) {
		var (
			mu   sync.Mutex
			step int
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			step++
			current := step
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch current {
			case 1:
				w.Header().Set("ETag", `"list-etag"`)
				w.Header().Set("Link", `</list?page=2>; rel="next"`)
				_, _ = w.Write([]byte(`["item"]`))
			case 2:
				w.Header()["Link"] = []string{""}
				w.WriteHeader(http.StatusNotModified)
			case 3:
				w.Header().Set("Link", "not a link header")
				w.WriteHeader(http.StatusNotModified)
			default:
				w.Header().Set("Link", `</list?page=3>; rel="next"`)
				w.WriteHeader(http.StatusNotModified)
			}
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		wantPage2 := server.URL + "/list?page=2"
		first, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
		if err != nil || !first.Modified || first.Next != wantPage2 || string(first.Body) != `["item"]` {
			t.Fatalf("first page = %+v, err %v, want modified next %q", first, err, wantPage2)
		}
		steps := []string{wantPage2, wantPage2, server.URL + "/list?page=3"}
		for i, wantNext := range steps {
			page, err := core.ReadPage(context.Background(), "/list", nil, ReadOptions{Conditional: true})
			if err != nil {
				t.Fatalf("ReadPage() step %d error = %v, want nil", i+2, err)
			}
			if page.Modified || string(page.Body) != `["item"]` || page.Next != wantNext {
				t.Fatalf("step %d page = (%q, modified=%v, next=%q), want cached body modified=false next %q", i+2, page.Body, page.Modified, page.Next, wantNext)
			}
		}
		entry, ok := core.cache.get(cacheKey("secret-token", http.MethodGet, "/list", nil))
		if !ok || entry.Link != `</list?page=3>; rel="next"` {
			t.Fatalf("cached entry = (%+v, %v), want updated Link", entry, ok)
		}
	})
}

// TestReadPageConditionalEscapedPathCacheIsolation checks that an escaped path
// and its decoded form use distinct conditional cache entries.
func TestReadPageConditionalEscapedPathCacheIsolation(t *testing.T) {
	bodies := map[string]string{
		"/a%2Fb": "escaped-body",
		"/a/b":   "plain-body",
	}
	etags := map[string]string{
		"/a%2Fb": `"escaped"`,
		"/a/b":   `"plain"`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escaped := r.URL.EscapedPath()
		body, ok := bodies[escaped]
		if !ok {
			http.NotFound(w, r)
			return
		}
		etag := etags[escaped]
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}
	paths := []string{"/a%2Fb", "/a/b"}
	for _, path := range paths {
		page, err := core.ReadPage(context.Background(), path, nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("first ReadPage(%q) error = %v, want nil", path, err)
		}
		if !page.Modified || string(page.Body) != bodies[path] {
			t.Fatalf("first ReadPage(%q) = (%q, modified=%v), want fresh %q", path, page.Body, page.Modified, bodies[path])
		}
	}
	for _, path := range paths {
		page, err := core.ReadPage(context.Background(), path, nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("conditional ReadPage(%q) error = %v, want nil", path, err)
		}
		if page.Modified || string(page.Body) != bodies[path] {
			t.Fatalf("conditional ReadPage(%q) = (%q, modified=%v), want cached %q", path, page.Body, page.Modified, bodies[path])
		}
	}
	escapedKey := cacheKey("secret-token", http.MethodGet, "/a%2Fb", nil)
	plainKey := cacheKey("secret-token", http.MethodGet, "/a/b", nil)
	if escapedKey == plainKey {
		t.Fatalf("cache keys collide for /a%%2Fb and /a/b: %q", escapedKey)
	}
	for path, key := range map[string]string{"/a%2Fb": escapedKey, "/a/b": plainKey} {
		entry, ok := core.cache.get(key)
		if !ok || entry.ETag != etags[path] || string(entry.Body) != bodies[path] {
			t.Fatalf("cache entry for %q = (%+v, %v), want etag %s body %q", path, entry, ok, etags[path], bodies[path])
		}
	}
}

// TestReadPageConditionalErrors checks 304 without cache, unconditional 304,
// missing ETag deletion, 404 deletion, and nonconditional cache bypass.
func TestReadPageConditionalErrors(t *testing.T) {
	t.Run("304 without cache is an error", func(t *testing.T) {
		core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		})
		_, err := core.ReadPage(context.Background(), "/x", nil, ReadOptions{Conditional: true})
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusNotModified {
			t.Fatalf("ReadPage() error = %#v, want github-error status 304", err)
		}
	})

	t.Run("304 without condition is an error", func(t *testing.T) {
		core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		})
		_, err := core.ReadPage(context.Background(), "/x", nil, ReadOptions{})
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Kind != GitHub || apiErr.Status != http.StatusNotModified {
			t.Fatalf("ReadPage() error = %#v, want github-error status 304", err)
		}
		for _, want := range []string{"/x", "HTTP 304", "unconditional"} {
			if !strings.Contains(apiErr.Message, want) {
				t.Errorf("message %q does not contain %q", apiErr.Message, want)
			}
		}
	})

	t.Run("response without etag deletes old entry", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  int
		)
		core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			count++
			current := count
			mu.Unlock()
			switch current {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				_, _ = w.Write([]byte("one"))
			case 2:
				_, _ = w.Write([]byte("two"))
			default:
				_, _ = w.Write([]byte("three"))
			}
		})
		for i, want := range []string{"one", "two", "three"} {
			page, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
			if err != nil || string(page.Body) != want || !page.Modified {
				t.Fatalf("ReadPage() call %d = (%q, modified=%v, %v), want modified %q", i+1, page.Body, page.Modified, err, want)
			}
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if !slices.Equal(got, []string{"", `"e1"`, ""}) {
			t.Fatalf("If-None-Match = %v, want [\"\" e1 \"\"]", got)
		}
	})

	t.Run("404 deletes entry", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  int
		)
		core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			count++
			current := count
			mu.Unlock()
			switch current {
			case 1:
				w.Header().Set("ETag", `"e1"`)
				_, _ = w.Write([]byte("one"))
			case 2:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"gone"}`))
			default:
				_, _ = w.Write([]byte("fresh"))
			}
		})
		if _, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true}); err != nil {
			t.Fatalf("first ReadPage() error = %v, want nil", err)
		}
		_, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
		if kind, ok := KindOf(err); !ok || kind != NotFound {
			t.Fatalf("second ReadPage() error = %v, want not-found", err)
		}
		page, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
		if err != nil || string(page.Body) != "fresh" || !page.Modified {
			t.Fatalf("third ReadPage() = (%q, modified=%v, %v), want fresh modified body", page.Body, page.Modified, err)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if !slices.Equal(got, []string{"", `"e1"`, ""}) {
			t.Fatalf("If-None-Match = %v, want [\"\" e1 \"\"]", got)
		}
	})

	t.Run("nonconditional skips cache", func(t *testing.T) {
		var (
			mu     sync.Mutex
			ifNone []string
			count  int
		)
		core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ifNone = append(ifNone, r.Header.Get("If-None-Match"))
			count++
			current := count
			mu.Unlock()
			if r.Header.Get("If-None-Match") == `"e1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", fmt.Sprintf(`"e%d"`, current))
			_, _ = fmt.Fprintf(w, "%d", current)
		})
		if _, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true}); err != nil {
			t.Fatalf("first ReadPage() error = %v, want nil", err)
		}
		unconditional, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{})
		if err != nil || string(unconditional.Body) != "2" || !unconditional.Modified {
			t.Fatalf("unconditional ReadPage() = (%q, modified=%v, %v), want modified 2", unconditional.Body, unconditional.Modified, err)
		}
		third, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
		if err != nil || string(third.Body) != "1" || third.Modified {
			t.Fatalf("third ReadPage() = (%q, modified=%v, %v), want cached 1 from unmodified", third.Body, third.Modified, err)
		}
		mu.Lock()
		got := append([]string(nil), ifNone...)
		mu.Unlock()
		if !slices.Equal(got, []string{"", "", `"e1"`}) {
			t.Fatalf("If-None-Match = %v, want [\"\" \"\" e1]", got)
		}
	})
}

// TestReadPageRedirectFinalURLSemantics checks Link resolution uses the final
// response URL while the cache key stays scoped to the requested path.
func TestReadPageRedirectFinalURLSemantics(t *testing.T) {
	var (
		mu     sync.Mutex
		seen   []string
		ifNone []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		ifNone = append(ifNone, r.Header.Get("If-None-Match"))
		mu.Unlock()
		switch r.URL.Path {
		case "/old":
			w.Header().Set("Location", "/moved")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/moved":
			if r.Header.Get("If-None-Match") == `"moved-etag"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"moved-etag"`)
			w.Header().Set("Link", `<../moved?page=2>; rel="next"`)
			_, _ = w.Write([]byte("moved-body"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	core, err := NewCore(CoreConfig{BaseURL: server.URL, Token: "secret-token"})
	if err != nil {
		t.Fatalf("NewCore() error = %v, want nil", err)
	}

	first, err := core.ReadPage(context.Background(), "/old", nil, ReadOptions{Conditional: true})
	if err != nil {
		t.Fatalf("first ReadPage() error = %v, want nil", err)
	}
	wantNext := server.URL + "/moved?page=2"
	if !first.Modified || string(first.Body) != "moved-body" || first.Next != wantNext {
		t.Fatalf("first page = (%q, modified=%v, next=%q), want modified moved-body next %q", first.Body, first.Modified, first.Next, wantNext)
	}
	if _, ok := core.cache.get(cacheKey("secret-token", http.MethodGet, "/old", nil)); !ok {
		t.Fatal("cache entry missing under requested path key /old")
	}
	if _, ok := core.cache.get(cacheKey("secret-token", http.MethodGet, "/moved", nil)); ok {
		t.Fatal("cache entry present under redirected path key /moved, want requested path key only")
	}
	second, err := core.ReadPage(context.Background(), "/old", nil, ReadOptions{Conditional: true})
	if err != nil {
		t.Fatalf("second ReadPage() error = %v, want nil", err)
	}
	if second.Modified || string(second.Body) != "moved-body" || second.Next != wantNext {
		t.Fatalf("second page = (%q, modified=%v, next=%q), want cached moved-body next %q", second.Body, second.Modified, second.Next, wantNext)
	}
	mu.Lock()
	gotSeen := append([]string(nil), seen...)
	gotIfNone := append([]string(nil), ifNone...)
	mu.Unlock()
	if !slices.Equal(gotSeen, []string{"/old", "/moved", "/old", "/moved"}) {
		t.Fatalf("paths = %v, want [/old /moved /old /moved]", gotSeen)
	}
	if !slices.Equal(gotIfNone, []string{"", "", `"moved-etag"`, `"moved-etag"`}) {
		t.Fatalf("If-None-Match = %v, want [\"\" \"\" moved-etag moved-etag]", gotIfNone)
	}
}

// TestReadPageLinkHeaderVariants checks ReadPage parses multi-value Link
// headers with quoted case-insensitive rel tokens and resolves relative to the
// final URL, rejecting cross-origin, userinfo, and malformed Links.
func TestReadPageLinkHeaderVariants(t *testing.T) {
	t.Run("multi value relative link", func(t *testing.T) {
		var hits int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			if r.URL.Path != "/api/v3/items" {
				http.NotFound(w, r)
				return
			}
			w.Header().Add("Link", `</api/v3/old>; rel="prev"`)
			w.Header().Add("Link", `</api/v3/items?page=2#section>; REL="NEXT"`)
			_, _ = w.Write([]byte("page-one"))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{BaseURL: server.URL + "/api/v3", Token: "secret-token"})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		page, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("ReadPage() error = %v, want nil", err)
		}
		want := server.URL + "/api/v3/items?page=2"
		if page.Next != want {
			t.Fatalf("Next = %q, want %q", page.Next, want)
		}
		if hits != 1 {
			t.Fatalf("hits = %d, want 1", hits)
		}
	})

	t.Run("rejects cross origin, userinfo, and malformed link", func(t *testing.T) {
		cases := []struct {
			name   string
			link   string
			forbid string
		}{
			{name: "cross origin", link: `<https://evil.example/steal>; rel="next"`},
			{name: "userinfo", link: `<https://user:hunter2-secret@127.0.0.1/next>; rel="next"`, forbid: "hunter2-secret"},
			{name: "malformed", link: `</items/%zz?access_token=secret-token>; rel="next"`, forbid: "secret-token"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				core, _ := newReadPageTestCore(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Link", tc.link)
					_, _ = w.Write([]byte("body"))
				})
				_, err := core.ReadPage(context.Background(), "/items", nil, ReadOptions{Conditional: true})
				if err == nil {
					t.Fatal("ReadPage() error = nil, want invalid Link error")
				}
				if kind, ok := KindOf(err); !ok || kind != GitHub {
					t.Fatalf("ReadPage() error = %v, want github-error", err)
				}
				if !strings.Contains(err.Error(), "invalid Link header") {
					t.Fatalf("ReadPage() error = %q, want invalid Link header", err)
				}
				if tc.forbid != "" && strings.Contains(err.Error(), tc.forbid) {
					t.Fatalf("ReadPage() error = %q leaks %q", err, tc.forbid)
				}
			})
		}
	})
}

// TestReadPagePaginationContract prepares the external-style 100-item
// pagination, since incremental query, cursor, and 304-without-Link next-page
// compensation contracts through ReadPage.
func TestReadPagePaginationContract(t *testing.T) {
	items := func(prefix string, count int) string {
		var b strings.Builder
		b.WriteByte('[')
		for i := 0; i < count; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":"%s-%d"}`, prefix, i)
		}
		b.WriteByte(']')
		return b.String()
	}
	const pageSize = 100

	t.Run("follows absolute next with cursor and since", func(t *testing.T) {
		var (
			mu      sync.Mutex
			queries []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			queries = append(queries, r.URL.RawQuery)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("after") == "cursor-2" {
				_, _ = w.Write([]byte(items("p2", 2)))
				return
			}
			w.Header().Set("ETag", `"p1"`)
			w.Header().Set("Link", `<`+serverURL(r)+`/repos/owner/repo/issues?per_page=100&since=2026-01-01T00%3A00%3A00Z&after=cursor-2>; rel="next"`)
			_, _ = w.Write([]byte(items("p1", pageSize)))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{
			BaseURL: server.URL,
			Token:   "secret-token",
			Policy:  ExternalReadPolicy(),
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		query := url.Values{
			"per_page": {"100"},
			"since":    {"2026-01-01T00:00:00Z"},
			"after":    {"cursor-1"},
		}
		first, err := core.ReadPage(context.Background(), "/repos/owner/repo/issues", query, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("first ReadPage() error = %v, want nil", err)
		}
		if !first.Modified || first.Next == "" {
			t.Fatalf("first page = (%d bytes, modified=%v, next=%q), want next page", len(first.Body), first.Modified, first.Next)
		}
		second, err := core.ReadPage(context.Background(), first.Next, nil, ReadOptions{Conditional: true})
		if err != nil {
			t.Fatalf("second ReadPage() error = %v, want nil", err)
		}
		if !second.Modified || second.Next != "" {
			t.Fatalf("second page next = %q modified=%v, want final page", second.Next, second.Modified)
		}
		if !strings.Contains(string(second.Body), `"p2-1"`) {
			t.Fatalf("second body = %s, want page two items", second.Body)
		}
		mu.Lock()
		got := append([]string(nil), queries...)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("queries = %v, want 2 requests", got)
		}
		if !strings.Contains(got[0], "after=cursor-1") || !strings.Contains(got[0], "since=2026-01-01T00%3A00%3A00Z") {
			t.Fatalf("first query = %q, want since and after preserved", got[0])
		}
		if !strings.Contains(got[1], "after=cursor-2") || !strings.Contains(got[1], "since=2026-01-01T00%3A00%3A00Z") {
			t.Fatalf("second query = %q, want Next cursor and since", got[1])
		}
	})

	t.Run("304 without link compensates with next page probe", func(t *testing.T) {
		var (
			mu       sync.Mutex
			statuses []string
		)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			statuses = append(statuses, r.URL.Path+"?"+r.URL.RawQuery)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page") == "2" {
				if r.Header.Get("If-None-Match") == `"p2"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"p2"`)
				_, _ = w.Write([]byte(items("p2", 5)))
				return
			}
			if r.Header.Get("If-None-Match") == `"p1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"p1"`)
			_, _ = w.Write([]byte(items("p1", pageSize)))
		}))
		t.Cleanup(server.Close)
		core, err := NewCore(CoreConfig{
			BaseURL: server.URL,
			Token:   "secret-token",
			Policy:  ExternalReadPolicy(),
		})
		if err != nil {
			t.Fatalf("NewCore() error = %v, want nil", err)
		}
		query := url.Values{"per_page": {"100"}, "since": {"2026-01-01T00:00:00Z"}}
		firstRun, err := core.ReadPage(context.Background(), "/repos/owner/repo/issues", query, ReadOptions{Conditional: true})
		if err != nil || !firstRun.Modified || firstRun.Next != "" {
			t.Fatalf("first run = (%d bytes, modified=%v, next=%q, %v), want modified last page without Link", len(firstRun.Body), firstRun.Modified, firstRun.Next, err)
		}
		secondRun, err := core.ReadPage(context.Background(), "/repos/owner/repo/issues", query, ReadOptions{Conditional: true})
		if err != nil || secondRun.Modified || secondRun.Next != "" || len(secondRun.Body) != len(firstRun.Body) {
			t.Fatalf("second run = (%d bytes, modified=%v, next=%q, %v), want cached 304 page", len(secondRun.Body), secondRun.Modified, secondRun.Next, err)
		}
		nextQuery := url.Values{"per_page": {"100"}, "since": {"2026-01-01T00:00:00Z"}, "page": {"2"}}
		probe, err := core.ReadPage(context.Background(), "/repos/owner/repo/issues", nextQuery, ReadOptions{Conditional: true})
		if err != nil || !probe.Modified || probe.Next != "" || !strings.Contains(string(probe.Body), `"p2-4"`) {
			t.Fatalf("probe page = (%q, modified=%v, next=%q, %v), want page two", probe.Body, probe.Modified, probe.Next, err)
		}
		cachedProbe, err := core.ReadPage(context.Background(), "/repos/owner/repo/issues", nextQuery, ReadOptions{Conditional: true})
		if err != nil || cachedProbe.Modified || string(cachedProbe.Body) != string(probe.Body) {
			t.Fatalf("cached probe = (%d bytes, modified=%v, %v), want cached page two", len(cachedProbe.Body), cachedProbe.Modified, err)
		}
		mu.Lock()
		got := append([]string(nil), statuses...)
		mu.Unlock()
		if len(got) != 4 {
			t.Fatalf("requests = %v, want 4", got)
		}
	})
}

func serverURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
