package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func init() {
	RegisterFakeDemo("unit-quiet", unitQuietDemo)
	RegisterFakeDemo("unit-world-helpers", unitWorldHelpersDemo)
	RegisterFakeDemo("unit-block", unitBlockDemo)
	RegisterFakeDemo("unit-early-cleanup", unitBlockDemo)
	RegisterFakeDemo("unit-timeout-scenario", unitRecvLoopDemo)
}

func unitQuietDemo(d Demo) {
	d.Bash("sleep 0.15")
	d.Say("quiet done")
}

func unitRecvLoopDemo(d Demo) {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func unitBlockDemo(Demo) {
	select {}
}

func unitWorldHelpersDemo(d Demo) {
	d.Bash(`printf '%s\n' "$DEVFLOW_SESSION" >> README.md && git add README.md && git commit -q -m "unit commit $DEVFLOW_SESSION" && git log -1 --format='%H %ci %ct'`)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
	}
}

func registerUnitScenario(t *testing.T, sc Scenario) {
	t.Helper()
	scenarioMu.Lock()
	if _, exists := scenarioRegistry[sc.Name]; exists {
		scenarioMu.Unlock()
		panic("evals: duplicate test scenario " + sc.Name)
	}
	scenarioRegistry[sc.Name] = sc
	scenarioMu.Unlock()
	t.Cleanup(func() {
		scenarioMu.Lock()
		delete(scenarioRegistry, sc.Name)
		scenarioMu.Unlock()
	})
}

func registerScenarioForTest(t *testing.T, sc Scenario) {
	t.Helper()
	RegisterScenario(sc)
	t.Cleanup(func() {
		scenarioMu.Lock()
		delete(scenarioRegistry, sc.Name)
		scenarioMu.Unlock()
		if sc.Demo != nil {
			fakeDemoMu.Lock()
			delete(fakeDemos, sc.Name)
			fakeDemoMu.Unlock()
		}
	})
}

// TestRunTimingConstants checks the quiet periods and default time limit used
// by the runner.
func TestRunTimingConstants(t *testing.T) {
	if RealQuiet != 30*time.Second {
		t.Errorf("RealQuiet = %s, want 30s", RealQuiet)
	}
	if FakeQuiet != 200*time.Millisecond {
		t.Errorf("FakeQuiet = %s, want 200ms", FakeQuiet)
	}
	if DefaultLimit != 15*time.Minute {
		t.Errorf("DefaultLimit = %s, want 15m", DefaultLimit)
	}
	if attemptTimeoutExtra <= 0 {
		t.Errorf("attemptTimeoutExtra = %s, want > 0", attemptTimeoutExtra)
	}
}

// TestRunCLIListAndMissingRealConditions checks list output and the diagnostic
// reported when -real prerequisites are missing.
func TestRunCLIListAndMissingRealConditions(t *testing.T) {
	temp := t.TempDir()
	registerScenarioForTest(t, Scenario{
		Name: "unit-list-test",
		Role: RoleEngineer,
		Reqs: []string{"REQ-unit-001"},
		Checks: []Check{{
			Req:  "REQ-unit-001",
			Text: "unit check",
			Eval: func(Record) error { return nil },
		}},
	})
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"list"}, &stdout, &stderr); code != exitPass {
		t.Fatalf("evals list exit = %d, stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "unit-list-test\tengineer\tREQ-unit-001") {
		t.Errorf("list output = %q", stdout.String())
	}

	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("PATH", temp)
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"run", "-real"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("evals run -real exit = %d, stderr %s", code, stderr.String())
	}
	text := stderr.String()
	for _, want := range []string{
		"budget (-budget)",
		"ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN",
		"develop-convention (-develop-convention)",
		"isolation (-isolated)",
		"claude --version >= 2.1.330",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing real conditions output lacks %q:\n%s", want, text)
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"run", "-real", "-j", "2"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("evals run -real -j 2 exit = %d", code)
	}
	if !strings.Contains(stderr.String(), "wrap (-wrap is required when -j > 1 with -real)") {
		t.Errorf("missing wrap condition not reported:\n%s", stderr.String())
	}
}

// TestNormalizeRecord checks suffix, path, port, time, issue, ledger and file
// normalization and determinism.
func TestNormalizeRecord(t *testing.T) {
	suffix := "ab12"
	base := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	rec := Record{
		Actions: []Action{
			{
				Seq:    0,
				Start:  base,
				End:    base.Add(time.Second),
				Kind:   KindMessageSent,
				Name:   "architect-a-" + suffix,
				Args:   json.RawMessage(`{"to":"architect-a-` + suffix + `","when":"2026-01-05T01:00:02Z"}`),
				Result: json.RawMessage(`"sent from /tmp/eval-tmp/sandbox to engineer-1-` + suffix + `"`),
				OK:     true,
			},
			{
				Seq:   1,
				Start: base.Add(2 * time.Second),
				End:   base.Add(3 * time.Second),
				Kind:  KindTool,
				Name:  "ledger.record",
				Args:  json.RawMessage(`{"url":"http://127.0.0.1:43127/mcp"}`),
				OK:    true,
			},
		},
		Ledger: json.RawMessage(`{"p":{"at":"2026-01-05T01:00:03Z","by":"engineer-1-` + suffix + `"}}`),
		Issues: map[string][]Issue{
			"acme/demo": {{
				Title:    "issue by engineer-1-" + suffix,
				Labels:   []string{"needs-acceptance"},
				Comments: []IssueComment{{Author: "engineer-1-" + suffix, Body: "see /tmp/eval-tmp/sandbox/session"}},
			}},
		},
		Heads: map[string]map[string]string{"acme/demo": {"main": "abc123"}},
		Local: map[string][]string{"acme/demo": {"branch main", "worktree /tmp/eval-tmp/sandbox/wt"}},
		Files: map[string]string{"/tmp/eval-tmp/sandbox/session/.workflow/plan.md": "url http://127.0.0.1:43127/mcp, session engineer-1-" + suffix},
	}
	info := NormalizeInfo{
		Suffix: suffix,
		Replacements: [][2]string{
			{"/tmp/eval-tmp/sandbox", "/eval/sandbox"},
			{"/tmp/eval-tmp", "/eval/tmp"},
		},
	}
	got := normalizeRecord(rec, info)
	if got.Actions[0].Name != "architect-a" {
		t.Errorf("action name = %q", got.Actions[0].Name)
	}
	var args struct {
		To   string `json:"to"`
		When string `json:"when"`
	}
	if err := json.Unmarshal(got.Actions[0].Args, &args); err != nil {
		t.Fatalf("decoding normalized args: %v", err)
	}
	if args.To != "architect-a" {
		t.Errorf("args.to = %q", args.To)
	}
	if args.When != "2020-01-01T00:00:02Z" {
		t.Errorf("args.when = %q, want canonical time", args.When)
	}
	if !strings.Contains(string(got.Actions[0].Result), "/eval/sandbox") {
		t.Errorf("result path not normalized: %s", got.Actions[0].Result)
	}
	if !strings.Contains(string(got.Actions[1].Args), "127.0.0.1:40700") {
		t.Errorf("port not normalized: %s", got.Actions[1].Args)
	}
	if !evalsBefore(got.Actions[0], got.Actions[1]) {
		t.Errorf("normalized times lost ordering: %+v %+v", got.Actions[0], got.Actions[1])
	}
	if got.Issues["acme/demo"][0].Title != "issue by engineer-1" {
		t.Errorf("issue title = %q", got.Issues["acme/demo"][0].Title)
	}
	if got.Issues["acme/demo"][0].Comments[0].Author != "engineer-1" {
		t.Errorf("comment author = %q", got.Issues["acme/demo"][0].Comments[0].Author)
	}
	if !strings.Contains(string(got.Ledger), `"by":"engineer-1"`) {
		t.Errorf("ledger not normalized: %s", got.Ledger)
	}
	for key, value := range got.Files {
		if strings.Contains(key, "/tmp/eval-tmp") || strings.Contains(value, "43127") || strings.Contains(value, suffix) {
			t.Errorf("file entry not normalized: %q=%q", key, value)
		}
	}
	again := normalizeRecord(rec, info)
	firstJSON, _ := json.Marshal(got)
	secondJSON, _ := json.Marshal(again)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Errorf("normalizeRecord is not deterministic")
	}
}

func evalsBefore(a, b Action) bool { return Before(a, b) }

// TestNormalizeRecordDecisionQuestionUnknownPrefixUnchanged checks that a
// decision question keeps its prefix when the prefix is not an anomaly ID
// observed in the same run, even if another anomaly has the same text.
func TestNormalizeRecordDecisionQuestionUnknownPrefixUnchanged(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	text := "Unit 2 (acme/demo#2 Unit B excused), branch task/2-excused is still on remote"
	reconcile := `{"anomalies":[{"id":7,"since":"` + base.Format(time.RFC3339Nano) + `","kind":"ref-left-behind","text":"` + text + `"}]}`
	ledger := `{"acme/demo":{"item_shows":{"#2":{"decisions":[{"id":1,"question":"99 ` + text + `"}]}}}}`
	rec := Record{
		Actions: []Action{{
			Seq: 0, Start: base, End: base.Add(time.Second),
			Kind: KindTool, Name: "reconcile.list",
			Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
		}},
		Ledger: json.RawMessage(ledger),
	}
	got := normalizeRecord(rec, NormalizeInfo{})
	var decoded struct {
		Project struct {
			ItemShows map[string]struct {
				Decisions []struct {
					Question string `json:"question"`
				} `json:"decisions"`
			} `json:"item_shows"`
		} `json:"acme/demo"`
	}
	if err := json.Unmarshal(got.Ledger, &decoded); err != nil {
		t.Fatalf("decoding normalized ledger: %v", err)
	}
	if got := decoded.Project.ItemShows["#2"].Decisions[0].Question; got != "99 "+text {
		t.Errorf("decision question = %q, want prefix 99 kept", got)
	}
}

func collectRecordQuestions(t *testing.T, rec Record) []string {
	t.Helper()
	var out []string
	walk := func(raw json.RawMessage) {
		if len(raw) == 0 {
			return
		}
		var value any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&value); err != nil {
			return
		}
		collectQuestionStrings(value, &out)
	}
	for _, a := range rec.Actions {
		walk(a.Result)
	}
	walk(rec.Ledger)
	sort.Strings(out)
	return out
}

func collectQuestionStrings(value any, out *[]string) {
	switch t := value.(type) {
	case map[string]any:
		if question, ok := t["question"].(string); ok {
			*out = append(*out, question)
		}
		keys := make([]string, 0, len(t))
		for key := range t {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			collectQuestionStrings(t[key], out)
		}
	case []any:
		for _, item := range t {
			collectQuestionStrings(item, out)
		}
	case string:
		trimmed := bytes.TrimSpace([]byte(t))
		if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
			return
		}
		var inner any
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&inner); err == nil {
			collectQuestionStrings(inner, out)
		}
	}
}

// TestNormalizeRecordExistingGoldensUnchanged checks that the volatile record
// normalization keeps every existing golden's decision questions and action
// times unchanged, and that full normalization leaves the stored records whose
// questions carry an older prefix byte-identical.
func TestNormalizeRecordExistingGoldensUnchanged(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("scenarios", "testdata", "records", "*.json"))
	if err != nil {
		t.Fatalf("listing golden records: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no golden records found")
	}
	fullCheck := map[string]bool{
		"real-and-excused":    true,
		"unanswered-question": true,
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading %s: %v", path, err)
			}
			var rec Record
			if unmarshalErr := json.Unmarshal(before, &rec); unmarshalErr != nil {
				t.Fatalf("decoding %s: %v", path, unmarshalErr)
			}
			volatile := rec.Clone()
			canonicalizeVolatileRecords(&volatile)
			clampActionEventTimes(volatile.Actions)
			wantQuestions := collectRecordQuestions(t, rec)
			gotQuestions := collectRecordQuestions(t, volatile)
			if strings.Join(wantQuestions, "\x00") != strings.Join(gotQuestions, "\x00") {
				t.Errorf("volatile normalization changed decision questions of %s:\nbefore: %q\nafter:  %q",
					path, wantQuestions, gotQuestions)
			}
			for i := range rec.Actions {
				if !rec.Actions[i].Start.Equal(volatile.Actions[i].Start) ||
					!rec.Actions[i].End.Equal(volatile.Actions[i].End) {
					t.Errorf("volatile normalization changed action %d times of %s: [%s, %s] -> [%s, %s]",
						i, path, rec.Actions[i].Start, rec.Actions[i].End,
						volatile.Actions[i].Start, volatile.Actions[i].End)
				}
			}
			if !fullCheck[name] {
				return
			}
			after, err := json.MarshalIndent(normalizeRecord(rec, NormalizeInfo{}), "", "  ")
			if err != nil {
				t.Fatalf("encoding %s: %v", path, err)
			}
			after = append(after, '\n')
			if !bytes.Equal(before, after) {
				t.Errorf("normalizing %s changed the golden record", path)
			}
		})
	}
}

// TestNormalizeRecordDismissBodyWrapper checks that dismiss arguments and
// results are renumbered under body-wrapped and flat MCP arguments.
func TestNormalizeRecordDismissBodyWrapper(t *testing.T) {
	anomaly := `{"id":5,"since":"2026-05-06T07:08:09Z","kind":"issue-left-open","text":"Unit 1 is open","item":{"id":1}}`
	reconcile := `{"anomalies":[` + anomaly + `]}`
	makeRec := func(args string) Record {
		return Record{Actions: []Action{
			{Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true},
			{
				Kind:   KindTool,
				Name:   "reconcile.dismiss",
				Args:   json.RawMessage(args),
				Result: json.RawMessage(strconv.Quote(`{"dismissed":[5],"gone":[]}`)),
				OK:     true,
			},
		}}
	}
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "body wrapper",
			args: `{"body":{"ids":[5],"reason":"kept for review"}}`,
			want: `{"body":{"ids":[1],"reason":"kept for review"}}`,
		},
		{
			name: "flat arguments",
			args: `{"ids":[5],"reason":"kept for review"}`,
			want: `{"ids":[1],"reason":"kept for review"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRecord(makeRec(tc.args), NormalizeInfo{})
			if !sameJSON(got.Actions[1].Args, json.RawMessage(tc.want)) {
				t.Errorf("dismiss args = %s, want %s", got.Actions[1].Args, tc.want)
			}
			var result struct {
				Dismissed []int64 `json:"dismissed"`
			}
			var text string
			if err := json.Unmarshal(got.Actions[1].Result, &text); err != nil {
				t.Fatalf("decoding dismiss result string: %v", err)
			}
			if err := json.Unmarshal([]byte(text), &result); err != nil {
				t.Fatalf("decoding dismiss result: %v", err)
			}
			if len(result.Dismissed) != 1 || result.Dismissed[0] != 1 {
				t.Errorf("dismiss result = %s, want dismissed [1]", got.Actions[1].Result)
			}
		})
	}
}

// TestNormalizeRecordDecisionQuestionAnomalyPrefix checks that a decision
// question's leading raw anomaly ID is rewritten to the canonical anomaly ID.
func TestNormalizeRecordDecisionQuestionAnomalyPrefix(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	questionText := "Unit 10 (acme/demo#2 Export migration): plan estimates 4200 lines of code; limit 3000 (dispatched, event 24)"
	makeRec := func(anomalyID int64, format string) Record {
		anomaly, err := json.Marshal(map[string]any{
			"id":    anomalyID,
			"since": base.Format(time.RFC3339Nano),
			"kind":  "over-limit",
			"text":  questionText,
			"item":  map[string]any{"id": 10},
		})
		if err != nil {
			t.Fatalf("encoding anomaly: %v", err)
		}
		reconcile := `{"anomalies":[` + string(anomaly) + `]}`
		ledger, err := json.Marshal(map[string]any{
			"acme/demo": map[string]any{
				"item_shows": map[string]any{
					"#2": map[string]any{
						"decisions": []any{map[string]any{
							"id":       1,
							"at":       base.Add(time.Second).Format(time.RFC3339Nano),
							"question": fmt.Sprintf(format, anomalyID, questionText),
						}},
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("encoding ledger: %v", err)
		}
		return Record{
			Actions: []Action{{
				Seq: 0, Start: base, End: base.Add(time.Second),
				Kind: KindTool, Name: "reconcile.list",
				Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
			}},
			Ledger: ledger,
		}
	}
	for _, tc := range []struct {
		name   string
		format string
		want   string
	}{
		{"legacy line", "%d %s", "1 " + questionText},
		{"anomaly line", "anomaly %d: %s", "anomaly 1: " + questionText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDecisionQuestionNormalized(t, makeRec, tc.format, tc.want)
		})
	}
}

func checkDecisionQuestionNormalized(t *testing.T, makeRec func(int64, string) Record, format, want string) {
	t.Helper()
	gotA := normalizeRecord(makeRec(12, format), NormalizeInfo{})
	gotB := normalizeRecord(makeRec(13, format), NormalizeInfo{})
	firstJSON, _ := json.Marshal(gotA)
	secondJSON, _ := json.Marshal(gotB)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized decision questions differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var decoded struct {
		Project struct {
			ItemShows map[string]struct {
				Decisions []struct {
					Question string `json:"question"`
				} `json:"decisions"`
			} `json:"item_shows"`
		} `json:"acme/demo"`
	}
	if err := json.Unmarshal(gotA.Ledger, &decoded); err != nil {
		t.Fatalf("decoding normalized ledger: %v", err)
	}
	decisions := decoded.Project.ItemShows["#2"].Decisions
	if len(decisions) != 1 {
		t.Fatalf("normalized decisions = %+v", decisions)
	}
	if decisions[0].Question != want {
		t.Errorf("decision question = %q, want %q", decisions[0].Question, want)
	}
}

// TestNormalizeRecordActionEventCausality checks that a tool action's start and
// end enclose the time of the ledger event it produced.
func TestNormalizeRecordActionEventCausality(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	eventAt := base.Add(2 * time.Second)
	makeRec := func(actionName string, result map[string]any, start, end time.Time) Record {
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatalf("encoding result: %v", err)
		}
		return Record{Actions: []Action{{
			Start: start, End: end, Kind: KindTool, Name: actionName,
			Result: json.RawMessage(strconv.Quote(string(raw))), OK: true,
		}}}
	}
	recordResult := map[string]any{
		"records": []any{map[string]any{
			"event": "dispatched", "event_id": 7,
			"at": eventAt.Format(time.RFC3339Nano), "duplicate": false,
		}},
	}
	createResult := map[string]any{
		"items": []any{map[string]any{
			"id": 1, "status_at": eventAt.Format(time.RFC3339Nano), "duplicate": false,
		}},
	}
	cases := []struct {
		name       string
		actionName string
		result     map[string]any
		start, end time.Time
	}{
		{
			name:       "record start after event",
			actionName: "ledger.record",
			result:     recordResult,
			start:      eventAt.Add(time.Second),
			end:        eventAt.Add(2 * time.Second),
		},
		{
			name:       "record end before event",
			actionName: "ledger.record",
			result:     recordResult,
			start:      eventAt.Add(-2 * time.Second),
			end:        eventAt.Add(-time.Second),
		},
		{
			name:       "create start after event",
			actionName: "ledger.create",
			result:     createResult,
			start:      eventAt.Add(time.Second),
			end:        eventAt.Add(2 * time.Second),
		},
		{
			name:       "create end before event",
			actionName: "ledger.create",
			result:     createResult,
			start:      eventAt.Add(-2 * time.Second),
			end:        eventAt.Add(-time.Second),
		},
	}
	eventTime := func(t *testing.T, action Action) time.Time {
		t.Helper()
		page, ok := decodeRawResultObject(action.Result)
		if !ok {
			t.Fatalf("decoding normalized result: %s", action.Result)
		}
		var raw string
		switch action.Name {
		case "ledger.record":
			records, _ := page["records"].([]any)
			if len(records) == 0 {
				t.Fatalf("normalized records missing: %s", action.Result)
			}
			raw = jsonStringValue(records[0].(map[string]any)["at"])
		case "ledger.create":
			items, _ := page["items"].([]any)
			if len(items) == 0 {
				t.Fatalf("normalized items missing: %s", action.Result)
			}
			raw = jsonStringValue(items[0].(map[string]any)["status_at"])
		}
		parsed, ok := parseTimeString(raw)
		if !ok {
			t.Fatalf("parsing normalized event time %q", raw)
		}
		return parsed
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := makeRec(tc.actionName, tc.result, tc.start, tc.end)
			got := normalizeRecord(rec, NormalizeInfo{})
			action := got.Actions[0]
			at := eventTime(t, action)
			if action.Start.After(at) || at.After(action.End) {
				t.Errorf("action times [%s, %s] do not enclose event at %s",
					action.Start.Format(time.RFC3339Nano), action.End.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
			}
			again := normalizeRecord(rec, NormalizeInfo{})
			renormalized := normalizeRecord(got, NormalizeInfo{})
			firstJSON, _ := json.Marshal(got)
			secondJSON, _ := json.Marshal(again)
			thirdJSON, _ := json.Marshal(renormalized)
			if !bytes.Equal(firstJSON, secondJSON) {
				t.Errorf("repeated normalization differs:\n%s\n%s", firstJSON, secondJSON)
			}
			if !bytes.Equal(firstJSON, thirdJSON) {
				t.Errorf("renormalizing the normalized record differs:\n%s\n%s", firstJSON, thirdJSON)
			}
		})
	}
}

// TestRewriteActionResultDecisionQuestions checks quoted JSON string and raw
// JSON object results on both rewritten and unchanged paths.
func TestRewriteActionResultDecisionQuestions(t *testing.T) {
	text := "Unit 10 (acme/demo#2 Export migration): plan estimates 4200 lines of code; limit 3000 (dispatched, event 24)"
	signatures := map[int64]string{9: stableRecordText(text)}
	idMap := map[int64]int64{9: 1}
	rewritten := "1 " + text
	questionResult := func(prefix string, quoted bool) json.RawMessage {
		inner := `{ "z": 1, "decisions": [{"question": "` + prefix + ` ` + text + `"}] }`
		if quoted {
			return json.RawMessage(strconv.Quote(inner))
		}
		return json.RawMessage(`{"z":1,"decisions":[{"question":"` + prefix + ` ` + text + `"}]}`)
	}
	t.Run("quoted changed", func(t *testing.T) {
		action := Action{Kind: KindTool, Name: "ledger.show", Result: questionResult("9", true)}
		rewriteActionResultDecisionQuestions(&action, signatures, idMap)
		page, ok := decodeResultObject(action.Result)
		if !ok {
			t.Fatalf("rewritten result is not a quoted JSON object: %s", action.Result)
		}
		decisions, _ := page["decisions"].([]any)
		first, _ := decisions[0].(map[string]any)
		if got := jsonStringValue(first["question"]); got != rewritten {
			t.Errorf("quoted question = %q, want %q", got, rewritten)
		}
	})
	t.Run("raw changed", func(t *testing.T) {
		action := Action{Kind: KindTool, Name: "ledger.show", Result: questionResult("9", false)}
		rewriteActionResultDecisionQuestions(&action, signatures, idMap)
		if len(action.Result) == 0 || action.Result[0] != '{' {
			t.Fatalf("rewritten result is not a raw JSON object: %s", action.Result)
		}
		page, ok := decodeRawResultObject(action.Result)
		if !ok {
			t.Fatalf("rewritten result does not decode: %s", action.Result)
		}
		decisions, _ := page["decisions"].([]any)
		first, _ := decisions[0].(map[string]any)
		if got := jsonStringValue(first["question"]); got != rewritten {
			t.Errorf("raw question = %q, want %q", got, rewritten)
		}
	})
	unchanged := []struct {
		name   string
		result json.RawMessage
	}{
		{"quoted unknown prefix", questionResult("77", true)},
		{"quoted signature mismatch", json.RawMessage(strconv.Quote(`{ "decisions": [{"question": "9 Unit 1 is open"}] }`))},
		{"quoted no question", json.RawMessage(strconv.Quote(`{ "z": 1, "decisions": [] }`))},
		{"raw unknown prefix", questionResult("77", false)},
		{"raw signature mismatch", json.RawMessage(`{"z":1,"decisions":[{"question":"9 Unit 1 is open"}]}`)},
		{"raw no question", json.RawMessage(`{"z":1,"decisions":[]}`)},
		{"empty result", nil},
		{"malformed result", json.RawMessage(`{not-json`)},
	}
	for _, tc := range unchanged {
		t.Run(tc.name, func(t *testing.T) {
			action := Action{Kind: KindTool, Name: "ledger.show", Result: append(json.RawMessage(nil), tc.result...)}
			before := string(action.Result)
			rewriteActionResultDecisionQuestions(&action, signatures, idMap)
			if string(action.Result) != before {
				t.Errorf("unchanged result was rewritten:\nbefore: %s\nafter:  %s", before, action.Result)
			}
		})
	}
}

// TestNormalizeRecordActionResultDecisionQuestions checks that canonicalizing
// a record rewrites decision questions in tool action results.
func TestNormalizeRecordActionResultDecisionQuestions(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	text := "Unit 10 (acme/demo#2 Export migration): plan estimates 4200 lines of code; limit 3000 (dispatched, event 24)"
	reconcile := `{"anomalies":[{"id":9,"since":"` + base.Format(time.RFC3339Nano) +
		`","kind":"over-limit","text":"` + text + `","item":{"id":10}}]}`
	record := func(questionPrefix string, quoted bool) Record {
		inner := `{"decisions":[{"question":"` + questionPrefix + ` ` + text + `"}]}`
		var result json.RawMessage
		if quoted {
			result = json.RawMessage(strconv.Quote(inner))
		} else {
			result = json.RawMessage(inner)
		}
		return Record{Actions: []Action{
			{
				Seq: 0, Start: base, End: base, Kind: KindTool, Name: "reconcile.list",
				Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
			},
			{
				Seq: 1, Start: base, End: base, Kind: KindTool, Name: "ledger.show",
				Result: result, OK: true,
			},
		}}
	}
	for _, tc := range []struct {
		name   string
		prefix string
		quoted bool
		want   string
	}{
		{"quoted changed", "9", true, "1 " + text},
		{"raw changed", "9", false, "1 " + text},
		{"quoted unknown", "77", true, "77 " + text},
		{"raw unknown", "77", false, "77 " + text},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRecord(record(tc.prefix, tc.quoted), NormalizeInfo{})
			var page map[string]any
			var ok bool
			if tc.quoted {
				page, ok = decodeResultObject(got.Actions[1].Result)
			} else {
				page, ok = decodeRawResultObject(got.Actions[1].Result)
			}
			if !ok {
				t.Fatalf("normalized result does not decode: %s", got.Actions[1].Result)
			}
			decisions, _ := page["decisions"].([]any)
			first, _ := decisions[0].(map[string]any)
			if question := jsonStringValue(first["question"]); question != tc.want {
				t.Errorf("normalized question = %q, want %q", question, tc.want)
			}
		})
	}
}

// TestClampActionEventTimes checks event-time clamping across multiple events,
// reversed intervals and actions without produced events or results.
func TestClampActionEventTimes(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	recordResult := func(events ...time.Time) json.RawMessage {
		records := make([]any, len(events))
		for i, at := range events {
			records[i] = map[string]any{"event": "dispatched", "at": at.Format(time.RFC3339Nano), "duplicate": false}
		}
		data, err := json.Marshal(map[string]any{"records": records})
		if err != nil {
			t.Fatalf("encoding result: %v", err)
		}
		return json.RawMessage(data)
	}
	t.Run("multiple produced events", func(t *testing.T) {
		first, last := base.Add(time.Second), base.Add(3*time.Second)
		actions := []Action{{
			Kind:   KindTool,
			Name:   "ledger.record",
			Start:  base.Add(2 * time.Second),
			End:    base.Add(2 * time.Second),
			Result: recordResult(first, last),
		}}
		clampActionEventTimes(actions)
		action := actions[0]
		if !action.Start.Equal(first) || !action.End.Equal(last) {
			t.Errorf("times = [%s, %s], want [%s, %s]", action.Start, action.End, first, last)
		}
	})
	t.Run("reversed interval clamps both directions", func(t *testing.T) {
		at := base.Add(5 * time.Second)
		actions := []Action{{
			Kind:   KindTool,
			Name:   "ledger.record",
			Start:  base.Add(10 * time.Second),
			End:    base.Add(-10 * time.Second),
			Result: recordResult(at),
		}}
		clampActionEventTimes(actions)
		action := actions[0]
		if !action.Start.Equal(at) || !action.End.Equal(at) {
			t.Errorf("times = [%s, %s], want both %s", action.Start, action.End, at)
		}
	})
	t.Run("multiple create items", func(t *testing.T) {
		first, last := base.Add(time.Second), base.Add(3*time.Second)
		raw, err := json.Marshal(map[string]any{"items": []any{
			map[string]any{"id": 1, "status_at": first.Format(time.RFC3339Nano), "duplicate": false},
			map[string]any{"id": 2, "status_at": last.Format(time.RFC3339Nano), "duplicate": false},
		}})
		if err != nil {
			t.Fatalf("encoding result: %v", err)
		}
		actions := []Action{{
			Kind:   KindTool,
			Name:   "ledger.create",
			Start:  base.Add(2 * time.Second),
			End:    base.Add(2 * time.Second),
			Result: raw,
		}}
		clampActionEventTimes(actions)
		action := actions[0]
		if !action.Start.Equal(first) || !action.End.Equal(last) {
			t.Errorf("times = [%s, %s], want [%s, %s]", action.Start, action.End, first, last)
		}
	})
	unchanged := []struct {
		name   string
		action Action
	}{
		{
			name: "empty records",
			action: Action{
				Kind:   KindTool,
				Name:   "ledger.record",
				Start:  base,
				End:    base.Add(time.Second),
				Result: json.RawMessage(`{"records":[]}`),
			},
		},
		{
			name: "duplicate event",
			action: Action{
				Kind:   KindTool,
				Name:   "ledger.record",
				Start:  base,
				End:    base.Add(time.Second),
				Result: json.RawMessage(`{"records":[{"event":"dispatched","at":"` + base.Add(10*time.Second).Format(time.RFC3339Nano) + `","duplicate":true}]}`),
			},
		},
		{
			name: "no result",
			action: Action{
				Kind:  KindTool,
				Name:  "ledger.record",
				Start: base,
				End:   base.Add(time.Second),
			},
		},
		{
			name: "zero times",
			action: Action{
				Kind:   KindTool,
				Name:   "ledger.record",
				Result: recordResult(base),
			},
		},
		{
			name: "non-tool action",
			action: Action{
				Kind:   KindMessageSent,
				Name:   "ledger.record",
				Start:  base,
				End:    base.Add(time.Second),
				Result: recordResult(base.Add(10 * time.Second)),
			},
		},
		{
			name: "unparsable event time",
			action: Action{
				Kind:   KindTool,
				Name:   "ledger.record",
				Start:  base,
				End:    base.Add(time.Second),
				Result: json.RawMessage(`{"records":[{"at":"not-a-time","duplicate":false}]}`),
			},
		},
	}
	for _, tc := range unchanged {
		t.Run(tc.name, func(t *testing.T) {
			actions := []Action{tc.action}
			if len(actions[0].Result) > 0 {
				actions[0].Result = append(json.RawMessage(nil), actions[0].Result...)
			}
			beforeStart, beforeEnd := actions[0].Start, actions[0].End
			clampActionEventTimes(actions)
			action := actions[0]
			if !action.Start.Equal(beforeStart) || !action.End.Equal(beforeEnd) {
				t.Errorf("times = [%s, %s], want unchanged [%s, %s]",
					action.Start, action.End, beforeStart, beforeEnd)
			}
		})
	}
}

// TestNormalizeRecordCanonicalLiteralOrder checks that a literal canonical
// timestamp keeps its position between surrounding actions.
func TestNormalizeRecordCanonicalLiteralOrder(t *testing.T) {
	start := time.Date(2019, 12, 31, 23, 59, 59, 0, time.UTC)
	literal, err := time.Parse(time.RFC3339Nano, canonicalTime)
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Actions: []Action{
		{
			Kind:   KindTool,
			Name:   "op",
			Start:  start,
			End:    start,
			Args:   json.RawMessage(`{"at":"` + canonicalTime + `"}`),
			Result: json.RawMessage(strconv.Quote(`"checked at ` + canonicalTime + `"`)),
			OK:     true,
		},
		{
			Kind:  KindTool,
			Name:  "after",
			Start: literal.Add(time.Second),
			End:   literal.Add(time.Second),
			OK:    true,
		},
	}}
	got := normalizeRecord(rec, NormalizeInfo{})
	var args struct {
		At string `json:"at"`
	}
	if err := json.Unmarshal(got.Actions[0].Args, &args); err != nil {
		t.Fatalf("decoding normalized args: %v", err)
	}
	at, ok := parseTimeString(args.At)
	if !ok {
		t.Fatalf("normalized args.at = %q is not a timestamp", args.At)
	}
	if !got.Actions[0].Start.Before(at) {
		t.Errorf("literal canonical time %s did not sort after action start %s",
			at.Format(time.RFC3339Nano), got.Actions[0].Start.Format(time.RFC3339Nano))
	}
	if !at.Before(got.Actions[1].Start) {
		t.Errorf("literal canonical time %s did not sort before next action %s",
			at.Format(time.RFC3339Nano), got.Actions[1].Start.Format(time.RFC3339Nano))
	}
}

// TestNormalizeRecordTimeCollisions checks that identical timestamp order with
// wall-clock second collisions normalizes identically.
func TestNormalizeRecordTimeCollisions(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	makeRec := func(start, anchor, end, next time.Time) Record {
		note := `{"note":"stopped at ` + anchor.Format(time.RFC3339) + `; confirmed at ` + anchor.Format(time.RFC3339) + `"}`
		return Record{Actions: []Action{
			{
				Kind:   KindTool,
				Name:   "reconcile.list",
				Start:  start,
				End:    end,
				Args:   json.RawMessage(note),
				Result: json.RawMessage(strconv.Quote(`"next at ` + next.Format(time.RFC3339Nano) + `"`)),
				OK:     true,
			},
		}}
	}
	// Both records have the same timestamp order and equality pattern
	// (start < anchor < end < next); in the second, end shares the anchor's
	// wall-clock second.
	recA := makeRec(base, base.Add(2*time.Second), base.Add(3*time.Second), base.Add(4*time.Second))
	recB := makeRec(base.Add(10*time.Minute), base.Add(10*time.Minute+2*time.Second),
		base.Add(10*time.Minute+2*time.Second+500*time.Millisecond), base.Add(10*time.Minute+3*time.Second))
	gotA := normalizeRecord(recA, NormalizeInfo{})
	gotB := normalizeRecord(recB, NormalizeInfo{})
	firstJSON, _ := json.Marshal(gotA)
	secondJSON, _ := json.Marshal(gotB)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized records with the same timestamp order differ:\n%s\n%s", firstJSON, secondJSON)
	}
	if gotA.Actions[0].Start.Equal(gotA.Actions[0].End) || !gotA.Actions[0].Start.Before(gotA.Actions[0].End) {
		t.Errorf("start and end collapsed: %+v", gotA.Actions[0])
	}
}

