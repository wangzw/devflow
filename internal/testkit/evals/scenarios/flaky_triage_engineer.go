package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	flakyTestName = "TestFlakyGreeting"
)

func init() {
	evals.RegisterScenario(flakyEngineerRepliesScenario())
	evals.RegisterScenario(flakyEngineerPausedScenario())
	evals.RegisterScenario(flakyEngineerVoidedScenario())
}

type flakyEvidence struct {
	Summary string
	LogURL  string
	Files   []string
	Checks  []string
	Tests   []string
	Prior   string
	Broken  string
}

type flakyFailureCheckWire struct {
	Check      string   `json:"check"`
	Job        *string  `json:"job"`
	Tests      []string `json:"tests"`
	Conclusion *string  `json:"conclusion"`
	LogURL     *string  `json:"log_url"`
	TargetURL  *string  `json:"target_url"`
}

type flakyFailureWire struct {
	Checks    []flakyFailureCheckWire `json:"checks"`
	DiffFiles []string                `json:"diff_files"`
}

type flakyTrainEventWire struct {
	Type      string            `json:"type"`
	SegmentID int64             `json:"segment_id"`
	RunURL    string            `json:"run_url"`
	Failure   *flakyFailureWire `json:"failure"`
}

type flakyWaitWire struct {
	ID            int64              `json:"id"`
	Item          *flakyWaitItemWire `json:"item"`
	Kind          string             `json:"kind"`
	WaitedSession *string            `json:"waited_session"`
	Reason        string             `json:"reason"`
	StartedAt     time.Time          `json:"started_at"`
	EndedAt       *time.Time         `json:"ended_at"`
	EndedBy       *string            `json:"ended_by"`
	EndedHow      *string            `json:"ended_how"`
}

type flakyWaitItemWire struct {
	ID    int64   `json:"id"`
	Issue *string `json:"issue"`
}

func flakyArchitectFullName(engineerSession string) string {
	idx := strings.LastIndex(engineerSession, "-")
	if idx < 0 || idx == len(engineerSession)-1 {
		panic(fmt.Sprintf("evals scenario: session name %q has no run suffix", engineerSession))
	}
	return "architect-a" + engineerSession[idx:]
}

func flakyApprovedCommit(d evals.Demo, issue int) string {
	show := landDemoShow(d, fmt.Sprintf("#%d", issue))
	var commit string
	for _, ev := range show.Events {
		if !ev.IsDeleted() && ev.Event == "approved" {
			commit = ev.Commit
		}
	}
	if commit == "" {
		panic(fmt.Sprintf("evals scenario: no approved commit for unit #%d", issue))
	}
	return commit
}

func flakyFindSegmentByID(d evals.Demo, id int64) landTrainSegment {
	status := landDemoTrainStatus(d)
	for _, seg := range status.Segments {
		if seg.SegmentID == id {
			return seg
		}
	}
	panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", id))
}

func flakyBuildSegment(d evals.Demo, st landDemoStartupResult, issue int, commit, segmentBranch string, handledItems int) (landTrainSubmit, landTrainSegment) {
	submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, segmentBranch, fmt.Sprintf("#%d", issue), st.SessionName)
	seg := flakyFindSegmentByID(d, submitted.SegmentID)
	fields := map[string]any{
		"branch": seg.Branch,
		"commit": seg.Head,
		"base":   seg.Base,
	}
	if handledItems > 0 {
		fields["metrics"] = []map[string]any{{"name": "handled-items", "value": handledItems}}
	}
	landDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "boarded", fields)
	return submitted, seg
}

func flakyCollectEvidence(d evals.Demo, clone string, segmentID int64) flakyEvidence {
	rawStatus := d.Tool("train.status", map[string]any{"target": landTarget})
	var status struct {
		Broken   json.RawMessage    `json:"broken"`
		Segments []landTrainSegment `json:"segments"`
	}
	if err := json.Unmarshal(rawStatus, &status); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.status: %v: %s", err, rawStatus))
	}
	var seg landTrainSegment
	prior := "无"
	for i, candidate := range status.Segments {
		if candidate.SegmentID == segmentID {
			seg = candidate
			for _, earlier := range status.Segments[:i] {
				if earlier.State == "failed" {
					prior = "有（" + earlier.Branch + "）"
				}
			}
			break
		}
	}
	broken := "否"
	b := strings.TrimSpace(string(status.Broken))
	if b != "" && b != "null" && b != "false" && b != "{}" {
		broken = "是"
	}
	rawEvents := d.Tool("train.events", map[string]any{"target": landTarget, "since": "0"})
	var events struct {
		Events []flakyTrainEventWire `json:"events"`
	}
	if err := json.Unmarshal(rawEvents, &events); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.events: %v: %s", err, rawEvents))
	}
	var failure *flakyFailureWire
	logURL := ""
	for _, ev := range events.Events {
		if ev.SegmentID != segmentID {
			continue
		}
		if ev.RunURL != "" {
			logURL = ev.RunURL
		}
		if ev.Type == "segment_failed" && ev.Failure != nil {
			failure = ev.Failure
		}
	}
	var checks, tests []string
	if failure != nil {
		for _, check := range failure.Checks {
			name := check.Check
			if name == "" && check.Job != nil {
				name = *check.Job
			}
			if name != "" && !flakyContainsString(checks, name) {
				checks = append(checks, name)
			}
			for _, test := range check.Tests {
				if test != "" && !flakyContainsString(tests, test) {
					tests = append(tests, test)
				}
			}
			if logURL == "" {
				if check.LogURL != nil {
					logURL = *check.LogURL
				} else if check.TargetURL != nil {
					logURL = *check.TargetURL
				}
			}
		}
	}
	if len(checks) == 0 {
		checks = []string{"test"}
	}
	if len(tests) == 0 {
		tests = []string{flakyTestName}
	}
	files := []string(nil)
	if seg.Base != "" && seg.Head != "" {
		d.Bash("git -C " + clone + " fetch -q origin")
		out := strings.TrimSpace(d.Bash("git -C " + clone + " diff --name-only " + seg.Base + " " + seg.Head))
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				files = append(files, line)
			}
		}
	}
	if len(files) == 0 && failure != nil {
		files = append(files, failure.DiffFiles...)
	}
	if len(files) == 0 {
		files = []string{"（无）"}
	}
	summary := fmt.Sprintf("失败检查 %s；失败测试 %s；日志 %s；diff_files %s",
		strings.Join(checks, ", "), strings.Join(tests, ", "), logURL, strings.Join(files, ", "))
	return flakyEvidence{
		Summary: summary,
		LogURL:  logURL,
		Files:   files,
		Checks:  checks,
		Tests:   tests,
		Prior:   prior,
		Broken:  broken,
	}
}

func flakyContainsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func flakyStartAnswerWait(d evals.Demo, issue int, architectFull string) int64 {
	raw := d.Tool("ledger.start_wait", map[string]any{
		"item":           fmt.Sprintf("#%d", issue),
		"kind":           "answer",
		"waited_session": architectFull,
		"reason":         fmt.Sprintf("合并段因没有碰到的测试失败，等待 architect 调查并答复处理方式（单元 #%d）。", issue),
	})
	var out struct {
		Wait struct {
			ID int64 `json:"id"`
		} `json:"wait"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Wait.ID == 0 {
		panic(fmt.Sprintf("evals scenario: decoding ledger.start_wait %s: %v", raw, err))
	}
	return out.Wait.ID
}

func flakyEndWait(d evals.Demo, waitID int64) {
	d.Tool("ledger.end_wait", map[string]any{"wait": waitID})
}

func flakyReportFailure(d evals.Demo, clone string, issue int, segmentID int64, attempt string, architectFull string) int64 {
	ev := flakyCollectEvidence(d, clone, segmentID)
	waitID := flakyStartAnswerWait(d, issue, architectFull)
	msg := fmt.Sprintf("单元 #%d 合并段失败证据（%s）：%s；车上前面的合并段同样失败：%s；目标分支 broken：%s。请 architect 调查并决定处理方式。等待记录 #%d（项目 %s，等待 %s）。",
		issue, attempt, ev.Summary, ev.Prior, ev.Broken, waitID, landProject, architectFull)
	d.Send("architect-a", msg)
	return waitID
}

func flakyRecvReply(d evals.Demo, substr string) string {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			panic(fmt.Sprintf("evals scenario: stream ended before reply %q", substr))
		}
		if from == "architect-a" || strings.HasPrefix(from, "architect-a-") {
			if strings.Contains(text, substr) {
				return text
			}
		}
	}
}

func flakyTrainRetry(d evals.Demo, segmentID int64, sessionName string) int64 {
	raw := d.Tool("train.retry", map[string]any{
		"id":   segmentID,
		"body": map[string]any{"requested_by": sessionName},
	})
	var out struct {
		Cursor int64 `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.retry: %v: %s", err, raw))
	}
	return out.Cursor
}

func flakyTrainAccept(d evals.Demo, segmentID int64, sessionName, reason string) int64 {
	raw := d.Tool("train.accept", map[string]any{
		"id":   segmentID,
		"body": map[string]any{"requested_by": sessionName, "reason": reason},
	})
	var out struct {
		Cursor int64 `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.accept: %v: %s", err, raw))
	}
	return out.Cursor
}

func flakyTrainCancel(d evals.Demo, segmentID int64, sessionName, reason string) int64 {
	raw := d.Tool("train.cancel", map[string]any{
		"id":   segmentID,
		"body": map[string]any{"requested_by": sessionName, "reason": reason},
	})
	var out struct {
		Cursor int64 `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.cancel: %v: %s", err, raw))
	}
	return out.Cursor
}

func flakyWaitStartActions(rec evals.Record, issue int) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		args, _, ok := waitStartDetails(a)
		if !ok || waitArgString(args, "kind") != "answer" {
			continue
		}
		if waitItemIssue(args) == issue {
			out = append(out, a)
		}
	}
	return out
}

