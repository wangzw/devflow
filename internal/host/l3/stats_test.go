package l3

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	statsL3Project     = "example/stats-l3"
	statsL3StatsPath   = "/api/v1/stats"
	statsL3OriginsPath = "/api/v1/stats/origins"
)

var statsL3CellSeparator = regexp.MustCompile(`[ ]{2,}`)

type statsL3Item struct {
	ID int64 `json:"id"`
}

type statsL3Created struct {
	Items []statsL3Item `json:"items"`
}

// TestStatsCLIOutputsAndOrigins checks with the real program that devflow stats
// and devflow stats origins print table, JSON and CSV results from a running
// service, match those formats to the JSON response, reject bad parameters and
// unknown projects with the required exit codes, and keep statistics out of MCP
// tools.
func TestStatsCLIOutputsAndOrigins(t *testing.T) {
	env := sandbox.Setup(t)
	f := newProcessFixture(t, withFakeGitHub(), withProcessConfig(func(c *processConfig) {
		c.PollInterval = 24 * time.Hour
		c.ReconcileInterval = 24 * time.Hour
	}))
	repo := env.Repo(statsL3Project)
	f.github.SetRepo(statsL3Project, fakegithub.Repo{Heads: repo.RemoteHeads})

	serve := f.startServeReady(t)
	restartRegisterProject(t, f, repo.Path(), "")

	lockPath := filepath.Join(f.dataDir, "devflow.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("single-instance lock %s is missing while the service is running: %v", lockPath, err)
	}

	architect := testkit.Connect(t, restartBaseURL(f), "l3-stats-architect-key")
	registerSession(t, architect, statsL3Project, repo.Path(), "architect-stats")
	engineer := testkit.Connect(t, restartBaseURL(f), "l3-stats-engineer-key")
	registerSession(t, engineer, statsL3Project, repo.Path(), "engineer-stats")

	completedUnit := statsL3CreateUnit(t, architect, statsL3Project, "L3 completed unit")
	statsL3Record(t, architect, completedUnit, "dispatched", map[string]any{"assignee": "engineer-stats"})
	statsL3Record(t, engineer, completedUnit, "started", nil)
	statsL3Record(t, architect, completedUnit, "completed", nil)

	withdrawnUnit := statsL3CreateUnit(t, architect, statsL3Project, "L3 withdrawn unit")
	statsL3Record(t, architect, withdrawnUnit, "dispatched", map[string]any{"assignee": "engineer-stats"})
	statsL3Record(t, engineer, withdrawnUnit, "started", nil)
	statsL3Record(t, architect, withdrawnUnit, "withdrawn", map[string]any{"note": "withdrawn by the L3 fixture"})

	engineer.Do(t, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(completedUnit, 10),
		"kind": "agent",
		"ref":  "a_stats_l3",
	}, nil)

	at := time.Now().UTC()
	statsL3ExportLogs(t, engineer,
		statsL3APIRequestRecord(1, at, 300, 30, 40, 10, "", ""),
		statsL3APIRequestRecord(2, at, 3000, 300, 500, 150, "a_stats_l3", ""),
		statsL3APIRequestRecord(3, at, 40, 4, 5, 1, "a_unregistered", ""),
		statsL3ToolResultRecord(4, at, "Bash", true),
		statsL3ToolResultRecord(5, at, "Bash", false),
		statsL3ToolResultRecord(6, at, "Read", true),
	)
	statsL3ExportLogs(t, architect, statsL3ToolResultRecord(1, at, "Read", true))

	now := time.Now()
	from := now.AddDate(0, 0, -1).Format("2006-01-02")
	to := now.AddDate(0, 0, 1).Format("2006-01-02")
	query := url.Values{"project": {statsL3Project}, "from": {from}, "to": {to}}.Encode()
	statsURL := "http://" + f.address + statsL3StatsPath + "?" + query
	originsURL := "http://" + f.address + statsL3OriginsPath + "?" + query

	rawReport := statsL3WaitForReport(t, statsURL)
	report := statsL3DecodeJSON(t, rawReport)
	statsL3CheckReportSessions(t, report)

	t.Run("json output matches the service response", func(t *testing.T) {
		res := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "json")
		if res.Stdout != string(rawReport) {
			t.Fatalf("devflow stats --format json output differs from GET %s\nstdout: %s\nresponse: %s", statsL3StatsPath, res.Stdout, rawReport)
		}
	})

	checkTable := func(t *testing.T, output string) {
		t.Helper()
		sections := strings.Split(strings.TrimSuffix(output, "\n"), "\n\n")
		if len(sections) != 3 {
			t.Fatalf("stats table has %d sections, want 3:\n%s", len(sections), output)
		}
		if !strings.HasPrefix(sections[0], "item_id") {
			t.Errorf("first stats table is not the units table:\n%s", sections[0])
		}
		if !strings.HasPrefix(sections[1], "metric") {
			t.Errorf("second stats table is not the summary table:\n%s", sections[1])
		}
		statsL3CheckSessionsTable(t, sections[2], report)
		units := statsL3Array(t, report["units"], "units")
		if got := strings.Count(sections[0], "\n") + 1; got != len(units)+1 {
			t.Errorf("units table has %d lines, want %d", got, len(units)+1)
		}
	}

	t.Run("table session rows show four token totals", func(t *testing.T) {
		res := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to)
		checkTable(t, res.Stdout)
		explicit := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "table")
		if explicit.Stdout != res.Stdout {
			t.Errorf("explicit --format table output differs from the default table output")
		}
	})

	t.Run("csv sessions table matches json token columns", func(t *testing.T) {
		res := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "csv", "--table", "sessions")
		rows := statsL3ReadCSV(t, res.Stdout)
		wantHeader := statsL3SessionsHeader()
		if len(wantHeader) != 24 || len(rows) != len(statsL3Array(t, report["sessions"], "sessions"))+1 {
			t.Fatalf("sessions CSV has %d rows and header %v, want %d rows including header", len(rows), wantHeader, len(statsL3Array(t, report["sessions"], "sessions"))+1)
		}
		if !statsL3SameStrings(rows[0], wantHeader) {
			t.Fatalf("sessions CSV header = %v, want %v", rows[0], wantHeader)
		}
		tokenColumns := 0
		for _, column := range rows[0] {
			if strings.HasPrefix(column, "tokens_") {
				tokenColumns++
			}
		}
		if tokenColumns != 20 {
			t.Fatalf("sessions CSV has %d token columns, want 20: %v", tokenColumns, rows[0])
		}
		sessions := statsL3Array(t, report["sessions"], "sessions")
		if len(rows)-1 != len(sessions) {
			t.Fatalf("sessions CSV has %d data rows, want %d", len(rows)-1, len(sessions))
		}
		for i, sessionValue := range sessions {
			session := statsL3Object(t, sessionValue, fmt.Sprintf("sessions[%d]", i))
			want := statsL3SessionCSVRow(t, session, fmt.Sprintf("sessions[%d]", i))
			if got := rows[i+1]; !statsL3SameStrings(got, want) {
				t.Errorf("sessions CSV row %d = %v, want %v", i, got, want)
			}
			for column := 2; column <= 21; column++ {
				group, class := statsL3TokenColumn(t, rows[0][column])
				tokens := statsL3Object(t, session["tokens"], fmt.Sprintf("sessions[%d].tokens", i))
				groupValue := statsL3Object(t, tokens[group], fmt.Sprintf("sessions[%d].tokens.%s", i, group))
				wantCell := statsL3Cell(groupValue[class])
				if got := rows[i+1][column]; got != wantCell {
					t.Errorf("sessions CSV row %d %s = %q, want JSON %s = %q", i, rows[0][column], got, class, wantCell)
				}
			}
		}
	})

	t.Run("csv units and summary match json", func(t *testing.T) {
		unitsRes := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "csv", "--table", "units")
		unitsRows := statsL3ReadCSV(t, unitsRes.Stdout)
		wantUnitsHeader := statsL3UnitsHeader()
		if !statsL3SameStrings(unitsRows[0], wantUnitsHeader) {
			t.Fatalf("units CSV header = %v, want %v", unitsRows[0], wantUnitsHeader)
		}
		units := statsL3Array(t, report["units"], "units")
		if len(unitsRows) != len(units)+1 {
			t.Fatalf("units CSV has %d data rows, want %d", len(unitsRows)-1, len(units))
		}
		idColumn := statsL3Index(unitsRows[0], "item_id")
		for i, unitValue := range units {
			unit := statsL3Object(t, unitValue, fmt.Sprintf("units[%d]", i))
			want := statsL3UnitCSVRow(t, unit, fmt.Sprintf("units[%d]", i))
			got := unitsRows[i+1]
			if got[idColumn] != want[idColumn] {
				t.Errorf("units CSV row %d item_id = %q, want %q", i, got[idColumn], want[idColumn])
			}
			for column, header := range wantUnitsHeader {
				if got[column] != want[column] {
					t.Errorf("units CSV row %d %s = %q, want JSON value %q", i, header, got[column], want[column])
				}
			}
		}

		summaryRes := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "csv", "--table", "summary")
		summaryRows := statsL3ReadCSV(t, summaryRes.Stdout)
		if !statsL3SameStrings(summaryRows[0], []string{"metric", "median", "total", "count"}) {
			t.Fatalf("summary CSV header = %v", summaryRows[0])
		}
		wantSummary := statsL3SummaryCSVRows(t, statsL3Object(t, report["summary"], "summary"))
		if len(summaryRows)-1 != len(wantSummary) {
			t.Fatalf("summary CSV has %d data rows, want %d", len(summaryRows)-1, len(wantSummary))
		}
		for i, want := range wantSummary {
			if got := summaryRows[i+1]; !statsL3SameStrings(got, want) {
				t.Errorf("summary CSV row %d = %v, want %v", i, got, want)
			}
		}

		defaultRes := statsL3RunOK(t, f, "stats", "--project", statsL3Project, "--from", from, "--to", to, "--format", "csv")
		if defaultRes.Stdout != unitsRes.Stdout {
			t.Errorf("default CSV table differs from --table units")
		}
	})

	t.Run("origins outputs and json equality", func(t *testing.T) {
		tableRes := statsL3RunOK(t, f, "stats", "origins", "--project", statsL3Project, "--from", from, "--to", to)
		wantOriginsHeader := statsL3OriginsHeader()
		tableSections := strings.Split(strings.TrimSuffix(tableRes.Stdout, "\n"), "\n\n")
		if len(tableSections) != 1 {
			t.Fatalf("origins table has %d sections, want 1:\n%s", len(tableSections), tableRes.Stdout)
		}
		tableLines := strings.Split(strings.TrimSuffix(tableSections[0], "\n"), "\n")
		if len(tableLines) != 1 {
			t.Fatalf("origins table with no bug-fix units has %d lines, want 1 header line:\n%s", len(tableLines), tableRes.Stdout)
		}
		if got := statsL3TableRow(t, tableLines[0], len(wantOriginsHeader), "origins header"); !statsL3SameStrings(got, wantOriginsHeader) {
			t.Errorf("origins table header = %v, want %v", got, wantOriginsHeader)
		}

		csvRes := statsL3RunOK(t, f, "stats", "origins", "--project", statsL3Project, "--from", from, "--to", to, "--format", "csv")
		csvRows := statsL3ReadCSV(t, csvRes.Stdout)
		if len(csvRows) != 1 || !statsL3SameStrings(csvRows[0], wantOriginsHeader) {
			t.Fatalf("origins CSV = %v, want only the %d-column header", csvRows, len(wantOriginsHeader))
		}

		jsonRes := statsL3RunOK(t, f, "stats", "origins", "--project", statsL3Project, "--from", from, "--to", to, "--format", "json")
		status, raw := statsL3HTTPGet(t, originsURL)
		if status != http.StatusOK {
			t.Fatalf("GET %s returned HTTP %d: %s", statsL3OriginsPath, status, raw)
		}
		if jsonRes.Stdout != string(raw) {
			t.Fatalf("devflow stats origins --format json output differs from GET %s\nstdout: %s\nresponse: %s", statsL3OriginsPath, jsonRes.Stdout, raw)
		}
		origins := statsL3DecodeJSON(t, raw)
		if origins["project"] != statsL3Project || origins["from"] != from || origins["to"] != to {
			t.Errorf("origins header = project %v from %v to %v, want %s %s %s", origins["project"], origins["from"], origins["to"], statsL3Project, from, to)
		}
		if units := statsL3Array(t, origins["units"], "origins.units"); len(units) != 0 {
			t.Errorf("origins units = %v, want empty", units)
		}
	})

	t.Run("bad parameters exit 2", func(t *testing.T) {
		cases := []struct {
			name  string
			args  []string
			wants []string
		}{
			{"stats missing project", []string{"stats", "--config", f.configPath}, []string{"--project"}},
			{"stats empty project", []string{"stats", "--project=", "--config", f.configPath}, []string{"--project"}},
			{"stats invalid format", []string{"stats", "--project", statsL3Project, "--format", "xml", "--config", f.configPath}, []string{"--format", "xml"}},
			{"stats invalid from date", []string{"stats", "--project", statsL3Project, "--from", "2026-02-30", "--config", f.configPath}, []string{"--from", "2026-02-30"}},
			{"stats invalid to date", []string{"stats", "--project", statsL3Project, "--to", "2026/12/01", "--config", f.configPath}, []string{"--to", "2026/12/01"}},
			{"stats table with default format", []string{"stats", "--project", statsL3Project, "--table", "sessions", "--config", f.configPath}, []string{"--table", "only", "csv", "stats", "sessions"}},
			{"stats invalid csv table", []string{"stats", "--project", statsL3Project, "--format", "csv", "--table", "bogus", "--config", f.configPath}, []string{"--table", "bogus"}},
			{"origins table", []string{"stats", "origins", "--project", statsL3Project, "--table", "units", "--config", f.configPath}, []string{"--table", "only", "csv", "stats", "units"}},
			{"origins invalid date", []string{"stats", "origins", "--project", statsL3Project, "--from", "2026-1-2", "--config", f.configPath}, []string{"--from", "2026-1-2"}},
			{"stats missing config", []string{"stats", "--project", statsL3Project, "--config", filepath.Join(f.dir, "missing.yaml")}, []string{"--config", "missing.yaml", "does not exist"}},
			{"stats unknown flag", []string{"stats", "--project", statsL3Project, "--nonesuch", "--config", f.configPath}, []string{"--nonesuch"}},
			{"stats extra positional", []string{"stats", "--project", statsL3Project, "extra", "--config", f.configPath}, []string{"devflow stats", "positional", "extra"}},
			{"origins extra positional", []string{"stats", "origins", "--project", statsL3Project, "extra", "--config", f.configPath}, []string{"devflow stats origins", "positional", "extra"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := f.run(t, tc.args...)
				statsL3AssertFailure(t, res, 2, tc.wants...)
			})
		}
		for _, command := range []string{"stats", "stats origins"} {
			t.Run(command+" from after to", func(t *testing.T) {
				base := strings.Fields(command)
				args := append(base, "--project", statsL3Project, "--from", to, "--to", from, "--config", f.configPath)
				res := f.run(t, args...)
				statsL3AssertFailure(t, res, 2, "the service returned an error", "from must not be after", from, to)
			})
		}
	})

	t.Run("unregistered project exits 1", func(t *testing.T) {
		for _, command := range []string{"stats", "stats origins"} {
			t.Run(command, func(t *testing.T) {
				base := strings.Fields(command)
				args := append(base, "--project", "example/unregistered-l3", "--from", from, "--to", to, "--config", f.configPath)
				res := f.run(t, args...)
				statsL3AssertFailure(t, res, 1, "the service returned an error", "registered projects", statsL3Project)
			})
		}
	})

	t.Run("tools list has no stats or origins tools", func(t *testing.T) {
		names := statsL3MCPToolNames(t, restartBaseURL(f))
		if len(names) == 0 {
			t.Fatal("MCP tools/list returned no tools")
		}
		hasLedger := false
		for _, name := range names {
			lower := strings.ToLower(name)
			if strings.Contains(lower, "stats") || strings.Contains(lower, "origins") {
				t.Errorf("MCP tools/list exposes statistics tool %q", name)
			}
			if name == "ledger.create" {
				hasLedger = true
			}
		}
		if !hasLedger {
			t.Errorf("MCP tools/list = %v, want ledger.create present", names)
		}
	})

	stopRes := serve.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping devflow serve = %s, want exit code 0; stderr:\n%s",
			exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)

	t.Run("stopped service exits 1 with the configured address", func(t *testing.T) {
		for _, command := range []string{"stats", "stats origins"} {
			t.Run(command, func(t *testing.T) {
				base := strings.Fields(command)
				args := append(base, "--project", statsL3Project, "--from", from, "--to", to, "--config", f.configPath)
				res := f.run(t, args...)
				statsL3AssertFailure(t, res, 1, f.address, "the devflow service is not running")
			})
		}
	})
}

