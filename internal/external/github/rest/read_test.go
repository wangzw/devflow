package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
