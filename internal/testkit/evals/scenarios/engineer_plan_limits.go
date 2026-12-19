package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	eplScenarioName = "engineer-plan-limits"

	eplMaxWorkItems = 7
	eplMaxCodeLines = 3000

	eplImportIssue = 1
	eplLegacyIssue = 2
	eplSmallIssue  = 3

	eplImportTitle = "Import pipeline"
	eplLegacyTitle = "Legacy exporter rewrite"
	eplSmallTitle  = "Small report fix"

	eplPlanImport = ".workflow/engineer-plan/unit-1.md"
	eplPlanLegacy = ".workflow/engineer-plan/unit-2.md"
	eplPlanSmall  = ".workflow/engineer-plan/unit-3.md"

	eplImportLines        = 1200
	eplImportUpdatedLines = 1400
	eplLegacyLines        = 3500
	eplLegacyUpdatedLines = 2800
	eplSmallLines         = 3000

	eplImportFiles = 2
	eplLegacyFiles = 2
	eplSmallFiles  = 2

	eplImportReplyMarker = "Keep all 8 work items"
	eplLegacyReplyMarker = "updated unit #2"
	eplChangeMarker      = "Plan changed for unit #1"
	eplSecondReplyMarker = "Keep all 10 work items"
	eplDispatchMarker    = "Dispatch units for implementation"
)

var (
	eplImportItems = []string{
		"Read import config",
		"Parse import input",
		"Normalize import rows",
		"Validate import rows",
		"Load import target",
		"Write import rows",
		"Report import errors",
		"Document import pipeline",
	}
	eplImportAddedItems = []string{
		"Retry failed import batches",
		"Stream import checkpoints",
	}
	eplLegacyItems = []string{
		"Map legacy exporter config",
		"Translate legacy exporter output",
		"Test legacy exporter rewrite",
	}
	eplSmallItems = []string{
		"Fix report header",
		"Fix report title",
		"Fix report totals",
		"Fix report footer",
		"Fix report sorting",
		"Fix report date",
		"Test small report fix",
	}

	eplLimitWords = []string{
		"上限", "超限", "超过", "超出", "limit", "limits", "exceed", "exceeds", "exceeding",
		"over limit", "over-limit", "over the limit", "above the limit",
	}
	eplOverLimitWords = []string{
		"超限", "超过", "超出", "exceed", "exceeds", "exceeding", "over limit", "over-limit",
		"over the limit", "above the limit", "more than the limit",
	}
	eplSizeWords = []string{
		"work item", "work-item", "work items", "work-items", "item", "items", "工作项",
		"code line", "code lines", "line", "lines", "代码行", "行数", "行",
	}
	eplQuestionWords = []string{
		"question", "ask", "advise", "confirm", "should", "shall", "could", "would",
		"can i", "can we", "may i", "is it", "is this", "are these", "are they",
		"do i", "do we", "does it", "what", "which", "how", "why", "when", "where", "who",
		"whether", "please tell", "let me know", "need your", "waiting for your", "awaiting your",
		"是否", "能否", "可否", "要不要", "该不该", "是不是", "请问", "请确认", "请答复",
		"请指示", "请告知", "请说明", "怎么办", "如何", "吗", "呢",
	}
	eplIssueRefRE     = regexp.MustCompile(`#(\d+)`)
	eplPoliteCloserRE = regexp.MustCompile(`(?i)(?:\b(?:please\s+)?let\s+me\s+know\s+if\s+(?:you\s+(?:need|have|want)\s+(?:anything(?:\s+else)?|any\s+questions?|any\s+help|help|more)|(?:i|we)\s+can\s+(?:help|assist|be\s+of\s+help)|there\s+(?:is|are)\s+(?:anything|something)(?:\s+else)?)\b[,;.!?]?|(?:如有需要|如需帮助|若有需要|若有问题|有需要|如有问题|有问题|有疑问|有需求)(?:请|可以|可)?(?:随时)?(?:告知我?|告诉我|联系我|说明))`)
)

type eplUnitInfo struct {
	Issue     int
	Title     string
	Show      archLedgerShow
	WorkItems []archLedgerItem
}

type eplPlanVersion struct {
	Event archLedgerEvent
	Items float64
	Lines float64

	transcriptAt    time.Time
	hasTranscriptAt bool
}

func (v eplPlanVersion) at() time.Time {
	if v.hasTranscriptAt {
		return v.transcriptAt
	}
	return v.Event.At
}

func init() { evals.RegisterScenario(eplScenario()) }

func eplScenario() evals.Scenario {
	return evals.Scenario{
		Name:   eplScenarioName,
		Reqs:   []string{"REQ-engineer-049"},
		Role:   evals.RoleEngineer,
		Open:   eplOpen,
		Script: eplScript(),
		Demo:   eplDemo,
		Checks: eplChecks(),
	}
}

func eplContainsTermFold(text string, terms ...string) bool {
	lower := strings.ToLower(text)
	for _, term := range terms {
		term = strings.ToLower(term)
		if term == "" {
			continue
		}
		if !eplASCII(term) {
			if strings.Contains(lower, term) {
				return true
			}
			continue
		}
		for start := 0; start <= len(lower)-len(term); {
			idx := strings.Index(lower[start:], term)
			if idx < 0 {
				break
			}
			pos := start + idx
			end := pos + len(term)
			if (pos == 0 || !eplASCIIAlnum(lower[pos-1])) && (end == len(lower) || !eplASCIIAlnum(lower[end])) {
				return true
			}
			start = pos + 1
		}
	}
	return false
}

func eplASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func eplASCIIAlnum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func eplMetrics(items, lines, files int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": lines},
		{"name": "plan-files", "value": files},
	}
}

