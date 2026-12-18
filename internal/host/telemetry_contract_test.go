package host_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

func telemetryContractHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	t.Cleanup(h.Stop)
	return h
}

func telemetryContractSend(t *testing.T, client *http.Client, method, url string, headers map[string]string, body []byte) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, reader)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, url, err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s %s response: %v", method, url, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s %s response: %v", method, url, closeErr)
	}
	return resp.StatusCode, resp.Header.Clone(), raw
}

func telemetryContractMCPTools(t *testing.T, baseURL string) []string {
	t.Helper()
	status, _, body := telemetryContractSend(t, &http.Client{Timeout: 10 * time.Second}, http.MethodPost,
		baseURL+"/mcp", map[string]string{
			"Content-Type":         "application/json",
			"Accept":               "application/json, text/event-stream",
			"MCP-Protocol-Version": "2025-11-25",
		}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if status != http.StatusOK {
		t.Fatalf("tools/list answered %d, want 200; body %s", status, body)
	}
	var envelope struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decoding tools/list response %s: %v", body, err)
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

func telemetryEndpointChains(t *testing.T, dataDir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, "logs", "devflow.log"))
	if err != nil {
		t.Fatalf("read service log: %v", err)
	}
	chains := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		message, _ := record["msg"].(string)
		if !strings.Contains(message, "chain is assembled") {
			continue
		}
		endpoint, _ := record["endpoint"].(string)
		chain, _ := record["chain"].(string)
		if endpoint != "" && chain != "" {
			chains[endpoint] = chain
		}
	}
	return chains
}

// TestTelemetryHostContract checks the OTLP endpoint's host contract: only
// POST is accepted, the session middleware is absent from the otel endpoint,
// the routes stay out of OpenAPI and MCP, and they do not disturb the other
// endpoint routes.
func TestTelemetryHostContract(t *testing.T) {
	h := telemetryContractHarness(t)
	client := &http.Client{Timeout: 10 * time.Second}

	for _, path := range []string{"/otel/v1/logs", "/otel/v1/metrics"} {
		status, _, body := telemetryContractSend(t, client, http.MethodGet, h.URL()+path, nil, nil)
		if status != http.StatusMethodNotAllowed {
			t.Errorf("GET %s answered %d, want 405; body %s", path, status, body)
		}
	}

	status, _, body := telemetryContractSend(t, client, http.MethodGet, h.URL()+"/openapi.json", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200; body %s", status, body)
	}
	openAPI := strings.ToLower(string(body))
	for _, forbidden := range []string{"/otel/v1/logs", "/otel/v1/metrics", "telemetry"} {
		if strings.Contains(openAPI, forbidden) {
			t.Errorf("GET /openapi.json mentions %q: %s", forbidden, body)
		}
	}

	for _, tool := range telemetryContractMCPTools(t, h.URL()) {
		lower := strings.ToLower(tool)
		if strings.Contains(lower, "otel") || strings.Contains(lower, "telemetry") {
			t.Errorf("MCP tools/list exposes telemetry tool %q", tool)
		}
	}

	var chains map[string]string
	h.WaitFor("endpoint middleware chains logged", func() bool {
		chains = telemetryEndpointChains(t, h.DataDir())
		return chains["api"] != "" && chains["otel"] != ""
	})
	if strings.Contains(chains["otel"], "session") {
		t.Errorf("otel endpoint chain %q includes the session middleware", chains["otel"])
	}
	if !strings.Contains(chains["api"], "session") {
		t.Errorf("api endpoint chain %q lacks the session middleware", chains["api"])
	}

	for _, path := range []string{"/otel/v1/logs", "/otel/v1/metrics"} {
		postStatus, _, postBody := telemetryContractSend(t, client, http.MethodPost, h.URL()+path,
			map[string]string{"Content-Type": "application/json"}, []byte("{}"))
		if postStatus != http.StatusUnsupportedMediaType {
			t.Errorf("POST %s with wrong content type answered %d, want 415; body %s", path, postStatus, postBody)
		}
	}
	status, _, body = telemetryContractSend(t, client, http.MethodGet, h.URL()+"/", nil, nil)
	if status != http.StatusOK {
		t.Errorf("GET / after telemetry routes registered answered %d, want 200; body %s", status, body)
	}
}
