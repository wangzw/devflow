package testkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	reportLimit         = 64 << 10
	reportLogTailLines  = 200
	reportNoticeSpace   = 128
	reportRedacted      = "[masked]"
	reportDatabasePath  = "state.db"
	reportServiceLogRel = "logs/devflow.log"
)

type reportSection struct {
	title string
	body  string
}

type reportDumpTB struct {
	testing.TB
	err error
}

func (r *reportDumpTB) Helper() {}

func (r *reportDumpTB) Fatalf(format string, args ...any) {
	r.err = fmt.Errorf(format, args...)
}

func (r *reportDumpTB) Errorf(format string, args ...any) {
	r.err = fmt.Errorf(format, args...)
}

func (h *Harness) trackSessionKey(key string) {
	if key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessionKeys == nil {
		h.sessionKeys = make(map[string]struct{})
	}
	h.sessionKeys[key] = struct{}{}
}

func (h *Harness) reportFailureOnCleanup() {
	h.mu.Lock()
	started := h.started
	h.mu.Unlock()
	if started && h.t.Failed() {
		h.reportFailure(nil)
	}
}

func (h *Harness) reportFailure(handle *gorm.DB) {
	sections, secrets := h.failureReportSections(handle)
	sections = redactReportSections(sections, secrets)
	h.t.Logf("%s", assembleFailureReport(sections))
}

func (h *Harness) failureReportSections(handle *gorm.DB) ([]reportSection, map[string]struct{}) {
	secrets := map[string]struct{}{sandbox.Token: {}}
	h.mu.Lock()
	for key := range h.sessionKeys {
		if key != "" {
			secrets[key] = struct{}{}
		}
	}
	h.mu.Unlock()

	db := handle
	owned := false
	var dbBody string
	if db == nil {
		path := filepath.Join(h.dataDir, reportDatabasePath)
		if _, err := os.Stat(path); err == nil {
			opened, openErr := openHarnessDB(path)
			if openErr == nil {
				db = opened
				owned = true
			} else {
				dbBody = fmt.Sprintf("testkit: opening the service database for failure output: %v\n", openErr)
			}
		} else {
			dbBody = fmt.Sprintf("testkit: service database unavailable for failure output: %v\n", err)
		}
	}
	var diagnostics []string
	if db != nil {
		keys, keyDiagnostics := reportDatabaseSessionKeys(db)
		diagnostics = keyDiagnostics
		for _, key := range keys {
			if key != "" {
				secrets[key] = struct{}{}
			}
		}
		dumper := &reportDumpTB{TB: h.t}
		dbBody = dbtest.Dump(dumper, db)
		if dumper.err != nil {
			dbBody += fmt.Sprintf("testkit: dumping the service database: %v\n", dumper.err)
		}
		if len(diagnostics) > 0 {
			dbBody = "testkit: collecting session keys for redaction:\n" +
				strings.Join(diagnostics, "\n") + "\n" + dbBody
		}
		if dbBody == "" {
			dbBody = "(empty)\n"
		}
		if owned {
			_ = closeHarnessDB(db)
		}
	}

	sections := []reportSection{
		{title: "database dump (dbtest.Dump)", body: dbBody},
		{title: "FakeGitHub requests", body: formatReportGitHubRequests(h.github.Requests())},
		{title: "service log (last 200 lines)", body: h.serviceLogTail()},
	}
	if stderr := strings.TrimRight(h.stderr.String(), "\n"); strings.TrimSpace(stderr) != "" {
		sections = append(sections, reportSection{title: "service stderr", body: stderr + "\n"})
	}
	return sections, secrets
}

