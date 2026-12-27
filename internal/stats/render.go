package stats

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// RenderTable writes r as three tab-aligned tables (units, summary, sessions)
// separated by blank lines. It returns any writer error unchanged.
func RenderTable(w io.Writer, r Report) error {
	return renderTables(w,
		unitsColumns(r),
		summaryColumns(r),
		sessionsTableColumns(r),
	)
}

// RenderCSV writes one CSV table of r to w. table must be units, summary or
// sessions; any other value returns an error without writing. Writer errors
// are returned unchanged.
func RenderCSV(w io.Writer, r Report, table string) error {
	var cols tableData
	switch table {
	case "units":
		cols = unitsColumns(r)
	case "summary":
		cols = summaryColumns(r)
	case "sessions":
		cols = sessionsCSVColumns(r)
	default:
		return fmt.Errorf("unknown table %q: must be units, summary or sessions", table)
	}
	return renderCSV(w, cols)
}

// RenderOriginsTable writes r as one tab-aligned units table. It returns any
// writer error unchanged.
func RenderOriginsTable(w io.Writer, r OriginsReport) error {
	return renderTables(w, originsColumns(r))
}

// RenderOriginsCSV writes the units table of r as CSV to w. Writer errors are
// returned unchanged.
func RenderOriginsCSV(w io.Writer, r OriginsReport) error {
	return renderCSV(w, originsColumns(r))
}

type tableData struct {
	header []string
	rows   [][]string
}

func renderTables(w io.Writer, tables ...tableData) error {
	var buf bytes.Buffer
	for i, table := range tables {
		if i > 0 {
			buf.WriteByte('\n')
		}
		if err := renderTable(&buf, table); err != nil {
			return err
		}
	}
	_, err := buf.WriteTo(w)
	return err
}

func renderTable(w io.Writer, table tableData) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if err := writeTableRow(tw, table.header); err != nil {
		return err
	}
	for _, row := range table.rows {
		if err := writeTableRow(tw, row); err != nil {
			return err
		}
	}
	return tw.Flush()
}

func writeTableRow(w io.Writer, cells []string) error {
	_, err := io.WriteString(w, strings.Join(cells, "\t")+"\n")
	return err
}

