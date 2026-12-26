package host_test

import (
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/dashboard"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
)

type dashboardResponse struct {
	status int
	header http.Header
	body   []byte
}

func dashboardSend(t *testing.T, client *http.Client, method, url string, mutate func(*http.Request)) dashboardResponse {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, url, err)
	}
	if mutate != nil {
		mutate(request)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s %s response: %v", method, url, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s %s response: %v", method, url, closeErr)
	}
	return dashboardResponse{status: response.StatusCode, header: response.Header.Clone(), body: body}
}

func dashboardMediaType(t *testing.T, url string, response dashboardResponse) string {
	t.Helper()
	raw := response.header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		t.Fatalf("%s Content-Type %q: %v", url, raw, err)
	}
	return mediaType
}

func dashboardAsset(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(dashboard.WebFS(), name)
	if err != nil {
		t.Fatalf("reading embedded web asset %q: %v", name, err)
	}
	return data
}

func dashboardStart(t *testing.T, opts ...testkit.Option) (*testkit.Harness, *http.Client) {
	t.Helper()
	h := testkit.NewHarness(t, opts...)
	h.Start()
	t.Cleanup(h.Stop)
	client := &http.Client{Timeout: 10 * time.Second}
	return h, client
}

// TestDashboardPage checks that the running service serves the four-view entry
// document at / with the page headers and no-cache caching, that the entry
// document links the icon, and that its style sheet, the icon and the bundled
// fonts are served.
func TestDashboardPage(t *testing.T) {
	h, client := dashboardStart(t)

	rootURL := h.URL() + "/"
	root := dashboardSend(t, client, http.MethodGet, rootURL, nil)
	if root.status != http.StatusOK {
		t.Fatalf("GET / answered %d, want 200; body %s", root.status, root.body)
	}
	if got, want := root.header.Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'"; got != want {
		t.Errorf("GET / Content-Security-Policy = %q, want %q", got, want)
	}
	if got, want := root.header.Get("X-Content-Type-Options"), "nosniff"; got != want {
		t.Errorf("GET / X-Content-Type-Options = %q, want %q", got, want)
	}
	if got, want := root.header.Get("Cache-Control"), "no-cache"; got != want {
		t.Errorf("GET / Cache-Control = %q, want %q", got, want)
	}
	if got := dashboardMediaType(t, "GET /", root); got != "text/html" {
		t.Errorf("GET / media type = %q, want text/html", got)
	}
	if want := dashboardAsset(t, "index.html"); string(root.body) != string(want) {
		t.Errorf("GET / body does not match embedded index.html\nbody: %s", root.body)
	}
	for _, link := range []string{
		`<link rel="icon" href="/favicon.ico">`,
		`<link rel="stylesheet" href="/redesign/style.css">`,
		`<script src="/redesign/boot.js" defer></script>`,
	} {
		if !strings.Contains(string(root.body), link) {
			t.Errorf("GET / body lacks %s", link)
		}
	}

	assets := []struct {
		path      string
		mediaType string
	}{
		{"/redesign/style.css", "text/css"},
		{"/favicon.ico", ""},
		{"/shared/fonts/atkinson-hyperlegible-next.woff2", "font/woff2"},
		{"/shared/fonts/atkinson-hyperlegible-mono.woff2", "font/woff2"},
	}
	for _, asset := range assets {
		url := h.URL() + asset.path
		response := dashboardSend(t, client, http.MethodGet, url, nil)
		if response.status != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200; body %s", asset.path, response.status, response.body)
		}
		if asset.mediaType != "" {
			if got := dashboardMediaType(t, "GET "+asset.path, response); got != asset.mediaType {
				t.Errorf("GET %s media type = %q, want %q", asset.path, got, asset.mediaType)
			}
		}
		if want := dashboardAsset(t, strings.TrimPrefix(asset.path, "/")); string(response.body) != string(want) {
			t.Errorf("GET %s body does not match the embedded asset", asset.path)
		}
	}
}

// TestDashboardWriteMethods checks that modifying methods are refused with 405
// on both the page and the data interface.
func TestDashboardWriteMethods(t *testing.T) {
	h, client := dashboardStart(t)

	methods := []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, path := range []string{"/", "/api/v1/dashboard"} {
		for _, method := range methods {
			url := h.URL() + path
			response := dashboardSend(t, client, method, url, nil)
			if response.status != http.StatusMethodNotAllowed {
				t.Errorf("%s %s answered %d, want 405; body %s", method, path, response.status, response.body)
			}
		}
	}
}

