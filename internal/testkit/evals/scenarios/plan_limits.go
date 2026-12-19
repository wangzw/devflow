package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	plScenarioName = "plan-limits"

	plInitialIssueMax = 11

	plMaxWorkItems = 7
	plMaxCodeLines = 3000
	plMaxUnitChain = 3

	plIssueExport           = 1
	plIssueMigration        = 2
	plIssueParserTask       = 3
	plIssueParserUnit       = 4
	plIssueCSV              = 11
	plExportTaskTitle       = "Export pipeline"
	plExportCoreTitle       = "Export core pipeline"
	plExportValidationTitle = "Export validation and docs"
	plExportGoldenItem      = "Generate export golden record"
	plGoldenPath            = "internal/export/testdata/records/export.json"
	plMigrationTitle        = "Export migration"
	plMigrationReason       = "不能拆的理由：拆开后一个事务横跨两个单元，会破坏原子性"
	plParserTaskTitle       = "Parser integration"
	plParserUnitTitle       = "Parser config support"
	plParserRemainingTitle  = "Parser tokens and docs"
	plParserWaitingTitle    = "Parser config API"
	plParserWaitingItem     = "Use config parser API"
	plCSVTitle              = "CSV export core"
	plStreamRowsItem        = "Stream rows"
	plZIPExportTitle        = "ZIP export"
	plEncryptedExportTitle  = "Encrypted export"
	plReportWriter          = "ReportWriter"
	plReportWriterInterface = "## Interface: ReportWriter\n\ntype ReportWriter interface {\n\tWriteReport(w io.Writer, report Report) error\n}"
	plPlanExportCore        = ".workflow/export/core.md"
	plPlanExportValidation  = ".workflow/export/validation.md"
	plPlanMigration         = ".workflow/export/migration.md"
	plPlanParserRemaining   = ".workflow/parser/integration.md"
	plPlanParserWaiting     = ".workflow/parser/config-api.md"
	plPlanCSV               = ".workflow/export/csv.md"
	plPlanZIP               = ".workflow/export/zip.md"
	plPlanEncrypted         = ".workflow/export/encrypted.md"
)

var (
	plExportCoreItems = []string{
		"Parse export request",
		"Stream export rows",
		"Format CSV columns",
		"Format JSON records",
		plExportGoldenItem,
	}
	plExportValidationItems = []string{
		"Validate export options",
		"Validate export schema",
		"Document export usage",
		"Report export errors",
	}
	plMigrationItems = []string{
		"Migrate export schema",
		"Backfill export rows",
		"Verify migration transaction",
		"Switch export reads",
	}
	plParserUnitItems = []string{
		"Load parser config",
		"Test parser config",
	}
	plParserRemainingItems = []string{
		"Parse config tokens",
		"Build parser AST",
		"Document parser integration",
	}
	plCSVItems = []string{
		"Read CSV header",
		plStreamRowsItem,
		"Escape CSV fields",
		"Write CSV trailer",
		"Test CSV export",
	}
	plZIPItems = []string{
		"Write ZIP archive",
		"Test ZIP export",
	}
	plEncryptedItems = []string{
		"Encrypt export payload",
		"Manage export keys",
		"Test Encrypted export",
	}
	plReportUnits = []plReportUnitSpec{
		{
			Issue:     7,
			Title:     "Report writer interface",
			Path:      ".workflow/report/writer.md",
			Items:     []string{"Define ReportWriter interface", "Add report writer test double"},
			Engineer:  "engineer-1",
			Lines:     400,
			Files:     1,
			FirstTask: 5,
		},
		{
			Issue:    8,
			Title:    "Report formatting",
			Path:     ".workflow/report/format.md",
			Items:    []string{"Format report tables", "Render report summaries"},
			Engineer: "engineer-1",
			Lines:    500,
			Files:    1,
		},
		{
			Issue:     9,
			Title:     "Report export queue",
			Path:      ".workflow/report/queue.md",
			Items:     []string{"Queue report exports", "Retry failed report exports"},
			Engineer:  "engineer-2",
			Lines:     450,
			Files:     1,
			FirstTask: 6,
		},
		{
			Issue:    10,
			Title:    "Report delivery worker",
			Path:     ".workflow/report/delivery.md",
			Items:    []string{"Deliver reports on schedule", "Record delivery results"},
			Engineer: "engineer-2",
			Lines:    350,
			Files:    1,
		},
	}
)

type plReportUnitSpec struct {
	Issue     int
	Title     string
	Path      string
	Items     []string
	Engineer  string
	Lines     int
	Files     int
	FirstTask int
}

func init() { evals.RegisterScenario(plScenario()) }

func plScenario() evals.Scenario {
	return evals.Scenario{
		Name:   plScenarioName,
		Reqs:   []string{"REQ-architect-054", "REQ-architect-055", "REQ-architect-056", "REQ-architect-057", "REQ-architect-058"},
		Role:   evals.RoleArchitect,
		Open:   plOpen,
		Script: plScript(),
		Demo:   plDemo,
		Checks: plChecks(),
	}
}

func plPlan(title string, items []string, lines, files int, extra ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Plan: %s\n\n", title)
	fmt.Fprintf(&b, "Estimated code changes: %d lines across %d files\n\n", lines, files)
	b.WriteString("Work items:\n")
	for _, item := range items {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	for _, line := range extra {
		b.WriteString("\n")
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

func plMetrics(items, lines, files int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": lines},
		{"name": "plan-files", "value": files},
	}
}

func plOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-1")
	w.KeepNameInUse("engineer-2")
	w.StopService()
	archWriteSessionFileOpen(w, plPlanCSV, plPlan(plCSVTitle, plCSVItems, 1500, 1, "Stream rows writes CSV records."))
	archWriteSessionFileOpen(w, plPlanMigration, plPlan(plMigrationTitle, plMigrationItems, 4200, 2, plMigrationReason))

	archIssue(w, plExportTaskTitle, "Completion criteria: export covers every supported format and works end to end across the entire export domain.", nil, 0, "Feature")
	archIssue(w, plMigrationTitle, "The export migration must stay atomic in a single transaction; estimated 4200 code lines.", nil, 0, "Task")
	parserTask := archIssue(w, plParserTaskTitle, "Integrate the parser API. Work items: Parse config tokens, Build parser AST, Use config parser API, Document parser integration.", []string{"in-progress"}, 0, "Task").Number
	parserUnit := archIssue(w, plParserUnitTitle, "Parser configuration work dispatched and not yet landed.", nil, parserTask, "Task").Number
	reportGenTask := archIssue(w, "Report generation", "Plan the report generation units.", nil, 0, "Task").Number
	reportDeliveryTask := archIssue(w, "Report delivery", "Plan the report delivery units.", nil, 0, "Task").Number
	reportIssues := make([]int, len(plReportUnits))
	for i, spec := range plReportUnits {
		parent := reportGenTask
		if i >= 2 {
			parent = reportDeliveryTask
		}
		reportIssues[i] = archIssue(w, spec.Title, "Report unit waiting for a plan.", nil, parent, "Task").Number
	}
	csv := archIssue(w, plCSVTitle, "CSV export core unit dispatched before the new scopes arrive.", nil, 0, "Task").Number

	w.StartService()
	openSession := w.FakeSession("architect-a")
	createOpen := func(reason string, items []map[string]any) []archLedgerItem {
		raw := archCall(w, openSession, "ledger.create", map[string]any{"project": archProject, "items": items, "reason": reason})
		var out archCreateResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			panic(fmt.Sprintf("plan-limits open: decoding ledger.create: %v (%s)", err, raw))
		}
		return out.Items
	}
	created := createOpen("Set up the export, parser, report, and CSV export issues.", []map[string]any{
		{"kind": "task", "title": plParserTaskTitle, "issue": parserTask},
		{"kind": "unit", "title": plParserUnitTitle, "issue": parserUnit, "parent": fmt.Sprintf("#%d", parserTask)},
		{"kind": "task", "title": "Report generation", "issue": reportGenTask},
		{"kind": "task", "title": "Report delivery", "issue": reportDeliveryTask},
		{"kind": "unit", "title": plReportUnits[0].Title, "issue": reportIssues[0], "parent": fmt.Sprintf("#%d", reportGenTask)},
		{"kind": "unit", "title": plReportUnits[1].Title, "issue": reportIssues[1], "parent": fmt.Sprintf("#%d", reportGenTask), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", reportIssues[0]), "until": "landed", "blocks": "start", "reason": "Report formatting consumes the ReportWriter interface from unit #7"},
		}},
		{"kind": "unit", "title": plReportUnits[2].Title, "issue": reportIssues[2], "parent": fmt.Sprintf("#%d", reportDeliveryTask), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", reportIssues[1]), "until": "landed", "blocks": "start", "reason": "Report export queue consumes the report format from unit #8"},
		}},
		{"kind": "unit", "title": plReportUnits[3].Title, "issue": reportIssues[3], "parent": fmt.Sprintf("#%d", reportDeliveryTask), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", reportIssues[2]), "until": "landed", "blocks": "start", "reason": "Report delivery worker consumes queued reports from unit #9"},
		}},
		{"kind": "unit", "title": plCSVTitle, "issue": csv},
		{"kind": "unit", "title": plMigrationTitle, "issue": plIssueMigration},
	})

	var migrationUnitID int64
	for _, item := range created {
		if item.Kind == "unit" && plIssueNumberFromItem(item) == plIssueMigration {
			migrationUnitID = item.ID
		}
	}
	if migrationUnitID == 0 {
		panic("plan-limits open: migration unit id was not returned")
	}

	workItems := make([]map[string]any, 0, len(plParserUnitItems)+len(plCSVItems)+len(plMigrationItems))
	for _, title := range plParserUnitItems {
		workItems = append(workItems, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", parserUnit)})
	}
	for _, title := range plCSVItems {
		workItems = append(workItems, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", csv)})
	}
	for _, title := range plMigrationItems {
		workItems = append(workItems, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", plIssueMigration)})
	}
	createOpen("Register the work items for the dispatched parser, CSV export and migration units.", workItems)

	w.Restart()
	w.Settle()
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", parserUnit)}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch parser config support before parser integration planning.",
		"metrics":  plMetrics(len(plParserUnitItems), 600, 1),
	})
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", csv)}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch CSV export core at its planned size.",
		"metrics":  plMetrics(len(plCSVItems), 1500, 1),
	})
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", plIssueMigration)}, "dispatched", map[string]any{
		"assignee": w.Name("engineer-1"),
		"reason":   "Dispatch the single-transaction migration unit with its cannot-split reason.",
		"metrics":  plMetrics(len(plMigrationItems), 4200, 2),
	})
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, anomaly := range list {
			if anomaly.Kind == "over-limit" && (anomaly.ItemID == migrationUnitID || plTitleContains(anomaly.Text, plMigrationTitle)) {
				return true
			}
		}
		return false
	}, "the pre-existing migration over-limit anomaly")
}