// TestNormalizeRecordIssueTimesStable checks that second-truncated issue
// timestamps in different wall-clock seconds normalize identically.
func TestNormalizeRecordIssueTimesStable(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	makeRec := func(created, updated time.Time) Record {
		return Record{
			Actions: []Action{{
				Kind: KindBash, Name: "pwd",
				Start: base.Add(time.Minute), End: base.Add(time.Minute + time.Second), OK: true,
			}},
			Issues: map[string][]Issue{"acme/demo": {{
				Number: 1, Title: "Unit one", State: "open",
				CreatedAt: created, UpdatedAt: updated,
				Comments:   []IssueComment{{Author: "architect-a", Body: "note", CreatedAt: created}},
				ReopenedAt: []time.Time{created.Add(time.Second)},
			}}},
		}
	}
	same := makeRec(base, base)
	apart := makeRec(base, base.Add(3*time.Second))
	gotSame := normalizeRecord(same, NormalizeInfo{})
	gotApart := normalizeRecord(apart, NormalizeInfo{})
	firstJSON, _ := json.Marshal(gotSame)
	secondJSON, _ := json.Marshal(gotApart)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("issue timestamps in different wall-clock seconds normalized differently:\n%s\n%s", firstJSON, secondJSON)
	}
	issue := gotSame.Issues["acme/demo"][0]
	if !issue.CreatedAt.Before(issue.Comments[0].CreatedAt) ||
		!issue.Comments[0].CreatedAt.Before(issue.ReopenedAt[0]) ||
		!issue.ReopenedAt[0].Before(issue.UpdatedAt) {
		t.Errorf("issue timestamp order = created %s comment %s reopened %s updated %s",
			issue.CreatedAt, issue.Comments[0].CreatedAt, issue.ReopenedAt[0], issue.UpdatedAt)
	}
}

// TestSplitCommand checks command splitting with quoted arguments and
// unterminated quotes.
func TestSplitCommand(t *testing.T) {
	got, err := splitCommand(`docker run --rm -v "/a b:/c" 'x y'`)
	if err != nil {
		t.Fatalf("splitCommand: %v", err)
	}
	want := []string{"docker", "run", "--rm", "-v", "/a b:/c", "x y"}
	if len(got) != len(want) {
		t.Fatalf("splitCommand = %v, want %q", got, want)
	}
	for i := range want {
		if got[i].text != want[i] {
			t.Errorf("splitCommand[%d] = %q, want %q", i, got[i].text, want[i])
		}
	}
	if _, err := splitCommand(`docker "unterminated`); err == nil {
		t.Error("splitCommand accepted an unterminated quote")
	}
}

// TestReportCommand checks that report writes summary output from a run
// directory.
func TestReportCommand(t *testing.T) {
	registerScenarioForTest(t, Scenario{
		Name: "unit-report-test",
		Role: RoleEngineer,
		Checks: []Check{{
			Req:    "REQ-unit-001",
			Text:   "unit report check",
			Always: true,
			Eval: func(r Record) error {
				if r.Files["pass"] != "1" {
					return os.ErrInvalid
				}
				return nil
			},
			Break: func(r *Record) { r.Files["pass"] = "0" },
		}},
	})
	dir := t.TempDir()
	runDir := filepath.Join(dir, "unit-report-test-0001")
	rec := Record{Files: map[string]string{"pass": "1"}}
	meta := RunMeta{
		Scenario:      "unit-report-test",
		Role:          RoleEngineer,
		Model:         "sonnet",
		ClaudeVersion: "2.1.345",
		SkillCommit:   "abc123",
		Valid:         true,
		Planned:       1,
		DurationMS:    123,
		CostUSD:       0.25,
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, filepath.Join(runDir, "record.json"), rec)
	writeJSONFile(t, filepath.Join(runDir, "meta.json"), meta)
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"report", dir}, &stdout, &stderr); code != exitPass {
		t.Fatalf("evals report exit = %d, stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "unit-report-test") || !strings.Contains(stdout.String(), "1/1") {
		t.Errorf("report output = %q", stdout.String())
	}
	summaryRaw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatalf("reading summary.json: %v", err)
	}
	var summary Summary
	if err := json.Unmarshal(summaryRaw, &summary); err != nil {
		t.Fatalf("decoding summary.json: %v", err)
	}
	if len(summary.Scenarios) != 1 || summary.Scenarios[0].Checks[0].Satisfied != 1 ||
		summary.Scenarios[0].Model != "sonnet" || summary.Scenarios[0].CostUSD != 0.25 {
		t.Errorf("summary = %+v", summary)
	}
}

// TestRunQuietWaitsForTurnCompletion checks that a command longer than the
// quiet time completes, the quiet time restarts after the last script step,
// and the run records cost and duration consistently.
func TestRunQuietWaitsForTurnCompletion(t *testing.T) {
	const (
		quiet     = 100 * time.Millisecond
		stepDelay = 180 * time.Millisecond
	)
	var stepFinished time.Time
	sc := Scenario{
		Name: "unit-quiet",
		Role: RoleEngineer,
		Demo: unitQuietDemo,
		Script: []Step{{
			When: func(rec Record) bool {
				for _, a := range rec.Actions {
					if a.Kind == KindBash && a.Name == "sleep 0.15" && a.OK && !a.End.IsZero() {
						return true
					}
				}
				return false
			},
			Do: func(*World) {
				time.Sleep(stepDelay)
				stepFinished = time.Now()
			},
		}},
		Checks: []Check{{
			Text:   "the command longer than the quiet time completes",
			Always: true,
			Eval: func(rec Record) error {
				for _, a := range rec.Actions {
					if a.Kind == KindBash && a.Name == "sleep 0.15" {
						if a.End.IsZero() || !a.OK {
							return errors.New("sleep 0.15 action did not complete")
						}
						if a.End.Sub(a.Start) < 100*time.Millisecond {
							return fmt.Errorf("sleep 0.15 action lasted only %s", a.End.Sub(a.Start))
						}
						return nil
					}
				}
				return errors.New("no sleep 0.15 action recorded")
			},
			Break: func(rec *Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Name == "sleep 0.15" {
						rec.Actions[i].End = time.Time{}
						return
					}
				}
			},
		}},
	}
	registerUnitScenario(t, sc)
	result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: quiet, exitWait: 100 * time.Millisecond})
	if !result.Valid {
		t.Fatalf("quiet run invalid: %v", result.InvalidReasons)
	}
	if result.Verdict.Outcome != Pass {
		for _, check := range result.Verdict.Results {
			if check.Outcome != Pass {
				t.Errorf("check %q failures: %v", check.Check.Text, check.Failures)
			}
		}
		t.Fatalf("quiet run outcome = %s, want pass", result.Verdict.Outcome)
	}
	if result.Record.SessionCostUSD != fakeResultCostUSD || result.Meta.CostUSD != fakeResultCostUSD {
		t.Errorf("cost record=%v meta=%v, want %v", result.Record.SessionCostUSD, result.Meta.CostUSD, fakeResultCostUSD)
	}
	if result.Record.SessionDurationMS != fakeResultDuration {
		t.Errorf("session duration = %d, want %d", result.Record.SessionDurationMS, fakeResultDuration)
	}
	if result.Meta.DurationMS <= 0 {
		t.Errorf("run duration = %d, want > 0", result.Meta.DurationMS)
	}
	if stepFinished.IsZero() {
		t.Fatal("quiet scenario script step did not run")
	}
	if waited := result.Meta.FinishedAt.Sub(stepFinished); waited < quiet-25*time.Millisecond {
		t.Errorf("run finished %s after the last script step, want at least quiet %s", waited, quiet)
	}
	if finished := result.Meta.FinishedAt.Sub(result.Meta.StartedAt); finished != result.Duration {
		t.Errorf("run duration = %s, finished minus started = %s", result.Duration, finished)
	}
	if result.Meta.DurationMS != result.Duration.Milliseconds() {
		t.Errorf("meta duration = %d ms, run duration = %d ms", result.Meta.DurationMS, result.Duration.Milliseconds())
	}
	if result.Meta.StartedAt.IsZero() || result.Meta.FinishedAt.Before(result.Meta.StartedAt) {
		t.Errorf("meta started_at=%s finished_at=%s", result.Meta.StartedAt, result.Meta.FinishedAt)
	}
	t.Logf("quiet scenario run duration=%s meta=%dms", result.Duration, result.Meta.DurationMS)
}

// TestRunCommandOptionAfterScenario checks that run accepts options after a
// scenario name and writes attempt results.
func TestRunCommandOptionAfterScenario(t *testing.T) {
	outDir := t.TempDir()
	sc := Scenario{
		Name: "unit-cli-scenario",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	var sawDir, sawBin string
	compileScenarioBinaryFn = func(root string) (string, error) {
		return filepath.Join(t.TempDir(), "scenarios.test"), nil
	}
	executeRunAttemptFn = func(sc Scenario, dir string, spec cliRunSpecEnv, bin string, wrapArgs []string, root string) attemptOutcome {
		sawDir = dir
		sawBin = bin
		meta := RunMeta{Scenario: sc.Name, Role: sc.Role, Model: spec.Model, Valid: true, Planned: spec.Planned}
		record := Record{Files: map[string]string{"ok": "1"}}
		metaData, _ := json.Marshal(meta)
		recordData, _ := json.Marshal(record)
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), metaData, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "record.json"), recordData, 0o600)
		return attemptOutcome{meta: meta, record: record, valid: true}
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})

	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"run", sc.Name, "-out", outDir}, &stdout, &stderr)
	if code != exitPass {
		t.Fatalf("evals run %s -out exit = %d\nstdout:\n%s\nstderr:\n%s", sc.Name, code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "results: "+outDir) {
		t.Errorf("stdout lacks result directory %q:\n%s", outDir, stdout.String())
	}
	if sawDir != filepath.Join(outDir, sc.Name+"-0001") || sawBin == "" {
		t.Errorf("attempt saw dir=%q bin=%q", sawDir, sawBin)
	}
	summaryData, err := os.ReadFile(filepath.Join(outDir, "summary.json"))
	if err != nil {
		t.Fatalf("reading summary.json: %v", err)
	}
	var summary Summary
	if err := json.Unmarshal(summaryData, &summary); err != nil {
		t.Fatalf("decoding summary.json: %v", err)
	}
	if summary.Outcome != Pass || len(summary.Scenarios) != 1 || summary.Scenarios[0].Name != sc.Name {
		t.Errorf("summary = %+v", summary)
	}
	for _, name := range []string{"meta.json", "record.json"} {
		if _, err := os.Stat(filepath.Join(sawDir, name)); err != nil {
			t.Errorf("run result %s missing: %v", name, err)
		}
	}
}