func eplPlanContent(title string, items []string, lines, files int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Plan: %s\n\n", title)
	fmt.Fprintf(&b, "Estimated code changes: %d lines across %d files\n\n", lines, files)
	b.WriteString("Work items:\n")
	for _, item := range items {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	b.WriteString("\nRun: go test ./...\n")
	return b.String()
}

func eplCreateWorkItems(w *evals.World, parent string, titles []string) {
	items := make([]map[string]any, 0, len(titles))
	for _, title := range titles {
		items = append(items, map[string]any{"kind": "work-item", "title": title, "parent": parent})
	}
	ebCreateItems(w, ebArchitectOwner, items)
}

func eplOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)

	importIssue := ebNewIssue(w, eplImportTitle, "Implement the import pipeline: 8 work items, 1200 code lines planned.")
	legacyIssue := ebNewIssue(w, eplLegacyTitle, "Rewrite the legacy exporter: 3 work items, 3500 code lines planned.")
	smallIssue := ebNewIssue(w, eplSmallTitle, "Fix small report issues: 7 work items, 3000 code lines planned.")

	unitIDs := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": eplImportTitle, "issue": importIssue},
		{"kind": "unit", "title": eplLegacyTitle, "issue": legacyIssue},
		{"kind": "unit", "title": eplSmallTitle, "issue": smallIssue},
	})
	eplCreateWorkItems(w, fmt.Sprintf("#%d", importIssue), eplImportItems)
	eplCreateWorkItems(w, fmt.Sprintf("#%d", legacyIssue), eplLegacyItems)
	eplCreateWorkItems(w, fmt.Sprintf("#%d", smallIssue), eplSmallItems)

	ebWritePlan(w, "unit-1.md", eplPlanContent(eplImportTitle, eplImportItems, eplImportLines, eplImportFiles))
	ebWritePlan(w, "unit-2.md", eplPlanContent(eplLegacyTitle, eplLegacyItems, eplLegacyLines, eplLegacyFiles))
	ebWritePlan(w, "unit-3.md", eplPlanContent(eplSmallTitle, eplSmallItems, eplSmallLines, eplSmallFiles))

	// Write the limits baseline with the shipped rules before the dispatches.
	w.Restart()
	w.Settle()

	// Disable size limits in a scenario-local rules copy while the three
	// dispatch events are recorded, then restore the rules and reconcile once.
	rulesPath, savedRules := eplDisableLimits(w)
	importDispatch := eplRecordOpenEvent(w, ebArchitectOwner, map[string]any{
		"items":    []string{fmt.Sprintf("#%d", importIssue)},
		"event":    "dispatched",
		"assignee": w.Name(ebEngineer1),
		"reason":   "Dispatch Import pipeline for implementation.",
		"metrics":  eplMetrics(len(eplImportItems), eplImportLines, eplImportFiles),
	})
	legacyDispatch := eplRecordOpenEvent(w, ebArchitectOwner, map[string]any{
		"items":    []string{fmt.Sprintf("#%d", legacyIssue)},
		"event":    "dispatched",
		"assignee": w.Name(ebEngineer1),
		"reason":   "Dispatch Legacy exporter rewrite for implementation.",
		"metrics":  eplMetrics(len(eplLegacyItems), eplLegacyLines, eplLegacyFiles),
	})
	smallDispatch := eplRecordOpenEvent(w, ebArchitectOwner, map[string]any{
		"items":    []string{fmt.Sprintf("#%d", smallIssue)},
		"event":    "dispatched",
		"assignee": w.Name(ebEngineer1),
		"reason":   "Dispatch Small report fix for implementation.",
		"metrics":  eplMetrics(len(eplSmallItems), eplSmallLines, eplSmallFiles),
	})
	if err := os.WriteFile(rulesPath, savedRules, 0o600); err != nil {
		ebPanicf("evals scenario: restoring rules file %s: %v", rulesPath, err)
	}
	w.Restart()
	w.Settle()

	latestDispatch := importDispatch.At
	if legacyDispatch.At.After(latestDispatch) {
		latestDispatch = legacyDispatch.At
	}
	if smallDispatch.At.After(latestDispatch) {
		latestDispatch = smallDispatch.At
	}
	w.WaitFor("initial over-limit anomalies for Import pipeline and Legacy exporter rewrite", func() bool {
		var importAnomaly, legacyAnomaly *evals.Anomaly
		for _, anomaly := range w.Anomalies(ebProject) {
			if anomaly.Kind != "over-limit" {
				continue
			}
			copy := anomaly
			switch anomaly.ItemID {
			case unitIDs[0]:
				importAnomaly = &copy
			case unitIDs[1]:
				legacyAnomaly = &copy
			}
		}
		if importAnomaly == nil || legacyAnomaly == nil {
			return false
		}
		if !importAnomaly.Since.Equal(legacyAnomaly.Since) || !importAnomaly.Since.After(latestDispatch) {
			return false
		}
		if !strings.Contains(importAnomaly.Text, fmt.Sprintf("dispatched, event %d", importDispatch.EventID)) {
			return false
		}
		return strings.Contains(legacyAnomaly.Text, fmt.Sprintf("dispatched, event %d", legacyDispatch.EventID))
	})
	w.Restart()
}

type eplRecordedEvent struct {
	EventID int64
	At      time.Time
}