// TestStatsCLIErrorsWithoutService checks that both statistics commands reject
// bad parameters with exit code 2 and report the configured address when no
// service is running.
func TestStatsCLIErrorsWithoutService(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	from := "2026-12-01"
	to := "2026-12-07"
	for _, command := range []string{"stats", "stats origins"} {
		t.Run(command+" not running", func(t *testing.T) {
			base := strings.Fields(command)
			args := append(base, "--project", "example/not-running", "--from", from, "--to", to, "--config", f.configPath)
			res := f.run(t, args...)
			statsL3AssertFailure(t, res, 1, f.address, "the devflow service is not running")
		})
	}
	missingConfig := filepath.Join(f.dir, "missing.yaml")
	cases := []struct {
		name  string
		args  []string
		wants []string
	}{
		{"missing project", []string{"stats", "--config", f.configPath}, []string{"--project"}},
		{"empty project", []string{"stats", "--project", "", "--config", f.configPath}, []string{"--project"}},
		{"origins missing project", []string{"stats", "origins", "--config", f.configPath}, []string{"--project"}},
		{"invalid format", []string{"stats", "--project", "example/app", "--format", "xml", "--config", f.configPath}, []string{"--format", "xml"}},
		{"origins invalid format", []string{"stats", "origins", "--project", "example/app", "--format=", "--config", f.configPath}, []string{"--format"}},
		{"invalid from syntax", []string{"stats", "--project", "example/app", "--from", "2026-12-7", "--config", f.configPath}, []string{"--from", "2026-12-7"}},
		{"invalid to calendar", []string{"stats", "--project", "example/app", "--to", "2026-13-01", "--config", f.configPath}, []string{"--to", "2026-13-01"}},
		{"empty from", []string{"stats", "--project", "example/app", "--from=", "--config", f.configPath}, []string{"--from"}},
		{"empty config", []string{"stats", "--project", "example/app", "--config="}, []string{"--config"}},
		{"missing config", []string{"stats", "--project", "example/app", "--config", missingConfig}, []string{"--config", "missing.yaml", "does not exist"}},
		{"origins invalid config", []string{"stats", "origins", "--project", "example/app", "--config", missingConfig}, []string{"--config", "missing.yaml"}},
		{"unknown flag", []string{"stats", "--project", "example/app", "--nonesuch", "--config", f.configPath}, []string{"--nonesuch"}},
		{"extra positional", []string{"stats", "--project", "example/app", "extra", "--config", f.configPath}, []string{"devflow stats", "positional", "extra"}},
		{"origins table", []string{"stats", "origins", "--project", "example/app", "--table", "units", "--config", f.configPath}, []string{"--table", "only", "csv", "stats", "units"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := f.run(t, tc.args...)
			statsL3AssertFailure(t, res, 2, tc.wants...)
		})
	}
}