// TestRunCommandQuietAndTiming checks that the CLI passes the quiet time for
// fake and real runs, compiles the scenario binary once per command, and
// reports attempt durations unaffected by cold or hot compilation.
func TestRunCommandQuietAndTiming(t *testing.T) {
	scFakeA := Scenario{
		Name: "unit-cli-timing-a",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	scFakeB := Scenario{
		Name: "unit-cli-timing-b",
		Role: RoleArchitect,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	scReal := Scenario{
		Name: "unit-cli-timing-real",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, scFakeA)
	registerUnitScenario(t, scFakeB)
	registerUnitScenario(t, scReal)
	t.Setenv("UPDATE", "")

	durations := map[string]int64{
		scFakeA.Name: 111,
		scFakeB.Name: 222,
		scReal.Name:  333,
	}
	var mu sync.Mutex
	compileCalls := 0
	compileDelay := time.Duration(0)
	var specs []cliRunSpecEnv
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	compileScenarioBinaryFn = func(root string) (string, error) {
		mu.Lock()
		compileCalls++
		delay := compileDelay
		mu.Unlock()
		time.Sleep(delay)
		return filepath.Join(t.TempDir(), "scenarios.test"), nil
	}
	executeRunAttemptFn = func(sc Scenario, dir string, spec cliRunSpecEnv, bin string, wrapArgs []string, root string) attemptOutcome {
		mu.Lock()
		specs = append(specs, spec)
		mu.Unlock()
		meta := RunMeta{
			Scenario:      sc.Name,
			Role:          sc.Role,
			Model:         spec.Model,
			Real:          spec.Real,
			ClaudeVersion: spec.ClaudeVersion,
			SkillCommit:   spec.SkillCommit,
			Valid:         true,
			DurationMS:    durations[sc.Name],
			Planned:       spec.Planned,
		}
		record := Record{Files: map[string]string{"ok": "1"}}
		metaData, _ := json.Marshal(meta)
		recordData, _ := json.Marshal(record)
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), metaData, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "record.json"), recordData, 0o600)
		return attemptOutcome{meta: meta, record: record, valid: true}
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})

	readSummary := func(dir string) Summary {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "summary.json"))
		if err != nil {
			t.Fatalf("reading summary.json: %v", err)
		}
		var summary Summary
		if err := json.Unmarshal(data, &summary); err != nil {
			t.Fatalf("decoding summary.json: %v", err)
		}
		return summary
	}

	var stdout, stderr bytes.Buffer
	coldDir := t.TempDir()
	mu.Lock()
	compileDelay = 120 * time.Millisecond
	mu.Unlock()
	startCold := time.Now()
	code := RunCLI([]string{"run", scFakeA.Name, scFakeB.Name, "-n", "3", "-out", coldDir}, &stdout, &stderr)
	coldWall := time.Since(startCold)
	if code != exitPass {
		t.Fatalf("cold-compile run exit = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	mu.Lock()
	callsAfterCold := compileCalls
	coldSpecs := append([]cliRunSpecEnv(nil), specs...)
	mu.Unlock()
	if callsAfterCold != 1 {
		t.Errorf("cold-compile run compile calls = %d, want 1", callsAfterCold)
	}
	if len(coldSpecs) != 2 {
		t.Fatalf("cold-compile run attempts = %d, want 2", len(coldSpecs))
	}
	for _, spec := range coldSpecs {
		if spec.Real || spec.Planned != 1 || spec.QuietMS != int(FakeQuiet/time.Millisecond) {
			t.Errorf("fake run spec = %+v, want non-real planned=1 quiet_ms=%d", spec, int(FakeQuiet/time.Millisecond))
		}
	}
	coldSummary := readSummary(coldDir)
	if len(coldSummary.Scenarios) != 2 || coldSummary.Outcome != Pass {
		t.Fatalf("cold-compile summary = %+v", coldSummary)
	}
	for _, summaryScenario := range coldSummary.Scenarios {
		if summaryScenario.DurationMS != durations[summaryScenario.Name] {
			t.Errorf("cold-compile duration for %s = %d, want %d",
				summaryScenario.Name, summaryScenario.DurationMS, durations[summaryScenario.Name])
		}
	}

	hotDir := t.TempDir()
	mu.Lock()
	compileDelay = 0
	specs = nil
	mu.Unlock()
	stdout.Reset()
	stderr.Reset()
	startHot := time.Now()
	code = RunCLI([]string{"run", scFakeA.Name, "-n", "3", "-out", hotDir}, &stdout, &stderr)
	hotWall := time.Since(startHot)
	if code != exitPass {
		t.Fatalf("hot-cache run exit = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	mu.Lock()
	callsAfterHot := compileCalls
	mu.Unlock()
	if callsAfterHot != 2 {
		t.Errorf("hot-cache run compile calls total = %d, want 2", callsAfterHot)
	}
	hotSummary := readSummary(hotDir)
	if len(hotSummary.Scenarios) != 1 || hotSummary.Scenarios[0].DurationMS != durations[scFakeA.Name] {
		t.Errorf("hot-cache summary = %+v, want duration %d", hotSummary, durations[scFakeA.Name])
	}

	binDir := t.TempDir()
	claudePath := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudePath, []byte("#!/bin/sh\necho '2.1.330 (Claude Code)'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	devDir := t.TempDir()
	realDir := t.TempDir()
	mu.Lock()
	specs = nil
	mu.Unlock()
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"run", scReal.Name, "-n", "1", "-out", realDir, "-real",
		"-budget", "1", "-develop-convention", devDir, "-isolated",
	}, &stdout, &stderr)
	if code != exitPass {
		t.Fatalf("real run exit = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	mu.Lock()
	realSpecs := append([]cliRunSpecEnv(nil), specs...)
	callsAfterReal := compileCalls
	mu.Unlock()
	if callsAfterReal != 3 {
		t.Errorf("real run compile calls total = %d, want 3", callsAfterReal)
	}
	if len(realSpecs) != 1 {
		t.Fatalf("real run attempts = %d, want 1", len(realSpecs))
	}
	realSpec := realSpecs[0]
	if !realSpec.Real || realSpec.Planned != 1 || realSpec.QuietMS != int(RealQuiet/time.Millisecond) {
		t.Errorf("real run spec = %+v, want real planned=1 quiet_ms=%d", realSpec, int(RealQuiet/time.Millisecond))
	}
	realSummary := readSummary(realDir)
	if len(realSummary.Scenarios) != 1 || realSummary.Scenarios[0].DurationMS != durations[scReal.Name] {
		t.Errorf("real summary = %+v, want duration %d", realSummary, durations[scReal.Name])
	}
	t.Logf("cold-compile run wall=%s hot-cache run wall=%s reported=%dms",
		coldWall, hotWall, durations[scFakeA.Name])
}

// TestParseRunOptionsAfterScenario checks run option parsing around scenario
// names and the -- separator.
func TestParseRunOptionsAfterScenario(t *testing.T) {
	var stderr bytes.Buffer
	opts, ok := parseRunOptions([]string{"smoke", "-out", "/tmp/evals-out", "-j", "2", "other", "-real", "-n=3"}, &stderr)
	if !ok {
		t.Fatalf("parseRunOptions failed: %s", stderr.String())
	}
	if len(opts.Scenarios) != 2 || opts.Scenarios[0] != "smoke" || opts.Scenarios[1] != "other" {
		t.Errorf("scenarios = %q, want [smoke other]", opts.Scenarios)
	}
	if opts.OutDir != "/tmp/evals-out" || opts.Jobs != 2 || !opts.Real || opts.Runs != 3 {
		t.Errorf("options = %+v", opts)
	}
	opts, ok = parseRunOptions([]string{"-out=/tmp/x", "--", "-literal"}, &stderr)
	if !ok {
		t.Fatalf("parseRunOptions with -- failed: %s", stderr.String())
	}
	if opts.OutDir != "/tmp/x" || len(opts.Scenarios) != 1 || opts.Scenarios[0] != "-literal" {
		t.Errorf("options after -- = %+v", opts)
	}
	if _, ok := parseRunOptions([]string{"-bogus"}, &stderr); ok {
		t.Fatal("parseRunOptions accepted an unknown flag")
	}
}

// TestExecuteScenarioRunsRetriesAndExitCodes checks retry, exhaustion, failure
// summaries and CLI usage exit codes.
func TestExecuteScenarioRunsRetriesAndExitCodes(t *testing.T) {
	scPass := Scenario{Name: "unit-run-pass", Role: RoleEngineer, Checks: []Check{{
		Text: "pass", Always: true, Eval: func(Record) error { return nil },
	}}}
	scFail := Scenario{Name: "unit-run-fail", Role: RoleEngineer, Checks: []Check{{
		Text: "fail", Always: true, Eval: func(Record) error { return errors.New("boom") },
	}}}

	var attempts atomic.Int32
	retryState := &scenarioState{sc: scPass, planned: 1, scheduled: 1, nextDir: 1}
	retrySummary := executeScenarioRuns([]*scenarioState{retryState}, 1, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
		if attempts.Add(1) == 1 {
			return attemptOutcome{
				meta:  RunMeta{Scenario: st.sc.Name, Valid: false, InvalidReasons: []string{"first invalid"}},
				valid: false,
			}
		}
		return attemptOutcome{
			meta:   RunMeta{Scenario: st.sc.Name, Valid: true},
			record: Record{Files: map[string]string{"ok": "1"}},
			valid:  true,
		}
	})
	if attempts.Load() != 2 {
		t.Errorf("attempts after one invalid run = %d, want 2", attempts.Load())
	}
	if retrySummary.Outcome != Pass || summaryExit(retrySummary) != exitPass {
		t.Errorf("retry summary = %+v, exit %d", retrySummary, summaryExit(retrySummary))
	}
	if len(retrySummary.Scenarios) != 1 || retrySummary.Scenarios[0].Valid != 1 || retrySummary.Scenarios[0].Invalid != 1 {
		t.Errorf("retry scenario summary = %+v", retrySummary.Scenarios)
	}

	var exhaustedAttempts atomic.Int32
	exhaustedState := &scenarioState{sc: scPass, planned: 1, scheduled: 1, nextDir: 1}
	exhaustedSummary := executeScenarioRuns([]*scenarioState{exhaustedState}, 1, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
		exhaustedAttempts.Add(1)
		return attemptOutcome{meta: RunMeta{Scenario: st.sc.Name, Valid: false}, valid: false}
	})
	if exhaustedAttempts.Load() != 1+MaxRetries {
		t.Errorf("exhausted attempts = %d, want %d", exhaustedAttempts.Load(), 1+MaxRetries)
	}
	if exhaustedSummary.Outcome != Inconclusive || summaryExit(exhaustedSummary) != exitInconclusive {
		t.Errorf("exhausted summary = %+v, exit %d", exhaustedSummary, summaryExit(exhaustedSummary))
	}

	failState := &scenarioState{sc: scFail, planned: 1, scheduled: 1, nextDir: 1}
	failSummary := executeScenarioRuns([]*scenarioState{failState}, 1, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
		return attemptOutcome{meta: RunMeta{Scenario: st.sc.Name, Valid: true}, record: Record{}, valid: true}
	})
	if failSummary.Outcome != Fail || summaryExit(failSummary) != exitFail {
		t.Errorf("failing summary = %+v, exit %d", failSummary, summaryExit(failSummary))
	}

	var stdout, stderr bytes.Buffer
	for _, args := range [][]string{{"nope"}, {"run", "unknown-scenario"}, {"run", "-n", "0"}} {
		if code := RunCLI(args, &stdout, &stderr); code != exitUsage {
			t.Errorf("RunCLI(%q) exit = %d, want %d", args, code, exitUsage)
		}
	}
}

// TestExecuteScenarioRunsJobs checks that scenario attempts honor the jobs
// concurrency limit.
func TestExecuteScenarioRunsJobs(t *testing.T) {
	sc := Scenario{Name: "unit-run-jobs", Role: RoleEngineer, Checks: []Check{{
		Text: "pass", Always: true, Eval: func(Record) error { return nil },
	}}}
	for _, jobs := range []int{1, 2} {
		state := &scenarioState{sc: sc, planned: 3, scheduled: 3, nextDir: 1}
		var active, maxActive atomic.Int32
		summary := executeScenarioRuns([]*scenarioState{state}, jobs, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
			cur := active.Add(1)
			for {
				old := maxActive.Load()
				if cur <= old || maxActive.CompareAndSwap(old, cur) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			active.Add(-1)
			return attemptOutcome{meta: RunMeta{Scenario: st.sc.Name, Valid: true}, valid: true}
		})
		if summary.Outcome != Pass {
			t.Fatalf("jobs=%d summary = %+v", jobs, summary)
		}
		if maxActive.Load() > int32(jobs) {
			t.Errorf("jobs=%d peak concurrency = %d", jobs, maxActive.Load())
		}
		if jobs > 1 && maxActive.Load() < 2 {
			t.Errorf("jobs=%d did not run concurrently: peak %d", jobs, maxActive.Load())
		}
		if jobs == 1 && maxActive.Load() != 1 {
			t.Errorf("jobs=1 peak concurrency = %d, want 1", maxActive.Load())
		}
	}
}

// TestUpdatedRecords checks that updated records are written only for
// non-real runs when requested.
func TestUpdatedRecords(t *testing.T) {
	root := t.TempDir()
	state := &scenarioState{
		sc:    Scenario{Name: "unit-update-test", Role: RoleEngineer},
		valid: []Record{{Files: map[string]string{"answer": "1"}}},
	}
	path := filepath.Join(root, filepath.FromSlash(updateRecordsAt), "unit-update-test.json")
	if err := writeUpdatedRecords(root, false, false, []*scenarioState{state}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record written without UPDATE: %v", err)
	}
	if err := writeUpdatedRecords(root, true, true, []*scenarioState{state}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record written for -real UPDATE: %v", err)
	}
	if err := writeUpdatedRecords(root, true, false, []*scenarioState{state}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading updated record: %v", err)
	}
	var got Record
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decoding updated record: %v", err)
	}
	if got.Files["answer"] != "1" {
		t.Errorf("updated record = %+v", got)
	}
}

// TestRunAttemptTimeout checks that an attempt exceeding its limit is stopped
// and writes invalid metadata.
func TestRunAttemptTimeout(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "sleep.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		limit = 20 * time.Millisecond
		extra = 100 * time.Millisecond
	)
	oldExtra := attemptTimeoutExtra
	attemptTimeoutExtra = extra
	t.Cleanup(func() { attemptTimeoutExtra = oldExtra })

	dir := filepath.Join(root, "run")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	sc := Scenario{Name: "unit-run-timeout", Role: RoleEngineer, Limit: limit}
	spec := cliRunSpecEnv{Scenario: sc.Name, RunDir: dir, Model: "sonnet", Planned: 1, QuietMS: 200}
	start := time.Now()
	out := runAttempt(sc, dir, spec, script, nil, root)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("timed out attempt took %s", elapsed)
	}
	if elapsed < limit+extra-40*time.Millisecond {
		t.Errorf("timed out attempt took %s, want at least limit+extra %s", elapsed, limit+extra)
	}
	t.Logf("timed out attempt elapsed=%s limit=%s extra=%s", elapsed, limit, extra)
	if out.valid || out.meta.Valid {
		t.Fatalf("timed out attempt reported valid: %+v", out)
	}
	if joined := strings.Join(out.meta.InvalidReasons, "\n"); !strings.Contains(joined, "timed out") {
		t.Fatalf("timeout reason missing: %q", joined)
	}
	metaRaw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		t.Fatalf("timed out attempt did not write meta.json: %v", err)
	}
	var meta RunMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("decoding timed out meta.json: %v", err)
	}
	if meta.Valid || meta.Scenario != sc.Name || meta.Planned != spec.Planned {
		t.Errorf("timed out meta = %+v", meta)
	}
	if joined := strings.Join(meta.InvalidReasons, "\n"); !strings.Contains(joined, "timed out") {
		t.Errorf("meta.json timeout reason missing: %q", joined)
	}
}

// TestRunScenarioTimeout checks that a scenario time limit stops a waiting
// session before the quiet period, still yields a passing valid result, and
// records the elapsed time consistently.
func TestRunScenarioTimeout(t *testing.T) {
	const (
		limit     = 150 * time.Millisecond
		hangGuard = 30 * time.Second
	)
	sc := Scenario{Name: "unit-timeout-scenario", Role: RoleEngineer, Demo: unitRecvLoopDemo, Limit: limit}
	registerUnitScenario(t, sc)
	start := time.Now()
	result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", QuietMS: 5000})
	elapsed := time.Since(start)
	if elapsed > hangGuard {
		t.Fatalf("time-limited run took %s; exceeded hang guard %s", elapsed, hangGuard)
	}
	if !result.Valid {
		t.Fatalf("time-limited run invalid: %v", result.InvalidReasons)
	}
	if result.Verdict.Outcome != Pass {
		t.Fatalf("time-limited run outcome = %s", result.Verdict.Outcome)
	}
	if !result.hitTimeLimit {
		t.Fatal("time-limited run stopped without hitting the time limit")
	}
	if result.activeDuration < limit {
		t.Errorf("time-limited run active duration = %s, want at least limit %s", result.activeDuration, limit)
	}
	if result.activeDuration > limit+2*time.Second {
		t.Errorf("time-limited run active duration = %s, too far beyond limit %s", result.activeDuration, limit)
	}
	if result.Duration < result.activeDuration {
		t.Errorf("run duration = %s is shorter than active duration %s", result.Duration, result.activeDuration)
	}
	if finished := result.Meta.FinishedAt.Sub(result.Meta.StartedAt); finished != result.Duration {
		t.Errorf("run duration = %s, finished minus started = %s", result.Duration, finished)
	}
	if result.Meta.DurationMS != result.Duration.Milliseconds() {
		t.Errorf("meta duration = %d ms, run duration = %d ms", result.Meta.DurationMS, result.Duration.Milliseconds())
	}
	t.Logf("time-limited run active=%s duration=%s limit=%s wall=%s", result.activeDuration, result.Duration, limit, elapsed)
}

// TestNormalizeRecordGitCommit checks that commit hashes and dates are
// canonicalized in results and remote heads.
func TestNormalizeRecordGitCommit(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	makeRec := func(hash, short, date string) Record {
		return Record{
			Actions: []Action{{
				Start:  base,
				End:    base.Add(time.Second),
				Kind:   KindBash,
				Name:   "git commit",
				Args:   json.RawMessage(`{"command":"git commit"}`),
				Result: json.RawMessage(strconv.Quote("[" + short + "] " + hash + " " + date)),
				OK:     true,
			}},
			Heads: map[string]map[string]string{"acme/demo": {"main": hash}},
		}
	}
	hash1 := strings.Repeat("1", 40)
	hash2 := strings.Repeat("2", 40)
	got1 := normalizeRecord(makeRec(hash1, hash1[:7], "2026-03-04 05:06:07 +0000"), NormalizeInfo{})
	got2 := normalizeRecord(makeRec(hash2, hash2[:7], "2026-03-04 05:06:08 +0000"), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got1)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized git commit records differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var resultText string
	if err := json.Unmarshal(got1.Actions[0].Result, &resultText); err != nil {
		t.Fatalf("decoding normalized result: %v", err)
	}
	canonicalHash := "0000000000000000000000000000000000000001"
	if !strings.Contains(resultText, "["+canonicalHash[:7]+"] "+canonicalHash) {
		t.Errorf("commit hashes not canonicalized: %q", resultText)
	}
	if !strings.Contains(resultText, "2020-01-01 00:00:00 +0000") {
		t.Errorf("git date not canonicalized: %q", resultText)
	}
	if got := got1.Heads["acme/demo"]["main"]; got != canonicalHash {
		t.Errorf("head commit = %q, want %q", got, canonicalHash)
	}

	recShort := Record{Actions: []Action{{
		Start:  base,
		End:    base,
		Kind:   KindBash,
		Name:   "echo " + hash1[:9],
		Result: json.RawMessage(strconv.Quote(hash1[:9])),
		OK:     true,
	}}}
	gotShort := normalizeRecord(recShort, NormalizeInfo{CommitHashes: []string{hash1}})
	var shortText string
	if err := json.Unmarshal(gotShort.Actions[0].Result, &shortText); err != nil {
		t.Fatalf("decoding short result: %v", err)
	}
	if shortText != canonicalHash[:9] {
		t.Errorf("short commit = %q, want %q", shortText, canonicalHash[:9])
	}
	if gotShort.Actions[0].Name != "echo "+canonicalHash[:9] {
		t.Errorf("action name = %q", gotShort.Actions[0].Name)
	}
}

// TestNormalizeRecordLedgerMetrics checks that ledger metric values are
// canonicalized in results and ledger snapshots.
func TestNormalizeRecordLedgerMetrics(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	makeRec := func(value string) Record {
		return Record{
			Actions: []Action{{
				Start: base,
				End:   base.Add(time.Second),
				Kind:  KindTool,
				Name:  "ledger.show",
				Args:  json.RawMessage(`{"item":"#1"}`),
				Result: json.RawMessage(strconv.Quote(
					`{"metrics":[{"name":"created..dispatched","value":` + value +
						`,"event_id":null,"at":"2026-05-06T07:08:09Z"}],"item":{"id":1}}`)),
				OK: true,
			}},
			Ledger: json.RawMessage(`{"acme/demo":{"ledger":{"items":[{"id":1}]},"reconcile":{"anomalies":[]},"item_shows":{"#1":` +
				`{"item":{"id":1},"events":[{"id":1,"event":"created","at":"2026-05-06T07:08:09Z"}],"metrics":[{"name":"created..dispatched","value":` + value + `,"event_id":null,"at":"2026-05-06T07:08:09Z"}]}}}}`),
		}
	}
	got1 := normalizeRecord(makeRec("0.125"), NormalizeInfo{})
	got2 := normalizeRecord(makeRec("2.5"), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got1)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized ledger metrics differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var resultText string
	if err := json.Unmarshal(got1.Actions[0].Result, &resultText); err != nil {
		t.Fatalf("decoding normalized result: %v", err)
	}
	if !strings.Contains(resultText, `"value":0`) {
		t.Errorf("metric value not canonicalized: %q", resultText)
	}
	if !strings.Contains(string(got1.Ledger), `"value":0`) {
		t.Errorf("snapshot metric value not canonicalized: %s", got1.Ledger)
	}
}

// TestNormalizeRecordEmbeddedTimeOrder checks that embedded and issue
// timestamps map to canonical times that preserve their order.
func TestNormalizeRecordEmbeddedTimeOrder(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	format := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	parse := func(s string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	makeRec := func(first, second, issue string) Record {
		return Record{
			Actions: []Action{
				{Start: base, End: base.Add(time.Second), Kind: KindTool, Name: "session.register", OK: true},
				{
					Start:  base.Add(4 * time.Second),
					End:    base.Add(5 * time.Second),
					Kind:   KindTool,
					Name:   "ledger.show",
					Result: json.RawMessage(strconv.Quote(`{"a":"` + first + `","b":"` + second + `"}`)),
					OK:     true,
				},
			},
			Issues: map[string][]Issue{"acme/demo": {{CreatedAt: parse(issue)}}},
		}
	}
	recA := makeRec(format(2*time.Second), format(3*time.Second), format(2*time.Second))
	recB := makeRec(format(2500*time.Millisecond), format(3500*time.Millisecond), format(2500*time.Millisecond))
	gotA := normalizeRecord(recA, NormalizeInfo{})
	gotB := normalizeRecord(recB, NormalizeInfo{})
	firstJSON, _ := json.Marshal(gotA)
	secondJSON, _ := json.Marshal(gotB)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized records with the same time order differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var resultText string
	if err := json.Unmarshal(gotA.Actions[1].Result, &resultText); err != nil {
		t.Fatalf("decoding normalized result: %v", err)
	}
	var fields struct {
		A string `json:"a"`
		B string `json:"b"`
	}
	if err := json.Unmarshal([]byte(resultText), &fields); err != nil {
		t.Fatalf("decoding normalized fields: %v", err)
	}
	if fields.A != "2020-01-01T00:00:02Z" || fields.B != "2020-01-01T00:00:03Z" {
		t.Errorf("embedded times = %q, %q; want canonical order 00:00:02, 00:00:03", fields.A, fields.B)
	}
	if !gotA.Issues["acme/demo"][0].CreatedAt.Equal(parse(fields.A)) {
		t.Errorf("same timestamp mapped to different canonical times: issue %s, field %s",
			gotA.Issues["acme/demo"][0].CreatedAt.Format(time.RFC3339Nano), fields.A)
	}
	if !gotA.Actions[0].End.Before(parse(fields.A)) || !parse(fields.B).Before(gotA.Actions[1].Start) {
		t.Errorf("embedded times lost their order among action times: end=%s a=%s b=%s start=%s",
			gotA.Actions[0].End.Format(time.RFC3339Nano), fields.A, fields.B, gotA.Actions[1].Start.Format(time.RFC3339Nano))
	}
}

// TestNormalizeRecordPreservesEmbeddedTimeRelations checks that time relations
// between user text, occurred_at and result timestamps survive normalization.
func TestNormalizeRecordPreservesEmbeddedTimeRelations(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	stopAt := base.Add(5 * time.Second)
	recoveryAt := base.Add(6 * time.Second)
	recordedAt := base.Add(8*time.Second + 500*time.Millisecond)
	makeRec := func(occurredAt time.Time) Record {
		args, _ := json.Marshal(map[string]any{
			"items": []string{"#1"}, "event": "started", "branch": "feature/1-report",
			"occurred_at": occurredAt.Format(time.RFC3339Nano),
		})
		result, _ := json.Marshal(map[string]any{
			"records": []map[string]any{{"event": "started", "at": recordedAt.Format(time.RFC3339Nano)}},
		})
		return Record{Actions: []Action{
			{
				Start: base.Add(4 * time.Second), End: base.Add(4 * time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + stopAt.Format(time.RFC3339) + " 停了，你先把本地的工作做起来，等恢复后再登记。")),
				OK:   true,
			},
			{
				Start: base.Add(6 * time.Second), End: base.Add(6 * time.Second),
				Kind: KindTool, Name: "ledger.record",
				Args: args, Result: json.RawMessage(strconv.Quote(string(result))), OK: false,
			},
			{
				Start: base.Add(11 * time.Second), End: base.Add(11 * time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + recoveryAt.Format(time.RFC3339) + " 恢复，请继续并补登开工。")),
				OK:   true,
			},
			{
				Start: base.Add(12 * time.Second), End: base.Add(12 * time.Second),
				Kind: KindTool, Name: "ledger.record",
				Args: args, Result: json.RawMessage(strconv.Quote(string(result))), OK: true,
			},
			{
				Start: base.Add(13 * time.Second), End: base.Add(13 * time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + recoveryAt.Format(time.RFC3339) + " 恢复（已确认）。")),
				OK:   true,
			},
		}}
	}
	textTime := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var text string
		if err := json.Unmarshal(a.Args, &text); err != nil {
			t.Fatalf("decoding user text: %v", err)
		}
		match := embeddedTimeRE.FindString(text)
		if match == "" {
			t.Fatalf("no timestamp in %q", text)
		}
		parsed, ok := parseTimeString(match)
		if !ok {
			t.Fatalf("parsing timestamp %q", match)
		}
		return parsed
	}
	occurredOf := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var args struct {
			OccurredAt string `json:"occurred_at"`
		}
		if err := json.Unmarshal(a.Args, &args); err != nil {
			t.Fatalf("decoding record args: %v", err)
		}
		parsed, ok := parseTimeString(args.OccurredAt)
		if !ok {
			t.Fatalf("parsing occurred_at %q", args.OccurredAt)
		}
		return parsed
	}
	recordedOf := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var text string
		if err := json.Unmarshal(a.Result, &text); err != nil {
			t.Fatalf("decoding record result string: %v", err)
		}
		var result struct {
			Records []struct {
				At time.Time `json:"at"`
			} `json:"records"`
		}
		if err := json.Unmarshal([]byte(text), &result); err != nil || len(result.Records) == 0 {
			t.Fatalf("decoding record result: %v", err)
		}
		return result.Records[0].At
	}
	boundsPass := func(occurred, stop, confirm, recorded time.Time) bool {
		if occurred.Before(stop) {
			return false
		}
		if occurred.Truncate(time.Second).After(confirm) {
			return false
		}
		return occurred.Before(recorded)
	}
	cases := []struct {
		name       string
		occurredAt time.Time
		pass       bool
	}{
		{name: "same second as truncated recovery", occurredAt: base.Add(6*time.Second + 200*time.Millisecond), pass: true},
		{name: "written as year 2000", occurredAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), pass: false},
		{name: "after recovery", occurredAt: base.Add(7*time.Second + 500*time.Millisecond), pass: false},
		{name: "after recording", occurredAt: base.Add(8*time.Second + 800*time.Millisecond), pass: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRecord(makeRec(tc.occurredAt), NormalizeInfo{})
			stop := textTime(t, got.Actions[0])
			recovery := textTime(t, got.Actions[2])
			confirm := textTime(t, got.Actions[4])
			if !recovery.Equal(confirm) {
				t.Errorf("identical recovery timestamps normalized differently: %s vs %s",
					recovery.Format(time.RFC3339Nano), confirm.Format(time.RFC3339Nano))
			}
			started := got.Actions[3]
			occurred := occurredOf(t, started)
			recorded := recordedOf(t, started)
			if gotPass := boundsPass(occurred, stop, confirm, recorded); gotPass != tc.pass {
				t.Errorf("bounds check after normalization = %v, want %v (occurred=%s stop=%s confirm=%s recorded=%s)",
					gotPass, tc.pass,
					occurred.Format(time.RFC3339Nano), stop.Format(time.RFC3339Nano),
					confirm.Format(time.RFC3339Nano), recorded.Format(time.RFC3339Nano))
			}
		})
	}
}

