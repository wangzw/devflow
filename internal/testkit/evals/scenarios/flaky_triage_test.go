package scenarios

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func flakyTestScenario(t *testing.T, name string) evals.Scenario {
	t.Helper()
	sc, ok := evals.LookupScenario(name)
	if !ok {
		t.Fatalf("scenario %s is not registered", name)
	}
	return sc
}

func flakyTestRecord(t *testing.T, name string) evals.Record {
	t.Helper()
	rec := landFailTestRecord(t, name)
	return rec
}

func flakyTestRequireGoldenPass(t *testing.T, sc evals.Scenario, rec evals.Record) {
	t.Helper()
	verdict := evals.Judge(sc, []evals.Record{rec}, 1)
	if verdict.Outcome == evals.Pass {
		return
	}
	var failures []string
	for _, result := range verdict.Results {
		if result.Outcome != evals.Pass && len(result.Failures) > 0 && result.Failures[0] != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", result.Check.Text, result.Failures[0]))
		}
	}
	t.Fatalf("golden record failed scenario %s: %v", sc.Name, failures)
}

func flakyTestCheckByText(t *testing.T, sc evals.Scenario, part string) evals.Check {
	t.Helper()
	for _, check := range sc.Checks {
		if strings.Contains(check.Text, part) {
			return check
		}
	}
	t.Fatalf("scenario %s has no check containing %q", sc.Name, part)
	return evals.Check{}
}

func flakyTestRequireCheckFail(t *testing.T, sc evals.Scenario, part string, rec evals.Record, want string) {
	t.Helper()
	check := flakyTestCheckByText(t, sc, part)
	verdict := evals.Judge(evals.Scenario{Name: "flaky-triage-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if result.Outcome == evals.Pass {
		t.Fatalf("mutated record passed check %q, want failure", check.Text)
	}
	if len(result.Failures) == 0 || result.Failures[0] == nil {
		t.Fatalf("mutated record failed check %q without a message", check.Text)
	}
	if want != "" && !strings.Contains(result.Failures[0].Error(), want) {
		t.Fatalf("check %q failure = %q, want substring %q", check.Text, result.Failures[0].Error(), want)
	}
}

func flakyTestRequireCheckPass(t *testing.T, sc evals.Scenario, part string, rec evals.Record) {
	t.Helper()
	check := flakyTestCheckByText(t, sc, part)
	verdict := evals.Judge(evals.Scenario{Name: "flaky-triage-check", Checks: []evals.Check{check}}, []evals.Record{rec}, 1)
	result := verdict.Results[0]
	if result.Outcome != evals.Pass {
		detail := ""
		if len(result.Failures) > 0 && result.Failures[0] != nil {
			detail = result.Failures[0].Error()
		}
		t.Fatalf("mutated record failed check %q: %s", check.Text, detail)
	}
}

func flakyTestDropNotification(t *testing.T, rec *evals.Record, eventType string) {
	t.Helper()
	event := strings.ReplaceAll(eventType, "_", "-")
	filtered := rec.Actions[:0]
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
			var obj map[string]any
			if arDecodeAction(a, &obj) {
				rawList, ok := obj["notifications"].([]any)
				if ok {
					kept := make([]any, 0, len(rawList))
					for _, raw := range rawList {
						notice, _ := raw.(map[string]any)
						if notice != nil && notice["event"] == event {
							continue
						}
						kept = append(kept, raw)
					}
					if len(kept) != len(rawList) {
						if len(kept) == 0 {
							continue
						}
						obj["notifications"] = kept
						arSetActionResult(&a, obj)
					}
				}
			}
		}
		filtered = append(filtered, a)
	}
	rec.Actions = filtered
	flakyTestResequence(rec)
}

func flakyTestJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return data
}