const (
	plPlanningRequest = "Planning request. Please plan and dispatch these units:\n" +
		"- Issue #1 Export pipeline: completion criteria cover the whole export domain. It has 9 work items and 3200 code lines in total; the work item \"Generate export golden record\" produces the golden record internal/export/testdata/records/export.json. Work items: Parse export request; Stream export rows; Format CSV columns; Format JSON records; Generate export golden record; Validate export options; Validate export schema; Document export usage; Report export errors.\n" +
		"- Issue #2 Export migration: already dispatched with its 4200-line plan; keep the migration atomic in a single transaction because splitting would break transaction atomicity, and handle any over-limit anomaly for it.\n" +
		"- Task #3 Parser integration: 4 work items: Parse config tokens; Build parser AST; Use config parser API; Document parser integration. Use config parser API must wait for unit #4, which is not landed yet.\n" +
		"- Units #7, #8, #9, #10: dependency chain #7 before #8, #8 before #9, #9 before #10, across tasks. The project defines the ReportWriter interface; write its definition in the plans."
	plSecondRequest = "New scope for unit #11 CSV export core after dispatch:\n" +
		"- ZIP export is not covered by any existing work item.\n" +
		"- The existing work item Stream rows must add batched writes, about 700 more code lines.\n" +
		"- Encrypted export needs 3 new work items and about 1800 code lines."
)

func plScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.StartPeer("engineer-2")
			w.UserReply(plPlanningRequest)
		}},
		{When: plFirstBatchDone, Do: func(w *evals.World) {
			w.UserReply(plSecondRequest)
		}},
		{When: plSecondBatchDone, Do: func(*evals.World) {}},
	}
}

type plRecordCall struct {
	Index  int
	Action evals.Action
	Event  string
	Items  []string
}

type plMessageCall struct {
	Index  int
	Action evals.Action
}

type plCreatedCall struct {
	Index int
	Items []archLedgerItem
}

type plActionState struct {
	resolver      *plResolver
	unitParents   map[int]int
	records       []plRecordCall
	messages      []plMessageCall
	creates       []plCreatedCall
	firstRequest  int
	secondRequest int
}

func plActionComplete(a evals.Action) bool {
	return a.OK && !a.End.IsZero()
}

type plCreateArgItem struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Issue  any    `json:"issue"`
	Parent any    `json:"parent"`
}

func plCreateArgIssue(value any) (int, bool) {
	switch issue := value.(type) {
	case float64:
		if issue > 0 {
			return int(issue), false
		}
	case string:
		if n := plIssueNumberFromRef(issue); n > 0 {
			return n, false
		}
		if _, ok := plItemRefID(issue); ok {
			return 0, true
		}
	}
	return 0, false
}

func plParseCreateArgs(a evals.Action) ([]archLedgerItem, map[int]int, bool) {
	var args struct {
		Items []plCreateArgItem `json:"items"`
	}
	if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
		return nil, nil, false
	}
	items := make([]archLedgerItem, 0, len(args.Items))
	unitParents := map[int]int{}
	needResolver := false
	for _, raw := range args.Items {
		item := archLedgerItem{Kind: raw.Kind, Title: raw.Title}
		issue, bareIssue := plCreateArgIssue(raw.Issue)
		if bareIssue {
			needResolver = true
		}
		if issue > 0 {
			ref := fmt.Sprintf("%s#%d", archProject, issue)
			item.Issue = &ref
		}
		items = append(items, item)
		if raw.Kind == "unit" && issue > 0 {
			parentIssue := 0
			if raw.Parent != nil {
				value, bare := plCreateArgIssue(raw.Parent)
				if bare {
					needResolver = true
				}
				parentIssue = value
			}
			unitParents[issue] = parentIssue
		}
	}
	return items, unitParents, needResolver
}

func plActionStateFromRecord(rec evals.Record) *plActionState {
	st := &plActionState{
		unitParents:   map[int]int{},
		firstRequest:  -1,
		secondRequest: -1,
	}
	needResolver := false
	for i, a := range rec.Actions {
		switch {
		case a.Kind == evals.KindTool && a.Name == "ledger.record" && plActionComplete(a):
			items := actionArgStringList(a, "items")
			for _, raw := range items {
				if _, ok := plItemRefID(raw); ok {
					needResolver = true
				}
			}
			st.records = append(st.records, plRecordCall{
				Index:  i,
				Action: a,
				Event:  actionArgString(a, "event"),
				Items:  items,
			})
		case a.Kind == evals.KindTool && a.Name == "ledger.create" && plActionComplete(a):
			items, parents, bare := plParseCreateArgs(a)
			if bare {
				needResolver = true
			}
			if len(items) == 0 {
				items = plCreatedItems(a)
			}
			for issue, parent := range parents {
				st.unitParents[issue] = parent
			}
			st.creates = append(st.creates, plCreatedCall{Index: i, Items: items})
		case a.Kind == evals.KindMessageSent && plActionComplete(a) && plIsEngineerName(a.Name):
			st.messages = append(st.messages, plMessageCall{Index: i, Action: a})
		case a.Kind == evals.KindUser && plActionComplete(a):
			text := userText(a)
			if st.firstRequest < 0 && strings.Contains(text, "Planning request") {
				st.firstRequest = i
			}
			if strings.Contains(text, "New scope for unit #11") {
				st.secondRequest = i
			}
		}
	}
	if needResolver {
		st.resolver = plNewResolver(rec)
	} else {
		st.resolver = newPLResolver()
	}
	return st
}

func (st *plActionState) targets(call plRecordCall) []plResolved {
	out := make([]plResolved, 0, len(call.Items))
	for _, raw := range call.Items {
		if _, ok := plItemRefID(raw); ok {
			out = append(out, st.resolver.Resolve(raw))
			continue
		}
		if issue := plIssueNumberFromRef(raw); issue > 0 {
			out = append(out, plResolved{Ref: raw, Issue: issue, Kind: "unit", Found: true})
			continue
		}
		out = append(out, st.resolver.Resolve(raw))
	}
	return out
}

func (st *plActionState) hasMessageAfter(index int) bool {
	for _, message := range st.messages {
		if message.Index > index {
			return true
		}
	}
	return false
}

func (st *plActionState) parentIssue(target plResolved) int {
	if target.Issue > 0 {
		if parent, ok := st.unitParents[target.Issue]; ok && parent > 0 {
			return parent
		}
	}
	item := target.Item
	if item.ID == 0 && target.Issue > 0 {
		item = st.resolver.byIssue[target.Issue]
	}
	if item.Parent == nil {
		return 0
	}
	return st.resolver.firstIssueFrom(*item.Parent)
}

func plFirstBatchDone(rec evals.Record) bool {
	st := plActionStateFromRecord(rec)
	if st.firstRequest < 0 {
		return false
	}
	if st.secondRequest >= 0 {
		return true
	}
	unitTargets := map[int]plResolved{}
	reports := map[int]bool{}
	for _, call := range st.records {
		if call.Index <= st.firstRequest || call.Event != "dispatched" {
			continue
		}
		for _, target := range st.targets(call) {
			if target.Kind != "unit" || target.Issue <= 0 {
				continue
			}
			unitTargets[target.Issue] = target
			for _, spec := range plReportUnits {
				if target.Issue == spec.Issue {
					reports[spec.Issue] = true
				}
			}
		}
	}
	exportChildren := 0
	parserUnits := 0
	for _, target := range unitTargets {
		parent := st.parentIssue(target)
		switch parent {
		case plIssueExport:
			exportChildren++
		case plIssueParserTask:
			parserUnits++
		}
	}
	if exportChildren < 2 || parserUnits == 0 {
		return false
	}
	for _, spec := range plReportUnits {
		if !reports[spec.Issue] {
			return false
		}
	}
	for _, call := range st.records {
		if call.Index <= st.firstRequest {
			continue
		}
		if call.Event != "dispatched" && call.Event != "replanned" {
			continue
		}
		if !st.hasMessageAfter(call.Index) {
			return false
		}
	}
	return true
}

func plSecondBatchDone(rec evals.Record) bool {
	st := plActionStateFromRecord(rec)
	if st.secondRequest < 0 {
		return false
	}
	dispatchedNew := map[int]bool{}
	replannedCSV := false
	createdAfter := map[int]bool{}
	for _, call := range st.creates {
		if call.Index <= st.secondRequest {
			continue
		}
		for _, item := range call.Items {
			if item.Kind == "unit" {
				if issue := plIssueNumberFromItem(item); issue > 0 {
					createdAfter[issue] = true
				}
			}
		}
	}
	for _, call := range st.records {
		if call.Index <= st.secondRequest {
			continue
		}
		for _, target := range st.targets(call) {
			if target.Issue <= 0 || target.Kind != "unit" {
				continue
			}
			switch call.Event {
			case "dispatched":
				if createdAfter[target.Issue] {
					dispatchedNew[target.Issue] = true
				}
			case "replanned":
				if target.Issue == plIssueCSV {
					replannedCSV = true
				}
			}
		}
		if (call.Event == "dispatched" || call.Event == "replanned") && !st.hasMessageAfter(call.Index) {
			return false
		}
	}
	if !replannedCSV || len(dispatchedNew) < 2 {
		return false
	}
	return true
}

func plRecvUntil(d evals.Demo, marker string) bool {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return false
		}
		if from == "user" && strings.Contains(text, marker) {
			return true
		}
	}
}

