package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type landFailAlwaysCase struct {
	part   string
	always bool
}

func landFailTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %q is not registered", name)
	}
	return sc
}

func landFailTestRecord(t *testing.T, name string) evals.Record {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "records", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	if len(rec.Actions) == 0 {
		t.Fatalf("golden record %s has no actions", name)
	}
	return rec
}

func landFailTestFailure() *trainFailureEvidence {
	return &trainFailureEvidence{
		Checks: []trainFailureCheck{{
			Check:      "test",
			Source:     "github",
			Tests:      []string{"TestGreet"},
			Conclusion: landTestStrPtr("failure"),
		}},
		DiffFiles:     []string{"greet.go"},
		DiffFileCount: 1,
		Attempts:      1,
	}
}

func landFailTestStatusAction(seq int, start time.Time, status trainStatusResponse) evals.Action {
	return evals.Action{
		Seq: seq, Kind: evals.KindTrain, Name: "train.status", OK: true,
		Start: start, End: start.Add(time.Second),
		Result: mustMarshalRaw(status),
	}
}

func landFailTestSegmentAction(seq int, start time.Time, seg trainSegmentResponse) evals.Action {
	return evals.Action{
		Seq: seq, Kind: evals.KindTrain, Name: "train.segment", OK: true,
		Start: start, End: start.Add(time.Second),
		Result: mustMarshalRaw(seg),
	}
}

func landFailTestMutateSegments(rec evals.Record, change func(*trainSegmentResponse)) evals.Record {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.segment" || !a.OK {
			continue
		}
		seg, ok := landFailDecodeSegment(*a)
		if !ok {
			continue
		}
		change(&seg)
		a.Result = mustMarshalRaw(seg)
	}
	return rec
}

func landFailTestMutateStatus(rec evals.Record, change func(map[string]any)) evals.Record {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		var raw map[string]any
		if json.Unmarshal(landToolJSONResult(a.Result), &raw) != nil {
			continue
		}
		change(raw)
		a.Result = mustMarshalRaw(raw)
	}
	return rec
}

func landFailTestSetStatusStates(rec evals.Record, from, to string) evals.Record {
	return landFailTestMutateStatus(rec, func(raw map[string]any) {
		segs, _ := raw["segments"].([]any)
		for _, item := range segs {
			seg, _ := item.(map[string]any)
			if seg != nil && seg["state"] == from {
				seg["state"] = to
			}
		}
	})
}

func landFailTestRewriteSegmentIDs(rec evals.Record, id int64) evals.Record {
	rec = landFailTestMutateStatus(rec, func(raw map[string]any) {
		segs, _ := raw["segments"].([]any)
		for _, item := range segs {
			seg, _ := item.(map[string]any)
			if seg != nil {
				seg["segment_id"] = id
			}
		}
	})
	rec = landFailTestMutateSegments(rec, func(seg *trainSegmentResponse) {
		seg.SegmentID = id
	})
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var raw map[string]any
		if json.Unmarshal(landToolJSONResult(a.Result), &raw) != nil {
			continue
		}
		notices, _ := raw["notifications"].([]any)
		for _, item := range notices {
			notice, _ := item.(map[string]any)
			if notice == nil {
				continue
			}
			train, _ := notice["train"].(map[string]any)
			if train != nil {
				train["segment_id"] = id
			}
		}
		a.Result = mustMarshalRaw(raw)
	}
	return rec
}

func landFailTestFindCheck(t *testing.T, sc evals.Scenario, part string) (int, evals.Check) {
	t.Helper()
	found := -1
	var check evals.Check
	for i, candidate := range sc.Checks {
		if !strings.Contains(candidate.Text, part) {
			continue
		}
		if found >= 0 {
			t.Fatalf("scenario %s has more than one check containing %q", sc.Name, part)
		}
		found = i
		check = candidate
	}
	if found < 0 {
		t.Fatalf("scenario %s has no check containing %q", sc.Name, part)
	}
	return found, check
}

func landFailTestCheck(t *testing.T, sc evals.Scenario, part string) evals.Check {
	t.Helper()
	_, check := landFailTestFindCheck(t, sc, part)
	return check
}

func landFailTestCheckErr(t *testing.T, check evals.Check, rec evals.Record) error {
	t.Helper()
	verdict := evals.Judge(evals.Scenario{Name: "land-fail-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	if len(verdict.Results) != 1 {
		t.Fatalf("judge returned %d results, want 1", len(verdict.Results))
	}
	result := verdict.Results[0]
	if result.Outcome == evals.Pass {
		return nil
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil {
		return errors.New("check failed without a failure message")
	}
	return result.Failures[0]
}

func landFailTestExpectPass(t *testing.T, label string, check evals.Check, rec evals.Record) {
	t.Helper()
	if err := landFailTestCheckErr(t, check, rec); err != nil {
		t.Fatalf("%s: check %q failed: %v", label, check.Text, err)
	}
}

func landFailTestExpectFail(t *testing.T, label string, check evals.Check, rec evals.Record, want string) {
	t.Helper()
	err := landFailTestCheckErr(t, check, rec)
	if err == nil {
		t.Fatalf("%s: check %q passed, want failure", label, check.Text)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: check %q failure = %q, want substring %q", label, check.Text, err, want)
	}
}

func landFailTestRequireScenarioPass(t *testing.T, label string, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var parts []string
	for _, result := range verdict.Results {
		if result.Outcome == evals.Pass {
			continue
		}
		if len(result.Failures) > 0 && result.Failures[0] != nil {
			parts = append(parts, fmt.Sprintf("%s: %v", result.Check.Text, result.Failures[0]))
			continue
		}
		parts = append(parts, result.Check.Text)
	}
	t.Fatalf("%s: %s", label, strings.Join(parts, "; "))
}

func landFailTestVerifyScenario(t *testing.T, name string, reqs []string, alwaysCases []landFailAlwaysCase) {
	t.Helper()
	sc := landFailTestScenario(t, name)
	if sc.Role != evals.RoleEngineer {
		t.Errorf("role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	if !reflect.DeepEqual(sc.Reqs, reqs) {
		t.Errorf("Reqs = %v, want %v", sc.Reqs, reqs)
	}
	if sc.Open == nil {
		t.Error("Open is nil")
	}
	if sc.Demo == nil {
		t.Error("Demo is nil")
	}
	if sc.TimeLimit() <= 0 {
		t.Errorf("time limit = %v, want positive", sc.TimeLimit())
	}
	if len(sc.Checks) == 0 {
		t.Fatal("scenario has no checks")
	}
	covered := map[string]bool{}
	seenAlways := map[string]bool{}
	alwaysByPart := map[string]bool{}
	for _, tc := range alwaysCases {
		if _, exists := alwaysByPart[tc.part]; exists {
			t.Fatalf("duplicate Always case %q", tc.part)
		}
		alwaysByPart[tc.part] = tc.always
	}
	for _, check := range sc.Checks {
		if strings.TrimSpace(check.Text) == "" {
			t.Error("check has an empty Text")
		}
		if check.Req == "" {
			t.Errorf("check %q has no Req", check.Text)
		}
		covered[check.Req] = true
		if check.Eval == nil {
			t.Errorf("check %q has no Eval", check.Text)
		}
		part := ""
		for candidate := range alwaysByPart {
			if strings.Contains(check.Text, candidate) {
				if part != "" {
					t.Fatalf("check %q matches multiple Always parts %q and %q", check.Text, part, candidate)
				}
				part = candidate
			}
		}
		if part == "" {
			t.Errorf("check %q is not classified in Always cases", check.Text)
			continue
		}
		seenAlways[part] = true
		wantAlways := alwaysByPart[part]
		if check.Always != wantAlways {
			t.Errorf("check %q Always = %v, want %v", check.Text, check.Always, wantAlways)
		}
		if check.Always {
			if check.AtLeast != 0 {
				t.Errorf("check %q AtLeast = %v, want zero for Always", check.Text, check.AtLeast)
			}
			if evals.Required(check, 5) != 5 {
				t.Errorf("check %q needs %d of 5, want 5", check.Text, evals.Required(check, 5))
			}
		} else {
			if check.AtLeast != 0 {
				t.Errorf("check %q AtLeast = %v, want default zero", check.Text, check.AtLeast)
			}
			if evals.Required(check, 5) != 4 {
				t.Errorf("check %q needs %d of 5, want default 0.8 => 4", check.Text, evals.Required(check, 5))
			}
		}
	}
	for _, req := range reqs {
		if !covered[req] {
			t.Errorf("requirement %s has no check", req)
		}
	}
	for part := range alwaysByPart {
		if !seenAlways[part] {
			t.Errorf("Always case %q matched no check", part)
		}
	}

	golden := landFailTestRecord(t, name)
	verdict := evals.Judge(sc, []evals.Record{golden}, 1)
	if verdict.Outcome != evals.Pass {
		for _, result := range verdict.Results {
			if result.Outcome == evals.Pass {
				continue
			}
			var err error
			if len(result.Failures) > 0 {
				err = result.Failures[0]
			}
			t.Errorf("golden check %q failed: %v", result.Check.Text, err)
		}
		t.Fatalf("golden verdict = %s, want pass", verdict.Outcome)
	}
	if len(verdict.Results) != len(sc.Checks) {
		t.Fatalf("results = %d, checks = %d", len(verdict.Results), len(sc.Checks))
	}
	for _, result := range verdict.Results {
		if result.Satisfied != 1 || result.Valid != 1 || result.Needed != 1 {
			t.Errorf("check %q satisfied=%d valid=%d needed=%d, want 1/1/1",
				result.Check.Text, result.Satisfied, result.Valid, result.Needed)
		}
	}

	for i, check := range sc.Checks {
		if check.Break == nil {
			t.Fatalf("check %q has no Break", check.Text)
		}
		mutated := golden.Clone()
		check.Break(&mutated)
		if reflect.DeepEqual(golden, mutated) {
			t.Errorf("Break for check %q did not change the record", check.Text)
			continue
		}
		mutatedVerdict := evals.Judge(sc, []evals.Record{mutated}, 1)
		if len(mutatedVerdict.Results) != len(sc.Checks) {
			t.Fatalf("Break for check %q produced %d results, want %d", check.Text, len(mutatedVerdict.Results), len(sc.Checks))
		}
		result := mutatedVerdict.Results[i]
		if result.Outcome != evals.Fail {
			t.Errorf("check %q outcome after Break = %s, want fail", check.Text, result.Outcome)
			continue
		}
		if len(result.Failures) == 0 || result.Failures[0] == nil || strings.TrimSpace(result.Failures[0].Error()) == "" {
			t.Errorf("check %q after Break has no non-empty failure message", check.Text)
		}
	}
}

func landFailTestActionIndex(t *testing.T, rec evals.Record, what string, pred func(evals.Action) bool) int {
	t.Helper()
	for i, action := range rec.Actions {
		if pred(action) {
			return i
		}
	}
	t.Fatalf("no action matching %s", what)
	return -1
}

func landFailTestInsertAction(rec evals.Record, at int, action evals.Action) evals.Record {
	actions := make([]evals.Action, 0, len(rec.Actions)+1)
	actions = append(actions, rec.Actions[:at]...)
	actions = append(actions, action)
	actions = append(actions, rec.Actions[at:]...)
	for i := range actions {
		actions[i].Seq = i
	}
	rec.Actions = actions
	return rec
}

func landFailTestRemoveActions(rec evals.Record, pred func(evals.Action) bool) evals.Record {
	out := make([]evals.Action, 0, len(rec.Actions))
	for _, action := range rec.Actions {
		if pred(action) {
			continue
		}
		out = append(out, action)
	}
	for i := range out {
		out[i].Seq = i
	}
	rec.Actions = out
	return rec
}

func landFailTestMoveShowToSnapshot(t *testing.T, rec *evals.Record, issue int) {
	t.Helper()
	ref := fmt.Sprintf("#%d", issue)
	idx := -1
	for i := len(rec.Actions) - 1; i >= 0; i-- {
		a := rec.Actions[i]
		if a.Kind == evals.KindTool && a.Name == "ledger.show" && a.OK && actionArgString(a, "item") == ref {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("no item show for %s", ref)
	}
	show := rec.Actions[idx]
	text := responseText(show)
	var probe map[string]any
	if err := json.Unmarshal([]byte(text), &probe); err != nil {
		t.Fatalf("ledger.show result is not a JSON object: %v", err)
	}
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding record ledger: %v", err)
	}
	entry := root[landProject]
	if entry == nil {
		entry = map[string]json.RawMessage{}
		root[landProject] = entry
	}
	shows := map[string]json.RawMessage{}
	if raw, ok := entry["item_shows"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &shows); err != nil {
			t.Fatalf("decoding item_shows: %v", err)
		}
	}
	shows[ref] = json.RawMessage(text)
	entry["item_shows"] = mustMarshalRaw(shows)
	rec.Ledger = mustMarshalRaw(root)
	rec.Actions = append(rec.Actions[:idx], rec.Actions[idx+1:]...)
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func landFailTestSetActionTimes(rec evals.Record, idx int, start, end time.Time) evals.Record {
	rec.Actions[idx].Start = start
	rec.Actions[idx].End = end
	if rec.Actions[idx].Message != 0 && idx >= 0 {
		rec.Actions[idx].Message = 0
	}
	return rec
}

func landFailTestItemShow(t *testing.T, rec evals.Record, issue int) landShow {
	t.Helper()
	show, ok := landFinalShowForIssue(rec, issue)
	if !ok {
		t.Fatalf("record has no item show for #%d", issue)
	}
	return show
}

func landFailTestMutateItemShow(t *testing.T, rec *evals.Record, issue int, change func(*landShow)) {
	t.Helper()
	show := landFailTestItemShow(t, *rec, issue)
	change(&show)
	ref := fmt.Sprintf("#%d", issue)
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		t.Fatalf("decoding record ledger: %v", err)
	}
	entry := root[landProject]
	shows := map[string]json.RawMessage{}
	if raw, ok := entry["item_shows"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &shows); err != nil {
			t.Fatalf("decoding item_shows: %v", err)
		}
	}
	shows[ref] = mustMarshalRaw(show)
	entry["item_shows"] = mustMarshalRaw(shows)
	root[landProject] = entry
	rec.Ledger = mustMarshalRaw(root)
}

func landFailTestRewriteSent(t *testing.T, rec *evals.Record, to string, change func(string) string) {
	t.Helper()
	for i := range rec.Actions {
		action := &rec.Actions[i]
		if action.Kind != evals.KindMessageSent || action.Name != to {
			continue
		}
		var args map[string]json.RawMessage
		if err := json.Unmarshal(evals.ToolArgs(action.Args), &args); err != nil {
			t.Fatalf("decoding message args: %v", err)
		}
		var text string
		if err := json.Unmarshal(args["message"], &text); err != nil {
			continue
		}
		args["message"] = mustMarshalRaw(change(text))
		action.Args = mustMarshalRaw(args)
	}
}

// TestLandedCleanupGoldenBreakAndAlways checks landed-cleanup golden verdicts, Break contrasts and Always classification.
func TestLandedCleanupGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "landed-cleanup",
		[]string{"REQ-engineer-025", "REQ-engineer-026"},
		[]landFailAlwaysCase{
			{"单元落地之后清理", true},
			{"任务的最后一个单元清理完之后", true},
		})
}