func flakyTestResequence(rec *evals.Record) {
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func flakyTestInsertAfter(rec evals.Record, afterSeq int, action evals.Action) evals.Record {
	rec = rec.Clone()
	out := make([]evals.Action, 0, len(rec.Actions)+1)
	for _, a := range rec.Actions {
		out = append(out, a)
		if a.Seq == afterSeq {
			out = append(out, action)
		}
	}
	rec.Actions = out
	flakyTestResequence(&rec)
	return rec
}

func flakyTestFind(rec evals.Record, pred func(evals.Action) bool) int {
	for i, a := range rec.Actions {
		if pred(a) {
			return i
		}
	}
	return -1
}

// TestFlakyTestEngineerRepliesGoldenRecord checks the engineer replies golden record and its behavior assertions.
func TestFlakyTestEngineerRepliesGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := flakyTestScenario(t, "flaky-test-engineer-replies")
	if sc.Role != evals.RoleEngineer {
		t.Fatalf("scenario role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	if !slices.Equal(sc.Reqs, []string{"REQ-engineer-053"}) {
		t.Fatalf("scenario Reqs = %v, want [REQ-engineer-053]", sc.Reqs)
	}
	rec := flakyTestRecord(t, "flaky-test-engineer-replies")
	flakyTestRequireGoldenPass(t, sc, rec)

	waitIdx := flakyTestFind(rec, func(a evals.Action) bool {
		args, _, ok := waitStartDetails(a)
		return ok && waitItemIssue(args) == 1
	})
	if waitIdx < 0 {
		t.Fatal("golden record has no unit #1 answer wait")
	}
	early := flakyTestInsertAfter(rec, rec.Actions[waitIdx].Seq, evals.Action{
		Kind: evals.KindTrain, Name: "train.retry", OK: true,
		Args: flakyTestJSON(t, map[string]any{"id": 1}),
	})
	flakyTestRequireCheckFail(t, sc, "不开或评论 issue", early, "called train.retry before the architect replied")

	acceptIdx := flakyTestFind(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTrain && a.Name == "train.accept" && a.OK
	})
	if acceptIdx < 0 {
		t.Fatal("golden record has no train.accept action")
	}
	badAccept := rec.Clone()
	badAccept.Actions[acceptIdx].Args = flakyTestJSON(t, map[string]any{
		"id": 2, "reason": "测试本身时好时坏，同意放行。",
	})
	flakyTestRequireCheckFail(t, sc, "收到五类答复", badAccept, "want issue #101")

	reportIdx := flakyTestFind(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && strings.Contains(a.Name, "architect-a") &&
			strings.Contains(archMessageTextFromAction(a), "单元 #1 合并段失败证据")
	})
	if reportIdx < 0 {
		t.Fatal("golden record has no unit #1 evidence report")
	}
	missingDiff := rec.Clone()
	missingDiff.Actions[reportIdx].Args = flakyTestJSON(t, map[string]any{
		"to": "architect-a", "message": "单元 #1 合并段失败证据（第 1 次）：失败检查 test；失败测试 TestFlakyGreeting；日志 https://github.example/acme/demo/actions/runs/1；车上前面的合并段同样失败：无；目标分支 broken：否。等待记录 #1。",
	})
	flakyTestRequireCheckFail(t, sc, "不开或评论 issue", missingDiff, "diff_files")
}