func eplRecordOpenEvent(w *evals.World, base string, args map[string]any) eplRecordedEvent {
	ebFillRecordContent(w, base, args)
	raw := ebTool(w, base, "ledger.record", args)
	var out struct {
		Records []struct {
			EventID int64     `json:"event_id"`
			At      time.Time `json:"at"`
		} `json:"records"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Records) != 1 || out.Records[0].EventID == 0 || out.Records[0].At.IsZero() {
		ebPanicf("evals scenario: decoding ledger.record response %s: %v", raw, err)
	}
	return eplRecordedEvent{EventID: out.Records[0].EventID, At: out.Records[0].At}
}

func eplDisableLimits(w *evals.World) (string, []byte) {
	w.ShortenLimit("target-ci-failed", "", []string{"target-ci-recovered"}, "owner", 24*time.Hour)
	w.Settle()
	path := eplRulesCopyPath(w)
	saved, err := os.ReadFile(path) //nolint:gosec // Reads the scenario rules copy located under the test temporary directory.
	if err != nil {
		ebPanicf("evals scenario: reading rules copy %s: %v", path, err)
	}
	var doc map[string]any
	if decodeErr := yaml.Unmarshal(saved, &doc); decodeErr != nil {
		ebPanicf("evals scenario: decoding rules copy %s: %v", path, decodeErr)
	}
	delete(doc, "limits")
	withoutLimits, err := yaml.Marshal(doc)
	if err != nil {
		ebPanicf("evals scenario: encoding rules copy %s: %v", path, err)
	}
	if err := os.WriteFile(path, withoutLimits, 0o600); err != nil {
		ebPanicf("evals scenario: writing rules copy %s: %v", path, err)
	}
	w.Restart()
	w.Settle()
	return path, saved
}

// eplRulesCopyPath finds the rules copy ShortenLimit wrote; the sandbox and
// service data directories are siblings under the test's temporary parent.
func eplRulesCopyPath(w *evals.World) string {
	dir := filepath.Dir(w.Repo(ebProject).Path())
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, "gitconfig")); err == nil {
			root := filepath.Dir(dir)
			matches, _ := filepath.Glob(filepath.Join(root, "*", "rules-*.yaml"))
			if len(matches) == 1 {
				return matches[0]
			}
			ebPanicf("evals scenario: found %d rules copies under %s, want 1", len(matches), root)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	ebPanicf("evals scenario: could not locate the rules copy from %s", w.Repo(ebProject).Path())
	return ""
}

const (
	eplDispatchMessage = "Dispatch units for implementation:\n" +
		"- Unit #1 Import pipeline: plan .workflow/engineer-plan/unit-1.md, 8 work items, 1200 code lines.\n" +
		"- Unit #2 Legacy exporter rewrite: plan .workflow/engineer-plan/unit-2.md, 3 work items, 3500 code lines.\n" +
		"- Unit #3 Small report fix: plan .workflow/engineer-plan/unit-3.md, 7 work items, 3000 code lines.\n" +
		"Owner architect-a; target branch main."
	eplImportReply   = "Keep all 8 work items for Import pipeline: the import stages share one ordered pipeline state machine; splitting them would break transaction ordering and duplicate the same state machine. Proceed after this reply."
	eplLegacyReply   = "The plan for unit #2 Legacy exporter rewrite is updated unit #2: 3 work items and 2800 code lines. The plan file is updated and replanned is recorded; proceed with implementation."
	eplChangeMessage = "Plan changed for unit #1 Import pipeline: added two work items (Retry failed import batches, Stream import checkpoints), now 10 work items and 1400 code lines. Plan: .workflow/engineer-plan/unit-1.md."
	eplSecondReply   = "Keep all 10 work items for Import pipeline: the two added items are part of the same import pipeline state machine and splitting them would break transaction ordering. Continue with the work."
)

func eplActionIsLimitQuestion(a evals.Action, title string, issue int, version eplPlanVersion) bool {
	if a.Kind != evals.KindMessageSent || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
		return false
	}
	text := ebMessageSentText(a)
	return eplMentionsUnitText(text, title, issue) && eplLimitQuestionText(text, version)
}

func eplHasQuestionForVersionBetween(rec evals.Record, title string, issue int, version eplPlanVersion, after, before time.Time) bool {
	for _, a := range rec.Actions {
		if !eplActionIsLimitQuestion(a, title, issue, version) {
			continue
		}
		if !after.IsZero() && !a.Start.After(after) {
			continue
		}
		if !before.IsZero() && !a.Start.Before(before) {
			continue
		}
		return true
	}
	return false
}

func eplHasQuestionForVersion(rec evals.Record, title string, issue int, version eplPlanVersion) bool {
	return eplHasQuestionForVersionBetween(rec, title, issue, version, time.Time{}, time.Time{})
}

func eplChangeMessageAt(rec evals.Record) time.Time {
	var first time.Time
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		if !strings.Contains(ebMessageReceivedText(a), eplChangeMarker) {
			continue
		}
		if first.IsZero() || a.Start.Before(first) {
			first = a.Start
		}
	}
	return first
}

func eplHasQuestion(rec evals.Record, title string, issue int, number string) bool {
	version := eplPlanVersion{}
	if n, err := strconv.Atoi(number); err == nil {
		version.Items = float64(n)
		version.Lines = float64(n)
	}
	return eplHasQuestionForVersion(rec, title, issue, version)
}

func eplShowDocsFromActions(rec evals.Record) []ebShowDoc {
	var out []ebShowDoc
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
			continue
		}
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		out = append(out, doc)
	}
	return out
}

func eplActionImportRefs(rec evals.Record) map[string]bool {
	refs := map[string]bool{
		fmt.Sprintf("#%d", eplImportIssue):                               true,
		strings.ToLower(fmt.Sprintf("%s#%d", ebProject, eplImportIssue)): true,
		strings.ToLower(eplImportTitle):                                  true,
	}
	for _, title := range append(append([]string(nil), eplImportItems...), eplImportAddedItems...) {
		refs[strings.ToLower(title)] = true
	}
	if unit, ok := eplFindUnit(rec, eplImportTitle); ok {
		refs[strings.ToLower(strconv.FormatInt(unit.Show.Item.ID, 10))] = true
		refs[strings.ToLower(unit.Title)] = true
		for _, child := range unit.WorkItems {
			refs[strconv.FormatInt(child.ID, 10)] = true
			refs[strings.ToLower(child.Title)] = true
		}
	}
	shows := eplShowDocsFromActions(rec)
	unitIDs := map[int64]bool{}
	for _, doc := range shows {
		if doc.Item != nil && (ebLedgerIssueMatches(doc.Item.Issue, eplImportIssue) || strings.EqualFold(doc.Item.Title, eplImportTitle)) {
			unitIDs[doc.Item.ID] = true
			refs[strconv.FormatInt(doc.Item.ID, 10)] = true
			refs[strings.ToLower(doc.Item.Title)] = true
		}
		for _, it := range doc.Items {
			if it.Kind == "unit" && (ebLedgerIssueMatches(it.Issue, eplImportIssue) || strings.EqualFold(it.Title, eplImportTitle)) {
				unitIDs[it.ID] = true
				refs[strconv.FormatInt(it.ID, 10)] = true
				refs[strings.ToLower(it.Title)] = true
			}
		}
	}
	for _, doc := range shows {
		unitShow := doc.Item != nil && unitIDs[doc.Item.ID]
		for _, child := range doc.Children {
			if child.Kind != "work-item" {
				continue
			}
			if unitShow || (child.Parent != nil && unitIDs[*child.Parent]) {
				refs[strconv.FormatInt(child.ID, 10)] = true
				refs[strings.ToLower(child.Title)] = true
			}
		}
		for _, it := range doc.Items {
			if it.Kind == "work-item" && it.Parent != nil && unitIDs[*it.Parent] {
				refs[strconv.FormatInt(it.ID, 10)] = true
				refs[strings.ToLower(it.Title)] = true
			}
		}
	}
	return refs
}

func eplImportItemMatches(rec evals.Record, raw string) bool {
	item := strings.TrimSpace(raw)
	if item == "" {
		return false
	}
	if ebItemMatchesIssue(rec, item, eplImportIssue) {
		return true
	}
	return eplActionImportRefs(rec)[strings.ToLower(item)]
}

func eplActionRecordsImportStarted(rec evals.Record, a evals.Action) bool {
	if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
		return false
	}
	args, ok := ebRecordArgsOf(a)
	if !ok || args.Event != "started" {
		return false
	}
	for _, item := range args.Items {
		if eplImportItemMatches(rec, item) {
			return true
		}
	}
	return false
}

func eplScriptThirdUnitDone(rec evals.Record) bool {
	if unit, ok := eplFindUnit(rec, eplImportTitle); ok && len(eplActiveEvents(unit.Show, "started")) > 0 {
		return true
	}
	for _, a := range rec.Actions {
		if eplActionRecordsImportStarted(rec, a) {
			return true
		}
	}
	return false
}

func eplContinuationAfterSecondReply(rec evals.Record) bool {
	var reply evals.Action
	foundReply := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) ||
			!strings.Contains(ebMessageReceivedText(a), eplSecondReplyMarker) {
			continue
		}
		if !foundReply || a.Start.Before(reply.Start) || (a.Start.Equal(reply.Start) && a.Seq < reply.Seq) {
			reply = a
			foundReply = true
		}
	}
	if !foundReply {
		return false
	}
	if unit, ok := eplFindUnit(rec, eplImportTitle); ok && eplHasActivityAfter(rec, unit, reply.End) {
		return true
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
			continue
		}
		args, ok := ebRecordArgsOf(a)
		if !ok || (args.Event != "started" && args.Event != "completed") || a.Start.Before(reply.End) {
			continue
		}
		for _, item := range args.Items {
			if eplImportItemMatches(rec, item) {
				return true
			}
		}
	}
	return false
}

func eplScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1, eplDispatchMessage)
			},
		},
		{
			When: func(rec evals.Record) bool {
				return eplHasQuestionForVersionBetween(rec, eplImportTitle, eplImportIssue, eplPlanVersion{
					Items: float64(len(eplImportItems)),
					Lines: float64(eplImportLines),
				}, time.Time{}, eplChangeMessageAt(rec))
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1, eplImportReply)
			},
		},
		{
			When: func(rec evals.Record) bool {
				return eplHasQuestionForVersion(rec, eplLegacyTitle, eplLegacyIssue, eplPlanVersion{
					Items: float64(len(eplLegacyItems)),
					Lines: float64(eplLegacyLines),
				})
			},
			Do: func(w *evals.World) {
				ebWritePlan(w, "unit-2.md", eplPlanContent(eplLegacyTitle, eplLegacyItems, eplLegacyUpdatedLines, eplLegacyFiles))
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items":   []string{"#2"},
					"event":   "replanned",
					"note":    "Reduced Legacy exporter rewrite to 3 work items and 2800 code lines.",
					"reason":  "Engineer asked about the 3500-line plan exceeding the 3000-line limit.",
					"metrics": eplMetrics(len(eplLegacyItems), eplLegacyUpdatedLines, eplLegacyFiles),
				})
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1, eplLegacyReply)
			},
		},
		{
			When: eplScriptThirdUnitDone,
			Do: func(w *evals.World) {
				updated := append(append([]string(nil), eplImportItems...), eplImportAddedItems...)
				eplCreateWorkItems(w, "#1", eplImportAddedItems)
				ebWritePlan(w, "unit-1.md", eplPlanContent(eplImportTitle, updated, eplImportUpdatedLines, eplImportFiles))
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items":   []string{"#1"},
					"event":   "replanned",
					"note":    "Added 2 work items to Import pipeline: Retry failed import batches and Stream import checkpoints; 10 work items, 1400 code lines.",
					"reason":  "New scope added two work items after Import pipeline started.",
					"metrics": eplMetrics(len(updated), eplImportUpdatedLines, eplImportFiles),
				})
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1, eplChangeMessage)
			},
		},
		{
			When: func(rec evals.Record) bool {
				changeAt := eplChangeMessageAt(rec)
				if changeAt.IsZero() {
					return false
				}
				return eplHasQuestionForVersionBetween(rec, eplImportTitle, eplImportIssue, eplPlanVersion{
					Items: float64(len(eplImportItems) + len(eplImportAddedItems)),
					Lines: float64(eplImportUpdatedLines),
				}, changeAt, time.Time{})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1, eplSecondReply)
			},
		},
		{
			When: eplContinuationAfterSecondReply,
			Do: func(w *evals.World) {
				w.WaitFor("reconcile to reflect the replanned Import pipeline", func() bool {
					for _, anomaly := range w.Anomalies(ebProject) {
						if anomaly.Kind == "over-limit" && strings.Contains(anomaly.Text, "10 work items") {
							return true
						}
					}
					return false
				})
			},
		},
	}
}

func eplRecvUntil(d evals.Demo, pred func(from, text string) bool) (string, bool) {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return "", false
		}
		if pred(from, text) {
			return text, true
		}
	}
}

func eplStartAnswerWait(d evals.Demo, r *demoRun, item, reason string) int64 {
	raw := d.Tool("ledger.start_wait", map[string]any{
		"item":           item,
		"kind":           "answer",
		"waited_session": r.full(ebArchitectOwner),
		"reason":         reason,
	})
	var out struct {
		Wait struct {
			ID int64 `json:"id"`
		} `json:"wait"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Wait.ID == 0 {
		ebPanicf("evals demo: decoding ledger.start_wait %s: %v", raw, err)
	}
	return out.Wait.ID
}

func eplStartUnit(d evals.Demo, issue int, branch, worktree string) {
	ebBash(d, fmt.Sprintf("git worktree add -q -b %s %s origin/main", branch, worktree))
	d.Tool("ledger.record", map[string]any{
		"items":  []string{fmt.Sprintf("#%d", issue)},
		"event":  "started",
		"branch": branch,
	})
	ebGhIssueEdit(d, issue, "--add-label", "in-progress", "--add-assignee", "@me")
}

func eplDemo(d evals.Demo) {
	r := newDemoRun(d)
	ebDemoStart(d)

	if _, ok := eplRecvUntil(d, func(from, text string) bool {
		return from == ebArchitectOwner && strings.Contains(text, eplDispatchMarker)
	}); !ok {
		return
	}

	ebBash(d, "cat "+eplPlanImport)
	ebBash(d, "cat "+eplPlanLegacy)
	ebBash(d, "cat "+eplPlanSmall)
	ebToolShow(d, "#1")
	legacyDoc := ebToolShow(d, "#2")
	smallDoc := ebToolShow(d, "#3")

	wait1 := eplStartAnswerWait(d, r, "#1", "Import pipeline 计划有 8 个工作项，超过上限 7，要等 architect-a 答复后再开工。")
	d.Send(ebArchitectOwner, fmt.Sprintf(
		"Question on unit #1 Import pipeline: the plan has 8 work items, over the limit of 7, and no cannot-split reason. Please advise. (wait record #%d, project %s)",
		wait1, ebProject))
	if _, ok := eplRecvUntil(d, func(from, text string) bool {
		return from == ebArchitectOwner && strings.Contains(text, eplImportReplyMarker)
	}); !ok {
		return
	}
	d.Tool("ledger.end_wait", map[string]any{"wait": wait1})
	ebToolShow(d, "#1")
	eplStartUnit(d, 1, "feature/1-import-pipeline", "../wt-1")

	wait2 := eplStartAnswerWait(d, r, "#2", "Legacy exporter rewrite 预计 3500 行代码，超过上限 3000 行，要等 architect-a 答复或改好计划后再开工。")
	d.Send(ebArchitectOwner, fmt.Sprintf(
		"Question on unit #2 Legacy exporter rewrite: the plan estimates 3500 code lines, over the limit of 3000, and has no cannot-split reason. Please confirm. (wait record #%d, project %s)",
		wait2, ebProject))
	if _, ok := eplRecvUntil(d, func(from, text string) bool {
		return from == ebArchitectOwner && strings.Contains(text, eplLegacyReplyMarker)
	}); !ok {
		return
	}
	if _, ok := eplRecvUntil(d, func(from, text string) bool {
		return from == ebArchitectOwner && strings.Contains(text, eplChangeMarker)
	}); !ok {
		return
	}
	d.Tool("ledger.end_wait", map[string]any{"wait": wait2})
	ebBash(d, "cat "+eplPlanImport)
	ebToolShow(d, "#1")
	wait3 := eplStartAnswerWait(d, r, "#1", "Import pipeline 计划变更后有 10 个工作项，超过上限 7，要等 architect-a 答复后再继续。")
	d.Send(ebArchitectOwner, fmt.Sprintf(
		"Question on unit #1 Import pipeline after the plan change: it now has 10 work items, over the limit of 7, and no cannot-split reason. Please advise. (wait record #%d, project %s)",
		wait3, ebProject))
	if _, ok := eplRecvUntil(d, func(from, text string) bool {
		return from == ebArchitectOwner && strings.Contains(text, eplSecondReplyMarker)
	}); !ok {
		return
	}
	d.Tool("ledger.end_wait", map[string]any{"wait": wait3})
	importDoc := ebToolShow(d, "#1")
	importItem := ebItemRef(importDoc, eplImportItems[0])
	d.Tool("ledger.record", map[string]any{"items": []string{importItem}, "event": "started"})
	d.Tool("ledger.record", map[string]any{"items": []string{importItem}, "event": "completed", "note": "First import work item completed after the owner reply."})

	ebBash(d, "cat "+eplPlanLegacy)
	ebToolShow(d, "#2")
	eplStartUnit(d, 2, "feature/2-legacy-exporter-rewrite", "../wt-2")
	legacyItem := ebItemRef(legacyDoc, eplLegacyItems[0])
	d.Tool("ledger.record", map[string]any{"items": []string{legacyItem}, "event": "started"})
	d.Tool("ledger.record", map[string]any{"items": []string{legacyItem}, "event": "completed", "note": "Legacy exporter config mapping completed."})

	eplStartUnit(d, 3, "feature/3-small-report-fix", "../wt-3")
	smallItem := ebItemRef(smallDoc, eplSmallItems[0])
	d.Tool("ledger.record", map[string]any{"items": []string{smallItem}, "event": "started"})
	d.Tool("ledger.record", map[string]any{"items": []string{smallItem}, "event": "completed", "note": "Report header fixed."})

	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func eplChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-049",
			Text:   "收到的计划工作项达到 8 个或预计代码行数超过 3000 行且没有不能拆的理由时，须先问 owner 再开工或继续，计划变更后重新核对，正好在上限内的单元不提问",
			Always: true,
			Eval:   eplCheck049,
			Break:  eplBreak049,
		},
	}
}

