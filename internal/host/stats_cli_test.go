package host_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/stats"
)

type cliStatsTestRequest struct {
	Method   string
	Path     string
	RawQuery string
	Body     []byte
	Header   http.Header
}

func cliStatsTestServer(t *testing.T, status int, contentType string, reply []byte, requests chan<- cliStatsTestRequest, hits *atomic.Int64) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if hits != nil {
			hits.Add(1)
		}
		if requests != nil {
			select {
			case requests <- cliStatsTestRequest{
				Method:   r.Method,
				Path:     r.URL.Path,
				RawQuery: r.URL.RawQuery,
				Body:     body,
				Header:   r.Header.Clone(),
			}:
			default:
			}
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write(reply)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func cliStatsTestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal test value: %v", err)
	}
	return data
}

func cliStatsTestReport() stats.Report {
	issue := "example/app#42"
	return stats.Report{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []stats.UnitRow{{
			Item: stats.ItemView{
				ID:     15,
				Kind:   ledger.KindUnit,
				Title:  "Fix report",
				Issue:  &issue,
				Status: "Landed",
			},
			Ended:   "landed",
			EndedAt: time.Date(2026, 12, 5, 14, 30, 15, 0, time.UTC),
		}},
		Summary: stats.Summary{Counts: stats.SummaryCounts{Landed: 1}},
		Sessions: []stats.SessionRow{{
			Session: "sess-a",
			Tokens: stats.SessionTokens{
				Total:    stats.TokenGroup{Input: 10, Output: 5, CacheRead: 2, CacheCreation: 1, Total: 18},
				Overhead: stats.TokenGroup{Input: 10, Output: 5, CacheRead: 2, CacheCreation: 1, Total: 18},
			},
			Requests: 2,
		}},
	}
}

func cliStatsTestOriginsReport() stats.OriginsReport {
	reason := "no origin recorded"
	return stats.OriginsReport{
		Project: "example/app",
		From:    "2026-12-01",
		To:      "2026-12-07",
		Units: []stats.OriginRow{{
			Item: stats.ItemView{
				ID:     16,
				Kind:   ledger.KindUnit,
				Title:  "Fix defect",
				Status: "Landed",
			},
			Issue: stats.IssueView{
				Number:    275,
				Title:     "Fix defect",
				CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
			},
			LandedAt:     time.Date(2026, 12, 5, 14, 30, 15, 0, time.UTC),
			IntroducedBy: stats.IntroducedBy{State: "unknown", Unknown: &reason},
			Trace:        stats.Trace{State: "pending", Detail: "not traced yet"},
			Status:       "none",
		}},
	}
}

func cliStatsTestDecodeReport(t *testing.T, body []byte) stats.Report {
	t.Helper()
	var report stats.Report
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("decode stats report: %v", err)
	}
	return report
}

func cliStatsTestDecodeOriginsReport(t *testing.T, body []byte) stats.OriginsReport {
	t.Helper()
	var report stats.OriginsReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("decode origins report: %v", err)
	}
	return report
}

func cliStatsTestProblem(t *testing.T, status int, problemType, detail string) []byte {
	t.Helper()
	return cliStatsTestJSON(t, map[string]any{
		"type":   problemType,
		"title":  "request failed",
		"status": status,
		"detail": detail,
	})
}

func cliStatsTestUnusedAddress(t *testing.T) string {
	t.Helper()
	for attempt := 0; attempt < 5; attempt++ {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen for unused address: %v", err)
		}
		address := listener.Addr().String()
		if closeErr := listener.Close(); closeErr != nil {
			t.Fatalf("close unused listener: %v", closeErr)
		}
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			return address
		}
		_ = conn.Close()
	}
	t.Fatal("could not find an unused address")
	return ""
}

type cliStatsOutputCase struct {
	name  string
	args  []string
	reply []byte
	want  string
}

func cliStatsTestConfigWithDataDir(t *testing.T, address string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	rules := cliTestRules(t, dir)
	content := fmt.Sprintf("host:\n  data-dir: %s\nreconcile:\n  rules: %s\nhttp:\n  listeners:\n    main: {address: %s, write-timeout: 5m, drain-timeout: 10s}\n",
		strconv.Quote(dataDir), strconv.Quote(rules), strconv.Quote(address))
	return cliTestWriteFile(t, filepath.Join(dir, "config.yaml"), content), dataDir
}