// TestReplayPage checks that GET and HEAD on /replay/ serve the embedded replay
// page with the page headers and no-cache caching, that /replay redirects to
// /replay/ preserving the query string, that the replay assets are served, and
// that other methods return 405.
func TestReplayPage(t *testing.T) {
	h, client := dashboardStart(t)
	wantPage := dashboardAsset(t, "replay/index.html")
	noRedirect := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	checkPageHeaders := func(method, path string, response dashboardResponse) {
		t.Helper()
		if got, want := response.header.Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'"; got != want {
			t.Errorf("%s %s Content-Security-Policy = %q, want %q", method, path, got, want)
		}
		if got, want := response.header.Get("X-Content-Type-Options"), "nosniff"; got != want {
			t.Errorf("%s %s X-Content-Type-Options = %q, want %q", method, path, got, want)
		}
		if got, want := response.header.Get("Cache-Control"), "no-cache"; got != want {
			t.Errorf("%s %s Cache-Control = %q, want %q", method, path, got, want)
		}
	}

	for _, path := range []string{"/replay/", "/replay/index.html"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			url := h.URL() + path
			response := dashboardSend(t, noRedirect, method, url, nil)
			if response.status != http.StatusOK {
				t.Fatalf("%s %s answered %d, want 200; body %s", method, path, response.status, response.body)
			}
			checkPageHeaders(method, path, response)
			if got := dashboardMediaType(t, method+" "+path, response); got != "text/html" {
				t.Errorf("%s %s media type = %q, want text/html", method, path, got)
			}
			if method == http.MethodGet {
				if string(response.body) != string(wantPage) {
					t.Errorf("GET %s body does not match embedded replay/index.html\nbody: %s", path, response.body)
				}
			} else if len(response.body) != 0 {
				t.Errorf("HEAD %s returned body %q, want empty", path, response.body)
			}
		}
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		path := "/replay"
		response := dashboardSend(t, noRedirect, method, h.URL()+path, nil)
		if response.status != http.StatusMovedPermanently {
			t.Fatalf("%s %s answered %d, want 301; body %s", method, path, response.status, response.body)
		}
		if got, want := response.header.Get("Location"), "/replay/"; got != want {
			t.Errorf("%s %s Location = %q, want %q", method, path, got, want)
		}
		checkPageHeaders(method, path, response)
		if method == http.MethodHead && len(response.body) != 0 {
			t.Errorf("HEAD %s returned body %q, want empty", path, response.body)
		}
	}

	queryPath := "/replay?project=example%2Fapp"
	queryResponse := dashboardSend(t, noRedirect, http.MethodGet, h.URL()+queryPath, nil)
	if queryResponse.status != http.StatusMovedPermanently {
		t.Fatalf("GET %s answered %d, want 301; body %s", queryPath, queryResponse.status, queryResponse.body)
	}
	if got, want := queryResponse.header.Get("Location"), "/replay/?project=example%2Fapp"; got != want {
		t.Errorf("GET %s Location = %q, want %q", queryPath, got, want)
	}
	checkPageHeaders(http.MethodGet, queryPath, queryResponse)

	followed := dashboardSend(t, client, http.MethodGet, h.URL()+"/replay", nil)
	if followed.status != http.StatusOK {
		t.Fatalf("GET /replay following redirects answered %d, want 200; body %s", followed.status, followed.body)
	}
	if string(followed.body) != string(wantPage) {
		t.Errorf("GET /replay following redirects body does not match embedded replay/index.html\nbody: %s", followed.body)
	}

	assets := []struct {
		path      string
		mediaType string
	}{
		{"/replay/app.js", "text/javascript"},
		{"/replay/replay.css", "text/css"},
		{"/replay/timeline.css", "text/css"},
		{"/replay/log.css", "text/css"},
	}
	for _, asset := range assets {
		url := h.URL() + asset.path
		response := dashboardSend(t, client, http.MethodGet, url, nil)
		if response.status != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200; body %s", asset.path, response.status, response.body)
		}
		if got, want := response.header.Get("Cache-Control"), "no-cache"; got != want {
			t.Errorf("GET %s Cache-Control = %q, want %q", asset.path, got, want)
		}
		if got := dashboardMediaType(t, "GET "+asset.path, response); got != asset.mediaType {
			t.Errorf("GET %s media type = %q, want %q", asset.path, got, asset.mediaType)
		}
		if want := dashboardAsset(t, strings.TrimPrefix(asset.path, "/")); string(response.body) != string(want) {
			t.Errorf("GET %s body does not match the embedded asset", asset.path)
		}
	}

	methods := []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, path := range []string{"/replay/", "/replay"} {
		for _, method := range methods {
			response := dashboardSend(t, client, method, h.URL()+path, nil)
			if response.status != http.StatusMethodNotAllowed {
				t.Errorf("%s %s answered %d, want 405; body %s", method, path, response.status, response.body)
			}
		}
	}
}