func reportDatabaseSessionKeys(db *gorm.DB) ([]string, []string) {
	var tableRows []struct {
		Name string
	}
	if err := db.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('sessions', 'displaced_keys')`).Scan(&tableRows).Error; err != nil {
		return nil, []string{fmt.Sprintf("testkit: listing session tables: %v", err)}
	}
	tables := make([]string, 0, len(tableRows))
	for _, row := range tableRows {
		tables = append(tables, row.Name)
	}
	sort.Strings(tables)
	var keys []string
	var diagnostics []string
	for _, table := range tables {
		var rows []struct {
			Key string
		}
		if err := db.Raw("SELECT `key` AS `key` FROM " + table).Scan(&rows).Error; err != nil {
			diagnostics = append(diagnostics, fmt.Sprintf("testkit: reading session keys from table %s: %v", table, err))
			continue
		}
		for _, row := range rows {
			if row.Key != "" {
				keys = append(keys, row.Key)
			}
		}
	}
	return keys, diagnostics
}

func formatReportGitHubRequests(requests []fakegithub.Request) string {
	if len(requests) == 0 {
		return "(no requests)\n"
	}
	var b strings.Builder
	for _, req := range requests {
		fmt.Fprintf(&b, "%s %s", req.Method, req.Path)
		if req.Query != "" {
			fmt.Fprintf(&b, "?%s", req.Query)
		}
		fmt.Fprintf(&b, " -> %d modelled=%t at=%s", req.Status, req.Modelled, req.At.Format(time.RFC3339Nano))
		if len(req.Header) > 0 {
			if raw, err := json.Marshal(req.Header); err == nil {
				fmt.Fprintf(&b, " headers=%s", raw)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (h *Harness) serviceLogTail() string {
	path := filepath.Join(h.dataDir, filepath.FromSlash(reportServiceLogRel))
	//nolint:gosec // G304: the log path is built from the Harness data directory and a fixed relative path.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "(no service log)\n"
		}
		return fmt.Sprintf("testkit: reading the service log for failure output: %v\n", err)
	}
	if len(data) == 0 {
		return "(service log is empty)\n"
	}
	text := strings.TrimSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > reportLogTailLines {
		lines = lines[len(lines)-reportLogTailLines:]
	}
	return strings.Join(lines, "\n") + "\n"
}

func redactReportSections(sections []reportSection, secrets map[string]struct{}) []reportSection {
	patterns := make(map[string]struct{})
	for secret := range secrets {
		for _, variant := range reportSecretVariants(secret) {
			if variant != "" && variant != reportRedacted {
				patterns[variant] = struct{}{}
			}
		}
	}
	list := make([]string, 0, len(patterns))
	for pattern := range patterns {
		list = append(list, pattern)
	}
	sort.Slice(list, func(i, j int) bool {
		if len(list[i]) != len(list[j]) {
			return len(list[i]) > len(list[j])
		}
		return list[i] < list[j]
	})
	pairs := make([]string, 0, len(list)*2)
	for _, pattern := range list {
		pairs = append(pairs, pattern, reportRedacted)
	}
	replacer := strings.NewReplacer(pairs...)
	for i := range sections {
		sections[i].body = replacer.Replace(sections[i].body)
	}
	return sections
}

func reportSecretVariants(secret string) []string {
	if secret == "" {
		return nil
	}
	seen := map[string]struct{}{secret: {}}
	variants := []string{secret}
	add := func(value string) {
		if value == "" {
			return
		}
		if _, ok := seen[value]; ok {
			return
		}
		seen[value] = struct{}{}
		variants = append(variants, value)
	}
	if quoted := strconv.Quote(secret); len(quoted) >= 2 {
		add(quoted[1 : len(quoted)-1])
	}
	if raw, err := json.Marshal(secret); err == nil && len(raw) >= 2 {
		add(string(raw[1 : len(raw)-1]))
	}
	return variants
}

func assembleFailureReport(sections []reportSection) string {
	headings := make([]string, len(sections))
	headerBytes := 0
	for i, section := range sections {
		headings[i] = "testkit: failure output: " + section.title + "\n"
		headerBytes += len(headings[i])
		if i > 0 {
			headerBytes++
		}
	}
	bodyBytes := 0
	for _, section := range sections {
		bodyBytes += len(section.body)
	}
	if headerBytes+bodyBytes <= reportLimit {
		return joinReportSections(sections, headings, nil)
	}

	overhead := headerBytes + reportNoticeSpace*len(sections)
	remaining := reportLimit - overhead
	if remaining < 0 {
		remaining = 0
	}
	allocations := allocateReportBodies(sections, remaining)
	bodies := make([]string, len(sections))
	for i, section := range sections {
		body := section.body
		if len(body) <= allocations[i] {
			bodies[i] = body
			continue
		}
		keep := allocations[i]
		if keep > len(body) {
			keep = len(body)
		}
		start := len(body) - keep
		for start < len(body) && !utf8.RuneStart(body[start]) {
			start++
		}
		dropped := start
		notice := fmt.Sprintf("testkit: truncated %d bytes from the beginning\n", dropped)
		bodies[i] = notice + body[start:]
	}
	return joinReportSections(sections, headings, bodies)
}

func allocateReportBodies(sections []reportSection, budget int) []int {
	alloc := make([]int, len(sections))
	pending := make([]int, len(sections))
	for i := range pending {
		pending[i] = i
	}
	remaining := budget
	for len(pending) > 0 {
		share := remaining / len(pending)
		if share < 0 {
			share = 0
		}
		var next []int
		allocated := false
		for _, i := range pending {
			if len(sections[i].body) <= share {
				alloc[i] = len(sections[i].body)
				remaining -= alloc[i]
				allocated = true
			} else {
				next = append(next, i)
			}
		}
		if !allocated {
			for _, i := range pending {
				alloc[i] = share
			}
			break
		}
		pending = next
	}
	return alloc
}

func joinReportSections(sections []reportSection, headings, bodies []string) string {
	var b strings.Builder
	for i := range sections {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(headings[i])
		if bodies != nil {
			b.WriteString(bodies[i])
		} else {
			b.WriteString(sections[i].body)
		}
	}
	return b.String()
}