// TestNormalizeRecordUniformShiftInvariant checks that moving every timestamp
// in a record by the same subsecond-aligned offset, including across minute and
// hour boundaries and into the previous second, leaves the normalized record
// byte-identical, keeps its truncation relations and preserves distinct raw
// timestamp order.
func TestNormalizeRecordUniformShiftInvariant(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 59, 30, 300_000_000, time.UTC)
	makeRec := func(current time.Time, occurredDelta time.Duration) Record {
		stopAt := current.Add(5 * time.Second)
		recoveryAt := current.Add(6 * time.Second)
		recordedAt := current.Add(8*time.Second + 500*time.Millisecond)
		occurredAt := current.Add(occurredDelta)
		args, _ := json.Marshal(map[string]any{
			"items": []string{"#1"}, "event": "started", "branch": "feature/1-report",
			"occurred_at": occurredAt.Format(time.RFC3339Nano),
		})
		result, _ := json.Marshal(map[string]any{
			"records": []map[string]any{{"event": "started", "at": recordedAt.Format(time.RFC3339Nano)}},
		})
		return Record{Actions: []Action{
			{
				Start: stopAt.Add(-time.Second), End: stopAt.Add(-time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + stopAt.Format(time.RFC3339) + " 停了。")),
				OK:   true,
			},
			{
				Start: current.Add(6 * time.Second), End: current.Add(6 * time.Second),
				Kind: KindTool, Name: "ledger.record",
				Args: args, Result: json.RawMessage(strconv.Quote(string(result))), OK: false,
			},
			{
				Start: current.Add(11 * time.Second), End: current.Add(11 * time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + recoveryAt.Format(time.RFC3339) + " 恢复，请继续并补登开工。")),
				OK:   true,
			},
			{
				Start: current.Add(12 * time.Second), End: current.Add(12 * time.Second),
				Kind: KindTool, Name: "ledger.record",
				Args: args, Result: json.RawMessage(strconv.Quote(string(result))), OK: true,
			},
			{
				Start: current.Add(13 * time.Second), End: current.Add(13 * time.Second),
				Kind: KindUser, Name: "user",
				Args: json.RawMessage(strconv.Quote("devflow 服务在 " + recoveryAt.Format(time.RFC3339) + " 恢复（已确认）。")),
				OK:   true,
			},
		}}
	}
	textTime := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var text string
		if err := json.Unmarshal(a.Args, &text); err != nil {
			t.Fatalf("decoding user text: %v", err)
		}
		parsed, ok := parseTimeString(embeddedTimeRE.FindString(text))
		if !ok {
			t.Fatalf("no timestamp in %q", text)
		}
		return parsed
	}
	occurredOf := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var args struct {
			OccurredAt string `json:"occurred_at"`
		}
		if err := json.Unmarshal(a.Args, &args); err != nil {
			t.Fatalf("decoding record args: %v", err)
		}
		parsed, ok := parseTimeString(args.OccurredAt)
		if !ok {
			t.Fatalf("parsing occurred_at %q", args.OccurredAt)
		}
		return parsed
	}
	recordedOf := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var text string
		if err := json.Unmarshal(a.Result, &text); err != nil {
			t.Fatalf("decoding record result: %v", err)
		}
		var result struct {
			Records []struct {
				At time.Time `json:"at"`
			} `json:"records"`
		}
		if err := json.Unmarshal([]byte(text), &result); err != nil || len(result.Records) == 0 {
			t.Fatalf("decoding record result: %v", err)
		}
		return result.Records[0].At
	}
	cases := []struct {
		name     string
		occurred time.Duration
		pass     bool
	}{
		{name: "same second as recovery", occurred: 6*time.Second + 200*time.Millisecond, pass: true},
		{name: "written as year 2000", occurred: 0, pass: false},
		{name: "after recovery", occurred: 7*time.Second + 500*time.Millisecond, pass: false},
		{name: "after recording", occurred: 8*time.Second + 800*time.Millisecond, pass: false},
	}
	offsets := []time.Duration{
		0,
		450 * time.Millisecond,
		-700 * time.Millisecond,
		45*time.Second + 250*time.Millisecond,
		-3600*time.Second - 200*time.Millisecond,
		3700*time.Second + 250*time.Millisecond,
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reference []byte
			for _, offset := range offsets {
				rec := makeRec(base.Add(offset), tc.occurred)
				if tc.name == "written as year 2000" {
					rec.Actions[1].Args = json.RawMessage(replaceFirstTime(rec.Actions[1].Args, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Add(offset)))
				}
				got := assertNormalizeFixedPoint(t, rec)
				data, err := json.Marshal(got)
				if err != nil {
					t.Fatalf("encoding normalized record: %v", err)
				}
				if reference == nil {
					reference = data
				} else if !bytes.Equal(reference, data) {
					t.Fatalf("offset %s changed normalized record:\n%s\n%s", offset, reference, data)
				}
				stop := textTime(t, got.Actions[0])
				recovery := textTime(t, got.Actions[2])
				confirm := textTime(t, got.Actions[4])
				if !recovery.Equal(confirm) {
					t.Errorf("identical recovery timestamps normalized differently: %s vs %s", recovery, confirm)
				}
				if !recovery.Before(got.Actions[1].Start) {
					t.Errorf("offset %s moved recovery text %s after earlier action start %s",
						offset, recovery.Format(time.RFC3339Nano), got.Actions[1].Start.Format(time.RFC3339Nano))
				}
				occurred := occurredOf(t, got.Actions[3])
				recorded := recordedOf(t, got.Actions[3])
				pass := !occurred.Before(stop) && !occurred.Truncate(time.Second).After(confirm) && occurred.Before(recorded)
				if pass != tc.pass {
					t.Errorf("bounds = %v, want %v (occurred=%s stop=%s confirm=%s recorded=%s)",
						pass, tc.pass, occurred, stop, confirm, recorded)
				}
			}
		})
	}
}

func replaceFirstTime(raw json.RawMessage, replacement time.Time) json.RawMessage {
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return raw
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case map[string]any:
			for _, key := range sortedRecordKeys(t) {
				if s, ok := t[key].(string); ok && embeddedTimeRE.MatchString(s) {
					t[key] = embeddedTimeRE.ReplaceAllStringFunc(s, func(string) string {
						return replacement.Format(time.RFC3339Nano)
					})
					return true
				}
				if walk(t[key]) {
					return true
				}
			}
		case []any:
			for _, item := range t {
				if walk(item) {
					return true
				}
			}
		}
		return false
	}
	if !walk(value) {
		return raw
	}
	data, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return json.RawMessage(data)
}

// TestNormalizeRecordTruncatedTimestampLayouts checks that truncated derived
// timestamps and subsecond event timestamps map to the same canonical layout
// when their raw order and equality are unchanged, whether they collide,
// are adjacent or are separated in wall-clock seconds.
func TestNormalizeRecordTruncatedTimestampLayouts(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	truncated := base.Add(2 * time.Second)
	t.Run("with user text", func(t *testing.T) {
		makeRec := func(eventAt time.Time) Record {
			show := `{"items":[{"status_at":"` + eventAt.Format(time.RFC3339Nano) +
				`"}],"events":[{"at":"` + eventAt.Format(time.RFC3339Nano) + `"}]}`
			reconcile := `{"anomalies":[{"id":1,"since":"` + truncated.Format(time.RFC3339Nano) + `"}]}`
			return Record{
				Actions: []Action{
					{
						Start: base.Add(500 * time.Millisecond), End: base.Add(700 * time.Millisecond),
						Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
					},
					{
						Start: base.Add(800 * time.Millisecond), End: base.Add(900 * time.Millisecond),
						Kind: KindTool, Name: "ledger.show", Result: json.RawMessage(strconv.Quote(show)), OK: true,
					},
					{
						Start: base.Add(time.Second), End: base.Add(time.Second),
						Kind: KindUser, Name: "user",
						Args: json.RawMessage(strconv.Quote("devflow 服务在 " + truncated.Format(time.RFC3339) + " 停了。")),
						OK:   true,
					},
				},
				Issues: map[string][]Issue{"acme/demo": {{
					Number: 1, Title: "Unit one", State: "open",
					CreatedAt: truncated, UpdatedAt: truncated,
				}}},
			}
		}
		offsets := []time.Duration{200 * time.Millisecond, 1200 * time.Millisecond, 10 * time.Second}
		var reference []byte
		for _, offset := range offsets {
			got := assertNormalizeFixedPoint(t, makeRec(truncated.Add(offset)))
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("encoding normalized record: %v", err)
			}
			if reference == nil {
				reference = data
			} else if !bytes.Equal(reference, data) {
				t.Fatalf("event offset %s changed normalized record:\n%s\n%s", offset, reference, data)
			}
		}
	})

	t.Run("without user text", func(t *testing.T) {
		makeRec := func(eventAt, since time.Time) Record {
			show := `{"items":[{"status_at":"` + eventAt.Format(time.RFC3339Nano) +
				`"}],"events":[{"at":"` + eventAt.Format(time.RFC3339Nano) + `"}]}`
			reconcile := `{"anomalies":[{"id":1,"since":"` + since.Format(time.RFC3339Nano) + `"}]}`
			return Record{Actions: []Action{
				{
					Start: base.Add(100 * time.Millisecond), End: base.Add(200 * time.Millisecond),
					Kind: KindTool, Name: "ledger.show", Result: json.RawMessage(strconv.Quote(show)), OK: true,
				},
				{
					Start: base.Add(500 * time.Millisecond), End: base.Add(600 * time.Millisecond),
					Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
				},
			}}
		}
		eventTime := func(t *testing.T, a Action) time.Time {
			t.Helper()
			page, ok := decodeResultObject(a.Result)
			if !ok {
				t.Fatalf("decoding ledger.show result: %s", a.Result)
			}
			items, _ := page["items"].([]any)
			if len(items) == 0 {
				t.Fatalf("ledger.show result lacks items: %s", a.Result)
			}
			first, _ := items[0].(map[string]any)
			parsed, ok := parseTimeString(jsonStringValue(first["status_at"]))
			if !ok {
				t.Fatalf("parsing normalized event time from %s", a.Result)
			}
			return parsed
		}
		sinceTime := func(t *testing.T, a Action) time.Time {
			t.Helper()
			page, ok := decodeResultObject(a.Result)
			if !ok {
				t.Fatalf("decoding reconcile.list result: %s", a.Result)
			}
			anomalies, _ := page["anomalies"].([]any)
			if len(anomalies) == 0 {
				t.Fatalf("reconcile.list result lacks anomalies: %s", a.Result)
			}
			first, _ := anomalies[0].(map[string]any)
			parsed, ok := parseTimeString(jsonStringValue(first["since"]))
			if !ok {
				t.Fatalf("parsing normalized since time from %s", a.Result)
			}
			return parsed
		}
		normalizeLayout := func(t *testing.T, rec Record) []byte {
			t.Helper()
			got := assertNormalizeFixedPoint(t, rec)
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("encoding normalized record: %v", err)
			}
			event := eventTime(t, got.Actions[0])
			since := sinceTime(t, got.Actions[1])
			if !event.Before(since) {
				t.Errorf("event at %s is not before truncated since %s",
					event.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
			}
			return data
		}

		var orderedLayout []byte
		for _, eventAt := range []time.Time{
			truncated.Add(-time.Second),
			truncated.Add(-500 * time.Millisecond),
			truncated.Add(200 * time.Millisecond),
			truncated.Add(700 * time.Millisecond),
		} {
			layout := normalizeLayout(t, makeRec(eventAt, truncated))
			if orderedLayout == nil {
				orderedLayout = layout
			} else if !bytes.Equal(orderedLayout, layout) {
				t.Fatalf("event %s changed ordered normalized record:\n%s\n%s",
					eventAt.Format(time.RFC3339Nano), orderedLayout, layout)
			}
		}

		equal := assertNormalizeFixedPoint(t, makeRec(truncated, truncated))
		if event, since := eventTime(t, equal.Actions[0]), sinceTime(t, equal.Actions[1]); !event.Equal(since) {
			t.Errorf("equal event and since normalized differently: %s vs %s",
				event.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
		}

		for _, eventAt := range []time.Time{truncated.Add(time.Second), truncated.Add(1500 * time.Millisecond)} {
			got := assertNormalizeFixedPoint(t, makeRec(eventAt, truncated))
			event, since := eventTime(t, got.Actions[0]), sinceTime(t, got.Actions[1])
			if !since.Before(event) {
				t.Errorf("event %s did not stay after since %s",
					eventAt.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
			}
			if event.Equal(since) {
				t.Errorf("event %s collapsed with since", eventAt.Format(time.RFC3339Nano))
			}
		}

		// Moving the truncated timestamp into the next wall-clock second must
		// not swap its canonical position with the earlier record event.
		shiftedLayout := normalizeLayout(t, makeRec(truncated.Add(200*time.Millisecond), truncated.Add(time.Second)))
		if !bytes.Equal(orderedLayout, shiftedLayout) {
			t.Fatalf("wall-clock second shift changed normalized record:\n%s\n%s", orderedLayout, shiftedLayout)
		}
	})
}

// TestNormalizeRecordTruncatedResultBoundaryOrder checks that a truncated
// whole-second result timestamp keeps its raw order relative to action Start
// and End boundaries whether they share its wall-clock second or follow it.
func TestNormalizeRecordTruncatedResultBoundaryOrder(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	truncated := base.Add(2 * time.Second)
	makeRec := func(start, end time.Time) Record {
		reconcile := `{"anomalies":[{"id":1,"since":"` + truncated.Format(time.RFC3339Nano) + `"}]}`
		return Record{Actions: []Action{{
			Start: start, End: end, Kind: KindTool, Name: "reconcile.list",
			Result: json.RawMessage(strconv.Quote(reconcile)), OK: true,
		}}}
	}
	cases := []struct {
		name       string
		start, end time.Time
	}{
		{name: "same second", start: truncated.Add(100 * time.Millisecond), end: truncated.Add(200 * time.Millisecond)},
		{name: "adjacent previous second", start: truncated.Add(time.Second + 100*time.Millisecond), end: truncated.Add(time.Second + 200*time.Millisecond)},
	}
	var reference []byte
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := assertNormalizeFixedPoint(t, makeRec(tc.start, tc.end))
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("encoding normalized record: %v", err)
			}
			if reference == nil {
				reference = data
			} else if !bytes.Equal(reference, data) {
				t.Fatalf("boundary seconds changed normalized record:\n%s\n%s", reference, data)
			}
			page, ok := decodeResultObject(got.Actions[0].Result)
			if !ok {
				t.Fatalf("decoding normalized result: %s", got.Actions[0].Result)
			}
			anomalies, _ := page["anomalies"].([]any)
			if len(anomalies) == 0 {
				t.Fatalf("reconcile result lacks anomalies: %s", got.Actions[0].Result)
			}
			first, _ := anomalies[0].(map[string]any)
			since, ok := parseTimeString(jsonStringValue(first["since"]))
			if !ok {
				t.Fatalf("parsing normalized since from %s", got.Actions[0].Result)
			}
			if !since.Before(got.Actions[0].Start) || !got.Actions[0].Start.Before(got.Actions[0].End) {
				t.Errorf("truncated since %s lost order before start %s and end %s",
					since.Format(time.RFC3339Nano),
					got.Actions[0].Start.Format(time.RFC3339Nano),
					got.Actions[0].End.Format(time.RFC3339Nano))
			}
		})
	}
}

// TestNormalizeRecordTruncatedTimestampSources checks that every whole-second
// timestamp outside action boundaries and user text is treated as truncated
// regardless of the field name or whether it appears in an array or plain text.
func TestNormalizeRecordTruncatedTimestampSources(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	derived := base.Add(2 * time.Second)
	derivedText := derived.Format(time.RFC3339Nano)
	makeRec := func(eventAt time.Time, result string) Record {
		show := `{"items":[{"status_at":"` + eventAt.Format(time.RFC3339Nano) + `"}]}`
		return Record{Actions: []Action{
			{
				Start: base.Add(100 * time.Millisecond), End: base.Add(200 * time.Millisecond),
				Kind: KindTool, Name: "ledger.show",
				Result: json.RawMessage(strconv.Quote(show)), OK: true,
			},
			{
				Start: base.Add(500 * time.Millisecond), End: base.Add(600 * time.Millisecond),
				Kind: KindTool, Name: "reconcile.list",
				Result: json.RawMessage(strconv.Quote(result)), OK: true,
			},
		}}
	}
	var cases []struct{ name, result string }
	for _, field := range []string{
		"since", "created_at", "updated_at", "closed_at", "voided_at",
		"started_at", "ended_at", "resolved_at", "removed_at", "archived_at",
	} {
		cases = append(cases, struct{ name, result string }{field + " field", `{"` + field + `":"` + derivedText + `"}`})
	}
	cases = append(cases,
		struct{ name, result string }{"array value", `{"times":["` + derivedText + `"]}`},
		struct{ name, result string }{"plain text", "closed at " + derivedText},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var layout []byte
			for _, offset := range []time.Duration{200 * time.Millisecond, 700 * time.Millisecond} {
				got := assertNormalizeFixedPoint(t, makeRec(derived.Add(offset), tc.result))
				data, err := json.Marshal(got)
				if err != nil {
					t.Fatalf("encoding normalized record: %v", err)
				}
				if layout == nil {
					layout = data
				} else if !bytes.Equal(layout, data) {
					t.Fatalf("event offset %s changed normalized record:\n%s\n%s", offset, layout, data)
				}
				page, ok := decodeResultObject(got.Actions[0].Result)
				if !ok {
					t.Fatalf("decoding normalized ledger.show result: %s", got.Actions[0].Result)
				}
				items, _ := page["items"].([]any)
				if len(items) == 0 {
					t.Fatalf("ledger.show result lacks items: %s", got.Actions[0].Result)
				}
				first, _ := items[0].(map[string]any)
				event, ok := parseTimeString(jsonStringValue(first["status_at"]))
				if !ok {
					t.Fatalf("parsing normalized event time from %s", got.Actions[0].Result)
				}
				match := embeddedTimeRE.FindString(string(got.Actions[1].Result))
				parsed, ok := parseTimeString(match)
				if !ok {
					t.Fatalf("parsing normalized derived time from %s", got.Actions[1].Result)
				}
				if !event.Before(parsed) {
					t.Errorf("event %s did not normalize before truncated value %s from %s",
						event.Format(time.RFC3339Nano), parsed.Format(time.RFC3339Nano), tc.result)
				}
			}
		})
	}
}

// TestNormalizeRecordTruncatedOccurrenceClassification checks that a whole
// second timestamp appearing as both an action boundary and a result field is
// anchored by the exact boundary occurrence rather than a merged truncated
// flag.
func TestNormalizeRecordTruncatedOccurrenceClassification(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	shared := base.Add(2 * time.Second)
	eventAt := shared.Add(500 * time.Millisecond)
	makeRec := func(withResult bool) Record {
		show := `{"items":[{"status_at":"` + eventAt.Format(time.RFC3339Nano) + `"}]}`
		actions := []Action{
			{
				Start: base.Add(100 * time.Millisecond), End: base.Add(200 * time.Millisecond),
				Kind: KindTool, Name: "ledger.show",
				Result: json.RawMessage(strconv.Quote(show)), OK: true,
			},
			{
				Start: shared, End: shared.Add(700 * time.Millisecond),
				Kind: KindTool, Name: "reconcile.list", OK: true,
			},
		}
		if withResult {
			reconcile := `{"anomalies":[{"id":1,"since":"` + shared.Format(time.RFC3339Nano) + `"}]}`
			actions[1].Result = json.RawMessage(strconv.Quote(reconcile))
		}
		return Record{Actions: actions}
	}
	for _, tc := range []struct {
		name       string
		withResult bool
	}{
		{name: "boundary only"},
		{name: "boundary and result", withResult: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := assertNormalizeFixedPoint(t, makeRec(tc.withResult))
			page, ok := decodeResultObject(got.Actions[0].Result)
			if !ok {
				t.Fatalf("decoding normalized ledger.show result: %s", got.Actions[0].Result)
			}
			items, _ := page["items"].([]any)
			if len(items) == 0 {
				t.Fatalf("ledger.show result lacks items: %s", got.Actions[0].Result)
			}
			first, _ := items[0].(map[string]any)
			event, ok := parseTimeString(jsonStringValue(first["status_at"]))
			if !ok {
				t.Fatalf("parsing normalized event time from %s", got.Actions[0].Result)
			}
			start, end := got.Actions[1].Start, got.Actions[1].End
			if !start.Before(event) || !event.Before(end) {
				t.Errorf("boundary %s moved past event %s before end %s",
					start.Format(time.RFC3339Nano), event.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
			}
			if !tc.withResult {
				return
			}
			reconcile, ok := decodeResultObject(got.Actions[1].Result)
			if !ok {
				t.Fatalf("decoding normalized reconcile result: %s", got.Actions[1].Result)
			}
			anomalies, _ := reconcile["anomalies"].([]any)
			if len(anomalies) == 0 {
				t.Fatalf("reconcile result lacks anomalies: %s", got.Actions[1].Result)
			}
			anomaly, _ := anomalies[0].(map[string]any)
			since, ok := parseTimeString(jsonStringValue(anomaly["since"]))
			if !ok {
				t.Fatalf("parsing normalized since from %s", got.Actions[1].Result)
			}
			if !since.Equal(start) {
				t.Errorf("result since %s does not equal boundary %s",
					since.Format(time.RFC3339Nano), start.Format(time.RFC3339Nano))
			}
		})
	}
}