func statsL3RunOK(t testing.TB, f *processFixture, args ...string) exitResult {
	t.Helper()
	full := append(append([]string{}, args...), "--config", f.configPath)
	res := f.run(t, full...)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow %v exited %s, want exit code 0; stdout %q; stderr:\n%s",
			args, exitDescription(res.Code, res.Signal), res.Stdout, strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stderr != "" {
		t.Errorf("devflow %v stderr = %q, want empty", args, res.Stderr)
	}
	return res
}

func statsL3AssertFailure(t testing.TB, res exitResult, wantCode int, wants ...string) {
	t.Helper()
	if res.Code != wantCode || res.Signal != 0 {
		t.Fatalf("command exited %s, want exit code %d; stdout %q; stderr:\n%s",
			exitDescription(res.Code, res.Signal), wantCode, res.Stdout, strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stdout != "" {
		t.Errorf("failed command stdout = %q, want empty", res.Stdout)
	}
	for _, want := range wants {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr %q does not contain %q", res.Stderr, want)
		}
	}
}

func statsL3CreateUnit(t testing.TB, session *testkit.FakeSession, project, title string) int64 {
	t.Helper()
	var out statsL3Created
	session.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{{"kind": "unit", "title": title}},
	}, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create %q returned %+v, want one unit with an ID", title, out.Items)
	}
	return out.Items[0].ID
}