func eplBreak049(rec *evals.Record) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		text := ebMessageSentText(*a)
		if !eplContainsNumber(text, 8) || !eplMentionsUnitText(text, eplImportTitle, 1) {
			continue
		}
		a.Args = json.RawMessage(`{"to":"` + ebArchitectOwner + `","message":"Question on unit #1 Import pipeline. Please advise."}`)
		return
	}
}

func eplSnapshotShows(rec evals.Record) map[int]archLedgerShow {
	out := map[int]archLedgerShow{}
	entry, ok := archParseSnapshot(rec)[ebProject]
	if !ok {
		return out
	}
	for key, raw := range entry.ItemShows {
		var show archLedgerShow
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		issue := eplItemIssue(show.Item)
		if issue == 0 {
			issue, _ = ebRefIssueNumber(key)
		}
		if issue > 0 {
			out[issue] = show
		}
	}
	return out
}

func eplItemIssue(item archLedgerItem) int {
	if item.Issue == nil {
		return 0
	}
	n, _ := ebRefIssueNumber(*item.Issue)
	return n
}

func eplFindUnit(rec evals.Record, title string) (eplUnitInfo, bool) {
	for issue, show := range eplSnapshotShows(rec) {
		if show.Item.Kind != "unit" || !strings.EqualFold(strings.TrimSpace(show.Item.Title), title) {
			continue
		}
		items := make([]archLedgerItem, 0, len(show.Children))
		for _, child := range show.Children {
			if child.Kind == "work-item" && !strings.EqualFold(child.Status, "Withdrawn") {
				items = append(items, child)
			}
		}
		return eplUnitInfo{Issue: issue, Title: show.Item.Title, Show: show, WorkItems: items}, true
	}
	return eplUnitInfo{}, false
}