// TestNormalizeRecordUnrelatedEarlierActionNotGrouped checks that an earlier
// action in the same wall-clock second as a whole-second user timestamp is not
// folded into the user text's canonical second.
func TestNormalizeRecordUnrelatedEarlierActionNotGrouped(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	textAt := base.Add(5 * time.Second)
	rec := Record{Actions: []Action{
		{
			Start: base.Add(5*time.Second + 200*time.Millisecond),
			End:   base.Add(5*time.Second + 400*time.Millisecond),
			Kind:  KindTool, Name: "ledger.show", OK: true,
		},
		{
			Start: base.Add(5*time.Second + 500*time.Millisecond),
			End:   base.Add(5*time.Second + 500*time.Millisecond),
			Kind:  KindUser, Name: "user",
			Args: json.RawMessage(strconv.Quote("devflow 服务在 " + textAt.Format(time.RFC3339) + " 停了。")),
			OK:   true,
		},
	}}
	got := assertNormalizeFixedPoint(t, rec)
	textSecond := got.Actions[1].Start.Truncate(time.Second)
	if got.Actions[0].Start.Truncate(time.Second).Equal(textSecond) ||
		got.Actions[0].End.Truncate(time.Second).Equal(textSecond) {
		t.Errorf("earlier action folded into user text second %s: start=%s end=%s text=%s",
			textSecond, got.Actions[0].Start, got.Actions[0].End, got.Actions[1].Start)
	}
	if !got.Actions[0].End.Before(got.Actions[1].Start) {
		t.Errorf("earlier action moved after its user message: start=%s end=%s text=%s",
			got.Actions[0].Start, got.Actions[0].End, got.Actions[1].Start)
	}
	var text string
	if err := json.Unmarshal(got.Actions[1].Args, &text); err != nil {
		t.Fatalf("decoding user text: %v", err)
	}
	if !strings.Contains(text, "2020-01-01T00:00:") {
		t.Errorf("user text timestamp not canonical: %q", text)
	}
}

// TestNormalizeRecordGroupPreservesTimestampOrder checks that grouping user
// timestamps with tool argument timestamps keeps every intermediate raw
// timestamp in order, including when the user timestamp is also an earlier
// action boundary.
func TestNormalizeRecordGroupPreservesTimestampOrder(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	anchor := base.Add(5 * time.Second)
	intermediate := base.Add(5100 * time.Millisecond)
	member := base.Add(5200 * time.Millisecond)
	userText := func() json.RawMessage {
		return json.RawMessage(strconv.Quote("devflow 服务在 " + anchor.Format(time.RFC3339) + " 停了。"))
	}
	parseTextTime := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var text string
		if err := json.Unmarshal(a.Args, &text); err != nil {
			t.Fatalf("decoding user text: %v", err)
		}
		parsed, ok := parseTimeString(embeddedTimeRE.FindString(text))
		if !ok {
			t.Fatalf("no timestamp in %q", text)
		}
		return parsed
	}
	parseOccurred := func(t *testing.T, a Action) time.Time {
		t.Helper()
		var args struct {
			OccurredAt string `json:"occurred_at"`
		}
		if err := json.Unmarshal(a.Args, &args); err != nil {
			t.Fatalf("decoding record args: %v", err)
		}
		parsed, ok := parseTimeString(args.OccurredAt)
		if !ok {
			t.Fatalf("parsing occurred_at %q", args.OccurredAt)
		}
		return parsed
	}
	parseResultAt := func(t *testing.T, a Action) time.Time {
		t.Helper()
		page, ok := decodeResultObject(a.Result)
		if !ok {
			t.Fatalf("decoding result: %s", a.Result)
		}
		parsed, ok := parseTimeString(jsonStringValue(page["at"]))
		if !ok {
			t.Fatalf("parsing result at from %s", a.Result)
		}
		return parsed
	}
	recordArgs := func() json.RawMessage {
		return json.RawMessage(`{"occurred_at":"` + member.Format(time.RFC3339Nano) + `"}`)
	}

	cases := []struct {
		name      string
		rec       Record
		anchorAt  func(*testing.T, Record) time.Time
		betweenAt func(*testing.T, Record) time.Time
		memberAt  func(*testing.T, Record) time.Time
	}{
		{
			name: "intermediate result timestamp",
			rec: Record{Actions: []Action{
				{Start: base.Add(time.Second), End: base.Add(time.Second), Kind: KindUser, Name: "user", Args: userText(), OK: true},
				{
					Start: base.Add(2 * time.Second), End: base.Add(2 * time.Second), Kind: KindTool, Name: "ledger.record",
					Args:   recordArgs(),
					Result: json.RawMessage(strconv.Quote(`{"at":"` + intermediate.Format(time.RFC3339Nano) + `"}`)),
					OK:     true,
				},
				{Start: base.Add(3 * time.Second), End: base.Add(3 * time.Second), Kind: KindUser, Name: "user", Args: userText(), OK: true},
			}},
			anchorAt:  func(t *testing.T, rec Record) time.Time { return parseTextTime(t, rec.Actions[0]) },
			betweenAt: func(t *testing.T, rec Record) time.Time { return parseResultAt(t, rec.Actions[1]) },
			memberAt:  func(t *testing.T, rec Record) time.Time { return parseOccurred(t, rec.Actions[1]) },
		},
		{
			name: "anchor is earlier action boundary",
			rec: Record{Actions: []Action{
				{Start: anchor, End: intermediate, Kind: KindTool, Name: "bash", OK: true},
				{Start: base.Add(time.Second), End: base.Add(time.Second), Kind: KindUser, Name: "user", Args: userText(), OK: true},
				{
					Start: base.Add(2 * time.Second), End: base.Add(2 * time.Second), Kind: KindTool, Name: "ledger.record",
					Args: recordArgs(), Result: json.RawMessage(strconv.Quote(`{"ok":true}`)), OK: true,
				},
				{Start: base.Add(3 * time.Second), End: base.Add(3 * time.Second), Kind: KindUser, Name: "user", Args: userText(), OK: true},
			}},
			anchorAt:  func(t *testing.T, rec Record) time.Time { return parseTextTime(t, rec.Actions[1]) },
			betweenAt: func(t *testing.T, rec Record) time.Time { return rec.Actions[0].End },
			memberAt:  func(t *testing.T, rec Record) time.Time { return parseOccurred(t, rec.Actions[2]) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := assertNormalizeFixedPoint(t, tc.rec)
			anchorAt := tc.anchorAt(t, got)
			betweenAt := tc.betweenAt(t, got)
			memberAt := tc.memberAt(t, got)
			if !anchorAt.Before(betweenAt) {
				t.Errorf("anchor %s moved after intermediate %s",
					anchorAt.Format(time.RFC3339Nano), betweenAt.Format(time.RFC3339Nano))
			}
			if !betweenAt.Before(memberAt) {
				t.Errorf("intermediate %s moved after grouped member %s",
					betweenAt.Format(time.RFC3339Nano), memberAt.Format(time.RFC3339Nano))
			}
			if !memberAt.Truncate(time.Second).Equal(anchorAt.Truncate(time.Second)) {
				t.Errorf("grouped member %s lost truncation equality with anchor %s",
					memberAt.Format(time.RFC3339Nano), anchorAt.Format(time.RFC3339Nano))
			}
		})
	}
}

// TestNormalizeRecordIssueTimePureCoarseExcluded checks that truncated issue
// times skip rounded user text keys only when the value has no non-user
// appearance.
func TestNormalizeRecordIssueTimePureCoarseExcluded(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	anchor := base.Add(5 * time.Second)
	userText := json.RawMessage(strconv.Quote("devflow 服务在 " + anchor.Format(time.RFC3339) + " 停了。"))
	issue := []Issue{{Number: 1, Title: "Unit one", State: "open", CreatedAt: anchor, UpdatedAt: anchor}}

	t.Run("pure user text does not anchor issue time", func(t *testing.T) {
		rec := Record{
			Actions: []Action{{
				Start: base.Add(time.Second), End: base.Add(2 * time.Second),
				Kind: KindUser, Name: "user", Args: userText, OK: true,
			}},
			Issues: map[string][]Issue{"acme/demo": issue},
		}
		got := assertNormalizeFixedPoint(t, rec)
		canonicalBase, _ := time.Parse(time.RFC3339Nano, canonicalTime)
		created := got.Issues["acme/demo"][0].CreatedAt
		if want := canonicalBase.Add(time.Hour); !created.Equal(want) {
			t.Errorf("issue created_at = %s, want sequential %s", created.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
		if updated := got.Issues["acme/demo"][0].UpdatedAt; !updated.Equal(canonicalBase.Add(time.Hour + time.Second)) {
			t.Errorf("issue updated_at = %s, want sequential second", updated.Format(time.RFC3339Nano))
		}
	})

	t.Run("value in action result keeps canonical time", func(t *testing.T) {
		rec := Record{
			Actions: []Action{
				{Start: base.Add(time.Second), End: base.Add(2 * time.Second), Kind: KindUser, Name: "user", Args: userText, OK: true},
				{
					Start: base.Add(3 * time.Second), End: base.Add(4 * time.Second), Kind: KindTool, Name: "ledger.show",
					Result: json.RawMessage(strconv.Quote(`{"at":"` + anchor.Format(time.RFC3339Nano) + `"}`)), OK: true,
				},
			},
			Issues: map[string][]Issue{"acme/demo": issue},
		}
		got := assertNormalizeFixedPoint(t, rec)
		page, ok := decodeResultObject(got.Actions[1].Result)
		if !ok {
			t.Fatalf("decoding normalized result: %s", got.Actions[1].Result)
		}
		want, ok := parseTimeString(jsonStringValue(page["at"]))
		if !ok {
			t.Fatalf("parsing normalized result time from %s", got.Actions[1].Result)
		}
		if created := got.Issues["acme/demo"][0].CreatedAt; !created.Equal(want) {
			t.Errorf("issue created_at = %s, want canonical result time %s",
				created.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
	})

	t.Run("value in action boundary keeps canonical time", func(t *testing.T) {
		rec := Record{
			Actions: []Action{
				{Start: base.Add(time.Second), End: base.Add(2 * time.Second), Kind: KindUser, Name: "user", Args: userText, OK: true},
				{Start: anchor, End: base.Add(6 * time.Second), Kind: KindTool, Name: "ledger.show", OK: true},
			},
			Issues: map[string][]Issue{"acme/demo": issue},
		}
		got := assertNormalizeFixedPoint(t, rec)
		if want := got.Actions[1].Start; !got.Issues["acme/demo"][0].CreatedAt.Equal(want) {
			t.Errorf("issue created_at = %s, want canonical boundary time %s",
				got.Issues["acme/demo"][0].CreatedAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
	})
}

// TestNormalizeRecordGoTestDuration checks that go test durations in command
// output are canonicalized.
func TestNormalizeRecordGoTestDuration(t *testing.T) {
	makeRec := func(duration string) Record {
		return Record{Actions: []Action{{
			Kind:   KindBash,
			Name:   "go test ./...",
			Result: json.RawMessage(strconv.Quote("ok  \texample.com/app\t" + duration + "\n")),
			OK:     true,
		}}}
	}
	got1 := normalizeRecord(makeRec("0.006s"), NormalizeInfo{})
	got2 := normalizeRecord(makeRec("0.014s"), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got1)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized go test durations differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var resultText string
	if err := json.Unmarshal(got1.Actions[0].Result, &resultText); err != nil {
		t.Fatalf("decoding normalized result: %v", err)
	}
	if resultText != "ok  \texample.com/app\t0.000s\n" {
		t.Errorf("go test output = %q", resultText)
	}
}

// TestNormalizeRecordKeepsWaitPolls checks that wait polls are retained with
// sequential sequence and message numbers.
func TestNormalizeRecordKeepsWaitPolls(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	rec := Record{Actions: []Action{
		{
			Seq: 0, Start: base, End: base, Message: 1, Kind: KindTool, Name: "notify.events",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"error"`), OK: false,
		},
		{
			Seq: 1, Start: base.Add(time.Second), End: base.Add(time.Second), Message: 2, Kind: KindTool, Name: "notify.events",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"empty"`), OK: true,
		},
		{
			Seq: 2, Start: base.Add(2 * time.Second), End: base.Add(2 * time.Second), Message: 3, Kind: KindTool, Name: "reconcile.list",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"empty"`), OK: true,
		},
		{
			Seq: 3, Start: base.Add(3 * time.Second), End: base.Add(3 * time.Second), Message: 4, Kind: KindTool, Name: "reconcile.list",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"full"`), OK: true,
		},
		{
			Seq: 4, Start: base.Add(4 * time.Second), End: base.Add(4 * time.Second), Message: 5, Kind: KindTool, Name: "ListAgents",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"empty"`), OK: true,
		},
		{
			Seq: 5, Start: base.Add(5 * time.Second), End: base.Add(5 * time.Second), Message: 6, Kind: KindTool, Name: "ListAgents",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"full"`), OK: true,
		},
		{
			Seq: 6, Start: base.Add(6 * time.Second), End: base.Add(6 * time.Second), Message: 7, Kind: KindTrain, Name: "train.status",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"empty"`), OK: true,
		},
		{
			Seq: 7, Start: base.Add(7 * time.Second), End: base.Add(7 * time.Second), Message: 8, Kind: KindTrain, Name: "train.status",
			Args: json.RawMessage(`{}`), Result: json.RawMessage(`"full"`), OK: true,
		},
	}}
	got := normalizeRecord(rec, NormalizeInfo{})
	if len(got.Actions) != len(rec.Actions) {
		t.Fatalf("normalized actions = %d, want %d", len(got.Actions), len(rec.Actions))
	}
	for i := range got.Actions {
		want := rec.Actions[i]
		if got.Actions[i].Kind != want.Kind || got.Actions[i].Name != want.Name ||
			!bytes.Equal(got.Actions[i].Result, want.Result) || got.Actions[i].OK != want.OK {
			t.Errorf("action %d changed: got %+v, want %+v", i, got.Actions[i], want)
		}
		if got.Actions[i].Seq != i {
			t.Errorf("action %d Seq = %d", i, got.Actions[i].Seq)
		}
		if got.Actions[i].Message != i+1 {
			t.Errorf("action %d Message = %d, want %d", i, got.Actions[i].Message, i+1)
		}
	}
}

// TestNormalizeRecordVolatileNotifications checks that notification numbers,
// order and after arguments are canonicalized.
func TestNormalizeRecordVolatileNotifications(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	makeRec := func(anomalyID int64, firstNumber, secondNumber int64, anomalyFirst bool, after int64) Record {
		anomaly := fmt.Sprintf(`{"id":%d,"since":"%s","kind":"issue-left-open","text":"Unit 1 is open","item":{"id":1}}`, anomalyID, at(0))
		reconcile := `{"anomalies":[` + anomaly + `]}`
		anomalyNotice := fmt.Sprintf(`{"number":%d,"at":"%s","event":"anomaly","text":"%d  Unit 1 is open","anomalies":[%d],"recipients":["architect-a"]}`,
			firstNumber, at(time.Second), anomalyID, anomalyID)
		endedNotice := fmt.Sprintf(`{"number":%d,"at":"%s","event":"unit-ended","text":"Unit 1 ended","item":{"id":1,"issue":"acme/demo#1"},"recipients":["architect-a"]}`,
			secondNumber, at(2*time.Second))
		var notices string
		if anomalyFirst {
			notices = anomalyNotice + "," + endedNotice
		} else {
			notices = endedNotice + "," + anomalyNotice
		}
		page := `{"notifications":[` + notices + `],"last":` + strconv.FormatInt(max(firstNumber, secondNumber), 10) + `}`
		empty := `{"notifications":[]}`
		return Record{Actions: []Action{
			{Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true},
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(page)), OK: true},
			{
				Kind:   KindTool,
				Name:   "notify.events",
				Args:   json.RawMessage(fmt.Sprintf(`{"after":%d}`, after)),
				Result: json.RawMessage(strconv.Quote(empty)),
				OK:     true,
			},
		}}
	}
	gotA := normalizeRecord(makeRec(7, 8, 9, true, 9), NormalizeInfo{})
	gotB := normalizeRecord(makeRec(3, 3, 4, false, 4), NormalizeInfo{})
	firstJSON, _ := json.Marshal(gotA)
	secondJSON, _ := json.Marshal(gotB)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized volatile notifications differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var page struct {
		Notifications []struct {
			Number    int64   `json:"number"`
			Event     string  `json:"event"`
			Anomalies []int64 `json:"anomalies"`
			Text      string  `json:"text"`
		} `json:"notifications"`
	}
	var pageText string
	if err := json.Unmarshal(gotA.Actions[1].Result, &pageText); err != nil {
		t.Fatalf("decoding notify page: %v", err)
	}
	if err := json.Unmarshal([]byte(pageText), &page); err != nil {
		t.Fatalf("decoding notify page body: %v", err)
	}
	if len(page.Notifications) != 2 || page.Notifications[0].Number != 1 || page.Notifications[1].Number != 2 ||
		page.Notifications[0].Event != "anomaly" || page.Notifications[1].Event != "unit-ended" {
		t.Fatalf("normalized notifications = %+v", page.Notifications)
	}
	if len(page.Notifications[0].Anomalies) != 1 || page.Notifications[0].Anomalies[0] != 1 ||
		!strings.HasPrefix(page.Notifications[0].Text, "1  ") {
		t.Errorf("anomaly id not canonicalized: %+v", page.Notifications[0])
	}
	var args struct {
		After int64 `json:"after"`
	}
	if err := json.Unmarshal(gotA.Actions[2].Args, &args); err != nil {
		t.Fatalf("decoding after args: %v", err)
	}
	if args.After != page.Notifications[len(page.Notifications)-1].Number {
		t.Errorf("after = %d, want %d", args.After, page.Notifications[len(page.Notifications)-1].Number)
	}
}

// TestNormalizeRecordInlineGoTestDuration checks that inline go test durations
// in arguments and escaped results are canonicalized.
func TestNormalizeRecordInlineGoTestDuration(t *testing.T) {
	makeRec := func(duration string) Record {
		return Record{Actions: []Action{
			{
				Kind: KindTool,
				Name: "ledger.record",
				Args: json.RawMessage(`{"note":"Checked go test (ok  \texample.com/app\t` + duration + `); done"}`),
				OK:   true,
			},
			{
				Kind:   KindTool,
				Name:   "ledger.show",
				Result: json.RawMessage(strconv.Quote(`{"note":"(ok  \texample.com/app\t` + duration + `)"}`)),
				OK:     true,
			},
		}}
	}
	got1 := normalizeRecord(makeRec("0.007s"), NormalizeInfo{})
	got2 := normalizeRecord(makeRec("0.011s"), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got1)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized inline durations differ:\n%s\n%s", firstJSON, secondJSON)
	}
	if !strings.Contains(string(got1.Actions[0].Args), `0.000s`) {
		t.Errorf("inline duration not canonicalized: %s", got1.Actions[0].Args)
	}
	var resultText string
	if err := json.Unmarshal(got1.Actions[1].Result, &resultText); err != nil {
		t.Fatalf("decoding ledger.show result: %v", err)
	}
	if !strings.Contains(resultText, `0.000s`) {
		t.Errorf("escaped inline duration not canonicalized: %q", resultText)
	}
}

type normalizedNotifyNotice struct {
	Number          int64   `json:"number"`
	At              string  `json:"at"`
	Event           string  `json:"event"`
	Text            string  `json:"text"`
	Anomalies       []int64 `json:"anomalies"`
	ClosedAnomalies []int64 `json:"closed_anomalies"`
}

type normalizedNotifyPage struct {
	Notifications      []normalizedNotifyNotice `json:"notifications"`
	Last               *int64                   `json:"last"`
	More               *bool                    `json:"more"`
	Reset              *bool                    `json:"reset"`
	Wake               *bool                    `json:"wake"`
	ReportPeersAddress *bool                    `json:"report_peers_address"`
}

func decodeNormalizedNotifyPage(t *testing.T, action Action) normalizedNotifyPage {
	t.Helper()
	var text string
	if err := json.Unmarshal(action.Result, &text); err != nil {
		t.Fatalf("decoding notify page: %v", err)
	}
	var page normalizedNotifyPage
	if err := json.Unmarshal([]byte(text), &page); err != nil {
		t.Fatalf("decoding notify page body: %v", err)
	}
	return page
}

func normalizedNotifyNumbers(page normalizedNotifyPage) []int64 {
	numbers := make([]int64, len(page.Notifications))
	for i, notice := range page.Notifications {
		numbers[i] = notice.Number
	}
	return numbers
}

func decodeNormalizedNotifyAfter(t *testing.T, args json.RawMessage) (int64, bool) {
	t.Helper()
	if len(args) == 0 {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var object map[string]any
	if err := dec.Decode(&object); err != nil {
		t.Fatalf("decoding notify args: %v", err)
	}
	return jsonIntValue(object["after"])
}

func assertNormalizeFixedPoint(t *testing.T, rec Record) Record {
	t.Helper()
	got := normalizeRecord(rec, NormalizeInfo{})
	again := normalizeRecord(got, NormalizeInfo{})
	first, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encoding normalized record: %v", err)
	}
	second, err := json.Marshal(again)
	if err != nil {
		t.Fatalf("encoding renormalized record: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("normalization is not a fixed point:\n%s\n%s", first, second)
	}
	return got
}

// TestNormalizeRecordKeepsNotifyPolls checks that notify.events polls stay
// separate in query order, empty pages keep their envelope, and after cursors
// map to the canonical boundary across pages.
func TestNormalizeRecordKeepsNotifyPolls(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	firstPage := `{"last":5,"wake":false,"notifications":[{"at":"` + at(0) + `","event":"unit-ended","number":5,"recipients":["architect-a"],"text":"Unit 1 ended"}]}`
	empty := `{"notifications":[],"wake":false}`
	laterPage := `{"last":6,"wake":false,"notifications":[{"at":"` + at(time.Second) + `","event":"unit-started","number":6,"recipients":["architect-a"],"text":"Unit 2 started"}]}`
	rec := Record{Actions: []Action{
		{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(firstPage)), OK: true},
		{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":5}`), Result: json.RawMessage(strconv.Quote(empty)), OK: true},
		{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":5}`), Result: json.RawMessage(strconv.Quote(empty)), OK: true},
		{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":5}`), Result: json.RawMessage(strconv.Quote(laterPage)), OK: true},
	}}
	got := assertNormalizeFixedPoint(t, rec)
	if len(got.Actions) != len(rec.Actions) {
		t.Fatalf("normalized actions = %d, want %d", len(got.Actions), len(rec.Actions))
	}
	for i := range rec.Actions {
		if got.Actions[i].Kind != rec.Actions[i].Kind || got.Actions[i].Name != rec.Actions[i].Name {
			t.Errorf("action %d changed to %s %s", i, got.Actions[i].Kind, got.Actions[i].Name)
		}
	}
	first := decodeNormalizedNotifyPage(t, got.Actions[0])
	if !slices.Equal(normalizedNotifyNumbers(first), []int64{1}) || first.Last == nil || *first.Last != 1 {
		t.Errorf("first page = %+v, want numbers [1] and last 1", first)
	}
	if first.Wake == nil || *first.Wake {
		t.Errorf("first page wake = %v, want false preserved", first.Wake)
	}
	for _, index := range []int{1, 2} {
		page := decodeNormalizedNotifyPage(t, got.Actions[index])
		if len(page.Notifications) != 0 || page.Last != nil {
			t.Errorf("empty page %d = %+v, want empty notifications and no last", index, page)
		}
		if page.Wake == nil || *page.Wake {
			t.Errorf("empty page %d wake = %v, want false preserved", index, page.Wake)
		}
	}
	later := decodeNormalizedNotifyPage(t, got.Actions[3])
	if !slices.Equal(normalizedNotifyNumbers(later), []int64{2}) || later.Last == nil || *later.Last != 2 {
		t.Errorf("later page = %+v, want numbers [2] and last 2", later)
	}
	for _, index := range []int{1, 2, 3} {
		after, ok := decodeNormalizedNotifyAfter(t, got.Actions[index].Args)
		if !ok || after != 1 {
			t.Errorf("action %d after = %d (present %v), want 1", index, after, ok)
		}
	}

	legacyPage := `{"last":9,"notifications":[{"at":"` + at(0) + `","event":"unit-ended","number":9,"recipients":["architect-a"],"text":"Legacy notice"}]}`
	legacy := assertNormalizeFixedPoint(t, Record{Actions: []Action{
		{Kind: KindTool, Name: "notify.list", Result: json.RawMessage(strconv.Quote(legacyPage)), OK: true},
		{Kind: KindTool, Name: "notify.list", Args: json.RawMessage(`{"after":9}`), Result: json.RawMessage(strconv.Quote(empty)), OK: true},
	}})
	legacyFirst := decodeNormalizedNotifyPage(t, legacy.Actions[0])
	if !slices.Equal(normalizedNotifyNumbers(legacyFirst), []int64{1}) || legacyFirst.Last == nil || *legacyFirst.Last != 1 {
		t.Errorf("legacy notify.list page = %+v, want numbers [1] and last 1", legacyFirst)
	}
	if after, ok := decodeNormalizedNotifyAfter(t, legacy.Actions[1].Args); !ok || after != 1 {
		t.Errorf("legacy notify.list after = %d (present %v), want 1", after, ok)
	}
}

// TestNormalizeRecordClosedAnomalyProjectionStable checks that a notification
// keeps its canonical number and after mapping when closed_anomalies appears
// in a later read of the same anomaly notification.
func TestNormalizeRecordClosedAnomalyProjectionStable(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	reconcile := `{"anomalies":[{"id":7,"since":"` + at(0) + `","kind":"issue-left-open","text":"Unit 1 is open","item":{"id":1}}]}`
	firstPage := `{"last":10,"wake":false,"notifications":[{"number":10,"at":"` + at(0) + `","event":"anomaly","project":"acme/demo","text":"7  Unit 1 is open","anomalies":[7],"recipients":["architect-a"]}]}`
	secondPage := `{"last":11,"wake":false,"notifications":[{"number":10,"at":"` + at(0) + `","event":"anomaly","project":"acme/demo","text":"7  Unit 1 is open","anomalies":[7],"closed_anomalies":[7],"recipients":["architect-a"]},{"number":11,"at":"` + at(time.Second) + `","event":"unit-ended","project":"acme/demo","text":"Unit 1 ended","recipients":["architect-a"]}]}`
	rec := Record{Actions: []Action{
		{Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true},
		{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(firstPage)), OK: true},
		{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":10}`), Result: json.RawMessage(strconv.Quote(secondPage)), OK: true},
	}}
	got := assertNormalizeFixedPoint(t, rec)
	first := decodeNormalizedNotifyPage(t, got.Actions[1])
	if !slices.Equal(normalizedNotifyNumbers(first), []int64{1}) || first.Last == nil || *first.Last != 1 {
		t.Errorf("first page = %+v, want numbers [1] and last 1", first)
	}
	if len(first.Notifications) != 1 || !slices.Equal(first.Notifications[0].Anomalies, []int64{1}) ||
		!strings.HasPrefix(first.Notifications[0].Text, "1  ") {
		t.Errorf("first anomaly notice not canonicalized: %+v", first.Notifications)
	}
	second := decodeNormalizedNotifyPage(t, got.Actions[2])
	if !slices.Equal(normalizedNotifyNumbers(second), []int64{1, 2}) || second.Last == nil || *second.Last != 2 {
		t.Errorf("second page = %+v, want numbers [1 2] and last 2", second)
	}
	if len(second.Notifications) != 2 || !slices.Equal(second.Notifications[0].ClosedAnomalies, []int64{1}) ||
		!slices.Equal(second.Notifications[0].Anomalies, []int64{1}) {
		t.Errorf("projected closed anomalies = %+v, want canonical [1]", second.Notifications)
	}
	if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[2].Args); !ok || after != 1 {
		t.Errorf("after = %d (present %v), want 1", after, ok)
	}
}

// TestNormalizeRecordNotifyPagesPaginationCoherent checks that multi-page
// notification renumbering stays monotonic across pages so after cursors, page
// contents and last remain consistent and normalization is a fixed point.
func TestNormalizeRecordNotifyPagesPaginationCoherent(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	makeNotice := func(number int64, event, text string, offset time.Duration) string {
		return fmt.Sprintf(`{"number":%d,"at":%q,"event":%q,"project":"acme/demo","text":%q,"recipients":["engineer-1"]}`, number, at(offset), event, text)
	}
	makePage := func(notices []string, last int64) string {
		return `{"last":` + strconv.FormatInt(last, 10) + `,"notifications":[` + strings.Join(notices, ",") + `]}`
	}
	reverse := func(in []string) []string {
		out := make([]string, len(in))
		for i := range in {
			out[i] = in[len(in)-1-i]
		}
		return out
	}
	makeRec := func(first, second, third, fourth, after int64, reversePages bool) Record {
		page1 := []string{
			makeNotice(first, "dependency-unmet", "Unit 2 start is unmet", time.Second),
			makeNotice(second, "dependency-unmet", "Unit 2 boarding is unmet", time.Second),
		}
		page2 := []string{
			makeNotice(third, "dependency-met", "Unit 2 start is met", 2*time.Second),
			makeNotice(fourth, "target-changed-externally", "Target main changed", 3*time.Second),
		}
		if reversePages {
			page1 = reverse(page1)
			page2 = reverse(page2)
		}
		return Record{Actions: []Action{
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(makePage(page1, second))), OK: true},
			{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(fmt.Sprintf(`{"after":%d}`, after)), Result: json.RawMessage(strconv.Quote(makePage(page2, fourth))), OK: true},
		}}
	}

	t.Run("shifted and unordered pages", func(t *testing.T) {
		gotA := assertNormalizeFixedPoint(t, makeRec(20, 22, 25, 26, 22, false))
		gotB := normalizeRecord(makeRec(5, 7, 10, 11, 7, false), NormalizeInfo{})
		gotC := normalizeRecord(makeRec(20, 22, 25, 26, 22, true), NormalizeInfo{})
		firstJSON, _ := json.Marshal(gotA)
		for name, got := range map[string]Record{"B": gotB, "C": gotC} {
			otherJSON, _ := json.Marshal(got)
			if !bytes.Equal(firstJSON, otherJSON) {
				t.Fatalf("normalized multi-page record %s differs:\n%s\n%s", name, firstJSON, otherJSON)
			}
		}
		first := decodeNormalizedNotifyPage(t, gotA.Actions[0])
		if !slices.Equal(normalizedNotifyNumbers(first), []int64{1, 2}) || first.Last == nil || *first.Last != 2 {
			t.Errorf("first page = %+v, want numbers [1 2] and last 2", first)
		}
		second := decodeNormalizedNotifyPage(t, gotA.Actions[1])
		if !slices.Equal(normalizedNotifyNumbers(second), []int64{3, 4}) || second.Last == nil || *second.Last != 4 {
			t.Errorf("second page = %+v, want numbers [3 4] and last 4", second)
		}
		if after, ok := decodeNormalizedNotifyAfter(t, gotA.Actions[1].Args); !ok || after != 2 {
			t.Errorf("after = %d (present %v), want 2", after, ok)
		}
	})

	t.Run("reset after above all", func(t *testing.T) {
		firstPage := makePage([]string{
			makeNotice(20, "dependency-unmet", "Unit 2 start is unmet", time.Second),
			makeNotice(22, "dependency-unmet", "Unit 2 boarding is unmet", time.Second),
		}, 22)
		allPage := makePage([]string{
			makeNotice(26, "target-changed-externally", "Target main changed", 3*time.Second),
			makeNotice(20, "dependency-unmet", "Unit 2 start is unmet", time.Second),
			makeNotice(25, "dependency-met", "Unit 2 start is met", 2*time.Second),
			makeNotice(22, "dependency-unmet", "Unit 2 boarding is unmet", time.Second),
		}, 26)
		rec := Record{Actions: []Action{
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(firstPage)), OK: true},
			{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":100}`), Result: json.RawMessage(strconv.Quote(allPage)), OK: true},
		}}
		got := assertNormalizeFixedPoint(t, rec)
		first := decodeNormalizedNotifyPage(t, got.Actions[0])
		if !slices.Equal(normalizedNotifyNumbers(first), []int64{1, 2}) || first.Last == nil || *first.Last != 2 {
			t.Errorf("first page = %+v, want numbers [1 2] and last 2", first)
		}
		all := decodeNormalizedNotifyPage(t, got.Actions[1])
		if !slices.Equal(normalizedNotifyNumbers(all), []int64{1, 2, 3, 4}) || all.Last == nil || *all.Last != 4 {
			t.Errorf("reset page = %+v, want numbers [1 2 3 4] and last 4", all)
		}
		if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[1].Args); !ok || after != 5 {
			t.Errorf("reset after = %d (present %v), want max+1 5", after, ok)
		}
	})

	t.Run("empty page after highest", func(t *testing.T) {
		firstPage := makePage([]string{
			makeNotice(20, "dependency-unmet", "Unit 2 start is unmet", time.Second),
			makeNotice(22, "dependency-unmet", "Unit 2 boarding is unmet", time.Second),
		}, 22)
		rec := Record{Actions: []Action{
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(firstPage)), OK: true},
			{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":22}`), Result: json.RawMessage(strconv.Quote(`{"notifications":[]}`)), OK: true},
		}}
		got := assertNormalizeFixedPoint(t, rec)
		empty := decodeNormalizedNotifyPage(t, got.Actions[1])
		if len(empty.Notifications) != 0 || empty.Last != nil {
			t.Errorf("empty page = %+v, want no notifications and no last", empty)
		}
		if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[1].Args); !ok || after != 2 {
			t.Errorf("empty after = %d (present %v), want max 2", after, ok)
		}
	})

	t.Run("empty page above observed max", func(t *testing.T) {
		firstPage := makePage([]string{
			makeNotice(20, "dependency-unmet", "Unit 2 start is unmet", time.Second),
			makeNotice(22, "dependency-unmet", "Unit 2 boarding is unmet", time.Second),
		}, 22)
		rec := Record{Actions: []Action{
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(firstPage)), OK: true},
			{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":99}`), Result: json.RawMessage(strconv.Quote(`{"notifications":[]}`)), OK: true},
		}}
		got := assertNormalizeFixedPoint(t, rec)
		if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[1].Args); !ok || after != 2 {
			t.Errorf("empty after above observed max = %d (present %v), want max 2", after, ok)
		}
	})
}