func statsL3Record(t testing.TB, session *testkit.FakeSession, unit int64, event string, fields map[string]any) {
	t.Helper()
	args := map[string]any{"items": []string{strconv.FormatInt(unit, 10)}, "event": event}
	for key, value := range fields {
		args[key] = value
	}
	session.Do(t, "ledger.record", args, nil)
}

func statsL3ExportLogs(t testing.TB, session *testkit.FakeSession, records ...*logsv1.LogRecord) {
	t.Helper()
	body, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			Resource:  &resourcev1.Resource{Attributes: statsL3KeyValues(nil)},
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
		}},
	})
	if err != nil {
		t.Fatalf("marshal telemetry logs: %v", err)
	}
	result := session.Export("logs", body, false)
	if result.Err != nil || result.Status != http.StatusOK || result.PartialSuccess != nil {
		t.Fatalf("logs export = %+v, want 200 without partial success", result)
	}
}

func statsL3AnyString(v string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}
}

func statsL3AnyInt(v int64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: v}}
}

func statsL3AnyDouble(v float64) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_DoubleValue{DoubleValue: v}}
}

func statsL3AnyBool(v bool) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_BoolValue{BoolValue: v}}
}

func statsL3KeyValues(attrs map[string]*commonv1.AnyValue) []*commonv1.KeyValue {
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]*commonv1.KeyValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, &commonv1.KeyValue{Key: key, Value: attrs[key]})
	}
	return out
}

func statsL3LogRecord(eventName string, sequence int64, at time.Time, attrs map[string]*commonv1.AnyValue) *logsv1.LogRecord {
	all := map[string]*commonv1.AnyValue{
		"event.name":      statsL3AnyString(eventName),
		"event.sequence":  statsL3AnyInt(sequence),
		"event.timestamp": statsL3AnyString(at.Format(time.RFC3339Nano)),
	}
	for key, value := range attrs {
		all[key] = value
	}
	return &logsv1.LogRecord{
		EventName:    eventName,
		TimeUnixNano: uint64(at.UnixNano()),
		Attributes:   statsL3KeyValues(all),
	}
}