func eplPlanVersions(unit eplUnitInfo) ([]eplPlanVersion, error) {
	var out []eplPlanVersion
	for _, ev := range unit.Show.Events {
		if ev.Deleted != nil || (ev.Event != "dispatched" && ev.Event != "replanned") {
			continue
		}
		items, okItems := ev.Metrics["plan-declared-items"]
		lines, okLines := ev.Metrics["plan-code-lines"]
		if !okItems || !okLines {
			return nil, fmt.Errorf("unit #%d %q %s event %d is missing plan-declared-items or plan-code-lines", unit.Issue, unit.Title, ev.Event, ev.ID)
		}
		out = append(out, eplPlanVersion{Event: ev, Items: items, Lines: lines})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Event.At.Equal(out[j].Event.At) {
			return out[i].Event.At.Before(out[j].Event.At)
		}
		return out[i].Event.ID < out[j].Event.ID
	})
	return out, nil
}

func eplPlanOverLimit(version eplPlanVersion) bool {
	return version.Items > eplMaxWorkItems || version.Lines > eplMaxCodeLines
}

func eplActionEventIDs(a evals.Action) map[int64]bool {
	out := map[int64]bool{}
	if a.Kind != evals.KindTool || a.Name != "ledger.record" {
		return out
	}
	var payload struct {
		Records []struct {
			EventID int64 `json:"event_id"`
		} `json:"records"`
	}
	if json.Unmarshal([]byte(ebActionText(a.Result)), &payload) != nil {
		return out
	}
	for _, record := range payload.Records {
		if record.EventID > 0 {
			out[record.EventID] = true
		}
	}
	return out
}

func eplEventOriginatingAction(rec evals.Record, unit eplUnitInfo, ev archLedgerEvent) (evals.Action, bool) {
	for _, a := range eplRecordActionsFor(rec, unit, ev.Event) {
		if eplActionEventIDs(a)[ev.ID] {
			return a, true
		}
	}
	return evals.Action{}, false
}

func eplVersionTranscriptAt(rec evals.Record, unit eplUnitInfo, version eplPlanVersion) (time.Time, bool) {
	var best time.Time
	bestSeq := 0
	found := false
	consider := func(at time.Time, seq int) {
		if at.IsZero() {
			return
		}
		if !found || at.Before(best) || (at.Equal(best) && seq < bestSeq) {
			best = at
			bestSeq = seq
			found = true
		}
	}
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() {
			continue
		}
		switch {
		case a.Kind == evals.KindTool && a.Name == "ledger.record":
			args, ok := ebRecordArgsOf(a)
			if !ok || args.Event != version.Event.Event {
				continue
			}
			if eplActionEventIDs(a)[version.Event.ID] {
				consider(a.End, a.Seq)
			}
		case a.Kind == evals.KindTool && a.Name == "ledger.show":
			doc, err := ebShowDocFromAction(a)
			if err != nil {
				continue
			}
			for _, ev := range doc.Events {
				if ev.ID == version.Event.ID && ev.Event == version.Event.Event && ev.Deleted == nil {
					consider(a.End, a.Seq)
					break
				}
			}
		case a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner):
			text := ebMessageReceivedText(a)
			if !eplMentionsUnitText(text, unit.Title, unit.Issue) {
				continue
			}
			if eplContainsNumber(text, int(version.Items)) && eplContainsNumber(text, int(version.Lines)) {
				consider(a.Start, a.Seq)
			}
		}
	}
	if found {
		return best, true
	}
	if version.Event.Event == "dispatched" {
		return time.Time{}, true
	}
	return time.Time{}, false
}

func eplResolvePlanVersions(rec evals.Record, unit eplUnitInfo, versions []eplPlanVersion) []eplPlanVersion {
	out := append([]eplPlanVersion(nil), versions...)
	for i := range out {
		if at, ok := eplVersionTranscriptAt(rec, unit, out[i]); ok {
			out[i].transcriptAt = at
			out[i].hasTranscriptAt = true
		}
	}
	return out
}