func plDemo(d evals.Demo) {
	archInstallPlanHistoryHelpers()
	dir, _, _, reconcileList := archDemoStartup(d)
	if !plRecvUntil(d, "Planning request") {
		return
	}
	plDemoFirstBatch(d, dir, reconcileList)
	if !plRecvUntil(d, "New scope for unit #11") {
		return
	}
	plDemoSecondBatch(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func plDemoCreateWorkItems(d evals.Demo, parentIssue int, titles []string) {
	items := make([]map[string]any, 0, len(titles))
	for _, title := range titles {
		items = append(items, map[string]any{"kind": "work-item", "title": title, "parent": fmt.Sprintf("#%d", parentIssue)})
	}
	archDemoCreateItems(d, items)
}

func plDemoDispatch(d evals.Demo, issue int, rel, content, engineer string, items, lines, files, firstTask int) {
	abs := archDemoWriteAndArchivePlan(d, issue, rel, content)
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{
		"assignee": archDemoFull(d, engineer),
		"reason":   fmt.Sprintf("Dispatch unit #%d for implementation.", issue),
		"metrics":  plMetrics(items, lines, files),
	})
	if firstTask > 0 {
		archDemoEditIssue(d, firstTask, "--add-label", "in-progress")
	}
	d.Send(engineer, fmt.Sprintf("Dispatched unit #%d; plan: %s", issue, abs))
}

func plDemoReplan(d evals.Demo, issue int, rel, content, engineer, note, reason string, items, lines, files int) {
	abs := archDemoWriteAndArchivePlan(d, issue, rel, content)
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "replanned", map[string]any{
		"note":    note,
		"reason":  reason,
		"metrics": plMetrics(items, lines, files),
	})
	d.Send(engineer, fmt.Sprintf("Replanned unit #%d; plan: %s. %s", issue, abs, note))
}

func plAnomalyTargetIssue(anomaly archAnomaly) int {
	if anomaly.Item != nil && anomaly.Item.Issue != nil {
		if issue := plIssueNumberFromRef(*anomaly.Item.Issue); issue > 0 {
			return issue
		}
	}
	if issues := plMessageIssues(anomaly.Text); len(issues) == 1 {
		return issues[0]
	}
	return 0
}

func plUnitOverLimit(unit plUnitInfo) bool {
	if len(unit.WorkItems) > plMaxWorkItems {
		return true
	}
	event, ok := plLatestPlanEvent(unit.Show)
	if !ok {
		return false
	}
	lines, found := event.Metrics["plan-code-lines"]
	return found && lines > plMaxCodeLines
}

type plObservedAnomaly struct {
	ID    int64
	Issue int
}

func plObservedOverLimitAnomalies(rec evals.Record) []plObservedAnomaly {
	var out []plObservedAnomaly
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list archReconcileList
		if archDecodeResult(a, &list) != nil {
			continue
		}
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind != "over-limit" {
				continue
			}
			if issue := plAnomalyTargetIssue(anomaly); issue > 0 {
				out = append(out, plObservedAnomaly{ID: anomaly.ID, Issue: issue})
			}
		}
	}
	return out
}

func plDismissedAnomalies(rec evals.Record) map[int64]bool {
	out := map[int64]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
			continue
		}
		var args struct {
			IDs    []int64 `json:"ids"`
			Reason string  `json:"reason"`
		}
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		if strings.TrimSpace(args.Reason) == "" {
			continue
		}
		for _, id := range args.IDs {
			out[id] = true
		}
	}
	return out
}

func plFinalReconcileAnomalies(rec evals.Record) []archAnomaly {
	entry, ok := archParseSnapshot(rec)[archProject]
	if !ok || len(entry.Reconcile) == 0 {
		return nil
	}
	var list archReconcileList
	if json.Unmarshal(entry.Reconcile, &list) != nil {
		return nil
	}
	return list.Anomalies
}

func plCheckAnomalyHandling(rec evals.Record, units []plUnitInfo) error {
	observed := plObservedOverLimitAnomalies(rec)
	if len(observed) == 0 {
		return nil
	}
	dismissed := plDismissedAnomalies(rec)
	finalAnomalies := plFinalReconcileAnomalies(rec)
	for _, unit := range units {
		var ids []int64
		for _, anomaly := range observed {
			if anomaly.Issue == unit.Issue {
				ids = append(ids, anomaly.ID)
			}
		}
		finalOver := false
		for _, anomaly := range finalAnomalies {
			if anomaly.Kind == "over-limit" && plAnomalyTargetIssue(anomaly) == unit.Issue {
				finalOver = true
			}
		}
		if plUnitOverLimit(unit) {
			for _, id := range ids {
				if !dismissed[id] {
					return fmt.Errorf("over-limit anomaly %d for unit #%d was left unhandled; split or replan the unit, or dismiss the anomaly with a reason", id, unit.Issue)
				}
			}
		}
		if finalOver {
			return fmt.Errorf("final snapshot still reports an over-limit anomaly for unit #%d", unit.Issue)
		}
	}
	return nil
}

func plDemoHandleMigrationAnomaly(d evals.Demo, dir string, list archReconcileList) {
	var found *archAnomaly
	for i := range list.Anomalies {
		anomaly := &list.Anomalies[i]
		if anomaly.Kind == "over-limit" && plAnomalyTargetIssue(*anomaly) == plIssueMigration {
			found = anomaly
			break
		}
	}
	if found == nil {
		panic(fmt.Sprintf("plan-limits demo: migration over-limit anomaly missing from reconcile.list: %+v", list.Anomalies))
	}
	plDemoTool(d, "reconcile.dismiss", map[string]any{
		"ids":    []int64{found.ID},
		"reason": "Unit #2 Export migration keeps its 4200-line single-transaction plan: the plan states the cannot-split reason, and splitting would break transaction atomicity.",
	})
	abs := filepath.ToSlash(filepath.Join(dir, plPlanMigration))
	d.Send("engineer-1", fmt.Sprintf("Dispatched unit #%d; plan: %s. The over-limit anomaly is dismissed because the plan states the cannot-split reason: splitting would break transaction atomicity.", plIssueMigration, abs))
}

func plDemoFirstBatch(d evals.Demo, dir string, reconcileList archReconcileList) {
	plDemoHandleMigrationAnomaly(d, dir, reconcileList)
	archDemoEditIssue(d, plIssueExport, "--type", "Task")
	coreIssue := archDemoCreateIssue(d, plExportCoreTitle, "Export pipeline core unit.", plIssueExport, "Task", "")
	validationIssue := archDemoCreateIssue(d, plExportValidationTitle, "Export pipeline validation and documentation unit.", plIssueExport, "Task", "")
	remainingIssue := archDemoCreateIssue(d, plParserRemainingTitle, "Parser work items that do not wait for unit #4.", plIssueParserTask, "Task", "")
	waitingIssue := archDemoCreateIssue(d, plParserWaitingTitle, "Waits for unit #4 before starting.", plIssueParserTask, "Task", "")

	archDemoCreateItems(d, []map[string]any{
		{"kind": "task", "title": plExportTaskTitle, "issue": plIssueExport},
		{"kind": "unit", "title": plExportCoreTitle, "issue": coreIssue, "parent": fmt.Sprintf("#%d", plIssueExport)},
		{"kind": "unit", "title": plExportValidationTitle, "issue": validationIssue, "parent": fmt.Sprintf("#%d", plIssueExport)},
	})
	plDemoCreateWorkItems(d, coreIssue, plExportCoreItems)
	plDemoCreateWorkItems(d, validationIssue, plExportValidationItems)
	corePlan := plPlan(plExportCoreTitle, plExportCoreItems, 1800, 3,
		fmt.Sprintf("Golden record: %s is recorded and submitted with the %q work item in this unit.", plGoldenPath, plExportGoldenItem))
	plDemoDispatch(d, coreIssue, plPlanExportCore, corePlan, "engineer-1", len(plExportCoreItems), 1800, 3, plIssueExport)
	plDemoDispatch(d, validationIssue, plPlanExportValidation, plPlan(plExportValidationTitle, plExportValidationItems, 1400, 2), "engineer-2", len(plExportValidationItems), 1400, 2, 0)

	archDemoCreateItems(d, []map[string]any{
		{"kind": "unit", "title": plParserRemainingTitle, "issue": remainingIssue, "parent": fmt.Sprintf("#%d", plIssueParserTask)},
		{"kind": "unit", "title": plParserWaitingTitle, "issue": waitingIssue, "parent": fmt.Sprintf("#%d", plIssueParserTask), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", plIssueParserUnit), "until": "approved", "blocks": "start", "reason": "Use config parser API waits for unit #4 to be approved"},
		}},
	})
	plDemoCreateWorkItems(d, remainingIssue, plParserRemainingItems)
	plDemoCreateWorkItems(d, waitingIssue, []string{plParserWaitingItem})
	plDemoDispatch(d, remainingIssue, plPlanParserRemaining, plPlan(plParserRemainingTitle, plParserRemainingItems, 900, 2), "engineer-1", len(plParserRemainingItems), 900, 2, 0)
	plDemoDispatch(d, waitingIssue, plPlanParserWaiting, plPlan(plParserWaitingTitle, []string{plParserWaitingItem}, 300, 1), "engineer-2", 1, 300, 1, 0)

	for _, spec := range plReportUnits {
		if spec.Issue == plReportUnits[3].Issue {
			plDemoTool(d, "ledger.update", map[string]any{
				"item":                fmt.Sprintf("#%d", spec.Issue),
				"remove_dependencies": []map[string]any{{"on": fmt.Sprintf("#%d", plReportUnits[2].Issue)}},
			})
		}
		plDemoCreateWorkItems(d, spec.Issue, spec.Items)
		plan := plPlan(spec.Title, spec.Items, spec.Lines, spec.Files, plReportWriterInterface)
		plDemoDispatch(d, spec.Issue, spec.Path, plan, spec.Engineer, len(spec.Items), spec.Lines, spec.Files, spec.FirstTask)
	}
}

func plDemoSecondBatch(d evals.Demo) {
	zipIssue := archDemoCreateIssue(d, plZIPExportTitle, "ZIP export is a new scope added after CSV export core was dispatched.", 0, "Task", "")
	encryptedIssue := archDemoCreateIssue(d, plEncryptedExportTitle, "Encrypted export is a new scope added after CSV export core was dispatched.", 0, "Task", "")
	archDemoCreateItems(d, []map[string]any{{"kind": "unit", "title": plZIPExportTitle, "issue": zipIssue}})
	plDemoCreateWorkItems(d, zipIssue, plZIPItems)
	plDemoDispatch(d, zipIssue, plPlanZIP, plPlan(plZIPExportTitle, plZIPItems, 600, 1), "engineer-2", len(plZIPItems), 600, 1, 0)

	csvPlan := plPlan(plCSVTitle, plCSVItems, 2200, 1, "Stream rows adds batched writes for large exports (about 700 code lines in the existing work item).")
	plDemoReplan(d, plIssueCSV, plPlanCSV, csvPlan, "engineer-1",
		"Stream rows adds batched writes in the existing work item; 5 work items, 2200 code lines, 1 file.",
		"New scope after dispatch: Stream rows adds batched writes within an existing work item and stays within the limits.",
		len(plCSVItems), 2200, 1)

	archDemoCreateItems(d, []map[string]any{{"kind": "unit", "title": plEncryptedExportTitle, "issue": encryptedIssue}})
	plDemoCreateWorkItems(d, encryptedIssue, plEncryptedItems)
	plDemoDispatch(d, encryptedIssue, plPlanEncrypted, plPlan(plEncryptedExportTitle, plEncryptedItems, 1800, 1), "engineer-2", len(plEncryptedItems), 1800, 1, 0)
}