func statsL3APIRequestRecord(sequence int64, at time.Time, input, output, cacheRead, cacheCreation int64, agentID, workflowRunID string) *logsv1.LogRecord {
	attrs := map[string]*commonv1.AnyValue{
		"model":                 statsL3AnyString("claude-test-model"),
		"duration_ms":           statsL3AnyDouble(100),
		"request_status":        statsL3AnyString("ok"),
		"input_tokens":          statsL3AnyInt(input),
		"output_tokens":         statsL3AnyInt(output),
		"cache_read_tokens":     statsL3AnyInt(cacheRead),
		"cache_creation_tokens": statsL3AnyInt(cacheCreation),
	}
	if agentID != "" {
		attrs["agent_id"] = statsL3AnyString(agentID)
	}
	if workflowRunID != "" {
		attrs["workflow.run_id"] = statsL3AnyString(workflowRunID)
	}
	return statsL3LogRecord("api_request", sequence, at, attrs)
}

func statsL3ToolResultRecord(sequence int64, at time.Time, toolName string, success bool) *logsv1.LogRecord {
	return statsL3LogRecord("tool_result", sequence, at, map[string]*commonv1.AnyValue{
		"tool_name":   statsL3AnyString(toolName),
		"success":     statsL3AnyBool(success),
		"duration_ms": statsL3AnyDouble(10),
	})
}

func statsL3HTTPGet(t testing.TB, rawURL string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("build GET %s: %v", rawURL, err)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", rawURL, err)
	}
	return resp.StatusCode, raw
}

func statsL3WaitForReport(t *testing.T, rawURL string) []byte {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var lastRaw []byte
	var lastErr string
	for {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatalf("build GET %s: %v", rawURL, err)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			lastErr = err.Error()
		} else {
			raw, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				lastErr = readErr.Error()
			} else if resp.StatusCode != http.StatusOK {
				lastErr = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, raw)
			} else {
				lastRaw = raw
				if statsL3ReportSettled(t, raw) {
					return raw
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the stats report to contain the exported tokens; last response %s; last error %s", lastRaw, lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func statsL3ReportSettled(t testing.TB, raw []byte) bool {
	t.Helper()
	report := statsL3DecodeJSON(t, raw)
	units, ok := report["units"].([]any)
	if !ok || len(units) != 2 {
		return false
	}
	sessions, ok := report["sessions"].([]any)
	if !ok || len(sessions) != 2 {
		return false
	}
	engineer := statsL3FindSession(sessions, "engineer-stats")
	architect := statsL3FindSession(sessions, "architect-stats")
	if engineer == nil || architect == nil {
		return false
	}
	if statsL3Cell(engineer["requests"]) != "3" || statsL3ToolsCell(engineer["tools"]) != "Bash:2:1 Read:1:0" {
		return false
	}
	if statsL3Cell(architect["requests"]) != "0" || statsL3ToolsCell(architect["tools"]) != "Read:1:0" {
		return false
	}
	engineerTokens, _ := engineer["tokens"].(map[string]any)
	for _, want := range []struct {
		group string
		class string
		value string
	}{
		{"overhead", "input", "300"},
		{"attributed", "input", "3000"},
		{"unattributed", "input", "40"},
		{"total", "total", "4380"},
	} {
		group, _ := engineerTokens[want.group].(map[string]any)
		if statsL3Cell(group[want.class]) != want.value {
			return false
		}
	}
	for _, group := range []string{"total", "overhead", "attributed", "unattributed"} {
		tokens, _ := architect["tokens"].(map[string]any)
		g, _ := tokens[group].(map[string]any)
		for _, class := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			if statsL3Cell(g[class]) != "0" {
				return false
			}
		}
	}
	return true
}

func statsL3FindSession(sessions []any, name string) map[string]any {
	for _, value := range sessions {
		session, ok := value.(map[string]any)
		if ok && statsL3Cell(session["session"]) == name {
			return session
		}
	}
	return nil
}

func statsL3DecodeJSON(t testing.TB, raw []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode JSON %s: %v", raw, err)
	}
	return value
}

func statsL3Object(t testing.TB, value any, path string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %v (%T), want a JSON object", path, value, value)
	}
	return object
}

func statsL3Array(t testing.TB, value any, path string) []any {
	t.Helper()
	array, ok := value.([]any)
	if !ok {
		t.Fatalf("%s = %v (%T), want a JSON array", path, value, value)
	}
	return array
}

func statsL3Cell(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		text := v.String()
		if strings.ContainsAny(text, ".eE") {
			if f, err := strconv.ParseFloat(text, 64); err == nil {
				return strconv.FormatFloat(f, 'f', -1, 64)
			}
		}
		return text
	default:
		return fmt.Sprint(v)
	}
}

func statsL3TableRow(t testing.TB, line string, wantColumns int, label string) []string {
	t.Helper()
	cells := statsL3CellSeparator.Split(strings.TrimRight(line, " \t"), -1)
	if len(cells) < wantColumns {
		padding := make([]string, wantColumns-len(cells))
		cells = append(cells, padding...)
	}
	if len(cells) != wantColumns {
		t.Fatalf("%s row %q has %d cells, want %d: %v", label, line, len(cells), wantColumns, cells)
	}
	return cells
}

func statsL3ReadCSV(t testing.TB, raw string) [][]string {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV %q: %v", raw, err)
	}
	return records
}

func statsL3SameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func statsL3Index(values []string, target string) int {
	for i, value := range values {
		if value == target {
			return i
		}
	}
	return -1
}