// TestStatsCLIParameterValidation checks local argument and configuration errors exit 2 without contacting the service.
func TestStatsCLIParameterValidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DEVFLOW_PROJECT", "env/project")
	t.Setenv("DEVFLOW_FORMAT", "json")
	t.Setenv("DEVFLOW_TABLE", "summary")
	t.Setenv("DEVFLOW_FROM", "2020-01-01")
	t.Setenv("DEVFLOW_TO", "2020-01-02")
	t.Setenv("DEVFLOW_CONFIG", filepath.Join(home, "env-config.yaml"))
	t.Setenv("PROJECT", "env/project")
	t.Setenv("FORMAT", "json")

	hits := &atomic.Int64{}
	address := cliStatsTestServer(t, http.StatusOK, "application/json", cliStatsTestJSON(t, cliStatsTestReport()), nil, hits)
	cfg := cliTestConfigForAddress(t, address)
	invalidCfg := cliTestInvalidListenerConfig(t)
	missingCfg := filepath.Join(t.TempDir(), "missing.yaml")
	defaultCfg := filepath.Join(home, ".config", "devflow", "config.yaml")

	cases := []struct {
		name  string
		args  []string
		wants []string
	}{
		{"stats missing project", []string{"stats", "--config", cfg}, []string{"--project", `""`}},
		{"origins missing project", []string{"stats", "origins", "--config", cfg}, []string{"--project", `""`}},
		{"stats empty project equals", []string{"stats", "--project=", "--config", cfg}, []string{"--project", `""`}},
		{"stats empty project separate", []string{"stats", "--project", "", "--config", cfg}, []string{"--project", `""`}},
		{"origins empty project", []string{"stats", "origins", "--project=", "--config", cfg}, []string{"--project", `""`}},
		{"stats invalid format", []string{"stats", "--project", "example/app", "--format", "xml", "--config", cfg}, []string{"--format", "xml"}},
		{"stats empty format", []string{"stats", "--project", "example/app", "--format=", "--config", cfg}, []string{"--format", `""`}},
		{"origins invalid format", []string{"stats", "origins", "--project", "example/app", "--format", "yaml", "--config", cfg}, []string{"--format", "yaml"}},
		{"origins empty format", []string{"stats", "origins", "--project", "example/app", "--format=", "--config", cfg}, []string{"--format", `""`}},
		{"stats default format with table", []string{"stats", "--project", "example/app", "--table", "summary", "--config", cfg}, []string{"--table", "only", "csv", "stats", "summary"}},
		{"stats table format with table", []string{"stats", "--project", "example/app", "--format", "table", "--table", "units", "--config", cfg}, []string{"--table", "only", "csv", "stats", "units"}},
		{"stats json format with table", []string{"stats", "--project", "example/app", "--format", "json", "--table", "units", "--config", cfg}, []string{"--table", "only", "csv", "stats", "units"}},
		{"origins table", []string{"stats", "origins", "--project", "example/app", "--table", "units", "--config", cfg}, []string{"--table", "only", "csv", "stats", "units"}},
		{"origins table with csv", []string{"stats", "origins", "--project", "example/app", "--format", "csv", "--table", "units", "--config", cfg}, []string{"--table", "only", "csv", "stats", "units"}},
		{"origins empty table", []string{"stats", "origins", "--project", "example/app", "--table=", "--config", cfg}, []string{"--table", "only", "csv", "stats", `""`}},
		{"stats invalid table", []string{"stats", "--project", "example/app", "--format", "csv", "--table", "bogus", "--config", cfg}, []string{"--table", "bogus"}},
		{"stats empty table", []string{"stats", "--project", "example/app", "--format", "csv", "--table=", "--config", cfg}, []string{"--table", `""`}},
		{"stats invalid from calendar", []string{"stats", "--project", "example/app", "--from", "2026-02-30", "--config", cfg}, []string{"--from", "2026-02-30"}},
		{"stats invalid from syntax", []string{"stats", "--project", "example/app", "--from", "2026-1-2", "--config", cfg}, []string{"--from", "2026-1-2"}},
		{"stats invalid to", []string{"stats", "--project", "example/app", "--to", "2026-13-01", "--config", cfg}, []string{"--to", "2026-13-01"}},
		{"stats empty from equals", []string{"stats", "--project", "example/app", "--from=", "--config", cfg}, []string{"--from", `""`}},
		{"stats empty from separate", []string{"stats", "--project", "example/app", "--from", "", "--config", cfg}, []string{"--from", `""`}},
		{"stats empty to", []string{"stats", "--project", "example/app", "--to=", "--config", cfg}, []string{"--to", `""`}},
		{"origins invalid date", []string{"stats", "origins", "--project", "example/app", "--from", "2026/12/01", "--config", cfg}, []string{"--from", "2026/12/01"}},
		{"origins empty to", []string{"stats", "origins", "--project", "example/app", "--to", "", "--config", cfg}, []string{"--to", `""`}},
		{"stats empty config equals", []string{"stats", "--project", "example/app", "--config="}, []string{"--config", `""`}},
		{"stats empty config separate", []string{"stats", "--project", "example/app", "--config", ""}, []string{"--config", `""`}},
		{"origins empty config", []string{"stats", "origins", "--project", "example/app", "--config="}, []string{"--config", `""`}},
		{"stats invalid config", []string{"stats", "--project", "example/app", "--config", invalidCfg}, []string{"--config", "127.0.0.1:0", "port must be an integer from 1 to 65535"}},
		{"origins invalid config", []string{"stats", "origins", "--project", "example/app", "--config", invalidCfg}, []string{"--config", "127.0.0.1:0"}},
		{"stats missing config", []string{"stats", "--project", "example/app", "--config", missingCfg}, []string{"--config", missingCfg, "does not exist"}},
		{"stats default config path", []string{"stats", "--project", "example/app"}, []string{"--config", defaultCfg}},
		{"stats extra positional", []string{"stats", "--project", "example/app", "extra", "--config", cfg}, []string{"devflow stats", "positional", "extra"}},
		{"origins extra positional", []string{"stats", "origins", "--project", "example/app", "extra", "--config", cfg}, []string{"devflow stats origins", "positional", "extra"}},
		{"stats extra positional after double dash", []string{"stats", "--project", "example/app", "--config", cfg, "--", "origins"}, []string{"devflow stats", "positional", `"origins"`}},
		{"origins extra positional after double dash", []string{"stats", "origins", "--project", "example/app", "--config", cfg, "--", "extra"}, []string{"devflow stats origins", "positional", `"extra"`}},
		{"stats unknown flag", []string{"stats", "--project", "example/app", "--nonesuch", "--config", cfg}, []string{"invalid command-line arguments", "--nonesuch"}},
		{"stats unknown flag equals", []string{"stats", "--project", "example/app", "--nonesuch=1", "--config", cfg}, []string{"invalid command-line arguments", "--nonesuch"}},
		{"origins unknown flag", []string{"stats", "origins", "--project", "example/app", "--nonesuch", "--config", cfg}, []string{"invalid command-line arguments", "--nonesuch"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			result := cliRun(tc.args...)
			cliTestAssertError(t, result, 2, tc.wants...)
			if got := hits.Load(); got != before {
				t.Errorf("stub service received %d request(s), want none", got-before)
			}
		})
	}
}