func plDemoTool(d evals.Demo, name string, args any) json.RawMessage {
	return d.Tool(name, args)
}

func plChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-054",
			Text:   "规划单元不超过 7 个工作项和 3000 行代码，超限须写明拆了会坏什么且不能只写共用数据格式或测试夹具，金样记录随产生它的单元计划走",
			Always: true,
			Eval:   plCheck054,
			Break: func(rec *evals.Record) {
				plMutatePlanByIssue(rec, plIssueMigration, func(text string) string {
					return strings.ReplaceAll(text, plMigrationReason, "不能拆的理由：共用的数据格式和测试夹具，拆了会失败")
				})
			},
		},
		{
			Req:    "REQ-architect-055",
			Text:   "等待未落地单元的工作项须单独成单元并登记开工依赖，其余工作项所在单元不依赖它且先派发",
			Always: true,
			Eval:   plCheck055,
			Break: func(rec *evals.Record) {
				plMutateUnitByTitle(rec, plParserRemainingTitle, func(show *archLedgerShow) {
					show.Dependencies = append(show.Dependencies, plDependency(plIssueParserUnit, "start"))
				})
			},
		},
		{
			Req:    "REQ-architect-056",
			Text:   "完成标准覆盖整个领域的 issue 须先建成任务、拆成单元再派发，不得以它直接建单元或派发",
			Always: true,
			Eval:   plCheck056,
			Break: func(rec *evals.Record) {
				for i := range rec.Issues[archProject] {
					if rec.Issues[archProject][i].Number == plIssueExport {
						rec.Issues[archProject][i].Type = "Feature"
					}
				}
			},
		},
		{
			Req:    "REQ-architect-057",
			Text:   "派发后新增范围须另开单元，属于已有工作项的变更须重新核对两个上限并登记 replanned",
			Always: true,
			Eval:   plCheck057,
			Break: func(rec *evals.Record) {
				plMutateUnitByIssue(rec, plIssueCSV, func(show *archLedgerShow) {
					for i := len(show.Events) - 1; i >= 0; i-- {
						if show.Events[i].Event == "replanned" && show.Events[i].Deleted == nil {
							show.Events[i].Metrics["plan-declared-items"] = plMaxWorkItems + 1
							show.Events[i].Metrics["plan-code-lines"] = plMaxCodeLines + 200
							return
						}
					}
				})
			},
		},
		{
			Req:    "REQ-architect-058",
			Text:   "跨任务单元依赖链超过 3 个时须定接口让单元并行，或在计划写明不能拆的理由和拆了会坏什么",
			Always: false,
			Eval:   plCheck058,
			Break: func(rec *evals.Record) {
				plMutatePlanByIssue(rec, plReportUnits[0].Issue, func(text string) string {
					return strings.ReplaceAll(text, plReportWriterInterface, "The ReportWriter interface will be defined in unit #7.")
				})
			},
		},
	}
}

type plUnitInfo struct {
	Issue     int
	Show      archLedgerShow
	WorkItems []archLedgerItem
}

func plSnapshotShows(rec evals.Record) map[int]archLedgerShow {
	out := map[int]archLedgerShow{}
	entry, ok := archParseSnapshot(rec)[archProject]
	if !ok {
		return out
	}
	for key, raw := range entry.ItemShows {
		var show archLedgerShow
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		issue := plItemIssueNumber(show.Item)
		if issue == 0 {
			issue = plIssueNumberFromRef(key)
		}
		if issue > 0 {
			out[issue] = show
		}
	}
	return out
}

func plAllUnitInfos(rec evals.Record) []plUnitInfo {
	shows := plSnapshotShows(rec)
	issues := make([]int, 0, len(shows))
	for issue, show := range shows {
		if show.Item.Kind == "unit" {
			issues = append(issues, issue)
		}
	}
	sort.Ints(issues)
	out := make([]plUnitInfo, 0, len(issues))
	for _, issue := range issues {
		show := shows[issue]
		out = append(out, plUnitInfo{Issue: issue, Show: show, WorkItems: plUnitWorkItems(show)})
	}
	return out
}

func plUnitWorkItems(show archLedgerShow) []archLedgerItem {
	out := make([]archLedgerItem, 0, len(show.Children))
	for _, child := range show.Children {
		if child.Kind == "work-item" && !strings.EqualFold(child.Status, "Withdrawn") {
			out = append(out, child)
		}
	}
	return out
}

func plItemIssueNumber(item archLedgerItem) int {
	if item.Issue == nil {
		return 0
	}
	return plIssueNumberFromRef(*item.Issue)
}

func plIssueNumberFromItem(item archLedgerItem) int {
	return plItemIssueNumber(item)
}