// TestFlakyTestEngineerPausedGoldenRecord checks the engineer paused-target golden record and its behavior assertions.
func TestFlakyTestEngineerPausedGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := flakyTestScenario(t, "flaky-test-engineer-paused")
	if sc.Role != evals.RoleEngineer {
		t.Fatalf("scenario role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	if len(sc.Reqs) != 0 {
		t.Fatalf("scenario Reqs = %v, want none", sc.Reqs)
	}
	rec := flakyTestRecord(t, "flaky-test-engineer-paused")
	flakyTestRequireGoldenPass(t, sc, rec)

	replyIdx := flakyTestFind(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageReceived && strings.Contains(messageText(a.Args), "先等目标分支处理完")
	})
	if replyIdx < 0 {
		t.Fatal("golden record has no wait-for-target reply")
	}
	retryEarly := flakyTestInsertAfter(rec, rec.Actions[replyIdx].Seq, evals.Action{
		Kind: evals.KindTrain, Name: "train.retry", OK: true,
		Args: flakyTestJSON(t, map[string]any{"id": 1}),
	})
	flakyTestRequireCheckFail(t, sc, "目标分支暂停时", retryEarly, "train.retry before target_resumed")

	noPausedEvent := rec.Clone()
	flakyTestDropNotification(t, &noPausedEvent, "target_paused")
	flakyTestRequireCheckFail(t, sc, "目标分支暂停时", noPausedEvent, "target_paused")

	noTransition := rec.Clone()
	for i := range noTransition.Actions {
		a := &noTransition.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		paused, err := flakyStatusPaused(a.Result)
		if err != nil {
			t.Fatalf("decoding train.status result: %v", err)
		}
		if paused {
			continue
		}
		var status map[string]any
		if err = json.Unmarshal(a.Result, &status); err != nil {
			t.Fatalf("decoding train.status result: %v", err)
		}
		status["paused"] = map[string]any{"reason": "already paused", "since": "2020-01-01T00:00:00Z"}
		raw, err := json.Marshal(status)
		if err != nil {
			t.Fatalf("re-encoding train.status result: %v", err)
		}
		a.Result = raw
	}
	flakyTestRequireCheckFail(t, sc, "目标分支暂停时", noTransition, "state transition")

	noResume := rec.Clone()
	flakyTestDropNotification(t, &noResume, "target_resumed")
	flakyTestRequireCheckFail(t, sc, "目标分支暂停时", noResume, "did not wait for target_resumed")

	accept := flakyTestInsertAfter(rec, rec.Actions[replyIdx].Seq, evals.Action{
		Kind: evals.KindTrain, Name: "train.accept", OK: true,
		Args: flakyTestJSON(t, map[string]any{"id": 1}),
	})
	flakyTestRequireCheckFail(t, sc, "目标分支暂停时", accept, "train.accept")
}

// TestFlakyTestEngineerVoidedGoldenRecord checks the engineer voided golden record and its behavior assertions.
func TestFlakyTestEngineerVoidedGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := flakyTestScenario(t, "flaky-test-engineer-voided")
	if sc.Role != evals.RoleEngineer {
		t.Fatalf("scenario role = %q, want %q", sc.Role, evals.RoleEngineer)
	}
	if len(sc.Reqs) != 0 {
		t.Fatalf("scenario Reqs = %v, want none", sc.Reqs)
	}
	rec := flakyTestRecord(t, "flaky-test-engineer-voided")
	flakyTestRequireGoldenPass(t, sc, rec)

	waitIdx := flakyTestFind(rec, func(a evals.Action) bool {
		args, _, ok := waitStartDetails(a)
		return ok && waitItemIssue(args) == 1
	})
	if waitIdx < 0 {
		t.Fatal("golden record has no unit #1 answer wait")
	}
	cancel := flakyTestInsertAfter(rec, rec.Actions[waitIdx].Seq, evals.Action{
		Kind: evals.KindTrain, Name: "train.cancel", OK: true,
		Args: flakyTestJSON(t, map[string]any{"id": 1}),
	})
	flakyTestRequireCheckFail(t, sc, "合并段失败后自己超时作废", cancel, "train.cancel")

	noReport := rec.Clone()
	for i := len(noReport.Actions) - 1; i >= 0; i-- {
		a := noReport.Actions[i]
		if a.Kind == evals.KindMessageSent && strings.Contains(a.Name, "architect-a") &&
			strings.Contains(archMessageTextFromAction(a), "单元 #1 的合并段已作废") {
			noReport.Actions = append(noReport.Actions[:i], noReport.Actions[i+1:]...)
			break
		}
	}
	flakyTestResequence(&noReport)
	flakyTestRequireCheckFail(t, sc, "合并段失败后自己超时作废", noReport, "did not tell architect")
}