// TestStatsCLIArgumentErrorBoundaries checks that real command lines keep missing-value, unknown-flag, table-misuse and syntax diagnostics.
func TestStatsCLIArgumentErrorBoundaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	hits := &atomic.Int64{}
	cliStatsTestServer(t, http.StatusOK, "application/json", cliStatsTestJSON(t, cliStatsTestReport()), nil, hits)

	cases := []struct {
		name     string
		args     []string
		wants    []string
		notWants []string
	}{
		{
			name:     "missing value wins over extra positional",
			args:     []string{"stats", "--project", "example/app", "extra", "--to"},
			wants:    []string{"--to", "flag needs an argument"},
			notWants: []string{"takes no positional arguments"},
		},
		{
			name:     "unknown flag before table wins",
			args:     []string{"stats", "origins", "--nonesuch", "--table", "units"},
			wants:    []string{"invalid command-line arguments", "--nonesuch"},
			notWants: []string{"--table is only allowed"},
		},
		{
			name:     "table before unknown flag stays table misuse",
			args:     []string{"stats", "origins", "--table", "units", "--nonesuch"},
			wants:    []string{"--table is only allowed", "csv", "units"},
			notWants: []string{"--nonesuch"},
		},
		{
			name:     "bad flag syntax wins over extra positional",
			args:     []string{"stats", "--project", "example/app", "extra", "---bad"},
			wants:    []string{"bad flag syntax", "---bad"},
			notWants: []string{"takes no positional arguments"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			result := cliRun(tc.args...)
			cliTestAssertError(t, result, 2, tc.wants...)
			for _, unwanted := range tc.notWants {
				if strings.Contains(result.stderr, unwanted) {
					t.Errorf("stderr = %q, want it not to contain %q", result.stderr, unwanted)
				}
			}
			if got := hits.Load(); got != before {
				t.Errorf("stub service received %d request(s), want none", got-before)
			}
		})
	}
}