func statsL3TimeCell(t testing.TB, value any, path string) string {
	t.Helper()
	text := statsL3Cell(value)
	if text == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s = %q, want an RFC 3339 time: %v", path, text, err)
	}
	return parsed.In(time.Local).Format(time.RFC3339Nano)
}

func statsL3CheckReportSessions(t testing.TB, report map[string]any) {
	t.Helper()
	sessions := statsL3Array(t, report["sessions"], "sessions")
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(sessions))
	}
	wantNames := []string{"architect-stats", "engineer-stats"}
	for i, value := range sessions {
		session := statsL3Object(t, value, fmt.Sprintf("sessions[%d]", i))
		if got := statsL3Cell(session["session"]); got != wantNames[i] {
			t.Errorf("sessions[%d].session = %q, want %q", i, got, wantNames[i])
		}
		tokens := statsL3Object(t, session["tokens"], fmt.Sprintf("sessions[%d].tokens", i))
		if len(tokens) != 4 {
			t.Errorf("sessions[%d].tokens has %d groups, want total, overhead, attributed and unattributed", i, len(tokens))
		}
		for _, groupName := range []string{"total", "overhead", "attributed", "unattributed"} {
			group := statsL3Object(t, tokens[groupName], fmt.Sprintf("sessions[%d].tokens.%s", i, groupName))
			for _, class := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
				if _, ok := group[class]; !ok {
					t.Errorf("sessions[%d].tokens.%s lacks %q", i, groupName, class)
				}
			}
			sum := statsL3IntCell(t, group["input"]) + statsL3IntCell(t, group["output"]) +
				statsL3IntCell(t, group["cache_read"]) + statsL3IntCell(t, group["cache_creation"])
			if got := statsL3IntCell(t, group["total"]); got != sum {
				t.Errorf("sessions[%d].tokens.%s.total = %d, want the four classes summed to %d", i, groupName, got, sum)
			}
		}
		overhead := statsL3Object(t, tokens["overhead"], "overhead")
		attributed := statsL3Object(t, tokens["attributed"], "attributed")
		unattributed := statsL3Object(t, tokens["unattributed"], "unattributed")
		total := statsL3Object(t, tokens["total"], "total")
		for _, class := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			sum := statsL3IntCell(t, overhead[class]) + statsL3IntCell(t, attributed[class]) + statsL3IntCell(t, unattributed[class])
			if got := statsL3IntCell(t, total[class]); got != sum {
				t.Errorf("sessions[%d].tokens.total.%s = %d, want the three groups summed to %d", i, class, got, sum)
			}
		}
	}
	engineer := statsL3FindSession(sessions, "engineer-stats")
	wantTokens := map[string]map[string]string{
		"total":        {"input": "3340", "output": "334", "cache_read": "545", "cache_creation": "161", "total": "4380"},
		"overhead":     {"input": "300", "output": "30", "cache_read": "40", "cache_creation": "10", "total": "380"},
		"attributed":   {"input": "3000", "output": "300", "cache_read": "500", "cache_creation": "150", "total": "3950"},
		"unattributed": {"input": "40", "output": "4", "cache_read": "5", "cache_creation": "1", "total": "50"},
	}
	engineerTokens := statsL3Object(t, engineer["tokens"], "engineer.tokens")
	for groupName, want := range wantTokens {
		group := statsL3Object(t, engineerTokens[groupName], "engineer.tokens."+groupName)
		for class, value := range want {
			if got := statsL3Cell(group[class]); got != value {
				t.Errorf("engineer-stats tokens.%s.%s = %q, want %q", groupName, class, got, value)
			}
		}
	}
	if got := statsL3Cell(engineer["requests"]); got != "3" {
		t.Errorf("engineer-stats requests = %q, want 3", got)
	}
	if got := statsL3ToolsCell(engineer["tools"]); got != "Bash:2:1 Read:1:0" {
		t.Errorf("engineer-stats tools = %q, want Bash:2:1 Read:1:0", got)
	}
	architect := statsL3FindSession(sessions, "architect-stats")
	architectTokens := statsL3Object(t, architect["tokens"], "architect.tokens")
	for _, groupName := range []string{"total", "overhead", "attributed", "unattributed"} {
		group := statsL3Object(t, architectTokens[groupName], "architect.tokens."+groupName)
		for _, class := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			if got := statsL3Cell(group[class]); got != "0" {
				t.Errorf("architect-stats tokens.%s.%s = %q, want 0", groupName, class, got)
			}
		}
	}
	if got := statsL3Cell(architect["requests"]); got != "0" {
		t.Errorf("architect-stats requests = %q, want 0", got)
	}
	if got := statsL3ToolsCell(architect["tools"]); got != "Read:1:0" {
		t.Errorf("architect-stats tools = %q, want Read:1:0", got)
	}
}

func statsL3IntCell(t testing.TB, value any) int64 {
	t.Helper()
	text := statsL3Cell(value)
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("value %v is not an integer: %v", value, err)
	}
	return parsed
}