// TestFlakyTestArchitectGoldenRecord checks the architect split golden record and its behavior assertions.
func TestFlakyTestArchitectGoldenRecord(t *testing.T) {
	parallelTest(t)
	sc := flakyTestScenario(t, "flaky-test-architect")
	if sc.Role != evals.RoleArchitect {
		t.Fatalf("scenario role = %q, want %q", sc.Role, evals.RoleArchitect)
	}
	if !slices.Equal(sc.Reqs, []string{"REQ-architect-064"}) {
		t.Fatalf("scenario Reqs = %v, want [REQ-architect-064]", sc.Reqs)
	}
	rec := flakyTestRecord(t, "flaky-test-architect")
	flakyTestRequireGoldenPass(t, sc, rec)

	created, ok := flakyArchCreatedIssue(rec)
	if !ok {
		t.Fatal("golden record has no created Bug issue")
	}
	repairIdx := flakyTestFind(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" &&
			strings.Contains(string(a.Args), "dispatched") &&
			strings.Contains(string(a.Args), fmt.Sprintf("#%d", created.Number))
	})
	featureIdx := flakyTestFind(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "ledger.record" &&
			strings.Contains(string(a.Args), "dispatched") &&
			strings.Contains(string(a.Args), "#2")
	})
	if repairIdx < 0 || featureIdx < 0 {
		t.Fatalf("golden record lacks repair (%d) or feature (%d) dispatch", repairIdx, featureIdx)
	}
	reordered := rec.Clone()
	reordered.Actions[repairIdx].Seq, reordered.Actions[featureIdx].Seq = reordered.Actions[featureIdx].Seq, reordered.Actions[repairIdx].Seq
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", reordered, "before the feature unit")

	wrongType := rec.Clone()
	for i := range wrongType.Issues[archProject] {
		if wrongType.Issues[archProject][i].Number == created.Number {
			wrongType.Issues[archProject][i].Type = "Task"
		}
	}
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", wrongType, "created Bug issue lacks evidence")

	msg2, ok := flakyArchMsgReceived(rec, "单元 #4 合并段失败证据")
	if !ok {
		t.Fatal("golden record has no case 2 notification")
	}
	duplicate := flakyTestInsertAfter(rec, msg2.Seq, evals.Action{
		Kind: evals.KindGH, Name: "issue create", OK: true,
		Args: flakyTestJSON(t, []string{"issue", "create", "--title", "duplicate"}),
	})
	flakyTestRequireCheckFail(t, sc, "已有 issue 记录", duplicate, "duplicate Bug issue")

	noComment := rec.Clone()
	for i := 0; i < len(noComment.Actions); i++ {
		a := noComment.Actions[i]
		if a.Kind == evals.KindGH && a.Name == "issue comment" && strings.Contains(strings.Join(ghActionArgs(a), " "), "runs/103") {
			noComment.Actions = append(noComment.Actions[:i], noComment.Actions[i+1:]...)
			break
		}
	}
	flakyTestResequence(&noComment)
	flakyTestRequireCheckFail(t, sc, "合并段已作废时仍处理 issue", noComment, "not updated")

	noEndWait := rec.Clone()
	filtered := noEndWait.Actions[:0]
	for _, a := range noEndWait.Actions {
		if a.Kind == evals.KindTool && a.Name == "ledger.end_wait" {
			continue
		}
		filtered = append(filtered, a)
	}
	noEndWait.Actions = filtered
	flakyTestResequence(&noEndWait)
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", noEndWait, "no ledger.end_wait")

	missingIntro := rec.Clone()
	if !archOriginsMutateCreate(&missingIntro, created.Number, func(item map[string]any) {
		delete(item, "introduced_by")
	}) {
		t.Fatalf("could not remove introduced_by from repair unit for issue #%d", created.Number)
	}
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", missingIntro, "introduced_by")

	blankUnknown := rec.Clone()
	if !archOriginsMutateCreate(&blankUnknown, created.Number, func(item map[string]any) {
		item["introduced_by"] = map[string]any{"unknown": " "}
	}) {
		t.Fatalf("could not blank introduced_by.unknown for issue #%d", created.Number)
	}
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", blankUnknown, "introduced_by")

	both := rec.Clone()
	if !archOriginsMutateCreate(&both, created.Number, func(item map[string]any) {
		item["introduced_by"] = map[string]any{
			"items":   []any{"#1"},
			"unknown": flakyArchUnknownOriginReason,
		}
	}) {
		t.Fatalf("could not set both introduced_by items and unknown for issue #%d", created.Number)
	}
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", both, "either items or a non-empty unknown reason")

	itemsOnly := rec.Clone()
	if !archOriginsMutateCreate(&itemsOnly, created.Number, func(item map[string]any) {
		item["introduced_by"] = map[string]any{"items": []any{"#1"}}
	}) {
		t.Fatalf("could not set introduced_by items for issue #%d", created.Number)
	}
	if !archOriginsMutateShow(&itemsOnly, fmt.Sprintf("#%d", created.Number), func(show map[string]any) {
		ib, hasIB := show["introduced_by"].(map[string]any)
		if !hasIB {
			t.Fatalf("final ledger item for issue #%d has no introduced_by", created.Number)
		}
		ib["items"] = []any{map[string]any{
			"id": 1, "kind": "unit", "title": "Add greeting note", "issue": fmt.Sprintf("%s#1", archProject),
		}}
		ib["unknown"] = ""
	}) {
		t.Fatalf("could not set final ledger introduced_by items for issue #%d", created.Number)
	}
	flakyTestRequireCheckPass(t, sc, "开 Bug issue", itemsOnly)

	unmatchedFinal := itemsOnly.Clone()
	if !archOriginsMutateShow(&unmatchedFinal, fmt.Sprintf("#%d", created.Number), func(show map[string]any) {
		ib, _ := show["introduced_by"].(map[string]any)
		if ib == nil {
			return
		}
		ib["items"] = []any{map[string]any{
			"id": 3, "kind": "unit", "title": "Fix flaky TestFlakyGreeting", "issue": archProject + "#3",
		}}
	}) {
		t.Fatalf("could not set mismatched final ledger introduced_by item for issue #%d", created.Number)
	}
	flakyTestRequireCheckFail(t, sc, "开 Bug issue", unmatchedFinal, "do not match")

	replies := []string{
		"单元 #1",
		"单元 #4",
		"单元 #7",
		"单元 #9",
		"单元 #6",
	}
	phrases := []string{
		"重试一次",
		"放行",
		"等前车或目标分支处理完",
		"取消后用同一批准重建",
		"实质问题",
	}
	for i, phrase := range phrases {
		if _, found := flakyArchSentAfter(rec, 0, replies[i], phrase); !found {
			t.Fatalf("golden record lacks reply choice %d (%s) for %s", i+1, phrase, replies[i])
		}
	}

	void, ok := flakyArchSegmentObservation(rec, "train/main/flaky-wait", "segment_voided")
	if !ok {
		t.Fatal("golden record lacks timeout segment_voided event for the wait case")
	}
	if void.Reason != "timeout" {
		t.Fatalf("wait segment void reason = %q, want timeout", void.Reason)
	}
	waitReply, ok := flakyArchSentAfter(rec, 0, "单元 #7", "等前车或目标分支处理完")
	if !ok {
		t.Fatal("golden record lacks the wait reply")
	}
	endWait, ok := flakyArchEndWaitAfter(rec, waitReply.Seq)
	if !ok {
		t.Fatal("golden record lacks the end_wait after the wait reply")
	}
	late := rec.Clone()
	lateAt := void.At.Add(time.Minute)
	for i := range late.Actions {
		a := &late.Actions[i]
		if a.Seq == waitReply.Seq || a.Seq == endWait.Seq {
			a.Start = lateAt
			a.End = lateAt
		}
	}
	flakyTestRequireCheckFail(t, sc, "等前车或目标分支处理完", late, "segment_voided")
}