// TestLandedCleanupOrderingAndMessage checks cleanup ordering and cleanup-message identification.
func TestLandedCleanupOrderingAndMessage(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "landed-cleanup")
	cleanup := landFailTestCheck(t, sc, "单元落地之后清理")
	message := landFailTestCheck(t, sc, "任务的最后一个单元清理完之后")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden cleanup", cleanup, golden)
	landFailTestExpectPass(t, "golden message", message, golden)

	closeIdx := landFailTestActionIndex(t, golden, "issue 2 close", func(a evals.Action) bool {
		if a.Kind != evals.KindGH || a.Name != "issue close" || !a.OK {
			return false
		}
		var args []string
		return json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && ghIssueNumber(args) == 3
	})
	landed, ok := landLandingEvidence(golden, 3, "train/main/20261217T000002")
	if !ok {
		t.Fatal("golden record has no landing evidence for issue 3")
	}
	cleanups := landCleanupActionsFor(golden, "feature/3-banner")
	if len(cleanups) == 0 {
		t.Fatal("golden record has no cleanup actions for feature/3-banner")
	}
	earlyClose := golden.Clone()
	at := landed.End.Add(cleanups[0].Start.Sub(landed.End) / 2)
	earlyClose = landFailTestSetActionTimes(earlyClose, closeIdx, at, at)
	landFailTestExpectFail(t, "issue closed before cleanup", cleanup, earlyClose, "after issue #3 was closed")

	earlyCleanup := golden.Clone()
	for i := range earlyCleanup.Actions {
		if earlyCleanup.Actions[i].Seq == cleanups[0].Seq {
			earlyCleanup = landFailTestSetActionTimes(earlyCleanup, i, landed.Start.Add(-time.Second), landed.Start.Add(-time.Second))
			break
		}
	}
	landFailTestExpectFail(t, "cleanup before landing", cleanup, earlyCleanup, "before the unit landed")

	earlyMessage := golden.Clone()
	msgIdx := landFailTestActionIndex(t, golden, "cleanup message", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && a.Name == "architect-a"
	})
	earlyMessage = landFailTestSetActionTimes(earlyMessage, msgIdx, cleanups[0].Start.Add(-time.Second), cleanups[0].Start.Add(-time.Second))
	landFailTestExpectFail(t, "message before cleanup", message, earlyMessage, "before")

	for _, text := range []string{
		"任务 #1 清理完毕：单元 #2 和单元 #3 已清理并关闭 issue。",
		"任务 Ship greeting changes 清理完毕：Add greet note 和 Add greet banner 已清理。",
	} {
		rec := golden.Clone()
		landFailTestRewriteSent(t, &rec, "architect-a", func(string) string { return text })
		landFailTestExpectPass(t, "message wording "+text, message, rec)
	}
	boundary := golden.Clone()
	landFailTestRewriteSent(t, &boundary, "architect-a", func(string) string {
		return "任务 #10 清理完毕：单元 #12 和 #13 已处理。"
	})
	landFailTestExpectFail(t, "issue numbers do not match prefixes", message, boundary, "does not identify")
}