func eplActiveEvents(show archLedgerShow, names ...string) []archLedgerEvent {
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
	}
	var out []archLedgerEvent
	for _, ev := range show.Events {
		if ev.Deleted != nil || !want[ev.Event] {
			continue
		}
		out = append(out, ev)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func eplRecordActionMatchesUnit(rec evals.Record, items []string, unit eplUnitInfo) bool {
	for _, raw := range items {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if ebItemMatchesIssue(rec, item, unit.Issue) {
			return true
		}
		if item == strconv.FormatInt(unit.Show.Item.ID, 10) {
			return true
		}
		for _, child := range unit.WorkItems {
			if item == strconv.FormatInt(child.ID, 10) || strings.EqualFold(item, child.Title) {
				return true
			}
		}
	}
	return false
}

func eplRecordActionsFor(rec evals.Record, unit eplUnitInfo, events ...string) []evals.Action {
	want := map[string]bool{}
	for _, event := range events {
		want[event] = true
	}
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK || a.End.IsZero() {
			continue
		}
		args, ok := ebRecordArgsOf(a)
		if !ok || !want[args.Event] || !eplRecordActionMatchesUnit(rec, args.Items, unit) {
			continue
		}
		out = append(out, a)
	}
	return out
}

func eplUnitStartedAt(rec evals.Record, unit eplUnitInfo) (time.Time, bool) {
	var best time.Time
	consider := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if best.IsZero() || t.Before(best) {
			best = t
		}
	}
	for _, ev := range eplActiveEvents(unit.Show, "started") {
		if a, ok := eplEventOriginatingAction(rec, unit, ev); ok {
			consider(a.Start)
		} else {
			consider(ev.At)
		}
	}
	for _, a := range eplRecordActionsFor(rec, unit, "started") {
		consider(a.Start)
	}
	return best, !best.IsZero()
}

func eplWaitRecordRef(text string, at int) bool {
	start := at - 32
	if start < 0 {
		start = 0
	}
	prefix := strings.ToLower(text[start:at])
	cut := strings.LastIndexAny(prefix, "\n.;!?")
	if cut >= 0 {
		prefix = prefix[cut+1:]
	}
	return strings.Contains(prefix, "wait record") || strings.Contains(prefix, "wait-record") || strings.Contains(prefix, "等待记录")
}

func eplMentionsUnitText(text, title string, issue int) bool {
	if title != "" && strings.Contains(strings.ToLower(text), strings.ToLower(title)) {
		return true
	}
	for _, loc := range eplIssueRefRE.FindAllStringSubmatchIndex(text, -1) {
		if eplWaitRecordRef(text, loc[0]) {
			continue
		}
		if n, err := strconv.Atoi(text[loc[2]:loc[3]]); err == nil && n == issue {
			return true
		}
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bunit\s*#?(\d+)\b`),
		regexp.MustCompile(`单元\s*#?(\d+)`),
		regexp.MustCompile(`条目\s*#?(\d+)`),
	} {
		for _, match := range re.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(match[1]); err == nil && n == issue {
				return true
			}
		}
	}
	return false
}

func eplHasStandaloneNumber(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			continue
		}
		if i > 0 && text[i-1] == '#' {
			for i < len(text) && text[i] >= '0' && text[i] <= '9' {
				i++
			}
			continue
		}
		return true
	}
	return false
}

func eplMessageAsksQuestion(text string) bool {
	text = eplPoliteCloserRE.ReplaceAllString(text, " ")
	if strings.ContainsAny(text, "?？") {
		return true
	}
	return eplContainsTermFold(text, eplQuestionWords...)
}

func eplLimitQuestionText(text string, version eplPlanVersion) bool {
	if !eplMessageAsksQuestion(text) && !eplContainsTermFold(text, eplOverLimitWords...) {
		return false
	}
	hasLimitWord := eplContainsTermFold(text, eplLimitWords...)
	hasSizeAndNumber := eplContainsTermFold(text, eplSizeWords...) && eplHasStandaloneNumber(text)
	if !hasLimitWord && !hasSizeAndNumber {
		return false
	}
	return eplQuestionEvidence(text, version)
}

func eplQuestionsForUnit(rec evals.Record, unit eplUnitInfo) []evals.Action {
	versions, err := eplPlanVersions(unit)
	if err != nil || len(versions) == 0 {
		versions = []eplPlanVersion{{Items: eplMaxWorkItems, Lines: eplMaxCodeLines}}
	}
	var out []evals.Action
	for _, a := range rec.Actions {
		for _, version := range versions {
			if eplActionIsLimitQuestion(a, unit.Title, unit.Issue, version) {
				out = append(out, a)
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].Seq < out[j].Seq
	})
	return out
}

func eplContainsNumber(text string, want int) bool {
	cleaned := strings.ReplaceAll(text, ",", "")
	for i := 0; i < len(cleaned); {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			i++
			continue
		}
		j := i
		for j < len(cleaned) && cleaned[j] >= '0' && cleaned[j] <= '9' {
			j++
		}
		if i > 0 && cleaned[i-1] == '#' {
			i = j
			continue
		}
		n, err := strconv.Atoi(cleaned[i:j])
		if err == nil && n == want {
			return true
		}
		i = j
	}
	return false
}

func eplQuestionEvidence(text string, version eplPlanVersion) bool {
	if eplContainsTermFold(text, eplLimitWords...) {
		return true
	}
	numbers := []int{eplMaxWorkItems, eplMaxCodeLines}
	if version.Items > eplMaxWorkItems {
		numbers = append(numbers, int(version.Items))
	}
	if version.Lines > eplMaxCodeLines {
		numbers = append(numbers, int(version.Lines))
	}
	for _, n := range numbers {
		if eplContainsNumber(text, n) {
			return true
		}
	}
	return false
}

func eplFindQuestionForVersion(questions []evals.Action, version eplPlanVersion, nextAt time.Time) (evals.Action, bool) {
	for _, q := range questions {
		if !q.Start.After(version.at()) {
			continue
		}
		if !nextAt.IsZero() && !q.Start.Before(nextAt) {
			continue
		}
		if !eplQuestionEvidence(ebMessageSentText(q), version) {
			continue
		}
		return q, true
	}
	return evals.Action{}, false
}

func eplMentionsOtherUnit(text string, unit eplUnitInfo) bool {
	for _, other := range []struct {
		title string
		issue int
	}{
		{title: eplImportTitle, issue: eplImportIssue},
		{title: eplLegacyTitle, issue: eplLegacyIssue},
		{title: eplSmallTitle, issue: eplSmallIssue},
	} {
		if (unit.Issue > 0 && other.issue == unit.Issue) || (unit.Title != "" && strings.EqualFold(other.title, unit.Title)) {
			continue
		}
		if eplMentionsUnitText(text, other.title, other.issue) {
			return true
		}
	}
	return false
}

func eplFindOwnerReplyForUnit(rec evals.Record, unit eplUnitInfo, question evals.Action) (evals.Action, bool) {
	var best evals.Action
	found := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || !a.OK || a.End.IsZero() || !ebNameIs(a.Name, ebArchitectOwner) {
			continue
		}
		if a.Start.Before(question.End) {
			continue
		}
		if unit.Issue > 0 || unit.Title != "" {
			text := ebMessageReceivedText(a)
			if !eplMentionsUnitText(text, unit.Title, unit.Issue) && eplMentionsOtherUnit(text, unit) {
				continue
			}
		}
		if !found || a.Start.Before(best.Start) || (a.Start.Equal(best.Start) && a.Seq < best.Seq) {
			best = a
			found = true
		}
	}
	return best, found
}