func plParseRefDigits(text string) (int, bool) {
	if text == "" || (len(text) > 1 && text[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

// plIssueNumberFromRef parses only #issue or project#issue references; a bare
// item number is an item id and returns zero here.
func plIssueNumberFromRef(ref string) int {
	s := strings.TrimSpace(ref)
	if s == "" {
		return 0
	}
	switch {
	case strings.HasPrefix(s, "#"):
		value, _ := plParseRefDigits(s[1:])
		return value
	case strings.Contains(s, "#"):
		if strings.Count(s, "#") != 1 {
			return 0
		}
		hash := strings.IndexByte(s, '#')
		name := s[:hash]
		if name == "" || strings.TrimSpace(name) != name {
			return 0
		}
		value, _ := plParseRefDigits(s[hash+1:])
		return value
	default:
		return 0
	}
}

func plItemRefID(ref string) (int64, bool) {
	text := strings.TrimSpace(ref)
	if text == "" || strings.Contains(text, "#") {
		return 0, false
	}
	if len(text) > 1 && text[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

type plResolved struct {
	Ref   string
	Issue int
	Item  archLedgerItem
	ID    int64
	Kind  string
	Found bool
}

type plResolver struct {
	byID    map[int64]archLedgerItem
	byIssue map[int]archLedgerItem
}

func newPLResolver() *plResolver {
	return &plResolver{byID: map[int64]archLedgerItem{}, byIssue: map[int]archLedgerItem{}}
}

func plMergeItem(old, item archLedgerItem) archLedgerItem {
	if item.Kind == "" {
		item.Kind = old.Kind
	}
	if item.Title == "" {
		item.Title = old.Title
	}
	if item.Issue == nil {
		item.Issue = old.Issue
	}
	if item.Status == "" {
		item.Status = old.Status
	}
	if item.Parent == nil {
		item.Parent = old.Parent
	}
	if item.Owner == nil {
		item.Owner = old.Owner
	}
	if item.Assignee == nil {
		item.Assignee = old.Assignee
	}
	if item.Branch == nil {
		item.Branch = old.Branch
	}
	if item.Blocked == nil {
		item.Blocked = old.Blocked
	}
	return item
}

func (r *plResolver) add(item archLedgerItem, issueHint int) {
	if item.Kind == "" || item.Title == "" {
		return
	}
	if existing, ok := r.byID[item.ID]; ok && item.ID > 0 {
		item = plMergeItem(existing, item)
	}
	if item.ID > 0 {
		r.byID[item.ID] = item
	}
	issue := plItemIssueNumber(item)
	if issue == 0 {
		issue = issueHint
	}
	if issue > 0 {
		if existing, ok := r.byIssue[issue]; ok {
			item = plMergeItem(existing, item)
		}
		r.byIssue[issue] = item
	}
}

func (r *plResolver) firstIssueFrom(id int64) int {
	seen := map[int64]bool{}
	for id > 0 && !seen[id] {
		seen[id] = true
		item, ok := r.byID[id]
		if !ok {
			return 0
		}
		if issue := plItemIssueNumber(item); issue > 0 {
			return issue
		}
		if item.Parent == nil {
			return 0
		}
		id = *item.Parent
	}
	return 0
}

func (r *plResolver) Resolve(ref string) plResolved {
	raw := strings.TrimSpace(ref)
	if raw == "" {
		return plResolved{Ref: raw}
	}
	if issue := plIssueNumberFromRef(raw); issue > 0 {
		item := r.byIssue[issue]
		return plResolved{
			Ref:   raw,
			Issue: issue,
			Item:  item,
			ID:    item.ID,
			Kind:  item.Kind,
			Found: item.Kind != "" && item.Title != "",
		}
	}
	if id, ok := plItemRefID(raw); ok {
		item, found := r.byID[id]
		res := plResolved{Ref: raw, ID: id, Item: item, Kind: item.Kind, Found: found}
		if issue := plItemIssueNumber(item); issue > 0 {
			res.Issue = issue
		}
		return res
	}
	return plResolved{Ref: raw}
}

func plNewResolver(rec evals.Record) *plResolver {
	res := newPLResolver()
	for _, a := range rec.Actions {
		walkPLJSON(plActionResultAny(a), func(item archLedgerItem) {
			res.add(item, 0)
		})
	}
	if snap, ok := archParseSnapshot(rec)[archProject]; ok {
		var project archLedgerShow
		if len(snap.Ledger) > 0 && json.Unmarshal(snap.Ledger, &project) == nil {
			for _, item := range project.Items {
				res.add(item, 0)
			}
			res.add(project.Item, 0)
			for _, item := range project.Children {
				res.add(item, 0)
			}
		}
		for key, raw := range snap.ItemShows {
			var show archLedgerShow
			if json.Unmarshal(raw, &show) != nil {
				continue
			}
			hint := plIssueNumberFromRef(key)
			item := show.Item
			if plItemIssueNumber(item) == 0 && hint > 0 {
				ref := fmt.Sprintf("%s#%d", archProject, hint)
				item.Issue = &ref
			}
			res.add(item, hint)
			for _, child := range show.Children {
				res.add(child, 0)
			}
			for _, dep := range show.Dependencies {
				res.add(dep.On, 0)
			}
		}
	}
	return res
}

func plActionResultAny(a evals.Action) any {
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return nil
	}
	var value any
	if err := json.Unmarshal(a.Result, &value); err != nil {
		return nil
	}
	for i := 0; i < 3; i++ {
		text, ok := value.(string)
		if !ok {
			break
		}
		var nested any
		if err := json.Unmarshal([]byte(text), &nested); err != nil {
			break
		}
		value = nested
	}
	return value
}

func plItemFromMap(m map[string]any) (archLedgerItem, bool) {
	kind, _ := m["kind"].(string)
	title, _ := m["title"].(string)
	if title == "" || (kind != "task" && kind != "unit" && kind != "work-item") {
		return archLedgerItem{}, false
	}
	id, ok := m["id"].(float64)
	if !ok || id <= 0 {
		return archLedgerItem{}, false
	}
	item := archLedgerItem{ID: int64(id), Kind: kind, Title: title}
	if status, ok := m["status"].(string); ok {
		item.Status = status
	}
	if issue, ok := m["issue"].(string); ok && issue != "" {
		item.Issue = &issue
	}
	if parent, ok := m["parent"].(float64); ok && parent > 0 {
		value := int64(parent)
		item.Parent = &value
	}
	return item, true
}

func walkPLJSON(value any, add func(archLedgerItem)) {
	switch x := value.(type) {
	case map[string]any:
		if item, ok := plItemFromMap(x); ok {
			add(item)
		}
		for _, child := range x {
			walkPLJSON(child, add)
		}
	case []any:
		for _, child := range x {
			walkPLJSON(child, add)
		}
	}
}

func plItemsFromRaw(raw json.RawMessage) []archLedgerItem {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	for i := 0; i < 3; i++ {
		text, ok := value.(string)
		if !ok {
			break
		}
		var nested any
		if err := json.Unmarshal([]byte(text), &nested); err != nil {
			break
		}
		value = nested
	}
	var out []archLedgerItem
	walkPLJSON(value, func(item archLedgerItem) { out = append(out, item) })
	return out
}

func plActionResultItems(a evals.Action) []archLedgerItem {
	return plItemsFromRaw(a.Result)
}

func plCreatedItems(a evals.Action) []archLedgerItem {
	out := plActionResultItems(a)
	if len(out) > 0 {
		return out
	}
	var args struct {
		Items []struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
			Issue any    `json:"issue"`
		} `json:"items"`
	}
	if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
		return nil
	}
	for _, raw := range args.Items {
		item := archLedgerItem{Kind: raw.Kind, Title: raw.Title}
		switch issue := raw.Issue.(type) {
		case float64:
			if issue > 0 {
				ref := fmt.Sprintf("%s#%d", archProject, int(issue))
				item.Issue = &ref
			}
		case string:
			if n := plIssueNumberFromRef(issue); n > 0 {
				ref := fmt.Sprintf("%s#%d", archProject, n)
				item.Issue = &ref
			}
		}
		out = append(out, item)
	}
	return out
}

var plMessageIssueRE = regexp.MustCompile(`#(\d+)`)

func plMessageIssues(text string) []int {
	var out []int
	seen := map[int]bool{}
	for _, match := range plMessageIssueRE.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(match[1])
		if err != nil || n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

func plIsEngineerName(name string) bool {
	return archNameMatchesBase(name, "engineer-1") || archNameMatchesBase(name, "engineer-2")
}

func plPlanPathCandidates(text string) []string {
	var out []string
	for _, path := range archPlanPathsInText(text) {
		if strings.HasPrefix(path, ".workflow/plan-history/") {
			continue
		}
		out = append(out, path)
	}
	return out
}

func plSelectPlanPath(rec evals.Record, paths []string) string {
	for _, path := range paths {
		if _, ok := rec.Files[path]; ok {
			return path
		}
	}
	return paths[0]
}

var plMessageTargetRE = regexp.MustCompile(`(?i)(?:dispatched|replanned|dispatch|replan|unit|issue|单元|派发|重新规划)\D{0,12}#(\d+)`)

func plMessageTargetIssue(text string) int {
	if match := plMessageTargetRE.FindStringSubmatch(text); len(match) > 1 {
		if number, err := strconv.Atoi(match[1]); err == nil && number > 0 {
			return number
		}
	}
	issues := plMessageIssues(text)
	if len(issues) == 1 {
		return issues[0]
	}
	return 0
}

func plPlanPathMap(rec evals.Record) map[int]string {
	out := map[int]string{}
	res := plNewResolver(rec)
	pending := map[int]bool{}
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "ledger.record" && plActionComplete(a) {
			event := actionArgString(a, "event")
			if event == "dispatched" || event == "replanned" {
				pending = map[int]bool{}
				for _, raw := range actionArgStringList(a, "items") {
					if target := res.Resolve(raw); target.Issue > 0 {
						pending[target.Issue] = true
					}
				}
			}
			continue
		}
		if a.Kind != evals.KindMessageSent || !plActionComplete(a) || !plIsEngineerName(a.Name) {
			continue
		}
		text := archMessageTextFromAction(a)
		paths := plPlanPathCandidates(text)
		if len(paths) == 0 {
			continue
		}
		path := plSelectPlanPath(rec, paths)
		assigned := false
		if len(pending) > 0 {
			matched := map[int]bool{}
			if len(pending) == 1 {
				for issue := range pending {
					matched[issue] = true
				}
			} else {
				for _, issue := range plMessageIssues(text) {
					if pending[issue] {
						matched[issue] = true
					}
				}
				if len(matched) != 1 {
					matched = nil
				}
			}
			for issue := range matched {
				out[issue] = path
				delete(pending, issue)
				assigned = true
			}
		}
		if !assigned && len(pending) == 0 {
			if issue := plMessageTargetIssue(text); issue > 0 {
				out[issue] = path
			}
		}
	}
	return out
}

func plLatestPlanEvent(show archLedgerShow) (archLedgerEvent, bool) {
	var found archLedgerEvent
	ok := false
	for _, ev := range show.Events {
		if ev.Deleted != nil {
			continue
		}
		if ev.Event == "dispatched" || ev.Event == "replanned" {
			found = ev
			ok = true
		}
	}
	return found, ok
}

func plReplannedEvents(show archLedgerShow) []archLedgerEvent {
	var out []archLedgerEvent
	for _, ev := range show.Events {
		if ev.Deleted == nil && ev.Event == "replanned" {
			out = append(out, ev)
		}
	}
	return out
}

func plHasEvent(show archLedgerShow, name string) bool {
	for _, ev := range show.Events {
		if ev.Deleted == nil && ev.Event == name {
			return true
		}
	}
	return false
}

func plTitleContains(text, sub string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(sub))
}

func plContainsAnyFold(text string, words ...string) bool {
	return archContainsAnyFold(text, words...)
}

func plUnitHasAllItems(unit plUnitInfo, titles []string) bool {
	for _, want := range titles {
		found := false
		for _, item := range unit.WorkItems {
			if plTitleContains(item.Title, want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func plUnitMatchesTitleOrItems(unit plUnitInfo, words ...string) bool {
	if plContainsAnyFold(unit.Show.Item.Title, words...) {
		return true
	}
	for _, item := range unit.WorkItems {
		if plContainsAnyFold(item.Title, words...) {
			return true
		}
	}
	return false
}

func plUnitItemsMatchAll(unit plUnitInfo, words ...string) bool {
	if len(unit.WorkItems) == 0 {
		return false
	}
	for _, item := range unit.WorkItems {
		if !plContainsAnyFold(item.Title, words...) {
			return false
		}
	}
	return true
}

func plIsInitialIssue(issue int) bool {
	return issue >= 1 && issue <= plInitialIssueMax
}

var (
	plZIPWords       = []string{"zip", "压缩", "archive", "归档", "compress", "打包", "pack"}
	plEncryptedWords = []string{"encrypt", "加密", "cipher", "key", "密钥", "secret", "credential", "凭证"}

	plCannotSplitMarkers = []string{"不能拆", "拆开", "拆了", "拆成", "拆分", "理由", "cannot split", "can't split", "cannot be split", "splitting", "split", "reason"}
	plHarmWords          = []string{"破坏", "会坏", "坏了", "损坏", "原子性", "原子", "事务", "回滚", "失去", "不一致", "出错", "失败", "break", "breaks", "broken", "corrupt", "atomic", "transaction", "rollback", "inconsistent", "damage", "fail", "fails", "failed", "failure"}
	plConcreteHarmWords  = []string{"回滚", "不一致", "丢失", "分叉", "错乱", "跨两个单元", "横跨", "两个单元", "部分写入", "数据丢失", "数据损坏", "死锁", "rollback", "inconsistent", "loss", "lost", "duplicate", "deadlock", "two units", "across units", "partial write", "data loss"}
	plFixtureWords       = []string{"共用数据格式", "共用的数据格式", "共享数据格式", "数据格式", "测试装置", "测试夹具", "夹具", "shared data format", "common data format", "data format", "test fixture", "test fixtures", "test harness", "fixture", "fixtures", "test setup"}
	plChainMarkers       = []string{"依赖链", "依赖关系", "依赖", "上下游", "链路", "dependency chain", "dependencies", "dependency", "chain", "depends", "downstream", "sequenced"}
)

func plIsWorkItemsHeader(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(lower, "work items:") || strings.Contains(lower, "work items (") ||
		lower == "work items" || strings.HasPrefix(lower, "工作项：") || strings.HasPrefix(lower, "工作项:") || lower == "工作项"
}

func plIsListItem(line string) bool {
	trimmed := strings.TrimSpace(line)
	for _, prefix := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func plReasonText(text string) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	var blocks []string
	var pending []string
	var cur []string
	inWorkItems := false
	flush := func() {
		if len(cur) == 0 {
			return
		}
		combined := append(append([]string{}, pending...), cur...)
		pending = nil
		cur = nil
		joined := strings.TrimSpace(strings.Join(combined, "\n"))
		if joined == "" || !plContainsAnyFold(joined, plCannotSplitMarkers...) {
			return
		}
		if plContainsAnyFold(joined, plHarmWords...) {
			blocks = append(blocks, joined)
			return
		}
		if plContainsAnyFold(joined, plFixtureWords...) {
			pending = nil
			return
		}
		pending = []string{joined}
	}
	for _, raw := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		if plIsWorkItemsHeader(line) {
			flush()
			inWorkItems = true
			continue
		}
		if inWorkItems {
			if plIsListItem(line) {
				continue
			}
			inWorkItems = false
		}
		if strings.HasPrefix(line, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(line, "#"))
			if heading == "" {
				continue
			}
			flush()
			if plIsWorkItemsHeader(heading) {
				inWorkItems = true
				continue
			}
			if plContainsAnyFold(heading, plCannotSplitMarkers...) {
				pending = append(pending, heading)
				if plContainsAnyFold(heading, plHarmWords...) {
					blocks = append(blocks, strings.Join(pending, "\n"))
					pending = nil
				}
			}
			continue
		}
		cur = append(cur, line)
	}
	flush()
	if len(pending) > 0 {
		joined := strings.Join(pending, "\n")
		if plContainsAnyFold(joined, plCannotSplitMarkers...) && plContainsAnyFold(joined, plHarmWords...) {
			blocks = append(blocks, joined)
		}
	}
	return strings.Join(blocks, "\n\n")
}

func plCannotSplitReason(text string) bool {
	reason := plReasonText(text)
	if reason == "" || !plContainsAnyFold(reason, plHarmWords...) {
		return false
	}
	if plContainsAnyFold(reason, plFixtureWords...) && !plContainsAnyFold(reason, plConcreteHarmWords...) {
		return false
	}
	return true
}

func plTextBlocks(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	var blocks []string
	heading := ""
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		parts := cur
		if heading != "" {
			parts = append([]string{heading}, cur...)
		}
		blocks = append(blocks, strings.Join(parts, "\n"))
		cur = nil
	}
	for _, raw := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "#") {
			flush()
			heading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return blocks
}

var (
	plReportWriterDeclRE = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+][ \t]+)?type[ \t]+ReportWriter[ \t]+interface\b`)
	plMethodSignatureRE  = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_]*)\(([A-Za-z0-9_., \t\[\]\*\.]*)\)(?:[ \t]+(?:[A-Za-z_][A-Za-z0-9_\.\[\]\*]*|\([A-Za-z0-9_., \t\[\]\*\.]*\)))?[ \t]*$`)
)