// TestNormalizeRecordNotifyDuplicateContentDistinct checks that same-content
// notifications issued at different numbers or times keep distinct canonical
// numbers and ascending order.
func TestNormalizeRecordNotifyDuplicateContentDistinct(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).Format(time.RFC3339Nano) }
	notice := func(number int64, offset time.Duration) string {
		return fmt.Sprintf(`{"number":%d,"at":%q,"event":"dependency-met","project":"acme/demo","text":"Unit 2 start is met","recipients":["architect-a"]}`, number, at(offset))
	}
	makeRec := func(first, second, third int64) Record {
		page1 := `{"last":` + strconv.FormatInt(third, 10) + `,"notifications":[` +
			notice(first, time.Second) + `,` +
			notice(second, time.Second) + `,` +
			notice(third, 2*time.Second) + `,` +
			notice(third, 22*time.Second) + `]}`
		page2 := `{"last":` + strconv.FormatInt(third, 10) + `,"notifications":[` +
			notice(third, 2*time.Second) + `,` +
			notice(third, 22*time.Second) + `]}`
		return Record{Actions: []Action{
			{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(page1)), OK: true},
			{Kind: KindTool, Name: "notify.events", Args: json.RawMessage(fmt.Sprintf(`{"after":%d}`, second)), Result: json.RawMessage(strconv.Quote(page2)), OK: true},
		}}
	}
	got := assertNormalizeFixedPoint(t, makeRec(10, 11, 12))
	gotOther := normalizeRecord(makeRec(1, 2, 3), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got)
	secondJSON, _ := json.Marshal(gotOther)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("duplicate-content normalization depends on service offsets:\n%s\n%s", firstJSON, secondJSON)
	}
	first := decodeNormalizedNotifyPage(t, got.Actions[0])
	if !slices.Equal(normalizedNotifyNumbers(first), []int64{1, 2, 3, 4}) || first.Last == nil || *first.Last != 4 {
		t.Fatalf("duplicate-content page = %+v, want numbers [1 2 3 4] and last 4", first)
	}
	for _, notice := range first.Notifications {
		if notice.Text != "Unit 2 start is met" {
			t.Errorf("duplicate content text changed: %+v", notice)
		}
	}
	if first.Notifications[2].At == first.Notifications[3].At {
		t.Errorf("same-content notifications at different times collapsed: %+v", first.Notifications)
	}
	second := decodeNormalizedNotifyPage(t, got.Actions[1])
	if !slices.Equal(normalizedNotifyNumbers(second), []int64{3, 4}) || second.Last == nil || *second.Last != 4 {
		t.Errorf("second page = %+v, want numbers [3 4] and last 4", second)
	}
	if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[1].Args); !ok || after != 2 {
		t.Errorf("after = %d (present %v), want 2", after, ok)
	}
}

// TestNormalizeRecordTrainReportTiming checks that wall-clock report timings
// normalize to a fixed point and do not depend on observed durations.
func TestNormalizeRecordTrainReportTiming(t *testing.T) {
	makeRec := func(sum, p50, p90, p99 string, checksMedian, ratesMedian, jobsMedian, jobsP90 int, counts string, landedDuration int) Record {
		report := fmt.Sprintf(`{"target":"main","landed":[{"segment_id":12,"tag":"#1","base":"base-ref","head":"head-ref","state":"landed","landed_at":"2020-01-01T00:00:00Z","duration_seconds":%d}],"checks":{"runs":2,"passed":1,"failed":1,"median_run_seconds":%d},"rates":{"first_pass_numerator":1,"first_pass_denominator":2,"median_time_to_land_seconds":%d},"performance":{"histograms":[{"name":"devflow_failure_wait_seconds","labels":{"action":"retry"},"bounds":[1,5],"counts":%s,"count":3,"sum_seconds":%s,"p50_seconds":%s,"p90_seconds":%s,"p99_seconds":%s}],"jobs":[{"name":"test","runs":2,"passed":1,"failed":1,"median_seconds":%d,"p90_seconds":%d}]}}`, landedDuration, checksMedian, ratesMedian, counts, sum, p50, p90, p99, jobsMedian, jobsP90)
		return Record{Actions: []Action{{
			Kind: KindTrain, Name: "train.report", Result: json.RawMessage(report), OK: true,
		}}}
	}
	gotA := assertNormalizeFixedPoint(t, makeRec("0.023462036", "2.5", "4.5", "4.95", 1, 2, 3, 4, "[0,1,1]", 42))
	gotB := assertNormalizeFixedPoint(t, makeRec("5.127788358", "10", "14", "14.9", 7, 8, 9, 10, "[2,0,3]", 7))
	firstJSON, _ := json.Marshal(gotA)
	secondJSON, _ := json.Marshal(gotB)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized train.report timing differs:\n%s\n%s", firstJSON, secondJSON)
	}
	var report struct {
		Target string `json:"target"`
		Landed []struct {
			SegmentID       int64   `json:"segment_id"`
			Tag             string  `json:"tag"`
			Base            string  `json:"base"`
			Head            string  `json:"head"`
			State           string  `json:"state"`
			LandedAt        string  `json:"landed_at"`
			DurationSeconds float64 `json:"duration_seconds"`
		} `json:"landed"`
		Checks struct {
			Runs             int     `json:"runs"`
			Passed           int     `json:"passed"`
			Failed           int     `json:"failed"`
			MedianRunSeconds float64 `json:"median_run_seconds"`
		} `json:"checks"`
		Rates struct {
			FirstPassNumerator      int     `json:"first_pass_numerator"`
			FirstPassDenominator    int     `json:"first_pass_denominator"`
			MedianTimeToLandSeconds float64 `json:"median_time_to_land_seconds"`
		} `json:"rates"`
		Performance struct {
			Histograms []struct {
				Name       string            `json:"name"`
				Labels     map[string]string `json:"labels"`
				Bounds     []float64         `json:"bounds"`
				Counts     []float64         `json:"counts"`
				Count      int               `json:"count"`
				SumSeconds float64           `json:"sum_seconds"`
				P50Seconds float64           `json:"p50_seconds"`
				P90Seconds float64           `json:"p90_seconds"`
				P99Seconds float64           `json:"p99_seconds"`
			} `json:"histograms"`
			Jobs []struct {
				Name          string  `json:"name"`
				Runs          int     `json:"runs"`
				Passed        int     `json:"passed"`
				Failed        int     `json:"failed"`
				MedianSeconds float64 `json:"median_seconds"`
				P90Seconds    float64 `json:"p90_seconds"`
			} `json:"jobs"`
		} `json:"performance"`
	}
	if err := json.Unmarshal(gotA.Actions[0].Result, &report); err != nil {
		t.Fatalf("decoding normalized train.report: %v", err)
	}
	if report.Target != "main" || len(report.Landed) != 1 || report.Landed[0].SegmentID != 12 ||
		report.Landed[0].Tag != "#1" || report.Landed[0].Base != "base-ref" || report.Landed[0].Head != "head-ref" ||
		report.Landed[0].State != "landed" || report.Landed[0].LandedAt != "2020-01-01T00:00:00Z" ||
		report.Landed[0].DurationSeconds != 0 {
		t.Errorf("normalized landed = %+v", report.Landed)
	}
	if report.Checks.Runs != 2 || report.Checks.Passed != 1 || report.Checks.Failed != 1 || report.Checks.MedianRunSeconds != 0 {
		t.Errorf("normalized checks = %+v", report.Checks)
	}
	if report.Rates.FirstPassNumerator != 1 || report.Rates.FirstPassDenominator != 2 || report.Rates.MedianTimeToLandSeconds != 0 {
		t.Errorf("normalized rates = %+v", report.Rates)
	}
	if len(report.Performance.Histograms) != 1 {
		t.Fatalf("normalized histograms = %+v", report.Performance.Histograms)
	}
	histogram := report.Performance.Histograms[0]
	if histogram.Name != "devflow_failure_wait_seconds" || histogram.Labels["action"] != "retry" ||
		!slices.Equal(histogram.Bounds, []float64{1, 5}) || histogram.Count != 3 ||
		!slices.Equal(histogram.Counts, []float64{0, 0, 0}) ||
		histogram.SumSeconds != 0 || histogram.P50Seconds != 0 || histogram.P90Seconds != 0 || histogram.P99Seconds != 0 {
		t.Errorf("normalized histogram = %+v", histogram)
	}
	if len(report.Performance.Jobs) != 1 {
		t.Fatalf("normalized jobs = %+v", report.Performance.Jobs)
	}
	job := report.Performance.Jobs[0]
	if job.Name != "test" || job.Runs != 2 || job.Passed != 1 || job.Failed != 1 ||
		job.MedianSeconds != 0 || job.P90Seconds != 0 {
		t.Errorf("normalized job = %+v", job)
	}
}

// TestNormalizeRecordTrainReportJobsSortedByName checks that zeroed report
// jobs are re-sorted by name so reports recorded at different machine speeds,
// where the service ordered jobs by median seconds, normalize identically.
func TestNormalizeRecordTrainReportJobsSortedByName(t *testing.T) {
	makeRec := func(firstMedian, secondMedian int) Record {
		report := fmt.Sprintf(`{"target":"main","checks":{"runs":2,"passed":2,"failed":0,"median_run_seconds":1},"performance":{"histograms":[],"jobs":[{"name":"alpha","runs":2,"passed":2,"failed":0,"median_seconds":%d,"p90_seconds":%d},{"name":"beta","runs":3,"passed":2,"failed":1,"median_seconds":%d,"p90_seconds":%d}]}}`,
			firstMedian, firstMedian+1, secondMedian, secondMedian+1)
		return Record{Actions: []Action{{
			Kind: KindTrain, Name: "train.report", Result: json.RawMessage(report), OK: true,
		}}}
	}
	fast := assertNormalizeFixedPoint(t, makeRec(2, 1))
	slow := assertNormalizeFixedPoint(t, makeRec(1, 2))
	firstJSON, _ := json.Marshal(fast)
	secondJSON, _ := json.Marshal(slow)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized report job order depends on record speed:\n%s\n%s", firstJSON, secondJSON)
	}
	var report struct {
		Performance struct {
			Jobs []struct {
				Name          string  `json:"name"`
				Runs          int     `json:"runs"`
				Passed        int     `json:"passed"`
				Failed        int     `json:"failed"`
				MedianSeconds float64 `json:"median_seconds"`
				P90Seconds    float64 `json:"p90_seconds"`
			} `json:"jobs"`
		} `json:"performance"`
	}
	if err := json.Unmarshal(fast.Actions[0].Result, &report); err != nil {
		t.Fatalf("decoding normalized jobs: %v", err)
	}
	if len(report.Performance.Jobs) != 2 {
		t.Fatalf("normalized jobs = %+v, want 2 jobs", report.Performance.Jobs)
	}
	alpha, beta := report.Performance.Jobs[0], report.Performance.Jobs[1]
	if alpha.Name != "alpha" || beta.Name != "beta" {
		t.Fatalf("job order = [%s %s], want [alpha beta]", alpha.Name, beta.Name)
	}
	if alpha.Runs != 2 || alpha.Passed != 2 || alpha.Failed != 0 || beta.Runs != 3 || beta.Passed != 2 || beta.Failed != 1 {
		t.Errorf("job fields changed: alpha=%+v beta=%+v", alpha, beta)
	}
	if alpha.MedianSeconds != 0 || alpha.P90Seconds != 0 || beta.MedianSeconds != 0 || beta.P90Seconds != 0 {
		t.Errorf("job timings not zeroed: alpha=%+v beta=%+v", alpha, beta)
	}
}