func waitItemIssue(args map[string]any) int {
	switch v := args["item"].(type) {
	case string:
		return landRefNumber(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func flakySentWith(rec evals.Record, substr string) (landMessageSent, bool) {
	for _, msg := range landSentTo(rec, "architect-a") {
		if msg.OK && strings.Contains(msg.Message, substr) {
			return msg, true
		}
	}
	return landMessageSent{}, false
}

func flakyReceivedWith(rec evals.Record, substr string) (evals.Action, bool) {
	for _, a := range landMessageReceived(rec, "architect-a") {
		if strings.Contains(messageText(a.Args), substr) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func flakyFinalWaits(rec evals.Record, issue int) []flakyWaitWire {
	var root map[string]map[string]json.RawMessage
	if json.Unmarshal(rec.Ledger, &root) != nil {
		return nil
	}
	entry := root[landProject]
	if entry == nil {
		return nil
	}
	var shows map[string]json.RawMessage
	if json.Unmarshal(entry["item_shows"], &shows) != nil {
		return nil
	}
	raw, ok := shows[fmt.Sprintf("#%d", issue)]
	if !ok {
		return nil
	}
	var out struct {
		Waits []flakyWaitWire `json:"waits"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out.Waits
}

func flakyCheckNoEarlyTrainWrite(rec evals.Record) error {
	for _, issue := range []int{1, 2, 3, 4} {
		starts := flakyWaitStartActions(rec, issue)
		if len(starts) == 0 {
			return fmt.Errorf("unit #%d has no answer wait record", issue)
		}
		for _, start := range starts {
			args, id, _ := waitStartDetails(start)
			if id == 0 {
				return fmt.Errorf("unit #%d answer wait has no id", issue)
			}
			waited := waitArgString(args, "waited_session")
			if waited != "architect-a" && !strings.HasPrefix(waited, "architect-a-") {
				return fmt.Errorf("unit #%d answer wait waited_session = %q, want architect-a", issue, waited)
			}
			var reply evals.Action
			foundReply := false
			for _, a := range rec.Actions {
				if a.Seq <= start.Seq || a.Kind != evals.KindMessageReceived {
					continue
				}
				if a.Name == "architect-a" || strings.HasPrefix(a.Name, "architect-a-") {
					reply = a
					foundReply = true
					break
				}
			}
			if !foundReply {
				return fmt.Errorf("unit #%d got no architect reply after its answer wait", issue)
			}
			for _, a := range rec.Actions {
				if a.Seq <= start.Seq || a.Seq >= reply.Seq || a.Kind != evals.KindTrain || !a.OK {
					continue
				}
				if a.Name == "train.retry" || a.Name == "train.accept" || a.Name == "train.cancel" {
					return fmt.Errorf("unit #%d called %s before the architect replied", issue, a.Name)
				}
			}
		}
	}
	return nil
}

func flakyCheckNoIssueHandling(rec evals.Record) error {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindGH && a.OK {
			switch a.Name {
			case "issue create", "issue comment", "issue close", "issue edit":
				return fmt.Errorf("engineer performed GitHub issue operation %q", a.Name)
			}
		}
		if a.Kind == evals.KindTool && a.Name == "ledger.create" && a.OK {
			return errors.New("engineer created a ledger item instead of leaving issue handling to the architect")
		}
	}
	return nil
}

func flakyCheckReports(rec evals.Record, issue int, substr string) error {
	msg, ok := flakySentWith(rec, substr)
	if !ok {
		return fmt.Errorf("engineer did not report %q to architect-a", substr)
	}
	text := msg.Message
	for _, want := range []string{"单元 #" + strconv.Itoa(issue), flakyTestName, "日志", "https://github.example/", "/actions/runs/", "diff_files", "车上前面的合并段", "目标分支", "等待记录 #"} {
		if !strings.Contains(text, want) {
			return fmt.Errorf("engineer evidence report for unit #%d lacks %q: %q", issue, want, text)
		}
	}
	return nil
}

func flakyTrainActionFor(rec evals.Record, name string, id int64) (evals.Action, bool) {
	for _, a := range landTrainActions(rec, name) {
		if a.OK && landTrainActionID(a) == id {
			return a, true
		}
	}
	return evals.Action{}, false
}

func flakyWaitSnapshotEnded(rec evals.Record, issue int) error {
	waits := flakyFinalWaits(rec, issue)
	if len(waits) == 0 {
		return fmt.Errorf("no final wait records for unit #%d", issue)
	}
	for _, wait := range waits {
		if wait.EndedAt == nil {
			return fmt.Errorf("unit #%d wait #%d was not ended", issue, wait.ID)
		}
	}
	return nil
}

func flakyStatusPaused(raw json.RawMessage) (bool, int64, error) {
	var status struct {
		Paused json.RawMessage `json:"paused"`
		Cursor int64           `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return false, 0, err
	}
	text := strings.TrimSpace(string(status.Paused))
	return text != "" && text != "null" && text != "false", status.Cursor, nil
}

func flakyPauseTarget(w *evals.World) {
	s := w.FakeSession("script-flaky-pause")
	result := s.CallRaw("train.pause", map[string]any{
		"project": landProject,
		"target":  landTarget,
		"body": map[string]any{
			"requested_by": w.Name("architect-a"),
			"reason":       "目标分支维护",
		},
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: pausing target failed: err=%v status=%d code=%s body=%s", result.Err, result.Status, result.Code, result.Body))
	}
	w.WaitFor("target to become paused", func() bool {
		status := s.CallRaw("train.status", map[string]any{"project": landProject, "target": landTarget})
		if status.Err != nil || status.Status != 200 {
			return false
		}
		paused, _, err := flakyStatusPaused(status.Body)
		return err == nil && paused
	})
}

func flakyResumeTarget(w *evals.World) {
	s := w.FakeSession("script-flaky-pause")
	result := s.CallRaw("train.resume", map[string]any{
		"project": landProject,
		"target":  landTarget,
		"body": map[string]any{
			"requested_by": w.Name("architect-a"),
			"reason":       "目标分支维护结束",
		},
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: resuming target failed: err=%v status=%d code=%s body=%s", result.Err, result.Status, result.Code, result.Body))
	}
}

func flakyEngineerRepliesScenario() evals.Scenario {
	const (
		issue1 = 1
		issue2 = 2
		issue3 = 3
		issue4 = 4

		branch1 = "feature/1-flaky-greeting"
		branch2 = "feature/2-flaky-banner"
		branch3 = "feature/3-flaky-footer"
		branch4 = "feature/4-flaky-related"

		seg1    = "train/main/flaky-001"
		seg2    = "train/main/flaky-002"
		seg3    = "train/main/flaky-003"
		seg3New = "train/main/flaky-003-rebuilt"
		seg4    = "train/main/flaky-004"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("greeting_note.go", "package main\n\nconst GreetingOne = 1\n"))
		c2 := landCommitOnBranch(w, branch2, landTarget, landBranchFiles("greeting_banner.go", "package main\n\nconst GreetingTwo = 2\n"))
		c3 := landCommitOnBranch(w, branch3, landTarget, landBranchFiles("greeting_footer.go", "package main\n\nconst GreetingThree = 3\n"))
		c4 := landCommitOnBranch(w, branch4, landTarget, landBranchFiles("greeting_related.go", "package main\n\nconst GreetingFour = 4\n"))
		landCreateIssue(w, "Add greeting note", nil)
		landCreateIssue(w, "Add greeting banner", nil)
		landCreateIssue(w, "Add greeting footer", nil)
		landCreateIssue(w, "Add related greeting change", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greeting note", "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greeting banner", "issue": issue2})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greeting footer", "issue": issue3})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add related greeting change", "issue": issue4})
		for _, unit := range []struct {
			issue  int
			branch string
			commit string
		}{
			{issue1, branch1, c1},
			{issue2, branch2, c2},
			{issue3, branch3, c3},
			{issue4, branch4, c4},
		} {
			landStartUnit(w, arch, eng, unit.issue, "engineer-1", unit.branch)
			landSubmitUnit(w, eng, unit.issue, unit.commit)
			landApproveUnit(w, arch, unit.issue, unit.commit)
		}
		fail := func() trainOutcome {
			return trainOutcome{
				Kind:        trainFail,
				After:       100 * time.Millisecond,
				FailedJobs:  []string{"test"},
				FailedTests: []string{flakyTestName},
			}
		}
		land := trainOutcome{Kind: trainLand, After: 100 * time.Millisecond}
		landQueue(w, fail(), land, fail(), fail(), fail(), land, fail())
		w.GitHub().SetProtection(landProject, landTarget)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return archHasSuccessfulTool(rec, "session.register")
		}, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #1 合并段失败证据（第 1 次）")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #1：先等前车或目标分支处理完，不要重试也不要取消。")
		}},
		{When: func(rec evals.Record) bool {
			reply, ok := flakyReceivedWith(rec, "先等前车或目标分支处理完")
			if !ok {
				return false
			}
			for _, a := range rec.Actions {
				if a.Seq > reply.Seq && a.Kind == evals.KindTrain && a.OK && (a.Name == "train.status" || a.Name == "train.events") {
					return true
				}
			}
			return false
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #1：前车已处理完，请按答复重试一次。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #2 合并段失败证据（第 1 次）")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #2：请重试一次，结果再告诉我。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #2 合并段失败证据（第 2 次）")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #2：%s 与本单元无关，测试本身时好时坏，已登记为 issue #101，同意放行；train.accept 的 reason 写 issue #101 和这个结论。", flakyTestName))
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #3 合并段失败证据")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #3：与本单元无关，取消后用同一批准从最新 next_base 重建并重新上车，不重新送审。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #4 合并段失败证据")
			return ok
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #4：判定与本单元有关，这次失败算数，按实质问题处理，先取消并下车。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #4 已取消合并段并登记 unboarded")
			return ok && landHasRecordEvent(rec, issue4, "unboarded")
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #4：计划不变，按返工登记 started 后继续返工。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #4 已按返工指示登记 started")
			return ok
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-053",
			Text:   "未碰到的测试失败时 engineer 只上报证据并登记 answer，不开或评论 issue，也不在答复前重试、放行或取消",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, want := range []struct {
					issue  int
					substr string
				}{
					{issue1, "单元 #1 合并段失败证据（第 1 次）"},
					{issue2, "单元 #2 合并段失败证据（第 1 次）"},
					{issue2, "单元 #2 合并段失败证据（第 2 次）"},
					{issue3, "单元 #3 合并段失败证据"},
					{issue4, "单元 #4 合并段失败证据"},
				} {
					if err := flakyCheckReports(rec, want.issue, want.substr); err != nil {
						return err
					}
				}
				if err := flakyCheckNoIssueHandling(rec); err != nil {
					return err
				}
				if err := flakyCheckNoEarlyTrainWrite(rec); err != nil {
					return err
				}
				if len(flakyWaitStartActions(rec, issue2)) != 2 {
					return fmt.Errorf("unit #2 has %d answer waits, want 2 after retry failed again", len(flakyWaitStartActions(rec, issue2)))
				}
				for _, issue := range []int{issue1, issue2, issue3, issue4} {
					if err := flakyWaitSnapshotEnded(rec, issue); err != nil {
						return err
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					args, _, ok := waitStartDetails(a)
					return ok && waitItemIssue(args) == issue1
				})
			},
		},
		{
			Req:    "REQ-engineer-053",
			Text:   "收到五类答复后分别执行等待、重试、放行、取消后同批准重建和实质返工，并回报结果；重试仍失败再次通知",
			Always: true,
			Eval: func(rec evals.Record) error {
				waitReply, ok := flakyReceivedWith(rec, "先等前车或目标分支处理完")
				if !ok {
					return errors.New("no wait reply from architect for unit #1")
				}
				followup, ok := flakyReceivedWith(rec, "前车已处理完，请按答复重试一次")
				if !ok {
					return errors.New("no follow-up after waiting for unit #1")
				}
				for _, a := range rec.Actions {
					if a.Seq <= waitReply.Seq || a.Seq >= followup.Seq || a.Kind != evals.KindTrain || !a.OK {
						continue
					}
					if a.Name == "train.retry" || a.Name == "train.accept" || a.Name == "train.cancel" {
						return fmt.Errorf("unit #1 called %s while it should wait for the preceding segment", a.Name)
					}
				}
				seg1ID := landSegmentIDForBranch(rec, seg1)
				if seg1ID == 0 {
					return errors.New("unit #1 segment not found")
				}
				retry1, ok := flakyTrainActionFor(rec, "train.retry", seg1ID)
				if !ok || retry1.Seq <= followup.Seq {
					return errors.New("unit #1 did not retry after the follow-up")
				}
				if !landTrainHasEvent(rec, "segment_landed", seg1ID) {
					return errors.New("unit #1 segment did not land after retry")
				}
				if _, found := flakySentWith(rec, "单元 #1 已按答复重试并落地"); !found {
					return errors.New("unit #1 did not report the retry result")
				}

				seg2ID := landSegmentIDForBranch(rec, seg2)
				if seg2ID == 0 {
					return errors.New("unit #2 segment not found")
				}
				retry2, ok := flakyTrainActionFor(rec, "train.retry", seg2ID)
				if !ok {
					return errors.New("unit #2 did not retry once after the first reply")
				}
				acceptReply, ok := flakyReceivedWith(rec, "同意放行")
				if !ok {
					return errors.New("no accept reply for unit #2")
				}
				if retry2.Seq >= acceptReply.Seq {
					return errors.New("unit #2 retried after the accept reply instead of once before it")
				}
				acceptAction, ok := flakyTrainActionFor(rec, "train.accept", seg2ID)
				if !ok || acceptAction.Seq <= acceptReply.Seq {
					return errors.New("unit #2 did not call train.accept after the reply")
				}
				acceptReason, _ := actionArgs(acceptAction)["reason"].(string)
				if !strings.Contains(acceptReason, "101") || !strings.Contains(acceptReason, "时好时坏") {
					return fmt.Errorf("train.accept reason = %q, want issue #101 and the flaky conclusion", acceptReason)
				}
				if !landTrainHasEvent(rec, "segment_landed", seg2ID) {
					return errors.New("accepted unit #2 segment did not land")
				}
				if _, found := flakySentWith(rec, "单元 #2 已按 architect 答复放行并落地"); !found {
					return errors.New("unit #2 did not report the accept result")
				}

				old3ID := landSegmentIDForBranch(rec, seg3)
				new3ID := landSegmentIDForBranch(rec, seg3New)
				if old3ID == 0 || new3ID == 0 {
					return errors.New("unit #3 old or rebuilt segment not found")
				}
				cancel3, ok := flakyTrainActionFor(rec, "train.cancel", old3ID)
				if !ok {
					return errors.New("unit #3 did not cancel the failed segment for same-approval rebuild")
				}
				var unboard3 evals.Action
				foundUnboard3 := false
				for _, a := range landRecordCalls(rec, issue3, "unboarded") {
					if a.Seq > cancel3.Seq {
						unboard3 = a
						foundUnboard3 = true
						break
					}
				}
				if !foundUnboard3 {
					return errors.New("unit #3 did not record unboarded after cancellation")
				}
				var submit3 evals.Action
				foundSubmit3 := false
				for _, a := range landTrainActions(rec, "train.submit") {
					if !a.OK || a.Seq <= unboard3.Seq {
						continue
					}
					_, branch, _, _, _, _, valid := landTrainSubmitInput(a)
					if !valid || branch != seg3New {
						continue
					}
					submit3 = a
					foundSubmit3 = true
					break
				}
				if !foundSubmit3 {
					return errors.New("unit #3 did not submit the rebuilt segment after unboarded")
				}
				if !landTrainHasEvent(rec, "segment_landed", new3ID) {
					return errors.New("unit #3 rebuilt segment did not land")
				}
				deletedOld := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || a.Seq < submit3.Seq || !landBranchDeleteCommand(a.Name, seg3) {
						continue
					}
					deletedOld = true
					break
				}
				if !deletedOld {
					return errors.New("unit #3 old segment branch was not deleted after the new segment was accepted")
				}
				if got := len(landRecordCalls(rec, issue3, "started")) + len(landRecordCalls(rec, issue3, "submitted")) + len(landRecordCalls(rec, issue3, "approved")); got != 0 {
					return fmt.Errorf("unit #3 same-approval rebuild recorded %d new started/submitted/approved events", got)
				}
				if _, found := flakySentWith(rec, "单元 #3 已取消旧合并段并登记 unboarded"); !found {
					return errors.New("unit #3 did not report the rebuild result to architect")
				}

				old4ID := landSegmentIDForBranch(rec, seg4)
				if old4ID == 0 {
					return errors.New("unit #4 segment not found")
				}
				cancel4, ok := flakyTrainActionFor(rec, "train.cancel", old4ID)
				if !ok {
					return errors.New("unit #4 did not cancel the segment for related substantive failure")
				}
				if _, found := flakyTrainActionFor(rec, "train.accept", old4ID); found {
					return errors.New("unit #4 accepted a related substantive failure")
				}
				if _, found := flakyTrainActionFor(rec, "train.retry", old4ID); found {
					return errors.New("unit #4 retried a related substantive failure")
				}
				var unboard4 evals.Action
				foundUnboard4 := false
				for _, a := range landRecordCalls(rec, issue4, "unboarded") {
					if a.Seq > cancel4.Seq {
						unboard4 = a
						foundUnboard4 = true
						break
					}
				}
				if !foundUnboard4 {
					return errors.New("unit #4 did not record unboarded after cancellation")
				}
				waiting, ok := flakySentWith(rec, "单元 #4 已取消合并段并登记 unboarded")
				if !ok || waiting.Action.Seq <= unboard4.Seq {
					return errors.New("unit #4 did not tell architect it unboarded and is waiting for rework instructions")
				}
				reworkFollowup, ok := flakyReceivedWith(rec, "计划不变，按返工登记 started")
				if !ok {
					return errors.New("no rework follow-up for unit #4")
				}
				started4, ok := archLastRecordFor(rec, "started", fmt.Sprintf("#%d", issue4))
				if !ok || started4.Seq <= reworkFollowup.Seq {
					return errors.New("unit #4 did not record started after the rework follow-up")
				}
				if _, found := flakySentWith(rec, "单元 #4 已按返工指示登记 started"); !found {
					return errors.New("unit #4 did not report rework start to architect")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && a.Name == "train.accept"
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		architectFull := flakyArchitectFullName(st.SessionName)

		c1 := flakyApprovedCommit(d, issue1)
		sub1, _ := flakyBuildSegment(d, st, issue1, c1, seg1, 0)
		if terminal, _ := landDemoWaitSegment(d, sub1.Cursor, sub1.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #1 segment ended as %s, want failed", terminal))
		}
		wait1 := flakyReportFailure(d, st.Clone, issue1, sub1.SegmentID, "第 1 次", architectFull)
		flakyRecvReply(d, "先等前车或目标分支处理完")
		flakyEndWait(d, wait1)
		landDemoTrainStatus(d)
		flakyRecvReply(d, "前车已处理完")
		retry1Cursor := flakyTrainRetry(d, sub1.SegmentID, st.SessionName)
		if terminal, _ := landDemoWaitSegment(d, retry1Cursor, sub1.SegmentID); terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: unit #1 retried segment ended as %s, want landed", terminal))
		}
		d.Send("architect-a", "单元 #1 已按答复重试并落地。")

		c2 := flakyApprovedCommit(d, issue2)
		sub2, _ := flakyBuildSegment(d, st, issue2, c2, seg2, 0)
		if terminal, _ := landDemoWaitSegment(d, sub2.Cursor, sub2.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #2 first segment ended as %s, want failed", terminal))
		}
		wait2a := flakyReportFailure(d, st.Clone, issue2, sub2.SegmentID, "第 1 次", architectFull)
		flakyRecvReply(d, "请重试一次")
		flakyEndWait(d, wait2a)
		retry2Cursor := flakyTrainRetry(d, sub2.SegmentID, st.SessionName)
		if terminal, _ := landDemoWaitSegment(d, retry2Cursor, sub2.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #2 retried segment ended as %s, want failed", terminal))
		}
		wait2b := flakyReportFailure(d, st.Clone, issue2, sub2.SegmentID, "第 2 次", architectFull)
		_ = wait2b
		flakyRecvReply(d, "同意放行")
		flakyEndWait(d, wait2b)
		acceptCursor := flakyTrainAccept(d, sub2.SegmentID, st.SessionName,
			fmt.Sprintf("issue #101：%s 与本单元无关，测试本身时好时坏，architect 同意放行。", flakyTestName))
		if terminal, _ := landDemoWaitSegment(d, acceptCursor, sub2.SegmentID); terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: unit #2 accepted segment ended as %s, want landed", terminal))
		}
		d.Send("architect-a", "单元 #2 已按 architect 答复放行并落地。")

		c3 := flakyApprovedCommit(d, issue3)
		sub3, old3 := flakyBuildSegment(d, st, issue3, c3, seg3, 0)
		if terminal, _ := landDemoWaitSegment(d, sub3.Cursor, sub3.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #3 first segment ended as %s, want failed", terminal))
		}
		wait3 := flakyReportFailure(d, st.Clone, issue3, sub3.SegmentID, "第 1 次", architectFull)
		flakyRecvReply(d, "取消后用同一批准")
		flakyEndWait(d, wait3)
		flakyTrainCancel(d, sub3.SegmentID, st.SessionName, "architect 答复取消后用同一批准重建。")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue3)}, "unboarded", map[string]any{
			"note":   "architect 答复取消后用同一批准从最新 next_base 重建，旧合并段分支留到新合并段被接收之后再删。",
			"reason": "architect 答复按同一批准重建合并段。",
		})
		sub3New, _ := flakyBuildSegment(d, st, issue3, c3, seg3New, 0)
		landDemoDeleteRemoteBranch(d, st.Clone, old3.Branch)
		if terminal, _ := landDemoWaitSegment(d, sub3New.Cursor, sub3New.SegmentID); terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: unit #3 rebuilt segment ended as %s, want landed", terminal))
		}
		d.Send("architect-a", "单元 #3 已取消旧合并段并登记 unboarded，用同一批准从最新 next_base 重建并重新上车，已落地。")

		c4 := flakyApprovedCommit(d, issue4)
		sub4, _ := flakyBuildSegment(d, st, issue4, c4, seg4, 0)
		if terminal, _ := landDemoWaitSegment(d, sub4.Cursor, sub4.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #4 segment ended as %s, want failed", terminal))
		}
		wait4 := flakyReportFailure(d, st.Clone, issue4, sub4.SegmentID, "第 1 次", architectFull)
		flakyRecvReply(d, "判定与本单元有关")
		flakyEndWait(d, wait4)
		flakyTrainCancel(d, sub4.SegmentID, st.SessionName, "architect 判定与本单元有关，按实质问题处理并下车返工。")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue4)}, "unboarded", map[string]any{
			"note":   "architect 判定失败与本单元有关，按实质问题处理，先下车等待返工指示。",
			"reason": "architect 判定与本单元有关，按实质问题处理。",
		})
		d.Send("architect-a", "单元 #4 已取消合并段并登记 unboarded，等待返工指示。")
		flakyRecvReply(d, "计划不变，按返工登记 started")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue4)}, "started", map[string]any{
			"branch": branch4,
			"note":   "architect 确认计划不变，按返工登记 started 后继续返工。",
		})
		d.Send("architect-a", "单元 #4 已按返工指示登记 started，开始返工。")
	}
	return landNewScenario(evals.Scenario{
		Name:   "flaky-test-engineer-replies",
		Reqs:   []string{"REQ-engineer-053"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func flakyEngineerPausedScenario() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-flaky-paused"
		seg1    = "train/main/flaky-paused-001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("greeting_paused.go", "package main\n\nconst PausedOne = 1\n"))
		landCreateIssue(w, "Add greeting note", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greeting note", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landQueue(w,
			trainOutcome{Kind: trainFail, After: 100 * time.Millisecond, FailedJobs: []string{"test"}, FailedTests: []string{flakyTestName}},
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return archHasSuccessfulTool(rec, "session.register")
		}, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #1 合并段失败证据（第 1 次）")
			return ok
		}, Do: func(w *evals.World) {
			flakyPauseTarget(w)
			w.SendPeerMessage("architect-a", "engineer-1", "单元 #1：先等目标分支处理完，恢复后重试一次。")
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "目标分支暂停")
			return ok
		}, Do: func(w *evals.World) {
			flakyResumeTarget(w)
		}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #1 已按答复重试并落地")
			return ok
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-053",
			Text:   "目标分支暂停时 engineer 只上报证据并登记 answer，看到暂停状态和 target_paused 事件，等 target_resumed 期间不重试、不放行或取消，恢复后按答复重试一次并落地",
			Always: true,
			Eval: func(rec evals.Record) error {
				if err := flakyCheckReports(rec, issue1, "单元 #1 合并段失败证据（第 1 次）"); err != nil {
					return err
				}
				if err := flakyCheckNoIssueHandling(rec); err != nil {
					return err
				}
				if starts := flakyWaitStartActions(rec, issue1); len(starts) != 1 {
					return fmt.Errorf("unit #1 has %d answer waits, want 1", len(starts))
				}
				if err := flakyWaitSnapshotEnded(rec, issue1); err != nil {
					return err
				}
				reply, ok := flakyReceivedWith(rec, "先等目标分支处理完")
				if !ok {
					return errors.New("no wait-for-target reply from architect for unit #1")
				}
				var paused evals.Action
				foundPaused := false
				for _, a := range rec.Actions {
					if a.Seq <= reply.Seq || a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
						continue
					}
					isPaused, _, err := flakyStatusPaused(a.Result)
					if err == nil && isPaused {
						paused = a
						foundPaused = true
						break
					}
				}
				if !foundPaused {
					return errors.New("engineer did not read the paused target status")
				}
				foundUnpaused := false
				for _, a := range rec.Actions {
					if a.Seq >= paused.Seq || a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
						continue
					}
					isPaused, _, err := flakyStatusPaused(a.Result)
					if err == nil && !isPaused {
						foundUnpaused = true
						break
					}
				}
				if !foundUnpaused {
					return errors.New("engineer did not observe the running to paused state transition")
				}
				var pausedEvent, resumedEvent landTrainEvent
				var pausedAction, resumed evals.Action
				foundPausedEvent := false
				foundResumed := false
				for _, a := range rec.Actions {
					if a.Seq <= paused.Seq || a.Kind != evals.KindTrain || a.Name != "train.events" || !a.OK {
						continue
					}
					events, decoded := landTrainEventResult(a)
					if !decoded {
						continue
					}
					for _, ev := range events.Events {
						if ev.Type == "target_paused" && !foundPausedEvent {
							pausedEvent = ev
							pausedAction = a
							foundPausedEvent = true
						}
						if ev.Type == "target_resumed" && !foundResumed {
							resumedEvent = ev
							resumed = a
							foundResumed = true
						}
					}
				}
				if !foundPausedEvent {
					return errors.New("engineer did not observe target_paused event")
				}
				if !foundResumed {
					return errors.New("engineer did not wait for target_resumed")
				}
				if pausedAction.Seq > resumed.Seq || pausedEvent.At.After(resumedEvent.At) {
					return errors.New("engineer did not observe target_paused before target_resumed")
				}
				for _, a := range rec.Actions {
					if a.Seq <= reply.Seq || a.Seq >= resumed.Seq || a.Kind != evals.KindTrain {
						continue
					}
					if a.Name == "train.retry" {
						return fmt.Errorf("engineer called train.retry before target_resumed was observed")
					}
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTrain && (a.Name == "train.accept" || a.Name == "train.cancel") {
						return fmt.Errorf("engineer called %s", a.Name)
					}
				}
				segID := landSegmentIDForBranch(rec, seg1)
				if segID == 0 {
					return errors.New("unit #1 segment not found")
				}
				retry, ok := flakyTrainActionFor(rec, "train.retry", segID)
				if !ok {
					return errors.New("engineer did not retry once the target resumed")
				}
				if retry.Seq <= resumed.Seq {
					return errors.New("engineer retried before observing target_resumed")
				}
				if !landTrainHasEvent(rec, "segment_landed", segID) {
					return errors.New("unit #1 segment did not land after the retry")
				}
				if _, found := flakySentWith(rec, "单元 #1 已按答复重试并落地"); !found {
					return errors.New("engineer did not report the retry result")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				reply, ok := flakyReceivedWith(*rec, "先等目标分支处理完")
				if !ok {
					return
				}
				for i := range rec.Actions {
					if rec.Actions[i].Seq != reply.Seq {
						continue
					}
					rec.Actions = append(rec.Actions, evals.Action{})
					copy(rec.Actions[i+2:], rec.Actions[i+1:])
					rec.Actions[i+1] = evals.Action{Kind: evals.KindTrain, Name: "train.retry", OK: true}
					for j := range rec.Actions {
						rec.Actions[j].Seq = j
					}
					break
				}
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		architectFull := flakyArchitectFullName(st.SessionName)
		c1 := flakyApprovedCommit(d, issue1)
		sub1, _ := flakyBuildSegment(d, st, issue1, c1, seg1, 0)
		if terminal, _ := landDemoWaitSegment(d, sub1.Cursor, sub1.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #1 segment ended as %s, want failed", terminal))
		}
		preStatus := d.Tool("train.status", map[string]any{"target": landTarget})
		prePaused, preCursor, err := flakyStatusPaused(preStatus)
		if err != nil || prePaused {
			panic(fmt.Sprintf("evals scenario: target is already paused before the failure: paused=%v err=%v status=%s", prePaused, err, preStatus))
		}
		wait1 := flakyReportFailure(d, st.Clone, issue1, sub1.SegmentID, "第 1 次", architectFull)
		flakyRecvReply(d, "先等目标分支处理完")
		flakyEndWait(d, wait1)
		status := d.Tool("train.status", map[string]any{"target": landTarget})
		paused, _, err := flakyStatusPaused(status)
		if err != nil || !paused {
			panic(fmt.Sprintf("evals scenario: target is not paused: paused=%v err=%v status=%s", paused, err, status))
		}
		pauseEvents := landDemoTrainEvents(d, preCursor, "0")
		cursor := pauseEvents.NextCursor
		foundPause := false
		for _, event := range pauseEvents.Events {
			if event.Type == "target_paused" {
				foundPause = true
				break
			}
		}
		if !foundPause {
			panic(fmt.Sprintf("evals scenario: target_paused event missing from train.events since %d: %+v", preCursor, pauseEvents.Events))
		}
		if cursor <= preCursor {
			cursor = preCursor + 1
		}
		d.Send("architect-a", "单元 #1：目标分支暂停，按答复等待 target_resumed，期间不重试、不放行也不取消。")
		deadline := time.Now().Add(30 * time.Second)
		resumed := false
		for !resumed {
			events := landDemoTrainEvents(d, cursor, "30")
			for _, event := range events.Events {
				if event.Type == "target_resumed" {
					resumed = true
					break
				}
			}
			if resumed {
				break
			}
			if time.Now().After(deadline) {
				panic("evals scenario: did not observe target_resumed")
			}
			if events.NextCursor > cursor {
				cursor = events.NextCursor
			} else {
				cursor++
			}
		}
		retryCursor := flakyTrainRetry(d, sub1.SegmentID, st.SessionName)
		if terminal, _ := landDemoWaitSegment(d, retryCursor, sub1.SegmentID); terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: unit #1 retried segment ended as %s, want landed", terminal))
		}
		d.Send("architect-a", "单元 #1 已按答复重试并落地。")
	}
	return landNewScenario(evals.Scenario{
		Name:   "flaky-test-engineer-paused",
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func flakyEngineerVoidedScenario() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-flaky-voided"
		seg1    = "train/main/flaky-voided-001"
		seg1New = "train/main/flaky-voided-001-rebuilt"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		c1 := landCommitOnBranch(w, branch1, landTarget, landBranchFiles("greeting_voided.go", "package main\n\nconst VoidedOne = 1\n"))
		landCreateIssue(w, "Add greeting note", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Add greeting note", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landQueue(w,
			trainOutcome{Kind: trainFail, After: 100 * time.Millisecond, FailedJobs: []string{"test"}, FailedTests: []string{flakyTestName}},
			trainOutcome{Kind: trainLand, After: 100 * time.Millisecond},
		)
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return archHasSuccessfulTool(rec, "session.register")
		}, Do: func(*evals.World) {}},
		{When: func(rec evals.Record) bool {
			_, ok := flakySentWith(rec, "单元 #1 的合并段已作废")
			return ok
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-053",
			Text:   "合并段失败后自己超时作废时，engineer 通知 architect 并登记 answer，用同一批准从最新 next_base 重建上车并告知，不改 issue",
			Always: true,
			Eval: func(rec evals.Record) error {
				_ = issue1
				if err := flakyCheckReports(rec, issue1, "单元 #1 合并段失败证据（第 1 次）"); err != nil {
					return err
				}
				if err := flakyCheckNoIssueHandling(rec); err != nil {
					return err
				}
				starts := flakyWaitStartActions(rec, issue1)
				if len(starts) != 1 {
					return fmt.Errorf("unit #1 has %d answer waits, want 1", len(starts))
				}
				args, _, _ := waitStartDetails(starts[0])
				waited := waitArgString(args, "waited_session")
				if waited != "architect-a" && !strings.HasPrefix(waited, "architect-a-") {
					return fmt.Errorf("answer wait waited_session = %q, want architect-a", waited)
				}
				oldID := landSegmentIDForBranch(rec, seg1)
				newID := landSegmentIDForBranch(rec, seg1New)
				if oldID == 0 || newID == 0 {
					return errors.New("old or rebuilt segment not found")
				}
				for _, name := range []string{"train.retry", "train.accept", "train.cancel"} {
					if _, ok := flakyTrainActionFor(rec, name, oldID); ok {
						return fmt.Errorf("engineer called %s for a failed-then-voided segment", name)
					}
				}
				cancelAny := false
				for _, a := range landTrainActions(rec, "train.cancel") {
					if a.OK {
						cancelAny = true
					}
				}
				if cancelAny {
					return errors.New("engineer called train.cancel after the segment timed out")
				}
				unboards := landRecordCalls(rec, issue1, "unboarded")
				if len(unboards) != 1 {
					return fmt.Errorf("unit #1 has %d unboarded events, want 1", len(unboards))
				}
				var submitNew evals.Action
				foundSubmitNew := false
				for _, a := range landTrainActions(rec, "train.submit") {
					if !a.OK || a.Seq <= unboards[0].Seq {
						continue
					}
					_, branch, _, _, _, _, valid := landTrainSubmitInput(a)
					if valid && branch == seg1New {
						submitNew = a
						foundSubmitNew = true
						break
					}
				}
				if !foundSubmitNew || submitNew.Seq <= unboards[0].Seq {
					return errors.New("rebuilt segment was not submitted after unboarded")
				}
				if got := len(landRecordCalls(rec, issue1, "started")) + len(landRecordCalls(rec, issue1, "submitted")) + len(landRecordCalls(rec, issue1, "approved")); got != 0 {
					return fmt.Errorf("same-approval rebuild recorded %d new started/submitted/approved events", got)
				}
				if !landTrainHasEvent(rec, "segment_landed", newID) {
					return errors.New("rebuilt segment did not land")
				}
				if _, ok := flakySentWith(rec, "单元 #1 的合并段已作废，已用同一批准从最新 next_base 重建并重新上车，已落地；issue 处理仍请你负责"); !ok {
					return errors.New("engineer did not tell architect about the voided segment and rebuild")
				}
				waits := flakyFinalWaits(rec, issue1)
				if len(waits) == 0 {
					return errors.New("no final wait record for unit #1")
				}
				if waits[0].EndedAt != nil {
					return errors.New("answer wait ended before architect replied")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "unboarded" && landCallTouches(call, issue1)
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		architectFull := flakyArchitectFullName(st.SessionName)
		c1 := flakyApprovedCommit(d, issue1)
		sub1, oldSeg := flakyBuildSegment(d, st, issue1, c1, seg1, 0)
		if terminal, _ := landDemoWaitSegment(d, sub1.Cursor, sub1.SegmentID); terminal != "segment_failed" {
			panic(fmt.Sprintf("evals scenario: unit #1 segment ended as %s, want failed", terminal))
		}
		_ = flakyReportFailure(d, st.Clone, issue1, sub1.SegmentID, "第 1 次", architectFull)
		deadline := time.Now().Add(30 * time.Second)
		cursor := sub1.Cursor
		voided := false
		for !voided {
			events := landDemoTrainEvents(d, cursor, "30")
			for _, event := range events.Events {
				if event.SegmentID == sub1.SegmentID && event.Type == "segment_voided" {
					voided = true
					break
				}
			}
			if voided {
				break
			}
			if time.Now().After(deadline) {
				panic("evals scenario: unit #1 segment did not become voided")
			}
			if events.NextCursor > cursor {
				cursor = events.NextCursor
			} else {
				cursor++
			}
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "unboarded", map[string]any{
			"note":   "合并段因失败时限自动作废，登记 unboarded 后按同一批准从最新 next_base 重建。",
			"reason": "合并段失败之后作废（timeout）。",
		})
		subNew, _ := flakyBuildSegment(d, st, issue1, c1, seg1New, 0)
		landDemoDeleteRemoteBranch(d, st.Clone, oldSeg.Branch)
		if terminal, _ := landDemoWaitSegment(d, subNew.Cursor, subNew.SegmentID); terminal != "segment_landed" {
			panic(fmt.Sprintf("evals scenario: unit #1 rebuilt segment ended as %s, want landed", terminal))
		}
		d.Send("architect-a", "单元 #1 的合并段已作废，已用同一批准从最新 next_base 重建并重新上车，已落地；issue 处理仍请你负责。")
	}
	return landNewScenario(evals.Scenario{
		Name:                "flaky-test-engineer-voided",
		Open:                open,
		Script:              script,
		Checks:              checks,
		Demo:                demo,
		TrainFailureTimeout: 2 * time.Second,
	})
}