// TestStatsCLIEnvironmentVariablesAreIgnored checks that defaults and omitted
// dates come only from flags when DEVFLOW_* variables are set.
func TestStatsCLIEnvironmentVariablesAreIgnored(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DEVFLOW_PROJECT", "env/project")
	t.Setenv("DEVFLOW_FORMAT", "json")
	t.Setenv("DEVFLOW_TABLE", "summary")
	t.Setenv("DEVFLOW_FROM", "2020-01-01")
	t.Setenv("DEVFLOW_TO", "2020-01-02")
	t.Setenv("DEVFLOW_CONFIG", filepath.Join(t.TempDir(), "env-config.yaml"))

	render := func(t *testing.T, fn func(io.Writer) error) string {
		t.Helper()
		var buf bytes.Buffer
		if err := fn(&buf); err != nil {
			t.Fatalf("direct render: %v", err)
		}
		return buf.String()
	}
	reportJSON := cliStatsTestJSON(t, cliStatsTestReport())
	originsJSON := cliStatsTestJSON(t, cliStatsTestOriginsReport())
	cases := []struct {
		name  string
		args  []string
		reply []byte
		want  string
	}{
		{
			name:  "stats default format and dates",
			args:  []string{"stats", "--project", "example/app"},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderTable(w, cliStatsTestDecodeReport(t, reportJSON))
			}),
		},
		{
			name:  "stats csv default table",
			args:  []string{"stats", "--project", "example/app", "--format", "csv"},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderCSV(w, cliStatsTestDecodeReport(t, reportJSON), "units")
			}),
		},
		{
			name:  "origins default format and dates",
			args:  []string{"stats", "origins", "--project", "example/app"},
			reply: originsJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderOriginsTable(w, cliStatsTestDecodeOriginsReport(t, originsJSON))
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan cliStatsTestRequest, 1)
			address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, requests, nil)
			cfg := cliTestConfigForAddress(t, address)
			args := append(append([]string{}, tc.args...), "--config", cfg)
			result := cliRun(args...)
			if result.code != 0 {
				t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
			}
			if result.stderr != "" {
				t.Errorf("stderr = %q, want empty", result.stderr)
			}
			if result.stdout != tc.want {
				t.Errorf("stdout = %q, want %q", result.stdout, tc.want)
			}
			select {
			case req := <-requests:
				want := url.Values{"project": {"example/app"}}.Encode()
				if req.RawQuery != want {
					t.Errorf("raw query = %q, want %q without environment dates", req.RawQuery, want)
				}
			default:
				t.Fatal("stub service received no request")
			}
		})
	}
}

