package host_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestRedesignPage checks the temporary dashboard redesign entry on the
// running service: redirects, the embedded shell, static assets, missing paths
// and method refusals, while the legacy pages stay unchanged.
func TestRedesignPage(t *testing.T) {
	h, client := dashboardStart(t)
	noRedirect := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, tc := range []struct {
			path string
			want string
		}{
			{"/redesign", "/redesign/"},
			{"/redesign?project=example%2Fapp&view=work", "/redesign/?project=example%2Fapp&view=work"},
		} {
			response := dashboardSend(t, noRedirect, method, h.URL()+tc.path, nil)
			if response.status != http.StatusPermanentRedirect {
				t.Errorf("%s %s answered %d, want 308; body %s", method, tc.path, response.status, response.body)
			}
			if got := response.header.Get("Location"); got != tc.want {
				t.Errorf("%s %s Location = %q, want %q", method, tc.path, got, tc.want)
			}
			if method == http.MethodHead && len(response.body) != 0 {
				t.Errorf("HEAD %s returned body %q, want empty", tc.path, response.body)
			}
		}
	}

	wantPage := dashboardAsset(t, "redesign/index.html")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		url := h.URL() + "/redesign/?view=work"
		response := dashboardSend(t, client, method, url, nil)
		if response.status != http.StatusOK {
			t.Fatalf("%s /redesign/ answered %d, want 200; body %s", method, response.status, response.body)
		}
		if got, want := response.header.Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'"; got != want {
			t.Errorf("%s /redesign/ Content-Security-Policy = %q, want %q", method, got, want)
		}
		if got, want := response.header.Get("X-Content-Type-Options"), "nosniff"; got != want {
			t.Errorf("%s /redesign/ X-Content-Type-Options = %q, want %q", method, got, want)
		}
		if got, want := response.header.Get("Cache-Control"), "no-cache"; got != want {
			t.Errorf("%s /redesign/ Cache-Control = %q, want %q", method, got, want)
		}
		if got := dashboardMediaType(t, method+" /redesign/", response); got != "text/html" {
			t.Errorf("%s /redesign/ media type = %q, want text/html", method, got)
		}
		if method == http.MethodGet {
			if string(response.body) != string(wantPage) {
				t.Errorf("GET /redesign/ body does not match embedded redesign/index.html\nbody: %s", response.body)
			}
		} else if len(response.body) != 0 {
			t.Errorf("HEAD /redesign/ returned body %q, want empty", response.body)
		}
	}

	assets := []struct {
		path      string
		mediaType string
	}{
		{"/redesign/boot.js", "text/javascript"},
		{"/redesign/app.js", "text/javascript"},
		{"/redesign/style.css", "text/css"},
		{"/shared/tokens.css", "text/css"},
		{"/shared/base.css", "text/css"},
		{"/shared/i18n.js", "text/javascript"},
	}
	for _, asset := range assets {
		url := h.URL() + asset.path
		response := dashboardSend(t, client, http.MethodGet, url, nil)
		if response.status != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200; body %s", asset.path, response.status, response.body)
		}
		if got := dashboardMediaType(t, "GET "+asset.path, response); got != asset.mediaType {
			t.Errorf("GET %s media type = %q, want %q", asset.path, got, asset.mediaType)
		}
		if want := dashboardAsset(t, strings.TrimPrefix(asset.path, "/")); string(response.body) != string(want) {
			t.Errorf("GET %s body does not match the embedded asset", asset.path)
		}
	}

	legacyIndex := dashboardAsset(t, "index.html")
	for _, path := range []string{"/redesign/missing", "/redesign/missing.js", "/redesign/foo/", "/redesign/shared"} {
		response := dashboardSend(t, client, http.MethodGet, h.URL()+path, nil)
		if response.status != http.StatusNotFound {
			t.Errorf("GET %s answered %d, want 404; body %s", path, response.status, response.body)
		}
		if string(response.body) == string(legacyIndex) {
			t.Errorf("GET %s returned the legacy dashboard page", path)
		}
	}

	for _, path := range []string{"/redesign", "/redesign/"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			response := dashboardSend(t, client, method, h.URL()+path, nil)
			if response.status != http.StatusMethodNotAllowed {
				t.Errorf("%s %s answered %d, want 405; body %s", method, path, response.status, response.body)
			}
		}
	}

	legacy := dashboardSend(t, client, http.MethodGet, h.URL()+"/", nil)
	if legacy.status != http.StatusOK || string(legacy.body) != string(legacyIndex) {
		t.Errorf("GET / = %d body match %t, want legacy dashboard page", legacy.status, string(legacy.body) == string(legacyIndex))
	}
	replayPage := dashboardAsset(t, "replay/index.html")
	replay := dashboardSend(t, client, http.MethodGet, h.URL()+"/replay/", nil)
	if replay.status != http.StatusOK || string(replay.body) != string(replayPage) {
		t.Errorf("GET /replay/ = %d body match %t, want embedded replay page", replay.status, string(replay.body) == string(replayPage))
	}

	foreign := dashboardSend(t, client, http.MethodGet, h.URL()+"/redesign/", func(request *http.Request) {
		request.Host = "evil.example"
	})
	if foreign.status != http.StatusForbidden {
		t.Errorf("GET /redesign/ with Host evil.example answered %d, want 403; body %s", foreign.status, foreign.body)
	}
}