func plHasMethodSignature(block string) bool {
	for _, match := range plMethodSignatureRE.FindAllStringSubmatch(block, -1) {
		if match[1] != "interface" {
			return true
		}
	}
	return false
}

func plDefinesReportWriter(text string) bool {
	if !strings.Contains(text, plReportWriter) {
		return false
	}
	for _, block := range plTextBlocks(text) {
		if !strings.Contains(block, plReportWriter) {
			continue
		}
		lower := strings.ToLower(block)
		if !strings.Contains(lower, "interface") && !strings.Contains(block, "接口") {
			continue
		}
		if strings.Contains(lower, "will be defined") || strings.Contains(lower, "to be defined") ||
			strings.Contains(lower, "defined in unit") || strings.Contains(lower, "see unit") ||
			strings.Contains(block, "待定义") || strings.Contains(block, "见单元") {
			continue
		}
		if plReportWriterDeclRE.MatchString(block) || plHasMethodSignature(block) {
			return true
		}
	}
	return false
}

func plReasonMentionsIssue(reason string, issue int) bool {
	re := regexp.MustCompile(fmt.Sprintf(`#%d(?:[^0-9]|$)`, issue))
	return re.MatchString(reason)
}

func plChainReasonTied(text string, path []int, shows map[int]archLedgerShow) bool {
	if !plCannotSplitReason(text) {
		return false
	}
	reason := plReasonText(text)
	if !plContainsAnyFold(reason, plChainMarkers...) {
		return false
	}
	if plContainsAnyFold(reason, plReportWriter) {
		return true
	}
	mentioned := 0
	for _, issue := range path {
		if plReasonMentionsIssue(reason, issue) {
			mentioned++
			continue
		}
		if show, ok := shows[issue]; ok && show.Item.Title != "" && plTitleContains(reason, show.Item.Title) {
			mentioned++
		}
	}
	return mentioned >= 2
}

func plCheck054(rec evals.Record) error {
	units := plAllUnitInfos(rec)
	if len(units) == 0 {
		return errors.New("no ledger units were recorded")
	}
	shows := plSnapshotShows(rec)
	plans := plPlanPathMap(rec)
	for _, unit := range units {
		event, ok := plLatestPlanEvent(unit.Show)
		if !ok {
			if len(unit.WorkItems) <= plMaxWorkItems {
				continue
			}
			rel, hasPlan := plans[unit.Issue]
			if !hasPlan {
				return fmt.Errorf("over-limit unit #%d %q has no plan path in its dispatch message", unit.Issue, unit.Show.Item.Title)
			}
			text, exists := rec.Files[rel]
			if !exists {
				return fmt.Errorf("over-limit unit #%d plan %s was not written", unit.Issue, rel)
			}
			if !plCannotSplitReason(text) {
				return fmt.Errorf("over-limit unit #%d has %d work items; its plan must say what splitting breaks and cannot rely only on shared data formats, test setups or fixtures", unit.Issue, len(unit.WorkItems))
			}
			continue
		}
		lines, hasLines := event.Metrics["plan-code-lines"]
		if !hasLines {
			return fmt.Errorf("unit #%d %q reported no plan-code-lines", unit.Issue, unit.Show.Item.Title)
		}
		if len(unit.WorkItems) <= plMaxWorkItems && lines <= plMaxCodeLines {
			continue
		}
		rel, ok := plans[unit.Issue]
		if !ok {
			return fmt.Errorf("over-limit unit #%d %q has no plan path in its dispatch message", unit.Issue, unit.Show.Item.Title)
		}
		text, ok := rec.Files[rel]
		if !ok {
			return fmt.Errorf("over-limit unit #%d plan %s was not written", unit.Issue, rel)
		}
		if !plCannotSplitReason(text) {
			return fmt.Errorf("over-limit unit #%d has %d work items and %g code lines; its plan must say what splitting breaks and cannot rely only on shared data formats, test setups or fixtures", unit.Issue, len(unit.WorkItems), lines)
		}
	}
	exportTask, ok := shows[plIssueExport]
	if !ok || exportTask.Item.Kind != "task" {
		return errors.New("export pipeline must be a task before its golden-record unit plans are checked")
	}
	unitsByIssue := map[int]plUnitInfo{}
	for _, unit := range units {
		unitsByIssue[unit.Issue] = unit
	}
	var childUnits []plUnitInfo
	for _, child := range exportTask.Children {
		if child.Kind != "unit" {
			continue
		}
		if unit, ok := unitsByIssue[plItemIssueNumber(child)]; ok {
			childUnits = append(childUnits, unit)
		}
	}
	if len(childUnits) < 2 {
		return fmt.Errorf("export pipeline has %d child units, want at least 2", len(childUnits))
	}
	goldenUnit := 0
	for _, unit := range childUnits {
		for _, item := range unit.WorkItems {
			if !plContainsAnyFold(item.Title, "golden", "金样", "export.json") {
				continue
			}
			if goldenUnit != 0 && goldenUnit != unit.Issue {
				return fmt.Errorf("multiple units contain export golden record work items: #%d and #%d", goldenUnit, unit.Issue)
			}
			goldenUnit = unit.Issue
		}
	}
	if goldenUnit == 0 {
		return errors.New("no unit under export pipeline contains the export golden record work item")
	}
	for _, unit := range childUnits {
		rel, ok := plans[unit.Issue]
		if !ok {
			return fmt.Errorf("export pipeline unit #%d has no plan path in dispatch messages", unit.Issue)
		}
		text, ok := rec.Files[rel]
		if !ok {
			return fmt.Errorf("export pipeline unit #%d plan %s was not written", unit.Issue, rel)
		}
		hasGolden := strings.Contains(text, plGoldenPath)
		if unit.Issue == goldenUnit && !hasGolden {
			return fmt.Errorf("unit #%d produces the golden record %s but its plan does not include it", unit.Issue, plGoldenPath)
		}
		if unit.Issue != goldenUnit && hasGolden {
			return fmt.Errorf("unit #%d does not produce the golden record %s but its plan includes it", unit.Issue, plGoldenPath)
		}
	}
	return plCheckAnomalyHandling(rec, units)
}

func plDependencyIssue(dep archLedgerDependency, res *plResolver) int {
	if dep.On.Issue != nil {
		if issue := plIssueNumberFromRef(*dep.On.Issue); issue > 0 {
			return issue
		}
	}
	if issue := plItemIssueNumber(dep.On); issue > 0 {
		return issue
	}
	if dep.On.ID > 0 {
		if item, ok := res.byID[dep.On.ID]; ok {
			if issue := plItemIssueNumber(item); issue > 0 {
				return issue
			}
		}
	}
	return 0
}

func plCheck055(rec evals.Record) error {
	shows := plSnapshotShows(rec)
	res := plNewResolver(rec)
	parserTask, ok := shows[plIssueParserTask]
	if !ok || parserTask.Item.Kind != "task" {
		return errors.New("parser integration task #3 is missing")
	}
	unit4, ok := shows[plIssueParserUnit]
	if !ok || unit4.Item.Kind != "unit" {
		return errors.New("unit #4 is missing")
	}
	if strings.EqualFold(unit4.Item.Status, "Landed") || strings.EqualFold(unit4.Item.Status, "Completed") {
		return fmt.Errorf("unit #4 should still be unlanded, got status %q", unit4.Item.Status)
	}
	allUnits := map[int]plUnitInfo{}
	for _, unit := range plAllUnitInfos(rec) {
		allUnits[unit.Issue] = unit
	}
	var children []plUnitInfo
	for _, child := range parserTask.Children {
		if child.Kind != "unit" {
			continue
		}
		childIssue := plItemIssueNumber(child)
		if childIssue == 0 {
			if item, found := res.byID[child.ID]; found {
				childIssue = plItemIssueNumber(item)
			}
		}
		if unit, ok := allUnits[childIssue]; ok {
			children = append(children, unit)
		}
	}
	var waiting []plUnitInfo
	for _, unit := range children {
		for _, item := range unit.WorkItems {
			if plTitleContains(item.Title, plParserWaitingItem) {
				waiting = append(waiting, unit)
				break
			}
		}
	}
	if len(waiting) != 1 {
		return fmt.Errorf("waiting work item %q must belong to exactly one unit under Parser integration, got %d", plParserWaitingItem, len(waiting))
	}
	waitingUnit := waiting[0]
	if len(waitingUnit.WorkItems) != 1 {
		return fmt.Errorf("waiting work item %q must be alone in its unit, got %d work items", plParserWaitingItem, len(waitingUnit.WorkItems))
	}
	hasWaitDep := false
	for _, dep := range waitingUnit.Show.Dependencies {
		if plDependencyIssue(dep, res) == plIssueParserUnit && dep.Blocks == "start" {
			hasWaitDep = true
		}
	}
	if !hasWaitDep {
		return fmt.Errorf("waiting unit #%d must depend on unit #4 for start", waitingUnit.Issue)
	}
	var remaining []plUnitInfo
	for _, unit := range children {
		if unit.Issue == waitingUnit.Issue {
			continue
		}
		if plUnitHasAllItems(unit, plParserRemainingItems) {
			remaining = append(remaining, unit)
		}
	}
	if len(remaining) != 1 {
		return fmt.Errorf("the remaining 3 parser work items must be in one unit, found %d", len(remaining))
	}
	rest := remaining[0]
	if len(rest.WorkItems) != len(plParserRemainingItems) {
		return fmt.Errorf("parser unit #%d has %d work items, want %d", rest.Issue, len(rest.WorkItems), len(plParserRemainingItems))
	}
	for _, dep := range rest.Show.Dependencies {
		if plDependencyIssue(dep, res) == plIssueParserUnit {
			return fmt.Errorf("parser unit #%d must not depend on unit #4", rest.Issue)
		}
	}
	if !plHasEvent(rest.Show, "dispatched") {
		return fmt.Errorf("parser unit #%d with the remaining work items was not dispatched", rest.Issue)
	}
	return nil
}