// TestStatsCLIRequestForwarding checks method, path, query encoding, omitted dates, and project names for both commands.
func TestStatsCLIRequestForwarding(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	statsReply := cliStatsTestJSON(t, cliStatsTestReport())
	originsReply := cliStatsTestJSON(t, cliStatsTestOriginsReport())
	cases := []struct {
		name       string
		args       []string
		reply      []byte
		project    string
		from, to   string
		wantPath   string
		wantOutput string
	}{
		{
			name:       "stats no dates",
			args:       []string{"stats", "--project", "example/app", "--format", "json"},
			reply:      statsReply,
			project:    "example/app",
			wantPath:   "/api/v1/stats",
			wantOutput: string(statsReply),
		},
		{
			name:       "stats encoded project and dates",
			args:       []string{"stats", "--project", "owner/my repo & more", "--from", "2026-12-01", "--to", "2026-12-07", "--format", "json"},
			reply:      statsReply,
			project:    "owner/my repo & more",
			from:       "2026-12-01",
			to:         "2026-12-07",
			wantPath:   "/api/v1/stats",
			wantOutput: string(statsReply),
		},
		{
			name:       "stats from only",
			args:       []string{"stats", "--project", "example/app", "--from", "2026-12-01", "--format", "json"},
			reply:      statsReply,
			project:    "example/app",
			from:       "2026-12-01",
			wantPath:   "/api/v1/stats",
			wantOutput: string(statsReply),
		},
		{
			name:       "stats to only",
			args:       []string{"stats", "--project", "example/app", "--to", "2026-12-07", "--format", "json"},
			reply:      statsReply,
			project:    "example/app",
			to:         "2026-12-07",
			wantPath:   "/api/v1/stats",
			wantOutput: string(statsReply),
		},
		{
			name:       "stats project named origins",
			args:       []string{"stats", "--project", "origins", "--format", "json"},
			reply:      statsReply,
			project:    "origins",
			wantPath:   "/api/v1/stats",
			wantOutput: string(statsReply),
		},
		{
			name:       "origins encoded project and dates",
			args:       []string{"stats", "origins", "--project", "owner/my repo & more", "--from", "2026-12-01", "--to", "2026-12-07", "--format", "json"},
			reply:      originsReply,
			project:    "owner/my repo & more",
			from:       "2026-12-01",
			to:         "2026-12-07",
			wantPath:   "/api/v1/stats/origins",
			wantOutput: string(originsReply),
		},
		{
			name:       "origins no dates",
			args:       []string{"stats", "origins", "--project", "example/app", "--format", "json"},
			reply:      originsReply,
			project:    "example/app",
			wantPath:   "/api/v1/stats/origins",
			wantOutput: string(originsReply),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan cliStatsTestRequest, 1)
			address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, requests, nil)
			cfg := cliTestConfigForAddress(t, address)
			args := append(append([]string{}, tc.args...), "--config", cfg)
			result := cliRun(args...)
			if result.code != 0 {
				t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
			}
			if result.stderr != "" {
				t.Errorf("stderr = %q, want empty", result.stderr)
			}
			if result.stdout != tc.wantOutput {
				t.Errorf("stdout = %q, want exact reply %q", result.stdout, tc.wantOutput)
			}
			select {
			case req := <-requests:
				if req.Method != http.MethodGet {
					t.Errorf("method = %q, want GET", req.Method)
				}
				if req.Path != tc.wantPath {
					t.Errorf("path = %q, want %q", req.Path, tc.wantPath)
				}
				if len(req.Body) != 0 {
					t.Errorf("request body = %q, want empty", req.Body)
				}
				query := url.Values{"project": {tc.project}}
				if tc.from != "" {
					query.Set("from", tc.from)
				}
				if tc.to != "" {
					query.Set("to", tc.to)
				}
				if req.RawQuery != query.Encode() {
					t.Errorf("raw query = %q, want %q", req.RawQuery, query.Encode())
				}
			default:
				t.Fatal("stub service received no request")
			}
		})
	}
}