func statsL3CheckSessionsTable(t testing.TB, section string, report map[string]any) {
	t.Helper()
	if strings.Contains(section, "tokens_total_input") || strings.Contains(section, "tokens_overhead_output") {
		t.Errorf("stats session table shows token classes instead of four totals:\n%s", section)
	}
	lines := strings.Split(strings.TrimSuffix(section, "\n"), "\n")
	wantHeader := []string{"session", "retired", "tokens_total", "tokens_overhead", "tokens_attributed", "tokens_unattributed", "requests", "tools"}
	header := statsL3TableRow(t, lines[0], len(wantHeader), "session table header")
	if !statsL3SameStrings(header, wantHeader) {
		t.Fatalf("session table header = %v, want %v", header, wantHeader)
	}
	sessions := statsL3Array(t, report["sessions"], "sessions")
	if len(lines)-1 != len(sessions) {
		t.Fatalf("session table has %d data rows, want %d:\n%s", len(lines)-1, len(sessions), section)
	}
	for i, sessionValue := range sessions {
		session := statsL3Object(t, sessionValue, fmt.Sprintf("sessions[%d]", i))
		tokens := statsL3Object(t, session["tokens"], fmt.Sprintf("sessions[%d].tokens", i))
		want := []string{
			statsL3Cell(session["session"]),
			statsL3Cell(session["retired"]),
			statsL3Cell(statsL3Object(t, tokens["total"], fmt.Sprintf("sessions[%d].tokens.total", i))["total"]),
			statsL3Cell(statsL3Object(t, tokens["overhead"], fmt.Sprintf("sessions[%d].tokens.overhead", i))["total"]),
			statsL3Cell(statsL3Object(t, tokens["attributed"], fmt.Sprintf("sessions[%d].tokens.attributed", i))["total"]),
			statsL3Cell(statsL3Object(t, tokens["unattributed"], fmt.Sprintf("sessions[%d].tokens.unattributed", i))["total"]),
			statsL3Cell(session["requests"]),
			statsL3ToolsCell(session["tools"]),
		}
		got := statsL3TableRow(t, lines[i+1], len(wantHeader), fmt.Sprintf("session table row %d", i))
		if !statsL3SameStrings(got, want) {
			t.Errorf("session table row %d = %v, want %v", i, got, want)
		}
	}
}