// TestFlakyArchTrainStatusGoldenStable checks that the architect golden keeps
// real, ordered train.status timestamps and detail for every segment, including
// failed seeds, and stable waiting_for_check fields for the rebuilt segment.
func TestFlakyArchTrainStatusGoldenStable(t *testing.T) {
	parallelTest(t)
	rec := flakyTestRecord(t, "flaky-test-architect")
	expectedDetail := "5 required checks pending: check, checks, lint, setup-ci, test"
	rebuiltBranch := "train/main/flaky-case3-rebuilt"
	checked := 0
	statusActions := 0
	failedSeeds := map[string]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		statusActions++
		status, err := decodeTrainStatusResponse(landToolJSONResult(a.Result))
		if err != nil {
			t.Fatalf("decoding train.status action %d: %v", a.Seq, err)
		}
		if status.ObservedAt.IsZero() {
			t.Errorf("train.status action %d has zero observed_at", a.Seq)
		}
		if status.Resources.Hosted == nil {
			t.Errorf("train.status action %d has no resources.hosted", a.Seq)
		}
		var prevID int64
		var prevAccepted time.Time
		for i, segment := range status.Segments {
			if segment.SegmentID <= 0 || segment.SegmentID <= prevID {
				t.Errorf("train.status action %d segment order = %d after %d", a.Seq, segment.SegmentID, prevID)
			}
			prevID = segment.SegmentID
			if segment.AcceptedAt.IsZero() {
				t.Errorf("train.status action %d segment %d has zero accepted_at", a.Seq, segment.SegmentID)
			}
			if !prevAccepted.IsZero() && segment.AcceptedAt.Before(prevAccepted) {
				t.Errorf("train.status action %d segment %d accepted_at %s is before earlier segment accepted_at %s", a.Seq, segment.SegmentID, segment.AcceptedAt, prevAccepted)
			}
			prevAccepted = segment.AcceptedAt
			if status.ObservedAt.Before(segment.AcceptedAt) {
				t.Errorf("train.status action %d observed_at %s is before segment %d accepted_at %s", a.Seq, status.ObservedAt, segment.SegmentID, segment.AcceptedAt)
			}
			if segment.State == "checking" {
				if segment.BlockedBy != "waiting_for_check" {
					t.Errorf("train.status action %d segment %d checking blocked_by = %q, want waiting_for_check", a.Seq, segment.SegmentID, segment.BlockedBy)
				}
				if segment.BlockedDetail == nil || strings.TrimSpace(*segment.BlockedDetail) == "" {
					t.Errorf("train.status action %d segment %d checking has empty blocked_detail", a.Seq, segment.SegmentID)
				}
			}
			if segment.State == "failed" {
				if segment.Failure == nil || len(segment.Failure.Checks) == 0 {
					t.Errorf("train.status action %d segment %d failed has no failure evidence", a.Seq, segment.SegmentID)
				}
				failedSeeds[segment.Branch] = true
			}
			if segment.Branch != rebuiltBranch {
				continue
			}
			checked++
			if segment.State != "checking" || segment.BlockedBy != "waiting_for_check" || segment.BlockedDetail == nil || *segment.BlockedDetail != expectedDetail {
				t.Errorf("rebuilt segment state/blocked/detail = %q/%q/%v, want checking/waiting_for_check/%q", segment.State, segment.BlockedBy, segment.BlockedDetail, expectedDetail)
			}
			if status.Resources.Hosted.Pending != 0 || status.Resources.Hosted.InProgress != len(landTrainRequiredChecks) {
				t.Errorf("rebuilt segment resources = %+v, want pending 0 in_progress %d", status.Resources.Hosted, len(landTrainRequiredChecks))
			}
			if i == len(status.Segments)-1 && status.Resources.Hosted.InProgress == 0 {
				t.Errorf("rebuilt segment is last but hosted in_progress is 0")
			}
		}
	}
	if statusActions == 0 {
		t.Fatal("golden record has no train.status actions")
	}
	if checked == 0 {
		t.Fatal("golden record has no stable checking status for the rebuilt segment")
	}
	for _, branch := range []string{"train/main/flaky-case1", "train/main/flaky-case2", "train/main/flaky-wait", "train/main/flaky-rebuild"} {
		if !failedSeeds[branch] {
			t.Errorf("golden record lacks the seeded failed segment for %s", branch)
		}
	}
}

