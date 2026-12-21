package host_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
)

func statsHostHarness(t *testing.T) (*testkit.Harness, *http.Client) {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	t.Cleanup(h.Stop)
	return h, &http.Client{Timeout: 10 * time.Second}
}

// TestStatsHostEndpoints checks that the fully assembled service serves the
// stats and origins reports without a session header.
func TestStatsHostEndpoints(t *testing.T) {
	const project = "example/stats-host"
	h, client := statsHostHarness(t)
	h.Register(project)

	for _, tc := range []struct {
		name string
		path string
	}{
		{"stats", "/api/v1/stats?project=" + url.QueryEscape(project)},
		{"origins", "/api/v1/stats/origins?project=" + url.QueryEscape(project)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requestURL := h.URL() + tc.path
			response := dashboardSend(t, client, http.MethodGet, requestURL, nil)
			if response.status != http.StatusOK {
				t.Fatalf("GET %s answered %d, want 200; body %s", tc.path, response.status, response.body)
			}
			if got, want := response.header.Get("Cache-Control"), "no-store"; got != want {
				t.Errorf("GET %s Cache-Control = %q, want %q", tc.path, got, want)
			}
			if got := dashboardMediaType(t, "GET "+tc.path, response); got != "application/json" {
				t.Errorf("GET %s media type = %q, want application/json", tc.path, got)
			}
			var report struct {
				Project string `json:"project"`
				From    string `json:"from"`
				To      string `json:"to"`
			}
			if err := json.Unmarshal(response.body, &report); err != nil {
				t.Fatalf("decoding GET %s response %s: %v", tc.path, response.body, err)
			}
			if report.Project != project {
				t.Errorf("GET %s project = %q, want %q", tc.path, report.Project, project)
			}
			for _, date := range []struct {
				name  string
				value string
			}{{"from", report.From}, {"to", report.To}} {
				if _, err := time.Parse("2006-01-02", date.value); err != nil {
					t.Errorf("GET %s %s = %q, want YYYY-MM-DD: %v", tc.path, date.name, date.value, err)
				}
			}
		})
	}
}

// TestStatsHostTools checks that neither stats nor defect origins are exported
// as MCP tools.
func TestStatsHostTools(t *testing.T) {
	h, _ := statsHostHarness(t)

	tools := dashboardMCPTools(t, h.URL())
	if len(tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	for _, tool := range tools {
		// train.status is a merge-train tool whose name contains "stat".
		if tool == "train.status" {
			continue
		}
		lower := strings.ToLower(tool)
		for _, forbidden := range []string{"stat", "origin", "defect"} {
			if strings.Contains(lower, forbidden) {
				t.Errorf("MCP tools/list exposes %q as %q", forbidden, tool)
			}
		}
	}
}

// TestStatsHostOpenAPI checks that the stats routes and operations stay out of /openapi.json.
func TestStatsHostOpenAPI(t *testing.T) {
	h, client := statsHostHarness(t)
	response := dashboardSend(t, client, http.MethodGet, h.URL()+"/openapi.json", nil)
	if response.status != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200; body %s", response.status, response.body)
	}
	openAPI := strings.ToLower(string(response.body))
	for _, forbidden := range []string{"/api/v1/stats", "/api/v1/stats/origins", "stats", "origins"} {
		if strings.Contains(openAPI, forbidden) {
			t.Errorf("GET /openapi.json mentions %q: %s", forbidden, response.body)
		}
	}
}

// TestStatsHostUpToReconcile checks that a service assembled only up to
// reconcile still starts without the stats module.
func TestStatsHostUpToReconcile(t *testing.T) {
	h := testkit.NewHarness(t, testkit.UpTo(reconcile.ModuleName), testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	t.Cleanup(h.Stop)
	client := &http.Client{Timeout: 10 * time.Second}

	response := dashboardSend(t, client, http.MethodGet, h.URL()+"/health", nil)
	if response.status != http.StatusOK {
		t.Fatalf("GET /health answered %d, want 200; body %s", response.status, response.body)
	}
}