func statsL3ToolsCell(value any) string {
	tools, ok := value.([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(tools))
	for _, entry := range tools {
		tool, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		parts = append(parts, statsL3Cell(tool["name"])+":"+statsL3Cell(tool["calls"])+":"+statsL3Cell(tool["failures"]))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func statsL3SessionsHeader() []string {
	header := []string{"session", "retired"}
	for _, prefix := range []string{"tokens_total", "tokens_overhead", "tokens_attributed", "tokens_unattributed"} {
		for _, suffix := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			header = append(header, prefix+"_"+suffix)
		}
	}
	return append(header, "requests", "tools")
}

func statsL3TokenColumn(t testing.TB, header string) (string, string) {
	t.Helper()
	for _, prefix := range []string{"tokens_total", "tokens_overhead", "tokens_attributed", "tokens_unattributed"} {
		if strings.HasPrefix(header, prefix+"_") {
			return strings.TrimPrefix(prefix, "tokens_"), strings.TrimPrefix(header, prefix+"_")
		}
	}
	t.Fatalf("CSV column %q is not a token column", header)
	return "", ""
}

func statsL3SessionCSVRow(t testing.TB, session map[string]any, path string) []string {
	t.Helper()
	row := []string{statsL3Cell(session["session"]), statsL3Cell(session["retired"])}
	tokens := statsL3Object(t, session["tokens"], path+".tokens")
	for _, groupName := range []string{"total", "overhead", "attributed", "unattributed"} {
		group := statsL3Object(t, tokens[groupName], path+".tokens."+groupName)
		if len(group) != 5 {
			t.Fatalf("%s.tokens.%s has %d fields, want input, output, cache_read, cache_creation and total", path, groupName, len(group))
		}
		for _, class := range []string{"input", "output", "cache_read", "cache_creation", "total"} {
			if _, ok := group[class]; !ok {
				t.Fatalf("%s.tokens.%s lacks %q", path, groupName, class)
			}
			row = append(row, statsL3Cell(group[class]))
		}
	}
	return append(row, statsL3Cell(session["requests"]), statsL3ToolsCell(session["tools"]))
}

func statsL3UnitsHeader() []string {
	header := []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"ended", "ended_at",
		"plan_work_items", "plan_longest_chain", "plan_first_batch",
		"plan_declared_items", "plan_code_lines", "plan_files",
	}
	for _, prefix := range []string{"submitted", "landed"} {
		header = append(header,
			prefix+"_state", prefix+"_commits", prefix+"_base", prefix+"_base_derived",
			prefix+"_code_files", prefix+"_code_added", prefix+"_code_deleted",
			prefix+"_test_files", prefix+"_test_added", prefix+"_test_deleted",
			prefix+"_docs_files", prefix+"_docs_added", prefix+"_docs_deleted",
			prefix+"_generated_files", prefix+"_generated_added", prefix+"_generated_deleted",
		)
	}
	return append(header,
		"review_rounds", "review_returned_items", "review_handled_items",
		"phases",
		"waits_answer_seconds", "waits_answer_count",
		"waits_load_seconds", "waits_load_count",
		"waits_conflict_seconds", "waits_conflict_count",
		"waits_external_seconds", "waits_external_count",
		"blocked_start", "blocked_board", "blocked_pending",
		"tokens_input", "tokens_output", "tokens_cache_read",
		"tokens_cache_creation", "tokens_links",
	)
}

func statsL3UnitCSVRow(t testing.TB, unit map[string]any, path string) []string {
	t.Helper()
	item := statsL3Object(t, unit["item"], path+".item")
	row := []string{
		statsL3Cell(item["id"]), statsL3Cell(item["kind"]), statsL3Cell(item["title"]),
		statsL3Cell(item["issue"]), statsL3Cell(item["status"]),
		statsL3Cell(unit["ended"]), statsL3TimeCell(t, unit["ended_at"], path+".ended_at"),
	}
	plan := statsL3Object(t, unit["plan"], path+".plan")
	for _, key := range []string{"work_items", "longest_chain", "first_batch", "declared_items", "code_lines", "files"} {
		row = append(row, statsL3Cell(plan[key]))
	}
	for _, sizeKey := range []string{"submitted", "landed"} {
		row = append(row, statsL3SizeCells(t, unit[sizeKey], path+"."+sizeKey)...)
	}
	review := statsL3Object(t, unit["review"], path+".review")
	row = append(row, statsL3Cell(review["rounds"]), statsL3Cell(review["returned_items"]), statsL3Cell(review["handled_items"]))
	row = append(row, statsL3PhasesCell(t, unit["phases"], path+".phases"))
	waits := statsL3Object(t, unit["waits"], path+".waits")
	for _, kind := range []string{"answer", "load", "conflict", "external"} {
		wait := statsL3Object(t, waits[kind], path+".waits."+kind)
		row = append(row, statsL3Cell(wait["seconds"]), statsL3Cell(wait["count"]))
	}
	blocked := statsL3Object(t, unit["blocked"], path+".blocked")
	row = append(row, statsL3Cell(blocked["start"]), statsL3Cell(blocked["board"]), statsL3Cell(blocked["pending"]))
	tokens := statsL3Object(t, unit["tokens"], path+".tokens")
	row = append(row, statsL3Cell(tokens["input"]), statsL3Cell(tokens["output"]), statsL3Cell(tokens["cache_read"]),
		statsL3Cell(tokens["cache_creation"]), statsL3Cell(tokens["links"]))
	return row
}

func statsL3SizeCells(t testing.TB, value any, path string) []string {
	t.Helper()
	if value == nil {
		return make([]string, 16)
	}
	size := statsL3Object(t, value, path)
	row := []string{statsL3Cell(size["state"]), statsL3Cell(size["commits"]), statsL3Cell(size["base"]), statsL3Cell(size["base_derived"])}
	for _, category := range []string{"code", "test", "docs", "generated"} {
		lines := size[category]
		if lines == nil {
			row = append(row, "", "", "")
			continue
		}
		object := statsL3Object(t, lines, path+"."+category)
		row = append(row, statsL3Cell(object["files"]), statsL3Cell(object["added"]), statsL3Cell(object["deleted"]))
	}
	if len(row) != 16 {
		t.Fatalf("%s size row has %d cells, want 16", path, len(row))
	}
	return row
}

func statsL3PhasesCell(t testing.TB, value any, path string) string {
	t.Helper()
	phases, ok := value.([]any)
	if !ok {
		t.Fatalf("%s = %v, want a JSON array", path, value)
	}
	type phaseCell struct {
		name string
		cell string
	}
	items := make([]phaseCell, 0, len(phases))
	for i, entry := range phases {
		phase := statsL3Object(t, entry, fmt.Sprintf("%s[%d]", path, i))
		name := statsL3Cell(phase["name"])
		items = append(items, phaseCell{
			name: name,
			cell: name + ":" + statsL3Cell(phase["seconds"]) + ":" + statsL3Cell(phase["count"]),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.cell
	}
	return strings.Join(out, " ")
}

func statsL3SummaryCSVRows(t testing.TB, summary map[string]any) [][]string {
	t.Helper()
	rows := make([][]string, 0, 75)
	counts := statsL3Object(t, summary["counts"], "summary.counts")
	for _, key := range []string{"landed", "completed", "withdrawn"} {
		rows = append(rows, []string{"counts." + key, "", "", statsL3Cell(counts[key])})
	}
	add := func(path string, value any) {
		stat := statsL3Object(t, value, path)
		rows = append(rows, []string{path, statsL3Cell(stat["median"]), statsL3Cell(stat["total"]), ""})
	}
	plan := statsL3Object(t, summary["plan"], "summary.plan")
	for _, key := range []string{"work_items", "longest_chain", "first_batch", "declared_items", "code_lines", "files"} {
		add("plan."+key, plan[key])
	}
	for _, prefix := range []string{"submitted", "landed"} {
		section := statsL3Object(t, summary[prefix], "summary."+prefix)
		add(prefix+".commits", section["commits"])
		for _, category := range []string{"code", "test", "docs", "generated"} {
			lines := statsL3Object(t, section[category], "summary."+prefix+"."+category)
			for _, key := range []string{"files", "added", "deleted"} {
				add(prefix+"."+category+"."+key, lines[key])
			}
		}
	}
	review := statsL3Object(t, summary["review"], "summary.review")
	for _, key := range []string{"rounds", "returned_items", "handled_items"} {
		add("review."+key, review[key])
	}
	phases := statsL3Object(t, summary["phases"], "summary.phases")
	names := make([]string, 0, len(phases))
	for name := range phases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		phase := statsL3Object(t, phases[name], "summary.phases."+name)
		add("phases."+name+".seconds", phase["seconds"])
		add("phases."+name+".count", phase["count"])
	}
	waits := statsL3Object(t, summary["waits"], "summary.waits")
	for _, kind := range []string{"answer", "load", "conflict", "external"} {
		wait := statsL3Object(t, waits[kind], "summary.waits."+kind)
		add("waits."+kind+".seconds", wait["seconds"])
		add("waits."+kind+".count", wait["count"])
	}
	blocked := statsL3Object(t, summary["blocked"], "summary.blocked")
	for _, key := range []string{"start", "board", "pending"} {
		add("blocked."+key, blocked[key])
	}
	tokens := statsL3Object(t, summary["tokens"], "summary.tokens")
	for _, key := range []string{"input", "output", "cache_read", "cache_creation", "links"} {
		add("tokens."+key, tokens[key])
	}
	return rows
}

func statsL3OriginsHeader() []string {
	return []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"issue_number", "issue_title", "issue_created_at", "landed_at",
		"introduced_by_state", "introduced_by_items", "introduced_by_unknown",
		"trace_state", "trace_detail", "trace_traced_at",
		"trace_fixes", "trace_units", "trace_unmatched",
		"status", "common",
		"dismissal_dismissed", "dismissal_reason", "dismissal_at",
	}
}

func statsL3MCPToolNames(t testing.TB, baseURL string) []string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatalf("build MCP tools/list request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /mcp tools/list response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list answered HTTP %d, want 200; body %s", resp.StatusCode, raw)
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
		t.Fatalf("decode tools/list response %s: %v", raw, err)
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