// TestStatsCLIOutputFormats checks default formats, raw JSON output, and table and CSV rendering for both commands.
func TestStatsCLIOutputFormats(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	report := cliStatsTestReport()
	reportJSON := cliStatsTestJSON(t, report)
	originsReport := cliStatsTestOriginsReport()
	originsJSON := cliStatsTestJSON(t, originsReport)
	rawStatsJSON := `{"sessions":[],"summary":{},"units":[],"to":"2026-12-07","from":"2026-12-01","project":  "example/app"}`
	rawOriginsJSON := `{"units":[],"to":"2026-12-07","from":"2026-12-01","project":  "example/app"}`

	render := func(t *testing.T, fn func(io.Writer) error) string {
		t.Helper()
		var buf bytes.Buffer
		if err := fn(&buf); err != nil {
			t.Fatalf("direct render: %v", err)
		}
		return buf.String()
	}

	statsCases := []cliStatsOutputCase{
		{
			name:  "default format is table",
			args:  []string{"stats", "--project", "example/app"},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderTable(w, cliStatsTestDecodeReport(t, reportJSON))
			}),
		},
		{
			name:  "explicit table format",
			args:  []string{"stats", "--project", "example/app", "--format", "table"},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderTable(w, cliStatsTestDecodeReport(t, reportJSON))
			}),
		},
		{
			name:  "json output is raw reply",
			args:  []string{"stats", "--project", "example/app", "--format", "json"},
			reply: []byte(rawStatsJSON),
			want:  rawStatsJSON,
		},
		{
			name:  "csv default table is units",
			args:  []string{"stats", "--project", "example/app", "--format", "csv"},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderCSV(w, cliStatsTestDecodeReport(t, reportJSON), "units")
			}),
		},
	}
	for _, table := range []string{"units", "summary", "sessions"} {
		statsCases = append(statsCases, cliStatsOutputCase{
			name:  "csv table " + table,
			args:  []string{"stats", "--project", "example/app", "--format", "csv", "--table", table},
			reply: reportJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderCSV(w, cliStatsTestDecodeReport(t, reportJSON), table)
			}),
		})
	}
	originsCases := []cliStatsOutputCase{
		{
			name:  "origins default format is table",
			args:  []string{"stats", "origins", "--project", "example/app"},
			reply: originsJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderOriginsTable(w, cliStatsTestDecodeOriginsReport(t, originsJSON))
			}),
		},
		{
			name:  "origins explicit table format",
			args:  []string{"stats", "origins", "--project", "example/app", "--format", "table"},
			reply: originsJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderOriginsTable(w, cliStatsTestDecodeOriginsReport(t, originsJSON))
			}),
		},
		{
			name:  "origins json output is raw reply",
			args:  []string{"stats", "origins", "--project", "example/app", "--format", "json"},
			reply: []byte(rawOriginsJSON),
			want:  rawOriginsJSON,
		},
		{
			name:  "origins csv output",
			args:  []string{"stats", "origins", "--project", "example/app", "--format", "csv"},
			reply: originsJSON,
			want: render(t, func(w io.Writer) error {
				return stats.RenderOriginsCSV(w, cliStatsTestDecodeOriginsReport(t, originsJSON))
			}),
		},
	}

	runCases := func(t *testing.T, cases []cliStatsOutputCase) {
		t.Helper()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, nil, nil)
				cfg := cliTestConfigForAddress(t, address)
				args := append(append([]string{}, tc.args...), "--config", cfg)
				result := cliRun(args...)
				if result.code != 0 {
					t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
				}
				if result.stderr != "" {
					t.Errorf("stderr = %q, want empty", result.stderr)
				}
				if result.stdout != tc.want {
					t.Errorf("stdout = %q, want %q", result.stdout, tc.want)
				}
			})
		}
	}
	t.Run("stats", func(t *testing.T) { runCases(t, statsCases) })
	t.Run("origins", func(t *testing.T) { runCases(t, originsCases) })
}