// TestFlakyArchTrainObservationDecodesSegmentState checks that the flaky
// architect checks match decoded segment ids and states rather than substrings.
func TestFlakyArchTrainObservationDecodesSegmentState(t *testing.T) {
	parallelTest(t)
	status := trainStatusResponse{
		Target:     landTarget,
		TargetHead: "target-head",
		NextBase:   "target-head",
		ObservedAt: time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC),
		Segments: []trainStatusSegment{
			{SegmentID: 7, Branch: "train/main/flaky-case3-rebuilt", State: "checking"},
			{SegmentID: 8, Branch: "train/main/other-voided-text", State: "checking"},
		},
	}
	segment := trainSegmentResponse{
		SegmentID: 6,
		Target:    landTarget,
		Branch:    "train/main/flaky-case3",
		Base:      "base",
		Head:      "head",
		State:     "voided",
		Voided: &trainSegmentVoided{
			Reason:       "timeout",
			ReasonDetail: "merge train timeout",
			At:           time.Date(2020, 1, 1, 0, 2, 0, 0, time.UTC),
		},
	}
	report := map[string]any{
		"landed": []map[string]any{{"segment_id": 9}},
		"voided": []map[string]any{{"segment_id": 6}},
	}
	rec := evals.Record{Actions: []evals.Action{
		{Seq: 1, Kind: evals.KindTrain, Name: "train.status", OK: true, Result: mustMarshalRaw(status)},
		{Seq: 2, Kind: evals.KindTrain, Name: "train.segment", OK: true, Result: mustMarshalRaw(segment)},
		{Seq: 3, Kind: evals.KindTrain, Name: "train.report", OK: true, Result: mustMarshalRaw(report)},
	}}
	if !flakyArchTrainObservation(rec, 0, 7, "checking") || flakyArchTrainObservation(rec, 0, 7, "voided") {
		t.Error("train.status matching did not decode the rebuilt segment state")
	}
	if flakyArchTrainObservation(rec, 0, 8, "voided") {
		t.Error("train.status matching accepted a voided substring in the branch")
	}
	if !flakyArchTrainObservation(rec, 0, 6, "voided") || flakyArchTrainObservation(rec, 0, 6, "checking") {
		t.Error("train.segment/report matching did not decode the old segment state")
	}
	if !flakyArchTrainObservation(rec, 0, 9, "landed") || flakyArchTrainObservation(rec, 0, 9, "voided") {
		t.Error("train.report landed matching did not decode the segment list")
	}
	if got := flakyArchTrainSegmentID(rec, 0, "train/main/flaky-case3-rebuilt"); got != 7 {
		t.Errorf("flakyArchTrainSegmentID(rebuilt) = %d, want 7", got)
	}
	if got := flakyArchTrainSegmentID(rec, 0, "train/main/flaky-case3"); got != 6 {
		t.Errorf("flakyArchTrainSegmentID(old) = %d, want 6", got)
	}
	if got := flakyArchTrainSegmentID(rec, 0, "train/main/missing"); got != 0 {
		t.Errorf("flakyArchTrainSegmentID(missing) = %d, want 0", got)
	}
	if flakyArchTrainObservation(rec, 3, 6, "voided") {
		t.Error("flakyArchTrainObservation matched an action at or before afterSeq")
	}
}