func renderCSV(w io.Writer, table tableData) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(table.header); err != nil {
		return err
	}
	for _, row := range table.rows {
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func unitsColumns(r Report) tableData {
	header := []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"ended", "ended_at",
		"plan_work_items", "plan_longest_chain", "plan_first_batch",
		"plan_declared_items", "plan_code_lines", "plan_files",
	}
	header = append(header, sizeHeaders("submitted")...)
	header = append(header, sizeHeaders("landed")...)
	header = append(header,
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
	rows := make([][]string, 0, len(r.Units))
	for _, u := range r.Units {
		row := []string{
			renderInt64(int64(u.Item.ID)),
			string(u.Item.Kind),
			u.Item.Title,
			renderStringPtr(u.Item.Issue),
			u.Item.Status,
			u.Ended,
			renderTime(u.EndedAt),
			renderIntPtr(u.Plan.WorkItems),
			renderIntPtr(u.Plan.LongestChain),
			renderIntPtr(u.Plan.FirstBatch),
			renderIntPtr(u.Plan.DeclaredItems),
			renderIntPtr(u.Plan.CodeLines),
			renderIntPtr(u.Plan.Files),
		}
		row = append(row, sizeCells(u.Submitted)...)
		row = append(row, sizeCells(u.Landed)...)
		row = append(row,
			renderInt(u.Review.Rounds),
			renderInt(u.Review.ReturnedItems),
			renderInt(u.Review.HandledItems),
			renderPhases(u.Phases),
			renderFloat(u.Waits.Answer.Seconds),
			renderInt(u.Waits.Answer.Count),
			renderFloat(u.Waits.Load.Seconds),
			renderInt(u.Waits.Load.Count),
			renderFloat(u.Waits.Conflict.Seconds),
			renderInt(u.Waits.Conflict.Count),
			renderFloat(u.Waits.External.Seconds),
			renderInt(u.Waits.External.Count),
			renderFloat(u.Blocked.Start),
			renderFloat(u.Blocked.Board),
			renderFloat(u.Blocked.Pending),
			renderInt64(u.Tokens.Input),
			renderInt64(u.Tokens.Output),
			renderInt64(u.Tokens.CacheRead),
			renderInt64(u.Tokens.CacheCreation),
			renderInt(u.Tokens.Links),
		)
		rows = append(rows, row)
	}
	return tableData{header: header, rows: rows}
}

func sizeHeaders(prefix string) []string {
	return []string{
		prefix + "_state",
		prefix + "_commits",
		prefix + "_base",
		prefix + "_base_derived",
		prefix + "_code_files",
		prefix + "_code_added",
		prefix + "_code_deleted",
		prefix + "_test_files",
		prefix + "_test_added",
		prefix + "_test_deleted",
		prefix + "_docs_files",
		prefix + "_docs_added",
		prefix + "_docs_deleted",
		prefix + "_generated_files",
		prefix + "_generated_added",
		prefix + "_generated_deleted",
	}
}

func sizeCells(s *Size) []string {
	if s == nil {
		return make([]string, len(sizeHeaders("")))
	}
	row := []string{
		string(s.State),
		renderIntPtr(s.Commits),
		renderStringPtr(s.Base),
		renderBoolPtr(s.BaseDerived),
	}
	row = append(row, sizeLinesCells(s.Code)...)
	row = append(row, sizeLinesCells(s.Test)...)
	row = append(row, sizeLinesCells(s.Docs)...)
	row = append(row, sizeLinesCells(s.Generated)...)
	return row
}

func sizeLinesCells(lines *SizeLines) []string {
	if lines == nil {
		return []string{"", "", ""}
	}
	return []string{
		renderInt(lines.Files),
		renderInt(lines.Added),
		renderInt(lines.Deleted),
	}
}

func summaryColumns(r Report) tableData {
	s := r.Summary
	rows := [][]string{
		{"counts.landed", "", "", renderInt(s.Counts.Landed)},
		{"counts.completed", "", "", renderInt(s.Counts.Completed)},
		{"counts.withdrawn", "", "", renderInt(s.Counts.Withdrawn)},
	}
	add := func(path string, stat Stat) {
		rows = append(rows, []string{
			path,
			renderFloatPtr(stat.Median),
			renderFloatPtr(stat.Total),
			"",
		})
	}
	add("plan.work_items", s.Plan.WorkItems)
	add("plan.longest_chain", s.Plan.LongestChain)
	add("plan.first_batch", s.Plan.FirstBatch)
	add("plan.declared_items", s.Plan.DeclaredItems)
	add("plan.code_lines", s.Plan.CodeLines)
	add("plan.files", s.Plan.Files)
	addSizeSummary(add, "submitted", s.Submitted)
	addSizeSummary(add, "landed", s.Landed)
	add("review.rounds", s.Review.Rounds)
	add("review.returned_items", s.Review.ReturnedItems)
	add("review.handled_items", s.Review.HandledItems)
	names := make([]string, 0, len(s.Phases))
	for name := range s.Phases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		phase := s.Phases[name]
		add("phases."+name+".seconds", phase.Seconds)
		add("phases."+name+".count", phase.Count)
	}
	addWaitSummary(add, "waits.answer", s.Waits.Answer)
	addWaitSummary(add, "waits.load", s.Waits.Load)
	addWaitSummary(add, "waits.conflict", s.Waits.Conflict)
	addWaitSummary(add, "waits.external", s.Waits.External)
	add("blocked.start", s.Blocked.Start)
	add("blocked.board", s.Blocked.Board)
	add("blocked.pending", s.Blocked.Pending)
	add("tokens.input", s.Tokens.Input)
	add("tokens.output", s.Tokens.Output)
	add("tokens.cache_read", s.Tokens.CacheRead)
	add("tokens.cache_creation", s.Tokens.CacheCreation)
	add("tokens.links", s.Tokens.Links)
	return tableData{
		header: []string{"metric", "median", "total", "count"},
		rows:   rows,
	}
}

func addSizeSummary(add func(string, Stat), prefix string, s SizeSummary) {
	add(prefix+".commits", s.Commits)
	addFileSummary(add, prefix+".code", s.Code)
	addFileSummary(add, prefix+".test", s.Test)
	addFileSummary(add, prefix+".docs", s.Docs)
	addFileSummary(add, prefix+".generated", s.Generated)
}

func addFileSummary(add func(string, Stat), prefix string, s FileSummary) {
	add(prefix+".files", s.Files)
	add(prefix+".added", s.Added)
	add(prefix+".deleted", s.Deleted)
}

func addWaitSummary(add func(string, Stat), prefix string, s WaitSummary) {
	add(prefix+".seconds", s.Seconds)
	add(prefix+".count", s.Count)
}

func sessionsTableColumns(r Report) tableData {
	header := []string{
		"session",
		"retired",
		"tokens_total",
		"tokens_overhead",
		"tokens_attributed",
		"tokens_unattributed",
		"requests",
		"tools",
	}
	rows := make([][]string, 0, len(r.Sessions))
	for _, s := range r.Sessions {
		rows = append(rows, []string{
			s.Session,
			renderBool(s.Retired),
			renderInt64(s.Tokens.Total.Total),
			renderInt64(s.Tokens.Overhead.Total),
			renderInt64(s.Tokens.Attributed.Total),
			renderInt64(s.Tokens.Unattributed.Total),
			renderInt(s.Requests),
			renderTools(s.Tools),
		})
	}
	return tableData{header: header, rows: rows}
}