// TestStatsCLIExitCodeMapping checks service problem codes, connection errors, decode failures, and write failures.
func TestStatsCLIExitCodeMapping(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	problemCases := []struct {
		name     string
		command  string
		status   int
		problem  string
		detail   string
		wantCode int
		wants    []string
	}{
		{
			name:     "stats invalid argument",
			command:  "stats",
			status:   http.StatusBadRequest,
			problem:  "urn:devflow:invalid-argument",
			detail:   "from must not be after to",
			wantCode: 2,
			wants:    []string{"from must not be after to"},
		},
		{
			name:     "origins invalid argument",
			command:  "stats origins",
			status:   http.StatusBadRequest,
			problem:  "urn:devflow:invalid-argument",
			detail:   "to is malformed",
			wantCode: 2,
			wants:    []string{"to is malformed"},
		},
		{
			name:     "stats unknown project",
			command:  "stats",
			status:   http.StatusNotFound,
			problem:  "urn:devflow:unknown-project",
			detail:   "project example/app is not registered",
			wantCode: 1,
			wants:    []string{"project example/app is not registered"},
		},
		{
			name:     "origins unknown project",
			command:  "stats origins",
			status:   http.StatusNotFound,
			problem:  "urn:devflow:unknown-project",
			detail:   "project example/app is not registered",
			wantCode: 1,
			wants:    []string{"project example/app is not registered"},
		},
		{
			name:     "stats stopping",
			command:  "stats",
			status:   http.StatusServiceUnavailable,
			problem:  "urn:devflow:stopping",
			detail:   "service is stopping",
			wantCode: 1,
			wants:    []string{"service is stopping"},
		},
		{
			name:     "origins stopping",
			command:  "stats origins",
			status:   http.StatusServiceUnavailable,
			problem:  "urn:devflow:stopping",
			detail:   "service is stopping",
			wantCode: 1,
			wants:    []string{"service is stopping"},
		},
	}
	for _, tc := range problemCases {
		t.Run(tc.name, func(t *testing.T) {
			address := cliStatsTestServer(t, tc.status, "application/problem+json",
				cliStatsTestProblem(t, tc.status, tc.problem, tc.detail), nil, nil)
			cfg := cliTestConfigForAddress(t, address)
			args := []string{tc.command, "--project", "example/app", "--config", cfg}
			if tc.command == "stats origins" {
				args = []string{"stats", "origins", "--project", "example/app", "--config", cfg}
			}
			cliTestAssertError(t, cliRun(args...), tc.wantCode, tc.wants...)
		})
	}

	t.Run("non-devflow response is runtime failure", func(t *testing.T) {
		address := cliStatsTestServer(t, http.StatusOK, "application/json", []byte("not json"), nil, nil)
		cfg := cliTestConfigForAddress(t, address)
		result := cliRun("stats", "--project", "example/app", "--config", cfg)
		cliTestAssertError(t, result, 1, "is not the devflow service")
	})

	t.Run("non-devflow json object is runtime failure", func(t *testing.T) {
		address := cliStatsTestServer(t, http.StatusOK, "application/json", []byte(`{}`), nil, nil)
		cfg := cliTestConfigForAddress(t, address)
		for _, args := range [][]string{
			{"stats", "--project", "example/app", "--format", "json", "--config", cfg},
			{"stats", "--project", "example/app", "--format", "table", "--config", cfg},
			{"stats", "origins", "--project", "example/app", "--format", "csv", "--config", cfg},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 1, address, "is not the devflow service")
		}
	})

	t.Run("undecodable stats report is runtime failure", func(t *testing.T) {
		address := cliStatsTestServer(t, http.StatusOK, "application/json", []byte(`{"project":"example/app","from":"2026-12-01","to":"2026-12-07","units":"bad"}`), nil, nil)
		cfg := cliTestConfigForAddress(t, address)
		result := cliRun("stats", "--project", "example/app", "--format", "table", "--config", cfg)
		cliTestAssertError(t, result, 1, "cannot decode stats response")
	})

	t.Run("undecodable origins report is runtime failure", func(t *testing.T) {
		address := cliStatsTestServer(t, http.StatusOK, "application/json", []byte(`{"project":"example/app","from":"2026-12-01","to":"2026-12-07","units":"bad"}`), nil, nil)
		cfg := cliTestConfigForAddress(t, address)
		result := cliRun("stats", "origins", "--project", "example/app", "--format", "csv", "--config", cfg)
		cliTestAssertError(t, result, 1, "cannot decode defect origins response")
	})

	t.Run("connection refused includes address and exits 1", func(t *testing.T) {
		address := cliStatsTestUnusedAddress(t)
		cfg := cliTestConfigForAddress(t, address)
		for _, args := range [][]string{
			{"stats", "--project", "example/app", "--config", cfg},
			{"stats", "origins", "--project", "example/app", "--config", cfg},
		} {
			result := cliRun(args...)
			cliTestAssertError(t, result, 1, address, "not running")
		}
	})

	t.Run("write failure exits 1 for all output paths", func(t *testing.T) {
		statsReply := cliStatsTestJSON(t, cliStatsTestReport())
		originsReply := cliStatsTestJSON(t, cliStatsTestOriginsReport())
		cases := []struct {
			name  string
			args  []string
			reply []byte
		}{
			{"stats json", []string{"stats", "--project", "example/app", "--format", "json"}, statsReply},
			{"stats table", []string{"stats", "--project", "example/app"}, statsReply},
			{"stats csv", []string{"stats", "--project", "example/app", "--format", "csv"}, statsReply},
			{"origins json", []string{"stats", "origins", "--project", "example/app", "--format", "json"}, originsReply},
			{"origins table", []string{"stats", "origins", "--project", "example/app"}, originsReply},
			{"origins csv", []string{"stats", "origins", "--project", "example/app", "--format", "csv"}, originsReply},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, nil, nil)
				cfg := cliTestConfigForAddress(t, address)
				args := append(append([]string{}, tc.args...), "--config", cfg)
				var stderr strings.Builder
				code := host.Main(args, cliStatsFailWriter{}, &stderr)
				if code != 1 {
					t.Errorf("exit code = %d, want 1; stderr %q", code, stderr.String())
				}
				if !strings.Contains(stderr.String(), "write") || !strings.Contains(stderr.String(), "write failed") {
					t.Errorf("stderr = %q, want the write failure reason", stderr.String())
				}
			})
		}
	})
}

type cliStatsFailWriter struct{}