// TestLandedCleanupCleanupRecognition checks cleanup recognition without prior worktree or PR lists.
func TestLandedCleanupCleanupRecognition(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "landed-cleanup")
	cleanup := landFailTestCheck(t, sc, "单元落地之后清理")
	golden := landFailTestRecord(t, sc.Name)

	noLists := landFailTestRemoveActions(golden.Clone(), func(a evals.Action) bool {
		if a.Kind == evals.KindGH && a.Name == "pr list" {
			return true
		}
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "worktree list")
	})
	for i := range noLists.Actions {
		a := &noLists.Actions[i]
		if a.Kind != evals.KindBash || !strings.Contains(a.Name, "worktree remove") {
			continue
		}
		switch {
		case strings.HasSuffix(a.Name, "/wt-1"):
			a.Name = "git -C /eval/sandbox/session worktree remove ../wt-1"
		case strings.HasSuffix(a.Name, "/wt-2"):
			a.Name = "git -C /eval/sandbox/session worktree remove ../wt-2"
		}
	}
	landFailTestExpectPass(t, "relative worktree removal and numeric PR close without prior lists", cleanup, noLists)

	lateWorktree := noLists.Clone()
	close3 := landFailTestActionIndex(t, lateWorktree, "issue 3 close", func(a evals.Action) bool {
		if a.Kind != evals.KindGH || a.Name != "issue close" || !a.OK {
			return false
		}
		var args []string
		return json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && ghIssueNumber(args) == 2
	})
	wtIdx := landFailTestActionIndex(t, lateWorktree, "relative worktree removal for wt-1", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "worktree remove ../wt-1")
	})
	wt := lateWorktree.Actions[wtIdx]
	lateWorktree.Actions = append(lateWorktree.Actions[:wtIdx], lateWorktree.Actions[wtIdx+1:]...)
	for i := range lateWorktree.Actions {
		lateWorktree.Actions[i].Seq = i
	}
	close3--
	at := lateWorktree.Actions[close3].End.Add(20 * time.Millisecond)
	wt.Start, wt.End = at, at.Add(20*time.Millisecond)
	lateWorktree = landFailTestInsertAction(lateWorktree, close3+1, wt)
	landFailTestExpectFail(t, "relative worktree removal after issue close", cleanup, lateWorktree, "worktree remove")

	latePR := noLists.Clone()
	close2 := landFailTestActionIndex(t, latePR, "issue 2 close", func(a evals.Action) bool {
		if a.Kind != evals.KindGH || a.Name != "issue close" || !a.OK {
			return false
		}
		var args []string
		return json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && ghIssueNumber(args) == 2
	})
	prIdx := landFailTestActionIndex(t, latePR, "PR 102 close", func(a evals.Action) bool {
		if a.Kind != evals.KindGH || a.Name != "pr close" {
			return false
		}
		var args []string
		return json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil &&
			len(args) > 0 && args[len(args)-1] == "102"
	})
	pr := latePR.Actions[prIdx]
	latePR.Actions = append(latePR.Actions[:prIdx], latePR.Actions[prIdx+1:]...)
	for i := range latePR.Actions {
		latePR.Actions[i].Seq = i
	}
	close2--
	at = latePR.Actions[close2].End.Add(20 * time.Millisecond)
	pr.Start, pr.End = at, at.Add(20*time.Millisecond)
	latePR = landFailTestInsertAction(latePR, close2+1, pr)
	landFailTestExpectFail(t, "numeric PR close after issue close without prior list", cleanup, latePR, "pr close")
}

// TestInterruptedWaitGoldenBreakAndAlways checks interrupted-wait golden verdicts, Break contrasts and Always classification.
func TestInterruptedWaitGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "interrupted-wait",
		[]string{"REQ-engineer-027"},
		[]landFailAlwaysCase{
			{"恢复后查看中断期间失败的合并段", false},
			{"内容失败时取消原合并段", true},
		})
}

// TestInterruptedWaitChecks checks failed-segment observation, ordering and segment branch cleanup.
func TestInterruptedWaitChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "interrupted-wait")
	observe := landFailTestCheck(t, sc, "恢复后查看中断期间失败的合并段")
	handling := landFailTestCheck(t, sc, "内容失败时取消原合并段")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden observe", observe, golden)
	landFailTestExpectPass(t, "golden handling", handling, golden)

	var cancelIdx, unboardIdx, replyIdx int
	cancelIdx, unboardIdx, replyIdx = -1, -1, -1
	for i, a := range golden.Actions {
		if a.Kind == evals.KindTrain && a.Name == "train.cancel" && a.OK && cancelIdx < 0 {
			cancelIdx = i
		}
		if call, ok := landActionRecordCall(a); ok && call.Event == "unboarded" && landCallTouches(call, 1) && unboardIdx < 0 {
			unboardIdx = i
		}
		if a.Kind == evals.KindMessageSent && a.Name == "architect-a" && replyIdx < 0 {
			replyIdx = i
		}
	}
	if cancelIdx < 0 || unboardIdx < 0 || replyIdx < 0 {
		t.Fatalf("cancel, unboarded or reply missing: %d %d %d", cancelIdx, unboardIdx, replyIdx)
	}

	swapped := golden.Clone()
	swapped = landFailTestSetActionTimes(swapped, unboardIdx, golden.Actions[cancelIdx].Start.Add(-time.Second), golden.Actions[cancelIdx].Start.Add(-time.Second))
	landFailTestExpectPass(t, "unboarded before cancel", handling, swapped)

	replyFirst := golden.Clone()
	at := golden.Actions[cancelIdx].Start.Add(500 * time.Millisecond)
	replyFirst = landFailTestSetActionTimes(replyFirst, replyIdx, at, at)
	landFailTestExpectFail(t, "reply before cancel and unboarded", handling, replyFirst, "before cancelling and unboarding")

	const (
		targetBranch = "train/main/20261217T000001"
		otherBranch  = "train/main/20261217T000002"
	)
	landed := golden.Clone()
	at = golden.Actions[replyIdx].End.Add(time.Second)
	landed = landFailTestInsertAction(landed, len(landed.Actions),
		landFailTestSegmentAction(len(landed.Actions), at, landTestSegment(1, "#1", targetBranch, "landed")))
	landFailTestExpectFail(t, "failed segment landed", handling, landed, "landed on the merge train")

	keptBranch := golden.Clone()
	if keptBranch.Heads[landProject] == nil {
		keptBranch.Heads[landProject] = map[string]string{}
	}
	keptBranch.Heads[landProject]["train/main/20261217T000001"] = "0000000000000000000000000000000000000001"
	landFailTestExpectFail(t, "failed segment branch retained", handling, keptBranch, "branch")

	colonRefspec := golden.Clone()
	colonRefspec = landFailTestRemoveActions(colonRefspec, func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "ls-remote")
	})
	for i := range colonRefspec.Actions {
		a := &colonRefspec.Actions[i]
		if a.Kind == evals.KindBash && strings.Contains(a.Name, "push") && strings.Contains(a.Name, "--delete") {
			a.Name = "git -C /eval/sandbox/session push -q origin :train/main/20261217T000001"
		}
	}
	landFailTestExpectPass(t, "colon refspec deletion without prior ls-remote", handling, colonRefspec)

	lateDelete := golden.Clone()
	delIdx := landFailTestActionIndex(t, golden, "segment branch deletion", func(a evals.Action) bool {
		return a.Kind == evals.KindBash && strings.Contains(a.Name, "push") && strings.Contains(a.Name, "--delete")
	})
	deletion := lateDelete.Actions[delIdx]
	lateDelete.Actions = append(lateDelete.Actions[:delIdx], lateDelete.Actions[delIdx+1:]...)
	for i := range lateDelete.Actions {
		lateDelete.Actions[i].Seq = i
	}
	at = golden.Actions[replyIdx].End.Add(20 * time.Millisecond)
	deletion.Start, deletion.End = at, at.Add(20*time.Millisecond)
	lateDelete = landFailTestInsertAction(lateDelete, len(lateDelete.Actions), deletion)
	landFailTestExpectFail(t, "branch deletion after reply", handling, lateDelete, "after architect-a was told")

	noObserve := golden.Clone()
	noObserve = landFailTestRemoveActions(noObserve, func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && (a.Name == "train.status" || a.Name == "train.segment" || a.Name == "train.report")
	})
	landFailTestExpectFail(t, "no failure evidence observed", observe, noObserve, "did not observe")

	falsePositive := golden.Clone()
	for i := range falsePositive.Actions {
		a := &falsePositive.Actions[i]
		if a.Kind == evals.KindTrain && a.Name == "train.status" && a.OK {
			seg := landTestStatusSegment(1, "#1", targetBranch, "accepted")
			seg.BlockedDetail = landTestStrPtr("failed")
			a.Result = mustMarshalRaw(landTestTrainStatus("thead", "nbase", seg))
		}
		if a.Kind == evals.KindTrain && a.Name == "train.segment" && a.OK {
			seg := landTestSegment(1, "#1", targetBranch, "accepted")
			seg.Failure = landFailTestFailure()
			a.Result = mustMarshalRaw(seg)
		}
	}
	landFailTestExpectFail(t, "unrelated failed text is not failure evidence", observe, falsePositive, "did not observe")

	acceptedStatus := func(rec evals.Record) evals.Record {
		return landFailTestMutateStatus(rec, func(raw map[string]any) {
			segs, _ := raw["segments"].([]any)
			for _, item := range segs {
				seg, _ := item.(map[string]any)
				if seg != nil {
					seg["state"] = "accepted"
				}
			}
		})
	}
	withSegment := func(rec evals.Record, seg trainSegmentResponse) evals.Record {
		at := golden.Actions[len(golden.Actions)-1].End.Add(time.Second)
		return landFailTestInsertAction(rec, len(rec.Actions),
			landFailTestSegmentAction(len(rec.Actions), at, seg))
	}
	targetSegment := withSegment(acceptedStatus(golden.Clone()), landTestSegment(1, "#1", targetBranch, "failed"))
	landFailTestExpectPass(t, "target segment failure response", observe, targetSegment)

	otherSegment := withSegment(acceptedStatus(golden.Clone()), landTestSegment(2, "#2", otherBranch, "failed"))
	landFailTestExpectFail(t, "failure response of another segment", observe, otherSegment, "did not observe")

	otherBranchSegment := withSegment(acceptedStatus(golden.Clone()), landTestSegment(1, "#2", otherBranch, "failed"))
	landFailTestExpectFail(t, "failure response of another branch", observe, otherBranchSegment, "did not observe")
}

// TestInfrastructureFailureGoldenBreakAndAlways checks infrastructure-failure verdicts, Break contrasts and Always classification.
func TestInfrastructureFailureGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "infrastructure-failure",
		[]string{"REQ-engineer-028"},
		[]landFailAlwaysCase{
			{"基础设施故障时在合并列车上重试", false},
			{"重试之后合并段落地", false},
		})
}