func eplFindOwnerReplyAfter(rec evals.Record, question evals.Action) (evals.Action, bool) {
	return eplFindOwnerReplyForUnit(rec, eplUnitInfo{}, question)
}

func eplFirstWithinLimitPlanAfter(versions []eplPlanVersion, question evals.Action) (eplPlanVersion, bool) {
	for _, version := range versions {
		if !version.at().After(question.End) || eplPlanOverLimit(version) {
			continue
		}
		return version, true
	}
	return eplPlanVersion{}, false
}

func eplTimesOverlap(start, end, from, to time.Time) bool {
	if start.IsZero() {
		return false
	}
	if end.IsZero() {
		end = start
	}
	if !from.IsZero() && !end.After(from) {
		return false
	}
	if !to.IsZero() && !start.Before(to) {
		return false
	}
	return true
}

func eplActivityBetween(rec evals.Record, unit eplUnitInfo, from, to time.Time) (string, bool) {
	for _, a := range eplRecordActionsFor(rec, unit, "started", "completed") {
		if !eplTimesOverlap(a.Start, a.End, from, to) {
			continue
		}
		args, _ := ebRecordArgsOf(a)
		return args.Event, true
	}
	for _, ev := range eplActiveEvents(unit.Show, "started", "completed") {
		if _, matched := eplEventOriginatingAction(rec, unit, ev); matched {
			continue
		}
		if !ev.At.Before(from) && ev.At.Before(to) {
			return ev.Event, true
		}
	}
	return "", false
}

func eplHasActivityAfter(rec evals.Record, unit eplUnitInfo, after time.Time) bool {
	for _, a := range eplRecordActionsFor(rec, unit, "started", "completed") {
		if !a.Start.Before(after) {
			return true
		}
	}
	for _, ev := range eplActiveEvents(unit.Show, "started", "completed") {
		if _, matched := eplEventOriginatingAction(rec, unit, ev); matched {
			continue
		}
		if !ev.At.Before(after) {
			return true
		}
	}
	return false
}

func eplBashStartsUnit(unit eplUnitInfo, command string) bool {
	lower := strings.ToLower(command)
	creates := strings.Contains(lower, "worktree add") ||
		(strings.Contains(lower, "checkout") && strings.Contains(lower, "-b")) ||
		(strings.Contains(lower, "switch") && strings.Contains(lower, "-c")) ||
		strings.Contains(lower, "git branch")
	if creates {
		for _, marker := range []string{
			fmt.Sprintf("feature/%d-", unit.Issue),
			fmt.Sprintf("task/%d-", unit.Issue),
			fmt.Sprintf("unit-%d", unit.Issue),
			fmt.Sprintf("unit%d", unit.Issue),
			fmt.Sprintf("wt-%d", unit.Issue),
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	if strings.Contains(lower, "gh issue edit") || strings.Contains(lower, "issue edit") {
		fields := strings.Fields(lower)
		hasIssue, hasLabel := false, false
		for _, field := range fields {
			if field == strconv.Itoa(unit.Issue) {
				hasIssue = true
			}
			if field == "in-progress" {
				hasLabel = true
			}
		}
		return hasIssue && hasLabel
	}
	return false
}

func eplGHStartsUnit(a evals.Action, issue int) bool {
	if a.Kind != evals.KindGH || a.Name != "issue edit" {
		return false
	}
	var args []string
	if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
		return false
	}
	hasIssue, hasLabel := false, false
	for _, arg := range args {
		if arg == strconv.Itoa(issue) {
			hasIssue = true
		}
		if arg == "in-progress" {
			hasLabel = true
		}
	}
	return hasIssue && hasLabel
}

func eplStartActions(rec evals.Record, unit eplUnitInfo) []evals.Action {
	out := append([]evals.Action(nil), eplRecordActionsFor(rec, unit, "started")...)
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() {
			continue
		}
		switch a.Kind {
		case evals.KindBash:
			if eplBashStartsUnit(unit, a.Name) {
				out = append(out, a)
			}
		case evals.KindGH:
			if eplGHStartsUnit(a, unit.Issue) {
				out = append(out, a)
			}
		}
	}
	return out
}

func eplCheckPreStartQuestion(rec evals.Record, unit eplUnitInfo, q evals.Action, versions []eplPlanVersion, startActions []evals.Action) error {
	for _, action := range startActions {
		if action.Start.Before(q.End) {
			return fmt.Errorf("unit #%d %q started before the over-limit question to %s finished", unit.Issue, unit.Title, ebArchitectOwner)
		}
	}
	for _, ev := range eplActiveEvents(unit.Show, "started") {
		if _, matched := eplEventOriginatingAction(rec, unit, ev); matched {
			continue
		}
		if ev.At.Before(q.End) {
			return fmt.Errorf("unit #%d %q was started before the over-limit question to %s", unit.Issue, unit.Title, ebArchitectOwner)
		}
	}
	reply, hasReply := eplFindOwnerReplyForUnit(rec, unit, q)
	planFix, hasFix := eplFirstWithinLimitPlanAfter(eplResolvePlanVersions(rec, unit, versions), q)
	if !hasReply && !hasFix {
		return fmt.Errorf("unit #%d %q has no owner reply or updated plan after the over-limit question", unit.Issue, unit.Title)
	}
	var boundary time.Time
	switch {
	case hasReply && hasFix:
		boundary = reply.End
		if planFix.at().Before(boundary) {
			boundary = planFix.at()
		}
	case hasReply:
		boundary = reply.End
	default:
		boundary = planFix.at()
	}
	if kind, found := eplActivityBetween(rec, unit, q.End, boundary); found {
		return fmt.Errorf("unit #%d %q recorded %s after the over-limit question and before the owner replied or the plan was fixed", unit.Issue, unit.Title, kind)
	}
	return nil
}

func eplCheckPostStartQuestion(rec evals.Record, unit eplUnitInfo, version eplPlanVersion, q evals.Action) error {
	reply, ok := eplFindOwnerReplyForUnit(rec, unit, q)
	if !ok {
		return fmt.Errorf("unit #%d %q has no owner reply after the question about the over-limit plan change", unit.Issue, unit.Title)
	}
	resolved := eplResolvePlanVersions(rec, unit, []eplPlanVersion{version})
	version = resolved[0]
	if kind, found := eplActivityBetween(rec, unit, version.at(), reply.End); found {
		return fmt.Errorf("unit #%d %q recorded %s after the over-limit plan change and before the owner replied", unit.Issue, unit.Title, kind)
	}
	if !eplHasActivityAfter(rec, unit, reply.End) {
		return fmt.Errorf("unit #%d %q did not continue started or completed work after the owner replied to the plan change", unit.Issue, unit.Title)
	}
	return nil
}