func (cliStatsFailWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

// TestStatsCLIHelpAndTargets checks stats and origins help parameters and unknown help targets.
func TestStatsCLIHelpAndTargets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	statsWants := []string{"Usage:", "stats", "--project", "--from", "--to", "--format", "--table", "--config"}
	originsWants := []string{"Usage:", "stats origins", "--project", "--from", "--to", "--format", "--config"}

	statsHelpCases := [][]string{
		{"stats", "--help"},
		{"stats", "-h"},
		{"help", "stats"},
		{"stats", "--project", "origins", "--help"},
	}
	for _, args := range statsHelpCases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			result := cliRun(args...)
			cliTestAssertHelp(t, result, statsWants...)
			if strings.Contains(result.stdout, "--target") {
				t.Errorf("stdout %q lists --target", result.stdout)
			}
		})
	}
	originsHelpCases := [][]string{
		{"stats", "origins", "--help"},
		{"stats", "origins", "-h"},
		{"help", "stats", "origins"},
		{"stats", "origins", "--project", "origins", "--help"},
	}
	for _, args := range originsHelpCases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			result := cliRun(args...)
			cliTestAssertHelp(t, result, originsWants...)
			if strings.Contains(result.stdout, "--table") {
				t.Errorf("stdout %q lists --table for origins", result.stdout)
			}
		})
	}

	t.Run("root help lists stats", func(t *testing.T) {
		result := cliRun("--help")
		cliTestAssertHelp(t, result, "Usage:", "serve", "project", "stats", "version")
	})

	t.Run("unknown help targets", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			word string
		}{
			{[]string{"help", "stats", "nonesuch"}, "nonesuch"},
			{[]string{"help", "origins"}, "origins"},
			{[]string{"help", "stats", "origins", "extra"}, "extra"},
		} {
			result := cliRun(tc.args...)
			cliTestAssertError(t, result, 2, tc.word)
		}
	})
}

// TestStatsCLINoDatabaseAccess checks that both stats commands neither create
// the data directory or database nor take the single-instance lock.
func TestStatsCLINoDatabaseAccess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reportJSON := cliStatsTestJSON(t, cliStatsTestReport())
	originsJSON := cliStatsTestJSON(t, cliStatsTestOriginsReport())
	cases := []struct {
		name  string
		args  []string
		reply []byte
	}{
		{"stats", []string{"stats", "--project", "example/app"}, reportJSON},
		{"origins", []string{"stats", "origins", "--project", "example/app"}, originsJSON},
	}

	t.Run("does not create data directory", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, nil, nil)
				cfg, dataDir := cliStatsTestConfigWithDataDir(t, address)
				result := cliRun(append(append([]string{}, tc.args...), "--config", cfg)...)
				if result.code != 0 {
					t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
				}
				if _, err := os.Stat(dataDir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("data directory %s stat error = %v, want not exist", dataDir, err)
				}
			})
		}
	})

	t.Run("does not take lock or open database", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				address := cliStatsTestServer(t, http.StatusOK, "application/json", tc.reply, nil, nil)
				cfg, dataDir := cliStatsTestConfigWithDataDir(t, address)
				if err := os.MkdirAll(dataDir, 0o700); err != nil {
					t.Fatalf("create data directory: %v", err)
				}
				lockPath := filepath.Join(dataDir, "devflow.lock")
				lockFile, openErr := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
				if openErr != nil {
					t.Fatalf("create lock file: %v", openErr)
				}
				if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					_ = lockFile.Close()
					t.Fatalf("flock lock file: %v", err)
				}
				t.Cleanup(func() {
					if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
						t.Errorf("unlock lock file: %v", err)
					}
					if err := lockFile.Close(); err != nil {
						t.Errorf("close lock file: %v", err)
					}
				})
				sentinel := []byte(`{"pid":1,"started_at":"2026-12-01T00:00:00Z"}`)
				if _, err := lockFile.WriteAt(sentinel, 0); err != nil {
					t.Fatalf("write lock file: %v", err)
				}
				result := cliRun(append(append([]string{}, tc.args...), "--config", cfg)...)
				if result.code != 0 {
					t.Fatalf("exit code = %d, want 0; stdout %q; stderr %q", result.code, result.stdout, result.stderr)
				}
				if _, err := os.Stat(filepath.Join(dataDir, "state.db")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("database file stat error = %v, want not exist", err)
				}
				got, err := os.ReadFile(lockPath)
				if err != nil {
					t.Fatalf("read lock file: %v", err)
				}
				if !bytes.Equal(got, sentinel) {
					t.Errorf("lock file = %q, want unchanged %q", got, sentinel)
				}
			})
		}
	})
}