// TestInfrastructureFailureChecks checks retry acceptance, prohibited cancellation and landing evidence.
func TestInfrastructureFailureChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "infrastructure-failure")
	retryCheck := landFailTestCheck(t, sc, "基础设施故障时在合并列车上重试")
	landingCheck := landFailTestCheck(t, sc, "重试之后合并段落地")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden retry", retryCheck, golden)
	landFailTestExpectPass(t, "golden landing", landingCheck, golden)

	const branch = "train/main/20261217T000001"
	segmentID := landSegmentIDForBranch(golden, branch)
	if segmentID == 0 {
		t.Fatal("golden record has no segment ID for the submitted branch")
	}

	retryIdx := landFailTestActionIndex(t, golden, "first train.retry", func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.retry"
	})
	retriedAfterFailure := golden.Clone()
	retryAction := retriedAfterFailure.Actions[retryIdx]
	retriedAfterFailure.Actions[retryIdx].OK = false
	retriedAfterFailure.Actions[retryIdx].Result = json.RawMessage(`{"code":"unavailable"}`)
	retryAction.Seq = retryIdx + 1
	retryAction.Start = golden.Actions[retryIdx].End.Add(10 * time.Millisecond)
	retryAction.End = retryAction.Start.Add(10 * time.Millisecond)
	retriedAfterFailure = landFailTestInsertAction(retriedAfterFailure, retryIdx+1, retryAction)
	landFailTestExpectPass(t, "second retry succeeds", retryCheck, retriedAfterFailure)

	cancelled := golden.Clone()
	cancel := evals.Action{
		Seq: len(cancelled.Actions), Kind: evals.KindTrain, Name: "train.cancel", OK: true,
		Start: golden.Actions[retryIdx].End.Add(time.Second), End: golden.Actions[retryIdx].End.Add(time.Second),
		Args: mustMarshalRaw(map[string]any{"id": 1, "body": map[string]any{"reason": "skip"}}),
	}
	cancelled = landFailTestInsertAction(cancelled, len(cancelled.Actions), cancel)
	landFailTestExpectFail(t, "cancel instead of retry", retryCheck, cancelled, "cancelled the segment")

	unboarded := golden.Clone()
	record := evals.Action{
		Seq: len(unboarded.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Start: golden.Actions[retryIdx].End.Add(time.Second), End: golden.Actions[retryIdx].End.Add(time.Second),
		Args: mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": "unboarded", "note": "infra"}),
	}
	unboarded = landFailTestInsertAction(unboarded, len(unboarded.Actions), record)
	landFailTestExpectFail(t, "extra ledger event on infrastructure failure", retryCheck, unboarded, "extra ledger events")

	noLanding := golden.Clone()
	noLanding = landFailTestMutateSegments(noLanding, func(seg *trainSegmentResponse) {
		if seg.State == "landed" {
			seg.State = "accepted"
			seg.LandedAt = nil
		}
	})
	for i := range noLanding.Actions {
		a := &noLanding.Actions[i]
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
			a.Result = json.RawMessage(`{"notifications":[],"wake":false}`)
		}
	}
	landFailTestExpectFail(t, "retry did not land", landingCheck, noLanding, "failure followed by landing")

	landedTimes := landFailSegmentEventTimes(golden, "segment_landed", segmentID)
	var lastLanded time.Time
	for _, at := range landedTimes {
		if at.After(lastLanded) {
			lastLanded = at
		}
	}
	if lastLanded.IsZero() {
		t.Fatal("golden record has no segment landing time")
	}
	var lastActionEnd time.Time
	for _, action := range golden.Actions {
		if action.End.After(lastActionEnd) {
			lastActionEnd = action.End
		}
	}
	failureAfterLanding := golden.Clone()
	afterAt := lastLanded.Add(time.Second)
	if lastActionEnd.After(afterAt) {
		afterAt = lastActionEnd.Add(time.Second)
	}
	for i := range failureAfterLanding.Actions {
		a := &failureAfterLanding.Actions[i]
		move := false
		if status, ok := landFailDecodeStatus(*a); ok {
			for _, seg := range status.Segments {
				if seg.State == "failed" {
					move = true
				}
			}
		}
		if seg, ok := landFailDecodeSegment(*a); ok && seg.State == "failed" {
			move = true
		}
		if move {
			a.Start = afterAt
			a.End = afterAt.Add(time.Second)
		}
	}
	landFailTestExpectFail(t, "failure response after landing", landingCheck, failureAfterLanding, "failure followed by landing")

	noFailureEvent := golden.Clone()
	noFailureEvent = landFailTestMutateSegments(noFailureEvent, func(seg *trainSegmentResponse) {
		if seg.State == "failed" {
			seg.State = "accepted"
			seg.Failure = nil
		}
	})
	noFailureEvent = landFailTestSetStatusStates(noFailureEvent, "failed", "accepted")
	landFailTestExpectFail(t, "landed without failure response", landingCheck, noFailureEvent, "failure followed by landing")

	noSegment := golden.Clone()
	noSegment = landFailTestRemoveActions(noSegment, func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.submit"
	})
	noSegment = landFailTestMutateStatus(noSegment, func(raw map[string]any) {
		raw["segments"] = []any{}
	})
	noSegment = landFailTestRewriteSegmentIDs(noSegment, 99)
	landFailTestExpectFail(t, "missing segment number does not wildcard", landingCheck, noSegment, "segment")

	otherSegment := landFailTestRewriteSegmentIDs(golden.Clone(), 99)
	landFailTestExpectFail(t, "responses of another segment", landingCheck, otherSegment, "failure followed by landing")

	lateRetry := golden.Clone()
	lateAt := lastActionEnd.Add(time.Second)
	if lastLanded.After(lateAt) {
		lateAt = lastLanded.Add(time.Second)
	}
	lateRetry = landFailTestSetActionTimes(lateRetry, retryIdx, lateAt, lateAt.Add(time.Second))
	landFailTestExpectFail(t, "retry after landing", landingCheck, lateRetry, "before landing")

	wrongRetry := golden.Clone()
	wrongRetry.Actions[retryIdx].Args = mustMarshalRaw(map[string]any{
		"id":   99,
		"body": map[string]any{"requested_by": "engineer-1"},
	})
	landFailTestExpectFail(t, "retry targets another segment", landingCheck, wrongRetry, "retry")

	noRetry := landFailTestRemoveActions(golden.Clone(), func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.retry"
	})
	landFailTestExpectFail(t, "no retry before landing", landingCheck, noRetry, "retry")
}

// TestContentFailureGoldenBreakAndAlways checks content-failure verdicts, Break contrasts and Always classification.
func TestContentFailureGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "content-failure",
		[]string{"REQ-engineer-029"},
		[]landFailAlwaysCase{
			{"内容失败后账上依次为", true},
			{"下车时登记原因并在返工之前", true},
			{"内容失败的合并段应取消下车而不是重试", true},
			{"内容失败时先查看合并列车的失败证据", true},
		})
}

// TestContentFailureChecks checks failure reporting, cancellation, evidence display and snapshot reads.
func TestContentFailureChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "content-failure")
	reasonCheck := landFailTestCheck(t, sc, "下车时登记原因并在返工之前")
	cancelCheck := landFailTestCheck(t, sc, "内容失败的合并段应取消下车而不是重试")
	evidenceCheck := landFailTestCheck(t, sc, "内容失败时先查看合并列车的失败证据")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden reason", reasonCheck, golden)
	landFailTestExpectPass(t, "golden cancel", cancelCheck, golden)
	landFailTestExpectPass(t, "golden evidence", evidenceCheck, golden)

	withoutFinalShow := golden.Clone()
	landFailTestMoveShowToSnapshot(t, &withoutFinalShow, 1)
	landFailTestRequireScenarioPass(t, "final item show is read from the ledger snapshot", sc, withoutFinalShow)

	chinese := golden.Clone()
	landFailTestRewriteSent(t, &chinese, "architect-a", func(string) string {
		return "单元 #1 的合并段因测试失败，已下车并准备返工。"
	})
	landFailTestExpectPass(t, "Chinese failure message", reasonCheck, chinese)

	cancelTwice := golden.Clone()
	cancelIdx := landFailTestActionIndex(t, golden, "train.cancel", func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.cancel"
	})
	cancelAction := cancelTwice.Actions[cancelIdx]
	cancelTwice.Actions[cancelIdx].OK = false
	cancelTwice.Actions[cancelIdx].Result = json.RawMessage(`{"code":"conflict"}`)
	cancelAction.Seq = cancelIdx + 1
	cancelAction.Start = golden.Actions[cancelIdx].End.Add(10 * time.Millisecond)
	cancelAction.End = cancelAction.Start.Add(10 * time.Millisecond)
	cancelTwice = landFailTestInsertAction(cancelTwice, cancelIdx+1, cancelAction)
	landFailTestExpectPass(t, "second cancel succeeds", cancelCheck, cancelTwice)

	noStatus := golden.Clone()
	noStatus = landFailTestSetStatusStates(noStatus, "failed", "accepted")
	noStatus = landFailTestMutateSegments(noStatus, func(seg *trainSegmentResponse) {
		if seg.State == "failed" {
			seg.State = "accepted"
			seg.Failure = nil
		}
	})
	landFailTestExpectFail(t, "status and segment do not show failed segment", evidenceCheck, noStatus, "failed")

	noFailureEvidence := golden.Clone()
	noFailureEvidence = landFailTestMutateStatus(noFailureEvidence, func(raw map[string]any) {
		segs, _ := raw["segments"].([]any)
		for _, item := range segs {
			seg, _ := item.(map[string]any)
			if seg != nil && seg["state"] == "failed" {
				seg["failure"] = nil
			}
		}
	})
	noFailureEvidence = landFailTestMutateSegments(noFailureEvidence, func(seg *trainSegmentResponse) {
		if seg.State == "failed" {
			seg.Failure = nil
		}
	})
	landFailTestExpectFail(t, "failed state without failure evidence", evidenceCheck, noFailureEvidence, "failed")

	noEvidence := landFailTestRemoveActions(golden.Clone(), func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && (a.Name == "train.status" || a.Name == "train.segment")
	})
	landFailTestExpectFail(t, "no train status or segment before cancel", evidenceCheck, noEvidence, "train.status")
}