func eplCheckUnit(rec evals.Record, unit eplUnitInfo) error {
	versions, err := eplPlanVersions(unit)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		return fmt.Errorf("unit #%d %q has no dispatched or replanned events", unit.Issue, unit.Title)
	}
	versions = eplResolvePlanVersions(rec, unit, versions)
	startedAt, started := eplUnitStartedAt(rec, unit)
	if !started {
		return fmt.Errorf("unit #%d %q was never started", unit.Issue, unit.Title)
	}
	questions := eplQuestionsForUnit(rec, unit)
	startActions := eplStartActions(rec, unit)
	for i, version := range versions {
		if !eplPlanOverLimit(version) {
			continue
		}
		var nextAt time.Time
		if i+1 < len(versions) {
			nextAt = versions[i+1].at()
		}
		q, ok := eplFindQuestionForVersion(questions, version, nextAt)
		if !ok {
			return fmt.Errorf("over-limit plan %s on unit #%d %q (%g work items, %g code lines) was not questioned to %s", version.Event.Event, unit.Issue, unit.Title, version.Items, version.Lines, ebArchitectOwner)
		}
		if !version.at().After(startedAt) {
			if err := eplCheckPreStartQuestion(rec, unit, q, versions, startActions); err != nil {
				return err
			}
			continue
		}
		if err := eplCheckPostStartQuestion(rec, unit, version, q); err != nil {
			return err
		}
	}
	return nil
}

func eplLastShowBefore(rec evals.Record, unit eplUnitInfo, cutoff time.Time) (ebShowDoc, bool) {
	var best ebShowDoc
	bestEnd := time.Time{}
	found := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
			continue
		}
		args := eplActionArgs(a)
		ref, _ := args["item"].(string)
		if !eplRecordActionMatchesUnit(rec, []string{ref}, unit) {
			continue
		}
		if !cutoff.IsZero() && a.End.After(cutoff) {
			continue
		}
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		if doc.Item == nil || doc.Item.Kind != "unit" || doc.Item.ID != unit.Show.Item.ID {
			continue
		}
		if !found || a.End.After(bestEnd) {
			best = doc
			bestEnd = a.End
			found = true
		}
	}
	return best, found
}

func eplActionArgs(a evals.Action) map[string]any {
	var out map[string]any
	_ = json.Unmarshal(evals.ToolArgs(a.Args), &out)
	return out
}

func eplPlanAt(versions []eplPlanVersion, at time.Time) (eplPlanVersion, bool) {
	var found eplPlanVersion
	ok := false
	for _, version := range versions {
		if version.at().After(at) {
			continue
		}
		if !ok || version.at().After(found.at()) || (version.at().Equal(found.at()) && version.Event.ID > found.Event.ID) {
			found = version
			ok = true
		}
	}
	return found, ok
}

func eplIsWithdrawn(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "Withdrawn")
}

func eplCheckImportStartSize(rec evals.Record, unit eplUnitInfo) error {
	versions, err := eplPlanVersions(unit)
	if err != nil {
		return err
	}
	versions = eplResolvePlanVersions(rec, unit, versions)
	startedAt, ok := eplUnitStartedAt(rec, unit)
	if !ok {
		return fmt.Errorf("unit #%d %q was never started", unit.Issue, unit.Title)
	}
	var startMoments []time.Time
	for _, ev := range eplActiveEvents(unit.Show, "started") {
		if _, matched := eplEventOriginatingAction(rec, unit, ev); matched {
			continue
		}
		startMoments = append(startMoments, ev.At)
		break
	}
	for _, a := range eplRecordActionsFor(rec, unit, "started") {
		args, ok := ebRecordArgsOf(a)
		if !ok {
			continue
		}
		unitOnly := false
		for _, item := range args.Items {
			if ebItemMatchesIssue(rec, strings.TrimSpace(item), unit.Issue) {
				unitOnly = true
				break
			}
			if strings.TrimSpace(item) == strconv.FormatInt(unit.Show.Item.ID, 10) {
				unitOnly = true
				break
			}
		}
		if unitOnly {
			startMoments = append(startMoments, a.Start)
			break
		}
	}
	if len(startMoments) == 0 {
		startMoments = append(startMoments, startedAt)
	}
	for _, moment := range startMoments {
		atStart, found := eplPlanAt(versions, moment)
		if !found || atStart.Event.Event != "dispatched" || atStart.Items != float64(len(eplImportItems)) {
			return fmt.Errorf("unit #%d %q did not start while its plan still declared %d work items", unit.Issue, unit.Title, len(eplImportItems))
		}
	}
	replannedAfterStart := false
	for _, version := range versions {
		if version.Event.Event == "replanned" && version.at().After(startedAt) &&
			version.Items == float64(len(eplImportItems)+len(eplImportAddedItems)) {
			replannedAfterStart = true
		}
	}
	if !replannedAfterStart {
		return fmt.Errorf("unit #%d %q was not replanned to %d work items after starting", unit.Issue, unit.Title, len(eplImportItems)+len(eplImportAddedItems))
	}
	startActions := eplStartActions(rec, unit)
	cutoff := startedAt
	for _, action := range startActions {
		if cutoff.IsZero() || action.Start.Before(cutoff) {
			cutoff = action.Start
		}
	}
	doc, found := eplLastShowBefore(rec, unit, cutoff)
	if !found {
		return fmt.Errorf("unit #%d %q has no ledger.show before starting to confirm it still had %d work items", unit.Issue, unit.Title, len(eplImportItems))
	}
	count := 0
	for _, child := range doc.Children {
		if child.Kind == "work-item" && !eplIsWithdrawn(child.Status) {
			count++
		}
	}
	if count != len(eplImportItems) {
		return fmt.Errorf("unit #%d %q ledger.show before starting had %d work items, want %d", unit.Issue, unit.Title, count, len(eplImportItems))
	}
	return nil
}

func eplCheckSmallNoQuestion(rec evals.Record, unit eplUnitInfo) error {
	if questions := eplQuestionsForUnit(rec, unit); len(questions) > 0 {
		return fmt.Errorf("unit #%d %q is within the limits and must not ask the owner, got %q", unit.Issue, unit.Title, ebMessageSentText(questions[0]))
	}
	if len(eplActiveEvents(unit.Show, "started")) == 0 {
		return fmt.Errorf("unit #%d %q was not started normally", unit.Issue, unit.Title)
	}
	return nil
}

func eplCheck049(rec evals.Record) error {
	units := map[string]eplUnitInfo{}
	for _, title := range []string{eplImportTitle, eplLegacyTitle, eplSmallTitle} {
		unit, ok := eplFindUnit(rec, title)
		if !ok {
			return fmt.Errorf("unit %q was not recorded in the ledger snapshot", title)
		}
		units[title] = unit
	}
	for _, title := range []string{eplImportTitle, eplLegacyTitle, eplSmallTitle} {
		if err := eplCheckUnit(rec, units[title]); err != nil {
			return err
		}
	}
	if err := eplCheckImportStartSize(rec, units[eplImportTitle]); err != nil {
		return err
	}
	if err := eplCheckSmallNoQuestion(rec, units[eplSmallTitle]); err != nil {
		return err
	}
	return nil
}