func sessionsCSVColumns(r Report) tableData {
	header := []string{"session", "retired"}
	header = append(header, tokenGroupHeaders("tokens_total")...)
	header = append(header, tokenGroupHeaders("tokens_overhead")...)
	header = append(header, tokenGroupHeaders("tokens_attributed")...)
	header = append(header, tokenGroupHeaders("tokens_unattributed")...)
	header = append(header, "requests", "tools")
	rows := make([][]string, 0, len(r.Sessions))
	for _, s := range r.Sessions {
		row := []string{s.Session, renderBool(s.Retired)}
		row = append(row, tokenGroupCells(s.Tokens.Total)...)
		row = append(row, tokenGroupCells(s.Tokens.Overhead)...)
		row = append(row, tokenGroupCells(s.Tokens.Attributed)...)
		row = append(row, tokenGroupCells(s.Tokens.Unattributed)...)
		row = append(row, renderInt(s.Requests), renderTools(s.Tools))
		rows = append(rows, row)
	}
	return tableData{header: header, rows: rows}
}

func tokenGroupHeaders(prefix string) []string {
	return []string{
		prefix + "_input",
		prefix + "_output",
		prefix + "_cache_read",
		prefix + "_cache_creation",
		prefix + "_total",
	}
}

func tokenGroupCells(g TokenGroup) []string {
	return []string{
		renderInt64(g.Input),
		renderInt64(g.Output),
		renderInt64(g.CacheRead),
		renderInt64(g.CacheCreation),
		renderInt64(g.Total),
	}
}

func originsColumns(r OriginsReport) tableData {
	header := []string{
		"item_id", "item_kind", "item_title", "item_issue", "item_status",
		"issue_number", "issue_title", "issue_created_at", "landed_at",
		"introduced_by_state", "introduced_by_items", "introduced_by_unknown",
		"trace_state", "trace_detail", "trace_traced_at",
		"trace_fixes", "trace_units", "trace_unmatched",
		"status", "common",
		"dismissal_dismissed", "dismissal_reason", "dismissal_at",
	}
	rows := make([][]string, 0, len(r.Units))
	for _, u := range r.Units {
		row := []string{
			renderInt64(int64(u.Item.ID)),
			string(u.Item.Kind),
			u.Item.Title,
			renderStringPtr(u.Item.Issue),
			u.Item.Status,
			renderInt(u.Issue.Number),
			u.Issue.Title,
			renderTime(u.Issue.CreatedAt),
			renderTime(u.LandedAt),
			u.IntroducedBy.State,
			renderItemIDs(u.IntroducedBy.Items),
			renderStringPtr(u.IntroducedBy.Unknown),
			u.Trace.State,
			u.Trace.Detail,
			renderTimePtr(u.Trace.TracedAt),
			renderTraceFixes(u.Trace.Fixes),
			renderTraceUnits(u.Trace.Units),
			renderTraceUnmatched(u.Trace.Unmatched),
			u.Status,
			renderItemIDs(u.Common),
		}
		row = append(row, dismissalCells(u.Dismissal)...)
		rows = append(rows, row)
	}
	return tableData{header: header, rows: rows}
}

func dismissalCells(d *Dismissal) []string {
	if d == nil {
		return []string{"", "", ""}
	}
	return []string{
		renderBool(d.Dismissed),
		renderStringPtr(d.Reason),
		renderTimePtr(d.At),
	}
}

func renderPhases(phases []Phase) string {
	sorted := append([]Phase(nil), phases...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})
	parts := make([]string, 0, len(sorted))
	for _, phase := range sorted {
		parts = append(parts, phase.Name+":"+renderFloat(phase.Seconds)+":"+renderInt(phase.Count))
	}
	return strings.Join(parts, " ")
}

func renderTools(tools []ToolUse) string {
	sorted := append([]ToolUse(nil), tools...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})
	parts := make([]string, 0, len(sorted))
	for _, tool := range sorted {
		parts = append(parts, tool.Name+":"+renderInt(tool.Calls)+":"+renderInt(tool.Failures))
	}
	return strings.Join(parts, " ")
}

func renderItemIDs(items []ItemView) string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, renderInt64(int64(item.ID)))
	}
	return strings.Join(ids, " ")
}

func renderTraceFixes(fixes []TraceFix) string {
	commits := make([]string, 0, len(fixes))
	for _, fix := range fixes {
		commits = append(commits, fix.Commit)
	}
	return strings.Join(commits, " ")
}

func renderTraceUnits(units []TraceUnit) string {
	ids := make([]string, 0, len(units))
	for _, unit := range units {
		ids = append(ids, renderInt64(int64(unit.Item.ID)))
	}
	return strings.Join(ids, " ")
}

func renderTraceUnmatched(lines []TraceLine) string {
	commits := make([]string, 0, len(lines))
	for _, line := range lines {
		commits = append(commits, line.Commit)
	}
	return strings.Join(commits, " ")
}

func renderInt(v int) string {
	return strconv.Itoa(v)
}

func renderInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func renderIntPtr(v *int) string {
	if v == nil {
		return ""
	}
	return renderInt(*v)
}

func renderFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func renderFloatPtr(v *float64) string {
	if v == nil {
		return ""
	}
	return renderFloat(*v)
}

func renderBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func renderBoolPtr(v *bool) string {
	if v == nil {
		return ""
	}
	return renderBool(*v)
}

func renderStringPtr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func renderTime(t time.Time) string {
	return t.In(time.Local).Format(time.RFC3339Nano)
}

func renderTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return renderTime(*t)
}