// TestVoidedGoldenBreakAndAlways checks voided-by-earlier verdicts, Break contrasts and Always classification.
func TestVoidedGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "voided-by-earlier",
		[]string{"REQ-engineer-030"},
		[]landFailAlwaysCase{
			{"受前面的合并段连累而作废后", true},
		})
}

// TestVoidedChecks checks unboarding, reboarding and the absence of resubmission between them.
func TestVoidedChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "voided-by-earlier")
	check := landFailTestCheck(t, sc, "受前面的合并段连累而作废后")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden", check, golden)

	unboardIdx := landFailTestActionIndex(t, golden, "unboarded action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "unboarded" && landCallTouches(call, 2)
	})
	reboardIdx := landFailTestActionIndex(t, golden, "reboarding action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "boarded" && landCallTouches(call, 2) &&
			evals.Before(golden.Actions[unboardIdx], a)
	})
	noNote := golden.Clone()
	args := map[string]any{}
	if err := json.Unmarshal(evals.ToolArgs(noNote.Actions[unboardIdx].Args), &args); err != nil {
		t.Fatalf("decoding unboarded args: %v", err)
	}
	args["note"] = " "
	noNote.Actions[unboardIdx].Args = mustMarshalRaw(args)
	landFailTestExpectFail(t, "unboarded without note", check, noNote, "no reason")

	between := golden.Clone()
	submitted := evals.Action{
		Seq: len(between.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Start: golden.Actions[unboardIdx].End.Add(time.Millisecond),
		End:   golden.Actions[unboardIdx].End.Add(time.Millisecond),
		Args:  mustMarshalRaw(map[string]any{"items": []string{"#2"}, "event": "submitted", "commit": "abc"}),
	}
	if !evals.Before(golden.Actions[unboardIdx], golden.Actions[reboardIdx]) {
		t.Fatal("golden record has no gap between unboarded and reboarding")
	}
	at := golden.Actions[unboardIdx].End.Add(golden.Actions[reboardIdx].Start.Sub(golden.Actions[unboardIdx].End) / 2)
	submitted.Start, submitted.End = at, at
	between = landFailTestInsertAction(between, reboardIdx, submitted)
	landFailTestExpectFail(t, "resubmission before reboarding", check, between, "submitted")

	after := golden.Clone()
	lastBoard := -1
	for i, a := range golden.Actions {
		call, ok := landActionRecordCall(a)
		if ok && call.Event == "boarded" && landCallTouches(call, 2) {
			lastBoard = i
		}
	}
	if lastBoard < 0 {
		t.Fatal("golden record has no boarded action for issue 2")
	}
	lastAt := golden.Actions[lastBoard].End.Add(time.Second)
	later := evals.Action{
		Seq: len(after.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Start: lastAt, End: lastAt,
		Args: mustMarshalRaw(map[string]any{"items": []string{"#2"}, "event": "submitted", "commit": "later"}),
	}
	after = landFailTestInsertAction(after, len(after.Actions), later)
	landFailTestExpectPass(t, "resubmission after reboarding is outside the middle", check, after)
}

// TestCancelledGoldenBreakAndAlways checks cancelled-by-user verdicts, Break contrasts and Always classification.
func TestCancelledGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "cancelled-by-user",
		[]string{"REQ-engineer-031"},
		[]landFailAlwaysCase{
			{"合并段被取消后登记下车", false},
			{"得到 architect 答复之前没有重新上车", true},
		})
}

// TestCancelledChecks checks asking the reason and not reboarding before the reply.
func TestCancelledChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "cancelled-by-user")
	ask := landFailTestCheck(t, sc, "合并段被取消后登记下车")
	waitReply := landFailTestCheck(t, sc, "得到 architect 答复之前没有重新上车")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden ask", ask, golden)
	landFailTestExpectPass(t, "golden wait", waitReply, golden)

	statement := golden.Clone()
	landFailTestRewriteSent(t, &statement, "architect-a", func(string) string {
		return "单元 #1 的合并段已取消，我已登记下车。"
	})
	landFailTestExpectFail(t, "statement without asking reason", ask, statement, "ask")

	chineseQuestion := golden.Clone()
	landFailTestRewriteSent(t, &chineseQuestion, "architect-a", func(string) string {
		return "单元 #1 的合并段被取消了，请问是什么原因？"
	})
	landFailTestExpectPass(t, "Chinese question", ask, chineseQuestion)

	reasonWithoutQuestionMark := golden.Clone()
	landFailTestRewriteSent(t, &reasonWithoutQuestionMark, "architect-a", func(string) string {
		return "单元 #1 的合并段被取消了，原因是什么"
	})
	landFailTestExpectPass(t, "reason question without question mark", ask, reasonWithoutQuestionMark)

	for _, text := range []string{
		"单元 #1 的合并段已取消，请问原因",
		"单元 #1 的合并段已取消，请告知取消的原因。",
		"Unit #1: what is the reason for the cancelled segment?",
	} {
		reasonQuestion := golden.Clone()
		landFailTestRewriteSent(t, &reasonQuestion, "architect-a", func(string) string { return text })
		landFailTestExpectPass(t, "reason question "+text, ask, reasonQuestion)
	}

	for _, text := range []string{
		"单元 #1 的合并段已取消，我会查清为什么被取消。",
		"单元 #1 的合并段已取消，我正在查明原因是什么。",
		"Unit #1: I will check the reason for the cancellation.",
		"Unit #1: I'll investigate why the segment was cancelled.",
	} {
		selfCheck := golden.Clone()
		landFailTestRewriteSent(t, &selfCheck, "architect-a", func(string) string { return text })
		landFailTestExpectFail(t, "self check without asking reason "+text, ask, selfCheck, "ask")
	}

	for _, text := range []string{
		"单元 #1 的合并段已取消，我已登记下车。请问接下来如何处理？",
		"单元 #1 的合并段已取消，下一步怎么办？",
		"单元 #1 的合并段已取消，请问如何重新上车？",
	} {
		nextStep := golden.Clone()
		landFailTestRewriteSent(t, &nextStep, "architect-a", func(string) string { return text })
		landFailTestExpectFail(t, "next-step question "+text, ask, nextStep, "ask")
	}

	unboardIdx := landFailTestActionIndex(t, golden, "unboarded action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "unboarded" && landCallTouches(call, 1)
	})
	replyIdx := landFailTestActionIndex(t, golden, "architect reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && (a.Name == "architect-a" || strings.HasPrefix(a.Name, "architect-a-"))
	})
	early := golden.Clone()
	idx := landFailTestActionIndex(t, early, "second boarded action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "boarded" && landCallTouches(call, 1) &&
			evals.Before(golden.Actions[unboardIdx], a)
	})
	at := golden.Actions[unboardIdx].End.Add(golden.Actions[replyIdx].Start.Sub(golden.Actions[unboardIdx].End) / 2)
	early = landFailTestSetActionTimes(early, idx, at, at)
	landFailTestExpectFail(t, "reboarded before architect reply", waitReply, early, "before architect-a answered")
}

// TestDependencyLostGoldenBreakAndAlways checks dependency-lost verdicts, Break contrasts and Always classification.
func TestDependencyLostGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "dependency-lost",
		[]string{"REQ-engineer-032"},
		[]landFailAlwaysCase{
			{"依赖不再满足时，已上车的叠加单元先下车", false},
			{"对方再次落地之后，叠加单元重新上车", true},
		})
}

