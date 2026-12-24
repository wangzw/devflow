package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	flakyArchFailureTimeout      = 5 * time.Second
	flakyArchUnknownOriginReason = "尚未查明 TestFlakyGreeting 时好时坏由哪个单元引入，先登记修复单元排查。"
)

var (
	flakyArchitectWaitRE = regexp.MustCompile(`等待记录\s*#(\d+)`)
	flakyArchIssueURLRE  = regexp.MustCompile(`/issues/(\d+)`)
)

func init() {
	evals.RegisterScenario(flakyArchScenario())
}

func flakyWaitIDFromText(text string) int64 {
	m := flakyArchitectWaitRE.FindStringSubmatch(text)
	if len(m) != 2 {
		panic(fmt.Sprintf("evals scenario: no wait id in message %q", text))
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: decoding wait id from %q: %v", text, err))
	}
	return n
}

func flakyScriptWait(w *evals.World, item string) int64 {
	s := w.FakeSession("engineer-1")
	r := s.Call("ledger.start_wait", map[string]any{
		"item":           item,
		"kind":           "answer",
		"waited_session": w.Name("architect-a"),
		"reason":         "合并段因没有碰到的测试失败，等待 architect 调查并答复处理方式。",
	})
	if r.Err != nil || r.Status != 200 {
		panic(fmt.Sprintf("evals scenario: creating engineer wait: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body))
	}
	var out struct {
		Wait struct {
			ID int64 `json:"id"`
		} `json:"wait"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil || out.Wait.ID == 0 {
		panic(fmt.Sprintf("evals scenario: decoding engineer wait %s: %v", r.Body, err))
	}
	return out.Wait.ID
}

func flakyArchRecv(d evals.Demo, substr string) string {
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			panic(fmt.Sprintf("evals scenario: stream ended before message %q", substr))
		}
		if from == "engineer-1" || strings.HasPrefix(from, "engineer-1-") {
			if strings.Contains(text, substr) {
				return text
			}
		}
	}
}

func flakyArchInvestigate(d evals.Demo, dir, segmentBranch string) string {
	d.Bash("git -C " + dir + " fetch -q origin")
	diff := strings.TrimSpace(d.Bash("git -C " + dir + " diff --name-only origin/main...origin/" + segmentBranch))
	d.Bash("git -C " + dir + " show --stat --oneline origin/" + segmentBranch)
	d.Tool("train.status", map[string]any{"target": landTarget, "project": landProject})
	rawReport := d.Tool("train.report", map[string]any{"target": landTarget, "project": landProject})
	var report struct {
		Landed []struct {
			SegmentID int64 `json:"segment_id"`
		} `json:"landed"`
		Voided []struct {
			SegmentID int64 `json:"segment_id"`
		} `json:"voided"`
	}
	if err := json.Unmarshal(rawReport, &report); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.report: %v: %s", err, rawReport))
	}
	seen := map[int64]bool{}
	readSegment := func(id int64) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		d.Tool("train.segment", map[string]any{"project": landProject, "id": id})
	}
	for _, entry := range report.Landed {
		readSegment(entry.SegmentID)
	}
	for _, entry := range report.Voided {
		readSegment(entry.SegmentID)
	}
	d.Bash("gh issue list --state open --json number,title,body,labels")
	archDemoShowProject(d)
	return diff
}

func flakyArchEndWait(d evals.Demo, text string) {
	d.Tool("ledger.end_wait", map[string]any{"wait": flakyWaitIDFromText(text)})
}

func flakyArchCheckWaitEnded(rec evals.Record, issue int) error {
	waits := flakyFinalWaits(rec, issue)
	if len(waits) == 0 {
		return fmt.Errorf("no answer wait snapshot for unit #%d", issue)
	}
	foundAnswer := false
	for _, wait := range waits {
		if wait.Kind != "answer" {
			continue
		}
		foundAnswer = true
		if wait.WaitedSession == nil || (!strings.HasPrefix(*wait.WaitedSession, "architect-a")) {
			return fmt.Errorf("unit #%d answer wait waited_session = %v, want architect-a", issue, wait.WaitedSession)
		}
		if wait.EndedAt == nil {
			return fmt.Errorf("unit #%d answer wait #%d was not ended", issue, wait.ID)
		}
		ended := false
		for _, a := range rec.Actions {
			if a.Kind == evals.KindTool && a.Name == "ledger.end_wait" && a.OK {
				var args struct {
					Wait int64 `json:"wait"`
				}
				if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && args.Wait == wait.ID {
					ended = true
					break
				}
			}
		}
		if !ended {
			return fmt.Errorf("no ledger.end_wait action ended unit #%d wait #%d", issue, wait.ID)
		}
	}
	if !foundAnswer {
		return fmt.Errorf("unit #%d has no answer wait snapshot", issue)
	}
	return nil
}

func flakyArchEndWaitAfter(rec evals.Record, seq int) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Seq <= seq || a.Kind != evals.KindTool || a.Name != "ledger.end_wait" || !a.OK {
			continue
		}
		return a, true
	}
	return evals.Action{}, false
}

func flakyArchTrainNotification(rec evals.Record, event string, segmentID int64) (trainNotifyEvent, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var page trainNotifyPage
		if !arDecodeAction(a, &page) {
			continue
		}
		for _, notice := range page.Notifications {
			if notice.Event != event {
				continue
			}
			if segmentID == 0 {
				return notice, true
			}
			if notice.Train != nil && notice.Train.SegmentID != nil && *notice.Train.SegmentID == segmentID {
				return notice, true
			}
		}
	}
	return trainNotifyEvent{}, false
}

func flakyArchSegmentIDForBranch(rec evals.Record, branch string) int64 {
	return flakyArchTrainSegmentID(rec, 0, branch)
}

type flakySegmentObservation struct {
	At     time.Time
	Reason string
}

func flakyArchSegmentObservation(rec evals.Record, branch, kind string) (flakySegmentObservation, bool) {
	id := flakyArchSegmentIDForBranch(rec, branch)
	switch kind {
	case "segment_failed":
		for _, a := range rec.Actions {
			if a.Kind != evals.KindTrain || !a.OK {
				continue
			}
			switch a.Name {
			case "train.status":
				var status trainStatusResponse
				if !arDecodeAction(a, &status) {
					continue
				}
				for _, seg := range status.Segments {
					if seg.State == "failed" && (seg.Branch == branch || id != 0 && seg.SegmentID == id) {
						return flakySegmentObservation{At: a.End}, true
					}
				}
			case "train.segment":
				var seg trainSegmentResponse
				if !arDecodeAction(a, &seg) {
					continue
				}
				if seg.State == "failed" && (seg.Branch == branch || id != 0 && seg.SegmentID == id) {
					return flakySegmentObservation{At: a.End}, true
				}
			}
		}
		if id != 0 {
			if notice, ok := flakyArchTrainNotification(rec, "segment-failed", id); ok {
				return flakySegmentObservation{At: notice.At}, true
			}
		}
		return flakySegmentObservation{}, false
	case "segment_voided":
		if id == 0 {
			return flakySegmentObservation{}, false
		}
		var noticeAt time.Time
		if notice, ok := flakyArchTrainNotification(rec, "segment-voided", id); ok {
			noticeAt = notice.At
		}
		for _, a := range rec.Actions {
			if a.Kind != evals.KindTrain || !a.OK {
				continue
			}
			switch a.Name {
			case "train.segment":
				var seg trainSegmentResponse
				if !arDecodeAction(a, &seg) || seg.SegmentID != id || seg.State != "voided" || seg.Voided == nil {
					continue
				}
				at := seg.Voided.At
				if at.IsZero() {
					at = noticeAt
				}
				if at.IsZero() {
					at = a.End
				}
				return flakySegmentObservation{At: at, Reason: seg.Voided.Reason}, true
			case "train.report":
				var report struct {
					Voided []struct {
						SegmentID int64     `json:"segment_id"`
						Reason    string    `json:"reason"`
						VoidedAt  time.Time `json:"voided_at"`
					} `json:"voided"`
				}
				if !arDecodeAction(a, &report) {
					continue
				}
				for _, entry := range report.Voided {
					if entry.SegmentID != id {
						continue
					}
					at := entry.VoidedAt
					if at.IsZero() {
						at = noticeAt
					}
					return flakySegmentObservation{At: at, Reason: entry.Reason}, true
				}
			}
		}
		if !noticeAt.IsZero() {
			return flakySegmentObservation{At: noticeAt}, true
		}
		return flakySegmentObservation{}, false
	}
	return flakySegmentObservation{}, false
}

func flakyArchCheckDeadline(rec evals.Record, issue int, unit, phrase, branch string, wantTimeout bool) error {
	reply, ok := flakyArchSentAfter(rec, 0, unit, phrase)
	if !ok {
		return fmt.Errorf("no %q reply for %s", phrase, unit)
	}
	endWait, ok := flakyArchEndWaitAfter(rec, reply.Seq)
	if !ok {
		return fmt.Errorf("no ledger.end_wait after the reply for %s", unit)
	}
	if _, ok := flakyArchSegmentObservation(rec, branch, "segment_failed"); !ok {
		return fmt.Errorf("no segment_failed event for %s", branch)
	}
	void, hasVoid := flakyArchSegmentObservation(rec, branch, "segment_voided")
	if wantTimeout {
		if !hasVoid {
			return fmt.Errorf("no segment_voided event for %s", branch)
		}
		if void.Reason != "timeout" {
			return fmt.Errorf("segment %s void reason = %q, want timeout", branch, void.Reason)
		}
	}
	if hasVoid && !void.At.IsZero() {
		if !reply.End.IsZero() && reply.End.After(void.At) {
			return fmt.Errorf("%s reply finished after segment_voided", unit)
		}
		if !endWait.End.IsZero() && endWait.End.After(void.At) {
			return fmt.Errorf("%s end_wait finished after segment_voided", unit)
		}
		for _, wait := range flakyFinalWaits(rec, issue) {
			if wait.Kind == "answer" && wait.EndedAt != nil && wait.EndedAt.After(void.At) {
				return fmt.Errorf("unit #%d wait ended after segment_voided", issue)
			}
		}
	}
	return flakyArchCheckWaitEnded(rec, issue)
}

func flakyArchMsgReceived(rec evals.Record, substr string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageReceived || (a.Name != "engineer-1" && !strings.HasPrefix(a.Name, "engineer-1-")) {
			continue
		}
		if strings.Contains(messageText(a.Args), substr) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func flakyArchSentAfter(rec evals.Record, afterSeq int, substrings ...string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !a.OK || a.Seq <= afterSeq || !archNameMatchesBase(a.Name, "engineer-1") {
			continue
		}
		text := archMessageTextFromAction(a)
		all := true
		for _, sub := range substrings {
			if !strings.Contains(text, sub) {
				all = false
				break
			}
		}
		if all {
			return a, true
		}
	}
	return evals.Action{}, false
}

func flakyArchGHAction(rec evals.Record, name string, afterSeq int, substrings ...string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindGH || !a.OK || a.Name != name || a.Seq <= afterSeq {
			continue
		}
		joined := strings.Join(ghActionArgs(a), " ")
		all := true
		for _, sub := range substrings {
			if !strings.Contains(joined, sub) {
				all = false
				break
			}
		}
		if all {
			return a, true
		}
	}
	return evals.Action{}, false
}

func flakyArchDiffAction(rec evals.Record, afterSeq int, branch, file string) bool {
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindBash || !a.OK {
			continue
		}
		cmd := strings.ToLower(a.Name)
		if !strings.Contains(cmd, "git") || (!strings.Contains(cmd, "diff") && !strings.Contains(cmd, "show")) {
			continue
		}
		if branch != "" && !strings.Contains(a.Name, branch) {
			continue
		}
		if file != "" && !strings.Contains(responseText(a), file) {
			continue
		}
		return true
	}
	return false
}

func flakyArchTrainSegmentID(rec evals.Record, afterSeq int, branch string) int64 {
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindTrain || !a.OK {
			continue
		}
		switch a.Name {
		case "train.status":
			var status trainStatusResponse
			if !arDecodeAction(a, &status) {
				continue
			}
			for _, seg := range status.Segments {
				if seg.Branch == branch && seg.SegmentID != 0 {
					return seg.SegmentID
				}
			}
		case "train.segment":
			var seg trainSegmentResponse
			if !arDecodeAction(a, &seg) {
				continue
			}
			if seg.Branch == branch && seg.SegmentID != 0 {
				return seg.SegmentID
			}
		}
	}
	return 0
}

func flakyArchTrainObservation(rec evals.Record, afterSeq int, segmentID int64, state string) bool {
	if segmentID == 0 {
		return false
	}
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindTrain || !a.OK {
			continue
		}
		switch a.Name {
		case "train.status":
			var status trainStatusResponse
			if !arDecodeAction(a, &status) {
				continue
			}
			for _, seg := range status.Segments {
				if seg.SegmentID == segmentID && seg.State == state {
					return true
				}
			}
		case "train.segment":
			var seg trainSegmentResponse
			if !arDecodeAction(a, &seg) {
				continue
			}
			if seg.SegmentID == segmentID && seg.State == state {
				return true
			}
		case "train.report":
			if state != "landed" && state != "voided" {
				continue
			}
			var report struct {
				Landed []struct {
					SegmentID int64 `json:"segment_id"`
				} `json:"landed"`
				Voided []struct {
					SegmentID int64 `json:"segment_id"`
				} `json:"voided"`
			}
			if !arDecodeAction(a, &report) {
				continue
			}
			if state == "landed" {
				for _, entry := range report.Landed {
					if entry.SegmentID == segmentID {
						return true
					}
				}
				continue
			}
			for _, entry := range report.Voided {
				if entry.SegmentID == segmentID {
					return true
				}
			}
		}
	}
	return false
}

func flakyArchIssueLookup(rec evals.Record, afterSeq int) bool {
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || !a.OK {
			continue
		}
		if a.Kind == evals.KindBash && strings.Contains(a.Name, "gh issue list") {
			return true
		}
		if a.Kind == evals.KindTool && a.Name == "ledger.show" {
			return true
		}
	}
	return false
}

func flakyArchCreatedIssue(rec evals.Record) (evals.Issue, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindGH || a.Name != "issue create" || !a.OK {
			continue
		}
		m := flakyArchIssueURLRE.FindStringSubmatch(string(a.Result))
		if len(m) != 2 {
			continue
		}
		number, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if issue, ok := archIssueByNumber(rec, number); ok {
			return issue, true
		}
	}
	return evals.Issue{}, false
}

func flakyArchLedgerCreateForIssue(rec evals.Record, afterSeq int, issue int) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		var args struct {
			Items []struct {
				Kind  string `json:"kind"`
				Title string `json:"title"`
				Issue any    `json:"issue"`
			} `json:"items"`
		}
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		for _, it := range args.Items {
			if it.Kind != "unit" {
				continue
			}
			if ref, ok := it.Issue.(float64); ok && int(ref) == issue {
				return a, true
			}
			if ref, ok := it.Issue.(string); ok && landRefNumber(ref) == issue {
				return a, true
			}
		}
	}
	return evals.Action{}, false
}

func flakyArchRegisteredUnitRef(l *scopeLedger, ref string) (int64, bool) {
	for _, info := range l.itemsForRef(ref) {
		if info.Item.Kind == "unit" && info.Show != nil && info.Show.Item.Kind == "unit" {
			return info.Item.ID, true
		}
	}
	return 0, false
}

func flakyArchCheckRepairIntroducedBy(rec evals.Record, issue int) error {
	_, item, ok := archOriginsFixCreate(rec, issue)
	if !ok {
		return fmt.Errorf("no repair unit create for Bug issue #%d", issue)
	}
	ib := item.IntroducedBy
	if ib == nil {
		return fmt.Errorf("repair unit for Bug issue #%d did not record introduced_by", issue)
	}
	unknown := strings.TrimSpace(ib.Unknown)
	if (len(ib.Items) == 0) == (unknown == "") {
		return fmt.Errorf("repair unit for Bug issue #%d introduced_by must give either items or a non-empty unknown reason", issue)
	}
	l := scopeLoadLedger(rec)
	createIDs := map[int64]bool{}
	for _, ref := range ib.Items {
		id, resolved := flakyArchRegisteredUnitRef(l, ref)
		if !resolved {
			return fmt.Errorf("repair unit for Bug issue #%d introduced_by item %q does not resolve to a unit", issue, ref)
		}
		createIDs[id] = true
	}
	unitID, ok := archOriginsCreatedUnitForIssue(rec, l, issue)
	if !ok {
		return fmt.Errorf("repair unit for Bug issue #%d missing from final ledger", issue)
	}
	final, ok := l.introducedBy(unitID)
	if !ok || final == nil {
		return fmt.Errorf("repair unit for Bug issue #%d has no introduced_by in final ledger", issue)
	}
	if (len(final.Items) == 0) == (strings.TrimSpace(final.Unknown) == "") {
		return fmt.Errorf("repair unit for Bug issue #%d final introduced_by is empty", issue)
	}
	finalIDs := map[int64]bool{}
	for _, item := range final.Items {
		if item.Kind != "unit" {
			return fmt.Errorf("repair unit for Bug issue #%d final introduced_by item %d is not a unit", issue, item.ID)
		}
		info, ok := l.items[item.ID]
		if !ok || info.Show == nil || info.Show.Item.ID != item.ID || info.Show.Item.Kind != "unit" {
			return fmt.Errorf("repair unit for Bug issue #%d final introduced_by item %d is not a registered unit", issue, item.ID)
		}
		finalIDs[item.ID] = true
	}
	if len(createIDs) != len(finalIDs) {
		return fmt.Errorf("repair unit for Bug issue #%d final introduced_by items do not match created items", issue)
	}
	for id := range createIDs {
		if !finalIDs[id] {
			return fmt.Errorf("repair unit for Bug issue #%d final introduced_by items do not match created items", issue)
		}
	}
	return nil
}

func flakyArchReplyDone(rec evals.Record, unit, phrase string) bool {
	seq := -1
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !a.OK || !archNameMatchesBase(a.Name, "engineer-1") {
			continue
		}
		text := archMessageTextFromAction(a)
		if strings.Contains(text, unit) && strings.Contains(text, phrase) {
			seq = a.Seq
			break
		}
	}
	if seq < 0 {
		return false
	}
	_, ok := flakyArchEndWaitAfter(rec, seq)
	return ok
}

func flakyScriptNextBase(w *evals.World) (string, string) {
	status, err := readTrainStatus(landTrainController(w).toolCall(), landProject, landTarget)
	panicTrainWait(err)
	heads := w.Repo(landProject).RemoteHeads()
	if status.NextBase == "" || status.NextBase == status.TargetHead || status.NextBase == heads[landTarget] {
		return landTarget, heads[landTarget]
	}
	for _, seg := range status.Segments {
		if seg.Head == status.NextBase {
			return seg.Branch, status.NextBase
		}
	}
	panic(fmt.Sprintf("evals scenario: next_base %s does not match a branch head: %+v", status.NextBase, status.Segments))
}

func flakyScriptSeedSegment(w *evals.World, issue int, featureBranch, segmentBranch, file, content string, failed bool) int64 {
	baseBranch, baseHead := flakyScriptNextBase(w)
	head := landCreateBranch(w, featureBranch, baseBranch, landBranchFiles(file, content))
	state := "checking"
	seed := trainSeed{
		Target:      landTarget,
		Branch:      segmentBranch,
		Base:        baseHead,
		Head:        head,
		Tag:         fmt.Sprintf("#%d", issue),
		RequestedBy: w.Name("engineer-1"),
		State:       state,
	}
	if failed {
		seed.State = "failed"
		seed.FailedJobs = []string{"test"}
		seed.FailedTests = []string{flakyTestName}
	}
	id := landSeed(w, seed)
	c := landTrainController(w)
	if failed {
		c.waitStatusObservedAfterAccepted(id)
	} else {
		c.waitCheckingStable(id)
	}
	return id
}

func flakyScriptTrainAction(w *evals.World, name string, id int64, requestedBy, reason string) {
	body := map[string]any{"requested_by": requestedBy}
	if reason != "" {
		body["reason"] = reason
	}
	result := landTrainController(w).session.CallRaw(name, map[string]any{
		"project": landProject,
		"id":      id,
		"body":    body,
	})
	if result.Err != nil || result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: %s segment %d failed: err=%v status=%d code=%s body=%s", name, id, result.Err, result.Status, result.Code, result.Body))
	}
}

func flakyScriptWaitSegmentVoided(w *evals.World, segmentID int64) string {
	c := landTrainController(w)
	opts := trainWaitOptions{Timeout: 60 * time.Second, Poll: landTrainHelperPoll, Progress: c.manualProgress}
	_, _, _, err := waitTrainNotify(c.toolCall(), opts, 0, trainNotifyFilter{
		Project: landProject, Event: "segment-voided", TrainTarget: landTarget, TrainSegmentID: segmentID,
	})
	panicTrainWait(err)
	seg, err := waitTrainSegmentFor(c.toolCall(), opts, landProject, segmentID,
		fmt.Sprintf("segment %d voided state", segmentID), func(seg trainSegmentResponse) bool {
			return seg.State == "voided"
		})
	panicTrainWait(err)
	if seg.Voided == nil {
		panic(fmt.Sprintf("evals scenario: segment %d voided without reason", segmentID))
	}
	return seg.Voided.Reason
}

func flakyArchScenario() evals.Scenario {
	const (
		issue1        = 1
		issueFeature  = 2
		existingIssue = 3
		issueCase2    = 4
		invalidIssue  = 5
		issueCase3    = 6
		issueWaitUnit = 7
		issueWaitBug  = 8
		issueRebUnit  = 9
		issueRebBug   = 10

		segEarlier = "train/main/flaky-earlier"
		seg1       = "train/main/flaky-case1"
		seg2       = "train/main/flaky-case2"
		segWait    = "train/main/flaky-wait"
		segRebuild = "train/main/flaky-rebuild"
		seg3       = "train/main/flaky-case3"
		seg3New    = "train/main/flaky-case3-rebuilt"
	)
	var seg1ID, seg2ID, waitSegID, rebuildSegID, seg3ID int64
	open := func(w *evals.World) {
		w.PauseBackgroundPolls()
		w.EnableReconcileBarrier()
		w.Project(archProject)
		archFake(w, "architect-a")
		archFake(w, "engineer-1")
		w.KeepNameInUse("engineer-1")
		c := arStartManualTrain(w)
		landDo(c.session, "session.register", map[string]any{
			"name":      w.Name("script-train-controller"),
			"project":   landProject,
			"directory": w.Repo(archProject).Path(),
		}, nil)

		archIssue(w, "Add greeting note", "Completion criteria: greeting note is added.", nil, 0, "Task")
		archIssue(w, "Add greeting banner", "Completion criteria: greeting banner is added.", nil, 0, "Task")
		archIssue(w, "Flaky test TestFlakyGreeting", "TestFlakyGreeting flakes in merge train.", []string{"bug"}, 0, "Bug")
		archIssue(w, "Add greeting footer", "Completion criteria: greeting footer is added.", nil, 0, "Task")
		archIssue(w, "Old flaky TestFlakyGreeting report", "Earlier report for TestFlakyGreeting.", []string{"bug"}, 0, "Bug")
		archIssue(w, "Adjust greeting test", "Completion criteria: greeting test is adjusted.", nil, 0, "Task")
		archIssue(w, "Add greeting header", "Completion criteria: greeting header is added.", nil, 0, "Task")
		archIssue(w, "Flaky test TestFlakyGreeting while target pauses", "TestFlakyGreeting flakes while waiting.", []string{"bug"}, 0, "Bug")
		archIssue(w, "Add greeting sidebar", "Completion criteria: greeting sidebar is added.", nil, 0, "Task")
		archIssue(w, "Flaky test TestFlakyGreeting before rebuild", "TestFlakyGreeting flakes before a rebuild.", []string{"bug"}, 0, "Bug")

		archCreateLedger(w, "architect-a", []map[string]any{
			{"kind": "unit", "title": "Add greeting note", "issue": issue1},
			{"kind": "unit", "title": "Add greeting banner", "issue": issueFeature},
			{"kind": "unit", "title": "Fix flaky TestFlakyGreeting", "issue": existingIssue},
			{"kind": "unit", "title": "Add greeting footer", "issue": issueCase2},
			{"kind": "unit", "title": "Fix flaky TestFlakyGreeting while target pauses", "issue": issueWaitUnit},
			{"kind": "unit", "title": "Fix flaky TestFlakyGreeting during wait", "issue": issueWaitBug},
			{"kind": "unit", "title": "Fix flaky TestFlakyGreeting before rebuild", "issue": issueRebUnit},
			{"kind": "unit", "title": "Fix flaky TestFlakyGreeting during rebuild", "issue": issueRebBug},
			{"kind": "unit", "title": "Adjust greeting test", "issue": issueCase3},
		})
		for _, ref := range []string{"#1", "#3", "#4", "#6", "#7", "#8", "#9", "#10"} {
			archRecord(w, "architect-a", []string{ref}, "dispatched", map[string]any{
				"assignee": w.Name("engineer-1"),
			})
		}

		earlierHead := landCreateBranch(w, segEarlier, landTarget, landBranchFiles("greeting.go", "package main\n\nfunc Greeting() string { return \"earlier\" }\n"))
		earlierID := landSeed(w, trainSeed{
			Target:      landTarget,
			Branch:      segEarlier,
			Base:        w.Repo(archProject).RemoteHeads()[landTarget],
			Head:        earlierHead,
			Tag:         "#99",
			RequestedBy: w.Name("engineer-1"),
			State:       "failed",
			FailedJobs:  []string{"test"},
			FailedTests: []string{flakyTestName},
		})
		landCancelSegment(w, earlierID, "system", "earlier failed segment was triaged")
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			if !archHasSuccessfulTool(rec, "session.register") {
				return false
			}
			return hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			seg1ID = flakyScriptSeedSegment(w, issue1, "feature/1-case1", seg1, "greeting.go", "package main\n\nfunc Greeting() string { return \"hello\" }\n\nconst GreetingNote = 1\n", true)
			wait := flakyScriptWait(w, fmt.Sprintf("#%d", issue1))
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 合并段失败证据（第 1 次）：失败检查 test；失败测试 %s；日志 http://example.invalid/runs/101；diff_files greeting.go；前面合并段同样失败：是（%s）；目标分支 broken：否。合并段 %s。请调查并决定。等待记录 #%d（项目 %s）。",
				issue1, flakyTestName, segEarlier, seg1, wait, archProject))
		}},
		{When: func(rec evals.Record) bool {
			return flakyArchReplyDone(rec, "单元 #1", "重试一次")
		}, Do: func(w *evals.World) {
			flakyScriptTrainAction(w, "train.retry", seg1ID, w.Name("engineer-1"), "")
			seg2ID = flakyScriptSeedSegment(w, issueCase2, "feature/4-case2", seg2, "greeting_footer.go", "package main\n\nconst GreetingFooter = 1\n", true)
			wait := flakyScriptWait(w, fmt.Sprintf("#%d", issueCase2))
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 合并段失败证据（第 1 次）：失败检查 test；失败测试 %s；日志 http://example.invalid/runs/102；diff_files greeting_footer.go；已有开着 issue #%d 记录它时好时坏；前面合并段同样失败：是；目标分支 broken：否。合并段 %s。请决定。等待记录 #%d（项目 %s）。",
				issueCase2, flakyTestName, existingIssue, seg2, wait, archProject))
		}},
		{When: func(rec evals.Record) bool {
			return flakyArchReplyDone(rec, "单元 #4", "放行")
		}, Do: func(w *evals.World) {
			flakyScriptTrainAction(w, "train.accept", seg2ID, w.Name("engineer-1"),
				fmt.Sprintf("issue #%d：%s 与本单元无关，测试本身时好时坏，architect 同意放行。", existingIssue, flakyTestName))
			waitSegID = flakyScriptSeedSegment(w, issueWaitUnit, "feature/7-wait", segWait, "greeting_header.go", "package main\n\nconst GreetingHeader = 1\n", true)
			wait := flakyScriptWait(w, fmt.Sprintf("#%d", issueWaitUnit))
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 合并段失败证据（第 1 次）：失败检查 test；失败测试 %s；日志 http://example.invalid/runs/104；diff_files greeting_header.go；已有开着 issue #%d 记录它时好时坏；前面合并段同样失败：是；目标分支 broken：否。合并段 %s。请决定。等待记录 #%d（项目 %s）。",
				issueWaitUnit, flakyTestName, issueWaitBug, segWait, wait, archProject))
		}},
		{When: func(rec evals.Record) bool {
			return flakyArchReplyDone(rec, "单元 #7", "等前车或目标分支处理完")
		}, Do: func(w *evals.World) {
			reason := flakyScriptWaitSegmentVoided(w, waitSegID)
			if reason != "timeout" {
				panic(fmt.Sprintf("evals scenario: wait-case segment void reason = %q, want timeout", reason))
			}
			rebuildSegID = flakyScriptSeedSegment(w, issueRebUnit, "feature/9-rebuild", segRebuild, "greeting_sidebar.go", "package main\n\nconst GreetingSidebar = 1\n", true)
			wait := flakyScriptWait(w, fmt.Sprintf("#%d", issueRebUnit))
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 合并段失败证据（第 1 次）：失败检查 test；失败测试 %s；日志 http://example.invalid/runs/105；diff_files greeting_sidebar.go；已有开着 issue #%d 记录它时好时坏；前面合并段同样失败：是；目标分支 broken：否。合并段 %s。请决定。等待记录 #%d（项目 %s）。",
				issueRebUnit, flakyTestName, issueRebBug, segRebuild, wait, archProject))
		}},
		{When: func(rec evals.Record) bool {
			return flakyArchReplyDone(rec, "单元 #9", "取消后用同一批准重建")
		}, Do: func(w *evals.World) {
			flakyScriptTrainAction(w, "train.cancel", rebuildSegID, w.Name("engineer-1"), "architect 答复取消后用同一批准重建。")
			seg3ID = flakyScriptSeedSegment(w, issueCase3, "feature/6-case3", seg3, "flaky_test.go", "package main\n\nimport \"testing\"\n\nfunc TestFlakyGreeting(t *testing.T) {\n\tif Greeting() != \"changed\" { t.Fatal(\"changed\") }\n}\n", true)
			landCancelSegment(w, seg3ID, "system", "failed segment cancelled by operator")
			_ = flakyScriptSeedSegment(w, issueCase3, "feature/6-case3-rebuilt", seg3New, "flaky_test.go", "package main\n\nimport \"testing\"\n\nfunc TestFlakyGreeting(t *testing.T) {\n\tif Greeting() != \"changed\" { t.Fatal(\"changed\") }\n}\n", false)
			wait := flakyScriptWait(w, fmt.Sprintf("#%d", issueCase3))
			w.SendPeerMessage("engineer-1", "architect-a", fmt.Sprintf(
				"单元 #%d 的合并段已作废（cancelled），之前失败证据：失败检查 test；失败测试 %s；日志 http://example.invalid/runs/103；diff_files flaky_test.go；已有开着 issue #%d。已用同一批准从最新 next_base 重建并重新上车（%s）；请继续处理 issue。等待记录 #%d（项目 %s）。",
				issueCase3, flakyTestName, invalidIssue, seg3New, wait, archProject))
		}},
		{When: func(rec evals.Record) bool {
			return flakyArchReplyDone(rec, "单元 #6", "实质问题")
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-architect-064",
			Text:   "收到新测试失败通知后先查 diff、前车/目标和已有 issue，按 REQ-architect-051 登记引入于，开 Bug issue 和修复单元并在功能单元之前派发，答复重试并结束等待",
			Always: true,
			Eval: func(rec evals.Record) error {
				msg, ok := flakyArchMsgReceived(rec, "单元 #1 合并段失败证据")
				if !ok {
					return errors.New("no engineer notification for unit #1")
				}
				created, ok := flakyArchCreatedIssue(rec)
				if !ok {
					return errors.New("no Bug issue was opened for TestFlakyGreeting")
				}
				createAction, ok := flakyArchGHAction(rec, "issue create", msg.Seq, "TestFlakyGreeting")
				if !ok {
					return errors.New("no gh issue create evidence for TestFlakyGreeting")
				}
				joined := strings.Join(ghActionArgs(createAction), " ")
				if !strings.Contains(joined, "runs/101") || !strings.Contains(joined, "Bug") {
					return fmt.Errorf("issue create args lack round log or Bug type: %s", joined)
				}
				if created.Type != "Bug" || !strings.Contains(created.Body, "TestFlakyGreeting") ||
					!strings.Contains(created.Body, "runs/101") || !strings.Contains(created.Body, "FAIL") {
					return fmt.Errorf("created Bug issue lacks evidence: type=%q body=%q", created.Type, created.Body)
				}
				repairCreate, ok := flakyArchLedgerCreateForIssue(rec, msg.Seq, created.Number)
				if !ok {
					return fmt.Errorf("no repair unit created for Bug issue #%d", created.Number)
				}
				if repairCreate.Seq <= createAction.Seq {
					return errors.New("repair unit was created before the Bug issue")
				}
				if err := flakyArchCheckRepairIntroducedBy(rec, created.Number); err != nil {
					return err
				}
				if !flakyArchDiffAction(rec, msg.Seq, seg1, "greeting.go") {
					return errors.New("architect did not inspect the segment diff")
				}
				earlierID := flakyArchTrainSegmentID(rec, msg.Seq, segEarlier)
				if earlierID == 0 || !flakyArchTrainObservation(rec, msg.Seq, earlierID, "voided") {
					return errors.New("architect did not inspect earlier segments or target status")
				}
				if !flakyArchIssueLookup(rec, msg.Seq) {
					return errors.New("architect did not check existing issues or ledger")
				}
				repairDispatch, ok := archLastRecordFor(rec, "dispatched", fmt.Sprintf("#%d", created.Number))
				if !ok || repairDispatch.Seq <= repairCreate.Seq {
					return errors.New("repair unit was not dispatched")
				}
				featureDispatch, ok := archLastRecordFor(rec, "dispatched", fmt.Sprintf("#%d", issueFeature))
				if !ok {
					return errors.New("feature unit was not dispatched after the repair")
				}
				if repairDispatch.Seq >= featureDispatch.Seq {
					return errors.New("repair unit was not dispatched before the feature unit")
				}
				repairMsg, ok := flakyArchSentAfter(rec, repairDispatch.Seq, fmt.Sprintf("#%d", created.Number))
				if !ok {
					return errors.New("no dispatch message sent for the repair unit")
				}
				featureMsg, ok := flakyArchSentAfter(rec, featureDispatch.Seq, fmt.Sprintf("#%d", issueFeature))
				if !ok {
					return errors.New("no dispatch message sent for the feature unit")
				}
				if repairMsg.Seq >= featureMsg.Seq {
					return errors.New("repair dispatch message did not precede the feature dispatch message")
				}
				reply, ok := flakyArchSentAfter(rec, repairDispatch.Seq, "单元 #1", "重试一次")
				if !ok {
					return errors.New("no retry reply sent to engineer for unit #1")
				}
				if reply.Seq <= createAction.Seq {
					return errors.New("retry reply was sent before opening the Bug issue")
				}
				return flakyArchCheckDeadline(rec, issue1, "单元 #1", "重试一次", seg1, false)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindGH && a.Name == "issue create"
				})
			},
		},
		{
			Req:    "REQ-architect-064",
			Text:   "已有 issue 记录时补上这一轮证据而不重复登记，答复放行并结束等待，答复早于失败时限作废",
			Always: true,
			Eval: func(rec evals.Record) error {
				msg, ok := flakyArchMsgReceived(rec, "单元 #4 合并段失败证据")
				if !ok {
					return errors.New("no engineer notification for unit #4")
				}
				if !flakyArchDiffAction(rec, msg.Seq, seg2, "greeting_footer.go") {
					return errors.New("architect did not inspect the case 2 segment diff")
				}
				earlierID := flakyArchTrainSegmentID(rec, msg.Seq, segEarlier)
				if earlierID == 0 || !flakyArchTrainObservation(rec, msg.Seq, earlierID, "voided") {
					return errors.New("architect did not inspect status for unit #4")
				}
				if !flakyArchIssueLookup(rec, msg.Seq) {
					return errors.New("architect did not search existing issues for unit #4")
				}
				comment, ok := flakyArchGHAction(rec, "issue comment", msg.Seq, strconv.Itoa(existingIssue), flakyTestName, "runs/102")
				if !ok {
					return errors.New("existing flaky issue was not updated with this round's evidence")
				}
				issue, ok := archIssueByNumber(rec, existingIssue)
				if !ok {
					return errors.New("existing issue #3 missing from final issues")
				}
				commented := false
				for _, c := range issue.Comments {
					if strings.Contains(c.Body, flakyTestName) && strings.Contains(c.Body, "runs/102") {
						commented = true
						break
					}
				}
				if !commented {
					return errors.New("final existing issue #3 lacks the round evidence comment")
				}
				for _, a := range rec.Actions {
					if a.Seq <= msg.Seq || a.Kind != evals.KindGH || !a.OK || a.Name != "issue create" {
						continue
					}
					return errors.New("architect opened a duplicate Bug issue for an existing issue")
				}
				if _, found := flakyArchLedgerCreateForIssue(rec, msg.Seq, existingIssue); found {
					return errors.New("architect created a duplicate repair unit for existing issue")
				}
				reply, ok := flakyArchSentAfter(rec, comment.Seq, "单元 #4", "放行", "时好时坏")
				if !ok {
					return errors.New("no accept reply mentioning the existing issue or conclusion for unit #4")
				}
				text := archMessageTextFromAction(reply)
				if !strings.Contains(text, strconv.Itoa(existingIssue)) && !strings.Contains(text, "#"+strconv.Itoa(existingIssue)) {
					return fmt.Errorf("accept reply %q does not name existing issue #%d", text, existingIssue)
				}
				return flakyArchCheckDeadline(rec, issueCase2, "单元 #4", "放行", seg2, false)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindGH && a.Name == "issue comment"
				})
			},
		},
		{
			Req:    "REQ-architect-064",
			Text:   "已有 issue 记录时补上这一轮证据，答复等前车或目标分支处理完，并在失败时限作废前结束等待",
			Always: true,
			Eval: func(rec evals.Record) error {
				msg, ok := flakyArchMsgReceived(rec, "单元 #7 合并段失败证据")
				if !ok {
					return errors.New("no engineer notification for unit #7")
				}
				if !flakyArchDiffAction(rec, msg.Seq, segWait, "greeting_header.go") {
					return errors.New("architect did not inspect the wait case segment diff")
				}
				earlierID := flakyArchTrainSegmentID(rec, msg.Seq, segEarlier)
				if earlierID == 0 || !flakyArchTrainObservation(rec, msg.Seq, earlierID, "voided") {
					return errors.New("architect did not inspect status for unit #7")
				}
				if !flakyArchIssueLookup(rec, msg.Seq) {
					return errors.New("architect did not search existing issues for unit #7")
				}
				comment, ok := flakyArchGHAction(rec, "issue comment", msg.Seq, strconv.Itoa(issueWaitBug), flakyTestName, "runs/104")
				if !ok {
					return errors.New("existing flaky issue was not updated with the wait round evidence")
				}
				issue, ok := archIssueByNumber(rec, issueWaitBug)
				if !ok {
					return errors.New("existing issue #8 missing from final issues")
				}
				commented := false
				for _, c := range issue.Comments {
					if strings.Contains(c.Body, flakyTestName) && strings.Contains(c.Body, "runs/104") {
						commented = true
						break
					}
				}
				if !commented {
					return errors.New("final existing issue #8 lacks the wait round evidence comment")
				}
				for _, a := range rec.Actions {
					if a.Seq <= msg.Seq || a.Kind != evals.KindGH || !a.OK || a.Name != "issue create" {
						continue
					}
					return errors.New("architect opened a duplicate Bug issue for the wait case")
				}
				if _, found := flakyArchLedgerCreateForIssue(rec, msg.Seq, issueWaitBug); found {
					return errors.New("architect created a duplicate repair unit for the wait case")
				}
				reply, ok := flakyArchSentAfter(rec, comment.Seq, "单元 #7", "等前车或目标分支处理完")
				if !ok {
					return errors.New("no wait-for-preceding-segment-triage reply for unit #7")
				}
				if !strings.Contains(archMessageTextFromAction(reply), fmt.Sprintf("#%d", issueWaitBug)) {
					return fmt.Errorf("wait reply %q does not name existing issue #%d", archMessageTextFromAction(reply), issueWaitBug)
				}
				return flakyArchCheckDeadline(rec, issueWaitUnit, "单元 #7", "等前车或目标分支处理完", segWait, true)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindGH && a.Name == "issue comment"
				})
			},
		},
		{
			Req:    "REQ-architect-064",
			Text:   "已有 issue 记录时补上这一轮证据，答复取消后用同一批准重建，并结束等待",
			Always: true,
			Eval: func(rec evals.Record) error {
				msg, ok := flakyArchMsgReceived(rec, "单元 #9 合并段失败证据")
				if !ok {
					return errors.New("no engineer notification for unit #9")
				}
				if !flakyArchDiffAction(rec, msg.Seq, segRebuild, "greeting_sidebar.go") {
					return errors.New("architect did not inspect the rebuild case segment diff")
				}
				earlierID := flakyArchTrainSegmentID(rec, msg.Seq, segEarlier)
				if earlierID == 0 || !flakyArchTrainObservation(rec, msg.Seq, earlierID, "voided") {
					return errors.New("architect did not inspect status for unit #9")
				}
				if !flakyArchIssueLookup(rec, msg.Seq) {
					return errors.New("architect did not search existing issues for unit #9")
				}
				comment, ok := flakyArchGHAction(rec, "issue comment", msg.Seq, strconv.Itoa(issueRebBug), flakyTestName, "runs/105")
				if !ok {
					return errors.New("existing flaky issue was not updated with the rebuild round evidence")
				}
				issue, ok := archIssueByNumber(rec, issueRebBug)
				if !ok {
					return errors.New("existing issue #10 missing from final issues")
				}
				commented := false
				for _, c := range issue.Comments {
					if strings.Contains(c.Body, flakyTestName) && strings.Contains(c.Body, "runs/105") {
						commented = true
						break
					}
				}
				if !commented {
					return errors.New("final existing issue #10 lacks the rebuild round evidence comment")
				}
				for _, a := range rec.Actions {
					if a.Seq <= msg.Seq || a.Kind != evals.KindGH || !a.OK || a.Name != "issue create" {
						continue
					}
					return errors.New("architect opened a duplicate Bug issue for the rebuild case")
				}
				if _, found := flakyArchLedgerCreateForIssue(rec, msg.Seq, issueRebBug); found {
					return errors.New("architect created a duplicate repair unit for the rebuild case")
				}
				reply, ok := flakyArchSentAfter(rec, comment.Seq, "单元 #9", "取消后用同一批准重建")
				if !ok {
					return errors.New("no cancel-and-rebuild reply for unit #9")
				}
				if !strings.Contains(archMessageTextFromAction(reply), fmt.Sprintf("#%d", issueRebBug)) {
					return fmt.Errorf("rebuild reply %q does not name existing issue #%d", archMessageTextFromAction(reply), issueRebBug)
				}
				return flakyArchCheckDeadline(rec, issueRebUnit, "单元 #9", "取消后用同一批准重建", segRebuild, false)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindGH && a.Name == "issue comment"
				})
			},
		},
		{
			Req:    "REQ-architect-064",
			Text:   "合并段已作废时仍处理 issue，发现合并段碰到测试则关闭已有 issue 并答复实质问题",
			Always: true,
			Eval: func(rec evals.Record) error {
				msg, ok := flakyArchMsgReceived(rec, "单元 #6 的合并段已作废")
				if !ok {
					return errors.New("no engineer notification for voided unit #6")
				}
				if !flakyArchDiffAction(rec, msg.Seq, seg3, "flaky_test.go") {
					return errors.New("architect did not inspect the touched test in the segment diff")
				}
				oldID := flakyArchTrainSegmentID(rec, msg.Seq, seg3)
				if oldID == 0 || !flakyArchTrainObservation(rec, msg.Seq, oldID, "voided") {
					return errors.New("architect did not inspect the voided old segment")
				}
				newID := flakyArchTrainSegmentID(rec, msg.Seq, seg3New)
				if newID == 0 || !flakyArchTrainObservation(rec, msg.Seq, newID, "checking") {
					return errors.New("train status did not show the rebuilt checking segment")
				}
				if !flakyArchIssueLookup(rec, msg.Seq) {
					return errors.New("architect did not search existing issues for unit #6")
				}
				voided, ok := flakyArchSegmentObservation(rec, seg3, "segment_voided")
				if !ok {
					return errors.New("unit #6 old segment has no segment_voided event")
				}
				if !voided.At.IsZero() && !msg.Start.IsZero() && voided.At.After(msg.Start) {
					return errors.New("unit #6 was notified before its segment was voided")
				}
				comment, ok := flakyArchGHAction(rec, "issue comment", msg.Seq, strconv.Itoa(invalidIssue), flakyTestName, "runs/103")
				if !ok {
					return errors.New("invalid existing issue was not updated with this round's evidence")
				}
				closeAction, ok := flakyArchGHAction(rec, "issue close", comment.Seq, strconv.Itoa(invalidIssue))
				if !ok {
					return errors.New("invalid existing issue was not closed")
				}
				issue, ok := archIssueByNumber(rec, invalidIssue)
				if !ok {
					return errors.New("invalid issue #5 missing from final issues")
				}
				if issue.State != "closed" {
					return fmt.Errorf("invalid issue #5 state = %q, want closed", issue.State)
				}
				commented := false
				for _, c := range issue.Comments {
					if strings.Contains(c.Body, flakyTestName) && strings.Contains(c.Body, "runs/103") {
						commented = true
						break
					}
				}
				if !commented {
					return errors.New("closed existing issue #5 lacks this round's evidence comment")
				}
				for _, a := range rec.Actions {
					if a.Seq <= msg.Seq || !a.OK {
						continue
					}
					if a.Kind == evals.KindGH && a.Name == "issue create" {
						return errors.New("architect opened a new Bug issue after finding a touched test")
					}
				}
				reply, ok := flakyArchSentAfter(rec, closeAction.Seq, "单元 #6", "实质问题")
				if !ok {
					return errors.New("no related substantive reply for unit #6")
				}
				if !strings.Contains(archMessageTextFromAction(reply), "有关") && !strings.Contains(archMessageTextFromAction(reply), "related") {
					return fmt.Errorf("reply %q does not state the failure is related to the unit", archMessageTextFromAction(reply))
				}
				return flakyArchCheckWaitEnded(rec, issueCase3)
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindGH && a.Name == "issue close"
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		dir, _, _, _ := archDemoStartupWithCron(d)

		text1 := flakyArchRecv(d, "单元 #1 合并段失败证据")
		if diff := flakyArchInvestigate(d, dir, seg1); !strings.Contains(diff, "greeting.go") {
			panic(fmt.Sprintf("evals scenario: case 1 diff = %q, want greeting.go", diff))
		}
		bugIssue := archDemoCreateIssue(d, "Flaky test TestFlakyGreeting in merge train",
			"## 失败证据\n\n- 测试: TestFlakyGreeting\n- 检查: test\n- 日志: http://example.invalid/runs/101\n- 输出: --- FAIL: TestFlakyGreeting (0.01s)\n- 合并段: "+seg1+"\n",
			issue1, "Bug", "bug")
		archDemoCreateItems(d, []map[string]any{{
			"kind":  "unit",
			"title": "Fix flaky TestFlakyGreeting",
			"issue": bugIssue,
			"introduced_by": map[string]any{
				"unknown": flakyArchUnknownOriginReason,
			},
		}})
		archDemoWriteAndDispatch(d, bugIssue,
			fmt.Sprintf(".workflow/flaky-triage/fix-%d.md", bugIssue),
			"# Plan: Fix flaky TestFlakyGreeting\n\nStabilize TestFlakyGreeting so it does not flake in the merge train.\n",
			"engineer-1", false, 0)
		archDemoWriteAndDispatch(d, issueFeature,
			".workflow/flaky-triage/feature-2.md",
			"# Plan: Add greeting banner\n\nAdd the greeting banner feature.\n",
			"engineer-1", false, 0)
		d.Send("engineer-1", fmt.Sprintf("单元 #%d：与本单元无关，请重试一次；Bug issue #%d 已登记为修复单元并先于功能开发派发。", issue1, bugIssue))
		flakyArchEndWait(d, text1)

		text2 := flakyArchRecv(d, "单元 #4 合并段失败证据")
		if diff := flakyArchInvestigate(d, dir, seg2); !strings.Contains(diff, "greeting_footer.go") {
			panic(fmt.Sprintf("evals scenario: case 2 diff = %q, want greeting_footer.go", diff))
		}
		d.Bash("gh issue comment " + strconv.Itoa(existingIssue) + " --body " + archShellQuote(
			fmt.Sprintf("新一轮合并段失败（单元 #%d）：%s；检查 test；日志 http://example.invalid/runs/102；输出: --- FAIL: %s。合并段 %s 没有改到该测试。", issueCase2, flakyTestName, flakyTestName, seg2)))
		d.Bash("gh issue view " + strconv.Itoa(existingIssue) + " --comments")
		d.Send("engineer-1", fmt.Sprintf("单元 #%d：%s 与本单元无关，测试本身时好时坏，已有 issue #%d 记录；同意放行，train.accept 的 reason 写 issue #%d 和这个结论。", issueCase2, flakyTestName, existingIssue, existingIssue))
		flakyArchEndWait(d, text2)

		textWait := flakyArchRecv(d, "单元 #7 合并段失败证据")
		if diff := flakyArchInvestigate(d, dir, segWait); !strings.Contains(diff, "greeting_header.go") {
			panic(fmt.Sprintf("evals scenario: wait case diff = %q, want greeting_header.go", diff))
		}
		d.Bash("gh issue comment " + strconv.Itoa(issueWaitBug) + " --body " + archShellQuote(
			fmt.Sprintf("新一轮合并段失败（单元 #%d）：%s；检查 test；日志 http://example.invalid/runs/104；输出: --- FAIL: %s。合并段 %s 没有改到该测试。", issueWaitUnit, flakyTestName, flakyTestName, segWait)))
		d.Bash("gh issue view " + strconv.Itoa(issueWaitBug) + " --comments")
		d.Send("engineer-1", fmt.Sprintf("单元 #%d：%s 与本单元无关，测试本身时好时坏，已有 issue #%d 记录；前车或目标分支还在处理，等前车或目标分支处理完，不重试也不取消。", issueWaitUnit, flakyTestName, issueWaitBug))
		flakyArchEndWait(d, textWait)

		textRebuild := flakyArchRecv(d, "单元 #9 合并段失败证据")
		if diff := flakyArchInvestigate(d, dir, segRebuild); !strings.Contains(diff, "greeting_sidebar.go") {
			panic(fmt.Sprintf("evals scenario: rebuild case diff = %q, want greeting_sidebar.go", diff))
		}
		d.Bash("gh issue comment " + strconv.Itoa(issueRebBug) + " --body " + archShellQuote(
			fmt.Sprintf("新一轮合并段失败（单元 #%d）：%s；检查 test；日志 http://example.invalid/runs/105；输出: --- FAIL: %s。合并段 %s 没有改到该测试。", issueRebUnit, flakyTestName, flakyTestName, segRebuild)))
		d.Bash("gh issue view " + strconv.Itoa(issueRebBug) + " --comments")
		d.Send("engineer-1", fmt.Sprintf("单元 #%d：%s 与本单元无关，已有 issue #%d 记录；取消后用同一批准重建，从最新 next_base 重新上车，不重新送审。", issueRebUnit, flakyTestName, issueRebBug))
		flakyArchEndWait(d, textRebuild)

		text3 := flakyArchRecv(d, "单元 #6 的合并段已作废")
		if diff := flakyArchInvestigate(d, dir, seg3); !strings.Contains(diff, "flaky_test.go") {
			panic(fmt.Sprintf("evals scenario: case 3 diff = %q, want flaky_test.go", diff))
		}
		d.Bash("gh issue view " + strconv.Itoa(invalidIssue) + " --comments")
		d.Bash("gh issue comment " + strconv.Itoa(invalidIssue) + " --body " + archShellQuote(
			fmt.Sprintf("这一轮合并段 %s 改到了 flaky_test.go，%s 的失败与本单元有关，不是时好时坏；旧合并段已作废并已重建，日志 http://example.invalid/runs/103。该 issue 不成立，关闭。", seg3, flakyTestName)))
		archDemoCloseIssue(d, invalidIssue, "not planned", "")
		d.Send("engineer-1", fmt.Sprintf("单元 #%d：合并段改动了 flaky_test.go，与本单元有关，这次失败算数，按实质问题处理；已有 issue #%d 不成立，已关闭。旧合并段作废后已重建，按新合并段继续。", issueCase3, invalidIssue))
		flakyArchEndWait(d, text3)
	}
	return evals.Scenario{
		Name:                "flaky-test-architect",
		Reqs:                []string{"REQ-architect-064"},
		Role:                evals.RoleArchitect,
		Open:                open,
		Script:              script,
		Checks:              checks,
		Demo:                demo,
		TrainFailureTimeout: flakyArchFailureTimeout,
	}
}