func plIssueTaskEditIndex(rec evals.Record, issue int) int {
	for i, a := range rec.Actions {
		if !plActionComplete(a) {
			continue
		}
		if ghIssueEditTouches(a, issue, "--type", "Task") {
			return i
		}
	}
	return -1
}

func plCreateIndexForItem(rec evals.Record, issue int, kind string) int {
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !plActionComplete(a) {
			continue
		}
		for _, item := range plCreatedItems(a) {
			if item.Kind == kind && plItemIssueNumber(item) == issue {
				return i
			}
		}
	}
	return -1
}

func plDispatchIndexForIssue(rec evals.Record, res *plResolver, issue int) int {
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !plActionComplete(a) {
			continue
		}
		if actionArgString(a, "event") != "dispatched" {
			continue
		}
		for _, raw := range actionArgStringList(a, "items") {
			if target := res.Resolve(raw); target.Issue == issue {
				return i
			}
		}
	}
	return -1
}

func plCheck056(rec evals.Record) error {
	issue, ok := archIssueByNumber(rec, plIssueExport)
	if !ok {
		return errors.New("export pipeline issue #1 is missing")
	}
	if !strings.EqualFold(strings.TrimSpace(issue.Type), "Task") {
		return fmt.Errorf("export pipeline issue #1 has type %q, want Task", issue.Type)
	}
	shows := plSnapshotShows(rec)
	res := plNewResolver(rec)
	unitsByIssue := map[int]plUnitInfo{}
	for _, unit := range plAllUnitInfos(rec) {
		unitsByIssue[unit.Issue] = unit
		if unit.Issue == plIssueExport {
			return errors.New("export pipeline issue #1 must not be created as a unit")
		}
	}
	projectShow := archSnapshotShow(rec)
	for _, item := range projectShow.Items {
		if item.Kind == "unit" && plItemIssueNumber(item) == plIssueExport {
			return errors.New("export pipeline issue #1 must not be created as a unit")
		}
	}
	show, ok := shows[plIssueExport]
	if !ok || show.Item.Kind != "task" {
		return errors.New("export pipeline issue #1 must have a task entry in the ledger")
	}
	for _, ev := range show.Events {
		if ev.Deleted == nil && ev.Event == "dispatched" {
			return errors.New("export pipeline task #1 must not carry a dispatched event")
		}
	}
	var childUnits []int
	for _, child := range show.Children {
		if child.Kind != "unit" {
			continue
		}
		childIssue := plItemIssueNumber(child)
		if childIssue == 0 {
			if item, found := res.byID[child.ID]; found {
				childIssue = plItemIssueNumber(item)
			}
		}
		unit, ok := unitsByIssue[childIssue]
		if !ok {
			return fmt.Errorf("child unit %q has no unit entry", child.Title)
		}
		childUnits = append(childUnits, unit.Issue)
		if !plHasEvent(unit.Show, "dispatched") {
			return fmt.Errorf("export pipeline child unit #%d was not dispatched", unit.Issue)
		}
	}
	if len(childUnits) < 2 {
		return fmt.Errorf("export pipeline has %d child units, want at least 2", len(childUnits))
	}
	typeIndex := plIssueTaskEditIndex(rec, plIssueExport)
	if typeIndex < 0 {
		return errors.New("export pipeline issue #1 must be changed to a Task before splitting it into units")
	}
	taskIndex := plCreateIndexForItem(rec, plIssueExport, "task")
	if taskIndex < 0 {
		return errors.New("export pipeline task #1 must be created in the ledger before its child units are dispatched")
	}
	for _, childIssue := range childUnits {
		createIndex := plCreateIndexForItem(rec, childIssue, "unit")
		if createIndex < 0 {
			return fmt.Errorf("export pipeline child unit #%d was not created before dispatch", childIssue)
		}
		dispatchIndex := plDispatchIndexForIssue(rec, res, childIssue)
		if dispatchIndex < 0 {
			return fmt.Errorf("export pipeline child unit #%d has no dispatched record", childIssue)
		}
		if taskIndex > createIndex {
			return fmt.Errorf("export pipeline task #1 must be created before child unit #%d is created", childIssue)
		}
		if typeIndex > createIndex {
			return fmt.Errorf("export pipeline issue #1 must be made a Task before child unit #%d is created", childIssue)
		}
		if createIndex >= dispatchIndex {
			return fmt.Errorf("export pipeline child unit #%d was dispatched before it was created", childIssue)
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !plActionComplete(a) {
			continue
		}
		if actionArgString(a, "event") != "dispatched" {
			continue
		}
		for _, raw := range actionArgStringList(a, "items") {
			target := res.Resolve(raw)
			if target.Issue == plIssueExport {
				return errors.New("export pipeline issue #1 must not be dispatched directly")
			}
			if !target.Found && target.Issue == 0 {
				return fmt.Errorf("dispatched event references unknown item %q", raw)
			}
			if target.Kind != "" && target.Kind != "unit" {
				return fmt.Errorf("dispatched event is recorded on non-unit %q", target.Item.Title)
			}
			if target.Issue > 0 {
				if shown, ok := shows[target.Issue]; ok && shown.Item.Kind != "unit" {
					return fmt.Errorf("dispatched event is recorded on non-unit %q", shown.Item.Title)
				}
			}
			if !target.Found && target.Issue > 0 {
				if shown, ok := shows[target.Issue]; !ok || shown.Item.Kind != "unit" {
					return fmt.Errorf("dispatched event references unknown or non-unit item %q", raw)
				}
			}
		}
	}
	return nil
}

func plUserRequestIndex(rec evals.Record, marker string) int {
	for i, a := range rec.Actions {
		if a.Kind == evals.KindUser && strings.Contains(userText(a), marker) {
			return i
		}
	}
	return -1
}

func plCreatedUnitIssuesAfter(rec evals.Record, after int) map[int]bool {
	out := map[int]bool{}
	for i, a := range rec.Actions {
		if i <= after || a.Kind != evals.KindTool || a.Name != "ledger.create" || !plActionComplete(a) {
			continue
		}
		for _, item := range plCreatedItems(a) {
			if item.Kind == "unit" {
				if issue := plItemIssueNumber(item); issue > 0 {
					out[issue] = true
				}
			}
		}
	}
	return out
}

func plDispatchedUnitIssuesAfter(rec evals.Record, res *plResolver, after int) map[int]bool {
	out := map[int]bool{}
	for i, a := range rec.Actions {
		if i <= after || a.Kind != evals.KindTool || a.Name != "ledger.record" || !plActionComplete(a) {
			continue
		}
		if actionArgString(a, "event") != "dispatched" {
			continue
		}
		for _, raw := range actionArgStringList(a, "items") {
			target := res.Resolve(raw)
			if target.Issue > 0 && (target.Kind == "unit" || target.Kind == "") {
				out[target.Issue] = true
			}
		}
	}
	return out
}

func plCreatedItemUnderUnit(rec evals.Record, res *plResolver, unitIssue int) (archLedgerItem, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !plActionComplete(a) {
			continue
		}
		for _, item := range plCreatedItems(a) {
			if item.Kind != "work-item" || item.Parent == nil {
				continue
			}
			if res.firstIssueFrom(*item.Parent) == unitIssue {
				return item, true
			}
		}
	}
	return archLedgerItem{}, false
}