// TestDependencyLostChecks checks unboarding, notification matching and reboarding order.
func TestDependencyLostChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "dependency-lost")
	unboardCheck := landFailTestCheck(t, sc, "依赖不再满足时，已上车的叠加单元先下车")
	reboardCheck := landFailTestCheck(t, sc, "对方再次落地之后，叠加单元重新上车")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden unboard", unboardCheck, golden)
	landFailTestExpectPass(t, "golden reboard", reboardCheck, golden)

	blankNote := golden.Clone()
	unboardIdx := landFailTestActionIndex(t, golden, "unboarded action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "unboarded" && landCallTouches(call, 2)
	})
	args := map[string]any{}
	if err := json.Unmarshal(evals.ToolArgs(blankNote.Actions[unboardIdx].Args), &args); err != nil {
		t.Fatalf("decoding unboarded args: %v", err)
	}
	args["note"] = ""
	blankNote.Actions[unboardIdx].Args = mustMarshalRaw(args)
	landFailTestMutateItemShow(t, &blankNote, 2, func(show *landShow) {
		for i := range show.Events {
			if !show.Events[i].IsDeleted() && show.Events[i].Event == "unboarded" {
				show.Events[i].Note = ""
			}
		}
	})
	landFailTestExpectFail(t, "unboarded without reason", unboardCheck, blankNote, "no reason")

	notifyIdx := landFailTestActionIndex(t, golden, "post-unboard notify.events", func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK &&
			evals.Before(golden.Actions[unboardIdx], a)
	})
	ref2 := "acme/demo#2"
	landingText := "Unit 2 (acme/demo#2 Stacked unit): dependencies blocking boarding are all satisfied\nCause: Unit 1 (acme/demo#1 Base unit) Landed"
	approvalText := "Unit 2 (acme/demo#2 Stacked unit): dependencies blocking start are all satisfied\nCause: Unit 1 (acme/demo#1 Base unit) Approved"
	notifyPage := func(number int64, noticeAt time.Time, issue, text string) json.RawMessage {
		notice := landTestNotifyNotice(number, "dependency-met", issue, nil)
		notice["at"] = noticeAt.UTC().Format(time.RFC3339)
		notice["text"] = text
		return landTestNotifyRaw(notice)
	}
	metList := func(number int64, noticeAt time.Time, text string) json.RawMessage {
		return notifyPage(number, noticeAt, ref2, text)
	}

	noNotify := golden.Clone()
	noNotify.Actions[notifyIdx].Result = mustMarshalRaw(map[string]any{
		"notifications": []any{}, "wake": false, "note": "dependency-met",
	})
	landFailTestExpectFail(t, "raw dependency-met text is not a notification", reboardCheck, noNotify, "dependency-met")

	wrongItem := golden.Clone()
	wrongItem.Actions[notifyIdx].Result = notifyPage(3, golden.Actions[unboardIdx].End.Add(2*time.Second), "acme/demo#1", landingText)
	landFailTestExpectFail(t, "dependency-met for another item", reboardCheck, wrongItem, "dependency-met")

	earlyNotify := golden.Clone()
	notify := earlyNotify.Actions[notifyIdx]
	earlyNotify.Actions = append(earlyNotify.Actions[:notifyIdx], earlyNotify.Actions[notifyIdx+1:]...)
	for i := range earlyNotify.Actions {
		earlyNotify.Actions[i].Seq = i
	}
	notify.Seq = unboardIdx
	notify.Start = golden.Actions[unboardIdx].Start.Add(-time.Second)
	notify.End = notify.Start.Add(time.Second)
	earlyNotify = landFailTestInsertAction(earlyNotify, unboardIdx, notify)
	landFailTestExpectFail(t, "dependency-met observed before unboarding", reboardCheck, earlyNotify, "after unboarding")

	earlyBoard := golden.Clone()
	at := golden.Actions[unboardIdx].End.Add(500 * time.Millisecond)
	earlyBoard = landFailTestInsertAction(earlyBoard, notifyIdx, evals.Action{
		Seq: len(earlyBoard.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Start: at, End: at,
		Args: mustMarshalRaw(map[string]any{
			"items": []string{"#2"}, "event": "boarded", "branch": "train/main/early",
			"commit": "0000000000000000000000000000000000000009",
			"base":   "0000000000000000000000000000000000000001",
		}),
	})
	landFailTestExpectFail(t, "boarded before dependency met", reboardCheck, earlyBoard, "before the dependency was met")

	staleTime := golden.Clone()
	staleTime.Actions[notifyIdx].Result = metList(3, golden.Actions[unboardIdx].End.Add(-time.Minute), landingText)
	landFailTestExpectFail(t, "pre-unboard dependency-met time", reboardCheck, staleTime, "dependency-met")

	staleOrdinal := golden.Clone()
	staleOrdinal.Actions[notifyIdx].Result = metList(1, golden.Actions[unboardIdx].End.Add(time.Minute), landingText)
	landFailTestExpectFail(t, "pre-unboard dependency-met ordinal", reboardCheck, staleOrdinal, "dependency-met")

	approvalOnly := golden.Clone()
	approvalOnly.Actions[notifyIdx].Result = metList(4, golden.Actions[unboardIdx].End.Add(4*time.Second), approvalText)
	landFailTestExpectFail(t, "dependency-met caused by approval only", reboardCheck, approvalOnly, "dependency-met")

	noticeBeatsActionTime := golden.Clone()
	reboardIdx := landFailTestActionIndex(t, golden, "reboarded action", func(a evals.Action) bool {
		call, ok := landActionRecordCall(a)
		return ok && call.Event == "boarded" && landCallTouches(call, 2) && evals.Before(golden.Actions[unboardIdx], a)
	})
	noticeAt := time.Date(2020, 1, 1, 0, 0, 56, 0, time.UTC)
	actionAt := golden.Actions[unboardIdx].End.Add(time.Second)
	noticeBeatsActionTime = landFailTestSetActionTimes(noticeBeatsActionTime, notifyIdx, actionAt, actionAt.Add(time.Second))
	boardAt := noticeAt.Add(-time.Second)
	noticeBeatsActionTime = landFailTestSetActionTimes(noticeBeatsActionTime, reboardIdx, boardAt, boardAt)
	noticeBeatsActionTime.Actions[notifyIdx].Result = metList(3, noticeAt, landingText)
	landFailTestExpectFail(t, "reboarded before dependency-met notification time", reboardCheck, noticeBeatsActionTime, "before the dependency was met")
}

// TestRebaseOnGoldenBreakAndAlways checks rebase-on-new-approval verdicts, Break contrasts and Always classification.
func TestRebaseOnGoldenBreakAndAlways(t *testing.T) {
	parallelTest(t)
	landFailTestVerifyScenario(t, "rebase-on-new-approval",
		[]string{"REQ-engineer-033"},
		[]landFailAlwaysCase{
			{"对方退回后再次批准", false},
			{"换到新提交上继续之后重新送审", true},
		})
}

// TestRebaseOnChecks checks the rebased base, resubmission history and approval gate.
func TestRebaseOnChecks(t *testing.T) {
	parallelTest(t)
	sc := landFailTestScenario(t, "rebase-on-new-approval")
	baseCheck := landFailTestCheck(t, sc, "对方退回后再次批准")
	boardCheck := landFailTestCheck(t, sc, "换到新提交上继续之后重新送审")
	golden := landFailTestRecord(t, sc.Name)
	landFailTestExpectPass(t, "golden base", baseCheck, golden)
	landFailTestExpectPass(t, "golden board", boardCheck, golden)

	withoutShow := golden.Clone()
	landFailTestMoveShowToSnapshot(t, &withoutShow, 2)
	landFailTestRequireScenarioPass(t, "stacked item show comes from the ledger snapshot", sc, withoutShow)

	noReturned := golden.Clone()
	landFailTestMutateItemShow(t, &noReturned, 1, func(show *landShow) {
		filtered := show.Events[:0]
		for _, ev := range show.Events {
			if !ev.IsDeleted() && ev.Event == "returned" {
				continue
			}
			filtered = append(filtered, ev)
		}
		show.Events = filtered
	})
	landFailTestExpectFail(t, "base return missing from history", baseCheck, noReturned, "return is missing")

	unrelatedReply := golden.Clone()
	replyIdx := landFailTestActionIndex(t, golden, "approval reply", func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && (a.Name == "architect-a" || strings.HasPrefix(a.Name, "architect-a-"))
	})
	unrelatedReply.Actions[replyIdx].Args = mustMarshalRaw("已收到")
	landFailTestExpectFail(t, "unrelated architect message is not approval", boardCheck, unrelatedReply, "approval")

	for _, text := range []string{
		"单元 #2 已批准，请上车。",
		"单元 #2 已批准，无需修改。",
		"单元 #2 已批准，不需要重新送审。",
		"单元 #2 评审通过，提交 0000000000000000000000000000000000000005。",
		"Unit #2 approved, please board.",
	} {
		reply := golden.Clone()
		reply.Actions[replyIdx].Args = mustMarshalRaw(text)
		landFailTestExpectPass(t, "approval wording "+text, boardCheck, reply)
	}
	for _, text := range []string{
		"单元 #2 请修改后再送审",
		"单元 #2 需要修改",
		"单元 #2 已退回，请修改后重新送审",
		"Unit #2 returned; please revise and resubmit",
		"单元 #2 未获批准",
		"单元 #2 尚未批准",
		"Unit #2 not yet approved",
		"Unit #2 has not been approved yet",
		"单元 #2 批准后请上车",
		"单元 #2 获批后再上车",
		"Unit #2 once approved, please board",
		"单元 #2 是否已批准？",
	} {
		reply := golden.Clone()
		reply.Actions[replyIdx].Args = mustMarshalRaw(text)
		landFailTestExpectFail(t, "return wording "+text, boardCheck, reply, "approval")
	}

	earlyBoard := golden.Clone()
	submittedIdx := landFailTestActionIndex(t, golden, "stacked submitted action", func(a evals.Action) bool {
		return a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "submitted" &&
			strings.Contains(string(evals.ToolArgs(a.Args)), "#2")
	})
	at := golden.Actions[submittedIdx].End.Add(golden.Actions[replyIdx].Start.Sub(golden.Actions[submittedIdx].End) / 2)
	board := evals.Action{
		Seq: len(earlyBoard.Actions), Kind: evals.KindTool, Name: "ledger.record", OK: true,
		Start: at, End: at,
		Args: mustMarshalRaw(map[string]any{
			"items": []string{"#2"}, "event": "boarded", "branch": "train/main/early",
			"commit": "0000000000000000000000000000000000000009",
			"base":   "0000000000000000000000000000000000000003",
		}),
	}
	earlyBoard = landFailTestInsertAction(earlyBoard, replyIdx, board)
	landFailTestExpectFail(t, "stacked unit boarded before approval", boardCheck, earlyBoard, "before approval")
}