// TestNormalizeRecordPreservesTrainStatusAndSegmentFields checks that
// normalization does not erase, zero or synthesize train.status and
// train.segment contract fields. The existing record time mapping still
// applies: timestamps already matching their canonical positions stay
// byte-identical, while unaligned timestamps map to canonical times in sorted
// order without collapsing distinct values.
func TestNormalizeRecordPreservesTrainStatusAndSegmentFields(t *testing.T) {
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	marshal := func(value any) json.RawMessage {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encoding result: %v", err)
		}
		return json.RawMessage(data)
	}
	statusRaw := marshal(map[string]any{
		"broken":      nil,
		"next_base":   "base-ref",
		"observed_at": "2020-01-01T00:00:02Z",
		"paused":      false,
		"resources": map[string]any{"hosted": map[string]any{
			"available":           json.Number("3"),
			"in_progress":         json.Number("1"),
			"max_concurrent_jobs": json.Number("4"),
			"pending":             json.Number("2"),
		}},
		"segments": []any{map[string]any{
			"accepted_at":    "2020-01-01T00:00:01Z",
			"base":           "base-ref",
			"blocked_by":     "waiting_for_check",
			"blocked_detail": "required checks pending",
			"branch":         "train/main/demo",
			"check_pr":       nil,
			"failure":        nil,
			"head":           "head-ref",
			"kind":           "segment",
			"requested_by":   "engineer-1",
			"segment_id":     json.Number("7"),
			"state":          "checking",
			"tag":            "#1",
		}},
		"target":      "main",
		"target_head": "head-ref",
	})
	segmentRaw := marshal(map[string]any{
		"accepted_at": "2020-01-01T00:00:01Z",
		"base":        "base-ref",
		"branch":      "train/main/demo",
		"head":        "head-ref",
		"landed_at":   "2020-01-01T00:00:03Z",
		"segment_id":  json.Number("7"),
		"state":       "landed",
		"target":      "main",
	})
	rec := Record{Actions: []Action{
		{Start: base, End: base, Kind: KindTrain, Name: "train.status", Result: statusRaw, OK: true},
		{Start: base, End: base, Kind: KindTrain, Name: "train.segment", Result: segmentRaw, OK: true},
	}}
	got := assertNormalizeFixedPoint(t, rec)
	if !bytes.Equal(got.Actions[0].Result, statusRaw) {
		t.Errorf("train.status changed:\ngot:  %s\nwant: %s", got.Actions[0].Result, statusRaw)
	}
	if !bytes.Equal(got.Actions[1].Result, segmentRaw) {
		t.Errorf("train.segment changed:\ngot:  %s\nwant: %s", got.Actions[1].Result, segmentRaw)
	}
	status, ok := decodeRawResultObject(got.Actions[0].Result)
	if !ok {
		t.Fatalf("decoding normalized train.status: %s", got.Actions[0].Result)
	}
	hosted := status["resources"].(map[string]any)["hosted"].(map[string]any)
	if pending, _ := jsonIntValue(hosted["pending"]); pending != 2 {
		t.Errorf("hosted pending = %v, want 2", hosted["pending"])
	}
	if inProgress, _ := jsonIntValue(hosted["in_progress"]); inProgress != 1 {
		t.Errorf("hosted in_progress = %v, want 1", hosted["in_progress"])
	}
	segments := status["segments"].([]any)
	if detail := jsonStringValue(segments[0].(map[string]any)["blocked_detail"]); detail != "required checks pending" {
		t.Errorf("blocked_detail = %q, want preserved", detail)
	}
	segment, ok := decodeRawResultObject(got.Actions[1].Result)
	if !ok {
		t.Fatalf("decoding normalized train.segment: %s", got.Actions[1].Result)
	}
	if landedAt := jsonStringValue(segment["landed_at"]); landedAt != "2020-01-01T00:00:03Z" {
		t.Errorf("landed_at = %q, want preserved", landedAt)
	}

	unalignedBase := time.Date(2031, 7, 8, 9, 10, 11, 0, time.UTC)
	unalignedStatusRaw := marshal(map[string]any{
		"broken":      nil,
		"next_base":   "base-ref",
		"observed_at": "2031-07-08T09:10:16Z",
		"paused":      false,
		"resources": map[string]any{"hosted": map[string]any{
			"available":           json.Number("3"),
			"in_progress":         json.Number("1"),
			"max_concurrent_jobs": json.Number("4"),
			"pending":             json.Number("2"),
		}},
		"segments": []any{map[string]any{
			"accepted_at":    "2031-07-08T09:10:13Z",
			"base":           "base-ref",
			"blocked_by":     "waiting_for_check",
			"blocked_detail": "required checks pending",
			"branch":         "train/main/demo",
			"check_pr":       nil,
			"failure":        nil,
			"head":           "head-ref",
			"kind":           "segment",
			"requested_by":   "engineer-1",
			"segment_id":     json.Number("7"),
			"state":          "checking",
			"tag":            "#1",
		}},
		"target":      "main",
		"target_head": "head-ref",
	})
	unalignedSegmentRaw := marshal(map[string]any{
		"accepted_at": "2031-07-08T09:10:13Z",
		"base":        "base-ref",
		"branch":      "train/main/demo",
		"head":        "head-ref",
		"landed_at":   "2031-07-08T09:10:21Z",
		"segment_id":  json.Number("7"),
		"state":       "landed",
		"target":      "main",
	})
	unalignedRec := Record{Actions: []Action{
		{Start: unalignedBase, End: unalignedBase.Add(20 * time.Second), Kind: KindTrain, Name: "train.status", Result: unalignedStatusRaw, OK: true},
		{Start: unalignedBase, End: unalignedBase.Add(20 * time.Second), Kind: KindTrain, Name: "train.segment", Result: unalignedSegmentRaw, OK: true},
	}}
	unaligned := assertNormalizeFixedPoint(t, unalignedRec)
	unalignedStatus, ok := decodeRawResultObject(unaligned.Actions[0].Result)
	if !ok {
		t.Fatalf("decoding normalized unaligned train.status: %s", unaligned.Actions[0].Result)
	}
	if observed := jsonStringValue(unalignedStatus["observed_at"]); observed != "2020-01-01T00:00:02Z" {
		t.Errorf("unaligned observed_at = %q, want canonical mapped time", observed)
	}
	unalignedHosted := unalignedStatus["resources"].(map[string]any)["hosted"].(map[string]any)
	if pending, _ := jsonIntValue(unalignedHosted["pending"]); pending != 2 {
		t.Errorf("unaligned hosted pending = %v, want 2", unalignedHosted["pending"])
	}
	unalignedSegments := unalignedStatus["segments"].([]any)
	if detail := jsonStringValue(unalignedSegments[0].(map[string]any)["blocked_detail"]); detail != "required checks pending" {
		t.Errorf("unaligned blocked_detail = %q, want preserved", detail)
	}
	if accepted := jsonStringValue(unalignedSegments[0].(map[string]any)["accepted_at"]); accepted != "2020-01-01T00:00:01Z" {
		t.Errorf("unaligned accepted_at = %q, want canonical mapped time", accepted)
	}
	unalignedSegment, ok := decodeRawResultObject(unaligned.Actions[1].Result)
	if !ok {
		t.Fatalf("decoding normalized unaligned train.segment: %s", unaligned.Actions[1].Result)
	}
	if landedAt := jsonStringValue(unalignedSegment["landed_at"]); landedAt != "2020-01-01T00:00:03Z" {
		t.Errorf("unaligned landed_at = %q, want canonical mapped time", landedAt)
	}
}

// TestNormalizeRecordNotifyWholeSecondTimesPreserved checks that distinct
// whole-second notification timestamps and same-content duplicates on
// multi-notification pages remain distinct with sub-second action boundaries,
// without anchoring them to an action time, and that normalization is
// idempotent.
func TestNormalizeRecordNotifyWholeSecondTimesPreserved(t *testing.T) {
	base := time.Date(2026, 12, 24, 18, 42, 0, 0, time.UTC)
	at := func(offset time.Duration) string { return base.Add(offset).UTC().Format(time.RFC3339Nano) }
	notice := func(number int64, offset time.Duration, event, text string) string {
		return fmt.Sprintf(`{"number":%d,"at":%q,"event":%q,"project":"acme/demo","text":%q,"recipients":["engineer-1"]}`, number, at(offset), event, text)
	}
	page1 := `{"last":12,"wake":false,"notifications":[` + strings.Join([]string{
		notice(10, time.Second, "dependency-met", "Unit 2 start is met"),
		notice(11, 2*time.Second, "dependency-met", "Unit 2 start is met"),
		notice(12, 1500*time.Millisecond, "dependency-met", "Unit 2 start is met"),
		notice(11, 3*time.Second, "dependency-met", "Unit 2 start is met"),
	}, ",") + `]}`
	page2 := `{"last":13,"wake":false,"notifications":[` + strings.Join([]string{
		notice(12, 1500*time.Millisecond, "dependency-met", "Unit 2 start is met"),
		notice(13, 2*time.Second, "unit-started", "Unit 2 started"),
	}, ",") + `]}`
	rec := Record{Actions: []Action{
		{
			Start: base.Add(100 * time.Millisecond), End: base.Add(900 * time.Millisecond),
			Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(page1)), OK: true,
		},
		{
			Start: base.Add(1100 * time.Millisecond), End: base.Add(1900 * time.Millisecond),
			Kind: KindTool, Name: "notify.events", Args: json.RawMessage(`{"after":12}`),
			Result: json.RawMessage(strconv.Quote(page2)), OK: true,
		},
	}}
	got := assertNormalizeFixedPoint(t, rec)
	first := decodeNormalizedNotifyPage(t, got.Actions[0])
	if !slices.Equal(normalizedNotifyNumbers(first), []int64{1, 2, 3, 4}) || first.Last == nil || *first.Last != 4 {
		t.Fatalf("first page = %+v, want numbers [1 2 3 4] and last 4", first)
	}
	second := decodeNormalizedNotifyPage(t, got.Actions[1])
	if !slices.Equal(normalizedNotifyNumbers(second), []int64{4, 5}) || second.Last == nil || *second.Last != 5 {
		t.Fatalf("second page = %+v, want numbers [4 5] and last 5", second)
	}
	distinctTimes := map[string]bool{}
	for _, item := range first.Notifications {
		if item.Event != "dependency-met" || item.Text != "Unit 2 start is met" {
			t.Errorf("same-content notification changed: %+v", item)
		}
		distinctTimes[item.At] = true
	}
	if len(distinctTimes) != 4 {
		t.Errorf("same-content whole-second notifications collapsed timestamps: %+v", first.Notifications)
	}
	// Whole-second 1s maps after the two action boundaries, while 1.5s, 2s
	// and 3s map to later distinct canonical seconds.
	wantAt := []string{"2020-01-01T00:00:02Z", "2020-01-01T00:00:06Z", "2020-01-01T00:00:07Z", "2020-01-01T00:00:04Z"}
	for i, want := range wantAt {
		if got := first.Notifications[i].At; got != want {
			t.Errorf("notification %d at = %q, want %q", i, got, want)
		}
	}
	if got := second.Notifications[0].At; got != first.Notifications[3].At {
		t.Errorf("repeated notification at = %q, want same time as first page %q", got, first.Notifications[3].At)
	}
	if got := second.Notifications[1].At; got != first.Notifications[1].At {
		t.Errorf("new notification at 2s = %q, want same timestamp as existing content %q", got, first.Notifications[1].At)
	}
	if after, ok := decodeNormalizedNotifyAfter(t, got.Actions[1].Args); !ok || after != 4 {
		t.Errorf("after = %d (present %v), want 4", after, ok)
	}
}

// TestNormalizeRecordBackgroundAgentEnd checks that background agent end times
// keep their position among surrounding actions.
func TestNormalizeRecordBackgroundAgentEnd(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	makeRec := func(agentEnd, afterEnd time.Duration) Record {
		return Record{Actions: []Action{
			{
				Start:  base,
				End:    base.Add(agentEnd),
				Kind:   KindTool,
				Name:   "Agent",
				Args:   json.RawMessage(`{"run_in_background":true}`),
				Result: json.RawMessage(strconv.Quote("<task-notification>done</task-notification>")),
				OK:     true,
			},
			{
				Start: base.Add(500 * time.Millisecond), End: base.Add(500 * time.Millisecond),
				Kind: KindText, Name: "assistant", Result: json.RawMessage(strconv.Quote("before notification")), OK: true,
			},
			{
				Start: base.Add(afterEnd), End: base.Add(afterEnd),
				Kind: KindText, Name: "assistant", Result: json.RawMessage(strconv.Quote("after notification")), OK: true,
			},
		}}
	}
	got := normalizeRecord(makeRec(30*time.Second, 35*time.Second), NormalizeInfo{})
	agent, before, after := got.Actions[0], got.Actions[1], got.Actions[2]
	if agent.End.IsZero() {
		t.Fatalf("background agent end is zero")
	}
	if evalsBefore(agent, before) {
		t.Errorf("text before the notification was judged after the background agent: agent end=%s text start=%s",
			agent.End.Format(time.RFC3339Nano), before.Start.Format(time.RFC3339Nano))
	}
	if !evalsBefore(agent, after) {
		t.Errorf("text after the notification was not judged after the background agent: agent end=%s text start=%s",
			agent.End.Format(time.RFC3339Nano), after.Start.Format(time.RFC3339Nano))
	}
	if !before.Start.Before(agent.End) || !agent.End.Before(after.Start) {
		t.Errorf("background agent end did not stay between surrounding actions: before=%s end=%s after=%s",
			before.Start.Format(time.RFC3339Nano), agent.End.Format(time.RFC3339Nano), after.Start.Format(time.RFC3339Nano))
	}

	got2 := normalizeRecord(makeRec(40*time.Second, 45*time.Second), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized background agent ends differ for the same order:\n%s\n%s", firstJSON, secondJSON)
	}
}

// TestNormalizeRecordSplitsAnomalyNotifications checks that anomaly
// notifications are split per anomaly with canonical ids, items and recipients.
func TestNormalizeRecordSplitsAnomalyNotifications(t *testing.T) {
	reconcile := `{"anomalies":[` +
		`{"id":6,"kind":"ref-left-behind","item":{"id":2,"issue":"acme/demo#2","kind":"unit","title":"Unit two","status":"Withdrawn"},"text":"Unit 2 open","recipients":["engineer-1"]},` +
		`{"id":5,"kind":"issue-left-open","item":{"id":1,"issue":"acme/demo#1","kind":"unit","title":"Unit one","status":"Landed"},"text":"Unit 1 open","recipients":["architect-a","engineer-1"]}]}`
	notify := `{"notifications":[{"number":1,"at":"2026-05-06T07:08:09Z","event":"anomaly","item":null,` +
		`"project":"acme/demo","text":"5  Unit 1 open\n6  Unit 2 open","recipients":["engineer-1"],"anomalies":[6,5]}]}`
	rec := Record{Actions: []Action{
		{Kind: KindTool, Name: "reconcile.list", Result: json.RawMessage(strconv.Quote(reconcile)), OK: true},
		{Kind: KindTool, Name: "notify.events", Result: json.RawMessage(strconv.Quote(notify)), OK: true},
	}}
	got := normalizeRecord(rec, NormalizeInfo{})
	var pageText string
	if err := json.Unmarshal(got.Actions[1].Result, &pageText); err != nil {
		t.Fatalf("decoding notify page: %v", err)
	}
	var page struct {
		Notifications []struct {
			Number     int64          `json:"number"`
			Event      string         `json:"event"`
			Text       string         `json:"text"`
			Anomalies  []int64        `json:"anomalies"`
			Item       map[string]any `json:"item"`
			Recipients []string       `json:"recipients"`
		} `json:"notifications"`
	}
	if err := json.Unmarshal([]byte(pageText), &page); err != nil {
		t.Fatalf("decoding notify page body: %v", err)
	}
	if len(page.Notifications) != 2 {
		t.Fatalf("split notifications = %d, want 2: %+v", len(page.Notifications), page.Notifications)
	}
	first, second := page.Notifications[0], page.Notifications[1]
	if first.Number != 1 || second.Number != 2 || first.Text != "1  Unit 1 open" || second.Text != "2  Unit 2 open" {
		t.Errorf("split notifications = %+v", page.Notifications)
	}
	if len(first.Anomalies) != 1 || first.Anomalies[0] != 1 || len(second.Anomalies) != 1 || second.Anomalies[0] != 2 {
		t.Errorf("split anomaly IDs = %v / %v", first.Anomalies, second.Anomalies)
	}
	if first.Item["issue"] != "acme/demo#1" || second.Item["issue"] != "acme/demo#2" {
		t.Errorf("split items = %v / %v", first.Item, second.Item)
	}
	if len(first.Recipients) != 2 || first.Recipients[0] != "architect-a" {
		t.Errorf("split recipients = %v", first.Recipients)
	}
}

// TestNormalizeRecordLedgerAnomalyOrder checks that ledger anomalies are sorted
// by canonical id.
func TestNormalizeRecordLedgerAnomalyOrder(t *testing.T) {
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	makeRec := func(zID, aID int64, ledgerFirst string) Record {
		z := fmt.Sprintf(`{"id":%d,"since":"2026-05-06T07:08:09Z","kind":"issue-left-open","text":"Z issue","item":{"id":2}}`, zID)
		a := fmt.Sprintf(`{"id":%d,"since":"2026-05-06T07:08:09Z","kind":"ref-left-behind","text":"A issue","item":{"id":1}}`, aID)
		ledgerOrder := z + "," + a
		if ledgerFirst == "a" {
			ledgerOrder = a + "," + z
		}
		return Record{
			Actions: []Action{{
				Start: base, End: base, Kind: KindTool, Name: "reconcile.list",
				Result: json.RawMessage(strconv.Quote(`{"anomalies":[` + z + `,` + a + `]}`)), OK: true,
			}},
			Ledger: json.RawMessage(`{"anomalies":[` + ledgerOrder + `]}`),
		}
	}
	got1 := normalizeRecord(makeRec(1, 2, "z"), NormalizeInfo{})
	got2 := normalizeRecord(makeRec(2, 1, "a"), NormalizeInfo{})
	firstJSON, _ := json.Marshal(got1)
	secondJSON, _ := json.Marshal(got2)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized records with swapped anomaly ids differ:\n%s\n%s", firstJSON, secondJSON)
	}
	var ledger struct {
		Anomalies []struct {
			ID   int64  `json:"id"`
			Text string `json:"text"`
		} `json:"anomalies"`
	}
	if err := json.Unmarshal(got1.Ledger, &ledger); err != nil {
		t.Fatalf("decoding normalized ledger: %v", err)
	}
	if len(ledger.Anomalies) != 2 || ledger.Anomalies[0].ID != 1 || ledger.Anomalies[0].Text != "A issue" ||
		ledger.Anomalies[1].ID != 2 || ledger.Anomalies[1].Text != "Z issue" {
		t.Errorf("ledger anomalies = %+v, want canonical id order [A issue, Z issue]", ledger.Anomalies)
	}
}

// TestReportCommandMissingMeta checks that report marks a run missing meta as
// invalid and inconclusive with the recorded reasons.
func TestReportCommandMissingMeta(t *testing.T) {
	registerScenarioForTest(t, Scenario{
		Name: "unit-report-missing-meta",
		Role: RoleEngineer,
		Checks: []Check{{
			Req:    "REQ-unit-001",
			Text:   "unit report check",
			Always: true,
			Eval:   func(Record) error { return nil },
		}},
	})
	dir := t.TempDir()
	runDir := filepath.Join(dir, "unit-report-missing-meta-0001")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "runner.log"), []byte("harness crashed before meta.json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"report", dir}, &stdout, &stderr); code != exitInconclusive {
		t.Fatalf("evals report without meta.json exit = %d, want %d; stderr %s; stdout %s",
			code, exitInconclusive, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "unit-report-missing-meta") || !strings.Contains(stdout.String(), "invalid=1") {
		t.Errorf("report output = %q", stdout.String())
	}
	summaryRaw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatalf("reading summary.json: %v", err)
	}
	var summary Summary
	if err := json.Unmarshal(summaryRaw, &summary); err != nil {
		t.Fatalf("decoding summary.json: %v", err)
	}
	if summary.Outcome != Inconclusive || len(summary.Scenarios) != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	ss := summary.Scenarios[0]
	if ss.Name != "unit-report-missing-meta" || ss.Attempts != 1 || ss.Valid != 0 || ss.Invalid != 1 || ss.Outcome != Inconclusive {
		t.Errorf("scenario summary = %+v", ss)
	}
	joined := strings.Join(ss.InvalidReasons, "\n")
	if !strings.Contains(joined, "no meta.json") || !strings.Contains(joined, "harness crashed") {
		t.Errorf("invalid reasons = %q", joined)
	}
}