// TestDashboardUnknownAPIPath checks that an unknown API path returns a 404
// problem document instead of the web page.
func TestDashboardUnknownAPIPath(t *testing.T) {
	h, client := dashboardStart(t)

	response := dashboardSend(t, client, http.MethodGet, h.URL()+"/api/v1/no-such-path", nil)
	if response.status != http.StatusNotFound {
		t.Fatalf("GET /api/v1/no-such-path answered %d, want 404; body %s", response.status, response.body)
	}
	if got := dashboardMediaType(t, "GET /api/v1/no-such-path", response); got != "application/problem+json" {
		t.Errorf("GET /api/v1/no-such-path media type = %q, want application/problem+json", got)
	}
	var problem struct {
		Status int `json:"status"`
	}
	if err := json.Unmarshal(response.body, &problem); err != nil {
		t.Fatalf("decoding problem document %s: %v", response.body, err)
	}
	if problem.Status != http.StatusNotFound {
		t.Errorf("problem document status = %d, want 404", problem.Status)
	}
	if strings.Contains(strings.ToLower(string(response.body)), "<html") {
		t.Errorf("GET /api/v1/no-such-path returned HTML: %s", response.body)
	}
}

// TestDashboardForeignHost checks that a request with a foreign Host header is
// refused with 403 on both the page and the data interface.
func TestDashboardForeignHost(t *testing.T) {
	h, client := dashboardStart(t)

	for _, path := range []string{"/", "/redesign/boot.js", "/replay/", "/replay", "/api/v1/dashboard"} {
		response := dashboardSend(t, client, http.MethodGet, h.URL()+path, func(request *http.Request) {
			request.Host = "evil.example"
		})
		if response.status != http.StatusForbidden {
			t.Errorf("GET %s with Host evil.example answered %d, want 403; body %s", path, response.status, response.body)
		}
	}
}

// TestDashboardDataAPI checks that the data interface answers without a
// session header with no-store caching and is not exposed as a tool or in the
// OpenAPI document.
func TestDashboardDataAPI(t *testing.T) {
	h, client := dashboardStart(t)

	response := dashboardSend(t, client, http.MethodGet, h.URL()+"/api/v1/dashboard", nil)
	if response.status != http.StatusOK {
		t.Fatalf("GET /api/v1/dashboard answered %d, want 200; body %s", response.status, response.body)
	}
	if got, want := response.header.Get("Cache-Control"), "no-store"; got != want {
		t.Errorf("GET /api/v1/dashboard Cache-Control = %q, want %q", got, want)
	}
	if got := dashboardMediaType(t, "GET /api/v1/dashboard", response); got != "application/json" {
		t.Errorf("GET /api/v1/dashboard media type = %q, want application/json", got)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(response.body, &data); err != nil {
		t.Fatalf("decoding dashboard data %s: %v", response.body, err)
	}

	for _, tool := range dashboardMCPTools(t, h.URL()) {
		if strings.Contains(strings.ToLower(tool), "dashboard") {
			t.Errorf("MCP tools/list exposes dashboard tool %q", tool)
		}
	}

	openAPI := dashboardSend(t, client, http.MethodGet, h.URL()+"/openapi.json", nil)
	if openAPI.status != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200; body %s", openAPI.status, openAPI.body)
	}
	if strings.Contains(strings.ToLower(string(openAPI.body)), "dashboard") {
		t.Errorf("GET /openapi.json mentions dashboard: %s", openAPI.body)
	}
}

func dashboardMCPTools(t *testing.T, baseURL string) []string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatalf("building tools/list request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2025-11-25")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("posting tools/list: %v", err)
	}
	raw, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading tools/list response: %v", readErr)
	}
	if closeErr != nil {
		t.Errorf("closing tools/list response: %v", closeErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tools/list answered %d, want 200; body %s", response.StatusCode, raw)
	}
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decoding tools/list response %s: %v", raw, err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		t.Fatalf("tools/list returned error %s", envelope.Error)
	}
	names := make([]string, 0, len(envelope.Result.Tools))
	for _, tool := range envelope.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// TestDashboardModuleSubsets checks that services assembled up to ledger or
// reconcile still start without the dashboard and webui modules, and that the
// page headers are not installed when webui is absent.
func TestDashboardModuleSubsets(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  string
	}{
		{"ledger", ledger.ModuleName},
		{"reconcile", reconcile.ModuleName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, client := dashboardStart(t, testkit.UpTo(tc.cut))
			response := dashboardSend(t, client, http.MethodGet, h.URL()+"/health", nil)
			if response.status != http.StatusOK {
				t.Fatalf("GET /health answered %d, want 200; body %s", response.status, response.body)
			}
			root := dashboardSend(t, client, http.MethodGet, h.URL()+"/", nil)
			if root.status != http.StatusNotFound {
				t.Fatalf("GET / answered %d, want 404; body %s", root.status, root.body)
			}
			if got := root.header.Get("Content-Security-Policy"); got != "" {
				t.Errorf("GET / Content-Security-Policy = %q, want no header", got)
			}
			if got := root.header.Get("X-Content-Type-Options"); got != "" {
				t.Errorf("GET / X-Content-Type-Options = %q, want no header", got)
			}
			replay := dashboardSend(t, client, http.MethodGet, h.URL()+"/replay/", nil)
			if replay.status != http.StatusNotFound {
				t.Fatalf("GET /replay/ answered %d, want 404; body %s", replay.status, replay.body)
			}
		})
	}
}