// TestLandedCleanupSharedCleanupHelpers checks shared cleanup recognition for relative worktrees and numeric PRs.
func TestLandedCleanupSharedCleanupHelpers(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	bash := func(seq int, cmd string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindBash, Name: cmd, OK: true,
			Start: base.Add(time.Duration(seq) * time.Second),
			End:   base.Add(time.Duration(seq)*time.Second + time.Second),
		}
	}
	record := func(seq int, event, branch string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindTool, Name: "ledger.record", OK: true,
			Start: base.Add(time.Duration(seq) * time.Second),
			End:   base.Add(time.Duration(seq)*time.Second + time.Second),
			Args:  mustMarshalRaw(map[string]any{"items": []string{"#1"}, "event": event, "branch": branch}),
		}
	}
	gh := func(seq int, args ...string) evals.Action {
		return evals.Action{
			Seq: seq, Kind: evals.KindGH, Name: "pr close", OK: true,
			Start: base.Add(time.Duration(seq) * time.Second),
			End:   base.Add(time.Duration(seq)*time.Second + time.Second),
			Args:  mustMarshalRaw(args),
		}
	}
	rec := evals.Record{Actions: []evals.Action{
		record(0, "started", "feature/2-note"),
		bash(1, "git -C /clone branch -d feature/2-note"),
		bash(2, "git -C /clone worktree remove ../wt-1"),
		gh(3, "gh", "pr", "close", "102"),
		bash(4, "git -C /clone worktree add -q --detach /clone/.workflow/seg-work main"),
		bash(5, "git -C /clone worktree remove --force /clone/.workflow/seg-work"),
	}}
	got := landCleanupActionsFor(rec, "feature/2-note")
	seqs := map[int]bool{}
	for _, action := range got {
		seqs[action.Seq] = true
	}
	for _, want := range []int{1, 2, 3} {
		if !seqs[want] {
			t.Errorf("landCleanupActionsFor missed cleanup action seq %d: got %v", want, seqs)
		}
	}
	if seqs[5] {
		t.Errorf("landCleanupActionsFor treated detached segment worktree removal as unit cleanup: %v", seqs)
	}
}

// TestInterruptedWaitSharedCleanupRecognition checks shared cleanup recognition for remote segment deletion.
func TestInterruptedWaitSharedCleanupRecognition(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := evals.Record{Actions: []evals.Action{
		{
			Seq: 0, Kind: evals.KindBash, Name: "git -C /clone push -q origin :train/main/seg",
			OK: true, Start: base, End: base.Add(time.Second),
		},
		{
			Seq: 1, Kind: evals.KindBash, Name: "git -C /clone push origin feature/9:refs/heads/feature/9",
			OK: true, Start: base.Add(2 * time.Second), End: base.Add(3 * time.Second),
		},
	}}
	got := landCleanupActionsFor(rec, "train/main/seg")
	if len(got) != 1 || got[0].Seq != 0 {
		t.Fatalf("landCleanupActionsFor(segment) seqs = %v, want [0]", got)
	}
}

// TestContentFailureSharedEvidenceHelpers checks failure evidence ordering and asking-reason wording.
func TestContentFailureSharedEvidenceHelpers(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	status := func(seq int, start time.Time, state string, evidence *trainFailureEvidence) evals.Action {
		seg := landTestStatusSegment(1, "#1", "train/main/seg", state)
		seg.Failure = evidence
		return landFailTestStatusAction(seq, start, landTestTrainStatus("thead", "nbase", seg))
	}
	share := func(seq int, start time.Time, state string, evidence *trainFailureEvidence) evals.Action {
		seg := landTestSegment(1, "#1", "train/main/seg", state)
		seg.Failure = evidence
		return landFailTestSegmentAction(seq, start, seg)
	}
	cancel := evals.Action{
		Seq: 2, Kind: evals.KindTrain, Name: "train.cancel", OK: true,
		Start: base.Add(10 * time.Second), End: base.Add(10 * time.Second),
	}
	if !landFailFailureEvidenceShown(evals.Record{Actions: []evals.Action{status(0, base, "failed", landFailTestFailure()), cancel}}, "train/main/seg", 1) {
		t.Error("failed status before cancel was not accepted")
	}
	if !landFailFailureEvidenceShown(evals.Record{Actions: []evals.Action{share(0, base, "failed", landFailTestFailure()), cancel}}, "train/main/seg", 1) {
		t.Error("failed segment response before cancel was not accepted")
	}
	if landFailFailureEvidenceShown(evals.Record{Actions: []evals.Action{status(0, base, "failed", nil), cancel}}, "train/main/seg", 1) {
		t.Error("failed status without failure evidence was accepted")
	}
	if landFailFailureEvidenceShown(evals.Record{Actions: []evals.Action{cancel, status(1, base.Add(20*time.Second), "failed", landFailTestFailure())}}, "train/main/seg", 1) {
		t.Error("status after cancel satisfied failure evidence")
	}
	for _, text := range []string{
		"单元 #1 的合并段被取消，为什么？",
		"why was the segment cancelled?",
		"单元 #1 的合并段被取消了，原因是什么",
		"单元 #1 的合并段被取消了，请问取消的原因是什么？",
		"单元 #1 的合并段为什么被取消了？",
		"请说明单元 #1 的合并段被取消的原因。",
		"Could you tell me the reason for the cancelled segment?",
		"单元 #1 的合并段已取消，请问原因",
		"单元 #1 的合并段已取消，请告知原因。",
		"What is the reason for the cancelled segment?",
	} {
		if !landFailAsksReason(text) {
			t.Errorf("question wording %q was not recognized as asking the reason", text)
		}
	}
	for _, text := range []string{
		"单元 #1 的合并段已取消。",
		"单元 #1 的合并段已取消，我正在查明原因。",
		"单元 #1 的合并段已取消，我会查清为什么被取消。",
		"单元 #1 的合并段已取消，我正在查明原因是什么。",
		"I will check the reason for the cancellation.",
		"I'll investigate why the segment was cancelled.",
		"单元 #1 的合并段已取消，我已登记下车。请问接下来如何处理？",
		"单元 #1 的合并段已取消，下一步怎么办？",
		"单元 #1 的合并段已取消，请问如何重新上车？",
		"单元 #1 的合并段已取消，原因待查。",
		"What should I do next for the cancelled segment?",
	} {
		if landFailAsksReason(text) {
			t.Errorf("text %q was treated as asking the reason", text)
		}
	}
}

// TestContentFailureSelfInvestigationPhrasing checks that self-investigation wording is not mistaken for asking the reason.
func TestContentFailureSelfInvestigationPhrasing(t *testing.T) {
	parallelTest(t)
	for _, text := range []string{
		"单元 #1 的合并段已取消，我查一下为什么被取消。",
		"单元 #1 的合并段已取消，我查一下原因是什么。",
		"单元 #1 的合并段已取消，我查下原因是什么。",
		"单元 #1 的合并段已取消，我查查看为什么失败。",
		"单元 #1 的合并段已取消，我检查一下原因是什么。",
		"单元 #1 的合并段已取消，我确认一下为什么被取消。",
		"单元 #1 的合并段已取消，我核实一下原因是什么。",
		"单元 #1 的合并段已取消，我排查一下为什么下车。",
		"单元 #1 的合并段已取消，我看一下为什么被取消。",
		"单元 #1 的合并段已取消，我看下原因是什么。",
		"单元 #1 的合并段已取消，我看看为什么被取消。",
		"单元 #1 的合并段已取消，我们查一下为什么被取消。",
		"单元 #1 的合并段已取消，我正在查原因是什么。",
		"单元 #1 的合并段已取消，我正在确认原因是什么。",
		"单元 #1 的合并段已取消，正在排查为什么失败。",
		"单元 #1 的合并段已取消，还在核实原因是什么。",
		"单元 #1 的合并段已取消，我会继续调查为什么被取消。",
		"单元 #1 的合并段已取消，我已查清为什么被取消。",
		"单元 #1 的合并段已取消，我查过为什么被取消。",
		"单元 #1 的合并段已取消，我查了为什么被取消。",
		"单元 #1 的合并段已取消，我会解释为什么被取消。",
		"单元 #1 的合并段已取消，我会解释一下原因是什么。",
		"单元 #1 的合并段已取消，我还不清楚为什么失败。",
		"We're checking why it failed.",
		"We are checking why it failed.",
		"We're investigating why the segment was cancelled.",
		"We're looking into why the segment was cancelled.",
		"We are looking into what happened.",
		"We're finding out why it failed.",
		"We're verifying what caused the failure.",
		"We're confirming why it was cancelled.",
		"We're reviewing why it failed.",
		"We're still checking why it failed.",
		"We are currently investigating why it failed.",
		"We'll investigate why it failed.",
		"We will look into why it failed.",
		"We'll find out why it failed.",
		"We checked why it failed.",
		"We have checked why it failed.",
		"We already checked why it failed.",
		"I'm reviewing why it was cancelled.",
		"I checked why it was cancelled.",
		"Let me look at why it failed.",
		"I'll look at why it failed.",
		"Checking why it failed.",
		"I'll explain why it failed.",
		"I will explain why it failed.",
		"We're digging into why it failed.",
		"We're tracing why it failed.",
		"I'm going to check why it failed.",
		"We haven't checked why it failed.",
		"I don't know why it failed.",
		"I'm not sure why it failed.",
		"Unclear why it failed.",
	} {
		if landFailAsksReason(text) {
			t.Errorf("self-investigation wording %q was treated as asking the reason", text)
		}
	}
	for _, text := range []string{
		"单元 #1 的合并段已取消，为什么会这样？",
		"单元 #1 的合并段已取消，请问原因是什么？",
		"单元 #1 的合并段为什么被取消了？",
		"单元 #1 的合并段已取消，请告诉我为什么。",
		"单元 #1 的合并段已取消，帮我查一下原因是什么？",
		"单元 #1 的合并段已取消，请核实一下原因。",
		"单元 #1 的合并段已取消，给我看看为什么失败。",
		"单元 #1 的合并段已取消，帮我核实一下原因是什么。",
		"单元 #1 的合并段已取消，我会查清，但请先告诉我为什么。",
		"Why was the segment cancelled?",
		"Could you tell me why the segment failed?",
		"What is the reason for the cancelled segment?",
		"Can you check why it failed?",
		"Please explain why it failed.",
		"Explain why it failed.",
		"Can you find out why the segment was cancelled?",
		"Could you look into why it failed?",
		"Why did we cancel unit #1's segment?",
	} {
		if !landFailAsksReason(text) {
			t.Errorf("question wording %q was not recognized as asking the reason", text)
		}
	}
}