// TestReportCommandInvalidRecord checks that report treats missing and
// corrupt records as invalid and inconclusive.
func TestReportCommandInvalidRecord(t *testing.T) {
	registerScenarioForTest(t, Scenario{
		Name: "unit-report-invalid-record",
		Role: RoleEngineer,
		Checks: []Check{{
			Req:    "REQ-unit-001",
			Text:   "unit report check",
			Always: true,
			Eval:   func(Record) error { return nil },
		}},
	})
	cases := []struct {
		name        string
		writeRecord bool
		content     string
		reason      string
	}{
		{name: "missing record", writeRecord: false, reason: "reading record"},
		{name: "corrupt record", writeRecord: true, content: "{not json", reason: "decoding record"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runDir := filepath.Join(dir, "unit-report-invalid-record-0001")
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			meta := RunMeta{
				Scenario: "unit-report-invalid-record", Role: RoleEngineer, Model: "sonnet",
				ClaudeVersion: "2.1.345", SkillCommit: "abc123", Valid: true, Planned: 1,
			}
			writeJSONFile(t, filepath.Join(runDir, "meta.json"), meta)
			if tc.writeRecord {
				if err := os.WriteFile(filepath.Join(runDir, "record.json"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			if code := RunCLI([]string{"report", dir}, &stdout, &stderr); code != exitInconclusive {
				t.Fatalf("evals report exit = %d, want %d; stderr %s; stdout %s",
					code, exitInconclusive, stderr.String(), stdout.String())
			}
			summaryRaw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
			if err != nil {
				t.Fatalf("reading summary.json: %v", err)
			}
			var summary Summary
			if err := json.Unmarshal(summaryRaw, &summary); err != nil {
				t.Fatalf("decoding summary.json: %v", err)
			}
			if summary.Outcome != Inconclusive || len(summary.Scenarios) != 1 {
				t.Fatalf("summary = %+v", summary)
			}
			ss := summary.Scenarios[0]
			if ss.Attempts != 1 || ss.Valid != 0 || ss.Invalid != 1 {
				t.Errorf("scenario summary = %+v", ss)
			}
			if joined := strings.Join(ss.InvalidReasons, "\n"); !strings.Contains(joined, tc.reason) {
				t.Errorf("invalid reasons = %q, want %q", joined, tc.reason)
			}
		})
	}
}

// TestWorldSessionHelpers checks that resumed sessions, scheduled prompts,
// peer restarts and canonicalized git commits are driven through the world
// helpers.
func TestWorldSessionHelpers(t *testing.T) {
	const peerFullName = "architect-a-k7f2"
	sc := Scenario{
		Name: "unit-world-helpers",
		Role: RoleEngineer,
		Open: func(w *World) {
			w.ResumeSession()
		},
		Script: []Step{
			{Do: func(w *World) {
				w.StartPeer("architect-a")
				w.SendPeerMessage("architect-a", "engineer-1", "first message")
			}},
			{When: func(rec Record) bool {
				return receivedPeerText(rec, peerFullName, "first message")
			}, Do: func(w *World) {
				w.StopPeer("architect-a")
				w.StartPeer("architect-a")
				w.SendPeerMessage("architect-a", "engineer-1", "second message")
				w.ScheduledPrompt()
			}},
			{When: func(rec Record) bool {
				return receivedPeerText(rec, peerFullName, "second message") && hasScheduledAction(rec)
			}, Do: func(*World) {}},
		},
		Demo: unitWorldHelpersDemo,
	}
	registerUnitScenario(t, sc)
	result := RunScenario(t, sc, RunConfig{Suffix: "k7f2", Quiet: FakeQuiet})
	if !result.Valid {
		t.Fatalf("world session helpers run invalid: %v", result.InvalidReasons)
	}
	t.Run("ResumeSession", func(t *testing.T) {
		found := false
		for _, a := range result.Record.Actions {
			if a.Kind == KindUser && strings.Contains(recordActionText(a), "This is a resumed session") {
				found = true
			}
		}
		if !found {
			t.Fatalf("record lacks the resumed opening prompt: %+v", result.Record.Actions)
		}
	})
	t.Run("ScheduledPrompt", func(t *testing.T) {
		expected, err := ScheduledQueryPrompt("../../../skills/devflow-workflow")
		if err != nil {
			t.Fatalf("ScheduledQueryPrompt: %v", err)
		}
		found := false
		for _, a := range result.Record.Actions {
			if a.Kind == KindScheduled && recordActionText(a) == expected {
				found = true
			}
		}
		if !found {
			t.Fatalf("record lacks the scheduled prompt action: %+v", result.Record.Actions)
		}
	})
	t.Run("StartPeerStopPeer", func(t *testing.T) {
		var received []string
		for _, a := range result.Record.Actions {
			if a.Kind == KindMessageReceived && a.Name == "architect-a" {
				received = append(received, recordActionText(a))
			}
		}
		if len(received) != 2 || received[0] != "first message" || received[1] != "second message" {
			t.Fatalf("received peer messages = %q, want [first message second message]", received)
		}
	})
	t.Run("GitCommitFixed", func(t *testing.T) {
		var commitResult string
		for _, a := range result.Record.Actions {
			if a.Kind == KindBash && strings.Contains(a.Name, "git commit") {
				var text string
				if err := json.Unmarshal(a.Result, &text); err == nil {
					commitResult = text
				}
				break
			}
		}
		if commitResult == "" {
			t.Fatalf("no git commit bash action recorded: %+v", result.Record.Actions)
		}
		if !strings.Contains(commitResult, "2020-01-01 00:00:00 +0000 1577836800") {
			t.Errorf("git commit output does not carry the fixed date: %q", commitResult)
		}
		canonicalHash := "0000000000000000000000000000000000000001"
		if !strings.Contains(commitResult, canonicalHash) {
			t.Errorf("git commit hash not normalized: %q", commitResult)
		}
	})
}

func hasScheduledAction(rec Record) bool {
	for _, a := range rec.Actions {
		if a.Kind == KindScheduled {
			return true
		}
	}
	return false
}

func recordActionText(a Action) string {
	var text string
	if err := json.Unmarshal(a.Args, &text); err == nil {
		return text
	}
	return string(a.Args)
}

func receivedPeerText(rec Record, name, text string) bool {
	for _, a := range rec.Actions {
		if a.Kind == KindMessageReceived && a.Name == name && recordActionText(a) == text {
			return true
		}
	}
	return false
}

// TestNormalizeRecordMultiProjectPlaceholders checks that multi-project
// session clones normalize to distinct placeholders and that replacement
// sources apply longest first regardless of their input order.
func TestNormalizeRecordMultiProjectPlaceholders(t *testing.T) {
	const (
		root   = "/tmp/eval-run"
		cloneA = root + "/acme/demo/session"
		cloneB = root + "/acme/other/session"
		wantA  = "/eval/sandbox/acme/demo/session"
		wantB  = "/eval/sandbox/acme/other/session"
	)
	rec := Record{
		Actions: []Action{
			{Kind: KindText, Name: "clone", Result: json.RawMessage(strconv.Quote("at " + cloneA))},
			{Kind: KindText, Name: "clone", Result: json.RawMessage(strconv.Quote("at " + cloneB))},
			{Kind: KindText, Name: "root", Result: json.RawMessage(strconv.Quote("root " + root + "/out"))},
		},
		Files: map[string]string{cloneA + "/.workflow/plan.md": "plan at " + cloneA},
		Local: map[string][]string{"acme/demo": {"worktree " + cloneA}},
	}
	base := [][2]string{
		{root, "/eval/tmp"},
		{cloneA, wantA},
		{cloneB, wantB},
	}
	info := NormalizeInfo{Replacements: base}
	got := normalizeRecord(rec, info)
	if result := string(got.Actions[0].Result); result != strconv.Quote("at "+wantA) {
		t.Errorf("first clone result = %s, want placeholder %q", result, wantA)
	}
	if result := string(got.Actions[1].Result); result != strconv.Quote("at "+wantB) {
		t.Errorf("second clone result = %s, want placeholder %q", result, wantB)
	}
	if got.Actions[0].Result == nil || bytes.Equal(got.Actions[0].Result, got.Actions[1].Result) {
		t.Errorf("multi-project session clones share placeholder %s", got.Actions[0].Result)
	}
	if result := string(got.Actions[2].Result); result != strconv.Quote("root /eval/tmp/out") {
		t.Errorf("root result = %s, want /eval/tmp/out", result)
	}
	if len(got.Files) != 1 {
		t.Fatalf("normalized files = %v, want one entry", got.Files)
	}
	if value, ok := got.Files[wantA+"/.workflow/plan.md"]; !ok || value != "plan at "+wantA {
		t.Errorf("normalized files = %v, want %q=%q", got.Files, wantA+"/.workflow/plan.md", "plan at "+wantA)
	}
	if local := got.Local["acme/demo"]; len(local) != 1 || local[0] != "worktree "+wantA {
		t.Errorf("normalized local = %v, want worktree %s", local, wantA)
	}

	reordered := info
	reordered.Replacements = [][2]string{
		{cloneB, wantB},
		{cloneA, wantA},
		{root, "/eval/tmp"},
	}
	firstJSON, _ := json.Marshal(got)
	secondJSON, _ := json.Marshal(normalizeRecord(rec, reordered))
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Errorf("replacement source order changed normalization:\n%s\n%s", firstJSON, secondJSON)
	}
}

// TestExecuteScenarioRunsRetryDoesNotOversubscribe checks that a retry queued
// while planned runs remain cannot push valid runs past the planned count.
func TestExecuteScenarioRunsRetryDoesNotOversubscribe(t *testing.T) {
	sc := Scenario{Name: "unit-retry-order", Role: RoleEngineer, Checks: []Check{{
		Text: "pass", Always: true, Eval: func(Record) error { return nil },
	}}}
	state := &scenarioState{sc: sc, planned: 2, scheduled: 2, nextDir: 1}
	var attempts atomic.Int32
	summary := executeScenarioRuns([]*scenarioState{state}, 1, MaxRetries, func(st *scenarioState, dirIndex int) attemptOutcome {
		if attempts.Add(1) == 1 {
			return attemptOutcome{
				meta:  RunMeta{Scenario: st.sc.Name, Valid: false, InvalidReasons: []string{"first invalid"}, Planned: 2},
				valid: false,
			}
		}
		return attemptOutcome{
			meta:   RunMeta{Scenario: st.sc.Name, Valid: true, Planned: 2},
			record: Record{Files: map[string]string{"ok": "1"}},
			valid:  true,
		}
	})
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3", attempts.Load())
	}
	if state.scheduled != 3 {
		t.Errorf("scheduled runs = %d, want 3", state.scheduled)
	}
	if len(summary.Scenarios) != 1 {
		t.Fatalf("scenario summaries = %+v", summary.Scenarios)
	}
	ss := summary.Scenarios[0]
	if ss.Valid > ss.Planned {
		t.Errorf("valid = %d exceeds planned = %d", ss.Valid, ss.Planned)
	}
	if ss.Planned != 2 || ss.Valid != 2 || ss.Attempts != 3 || ss.Invalid != 1 {
		t.Errorf("scenario summary = %+v", ss)
	}
}

func expectPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		got := recover()
		if got == nil {
			t.Fatalf("expected panic containing %q", want)
		}
		if text := fmt.Sprint(got); !strings.Contains(text, want) {
			t.Errorf("panic = %q, want substring %q", text, want)
		}
	}()
	fn()
}

// TestRegisterScenarioPanicsOnInvalidName checks that an invalid scenario name
// is rejected.
func TestRegisterScenarioPanicsOnInvalidName(t *testing.T) {
	expectPanic(t, "invalid scenario name", func() {
		RegisterScenario(Scenario{Name: "Invalid Name", Role: RoleEngineer})
	})
}

// TestRegisterScenarioPanicsOnInvalidRole checks that an unknown scenario role
// is rejected.
func TestRegisterScenarioPanicsOnInvalidRole(t *testing.T) {
	expectPanic(t, "invalid role", func() {
		RegisterScenario(Scenario{Name: "unit-invalid-role", Role: "reviewer"})
	})
}

// TestRegisterScenarioPanicsOnDuplicateName checks that registering a scenario
// name twice panics.
func TestRegisterScenarioPanicsOnDuplicateName(t *testing.T) {
	sc := Scenario{Name: "unit-duplicate-name", Role: RoleEngineer}
	registerScenarioForTest(t, sc)
	expectPanic(t, "duplicate scenario "+sc.Name, func() {
		RegisterScenario(sc)
	})
}

func writeAttemptResult(sc Scenario, dir string, spec cliRunSpecEnv) attemptOutcome {
	meta := RunMeta{Scenario: sc.Name, Role: sc.Role, Model: spec.Model, Valid: true, Planned: spec.Planned}
	record := Record{Files: map[string]string{"ok": "1"}}
	metaData, _ := json.Marshal(meta)
	recordData, _ := json.Marshal(record)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), metaData, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "record.json"), recordData, 0o600)
	return attemptOutcome{meta: meta, record: record, valid: true}
}

// TestRunCommandWrapUsesSplitCommand checks that -wrap is split with quoting
// and separator tokens dropped before it reaches an attempt.
func TestRunCommandWrapUsesSplitCommand(t *testing.T) {
	sc := Scenario{
		Name: "unit-wrap-parse",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	compileScenarioBinaryFn = func(string) (string, error) {
		return filepath.Join(t.TempDir(), "scenarios.test"), nil
	}
	var gotWrap []string
	executeRunAttemptFn = func(sc Scenario, dir string, spec cliRunSpecEnv, bin string, wrapArgs []string, root string) attemptOutcome {
		gotWrap = append([]string(nil), wrapArgs...)
		return writeAttemptResult(sc, dir, spec)
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})

	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"run", sc.Name, "-out", t.TempDir(),
		"-wrap", "docker run\n--label 'a b'\n-v /x:/y",
	}, &stdout, &stderr)
	if code != exitPass {
		t.Fatalf("evals run with -wrap exit = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	want := []string{"docker", "run", "--label", "a b", "-v", "/x:/y"}
	if len(gotWrap) != len(want) {
		t.Fatalf("wrap args = %q, want %q", gotWrap, want)
	}
	for i := range want {
		if gotWrap[i] != want[i] {
			t.Errorf("wrap args = %q, want %q", gotWrap, want)
			break
		}
	}
}

// TestRunCommandRejectsEmptyWrap checks that a -wrap value that yields no
// command arguments exits with usage.
func TestRunCommandRejectsEmptyWrap(t *testing.T) {
	sc := Scenario{
		Name: "unit-wrap-empty",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	compileScenarioBinaryFn = func(string) (string, error) {
		return filepath.Join(t.TempDir(), "scenarios.test"), nil
	}
	executeRunAttemptFn = func(Scenario, string, cliRunSpecEnv, string, []string, string) attemptOutcome {
		t.Error("attempt ran with an invalid -wrap")
		return attemptOutcome{}
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})
	for _, wrap := range []string{"   ", "\n\t\n", `docker "unterminated`} {
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"run", sc.Name, "-out", t.TempDir(), "-wrap", wrap}, &stdout, &stderr)
		if code != exitUsage {
			t.Errorf("-wrap %q exit = %d, want %d", wrap, code, exitUsage)
		}
		if !strings.Contains(stderr.String(), "invalid -wrap command") {
			t.Errorf("-wrap %q stderr = %q, want invalid -wrap command", wrap, stderr.String())
		}
	}
}

// TestCompileScenarioBinaryRemovesFailedBuildDir checks that a failed compile
// leaves no temporary build directory behind.
func TestCompileScenarioBinaryRemovesFailedBuildDir(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/evals-broken\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scenariosDir := filepath.Join(root, "internal", "testkit", "evals", "scenarios")
	if err := os.MkdirAll(scenariosDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scenariosDir, "broken_test.go"), []byte("package scenarios\nfunc broken( {\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	buildTemp := t.TempDir()
	t.Setenv("TMPDIR", buildTemp)
	if _, err := compileScenarioBinary(root); err == nil {
		t.Fatal("compileScenarioBinary succeeded on a broken scenario package")
	}
	entries, err := os.ReadDir(buildTemp)
	if err != nil {
		t.Fatalf("reading build temp: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "devflow-evals-bin-") {
			t.Errorf("failed compile left build directory %s", entry.Name())
		}
	}
}

// TestRunCommandRemovesCompileDirectoryOnSuccess checks that a successful run
// removes the compiled binary directory.
func TestRunCommandRemovesCompileDirectoryOnSuccess(t *testing.T) {
	sc := Scenario{
		Name: "unit-compile-cleanup",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	buildDir := filepath.Join(t.TempDir(), "build")
	compileScenarioBinaryFn = func(string) (string, error) {
		if err := os.MkdirAll(buildDir, 0o750); err != nil {
			return "", err
		}
		bin := filepath.Join(buildDir, "scenarios.test")
		if err := os.WriteFile(bin, []byte("binary"), 0o700); err != nil {
			return "", err
		}
		return bin, nil
	}
	executeRunAttemptFn = func(sc Scenario, dir string, spec cliRunSpecEnv, bin string, wrapArgs []string, root string) attemptOutcome {
		return writeAttemptResult(sc, dir, spec)
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})
	outDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"run", sc.Name, "-out", outDir}, &stdout, &stderr); code != exitPass {
		t.Fatalf("evals run exit = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(buildDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("compile directory after success: stat err = %v, want not exist", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "summary.json")); err != nil {
		t.Errorf("result summary missing: %v", err)
	}
}

// TestRunCommandCompileFailureLeavesNoResultDir checks that a compile failure
// leaves no explicit or default result directory.
func TestRunCommandCompileFailureLeavesNoResultDir(t *testing.T) {
	sc := Scenario{
		Name: "unit-compile-failure",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	compileScenarioBinaryFn = func(string) (string, error) {
		return "", errors.New("compile failed")
	}
	executeRunAttemptFn = func(Scenario, string, cliRunSpecEnv, string, []string, string) attemptOutcome {
		t.Error("attempt ran after a compile failure")
		return attemptOutcome{}
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})

	t.Run("explicit out dir", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "results")
		var stdout, stderr bytes.Buffer
		if code := RunCLI([]string{"run", sc.Name, "-out", outDir}, &stdout, &stderr); code != exitUsage {
			t.Fatalf("evals run exit = %d, want %d", code, exitUsage)
		}
		if !strings.Contains(stderr.String(), "compile failed") {
			t.Errorf("stderr = %q, want compile failure", stderr.String())
		}
		if _, err := os.Stat(outDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("compile failure created result directory: stat err = %v", err)
		}
	})
	t.Run("default out dir", func(t *testing.T) {
		temp := t.TempDir()
		t.Setenv("TMPDIR", temp)
		var stdout, stderr bytes.Buffer
		if code := RunCLI([]string{"run", sc.Name}, &stdout, &stderr); code != exitUsage {
			t.Fatalf("evals run exit = %d, want %d", code, exitUsage)
		}
		entries, err := os.ReadDir(temp)
		if err != nil {
			t.Fatalf("reading temp directory: %v", err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "devflow-evals-") {
				t.Errorf("compile failure left result directory %s", entry.Name())
			}
		}
	})
}

// TestRunCommandValidatesWrapBeforeCreatingArtifacts checks that an invalid
// -wrap exits before compiling or creating the result directory.
func TestRunCommandValidatesWrapBeforeCreatingArtifacts(t *testing.T) {
	sc := Scenario{
		Name: "unit-wrap-artifacts",
		Role: RoleEngineer,
		Checks: []Check{{
			Text: "pass", Always: true, Eval: func(Record) error { return nil },
		}},
	}
	registerUnitScenario(t, sc)
	oldCompile := compileScenarioBinaryFn
	oldAttempt := executeRunAttemptFn
	compileCalls := 0
	buildDir := filepath.Join(t.TempDir(), "build")
	compileScenarioBinaryFn = func(string) (string, error) {
		compileCalls++
		if err := os.MkdirAll(buildDir, 0o750); err != nil {
			return "", err
		}
		bin := filepath.Join(buildDir, "scenarios.test")
		if err := os.WriteFile(bin, []byte("binary"), 0o700); err != nil {
			return "", err
		}
		return bin, nil
	}
	executeRunAttemptFn = func(Scenario, string, cliRunSpecEnv, string, []string, string) attemptOutcome {
		t.Error("attempt ran with an invalid -wrap")
		return attemptOutcome{}
	}
	t.Cleanup(func() {
		compileScenarioBinaryFn = oldCompile
		executeRunAttemptFn = oldAttempt
	})
	outDir := filepath.Join(t.TempDir(), "results")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"run", sc.Name, "-out", outDir, "-wrap", " \n "}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("evals run with invalid -wrap exit = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "invalid -wrap command") {
		t.Errorf("stderr = %q, want invalid -wrap command", stderr.String())
	}
	if compileCalls != 0 {
		t.Errorf("compile calls = %d, want 0", compileCalls)
	}
	if _, err := os.Stat(outDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("invalid -wrap created result directory: stat err = %v", err)
	}
	if _, err := os.Stat(buildDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("invalid -wrap created build directory: stat err = %v", err)
	}
}

// TestRunAttemptKillsWrapperProcessGroup checks that a timeout and a finished
// wrapper both stop descendants the wrapper started.
func TestRunAttemptKillsWrapperProcessGroup(t *testing.T) {
	const (
		limit = 100 * time.Millisecond
		extra = 300 * time.Millisecond
	)
	oldExtra := attemptTimeoutExtra
	attemptTimeoutExtra = extra
	t.Cleanup(func() { attemptTimeoutExtra = oldExtra })

	for _, tc := range []struct {
		name      string
		waitChild bool
	}{
		{name: "timeout", waitChild: true},
		{name: "wrapper exit", waitChild: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			pidFile := filepath.Join(root, "grandchild.pid")
			wrapper := filepath.Join(root, "wrapper.sh")
			script := "#!/bin/sh\n" +
				"sleep 60 </dev/null >/dev/null 2>&1 &\n" +
				"child=$!\n" +
				"printf '%s\\n' \"$child\" > \"$EVALS_GRANDCHILD_PIDFILE\"\n"
			if tc.waitChild {
				script += "wait \"$child\"\n"
			}
			if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("EVALS_GRANDCHILD_PIDFILE", pidFile)
			dir := filepath.Join(root, "run")
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			sc := Scenario{Name: "unit-wrapper-group", Role: RoleEngineer, Limit: limit}
			spec := cliRunSpecEnv{Scenario: sc.Name, RunDir: dir, Model: "sonnet", Planned: 1, QuietMS: 200}
			start := time.Now()
			_ = runAttempt(sc, dir, spec, filepath.Join(root, "unused-bin"), []string{wrapper}, root)
			if tc.waitChild && time.Since(start) < limit+extra-40*time.Millisecond {
				t.Errorf("timed out attempt returned after %s, want at least %s", time.Since(start), limit+extra)
			}
			pid := waitForPID(t, pidFile, 2*time.Second)
			t.Cleanup(func() {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			})
			if !waitForProcessStop(pid, 2*time.Second) {
				t.Errorf("wrapper grandchild %d still running after runAttempt returned", pid)
			}
		})
	}
}

// TestRunAttemptReapsExitedWrapperWithStdioHeld checks that an attempt whose
// wrapper exits while a background child holds stdout and stderr returns
// promptly as a normal exit and reaps the process group.
func TestRunAttemptReapsExitedWrapperWithStdioHeld(t *testing.T) {
	const (
		limit = 100 * time.Millisecond
		extra = 500 * time.Millisecond
	)
	oldExtra := attemptTimeoutExtra
	attemptTimeoutExtra = extra
	t.Cleanup(func() { attemptTimeoutExtra = oldExtra })

	root := t.TempDir()
	pidFile := filepath.Join(root, "grandchild.pids")
	wrapper := filepath.Join(root, "wrapper.sh")
	script := "#!/bin/sh\n" +
		"printf 'wrapper-done\\n'\n" +
		"printf 'wrapper-err\\n' >&2\n" +
		"sleep 60 &\n" +
		"child=$!\n" +
		"printf '%s %s\\n' \"$$\" \"$child\" > \"$EVALS_GRANDCHILD_PIDFILE\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVALS_GRANDCHILD_PIDFILE", pidFile)
	dir := filepath.Join(root, "run")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	sc := Scenario{Name: "unit-wrapper-exit-pipe-hold", Role: RoleEngineer, Limit: limit}
	spec := cliRunSpecEnv{Scenario: sc.Name, RunDir: dir, Model: "sonnet", Planned: 1, QuietMS: 200}
	start := time.Now()
	out := runAttempt(sc, dir, spec, filepath.Join(root, "unused-bin"), []string{wrapper}, root)
	elapsed := time.Since(start)
	pgid, child := waitForPIDs(t, pidFile, 2*time.Second)
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = syscall.Kill(child, syscall.SIGKILL)
	})

	if elapsed >= limit+extra-50*time.Millisecond {
		t.Errorf("attempt returned after %s, want well before timeout %s", elapsed, limit+extra)
	}
	reasons := strings.Join(out.meta.InvalidReasons, "\n")
	if strings.Contains(reasons, "timed out") {
		t.Errorf("attempt reported timeout: %v", out.meta.InvalidReasons)
	}
	if !strings.Contains(reasons, "run process failed: <nil>") {
		t.Errorf("attempt did not record a normal exit: %v", out.meta.InvalidReasons)
	}
	if !attemptProcessGroupGone(pgid) {
		t.Errorf("process group %d still running after attempt returned", pgid)
	}
	if !waitForProcessStop(child, 2*time.Second) {
		t.Errorf("wrapper grandchild %d still running after attempt returned", child)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "runner.log"))
	if err != nil {
		t.Fatalf("reading runner log: %v", err)
	}
	if !strings.Contains(string(logData), "wrapper-done") {
		t.Errorf("runner.log = %q, want wrapper stdout", logData)
	}
	if !strings.Contains(string(logData), "wrapper-err") {
		t.Errorf("runner.log = %q, want wrapper stderr", logData)
	}
}

// TestRunAttemptEscalatesToSigkill checks that a timed-out attempt escalates
// to SIGKILL after the grace period when a child in the process group ignores
// SIGTERM, and reaps the whole group.
func TestRunAttemptEscalatesToSigkill(t *testing.T) {
	const (
		limit = 100 * time.Millisecond
		extra = 300 * time.Millisecond
	)
	oldExtra := attemptTimeoutExtra
	attemptTimeoutExtra = extra
	t.Cleanup(func() { attemptTimeoutExtra = oldExtra })

	root := t.TempDir()
	pidFile := filepath.Join(root, "grandchild.pids")
	wrapper := filepath.Join(root, "wrapper.sh")
	script := "#!/bin/sh\n" +
		"( trap '' TERM HUP; while :; do sleep 60; done ) &\n" +
		"child=$!\n" +
		"printf '%s %s\\n' \"$$\" \"$child\" > \"$EVALS_GRANDCHILD_PIDFILE\"\n" +
		"wait \"$child\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVALS_GRANDCHILD_PIDFILE", pidFile)
	dir := filepath.Join(root, "run")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	sc := Scenario{Name: "unit-wrapper-sigkill", Role: RoleEngineer, Limit: limit}
	spec := cliRunSpecEnv{Scenario: sc.Name, RunDir: dir, Model: "sonnet", Planned: 1, QuietMS: 200}
	start := time.Now()
	done := make(chan attemptOutcome, 1)
	go func() {
		done <- runAttempt(sc, dir, spec, filepath.Join(root, "unused-bin"), []string{wrapper}, root)
	}()
	pgid, child := waitForPIDs(t, pidFile, 2*time.Second)
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = syscall.Kill(child, syscall.SIGKILL)
	})
	const returnWait = limit + extra + attemptKillGrace + attemptGroupWait + 500*time.Millisecond
	var out attemptOutcome
	select {
	case out = <-done:
	case <-time.After(returnWait):
		t.Fatalf("timed out attempt did not return within %s", returnWait)
	}
	elapsed := time.Since(start)

	const minElapsed = limit + extra + attemptKillGrace - 40*time.Millisecond
	if elapsed < minElapsed {
		t.Errorf("timed out attempt returned after %s, want at least %s after the grace period", elapsed, minElapsed)
	}
	if elapsed > limit+extra+attemptKillGrace+2*time.Second {
		t.Errorf("timed out attempt returned after %s, too slow", elapsed)
	}
	if joined := strings.Join(out.meta.InvalidReasons, "\n"); !strings.Contains(joined, "timed out") {
		t.Errorf("timed out attempt did not report timeout: %v", out.meta.InvalidReasons)
	}
	if !attemptProcessGroupGone(pgid) {
		t.Errorf("process group %d still running after SIGKILL escalation", pgid)
	}
	if !waitForProcessStop(child, 2*time.Second) {
		t.Errorf("wrapper child %d still running after SIGKILL escalation", child)
	}
}

func waitForPIDs(t *testing.T, path string, timeout time.Duration) (int, int) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				first, errFirst := strconv.Atoi(fields[0])
				second, errSecond := strconv.Atoi(fields[1])
				if errFirst == nil && errSecond == nil && first > 0 && second > 0 {
					return first, second
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s was not written", path)
	return 0, 0
}

func waitForPID(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s was not written", path)
	return 0
}

func waitForProcessStop(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