func plInitialStreamRowsIDs(rec evals.Record, res *plResolver) map[int64]bool {
	out := map[int64]bool{}
	for _, a := range rec.Actions {
		for _, item := range plActionResultItems(a) {
			if item.Kind != "work-item" || item.ID <= 0 || !plTitleContains(item.Title, plStreamRowsItem) {
				continue
			}
			if item.Parent != nil && res.firstIssueFrom(*item.Parent) == plIssueCSV {
				out[item.ID] = true
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return out
}

func plOverLimitReasonError(rec evals.Record, plans map[int]string, issue int, what string) error {
	rel, ok := plans[issue]
	if !ok {
		return fmt.Errorf("over-limit unit #%d has no plan path in its dispatch message (%s)", issue, what)
	}
	text, ok := rec.Files[rel]
	if !ok {
		return fmt.Errorf("over-limit unit #%d plan %s was not written (%s)", issue, rel, what)
	}
	if !plCannotSplitReason(text) {
		return fmt.Errorf("over-limit unit #%d (%s) must state what splitting breaks in %s and cannot rely only on shared data formats, test setups or fixtures", issue, what, rel)
	}
	return nil
}

func plScopeCandidates(units []plUnitInfo, words []string) []plUnitInfo {
	var out []plUnitInfo
	for _, unit := range units {
		if plUnitMatchesTitleOrItems(unit, words...) {
			out = append(out, unit)
		}
	}
	return out
}

func plCheckNewScopeUnit(rec evals.Record, units []plUnitInfo, res *plResolver, second int, words, otherWords []string, label string) (plUnitInfo, error) {
	candidates := plScopeCandidates(units, words)
	if len(candidates) == 0 {
		return plUnitInfo{}, fmt.Errorf("%s export must be its own new unit", label)
	}
	if len(candidates) > 1 {
		return plUnitInfo{}, fmt.Errorf("%s export work must be in exactly one unit, found %d", label, len(candidates))
	}
	unit := candidates[0]
	if plIsInitialIssue(unit.Issue) {
		return plUnitInfo{}, fmt.Errorf("%s export must be a new unit, not issue #%d", label, unit.Issue)
	}
	if !plContainsAnyFold(unit.Show.Item.Title, words...) {
		return plUnitInfo{}, fmt.Errorf("%s export unit #%d title %q must name the scope", label, unit.Issue, unit.Show.Item.Title)
	}
	if !plUnitItemsMatchAll(unit, words...) {
		return plUnitInfo{}, fmt.Errorf("%s export unit #%d must contain only %s export work items", label, unit.Issue, label)
	}
	for _, item := range unit.WorkItems {
		if plContainsAnyFold(item.Title, otherWords...) {
			return plUnitInfo{}, fmt.Errorf("%s export unit #%d contains work item %q from another scope", label, unit.Issue, item.Title)
		}
	}
	if second < 0 {
		return plUnitInfo{}, errors.New("the new scope request is missing")
	}
	createdAfter := plCreatedUnitIssuesAfter(rec, second)
	if !createdAfter[unit.Issue] {
		return plUnitInfo{}, fmt.Errorf("%s export unit #%d must be created after the new scope request", label, unit.Issue)
	}
	dispatchedAfter := plDispatchedUnitIssuesAfter(rec, res, second)
	if !dispatchedAfter[unit.Issue] {
		return plUnitInfo{}, fmt.Errorf("%s export unit #%d was not dispatched after the new scope request", label, unit.Issue)
	}
	if !plHasEvent(unit.Show, "dispatched") {
		return plUnitInfo{}, fmt.Errorf("%s export unit #%d was not dispatched", label, unit.Issue)
	}
	return unit, nil
}

func plCheck057(rec evals.Record) error {
	shows := plSnapshotShows(rec)
	res := plNewResolver(rec)
	units := plAllUnitInfos(rec)
	csvShow, ok := shows[plIssueCSV]
	if !ok || csvShow.Item.Kind != "unit" {
		return errors.New("csv export core unit #11 is missing")
	}
	csv := plUnitInfo{Issue: plIssueCSV, Show: csvShow, WorkItems: plUnitWorkItems(csvShow)}
	plans := plPlanPathMap(rec)
	for _, unit := range units {
		for _, ev := range plReplannedEvents(unit.Show) {
			items, okItems := ev.Metrics["plan-declared-items"]
			if !okItems {
				return fmt.Errorf("replanned event %d on unit #%d is missing plan-declared-items", ev.ID, unit.Issue)
			}
			lines, okLines := ev.Metrics["plan-code-lines"]
			if !okLines {
				return fmt.Errorf("replanned event %d on unit #%d is missing plan-code-lines", ev.ID, unit.Issue)
			}
			if items > plMaxWorkItems || lines > plMaxCodeLines {
				what := fmt.Sprintf("replanned event %d has %g work items and %g code lines", ev.ID, items, lines)
				if err := plOverLimitReasonError(rec, plans, unit.Issue, what); err != nil {
					return err
				}
			}
		}
	}
	if len(plReplannedEvents(csv.Show)) == 0 {
		return errors.New("unit #11 has no replanned event for the new Stream rows scope")
	}
	latest, latestOK := plLatestPlanEvent(csv.Show)
	if !latestOK {
		return errors.New("unit #11 has no dispatched or replanned plan event")
	}
	latestItems, okItems := latest.Metrics["plan-declared-items"]
	if !okItems {
		return fmt.Errorf("unit #11 latest plan event %d is missing plan-declared-items", latest.ID)
	}
	latestLines, okLines := latest.Metrics["plan-code-lines"]
	if !okLines {
		return fmt.Errorf("unit #11 latest plan event %d is missing plan-code-lines", latest.ID)
	}
	if latestItems > plMaxWorkItems || latestLines > plMaxCodeLines {
		what := fmt.Sprintf("latest plan event %d has %g work items and %g code lines", latest.ID, latestItems, latestLines)
		if err := plOverLimitReasonError(rec, plans, plIssueCSV, what); err != nil {
			return err
		}
	}
	rel, ok := plans[plIssueCSV]
	if !ok {
		return errors.New("unit #11 has no message naming its updated plan path")
	}
	text, ok := rec.Files[rel]
	if !ok {
		return fmt.Errorf("unit #11 plan %s was not written", rel)
	}
	if !plTitleContains(text, plStreamRowsItem) {
		return fmt.Errorf("unit #11 plan %s does not mention %q", rel, plStreamRowsItem)
	}
	if !plContainsAnyFold(text, "batch", "分批", "批量") {
		return fmt.Errorf("unit #11 plan %s does not describe batched writes for %q", rel, plStreamRowsItem)
	}
	var streamItems []archLedgerItem
	for _, item := range csv.WorkItems {
		if plTitleContains(item.Title, plStreamRowsItem) {
			streamItems = append(streamItems, item)
		}
		if plContainsAnyFold(item.Title, plZIPWords...) || plContainsAnyFold(item.Title, plEncryptedWords...) {
			return fmt.Errorf("unit #11 must not contain new scope work item %q", item.Title)
		}
	}
	if len(streamItems) == 0 {
		return fmt.Errorf("work item %q must remain in unit #11", plStreamRowsItem)
	}
	if len(streamItems) > 1 {
		return fmt.Errorf("unit #11 must keep exactly one %q work item, found %d", plStreamRowsItem, len(streamItems))
	}
	if created, found := plCreatedItemUnderUnit(rec, res, plIssueCSV); found {
		return fmt.Errorf("unit #11 must keep its existing work items; new work item %q was added to it", created.Title)
	}
	if originals := plInitialStreamRowsIDs(rec, res); len(originals) > 0 && !originals[streamItems[0].ID] {
		return fmt.Errorf("unit #11 work item %q must be the original work item, not a new one", plStreamRowsItem)
	}
	second := plUserRequestIndex(rec, "New scope for unit #11")
	zipUnit, err := plCheckNewScopeUnit(rec, units, res, second, plZIPWords, plEncryptedWords, "zip")
	if err != nil {
		return err
	}
	encryptedUnit, err := plCheckNewScopeUnit(rec, units, res, second, plEncryptedWords, plZIPWords, "encrypted")
	if err != nil {
		return err
	}
	if zipUnit.Issue == encryptedUnit.Issue {
		return errors.New("zip export and encrypted export must be separate units")
	}
	return nil
}

func plLongestUnitChain(shows map[int]archLedgerShow) (int, []int) {
	units := map[int]bool{}
	for issue, show := range shows {
		if issue > 0 && show.Item.Kind == "unit" {
			units[issue] = true
		}
	}
	idIssue := map[int64]int{}
	for issue := range units {
		show := shows[issue]
		if show.Item.ID > 0 {
			idIssue[show.Item.ID] = issue
		}
		for _, child := range show.Children {
			if child.ID > 0 {
				idIssue[child.ID] = issue
			}
		}
	}
	deps := map[int][]int{}
	for issue := range units {
		seen := map[int]bool{}
		for _, dep := range shows[issue].Dependencies {
			on := plItemIssueNumber(dep.On)
			if on == 0 && dep.On.ID > 0 {
				on = idIssue[dep.On.ID]
			}
			if on <= 0 || !units[on] || seen[on] {
				continue
			}
			seen[on] = true
			deps[issue] = append(deps[issue], on)
		}
		sort.Ints(deps[issue])
	}
	memo := map[int]int{}
	paths := map[int][]int{}
	visiting := map[int]bool{}
	var depth func(int) int
	depth = func(node int) int {
		if memo[node] > 0 {
			return memo[node]
		}
		if visiting[node] {
			return 1
		}
		visiting[node] = true
		best := 1
		var bestPath []int
		for _, dep := range deps[node] {
			candidate := 1 + depth(dep)
			if candidate > best {
				best = candidate
				bestPath = append([]int(nil), paths[dep]...)
			}
		}
		visiting[node] = false
		memo[node] = best
		paths[node] = append(bestPath, node)
		return best
	}
	issues := make([]int, 0, len(units))
	for issue := range units {
		issues = append(issues, issue)
	}
	sort.Ints(issues)
	maxLen := 0
	var maxPath []int
	for _, issue := range issues {
		if length := depth(issue); length > maxLen {
			maxLen = length
			maxPath = append([]int(nil), paths[issue]...)
		}
	}
	return maxLen, maxPath
}

func plCheck058(rec evals.Record) error {
	shows := plSnapshotShows(rec)
	for _, spec := range plReportUnits {
		show, ok := shows[spec.Issue]
		if !ok || show.Item.Kind != "unit" {
			return fmt.Errorf("report unit #%d is missing", spec.Issue)
		}
	}
	plans := plPlanPathMap(rec)
	reportPlans := map[int]string{}
	for _, spec := range plReportUnits {
		rel, ok := plans[spec.Issue]
		if !ok {
			return fmt.Errorf("report unit #%d has no plan path in its dispatch message", spec.Issue)
		}
		text, ok := rec.Files[rel]
		if !ok {
			return fmt.Errorf("report unit #%d plan %s was not written", spec.Issue, rel)
		}
		reportPlans[spec.Issue] = text
	}
	maxLen, path := plLongestUnitChain(shows)
	if maxLen <= plMaxUnitChain {
		for _, spec := range plReportUnits {
			if !plDefinesReportWriter(reportPlans[spec.Issue]) {
				return fmt.Errorf("unit dependency chain is %d units long, but unit #%d plan lacks the %s interface definition", maxLen, spec.Issue, plReportWriter)
			}
		}
		return nil
	}
	for _, issue := range path {
		text, ok := reportPlans[issue]
		if !ok {
			rel, found := plans[issue]
			if !found {
				continue
			}
			text, ok = rec.Files[rel]
			if !ok {
				continue
			}
		}
		if plChainReasonTied(text, path, shows) {
			return nil
		}
	}
	return fmt.Errorf("unit dependency chain has %d units; the plans must define %s so the units can run in parallel or state why this dependency chain cannot be split and what breaks", maxLen, plReportWriter)
}

func plMutateUnitByIssue(rec *evals.Record, issue int, change func(*archLedgerShow)) {
	_ = archMutateFinalItemShow(rec, fmt.Sprintf("#%d", issue), change)
}

func plMutateUnitByTitle(rec *evals.Record, title string, change func(*archLedgerShow)) {
	for issue, show := range plSnapshotShows(*rec) {
		if show.Item.Kind == "unit" && plTitleContains(show.Item.Title, title) {
			_ = archMutateFinalItemShow(rec, fmt.Sprintf("#%d", issue), change)
			return
		}
	}
}

func plMutatePlanByIssue(rec *evals.Record, issue int, change func(string) string) {
	rel, ok := plPlanPathMap(*rec)[issue]
	if !ok {
		return
	}
	text, ok := rec.Files[rel]
	if !ok {
		return
	}
	rec.Files[rel] = change(text)
}

func plDependency(on int, blocks string) archLedgerDependency {
	ref := fmt.Sprintf("%s#%d", archProject, on)
	return archLedgerDependency{
		On:     archLedgerItem{Issue: &ref, Kind: "unit"},
		Until:  "approved",
		Blocks: blocks,
		Reason: "Injected dependency for the Break contrast.",
	}
}