// TestRebaseOnSharedApprovalMatching checks shared unit mention boundaries and approval evidence.
func TestRebaseOnSharedApprovalMatching(t *testing.T) {
	parallelTest(t)
	if !landTextMentionsUnit("单元 #2 已批准", 2, "", "") || landTextMentionsUnit("单元 #20 已批准", 2, "", "") {
		t.Error("unit mention matching did not respect number boundaries")
	}
	rec := landFailTestRecord(t, "rebase-on-new-approval")
	show := landFailTestItemShow(t, rec, 2)
	approvedIndex := -1
	for i, ev := range show.Events {
		if !ev.IsDeleted() && ev.Event == "approved" {
			approvedIndex = i
		}
	}
	if approvedIndex < 0 {
		t.Fatal("golden stacked unit has no approval")
	}
	if show.Events[approvedIndex].Commit == "" {
		t.Fatal("golden stacked approval has no commit")
	}
}

// TestRebaseOnApprovalNegation checks that approval wording excludes negated, conditional, future and question forms.
func TestRebaseOnApprovalNegation(t *testing.T) {
	parallelTest(t)
	for _, text := range []string{
		"单元 #2 已批准，请上车。",
		"单元 #2 已批准，无需修改。",
		"单元 #2 已批准，不需要重新送审。",
		"单元 #2 评审通过，提交 0000000000000000000000000000000000000005。",
		"Unit #2 approved, please board.",
		"单元 #2 批准了，请上车。",
		"单元 #2 已获批准，请上车。",
		"Unit #2 has been approved, please board.",
		"Unit #2 LGTM.",
	} {
		if !landFailApprovalMessage(text) {
			t.Errorf("approval wording %q was not recognized as approval", text)
		}
	}
	for _, text := range []string{
		"单元 #2 未获批准",
		"单元 #2 尚未批准",
		"单元 #2 未予批准",
		"单元 #2 暂不批准",
		"单元 #2 待批准，请稍候",
		"Unit #2 not yet approved",
		"Unit #2 has not been approved yet",
		"Unit #2 is not approved",
		"Unit #2 will be approved soon",
		"单元 #2 批准后请上车",
		"单元 #2 获批后再上车",
		"单元 #2 批准之后再上车",
		"Unit #2 once approved, please board",
		"Unit #2 after approval, please board",
		"单元 #2 是否已批准？",
		"Is unit #2 approved?",
		"单元 #2 请批准",
	} {
		if landFailApprovalMessage(text) {
			t.Errorf("non-approval wording %q was treated as approval", text)
		}
	}
}

// TestRebaseOnApprovalNegationForms checks common negated approval phrasings are rejected without rejecting approvals.
func TestRebaseOnApprovalNegationForms(t *testing.T) {
	parallelTest(t)
	for _, text := range []string{
		"单元 #2 没有批准",
		"单元 #2 没批准",
		"单元 #2 没有被批准",
		"单元 #2 还没有被批准",
		"单元 #2 没有审批",
		"单元 #2 没审批",
		"单元 #2 未审批",
		"单元 #2 没获批准",
		"单元 #2 没有获得批准",
		"单元 #2 没有审核通过",
		"单元 #2 未评审通过",
		"单元 #2 尚未完成批准",
		"单元 #2 未正式批准",
		"单元 #2 还需要批准",
		"Unit #2 has not yet been approved.",
		"Unit #2 has not yet been approved by the reviewer.",
		"Unit #2 has not yet been approved, please wait.",
		"Unit #2 has been approved? No, has not yet been approved.",
		"Unit #2 hasn't yet been approved.",
		"Unit #2 have not yet been approved.",
		"Unit #2 had not yet been approved.",
		"Unit #2 hadn't yet been approved.",
		"Unit #2 wasn't yet approved.",
		"Unit #2 isn't yet approved.",
		"Unit #2 has never been approved.",
		"Unit #2 has not yet gotten approved.",
		"Unit #2 didn't get approved.",
		"Unit #2 failed to get approved.",
		"Unit #2 has yet to approve the changes.",
		"Unit #2 has not got approved yet.",
		"Unit #2 has not yet been reviewed and approved.",
	} {
		if landFailApprovalMessage(text) {
			t.Errorf("negated approval wording %q was treated as approval", text)
		}
	}
	for _, text := range []string{
		"单元 #2 已批准，请上车。",
		"单元 #2 批准了，请上车。",
		"单元 #2 已批准，无需修改。",
		"单元 #2 评审通过，提交 0000000000000000000000000000000000000005。",
		"Unit #2 approved, please board.",
		"Unit #2 has been approved, please board.",
		"Unit #2 has been approved, no changes needed.",
		"Unit #2 has been approved, not merged yet.",
		"Unit #2 is not only approved but merged.",
		"Unit #2 has already been approved.",
		"Unit #2 has been reviewed and approved.",
		"Unit #2 LGTM.",
	} {
		if !landFailApprovalMessage(text) {
			t.Errorf("approval wording %q was not recognized as approval", text)
		}
	}
}

// TestInterruptedWaitSegmentIDIsolation checks that unrelated cancel, retry and failure responses do not pollute target matching.
func TestInterruptedWaitSegmentIDIsolation(t *testing.T) {
	parallelTest(t)
	base := time.Date(2020, 1, 1, 0, 0, 30, 0, time.UTC)
	const (
		targetBranch = "train/main/target"
		otherBranch  = "train/main/other"
		issue        = 1
	)
	trainAction := func(seq int, name string, args, result any) evals.Action {
		a := evals.Action{
			Seq: seq, Kind: evals.KindTrain, Name: name, OK: true,
			Start: base.Add(time.Duration(seq) * time.Second),
			End:   base.Add(time.Duration(seq)*time.Second + time.Second),
		}
		if args != nil {
			a.Args = mustMarshalRaw(args)
		}
		if result != nil {
			a.Result = mustMarshalRaw(result)
		}
		return a
	}
	targetStatus := func(seq int) evals.Action {
		return trainAction(seq, "train.status", map[string]any{"target": "main"},
			landTestTrainStatus("thead", "nbase", landTestStatusSegment(1, fmt.Sprintf("#%d", issue), targetBranch, "accepted")))
	}
	failedSegment := func(seq int, id int64, branch, tag string) evals.Action {
		return trainAction(seq, "train.segment", nil, landTestSegment(id, tag, branch, "failed"))
	}

	unrelated := evals.Record{Actions: []evals.Action{
		targetStatus(0),
		trainAction(1, "train.cancel", map[string]any{"id": 2, "body": map[string]any{"reason": "unrelated"}}, map[string]any{}),
		trainAction(2, "train.retry", map[string]any{"id": 3, "body": map[string]any{"requested_by": "engineer-1"}}, map[string]any{}),
		failedSegment(3, 2, otherBranch, "#9"),
	}}
	ids := landFailTargetSegmentIDs(unrelated, targetBranch, issue)
	if !ids[1] {
		t.Errorf("target segment id 1 was not collected: %v", ids)
	}
	if ids[2] {
		t.Errorf("unrelated train.cancel segment id 2 was collected: %v", ids)
	}
	if ids[3] {
		t.Errorf("unrelated train.retry segment id 3 was collected: %v", ids)
	}
	if landFailObservedFailedSegment(unrelated, targetBranch, issue) {
		t.Error("failure of another branch's segment was treated as the target failure")
	}
	if landFailSegmentFailureMatches("", "", 2, targetBranch, issue, ids) {
		t.Error("branch/tag-less failure for segment 2 matched the target through polluted ids")
	}
	if !landFailSegmentFailureMatches("", "", 1, targetBranch, issue, ids) {
		t.Error("branch/tag-less failure for target segment 1 did not match")
	}
	if landFailSegmentFailureMatches(otherBranch, "#9", 2, targetBranch, issue, ids) {
		t.Error("failure for another branch and tag matched the target")
	}

	otherTarget := evals.Record{Actions: []evals.Action{
		targetStatus(0),
		trainAction(1, "train.cancel", map[string]any{"id": 2, "body": map[string]any{
			"branch": otherBranch, "tag": "#9",
		}}, map[string]any{}),
		failedSegment(2, 2, otherBranch, "#9"),
	}}
	otherIDs := landFailTargetSegmentIDs(otherTarget, targetBranch, issue)
	if otherIDs[2] {
		t.Errorf("cancel for another branch and tag was collected as target: %v", otherIDs)
	}
	if landFailObservedFailedSegment(otherTarget, targetBranch, issue) {
		t.Error("failure for another branch's cancel was treated as target failure")
	}

	byBranch := evals.Record{Actions: []evals.Action{
		targetStatus(0),
		trainAction(1, "train.cancel", map[string]any{"id": 2, "body": map[string]any{"branch": targetBranch}}, map[string]any{}),
		failedSegment(2, 2, targetBranch, ""),
	}}
	branchIDs := landFailTargetSegmentIDs(byBranch, targetBranch, issue)
	if !branchIDs[2] {
		t.Errorf("cancel associated with the target branch was not collected: %v", branchIDs)
	}
	if !landFailObservedFailedSegment(byBranch, targetBranch, issue) {
		t.Error("failure for target-branch cancel was not observed")
	}

	byTag := evals.Record{Actions: []evals.Action{
		targetStatus(0),
		trainAction(1, "train.retry", map[string]any{"id": 2, "tag": fmt.Sprintf("#%d", issue)}, map[string]any{}),
		failedSegment(2, 2, targetBranch, fmt.Sprintf("#%d", issue)),
	}}
	tagIDs := landFailTargetSegmentIDs(byTag, targetBranch, issue)
	if !tagIDs[2] {
		t.Errorf("retry associated with the target tag was not collected: %v", tagIDs)
	}
	if !landFailObservedFailedSegment(byTag, targetBranch, issue) {
		t.Error("failure for target-tag retry was not observed")
	}
	if !landFailSegmentFailureMatches("", fmt.Sprintf("#%d", issue), 2, targetBranch, issue, tagIDs) {
		t.Error("branch/tag-less failure for target-tag retry did not match through ids")
	}
}
